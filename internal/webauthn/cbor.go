package webauthn

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

// CBOR-Leser (RFC 8949) für die Teilmenge, die WebAuthn braucht
// (Entwurf §13, „Kaputte Eingaben gegen den Leser“):
//
//   - nur bestimmte Längen – keine unbestimmten (Info 31), kein „break“;
//   - höchstens cborMaxDepth ineinander geschachtelte Behälter (Listen, Maps);
//   - höchstens cborMaxEntries Elemente je Liste bzw. Paare je Map;
//   - keine Tags, keine Gleitkommazahlen, von den einfachen Werten nur
//     false, true und null;
//   - Text muss gültiges UTF-8 sein;
//   - keine doppelten Schlüssel in einer Map (gleiche Art und gleicher Wert).
//
// Bewusst NICHT verlangt ist die kanonische Form: Zahlen und Längen dürfen
// länger als nötig kodiert sein (1 als 18 01), und die Schlüssel einer Map
// dürfen in beliebiger Reihenfolge stehen – Browser und Authenticatoren
// schreiben nicht alle kanonisches CBOR. Doppelte Schlüssel erkennt der Leser
// am Wert, nicht an den Bytes (01 und 18 01 sind derselbe Schlüssel).
//
// Jede Länge wird gegen die verbliebene Eingabe geprüft, bevor Speicher
// angelegt wird; Bytes und Text werden kopiert, der Wert hängt nicht an der
// Eingabe.

const (
	cborMaxDepth   = 4
	cborMaxEntries = 64
)

// errCBOR ist der Grund jeder Ablehnung; die Einzelheit steht dahinter.
var errCBOR = errors.New("CBOR ungültig")

// Kind ist die Art eines gelesenen CBOR-Werts.
type Kind uint8

const (
	KindUint  Kind = iota + 1 // nicht negative Zahl N
	KindNeg                   // negative Zahl −1−N
	KindBytes                 // Byte-Folge Bytes
	KindText                  // Text (UTF-8) Text
	KindArray                 // Liste Items
	KindMap                   // Map Pairs, in der Reihenfolge der Eingabe
	KindBool                  // false/true Bool
	KindNull                  // null
)

// Value ist ein gelesener CBOR-Wert; welches Feld gilt, sagt Kind.
type Value struct {
	Kind  Kind
	N     uint64
	Bytes []byte
	Text  string
	Items []Value
	Pairs []Pair
	Bool  bool
}

// Pair ist ein Schlüssel-Wert-Paar einer Map.
type Pair struct{ Key, Val Value }

// decodeCBOR liest genau einen Wert vom Anfang von b. rest sind die Bytes
// danach (nil, wenn b ganz verbraucht ist). Bei einem Fehler ist v leer.
func decodeCBOR(b []byte) (v Value, rest []byte, err error) {
	v, n, err := readItem(b, 0)
	if err != nil {
		return Value{}, nil, err
	}
	if n == len(b) {
		return v, nil, nil
	}
	return v, b[n:], nil
}

// Int liefert eine Zahl (Uint oder Neg) als int64, wenn sie hineinpasst.
func (v Value) Int() (int64, bool) {
	switch v.Kind {
	case KindUint:
		if v.N <= math.MaxInt64 {
			return int64(v.N), true
		}
	case KindNeg:
		if v.N <= math.MaxInt64 {
			return -1 - int64(v.N), true
		}
	}
	return 0, false
}

// Get sucht in einer Map den Wert zum Zahl-Schlüssel label (COSE-Schlüssel).
func (v Value) Get(label int64) (Value, bool) {
	if v.Kind != KindMap {
		return Value{}, false
	}
	for _, p := range v.Pairs {
		if n, ok := p.Key.Int(); ok && n == label {
			return p.Val, true
		}
	}
	return Value{}, false
}

// GetText sucht in einer Map den Wert zum Text-Schlüssel key
// (attestationObject: "fmt", "attStmt", "authData").
func (v Value) GetText(key string) (Value, bool) {
	if v.Kind != KindMap {
		return Value{}, false
	}
	for _, p := range v.Pairs {
		if p.Key.Kind == KindText && p.Key.Text == key {
			return p.Val, true
		}
	}
	return Value{}, false
}

