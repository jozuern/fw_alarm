package webauthn_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"reflect"
	"slices"
	"sync"
	"testing"

	"fwalarm/internal/webauthn"
	"fwalarm/internal/webauthn/cbortest"
	"fwalarm/internal/webauthn/webauthntest"
)

// Prüfung der Anlage (Entwurf §6.1, §14.1) mit dem Software-Authenticator.
// Jeder abzulehnende Fall ändert gegenüber einer gültigen Anlage genau EINE
// Sache – entweder eine Mutation der Antwort oder eine Änderung der
// Erwartung, nie beides.

var testRP = webauthn.RP{ID: "alarm.tunero.dev", Origin: "https://alarm.tunero.dev"}

// testChallenge steht für ein Challenge-Token, so wie es in clientDataJSON
// steht (base64url); die Prüfung ruft damit nur ChallengeOK auf.
const testChallenge = "AVIAAAAAZ5mXcBEREREREREREREREREREVVVVVVVVVVVVVVVVVVVVVU"

var algs = []int{webauthn.AlgES256, webauthn.AlgRS256}

// authenticators erzeugt die beiden Authenticatoren einmal (RSA dauert);
// Register ändert an ihnen nichts.
var authenticators = sync.OnceValue(func() map[int]*webauthntest.Authenticator {
	return map[int]*webauthntest.Authenticator{
		webauthn.AlgES256: webauthntest.New(webauthn.AlgES256),
		webauthn.AlgRS256: webauthntest.New(webauthn.AlgRS256),
	}
})

// expect ist die Erwartung des Servers zu einer gültigen Anlage.
func expect() webauthn.RegistrationExpect {
	return webauthn.RegistrationExpect{
		RP:              testRP,
		ChallengeOK:     func(c string) bool { return c == testChallenge },
		CredentialTaken: func([]byte) bool { return false },
	}
}

func algName(alg int) string {
	if alg == webauthn.AlgES256 {
		return "ES256"
	}
	return "RS256"
}

func TestRegistrationOK(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  webauthntest.Mutation // nil = unverändert
	}{
		{"wie erzeugt", nil},
		{"crossOrigin fehlt (Safari)", func(p *webauthntest.Parts) { delete(p.ClientData, "crossOrigin") }},
		{"mit Extensions", func(p *webauthntest.Parts) {
			p.Flags |= webauthntest.FlagED
			p.Trailing = cbortest.Encode(cbortest.Map{{"credProtect", 2}})
		}},
		{"unbekannter Eintrag im clientData", func(p *webauthntest.Parts) {
			p.ClientData["other_keys_can_be_added_here"] = "do not compare clientDataJSON against a template"
		}},
		{"BE=1 BS=0", func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagBS }},
		{"BE=0 BS=0", func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagBE | webauthntest.FlagBS }},
		{"Zähler 5", func(p *webauthntest.Parts) { p.SignCount = 5 }},
		{"Credential-ID 16 Bytes", func(p *webauthntest.Parts) { p.CredID = bytes.Repeat([]byte{0x16}, 16) }},
		{"Credential-ID 1023 Bytes", func(p *webauthntest.Parts) { p.CredID = bytes.Repeat([]byte{0x17}, 1023) }},
		// Selbstattestierung (Entwurf §6.1, selfAttestation): gespeichert
		// wird dasselbe wie bei „none“.
		{"packed Selbstattestierung", webauthntest.Packed},
		{"packed, sig vor alg", func(p *webauthntest.Parts) {
			webauthntest.Packed(p)
			p.SelfStmtEdit = func(m cbortest.Map) cbortest.Map { return cbortest.Map{m[1], m[0]} }
		}},
		{"packed mit Extensions und Zähler", func(p *webauthntest.Parts) {
			webauthntest.Packed(p)
			p.SignCount = 9
			p.Flags |= webauthntest.FlagED
			p.Trailing = cbortest.Encode(cbortest.Map{{"credProtect", 2}})
		}},
	} {
		for _, alg := range algs {
			t.Run(algName(alg)+"/"+tc.name, func(t *testing.T) {
				a := authenticators()[alg]
				var parts webauthntest.Parts
				muts := []webauthntest.Mutation{func(p *webauthntest.Parts) { parts = *p }}
				if tc.mut != nil {
					muts = slices.Insert(muts, 0, tc.mut)
				}
				in := a.Register(testRP, testChallenge, muts...)

				var gotChallenge string
				var gotCredID []byte
				exp := expect()
				exp.ChallengeOK = func(c string) bool { gotChallenge = c; return c == testChallenge }
				exp.CredentialTaken = func(id []byte) bool { gotCredID = bytes.Clone(id); return false }

				reg, err := webauthn.VerifyRegistration(in, exp)
				if err != nil {
					t.Fatalf("abgelehnt: %v", err)
				}
				spki, err := x509.MarshalPKIXPublicKey(a.PublicKey())
				if err != nil {
					t.Fatal(err)
				}
				want := webauthn.Registration{
					CredentialID:   parts.CredID,
					Alg:            alg,
					PublicKeySPKI:  spki,
					SignCount:      parts.SignCount,
					BackupEligible: parts.Flags&webauthntest.FlagBE != 0,
					BackupState:    parts.Flags&webauthntest.FlagBS != 0,
					Challenge:      testChallenge,
				}
				if !reflect.DeepEqual(reg, want) {
					t.Fatalf("Ergebnis\n %+v\nerwartet\n %+v", reg, want)
				}
				if gotChallenge != testChallenge {
					t.Errorf("ChallengeOK bekam %q", gotChallenge)
				}
				if !bytes.Equal(gotCredID, parts.CredID) {
					t.Errorf("CredentialTaken bekam %x, erwartet %x", gotCredID, parts.CredID)
				}
				if _, err := webauthn.ParseSPKI(reg.Alg, reg.PublicKeySPKI); err != nil {
					t.Errorf("gespeicherter Schlüssel nicht lesbar: %v", err)
				}
				// Das Ergebnis hängt nicht an der Eingabe.
				clear(in.AttestationObject)
				if !bytes.Equal(reg.CredentialID, parts.CredID) {
					t.Error("CredentialID hängt an der Eingabe")
				}
			})
		}
	}
}

