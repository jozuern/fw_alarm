package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"math/big"
)

// Öffentliche Schlüssel der Passkeys (Entwurf §6.1 `algAllowed`, §6.2
// `signature`, §15): nur ES256 und RS256.
//
//   - ES256 (alg −7): kty 2 (EC2), crv 1 (P-256), x und y je genau 32 Bytes,
//     der Punkt liegt auf der Kurve;
//   - RS256 (alg −257): kty 3 (RSA), Modulus n 256–512 Bytes mit gesetztem
//     obersten Bit (2048–4096 Bit, ganze Bytes) und ungerade, Exponent e
//     genau 01 00 01 (65537).
//
// Der COSE-Schlüssel kommt bei der Anlage vom Angreifer; alles andere – auch
// EdDSA (kty 1, alg −8) – wird abgelehnt. Unbekannte Einträge der Map werden
// übergangen. Gespeichert wird der Schlüssel als SPKI (DER); ParseSPKI liest
// ihn mit denselben Regeln zurück.

// Die erlaubten COSE-Algorithmen.
const (
	AlgES256 = -7
	AlgRS256 = -257
)

// COSE-Kennungen (RFC 9052 §7, RFC 9053 §7, RFC 8230 §4).
const (
	coseKty = 1
	coseAlg = 3

	coseKtyEC2 = 2
	coseKtyRSA = 3

	coseEC2Crv  = -1
	coseEC2X    = -2
	coseEC2Y    = -3
	coseCrvP256 = 1

	coseRSAN = -1
	coseRSAE = -2
)

// Grenzen des RSA-Modulus in Bytes (2048 und 4096 Bit).
const (
	rsaMinBytes = 256
	rsaMaxBytes = 512
)

// rsaExponent ist der einzige erlaubte Exponent, 65537, wie COSE ihn
// schreibt (ohne führende Null).
var rsaExponent = []byte{0x01, 0x00, 0x01}

// errCOSE ist der Grund jeder Ablehnung eines Schlüssels; die Einzelheit
// steht dahinter.
var errCOSE = errors.New("Schlüssel ungültig")

// PublicKey ist ein geprüfter öffentlicher Schlüssel: Alg ist AlgES256 mit
// *ecdsa.PublicKey (P-256) oder AlgRS256 mit *rsa.PublicKey.
type PublicKey struct {
	Alg int
	Key crypto.PublicKey
}

// parseCOSEKey prüft einen gelesenen COSE-Schlüssel (credentialPublicKey aus
// den attestedCredentialData) und liefert ihn als PublicKey.
func parseCOSEKey(v Value) (PublicKey, error) {
	if v.Kind != KindMap {
		return PublicKey{}, fmt.Errorf("%w: keine Map", errCOSE)
	}
	kty, ok := intLabel(v, coseKty)
	if !ok {
		return PublicKey{}, fmt.Errorf("%w: kty fehlt oder keine Zahl", errCOSE)
	}
	alg, ok := intLabel(v, coseAlg)
	if !ok {
		return PublicKey{}, fmt.Errorf("%w: alg fehlt oder keine Zahl", errCOSE)
	}
	switch alg {
	case AlgES256:
		if kty != coseKtyEC2 {
			return PublicKey{}, fmt.Errorf("%w: kty %d passt nicht zu alg %d", errCOSE, kty, alg)
		}
		if crv, ok := intLabel(v, coseEC2Crv); !ok || crv != coseCrvP256 {
			return PublicKey{}, fmt.Errorf("%w: Kurve nicht P-256", errCOSE)
		}
		x, ok := bytesLabel(v, coseEC2X)
		if !ok || len(x) != 32 {
			return PublicKey{}, fmt.Errorf("%w: x nicht 32 Bytes", errCOSE)
		}
		y, ok := bytesLabel(v, coseEC2Y)
		if !ok || len(y) != 32 {
			return PublicKey{}, fmt.Errorf("%w: y nicht 32 Bytes", errCOSE)
		}
		point := make([]byte, 0, 65)
		point = append(append(append(point, 0x04), x...), y...)
		return newES256(point)
	case AlgRS256:
		if kty != coseKtyRSA {
			return PublicKey{}, fmt.Errorf("%w: kty %d passt nicht zu alg %d", errCOSE, kty, alg)
		}
		n, _ := bytesLabel(v, coseRSAN)
		e, _ := bytesLabel(v, coseRSAE)
		return newRS256(n, e)
	}
	return PublicKey{}, fmt.Errorf("%w: Algorithmus %d nicht erlaubt", errCOSE, alg)
}

