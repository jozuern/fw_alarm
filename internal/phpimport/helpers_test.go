package phpimport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/store"
)

// fixtureNow: das "jetzt" des künstlichen Ordners (make.php: 20.11.2026
// 09:00 Europe/Berlin).
var fixtureNow = time.Unix(1795161600, 0)

// fixtureRoot: der künstliche PHP-Datenordner (data/) samt config.json.
const fixtureRoot = "../../tests/backend/fixtures/php-data"

// bench ist ein Lauf auf einer Kopie des künstlichen Ordners.
type bench struct {
	t       *testing.T
	src     string // Kopie: data/ und config.json
	data    string
	cfgJSON string
	out     string // neuer Datenordner (existiert anfangs nicht)
	outCfg  string
}

func newBench(t *testing.T) *bench {
	t.Helper()
	root := t.TempDir()
	b := &bench{t: t, src: filepath.Join(root, "src"), out: filepath.Join(root, "state"), outCfg: filepath.Join(root, "config.toml")}
	b.data = filepath.Join(b.src, "data")
	b.cfgJSON = filepath.Join(b.src, "config.json")
	if err := os.MkdirAll(b.data, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(fixtureRoot, "data"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		copyFile(t, filepath.Join(fixtureRoot, "data", e.Name()), filepath.Join(b.data, e.Name()))
	}
	copyFile(t, filepath.Join(fixtureRoot, "config.json"), b.cfgJSON)
	return b
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (b *bench) opts() Options {
	return Options{DataDir: b.data, ConfigJSON: b.cfgJSON, OutState: b.out, OutConfig: b.outCfg, Now: fixtureNow}
}

// run startet die Übernahme; mod ändert die Angaben.
func (b *bench) run(mod ...func(*Options)) (string, error) {
	b.t.Helper()
	o := b.opts()
	for _, m := range mod {
		m(&o)
	}
	var out bytes.Buffer
	err := Run(o, &out)
	return out.String(), err
}

func (b *bench) mustRun(mod ...func(*Options)) string {
	b.t.Helper()
	out, err := b.run(mod...)
	if err != nil {
		b.t.Fatalf("Übernahme gescheitert: %v\n%s", err, out)
	}
	return out
}

// edit ändert eine Laufzeitdatei des alten Ordners (Guard-Zeile bleibt).
func (b *bench) edit(name string, fn func(m map[string]any)) {
	b.t.Helper()
	path := filepath.Join(b.data, name+".php")
	raw, err := os.ReadFile(path)
	if err != nil {
		b.t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(stripGuard(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		b.t.Fatal(err)
	}
	fn(m)
	b.writeJSON(name, m)
}

func (b *bench) writeJSON(name string, v any) {
	b.t.Helper()
	data, err := json.MarshalIndent(v, "", "    ")
	if err != nil {
		b.t.Fatal(err)
	}
	b.writeRaw(name, "<?php http_response_code(404); exit; ?>\n"+string(data))
}

func (b *bench) writeRaw(name, content string) {
	b.t.Helper()
	if err := os.WriteFile(filepath.Join(b.data, name+".php"), []byte(content), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) remove(name string) {
	b.t.Helper()
	if err := os.Remove(filepath.Join(b.data, name+".php")); err != nil {
		b.t.Fatal(err)
	}
}

// editConfig ändert config.json.
func (b *bench) editConfig(fn func(m map[string]any)) {
	b.t.Helper()
	raw, err := os.ReadFile(b.cfgJSON)
	if err != nil {
		b.t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		b.t.Fatal(err)
	}
	fn(m)
	data, err := json.MarshalIndent(m, "", "    ")
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(b.cfgJSON, data, 0o600); err != nil {
		b.t.Fatal(err)
	}
}

// keyList: die Einträge der Liste in einer mit edit gelesenen alarm_keys.json.
func keyList(m map[string]any) []any { return m["keys"].([]any) }

func keyEntry(m map[string]any, i int) map[string]any { return keyList(m)[i].(map[string]any) }

// state liest die geschriebene state.json streng.
func (b *bench) state() *model.State {
	b.t.Helper()
	st, err := store.CheckState(b.out, store.OSFS())
	if err != nil {
		b.t.Fatal(err)
	}
	return st
}

func (b *bench) runtime() *model.Runtime {
	b.t.Helper()
	raw, err := os.ReadFile(filepath.Join(b.out, "runtime.json"))
	if err != nil {
		b.t.Fatal(err)
	}
	rt, err := model.DecodeRuntime(raw)
	if err != nil {
		b.t.Fatal(err)
	}
	return rt
}

// nothingWritten: weder der neue Ordner noch die config.toml gibt es.
func (b *bench) nothingWritten() {
	b.t.Helper()
	for _, p := range []string{b.out, b.outCfg} {
		if _, err := os.Stat(p); err == nil {
			b.t.Errorf("%s wurde angelegt – erwartet: nichts geschrieben", filepath.Base(p))
		}
	}
	b.noConfigTemp()
}

// noConfigTemp: keine Temp-Datei der config.toml blieb liegen (außer einer
// fremden config.toml.tmp, die ein Test selbst hinlegt).
func (b *bench) noConfigTemp() {
	b.t.Helper()
	left, _ := filepath.Glob(b.outCfg + ".*.tmp")
	if len(left) > 0 {
		b.t.Errorf("Temp-Datei der config.toml liegt noch: %v", left)
	}
}

// secrets: jeder Key, jedes Token und jeder Hash des künstlichen Ordners.
func secrets(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, name := range []string{"alarm_keys.json", "alarm_keys.json.bak"} {
		raw, err := os.ReadFile(filepath.Join(fixtureRoot, "data", name+".php"))
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Keys []struct {
				Key   string `json:"key"`
				Token string `json:"mute_token"`
			} `json:"keys"`
		}
		if err := json.Unmarshal(stripGuard(raw), &m); err != nil {
			t.Fatal(err)
		}
		for _, k := range m.Keys {
			out = append(out, strings.TrimSpace(k.Key))
			if k.Token != "" {
				out = append(out, k.Token)
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(fixtureRoot, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"bark_key_status", "machine_token_sha256", "watcher_token_sha256",
		"dashboard_password_hash", "dashboard_readonly_password_hash"} {
		out = append(out, c[k].(string))
	}
	for _, k := range c["bark_keys_alarm"].([]any) {
		out = append(out, k.(string))
	}
	return out
}

func noSecrets(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range secrets(t) {
		if strings.Contains(text, s) {
			t.Errorf("%s nennt ein Geheimnis (%s…)", what, model.MaskKey(s))
		}
	}
}

// checksums: Inhalt, Größe und Zeit jeder Datei unter dir.
func checksums(t *testing.T, dir string) map[string]string {
	t.Helper()
	sums := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			sums[p] = "dir " + info.Mode().String()
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		h := sha256.Sum256(data)
		sums[p] = hex.EncodeToString(h[:]) + " " + info.ModTime().String() + " " + info.Mode().String()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sums
}

// recipient sucht einen Empfänger nach id.
func recipient(t *testing.T, st *model.State, id int) model.Recipient {
	t.Helper()
	r := st.Find(id)
	if r == nil {
		t.Fatalf("Empfänger id %d fehlt", id)
	}
	return *r
}
