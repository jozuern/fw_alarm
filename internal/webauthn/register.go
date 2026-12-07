package webauthn

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
)

// Anlage eines Passkeys prüfen – WebAuthn Level 3 §7.1 „Registering a New
// Credential“, Entwurf §6.1. Jeder Schritt ist eine benannte Prüfung in
// registrationChecks; sie laufen der Reihe nach, der erste Fehlschlag
// beendet die Prüfung und nennt ihren Namen (CheckError). Die Reihenfolge
// ist die des Plans (Entscheidung R5): Die Leser stehen vor den Prüfungen,
// die ihr Ergebnis lesen.
//
// Nur die Leser (structural) schreiben in regState; die übrigen Prüfungen
// lesen nur. Darum lässt sich im Test genau eine Prüfung abschalten, ohne
// dass eine spätere ins Leere greift (TestEveryCheckIsLoadBearing) – Leser
// lassen sich nicht abschalten.

// Namen der Prüfungen (Entwurf §6.1); die der Leser clientDataParse,
// authDataParse und attestedData stehen in checks.go bei ihren Lesern.
const (
	checkClientDataType       = "clientDataType"
	checkChallenge            = "challenge"
	checkOrigin               = "origin"
	checkCrossOrigin          = "crossOrigin"
	checkAttestationParse     = "attestationParse"
	checkAttestationFormat    = "attestationFormat"
	checkAttestationStatement = "attestationStatement"
	checkRPIDHash             = "rpIDHash"
	checkUserPresent          = "userPresent"
	checkUserVerified         = "userVerified"
	checkBackupFlags          = "backupFlags"
	checkAlgAllowed           = "algAllowed"
	checkSelfAttestation      = "selfAttestation"
	checkCredentialIDLength   = "credentialIDLength"
)

// Attestierungs-Formate, die die Anlage annimmt (Entwurf §6.1, §15): „none“
// und die Selbstattestierung im Format „packed“ – ein Authenticator ohne
// eigene Attestierungs-Zertifikate (etwa Touch ID im Chrome-Profil unter
// macOS) schickt sie, und der Browser lässt sie bei attestation:"none" stehen
// (WebAuthn L3 §5.1.3 Schritt 22.3.1: AAGUID null, kein x5c). Aus ihr wird
// nichts gespeichert, was „none“ nicht auch liefert; sie sagt nichts über
// das Gerät, beweist aber, dass der Schlüssel der Anlage sie unterschrieb.
const (
	formatNone   = "none"
	formatPacked = "packed"
)

// CheckCredentialIDUnique ist der Name der Prüfung „Credential-ID noch
// nirgends vergeben“ – exportiert, weil die Anlage im Dashboard sie (und
// dieselbe Regel in model.Passkeys.Add) mit 409 passkey_exists statt 400
// beantwortet.
const CheckCredentialIDUnique = "credentialIDUnique"

const (
	// attestationObjectMaxLen ist die Grenze des Formularfelds
	// attestation_object (Entwurf §13, „Grenzen je Feld“) – hier noch
	// einmal, damit die Prüfung nicht davon abhängt, wer sie aufruft.
	attestationObjectMaxLen = 8192

	// Grenzen der Credential-ID: WebAuthn erlaubt höchstens 1 023 Bytes,
	// unter 16 hat kein echter Authenticator.
	credIDMinLen = 16
	credIDMaxLen = 1023
)

// RP ist die eigene Seite: RP-ID (Name ohne Schema und Port) und die
// erwartete Herkunft, beide aus public_base_url (Entwurf §9).
type RP struct{ ID, Origin string }

// RegistrationInput ist die Antwort des Browsers auf
// navigator.credentials.create(), so wie sie ankommt.
type RegistrationInput struct{ ClientDataJSON, AttestationObject []byte }

