package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"

	"fwalarm/internal/webauthn/cbortest"
)

// coseTestKeys erzeugt die Schlüssel der Tests einmal (RSA dauert).
var coseTestKeys = sync.OnceValues(func() (*ecdsa.PrivateKey, *rsa.PrivateKey) {
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	rs, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return ec, rs
})

// es256Map ist der COSE-Schlüssel eines P-256-Schlüssels, wie ihn ein
// Authenticator schreibt.
func es256Map(pub *ecdsa.PublicKey) cbortest.Map {
	point, err := pub.Bytes() // 04 ‖ x ‖ y
	if err != nil {
		panic(err)
	}
	return cbortest.Map{{1, 2}, {3, AlgES256}, {-1, 1}, {-2, point[1:33]}, {-3, point[33:]}}
}

// rs256Map ist der COSE-Schlüssel eines RSA-Schlüssels.
func rs256Map(n []byte, e int) cbortest.Map {
	return cbortest.Map{{1, 3}, {3, AlgRS256}, {-1, n}, {-2, big.NewInt(int64(e)).Bytes()}}
}

// drop entfernt in with einen Eintrag.
type dropT struct{}

var drop = dropT{}

// with liefert eine Kopie von m, in der label den Wert val hat (oder fehlt,
// bei drop); fehlt label, wird es angehängt.
func with(m cbortest.Map, label int, val any) cbortest.Map {
	out := cbortest.Map{}
	found := false
	for _, kv := range m {
		if kv[0] == label {
			found = true
			if val != drop {
				out = append(out, cbortest.KV{label, val})
			}
			continue
		}
		out = append(out, kv)
	}
	if !found && val != drop {
		out = append(out, cbortest.KV{label, val})
	}
	return out
}

// parseCOSEBytes liest einen COSE-Schlüssel aus seiner CBOR-Form.
func parseCOSEBytes(t *testing.T, in []byte) (PublicKey, error) {
	t.Helper()
	v, rest, err := decodeCBOR(in)
	if err != nil || rest != nil {
		t.Fatalf("CBOR %x: %v, Rest %x", in, err, rest)
	}
	return parseCOSEKey(v)
}

// fakeModulus ist eine ungerade Zahl mit n Bytes und gesetztem obersten Bit
// (keine echte RSA-Zahl – die Form genügt dem Leser).
func fakeModulus(n int) []byte {
	m := bytes.Repeat([]byte{0x5a}, n)
	m[0] = 0x80
	m[n-1] = 0x01
	return m
}

// keysEqual vergleicht zwei öffentliche Schlüssel über ihr Equal.
func keysEqual(a, b crypto.PublicKey) bool {
	k, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && k.Equal(b)
}

