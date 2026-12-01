package model

import "testing"

// Die Listen-Version, die die Box zuletzt gemeldet hat, zählt bei jeder
// Erhöhung mit (PHP bump_keys_version) – aber nur eine plausible.
func TestBoxKeysVersion(t *testing.T) {
	with := func(v string) *BoxStatus {
		return &BoxStatus{SeenAt: 1, Fields: Fields{{Name: "device_id", Value: "fw-box-1"}, {Name: "keys_version", Value: v}}}
	}
	cases := []struct {
		name string
		box  *BoxStatus
		want int
	}{
		{"nie gemeldet", nil, 0},
		{"ohne Feld", &BoxStatus{SeenAt: 1, Fields: Fields{{Name: "device_id", Value: "x"}}}, 0},
		{"leer", with(""), 0},
		{"Zahl", with("41"), 41},
		{"wie PHP (int): führende Ziffern", with("12abc"), 12},
		{"wie PHP (int): Leerraum davor", with(" 7"), 7},
		{"Kommazahl abgeschnitten", with("9.9"), 9},
		{"negativ zählt nicht", with("-5"), 0},
		// Plausibel bis 2^30: Darüber bleibt Platz für eigene Erhöhungen und
		// Rücksprünge (+1000) unter 2^31 − 1, der größten Zahl, die die
		// Firmware lesen kann.
		{"größte plausible", with("1073741824"), 1073741824},
		{"über 2^30 zählt nicht", with("1073741825"), 0},
		{"2^31 − 1 zählt nicht (+1 läse die Box nicht mehr)", with("2147483647"), 0},
		{"ab 2^31 zählt nicht", with("2147483648"), 0},
		{"riesig zählt nicht", with("99999999999999999999"), 0},
		{"Unsinn", with("abc"), 0},
	}
	for _, tc := range cases {
		if got := BoxKeysVersion(tc.box); got != tc.want {
			t.Errorf("%s: %d, erwartet %d", tc.name, got, tc.want)
		}
	}
	// Mit einer riesigen Zahl der Box läuft die Version nie über.
	s := NewState()
	s.KeysVersion = 5
	if v := s.Bump(BoxKeysVersion(with("9223372036854775807"))); v != 6 {
		t.Errorf("Bump mit unplausibler Box-Version: %d", v)
	}
}

// Was die Box höchstens melden kann (MaxPlausibleBoxNumber), lässt Platz:
// Auch danach und nach tausend Rücksprüngen (+RewindJump) liest die Box
// Listen-Version und Befehlsnummer noch, und der Zustand lässt sich
// sichern. Darüber lehnt Validate ab (TestInvalidListCannotBeSaved).
func TestBoxNumbersStayReadable(t *testing.T) {
	s := sampleState()
	s.Outbox = nil
	s.Bump(BoxKeysVersion(&BoxStatus{SeenAt: 1, Fields: Fields{{Name: "keys_version", Value: "1073741824"}}}))
	s.Commands.Current = nil
	s.NoteBoxCommandID(MaxPlausibleBoxNumber)
	for range 1000 {
		s.Rewind(RewindRestore, t0)
		s.Outbox = nil
		s.Bump(0)
	}
	if s.KeysVersion > FirmwareMaxNumber || s.Commands.NextID > FirmwareMaxNumber {
		t.Fatalf("Listen-Version %d, nächste Befehlsnummer %d", s.KeysVersion, s.Commands.NextID)
	}
	if err := s.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
}
