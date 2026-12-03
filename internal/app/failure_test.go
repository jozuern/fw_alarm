package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"fwalarm/internal/config"
)

// stampRE: der Zeitstempel vor einer Meldung.
var stampRE = regexp.MustCompile(`^\[\d{2}\.\d{2}\.\d{4} \d{2}:\d{2}\] `)

// fw-alarm report-failure (ExecStopPost): Endete der Dienst nicht sauber,
// genau EINE Bark-Anfrage an den Status-Key – höchstens eine pro 30 min,
// auch ohne Server und mit kaputter config.toml (dann die Kopie).
func TestReportFailure(t *testing.T) {
	const statusKey = "erfundenerStatusKey1"
	var mu sync.Mutex
	var got []map[string]string
	var paths []string
	bark := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		m := map[string]string{}
		for k, v := range r.PostForm {
			m[k] = v[0]
		}
		mu.Lock()
		got = append(got, m)
		paths = append(paths, r.URL.Path)
		mu.Unlock()
	}))
	t.Cleanup(bark.Close)
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(got) }

	b := newBench(t)
	runDir := filepath.Join(b.dir, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	set := func(c *config.Config) {
		c.BarkHost = bark.URL
		c.BarkKeyStatus = statusKey
		c.ControlSocket = filepath.Join(runDir, "control.sock")
	}
	b.writeConfig(set)
	marker := filepath.Join(runDir, "crash-reported")
	report := func(result string) (int, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		env := func(name string) string {
			if name == "SERVICE_RESULT" {
				return result
			}
			return ""
		}
		code := RunReportFailure(b.config, b.lastGood, env, &out, &errOut)
		return code, out.String() + errOut.String()
	}

	if code, out := report("success"); code != 0 || count() != 0 {
		t.Fatalf("sauberes Ende: %d %q, %d Anfragen", code, out, count())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("Merker nach sauberem Ende")
	}

	code, out := report("exit-code")
	if code != 0 || count() != 1 {
		t.Fatalf("Absturz: %d %q, %d Anfragen", code, out, count())
	}
	m := got[0]
	if paths[0] != "/"+statusKey || m["title"] != "Dashboard-Dienst abgestuerzt" || m["level"] != "active" ||
		!strings.HasSuffix(m["body"], "] systemd startet ihn neu. Nachsehen: journalctl -u fw-alarm -n 50") ||
		!stampRE.MatchString(m["body"]) || len(m) != 3 {
		t.Errorf("Meldung %s %v", paths[0], m)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("Merker fehlt: %v", err)
	}

	// Ein zweiter Absturz innerhalb von 30 min: nichts.
	if code, out := report("watchdog"); code != 0 || count() != 1 {
		t.Fatalf("zweiter Absturz: %d %q, %d Anfragen", code, out, count())
	}
	// Der Merker ist 31 min alt: wieder eine Meldung.
	old := time.Now().Add(-31 * time.Minute)
	if err := os.Chtimes(marker, old, old); err != nil {
		t.Fatal(err)
	}
	if code, out := report("signal"); code != 0 || count() != 2 {
		t.Fatalf("nach 31 min: %d %q, %d Anfragen", code, out, count())
	}

	// config.toml kaputt, die Kopie gültig: trotzdem gemeldet.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(b.lastGood), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b.lastGood, b.configText(set), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b.config, []byte("farbe = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := report("exit-code"); code != 0 || count() != 3 {
		t.Fatalf("mit der Kopie: %d %q, %d Anfragen", code, out, count())
	}

	// Ohne jede brauchbare Konfiguration: Fehler, keine Anfrage.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b.lastGood); err != nil {
		t.Fatal(err)
	}
	if code, out := report("exit-code"); code != 1 || count() != 3 || !strings.Contains(out, "Fehler: ") {
		t.Fatalf("ohne Konfiguration: %d %q, %d Anfragen", code, out, count())
	}

	// Bark nimmt nicht an: Rückgabe 1, kein Merker (der nächste Absturz versucht es wieder).
	b.writeConfig(func(c *config.Config) { set(c); c.BarkHost = "http://127.0.0.1:1" })
	if code, out := report("exit-code"); code != 1 || !strings.Contains(out, "Fehler: ") {
		t.Fatalf("Bark nicht erreichbar: %d %q", code, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("Merker trotz gescheiterter Meldung")
	}
}

