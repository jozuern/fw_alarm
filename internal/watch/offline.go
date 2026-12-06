package watch

import (
	"context"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/notify"
	"fwalarm/internal/textde"
)

// ==== 1) Box offline / wieder da =============================================
// Die wichtigste Meldung des Systems: Kommt sie nie, merkt niemand, dass
// Relaisalarme nicht mehr ausgelöst würden; kommt sie falsch, glaubt ihr
// bald niemand mehr. Läuft im vollen Lauf UND jede Minute dazwischen.

// Die erste "Box OFFLINE" über die Brücke (Spec §6.5): Solange die Box über
// die Brücke auf dem NAS meldet und der Außen-Wächter (er läuft auf demselben
// NAS) eingerichtet ist, hängt der Text davon ab, ob auch er schweigt. Mit
// dem Minutentakt käme die Meldung oft, bevor sich das beurteilen lässt –
// deshalb wartet sie, bis er in den letzten 390 s aufgerufen hat (er lebt →
// es liegt an der Box) oder seit mehr als 540 s schweigt (→ das NAS),
// höchstens 180 s nach der Schwelle. Hat er sich nie gemeldet, sofort.
const (
	bridgeWatcherAlive = 390 // s: so jung = der Außen-Wächter lebt
	bridgeWaitMax      = 180 // s nach der Schwelle: länger wartet die erste Meldung nie
)

// waitToken: Die erste Meldung wartet noch auf den Außen-Wächter (neu in Go).
const waitToken = "OFFLINE_WAIT (Aussen-Waechter abwarten, hoechstens 3 min)"

func (k *Checks) boxOffline(ctx context.Context, w *Watcher, now time.Time) string {
	return k.fullSection(ctx, w, func(p *pass) string { return boxOfflineSection(ctx, w, now, p) })
}

