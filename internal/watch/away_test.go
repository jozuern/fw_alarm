package watch

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

// Auszeit-Regel: War der Server beim Start länger als 90 s weg, zählt die
// Stille von Box und Außen-Wächter erst ab dem Start – und das bleibt auch
// nach einem weiteren Neustart kurz darauf so. War er nur kurz weg, zählt
// der letzte Status.
func TestAwayRule(t *testing.T) {
	t.Run("600 s weg", func(t *testing.T) {
		b := newBench(t)
		b.runtime(func(d *model.Runtime) {
			d.LifebeatAt = t0.Unix()
			d.Box = &model.BoxStatus{SeenAt: t0.Unix() - 600}
			d.Watcher = &model.OutsideWatcher{SeenAt: t0.Unix() - 300}
		})
		b.restart(600 * time.Second) // Lebenszeichen 600 s alt, Status 1 200 s
		start := b.clk.Now()
		w := New(b.c, start)
		w.ApplyStart(b.info)
		later := start.Add(5 * time.Minute)
		if since, known := w.BoxSilentSince(later); !known || !since.Equal(start) {
			t.Errorf("Box schweigt seit %v (%v), erwartet der Start %v", since, known, start)
		}
		if since, known := w.WatcherSilentSince(later); !known || !since.Equal(start) {
			t.Errorf("Außen-Wächter schweigt seit %v (%v), erwartet der Start %v", since, known, start)
		}
		if got := b.c.Store.Runtime().SilenceFrom; got != start.Unix() {
			t.Errorf("silence_from %d", got)
		}

		// Der Server lief 30 s (Lebenszeichen beim Beenden), dann ein
		// zweiter Neustart: Es bleibt beim ersten Start.
		b.clk.Advance(30 * time.Second)
		b.c.Store.Lifebeat()
		b.restart(5 * time.Second)
		w = New(b.c, b.clk.Now())
		w.ApplyStart(b.info)
		if since, known := w.BoxSilentSince(b.clk.Now()); !known || !since.Equal(start) {
			t.Errorf("nach dem zweiten Neustart: %v (%v), erwartet %v", since, known, start)
		}
		if since, _ := w.WatcherSilentSince(b.clk.Now()); !since.Equal(start) {
			t.Errorf("Außen-Wächter nach dem zweiten Neustart: %v", since)
		}

		// Meldet sich die Box danach wieder, zählt ihr Status.
		seen := b.clk.Now().Add(10 * time.Second)
		b.runtime(func(d *model.Runtime) { d.Box.SeenAt = seen.Unix() })
		if since, _ := w.BoxSilentSince(seen.Add(time.Minute)); !since.Equal(seen) {
			t.Errorf("nach einem neuen Status: %v, erwartet %v", since, seen)
		}
	})

	t.Run("30 s weg", func(t *testing.T) {
		b := newBench(t)
		b.runtime(func(d *model.Runtime) {
			d.LifebeatAt = t0.Unix()
			d.Box = &model.BoxStatus{SeenAt: t0.Unix() - 1170}
			d.Watcher = &model.OutsideWatcher{SeenAt: t0.Unix() - 100}
		})
		b.restart(30 * time.Second)
		w := New(b.c, b.clk.Now())
		w.ApplyStart(b.info)
		if since, known := w.BoxSilentSince(b.clk.Now()); !known || since.Unix() != t0.Unix()-1170 {
			t.Errorf("Box schweigt seit %v (%v), erwartet der Status", since, known)
		}
		if since, _ := w.WatcherSilentSince(b.clk.Now()); since.Unix() != t0.Unix()-100 {
			t.Errorf("Außen-Wächter schweigt seit %v", since)
		}
		if got := b.c.Store.Runtime().SilenceFrom; got != 0 {
			t.Errorf("silence_from %d", got)
		}
	})

	t.Run("genau 90 s weg zählt noch nicht", func(t *testing.T) {
		b := newBench(t)
		b.runtime(func(d *model.Runtime) { d.LifebeatAt = t0.Unix() })
		b.restart(90 * time.Second)
		w := New(b.c, b.clk.Now())
		w.ApplyStart(b.info)
		if got := b.c.Store.Runtime().SilenceFrom; got != 0 {
			t.Errorf("silence_from %d", got)
		}
	})

	t.Run("ohne Lebenszeichen", func(t *testing.T) {
		// Erste Inbetriebnahme, verlorene runtime.json: die Stille ab dem Start.
		b := newBench(t)
		b.runtime(func(d *model.Runtime) { d.Box = &model.BoxStatus{SeenAt: t0.Unix() - 5000} })
		b.restart(10 * time.Second)
		w := New(b.c, b.clk.Now())
		w.ApplyStart(b.info)
		if since, known := w.BoxSilentSince(b.clk.Now()); !known || !since.Equal(b.clk.Now()) {
			t.Errorf("Box schweigt seit %v (%v)", since, known)
		}
	})

	t.Run("nie gesehen", func(t *testing.T) {
		b := newBench(t)
		w := New(b.c, t0)
		w.ApplyStart(b.info)
		if _, known := w.BoxSilentSince(t0); known {
			t.Error("Box nie gesehen, aber bekannt")
		}
		if _, known := w.WatcherSilentSince(t0); known {
			t.Error("Außen-Wächter nie gesehen, aber bekannt")
		}
	})
}

