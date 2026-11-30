package app

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Der Editor der Tests ist dieses Testprogramm selbst (TestFakeEditor):
// VISUAL nennt es mit -test.run, die Umgebung sagt, was es je Aufruf tut.
// FW_FAKE_EDITOR: Schritte, durch "|" getrennt – der n-te Aufruf führt den
// n-ten aus:
//
//	set:<schlüssel>=<wert>  die Zeile des Schlüssels ersetzen
//	break                   eine Zeile anhängen, die kein TOML ist
//	unbreak                 diese Zeile wieder entfernen
//	keep                    nichts ändern
//	fail                    mit Rückgabe 3 enden
//	term                    auf SIGTERM warten, dann <kopie>.save schreiben
//	                        und enden (wie nano; FW_FAKE_EDITOR_TERM)
//	race                    wie eine zweite Sitzung: config.toml selbst
//	                        (FW_FAKE_EDITOR_ORIGINAL) bekommt eine Zeile,
//	                        die Kopie eine gültige Änderung
//
// FW_FAKE_EDITOR_LOG: Datei, in die jeder Aufruf Pfad und Rechte der Kopie
// schreibt (eine Zeile je Aufruf; die Zahl der Zeilen zählt die Aufrufe).
const brokenLine = "= kaputt ohne Schlüssel"

// raceLine: die Änderung der "anderen Sitzung" (ein TOML-Kommentar).
const raceLine = "# Änderung einer anderen Sitzung"

func TestFakeEditor(t *testing.T) {
	steps := os.Getenv("FW_FAKE_EDITOR")
	if steps == "" {
		t.Skip("nur als Editor für TestEditConfig")
	}
	path := os.Args[len(os.Args)-1]
	logPath := os.Getenv("FW_FAKE_EDITOR_LOG")
	logged, _ := os.ReadFile(logPath) // fehlt beim ersten Aufruf
	n := strings.Count(string(logged), "\n")
	info, err := os.Stat(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	fmt.Fprintf(f, "%s %o\n", path, info.Mode().Perm())
	_ = f.Close()

	list := strings.Split(steps, "|")
	step := "keep"
	if n < len(list) {
		step = list[n]
	}
	data, err := os.ReadFile(path)
	if err != nil {
		os.Exit(2)
	}
	text := string(data)
	switch {
	case step == "term":
		// Wie nano: wartet, bis SIGTERM kommt, sichert dann den Text in
		// <kopie>.save und endet. FW_FAKE_EDITOR_TERM: Merker "SIGTERM
		// bekommen"; <Merker>.bereit sagt, dass der Editor darauf wartet.
		mark := os.Getenv("FW_FAKE_EDITOR_TERM")
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGTERM)
		if err := os.WriteFile(mark+".bereit", nil, 0o600); err != nil {
			os.Exit(2)
		}
		<-sigs
		_ = os.WriteFile(path+".save", data, 0o600)
		_ = os.WriteFile(mark, []byte("SIGTERM"), 0o600)
		os.Exit(0)
	case step == "fail":
		os.Exit(3)
	case step == "break":
		text += brokenLine + "\n"
	case step == "unbreak":
		text = strings.Replace(text, brokenLine+"\n", "", 1)
	case step == "race":
		orig := os.Getenv("FW_FAKE_EDITOR_ORIGINAL")
		other, err := os.ReadFile(orig)
		if err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(orig, append(other, []byte(raceLine+"\n")...), 0o600); err != nil {
			os.Exit(2)
		}
		text = strings.Replace(text, "\nlogin_max_failures = ", "\nlogin_max_failures = 1", 1)
	case strings.HasPrefix(step, "set:"):
		key, value, _ := strings.Cut(strings.TrimPrefix(step, "set:"), "=")
		var out []string
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, key+" ") || strings.HasPrefix(line, key+"=") {
				line = key + " = " + value
			}
			out = append(out, line)
		}
		text = strings.Join(out, "\n")
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

// editRun ruft edit-config mit dem Test-Editor und den Antworten answers.
type editRun struct {
	code          int
	stdout, stder string
	calls         []string // je Aufruf des Editors: Pfad und Rechte der Kopie
}

