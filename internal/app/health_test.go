package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/bark"
	"fwalarm/internal/bg"
	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/store/storetest"
)

// healthSetup: ein Server ohne HTTP – Konfiguration über den Provider
// (Datei, gestellte Uhr), Ablage in einer FaultFS – für die Antwort von
// fw-alarm health.
type healthSetup struct {
	t       *testing.T
	clk     *clock.Fake
	fs      *storetest.FaultFS
	cfgPath string
	prov    *config.Provider
	st      *store.Store
	info    store.StartInfo
	c       *core.Core
}

var healthDir = filepath.FromSlash("/daten")

// baseHealthConfig: eine gültige Konfiguration mit Prüf-Läufen alle 15 min
// und einer Not-Liste so lang wie die Empfängerliste der Tests (drei
// erfundene Keys) – ohne Hinweise.
func baseHealthConfig(t *testing.T, now time.Time) *config.Config {
	t.Helper()
	c, err := config.ParseAt([]byte("send_guard_keys = []"), now)
	if err != nil {
		t.Fatal(err)
	}
	c.BarkHost = ""
	c.StateDir = healthDir
	c.Listen = "127.0.0.1:0"
	c.ControlSocket = filepath.Join(t.TempDir(), "c.sock")
	c.CheckIntervalSeconds = 900
	c.MachineTokenSHA256 = strings.Repeat("a", 64)
	c.DashboardPasswordHash = "$2y$04$r60I68m5mVq98EDvnpGXGeS1SZtBd2wWlr0dy0MuX73YPDZ27VzZy"
	c.BarkKeysAlarm = []string{keyAnna, keyBert, keyCarl}
	return c
}

func newHealthSetup(t *testing.T, set func(c *config.Config), prepare func(f *storetest.FaultFS)) *healthSetup {
	t.Helper()
	now := time.Now().Truncate(time.Minute)
	h := &healthSetup{t: t, clk: clock.NewFake(now), fs: storetest.New(), cfgPath: filepath.Join(t.TempDir(), "config.toml")}
	h.writeConfig(set)
	log := slog.New(slog.DiscardHandler)
	prov, err := config.NewProvider(h.cfgPath, "", h.clk, log)
	if err != nil {
		t.Fatal(err)
	}
	h.prov = prov
	if prepare != nil {
		prepare(h.fs)
	}
	st, info, err := store.Open(healthDir, h.fs, h.clk, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = st.Close(ctx) // manche Tests lassen absichtlich Sichern scheitern
	})
	h.st, h.info = st, info
	h.c = &core.Core{Cfg: prov.Get, CfgOK: prov.OK, Store: st, Bark: bark.New(prov.Get, h.clk, log),
		Clock: h.clk, Bg: bg.New(log), Log: log, Version: "test-1"}
	return h
}

func (h *healthSetup) writeConfig(set func(c *config.Config)) {
	h.t.Helper()
	c := baseHealthConfig(h.t, h.clk.Now())
	if set != nil {
		set(c)
	}
	if err := os.WriteFile(h.cfgPath, config.Write(c), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *healthSetup) update(fn func(d *model.State)) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.st.Update(ctx, func(d *model.State) error { fn(d); return nil }); err != nil {
		h.t.Fatal(err)
	}
}

func (h *healthSetup) text() string { return health(h.c, h.prov, h.info).Text() }

