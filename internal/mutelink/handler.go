// Package mutelink ist der Kurzbefehl-Link (PHP: api/mute.php): Jeder
// Empfänger schaltet mit seinem persönlichen Link den EIGENEN Eintrag stumm
// (state=on) oder wieder laut (state=off) – oft automatisch beim Betreten und
// Verlassen der Arbeit (iOS-Kurzbefehl).
//
//	api/mute.php?t=<GEHEIM-TOKEN>&state=on|off       (im Dashboard kopierbar)
//	api/mute.php?key=<EIGENER-BARK-KEY>&state=on|off  (alte Links, gelten weiter)
//
// Die Kenntnis des Tokens (bzw. des eigenen Bark-Keys) ist der Ausweis –
// beides lang und nicht erratbar; einen name=-Parameter gibt es bewusst
// nicht (Namen wären erratbar). Bewusst auch per GET, damit der Kurzbefehl
// ein simples "URL öffnen" sein kann. Stumm heißt: Der Alarm kommt weiter
// als Critical Alert, aber mit der Stumm-Lautstärke; nach der Höchstdauer
// schaltet das Sicherheitsnetz zurück auf laut (mutes.Expire). Der Link kann
// "dauerhaft stumm" beenden (laut ist die sichere Richtung), aber nie setzen.
// Keine Bestätigung an den Betroffenen; auf Wunsch eine Meldung an den Admin
// (Art mute_changed).
package mutelink

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"time"

	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/mutes"
	"fwalarm/internal/notify"
	"fwalarm/internal/store"
	"fwalarm/internal/textde"
	"fwalarm/internal/web"
)

// Bremse gegen Durchprobieren (PHP: MUTE_MAX_FAILURES, MUTE_FAILURE_WINDOW):
// je Absender (web.ThrottleKey: IPv4 einzeln, IPv6 je /64) 20 Fehlversuche
// in einem Fenster von 15 Minuten ab dem ersten, danach 429 für weitere
// FEHLversuche. Sie bremst nur, sie sperrt niemanden sicher aus: Gezählt
// werden höchstens 500 Absender zugleich (ein neuer darüber hinaus wird gar
// nicht gezählt), und wer viele Adressen hat, probiert entsprechend mehr. Die
// eigentliche Sicherung ist die Länge des Tokens (model.NewMuteToken).
const (
	maxFailures   = 20
	failureWindow = 900 * time.Second
)

// sendLimit: so lange darf die Meldung an den Admin dauern (zwei Versuche
// des Bark-Clients brauchen höchstens etwa 21 s).
const sendLimit = 30 * time.Second

// Ergebnisse der Änderung, die nichts sichern.
var (
	errSame     = errors.New("Zustand stimmt schon")
	errNotFound = errors.New("Empfänger nicht (mehr) in der Liste")
)

