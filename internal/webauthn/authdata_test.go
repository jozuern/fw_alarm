package webauthn

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"testing"

	"fwalarm/internal/webauthn/cbortest"
)

// adParts sind die Teile einer authenticatorData, aus denen die Tests sie
// zusammensetzen (WebAuthn §6.1): rpIdHash ‖ flags ‖ signCount, bei
// attested dazu AAGUID ‖ Länge ‖ Credential-ID ‖ COSE-Schlüssel, bei ED die
// Extensions, dahinter tail.
type adParts struct {
	rpID      string
	flags     byte
	signCount uint32
	attested  bool
	aaguid    []byte // nil = 16 Bytes 0xaa
	credLen   int    // < 0 = len(credID)
	credID    []byte
	key       []byte // CBOR des COSE-Schlüssels, so wie er dasteht
	ext       []byte // CBOR der Extensions (oder was dort stehen soll)
	tail      []byte
}

func (p adParts) bytes() []byte {
	h := sha256.Sum256([]byte(p.rpID))
	out := append([]byte{}, h[:]...)
	out = append(out, p.flags)
	out = binary.BigEndian.AppendUint32(out, p.signCount)
	if p.attested {
		aaguid := p.aaguid
		if aaguid == nil {
			aaguid = bytes.Repeat([]byte{0xaa}, 16)
		}
		out = append(out, aaguid...)
		n := p.credLen
		if n < 0 {
			n = len(p.credID)
		}
		out = binary.BigEndian.AppendUint16(out, uint16(n))
		out = append(out, p.credID...)
		out = append(out, p.key...)
	}
	out = append(out, p.ext...)
	return append(out, p.tail...)
}

// assertionParts ist eine gültige authenticatorData einer Anmeldung.
func assertionParts() adParts {
	return adParts{rpID: "alarm.tunero.dev", flags: flagUP | flagUV, signCount: 7, credLen: -1}
}

// attestedParts ist eine gültige authenticatorData einer Anlage mit dem
// ES256-Schlüssel der Tests.
func attestedParts() adParts {
	ec, _ := coseTestKeys()
	p := assertionParts()
	p.flags |= flagAT
	p.signCount = 0
	p.attested = true
	p.credID = bytes.Repeat([]byte{0xc1}, 16)
	p.key = cbortest.Encode(es256Map(&ec.PublicKey))
	return p
}

// extMap ist eine Extensions-Map, wie Authenticatoren sie schreiben.
var extMap = cbortest.Encode(cbortest.Map{{"credProtect", 2}})

