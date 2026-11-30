package watch

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "time/tzdata" // Zeitzonen unabhängig vom Rechner, auf dem der Test läuft

	"fwalarm/internal/bark"
	"fwalarm/internal/bg"
	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/store/storetest"
)

// Prüfstand: eine Ablage im Speicher (FaultFS), EINE gestellte Uhr für
// Ablage und Core (das Lebenszeichen trägt so die Zeit des Tests) und als
// Bark ein httptest-Server auf 127.0.0.1, der jede Anfrage zählt. Alle Keys
// sind erfunden; kein Test erreicht einen echten Bark-Server.

// t0: Dienstag, 17.11.2026, 10:00 UTC = 11:00 in Berlin.
var t0 = time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)

const statusKey = "statuskey0001"

var dir = filepath.FromSlash("/daten")

type bench struct {
	t       *testing.T
	fs      *storetest.FaultFS
	clk     *clock.Fake
	cfg     atomic.Pointer[config.Config]
	c       *core.Core
	info    store.StartInfo
	group   *bg.Group
	journal syncBuffer

	barkURL   string
	barkReqs  atomic.Int64
	barkCode  atomic.Int64 // 0 = 200
	closeOnce sync.Once

	barkMu   sync.Mutex
	barkMsgs []barkMsg // jede Anfrage an die Attrappe, in der Reihenfolge des Eingangs
}

// barkMsg ist eine Anfrage an die Bark-Attrappe: Key aus dem Pfad, Felder
// aus dem Formular.
type barkMsg struct {
	Key    string
	Fields map[string]string
}

func newBench(t *testing.T) *bench {
	t.Helper()
	b := &bench{t: t, fs: storetest.New(), clk: clock.NewFake(t0)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.barkReqs.Add(1)
		msg := barkMsg{Key: strings.TrimPrefix(r.URL.Path, "/"), Fields: map[string]string{}}
		if r.ParseForm() == nil {
			for k, v := range r.PostForm {
				msg.Fields[k] = v[0]
			}
		}
		b.barkMu.Lock()
		b.barkMsgs = append(b.barkMsgs, msg)
		b.barkMu.Unlock()
		if code := b.barkCode.Load(); code != 0 {
			w.WriteHeader(int(code))
		}
	}))
	t.Cleanup(srv.Close)
	b.barkURL = srv.URL
	b.cfg.Store(&config.Config{Timezone: "Europe/Berlin", BarkHost: srv.URL, BarkKeyStatus: statusKey,
		MuteMaxSeconds: 43200, OfflineAfterSeconds: 180, WatchdogOfflineAfterSeconds: 600,
		PendingCommandTTLSeconds: 300, CheckIntervalSeconds: 900,
		DashboardUser: "admin", DashboardPasswordHash: "hash-admin"})
	b.group = bg.New(slog.New(slog.DiscardHandler))
	b.open()
	t.Cleanup(func() {
		if !b.group.Wait(20 * time.Second) {
			t.Error("Arbeit nebenher endet nicht")
		}
		b.closeStore()
	})
	return b
}

// open öffnet die Ablage (neu) und baut den Core darum.
func (b *bench) open() {
	b.t.Helper()
	st, info, err := store.Open(dir, b.fs, b.clk, slog.New(slog.DiscardHandler))
	if err != nil {
		b.t.Fatal(err)
	}
	b.info = info
	b.closeOnce = sync.Once{}
	b.c = &core.Core{Cfg: b.cfg.Load, CfgOK: func() bool { return true }, Store: st,
		Bark: bark.New(b.cfg.Load, clock.Real(), slog.New(slog.DiscardHandler)), Clock: b.clk, Bg: b.group,
		Log: slog.New(slog.NewTextHandler(&b.journal, nil)), Version: "test"}
}

func (b *bench) closeStore() {
	b.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := b.c.Store.Close(ctx); err != nil {
			b.t.Errorf("Close: %v", err)
		}
	})
}

// restart: Ablage schließen (alles gesichert), d vergeht, wieder öffnen –
// wie ein Neustart des Servers.
func (b *bench) restart(d time.Duration) {
	b.t.Helper()
	b.closeStore()
	b.clk.Advance(d)
	b.open()
}

// configure ändert die Konfiguration (auf einer Kopie, wie ein Neuladen).
func (b *bench) configure(fn func(cfg *config.Config)) {
	c := *b.cfg.Load()
	fn(&c)
	b.cfg.Store(&c)
}

func (b *bench) runtime(fn func(d *model.Runtime)) { b.c.Store.UpdateRuntime(fn) }

// waitPending wartet, bis n Zeitgeber der gestellten Uhr warten (die
// Schleifen des Zeitplans schlafen dann).
func (b *bench) waitPending(n int) {
	b.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for b.clk.Pending() != n {
		if time.Now().After(deadline) {
			b.t.Fatalf("es warten %d statt %d Zeitgeber", b.clk.Pending(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// syncBuffer: ein Journal, das der Test lesen kann.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *syncBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *syncBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// counter zählt die Läufe eines Abschnitts.
type counter struct{ n atomic.Int64 }

func (c *counter) section(token string) Section {
	return func(context.Context, *Watcher, time.Time) string {
		c.n.Add(1)
		return token
	}
}

func (c *counter) get() int { return int(c.n.Load()) }

// contextWithTimeout: die Frist einer Änderung im Test.
func contextWithTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}
