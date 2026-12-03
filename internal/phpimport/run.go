package phpimport

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/notify"
	"fwalarm/internal/store"
	"fwalarm/internal/textde"
)

// Options sind die Angaben eines Laufs (fw-alarm import-php).
type Options struct {
	DataDir    string // alter Datenordner der PHP-Fassung (nur gelesen)
	ConfigJSON string // config.php als JSON
	OutState   string // neuer Datenordner
	OutConfig  string // neue config.toml
	Force      bool   // vorhandenen Zustand ersetzen (Rücksprung-Regel)
	// DropRecipients: Empfänger, die wegfallen dürfen – "<id>" oder
	// "@<Stelle>" (für einen Eintrag ohne brauchbare id).
	DropRecipients []string
	DropConfigKeys []string // unbekannte Schlüssel der config.json, die wegfallen dürfen
	// SendGuardMinutes 1–180: die Probe-Sperre auf bark_key_status für so
	// viele Minuten; 0 = keine.
	SendGuardMinutes int
	ScrubKeys        bool      // jeden Bark-Key durch einen erfundenen ersetzen (Probe auf einer Kopie)
	Now              time.Time // Zeitpunkt des Laufs
	FS               store.FS  // nil = Dateisystem
	// CheckTarget prüft den neuen Datenordner, bevor etwas geschrieben wird
	// (Besitzer, internal/app); nil = keine Prüfung.
	CheckTarget func(dir string) error
	Log         *slog.Logger
}

// Env: was Main von außen bekommt.
type Env struct {
	Now         func() time.Time
	CheckTarget func(dir string) error
}

// maxNumber: höher darf keine übernommene Nummer sein – die Box liest
// Nummern als 32-Bit-Zahl, und der Rücksprung legt noch 1000 darauf (wie
// model.MaxPlausibleBoxNumber für die Nummern, die die Box meldet).
const maxNumber = model.MaxPlausibleBoxNumber

// imported ist alles Gelesene, bereit zum Schreiben.
type imported struct {
	pc      phpConfig
	rr      recipientsRead
	state   *model.State
	runtime *model.Runtime
	hist    historyFile
	hist1   historyFile
	hasHist bool
	has1    bool
	notes   []string
	// Woher die Nummern kommen (für die Zusammenfassung).
	hwVersion, boxVersion, hwNext, cmdState, cmdHist int
	bakVersion, bakNext, bakMaxID                    int
	watchN                                           int
}

