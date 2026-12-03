package dashapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"fwalarm/internal/bark"
	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/mutes"
	"fwalarm/internal/textde"
	"fwalarm/internal/web"
)

// Versand direkt vom Server an Bark – Alarm an alle und Entwarnung (PHP:
// run_nas_broadcast in dashboard_api.php, bark_broadcast,
// resend_stamped_body und alarm_recipients in lib/common.php). Diesen Weg
// braucht man gerade dann, wenn die Kette der Box klemmt: Er hängt an
// keinem Sichern und öffnet keine Datei (gelesen wird aus dem Speicher), er
// prüft den bestätigten Modus und sendet mit EINER Momentaufnahme, eine
// Nachsendung kann die Empfänger nur verkleinern, und er läuft zu Ende, auch
// wenn der Browser die Verbindung trennt.

// Woher die Empfänger eines Versands stammen (Recipients.Source).
const (
	SourceList   = "list"   // die gepflegte Empfängerliste
	SourceRescue = "rescue" // Notbetrieb: die Not-Kopie recipients.rescue.json
	SourceConfig = "config" // die Not-Liste der Konfiguration (bark_keys_alarm)
)

// Recipients sind die Empfänger, an die ein Alarm JETZT ginge (PHP:
// alarm_recipients): Demo = nur der Demo-Empfänger, UsedFallback = die
// Not-Liste der Konfiguration griff (und hat mindestens einen Key).
type Recipients struct {
	Targets            []model.Target
	Demo, UsedFallback bool
	Source             string // SourceList | SourceRescue | SourceConfig
}

// RecipientsNow: an wen ein Alarm jetzt ginge – aus EINER Momentaufnahme von
// Liste und Demo-Zustand. Dieselbe Rechnung wie beim Versand (recipientsOf);
// der Prüf-Lauf und fw-alarm health fragen hier.
func RecipientsNow(c *core.Core) Recipients {
	return recipientsOf(c, c.Store.State(), c.Cfg(), c.Clock.Now())
}

// recipientsOf rechnet die Empfänger aus der Momentaufnahme st:
//   - Notbetrieb: die Not-Kopie, wie sie beim Start gelesen wurde
//     (model.Rescue.Targets mit der Höchstdauer der Stummschaltung, die
//     die Kopie trägt, sonst der aus der Konfiguration – überfällig Stumme
//     zählen als laut; steht ein gültiger
//     Demo-Empfänger darin, nur er). Keine lesbare Kopie oder keiner ihrer
//     Keys gültig: die Not-Liste der Konfiguration.
//   - Sonst die effektive Liste (model.State.Effective: gültig, einmalig,
//     höchstens 10, überfällig Stumme laut, im Demo-Modus nur der
//     Demo-Empfänger); ist sie leer, die Not-Liste der Konfiguration.
func recipientsOf(c *core.Core, st *model.State, cfg *config.Config, now time.Time) Recipients {
	if c.Store.Emergency() {
		if r, ok := c.Store.Rescue(); ok {
			if targets, demo, ok := r.Targets(now, r.MuteMax(cfg.MuteMaxSeconds)); ok {
				return Recipients{Targets: targets, Demo: demo, Source: SourceRescue}
			}
		}
		return configRecipients(cfg, false)
	}
	if targets := st.Effective(now, st.MuteMax(cfg.MuteMaxSeconds)); len(targets) > 0 {
		return Recipients{Targets: targets, Demo: st.DemoEnabled(), Source: SourceList}
	}
	return configRecipients(cfg, st.DemoEnabled())
}

// ConfigRecipients: die Not-Liste der Konfiguration, bereinigt wie beim
// Versand – fw-alarm health vergleicht ihre Länge mit der Empfängerliste.
func ConfigRecipients(cfg *config.Config) Recipients { return configRecipients(cfg, false) }

// configRecipients: die Not-Liste der Konfiguration, bereinigt wie die
// Firmware – gültig (Leerraum außen zählt nicht), einmalig (sonst zwei
// Critical Alerts mit call=1), höchstens 10; id 0 und ohne Namen (sie lassen
// sich deshalb nicht gezielt nachsenden), laut.
func configRecipients(cfg *config.Config, demo bool) Recipients {
	out := Recipients{Demo: demo, Source: SourceConfig}
	for _, raw := range cfg.BarkKeysAlarm {
		key := config.TrimPHP(raw)
		if !model.ValidKey(key) || len(out.Targets) >= model.MaxRecipients || hasKey(out.Targets, key) {
			continue
		}
		out.Targets = append(out.Targets, model.Target{Key: key})
	}
	out.UsedFallback = len(out.Targets) > 0
	return out
}

func hasKey(ts []model.Target, key string) bool {
	for _, t := range ts {
		if t.Key == key {
			return true
		}
	}
	return false
}

