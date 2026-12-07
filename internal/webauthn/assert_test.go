package webauthn_test

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"fwalarm/internal/webauthn"
	"fwalarm/internal/webauthn/cbortest"
	"fwalarm/internal/webauthn/webauthntest"
)

// Prüfung der Anmeldung (Entwurf §6.2, §14.1) mit dem Software-Authenticator.
// Wie bei der Anlage ändert jeder abzulehnende Fall gegenüber einer gültigen
// Anmeldung genau EINE Sache: die Antwort (Mutation), die Erwartung des
// Servers oder den gespeicherten Datensatz.

// loginChallenge steht für ein Challenge-Token mit Zweck „Anmeldung“, so wie
// es in clientDataJSON steht.
const loginChallenge = "AUwAAAAAZ5mXcBEREREREREREREREREREVVVVVVVVVVVVVVVVVVVVVU"

var (
	// testHandle ist der Handle des Kontos, dem die Passkeys der Tests
	// gehören; otherHandle der des anderen Kontos.
	testHandle  = bytes.Repeat([]byte{0x48}, 32)
	otherHandle = bytes.Repeat([]byte{0x4f}, 32)
)

// passkey ist ein angelegter Passkey: der Datensatz, wie ihn der Server
// nach der geprüften Anlage speichert, und seine Credential-ID.
type passkey struct {
	credID []byte
	stored webauthn.StoredCredential
}

// registered legt mit jedem Authenticator der Tests einen Passkey an –
// über VerifyRegistration, so wie der Server es tut. Die Anmeldungen laufen
// danach mit demselben Authenticator.
var registered = sync.OnceValue(func() map[int]passkey {
	m := map[int]passkey{}
	for _, alg := range algs {
		reg, err := webauthn.VerifyRegistration(authenticators()[alg].Register(testRP, testChallenge), expect())
		if err != nil {
			panic(err)
		}
		m[alg] = passkey{credID: reg.CredentialID, stored: webauthn.StoredCredential{
			Alg:            reg.Alg,
			PublicKeySPKI:  reg.PublicKeySPKI,
			SignCount:      reg.SignCount,
			BackupEligible: reg.BackupEligible,
			UserHandle:     testHandle,
			Valid:          true,
		}}
	}
	return m
})

// assertExpect ist die Erwartung des Servers: Lookup kennt genau die
// Credential-ID credID mit dem Datensatz stored.
func assertExpect(credID []byte, stored webauthn.StoredCredential) webauthn.AssertionExpect {
	return webauthn.AssertionExpect{
		RP:          testRP,
		ChallengeOK: func(c string) bool { return c == loginChallenge },
		Lookup: func(id []byte) (webauthn.StoredCredential, bool) {
			if bytes.Equal(id, credID) {
				return stored, true
			}
			return webauthn.StoredCredential{}, false
		},
	}
}

