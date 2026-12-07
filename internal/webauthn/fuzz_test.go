package webauthn

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"unicode/utf8"

	"fwalarm/internal/webauthn/cbortest"
)

// FuzzCBOR wirft beliebige Bytes auf den CBOR-Leser (Entwurf §4 Bedingung 3,
// §14.1). Die Startmenge (alle gültigen und abzulehnenden Fälle aus
// cbor_test.go) läuft bei jedem go test; länger:
// go test ./internal/webauthn -run '^$' -fuzz=FuzzCBOR -fuzztime=10m -fuzzminimizetime=200x
// – die Grenze fürs Verkleinern gilt für alle Fuzz-Ziele hier: Ohne sie
// bleibt der Zähler der Läufe beim Verkleinern einer neuen Eingabe stehen.
//
// Eigenschaften: nie ein Laufzeitfehler; bei Erfolg ist rest ein Ende der
// Eingabe, der gelesene Teil allein ergibt denselben Wert ohne Rest, und der
// Wert hält jede Grenze der Teilmenge ein.
func FuzzCBOR(f *testing.F) {
	for _, tc := range validCases {
		f.Add(unhex(f, tc.hex))
	}
	for _, tc := range rejectCases {
		f.Add(unhex(f, tc.hex))
	}
	f.Add(unhex(f, "0102"))
	// attStmt einer Selbstattestierung („packed“): alg und sig.
	f.Add(cbortest.Encode(cbortest.Map{{"fmt", "packed"}, {"attStmt", cbortest.Map{{"alg", AlgES256}, {"sig", bytes.Repeat([]byte{0x30}, 70)}}}, {"authData", make([]byte, 37)}}))
	f.Fuzz(func(t *testing.T, in []byte) {
		v, rest, err := decodeCBOR(in)
		if err != nil {
			if !reflect.DeepEqual(v, Value{}) || rest != nil {
				t.Fatalf("Fehler mit Wert %#v, Rest %x", v, rest)
			}
			return
		}
		if len(rest) >= len(in) {
			t.Fatalf("nichts gelesen: %d von %d Bytes übrig", len(rest), len(in))
		}
		used := in[:len(in)-len(rest)]
		if len(rest) > 0 && &rest[0] != &in[len(used)] {
			t.Fatal("rest ist nicht das Ende der Eingabe")
		}
		again, rest2, err := decodeCBOR(used)
		if err != nil || rest2 != nil {
			t.Fatalf("gelesener Teil %x: err=%v rest=%x", used, err, rest2)
		}
		if !reflect.DeepEqual(again, v) {
			t.Fatalf("gelesener Teil ergibt anderen Wert:\n %#v\n %#v", again, v)
		}
		checkSubset(t, v, 0)
	})
}

// FuzzCOSEKey wirft beliebige CBOR-Bytes auf die Prüfung des COSE-Schlüssels
// (Entwurf §6.1 `algAllowed`); länger:
// go test ./internal/webauthn -run '^$' -fuzz=FuzzCOSEKey.
//
// Eigenschaften: nie ein Laufzeitfehler; ein angenommener Schlüssel lässt
// sich als SPKI speichern und mit denselben Regeln zurücklesen – derselbe
// Algorithmus, derselbe Schlüssel.
func FuzzCOSEKey(f *testing.F) {
	ec, rs := coseTestKeys()
	es := es256Map(&ec.PublicKey)
	rsm := rs256Map(rs.N.Bytes(), rs.E)
	for _, m := range []cbortest.Map{
		es, rsm,
		rs256Map(fakeModulus(256), 65537),
		rs256Map(fakeModulus(512), 65537),
		with(es, 3, AlgRS256),
		with(rsm, 3, AlgES256),
		with(es, -1, 2),
		with(rsm, -2, []byte{3}),
		with(es, 3, drop),
		{{1, 1}, {3, -8}, {-1, 6}, {-2, make([]byte, 32)}},
	} {
		f.Add(cbortest.Encode(m))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		v, _, err := decodeCBOR(in)
		if err != nil {
			return
		}
		k, err := parseCOSEKey(v)
		if err != nil {
			if k != (PublicKey{}) {
				t.Fatalf("Fehler %v mit Schlüssel %#v", err, k)
			}
			return
		}
		spki := k.SPKI()
		if spki == nil {
			t.Fatalf("angenommener Schlüssel ohne SPKI: %#v", k)
		}
		back, err := ParseSPKI(k.Alg, spki)
		if err != nil {
			t.Fatalf("ParseSPKI(%d) lehnt den eigenen SPKI ab: %v", k.Alg, err)
		}
		if back.Alg != k.Alg || !keysEqual(back.Key, k.Key) {
			t.Fatalf("SPKI ergibt anderen Schlüssel:\n %#v\n %#v", back, k)
		}
	})
}

