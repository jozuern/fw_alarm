package store

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/model"
)

// StartMode: worauf der Server gestartet ist (Start-Tabelle, Spec §6.3).
type StartMode int

const (
	StartNormal    StartMode = iota // state.json lesbar
	StartFresh                      // beide Zustandsdateien fehlen, keine Spur früherer Nutzung
	StartFallback                   // Rückfall auf state.prev.json mit Rücksprung
	StartEmergency                  // Notbetrieb
)

func (m StartMode) String() string {
	switch m {
	case StartNormal:
		return "normal"
	case StartFresh:
		return "neu"
	case StartFallback:
		return "rueckfall"
	case StartEmergency:
		return "notbetrieb"
	}
	return fmt.Sprintf("StartMode(%d)", int(m))
}

// StartInfo sagt, wie der Start verlief – für die Meldungen an den Admin
// (Aufgabe 23), die Auszeit-Regel (Aufgabe 21) und fw-alarm health.
type StartInfo struct {
	Mode                                StartMode
	Rewound                             bool
	RewindSource                        model.RewindSource
	RuntimeDiscarded, SessionsDiscarded bool      // kaputt: beiseitegelegt, leer angefangen
	SessionsEnded                       bool      // Rücksprung durch ein anderes Programm (state-bump): alle Sitzungen beendet
	LockUnavailable                     bool      // Sperre ließ sich nicht anlegen – Start ohne Sperre
	HistoryUnreadable                   bool      // history.jsonl (oder history.1.jsonl) war beim Start nicht lesbar
	LastLifebeat                        time.Time // null = unbekannt
	// LockDirWritable: Die Sperre fehlt (LockUnavailable), obwohl der
	// Datenordner beschreibbar ist (server.lock ein Ordner, ohne Rechte,
	// flock geht nicht) – ein zweites fw-alarm würde nicht abgewiesen und
	// könnte daneben schreiben. Bei false war der Ordner nicht beschreibbar
	// (dann sichert ohnehin keiner).
	LockDirWritable bool
	// Lesefehler (Rechte, Platte – weder "fehlt" noch kaputt): leer
	// angefangen, die Datei als <base>.unreadable-<Zeit>.json beiseitegelegt
	// (ging das nicht, liegt sie unverändert da, bis das nächste Sichern sie
	// ersetzt).
	RuntimeUnreadable, SessionsUnreadable bool
	// EmergencyCause: warum Notbetrieb (nur bei StartEmergency) – ein Satz
	// für Journal und fw-alarm health.
	EmergencyCause string
	// PasskeysOff: passkeys.json war nicht lesbar, kaputt oder neuer –
	// Passkeys sind für diesen Lauf aus, die Datei bleibt unberührt;
	// PasskeysCause sagt warum (ein Satz fürs Journal).
	PasskeysOff   bool
	PasskeysCause string
}

