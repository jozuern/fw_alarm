package store_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/store/storetest"
)

// schemaDoc: das Dokument v mit der Schema-Nummer n statt 1.
func schemaDoc(t testing.TB, v any, n int) []byte {
	t.Helper()
	b := doc(t, v)
	out := bytes.Replace(b, []byte(`"schema": 1,`), fmt.Appendf(nil, `"schema": %d,`, n), 1)
	if bytes.Equal(out, b) {
		t.Fatalf("schema nicht gefunden:\n%s", b)
	}
	return out
}

// journalLine: die erste Zeile des Journals, deren Meldung mit prefix
// beginnt ("" = keine).
func journalLine(journal, prefix string) string {
	for line := range strings.SplitSeq(journal, "\n") {
		if strings.Contains(line, `msg="`+prefix) || strings.Contains(line, "msg="+prefix) {
			return line
		}
	}
	return ""
}

// onlyRescueWritten: Ein normaler Start ändert keine Datei außer der
// Not-Kopie, die er einmal aus dem geltenden Zustand neu schreibt (nach
// Flush verglichen).
func onlyRescueWritten(t *testing.T, f *storetest.FaultFS, s *store.Store, before map[string]string) bool {
	t.Helper()
	flush(t, s)
	after := files(f)
	got, ok := rescueIn(f)
	if want := model.RescueFrom(s.State(), t0); !ok || !reflect.DeepEqual(got.Recipients, want.Recipients) {
		t.Errorf("Not-Kopie nach dem Start: ok=%v %+v", ok, got)
	}
	delete(after, at("recipients.rescue.json"))
	delete(before, at("recipients.rescue.json"))
	return fmt.Sprint(after) == fmt.Sprint(before)
}

