package model

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"testing"

	"fwalarm/internal/textde"
)

// b64n: base64url (ohne Füllzeichen) von n Bytes, alle gleich seed – für
// Credential-IDs, Handles und Schlüssel der Tests.
func b64n(n int, seed byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{seed}, n))
}

// spelledOther: dieselben Bytes in einer anderen Schreibweise – mit
// Zeilenumbrüchen, die base64.RawURLEncoding.Strict() überginge.
func spelledOther(s string) string { return s[:4] + "\n" + s[4:] + "\r" }

// samplePasskey: ein gültiger Eintrag; id und Credential-ID aus nr.
func samplePasskey(nr int, role string) Passkey {
	return Passkey{
		ID: fmt.Sprintf("%016x", nr+1), Role: role, User: role, Label: fmt.Sprintf("Gerät %d", nr),
		CredentialID: b64n(16, byte(nr)), Alg: -7, PublicKey: b64n(91, 'k'),
		SignCount: 3, BackupEligible: true, BackupState: false, AuthStamp: "stamp-" + role,
		CreatedAt: t0.Unix() - 86400, LastUsedAt: t0.Unix() - 60,
		AttestationObject: b64n(40, 'a'), ClientDataJSON: b64n(30, 'c'),
	}
}

// samplePasskeys: beide Konten mit Handle, zwei Passkeys des Admins, einer
// des Lese-Kontos.
func samplePasskeys() *Passkeys {
	p := NewPasskeys()
	p.Accounts["admin"] = PasskeyAccount{Handle: b64n(32, 'A')}
	p.Accounts["readonly"] = PasskeyAccount{Handle: b64n(32, 'R')}
	p.Entries = []Passkey{samplePasskey(1, "admin"), samplePasskey(2, "admin"), samplePasskey(3, "readonly")}
	return p
}

// Schreiben und strenges Lesen ergeben dasselbe Dokument; Feldnamen und
// Reihenfolge eines Eintrags wie in Spec §8.1, jedes Feld geschrieben.
func TestPasskeysRoundTrip(t *testing.T) {
	p := samplePasskeys()
	b := mustJSON(t, p)
	q, err := DecodePasskeys(b)
	if err != nil {
		t.Fatalf("nicht zurückzulesen: %v\n%s", err, b)
	}
	if got := mustJSON(t, q); !bytes.Equal(got, b) {
		t.Errorf("Rundreise weicht ab:\n%s\n%s", b, got)
	}
	e := Passkey{ID: "0123456789abcdef"}
	want := `{"id":"0123456789abcdef","role":"","user":"","label":"","credential_id":"","alg":0,` +
		`"public_key":"","sign_count":0,"backup_eligible":false,"backup_state":false,"auth_stamp":"",` +
		`"created_at":0,"last_used_at":0,"attestation_object":"","client_data_json":""}`
	if got := string(mustJSON(t, e)); got != want {
		t.Errorf("Eintrag:\n%s\nerwartet:\n%s", got, want)
	}
	if got, want := string(mustJSON(t, NewPasskeys())), `{"schema":1,"accounts":{},"entries":[]}`; got != want {
		t.Errorf("leeres Dokument %s, erwartet %s", got, want)
	}
	// Auch als Wert (nicht über einen Zeiger) nie null.
	if got := string(mustJSON(t, Passkeys{Schema: PasskeysSchema})); got != `{"schema":1,"accounts":{},"entries":[]}` {
		t.Errorf("als Wert: %s", got)
	}
}

