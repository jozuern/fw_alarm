package watch

import (
	"context"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/notify"
	"fwalarm/internal/textde"
)

// ==== 7) Außen-Wächter verstummt? ============================================
// Der Außen-Wächter (NAS zu Hause) prüft den Server alle 5 min von außen
// (api/alive.php merkt sich jeden Aufruf). Fällt ER aus, würde ein Ausfall
// des Servers selbst nicht mehr gemeldet – deshalb überwachen sich beide
// gegenseitig. Gleiche Regeln wie bei der Box: "wieder da" erst nach einem
// NEUEN Aufruf, eine abgeschaltet fällige Meldung wird nach dem Einschalten
// nachgeholt. (PHPs WATCHER_UNKNOWN entfällt: alive.php merkt sich jeden
// Aufruf im Speicher, auch wenn die Platte klemmt – Spec §7.)
func (k *Checks) outsideWatcher(ctx context.Context, w *Watcher, now time.Time) string {
	return k.fullSection(ctx, w, func(p *pass) string {
		if !notify.OutsideWatcherConfigured(p.cfg) {
			return ""
		}
		c := w.c
		rt := c.Store.Runtime()
		wa := rt.Watch
		kind := p.kind(notify.KindOutsideWatcher)
		at := now.Unix()
		var seen, ref int64
		if since, known := w.watcherSilentIn(rt, now); known {
			seen, ref = rt.Watcher.SeenAt, since.Unix()
		} else {
			// Hat er sich noch NIE gemeldet, zählt die Frist ab dem ersten
			// Lauf, der ihn eingerichtet gesehen hat.
			ref = wa.WatcherWatchSince
			if ref == 0 {
				ref = at
				c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.WatcherWatchSince = at })
			}
		}
		notifiedAt := wa.WatcherNotifiedAt
		silent := at-ref > int64(kind.Int("silent_after_s")) ||
			(notifiedAt > 0 && seen <= wa.WatcherSilentSeenAt)
		mins := roundMinutes(at - ref)

		if silent {
			repeat := int64(kind.Int("repeat_hours")) * 3600
			catchUp := wa.WatcherPushPending && kind.Enabled
			if !(notifiedAt == 0 || catchUp || (repeat > 0 && at-notifiedAt > repeat)) {
				return "WATCHER_SILENT (bereits gemeldet)"
			}
			sinceText := "noch nie"
			if seen > 0 {
				sinceText = "seit " + textde.OutageDuration(mins) + " nicht"
			}
			title := "Aussen-Waechter meldet sich nicht"
			if notifiedAt > 0 && !catchUp {
				title = "Aussen-Waechter weiterhin stumm"
			}
			ok, off := p.notify(ctx, w, notify.KindOutsideWatcher, title,
				"Der Aussen-Waechter (NAS) hat sich "+sinceText+" gemeldet. "+
					"Ein Ausfall des Servers selbst wuerde so NICHT gemeldet. "+
					"NAS zu Hause pruefen: Strom und Internet da? Laeuft dort die "+
					"DSM-Aufgabe fw-alarm-watch?", now)
			if !ok {
				return "WATCHER_SEND_FAILED"
			}
			var e model.Entry
			if notifiedAt == 0 {
				e = model.NewEntry(model.EvWatcherSilent, now, map[string]any{"minutes": mins})
			}
			c.Store.UpdateRuntime(func(d *model.Runtime) {
				if e != nil {
					d.Log(e)
					d.Watch.WatcherSilentSeenAt = seen
				}
				d.Watch.WatcherNotifiedAt = at
				d.Watch.WatcherPushPending = off
			})
			return "WATCHER_SILENT_NOTIFIED"
		}

		if notifiedAt == 0 {
			return "WATCHER_OK"
		}
		// Pause ab dem letzten Aufruf VOR der Stille (hatte er sich nie
		// gemeldet: ab Beginn der Überwachung).
		from := wa.WatcherSilentSeenAt
		if from == 0 {
			from = wa.WatcherWatchSince
		}
		if from == 0 {
			from = at
		}
		downMins := roundMinutes(at - from)
		// Ging die Stumm-Meldung nie hinaus (Art war abgeschaltet), gibt es
		// auch kein "wieder da" – nur Merker zurück und der Verlaufseintrag.
		ok := true
		if kind.Int("recovery") != 0 && !wa.WatcherPushPending {
			ok, _ = p.notify(ctx, w, notify.KindOutsideWatcher, "Aussen-Waechter wieder da",
				"Der Aussen-Waechter (NAS) meldet sich wieder (Pause ca. "+textde.OutageDuration(downMins)+").", now)
		}
		if !ok {
			return "WATCHER_SEND_FAILED"
		}
		e := model.NewEntry(model.EvWatcherRecovered, now, map[string]any{"minutes": downMins})
		c.Store.UpdateRuntime(func(d *model.Runtime) {
			d.Log(e)
			d.Watch.WatcherNotifiedAt, d.Watch.WatcherSilentSeenAt = 0, 0
			d.Watch.WatcherPushPending = false
		})
		return "WATCHER_RECOVERED"
	})
}