// Die vier Zeilen der Start-Tabelle (Spec §6.3).
func TestStartTable(t *testing.T) {
	t.Run("lesbar → normal", func(t *testing.T) {
		for _, prev := range []string{"fehlt", "lesbar", "kaputt"} {
			f := storetest.New()
			plant(t, f, "state.json", sample(12))
			switch prev {
			case "lesbar":
				plant(t, f, "state.prev.json", sample(11))
			case "kaputt":
				f.Put(at("state.prev.json"), garbage)
			}
			before := files(f)
			s, info := open(t, f)
			if info.Mode != store.StartNormal || info.Rewound || s.Emergency() {
				t.Errorf("Vorfassung %s: %s, Rücksprung %v", prev, mode(info.Mode), info.Rewound)
			}
			if !same(t, s.State(), sample(12)) {
				t.Errorf("Vorfassung %s: Version %d", prev, s.State().KeysVersion)
			}
			if !onlyRescueWritten(t, f, s, before) {
				t.Errorf("Vorfassung %s: Dateien verändert", prev)
			}
		}
	})

	t.Run("beide fehlen, keine Spuren → Neuanfang", func(t *testing.T) {
		f := storetest.New()
		s, info := open(t, f)
		if info.Mode != store.StartFresh || s.Emergency() || info.Rewound {
			t.Fatalf("Start: %s", mode(info.Mode))
		}
		if !same(t, s.State(), model.NewState()) || s.State().KeysVersion != 0 {
			t.Errorf("Zustand: %+v", s.State())
		}
		if !same(t, stateIn(f, "state.json"), model.NewState()) {
			t.Error("leerer Zustand nicht gesichert")
		}
	})

	t.Run("Ordner fehlt und lässt sich nicht anlegen → Neuanfang im Speicher", func(t *testing.T) {
		f := storetest.New()
		f.ReadOnly(&fs.PathError{Op: "mkdir", Path: dir, Err: fs.ErrPermission})
		s, info := open(t, f)
		if info.Mode != store.StartFresh || s.Emergency() || !info.LockUnavailable {
			t.Fatalf("Start: %s, %+v", mode(info.Mode), info)
		}
		if !same(t, s.State(), model.NewState()) {
			t.Errorf("Zustand: %+v", s.State())
		}
		if f.IsDir(dir) || len(f.Names()) != 0 {
			t.Errorf("angelegt: %v", f.Names())
		}
	})

	t.Run("state.json lesbar, Vorfassung mit neuerem Schema → normal", func(t *testing.T) {
		f := storetest.New()
		plant(t, f, "state.json", sample(12))
		f.Put(at("state.prev.json"), schemaDoc(t, sample(11), 2))
		before := files(f)
		s, info := open(t, f)
		if info.Mode != store.StartNormal || s.Emergency() || !same(t, s.State(), sample(12)) {
			t.Errorf("Start: %s, Version %d", mode(info.Mode), s.State().KeysVersion)
		}
		if !onlyRescueWritten(t, f, s, before) {
			t.Error("Dateien verändert")
		}
	})

	t.Run("Rückfall auf eine Vorfassung älteren Schemas mit Umstellung", func(t *testing.T) {
		defer store.SetMigration("state", 0, func(b []byte) ([]byte, error) {
			return bytes.Replace(b, []byte(`"schema": 0,`), []byte(`"schema": 1,`), 1), nil
		})()
		f := storetest.New()
		f.Put(at("state.json"), garbage)
		older := schemaDoc(t, sample(12), 0)
		f.Put(at("state.prev.json"), older)
		s, info := open(t, f)
		if info.Mode != store.StartFallback || !info.Rewound {
			t.Fatalf("Start: %s", mode(info.Mode))
		}
		st := s.State()
		if !sameList(st, sample(12)) || st.KeysVersion != 1012 || st.Schema != model.StateSchema {
			t.Errorf("Zustand: Version %d, Schema %d", st.KeysVersion, st.Schema)
		}
		if got, _ := f.Get(at("state.schema-0.json")); !bytes.Equal(got, older) {
			t.Errorf("Original der Vorfassung nicht abgelegt: %v", f.Names())
		}
		if !same(t, stateIn(f, "state.json"), st) {
			t.Error("angehobener, zurückgesetzter Zustand nicht gesichert")
		}
		if got, _ := f.Get(at("state.prev.json")); !bytes.Equal(got, older) {
			t.Error("Vorfassung verändert")
		}
	})

	for _, broken := range []string{"kaputt", "fehlt", "verletzt eine Regel"} {
		t.Run("state.json "+broken+", Vorfassung lesbar → Rückfall", func(t *testing.T) {
			f := storetest.New()
			prev := sample(12)
			plant(t, f, "state.prev.json", prev)
			prevBytes, _ := f.Get(at("state.prev.json"))
			var bad []byte
			switch broken {
			case "kaputt":
				bad = garbage
			case "verletzt eine Regel":
				st := sample(13)
				st.Recipients[1].MuteVolume = 11 // strenger Leser: Validate scheitert
				bad = doc(t, st)
			}
			if bad != nil {
				f.Put(at("state.json"), bad)
			}
			s, info := open(t, f)
			if info.Mode != store.StartFallback || !info.Rewound || info.RewindSource != model.RewindPrev || s.Emergency() {
				t.Fatalf("Start: %s, Rücksprung %v %q", mode(info.Mode), info.Rewound, info.RewindSource)
			}
			corrupt := at(fmt.Sprintf("state.corrupt-%d.json", t0.Unix()))
			got, ok := f.Get(corrupt)
			if bad != nil && (!ok || !bytes.Equal(got, bad)) {
				t.Errorf("unlesbare Datei nicht beiseitegelegt: %v", f.Names())
			}
			if bad == nil && ok {
				t.Error("fehlende Datei beiseitegelegt")
			}
			st := s.State()
			if st.KeysVersion != prev.KeysVersion+1000 || st.NextID != prev.NextID+1000 ||
				st.Commands.NextID != prev.Commands.NextID+1000 || !sameList(st, prev) {
				t.Errorf("Rücksprung: Version %d, next_id %d, Befehl %d", st.KeysVersion, st.NextID, st.Commands.NextID)
			}
			if c := st.Commands.Current; c == nil || c.State != model.CommandCancelled || c.CancelReason != model.RewindCancelReason {
				t.Errorf("offener Befehl: %+v", c)
			}
			if n := len(st.Outbox); n != 2 || st.Outbox[1].Str("event") != model.EvStateRewound || st.Outbox[1].Str("source") != "prev" {
				t.Errorf("Outbox: %v", st.Outbox)
			}
			if !same(t, stateIn(f, "state.json"), st) {
				t.Error("zurückgesetzter Zustand nicht gesichert")
			}
			if b, _ := f.Get(at("state.prev.json")); !bytes.Equal(b, prevBytes) {
				t.Error("Vorfassung verändert")
			}
		})
	}

	type row struct {
		name  string
		setup func(f *storetest.FaultFS)
	}
	for _, r := range []row{
		{"state.json kaputt, Vorfassung fehlt", func(f *storetest.FaultFS) { f.Put(at("state.json"), garbage) }},
		{"beide kaputt", func(f *storetest.FaultFS) {
			f.Put(at("state.json"), garbage)
			f.Put(at("state.prev.json"), []byte(`{"schema": 1}`))
		}},
		{"state.json Schema neuer, Vorfassung fehlt", func(f *storetest.FaultFS) { f.Put(at("state.json"), schemaDoc(t, sample(12), 2)) }},
		{"beide fehlen, aber Spuren", func(f *storetest.FaultFS) { f.Put(at("history.jsonl"), []byte(`{"event":"key_added"}`+"\n")) }},
		{"state.json fehlt, Vorfassung kaputt", func(f *storetest.FaultFS) { f.Put(at("state.prev.json"), garbage) }},
		{"state.json fehlt, Vorfassung kaputt, dazu Spuren", func(f *storetest.FaultFS) {
			f.Put(at("state.prev.json"), garbage)
			f.Put(at("runtime.json"), doc(t, model.NewRuntime()))
		}},
		{"state.json kaputt, Vorfassung mit neuerem Schema", func(f *storetest.FaultFS) {
			f.Put(at("state.json"), garbage)
			f.Put(at("state.prev.json"), schemaDoc(t, sample(12), 2))
		}},
		{"state.json ist ein Ordner, Vorfassung kaputt", func(f *storetest.FaultFS) {
			f.PutDir(at("state.json"))
			f.Put(at("state.json", "x"), []byte("x"))
			f.Put(at("state.prev.json"), garbage)
		}},
		{"beide kaputt und dieselbe Datei", func(f *storetest.FaultFS) {
			f.Put(at("state.json"), garbage)
			if err := f.Link(at("state.json"), at("state.prev.json")); err != nil {
				panic(err)
			}
		}},
	} {
		t.Run(r.name+" → Notbetrieb", func(t *testing.T) {
			f := storetest.New()
			r.setup(f)
			before := files(f)
			s, info := open(t, f)
			if info.Mode != store.StartEmergency || !s.Emergency() || info.Rewound {
				t.Fatalf("Start: %s", mode(info.Mode))
			}
			if st := s.State(); st == nil || !same(t, st, model.NewState()) {
				t.Errorf("Zustand im Notbetrieb: %+v", st)
			}
			if after := files(f); fmt.Sprint(after) != fmt.Sprint(before) {
				t.Errorf("Dateien verändert:\nvorher %v\nnachher %v", before, after)
			}
		})
	}
}

