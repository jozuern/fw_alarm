package app

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fwalarm/internal/clock"
)

// Die Selbst-Probe ruft GET /index.php über die eigene Adresse aus listen
// (hier der Unix-Socket des Prüfstands) – sie antwortet, solange der Server
// läuft, und nicht mehr, wenn er fort ist.
func TestSelfProbe(t *testing.T) {
	b := newBench(t)
	done, _ := b.start()
	p := newProbe("unix:"+b.http, "probe-token")
	if !p.ok(context.Background()) {
		t.Fatal("die Probe bekommt vom laufenden Server keine Antwort")
	}
	if code, _, errOut := b.run("stop"); code != 0 {
		t.Fatalf("stop: %q", errOut)
	}
	if err := waitEnded(t, done); err != nil {
		t.Fatal(err)
	}
	if p.ok(context.Background()) {
		t.Error("Antwort, obwohl der Server fort ist")
	}

	// TCP: "host:port"; ein Lauschen auf allen Adressen wird über die
	// Loopback-Adresse gefragt.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index.php" || r.Header.Get(probeHeader) != "probe-token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	_, port := splitPort(t, srv.Listener.Addr().String())
	for _, listen := range []string{srv.Listener.Addr().String(), "0.0.0.0:" + port, ":" + port} {
		if !newProbe(listen, "probe-token").ok(context.Background()) {
			t.Errorf("listen = %q: keine Antwort", listen)
		}
	}
	// Ein Server, der mit 5xx antwortet, gilt nicht als gesund.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	t.Cleanup(bad.Close)
	if newProbe(bad.Listener.Addr().String(), "x").ok(context.Background()) {
		t.Error("503 zählt als Antwort")
	}
}

func splitPort(t *testing.T, addr string) (string, string) {
	t.Helper()
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			return addr[:i], addr[i+1:]
		}
	}
	t.Fatalf("Adresse ohne Port: %s", addr)
	return "", ""
}

// Alle 30 s die Probe; WATCHDOG=1 nur, wenn sie antwortet (Uhr gestellt).
func TestWatchdogOnlyWhileProbeAnswers(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC))
	var answers atomic.Bool
	answers.Store(true)
	var mu sync.Mutex
	var sent []string
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		runWatchdog(ctx, clk, slog.New(slog.DiscardHandler),
			func(context.Context) bool { return answers.Load() },
			func(s string) error { mu.Lock(); sent = append(sent, s); mu.Unlock(); return nil })
	}()
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(sent) }
	step := func(want int) {
		t.Helper()
		waitTimers(t, clk, 1)
		clk.Advance(30 * time.Second)
		deadline := time.Now().Add(5 * time.Second)
		for count() < want && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		if got := count(); got != want {
			t.Fatalf("%d Meldungen, erwartet %d", got, want)
		}
	}
	waitTimers(t, clk, 1)
	if count() != 0 {
		t.Fatal("WATCHDOG vor der ersten Probe")
	}
	step(1)
	answers.Store(false)
	step(1)
	step(1)
	answers.Store(true)
	step(2)
	cancel()
	<-ended
	for _, s := range sent {
		if s != "WATCHDOG=1" {
			t.Errorf("gemeldet %q", s)
		}
	}
}
