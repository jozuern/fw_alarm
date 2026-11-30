package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fwalarm/internal/bg"
	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

// stubServer steht für den http.Server beim Beenden: Shutdown wartet, bis
// release geschlossen ist oder ctx endet.
type stubServer struct {
	release chan struct{}
	closed  atomic.Bool
}

func (s *stubServer) Shutdown(ctx context.Context) error {
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *stubServer) Close() error { s.closed.Store(true); return nil }

func doneServer() *stubServer {
	s := &stubServer{release: make(chan struct{})}
	close(s.release)
	return s
}

func closedChan() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// waitTimers wartet, bis die gestellte Uhr mindestens n Zeitgeber hat.
func waitTimers(t *testing.T, clk *clock.Fake, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for clk.Pending() < n {
		if time.Now().After(deadline) {
			t.Fatalf("nur %d Zeitgeber, erwartet %d", clk.Pending(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// Arbeit nebenher (Meldungen nach der Antwort, Core.Bg) wird beim Beenden
// abgewartet – das Beenden geht erst weiter, wenn sie fertig ist.
func TestShutdownWaitsForBackground(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC))
	log := slog.New(slog.DiscardHandler)
	group := bg.New(log)
	release := make(chan struct{})
	var finished atomic.Bool
	group.Go("Meldung nach der Antwort", func() {
		<-release
		finished.Store(true)
	})
	srv := doneServer()
	done := make(chan bool, 1)
	go func() {
		done <- drain(drainParts{clk: clk, log: log, watch: closedChan(), srv: srv, handlers: newInflight(), bg: group})
	}()
	waitTimers(t, clk, 1)
	clk.Advance(10 * time.Second)
	select {
	case <-done:
		t.Fatal("Beenden ging weiter, während Arbeit nebenher lief")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case ok := <-done:
		if !ok || !finished.Load() {
			t.Errorf("ok=%v, fertig=%v", ok, finished.Load())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Beenden wartet nach dem Ende der Arbeit weiter")
	}
	if srv.closed.Load() {
		t.Error("HTTP hart geschlossen, obwohl alles rechtzeitig fertig war")
	}
}

// Eine Arbeit, die nie endet, hält das Beenden höchstens 40 s auf (Uhr
// gestellt); danach wird HTTP hart geschlossen.
func TestShutdownLimit(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC))
	log := slog.New(slog.DiscardHandler)
	group := bg.New(log)
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	group.Go("hängt", func() { <-never })
	srv := doneServer()
	done := make(chan bool, 1)
	go func() {
		done <- drain(drainParts{clk: clk, log: log, watch: closedChan(), srv: srv, handlers: newInflight(), bg: group})
	}()
	waitTimers(t, clk, 1)
	clk.Advance(39 * time.Second)
	select {
	case <-done:
		t.Fatal("Beenden vor 40 s")
	case <-time.After(50 * time.Millisecond):
	}
	clk.Advance(time.Second)
	select {
	case ok := <-done:
		if ok {
			t.Error("eine hängende Arbeit galt als fertig")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Beenden nach 40 s noch nicht weiter")
	}
	if !srv.closed.Load() {
		t.Error("HTTP nach der Frist nicht hart geschlossen")
	}

	// Ein Handler, der nach der Frist noch läuft, wird kurz (2 s) abgewartet –
	// dann geht es weiter, auch wenn er nicht endet.
	handlers := newInflight()
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	running := make(chan struct{})
	go handlers.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(running)
		<-stuck
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	<-running
	clk2 := clock.NewFake(clk.Now())
	slow := &stubServer{release: make(chan struct{})}
	go func() {
		done <- drain(drainParts{clk: clk2, log: log, watch: closedChan(), srv: slow, handlers: handlers, bg: bg.New(log)})
	}()
	waitTimers(t, clk2, 1)
	clk2.Advance(40 * time.Second)
	waitTimers(t, clk2, 1) // die Nachfrist für den Handler
	select {
	case <-done:
		t.Fatal("ein laufender Handler wurde nach der Frist nicht abgewartet")
	case <-time.After(50 * time.Millisecond):
	}
	clk2.Advance(2 * time.Second)
	select {
	case ok := <-done:
		if ok {
			t.Error("ein hängender Handler galt als fertig")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Nachfrist endet nicht")
	}
}

// Ein laufender "Alarm an alle" endet beim Beenden: Der Empfänger antwortet
// erst nach 2 s – fw-alarm stop kehrt erst zurück, wenn er bedient ist und
// das Ergebnis im Verlauf steht, und die Antwort an den Browser geht hinaus.
func TestShutdownWaitsForBroadcast(t *testing.T) {
	const (
		hash      = "$2y$04$r60I68m5mVq98EDvnpGXGeS1SZtBd2wWlr0dy0MuX73YPDZ27VzZy"
		alarmKey  = "erfundenerAlarmKey01"
		sessionID = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" // 32 Bytes, URL-sicheres Base64
	)
	var served atomic.Int64
	var servedAt atomic.Int64
	arrived := make(chan struct{}, 4)
	bark := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		time.Sleep(2 * time.Second)
		served.Add(1)
		servedAt.Store(time.Now().UnixNano())
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(bark.Close)

	b := newBench(t)
	setCfg := func(c *config.Config) {
		c.BarkHost = bark.URL
		c.DashboardUser, c.DashboardPasswordHash = "admin", hash
	}
	b.writeConfig(setCfg)
	cfg, err := config.ParseAt(b.configText(setCfg), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Vorher: ein Empfänger und eine angemeldete Sitzung.
	if err := os.MkdirAll(b.state, 0o700); err != nil {
		t.Fatal(err)
	}
	st, _, err := store.Open(b.state, store.OSFS(), clock.Real(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := st.Update(ctx, func(d *model.State) error {
		d.Recipients = append(d.Recipients, model.Recipient{ID: d.AllocateID(), Key: alarmKey, Label: "Anna", MuteToken: model.NewMuteToken()})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	st.UpdateSessions(func(d *model.Sessions) {
		d.Sessions[sha256Hex(sessionID)] = model.Session{User: "admin", Role: "admin", CSRF: "c",
			AuthStamp: cfg.AuthStamp("admin"), CreatedAt: now, LastSeen: now}
	})
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}

	done, logs := b.start()
	type answer struct {
		status int
		body   string
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		form := url.Values{"action": {"alarm"}, "expect_demo": {"0"}, "csrf": {"c"}}
		req, _ := http.NewRequest(http.MethodPost, "http://fw-alarm/dashboard_api.php", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("CF-Connecting-IP", "192.0.2.10")
		req.AddCookie(&http.Cookie{Name: "boss925_dashboard", Value: sessionID})
		resp, err := b.httpClient().Do(req)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		var sb strings.Builder
		_, err = io.Copy(&sb, resp.Body)
		answered <- answer{status: resp.StatusCode, body: sb.String(), err: err}
	}()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatalf("der Alarm erreicht Bark nicht\n%s", logs)
	}
	if code, _, errOut := b.run("stop"); code != 0 {
		t.Fatalf("stop: %q", errOut)
	}
	stopReturned := time.Now().UnixNano()
	if err := waitEnded(t, done); err != nil {
		t.Fatalf("Serve: %v\n%s", err, logs)
	}
	if served.Load() != 1 || servedAt.Load() > stopReturned {
		t.Fatalf("Empfänger bedient: %d (vor dem Ende von stop: %v)", served.Load(), servedAt.Load() <= stopReturned)
	}
	a := <-answered
	if a.err != nil || a.status != 200 || !strings.Contains(a.body, `"ok":true`) {
		t.Errorf("Antwort an den Browser: %d %q %v", a.status, a.body, a.err)
	}
	hist, err := os.ReadFile(filepath.Join(b.state, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(hist), `"event":"nas_alarm"`) || !strings.Contains(string(hist), `"started_uid"`) {
		t.Errorf("Ergebnis nicht im Verlauf:\n%s", hist)
	}
}

// inflight zählt laufende Handler; idle schließt, sobald keiner mehr läuft.
func TestInflight(t *testing.T) {
	f := newInflight()
	select {
	case <-f.idle():
	default:
		t.Fatal("ohne Anfrage nicht leer")
	}
	var wg sync.WaitGroup
	in, out := make(chan struct{}), make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		f.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { close(in); <-out })).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	<-in
	ch := f.idle()
	select {
	case <-ch:
		t.Fatal("leer, obwohl ein Handler läuft")
	default:
	}
	close(out)
	wg.Wait()
	<-ch
}

// sha256Hex: der Schlüssel einer Sitzung in sessions.json.
func sha256Hex(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

// recordingServer meldet, wann Shutdown begann.
type recordingServer struct {
	stubServer
	once   sync.Once
	called chan struct{}
}

func (s *recordingServer) Shutdown(ctx context.Context) error {
	s.once.Do(func() { close(s.called) })
	return s.stubServer.Shutdown(ctx)
}

// Beenden nimmt sofort keine neuen Verbindungen mehr an – auch solange der
// Prüf-Lauf noch zu Ende läuft (Rest der Durchsicht von Aufgabe 24: srv.Shutdown
// kam erst nach dem Prüf-Lauf, HTTP nahm bis dahin weiter an). Beides zusammen
// höchstens 40 s.
func TestShutdownStopsAcceptingFirst(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC))
	log := slog.New(slog.DiscardHandler)
	srv := &recordingServer{stubServer: stubServer{release: make(chan struct{})}, called: make(chan struct{})}
	watch := make(chan struct{})
	done := make(chan bool, 1)
	go func() {
		done <- drain(drainParts{clk: clk, log: log, watch: watch, srv: srv, handlers: newInflight(), bg: bg.New(log)})
	}()
	select {
	case <-srv.called:
	case <-time.After(10 * time.Second):
		t.Fatal("Shutdown beginnt erst nach dem Prüf-Lauf")
	}
	close(watch)
	select {
	case <-done:
		t.Fatal("Beenden ging weiter, während offene Anfragen liefen")
	case <-time.After(50 * time.Millisecond):
	}
	close(srv.release)
	select {
	case ok := <-done:
		if !ok || srv.closed.Load() {
			t.Errorf("ok=%v, hart geschlossen=%v", ok, srv.closed.Load())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Beenden endet nicht")
	}

	// Ein Prüf-Lauf, der nie endet: nach 40 s hart zu, Shutdown lief da schon.
	clk2 := clock.NewFake(clk.Now())
	srv2 := &recordingServer{stubServer: *doneServer(), called: make(chan struct{})}
	never := make(chan struct{})
	go func() {
		done <- drain(drainParts{clk: clk2, log: log, watch: never, srv: srv2, handlers: newInflight(), bg: bg.New(log)})
	}()
	<-srv2.called
	waitTimers(t, clk2, 1)
	clk2.Advance(40 * time.Second)
	select {
	case ok := <-done:
		if ok || !srv2.closed.Load() {
			t.Errorf("ok=%v, hart geschlossen=%v", ok, srv2.closed.Load())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Beenden nach 40 s noch nicht weiter")
	}
}
