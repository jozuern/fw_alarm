package phpimport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
)

// goOnlyKeys gibt es nur in der Go-Fassung – in einer config.php stehen sie
// nie (state_dir wird der befüllte Ordner, listen und control_socket
// bekommen ihre Standards, die
// Probe-Sperre setzt nur --send-guard-minutes).
var goOnlyKeys = map[string]bool{
	"send_guard_keys": true, "send_guard_until": true, "state_dir": true, "listen": true,
	"control_socket": true, "check_interval_seconds": true,
}

// droppedKeys fallen still weg: Die Go-Fassung braucht sie nicht (Spec §6.8).
var droppedKeys = map[string]bool{"data_dir": true, "health_check_url": true}

// phpConfig ist die gelesene config.php (als JSON).
type phpConfig struct {
	cfg       *config.Config // die Werte aus PHP, sonst die Standards
	oldAlarm  []string       // die alte Not-Liste bark_keys_alarm, wie eingetragen
	alarmSet  bool           // stand bark_keys_alarm überhaupt darin?
	statusKey string         // bark_key_status ohne Leerraum außen
}

// configFields: die Schlüssel der Konfiguration mit ihrem Feld.
func configFields() map[string]reflect.StructField {
	t := reflect.TypeFor[config.Config]()
	m := map[string]reflect.StructField{}
	for i := range t.NumField() {
		if name := t.Field(i).Tag.Get("toml"); name != "" {
			m[name] = t.Field(i)
		}
	}
	return m
}

// defaultConfig: die Standardwerte (über den Leser selbst, damit sie genau
// die sind, die ein fehlender Schlüssel bekommt).
func defaultConfig(now time.Time) (*config.Config, error) {
	return config.ParseAt([]byte("state_dir = \""+config.DefaultStateDir+"\"\n"), now)
}

// readConfigJSON liest die als JSON ausgegebene config.php. Jeder Schlüssel
// muss bekannt sein: data_dir und health_check_url fallen still weg, jeder
// andere unbekannte bricht ab, außer --drop-config-key nennt ihn. Die Werte
// werden umgewandelt wie PHP sie liest ((string), (int), Wahrheitswert;
// null = fehlt = Standard); ein Wert, den PHP so nicht sinnvoll läse (eine
// Liste statt eines Texts …), bricht ab – genannt wird nur der Schlüssel.
func readConfigJSON(path string, dropKeys []string, now time.Time) (phpConfig, []string, error) {
	var pc phpConfig
	raw, err := readLimited(path, maxConfigJSONBytes)
	if err != nil {
		return pc, nil, fmt.Errorf("config.json nicht lesbar: %w", err)
	}
	v, err := decodeJSON(raw)
	if err != nil {
		return pc, nil, errors.New("config.json ist kein gültiges JSON")
	}
	top, ok := v.(*object)
	if !ok {
		return pc, nil, errors.New("config.json ist kein JSON-Objekt (erwartet: json_encode(require 'config.php'))")
	}
	cfg, err := defaultConfig(now)
	if err != nil {
		return pc, nil, err
	}
	fields := configFields()
	drop := map[string]bool{}
	for _, k := range dropKeys {
		drop[k] = true
	}
	var problems, notes []string
	for _, k := range dropKeys {
		_, known := fields[k]
		switch {
		case !top.has(k):
			problems = append(problems, "--drop-config-key "+k+": steht nicht in config.json")
		case known && !goOnlyKeys[k] || droppedKeys[k]:
			problems = append(problems, "--drop-config-key "+k+": diesen Schlüssel kennt die Go-Fassung – er wird übernommen, nicht weggelassen")
		}
	}
	dv := reflect.ValueOf(cfg).Elem()
	for _, k := range top.keys {
		val := top.m[k]
		f, known := fields[k]
		switch {
		case droppedKeys[k]:
			continue
		case drop[k]:
			notes = append(notes, "Konfiguration: "+k+" weggelassen (--drop-config-key)")
			continue
		case !known || goOnlyKeys[k]:
			problems = append(problems, "unbekannter Schlüssel „"+k+"“ in config.json – weglassen nur mit --drop-config-key "+k)
			continue
		case val == nil:
			continue // PHP: ?? – es gilt der Standard
		}
		if k == "bark_keys_alarm" {
			// Wird durch die Keys der Empfängerliste ersetzt; gemerkt nur für
			// die Zusammenfassung und --scrub-keys.
			pc.alarmSet = true
			if _, items, ok := pairs(val); ok {
				for _, it := range items {
					if s, ok := scalarText(it); ok {
						pc.oldAlarm = append(pc.oldAlarm, s)
					}
				}
			}
			continue
		}
		if err := setLenient(dv.FieldByIndex(f.Index), val); err != nil {
			problems = append(problems, "„"+k+"“ in config.json: "+err.Error())
		}
	}
	if len(problems) > 0 {
		return pc, nil, &RefusalError{Problems: problems}
	}
	// Der einzige Standard in PHP, der von einem anderen Schlüssel abhängt
	// (common.php: bark_false_alarm_volume ?? bark_alarm_volume ?? 10; geprüft
	// über alle "??" mit $config auf beiden Seiten): fehlt er oder ist er null,
	// gilt die Lautstärke des Alarms.
	if top.get("bark_false_alarm_volume") == nil {
		cfg.BarkFalseAlarmVolume = cfg.BarkAlarmVolume
	}
	pc.cfg = cfg
	pc.statusKey = config.TrimPHP(cfg.BarkKeyStatus)
	return pc, notes, nil
}

