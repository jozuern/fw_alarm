package app

import (
	"bytes"
	"context"
	"strings"
	"time"

	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/watch"
)

// Unterbrochener Versand (Spec §6.7.4): Ein "Alarm an alle" oder eine
// Entwarnung schreibt vor dem Versand "gestartet" (nas_alarm_started bzw.
// false_alarm_started, mit uid) und danach das Ergebnis mit started_uid.
// Findet der Server beim Start ein "gestartet" der letzten 15 min, das eine
// uid hat und das kein späterer Eintrag als started_uid nennt, lief der
// Versand, als der Prozess endete (Absturz, harter Abbruch): Ergebnis
// unbekannt. Dann schreibt er send_interrupted (kind, started_at, demo und
// started_uid – so meldet ein weiterer Neustart denselben Versand nicht noch
// einmal) und warnt den Admin, je Versand einmal. Er sendet NIE von selbst
// nach – ob noch einmal alarmiert wird, entscheidet ein Mensch.

const (
	interruptedWindow = 15 * time.Minute
	// interruptedScan: so viele passende Einträge (neueste zuerst) liest die
	// Suche höchstens – ein Ergebnis ist immer jünger als sein "gestartet",
	// steht also vor ihm.
	interruptedScan = 200

	titleInterrupted = "Dashboard: Versand unterbrochen"
	// interruptedFlushWait: so lange darf das Sichern von Eintrag und
	// Vormerkung den Start aufhalten.
	interruptedFlushWait = 5 * time.Second
	// idInterrupted + uid des "gestartet": eine vorgemerkte Meldung je
	// Versand (Watcher.Prepare fasst gleiche ids zusammen).
	idInterrupted = "send_interrupted:"
)

// interruptedSends: die "gestartet"-Einträge (neueste zuerst), deren Versand
// beim letzten Ende des Servers lief.
func interruptedSends(c *core.Core, now time.Time) []model.Entry {
	started := []byte(`_started"`)
	named := []byte(`"started_uid"`)
	found := c.Store.HistoryScan(interruptedScan, 0,
		func(line []byte) bool { return bytes.Contains(line, started) || bytes.Contains(line, named) },
		func(e model.Entry) bool {
			ev := e.Str("event")
			return ev == model.EvNasAlarmStarted || ev == model.EvFalseAlarmStarted || e.Str("started_uid") != ""
		})
	done := map[string]bool{}
	for _, e := range found {
		if uid := e.Str("started_uid"); uid != "" {
			done[uid] = true
		}
	}
	from := now.Add(-interruptedWindow).Unix()
	var out []model.Entry
	for _, e := range found {
		ev, uid := e.Str("event"), e.Str("uid")
		if (ev != model.EvNasAlarmStarted && ev != model.EvFalseAlarmStarted) || uid == "" || done[uid] {
			continue
		}
		if e.Int("log_at") < from {
			continue
		}
		out = append(out, e)
	}
	return out
}

// reportInterrupted schreibt für jeden unterbrochenen Versand
// send_interrupted und merkt die Meldung an den Admin vor (übersteht einen
// weiteren Neustart, gesendet, sobald Bark annimmt). Erst wenn beides auf
// der Platte liegt (Store.Flush, höchstens 5 s), darf sie hinaus: Stürzte
// der Server gleich nach der Annahme durch Bark ab, fände der nächste Start
// den Versand sonst wieder ohne send_interrupted und meldete ihn noch
// einmal. Scheitert das Sichern, geht sie trotzdem hinaus (lieber doppelt
// als gar nicht). VOR Watcher.OnStart aufzurufen (dessen Versuch nähme die
// Vormerkung sonst vor dem Sichern mit) und bevor Anfragen angenommen
// werden. Liefert die Zahl der gefundenen Versände.
func reportInterrupted(c *core.Core, w *watch.Watcher) int {
	now := c.Clock.Now()
	found := interruptedSends(c, now)
	loc := c.Cfg().Location()
	for i := len(found) - 1; i >= 0; i-- { // älteste zuerst
		s := found[i]
		kind := strings.TrimSuffix(s.Str("event"), "_started")
		at := s.Int("log_at")
		c.Store.Log(model.NewEntry(model.EvSendInterrupted, now, map[string]any{
			"kind": kind, "started_at": at, "demo": s.Bool("demo"), "started_uid": s.Str("uid"),
		}))
		c.Log.Warn("Versand lief beim Neustart – Ergebnis unbekannt, es wird NICHT nachgesendet",
			"art", kind, "gestartet", time.Unix(at, 0).In(loc).Format(time.RFC3339))
		w.Prepare(idInterrupted+s.Str("uid"), titleInterrupted, interruptedBody(kind, time.Unix(at, 0).In(loc)))
	}
	if len(found) == 0 {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), interruptedFlushWait)
	defer cancel()
	if err := c.Store.Flush(ctx); err != nil {
		c.Log.Warn("unterbrochener Versand: Eintrag und Vormerkung nicht gesichert – die Meldung geht trotzdem hinaus, nach einem Absturz evtl. doppelt",
			"err", err)
	}
	w.Kick()
	return len(found)
}

// interruptedBody: der Text der Meldung (ASCII, Plan "Texts this plan fixes").
func interruptedBody(kind string, at time.Time) string {
	what := "Ein Alarm"
	if kind == "false_alarm" {
		what = "Eine Entwarnung"
	}
	return what + " von " + at.Format("15:04") + " lief beim Neustart des Servers - Ergebnis unbekannt. " +
		"Bitte den Verlauf pruefen und ggf. erneut senden. Der Server sendet nicht von selbst nach."
}