// Handler ist api/mute.php – jede Methode. In dieser Reihenfolge (wie PHP):
//
//  1. Vorschau (isPreview): 200 "Vorschau - nichts geaendert" als Text, auch
//     für Browser; nichts geprüft, nichts gezählt.
//  2. Bestätigungsseite (GET mit done=on|off): nur die Seite, schaltet nie.
//  3. t, key und state aus dem Rumpf eines POST, sonst aus der Adresse (wie
//     $_POST[…] ?? $_GET[…]: ein im Rumpf vorhandenes, auch leeres Feld
//     gilt), mit trim; state klein geschrieben. Nicht on/off: 400.
//  4. t vorhanden: muss wie ein Token aussehen, sonst wie ein Bark-Key – sonst
//     Fehlversuch.
//  5. Notbetrieb: Die Liste ist nicht lesbar, der Token lässt sich nicht
//     nachsehen – "speichern fehlgeschlagen" (500), NICHT gezählt (das sähe
//     sonst wie ein falscher Token aus).
//  6. Unbekannt im Schnappschuss: Fehlversuch – ohne Änderung der Ablage.
//  7. Mit der Frist des Links (web.BudgetLink, 2 s, Warten eingeschlossen):
//     überfällige Stummschaltungen zurück auf laut (mutes.Expire), dann EINE
//     Änderung (Store.UpdateThen) mit model.ApplyMute, neuer Listen-Version
//     und den Verlaufseinträgen darin. Stimmt der Zustand schon: nichts
//     gesichert, gleiche Antwort (idempotent – ein Geofence löst gern
//     doppelt aus).
//  8. Sichern gescheitert, Frist abgelaufen: 500 "speichern fehlgeschlagen",
//     nicht gezählt. Landet das Sichern nach der Frist doch, gilt die
//     Änderung samt Verlauf und Meldung (UpdateThen) – aber nur, wenn ihr
//     Sichern überhaupt begann: Verbraucht schon mutes.Expire die ganze
//     Frist (2 s), endet die eigene Änderung mit ErrDropped und gilt nie.
//  9. Kurzbefehl: "ok=1 / muted=…"; Browser: 303 auf die Bestätigungsseite.
//
// Ein Fehlversuch zählt in der Bremse "mute" (nur er – ein gültiger Token
// wird nie gebremst, sonst sperrte jemand hinter derselben Adresse die Links
// aller Kollegen): 404 "unbekannter Empfaenger" für ungültige wie unbekannte
// Tokens (verrät nicht, was es gibt), ab dem 21. im Fenster 429.
func Handler(c *core.Core) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) {
		f, ok := web.ParseForm(w, r)
		if !ok {
			return
		}
		if isPreview(r) {
			web.Text(w, http.StatusOK, ansPreview)
			return
		}
		html := wantsHTML(r)
		if r.Method == http.MethodGet {
			if q, ok := parseDone(r); ok {
				tone, headline, detail := donePage(q, c.Cfg().Location())
				writePage(w, http.StatusOK, tone, headline, detail)
				return
			}
		}
		token := model.TrimPHP(field(f, r, "t"))
		key := model.TrimPHP(field(f, r, "key"))
		state := asciiLower(model.TrimPHP(field(f, r, "state")))
		if state != "on" && state != "off" {
			reply(w, html, ansNoState)
			return
		}
		if (token != "" && !model.ValidMuteToken(token)) || (token == "" && !model.ValidKey(key)) {
			reject(c, w, r, html)
			return
		}
		if c.Store.Emergency() {
			storageFailed(w, html)
			return
		}
		if find(c.Store.State(), token, key) < 0 {
			reject(c, w, r, html)
			return
		}
		ctx, cancel := web.Budget(web.BudgetLink)
		defer cancel()
		_ = mutes.Expire(ctx, c) // ein Fehler zeigt sich an der eigenen Änderung (dieselbe Ablage, dieselbe Frist)
		res, err := switchMute(ctx, c, token, key, state == "on")
		switch {
		case errors.Is(err, errNotFound):
			reject(c, w, r, html) // inzwischen gelöscht
			return
		case err != nil && !errors.Is(err, errSame):
			c.WarnRarely("mutelink", warningText(err), "err", err)
			storageFailed(w, html)
			return
		}
		if !html {
			muted := "0"
			if res.want {
				muted = "1"
			}
			web.Text(w, http.StatusOK, "ok=1\nmuted="+muted+"\n")
			return
		}
		redirect(w, redirectQuery(res.want, res.changed, res.entry, res.now.Unix(), res.muteMax))
	}
}

// warningText: die Zeile im Journal, wenn die Änderung nicht galt (ohne
// Token und Key – die stehen in keinem Fehler der Ablage). Nach ErrLate kann
// das Sichern noch landen – dann gilt sie doch.
func warningText(err error) string {
	if errors.Is(err, store.ErrLate) {
		return "Kurzbefehl-Link: Stumm/Laut nicht rechtzeitig gesichert – landet das Sichern noch, gilt die Änderung"
	}
	return "Kurzbefehl-Link: Stumm/Laut nicht gesichert"
}

// result: was die Änderung ergab – der Eintrag danach, ob umgeschaltet
// wurde, die wirksame Höchstdauer und die Zeit des Aufrufs.
type result struct {
	want, changed bool
	entry         model.Recipient
	muteMax       int
	now           time.Time
}

