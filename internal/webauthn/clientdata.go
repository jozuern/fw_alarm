package webauthn

import (
	"bytes"
	"encoding/json"
	"io"
	"unicode/utf8"
)

// clientDataJSON (WebAuthn §5.8.1) lesen – Entwurf §6.1/§6.2, Prüfung
// clientDataParse: gültiges UTF-8, höchstens 4 096 Bytes, genau ein
// JSON-Objekt (danach nur Leerraum), `type`, `challenge` und `origin` als
// Texte vorhanden. `crossOrigin` (Wahrheitswert) und `topOrigin` (Text)
// dürfen fehlen; stehen sie da, müssen sie diese Art haben – auch null
// zählt als falsche Art. Unbekannte Einträge werden übergangen.
//
// Bewusst nicht über json.Unmarshal in eine Struktur: Das behielte bei
// doppelten Schlüsseln still den letzten (ein clientData sagte dann zwei
// Dinge), ließe null als leeren Text durch und vergliche Schlüssel ohne
// Rücksicht auf Groß- und Kleinschreibung. Der Leser geht deshalb die
// Einträge der obersten Ebene einzeln durch; Schlüssel zählen nach dem
// Auflösen der Escapes (`"typ\u0065"` ist `type`) und genau so geschrieben.

const clientDataMaxLen = 4096

// clientData sind die Einträge von clientDataJSON, die die Prüfungen lesen.
// CrossOrigin und TopOrigin sind nil, wenn sie fehlen.
type clientData struct {
	Type, Challenge, Origin string
	CrossOrigin             *bool
	TopOrigin               *string
}

// parseClientData liest clientDataJSON; bei einem Fehler (CheckError
// clientDataParse) ist das Ergebnis leer.
func parseClientData(b []byte) (clientData, error) {
	cd, ok := readClientData(b)
	if !ok {
		return clientData{}, CheckError{Check: checkClientDataParse}
	}
	return cd, nil
}

func readClientData(b []byte) (clientData, bool) {
	if len(b) > clientDataMaxLen || !utf8.Valid(b) {
		return clientData{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return clientData{}, false
	}
	var cd clientData
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return clientData{}, false
		}
		key, ok := tok.(string)
		if !ok {
			return clientData{}, false
		}
		switch key {
		case "type", "challenge", "origin", "crossOrigin", "topOrigin":
		default:
			// Unbekannt: den Wert lesen (er muss gültiges JSON sein) und
			// übergehen.
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return clientData{}, false
			}
			continue
		}
		if seen[key] {
			return clientData{}, false
		}
		seen[key] = true
		// Die bekannten Einträge sind einfache Werte: Token liefert sie
		// fertig (Text als string, Wahrheitswert als bool); ein Objekt oder
		// eine Liste ist ein Trennzeichen und damit falsch.
		val, err := dec.Token()
		if err != nil {
			return clientData{}, false
		}
		switch key {
		case "crossOrigin":
			v, ok := val.(bool)
			if !ok {
				return clientData{}, false
			}
			cd.CrossOrigin = &v
			continue
		case "topOrigin":
			v, ok := val.(string)
			if !ok {
				return clientData{}, false
			}
			cd.TopOrigin = &v
			continue
		}
		s, ok := val.(string)
		if !ok {
			return clientData{}, false
		}
		switch key {
		case "type":
			cd.Type = s
		case "challenge":
			cd.Challenge = s
		case "origin":
			cd.Origin = s
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return clientData{}, false
	}
	// Danach nur noch Leerraum.
	if _, err := dec.Token(); err != io.EOF {
		return clientData{}, false
	}
	if !seen["type"] || !seen["challenge"] || !seen["origin"] {
		return clientData{}, false
	}
	return cd, true
}
