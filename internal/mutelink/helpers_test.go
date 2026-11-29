package mutelink

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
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
	"fwalarm/internal/web"
)

// Prüfstand: Ablage im Speicher, gestellte Uhr, Bark-Attrappe auf 127.0.0.1,
// das Journal in einem Puffer. Alle Keys und Tokens sind erfunden.

// t0: 16.11.2026 14:05 in Berlin – die Zeit der Vergleichsdateien.
var t0 = time.Date(2026, 11, 16, 13, 5, 0, 0, time.UTC)

const (
	annaKey   = "annakey00001"
	annaToken = "annatoken001"
	bertKey   = "bertkey00002"
	statusKey = "statuskey0001"
	muteMax   = 43200
)

var dir = filepath.FromSlash("/daten")

// Zeitgrenzen an der Frist des Links (web.BudgetLink, 2 s) statt am Tempo des
// Rechners: Wer die Frist abwartet, braucht mindestens 2 s – unter 1,9 s hat
// er sie nicht abgewartet; 3 s liegt in der Mitte zwischen einer Frist und
// zweien nacheinander.
const (
	underBudget = 1900 * time.Millisecond
	oneBudget   = 3 * time.Second
)

type barkReq struct {
	Key    string
	Fields url.Values
}

type bench struct {
	t   testing.TB
	c   *core.Core
	fs  *storetest.FaultFS
	cfg atomic.Pointer[config.Config]
	h   web.Handler

	logMu  sync.Mutex
	logBuf bytes.Buffer

	barkMu   sync.Mutex
	barkReqs []barkReq
}

// lockedWriter: das Journal schreibt nebenläufig.
type lockedWriter struct{ b *bench }

func (w lockedWriter) Write(p []byte) (int, error) {
	w.b.logMu.Lock()
	defer w.b.logMu.Unlock()
	return w.b.logBuf.Write(p)
}

func newBench(t testing.TB) *bench { return newBenchOn(t, storetest.New()) }

func newBenchOn(t testing.TB, f *storetest.FaultFS) *bench {
	t.Helper()
	b := &bench{t: t, fs: f}
	log := slog.New(slog.NewTextHandler(lockedWriter{b}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm() // die Attrappe nimmt, was kommt
		b.barkMu.Lock()
		b.barkReqs = append(b.barkReqs, barkReq{Key: strings.TrimPrefix(r.URL.Path, "/"), Fields: r.PostForm})
		b.barkMu.Unlock()
	}))
	t.Cleanup(srv.Close)
	st, _, err := store.Open(dir, f, clock.NewFake(t0), log)
	if err != nil {
		t.Fatal(err)
	}
	group := bg.New(log)
	t.Cleanup(func() {
		if !group.Wait(20 * time.Second) {
			t.Error("Arbeit nebenher endet nicht")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = st.Close(ctx) // ein Test kann das Sichern absichtlich gestört haben
	})
	b.cfg.Store(&config.Config{Timezone: "Europe/Berlin", BarkHost: srv.URL, MuteMaxSeconds: muteMax,
		BarkKeyStatus: statusKey, DashboardUser: "admin", DashboardPasswordHash: "hash"})
	b.c = &core.Core{Cfg: b.cfg.Load, CfgOK: func() bool { return true }, Store: st,
		Bark: bark.New(b.cfg.Load, clock.Real(), log), Clock: clock.NewFake(t0), Bg: group, Log: log, Version: "test"}
	b.h = web.SecurityHeaders(b.c, Handler(b.c))
	return b
}

// journal: was bisher im Journal steht.
func (b *bench) journal() string {
	b.logMu.Lock()
	defer b.logMu.Unlock()
	return b.logBuf.String()
}

func (b *bench) sent() []barkReq {
	b.barkMu.Lock()
	defer b.barkMu.Unlock()
	return slices.Clone(b.barkReqs)
}

// update ändert den festen Zustand am Handler vorbei und wartet, bis die
// Ablage auch das Nachsichern der outbox erledigt hat.
func (b *bench) update(fn func(d *model.State)) {
	b.t.Helper()
	if err := b.c.Store.Update(context.Background(), func(d *model.State) error { fn(d); return nil }); err != nil {
		b.t.Fatal(err)
	}
	b.quiet()
}

func (b *bench) quiet() {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.c.Store.Flush(ctx); err != nil {
		b.t.Fatal(err)
	}
}

// seedAnna: Anna (laut) und Bert, Listen-Version 3.
func (b *bench) seedAnna(mod ...func(a, bb *model.Recipient)) {
	b.t.Helper()
	a := model.Recipient{ID: 1, Key: annaKey, Label: "Anna", MuteToken: annaToken}
	bb := model.Recipient{ID: 2, Key: bertKey, Label: "Bert", MuteToken: "berttoken002"}
	for _, m := range mod {
		m(&a, &bb)
	}
	b.update(func(d *model.State) {
		d.NextID, d.KeysVersion, d.Recipients = 3, 3, []model.Recipient{a, bb}
	})
}

// anna: Annas gespeicherter Eintrag.
func (b *bench) anna() model.Recipient {
	b.t.Helper()
	r := b.c.Store.State().Find(1)
	if r == nil {
		b.t.Fatal("Anna fehlt")
	}
	return *r
}

// call: eine Anfrage an api/mute.php. query ist der rohe Teil nach "?",
// hdr die Kopfzeilen, form (nicht nil) ein urlencodeter Rumpf.
func (b *bench) call(method, query string, hdr map[string]string, form url.Values) *httptest.ResponseRecorder {
	target := "/api/mute.php"
	if query != "" {
		target += "?" + query
	}
	var r *http.Request
	if form != nil {
		r = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	b.h(rec, r)
	return rec
}

// link: GET mit t=<token>&state=<state>.
func (b *bench) link(token, state string, hdr map[string]string) *httptest.ResponseRecorder {
	return b.call(http.MethodGet, url.Values{"t": {token}, "state": {state}}.Encode(), hdr, nil)
}

// browser: so meldet sich ein Browser, der eine Seite öffnet.
var browser = map[string]string{"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"}

// failures: gezählte Fehlversuche aller Absender in der Bremse "mute".
func (b *bench) failures() int {
	n := 0
	for _, e := range b.c.Store.Runtime().Throttle.Mute {
		n += e.Count
	}
	return n
}

// keyEvents: die Verlaufseinträge zu Empfängern (neueste zuerst), nachdem
// alles gesichert ist.
func (b *bench) keyEvents() []model.Entry {
	b.t.Helper()
	b.quiet()
	return b.c.Store.History(100, func(e model.Entry) bool { return strings.HasPrefix(e.Str("event"), "key_") })
}

// waitFor wartet höchstens 5 s darauf, dass ok gilt.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("wartet vergeblich: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Die Antworten, wörtlich aus api/mute.php.
const (
	textOn      = "ok=1\nmuted=1\n"
	textOff     = "ok=1\nmuted=0\n"
	textNoState = "ok=0\nerror=state fehlt (on oder off)\n"
	textUnknown = "ok=0\nerror=unbekannter Empfaenger\n"
	textTooMany = "ok=0\nerror=zu viele Fehlversuche - spaeter erneut\n"
	textPreview = "ok=0\nerror=Vorschau - nichts geaendert\n"
	textStorage = "ok=0\nerror=speichern fehlgeschlagen\n"
)
