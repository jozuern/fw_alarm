package app

import (
	"fmt"
	"io"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

// RunCheckState ist fw-alarm check-state (Spec §6.1, §13): Kann DIESES
// Programm den Zustand im Datenordner (state_dir aus der Konfiguration)
// lesen? Lesbar heißt eine lesbare state.json – ein Rückfall auf die
// Vorfassung zählt nicht (vor jedem Einspielen, nach dem Zurückspielen
// einer Sicherung). Schreibt nichts und nimmt keine Sperre (läuft auch
// neben dem Server).
//
// Lesbar: "Zustand lesbar: <n> Empfänger, Listen-Version <v>." und 0; mit
// list danach je Empfänger eine Zeile "<id>\t<Name>\t<Key maskiert>\t<laut|
// stumm|dauerhaft>" – zum Vergleichen vor und nach einem Einspielen, nie ein
// Key oder Token. Sonst "Fehler: …" auf stderr und 1.
func RunCheckState(configPath string, list bool, stdout, stderr io.Writer) int {
	cfg, err := config.LoadAt(configPath, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "Fehler: Konfiguration nicht ladbar (%v) – der Datenordner ist unbekannt\n", err)
		return 1
	}
	st, err := store.CheckState(cfg.StateDir, store.OSFS())
	if err != nil {
		fmt.Fprintf(stderr, "Fehler: %v (in %s; die Vorfassung state.prev.json zählt hier nicht)\n", err, cfg.StateDir)
		return 1
	}
	fmt.Fprintf(stdout, "Zustand lesbar: %d Empfänger, Listen-Version %d.\n", len(st.Recipients), st.KeysVersion)
	if !list {
		return 0
	}
	for _, r := range st.Recipients {
		fmt.Fprintf(stdout, "%d\t%s\t%s\t%s\n", r.ID, oneLine(r.Label), model.MaskKey(r.Key), muteWord(r))
	}
	return 0
}

// muteWord: laut, stumm oder dauerhaft (stumm ohne automatisches Ende).
func muteWord(r model.Recipient) string {
	switch {
	case r.Muted && r.MutePermanent:
		return "dauerhaft"
	case r.Muted:
		return "stumm"
	}
	return "laut"
}

// oneLine ersetzt Steuerzeichen (Zeilenumbruch, Tabulator …) durch
// Leerzeichen – jede Angabe bleibt in ihrer Spalte und Zeile.
func oneLine(s string) string {
	out := []rune(s)
	for i, r := range out {
		if r < 0x20 || r == 0x7f {
			out[i] = ' '
		}
	}
	return string(out)
}
