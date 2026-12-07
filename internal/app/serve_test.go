package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fwalarm/internal/bg"
	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/control"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/store/storetest"
)

// syncBuffer: Puffer, den mehrere Goroutinen beschreiben dürfen.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// bench ist ein Server-Aufbau in einem Ordner mit kurzem Pfad (Unix-Sockets
// vertragen höchstens etwa 100 Bytes): config.toml, die Kopie, der
// Datenordner, Steuer-Socket und – wenn nicht anders gesetzt – ein
// Unix-Socket für HTTP.
type bench struct {
	t                                 *testing.T
	dir, config, lastGood, state, ctl string
	http                              string // Pfad des HTTP-Sockets ("" bei TCP)
}

func newBench(t *testing.T) *bench {
	t.Helper()
	dir, err := os.MkdirTemp("", "fwa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	b := &bench{t: t, dir: dir, config: filepath.Join(dir, "config.toml"),
		state: filepath.Join(dir, "state"), ctl: filepath.Join(dir, "c.sock"), http: filepath.Join(dir, "h.sock")}
	b.lastGood = filepath.Join(b.state, config.LastGoodName)
	b.writeConfig(nil)
	return b
}

// configText baut eine gültige Konfiguration; set ändert sie. bark_host ist
// leer – kein Test erreicht je einen echten Bark-Server.
func (b *bench) configText(set func(c *config.Config)) []byte {
	b.t.Helper()
	c, err := config.ParseAt([]byte("send_guard_keys = []"), time.Now()) // ein Wert, alle Standards
	if err != nil {
		b.t.Fatal(err)
	}
	c.BarkHost = ""
	c.StateDir = b.state
	c.Listen = "unix:" + b.http
	c.ProxyClientIPHeader = "CF-Connecting-IP" // ein Unix-Socket braucht sie
	c.ControlSocket = b.ctl
	c.CheckIntervalSeconds = 0
	if set != nil {
		set(c)
	}
	return config.Write(c)
}

func (b *bench) writeConfig(set func(c *config.Config)) {
	b.t.Helper()
	if err := os.WriteFile(b.config, b.configText(set), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

// start lässt Serve laufen, bis der Steuer-Zugang antwortet. Das Ergebnis
// von Serve kommt auf done; am Ende des Tests wird es beendet.
func (b *bench) start() (done <-chan error, logs *syncBuffer) {
	b.t.Helper()
	logs = &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan error, 1)
	go func() {
		ch <- Serve(ctx, ServeOptions{ConfigPath: b.config, LastGoodPath: b.lastGood, Version: "test-1",
			Log: slog.New(slog.NewTextHandler(logs, nil))})
	}()
	ended := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		ended <- <-ch
		close(finished)
	}()
	b.t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(30 * time.Second):
			b.t.Error("Serve endet nicht")
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case <-finished:
			b.t.Fatalf("Serve endete beim Start: %v\n%s", <-ended, logs)
		default:
		}
		if _, _, err := control.Call(b.ctl, "health", time.Second); err == nil {
			return ended, logs
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("Server antwortet nicht\n%s", logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// run ruft einen der Client-Befehle wie die Befehlszeile.
func (b *bench) run(cmd string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = RunControl(cmd, b.config, b.lastGood, &out, &errOut)
	return code, out.String(), errOut.String()
}

func (b *bench) httpClient() *http.Client {
	sock := b.http
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
		DisableKeepAlives: true,
	}}
}

func get(t *testing.T, client *http.Client, url string) (int, http.Header, string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(body)
}

func waitEnded(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(15 * time.Second):
		t.Fatal("Serve endet nicht")
		return nil
	}
}

func gone(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s liegt nach dem Ende noch da (%v)", p, err)
		}
	}
}

