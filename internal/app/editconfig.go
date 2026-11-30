package app

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/control"
)

// editReloadWait: so lange wartet edit-config auf die Antwort des Servers.
const editReloadWait = 15 * time.Second

// RunEditConfig ist fw-alarm edit-config (Spec §6.8): die Konfiguration
// sicher ändern. Ablauf:
//
//  1. Kopie neben der Datei anlegen (Rechte 0600, ein zufälliger Name mit
//     Punkt davor – im selben Ordner, damit das Ersetzen ein Umbenennen
//     ist).
//  2. Die Kopie im Editor öffnen: $VISUAL, sonst $EDITOR, sonst nano (der
//     Wert darf Angaben tragen, getrennt an Leerraum; Anführungszeichen
//     kennt er nicht).
//  3. Prüfen wie check-config. Fehlerhaft: den Fehler zeigen und fragen
//     "(b)earbeiten oder (v)erwerfen?" – b öffnet dieselbe Kopie wieder, v
//     (oder das Ende der Eingabe) verwirft sie. Hinweise werden gezeigt und
//     gelten als angenommen.
//  4. Ersetzen in EINEM Schritt (Umbenennen), Besitzer und Rechte der
//     bisherigen Datei bleiben; zeigt der Pfad auf einen Verweis, wird das
//     Ziel ersetzt.
//  5. Läuft der Server (Steuer-Socket laut der bisherigen Fassung – ein
//     geänderter control_socket gilt erst nach einem Neustart), lädt er die
//     Datei sofort neu (reload); sein Urteil wird ausgegeben.
//
// Rückgabe 0: ersetzt (der Server hat neu geladen oder läuft nicht) oder
// nichts geändert. 1: verworfen, der Editor scheiterte, die Datei ist nicht
// lesbar oder nicht ersetzbar, oder der laufende Server lehnt die neue
// Fassung ab. In jedem Fall bleibt keine Kopie liegen. Kein Wert der Datei
// erscheint in der Ausgabe (die Fehlertexte der Prüfung nennen nur Zeilen
// und Schlüssel).
//
// getenv liefert die Umgebung (os.Getenv); stdin trägt die Antworten auf
// die Frage. Der Editor selbst bekommt das Terminal (os.Stdin) und
// stdout/stderr.
func RunEditConfig(configPath string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	target, err := filepath.EvalSymlinks(configPath)
	if err != nil {
		fmt.Fprintf(stderr, "Fehler: %s nicht lesbar: %v\n", configPath, err)
		return 1
	}
	info, err := os.Stat(target)
	if err != nil {
		fmt.Fprintf(stderr, "Fehler: %s nicht lesbar: %v\n", configPath, err)
		return 1
	}
	if !info.Mode().IsRegular() {
		fmt.Fprintf(stderr, "Fehler: %s ist keine gewöhnliche Datei\n", configPath)
		return 1
	}
	original, err := os.ReadFile(target)
	if err != nil {
		fmt.Fprintf(stderr, "Fehler: %s nicht lesbar: %v\n", configPath, err)
		return 1
	}
	// Steuer-Socket des laufenden Servers: laut der Fassung, mit der er
	// (vermutlich) gestartet ist – nicht laut der neuen.
	sock := config.DefaultControlSocket
	if old, err := config.ParseAt(original, time.Now()); err == nil {
		sock = old.ControlSocket
	}

	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".*.edit")
	if err != nil {
		fmt.Fprintf(stderr, "Fehler: Kopie neben %s nicht anlegbar: %v\n", configPath, err)
		return 1
	}
	tmpPath := tmp.Name()
	keep := false // true: die Kopie ist zur Datei geworden
	defer func() {
		if keep {
			return
		}
		if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "Hinweis: Kopie %s nicht gelöscht: %v\n", tmpPath, err)
		}
	}()
	_, werr := tmp.Write(original)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		fmt.Fprintf(stderr, "Fehler: Kopie %s nicht geschrieben: %v\n", tmpPath, werr)
		return 1
	}

	answers := bufio.NewReader(stdin)
	var edited []byte
	for {
		if err := runEditor(getenv, tmpPath, stdout, stderr); err != nil {
			fmt.Fprintf(stderr, "Fehler: Editor: %v – config.toml unverändert.\n", err)
			return 1
		}
		edited, err = os.ReadFile(tmpPath)
		if err != nil {
			fmt.Fprintf(stderr, "Fehler: Kopie %s nicht lesbar: %v\n", tmpPath, err)
			return 1
		}
		if bytes.Equal(edited, original) {
			fmt.Fprintln(stdout, "Keine Änderung – config.toml bleibt, wie sie ist.")
			return 0
		}
		c, perr := config.ParseAt(edited, time.Now())
		if perr == nil {
			for _, w := range c.Warnings() {
				fmt.Fprintf(stdout, "Hinweis: %s\n", w)
			}
			break
		}
		fmt.Fprintf(stdout, "Fehler: %v\n", perr)
		if !askEditAgain(answers, stdout) {
			fmt.Fprintln(stdout, "Änderung verworfen – config.toml unverändert.")
			return 1
		}
	}

	if err := replaceKeeping(tmpPath, target, info); err != nil {
		fmt.Fprintf(stderr, "Fehler: config.toml nicht ersetzt: %v\n", err)
		return 1
	}
	keep = true
	fmt.Fprintf(stdout, "config.toml ersetzt (%s).\n", configPath)

	out, ok, err := control.Call(sock, "reload", editReloadWait)
	switch {
	case err != nil:
		fmt.Fprintf(stdout, "Hinweis: Server nicht erreichbar (%v) – läuft er, liest er die Datei innerhalb weniger Sekunden selbst, sonst beim Start.\n", err)
		return 0
	case !ok:
		fmt.Fprintf(stderr, "Fehler: Der Server lehnt die neue Fassung ab (es gilt die letzte gültige): %s\n", out)
		return 1
	}
	fmt.Fprintln(stdout, out)
	return 0
}

