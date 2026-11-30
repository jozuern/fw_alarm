package phpimport

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"fwalarm/internal/model"
)

// scrubber ersetzt für --scrub-keys (die Probe auf einer Kopie) jeden
// Bark-Key der alten Daten durch einen erfundenen: derselbe alte Key immer
// durch denselben neuen (probekey00001 …).
type scrubber struct {
	m   map[string]string
	old []string // jeder alte Key, der ersetzt werden muss, wo er auch steht
}

func newScrubber(old []string) *scrubber {
	s := &scrubber{m: map[string]string{}}
	for _, k := range old {
		if model.ValidKey(k) && !slices.Contains(s.old, k) {
			s.old = append(s.old, k)
		}
	}
	// Längere zuerst: ein kurzer Key, der in einem längeren steckt, zerlegte
	// ihn sonst.
	slices.SortFunc(s.old, func(a, b string) int { return len(b) - len(a) })
	return s
}

// key liefert den neuen Key zu einem alten.
func (s *scrubber) key(old string) string {
	if n, ok := s.m[old]; ok {
		return n
	}
	n := fmt.Sprintf("probekey%05d", len(s.m)+1)
	s.m[old] = n
	if !slices.Contains(s.old, old) {
		s.old = append(s.old, old)
		slices.SortFunc(s.old, func(a, b string) int { return len(b) - len(a) })
	}
	return n
}

// text ersetzt jeden alten Key in einem Text.
func (s *scrubber) text(t string) string {
	for _, k := range s.old {
		if strings.Contains(t, k) {
			t = strings.ReplaceAll(t, k, s.key(k))
		}
	}
	return t
}

// value ersetzt in jedem Text eines Werts (Objekte, Listen, auch Namen der
// Felder).
func (s *scrubber) value(v any) any {
	switch x := v.(type) {
	case string:
		return s.text(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[s.text(k)] = s.value(val)
		}
		return out
	case model.Entry:
		return model.Entry(s.value(map[string]any(x)).(map[string]any))
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = s.value(val)
		}
		return out
	}
	return v
}

// apply ersetzt die Keys in Zustand, Laufzeitdaten und Verlauf.
func (s *scrubber) apply(im *imported) {
	for i := range im.state.Recipients {
		im.state.Recipients[i].Key = s.key(im.state.Recipients[i].Key)
	}
	if im.state.Demo.Key != "" {
		im.state.Demo.Key = s.key(im.state.Demo.Key)
	}
	if b := im.runtime.Box; b != nil {
		for i := range b.Fields {
			b.Fields[i].Name, b.Fields[i].Value = s.text(b.Fields[i].Name), s.text(b.Fields[i].Value)
		}
		b.RemoteAddr = s.text(b.RemoteAddr)
	}
	for _, h := range []*historyFile{&im.hist, &im.hist1} {
		for i, e := range h.entries {
			h.entries[i] = s.value(e).(model.Entry)
		}
	}
}

// findOld sucht jeden alten Key als Text in jeder Datei des neuen Ordners
// und in der config.toml; liefert die Dateien, in denen einer steht.
func findOld(old []string, dir string, more ...string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := slices.Clone(more)
	for _, e := range entries {
		// server.lock ist leer und gesperrt (Windows ließe es nicht lesen).
		if e.Type().IsRegular() && e.Name() != "server.lock" {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	var hits []string
	for _, p := range files {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		for _, k := range old {
			if bytes.Contains(data, []byte(k)) {
				hits = append(hits, filepath.Base(p))
				break
			}
		}
	}
	return hits, nil
}

// oldKeys: jeder Bark-Key der alten Daten – beide Listen, beide
// Demo-Dateien, Not-Liste und Status-Key der Konfiguration (für den Beweis
// nach --scrub-keys).
func oldKeys(dir string, pc phpConfig, rr recipientsRead) []string {
	keys := slices.Clone(rr.oldKeys)
	for _, name := range []string{"alarm_keys.json", "alarm_keys.json.bak"} {
		if o, ok := readPHP(dir, name).value.(*object); ok {
			_, items, _ := pairs(o.get("keys"))
			for _, it := range items {
				if e, ok := entryOf(it); ok {
					keys = append(keys, strings.Trim(e.Str("key"), " \t\n\r\x00\x0b"))
				}
			}
		}
	}
	for _, name := range []string{"demo_mode.json", "demo_mode.json.bak"} {
		if e, ok := entryOf(readPHP(dir, name).value); ok {
			keys = append(keys, strings.Trim(e.Str("key"), " \t\n\r\x00\x0b"))
		}
	}
	keys = append(keys, trimmedKeys(pc.oldAlarm)...)
	keys = append(keys, pc.statusKey)
	var out []string
	for _, k := range keys {
		if model.ValidKey(k) && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}
