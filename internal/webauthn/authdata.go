package webauthn

import (
	"bytes"
	"encoding/binary"
)

// authenticatorData (WebAuthn §6.1) lesen – bei der Anlage aus dem
// attestationObject, bei der Anmeldung als eigenes Feld; beides schickt ein
// Angreifer. Aufbau:
//
//	rpIdHash (32) ‖ flags (1) ‖ signCount (4, big endian)
//	[AT: AAGUID (16) ‖ Länge L (2, big endian) ‖ Credential-ID (L) ‖ COSE-Schlüssel (CBOR-Map)]
//	[ED: Extensions (CBOR-Map)]
//
// und danach nichts mehr. Jede Länge wird gegen die verbliebene Eingabe
// geprüft, bevor gelesen wird.

// Bits der flags.
const (
	flagUP = 0x01 // Benutzer anwesend
	flagUV = 0x04 // Benutzer bestätigt (PIN, Face ID …)
	flagBE = 0x08 // Passkey kann gesichert werden (backup eligible)
	flagBS = 0x10 // Passkey ist gesichert (backup state)
	flagAT = 0x40 // attestedCredentialData folgen
	flagED = 0x80 // Extensions folgen
)

const (
	authDataMinLen = 37 // rpIdHash ‖ flags ‖ signCount
	aaguidLen      = 16
)

// authData ist eine gelesene authenticatorData. raw ist die ganze Eingabe
// (Kopie; die Signatur der Anmeldung läuft über sie). aaguid, credID und key
// gibt es nur bei der Anlage; key ist nil, wenn die COSE-Map kein erlaubter
// Schlüssel ist – das entscheidet erst die Prüfung algAllowed.
type authData struct {
	raw       []byte
	rpIDHash  [32]byte
	flags     byte
	signCount uint32
	aaguid    [aaguidLen]byte
	credID    []byte
	key       *PublicKey
}

// parseAuthData liest authenticatorData. attested gibt die Form an: bei der
// Anlage (true) muss AT gesetzt sein und attestedCredentialData folgen
// (Prüfung attestedData), bei der Anmeldung (false) darf AT nicht gesetzt
// sein (authDataParse). Kürzer als 37 Bytes ist in beiden Formen
// authDataParse. Bei einem Fehler ist das Ergebnis leer.
func parseAuthData(b []byte, attested bool) (authData, error) {
	if len(b) < authDataMinLen {
		return authData{}, CheckError{Check: checkAuthDataParse}
	}
	fail := CheckError{Check: checkAuthDataParse}
	if attested {
		fail = CheckError{Check: checkAttestedData}
	}
	ad := authData{
		flags:     b[32],
		signCount: binary.BigEndian.Uint32(b[33:37]),
	}
	copy(ad.rpIDHash[:], b[:32])
	rest := b[authDataMinLen:]

	if (ad.flags&flagAT != 0) != attested {
		return authData{}, fail
	}
	if attested {
		if len(rest) < aaguidLen+2 {
			return authData{}, fail
		}
		copy(ad.aaguid[:], rest[:aaguidLen])
		n := int(binary.BigEndian.Uint16(rest[aaguidLen:]))
		rest = rest[aaguidLen+2:]
		if n > len(rest) {
			return authData{}, fail
		}
		ad.credID = bytes.Clone(rest[:n])
		rest = rest[n:]
		// Der COSE-Schlüssel ist genau ein CBOR-Wert, eine Map; wo er endet,
		// sagt der Leser.
		v, after, err := decodeCBOR(rest)
		if err != nil || v.Kind != KindMap {
			return authData{}, fail
		}
		if k, err := parseCOSEKey(v); err == nil {
			ad.key = &k
		}
		rest = after
	}
	if ad.flags&flagED != 0 {
		// Genau eine Map mit den Extensions; gelesen und übergangen.
		v, after, err := decodeCBOR(rest)
		if err != nil || v.Kind != KindMap {
			return authData{}, fail
		}
		rest = after
	}
	if len(rest) != 0 {
		return authData{}, fail
	}
	ad.raw = bytes.Clone(b)
	return ad, nil
}
