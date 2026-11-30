package watch

import (
	"strings"
	"testing"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
)

// Erinnerungen: Demo-Modus (nach 4 Std, dann täglich, eine neue Sitzung von
// vorn), Stumme täglich (überfällige zählen als laut), dauerhaft Stumme
// wöchentlich – mit den Texten von PHP.
func TestReminders(t *testing.T) {
	t.Run("Demo-Modus", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.configure(func(c *config.Config) { c.DemoReminderAfterSeconds = 14400 }) // Standard der Konfiguration
		phone := b.addRecipient("Test-Händi", "demokey00001", nil)
		b.demoOn(phone, time.Hour)
		if got := b.full(w); !strings.HasSuffix(got, "| DEMO_ACTIVE") {
			t.Fatalf("Zeile %q", got)
		}
		b.demoOn(phone, 14500*time.Second)
		if got := b.full(w); !strings.HasSuffix(got, "| DEMO_REMINDED") {
			t.Fatalf("Zeile %q", got)
		}
		msgs := b.msgsSince(0)
		if len(msgs) != 1 || msgs[0].Fields["title"] != "Demo-Modus noch aktiv!" ||
			text(t, msgs[0]) != "Der Demo-Modus laeuft seit ca. 4 Std - ALLE Alarme gehen nur an 'Test-Haendi'. Im Dashboard zurueck auf LIVE schalten!" {
			t.Fatalf("Meldungen %v", msgs)
		}
		if got := b.full(w); !strings.HasSuffix(got, "| DEMO_ACTIVE") {
			t.Fatalf("Zeile %q", got)
		}
		b.update(func(d *model.State) { d.Demo.Enabled = false })
		if got := b.full(w); strings.Contains(got, "DEMO_") || b.c.Store.Runtime().Watch.DemoRemindedAt != 0 {
			t.Fatalf("LIVE: %q", got)
		}
	})
	t.Run("Stumme", func(t *testing.T) {
		b, w, _ := newChecked(t)
		now := b.clk.Now()
		b.addRecipient("Jörg", "joergkey0001", mutedAgo(now, time.Minute, false))
		b.addRecipient("Otto", "ottokey00001", mutedAgo(now, 13*time.Hour, false)) // überfällig
		b.addRecipient("Paula", "paulakey0001", mutedAgo(now, 30*24*time.Hour, true))
		if got := b.full(w); !strings.HasSuffix(got, "| MUTE_REMINDED | PERMANENT_MUTE_REMINDED") {
			t.Fatalf("Zeile %q", got)
		}
		msgs := b.msgsSince(0)
		var texts []string
		for _, m := range msgs {
			if strings.Contains(m.Fields["title"], "stummgeschaltet") {
				texts = append(texts, text(t, m))
			}
		}
		want := []string{
			"1 Empfaenger im Arbeitsmodus (Alarme ohne Ton): Joerg.",
			"1 Empfaenger sind DAUERHAFT stumm (Alarme kommen dort ohne Ton an, die automatische Rueckschaltung ist fuer sie abgeschaltet): Paula. Noch aktuell? Sonst im Dashboard beenden.",
		}
		if strings.Join(texts, "\n") != strings.Join(want, "\n") {
			t.Fatalf("Texte %q", texts)
		}
		b.clk.Advance(6 * 24 * time.Hour) // Jörg ist dann überfällig – alle laut
		if got := b.full(w); !strings.HasSuffix(got, "| PERMANENT_MUTED (1)") {
			t.Fatalf("Zeile %q", got)
		}
		b.clk.Advance(24*time.Hour + time.Minute)
		if got := b.full(w); !strings.HasSuffix(got, "| PERMANENT_MUTE_REMINDED") {
			t.Fatalf("nach einer Woche: %q", got)
		}
	})
}
