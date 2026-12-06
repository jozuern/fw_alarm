package store_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/store/storetest"
)

// fw-alarm state-bump nach dem Zurückspielen einer Sicherung: Unter der
// Sperre wird die Rücksprung-Regel auf die lesbare state.json angewandt
// (+1000, offener Befehl abgebrochen, state_rewound mit source=restore in
// der outbox) und gesichert – der alte Stand wird zur Vorfassung. Der
// nächste Start meldet den Rücksprung (StartInfo), genau einmal.
func TestBump(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	original, _ := f.Get(at("state.json"))

	res, err := store.Bump(dir, f, clockAt(), quiet())
	if err != nil {
		t.Fatalf("Bump: %v", err)
	}
	if want := (store.BumpNumbers{KeysVersion: 12, NextID: 8, CommandID: 5}); res.Before != want {
		t.Errorf("vorher %+v, erwartet %+v", res.Before, want)
	}
	if want := (store.BumpNumbers{KeysVersion: 1012, NextID: 1008, CommandID: 1005}); res.After != want {
		t.Errorf("nachher %+v, erwartet %+v", res.After, want)
	}
	if res.Cancelled == nil || res.Cancelled.ID != 4 || res.Cancelled.Type != "TEST" {
		t.Errorf("abgebrochener Befehl: %+v", res.Cancelled)
	}

	st := stateIn(f, "state.json")
	if st.KeysVersion != 1012 || st.NextID != 1008 || st.Commands.NextID != 1005 {
		t.Errorf("gesichert: Version %d, id %d, Befehl %d", st.KeysVersion, st.NextID, st.Commands.NextID)
	}
	if c := st.Commands.Current; c == nil || c.State != model.CommandCancelled || c.CancelReason != model.RewindCancelReason {
		t.Errorf("Befehl nach dem Rücksprung: %+v", c)
	}
	events := map[string]string{}
	for _, e := range st.Outbox {
		events[e.Str("event")] = e.Str("source")
	}
	if src, ok := events[model.EvStateRewound]; !ok || src != string(model.RewindRestore) {
		t.Errorf("outbox: %v", events)
	}
	if _, ok := events[model.EvCancelled]; !ok {
		t.Errorf("outbox ohne cancelled: %v", events)
	}
	if prev, _ := f.Get(at("state.prev.json")); !bytes.Equal(prev, original) {
		t.Error("die Vorfassung ist nicht der zurückgespielte Stand")
	}
	for _, name := range f.Names() {
		if strings.HasSuffix(name, ".tmp") {
			t.Errorf("Temp-Datei liegt noch da: %s", name)
		}
	}

	// Der nächste Start: normal, mit gemeldetem Rücksprung aus der Sicherung –
	// die Einträge kommen in den Verlauf.
	s, info := open(t, f)
	if info.Mode != store.StartNormal || !info.Rewound || info.RewindSource != model.RewindRestore {
		t.Errorf("Start nach state-bump: %+v", info)
	}
	flush(t, s)
	closeStore(t, s)
	if n := strings.Count(strings.Join(fileLines(f, "history.jsonl"), "\n"), `"event":"state_rewound"`); n != 1 {
		t.Errorf("state_rewound %d-mal im Verlauf", n)
	}
	// Und der Start danach meldet nichts mehr.
	if _, info := open(t, f); info.Rewound {
		t.Errorf("zweiter Start meldet den Rücksprung erneut: %+v", info)
	}
}