// boxOfflineSection: PHP Abschnitt 1, mit der Stille ab BoxSilentSince
// (Auszeit-Regel).
func boxOfflineSection(ctx context.Context, w *Watcher, now time.Time, p *pass) string {
	if ctx.Err() != nil {
		return ""
	}
	c := w.c
	rt := c.Store.Runtime()
	since, known := w.boxSilentIn(rt, now)
	if !known {
		// Die Box hat sich noch NIE gemeldet (z.B. vor dem ersten Flash) –
		// nichts zu überwachen.
		return "NO_DATA (noch nie ein Status-Push angekommen)"
	}
	at := now.Unix()
	seenAt := rt.Box.SeenAt
	age := at - since.Unix()
	wa := rt.Watch
	notified := wa.OfflineNotified
	// Solange seit der Meldung KEIN neuer Status-Push kam, bleibt die Box
	// offline – auch wenn die Schwelle inzwischen hochgesetzt wurde (sonst
	// käme ein falsches "wieder ONLINE").
	noNewPush := notified && seenAt <= wa.OfflineSeenAt
	// Die Schwelle: läuft laut Push eine Alarm-Zustellung der Box, mindestens
	// 600 s – wie im Dashboard (model.OfflineAfter).
	threshold := p.offlineAfter(rt.Box)
	offline := age > threshold || noNewPush
	// Die Auszeit-Regel gilt für die Schwelle; Text und Verlaufseintrag sagen,
	// wie alt der letzte Status wirklich ist (wie PHP) – nach einer Auszeit
	// des Servers sonst "seit 12 min" bei einem Status von vor Stunden.
	mins := roundMinutes(max(0, at-seenAt))
	kind := p.kind(notify.KindBoxOffline)

	// Text: Solange die Box über die Brücke meldet, kann auch das NAS zu
	// Hause die Ursache sein; schweigt der Außen-Wächter dort ebenfalls, sagt
	// die Meldung das.
	viaBridge := rt.Box.ViaBridge == "1"
	var watcherSilent int64
	watcherKnown := false
	if viaBridge && notify.OutsideWatcherConfigured(p.cfg) {
		if ws, ok := w.watcherSilentIn(rt, now); ok {
			watcherSilent, watcherKnown = at-ws.Unix(), true
		}
	}
	body := boxOfflineText(textde.OutageDuration(mins), viaBridge, watcherSilent, watcherKnown)
	repeat := int64(kind.Int("repeat_hours")) * 3600
	// War die Meldung fällig, während die Art abgeschaltet war (kein Push),
	// und ist sie wieder eingeschaltet: jetzt nachholen – sonst erführe der
	// Admin von einem laufenden Ausfall erst durch "wieder ONLINE".
	catchUp := wa.OfflinePushPending && kind.Enabled

	switch {
	case offline && !notified:
		// watcherKnown: über die Brücke, eingerichtet und je gesehen.
		if watcherKnown && watcherSilent > bridgeWatcherAlive && watcherSilent <= bridgeWatcherSilent &&
			age-threshold < bridgeWaitMax {
			return waitToken
		}
		ok, off := p.notify(ctx, w, notify.KindBoxOffline, "Alarm-Box OFFLINE", body, now)
		if !ok {
			// Nichts gilt als gemeldet; der nächste Versuch frühestens nach
			// der Sperrfrist (Notify).
			return "SEND_FAILED"
		}
		e := model.NewEntry(model.EvBoxOffline, now, map[string]any{"minutes": mins})
		sinceAt := since.Unix()
		c.Store.UpdateRuntime(func(d *model.Runtime) {
			d.Log(e) // gleiche Einmal-Semantik wie die Meldung
			d.Watch.OfflineNotified = true
			d.Watch.OfflineRemindedAt = at
			d.Watch.OfflineSince = sinceAt
			d.Watch.OfflineSeenAt = seenAt
			d.Watch.OfflinePushPending = off
		})
		return "NOTIFIED_OFFLINE"

	case offline && notified && (catchUp || (repeat > 0 && at-wa.OfflineRemindedAt > repeat)):
		// Nachholen bzw. auf Wunsch erinnern – mit demselben Text wie die
		// erste Meldung.
		title := "Alarm-Box weiterhin OFFLINE"
		if catchUp {
			title = "Alarm-Box OFFLINE"
		}
		ok, off := p.notify(ctx, w, notify.KindBoxOffline, title, body, now)
		if !ok {
			return "SEND_FAILED"
		}
		c.Store.UpdateRuntime(func(d *model.Runtime) {
			d.Watch.OfflineRemindedAt = at
			d.Watch.OfflinePushPending = off
		})
		if catchUp {
			return "NOTIFIED_OFFLINE (nachgeholt)"
		}
		return "OFFLINE_REMINDED"

	case !offline && notified:
		from := wa.OfflineSince
		if from == 0 {
			from = at
		}
		downMins := roundMinutes(at - from)
		// "Wieder online" lässt sich getrennt abwählen; ging die Meldung nie
		// hinaus (Art war abgeschaltet), gibt es kein "wieder da" – dann nur
		// Merker zurück und der Verlaufseintrag.
		ok := true
		if kind.Int("recovery") != 0 && !wa.OfflinePushPending {
			ok, _ = p.notify(ctx, w, notify.KindBoxOffline, "Alarm-Box wieder ONLINE",
				"ESP32 meldet sich wieder (Ausfall ca. "+textde.OutageDuration(downMins)+").", now)
		}
		if !ok {
			return "SEND_FAILED"
		}
		e := model.NewEntry(model.EvBoxRecovered, now, map[string]any{"minutes": downMins})
		c.Store.UpdateRuntime(func(d *model.Runtime) {
			d.Log(e)
			d.Watch.OfflineNotified = false
			d.Watch.OfflineSince, d.Watch.OfflineSeenAt = 0, 0
			d.Watch.OfflinePushPending = false
		})
		return "NOTIFIED_RECOVERED"
	}
	if offline {
		return "STILL_OFFLINE (bereits gemeldet)"
	}
	return "OK"
}
