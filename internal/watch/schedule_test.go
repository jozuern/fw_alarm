package watch

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fwalarm/internal/config"
)

// startRun lässt den Zeitplan laufen, bis der Test endet (dann: beenden und
// abwarten), und wartet, bis seine beiden Schleifen schlafen.
func (b *bench) startRun(w *Watcher) (stop func()) {
	b.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				b.t.Error("Run endet nicht")
			}
		})
	}
	b.t.Cleanup(stop)
	b.waitPending(2) // Lebenszeichen und Zeitplan
	return stop
}

// step: d vergeht; danach schlafen beide Schleifen wieder (alles, was fällig
// war, ist erledigt). d höchstens eine Minute: Was während eines Advance neu
// gestellt wird, löst erst das nächste aus.
func (b *bench) step(d time.Duration) {
	b.t.Helper()
	b.waitPending(2)
	b.clk.Advance(d)
	b.waitPending(2)
}

// Der erste volle Lauf 60 s nach dem Start, dann alle check_interval_seconds
// (hier 900 s) – davor keiner.
func TestScheduleFirstFullRun(t *testing.T) {
	b := newBench(t)
	w := New(b.c, t0)
	var full counter
	w.AddFull(full.section("VOLL"))
	b.startRun(w)

	b.step(59 * time.Second)
	if full.get() != 0 {
		t.Fatalf("vor 60 s: %d Läufe", full.get())
	}
	b.step(time.Second)
	if full.get() != 1 {
		t.Fatalf("bei 60 s: %d Läufe", full.get())
	}
	if rt := b.c.Store.Runtime(); rt.Watch.LastRunAt != t0.Add(60*time.Second).Unix() || rt.Watch.LastRunLine != "VOLL" {
		t.Errorf("Merker des Laufs: %d %q", rt.Watch.LastRunAt, rt.Watch.LastRunLine)
	}
	for range 14 { // bis 900 s: nur der Minutentakt
		b.step(time.Minute)
	}
	if full.get() != 1 {
		t.Fatalf("bei 900 s: %d Läufe", full.get())
	}
	b.step(time.Minute) // 960 s = 60 s + 900 s
	if full.get() != 2 {
		t.Fatalf("bei 960 s: %d Läufe", full.get())
	}
	if !strings.Contains(b.journal.String(), "zeile=VOLL") {
		t.Errorf("die Zeile steht nicht im Journal:\n%s", b.journal.String())
	}
}

// Ein Abschnitt des Minutentakts läuft jede Minute dazwischen, ein
// Abschnitt des vollen Laufs nur im vollen Lauf – in der Minute eines vollen
// Laufs entfällt der Minutentakt (der volle Lauf prüft dasselbe).
func TestMinuteTick(t *testing.T) {
	b := newBench(t)
	b.configure(func(c *config.Config) { c.CheckIntervalSeconds = 300 })
	w := New(b.c, t0)
	var full, minute counter
	w.AddFull(full.section("VOLL"))
	w.AddMinute(minute.section("MINUTE"))
	b.startRun(w)

	b.step(time.Minute) // 60 s: voller Lauf
	if full.get() != 1 || minute.get() != 0 {
		t.Fatalf("bei 60 s: voll %d, Minute %d", full.get(), minute.get())
	}
	for i := 1; i <= 4; i++ { // 120…300 s
		b.step(time.Minute)
		if full.get() != 1 || minute.get() != i {
			t.Fatalf("Minute %d: voll %d, Minute %d", i+1, full.get(), minute.get())
		}
	}
	b.step(time.Minute) // 360 s: voller Lauf
	if full.get() != 2 || minute.get() != 4 {
		t.Fatalf("bei 360 s: voll %d, Minute %d", full.get(), minute.get())
	}
	// Ein Minutentakt schreibt keinen Merker des vollen Laufs.
	b.step(time.Minute)
	if got := b.c.Store.Runtime().Watch.LastRunAt; got != t0.Add(360*time.Second).Unix() {
		t.Errorf("last_run_at %d", got)
	}
}