func TestServeStartAndStop(t *testing.T) {
	b := newBench(t)
	for round := range 2 { // ein zweiter Start nach dem Beenden geht ebenso
		done, logs := b.start()

		status, header, body := get(t, b.httpClient(), "http://fw-alarm/manifest.json")
		if status != 200 || header.Get("Content-Type") != "application/json" || !strings.Contains(body, "{") {
			t.Fatalf("Runde %d: GET /manifest.json: %d %q", round, status, header.Get("Content-Type"))
		}
		if status, _, body := get(t, b.httpClient(), "http://fw-alarm/api/health.php"); status != 404 || body != "" {
			t.Errorf("GET /api/health.php: %d %q", status, body)
		}

		code, out, errOut := b.run("health")
		// Der erste Start auf leerem Datenordner sagt es; der zweite nicht mehr.
		fresh := ""
		if round == 0 {
			fresh = "hint=Gestartet mit leerem Datenordner " + b.state + " (keine Empfänger, kein Verlauf) – " +
				"bei der ersten Einrichtung richtig; sonst zeigt state_dir auf den falschen Ordner oder die Daten gingen verloren: " +
				"Sicherung zurückspielen (server/README.md)\n"
		}
		want := "running=1\nversion=test-1\nstate=normal\nsave_ok=1\nconfig_ok=1\n" +
			// Ohne Empfänger und ohne Not-Liste: ein Alarm erreichte niemanden.
			"alarm_mode=live\nalarm_source=config\nalarm_targets=0\nsend_guard=aus\n" +
			// Keine Passkeys, public_base_url leer: Anmelden mit Passkey ist aus.
			"passkeys=0\npasskey_rp=aus\n" +
			"hint=Ein Alarm erreichte gerade niemanden – keine gültigen Empfänger und keine Not-Liste der Konfiguration (bark_keys_alarm)\n" +
			fresh +
			"hint=check_interval_seconds = 0 – keine selbsttätigen Prüf-Läufe: der Server meldet weder eine stumme Box noch andere Störungen\n"
		if code != 0 || out != want || errOut != "" {
			t.Errorf("health: %d\n%s%s", code, out, errOut)
		}
		// Ein voller Lauf ohne Status-Key: Die Abschnitte prüfen nichts, nur
		// die Aufräumarbeiten laufen (wie PHP: DISABLED).
		wantCheck := "DISABLED (bark_key_status fehlt in config.toml; Stumm-Ablauf lief trotzdem)\n"
		if code, out, errOut := b.run("check"); code != 0 || out != wantCheck || errOut != "" {
			t.Errorf("check: %d %q %q", code, out, errOut)
		}
		if !strings.Contains(logs.String(), "msg=Prüf-Lauf") {
			t.Errorf("die Zeile des Laufs steht nicht im Journal:\n%s", logs)
		}
		if code, out, errOut := b.run("flush"); code != 0 || out != "Alles gesichert.\n" {
			t.Errorf("flush: %d %q %q", code, out, errOut)
		}
		if code, out, errOut := b.run("reload"); code != 0 || out != "Konfiguration neu geladen.\n" {
			t.Errorf("reload: %d %q %q", code, out, errOut)
		}

		// Die Kopie der geltenden Fassung liegt im Datenordner.
		data, err := os.ReadFile(b.lastGood)
		if err != nil || !bytes.Equal(data, b.configText(nil)) {
			t.Errorf("Kopie: %v", err)
		}
		if info, err := os.Stat(b.lastGood); err == nil && runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("Rechte der Kopie %v", info.Mode().Perm())
		}

		code, out, errOut = b.run("stop")
		if code != 0 || out != "Server wird beendet.\n" {
			t.Fatalf("stop: %d %q %q", code, out, errOut)
		}
		// stop kehrt erst zurück, wenn der Server fort ist.
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Serve läuft nach stop weiter")
		}
		gone(t, b.ctl, b.http)
		if !strings.Contains(logs.String(), "Server beendet") {
			t.Errorf("Journal ohne Ende:\n%s", logs)
		}
	}
	// Die Sperre ist frei: Ein anderer darf den Datenordner jetzt öffnen.
	st, _, err := store.Open(b.state, store.OSFS(), clock.Real(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Datenordner nach dem Ende noch gesperrt: %v", err)
	}
	if err := st.Close(context.Background()); err != nil {
		t.Error(err)
	}
}

