package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fwalarm/internal/bark"
	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/textde"
)

// Meldung nach einem Absturz (Spec §6.7.3): systemd startet nach jedem Ende
// des Dienstes ExecStopPost=fw-alarm report-failure und setzt dabei
// SERVICE_RESULT. Endete er nicht sauber, geht EINE Bark-Anfrage an den
// Status-Empfänger – höchstens eine je 30 min (Merker crash-reported neben
// dem Steuer-Socket, also in /run/fw-alarm: übersteht Neustarts des
// Dienstes und hängt nicht am Datenordner; lässt er sich dort nicht
// schreiben, im Datenordner). Ohne schreibbaren Merker wird NICHT gemeldet:
// Unter Restart=always brächte sonst jeder Absturz einer Schleife eine
// Meldung. Bewusst außerhalb der
// einstellbaren Meldungen: Es braucht weder den Server noch den Datenordner,
// nur die Konfiguration (notfalls die Kopie der letzten gültigen).

const (
	crashTitle    = "Dashboard-Dienst abgestuerzt"
	crashBody     = "systemd startet ihn neu. Nachsehen: journalctl -u fw-alarm -n 50"
	crashMarker   = "crash-reported"
	crashQuiet    = 30 * time.Minute // höchstens eine Meldung je 30 min
	crashSendWait = 5 * time.Second  // der Neustart wartet darauf
)