func runEditConfig(t *testing.T, b *bench, steps, answers string) editRun {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "editor.log")
	env := map[string]string{
		"VISUAL":                  os.Args[0] + " -test.run=^TestFakeEditor$",
		"EDITOR":                  "nie-benutzt",
		"FW_FAKE_EDITOR":          steps,
		"FW_FAKE_EDITOR_LOG":      logPath,
		"FW_FAKE_EDITOR_ORIGINAL": b.config,
	}
	for k, v := range env {
		t.Setenv(k, v) // der Editor erbt die Umgebung
	}
	var out, errOut bytes.Buffer
	code := RunEditConfig(b.config, os.Getenv, strings.NewReader(answers), &out, &errOut)
	logged, _ := os.ReadFile(logPath) // fehlt, wenn der Editor nie lief
	var calls []string
	if s := strings.TrimSpace(string(logged)); s != "" {
		calls = strings.Split(s, "\n")
	}
	return editRun{code: code, stdout: out.String(), stder: errOut.String(), calls: calls}
}

// noTempLeft: Im Ordner der Konfiguration liegt nur config.toml (und der
// Datenordner der Testbank).
func noTempLeft(t *testing.T, b *bench) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(b.config))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch e.Name() {
		case filepath.Base(b.config), filepath.Base(b.state), filepath.Base(b.ctl), filepath.Base(b.http):
		default:
			t.Errorf("liegt noch da: %s", e.Name())
		}
	}
}

