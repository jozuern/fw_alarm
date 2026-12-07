package webauthn

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
)

// Anmeldung mit einem Passkey prüfen – WebAuthn Level 3 §7.2 „Verifying an
// Authentication Assertion“, Entwurf §6.2. Wie bei der Anlage ist jeder
// Schritt eine benannte Prüfung in assertionChecks, in der Reihenfolge des
// Plans (Entscheidung R5): zuerst die Grenzen der Felder (inputSize, Entwurf
// §13), dann der Datensatz zur Credential-ID (credentialKnown), denn der
// Handle wird mit dem Konto dieses Datensatzes verglichen.
//
// Leser (structural) sind clientDataParse, authDataParse und
// credentialKnown: Sie schreiben in assertState, was die übrigen lesen –
// credentialKnown den gespeicherten Datensatz. Ohne ihn gibt es nichts, wogegen
// die übrigen prüfen könnten; darum lässt auch er sich im Test nicht
// abschalten.
//
// Die Prüfung verbraucht die Challenge nie; das tut der Aufrufer nach dem
// Erfolg (Entwurf §5.1, §7).

// Namen der Prüfungen der Anmeldung (Entwurf §6.2), die es bei der Anlage
// nicht gibt.
const (
	checkInputSize       = "inputSize"
	checkCredentialKnown = "credentialKnown"
	checkUserHandle      = "userHandle"
	checkCredentialValid = "credentialValid"
	checkSignature       = "signature"
	checkSignCount       = "signCount"
)

// Grenzen der Felder einer Anmeldung (Entwurf §13 „Grenzen je Feld“; die
// HTTP-Seite zieht sie ebenfalls, hier noch einmal, damit die Prüfung nicht
// davon abhängt, wer sie aufruft). Die Credential-ID braucht hier nur
// mindestens ein Byte: Die Untergrenze 16 ist eine Regel der Anlage – jede
// gespeicherte ID hat mindestens 16 Bytes, eine kürzere ist also unbekannt
// und scheitert an credentialKnown. Der Benutzer-Handle ist Pflicht.
const (
	authenticatorDataMaxLen = 2048
	signatureMaxLen         = 1024
	userHandleMaxLen        = 64
)

// AssertionInput ist die Antwort des Browsers auf
// navigator.credentials.get(), so wie sie ankommt.
type AssertionInput struct {
	CredentialID, ClientDataJSON, AuthenticatorData, Signature, UserHandle []byte
}

// StoredCredential ist der gespeicherte Datensatz eines Passkeys, soweit
// die Prüfung ihn braucht. Valid sagt, ob er noch gilt (auth_stamp passt
// noch zum Konto) – das entscheidet der Aufrufer.
//
// UserHandle ist der Handle des KONTOS, dem der Eintrag gehört
// (accounts.<role>.handle, Entwurf §8.1), kein Wert je Passkey: Daran
// scheitert der Passkey eines Kontos, der sich als der des anderen
// ausgibt. Die Rolle der Anmeldung kommt danach aus dem Eintrag, nie aus
// der Anfrage.
type StoredCredential struct {
	Alg            int
	PublicKeySPKI  []byte
	SignCount      uint32
	BackupEligible bool
	UserHandle     []byte
	Valid          bool
}

// AssertionExpect ist, was der Server erwartet. ChallengeOK prüft das
// Challenge-Token aus clientDataJSON, ohne es zu verbrauchen; Lookup liefert
// den Datensatz zur Credential-ID (über beide Konten). Fehlt einer der
// beiden, nimmt die Prüfung nichts an.
type AssertionExpect struct {
	RP          RP
	ChallengeOK func(challenge string) bool
	Lookup      func(credID []byte) (StoredCredential, bool)
}

// Assertion ist eine geprüfte Anmeldung: der neue Zähler und das
// Sicherungs-Flag zum Fortschreiben des Datensatzes, dazu die Challenge aus
// clientDataJSON, die der Aufrufer verbraucht.
type Assertion struct {
	SignCount   uint32
	BackupState bool
	Challenge   string
}

// assertState ist der Stand einer Prüfung der Anmeldung: Eingabe,
// Erwartung und was die Leser gelesen haben.
type assertState struct {
	in  AssertionInput
	exp AssertionExpect

	stored StoredCredential // credentialKnown
	cd     clientData       // clientDataParse
	ad     authData         // authDataParse
}

