package notify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
)

// Die Tabellen: Arten, Optionen, Möglichkeiten, Standards, Texte.
// Festgehalten in testdata/tables.golden.json – ursprünglich so, wie die
// PHP-Fassung sie ausgab (admin_notify_types und admin_notify_global_specs),
// nach genau den zwei Änderungen, die bewusst anders sind: der Hinweis von
// nas_web (Spec §7) und "config.php" → "config.toml" in den Beschriftungen.
//
// Go wird mit der Datei verglichen; eine gewollte Änderung der Tabellen
// schreibt sie neu (aus Go):
// FW_WRITE_GOLDEN=1 go test ./internal/notify -run TestTablesMatchGolden
func TestTablesMatchGolden(t *testing.T) {
	st := model.NewState()
	st.Recipients = goldenRecipients
	fromGo := func(cfg *config.Config) tables { return goTables(typesFor(cfg), globalSpecsFor(st)) }
	if os.Getenv("FW_WRITE_GOLDEN") == "1" {
		all := map[string]tables{}
		for _, tc := range tableCases {
			all[tc.id] = fromGo(tc.cfg)
		}
		b, _ := json.MarshalIndent(all, "", " ") // nur Text, Wahrheitswerte und Listen – geht immer
		if err := os.WriteFile(goldenPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	golden := readGolden(t)
	if len(golden) != len(tableCases) {
		t.Errorf("%s: %d Fälle, erwartet %d", goldenPath, len(golden), len(tableCases))
	}
	for _, tc := range tableCases {
		t.Run(tc.name, func(t *testing.T) {
			want, ok := golden[tc.id]
			if !ok {
				t.Fatalf("%s fehlt in %s", tc.id, goldenPath)
			}
			if diff := tablesDiff(want, fromGo(tc.cfg)); diff != "" {
				t.Errorf("Go weicht von %s ab (neu schreiben mit FW_WRITE_GOLDEN=1, wenn Go recht hat):\n%s",
					goldenPath, diff)
			}
		})
	}
}

// goldenPath: die festgehaltenen Tabellen, je Fall (tableCases.id).
var goldenPath = filepath.Join("testdata", "tables.golden.json")

// goldenRecipients: die Empfängerliste aller Fälle (Stellvertreter-Wahl).
var goldenRecipients = []model.Recipient{
	{ID: 3, Key: annaKey, Label: "Anna Müller", MuteToken: "annatoken03"},
	{ID: 7, Key: jensKey, Label: "Jens", MuteToken: "jenstoken07"},
}

// tableCases: drei Konfigurationen.
var tableCases = []struct {
	id, name string
	cfg      *config.Config
}{
	{"standards", "Standards",
		&config.Config{OfflineAfterSeconds: 180, WatchdogOfflineAfterSeconds: 600, DemoReminderAfterSeconds: 14400}},
	{"eigene-werte-aussen-waechter", "eigene Werte, Außen-Wächter",
		&config.Config{OfflineAfterSeconds: 240, WatchdogOfflineAfterSeconds: 777, DemoReminderAfterSeconds: 0,
			WatcherTokenSHA256: strings.Repeat("c", 64)}},
	{"groessere-box-schwelle-demo-in-minuten", "größere Box-Schwelle, Demo in Minuten",
		&config.Config{OfflineAfterSeconds: 5400, WatchdogOfflineAfterSeconds: 600, DemoReminderAfterSeconds: 5400}},
}

// readGolden liest testdata/tables.golden.json.
func readGolden(t *testing.T) map[string]tables {
	t.Helper()
	b, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("%v (schreiben mit FW_WRITE_GOLDEN=1)", err)
	}
	var out map[string]tables
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s: %v", goldenPath, err)
	}
	return out
}

// tablesDiff: "" bei Gleichheit, sonst die Zeilen um die erste Abweichung.
func tablesDiff(want, got tables) string {
	wb, _ := json.MarshalIndent(want, "", " ") // nur Text, Wahrheitswerte und Listen – geht immer
	gb, _ := json.MarshalIndent(got, "", " ")
	if string(wb) == string(gb) {
		return ""
	}
	return firstDifference(string(wb), string(gb))
}

// tables ist die Form der Datei: Möglichkeiten als Paare [Wert, Text] in
// ihrer Reihenfolge.
type tables struct {
	Types  []typeRow   `json:"types"`
	Global []optionRow `json:"global"`
}

type typeRow struct {
	Key            string      `json:"key"`
	Label          string      `json:"label"`
	Hint           string      `json:"hint"`
	Important      bool        `json:"important"`
	DefaultEnabled bool        `json:"default_enabled"`
	Options        []optionRow `json:"options"`
}

type optionRow struct {
	Key     string      `json:"key"`
	Label   string      `json:"label"`
	Default string      `json:"default"`
	Choices [][2]string `json:"choices"`
}

func goTables(types []TypeDef, global []OptionDef) tables {
	opts := func(defs []OptionDef) []optionRow {
		out := []optionRow{}
		for _, d := range defs {
			row := optionRow{Key: d.Key, Label: d.Label, Default: d.Default, Choices: [][2]string{}}
			for _, c := range d.Choices {
				row.Choices = append(row.Choices, [2]string{c.Value, c.Text})
			}
			out = append(out, row)
		}
		return out
	}
	var out tables
	for _, d := range types {
		out.Types = append(out.Types, typeRow{Key: d.Key, Label: d.Label, Hint: d.Hint, Important: d.Important,
			DefaultEnabled: d.DefaultEnabled, Options: opts(d.Options)})
	}
	out.Global = opts(global)
	return out
}

// firstDifference zeigt die Zeilen um die erste Abweichung.
func firstDifference(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			from := max(0, i-6)
			return "Datei: …\n" + strings.Join(w[from:min(len(w), i+3)], "\n") + "\nGo: …\n" + strings.Join(g[from:min(len(g), i+3)], "\n")
		}
	}
	return ""
}
