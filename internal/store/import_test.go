package store_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/store/storetest"
)

// TestImportAfterHookFailure: Übernahme mit force über einen vorhandenen
// Zustand, die Prüfung danach (After) scheitert. Dann entfernt Import alles,
// was dieser Lauf schrieb (state.json, runtime.json, Not-Kopie, beide
// Verlaufsdateien); die Vorfassung hält genau die Bytes des bisherigen
// Zustands, und die Kopien des bisherigen Verlaufs (before-import) bleiben –
// der Weg zurück ist offen, und auf den verworfenen Dateien startet kein
// Server.
func TestImportAfterHookFailure(t *testing.T) {
	f := storetest.New()
	s, _ := open(t, f)
	update(t, s, addRecipient("Dora", entry("vorher")))
	s.UpdateRuntime(func(d *model.Runtime) { d.LifebeatAt = t0.Unix() })
	s.UpdateSessions(func(d *model.Sessions) { d.Sessions["abc"] = session("admin") })
	flush(t, s)
	closeStore(t, s)

	oldState, ok := f.Get(at("state.json"))
	if !ok {
		t.Fatal("kein bisheriger Zustand")
	}
	oldHist, ok := f.Get(at("history.jsonl"))
	if !ok || len(oldHist) == 0 {
		t.Fatal("kein bisheriger Verlauf")
	}
	// Auch eine ältere Verlaufsdatei lag schon da.
	f.Put(at("history.1.jsonl"), oldHist)
	for _, name := range []string{"runtime.json", "sessions.json"} {
		if _, ok := f.Get(at(name)); !ok {
			t.Fatalf("%s lag vorher nicht da", name)
		}
	}

	now := t0.Add(time.Hour)
	check := errors.New("Prüfung danach gescheitert")
	var written []string
	docs := store.ImportDocs{
		State:    sample3(20),
		Runtime:  model.NewRuntime(),
		History:  []model.Entry{entryAt("neu", now)},
		History1: []model.Entry{entryAt("neu-alt", now)},
		After: func(w []string) error {
			written = slices.Clone(w)
			return check
		},
	}
	res, err := store.Import(dir, f, clock.NewFake(now), quiet(), docs, true)
	if !errors.Is(err, check) {
		t.Fatalf("erwartet den Fehler der Prüfung, bekam %v", err)
	}
	ran := []string{"history.1.jsonl", "history.jsonl", "runtime.json", "recipients.rescue.json", "state.json"}
	if !slices.Equal(written, ran) {
		t.Errorf("After sah %v, erwartet %v", written, ran)
	}
	for _, name := range ran {
		if _, ok := f.Get(at(name)); ok {
			t.Errorf("%s dieses Laufs liegt noch", name)
		}
	}
	if prev, ok := f.Get(at("state.prev.json")); !ok || !bytes.Equal(prev, oldState) {
		t.Errorf("state.prev.json hält nicht die Bytes des bisherigen Zustands (da: %v)", ok)
	}
	stamp := now.Unix()
	kept := []string{fmt.Sprintf("history.before-import-%d.jsonl", stamp), fmt.Sprintf("history.1.before-import-%d.jsonl", stamp)}
	for _, name := range kept {
		if b, ok := f.Get(at(name)); !ok || !bytes.Equal(b, oldHist) {
			t.Errorf("Kopie %s des bisherigen Verlaufs fehlt oder weicht ab (da: %v)", name, ok)
		}
		if !slices.Contains(res.Kept, name) {
			t.Errorf("Kept nennt %s nicht: %v", name, res.Kept)
		}
	}
	if _, ok := f.Get(at("sessions.json")); ok {
		t.Error("sessions.json liegt noch – alte Sitzungen gälten weiter")
	}
}