// Fehlen beide Zustandsdateien, ist es nur dann ein Neuanfang, wenn nichts
// auf frühere Nutzung deutet – sonst Notbetrieb.
func TestFreshOnlyWithoutTraces(t *testing.T) {
	for _, trace := range []string{"history.jsonl", "history.1.jsonl", "recipients.rescue.json",
		"runtime.json", "sessions.json", "state.corrupt-1763373600.json", "state.schema-0.json",
		"runtime.corrupt-1763373600.json", "sessions.corrupt-1763373600.json"} {
		f := storetest.New()
		f.Put(at(trace), []byte("{}"))
		s, info := open(t, f)
		if info.Mode != store.StartEmergency || !s.Emergency() {
			t.Errorf("Spur %s: %s", trace, mode(info.Mode))
		}
		if _, ok := f.Get(at("state.json")); ok {
			t.Errorf("Spur %s: state.json angelegt", trace)
		}
	}
	for _, noTrace := range []string{"config.last-good.toml", "server.lock", "state.json.tmp", "selftest.tmp"} {
		f := storetest.New()
		f.Put(at(noTrace), []byte("x"))
		_, info := open(t, f)
		if info.Mode != store.StartFresh {
			t.Errorf("%s ist keine Spur: %s", noTrace, mode(info.Mode))
		}
	}
	// Lässt sich der Ordner nicht durchsehen, ist ein Neuanfang nicht sicher.
	f := storetest.New()
	f.PutDir(dir)
	f.Fail(dir, errors.New("Lesefehler"))
	_, info := open(t, f)
	if info.Mode != store.StartEmergency {
		t.Errorf("Ordner nicht lesbar: %s", mode(info.Mode))
	}
}