// mapKey ist ein Map-Schlüssel als vergleichbarer Wert – bewusst unabhängig
// vom Vergleich im Leser, damit das Orakel nicht dessen Fehler teilt.
type mapKey struct {
	kind Kind
	n    uint64
	text string
}

// checkSubset prüft, dass ein angenommener Wert in der erlaubten Teilmenge
// liegt: Tiefe, Zahl der Einträge, UTF-8, Schlüssel nur Zahl oder Text,
// keine doppelten Schlüssel.
func checkSubset(t *testing.T, v Value, depth int) {
	t.Helper()
	switch v.Kind {
	case KindUint, KindNeg, KindBytes, KindBool, KindNull:
	case KindText:
		if !utf8.ValidString(v.Text) {
			t.Fatalf("Text kein UTF-8: %q", v.Text)
		}
	case KindArray:
		if depth >= cborMaxDepth || len(v.Items) > cborMaxEntries {
			t.Fatalf("Liste auf Ebene %d mit %d Elementen", depth+1, len(v.Items))
		}
		for _, it := range v.Items {
			checkSubset(t, it, depth+1)
		}
	case KindMap:
		if depth >= cborMaxDepth || len(v.Pairs) > cborMaxEntries {
			t.Fatalf("Map auf Ebene %d mit %d Paaren", depth+1, len(v.Pairs))
		}
		seen := make(map[mapKey]bool, len(v.Pairs))
		for _, p := range v.Pairs {
			var k mapKey
			switch p.Key.Kind {
			case KindUint, KindNeg:
				k = mapKey{kind: p.Key.Kind, n: p.Key.N}
			case KindText:
				k = mapKey{kind: KindText, text: p.Key.Text}
			default:
				t.Fatalf("Schlüssel der Art %d", p.Key.Kind)
			}
			if seen[k] {
				t.Fatalf("doppelter Schlüssel %#v", p.Key)
			}
			seen[k] = true
			checkSubset(t, p.Key, depth+1)
			checkSubset(t, p.Val, depth+1)
		}
	default:
		t.Fatalf("unbekannte Art %d", v.Kind)
	}
}