func TestAssertionOK(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mut    webauthntest.Mutation            // nil = unverändert
		stored func(*webauthn.StoredCredential) // nil = wie angelegt
	}{
		{name: "Zähler 0 → 0 (zählt nicht, wie iCloud)"},
		{name: "Zähler 0 → 1", mut: func(p *webauthntest.Parts) { p.SignCount = 1 }},
		{name: "Zähler 5 → 6",
			mut:    func(p *webauthntest.Parts) { p.SignCount = 6 },
			stored: func(s *webauthn.StoredCredential) { s.SignCount = 5 }},
		{name: "crossOrigin fehlt (Safari)", mut: func(p *webauthntest.Parts) { delete(p.ClientData, "crossOrigin") }},
		{name: "mit Extensions", mut: func(p *webauthntest.Parts) {
			p.Flags |= webauthntest.FlagED
			p.Trailing = cbortest.Encode(cbortest.Map{{"credProtect", 2}})
		}},
		{name: "unbekannter Eintrag im clientData", mut: func(p *webauthntest.Parts) {
			p.ClientData["other_keys_can_be_added_here"] = "do not compare clientDataJSON against a template"
		}},
		{name: "BE=1 BS=0", mut: func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagBS }},
		{name: "BE=0 BS=0, gespeichert ohne BE",
			mut:    func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagBE | webauthntest.FlagBS },
			stored: func(s *webauthn.StoredCredential) { s.BackupEligible = false }},
	} {
		for _, alg := range algs {
			t.Run(algName(alg)+"/"+tc.name, func(t *testing.T) {
				pk := registered()[alg]
				stored := pk.stored
				if tc.stored != nil {
					tc.stored(&stored)
				}
				var parts webauthntest.Parts
				muts := []webauthntest.Mutation{func(p *webauthntest.Parts) { parts = *p }}
				if tc.mut != nil {
					muts = slices.Insert(muts, 0, tc.mut)
				}
				in := authenticators()[alg].Assert(testRP, loginChallenge, testHandle, muts...)
				if !bytes.Equal(in.CredentialID, pk.credID) {
					t.Fatalf("Anmeldung mit Credential-ID %x, angelegt %x", in.CredentialID, pk.credID)
				}

				var gotChallenge string
				var gotCredID []byte
				exp := assertExpect(pk.credID, stored)
				lookup := exp.Lookup
				exp.ChallengeOK = func(c string) bool { gotChallenge = c; return c == loginChallenge }
				exp.Lookup = func(id []byte) (webauthn.StoredCredential, bool) { gotCredID = id; return lookup(id) }

				res, err := webauthn.VerifyAssertion(in, exp)
				if err != nil {
					t.Fatalf("abgelehnt: %v", err)
				}
				want := webauthn.Assertion{
					SignCount:   parts.SignCount,
					BackupState: parts.Flags&webauthntest.FlagBS != 0,
					Challenge:   loginChallenge,
				}
				if res != want {
					t.Fatalf("Ergebnis %+v, erwartet %+v", res, want)
				}
				if gotChallenge != loginChallenge {
					t.Errorf("ChallengeOK bekam %q", gotChallenge)
				}
				// Lookup bekommt eine Kopie der Credential-ID.
				clear(in.CredentialID)
				if !bytes.Equal(gotCredID, pk.credID) {
					t.Errorf("Lookup bekam %x, erwartet %x (oder hängt an der Eingabe)", gotCredID, pk.credID)
				}
			})
		}
	}
}

// assertCase ist eine Anmeldung, die genau an check scheitern muss: gebaut
// aus der gültigen Grundform mit genau einer Änderung – mut, exp ODER
// stored. backstop ist die Prüfung, die den Fall auffängt, wenn check
// abgeschaltet ist (eine zweite Verteidigung, etwa die Grenze eines Feldes
// vor dem Leser, der sie noch einmal zieht); leer heißt: Ohne check ginge
// der Fall durch.
type assertCase struct {
	name, check, backstop string
	mut                   webauthntest.Mutation
	exp                   func(*webauthn.AssertionExpect)
	stored                func(*webauthn.StoredCredential)
}

// Die Grundform der abzulehnenden Fälle zählt wie ein YubiKey: gespeichert
// 6, die Anmeldung meldet 7 – so lassen sich die Fälle des Zählers mit
// einer Änderung bauen.
const (
	baseStoredCount uint32 = 6
	baseNewCount    uint32 = 7
)

// otherSigners hält je Algorithmus einen zweiten Schlüssel derselben Art.
var otherSigners = sync.OnceValue(func() map[int]crypto.Signer {
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	rs, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return map[int]crypto.Signer{webauthn.AlgES256: ec, webauthn.AlgRS256: rs}
})

// otherSigner tauscht den Schlüssel, der signiert, gegen den anderen
// derselben Art aus otherSigners.
func otherSigner(p *webauthntest.Parts) {
	switch p.Signer.(type) {
	case *ecdsa.PrivateKey:
		p.Signer = otherSigners()[webauthn.AlgES256]
	case *rsa.PrivateKey:
		p.Signer = otherSigners()[webauthn.AlgRS256]
	}
}