// rejectCase ist eine Anlage, die genau an check scheitern muss: gebaut aus
// einer gültigen mit genau einer Änderung, mut ODER exp. backstop ist die
// Prüfung, die den Fall ohne check auffängt ("" = keine;
// TestEveryCheckIsLoadBearing).
type rejectCase struct {
	name     string
	check    string
	backstop string
	mut      webauthntest.Mutation
	exp      func(*webauthn.RegistrationExpect)
}

// packed ist eine Selbstattestierung, an der f danach genau eine Sache
// ändert.
func packed(f func(p *webauthntest.Parts)) webauthntest.Mutation {
	return func(p *webauthntest.Parts) {
		webauthntest.Packed(p)
		f(p)
	}
}

// stmt ändert die fertige attStmt-Map einer Selbstattestierung.
func stmt(f func(cbortest.Map) cbortest.Map) webauthntest.Mutation {
	return packed(func(p *webauthntest.Parts) { p.SelfStmtEdit = f })
}

// otherAlg ist der jeweils andere erlaubte Algorithmus.
func otherAlg(alg int) int {
	if alg == webauthn.AlgES256 {
		return webauthn.AlgRS256
	}
	return webauthn.AlgES256
}

// coseWith ersetzt im COSE-Schlüssel den Wert zu label (oder entfernt ihn,
// bei drop).
func coseWith(label int, val any) webauthntest.Mutation {
	return func(p *webauthntest.Parts) {
		var out cbortest.Map
		for _, kv := range p.COSEKey {
			switch {
			case kv[0] != label:
				out = append(out, kv)
			case !drop(val):
				out = append(out, cbortest.KV{label, val})
			}
		}
		p.COSEKey = out
	}
}

type dropT struct{}

func drop(v any) bool { _, ok := v.(dropT); return ok }

// attEdit ändert im attestationObject den Wert zu key.
func attEdit(key string, f func(any) any) webauthntest.Mutation {
	return func(p *webauthntest.Parts) {
		p.AttEdit = func(m cbortest.Map) cbortest.Map {
			for i, kv := range m {
				if kv[0] == key {
					m[i][1] = f(kv[1])
				}
			}
			return m
		}
	}
}

func coseKey(m cbortest.Map) webauthntest.Mutation {
	return func(p *webauthntest.Parts) { p.COSEKey = m }
}

func clientData(key string, val any) webauthntest.Mutation {
	return func(p *webauthntest.Parts) { p.ClientData[key] = val }
}

