package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"fwalarm/internal/fsutil"
	"fwalarm/internal/model"
)

// passkeys.json (Passkey-Spec §8.1): die Passkeys beider Konten in einer
// eigenen Datei mit eigenem Schreiber neben state.json. Feste Änderungen
// laufen wie bei state.json – erst sichern, dann gelten –, aber über einen
// eigenen Platz (pkSlot): Ein hängendes Sichern der einen Datei hält keine
// Änderung an der anderen auf. Eine Vorfassung gibt es nicht – eine kaputte
// Datei schaltet Passkeys ab, sie verliert keine Alarme.

// ErrPasskeysOff: passkeys.json war beim Start nicht lesbar, kaputt oder
// neuer als dieses Programm – Passkeys sind für diesen Lauf aus, die Datei
// bleibt unberührt.
var ErrPasskeysOff = errors.New("passkeys.json nicht lesbar – Passkeys für diesen Lauf aus")

// Passkeys liefert die Passkeys – Schnappschuss, nie nil, unveränderlich
// (wer ändern will: UpdatePasskeys). false: passkeys.json war beim Start
// nicht lesbar, kaputt oder neuer – Passkeys sind für diesen Lauf aus, das
// Dokument ist dann leer. Auch im Notbetrieb gelesen (Anmelden geht).
func (s *Store) Passkeys() (*model.Passkeys, bool) {
	return s.passkeys.Load(), !s.passkeysOff
}

// UpdatePasskeys ändert passkeys.json – wie UpdateThen, mit eigenem
// Schreiber:
//
//  1. Auf den Platz des Schreibers von passkeys.json warten; endet ctx
//     vorher: ErrDropped, fn läuft nie.
//  2. Kopie des Schnappschusses, fn(Entwurf) – ein Fehler von fn kommt
//     unverändert zurück, nichts wird gesichert; ein Laufzeitfehler in fn
//     (ein Fehler im Programm, etwa aus EnsureHandle) steht im Journal und
//     ist ErrInvalid –, dann Validate (verletzt: ErrInvalid).
//  3. Sichern in einer eigenen Goroutine (passkeys.json.tmp, fsync,
//     Zurücklesen und Vergleichen, Umbenennen, fsync des Ordners), dann den
//     Zeiger umsetzen, den Platz freigeben und after(geltender Stand) GENAU
//     EINMAL rufen – auch, wenn das Sichern erst nach der Frist landet (der
//     Aufrufer bekam dann ErrLate). Gescheitert: ErrStorage, nichts gilt.
//
// Im Notbetrieb ErrEmergency (nichts Festes wird geschrieben), bei
// abgeschalteten Passkeys ErrPasskeysOff, nach Close ErrDropped – fn und
// after laufen dann nie. Hält nie slot (den Schreiber von state.json) oder
// hist.mu. after unterliegt denselben Regeln wie bei UpdateThen (sofort
// zurückkehren, längere Arbeit an Core.Bg); Verlaufseinträge gehen dort
// über Store.Log (Spec §8.1: keine eigene outbox).
func (s *Store) UpdatePasskeys(ctx context.Context, fn func(d *model.Passkeys) error, after func(p *model.Passkeys)) error {
	if s.emergency {
		return ErrEmergency
	}
	if s.passkeysOff {
		return ErrPasskeysOff
	}
	if err := s.enter(ctx, s.pkSlot); err != nil {
		return err
	}
	held := true
	defer func() {
		if held {
			<-s.pkSlot
		}
	}()

	d := s.passkeys.Load().Clone()
	if err := s.passkeysChange(fn, d); err != nil {
		return err
	}
	if err := d.Validate(); err != nil {
		s.log.Error("Änderung der Passkeys verletzt eine Regel – nichts gesichert (Fehler im Programm)", "regel", err.Error())
		return &invalidError{rule: err}
	}

	done := make(chan error, 1)
	if !s.spawn("Sichern der Passkeys", func() { s.savePasskeysThen(d, done, after) }) {
		return fmt.Errorf("%w: Ablage geschlossen", ErrDropped)
	}
	held = false // gibt jetzt savePasskeysThen frei
	return awaitSave(ctx, done)
}

// passkeysChange ruft fn auf dem Entwurf; ein Laufzeitfehler darin wird
// abgefangen (ohne Daten ins Journal) und lehnt die Änderung ab.
func (s *Store) passkeysChange(fn func(d *model.Passkeys) error, d *model.Passkeys) (err error) {
	defer func() {
		if r := recover(); r != nil {
			s.logPanic("Änderung der Passkeys", r)
			err = &invalidError{rule: errors.New("Laufzeitfehler in der Änderung der Passkeys (im Journal)")}
		}
	}()
	return fn(d)
}

// savePasskeysThen sichert den Entwurf und setzt danach den Zeiger auf das
// Gelesene um; Ablauf, Freigabe von pkSlot und after: saveThen. Ein
// Laufzeitfehler beim Sichern meldet passkeys.json wie bei state.json als
// nicht gesichert (SaveHealth, Selbsttest „save“); Resave holt es nach.
func (s *Store) savePasskeysThen(draft *model.Passkeys, done chan<- error, after func(p *model.Passkeys)) {
	var doc *model.Passkeys
	save := func() error {
		var err error
		if doc, err = s.savePasskeys(draft); err != nil {
			s.log.Error("passkeys.json nicht gesichert – die Änderung gilt nicht", "err", err)
			return fmt.Errorf("%w: %w", ErrStorage, err)
		}
		s.passkeys.Store(doc)
		return nil
	}
	var then func()
	if after != nil {
		then = func() { after(doc) }
	}
	s.saveThen("Sichern der Passkeys", s.pkSlot, save, func() { s.saved.passkeys.Store(false) }, done, then)
}

