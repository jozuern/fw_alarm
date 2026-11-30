package app

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	"fwalarm/internal/watch"
)

// Findet der Server beim Start ein "gestartet" der letzten 15 min mit uid,
// zu dem kein Ergebnis (started_uid) im Verlauf steht, schreibt er
// send_interrupted und warnt den Admin – für JEDEN solchen Versand. Er
// sendet nie selbst nach; ein Eintrag ohne uid zählt nie; ein weiterer
// Neustart meldet denselben Versand nicht noch einmal.
func TestInterruptedSend(t *testing.T) {
	const statusKey = "erfundenerStatusKey1"
	type msg struct{ path, title, body, level string }
	var mu sync.Mutex
	var msgs []msg
	barkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		msgs = append(msgs, msg{r.URL.Path, r.PostForm.Get("title"), r.PostForm.Get("body"), r.PostForm.Get("level")})
		mu.Unlock()
	}))
	t.Cleanup(barkSrv.Close)
	sent := func() []msg { mu.Lock(); defer mu.Unlock(); return slices.Clone(msgs) }

	cfg, err := config.ParseAt([]byte("send_guard_keys = []"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cfg.BarkHost, cfg.BarkKeyStatus = barkSrv.URL, statusKey
	loc := cfg.Location()

	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	log := slog.New(slog.DiscardHandler)
	fs := storetest.New()
	dir := filepath.FromSlash("/daten")
	ago := func(d time.Duration) time.Time { return now.Add(-d) }

	// Vorher (voriger Prozess): vier Versände im Verlauf.
	st, _, err := store.Open(dir, fs, clk, log)
	if err != nil {
		t.Fatal(err)
	}
	alarm := model.NewEntry(model.EvNasAlarmStarted, ago(5*time.Minute), map[string]any{"by": "admin", "resend": 0, "demo": false})
	clear := model.NewEntry(model.EvFalseAlarmStarted, ago(3*time.Minute), map[string]any{"by": "admin", "resend": 0, "demo": true})
	done := model.NewEntry(model.EvNasAlarmStarted, ago(10*time.Minute), map[string]any{"by": "admin", "resend": 0, "demo": false})
	old := model.NewEntry(model.EvNasAlarmStarted, ago(16*time.Minute), map[string]any{"by": "admin", "resend": 0, "demo": false})
	for _, e := range []model.Entry{old, done,
		model.NewEntry(model.EvNasAlarm, ago(9*time.Minute), map[string]any{"by": "admin", "ok": true, "started_uid": done.Str("uid")}),
		alarm, clear} {
		st.Log(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// Ein "gestartet" ohne uid (wie aus einer alten Übernahme).
	histPath := filepath.Join(dir, "history.jsonl")
	hist, _ := fs.Get(histPath)
	line := `{"event":"nas_alarm_started","log_at":` + strconv.FormatInt(ago(time.Minute).Unix(), 10) + `,"by":"admin","resend":0,"demo":false}` + "\n"
	fs.Put(histPath, append(hist, line...))

	start := func() (*core.Core, *store.Store) {
		t.Helper()
		st, _, err := store.Open(dir, fs, clk, log)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := st.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		get := func() *config.Config { return cfg }
		return &core.Core{Cfg: get, CfgOK: func() bool { return true }, Store: st, Bark: bark.New(get, clk, log),
			Clock: clk, Bg: bg.New(log), Log: log}, st
	}

	c, st := start()
	w := watch.New(c, now)
	if n := reportInterrupted(c, w); n != 2 {
		t.Fatalf("%d unterbrochene Versände gefunden, erwartet 2", n)
	}
	entries := st.History(10, func(e model.Entry) bool { return e.Str("event") == model.EvSendInterrupted })
	if len(entries) != 2 {
		t.Fatalf("%d Einträge send_interrupted", len(entries))
	}
	byKind := map[string]model.Entry{}
	for _, e := range entries {
		byKind[e.Str("kind")] = e
	}
	if e := byKind["nas_alarm"]; e == nil || e.Int("started_at") != alarm.Int("log_at") || e.Bool("demo") ||
		e.Str("started_uid") != alarm.Str("uid") {
		t.Errorf("Alarm: %v", e)
	}
	if e := byKind["false_alarm"]; e == nil || e.Int("started_at") != clear.Int("log_at") || !e.Bool("demo") {
		t.Errorf("Entwarnung: %v", e)
	}

	deadline := time.Now().Add(10 * time.Second)
	for len(sent()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // Zeit für eine Anfrage zu viel
	got := sent()
	want := map[string]bool{
		"Ein Alarm von " + ago(5*time.Minute).In(loc).Format("15:04") + " lief beim Neustart des Servers - Ergebnis unbekannt. " +
			"Bitte den Verlauf pruefen und ggf. erneut senden. Der Server sendet nicht von selbst nach.": true,
		"Eine Entwarnung von " + ago(3*time.Minute).In(loc).Format("15:04") + " lief beim Neustart des Servers - Ergebnis unbekannt. " +
			"Bitte den Verlauf pruefen und ggf. erneut senden. Der Server sendet nicht von selbst nach.": true,
	}
	if len(got) != 2 {
		t.Fatalf("%d Anfragen an Bark, erwartet 2: %v", len(got), got)
	}
	for _, m := range got {
		body := m.body
		if i := strings.Index(body, "] "); i > 0 {
			body = body[i+2:]
		}
		if m.path != "/"+statusKey || m.title != "Dashboard: Versand unterbrochen" || m.level == "critical" || !want[body] {
			t.Errorf("Meldung %+v", m)
		}
		delete(want, body)
	}

	// Ein weiterer Neustart: derselbe Versand nicht noch einmal.
	if err := st.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	c, st = start()
	w = watch.New(c, now)
	if n := reportInterrupted(c, w); n != 0 {
		t.Errorf("nach dem zweiten Neustart %d gefunden", n)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(sent()); n != 2 {
		t.Errorf("%d Anfragen an Bark nach dem zweiten Neustart", n)
	}
	_ = st
}

// Ehe die Meldung hinausgeht, stehen der Eintrag send_interrupted und die
// vorgemerkte Meldung auf der Platte (Rest der Durchsicht von Aufgabe 24):
// Ein Absturz gleich nach der Annahme durch Bark meldet denselben Versand
// beim nächsten Start nicht noch einmal.
func TestInterruptedDurableBeforeMessage(t *testing.T) {
	const statusKey = "erfundenerStatusKey1"
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	log := slog.New(slog.DiscardHandler)
	fs := storetest.New()
	dir := filepath.FromSlash("/daten")

	st, _, err := store.Open(dir, fs, clk, log)
	if err != nil {
		t.Fatal(err)
	}
	started := model.NewEntry(model.EvNasAlarmStarted, now.Add(-2*time.Minute), map[string]any{"by": "admin", "resend": 0, "demo": false})
	st.Log(started)
	if err := st.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var seen []string // je Anfrage: was auf der Platte stand
	barkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hist, _ := fs.Get(filepath.Join(dir, "history.jsonl"))
		rt, _ := fs.Get(filepath.Join(dir, "runtime.json"))
		mu.Lock()
		seen = append(seen, strconv.FormatBool(strings.Contains(string(hist), `"event":"send_interrupted"`))+" "+
			strconv.FormatBool(strings.Contains(string(rt), "send_interrupted:"+started.Str("uid"))))
		mu.Unlock()
	}))
	t.Cleanup(barkSrv.Close)

	cfg, err := config.ParseAt([]byte("send_guard_keys = []"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cfg.BarkHost, cfg.BarkKeyStatus = barkSrv.URL, statusKey
	get := func() *config.Config { return cfg }
	st, _, err = store.Open(dir, fs, clk, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	// Die Platte ist langsam: Verlauf und Laufzeitdaten brauchen 300 ms.
	relHist := fs.HangOp(filepath.Join(dir, "history.jsonl"), "AppendSync")
	relRt := fs.HangOp(filepath.Join(dir, "runtime.json.tmp"), "WriteFileSync")
	t.Cleanup(relHist)
	t.Cleanup(relRt)
	time.AfterFunc(300*time.Millisecond, func() { relHist(); relRt() })
	c := &core.Core{Cfg: get, CfgOK: func() bool { return true }, Store: st, Bark: bark.New(get, clk, log),
		Clock: clk, Bg: bg.New(log), Log: log}
	w := watch.New(c, now)
	if n := reportInterrupted(c, w); n != 1 {
		t.Fatalf("%d gefunden", n)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "true true" {
		t.Errorf("auf der Platte, als Bark gefragt wurde (Verlauf, Vormerkung): %v", seen)
	}
}
