package mutelink

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// FuzzMuteQuery: beliebige Adresse, beliebiger Rumpf und Kopfzeilen. Nie ein
// Laufzeitfehler; nur die bekannten Status; Token und Bark-Key stehen nie in
// Antwort oder Umleitung, eine Umleitung geht nur auf die Bestätigungsseite
// – und Anna wird nur umgeschaltet, wenn die Anfrage ihren Token oder Key
// wirklich trug.
func FuzzMuteQuery(f *testing.F) {
	for _, s := range []struct{ method, query, body, accept, agent string }{
		{"GET", "t=annatoken001&state=on", "", "", ""},
		{"GET", "t=annatoken001&state=off", "", "text/html", ""},
		{"POST", "", "t=annatoken001&state=on", "", "Shortcuts/1"},
		{"GET", "key=annakey00001&state=on", "", "", ""},
		{"GET", "done=on&at=1794834300&vol=3&perm=0&until=1794877500", "", "text/html", ""},
		{"GET", "done=off&same=1&at=99999999999999999999", "", "", ""},
		{"GET", "done=on&at=-9223372036854775808&until=9223372036854775807&vol=1e30", "", "", ""},
		{"HEAD", "t=annatoken001&state=on", "", "", ""},
		{"GET", "t=annatoken001&state=on", "", "", "WhatsApp/2"},
		{"GET", "t[]=x&state[a]=on&key[=1", "", "", ""},
		{"POST", "t=annatoken001", "state=%6Fn&t=%61nnatoken001", "", ""},
		{"GET", "t=%ff%fe&state=%00on", "", "", "\xff"},
		{"GET", "t=%61nnatoken%30%301&state=on", "", "", ""},
		{"POST", "", "key=annakey000%301&state=+on+", "", ""},
	} {
		f.Add(s.method, s.query, s.body, s.accept, s.agent)
	}
	b := newBench(f)
	f.Fuzz(func(t *testing.T, method, query, body, accept, agent string) {
		b.t = t
		b.seedAnna()
		switch method {
		case "GET", "POST", "HEAD", "PUT":
		default:
			method = "GET"
		}
		r := httptest.NewRequest(http.MethodGet, "/api/mute.php", strings.NewReader(body))
		r.Method = method
		r.URL.RawQuery = query
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Accept", accept)
		r.Header.Set("User-Agent", agent)
		rec := httptest.NewRecorder()
		b.h(rec, r)
		switch rec.Code {
		case 200, 303, 400, 404, 429, 500:
		default:
			t.Fatalf("Status %d", rec.Code)
		}
		out := rec.Body.String() + "\n" + rec.Header().Get("Location")
		if strings.Contains(out, annaToken) || strings.Contains(out, annaKey) {
			t.Fatalf("Geheimnis in der Antwort: %q", out)
		}
		if loc := rec.Header().Get("Location"); loc != "" && !strings.HasPrefix(loc, "mute.php?done=") {
			t.Fatalf("Umleitung %q", loc)
		}
		if b.anna().Muted && !carries(query, body) {
			t.Fatalf("umgeschaltet ohne Token: %q %q", query, body)
		}
	})
}

// carries: Trägt die Anfrage Annas Token oder Key – roh oder nach dem
// Entschlüsseln von Adresse und Rumpf (%xx, +)? Eine Umschaltung ohne das
// ist ein Fehler, auch für prozent- oder plus-kodierte Varianten.
func carries(query, body string) bool {
	has := func(s string) bool { return strings.Contains(s, annaToken) || strings.Contains(s, annaKey) }
	if has(query + body) {
		return true
	}
	for _, raw := range []string{query, body} {
		vals, _ := url.ParseQuery(raw) // auch bei einem Fehler: die lesbaren Paare
		for name, vs := range vals {
			if has(name) {
				return true
			}
			for _, v := range vs {
				if has(v) {
					return true
				}
			}
		}
	}
	return false
}

// Die Prüfung "umgeschaltet ohne Token" sieht auch prozent- und
// plus-kodierte Tokens und Keys – sie lässt keine Eingabe mehr aus, nur weil
// sie % oder + enthält.
func TestCarriesSeesEncodedSecrets(t *testing.T) {
	for _, tc := range []struct {
		query, body string
		want        bool
	}{
		{"t=annatoken001", "", true},
		{"t=%61nnatoken%30%301&state=on", "", true},
		{"", "key=annakey000%301&state=+on+", true},
		{"", "t=+annatoken001+", true},
		{"t=%61nnatoken%30%302", "", false},
		{"t=anna+token001", "state=on%2B", false},
	} {
		if got := carries(tc.query, tc.body); got != tc.want {
			t.Errorf("%q %q: %v", tc.query, tc.body, got)
		}
	}
}
