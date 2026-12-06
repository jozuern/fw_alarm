package webauthn

import (
	"strings"
	"testing"
)

// chromeClientData ist clientDataJSON, wie Chrome sie schreibt.
const chromeClientData = `{"type":"webauthn.get","challenge":"AQFMAAAAAGdUcy0","origin":"https://alarm.tunero.dev","crossOrigin":false}`

func boolPtr(b bool) *bool         { return &b }
func strPtr(s string) *string      { return &s }
func padTo(s string, n int) string { return s[:len(s)-1] + strings.Repeat(" ", n-len(s)) + "}" }

// clientDataValid und clientDataRejects sind die Fälle der Tests;
// FuzzClientData nimmt sie als Startmenge.
var clientDataValid = []struct {
	name string
	in   string
	want clientData
}{
	{"Chrome", chromeClientData, clientData{
		Type: "webauthn.get", Challenge: "AQFMAAAAAGdUcy0", Origin: "https://alarm.tunero.dev", CrossOrigin: boolPtr(false),
	}},
	{"Chrome mit Zusatz", `{"type":"webauthn.create","challenge":"c","origin":"https://alarm.tunero.dev","crossOrigin":false,` +
		`"other_keys_can_be_added_here":"do not compare clientDataJSON against a template. See https://goo.gl/yabPex"}`,
		clientData{Type: "webauthn.create", Challenge: "c", Origin: "https://alarm.tunero.dev", CrossOrigin: boolPtr(false)}},
	{"Safari ohne crossOrigin", `{"type":"webauthn.get","challenge":"c","origin":"https://alarm.tunero.dev"}`,
		clientData{Type: "webauthn.get", Challenge: "c", Origin: "https://alarm.tunero.dev"}},
	{"crossOrigin true, topOrigin", `{"type":"t","challenge":"c","origin":"o","crossOrigin":true,"topOrigin":"https://evil.example"}`,
		clientData{Type: "t", Challenge: "c", Origin: "o", CrossOrigin: boolPtr(true), TopOrigin: strPtr("https://evil.example")}},
	{"andere Reihenfolge, Leerraum", " \n{ \"origin\" : \"o\" ,\t\"challenge\":\"c\", \"type\":\"t\" }\r\n",
		clientData{Type: "t", Challenge: "c", Origin: "o"}},
	{"leere Texte", `{"type":"","challenge":"","origin":""}`, clientData{}},
	{"Unbekanntes geschachtelt", `{"type":"t","challenge":"c","origin":"o","x":{"type":1,"a":[1,{"b":null}]},"y":[],"z":1e999}`,
		clientData{Type: "t", Challenge: "c", Origin: "o"}},
	// Unbekannte Schlüssel werden übergangen, auch doppelte; Groß- und
	// Kleinschreibung zählt (anders als encoding/json in Strukturen).
	{"Unbekanntes doppelt", `{"x":1,"x":2,"type":"t","challenge":"c","origin":"o"}`, clientData{Type: "t", Challenge: "c", Origin: "o"}},
	{"Type groß ist unbekannt", `{"Type":5,"TYPE":"x","type":"t","challenge":"c","origin":"o","Origin":"https://evil.example"}`,
		clientData{Type: "t", Challenge: "c", Origin: "o"}},
	{"Escapes in Schlüssel und Wert", `{"typ\u0065":"webauthn.get","challenge":"c","origin":"https:\/\/alarm.tunero.dev"}`,
		clientData{Type: "webauthn.get", Challenge: "c", Origin: "https://alarm.tunero.dev"}},
	{"Umlaut", `{"type":"t","challenge":"c","origin":"https://bücher.example"}`,
		clientData{Type: "t", Challenge: "c", Origin: "https://bücher.example"}},
	{"genau 4096 Bytes", padTo(chromeClientData, 4096), clientData{
		Type: "webauthn.get", Challenge: "AQFMAAAAAGdUcy0", Origin: "https://alarm.tunero.dev", CrossOrigin: boolPtr(false),
	}},
}

const okMembers = `"type":"t","challenge":"c","origin":"o"`