// FuzzAuthData wirft beliebige Bytes in beiden Formen (Anmeldung, Anlage)
// auf den Leser der authenticatorData (Entwurf §6.1 `attestedData`, §6.2
// `authDataParse`); länger:
// go test ./internal/webauthn -run '^$' -fuzz=FuzzAuthData.
//
// Eigenschaften: nie ein Laufzeitfehler; ein Fehler ist ein CheckError
// authDataParse bzw. attestedData mit leerem Ergebnis; bei Erfolg ist raw
// eine Kopie der ganzen Eingabe (mindestens 37 Bytes), die festen Felder
// stehen an ihrem Platz, AT passt zur Form, und ein gelesener Schlüssel
// lässt sich speichern.
func FuzzAuthData(f *testing.F) {
	_, rs := coseTestKeys()
	assertion, attested := assertionParts(), attestedParts()
	withED := func(p adParts, ext []byte) adParts {
		p.flags |= flagED
		p.ext = ext
		return p
	}
	rsaParts := attested
	rsaParts.key = cbortest.Encode(rs256Map(rs.N.Bytes(), rs.E))
	for _, p := range []adParts{
		assertion, attested, rsaParts,
		withED(assertion, extMap), withED(attested, extMap),
		withED(assertion, append(bytes.Clone(extMap), extMap...)),
	} {
		in := p.bytes()
		f.Add(in, p.attested)
		f.Add(in, !p.attested)
		f.Add(in[:len(in)-1], p.attested)
		f.Add(append(bytes.Clone(in), 0), p.attested)
	}
	f.Add([]byte{}, false)
	f.Fuzz(func(t *testing.T, in []byte, attested bool) {
		ad, err := parseAuthData(in, attested)
		if err != nil {
			name := CheckName(err)
			switch {
			case name != checkAuthDataParse && name != checkAttestedData,
				!attested && name != checkAuthDataParse,
				len(in) < authDataMinLen && name != checkAuthDataParse:
				t.Fatalf("Fehler %v (Prüfung %q) bei attested=%v, %d Bytes", err, name, attested, len(in))
			}
			if !reflect.DeepEqual(ad, authData{}) {
				t.Fatalf("Fehler mit Ergebnis %+v", ad)
			}
			return
		}
		if len(ad.raw) < authDataMinLen || !bytes.Equal(ad.raw, in) || &ad.raw[0] == &in[0] {
			t.Fatalf("raw %x ist keine Kopie der Eingabe %x", ad.raw, in)
		}
		if !bytes.Equal(ad.rpIDHash[:], in[:32]) || ad.flags != in[32] || ad.signCount != binary.BigEndian.Uint32(in[33:37]) {
			t.Fatalf("feste Felder falsch: %+v", ad)
		}
		if (ad.flags&flagAT != 0) != attested {
			t.Fatalf("AT %v bei attested=%v", ad.flags&flagAT != 0, attested)
		}
		if !attested {
			if ad.credID != nil || ad.key != nil {
				t.Fatalf("Anmeldung mit credID %x, Schlüssel %#v", ad.credID, ad.key)
			}
			if ad.flags&flagED == 0 && len(in) != authDataMinLen {
				t.Fatalf("ohne ED %d Bytes angenommen", len(in))
			}
			return
		}
		n := int(binary.BigEndian.Uint16(in[53:55]))
		if ad.credID == nil || !bytes.Equal(ad.credID, in[55:55+n]) {
			t.Fatalf("credID %x, erwartet %x", ad.credID, in[55:55+n])
		}
		if ad.key != nil && ad.key.SPKI() == nil {
			t.Fatalf("Schlüssel ohne SPKI: %#v", ad.key)
		}
	})
}

// FuzzClientData wirft beliebige Bytes auf den Leser von clientDataJSON
// (Entwurf §6.1/§6.2 `clientDataParse`); länger:
// go test ./internal/webauthn -run '^$' -fuzz=FuzzClientData.
//
// Eigenschaften: nie ein Laufzeitfehler; ein Fehler ist ein CheckError
// clientDataParse mit leerem Ergebnis; bei Erfolg ist die Eingabe gültiges
// UTF-8, höchstens 4 096 Bytes und ein JSON-Objekt, und encoding/json liest
// dieselben Einträge mit denselben Werten (dort gewinnt bei doppelten
// Schlüsseln der letzte – der Leser lässt bei den gelesenen keine zu).
func FuzzClientData(f *testing.F) {
	for _, tc := range clientDataValid {
		f.Add([]byte(tc.in))
	}
	for _, tc := range clientDataRejects {
		f.Add([]byte(tc.in))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		cd, err := parseClientData(in)
		if err != nil {
			if CheckName(err) != checkClientDataParse || !reflect.DeepEqual(cd, clientData{}) {
				t.Fatalf("Fehler %v mit Ergebnis %+v", err, cd)
			}
			return
		}
		if len(in) > clientDataMaxLen || !utf8.Valid(in) {
			t.Fatalf("%d Bytes, UTF-8 %v angenommen", len(in), utf8.Valid(in))
		}
		dec := json.NewDecoder(bytes.NewReader(in))
		dec.UseNumber()
		var m map[string]any
		if err := dec.Decode(&m); err != nil || m == nil {
			t.Fatalf("encoding/json: %v, %v", err, m)
		}
		for key, want := range map[string]string{"type": cd.Type, "challenge": cd.Challenge, "origin": cd.Origin} {
			if got, ok := m[key].(string); !ok || got != want {
				t.Fatalf("%s: encoding/json %#v, Leser %q", key, m[key], want)
			}
		}
		if v, ok := m["crossOrigin"]; ok != (cd.CrossOrigin != nil) || (ok && v != *cd.CrossOrigin) {
			t.Fatalf("crossOrigin: encoding/json %#v, Leser %v", v, cd.CrossOrigin)
		}
		if v, ok := m["topOrigin"]; ok != (cd.TopOrigin != nil) || (ok && v != *cd.TopOrigin) {
			t.Fatalf("topOrigin: encoding/json %#v, Leser %v", v, cd.TopOrigin)
		}
	})
}

