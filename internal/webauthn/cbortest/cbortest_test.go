package cbortest

import (
	"bytes"
	"encoding/hex"
	"math"
	"strings"
	"testing"
)

func TestEncode(t *testing.T) {
	long := bytes.Repeat([]byte{0xab}, 300)
	for _, tc := range []struct {
		name string
		in   any
		hex  string
	}{
		// Beispiele aus RFC 8949, Anhang A.
		{"0", 0, "00"},
		{"23", 23, "17"},
		{"24", 24, "1818"},
		{"100", 100, "1864"},
		{"1000", 1000, "1903e8"},
		{"1000000", 1000000, "1a000f4240"},
		{"10^12", int64(1000000000000), "1b000000e8d4a51000"},
		{"2^64-1", uint64(math.MaxUint64), "1bffffffffffffffff"},
		{"-1", -1, "20"},
		{"-10", -10, "29"},
		{"-100", -100, "3863"},
		{"-1000", -1000, "3903e7"},
		{"-7 (ES256)", -7, "26"},
		{"-257 (RS256)", -257, "390100"},
		{"kleinste int64", int64(math.MinInt64), "3b7fffffffffffffff"},
		{"false", false, "f4"},
		{"true", true, "f5"},
		{"null", nil, "f6"},
		{"leere Bytes", []byte{}, "40"},
		{"Bytes", []byte{1, 2, 3, 4}, "4401020304"},
		{"300 Bytes", long, "59012c" + strings.Repeat("ab", 300)},
		{"leerer Text", "", "60"},
		{"Text", "a", "6161"},
		{"Umlaut", "ü", "62c3bc"},
		{"leere Liste", []any{}, "80"},
		{"Liste", []any{1, 2, 3}, "83010203"},
		{"geschachtelt", []any{1, []any{2, 3}, []any{4, 5}}, "8301820203820405"},
		{"leere Map", Map{}, "a0"},
		{"Map", Map{{1, 2}, {3, 4}}, "a201020304"},
		{"Map gemischt", Map{{"a", 1}, {"b", []any{2, 3}}}, "a26161016162820203"},
		// Reihenfolge und Doppelte bleiben, wie der Test sie angibt.
		{"Map Reihenfolge", Map{{3, -7}, {1, 2}}, "a2032601 02"},
		{"Map doppelt", Map{{1, 0}, {1, 0}}, "a201000100"},
		{"Map in Liste", []any{Map{{-1, []byte{9}}}}, "81a1204109"},
	} {
		want, err := hex.DecodeString(strings.ReplaceAll(tc.hex, " ", ""))
		if err != nil {
			t.Fatalf("%s: Hex %v", tc.name, err)
		}
		if got := Encode(tc.in); !bytes.Equal(got, want) {
			t.Errorf("%s: %x, erwartet %x", tc.name, got, want)
		}
	}
}

func TestEncodeUnsupportedPanics(t *testing.T) {
	for _, in := range []any{1.5, struct{}{}, []int{1}, map[int]int{1: 2}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%T: kein Abbruch", in)
				}
			}()
			Encode(in)
		}()
	}
}
