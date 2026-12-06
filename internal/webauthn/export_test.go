package webauthn

// Zugänge der Tests im Paket webauthn_test zu inneren Teilen. Die Tests mit
// dem Software-Authenticator liegen außerhalb des Pakets, weil webauthntest
// webauthn importiert – ein Test im Paket selbst könnte es nicht nutzen.

// VerifyRegistrationSkip ist verifyRegistration mit dem Hebel skip: Die
// Prüfung dieses Namens entfällt, außer sie ist ein Leser (Entwurf §14.1,
// TestEveryCheckIsLoadBearing).
func VerifyRegistrationSkip(in RegistrationInput, exp RegistrationExpect, skip string) (Registration, error) {
	return verifyRegistration(in, exp, skip)
}

// RegistrationChecks liefert die Namen der Prüfungen der Anlage in ihrer
// Reihenfolge; structural sind die Leser, die sich nicht abschalten lassen.
func RegistrationChecks() (names []string, structural map[string]bool) {
	structural = map[string]bool{}
	for _, c := range registrationChecks {
		names = append(names, c.name)
		if c.structural {
			structural[c.name] = true
		}
	}
	return names, structural
}