// switchMute schaltet den Eintrag zu token (bzw. key) auf want – EINE
// Änderung. Liefert errSame (nichts zu tun, res trotzdem gefüllt),
// errNotFound oder den Fehler der Ablage. Gilt die Änderung – rechtzeitig
// oder nach der Frist –, geht danach nebenher die Meldung mute_changed
// hinaus (nur, wenn der Admin sie eingeschaltet hat).
func switchMute(ctx context.Context, c *core.Core, token, key string, want bool) (result, error) {
	cfgMax := c.Cfg().MuteMaxSeconds
	res := result{want: want, now: c.Clock.Now()}
	bv := model.BoxKeysVersion(c.Store.Runtime().Box)
	// res schreibt fn vor dem Sichern; after und der Aufrufer lesen es erst
	// danach.
	err := c.Store.UpdateThen(ctx, func(d *model.State) error {
		i := find(d, token, key)
		if i < 0 {
			return errNotFound
		}
		r := &d.Recipients[i]
		res.muteMax = d.MuteMax(cfgMax)
		// Nichts zu tun nur, wenn gespeicherter UND wirksamer Zustand schon
		// stimmen: Eine überfällige Stummschaltung (mutes.Expire kam nicht zum
		// Sichern) ist wirksam schon laut – "stumm" schaltet dann neu stumm
		// (frisches muted_at), statt "bereits stumm" zu melden, während der
		// Alarm laut käme; "laut" speichert laut (die Box alarmiert sonst
		// weiter stumm, sie kennt nur den gespeicherten Zustand).
		if effective := r.Muted && !model.MuteIsStale(*r, res.now, res.muteMax); r.Muted == want && effective == want {
			res.entry = *r
			return errSame
		}
		permanentEnded := model.ApplyMute(r, want, res.now)
		version := d.Bump(bv)
		event := model.EvKeyUnmuted
		if want {
			event = model.EvKeyMuted
		}
		d.Log(keyEvent(event, *r, res.now, map[string]any{"source": "shortcut", "version": version}))
		if permanentEnded {
			// Eine bewusst gesetzte Dauer-Einstellung, nebenbei aufgehoben:
			// eigener Eintrag, sonst sähe man es im Verlauf nicht.
			d.Log(keyEvent(model.EvKeyMutePermanent, *r, res.now,
				map[string]any{"source": "shortcut", "version": version, "permanent": false}))
		}
		res.entry, res.changed = *r, true
		return nil
	}, func() { tellAdmin(c, res.entry.Label, want, res.now) })
	return res, err
}

// keyEvent: Eintrag zu EINEM Empfänger, Key nur maskiert (PHP:
// log_key_event mit by = Kurzbefehl-Link).
func keyEvent(event string, r model.Recipient, now time.Time, extra map[string]any) model.Entry {
	fields := map[string]any{"by": "Kurzbefehl-Link", "label": r.Label, "key": model.MaskKey(r.Key)}
	for k, v := range extra {
		fields[k] = v
	}
	return model.NewEntry(event, now, fields)
}

// tellAdmin: die Meldung mute_changed (ab Werk aus – sonst käme bei jedem
// Kurzbefehl der Kollegen ein Push), nebenher über Core.Bg, nie vor der
// Antwort. Die Zeit im Text ist die des Umschaltens.
func tellAdmin(c *core.Core, label string, muted bool, now time.Time) {
	if !notify.Enabled(c, "mute_changed") {
		return
	}
	what := "wieder LAUT geschaltet."
	if muted {
		what = "STUMM geschaltet."
	}
	body := textde.Stamp(now, c.Cfg().Location()) + label + " hat sich per Kurzbefehl " + what
	c.Bg.Go("Meldung Arbeitsmodus an den Admin", func() {
		ctx, cancel := context.WithTimeout(context.Background(), sendLimit)
		defer cancel()
		notify.Send(ctx, c, "mute_changed", "Arbeitsmodus", body, false) // Ergebnis ohne Folge, wie PHP (best effort)
	})
}

// reject: ein Fehlversuch – gezählt in der Bremse "mute" (sofern sie noch
// Platz für diesen Absender hat, siehe maxFailures); hat er schon 20 im
// Fenster: 429, sonst 404 (PHP: mute_reject).
func reject(c *core.Core, w http.ResponseWriter, r *http.Request, html bool) {
	hit := web.ThrottleHit(c, "mute", web.ThrottleKey(web.ClientIP(c, r)), maxFailures, failureWindow)
	if hit.Blocked {
		reply(w, html, ansTooMany)
		return
	}
	reply(w, html, ansUnknown)
}

// find: die Stelle des Eintrags, zu dem der Token (oder, ohne Token, der
// Bark-Key) gehört; -1 = keiner. Verglichen in konstanter Zeit, über alle
// Einträge (PHP: mute_entry_matches mit hash_equals).
func find(st *model.State, token, key string) int {
	found := -1
	for i, r := range st.Recipients {
		var match int
		if token != "" {
			match = subtle.ConstantTimeCompare([]byte(r.MuteToken), []byte(token))
		} else {
			match = subtle.ConstantTimeCompare([]byte(r.Key), []byte(key))
		}
		if match == 1 && found < 0 {
			found = i
		}
	}
	return found
}

// field: name aus dem Rumpf eines POST, wenn es ihn dort gibt (auch leer),
// sonst aus der Adresse (PHP: $_POST[name] ?? $_GET[name] ?? leer).
func field(f *web.Form, r *http.Request, name string) string {
	if f.Has(name) {
		return f.Get(name)
	}
	v, _ := web.Query(r, name)
	return v
}