// RegistrationExpect ist, was der Server erwartet. ChallengeOK prüft das
// Challenge-Token aus clientDataJSON, ohne es zu verbrauchen – das tut der
// Aufrufer erst nach einer bestandenen Prüfung. CredentialTaken sagt, ob
// die Credential-ID schon vergeben ist (über beide Konten). Fehlt einer der
// beiden, nimmt die Prüfung nichts an.
type RegistrationExpect struct {
	RP              RP
	ChallengeOK     func(challenge string) bool
	CredentialTaken func(credID []byte) bool
}

// Registration ist eine geprüfte Anlage: Credential-ID, Algorithmus und
// öffentlicher Schlüssel (SPKI, DER) zum Speichern, Zähler und
// Sicherungs-Flags, dazu die Challenge aus clientDataJSON, die der Aufrufer
// verbraucht.
type Registration struct {
	CredentialID                []byte
	Alg                         int
	PublicKeySPKI               []byte
	SignCount                   uint32
	BackupEligible, BackupState bool
	Challenge                   string
}

// regState ist der Stand einer Prüfung: Eingabe, Erwartung und was die
// Leser daraus gelesen haben.
type regState struct {
	in  RegistrationInput
	exp RegistrationExpect

	cd       clientData // clientDataParse
	format   string     // attestationParse
	attStmt  Value      // attestationParse (eine Map)
	authData []byte     // attestationParse
	ad       authData   // attestedData
}

// check ist eine benannte Prüfung über den Stand S einer Prüfung (regState
// bei der Anlage, assertState bei der Anmeldung). structural sind die
// Leser.
type check[S any] struct {
	name       string
	structural bool
	run        func(*S) error
}

// runChecks lässt checks der Reihe nach über s laufen; der erste
// Fehlschlag beendet sie. Die Prüfung namens skip entfällt, außer sie ist
// ein Leser – das ist der Hebel der Tests, im Programm ist skip immer leer.
func runChecks[S any](checks []check[S], s *S, skip string) error {
	for _, c := range checks {
		if c.name == skip && !c.structural {
			continue
		}
		if err := c.run(s); err != nil {
			// Der Name kommt immer aus der Liste – ein Leser, der einen
			// anderen meldet, kann so nicht unter falschem Namen scheitern.
			return CheckError{Check: c.name}
		}
	}
	return nil
}

// errFailed ist der Fehlschlag einer Prüfung; den Namen setzt die Schleife.
var errFailed = errors.New("nicht bestanden")

// pass macht aus einer Bedingung das Ergebnis einer Prüfung.
func pass(ok bool) error {
	if ok {
		return nil
	}
	return errFailed
}

