package app

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"fwalarm/internal/clock"
)

// systemd-Watchdog (Spec §6.7.2): Alle 30 s ruft der Server die eigene
// Adresse aus listen auf – GET /index.php, eine Anfrage wie von außen,
// höchstens 5 s – unabhängig vom Prüf-Lauf und von Bark (ein langsamer
// Bark-Versand sieht so nie wie ein Hänger aus). Nur wenn sie antwortet,
// meldet er WATCHDOG=1; bleibt das WatchdogSec (180 s) aus, beendet systemd
// den hängenden Prozess und startet ihn neu.

const (
	probeEvery = 30 * time.Second
	probeLimit = 5 * time.Second
	// probeBody: so viel der Antwort wird höchstens gelesen (die
	// Anmeldeseite ist klein; mehr braucht der Beweis nicht).
	probeBody = 1 << 20
)

// probe fragt die eigene Adresse.
type probe struct {
	client *http.Client
	url    string
	token  string
}

// newProbe baut die Probe für listen: "unix:<Pfad>" über den Socket,
// sonst "host:port" über TCP – ein Lauschen auf allen Adressen (leer,
// 0.0.0.0, ::) über die Loopback-Adresse. token kommt in probeHeader (das
// Zugriffsprotokoll lässt die Probe daran aus).
func newProbe(listen, token string) *probe {
	tr := &http.Transport{DisableKeepAlives: true, Proxy: nil}
	target := "http://fw-alarm"
	if path, ok := strings.CutPrefix(listen, "unix:"); ok {
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}
	} else {
		host, port, err := net.SplitHostPort(listen)
		if err != nil {
			host, port = listen, ""
		}
		switch host {
		case "", "0.0.0.0":
			host = "127.0.0.1"
		case "::":
			host = "::1"
		}
		target = "http://" + net.JoinHostPort(host, port)
	}
	return &probe{client: &http.Client{Transport: tr, Timeout: probeLimit,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		url: target + "/index.php", token: token}
}

// ok: Antwortet der Server innerhalb von 5 s mit einem Status unter 500
// (vollständig gelesen)?
func (p *probe) ok(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, probeLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return false
	}
	req.Header.Set(probeHeader, p.token)
	req.Header.Set("User-Agent", "fw-alarm-watchdog")
	resp, err := p.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, probeBody)); err != nil {
		return false
	}
	return resp.StatusCode < 500
}

// runWatchdog: alle probeEvery (auf clk) check; nur wenn es antwortet,
// send("WATCHDOG=1"). Bis ctx endet.
func runWatchdog(ctx context.Context, clk clock.Clock, log *slog.Logger, check func(context.Context) bool, send func(string) error) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-clk.After(probeEvery):
		}
		if !check(ctx) {
			log.Warn("Selbst-Probe ohne Antwort – kein Lebenszeichen an systemd", "frist", probeLimit)
			continue
		}
		if err := send("WATCHDOG=1"); err != nil {
			log.Warn("Lebenszeichen an systemd nicht gesendet", "err", err)
		}
	}
}