var clientDataRejects = []struct {
	name string
	in   string
}{
	{"leer", ""},
	{"nur Leerraum", "  \n"},
	{"kein UTF-8 im Wert", `{"type":"t","challenge":"c","origin":"o","x":"` + "\xff" + `"}`},
	{"kein UTF-8 in origin", `{"type":"t","challenge":"c","origin":"o` + "\xc3" + `"}`},
	{"4097 Bytes", padTo(chromeClientData, 4097)},
	{"Liste", `[` + chromeClientData + `]`},
	{"Text", `"webauthn.get"`},
	{"null", `null`},
	{"Zahl", `1`},
	{"leeres Objekt", `{}`},
	{"type fehlt", `{"challenge":"c","origin":"o"}`},
	{"challenge fehlt", `{"type":"t","origin":"o"}`},
	{"origin fehlt", `{"type":"t","challenge":"c"}`},
	{"challenge als Zahl", `{"type":"t","challenge":1,"origin":"o"}`},
	{"type null", `{"type":null,"challenge":"c","origin":"o"}`},
	{"type als Liste", `{"type":["t"],"challenge":"c","origin":"o"}`},
	{"origin als Objekt", `{"type":"t","challenge":"c","origin":{"o":1}}`},
	{"origin als Wahrheitswert", `{"type":"t","challenge":"c","origin":true}`},
	{"crossOrigin als Text", `{` + okMembers + `,"crossOrigin":"yes"}`},
	{"crossOrigin als Zahl", `{` + okMembers + `,"crossOrigin":0}`},
	{"crossOrigin null", `{` + okMembers + `,"crossOrigin":null}`},
	{"topOrigin als Zahl", `{` + okMembers + `,"topOrigin":5}`},
	{"topOrigin null", `{` + okMembers + `,"topOrigin":null}`},
	{"topOrigin als Liste", `{` + okMembers + `,"topOrigin":["o"]}`},
	{"type doppelt", `{` + okMembers + `,"type":"webauthn.create"}`},
	{"challenge doppelt", `{` + okMembers + `,"challenge":"d"}`},
	{"origin doppelt", `{"origin":"https://evil.example",` + okMembers + `}`},
	{"origin doppelt, gleicher Wert", `{` + okMembers + `,"origin":"o"}`},
	{"crossOrigin doppelt", `{` + okMembers + `,"crossOrigin":true,"crossOrigin":false}`},
	{"topOrigin doppelt", `{` + okMembers + `,"topOrigin":"a","topOrigin":"b"}`},
	{"type doppelt über Escape", `{` + okMembers + `,"typ\u0065":"x"}`},
	{"Text dahinter", `{` + okMembers + `}x`},
	{"Objekt dahinter", `{` + okMembers + `}{}`},
	{"Zahl dahinter", `{` + okMembers + `} 1`},
	{"zweites Objekt dahinter", `{` + okMembers + `}` + "\n" + `{` + okMembers + `}`},
	{"abgeschnitten", `{` + okMembers},
	{"Komma am Ende", `{` + okMembers + `,}`},
	{"einfache Anführungszeichen", `{'type':'t','challenge':'c','origin':'o'}`},
	{"Kommentar", `{` + okMembers + `/* x */}`},
	{"kaputtes Unbekanntes", `{` + okMembers + `,"x":[1,}`},
}

func TestParseClientData(t *testing.T) {
	for _, tc := range clientDataValid {
		got, err := parseClientData([]byte(tc.in))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !sameClientData(got, tc.want) {
			t.Errorf("%s: %s, erwartet %s", tc.name, showClientData(got), showClientData(tc.want))
		}
	}
}

func TestParseClientDataRejects(t *testing.T) {
	for _, tc := range clientDataRejects {
		got, err := parseClientData([]byte(tc.in))
		switch {
		case err == nil:
			t.Errorf("%s: angenommen: %s", tc.name, showClientData(got))
		case CheckName(err) != "clientDataParse":
			t.Errorf("%s: Fehler %v, erwartet Prüfung clientDataParse", tc.name, err)
		case !sameClientData(got, clientData{}):
			t.Errorf("%s: bei Fehler %s", tc.name, showClientData(got))
		}
	}
	if _, err := parseClientData(nil); CheckName(err) != "clientDataParse" {
		t.Errorf("nil: %v", err)
	}
}

// sameClientData vergleicht zwei clientData samt der Zeiger-Inhalte.
func sameClientData(a, b clientData) bool {
	if a.Type != b.Type || a.Challenge != b.Challenge || a.Origin != b.Origin {
		return false
	}
	if (a.CrossOrigin == nil) != (b.CrossOrigin == nil) || (a.CrossOrigin != nil && *a.CrossOrigin != *b.CrossOrigin) {
		return false
	}
	return (a.TopOrigin == nil) == (b.TopOrigin == nil) && (a.TopOrigin == nil || *a.TopOrigin == *b.TopOrigin)
}

func showClientData(c clientData) string {
	s := "{type=" + c.Type + " challenge=" + c.Challenge + " origin=" + c.Origin
	if c.CrossOrigin != nil {
		if *c.CrossOrigin {
			s += " crossOrigin=true"
		} else {
			s += " crossOrigin=false"
		}
	}
	if c.TopOrigin != nil {
		s += " topOrigin=" + *c.TopOrigin
	}
	return s + "}"
}
