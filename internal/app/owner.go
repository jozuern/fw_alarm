package app

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

// checkOwner: Ein Befehl, der im Datenordner dir Dateien anlegt oder
// ersetzt, muss als dessen Besitzer laufen (euid: os.Geteuid()) – und nie
// als root, auch wenn der Ordner root gehört (sudo, oder ein von Hand als
// root angelegter Ordner): Dann gehörten state.json, server.lock und Co.
// root mit Rechten 0600 – der Dienst (Benutzer fwalarm) könnte sie beim
// nächsten Start nicht lesen und hielte den Stand für kaputt. Kein stilles
// chown: abgelehnt, mit dem richtigen Aufruf (command) im Text. Wo das
// Betriebssystem keine Besitzer kennt (Windows, euid -1), gilt jeder als
// Besitzer.
func checkOwner(dir string, euid int, command string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("Datenordner %s nicht lesbar: %w", dir, err)
	}
	uid, _, ok := ownerOf(info)
	if !ok {
		return nil
	}
	name := strconv.Itoa(uid)
	if u, err := user.LookupId(name); err == nil && u.Username != "" {
		name = u.Username
	}
	if euid == 0 {
		if uid == 0 {
			name = "fwalarm" // der Dienst-Benutzer; ein root gehörender Ordner muss ihm erst übergeben werden
		}
		return fmt.Errorf("fw-alarm %s läuft nicht als root – was er im Datenordner %s anlegte, gehörte root, "+
			"und der Dienst könnte es nicht lesen. Stattdessen: sudo -u %s fw-alarm %s", command, dir, name, command)
	}
	if uid == euid {
		return nil
	}
	return fmt.Errorf("der Datenordner %s gehört %s, dieser Aufruf läuft als Benutzer %d – was er dort anlegte, "+
		"könnte der Server nicht lesen. Stattdessen: sudo -u %s fw-alarm %s", dir, name, euid, name, command)
}

// serveTarget: serve legt im Datenordner state.json, server.lock und Co. an
// – von Hand als root gestartet (sudo fw-alarm serve) gehörten sie danach
// root, und der Dienst könnte sie nicht lesen. Ein vorhandener Ordner muss
// dem Aufrufer gehören (checkOwner); einen fehlenden legt der Server selbst
// an – aber nie als root.
func serveTarget(dir string, euid int) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if euid == 0 {
			return fmt.Errorf("der Datenordner %s fehlt – als root angelegt gehörte er root, und der Dienst könnte ihn nicht lesen. "+
				"Erst: install -d -o fwalarm -g fwalarm -m 0700 %s, dann: sudo -u fwalarm fw-alarm serve (oder systemctl start fw-alarm)", dir, dir)
		}
		return nil
	}
	return checkOwner(dir, euid, "serve")
}

// markerPlaces: wo report-failure den Merker crash-reported sucht und
// anlegt – neben dem Steuer-Socket, dann im Datenordner, diesen aber nur,
// wenn er dem Aufrufer gehört (ein Merker von root dort ließe sich vom
// Dienst später nicht mehr schreiben).
func markerPlaces(controlSocket, stateDir string, euid int) []string {
	places := []string{filepath.Join(filepath.Dir(controlSocket), crashMarker)}
	if checkOwner(stateDir, euid, "report-failure") == nil {
		places = append(places, filepath.Join(stateDir, crashMarker))
	}
	return places
}
