package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/model"
)

// ImportDocs ist, was die einmalige Übernahme der PHP-Daten schreibt (fw-alarm
// import-php, Spec §9): der feste Zustand, die flüchtigen Daten und der
// Verlauf (History = history.jsonl, History1 = history.1.jsonl; jeder
// Eintrag mit uid). Die Not-Kopie baut Import selbst aus dem Zustand
// (model.RescueFrom – samt den Einstellungen der Meldungen).
type ImportDocs struct {
	State    *model.State
	Runtime  *model.Runtime
	History  []model.Entry
	History1 []model.Entry
	// Before läuft unter server.lock, nach der Prüfung auf einen vorhandenen
	// Zustand und vor dem ersten Schreiben: ein Fehler = nichts geschrieben.
	// After läuft unter server.lock, nachdem alles geschrieben ist (written =
	// die Namen): ein Fehler entfernt, was Import schrieb (auch mit force).
	// nil = keine Prüfung.
	Before func() error
	After  func(written []string) error
}

// ImportResult: was Import tat. Rewound: ein vorhandener Zustand wurde
// ersetzt (--force) und die Rücksprung-Regel angewandt; Before sind dann die
// Nummern des bisherigen Zustands (null, wenn keiner lesbar war), After die
// geschriebenen. Kept: Kopien des bisherigen Verlaufs.
type ImportResult struct {
	Rewound   bool
	Before    BumpNumbers
	After     BumpNumbers
	Cancelled *model.Command
	Written   []string
	Kept      []string
}

// ExistingError: Im neuen Ordner liegt schon ein Zustand oder eine Spur
// früherer Nutzung – Import überschreibt ihn nur mit force.
type ExistingError struct{ Names []string }

func (e *ExistingError) Error() string {
	return "im neuen Datenordner liegt schon ein Zustand (" + strings.Join(e.Names, ", ") + ")"
}

// existing nennt state.json, state.prev.json und jede Spur früherer Nutzung.
func (s *Store) existing() ([]string, error) {
	var names []string
	for _, n := range []string{fileState, filePrev} {
		_, err := s.fsys.Stat(s.path(n))
		switch {
		case err == nil:
			names = append(names, n)
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		}
	}
	traces, err := s.traces()
	if err != nil {
		return nil, err
	}
	return append(names, traces...), nil
}

