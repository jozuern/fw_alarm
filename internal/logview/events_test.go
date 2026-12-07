package logview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"fwalarm/internal/model"
)

// Die Tabelle in sich: jedes Ereignis aus model.AllEvents hat genau eine
// Zeile und umgekehrt; Kategorien, Typen und Felder sind wohlgeformt; die
// Regeln, an denen etwas hängt, stehen ausdrücklich da.
func TestEventTableComplete(t *testing.T) {
	for _, name := range model.AllEvents {
		if _, ok := Events[name]; !ok {
			t.Errorf("%s: keine Zeile in der Tabelle", name)
		}
	}
	if len(Events) != len(model.AllEvents) {
		t.Errorf("%d Zeilen, %d Ereignisse in model.AllEvents", len(Events), len(model.AllEvents))
	}
	for name, ev := range Events {
		if !slices.Contains(model.AllEvents, name) {
			t.Errorf("%s: steht nicht in model.AllEvents", name)
		}
		if !slices.Contains([]string{"alarm", "keys", "system", "command"}, ev.Cat) {
			t.Errorf("%s: Kategorie %q", name, ev.Cat)
		}
		// Ein Versand-Ereignis steht auch unter "Alarme" ("Letzter Alarm"
		// zeigt nichts, was der Filter Alarme verschwiege).
		if ev.Core && ev.Cat != "alarm" {
			t.Errorf("%s: Versand-Ereignis außerhalb der Kategorie alarm", name)
		}
		seen := map[string]bool{"at": true, "event": true}
		for _, f := range ev.Fields {
			if seen[f.Name] || f.Name == "" {
				t.Errorf("%s: Feld %q doppelt, leer oder at/event", name, f.Name)
			}
			seen[f.Name] = true
			if !slices.Contains([]string{"str", "int", "bool"}, f.Type) {
				t.Errorf("%s.%s: Typ %q", name, f.Name, f.Type)
			}
			if f.Path == "" || strings.HasPrefix(f.Path, ".") || strings.HasSuffix(f.Path, ".") || strings.Contains(f.Path, "..") {
				t.Errorf("%s.%s: Pfad %q", name, f.Name, f.Path)
			}
			if f.Optional && f.Default != nil {
				t.Errorf("%s.%s: optional mit Standard – der Standard gälte nie", name, f.Name)
			}
		}
	}

	// demo_repaired schreibt der Go-Server nicht mehr, alte Einträge zeigt er
	// weiter (Spec §7).
	if ev, ok := Events[model.EvDemoRepaired]; !ok || ev.Cat != "system" || len(ev.Fields) != 0 {
		t.Errorf("demo_repaired: %+v %v", ev, ok)
	}
	// Ein Relaisalarm ohne source stammt von vor der Unterscheidung: relay.
	if f := fieldOf(t, model.EvRelayAlarm, "source"); f.Default != "relay" || f.Optional {
		t.Errorf("relay_alarm.source: %+v", f)
	}
	// Nur für den Admin – genau diese.
	var admin []string
	for name, ev := range Events {
		if ev.Admin {
			admin = append(admin, name)
		}
	}
	slices.Sort(admin)
	if want := []string{model.EvNotifyChanged, model.EvPasskeyAdded, model.EvPasskeyRemoved, model.EvSettingChanged,
		model.EvStateRewound}; !slices.Equal(admin, want) {
		t.Errorf("nur für den Admin: %v, erwartet %v", admin, want)
	}
	// Die Versand-Ereignisse – genau diese.
	var core []string
	for name, ev := range Events {
		if ev.Core {
			core = append(core, name)
		}
	}
	slices.Sort(core)
	if want := []string{model.EvFalseAlarm, model.EvFalseAlarmStarted, model.EvNasAlarm, model.EvNasAlarmStarted,
		model.EvRelayAlarm, model.EvSendInterrupted}; !slices.Equal(core, want) {
		t.Errorf("Versand-Ereignisse: %v, erwartet %v", core, want)
	}
	if ev := Events[model.EvStateRewound]; ev.Cat != "system" {
		t.Errorf("state_rewound: Kategorie %q", ev.Cat)
	}
	// "demo" fehlt bei Alt-Einträgen – dann erkennt die Oberfläche den
	// Modus am Text; ein Standard wäre eine Behauptung.
	for _, name := range []string{model.EvNasAlarmStarted, model.EvFalseAlarmStarted, model.EvNasAlarm, model.EvFalseAlarm, model.EvSendInterrupted} {
		if f := fieldOf(t, name, "demo"); !f.Optional || f.Type != "bool" {
			t.Errorf("%s.demo: %+v", name, f)
		}
	}
}

