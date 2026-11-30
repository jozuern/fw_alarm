package app

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/core"
	"fwalarm/internal/web"
)

// newTestAccessLog: Zugriffsprotokoll in out, Uhr gestellt (Zeit fest, Dauer 0).
func newTestAccessLog(t *testing.T, out *syncBuffer) (*accessLog, *clock.Fake) {
	t.Helper()
	clk := clock.NewFake(time.Date(2026, 11, 30, 9, 15, 0, 0, time.UTC))
	a := newAccessLog(out, clk, func() *time.Location { return time.UTC }, "probe-token")
	t.Cleanup(func() { a.stop(5 * time.Second) })
	return a, clk
}

// waitLines wartet, bis out n Zeilen hat.
func waitLines(t *testing.T, out *syncBuffer, n int) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		text := out.String()
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		if text != "" && len(lines) >= n {
			return lines
		}
		if time.Now().After(deadline) {
			t.Fatalf("nur %q, erwartet %d Zeilen", text, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// Der Kurzbefehl-Link trägt geheime Tokens in der Query: Im Protokoll steht
// nur der Pfad. bridge=1 bei X-FW-Bridge; die Selbst-Probe steht nicht darin.
func TestAccessLogHasNoQuery(t *testing.T) {
	var out syncBuffer
	a, _ := newTestAccessLog(t, &out)
	h := a.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status.php" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("FORBIDDEN"))
			return
		}
		_, _ = w.Write([]byte("ok=1"))
	}))

	probe := httptest.NewRequest(http.MethodGet, "/index.php", nil)
	probe.Header.Set(probeHeader, "probe-token")
	h.ServeHTTP(httptest.NewRecorder(), probe)

	r := httptest.NewRequest(http.MethodGet, "/api/mute.php?t=SECRET&state=on", nil)
	r.Header.Set("User-Agent", `Kurz"befehl/1`)
	h.ServeHTTP(httptest.NewRecorder(), r)

	r = httptest.NewRequest(http.MethodPost, "/api/status.php", strings.NewReader("token=GEHEIM"))
	r.Header.Set("X-FW-Bridge", "1")
	r.Header.Set("User-Agent", "ESP32HTTPClient")
	h.ServeHTTP(httptest.NewRecorder(), r)

	// Eine falsche Probe-Kennung steht im Protokoll wie jede Anfrage.
	fake := httptest.NewRequest(http.MethodGet, "/index.php", nil)
	fake.Header.Set(probeHeader, "geraten")
	h.ServeHTTP(httptest.NewRecorder(), fake)

	lines := waitLines(t, &out, 3)
	want := []string{
		`2026-11-30T09:15:00Z "GET /api/mute.php" 200 0ms bridge=0 "Kurz\"befehl/1"`,
		`2026-11-30T09:15:00Z "POST /api/status.php" 403 0ms bridge=1 "ESP32HTTPClient"`,
		`2026-11-30T09:15:00Z "GET /index.php" 200 0ms bridge=0 ""`,
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("Protokoll\n got %q\nwant %q", lines, want)
	}
	if strings.Contains(out.String(), "SECRET") || strings.Contains(out.String(), "GEHEIM") {
		t.Errorf("Geheimnis im Protokoll: %s", out.String())
	}
}

// blockingWriter hält jedes Schreiben an, bis open geschlossen ist.
type blockingWriter struct {
	open chan struct{}
	out  syncBuffer
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	<-b.open
	return b.out.Write(p)
}

// Hängt die Ausgabe (journald), verwirft das Protokoll Zeilen, statt eine
// Anfrage aufzuhalten – und sagt danach, wie viele.
func TestAccessLogDropsInsteadOfBlocking(t *testing.T) {
	bw := &blockingWriter{open: make(chan struct{})}
	clk := clock.NewFake(time.Date(2026, 11, 30, 9, 15, 0, 0, time.UTC))
	a := newAccessLog(bw, clk, func() *time.Location { return time.UTC }, "probe-token")
	h := a.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	const n = accessQueue + 500
	finished := make(chan struct{})
	go func() {
		for range n {
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/manifest.json", nil))
		}
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Anfragen warten auf das Protokoll")
	}
	close(bw.open)
	a.stop(10 * time.Second)
	text := bw.out.String()
	got := strings.Count(text, `"GET /manifest.json" 200`)
	m := regexp.MustCompile(`Zugriffsprotokoll: (\d+) Zeilen verworfen`).FindAllStringSubmatch(text, -1)
	dropped := 0
	for _, x := range m {
		var k int
		for _, c := range x[1] {
			k = k*10 + int(c-'0')
		}
		dropped += k
	}
	if got+dropped != n || dropped < 400 || got > accessQueue+1 {
		t.Errorf("geschrieben %d, verworfen %d, gesamt erwartet %d", got, dropped, n)
	}
}

// Ein Handler, der mit einem Laufzeitfehler endet, antwortet 500; im
// Journal stehen Art und Stapel, nie Felder der Anfrage – auch nicht im
// Zugriffsprotokoll.
func TestHandlerPanicIs500(t *testing.T) {
	var journal, access syncBuffer
	log := slog.New(slog.NewTextHandler(&journal, nil))
	rt := web.NewRouter(&core.Core{Log: log})
	rt.Handle("/dashboard_api.php", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		panic("kaputt: " + r.PostForm.Get("label"))
	})
	a, _ := newTestAccessLog(t, &access)
	srv := httptest.NewServer(a.wrap(newInflight().wrap(rt)))
	t.Cleanup(srv.Close)
	resp, err := http.PostForm(srv.URL+"/dashboard_api.php?action=keys_add", url.Values{"label": {"Feldwert-Geheim"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 500 {
		t.Errorf("Status %d", resp.StatusCode)
	}
	lines := waitLines(t, &access, 1)
	if !strings.Contains(lines[0], `"POST /dashboard_api.php" 500 `) {
		t.Errorf("Zugriffsprotokoll %q", lines[0])
	}
	j := journal.String()
	if !strings.Contains(j, "Laufzeitfehler in einer Anfrage abgefangen") || !strings.Contains(j, "stapel=") {
		t.Errorf("Journal ohne den Laufzeitfehler: %s", j)
	}
	for _, secret := range []string{"Feldwert-Geheim", "keys_add"} {
		if strings.Contains(j+access.String(), secret) {
			t.Errorf("%q im Journal oder Protokoll:\n%s\n%s", secret, j, access.String())
		}
	}
}
