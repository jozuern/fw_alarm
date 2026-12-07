// Package webauthntest ist ein Software-Authenticator für die Tests des
// Pakets webauthn (Entwurf §14.1): Er baut mit selbst erzeugten Schlüsseln
// (P-256, RSA-2048) die Antworten, die ein Browser bei der Anlage eines
// Passkeys (clientDataJSON, attestationObject im Format „none“) und bei der
// Anmeldung (clientDataJSON, authenticatorData, Signatur, Benutzer-Handle)
// schickt, und lässt einen Test über eine Mutation genau einen Teil davon
// verderben. Derselbe Authenticator legt an und meldet an: Register, dann
// Assert mit dem Handle, den der Server bei der Anlage vergeben hat.
//
// Nur aus _test.go-Dateien importieren – es gehört nie ins Programm. Das
// CBOR schreibt cbortest.
package webauthntest

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"

	"fwalarm/internal/webauthn"
	"fwalarm/internal/webauthn/cbortest"
)

// Bits der flags in der authenticatorData (WebAuthn §6.1).
const (
	FlagUP byte = 0x01 // Benutzer anwesend
	FlagUV byte = 0x04 // Benutzer bestätigt
	FlagBE byte = 0x08 // kann gesichert werden
	FlagBS byte = 0x10 // ist gesichert
	FlagAT byte = 0x40 // attestedCredentialData folgen
	FlagED byte = 0x80 // Extensions folgen
)

// Authenticator hält einen Schlüssel samt Credential-ID, Zähler und flags –
// wie ein Passkey auf einem Gerät.
type Authenticator struct {
	alg     int
	key     crypto.Signer // *ecdsa.PrivateKey oder *rsa.PrivateKey
	credID  []byte
	counter uint32
	flags   byte
}

// New erzeugt einen Authenticator für alg (webauthn.AlgES256 oder
// webauthn.AlgRS256) mit 32 Bytes zufälliger Credential-ID. Er meldet
// Anwesenheit und Bestätigung und – wie ein iCloud-Passkey – einen
// gesicherten Passkey (BE und BS gesetzt); der Zähler steht auf 0.
func New(alg int) *Authenticator {
	a := &Authenticator{alg: alg, credID: make([]byte, 32), flags: FlagUP | FlagUV | FlagBE | FlagBS}
	if _, err := rand.Read(a.credID); err != nil {
		panic(err)
	}
	var err error
	switch alg {
	case webauthn.AlgES256:
		a.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case webauthn.AlgRS256:
		a.key, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		panic(fmt.Sprintf("webauthntest: Algorithmus %d nicht unterstützt", alg))
	}
	if err != nil {
		panic(err)
	}
	return a
}

// CredentialID liefert eine Kopie der Credential-ID.
func (a *Authenticator) CredentialID() []byte { return bytes.Clone(a.credID) }

// PublicKey liefert den öffentlichen Schlüssel.
func (a *Authenticator) PublicKey() crypto.PublicKey { return a.key.Public() }

// Parts sind die Teile einer Antwort, bevor sie zu Bytes werden. Eine
// Mutation ändert genau einen davon; Register bzw. Assert setzt sie danach
// zusammen.
type Parts struct {
	// clientDataJSON: ClientData wird wie von Chrome geschrieben – type,
	// challenge, origin, crossOrigin, topOrigin in dieser Reihenfolge, dann
	// die übrigen Einträge nach Namen; ein fehlender Eintrag: delete (Safari
	// schreibt kein crossOrigin). Ist ClientDataJSON nicht nil, steht es
	// stattdessen unverändert da.
	ClientData     map[string]any
	ClientDataJSON []byte

	// authenticatorData: RPIDHash ‖ Flags ‖ SignCount, bei gesetztem
	// FlagAT dazu AAGUID (16 Nullbytes) ‖ Länge ‖ CredID ‖ COSEKey, dann
	// Trailing. Ist AuthData nicht nil, steht es stattdessen unverändert da.
	RPIDHash  []byte
	Flags     byte
	SignCount uint32
	CredID    []byte
	COSEKey   cbortest.Map
	Trailing  []byte
	AuthData  []byte

	// Nur bei der Anmeldung (Assert): Die Credential-ID der Antwort ist
	// CredID, der Benutzer-Handle UserHandle. Die Signatur über
	// authenticatorData ‖ SHA-256(clientDataJSON) schreibt Signer (Assert
	// setzt den eigenen Schlüssel); ist Signature nicht nil, steht sie
	// stattdessen unverändert da.
	UserHandle []byte
	Signer     crypto.Signer
	Signature  []byte

	// Nur bei der Anlage (Register) –
	// attestationObject: {"fmt": Fmt, "attStmt": AttStmt, "authData": …},
	// dahinter die Paare aus AttExtra. AttEdit ändert die fertige Map
	// (Schlüssel umbenennen, Art eines Werts ändern), AttTrailing steht
	// hinter dem CBOR.
	Fmt         string
	AttStmt     any
	AttExtra    cbortest.Map
	AttEdit     func(cbortest.Map) cbortest.Map
	AttTrailing []byte
}

// Mutation ändert die Teile einer Antwort, bevor sie zusammengesetzt wird.
type Mutation func(*Parts)

