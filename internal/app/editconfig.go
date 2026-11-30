package app

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/control"
)

const (
	// editReloadWait: so lange wartet edit-config auf die Antwort des Servers.
	editReloadWait = 15 * time.Second
	// staleEditAge: Eine Kopie, die so lange nicht geändert wurde, stammt
	// von einem abgebrochenen Lauf (Absturz, SIGKILL, Stromausfall) – eine
	// laufende Sitzung schreibt ihre Kopie beim Speichern neu.
	staleEditAge = time.Hour
	// editorTermWait: so lange darf ein Editor nach SIGTERM (Abbruch) noch
	// laufen, bevor er hart beendet wird – nano und vim stellen in der Zeit
	// das Terminal wieder her (nano sichert den Text in <kopie>.save).
	editorTermWait = time.Second
)

// errChangedMeanwhile: config.toml ist nicht mehr der Stand, von dem die
// Kopie ausging (eine zweite Sitzung, ein Editor daneben).
var errChangedMeanwhile = errors.New("config.toml wurde inzwischen geändert")

// RunEditConfig ist fw-alarm edit-config (Spec §6.8): die Konfiguration
// sicher ändern. Ablauf:
//
//  0. Kopien eines abgebrochenen früheren Laufs wegräumen: neben der Datei,
//     genau mit dem Namensmuster unten, dem Aufrufer gehörend, seit über
//     einer Stunde unverändert.
//  1. Kopie neben der Datei anlegen (Rechte 0600, ".<name>.<Zahl>.edit" –
//     im selben Ordner, damit das Ersetzen ein Umbenennen ist).
//  2. Die Kopie im Editor öffnen: $VISUAL, sonst $EDITOR, sonst nano (der
//     Wert darf Angaben tragen, getrennt an Leerraum; Anführungszeichen
//     kennt er nicht).
//  3. Prüfen wie check-config. Fehlerhaft: den Fehler zeigen und fragen
//     "(b)earbeiten oder (v)erwerfen?" – b öffnet dieselbe Kopie wieder, v
//     (oder das Ende der Eingabe) verwirft sie. Hinweise werden gezeigt und
//     gelten als angenommen.
//  4. Ersetzen in EINEM Schritt (Umbenennen), Besitzer und Rechte der
//     bisherigen Datei bleiben; zeigt der Pfad auf einen Verweis, wird das
//     Ziel ersetzt. Hat sich config.toml seit dem Anlegen der Kopie
//     geändert (eine zweite Sitzung), wird nichts ersetzt.
//  5. Läuft der Server (Steuer-Socket laut der bisherigen Fassung – ein
//     geänderter control_socket gilt erst nach einem Neustart), lädt er die
//     Datei sofort neu (reload); sein Urteil wird ausgegeben.
//
// SIGINT (Ctrl-C), SIGTERM und SIGHUP (getrennte SSH-Verbindung) brechen
// ab: Ein laufender Editor wird beendet (erst SIGTERM, nach editorTermWait
// SIGKILL), die Kopie gelöscht – sie trägt die ganze Konfiguration samt
// Geheimnissen –, ebenso was der Editor daneben anlegte (nano
// <kopie>.save, vim .<kopie>.swp), Rückgabe 1.
//
// Rückgabe 0: ersetzt (der Server hat neu geladen oder läuft nicht) oder
// nichts geändert. 1: verworfen, abgebrochen, der Editor scheiterte, die
// Datei ist nicht lesbar, inzwischen geändert oder nicht ersetzbar, oder
// der laufende Server lehnt die neue Fassung ab. Nie bleibt die Kopie
// liegen (außer nach SIGKILL – die räumt der nächste Lauf weg). Kein Wert
// der Datei erscheint in der Ausgabe (die Fehlertexte der Prüfung nennen
// nur Zeilen und Schlüssel).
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
	sweepStaleCopies(target, time.Now(), stdout, stderr)

	// Abbruch von außen: ab jetzt bis zum Ende. Die Arbeit läuft daneben;
	// kommt ein Signal, räumt abort weg, und RunEditConfig kehrt zurück
	// (main beendet den Prozess).
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	s := &editSession{configPath: configPath, target: target, info: info, original: original,
		getenv: getenv, stdout: stdout, stderr: stderr}
	done := make(chan int, 1)
	go func() { done <- s.run(bufio.NewReader(stdin)) }()
	select {
	case code := <-done:
		return code
	case sig := <-sigs:
		return s.abort(sig)
	}
}

