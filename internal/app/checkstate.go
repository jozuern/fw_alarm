package app

import (
	"fmt"
	"io"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/textde"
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
// Key oder Token –, dann je Passkey eine Zeile (passkeyLines). Sonst
// "Fehler: …" auf stderr und 1.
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
		fmt.Fprintf(stdout, "%d\t%s\t%s\t%s\n", r.ID, textde.OneLine(r.Label), model.MaskKey(r.Key), muteWord(r))
	}
	passkeyLines(cfg, stdout)
	return 0
}

// passkeyLines schreibt für check-state --list je Passkey aus passkeys.json
// eine Zeile "passkey konto=<admin|readonly> name=<Name> angelegt=<Zeit>
// zuletzt=<Zeit|nie> gueltig=<ja|nein>" (Passkey-Spec §8.4: nach dem
// Zurückspielen einer Sicherung prüfen, welche Passkeys wieder da sind).
// Gültig heißt: Der Stempel des Passkeys passt zu den Zugangsdaten der
// Konfiguration (ein anderes Passwort entwertet ihn). Nie IDs,
// Credentials, Schlüssel oder Handles; Namen einzeilig. Ist die Datei nicht
// lesbar, eine Zeile dazu – die Rückgabe bleibt (es zählt state.json).
func passkeyLines(cfg *config.Config, stdout io.Writer) {
	p, err := store.CheckPasskeys(cfg.StateDir, store.OSFS())
	if err != nil {
		fmt.Fprintln(stdout, textde.OneLine(err.Error())+" – Anmelden mit Passkey ist aus (Passwort geht).")
		return
	}
	at := func(unix int64) string {
		if unix <= 0 {
			return "nie"
		}
		return time.Unix(unix, 0).In(cfg.Location()).Format("02.01.2006 15:04")
	}
	for _, e := range p.Entries {
		valid := "nein"
		if stamp := cfg.AuthStamp(e.Role); stamp != "" && e.AuthStamp == stamp {
			valid = "ja"
		}
		fmt.Fprintf(stdout, "passkey konto=%s name=%s angelegt=%s zuletzt=%s gueltig=%s\n",
			e.Role, textde.OneLine(e.Label), at(e.CreatedAt), at(e.LastUsedAt), valid)
	}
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
