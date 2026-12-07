package webauthn

import (
	"strings"
	"testing"
)

// specStep ordnet einen Schritt der Spezifikation einer benannten Prüfung
// zu oder sagt, warum er entfällt („entfällt: <Grund>“). extra sind Zeilen,
// die im Entwurf keine eigene Zeile haben (Entscheidung R5).
type specStep struct {
	step, check string
	extra       bool
}

// registrationSteps sind die Schritte von WebAuthn Level 3 §7.1 in der
// Fassung der Tabelle in Entwurf §6.1 (Spalte „Schritt der Spezifikation“).
var registrationSteps = []specStep{
	{step: "Antwort ist eine Attestierungs-Antwort", check: "entfällt: Felder kommen einzeln per Formular; fehlt eines → form"},
	{step: "clientDataJSON als UTF-8 lesen, JSON parsen", check: "clientDataParse"},
	{step: `C.type == "webauthn.create"`, check: "clientDataType"},
	{step: "C.challenge = Challenge der Optionen", check: "challenge"},
	{step: "C.origin erwartet", check: "origin"},
	{step: "C.crossOrigin / C.topOrigin", check: "crossOrigin"},
	{step: "Hash von clientDataJSON", check: "entfällt: bei none keine Attestierungs-Signatur"},
	{step: "attestationObject CBOR-dekodieren: fmt, authData, attStmt", check: "attestationParse"},
	{step: "authData lesen: mindestens 37 Bytes", check: "authDataParse", extra: true},
	{step: "rpIdHash = SHA-256(RP-ID)", check: "rpIDHash"},
	{step: "UP gesetzt", check: "userPresent"},
	{step: "UV gesetzt (verlangt)", check: "userVerified"},
	{step: "BE nicht gesetzt ⇒ BS nicht gesetzt", check: "backupFlags"},
	{step: "AT gesetzt, attestedCredentialData lesbar", check: "attestedData"},
	{step: "alg des Schlüssels ∈ pubKeyCredParams", check: "algAllowed"},
	{step: "Extensions wie erwartet", check: "entfällt: wir verlangen keine; vorhandene werden gelesen und übergangen"},
	{step: "fmt bekannt", check: "attestationFormat"},
	{step: "attStmt gemäß Format", check: "attestationStatement"},
	{step: "Vertrauen in die Attestierung", check: "entfällt: none = keine Aussage über das Gerät (gewollt)"},
	{step: "Credential-ID ≤ 1 023 Bytes", check: "credentialIDLength"},
	{step: "Credential-ID noch nirgends vergeben", check: "credentialIDUnique"},
	{step: "Datensatz anlegen", check: "entfällt: legt der Aufrufer an (model.Passkey, Entwurf §8.1)"},
}

// specRowsRegistration ist die Zahl der Zeilen der Tabelle in Entwurf §6.1.
const specRowsRegistration = 21

// assertionSteps sind die Schritte von WebAuthn Level 3 §7.2 in der Fassung
// der Tabelle in Entwurf §6.2.
var assertionSteps = []specStep{
	{step: "kein Schritt der Spezifikation: Grenzen je Feld (Entwurf §13)", check: "inputSize", extra: true},
	{step: "allowCredentials enthält die id", check: "entfällt: leer (auffindbare Passkeys); stattdessen credentialKnown"},
	{step: "Benutzer bestimmen: userHandle vorhanden, gehört zum Besitzer", check: "userHandle"},
	{step: "Datensatz zur Credential-ID", check: "credentialKnown"},
	{step: "Datensatz gilt noch", check: "credentialValid"},
	{step: "clientDataJSON lesen", check: "clientDataParse"},
	{step: `C.type == "webauthn.get"`, check: "clientDataType"},
	{step: "C.challenge", check: "challenge"},
	{step: "C.origin", check: "origin"},
	{step: "crossOrigin/topOrigin", check: "crossOrigin"},
	{step: "authenticatorData lesen", check: "authDataParse"},
	{step: "rpIdHash", check: "rpIDHash"},
	{step: "UP", check: "userPresent"},
	{step: "UV", check: "userVerified"},
	{step: "BE/BS", check: "backupFlags"},
	{step: "Extensions", check: "entfällt: wir verlangen keine; vorhandene werden gelesen und übergangen"},
	{step: "Signatur über authData ‖ SHA-256(clientDataJSON)", check: "signature"},
	{step: "signCount", check: "signCount"},
	{step: "Datensatz fortschreiben", check: "entfällt: schreibt der Aufrufer fort – sign_count, backup_state, last_used_at (Entwurf §8.2)"},
}

// specRowsAssertion ist die Zahl der Zeilen der Tabelle in Entwurf §6.2.
const specRowsAssertion = 18

// TestSpecStepsMapped (Entwurf §6, §14.1): Jeder Schritt ist einer
// Prüfung zugeordnet oder entfällt mit Grund; jede genannte Prüfung gibt es,
// und jede Prüfung steht in der Tabelle.
func TestSpecStepsMapped(t *testing.T) {
	names, _ := checkNames(registrationChecks)
	checkSpecSteps(t, "Anlage", registrationSteps, specRowsRegistration, names)

	names, _ = checkNames(assertionChecks)
	checkSpecSteps(t, "Anmeldung", assertionSteps, specRowsAssertion, names)
}

// checkSpecSteps prüft eine Tabelle steps gegen die Namen der Prüfungen
// in ihrer Reihenfolge im Code.
func checkSpecSteps(t *testing.T, what string, steps []specStep, specRows int, names []string) {
	t.Helper()
	exists := map[string]bool{}
	for _, n := range names {
		exists[n] = true
	}
	mapped := map[string]bool{}
	rows := 0
	for _, s := range steps {
		if !s.extra {
			rows++
		}
		if reason, ok := strings.CutPrefix(s.check, "entfällt: "); ok {
			if strings.TrimSpace(reason) == "" || s.extra {
				t.Errorf("%s, %q: entfällt ohne Grund oder als Zusatzzeile", what, s.step)
			}
			continue
		}
		if !exists[s.check] {
			t.Errorf("%s, %q: Prüfung %q gibt es nicht", what, s.step, s.check)
		}
		mapped[s.check] = true
	}
	if rows != specRows {
		t.Errorf("%s: %d Schritte aus dem Entwurf, die Tabelle dort hat %d", what, rows, specRows)
	}
	for _, n := range names {
		if !mapped[n] {
			t.Errorf("%s: Prüfung %q steht bei keinem Schritt", what, n)
		}
	}
}