// broadcastKind ist, was Alarm und Entwarnung unterscheidet.
type broadcastKind struct {
	event, started string // Verlaufsereignisse: Ergebnis und "gestartet"
	// text: der Bark-Text ohne Zeitstempel.
	text func(cfg *config.Config) string
	// fields: die Bark-Felder für EINEN Empfänger.
	fields func(cfg *config.Config, body string, t model.Target) map[string]string
	// summary: die Zusammenfassung für Dashboard und Verlauf (nie an Bark –
	// echte Umlaute erlaubt).
	summary func(okCount, count, mutedCount int, demo, resend, fallback bool) string
	empty   string // Antwort, wenn es keine Empfänger gibt (keine Nachsendung)
}

// Sätze, wörtlich aus dashboard_api.php und lib/common.php (die
// Konfigurationsdatei heißt config.toml, Plan "Texts this plan fixes").
const (
	msgBadOnlyIDs   = "Ungültige Empfänger-Auswahl für die Nachsendung – es wurde NICHTS gesendet."
	msgTruncated    = "Die Anfrage kam unvollständig an – es wurde NICHTS gesendet. Seite neu laden."
	msgResendEmpty  = "Keiner der ausgewählten Empfänger steht (noch) in der aktuellen Empfängerliste – es wurde NICHTS gesendet."
	msgMutedSuffix  = " %d davon stumm (Arbeitsmodus, leise/lautlos)."
	msgFallbackUsed = " ACHTUNG: Fallback-Liste aus config.toml verwendet, die Dashboard-Liste ist leer!"
	msgResendPrefix = "Nachsendung: "
	// msgGuard steht vor der Antwort, wenn die Probe-Sperre mindestens einen
	// Empfänger zurückhielt (Plan "Texts this plan fixes"); %s = HH:MM.
	msgGuard = "Probe-Sperre aktiv bis %s – gesendet wurde nur an freigegebene Keys. "
	// lateSuffix: Zusatz einer Nachsendung im Bark-Text (ASCII).
	lateSuffix = " (verspaetet zugestellt)"
)

// Fristen eines Versands.
const (
	// startedWait: so lange wartet ein Versand höchstens darauf, dass
	// "gestartet" auf der Platte steht (Spec §6.2) – eine tote Platte hält
	// den Alarm nicht auf.
	startedWait = 300 * time.Millisecond
	// origAtMaxAge: so alt darf die mitgeschickte Zeit des ursprünglichen
	// Versands (orig_at) sein; resendLogMaxAge: so alt der "gestartet"-
	// Eintrag im Verlauf, der sonst gilt (PHP: RESEND_LOG_MAX_AGE).
	origAtMaxAge    = 86400
	resendLogMaxAge = 6 * 3600
)

