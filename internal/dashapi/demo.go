package dashapi

import (
	"strconv"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/web"
)

// Demo-Modus (PHP: dashboard_api.php, Zweig demo_set, und demo_mode_info in
// lib/common.php): Beide Alarmwege gehen nur an EINEN Empfänger aus der
// Liste – ohne Änderung der Firmware, über die Listen-Version: Jeder Wechsel
// erhöht sie, die Box holt die passende Liste beim nächsten Poll. Demo-Zustand
// und Version ändern sich in EINER Änderung der Ablage – den halb
// geschriebenen Wechsel (und PHPs code=inconsistent, das Zurückrollen, die
// Reparatur) gibt es nicht mehr (Spec §7).

func init() {
	Register("demo_set", Action{Handle: handleDemoSet})
	// Für das Banner: Demo-Modus, Listen-Version des Servers (die Oberfläche
	// vergleicht sie mit der, die die Box meldet) und ob die Box die
	// Demo-Liste nachweislich übernommen hat.
	StatusPart("demo", func(x *Ctx) any {
		return demoInfo(modeNow(x.Core, x.Core.Store.State(), x.Core.Cfg(), x.Core.Clock.Now()))
	})
	StatusPart("nas_keys_version", func(x *Ctx) any { return listVersion(x) })
	StatusPart("demo_sync_ok", demoSyncOK)
}

// demoMode ist der Demo-Modus, wie ein Alarm ihn JETZT erlebt: enabled =
// Alarm und Entwarnung gehen nur an den Demo-Empfänger keyID.
type demoMode struct {
	enabled    bool
	keyID      int
	label, key string
	changedAt  int64
}

// modeOf ist die EINE Rechnung für den Demo-Modus – der Status (Teil demo,
// das Band der Oberfläche), die Prüfung des bestätigten Modus
// (checkExpectedMode) und der Versand (rcp) können so nie auseinanderlaufen:
//   - Sonst (kein Notbetrieb) wie PHP demo_mode_info: der Zustand st, nur
//     bei gesetztem Schalter UND brauchbarem Key (model.State.DemoEnabled –
//     sonst alarmiert der Server die volle Liste).
//   - Im Notbetrieb gilt allein, wohin der Versand geht (rcp aus
//     recipientsOf): Steht in der Not-Kopie ein gültiger Demo-Empfänger,
//     geht ein Alarm nur an ihn – dann zeigt auch der Status den
//     Demo-Modus mit ihm (Aufgabe 20b: der Bildschirm sagte sonst LIVE,
//     während der Alarm eine Person erreichte). Sonst LIVE.
func modeOf(st *model.State, rcp Recipients, emergency bool) demoMode {
	if emergency {
		if rcp.Source == SourceRescue && rcp.Demo && len(rcp.Targets) == 1 {
			t := rcp.Targets[0]
			return demoMode{enabled: true, keyID: t.ID, label: t.Label, key: t.Key}
		}
		return demoMode{}
	}
	if !st.DemoEnabled() {
		return demoMode{changedAt: st.Demo.ChangedAt}
	}
	return demoMode{enabled: true, keyID: st.Demo.KeyID, label: st.Demo.Label, key: st.Demo.Key, changedAt: st.Demo.ChangedAt}
}

// modeNow: modeOf für die Momentaufnahme st – mit den Empfängern, an die
// ein Alarm aus ihr ginge.
func modeNow(c *core.Core, st *model.State, cfg *config.Config, now time.Time) demoMode {
	return modeOf(st, recipientsOf(c, st, cfg, now), c.Store.Emergency())
}

// expect: der Wert von expect_demo, der diesen Modus bestätigt – "0" = LIVE,
// sonst die id des Demo-Empfängers.
func (m demoMode) expect() string {
	if !m.enabled {
		return "0"
	}
	return strconv.Itoa(m.keyID)
}

// demoInfo: der Demo-Modus für die Oberfläche, der Key nur maskiert (PHP:
// demo_mode_info). Oberfläche und Server müssen sich über den Modus einig
// sein (expect_demo) – die Oberfläche bildet ihre Erwartung aus genau
// diesem enabled und key_id.
func demoInfo(m demoMode) web.Object {
	masked := ""
	if m.enabled {
		masked = model.MaskKey(m.key)
	}
	return web.Object{
		{Key: "enabled", Value: m.enabled},
		{Key: "label", Value: m.label},
		{Key: "key_id", Value: m.keyID},
		{Key: "key_masked", Value: masked},
		{Key: "changed_at", Value: m.changedAt},
	}
}

// listVersion: die Listen-Version des Servers; 0 im Notbetrieb (PHP:
// load_alarm_keys liefert dann die leere Liste).
func listVersion(x *Ctx) int {
	if x.Core.Store.Emergency() {
		return 0
	}
	return x.Core.Store.State().KeysVersion
}

