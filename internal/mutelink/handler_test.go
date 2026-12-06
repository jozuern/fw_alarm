package mutelink

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/store/storetest"
)

var stateTmp = filepath.Join(dir, "state.json.tmp")

// Jede Form der Anfrage: Status, Rumpf, ob gespeichert und ob gezählt wird.
func TestLinkAnswers(t *testing.T) {
	type outcome struct {
		status  int
		body    string
		muted   bool // Annas Zustand danach
		version int  // Listen-Version danach
		counted int  // gezählte Fehlversuche danach
	}
	cases := []struct {
		name   string
		method string
		query  string
		hdr    map[string]string
		form   url.Values
		prep   func(b *bench)
		want   outcome
	}{
		{"t, state=on", http.MethodGet, "t=annatoken001&state=on", nil, nil, nil, outcome{200, textOn, true, 4, 0}},
		{"state groß und mit Leerraum", http.MethodGet, "t=%20annatoken001%09&state=%20On%0A", nil, nil, nil, outcome{200, textOn, true, 4, 0}},
		{"key=, state=on", http.MethodGet, "key=annakey00001&state=on", nil, nil, nil, outcome{200, textOn, true, 4, 0}},
		{"POST t, state", http.MethodPost, "", nil, url.Values{"t": {annaToken}, "state": {"on"}}, nil, outcome{200, textOn, true, 4, 0}},
		{"POST vor GET", http.MethodPost, "t=gibtesnicht12&state=off", nil, url.Values{"t": {annaToken}, "state": {"on"}}, nil, outcome{200, textOn, true, 4, 0}},
		// $_POST['t'] ?? $_GET['t']: ein leeres Feld im Rumpf gilt (nur ein
		// fehlendes fällt auf die Adresse zurück) – dann zählt key, der fehlt.
		{"leeres t im Rumpf", http.MethodPost, "t=annatoken001&state=on", nil, url.Values{"t": {""}}, nil, outcome{404, textUnknown, false, 3, 1}},
		{"t vor key", http.MethodGet, "t=gibtesnicht12&key=annakey00001&state=on", nil, nil, nil, outcome{404, textUnknown, false, 3, 1}},
		{"schon laut: off", http.MethodGet, "t=annatoken001&state=off", nil, nil, nil, outcome{200, textOff, false, 3, 0}},
		{"stumm: off", http.MethodGet, "t=annatoken001&state=off", nil, nil, func(b *bench) {
			b.update(func(d *model.State) { d.Recipients[0].Muted, d.Recipients[0].MutedAt = true, t0.Unix()-60 })
		}, outcome{200, textOff, false, 4, 0}},
		{"ohne state", http.MethodGet, "t=annatoken001", nil, nil, nil, outcome{400, textNoState, false, 3, 0}},
		{"state=1", http.MethodGet, "t=annatoken001&state=1", nil, nil, nil, outcome{400, textNoState, false, 3, 0}},
		{"state als Liste", http.MethodGet, "t=annatoken001&state[]=on", nil, nil, nil, outcome{400, textNoState, false, 3, 0}},
		{"ohne state, unbekannter Token: nicht gezählt", http.MethodGet, "t=gibtesnicht12", nil, nil, nil, outcome{400, textNoState, false, 3, 0}},
		{"unbekannter Token", http.MethodGet, "t=gibtesnicht12&state=on", nil, nil, nil, outcome{404, textUnknown, false, 3, 1}},
		{"zu kurzer Token", http.MethodGet, "t=kurz&state=on", nil, nil, nil, outcome{404, textUnknown, false, 3, 1}},
		{"Token als Liste", http.MethodGet, "t[]=annatoken001&state=on", nil, nil, nil, outcome{404, textUnknown, false, 3, 1}},
		{"weder t noch key", http.MethodGet, "state=on", nil, nil, nil, outcome{404, textUnknown, false, 3, 1}},
		{"Bark-Key als Token", http.MethodGet, "t=annakey00001&state=on", nil, nil, nil, outcome{404, textUnknown, false, 3, 1}},
		{"Token als key", http.MethodGet, "key=annatoken001&state=on", nil, nil, nil, outcome{404, textUnknown, false, 3, 1}},
		{"name= gibt es nicht", http.MethodGet, "name=Anna&state=on", nil, nil, nil, outcome{404, textUnknown, false, 3, 1}},
		{"Vorschau (HEAD; den Rumpf verwirft net/http)", http.MethodHead, "t=annatoken001&state=on", nil, nil, nil, outcome{200, textPreview, false, 3, 0}},
		{"Vorschau (Kennung)", http.MethodGet, "t=annatoken001&state=on", map[string]string{"User-Agent": "WhatsApp/2.23"}, nil, nil, outcome{200, textPreview, false, 3, 0}},
		{"Vorschau als Browser", http.MethodGet, "t=annatoken001&state=on", map[string]string{"Accept": "text/html", "Sec-Purpose": "prefetch"}, nil, nil, outcome{200, textPreview, false, 3, 0}},
		{"Vorschau mit falschem Token: nicht gezählt", http.MethodGet, "t=gibtesnicht12&state=on", map[string]string{"User-Agent": "Slackbot 1.0"}, nil, nil, outcome{200, textPreview, false, 3, 0}},
		{"Sichern scheitert", http.MethodGet, "t=annatoken001&state=on", nil, nil, func(b *bench) {
			b.fs.Fail(stateTmp, errors.New("Platte voll"))
		}, outcome{500, textStorage, false, 3, 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newBench(t)
			b.seedAnna()
			if tc.prep != nil {
				tc.prep(b)
			}
			rec := b.call(tc.method, tc.query, tc.hdr, tc.form)
			if rec.Code != tc.want.status || rec.Body.String() != tc.want.body {
				t.Errorf("%d %q, erwartet %d %q", rec.Code, rec.Body.String(), tc.want.status, tc.want.body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
				t.Errorf("Content-Type %q", ct)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("Cache-Control %q", cc)
			}
			if a := b.anna(); a.Muted != tc.want.muted || a.MutePermanent {
				t.Errorf("Anna danach %+v, erwartet stumm=%v", a, tc.want.muted)
			}
			if v := b.c.Store.State().KeysVersion; v != tc.want.version {
				t.Errorf("Version %d, erwartet %d", v, tc.want.version)
			}
			if n := b.failures(); n != tc.want.counted {
				t.Errorf("%d Fehlversuche gezählt, erwartet %d", n, tc.want.counted)
			}
		})
	}
}

// Stumm und laut im Verlauf: key_muted/key_unmuted mit by, label, maskiertem
// Key, source=shortcut und der neuen Version; ein Aufruf ohne Änderung
// schreibt nichts. Laut beendet "dauerhaft" – mit eigenem Eintrag –, stumm
// setzt es nie.
func TestLinkHistoryAndPermanent(t *testing.T) {
	b := newBench(t)
	b.seedAnna(func(a, _ *model.Recipient) { a.Muted, a.MutedAt, a.MutePermanent = true, t0.Unix()-86400*30, true })
	if rec := b.link(annaToken, "on", nil); rec.Body.String() != textOn {
		t.Fatalf("%q", rec.Body.String())
	}
	if a := b.anna(); !a.MutePermanent || a.MutedAt != t0.Unix()-86400*30 || b.c.Store.State().KeysVersion != 3 {
		t.Errorf("schon stumm: nichts zu ändern, %+v", a)
	}
	if ev := b.keyEvents(); len(ev) != 0 {
		t.Errorf("Einträge ohne Änderung: %v", ev)
	}
	if rec := b.link(annaToken, "off", nil); rec.Body.String() != textOff {
		t.Fatalf("%q", rec.Body.String())
	}
	a := b.anna()
	if a.Muted || a.MutePermanent || a.MutedAt != 0 {
		t.Errorf("nach off: %+v", a)
	}
	ev := b.keyEvents()
	if len(ev) != 2 {
		t.Fatalf("Einträge %v", ev)
	}
	perm, unmuted := ev[0], ev[1] // neueste zuerst: key_mute_permanent nach key_unmuted
	if unmuted.Str("event") != "key_unmuted" || unmuted.Str("by") != "Kurzbefehl-Link" || unmuted.Str("label") != "Anna" ||
		unmuted.Str("key") != "anna..." || unmuted.Str("source") != "shortcut" || unmuted.Int("version") != 4 {
		t.Errorf("key_unmuted: %v", unmuted)
	}
	if perm.Str("event") != "key_mute_permanent" || perm.Str("source") != "shortcut" || perm.Int("version") != 4 ||
		perm.Bool("permanent") || perm.Str("by") != "Kurzbefehl-Link" {
		t.Errorf("key_mute_permanent: %v", perm)
	}
	if v, ok := perm["permanent"].(bool); !ok || v {
		t.Errorf("permanent soll false sein: %#v", perm["permanent"])
	}
	// Wieder stumm per Link: mit Sicherheitsnetz, nie dauerhaft.
	b.call(http.MethodGet, "t="+annaToken+"&state=on&permanent=1&perm=1&mute_permanent=1", nil, nil)
	if a := b.anna(); !a.Muted || a.MutePermanent || a.MutedAt != t0.Unix() {
		t.Errorf("stumm per Link: %+v", a)
	}
	if ev := b.keyEvents(); ev[0].Str("event") != "key_muted" || ev[0].Int("version") != 5 {
		t.Errorf("key_muted: %v", ev[0])
	}
}

// Eine überfällige Stummschaltung eines ANDEREN endet beim Aufruf zuerst
// (mutes.Expire), dann gilt die eigene Änderung – zwei Versionen.
func TestLinkExpiresFirst(t *testing.T) {
	b := newBench(t)
	b.seedAnna(func(_, bb *model.Recipient) { bb.Muted, bb.MutedAt = true, t0.Unix()-muteMax-100 })
	if rec := b.link(annaToken, "on", nil); rec.Body.String() != textOn {
		t.Fatalf("%q", rec.Body.String())
	}
	st := b.c.Store.State()
	if st.Find(2).Muted || !st.Find(1).Muted || st.KeysVersion != 5 {
		t.Errorf("Bert %+v Anna %+v Version %d", *st.Find(2), *st.Find(1), st.KeysVersion)
	}
	waitFor(t, "Info an Bert", func() bool {
		for _, s := range b.sent() {
			if s.Key == bertKey && s.Fields.Get("title") == "Alarmton wieder LAUT" {
				return true
			}
		}
		return false
	})
}

// Im Browser: 303 auf die Bestätigungsseite (ohne Token und Key), Text an
// Kurzbefehle; ein Fehlschlag als Seite.
func TestLinkInBrowser(t *testing.T) {
	b := newBench(t)
	b.seedAnna(func(a, _ *model.Recipient) { a.MuteVolume = 3 })
	rec := b.link(annaToken, "on", browser)
	if rec.Code != 303 || rec.Body.Len() != 0 {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "mute.php?done=on&at=1794834300&vol=3&perm=0&until=1794877500" {
		t.Errorf("Location %q", loc)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "text/html; charset=UTF-8" {
		t.Errorf("Kopfzeilen %v", rec.Header())
	}
	rec = b.call(http.MethodGet, url.Values{"t": {annaToken}, "state": {"on"}}.Encode(), map[string]string{"Sec-Fetch-Dest": "document"}, nil)
	if loc := rec.Header().Get("Location"); rec.Code != 303 || loc != "mute.php?done=on&same=1&at=1794834300&vol=3&perm=0&until=1794877500" {
		t.Errorf("%d %q", rec.Code, loc)
	}
	// POST ist nie eine Seite.
	rec = b.call(http.MethodPost, "", browser, url.Values{"t": {annaToken}, "state": {"off"}})
	if rec.Code != 200 || rec.Body.String() != textOff {
		t.Errorf("POST: %d %q", rec.Code, rec.Body.String())
	}
	b.fs.Fail(stateTmp, errors.New("Platte voll"))
	rec = b.link(annaToken, "on", browser)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "<span>Nicht gespeichert</span>") || rec.Header().Get("Location") != "" {
		t.Errorf("Sichern scheitert: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	if b.failures() != 0 {
		t.Errorf("gezählt: %d", b.failures())
	}
}

// Die Bremse zählt NUR Fehlversuche: 20 bekommen 404, der 21. 429 – ein
// gültiger Link geht trotzdem, und ein Erfolg hebt die Sperre nicht auf.
func TestBrakeCountsOnlyFailures(t *testing.T) {
	b := newBench(t)
	b.seedAnna()
	for i := range 25 {
		state := "on"
		if i%2 == 1 {
			state = "off"
		}
		if rec := b.link(annaToken, state, nil); rec.Code != 200 {
			t.Fatalf("gültiger Aufruf %d: %d", i, rec.Code)
		}
	}
	if b.failures() != 0 {
		t.Fatalf("Erfolge gezählt: %d", b.failures())
	}
	for i := range 20 {
		if rec := b.link("gibtesnicht12", "on", nil); rec.Code != 404 {
			t.Fatalf("Fehlversuch %d: %d", i+1, rec.Code)
		}
	}
	if rec := b.link("gibtesnicht12", "on", nil); rec.Code != 429 || rec.Body.String() != textTooMany {
		t.Errorf("21.: %d %q", rec.Code, rec.Body.String())
	}
	if rec := b.link(annaToken, "off", nil); rec.Code != 200 || rec.Body.String() != textOff {
		t.Errorf("gültig trotz Sperre: %d %q", rec.Code, rec.Body.String())
	}
	if rec := b.link("kurz", "on", nil); rec.Code != 429 {
		t.Errorf("nach dem Erfolg: %d", rec.Code)
	}
	if b.failures() != 20 {
		t.Errorf("%d gezählt, erwartet 20 (gesperrt zählt nicht weiter)", b.failures())
	}
}

// Der Token steht nirgends: nicht in der Umleitung, nicht auf einer Seite,
// nicht im Verlauf, nicht im Journal – auch nicht, wenn etwas scheitert. Der
// Bark-Key nur maskiert.
func TestTokenNowhere(t *testing.T) {
	b := newBench(t)
	b.seedAnna()
	var shown []string
	collect := func(rec *httptest.ResponseRecorder) {
		shown = append(shown, rec.Body.String(), rec.Header().Get("Location"))
		if loc := rec.Header().Get("Location"); loc != "" {
			q := strings.TrimPrefix(loc, "mute.php?")
			follow := b.call(http.MethodGet, q, browser, nil)
			shown = append(shown, follow.Body.String(), follow.Header().Get("Location"))
		}
	}
	collect(b.link(annaToken, "on", browser))
	collect(b.link(annaToken, "on", browser))
	collect(b.link(annaToken, "off", browser))
	collect(b.call(http.MethodGet, "key="+annaKey+"&state=on", browser, nil))
	collect(b.call(http.MethodGet, "key="+annaKey+"&state=off", nil, nil))
	collect(b.call(http.MethodGet, "t="+annaToken, browser, nil))
	collect(b.link("gibtesnicht12", "on", browser))
	release := b.fs.Hang(stateTmp)
	collect(b.link(annaToken, "on", browser))
	release()
	b.quiet()
	b.fs.Fail(stateTmp, errors.New("Platte voll"))
	collect(b.link(annaToken, "off", browser))
	collect(b.link(annaToken, "off", nil))
	b.fs.Fail(stateTmp, nil)
	b.quiet()

	hist, _ := b.fs.Get(filepath.Join(dir, "history.jsonl"))
	if len(hist) == 0 {
		t.Fatal("kein Verlauf")
	}
	for name, s := range map[string]string{"Antworten": strings.Join(shown, "\n"), "Verlauf": string(hist), "Journal": b.journal()} {
		for _, secret := range []string{annaToken, annaKey} {
			if strings.Contains(s, secret) {
				t.Errorf("%s enthält %q:\n%s", name, secret, s)
			}
		}
	}
	if !strings.Contains(string(hist), `"anna..."`) {
		t.Errorf("Key nicht maskiert im Verlauf:\n%s", hist)
	}
	if !strings.Contains(b.journal(), "Kurzbefehl") {
		t.Errorf("der Fehlschlag fehlt im Journal:\n%s", b.journal())
	}
}

// Notbetrieb: Die Liste ist nicht lesbar – jeder gut geformte Link bekommt
// die Antwort "speichern fehlgeschlagen" (500), auch als Seite, und NICHTS
// zählt als Fehlversuch (der Token lässt sich nicht nachsehen; das darf nicht
// wie ein falscher aussehen). Was ohne Liste feststeht, bleibt: ohne state
// 400, ein falsch geformter Token ist ein Fehlversuch (wie PHP: geprüft vor
// dem Lesen der Liste), eine Vorschau schaltet nichts.
func TestLinkInEmergencyMode(t *testing.T) {
	f := storetest.New()
	f.Put(filepath.Join(dir, "state.json"), []byte("{kaputt"))
	b := newBenchOn(t, f)
	if !b.c.Store.Emergency() {
		t.Fatal("kein Notbetrieb")
	}
	for i, q := range []string{"t=annatoken001&state=on", "t=annatoken001&state=off", "t=gibtesnicht12&state=on",
		"key=annakey00001&state=on", "key=fremderkey001&state=off"} {
		rec := b.call(http.MethodGet, q, nil, nil)
		if rec.Code != 500 || rec.Body.String() != textStorage || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%d: %d %q %v", i, rec.Code, rec.Body.String(), rec.Header())
		}
	}
	rec := b.link(annaToken, "on", browser)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "<span>Nicht gespeichert</span>") ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("Seite: %d %s", rec.Code, rec.Body.String())
	}
	if b.failures() != 0 {
		t.Errorf("%d Fehlversuche gezählt", b.failures())
	}
	if rec := b.call(http.MethodGet, "t=annatoken001", nil, nil); rec.Code != 400 || rec.Body.String() != textNoState {
		t.Errorf("ohne state: %d %q", rec.Code, rec.Body.String())
	}
	if rec := b.link("annatoken001", "on", map[string]string{"User-Agent": "WhatsApp/2"}); rec.Body.String() != textPreview {
		t.Errorf("Vorschau: %q", rec.Body.String())
	}
	if rec := b.link("kurz", "on", nil); rec.Code != 404 || rec.Body.String() != textUnknown || b.failures() != 1 {
		t.Errorf("falsch geformt: %d %q, %d gezählt", rec.Code, rec.Body.String(), b.failures())
	}
}