// state-bump ändert nichts, wenn es die Sperre nicht bekommt (ein Server
// läuft, oder sie lässt sich nicht anlegen) oder state.json selbst nicht
// lesbar ist – die Vorfassung zählt hier nicht.
func TestBumpRefuses(t *testing.T) {
	newerSchema := []byte(`{"schema":99}`)
	for _, tc := range []struct {
		name  string
		setup func(f *storetest.FaultFS) (release func())
		want  error // nil = nur ein Fehler
	}{
		{"ein Server hält die Sperre", func(f *storetest.FaultFS) func() {
			plant(t, f, "state.json", sample(12))
			release, err := f.Lock(at("server.lock"))
			if err != nil {
				t.Fatal(err)
			}
			return func() { _ = release() }
		}, store.ErrLocked},
		{"Sperre nicht anlegbar", func(f *storetest.FaultFS) func() {
			plant(t, f, "state.json", sample(12))
			f.Fail(at("server.lock"), errors.New("keine Rechte"))
			return nil
		}, store.ErrNoLock},
		{"nur die Vorfassung lesbar", func(f *storetest.FaultFS) func() {
			f.Put(at("state.json"), garbage)
			plant(t, f, "state.prev.json", sample(12))
			return nil
		}, nil},
		{"state.json fehlt", func(f *storetest.FaultFS) func() {
			plant(t, f, "state.prev.json", sample(12))
			return nil
		}, nil},
		{"Schema neuer als das Programm", func(f *storetest.FaultFS) func() {
			f.Put(at("state.json"), newerSchema)
			return nil
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := storetest.New()
			if release := tc.setup(f); release != nil {
				defer release()
			}
			before := files(f)
			_, err := store.Bump(dir, f, clockAt(), quiet())
			if err == nil {
				t.Fatal("Bump gelang")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("Fehler %v, erwartet %v", err, tc.want)
			}
			after := files(f)
			delete(after, at("server.lock")) // die Sperre selbst darf angelegt worden sein
			delete(before, at("server.lock"))
			if !maps.Equal(before, after) {
				t.Errorf("Dateien geändert:\nvorher %v\nnachher %v", before, after)
			}
		})
	}
}

// Ein Verlauf, der beim Start nicht lesbar ist, steht in StartInfo
// (fw-alarm health nennt es).
func TestStartNamesUnreadableHistory(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	f.PutDir(at("history.jsonl"))
	f.Put(at("history.jsonl", "inhalt"), []byte("x\n"))
	if _, info := open(t, f); !info.HistoryUnreadable {
		t.Errorf("StartInfo: %+v", info)
	}
	// Aufräumen, damit das Schließen am Ende sichern kann.
	if err := f.Remove(at("history.jsonl", "inhalt")); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove(at("history.jsonl")); err != nil {
		t.Fatal(err)
	}
	g := storetest.New()
	plant(t, g, "state.json", sample(12))
	if _, info := open(t, g); info.HistoryUnreadable {
		t.Errorf("lesbarer Verlauf: %+v", info)
	}
}

// Eine zurückgespielte Sicherung bringt sessions.json mit – samt Sitzungen,
// die nach der Sicherung endeten (Abmelden, Ablauf). Der Start nach
// state-bump (Quelle restore) beendet deshalb alle Sitzungen: Jeder meldet
// sich einmal neu an. Ein Rückfall auf die Vorfassung lässt sie stehen –
// sessions.json ist dann die eigene, aktuelle.
func TestRestoreEndsSessions(t *testing.T) {
	ss := model.NewSessions()
	ss.Sessions["ab12"] = session("admin")

	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	plant(t, f, "sessions.json", ss)
	if _, err := store.Bump(dir, f, clockAt(), quiet()); err != nil {
		t.Fatalf("Bump: %v", err)
	}
	s, info := open(t, f)
	if !info.Rewound || info.RewindSource != model.RewindRestore || !info.SessionsEnded {
		t.Errorf("Start: %+v", info)
	}
	if n := len(s.Sessions().Sessions); n != 0 {
		t.Errorf("%d Sitzungen nach dem Zurückspielen", n)
	}
	flush(t, s)
	if got := sessionsIn(f); got == nil || len(got.Sessions) != 0 {
		t.Errorf("sessions.json nach dem Zurückspielen: %+v", got)
	}

	g := storetest.New()
	g.Put(at("state.json"), garbage)
	plant(t, g, "state.prev.json", sample(12))
	plant(t, g, "sessions.json", ss)
	s, info = open(t, g)
	if info.RewindSource != model.RewindPrev || info.SessionsEnded || len(s.Sessions().Sessions) != 1 {
		t.Errorf("Rückfall: %+v, %d Sitzungen", info, len(s.Sessions().Sessions))
	}
}