func TestParseAuthData(t *testing.T) {
	ec, rs := coseTestKeys()
	type mut func(*adParts)
	for _, tc := range []struct {
		name     string
		attested bool
		mut      mut
		credID   []byte
		alg      int // 0 = kein Schlüssel erwartet
	}{
		{name: "Anmeldung", mut: func(*adParts) {}},
		{name: "Anmeldung, alle Bits außer AT/ED", mut: func(p *adParts) { p.flags = 0xff &^ (flagAT | flagED) }},
		{name: "Anmeldung, keine Bits", mut: func(p *adParts) { p.flags = 0 }},
		{name: "Anmeldung mit ED und Extensions", mut: func(p *adParts) { p.flags |= flagED; p.ext = extMap }},
		{name: "Anmeldung mit ED und leerer Map", mut: func(p *adParts) {
			p.flags |= flagED
			p.ext = cbortest.Encode(cbortest.Map{})
		}},
		{name: "Anlage ES256", attested: true, mut: func(*adParts) {}, credID: bytes.Repeat([]byte{0xc1}, 16), alg: AlgES256},
		{name: "Anlage RS256", attested: true, mut: func(p *adParts) {
			p.key = cbortest.Encode(rs256Map(rs.N.Bytes(), rs.E))
		}, credID: bytes.Repeat([]byte{0xc1}, 16), alg: AlgRS256},
		{name: "Anlage mit ED und Extensions", attested: true, mut: func(p *adParts) {
			p.flags |= flagED
			p.ext = extMap
		}, credID: bytes.Repeat([]byte{0xc1}, 16), alg: AlgES256},
		// Die Länge der Credential-ID prüft hier nur die Eingabe – 16–1023
		// Bytes ist die spätere Prüfung credentialIDLength.
		{name: "Anlage, Credential-ID leer", attested: true, mut: func(p *adParts) { p.credID = []byte{} }, credID: []byte{}, alg: AlgES256},
		{name: "Anlage, Credential-ID 1024 Bytes", attested: true, mut: func(p *adParts) {
			p.credID = bytes.Repeat([]byte{7}, 1024)
		}, credID: bytes.Repeat([]byte{7}, 1024), alg: AlgES256},
		// Eine Map, die kein erlaubter Schlüssel ist, ist noch lesbar: Ob der
		// Algorithmus erlaubt ist, entscheidet die spätere Prüfung algAllowed
		// (key bleibt nil).
		{name: "Anlage, Schlüssel EdDSA", attested: true, mut: func(p *adParts) {
			p.key = cbortest.Encode(cbortest.Map{{1, 1}, {3, -8}, {-1, 6}, {-2, make([]byte, 32)}})
		}, credID: bytes.Repeat([]byte{0xc1}, 16)},
		{name: "Anlage, Schlüssel leere Map", attested: true, mut: func(p *adParts) {
			p.key = cbortest.Encode(cbortest.Map{})
		}, credID: bytes.Repeat([]byte{0xc1}, 16)},
	} {
		p := assertionParts()
		if tc.attested {
			p = attestedParts()
		}
		tc.mut(&p)
		in := p.bytes()
		ad, err := parseAuthData(in, tc.attested)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		want := sha256.Sum256([]byte("alarm.tunero.dev"))
		if ad.rpIDHash != want || ad.flags != p.flags || ad.signCount != p.signCount {
			t.Errorf("%s: rpIDHash %x flags %02x signCount %d", tc.name, ad.rpIDHash, ad.flags, ad.signCount)
		}
		if !bytes.Equal(ad.raw, in) {
			t.Errorf("%s: raw %x, erwartet %x", tc.name, ad.raw, in)
		}
		// Die AAGUID liest nur die Anlage (selfAttestation prüft sie).
		wantAAGUID := [16]byte{}
		if tc.attested {
			copy(wantAAGUID[:], bytes.Repeat([]byte{0xaa}, 16))
		}
		if ad.aaguid != wantAAGUID {
			t.Errorf("%s: aaguid %x, erwartet %x", tc.name, ad.aaguid, wantAAGUID)
		}
		if !bytes.Equal(ad.credID, tc.credID) || (ad.credID == nil) != (tc.credID == nil) {
			t.Errorf("%s: credID %x, erwartet %x", tc.name, ad.credID, tc.credID)
		}
		switch {
		case tc.alg == 0 && ad.key != nil:
			t.Errorf("%s: Schlüssel %#v", tc.name, ad.key)
		case tc.alg != 0 && ad.key == nil:
			t.Errorf("%s: kein Schlüssel", tc.name)
		case tc.alg == AlgES256 && (ad.key.Alg != AlgES256 || !keysEqual(ad.key.Key, &ec.PublicKey)):
			t.Errorf("%s: Schlüssel %#v", tc.name, ad.key)
		case tc.alg == AlgRS256 && (ad.key.Alg != AlgRS256 || !keysEqual(ad.key.Key, &rs.PublicKey)):
			t.Errorf("%s: Schlüssel %#v", tc.name, ad.key)
		}
		// Das Ergebnis hängt nicht an der Eingabe.
		saved := bytes.Clone(ad.raw)
		for i := range in {
			in[i] ^= 0xff
		}
		if !bytes.Equal(ad.raw, saved) || (len(tc.credID) > 0 && !bytes.Equal(ad.credID, tc.credID)) {
			t.Errorf("%s: Ergebnis teilt Speicher mit der Eingabe", tc.name)
		}
	}
}