// Hängt das Sichern, kommt die Antwort "speichern fehlgeschlagen" nach der
// Frist des Links (2 s) – nicht früher, nicht viel später. Landet das Sichern
// danach doch, gilt die Änderung: Anna ist stumm, der Eintrag steht im
// Verlauf, und die eingeschaltete Meldung mute_changed geht hinaus.
func TestLinkDeadline(t *testing.T) {
	b := newBench(t)
	b.seedAnna()
	b.update(func(d *model.State) {
		d.Notify.Types = map[string]map[string]string{"mute_changed": {"enabled": "1"}}
	})
	release := b.fs.Hang(stateTmp)
	start := time.Now()
	rec := b.link(annaToken, "on", nil)
	if d := time.Since(start); d < underBudget || d > oneBudget {
		t.Errorf("Antwort nach %v, erwartet etwa 2 s", d)
	}
	if rec.Code != 500 || rec.Body.String() != textStorage {
		t.Errorf("%d %q", rec.Code, rec.Body.String())
	}
	if b.anna().Muted {
		t.Error("gilt schon vor dem Sichern")
	}
	if len(b.sent()) != 0 {
		t.Errorf("Meldung vor dem Sichern: %v", b.sent())
	}
	release()
	waitFor(t, "die Änderung gilt", func() bool { return b.anna().Muted })
	if ev := b.keyEvents(); len(ev) != 1 || ev[0].Str("event") != "key_muted" {
		t.Errorf("Verlauf: %v", ev)
	}
	waitFor(t, "mute_changed", func() bool {
		for _, s := range b.sent() {
			if s.Key == statusKey && s.Fields.Get("title") == "Arbeitsmodus" &&
				s.Fields.Get("body") == "[16.11.2026 14:05] Anna hat sich per Kurzbefehl STUMM geschaltet." {
				return true
			}
		}
		return false
	})
	if b.failures() != 0 {
		t.Errorf("gezählt: %d", b.failures())
	}
}

