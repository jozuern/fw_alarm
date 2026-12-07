package store_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/store/storetest"
)

// b64 sind n Bytes c als base64url – erfundene Credentials, Schlüssel und
// Handles der Tests.
func b64(n int, c byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{c}, n))
}

// passkey: ein gültiger Passkey Nummer nr des Kontos role (erfundene Werte).
func passkey(nr int, role string) model.Passkey {
	return model.Passkey{
		ID: fmt.Sprintf("%016x", nr), Role: role, User: role, Label: fmt.Sprintf("Gerät %d", nr),
		CredentialID: b64(16, byte('a'+nr)), Alg: -7, PublicKey: b64(91, 'k'), SignCount: 1,
		AuthStamp: "stamp-" + role, CreatedAt: t0.Unix() - 86400,
		AttestationObject: b64(40, 'o'), ClientDataJSON: b64(30, 'c'),
	}
}

// passkeysDoc: ein gültiges passkeys.json mit den Passkeys nrs des Admins.
func passkeysDoc(nrs ...int) *model.Passkeys {
	p := model.NewPasskeys()
	p.Accounts["admin"] = model.PasskeyAccount{Handle: b64(32, 'H')}
	for _, nr := range nrs {
		p.Entries = append(p.Entries, passkey(nr, "admin"))
	}
	return p
}

// addPasskey: eine Änderung, die Passkey nr des Admins anlegt (samt Handle).
func addPasskey(nr int) func(d *model.Passkeys) error {
	return func(d *model.Passkeys) error {
		d.EnsureHandle("admin", bytes.Repeat([]byte{'H'}, 32))
		return d.Add(passkey(nr, "admin"))
	}
}

// passkeysIn liest passkeys.json der FaultFS streng; nil = fehlt oder nicht
// lesbar.
func passkeysIn(f *storetest.FaultFS) *model.Passkeys {
	b, ok := f.Get(at("passkeys.json"))
	if !ok {
		return nil
	}
	p, err := model.DecodePasskeys(b)
	if err != nil {
		return nil
	}
	return p
}

// hasPasskey: steht der Passkey mit der id im Dokument?
func hasPasskey(p *model.Passkeys, nr int) bool {
	if p == nil {
		return false
	}
	_, ok := p.ByID(fmt.Sprintf("%016x", nr))
	return ok
}

// updatePasskeys: UpdatePasskeys mit 10 s Frist, ohne after.
func updatePasskeys(t testing.TB, s *store.Store, fn func(d *model.Passkeys) error) error {
	t.Helper()
	return s.UpdatePasskeys(bounded(t), fn, nil)
}

// openJournal öffnet wie open, schreibt das Journal mit und liefert auch
// StartInfo.
func openJournal(t testing.TB, f *storetest.FaultFS) (*store.Store, store.StartInfo, *journal) {
	t.Helper()
	j := &journal{}
	s, info, err := store.Open(dir, f, clockAt(), slog.New(slog.NewTextHandler(j, nil)))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { closeStore(t, s) })
	return s, info, j
}

