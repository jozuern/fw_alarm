package watch

import (
	"context"
	"sync"
	"time"
)

// Zeitplan (Spec §6.5): Jede Minute ein Lebenszeichen – unabhängig von
// check_interval_seconds –, beim Start und beim Beenden noch eins. Der erste
// volle Lauf 60 s nach dem Start, danach alle check_interval_seconds; jede
// Minute dazwischen der Minutentakt. check_interval_seconds = 0: keine
// selbsttätigen Läufe (beide Takte), nur das Lebenszeichen und die
// Abschnitte für jede Minute (AddEveryMinute).
//
// Vergangene Zeit misst allein Clock.After – nie ein Vergleich zweier
// Uhrzeiten: Springt die Wanduhr (NTP, von Hand), verschiebt das keinen
// Lauf, es holt keinen nach und lässt keinen aus. Lebenszeichen und Läufe
// haben je eine eigene Schleife: Ein langer voller Lauf hält das
// Lebenszeichen nicht auf.

const (
	tick     = time.Minute      // Lebenszeichen und Minutentakt
	firstRun = 60 * time.Second // erster voller Lauf nach dem Start
)

// Run lässt den Zeitplan laufen, bis ctx endet. Danach nimmt der Prüf-Lauf
// nichts mehr an (Full liefert ErrStopped), ein laufender voller Lauf bricht
// ab (seine Abschnitte bekommen einen beendeten Kontext) und wird
// abgewartet; zuletzt das Lebenszeichen beim Beenden. Run läuft höchstens
// einmal.
func (w *Watcher) Run(ctx context.Context) {
	w.c.Store.Lifebeat()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		w.guard("Lebenszeichen", func() { w.lifebeats(ctx) })
	}()
	w.guard("Zeitplan", func() { w.schedule(ctx) })
	<-ctx.Done() // endete der Zeitplan durch einen Laufzeitfehler: das Lebenszeichen läuft weiter
	wg.Wait()

	w.mu.Lock()
	w.endLife()
	w.mu.Unlock()
	w.flights.Wait()
	w.c.Store.Lifebeat()
}

// guard führt fn aus und fängt einen Laufzeitfehler ab (ins Journal, ohne
// Wert).
func (w *Watcher) guard(name string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			w.logPanic(name, r)
		}
	}()
	fn()
}

// lifebeats: jede Minute ein Lebenszeichen, bis ctx endet.
func (w *Watcher) lifebeats(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.c.Clock.After(tick):
		}
		w.c.Store.Lifebeat()
	}
}

// schedule: volle Läufe und Minutentakt, bis ctx endet. elapsed ist die
// vergangene Zeit seit dem Start, zusammengezählt aus den abgewarteten
// Dauern (die Dauer eines Laufs zählt nicht mit – der Abstand zum nächsten
// beginnt nach ihm). Der Abstand wird bei jedem Schritt aus der geltenden
// Konfiguration gelesen (begrenzt: config.CheckInterval), so gilt ein
// geänderter Wert ab dem nächsten Schritt.
func (w *Watcher) schedule(ctx context.Context) {
	var elapsed, lastFull time.Duration
	ranFull := false
	nextTick := tick
	for {
		interval := w.c.Cfg().CheckInterval()
		next := nextTick
		fullDue := time.Duration(-1)
		if interval > 0 {
			fullDue = firstRun
			if ranFull {
				fullDue = lastFull + interval
			}
			next = min(next, max(fullDue, elapsed))
		}
		select {
		case <-ctx.Done():
			return
		case <-w.c.Clock.After(next - elapsed):
		}
		elapsed = next
		for nextTick <= elapsed {
			nextTick += tick
		}
		if w.c.Cfg().CheckInterval() <= 0 { // abgeschaltet: nur, was jede Minute läuft
			w.runEveryMinute(ctx)
			continue
		}
		if fullDue >= 0 && elapsed >= fullDue {
			w.RunFull(ctx)
			lastFull, ranFull = elapsed, true
			continue
		}
		w.RunMinute(ctx)
	}
}