// Was nie hinausgeht, steht in keiner Zeile: die Einzelergebnisse eines
// Versands (mit Klartext-Keys), Tokens, Telefonnummern, Passwörter. Keys
// (Feld key/old_key) stehen im Verlauf nur maskiert.
func TestNoSecretFields(t *testing.T) {
	banned := []string{"results", "mute_token", "token", "phone", "password", "csrf", "remote_addr"}
	for name, ev := range Events {
		for _, f := range ev.Fields {
			for _, part := range append(strings.Split(f.Path, "."), f.Name) {
				if slices.Contains(banned, part) {
					t.Errorf("%s.%s: %q geht nie hinaus", name, f.Name, f.Path)
				}
			}
		}
	}
}

func fieldOf(t *testing.T, event, name string) Field {
	t.Helper()
	for _, f := range Events[event].Fields {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("%s: kein Feld %q", event, name)
	return Field{}
}

// Die ganze Tabelle samt Reihenfolge der Ereignisse (model.AllEvents) als
// Vorgabe-Datei: Namen der Ereignisse, Kategorie, Versand-Ereignis, nur für
// den Admin und je Feld Name, Typ, Pfad, optional und Standard. Bis zur
// Aufgabe 37 verglich TestEventTableMatchesPHP die Tabelle mit
// log_event_types() in common.php; die Datei ist der Stand, der dort gleich
// war. Neu schreiben (nur, wenn eine Änderung gewollt ist):
//
//	FW_WRITE_GOLDEN=1 go test ./internal/logview -run TestEventTableMatchesGolden
func TestEventTableMatchesGolden(t *testing.T) {
	type field struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Path     string `json:"path"`
		Optional bool   `json:"optional"`
		Default  any    `json:"default"`
	}
	type event struct {
		Event  string  `json:"event"`
		Cat    string  `json:"cat"`
		Core   bool    `json:"core"`
		Admin  bool    `json:"admin"`
		Fields []field `json:"fields"`
	}
	table := []event{}
	for _, name := range model.AllEvents {
		ev := Events[name]
		fields := []field{}
		for _, f := range ev.Fields {
			fields = append(fields, field(f))
		}
		table = append(table, event{name, ev.Cat, ev.Core, ev.Admin, fields})
	}
	raw, err := json.MarshalIndent(table, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw) + "\n"
	path := filepath.Join("testdata", "events.golden.json")
	want, err := os.ReadFile(path)
	if os.Getenv("FW_WRITE_GOLDEN") == "1" && (err != nil || string(want) != got) {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s neu geschrieben", path)
		return
	}
	if err != nil {
		t.Fatalf("%v (schreiben mit FW_WRITE_GOLDEN=1)", err)
	}
	if string(want) != got {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := range max(len(gl), len(wl)) {
			var g, w string
			if i < len(gl) {
				g = gl[i]
			}
			if i < len(wl) {
				w = wl[i]
			}
			if g != w {
				t.Fatalf("Tabelle weicht von %s ab (Zeile %d):\n Go:    %q\n Datei: %q\n(neu schreiben mit FW_WRITE_GOLDEN=1, wenn die Änderung gewollt ist)", path, i+1, g, w)
			}
		}
	}
}
