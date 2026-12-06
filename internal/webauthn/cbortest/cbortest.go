// Package cbortest schreibt CBOR (RFC 8949) für Tests: COSE-Schlüssel,
// attestationObject und alles, was die Tests des Pakets webauthn und der
// Software-Authenticator webauthntest bauen. Es kennt das Paket webauthn
// nicht (keine Abhängigkeit, kein Kreis) und gehört nie ins Programm.
//
// Zahlen und Längen stehen immer in der kürzesten Form. Maps schreibt es in
// genau der angegebenen Reihenfolge, auch mit doppelten Schlüsseln – Tests
// bauen so auch Eingaben, die der Leser ablehnen muss.
package cbortest

import (
	"encoding/binary"
	"fmt"
)

// KV ist ein Paar einer Map: Schlüssel, Wert.
type KV [2]any

// Map ist eine Map in der Reihenfolge ihrer Paare.
type Map []KV

// Encode schreibt v als CBOR. Erlaubt sind int, int64, uint64, []byte,
// string, []any, Map, bool und nil (= null), beliebig geschachtelt; alles
// andere ist ein Fehler im Test und bricht mit panic ab.
func Encode(v any) []byte {
	return appendValue(nil, v)
}

func appendValue(out []byte, v any) []byte {
	switch x := v.(type) {
	case nil:
		return append(out, 0xf6)
	case bool:
		if x {
			return append(out, 0xf5)
		}
		return append(out, 0xf4)
	case int:
		return appendInt(out, int64(x))
	case int64:
		return appendInt(out, x)
	case uint64:
		return appendHead(out, 0, x)
	case []byte:
		return append(appendHead(out, 2, uint64(len(x))), x...)
	case string:
		return append(appendHead(out, 3, uint64(len(x))), x...)
	case []any:
		out = appendHead(out, 4, uint64(len(x)))
		for _, it := range x {
			out = appendValue(out, it)
		}
		return out
	case Map:
		out = appendHead(out, 5, uint64(len(x)))
		for _, kv := range x {
			out = appendValue(out, kv[0])
			out = appendValue(out, kv[1])
		}
		return out
	}
	panic(fmt.Sprintf("cbortest: Typ %T nicht unterstützt", v))
}

// appendInt schreibt eine Zahl: nicht negativ als Art 0, negativ n als Art 1
// mit dem Argument −1−n.
func appendInt(out []byte, n int64) []byte {
	if n >= 0 {
		return appendHead(out, 0, uint64(n))
	}
	return appendHead(out, 1, uint64(-(n + 1)))
}

// appendHead schreibt Art und Argument in der kürzesten Form.
func appendHead(out []byte, major byte, arg uint64) []byte {
	m := major << 5
	switch {
	case arg < 24:
		return append(out, m|byte(arg))
	case arg <= 0xff:
		return append(out, m|24, byte(arg))
	case arg <= 0xffff:
		return binary.BigEndian.AppendUint16(append(out, m|25), uint16(arg))
	case arg <= 0xffffffff:
		return binary.BigEndian.AppendUint32(append(out, m|26), uint32(arg))
	}
	return binary.BigEndian.AppendUint64(append(out, m|27), arg)
}