// Zustände der Kopie einer Sitzung.
const (
	copyNone     = iota // noch nicht angelegt
	copyOpen            // liegt neben der Datei
	copyGone            // gelöscht (verworfen, abgebrochen)
	copyReplaced        // ist config.toml geworden
)

// editSession ist ein Lauf von edit-config. mu schützt copyState und
// editor: run und abort (Signal) dürfen die Kopie nicht zugleich anfassen.
type editSession struct {
	configPath, target string
	info               os.FileInfo
	original           []byte
	getenv             func(string) string
	stdout, stderr     io.Writer

	mu         sync.Mutex
	tmpPath    string
	copyState  int
	aborted    bool
	editor     *os.Process
	editorDone chan struct{} // geschlossen, sobald der laufende Editor fort ist
}

// run ist der Ablauf ohne Abbruch von außen (Schritte 1–5).
func (s *editSession) run(answers *bufio.Reader) int {
	defer s.dropCopy()
	if !s.makeCopy() {
		return 1
	}
	for {
		if err := s.runEditor(); err != nil {
			fmt.Fprintf(s.stderr, "Fehler: Editor: %v – config.toml unverändert.\n", err)
			return 1
		}
		edited, err := os.ReadFile(s.tmpPath)
		if err != nil {
			fmt.Fprintf(s.stderr, "Fehler: Kopie %s nicht lesbar: %v\n", s.tmpPath, err)
			return 1
		}
		if bytes.Equal(edited, s.original) {
			fmt.Fprintln(s.stdout, "Keine Änderung – config.toml bleibt, wie sie ist.")
			return 0
		}
		c, perr := config.ParseAt(edited, time.Now())
		if perr == nil {
			for _, w := range c.Warnings() {
				fmt.Fprintf(s.stdout, "Hinweis: %s\n", w)
			}
			break
		}
		fmt.Fprintf(s.stdout, "Fehler: %v\n", perr)
		if !askEditAgain(answers, s.stdout) {
			fmt.Fprintln(s.stdout, "Änderung verworfen – config.toml unverändert.")
			return 1
		}
	}

	if err := s.replace(); err != nil {
		if errors.Is(err, errChangedMeanwhile) {
			fmt.Fprintf(s.stderr, "Fehler: %v (eine andere Sitzung?) – nichts ersetzt, diese Bearbeitung ist verworfen. "+
				"Bitte noch einmal: fw-alarm edit-config\n", err)
			return 1
		}
		fmt.Fprintf(s.stderr, "Fehler: config.toml nicht ersetzt: %v\n", err)
		return 1
	}
	fmt.Fprintf(s.stdout, "config.toml ersetzt (%s).\n", s.configPath)

	// Steuer-Socket des laufenden Servers: laut der Fassung, mit der er
	// (vermutlich) gestartet ist – nicht laut der neuen.
	sock := config.DefaultControlSocket
	if old, err := config.ParseAt(s.original, time.Now()); err == nil {
		sock = old.ControlSocket
	}
	out, ok, err := control.Call(sock, "reload", editReloadWait)
	switch {
	case err != nil:
		fmt.Fprintf(s.stdout, "Hinweis: Server nicht erreichbar (%v) – läuft er, liest er die Datei innerhalb weniger Sekunden selbst, sonst beim Start.\n", err)
		return 0
	case !ok:
		fmt.Fprintf(s.stderr, "Fehler: Der Server lehnt die neue Fassung ab, es gilt weiter die letzte gültige: %s\n"+
			"Die Datei auf der Platte ist trotzdem ersetzt und gilt so beim nächsten Start – bitte gleich berichtigen: fw-alarm edit-config\n", out)
		return 1
	}
	fmt.Fprintln(s.stdout, out)
	return 0
}

