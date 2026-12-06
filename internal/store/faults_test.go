package store_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/store/storetest"
)

// eacces: ein Lesefehler, der weder "fehlt" noch "kaputt" heißt.
var eacces = &fs.PathError{Op: "read", Path: "x", Err: syscall.EACCES}

// Umbenannt, aber der Ordner ließ sich nicht sichern (fsync): Die Änderung
// gilt (Speicher und Platte gleich), SaveHealth meldet "nicht gesichert",
// das Journal warnt; Resave sichert den Ordner wieder und meldet gesund.
func TestDirSyncFailureStillCommits(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	s, j := openLogged(t, f)
	f.FailOp(dir, "SyncDir", errors.New("fsync gescheitert"))
	if err := s.Update(bounded(t), addRecipient("Neu", nil)); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !hasLabel(s.State(), "Neu") || !hasLabel(stateIn(f, "state.json"), "Neu") {
		t.Error("Änderung gilt nicht oder steht nicht in state.json")
	}
	if s.SaveHealth().Durable {
		t.Error("SaveHealth meldet das ungesicherte Umbenennen nicht")
	}
	if j.count("Datenordner aber nicht (fsync)") != 1 {
		t.Error("keine Warnung im Journal")
	}
	f.Heal()
	n := f.Calls()
	s.Resave(bounded(t))
	if !s.SaveHealth().Durable || !calledSince(f, n, "SyncDir", dir) {
		t.Error("Resave sichert den Ordner nicht wieder")
	}
}

// Ein Lesefehler auf state.json (Rechte, Platte) ist nicht "kaputt": Notbetrieb
// mit Grund, nie beiseitelegen, nie Rückfall auf die lesbare Vorfassung –
// keine Datei ändert sich.
func TestUnreadableStateMeansEmergency(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	plant(t, f, "state.prev.json", sample(11))
	f.FailOp(at("state.json"), "ReadFile", eacces)
	before := files(f)
	s, info := open(t, f)
	if info.Mode != store.StartEmergency || !s.Emergency() || info.Rewound {
		t.Fatalf("Start: %s, Rücksprung %v", mode(info.Mode), info.Rewound)
	}
	if !strings.Contains(info.EmergencyCause, "state.json nicht lesbar") ||
		!strings.Contains(info.EmergencyCause, "kein Rückfall") {
		t.Errorf("Grund: %q", info.EmergencyCause)
	}
	if after := files(f); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("Dateien verändert:\nvorher %v\nnachher %v", before, after)
	}

	// Andere Notbetriebe nennen ihren Grund ebenso.
	g := storetest.New()
	g.Put(at("state.json"), garbage)
	_, info = open(t, g)
	if info.Mode != store.StartEmergency || !strings.Contains(info.EmergencyCause, "Empfängerliste nicht lesbar") {
		t.Errorf("beide kaputt: %s, %q", mode(info.Mode), info.EmergencyCause)
	}
	if _, info = open(t, storetest.New()); info.EmergencyCause != "" {
		t.Errorf("Neuanfang mit Grund: %q", info.EmergencyCause)
	}
}