// Sind state.json und Vorfassung dieselbe Datei (ein Sichern starb zwischen
// Verweis und Umbenennen), wird die Vorfassung durch eine Kopie ersetzt –
// ein Bearbeiten an Ort und Stelle beschädigt dann nicht beide.
func TestSameFileRepaired(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	if err := f.Link(at("state.json"), at("state.prev.json")); err != nil {
		t.Fatal(err)
	}
	s, info := open(t, f)
	if info.Mode != store.StartNormal || !same(t, s.State(), sample(12)) {
		t.Fatalf("Start: %s", mode(info.Mode))
	}
	if f.SameFile(at("state.json"), at("state.prev.json")) {
		t.Fatal("noch dieselbe Datei")
	}
	if !same(t, stateIn(f, "state.prev.json"), sample(12)) {
		t.Error("Vorfassung ist keine Kopie von state.json")
	}
	f.Put(at("state.json"), garbage) // Bearbeiten an Ort und Stelle
	if !same(t, stateIn(f, "state.prev.json"), sample(12)) {
		t.Error("Bearbeiten von state.json beschädigt die Vorfassung")
	}
}

// Ein neueres Schema in state.json heißt: dieses Programm ist zu alt –
// Notbetrieb, was auch immer state.prev.json hält. Ein älteres Programm
// fällt nie hinter Daten zurück, die ein neueres geschrieben hat; die
// Not-Kopie hält den Alarm am Laufen, nichts wird geschrieben.
func TestSchemaNewerIsEmergency(t *testing.T) {
	t.Run("neueres Schema, Vorfassung lesbar", func(t *testing.T) {
		f := storetest.New()
		newer := schemaDoc(t, sample3(13), 2)
		f.Put(at("state.json"), newer)
		plant(t, f, "state.prev.json", sample(12))
		prevBytes, _ := f.Get(at("state.prev.json"))
		s, info := open(t, f)
		if info.Mode != store.StartEmergency || !s.Emergency() || info.Rewound {
			t.Fatalf("Start: %s, Rücksprung %v", mode(info.Mode), info.Rewound)
		}
		if !same(t, s.State(), model.NewState()) {
			t.Errorf("bedient wird nicht der leere Notbetriebs-Zustand: Version %d, %d Empfänger",
				s.State().KeysVersion, len(s.State().Recipients))
		}
		if got, _ := f.Get(at("state.json")); !bytes.Equal(got, newer) {
			t.Error("state.json verändert")
		}
		if got, _ := f.Get(at("state.prev.json")); !bytes.Equal(got, prevBytes) {
			t.Error("state.prev.json verändert")
		}
		for _, c := range f.Log() {
			for _, name := range c.Names {
				if c.Writes() && durable(name) {
					t.Errorf("Schreibaufruf auf feste Daten: %v", c)
				}
			}
		}
		if err := s.SaveState(sample(14)); !errors.Is(err, store.ErrEmergency) {
			t.Errorf("Sichern: %v", err)
		}
	})

	for _, c := range []struct {
		name  string
		setup func(*storetest.FaultFS)
	}{
		{"neueres Schema, Vorfassung fehlt", func(f *storetest.FaultFS) { f.Put(at("state.json"), schemaDoc(t, sample(12), 2)) }},
		{"neueres Schema, Vorfassung kaputt", func(f *storetest.FaultFS) {
			f.Put(at("state.json"), schemaDoc(t, sample(12), 2))
			f.Put(at("state.prev.json"), garbage)
		}},
		{"state.json fehlt, Vorfassung neuer", func(f *storetest.FaultFS) { f.Put(at("state.prev.json"), schemaDoc(t, sample(12), 2)) }},
	} {
		f := storetest.New()
		c.setup(f)
		before := files(f)
		s, info := open(t, f)
		if info.Mode != store.StartEmergency || !s.Emergency() {
			t.Errorf("%s: %s", c.name, mode(info.Mode))
		}
		if after := files(f); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("%s: Dateien verändert", c.name)
		}
	}
}