// Open öffnet den Datenordner dir: Sperre server.lock (bis Close), dann
// die Start-Tabelle (Spec §6.3), die flüchtigen Daten und der Verlauf. Was
// in einer gesicherten outbox steht und im Verlauf fehlt, wird angehängt;
// sonst schreibt Open nur, was die Start-Tabelle verlangt – das Nachsichern
// der outbox folgt mit dem nächsten Sichern. Danach laufen die
// Hintergrund-Schreiber bis Close; außerhalb des Notbetriebs schreibt ihr
// erster Durchgang die Not-Kopie aus dem geltenden Zustand neu.
//
// Einziger Fehler: ErrLocked – ein anderer Prozess arbeitet schon in diesem
// Ordner. Lässt sich die Sperre sonst nicht anlegen, startet er trotzdem
// (StartInfo.LockUnavailable; LockDirWritable, wenn der Ordner dabei
// beschreibbar ist) und bedient, was er lesen konnte: Ein abgebrochener
// Start hieße unter systemd (Restart=always) eine Neustart-Schleife – das
// Dashboard samt Alarm von Hand fiele aus, was schwerer wiegt als ein
// seltenes zweites Programm daneben.
func Open(dir string, fsys FS, clk clock.Clock, log *slog.Logger) (*Store, StartInfo, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Store{dir: dir, fsys: fsys, clk: clk, log: log,
		slot: make(chan struct{}, 1), pruneKick: make(chan struct{}, 1), pkSlot: make(chan struct{}, 1), stop: make(chan struct{})}
	for _, ok := range []*atomic.Bool{&s.saved.durable, &s.saved.volatile, &s.saved.sessions, &s.saved.rescue, &s.saved.history, &s.saved.passkeys} {
		ok.Store(true)
	}
	s.initWriters()
	var info StartInfo

	if err := fsys.MkdirAll(dir); err != nil {
		log.Error("Datenordner nicht anlegbar", "err", err)
	}
	release, err := fsys.Lock(s.path(fileLock))
	switch {
	case errors.Is(err, ErrLocked):
		return nil, StartInfo{}, ErrLocked
	case err != nil:
		info.LockUnavailable = true
		info.LockDirWritable = s.dirWritable()
		log.Error("server.lock nicht anlegbar – Start ohne Sperre", "err", err, "ordner_beschreibbar", info.LockDirWritable)
	default:
		s.release = release
	}

	now := clk.Now()
	s.openState(now, &info)
	s.openPasskeys(&info)
	s.openVolatile(now, &info)
	cands, want := s.startCandidates()
	found, readable := s.openHistory(want)
	info.HistoryUnreadable = !readable
	if src := s.startCheck(cands, found); src != "" && !info.Rewound {
		// Ein Rücksprung, den ein anderes Programm in die outbox von
		// state.json schrieb (fw-alarm state-bump; ältere Quellen siehe
		// model.RewindSource) und der noch nicht im Verlauf steht: Dieser
		// Start meldet ihn.
		info.Rewound, info.RewindSource = true, src
	}
	if info.Rewound && info.RewindSource != model.RewindPrev {
		info.SessionsEnded = s.endSessions()
	}
	s.trimSessions()
	if !s.emergency && (info.Mode != StartFresh || s.saved.durable.Load()) {
		// Die Not-Kopie einmal aus dem geltenden Zustand neu schreiben:
		// Fehlt sie, ist sie kaputt oder hält sie nach einem Rückfall die
		// neuere, verlorene Liste, fiele das sonst erst beim nächsten
		// Notbetrieb auf. Ein Fehlschlag zeigt SaveHealth (Hinweis in health)
		// und holt Resave nach, nicht Flush (rescueRun). Nicht bei einem
		// Neuanfang, dessen leerer Zustand nicht gesichert wurde: Eine Kopie
		// ohne state.json wäre eine Spur, und der nächste Start hielte den
		// Ordner für benutzt (Notbetrieb) – die Kopie folgt dann, wenn
		// Resave den Zustand sichert.
		s.rescueStart = s.rescueVer.Add(1)
		s.rescueW.trigger()
	}
	s.startWriters()
	log.Info("Ablage geöffnet", "start", info.Mode.String(), "ruecksprung", info.Rewound,
		"laufzeit_verworfen", info.RuntimeDiscarded, "sitzungen_verworfen", info.SessionsDiscarded,
		"sitzungen_beendet", info.SessionsEnded,
		"laufzeit_unlesbar", info.RuntimeUnreadable, "sitzungen_unlesbar", info.SessionsUnreadable,
		"sperre_fehlt", info.LockUnavailable, "sperre_fehlt_ordner_beschreibbar", info.LockDirWritable,
		"passkeys_aus", info.PasskeysOff)
	return s, info, nil
}

// dirWritable: Lässt sich im Datenordner eine Datei anlegen? Probe mit
// lockprobe.tmp (keine Spur früherer Nutzung), gleich wieder entfernt;
// klemmt das Entfernen, räumt openVolatile sie mit den Temp-Dateien weg.
func (s *Store) dirWritable() bool {
	name := s.path(fileLockProbe)
	err := s.fsys.WriteFileSync(name, nil)
	s.dropTmp(name)
	return err == nil
}