// fuzzStoredSPKI ist der öffentliche Schlüssel (P-256, SPKI) des
// gespeicherten Passkeys in FuzzVerifyAssertion. Sein privater Schlüssel
// wurde gleich nach dem Erzeugen verworfen: Niemand kann mit ihm signieren –
// eine angenommene Anmeldung wäre eine Fälschung.
const fuzzStoredSPKI = "3059301306072a8648ce3d020106082a8648ce3d030107034200049b98c2118edc229ec4c7c04834a1081c9c8c96958553297c39dbd6d0317e303599565b30b07b100a092812de218c4355a6233e8dd612b48ba04c109e69a24f67"

// FuzzVerifyAssertion wirft beliebige Werte in alle fünf Felder einer
// Anmeldung (Entwurf §6.2, §14.1); länger:
// go test ./internal/webauthn -run '^$' -fuzz=FuzzVerifyAssertion -fuzzminimizetime=200x
// (ohne die Grenze hält das Verkleinern neuer Eingaben aus fünf Feldern den
// Fuzzer jeweils bis zu einer Minute an).
//
// Der Server kennt jede Credential-ID (mit dem Datensatz zu
// fuzzStoredSPKI) und nimmt jede Challenge an, damit die Eingaben bis zur
// Signatur kommen. Eigenschaften: nie ein Laufzeitfehler und nie ein
// Erfolg; der Fehler nennt eine Prüfung der Anmeldung, das Ergebnis ist
// leer. Die Startmenge ist bis zur Signatur gültig, signiert aber mit einem
// anderen Schlüssel.
func FuzzVerifyAssertion(f *testing.F) {
	rp := RP{ID: "alarm.tunero.dev", Origin: "https://alarm.tunero.dev"}
	handle := bytes.Repeat([]byte{0x48}, 32)
	stored := StoredCredential{
		Alg:            AlgES256,
		PublicKeySPKI:  unhex(f, fuzzStoredSPKI),
		BackupEligible: true,
		UserHandle:     handle,
		Valid:          true,
	}
	if _, err := ParseSPKI(stored.Alg, stored.PublicKeySPKI); err != nil {
		f.Fatalf("Schlüssel des Datensatzes: %v", err)
	}
	exp := AssertionExpect{
		RP:          rp,
		ChallengeOK: func(string) bool { return true },
		Lookup:      func([]byte) (StoredCredential, bool) { return stored, true },
	}
	names, _ := checkNames(assertionChecks)

	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		f.Fatal(err)
	}
	sign := func(ad, cdj []byte) []byte {
		h := sha256.Sum256(cdj)
		d := sha256.Sum256(append(bytes.Clone(ad), h[:]...))
		sig, err := ecdsa.SignASN1(rand.Reader, signer, d[:])
		if err != nil {
			f.Fatal(err)
		}
		return sig
	}
	rpHash := sha256.Sum256([]byte(rp.ID))
	ad := append(bytes.Clone(rpHash[:]), flagUP|flagUV|flagBE|flagBS, 0, 0, 0, 0)
	adExt := append(bytes.Clone(ad), extMap...)
	adExt[32] |= flagED
	cdj := []byte(`{"type":"webauthn.get","challenge":"AUwAAAAAZ5mXcBEREREREREREREREREREVVVVVVVVVVVVVVVVVVVVVU","origin":"https://alarm.tunero.dev","crossOrigin":false}`)
	id := bytes.Repeat([]byte{0xc1}, 32)
	for _, a := range [][]byte{ad, adExt} {
		sig := sign(a, cdj)
		// Die signierten Startwerte kommen bis zur Signatur – sonst prüfte
		// der Fuzzer von ihnen aus nur die Leser davor.
		in := AssertionInput{CredentialID: id, ClientDataJSON: cdj, AuthenticatorData: a, Signature: sig, UserHandle: handle}
		if _, err := VerifyAssertion(in, exp); CheckName(err) != checkSignature {
			f.Fatalf("Startwert scheitert an %q (%v), erwartet %q", CheckName(err), err, checkSignature)
		}
		f.Add(id, cdj, a, sig, handle)
	}
	f.Add(id, cdj, ad, []byte{}, handle)
	f.Add([]byte{}, []byte{}, []byte{}, []byte{}, []byte{})

	f.Fuzz(func(t *testing.T, id, cdj, ad, sig, handle []byte) {
		in := AssertionInput{CredentialID: id, ClientDataJSON: cdj, AuthenticatorData: ad, Signature: sig, UserHandle: handle}
		res, err := VerifyAssertion(in, exp)
		if err == nil {
			t.Fatalf("Anmeldung ohne gültige Signatur angenommen: %+v", res)
		}
		if name := CheckName(err); !slices.Contains(names, name) {
			t.Fatalf("Fehler %v nennt keine Prüfung der Anmeldung", err)
		}
		if res != (Assertion{}) {
			t.Fatalf("Ergebnis trotz Fehler: %+v", res)
		}
	})
}

