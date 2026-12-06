package store_test

import (
	"strings"
	"testing"

	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

// sessionsSchemaOne: sessions.json, wie es das Programm vor den Passkeys
// schrieb – zwei Sitzungen, ohne passkey_id.
const sessionsSchemaOne = `{
  "schema": 1,
  "sessions": {
    "aa11": { "user": "admin", "role": "admin", "csrf": "c1", "auth_stamp": "s1", "created_at": 10, "last_seen": 20 },
    "bb22": { "user": "leser", "role": "readonly", "csrf": "c2", "auth_stamp": "s2", "created_at": 30, "last_seen": 40 }
  }
}`

// Die Umstellung 1→2 trägt in jede Sitzung passkey_id "" ein (mit Passwort
// angemeldet) und lässt alles andere, wie es war: Niemand wird abgemeldet.
func TestSessionsMigrationOneToTwo(t *testing.T) {
	if _, err := model.DecodeSessions([]byte(sessionsSchemaOne)); err == nil {
		t.Fatal("Schema 1 gilt ohne Umstellung")
	}
	lifted, err := store.LiftSessions([]byte(sessionsSchemaOne), 1)
	if err != nil {
		t.Fatalf("Umstellung: %v", err)
	}
	ss, err := model.DecodeSessions(lifted)
	if err != nil {
		t.Fatalf("angehoben nicht lesbar: %v\n%s", err, lifted)
	}
	if ss.Schema != 2 {
		t.Errorf("Schema %d", ss.Schema)
	}
	want := map[string]model.Session{
		"aa11": {User: "admin", Role: "admin", CSRF: "c1", AuthStamp: "s1", CreatedAt: 10, LastSeen: 20},
		"bb22": {User: "leser", Role: "readonly", CSRF: "c2", AuthStamp: "s2", CreatedAt: 30, LastSeen: 40},
	}
	if len(ss.Sessions) != len(want) {
		t.Fatalf("Sitzungen: %+v", ss.Sessions)
	}
	for key, w := range want {
		if got := ss.Sessions[key]; got != w || got.PasskeyID != "" {
			t.Errorf("%s: %+v, erwartet %+v", key, got, w)
		}
	}
	// Die Reihenfolge der Felder bleibt; passkey_id kommt ans Ende.
	if i, j := strings.Index(string(lifted), `"last_seen"`), strings.Index(string(lifted), `"passkey_id"`); i < 0 || j < i {
		t.Errorf("Reihenfolge:\n%s", lifted)
	}
}

// Die Umstellung macht nichts Kaputtes lesbar: Was der strenge Leser im
// Schema 1 ablehnte, ist auch nach dem Anheben nicht lesbar – ob die
// Umstellung selbst ablehnt oder danach der strenge Leser.
func TestSessionsMigrationKeepsBrokenBroken(t *testing.T) {
	const bb22 = `{ "user": "leser", "role": "readonly", "csrf": "c2", "auth_stamp": "s2", "created_at": 30, "last_seen": 40 }`
	for _, c := range []struct{ name, from, to string }{
		{"passkey_id schon da", `"csrf": "c1",`, `"csrf": "c1", "passkey_id": "x",`},
		{"doppelte Sitzung", `"bb22": {`, `"aa11": ` + bb22 + `, "bb22": {`},
		{"doppeltes Feld", `"role": "admin",`, `"role": "admin", "role": "admin",`},
		{"Feld fehlt", `"auth_stamp": "s1", `, ``},
		{"Sitzung ist null", bb22, `null`},
		{"Sitzung ist eine Zahl", bb22, `7`},
		{"Tabelle fehlt", `"sessions": {`, `"andere": {`},
		{"Tabelle doppelt", `"schema": 1,`, `"schema": 1, "sessions": {},`},
		{"Tabelle ist eine Liste", `"sessions": {`, `"sessions": [], "x": {`},
		{"doppeltes schema", `"schema": 1,`, `"schema": 1, "schema": 1,`},
		{"unbekanntes Feld oben", `"schema": 1,`, `"schema": 1, "x": 1,`},
		{"kein Objekt", sessionsSchemaOne, `[]`},
		{"kaputtes JSON", "\n}", ""},
		{"Daten nach dem Dokument", "\n}", "\n} x"},
	} {
		text := strings.Replace(sessionsSchemaOne, c.from, c.to, 1)
		if text == sessionsSchemaOne {
			t.Fatalf("%s: nichts ersetzt", c.name)
		}
		lifted, err := store.LiftSessions([]byte(text), 1)
		if err != nil {
			continue
		}
		if _, err := model.DecodeSessions(lifted); err == nil {
			t.Errorf("%s: nach dem Anheben lesbar:\n%s", c.name, lifted)
		}
	}
}

// Schema 0 gab es für sessions.json nie: keine Stufe, nicht lesbar.
func TestSessionsMigrationFromZeroMissing(t *testing.T) {
	if _, err := store.LiftSessions([]byte(sessionsSchemaOne), 0); err == nil {
		t.Fatal("Schema 0 angehoben")
	}
}