// runBroadcast ist der Ablauf von Alarm und Entwarnung (PHP:
// run_nas_broadcast mit bark_send_*_all und bark_broadcast), in dieser
// Reihenfolge:
//
//  0. Kam das Formular unvollständig an: 400, nichts gesendet
//     (refuseTruncated).
//  1. EINE Momentaufnahme: Konfiguration, Zeit und Zustand (Liste und
//     Demo-Modus) – geprüft und gesendet wird mit genau ihr.
//  2. Der bestätigte Modus (expect_demo, Pflicht): fehlt er oder weicht er
//     vom Modus der Empfänger ab, an die gesendet würde (modeOf – im
//     Notbetrieb der Not-Kopie), 409 mode_changed – nichts gesendet,
//     nichts im Verlauf.
//  3. Die Auswahl einer Nachsendung (only_ids): vorhanden, aber unbrauchbar
//     → 400, nichts gesendet; sonst schränkt sie die Empfänger ein (nur
//     ids > 0, die in der Momentaufnahme stehen) – nie mehr Empfänger als
//     ohne sie.
//  4. "gestartet" in den Verlauf; gewartet wird höchstens 300 ms darauf,
//     dass der Eintrag auf der Platte steht.
//  5. Der Bark-Text samt Zeitstempel (bei einer Nachsendung die Zeit des
//     ursprünglichen Versands und der Zusatz), dann an alle Empfänger
//     zugleich – mit einem Kontext, der nicht am Aufrufer hängt: Trennt der
//     Browser die Verbindung, läuft der Versand zu Ende.
//  6. Überfällige Stummschaltungen werden zurückgeschaltet (mutes.Expire,
//     eigene Frist von 5 s) – beim Senden zählten sie schon als laut.
//  7. Das Ergebnis in den Verlauf (mit started_uid = uid von "gestartet"),
//     dann die Antwort mit started_at.
//
// Nichts davon braucht ein gelungenes Sichern; die Antwort bleibt dieselbe,
// wenn Verlauf oder Rückschaltung nicht gesichert werden können.
func runBroadcast(x *Ctx, kind broadcastKind) {
	if refuseTruncated(x) {
		return
	}
	c := x.Core
	cfg, now, st := c.Cfg(), c.Clock.Now(), c.Store.State()
	rcp := recipientsOf(c, st, cfg, now)
	if err := checkExpectedMode(modeOf(st, rcp, c.Store.Emergency()), x.Form.Get("expect_demo"), x.Form.Has("expect_demo")); err != nil {
		var a *answered
		if !errors.As(err, &a) { // checkExpectedMode liefert nur *answered – sonst lieber nichts senden
			web.JSON(x.W, http.StatusConflict, web.Object{{Key: "ok", Value: false}, {Key: "code", Value: "mode_changed"},
				{Key: "message", Value: msgModeStale}})
			return
		}
		web.JSON(x.W, a.status, a.obj)
		return
	}
	onlyIDs, ok := requestedOnlyIDs(x.Form)
	if !ok {
		web.JSON(x.W, http.StatusBadRequest, web.Object{{Key: "ok", Value: false}, {Key: "message", Value: msgBadOnlyIDs}})
		return
	}
	targets := rcp.Targets
	resend, origAt := 0, int64(0)
	if onlyIDs != nil {
		resend = len(onlyIDs)
		origAt = max(0, model.IntOf(x.Form.Get("orig_at")))
		targets = narrow(targets, onlyIDs)
	}

	started := model.NewEntry(kind.started, now, map[string]any{"by": x.Sess.User, "resend": resend, "demo": rcp.Demo})
	c.Store.LogAndWait(started, startedWait) // false: kommt später auf die Platte – der Alarm wartet nicht

	body := stampedBody(c, cfg, kind, onlyIDs != nil, origAt)
	jobs := make([]bark.Job, len(targets))
	for i, t := range targets {
		jobs[i] = bark.Job{Key: t.Key, Fields: kind.fields(cfg, body, t)}
	}
	var sent []bark.Result
	if len(jobs) > 0 {
		sent = c.Bark.PostMany(context.WithoutCancel(x.R.Context()), jobs, cfg.BarkTries())
	}

	ectx, cancel := web.Budget(web.BudgetUI)
	_ = mutes.Expire(ectx, c) // ein Fehlschlag ändert die Antwort nicht; Expire schreibt ihn ins Journal
	cancel()

	results, logged := make([]web.Object, len(targets)), make([]any, len(targets))
	okCount, mutedCount, held := 0, 0, false
	for i, t := range targets {
		r := sent[i]
		if r.OK {
			okCount++
		}
		if t.Muted {
			mutedCount++
		}
		held = held || r.Err == bark.GuardErr
		masked := model.MaskKey(t.Key)
		results[i] = web.Object{{Key: "id", Value: t.ID}, {Key: "key", Value: masked}, {Key: "ok", Value: r.OK},
			{Key: "http", Value: r.HTTP}, {Key: "err", Value: r.Err}, {Key: "muted", Value: t.Muted}, {Key: "label", Value: t.Label}}
		logged[i] = map[string]any{"id": t.ID, "key": masked, "ok": r.OK, "http": r.HTTP, "err": r.Err,
			"muted": t.Muted, "label": t.Label}
	}
	var message string
	switch {
	case len(targets) == 0 && onlyIDs != nil:
		message = msgResendEmpty
	case len(targets) == 0:
		message = kind.empty
	default:
		message = kind.summary(okCount, len(targets), mutedCount, rcp.Demo, onlyIDs != nil, rcp.UsedFallback)
	}
	if held {
		message = guardSentence(c) + message
	}
	allOK := len(targets) > 0 && okCount == len(targets)

	c.Store.Log(model.NewEntry(kind.event, c.Clock.Now(), map[string]any{
		"by": x.Sess.User, "ok": allOK, "message": message, "results": logged, "resend": resend, "demo": rcp.Demo,
		"started_uid": started.Str("uid"),
	}))

	// Reihenfolge der Felder wie PHP (ohne Empfänger: ok, message, results, demo).
	answer := web.Object{{Key: "ok", Value: allOK}, {Key: "demo", Value: rcp.Demo}, {Key: "message", Value: message},
		{Key: "results", Value: results}}
	if len(targets) == 0 {
		answer = web.Object{{Key: "ok", Value: false}, {Key: "message", Value: message}, {Key: "results", Value: results},
			{Key: "demo", Value: rcp.Demo}}
	}
	web.JSON(x.W, http.StatusOK, append(answer, web.Member{Key: "started_at", Value: now.Unix()}))
}