// Streng: ein fehlendes Feld, ein unbekanntes Feld und ein anderes Schema
// werden abgelehnt.
func TestDecodePasskeysStrict(t *testing.T) {
	text := string(mustJSON(t, samplePasskeys()))
	var de *DecodeError
	_, err := DecodePasskeys([]byte(strings.Replace(text, `,"client_data_json":"`+b64n(30, 'c')+`"`, ``, 1)))
	if !errors.As(err, &de) || de.Field != "entries[0].client_data_json" || de.Problem != "fehlt" {
		t.Errorf("fehlendes Feld: %#v", err)
	}
	_, err = DecodePasskeys([]byte(strings.Replace(text, `"alg":-7,`, `"alg":-7,"aaguid":"x",`, 1)))
	if !errors.As(err, &de) || de.Field != "entries[0].aaguid" || de.Problem != "unbekannt" {
		t.Errorf("unbekanntes Feld: %#v", err)
	}
	_, err = DecodePasskeys([]byte(strings.Replace(text, `"schema":1,`, `"schema":2,`, 1)))
	var se *SchemaError
	if !errors.As(err, &se) || *se != (SchemaError{Found: 2, Want: 1}) {
		t.Errorf("Schema 2: %#v", err)
	}
	if _, err := DecodePasskeys([]byte(`{"schema":1,"accounts":{},"entries":null}`)); err == nil {
		t.Error("null für entries angenommen")
	}
	if _, err := DecodePasskeys([]byte(`{"schema":1,"accounts":null,"entries":[]}`)); err == nil {
		t.Error("null für accounts angenommen")
	}
	// Der Inhalt wird geprüft wie vor dem Sichern.
	if _, err := DecodePasskeys([]byte(strings.Replace(text, `"alg":-7`, `"alg":-8`, 1))); err == nil {
		t.Error("ungültiger Inhalt angenommen")
	}
}

