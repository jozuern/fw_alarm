package webauthn_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"fwalarm/internal/webauthn"
)

// Prüf-Daten echter Browser (Entwurf §14 Punkt 3): Was ein Browser bei der
// Anlage bzw. Anmeldung tatsächlich an den Server schickte, liegt als
// testdata/*.json und muss die Prüfung weiter so bestehen (oder an genau
// der genannten Prüfung scheitern). Die Chrome-Daten schreibt das Szenario
// tests/dashboard/e2e/scenarios/passkey.mjs mit FW_RECORD_FIXTURES=1
// (virtueller Authenticator gegen http://localhost:<port>). Sie enthalten
// nur öffentliche Schlüssel, Zufalls-IDs und die Adresse der Aufnahme –
// keine Geheimnisse.

// fixture ist eine Datei unter testdata/. Alle Bytes sind base64url ohne
// Auffüllung. Bei einer Anmeldung beschreiben alg bis backup_eligible den
// gespeicherten Datensatz VOR der Anmeldung (aus passkeys.json).
type fixture struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"` // "registration" | "assertion"
	RPID   string `json:"rp_id"`
	Origin string `json:"origin"`

	ClientDataJSON string `json:"client_data_json"`
	// Anlage
	AttestationObject string `json:"attestation_object"`
	// Anmeldung
	AuthenticatorData string `json:"authenticator_data"`
	Signature         string `json:"signature"`
	UserHandle        string `json:"user_handle"`
	CredentialID      string `json:"credential_id"`
	Alg               int    `json:"alg"`
	PublicKeySPKI     string `json:"public_key_spki"`
	StoredSignCount   uint32 `json:"stored_sign_count"`
	BackupEligible    bool   `json:"backup_eligible"`

	Expect string `json:"expect"` // "ok" oder der Name der Prüfung, an der es scheitert
}

func loadFixtures(t *testing.T) map[string]fixture {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("keine Prüf-Daten unter testdata/ – das Chrome-Szenario passkey schreibt sie mit FW_RECORD_FIXTURES=1")
	}
	out := map[string]fixture{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var f fixture
		if err := dec.Decode(&f); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out[strings.TrimSuffix(filepath.Base(p), ".json")] = f
	}
	return out
}

func b64(t *testing.T, field, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || s == "" {
		t.Fatalf("%s: kein base64url (%v)", field, err)
	}
	return b
}

// recordedChallenge: Die Challenge, die in den aufgenommenen Client-Daten
// steht. Das Token der Aufnahme ist längst abgelaufen und sein Schlüssel
// fort – geprüft wird hier, dass genau sie bei ChallengeOK ankommt.
func recordedChallenge(t *testing.T, clientData []byte) func(string) bool {
	t.Helper()
	var cd struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(clientData, &cd); err != nil || cd.Challenge == "" {
		t.Fatalf("client_data_json ohne challenge: %v", err)
	}
	return func(c string) bool { return c == cd.Challenge }
}

// algOfName: Nennt der Dateiname einen Algorithmus (…-es256-…, …-rs256-…),
// muss die Anlage genau ihn liefern.
func algOfName(name string) (int, bool) {
	switch {
	case strings.Contains(name, "-es256-"):
		return webauthn.AlgES256, true
	case strings.Contains(name, "-rs256-"):
		return webauthn.AlgRS256, true
	}
	return 0, false
}