// Ein Merker oder Zeitpunkt in der Zukunft (die Uhr sprang zurück) zählt als
// jetzt – nie eine Stille, die erst in Stunden beginnt, nie eine Sperrfrist
// länger als 15 min, nie ein negatives Alter.
func TestFutureMarkersCountAsNow(t *testing.T) {
	b := newBench(t)
	b.runtime(func(d *model.Runtime) {
		d.Box = &model.BoxStatus{SeenAt: t0.Unix() + 3600}
		d.Watcher = &model.OutsideWatcher{SeenAt: t0.Unix() + 7200}
		d.SilenceFrom = t0.Unix() + 100
		d.Watch.LastRunAt = t0.Unix() + 500
		d.Watch.RetryAfter = map[string]int64{"box_offline": t0.Unix() + 10*3600}
	})
	w := New(b.c, t0)
	if since, known := w.BoxSilentSince(t0); !known || !since.Equal(t0) {
		t.Errorf("Box: %v %v", since, known)
	}
	if since, known := w.WatcherSilentSince(t0); !known || !since.Equal(t0) {
		t.Errorf("Außen-Wächter: %v %v", since, known)
	}
	if got := CronAge(b.c, t0, t0); got != 0 {
		t.Errorf("cron_age %d", got)
	}
	// silence_from aus der Zukunft ist als jetzt gemerkt (sonst rutschte es
	// mit und die Stille bliebe 0, bis die Uhr den alten Zeitpunkt erreicht).
	if got := b.c.Store.Runtime().SilenceFrom; got != t0.Unix() {
		t.Errorf("silence_from %d, erwartet jetzt", got)
	}
	// Ein Lebenszeichen aus der Zukunft: keine Auszeit, silence_from bleibt.
	w.ApplyStart(store.StartInfo{LastLifebeat: t0.Add(time.Hour)})
	if got := b.c.Store.Runtime().SilenceFrom; got != t0.Unix() {
		t.Errorf("silence_from %d", got)
	}
	// Die Sperrfrist aus der Zukunft gilt höchstens 15 min ab jetzt.
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", t0); got != Wait {
		t.Errorf("jetzt: %q", got)
	}
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", t0.Add(15*time.Minute)); got != "sent" {
		t.Errorf("nach 15 min: %q", got)
	}
}

// Die Merker des Prüf-Laufs stehen in runtime.json und gelten nach einem
// Neustart weiter: Sperrfrist, Zeiten der Meldungen, silence_from, letzter
// Lauf.
func TestMarkersSurviveRestart(t *testing.T) {
	b := newBench(t)
	b.barkCode.Store(503)
	w := New(b.c, t0)
	w.ApplyStart(b.info) // ohne Lebenszeichen: silence_from = t0
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", t0); got != "failed" {
		t.Fatalf("Versand bei gestörtem Bark: %q", got)
	}
	w.AddFull(func(context.Context, *Watcher, time.Time) string { return "OK" })
	w.RunFull(context.Background())
	b.c.Store.Lifebeat()
	reqs := b.barkReqs.Load()

	b.restart(30 * time.Second)
	rt := b.c.Store.Runtime()
	if rt.Watch.RetryAfter["box_offline"] != t0.Add(retryBlock).Unix() || rt.Watch.LastSendFailedAt != t0.Unix() ||
		rt.SilenceFrom != t0.Unix() || rt.Watch.LastRunAt != t0.Unix() || rt.Watch.LastRunLine != "OK" {
		t.Fatalf("Merker nach dem Neustart: %+v, silence_from %d", rt.Watch, rt.SilenceFrom)
	}
	b.barkCode.Store(0)
	w = New(b.c, b.clk.Now())
	w.ApplyStart(b.info)
	if got := b.c.Store.Runtime().SilenceFrom; got != t0.Unix() {
		t.Errorf("silence_from nach kurzem Neustart: %d", got)
	}
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", b.clk.Now()); got != Wait || b.barkReqs.Load() != reqs {
		t.Errorf("Sperrfrist nach dem Neustart: %q, %d Anfragen", got, b.barkReqs.Load()-reqs)
	}
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", t0.Add(retryBlock)); got != "sent" {
		t.Errorf("nach 15 min: %q", got)
	}
	rt = b.c.Store.Runtime()
	if _, ok := rt.Watch.RetryAfter["box_offline"]; ok || rt.Watch.LastSendOkAt != t0.Add(retryBlock).Unix() {
		t.Errorf("nach dem Erfolg: %+v", rt.Watch)
	}
}

