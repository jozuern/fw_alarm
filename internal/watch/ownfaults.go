package watch

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"fwalarm/internal/dashapi"
	"fwalarm/internal/model"
	"fwalarm/internal/notify"
	"fwalarm/internal/store"
	"fwalarm/internal/textde"
)

// Meldungen über Störungen des Servers selbst (Spec §7, "Neue Meldungen an
// den Admin"): Lagen, die es in PHP nicht gab. Alle laufen über die Art
// nas_web ("Dashboard defekt", sicherheitsrelevant) – deren Dringlichkeit,
// Ruhezeit und Stellvertreter gelten also auch für sie – und über
// Watcher.Notify (Sperrfrist 15 min nach einem Fehlschlag, für die ganze
// Art). Sie entstehen gerade dann, wenn der Server beschädigt ist (oft nach
// einem Absturz oder Neustart, wenn Bark noch nicht erreichbar ist) – ein
// gescheiterter Versand darf sie nicht verlieren:
//
//   - Einmalige (Rücksprung, verworfene runtime.json bzw. sessions.json, ab
//     Aufgabe 24 der unterbrochene Versand) werden ZUERST in watch.pending
//     vorgemerkt (runtime.json, übersteht einen Neustart) und erst
//     entfernt, wenn Bark angenommen hat – oder die Art abgeschaltet ist
//     bzw. kein Status-Key da ist ("off": gilt wie überall als erledigt).
//     Zeitstempel ist der des Ereignisses.
//   - Wiederkehrende (Notbetrieb, fehlerhafte Konfiguration): sofort, dann
//     alle 24 h, solange der Zustand dauert (emergency_notified_at,
//     config_broken_notified_at); endet er, wird der Merker gelöscht und
//     nichts mehr gesendet. Ein Neustart innerhalb der 24 h bei
//     fortdauerndem Zustand sendet nichts erneut (der Merker liegt in
//     runtime.json). Ist die Art abgeschaltet oder kein Status-Key da, wird
//     kein Merker gesetzt: nach dem Wiedereinschalten kommt die Meldung
//     beim nächsten Versuch.
//
// Versucht wird sofort (OnStart, OnConfig, Queue: auf einer eigenen
// Goroutine, nie im Start oder unter der Sperre des Konfig-Prüfers), dann in
// jedem Minutentakt und in jedem vollen Lauf – nie zwei Versuche zugleich
// (Watcher.runMu).

// Titel und ids der Meldungen (Titel fest, Spec §7).
const (
	titleEmergency   = "Dashboard NOTBETRIEB"
	titleRewind      = "Dashboard: Stand zurueckgesetzt"
	titleDiscarded   = "Dashboard: Laufzeitdaten verworfen"
	titleConfigBroke = "Dashboard: Konfiguration fehlerhaft"

	idRewind            = "rewind"
	idRuntimeDiscarded  = "runtime_discarded"
	idSessionsDiscarded = "sessions_discarded"
)

// repeatEvery: Abstand der wiederkehrenden Meldungen, solange der Zustand
// dauert.
const repeatEvery = 24 * time.Hour

// Texte (ASCII; bark.ASCII sichert ohnehin ab).
const (
	textRuntimeDiscarded = "runtime.json war nicht lesbar und liegt beiseite (runtime.corrupt-*.json), der Server hat leer angefangen. " +
		"Die Box gilt bis zu ihrem naechsten Status als nie gesehen; Merker der Meldungen und Sperren nach Fehlversuchen beginnen neu."
	textSessionsDiscarded = "sessions.json war nicht lesbar und liegt beiseite (sessions.corrupt-*.json): Alle muessen sich neu anmelden."
	textConfigBroken      = "config.toml ist fehlerhaft - es gilt weiter die letzte gueltige Fassung. Alle Sitzungen wurden beendet. " +
		"Den Fehler nennt: fw-alarm check-config"
)

