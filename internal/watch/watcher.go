// Package watch ist der Prüf-Lauf im Server (Spec §6.5; PHP:
// cron/check_offline.php, dort ein eigener Prozess alle 15 min): der volle
// Lauf mit seinen Abschnitten, der Minutentakt dazwischen, das Lebenszeichen
// des Servers, die Auszeit-Regel nach einem Neustart und der EINE Weg, auf
// dem der Prüf-Lauf an den Admin meldet (Notify, mit Sperrfrist nach einem
// Fehlschlag). Die Abschnitte selbst hängen Aufgaben 22 und 23 an (AddFull,
// AddMinute); hier liegt nur, was jeder volle Lauf ohnehin tut: überfällige
// Stummschaltungen zurückschalten, verfallene Befehle abräumen, abgelaufene
// Sitzungen löschen – und last_run_at festhalten.
package watch

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/mutes"
	"fwalarm/internal/notify"
	"fwalarm/internal/store"
	"fwalarm/internal/web"
)

// Section ist ein Abschnitt des vollen Laufs oder des Minutentakts: Er prüft,
// meldet über w.Notify und liefert sein Kennwort für die Zeile des Laufs
// ("" = nichts zu sagen). now ist die Wanduhr beim Beginn des Laufs – für
// Merker und Texte, nie zum Messen vergangener Zeit. ctx endet, wenn der
// Server beendet wird.
type Section func(ctx context.Context, w *Watcher, now time.Time) (token string)

// ErrStopped: Der Prüf-Lauf nimmt keine Anforderung mehr an – der Server
// wird beendet (fw-alarm check bekommt dann einen Fehler statt einer Zeile).
var ErrStopped = errors.New("der Server wird gerade beendet – kein Prüf-Lauf mehr")

// ErrAborted: Der volle Lauf brach ab, weil der Server beendet wird – seine
// Zeile wäre unvollständig; last_run_at und last_run_line bleiben, wie sie
// waren.
var ErrAborted = errors.New("der Prüf-Lauf brach ab – der Server wird gerade beendet")

// Watcher ist der Prüf-Lauf eines Servers.
type Watcher struct {
	c         *core.Core
	startedAt time.Time

	// life endet mit Run: Ein laufender voller Lauf bricht dann ab (seine
	// Abschnitte bekommen diesen Kontext), und es beginnt keiner mehr.
	life    context.Context
	endLife context.CancelFunc

	mu      sync.Mutex
	full    []Section // Abschnitte des vollen Laufs, in der Reihenfolge von AddFull
	minute  []Section // Abschnitte des Minutentakts
	every   []Section // Abschnitte für jede Minute (AddEveryMinute)
	current *flight   // der laufende volle Lauf (nil = keiner)
	// startCause: die Ursache eines Notbetriebs aus store.Open (OnStart).
	startCause string
	flights    sync.WaitGroup

	// runMu: Voller Lauf und Minutentakt laufen nie zugleich.
	runMu sync.Mutex
}

// flight ist ein laufender voller Lauf; wer ihn anfordert, während er läuft,
// wartet auf ihn und bekommt seine Zeile.
type flight struct {
	done chan struct{} // geschlossen, sobald line und err feststehen
	line string
	err  error // ErrAborted: Der Lauf brach beim Beenden des Servers ab
}

// New baut den Prüf-Lauf für c; startedAt ist der Start des Servers (für die
// Auszeit-Regel). Er läuft erst mit Run.
func New(c *core.Core, startedAt time.Time) *Watcher {
	life, end := context.WithCancel(context.Background())
	return &Watcher{c: c, startedAt: startedAt, life: life, endLife: end}
}

// AddFull hängt einen Abschnitt an den vollen Lauf (vor die Aufräumarbeiten,
// die jeder volle Lauf zuletzt tut).
func (w *Watcher) AddFull(s Section) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.full = append(w.full, s)
}

// AddMinute hängt einen Abschnitt an den Minutentakt.
func (w *Watcher) AddMinute(s Section) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.minute = append(w.minute, s)
}

// AddEveryMinute hängt einen Abschnitt an, der jede Minute läuft: im
// Minutentakt, im vollen Lauf (nach dessen Abschnitten, vor den
// Aufräumarbeiten) und auch bei check_interval_seconds = 0, wenn sonst
// nichts selbsttätig läuft. Für Arbeit, die nie liegen bleiben darf, auch
// wenn der Admin die Prüfungen abgeschaltet hat.
func (w *Watcher) AddEveryMinute(s Section) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.every = append(w.every, s)
}