// Ein Lesefehler auf runtime.json oder sessions.json: leer anfangen, die
// Datei als <base>.unreadable-<Zeit>.json beiseitelegen (ihre outbox kann
// noch nicht angehängte Einträge tragen; das nächste Sichern ersetzte sie),
// eigener Merker (nicht "verworfen"). Das Beiseitegelegte ist eine Spur
// früherer Nutzung.
func TestUnreadableVolatileMovedAside(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	rt := model.NewRuntime()
	rt.LifebeatAt = t0.Unix() - 20
	plant(t, f, "runtime.json", rt)
	plant(t, f, "sessions.json", model.NewSessions())
	rtBytes, _ := f.Get(at("runtime.json"))
	f.FailOp(at("runtime.json"), "ReadFile", eacces)
	f.FailOp(at("sessions.json"), "ReadFile", eacces)
	s, info := open(t, f)
	if !info.RuntimeUnreadable || !info.SessionsUnreadable || info.RuntimeDiscarded || info.SessionsDiscarded {
		t.Errorf("Merker: %+v", info)
	}
	if s.Runtime().LifebeatAt != 0 || !info.LastLifebeat.IsZero() {
		t.Error("nicht leer angefangen")
	}
	aside := at(fmt.Sprintf("runtime.unreadable-%d.json", t0.Unix()))
	if b, ok := f.Get(aside); !ok || !bytes.Equal(b, rtBytes) {
		t.Errorf("runtime.json nicht unverändert beiseitegelegt: %v", f.Names())
	}
	if _, ok := f.Get(at(fmt.Sprintf("sessions.unreadable-%d.json", t0.Unix()))); !ok {
		t.Errorf("sessions.json nicht beiseitegelegt: %v", f.Names())
	}
	for _, name := range f.Names() {
		if strings.Contains(name, ".corrupt-") {
			t.Errorf("als kaputt beiseitegelegt: %s", name)
		}
	}

	// Lässt sie sich nicht umbenennen: leer anfangen, die Datei bleibt.
	g := storetest.New()
	plant(t, g, "state.json", sample(12))
	plant(t, g, "runtime.json", rt)
	g.FailOp(at("runtime.json"), "ReadFile", eacces)
	g.FailOp(at("runtime.json"), "Rename", eacces)
	_, info = open(t, g)
	if !info.RuntimeUnreadable {
		t.Errorf("Merker: %+v", info)
	}
	if b, _ := g.Get(at("runtime.json")); !bytes.Equal(b, rtBytes) {
		t.Error("runtime.json verändert")
	}

	// Kaputt bleibt wie bisher: als corrupt beiseitelegen, "verworfen".
	h := storetest.New()
	plant(t, h, "state.json", sample(12))
	h.Put(at("runtime.json"), garbage)
	_, info = open(t, h)
	if !info.RuntimeDiscarded || info.RuntimeUnreadable {
		t.Errorf("kaputt: %+v", info)
	}
	if _, ok := h.Get(at(fmt.Sprintf("runtime.corrupt-%d.json", t0.Unix()))); !ok {
		t.Errorf("kaputte runtime.json nicht beiseitegelegt: %v", h.Names())
	}

	// Spur: Fehlen beide Zustandsdateien, ist das kein Neuanfang.
	for _, name := range []string{"runtime.unreadable-1.json", "sessions.unreadable-1.json"} {
		k := storetest.New()
		k.Put(at(name), []byte("{}"))
		if _, info := open(t, k); info.Mode != store.StartEmergency {
			t.Errorf("%s: Start %s statt Notbetrieb", name, mode(info.Mode))
		}
	}
}

// Lässt sich server.lock nicht nutzen (ein Ordner an ihrer Stelle), startet
// es trotzdem – ein Abbruch hieße unter systemd eine Neustart-Schleife ohne
// Dashboard. Der Merker sagt, dass der Ordner dabei beschreibbar war; die
// Probe-Datei bleibt nicht liegen. Ein nicht beschreibbarer Ordner:
// TestOpenOnUnwritableDir (Merker false).
func TestUnusableLockStillStarts(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	f.PutDir(at("server.lock"))
	f.Put(at("server.lock", "x"), []byte("x"))
	s, info := open(t, f)
	if !info.LockUnavailable || !info.LockDirWritable || info.Mode != store.StartNormal || !same(t, s.State(), sample(12)) {
		t.Fatalf("Start: %s, %+v", mode(info.Mode), info)
	}
	if _, ok := f.Get(at("lockprobe.tmp")); ok {
		t.Error("lockprobe.tmp liegt noch")
	}

	// Klemmt das Entfernen der Probe, räumt der Start sie mit den
	// Temp-Dateien weg.
	g := storetest.New()
	plant(t, g, "state.json", sample(12))
	g.Fail(at("server.lock"), errors.New("keine Rechte"))
	g.FailOp(at("lockprobe.tmp"), "Remove", errors.New("klemmt"))
	_, info = open(t, g)
	g.Heal()
	if !info.LockDirWritable {
		t.Errorf("Merker: %+v", info)
	}
	_, info = open(t, g)
	if _, ok := g.Get(at("lockprobe.tmp")); ok {
		t.Error("lockprobe.tmp nach dem nächsten Start noch da")
	}
}