func TestParseAuthDataRejects(t *testing.T) {
	two := append(bytes.Clone(extMap), extMap...)
	type mut func(*adParts)
	for _, tc := range []struct {
		name     string
		attested bool
		mut      mut
		raw      []byte // statt der Teile, wenn gesetzt
		check    string
	}{
		{name: "leer (Anmeldung)", raw: []byte{}, check: "authDataParse"},
		{name: "36 Bytes (Anmeldung)", raw: assertionParts().bytes()[:36], check: "authDataParse"},
		{name: "36 Bytes (Anlage)", attested: true, raw: attestedParts().bytes()[:36], check: "authDataParse"},
		{name: "AT gesetzt (Anmeldung)", mut: func(p *adParts) { p.flags |= flagAT }, check: "authDataParse"},
		{name: "AT gesetzt mit Daten (Anmeldung)", mut: func(p *adParts) {
			a := attestedParts()
			p.flags, p.attested, p.credID, p.key = a.flags, true, a.credID, a.key
		}, check: "authDataParse"},
		{name: "Byte dahinter (Anmeldung)", mut: func(p *adParts) { p.tail = []byte{0} }, check: "authDataParse"},
		{name: "Map ohne ED (Anmeldung)", mut: func(p *adParts) { p.ext = extMap }, check: "authDataParse"},
		{name: "ED ohne Map (Anmeldung)", mut: func(p *adParts) { p.flags |= flagED }, check: "authDataParse"},
		{name: "ED mit Liste (Anmeldung)", mut: func(p *adParts) {
			p.flags |= flagED
			p.ext = cbortest.Encode([]any{1})
		}, check: "authDataParse"},
		{name: "ED mit Text (Anmeldung)", mut: func(p *adParts) {
			p.flags |= flagED
			p.ext = cbortest.Encode("credProtect")
		}, check: "authDataParse"},
		{name: "ED mit kaputter Map (Anmeldung)", mut: func(p *adParts) {
			p.flags |= flagED
			p.ext = cbortest.Encode(cbortest.Map{{"a", 1}, {"a", 2}})
		}, check: "authDataParse"},
		{name: "ED mit abgeschnittener Map (Anmeldung)", mut: func(p *adParts) {
			p.flags |= flagED
			p.ext = extMap[:len(extMap)-1]
		}, check: "authDataParse"},
		{name: "ED mit zwei Maps (Anmeldung)", mut: func(p *adParts) { p.flags |= flagED; p.ext = two }, check: "authDataParse"},
		{name: "ED mit Byte dahinter (Anmeldung)", mut: func(p *adParts) {
			p.flags |= flagED
			p.ext = extMap
			p.tail = []byte{0}
		}, check: "authDataParse"},

		{name: "AT leer (Anlage)", attested: true, mut: func(p *adParts) { p.flags &^= flagAT }, check: "attestedData"},
		{name: "AT leer ohne Daten (Anlage)", attested: true, raw: assertionParts().bytes(), check: "attestedData"},
		{name: "AAGUID abgeschnitten (Anlage)", attested: true, raw: attestedParts().bytes()[:37+15], check: "attestedData"},
		{name: "Länge abgeschnitten (Anlage)", attested: true, raw: attestedParts().bytes()[:37+17], check: "attestedData"},
		{name: "Credential-ID länger als die Eingabe (Anlage)", attested: true, mut: func(p *adParts) {
			p.credLen = len(p.credID) + len(p.key) + 1
		}, check: "attestedData"},
		{name: "Credential-ID 65535 Bytes angekündigt (Anlage)", attested: true, mut: func(p *adParts) {
			p.credLen = 0xffff
		}, check: "attestedData"},
		{name: "Credential-ID bis ans Ende, kein Schlüssel (Anlage)", attested: true, mut: func(p *adParts) {
			p.credLen = len(p.credID) + len(p.key)
		}, check: "attestedData"},
		{name: "Schlüssel fehlt (Anlage)", attested: true, mut: func(p *adParts) { p.key = nil }, check: "attestedData"},
		{name: "Schlüssel kein CBOR (Anlage)", attested: true, mut: func(p *adParts) { p.key = []byte{0xff} }, check: "attestedData"},
		{name: "Schlüssel abgeschnitten (Anlage)", attested: true, mut: func(p *adParts) {
			p.key = p.key[:len(p.key)-1]
		}, check: "attestedData"},
		{name: "Schlüssel keine Map (Anlage)", attested: true, mut: func(p *adParts) {
			p.key = cbortest.Encode([]any{1, 2})
		}, check: "attestedData"},
		{name: "Schlüssel Bytes (Anlage)", attested: true, mut: func(p *adParts) {
			p.key = cbortest.Encode(make([]byte, 65))
		}, check: "attestedData"},
		{name: "Schlüssel unbestimmte Länge (Anlage)", attested: true, mut: func(p *adParts) {
			p.key = append(append([]byte{0xbf}, p.key[1:]...), 0xff)
		}, check: "attestedData"},
		{name: "Byte dahinter (Anlage)", attested: true, mut: func(p *adParts) { p.tail = []byte{0} }, check: "attestedData"},
		{name: "zweiter Schlüssel ohne ED (Anlage)", attested: true, mut: func(p *adParts) {
			p.tail = bytes.Clone(p.key)
		}, check: "attestedData"},
		{name: "Map ohne ED (Anlage)", attested: true, mut: func(p *adParts) { p.ext = extMap }, check: "attestedData"},
		{name: "ED ohne Map (Anlage)", attested: true, mut: func(p *adParts) { p.flags |= flagED }, check: "attestedData"},
		{name: "ED mit Liste (Anlage)", attested: true, mut: func(p *adParts) {
			p.flags |= flagED
			p.ext = cbortest.Encode([]any{})
		}, check: "attestedData"},
		{name: "ED mit zwei Maps (Anlage)", attested: true, mut: func(p *adParts) { p.flags |= flagED; p.ext = two }, check: "attestedData"},
		{name: "ED mit Byte dahinter (Anlage)", attested: true, mut: func(p *adParts) {
			p.flags |= flagED
			p.ext = extMap
			p.tail = []byte{0}
		}, check: "attestedData"},
	} {
		in := tc.raw
		if in == nil {
			p := assertionParts()
			if tc.attested {
				p = attestedParts()
			}
			tc.mut(&p)
			in = p.bytes()
		}
		ad, err := parseAuthData(in, tc.attested)
		switch {
		case err == nil:
			t.Errorf("%s: angenommen: %+v", tc.name, ad)
		case CheckName(err) != tc.check:
			t.Errorf("%s: Fehler %v, erwartet Prüfung %s", tc.name, err, tc.check)
		case ad.raw != nil || ad.credID != nil || ad.key != nil || ad.flags != 0 || ad.signCount != 0 || ad.rpIDHash != [32]byte{}:
			t.Errorf("%s: bei Fehler %+v", tc.name, ad)
		}
	}
	// nil wie leer.
	if _, err := parseAuthData(nil, false); CheckName(err) != "authDataParse" {
		t.Errorf("nil: %v", err)
	}
}

func TestCheckError(t *testing.T) {
	err := error(CheckError{Check: "origin"})
	if got := err.Error(); got != "WebAuthn-Prüfung origin nicht bestanden" {
		t.Errorf("Error() = %q", got)
	}
	if got := CheckName(err); got != "origin" {
		t.Errorf("CheckName = %q", got)
	}
	if got := CheckName(errors.Join(errors.New("davor"), err)); got != "origin" {
		t.Errorf("CheckName eingepackt = %q", got)
	}
	for _, e := range []error{nil, errors.New("origin"), errCBOR, errCOSE} {
		if got := CheckName(e); got != "" {
			t.Errorf("CheckName(%v) = %q", e, got)
		}
	}
}