// collect liest alles aus dem alten Ordner und der config.json – schreibt
// nichts. Ein *RefusalError, wenn etwas nicht verlustfrei übernehmbar ist.
func collect(o Options) (*imported, error) {
	im := &imported{}
	pc, notes, err := readConfigJSON(o.ConfigJSON, o.DropConfigKeys, o.Now)
	if err != nil {
		return nil, err
	}
	im.pc, im.notes = pc, notes
	d, err := parseDrops(o.DropRecipients)
	if err != nil {
		return nil, &RefusalError{Problems: []string{err.Error()}}
	}
	dir := o.DataDir
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("alter Datenordner %s nicht lesbar", dir)
	}
	if err := checkOldFiles(dir); err != nil {
		return nil, err
	}
	rr, err := readRecipients(dir, d)
	if err != nil {
		return nil, err
	}
	im.rr = rr
	im.notes = append(im.notes, rr.notes...)
	demo, n, err := readDemo(dir, rr.list)
	if err != nil {
		return nil, err
	}
	im.notes = append(im.notes, n...)
	settings, n := readSettings(dir)
	im.notes = append(im.notes, n...)
	choices, n := readNotify(dir, pc.cfg, rr.list)
	im.notes = append(im.notes, n...)
	cmds, n := readCommands(dir)
	im.notes = append(im.notes, n...)
	box, n := readBox(dir)
	im.notes = append(im.notes, n...)
	seen, devices, n := readBoards(dir)
	im.notes = append(im.notes, n...)
	watcher, n := readWatcher(dir)
	im.notes = append(im.notes, n...)
	watch, watchN, n := readWatch(dir)
	im.notes = append(im.notes, n...)
	im.watchN = watchN
	if im.hist1, im.has1, err = readHistory(dir, "commands.log.1"); err != nil {
		return nil, err
	}
	if im.hist, im.hasHist, err = readHistory(dir, "commands.log"); err != nil {
		return nil, err
	}

	// Nummern über allem, was es je gab (Spec §9).
	hw := readPHP(dir, "alarm_keys_version.json")
	if hw.status == fileCorrupt {
		im.notes = append(im.notes, "alarm_keys_version.json kaputt – Hochwassermarken aus Liste und Box")
	}
	if e, ok := entryOf(hw.value); ok {
		im.hwVersion, im.hwNext = int(min(e.Int("high_water"), maxNumber)), int(min(e.Int("next_id"), maxNumber))
	}
	if box != nil {
		im.boxVersion = int(min(model.IntOf(box.Fields.Get("keys_version")), maxNumber))
	}
	if rr.source == "alarm_keys.json" {
		im.bakVersion, im.bakNext, im.bakMaxID = bakNumbers(dir)
	}
	keysVersion := max(min(rr.listVersion, maxNumber), im.bakVersion, im.hwVersion, im.boxVersion, 0) + 1
	nextID := max(min(rr.listNextID, maxNumber), im.bakNext, im.bakMaxID+1, im.hwNext, rr.maxID+1, 1)
	im.cmdState = cmds.NextID
	im.cmdHist = maxCommandID(im.hist1, im.hist)
	cmds.NextID = max(cmds.NextID, im.cmdHist+1)
	if c := cmds.Current; c != nil {
		cmds.NextID = max(cmds.NextID, c.ID+1)
	}
	for _, r := range cmds.RecentTypes {
		cmds.NextID = max(cmds.NextID, r.ID+1)
	}
	for name, n := range map[string]int{"Listen-Version": keysVersion, "nächste Empfänger-id": nextID, "nächste Befehlsnummer": cmds.NextID} {
		if n > maxNumber {
			return nil, &RefusalError{Problems: []string{fmt.Sprintf("%s %d unplausibel hoch", name, n)}}
		}
	}
	st := model.NewState()
	st.KeysVersion, st.NextID = keysVersion, nextID
	st.Recipients, st.Demo, st.Settings, st.Notify, st.Commands = rr.list, demo, settings, choices, cmds
	if err := st.Validate(); err != nil {
		return nil, &RefusalError{Problems: []string{"Zustand ungültig: " + err.Error()}}
	}
	rt := model.NewRuntime()
	rt.Box, rt.AlarmsSeen, rt.Devices, rt.Watcher, rt.Watch = box, seen, devices, watcher, watch
	im.state, im.runtime = st, rt
	return im, nil
}

// abs: absoluter, bereinigter Pfad; Verweise aufgelöst, soweit es ihn gibt.
func abs(p string) string {
	a, err := filepath.Abs(p)
	if err != nil {
		a = filepath.Clean(p)
	}
	for dir, rest := a, ""; ; {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return a
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// within: liegt p in dir (oder ist es)?
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// newConfigTempPath: die Temp-Datei der config.toml eines Laufs,
// "<out-config>.import-<12 hex>.tmp" (configTempName erkennt genau diese
// Namen).
func newConfigTempPath(outConfig string) string {
	return fmt.Sprintf("%s.import-%s.tmp", outConfig, model.NewUID()[:12])
}

// configTempName erkennt den Namen (ohne Ordner) einer Temp-Datei, die
// newConfigTempPath für die config.toml mit dem Namen base anlegt.
func configTempName(base string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(base) + `\.import-[0-9a-f]{12}\.tmp$`)
}

// checkOrphanedConfigTemp: Liegt neben --out-config noch die Temp-Datei
// eines früheren Laufs (beendet zwischen Schreiben und Umbenennen, oder
// "liegt bereit" nach einem gescheiterten Umbenennen), hält sie die echte
// Konfiguration samt Hashes und Tokens – und womöglich die einzige, die zu
// einem schon geschriebenen Zustand passt. Die Übernahme läuft dann nicht
// und nennt sie: Wer übernimmt, entscheidet, ob sie an ihren Platz kommt
// oder gelöscht wird. Bewusst kein stilles Wegräumen nach einer Frist (wie
// bei edit-config): Run selbst verweist im Fehlerfall auf diese Datei, ein
// späterer Lauf dürfte sie nicht unbemerkt löschen; und eine jüngere als
// die Frist bliebe sonst ebenso unbemerkt liegen. Ein fehlender Ordner
// enthält nichts (Run legt die config.toml dann gar nicht erst an).
func checkOrphanedConfigTemp(outConfig string) error {
	dir := filepath.Dir(outConfig)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("Ordner der config.toml nicht durchsehbar (%s) – nichts geschrieben: %w", dir, err)
	}
	pattern := configTempName(filepath.Base(outConfig))
	var left []string
	for _, e := range entries {
		if pattern.MatchString(e.Name()) {
			left = append(left, filepath.Join(dir, e.Name()))
		}
	}
	if len(left) > 0 {
		return fmt.Errorf("liegen gebliebene Temp-Datei einer früheren Übernahme: %s – sie hält eine vollständige config.toml (mit Hashes und Tokens). "+
			"Erst an ihren Platz bringen oder löschen (rm), dann erneut übernehmen – nichts geschrieben", strings.Join(left, ", "))
	}
	return nil
}