var rejectCases = sync.OnceValue(func() []rejectCase {
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	other := sha256.Sum256([]byte("other.example"))
	return []rejectCase{
		// Leser (nicht abschaltbar).
		{name: "clientData kein JSON", check: "clientDataParse",
			mut: func(p *webauthntest.Parts) { p.ClientDataJSON = []byte("kein JSON") }},
		{name: "attestationObject mit weiterem Schlüssel", check: "attestationParse",
			mut: func(p *webauthntest.Parts) { p.AttExtra = cbortest.Map{{"x", 1}} }},
		{name: "attStmt keine Map", check: "attestationParse",
			mut: func(p *webauthntest.Parts) { p.AttStmt = []byte{} }},
		{name: "fmt als Bytes", check: "attestationParse",
			mut: attEdit("fmt", func(v any) any { return []byte(v.(string)) })},
		{name: "authData als Text", check: "attestationParse",
			mut: attEdit("authData", func(any) any { return "authData" })},
		{name: "authData umbenannt, drei Schlüssel", check: "attestationParse",
			mut: func(p *webauthntest.Parts) {
				p.AttEdit = func(m cbortest.Map) cbortest.Map {
					for i, kv := range m {
						if kv[0] == "authData" {
							m[i][0] = "authDatx"
						}
					}
					return m
				}
			}},
		{name: "Byte hinter dem attestationObject", check: "attestationParse",
			mut: func(p *webauthntest.Parts) { p.AttTrailing = []byte{0} }},
		{name: "attestationObject über 8192 Bytes", check: "attestationParse",
			mut: func(p *webauthntest.Parts) {
				// Sonst gültig: Extensions-Map mit 8 KB Bytes.
				p.Flags |= webauthntest.FlagED
				p.Trailing = cbortest.Encode(cbortest.Map{{"x", make([]byte, 8192)}})
			}},
		{name: "authData 36 Bytes", check: "authDataParse",
			mut: func(p *webauthntest.Parts) { p.AuthData = make([]byte, 36) }},
		{name: "authData ohne AT", check: "attestedData",
			mut: func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagAT }},
		{name: "authData mit Byte hinter dem Schlüssel", check: "attestedData",
			mut: func(p *webauthntest.Parts) { p.Trailing = []byte{0} }},

		// Prüfungen.
		{name: "type webauthn.get", check: "clientDataType", mut: clientData("type", "webauthn.get")},
		{name: "fremde Challenge", check: "challenge", mut: clientData("challenge", testChallenge+"A")},
		{name: "Challenge nicht angenommen", check: "challenge",
			exp: func(e *webauthn.RegistrationExpect) { e.ChallengeOK = func(string) bool { return false } }},
		{name: "ChallengeOK fehlt", check: "challenge",
			exp: func(e *webauthn.RegistrationExpect) { e.ChallengeOK = nil }},
		{name: "origin fremd", check: "origin", mut: clientData("origin", "https://evil.example")},
		{name: "origin mit Port", check: "origin", mut: clientData("origin", "https://alarm.tunero.dev:443")},
		{name: "origin mit Schrägstrich", check: "origin", mut: clientData("origin", "https://alarm.tunero.dev/")},
		{name: "origin http", check: "origin", mut: clientData("origin", "http://alarm.tunero.dev")},
		{name: "crossOrigin true", check: "crossOrigin", mut: clientData("crossOrigin", true)},
		{name: "topOrigin vorhanden", check: "crossOrigin", mut: clientData("topOrigin", "https://alarm.tunero.dev")},
		{name: "fmt leer", check: "attestationFormat", mut: func(p *webauthntest.Parts) { p.Fmt = "" }},
		{name: "fmt tpm", check: "attestationFormat", mut: func(p *webauthntest.Parts) { p.Fmt = "tpm" }},
		{name: "fmt Packed", check: "attestationFormat", mut: func(p *webauthntest.Parts) { p.Fmt = "Packed" }},
		{name: "fmt packed als Selbstattestierung mit fmt none", check: "attestationStatement",
			mut: func(p *webauthntest.Parts) { webauthntest.Packed(p); p.Fmt = "none" }},
		{name: "attStmt nicht leer", check: "attestationStatement",
			mut: func(p *webauthntest.Parts) { p.AttStmt = cbortest.Map{{"x", 1}} }},
		{name: "fmt packed, attStmt leer", check: "attestationStatement", backstop: "selfAttestation",
			mut: func(p *webauthntest.Parts) { p.Fmt = "packed" }},
		{name: "packed mit x5c", check: "attestationStatement",
			mut: stmt(func(m cbortest.Map) cbortest.Map { return append(m, cbortest.KV{"x5c", []any{[]byte{0x30, 0}}}) })},
		{name: "packed mit ecdaaKeyId", check: "attestationStatement",
			mut: stmt(func(m cbortest.Map) cbortest.Map { return append(m, cbortest.KV{"ecdaaKeyId", []byte{1}}) })},
		{name: "packed mit weiterem Schlüssel", check: "attestationStatement",
			mut: stmt(func(m cbortest.Map) cbortest.Map { return append(m, cbortest.KV{"x", 1}) })},
		{name: "packed ohne alg", check: "attestationStatement", backstop: "selfAttestation",
			mut: stmt(func(m cbortest.Map) cbortest.Map { return m[1:] })},
		{name: "packed ohne sig", check: "attestationStatement", backstop: "selfAttestation",
			mut: stmt(func(m cbortest.Map) cbortest.Map { return m[:1] })},
		{name: "packed, alg als Text", check: "attestationStatement", backstop: "selfAttestation",
			mut: stmt(func(m cbortest.Map) cbortest.Map { m[0][1] = "ES256"; return m })},
		{name: "packed, sig als Text", check: "attestationStatement", backstop: "selfAttestation",
			mut: stmt(func(m cbortest.Map) cbortest.Map { m[1][1] = "sig"; return m })},
		{name: "packed, alg umbenannt", check: "attestationStatement", backstop: "selfAttestation",
			mut: stmt(func(m cbortest.Map) cbortest.Map { m[0][0] = "Alg"; return m })},
		{name: "packed, Signatur falsch", check: "selfAttestation",
			mut: packed(func(p *webauthntest.Parts) {
				p.SelfSigEdit = func(sig []byte) []byte { sig[len(sig)-1] ^= 0x01; return sig }
			})},
		{name: "packed, Signatur leer", check: "selfAttestation",
			mut: packed(func(p *webauthntest.Parts) { p.SelfSigEdit = func([]byte) []byte { return []byte{} } })},
		{name: "packed, Byte hinter der Signatur", check: "selfAttestation",
			mut: packed(func(p *webauthntest.Parts) {
				p.SelfSigEdit = func(sig []byte) []byte { return append(sig, 0) }
			})},
		{name: "packed, Signatur ohne clientDataHash", check: "selfAttestation",
			mut: packed(func(p *webauthntest.Parts) {
				p.SelfSigned = func(ad, _ []byte) []byte { return ad }
			})},
		{name: "packed, Signatur über fremdes clientData", check: "selfAttestation",
			mut: packed(func(p *webauthntest.Parts) {
				p.SelfSigned = func(ad, _ []byte) []byte {
					h := sha256.Sum256([]byte(`{"type":"webauthn.create"}`))
					return append(ad, h[:]...)
				}
			})},
		{name: "packed, Signatur mit fremdem Schlüssel", check: "selfAttestation",
			mut: packed(func(p *webauthntest.Parts) {
				p.Signer = webauthntest.NewSigner(webauthn.AlgES256)
			})},
		{name: "packed, AAGUID nicht null", check: "selfAttestation",
			mut: packed(func(p *webauthntest.Parts) { p.AAGUID = bytes.Repeat([]byte{0xad}, 16) })},
		{name: "packed, AAGUID ein Bit", check: "selfAttestation",
			mut: packed(func(p *webauthntest.Parts) { p.AAGUID = append(make([]byte, 15), 1) })},
		{name: "packed, alg passt nicht zum Schlüssel", check: "selfAttestation",
			mut: packed(func(p *webauthntest.Parts) {
				p.SelfStmtEdit = func(m cbortest.Map) cbortest.Map {
					m[0][1] = otherAlg(m[0][1].(int))
					return m
				}
			})},
		{name: "packed, alg EdDSA", check: "selfAttestation",
			mut: stmt(func(m cbortest.Map) cbortest.Map { m[0][1] = -8; return m })},
		{name: "rpIdHash von other.example", check: "rpIDHash",
			mut: func(p *webauthntest.Parts) { p.RPIDHash = other[:] }},
		{name: "UP nicht gesetzt", check: "userPresent",
			mut: func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagUP }},
		{name: "UV nicht gesetzt", check: "userVerified",
			mut: func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagUV }},
		{name: "BE=0 BS=1", check: "backupFlags",
			mut: func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagBE }},
		{name: "Schlüssel EdDSA (alg −8)", check: "algAllowed",
			mut: coseKey(cbortest.Map{{1, 1}, {3, -8}, {-1, 6}, {-2, []byte(edPub)}})},
		{name: "Schlüssel kty 1", check: "algAllowed", mut: coseWith(1, 1)},
		{name: "Schlüssel ohne alg", check: "algAllowed", mut: coseWith(3, dropT{})},
		{name: "Schlüssel RSA 1024 Bit", check: "algAllowed",
			mut: coseKey(cbortest.Map{{1, 3}, {3, webauthn.AlgRS256}, {-1, bytes.Repeat([]byte{0xc3}, 128)}, {-2, []byte{1, 0, 1}}})},
		{name: "Schlüssel ES256, Punkt nicht auf der Kurve", check: "algAllowed",
			mut: coseKey(cbortest.Map{{1, 2}, {3, webauthn.AlgES256}, {-1, 1}, {-2, bytes.Repeat([]byte{1}, 32)}, {-3, bytes.Repeat([]byte{2}, 32)}})},
		{name: "Schlüssel leere Map", check: "algAllowed", mut: coseKey(cbortest.Map{})},
		{name: "Credential-ID 15 Bytes", check: "credentialIDLength",
			mut: func(p *webauthntest.Parts) { p.CredID = bytes.Repeat([]byte{0x15}, 15) }},
		{name: "Credential-ID 1024 Bytes", check: "credentialIDLength",
			mut: func(p *webauthntest.Parts) { p.CredID = bytes.Repeat([]byte{0x24}, 1024) }},
		{name: "Credential-ID vergeben", check: "credentialIDUnique",
			exp: func(e *webauthn.RegistrationExpect) { e.CredentialTaken = func([]byte) bool { return true } }},
		{name: "CredentialTaken fehlt", check: "credentialIDUnique",
			exp: func(e *webauthn.RegistrationExpect) { e.CredentialTaken = nil }},
	}
})

