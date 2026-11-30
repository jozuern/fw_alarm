package watch

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

// "Dashboard DEFEKT" erst, wenn der Selbsttest in 2 VOLLEN Läufen in Folge
// scheitert (Minutentakte dazwischen zählen nicht), dann nicht bei jedem
// Lauf erneut; einmal "wieder OK"; Verlauf nas_web_failed/nas_web_recovered.
func TestDefektAfterTwoFullRuns(t *testing.T) {
	b, w, _ := newChecked(t)
	b.breakSelfTest()
	if got := b.full(w); got != "WEB_FAIL (1) Speichern scheitert (Schritt: write) | NO_DATA (noch nie ein Status-Push angekommen)" {
		t.Fatalf("Zeile %q", got)
	}
	for range 5 {
		b.clk.Advance(time.Minute)
		w.RunMinute(t.Context())
	}
	if b.barkReqs.Load() != 0 {
		t.Fatal("nach einem Fehlschlag gemeldet")
	}
	b.clk.Advance(10 * time.Minute)
	if got := b.full(w); !strings.HasPrefix(got, "WEB_FAIL_NOTIFIED | ") {
		t.Fatalf("Zeile %q", got)
	}
	failed := b.events(model.EvNasWebFailed)
	if len(failed) != 1 || failed[0].Str("detail") != "Speichern scheitert (Schritt: write)" {
		t.Fatalf("nas_web_failed: %v", failed)
	}
	b.clk.Advance(15 * time.Minute)
	if got := b.full(w); !strings.HasPrefix(got, "WEB_FAIL (3) ") {
		t.Fatalf("Zeile %q", got)
	}
	b.repairSelfTest()
	b.clk.Advance(15 * time.Minute)
	if got := b.full(w); !strings.HasPrefix(got, "WEB_RECOVERED | ") {
		t.Fatalf("Zeile %q", got)
	}
	msgs := b.msgsSince(0)
	if len(msgs) != 2 || msgs[0].Fields["title"] != "Dashboard DEFEKT" || msgs[1].Fields["title"] != "Dashboard wieder OK" {
		t.Fatalf("Meldungen %v", msgs)
	}
	if got := text(t, msgs[1]); got != "Der Datenordner ist wieder beschreibbar (Stoerung ca. 45 min)." {
		t.Errorf("wieder OK: %q", got)
	}
	if n := len(b.events(model.EvNasWebRecovered)); n != 1 {
		t.Errorf("%d Einträge nas_web_recovered", n)
	}
	if got := b.full(w); !strings.HasPrefix(got, "WEB_OK | ") {
		t.Fatalf("Zeile %q", got)
	}
	// Ein einzelner Fehlschlag danach zählt wieder von vorn.
	b.breakSelfTest()
	if got := b.full(w); !strings.HasPrefix(got, "WEB_FAIL (1) ") {
		t.Fatalf("Zeile %q", got)
	}
}

// Der feste Text von "Dashboard DEFEKT" (Plan, "Texts this plan fixes") mit
// dem gescheiterten Schritt; ASCII.
func TestDefektText(t *testing.T) {
	for _, tc := range []struct {
		step   string
		break_ func(b *bench)
	}{
		{"write", func(b *bench) { b.breakSelfTest() }},
		{"delete", func(b *bench) { b.fs.FailOp(selftestPath, "Remove", errors.New("nur lesbar")) }},
	} {
		t.Run(tc.step, func(t *testing.T) {
			b, w, _ := newChecked(t)
			tc.break_(b)
			b.full(w)
			b.full(w)
			msgs := b.msgsSince(0)
			if len(msgs) != 1 || msgs[0].Fields["title"] != "Dashboard DEFEKT" {
				t.Fatalf("Meldungen %v", msgs)
			}
			want := "Speichern scheitert (Schritt: " + tc.step + "). Weiter laufen: Alarm an alle, Status der Box, Anmeldung. " +
				"NICHT mehr: Aenderungen (Empfaenger, Stumm/Laut, Einstellungen) werden nicht gespeichert, " +
				"Befehle an die Box nicht ausgeliefert. Nachsehen: journalctl -u fw-alarm, Platz und Rechte von /var/lib/fw-alarm."
			got := text(t, msgs[0])
			if got != want {
				t.Errorf("Text\n got %q\nwant %q", got, want)
			}
			for i := range len(msgs[0].Fields["body"]) {
				if msgs[0].Fields["body"][i] >= 0x80 {
					t.Fatalf("kein ASCII an Stelle %d", i)
				}
			}
		})
	}
}

