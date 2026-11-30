package watch

import (
	"context"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/model"
)

// Die erste "Box OFFLINE" über die Brücke wartet höchstens 3 min darauf,
// dass sich der Außen-Wächter beurteilen lässt (Spec §6.5). Schwelle ab
// Werk: 600 s. Die Texte sind die von PHP box_offline_notice_text für dieselbe
// Lage (testdata/offline-*.txt).
func TestFirstOfflineWaitsForWatcher(t *testing.T) {
	const never = -1
	cases := []struct {
		name       string
		bridge     bool
		configured bool
		watcherAgo int64 // s; never = nie gesehen
		past       int64 // s über der Schwelle
		sent       bool
		golden     string
	}{
		{"Außen-Wächter vor 300 s: sofort, es ist die Box", true, true, 300, 100, true, "offline-bridge-box.txt"},
		{"vor 450 s: noch nicht", true, true, 450, 100, false, ""},
		{"vor 450 s und 181 s über der Schwelle: neutral", true, true, 450, 181, true, "offline-bridge-waited.txt"},
		{"vor 600 s: sofort, das NAS", true, true, 600, 100, true, "offline-bridge-nas.txt"},
		{"nie gesehen: sofort, neutral", true, true, never, 100, true, "offline-bridge-neutral.txt"},
		{"nicht über die Brücke: sofort", false, true, 450, 100, true, "offline-direct.txt"},
		{"Außen-Wächter nicht eingerichtet: sofort", true, false, 450, 100, true, "offline-bridge-neutral.txt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, w, _ := newChecked(t)
			if tc.configured {
				b.withWatcher()
			}
			b.boxSeen(time.Duration(600+tc.past)*time.Second, tc.bridge)
			if tc.watcherAgo != never {
				b.watcherSeen(time.Duration(tc.watcherAgo) * time.Second)
			}
			line := b.full(w)
			msgs := b.msgsSince(0)
			if !tc.sent {
				if len(msgs) != 0 || !strings.Contains(line, waitToken) {
					t.Fatalf("gesendet oder falsche Zeile: %q %v", line, msgs)
				}
				if b.c.Store.Runtime().Watch.OfflineNotified || len(b.events(model.EvBoxOffline)) != 0 {
					t.Fatal("eine wartende Meldung gilt als gemeldet")
				}
				// 3 min nach der Schwelle geht sie in jedem Fall hinaus – im Minutentakt.
				b.clk.Advance(81 * time.Second)
				w.RunMinute(context.Background())
				msgs = b.msgsSince(0)
				if len(msgs) != 1 {
					t.Fatalf("nach 3 min: %d Meldungen", len(msgs))
				}
				if got, want := text(t, msgs[0]), golden(t, "offline-bridge-waited.txt"); got != want {
					t.Errorf("Text\n got %q\nwant %q", got, want)
				}
				return
			}
			if !strings.Contains(line, "NOTIFIED_OFFLINE") || len(msgs) != 1 || msgs[0].Fields["title"] != "Alarm-Box OFFLINE" {
				t.Fatalf("Zeile %q, Meldungen %v", line, msgs)
			}
			if got, want := text(t, msgs[0]), golden(t, tc.golden); got != want {
				t.Errorf("Text\n got %q\nwant %q", got, want)
			}
		})
	}
}

// Kein Text von "Box OFFLINE" gibt dem Server die Schuld – auch nicht,
// während der Selbsttest scheitert, und nicht in der Erinnerung (die
// Status-Pushs kommen auch bei kaputter Platte an).
func TestOfflineTextNeverBlamesServer(t *testing.T) {
	b, w, _ := newChecked(t)
	b.breakSelfTest()
	b.setNotify("box_offline", "repeat_hours", "1")
	b.boxSeen(700*time.Second, false)
	b.full(w)
	b.runtime(func(d *model.Runtime) { d.Watch.OfflineRemindedAt -= 3700 })
	b.full(w)
	var bodies []string
	for _, m := range b.msgsSince(0) {
		if strings.HasPrefix(m.Fields["title"], "Alarm-Box") {
			bodies = append(bodies, text(t, m))
		}
	}
	if len(bodies) != 2 {
		t.Fatalf("%d Meldungen über die Box", len(bodies))
	}
	for _, body := range bodies {
		if body != golden(t, "offline-direct.txt") || strings.Contains(body, "Server") {
			t.Errorf("Text %q", body)
		}
	}
}

