// Package textde formt Zeiten und Dauern für deutsche Texte – genau wie die
// gleichnamigen Stellen der PHP-Fassung, damit Meldungen zeichengleich
// bleiben.
package textde

import (
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Stamp liefert den Zeitstempel vor den Meldungen des Wächters,
// z.B. "[16.11.2026 10:05] " (PHP: date('[d.m.Y H:i] ')). loc nil = UTC.
func Stamp(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format("[02.01.2006 15:04] ")
}

// DurationLabel beschreibt eine Dauer in Sekunden: volle Stunden als
// "N Std", volle Minuten als "N Min", sonst "N s"
// (PHP: notify_duration_label).
func DurationLabel(seconds int) string {
	switch {
	case seconds > 0 && seconds%3600 == 0:
		return strconv.Itoa(seconds/3600) + " Std"
	case seconds > 0 && seconds%60 == 0:
		return strconv.Itoa(seconds/60) + " Min"
	default:
		return strconv.Itoa(seconds) + " s"
	}
}

// OutageDuration beschreibt die Dauer eines Ausfalls für Bark-Texte (ASCII):
// bis 119 Minuten "N min", ab 120 in Stunden, kaufmännisch gerundet
// (PHP: outage_duration_text).
func OutageDuration(minutes int) string {
	if minutes >= 120 {
		return strconv.Itoa((minutes+30)/60) + " Std"
	}
	return strconv.Itoa(minutes) + " min"
}

// OneLine macht s zu einer harmlosen Zeile für ein Terminal: Steuerzeichen
// (C0, DEL und C1 U+0080–U+009F), alle Zeichen, die die Schreibrichtung
// steuern (unicode.Bidi_Control: Einbettungen, Überschreibungen,
// Isolierungen, Richtungsmarken U+200E/U+200F/U+061C), und die Zeilen- und
// Absatztrenner U+2028/U+2029 werden Leerzeichen. Ein Name aus der
// Empfängerliste oder ein Feld der Box kann so weder Zeilen einschieben
// noch eine Steuerfolge des Terminals auslösen noch Text verdreht anzeigen
// (Prüfung B-12, Nachprüfung RR-4) – wichtig, wo root die Ausgabe liest
// (check-state --list, health, import-php).
func OneLine(s string) string { return strings.Map(terminalSafe, s) }

// Lines ist OneLine für mehrzeilige Ausgaben: Zeilenumbrüche (\n) bleiben,
// alles andere wie bei OneLine.
func Lines(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		return terminalSafe(r)
	}, s)
}

func terminalSafe(r rune) rune {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f, r == 0x2028, r == 0x2029, unicode.Is(unicode.Bidi_Control, r):
		return ' '
	}
	return r
}

// LineWriter schreibt alles, was durch ihn geht, nach Lines gefiltert in w
// – für Ausgaben, in denen Texte aus Dateien stehen. Jeder Write muss ganze
// Zeichen enthalten (fmt.Fprintf und slog schreiben je Aufruf einmal).
func LineWriter(w io.Writer) io.Writer { return lineWriter{w} }

type lineWriter struct{ w io.Writer }

func (l lineWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(l.w, Lines(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}