// rewindBody: der Text zum Rücksprung – woraus gestartet wurde, und dass
// die letzte Änderung fehlen kann.
func rewindBody(src model.RewindSource) string {
	var from string
	switch src {
	case model.RewindRestore:
		from = "Der Server ist auf einer zurueckgespielten Sicherung gestartet (fw-alarm state-bump). "
	case model.RewindPrev:
		from = "Der Server ist auf der Vorfassung gestartet (state.prev.json) - state.json fehlte oder war nicht lesbar. "
	default: // ältere Quelle (model.RewindSource)
		from = "Der Server ist auf einem zurueckgesetzten Stand gestartet (Nummern um 1000 angehoben). "
	}
	return from + "Die letzte Aenderung kann fehlen (z.B. Stumm/Laut, Empfaenger): bitte die Empfaenger pruefen. " +
		"Ein offener Befehl an die Box wurde ggf. abgebrochen."
}

// emergencyBody: der Text "Dashboard NOTBETRIEB" – an wie viele Empfänger
// ein Alarm jetzt ginge und woher (dashapi.RecipientsNow, dieselbe Rechnung
// wie beim Versand); steht in der Not-Kopie ein Demo-Empfänger, nennt er
// ihn (das Dashboard zeigt dann ebenso den Demo-Modus der Not-Kopie).
func emergencyBody(r dashapi.Recipients) string {
	var b strings.Builder
	b.WriteString("Die Empfaengerliste ist nicht lesbar - der Server laeuft im Notbetrieb und speichert keine Aenderungen. ")
	n, demoLabel := len(r.Targets), ""
	switch {
	case n == 0:
		b.WriteString("Ein Alarm vom Dashboard ginge jetzt an NIEMANDEN: keine brauchbare Not-Kopie, " +
			"und die Not-Liste der Konfiguration (bark_keys_alarm) ist leer.")
	case r.Source == dashapi.SourceRescue && r.Demo:
		demoLabel = r.Targets[0].Label
		b.WriteString("Ein Alarm vom Dashboard ginge jetzt nur an den Demo-Empfaenger '" + demoLabel +
			"' - in der Not-Kopie (recipients.rescue.json) steht der Demo-Modus.")
	case r.Source == dashapi.SourceRescue:
		b.WriteString("Ein Alarm vom Dashboard ginge jetzt an " + strconv.Itoa(n) + " Empfaenger aus der Not-Kopie (recipients.rescue.json)")
		muted := 0
		for _, t := range r.Targets {
			if t.Muted {
				muted++
			}
		}
		if muted > 0 {
			b.WriteString(", davon " + strconv.Itoa(muted) + " stumm")
		}
		b.WriteString(".")
	default:
		b.WriteString("Ein Alarm vom Dashboard ginge jetzt an " + strconv.Itoa(n) +
			" Empfaenger aus der Not-Liste der Konfiguration (bark_keys_alarm).")
	}
	if demoLabel != "" {
		b.WriteString(" Die Box behaelt ihre gespeicherte Liste: evtl. nur '" + demoLabel + "', evtl. noch alle.")
	} else {
		b.WriteString(" Die Box behaelt ihre gespeicherte Liste.")
	}
	b.WriteString(" Ausweg: Sicherung zurueckspielen (server/README.md).")
	return b.String()
}

// OnStart meldet, wie der Start verlief (info aus store.Open): Rücksprung
// und verworfene Laufzeitdaten werden vorgemerkt, der Notbetrieb gemeldet –
// alles sofort versucht. Ein Start ohne Notbetrieb beendet dessen Meldungen.
// Neben ApplyStart, vor Run aufzurufen.
func (w *Watcher) OnStart(info store.StartInfo) {
	now := w.c.Clock.Now()
	if info.Rewound {
		w.queue(idRewind, titleRewind, rewindBody(info.RewindSource), now)
	}
	if info.RuntimeDiscarded {
		w.queue(idRuntimeDiscarded, titleDiscarded, textRuntimeDiscarded, now)
	}
	if info.SessionsDiscarded {
		w.queue(idSessionsDiscarded, titleDiscarded, textSessionsDiscarded, now)
	}
	if info.Mode != store.StartEmergency {
		w.clearMarker(func(wa *model.Watch) *int64 { return &wa.EmergencyNotifiedAt })
	}
	w.kick()
}

// OnConfig: der Konfig-Prüfer meldet einen Wechsel (config.Provider.OnChange;
// beim Start einmal mit dem Stand). Fehlerhaft → die Meldung sofort (es sei
// denn, dieselbe Störung wurde vor weniger als 24 h gemeldet – etwa vor
// einem Neustart); gültig → die Störung ist vorbei. Kehrt sofort zurück
// (läuft unter der Sperre des Prüfers).
func (w *Watcher) OnConfig(ok bool) {
	if ok {
		w.clearMarker(func(wa *model.Watch) *int64 { return &wa.ConfigBrokenNotifiedAt })
		return
	}
	w.kick()
}

