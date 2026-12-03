// Package phpimport ist die einmalige Übernahme der PHP-Daten (fw-alarm
// import-php, Spec §9): Sie liest den Datenordner der PHP-Fassung und die als
// JSON ausgegebene config.php NACHSICHTIG – nur hier im ganzen Programm – und
// schreibt daraus den Zustand der Go-Fassung über die Sicherungs-Funktionen
// von internal/store sowie eine config.toml über config.Write.
//
// Die Übernahme verliert nichts stillschweigend: Lässt sich ein Empfänger,
// sein Key, sein Kurzbefehl-Token, sein Stumm-Zustand oder der
// Demo-Empfänger nicht eins zu eins übernehmen, bricht sie ab, bevor sie
// irgendetwas schreibt, und nennt den Eintrag (ohne Key und Token).
// Weglassen geht nur ausdrücklich (--drop-recipient). Was sie anpasst, steht
// in der Zusammenfassung – nie ein Key, ein Token oder ein Hash.
//
// In den alten Ordner schreibt sie nie: Er wird nur gelesen – nur
// gewöhnliche Dateien bis zu einer Größe (limits.go).
//
// Das Paket wird nach dem Umschalten gelöscht (Aufgabe 37).
package phpimport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"

	"fwalarm/internal/model"
)

// fileStatus: wie read_json_file() eine Datei sah.
type fileStatus int

const (
	fileMissing fileStatus = iota // es gibt sie nicht
	fileOK                        // lesbar, ein Objekt oder eine Liste
	fileCorrupt                   // leer, unlesbar, kein JSON oder kein Objekt/keine Liste
)

// phpDoc ist eine gelesene Laufzeitdatei der PHP-Fassung.
type phpDoc struct {
	status fileStatus
	value  any // *object oder []any (nur bei fileOK)
}

// readPHP liest <name>.php aus dem alten Datenordner wie PHPs
// read_json_file(): Fehlt die Datei, "missing"; ist sie leer, nicht lesbar,
// kein gültiges JSON oder weder Objekt noch Liste (PHP: is_array), "corrupt".
// Die Guard-Zeile ("<?php … ?>") am Anfang wird übersprungen. Nur gelesen.
func readPHP(dir, name string) phpDoc {
	raw, err := readLimited(filepath.Join(dir, name+".php"), maxJSONBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return phpDoc{status: fileMissing}
	}
	if err != nil || len(raw) == 0 {
		return phpDoc{status: fileCorrupt}
	}
	v, err := decodeJSON(stripGuard(raw))
	if err != nil {
		return phpDoc{status: fileCorrupt}
	}
	switch v.(type) {
	case *object, []any:
		return phpDoc{status: fileOK, value: v}
	}
	return phpDoc{status: fileCorrupt}
}

// stripGuard: die erste Zeile weg, wenn die Datei mit "<?php" beginnt (wie
// read_json_file()).
func stripGuard(raw []byte) []byte {
	if !bytes.HasPrefix(raw, []byte("<?php")) {
		return raw
	}
	if i := bytes.IndexByte(raw, '\n'); i >= 0 {
		return raw[i+1:]
	}
	return nil
}

// object ist ein JSON-Objekt mit der Reihenfolge seiner Schlüssel – PHP-Arrays
// sind geordnet (die Felder eines Status-Pushs, eine Liste als Objekt).
// Ein doppelter Schlüssel zählt wie in PHP mit seinem letzten Wert an der
// Stelle seines ersten Auftretens.
type object struct {
	keys []string
	m    map[string]any
}

// get liefert den Wert eines Schlüssels (nil = fehlt oder null).
func (o *object) get(k string) any {
	if o == nil {
		return nil
	}
	return o.m[k]
}

// has: Gibt es den Schlüssel (auch mit null)?
func (o *object) has(k string) bool {
	if o == nil {
		return false
	}
	_, ok := o.m[k]
	return ok
}

// decodeJSON liest genau einen JSON-Wert (Zahlen als json.Number, Objekte als
// *object); Daten danach sind ein Fehler.
func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("Daten nach dem JSON-Wert")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := &object{m: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, ok := kt.(string)
				if !ok {
					return nil, errors.New("Schlüssel ist kein Text")
				}
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				if _, dup := o.m[k]; !dup {
					o.keys = append(o.keys, k)
				}
				o.m[k] = v
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			list := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return list, nil
		}
		return nil, fmt.Errorf("unerwartetes Zeichen %v", t)
	}
	return tok, nil
}

// plain macht aus einem gelesenen Wert die Form, die model.Entry kennt
// (Objekte als map[string]any).
func plain(v any) any {
	switch x := v.(type) {
	case *object:
		m := make(map[string]any, len(x.m))
		for k, val := range x.m {
			m[k] = plain(val)
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = plain(val)
		}
		return out
	}
	return v
}

// entryOf: ein Objekt als model.Entry (für die nachsichtigen Str/Int/Bool,
// die PHPs Umwandlungen nachbilden); false, wenn es kein Objekt ist.
func entryOf(v any) (model.Entry, bool) {
	o, ok := v.(*object)
	if !ok {
		return nil, false
	}
	return model.Entry(plain(o).(map[string]any)), true
}

// pairs liefert die Einträge eines PHP-Arrays in ihrer Reihenfolge: bei
// einem Objekt Schlüssel und Wert, bei einer Liste (PHP schreibt ein Array
// mit den Schlüsseln 0, 1, 2 … als Liste) die Stelle als Schlüssel.
func pairs(v any) (keys []string, vals []any, ok bool) {
	switch x := v.(type) {
	case *object:
		for _, k := range x.keys {
			keys = append(keys, k)
			vals = append(vals, x.m[k])
		}
		return keys, vals, true
	case []any:
		for i, val := range x {
			keys = append(keys, fmt.Sprint(i))
			vals = append(vals, val)
		}
		return keys, vals, true
	}
	return nil, nil, false
}

// phpNumeric: PHPs is_numeric() – eine Zahl oder ein Text, der eine ist
// (Leerraum davor und danach erlaubt).
var numericText = regexp.MustCompile(`^[ \t\n\r\v\f]*[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?[ \t\n\r\v\f]*$`)

func phpNumeric(v any) bool {
	switch x := v.(type) {
	case json.Number:
		return true
	case string:
		return numericText.MatchString(x)
	}
	return false
}

// isInteger: eine JSON-Zahl ohne Komma und Exponent (PHPs is_int nach
// json_decode).
func isInteger(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}