// build setzt einen Fall für alg zusammen; genau eine Änderung, sonst
// bricht der Test ab.
func (tc rejectCase) build(t *testing.T, alg int) (webauthn.RegistrationInput, webauthn.RegistrationExpect) {
	t.Helper()
	if (tc.mut == nil) == (tc.exp == nil) {
		t.Fatalf("Fall %q: genau eine Änderung (mut oder exp) verlangt", tc.name)
	}
	var muts []webauthntest.Mutation
	if tc.mut != nil {
		muts = append(muts, tc.mut)
	}
	in := authenticators()[alg].Register(testRP, testChallenge, muts...)
	exp := expect()
	if tc.exp != nil {
		tc.exp(&exp)
	}
	return in, exp
}

func TestRegistrationRejects(t *testing.T) {
	for _, tc := range rejectCases() {
		for _, alg := range algs {
			t.Run(algName(alg)+"/"+tc.name, func(t *testing.T) {
				in, exp := tc.build(t, alg)
				reg, err := webauthn.VerifyRegistration(in, exp)
				if got := webauthn.CheckName(err); got != tc.check {
					t.Fatalf("gescheitert an %q (%v), erwartet %q", got, err, tc.check)
				}
				if !reflect.DeepEqual(reg, webauthn.Registration{}) {
					t.Errorf("Ergebnis trotz Fehler: %+v", reg)
				}
			})
		}
	}
}