// mute_changed: nur eingeschaltet, nur bei einer Änderung, nie an den
// Betroffenen, und nach der Antwort.
func TestMuteChangedMessage(t *testing.T) {
	b := newBench(t)
	b.seedAnna()
	b.link(annaToken, "on", nil)
	b.link(annaToken, "off", nil)
	b.c.Bg.Wait(10 * time.Second)
	if s := b.sent(); len(s) != 0 {
		t.Fatalf("ab Werk aus, gesendet: %v", s)
	}
	b.update(func(d *model.State) {
		d.Notify.Types = map[string]map[string]string{"mute_changed": {"enabled": "1"}}
	})
	b.link(annaToken, "off", nil) // keine Änderung
	b.c.Bg.Wait(10 * time.Second)
	if s := b.sent(); len(s) != 0 {
		t.Fatalf("ohne Änderung gesendet: %v", s)
	}
	b.call(http.MethodGet, "key="+annaKey+"&state=on", nil, nil)
	b.link(annaToken, "off", nil)
	b.c.Bg.Wait(10 * time.Second)
	s := b.sent()
	if len(s) != 2 {
		t.Fatalf("gesendet: %v", s)
	}
	bodies := map[string]bool{}
	for _, m := range s {
		if m.Key != statusKey || m.Fields.Get("title") != "Arbeitsmodus" || m.Fields.Get("level") != "passive" {
			t.Errorf("%v", m)
		}
		bodies[m.Fields.Get("body")] = true
	}
	for _, want := range []string{"[16.11.2026 14:05] Anna hat sich per Kurzbefehl STUMM geschaltet.",
		"[16.11.2026 14:05] Anna hat sich per Kurzbefehl wieder LAUT geschaltet."} {
		if !bodies[want] {
			t.Errorf("fehlt: %q in %v", want, bodies)
		}
	}
}

