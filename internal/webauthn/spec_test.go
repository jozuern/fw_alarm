package webauthn

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// specStep ordnet einen Schritt der Spezifikation einer benannten Prüfung
// zu oder sagt, warum er entfällt („entfällt: <Grund>“). step ist der Text
// der Spalte „Schritt der Spezifikation“ der Tabelle im Entwurf ohne
// Backticks; extra sind Zeilen, die im Entwurf keine eigene Zeile haben
// (Entscheidung R5).
type specStep struct {
	step, check string
	extra       bool
}

// specDoc ist der Entwurf, dessen Tabellen §6.1 und §6.2
// TestSpecStepsMapped mit den Zuordnungen hier vergleicht (Pfad vom
// Paketordner aus, in dem go test läuft).
const specDoc = "../../docs/superpowers/specs/2026-12-06-passkey-login-design.md"

// registrationSteps sind die Schritte von WebAuthn Level 3 §7.1 in der
// Fassung der Tabelle in Entwurf §6.1 (Spalte „Schritt der Spezifikation“).
var registrationSteps = []specStep{
	{step: "Antwort ist eine Attestierungs-Antwort", check: "entfällt: Felder kommen einzeln per Formular; fehlt eines → form"},
	{step: "clientDataJSON als UTF-8 lesen, JSON parsen", check: "clientDataParse"},
	{step: `C.type == "webauthn.create"`, check: "clientDataType"},
	{step: "C.challenge = Challenge der Optionen", check: "challenge"},
	{step: "C.origin erwartet", check: "origin"},
	{step: "C.crossOrigin / C.topOrigin", check: "crossOrigin"},
	{step: "Hash von clientDataJSON", check: "entfällt: nur selfAttestation braucht ihn (bei packed)"},
	{step: "attestationObject CBOR-dekodieren: fmt, authData, attStmt", check: "attestationParse"},
	{step: "authData lesen", check: "authDataParse"},
	{step: "rpIdHash = SHA-256(RP-ID)", check: "rpIDHash"},
	{step: "UP gesetzt", check: "userPresent"},
	{step: "UV gesetzt (verlangt)", check: "userVerified"},
	{step: "BE nicht gesetzt ⇒ BS nicht gesetzt", check: "backupFlags"},
	{step: "AT gesetzt, attestedCredentialData lesbar", check: "attestedData"},
	{step: "alg des Schlüssels ∈ pubKeyCredParams", check: "algAllowed"},
	{step: "Extensions wie erwartet", check: "entfällt: wir verlangen keine; vorhandene werden gelesen und übergangen"},
	{step: "fmt bekannt", check: "attestationFormat"},
	{step: "attStmt gemäß Format", check: "attestationStatement"},
	{step: "Attestierungs-Signatur prüfen (packed ohne x5c = Selbstattestierung)", check: "selfAttestation"},
	{step: "Vertrauen in die Attestierung", check: "entfällt: none und Selbstattestierung = keine Aussage über das Gerät (gewollt)"},
	{step: "Credential-ID ≤ 1 023 Bytes", check: "credentialIDLength"},
	{step: "Credential-ID noch nirgends vergeben", check: "credentialIDUnique"},
	{step: "Datensatz anlegen", check: "entfällt: legt der Aufrufer an (model.Passkey, Entwurf §8.1)"},
}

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

// TestSpecStepsMapped (Entwurf §6, §14.1): Jeder Schritt ist einer
// Prüfung zugeordnet oder entfällt mit Grund; jede genannte Prüfung gibt es,
// und jede Prüfung steht in der Tabelle. Die Zuordnungen hier stimmen Zeile
// für Zeile mit den Tabellen §6.1 und §6.2 des Entwurfs überein (Schritt
// und Prüfung, „–“ = entfällt) – eine umbenannte, vertauschte, fehlende
// oder zusätzliche Zeile dort lässt den Test scheitern.
func TestSpecStepsMapped(t *testing.T) {
	doc, err := os.ReadFile(specDoc)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := specTable(string(doc), "### 6.1 ")
	if err != nil {
		t.Fatal(err)
	}
	as, err := specTable(string(doc), "### 6.2 ")
	if err != nil {
		t.Fatal(err)
	}

	names, _ := checkNames(registrationChecks)
	checkSpecSteps(t, "Anlage", registrationSteps, reg, names)

	names, _ = checkNames(assertionChecks)
	checkSpecSteps(t, "Anmeldung", assertionSteps, as, names)
}

