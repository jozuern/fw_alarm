package config

import (
	"path/filepath"

	"fwalarm/internal/fsutil"
)

// KeepCopies legt von nun an nach jeder Fassung von config.toml, die in
// Kraft gesetzt wird (nie aus einer erst einmal gesehenen Lesung), eine
// Kopie in dir – und gleich jetzt eine der geltenden, wenn
// sie aus config.toml stammt (eine aus der Kopie wird nie zurückkopiert).
// Der Fehler sagt, ob diese erste Kopie scheiterte; spätere Fehler stehen
// nur im Journal.
func (p *Provider) KeepCopies(dir string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.copyDir = dir
	if p.fromCopy {
		return nil
	}
	return p.writeCopy()
}

// writeCopy schreibt die geltende Fassung als Kopie (Rechte 0600): über eine
// auf die Platte gesicherte Zwischendatei in einem Schritt an ihren Platz
// (fsutil.WriteAtomic) – eine halbe Kopie gibt es so nie (unter mu).
func (p *Provider) writeCopy() error {
	if p.copyDir == "" || p.fromCopy {
		return nil
	}
	return fsutil.WriteAtomic(filepath.Join(p.copyDir, LastGoodName), p.curBytes)
}