// Überfällig stumm, aber das Zurückschalten kam nicht zum Sichern (mutes.Expire
// scheiterte): Verglichen wird mit dem wirksamen Zustand. "on" schaltet neu
// stumm (frisches muted_at, neue Version) statt "bereits stumm"; "off"
// speichert laut (die Box kennt nur den gespeicherten Zustand).
func TestSwitchMuteComparesEffectiveState(t *testing.T) {
	for _, tc := range []struct {
		want, changed, muted bool
	}{{true, true, true}, {false, true, false}} {
		b := newBench(t)
		stale := t0.Unix() - 50000 // länger als die 12 h ab Werk
		b.seedAnna(func(a, _ *model.Recipient) { a.Muted, a.MutedAt = true, stale })
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, err := switchMute(ctx, b.c, annaToken, "", tc.want)
		cancel()
		if err != nil || res.changed != tc.changed {
			t.Errorf("want %v: changed %v, err %v", tc.want, res.changed, err)
		}
		a := b.anna()
		if a.Muted != tc.muted || (tc.muted && a.MutedAt != t0.Unix()) || b.c.Store.State().KeysVersion != 4 {
			t.Errorf("want %v: %+v, Version %d", tc.want, a, b.c.Store.State().KeysVersion)
		}
	}
	// Frisch stumm und "on": nichts zu tun.
	b := newBench(t)
	b.seedAnna(func(a, _ *model.Recipient) { a.Muted, a.MutedAt = true, t0.Unix()-60 })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if res, err := switchMute(ctx, b.c, annaToken, "", true); !errors.Is(err, errSame) || res.changed {
		t.Errorf("frisch stumm: %+v %v", res, err)
	}
}
