package fsutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// WriteAtomic ersetzt das Ziel, räumt eine alte Zwischendatei weg, lässt
// keine liegen und legt die Datei mit 0600 an.
func TestWriteAtomic(t *testing.T) {
	d := t.TempDir()
	target := filepath.Join(d, "x.toml")
	if err := os.WriteFile(target, []byte("alt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target+TmpSuffix, []byte("Rest eines Abbruchs"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(target, []byte("neu")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "neu" {
		t.Errorf("Inhalt %q, %v", b, err)
	}
	if _, err := os.Stat(target + TmpSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Zwischendatei: %v", err)
	}
	if fi, err := os.Stat(target); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("Rechte: %v %v", fi.Mode().Perm(), err)
	}
}

// Fehlt der Ordner, scheitert es ohne Spur; ErrDirNotSynced nur nach dem
// Umbenennen.
func TestWriteAtomicFails(t *testing.T) {
	target := filepath.Join(t.TempDir(), "fehlt", "x.toml")
	err := WriteAtomic(target, []byte("neu"))
	if err == nil || errors.Is(err, ErrDirNotSynced) {
		t.Fatalf("Fehler: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(target)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Ordner angelegt: %v", err)
	}
}

// WriteSync und SyncFile: schreiben, sichern; eine fehlende Datei ist ein
// Fehler für SyncFile.
func TestWriteSyncAndSyncFile(t *testing.T) {
	d := t.TempDir()
	name := filepath.Join(d, "a")
	if err := WriteSync(name, []byte("1"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC); err != nil {
		t.Fatal(err)
	}
	if err := WriteSync(name, []byte("2"), os.O_WRONLY|os.O_CREATE|os.O_APPEND); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(name); string(b) != "12" {
		t.Errorf("Inhalt %q", b)
	}
	if err := SyncFile(name); err != nil {
		t.Error(err)
	}
	if err := SyncFile(filepath.Join(d, "fehlt")); err == nil {
		t.Error("fehlende Datei gesichert")
	}
	if err := SyncDir(d); err != nil {
		t.Error(err)
	}
}
