package watch

import (
	"strings"
	"testing"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/textde"
)

// Texte wie PHP: testdata/offline-*.txt aus box_offline_notice_text,
// testdata/weekly-*.txt aus weekly_report_text – gewonnen mit PHP 8.3 auf
// der Kommandozeile (lib/common.php eingebunden, die Funktionen mit genau
// diesen Eingaben bzw. einem Datenordner mit genau diesen Einträgen
// aufgerufen). Seit die PHP-Fassung fort ist (Aufgabe 37), sind sie die
// Vorgabe; neu schreiben aus Go mit FW_WRITE_GOLDEN=1 (goldenOf).
func TestNoticeTexts(t *testing.T) {
	offline := []struct {
		golden   string
		minutes  int
		bridge   bool
		silent   int64
		watching bool
	}{
		{"offline-direct.txt", 12, false, 0, false},
		{"offline-direct-watcher-silent.txt", 12, false, 600, false}, // nicht über die Brücke: PHP übergibt null
		{"offline-bridge-neutral.txt", 12, true, 0, false},
		{"offline-bridge-box.txt", 12, true, 300, true},
		{"offline-bridge-waited.txt", 13, true, 450, true},
		{"offline-bridge-nas.txt", 12, true, 600, true},
		{"offline-bridge-nas-hours.txt", 185, true, 7290, true},
	}
	for _, tc := range offline {
		got := boxOfflineText(durationOf(tc.minutes), tc.bridge, tc.silent, tc.watching)
		if want := goldenOf(t, tc.golden, got); got != want {
			t.Errorf("%s\n got %q\nwant %q", tc.golden, got, want)
		}
	}

	now := t0
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	day := 24 * time.Hour
	// Neueste zuerst, wie Store.History.
	entries := []model.Entry{
		model.NewEntry(model.EvKeyAdded, ago(time.Hour), nil),
		model.NewEntry(model.EvBoxOffline, ago(day), map[string]any{"minutes": 30}),
		model.NewEntry(model.EvBoxOffline, ago(2*day), map[string]any{"minutes": 12}),
		model.NewEntry(model.EvFalseAlarm, ago(3*day), map[string]any{"demo": false, "resend": 1}),
		model.NewEntry(model.EvFalseAlarm, ago(3*day), map[string]any{"demo": false}),
		model.NewEntry(model.EvNasAlarm, ago(3*day), map[string]any{"message": "REAL ALARM an 3"}),
		model.NewEntry(model.EvNasAlarm, ago(4*day), map[string]any{"message": "DEMO-MODUS: an Test"}),
		model.NewEntry(model.EvNasAlarm, ago(4*day), map[string]any{"demo": false, "resend": 2}),
		model.NewEntry(model.EvNasAlarm, ago(4*day), map[string]any{"demo": true}),
		model.NewEntry(model.EvNasAlarm, ago(4*day), map[string]any{"demo": false}),
		model.NewEntry(model.EvRelayAlarm, ago(5*day), map[string]any{"source": "remote"}),
		model.NewEntry(model.EvRelayAlarm, ago(5*day), nil),
		model.NewEntry(model.EvRelayAlarm, ago(6*day), map[string]any{"source": "relay"}),
		model.NewEntry(model.EvRelayAlarm, ago(8*day), map[string]any{"source": "relay"}),
	}
	weekly := []struct {
		golden       string
		history      []model.Entry
		online       bool
		total, muted int
		demo         bool
	}{
		{"weekly-counts.txt", entries, true, 3, 2, false},
		{"weekly-demo-offline.txt", nil, false, 1, 0, true},
		{"weekly-empty.txt", nil, true, 0, 0, false},
	}
	for _, tc := range weekly {
		got := weeklyReportText(now, tc.history, tc.online, tc.total, tc.muted, tc.demo)
		if want := goldenOf(t, tc.golden, got); got != want {
			t.Errorf("%s\n got %q\nwant %q", tc.golden, got, want)
		}
	}
}

