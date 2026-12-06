// Package webauthn ist die eigene, kleine Teilmenge von WebAuthn Level 3,
// mit der der Server Passkeys anlegt und Anmeldungen prüft – statt der
// Bibliothek go-webauthn (Entwurf
// docs/superpowers/specs/2026-12-06-passkey-login-design.md, §4).
//
// Umfang: Attestierung nur im Format „none“, Schlüssel nur ES256 (−7) und
// RS256 (−257), dazu ein CBOR-Leser für genau die Strukturen, die dafür
// nötig sind (attestationObject, COSE-Schlüssel, Extensions), und Leser für
// authenticatorData und clientDataJSON. Jeder Prüfschritt aus
// WebAuthn §7.1 und §7.2 ist eine benannte Prüfung (Entwurf §6), und ein
// Test beweist für jede, dass ohne sie der passende falsche Fall durchginge.
//
// Das Paket ist rein: keine Dateien, kein Netz. Es liest Bytes, die ein
// Angreifer schickt – jeder Leser
// darin darf nie in einen Laufzeitfehler laufen, nie nach einer ungeprüften
// Länge Speicher anlegen und lehnt alles außerhalb der erlaubten Teilmenge
// ab (Entwurf §13, „Kaputte Eingaben gegen den Leser“; Fuzz-Tests in
// fuzz_test.go).
package webauthn
