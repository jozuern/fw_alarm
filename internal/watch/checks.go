package watch

import (
	"context"
	"slices"
	"strings"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/notify"
	"fwalarm/internal/store"
	"fwalarm/internal/textde"
)

// Die Abschnitte des vollen Laufs – dieselben wie im
// früheren PHP-Wächter cron/check_offline.php, in derselben Reihenfolge und mit
// denselben Kennwörtern: Selbsttest des Speichers → Box offline/wieder da →
// Demo-Modus → Stumme (täglich) → dauerhaft Stumme (wöchentlich) →
// Auffälligkeiten an der Box → Wochenbericht → Außen-Wächter → Störungen des
// Servers selbst (ownfaults.go); danach die Aufräumarbeiten des Watchers. Der
// Minutentakt prüft "Box offline/wieder da", versucht die Meldungen über
// Störungen des Servers selbst (Notbetrieb, Konfiguration, vorgemerkte) und
// schickt gesammelte Meldungen zu Passkeys.
//
// Die drei Ausfall-Abläufe (Speicher, Box, Außen-Wächter) folgen denselben
// Regeln (CLAUDE.md, "Meldungen an den Admin"): erste Meldung nur bei
// angenommener Zustellung, Erinnerung im eingestellten Abstand, eine
// abgeschaltet fällige Meldung wird nach dem Wiedereinschalten nachgeholt
// (*_push_pending), ohne zugestellte Ausfall-Meldung kein "wieder da". Sie
// sind bewusst NICHT zu einer gemeinsamen Funktion zusammengelegt (eigene
// Merker; "Box OFFLINE" ist die wichtigste Meldung) – wer eine dieser Regeln
// ändert, muss sie in ALLEN DREI Abschnitten ändern (selfcheck.go,
// offline.go, outside.go).
//
// Merker liegen in runtime.watch (flüchtig, nur Speicher); jede Änderung
// geht über Store.UpdateRuntime, ein Verlaufseintrag im selben Zug. Gemeldet
// wird nur über Watcher.Notify (Sperrfrist 15 min nach einem Fehlschlag).
// Endet ctx (der Server wird beendet), ändert ein Abschnitt nichts mehr.

// Checks hält die Abschnitte und den Zustand des laufenden vollen Laufs.
type Checks struct {
	// selfTestWait: so lange wartet der Selbsttest höchstens auf die Platte.
	selfTestWait time.Duration
	// selfRunning: Antwort des Selbsttests, der noch läuft (nil = keiner) –
	// nur volle Läufe fassen es an, die sich nie überschneiden.
	selfRunning chan store.SelfTest
	// p: der laufende volle Lauf (begin … end). Volle Läufe und Minutentakt
	// überschneiden sich nie (Watcher.runMu), der Minutentakt hat seinen
	// eigenen.
	p *pass
}

// NewChecks liefert die Abschnitte; Register hängt sie an einen Watcher.
func NewChecks() *Checks { return &Checks{selfTestWait: 10 * time.Second} }

// Register hängt die Abschnitte an w – in der Reihenfolge von
// check_offline.php, danach die Meldungen über Störungen des Servers
// selbst – und "Box offline/wieder da" sowie diese Meldungen an den
// Minutentakt; die gesammelten Meldungen zu Passkeys laufen jede Minute.
func (k *Checks) Register(w *Watcher) {
	for _, s := range []Section{
		k.begin,
		k.storage,        // 0) Kann das Dashboard selbst noch speichern?
		k.boxOffline,     // 1) Box offline / wieder da
		k.demo,           // 2) Demo-Modus vergessen?
		k.mutes,          // 3) Stumme: Erinnerung
		k.permanentMutes, // 4) Dauerhaft Stumme: seltene Erinnerung
		k.boxHealth,      // 5) Auffälligkeiten an der Box
		k.weeklyReport,   // 6) Wochenbericht
		k.outsideWatcher, // 7) Außen-Wächter verstummt?
		k.ownFaultsFull,  // neu: Störungen des Servers selbst (ownfaults.go)
		k.end,
	} {
		w.AddFull(s)
	}
	w.AddMinute(k.minute)
	w.AddMinute(ownFaultsMinute)
	w.AddEveryMinute(passkeyNotices)
}

// passkeyNotices: die gesammelten Meldungen zu Passkeys, deren Fenster
// abgelaufen ist (notify.FlushPasskeyNotices; je Konto höchstens eine
// Meldung in 10 min) – jede Minute, auch im vollen Lauf und bei
// check_interval_seconds = 0 (AddEveryMinute): Gesammeltes bleibt so nie
// liegen.
func passkeyNotices(_ context.Context, w *Watcher, _ time.Time) string {
	notify.FlushPasskeyNotices(w.c)
	return ""
}

// pass ist der Zustand eines Laufs: was für alle Abschnitte gilt und welche
// fälligen Meldungen abgeschaltet waren.
type pass struct {
	disabled   bool            // kein Status-Key: nichts prüfen, nichts melden
	set        notify.Resolved // Einstellungen "Meldungen an mich", einmal je Lauf
	loc        *time.Location  // Zeitzone der Konfiguration (Zeitstempel, Wochentag)
	threshold  int64           // Schwelle "Box offline" in s (ohne Zustellung der Box; offlineAfter)
	suppressed []string        // Arten, die fällig waren, aber abgeschaltet sind
	cfg        *config.Config  // Konfiguration des Laufs
	c          *core.Core
}