func TestRecordedFixtures(t *testing.T) {
	fixtures := loadFixtures(t)
	regNames, _ := webauthn.RegistrationChecks()
	assertNames, _ := webauthn.AssertionChecks()
	names := slices.Sorted(func(yield func(string) bool) {
		for n := range fixtures {
			if !yield(n) {
				return
			}
		}
	})

	// Erst die Anlagen: Was sie liefern, muss zu den gespeicherten Daten der
	// Anmeldungen mit derselben Credential-ID passen.
	registered := map[string]webauthn.Registration{}
	for _, file := range names {
		f := fixtures[file]
		if f.Kind != "registration" {
			continue
		}
		t.Run(file, func(t *testing.T) {
			if f.Expect != "ok" && !slices.Contains(regNames, f.Expect) {
				t.Fatalf("expect %q ist weder ok noch eine Prüfung der Anlage", f.Expect)
			}
			cd := b64(t, "client_data_json", f.ClientDataJSON)
			in := webauthn.RegistrationInput{ClientDataJSON: cd, AttestationObject: b64(t, "attestation_object", f.AttestationObject)}
			exp := webauthn.RegistrationExpect{
				RP:              webauthn.RP{ID: f.RPID, Origin: f.Origin},
				ChallengeOK:     recordedChallenge(t, cd),
				CredentialTaken: func([]byte) bool { return false },
			}
			reg, err := webauthn.VerifyRegistration(in, exp)
			if f.Expect != "ok" {
				if got := webauthn.CheckName(err); got != f.Expect {
					t.Fatalf("%s: gescheitert an %q, erwartet %q (%v)", f.Name, got, f.Expect, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s: %v", f.Name, err)
			}
			if alg, ok := algOfName(file); ok && reg.Alg != alg {
				t.Fatalf("%s: alg %d, erwartet %d", f.Name, reg.Alg, alg)
			}
			registered[base64.RawURLEncoding.EncodeToString(reg.CredentialID)] = reg
		})
	}

	for _, file := range names {
		f := fixtures[file]
		if f.Kind == "registration" {
			continue
		}
		t.Run(file, func(t *testing.T) {
			if f.Kind != "assertion" {
				t.Fatalf("kind %q unbekannt", f.Kind)
			}
			if f.Expect != "ok" && !slices.Contains(assertNames, f.Expect) {
				t.Fatalf("expect %q ist weder ok noch eine Prüfung der Anmeldung", f.Expect)
			}
			cd := b64(t, "client_data_json", f.ClientDataJSON)
			credID := b64(t, "credential_id", f.CredentialID)
			stored := webauthn.StoredCredential{
				Alg:            f.Alg,
				PublicKeySPKI:  b64(t, "public_key_spki", f.PublicKeySPKI),
				SignCount:      f.StoredSignCount,
				BackupEligible: f.BackupEligible,
				UserHandle:     b64(t, "user_handle", f.UserHandle),
				Valid:          true,
			}
			if reg, ok := registered[f.CredentialID]; ok {
				if reg.Alg != stored.Alg || !bytes.Equal(reg.PublicKeySPKI, stored.PublicKeySPKI) {
					t.Fatalf("%s: gespeicherter Schlüssel passt nicht zu dem, den die Anlage liefert", f.Name)
				}
			}
			in := webauthn.AssertionInput{
				CredentialID:      credID,
				ClientDataJSON:    cd,
				AuthenticatorData: b64(t, "authenticator_data", f.AuthenticatorData),
				Signature:         b64(t, "signature", f.Signature),
				UserHandle:        stored.UserHandle,
			}
			exp := webauthn.AssertionExpect{
				RP:          webauthn.RP{ID: f.RPID, Origin: f.Origin},
				ChallengeOK: recordedChallenge(t, cd),
				Lookup: func(id []byte) (webauthn.StoredCredential, bool) {
					return stored, bytes.Equal(id, credID)
				},
			}
			_, err := webauthn.VerifyAssertion(in, exp)
			if f.Expect != "ok" {
				if got := webauthn.CheckName(err); got != f.Expect {
					t.Fatalf("%s: gescheitert an %q, erwartet %q (%v)", f.Name, got, f.Expect, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s: %v", f.Name, err)
			}
			// Gegenprobe: Ein gekipptes Bit der Signatur scheitert an ihr.
			bad := in
			bad.Signature = bytes.Clone(in.Signature)
			bad.Signature[len(bad.Signature)-1] ^= 0x01
			if _, err := webauthn.VerifyAssertion(bad, exp); webauthn.CheckName(err) != "signature" {
				t.Fatalf("%s: gekippte Signatur: %v, erwartet signature", f.Name, err)
			}
		})
	}
}