var assertCases = sync.OnceValue(func() []assertCase {
	other := sha256.Sum256([]byte("other.example"))
	return []assertCase{
		// Grenzen je Feld (Entwurf §13).
		{name: "Signatur 1025 Bytes", check: "inputSize", backstop: "signature",
			mut: func(p *webauthntest.Parts) { p.Signature = make([]byte, 1025) }},
		{name: "authenticatorData über 2048 Bytes", check: "inputSize",
			mut: func(p *webauthntest.Parts) {
				// Sonst gültig und signiert: Extensions-Map mit 2 KB Bytes.
				p.Flags |= webauthntest.FlagED
				p.Trailing = cbortest.Encode(cbortest.Map{{"x", make([]byte, 2048)}})
			}},
		{name: "clientDataJSON über 4096 Bytes", check: "inputSize", backstop: "clientDataParse",
			mut: clientData("pad", strings.Repeat("a", 4096))},
		{name: "Credential-ID leer", check: "inputSize", backstop: "credentialKnown",
			mut: func(p *webauthntest.Parts) { p.CredID = []byte{} }},
		{name: "Credential-ID 1024 Bytes", check: "inputSize", backstop: "credentialKnown",
			mut: func(p *webauthntest.Parts) { p.CredID = bytes.Repeat([]byte{0x24}, 1024) }},
		{name: "Benutzer-Handle leer", check: "inputSize", backstop: "userHandle",
			mut: func(p *webauthntest.Parts) { p.UserHandle = []byte{} }},
		{name: "Benutzer-Handle 65 Bytes", check: "inputSize", backstop: "userHandle",
			mut: func(p *webauthntest.Parts) { p.UserHandle = bytes.Repeat([]byte{0x48}, 65) }},

		// Leser (nicht abschaltbar).
		{name: "Credential-ID unbekannt", check: "credentialKnown",
			mut: func(p *webauthntest.Parts) { p.CredID = bytes.Repeat([]byte{0x55}, 32) }},
		{name: "Lookup fehlt", check: "credentialKnown",
			exp: func(e *webauthn.AssertionExpect) { e.Lookup = nil }},
		{name: "clientData kein JSON", check: "clientDataParse",
			mut: func(p *webauthntest.Parts) { p.ClientDataJSON = []byte("kein JSON") }},
		{name: "authData 36 Bytes", check: "authDataParse",
			mut: func(p *webauthntest.Parts) { p.AuthData = make([]byte, 36) }},
		{name: "authData mit AT", check: "authDataParse",
			mut: func(p *webauthntest.Parts) { p.Flags |= webauthntest.FlagAT }},
		{name: "authData mit Byte dahinter", check: "authDataParse",
			mut: func(p *webauthntest.Parts) { p.Trailing = []byte{0} }},

		// Prüfungen.
		{name: "Handle des anderen Kontos", check: "userHandle",
			mut: func(p *webauthntest.Parts) { p.UserHandle = otherHandle }},
		{name: "Handle mit einem Byte mehr", check: "userHandle",
			mut: func(p *webauthntest.Parts) { p.UserHandle = append(bytes.Clone(testHandle), 0x48) }},
		{name: "Datensatz entwertet (Passwort geändert)", check: "credentialValid",
			stored: func(s *webauthn.StoredCredential) { s.Valid = false }},
		{name: "type webauthn.create", check: "clientDataType", mut: clientData("type", "webauthn.create")},
		{name: "fremde Challenge", check: "challenge", mut: clientData("challenge", loginChallenge+"A")},
		{name: "Challenge nicht angenommen", check: "challenge",
			exp: func(e *webauthn.AssertionExpect) { e.ChallengeOK = func(string) bool { return false } }},
		{name: "ChallengeOK fehlt", check: "challenge",
			exp: func(e *webauthn.AssertionExpect) { e.ChallengeOK = nil }},
		{name: "origin mit anderem Port", check: "origin", mut: clientData("origin", "https://alarm.tunero.dev:8443")},
		{name: "origin fremd", check: "origin", mut: clientData("origin", "https://evil.example")},
		{name: "crossOrigin true", check: "crossOrigin", mut: clientData("crossOrigin", true)},
		{name: "topOrigin vorhanden", check: "crossOrigin", mut: clientData("topOrigin", "https://alarm.tunero.dev")},
		{name: "rpIdHash von other.example", check: "rpIDHash",
			mut: func(p *webauthntest.Parts) { p.RPIDHash = other[:] }},
		{name: "UP nicht gesetzt", check: "userPresent",
			mut: func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagUP }},
		{name: "UV nicht gesetzt", check: "userVerified",
			mut: func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagUV }},
		{name: "BE anders als gespeichert", check: "backupFlags",
			stored: func(s *webauthn.StoredCredential) { s.BackupEligible = false }},
		{name: "BE fehlt, gespeichert mit BE", check: "backupFlags",
			mut: func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagBE | webauthntest.FlagBS }},
		{name: "Signatur von einem anderen Schlüssel", check: "signature", mut: otherSigner},
		{name: "Signatur leer", check: "signature",
			mut: func(p *webauthntest.Parts) { p.Signature = []byte{} }},
		{name: "gespeicherter Schlüssel nicht lesbar", check: "signature",
			stored: func(s *webauthn.StoredCredential) { s.PublicKeySPKI = []byte{0x30, 0x00} }},
		{name: "gespeicherter Algorithmus passt nicht zum Schlüssel", check: "signature",
			stored: func(s *webauthn.StoredCredential) {
				if s.Alg == webauthn.AlgES256 {
					s.Alg = webauthn.AlgRS256
				} else {
					s.Alg = webauthn.AlgES256
				}
			}},
		{name: "Zähler 6 → 6", check: "signCount",
			mut: func(p *webauthntest.Parts) { p.SignCount = baseStoredCount }},
		{name: "Zähler 6 → 0", check: "signCount",
			mut: func(p *webauthntest.Parts) { p.SignCount = 0 }},
		{name: "gespeichert 2^32−1 → 7", check: "signCount",
			stored: func(s *webauthn.StoredCredential) { s.SignCount = math.MaxUint32 }},
	}
})