// refuseTruncated: Kam das Formular unvollständig an (web.Form.Truncated –
// mehr als 1000 Paare, ein Teil, der kein Feld ist, ein kaputter Rumpf),
// antwortet es 400 und liefert true: Wer einen Alarm sendet, sendet dann
// NICHTS (Prüfung C-5) – eine weggefallene Auswahl (only_ids) machte aus
// einer Nachsendung sonst still einen Versand an alle. Das Dashboard
// schickt nie so ein Formular. PHP sendete in diesem Fall an alle.
func refuseTruncated(x *Ctx) bool {
	if !x.Form.Truncated() {
		return false
	}
	web.JSON(x.W, http.StatusBadRequest, web.Object{{Key: "ok", Value: false}, {Key: "message", Value: msgTruncated}})
	return true
}

// requestedOnlyIDs liest die Auswahl einer Nachsendung (PHP:
// requested_only_ids): nil, true = kein Feld (Versand an alle). Sonst die
// ids – jede eine ganze Zahl 1–999999999 ohne führende Null, Leerraum um
// sie zählt nicht, doppelte einmal; leer, mehr als 10 oder eine
// unbrauchbare Angabe → false (400, nichts gesendet). Als Liste geschickt
// (only_ids[]=…; PHP: gesetzt, aber kein Text) ist sie ebenfalls
// unbrauchbar – nie ersatzweise an alle.
func requestedOnlyIDs(f *web.Form) ([]int, bool) {
	if !f.Has("only_ids") && !f.IsList("only_ids") {
		return nil, true
	}
	raw := f.Get("only_ids") // eine Liste liest sich als ""
	var ids []int
	for _, part := range strings.Split(raw, ",") {
		id, ok := parseID(config.TrimPHP(part))
		if !ok {
			return nil, false
		}
		if !containsInt(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 || len(ids) > model.MaxRecipients {
		return nil, false
	}
	return ids, true
}

// parseID: PHP '/^[1-9][0-9]{0,8}$/' (nach trim – ein Zeilenende am Ende,
// das PHPs $ durchließe, ist dann schon fort).
func parseID(s string) (int, bool) {
	if len(s) < 1 || len(s) > 9 || s[0] < '1' || s[0] > '9' {
		return 0, false
	}
	n := 0
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, true
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// narrow: nur die Empfänger mit einer der ids (id > 0) – in ihrer
// Reihenfolge; die Auswahl kann nur verkleinern (im Demo-Modus bleibt es
// beim Demo-Empfänger, die Not-Liste hat keine ids).
func narrow(ts []model.Target, ids []int) []model.Target {
	out := make([]model.Target, 0, len(ts))
	for _, t := range ts {
		if t.ID > 0 && containsInt(ids, t.ID) {
			out = append(out, t)
		}
	}
	return out
}

// stampedBody: der Bark-Text mit Zeitstempel (PHP: resend_stamped_body). Ein
// frischer Versand trägt die Zeit jetzt. Eine Nachsendung trägt – wie die
// Nachsende-Runden der Firmware – die Zeit des URSPRÜNGLICHEN Versands und
// den Zusatz " (verspaetet zugestellt)": orig_at, wenn es höchstens 24 h alt
// und nicht in der Zukunft ist; sonst der jüngste "gestartet" desselben
// Versands ohne resend aus dem Verlauf (aus dem Speicher), wenn er
// höchstens 6 h alt ist; sonst jetzt.
func stampedBody(c *core.Core, cfg *config.Config, kind broadcastKind, resend bool, origAt int64) string {
	now := c.Clock.Now()
	loc := cfg.Location()
	if !resend {
		return textde.Stamp(now, loc) + kind.text(cfg)
	}
	at := int64(0)
	if origAt > 0 && origAt <= now.Unix() && now.Unix()-origAt <= origAtMaxAge {
		at = origAt
	}
	if at == 0 {
		mark := []byte(`"event":"` + kind.started + `"`)
		found := c.Store.HistoryScan(1, 0,
			func(line []byte) bool { return bytes.Contains(line, mark) },
			func(e model.Entry) bool { return e.Str("event") == kind.started && !e.Bool("resend") })
		at = now.Unix()
		if len(found) == 1 {
			if logAt := found[0].Int("log_at"); logAt > 0 && now.Unix()-logAt <= resendLogMaxAge {
				at = logAt
			}
		}
	}
	return textde.Stamp(time.Unix(at, 0), loc) + kind.text(cfg) + lateSuffix
}

// guardSentence: der feste Satz vor der Antwort, wenn die Probe-Sperre
// Empfänger zurückhielt – mit ihrem Ende (Ortszeit der Konfiguration).
func guardSentence(c *core.Core) string {
	cfg := c.Cfg()
	_, until, _ := cfg.SendGuard(time.Time{}) // das Ende, auch wenn sie inzwischen abgelaufen ist
	hhmm := "--:--"                           // inzwischen ohne Sperre geladen: das Ende ist nicht mehr bekannt
	if !until.IsZero() {
		hhmm = until.In(cfg.Location()).Format("15:04")
	}
	return fmt.Sprintf(msgGuard, hhmm)
}