// Queue merkt eine einmalige Meldung vor (watch.pending) und versucht sie
// gleich. Ist dieselbe id schon vorgemerkt, bleibt es bei der einen (der
// früheren) – gemeldet wird ein Anlass einmal.
func (w *Watcher) Queue(id, title, body string) {
	w.queue(id, title, body, w.c.Clock.Now())
	w.kick()
}

// Prepare merkt eine einmalige Meldung vor wie Queue, versucht sie aber
// noch nicht: Wer erst sichern muss, was zur Meldung gehört (Store.Flush),
// ruft danach Kick – vor dem Sichern darf sie nicht hinaus.
func (w *Watcher) Prepare(id, title, body string) { w.queue(id, title, body, w.c.Clock.Now()) }

// Kick versucht die Meldungen über Störungen des Servers sofort (auf einer
// eigenen Goroutine, wie nach Queue).
func (w *Watcher) Kick() { w.kick() }

func (w *Watcher) queue(id, title, body string, now time.Time) {
	n := model.PendingNotice{ID: id, Title: title, Body: body, Since: now.Unix()}
	w.c.Store.UpdateRuntime(func(d *model.Runtime) {
		if !slices.ContainsFunc(d.Watch.Pending, func(p model.PendingNotice) bool { return p.ID == id }) {
			d.Watch.Pending = append(d.Watch.Pending, n)
		}
	})
}

// clearMarker löscht einen Merker der wiederkehrenden Meldungen (der
// Zustand ist vorbei).
func (w *Watcher) clearMarker(marker func(*model.Watch) *int64) {
	rt := w.c.Store.Runtime()
	if *marker(&rt.Watch) == 0 {
		return
	}
	w.c.Store.UpdateRuntime(func(d *model.Runtime) { *marker(&d.Watch) = 0 })
}

// kick versucht die Meldungen sofort – auf einer eigenen Goroutine, nach
// einem laufenden vollen Lauf oder Minutentakt (runMu). Nach dem Ende von
// Run nicht mehr; Run wartet beim Beenden auf einen laufenden Versuch (der
// Versand bricht dann ab und bleibt vorgemerkt).
func (w *Watcher) kick() {
	w.mu.Lock()
	if w.life.Err() != nil {
		w.mu.Unlock()
		return
	}
	w.flights.Add(1)
	w.mu.Unlock()
	go func() {
		defer w.flights.Done()
		w.guard("Meldung über eine Störung des Servers", func() {
			w.runMu.Lock()
			defer w.runMu.Unlock()
			w.ownFaults(w.life, w.c.Clock.Now())
		})
	}()
}

// ownFaults: ein Versuch für alle Meldungen über Störungen des Servers –
// Notbetrieb, fehlerhafte Konfiguration, dann die vorgemerkten. Liefert die
// Kennwörter für die Zeile und ob eine fällige Meldung abgeschaltet war.
// Der Aufrufer hält runMu.
func (w *Watcher) ownFaults(ctx context.Context, now time.Time) (tokens []string, off bool) {
	add := func(tok string, o bool) {
		if tok != "" {
			tokens = append(tokens, tok)
		}
		off = off || o
	}
	add(w.repeating(ctx, now, "EMERGENCY", w.c.Store.Emergency(),
		func(wa *model.Watch) *int64 { return &wa.EmergencyNotifiedAt },
		titleEmergency, func() string { return emergencyBody(dashapi.RecipientsNow(w.c)) }))
	add(w.repeating(ctx, now, "CONFIG_BROKEN", !w.c.CfgOK(),
		func(wa *model.Watch) *int64 { return &wa.ConfigBrokenNotifiedAt },
		titleConfigBroke, func() string { return textConfigBroken }))
	add(w.pending(ctx, now))
	return tokens, off
}