// Fehlt passkeys.json, gibt es keine Passkeys (erster Start) – lesbar, leer.
// Nach einer Änderung liegt die Datei da, streng lesbar, und der
// Schnappschuss zeigt sie.
func TestPasskeysMissingFileIsEmpty(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	s, info := open(t, f)
	p, ok := s.Passkeys()
	if !ok || p == nil || len(p.Entries) != 0 || info.PasskeysOff || info.PasskeysCause != "" {
		t.Fatalf("Passkeys: %+v %v, StartInfo %+v", p, ok, info)
	}
	if _, ok := f.Get(at("passkeys.json")); ok {
		t.Error("passkeys.json schon beim Start geschrieben")
	}
	if err := updatePasskeys(t, s, addPasskey(1)); err != nil {
		t.Fatalf("UpdatePasskeys: %v", err)
	}
	if got := passkeysIn(f); !hasPasskey(got, 1) {
		t.Errorf("passkeys.json nach der Änderung: %+v", got)
	}
	if p, ok := s.Passkeys(); !ok || !hasPasskey(p, 1) {
		t.Errorf("Schnappschuss nach der Änderung: %+v %v", p, ok)
	}
	// Der Schnappschuss teilt nichts mit dem Entwurf: Eine spätere Änderung
	// lässt einen früher gelesenen Stand, wie er war.
	before, _ := s.Passkeys()
	if err := updatePasskeys(t, s, addPasskey(2)); err != nil {
		t.Fatal(err)
	}
	if len(before.Entries) != 1 {
		t.Errorf("früherer Schnappschuss geändert: %d Einträge", len(before.Entries))
	}

	// Der nächste Start liest sie wieder.
	closeStore(t, s)
	s2, _ := open(t, f)
	if p, ok := s2.Passkeys(); !ok || !hasPasskey(p, 1) || !hasPasskey(p, 2) {
		t.Errorf("nach dem Neustart: %+v %v", p, ok)
	}
}

// Nicht lesbar, kaputt oder neueres Schema: Die Datei bleibt Byte für Byte
// unberührt (nie beiseitegelegt, nie neu geschrieben), Passkeys sind für
// diesen Lauf aus (UpdatePasskeys: ErrPasskeysOff, fn läuft nie), eine
// Zeile im Journal, StartInfo nennt den Grund. Der Rest startet normal.
func TestPasskeysUnreadableStayUntouched(t *testing.T) {
	newer := strings.Replace(string(doc(t, passkeysDoc(1))), `"schema": 1`, `"schema": 2`, 1)
	cases := []struct {
		name, cause string
		data        []byte
		readErr     error
	}{
		{"kaputt", "passkeys.json kaputt", garbage, nil},
		{"neueres Schema", "passkeys.json hat ein neueres Schema (2)", []byte(newer), nil},
		{"Regel verletzt", "passkeys.json kaputt", []byte(strings.Replace(string(doc(t, passkeysDoc(1))), `"alg": -7`, `"alg": -8`, 1)), nil},
		{"Lesefehler", "passkeys.json nicht lesbar", doc(t, passkeysDoc(1)), eacces},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := storetest.New()
			plant(t, f, "state.json", sample(12))
			f.Put(at("passkeys.json"), c.data)
			if c.readErr != nil {
				f.FailOp(at("passkeys.json"), "ReadFile", c.readErr)
			}
			s, info, j := openJournal(t, f)
			if info.Mode != store.StartNormal || s.Emergency() {
				t.Fatalf("Start: %s", mode(info.Mode))
			}
			p, ok := s.Passkeys()
			if ok || p == nil || len(p.Entries) != 0 {
				t.Errorf("Passkeys: %+v %v", p, ok)
			}
			if !info.PasskeysOff || !strings.HasPrefix(info.PasskeysCause, c.cause) {
				t.Errorf("StartInfo: %v %q", info.PasskeysOff, info.PasskeysCause)
			}
			if j.count("Passkeys für diesen Lauf aus") != 1 {
				t.Errorf("Journal: %s", j.buf.String())
			}
			ran := false
			base := f.Calls()
			err := s.UpdatePasskeys(bounded(t), func(d *model.Passkeys) error { ran = true; return nil }, func(*model.Passkeys) { ran = true })
			if !errors.Is(err, store.ErrPasskeysOff) || ran {
				t.Errorf("UpdatePasskeys: %v, lief %v", err, ran)
			}
			update(t, s, addRecipient("Dora", nil)) // state.json geht weiter
			flush(t, s)
			closeStore(t, s)
			for _, call := range f.Log()[base:] {
				if call.Writes() && contains(call.Names, at("passkeys.json")) {
					t.Errorf("Schreibaufruf auf passkeys.json: %v", call)
				}
			}
			if b, _ := f.Get(at("passkeys.json")); !bytes.Equal(b, c.data) {
				t.Error("passkeys.json verändert")
			}
			for _, name := range f.Names() {
				if strings.Contains(name, "passkeys.") && name != at("passkeys.json") {
					t.Errorf("Datei neben passkeys.json: %s", name)
				}
			}
		})
	}
}

