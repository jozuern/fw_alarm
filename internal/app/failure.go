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
// Dienstes und hängt nicht am Datenordner). Bewusst außerhalb der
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
// Bark hat angenommen; 1: keine brauchbare Konfiguration oder die Meldung
// ging nicht hinaus (dann bleibt der Merker unberührt – der nächste Absturz
// versucht es wieder).
func RunReportFailure(configPath, lastGoodPath string, getenv func(string) string, stdout, stderr io.Writer) int {
	result := getenv("SERVICE_RESULT")
	if result == "success" {
		fmt.Fprintln(stdout, "Dienst sauber beendet – keine Meldung.")
		return 0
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
	marker := filepath.Join(filepath.Dir(cfg.ControlSocket), crashMarker)
	if info, err := os.Stat(marker); err == nil {
		// Ein Merker aus der Zukunft (die Uhr sprang zurück) gilt nur bis
		// 30 min voraus als jung – sonst schwiege die Meldung tagelang.
		if age := now.Sub(info.ModTime()); age < crashQuiet && age > -crashQuiet {
			fmt.Fprintf(stdout, "Absturz (%s) – schon vor %s gemeldet, keine weitere Meldung.\n", result, age.Round(time.Second))
			return 0
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "Hinweis: Merker %s nicht lesbar: %v\n", marker, err)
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
		return 1
	}
	if err := touch(marker, now); err != nil {
		fmt.Fprintf(stderr, "Hinweis: Merker %s nicht geschrieben: %v\n", marker, err)
	}
	fmt.Fprintf(stdout, "Absturz (%s) an den Status-Empfänger gemeldet.\n", result)
	return 0
}

// touch legt den Merker an bzw. setzt seine Zeit auf now.
func touch(path string, now time.Time) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chtimes(path, now, now)
}