// makeCopy legt die Kopie mit dem Inhalt der Datei an (0600).
func (s *editSession) makeCopy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.aborted {
		return false
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.target), "."+filepath.Base(s.target)+".*.edit")
	if err != nil {
		fmt.Fprintf(s.stderr, "Fehler: Kopie neben %s nicht anlegbar: %v\n", s.configPath, err)
		return false
	}
	s.tmpPath, s.copyState = tmp.Name(), copyOpen
	_, werr := tmp.Write(s.original)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		fmt.Fprintf(s.stderr, "Fehler: Kopie %s nicht geschrieben: %v\n", s.tmpPath, werr)
		return false
	}
	return true
}

// dropCopy löscht die Kopie, wenn sie noch daliegt (unter mu).
func (s *editSession) dropCopy() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropCopyLocked()
}

func (s *editSession) dropCopyLocked() {
	if s.tmpPath != "" {
		s.dropSideFilesLocked()
	}
	if s.copyState != copyOpen {
		return
	}
	if err := os.Remove(s.tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(s.stderr, "Hinweis: Kopie %s nicht gelöscht: %v\n", s.tmpPath, err)
		return
	}
	s.copyState = copyGone
}

// editorSideFiles: was ein Editor neben der Kopie anlegt und was dieselben
// Geheimnisse trägt – nano beim Ende durch SIGHUP/SIGTERM <kopie>.save, vim
// seine Auslagerung .<kopie>.swp (bleibt nach SIGKILL liegen).
func editorSideFiles(copyPath string) []string {
	dir, name := filepath.Split(copyPath)
	return []string{copyPath + ".save", filepath.Join(dir, "."+name+".swp")}
}

// dropSideFilesLocked löscht die Nebendateien des Editors zur Kopie (unter
// mu): nur gewöhnliche Dateien (Lstat), die dem Aufrufer gehören.
func (s *editSession) dropSideFilesLocked() {
	euid := os.Geteuid()
	for _, path := range editorSideFiles(s.tmpPath) {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if uid, _, ok := ownerOf(info); ok && uid != euid {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(s.stderr, "Hinweis: %s nicht gelöscht: %v\n", path, err)
		}
	}
}

