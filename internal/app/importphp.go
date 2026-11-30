package app

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"fwalarm/internal/phpimport"
)

// RunImportPHP ist fw-alarm import-php (Spec §9): die einmalige Übernahme
// der PHP-Daten (internal/phpimport; geht mit Aufgabe 37). Wie state-bump nur
// als Besitzer des neuen Datenordners (sudo -u fwalarm …): Als root gehörten
// die neuen Dateien root, und der Dienst hielte state.json für kaputt.
func RunImportPHP(args []string, stdout, stderr io.Writer) int {
	return phpimport.Main(args, phpimport.Env{
		Now:         time.Now,
		CheckTarget: func(dir string) error { return importTarget(dir, os.Geteuid()) },
	}, stdout, stderr)
}

// importTarget: Den neuen Datenordner gibt es schon → er muss dem Aufrufer
// gehören (checkOwner). Fehlt er, legt die Übernahme ihn an – aber nie als
// root (er gehörte dann root, der Dienst könnte nichts darin lesen).
func importTarget(dir string, euid int) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if euid == 0 {
			return fmt.Errorf("der Datenordner %s fehlt – als root angelegt gehörte er root, und der Server könnte ihn nicht lesen. "+
				"Erst: install -d -o fwalarm -g fwalarm -m 0700 %s, dann: sudo -u fwalarm fw-alarm import-php …", dir, dir)
		}
		return nil
	}
	return checkOwner(dir, euid, "import-php …")
}