// fw-alarm edit-config: Kopie neben der Datei (0600) im Editor, Prüfung,
// Ersetzen in einem Schritt (Besitzer und Rechte bleiben), reload beim
// laufenden Server. Eine fehlerhafte Fassung wird nie übernommen; nie bleibt
// eine Temp-Datei liegen.
func TestEditConfig(t *testing.T) {
	t.Run("gültige Änderung ersetzt, Rechte bleiben", func(t *testing.T) {
		b := newBench(t)
		if err := os.Chmod(b.config, 0o640); err != nil {
			t.Fatal(err)
		}
		before := fileOwner(t, b.config)
		r := runEditConfig(t, b, "set:login_max_failures=9", "")
		if r.code != 0 {
			t.Fatalf("Rückgabe %d\n%s%s", r.code, r.stdout, r.stder)
		}
		data, err := os.ReadFile(b.config)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "\nlogin_max_failures = 9\n") {
			t.Errorf("nicht ersetzt:\n%s", data)
		}
		if !strings.Contains(r.stdout, "config.toml ersetzt") || !strings.Contains(r.stdout, "Server nicht erreichbar") {
			t.Errorf("Ausgabe:\n%s", r.stdout)
		}
		// Hinweise der Prüfung stehen da (check_interval_seconds = 0 in der Testbank) – und gelten als angenommen.
		if !strings.Contains(r.stdout, "Hinweis: check_interval_seconds = 0") {
			t.Errorf("Hinweis fehlt:\n%s", r.stdout)
		}
		if len(r.calls) != 1 {
			t.Fatalf("Editor %d-mal aufgerufen", len(r.calls))
		}
		copyPath, perm, _ := strings.Cut(r.calls[0], " ")
		if filepath.Dir(copyPath) != filepath.Dir(b.config) || copyPath == b.config {
			t.Errorf("Kopie nicht neben der Datei: %s", copyPath)
		}
		info, err := os.Stat(b.config)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" { // Rechte-Bits gibt es unter Windows nicht
			if perm != "600" {
				t.Errorf("Kopie mit Rechten %s, erwartet 600", perm)
			}
			if info.Mode().Perm() != 0o640 {
				t.Errorf("Rechte nach dem Ersetzen %o, erwartet 640", info.Mode().Perm())
			}
		}
		if after := fileOwner(t, b.config); after != before {
			t.Errorf("Besitzer %s, vorher %s", after, before)
		}
		noTempLeft(t, b)
	})

	t.Run("fehlerhaft und verworfen: Datei unberührt", func(t *testing.T) {
		b := newBench(t)
		original, err := os.ReadFile(b.config)
		if err != nil {
			t.Fatal(err)
		}
		r := runEditConfig(t, b, "break", "v\n")
		if r.code != 1 {
			t.Errorf("Rückgabe %d", r.code)
		}
		if !strings.Contains(r.stdout, "(b)earbeiten oder (v)erwerfen?") || !strings.Contains(r.stdout+r.stder, "Fehler:") ||
			!strings.Contains(r.stdout+r.stder, "verworfen") {
			t.Errorf("Ausgabe:\n%s%s", r.stdout, r.stder)
		}
		if now, _ := os.ReadFile(b.config); !bytes.Equal(now, original) {
			t.Error("config.toml geändert")
		}
		noTempLeft(t, b)
	})

	t.Run("fehlerhaft, ohne Antwort (Ende der Eingabe): verworfen", func(t *testing.T) {
		b := newBench(t)
		original, _ := os.ReadFile(b.config)
		if r := runEditConfig(t, b, "break", ""); r.code != 1 {
			t.Errorf("Rückgabe %d", r.code)
		}
		if now, _ := os.ReadFile(b.config); !bytes.Equal(now, original) {
			t.Error("config.toml geändert")
		}
		noTempLeft(t, b)
	})

	t.Run("fehlerhaft, noch einmal bearbeitet: ersetzt", func(t *testing.T) {
		b := newBench(t)
		r := runEditConfig(t, b, "break|unbreak", "x\nb\n")
		if r.code != 0 || len(r.calls) != 2 {
			t.Fatalf("Rückgabe %d, %d Aufrufe\n%s%s", r.code, len(r.calls), r.stdout, r.stder)
		}
		if first, _, _ := strings.Cut(r.calls[0], " "); !strings.HasPrefix(r.calls[1], first+" ") {
			t.Errorf("zweiter Aufruf auf einer anderen Kopie: %v", r.calls)
		}
		if strings.Count(r.stdout, "(b)earbeiten oder (v)erwerfen?") != 2 { // "x" ist keine Antwort
			t.Errorf("Ausgabe:\n%s", r.stdout)
		}
		if data, _ := os.ReadFile(b.config); strings.Contains(string(data), brokenLine) {
			t.Error("die fehlerhafte Fassung wurde übernommen")
		}
		noTempLeft(t, b)
	})

	t.Run("nichts geändert", func(t *testing.T) {
		b := newBench(t)
		original, _ := os.ReadFile(b.config)
		r := runEditConfig(t, b, "keep", "")
		if r.code != 0 || !strings.Contains(r.stdout, "Keine Änderung") {
			t.Errorf("%d %q", r.code, r.stdout)
		}
		if now, _ := os.ReadFile(b.config); !bytes.Equal(now, original) {
			t.Error("config.toml geändert")
		}
		noTempLeft(t, b)
	})

	t.Run("Editor scheitert: nichts ersetzt", func(t *testing.T) {
		b := newBench(t)
		original, _ := os.ReadFile(b.config)
		r := runEditConfig(t, b, "fail", "")
		if r.code != 1 || !strings.Contains(r.stder, "Editor") {
			t.Errorf("%d %q %q", r.code, r.stdout, r.stder)
		}
		if now, _ := os.ReadFile(b.config); !bytes.Equal(now, original) {
			t.Error("config.toml geändert")
		}
		noTempLeft(t, b)
	})

	// Zwei Sitzungen zugleich: Hat sich config.toml seit dem Anlegen der
	// Kopie geändert, wird nichts ersetzt (sonst ginge die andere Änderung
	// still verloren); die Bearbeitung wird nirgends ausgegeben.
	t.Run("config.toml inzwischen geändert: nichts ersetzt", func(t *testing.T) {
		b := newBench(t)
		r := runEditConfig(t, b, "race", "")
		if r.code != 1 || !strings.Contains(r.stder, "inzwischen geändert") || !strings.Contains(r.stder, "edit-config") {
			t.Errorf("Rückgabe %d\n%s%s", r.code, r.stdout, r.stder)
		}
		data, _ := os.ReadFile(b.config)
		if !strings.HasSuffix(string(data), raceLine+"\n") || strings.Contains(string(data), "login_max_failures = 1") {
			t.Errorf("die andere Änderung ist nicht mehr da oder überschrieben:\n%s", data)
		}
		if strings.Contains(r.stdout+r.stder, "login_max_failures") {
			t.Errorf("die Bearbeitung steht in der Ausgabe:\n%s%s", r.stdout, r.stder)
		}
		noTempLeft(t, b)
	})

	// Eine Kopie, die ein abgebrochener Lauf liegen ließ (älter als eine
	// Stunde), wird beim Start entfernt – nur Namen genau dieses Musters.
	t.Run("alte Kopien werden weggeräumt", func(t *testing.T) {
		b := newBench(t)
		dir := filepath.Dir(b.config)
		base := filepath.Base(b.config)
		stale := filepath.Join(dir, "."+base+".123456.edit")
		fresh := filepath.Join(dir, "."+base+".987654.edit")
		other := filepath.Join(dir, "."+base+".abc.edit") // kein Name von edit-config
		// Was Editoren neben einer Kopie liegen lassen (tragen dieselben
		// Geheimnisse): nano nach SIGHUP/SIGTERM <kopie>.save, vim nach
		// SIGKILL .<kopie>.swp – alt weg, frisch (laufende Sitzung) bleibt,
		// ein ähnlicher Name ebenso.
		staleSave := stale + ".save"
		staleSwap := filepath.Join(dir, ".."+base+".123456.edit.swp")
		freshSwap := filepath.Join(dir, ".."+base+".987654.edit.swp")
		otherSave := stale + ".save.bak"
		otherSwap := filepath.Join(dir, "."+base+".123456.edit.swp") // ohne den Punkt von vim
		for _, p := range []string{stale, fresh, other, staleSave, staleSwap, freshSwap, otherSave, otherSwap} {
			if err := os.WriteFile(p, []byte("geheim"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		old := time.Now().Add(-2 * time.Hour)
		for _, p := range []string{stale, other, staleSave, staleSwap, otherSave, otherSwap} {
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
		}
		r := runEditConfig(t, b, "keep", "")
		if r.code != 0 {
			t.Fatalf("Rückgabe %d %s", r.code, r.stder)
		}
		for _, p := range []string{stale, staleSave, staleSwap} {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s liegt noch da: %v", filepath.Base(p), err)
			}
		}
		for _, p := range []string{fresh, other, freshSwap, otherSave, otherSwap} {
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s entfernt: %v", filepath.Base(p), err)
			}
			_ = os.Remove(p)
		}
		if !strings.Contains(r.stdout, "."+base+".123456.edit") {
			t.Errorf("Ausgabe nennt die entfernte Kopie nicht:\n%s", r.stdout)
		}
	})

	t.Run("laufender Server lädt neu", func(t *testing.T) {
		b := newBench(t)
		done, logs := b.start()
		r := runEditConfig(t, b, "set:login_max_failures=9", "")
		if r.code != 0 || !strings.Contains(r.stdout, "config.toml ersetzt") ||
			!strings.Contains(r.stdout, "Konfiguration neu geladen.") {
			t.Errorf("Rückgabe %d\n%s%s", r.code, r.stdout, r.stder)
		}
		if code, out, _ := b.run("health"); !strings.Contains(out, "config_ok=1\n") {
			t.Errorf("health %d:\n%s", code, out)
		}
		if !strings.Contains(logs.String(), "neue Fassung der Konfiguration gilt") {
			t.Errorf("Server hat nicht neu geladen:\n%s", logs)
		}
		if code, _, errOut := b.run("stop"); code != 0 {
			t.Fatalf("stop: %s", errOut)
		}
		if err := waitEnded(t, done); err != nil {
			t.Fatal(err)
		}
	})
}

