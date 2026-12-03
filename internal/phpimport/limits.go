package phpimport

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// Was die Übernahme liest (Prüfung B-11): nur gewöhnliche Dateien – kein
// Verweis, keine Pipe, kein Gerät, kein Ordner – und jede nur bis zu einer
// Größe. Eine Pipe im alten Ordner hielte die Übernahme (und damit das
// Umschalten) an, ein Verweis auf /dev/zero füllte den Speicher. Geprüft
// wird zweimal: vorab alle Dateien, die sie liest (checkOldFiles – ein
// Abbruch, bevor irgendetwas gelesen oder geschrieben ist), und beim Lesen
// selbst (readLimited: ohne einem Verweis zu folgen, ohne an einer Pipe zu
// warten, nie mehr als die Grenze).

// Grenzen (Variablen nur für die Tests).
var (
	// maxHistoryBytes: commands.log(.1).php – PHP rotiert ab 5 MB.
	maxHistoryBytes int64 = 64 << 20
	// maxJSONBytes: jede andere Laufzeitdatei (einige kB).
	maxJSONBytes int64 = 4 << 20
	// maxConfigJSONBytes: die als JSON ausgegebene config.php.
	maxConfigJSONBytes int64 = 4 << 20
)

// oldFiles: jede Datei des alten Ordners, die die Übernahme liest (ohne
// ".php"), mit ihrer Grenze.
func oldFiles() map[string]int64 {
	m := map[string]int64{"commands.log": maxHistoryBytes, "commands.log.1": maxHistoryBytes}
	for _, name := range []string{"alarm_keys.json", "alarm_keys.json.bak", "demo_mode.json", "demo_mode.json.bak",
		"alarm_keys_version.json", "command_state.json", "app_settings.json", "notify_settings.json",
		"latest_status.json", "alarm_seen.json", "devices_seen.json", "watcher_seen.json", "watchdog_state.json"} {
		m[name] = maxJSONBytes
	}
	return m
}

// checkOldFiles prüft vorab jede Datei, die die Übernahme aus dir liest:
// gewöhnliche Datei und nicht größer als ihre Grenze (fehlen darf sie).
// Sonst ein *RefusalError mit allen Funden, sortiert.
func checkOldFiles(dir string) error {
	var problems []string
	files := oldFiles()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		path := filepath.Join(dir, name+".php")
		fi, err := os.Lstat(path)
		if err != nil {
			continue // fehlt (oder nicht lesbar – das sagt das Lesen selbst)
		}
		if why := fileProblem(fi, files[name]); why != "" {
			problems = append(problems, fmt.Sprintf("%s: %s", name+".php", why))
		}
	}
	if len(problems) > 0 {
		return &RefusalError{Problems: problems}
	}
	return nil
}

// fileProblem: was an fi nicht stimmt ("" = nichts).
func fileProblem(fi os.FileInfo, limit int64) string {
	if !fi.Mode().IsRegular() {
		return "keine gewöhnliche Datei (Verweis, Pipe, Gerät oder Ordner) – nicht gelesen"
	}
	if fi.Size() > limit {
		return fmt.Sprintf("zu groß (%d Bytes, höchstens %d)", fi.Size(), limit)
	}
	return ""
}

// readLimited liest path ganz – nur eine gewöhnliche Datei bis limit Bytes,
// ohne einem Verweis zu folgen und ohne an einer Pipe zu warten
// (openFlags). Fehlt sie, ein Fehler mit fs.ErrNotExist.
func readLimited(path string, limit int64) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if why := fileProblem(fi, limit); why != "" {
		return nil, fmt.Errorf("%s: %s", filepath.Base(path), why)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|openFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err = f.Stat(); err != nil {
		return nil, err
	}
	if why := fileProblem(fi, limit); why != "" {
		return nil, fmt.Errorf("%s: %s", filepath.Base(path), why)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: zu groß (über %d Bytes)", filepath.Base(path), limit)
	}
	return data, nil
}