// demoSyncOK: "Box hat die Demo-Liste übernommen" nach DERSELBEN Regel wie die
// Sperre des Demo-Alarms über die Box (Version, genau ein Empfänger, frisch;
// model.DemoBlockReason) – das Banner darf nicht "gefahrlos testen" sagen, wo
// der Server sperrt.
func demoSyncOK(x *Ctx) any {
	st := x.Core.Store.State()
	return st.DemoEnabled() &&
		st.DemoBlockReason(x.Core.Store.Runtime().Box, x.Core.Clock.Now(), x.Core.Cfg().OfflineAfterSeconds) == ""
}

// handleDemoSet (dashboard_api.php 449–525): enabled=1 mit id = Demo-Empfänger
// (muss aus der Liste stammen – so gibt es beim Zurückschalten garantiert
// eine nicht leere Liste), sonst LIVE. Ausschalten ist idempotent und erhöht
// IMMER die Version (der Reparaturweg, falls die Box auf einer alten Liste
// sitzt). Verlauf demo_enabled/demo_disabled mit der neuen Version; die
// Antwort trägt den neuen Demo-Zustand.
func handleDemoSet(x *Ctx) {
	enable := x.Form.Get("enabled") == "1"
	id := formID(x)
	now, by, bv := x.Core.Clock.Now(), x.Sess.User, boxVersion(x)
	box := x.Core.Store.Runtime().Box
	loc := x.Core.Cfg().Location()
	apply(x, func(d *model.State) (web.Object, error) {
		var message string
		if enable {
			r := d.Find(id)
			if r == nil {
				return nil, refuse("Demo-Empfänger nicht gefunden. Zuerst im Panel \"Alarm-Empfänger\" anlegen, dann Demo-Modus einschalten.")
			}
			d.Demo = model.Demo{Enabled: true, KeyID: r.ID, Key: r.Key, Label: r.Label, ChangedAt: now.Unix(), By: by}
			message = "DEMO-MODUS aktiviert: Alarme gehen nur noch an \"" + r.Label + "\". " +
				"WICHTIG: Die Box übernimmt das erst nach einigen Sekunden – Banner oben beobachten!"
		} else {
			if d.Demo.Enabled {
				message = "LIVE-Modus aktiv: Alarme gehen wieder an ALLE Empfänger. "
			} else {
				message = "Der Demo-Modus war bereits aus – die volle Liste wird der Box erneut angeboten. "
			}
			message += "Die Box übernimmt die volle Liste nach wenigen Sekunden." +
				demoCooldownWarning(box, d.Commands.Current, now, loc)
			d.Demo = model.Demo{ChangedAt: now.Unix(), By: by}
		}
		version := d.Bump(bv)
		event := model.EvDemoDisabled
		if enable {
			event = model.EvDemoEnabled
		}
		d.Log(model.NewEntry(event, now, map[string]any{"by": by, "label": d.Demo.Label, "version": version}))
		return web.Object{{Key: "ok", Value: true}, {Key: "message", Value: message}, {Key: "demo", Value: demoInfo(modeNow(x.Core, d, x.Core.Cfg(), now))}}, nil
	})
}

// demoCooldownWarning (PHP: demo_alarm_cooldown_warning): ÄLTERE Firmware
// behandelt einen Demo-Alarm wie einen Relaisalarm – danach gilt auch ihre
// Sperrzeit (Standard 300 s), ein ECHTER Relaisalarm darin wird verworfen.
// Wer kurz danach auf LIVE schaltet, muss das wissen. Firmware ab 11/2026
// (erkennbar am immer gesendeten alarm_seq) setzt keine Sperrzeit mehr.
func demoCooldownWarning(box *model.BoxStatus, cur *model.Command, now time.Time, loc *time.Location) string {
	if box != nil {
		for _, f := range box.Fields {
			if f.Name == "alarm_seq" {
				return ""
			}
		}
	}
	if cur == nil || cur.Type != "ALARM" {
		return ""
	}
	executed := cur.State == model.CommandDelivered ||
		(cur.State == model.CommandAcked && cur.AckResult == "executed")
	until := cur.DeliveredAt + 300
	if !executed || until <= now.Unix() {
		return ""
	}
	return " ACHTUNG: Die Box hat gerade einen DEMO-ALARM ausgeführt und erkennt bis ca. " +
		time.Unix(until, 0).In(loc).Format("15:04") + " Uhr keinen neuen Relaisalarm (Sperrzeit nach jedem Alarm). " +
		"Im Ernstfall bis dahin den REAL ALARM benutzen."
}