func TestCOSERoundTrip(t *testing.T) {
	ec, rs := coseTestKeys()
	msg := []byte("authData ‖ SHA-256(clientDataJSON)")
	h := sha256.Sum256(msg)
	esSig, err := ecdsa.SignASN1(rand.Reader, ec, h[:])
	if err != nil {
		t.Fatal(err)
	}
	rsSig, err := rsa.SignPKCS1v15(nil, rs, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		cose cbortest.Map
		alg  int
		pub  crypto.PublicKey
		sig  []byte
	}{
		{"ES256", es256Map(&ec.PublicKey), AlgES256, &ec.PublicKey, esSig},
		{"RS256", rs256Map(rs.N.Bytes(), rs.E), AlgRS256, &rs.PublicKey, rsSig},
	} {
		k, err := parseCOSEBytes(t, cbortest.Encode(tc.cose))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if k.Alg != tc.alg || !keysEqual(k.Key, tc.pub) {
			t.Fatalf("%s: gelesen %d %#v", tc.name, k.Alg, k.Key)
		}
		want, err := x509.MarshalPKIXPublicKey(tc.pub)
		if err != nil {
			t.Fatal(err)
		}
		spki := k.SPKI()
		if !bytes.Equal(spki, want) {
			t.Errorf("%s: SPKI %x, erwartet %x", tc.name, spki, want)
		}
		back, err := ParseSPKI(tc.alg, spki)
		if err != nil {
			t.Fatalf("%s: ParseSPKI: %v", tc.name, err)
		}
		if back.Alg != tc.alg || !keysEqual(back.Key, tc.pub) {
			t.Errorf("%s: ParseSPKI ergibt %d %#v", tc.name, back.Alg, back.Key)
		}
		for _, key := range []PublicKey{k, back} {
			if !key.Verify(msg, tc.sig) {
				t.Errorf("%s: echte Signatur abgelehnt", tc.name)
			}
			bad := bytes.Clone(tc.sig)
			bad[len(bad)/2] ^= 0x01
			if key.Verify(msg, bad) {
				t.Errorf("%s: Signatur mit gekipptem Bit angenommen", tc.name)
			}
			badMsg := bytes.Clone(msg)
			badMsg[0] ^= 0x01
			if key.Verify(badMsg, tc.sig) {
				t.Errorf("%s: andere Nachricht angenommen", tc.name)
			}
			if key.Verify(msg, nil) {
				t.Errorf("%s: leere Signatur angenommen", tc.name)
			}
		}
	}
	// Signatur der anderen Art und ein leerer Schlüssel: nie wahr, nie ein
	// Laufzeitfehler.
	es, _ := parseCOSEBytes(t, cbortest.Encode(es256Map(&ec.PublicKey)))
	if es.Verify(msg, rsSig) {
		t.Error("ES256 nimmt eine RS256-Signatur an")
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		k    PublicKey
	}{
		{"leer", PublicKey{}},
		{"ES256 ohne Schlüssel", PublicKey{Alg: AlgES256}},
		{"RS256 ohne Schlüssel", PublicKey{Alg: AlgRS256}},
		{"ES256 typisiertes nil", PublicKey{Alg: AlgES256, Key: (*ecdsa.PublicKey)(nil)}},
		{"RS256 typisiertes nil", PublicKey{Alg: AlgRS256, Key: (*rsa.PublicKey)(nil)}},
		{"ES256 mit RSA-Schlüssel", PublicKey{Alg: AlgES256, Key: &rs.PublicKey}},
		{"RS256 mit EC-Schlüssel", PublicKey{Alg: AlgRS256, Key: &ec.PublicKey}},
		{"alg 0 mit EC-Schlüssel", PublicKey{Key: &ec.PublicKey}},
		{"alg −8 mit RSA-Schlüssel", PublicKey{Alg: -8, Key: &rs.PublicKey}},
		{"ES256 leerer EC-Schlüssel", PublicKey{Alg: AlgES256, Key: &ecdsa.PublicKey{}}},
		{"ES256 P-256 ohne Punkt", PublicKey{Alg: AlgES256, Key: &ecdsa.PublicKey{Curve: elliptic.P256()}}},
		{"ES256 P-384", PublicKey{Alg: AlgES256, Key: &p384.PublicKey}},
		{"RS256 leerer RSA-Schlüssel", PublicKey{Alg: AlgRS256, Key: &rsa.PublicKey{}}},
		{"RS256 ohne Modulus", PublicKey{Alg: AlgRS256, Key: &rsa.PublicKey{E: 65537}}},
		{"RS256 Modulus 0", PublicKey{Alg: AlgRS256, Key: &rsa.PublicKey{N: new(big.Int), E: 65537}}},
		{"RS256 Exponent 0", PublicKey{Alg: AlgRS256, Key: &rsa.PublicKey{N: rs.N}}},
	} {
		if tc.k.Verify(msg, esSig) || tc.k.Verify(msg, rsSig) {
			t.Errorf("%s: Signatur angenommen", tc.name)
		}
		if spki := tc.k.SPKI(); spki != nil {
			t.Errorf("%s: SPKI %x", tc.name, spki)
		}
	}
}