func newPass(c *core.Core) *pass {
	cfg := c.Cfg()
	set := notify.Settings(c)
	// Eigene, großzügigere Schwelle als die Anzeige im Dashboard, nie kürzer
	// als sie (PHP: max(offline_after_seconds, offline_after_s)).
	threshold := int64(max(cfg.OfflineAfterSeconds, set.Types[notify.KindBoxOffline].Int("offline_after_s")))
	return &pass{
		disabled:  model.TrimPHP(cfg.BarkKeyStatus) == "",
		set:       set,
		loc:       cfg.Location(),
		threshold: threshold,
		cfg:       cfg,
		c:         c,
	}
}

// notify meldet über Watcher.Notify, mit dem Zeitstempel vor dem Text (PHP:
// $notify im Wächter). ok: gemeldet – oder abgeschaltet (off), dann gilt der
// Fall als erledigt, die Art steht in der Zeile unter OHNE_PUSH. Gescheitert,
// in der Sperrfrist oder abgebrochen: nicht ok, nichts gilt als gemeldet.
func (p *pass) notify(ctx context.Context, w *Watcher, kind, title, body string, now time.Time) (ok, off bool) {
	res := w.Notify(ctx, kind, title, textde.Stamp(now, p.loc)+body, now)
	if res == notify.Off {
		if !slices.Contains(p.suppressed, kind) {
			p.suppressed = append(p.suppressed, kind)
		}
		return true, true
	}
	return res == notify.Sent, false
}

// offlineAfter: die Schwelle "Box offline" in s für den letzten Push box –
// threshold, während einer Alarm-Zustellung der Box mindestens 600 s
// (model.OfflineAfter, dieselbe Regel wie die Anzeige im Dashboard).
func (p *pass) offlineAfter(box *model.BoxStatus) int64 {
	return int64(model.OfflineAfter(box, int(p.threshold)))
}

// kind: die Einstellungen einer Art in diesem Lauf.
func (p *pass) kind(name string) notify.KindSettings { return p.set.Types[name] }

// cur: der laufende volle Lauf (begin hat ihn angelegt; fehlt er, weil begin
// mit einem Laufzeitfehler endete, ein neuer).
func (k *Checks) cur(w *Watcher) *pass {
	if k.p == nil {
		k.p = newPass(w.c)
	}
	return k.p
}

// disabledToken: der ganze Lauf ohne Status-Key (PHP nennt config.php).
const disabledToken = "DISABLED (bark_key_status fehlt in config.toml; Stumm-Ablauf lief trotzdem)"

// begin legt den Lauf an. Ohne Status-Key prüft er nichts (bewusst: so kann
// der Server ohne Meldungen laufen) – die Aufräumarbeiten laufen trotzdem.
func (k *Checks) begin(_ context.Context, w *Watcher, _ time.Time) string {
	k.p = newPass(w.c)
	if k.p.disabled {
		return disabledToken
	}
	return ""
}

// end: Fällige, aber abgeschaltete Meldungen sichtbar machen (sonst sähe
// "NOTIFIED_OFFLINE" nach einem Push aus) und den Lauf schließen.
func (k *Checks) end(_ context.Context, w *Watcher, _ time.Time) string {
	p := k.cur(w)
	k.p = nil
	if len(p.suppressed) == 0 {
		return ""
	}
	return "OHNE_PUSH (im Dashboard abgeschaltet): " + strings.Join(p.suppressed, ", ")
}

// minute: "Box offline/wieder da" im Minutentakt, mit eigenem Lauf (die
// Störungen des Servers hängt Register als eigenen Abschnitt daneben).
func (k *Checks) minute(ctx context.Context, w *Watcher, now time.Time) string {
	p := newPass(w.c)
	if p.disabled {
		return ""
	}
	return boxOfflineSection(ctx, w, now, p)
}

// listSection: ein Abschnitt, der aus der Empfängerliste liest
// (Erinnerungen an Demo-Modus und Stumme, Wochenbericht) – im Notbetrieb
// ausgesetzt: Dann ist der Zustand leer (die Liste ist nicht lesbar), der
// Bericht meldete "0 Empfaenger", die Erinnerungen schwiegen, obwohl die
// Not-Kopie im Demo-Modus stehen kann. Was sie sagen würden (Empfänger,
// Demo-Empfänger, Stumme), trägt alle 24 h die Meldung "Dashboard
// NOTBETRIEB" (ownfaults.go); ihre Merker bleiben unberührt.
func (k *Checks) listSection(ctx context.Context, w *Watcher, fn func(p *pass) string) string {
	if w.c.Store.Emergency() {
		k.cur(w)
		return ""
	}
	return k.fullSection(ctx, w, fn)
}

// fullSection: ein Abschnitt des vollen Laufs, nur mit Status-Key und
// solange der Server nicht beendet wird.
func (k *Checks) fullSection(ctx context.Context, w *Watcher, fn func(p *pass) string) string {
	p := k.cur(w)
	if p.disabled || ctx.Err() != nil {
		return ""
	}
	return fn(p)
}