// durationOf: wie die Abschnitte die Dauer schreiben.
func durationOf(minutes int) string { return textde.OutageDuration(minutes) }

// Der Wochenbericht im vollen Lauf: zählt aus dem Verlauf – Demo-Sendungen,
// Nachsendungen und Demo-Alarme über die Box (relay_alarm mit source
// remote) nicht –, am gewählten Wochentag ab der gewählten Stunde,
// höchstens einmal in 6 Tagen.
func TestWeeklyReportCounts(t *testing.T) {
	b, w, _ := newChecked(t)
	now := b.clk.Now()
	for _, e := range []model.Entry{
		model.NewEntry(model.EvRelayAlarm, now.Add(-time.Hour), map[string]any{"source": "relay"}),
		model.NewEntry(model.EvRelayAlarm, now.Add(-time.Hour), map[string]any{"source": "remote"}),
		model.NewEntry(model.EvNasAlarm, now.Add(-time.Hour), map[string]any{"demo": false}),
		model.NewEntry(model.EvNasAlarm, now.Add(-time.Hour), map[string]any{"demo": true}),
		model.NewEntry(model.EvNasAlarm, now.Add(-time.Hour), map[string]any{"demo": false, "resend": 1}),
		model.NewEntry(model.EvFalseAlarm, now.Add(-time.Hour), map[string]any{"demo": true}),
		model.NewEntry(model.EvBoxOffline, now.Add(-time.Hour), map[string]any{"minutes": 12}),
	} {
		b.c.Store.Log(e)
	}
	b.addRecipient("Anna", "annakey00001", mutedAgo(now, time.Minute, false))
	b.addRecipient("Berta", "bertakey0001", mutedAgo(now, 13*time.Hour, false)) // überfällig = laut
	b.boxSeen(0, false)
	b.setNotify("weekly_report", "enabled", "1")
	b.setNotify("weekly_report", "weekday", "3") // morgen (t0 ist Dienstag)
	b.setNotify("weekly_report", "hour", "0")
	if got := b.full(w); strings.Contains(got, "WEEKLY_REPORT") {
		t.Fatalf("falscher Wochentag: %q", got)
	}
	b.setNotify("weekly_report", "weekday", "2")
	b.setNotify("weekly_report", "hour", "12") // t0 = 11:00 in Berlin
	if got := b.full(w); strings.Contains(got, "WEEKLY_REPORT") {
		t.Fatalf("vor der Stunde: %q", got)
	}
	b.setNotify("weekly_report", "hour", "11")
	mark := b.mark()
	if got := b.full(w); !strings.Contains(got, "| WEEKLY_REPORT") {
		t.Fatalf("Zeile %q", got)
	}
	var report []barkMsg
	for _, m := range b.msgsSince(mark) {
		if m.Fields["title"] == "Alarm-Waechter: Wochenbericht" {
			report = append(report, m)
		}
	}
	if len(report) != 1 {
		t.Fatalf("%d Wochenberichte", len(report))
	}
	want := "Letzte 7 Tage - Relaisalarme: 1, manuelle Alarme: 1, Entwarnungen: 0, Ausfaelle der Box: 1. " +
		"Jetzt: Box online, 2 Empfaenger (davon 1 stumm)."
	if got := text(t, report[0]); got != want {
		t.Errorf("Text\n got %q\nwant %q", got, want)
	}
	// Montag darauf, 6 Tage weniger 1 min später: noch nicht; 2 min danach schon.
	b.setNotify("weekly_report", "weekday", "1")
	b.setNotify("weekly_report", "hour", "0")
	b.clk.Advance(6*24*time.Hour - time.Minute)
	b.boxSeen(0, false)
	if got := b.full(w); strings.Contains(got, "WEEKLY_REPORT") {
		t.Fatalf("nach weniger als 6 Tagen erneut: %q", got)
	}
	b.clk.Advance(2 * time.Minute)
	if got := b.full(w); !strings.Contains(got, "| WEEKLY_REPORT") {
		t.Fatalf("nach 6 Tagen: %q", got)
	}
}