// assertionChecks sind die Prüfungen der Anmeldung in ihrer Reihenfolge.
var assertionChecks = []check[assertState]{
	{name: checkInputSize, run: func(s *assertState) error {
		return pass(inputSizeOK(s.in))
	}},
	{name: checkCredentialKnown, structural: true, run: func(s *assertState) error {
		if s.exp.Lookup == nil {
			return errFailed
		}
		stored, ok := s.exp.Lookup(bytes.Clone(s.in.CredentialID))
		if !ok {
			return errFailed
		}
		s.stored = stored
		return nil
	}},
	{name: checkUserHandle, run: func(s *assertState) error {
		// ConstantTimeCompare nennt zwei leere Handles gleich – ein leerer
		// zählt deshalb nie, auch wenn inputSize abgeschaltet ist.
		h := s.in.UserHandle
		return pass(len(h) > 0 && subtle.ConstantTimeCompare(h, s.stored.UserHandle) == 1)
	}},
	{name: checkCredentialValid, run: func(s *assertState) error {
		return pass(s.stored.Valid)
	}},
	{name: checkClientDataParse, structural: true, run: func(s *assertState) error {
		cd, err := parseClientData(s.in.ClientDataJSON)
		s.cd = cd
		return err
	}},
	{name: checkClientDataType, run: func(s *assertState) error {
		return pass(s.cd.Type == "webauthn.get")
	}},
	{name: checkChallenge, run: func(s *assertState) error {
		return pass(s.exp.ChallengeOK != nil && s.exp.ChallengeOK(s.cd.Challenge))
	}},
	{name: checkOrigin, run: func(s *assertState) error {
		return pass(originOK(s.cd, s.exp.RP))
	}},
	{name: checkCrossOrigin, run: func(s *assertState) error {
		return pass(crossOriginOK(s.cd))
	}},
	{name: checkAuthDataParse, structural: true, run: func(s *assertState) error {
		ad, err := parseAuthData(s.in.AuthenticatorData, false)
		s.ad = ad
		return err
	}},
	{name: checkRPIDHash, run: func(s *assertState) error {
		return pass(rpIDHashOK(s.ad, s.exp.RP))
	}},
	{name: checkUserPresent, run: func(s *assertState) error {
		return pass(s.ad.flags&flagUP != 0)
	}},
	{name: checkUserVerified, run: func(s *assertState) error {
		return pass(s.ad.flags&flagUV != 0)
	}},
	{name: checkBackupFlags, run: func(s *assertState) error {
		// Dazu muss BE zum Datensatz passen: Ein Passkey wird nicht
		// nachträglich sicherbar oder unsicherbar.
		be := s.ad.flags&flagBE != 0
		return pass(backupFlagsOK(s.ad.flags) && be == s.stored.BackupEligible)
	}},
	{name: checkSignature, run: func(s *assertState) error {
		return pass(signatureOK(s))
	}},
	{name: checkSignCount, run: func(s *assertState) error {
		// 0 und 0: der Authenticator zählt nicht (iCloud). Sonst muss der
		// Zähler steigen – sonst kann es ein Klon sein.
		old, cur := s.stored.SignCount, s.ad.signCount
		return pass((old == 0 && cur == 0) || cur > old)
	}},
}

// VerifyAssertion prüft eine Anmeldung (Entwurf §6.2). Bei einem Fehler
// sagt CheckName(err), welche Prüfung scheiterte; das Ergebnis ist dann
// leer. Die Challenge verbraucht der Aufrufer nach dem Erfolg.
func VerifyAssertion(in AssertionInput, exp AssertionExpect) (Assertion, error) {
	return verifyAssertion(in, exp, "")
}

// verifyAssertion ist VerifyAssertion mit dem Hebel der Tests (runChecks).
func verifyAssertion(in AssertionInput, exp AssertionExpect, skip string) (Assertion, error) {
	s := &assertState{in: in, exp: exp}
	if err := runChecks(assertionChecks, s, skip); err != nil {
		return Assertion{}, err
	}
	return Assertion{
		SignCount:   s.ad.signCount,
		BackupState: s.ad.flags&flagBS != 0,
		Challenge:   s.cd.Challenge,
	}, nil
}

// inputSizeOK prüft die Grenzen je Feld.
func inputSizeOK(in AssertionInput) bool {
	return len(in.CredentialID) >= 1 && len(in.CredentialID) <= credIDMaxLen &&
		len(in.ClientDataJSON) <= clientDataMaxLen &&
		len(in.AuthenticatorData) <= authenticatorDataMaxLen &&
		len(in.Signature) <= signatureMaxLen &&
		len(in.UserHandle) >= 1 && len(in.UserHandle) <= userHandleMaxLen
}

// signatureOK prüft die Signatur über authenticatorData ‖
// SHA-256(clientDataJSON) mit dem gespeicherten Schlüssel – nur mit ihm,
// nie mit einem aus der Anfrage. Ein Schlüssel, der sich nicht lesen lässt,
// lässt nichts durch.
func signatureOK(s *assertState) bool {
	key, err := ParseSPKI(s.stored.Alg, s.stored.PublicKeySPKI)
	if err != nil {
		return false
	}
	cdHash := sha256.Sum256(s.in.ClientDataJSON)
	signed := append(bytes.Clone(s.ad.raw), cdHash[:]...)
	return key.Verify(signed, s.in.Signature)
}
