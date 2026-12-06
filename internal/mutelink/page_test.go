package mutelink

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"fwalarm/internal/model"
	"fwalarm/internal/web"
)

// Die Vergleichsdateien in testdata/ sind die Ausgabe der PHP-Fassung (seit
// sie fort ist, Aufgabe 37, die Vorgabe): Ein kleines Skript las
// api/mute.php, nahm daraus die Funktionen mute_answer, mute_page,
// mute_storage_failed und den Zweig "done=…" (vom "$done = strtolower" bis
// vor "$token = trim"), setzte die Zeitzone Europe/Berlin, MUTE_WANTS_HTML =
// true und $_GET, und führte sie aus (PHP 8.3, einmal aufgenommen):
//
//	mute-ok.html          done=off at=1794834300
//	mute-ok-same.html     done=off same=1 at=0
//	mute-stale.html       done=on at=1794834300 vol=3 perm=0 until=1794877500
//	mute-stale-same.html  done=on same=1 at=1794834300 vol=0 perm=1 until=0
//	mute-crit.html        mute_storage_failed()
//
// (1794834300 = 16.11.2026 14:05 in Berlin.) Die Adressen der Dateien tragen
// dort ?v=0 (das Skript lag woanders, filemtime fand nichts); verglichen wird
// nach ?v=<Ziffern> → ?v=N. Neu schreiben aus Go: FW_WRITE_GOLDEN=1 go test
// ./internal/mutelink -run TestPageEqualsGolden (nur abweichende Dateien,
// dann mit ?v=N).

var versionParam = regexp.MustCompile(`\?v=[0-9]+`)