// endSessions beendet beim Start alle Sitzungen: Eine zurückgespielte
// Sicherung bringt sessions.json mit – samt Sitzungen, die
// nach der Sicherung endeten (Abmelden, Ablauf); mit zurückgespielter
// config.toml gälte für sie sogar ein inzwischen geändertes Passwort nicht
// mehr. Jeder meldet sich einmal neu an. Gesichert wird über den Schreiber
// der Sitzungen (Flush und Close versuchen es wieder). true = es gab welche.
func (s *Store) endSessions() bool {
	n := len(s.sessions.Load().Sessions)
	if n == 0 {
		return false
	}
	s.UpdateSessions(func(d *model.Sessions) { clear(d.Sessions) })
	s.log.Warn("Stand zurückgespielt – alle Sitzungen beendet", "sitzungen", n)
	return true
}

// trimSessions kürzt beim Start jedes Konto auf höchstens
// model.MaxSessionsPerAccount Sitzungen (die zuletzt benutzten bleiben) –
// wie jede Anmeldung: Eine sessions.json, die ohne die Grenze gewachsen
// ist, hielte den Dienst sonst nach jedem Neustart wieder an seiner
// Speichergrenze. Gesichert wird über den Schreiber der Sitzungen.
func (s *Store) trimSessions() {
	if s.sessions.Load().Clone().TrimPerAccount(model.MaxSessionsPerAccount, "") == 0 {
		return
	}
	n := 0
	s.UpdateSessions(func(d *model.Sessions) { n = d.TrimPerAccount(model.MaxSessionsPerAccount, "") })
	s.log.Warn("zu viele Sitzungen je Konto – die am längsten unbenutzten beendet", "beendet", n)
}

// docStatus: was beim Lesen einer Datei herauskam.
type docStatus int

const (
	docMissing docStatus = iota
	docOK
	docBroken     // gelesen, aber unbrauchbar: kaputt, Regel verletzt, älteres Schema ohne Umstellung
	docNewer      // Schema neuer als das Programm
	docUnreadable // Lesefehler (Rechte, Platte …): Der Inhalt ist unbekannt, die Datei kann heil sein
)

// stateRead ist eine gelesene Zustandsdatei.
type stateRead struct {
	status docStatus
	doc    *model.State
	raw    []byte
	lifted bool // aus einem älteren Schema angehoben
	from   int  // dessen Nummer
	err    error
}

func (r stateRead) describe() string {
	switch r.status {
	case docMissing:
		return "fehlt"
	case docOK:
		return "lesbar"
	}
	return r.err.Error()
}

// readState liest eine Zustandsdatei streng (samt Validate); ein älteres
// Schema wird angehoben, wenn es eine Umstellung gibt.
func (s *Store) readState(name string) stateRead {
	raw, err := s.fsys.ReadFile(s.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return stateRead{status: docMissing}
	}
	if err != nil {
		return stateRead{status: docUnreadable, err: err}
	}
	doc, from, lifted, newer, err := decodeDoc(raw, model.DecodeState, stateMigrations, model.StateSchema)
	switch {
	case newer:
		return stateRead{status: docNewer, raw: raw, from: from, err: err}
	case err != nil:
		return stateRead{status: docBroken, raw: raw, err: err}
	}
	return stateRead{status: docOK, doc: doc, raw: raw, lifted: lifted, from: from}
}

