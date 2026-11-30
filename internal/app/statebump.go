package app

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/store"
)

// RunStateBump ist fw-alarm state-bump (Spec §6.1, §6.3): nach dem
// Zurückspielen einer Sicherung, bei gestopptem Server. Unter server.lock
// springen Listen-Version, id-Zähler und Befehlsnummer um 1000, ein offener
// Befehl an die Box wird abgebrochen – sonst kennte die Box Nummern, die der
// Server mit anderem Inhalt noch einmal vergäbe. Der nächste Start meldet den
// Rücksprung (Verlauf state_rewound, Meldung an den Admin, Hinweis in
// health).
//
// Nur als Besitzer des Datenordners (sudo -u fwalarm …): Als root gehörten
// die neuen Dateien root, und der Dienst hielte state.json für kaputt.
//
// Ausgabe: die alten und neuen Nummern und 0. Läuft ein Server auf dem
// Datenordner oder lässt sich die Sperre nicht anlegen, ist state.json
// nicht lesbar (die Vorfassung zählt nicht) oder scheitert das Sichern:
// "Fehler: …" auf stderr und 1 – ohne Sperre und mit unlesbarer state.json
// ist nichts geändert; ein gescheitertes Sichern lässt state.json als
// Ganzes stehen (Temp-Datei, dann Umbenennen).
func RunStateBump(configPath string, stdout, stderr io.Writer) int {
	cfg, err := config.LoadAt(configPath, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "Fehler: Konfiguration nicht ladbar (%v) – der Datenordner ist unbekannt\n", err)
		return 1
	}
	dir := cfg.StateDir
	if err := checkOwner(dir, os.Geteuid(), "state-bump"); err != nil {
		fmt.Fprintf(stderr, "Fehler: %v – nichts geändert.\n", err)
		return 1
	}
	res, err := store.Bump(dir, store.OSFS(), clock.Real(), slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	switch {
	case errors.Is(err, store.ErrLocked):
		fmt.Fprintf(stderr, "Fehler: Abgebrochen – %v (%s). Erst den Server beenden: systemctl stop fw-alarm\n", err, dir)
		return 1
	case errors.Is(err, store.ErrNoLock):
		fmt.Fprintf(stderr, "Fehler: %v (%s) – ohne Sperre könnte ein Server daneben laufen, nichts geändert. Rechte des Datenordners prüfen.\n", err, dir)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "Fehler: %v (%s)\n", err, dir)
		return 1
	}
	fmt.Fprintf(stdout, "Rücksprung angewandt (zurückgespielte Sicherung, %s):\n", dir)
	fmt.Fprintf(stdout, "  Listen-Version %d → %d\n", res.Before.KeysVersion, res.After.KeysVersion)
	fmt.Fprintf(stdout, "  nächste Empfänger-id %d → %d\n", res.Before.NextID, res.After.NextID)
	fmt.Fprintf(stdout, "  nächste Befehlsnummer %d → %d\n", res.Before.CommandID, res.After.CommandID)
	if c := res.Cancelled; c != nil {
		fmt.Fprintf(stdout, "  offener Befehl %d (%s) abgebrochen\n", c.ID, c.Type)
	}
	fmt.Fprintln(stdout, "Der nächste Start schreibt den Rücksprung in den Verlauf und meldet ihn dem Admin.")
	return 0
}
