package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Umstellungen älterer Schemata (Spec §6.3): je Dokument eine Tabelle, der
// Schlüssel n hebt ein Dokument von Schema n auf n+1 (Bytes rein, Bytes
// raus), bis zu seiner eigenen Nummer (model.StateSchema,
// model.RuntimeSchema, model.SessionsSchema, model.PasskeysSchema). Heute
// trägt nur sessions.json Schema 2 (passkey_id, Passkey-Spec §8.2);
// state.json, runtime.json und passkeys.json tragen Schema 1, ihre Tabellen
// sind leer. Ein neues Feld braucht ein neues Schema dieses Dokuments und
// hier seine Umstellung – der strenge Leser lehnt ein fehlendes Feld ab.
//
// Vor dem Anheben von state.json wird das Original einmal als
// state.schema-<n>.json abgelegt (open.go). Ein flüchtiges Dokument, dessen
// älteres Schema keine Umstellung hat, wird verworfen wie ein unlesbares;
// ein angehobenes wird beim Start gleich wieder gesichert (volatile_open.go).
// passkeys.json ohne Umstellung zählt als kaputt: Passkeys sind für den Lauf
// aus, die Datei bleibt unberührt (passkeys.go).
var (
	stateMigrations    = map[int]func([]byte) ([]byte, error){}
	runtimeMigrations  = map[int]func([]byte) ([]byte, error){}
	sessionsMigrations = map[int]func([]byte) ([]byte, error){
		1: sessionsOneToTwo,
	}
	passkeysMigrations = map[int]func([]byte) ([]byte, error){}
)

// lift hebt data Schritt für Schritt von Schema from auf target. Fehlt eine
// Stufe oder scheitert sie, ist das Dokument nicht lesbar.
func lift(table map[int]func([]byte) ([]byte, error), data []byte, from, target int) ([]byte, error) {
	for n := from; n < target; n++ {
		step, ok := table[n]
		if !ok {
			return nil, fmt.Errorf("keine Umstellung von Schema %d auf %d", n, n+1)
		}
		next, err := step(data)
		if err != nil {
			return nil, fmt.Errorf("Umstellung von Schema %d auf %d: %w", n, n+1, err)
		}
		data = next
	}
	return data, nil
}

// sessionsOneToTwo hebt sessions.json von Schema 1 auf 2 (Passkey-Spec
// §8.2): Jede Sitzung bekommt am Ende "passkey_id": "" (mit Passwort
// angemeldet), schema wird 2 – niemand wird abgemeldet. Alles andere bleibt
// Byte für Byte und in seiner Reihenfolge, auch Doppeltes und Unbekanntes:
// Was der strenge Leser im Schema 1 abgelehnt hätte, lehnt er so auch nach
// dem Anheben ab. Selbst prüft die Umstellung nur die Gestalt (ein Objekt
// mit der Tabelle "sessions", jede Sitzung ein Objekt).
func sessionsOneToTwo(data []byte) ([]byte, error) {
	top, err := objectFields(data)
	if err != nil {
		return nil, err
	}
	found := false
	for i := range top {
		switch top[i].key {
		case "schema":
			top[i].value = json.RawMessage("2")
		case "sessions":
			found = true
			entries, err := objectFields(top[i].value)
			if err != nil {
				return nil, fmt.Errorf("Feld \"sessions\": %w", err)
			}
			for j := range entries {
				fields, err := objectFields(entries[j].value)
				if err != nil {
					return nil, fmt.Errorf("Feld \"sessions[%s]\": %w", entries[j].key, err)
				}
				fields = append(fields, rawField{key: "passkey_id", value: json.RawMessage(`""`)})
				entries[j].value = writeObject(fields)
			}
			top[i].value = writeObject(entries)
		}
	}
	if !found {
		return nil, errors.New("Feld \"sessions\": fehlt")
	}
	return writeObject(top), nil
}

// rawField ist ein Feld eines JSON-Objekts mit seinem Wert, wie er dasteht.
type rawField struct {
	key   string
	value json.RawMessage
}

// objectFields zerlegt ein JSON-Objekt in seine Felder – in ihrer
// Reihenfolge, doppelte Namen eingeschlossen (eine Go-Tabelle verlöre
// beides). Kein Objekt oder Daten danach: Fehler.
func objectFields(data []byte) ([]rawField, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("kein Objekt")
	}
	var out []rawField
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, errors.New("Name eines Felds ist kein Text")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		out = append(out, rawField{key: key, value: value})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("Daten nach dem Objekt")
	}
	return out, nil
}

// writeObject schreibt die Felder wieder als JSON-Objekt (kompakt, die
// Werte unverändert).
func writeObject(fields []rawField) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(f.key) // ein Text lässt sich immer schreiben
		b.Write(name)
		b.WriteByte(':')
		b.Write(f.value)
	}
	b.WriteByte('}')
	return b.Bytes()
}