// abort: ein Signal kam. Ein laufender Editor wird beendet (stopEditor),
// die Kopie samt Nebendateien des Editors gelöscht; war config.toml schon
// ersetzt, sagt es das. Auf den Editor wird außerhalb von mu gewartet:
// aborted ist dann schon gesetzt, run kann nichts mehr ersetzen.
func (s *editSession) abort(sig os.Signal) int {
	s.mu.Lock()
	s.aborted = true
	editor, exited := s.editor, s.editorDone
	s.mu.Unlock()
	if editor != nil {
		stopEditor(editor, exited)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.copyState == copyReplaced {
		fmt.Fprintf(s.stderr, "Abgebrochen (%v) – config.toml war schon ersetzt; ein laufender Server liest sie innerhalb weniger Sekunden selbst.\n", sig)
		return 1
	}
	s.dropCopyLocked()
	fmt.Fprintf(s.stderr, "Abgebrochen (%v) – Kopie gelöscht, config.toml unverändert.\n", sig)
	return 1
}

// stopEditor beendet einen laufenden Editor: erst SIGTERM – nano und vim
// stellen dann das Terminal wieder her –, nach editorTermWait SIGKILL.
// Kehrt zurück, wenn er fort ist (exited zu) oder auch nach SIGKILL nicht
// binnen editorTermWait endete. Wo es kein SIGTERM gibt (Windows), gleich
// hart.
func stopEditor(p *os.Process, exited <-chan struct{}) {
	if err := p.Signal(syscall.SIGTERM); err == nil {
		select {
		case <-exited:
			return
		case <-time.After(editorTermWait):
		}
	}
	_ = p.Kill() // ist er schon fort, ist das recht so
	select {
	case <-exited:
	case <-time.After(editorTermWait):
	}
}

// runEditor öffnet die Kopie im Editor: $VISUAL, sonst $EDITOR, sonst nano.
func (s *editSession) runEditor() error {
	editor := strings.TrimSpace(s.getenv("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(s.getenv("EDITOR"))
	}
	if editor == "" {
		editor = "nano"
	}
	args := strings.Fields(editor)
	cmd := exec.Command(args[0], append(args[1:], s.tmpPath)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, s.stdout, s.stderr
	s.mu.Lock()
	if s.aborted {
		s.mu.Unlock()
		return errors.New("abgebrochen")
	}
	err := cmd.Start()
	exited := make(chan struct{})
	if err == nil {
		s.editor, s.editorDone = cmd.Process, exited
	}
	s.mu.Unlock()
	if err == nil {
		err = cmd.Wait()
		close(exited) // vor mu: abort wartet darauf, ohne mu zu halten
		s.mu.Lock()
		s.editor, s.editorDone = nil, nil
		s.mu.Unlock()
	}
	if err != nil {
		return fmt.Errorf("%s: %w", args[0], err)
	}
	return nil
}

// replace ersetzt die Datei durch die Kopie in einem Schritt (unter mu,
// damit ein Abbruch nicht dazwischenfährt): nur, wenn config.toml noch der
// Stand ist, von dem die Kopie ausging; Rechte und Besitzer der bisherigen
// Datei auf die Kopie, sie auf die Platte, umbenennen, den Ordner sichern.
func (s *editSession) replace() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.aborted {
		return errors.New("abgebrochen")
	}
	if cur, err := os.ReadFile(s.target); err != nil || !bytes.Equal(cur, s.original) {
		return errChangedMeanwhile
	}
	if err := os.Chmod(s.tmpPath, s.info.Mode().Perm()); err != nil {
		return fmt.Errorf("Rechte: %w", err)
	}
	if err := copyOwner(s.tmpPath, s.info); err != nil {
		return fmt.Errorf("Besitzer: %w", err)
	}
	f, err := os.OpenFile(s.tmpPath, os.O_RDWR, 0)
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
	if err := os.Rename(s.tmpPath, s.target); err != nil {
		return err
	}
	s.copyState = copyReplaced
	return syncParent(s.target)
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

// sweepStaleCopies löscht Kopien abgebrochener Läufe neben target: Name
// genau ".<name>.<Zahl>.edit" (wie os.CreateTemp sie anlegt) oder eine
// Nebendatei des Editors dazu (editorSideFiles: ".<name>.<Zahl>.edit.save",
// "..<name>.<Zahl>.edit.swp"), eine gewöhnliche Datei, die dem Aufrufer
// gehört, seit staleEditAge unverändert. Eine laufende zweite Sitzung
// bleibt so unberührt (sie schreibt ihre Kopie beim Speichern neu).
func sweepStaleCopies(target string, now time.Time, stdout, stderr io.Writer) {
	dir := filepath.Dir(target)
	copyName := regexp.QuoteMeta(filepath.Base(target)) + `\.[0-9]+\.edit`
	pattern := regexp.MustCompile(`^(?:\.` + copyName + `(?:\.save)?|\.\.` + copyName + `\.swp)$`)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return // dann scheitert gleich das Anlegen der Kopie mit einem klaren Fehler
	}
	euid := os.Geteuid()
	for _, e := range entries {
		if !pattern.MatchString(e.Name()) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) < staleEditAge {
			continue
		}
		if uid, _, ok := ownerOf(info); ok && uid != euid {
			continue
		}
		if err := os.Remove(path); err != nil {
			fmt.Fprintf(stderr, "Hinweis: alte Kopie %s nicht gelöscht: %v\n", e.Name(), err)
			continue
		}
		fmt.Fprintf(stdout, "Hinweis: alte Kopie %s eines abgebrochenen Laufs entfernt.\n", e.Name())
	}
}
