package model

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
)

// passkeys.json (Spec §8.1): die Passkeys beider Konten in einer eigenen
// Datei mit eigener Schema-Nummer – ein neues Feld in state.json hieße ein
// neues Schema von state.json. Hier stehen nur das Dokument und seine
// reinen Regeln; Lesen und Sichern macht die Ablage.

// PasskeysSchema ist die Nummer des Dateiformats von passkeys.json.
const PasskeysSchema = 1

// MaxPasskeysPerAccount: so viele Passkeys hält ein Konto höchstens –
// gültige und ungültige zusammen (Spec §5.4), Admin und Lese-Konto getrennt.
const MaxPasskeysPerAccount = 20

// Passkeys ist das Dokument passkeys.json.
type Passkeys struct {
	Schema int `json:"schema"`
	// Accounts: je Konto ("admin" | "readonly") das Handle, das der
	// Authenticator als user.id kennt.
	Accounts map[string]PasskeyAccount `json:"accounts"`
	Entries  []Passkey                 `json:"entries"`
}

// PasskeyAccount: Handle eines Kontos – 32 Zufallsbytes, base64url. Es
// bleibt, auch wenn der letzte Passkey des Kontos geht: Ein neuer Passkey
// auf demselben Gerät ersetzt so den alten, statt daneben zu liegen.
type PasskeyAccount struct {
	Handle string `json:"handle"`
}