// savePasskeys schreibt passkeys.json (writeDoc) und liefert das Dokument,
// wie es der strenge Leser aus dem Geschriebenen liest – das gilt danach.
// Scheitert nur das Sichern des Ordners (fsync), steht die neue Datei schon
// da: Die Änderung gilt (Speicher und Platte gleich), das Journal warnt –
// wie bei state.json meldet SaveHealth sie als nicht gesichert (Passkeys
// false, der Selbsttest sagt "save"), und Resave über den Prüf-Lauf sichert
// sie samt Ordner wieder; sonst käme ein gelöschter Passkey nach einem
// Absturz vielleicht zurück. Ein gescheitertes Sichern meldet SaveHealth
// ebenso (nichts gilt).
func (s *Store) savePasskeys(p *model.Passkeys) (*model.Passkeys, error) {
	data, doc, err := canonicalDoc(p, model.DecodePasskeys)
	if err == nil {
		err = s.writeDoc(filePasskeys, data, rereadPasskeys)
	}
	if errors.Is(err, fsutil.ErrDirNotSynced) {
		s.log.Warn("passkeys.json gesichert, der Datenordner aber nicht (fsync) – die Änderung gilt, das nächste Sichern holt es nach", "err", err)
		s.saved.passkeys.Store(false)
		return doc, nil
	}
	s.saved.passkeys.Store(err == nil)
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// openPasskeys liest passkeys.json beim Start – auch im Notbetrieb (Anmelden
// mit Passkey geht aus dem Speicher). Fehlt sie: keine Passkeys. Nicht
// lesbar, kaputt oder neueres Schema: Die Datei bleibt unberührt (weder
// beiseitegelegt noch neu geschrieben – für die Fehlersuche, und ein
// Lesefehler sagt nichts über den Inhalt), Passkeys sind für diesen Lauf aus
// (StartInfo.PasskeysOff samt Grund), eine Zeile im Journal. Heraus: Datei
// aus einer Sicherung zurückspielen oder löschen, dann neu starten.
func (s *Store) openPasskeys(info *StartInfo) {
	s.passkeys.Store(model.NewPasskeys())
	if !s.emergency {
		s.dropTmp(s.path(filePasskeys + tmpSuffix)) // Rest eines Sicherns
	}
	raw, err := s.fsys.ReadFile(s.path(filePasskeys))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var cause string
	if err != nil {
		cause = "passkeys.json nicht lesbar (" + err.Error() + ")"
	} else {
		doc, from, _, newer, derr := decodeDoc(raw, model.DecodePasskeys, passkeysMigrations, model.PasskeysSchema)
		switch {
		case derr == nil:
			s.passkeys.Store(doc)
			return
		case newer:
			cause = fmt.Sprintf("passkeys.json hat ein neueres Schema (%d) als dieses Programm", from)
		default:
			cause = "passkeys.json kaputt (" + derr.Error() + ")"
		}
	}
	s.passkeysOff = true
	info.PasskeysOff, info.PasskeysCause = true, cause
	s.log.Error(cause+" – Passkeys für diesen Lauf aus, die Datei bleibt unberührt; Anmelden mit Passwort geht",
		"heraus", "passkeys.json aus einer Sicherung zurückspielen oder löschen, dann neu starten")
}

// passkeysIdle wartet, bis kein Sichern von passkeys.json mehr läuft (auch
// keins nach seiner Frist) – für Flush und so für Close.
func (s *Store) passkeysIdle(ctx context.Context) error {
	if s.emergency || s.passkeysOff {
		return nil
	}
	if err := s.enter(ctx, s.pkSlot); err != nil {
		return err
	}
	<-s.pkSlot
	return nil
}

// CheckPasskeys liest passkeys.json aus dir streng (fw-alarm check-state
// --list, auch neben dem laufenden Server): Fehlt sie, ein leeres Dokument.
// Nicht lesbar, kaputt oder neueres Schema: ein Fehler – wie beim Start
// wären Passkeys dann aus. Schreibt nichts, nimmt keine Sperre.
func CheckPasskeys(dir string, fsys FS) (*model.Passkeys, error) {
	raw, err := fsys.ReadFile(filepath.Join(dir, filePasskeys))
	if errors.Is(err, fs.ErrNotExist) {
		return model.NewPasskeys(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("passkeys.json nicht lesbar: %w", err)
	}
	doc, from, _, newer, err := decodeDoc(raw, model.DecodePasskeys, passkeysMigrations, model.PasskeysSchema)
	switch {
	case newer:
		return nil, fmt.Errorf("passkeys.json hat ein neueres Schema (%d) als dieses Programm", from)
	case err != nil:
		return nil, fmt.Errorf("passkeys.json nicht lesbar: %w", err)
	}
	return doc, nil
}