// Ein älteres Schema wird angehoben, nachdem das Original einmal als
// state.schema-<n>.json abgelegt ist; ohne Umstellung ist es unlesbar.
func TestMigrationKeepsOriginal(t *testing.T) {
	lifted := 0
	restore := store.SetMigration("state", 0, func(b []byte) ([]byte, error) {
		lifted++
		return bytes.Replace(b, []byte(`"schema": 0,`), []byte(`"schema": 1,`), 1), nil
	})
	defer restore()

	f := storetest.New()
	orig := schemaDoc(t, sample(12), 0)
	f.Put(at("state.json"), orig)
	s, info := open(t, f)
	if info.Mode != store.StartNormal || info.Rewound || !same(t, s.State(), sample(12)) || lifted != 1 {
		t.Fatalf("Start: %s, angehoben %d-mal", mode(info.Mode), lifted)
	}
	if got, _ := f.Get(at("state.schema-0.json")); !bytes.Equal(got, orig) {
		t.Errorf("Original nicht abgelegt: %v", f.Names())
	}
	if !same(t, stateIn(f, "state.json"), sample(12)) {
		t.Error("angehobener Zustand nicht gesichert")
	}
	if got, _ := f.Get(at("state.prev.json")); !bytes.Equal(got, orig) {
		t.Error("Vorfassung ist nicht das Original")
	}

	// Einmal: ein schon abgelegtes Original wird nie überschrieben.
	g := storetest.New()
	g.Put(at("state.json"), orig)
	g.Put(at("state.schema-0.json"), []byte("das erste Original"))
	open(t, g)
	if got, _ := g.Get(at("state.schema-0.json")); string(got) != "das erste Original" {
		t.Errorf("abgelegtes Original überschrieben: %s", got)
	}

	// Lässt sich das Original nicht vollständig ablegen, wird nicht
	// angehoben: Notbetrieb statt eines Anhebens ohne Original – nichts
	// wird gesichert, state.json bleibt das Original. Abgelegt wird über
	// Temp-Datei und Umbenennen; eine Datei unter dem Namen zählt nur, wenn
	// sie eine nicht leere Datei ist (Umbenennen ist unteilbar).
	for _, c := range []struct {
		name  string
		setup func(*storetest.FaultFS)
	}{
		{"Platte voll", func(f *storetest.FaultFS) {
			f.Fail(at("state.schema-0.json.tmp"), errors.New("Platte voll"))
		}},
		{"kurzes Schreiben", func(f *storetest.FaultFS) {
			f.ShortWrite(at("state.schema-0.json.tmp"), len(orig)/2)
		}},
		{"Umbenennen scheitert", func(f *storetest.FaultFS) {
			// Nur das Umbenennen: Stat, Schreiben und Zurücklesen der
			// Temp-Datei gelingen, erst das letzte Stück scheitert.
			f.FailOp(at("state.schema-0.json"), "Rename", errors.New("Platte voll"))
		}},
		{"Ordner unter dem Namen", func(f *storetest.FaultFS) { f.PutDir(at("state.schema-0.json")) }},
		{"leere Datei unter dem Namen", func(f *storetest.FaultFS) { f.Put(at("state.schema-0.json"), nil) }},
	} {
		h := storetest.New()
		h.Put(at("state.json"), orig)
		c.setup(h)
		var journal bytes.Buffer
		s, info, err := store.Open(dir, h, clock.NewFake(t0), slog.New(slog.NewTextHandler(&journal, nil)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeStore(t, s) })
		if info.Mode != store.StartEmergency || !s.Emergency() {
			t.Errorf("%s: Start %s", c.name, mode(info.Mode))
		}
		if c.name == "Umbenennen scheitert" {
			renamed := false
			for _, call := range h.Log() {
				if call.Op == "Rename" && contains(call.Names, at("state.schema-0.json")) && call.Err != nil {
					renamed = true
				}
			}
			if !renamed {
				t.Errorf("%s: das Umbenennen wurde gar nicht versucht: %v", c.name, h.Log())
			}
		}
		// Die Zeile zum Notbetrieb nennt den wirklichen Grund: state.json
		// ist lesbar, nur das Original ließ sich nicht ablegen.
		if line := journalLine(journal.String(), "Notbetrieb"); !strings.Contains(line, "Original") ||
			strings.Contains(line, "Empfängerliste nicht lesbar") {
			t.Errorf("%s: Zeile zum Notbetrieb nennt nicht den Grund: %q", c.name, line)
		}
		if got, _ := h.Get(at("state.json")); !bytes.Equal(got, orig) {
			t.Errorf("%s: state.json ersetzt, obwohl das Original nicht abgelegt ist", c.name)
		}
		if _, ok := h.Get(at("state.prev.json")); ok {
			t.Errorf("%s: Vorfassung angelegt – es wurde angehoben gesichert", c.name)
		}
		if got, ok := h.Get(at("state.schema-0.json")); ok && len(got) > 0 && !bytes.Equal(got, orig) {
			t.Errorf("%s: unvollständiges Original liegt da: %q", c.name, got)
		}
		if _, ok := h.Get(at("state.schema-0.json.tmp")); ok {
			t.Errorf("%s: Temp-Datei übrig", c.name)
		}
	}

	// Ohne Umstellung: älteres Schema = unlesbar.
	restore()
	k := storetest.New()
	k.Put(at("state.json"), orig)
	if _, info := open(t, k); info.Mode != store.StartEmergency {
		t.Errorf("ohne Umstellung, ohne Vorfassung: %s", mode(info.Mode))
	}
	k = storetest.New()
	k.Put(at("state.json"), orig)
	plant(t, k, "state.prev.json", sample(11))
	if _, info := open(t, k); info.Mode != store.StartFallback {
		t.Errorf("ohne Umstellung, Vorfassung lesbar: %s", mode(info.Mode))
	}

	// Flüchtige Daten: mit Umstellung angehoben, ohne verworfen.
	rt := model.NewRuntime()
	rt.LifebeatAt = t0.Unix() - 30
	m := storetest.New()
	plant(t, m, "state.json", sample(12))
	m.Put(at("runtime.json"), schemaDoc(t, rt, 0))
	if s, info := open(t, m); !info.RuntimeDiscarded || s.Runtime().LifebeatAt != 0 {
		t.Errorf("älteres runtime.json ohne Umstellung: verworfen %v", info.RuntimeDiscarded)
	}
	defer store.SetMigration("runtime", 0, func(b []byte) ([]byte, error) {
		return bytes.Replace(b, []byte(`"schema": 0,`), []byte(`"schema": 1,`), 1), nil
	})()
	m = storetest.New()
	plant(t, m, "state.json", sample(12))
	m.Put(at("runtime.json"), schemaDoc(t, rt, 0))
	if s, info := open(t, m); info.RuntimeDiscarded || s.Runtime().LifebeatAt != rt.LifebeatAt {
		t.Errorf("älteres runtime.json mit Umstellung: verworfen %v", info.RuntimeDiscarded)
	}
}

