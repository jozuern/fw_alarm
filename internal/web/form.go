package web

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
)

// Formulare (Spec §6.4): Felder NUR aus dem Rumpf eines POST – nie aus der
// Query (wie $_POST in PHP), urlencoded UND multipart. Bei doppelten Namen
// zählt der letzte Wert, die Stelle bleibt die des ersten Auftretens (wie
// ein PHP-Array). Ein Rumpf mit anderem Inhaltstyp hat keine Felder.

// maxBody ist die Obergrenze des Rumpfs wie gesendet (Nginx:
// client_max_body_size 64k).
const maxBody = 64 << 10

// maxFormPairs: Mehr Paare liest auch PHP nicht (max_input_vars = 1000);
// jedes Paar zählt, auch ein übergangenes. So bleibt die Arbeit je Anfrage
// begrenzt, wie viele kleine Felder ein Rumpf auch trägt.
const maxFormPairs = 1000

// Form sind die Felder eines Rumpfs, wie PHP sie in $_POST ablegt: jeder
// Name einmal – umgebaut wie in PHP (phpVarName) –, in der Reihenfolge
// seines ersten Auftretens, mit seinem letzten Auftreten (Text oder Liste).
// Namen und Werte sind gültiges UTF-8.
type Form struct {
	pairs     []formPair     // Einträge in der Reihenfolge des Rumpfs
	index     map[string]int // Name → Stelle in pairs
	truncated bool           // etwas aus dem Rumpf fiel weg (Truncated)
}

// Truncated sagt, ob vom Rumpf etwas nicht als Feld ankam: Paare über die
// Grenze von 1000 hinaus, ein multipart-Teil, der kein Feld ist (Datei, ohne
// Namen, ohne brauchbare Content-Disposition), oder ein kaputter
// multipart-Rumpf. Wer sendet, lehnt so ein Formular ab (Prüfung C-5): Eine
// Nachsendung, deren Auswahl (only_ids) wegfiel, würde sonst still zum
// Versand an alle.
func (f *Form) Truncated() bool { return f.truncated }

// formPair: ein Eintrag; list = in PHP eine Liste (a[]=…, a[x]=…) – als
// Feld nie lesbar, value bleibt dann leer.
type formPair struct {
	name, value string
	list        bool
}

// ParseForm liest den Rumpf (höchstens 64 kB) und zerlegt ihn. false: Die
// Anfrage ist schon beantwortet – 413, wenn der Rumpf zu groß ist (sofort,
// ohne den Rest zu lesen; siehe answerTooLarge), 400, wenn er sich nicht
// lesen ließ (eine abgebrochene Übertragung wird nie halb ausgewertet, auch
// keine, die länger als 10 s braucht), 503, wenn ein Rumpf über 8 kB hinaus
// keinen Platz im Speicher für Rümpfe bekommt (bodybudget.go). Die Grenze
// gilt für jede Methode; Felder hat nur ein POST. Ein Handler ruft
// ParseForm höchstens einmal – der Rumpf ist danach gelesen.
func ParseForm(w http.ResponseWriter, r *http.Request) (*Form, bool) {
	if r.ContentLength > maxBody {
		answerTooLarge(w)
		return nil, false
	}
	var body []byte
	if r.Body != nil && r.Body != http.NoBody {
		b, done, busy, err := readBody(w, r)
		if busy {
			return nil, false
		}
		defer done()
		switch {
		case len(b) > maxBody:
			answerTooLarge(w)
			return nil, false
		case err != nil:
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusBadRequest)
			return nil, false
		}
		body = b
	}
	f := &Form{index: map[string]int{}}
	if r.Method != http.MethodPost {
		return f, true
	}
	switch phpContentType(r.Header.Get("Content-Type")) {
	case "application/x-www-form-urlencoded":
		f.parseURLEncoded(body)
	case "multipart/form-data":
		f.parseMultipart(r.Header.Get("Content-Type"), body)
	}
	return f, true
}

// answerTooLarge: 413 ohne Rumpf, mit "Connection: close". Ohne diese
// Kopfzeile läse net/http einen Rest unter 256 kB erst noch, BEVOR die
// Antwort hinausgeht – und wartete auf einen Client, der nicht weiter
// sendet, bis zum Zeitlimit. So geht die 413 sofort hinaus, und die
// Verbindung wird nicht wieder benutzt. (Beim Schließen verwirft net/http
// selbst noch höchstens 256 kB eines solchen Rests – nie in den Speicher,
// begrenzt durch das Lese-Zeitlimit; bei angekündigten 10 MB gar nichts.)
func answerTooLarge(w http.ResponseWriter) {
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusRequestEntityTooLarge)
}