// registrationChecks sind die Prüfungen der Anlage in ihrer Reihenfolge.
var registrationChecks = []check[regState]{
	{name: checkClientDataParse, structural: true, run: func(s *regState) error {
		cd, err := parseClientData(s.in.ClientDataJSON)
		s.cd = cd
		return err
	}},
	{name: checkClientDataType, run: func(s *regState) error {
		return pass(s.cd.Type == "webauthn.create")
	}},
	{name: checkChallenge, run: func(s *regState) error {
		return pass(s.exp.ChallengeOK != nil && s.exp.ChallengeOK(s.cd.Challenge))
	}},
	{name: checkOrigin, run: func(s *regState) error {
		return pass(originOK(s.cd, s.exp.RP))
	}},
	{name: checkCrossOrigin, run: func(s *regState) error {
		return pass(crossOriginOK(s.cd))
	}},
	{name: checkAttestationParse, structural: true, run: parseAttestation},
	{name: checkAttestationFormat, run: func(s *regState) error {
		return pass(s.format == formatNone || s.format == formatPacked)
	}},
	{name: checkAttestationStatement, run: func(s *regState) error {
		return pass(attStmtShapeOK(s.format, s.attStmt))
	}},
	{name: checkAuthDataParse, structural: true, run: func(s *regState) error {
		return pass(len(s.authData) >= authDataMinLen)
	}},
	{name: checkAttestedData, structural: true, run: func(s *regState) error {
		ad, err := parseAuthData(s.authData, true)
		s.ad = ad
		return err
	}},
	{name: checkRPIDHash, run: func(s *regState) error {
		return pass(rpIDHashOK(s.ad, s.exp.RP))
	}},
	{name: checkUserPresent, run: func(s *regState) error {
		return pass(s.ad.flags&flagUP != 0)
	}},
	{name: checkUserVerified, run: func(s *regState) error {
		return pass(s.ad.flags&flagUV != 0)
	}},
	{name: checkBackupFlags, run: func(s *regState) error {
		return pass(backupFlagsOK(s.ad.flags))
	}},
	{name: checkAlgAllowed, run: func(s *regState) error {
		// key ist nil, wenn die COSE-Map kein erlaubter Schlüssel ist
		// (parseAuthData); nie eine Methode auf nil aufrufen.
		k := s.ad.key
		return pass(k != nil && (k.Alg == AlgES256 || k.Alg == AlgRS256) && k.SPKI() != nil)
	}},
	{name: checkSelfAttestation, run: func(s *regState) error {
		return pass(s.format != formatPacked || selfAttestationOK(s))
	}},
	{name: checkCredentialIDLength, run: func(s *regState) error {
		return pass(len(s.ad.credID) >= credIDMinLen && len(s.ad.credID) <= credIDMaxLen)
	}},
	{name: CheckCredentialIDUnique, run: func(s *regState) error {
		return pass(s.exp.CredentialTaken != nil && !s.exp.CredentialTaken(bytes.Clone(s.ad.credID)))
	}},
}

// VerifyRegistration prüft eine Anlage (Entwurf §6.1). Bei einem Fehler
// sagt CheckName(err), welche Prüfung scheiterte; das Ergebnis ist dann
// leer. Die Challenge verbraucht der Aufrufer nach dem Erfolg.
func VerifyRegistration(in RegistrationInput, exp RegistrationExpect) (Registration, error) {
	return verifyRegistration(in, exp, "")
}

// verifyRegistration ist VerifyRegistration mit dem Hebel der Tests
// (runChecks).
func verifyRegistration(in RegistrationInput, exp RegistrationExpect, skip string) (Registration, error) {
	s := &regState{in: in, exp: exp}
	if err := runChecks(registrationChecks, s, skip); err != nil {
		return Registration{}, err
	}
	reg := Registration{
		CredentialID:   bytes.Clone(s.ad.credID),
		SignCount:      s.ad.signCount,
		BackupEligible: s.ad.flags&flagBE != 0,
		BackupState:    s.ad.flags&flagBS != 0,
		Challenge:      s.cd.Challenge,
	}
	// Ohne algAllowed (nur im Test) kann key nil sein.
	if k := s.ad.key; k != nil {
		reg.Alg = k.Alg
		reg.PublicKeySPKI = k.SPKI()
	}
	return reg, nil
}

// parseAttestation liest das attestationObject (Prüfung attestationParse):
// eine CBOR-Map mit genau den Schlüsseln fmt (Text), attStmt (Map) und
// authData (Bytes), nichts dahinter.
func parseAttestation(s *regState) error {
	b := s.in.AttestationObject
	if len(b) > attestationObjectMaxLen {
		return errFailed
	}
	v, rest, err := decodeCBOR(b)
	if err != nil || rest != nil || v.Kind != KindMap || len(v.Pairs) != 3 {
		return errFailed
	}
	// Drei Paare, doppelte Schlüssel lehnt der Leser ab: Sind alle drei
	// Namen da, gibt es keinen weiteren.
	f, okF := v.GetText("fmt")
	st, okS := v.GetText("attStmt")
	ad, okA := v.GetText("authData")
	if !okF || !okS || !okA || f.Kind != KindText || st.Kind != KindMap || ad.Kind != KindBytes {
		return errFailed
	}
	s.format, s.attStmt, s.authData = f.Text, st, ad.Bytes
	return nil
}