// sessions.json im Schema 1 (vor den Passkeys) wird angehoben, nicht
// verworfen: Niemand wird beim Einspielen abgemeldet, und der angehobene
// Stand wird gesichert (Spec §8.2).
func TestOpenKeepsSchemaOneSessions(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	f.Put(at("sessions.json"), []byte(sessionsSchemaOne))
	s, info := open(t, f)
	if info.Mode != store.StartNormal || info.SessionsDiscarded || info.SessionsUnreadable {
		t.Fatalf("Start: %s, %+v", mode(info.Mode), info)
	}
	got := s.Sessions().Sessions
	if len(got) != 2 || got["aa11"].User != "admin" || got["bb22"].Role != "readonly" || got["aa11"].PasskeyID != "" {
		t.Fatalf("Sitzungen: %+v", got)
	}
	flush(t, s)
	b, ok := f.Get(at("sessions.json"))
	if !ok || !bytes.Contains(b, []byte(`"schema": 2,`)) {
		t.Fatalf("sessions.json nach Flush:\n%s", b)
	}
	if ss := sessionsIn(f); ss == nil || len(ss.Sessions) != 2 {
		t.Errorf("gesichert: %+v", ss)
	}
	for _, name := range f.Names() {
		if strings.Contains(name, "sessions.corrupt-") {
			t.Errorf("beiseitegelegt: %s", name)
		}
	}
}

// Nach einem Start im Notbetrieb schreibt die Ablage nichts Festes – kein
// Beiseitelegen, kein Aufräumen, kein Sichern, auch nicht auf Verlangen.
func TestEmergencyWritesNothing(t *testing.T) {
	f := storetest.New()
	f.Put(at("state.json"), garbage)
	f.Put(at("state.prev.json"), []byte(`{"schema": 1}`))
	f.Put(at("state.json.tmp"), []byte("Rest eines Sicherns"))
	f.Put(at("recipients.rescue.json"), doc(t, model.Rescue{Schema: 1, Recipients: []model.RescueRecipient{
		{ID: 3, Key: "testkey-anna-01", Label: "Anna"}}}))
	f.Put(at("recipients.rescue.json.tmp"), []byte("Rest"))
	before := files(f)

	s, info := open(t, f)
	if info.Mode != store.StartEmergency {
		t.Fatalf("Start: %s", mode(info.Mode))
	}
	if err := s.SaveState(sample(12)); !errors.Is(err, store.ErrEmergency) {
		t.Errorf("Sichern im Notbetrieb: %v", err)
	}
	if err := s.SaveRescue(model.Rescue{Schema: 1}); !errors.Is(err, store.ErrEmergency) {
		t.Errorf("Not-Kopie im Notbetrieb: %v", err)
	}
	for _, c := range f.Log() {
		if !c.Writes() {
			continue
		}
		for _, name := range c.Names {
			if durable(name) {
				t.Errorf("Schreibaufruf auf feste Daten: %v", c)
			}
		}
	}
	if after := files(f); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("Dateien verändert:\nvorher %v\nnachher %v", before, after)
	}
}

