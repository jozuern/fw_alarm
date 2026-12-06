package watch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
)

// Prüfstand der Abschnitte: der Prüfstand von helpers_test.go (FaultFS,
// gestellte Uhr, Bark-Attrappe auf 127.0.0.1) plus die Abschnitte von
// Checks. Keys sind erfunden.

// newChecked: ein Watcher mit allen Abschnitten (wie im Server).
func newChecked(t *testing.T) (*bench, *Watcher, *Checks) {
	t.Helper()
	b := newBench(t)
	w := New(b.c, t0)
	k := NewChecks()
	k.Register(w)
	return b, w, k
}

// full: ein voller Lauf; seine Zeile.
func (b *bench) full(w *Watcher) string {
	b.t.Helper()
	line, err := w.Full(context.Background())
	if err != nil {
		b.t.Fatalf("voller Lauf: %v", err)
	}
	return line
}

// msgsSince: Anfragen an die Bark-Attrappe ab Nummer mark.
func (b *bench) msgsSince(mark int) []barkMsg {
	b.barkMu.Lock()
	defer b.barkMu.Unlock()
	return append([]barkMsg(nil), b.barkMsgs[mark:]...)
}

// mark: die Nummer der nächsten Anfrage an die Attrappe.
func (b *bench) mark() int {
	b.barkMu.Lock()
	defer b.barkMu.Unlock()
	return len(b.barkMsgs)
}

// titles: die Titel der Anfragen ab mark.
func (b *bench) titles(mark int) []string {
	var out []string
	for _, m := range b.msgsSince(mark) {
		out = append(out, m.Fields["title"])
	}
	return out
}

// stampRE: der Zeitstempel vor jeder Meldung des Prüf-Laufs.
var stampRE = regexp.MustCompile(`^\[\d{2}\.\d{2}\.\d{4} \d{2}:\d{2}\] `)

// text: der Text einer Meldung hinter dem Zeitstempel.
func text(t *testing.T, m barkMsg) string {
	t.Helper()
	body := m.Fields["body"]
	if !stampRE.MatchString(body) {
		t.Fatalf("ohne Zeitstempel: %q", body)
	}
	return stampRE.ReplaceAllString(body, "")
}

// update ändert den festen Zustand.
func (b *bench) update(fn func(d *model.State)) {
	b.t.Helper()
	ctx, cancel := contextWithTimeout()
	defer cancel()
	if err := b.c.Store.Update(ctx, func(d *model.State) error { fn(d); return nil }); err != nil {
		b.t.Fatalf("Update: %v", err)
	}
}

// addRecipient legt einen Empfänger an; opt ändert ihn vorher. Liefert die id.
func (b *bench) addRecipient(label, key string, opt func(r *model.Recipient)) int {
	b.t.Helper()
	var id int
	b.update(func(d *model.State) {
		r := model.Recipient{ID: d.AllocateID(), Key: key, Label: label, MuteToken: model.NewMuteToken()}
		if opt != nil {
			opt(&r)
		}
		d.Recipients = append(d.Recipients, r)
		id = r.ID
	})
	return id
}

// mutedAgo: stumm seit d (permanent: dauerhaft).
func mutedAgo(now time.Time, d time.Duration, permanent bool) func(r *model.Recipient) {
	return func(r *model.Recipient) {
		r.Muted, r.MutedAt, r.MutePermanent = true, now.Add(-d).Unix(), permanent
	}
}

// demoOn: Demo-Modus auf den Empfänger id, eingeschaltet vor d.
func (b *bench) demoOn(id int, d time.Duration) {
	b.update(func(dd *model.State) {
		r := dd.Find(id)
		dd.Demo = model.Demo{Enabled: true, KeyID: id, Key: r.Key, Label: r.Label, ChangedAt: b.clk.Now().Add(-d).Unix(), By: "admin"}
	})
}

// setNotify speichert eine Einstellung unter "Meldungen an mich" (kind
// "global" = für alle).
func (b *bench) setNotify(kind, key, value string) {
	b.update(func(d *model.State) {
		if kind == "global" {
			if d.Notify.Global == nil {
				d.Notify.Global = map[string]string{}
			}
			d.Notify.Global[key] = value
			return
		}
		if d.Notify.Types == nil {
			d.Notify.Types = map[string]map[string]string{}
		}
		if d.Notify.Types[kind] == nil {
			d.Notify.Types[kind] = map[string]string{}
		}
		d.Notify.Types[kind][key] = value
	})
}

// boxSeen: Der letzte Status der Box kam vor ago (bridge: über die Brücke).
func (b *bench) boxSeen(ago time.Duration, bridge bool, fields ...model.Field) {
	via := "0"
	if bridge {
		via = "1"
	}
	f := append(model.Fields{{Name: "device_id", Value: "fw-box-1"}}, fields...)
	at := b.clk.Now().Add(-ago).Unix()
	b.runtime(func(d *model.Runtime) {
		d.Box = &model.BoxStatus{SeenAt: at, ViaBridge: via, RemoteAddr: "192.0.2.7", Fields: f}
	})
}

// watcherSeen: Der Außen-Wächter rief vor ago zuletzt an.
func (b *bench) watcherSeen(ago time.Duration) {
	at := b.clk.Now().Add(-ago).Unix()
	b.runtime(func(d *model.Runtime) { d.Watcher = &model.OutsideWatcher{SeenAt: at} })
}

// withWatcher: Der Außen-Wächter ist eingerichtet.
func (b *bench) withWatcher() {
	b.configure(func(c *config.Config) { c.WatcherTokenSHA256 = strings.Repeat("ab", 32) })
}

// events: Einträge des Verlaufs mit diesem Ereignis, neueste zuerst.
func (b *bench) events(event string) []model.Entry {
	return b.c.Store.History(100, func(e model.Entry) bool { return e.Str("event") == event })
}

// selftestPath: der Name der Probe-Datei des Selbsttests.
var selftestPath = filepath.Join(dir, "selftest.tmp")

// breakSelfTest: Der Selbsttest scheitert beim Schreiben.
func (b *bench) breakSelfTest() { b.fs.Fail(selftestPath, errors.New("Platte voll")) }

func (b *bench) repairSelfTest() { b.fs.Fail(selftestPath, nil) }

// golden: der Inhalt von testdata/name (einst aus PHP gewonnen, siehe dort).
func golden(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// goldenOf: wie golden, aber mit FW_WRITE_GOLDEN=1 schreibt es got nach
// testdata/name, wenn die Datei davon abweicht (Go ist dann die Vorgabe):
//
//	FW_WRITE_GOLDEN=1 go test ./internal/watch -run 'TestSectionOrderAndTokens|TestNoticeTexts'
//
// Eine gleiche Datei bleibt Byte für Byte, wie sie ist.
func goldenOf(t *testing.T, name, got string) string {
	t.Helper()
	want := golden(t, name)
	if want != got && os.Getenv("FW_WRITE_GOLDEN") == "1" {
		if err := os.WriteFile(filepath.Join("testdata", name), []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("testdata/%s neu geschrieben", name)
		return got
	}
	return want
}