// phpContentType: der Inhaltstyp, wie PHP ihn für $_POST vergleicht –
// alles vor dem ersten ";", "," oder Leerzeichen, klein geschrieben
// (main/SAPI.c).
func phpContentType(v string) string {
	if i := strings.IndexAny(v, ";, "); i >= 0 {
		v = v[:i]
	}
	return strings.ToLower(v)
}

// Get liefert den letzten Wert des Felds, "" wenn es fehlt oder zuletzt
// als Liste kam.
func (f *Form) Get(name string) string {
	if i, ok := f.index[name]; ok {
		return f.pairs[i].value
	}
	return ""
}

// Has sagt, ob es das Feld als Text gibt (auch leer) – in PHP:
// isset($_POST[name]) && is_string($_POST[name]).
func (f *Form) Has(name string) bool {
	i, ok := f.index[name]
	return ok && !f.pairs[i].list
}

// IsList sagt, ob name zuletzt als Liste kam (name[]=… oder name[x]=…) – in
// PHP wäre $_POST[name] dann gesetzt, aber kein Text. Als Feld ist so etwas
// nie lesbar (Get/Has); wer "vorhanden, aber unbrauchbar" ablehnen muss (die
// Auswahl einer Nachsendung), fragt hier.
func (f *Form) IsList(name string) bool {
	i, ok := f.index[name]
	return ok && f.pairs[i].list
}

// Each ruft fn für jedes Feld mit Text (Listen nicht): jeder Name einmal,
// in der Reihenfolge seines ersten Auftretens, mit dem letzten Wert.
// Liefert fn false, ist Schluss.
func (f *Form) Each(fn func(name, value string) bool) {
	for _, p := range f.pairs {
		if !p.list && !fn(p.name, p.value) {
			return
		}
	}
}

// add nimmt ein Feld auf – unter dem Namen, unter dem PHP es ablegt
// (phpVarName); einen leeren Namen übergeht auch PHP. Kam der Name schon,
// gilt das neue Auftreten an der alten Stelle – auch wenn es aus einem Text
// eine Liste macht oder umgekehrt (PHP: zend_symtable_update).
func (f *Form) add(rawName, value string) {
	name, list, ok := phpVarName(strings.ToValidUTF8(rawName, "�"))
	if !ok {
		return
	}
	if list {
		value = ""
	} else {
		value = strings.ToValidUTF8(value, "�")
	}
	if i, ok := f.index[name]; ok {
		f.pairs[i].value, f.pairs[i].list = value, list
		return
	}
	f.index[name] = len(f.pairs)
	f.pairs = append(f.pairs, formPair{name: name, value: value, list: list})
}

// phpVarName: der Name, unter dem PHP 8.3 ein Feld in $_POST ablegt
// (main/php_variables.c, php_register_variable_ex; urlencoded und multipart
// gleich):
//   - ein NUL beendet den Namen, Leerzeichen am Anfang fallen weg;
//   - " " und "." werden "_" (only.ids=3 ist in PHP only_ids);
//   - beim ersten "[": steht dahinter irgendwo ein "]", ist es eine Liste
//     des Namens davor (list = true; a[]=…, a[x]=…, auch a[x]y=…);
//     sonst wird das "[" zu "_" und im Rest auch jedes " ", "." und "["
//     (only[ids=3 ist only_ids);
//   - ok = false: kein Name übrig (leer, nur Leerzeichen, "[" vorn).
//
// Anders als PHP: Eine Liste tiefer als max_input_nesting_level (64) löscht
// in PHP das ganze Feld – hier bleibt sie eine Liste (vorhanden, aber
// unbrauchbar). Für eine Nachsendung heißt das 400 statt Versand an alle.
func phpVarName(raw string) (name string, list, ok bool) {
	if i := strings.IndexByte(raw, 0); i >= 0 {
		raw = raw[:i]
	}
	b := []byte(strings.TrimLeft(raw, " "))
	open := -1
	for i, c := range b {
		if c == '[' {
			open = i
			break
		}
		if c == ' ' || c == '.' {
			b[i] = '_'
		}
	}
	switch {
	case len(b) == 0 || open == 0:
		return "", false, false
	case open < 0:
		return string(b), false, true
	case bytes.IndexByte(b[open+1:], ']') >= 0:
		return string(b[:open]), true, true
	}
	for i := open; i < len(b); i++ {
		if c := b[i]; c == ' ' || c == '.' || c == '[' {
			b[i] = '_'
		}
	}
	return string(b), false, true
}

