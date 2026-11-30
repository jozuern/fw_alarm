package watch

import (
	"context"
	"strconv"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/notify"
	"fwalarm/internal/store"
	"fwalarm/internal/textde"
)

// ==== 0) Kann das Dashboard selbst noch speichern? ===========================
// Speicher-Selbsttest (Spec §7, ersetzt api/health.php): selftest.tmp
// schreiben, zurücklesen, löschen, dazu das Ergebnis des letzten Sicherns.
// Gemeldet wird erst ab 2 Fehlschlägen in Folge – gezählt werden nur volle
// Läufe, wie heute also rund 15–30 min –, danach Erinnerung im eingestellten
// Abstand (Standard 24 h), einmal "wieder OK".

// resaveBudget: so lange darf das Nachsichern höchstens dauern.
const resaveBudget = 10 * time.Second

func (k *Checks) storage(ctx context.Context, w *Watcher, now time.Time) string {
	return k.fullSection(ctx, w, func(p *pass) string {
		c := w.c
		res := k.selfTest(ctx, w)
		if !res.OK && res.Step == "save" && ctx.Err() == nil {
			// Ein einzelnes gescheitertes Sichern soll nicht stundenlang wie
			// eine kaputte Platte aussehen: erst nachsichern, dann noch einmal.
			rctx, cancel := context.WithTimeout(ctx, resaveBudget)
			c.Store.Resave(rctx)
			cancel()
			res = k.selfTest(ctx, w)
		}
		if ctx.Err() != nil {
			return "" // der Server wird beendet: ein abgebrochener Test zählt nicht
		}
		return storageVerdict(ctx, w, now, p, res)
	})
}

// selfTest führt Store.SelfTest neben dem Lauf aus (es hat keinen Kontext und
// fasst die Platte an) und wartet höchstens selfTestWait darauf: Eine
// hängende Platte darf den Prüf-Lauf nicht anhalten – keine Antwort
// rechtzeitig = Schritt "write" gescheitert; ein Laufzeitfehler darin =
// Schritt "panic". Hängt ein früherer Test noch,
// beginnt kein weiterer (sonst stapelte sich je Lauf einer); der nächste Lauf
// wartet auf ihn.
func (k *Checks) selfTest(ctx context.Context, w *Watcher) store.SelfTest {
	if k.selfRunning == nil {
		done := make(chan store.SelfTest, 1)
		w.c.Bg.Go("Speicher-Selbsttest", func() {
			// Endet SelfTest mit einem Laufzeitfehler (Core.Bg fängt ihn ab und
			// schreibt ihn ins Journal), bekommt der Lauf trotzdem eine Antwort –
			// sonst bliebe selfRunning für immer gesetzt und jeder spätere Lauf
			// meldete nach der Frist "write" (falsches "Dashboard DEFEKT").
			answered := false
			defer func() {
				if !answered {
					done <- store.SelfTest{Step: "panic"}
				}
			}()
			res := w.c.Store.SelfTest()
			answered = true
			done <- res
		})
		k.selfRunning = done
	}
	timer := time.NewTimer(k.selfTestWait)
	defer timer.Stop()
	select {
	case res := <-k.selfRunning:
		k.selfRunning = nil
		return res
	case <-timer.C:
		w.c.Log.Warn("Selbsttest: keine Antwort der Platte", "frist_s", int64(k.selfTestWait/time.Second))
		return store.SelfTest{Step: "write"}
	case <-ctx.Done():
		return store.SelfTest{Step: "write"} // der Aufrufer wertet das nicht aus
	}
}

// storageVerdict: die Merker und die Meldung zum Ergebnis res (PHP: Abschnitt
// 0 von check_offline.php).
func storageVerdict(ctx context.Context, w *Watcher, now time.Time, p *pass, res store.SelfTest) string {
	c := w.c
	wa := c.Store.Runtime().Watch
	kind := p.kind(notify.KindNasWeb)
	at := now.Unix()
	if res.OK {
		if wa.WebFailNotifiedAt > 0 {
			since := wa.WebFailSince
			if since == 0 {
				since = at
			}
			downMins := roundMinutes(at - since)
			// "Wieder OK" lässt sich getrennt abwählen – und entfällt auch,
			// wenn die DEFEKT-Meldung nie hinausging (Art war abgeschaltet):
			// dann nur Merker zurück und der Verlaufseintrag.
			ok := true
			if kind.Int("recovery") != 0 && !wa.WebPushPending {
				ok, _ = p.notify(ctx, w, notify.KindNasWeb, "Dashboard wieder OK",
					"Der Datenordner ist wieder beschreibbar (Stoerung ca. "+textde.OutageDuration(downMins)+").", now)
			}
			if !ok {
				return "WEB_RECOVER_SEND_FAILED"
			}
			e := model.NewEntry(model.EvNasWebRecovered, now, map[string]any{"minutes": downMins})
			c.Store.UpdateRuntime(func(d *model.Runtime) {
				d.Log(e)
				d.Watch.WebFailCount, d.Watch.WebFailSince, d.Watch.WebFailNotifiedAt = 0, 0, 0
				d.Watch.WebPushPending = false
			})
			return "WEB_RECOVERED"
		}
		c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.WebFailCount, d.Watch.WebFailSince = 0, 0 })
		return "WEB_OK"
	}

	count := wa.WebFailCount + 1
	c.Store.UpdateRuntime(func(d *model.Runtime) {
		d.Watch.WebFailCount = count
		if d.Watch.WebFailSince == 0 {
			d.Watch.WebFailSince = at
		}
	})
	detail := defektDetail(res.Step)
	repeat := int64(kind.Int("repeat_hours")) * 3600
	// War die Meldung fällig, während die Art abgeschaltet war, und ist sie
	// wieder eingeschaltet: sofort nachholen (wie bei der Box).
	catchUp := wa.WebPushPending && kind.Enabled
	notifiedAt := wa.WebFailNotifiedAt
	if count < 2 || !(notifiedAt == 0 || catchUp || (repeat > 0 && at-notifiedAt > repeat)) {
		return "WEB_FAIL (" + strconv.Itoa(count) + ") " + detail
	}
	ok, off := p.notify(ctx, w, notify.KindNasWeb, "Dashboard DEFEKT", defektBody(res.Step), now)
	if !ok {
		return "WEB_FAIL_SEND_FAILED"
	}
	var e model.Entry
	if notifiedAt == 0 {
		e = model.NewEntry(model.EvNasWebFailed, now, map[string]any{"detail": detail})
	}
	c.Store.UpdateRuntime(func(d *model.Runtime) {
		if e != nil {
			d.Log(e)
		}
		d.Watch.WebFailNotifiedAt = at
		d.Watch.WebPushPending = off
	})
	return "WEB_FAIL_NOTIFIED"
}
