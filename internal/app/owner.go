package app

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

// checkOwner: Ein Befehl, der im Datenordner dir Dateien anlegt oder
// ersetzt, muss als dessen Besitzer laufen (euid: os.Geteuid()). Liefe er
// als root (sudo), gehörten state.json, server.lock und Co. danach root mit
// Rechten 0600 – der Dienst (Benutzer fwalarm) könnte sie beim nächsten
// Start nicht lesen und hielte den Stand für kaputt. Kein stilles chown:
// abgelehnt, mit dem richtigen Aufruf (command) im Text. Wo das Betriebssystem keine
// Besitzer kennt (Windows), gilt jeder als Besitzer.
func checkOwner(dir string, euid int, command string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("Datenordner %s nicht lesbar: %w", dir, err)
	}
	uid, _, ok := ownerOf(info)
	if !ok || uid == euid {
		return nil
	}
	name := strconv.Itoa(uid)
	if u, err := user.LookupId(name); err == nil && u.Username != "" {
		name = u.Username
	}
	return fmt.Errorf("der Datenordner %s gehört %s, dieser Aufruf läuft als Benutzer %d – was er dort anlegte, "+
		"könnte der Server nicht lesen. Stattdessen: sudo -u %s fw-alarm %s", dir, name, euid, name, command)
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
