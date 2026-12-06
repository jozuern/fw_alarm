package model

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
)

// SessionsSchema ist die Nummer des Dateiformats von sessions.json (2: mit
// passkey_id; die Umstellung von 1 steht in store/migrate.go).
const SessionsSchema = 2

// Sessions sind die Sitzungen des Dashboards (sessions.json), Schlüssel =
// SHA-256 (hex) der Sitzungs-ID – die ID selbst steht nirgends.
type Sessions struct {
	Schema   int                `json:"schema"`
	Sessions map[string]Session `json:"sessions"`
}

// Session ist eine angemeldete Sitzung.
type Session struct {
	User      string `json:"user"`
	Role      string `json:"role"`
	CSRF      string `json:"csrf"`
	AuthStamp string `json:"auth_stamp"`
	CreatedAt int64  `json:"created_at"`
	LastSeen  int64  `json:"last_seen"`
	// PasskeyID: der Passkey, mit dem sich die Sitzung angemeldet hat;
	// "" = mit Passwort angemeldet (Spec §8.2).
	PasskeyID string `json:"passkey_id"`
}

// NewSessions liefert eine leere Sitzungsablage.
func NewSessions() *Sessions { return (&Sessions{Schema: SessionsSchema}).Clone() }

// MarshalJSON schreibt über eine Kopie, nie null für die Tabelle (wie
// State.MarshalJSON).
func (s Sessions) MarshalJSON() ([]byte, error) {
	type plain Sessions
	return json.Marshal((*plain)(s.Clone()))
}

// MaxSessionsPerAccount: So viele Sitzungen hält ein Konto höchstens – Admin
// und Lese-Konto getrennt gezählt. Ohne Grenze könnte jeder, der ein
// Passwort kennt (das Lese-Passwort kennen die Kollegen), durch Anmelden in
// einer Schleife sessions.json und den Speicher wachsen lassen, bis der
// Dienst an seiner Speichergrenze stirbt – und nach jedem Neustart wieder.
// 32 reichen für jedes Gerät eines Kontos.
const MaxSessionsPerAccount = 32

// TrimPerAccount kürzt jedes Konto (Rolle und Benutzer; jede Rolle außer
// "admin" ist die Lese-Rolle) auf höchstens limit Sitzungen: Es gehen die am
// längsten unbenutzten (kleinstes last_seen, dann ältestes created_at, dann
// der Schlüssel). keep (darf "" sein) geht nie – die gerade angelegte
// Sitzung. Ein Konto drängt so nur seine eigenen Sitzungen hinaus, nie die
// des anderen. Liefert die Zahl der entfernten.
func (s *Sessions) TrimPerAccount(limit int, keep string) int {
	groups := map[string][]string{}
	for key, e := range s.Sessions {
		role := "readonly"
		if e.Role == "admin" {
			role = "admin"
		}
		g := role + "\x00" + e.User
		groups[g] = append(groups[g], key)
	}
	removed := 0
	for _, keys := range groups {
		if len(keys) <= limit {
			continue
		}
		slices.SortFunc(keys, func(a, b string) int {
			// keep zuletzt: Es bleibt immer.
			if (a == keep) != (b == keep) {
				if a == keep {
					return 1
				}
				return -1
			}
			ea, eb := s.Sessions[a], s.Sessions[b]
			return cmp.Or(cmp.Compare(ea.LastSeen, eb.LastSeen), cmp.Compare(ea.CreatedAt, eb.CreatedAt), strings.Compare(a, b))
		})
		for _, key := range keys[:len(keys)-limit] {
			delete(s.Sessions, key)
			removed++
		}
	}
	return removed
}
