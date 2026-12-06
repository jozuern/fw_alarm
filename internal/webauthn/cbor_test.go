package webauthn

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
)

// unhex macht aus Hex mit Leerzeichen (zur Gliederung) Bytes.
func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatalf("Hex %q: %v", s, err)
	}
	return b
}

func uintV(n uint64) Value  { return Value{Kind: KindUint, N: n} }
func negV(n uint64) Value   { return Value{Kind: KindNeg, N: n} }
func textV(s string) Value  { return Value{Kind: KindText, Text: s} }
func bytesV(b []byte) Value { return Value{Kind: KindBytes, Bytes: b} }

// nested baut n ineinander geschachtelte Listen mit je einem Element um inner.
func nested(n int, inner Value) Value {
	v := inner
	for range n {
		v = Value{Kind: KindArray, Items: []Value{v}}
	}
	return v
}

// validCases sind die gültigen Eingaben aus dem Plan (Task 4) samt der
// Grenzfälle; FuzzCBOR nimmt sie als Startmenge.
var validCases = []struct {
	hex  string
	want Value
}{
	{"00", uintV(0)},
	{"17", uintV(23)},
	{"1818", uintV(24)},
	{"1801", uintV(1)}, // nicht kürzeste Form – wird bewusst angenommen
	{"1b ffffffffffffffff", uintV(math.MaxUint64)},
	{"20", negV(0)},        // −1
	{"3901 00", negV(256)}, // −257
	{"40", bytesV([]byte{})},
	{"4401020304", bytesV([]byte{1, 2, 3, 4})},
	{"60", textV("")},
	{"6161", textV("a")},
	{"62 c3bc", textV("ü")},
	{"80", Value{Kind: KindArray, Items: []Value{}}},
	{"83010203", Value{Kind: KindArray, Items: []Value{uintV(1), uintV(2), uintV(3)}}},
	{"a0", Value{Kind: KindMap, Pairs: []Pair{}}},
	{"a26161 01 6162 02", Value{Kind: KindMap, Pairs: []Pair{
		{textV("a"), uintV(1)}, {textV("b"), uintV(2)},
	}}},
	{"a2 01 02 03 26", Value{Kind: KindMap, Pairs: []Pair{
		{uintV(1), uintV(2)}, {uintV(3), negV(6)},
	}}},
	{"f4", Value{Kind: KindBool, Bool: false}},
	{"f5", Value{Kind: KindBool, Bool: true}},
	{"f6", Value{Kind: KindNull}},
	// Genau vier geschachtelte Behälter sind erlaubt.
	{"81818181 00", nested(4, uintV(0))},
	{"a1 01 a1 02 a1 03 81 00", Value{Kind: KindMap, Pairs: []Pair{{uintV(1),
		Value{Kind: KindMap, Pairs: []Pair{{uintV(2),
			Value{Kind: KindMap, Pairs: []Pair{{uintV(3), nested(1, uintV(0))}}}}}}}}}},
	// Gleiche Werte unterschiedlicher Art sind keine doppelten Schlüssel.
	{"a2 01 00 21 00", Value{Kind: KindMap, Pairs: []Pair{
		{uintV(1), uintV(0)}, {negV(1), uintV(0)},
	}}},
	{"a2 6131 00 01 00", Value{Kind: KindMap, Pairs: []Pair{
		{textV("1"), uintV(0)}, {uintV(1), uintV(0)},
	}}},
	// Werte jeder Art sind erlaubt, nur Schlüssel nicht.
	{"a1 01 a3 6161 4101 6162 f5 6163 80", Value{Kind: KindMap, Pairs: []Pair{{uintV(1),
		Value{Kind: KindMap, Pairs: []Pair{
			{textV("a"), bytesV([]byte{1})},
			{textV("b"), Value{Kind: KindBool, Bool: true}},
			{textV("c"), Value{Kind: KindArray, Items: []Value{}}},
		}}}}}},
}

func TestCBORValid(t *testing.T) {
	for _, tc := range validCases {
		v, rest, err := decodeCBOR(unhex(t, tc.hex))
		if err != nil {
			t.Errorf("%s: Fehler %v", tc.hex, err)
			continue
		}
		if len(rest) != 0 {
			t.Errorf("%s: Rest %x", tc.hex, rest)
		}
		if !reflect.DeepEqual(v, tc.want) {
			t.Errorf("%s:\n got  %#v\n want %#v", tc.hex, v, tc.want)
		}
	}
}

func TestCBORMaxEntries(t *testing.T) {
	// 64 Elemente bzw. Paare sind erlaubt.
	arr := append([]byte{0x98, 64}, make([]byte, 64)...)
	v, _, err := decodeCBOR(arr)
	if err != nil || len(v.Items) != 64 {
		t.Fatalf("64 Elemente: %v, %d", err, len(v.Items))
	}
	m := []byte{0xb8, 64}
	for i := range 64 {
		m = append(m, 0x18, byte(i), 0x00)
	}
	v, _, err = decodeCBOR(m)
	if err != nil || len(v.Pairs) != 64 {
		t.Fatalf("64 Paare: %v, %d", err, len(v.Pairs))
	}
}

