package app

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

func runStateBump(b *bench) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = RunStateBump(b.config, &out, &errOut)
	return code, out.String(), errOut.String()
}

// fw-alarm state-bump: +1000 auf Listen-Version, id-Zähler und
// Befehlsnummer, ein offener Befehl wird abgebrochen; der nächste Start
// meldet den Rücksprung (Hinweis in health, state_rewound im Verlauf). Läuft
// ein Server auf dem Datenordner oder lässt sich die Sperre nicht anlegen,
// ändert es nichts (Rückgabe 1).
func TestStateBump(t *testing.T) {
	const statusKey = "erfundenerStatusKey1"
	var mu sync.Mutex
	var msgs []string // Pfad, Titel und Text jeder Meldung an Bark
	barkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		msgs = append(msgs, r.URL.Path+" | "+r.PostForm.Get("title")+" | "+r.PostForm.Get("body"))
		mu.Unlock()
	}))
	t.Cleanup(barkSrv.Close)
	b := newBench(t)
	b.writeConfig(func(c *config.Config) { c.BarkHost, c.BarkKeyStatus = barkSrv.URL, statusKey })
	var cmdID int
	seed(t, b.state, func(d *model.State) {
		threeRecipients(d)
		c, msg := d.Enqueue(model.CommandTest, "admin", time.Now(), 60)
		if msg != "" {
			t.Fatal(msg)
		}
		cmdID = c.ID
	})
	before, err := store.CheckState(b.state, store.OSFS())
	if err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runStateBump(b)
	if code != 0 || errOut != "" {
		t.Fatalf("state-bump: %d %q %q", code, out, errOut)
	}
	after, err := store.CheckState(b.state, store.OSFS())
	if err != nil {
		t.Fatal(err)
	}
	if after.KeysVersion != before.KeysVersion+1000 || after.NextID != before.NextID+1000 ||
		after.Commands.NextID != before.Commands.NextID+1000 {
		t.Errorf("Nummern: Version %d→%d, id %d→%d, Befehl %d→%d", before.KeysVersion, after.KeysVersion,
			before.NextID, after.NextID, before.Commands.NextID, after.Commands.NextID)
	}
	if c := after.Commands.Current; c == nil || c.ID != cmdID || c.State != model.CommandCancelled {
		t.Errorf("offener Befehl: %+v", c)
	}
	for _, want := range []string{
		"Listen-Version 7 → 1007",
		"Empfänger-id " + strconv.Itoa(before.NextID) + " → " + strconv.Itoa(after.NextID),
		"Befehlsnummer " + strconv.Itoa(before.Commands.NextID) + " → " + strconv.Itoa(after.Commands.NextID),
		"Befehl " + strconv.Itoa(cmdID) + " (TEST) abgebrochen",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Ausgabe ohne %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{keyAnna, tokenAnna} {
		if strings.Contains(out, secret) {
			t.Errorf("Ausgabe nennt %q", secret)
		}
	}

	// Der nächste Start: health nennt den Rücksprung, der Verlauf hat ihn,
	// und der Admin bekommt genau eine Meldung mit dem Text zur
	// zurückgespielten Sicherung.
	done, logs := b.start()
	if _, out, _ := b.run("health"); !strings.Contains(out, "hint=Gestartet nach fw-alarm state-bump") {
		t.Errorf("health nach state-bump:\n%s", out)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := len(msgs)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // Zeit für eine Meldung zu viel
	mu.Lock()
	got := slices.Clone(msgs)
	mu.Unlock()
	if len(got) != 1 || !strings.HasPrefix(got[0], "/"+statusKey+" | Dashboard: Stand zurueckgesetzt | [") ||
		!strings.Contains(got[0], "] Der Server ist auf einer zurueckgespielten Sicherung gestartet (fw-alarm state-bump). ") {
		t.Errorf("Meldungen an den Admin: %q", got)
	}

	// Ein Server hält die Sperre: nichts geändert.
	state := filepath.Join(b.state, "state.json")
	running, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runStateBump(b)
	if code != 1 || out != "" || !strings.Contains(errOut, "ein anderes fw-alarm arbeitet schon in diesem Datenordner") ||
		!strings.Contains(errOut, "systemctl stop fw-alarm") {
		t.Errorf("bei laufendem Server: %d %q %q", code, out, errOut)
	}
	if now, _ := os.ReadFile(state); !bytes.Equal(now, running) {
		t.Error("state.json bei laufendem Server geändert")
	}
	if code, _, errOut := b.run("flush"); code != 0 {
		t.Fatalf("flush: %s", errOut)
	}
	hist, err := os.ReadFile(filepath.Join(b.state, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(hist), `"event":"state_rewound"`) || !strings.Contains(string(hist), `"source":"restore"`) {
		t.Errorf("state_rewound nicht im Verlauf:\n%s", hist)
	}
	if code, _, errOut := b.run("stop"); code != 0 {
		t.Fatalf("stop: %s", errOut)
	}
	if err := waitEnded(t, done); err != nil {
		t.Fatalf("Serve: %v\n%s", err, logs)
	}
}

// Lässt sich server.lock nicht anlegen (ein Ordner liegt an seiner Stelle),
// ändert state-bump nichts – ohne Sperre könnte ein Server daneben laufen.
func TestStateBumpWithoutLock(t *testing.T) {
	b := newBench(t)
	seed(t, b.state, threeRecipients)
	lock := filepath.Join(b.state, "server.lock")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	// Dass sich die Sperre so nicht anlegen lässt, sagt die Ablage selbst
	// (sie startet dann trotzdem) – sonst ist dieser Weg hier nicht prüfbar.
	if !strings.Contains(storeStartLog(t, b.state), "server.lock nicht anlegbar") {
		t.Skip("ein Ordner als server.lock lässt sich auf diesem System sperren")
	}
	state := filepath.Join(b.state, "state.json")
	before, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runStateBump(b)
	if code != 1 || out != "" || !strings.Contains(errOut, "server.lock") || !strings.Contains(errOut, "nichts geändert") {
		t.Errorf("ohne Sperre: %d %q %q", code, out, errOut)
	}
	if after, _ := os.ReadFile(state); !bytes.Equal(after, before) {
		t.Error("state.json ohne Sperre geändert")
	}
}

// storeStartLog: das Journal eines Starts der Ablage auf dir.
func storeStartLog(t *testing.T, dir string) string {
	t.Helper()
	var buf bytes.Buffer
	st, _, err := store.Open(dir, store.OSFS(), clock.Real(), slog.New(slog.NewTextHandler(&buf, nil)))
	if err != nil {
		return err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = st.Close(ctx)
	return buf.String()
}
