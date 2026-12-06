package store

import (
	"errors"
	"fmt"
	"log/slog"

	"fwalarm/internal/clock"
	"fwalarm/internal/model"
)

// ErrNoLock: server.lock ließ sich nicht anlegen (Ordner nicht beschreibbar
// …) – ohne Sperre ändert Bump nichts, denn ein Server könnte daneben laufen.
var ErrNoLock = errors.New("server.lock nicht anlegbar")

// BumpNumbers sind die Nummern, die der Rücksprung anhebt.
type BumpNumbers struct{ KeysVersion, NextID, CommandID int }

// BumpResult: die Nummern vor und nach dem Rücksprung; Cancelled ist der
// Befehl, den er abbrach (nil = keiner war offen).
type BumpResult struct {
	Before, After BumpNumbers
	Cancelled     *model.Command
}

func numbersOf(st *model.State) BumpNumbers {
	return BumpNumbers{KeysVersion: st.KeysVersion, NextID: st.NextID, CommandID: st.Commands.NextID}
}

// Bump ist fw-alarm state-bump (Spec §6.3): nach dem Zurückspielen einer
// Sicherung die Rücksprung-Regel (model.RewindRestore) auf state.json in dir
// anwenden und sichern – der zurückgespielte Stand wird zur Vorfassung.
// Unter der Sperre server.lock (ErrLocked: ein anderes Programm arbeitet in
// dem Ordner; ErrNoLock: sie ließ sich nicht anlegen – dann ändert Bump
// nichts). Verlangt eine lesbare state.json: Die Vorfassung zählt nicht,
// ein neueres Schema auch nicht. Ein älteres Schema wird wie beim Start
// angehoben (Original als state.schema-<n>.json). Verlauf und Laufzeitdaten
// fasst Bump nicht an: Der Eintrag state_rewound (und cancelled) reist in
// der outbox von state.json, der nächste Start hängt ihn an den Verlauf und
// meldet den Rücksprung (StartInfo.Rewound mit RewindRestore).
func Bump(dir string, fsys FS, clk clock.Clock, log *slog.Logger) (res BumpResult, err error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Store{dir: dir, fsys: fsys, clk: clk, log: log}
	release, lerr := fsys.Lock(s.path(fileLock))
	switch {
	case errors.Is(lerr, ErrLocked):
		return res, ErrLocked
	case lerr != nil:
		return res, fmt.Errorf("%w: %v", ErrNoLock, lerr)
	}
	defer func() {
		if rerr := release(); rerr != nil && err == nil {
			// Gesichert ist schon; die Sperre endet ohnehin mit dem Prozess.
			log.Warn("server.lock nicht sauber freigegeben", "err", rerr)
		}
	}()

	r := s.readState(fileState)
	switch r.status {
	case docOK:
	case docMissing:
		return res, errors.New("state.json fehlt (die Vorfassung state.prev.json zählt hier nicht)")
	case docNewer:
		return res, fmt.Errorf("state.json hat ein neueres Schema als dieses Programm: %w", r.err)
	default:
		return res, fmt.Errorf("state.json nicht lesbar (die Vorfassung state.prev.json zählt hier nicht): %w", r.err)
	}
	if r.lifted {
		if err := s.keepOriginal(r); err != nil {
			return res, fmt.Errorf("Original des älteren Schemas %d nicht ablegbar: %w", r.from, err)
		}
	}
	s.stateBytes = r.raw
	s.repairSameFile(r.raw)

	st := r.doc
	res.Before = numbersOf(st)
	pending := st.Commands.Current != nil &&
		(st.Commands.Current.State == model.CommandPending || st.Commands.Current.State == model.CommandDelivered)
	st.Rewind(model.RewindRestore, clk.Now())
	res.After = numbersOf(st)
	if pending {
		c := *st.Commands.Current
		res.Cancelled = &c
	}
	if err := s.saveState(st); err != nil {
		return BumpResult{}, fmt.Errorf("Sichern gescheitert: %w", err)
	}
	if !s.saved.durable.Load() {
		// state.json ist umbenannt, der Ordner aber nicht gesichert (fsync,
		// saveStateDoc): Der Server sichert es mit dem nächsten Sichern nach,
		// state-bump hat kein nächstes – einmal nachsichern, sonst ein Fehler.
		if err := fsys.SyncDir(dir); err != nil {
			return BumpResult{}, fmt.Errorf("state.json geschrieben, der Datenordner ließ sich aber nicht sichern (fsync) – "+
				"ob der Rücksprung einen Stromausfall übersteht, ist offen; Platte prüfen, fw-alarm check-state zeigt den Stand: %w", err)
		}
	}
	log.Info("Rücksprung angewandt (state-bump)", "listen_version", res.After.KeysVersion,
		"next_id", res.After.NextID, "befehl", res.After.CommandID)
	return res, nil
}