func linesWith(text, prefix string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

// noFullKey: keine Zeile nennt einen der erfundenen Keys oder Tokens.
func noFullKey(t *testing.T, text string) {
	t.Helper()
	for _, s := range []string{keyAnna, keyBert, keyCarl, tokenAnna, tokenBert, tokenCarl} {
		if strings.Contains(text, s) {
			t.Errorf("health nennt %q:\n%s", s, text)
		}
	}
}

// fw-alarm health sagt, wen ein Alarm JETZT erreichte – aus derselben
// Rechnung wie der Versand (alarmto.Now) –, und ob die
// Probe-Sperre gerade gilt: gemessen beim Aufruf, nie beim Laden der Datei.
// fw-alarm health nennt die Passkeys aus der Ablage (Zahl oder unreadable)
// und die RP-ID aus public_base_url (oder aus); eine nicht lesbare
// passkeys.json ist ein Hinweis, der Server bleibt gesund.
func TestHealthPasskeys(t *testing.T) {
	t.Run("keine Passkeys, RP aus public_base_url", func(t *testing.T) {
		h := newHealthSetup(t, func(c *config.Config) { c.PublicBaseURL = "https://alarm.example.org" }, nil)
		text := h.text()
		if !strings.Contains(text, "\npasskeys=0\npasskey_rp=alarm.example.org\n") || strings.Contains(text, "passkeys.json") {
			t.Errorf("health:\n%s", text)
		}
	})

	t.Run("passkeys.json kaputt, ohne public_base_url", func(t *testing.T) {
		h := newHealthSetup(t, nil, func(f *storetest.FaultFS) {
			st, _, err := store.Open(healthDir, f, clock.Real(), slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := st.Close(ctx); err != nil {
				t.Fatal(err)
			}
			f.Put(filepath.Join(healthDir, "passkeys.json"), []byte("{kaputt"))
		})
		hl := health(h.c, h.prov, h.info)
		text := hl.Text()
		if !strings.Contains(text, "\npasskeys=unreadable\npasskey_rp=aus\n") ||
			!strings.Contains(text, "hint=passkeys.json nicht lesbar – Anmelden mit Passkey ist aus (Passwort geht)\n") {
			t.Errorf("health:\n%s", text)
		}
		if !hl.OK() {
			t.Errorf("ungesund wegen passkeys.json:\n%s", text)
		}
	})
}

func TestHealthAlarmTargets(t *testing.T) {
	t.Run("LIVE mit drei Empfängern", func(t *testing.T) {
		h := newHealthSetup(t, nil, nil)
		h.update(threeRecipients)
		text := h.text()
		for _, want := range []string{"alarm_mode=live\n", "alarm_targets=3\n", "send_guard=aus\n"} {
			if !strings.Contains(text, want) {
				t.Errorf("ohne %q:\n%s", want, text)
			}
		}
		if got, want := linesWith(text, "alarm_target="), []string{
			"alarm_target=Anna erfu...", "alarm_target=Bert erfu...", "alarm_target=Carl erfu...",
		}; !slices.Equal(got, want) {
			t.Errorf("Empfänger %q, erwartet %q", got, want)
		}
		noFullKey(t, text)
		if !health(h.c, h.prov, h.info).OK() {
			t.Error("nicht gesund")
		}
	})

	t.Run("Demo-Modus: genau eine Zeile", func(t *testing.T) {
		h := newHealthSetup(t, nil, nil)
		h.update(func(d *model.State) {
			threeRecipients(d)
			d.Demo = model.Demo{Enabled: true, KeyID: 2, Key: keyBert, Label: "Bert", ChangedAt: 1, By: "admin"}
		})
		text := h.text()
		if !strings.Contains(text, "alarm_mode=demo\n") || !strings.Contains(text, "alarm_targets=1\n") {
			t.Errorf("Demo:\n%s", text)
		}
		if got := linesWith(text, "alarm_target="); !slices.Equal(got, []string{"alarm_target=Bert erfu..."}) {
			t.Errorf("Empfänger im Demo-Modus: %q", got)
		}
		noFullKey(t, text)
	})

	t.Run("Probe-Sperre: die anderen tragen den Vermerk, endet von selbst", func(t *testing.T) {
		var until time.Time
		h := newHealthSetup(t, func(c *config.Config) {
			until = time.Now().Truncate(time.Minute).Add(time.Hour)
			c.SendGuardKeys = []string{keyAnna}
			c.SendGuardUntil = until.In(c.Location()).Format("2006-01-02 15:04")
		}, nil)
		h.update(threeRecipients)
		text := h.text()
		hhmm := until.In(h.prov.Get().Location()).Format("15:04")
		if !strings.Contains(text, "send_guard=aktiv bis "+hhmm+" (1 Keys)\n") {
			t.Errorf("Sperre:\n%s", text)
		}
		const mark = " (Probe-Sperre: wuerde NICHT gesendet)"
		if got, want := linesWith(text, "alarm_target="), []string{
			"alarm_target=Anna erfu...", "alarm_target=Bert erfu..." + mark, "alarm_target=Carl erfu..." + mark,
		}; !slices.Equal(got, want) {
			t.Errorf("Empfänger %q, erwartet %q", got, want)
		}
		if !health(h.c, h.prov, h.info).OK() {
			t.Error("eine Sperre ändert die Rückgabe")
		}
		noFullKey(t, text)

		// Die Zeit der Sperre ist um: keine Sperre mehr, kein Vermerk – auch
		// wenn die Datei (und ihre Hinweise beim Laden) dieselbe ist.
		h.clk.Advance(61 * time.Minute)
		text = h.text()
		if !strings.Contains(text, "send_guard=aus\n") || strings.Contains(text, "Probe-Sperre") {
			t.Errorf("nach dem Ende der Sperre:\n%s", text)
		}
	})

	t.Run("über den Steuer-Socket des echten Servers", func(t *testing.T) {
		b := newBench(t)
		seed(t, b.state, threeRecipients)
		b.start()
		code, out, _ := b.run("health")
		if code != 0 || !strings.Contains(out, "alarm_mode=live\nalarm_source=list\nalarm_targets=3\nalarm_target=Anna erfu...\n") ||
			!strings.Contains(out, "send_guard=aus\n") {
			t.Errorf("health %d:\n%s", code, out)
		}
		noFullKey(t, out)
	})
}

// Hinweise von fw-alarm health: was ein Admin wissen muss, ohne dass der
// Server deshalb ungesund wäre.
func TestHealthHints(t *testing.T) {
	hints := func(h *healthSetup) []string { return health(h.c, h.prov, h.info).Hints }
	has := func(t *testing.T, list []string, part string) {
		t.Helper()
		if !slices.ContainsFunc(list, func(s string) bool { return strings.Contains(s, part) }) {
			t.Errorf("kein Hinweis mit %q: %q", part, list)
		}
	}

	t.Run("nichts zu sagen", func(t *testing.T) {
		h := newHealthSetup(t, nil, nil)
		h.info.Mode = store.StartNormal // ein Neuanfang hat seinen eigenen Hinweis (unten)
		h.update(threeRecipients)
		if got := hints(h); len(got) != 0 {
			t.Errorf("Hinweise: %q", got)
		}
	})

	// Keine Empfänger und keine Not-Liste: Das muss auffallen.
	t.Run("ein Alarm erreichte niemanden", func(t *testing.T) {
		h := newHealthSetup(t, func(c *config.Config) { c.BarkKeysAlarm = nil }, nil)
		if text := h.text(); !strings.Contains(text, "alarm_targets=0\n") {
			t.Fatalf("health:\n%s", text)
		}
		has(t, hints(h), "Ein Alarm erreichte gerade niemanden")
		h2 := newHealthSetup(t, func(c *config.Config) { c.BarkKeysAlarm = nil }, nil)
		h2.update(threeRecipients)
		for _, hint := range hints(h2) {
			if strings.Contains(hint, "niemanden") {
				t.Errorf("Hinweis trotz Empfängern: %q", hint)
			}
		}
	})

	t.Run("check_interval_seconds = 0", func(t *testing.T) {
		h := newHealthSetup(t, func(c *config.Config) { c.CheckIntervalSeconds = 0 }, nil)
		has(t, hints(h), "check_interval_seconds = 0")
	})

	t.Run("Not-Liste kürzer als die Empfängerliste", func(t *testing.T) {
		h := newHealthSetup(t, func(c *config.Config) { c.BarkKeysAlarm = []string{keyAnna, "ungültig!"} }, nil)
		h.update(threeRecipients)
		got := hints(h)
		has(t, got, "Not-Liste der Konfiguration (bark_keys_alarm) hat 1 gültige Keys, die Empfängerliste 3")
		noFullKey(t, strings.Join(got, "\n"))
		h2 := newHealthSetup(t, func(c *config.Config) { c.BarkKeysAlarm = nil }, nil)
		h2.update(threeRecipients)
		has(t, hints(h2), "hat 0 gültige Keys, die Empfängerliste 3")
	})

	t.Run("Start auf der Vorfassung", func(t *testing.T) {
		h := newHealthSetup(t, nil, func(f *storetest.FaultFS) {
			// Zwei Sicherungen: Die Vorfassung ist lesbar, state.json wird verdorben.
			st, _, err := store.Open(healthDir, f, clock.Real(), slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := st.Update(ctx, func(d *model.State) error { threeRecipients(d); return nil }); err != nil {
				t.Fatal(err)
			}
			if err := st.Update(ctx, func(d *model.State) error { d.KeysVersion++; return nil }); err != nil {
				t.Fatal(err)
			}
			if err := st.Close(ctx); err != nil {
				t.Fatal(err)
			}
			f.Put(filepath.Join(healthDir, "state.json"), []byte("{kaputt"))
		})
		if !h.info.Rewound {
			t.Fatalf("kein Rücksprung: %+v", h.info)
		}
		has(t, hints(h), "Gestartet auf der Vorfassung (state.prev.json)")
	})

	t.Run("Laufzeitdaten und Sitzungen nicht lesbar", func(t *testing.T) {
		h := newHealthSetup(t, nil, nil)
		h.info.RuntimeUnreadable, h.info.SessionsUnreadable = true, true
		got := hints(h)
		has(t, got, "runtime.json ließ sich beim Start nicht lesen")
		has(t, got, "sessions.json ließ sich beim Start nicht lesen")
		has(t, got, "runtime.unreadable-*.json")
		has(t, got, "sessions.unreadable-*.json")
	})

	t.Run("Neuanfang mit leerem Datenordner", func(t *testing.T) {
		h := newHealthSetup(t, nil, nil)
		if h.info.Mode != store.StartFresh {
			t.Fatalf("kein Neuanfang: %+v", h.info)
		}
		has(t, hints(h), "Gestartet mit leerem Datenordner")
		h.info.Mode = store.StartNormal
		if s := strings.Join(hints(h), " | "); strings.Contains(s, "leerem Datenordner") {
			t.Errorf("Hinweis auch bei einem normalen Start: %s", s)
		}
	})

	t.Run("Rücksprung mit älterer Quelle", func(t *testing.T) {
		// "import" schrieb die Übernahme der PHP-Daten bis 12/2026: nur der
		// Rücksprung, weder Vorfassung noch state-bump.
		h := newHealthSetup(t, nil, nil)
		h.info = store.StartInfo{Rewound: true, RewindSource: "import"}
		got := hints(h)
		has(t, got, "Gestartet auf einem zurückgesetzten Stand – Nummern um 1000 angehoben")
		if s := strings.Join(got, " | "); strings.Contains(s, "Vorfassung") || strings.Contains(s, "state-bump") || strings.Contains(s, "PHP") {
			t.Errorf("Hinweis nennt eine falsche Quelle: %s", s)
		}
	})

	t.Run("Sperre nicht anlegbar", func(t *testing.T) {
		h := newHealthSetup(t, nil, func(f *storetest.FaultFS) {
			f.Fail(filepath.Join(healthDir, "server.lock"), errors.New("keine Rechte"))
		})
		has(t, hints(h), "server.lock ließ sich beim Start nicht anlegen")
	})

	t.Run("Verlauf beim Start nicht lesbar", func(t *testing.T) {
		h := newHealthSetup(t, nil, func(f *storetest.FaultFS) {
			f.PutDir(filepath.Join(healthDir, "history.jsonl"))
			f.Put(filepath.Join(healthDir, "history.jsonl", "x"), []byte("x"))
		})
		has(t, hints(h), "history.jsonl")
	})

	t.Run("Not-Kopie nicht erneuert", func(t *testing.T) {
		h := newHealthSetup(t, nil, nil)
		h.fs.Fail(filepath.Join(healthDir, "recipients.rescue.json.tmp"), errors.New("voll"))
		h.update(threeRecipients)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = h.st.Flush(ctx) // scheitert absichtlich
		has(t, hints(h), "Not-Kopie (recipients.rescue.json)")
	})

	t.Run("state_dir geändert: gilt erst nach einem Neustart", func(t *testing.T) {
		h := newHealthSetup(t, nil, nil)
		h.writeConfig(func(c *config.Config) { c.StateDir = filepath.FromSlash("/anderswo") })
		if err := h.prov.Reload(); err != nil {
			t.Fatal(err)
		}
		has(t, hints(h), "state_dir in config.toml geändert")
	})
}