// RunReportFailure ist fw-alarm report-failure. getenv liefert die Umgebung
// (SERVICE_RESULT; os.Getenv). Rückgabe 0: nichts zu tun, schon gemeldet oder
// Bark hat angenommen; 1: keine brauchbare Konfiguration, an keinem der
// beiden Orte ein schreibbarer Merker (dann wird gar nicht gemeldet) oder
// die Meldung ging nicht hinaus (dann bleibt kein junger Merker – der
// nächste Absturz versucht es wieder).
//
// Nur als Dienst-Benutzer unter systemd (Prüfung B-02): Als root abgelehnt –
// der Merker liegt in einem Ordner, in den der Dienst-Benutzer schreibt, und
// root legte über einen Verweis dort beliebige Dateien an. Ohne
// SERVICE_RESULT (von Hand gestartet, nicht von systemd) wird nichts
// gemeldet. Beides Rückgabe 1.
func RunReportFailure(configPath, lastGoodPath string, getenv func(string) string, stdout, stderr io.Writer) int {
	if geteuid() == 0 {
		fmt.Fprintln(stderr, "Fehler: report-failure läuft nicht als root – nur als Dienst-Benutzer unter systemd "+
			"(ExecStopPost von fw-alarm.service). Nichts gemeldet.")
		return 1
	}
	result := getenv("SERVICE_RESULT")
	switch result {
	case "success":
		fmt.Fprintln(stdout, "Dienst sauber beendet – keine Meldung.")
		return 0
	case "":
		fmt.Fprintln(stderr, "Fehler: SERVICE_RESULT fehlt – report-failure ist für systemd (ExecStopPost von "+
			"fw-alarm.service), nicht für den Aufruf von Hand. Nichts gemeldet.")
		return 1
	}
	now := time.Now()
	cfg, err := config.LoadAt(configPath, now)
	if err != nil {
		copyCfg, cerr := config.LoadAt(lastGoodPath, now)
		if cerr != nil {
			fmt.Fprintf(stderr, "Fehler: keine Meldung – %s nicht ladbar (%v), die Kopie %s auch nicht (%v)\n",
				configPath, err, lastGoodPath, cerr)
			return 1
		}
		fmt.Fprintf(stderr, "Hinweis: %s nicht ladbar (%v) – es gilt die Kopie %s\n", configPath, err, lastGoodPath)
		cfg = copyCfg
	}
	if cfg.BarkKeyStatus == "" {
		fmt.Fprintln(stdout, "Kein bark_key_status eingetragen – keine Meldung.")
		return 0
	}
	places := markerPlaces(cfg.ControlSocket, cfg.StateDir, geteuid())
	for _, marker := range places {
		info, err := os.Lstat(marker)
		if err == nil && !info.Mode().IsRegular() {
			fmt.Fprintf(stderr, "Hinweis: an der Stelle des Merkers %s liegt keine gewöhnliche Datei – übergangen\n", marker)
			continue
		}
		if err == nil {
			// Ein Merker aus der Zukunft (die Uhr sprang zurück) gilt nur bis
			// 30 min voraus als jung – sonst schwiege die Meldung tagelang.
			if age := now.Sub(info.ModTime()); age < crashQuiet && age > -crashQuiet {
				fmt.Fprintf(stdout, "Absturz (%s) – schon vor %s gemeldet, keine weitere Meldung.\n", result, age.Round(time.Second))
				return 0
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(stderr, "Hinweis: Merker %s nicht lesbar: %v\n", marker, err)
		}
	}
	// Erst den Ort des Merkers sichern, dann melden.
	marker, undo, err := claimMarker(places)
	if err != nil {
		dirs := make([]string, len(places))
		for i, p := range places {
			dirs[i] = filepath.Dir(p)
		}
		fmt.Fprintf(stderr, "Fehler: keine Meldung – der Merker %s lässt sich nicht schreiben (%s; den Datenordner nur als "+
			"dessen Besitzer) – ohne ihn käme bei jedem Neustart eine Meldung: %v\n",
			crashMarker, strings.Join(dirs, ", "), err)
		return 1
	}

	log := slog.New(slog.NewTextHandler(stderr, nil))
	get := func() *config.Config { return cfg }
	ctx, cancel := context.WithTimeout(context.Background(), crashSendWait)
	defer cancel()
	fields := map[string]string{
		"title": crashTitle,
		"body":  textde.Stamp(now, cfg.Location()) + crashBody,
		"level": "active",
	}
	res := bark.New(get, clock.Real(), log).PostMany(ctx, []bark.Job{{Key: cfg.BarkKeyStatus, Fields: fields}}, 1)
	if len(res) != 1 || !res[0].OK {
		r := bark.Result{Err: "keine Antwort"}
		if len(res) == 1 {
			r = res[0]
		}
		fmt.Fprintf(stderr, "Fehler: Meldung nach dem Absturz nicht angenommen (HTTP %d %s)\n", r.HTTP, r.Err)
		undo() // kein Merker: der nächste Absturz versucht es wieder
		return 1
	}
	if err := touch(marker, now); err != nil {
		// Eben noch schreibbar (claimMarker) – geschieht es doch, meldet der
		// nächste Absturz erneut.
		fmt.Fprintf(stderr, "Hinweis: Merker %s nicht geschrieben: %v\n", marker, err)
	}
	fmt.Fprintf(stdout, "Absturz (%s) an den Status-Empfänger gemeldet.\n", result)
	return 0
}

// geteuid: os.Geteuid (Variable nur für die Tests).
var geteuid = os.Geteuid

// claimMarker wählt den ersten Ort, an dem sich der Merker schreiben lässt:
// Ein vorhandener (alter) Merker wird zum Schreiben geöffnet, sonst wird er
// mit einer Zeit weit in der Vergangenheit angelegt (er gilt so nicht als
// jung). Nur eine gewöhnliche Datei ist ein Merker; einem Verweis an seiner
// Stelle wird nie gefolgt (markerNoFollow, Prüfung B-02). undo entfernt
// einen eben angelegten wieder (gescheiterte Meldung).
func claimMarker(places []string) (marker string, undo func(), err error) {
	var errs []error
	for _, p := range places {
		if info, lerr := os.Lstat(p); lerr == nil && !info.Mode().IsRegular() {
			errs = append(errs, fmt.Errorf("%s ist keine gewöhnliche Datei", p))
			continue
		}
		f, oerr := os.OpenFile(p, os.O_WRONLY|markerNoFollow, 0)
		if oerr == nil {
			if cerr := f.Close(); cerr != nil {
				errs = append(errs, cerr)
				continue
			}
			return p, func() {}, nil
		}
		if !errors.Is(oerr, fs.ErrNotExist) {
			errs = append(errs, oerr)
			continue
		}
		if cerr := touch(p, time.Unix(0, 0)); cerr != nil {
			errs = append(errs, cerr)
			_ = os.Remove(p) // falls halb angelegt; fehlt er, ist es gut so
			continue
		}
		// Scheitert das Entfernen, bleibt ein alter Merker: Er hält nichts zurück.
		return p, func() { _ = os.Remove(p) }, nil
	}
	return "", nil, errors.Join(errs...)
}

// touch legt den Merker an bzw. setzt seine Zeit auf now – nie über einen
// Verweis (markerNoFollow, setMarkerTime).
func touch(path string, now time.Time) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|markerNoFollow, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return setMarkerTime(path, now)
}