// Meldet der Selbsttest "save" (ein Sichern scheiterte), sichert der Lauf
// erst nach und testet noch einmal: Ein einzelner Fehlschlag sieht nicht
// stundenlang wie eine kaputte Platte aus. Scheitert es weiter, bleibt es
// beim Schritt "save".
func TestDefektResavesFirst(t *testing.T) {
	b, w, _ := newChecked(t)
	tmp := filepath.Join(dir, "state.json.tmp")
	b.fs.Fail(tmp, errors.New("Platte voll"))
	ctx, cancel := contextWithTimeout()
	err := b.c.Store.Update(ctx, func(d *model.State) error { d.Settings.MuteMaxSeconds = 7200; return nil })
	cancel()
	if !errors.Is(err, store.ErrStorage) {
		t.Fatalf("Update: %v", err)
	}
	if b.c.Store.SelfTest().Step != "save" {
		t.Fatal("Vorbedingung: der Selbsttest meldet save")
	}
	if got := b.full(w); !strings.HasPrefix(got, "WEB_FAIL (1) Speichern scheitert (Schritt: save) | ") {
		t.Fatalf("Zeile %q", got)
	}
	b.fs.Fail(tmp, nil)
	if got := b.full(w); !strings.HasPrefix(got, "WEB_OK | ") {
		t.Fatalf("nach dem Nachsichern: %q", got)
	}
	if !b.c.Store.SaveHealth().Durable {
		t.Error("nicht nachgesichert")
	}
	if wa := b.c.Store.Runtime().Watch; wa.WebFailCount != 0 {
		t.Errorf("web_fail_count %d", wa.WebFailCount)
	}
}

// Eine hängende Platte hält den Lauf nicht an: keine Antwort des
// Selbsttests in der Frist = Schritt "write". Solange der Test hängt, beginnt
// kein weiterer; seine späte Antwort bekommt der nächste Lauf.
func TestSelfTestHangingDisk(t *testing.T) {
	b, w, k := newChecked(t)
	k.selfTestWait = 50 * time.Millisecond
	release := b.fs.Hang(selftestPath)
	t.Cleanup(release)
	if got := b.full(w); !strings.HasPrefix(got, "WEB_FAIL (1) Speichern scheitert (Schritt: write) | ") {
		t.Fatalf("Zeile %q", got)
	}
	if got := b.full(w); !strings.HasPrefix(got, "WEB_FAIL_NOTIFIED | ") {
		t.Fatalf("Zeile %q", got)
	}
	release()
	if !b.group.Wait(10 * time.Second) {
		t.Fatal("der Selbsttest endet nicht")
	}
	writes := 0
	for _, c := range b.fs.Log() {
		if c.Op == "WriteFileSync" && len(c.Names) == 1 && c.Names[0] == selftestPath {
			writes++
		}
	}
	if writes != 1 {
		t.Errorf("%d Selbsttests gestartet, erwartet 1", writes)
	}
	k.selfTestWait = 10 * time.Second
	if got := b.full(w); !strings.HasPrefix(got, "WEB_RECOVERED | ") {
		t.Fatalf("Zeile %q", got)
	}
}

// Ein Laufzeitfehler im Selbsttest hängt nichts auf: Der Lauf bekommt sofort
// ein Ergebnis, das ihn nennt (Schritt "panic", nicht "write"), und der
// nächste Lauf beginnt einen neuen Test.
func TestSelfTestPanicDoesNotStick(t *testing.T) {
	b, w, k := newChecked(t)
	k.selfTestWait = 10 * time.Second
	b.fs.Mangle(selftestPath, func([]byte) []byte { panic("Platte kaputt") })
	start := time.Now()
	if got := b.full(w); !strings.HasPrefix(got, "WEB_FAIL (1) Speichern scheitert (Schritt: panic) | ") {
		t.Fatalf("Zeile %q", got)
	}
	b.fs.Mangle(selftestPath, nil)
	if got := b.full(w); !strings.HasPrefix(got, "WEB_OK | ") {
		t.Fatalf("Zeile nach der Reparatur %q", got)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("die Läufe warteten %v auf einen Selbsttest, der nie antwortet", d)
	}
}