// Import schreibt die übernommenen PHP-Daten in den Datenordner dir – über
// dieselben Sicherungs-Schritte wie der Server (Temp-Datei, fsync,
// Zurücklesen mit dem strengen Leser, Umbenennen) und unter der Sperre
// server.lock (ErrLocked: ein Server läuft dort; ErrNoLock: nicht
// anlegbar). Store.Open wird NICHT aufgerufen – ein frisches Open sicherte
// sofort einen leeren Zustand.
//
// Liegt dort schon ein Zustand oder eine Spur früherer Nutzung, bricht
// Import mit *ExistingError ab, ohne etwas zu schreiben – außer force: Dann
// liegen die Nummern über denen des bisherigen Zustands und springen nach
// der Rücksprung-Regel (model.RewindImport: +1000, offener Befehl
// abgebrochen, state_rewound in der outbox – der nächste Start meldet es);
// der bisherige Verlauf bleibt als Kopie history[.1].before-import-<Zeit>.jsonl,
// sessions.json fällt weg (alle melden sich neu an), die bisherige
// state.json wird zur Vorfassung.
//
// Reihenfolge: Verlauf, Laufzeitdaten, Not-Kopie, zuletzt state.json – erst
// mit ihr ist die Übernahme da. Scheitert ein Schritt ohne force, entfernt
// Import, was es geschrieben hat. Das Lebenszeichen des Servers bleibt leer
// (Spec §9): Der erste Start zählt als nach einer Auszeit.
func Import(dir string, fsys FS, clk clock.Clock, log *slog.Logger, docs ImportDocs, force bool) (res ImportResult, err error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Store{dir: dir, fsys: fsys, clk: clk, log: log}
	if err := fsys.MkdirAll(dir); err != nil {
		return res, fmt.Errorf("Datenordner nicht anlegbar: %w", err)
	}
	release, lerr := fsys.Lock(s.path(fileLock))
	switch {
	case errors.Is(lerr, ErrLocked):
		return res, ErrLocked
	case lerr != nil:
		return res, fmt.Errorf("%w: %v", ErrNoLock, lerr)
	}
	defer func() {
		if rerr := release(); rerr != nil && err == nil {
			log.Warn("server.lock nicht sauber freigegeben", "err", rerr)
		}
	}()

	names, err := s.existing()
	if err != nil {
		return res, fmt.Errorf("Datenordner nicht durchsehbar: %w", err)
	}
	if len(names) > 0 && !force {
		return res, &ExistingError{Names: names}
	}
	if docs.Before != nil {
		if err := docs.Before(); err != nil {
			return res, err
		}
	}

	now := clk.Now()
	st := docs.State.Clone()
	if len(names) > 0 {
		// Nummern über allem, was der bisherige Zustand (oder seine
		// Vorfassung) je vergab – Box und Browser könnten sie kennen.
		for _, n := range []string{fileState, filePrev} {
			if r := s.readState(n); r.status == docOK {
				res.Before = BumpNumbers{
					KeysVersion: max(res.Before.KeysVersion, r.doc.KeysVersion),
					NextID:      max(res.Before.NextID, r.doc.NextID),
					CommandID:   max(res.Before.CommandID, r.doc.Commands.NextID),
				}
				if n == fileState {
					s.stateBytes = r.raw // wird beim Sichern zur Vorfassung
				}
			}
		}
		st.KeysVersion = max(st.KeysVersion, res.Before.KeysVersion)
		st.NextID = max(st.NextID, res.Before.NextID)
		st.Commands.NextID = max(st.Commands.NextID, res.Before.CommandID)
		pending := st.Commands.Current != nil &&
			(st.Commands.Current.State == model.CommandPending || st.Commands.Current.State == model.CommandDelivered)
		st.Rewind(model.RewindImport, now)
		res.Rewound = true
		if pending {
			c := *st.Commands.Current
			res.Cancelled = &c
		}
	}
	res.After = numbersOf(st)

	// Alles vorher prüfen und in die geschriebene Form bringen – ein Fehler
	// hier schreibt nichts.
	stateData, doc, err := canonicalState(st)
	if err != nil {
		return res, fmt.Errorf("Zustand ungültig: %w", err)
	}
	runtimeData, err := canonical(docs.Runtime, rereadRuntime)
	if err != nil {
		return res, fmt.Errorf("Laufzeitdaten ungültig: %w", err)
	}
	rescueData, err := canonical(model.RescueFrom(doc, now), rereadRescue)
	if err != nil {
		return res, fmt.Errorf("Not-Kopie ungültig: %w", err)
	}
	hist, err := historyBytes(docs.History)
	if err != nil {
		return res, err
	}
	hist1, err := historyBytes(docs.History1)
	if err != nil {
		return res, err
	}

	if force {
		for _, n := range []string{fileHistory, fileHistory1} {
			kept, err := s.keepHistory(n, now)
			if err != nil {
				return res, err
			}
			if kept != "" {
				res.Kept = append(res.Kept, kept)
			}
		}
	}
	// removeWritten entfernt, was dieser Lauf schrieb.
	removeWritten := func() {
		for _, n := range res.Written {
			if rerr := s.fsys.Remove(s.path(n)); rerr != nil {
				log.Error("Teil der Übernahme nicht entfernbar", "datei", n, "err", rerr)
			}
		}
	}
	fail := func(err error) (ImportResult, error) {
		if !force {
			removeWritten()
		}
		return res, err
	}
	write := func(name string, data []byte, reread func([]byte) ([]byte, error)) error {
		if err := s.writeDoc(name, data, reread); err != nil {
			return err
		}
		res.Written = append(res.Written, name)
		return nil
	}
	if len(hist1) > 0 {
		if err := write(fileHistory1, hist1, rereadHistory); err != nil {
			return fail(err)
		}
	} else if err := s.fsys.Remove(s.path(fileHistory1)); err != nil {
		return fail(err)
	}
	if err := write(fileHistory, hist, rereadHistory); err != nil {
		return fail(err)
	}
	if err := write(fileRuntime, runtimeData, rereadRuntime); err != nil {
		return fail(err)
	}
	if err := write(fileRescue, rescueData, rereadRescue); err != nil {
		return fail(err)
	}
	if err := write(fileState, stateData, rereadState); err != nil {
		return fail(err)
	}
	if force {
		if err := s.fsys.Remove(s.path(fileSessions)); err != nil {
			return res, fmt.Errorf("sessions.json nicht entfernbar (alte Sitzungen gälten weiter): %w", err)
		}
		if err := s.fsys.SyncDir(dir); err != nil {
			return res, fmt.Errorf("Datenordner sichern: %w", err)
		}
	}
	if docs.After != nil {
		if err := docs.After(res.Written); err != nil {
			// Ohne bestandene Prüfung darf auf diesen Dateien kein Server
			// starten – auch mit force wird entfernt, was dieser Lauf schrieb.
			removeWritten()
			return res, err
		}
	}
	log.Info("PHP-Daten übernommen", "listen_version", res.After.KeysVersion, "ruecksprung", res.Rewound)
	return res, nil
}

