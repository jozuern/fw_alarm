package phpimport

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

// TestImportGolden: der künstliche Ordner ergibt genau die erwarteten
// state.json, runtime.json und config.toml (ohne uids; das neue Token des
// Eintrags ohne Token als NEU). FW_WRITE_GOLDEN=1 schreibt sie neu.
func TestImportGolden(t *testing.T) {
	b := newBench(t)
	summary := b.mustRun()
	st := b.state()
	bert := recipient(t, st, 2)
	if !model.ValidMuteToken(bert.MuteToken) {
		t.Fatalf("neues Token ungültig")
	}
	files := map[string][]byte{}
	for _, name := range []string{"state.json", "runtime.json"} {
		raw, err := os.ReadFile(filepath.Join(b.out, name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = bytes.ReplaceAll(raw, []byte(`"`+bert.MuteToken+`"`), []byte(`"NEU"`))
	}
	cfg, err := os.ReadFile(b.outCfg)
	if err != nil {
		t.Fatal(err)
	}
	// state_dir ist der befüllte Ordner (je Lauf ein anderer Temp-Ordner;
	// geprüft in TestImportedConfigLoads).
	files["config.toml"] = regexp.MustCompile(`(?m)^state_dir = ".*"$`).ReplaceAll(cfg, []byte(`state_dir = "<out-state>"`))
	for name, got := range files {
		if regexp.MustCompile(`"uid"`).Match(got) {
			t.Errorf("%s: uid in einer outbox – erwartet leer", name)
		}
		path := filepath.Join("testdata", "expected", name)
		if os.Getenv("FW_WRITE_GOLDEN") == "1" {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%v (FW_WRITE_GOLDEN=1 schreibt sie)", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s weicht ab:\n%s", name, got)
		}
	}
	for _, want := range []string{
		"neues Stumm-Token", "id 2 „Bert Beispiel“",
		"Stumm-Lautstärke 11 auf 10 begrenzt",
		"Leerraum um den Bark-Key entfernt",
		"box_restart/level", "alte_art",
		"watcher_unknown_at",
		"Lebenszeichen des Servers",
		"Zustand lesbar: 5 Empfänger, Listen-Version 15.",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("Zusammenfassung ohne %q:\n%s", want, summary)
		}
	}
	noSecrets(t, "Zusammenfassung", summary)
}

// TestImportRefusesLoss: Was sich nicht eins zu eins übernehmen lässt,
// bricht ab, bevor irgendetwas geschrieben ist – und nennt den Eintrag ohne
// Key und Token.
func TestImportRefusesLoss(t *testing.T) {
	valid := func(id int) map[string]any {
		return map[string]any{"id": id, "key": fmt.Sprintf("extrakey%04derfunden", id), "label": fmt.Sprintf("Extra %d", id),
			"muted": false, "mute_token": fmt.Sprintf("tokextra%04d", id)}
	}
	cases := []struct {
		name string
		mod  func(b *bench)
		want []string
	}{
		{"Key ungültig", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) { keyEntry(m, 1)["key"] = "kurz" })
		}, []string{"Eintrag 2 (id 2, „Bert Beispiel“): Bark-Key ungültig", "--drop-recipient 2"}},
		{"Key doppelt", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) { keyEntry(m, 2)["key"] = "annakey0001erfunden" })
		}, []string{"Eintrag 3 (id 4, „Carla Muster“): Bark-Key doppelt (wie Eintrag 1)"}},
		{"Token ungültig", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) { keyEntry(m, 0)["mute_token"] = "tok anna!" })
		}, []string{"Eintrag 1 (id 1, „Anna Probe“): Kurzbefehl-Token ungültig"}},
		{"Token doppelt", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) { keyEntry(m, 2)["mute_token"] = "tokanna00001" })
		}, []string{"Eintrag 3 (id 4, „Carla Muster“): Kurzbefehl-Token doppelt (wie Eintrag 1)"}},
		{"id doppelt", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) { keyEntry(m, 1)["id"] = 1 })
		}, []string{"Eintrag 2 (id 1, „Bert Beispiel“): id doppelt (wie Eintrag 1) – weglassen nur mit --drop-recipient @2"}},
		{"keine id", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) { delete(keyEntry(m, 1), "id") })
		}, []string{"Eintrag 2 („Bert Beispiel“): keine gültige id", "--drop-recipient @2"}},
		{"kein Objekt", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) { m["keys"] = append(keyList(m), "nur-ein-text") })
		}, []string{"Eintrag 6 ist kein Empfänger", "--drop-recipient @6"}},
		{"elfter Empfänger", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) {
				l := keyList(m)
				for id := 10; id <= 15; id++ {
					l = append(l, valid(id))
				}
				m["keys"] = l
			})
		}, []string{"id 15 „Extra 15“: mehr als 10 Empfänger", "--drop-recipient 15"}},
		{"Demo-Empfänger nicht in der Liste", func(b *bench) {
			b.writeJSON("demo_mode.json", map[string]any{"enabled": true, "key_id": 3, "key": "fremdkey0003erfunden",
				"label": "Fremd", "changed_at": 1, "by": "admin"})
		}, []string{"Demo-Modus: der Demo-Empfänger (key_id 3, „Fremd“) steht nicht (mehr) in der Liste"}},
		{"Liste und Sicherung unlesbar", func(b *bench) {
			b.writeRaw("alarm_keys.json", "<?php http_response_code(404); exit; ?>\n{kaputt")
			b.writeRaw("alarm_keys.json.bak", "")
		}, []string{"alarm_keys.json UND alarm_keys.json.bak unlesbar"}},
		{"Liste mit falscher Form, Sicherung fehlt", func(b *bench) {
			b.writeJSON("alarm_keys.json", map[string]any{"version": "zwölf", "keys": []any{}})
			b.remove("alarm_keys.json.bak")
		}, []string{"unlesbar"}},
		{"Liste fehlt ganz", func(b *bench) {
			b.remove("alarm_keys.json")
			b.remove("alarm_keys.json.bak")
		}, []string{"alarm_keys.json fehlt (auch keine .bak)"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			c.mod(b)
			out, err := b.run()
			var ref *RefusalError
			if !errors.As(err, &ref) {
				t.Fatalf("erwartet Abbruch, bekam %v\n%s", err, out)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("Meldung ohne %q:\n%v", w, err)
				}
			}
			noSecrets(t, "Meldung", err.Error()+out)
			b.nothingWritten()
		})
	}
}