// Die nummerierten Regeln (3), (4), (5) aus CLAUDE.md "Meldungen an den
// Admin" für "Box OFFLINE".
func TestOfflineRules(t *testing.T) {
	t.Run("(3) wieder online erst nach einem NEUEN Status", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.boxSeen(700*time.Second, false)
		b.full(w)
		b.setNotify("box_offline", "offline_after_s", "3600")
		if got := b.full(w); !strings.Contains(got, "STILL_OFFLINE (bereits gemeldet)") {
			t.Fatalf("Zeile %q", got)
		}
		if len(b.events(model.EvBoxRecovered)) != 0 {
			t.Fatal("wieder online ohne neuen Status")
		}
		b.boxSeen(0, false)
		if got := b.full(w); !strings.Contains(got, "NOTIFIED_RECOVERED") {
			t.Fatalf("Zeile %q", got)
		}
		if got := b.titles(0); strings.Join(got, "|") != "Alarm-Box OFFLINE|Alarm-Box wieder ONLINE" {
			t.Errorf("Meldungen %q", got)
		}
	})
	t.Run("(4) abgeschaltet fällig: nach dem Einschalten nachgeholt", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.setNotify("box_offline", "enabled", "0")
		b.boxSeen(700*time.Second, false)
		got := b.full(w)
		if !strings.Contains(got, "| NOTIFIED_OFFLINE |") || !strings.HasSuffix(got, "OHNE_PUSH (im Dashboard abgeschaltet): box_offline") {
			t.Fatalf("Zeile %q", got)
		}
		if b.barkReqs.Load() != 0 || len(b.events(model.EvBoxOffline)) != 1 {
			t.Fatal("abgeschaltet: gesendet oder kein Eintrag")
		}
		b.setNotify("box_offline", "enabled", "1")
		if got := b.full(w); !strings.Contains(got, "NOTIFIED_OFFLINE (nachgeholt)") || strings.Contains(got, "OHNE_PUSH") {
			t.Fatalf("Zeile %q", got)
		}
		if got := b.titles(0); len(got) != 1 || got[0] != "Alarm-Box OFFLINE" {
			t.Errorf("Meldungen %q", got)
		}
		if n := len(b.events(model.EvBoxOffline)); n != 1 {
			t.Errorf("%d Einträge für denselben Ausfall", n)
		}
	})
	t.Run("(4) ohne zugestellte Meldung kein wieder online", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.setNotify("box_offline", "enabled", "0")
		b.boxSeen(700*time.Second, false)
		b.full(w)
		b.setNotify("box_offline", "enabled", "1")
		b.boxSeen(0, false)
		b.full(w)
		if b.barkReqs.Load() != 0 || len(b.events(model.EvBoxRecovered)) != 1 {
			t.Fatal("wieder online ohne zugestellte Meldung")
		}
	})
	t.Run("(5) die Erinnerung nutzt den Text der ersten Meldung", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.withWatcher()
		b.setNotify("box_offline", "repeat_hours", "1")
		b.boxSeen(700*time.Second, true)
		b.watcherSeen(600 * time.Second)
		b.full(w)
		b.runtime(func(d *model.Runtime) { d.Watch.OfflineRemindedAt -= 3500 })
		if got := b.full(w); !strings.Contains(got, "STILL_OFFLINE") {
			t.Fatalf("Zeile %q", got)
		}
		b.runtime(func(d *model.Runtime) { d.Watch.OfflineRemindedAt -= 200 })
		if got := b.full(w); !strings.Contains(got, "OFFLINE_REMINDED") {
			t.Fatalf("Zeile %q", got)
		}
		msgs := b.msgsSince(0)
		if len(msgs) != 2 || msgs[1].Fields["title"] != "Alarm-Box weiterhin OFFLINE" {
			t.Fatalf("Meldungen %v", msgs)
		}
		if a, c := text(t, msgs[0]), text(t, msgs[1]); a != c || a != golden(t, "offline-bridge-nas.txt") {
			t.Errorf("Texte\n%q\n%q", a, c)
		}
	})
}

// silence_from in der Zukunft (die Uhr sprang zurück) wird als jetzt
// gemerkt: Die Stille zählt ab jetzt, nicht erst ab dem alten Zeitpunkt –
// sonst käme "Box OFFLINE" um den Sprung zu spät.
func TestFutureSilenceFromSavedAsNow(t *testing.T) {
	b, w, _ := newChecked(t)
	b.boxSeen(time.Hour, false)
	b.runtime(func(d *model.Runtime) { d.SilenceFrom = t0.Add(3 * time.Hour).Unix() })
	if got := b.full(w); !strings.Contains(got, "| OK") {
		t.Fatalf("Zeile %q", got)
	}
	if got := b.c.Store.Runtime().SilenceFrom; got != t0.Unix() {
		t.Fatalf("silence_from %d, erwartet jetzt (%d)", got, t0.Unix())
	}
	b.clk.Advance(11 * time.Minute)
	w.RunMinute(context.Background())
	if got := b.titles(0); len(got) != 1 || got[0] != "Alarm-Box OFFLINE" {
		t.Fatalf("Meldungen %q", got)
	}
}

// Nach einer Auszeit des Servers gilt die Auszeit-Regel für die SCHWELLE –
// der Text (und der Verlaufseintrag) sagt aber, wie alt der letzte Status
// wirklich ist, wie PHP: "seit 3 Std", nicht "seit 12 min".
func TestOfflineTextNamesRealAge(t *testing.T) {
	b, w, _ := newChecked(t)
	b.boxSeen(3*time.Hour, false)
	b.runtime(func(d *model.Runtime) { d.SilenceFrom = t0.Add(-12 * time.Minute).Unix() })
	if got := b.full(w); !strings.Contains(got, "NOTIFIED_OFFLINE") {
		t.Fatalf("Zeile %q", got)
	}
	msgs := b.msgsSince(0)
	if len(msgs) != 1 || !strings.HasPrefix(text(t, msgs[0]), "Kein Status vom ESP32 seit 3 Std") {
		t.Fatalf("Meldungen %v", msgs)
	}
	if e := b.events(model.EvBoxOffline); len(e) != 1 || e[0].Int("minutes") != 180 {
		t.Errorf("Verlauf %v", e)
	}
}
