package alive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// Prüfstand: Ablage im Speicher, gestellte Uhr, kein Bark (alive.php sendet
// nie). Tokens erfunden.

var t0 = time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)

const (
	watcherToken = "waechter-token-123"
	machineToken = "box-token-456"
)

var dir = filepath.FromSlash("/daten")

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type bench struct {
	t     testing.TB
	fs    *storetest.FaultFS
	clk   *clock.Fake
	cfg   atomic.Pointer[config.Config]
	c     *core.Core
	start time.Time
	h     web.Handler
}

func newBench(t testing.TB) *bench {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	b := &bench{t: t, fs: storetest.New(), clk: clock.NewFake(t0), start: t0}
	st, _, err := store.Open(dir, b.fs, b.clk, log)
	if err != nil {
		t.Fatal(err)
	}
	group := bg.New(log)
	t.Cleanup(func() {
		group.Wait(10 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		b.fs.Heal()
		if err := st.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	b.cfg.Store(&config.Config{Timezone: "Europe/Berlin", BarkHost: "http://127.0.0.1:1", BarkKeyStatus: "statuskey0001",
		MachineTokenSHA256: hashOf(machineToken), WatcherTokenSHA256: hashOf(watcherToken)})
	b.c = &core.Core{Cfg: b.cfg.Load, CfgOK: func() bool { return true }, Store: st,
		Bark: bark.New(b.cfg.Load, clock.Real(), log), Clock: b.clk, Bg: group, Log: log, Version: "test"}
	b.h = web.SecurityHeaders(b.c, Handler(b.c, b.start))
	return b
}

func (b *bench) configure(fn func(c *config.Config)) {
	c := *b.cfg.Load()
	fn(&c)
	b.cfg.Store(&c)
}

// call schickt eine Anfrage; form nil = ohne Rumpf.
func (b *bench) call(method, query string, form url.Values) *httptest.ResponseRecorder {
	b.t.Helper()
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	r := httptest.NewRequest(method, "/api/alive.php?"+query, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	b.h(w, r)
	return w
}

// knock: ein gültiger Aufruf des Außen-Wächters, Felder dazu.
func (b *bench) knock(extra ...string) *httptest.ResponseRecorder {
	b.t.Helper()
	form := url.Values{"token": {watcherToken}, "nonce": {"n1"}}
	for i := 0; i+1 < len(extra); i += 2 {
		form.Set(extra[i], extra[i+1])
	}
	return b.call(http.MethodPost, "", form)
}

func kv(body string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		k, v, _ := strings.Cut(line, "=")
		out[k] = v
	}
	return out
}

// Die Antwort wie PHP api/alive.php: nicht eingerichtet oder dasselbe Token
// wie die Box → 404 ohne Rumpf (für jede Methode); kein POST, kein oder ein
// falsches Token → 403 FORBIDDEN; sonst sieben Zeilen Klartext in fester
// Reihenfolge, nicht zwischenspeicherbar. Die Nonce: nur Buchstaben und
// Ziffern, höchstens 64.
func TestAliveAnswer(t *testing.T) {
	b := newBench(t)
	b.clk.Advance(42 * time.Second)

	r := b.knock("nonce", "abc123")
	want := "ok=1\nnonce=abc123\nstored=1\nbox_age_s=-1\ncron_age_s=42\ncron_configured=1\nnas_send_failed=0\n"
	if r.Code != 200 || r.Body.String() != want {
		t.Fatalf("frisch: %d %q", r.Code, r.Body.String())
	}
	if ct := r.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type %q", ct)
	}
	if cc := r.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control %q", cc)
	}
	if ow := b.c.Store.Runtime().Watcher; ow == nil || ow.SeenAt != b.clk.Now().Unix() || ow.BarkFailedAt != 0 {
		t.Errorf("gemerkt: %+v", ow)
	}

	// GET, kein/leeres/falsches Token, das der Box, Token nur in der Adresse.
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"GET":             b.call(http.MethodGet, "", nil),
		"GET mit Token":   b.call(http.MethodGet, "token="+watcherToken, nil),
		"kein Token":      b.call(http.MethodPost, "", url.Values{"nonce": {"n1"}}),
		"leeres Token":    b.call(http.MethodPost, "", url.Values{"token": {""}}),
		"falsches Token":  b.call(http.MethodPost, "", url.Values{"token": {"falsch"}}),
		"Token der Box":   b.call(http.MethodPost, "", url.Values{"token": {machineToken}}),
		"Token in Query":  b.call(http.MethodPost, "token="+watcherToken, url.Values{"nonce": {"n1"}}),
		"Token als Liste": b.call(http.MethodPost, "", url.Values{"token[]": {watcherToken}}),
		"PUT":             b.call(http.MethodPut, "", url.Values{"token": {watcherToken}}),
	} {
		// Inhaltstyp wie PHP (gefunden im Gleichlauf beider Fassungen): dessen Standard text/html.
		if rec.Code != 403 || rec.Body.String() != "FORBIDDEN" || rec.Header().Get("Content-Type") != "text/html; charset=UTF-8" {
			t.Errorf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
	}

	// Nonce: gefiltert, dann gekürzt; eine Liste ist in PHP der Text "Array".
	if got := kv(b.knock("nonce", "ab-_.!cd"+strings.Repeat("x", 100)).Body.String())["nonce"]; got != "abcd"+strings.Repeat("x", 60) {
		t.Errorf("lange Nonce %q", got)
	}
	forged := b.knock("nonce", "n1\nok=0\nstored=9").Body.String()
	if kv(forged)["nonce"] != "n1ok0stored9" || strings.Count(forged, "\n") != 7 {
		t.Errorf("gefälschte Zeilen: %q", forged)
	}
	if got := kv(b.call(http.MethodPost, "", url.Values{"token": {watcherToken}, "nonce[]": {"x"}}).Body.String())["nonce"]; got != "Array" {
		t.Errorf("Nonce als Liste %q", got)
	}
	if got := b.call(http.MethodPost, "", url.Values{"token": {watcherToken}}).Body.String(); !strings.HasPrefix(got, "ok=1\nnonce=\nstored=1\n") {
		t.Errorf("ohne Nonce %q", got)
	}

	// Box, letzter voller Lauf, Status-Key, gescheiterte Meldung.
	b.c.Store.UpdateRuntime(func(d *model.Runtime) {
		d.Box = &model.BoxStatus{SeenAt: b.clk.Now().Unix() - 500}
		d.Watch.LastRunAt = b.clk.Now().Unix() - 30
		d.Watch.LastSendOkAt, d.Watch.LastSendFailedAt = 5, 7
	})
	got := kv(b.knock().Body.String())
	if got["box_age_s"] != "500" || got["cron_age_s"] != "30" || got["nas_send_failed"] != "1" {
		t.Errorf("Alter: %v", got)
	}
	// Ein Lauf vor dem Start, ohne Auszeit (silence_from älter): sein Alter –
	// ein bloßer Neustart setzt die Zählung nicht zurück.
	b.c.Store.UpdateRuntime(func(d *model.Runtime) {
		d.Watch.LastRunAt, d.SilenceFrom = b.clk.Now().Unix()-1000, b.clk.Now().Unix()-5000
	})
	if got := kv(b.knock().Body.String())["cron_age_s"]; got != "1000" {
		t.Errorf("Lauf vor einem Neustart: cron_age_s=%s, erwartet 1000", got)
	}
	// Nach einer Auszeit (silence_from = Start danach): ab dem Start, 42 s.
	b.c.Store.UpdateRuntime(func(d *model.Runtime) { d.SilenceFrom = t0.Unix() })
	if got := kv(b.knock().Body.String())["cron_age_s"]; got != "42" {
		t.Errorf("Lauf vor einer Auszeit: cron_age_s=%s, erwartet 42 (seit dem Start)", got)
	}
	b.c.Store.UpdateRuntime(func(d *model.Runtime) { d.SilenceFrom = 0 })
	for _, tc := range []struct{ ok, failed int64 }{{7, 5}, {7, 7}, {7, 0}, {0, 0}} {
		b.c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.LastSendOkAt, d.Watch.LastSendFailedAt = tc.ok, tc.failed })
		if got := kv(b.knock().Body.String())["nas_send_failed"]; got != "0" {
			t.Errorf("ok %d, gescheitert %d: nas_send_failed=%s", tc.ok, tc.failed, got)
		}
	}
	// Status und Lauf in der Zukunft: 0, nie negativ.
	b.c.Store.UpdateRuntime(func(d *model.Runtime) {
		d.Box.SeenAt = b.clk.Now().Unix() + 50
		d.Watch.LastRunAt = b.clk.Now().Unix() + 50
	})
	if got := kv(b.knock().Body.String()); got["box_age_s"] != "0" || got["cron_age_s"] != "0" {
		t.Errorf("Zukunft: %v", got)
	}
	for _, key := range []string{"", "   "} {
		b.configure(func(c *config.Config) { c.BarkKeyStatus = key })
		if got := kv(b.knock().Body.String())["cron_configured"]; got != "0" {
			t.Errorf("Status-Key %q: cron_configured=%s", key, got)
		}
	}

	// bark_failed_at: wie PHP (int), Zukunft auf jetzt, negativ 0; eine Liste
	// ist in PHP 1.
	now := b.clk.Now().Unix()
	for in, want := range map[string]int64{
		"1794834000": 1794834000, "99999999999": now, "-5": 0, "kaputt": 0, "12abc": 12, " 1e3": 1000, "": 0,
	} {
		b.knock("bark_failed_at", in)
		if ow := b.c.Store.Runtime().Watcher; ow.BarkFailedAt != want {
			t.Errorf("bark_failed_at %q: %d, erwartet %d", in, ow.BarkFailedAt, want)
		}
	}
	b.call(http.MethodPost, "", url.Values{"token": {watcherToken}, "bark_failed_at[]": {"9"}})
	if ow := b.c.Store.Runtime().Watcher; ow.BarkFailedAt != 1 {
		t.Errorf("bark_failed_at als Liste: %d", ow.BarkFailedAt)
	}
	b.knock()
	if ow := b.c.Store.Runtime().Watcher; ow.BarkFailedAt != 0 {
		t.Errorf("ohne bark_failed_at: %d", ow.BarkFailedAt)
	}

	// Nicht eingerichtet, oder derselbe Hash wie die Box (auch groß und mit
	// Leerraum): 404 ohne Rumpf – für jede Methode und jedes Token. Nichts
	// gemerkt.
	before := *b.c.Store.Runtime().Watcher
	b.clk.Advance(time.Minute)
	for _, hash := range []string{"", "  ", hashOf(machineToken), "  " + strings.ToUpper(hashOf(machineToken)) + " "} {
		b.configure(func(c *config.Config) { c.WatcherTokenSHA256 = hash })
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"GET":           b.call(http.MethodGet, "", nil),
			"POST":          b.knock(),
			"Token der Box": b.call(http.MethodPost, "", url.Values{"token": {machineToken}}),
		} {
			if rec.Code != 404 || rec.Body.Len() != 0 {
				t.Errorf("Hash %q, %s: %d %q", hash, name, rec.Code, rec.Body.String())
			}
		}
	}
	if after := *b.c.Store.Runtime().Watcher; after != before {
		t.Errorf("abgewiesene Aufrufe gemerkt: %+v → %+v", before, after)
	}
	// Der Hash darf groß und mit Leerraum in der Konfiguration stehen.
	b.configure(func(c *config.Config) { c.WatcherTokenSHA256 = " " + strings.ToUpper(hashOf(watcherToken)) + "\t" })
	if r := b.knock(); r.Code != 200 {
		t.Errorf("großer Hash: %d", r.Code)
	}
}

