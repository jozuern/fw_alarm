package model

import "testing"

// Die Schwelle "Box offline": base, während einer Alarm-Zustellung der Box
// (alarm_pending=1, das letzte Feld zählt) mindestens 600 s.
func TestOfflineAfter(t *testing.T) {
	push := func(values ...string) *BoxStatus {
		b := &BoxStatus{SeenAt: 1}
		for _, v := range values {
			b.Fields = append(b.Fields, Field{Name: "alarm_pending", Value: v})
		}
		return b
	}
	cases := []struct {
		name string
		box  *BoxStatus
		base int
		want int
	}{
		{"kein Push", nil, 180, 180},
		{"ohne Feld", push(), 180, 180},
		{"keine Zustellung", push("0"), 180, 180},
		{"Zustellung läuft", push("1"), 180, 600},
		{"Zustellung, Schwelle schon größer", push("1"), 900, 900},
		{"nur 1 zählt", push("true"), 180, 180},
		{"das letzte Feld zählt", push("1", "0"), 180, 180},
		{"das letzte Feld zählt (umgekehrt)", push("0", "1"), 180, 600},
	}
	for _, tc := range cases {
		if got := OfflineAfter(tc.box, tc.base); got != tc.want {
			t.Errorf("%s: %d, erwartet %d", tc.name, got, tc.want)
		}
	}
}
