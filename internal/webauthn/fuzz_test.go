package webauthn

import (
	"reflect"
	"testing"
	"unicode/utf8"
)

// FuzzCBOR wirft beliebige Bytes auf den CBOR-Leser (Entwurf §4 Bedingung 3,
// §14.1). Die Startmenge (alle gültigen und abzulehnenden Fälle aus
// cbor_test.go) läuft bei jedem go test; länger:
// go test ./internal/webauthn -fuzz=FuzzCBOR.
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