// Läufe überschneiden sich nie: Eine zweite Anforderung während eines
// laufenden wartet auf ihn und bekommt dieselbe Zeile; die Abschnitte liefen
// einmal. Ein Minutentakt währenddessen entfällt.
func TestRunsNeverOverlap(t *testing.T) {
	b := newBench(t)
	w := New(b.c, t0)
	entered := make(chan struct{})
	release := make(chan struct{})
	var runs, minute counter
	w.AddFull(func(context.Context, *Watcher, time.Time) string {
		if runs.n.Add(1) == 1 {
			close(entered)
			<-release
		}
		return "EINS"
	})
	w.AddMinute(minute.section("MINUTE"))

	lines := make(chan string, 2)
	go func() { lines <- w.RunFull(context.Background()) }()
	<-entered
	go func() { lines <- w.RunFull(context.Background()) }()
	// Die zweite Anforderung hat sich dem laufenden Lauf angeschlossen.
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(b.journal.String(), "Prüf-Lauf läuft schon") {
		if time.Now().After(deadline) {
			t.Fatal("die zweite Anforderung wartet nicht auf den laufenden Lauf")
		}
		time.Sleep(time.Millisecond)
	}
	w.RunMinute(context.Background())
	// Wer nicht warten will, kehrt zurück – der Lauf geht weiter.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if line, err := w.Full(ctx); line != "" || err == nil {
		t.Errorf("abgebrochene Anforderung: %q %v", line, err)
	}
	close(release)
	for range 2 {
		if line := <-lines; line != "EINS" {
			t.Errorf("Zeile %q", line)
		}
	}
	if runs.get() != 1 {
		t.Errorf("die Abschnitte liefen %d-mal", runs.get())
	}
	if minute.get() != 0 {
		t.Errorf("Minutentakt während des vollen Laufs: %d", minute.get())
	}
	// Danach beginnt ein neuer Lauf.
	if line := w.RunFull(context.Background()); line != "EINS" || runs.get() != 2 {
		t.Errorf("nächster Lauf: %q, %d Läufe", line, runs.get())
	}
}

// check_interval_seconds = 0: das Lebenszeichen jede Minute, kein Lauf
// welcher Art auch immer; nach dem Ende von Run noch eines.
func TestLifebeatWithoutChecks(t *testing.T) {
	b := newBench(t)
	b.configure(func(c *config.Config) { c.CheckIntervalSeconds = 0 })
	w := New(b.c, t0)
	var full, minute counter
	w.AddFull(full.section("VOLL"))
	w.AddMinute(minute.section("MINUTE"))
	stop := b.startRun(w)
	if got := b.c.Store.Runtime().LifebeatAt; got != t0.Unix() {
		t.Errorf("Lebenszeichen beim Start: %d", got)
	}
	for i := 1; i <= 20; i++ {
		b.step(time.Minute)
		if got, want := b.c.Store.Runtime().LifebeatAt, t0.Add(time.Duration(i)*time.Minute).Unix(); got != want {
			t.Fatalf("Minute %d: Lebenszeichen %d, erwartet %d", i, got, want)
		}
	}
	if full.get() != 0 || minute.get() != 0 || b.c.Store.Runtime().Watch.LastRunAt != 0 {
		t.Errorf("Läufe ohne Zeitplan: voll %d, Minute %d", full.get(), minute.get())
	}
	b.clk.Advance(30 * time.Second) // kein Zeitgeber fällig
	stop()
	if got := b.c.Store.Runtime().LifebeatAt; got != b.clk.Now().Unix() {
		t.Errorf("Lebenszeichen beim Beenden: %d, erwartet %d", got, b.clk.Now().Unix())
	}
	// Nach dem Ende nimmt der Prüf-Lauf nichts mehr an.
	if line, err := w.Full(context.Background()); line != "" || err != ErrStopped {
		t.Errorf("nach dem Ende: %q %v", line, err)
	}
}