// build setzt einen Fall für alg zusammen; genau eine Änderung, sonst
// bricht der Test ab.
func (tc assertCase) build(t *testing.T, alg int) (webauthn.AssertionInput, webauthn.AssertionExpect) {
	t.Helper()
	changes := 0
	for _, set := range []bool{tc.mut != nil, tc.exp != nil, tc.stored != nil} {
		if set {
			changes++
		}
	}
	if changes != 1 {
		t.Fatalf("Fall %q: genau eine Änderung (mut, exp oder stored) verlangt, %d", tc.name, changes)
	}
	in, exp := baseAssertion(alg, tc.mut, tc.stored)
	if tc.exp != nil {
		tc.exp(&exp)
	}
	return in, exp
}

// baseAssertion ist die Grundform (Zähler 6 → 7) für alg; mut ändert die
// Antwort, stored den Datensatz (beide nil = unverändert).
func baseAssertion(alg int, mut webauthntest.Mutation, stored func(*webauthn.StoredCredential)) (webauthn.AssertionInput, webauthn.AssertionExpect) {
	pk := registered()[alg]
	st := pk.stored
	st.SignCount = baseStoredCount
	if stored != nil {
		stored(&st)
	}
	muts := []webauthntest.Mutation{func(p *webauthntest.Parts) { p.SignCount = baseNewCount }}
	if mut != nil {
		muts = append(muts, mut)
	}
	in := authenticators()[alg].Assert(testRP, loginChallenge, testHandle, muts...)
	return in, assertExpect(pk.credID, st)
}

func TestAssertionRejects(t *testing.T) {
	for _, tc := range assertCases() {
		for _, alg := range algs {
			t.Run(algName(alg)+"/"+tc.name, func(t *testing.T) {
				in, exp := tc.build(t, alg)
				res, err := webauthn.VerifyAssertion(in, exp)
				if got := webauthn.CheckName(err); got != tc.check {
					t.Fatalf("gescheitert an %q (%v), erwartet %q", got, err, tc.check)
				}
				if res != (webauthn.Assertion{}) {
					t.Errorf("Ergebnis trotz Fehler: %+v", res)
				}
			})
		}
	}
}