// TestRegistrationEmptyRP: Eine leere Erwartung nimmt nie etwas an, auch
// wenn die Antwort für genau diese leeren Werte gebaut ist.
func TestRegistrationEmptyRP(t *testing.T) {
	a := authenticators()[webauthn.AlgES256]
	for _, tc := range []struct {
		name  string
		rp    webauthn.RP
		check string
	}{
		{"origin leer", webauthn.RP{ID: testRP.ID}, "origin"},
		{"RP-ID leer", webauthn.RP{Origin: testRP.Origin}, "rpIDHash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := a.Register(tc.rp, testChallenge)
			exp := expect()
			exp.RP = tc.rp
			_, err := webauthn.VerifyRegistration(in, exp)
			if got := webauthn.CheckName(err); got != tc.check {
				t.Fatalf("gescheitert an %q (%v), erwartet %q", got, err, tc.check)
			}
		})
	}
}

// TestRegistrationCheckOrder hält die Reihenfolge fest (Plan Aufgabe 7,
// Entscheidung R5: Leser vor den Prüfungen, die ihr Ergebnis lesen).
func TestRegistrationCheckOrder(t *testing.T) {
	names, structural := webauthn.RegistrationChecks()
	want := []string{
		"clientDataParse", "clientDataType", "challenge", "origin", "crossOrigin",
		"attestationParse", "attestationFormat", "attestationStatement",
		"authDataParse", "attestedData", "rpIDHash", "userPresent", "userVerified",
		"backupFlags", "algAllowed", "selfAttestation", "credentialIDLength", "credentialIDUnique",
	}
	if !slices.Equal(names, want) {
		t.Errorf("Reihenfolge\n %v\nerwartet\n %v", names, want)
	}
	wantStructural := map[string]bool{"clientDataParse": true, "attestationParse": true, "authDataParse": true, "attestedData": true}
	if !reflect.DeepEqual(structural, wantStructural) {
		t.Errorf("Leser %v, erwartet %v", structural, wantStructural)
	}
}