// cron_age_s: nach dem ersten vollen Lauf sein Alter; davor der letzte Lauf
// aus runtime.json; ohne ihn die Zeit seit dem Start – nie -1.
func TestCronAge(t *testing.T) {
	t.Run("ohne je einen Lauf", func(t *testing.T) {
		b := newBench(t)
		if got := CronAge(b.c, t0, t0.Add(100*time.Second)); got != 100 {
			t.Errorf("%d", got)
		}
		if got := CronAge(b.c, t0, t0); got != 0 {
			t.Errorf("beim Start: %d", got)
		}
	})
	t.Run("Lauf vor dem Neustart", func(t *testing.T) {
		b := newBench(t)
		b.runtime(func(d *model.Runtime) { d.Watch.LastRunAt = t0.Unix() - 500 })
		b.restart(time.Minute)
		start := b.clk.Now()
		if got := CronAge(b.c, start, start.Add(100*time.Second)); got != 660 {
			t.Errorf("%d", got)
		}
	})
	t.Run("nach einem Lauf", func(t *testing.T) {
		b := newBench(t)
		b.runtime(func(d *model.Runtime) { d.Watch.LastRunAt = t0.Unix() - 5000 })
		w := New(b.c, t0)
		b.clk.Advance(200 * time.Second)
		w.RunFull(context.Background())
		if got := CronAge(b.c, t0, t0.Add(260*time.Second)); got != 60 {
			t.Errorf("%d", got)
		}
	})
}

// Ein voller Lauf hält last_run_at auch dann fest, wenn die flüchtigen Daten
// gerade nicht gesichert werden können (im Speicher gilt er sofort), und die
// Aufräumarbeiten laufen: ein zu lange wartender Befehl verfällt.
func TestFullRunHousekeeping(t *testing.T) {
	b := newBench(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.c.Store.Update(ctx, func(d *model.State) error {
		d.Commands.Current = &model.Command{ID: 1, Type: model.CommandTest, State: model.CommandPending,
			CreatedAt: t0.Unix() - 400, CreatedBy: "admin"}
		d.Commands.NextID = 2
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b.fs.Fail(filepath.Join(dir, "runtime.json.tmp"), errors.New("Platte voll"))
	w := New(b.c, t0)
	if line := w.RunFull(context.Background()); line != "" {
		t.Errorf("Zeile ohne Abschnitte: %q", line)
	}
	if got := b.c.Store.Runtime().Watch.LastRunAt; got != t0.Unix() {
		t.Errorf("last_run_at %d", got)
	}
	if cur := b.c.Store.State().Commands.Current; cur == nil || cur.State != model.CommandExpired {
		t.Errorf("Befehl nach dem Lauf: %+v", cur)
	}
	b.fs.Fail(filepath.Join(dir, "runtime.json.tmp"), nil)
}

// Ein Abschnitt, der mit einem Laufzeitfehler endet, beendet nur sich: Die
// übrigen laufen, die Zeile nennt ihn, das Journal hat keinen Wert.
func TestSectionPanicStaysInSection(t *testing.T) {
	b := newBench(t)
	w := New(b.c, t0)
	w.AddFull(func(context.Context, *Watcher, time.Time) string { panic("geheim-123") })
	w.AddFull(func(context.Context, *Watcher, time.Time) string { return "OK" })
	if line := w.RunFull(context.Background()); line != panicToken+" | OK" {
		t.Errorf("Zeile %q", line)
	}
	if j := b.journal.String(); !strings.Contains(j, "Laufzeitfehler im Prüf-Lauf abgefangen") || strings.Contains(j, "geheim-123") {
		t.Errorf("Journal:\n%s", j)
	}
}

// Stille und Box bzw. Außen-Wächter kommen aus EINEM Schnappschuss: Meldet
// sich die Box zum ersten Mal, während ein Abschnitt läuft, sieht er sie
// entweder ganz oder gar nicht – nie "bekannt" mit leerem Status (das gäbe
// einen nil-Zugriff).
func TestSilenceFromOneSnapshot(t *testing.T) {
	b, w, _ := newChecked(t)
	rt := b.c.Store.Runtime() // vor dem ersten Status
	b.boxSeen(time.Minute, false)
	b.watcherSeen(time.Minute)
	now := b.clk.Now()
	if _, known := w.boxSilentIn(rt, now); known {
		t.Error("Box im Schnappschuss ohne Status als bekannt")
	}
	if _, known := w.watcherSilentIn(rt, now); known {
		t.Error("Außen-Wächter im Schnappschuss ohne Aufruf als bekannt")
	}
	rt = b.c.Store.Runtime()
	if since, known := w.boxSilentIn(rt, now); !known || since.Unix() != rt.Box.SeenAt {
		t.Errorf("Box %v %v", since, known)
	}
	if since, known := w.watcherSilentIn(rt, now); !known || since.Unix() != rt.Watcher.SeenAt {
		t.Errorf("Außen-Wächter %v %v", since, known)
	}
}