// Eigener Schreiber: Ein hängendes Sichern von passkeys.json hält keine
// Änderung an state.json auf – und umgekehrt.
func TestPasskeysOwnWriter(t *testing.T) {
	t.Run("passkeys.json hängt", func(t *testing.T) {
		f := storetest.New()
		s, _ := openFake(t, f)
		release := hang(t, f, at("passkeys.json.tmp"))
		base := f.Calls()
		errc := make(chan error, 1)
		go func() { errc <- s.UpdatePasskeys(context.Background(), addPasskey(1), nil) }()
		eventually(t, "Sichern hängt", func() bool { return calledSince(f, base, "WriteFileSync", at("passkeys.json.tmp")) })

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Update(ctx, addRecipient("Dora", nil)); err != nil {
			t.Fatalf("Update neben dem hängenden Sichern: %v", err)
		}
		if !hasLabel(stateIn(f, "state.json"), "Dora") {
			t.Error("state.json ohne die Änderung")
		}
		if p, _ := s.Passkeys(); hasPasskey(p, 1) {
			t.Fatal("das Sichern hängt nicht – die Probe prüft nichts")
		}
		release()
		if err := recv(t, errc); err != nil {
			t.Errorf("UpdatePasskeys nach dem Lösen: %v", err)
		}
	})

	t.Run("state.json hängt", func(t *testing.T) {
		f := storetest.New()
		s, _ := openFake(t, f)
		release := hang(t, f, at("state.json.tmp"))
		base := f.Calls()
		errc := make(chan error, 1)
		go func() { errc <- s.Update(context.Background(), addRecipient("Dora", nil)) }()
		eventually(t, "Sichern hängt", func() bool { return calledSince(f, base, "WriteFileSync", at("state.json.tmp")) })

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.UpdatePasskeys(ctx, addPasskey(1), nil); err != nil {
			t.Fatalf("UpdatePasskeys neben dem hängenden Sichern: %v", err)
		}
		if !hasPasskey(passkeysIn(f), 1) {
			t.Error("passkeys.json ohne die Änderung")
		}
		if hasLabel(s.State(), "Dora") {
			t.Fatal("das Sichern hängt nicht – die Probe prüft nichts")
		}
		release()
		if err := recv(t, errc); err != nil {
			t.Errorf("Update nach dem Lösen: %v", err)
		}
	})
}