// Register baut die Antwort auf navigator.credentials.create() für rp und
// challenge (der Text, wie er in clientDataJSON steht). Die Mutationen
// laufen der Reihe nach über die gültigen Teile.
func (a *Authenticator) Register(rp webauthn.RP, challenge string, mut ...Mutation) webauthn.RegistrationInput {
	hash := sha256.Sum256([]byte(rp.ID))
	p := &Parts{
		ClientData: map[string]any{
			"type":        "webauthn.create",
			"challenge":   challenge,
			"origin":      rp.Origin,
			"crossOrigin": false,
		},
		RPIDHash:  hash[:],
		Flags:     a.flags | FlagAT,
		SignCount: a.counter,
		CredID:    bytes.Clone(a.credID),
		COSEKey:   a.coseKey(),
		Fmt:       "none",
		AttStmt:   cbortest.Map{},
	}
	for _, m := range mut {
		m(p)
	}

	cdj, ad := p.clientDataJSON(), p.authData()
	att := cbortest.Map{{"fmt", p.Fmt}, {"attStmt", p.AttStmt}, {"authData", ad}}
	att = append(att, p.AttExtra...)
	if p.AttEdit != nil {
		att = p.AttEdit(att)
	}
	attObj := append(cbortest.Encode(att), p.AttTrailing...)
	return webauthn.RegistrationInput{ClientDataJSON: cdj, AttestationObject: attObj}
}

// Assert baut die Antwort auf navigator.credentials.get() für rp und
// challenge; handle ist der Benutzer-Handle, den der Server bei der Anlage
// vergeben hat (der Authenticator gibt ihn bei der Anmeldung zurück). Die
// authenticatorData trägt die flags des Authenticators ohne AT und den
// Zähler 0 – ein zählender Authenticator setzt SignCount per Mutation. Die
// Mutationen laufen der Reihe nach über die gültigen Teile; signiert wird
// danach, über das, was dann dasteht.
func (a *Authenticator) Assert(rp webauthn.RP, challenge string, handle []byte, mut ...Mutation) webauthn.AssertionInput {
	hash := sha256.Sum256([]byte(rp.ID))
	p := &Parts{
		ClientData: map[string]any{
			"type":        "webauthn.get",
			"challenge":   challenge,
			"origin":      rp.Origin,
			"crossOrigin": false,
		},
		RPIDHash:   hash[:],
		Flags:      a.flags,
		SignCount:  a.counter,
		CredID:     bytes.Clone(a.credID),
		COSEKey:    a.coseKey(),
		UserHandle: bytes.Clone(handle),
		Signer:     a.key,
	}
	for _, m := range mut {
		m(p)
	}

	cdj, ad := p.clientDataJSON(), p.authData()
	sig := p.Signature
	if sig == nil {
		cdHash := sha256.Sum256(cdj)
		digest := sha256.Sum256(append(bytes.Clone(ad), cdHash[:]...))
		// ECDSA schreibt ASN.1-DER, RSA mit crypto.SHA256 PKCS#1 v1.5 –
		// genau die Formen von ES256 und RS256 in WebAuthn.
		var err error
		sig, err = p.Signer.Sign(rand.Reader, digest[:], crypto.SHA256)
		if err != nil {
			panic(err)
		}
	}
	return webauthn.AssertionInput{
		CredentialID:      p.CredID,
		ClientDataJSON:    cdj,
		AuthenticatorData: ad,
		Signature:         sig,
		UserHandle:        p.UserHandle,
	}
}

// clientDataJSON ist ClientDataJSON, sonst ClientData im Format von Chrome.
func (p *Parts) clientDataJSON() []byte {
	if p.ClientDataJSON != nil {
		return p.ClientDataJSON
	}
	return clientDataJSON(p.ClientData)
}

// authData ist AuthData, sonst aus den Teilen zusammengesetzt.
func (p *Parts) authData() []byte {
	if p.AuthData != nil {
		return p.AuthData
	}
	ad := append(bytes.Clone(p.RPIDHash), p.Flags)
	ad = binary.BigEndian.AppendUint32(ad, p.SignCount)
	if p.Flags&FlagAT != 0 {
		ad = append(ad, make([]byte, 16)...)
		ad = binary.BigEndian.AppendUint16(ad, uint16(len(p.CredID)))
		ad = append(ad, p.CredID...)
		ad = append(ad, cbortest.Encode(p.COSEKey)...)
	}
	return append(ad, p.Trailing...)
}

// clientDataJSON schreibt die Einträge in der Reihenfolge von Chrome:
// erst die bekannten, dann die übrigen nach Namen.
func clientDataJSON(m map[string]any) []byte {
	keys := []string{}
	for _, k := range []string{"type", "challenge", "origin", "crossOrigin", "topOrigin"} {
		if _, ok := m[k]; ok {
			keys = append(keys, k)
		}
	}
	var rest []string
	for k := range m {
		if !slices.Contains(keys, k) {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	out := []byte{'{'}
	for i, k := range append(keys, rest...) {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, marshal(k)...)
		out = append(out, ':')
		out = append(out, marshal(m[k])...)
	}
	return append(out, '}')
}

func marshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// coseKey ist der öffentliche Schlüssel als COSE-Map, wie Authenticatoren
// ihn schreiben (RFC 9053, RFC 8230).
func (a *Authenticator) coseKey() cbortest.Map {
	switch pub := a.key.Public().(type) {
	case *ecdsa.PublicKey:
		point, err := pub.Bytes() // 04 ‖ x ‖ y
		if err != nil {
			panic(err)
		}
		return cbortest.Map{{1, 2}, {3, webauthn.AlgES256}, {-1, 1}, {-2, point[1:33]}, {-3, point[33:]}}
	case *rsa.PublicKey:
		return cbortest.Map{{1, 3}, {3, webauthn.AlgRS256}, {-1, pub.N.Bytes()}, {-2, big.NewInt(int64(pub.E)).Bytes()}}
	}
	panic("webauthntest: unbekannte Schlüsselart")
}