// specRow ist eine Zeile einer Tabelle aus Entwurf §6: der Schritt ohne
// Backticks und die Prüfung („–“ = entfällt).
type specRow struct{ step, check string }

// specTable liest die erste Tabelle nach der Überschrift, die mit heading
// beginnt: Kopfzeile „| Schritt der Spezifikation | Prüfung | Regel bei uns
// |“, Trennzeile, dann die Zeilen bis zur ersten Zeile ohne „|“. Die Spalte
// „Prüfung“ ist genau ein Name in Backticks oder „–“.
func specTable(doc, heading string) ([]specRow, error) {
	lines := strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, heading) })
	if i < 0 {
		return nil, fmt.Errorf("Überschrift %q fehlt im Entwurf", heading)
	}
	for i < len(lines) && !strings.HasPrefix(lines[i], "|") {
		i++
	}
	if i+1 >= len(lines) || lines[i] != "| Schritt der Spezifikation | Prüfung | Regel bei uns |" || lines[i+1] != "|---|---|---|" {
		return nil, fmt.Errorf("%s: Tabelle ohne die erwartete Kopfzeile", heading)
	}
	var rows []specRow
	for _, l := range lines[i+2:] {
		if !strings.HasPrefix(l, "|") {
			break
		}
		cells := strings.Split(strings.Trim(l, "|"), " | ")
		if len(cells) < 3 {
			return nil, fmt.Errorf("%s: Zeile %q hat keine drei Spalten", heading, l)
		}
		step, check := strings.TrimSpace(cells[0]), strings.TrimSpace(cells[1])
		if name, ok := strings.CutPrefix(check, "`"); ok && strings.HasSuffix(name, "`") && !strings.ContainsAny(name[:len(name)-1], "` ") {
			check = name[:len(name)-1]
		} else if check != "–" {
			return nil, fmt.Errorf("%s: Spalte „Prüfung“ %q ist weder ein Name in Backticks noch „–“", heading, check)
		}
		rows = append(rows, specRow{step: strings.ReplaceAll(step, "`", ""), check: check})
	}
	return rows, nil
}

// checkSpecSteps prüft eine Tabelle steps gegen die Zeilen rows des
// Entwurfs und gegen die Namen der Prüfungen in ihrer Reihenfolge im Code.
func checkSpecSteps(t *testing.T, what string, steps []specStep, rows []specRow, names []string) {
	t.Helper()
	exists := map[string]bool{}
	for _, n := range names {
		exists[n] = true
	}
	mapped := map[string]bool{}
	var fromSteps []specRow
	for _, s := range steps {
		reason, skipped := strings.CutPrefix(s.check, "entfällt: ")
		if !s.extra {
			row := specRow{step: s.step, check: s.check}
			if skipped {
				row.check = "–"
			}
			fromSteps = append(fromSteps, row)
		}
		if skipped {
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
	if !slices.Equal(fromSteps, rows) {
		t.Errorf("%s: Zuordnung hier und Tabelle im Entwurf weichen ab", what)
		for i := range max(len(fromSteps), len(rows)) {
			var a, b specRow
			if i < len(fromSteps) {
				a = fromSteps[i]
			}
			if i < len(rows) {
				b = rows[i]
			}
			if a != b {
				t.Errorf("  Zeile %d: hier %q → %q, Entwurf %q → %q", i+1, a.step, a.check, b.step, b.check)
			}
		}
	}
	for _, n := range names {
		if !mapped[n] {
			t.Errorf("%s: Prüfung %q steht bei keinem Schritt", what, n)
		}
	}
}