// Fristen wie bei UpdateThen: Läuft die Frist während des Sicherns ab,
// ErrLate – landet das Sichern danach, gilt die Änderung (Zeiger umgesetzt)
// und after läuft genau einmal, mit dem geltenden Stand. Wer dahinter
// wartet, gibt an seiner Frist auf (ErrDropped, fn läuft nie); Flush (und so
// Close) wartet auf das hängende Sichern.
func TestPasskeysDeadlines(t *testing.T) {
	f := storetest.New()
	s, _ := openFake(t, f)
	release := hang(t, f, at("passkeys.json.tmp"))

	var calls atomic.Int32
	var seen atomic.Pointer[model.Passkeys]
	afterDone := make(chan struct{})
	after := func(p *model.Passkeys) {
		if calls.Add(1) == 1 {
			cur, _ := s.Passkeys()
			if cur == p && hasPasskey(p, 1) {
				seen.Store(p)
			}
			close(afterDone)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	base := f.Calls()
	errc := make(chan error, 1)
	go func() { errc <- s.UpdatePasskeys(ctx, addPasskey(1), after) }()
	eventually(t, "Sichern hängt", func() bool { return calledSince(f, base, "WriteFileSync", at("passkeys.json.tmp")) })
	cancel()
	if err := recv(t, errc); !errors.Is(err, store.ErrLate) {
		t.Fatalf("über die Frist: %v", err)
	}
	if p, _ := s.Passkeys(); hasPasskey(p, 1) || calls.Load() != 0 {
		t.Fatal("Änderung gilt oder after lief, bevor gesichert ist")
	}

	// Wer hinter dem hängenden Sichern wartet, gibt an seiner Frist auf.
	var ran atomic.Bool
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	probe := newQueueProbe(ctx2)
	errc2 := make(chan error, 1)
	go func() {
		errc2 <- s.UpdatePasskeys(probe, func(d *model.Passkeys) error { ran.Store(true); return addPasskey(2)(d) }, nil)
	}()
	select {
	case <-probe.waiting:
	case <-time.After(10 * time.Second):
		t.Fatal("die zweite Änderung wartet nicht mit ihrer Frist in der Schlange")
	}
	cancel2()
	if err := recv(t, errc2); !errors.Is(err, store.ErrDropped) || ran.Load() {
		t.Fatalf("wartende Änderung: %v, lief %v", err, ran.Load())
	}

	// Flush wartet auf das hängende Sichern: mit kurzer Frist scheitert es.
	short, cancel3 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel3()
	if err := s.Flush(short); err == nil {
		t.Error("Flush meldet fertig, während passkeys.json hängt")
	}

	release()
	select {
	case <-afterDone:
	case <-time.After(10 * time.Second):
		t.Fatal("after nach dem späten Sichern nie gerufen")
	}
	if seen.Load() == nil {
		t.Error("after sah die Änderung nicht als geltenden Stand")
	}
	flush(t, s)
	if calls.Load() != 1 || ran.Load() {
		t.Errorf("after %d-mal, verworfene Änderung lief %v", calls.Load(), ran.Load())
	}
	if p := passkeysIn(f); !hasPasskey(p, 1) || hasPasskey(p, 2) {
		t.Errorf("passkeys.json: %+v", p)
	}

	// Schon abgelaufen: verworfen, ohne zu laufen und ohne Dateizugriff.
	done, cancel4 := context.WithCancel(context.Background())
	cancel4()
	base = f.Calls()
	if err := s.UpdatePasskeys(done, func(d *model.Passkeys) error { ran.Store(true); return nil }, nil); !errors.Is(err, store.ErrDropped) || ran.Load() {
		t.Errorf("abgelaufene Frist: %v, lief %v", err, ran.Load())
	}
	if f.Calls() != base {
		t.Errorf("Aufrufe der Dateischicht: %v", f.Log()[base:])
	}
}

// Ein hängendes Sichern von passkeys.json hält beim Beenden nichts
// Wichtigeres auf: Flush sichert flüchtige Daten, Sitzungen, Verlauf und
// Not-Kopie, bevor es darauf wartet – auch wenn es dann an seiner Frist
// aufgibt.
func TestFlushPasskeysLast(t *testing.T) {
	f := storetest.New()
	s, _ := openFake(t, f)
	hang(t, f, at("passkeys.json.tmp"))
	ctx, cancel := context.WithCancel(context.Background())
	base := f.Calls()
	errc := make(chan error, 1)
	go func() { errc <- s.UpdatePasskeys(ctx, addPasskey(1), nil) }()
	eventually(t, "Sichern hängt", func() bool { return calledSince(f, base, "WriteFileSync", at("passkeys.json.tmp")) })
	cancel()
	if err := recv(t, errc); !errors.Is(err, store.ErrLate) {
		t.Fatalf("über die Frist: %v", err)
	}

	// runtime.json scheitert einmal nebenher – erst Flush versucht es neu.
	f.Fail(at("runtime.json.tmp"), errors.New("Platte voll"))
	base = f.Calls()
	s.UpdateRuntime(func(d *model.Runtime) { d.LifebeatAt = 77 })
	eventually(t, "runtime.json gescheitert", func() bool { return calledSince(f, base, "WriteFileSync", at("runtime.json.tmp")) })
	f.Fail(at("runtime.json.tmp"), nil)

	short, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel2()
	if err := s.Flush(short); err == nil {
		t.Error("Flush meldet fertig, während passkeys.json hängt")
	}
	if rt := runtimeIn(f); rt == nil || rt.LifebeatAt != 77 {
		t.Errorf("runtime.json hinter dem hängenden passkeys.json: %+v", rt)
	}
}

// Ein Fehler der Änderung kommt unverändert zurück, eine verletzte Regel
// ist ErrInvalid (ebenso ein Laufzeitfehler in fn, z.B. aus EnsureHandle),
// ein gescheitertes Sichern ErrStorage – nie wird gesichert, after läuft
// nie, der Schnappschuss bleibt.
func TestPasskeysRejectedChanges(t *testing.T) {
	f := storetest.New()
	s, j := openLogged(t, f)
	if err := updatePasskeys(t, s, addPasskey(1)); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Passkeys()
	var afterRan atomic.Bool
	after := func(*model.Passkeys) { afterRan.Store(true) }
	base := f.Calls()

	own := errors.New("abgelehnt")
	if err := s.UpdatePasskeys(bounded(t), func(d *model.Passkeys) error { d.Entries = nil; return own }, after); err != own {
		t.Errorf("Fehler der Änderung: %v", err)
	}
	broken := func(d *model.Passkeys) error { d.Entries[0].Alg = 1; return nil }
	err := s.UpdatePasskeys(bounded(t), broken, after)
	if !errors.Is(err, store.ErrInvalid) {
		t.Errorf("verletzte Regel: %v", err)
	}
	if rule, ok := store.InvalidRule(err); !ok || !strings.Contains(rule, "Algorithmus 1") {
		t.Errorf("InvalidRule: %q %v", rule, ok)
	}
	boom := func(d *model.Passkeys) error { d.EnsureHandle("readonly", nil); return nil }
	if err := s.UpdatePasskeys(bounded(t), boom, after); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Laufzeitfehler in der Änderung: %v", err)
	}
	if j.count("Laufzeitfehler") == 0 {
		t.Error("Laufzeitfehler nicht im Journal")
	}
	for _, c := range f.Log()[base:] {
		if c.Writes() {
			t.Errorf("Schreibaufruf: %v", c)
		}
	}

	f.Fail(at("passkeys.json.tmp"), errors.New("Platte voll"))
	if err := s.UpdatePasskeys(bounded(t), addPasskey(2), after); !errors.Is(err, store.ErrStorage) {
		t.Errorf("Sichern scheitert: %v", err)
	}
	if cur, _ := s.Passkeys(); cur != before || afterRan.Load() {
		t.Errorf("Schnappschuss geändert oder after lief: %v", afterRan.Load())
	}
	if p := passkeysIn(f); !hasPasskey(p, 1) || hasPasskey(p, 2) {
		t.Errorf("passkeys.json: %+v", p)
	}
	f.Heal()
	if err := updatePasskeys(t, s, addPasskey(2)); err != nil {
		t.Errorf("nach dem Heilen: %v", err)
	}
}

// Notbetrieb (state.json nicht lesbar): passkeys.json wird gelesen –
// Anmelden mit Passkey geht –, aber nichts wird geschrieben.
func TestPasskeysInEmergency(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	plant(t, f, "passkeys.json", passkeysDoc(1, 2))
	original, _ := f.Get(at("passkeys.json"))
	f.FailOp(at("state.json"), "ReadFile", eacces)
	s, info := open(t, f)
	if info.Mode != store.StartEmergency || info.PasskeysOff {
		t.Fatalf("Start: %s, Passkeys aus %v", mode(info.Mode), info.PasskeysOff)
	}
	p, ok := s.Passkeys()
	if !ok || !hasPasskey(p, 1) || !hasPasskey(p, 2) {
		t.Errorf("Passkeys im Notbetrieb: %+v %v", p, ok)
	}
	ran := false
	if err := s.UpdatePasskeys(bounded(t), func(d *model.Passkeys) error { ran = true; return nil }, nil); !errors.Is(err, store.ErrEmergency) || ran {
		t.Errorf("UpdatePasskeys im Notbetrieb: %v, lief %v", err, ran)
	}
	closeStore(t, s)
	if b, _ := f.Get(at("passkeys.json")); !bytes.Equal(b, original) {
		t.Error("passkeys.json verändert")
	}
}

// passkeys.json ist eine Spur früherer Nutzung: allein in einem sonst
// leeren Ordner kein Neuanfang, sondern Notbetrieb mit Grund.
func TestPasskeysAloneIsTrace(t *testing.T) {
	f := storetest.New()
	plant(t, f, "passkeys.json", passkeysDoc(1))
	s, info := open(t, f)
	if info.Mode != store.StartEmergency || !s.Emergency() || !strings.Contains(info.EmergencyCause, "passkeys.json") {
		t.Errorf("Start: %s, %q", mode(info.Mode), info.EmergencyCause)
	}
	if _, ok := f.Get(at("state.json")); ok {
		t.Error("state.json angelegt")
	}
}

// fw-alarm state-bump ändert an passkeys.json nichts (Spec §8.4).
func TestBumpLeavesPasskeys(t *testing.T) {
	f := storetest.New()
	plant(t, f, "state.json", sample(12))
	plant(t, f, "passkeys.json", passkeysDoc(1))
	original, _ := f.Get(at("passkeys.json"))
	base := f.Calls()
	if _, err := store.Bump(dir, f, clockAt(), quiet()); err != nil {
		t.Fatalf("Bump: %v", err)
	}
	for _, c := range f.Log()[base:] {
		if contains(c.Names, at("passkeys.json")) || contains(c.Names, at("passkeys.json.tmp")) {
			t.Errorf("Aufruf auf passkeys.json: %v", c)
		}
	}
	if b, _ := f.Get(at("passkeys.json")); !bytes.Equal(b, original) {
		t.Error("passkeys.json verändert")
	}
}

// Umbenannt, aber der Ordner ließ sich nicht sichern (fsync): Die Änderung
// an passkeys.json gilt (Speicher und Platte gleich) – wie bei state.json
// meldet SaveHealth sie aber als nicht gesichert (SelfTest "save"), und
// Resave sichert passkeys.json samt Ordner wieder; danach gesund. Ein
// gescheitertes Sichern ebenso (nichts gilt, Resave versucht es wieder).
func TestPasskeysDirSyncFailure(t *testing.T) {
	f := storetest.New()
	s, j := openLogged(t, f)
	if err := s.Flush(bounded(t)); err != nil {
		t.Fatal(err)
	}
	// Nur das Sichern von passkeys.json trifft der Fehler.
	f.FailOp(dir, "SyncDir", errors.New("fsync gescheitert"))
	if err := updatePasskeys(t, s, addPasskey(1)); err != nil {
		t.Fatalf("UpdatePasskeys: %v", err)
	}
	f.FailOp(dir, "SyncDir", nil)
	if h := s.SaveHealth(); !h.Durable || !h.Volatile || !h.Sessions || !h.History || !h.Rescue {
		t.Fatalf("andere Dateien betroffen: %+v", h)
	}
	if p, _ := s.Passkeys(); !hasPasskey(p, 1) || !hasPasskey(passkeysIn(f), 1) {
		t.Error("Änderung gilt nicht oder steht nicht in passkeys.json")
	}
	if s.SaveHealth().Passkeys {
		t.Error("SaveHealth meldet das ungesicherte Umbenennen nicht")
	}
	if st := s.SelfTest(); st.OK || st.Step != "save" {
		t.Errorf("Selbsttest: %+v, erwartet save", st)
	}
	if j.count("passkeys.json gesichert, der Datenordner aber nicht (fsync)") != 1 {
		t.Error("keine Warnung im Journal")
	}
	f.Heal()
	n := f.Calls()
	s.Resave(bounded(t))
	if !s.SaveHealth().Passkeys || !calledSince(f, n, "SyncDir", dir) || !calledSince(f, n, "WriteFileSync", at("passkeys.json.tmp")) {
		t.Error("Resave sichert passkeys.json und den Ordner nicht wieder")
	}
	if p, _ := s.Passkeys(); !hasPasskey(p, 1) || !hasPasskey(passkeysIn(f), 1) {
		t.Error("nach Resave fehlt der Passkey")
	}

	// Scheitert das Sichern ganz: nichts gilt, nicht gesichert gemeldet.
	f.Fail(at("passkeys.json.tmp"), errors.New("Platte voll"))
	if err := updatePasskeys(t, s, addPasskey(2)); !errors.Is(err, store.ErrStorage) {
		t.Fatalf("UpdatePasskeys: %v", err)
	}
	if s.SaveHealth().Passkeys {
		t.Error("gescheitertes Sichern nicht gemeldet")
	}
	f.Heal()
	s.Resave(bounded(t))
	if h := s.SaveHealth(); !h.Passkeys {
		t.Errorf("nach Resave: %+v", h)
	}
	if p, _ := s.Passkeys(); hasPasskey(p, 2) || !hasPasskey(p, 1) {
		t.Error("Resave hat die gescheiterte Änderung übernommen oder den Stand verloren")
	}
}

// Bei abgeschalteten Passkeys (passkeys.json nicht lesbar) und im Notbetrieb
// gibt es nichts nachzusichern: SaveHealth gesund, Resave fasst
// passkeys.json nicht an.
func TestPasskeysResaveLeavesOffAlone(t *testing.T) {
	f := storetest.New()
	f.Put(at("passkeys.json"), []byte("{kaputt"))
	s, _ := openLogged(t, f)
	if !s.SaveHealth().Passkeys {
		t.Error("abgeschaltete Passkeys als nicht gesichert gemeldet")
	}
	n := f.Calls()
	s.Resave(bounded(t))
	if calledSince(f, n, "WriteFileSync", at("passkeys.json.tmp")) {
		t.Error("Resave schreibt passkeys.json trotz abgeschalteter Passkeys")
	}
}

// Ein Laufzeitfehler beim Sichern von passkeys.json gilt wie bei state.json
// als gescheitertes Sichern: nichts gilt (ErrStorage), SaveHealth meldet
// passkeys.json als nicht gesichert, der Schreiber ist wieder frei, und
// Resave holt es nach.
func TestPasskeysSavePanicMarksUnsaved(t *testing.T) {
	f := storetest.New()
	s, _ := openLogged(t, f)
	if err := updatePasskeys(t, s, addPasskey(1)); err != nil {
		t.Fatalf("UpdatePasskeys: %v", err)
	}
	f.Mangle(at("passkeys.json.tmp"), func([]byte) []byte { panic("Platte explodiert") })
	if err := updatePasskeys(t, s, addPasskey(2)); !errors.Is(err, store.ErrStorage) {
		t.Fatalf("UpdatePasskeys mit Laufzeitfehler: %v", err)
	}
	f.Mangle(at("passkeys.json.tmp"), nil)
	if h := s.SaveHealth(); h.Passkeys || !h.Durable {
		t.Errorf("SaveHealth nach dem Laufzeitfehler: %+v", h)
	}
	if st := s.SelfTest(); st.OK || st.Step != "save" {
		t.Errorf("Selbsttest: %+v, erwartet save", st)
	}
	if p, _ := s.Passkeys(); hasPasskey(p, 2) || !hasPasskey(p, 1) {
		t.Error("die Änderung mit Laufzeitfehler gilt, oder der Stand ging verloren")
	}
	s.Resave(bounded(t))
	if !s.SaveHealth().Passkeys {
		t.Error("Resave holt das Sichern nicht nach")
	}
	if err := updatePasskeys(t, s, addPasskey(3)); err != nil {
		t.Errorf("Schreiber nach dem Laufzeitfehler nicht frei: %v", err)
	}
}