// ParseSPKI liest einen gespeicherten Schlüssel (SPKI, DER) zum Algorithmus
// alg – mit denselben Regeln wie parseCOSEKey.
func ParseSPKI(alg int, der []byte) (PublicKey, error) {
	if alg != AlgES256 && alg != AlgRS256 {
		return PublicKey{}, fmt.Errorf("%w: Algorithmus %d nicht erlaubt", errCOSE, alg)
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return PublicKey{}, fmt.Errorf("%w: SPKI nicht lesbar: %v", errCOSE, err)
	}
	switch key := pub.(type) {
	case *ecdsa.PublicKey:
		if alg != AlgES256 {
			break
		}
		if key.Curve != elliptic.P256() {
			return PublicKey{}, fmt.Errorf("%w: Kurve nicht P-256", errCOSE)
		}
		point, err := key.Bytes()
		if err != nil {
			return PublicKey{}, fmt.Errorf("%w: Punkt nicht auf der Kurve", errCOSE)
		}
		return newES256(point)
	case *rsa.PublicKey:
		if alg != AlgRS256 {
			break
		}
		var e []byte
		if key.E > 0 {
			e = big.NewInt(int64(key.E)).Bytes()
		}
		return newRS256(key.N.Bytes(), e)
	}
	return PublicKey{}, fmt.Errorf("%w: Schlüsselart %T passt nicht zu alg %d", errCOSE, pub, alg)
}

// SPKI liefert den Schlüssel als SubjectPublicKeyInfo (DER) zum Speichern;
// nil bei einem leeren oder unbrauchbaren Schlüssel und wenn Alg nicht zur
// Art des Schlüssels passt.
func (k PublicKey) SPKI() []byte {
	if !k.usable() {
		return nil
	}
	der, err := x509.MarshalPKIXPublicKey(k.Key)
	if err != nil {
		return nil
	}
	return der
}

// Verify prüft die Signatur sig über signed (bei WebAuthn
// authenticatorData ‖ SHA-256(clientDataJSON)): ES256 als ASN.1-DER über
// SHA-256, RS256 als PKCS #1 v1.5 mit SHA-256. Ein leerer oder unpassender
// Schlüssel nimmt nie etwas an und läuft nie in einen Laufzeitfehler.
func (k PublicKey) Verify(signed, sig []byte) bool {
	if !k.usable() {
		return false
	}
	h := sha256.Sum256(signed)
	switch key := k.Key.(type) {
	case *ecdsa.PublicKey:
		return ecdsa.VerifyASN1(key, h[:], sig)
	case *rsa.PublicKey:
		return rsa.VerifyPKCS1v15(key, crypto.SHA256, h[:], sig) == nil
	}
	return false
}

// usable sagt, ob Alg und Art des Schlüssels zusammenpassen und der
// Schlüssel nicht leer ist: ES256 nur mit P-256 und beiden Koordinaten
// (ecdsa.VerifyASN1 liefe sonst in einen Laufzeitfehler), RS256 nur mit
// positivem Modulus und Exponent 65537. Ob der Punkt auf der Kurve liegt,
// prüfen VerifyASN1 und MarshalPKIXPublicKey selbst.
func (k PublicKey) usable() bool {
	switch k.Alg {
	case AlgES256:
		key, ok := k.Key.(*ecdsa.PublicKey)
		if !ok || key == nil || key.Curve != elliptic.P256() {
			return false
		}
		//lint:ignore SA1019 nur auf nil geprüft, nie geändert – jeder andere Weg (Bytes, VerifyASN1, MarshalPKIXPublicKey) liefe dabei in einen Laufzeitfehler
		return key.X != nil && key.Y != nil
	case AlgRS256:
		key, ok := k.Key.(*rsa.PublicKey)
		return ok && key != nil && key.N != nil && key.N.Sign() > 0 && key.E == 65537
	}
	return false
}

// newES256 prüft einen unkomprimierten P-256-Punkt (04 ‖ x ‖ y).
func newES256(point []byte) (PublicKey, error) {
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return PublicKey{}, fmt.Errorf("%w: Punkt nicht auf der Kurve", errCOSE)
	}
	return PublicKey{Alg: AlgES256, Key: key}, nil
}

// newRS256 prüft Modulus n und Exponent e (beide big endian).
func newRS256(n, e []byte) (PublicKey, error) {
	if len(n) < rsaMinBytes || len(n) > rsaMaxBytes || n[0]&0x80 == 0 || n[len(n)-1]&0x01 == 0 {
		return PublicKey{}, fmt.Errorf("%w: Modulus nicht 2048–4096 Bit oder gerade", errCOSE)
	}
	if !bytes.Equal(e, rsaExponent) {
		return PublicKey{}, fmt.Errorf("%w: Exponent nicht 65537", errCOSE)
	}
	return PublicKey{Alg: AlgRS256, Key: &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: 65537}}, nil
}

// intLabel liefert den Zahl-Wert zu label, wenn es ihn gibt und er in int
// passt.
func intLabel(v Value, label int64) (int, bool) {
	val, ok := v.Get(label)
	if !ok {
		return 0, false
	}
	n, ok := val.Int()
	if !ok || n < -1<<31 || n > 1<<31-1 {
		return 0, false
	}
	return int(n), true
}

// bytesLabel liefert die Bytes zu label, wenn es sie gibt.
func bytesLabel(v Value, label int64) ([]byte, bool) {
	val, ok := v.Get(label)
	if !ok || val.Kind != KindBytes {
		return nil, false
	}
	return val.Bytes, true
}