// readItem liest einen Wert am Anfang von b und liefert, wie viele Bytes er
// belegt. depth ist die Zahl der Behälter, in denen der Wert steckt.
func readItem(b []byte, depth int) (Value, int, error) {
	if len(b) == 0 {
		return Value{}, 0, fmt.Errorf("%w: Eingabe zu Ende", errCBOR)
	}
	major, info := b[0]>>5, b[0]&0x1f

	if major == 7 {
		switch info {
		case 20:
			return Value{Kind: KindBool, Bool: false}, 1, nil
		case 21:
			return Value{Kind: KindBool, Bool: true}, 1, nil
		case 22:
			return Value{Kind: KindNull}, 1, nil
		case 25, 26, 27:
			return Value{}, 0, fmt.Errorf("%w: Gleitkommazahl", errCBOR)
		default:
			return Value{}, 0, fmt.Errorf("%w: einfacher Wert (Info %d)", errCBOR, info)
		}
	}
	if major == 6 {
		return Value{}, 0, fmt.Errorf("%w: Tag", errCBOR)
	}

	arg, pos, err := readArg(b, info)
	if err != nil {
		return Value{}, 0, err
	}
	rem := uint64(len(b) - pos)

	switch major {
	case 0:
		return Value{Kind: KindUint, N: arg}, pos, nil
	case 1:
		return Value{Kind: KindNeg, N: arg}, pos, nil
	case 2, 3:
		if arg > rem {
			return Value{}, 0, fmt.Errorf("%w: Länge %d über das Ende hinaus", errCBOR, arg)
		}
		end := pos + int(arg)
		data := b[pos:end]
		if major == 2 {
			return Value{Kind: KindBytes, Bytes: append([]byte{}, data...)}, end, nil
		}
		if !utf8.Valid(data) {
			return Value{}, 0, fmt.Errorf("%w: Text kein UTF-8", errCBOR)
		}
		return Value{Kind: KindText, Text: string(data)}, end, nil
	case 4, 5:
		if depth >= cborMaxDepth {
			return Value{}, 0, fmt.Errorf("%w: mehr als %d Ebenen", errCBOR, cborMaxDepth)
		}
		if arg > cborMaxEntries {
			return Value{}, 0, fmt.Errorf("%w: %d Einträge, höchstens %d", errCBOR, arg, cborMaxEntries)
		}
		// Jeder Wert belegt mindestens ein Byte: mehr Werte, als Bytes übrig
		// sind, kann es nicht geben – geprüft, bevor Speicher angelegt wird.
		need := arg
		if major == 5 {
			need = 2 * arg
		}
		if need > rem {
			return Value{}, 0, fmt.Errorf("%w: %d Einträge über das Ende hinaus", errCBOR, arg)
		}
		if major == 4 {
			return readArray(b, pos, int(arg), depth+1)
		}
		return readMap(b, pos, int(arg), depth+1)
	}
	// Nicht erreichbar: major hat drei Bit, 6 und 7 sind oben behandelt.
	return Value{}, 0, fmt.Errorf("%w: Art %d", errCBOR, major)
}

// readArg liest das Argument nach dem ersten Byte (Zahl, Länge oder Anzahl)
// und liefert die Position dahinter. Die kürzeste Form wird nicht verlangt.
func readArg(b []byte, info byte) (uint64, int, error) {
	var size int
	switch {
	case info < 24:
		return uint64(info), 1, nil
	case info == 24:
		size = 1
	case info == 25:
		size = 2
	case info == 26:
		size = 4
	case info == 27:
		size = 8
	case info == 31:
		return 0, 0, fmt.Errorf("%w: unbestimmte Länge", errCBOR)
	default:
		return 0, 0, fmt.Errorf("%w: reservierte Info %d", errCBOR, info)
	}
	if len(b)-1 < size {
		return 0, 0, fmt.Errorf("%w: Argument abgeschnitten", errCBOR)
	}
	var buf [8]byte
	copy(buf[8-size:], b[1:1+size])
	return binary.BigEndian.Uint64(buf[:]), 1 + size, nil
}

func readArray(b []byte, pos, n, depth int) (Value, int, error) {
	items := make([]Value, 0, n)
	for range n {
		item, used, err := readItem(b[pos:], depth)
		if err != nil {
			return Value{}, 0, err
		}
		items = append(items, item)
		pos += used
	}
	return Value{Kind: KindArray, Items: items}, pos, nil
}

func readMap(b []byte, pos, n, depth int) (Value, int, error) {
	pairs := make([]Pair, 0, n)
	for range n {
		key, used, err := readItem(b[pos:], depth)
		if err != nil {
			return Value{}, 0, err
		}
		pos += used
		for _, p := range pairs {
			if equalValue(p.Key, key) {
				return Value{}, 0, fmt.Errorf("%w: doppelter Schlüssel", errCBOR)
			}
		}
		val, used, err := readItem(b[pos:], depth)
		if err != nil {
			return Value{}, 0, err
		}
		pos += used
		pairs = append(pairs, Pair{Key: key, Val: val})
	}
	return Value{Kind: KindMap, Pairs: pairs}, pos, nil
}

// equalValue vergleicht zwei gelesene Werte nach Art und Inhalt (für doppelte
// Schlüssel). Die Tiefe ist durch cborMaxDepth begrenzt.
func equalValue(a, b Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case KindUint, KindNeg:
		return a.N == b.N
	case KindBytes:
		return bytes.Equal(a.Bytes, b.Bytes)
	case KindText:
		return a.Text == b.Text
	case KindBool:
		return a.Bool == b.Bool
	case KindNull:
		return true
	case KindArray:
		if len(a.Items) != len(b.Items) {
			return false
		}
		for i := range a.Items {
			if !equalValue(a.Items[i], b.Items[i]) {
				return false
			}
		}
		return true
	case KindMap:
		// Maps sind gleich, wenn sie dieselben Paare haben – in beliebiger
		// Reihenfolge. Die Schlüssel jeder gelesenen Map sind verschieden,
		// gleiche Länge plus „jedes Paar von a steht in b“ genügt also.
		if len(a.Pairs) != len(b.Pairs) {
			return false
		}
		for _, pa := range a.Pairs {
			found := false
			for _, pb := range b.Pairs {
				if equalValue(pa.Key, pb.Key) {
					found = equalValue(pa.Val, pb.Val)
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	return false
}
