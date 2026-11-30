package watch

import (
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

// Auszeit-Regel (Spec §6.5, "Keine Geister nach einer Auszeit des
// Servers"): Solange der Server aus war, konnte ihn niemand erreichen –
// weder die Box noch der Außen-Wächter. War er beim Start länger als 90 s
// weg (letztes Lebenszeichen älter) oder fehlt das Lebenszeichen ganz
// (erste Inbetriebnahme, verlorene runtime.json, frisch übernommene Daten),
// zählt die Stille beider deshalb erst ab dem Start: runtime.silence_from.
// Der Merker steht in runtime.json – ein weiterer Neustart kurz darauf
// (dann ist das Lebenszeichen jung) lässt ihn stehen, die Stille zählt
// weiter ab dem ersten Start.

// awayAfter: Länger weg als das = eine Auszeit (das Lebenszeichen kommt jede
// Minute; 90 s lassen Platz für einen Neustart).
const awayAfter = 90 * time.Second

// ApplyStart wendet die Auszeit-Regel auf den Start an (info aus
// store.Open). Ein Lebenszeichen in der Zukunft (die Uhr sprang zurück)
// zählt als jetzt – keine Auszeit.
func (w *Watcher) ApplyStart(info store.StartInfo) {
	last := info.LastLifebeat
	if !last.IsZero() && last.After(w.startedAt) {
		last = w.startedAt
	}
	if !last.IsZero() && w.startedAt.Sub(last) <= awayAfter {
		return
	}
	from := w.startedAt.Unix()
	w.c.Store.UpdateRuntime(func(d *model.Runtime) { d.SilenceFrom = from })
	if last.IsZero() {
		w.c.Log.Info("ohne Lebenszeichen gestartet – Stille von Box und Außen-Wächter zählt ab jetzt")
		return
	}
	w.c.Log.Info("nach einer Auszeit gestartet – Stille von Box und Außen-Wächter zählt ab jetzt",
		"weg_s", int64(w.startedAt.Sub(last)/time.Second))
}

// BoxSilentSince: seit wann die Box schweigt – der spätere von ihrem letzten
// Status und silence_from, beide höchstens now. known = false: Die Box hat
// sich nie gemeldet.
func (w *Watcher) BoxSilentSince(now time.Time) (since time.Time, known bool) {
	return w.boxSilentIn(w.c.Store.Runtime(), now)
}

// boxSilentIn ist BoxSilentSince auf dem Schnappschuss rt: Wer danach
// rt.Box liest, sieht denselben Stand (known = true heißt rt.Box != nil).
func (w *Watcher) boxSilentIn(rt *model.Runtime, now time.Time) (since time.Time, known bool) {
	if rt.Box == nil || rt.Box.SeenAt <= 0 {
		return time.Time{}, false
	}
	return silentSince(rt.Box.SeenAt, w.silenceFrom(rt, now), now), true
}

// WatcherSilentSince: seit wann der Außen-Wächter schweigt – wie
// BoxSilentSince, mit seinem letzten Aufruf von api/alive.php. known =
// false: Er hat sich nie gemeldet (dann zählt der Abschnitt ab Beginn der
// Überwachung, PHP: watcher_watch_since).
func (w *Watcher) WatcherSilentSince(now time.Time) (since time.Time, known bool) {
	return w.watcherSilentIn(w.c.Store.Runtime(), now)
}

// watcherSilentIn ist WatcherSilentSince auf dem Schnappschuss rt (known =
// true heißt rt.Watcher != nil).
func (w *Watcher) watcherSilentIn(rt *model.Runtime, now time.Time) (since time.Time, known bool) {
	if rt.Watcher == nil || rt.Watcher.SeenAt <= 0 {
		return time.Time{}, false
	}
	return silentSince(rt.Watcher.SeenAt, w.silenceFrom(rt, now), now), true
}

// silenceFrom: silence_from aus rt – liegt es in der Zukunft (die Uhr sprang
// zurück), wird es auf now gesetzt und so gemerkt. Sonst zählte die Stille
// bis zum alten Zeitpunkt als 0, und "Box OFFLINE" käme um den Sprung zu
// spät (wie blocked() für die Sperrfrist).
func (w *Watcher) silenceFrom(rt *model.Runtime, now time.Time) int64 {
	from, at := rt.SilenceFrom, now.Unix()
	if from <= at {
		return from
	}
	w.c.Store.UpdateRuntime(func(d *model.Runtime) {
		if d.SilenceFrom > at {
			d.SilenceFrom = at
		}
	})
	return at
}

// silentSince: der spätere von seen und from; was in der Zukunft liegt,
// zählt als now.
func silentSince(seen, from int64, now time.Time) time.Time {
	at := min(max(seen, from), now.Unix())
	return time.Unix(at, 0).In(now.Location())
}