// Eine sessions.json mit mehr als 32 Sitzungen eines Kontos (aus der Zeit
// vor der Grenze oder von Hand) wird beim Start gekürzt wie bei einer
// Anmeldung: Es bleiben je Konto die 32 zuletzt benutzten, und das wird
// gesichert.
func TestOpenTrimsSessionsPerAccount(t *testing.T) {
	ss := model.NewSessions()
	ss.Sessions["chef"] = session("chef")
	for i := range 50 {
		e := session("leser")
		e.Role = "readonly"
		e.LastSeen = t0.Unix() - int64(1000-i)
		ss.Sessions[fmt.Sprintf("r%02d", i)] = e
	}
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	plant(t, f, "sessions.json", ss)
	s, _ := open(t, f)
	got := s.Sessions().Sessions
	if len(got) != 1+model.MaxSessionsPerAccount {
		t.Fatalf("%d Sitzungen nach dem Start, erwartet %d", len(got), 1+model.MaxSessionsPerAccount)
	}
	if _, ok := got["chef"]; !ok {
		t.Error("die Admin-Sitzung ging mit")
	}
	for i := range 50 {
		_, ok := got[fmt.Sprintf("r%02d", i)]
		if want := i >= 50-model.MaxSessionsPerAccount; ok != want {
			t.Errorf("r%02d: bleibt %v, erwartet %v", i, ok, want)
		}
	}
	flush(t, s)
	if on := sessionsIn(f); on == nil || len(on.Sessions) != 1+model.MaxSessionsPerAccount {
		t.Errorf("sessions.json nach dem Start nicht gekürzt gesichert")
	}
}

// Ein älterer Eintrag state_rewound mit der Quelle "import" (so schrieb
// ihn die einmalige Übernahme der PHP-Daten bis 12/2026) liest ein Start
// weiter, ohne sich zu verweigern: als Rücksprung durch ein anderes
// Programm – Start normal, Rücksprung gemeldet, alle Sitzungen beendet,
// der Eintrag kommt einmal in den Verlauf.
func TestOldImportRewindMarker(t *testing.T) {
	ss := model.NewSessions()
	ss.Sessions["ab12"] = session("admin")

	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	plant(t, f, "sessions.json", ss)
	if _, err := store.Bump(dir, f, clockAt(), quiet()); err != nil {
		t.Fatalf("Bump: %v", err)
	}
	raw, _ := f.Get(at("state.json"))
	var old []byte
	for _, restore := range []string{`"source":"restore"`, `"source": "restore"`} {
		if bytes.Count(raw, []byte(restore)) == 1 {
			old = bytes.Replace(raw, []byte(restore), []byte(strings.Replace(restore, "restore", "import", 1)), 1)
		}
	}
	if old == nil {
		t.Fatalf("state.json ohne genau ein source=restore:\n%s", raw)
	}
	f.Put(at("state.json"), old)

	s, info := open(t, f)
	if info.Mode != store.StartNormal || !info.Rewound || info.RewindSource != "import" || !info.SessionsEnded {
		t.Errorf("Start mit altem Eintrag: %+v", info)
	}
	if n := len(s.Sessions().Sessions); n != 0 {
		t.Errorf("%d Sitzungen nach dem Rücksprung", n)
	}
	flush(t, s)
	closeStore(t, s)
	if n := strings.Count(strings.Join(fileLines(f, "history.jsonl"), "\n"), `"source":"import"`); n != 1 {
		t.Errorf("state_rewound mit source=import %d-mal im Verlauf", n)
	}
	if _, info := open(t, f); info.Rewound {
		t.Errorf("zweiter Start meldet den Rücksprung erneut: %+v", info)
	}
}