// TestAssertionBaseOK: Die Grundform der abzulehnenden Fälle selbst geht
// durch – sonst bewiese keiner von ihnen etwas.
func TestAssertionBaseOK(t *testing.T) {
	for _, alg := range algs {
		t.Run(algName(alg), func(t *testing.T) {
			in, exp := baseAssertion(alg, nil, nil)
			res, err := webauthn.VerifyAssertion(in, exp)
			if err != nil {
				t.Fatalf("abgelehnt: %v", err)
			}
			if res.SignCount != baseNewCount {
				t.Errorf("Zähler %d, erwartet %d", res.SignCount, baseNewCount)
			}
		})
	}
}

// TestAssertionBackupStateWithoutEligible: BS ohne BE ist auch dann
// ungültig, wenn der Datensatz kein BE hat (BE also zum Datensatz passt).
// Zwei Änderungen gegenüber der Grundform – deshalb nicht in der Tabelle.
func TestAssertionBackupStateWithoutEligible(t *testing.T) {
	for _, alg := range algs {
		t.Run(algName(alg), func(t *testing.T) {
			pk := registered()[alg]
			stored := pk.stored
			stored.BackupEligible = false
			in := authenticators()[alg].Assert(testRP, loginChallenge, testHandle,
				func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagBE })
			_, err := webauthn.VerifyAssertion(in, assertExpect(pk.credID, stored))
			if got := webauthn.CheckName(err); got != "backupFlags" {
				t.Fatalf("gescheitert an %q (%v), erwartet backupFlags", got, err)
			}
		})
	}
}

// TestAssertionEmptyHandle: Ein leerer Handle passt nie, auch nicht zu
// einem Datensatz mit leerem Handle (ConstantTimeCompare nennt zwei leere
// gleich) – selbst wenn inputSize abgeschaltet ist.
func TestAssertionEmptyHandle(t *testing.T) {
	in, exp := baseAssertion(webauthn.AlgES256, func(p *webauthntest.Parts) { p.UserHandle = []byte{} },
		func(s *webauthn.StoredCredential) { s.UserHandle = nil })
	for skip, want := range map[string]string{"": "inputSize", "inputSize": "userHandle"} {
		_, err := webauthn.VerifyAssertionSkip(in, exp, skip)
		if got := webauthn.CheckName(err); got != want {
			t.Errorf("ohne %q: gescheitert an %q (%v), erwartet %q", skip, got, err, want)
		}
	}
}