// FuzzVerifyRegistration wirft beliebige Werte in beide Felder einer Anlage
// (Entwurf §6.1, §14.1), vor allem auf die Selbstattestierung im Format
// „packed“, deren Signatur über einen Schlüssel aus derselben Anfrage läuft;
// länger:
// go test ./internal/webauthn -run '^$' -fuzz=FuzzVerifyRegistration -fuzzminimizetime=200x
//
// Der Server nimmt jede Challenge an, keine Credential-ID ist vergeben.
// Eigenschaften: nie ein Laufzeitfehler; ein Fehler nennt eine Prüfung der
// Anlage und lässt das Ergebnis leer; eine angenommene Anlage hat einen
// lesbaren Schlüssel und eine Credential-ID von 16–1 023 Bytes, und ist sie
// eine Selbstattestierung, dann ist deren Signatur mit genau diesem
// Schlüssel über authData ‖ SHA-256(clientDataJSON) gültig und die AAGUID
// null. Die Startmenge: je eine gültige Anlage „none“ und „packed“.
func FuzzVerifyRegistration(f *testing.F) {
	rp := RP{ID: "alarm.tunero.dev", Origin: "https://alarm.tunero.dev"}
	exp := RegistrationExpect{
		RP:              rp,
		ChallengeOK:     func(string) bool { return true },
		CredentialTaken: func([]byte) bool { return false },
	}
	names, _ := checkNames(registrationChecks)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		f.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte(rp.ID))
	ad := append(bytes.Clone(rpHash[:]), flagUP|flagUV|flagBE|flagBS|flagAT, 0, 0, 0, 0)
	ad = append(ad, make([]byte, aaguidLen)...)
	ad = binary.BigEndian.AppendUint16(ad, 32)
	ad = append(ad, bytes.Repeat([]byte{0xc2}, 32)...)
	ad = append(ad, cbortest.Encode(es256Map(&key.PublicKey))...)
	cdj := []byte(`{"type":"webauthn.create","challenge":"AVIAAAAAZ5mXcBEREREREREREREREREREVVVVVVVVVVVVVVVVVVVVVU","origin":"https://alarm.tunero.dev","crossOrigin":false}`)
	h := sha256.Sum256(cdj)
	d := sha256.Sum256(append(bytes.Clone(ad), h[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, key, d[:])
	if err != nil {
		f.Fatal(err)
	}
	for _, st := range []cbortest.Map{{}, {{"alg", AlgES256}, {"sig", sig}}} {
		format := formatNone
		if len(st) > 0 {
			format = formatPacked
		}
		att := cbortest.Encode(cbortest.Map{{"fmt", format}, {"attStmt", st}, {"authData", ad}})
		if _, err := VerifyRegistration(RegistrationInput{ClientDataJSON: cdj, AttestationObject: att}, exp); err != nil {
			f.Fatalf("Startwert %s abgelehnt: %v", format, err)
		}
		f.Add(cdj, att)
	}
	f.Add([]byte{}, []byte{})

	f.Fuzz(func(t *testing.T, cdj, att []byte) {
		reg, err := VerifyRegistration(RegistrationInput{ClientDataJSON: cdj, AttestationObject: att}, exp)
		if err != nil {
			if name := CheckName(err); !slices.Contains(names, name) {
				t.Fatalf("Fehler %v nennt keine Prüfung der Anlage", err)
			}
			if !reflect.DeepEqual(reg, Registration{}) {
				t.Fatalf("Ergebnis trotz Fehler: %+v", reg)
			}
			return
		}
		k, err := ParseSPKI(reg.Alg, reg.PublicKeySPKI)
		if err != nil {
			t.Fatalf("angenommener Schlüssel nicht lesbar: %v", err)
		}
		if n := len(reg.CredentialID); n < credIDMinLen || n > credIDMaxLen {
			t.Fatalf("Credential-ID mit %d Bytes angenommen", n)
		}
		// Unabhängig vom Ablauf der Prüfung noch einmal gelesen.
		v, _, err := decodeCBOR(att)
		if err != nil {
			t.Fatalf("angenommenes attestationObject nicht lesbar: %v", err)
		}
		fv, _ := v.GetText("fmt")
		st, _ := v.GetText("attStmt")
		av, _ := v.GetText("authData")
		// Das Ergebnis steht so in den Bytes von authData: Zähler, Flags,
		// Credential-ID (rpIdHash 32, Flags 1, Zähler 4, AAGUID 16, Länge 2).
		raw := av.Bytes
		idAt := authDataMinLen + aaguidLen + 2
		if len(raw) < idAt || reg.SignCount != binary.BigEndian.Uint32(raw[33:37]) ||
			reg.BackupEligible != (raw[32]&flagBE != 0) || reg.BackupState != (raw[32]&flagBS != 0) ||
			!bytes.Equal(reg.CredentialID, raw[idAt:min(len(raw), idAt+len(reg.CredentialID))]) ||
			int(binary.BigEndian.Uint16(raw[idAt-2:idAt])) != len(reg.CredentialID) {
			t.Fatalf("Ergebnis passt nicht zu authData: %+v", reg)
		}
		if fv.Text != formatPacked {
			if fv.Text != formatNone || st.Kind != KindMap || len(st.Pairs) != 0 {
				t.Fatalf("Format %q mit attStmt %+v angenommen", fv.Text, st)
			}
			return
		}
		sv, _ := st.GetText("sig")
		h := sha256.Sum256(cdj)
		if !k.Verify(append(bytes.Clone(av.Bytes), h[:]...), sv.Bytes) {
			t.Fatal("Selbstattestierung ohne gültige Signatur angenommen")
		}
		if !bytes.Equal(av.Bytes[authDataMinLen:authDataMinLen+aaguidLen], make([]byte, aaguidLen)) {
			t.Fatal("Selbstattestierung mit AAGUID ungleich null angenommen")
		}
	})
}