// historyBytes: die Einträge als Zeilen von history.jsonl (wie der Server
// sie anhängt: json.Marshal je Eintrag, Zeilenende "\n"). Ein Eintrag ohne
// uid ist ein Fehler.
func historyBytes(entries []model.Entry) ([]byte, error) {
	var b bytes.Buffer
	for i, e := range entries {
		if !hasUID(e) {
			return nil, fmt.Errorf("Verlaufseintrag %d ohne uid", i+1)
		}
		line, err := json.Marshal(e)
		if err != nil {
			return nil, fmt.Errorf("Verlaufseintrag %d nicht schreibbar: %w", i+1, err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}

// rereadHistory: Jede Zeile muss ein lesbarer Eintrag mit uid sein.
func rereadHistory(b []byte) ([]byte, error) {
	lines, _ := splitLines(b)
	for i, l := range lines {
		e, ok := parseLine(l)
		if !ok || !hasUID(e) {
			return nil, fmt.Errorf("Verlaufszeile %d nicht lesbar", i+1)
		}
	}
	return b, nil
}

// keepHistory legt eine vorhandene Verlaufsdatei als Kopie
// <name ohne .jsonl>.before-import-<Zeit>.jsonl ab (über writeDoc, unverändert).
func (s *Store) keepHistory(name string, now time.Time) (string, error) {
	data, err := s.fsys.ReadFile(s.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("%s nicht lesbar – nichts ersetzt: %w", name, err)
	}
	kept := fmt.Sprintf("%s.before-import-%d.jsonl", strings.TrimSuffix(name, ".jsonl"), now.Unix())
	if err := s.writeDoc(kept, data, func(b []byte) ([]byte, error) { return b, nil }); err != nil {
		return "", fmt.Errorf("Kopie von %s nicht ablegbar – nichts ersetzt: %w", name, err)
	}
	return kept, nil
}

// Existing nennt, was im Datenordner dir schon liegt (state.json,
// state.prev.json, Spuren früherer Nutzung) – nur gelesen, ohne Sperre: für
// eine frühe, klare Absage der Übernahme. Entscheidend bleibt die Prüfung in
// Import unter server.lock. Fehlt der Ordner, liegt nichts darin.
func Existing(dir string, fsys FS) ([]string, error) {
	if _, err := fsys.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	s := &Store{dir: dir, fsys: fsys}
	return s.existing()
}