func TestCOSEAccepts(t *testing.T) {
	ec, _ := coseTestKeys()
	es := es256Map(&ec.PublicKey)
	for _, tc := range []struct {
		name string
		cose cbortest.Map
	}{
		// Unbekannte Einträge werden übergangen (key_ops, kid, Text-Schlüssel).
		{"ES256 mit kid und key_ops", with(with(es, 2, []byte("kid")), 4, []any{2})},
		{"ES256 mit Textschlüssel", append(es, cbortest.KV{"x", true})},
		{"ES256 andere Reihenfolge", cbortest.Map{es[4], es[3], es[2], es[1], es[0]}},
		{"RS256 2048 Bit", rs256Map(fakeModulus(256), 65537)},
		{"RS256 4096 Bit", rs256Map(fakeModulus(512), 65537)},
		{"RS256 3072 Bit", rs256Map(fakeModulus(384), 65537)},
	} {
		k, err := parseCOSEBytes(t, cbortest.Encode(tc.cose))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		back, err := ParseSPKI(k.Alg, k.SPKI())
		if err != nil || back.Alg != k.Alg ||
			!keysEqual(back.Key, k.Key) {
			t.Errorf("%s: ParseSPKI %v", tc.name, err)
		}
	}
}

func TestCOSERejects(t *testing.T) {
	ec, rs := coseTestKeys()
	es := es256Map(&ec.PublicKey)
	rsm := rs256Map(rs.N.Bytes(), rs.E)
	rs1024, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	point, _ := ec.PublicKey.Bytes()
	yOff := bytes.Clone(point[33:])
	yOff[31] ^= 0x01
	topClear := fakeModulus(256)
	topClear[0] = 0x7f
	even := fakeModulus(256)
	even[255] = 0x02
	for _, tc := range []struct {
		name string
		cose any
		why  string
	}{
		{"keine Map", []any{1, 2}, "keine Map"},
		{"kty 2 mit alg −257", with(es, 3, AlgRS256), "passt nicht"},
		{"kty 3 mit alg −7", with(rsm, 3, AlgES256), "passt nicht"},
		{"kty 1 (OKP) mit alg −8", cbortest.Map{{1, 1}, {3, -8}, {-1, 6}, {-2, make([]byte, 32)}}, "nicht erlaubt"},
		{"kty 2 mit alg −8", with(es, 3, -8), "nicht erlaubt"},
		{"kty 2 mit alg −35 (ES384)", with(es, 3, -35), "nicht erlaubt"},
		{"alg fehlt", with(es, 3, drop), "alg fehlt"},
		{"alg als Text", with(es, 3, "ES256"), "alg fehlt"},
		{"alg zu groß", with(es, 3, uint64(1)<<63), "alg fehlt"},
		{"kty fehlt", with(es, 1, drop), "kty fehlt"},
		{"kty als Text", with(es, 1, "EC2"), "kty fehlt"},
		{"crv 2 (P-384)", with(es, -1, 2), "P-256"},
		{"crv fehlt", with(es, -1, drop), "P-256"},
		{"crv als Text", with(es, -1, "P-256"), "P-256"},
		{"x 31 Bytes", with(es, -2, point[2:33]), "x nicht 32 Bytes"},
		{"x 33 Bytes", with(es, -2, point[0:33]), "x nicht 32 Bytes"},
		{"x fehlt", with(es, -2, drop), "x nicht 32 Bytes"},
		{"x als Text", with(es, -2, strings.Repeat("a", 32)), "x nicht 32 Bytes"},
		{"y 31 Bytes", with(es, -3, point[34:]), "y nicht 32 Bytes"},
		{"y fehlt", with(es, -3, drop), "y nicht 32 Bytes"},
		{"y nicht auf der Kurve", with(es, -3, yOff), "Punkt"},
		{"Punkt 0,0", with(with(es, -2, make([]byte, 32)), -3, make([]byte, 32)), "Punkt"},
		{"RSA 1024", rs256Map(rs1024.N.Bytes(), rs1024.E), "Modulus"},
		{"RSA 255 Bytes", rs256Map(fakeModulus(255), 65537), "Modulus"},
		{"RSA 513 Bytes", rs256Map(fakeModulus(513), 65537), "Modulus"},
		{"RSA oberstes Bit leer", rs256Map(topClear, 65537), "Modulus"},
		{"RSA führende Null", rs256Map(append([]byte{0}, fakeModulus(256)...), 65537), "Modulus"},
		{"RSA gerade", rs256Map(even, 65537), "Modulus"},
		{"RSA n fehlt", with(rsm, -1, drop), "Modulus"},
		{"RSA n als Text", with(rsm, -1, "n"), "Modulus"},
		{"RSA e = 3", with(rsm, -2, []byte{3}), "Exponent"},
		{"RSA e mit führender Null", with(rsm, -2, []byte{0, 1, 0, 1}), "Exponent"},
		{"RSA e fehlt", with(rsm, -2, drop), "Exponent"},
		{"RSA e als Zahl", with(rsm, -2, 65537), "Exponent"},
	} {
		k, err := parseCOSEBytes(t, cbortest.Encode(tc.cose))
		switch {
		case err == nil:
			t.Errorf("%s: angenommen als %#v", tc.name, k)
		case !errors.Is(err, errCOSE) || !strings.Contains(err.Error(), tc.why):
			t.Errorf("%s: Fehler %q, erwartet %q", tc.name, err, tc.why)
		case k != PublicKey{}:
			t.Errorf("%s: bei Fehler Schlüssel %#v", tc.name, k)
		}
	}
}