// loadBearingCase ist ein abzulehnender Fall für
// TestEveryCheckIsLoadBearing: verify prüft ihn für alg mit der Prüfung skip
// abgeschaltet ("" = alle Prüfungen). backstop ist die Prüfung, die ihn ohne
// check auffängt ("" = keine).
type loadBearingCase struct {
	name, check, backstop string
	verify                func(t *testing.T, alg int, skip string) error
}

// TestEveryCheckIsLoadBearing (Entwurf §4 Bedingung 1, §14.1), für die
// Anlage und die Anmeldung: Jeder Fall scheitert mit allen Prüfungen an
// genau seiner. Ist genau sie abgeschaltet, geht er durch – oder scheitert
// an genau der zweiten Verteidigung, die er nennt (backstop). Jede Prüfung
// hat mindestens einen Fall ohne zweite Verteidigung: Ohne sie käme dieser
// falsche Fall also durch. Leser lassen sich nicht abschalten: Ihr Fall
// scheitert auch mit dem Hebel an ihnen.
func TestEveryCheckIsLoadBearing(t *testing.T) {
	t.Run("Anlage", func(t *testing.T) {
		var cases []loadBearingCase
		for _, tc := range rejectCases() {
			cases = append(cases, loadBearingCase{
				name: tc.name, check: tc.check, backstop: tc.backstop,
				verify: func(t *testing.T, alg int, skip string) error {
					in, exp := tc.build(t, alg)
					_, err := webauthn.VerifyRegistrationSkip(in, exp, skip)
					return err
				},
			})
		}
		names, structural := webauthn.RegistrationChecks()
		checkLoadBearing(t, names, structural, cases)
	})
	t.Run("Anmeldung", func(t *testing.T) {
		names, structural := webauthn.AssertionChecks()
		checkLoadBearing(t, names, structural, assertionLoadBearing())
	})
}

func checkLoadBearing(t *testing.T, names []string, structural map[string]bool, cases []loadBearingCase) {
	covered := map[string]bool{}
	for _, tc := range cases {
		if !slices.Contains(names, tc.check) {
			t.Errorf("Fall %q nennt die unbekannte Prüfung %q", tc.name, tc.check)
			continue
		}
		if tc.backstop != "" && (structural[tc.check] || !slices.Contains(names, tc.backstop) || tc.backstop == tc.check) {
			t.Errorf("Fall %q: zweite Verteidigung %q unbekannt, gleich der Prüfung oder bei einem Leser", tc.name, tc.backstop)
			continue
		}
		if tc.backstop == "" {
			covered[tc.check] = true
		}
		for _, alg := range algs {
			t.Run(algName(alg)+"/"+tc.name, func(t *testing.T) {
				if err := tc.verify(t, alg, ""); webauthn.CheckName(err) != tc.check {
					t.Fatalf("mit allen Prüfungen: %v, erwartet %q", err, tc.check)
				}
				err := tc.verify(t, alg, tc.check)
				switch {
				case structural[tc.check]:
					if webauthn.CheckName(err) != tc.check {
						t.Fatalf("Leser %q abgeschaltet: %v – er darf sich nicht abschalten lassen", tc.check, err)
					}
				case tc.backstop != "":
					if webauthn.CheckName(err) != tc.backstop {
						t.Fatalf("ohne %q: %v, erwartet die zweite Verteidigung %q", tc.check, err, tc.backstop)
					}
				case err != nil:
					t.Fatalf("ohne %q: %v – der Fall verletzt mehr als diese Prüfung", tc.check, err)
				}
			})
		}
	}
	for _, n := range names {
		if !covered[n] {
			t.Errorf("Prüfung %q hat keinen Fall, der ohne sie durchginge", n)
		}
	}
}