// stored meldet das letzte Sichern der flüchtigen Daten: Scheitert es, sagt
// der NÄCHSTE Aufruf stored=0 (der Aufruf selbst wartet nie auf die Platte);
// geht es wieder, stored=1. ok=1 in jedem Fall.
func TestAliveStoredFollowsLastSave(t *testing.T) {
	b := newBench(t)
	tmp := filepath.Join(dir, "runtime.json.tmp")
	b.fs.Fail(tmp, errors.New("Platte voll"))
	if r := b.knock(); kv(r.Body.String())["stored"] != "1" || r.Code != 200 {
		t.Fatalf("vor dem ersten gescheiterten Sichern: %q", r.Body.String())
	}
	flush(t, b, false)
	got := kv(b.knock().Body.String())
	if got["ok"] != "1" || got["stored"] != "0" {
		t.Errorf("nach dem gescheiterten Sichern: %v", got)
	}
	b.fs.Fail(tmp, nil)
	flush(t, b, true)
	if got := kv(b.knock().Body.String())["stored"]; got != "1" {
		t.Errorf("wieder gesichert: stored=%s", got)
	}
}

// flush: bis das letzte Sichern durch ist (ok = es muss gelingen).
func flush(t testing.TB, b *bench, ok bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.c.Store.Flush(ctx); (err == nil) != ok {
		t.Fatalf("Flush: %v", err)
	}
}

// Ein Aufruf wartet nie: auch nicht, wenn die Platte hängt.
func TestAliveNeverWaits(t *testing.T) {
	b := newBench(t)
	release := b.fs.Hang(filepath.Join(dir, "runtime.json.tmp"))
	defer release()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- b.knock() }()
	select {
	case r := <-done:
		if r.Code != 200 {
			t.Errorf("%d", r.Code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("alive.php wartet auf die hängende Platte")
	}
}