func TestCBORRest(t *testing.T) {
	v, rest, err := decodeCBOR(unhex(t, "0102"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(v, uintV(1)) {
		t.Errorf("Wert %#v", v)
	}
	if !bytes.Equal(rest, []byte{0x02}) {
		t.Errorf("Rest %x, erwartet 02", rest)
	}
	// Ganz verbraucht: kein Rest.
	if _, rest, err = decodeCBOR([]byte{0x01}); err != nil || rest != nil {
		t.Errorf("ganz verbraucht: rest=%x err=%v", rest, err)
	}
}

func TestCBORBytesAreCopied(t *testing.T) {
	in := unhex(t, "a2 64 c3bc6262 01 6161 4102")
	v, _, err := decodeCBOR(in)
	if err != nil {
		t.Fatal(err)
	}
	for i := range in {
		in[i] = 0xff
	}
	if v.Pairs[0].Key.Text != "übb" || v.Pairs[1].Key.Text != "a" ||
		!bytes.Equal(v.Pairs[1].Val.Bytes, []byte{2}) {
		t.Errorf("Wert hängt an der Eingabe: %#v", v)
	}
}

// rejectCase ist eine abzulehnende Eingabe samt erwartetem Grund.
type rejectCase struct{ name, hex, why string }

// rejectCases sind die abzulehnenden Eingaben; FuzzCBOR nimmt sie ebenfalls
// als Startmenge.
var rejectCases = func() []rejectCase {
	arr65 := "9841" + strings.Repeat("00", 65)
	map65 := "b841"
	for i := range 65 {
		map65 += "18" + hex.EncodeToString([]byte{byte(i)}) + "00"
	}
	return []rejectCase{
		{"leer", "", "Eingabe zu Ende"},
		{"unbestimmte Bytes", "5f 41 01 ff", "unbestimmte Länge"},
		{"unbestimmter Text", "7f 61 61 ff", "unbestimmte Länge"},
		{"unbestimmte Liste", "9f 00 ff", "unbestimmte Länge"},
		{"unbestimmte Map", "bf 01 00 ff", "unbestimmte Länge"},
		{"Info 31 bei Zahl", "1f", "unbestimmte Länge"},
		{"Info 31 bei negativer Zahl", "3f", "unbestimmte Länge"},
		{"Break allein", "ff", "einfacher Wert"},
		{"reserviert 28", "1c", "reservierte Info"},
		{"reserviert 29", "3d", "reservierte Info"},
		{"reserviert 30", "5e", "reservierte Info"},
		{"reserviert 28 bei Liste", "9c", "reservierte Info"},
		{"reserviert 30 bei Map", "be", "reservierte Info"},
		{"Tag", "c0 00", "Tag"},
		{"Tag 24 mit Argument", "d8 18 40", "Tag"},
		{"Halbe Gleitkommazahl", "f9 0000", "Gleitkommazahl"},
		{"Einfache Gleitkommazahl", "fa 00000000", "Gleitkommazahl"},
		{"Doppelte Gleitkommazahl", "fb 0000000000000000", "Gleitkommazahl"},
		{"einfacher Wert 0", "e0", "einfacher Wert"},
		{"einfacher Wert 19", "f3", "einfacher Wert"},
		{"undefined", "f7", "einfacher Wert"},
		{"einfacher Wert mit Byte", "f8 20", "einfacher Wert"},
		{"reserviert 28 bei einfachen Werten", "fc", "einfacher Wert"},
		{"Argument abgeschnitten", "19 01", "Argument abgeschnitten"},
		{"Argument fehlt", "18", "Argument abgeschnitten"},
		{"Argument 8 Byte abgeschnitten", "1b 01020304050607", "Argument abgeschnitten"},
		{"Bytes länger als Eingabe", "45 01", "über das Ende"},
		{"Bytes riesig", "5b ffffffffffffffff", "über das Ende"},
		{"Text länger als Eingabe", "63 6161", "über das Ende"},
		{"Text kein UTF-8", "61 ff", "kein UTF-8"},
		{"Text halbes Zeichen", "61 c3", "kein UTF-8"},
		{"Text Ersatzzeichen-Hälfte", "63 eda080", "kein UTF-8"},
		{"Liste abgeschnitten", "82 00", "über das Ende"},
		{"Liste riesig", "9b ffffffffffffffff", "höchstens 64"},
		{"Map abgeschnitten", "a1 00", "über das Ende"},
		{"Map ohne Wert", "a2 00 00 01", "über das Ende"},
		{"Map riesig", "bb ffffffffffffffff", "höchstens 64"},
		{"Tiefe 5", "81818181 81 00", "Ebenen"},
		{"Tiefe 5 über Maps", "a1 00 a1 00 a1 00 a1 00 a1 00 00", "Ebenen"},
		{"Tiefe 5 im Schlüssel", "a1 81818181 00 00", "Ebenen"},
		{"65 Elemente", arr65, "höchstens 64"},
		{"65 Paare", map65, "höchstens 64"},
		{"doppelter Schlüssel", "a2 01 00 01 00", "doppelter Schlüssel"},
		{"doppelter negativer Schlüssel", "a2 26 00 26 01", "doppelter Schlüssel"},
		{"doppelter Textschlüssel", "a2 6161 00 6161 01", "doppelter Schlüssel"},
		{"doppelter Schlüssel nicht kürzeste Form", "a2 01 00 1801 00", "doppelter Schlüssel"},
		{"doppelter Textschlüssel nicht kürzeste Form", "a2 6161 00 7801 61 01", "doppelter Schlüssel"},
		// Schlüssel nur Zahl oder Text – mehr nutzen WebAuthn und COSE nicht.
		{"Byte-Schlüssel", "a1 4101 00", "Schlüssel weder Zahl noch Text"},
		{"Listenschlüssel", "a1 820102 00", "Schlüssel weder Zahl noch Text"},
		{"Mapschlüssel", "a1 a1 01 00 00", "Schlüssel weder Zahl noch Text"},
		{"Wahrheitswert als Schlüssel", "a1 f5 00", "Schlüssel weder Zahl noch Text"},
		{"null als Schlüssel", "a1 f6 00", "Schlüssel weder Zahl noch Text"},
		{"Byte-Schlüssel nach gültigem", "a2 01 00 40 00", "Schlüssel weder Zahl noch Text"},
		{"Fehler tief innen", "a1 01 82 00 c0", "Tag"},
		{"Liste innen verbraucht", "82 820000", "Eingabe zu Ende"},
		{"Map innen verbraucht", "a2 00 820000", "Eingabe zu Ende"},
	}
}()

func TestCBORRejects(t *testing.T) {
	for _, tc := range rejectCases {
		in := unhex(t, tc.hex)
		v, rest, err := decodeCBOR(in)
		switch {
		case err == nil:
			t.Errorf("%s (%s): angenommen als %#v, Rest %x", tc.name, tc.hex, v, rest)
		case !errors.Is(err, errCBOR) || !strings.Contains(err.Error(), tc.why):
			t.Errorf("%s (%s): Fehler %q, erwartet %q", tc.name, tc.hex, err, tc.why)
		case !reflect.DeepEqual(v, Value{}) || rest != nil:
			t.Errorf("%s (%s): bei Fehler Wert %#v, Rest %x", tc.name, tc.hex, v, rest)
		}
	}
}

func TestCBORInt(t *testing.T) {
	for _, tc := range []struct {
		hex  string
		want int64
		ok   bool
	}{
		{"00", 0, true},
		{"17", 23, true},
		{"20", -1, true},
		{"26", -7, true},
		{"3901 00", -257, true},
		{"1b 7fffffffffffffff", math.MaxInt64, true},
		{"3b 7fffffffffffffff", math.MinInt64, true},
		{"1b 8000000000000000", 0, false},
		{"3b 8000000000000000", 0, false},
		{"3b ffffffffffffffff", 0, false},
		{"40", 0, false},
		{"60", 0, false},
		{"f4", 0, false},
		{"f6", 0, false},
	} {
		v, _, err := decodeCBOR(unhex(t, tc.hex))
		if err != nil {
			t.Fatalf("%s: %v", tc.hex, err)
		}
		got, ok := v.Int()
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: Int() = %d, %v; erwartet %d, %v", tc.hex, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCBORGet(t *testing.T) {
	// {1: 2, 3: -7, -1: 1, "alg": "x"} – COSE-artig, gemischte Schlüssel.
	v, _, err := decodeCBOR(unhex(t, "a4 01 02 03 26 20 01 63616c67 6178"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label int64
		want  Value
		ok    bool
	}{
		{1, uintV(2), true},
		{3, negV(6), true},
		{-1, uintV(1), true},
		{2, Value{}, false},
		{-7, Value{}, false},
	} {
		got, ok := v.Get(tc.label)
		if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Get(%d) = %#v, %v", tc.label, got, ok)
		}
	}
	if got, ok := v.GetText("alg"); !ok || !reflect.DeepEqual(got, textV("x")) {
		t.Errorf("GetText(alg) = %#v, %v", got, ok)
	}
	if _, ok := v.GetText("fmt"); ok {
		t.Error("GetText(fmt) gefunden")
	}
	// Ein Textschlüssel "1" ist nicht die Zahl 1 und umgekehrt.
	w, _, err := decodeCBOR(unhex(t, "a2 6131 00 02 00"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := w.Get(1); ok {
		t.Error(`Get(1) fand den Textschlüssel "1"`)
	}
	if _, ok := w.GetText("\x02"); ok {
		t.Error("GetText fand den Zahlschlüssel 2")
	}
	// Auf Nicht-Maps nie ein Treffer.
	arr, _, err := decodeCBOR(unhex(t, "82 01 02"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := arr.Get(0); ok {
		t.Error("Get auf einer Liste")
	}
	if _, ok := uintV(1).GetText(""); ok {
		t.Error("GetText auf einer Zahl")
	}
}