// TestAssertionSizeLimits hält die Grenzen je Feld (Entwurf §13) genau
// fest: an der Grenze scheitert die Anmeldung nicht an inputSize, ein Byte
// darüber (oder darunter) schon. Nur das eine Feld wird ersetzt; ob die
// Anmeldung danach an einer späteren Prüfung scheitert, ist hier egal.
func TestAssertionSizeLimits(t *testing.T) {
	alg := webauthn.AlgES256
	for _, tc := range []struct {
		field  string
		set    func(*webauthn.AssertionInput, []byte)
		n      int
		inside bool
	}{
		{"Credential-ID", func(in *webauthn.AssertionInput, b []byte) { in.CredentialID = b }, 0, false},
		{"Credential-ID", func(in *webauthn.AssertionInput, b []byte) { in.CredentialID = b }, 1, true},
		{"Credential-ID", func(in *webauthn.AssertionInput, b []byte) { in.CredentialID = b }, 1023, true},
		{"Credential-ID", func(in *webauthn.AssertionInput, b []byte) { in.CredentialID = b }, 1024, false},
		{"clientDataJSON", func(in *webauthn.AssertionInput, b []byte) { in.ClientDataJSON = b }, 4096, true},
		{"clientDataJSON", func(in *webauthn.AssertionInput, b []byte) { in.ClientDataJSON = b }, 4097, false},
		{"authenticatorData", func(in *webauthn.AssertionInput, b []byte) { in.AuthenticatorData = b }, 2048, true},
		{"authenticatorData", func(in *webauthn.AssertionInput, b []byte) { in.AuthenticatorData = b }, 2049, false},
		{"Signatur", func(in *webauthn.AssertionInput, b []byte) { in.Signature = b }, 1024, true},
		{"Signatur", func(in *webauthn.AssertionInput, b []byte) { in.Signature = b }, 1025, false},
		{"Benutzer-Handle", func(in *webauthn.AssertionInput, b []byte) { in.UserHandle = b }, 0, false},
		{"Benutzer-Handle", func(in *webauthn.AssertionInput, b []byte) { in.UserHandle = b }, 1, true},
		{"Benutzer-Handle", func(in *webauthn.AssertionInput, b []byte) { in.UserHandle = b }, 64, true},
		{"Benutzer-Handle", func(in *webauthn.AssertionInput, b []byte) { in.UserHandle = b }, 65, false},
	} {
		in, exp := baseAssertion(alg, nil, nil)
		tc.set(&in, bytes.Repeat([]byte{0x61}, tc.n))
		_, err := webauthn.VerifyAssertion(in, exp)
		if got := webauthn.CheckName(err) == "inputSize"; got == tc.inside {
			t.Errorf("%s mit %d Bytes: %v (innerhalb der Grenze: %v)", tc.field, tc.n, err, tc.inside)
		}
	}
}

// TestAssertionEmptyRP: Eine leere Erwartung nimmt nie etwas an, auch wenn
// die Antwort für genau diese leeren Werte gebaut ist.
func TestAssertionEmptyRP(t *testing.T) {
	pk := registered()[webauthn.AlgES256]
	for _, tc := range []struct {
		name  string
		rp    webauthn.RP
		check string
	}{
		{"origin leer", webauthn.RP{ID: testRP.ID}, "origin"},
		{"RP-ID leer", webauthn.RP{Origin: testRP.Origin}, "rpIDHash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := authenticators()[webauthn.AlgES256].Assert(tc.rp, loginChallenge, testHandle)
			exp := assertExpect(pk.credID, pk.stored)
			exp.RP = tc.rp
			_, err := webauthn.VerifyAssertion(in, exp)
			if got := webauthn.CheckName(err); got != tc.check {
				t.Fatalf("gescheitert an %q (%v), erwartet %q", got, err, tc.check)
			}
		})
	}
}

// TestAssertionCheckOrder hält die Reihenfolge fest (Plan Aufgabe 8,
// Entscheidung R5).
func TestAssertionCheckOrder(t *testing.T) {
	names, structural := webauthn.AssertionChecks()
	want := []string{
		"inputSize", "credentialKnown", "userHandle", "credentialValid",
		"clientDataParse", "clientDataType", "challenge", "origin", "crossOrigin",
		"authDataParse", "rpIDHash", "userPresent", "userVerified", "backupFlags",
		"signature", "signCount",
	}
	if !slices.Equal(names, want) {
		t.Errorf("Reihenfolge\n %v\nerwartet\n %v", names, want)
	}
	wantStructural := map[string]bool{"credentialKnown": true, "clientDataParse": true, "authDataParse": true}
	if !reflect.DeepEqual(structural, wantStructural) {
		t.Errorf("Leser %v, erwartet %v", structural, wantStructural)
	}
}

// assertionLoadBearing sind die Fälle der Anmeldung für
// TestEveryCheckIsLoadBearing.
func assertionLoadBearing() []loadBearingCase {
	var out []loadBearingCase
	for _, tc := range assertCases() {
		out = append(out, loadBearingCase{
			name: tc.name, check: tc.check, backstop: tc.backstop,
			verify: func(t *testing.T, alg int, skip string) error {
				in, exp := tc.build(t, alg)
				_, err := webauthn.VerifyAssertionSkip(in, exp, skip)
				return err
			},
		})
	}
	return out
}
