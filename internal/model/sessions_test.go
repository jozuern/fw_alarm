package model

import (
	"fmt"
	"testing"
)

// TrimPerAccount: je Konto (Rolle und Benutzer) höchstens limit Sitzungen;
// es gehen die am längsten unbenutzten, keep bleibt, das andere Konto
// bleibt unberührt.
func TestTrimPerAccount(t *testing.T) {
	s := NewSessions()
	s.Sessions["admin"] = Session{User: "admin", Role: "admin", LastSeen: 1}
	for i := range 40 {
		s.Sessions[fmt.Sprintf("r%02d", i)] = Session{User: "leser", Role: "readonly", LastSeen: int64(100 + i)}
	}
	// keep ist die älteste – sie bleibt trotzdem.
	s.Sessions["neu"] = Session{User: "leser", Role: "", LastSeen: 0}
	// Gleiches last_seen: das ältere created_at geht zuerst.
	s.Sessions["gleich-alt"] = Session{User: "leser", Role: "readonly", LastSeen: 120, CreatedAt: 5}
	s.Sessions["gleich-neu"] = Session{User: "leser", Role: "readonly", LastSeen: 120, CreatedAt: 6}

	if n := s.TrimPerAccount(32, "neu"); n != 43-32 {
		t.Fatalf("entfernt %d, erwartet %d", n, 43-32)
	}
	if _, ok := s.Sessions["admin"]; !ok {
		t.Error("die Admin-Sitzung ging mit")
	}
	if _, ok := s.Sessions["neu"]; !ok {
		t.Error("keep ging")
	}
	// 43 Lese-Sitzungen, 11 gehen: r00..r10 (last_seen 100..110).
	for i := range 11 {
		if _, ok := s.Sessions[fmt.Sprintf("r%02d", i)]; ok {
			t.Errorf("r%02d bleibt", i)
		}
	}
	if _, ok := s.Sessions["r11"]; !ok {
		t.Error("r11 ging")
	}
	if len(s.Sessions) != 33 {
		t.Errorf("%d Sitzungen, erwartet 33", len(s.Sessions))
	}
	// Nichts zu tun: nichts entfernt.
	if n := s.TrimPerAccount(32, ""); n != 0 {
		t.Errorf("zweiter Lauf entfernt %d", n)
	}
	// Gleiches last_seen: created_at entscheidet.
	u := NewSessions()
	u.Sessions["a"] = Session{User: "x", Role: "admin", LastSeen: 7, CreatedAt: 2}
	u.Sessions["b"] = Session{User: "x", Role: "admin", LastSeen: 7, CreatedAt: 1}
	u.TrimPerAccount(1, "")
	if _, ok := u.Sessions["a"]; !ok || len(u.Sessions) != 1 {
		t.Errorf("gleiches last_seen: %+v", u.Sessions)
	}
}
