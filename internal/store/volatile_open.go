package store

import (
	"errors"
	"io/fs"
	"time"

	"fwalarm/internal/model"
)

// openVolatile liest runtime.json und sessions.json. Kaputt → als
// <base>.corrupt-<Zeit>.json beiseitelegen, leer anfangen, Merker im
// StartInfo; ein älteres Schema ohne Umstellung zählt als kaputt, eins mit
// Umstellung wird angehoben und gilt als ungesichert (sein Schreiber sichert
// es gleich, Flush wartet darauf). Ein Lesefehler (Rechte, Platte) heißt
// nur: Inhalt unbekannt – als
// <base>.unreadable-<Zeit>.json beiseitelegen (klappt das nicht, bleibt die
// Datei liegen), leer anfangen, eigener Merker. Auch im Notbetrieb
// (Anmelden geht weiter).
func (s *Store) openVolatile(now time.Time, info *StartInfo) {
	for _, name := range []string{fileRuntime + tmpSuffix, fileSessions + tmpSuffix, fileSelfTest, fileLockProbe} {
		s.dropTmp(s.path(name))
	}
	rt, st, lifted := readVolatile(s, fileRuntime, "runtime", model.DecodeRuntime, runtimeMigrations, model.RuntimeSchema, now)
	if rt == nil {
		rt = model.NewRuntime()
	}
	if lifted {
		s.markRuntimeDirty()
		s.rtW.trigger()
	}
	info.RuntimeDiscarded, info.RuntimeUnreadable = st == docBroken, st == docUnreadable
	if rt.LifebeatAt > 0 {
		info.LastLifebeat = time.Unix(rt.LifebeatAt, 0)
	}
	s.runtime.Store(rt)

	ss, st, lifted := readVolatile(s, fileSessions, "sessions", model.DecodeSessions, sessionsMigrations, model.SessionsSchema, now)
	if ss == nil {
		ss = model.NewSessions()
	}
	if lifted {
		s.markSessionsDirty()
		s.ssW.trigger()
	}
	info.SessionsDiscarded, info.SessionsUnreadable = st == docBroken, st == docUnreadable
	s.sessions.Store(ss)
}

// readVolatile liest ein flüchtiges Dokument mit der Schema-Nummer want:
// docOK mit Inhalt (lifted: aus einem älteren Schema angehoben), sonst nil
// mit docMissing, docBroken oder docUnreadable (beide beiseitegelegt, soweit
// das ging).
func readVolatile[T any](s *Store, name, base string, decode func([]byte) (*T, error),
	table map[int]func([]byte) ([]byte, error), want int, now time.Time) (doc *T, status docStatus, lifted bool) {
	raw, err := s.fsys.ReadFile(s.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, docMissing, false
	}
	if err != nil {
		// Inhalt unbekannt (Rechte, Platte) – er kann heil sein und in seiner
		// outbox Verlaufseinträge tragen, die noch nicht angehängt sind. Das
		// nächste Sichern ersetzte ihn: also beiseitelegen (Umbenennen geht
		// auch ohne Leserecht auf die Datei); scheitert das, bleibt er liegen.
		s.log.Error(name+" nicht lesbar (Lesefehler) – leer angefangen", "err", err)
		if err := s.moveAsideAs(name, base, "unreadable", now); err != nil {
			s.log.Error(name+" nicht beiseitelegbar – bleibt liegen, das nächste Sichern ersetzt sie", "err", err)
		}
		return nil, docUnreadable, false
	}
	d, _, lifted, _, err := decodeDoc(raw, decode, table, want)
	if err == nil {
		return d, docOK, lifted
	}
	s.log.Error(name+" kaputt – leer angefangen", "err", err)
	if err := s.moveAside(name, base, now); err != nil {
		s.log.Error(name+" nicht beiseitelegbar", "err", err)
	}
	return nil, docBroken, false
}