// Unlesbare flüchtige Daten: beiseitelegen, leer anfangen, Merker im
// StartInfo; das Lebenszeichen kommt aus runtime.json.
func TestRuntimeDiscarded(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	f.Put(at("runtime.json"), garbage)
	f.Put(at("sessions.json"), []byte(`{"schema": 2, "sessions": {"ab": {"user": "admin"}}}`))
	s, info := open(t, f)
	if info.Mode != store.StartNormal || !info.RuntimeDiscarded || !info.SessionsDiscarded {
		t.Fatalf("Start: %s, %+v", mode(info.Mode), info)
	}
	if !info.LastLifebeat.IsZero() {
		t.Errorf("Lebenszeichen aus verworfenen Daten: %v", info.LastLifebeat)
	}
	for _, name := range []string{"runtime", "sessions"} {
		if _, ok := f.Get(at(name + ".json")); ok {
			t.Errorf("%s.json nicht beiseitegelegt", name)
		}
		if _, ok := f.Get(at(fmt.Sprintf("%s.corrupt-%d.json", name, t0.Unix()))); !ok {
			t.Errorf("%s.corrupt-…: %v", name, f.Names())
		}
	}
	if !bytes.Equal(doc(t, s.Runtime()), doc(t, model.NewRuntime())) || len(s.Sessions().Sessions) != 0 {
		t.Errorf("nicht leer angefangen: %+v %+v", s.Runtime(), s.Sessions())
	}

	// Lesbare flüchtige Daten: übernommen, Lebenszeichen bekannt.
	rt := model.NewRuntime()
	rt.LifebeatAt = t0.Unix() - 42
	rt.Box = &model.BoxStatus{SeenAt: t0.Unix() - 50, Fields: model.Fields{{Name: "device_id", Value: "fw-box-1"}}}
	ss := model.NewSessions()
	ss.Sessions["ab"] = model.Session{User: "admin", Role: "admin", CSRF: "c", AuthStamp: "a"}
	g := storetest.New()
	plant(t, g, "state.json", sample(12))
	plant(t, g, "runtime.json", rt)
	plant(t, g, "sessions.json", ss)
	s, info = open(t, g)
	if info.RuntimeDiscarded || info.SessionsDiscarded || !info.LastLifebeat.Equal(time.Unix(rt.LifebeatAt, 0)) {
		t.Errorf("lesbare flüchtige Daten: %+v", info)
	}
	if !bytes.Equal(doc(t, s.Runtime()), doc(t, rt)) || !bytes.Equal(doc(t, s.Sessions()), doc(t, ss)) {
		t.Error("flüchtige Daten nicht übernommen")
	}

	// Fehlende flüchtige Daten: leer, kein Merker, Lebenszeichen unbekannt.
	h := storetest.New()
	plant(t, h, "state.json", sample(12))
	_, info = open(t, h)
	if info.RuntimeDiscarded || info.SessionsDiscarded || !info.LastLifebeat.IsZero() {
		t.Errorf("fehlende flüchtige Daten: %+v", info)
	}

	// Auch im Notbetrieb werden flüchtige Daten gelesen (Anmelden geht weiter).
	k := storetest.New()
	k.Put(at("state.json"), garbage)
	plant(t, k, "sessions.json", ss)
	s, info = open(t, k)
	if info.Mode != store.StartEmergency || len(s.Sessions().Sessions) != 1 {
		t.Errorf("Notbetrieb: %s, %d Sitzungen", mode(info.Mode), len(s.Sessions().Sessions))
	}
}

// Reste eines Sicherns beim Start: eine Datei wird entfernt, ein Ordner
// bleibt liegen.
func TestLeftoverTmp(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	for _, name := range []string{"state.json.tmp", "runtime.json.tmp", "sessions.json.tmp", "recipients.rescue.json.tmp", "selftest.tmp"} {
		f.Put(at(name), []byte("Rest"))
	}
	open(t, f)
	for _, name := range f.Names() {
		if strings.HasSuffix(name, ".tmp") {
			t.Errorf("Rest nicht entfernt: %s", name)
		}
	}

	g := storetest.New()
	plant(t, g, "state.json", sample(12))
	g.PutDir(at("runtime.json.tmp"))
	g.Put(at("runtime.json.tmp", "x"), []byte("x"))
	open(t, g)
	if !g.IsDir(at("runtime.json.tmp")) {
		t.Error("Ordner unter runtime.json.tmp entfernt")
	}
}