// decodeDoc liest ein Dokument streng. Ein SchemaError wird zuerst
// angesehen: neuer als want (die Nummer, die dieses Programm für das
// Dokument schreibt) → newer; älter → über table auf want anheben und dann
// streng lesen (fehlt eine Stufe, ist es nicht lesbar).
func decodeDoc[T any](raw []byte, decode func([]byte) (T, error),
	table map[int]func([]byte) ([]byte, error), want int) (doc T, from int, lifted, newer bool, err error) {
	doc, err = decode(raw)
	var se *model.SchemaError
	if !errors.As(err, &se) {
		return doc, 0, false, false, err
	}
	if se.Found > want {
		return doc, se.Found, false, true, err
	}
	up, lerr := lift(table, raw, se.Found, want)
	if lerr != nil {
		return doc, se.Found, false, false, fmt.Errorf("%v: %w", err, lerr)
	}
	doc, err = decode(up)
	return doc, se.Found, err == nil, false, err
}

// openState wendet die Start-Tabelle an (Spec §6.3):
//
//	state.json            state.prev.json   Folge
//	lesbar                egal              normal
//	fehlt                 fehlt, keine Spur Neuanfang (leerer Zustand, gleich gesichert)
//	fehlt oder kaputt     lesbar            Rückfall: beiseitelegen, Rücksprung, sichern
//	Schema neuer          egal              Notbetrieb
//	Lesefehler            egal              Notbetrieb (nie beiseitelegen, nie Rückfall)
//	sonst                                   Notbetrieb
//
// Der Grund eines Notbetriebs steht im Journal und in info.EmergencyCause.
func (s *Store) openState(now time.Time, info *StartInfo) {
	cur, prev := s.readState(fileState), s.readState(filePrev)
	var cause string
	switch {
	case cur.status == docOK:
		info.Mode = StartNormal
	case cur.status == docNewer:
		// Dieses Programm ist zu alt. Auch eine lesbare Vorfassung hilft
		// nicht: Ein Rückfall überschriebe den neueren Stand beim nächsten
		// Sichern; der Weg zurück ist die Anleitung (state.schema-<n>.json).
		info.Mode = StartEmergency
		cause = fmt.Sprintf("state.json hat ein neueres Schema (%d) als dieses Programm", cur.from)
	case cur.status == docUnreadable:
		// Ein Lesefehler (Rechte, Platte) sagt nichts über den Inhalt: Die
		// Datei kann heil sein. Ein Rückfall überschriebe sie beim nächsten
		// Sichern mit einem älteren Stand – also weder beiseitelegen noch
		// auf die Vorfassung zurückfallen.
		info.Mode = StartEmergency
		cause = "state.json nicht lesbar (" + cur.err.Error() + ") – kein Rückfall auf die Vorfassung; Rechte und Platte prüfen, dann neu starten"
	case prev.status == docOK && (cur.status == docMissing || cur.status == docBroken):
		info.Mode = StartFallback
	case cur.status == docMissing && prev.status == docMissing:
		info.Mode, cause = s.freshOrEmergency()
	default:
		info.Mode = StartEmergency
		cause = "Empfängerliste nicht lesbar (state.json " + cur.describe() + ", state.prev.json " + prev.describe() + ")"
	}

	// Ein älteres Schema wird nur angehoben, wenn sein Original vollständig
	// abgelegt ist – sonst Notbetrieb statt eines Anhebens ohne Original.
	var start stateRead // die Datei, auf der gestartet wird
	switch info.Mode {
	case StartNormal:
		start = cur
	case StartFallback:
		start = prev
	}
	if r := start; r.lifted {
		if err := s.keepOriginal(r); err != nil {
			s.log.Error("Original des älteren Schemas nicht ablegbar – kein Anheben, Notbetrieb", "schema", r.from, "err", err)
			info.Mode = StartEmergency
			cause = fmt.Sprintf("Original des älteren Schemas %d nicht ablegbar, die Liste wird nicht angehoben", r.from)
		}
	}

	if info.Mode == StartEmergency {
		s.emergency = true
		info.EmergencyCause = cause
		s.state.Store(model.NewState())
		s.log.Error("Notbetrieb: "+cause+" – nichts Festes wird geschrieben",
			"state.json", cur.describe(), "state.prev.json", prev.describe())
		s.readRescue()
		return
	}

	// Reste eines Sicherns der festen Daten (im Notbetrieb bleibt alles liegen).
	s.dropTmp(s.path(fileState + tmpSuffix))
	s.dropTmp(s.path(fileRescue + tmpSuffix))

	switch info.Mode {
	case StartNormal:
		s.stateBytes = cur.raw
		s.repairSameFile(cur.raw)
		s.state.Store(cur.doc)
		if cur.lifted {
			if err := s.saveState(cur.doc); err != nil {
				s.log.Error("angehobener Zustand nicht gesichert – gilt aus dem Speicher", "err", err)
			}
		}
	case StartFallback:
		s.log.Error("state.json nicht lesbar – Start auf der Vorfassung", "state.json", cur.describe())
		if cur.status == docBroken {
			if err := s.moveAside(fileState, "state", now); err != nil {
				s.log.Error("state.json nicht beiseitelegbar", "err", err)
			}
		}
		st := prev.doc
		st.Rewind(model.RewindPrev, now)
		info.Rewound, info.RewindSource = true, model.RewindPrev
		s.state.Store(st)
		if err := s.saveState(st); err != nil {
			s.log.Error("Zustand nach dem Rückfall nicht gesichert – gilt aus dem Speicher", "err", err)
		}
	case StartFresh:
		st := model.NewState()
		s.state.Store(st)
		// Gleich sichern: Sonst machten die flüchtigen Daten, die gleich
		// entstehen, den nächsten Start zum Notbetrieb (Spur ohne Zustand).
		if err := s.saveState(st); err != nil {
			s.log.Error("leerer Zustand nicht gesichert – gilt aus dem Speicher", "err", err)
		}
	}
}