// checkPaths: Nichts Neues darf im alten Ordner liegen – dorthin wird nie
// geschrieben.
func checkPaths(o Options) error {
	old := abs(o.DataDir)
	if within(abs(o.OutState), old) {
		return errors.New("--out-state liegt im alten Datenordner – dorthin schreibt die Übernahme nie")
	}
	if within(abs(o.OutConfig), old) { // die Temp-Datei liegt im selben Ordner
		return errors.New("--out-config liegt im alten Datenordner – dorthin schreibt die Übernahme nie")
	}
	if within(old, abs(o.OutState)) {
		return errors.New("der alte Datenordner liegt im neuen (--out-state) – bitte getrennte Ordner")
	}
	return nil
}

func defaults(o Options) Options {
	if o.FS == nil {
		o.FS = store.OSFS()
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	return o
}

// Run ist die Übernahme (Spec §9). Erst wird alles gelesen und geprüft –
// jeder Abbruch bis dahin schreibt nichts –, dann die config.toml als
// Temp-Datei, der Zustand über store.Import (unter server.lock, mit
// Zurücklesen), die config.toml an ihren Platz; am Ende liest Run sein
// Ergebnis mit dem strengen Leser (check-state) und schreibt die
// Zusammenfassung nach out – nie ein Key, ein Token oder ein Hash; Texte
// aus den alten Dateien (Namen, Felder) durch textde.Lines gefiltert.
func Run(o Options, out io.Writer) error {
	out = textde.LineWriter(out)
	o = defaults(o)
	if o.SendGuardMinutes < 0 || o.SendGuardMinutes > 180 {
		return errors.New("--send-guard-minutes: 1 bis 180")
	}
	if err := checkPaths(o); err != nil {
		return err
	}
	if err := checkOrphanedConfigTemp(o.OutConfig); err != nil {
		return err
	}
	im, err := collect(o)
	if err != nil {
		return err
	}
	statusKey := im.pc.statusKey
	if o.SendGuardMinutes > 0 && !model.ValidKey(statusKey) {
		return errors.New("--send-guard-minutes: bark_key_status in config.json fehlt oder ist kein gültiger Bark-Key – ohne ihn keine Probe-Sperre; nichts geschrieben")
	}
	if !o.Force {
		names, err := store.Existing(o.OutState, o.FS)
		if err != nil {
			return fmt.Errorf("neuer Datenordner nicht durchsehbar (%s): %w", o.OutState, err)
		}
		if len(names) > 0 {
			return fmt.Errorf("%w – nichts geschrieben. Erneute Übernahme nur mit --force (dann springen die Nummern um 1000: Rücksprung-Regel)",
				&store.ExistingError{Names: names})
		}
		if _, err := os.Stat(o.OutConfig); err == nil {
			return fmt.Errorf("--out-config %s gibt es schon – nichts geschrieben (ersetzen nur mit --force)", o.OutConfig)
		}
	}

	var scrub *scrubber
	var old []string
	if o.ScrubKeys {
		old = oldKeys(o.DataDir, im.pc, im.rr)
		scrub = newScrubber(old)
		scrub.apply(im)
		if statusKey != "" {
			statusKey = scrub.text(statusKey)
		}
	}
	alarmKeys := make([]string, 0, len(im.state.Recipients))
	for _, r := range im.state.Recipients {
		alarmKeys = append(alarmKeys, r.Key)
	}
	stateDir, err := filepath.Abs(o.OutState)
	if err != nil {
		return fmt.Errorf("--out-state %s: %w", o.OutState, err)
	}
	cfgData, cfg, err := finishConfig(im.pc, alarmKeys, statusKey, o.SendGuardMinutes, stateDir, o.Now)
	if err != nil {
		return err
	}

	if o.CheckTarget != nil {
		if err := o.CheckTarget(o.OutState); err != nil {
			return fmt.Errorf("%v – nichts geschrieben", err)
		}
	}
	// Eigener, zufälliger Name: Eine Datei, die nicht von diesem Lauf stammt
	// (etwa eine config.toml.tmp von Hand), wird nie überschrieben oder
	// gelöscht.
	tmp := newConfigTempPath(o.OutConfig)
	if _, err := os.Lstat(tmp); err == nil {
		return fmt.Errorf("%s gibt es schon – nichts geschrieben", tmp)
	}
	if err := o.FS.WriteFileSync(tmp, cfgData); err != nil {
		_ = o.FS.Remove(tmp) // was davon liegt, ist unvollständig und gehört diesem Lauf; ein Fehler hier ändert nichts mehr
		return fmt.Errorf("config.toml nicht schreibbar (%s) – nichts geschrieben: %w", tmp, err)
	}
	docs := store.ImportDocs{State: im.state, Runtime: im.runtime, History: im.hist.entries, History1: im.hist1.entries}
	scrubLine := ""
	if scrub != nil {
		// Beide Prüfungen laufen unter server.lock. Vorher: Liegen im neuen
		// Ordner schon Dateien mit echten Keys (eine frühere Übernahme ohne
		// --scrub-keys), würde die bisherige state.json mit --force zur
		// Vorfassung – ein Probe-Server fiele auf sie zurück. Also nichts
		// schreiben.
		docs.Before = func() error {
			hits, err := findOld(old, o.OutState)
			if err != nil {
				return err
			}
			if len(hits) > 0 {
				return fmt.Errorf("--scrub-keys: im neuen Ordner liegen schon Dateien mit Bark-Keys der alten Daten (%s) – sie blieben als Vorfassung bzw. Kopie liegen; für die Probe einen leeren Ordner nehmen",
					strings.Join(hits, ", "))
			}
			return nil
		}
		// Nachher: jede Datei des Ordners und die noch nicht platzierte
		// config.toml – ein Treffer verwirft die Übernahme (Import entfernt,
		// was es schrieb; die Temp-Datei entfernt Run).
		docs.After = func([]string) error {
			hits, err := findOld(old, o.OutState, tmp)
			if err != nil {
				return err
			}
			if len(hits) > 0 {
				for i, h := range hits {
					if h == filepath.Base(tmp) {
						hits[i] = "config.toml"
					}
				}
				return fmt.Errorf("--scrub-keys: alter Bark-Key gefunden in %s – Übernahme verworfen (geschriebene Dateien entfernt)", strings.Join(hits, ", "))
			}
			return nil
		}
		scrubLine = fmt.Sprintf("Bark-Keys ersetzt: %d, verblieben: 0", len(scrub.m))
	}
	res, err := store.Import(o.OutState, o.FS, clock.NewFake(o.Now), o.Log, docs, o.Force)
	if err != nil {
		_ = o.FS.Remove(tmp) // die config.toml gehört zu dieser Übernahme, die nicht stattfand
		var ex *store.ExistingError
		switch {
		case errors.As(err, &ex):
			return fmt.Errorf("%w – nichts geschrieben. Erneute Übernahme nur mit --force (dann springen die Nummern um 1000: Rücksprung-Regel)", err)
		case errors.Is(err, store.ErrLocked):
			return fmt.Errorf("%w (%s) – nichts geschrieben. Erst den Server beenden: systemctl stop fw-alarm", err, o.OutState)
		case errors.Is(err, store.ErrNoLock):
			return fmt.Errorf("%w (%s) – ohne Sperre könnte ein Server daneben laufen, nichts geschrieben", err, o.OutState)
		}
		return fmt.Errorf("Übernahme gescheitert (%s): %w", o.OutState, err)
	}
	if err := o.FS.Rename(tmp, o.OutConfig); err != nil {
		return fmt.Errorf("Zustand geschrieben, aber config.toml nicht an ihren Platz gebracht (%s liegt bereit): %w", tmp, err)
	}
	if err := o.FS.SyncDir(filepath.Dir(o.OutConfig)); err != nil {
		return fmt.Errorf("Ordner der config.toml nicht gesichert: %w", err)
	}

	st, err := store.CheckState(o.OutState, o.FS)
	if err != nil {
		return fmt.Errorf("Ergebnis nicht lesbar: %w", err)
	}
	summary(out, o, im, res, cfg, scrubLine, st)
	return nil
}

// summary: die Zusammenfassung – Anzahlen, was angepasst wurde und warum;
// nie ein Key, Token oder Hash.
func summary(w io.Writer, o Options, im *imported, res store.ImportResult, cfg *config.Config, scrubLine string, st *model.State) {
	// Jede Zeile durch OneLine: Namen und Felder aus den alten Dateien
	// schieben so keine Zeile ein.
	p := func(format string, a ...any) { fmt.Fprintln(w, textde.OneLine(fmt.Sprintf(format, a...))) }
	loc := cfg.Location()
	at := func(t int64) string { return time.Unix(t, 0).In(loc).Format("02.01.2006 15:04") }

	p("Übernahme der PHP-Daten abgeschlossen.")
	p("  alter Datenordner: %s (nur gelesen)", o.DataDir)
	p("  neuer Zustand:     %s", o.OutState)
	p("  Konfiguration:     %s", o.OutConfig)

	muted, permanent := 0, 0
	for _, r := range st.Recipients {
		if r.Muted {
			muted++
		}
		if r.MutePermanent {
			permanent++
		}
	}
	p("Empfänger: %d übernommen (%d stumm, davon %d dauerhaft) aus %s", len(st.Recipients), muted, permanent, im.rr.source)
	for _, d := range im.rr.dropped {
		p("  weggelassen (--drop-recipient): %s", d)
	}
	for _, n := range im.rr.newTokens {
		p("  neues Stumm-Token (hatte keins – es gab keinen Link, der brechen könnte): %s", n)
	}

	p("Listen-Version: %d (Liste %d, Sicherung %d, Hochwassermarke %d, Box %d – das Größte plus eins: die Box holt die Liste einmal neu)",
		im.state.KeysVersion, im.rr.listVersion, im.bakVersion, im.hwVersion, im.boxVersion)
	p("Nächste Empfänger-id: %d (Liste %d, Sicherung %d, Hochwassermarke %d, höchste id %d)",
		im.state.NextID, im.rr.listNextID, max(im.bakNext, im.bakMaxID+1), im.hwNext, max(im.rr.maxID, im.bakMaxID))
	cmd := "kein laufender Befehl"
	if c := st.Commands.Current; c != nil {
		cmd = fmt.Sprintf("laufender Befehl %d (%s, %s)", c.ID, c.Type, c.State)
	}
	p("Befehle: nächste Nummer %d (Stand %d, Verlauf bis %d), %s, %d gemerkte Typen",
		im.state.Commands.NextID, im.cmdState, im.cmdHist, cmd, len(st.Commands.RecentTypes))
	if res.Rewound {
		p("Rücksprung (--force, erneute Übernahme): Listen-Version, id-Zähler und Befehlsnummer +1000 über dem bisherigen Zustand (%d/%d/%d) → %d/%d/%d",
			res.Before.KeysVersion, res.Before.NextID, res.Before.CommandID, res.After.KeysVersion, res.After.NextID, res.After.CommandID)
		if c := res.Cancelled; c != nil {
			p("  offener Befehl %d (%s) abgebrochen", c.ID, c.Type)
		}
		if len(res.Kept) > 0 {
			p("  bisheriger Verlauf aufgehoben als: %s", strings.Join(res.Kept, ", "))
		}
		p("  bisherige state.json ist jetzt state.prev.json; sessions.json entfernt. Der nächste Start meldet den Rücksprung.")
	}
	if d := st.Demo; d.Enabled {
		if r := st.Find(d.KeyID); r != nil {
			p("Demo-Modus: an (%s)", short(r.ID, r.Label))
		}
	} else {
		p("Demo-Modus: aus")
	}
	if s := st.Settings.MuteMaxSeconds; s != 0 {
		p("Einstellungen: automatisch wieder laut nach %d s", s)
	} else {
		p("Einstellungen: automatisch wieder laut nach dem Wert der Konfiguration")
	}
	n := len(st.Notify.Global)
	for _, row := range st.Notify.Types {
		n += len(row)
	}
	p("Meldungen an den Admin: %d gespeicherte Werte übernommen", n)
	rt := im.runtime
	if rt.Box != nil {
		via := ""
		if rt.Box.ViaBridge == "1" {
			via = ", über die Brücke"
		}
		p("Letzter Status der Box: %s, gesehen %s%s", rt.Box.Fields.Get("device_id"), at(rt.Box.SeenAt), via)
	} else {
		p("Letzter Status der Box: keiner")
	}
	p("Gesehene Alarme: %d Boards; gesehene Boards: %d", len(rt.AlarmsSeen), len(rt.Devices))
	if rt.Watcher != nil {
		p("Außen-Wächter: zuletzt gesehen %s", at(rt.Watcher.SeenAt))
	} else {
		p("Außen-Wächter: nie gesehen")
	}
	p("Merker des Wächters: %d übernommen", im.watchN)
	p("Lebenszeichen des Servers: bewusst nicht gesetzt – der erste Start zählt als nach einer Auszeit, die Stille von Box und Außen-Wächter zählt erst ab ihm")
	hist := fmt.Sprintf("commands.log.1 %d, commands.log %d Einträge übernommen", len(im.hist1.entries), len(im.hist.entries))
	if broken := im.hist1.broken + im.hist.broken; broken > 0 {
		word := "Zeilen"
		if broken == 1 {
			word = "Zeile"
		}
		hist += fmt.Sprintf("; %d kaputte %s übersprungen", broken, word)
	}
	p("Verlauf: %s", hist)
	p("Nicht übernommen (wie vorgesehen): Sitzungen (alle melden sich einmal neu an), Bremsen, log_cache, Sperrdateien, .bak")
	if len(im.notes) > 0 {
		p("Angepasst:")
		for _, n := range im.notes {
			p("  - %s", n)
		}
	}
	old := len(trimmedKeys(im.pc.oldAlarm))
	p("Konfiguration: bark_keys_alarm = die %d Keys der Empfängerliste (vorher %d Einträge); data_dir und health_check_url entfallen; state_dir = der befüllte Ordner (%s); listen, control_socket: Standard",
		len(cfg.BarkKeysAlarm), old, cfg.StateDir)
	for _, warn := range cfg.Warnings() {
		p("  Hinweis: %s", warn)
	}
	if _, until, active := cfg.SendGuard(o.Now); active {
		p("Probe-Sperre bis %s (%s), nur für bark_key_status", until.In(loc).Format("2006-01-02 15:04"), cfg.Timezone)
	}
	if scrubLine != "" {
		p("%s", scrubLine)
	}
	p("Zustand lesbar: %d Empfänger, Listen-Version %d.", len(st.Recipients), st.KeysVersion)
}

// Preflight liest nur und nennt, was ein Umschalten verbietet (Spec §12.5):
// Demo-Modus an; ein Befehl wartet oder ist ausgeliefert und nicht
// quittiert; die Box meldet alarm_pending=1; eine Stummschaltung ist
// überfällig; ein Passwort-Hash über den Obergrenzen; bark_key_status fehlt
// (die Probe-Sperre braucht ihn); alles, woran die Übernahme selbst
// abbräche. Dazu die geltende Offline-Schwelle: So lange nach dem Start von
// fw-alarm muss der Halt der Brücke spätestens aufgehoben sein. true = etwas
// verbietet. Die Ausgabe geht wie bei Run gefiltert nach out.
func Preflight(o Options, out io.Writer) (bool, error) {
	out = textde.LineWriter(out)
	o = defaults(o)
	var bad, hints []string
	now := o.Now
	cfg, err := defaultConfig(now)
	if err != nil {
		return false, err
	}
	st := model.NewState()
	pc, _, cerr := readConfigJSON(o.ConfigJSON, o.DropConfigKeys, now)
	var ref *RefusalError
	switch {
	case errors.As(cerr, &ref):
		for _, p := range ref.Problems {
			bad = append(bad, "Konfiguration: "+p)
		}
	case cerr != nil:
		return false, cerr
	default:
		cfg = pc.cfg
		for _, k := range []struct{ key, hash string }{
			{"dashboard_password_hash", cfg.DashboardPasswordHash},
			{"dashboard_readonly_password_hash", cfg.DashboardReadonlyPasswordHash},
		} {
			if config.PasswordHashTooExpensive(k.hash) {
				bad = append(bad, k.key+" ist teurer als erlaubt (bcrypt höchstens Kosten 13, Argon2id höchstens 64 MiB/4 Durchläufe) – damit gelänge keine Anmeldung; neuen Hash mit fw-alarm hash-password erzeugen und in config.php eintragen")
			}
		}
		if !model.ValidKey(pc.statusKey) {
			bad = append(bad, "bark_key_status fehlt oder ist kein gültiger Bark-Key – die Probe-Sperre beim Umschalten braucht ihn")
		}
		hints = cfg.Warnings()
		im, err := collect(o)
		switch {
		case errors.As(err, &ref):
			for _, p := range ref.Problems {
				bad = append(bad, "Übernahme unmöglich: "+p)
			}
			// Für die Offline-Schwelle genügen die Meldungs-Einstellungen.
			st.Notify, _ = readNotify(o.DataDir, cfg, nil)
		case err != nil:
			return false, err
		default:
			st = im.state
			if d := st.Demo; d.Enabled {
				bad = append(bad, fmt.Sprintf("Demo-Modus ist an (%s) – erst im Dashboard ausschalten und die Übernahme durch die Box abwarten", short(d.KeyID, d.Label)))
			}
			if c := st.Commands.Current; c != nil {
				switch c.State {
				case model.CommandPending:
					bad = append(bad, fmt.Sprintf("Befehl %d (%s) wartet auf die Box – abbrechen oder abwarten", c.ID, c.Type))
				case model.CommandDelivered:
					bad = append(bad, fmt.Sprintf("Befehl %d (%s) ist ausgeliefert und nicht quittiert – die Quittung der Box abwarten", c.ID, c.Type))
				}
			}
			if b := im.runtime.Box; b != nil && b.Fields.Get("alarm_pending") == "1" {
				bad = append(bad, "Die Box meldet einen laufenden Alarm (alarm_pending=1) – erst die Zustellung abwarten")
			}
			muteMax := st.MuteMax(cfg.MuteMaxSeconds)
			for _, r := range st.Recipients {
				if r.Muted && model.MuteIsStale(r, now, muteMax) {
					bad = append(bad, fmt.Sprintf("Stummschaltung überfällig: %s (im Dashboard „Evtl. stumm“) – erst die Rückschaltung abwarten oder laut schalten", short(r.ID, r.Label)))
				}
			}
		}
	}
	threshold := max(cfg.OfflineAfterSeconds, notify.Resolve(cfg, st).Types[notify.KindBoxOffline].Int("offline_after_s"))

	fmt.Fprintf(out, "Vorab-Prüfung der PHP-Daten (%s, nur gelesen):\n", o.DataDir)
	for _, b := range bad {
		fmt.Fprintf(out, "VERBIETET: %s\n", textde.OneLine(b))
	}
	for _, h := range hints {
		fmt.Fprintf(out, "Hinweis: %s\n", textde.OneLine(h))
	}
	fmt.Fprintf(out, "Offline-Schwelle: %d s (%s) – den Halt der Brücke spätestens %s nach dem Start von fw-alarm aufheben (sonst meldet der Server „Box OFFLINE“).\n",
		threshold, durationText(threshold), durationText(threshold))
	if len(bad) > 0 {
		fmt.Fprintf(out, "Ergebnis: Umschalten NICHT möglich (%d Punkte).\n", len(bad))
		return true, nil
	}
	fmt.Fprintln(out, "Ergebnis: nichts spricht gegen das Umschalten.")
	return false, nil
}

func durationText(s int) string {
	if s%60 == 0 {
		return fmt.Sprintf("%d min", s/60)
	}
	return fmt.Sprintf("%d min %d s", s/60, s%60)
}

const usage = `Aufruf:
  fw-alarm import-php --data <alter Datenordner> --config-json <config.php als JSON>
                      --out-state <neuer Datenordner> --out-config <neue config.toml>
                      [--force] [--drop-recipient <id>|@<Stelle>]… [--drop-config-key <Name>]…
                      [--send-guard-minutes <1–180>] [--scrub-keys]
  fw-alarm import-php --preflight --data <alter Datenordner> --config-json <Datei>

Einmalige Übernahme der PHP-Daten. Liest den alten Ordner nur; bricht ab,
ohne etwas zu schreiben, wenn sich ein Empfänger nicht eins zu eins
übernehmen lässt. --preflight nennt nur, was ein Umschalten verbietet
(Rückgabe 1), und die Offline-Schwelle.
`

// Main ist fw-alarm import-php: Rückgabe 0 = übernommen bzw. nichts
// verbietet; 1 = Abbruch bzw. etwas verbietet; 2 = Aufruffehler. Auch
// stderr ist gefiltert: Abbruch-Meldungen nennen Namen aus den alten Dateien.
func Main(args []string, env Env, stdout, stderr io.Writer) int {
	stderr = textde.LineWriter(stderr)
	fs := flag.NewFlagSet("import-php", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	var o Options
	fs.StringVar(&o.DataDir, "data", "", "alter Datenordner")
	fs.StringVar(&o.ConfigJSON, "config-json", "", "config.php als JSON")
	fs.StringVar(&o.OutState, "out-state", "", "neuer Datenordner")
	fs.StringVar(&o.OutConfig, "out-config", "", "neue config.toml")
	fs.BoolVar(&o.Force, "force", false, "vorhandenen Zustand ersetzen")
	fs.Func("drop-recipient", "Empfänger weglassen (id oder @Stelle)", func(s string) error {
		o.DropRecipients = append(o.DropRecipients, s)
		return nil
	})
	fs.Func("drop-config-key", "unbekannten Schlüssel weglassen", func(s string) error {
		o.DropConfigKeys = append(o.DropConfigKeys, s)
		return nil
	})
	fs.IntVar(&o.SendGuardMinutes, "send-guard-minutes", 0, "Probe-Sperre in Minuten (1–180)")
	fs.BoolVar(&o.ScrubKeys, "scrub-keys", false, "Bark-Keys durch erfundene ersetzen")
	preflight := fs.Bool("preflight", false, "nur prüfen")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "Unerwartete Angabe: %s\n%s", fs.Arg(0), usage)
		return 2
	}
	guardSet := false
	fs.Visit(func(f *flag.Flag) { guardSet = guardSet || f.Name == "send-guard-minutes" })
	if guardSet && (o.SendGuardMinutes < 1 || o.SendGuardMinutes > 180) {
		fmt.Fprintf(stderr, "--send-guard-minutes: 1 bis 180\n%s", usage)
		return 2
	}
	missing := o.DataDir == "" || o.ConfigJSON == ""
	if !*preflight {
		missing = missing || o.OutState == "" || o.OutConfig == ""
	}
	if missing {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if env.Now != nil {
		o.Now = env.Now()
	}
	o.CheckTarget = env.CheckTarget
	o.Log = slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if *preflight {
		forbidden, err := Preflight(o, stdout)
		if err != nil {
			fmt.Fprintf(stderr, "Fehler: %s\n", errorText(err))
			return 1
		}
		if forbidden {
			return 1
		}
		return 0
	}
	if err := Run(o, stdout); err != nil {
		fmt.Fprintf(stderr, "Fehler: %s\n", errorText(err))
		return 1
	}
	return 0
}

// errorText: die Fehlermeldung fürs Terminal. Nur eine RefusalError ist
// mehrzeilig (ihre Punkte filtert sie selbst); jede andere geht ganz durch
// OneLine – auch sie kann Texte aus den alten Dateien enthalten.
func errorText(err error) string {
	var re *RefusalError
	if errors.As(err, &re) && re.Error() == err.Error() {
		return re.Error()
	}
	return textde.OneLine(err.Error())
}