// TestDropRecipient: --drop-recipient lässt genau den genannten Eintrag
// weg (nach id oder Stelle) und nennt ihn; seine id wird nie neu vergeben.
func TestDropRecipient(t *testing.T) {
	b := newBench(t)
	b.edit("alarm_keys.json", func(m map[string]any) {
		keyEntry(m, 1)["key"] = "kurz"
		m["keys"] = append(keyList(m), "nur-ein-text", map[string]any{"id": 40, "key": "x", "label": "Weg"})
	})
	out := b.mustRun(func(o *Options) { o.DropRecipients = []string{"2", "@6", "40"} })
	st := b.state()
	if st.Find(2) != nil || st.Find(40) != nil || len(st.Recipients) != 4 {
		t.Errorf("Empfänger: %+v", st.Recipients)
	}
	if st.NextID <= 40 {
		t.Errorf("next_id %d – die id 40 des weggelassenen Eintrags könnte neu vergeben werden", st.NextID)
	}
	for _, w := range []string{"weggelassen", "Eintrag 2 (id 2, „Bert Beispiel“)", "Eintrag 6 („“)", "Eintrag 7 (id 40, „Weg“)"} {
		if !strings.Contains(out, w) {
			t.Errorf("Zusammenfassung ohne %q:\n%s", w, out)
		}
	}
	noSecrets(t, "Zusammenfassung", out)

	t.Run("unbekannte id", func(t *testing.T) {
		b := newBench(t)
		_, err := b.run(func(o *Options) { o.DropRecipients = []string{"99"} })
		if err == nil || !strings.Contains(err.Error(), "--drop-recipient 99: kein solcher Eintrag") {
			t.Fatalf("erwartet Abbruch, bekam %v", err)
		}
		b.nothingWritten()
	})
	t.Run("doppelte id", func(t *testing.T) {
		b := newBench(t)
		b.edit("alarm_keys.json", func(m map[string]any) { keyEntry(m, 1)["id"] = 1 })
		_, err := b.run(func(o *Options) { o.DropRecipients = []string{"1"} })
		if err == nil || !strings.Contains(err.Error(), "--drop-recipient 1: die id 1 steht bei mehreren Einträgen (1, 2)") {
			t.Fatalf("erwartet Abbruch, bekam %v", err)
		}
		b.nothingWritten()
		out := b.mustRun(func(o *Options) { o.DropRecipients = []string{"@2"} })
		st := b.state()
		if a := recipient(t, st, 1); a.Label != "Anna Probe" || len(st.Recipients) != 4 {
			t.Errorf("weggelassen wurde nicht genau Bert: %+v", st.Recipients)
		}
		if !strings.Contains(out, "Eintrag 2 (id 1, „Bert Beispiel“)") {
			t.Errorf("Zusammenfassung:\n%s", out)
		}
	})
	t.Run("alle weg", func(t *testing.T) {
		b := newBench(t)
		_, err := b.run(func(o *Options) { o.DropRecipients = []string{"1", "2", "4", "5", "7"} })
		if err == nil || !strings.Contains(err.Error(), "keine Empfänger übrig") {
			t.Fatalf("erwartet Abbruch, bekam %v", err)
		}
		b.nothingWritten()
	})
}