// Validate: eine Zeile je Regel; die gültigen Grenzwerte gehen durch.
func TestPasskeysValidate(t *testing.T) {
	if err := samplePasskeys().Validate(); err != nil {
		t.Fatalf("Beispiel ungültig: %v", err)
	}
	if err := NewPasskeys().Validate(); err != nil {
		t.Fatalf("leeres Dokument ungültig: %v", err)
	}
	full := func(p *Passkeys, role string, base int) {
		for i := len(p.Entries); i < base+MaxPasskeysPerAccount; i++ {
			e := samplePasskey(i, role)
			e.ID = fmt.Sprintf("%016x", 1000+i)
			e.CredentialID = b64n(17, byte(i))
			p.Entries = append(p.Entries, e)
		}
	}
	bad := []struct {
		name, want string
		change     func(p *Passkeys)
	}{
		{"id doppelt", "id doppelt", func(p *Passkeys) { p.Entries[1].ID = p.Entries[0].ID }},
		{"id zu kurz", "16 Zeichen hex", func(p *Passkeys) { p.Entries[0].ID = "0123456789abcde" }},
		{"id groß geschrieben", "16 Zeichen hex", func(p *Passkeys) { p.Entries[0].ID = "0123456789ABCDEF" }},
		{"id kein hex", "16 Zeichen hex", func(p *Passkeys) { p.Entries[0].ID = "0123456789abcdeg" }},
		{"Credential doppelt über beide Konten", "Credential doppelt", func(p *Passkeys) { p.Entries[2].CredentialID = p.Entries[0].CredentialID }},
		{"Credential kein base64url", "credential_id", func(p *Passkeys) { p.Entries[0].CredentialID = "AAAAAAAAAAAAAAAAAAAA+/" }},
		{"Credential mit Füllzeichen", "credential_id", func(p *Passkeys) { p.Entries[0].CredentialID = base64.URLEncoding.EncodeToString(make([]byte, 16)) }},
		{"Credential mit Restbits", "credential_id", func(p *Passkeys) { p.Entries[0].CredentialID = b64n(16, 0)[:21] + "B" }},
		{"Credential 15 Bytes", "credential_id", func(p *Passkeys) { p.Entries[0].CredentialID = b64n(15, 1) }},
		{"Credential 1024 Bytes", "credential_id", func(p *Passkeys) { p.Entries[0].CredentialID = b64n(1024, 1) }},
		{"Rolle unbekannt", "Rolle", func(p *Passkeys) { p.Entries[0].Role = "root" }},
		{"Rolle leer", "Rolle", func(p *Passkeys) { p.Entries[0].Role = "" }},
		{"Benutzer leer", "Benutzer leer", func(p *Passkeys) { p.Entries[0].User = "" }},
		{"alg -8", "Algorithmus", func(p *Passkeys) { p.Entries[0].Alg = -8 }},
		{"alg 0", "Algorithmus", func(p *Passkeys) { p.Entries[0].Alg = 0 }},
		{"Name leer", "Name", func(p *Passkeys) { p.Entries[0].Label = "" }},
		{"Name 41 Zeichen", "Name", func(p *Passkeys) { p.Entries[0].Label = strings.Repeat("ä", 41) }},
		{"Name mit Steuerzeichen", "Name", func(p *Passkeys) { p.Entries[0].Label = "a\nb" }},
		{"Schlüssel leer", "public_key", func(p *Passkeys) { p.Entries[0].PublicKey = "" }},
		{"Schlüssel kein base64url", "public_key", func(p *Passkeys) { p.Entries[0].PublicKey = "ab=c" }},
		{"Zähler negativ", "sign_count", func(p *Passkeys) { p.Entries[0].SignCount = -1 }},
		{"Zähler über 2^32-1", "sign_count", func(p *Passkeys) { p.Entries[0].SignCount = math.MaxUint32 + 1 }},
		{"created_at negativ", "Zeit", func(p *Passkeys) { p.Entries[0].CreatedAt = -1 }},
		{"last_used_at negativ", "Zeit", func(p *Passkeys) { p.Entries[0].LastUsedAt = -1 }},
		{"Attestierung kein base64url", "attestation_object", func(p *Passkeys) { p.Entries[0].AttestationObject = "a+b" }},
		{"clientDataJSON kein base64url", "client_data_json", func(p *Passkeys) { p.Entries[0].ClientDataJSON = "a/b" }},
		{"21 Passkeys des Admins", "höchstens 20", func(p *Passkeys) { full(p, "admin", 1); p.Entries = append(p.Entries, samplePasskey(99, "admin")) }},
		{"Konto ohne Handle", "ohne Handle", func(p *Passkeys) { delete(p.Accounts, "readonly") }},
		{"Handle 31 Bytes", "Handle", func(p *Passkeys) { p.Accounts["admin"] = PasskeyAccount{Handle: b64n(31, 'A')} }},
		{"Handle 33 Bytes", "Handle", func(p *Passkeys) { p.Accounts["admin"] = PasskeyAccount{Handle: b64n(33, 'A')} }},
		{"Handle kein base64url", "Handle", func(p *Passkeys) { p.Accounts["admin"] = PasskeyAccount{Handle: strings.Repeat("+", 43)} }},
		{"Konto unbekannt", "unbekannt", func(p *Passkeys) { p.Accounts["root"] = PasskeyAccount{Handle: b64n(32, 'X')} }},
		// base64url nur in der einen kanonischen Schreibweise: Zeilenumbrüche
		// überginge der Decoder, dieselben Bytes hätten dann zwei Texte.
		{"Credential mit Zeilenumbruch", "credential_id", func(p *Passkeys) { p.Entries[0].CredentialID = spelledOther(p.Entries[0].CredentialID) }},
		{"Credential doppelt in anderer Schreibweise", "credential_id", func(p *Passkeys) { p.Entries[2].CredentialID = spelledOther(p.Entries[0].CredentialID) }},
		{"Handle mit Zeilenumbruch", "Handle", func(p *Passkeys) { p.Accounts["admin"] = PasskeyAccount{Handle: spelledOther(b64n(32, 'A'))} }},
		{"Schlüssel mit Zeilenumbruch", "public_key", func(p *Passkeys) { p.Entries[0].PublicKey = spelledOther(p.Entries[0].PublicKey) }},
		{"Attestierung mit Zeilenumbruch", "attestation_object", func(p *Passkeys) { p.Entries[0].AttestationObject = spelledOther(p.Entries[0].AttestationObject) }},
		{"clientDataJSON mit Zeilenumbruch", "client_data_json", func(p *Passkeys) { p.Entries[0].ClientDataJSON = spelledOther(p.Entries[0].ClientDataJSON) }},
		{"clientDataJSON nur Zeilenumbruch", "client_data_json", func(p *Passkeys) { p.Entries[0].ClientDataJSON = "\r\n" }},
	}
	for _, c := range bad {
		p := samplePasskeys()
		c.change(p)
		err := p.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, erwartet „%s“", c.name, err, c.want)
			continue
		}
		// Der Grund landet in der Ausgabe von check-state: nie eine id.
		for _, e := range p.Entries {
			if passkeyIDPattern.MatchString(e.ID) && strings.Contains(err.Error(), e.ID) {
				t.Errorf("%s: Grund nennt die id: %v", c.name, err)
			}
		}
	}
	good := []struct {
		name   string
		change func(p *Passkeys)
	}{
		{"alg -257", func(p *Passkeys) { p.Entries[0].Alg = -257 }},
		{"Credential 1023 Bytes", func(p *Passkeys) { p.Entries[0].CredentialID = b64n(1023, 1) }},
		{"Zähler 2^32-1", func(p *Passkeys) { p.Entries[0].SignCount = math.MaxUint32 }},
		{"Zeiten 0", func(p *Passkeys) { p.Entries[0].CreatedAt, p.Entries[0].LastUsedAt = 0, 0 }},
		{"Name 40 Zeichen", func(p *Passkeys) { p.Entries[0].Label = strings.Repeat("ä", 40) }},
		{"leere Attestierung", func(p *Passkeys) { p.Entries[0].AttestationObject, p.Entries[0].ClientDataJSON = "", "" }},
		{"Handle ohne Passkeys", func(p *Passkeys) { p.Entries = p.Entries[:2] }},
		{"je 20 Passkeys", func(p *Passkeys) {
			p.Entries = p.Entries[:2]
			full(p, "admin", 0)
			for i := 100; i < 100+MaxPasskeysPerAccount; i++ {
				p.Entries = append(p.Entries, samplePasskey(i, "readonly"))
			}
		}},
	}
	for _, c := range good {
		p := samplePasskeys()
		c.change(p)
		if err := p.Validate(); err != nil {
			t.Errorf("%s: abgelehnt: %v", c.name, err)
		}
	}
}