func TestServeSecondInstanceAborts(t *testing.T) {
	first := newBench(t)
	done, _ := first.start()

	second := newBench(t)
	second.writeConfig(func(c *config.Config) { c.StateDir = first.state })
	var logs syncBuffer
	err := Serve(context.Background(), ServeOptions{ConfigPath: second.config, LastGoodPath: second.lastGood,
		Version: "test-2", Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err == nil || !strings.Contains(err.Error(), "ein anderes fw-alarm arbeitet schon in diesem Datenordner") {
		t.Fatalf("zweiter Start: %v", err)
	}
	gone(t, second.ctl, second.http)
	if code, out, _ := first.run("health"); code != 0 || !strings.HasPrefix(out, "running=1\n") {
		t.Errorf("der erste Server leidet: %d %q", code, out)
	}
	if code, _, _ := first.run("stop"); code != 0 {
		t.Fatal("stop")
	}
	if err := waitEnded(t, done); err != nil {
		t.Error(err)
	}
}

// TCP auf 127.0.0.1 mit freiem Port; die Adresse steht im Journal. Beendet
// wird über den Kontext (wie ein Signal).
func TestServeTCP(t *testing.T) {
	b := newBench(t)
	b.writeConfig(func(c *config.Config) { c.Listen = "127.0.0.1:0" })
	b.http = ""
	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, ServeOptions{ConfigPath: b.config, LastGoodPath: b.lastGood, Version: "tcp",
			Log: slog.New(slog.NewTextHandler(logs, nil))})
	}()
	addrRe := regexp.MustCompile(`adresse=(127\.0\.0\.1:\d+)`)
	var addr string
	deadline := time.Now().Add(10 * time.Second)
	for addr == "" {
		if m := addrRe.FindStringSubmatch(logs.String()); m != nil {
			addr = m[1]
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("keine Adresse im Journal:\n%s", logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	status, _, _ := get(t, &http.Client{}, "http://"+addr+"/manifest.json")
	if status != 200 {
		t.Errorf("GET /manifest.json über TCP: %d", status)
	}
	cancel()
	if err := waitEnded(t, done); err != nil {
		t.Errorf("Serve nach dem Signal: %v", err)
	}
	gone(t, b.ctl)
	if _, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		t.Error("der Port ist nach dem Ende noch offen")
	}
}

func TestServeStartsFromCopy(t *testing.T) {
	b := newBench(t)
	// Ein erster Lauf legt die Kopie an.
	done, _ := b.start()
	if code, _, _ := b.run("stop"); code != 0 {
		t.Fatal("stop")
	}
	if err := waitEnded(t, done); err != nil {
		t.Fatal(err)
	}

	secret := "$2y$10$geheimgeheimgeheimgeheimgeheimgeheimgeheimgeheimgeheim"
	if err := os.WriteFile(b.config, []byte("dashboard_password_hash = \""+secret+"\"\nfarbe = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	done, _ = b.start()
	code, out, errOut := b.run("health")
	if code != 1 || !strings.Contains(out, "config_ok=0\n") || !strings.Contains(out, "save_ok=1\n") ||
		!strings.Contains(out, "farbe") || !strings.Contains(out, "hint=gestartet mit der Kopie") {
		t.Errorf("health mit der Kopie: %d\n%s", code, out)
	}
	if strings.Contains(out+errOut, "geheim") {
		t.Errorf("Ausgabe enthält ein Geheimnis:\n%s%s", out, errOut)
	}
	if !strings.Contains(errOut, "Kopie") {
		t.Errorf("kein Hinweis, dass der Steuer-Zugang aus der Kopie stammt: %q", errOut)
	}
	if code, _, errOut := b.run("reload"); code != 1 || !strings.Contains(errOut, "farbe") {
		t.Errorf("reload der fehlerhaften Datei: %d %q", code, errOut)
	}

	b.writeConfig(nil)
	if code, out, errOut := b.run("reload"); code != 0 {
		t.Errorf("reload der reparierten Datei: %d %q %q", code, out, errOut)
	}
	if code, out, _ := b.run("health"); code != 0 || !strings.Contains(out, "config_ok=1\n") {
		t.Errorf("health nach der Reparatur: %d\n%s", code, out)
	}
	if code, _, _ := b.run("stop"); code != 0 {
		t.Fatal("stop")
	}
	if err := waitEnded(t, done); err != nil {
		t.Error(err)
	}

	// Weder Datei noch Kopie: kein Start.
	if err := os.WriteFile(b.config, []byte("farbe = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b.lastGood); err != nil {
		t.Fatal(err)
	}
	err := Serve(context.Background(), ServeOptions{ConfigPath: b.config, LastGoodPath: b.lastGood, Version: "x",
		Log: slog.New(slog.DiscardHandler)})
	if err == nil || !strings.Contains(err.Error(), "farbe") {
		t.Errorf("Start ohne brauchbare Konfiguration: %v", err)
	}
	gone(t, b.ctl, b.http)
}

func TestControlCommandsWithoutServer(t *testing.T) {
	b := newBench(t)
	code, out, errOut := b.run("health")
	if code != 1 || out != "running=0\n" || !strings.HasPrefix(errOut, "Fehler: ") {
		t.Errorf("health: %d %q %q", code, out, errOut)
	}
	for _, cmd := range []string{"check", "flush", "reload", "stop"} {
		if code, out, errOut := b.run(cmd); code != 1 || out != "" || !strings.HasPrefix(errOut, "Fehler: ") {
			t.Errorf("%s: %d %q %q", cmd, code, out, errOut)
		}
	}
}

// Nach einem harten Abbruch liegen beide Sockets noch da – der nächste
// Start ersetzt sie.
func TestServeStaleSockets(t *testing.T) {
	b := newBench(t)
	for _, p := range []string{b.ctl, b.http} {
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
	}
	done, _ := b.start()
	if status, _, _ := get(t, b.httpClient(), "http://fw-alarm/manifest.json"); status != 200 {
		t.Errorf("GET über den ersetzten Socket: %d", status)
	}
	if code, _, _ := b.run("stop"); code != 0 {
		t.Fatal("stop")
	}
	if err := waitEnded(t, done); err != nil {
		t.Error(err)
	}
	gone(t, b.ctl, b.http)
}

// Scheitert das Lauschen auf listen, bleibt nichts zurück: kein
// Steuer-Socket, keine Sperre.
func TestServeListenFails(t *testing.T) {
	b := newBench(t)
	if err := os.WriteFile(b.http, []byte("keine Socket-Datei"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Serve(context.Background(), ServeOptions{ConfigPath: b.config, LastGoodPath: b.lastGood, Version: "x",
		Log: slog.New(slog.DiscardHandler)})
	if err == nil || !strings.Contains(err.Error(), "kein Socket") {
		t.Fatalf("Start mit belegtem listen: %v", err)
	}
	gone(t, b.ctl)
	if data, err := os.ReadFile(b.http); err != nil || string(data) != "keine Socket-Datei" {
		t.Errorf("die Datei unter listen wurde angefasst: %q %v", data, err)
	}
	st, _, err := store.Open(b.state, store.OSFS(), clock.Real(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Sperre nach dem gescheiterten Start: %v", err)
	}
	if err := st.Close(context.Background()); err != nil {
		t.Error(err)
	}
}

func TestDefaultLastGoodPath(t *testing.T) {
	t.Setenv("STATE_DIRECTORY", "")
	if got, want := DefaultLastGoodPath(), filepath.Join(config.DefaultStateDir, config.LastGoodName); got != want {
		t.Errorf("ohne STATE_DIRECTORY: %q, erwartet %q", got, want)
	}
	dir := filepath.Join(t.TempDir(), "zustand")
	t.Setenv("STATE_DIRECTORY", dir)
	if got, want := DefaultLastGoodPath(), filepath.Join(dir, config.LastGoodName); got != want {
		t.Errorf("mit STATE_DIRECTORY: %q, erwartet %q", got, want)
	}
	if runtime.GOOS != "windows" {
		// systemd trennt mehrere Ordner mit ":" – es gilt der erste.
		t.Setenv("STATE_DIRECTORY", "/var/lib/fw-alarm:/var/lib/anderes")
		if got := DefaultLastGoodPath(); got != "/var/lib/fw-alarm/"+config.LastGoodName {
			t.Errorf("mehrere Ordner: %q", got)
		}
	}
}

// Wird config.toml fehlerhaft, enden alle Sitzungen (Spec §6.8) – einmal je
// Wechsel: Wer sich danach mit den Passwörtern der letzten gültigen Fassung
// anmeldet, bleibt angemeldet, solange die Datei fehlerhaft bleibt. Eine neue
// gültige Fassung räumt sofort ab, was zu ihren Zugangsdaten nicht mehr passt
// (Spec §8), und lässt den Rest; ein Start mit fehlerhafter Datei beendet
// alles gleich.
func TestBrokenConfigEndsSessions(t *testing.T) {
	const (
		hashA = "$2y$04$r60I68m5mVq98EDvnpGXGeS1SZtBd2wWlr0dy0MuX73YPDZ27VzZy"
		hashB = "$2y$04$arQ57ZxGZu0qqkyhgNiBc.Ri6mtxzvUCvCwP8PvCH/TfBrFX9abKO"
	)
	account := func(hash string, more ...func(*config.Config)) func(*config.Config) {
		return func(c *config.Config) {
			c.DashboardUser, c.DashboardPasswordHash = "admin", hash
			for _, m := range more {
				m(c)
			}
		}
	}
	b := newBench(t)
	b.writeConfig(account(hashA))
	if err := os.MkdirAll(b.state, 0o700); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	clk := clock.NewFake(time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC))
	setup := func() (*core.Core, *config.Provider) {
		t.Helper()
		prov, err := config.NewProvider(b.config, b.lastGood, clk, log)
		if err != nil {
			t.Fatal(err)
		}
		st, _, err := store.Open(filepath.FromSlash("/daten"), storetest.New(), clk, log)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := st.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		c := &core.Core{Cfg: prov.Get, CfgOK: prov.OK, Store: st, Clock: clk, Bg: bg.New(log), Log: log}
		return c, prov
	}
	add := func(c *core.Core, key string) { // angemeldet mit der geltenden Fassung
		now := clk.Now().Unix()
		s := model.Session{User: "admin", Role: "admin", CSRF: "c", AuthStamp: c.Cfg().AuthStamp("admin"), CreatedAt: now, LastSeen: now}
		c.Store.UpdateSessions(func(d *model.Sessions) { d.Sessions[key] = s })
	}
	has := func(c *core.Core, keys ...string) bool {
		got := c.Store.Sessions().Sessions
		if len(got) != len(keys) {
			return false
		}
		for _, k := range keys {
			if _, ok := got[k]; !ok {
				return false
			}
		}
		return true
	}
	broken := func() {
		if err := os.WriteFile(b.config, []byte("farbe = 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	c, prov := setup()
	watchConfig(c, prov)
	add(c, "vorher")
	broken()
	if err := prov.Reload(); err == nil {
		t.Fatal("die fehlerhafte Datei wurde angenommen")
	}
	if !has(c) {
		t.Fatalf("nach dem Wechsel auf fehlerhaft: %v", c.Store.Sessions().Sessions)
	}
	add(c, "danach") // angemeldet mit der letzten gültigen Fassung
	if err := prov.Reload(); err == nil {
		t.Fatal("die fehlerhafte Datei wurde angenommen")
	}
	if !has(c, "danach") {
		t.Errorf("eine weitere Prüfung der noch fehlerhaften Datei beendet Sitzungen: %v", c.Store.Sessions().Sessions)
	}
	b.writeConfig(account(hashA, func(cfg *config.Config) { cfg.LoginMaxFailures = 5 }))
	if err := prov.Reload(); err != nil {
		t.Fatal(err)
	}
	if !has(c, "danach") {
		t.Errorf("eine neue gültige Fassung mit demselben Passwort beendet Sitzungen: %v", c.Store.Sessions().Sessions)
	}
	// Neues Passwort: Die Sitzung ist sofort fort, nicht erst bei ihrer
	// nächsten Anfrage (ein verlorenes Handy, das gerade nicht abfragt).
	b.writeConfig(account(hashB))
	if err := prov.Reload(); err != nil {
		t.Fatal(err)
	}
	if !has(c) {
		t.Errorf("nach dem Passwortwechsel: %v", c.Store.Sessions().Sessions)
	}
	add(c, "neues-passwort")
	broken()
	if err := prov.Reload(); err == nil {
		t.Fatal("die fehlerhafte Datei wurde angenommen")
	}
	if !has(c) {
		t.Errorf("beim zweiten Wechsel auf fehlerhaft: %v", c.Store.Sessions().Sessions)
	}

	// Start mit fehlerhafter Datei (aus der Kopie): alles gleich beendet.
	if err := os.WriteFile(b.lastGood, b.configText(account(hashA)), 0o600); err != nil {
		t.Fatal(err)
	}
	c, prov = setup()
	if prov.OK() {
		t.Fatal("Start ohne Fehler")
	}
	add(c, "aus-sessions.json")
	watchConfig(c, prov)
	if !has(c) {
		t.Errorf("Start mit fehlerhafter Datei: %v", c.Store.Sessions().Sessions)
	}
}

// Serve selbst hängt watchConfig ein: reload einer fehlerhaften Datei und
// ein Start mit fehlerhafter Datei beenden die Sitzungen aus sessions.json;
// ein Start mit gültiger Datei lässt sie.
func TestServeBrokenConfigEndsSessions(t *testing.T) {
	b := newBench(t)
	sessions := filepath.Join(b.state, "sessions.json")
	put := func() {
		t.Helper()
		if err := os.MkdirAll(b.state, 0o700); err != nil {
			t.Fatal(err)
		}
		doc := `{"schema":2,"sessions":{"` + strings.Repeat("ab", 32) + `":{"user":"admin","role":"admin","csrf":"c","auth_stamp":"s","created_at":1,"last_seen":2,"passkey_id":""}}}`
		if err := os.WriteFile(sessions, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		t.Helper()
		data, err := os.ReadFile(sessions)
		if err != nil {
			t.Fatal(err)
		}
		d, err := model.DecodeSessions(data)
		if err != nil {
			t.Fatal(err)
		}
		return len(d.Sessions)
	}
	stop := func(done <-chan error) {
		t.Helper()
		if code, _, errOut := b.run("stop"); code != 0 {
			t.Fatalf("stop: %q", errOut)
		}
		if err := waitEnded(t, done); err != nil {
			t.Fatal(err)
		}
	}

	put()
	done, _ := b.start()
	stop(done)
	if n := count(); n != 1 {
		t.Fatalf("Start mit gültiger Datei: %d Sitzungen, erwartet 1", n)
	}
	done, _ = b.start()
	if err := os.WriteFile(b.config, []byte("farbe = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := b.run("reload"); code != 1 {
		t.Fatalf("reload der fehlerhaften Datei: %d", code)
	}
	stop(done)
	if n := count(); n != 0 {
		t.Errorf("nach reload einer fehlerhaften Datei: %d Sitzungen", n)
	}
	put()
	done, _ = b.start() // aus der Kopie
	stop(done)
	if n := count(); n != 0 {
		t.Errorf("nach einem Start mit fehlerhafter Datei: %d Sitzungen", n)
	}
}

// Worauf der Server wartet, bis er sich beendet: Signal, fw-alarm stop – und
// das unerwartete Ende des HTTP-Servers oder des Steuer-Zugangs (einen
// Server, den niemand fragen oder beenden kann, gibt es nicht).
func TestWaitForStop(t *testing.T) {
	type result struct {
		err                error
		srvEnded, ctlEnded bool
	}
	run := func(name string, feed func(cancel context.CancelFunc, stop chan struct{}, srv, ctl chan error)) result {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := make(chan struct{})
		srv, ctl := make(chan error, 1), make(chan error, 1)
		got := make(chan result, 1)
		go func() {
			srvEnded, ctlEnded, err := waitForStop(ctx, stop, srv, ctl, slog.New(slog.DiscardHandler))
			got <- result{err, srvEnded, ctlEnded}
		}()
		feed(cancel, stop, srv, ctl)
		select {
		case r := <-got:
			return r
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: der Server merkt es nicht", name)
			return result{}
		}
	}
	if r := run("Signal", func(cancel context.CancelFunc, _ chan struct{}, _, _ chan error) { cancel() }); r.err != nil || r.srvEnded || r.ctlEnded {
		t.Errorf("Signal: %+v", r)
	}
	if r := run("stop", func(_ context.CancelFunc, stop chan struct{}, _, _ chan error) { close(stop) }); r.err != nil || r.srvEnded || r.ctlEnded {
		t.Errorf("stop: %+v", r)
	}
	if r := run("HTTP", func(_ context.CancelFunc, _ chan struct{}, srv, _ chan error) { srv <- errors.New("accept: kaputt") }); r.err == nil || !r.srvEnded || r.ctlEnded {
		t.Errorf("HTTP-Server endet: %+v", r)
	}
	for _, e := range []error{errors.New("accept: kaputt"), nil} {
		r := run("Steuer-Zugang", func(_ context.CancelFunc, _ chan struct{}, _, ctl chan error) { ctl <- e })
		if r.err == nil || r.srvEnded || !r.ctlEnded || !strings.Contains(r.err.Error(), "Steuer-Zugang") {
			t.Errorf("Steuer-Zugang endet (%v): %+v", e, r)
		}
	}
}

// Beenden und sofort wieder starten, auf demselben Datenordner und denselben
// Socket-Pfaden (wie der Prüfstand, hunderte Male je Datei): Ist fw-alarm
// stop zurück, fasst der alte Server keinen der Pfade mehr an – der
// Nachfolger bleibt über beide Sockets erreichbar, auch nachdem der alte
// ganz zu Ende ist.
func TestServeQuickRestart(t *testing.T) {
	b := newBench(t)
	done, _ := b.start()
	for round := range 50 {
		if code, _, errOut := b.run("stop"); code != 0 {
			t.Fatalf("Runde %d: stop: %d %q", round, code, errOut)
		}
		next, _ := b.start() // sofort, ohne auf das Ende des alten zu warten
		if err := waitEnded(t, done); err != nil {
			t.Fatalf("Runde %d: der alte Server: %v", round, err)
		}
		if code, out, errOut := b.run("health"); code != 0 {
			t.Fatalf("Runde %d: der Nachfolger ist über den Steuer-Socket nicht erreichbar: %d %q %q", round, code, out, errOut)
		}
		if status, _, _ := get(t, b.httpClient(), "http://fw-alarm/manifest.json"); status != 200 {
			t.Fatalf("Runde %d: der Nachfolger ist über listen nicht erreichbar: %d", round, status)
		}
		done = next
	}
	if code, _, _ := b.run("stop"); code != 0 {
		t.Fatal("letztes stop")
	}
	if err := waitEnded(t, done); err != nil {
		t.Error(err)
	}
	gone(t, b.ctl, b.http)
}

// brokenAccept ist eine Hülle um einen Lauscher, deren Annehmen nach break
// dauerhaft scheitert – wie ENOMEM oder ENOBUFS beim accept, was net/http
// nicht als vorübergehend ansieht.
type brokenAccept struct {
	net.Listener
	broken atomic.Bool
}

var errAcceptBroken = errors.New("accept: kein Speicher mehr (Probe)")

func (b *brokenAccept) Accept() (net.Conn, error) {
	c, err := b.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if b.broken.Load() {
		c.Close()
		return nil, errAcceptBroken
	}
	return c, nil
}

// unexpectedEnd: Der Lauscher which ("http" oder "control") hört mitten im
// Betrieb auf. Serve muss geordnet enden – mit einem Fehler, der den Grund
// nennt, freier Sperre und ohne Socket-Datei –, auch wenn danach noch ein
// stop oder ein Signal kommt.
func unexpectedEnd(t *testing.T, which, cause string) {
	b := newBench(t)
	wrapped := make(chan *brokenAccept, 1)
	logs := &syncBuffer{}
	opts := ServeOptions{ConfigPath: b.config, LastGoodPath: b.lastGood, Version: "test-ende",
		Log: slog.New(slog.NewTextHandler(logs, nil)),
		wrapListener: func(w string, ln net.Listener) net.Listener {
			if w != which {
				return ln
			}
			ba := &brokenAccept{Listener: ln}
			wrapped <- ba
			return ba
		}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, opts) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, _, err := control.Call(b.ctl, "health", time.Second); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Server antwortet nicht\n%s", logs)
		}
		time.Sleep(10 * time.Millisecond)
	}

	ba := <-wrapped
	ba.broken.Store(true)
	sock := b.http
	if which == "control" {
		sock = b.ctl
	}
	if conn, err := net.DialTimeout("unix", sock, time.Second); err == nil {
		conn.Close() // nur der Anstoß für das scheiternde Annehmen
	}

	// Ein stop und ein Signal, während der Server schon schließt, ändern
	// nichts und halten nichts auf.
	waitFor := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), cause) && time.Now().Before(waitFor) {
		time.Sleep(5 * time.Millisecond)
	}
	go b.run("stop")
	cancel()

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), cause) || !strings.Contains(err.Error(), "kein Speicher mehr") {
			t.Errorf("Serve: %v – erwartet einen Fehler mit %q", err, cause)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("Serve endet nicht, nachdem %s aufhörte\n%s", which, logs)
	}
	st, _, err := store.Open(b.state, store.OSFS(), clock.Real(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("Sperre nach dem Ende nicht frei: %v", err)
	}
	if err := st.Close(context.Background()); err != nil {
		t.Error(err)
	}
	gone(t, b.ctl, b.http)
}

func TestServeHTTPListenerEnds(t *testing.T) {
	unexpectedEnd(t, "http", "HTTP-Server unerwartet beendet")
}

func TestServeControlListenerEnds(t *testing.T) {
	unexpectedEnd(t, "control", "Steuer-Zugang unerwartet beendet")
}