// RunFull führt einen vollen Lauf aus und liefert seine Zeile (die
// Kennwörter der Abschnitte, mit " | " verbunden). Läuft schon einer, wartet
// der Aufruf auf ihn und bekommt dessen Zeile – Läufe überschneiden sich nie.
// Endet ctx vorher, kehrt der Aufruf mit "" zurück (der Lauf selbst geht zu
// Ende); nach dem Ende von Run ebenso, ohne Lauf.
func (w *Watcher) RunFull(ctx context.Context) string {
	line, _ := w.Full(ctx)
	return line
}

// Full ist RunFull mit dem Grund, warum es keine Zeile gibt: ErrStopped
// (der Server wird beendet), ErrAborted (der Lauf brach dabei ab) oder der
// Fehler von ctx.
func (w *Watcher) Full(ctx context.Context) (string, error) {
	w.mu.Lock()
	if w.life.Err() != nil {
		w.mu.Unlock()
		return "", ErrStopped
	}
	f := w.current
	if f == nil {
		f = &flight{done: make(chan struct{})}
		w.current = f
		w.flights.Add(1)
		go w.fly(f)
	} else {
		w.c.Log.Info("Prüf-Lauf läuft schon – die Anforderung bekommt seine Zeile")
	}
	w.mu.Unlock()
	select {
	case <-f.done:
		if f.err != nil {
			return "", f.err
		}
		return f.line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// fly führt den vollen Lauf f aus – auf einer eigenen Goroutine, damit ein
// Aufrufer, dessen ctx endet, nicht den Lauf abbricht, den andere abwarten.
func (w *Watcher) fly(f *flight) {
	defer w.flights.Done()
	defer func() {
		if r := recover(); r != nil { // die Abschnitte fangen ihre selbst; dies ist der Rahmen
			w.logPanic("Rahmen des vollen Laufs", r)
			f.line = panicToken
		}
		w.mu.Lock()
		w.current = nil
		w.mu.Unlock()
		close(f.done)
	}()
	w.runMu.Lock()
	defer w.runMu.Unlock()
	f.line, f.err = w.runSections(w.life, w.fullSections(), true)
}

// RunMinute führt die Abschnitte des Minutentakts aus, danach die für jede
// Minute. Läuft gerade ein voller Lauf (oder ein anderer Minutentakt),
// entfällt er: Box offline/wieder da und die Störungen des Servers prüft
// der volle Lauf in eigenen Abschnitten (boxOffline, ownFaultsFull), die
// Abschnitte für jede Minute führt er selbst aus; was dabei ausfällt, holt
// die nächste Minute nach.
func (w *Watcher) RunMinute(ctx context.Context) {
	w.runTick(ctx, true)
}

// runEveryMinute: nur die Abschnitte für jede Minute (der Zeitplan bei
// check_interval_seconds = 0).
func (w *Watcher) runEveryMinute(ctx context.Context) {
	w.runTick(ctx, false)
}

func (w *Watcher) runTick(ctx context.Context, withMinute bool) {
	if !w.runMu.TryLock() {
		return
	}
	defer w.runMu.Unlock()
	w.mu.Lock()
	var sections []Section
	if withMinute {
		sections = append(sections, w.minute...)
	}
	sections = append(sections, w.every...)
	w.mu.Unlock()
	if len(sections) == 0 {
		return
	}
	_, _ = w.runSections(ctx, sections, false) // die Zeile des Minutentakts geht nirgendwohin
}

// fullSections: die angehängten Abschnitte, die für jede Minute, danach die
// Aufräumarbeiten.
func (w *Watcher) fullSections() []Section {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := append([]Section(nil), w.full...)
	out = append(out, w.every...)
	return append(out, expireMutes, expireCommands, sweepSessions)
}

// panicToken: das Kennwort eines Abschnitts, der mit einem Laufzeitfehler
// endete (der Rest des Laufs geht weiter).
const panicToken = "ABSCHNITT_FEHLER (siehe Journal)"

// runSections führt die Abschnitte nacheinander aus und liefert die Zeile.
// full: ein voller Lauf – er hält last_run_at und seine Zeile fest und
// schreibt sie ins Journal. Endet ctx (der Server wird beendet), beginnt
// kein Abschnitt mehr; ein so abgebrochener voller Lauf hält nichts fest
// (seine Zeile bürgte sonst für Abschnitte, die nicht liefen) und liefert
// ErrAborted.
func (w *Watcher) runSections(ctx context.Context, sections []Section, full bool) (string, error) {
	now := w.c.Clock.Now()
	var tokens []string
	for i, s := range sections {
		if ctx.Err() != nil {
			break
		}
		if tok := w.section(ctx, i, s, now); tok != "" {
			tokens = append(tokens, tok)
		}
	}
	line := strings.Join(tokens, " | ")
	if ctx.Err() != nil {
		if full {
			w.c.Log.Info("Prüf-Lauf abgebrochen – der Server wird beendet", "zeile", line)
		}
		return "", ErrAborted
	}
	if full {
		at := now.Unix()
		w.c.Store.UpdateRuntime(func(d *model.Runtime) {
			d.Watch.LastRunAt = at
			d.Watch.LastRunLine = line
		})
		w.c.Log.Info("Prüf-Lauf", "zeile", line)
	}
	return line, nil
}

// section führt einen Abschnitt aus; ein Laufzeitfehler darin beendet nur
// ihn.
func (w *Watcher) section(ctx context.Context, i int, s Section, now time.Time) (tok string) {
	defer func() {
		if r := recover(); r != nil {
			w.logPanic(fmt.Sprintf("Abschnitt %d", i+1), r)
			tok = panicToken
		}
	}()
	return s(ctx, w, now)
}

// logPanic schreibt einen abgefangenen Laufzeitfehler ins Journal – Art und
// Stapel, nie den Wert (er könnte Daten tragen).
func (w *Watcher) logPanic(where string, r any) {
	kind := fmt.Sprintf("%T", r)
	if rerr, ok := r.(runtime.Error); ok {
		kind = rerr.Error()
	}
	w.c.Log.Error("Laufzeitfehler im Prüf-Lauf abgefangen", "wo", where, "art", kind, "stapel", string(debug.Stack()))
}

// --- Aufräumarbeiten jedes vollen Laufs ------------------------------------

// housekeepingBudget: Frist einer festen Änderung neben einer Anfrage (Plan:
// 5 s) – abgeleitet vom Kontext des Laufs, damit das Beenden des Servers sie
// nicht abwarten muss.
const housekeepingBudget = 5 * time.Second

// expireMutes: überfällige Stummschaltungen zurück auf laut. Den Fehler
// schreibt mutes.Expire selbst ins Journal (höchstens einmal je Minute).
func expireMutes(ctx context.Context, w *Watcher, _ time.Time) string {
	ctx, cancel := context.WithTimeout(ctx, housekeepingBudget)
	defer cancel()
	_ = mutes.Expire(ctx, w.c) // meldet sich selbst im Journal; der Lauf geht weiter
	return ""
}

// errNotExpired: Im Entwurf verfällt (inzwischen) nichts – nichts sichern.
var errNotExpired = errors.New("nichts verfallen")

// expireCommands: ein zu lange wartender Befehl verfällt – EINE Änderung mit
// der Frist 5 s, nur wenn der Schnappschuss einen solchen zeigt.
func expireCommands(ctx context.Context, w *Watcher, _ time.Time) string {
	c := w.c
	now, ttl := c.Clock.Now(), c.Cfg().PendingCommandTTLSeconds
	cur := c.Store.State().Commands.Current
	if cur == nil || !cur.PendingPast(now, ttl) || c.Store.Emergency() {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, housekeepingBudget)
	defer cancel()
	err := c.Store.Update(ctx, func(d *model.State) error {
		if !d.ExpirePending(now, ttl) {
			return errNotExpired
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNotExpired) && !errors.Is(err, store.ErrEmergency) {
		c.WarnRarely("watch-expire", "verfallener Befehl nicht gesichert – der nächste Lauf versucht es erneut", "err", err)
	}
	return ""
}

// sweepSessions: abgelaufene Sitzungen und solche, deren Zugangsdaten nicht
// mehr passen, löschen.
func sweepSessions(_ context.Context, w *Watcher, _ time.Time) string {
	web.SweepSessions(w.c)
	return ""
}

// --- Meldungen ---------------------------------------------------------------

// Ergebnisse von Notify zusätzlich zu denen von notify.Send.
const Wait = "wait" // Sperrfrist nach einem Fehlschlag: nicht versucht

// retryBlock: Nach einem gescheiterten Versand wird dieselbe Art frühestens
// so viel später erneut versucht (Spec §6.5) – auch im Minutentakt.
const retryBlock = 15 * time.Minute

// Notify sendet eine Meldung der Art kind über notify.Send – der EINE Weg,
// auf dem der Prüf-Lauf an den Admin meldet. Liefert "sent", "failed",
// "off" (Art abgeschaltet oder kein Status-Key: es gilt als erledigt) oder
// "wait": Der letzte Versuch dieser Art scheiterte vor weniger als 15 min,
// nichts versucht.
//
// Gesendet wird nach den Einstellungen des Admins (Dringlichkeit, Ruhezeit,
// Stellvertreter – alles in notify.Send). Danach, wie PHP: Hat der
// Status-Key angenommen, ist last_send_ok_at jetzt, sonst (gescheitert, oder
// nur der Stellvertreter nahm an) last_send_failed_at. Scheiterte der
// Versand, gilt für diese Art die Sperrfrist (watch.retry_after[kind] =
// frühester nächster Versuch); ein angenommener hebt sie auf. "off" ändert
// keinen Merker – auch nicht während einer Sperrfrist (dann "off", nicht
// "wait": eine abgeschaltete Meldung gilt als erledigt) –, ebenso wenig ein
// Versand, den das Beenden des Servers abbrach (ctx). Die Merker sind
// flüchtig: Notify wartet nie auf die Platte. now ist die Wanduhr des
// Laufs; ein frühester Versuch, der weiter als 15 min hinter now liegt (die
// Uhr sprang zurück), zählt, als wäre der Versuch jetzt gescheitert.
func (w *Watcher) Notify(ctx context.Context, kind, title, body string, now time.Time) string {
	if w.blocked(kind, now) {
		if w.offNow(kind) {
			return notify.Off
		}
		return Wait
	}
	res, used := notify.Send(ctx, w.c, kind, title, body, false)
	if res == notify.Off || res == notify.Failed && ctx.Err() != nil {
		// Abgeschaltet – oder abgebrochen, weil der Server beendet wird: Das
		// sagt nichts über Bark, kein Merker, keine Sperrfrist.
		return res
	}
	at := now.Unix()
	primaryOK := res == notify.Sent && !used.PrimaryFailed
	w.c.Store.UpdateRuntime(func(d *model.Runtime) {
		if primaryOK {
			d.Watch.LastSendOkAt = at
		} else {
			d.Watch.LastSendFailedAt = at
		}
		if res == notify.Failed {
			if d.Watch.RetryAfter == nil {
				d.Watch.RetryAfter = map[string]int64{}
			}
			d.Watch.RetryAfter[kind] = now.Add(retryBlock).Unix()
		} else {
			delete(d.Watch.RetryAfter, kind)
		}
	})
	return res
}

// blocked: Gilt für kind noch die Sperrfrist? Liegt ihr Ende weiter als
// 15 min hinter now, wird es auf now + 15 min gesetzt (und so gemerkt) –
// sonst dauerte die Sperre nach einem Rücksprung der Uhr bis zum alten
// Zeitpunkt.
func (w *Watcher) blocked(kind string, now time.Time) bool {
	until, ok := w.c.Store.Runtime().Watch.RetryAfter[kind]
	if !ok {
		return false
	}
	if limit := now.Add(retryBlock).Unix(); until > limit {
		w.c.Store.UpdateRuntime(func(d *model.Runtime) {
			if d.Watch.RetryAfter[kind] > limit {
				d.Watch.RetryAfter[kind] = limit
			}
		})
		until = limit
	}
	return now.Unix() < until
}

// offNow: Lieferte notify.Send jetzt "off" (kein Status-Key, oder die – bekannte
// – Art ist abgeschaltet)? Eine unbekannte Art ist nie "off".
func (w *Watcher) offNow(kind string) bool {
	if model.TrimPHP(w.c.Cfg().BarkKeyStatus) == "" {
		return true
	}
	ks, known := notify.Settings(w.c).Types[kind]
	return known && !ks.Enabled
}
