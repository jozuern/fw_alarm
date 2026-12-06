// Package fsutil ist das eine Schreiben, das einen Stromausfall übersteht:
// Datei schreiben und auf die Platte sichern (fsync), in einem Schritt an
// ihren Platz umbenennen, den Ordner sichern. Die Ablage (über ihre
// Dateischicht), die Kopie der Konfiguration und edit-config nutzen es.
package fsutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrDirNotSynced: Das Umbenennen gelang, nur das Sichern des Ordners
// (fsync) scheiterte. Die neue Fassung steht da und gilt; ob sie einen
// Stromausfall übersteht, ist offen – das nächste Sichern des Ordners holt
// es nach.
var ErrDirNotSynced = errors.New("Ordner nicht auf die Platte gesichert")

// TmpSuffix: Endung der Zwischendatei neben dem Ziel.
const TmpSuffix = ".tmp"

// WriteSync öffnet name mit flag (angelegt mit Rechten 0600), schreibt data,
// sichert die Datei (fsync) und schließt sie; jeder Fehler zählt, auch der
// des Schließens.
func WriteSync(name string, data []byte, flag int) error {
	f, err := os.OpenFile(name, flag, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	return errors.Join(werr, f.Close())
}

// SyncFile sichert eine vorhandene Datei auf die Platte (fsync).
func SyncFile(name string) error {
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// SyncDir sichert den Ordner selbst (fsync), damit ein Umbenennen darin
// einen Stromausfall übersteht. Unter Windows gibt es dafür nichts zu tun.
func SyncDir(dir string) error { return syncDir(dir) }

// WriteAtomic ersetzt target in einem Schritt durch data: Zwischendatei
// <target>.tmp neu anlegen (eine alte wird erst entfernt; Rechte 0600, nie
// über einen Verweis geschrieben), schreiben, sichern, umbenennen, den
// Ordner sichern. Scheitert ein Schritt vor dem Umbenennen, bleibt target
// unberührt und die Zwischendatei wird entfernt. Scheitert nur das Sichern
// des Ordners, steht die neue Fassung schon da: ein Fehler mit
// ErrDirNotSynced.
func WriteAtomic(target string, data []byte) error {
	tmp := target + TmpSuffix
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := WriteSync(tmp, data, os.O_WRONLY|os.O_CREATE|os.O_EXCL); err != nil {
		_ = os.Remove(tmp) // Aufräumen nach einem Fehler; scheitert es, bleibt nur die Zwischendatei
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp) // wie oben
		return err
	}
	if err := SyncDir(filepath.Dir(target)); err != nil {
		return fmt.Errorf("%w: %w", ErrDirNotSynced, err)
	}
	return nil
}
