package watch

import (
	"context"
	"strconv"
	"strings"
	"time"

	"fwalarm/internal/model"
)

// ==== 2) Demo-Modus vergessen? ===============================================
// Im Demo-Modus erreichen ECHTE Alarme nur den Test-Empfänger. Das Band sieht
// nur, wer das Dashboard offen hat – deshalb nach einer Weile erinnern,
// danach höchstens im eingestellten Abstand, bis wieder LIVE geschaltet ist.
// DemoEnabled statt nur des Schalters: Bei unplausiblem Demo-Key alarmiert
// der Server die volle Liste – dann wäre "ALLE Alarme gehen nur an X" falsch.
func (k *Checks) demo(ctx context.Context, w *Watcher, now time.Time) string {
	return k.listSection(ctx, w, func(p *pass) string {
		c := w.c
		st := c.Store.State()
		wa := c.Store.Runtime().Watch
		if !st.DemoEnabled() {
			if wa.DemoRemindedAt != 0 { // wieder LIVE: Erinnerung zurücksetzen
				c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.DemoRemindedAt = 0 })
			}
			return ""
		}
		at := now.Unix()
		since := st.Demo.ChangedAt
		kind := p.kind("demo_reminder")
		remindAfter := int64(kind.Int("after_s"))
		repeat := int64(kind.Int("repeat_hours")) * 3600
		// Die Erinnerung gehört zur jeweiligen Demo-Sitzung: Wurde der Modus
		// seit der letzten Erinnerung neu eingeschaltet, zählt die neue von vorn.
		last := wa.DemoRemindedAt
		if wa.DemoRemindedFor != since {
			last = 0
			c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.DemoRemindedAt, d.Watch.DemoRemindedFor = 0, since })
		}
		if since <= 0 || at-since <= remindAfter || at-last <= repeat {
			return "DEMO_ACTIVE"
		}
		hours := roundHours(at - since)
		ok, _ := p.notify(ctx, w, "demo_reminder", "Demo-Modus noch aktiv!",
			"Der Demo-Modus laeuft seit ca. "+strconv.Itoa(hours)+" Std - "+
				"ALLE Alarme gehen nur an '"+st.Demo.Label+"'. Im Dashboard zurueck auf LIVE schalten!", now)
		if !ok {
			return "DEMO_REMIND_FAILED"
		}
		c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.DemoRemindedAt = at })
		return "DEMO_REMINDED"
	})
}

// mutedLabels: die Namen der (wirksam) Stummen, getrennt nach zeitlich
// begrenzt und dauerhaft. Überfällige zählen als laut – die Aufräumarbeiten
// am Ende des Laufs schalten sie zurück (PHP tat das vor den Abschnitten).
func mutedLabels(w *Watcher, now time.Time, p *pass) (timed, permanent []string) {
	st := w.c.Store.State()
	muteMax := st.MuteMax(p.cfg.MuteMaxSeconds)
	for _, r := range st.Recipients {
		if !r.Muted || model.MuteIsStale(r, now, muteMax) {
			continue
		}
		// Dauerhaft Stumme getrennt: eine bewusste Entscheidung, die nie von
		// selbst ausläuft – täglich daran zu erinnern wäre nur Lärm.
		if r.MutePermanent {
			permanent = append(permanent, r.Label)
		} else {
			timed = append(timed, r.Label)
		}
	}
	return timed, permanent
}

// ==== 3) Arbeitsmodus: Erinnerung an Stummschaltungen ========================
// Solange jemand stumm ist, im eingestellten Abstand (Standard täglich)
// erinnern – stumme Empfänger bekommen echte Alarme nur OHNE Ton. Namen
// setzt notify.Send auf ASCII um.
func (k *Checks) mutes(ctx context.Context, w *Watcher, now time.Time) string {
	return k.listSection(ctx, w, func(p *pass) string {
		c := w.c
		labels, _ := mutedLabels(w, now, p)
		wa := c.Store.Runtime().Watch
		if len(labels) == 0 {
			if wa.MuteRemindedAt != 0 { // alle wieder laut: von vorn
				c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.MuteRemindedAt = 0 })
			}
			return ""
		}
		at := now.Unix()
		if at-wa.MuteRemindedAt <= int64(p.kind("mute_reminder").Int("repeat_hours"))*3600 {
			return "MUTED_ACTIVE (" + strconv.Itoa(len(labels)) + ")"
		}
		ok, _ := p.notify(ctx, w, "mute_reminder", "Empfaenger stummgeschaltet",
			strconv.Itoa(len(labels))+" Empfaenger im Arbeitsmodus (Alarme ohne Ton): "+strings.Join(labels, ", ")+".", now)
		if !ok {
			return "MUTE_REMIND_FAILED"
		}
		c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.MuteRemindedAt = at })
		return "MUTE_REMINDED"
	})
}

// ==== 4) Dauerhaft Stumme: seltene Erinnerung (Standard 1x pro Woche) ========
// Ganz verschweigen wäre falsch – wer seit Monaten lautlos ist, wurde
// vielleicht schlicht vergessen.
func (k *Checks) permanentMutes(ctx context.Context, w *Watcher, now time.Time) string {
	return k.listSection(ctx, w, func(p *pass) string {
		c := w.c
		_, labels := mutedLabels(w, now, p)
		wa := c.Store.Runtime().Watch
		if len(labels) == 0 {
			if wa.PermanentMuteRemindedAt != 0 { // keiner mehr dauerhaft stumm
				c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.PermanentMuteRemindedAt = 0 })
			}
			return ""
		}
		at := now.Unix()
		if at-wa.PermanentMuteRemindedAt <= int64(p.kind("permanent_mute_reminder").Int("repeat_days"))*86400 {
			return "PERMANENT_MUTED (" + strconv.Itoa(len(labels)) + ")"
		}
		ok, _ := p.notify(ctx, w, "permanent_mute_reminder", "Dauerhaft stummgeschaltet",
			strconv.Itoa(len(labels))+" Empfaenger sind DAUERHAFT stumm (Alarme kommen dort ohne Ton an, "+
				"die automatische Rueckschaltung ist fuer sie abgeschaltet): "+
				strings.Join(labels, ", ")+". Noch aktuell? Sonst im Dashboard beenden.", now)
		if !ok {
			return "PERMANENT_MUTE_REMIND_FAILED"
		}
		c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.PermanentMuteRemindedAt = at })
		return "PERMANENT_MUTE_REMINDED"
	})
}