// TestImportNeverWritesOldFolder: Kein Lauf ändert den alten Ordner oder
// config.json – weder ein gelungener noch ein abgebrochener noch die
// Vorab-Prüfung; ein neuer Ordner im alten wird abgelehnt.
func TestImportNeverWritesOldFolder(t *testing.T) {
	b := newBench(t)
	before := checksums(t, b.src)
	b.mustRun(func(o *Options) { o.ScrubKeys = true; o.SendGuardMinutes = 30 })
	if _, err := Preflight(b.opts(), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.run(); err == nil {
		t.Fatal("zweiter Lauf ohne --force hätte abbrechen sollen")
	}
	_, err := b.run(func(o *Options) { o.OutState = filepath.Join(b.data, "neu") })
	if err == nil || !strings.Contains(err.Error(), "alten Datenordner") {
		t.Errorf("neuer Ordner im alten: erwartet Abbruch, bekam %v", err)
	}
	_, err = b.run(func(o *Options) { o.OutState = t.TempDir(); o.OutConfig = filepath.Join(b.data, "config.toml") })
	if err == nil || !strings.Contains(err.Error(), "alten Datenordner") {
		t.Errorf("config.toml im alten Ordner: erwartet Abbruch, bekam %v", err)
	}
	after := checksums(t, b.src)
	if len(before) != len(after) {
		t.Fatalf("Dateien im alten Ordner: vorher %d, nachher %d", len(before), len(after))
	}
	for p, sum := range before {
		if after[p] != sum {
			t.Errorf("%s verändert", p)
		}
	}
}

// TestImportRefusesExistingState: Ein vorhandener Zustand (oder eine Spur
// früherer Nutzung) im neuen Ordner wird ohne --force nicht überschrieben.
func TestImportRefusesExistingState(t *testing.T) {
	b := newBench(t)
	b.mustRun()
	before := checksums(t, b.out)
	cfgBefore, _ := os.ReadFile(b.outCfg)
	_, err := b.run()
	var ex *store.ExistingError
	if !errors.As(err, &ex) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("erwartet Abbruch wegen vorhandenem Zustand mit Hinweis auf --force, bekam %v", err)
	}
	after := checksums(t, b.out)
	for p, s := range before {
		if after[p] != s {
			t.Errorf("%s verändert", filepath.Base(p))
		}
	}
	if cfg, _ := os.ReadFile(b.outCfg); !bytes.Equal(cfg, cfgBefore) {
		t.Error("config.toml verändert")
	}

	t.Run("nur eine Spur", func(t *testing.T) {
		b := newBench(t)
		if err := os.MkdirAll(b.out, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(b.out, "history.jsonl"), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := b.run(); !errors.As(err, &ex) {
			t.Fatalf("erwartet Abbruch, bekam %v", err)
		}
		if _, err := os.Stat(filepath.Join(b.out, "state.json")); err == nil {
			t.Error("state.json geschrieben")
		}
	})
	t.Run("config.toml vorhanden", func(t *testing.T) {
		b := newBench(t)
		if err := os.WriteFile(b.outCfg, []byte("# alt\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := b.run(); err == nil || !strings.Contains(err.Error(), "config.toml") {
			t.Fatalf("erwartet Abbruch, bekam %v", err)
		}
		if _, err := os.Stat(b.out); err == nil {
			t.Error("neuer Ordner angelegt")
		}
	})
}

// TestForceRewinds: --force ersetzt einen vorhandenen Zustand nach der
// Rücksprung-Regel – Nummern +1000 über allem Bisherigen, offener Befehl
// abgebrochen, state_rewound (import) in der outbox; der bisherige Stand wird
// Vorfassung, sein Verlauf bleibt als Kopie, Sitzungen fallen weg; der
// nächste Start meldet den Rücksprung.
func TestForceRewinds(t *testing.T) {
	b := newBench(t)
	b.mustRun()
	first := b.state()
	firstRaw, _ := os.ReadFile(filepath.Join(b.out, "state.json"))
	if err := os.WriteFile(filepath.Join(b.out, "sessions.json"), []byte(`{"schema":1,"sessions":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := b.mustRun(func(o *Options) { o.Force = true })
	st := b.state()
	if st.KeysVersion != first.KeysVersion+1000 || st.NextID != first.NextID+1000 || st.Commands.NextID != first.Commands.NextID+1000 {
		t.Errorf("Nummern: %d/%d/%d, erwartet je +1000 über %d/%d/%d", st.KeysVersion, st.NextID, st.Commands.NextID,
			first.KeysVersion, first.NextID, first.Commands.NextID)
	}
	if c := st.Commands.Current; c == nil || c.State != model.CommandCancelled || c.CancelReason != model.RewindCancelReason {
		t.Errorf("ausgelieferter Befehl nicht abgebrochen: %+v", c)
	}
	var events []string
	for _, e := range st.Outbox {
		events = append(events, e.Str("event")+":"+e.Str("source"))
	}
	if !slices.Contains(events, "state_rewound:import") || !slices.Contains(events, "cancelled:") {
		t.Errorf("outbox: %v", events)
	}
	prev, _ := os.ReadFile(filepath.Join(b.out, "state.prev.json"))
	if !bytes.Equal(prev, firstRaw) {
		t.Error("die bisherige state.json ist nicht die Vorfassung")
	}
	if _, err := os.Stat(filepath.Join(b.out, "sessions.json")); err == nil {
		t.Error("sessions.json blieb – alte Sitzungen gälten weiter")
	}
	kept, _ := filepath.Glob(filepath.Join(b.out, "history.before-import-*.jsonl"))
	if len(kept) != 1 {
		t.Errorf("Kopie des bisherigen Verlaufs: %v", kept)
	}
	if !strings.Contains(out, "+1000") {
		t.Errorf("Zusammenfassung ohne den Rücksprung:\n%s", out)
	}
	s, info, err := store.Open(b.out, store.OSFS(), clock.NewFake(fixtureNow), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close(context.Background()) }()
	if !info.Rewound || info.RewindSource != model.RewindImport {
		t.Errorf("Start meldet den Rücksprung nicht: %+v", info)
	}
}

// TestImportedStateHasNoUIDlessOutbox: Was die Übernahme in eine outbox legt,
// trägt eine uid; ein Zustand mit einem Eintrag ohne uid ist unlesbar.
func TestImportedStateHasNoUIDlessOutbox(t *testing.T) {
	b := newBench(t)
	b.mustRun()
	b.mustRun(func(o *Options) { o.Force = true })
	st := b.state()
	if len(st.Outbox) == 0 {
		t.Fatal("outbox leer – erwartet state_rewound")
	}
	for i, e := range st.Outbox {
		if uid, ok := e["uid"].(string); !ok || uid == "" {
			t.Errorf("Eintrag %d der outbox ohne uid", i+1)
		}
	}
	for _, name := range []string{"state.json", "runtime.json"} {
		raw, _ := os.ReadFile(filepath.Join(b.out, name))
		var doc struct {
			Outbox []map[string]any `json:"outbox"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		for _, e := range doc.Outbox {
			if s, _ := e["uid"].(string); s == "" {
				t.Errorf("%s: outbox-Eintrag ohne uid", name)
			}
		}
	}
	raw, _ := os.ReadFile(filepath.Join(b.out, "state.json"))
	broken := regexp.MustCompile(`"uid": "[0-9a-f]+"`).ReplaceAll(raw, []byte(`"uid": ""`))
	if err := os.WriteFile(filepath.Join(b.out, "state.json"), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CheckState(b.out, store.OSFS()); err == nil {
		t.Error("ein Zustand mit outbox-Eintrag ohne uid gilt als lesbar")
	}
}

// TestImportHoldsLock: Hält ein anderer server.lock im neuen Ordner (ein
// Server läuft dort), bricht die Übernahme ab und schreibt nichts.
func TestImportHoldsLock(t *testing.T) {
	b := newBench(t)
	if err := os.MkdirAll(b.out, 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := store.OSFS().Lock(filepath.Join(b.out, "server.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	_, err = b.run()
	if !errors.Is(err, store.ErrLocked) {
		t.Fatalf("erwartet ErrLocked, bekam %v", err)
	}
	names, _ := os.ReadDir(b.out)
	for _, n := range names {
		if n.Name() != "server.lock" {
			t.Errorf("%s geschrieben", n.Name())
		}
	}
	if _, err := os.Stat(b.outCfg); err == nil {
		t.Error("config.toml geschrieben")
	}
	b.noConfigTemp()
}

// TestOrphanedConfigTempRefuses: Eine liegen gebliebene Temp-Datei einer
// früheren Übernahme (config.toml.import-<12 hex>.tmp – der Lauf wurde
// zwischen Schreiben und Umbenennen beendet) hält die echte Konfiguration.
// Die Übernahme räumt sie nicht still weg, sondern läuft nicht, solange sie
// liegt, nennt sie und schreibt nichts – auch nicht mit --force und auch
// nicht, wenn sie alt ist. Ähnliche Namen zählen nicht.
func TestOrphanedConfigTempRefuses(t *testing.T) {
	b := newBench(t)
	// Das Muster erkennt genau die Namen, die ein Lauf anlegt.
	for range 50 {
		if p := newConfigTempPath(b.outCfg); !configTempName(filepath.Base(b.outCfg)).MatchString(filepath.Base(p)) {
			t.Fatalf("Temp-Datei %s passt nicht zum Muster", p)
		}
	}
	orphan := b.outCfg + ".import-0123456789ab.tmp"
	if err := os.WriteFile(orphan, []byte("bark_key_status = \"echt\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := fixtureNow.Add(-48 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatal(err)
	}
	for _, force := range []bool{false, true} {
		_, err := b.run(func(o *Options) { o.Force = force })
		if err == nil || !strings.Contains(err.Error(), filepath.Base(orphan)) || !strings.Contains(err.Error(), "nichts geschrieben") {
			t.Fatalf("force=%v: erwartet Abbruch, der %s nennt, bekam %v", force, filepath.Base(orphan), err)
		}
		if _, err := os.Stat(b.out); err == nil {
			t.Errorf("force=%v: neuer Datenordner angelegt", force)
		}
		if _, err := os.Stat(b.outCfg); err == nil {
			t.Errorf("force=%v: config.toml geschrieben", force)
		}
		if data, err := os.ReadFile(orphan); err != nil || string(data) != "bark_key_status = \"echt\"\n" {
			t.Fatalf("force=%v: liegen gebliebene Temp-Datei verändert: %q %v", force, data, err)
		}
	}
	if err := os.Remove(orphan); err != nil {
		t.Fatal(err)
	}
	// Nur genau dieses Muster: andere Namen daneben halten nichts auf.
	for _, name := range []string{".import-0123456789AB.tmp", ".import-0123456789a.tmp", ".import-0123456789abc.tmp", ".import-0123456789ab.tmp.bak"} {
		if err := os.WriteFile(b.outCfg+name, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.mustRun()
}

// TestForeignConfigTempUntouched: Eine config.toml.tmp, die nicht von diesem
// Lauf stammt, wird weder überschrieben noch gelöscht – auch nicht, wenn
// der Lauf scheitert.
func TestForeignConfigTempUntouched(t *testing.T) {
	b := newBench(t)
	foreign := b.outCfg + ".tmp"
	if err := os.WriteFile(foreign, []byte("fremd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.mustRun()
	b.edit("alarm_keys.json", func(m map[string]any) { keyEntry(m, 1)["key"] = "kurz" })
	if _, err := b.run(func(o *Options) { o.Force = true }); err == nil {
		t.Fatal("erwartet Abbruch")
	}
	if _, err := b.run(func(o *Options) { o.OutState = t.TempDir(); o.OutConfig = b.outCfg; o.DropRecipients = []string{"2"} }); err == nil {
		t.Fatal("erwartet Abbruch (config.toml gibt es schon)")
	}
	if data, err := os.ReadFile(foreign); err != nil || string(data) != "fremd\n" {
		t.Errorf("fremde config.toml.tmp verändert: %q %v", data, err)
	}
	b.noConfigTemp()
}

// TestImportBrokenDemoBecomesLive: demo_mode.json kaputt oder trotz .bak
// verschwunden → LIVE, genannt; ein gültiger Demo-Modus bleibt.
func TestImportBrokenDemoBecomesLive(t *testing.T) {
	for name, mod := range map[string]func(b *bench){
		"kaputt": func(b *bench) { b.writeRaw("demo_mode.json", "<?php http_response_code(404); exit; ?>\n{kaputt") },
		"fehlt":  func(b *bench) { b.remove("demo_mode.json") },
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.writeJSON("demo_mode.json.bak", map[string]any{"enabled": true, "key_id": 4, "key": "carlakey0004erfunden", "label": "Carla", "changed_at": 1, "by": "admin"})
			mod(b)
			out := b.mustRun()
			if d := b.state().Demo; d.Enabled {
				t.Errorf("Demo-Modus übernommen: %+v", d)
			}
			if !strings.Contains(out, "als LIVE") {
				t.Errorf("Zusammenfassung ohne Hinweis auf LIVE:\n%s", out)
			}
		})
	}
	t.Run("gültig", func(t *testing.T) {
		b := newBench(t)
		b.writeJSON("demo_mode.json", map[string]any{"enabled": true, "key_id": 4, "key": "carlakey0004erfunden", "label": "Carla Muster", "changed_at": 1795000000, "by": "admin"})
		b.mustRun()
		d := b.state().Demo
		if !d.Enabled || d.KeyID != 4 || d.Key != "carlakey0004erfunden" || d.ChangedAt != 1795000000 || d.Label != "Carla Muster" {
			t.Errorf("Demo-Modus: %+v", d)
		}
	})
}

// TestVersionAboveEverything: Die Listen-Version steigt um eins über das
// Größte aus Liste, Hochwassermarke und der zuletzt von der Box gemeldeten.
func TestVersionAboveEverything(t *testing.T) {
	rows := []struct {
		name            string
		list, hw, box   int
		want            int
		listNext, hwNxt int
		wantNext        int
	}{
		{"Liste am höchsten", 20, 13, 14, 21, 50, 9, 50},
		{"Hochwassermarke am höchsten", 12, 30, 14, 31, 8, 60, 60},
		{"Status der Box am höchsten", 12, 13, 40, 41, 8, 9, 9},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			b := newBench(t)
			b.edit("alarm_keys.json", func(m map[string]any) { m["version"] = r.list; m["next_id"] = r.listNext })
			b.writeJSON("alarm_keys_version.json", map[string]any{"high_water": r.hw, "next_id": r.hwNxt})
			b.edit("latest_status.json", func(m map[string]any) { m["keys_version"] = fmt.Sprint(r.box) })
			b.mustRun()
			st := b.state()
			if st.KeysVersion != r.want || st.NextID != r.wantNext {
				t.Errorf("Version %d, next_id %d – erwartet %d, %d", st.KeysVersion, st.NextID, r.want, r.wantNext)
			}
		})
	}
	t.Run("Sicherung am höchsten", func(t *testing.T) {
		b := newBench(t)
		b.edit("alarm_keys.json.bak", func(m map[string]any) {
			m["version"], m["next_id"] = 30, 12
			keyEntry(m, 1)["id"] = 50
		})
		b.mustRun()
		if st := b.state(); st.KeysVersion != 31 || st.NextID != 51 {
			t.Errorf("Version %d, next_id %d – erwartet 31, 51 (über der .bak)", st.KeysVersion, st.NextID)
		}
	})
	t.Run("Befehlsnummer über dem Verlauf", func(t *testing.T) {
		b := newBench(t)
		b.writeJSON("command_state.json", map[string]any{"next_id": 2})
		b.mustRun()
		if n := b.state().Commands.NextID; n != 8 {
			t.Errorf("commands.next_id %d – erwartet 8 (über Befehl 7 im Verlauf)", n)
		}
	})
}

// TestLifebeatUnset: Die Übernahme setzt kein Lebenszeichen – der erste
// Start zählt als nach einer Auszeit.
func TestLifebeatUnset(t *testing.T) {
	b := newBench(t)
	b.mustRun()
	rt := b.runtime()
	if rt.LifebeatAt != 0 || rt.SilenceFrom != 0 {
		t.Errorf("lifebeat_at %d, silence_from %d – erwartet beide 0", rt.LifebeatAt, rt.SilenceFrom)
	}
	if rt.Box == nil || rt.Box.SeenAt != fixtureNow.Unix()-30 || rt.Watcher == nil || rt.Watcher.SeenAt != fixtureNow.Unix()-120 {
		t.Errorf("Box/Außen-Wächter nicht übernommen: %+v %+v", rt.Box, rt.Watcher)
	}
	s, info, err := store.Open(b.out, store.OSFS(), clock.NewFake(fixtureNow), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close(context.Background()) }()
	if !info.LastLifebeat.IsZero() || info.Mode != store.StartNormal || info.Rewound {
		t.Errorf("Start: %+v", info)
	}
}

// TestEmergencyListRefreshed: Die Not-Liste der Konfiguration sind die Keys
// der übernommenen Liste; die Not-Kopie entsteht über model.RescueFrom –
// samt den Einstellungen der Meldungen.
func TestEmergencyListRefreshed(t *testing.T) {
	b := newBench(t)
	b.mustRun()
	st := b.state()
	cfg, err := config.LoadAt(b.outCfg, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, r := range st.Recipients {
		keys = append(keys, r.Key)
	}
	if !slices.Equal(cfg.BarkKeysAlarm, keys) {
		t.Errorf("bark_keys_alarm %v, erwartet %v", cfg.BarkKeysAlarm, keys)
	}
	raw, err := os.ReadFile(filepath.Join(b.out, "recipients.rescue.json"))
	if err != nil {
		t.Fatal(err)
	}
	rescue := model.DecodeRescueLenient(raw)
	want := model.RescueFrom(st, fixtureNow)
	gotJSON, _ := json.Marshal(rescue)
	wantJSON, _ := json.Marshal(want)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Errorf("Not-Kopie:\n%s\nerwartet:\n%s", gotJSON, wantJSON)
	}
	if len(rescue.Notify.Types) == 0 || rescue.Notify.Types["box_offline"]["level"] != "timeSensitive" {
		t.Errorf("Not-Kopie ohne die Einstellungen der Meldungen: %+v", rescue.Notify)
	}
}

// historyLines liest die Zeilen einer alten Verlaufsdatei ohne Guard-Zeile
// und leere Zeilen.
func historyLines(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		l := sc.Text()
		if strings.HasPrefix(l, "<?php") || strings.TrimSpace(l) == "" {
			continue
		}
		out = append(out, l)
	}
	return out
}

// TestHistoryLineByLine: Beide Verlaufsdateien Zeile für Zeile: gleiche
// Anzahl (ohne die kaputte), gleiche Reihenfolge, jede mit eigener uid; die
// kaputte Zeile übersprungen und gezählt.
func TestHistoryLineByLine(t *testing.T) {
	b := newBench(t)
	out := b.mustRun()
	uids := map[string]bool{}
	broken := 0
	for _, pair := range [][2]string{{"commands.log.1", "history.1.jsonl"}, {"commands.log", "history.jsonl"}} {
		src := historyLines(t, filepath.Join(b.data, pair[0]+".php"))
		got := historyLines(t, filepath.Join(b.out, pair[1]))
		var want []map[string]any
		for _, l := range src {
			var m map[string]any
			if json.Unmarshal([]byte(l), &m) != nil {
				broken++
				continue
			}
			want = append(want, m)
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d Zeilen, erwartet %d", pair[1], len(got), len(want))
		}
		for i, l := range got {
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatal(err)
			}
			uid, _ := m["uid"].(string)
			if uid == "" || uids[uid] {
				t.Errorf("%s Zeile %d: uid fehlt oder doppelt", pair[1], i+1)
			}
			uids[uid] = true
			delete(m, "uid")
			g, _ := json.Marshal(m)
			w, _ := json.Marshal(want[i])
			if !bytes.Equal(g, w) {
				t.Errorf("%s Zeile %d:\n%s\nerwartet\n%s", pair[1], i+1, g, w)
			}
		}
	}
	if broken != 1 {
		t.Fatalf("künstlicher Ordner: %d kaputte Zeilen, erwartet 1", broken)
	}
	if !strings.Contains(out, "1 kaputte Zeile übersprungen") {
		t.Errorf("Zusammenfassung ohne die kaputte Zeile:\n%s", out)
	}
}

// TestSummaryHasNoSecrets: Weder Zusammenfassung noch Vorab-Prüfung nennen
// einen Key, ein Token oder einen Hash – auch nicht mit --scrub-keys und
// --send-guard-minutes.
func TestSummaryHasNoSecrets(t *testing.T) {
	b := newBench(t)
	noSecrets(t, "Zusammenfassung", b.mustRun(func(o *Options) { o.SendGuardMinutes = 90 }))
	b2 := newBench(t)
	noSecrets(t, "Zusammenfassung mit --scrub-keys", b2.mustRun(func(o *Options) { o.ScrubKeys = true }))
	var pre bytes.Buffer
	if _, err := Preflight(b.opts(), &pre); err != nil {
		t.Fatal(err)
	}
	noSecrets(t, "Vorab-Prüfung", pre.String())
	var stdout, stderr bytes.Buffer
	b3 := newBench(t)
	Main([]string{"--data", b3.data, "--config-json", b3.cfgJSON, "--out-state", b3.out, "--out-config", b3.outCfg},
		Env{Now: func() time.Time { return fixtureNow }}, &stdout, &stderr)
	noSecrets(t, "Ausgabe von Main", stdout.String()+stderr.String())
}

// TestImportedConfigLoads: Die geschriebene config.toml lädt zu denselben
// Werten; seltsame Texte (Anführungszeichen, Rückstrich, Zeilenumbruch,
// Steuerzeichen, Emoji) überstehen den Weg.
func TestImportedConfigLoads(t *testing.T) {
	b := newBench(t)
	out := b.mustRun()
	raw, err := os.ReadFile(b.cfgJSON)
	if err != nil {
		t.Fatal(err)
	}
	var src map[string]any
	if err := json.Unmarshal(raw, &src); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(b.outCfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseAt(data, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(config.Write(cfg), data) {
		t.Error("config.toml lädt nicht zu denselben Werten")
	}
	if cfg.BarkAlarmBody != src["bark_alarm_body"] || !strings.Contains(cfg.BarkAlarmBody, "\x01") {
		t.Errorf("bark_alarm_body %q, erwartet %q", cfg.BarkAlarmBody, src["bark_alarm_body"])
	}
	checks := map[string]bool{
		"pending_command_ttl_seconds aus Text": cfg.PendingCommandTTLSeconds == 300,
		"bark_false_alarm_volume":              cfg.BarkFalseAlarmVolume == 8,
		"trusted_proxies":                      slices.Equal(cfg.TrustedProxies, []string{"127.0.0.1", "::1"}),
		"Hash unverändert":                     cfg.DashboardPasswordHash == src["dashboard_password_hash"],
		"state_dir = der befüllte Ordner":      cfg.StateDir == absOut(t, b.out),
		"listen Standard":                      cfg.Listen == "127.0.0.1:8080",
		"control_socket Standard":              cfg.ControlSocket == config.DefaultControlSocket,
		"keine Probe-Sperre":                   len(cfg.SendGuardKeys) == 0 && cfg.SendGuardUntil == "",
		"bark_key_status":                      cfg.BarkKeyStatus == "adminstatus0001",
		"bark_host":                            cfg.BarkHost == "http://127.0.0.1:9",
	}
	for name, ok := range checks {
		if !ok {
			t.Errorf("%s nicht übernommen", name)
		}
	}
	if !strings.Contains(out, "state_dir") {
		t.Errorf("Zusammenfassung ohne Hinweis auf state_dir:\n%s", out)
	}
}

func absOut(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestFalseAlarmVolumeLikePHP: Fehlt bark_false_alarm_volume (oder ist es
// null), gilt wie in PHP die Lautstärke des Alarms aus config.php.
func TestFalseAlarmVolumeLikePHP(t *testing.T) {
	rows := []struct {
		name string
		mod  func(m map[string]any)
		want int
	}{
		{"fehlt", func(m map[string]any) { delete(m, "bark_false_alarm_volume"); m["bark_alarm_volume"] = 7 }, 7},
		{"null", func(m map[string]any) { m["bark_false_alarm_volume"] = nil; m["bark_alarm_volume"] = 6 }, 6},
		{"beide fehlen", func(m map[string]any) { delete(m, "bark_false_alarm_volume"); delete(m, "bark_alarm_volume") }, 10},
		{"gesetzt", func(m map[string]any) { m["bark_alarm_volume"] = 7 }, 8},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			b := newBench(t)
			b.editConfig(r.mod)
			b.mustRun()
			cfg, err := config.LoadAt(b.outCfg, fixtureNow)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.BarkFalseAlarmVolume != r.want {
				t.Errorf("bark_false_alarm_volume %d, erwartet %d", cfg.BarkFalseAlarmVolume, r.want)
			}
		})
	}
}

// TestScrubRefusesDirtyFolder: --scrub-keys auf einen Ordner, in dem schon
// echte Keys liegen (frühere Übernahme ohne --scrub-keys, die mit --force zur
// Vorfassung würde): Abbruch, bevor etwas geschrieben ist – ein Probe-Server
// könnte sonst auf die Vorfassung zurückfallen.
func TestScrubRefusesDirtyFolder(t *testing.T) {
	b := newBench(t)
	b.mustRun()
	before := checksums(t, b.out)
	cfgBefore, _ := os.ReadFile(b.outCfg)
	_, err := b.run(func(o *Options) { o.Force = true; o.ScrubKeys = true })
	if err == nil || !strings.Contains(err.Error(), "state.json") || !strings.Contains(err.Error(), "leeren Ordner") {
		t.Fatalf("erwartet Abbruch, bekam %v", err)
	}
	after := checksums(t, b.out)
	for p, s := range before {
		if after[p] != s {
			t.Errorf("%s verändert", filepath.Base(p))
		}
	}
	if len(after) != len(before) {
		t.Errorf("Dateien im neuen Ordner: vorher %d, nachher %d", len(before), len(after))
	}
	if cfg, _ := os.ReadFile(b.outCfg); !bytes.Equal(cfg, cfgBefore) {
		t.Error("config.toml verändert")
	}
	b.noConfigTemp()
	// Ein sauberer Ordner (frühere Übernahme mit --scrub-keys) geht mit --force.
	c := newBench(t)
	c.mustRun(func(o *Options) { o.ScrubKeys = true })
	if out := c.mustRun(func(o *Options) { o.ScrubKeys = true; o.Force = true }); !strings.Contains(out, "verblieben: 0") {
		t.Errorf("Zusammenfassung:\n%s", out)
	}
}

// TestUnknownConfigKeyStops:Ein unbekannter Schlüssel in config.json bricht
// ab (data_dir und health_check_url fallen still weg) – außer
// --drop-config-key nennt ihn.
func TestUnknownConfigKeyStops(t *testing.T) {
	for _, key := range []string{"neuer_schluessel", "state_dir"} {
		t.Run(key, func(t *testing.T) {
			b := newBench(t)
			b.editConfig(func(m map[string]any) { m[key] = "x" })
			_, err := b.run()
			if err == nil || !strings.Contains(err.Error(), "„"+key+"“") || !strings.Contains(err.Error(), "--drop-config-key "+key) {
				t.Fatalf("erwartet Abbruch mit dem Schlüssel, bekam %v", err)
			}
			b.nothingWritten()
			out := b.mustRun(func(o *Options) { o.DropConfigKeys = []string{key} })
			if !strings.Contains(out, key+" weggelassen") {
				t.Errorf("Zusammenfassung nennt das Weglassen nicht:\n%s", out)
			}
		})
	}
	t.Run("falscher Typ", func(t *testing.T) {
		b := newBench(t)
		b.editConfig(func(m map[string]any) { m["bark_alarm_title"] = []any{"a"} })
		if _, err := b.run(); err == nil || !strings.Contains(err.Error(), "„bark_alarm_title“") {
			t.Fatalf("erwartet Abbruch, bekam %v", err)
		}
		b.nothingWritten()
	})
	t.Run("weglassen eines bekannten Schlüssels", func(t *testing.T) {
		b := newBench(t)
		if _, err := b.run(func(o *Options) { o.DropConfigKeys = []string{"box_device_id"} }); err == nil {
			t.Fatal("erwartet Abbruch")
		}
		b.nothingWritten()
	})
}

// TestPreflight: Die Vorab-Prüfung liest nur und nennt, was ein Umschalten
// verbietet (Spec §12.5) – Rückgabe 1; sonst 0. Sie nennt die
// Offline-Schwelle.
func TestPreflight(t *testing.T) {
	clean := func(b *bench) {
		b.edit("command_state.json", func(m map[string]any) {
			c := m["current"].(map[string]any)
			c["state"], c["acked_at"], c["ack_result"] = "acked", 1795161020, "executed"
		})
	}
	cases := []struct {
		name string
		mod  func(b *bench)
		want string // "" = nichts verbietet
	}{
		{"gesund", func(b *bench) {}, ""},
		{"Demo-Modus an", func(b *bench) {
			b.writeJSON("demo_mode.json", map[string]any{"enabled": true, "key_id": 1, "key": "annakey0001erfunden", "label": "Anna Probe", "changed_at": 1, "by": "admin"})
		}, "Demo-Modus ist an"},
		{"Befehl wartet", func(b *bench) {
			b.edit("command_state.json", func(m map[string]any) { m["current"].(map[string]any)["state"] = "pending" })
		}, "Befehl 7 (TEST) wartet"},
		{"Befehl ausgeliefert", func(b *bench) {
			b.edit("command_state.json", func(m map[string]any) { m["current"].(map[string]any)["state"] = "delivered" })
		}, "Befehl 7 (TEST) ist ausgeliefert und nicht quittiert"},
		{"Alarm läuft", func(b *bench) {
			b.edit("latest_status.json", func(m map[string]any) { m["alarm_pending"] = "1" })
		}, "alarm_pending=1"},
		{"Stummschaltung überfällig", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) { keyEntry(m, 2)["muted_at"] = 1795161600 - 5*3600 })
		}, "Stummschaltung überfällig: id 4 „Carla Muster“"},
		{"teurer Hash", func(b *bench) {
			b.editConfig(func(m map[string]any) {
				m["dashboard_password_hash"] = strings.Replace(m["dashboard_password_hash"].(string), "$2y$10$", "$2y$14$", 1)
			})
		}, "dashboard_password_hash"},
		{"Übernahme unmöglich", func(b *bench) {
			b.edit("alarm_keys.json", func(m map[string]any) { keyEntry(m, 1)["key"] = "kurz" })
		}, "Bark-Key ungültig"},
		{"ohne Status-Key", func(b *bench) {
			b.editConfig(func(m map[string]any) { m["bark_key_status"] = "" })
		}, "bark_key_status"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			clean(b)
			c.mod(b)
			var out bytes.Buffer
			forbidden, err := Preflight(b.opts(), &out)
			if err != nil {
				t.Fatal(err)
			}
			text := out.String()
			if forbidden != (c.want != "") {
				t.Errorf("verboten = %v:\n%s", forbidden, text)
			}
			if c.want != "" && !strings.Contains(text, c.want) {
				t.Errorf("Ausgabe ohne %q:\n%s", c.want, text)
			}
			if !strings.Contains(text, "Offline-Schwelle: 900 s (15 min)") {
				t.Errorf("Ausgabe ohne Offline-Schwelle:\n%s", text)
			}
			noSecrets(t, "Vorab-Prüfung", text)
			b.nothingWritten()

			var stdout, stderr bytes.Buffer
			code := Main([]string{"--preflight", "--data", b.data, "--config-json", b.cfgJSON},
				Env{Now: func() time.Time { return fixtureNow }}, &stdout, &stderr)
			if want := map[bool]int{false: 0, true: 1}[c.want != ""]; code != want {
				t.Errorf("Main: Rückgabe %d, erwartet %d\n%s%s", code, want, stdout.String(), stderr.String())
			}
		})
	}
}

// TestSendGuardMinutes: --send-guard-minutes schreibt die Probe-Sperre auf
// den Status-Key; ohne gültigen Status-Key Abbruch; außerhalb 1–180 ein
// Aufruffehler.
func TestSendGuardMinutes(t *testing.T) {
	env := Env{Now: func() time.Time { return fixtureNow }}
	b := newBench(t)
	var stdout, stderr bytes.Buffer
	code := Main([]string{"--data", b.data, "--config-json", b.cfgJSON, "--out-state", b.out, "--out-config", b.outCfg,
		"--send-guard-minutes", "90"}, env, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("Rückgabe %d: %s", code, stderr.String())
	}
	cfg, err := config.LoadAt(b.outCfg, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	until := fixtureNow.Add(90 * time.Minute).In(cfg.Location()).Format("2006-01-02 15:04")
	if !slices.Equal(cfg.SendGuardKeys, []string{"adminstatus0001"}) || cfg.SendGuardUntil != until {
		t.Errorf("Probe-Sperre %v bis %q, erwartet [adminstatus0001] bis %q", cfg.SendGuardKeys, cfg.SendGuardUntil, until)
	}
	if _, _, active := cfg.SendGuard(fixtureNow.Add(89 * time.Minute)); !active {
		t.Error("Sperre gilt nicht")
	}
	if !strings.Contains(stdout.String(), "Probe-Sperre bis "+until) {
		t.Errorf("Zusammenfassung ohne Probe-Sperre:\n%s", stdout.String())
	}

	t.Run("ohne Status-Key", func(t *testing.T) {
		b := newBench(t)
		b.editConfig(func(m map[string]any) { m["bark_key_status"] = " " })
		_, err := b.run(func(o *Options) { o.SendGuardMinutes = 90 })
		if err == nil || !strings.Contains(err.Error(), "bark_key_status") {
			t.Fatalf("erwartet Abbruch, bekam %v", err)
		}
		b.nothingWritten()
	})
	for _, n := range []string{"0", "181", "-5", "neunzig"} {
		t.Run("Aufruffehler "+n, func(t *testing.T) {
			b := newBench(t)
			var stdout, stderr bytes.Buffer
			code := Main([]string{"--data", b.data, "--config-json", b.cfgJSON, "--out-state", b.out, "--out-config", b.outCfg,
				"--send-guard-minutes", n}, env, &stdout, &stderr)
			if code != 2 {
				t.Errorf("Rückgabe %d, erwartet 2", code)
			}
			b.nothingWritten()
		})
	}
}

// TestScrubKeys: --scrub-keys ersetzt in allem Geschriebenen jeden Bark-Key
// der alten Daten durch einen erfundenen (derselbe alte Key immer durch
// denselben neuen) und beweist am Ende, dass keiner übrig ist; ids, Namen,
// Stumm-Zustände und Tokens bleiben.
func TestScrubKeys(t *testing.T) {
	plainBench := newBench(t)
	plainBench.writeJSON("demo_mode.json", map[string]any{"enabled": true, "key_id": 4, "key": "carlakey0004erfunden", "label": "Carla Muster", "changed_at": 1, "by": "admin"})
	plainBench.mustRun()
	want := plainBench.state()

	b := newBench(t)
	b.writeJSON("demo_mode.json", map[string]any{"enabled": true, "key_id": 4, "key": "carlakey0004erfunden", "label": "Carla Muster", "changed_at": 1, "by": "admin"})
	// Ein Eintrag aus alter Zeit mit vollem Key im Verlauf.
	f, err := os.OpenFile(filepath.Join(b.data, "commands.log.php"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(f, `{"event":"key_added","by":"admin","label":"Bert Beispiel","key":"bertkey0002erfunden","log_at":1700000000}`)
	_ = f.Close()
	out := b.mustRun(func(o *Options) { o.ScrubKeys = true; o.SendGuardMinutes = 60 })
	got := b.state()

	old := []string{"annakey0001erfunden", "bertkey0002erfunden", "carlakey0004erfunden", "dieterkey0005erfunden",
		"emil_key-0007erfunden", "altkey0099erfunden", "adminstatus0001"}
	files := []string{b.outCfg}
	entries, _ := os.ReadDir(b.out)
	for _, e := range entries {
		files = append(files, filepath.Join(b.out, e.Name()))
	}
	for _, p := range files {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range old {
			if bytes.Contains(data, []byte(k)) {
				t.Errorf("%s enthält einen alten Key (%s)", filepath.Base(p), model.MaskKey(k))
			}
		}
	}
	seen := map[string]bool{}
	for i, r := range got.Recipients {
		w := want.Recipients[i]
		if r.ID != w.ID || r.Label != w.Label || r.Muted != w.Muted || r.MutePermanent != w.MutePermanent ||
			r.MuteVolume != w.MuteVolume || (w.ID != 2 && r.MuteToken != w.MuteToken) {
			t.Errorf("Empfänger %d verändert: %+v statt %+v", i+1, r, w)
		}
		if !strings.HasPrefix(r.Key, "probekey") || seen[r.Key] {
			t.Errorf("Empfänger %d: Key nicht ersetzt oder doppelt", i+1)
		}
		seen[r.Key] = true
	}
	if got.Demo.KeyID != 4 || got.Demo.Key != recipient(t, got, 4).Key {
		t.Errorf("Demo-Empfänger zeigt nicht mehr auf dieselbe Person: %+v", got.Demo)
	}
	cfg, err := config.LoadAt(b.outCfg, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BarkKeysAlarm[0] != recipient(t, got, 1).Key {
		t.Errorf("Key aus bark_keys_alarm anders ersetzt als derselbe Key der Liste")
	}
	if !strings.HasPrefix(cfg.BarkKeyStatus, "probekey") || !slices.Equal(cfg.SendGuardKeys, []string{cfg.BarkKeyStatus}) {
		t.Errorf("Status-Key/Probe-Sperre nicht ersetzt")
	}
	if !strings.Contains(out, "Bark-Keys ersetzt: 6, verblieben: 0") {
		t.Errorf("Zusammenfassung ohne das Ergebnis des Ersetzens:\n%s", out)
	}
}

// FuzzLenientList: Was immer in alarm_keys.json steht – die Übernahme stürzt
// nicht ab, und was sie annimmt, ist ein gültiger Zustand.
func FuzzLenientList(f *testing.F) {
	raw, err := os.ReadFile(filepath.Join(fixtureRoot, "data", "alarm_keys.json.php"))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(stripGuard(raw))
	f.Add([]byte(`{"keys":{"3":{"id":"3","key":"abcde","muted":"0","mute_token":12345678}}}`))
	f.Add([]byte(`{"keys":[{"id":1.9,"key":" abcde\n","mute_volume":"99x","mute_permanent":"0"},null,[],"x"]}`))
	f.Add([]byte(`{"version":"1e3","next_id":-4,"keys":[]}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := decodeJSON(data)
		if err != nil {
			return
		}
		top, ok := v.(*object)
		if !ok || !keysStateValid(top) {
			return
		}
		r, err := recipientsFrom(top, drops{ids: map[int]bool{}, pos: map[int]bool{}, used: map[string]bool{}})
		if err != nil {
			return
		}
		st := model.NewState()
		st.NextID = r.maxID + 1
		st.Recipients = r.list
		if err := st.Validate(); err != nil {
			t.Fatalf("angenommene Liste ungültig: %v", err)
		}
	})
}

// Aus dem alten Ordner liest die Übernahme nur gewöhnliche Dateien bis zu
// einer Größe (Prüfung B-11): Ein Verweis, eine Pipe, ein Gerät oder ein
// Ordner an der Stelle einer Datei, oder eine zu große Datei, bricht ab,
// bevor irgendetwas geschrieben ist – eine Pipe hielte sie sonst an, ein
// Verweis auf /dev/zero füllte den Speicher. Ebenso config.json.
func TestImportReadsOnlyRegularFiles(t *testing.T) {
	t.Run("Ordner statt Datei", func(t *testing.T) {
		b := newBench(t)
		b.remove("watcher_seen.json")
		if err := os.Mkdir(filepath.Join(b.data, "watcher_seen.json.php"), 0o700); err != nil {
			t.Fatal(err)
		}
		out, err := b.run()
		if err == nil || !strings.Contains(err.Error(), "watcher_seen.json.php") || !strings.Contains(err.Error(), "keine gewöhnliche Datei") {
			t.Fatalf("erwartet Abbruch, bekam %v\n%s", err, out)
		}
		b.nothingWritten()
	})
	t.Run("Verweis", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Verweise brauchen unter Windows Sonderrechte")
		}
		b := newBench(t)
		target := filepath.Join(b.src, "anderswo.php")
		copyFile(t, filepath.Join(b.data, "command_state.json.php"), target)
		b.remove("command_state.json")
		if err := os.Symlink(target, filepath.Join(b.data, "command_state.json.php")); err != nil {
			t.Fatal(err)
		}
		out, err := b.run()
		if err == nil || !strings.Contains(err.Error(), "command_state.json.php") || !strings.Contains(err.Error(), "keine gewöhnliche Datei") {
			t.Fatalf("erwartet Abbruch, bekam %v\n%s", err, out)
		}
		b.nothingWritten()
	})
	t.Run("zu groß", func(t *testing.T) {
		oldJSON, oldHist := maxJSONBytes, maxHistoryBytes
		t.Cleanup(func() { maxJSONBytes, maxHistoryBytes = oldJSON, oldHist })
		for _, tc := range []struct{ name, file string }{
			{"JSON", "watchdog_state.json.php"},
			{"Verlauf", "commands.log.php"},
		} {
			b := newBench(t)
			fi, err := os.Stat(filepath.Join(b.data, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			maxJSONBytes, maxHistoryBytes = oldJSON, oldHist
			if tc.name == "JSON" {
				maxJSONBytes = fi.Size() - 1
			} else {
				maxHistoryBytes = fi.Size() - 1
			}
			out, err := b.run()
			if err == nil || !strings.Contains(err.Error(), tc.file) || !strings.Contains(err.Error(), "zu groß") {
				t.Fatalf("%s: erwartet Abbruch, bekam %v\n%s", tc.name, err, out)
			}
			b.nothingWritten()
		}
		// Genau an der Grenze: angenommen.
		maxJSONBytes, maxHistoryBytes = oldJSON, oldHist
		b := newBench(t)
		fi, err := os.Stat(filepath.Join(b.data, "watchdog_state.json.php"))
		if err != nil {
			t.Fatal(err)
		}
		maxJSONBytes = max(fi.Size(), maxConfigJSONSize(t, b))
		b.mustRun()
	})
	t.Run("config.json kein gewöhnliche Datei", func(t *testing.T) {
		b := newBench(t)
		dir := filepath.Join(b.src, "ordner.json")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		out, err := b.run(func(o *Options) { o.ConfigJSON = dir })
		if err == nil || !strings.Contains(err.Error(), "keine gewöhnliche Datei") {
			t.Fatalf("erwartet Abbruch, bekam %v\n%s", err, out)
		}
		b.nothingWritten()
	})
}

// maxConfigJSONSize: die größte Datei unter den JSON-Dateien des alten
// Ordners und config.json (damit die Grenze im Test genau an ihr liegt).
func maxConfigJSONSize(t *testing.T, b *bench) int64 {
	t.Helper()
	var m int64
	entries, err := os.ReadDir(b.data)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "commands.log") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		m = max(m, fi.Size())
	}
	fi, err := os.Stat(b.cfgJSON)
	if err != nil {
		t.Fatal(err)
	}
	return max(m, fi.Size())
}

// TestOutputIsTerminalSafe: Was import-php ausgibt (Zusammenfassung,
// Vorab-Prüfung, Abbruch), liest root im Terminal. Namen aus der
// Empfängerliste und andere Texte aus den alten Dateien kommen dort ohne
// Steuerzeichen, C1, Richtungszeichen und Zeilentrenner an – und schieben
// keine eigene Zeile ein (Nachprüfung RR-4).
func TestOutputIsTerminalSafe(t *testing.T) {
	const evil = "Anna\U0000202e\x1b[31m\nEINGESCHOBEN\U00002028x\U0000200f\U0000061c\U00000085\U00002066"
	unsafe := func(what, s string) {
		t.Helper()
		for _, r := range s {
			if (r < 0x20 && r != '\n') || r == 0x7f || (r >= 0x80 && r <= 0x9f) ||
				unicode.Is(unicode.Bidi_Control, r) || r == 0x2028 || r == 0x2029 {
				t.Errorf("%s: Zeichen %U in der Ausgabe:\n%q", what, r, s)
				return
			}
		}
		for _, l := range strings.Split(s, "\n") {
			if strings.HasPrefix(l, "EINGESCHOBEN") {
				t.Errorf("%s: eingeschobene Zeile:\n%s", what, s)
			}
		}
		if !strings.Contains(s, "Anna") {
			t.Errorf("%s: der Name fehlt:\n%s", what, s)
		}
	}
	env := Env{Now: func() time.Time { return fixtureNow }}
	demoOn := func(b *bench) {
		b.edit("alarm_keys.json", func(m map[string]any) {
			keyEntry(m, 0)["label"] = evil
			delete(keyEntry(m, 0), "mute_token")
		})
		b.writeJSON("demo_mode.json", map[string]any{"enabled": true, "key_id": 1, "key": "annakey0001erfunden",
			"label": evil, "changed_at": 1, "by": "admin"})
	}

	// Zusammenfassung: Demo-Empfänger und neues Stumm-Token mit Namen.
	b := newBench(t)
	demoOn(b)
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"--data", b.data, "--config-json", b.cfgJSON, "--out-state", b.out, "--out-config", b.outCfg},
		env, &stdout, &stderr); code != 0 {
		t.Fatalf("Main: Rückgabe %d\n%s%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "Demo-Modus: an (id 1") {
		t.Errorf("Zusammenfassung ohne Demo-Empfänger:\n%s", stdout.String())
	}
	unsafe("Zusammenfassung", stdout.String())
	// Ebenso, wenn Run selbst aufgerufen wird (ohne Main davor).
	b = newBench(t)
	demoOn(b)
	unsafe("Zusammenfassung über Run", b.mustRun())

	// Vorab-Prüfung: der Demo-Modus verbietet, mit Namen.
	b = newBench(t)
	demoOn(b)
	stdout.Reset()
	stderr.Reset()
	if code := Main([]string{"--preflight", "--data", b.data, "--config-json", b.cfgJSON}, env, &stdout, &stderr); code != 1 {
		t.Fatalf("Vorab-Prüfung: Rückgabe %d\n%s%s", code, stdout.String(), stderr.String())
	}
	unsafe("Vorab-Prüfung", stdout.String())

	// Abbruch: ein ungültiger Key, der Name steht in der Meldung (stderr).
	b = newBench(t)
	b.edit("alarm_keys.json", func(m map[string]any) {
		keyEntry(m, 0)["label"] = evil
		keyEntry(m, 0)["key"] = "kurz"
	})
	stdout.Reset()
	stderr.Reset()
	if code := Main([]string{"--data", b.data, "--config-json", b.cfgJSON, "--out-state", b.out, "--out-config", b.outCfg},
		env, &stdout, &stderr); code != 1 {
		t.Fatalf("Abbruch: Rückgabe %d\n%s%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "Bark-Key ungültig") {
		t.Errorf("Abbruch ohne Grund:\n%s", stderr.String())
	}
	unsafe("Abbruch", stderr.String())
	b.nothingWritten()
}