// askEditAgain fragt, bis b oder v kommt; das Ende der Eingabe heißt
// verwerfen.
func askEditAgain(in *bufio.Reader, out io.Writer) bool {
	for {
		fmt.Fprint(out, "(b)earbeiten oder (v)erwerfen? ")
		line, err := in.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "b":
			return true
		case "v":
			return false
		}
		if err != nil {
			fmt.Fprintln(out)
			return false
		}
	}
}

// runEditor öffnet path im Editor: $VISUAL, sonst $EDITOR, sonst nano.
func runEditor(getenv func(string) string, path string, stdout, stderr io.Writer) error {
	editor := strings.TrimSpace(getenv("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(getenv("EDITOR"))
	}
	if editor == "" {
		editor = "nano"
	}
	args := strings.Fields(editor)
	cmd := exec.Command(args[0], append(args[1:], path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", args[0], err)
	}
	return nil
}

// replaceKeeping ersetzt target durch tmp in einem Schritt: erst Rechte und
// Besitzer der bisherigen Datei (info) auf die Kopie, sie auf die Platte,
// dann umbenennen und den Ordner sichern.
func replaceKeeping(tmp, target string, info os.FileInfo) error {
	if err := os.Chmod(tmp, info.Mode().Perm()); err != nil {
		return fmt.Errorf("Rechte: %w", err)
	}
	if err := copyOwner(tmp, info); err != nil {
		return fmt.Errorf("Besitzer: %w", err)
	}
	f, err := os.OpenFile(tmp, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	serr := f.Sync()
	if cerr := f.Close(); serr == nil {
		serr = cerr
	}
	if serr != nil {
		return serr
	}
	if err := os.Rename(tmp, target); err != nil {
		return err
	}
	return syncParent(target)
}
