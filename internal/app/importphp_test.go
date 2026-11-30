package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestImportTarget: Die Übernahme schreibt nur als Besitzer des neuen
// Datenordners; einen fehlenden legt sie nie als root an.
func TestImportTarget(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "neu")
	if err := importTarget(missing, 0); err == nil || !strings.Contains(err.Error(), "install -d -o fwalarm") {
		t.Errorf("fehlender Ordner als root: %v", err)
	}
	if err := importTarget(missing, 1000); err != nil {
		t.Errorf("fehlender Ordner als Benutzer: %v", err)
	}
	own := t.TempDir()
	if err := importTarget(own, os.Geteuid()); err != nil {
		t.Errorf("eigener Ordner: %v", err)
	}
}
