package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/config"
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

// b64 sind n Bytes c als base64url (erfundene Credentials, Schlüssel und
// Handles).
func b64(n int, c byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{c}, n))
}

// check-state --list nennt je Passkey Konto, Namen (einzeilig), angelegt,
// zuletzt benutzt und ob er gilt (Stempel gegen die Konfiguration von
// --config) – nie IDs, Credentials, Schlüssel oder Handles (Passkey-Spec
// §8.4). Eine nicht lesbare passkeys.json ändert die Rückgabe nicht.
func TestCheckStatePasskeys(t *testing.T) {
	b := newBench(t)
	set := func(c *config.Config) {
		c.DashboardUser, c.DashboardPasswordHash = "admin", "$2y$04$r60I68m5mVq98EDvnpGXGeS1SZtBd2wWlr0dy0MuX73YPDZ27VzZy"
		c.DashboardReadonlyUser, c.DashboardReadonlyPasswordHash = "lesen", "$2y$04$r60I68m5mVq98EDvnpGXGeS1SZtBd2wWlr0dy0MuX73YPDZ27VzZz"
	}
	b.writeConfig(set)
	seed(t, b.state, threeRecipients)
	cfg, err := config.LoadAt(b.config, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	created, used := time.Date(2026, 11, 17, 9, 5, 0, 0, time.UTC), time.Date(2026, 12, 6, 18, 30, 0, 0, time.UTC)
	entry := func(nr int, role, label, stamp string, lastUsed int64) model.Passkey {
		return model.Passkey{ID: fmt.Sprintf("%016x", nr), Role: role, User: role, Label: label,
			CredentialID: b64(16, byte('a'+nr)), Alg: -7, PublicKey: b64(91, 'k'), AuthStamp: stamp,
			CreatedAt: created.Unix(), LastUsedAt: lastUsed, AttestationObject: b64(40, 'o'), ClientDataJSON: b64(30, 'c')}
	}
	p := model.NewPasskeys()
	p.Accounts["admin"] = model.PasskeyAccount{Handle: b64(32, 'H')}
	p.Accounts["readonly"] = model.PasskeyAccount{Handle: b64(32, 'R')}
	p.Entries = []model.Passkey{
		entry(1, "admin", "iPhone\u202eAnna", cfg.AuthStamp("admin"), used.Unix()),
		entry(2, "readonly", "Tablet Wache", "alter-stempel", 0),
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	pkPath := filepath.Join(b.state, "passkeys.json")
	if err := os.WriteFile(pkPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCheckState(b, true)
	if code != 0 || errOut != "" {
		t.Fatalf("--list: %d %q", code, errOut)
	}
	day := func(at time.Time) string { return at.In(cfg.Location()).Format("02.01.2006 15:04") }
	want := "Zustand lesbar: 3 Empfänger, Listen-Version 7.\n" +
		"1\tAnna\terfu...\tlaut\n" +
		"2\tBert\terfu...\tstumm\n" +
		"3\tCarl\terfu...\tdauerhaft\n" +
		"passkey konto=admin name=iPhone Anna angelegt=" + day(created) + " zuletzt=" + day(used) + " gueltig=ja\n" +
		"passkey konto=readonly name=Tablet Wache angelegt=" + day(created) + " zuletzt=nie gueltig=nein\n"
	if out != want {
		t.Errorf("--list:\n%s\nerwartet\n%s", out, want)
	}
	for _, e := range p.Entries {
		for _, secret := range []string{e.ID, e.CredentialID, e.PublicKey, e.AttestationObject, e.ClientDataJSON, e.AuthStamp,
			p.Accounts["admin"].Handle, p.Accounts["readonly"].Handle, "credential", "public_key"} {
			if strings.Contains(out, secret) {
				t.Errorf("--list nennt %q:\n%s", secret, out)
			}
		}
	}
	// Ohne --list: unverändert eine Zeile.
	if code, out, _ = runCheckState(b, false); code != 0 || out != "Zustand lesbar: 3 Empfänger, Listen-Version 7.\n" {
		t.Errorf("ohne --list: %d %q", code, out)
	}

	// Ein anderes Passwort entwertet den Passkey des Admins.
	b.writeConfig(func(c *config.Config) {
		set(c)
		c.DashboardPasswordHash = "$2y$04$r60I68m5mVq98EDvnpGXGeS1SZtBd2wWlr0dy0MuX73YPDZ27VzZx"
	})
	if _, out, _ = runCheckState(b, true); !strings.Contains(out, "konto=admin name=iPhone Anna") ||
		strings.Contains(out, "gueltig=ja") {
		t.Errorf("nach dem Passwortwechsel:\n%s", out)
	}

	// Kaputt: eine Zeile statt der Passkeys, Rückgabe weiter 0 (es zählt
	// state.json); die Datei bleibt unberührt.
	if err := os.WriteFile(pkPath, []byte("{kaputt"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCheckState(b, true)
	if code != 0 || errOut != "" || strings.Contains(out, "passkey konto=") ||
		!strings.Contains(out, "passkeys.json nicht lesbar") || !strings.Contains(out, "Anmelden mit Passkey ist aus") {
		t.Errorf("kaputt: %d %q %q", code, out, errOut)
	}
	if got, _ := os.ReadFile(pkPath); string(got) != "{kaputt" {
		t.Error("passkeys.json verändert")
	}
}