// Lässt sich der Merker neben dem Steuer-Socket nicht schreiben, liegt er im
// Datenordner – sonst brächte unter Restart=always jeder Absturz eine
// Meldung. Geht beides nicht, wird gar nicht gemeldet (Rückgabe 1).
func TestReportFailureMarkerFallback(t *testing.T) {
	const statusKey = "erfundenerStatusKey1"
	var mu sync.Mutex
	sent := 0
	bark := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent++
		mu.Unlock()
	}))
	t.Cleanup(bark.Close)
	count := func() int { mu.Lock(); defer mu.Unlock(); return sent }

	b := newBench(t)
	if err := os.MkdirAll(b.state, 0o700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(b.dir, "fehlt") // kein Ordner: dort lässt sich nichts anlegen
	b.writeConfig(func(c *config.Config) {
		c.BarkHost, c.BarkKeyStatus = bark.URL, statusKey
		c.ControlSocket = filepath.Join(missing, "control.sock")
	})
	report := func() (int, string) {
		var out, errOut bytes.Buffer
		code := RunReportFailure(b.config, b.lastGood, func(string) string { return "exit-code" }, &out, &errOut)
		return code, out.String() + errOut.String()
	}
	if code, out := report(); code != 0 || count() != 1 {
		t.Fatalf("erster Absturz: %d %q, %d Anfragen", code, out, count())
	}
	if _, err := os.Stat(filepath.Join(b.state, "crash-reported")); err != nil {
		t.Fatalf("Merker nicht im Datenordner: %v", err)
	}
	for i := range 3 {
		if code, out := report(); code != 0 || count() != 1 {
			t.Fatalf("Absturz %d danach: %d %q, %d Anfragen", i+2, code, out, count())
		}
	}

	// Weder neben dem Socket noch im Datenordner schreibbar: keine Meldung.
	b.writeConfig(func(c *config.Config) {
		c.BarkHost, c.BarkKeyStatus = bark.URL, statusKey
		c.ControlSocket = filepath.Join(missing, "control.sock")
		c.StateDir = filepath.Join(missing, "state")
	})
	for range 2 {
		code, out := report()
		if code != 1 || count() != 1 || !strings.Contains(out, "crash-reported") {
			t.Fatalf("ohne Merker: %d %q, %d Anfragen", code, out, count())
		}
	}
}

// report-failure läuft nur als Dienst-Benutzer unter systemd (Prüfung
// B-02): Als root abgelehnt – root folgte sonst einem Verweis, den der
// Dienst-Benutzer an die Stelle des Merkers gelegt hat; ohne SERVICE_RESULT
// (von Hand gestartet, nicht von systemd) wird nichts gemeldet.
func TestReportFailureOnlyUnderSystemd(t *testing.T) {
	var mu sync.Mutex
	sent := 0
	bark := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent++
		mu.Unlock()
	}))
	t.Cleanup(bark.Close)
	b := newBench(t)
	runDir := filepath.Join(b.dir, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	b.writeConfig(func(c *config.Config) {
		c.BarkHost, c.BarkKeyStatus = bark.URL, "erfundenerStatusKey1"
		c.ControlSocket = filepath.Join(runDir, "control.sock")
	})
	report := func(result string) (int, string) {
		var out, errOut bytes.Buffer
		code := RunReportFailure(b.config, b.lastGood, func(name string) string {
			if name == "SERVICE_RESULT" {
				return result
			}
			return ""
		}, &out, &errOut)
		return code, out.String() + errOut.String()
	}

	old := geteuid
	geteuid = func() int { return 0 }
	code, out := report("exit-code")
	geteuid = old
	if code != 1 || !strings.Contains(out, "root") {
		t.Errorf("als root: %d %q", code, out)
	}
	code, out = report("")
	if code != 1 || !strings.Contains(out, "SERVICE_RESULT") {
		t.Errorf("ohne SERVICE_RESULT: %d %q", code, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if sent != 0 {
		t.Errorf("%d Meldungen", sent)
	}
	if _, err := os.Lstat(filepath.Join(runDir, "crash-reported")); err == nil {
		t.Error("Merker angelegt")
	}
}

// Liegt an der Stelle des Merkers ein Verweis (auch einer ins Leere), wird
// ihm nie gefolgt: kein Ziel angelegt, keine Zeit an einem Ziel gesetzt; der
// Merker liegt dann im Datenordner.
func TestReportFailureMarkerNoSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Verweise brauchen unter Windows Sonderrechte")
	}
	bark := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(bark.Close)
	b := newBench(t)
	if err := os.MkdirAll(b.state, 0o700); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(b.dir, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	b.writeConfig(func(c *config.Config) {
		c.BarkHost, c.BarkKeyStatus = bark.URL, "erfundenerStatusKey1"
		c.ControlSocket = filepath.Join(runDir, "control.sock")
	})
	marker := filepath.Join(runDir, "crash-reported")
	dangling := filepath.Join(b.dir, "nologin")
	existing := filepath.Join(b.dir, "vorhanden")
	if err := os.WriteFile(existing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(existing, past, past); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{dangling, existing} {
		_ = os.Remove(marker)
		_ = os.Remove(filepath.Join(b.state, "crash-reported"))
		if err := os.Symlink(target, marker); err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		code := RunReportFailure(b.config, b.lastGood, func(string) string { return "exit-code" }, &out, &errOut)
		if code != 0 {
			t.Errorf("%s: %d %q", target, code, out.String()+errOut.String())
		}
		if _, err := os.Lstat(dangling); err == nil {
			t.Fatal("dem Verweis gefolgt: Ziel angelegt")
		}
		if info, err := os.Stat(existing); err != nil || !info.ModTime().Equal(past) {
			t.Errorf("dem Verweis gefolgt: Zeit des Ziels geändert (%v)", err)
		}
		if info, err := os.Lstat(filepath.Join(b.state, "crash-reported")); err != nil || !info.Mode().IsRegular() {
			t.Errorf("%s: kein Merker im Datenordner: %v", target, err)
		}
	}
}