// Ein Sprung der Wanduhr (3 h zurück, 26 h vor) ändert den Takt nicht: ein
// voller Lauf je Abstand vergangener Zeit, kein Schwall nachgeholter Läufe,
// kein ausgelassener.
func TestClockJumps(t *testing.T) {
	for _, jump := range []time.Duration{-3 * time.Hour, 26 * time.Hour} {
		t.Run(jump.String(), func(t *testing.T) {
			b := newBench(t)
			w := New(b.c, t0)
			var full, minute counter
			w.AddFull(full.section("VOLL"))
			w.AddMinute(minute.section("MINUTE"))
			b.startRun(w)
			b.step(time.Minute) // 60 s: erster Lauf
			for range 5 {
				b.step(time.Minute)
			}
			b.clk.Set(b.clk.Now().Add(jump))
			b.step(time.Minute)
			if full.get() != 1 || minute.get() != 6 {
				t.Fatalf("nach dem Sprung: voll %d, Minute %d", full.get(), minute.get())
			}
			for range 8 { // bis 900 s nach dem ersten Lauf
				b.step(time.Minute)
			}
			if full.get() != 1 {
				t.Fatalf("vor dem zweiten Lauf: %d", full.get())
			}
			b.step(time.Minute)
			if full.get() != 2 || minute.get() != 14 {
				t.Fatalf("zweiter Lauf: voll %d, Minute %d", full.get(), minute.get())
			}
			// Das Lebenszeichen trägt die (gesprungene) Wanduhr.
			if got := b.c.Store.Runtime().LifebeatAt; got != b.clk.Now().Unix() {
				t.Errorf("Lebenszeichen %d, Uhr %d", got, b.clk.Now().Unix())
			}
		})
	}
}

// Jeder *_seconds-Wert, der zur Dauer wird, ist vorher begrenzt: Ein riesiger
// check_interval_seconds lässt den Zeitplan nicht kreisen.
func TestHugeIntervalDoesNotSpin(t *testing.T) {
	b := newBench(t)
	b.configure(func(c *config.Config) { c.CheckIntervalSeconds = 1 << 62 })
	w := New(b.c, t0)
	var full, minute counter
	w.AddFull(full.section("VOLL"))
	w.AddMinute(minute.section("MINUTE"))
	b.startRun(w)
	for range 5 {
		b.step(time.Minute)
	}
	if full.get() != 1 || minute.get() != 4 {
		t.Errorf("voll %d, Minute %d", full.get(), minute.get())
	}
}

// Ein Abschnitt für jede Minute (AddEveryMinute) läuft jede Minute: im
// Minutentakt, im vollen Lauf und auch bei check_interval_seconds = 0, wo
// sonst nichts läuft.
func TestEveryMinuteSections(t *testing.T) {
	for _, interval := range []int{300, 0} {
		t.Run(strconv.Itoa(interval), func(t *testing.T) {
			b := newBench(t)
			b.configure(func(c *config.Config) { c.CheckIntervalSeconds = interval })
			w := New(b.c, t0)
			var full, minute, every counter
			w.AddFull(full.section("VOLL"))
			w.AddMinute(minute.section("MINUTE"))
			w.AddEveryMinute(every.section(""))
			b.startRun(w)
			for i := 1; i <= 7; i++ {
				b.step(time.Minute)
				if every.get() != i {
					t.Fatalf("Minute %d: %d-mal gelaufen", i, every.get())
				}
			}
			wantFull, wantMinute := 2, 5 // 60 s und 360 s voll
			if interval == 0 {
				wantFull, wantMinute = 0, 0
			}
			if full.get() != wantFull || minute.get() != wantMinute {
				t.Errorf("voll %d, Minute %d", full.get(), minute.get())
			}
		})
	}
}