// setLenient setzt ein Feld der Konfiguration aus einem JSON-Wert, wie PHP
// ihn liest.
func setLenient(dst reflect.Value, v any) error {
	switch dst.Kind() {
	case reflect.String:
		s, ok := scalarText(v)
		if !ok {
			return errors.New("erwartet einen Text")
		}
		dst.SetString(s)
	case reflect.Int:
		switch x := v.(type) {
		case bool:
			dst.SetInt(model.IntOf(x))
		case json.Number, string:
			if !phpNumeric(x) {
				return errors.New("erwartet eine Zahl")
			}
			n := model.IntOf(x)
			if int64(int(n)) != n {
				return errors.New("Zahl zu groß")
			}
			dst.SetInt(n)
		default:
			return errors.New("erwartet eine Zahl")
		}
	case reflect.Bool:
		if _, ok := scalarText(v); !ok {
			return errors.New("erwartet true oder false")
		}
		dst.SetBool(model.BoolOf(v))
	case reflect.Slice:
		_, items, ok := pairs(v)
		if !ok {
			return errors.New("erwartet eine Liste")
		}
		list := make([]string, 0, len(items))
		for _, it := range items {
			s, ok := scalarText(it)
			if !ok {
				return errors.New("erwartet eine Liste von Texten")
			}
			list = append(list, s)
		}
		dst.Set(reflect.ValueOf(list))
	default:
		return fmt.Errorf("Feld der Art %s", dst.Kind())
	}
	return nil
}

// finishConfig schreibt die Konfiguration fertig: bark_keys_alarm = die Keys
// der übernommenen Empfängerliste (die Not-Liste wird aufgefrischt, Spec §9),
// bark_key_status wie gelesen (ggf. ersetzt), die Probe-Sperre, wenn
// gewünscht, state_dir = der Ordner, der eben befüllt wird (beim Umschalten
// ist das der Standard; bei der Probe zeigt die Datei so nie auf den echten
// Ordner). Geschrieben mit config.Write; das Ergebnis muss sich wieder laden
// lassen und dabei genau dieselben Werte ergeben.
func finishConfig(pc phpConfig, alarmKeys []string, statusKey string, guardMinutes int, stateDir string, now time.Time) ([]byte, *config.Config, error) {
	c := *pc.cfg
	c.StateDir = stateDir
	c.BarkKeysAlarm = slices.Clone(alarmKeys)
	c.BarkKeyStatus = statusKey
	if guardMinutes > 0 {
		c.SendGuardKeys = []string{statusKey}
		// Abgeschnitten auf die Minute: höchstens so lang wie verlangt.
		c.SendGuardUntil = now.Add(time.Duration(guardMinutes) * time.Minute).In(pc.cfg.Location()).Format("2006-01-02 15:04")
	}
	first, err := config.ParseAt(config.Write(&c), now)
	if err != nil {
		return nil, nil, fmt.Errorf("die geschriebene config.toml wäre fehlerhaft: %w", err)
	}
	data := config.Write(first)
	again, err := config.ParseAt(data, now)
	if err != nil {
		return nil, nil, fmt.Errorf("die geschriebene config.toml wäre fehlerhaft: %w", err)
	}
	if !bytes.Equal(config.Write(again), data) {
		return nil, nil, errors.New("die geschriebene config.toml lädt nicht zu denselben Werten")
	}
	return data, again, nil
}

// trimmedKeys: die Einträge einer Liste ohne Leerraum außen, ohne leere.
func trimmedKeys(list []string) []string {
	var out []string
	for _, k := range list {
		if k = strings.Trim(k, " \t\n\r\x00\x0b"); k != "" {
			out = append(out, k)
		}
	}
	return out
}