// state-bump: Lässt sich der Ordner nach dem Umbenennen nicht sichern, ist
// das ein Fehler – es gibt kein nächstes Sichern, das es nachholt. Gelingt
// der zweite Versuch, ist alles gut.
func TestBumpFailsWithoutDirSync(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	f.FailOp(dir, "SyncDir", errors.New("fsync gescheitert"))
	if _, err := store.Bump(dir, f, clockAt(), quiet()); err == nil || !strings.Contains(err.Error(), "fsync") {
		t.Fatalf("Bump: %v", err)
	}

	// Nur das erste Sichern des Ordners scheitert (welcher Aufruf das ist,
	// zeigt ein Lauf ohne Fehler – die Folge ist fest).
	probe := storetest.New()
	plant(t, probe, "state.json", sample(12))
	if _, err := store.Bump(dir, probe, clockAt(), quiet()); err != nil {
		t.Fatal(err)
	}
	first := 0
	for _, c := range probe.Log() {
		if c.Op == "SyncDir" {
			first = c.N
			break
		}
	}
	g := storetest.New()
	plant(t, g, "state.json", sample(12))
	g.FailCall(first)
	res, err := store.Bump(dir, g, clockAt(), quiet())
	if err != nil || res.After.KeysVersion != 1012 {
		t.Fatalf("Bump mit zweitem Versuch: %v, %+v", err, res.After)
	}
	if c := g.Log()[first-1]; c.Op != "SyncDir" || c.Err == nil {
		t.Errorf("gescheitert ist %v", c)
	}
}

// Der Verlauf wird beim Start und beim Neulesen Zeile für Zeile gelesen,
// nie als ganze Datei; die uids der outbox findet er auch in Zeilen, die
// nicht mehr in den Speicher passen – nichts wird doppelt angehängt.
func TestHistoryStreamedNotSlurped(t *testing.T) {
	defer store.SetDefaultHistoryMemLimit(300)()
	old := entryAt("ganz alt", t0.Add(-time.Hour))
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	rt := model.NewRuntime()
	rt.Outbox = []model.Entry{old} // gesichert, schon angehängt, noch nicht aus der outbox
	plant(t, f, "runtime.json", rt)
	var text strings.Builder
	text.WriteString(lineOf(t, old) + "\n")
	for i := range 20 {
		text.WriteString(lineOf(t, entryAt(fmt.Sprint("Nr. ", i), t0)) + "\n")
	}
	text.WriteString(strings.Repeat("x", 2<<20) + "\n") // überlange Zeile: übersprungen
	text.WriteString(lineOf(t, entryAt("zuletzt", t0))) // ohne Zeilenende
	f.Put(at("history.jsonl"), []byte(text.String()))

	s, j := openLogged(t, f)
	s.Log(entry("neu"))
	flush(t, s)
	if n := uidCount(f, uidOf(old)); n != 1 {
		t.Errorf("alter Eintrag %d-mal im Verlauf", n)
	}
	lines := fileLines(f, "history.jsonl")
	if last := lines[len(lines)-1]; !strings.Contains(last, `"neu"`) || strings.Contains(last, "zuletzt") {
		t.Errorf("Zeilenende vor dem Anhängen fehlt: %.80s", last)
	}
	got := s.History(1000, nil)
	if len(got) == 0 || got[0].Str("label") != "neu" || countIn(got, uidOf(old)) != 0 {
		t.Errorf("Ansicht: %v", uidsOf(got))
	}
	if j.count("Verlauf im Speicher gekürzt") != 1 {
		t.Error("Kürzen nicht im Journal")
	}

	// Neulesen nach einem gescheiterten Anhängen: ebenfalls Zeile für Zeile.
	f.FailAfter(at("history.jsonl"), "AppendSync", errors.New("fsync gescheitert"))
	s.Log(entry("danach"))
	_ = s.Flush(bounded(t))
	f.Heal()
	n := f.Calls()
	if err := s.ResyncHistory(); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Log()[n:] {
		if c.Op == "ReadFile" && (contains(c.Names, at("history.jsonl")) || contains(c.Names, at("history.1.jsonl"))) {
			t.Errorf("Verlauf als ganze Datei gelesen: %v", c)
		}
	}
	for _, c := range f.Log() {
		if c.Op == "ReadFile" && contains(c.Names, at("history.jsonl")) {
			t.Errorf("beim Start als ganze Datei gelesen: %v", c)
		}
	}
	flush(t, s)
	if n := countIn(s.History(1000, nil), uidOf(old)); n != 0 {
		t.Errorf("nach dem Neulesen: alter Eintrag %d-mal in der Ansicht", n)
	}
}

