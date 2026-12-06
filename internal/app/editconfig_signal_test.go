//go:build !windows

package app

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Ctrl-C an der Frage, eine getrennte SSH-Verbindung (SIGHUP) oder SIGTERM:
// edit-config räumt die Kopie weg (sie trägt die ganze Konfiguration samt
// Geheimnissen) und endet mit 1; config.toml bleibt, wie sie war. Nur unter
// Unix: Windows kennt diese Signale an einen Prozess nicht.
func TestEditConfigSignalRemovesCopy(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGHUP, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			b := newBench(t)
			original, err := os.ReadFile(b.config)
			if err != nil {
				t.Fatal(err)
			}
			logPath := filepath.Join(t.TempDir(), "editor.log")
			t.Setenv("VISUAL", os.Args[0]+" -test.run=^TestFakeEditor$")
			t.Setenv("FW_FAKE_EDITOR", "break")
			t.Setenv("FW_FAKE_EDITOR_LOG", logPath)
			// Die Antwort kommt nie: edit-config wartet an der Frage.
			answers, never := io.Pipe()
			t.Cleanup(func() { _ = never.Close() })
			var out, errOut syncBuffer
			done := make(chan int, 1)
			go func() { done <- RunEditConfig(b.config, os.Getenv, answers, &out, &errOut) }()
			deadline := time.Now().Add(10 * time.Second)
			for !strings.Contains(out.String(), "(b)earbeiten oder (v)erwerfen?") {
				if time.Now().After(deadline) {
					t.Fatalf("keine Frage:\n%s%s", out.String(), errOut.String())
				}
				time.Sleep(5 * time.Millisecond)
			}
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				t.Fatal(err)
			}
			select {
			case code := <-done:
				if code != 1 || !strings.Contains(errOut.String(), "Abgebrochen") {
					t.Errorf("Rückgabe %d\n%s%s", code, out.String(), errOut.String())
				}
			case <-time.After(10 * time.Second):
				t.Fatal("edit-config endet nach dem Signal nicht")
			}
			if now, _ := os.ReadFile(b.config); !bytes.Equal(now, original) {
				t.Error("config.toml geändert")
			}
			noTempLeft(t, b)
		})
	}
}

// Ein Abbruch beendet einen laufenden Editor erst mit SIGTERM (nano und vim
// stellen dann das Terminal wieder her) und erst nach einer Gnadenfrist mit
// SIGKILL; was der Editor dabei neben die Kopie schreibt (nano:
// <kopie>.save, mit allen Geheimnissen), ist danach ebenso fort wie die
// Kopie.
func TestEditConfigAbortStopsEditorGently(t *testing.T) {
	b := newBench(t)
	original, err := os.ReadFile(b.config)
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "editor.log")
	mark := filepath.Join(t.TempDir(), "term")
	t.Setenv("VISUAL", os.Args[0]+" -test.run=^TestFakeEditor$")
	t.Setenv("FW_FAKE_EDITOR", "term")
	t.Setenv("FW_FAKE_EDITOR_LOG", logPath)
	t.Setenv("FW_FAKE_EDITOR_TERM", mark)
	var out, errOut syncBuffer
	done := make(chan int, 1)
	go func() { done <- RunEditConfig(b.config, os.Getenv, strings.NewReader(""), &out, &errOut) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(mark + ".bereit"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Editor wartet nicht:\n%s%s", out.String(), errOut.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 1 || !strings.Contains(errOut.String(), "Abgebrochen") {
			t.Errorf("Rückgabe %d\n%s%s", code, out.String(), errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("edit-config endet nach dem Signal nicht")
	}
	if got, _ := os.ReadFile(mark); string(got) != "SIGTERM" {
		t.Errorf("der Editor bekam kein SIGTERM (Merker %q) – hart beendet, das Terminal bliebe verstellt", got)
	}
	if now, _ := os.ReadFile(b.config); !bytes.Equal(now, original) {
		t.Error("config.toml geändert")
	}
	noTempLeft(t, b)
}

// Wem der Datenordner gehört, der muss state-bump aufrufen (sonst gehörten
// die neuen Dateien root, und der Dienst könnte sie nicht lesen); ebenso
// legt report-failure seinen Merker nur dann im Datenordner ab.
func TestOwnerCheck(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("läuft als root – checkOwner lehnt root ab (Fall unten)")
	}
	dir := t.TempDir()
	if err := checkOwner(dir, os.Geteuid(), "state-bump"); err != nil {
		t.Errorf("Besitzer: %v", err)
	}
	err := checkOwner(dir, os.Geteuid()+1, "state-bump")
	if err == nil || !strings.Contains(err.Error(), "sudo -u ") || !strings.Contains(err.Error(), "fw-alarm state-bump") || !strings.Contains(err.Error(), dir) {
		t.Errorf("fremder Aufrufer: %v", err)
	}
	if err := checkOwner(filepath.Join(dir, "fehlt"), os.Geteuid(), "state-bump"); err == nil {
		t.Error("fehlender Datenordner gilt als in Ordnung")
	}
	// Als root abgelehnt – ausdrücklich, nicht erst über den Besitzer (ein
	// root gehörender Ordner ließe root sonst durch).
	err = checkOwner(dir, 0, "state-bump")
	if err == nil || !strings.Contains(err.Error(), "nicht als root") || !strings.Contains(err.Error(), "sudo -u ") {
		t.Errorf("als root: %v", err)
	}
}