// attStmtShapeOK prüft die Form von attStmt zum Format (Prüfung
// attestationStatement): bei „packed“ genau die beiden Einträge alg (Zahl)
// und sig (Bytes) – also kein x5c (das wäre eine Attestierung mit
// Zertifikat) und kein ecdaaKeyId –, bei jedem anderen Format eine leere Map.
// Ob das Format überhaupt erlaubt ist, sagt attestationFormat.
func attStmtShapeOK(format string, st Value) bool {
	if format != formatPacked {
		return len(st.Pairs) == 0
	}
	if len(st.Pairs) != 2 {
		return false
	}
	// Zwei Paare, doppelte Schlüssel lehnt der Leser ab: Sind beide Namen
	// da, gibt es keinen weiteren.
	_, okAlg := packedAlg(st)
	_, okSig := packedSig(st)
	return okAlg && okSig
}

// packedAlg liefert alg aus attStmt, wenn es eine Zahl ist, die in int passt.
func packedAlg(st Value) (int, bool) {
	v, ok := st.GetText("alg")
	if !ok {
		return 0, false
	}
	n, ok := v.Int()
	if !ok || n < -1<<31 || n > 1<<31-1 {
		return 0, false
	}
	return int(n), true
}

// packedSig liefert sig aus attStmt, wenn es Bytes sind.
func packedSig(st Value) ([]byte, bool) {
	v, ok := st.GetText("sig")
	if !ok || v.Kind != KindBytes {
		return nil, false
	}
	return v.Bytes, true
}

// selfAttestationOK prüft eine Selbstattestierung im Format „packed“
// (WebAuthn §8.2 „Verification procedure“, Fall ohne x5c; Prüfung
// selfAttestation): Die AAGUID ist 16 Nullbytes, alg ist der Algorithmus des
// Schlüssels der Anlage, und sig ist mit genau diesem Schlüssel gültig über
// authData ‖ SHA-256(clientDataJSON) – ES256 als ASN.1-DER, RS256 als
// PKCS #1 v1.5, dieselbe Prüfung wie bei der Anmeldung (PublicKey.Verify).
// Liest alg und sig selbst (die Form prüft attestationStatement), damit die
// Prüfung auch allein nichts durchlässt.
func selfAttestationOK(s *regState) bool {
	alg, okAlg := packedAlg(s.attStmt)
	sig, okSig := packedSig(s.attStmt)
	k := s.ad.key
	if !okAlg || !okSig || k == nil || alg != k.Alg {
		return false
	}
	if s.ad.aaguid != [aaguidLen]byte{} {
		return false
	}
	cdHash := sha256.Sum256(s.in.ClientDataJSON)
	signed := append(bytes.Clone(s.authData), cdHash[:]...)
	return k.Verify(signed, sig)
}

// originOK: genau die erwartete Herkunft, Zeichen für Zeichen; eine leere
// Erwartung nimmt nichts an.
func originOK(cd clientData, rp RP) bool {
	return rp.Origin != "" && cd.Origin == rp.Origin
}

// crossOriginOK: crossOrigin fehlt oder ist false, topOrigin fehlt – die
// Seite läuft nie in einem iframe.
func crossOriginOK(cd clientData) bool {
	return (cd.CrossOrigin == nil || !*cd.CrossOrigin) && cd.TopOrigin == nil
}

// rpIDHashOK vergleicht rpIdHash in konstanter Zeit mit SHA-256 der RP-ID;
// eine leere RP-ID nimmt nichts an.
func rpIDHashOK(ad authData, rp RP) bool {
	if rp.ID == "" {
		return false
	}
	want := sha256.Sum256([]byte(rp.ID))
	return subtle.ConstantTimeCompare(want[:], ad.rpIDHash[:]) == 1
}

// backupFlagsOK: BS ohne BE ist ungültig (WebAuthn §6.1.3).
func backupFlagsOK(flags byte) bool {
	return flags&flagBE != 0 || flags&flagBS == 0
}