// Add: Credential über BEIDE Konten eindeutig, höchstens 20 je Konto (das
// andere Konto ist davon nicht betroffen); ein Fehler ändert nichts.
func TestPasskeysAdd(t *testing.T) {
	p := samplePasskeys()
	unchanged := func(name string, before []byte) {
		t.Helper()
		if after := mustJSON(t, p); !bytes.Equal(after, before) {
			t.Errorf("%s: Dokument verändert", name)
		}
	}
	// Dieselbe Credential, die der Admin schon hat, für das Lese-Konto.
	dup := samplePasskey(50, "readonly")
	dup.CredentialID = p.Entries[0].CredentialID
	before := mustJSON(t, p)
	if err := p.Add(dup); !errors.Is(err, ErrPasskeyExists) {
		t.Errorf("Credential doppelt: %v", err)
	}
	unchanged("doppelt", before)
	// Dieselben Bytes in anderer Schreibweise sind kein neuer Passkey.
	other := samplePasskey(51, "readonly")
	other.CredentialID = spelledOther(p.Entries[0].CredentialID)
	if err := p.Add(other); err == nil {
		t.Error("Credential in anderer Schreibweise angenommen")
	}
	unchanged("andere Schreibweise", before)

	for i := len(p.Entries); i < MaxPasskeysPerAccount+1; i++ {
		if err := p.Add(samplePasskey(10+i, "admin")); err != nil {
			t.Fatalf("Passkey %d: %v", i, err)
		}
	}
	if n := p.count("admin"); n != MaxPasskeysPerAccount {
		t.Fatalf("%d Passkeys des Admins", n)
	}
	before = mustJSON(t, p)
	if err := p.Add(samplePasskey(80, "admin")); !errors.Is(err, ErrPasskeyLimit) {
		t.Errorf("21. Passkey: %v", err)
	}
	unchanged("Grenze", before)
	if err := p.Add(samplePasskey(81, "readonly")); err != nil {
		t.Errorf("Lese-Konto trotz voller Admin-Liste abgelehnt: %v", err)
	}

	// Was Validate ablehnt, nimmt auch Add nicht – unverändert.
	q := samplePasskeys()
	before = mustJSON(t, q)
	sameID := samplePasskey(60, "admin")
	sameID.ID = q.Entries[0].ID
	badLabel := samplePasskey(61, "admin")
	badLabel.Label = ""
	noHandle := samplePasskey(62, "readonly")
	delete(q.Accounts, "readonly")
	q.Entries = q.Entries[:2]
	beforeNoHandle := mustJSON(t, q)
	if err := q.Add(noHandle); err == nil {
		t.Error("Passkey ohne Handle des Kontos angenommen")
	}
	if after := mustJSON(t, q); !bytes.Equal(after, beforeNoHandle) {
		t.Error("ohne Handle: Dokument verändert")
	}
	q = samplePasskeys()
	for _, e := range []Passkey{sameID, badLabel} {
		if err := q.Add(e); err == nil {
			t.Errorf("ungültiger Eintrag %+v angenommen", e)
		}
	}
	if after := mustJSON(t, q); !bytes.Equal(after, before) {
		t.Error("ungültiger Eintrag: Dokument verändert")
	}
}