// freshOrEmergency: Fehlen beide Zustandsdateien, ist es nur ohne jede Spur
// früherer Nutzung ein Neuanfang; lässt sich der Ordner nicht durchsehen,
// ist das nicht sicher – Notbetrieb (mit Grund).
func (s *Store) freshOrEmergency() (StartMode, string) {
	traces, err := s.traces()
	if err != nil {
		s.log.Error("Datenordner nicht durchsehbar – kein Neuanfang", "err", err)
		return StartEmergency, "state.json und state.prev.json fehlen, der Datenordner ist nicht durchsehbar (" + err.Error() + ")"
	}
	if len(traces) > 0 {
		s.log.Error("Zustand fehlt, aber der Ordner wurde schon genutzt", "spuren", strings.Join(traces, ","))
		return StartEmergency, "state.json und state.prev.json fehlen, aber der Datenordner wurde schon genutzt (" + strings.Join(traces, ", ") + ")"
	}
	return StartFresh, ""
}

// traces nennt die Spuren früherer Nutzung im Datenordner: Not-Kopie,
// Verlauf, flüchtige Daten, Passkeys, beiseitegelegte und abgelegte
// Fassungen. Keine Spur sind server.lock, config.last-good.toml und
// Temp-Dateien.
func (s *Store) traces() ([]string, error) {
	names, err := s.fsys.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // kein Ordner: nichts darin
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range names {
		if isTrace(n) {
			out = append(out, n)
		}
	}
	return out, nil
}