// fileOwner: Besitzer und Gruppe einer Datei als Text ("" unter Windows).
func fileOwner(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	uid, gid, ok := ownerOf(info)
	if !ok {
		return ""
	}
	return strconv.Itoa(uid) + ":" + strconv.Itoa(gid)
}

// Der Abbruch selbst (auf jedem System prüfbar; das Signal dazu nur unter
// Unix, TestEditConfigSignalRemovesCopy): Die Kopie verschwindet, danach
// legt der Lauf keine mehr an und ersetzt nichts.
func TestEditConfigAbortDropsCopy(t *testing.T) {
	b := newBench(t)
	original, err := os.ReadFile(b.config)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(b.config)
	if err != nil {
		t.Fatal(err)
	}
	var errOut bytes.Buffer
	s := &editSession{configPath: b.config, target: b.config, info: info, original: original,
		getenv: func(string) string { return "" }, stdout: &bytes.Buffer{}, stderr: &errOut}
	if !s.makeCopy() {
		t.Fatal(errOut.String())
	}
	// Was ein Editor beim Abbruch neben der Kopie hinterlässt: nano
	// <kopie>.save, vim .<kopie>.swp – beides trägt die Geheimnisse.
	dir, name := filepath.Split(s.tmpPath)
	for _, p := range []string{s.tmpPath + ".save", filepath.Join(dir, "."+name+".swp")} {
		if err := os.WriteFile(p, original, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := s.abort(os.Interrupt); code != 1 || !strings.Contains(errOut.String(), "Abgebrochen") {
		t.Errorf("abort: %d %q", code, errOut.String())
	}
	noTempLeft(t, b)
	if err := s.replace(); err == nil {
		t.Error("nach dem Abbruch ersetzt")
	}
	if s.makeCopy() {
		t.Error("nach dem Abbruch eine neue Kopie")
	}
	noTempLeft(t, b)
}