func golden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// matchesGolden: got gleich testdata/name (nach ?v=<Ziffern> → ?v=N)? Mit
// FW_WRITE_GOLDEN=1 schreibt es eine abweichende Datei aus got neu.
func matchesGolden(t *testing.T, name, got string) bool {
	t.Helper()
	norm := func(s string) string { return versionParam.ReplaceAllString(s, "?v=N") }
	if norm(got) == norm(golden(t, name)) {
		return true
	}
	if os.Getenv("FW_WRITE_GOLDEN") != "1" {
		return false
	}
	if err := os.WriteFile(filepath.Join("testdata", name), []byte(norm(got)), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("testdata/%s neu geschrieben", name)
	return true
}

func TestPageEqualsGolden(t *testing.T) {
	b := newBench(t)
	b.seedAnna()
	cases := []struct {
		file   string
		status int
		do     func() *httptest.ResponseRecorder
	}{
		{"mute-ok.html", 200, func() *httptest.ResponseRecorder {
			return b.call(http.MethodGet, "done=off&at=1794834300", nil, nil)
		}},
		{"mute-ok-same.html", 200, func() *httptest.ResponseRecorder {
			return b.call(http.MethodGet, "done=off&same=1&at=0", nil, nil)
		}},
		{"mute-stale.html", 200, func() *httptest.ResponseRecorder {
			return b.call(http.MethodGet, "done=on&at=1794834300&vol=3&perm=0&until=1794877500", browser, nil)
		}},
		{"mute-stale-same.html", 200, func() *httptest.ResponseRecorder {
			return b.call(http.MethodGet, "done=on&same=1&at=1794834300&vol=0&perm=1&until=0", nil, nil)
		}},
		{"mute-crit.html", 500, func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			storageFailed(rec, true)
			return rec
		}},
	}
	for _, tc := range cases {
		rec := tc.do()
		got := rec.Body.String()
		if !matchesGolden(t, tc.file, got) {
			t.Errorf("%s: weicht von testdata/%s ab\n--- Go ---\n%s\n--- Datei ---\n%s", tc.file, tc.file, got, golden(t, tc.file))
		}
		if rec.Code != tc.status {
			t.Errorf("%s: Status %d, erwartet %d", tc.file, rec.Code, tc.status)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("%s: Content-Type %q", tc.file, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: Cache-Control %q", tc.file, cc)
		}
		// Jede Datei mit der Version, unter der sie ausgeliefert wird.
		refs := regexp.MustCompile(`"\.\./((?:assets/)[^"?]+)\?v=([0-9]+)"`).FindAllStringSubmatch(got, -1)
		if len(refs) != 3 {
			t.Errorf("%s: %d Adressen mit Version, erwartet 3", tc.file, len(refs))
		}
		for _, m := range refs {
			if v := web.AssetVersion(m[1]); v == "" || v != m[2] {
				t.Errorf("%s: %s?v=%s, ausgeliefert wird Version %q", tc.file, m[1], m[2], v)
			}
		}
	}
}

// Die übrigen Seiten (Texte wörtlich aus api/mute.php) haben denselben
// Rahmen wie mute-crit.html – nur Überschrift und Text unterscheiden sich.
func TestOtherPages(t *testing.T) {
	b := newBench(t)
	b.seedAnna()
	frame := golden(t, "mute-crit.html")
	pageWith := func(headline, detail string) string {
		s := strings.Replace(frame, "<span>Nicht gespeichert</span>", "<span>"+headline+"</span>", 1)
		return strings.Replace(s, "Die Änderung konnte gerade nicht gespeichert werden. Bitte später erneut versuchen oder den Admin informieren.", detail, 1)
	}
	incomplete := pageWith("Link unvollständig", "In diesem Link fehlt die Angabe, ob stumm oder laut geschaltet werden soll. Bitte den Link im Dashboard neu kopieren. Es wurde nichts geändert.")
	unknown := pageWith("Unbekannter Link", "Dieser Link gehört zu keinem Empfänger (mehr). Bitte beim Admin einen neuen Link holen. Es wurde nichts geändert.")
	tooMany := pageWith("Zu viele Fehlversuche", "Von dieser Adresse kamen zu viele ungültige Aufrufe. Bitte später erneut versuchen.")
	check := func(name string, rec *httptest.ResponseRecorder, status int, want string) {
		t.Helper()
		if rec.Code != status {
			t.Errorf("%s: Status %d, erwartet %d", name, rec.Code, status)
		}
		if versionParam.ReplaceAllString(rec.Body.String(), "?v=N") != versionParam.ReplaceAllString(want, "?v=N") {
			t.Errorf("%s:\n%s", name, rec.Body.String())
		}
	}
	check("ohne state", b.call(http.MethodGet, "t="+annaToken, browser, nil), 400, incomplete)
	check("unbekannt", b.link("gibtesnicht12", "on", browser), 404, unknown)
	for range 19 {
		b.link("gibtesnicht12", "on", nil)
	}
	check("gesperrt", b.link("gibtesnicht12", "on", browser), 429, tooMany)
}

// Die Umleitung nach einem Umschalten im Browser (PHP: http_build_query in
// dieser Reihenfolge): done, [same,] at, bei stumm vol, perm, until.
func TestRedirectQuery(t *testing.T) {
	const now = int64(1794834300)
	muted := model.Recipient{Muted: true, MutedAt: now, MuteVolume: 3}
	cases := []struct {
		name    string
		want    bool
		changed bool
		r       model.Recipient
		max     int
		out     string
	}{
		{"stumm geschaltet", true, true, muted, 43200, "done=on&at=1794834300&vol=3&perm=0&until=1794877500"},
		{"laut geschaltet", false, true, model.Recipient{}, 43200, "done=off&at=1794834300"},
		{"schon stumm", true, false, model.Recipient{Muted: true, MutedAt: now - 600}, 43200,
			"done=on&same=1&at=1794833700&vol=0&perm=0&until=1794876900"},
		{"schon laut", false, false, model.Recipient{}, 43200, "done=off&same=1&at=0"},
		{"dauerhaft stumm", true, false, model.Recipient{Muted: true, MutedAt: now - 600, MutePermanent: true, MuteVolume: 10}, 43200,
			"done=on&same=1&at=1794833700&vol=10&perm=1&until=0"},
		{"ohne Rückschaltung", true, true, muted, 0, "done=on&at=1794834300&vol=3&perm=0&until=0"},
		{"stumm ohne Beginn", true, false, model.Recipient{Muted: true}, 43200, "done=on&same=1&at=0&vol=0&perm=0&until=0"},
		{"Lautstärke begrenzt", true, false, model.Recipient{Muted: true, MutedAt: now, MuteVolume: 99}, 7200,
			"done=on&same=1&at=1794834300&vol=10&perm=0&until=1794841500"},
	}
	for _, tc := range cases {
		if got := redirectQuery(tc.want, tc.changed, tc.r, now, tc.max); got != tc.out {
			t.Errorf("%s: %q, erwartet %q", tc.name, got, tc.out)
		}
	}
}

// Die Bestätigungsseite rechnet ihre Werte wie PHP: (int) für Zahlen,
// Lautstärke 0–10, at/until nicht unter 0, perm und same nur genau "1";
// done mit trim und klein geschrieben – und nur per GET.
func TestDonePageParameters(t *testing.T) {
	b := newBench(t)
	b.seedAnna()
	cases := []struct {
		query string
		has   []string
		not   []string
	}{
		{"done=%20OFF%0A&at=0", []string{"<span>Wieder laut</span>", "mit vollem Ton an.</p>"}, []string{"Umgeschaltet"}},
		{"done=on&vol=12abc&until=-5&at=-1", []string{"Lautstärke 10 von 10", "Stumm geschaltet"}, []string{"Spätestens", "Umgeschaltet"}},
		{"done=on&vol=-3", []string{"aber lautlos."}, nil},
		{"done=on&perm=01&until=1794877500", []string{"Spätestens am 17.11. um 02:05 Uhr"}, []string{"dauerhaft"}},
		{"done=on&same=yes&at=1794834300", []string{"Umgeschaltet am 16.11. um 14:05 Uhr."}, []string{"Unverändert"}},
		{"done=off&same=1&at=1794834300", []string{"<span>Laut</span>", "Unverändert – stumm seit 16.11. um 14:05 Uhr."}, nil},
		{"done=on&at=1e3", []string{"Umgeschaltet am 01.01. um 01:16 Uhr."}, nil},
	}
	for _, tc := range cases {
		rec := b.call(http.MethodGet, tc.query, nil, nil)
		body := rec.Body.String()
		if rec.Code != 200 {
			t.Errorf("%s: Status %d", tc.query, rec.Code)
		}
		for _, s := range tc.has {
			if !strings.Contains(body, s) {
				t.Errorf("%s: fehlt %q in\n%s", tc.query, s, body)
			}
		}
		for _, s := range tc.not {
			if strings.Contains(body, s) {
				t.Errorf("%s: %q gehört nicht hinein:\n%s", tc.query, s, body)
			}
		}
	}
	// Per POST oder mit unbekanntem done ist es keine Bestätigungsseite: Es
	// fehlt state.
	for _, rec := range []*httptest.ResponseRecorder{
		b.call(http.MethodPost, "done=on", nil, map[string][]string{"x": {"1"}}),
		b.call(http.MethodGet, "done=maybe", nil, nil),
		b.call(http.MethodGet, "done[]=on", nil, nil),
	} {
		if rec.Code != 400 || rec.Body.String() != textNoState {
			t.Errorf("%d %q", rec.Code, rec.Body.String())
		}
	}
	// Die Bestätigungsseite schaltet nichts.
	if a := b.anna(); a.Muted || b.c.Store.State().KeysVersion != 3 {
		t.Errorf("geschaltet: %+v", a)
	}
}

// Scheitert die Vorlage (ein Fehler im Programm), geht eine 500 ohne Rumpf
// hinaus – als Klartext ausgewiesen, nicht zwischenspeicherbar.
func TestPageTemplateFailureIsPlainText(t *testing.T) {
	broken := template.Must(template.New("kaputt").Parse(`{{.Fehlt}}`))
	rec := httptest.NewRecorder()
	writePageWith(broken, rec, http.StatusOK, "ok", "Titel", "Text")
	if rec.Code != http.StatusInternalServerError || rec.Body.Len() != 0 {
		t.Errorf("%d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=UTF-8" {
		t.Errorf("Content-Type %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control %q", cc)
	}
}