// parseURLEncoded zerlegt wie PHP (main/php_variables.c, add_post_var):
// getrennt wird nur an "&", Name und Wert am ersten "=", ein Paar ohne "="
// hat einen leeren Wert; beides wird mit phpURLDecode entschlüsselt.
func (f *Form) parseURLEncoded(body []byte) {
	s := string(body)
	for n := 0; s != "" && n < maxFormPairs; n++ {
		var pair string
		pair, s, _ = strings.Cut(s, "&")
		name, value, _ := strings.Cut(pair, "=")
		f.add(phpURLDecode(name), phpURLDecode(value))
	}
	f.truncated = s != ""
}

// phpURLDecode entschlüsselt wie PHPs urldecode: "+" wird ein Leerzeichen,
// "%" mit zwei Hex-Ziffern das Byte; jedes andere "%" bleibt stehen (nie ein
// Fehler).
func phpURLDecode(s string) string {
	if !strings.ContainsAny(s, "+%") {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '+':
			out = append(out, ' ')
		case c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]):
			out = append(out, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
		default:
			out = append(out, c)
		}
	}
	return string(out)
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c <= 'F':
		return c - 'A' + 10
	default:
		return c - 'a' + 10
	}
}

// parseMultipart zerlegt multipart/form-data wie PHP (main/rfc1867.c):
// Felder sind die Teile mit einem Namen in der Content-Disposition (deren
// Art prüft PHP nicht); ein Teil mit Dateinamen – auch leerem – ist eine
// Datei und kein Feld. Werte bleiben, wie gesendet (keine Dekodierung nach
// Content-Transfer-Encoding). Ist der Rumpf kaputt, gilt, was bis dahin
// vollständig war.
func (f *Form) parseMultipart(ctype string, body []byte) {
	_, params, err := mime.ParseMediaType(ctype)
	if err != nil || params["boundary"] == "" {
		f.truncated = len(body) > 0
		return
	}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for n := 0; ; n++ {
		part, err := mr.NextRawPart()
		switch {
		case err == io.EOF:
			return // fertig
		case err != nil:
			f.truncated = true // kaputt – was vollständig war, gilt
			return
		case n == maxFormPairs:
			f.truncated = true // ein Teil über die Grenze hinaus
			return
		}
		value, err := io.ReadAll(part)
		if err != nil {
			f.truncated = true
			return
		}
		_, disp, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		name, named := disp["name"]
		_, isFile := disp["filename"]
		if err != nil || isFile || !named {
			f.truncated = true // kein Feld: übergangen
			continue
		}
		f.add(name, string(value))
	}
}

// Query liefert den Parameter name aus der Adresse, wie PHP ihn in
// $_GET[name] sieht (main/php_variables.c): getrennt nur an "&", Name und
// Wert am ersten "=", beides entschlüsselt wie phpURLDecode, beim selben
// Namen zählt der letzte. Ein name[…] machte daraus in PHP eine Liste – als
// Text gelesen "Array" (so liest dashboard_api.php sie mit (string)); ein
// "[" ohne "]" gehört in PHP zu einem anderen Namen (name[x → name_x). ok:
// es gibt ihn (auch leer). Wie bei Formularen zählen höchstens die ersten
// 1000 Paare, Werte sind gültiges UTF-8, Namen bleiben wie gesendet. Nie aus
// dem Rumpf.
func Query(r *http.Request, name string) (value string, ok bool) {
	s := r.URL.RawQuery
	for n := 0; s != "" && n < maxFormPairs; n++ {
		var pair string
		pair, s, _ = strings.Cut(s, "&")
		rawName, rawValue, _ := strings.Cut(pair, "=")
		key := phpURLDecode(rawName)
		switch {
		case key == name:
			value, ok = strings.ToValidUTF8(phpURLDecode(rawValue), "�"), true
		case isListOf(key, name):
			value, ok = "Array", true
		}
	}
	return value, ok
}

// isListOf: key ist name[…] – in PHP ein Eintrag der Liste name.
func isListOf(key, name string) bool {
	rest, found := strings.CutPrefix(key, name+"[")
	return found && name != "" && strings.Contains(rest, "]")
}