func isTrace(name string) bool {
	switch name {
	case fileRescue, fileHistory, fileHistory1, fileRuntime, fileSessions, filePasskeys:
		return true
	}
	for _, prefix := range []string{"state.corrupt-", "state.schema-", "runtime.corrupt-", "sessions.corrupt-",
		"runtime.unreadable-", "sessions.unreadable-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// keepOriginal legt das Original eines älteren Schemas EINMAL als
// state.schema-<n>.json ab – über Temp-Datei, Zurücklesen und Umbenennen
// (writeDoc, die Bytes unverändert): Weil das Umbenennen unteilbar ist,
// heißt "die Datei ist da" auch "sie ist vollständig". Eine schon
// abgelegte, nicht leere Datei wird nie überschrieben; ein Ordner oder eine
// leere Datei unter dem Namen zählt nicht als abgelegt – dann ein Fehler.
func (s *Store) keepOriginal(r stateRead) error {
	name := fmt.Sprintf("state.schema-%d.json", r.from)
	fi, err := s.fsys.Stat(s.path(name))
	switch {
	case err == nil && fi.Mode().IsRegular() && fi.Size() > 0:
		return nil
	case err == nil:
		return fmt.Errorf("unter %s liegt kein vollständiges Original", name)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return s.writeDoc(name, r.raw, func(b []byte) ([]byte, error) { return b, nil })
}

// repairSameFile: Sind state.json und state.prev.json dieselbe Datei (ein
// Sichern starb zwischen Verweis und Umbenennen), wird die Vorfassung
// durch eine Kopie ersetzt – sonst beschädigte ein Bearbeiten an Ort und
// Stelle beide. Erst entfernen (nur der Name verschwindet), dann neu
// schreiben: Schreiben über den Verweis kürzte state.json mit.
func (s *Store) repairSameFile(raw []byte) {
	cur, prev := s.path(fileState), s.path(filePrev)
	if !s.fsys.SameFile(cur, prev) {
		return
	}
	err := s.fsys.Remove(prev)
	if err == nil {
		err = s.fsys.WriteFileSync(prev, raw)
	}
	if err == nil {
		err = s.fsys.SyncDir(s.dir)
	}
	if err != nil {
		s.log.Error("state.prev.json ist dieselbe Datei wie state.json – Kopie scheiterte", "err", err)
		return
	}
	s.log.Warn("state.prev.json war dieselbe Datei wie state.json – durch eine Kopie ersetzt")
}

// moveAside legt eine kaputte Datei als <base>.corrupt-<Unix-Zeit>.json
// beiseite (gibt es den Namen schon, mit -2, -3 … davor) – für die
// Fehlersuche.
func (s *Store) moveAside(name, base string, now time.Time) error {
	return s.moveAsideAs(name, base, "corrupt", now)
}

// moveAsideAs legt name als <base>.<kind>-<Unix-Zeit>.json beiseite (kind:
// corrupt oder unreadable), sonst wie moveAside.
func (s *Store) moveAsideAs(name, base, kind string, now time.Time) error {
	stem := fmt.Sprintf("%s.%s-%d", base, kind, now.Unix())
	for i := 1; i <= 100; i++ {
		target := stem + ".json"
		if i > 1 {
			target = fmt.Sprintf("%s-%d.json", stem, i)
		}
		_, err := s.fsys.Stat(s.path(target))
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := s.fsys.Rename(s.path(name), s.path(target)); err != nil {
			return err
		}
		s.log.Warn("unlesbare Datei beiseitegelegt", "datei", name, "nach", target)
		if err := s.fsys.SyncDir(s.dir); err != nil {
			// Umbenannt ist sie – nur ob das einen Stromausfall übersteht, ist
			// offen; das nächste Sichern sichert den Ordner wieder.
			s.log.Warn("Datenordner nach dem Beiseitelegen nicht gesichert (fsync)", "err", err)
		}
		return nil
	}
	return fmt.Errorf("kein freier Name für %s", stem)
}

// CheckState liest state.json aus dir streng (fw-alarm check-state, auch
// zur Prüfung einer Sicherung): Nur eine lesbare state.json zählt, ein Rückfall auf die
// Vorfassung nicht. Ein älteres Schema mit Umstellung ist lesbar (der
// Start hebt es an). Schreibt nichts, nimmt keine Sperre.
func CheckState(dir string, fsys FS) (*model.State, error) {
	raw, err := fsys.ReadFile(filepath.Join(dir, fileState))
	if err != nil {
		return nil, fmt.Errorf("state.json nicht lesbar: %w", err)
	}
	st, _, _, newer, err := decodeDoc(raw, model.DecodeState, stateMigrations, model.StateSchema)
	if newer {
		return nil, fmt.Errorf("state.json hat ein neueres Schema als dieses Programm: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("state.json nicht lesbar: %w", err)
	}
	return st, nil
}