// serve und state-bump als root: abgelehnt, auch wenn der Datenordner root
// gehört (dann mit dem Dienst-Benutzer im Vorschlag).
func TestOwnerCheckRefusesRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("nur als root prüfbar: ein root gehörender Ordner")
	}
	dir := t.TempDir()
	for _, cmd := range []string{"serve", "state-bump"} {
		err := checkOwner(dir, 0, cmd)
		if err == nil || !strings.Contains(err.Error(), "sudo -u fwalarm fw-alarm "+cmd) {
			t.Errorf("%s: %v", cmd, err)
		}
	}
}

// serve von Hand als root (sudo fw-alarm serve) legte state.json und
// server.lock als root an – der Dienst könnte sie danach nicht lesen. Ein
// fremder Datenordner wird abgelehnt (mit dem richtigen Aufruf), ein
// fehlender nur als root (er gehörte dann root).
func TestServeOwnerCheck(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("läuft als root – serve lehnt root ab (TestOwnerCheckRefusesRoot)")
	}
	dir := t.TempDir()
	euid := os.Geteuid()
	if err := serveTarget(dir, euid); err != nil {
		t.Errorf("Besitzer: %v", err)
	}
	err := serveTarget(dir, euid+1)
	if err == nil || !strings.Contains(err.Error(), "sudo -u ") || !strings.Contains(err.Error(), "fw-alarm serve") || !strings.Contains(err.Error(), dir) {
		t.Errorf("fremder Aufrufer: %v", err)
	}
	missing := filepath.Join(dir, "fehlt")
	if err := serveTarget(missing, 0); err == nil || !strings.Contains(err.Error(), "install -d -o fwalarm") {
		t.Errorf("fehlender Ordner als root: %v", err)
	}
	if err := serveTarget(missing, euid+1); err != nil {
		t.Errorf("fehlender Ordner, kein root (legt der Server selbst an): %v", err)
	}
}

// report-failure legt den Ersatz-Merker nur in einen Datenordner, der dem
// Aufrufer gehört (sonst gehörte er root, und der Dienst könnte ihn später
// nicht mehr schreiben).
func TestMarkerPlacesOnlyOwnStateDir(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "run")
	cfgFor := func() (string, string) { return filepath.Join(run, "control.sock"), dir }
	sock, state := cfgFor()
	if got := markerPlaces(sock, state, os.Geteuid()); len(got) != 2 || got[1] != filepath.Join(dir, crashMarker) {
		t.Errorf("Besitzer: %v", got)
	}
	if got := markerPlaces(sock, state, os.Geteuid()+1); len(got) != 1 || got[0] != filepath.Join(run, crashMarker) {
		t.Errorf("fremder Aufrufer: %v", got)
	}
}