// Remove liefert den entfernten Eintrag; eine unbekannte id ändert nichts.
// Das Handle des Kontos bleibt.
func TestPasskeysRemove(t *testing.T) {
	p := samplePasskeys()
	id := p.Entries[2].ID
	got, err := p.Remove(id)
	if err != nil || got.ID != id || got.Role != "readonly" {
		t.Fatalf("Remove: %+v, %v", got, err)
	}
	if _, ok := p.ByID(id); ok || len(p.Entries) != 2 {
		t.Errorf("Eintrag noch da: %+v", p.Entries)
	}
	if _, ok := p.Accounts["readonly"]; !ok {
		t.Error("Handle mit dem letzten Passkey entfernt")
	}
	before := mustJSON(t, p)
	if _, err := p.Remove("ffffffffffffffff"); !errors.Is(err, ErrPasskeyNotFound) {
		t.Errorf("unbekannte id: %v", err)
	}
	if !bytes.Equal(mustJSON(t, p), before) {
		t.Error("unbekannte id: Dokument verändert")
	}
}

// ByID und ByCredential finden genau ihren Eintrag; eine Änderung am
// Ergebnis ändert das Dokument nicht.
func TestPasskeysLookup(t *testing.T) {
	p := samplePasskeys()
	e, ok := p.ByID(p.Entries[1].ID)
	if !ok || e.CredentialID != p.Entries[1].CredentialID {
		t.Errorf("ByID: %+v, %v", e, ok)
	}
	e.Label = "geändert"
	if p.Entries[1].Label == "geändert" {
		t.Error("ByID liefert keinen Wert")
	}
	e, ok = p.ByCredential(p.Entries[2].CredentialID)
	if !ok || e.ID != p.Entries[2].ID {
		t.Errorf("ByCredential: %+v, %v", e, ok)
	}
	if _, ok := p.ByID("ffffffffffffffff"); ok {
		t.Error("ByID findet Unbekanntes")
	}
	if _, ok := p.ByCredential(b64n(16, 77)); ok {
		t.Error("ByCredential findet Unbekanntes")
	}
}

// Touch: sign_count = max(alt, neu), backup_state und last_used_at gesetzt;
// unbekannte id = false. Das Ergebnis ist immer gültig.
func TestPasskeysTouch(t *testing.T) {
	p := samplePasskeys()
	id := p.Entries[0].ID
	p.Entries[0].SignCount = 5
	if !p.Touch(id, 3, true, t0.Unix()) {
		t.Fatal("Touch: false")
	}
	e, _ := p.ByID(id)
	if e.SignCount != 5 || !e.BackupState || e.LastUsedAt != t0.Unix() {
		t.Errorf("kleinerer Zähler: %+v", e)
	}
	p.Touch(id, 9, false, t0.Unix()+1)
	e, _ = p.ByID(id)
	if e.SignCount != 9 || e.BackupState || e.LastUsedAt != t0.Unix()+1 {
		t.Errorf("größerer Zähler: %+v", e)
	}
	p.Touch(id, math.MaxUint32, false, -5)
	if err := p.Validate(); err != nil {
		t.Errorf("nach Touch ungültig: %v", err)
	}
	if e, _ = p.ByID(id); e.SignCount != math.MaxUint32 || e.LastUsedAt < 0 {
		t.Errorf("Grenzwerte: %+v", e)
	}
	before := mustJSON(t, p)
	if p.Touch("ffffffffffffffff", 1, true, t0.Unix()) {
		t.Error("Touch einer unbekannten id: true")
	}
	if !bytes.Equal(mustJSON(t, p), before) {
		t.Error("unbekannte id: Dokument verändert")
	}
}