// Review Focus 5: Der Datenordner ist nicht beschreibbar – nicht einmal die
// Sperre lässt sich anlegen. Der Start gelingt trotzdem (LockUnavailable)
// und bedient, was er lesen konnte.
func TestOpenOnUnwritableDir(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: "x", Err: fs.ErrPermission}
	rt := model.NewRuntime()
	rt.LifebeatAt = t0.Unix() - 20

	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	plant(t, f, "state.prev.json", sample(11))
	plant(t, f, "runtime.json", rt)
	f.Put(at("state.json.tmp"), []byte("Rest"))
	before := files(f)
	f.ReadOnly(denied)
	s, info := open(t, f)
	if !info.LockUnavailable || info.LockDirWritable || info.Mode != store.StartNormal || s.Emergency() {
		t.Fatalf("Start: %s, %+v", mode(info.Mode), info)
	}
	if !same(t, s.State(), sample(12)) || s.Runtime().LifebeatAt != rt.LifebeatAt {
		t.Error("gelesener Zustand nicht bedient")
	}
	if err := s.SaveState(sample3(13)); err == nil {
		t.Error("Sichern in einem nicht beschreibbaren Ordner gelungen")
	}
	if after := files(f); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Error("Dateien verändert")
	}

	// Auch der Rückfall bedient die Vorfassung aus dem Speicher.
	g := storetest.New()
	g.Put(at("state.json"), garbage)
	plant(t, g, "state.prev.json", sample(12))
	g.ReadOnly(denied)
	s, info = open(t, g)
	if !info.LockUnavailable || info.Mode != store.StartFallback || !sameList(s.State(), sample(12)) || s.State().KeysVersion != 1012 {
		t.Errorf("Rückfall ohne Schreibrecht: %s, Version %d", mode(info.Mode), s.State().KeysVersion)
	}

	// Echter Ordner (Linux): Rechte 0500, noch keine server.lock. Die Sperre
	// lässt sich nicht anlegen – der Start gelingt trotzdem, nie ErrLocked.
	t.Run("echter Ordner", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Ordnerrechte wirken unter Windows nicht so")
		}
		if os.Geteuid() == 0 {
			t.Skip("als root greifen Ordnerrechte nicht")
		}
		d := t.TempDir()
		state := doc(t, sample(12))
		if err := os.WriteFile(filepath.Join(d, "state.json"), state, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(d, 0o700); err != nil {
				t.Error(err)
			}
		})
		s, info, err := store.Open(d, store.OSFS(), clock.NewFake(t0), quiet())
		if err != nil || s == nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(func() { closeStore(t, s) })
		if !info.LockUnavailable || info.Mode != store.StartNormal || !same(t, s.State(), sample(12)) {
			t.Errorf("Start: %s, %+v", mode(info.Mode), info)
		}
		if _, err := os.Stat(filepath.Join(d, "server.lock")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("server.lock: %v", err)
		}
		if err := s.SaveState(sample3(13)); err == nil {
			t.Error("Sichern in einem nicht beschreibbaren Ordner gelungen")
		}
		if b, err := os.ReadFile(filepath.Join(d, "state.json")); err != nil || !bytes.Equal(b, state) {
			t.Errorf("state.json verändert: %v", err)
		}
	})
}

// CheckState verlangt eine lesbare state.json – die Vorfassung zählt nicht.
func TestCheckState(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	st, err := store.CheckState(dir, f)
	if err != nil || !same(t, st, sample(12)) {
		t.Errorf("lesbar: %v", err)
	}
	for _, c := range []struct {
		name  string
		setup func(*storetest.FaultFS)
	}{
		{"fehlt", func(*storetest.FaultFS) {}},
		{"nur die Vorfassung lesbar", func(f *storetest.FaultFS) {
			f.Put(at("state.json"), garbage)
			plant(t, f, "state.prev.json", sample(12))
		}},
		{"Schema neuer", func(f *storetest.FaultFS) { f.Put(at("state.json"), schemaDoc(t, sample(12), 2)) }},
	} {
		f := storetest.New()
		c.setup(f)
		st, err := store.CheckState(dir, f)
		if err == nil || st != nil {
			t.Errorf("%s: kein Fehler", c.name)
		} else if !strings.Contains(err.Error(), "state.json") {
			t.Errorf("%s: Fehler nennt die Datei nicht: %v", c.name, err)
		}
		for _, call := range f.Log() {
			if call.Writes() {
				t.Errorf("%s: CheckState schreibt: %v", c.name, call)
			}
		}
	}
}
