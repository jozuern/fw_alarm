package watch

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/notify"
)

// Die Zeile eines vollen Laufs: dieselben Abschnitte in derselben
// Reihenfolge und mit denselben Kennwörtern wie PHP. Die Zeilen in
// testdata/line-*.txt waren Ausgaben von cron/check_offline.php der
// PHP-Fassung für dieselbe vorbereitete Lage (Empfänger, Demo-Modus,
// Einstellungen und Zeiten wie hier; der Selbsttest scheiterte dort über eine
// falsche health_check_url – blockiert keine Pushs, wie hier die
// Probe-Datei). Seit die PHP-Fassung fort ist (Aufgabe 37), sind sie die
// Vorgabe; neu schreiben aus Go mit FW_WRITE_GOLDEN=1 (goldenOf).
func TestSectionOrderAndTokens(t *testing.T) {
	t.Run("ruhig", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.withWatcher()
		b.boxSeen(0, false)
		b.watcherSeen(60 * time.Second)
		got := b.full(w)
		if want := goldenOf(t, "line-quiet.txt", got); got != want {
			t.Errorf("Zeile\n got %q\nwant %q", got, want)
		}
	})

	// laut: jede Lage, in der PHP und Go dasselbe tun, auf einmal fällig;
	// scheiternd: dieselbe Lage, Bark nimmt nichts an.
	loud := func(t *testing.T, failing bool) (*bench, string) {
		b, w, _ := newChecked(t)
		b.withWatcher()
		now := b.clk.Now()
		b.addRecipient("Anna", "annakey00001", mutedAgo(now, time.Minute, false))
		b.addRecipient("Paula", "paulakey0001", mutedAgo(now, time.Minute, true))
		phone := b.addRecipient("Test-Handy", "demokey00001", nil)
		b.demoOn(phone, 14500*time.Second)
		b.setNotify("weekly_report", "enabled", "1")
		b.setNotify("weekly_report", "hour", "0")
		b.setNotify("weekly_report", "weekday", "2") // t0 ist ein Dienstag
		if !failing {
			b.setNotify("demo_reminder", "enabled", "0")
			b.setNotify("outside_watcher", "enabled", "0")
		}
		b.boxSeen(700*time.Second, false)
		b.watcherSeen(3700 * time.Second)
		b.runtime(func(d *model.Runtime) {
			d.Watch.WebFailCount, d.Watch.WebFailSince = 1, now.Unix()-900
		})
		b.breakSelfTest()
		if failing {
			b.barkCode.Store(500)
		}
		return b, b.full(w)
	}
	t.Run("laut", func(t *testing.T) {
		b, got := loud(t, false)
		if want := goldenOf(t, "line-loud.txt", got); got != want {
			t.Errorf("Zeile\n got %q\nwant %q", got, want)
		}
		want := []string{"Dashboard DEFEKT", "Alarm-Box OFFLINE", "Empfaenger stummgeschaltet",
			"Dauerhaft stummgeschaltet", "Alarm-Waechter: Wochenbericht"}
		if got := b.titles(0); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("Meldungen %q", got)
		}
	})
	t.Run("scheiternd", func(t *testing.T) {
		_, got := loud(t, true)
		if want := goldenOf(t, "line-failing.txt", got); got != want {
			t.Errorf("Zeile\n got %q\nwant %q", got, want)
		}
	})

	t.Run("Auffälligkeit", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.withWatcher()
		b.boxSeen(0, false, model.Field{Name: "rssi", Value: "-85"})
		b.watcherSeen(60 * time.Second)
		b.setNotify("box_health", "enabled", "1")
		b.runtime(func(d *model.Runtime) { d.Watch.HealthBadRuns = 1 })
		got := b.full(w)
		if want := goldenOf(t, "line-health.txt", got); got != want {
			t.Errorf("Zeile\n got %q\nwant %q", got, want)
		}
	})

	t.Run("ohne Status-Key", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.configure(func(c *config.Config) { c.BarkKeyStatus = " " })
		b.boxSeen(time.Hour, false)
		b.breakSelfTest()
		if got := b.full(w); got != disabledToken {
			t.Errorf("Zeile %q", got)
		}
		if b.barkReqs.Load() != 0 {
			t.Error("ohne Status-Key wurde gesendet")
		}
		if wa := b.c.Store.Runtime().Watch; wa.WebFailCount != 0 || wa.OfflineNotified {
			t.Errorf("Merker geändert: %+v", wa)
		}
	})
}