// Ein Eintrag der outbox, der nur noch in history.1.jsonl steht (nach einer
// Rotation), gilt als angehängt – er wird nicht noch einmal angehängt.
func TestOutboxUIDFoundInRotatedHistory(t *testing.T) {
	old := entryAt("vor der Rotation", t0.Add(-time.Hour))
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	rt := model.NewRuntime()
	rt.Outbox = []model.Entry{old}
	plant(t, f, "runtime.json", rt)
	f.Put(at("history.1.jsonl"), []byte(lineOf(t, old)+"\n"))
	f.Put(at("history.jsonl"), []byte(lineOf(t, entryAt("danach", t0))+"\n"))
	s, _ := openFake(t, f)
	flush(t, s)
	if n := uidCount(f, uidOf(old)); n != 1 {
		t.Errorf("Eintrag %d-mal im Verlauf", n)
	}
	if n := len(fileLines(f, "history.jsonl")); n != 1 {
		t.Errorf("history.jsonl hat %d Zeilen statt 1", n)
	}
}

// Scheitert beim Start nur das Sichern des Ordners (Neuanfang, Rückfall),
// gilt der gesicherte Stand, SaveHealth meldet "nicht gesichert", und
// Resave holt es nach.
func TestStartWithoutDirSync(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *storetest.FaultFS)
		mode  store.StartMode
		want  func(st *model.State) bool
	}{
		{"Neuanfang", func(*storetest.FaultFS) {}, store.StartFresh,
			func(st *model.State) bool { return st != nil && st.KeysVersion == 0 }},
		{"Rückfall", func(f *storetest.FaultFS) {
			f.Put(at("state.json"), garbage)
			plant(t, f, "state.prev.json", sample(12))
		}, store.StartFallback,
			func(st *model.State) bool { return st != nil && st.KeysVersion == 1012 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := storetest.New()
			tc.setup(f)
			f.FailOp(dir, "SyncDir", errors.New("fsync gescheitert"))
			s, info := open(t, f)
			if info.Mode != tc.mode || s.Emergency() {
				t.Fatalf("Start: %s", mode(info.Mode))
			}
			if !tc.want(s.State()) || !tc.want(stateIn(f, "state.json")) {
				t.Errorf("Zustand: Speicher %d", s.State().KeysVersion)
			}
			if s.SaveHealth().Durable {
				t.Error("SaveHealth meldet das ungesicherte Umbenennen nicht")
			}
			f.Heal()
			s.Resave(bounded(t))
			if !s.SaveHealth().Durable {
				t.Error("Resave holt es nicht nach")
			}
			closeStore(t, s)
			re, info := open(t, f)
			if info.Mode != store.StartNormal || !tc.want(re.State()) {
				t.Errorf("Neustart: %s, Version %d", mode(info.Mode), re.State().KeysVersion)
			}
		})
	}
}

// Versagt das Lesen von history.jsonl mitten in der Datei, ist der Verlauf
// beim Start nicht lesbar (leer im Speicher, SaveHealth meldet es); vor dem
// nächsten Anhängen wird er neu gelesen, und nichts steht doppelt da.
func TestHistoryReadFailsMidway(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	var text strings.Builder
	for i := range 10 {
		text.WriteString(lineOf(t, entryAt(fmt.Sprint("Nr. ", i), t0)) + "\n")
	}
	f.Put(at("history.jsonl"), []byte(text.String()))
	f.FailReadAfter(at("history.jsonl"), 50, syscall.EIO)
	s, info := open(t, f)
	if !info.HistoryUnreadable || s.SaveHealth().History || len(s.History(100, nil)) != 0 {
		t.Fatalf("Start: unlesbar %v, Ansicht %d", info.HistoryUnreadable, len(s.History(100, nil)))
	}
	f.Heal()
	s.Log(entry("neu"))
	flush(t, s)
	if got := s.History(100, nil); len(got) != 11 || got[0].Str("label") != "neu" {
		t.Errorf("nach dem Neulesen %d Einträge", len(got))
	}
	if n := len(fileLines(f, "history.jsonl")); n != 11 {
		t.Errorf("history.jsonl hat %d Zeilen statt 11", n)
	}
}
