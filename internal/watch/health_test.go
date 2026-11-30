package watch

import (
	"context"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/model"
)

// Schwellen wie cron/check_offline.php (und assets/app/logic.js):
// rssi ≤ −80, free_heap unter 50 000, max_alloc_heap unter 30 000 (0 und
// fehlend = unbekannt), heartbeat_ok=0 nur, wenn last_heartbeat nicht leer
// und nicht "nie" ist.
func TestBoxHealthThresholds(t *testing.T) {
	f := func(pairs ...string) model.Fields {
		var out model.Fields
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, model.Field{Name: pairs[i], Value: pairs[i+1]})
		}
		return out
	}
	cases := []struct {
		name   string
		fields model.Fields
		want   string
	}{
		{"unauffällig", f("rssi", "-61", "free_heap", "120000", "max_alloc_heap", "60000", "heartbeat_ok", "1", "last_heartbeat", "16.11.2026 08:00:00"), ""},
		{"rssi -79", f("rssi", "-79"), ""},
		{"rssi -80", f("rssi", "-80"), "WLAN schwach (-80 dBm)"},
		{"rssi 0 = unbekannt", f("rssi", "0"), ""},
		{"free_heap 49999", f("free_heap", "49999"), "wenig freier Speicher (49 kB)"},
		{"free_heap 50000", f("free_heap", "50000"), ""},
		{"free_heap 0 = unbekannt", f("free_heap", "0"), ""},
		{"max_alloc_heap 29999", f("max_alloc_heap", "29999"), "Speicher zerstueckelt (groesster Block 29 kB)"},
		{"max_alloc_heap 30000", f("max_alloc_heap", "30000"), ""},
		{"heartbeat_ok=0, nie", f("heartbeat_ok", "0", "last_heartbeat", "nie"), ""},
		{"heartbeat_ok=0, leer", f("heartbeat_ok", "0", "last_heartbeat", " "), ""},
		{"heartbeat_ok=0, ohne last_heartbeat", f("heartbeat_ok", "0"), ""},
		{"heartbeat_ok=0, nie mit Leerraum", f("heartbeat_ok", "0", "last_heartbeat", " nie\n"), ""},
		{"heartbeat_ok=0 nach einem Versuch", f("heartbeat_ok", "0", "last_heartbeat", "16.11.2026 08:00:00"),
			"der taegliche Heartbeat der Box konnte nicht gesendet werden"},
		{"heartbeat_ok fehlt", f("last_heartbeat", "16.11.2026 08:00:00"), ""},
		{"alles auf einmal", f("rssi", "-85", "free_heap", "40000", "max_alloc_heap", "20000", "heartbeat_ok", "0", "last_heartbeat", "x"),
			"WLAN schwach (-85 dBm); wenig freier Speicher (39 kB); Speicher zerstueckelt (groesster Block 20 kB); " +
				"der taegliche Heartbeat der Box konnte nicht gesendet werden"},
	}
	for _, tc := range cases {
		if got := strings.Join(boxIssues(tc.fields), "; "); got != tc.want {
			t.Errorf("%s: %q, erwartet %q", tc.name, got, tc.want)
		}
	}

	// Im Lauf: erst im zweiten VOLLEN Lauf in Folge (Minutentakte zählen
	// nicht), Text mit großem Anfang; eine offline Box setzt die Zählung zurück.
	b, w, _ := newChecked(t)
	b.setNotify("box_health", "enabled", "1")
	b.boxSeen(0, false, model.Field{Name: "free_heap", Value: "40000"}, model.Field{Name: "rssi", Value: "-85"})
	if got := b.full(w); !strings.Contains(got, "| HEALTH_ISSUES (2)") {
		t.Fatalf("Zeile %q", got)
	}
	w.RunMinute(context.Background())
	b.boxSeen(11*time.Minute, false, model.Field{Name: "free_heap", Value: "40000"})
	b.full(w) // offline: zählt nicht und setzt zurück
	if got := b.c.Store.Runtime().Watch.HealthBadRuns; got != 0 {
		t.Fatalf("health_bad_runs %d", got)
	}
	b.boxSeen(0, false, model.Field{Name: "rssi", Value: "-85"}, model.Field{Name: "free_heap", Value: "40000"})
	b.full(w)
	mark := b.mark()
	if got := b.full(w); !strings.Contains(got, "| HEALTH_NOTIFIED") {
		t.Fatalf("Zeile %q", got)
	}
	var health []barkMsg
	for _, m := range b.msgsSince(mark) {
		if m.Fields["title"] == "Alarm-Box: Auffaelligkeit" {
			health = append(health, m)
		}
	}
	if len(health) != 1 || text(t, health[0]) != "WLAN schwach (-85 dBm); wenig freier Speicher (39 kB). Details im Dashboard unter \"Status der Box\"." {
		t.Fatalf("Meldungen %v", health)
	}
	if got := b.full(w); !strings.Contains(got, "| HEALTH_ISSUES (2)") {
		t.Fatalf("im Abstand erneut: %q", got)
	}
}
