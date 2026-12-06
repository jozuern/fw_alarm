package webauthn

import "errors"

// Namen der Prüfungen, die die Leser in diesem Paket melden (Entwurf §6.1,
// §6.2). Die übrigen Namen stehen bei den Prüfungen der Anlage und der
// Anmeldung.
const (
	checkClientDataParse = "clientDataParse"
	checkAuthDataParse   = "authDataParse"
	checkAttestedData    = "attestedData"
)

// CheckError sagt, welche benannte Prüfung (Entwurf §6) scheiterte. Der
// Name ist für das Journal und die Tests; Antworten an Nicht-Angemeldete
// nennen ihn nie (Entwurf §13). Bewusst ohne Einzelheit: Welche Bytes nicht
// passten, braucht niemand, und es stünde sonst im Journal.
type CheckError struct{ Check string }

func (e CheckError) Error() string {
	return "WebAuthn-Prüfung " + e.Check + " nicht bestanden"
}

// CheckName liefert den Namen der gescheiterten Prüfung, "" wenn err kein
// CheckError ist (auch nicht eingepackt).
func CheckName(err error) string {
	var ce CheckError
	if errors.As(err, &ce) {
		return ce.Check
	}
	return ""
}