// Zwischen den vollen Läufen prüft der Minutentakt NUR "Box offline/wieder
// da": Eine fällige Erinnerung geht dort nicht hinaus, Auffälligkeiten und
// Selbsttest zählen nicht – "Box OFFLINE" und "wieder ONLINE" schon.
func TestMinuteTickOnlyBoxOffline(t *testing.T) {
	b, w, _ := newChecked(t)
	now := b.clk.Now()
	b.addRecipient("Anna", "annakey00001", mutedAgo(now, time.Minute, false))
	b.setNotify("box_health", "enabled", "1")
	b.boxSeen(0, false, model.Field{Name: "rssi", Value: "-85"})
	b.breakSelfTest()
	b.full(w) // zählt: WEB_FAIL (1), HEALTH_ISSUES (1), MUTE_REMINDED
	mark := b.mark()
	b.runtime(func(d *model.Runtime) { d.Watch.MuteRemindedAt -= 2 * 86400 })

	for range 3 {
		b.clk.Advance(time.Minute)
		w.RunMinute(context.Background())
	}
	if got := b.titles(mark); len(got) != 0 {
		t.Fatalf("Minutentakt meldete %q", got)
	}
	wa := b.c.Store.Runtime().Watch
	if wa.WebFailCount != 1 || wa.HealthBadRuns != 1 {
		t.Errorf("Minutentakt zählte mit: web_fail_count %d, health_bad_runs %d", wa.WebFailCount, wa.HealthBadRuns)
	}

	b.boxSeen(11*time.Minute, false)
	w.RunMinute(context.Background())
	if got := b.titles(mark); len(got) != 1 || got[0] != "Alarm-Box OFFLINE" {
		t.Fatalf("Meldungen %q", got)
	}
	if n := len(b.events(model.EvBoxOffline)); n != 1 {
		t.Errorf("%d Einträge box_offline", n)
	}
	b.boxSeen(0, false)
	b.clk.Advance(time.Minute)
	w.RunMinute(context.Background())
	if got := b.titles(mark); len(got) != 2 || got[1] != "Alarm-Box wieder ONLINE" {
		t.Fatalf("Meldungen %q", got)
	}
}

// Der Minutentakt schickt die gesammelten Meldungen zu Passkeys, sobald
// das Fenster des Kontos abgelaufen ist (notify.FlushPasskeyNotices).
func TestMinuteTickPasskeyNotices(t *testing.T) {
	b, w, _ := newChecked(t)
	mark := b.mark()
	notify.PasskeyNotice(b.c, true, "readonly", "iPad", "leser", "198.51.100.7")
	notify.PasskeyNotice(b.c, false, "readonly", "iPad", "leser", "198.51.100.7")
	w.RunMinute(context.Background())
	if got := b.titles(mark); len(got) != 1 {
		t.Fatalf("vor Ablauf: %q", got)
	}
	b.clk.Advance(10 * time.Minute)
	w.RunMinute(context.Background())
	msgs := b.msgsSince(mark)
	if len(msgs) != 2 || msgs[1].Fields["title"] != "Dashboard: Passkey" ||
		!strings.Contains(msgs[1].Fields["body"], "1 weitere Passkey-Aenderung fuer Lese-Konto") {
		t.Fatalf("Meldungen %v", msgs)
	}
	// Auch der volle Lauf und die Minute bei check_interval_seconds = 0
	// (nur die Abschnitte für jede Minute) sammeln.
	for _, run := range []func(){
		func() { b.full(w) },
		func() { w.runEveryMinute(context.Background()) },
	} {
		notify.PasskeyNotice(b.c, true, "readonly", "Handy", "leser", "198.51.100.7")
		notify.PasskeyNotice(b.c, false, "readonly", "Handy", "leser", "198.51.100.7")
		b.clk.Advance(10 * time.Minute)
		mark := b.mark()
		run()
		if msgs := b.msgsSince(mark); len(msgs) != 1 || !strings.Contains(msgs[0].Fields["body"], " weitere Passkey-Aenderung") {
			t.Fatalf("Meldungen %v", msgs)
		}
		b.clk.Advance(10 * time.Minute)
		run() // das Fenster der Sammelmeldung endet leer
	}
}

