package textde

import (
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // Zeitzonen unabhängig vom Rechner, auf dem der Test läuft
)

func berlin(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestStamp(t *testing.T) {
	loc := berlin(t)
	for _, tc := range []struct{ in, want string }{
		{"2026-07-01T10:00:00Z", "[01.07.2026 12:00] "}, // Sommerzeit
		{"2026-12-01T10:00:00Z", "[01.12.2026 11:00] "}, // Winterzeit
		{"2026-11-16T09:05:59Z", "[16.11.2026 10:05] "}, // Sekunden fallen weg
	} {
		in, err := time.Parse(time.RFC3339, tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := Stamp(in, loc); got != tc.want {
			t.Errorf("Stamp(%s) = %q, erwartet %q", tc.in, got, tc.want)
		}
	}
	// Ohne Zeitzone: UTC statt Absturz.
	in := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	if got := Stamp(in, nil); got != "[01.07.2026 10:00] " {
		t.Errorf("Stamp ohne Zeitzone = %q", got)
	}
}

func TestOutageDuration(t *testing.T) {
	// PHP: outage_duration_text() – ab 120 min in Stunden, kaufmännisch gerundet.
	for _, tc := range []struct {
		in   int
		want string
	}{
		{0, "0 min"},
		{1, "1 min"},
		{119, "119 min"},
		{120, "2 Std"},
		{149, "2 Std"},
		{150, "3 Std"},
		{1439, "24 Std"},
	} {
		if got := OutageDuration(tc.in); got != tc.want {
			t.Errorf("OutageDuration(%d) = %q, erwartet %q", tc.in, got, tc.want)
		}
	}
}

func TestDurationLabel(t *testing.T) {
	// PHP: notify_duration_label() – volle Stunden, sonst volle Minuten, sonst Sekunden.
	for _, tc := range []struct {
		in   int
		want string
	}{
		{3600, "1 Std"},
		{43200, "12 Std"},
		{600, "10 Min"},
		{5400, "90 Min"},
		{90, "90 s"},
		{1, "1 s"},
		{0, "0 s"},
		{-60, "-60 s"},
	} {
		if got := DurationLabel(tc.in); got != tc.want {
			t.Errorf("DurationLabel(%d) = %q, erwartet %q", tc.in, got, tc.want)
		}
	}
}

// OneLine (Prüfung B-12): Steuerzeichen C0, DEL und C1 sowie Zeichen, die
// die Schreibrichtung umstellen, werden Leerzeichen; alles andere bleibt.
func TestOneLine(t *testing.T) {
	for in, want := range map[string]string{
		"Anna Probe":                                 "Anna Probe",
		"Jörg Müller – Wache 2":                      "Jörg Müller – Wache 2",
		"a\nb\tc\rd\x00e\x7f":                        "a b c d e ",
		"x\u0085y\u009bz\u0080":                      "x y z ",
		"\u202eetsiL\u202c":                          " etsiL ",
		"\u202a\u202b\u202d\u2066\u2067\u2068\u2069": "       ",
		// alle Bidi_Control-Zeichen, auch die Richtungsmarken
		"a\u200eb\u200fc\u061cd": "a b c d",
		// Zeilen- und Absatztrenner
		"a\u2028b\u2029c": "a b c",
		// kein Steuerzeichen: geschütztes Leerzeichen, Bindestrich, Umlaute
		"\u00a0ok\u2011\u00e4": "\u00a0ok\u2011\u00e4",
	} {
		if got := OneLine(in); got != want {
			t.Errorf("OneLine(%q) = %q, erwartet %q", in, got, want)
		}
	}
}

// Lines und LineWriter: wie OneLine, aber Zeilenumbrüche (\n) bleiben – für
// mehrzeilige Ausgaben, deren Zeilen das Programm selbst setzt.
func TestLines(t *testing.T) {
	for in, want := range map[string]string{
		"":                                "",
		"eins\nzwei\n":                    "eins\nzwei\n",
		"a\rb\x1b[31mc\n\u202ed\u2028e\n": "a b [31mc\n d e\n",
		"x\u0085y\n\n":                    "x y\n\n",
	} {
		if got := Lines(in); got != want {
			t.Errorf("Lines(%q) = %q, erwartet %q", in, got, want)
		}
		var b strings.Builder
		n, err := LineWriter(&b).Write([]byte(in))
		if err != nil || n != len(in) || b.String() != want {
			t.Errorf("LineWriter(%q): %q, %d, %v", in, b.String(), n, err)
		}
	}
}