// Passkey ist ein angelegter Passkey. Reihenfolge und Namen der Felder wie
// in Spec §8.1; jedes Feld wird immer geschrieben.
type Passkey struct {
	ID           string `json:"id"`   // 16 Zeichen hex, NewPasskeyID
	Role         string `json:"role"` // "admin" | "readonly"
	User         string `json:"user"`
	Label        string `json:"label"`         // ValidLabel
	CredentialID string `json:"credential_id"` // base64url, 16–1023 Bytes
	Alg          int    `json:"alg"`           // -7 (ES256) | -257 (RS256)
	PublicKey    string `json:"public_key"`    // SPKI-DER, base64url
	SignCount    int64  `json:"sign_count"`    // 0 bis 2^32-1
	// BackupEligible/BackupState: die Bits BE und BS des Authenticators.
	BackupEligible bool `json:"backup_eligible"`
	BackupState    bool `json:"backup_state"`
	// AuthStamp: Config.AuthStamp der Rolle beim Anlegen – ändert sich das
	// Passwort, gilt der Passkey nicht mehr.
	AuthStamp  string `json:"auth_stamp"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt int64  `json:"last_used_at"`
	// AttestationObject/ClientDataJSON: so, wie sie bei der Anlage kamen
	// (base64url) – für eine spätere Prüfung von Hand.
	AttestationObject string `json:"attestation_object"`
	ClientDataJSON    string `json:"client_data_json"`
}

// Fehler der Änderungen; der Aufrufer bildet sie auf seine Antworten ab.
var (
	ErrPasskeyExists   = errors.New("Credential schon vergeben")
	ErrPasskeyLimit    = fmt.Errorf("höchstens %d Passkeys je Konto", MaxPasskeysPerAccount)
	ErrPasskeyNotFound = errors.New("Passkey nicht gefunden")
)

// Grenzen der Credential-ID in Bytes (WebAuthn: höchstens 1023).
const (
	minCredentialIDLen = 16
	maxCredentialIDLen = 1023
	handleLen          = 32
)

// b64url: base64url ohne Füllzeichen, streng (keine gesetzten Restbits).
// Allein genügt das nicht für eine Schreibweise je Wert: Der Decoder
// übergeht CR und LF. Gelesen wird deshalb nur über decodeCanonical.
var b64url = base64.RawURLEncoding.Strict()

// decodeCanonical liest s als base64url und nimmt es nur in der einen
// kanonischen Schreibweise an (s == Kodierung der Bytes). So ist ein
// Vergleich der Texte ein Vergleich der Bytes – die Prüfungen auf doppelte
// Credentials und ByCredential sehen dieselben Bytes nie unter zwei Texten,
// und kein Zeilenumbruch gelangt über MaskCredential in den Verlauf.
func decodeCanonical(s string) ([]byte, bool) {
	b, err := b64url.DecodeString(s)
	if err != nil || b64url.EncodeToString(b) != s {
		return nil, false
	}
	return b, true
}

var passkeyIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// passkeyRoles: die Konten, die Passkeys haben können.
func passkeyRole(role string) bool { return role == "admin" || role == "readonly" }

// NewPasskeys liefert ein leeres Dokument.
func NewPasskeys() *Passkeys { return (&Passkeys{Schema: PasskeysSchema}).Clone() }

// DecodePasskeys liest passkeys.json streng und prüft den Inhalt wie vor
// dem Sichern (Validate). Ein Fehler heißt: Passkeys sind für diesen Lauf
// aus, die Datei bleibt unberührt (Spec §8.1).
func DecodePasskeys(data []byte) (*Passkeys, error) {
	var p Passkeys
	if err := decodeStrict(data, &p, PasskeysSchema); err != nil {
		return nil, err
	}
	c := p.Clone()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("Inhalt ungültig: %w", err)
	}
	return c, nil
}

// Clone liefert eine tiefe Kopie; fehlende Tabelle und Liste legt sie leer
// an (wie die Kopien in clone.go).
func (p *Passkeys) Clone() *Passkeys {
	c := *p
	c.Accounts = copyMap(p.Accounts)
	c.Entries = copySlice(p.Entries)
	return &c
}

// MarshalJSON schreibt über eine Kopie, nie null für Tabelle und Liste (wie
// State.MarshalJSON). Empfänger als Wert, damit auch ein Passkeys-Wert so
// geschrieben wird – der Zeiger hat die Methode dann ebenso.
func (p Passkeys) MarshalJSON() ([]byte, error) {
	type plain Passkeys
	return json.Marshal((*plain)(p.Clone()))
}

// Validate prüft die Regeln des Dokuments: Konten nur "admin"/"readonly"
// mit einem Handle aus 32 Bytes; je Eintrag eine eigene id (16 Zeichen
// hex), bekannte Rolle, ein Benutzer, ein gültiger Name, eine Credential-ID
// aus 16–1023 Bytes, die über BEIDE Konten nur einmal vorkommt, Algorithmus
// -7 oder -257, ein Schlüssel, ein Zähler von 0 bis 2^32-1 und Zeiten ab 0;
// höchstens MaxPasskeysPerAccount je Konto und ein Handle für jedes Konto
// mit Passkeys. Was Add, Touch und EnsureHandle erzeugen, besteht immer.
func (p *Passkeys) Validate() error {
	for role, a := range p.Accounts {
		if !passkeyRole(role) {
			return fmt.Errorf("Konto %q unbekannt", role)
		}
		if b, ok := decodeCanonical(a.Handle); !ok || len(b) != handleLen {
			return fmt.Errorf("Konto %s: Handle ist nicht base64url aus %d Bytes", role, handleLen)
		}
	}
	ids := make(map[string]bool, len(p.Entries))
	creds := make(map[string]bool, len(p.Entries))
	perRole := map[string]int{}
	for i, e := range p.Entries {
		// Nur die Stelle, nie die id: Der Grund steht in der Ausgabe von
		// fw-alarm check-state.
		where := fmt.Sprintf("Passkey %d", i+1)
		if err := e.validate(); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		switch {
		case ids[e.ID]:
			return fmt.Errorf("%s: id doppelt", where)
		case creds[e.CredentialID]:
			return fmt.Errorf("%s: Credential doppelt", where)
		}
		ids[e.ID], creds[e.CredentialID] = true, true
		perRole[e.Role]++
	}
	for role, n := range perRole {
		if n > MaxPasskeysPerAccount {
			return fmt.Errorf("Konto %s: %d Passkeys – höchstens %d", role, n, MaxPasskeysPerAccount)
		}
		if _, ok := p.Accounts[role]; !ok {
			return fmt.Errorf("Konto %s: Passkeys ohne Handle", role)
		}
	}
	return nil
}

// validate prüft die Regeln eines einzelnen Eintrags.
func (e Passkey) validate() error {
	switch {
	case !passkeyIDPattern.MatchString(e.ID):
		return errors.New("id ist nicht 16 Zeichen hex (klein)")
	case !passkeyRole(e.Role):
		return fmt.Errorf("Rolle %q unbekannt", e.Role)
	case e.User == "":
		return errors.New("Benutzer leer")
	case !ValidLabel(e.Label):
		return errors.New("Name ungültig")
	case e.Alg != -7 && e.Alg != -257:
		return fmt.Errorf("Algorithmus %d nicht erlaubt", e.Alg)
	case e.SignCount < 0 || e.SignCount > math.MaxUint32:
		return fmt.Errorf("sign_count %d außerhalb von 0 bis 2^32-1", e.SignCount)
	case e.CreatedAt < 0 || e.LastUsedAt < 0:
		return errors.New("Zeit vor 1970")
	}
	if b, ok := decodeCanonical(e.CredentialID); !ok || len(b) < minCredentialIDLen || len(b) > maxCredentialIDLen {
		return fmt.Errorf("credential_id ist nicht base64url aus %d bis %d Bytes", minCredentialIDLen, maxCredentialIDLen)
	}
	if b, ok := decodeCanonical(e.PublicKey); !ok || len(b) == 0 {
		return errors.New("public_key leer oder nicht base64url")
	}
	if _, ok := decodeCanonical(e.AttestationObject); !ok {
		return errors.New("attestation_object nicht base64url")
	}
	if _, ok := decodeCanonical(e.ClientDataJSON); !ok {
		return errors.New("client_data_json nicht base64url")
	}
	return nil
}

// count: die Zahl der Passkeys eines Kontos.
func (p *Passkeys) count(role string) int {
	n := 0
	for _, e := range p.Entries {
		if e.Role == role {
			n++
		}
	}
	return n
}

// EnsureHandle liefert das Handle des Kontos role; fehlt es, wird es aus
// random (32 Bytes aus crypto/rand) angelegt. Ein vorhandenes Handle bleibt
// unverändert. Eine unbekannte Rolle oder eine andere Länge von random ist
// ein Fehler im Programm (panic – die Ablage fängt ihn ab und lehnt die
// Änderung ab); so entsteht nie ein Handle, das Validate ablehnte.
func (p *Passkeys) EnsureHandle(role string, random []byte) string {
	if !passkeyRole(role) {
		panic(fmt.Sprintf("model.EnsureHandle: Rolle %q unbekannt", role))
	}
	if a, ok := p.Accounts[role]; ok {
		return a.Handle
	}
	if len(random) != handleLen {
		panic(fmt.Sprintf("model.EnsureHandle: %d statt %d Zufallsbytes", len(random), handleLen))
	}
	if p.Accounts == nil {
		p.Accounts = map[string]PasskeyAccount{}
	}
	h := b64url.EncodeToString(random)
	p.Accounts[role] = PasskeyAccount{Handle: h}
	return h
}

// Add legt e an. Die Credential-ID darf in KEINEM der beiden Konten schon
// stehen (ErrPasskeyExists – geprüft schon bei der Anlage und hier noch
// einmal, Spec §6.1), das Konto höchstens MaxPasskeysPerAccount haben
// (ErrPasskeyLimit); danach muss das Dokument Validate bestehen (z.B. das
// Handle des Kontos vorhanden sein). Ein Fehler ändert nichts.
func (p *Passkeys) Add(e Passkey) error {
	if _, ok := p.ByCredential(e.CredentialID); ok {
		return ErrPasskeyExists
	}
	if p.count(e.Role) >= MaxPasskeysPerAccount {
		return ErrPasskeyLimit
	}
	next := p.Clone()
	next.Entries = append(next.Entries, e)
	if err := next.Validate(); err != nil {
		return err
	}
	p.Entries = next.Entries
	return nil
}

// Remove entfernt den Passkey mit der id und liefert ihn; das Handle des
// Kontos bleibt. Unbekannte id: ErrPasskeyNotFound, nichts geändert.
func (p *Passkeys) Remove(id string) (Passkey, error) {
	for i, e := range p.Entries {
		if e.ID == id {
			p.Entries = append(p.Entries[:i:i], p.Entries[i+1:]...)
			return e, nil
		}
	}
	return Passkey{}, ErrPasskeyNotFound
}

// ByID liefert den Passkey mit der id (als Kopie).
func (p *Passkeys) ByID(id string) (Passkey, bool) {
	for _, e := range p.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return Passkey{}, false
}

// ByCredential liefert den Passkey mit der Credential-ID (als Kopie) – über
// beide Konten.
func (p *Passkeys) ByCredential(credID string) (Passkey, bool) {
	for _, e := range p.Entries {
		if e.CredentialID == credID {
			return e, true
		}
	}
	return Passkey{}, false
}

// Touch hält die Nutzungsdaten einer Anmeldung fest: sign_count = das
// Größere aus altem und neuem Wert (eine nebenher laufende ältere Anmeldung
// setzt ihn nie zurück), backup_state, last_used_at = at (vor 1970 als 0).
// false = keinen Eintrag mit der id (gelöscht) – dann geschieht nichts.
func (p *Passkeys) Touch(id string, signCount uint32, backupState bool, at int64) bool {
	for i := range p.Entries {
		e := &p.Entries[i]
		if e.ID != id {
			continue
		}
		e.SignCount = max(e.SignCount, int64(signCount))
		e.BackupState = backupState
		e.LastUsedAt = max(at, 0)
		return true
	}
	return false
}

// NewPasskeyID: eine neue id – 8 Zufallsbytes als 16 Zeichen hex.
func NewPasskeyID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read scheitert nie (Go ≥ 1.24 bricht sonst das Programm ab)
	return hex.EncodeToString(b[:])
}

// MaskCredential: die ersten 6 Zeichen einer Credential-ID (base64url) plus
// „…“, für Verlauf und Meldungen (Spec §11); kürzere werden nur „…“.
func MaskCredential(b64 string) string {
	r := []rune(b64)
	if len(r) < 6 {
		return "…"
	}
	return string(r[:6]) + "…"
}