// Ohne Status-Key tut auch der Minutentakt nichts.
func TestMinuteTickWithoutStatusKey(t *testing.T) {
	b, w, _ := newChecked(t)
	b.configure(func(c *config.Config) { c.BarkKeyStatus = "" })
	b.boxSeen(time.Hour, false)
	w.RunMinute(context.Background())
	if b.barkReqs.Load() != 0 || b.c.Store.Runtime().Watch.OfflineNotified {
		t.Error("Minutentakt ohne Status-Key hat gemeldet")
	}
}

// Nach einem gescheiterten Versand frühestens 15 min später – für "Box
// OFFLINE" (auch im Minutentakt) und für eine Erinnerung. Nichts gilt bis
// dahin als gemeldet, kein Verlaufseintrag.
func TestRetryNotBefore15Min(t *testing.T) {
	t.Run("Box OFFLINE", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.boxSeen(700*time.Second, false)
		b.barkCode.Store(500)
		if got := b.full(w); !strings.Contains(got, " | SEND_FAILED") {
			t.Fatalf("Zeile %q", got)
		}
		tried := b.barkReqs.Load()
		if tried == 0 {
			t.Fatal("kein Versuch")
		}
		if b.c.Store.Runtime().Watch.OfflineNotified || len(b.events(model.EvBoxOffline)) != 0 {
			t.Fatal("ein gescheiterter Versand gilt als gemeldet")
		}
		for range 14 {
			b.clk.Advance(time.Minute)
			w.RunMinute(context.Background())
		}
		if got := b.full(w); !strings.Contains(got, " | SEND_FAILED") || b.barkReqs.Load() != tried {
			t.Fatalf("vor 15 min erneut versucht: %q, %d Anfragen", got, b.barkReqs.Load())
		}
		b.barkCode.Store(0)
		b.clk.Advance(time.Minute)
		w.RunMinute(context.Background())
		if !b.c.Store.Runtime().Watch.OfflineNotified || len(b.events(model.EvBoxOffline)) != 1 {
			t.Fatal("nach 15 min nicht gemeldet")
		}
	})
	t.Run("Erinnerung", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.addRecipient("Anna", "annakey00001", mutedAgo(b.clk.Now(), time.Minute, false))
		b.barkCode.Store(500)
		if got := b.full(w); got != "WEB_OK | NO_DATA (noch nie ein Status-Push angekommen) | MUTE_REMIND_FAILED" {
			t.Fatalf("Zeile %q", got)
		}
		tried := b.barkReqs.Load()
		b.barkCode.Store(0)
		b.clk.Advance(14 * time.Minute)
		if got := b.full(w); !strings.HasSuffix(got, "MUTE_REMIND_FAILED") || b.barkReqs.Load() != tried {
			t.Fatalf("vor 15 min erneut versucht: %q", got)
		}
		b.clk.Advance(time.Minute)
		if got := b.full(w); !strings.HasSuffix(got, "MUTE_REMINDED") {
			t.Fatalf("nach 15 min: %q", got)
		}
	})
}