// repeating: eine wiederkehrende Meldung. active: Der Zustand dauert an.
// Fällig, wenn noch nie gemeldet oder vor mindestens 24 h; ein Merker in
// der Zukunft (die Uhr sprang zurück) zählt als jetzt und wird so gemerkt.
// Angenommen → Merker = jetzt; abgeschaltet → kein Merker (beim nächsten
// Versuch nach dem Wiedereinschalten fällig); gescheitert → der Merker
// bleibt, der nächste Versuch kommt frühestens nach der Sperrfrist.
func (w *Watcher) repeating(ctx context.Context, now time.Time, name string, active bool,
	marker func(*model.Watch) *int64, title string, body func() string) (token string, off bool) {
	if !active {
		w.clearMarker(marker)
		return "", false
	}
	rt := w.c.Store.Runtime()
	at, n := *marker(&rt.Watch), now.Unix()
	if at > n {
		w.c.Store.UpdateRuntime(func(d *model.Runtime) { *marker(&d.Watch) = n })
		at = n
	}
	if at > 0 && n-at < int64(repeatEvery/time.Second) {
		return name + " (bereits gemeldet)", false
	}
	res := w.Notify(ctx, notify.KindNasWeb, title, textde.Stamp(now, w.c.Cfg().Location())+body(), now)
	switch res {
	case notify.Sent:
		w.c.Store.UpdateRuntime(func(d *model.Runtime) { *marker(&d.Watch) = n })
		return name + "_NOTIFIED", false
	case notify.Off:
		// Abgeschaltet (oder kein Status-Key): KEIN Merker – sonst wartete
		// die Meldung nach dem Wiedereinschalten bis zu 24 h (Regel (4) der
		// Meldungen an den Admin: eine fällige, abgeschaltete Meldung wird
		// gleich danach nachgeholt). Der volle Lauf führt nas_web dafür,
		// solange der Zustand dauert, unter OHNE_PUSH.
		return "", true
	}
	return name + "_SEND_FAILED", false
}

// pending: die vorgemerkten einmaligen Meldungen, in der Reihenfolge des
// Vormerkens. Angenommen oder abgeschaltet → entfernt (genau dieser
// Eintrag); sonst bleibt sie und alle nach ihr – sie würden in der
// Sperrfrist ohnehin nicht versucht.
func (w *Watcher) pending(ctx context.Context, now time.Time) (token string, off bool) {
	list := w.c.Store.Runtime().Watch.Pending
	var sent []string
	for i, p := range list {
		if ctx.Err() != nil {
			break
		}
		stamp := textde.Stamp(time.Unix(p.Since, 0), w.c.Cfg().Location())
		res := w.Notify(ctx, notify.KindNasWeb, p.Title, stamp+p.Body, now)
		if res != notify.Sent && res != notify.Off {
			token = "PENDING_SEND_FAILED (" + strconv.Itoa(len(list)-i) + " vorgemerkt)"
			break
		}
		done := p
		w.c.Store.UpdateRuntime(func(d *model.Runtime) {
			if j := slices.Index(d.Watch.Pending, done); j >= 0 {
				d.Watch.Pending = slices.Delete(d.Watch.Pending, j, j+1)
			}
		})
		if res == notify.Off {
			off = true
		} else {
			sent = append(sent, p.ID)
		}
	}
	if len(sent) > 0 {
		token = strings.TrimSpace("PENDING_NOTIFIED (" + strings.Join(sent, ", ") + ") " + token)
	}
	return token, off
}

// ownFaultsFull: der Abschnitt des vollen Laufs (vor end, damit eine
// abgeschaltete fällige Meldung unter OHNE_PUSH steht). Ohne Status-Key
// läuft er auch – abgeschaltet gilt als erledigt –, die Zeile bleibt dann
// DISABLED.
func (k *Checks) ownFaultsFull(ctx context.Context, w *Watcher, now time.Time) string {
	p := k.cur(w)
	if ctx.Err() != nil {
		return ""
	}
	tokens, off := w.ownFaults(ctx, now)
	if p.disabled {
		return ""
	}
	if off && !slices.Contains(p.suppressed, notify.KindNasWeb) {
		p.suppressed = append(p.suppressed, notify.KindNasWeb)
	}
	return strings.Join(tokens, " | ")
}

// ownFaultsMinute: derselbe Versuch im Minutentakt (ohne Zeile).
func ownFaultsMinute(ctx context.Context, w *Watcher, now time.Time) string {
	w.ownFaults(ctx, now)
	return ""
}