func TestCOSEParseSPKIRejects(t *testing.T) {
	ec, rs := coseTestKeys()
	marshal := func(pub any) []byte {
		t.Helper()
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	ecSPKI := marshal(&ec.PublicKey)
	rsSPKI := marshal(&rs.PublicKey)
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rs1024, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		alg  int
		der  []byte
		why  string
	}{
		{"−7 mit RSA-Schlüssel", AlgES256, rsSPKI, "passt nicht"},
		{"−257 mit EC-Schlüssel", AlgRS256, ecSPKI, "passt nicht"},
		{"−7 mit P-384", AlgES256, marshal(&p384.PublicKey), "P-256"},
		{"−8 mit Ed25519", -8, marshal(edPub), "nicht erlaubt"},
		{"−8 mit EC-Schlüssel", -8, ecSPKI, "nicht erlaubt"},
		{"−7 mit Ed25519", AlgES256, marshal(edPub), "passt nicht"},
		{"RSA 1024", AlgRS256, marshal(&rs1024.PublicKey), "Modulus"},
		{"RSA e = 3", AlgRS256, marshal(&rsa.PublicKey{N: rs.N, E: 3}), "Exponent"},
		{"RSA gerade", AlgRS256, marshal(&rsa.PublicKey{N: new(big.Int).SetBytes(func() []byte {
			m := fakeModulus(256)
			m[255] = 0x02
			return m
		}()), E: 65537}), "Modulus"},
		{"leer", AlgES256, nil, "SPKI"},
		{"Müll", AlgES256, []byte("kein DER"), "SPKI"},
		{"Bytes dahinter", AlgES256, append(bytes.Clone(ecSPKI), 0), "SPKI"},
		{"abgeschnitten", AlgRS256, rsSPKI[:len(rsSPKI)-1], "SPKI"},
	} {
		k, err := ParseSPKI(tc.alg, tc.der)
		switch {
		case err == nil:
			t.Errorf("%s: angenommen als %#v", tc.name, k)
		case !errors.Is(err, errCOSE) || !strings.Contains(err.Error(), tc.why):
			t.Errorf("%s: Fehler %q, erwartet %q", tc.name, err, tc.why)
		case k != PublicKey{}:
			t.Errorf("%s: bei Fehler Schlüssel %#v", tc.name, k)
		}
	}
}