// Ein eingetragener, aber unbrauchbarer Status-Key ist ein Fehlschlag, kein
// "abgeschaltet": SEND_FAILED, kein OHNE_PUSH, nichts gilt als gemeldet.
func TestBadStatusKeyIsAFailure(t *testing.T) {
	b, w, _ := newChecked(t)
	b.configure(func(c *config.Config) { c.BarkKeyStatus = "https://x" })
	b.boxSeen(700*time.Second, false)
	got := b.full(w)
	if !strings.Contains(got, " | SEND_FAILED") || strings.Contains(got, "OHNE_PUSH") {
		t.Fatalf("Zeile %q", got)
	}
	if b.barkReqs.Load() != 0 || len(b.events(model.EvBoxOffline)) != 0 {
		t.Error("gesendet oder als gemeldet verbucht")
	}
	if wa := b.c.Store.Runtime().Watch; wa.LastSendFailedAt != t0.Unix() {
		t.Errorf("last_send_failed_at %d", wa.LastSendFailedAt)
	}
}

// Bricht das Beenden des Servers einen vollen Lauf ab, hält er nichts fest:
// last_run_at und last_run_line bleiben, und wer auf den Lauf wartete
// (fw-alarm check), bekommt ErrAborted statt einer halben Zeile.
func TestAbortedRunLeavesNoMarks(t *testing.T) {
	b := newBench(t)
	w := New(b.c, t0)
	started := make(chan struct{})
	w.AddFull(func(context.Context, *Watcher, time.Time) string { return "ERSTER" })
	w.AddFull(func(ctx context.Context, _ *Watcher, _ time.Time) string {
		close(started)
		<-ctx.Done()
		return "ABGEBROCHEN"
	})
	var after counter
	w.AddFull(after.section("DANACH"))
	stop := b.startRun(w)
	errc := make(chan error, 1)
	go func() {
		_, err := w.Full(context.Background())
		errc <- err
	}()
	<-started
	stop()
	if err := <-errc; !errors.Is(err, ErrAborted) {
		t.Fatalf("Full: %v", err)
	}
	if after.get() != 0 {
		t.Error("nach dem Abbruch lief noch ein Abschnitt")
	}
	if wa := b.c.Store.Runtime().Watch; wa.LastRunAt != 0 || wa.LastRunLine != "" {
		t.Errorf("Merker eines abgebrochenen Laufs: %d %q", wa.LastRunAt, wa.LastRunLine)
	}
	if !strings.Contains(b.journal.String(), "Prüf-Lauf abgebrochen") {
		t.Error("kein Hinweis im Journal")
	}
}

// Die Aufräumarbeiten nehmen die Frist vom Lauf: Endet er (der Server wird
// beendet), wartet keine hängende Platte die 5 s ab – das Beenden des
// Servers (und der HTTP-Drain dahinter) hängt nicht daran.
func TestHousekeepingFollowsSectionCtx(t *testing.T) {
	b := newBench(t)
	b.addRecipient("Anna", "annakey00001", mutedAgo(b.clk.Now(), 13*time.Hour, false)) // überfällig
	w := New(b.c, t0)
	stop := b.startRun(w)
	base := len(b.fs.Log())
	release := b.fs.Hang(filepath.Join(dir, "state.json.tmp"))
	b.t.Cleanup(release) // vor dem Schließen der Ablage
	go w.RunFull(context.Background())
	deadline := time.Now().Add(10 * time.Second)
	for !hungOn(b, base, "state.json.tmp") {
		if time.Now().After(deadline) {
			t.Fatal("das Sichern der Rückschaltung kam nicht an die Platte")
		}
		time.Sleep(time.Millisecond)
	}
	begin := time.Now()
	stop()
	if took := time.Since(begin); took > 3*time.Second {
		t.Errorf("Beenden dauerte %v – die Aufräumarbeiten warteten ihre eigene Frist ab", took)
	}
	release()
}

// hungOn: Ging seit Aufruf base ein Schreiben auf name an die Platte?
func hungOn(b *bench, base int, name string) bool {
	for _, c := range b.fs.Log()[base:] {
		if c.Op == "WriteFileSync" {
			for _, n := range c.Names {
				if filepath.Base(n) == name {
					return true
				}
			}
		}
	}
	return false
}