// EnsureHandle: ein vorhandenes Handle bleibt; sonst base64url der 32
// Zufallsbytes. Andere Längen sind ein Fehler im Programm (panic).
func TestEnsureHandle(t *testing.T) {
	p := NewPasskeys()
	r1 := bytes.Repeat([]byte{1}, 32)
	h := p.EnsureHandle("admin", r1)
	if h != base64.RawURLEncoding.EncodeToString(r1) || p.Accounts["admin"].Handle != h {
		t.Fatalf("neues Handle %q, gespeichert %q", h, p.Accounts["admin"].Handle)
	}
	if again := p.EnsureHandle("admin", bytes.Repeat([]byte{2}, 32)); again != h {
		t.Errorf("vorhandenes Handle ersetzt: %q", again)
	}
	if err := p.Validate(); err != nil {
		t.Errorf("nach EnsureHandle ungültig: %v", err)
	}
	for _, c := range []struct {
		role   string
		random []byte
	}{{"readonly", make([]byte, 31)}, {"readonly", make([]byte, 33)}, {"readonly", nil}, {"root", make([]byte, 32)}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("EnsureHandle(%q, %d Bytes): kein panic", c.role, len(c.random))
				}
			}()
			p.EnsureHandle(c.role, c.random)
		}()
	}
	if _, ok := p.Accounts["readonly"]; ok {
		t.Error("nach panic doch ein Handle gespeichert")
	}
}

// NewPasskeyID: 16 Kleinbuchstaben-hex, jedes Mal neu.
func TestNewPasskeyID(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{16}$`)
	a, b := NewPasskeyID(), NewPasskeyID()
	if !re.MatchString(a) || !re.MatchString(b) || a == b {
		t.Errorf("ids %q, %q", a, b)
	}
}

// MaskCredential: die ersten 6 Zeichen plus „…“, kürzere nur „…“.
func TestMaskCredential(t *testing.T) {
	for in, want := range map[string]string{
		"abcdefgh": "abcdef…", "abcdef": "abcdef…", "abcde": "…", "": "…",
	} {
		if got := MaskCredential(in); got != want {
			t.Errorf("MaskCredential(%q) = %q, erwartet %q", in, got, want)
		}
	}
}

// Namen neuer Passkeys (Sicherheits-Durchsicht C-I1): wie ValidLabel, aber
// ohne Zeichen, die die Anzeige verdrehen oder unsichtbar sind – sie kommen
// vom Lese-Konto und stehen beim Admin roh in der Liste. ValidLabel selbst
// (Prüfung gespeicherter Dateien) bleibt, wie es ist.
func TestValidPasskeyLabel(t *testing.T) {
	for _, ok := range []string{"iPhone", "iPad von Jürgen", "PC (Wache 2)", "Handy 🚒", strings.Repeat("ä", 40)} {
		if !ValidPasskeyLabel(ok) {
			t.Errorf("%q abgelehnt", ok)
		}
	}
	for _, bad := range []string{
		"", strings.Repeat("a", 41), "a\x00b", "a\tb", "a\x7fb", "a\u0085b", "\xff",
		"iPhone\u202e", "\u202dPC", "a\u2066b\u2069", "a\u061cb", "a\u200eb", "a\u200fb", // Bidi_Control
		"a\u200bb", "a\u200cb", "a\u200db", "a\ufeffb", // unsichtbar
		"a\u2028b", "a\u2029b", // Zeilen- und Absatztrenner
	} {
		if ValidPasskeyLabel(bad) {
			t.Errorf("%q angenommen", bad)
		}
		if bad != "" && bad != strings.Repeat("a", 41) && bad != "\xff" && textde.OneLine(bad) == bad && !strings.ContainsAny(bad, "\u200b\u200c\u200d\ufeff") {
			t.Errorf("%q: OneLine ließe es stehen – nicht dieselbe Menge", bad)
		}
	}
	// Was ValidLabel schon nahm, bleibt für gespeicherte Dateien gültig.
	if !ValidLabel("iPhone\u202e") {
		t.Error("ValidLabel verschärft – gespeicherte Dateien würden ungültig")
	}
}
