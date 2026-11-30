package app

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

// Erfundene Keys und Tokens der Tests dieser Befehle.
const (
	keyAnna   = "erfundenAnna0001"
	keyBert   = "erfundenBert0002"
	keyCarl   = "erfundenCarl0003"
	tokenAnna = "tokenAnna000001"
	tokenBert = "tokenBert000002"
	tokenCarl = "tokenCarl000003"
)

// seed legt im Datenordner dir einen Zustand an (über die Ablage, wie der
// Server ihn schriebe) und schließt sie wieder.
func seed(t *testing.T, dir string, fn func(d *model.State)) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, _, err := store.Open(dir, store.OSFS(), clock.Real(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := st.Update(ctx, func(d *model.State) error { fn(d); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

// threeRecipients: Anna laut, Bert stumm, Carl dauerhaft stumm.
func threeRecipients(d *model.State) {
	d.Recipients = append(d.Recipients,
		model.Recipient{ID: d.AllocateID(), Key: keyAnna, Label: "Anna", MuteToken: tokenAnna},
	)
	d.Recipients = append(d.Recipients,
		model.Recipient{ID: d.AllocateID(), Key: keyBert, Label: "Bert", MuteToken: tokenBert, Muted: true, MutedAt: time.Now().Unix()},
	)
	d.Recipients = append(d.Recipients,
		model.Recipient{ID: d.AllocateID(), Key: keyCarl, Label: "Carl", MuteToken: tokenCarl, Muted: true,
			MutedAt: time.Now().Unix(), MutePermanent: true},
	)
	d.KeysVersion = 7
}

func runCheckState(b *bench, list bool) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = RunCheckState(b.config, list, &out, &errOut)
	return code, out.String(), errOut.String()
}

// fw-alarm check-state: lesbar heißt eine lesbare state.json – die
// Vorfassung zählt nicht. --list nennt die Empfänger zum Vergleichen, nie
// einen Key oder Token.
func TestCheckState(t *testing.T) {
	b := newBench(t)
	seed(t, b.state, threeRecipients)

	code, out, errOut := runCheckState(b, false)
	if code != 0 || out != "Zustand lesbar: 3 Empfänger, Listen-Version 7.\n" || errOut != "" {
		t.Errorf("lesbar: %d %q %q", code, out, errOut)
	}

	code, out, errOut = runCheckState(b, true)
	if code != 0 || errOut != "" {
		t.Fatalf("--list: %d %q", code, errOut)
	}
	want := "Zustand lesbar: 3 Empfänger, Listen-Version 7.\n" +
		"1\tAnna\terfu...\tlaut\n" +
		"2\tBert\terfu...\tstumm\n" +
		"3\tCarl\terfu...\tdauerhaft\n"
	if out != want {
		t.Errorf("--list:\n%s\nerwartet\n%s", out, want)
	}
	for _, secret := range []string{keyAnna, keyBert, keyCarl, tokenAnna, tokenBert, tokenCarl, "Anna0001", "token"} {
		if strings.Contains(out, secret) {
			t.Errorf("--list nennt %q:\n%s", secret, out)
		}
	}

	// Nur die Vorfassung lesbar: nicht lesbar (Rückgabe 1).
	statePath := filepath.Join(b.state, "state.json")
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.state, "state.prev.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte("{kaputt"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, list := range []bool{false, true} {
		code, out, errOut = runCheckState(b, list)
		if code != 1 || out != "" || !strings.Contains(errOut, "state.json") || !strings.Contains(errOut, "Vorfassung") {
			t.Errorf("nur die Vorfassung (--list %v): %d %q %q", list, code, out, errOut)
		}
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut = runCheckState(b, false); code != 1 || out != "" || !strings.Contains(errOut, "state.json") {
		t.Errorf("state.json fehlt: %d %q %q", code, out, errOut)
	}

	// Ohne ladbare Konfiguration: kein Datenordner bekannt.
	if err := os.WriteFile(b.config, []byte("= kaputt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut = runCheckState(b, false); code != 1 || out != "" || !strings.Contains(errOut, "Konfiguration") {
		t.Errorf("kaputte Konfiguration: %d %q %q", code, out, errOut)
	}
}
