package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/store/storetest"
)

// Sitzungen (Spec §8; PHP: resume_dashboard_session, is_dashboard_authed,
// dashboard_auth_stamp, refresh_dashboard_cookie, end_dashboard_session).

func keyOfValue(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

func TestSessionRules(t *testing.T) {
	t.Run("erfundene ID: nichts entsteht, kein Cookie", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		real, _ := b.begin(adminUser, "admin")
		before := b.c.Store.Sessions()
		forged := base64.RawURLEncoding.EncodeToString(make([]byte, 32)) // richtige Form, keine Sitzung
		for _, v := range []string{forged, "abcdefabcdefabcdefabcdefabcdef12", real + "x", real[:42],
			strings.Repeat("A", 5000), "../../etc/passwd", keyOfValue(real), ""} {
			s, ok, rec := b.resume(v)
			if ok || s != nil {
				t.Errorf("Cookie %.20q: angemeldet", v)
			}
			if got := rec.Header()["Set-Cookie"]; len(got) != 0 {
				t.Errorf("Cookie %.20q: Set-Cookie %q", v, got)
			}
		}
		if b.c.Store.Sessions() != before {
			t.Error("eine erfundene ID hat die Sitzungen verändert")
		}
	})

	t.Run("Leerlauf: genau 12 h gilt, eine Sekunde mehr nicht", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		first, _ := b.begin(adminUser, "admin")
		second, _ := b.begin(adminUser, "admin")
		b.clk.Set(t0.Add(43200 * time.Second))
		if _, ok, _ := b.resume(first); !ok {
			t.Fatal("nach genau 12 h abgemeldet")
		}
		b.clk.Set(t0.Add(43201 * time.Second))
		s, ok, rec := b.resume(second)
		if ok || s != nil || len(rec.Header()["Set-Cookie"]) != 0 {
			t.Errorf("nach 12 h und 1 s: angemeldet %v, Set-Cookie %q", ok, rec.Header()["Set-Cookie"])
		}
		if _, there := b.c.Store.Sessions().Sessions[keyOfValue(second)]; there {
			t.Error("abgelaufene Sitzung bleibt gespeichert")
		}
		if _, ok, _ := b.resume(first); !ok {
			t.Error("die andere Sitzung (eben benutzt) ist mit abgelaufen")
		}
	})

	t.Run("geändertes Passwort beendet nur die Sitzungen dieses Kontos", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		admin, _ := b.begin(adminUser, "admin")
		reader, _ := b.begin(readerUser, "readonly")
		oldHash := b.cfg.Load().DashboardPasswordHash
		b.setCfg(func(c *config.Config) { c.DashboardPasswordHash = "$2y$10$" + strings.Repeat("x", 53) })
		if s, ok, rec := b.resume(admin); ok || s != nil || len(rec.Header()["Set-Cookie"]) != 0 {
			t.Errorf("Admin nach Passwortwechsel: %v %q", ok, rec.Header()["Set-Cookie"])
		}
		if s, ok, _ := b.resume(reader); !ok || s.Role != "readonly" || s.User != readerUser {
			t.Errorf("Lese-Benutzer nach Passwortwechsel des Admins: %v %+v", ok, s)
		}
		// Zurück auf das alte Passwort: verworfen, nicht nur gesperrt.
		b.setCfg(func(c *config.Config) { c.DashboardPasswordHash = oldHash })
		if _, ok, _ := b.resume(admin); ok {
			t.Error("Admin-Sitzung lebt nach dem Zurückstellen wieder auf")
		}
		admin2, _ := b.begin(adminUser, "admin")
		// Lese-Konto entfernt: seine Sitzung endet, die des Admins bleibt.
		b.setCfg(func(c *config.Config) { c.DashboardReadonlyUser = "" })
		if _, ok, _ := b.resume(reader); ok {
			t.Error("Sitzung des entfernten Lese-Kontos gilt weiter")
		}
		if _, ok, _ := b.resume(admin2); !ok {
			t.Error("Admin-Sitzung endet mit dem Lese-Konto")
		}
		// Benutzername geändert: ebenfalls aus.
		b.setCfg(func(c *config.Config) { c.DashboardUser = "chef" })
		if _, ok, _ := b.resume(admin2); ok {
			t.Error("Admin-Sitzung gilt nach geändertem Benutzernamen")
		}
	})

	t.Run("last_seen höchstens einmal pro Minute", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		v, _ := b.begin(adminUser, "admin")
		key := keyOfValue(v)
		for _, sec := range []int{1, 30, 59} {
			b.clk.Set(t0.Add(time.Duration(sec) * time.Second))
			before := b.c.Store.Sessions()
			_, ok, rec := b.resume(v)
			if !ok || sessionCookieOf(t, rec) == nil {
				t.Fatalf("nach %d s: angemeldet %v, Cookie erneuert %v", sec, ok, sessionCookieOf(t, rec) != nil)
			}
			if b.c.Store.Sessions() != before {
				t.Errorf("nach %d s geschrieben", sec)
			}
		}
		b.clk.Set(t0.Add(60 * time.Second))
		if _, ok, _ := b.resume(v); !ok {
			t.Fatal("nach 60 s abgemeldet")
		}
		if got := b.c.Store.Sessions().Sessions[key].LastSeen; got != t0.Unix()+60 {
			t.Errorf("last_seen nach 60 s = %d, erwartet %d", got, t0.Unix()+60)
		}
	})

	t.Run("neue ID bei jeder Anmeldung", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		v1, s1 := b.begin(adminUser, "admin")
		v2, s2 := b.begin(adminUser, "admin")
		if v1 == v2 || s1.CSRF == s2.CSRF {
			t.Fatal("zwei Anmeldungen, dieselbe ID oder dasselbe CSRF-Token")
		}
		form := regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
		for _, v := range []string{v1, v2} {
			raw, err := base64.RawURLEncoding.DecodeString(v)
			if !form.MatchString(v) || err != nil || len(raw) != 32 {
				t.Errorf("Sitzungs-ID %q: nicht 32 Bytes in URL-Base64", v)
			}
		}
		if !regexp.MustCompile(`^[0-9a-f]{48}$`).MatchString(s1.CSRF) {
			t.Errorf("CSRF-Token %q: erwartet 24 Zufallsbytes als Hex (PHP: bin2hex(random_bytes(24)))", s1.CSRF)
		}
		// Gespeichert unter dem SHA-256 – die ID selbst steht nirgends.
		doc, err := json.Marshal(b.c.Store.Sessions())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(doc), v1) || strings.Contains(string(doc), v2) {
			t.Error("die Sitzungs-ID steht in sessions.json")
		}
		stored := b.c.Store.Sessions().Sessions[keyOfValue(v1)]
		if stored.User != adminUser || stored.Role != "admin" || stored.CSRF != s1.CSRF ||
			stored.AuthStamp != b.cfg.Load().AuthStamp("admin") || stored.CreatedAt != t0.Unix() || stored.LastSeen != t0.Unix() {
			t.Errorf("gespeichert: %+v", stored)
		}
		// Eine neue Anmeldung mit dem alten Cookie: Die alte Sitzung ist fort.
		rec := httptest.NewRecorder()
		s3 := Begin(b.c, rec, b.request(http.MethodPost, "192.0.2.1", v1, nil), adminUser, "admin")
		v3 := sessionCookieOf(t, rec).Value
		if v3 == v1 || s3.CSRF == s1.CSRF {
			t.Error("Neuanmeldung übernimmt die alte ID")
		}
		if _, ok, _ := b.resume(v1); ok {
			t.Error("die alte Sitzung gilt nach der Neuanmeldung weiter")
		}
		for _, v := range []string{v2, v3} {
			if _, ok, _ := b.resume(v); !ok {
				t.Error("eine andere Sitzung endete mit der Neuanmeldung")
			}
		}
	})

	t.Run("unbekannte Rolle gilt als Lese-Rolle", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		v, s := b.begin(readerUser, "chef")
		if s.Role != "readonly" {
			t.Errorf("Begin mit Rolle chef: %q", s.Role)
		}
		if got, ok, _ := b.resume(v); !ok || got.Role != "readonly" {
			t.Errorf("Resume: %v %+v", ok, got)
		}
		// Steht in der Datei eine fremde Rolle, gilt die sichere Richtung.
		b.c.Store.UpdateSessions(func(d *model.Sessions) {
			e := d.Sessions[keyOfValue(v)]
			e.Role = "superuser"
			d.Sessions[keyOfValue(v)] = e
		})
		if got, ok, _ := b.resume(v); !ok || got.Role != "readonly" {
			t.Errorf("Rolle superuser: %v %+v", ok, got)
		}
	})

	t.Run("Abmelden", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		v, s := b.begin(adminUser, "admin")
		other, _ := b.begin(adminUser, "admin")
		req := b.request(http.MethodPost, "192.0.2.1", v, nil)
		rec := httptest.NewRecorder()
		got, ok := Resume(b.c, rec, req)
		if !ok || got.CSRF != s.CSRF {
			t.Fatal("Resume vor dem Abmelden")
		}
		End(b.c, rec, req)
		if n := len(rec.Header()["Set-Cookie"]); n != 1 {
			t.Fatalf("nach dem Abmelden %d Set-Cookie: %q (die Erneuerung muss fort sein)", n, rec.Header()["Set-Cookie"])
		}
		ck := sessionCookieOf(t, rec)
		if ck.Value != "" || ck.MaxAge >= 0 || !strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") {
			t.Errorf("Lösch-Cookie: %q", rec.Header().Get("Set-Cookie"))
		}
		if _, there := b.c.Store.Sessions().Sessions[keyOfValue(v)]; there {
			t.Error("Sitzung nach dem Abmelden gespeichert")
		}
		if _, ok, _ := b.resume(v); ok {
			t.Error("nach dem Abmelden angemeldet")
		}
		if _, ok, _ := b.resume(other); !ok {
			t.Error("Abmelden beendet eine andere Sitzung")
		}
		// Ohne (lebende) Sitzung setzt End nichts und schreibt nichts – PHP
		// schickt ohne Sitzung nie ein Lösch-Cookie: ohne Cookie, mit
		// erfundenem, mit dem eben abgemeldeten.
		before := b.c.Store.Sessions()
		for _, cookie := range []string{"", sessionIDText.EncodeToString(make([]byte, 32)), v} {
			rec = httptest.NewRecorder()
			End(b.c, rec, b.request(http.MethodPost, "192.0.2.1", cookie, nil))
			if got := rec.Header()["Set-Cookie"]; len(got) != 0 {
				t.Errorf("Abmelden ohne Sitzung (%.8q): %q", cookie, got)
			}
		}
		if b.c.Store.Sessions() != before {
			t.Error("Abmelden ohne Sitzung hat geschrieben")
		}
	})

	t.Run("ohne Benutzer, CSRF-Token oder Stempel gilt keine", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		for _, spoil := range []func(*model.Session){
			func(s *model.Session) { s.CSRF = "" },
			func(s *model.Session) { s.User = "" },
			func(s *model.Session) { s.AuthStamp = "" },
		} {
			v, _ := b.begin(adminUser, "admin")
			key := keyOfValue(v)
			b.c.Store.UpdateSessions(func(d *model.Sessions) {
				e := d.Sessions[key]
				spoil(&e)
				d.Sessions[key] = e
			})
			if s, ok, rec := b.resume(v); ok || s != nil || len(rec.Header()["Set-Cookie"]) != 0 {
				t.Errorf("verdorbene Sitzung gilt: %v %q", ok, rec.Header()["Set-Cookie"])
			}
			if _, there := b.c.Store.Sessions().Sessions[key]; there {
				t.Error("verdorbene Sitzung bleibt gespeichert")
			}
		}
	})
}

// Cookie wie PHP dashboard_cookie_options() mit Pfad / : HttpOnly,
// SameSite=Strict, Secure laut vertrautem Proxy (dann mit der Vorsilbe
// __Host-), nie Domain, 12 h – beim Anmelden, bei jeder Erneuerung und beim
// Löschen dieselben Eigenschaften.
func TestSessionCookie(t *testing.T) {
	for _, tc := range []struct {
		name   string
		proxy  bool
		proto  string
		secure bool
	}{
		{"direkt, http", false, "", false},
		{"nicht vertraut, X-Forwarded-Proto https", false, "https", false},
		{"vertrauter Proxy, https", true, "https", true},
		{"vertrauter Proxy, http", true, "http", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newAuthBench(t, nil, true)
			if tc.proxy {
				b.setCfg(func(c *config.Config) { c.TrustedProxies = []string{"192.0.2.1"} })
			}
			// Bei HTTPS heißt das Cookie __Host-boss925_dashboard.
			name := sessionCookie
			if tc.secure {
				name = hostPrefix + sessionCookie
			}
			req := func(cookie string) *http.Request {
				r := b.request(http.MethodGet, "192.0.2.1", "", nil)
				if cookie != "" {
					r.Header.Set("Cookie", name+"="+cookie)
				}
				if tc.proto != "" {
					r.Header.Set("X-Forwarded-Proto", tc.proto)
				}
				return r
			}
			check := func(what string, rec *httptest.ResponseRecorder, maxAge int) {
				t.Helper()
				line := rec.Header().Get("Set-Cookie")
				if len(rec.Header()["Set-Cookie"]) != 1 || strings.Contains(strings.ToLower(line), "domain") {
					t.Errorf("%s: %q", what, rec.Header()["Set-Cookie"])
				}
				ck := cookieOf(t, rec, name)
				if ck == nil {
					t.Fatalf("%s: kein Cookie", what)
				}
				if ck.Path != "/" || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Secure != tc.secure {
					t.Errorf("%s: %q", what, line)
				}
				if ck.MaxAge != maxAge {
					t.Errorf("%s: Max-Age %d, erwartet %d (%q)", what, ck.MaxAge, maxAge, line)
				}
				if maxAge > 0 && !ck.Expires.Equal(b.clk.Now().Add(12*time.Hour).Truncate(time.Second)) {
					t.Errorf("%s: Expires %v (%q)", what, ck.Expires, line)
				}
				if maxAge < 0 && ck.Expires.After(time.Unix(1, 0)) {
					t.Errorf("%s: Expires %v", what, ck.Expires)
				}
			}
			rec := httptest.NewRecorder()
			Begin(b.c, rec, req(""), adminUser, "admin")
			check("Anmeldung", rec, 43200)
			v := cookieOf(t, rec, name).Value
			b.clk.Advance(90 * time.Second)
			rec = httptest.NewRecorder()
			if _, ok := Resume(b.c, rec, req(v)); !ok {
				t.Fatal("Resume")
			}
			check("Erneuerung", rec, 43200)
			if cookieOf(t, rec, name).Value != v {
				t.Error("die Erneuerung trägt eine andere ID")
			}
			rec = httptest.NewRecorder()
			End(b.c, rec, req(v))
			check("Abmelden", rec, -1)
		})
	}
}

// Die Uhr springt zurück: Die Sitzung gilt weiter (last_seen in der Zukunft
// zählt als jetzt) und lebt nach der nächsten Anfrage nicht länger als 12 h.
func TestSessionClockBackwards(t *testing.T) {
	b := newAuthBench(t, nil, true)
	v, _ := b.begin(adminUser, "admin")
	back := t0.Add(-2 * time.Hour)
	b.clk.Set(back)
	if _, ok, rec := b.resume(v); !ok || sessionCookieOf(t, rec) == nil {
		t.Fatal("nach dem Rücksprung der Uhr abgemeldet")
	}
	if got := b.c.Store.Sessions().Sessions[keyOfValue(v)].LastSeen; got != back.Unix() {
		t.Errorf("last_seen = %d, erwartet die neue Zeit %d", got, back.Unix())
	}
	b.clk.Set(back.Add(43201 * time.Second))
	if _, ok, _ := b.resume(v); ok {
		t.Error("die Sitzung lebt nach der Anfrage länger als 12 h (der Rücksprung verlängert sie)")
	}
}

func TestEndAll(t *testing.T) {
	b := newAuthBench(t, nil, true)
	var values []string
	for range 3 {
		v, _ := b.begin(adminUser, "admin")
		values = append(values, v)
	}
	r, _ := b.begin(readerUser, "readonly")
	values = append(values, r)
	EndAll(b.c)
	if n := len(b.c.Store.Sessions().Sessions); n != 0 {
		t.Fatalf("nach EndAll %d Sitzungen", n)
	}
	for _, v := range values {
		if _, ok, rec := b.resume(v); ok || len(rec.Header()["Set-Cookie"]) != 0 {
			t.Error("eine Sitzung gilt nach EndAll")
		}
	}
	// Leer: nichts zu schreiben.
	before := b.c.Store.Sessions()
	EndAll(b.c)
	if b.c.Store.Sessions() != before {
		t.Error("EndAll ohne Sitzungen hat geschrieben")
	}
	// Anmelden geht danach wie immer.
	v, _ := b.begin(adminUser, "admin")
	if _, ok, _ := b.resume(v); !ok {
		t.Error("nach EndAll keine neue Sitzung")
	}
}

func TestSweepSessions(t *testing.T) {
	b := newAuthBench(t, nil, true)
	now := t0.Unix()
	stamp := b.cfg.Load().AuthStamp("admin")
	put := func(key string, s model.Session) {
		b.c.Store.UpdateSessions(func(d *model.Sessions) { d.Sessions[key] = s })
	}
	admin := func(lastSeen int64) model.Session {
		return model.Session{User: adminUser, Role: "admin", CSRF: "c", AuthStamp: stamp, CreatedAt: now - 50000, LastSeen: lastSeen}
	}
	put("frisch", admin(now-100))
	put("genau12h", admin(now-43200))
	put("abgelaufen", admin(now-43201))
	put("uralt", admin(0))
	put("zukunft", admin(now+7200))
	stale := admin(now - 10)
	stale.AuthStamp = "alt"
	put("altes-passwort", stale)
	SweepSessions(b.c)
	got := b.c.Store.Sessions().Sessions
	for _, k := range []string{"abgelaufen", "uralt", "altes-passwort"} {
		if _, there := got[k]; there {
			t.Errorf("%s bleibt", k)
		}
	}
	for _, k := range []string{"frisch", "genau12h", "zukunft"} {
		if _, there := got[k]; !there {
			t.Errorf("%s fehlt", k)
		}
	}
	if got["frisch"].LastSeen != now-100 || got["genau12h"].LastSeen != now-43200 {
		t.Errorf("Sweep ändert last_seen lebender Sitzungen: %+v", got)
	}
	// last_seen aus der Zukunft zählt als jetzt: Die Sitzung lebt höchstens
	// 12 h ab diesem Lauf.
	if got["zukunft"].LastSeen != now {
		t.Errorf("zukunft: last_seen %d, erwartet %d", got["zukunft"].LastSeen, now)
	}
	// Nichts zu tun: nichts geschrieben.
	before := b.c.Store.Sessions()
	SweepSessions(b.c)
	if b.c.Store.Sessions() != before {
		t.Error("Sweep ohne Arbeit hat geschrieben")
	}
	b.clk.Set(t0.Add(43201 * time.Second))
	SweepSessions(b.c)
	if n := len(b.c.Store.Sessions().Sessions); n != 0 {
		t.Errorf("12 h später: %d Sitzungen übrig", n)
	}
}

// CSRFMatches vergleicht in konstanter Zeit; ein leeres Token passt nie.
func TestSessionCSRFMatches(t *testing.T) {
	s := &Session{User: adminUser, Role: "admin", CSRF: "abc123"}
	if !s.CSRFMatches("abc123") {
		t.Error("richtiges Token abgelehnt")
	}
	for _, sent := range []string{"", "abc12", "abc1234", "ABC123", " abc123"} {
		if s.CSRFMatches(sent) {
			t.Errorf("%q angenommen", sent)
		}
	}
	if (&Session{}).CSRFMatches("") || (*Session)(nil).CSRFMatches("abc123") {
		t.Error("leeres Token oder keine Sitzung passt")
	}
	src, err := os.ReadFile("session.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?s)func \(s \*Session\) CSRFMatches.*?subtle\.ConstantTimeCompare`).Match(src) {
		t.Error("CSRFMatches vergleicht nicht mit subtle.ConstantTimeCompare")
	}
}

// Jede Cookie-Kopfzeile, auch mit mehreren Sitzungs-Cookies: kein Absturz;
// angemeldet genau dann, wenn die echte ID unter den ersten 16
// Sitzungs-Cookies steht; sonst kein Set-Cookie; nie etwas geschrieben.
func FuzzSessionCookie(f *testing.F) {
	b := newAuthBench(f, nil, true)
	real, _ := b.begin(adminUser, "admin")
	several := func(values ...string) string {
		parts := make([]string, len(values))
		for i, v := range values {
			parts[i] = sessionCookie + "=" + v
		}
		return strings.Join(parts, "; ")
	}
	forged := sessionIDText.EncodeToString(make([]byte, 32))
	for _, seed := range []string{several(real[:42]), several(real + "x"), several(strings.ToUpper(real)),
		several(keyOfValue(real)), "", several(""), several("abcdefabcdefabcdefabcdefabcdef12"), several(forged),
		several(`"` + real[:41] + `"`), several("a") + "; " + sessionCookie + "=b", several(strings.Repeat("A", 43)),
		several("\x00\xff"), several("x", real), several("x", "y", "z", forged, real), several(forged, forged, forged, real),
		deviceCookie + "=" + real, several(real, "x")} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, header string) {
		req := httptest.NewRequest(http.MethodGet, "/index.php", nil)
		req.Header.Set("Cookie", header)
		want := false
		for i, ck := range req.CookiesNamed(sessionCookie) {
			if i < maxSameNameCookies && ck.Value == real {
				want = true
			}
		}
		before := b.c.Store.Sessions()
		rec := httptest.NewRecorder()
		s, ok := Resume(b.c, rec, req)
		if ok != want {
			t.Fatalf("Kopfzeile %q: angemeldet %v, erwartet %v", header, ok, want)
		}
		ck := sessionCookieOf(t, rec)
		switch {
		case ok && (s.Role != "admin" || ck == nil || ck.Value != real):
			t.Fatalf("Kopfzeile %q: Sitzung %+v, Cookie %v", header, s, ck)
		case !ok && len(rec.Header()["Set-Cookie"]) != 0:
			t.Fatalf("Kopfzeile %q: Set-Cookie %q", header, rec.Header()["Set-Cookie"])
		}
		if b.c.Store.Sessions() != before {
			t.Fatalf("Kopfzeile %q: Sitzungen verändert", header)
		}
	})
}

// Schickt der Browser mehrere Sitzungs-Cookies, zählt unter den ersten 16
// eine LEBENDE Sitzung – die erste des Admins, sonst die erste des
// Lese-Kontos (Spec §6.8, Prüfung A-2): Ein von einer Nachbar-Adresse
// untergeschobenes (auch eine lebende Lese-Sitzung) verdeckt die echte des
// Admins nicht; mehr als 16 werden nicht angesehen; End entfernt genau die,
// die Resume fortsetzt.
func TestSessionCookieAmongSeveral(t *testing.T) {
	b := newAuthBench(t, nil, true)
	admin, sa := b.begin(adminUser, "admin")
	reader, _ := b.begin(readerUser, "readonly")
	forged := sessionIDText.EncodeToString(make([]byte, 32))
	req := func(values ...string) *http.Request {
		r := b.request(http.MethodPost, "192.0.2.1", "", nil)
		parts := make([]string, len(values))
		for i, v := range values {
			parts[i] = sessionCookie + "=" + v
		}
		r.Header.Set("Cookie", strings.Join(parts, "; "))
		return r
	}
	rec := httptest.NewRecorder()
	s, ok := Resume(b.c, rec, req("x", forged, admin))
	if !ok || s.CSRF != sa.CSRF || sessionCookieOf(t, rec) == nil || sessionCookieOf(t, rec).Value != admin {
		t.Errorf("Müll davor: %v %q", ok, rec.Header()["Set-Cookie"])
	}
	// Fünf davor (so viele kann eine Nachbar-Adresse mit Pfad und
	// namenlosen Cookies unterschieben): gefunden.
	junk := func(n int) []string {
		var v []string
		for i := range n {
			v = append(v, sessionIDText.EncodeToString([]byte(strings.Repeat(string(rune('a'+i)), 32))))
		}
		return v
	}
	rec = httptest.NewRecorder()
	if s, ok := Resume(b.c, rec, req(append(junk(5), admin)...)); !ok || s.CSRF != sa.CSRF {
		t.Errorf("fünf davor: %v", ok)
	}
	// Sechzehn davor: das siebzehnte wird nicht angesehen – und nichts gesetzt.
	before := b.c.Store.Sessions()
	rec = httptest.NewRecorder()
	if _, ok := Resume(b.c, rec, req(append(junk(16), admin)...)); ok || len(rec.Header()["Set-Cookie"]) != 0 {
		t.Errorf("an siebzehnter Stelle gefunden: %v %q", ok, rec.Header()["Set-Cookie"])
	}
	if b.c.Store.Sessions() != before {
		t.Error("Suche hat geschrieben")
	}
	rec = httptest.NewRecorder()
	if _, ok := Resume(b.c, rec, req(append(junk(15), admin)...)); !ok {
		t.Error("an sechzehnter Stelle nicht gefunden")
	}
	// Eine abgelaufene davor wird entfernt, die lebende dahinter gilt.
	idle, _ := b.begin(adminUser, "admin")
	b.c.Store.UpdateSessions(func(d *model.Sessions) {
		e := d.Sessions[keyOfValue(idle)]
		e.LastSeen = t0.Unix() - 43201
		d.Sessions[keyOfValue(idle)] = e
	})
	if s, ok, _ := func() (*Session, bool, *httptest.ResponseRecorder) {
		rec := httptest.NewRecorder()
		s, ok := Resume(b.c, rec, req(idle, admin))
		return s, ok, rec
	}(); !ok || s.CSRF != sa.CSRF {
		t.Errorf("abgelaufene davor: %v", ok)
	}
	if _, there := b.c.Store.Sessions().Sessions[keyOfValue(idle)]; there {
		t.Error("die abgelaufene bleibt gespeichert")
	}
	// Zwei lebende, die des Lese-Kontos zuerst (untergeschoben mit längerem
	// Pfad): Die des Admins gilt, End entfernt genau sie.
	r := req(reader, admin)
	rec = httptest.NewRecorder()
	if s, ok := Resume(b.c, rec, r); !ok || s.Role != "admin" || s.CSRF != sa.CSRF {
		t.Fatalf("Lese- vor Admin-Sitzung: %v %+v", ok, s)
	}
	// (rec.Result() hielte den Stand fest – End schreibt in dieselbe Antwort.)
	if got := rec.Header()["Set-Cookie"]; len(got) != 1 || !strings.HasPrefix(got[0], sessionCookie+"="+admin+";") {
		t.Errorf("erneuert wird nicht die Admin-Sitzung: %q", got)
	}
	End(b.c, rec, r)
	if ck := sessionCookieOf(t, rec); ck == nil || ck.MaxAge >= 0 {
		t.Errorf("End: %q", rec.Header()["Set-Cookie"])
	}
	if _, there := b.c.Store.Sessions().Sessions[keyOfValue(admin)]; there {
		t.Error("End ließ die fortgesetzte Sitzung stehen")
	}
	if _, there := b.c.Store.Sessions().Sessions[keyOfValue(reader)]; !there {
		t.Error("End entfernte auch die zweite Sitzung")
	}
	// Zwei lebende des Lese-Kontos: die erste gilt.
	reader2, _ := b.begin(readerUser, "readonly")
	rec = httptest.NewRecorder()
	if s, ok := Resume(b.c, rec, req(reader2, reader)); !ok || s.Role != "readonly" || sessionCookieOf(t, rec).Value != reader2 {
		t.Errorf("zwei Lese-Sitzungen: %v %+v", ok, s)
	}
}

// Höchstens 32 Sitzungen je Konto (Admin und Lese-Konto getrennt): Eine
// Anmeldung darüber beendet die am längsten unbenutzte(n) dieses Kontos –
// wer das Lese-Passwort kennt, kann so weder Speicher noch sessions.json
// wachsen lassen noch die Sitzung des Admins verdrängen.
func TestSessionCapPerAccount(t *testing.T) {
	b := newAuthBench(t, nil, true)
	admin, _ := b.begin(adminUser, "admin")
	var readers []string
	for range 100 {
		b.clk.Advance(time.Second)
		v, _ := b.begin(readerUser, "readonly")
		readers = append(readers, v)
	}
	count := func(role string) int {
		n := 0
		for _, s := range b.c.Store.Sessions().Sessions {
			if s.Role == role {
				n++
			}
		}
		return n
	}
	if n := count("readonly"); n != model.MaxSessionsPerAccount {
		t.Fatalf("%d Lese-Sitzungen, erwartet %d", n, model.MaxSessionsPerAccount)
	}
	for i, v := range readers {
		_, live := b.c.Store.Sessions().Sessions[keyOfValue(v)]
		if want := i >= 100-model.MaxSessionsPerAccount; live != want {
			t.Errorf("Lese-Sitzung %d: lebt %v, erwartet %v", i, live, want)
		}
	}
	if _, ok, _ := b.resume(admin); !ok {
		t.Error("die Admin-Sitzung wurde verdrängt")
	}
	// Eine benutzte Sitzung bleibt: Die älteste Lese-Sitzung wird benutzt
	// (last_seen erneuert), die nächste Anmeldung beendet die zweitälteste.
	oldest, second := readers[100-model.MaxSessionsPerAccount], readers[101-model.MaxSessionsPerAccount]
	b.clk.Advance(2 * time.Minute)
	if _, ok, _ := b.resume(oldest); !ok {
		t.Fatal("älteste lebende Lese-Sitzung abgemeldet")
	}
	b.begin(readerUser, "readonly")
	if _, live := b.c.Store.Sessions().Sessions[keyOfValue(oldest)]; !live {
		t.Error("die eben benutzte Sitzung wurde beendet")
	}
	if _, live := b.c.Store.Sessions().Sessions[keyOfValue(second)]; live {
		t.Error("die am längsten unbenutzte Sitzung lebt weiter")
	}
	// Viele Anmeldungen in derselben Sekunde: Die neue bleibt immer.
	for range 40 {
		v, _ := b.begin(adminUser, "admin")
		if _, ok, _ := b.resume(v); !ok {
			t.Fatal("die neue Admin-Sitzung ist sofort fort")
		}
	}
	if n := count("admin"); n != model.MaxSessionsPerAccount {
		t.Errorf("%d Admin-Sitzungen, erwartet %d", n, model.MaxSessionsPerAccount)
	}
	if n := count("readonly"); n != model.MaxSessionsPerAccount {
		t.Errorf("Admin-Anmeldungen verdrängen Lese-Sitzungen: %d", n)
	}
}

// Bei HTTPS (direkt TLS oder X-Forwarded-Proto https vom vertrauten Proxy)
// heißen beide Cookies __Host-…: Path=/, Secure, ohne Domain – so ein Cookie
// nimmt der Browser von einer Nachbar-Adresse nie an (Prüfung A-2). Gelesen
// wird dann NUR dieser Name; eins ohne Vorsilbe (untergeschoben) zählt
// nicht. Über http (der Prüfstand) gilt umgekehrt nur der Name ohne Vorsilbe.
func TestHostPrefixCookies(t *testing.T) {
	b := newAuthBench(t, nil, true)
	b.setCfg(func(c *config.Config) { c.TrustedProxies = []string{"192.0.2.1"} })
	hostName := hostPrefix + sessionCookie
	req := func(https bool, cookie string) *http.Request {
		r := b.request(http.MethodGet, "192.0.2.1", "", nil)
		if https {
			r.Header.Set("X-Forwarded-Proto", "https")
		}
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		return r
	}
	onlyCookie := func(what string, rec *httptest.ResponseRecorder, name string, secure bool) *http.Cookie {
		t.Helper()
		lines := rec.Header()["Set-Cookie"]
		ck := cookieOf(t, rec, name)
		if len(lines) != 1 || ck == nil || ck.Path != "/" || ck.Secure != secure || ck.Domain != "" ||
			strings.Contains(strings.ToLower(lines[0]), "domain") {
			t.Fatalf("%s: %q", what, lines)
		}
		return ck
	}
	rec := httptest.NewRecorder()
	Begin(b.c, rec, req(true, ""), adminUser, "admin")
	v := onlyCookie("Anmeldung über HTTPS", rec, hostName, true).Value

	// Direkt per TLS: ebenso.
	tlsReq := b.request(http.MethodGet, "203.0.113.5", "", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	rec = httptest.NewRecorder()
	Begin(b.c, rec, tlsReq, adminUser, "admin")
	onlyCookie("Anmeldung über TLS", rec, hostName, true)

	for _, tc := range []struct {
		what   string
		https  bool
		cookie string
		ok     bool
	}{
		{"HTTPS mit __Host-", true, hostName + "=" + v, true},
		{"HTTPS ohne Vorsilbe", true, sessionCookie + "=" + v, false},
		{"http mit __Host-", false, hostName + "=" + v, false},
		{"http ohne Vorsilbe", false, sessionCookie + "=" + v, true},
	} {
		rec := httptest.NewRecorder()
		_, ok := Resume(b.c, rec, req(tc.https, tc.cookie))
		if ok != tc.ok {
			t.Errorf("%s: angemeldet %v", tc.what, ok)
			continue
		}
		if !ok {
			if n := len(rec.Header()["Set-Cookie"]); n != 0 {
				t.Errorf("%s: Set-Cookie %q", tc.what, rec.Header()["Set-Cookie"])
			}
			continue
		}
		name := sessionCookie
		if tc.https {
			name = hostName
		}
		if onlyCookie(tc.what, rec, name, tc.https).Value != v {
			t.Errorf("%s: andere ID erneuert", tc.what)
		}
	}

	// Eine lebende Lese-Sitzung ohne Vorsilbe davor (von einer
	// Nachbar-Adresse mit längerem Pfad) zählt bei HTTPS gar nicht.
	reader, _ := b.begin(readerUser, "readonly")
	rec = httptest.NewRecorder()
	if s, ok := Resume(b.c, rec, req(true, sessionCookie+"="+reader+"; "+hostName+"="+v)); !ok || s.Role != "admin" {
		t.Errorf("untergeschobene Lese-Sitzung ohne Vorsilbe: %v %+v", ok, s)
	}

	// Abmelden über HTTPS löscht das Cookie mit Vorsilbe.
	r := req(true, hostName+"="+v)
	rec = httptest.NewRecorder()
	if _, ok := Resume(b.c, rec, r); !ok {
		t.Fatal("Resume")
	}
	End(b.c, rec, r)
	if ck := onlyCookie("Abmelden", rec, hostName, true); ck.MaxAge >= 0 {
		t.Errorf("Abmelden: %q", rec.Header()["Set-Cookie"])
	}
}

// Passkeys der Sitzungs-Tests: id des Passkeys des Admins und eines des
// Lese-Kontos (erfundene Werte, 16 Zeichen hex).
const (
	adminPasskeyID  = "00000000000000a1"
	readerPasskeyID = "00000000000000b2"
)

// putPasskey legt einen gültigen Passkey mit id für das Konto role an.
func (b *authBench) putPasskey(id, role string, nr byte) {
	b.t.Helper()
	b64 := func(n int, c byte) string { return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{c}, n)) }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := b.c.Store.UpdatePasskeys(ctx, func(d *model.Passkeys) error {
		d.EnsureHandle(role, bytes.Repeat([]byte{nr}, 32))
		return d.Add(model.Passkey{ID: id, Role: role, User: role, Label: "Gerät", CredentialID: b64(16, nr),
			Alg: -7, PublicKey: b64(91, 'k'), AuthStamp: b.cfg.Load().AuthStamp(role), CreatedAt: t0.Unix()})
	}, nil)
	if err != nil {
		b.t.Fatalf("Passkey anlegen: %v", err)
	}
}

// removePasskey entfernt den Passkey mit id.
func (b *authBench) removePasskey(id string) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.c.Store.UpdatePasskeys(ctx, func(d *model.Passkeys) error { _, err := d.Remove(id); return err }, nil); err != nil {
		b.t.Fatalf("Passkey entfernen: %v", err)
	}
}

// beginPasskey meldet user mit role über den Passkey id an (wie nach einer
// Passkey-Anmeldung) und liefert den Wert des Cookies.
func (b *authBench) beginPasskey(user, role, id string) (value string, s *Session) {
	b.t.Helper()
	rec := httptest.NewRecorder()
	s = begin(b.c, rec, b.request(http.MethodPost, "192.0.2.1", "", nil), b.cfg.Load(), user, role, id)
	ck := sessionCookieOf(b.t, rec)
	if ck == nil {
		b.t.Fatal("begin setzt kein Cookie")
	}
	return ck.Value, s
}

// Eine Sitzung aus einer Passkey-Anmeldung hängt an ihrem Passkey (Spec
// §10): Gibt es ihn nicht mehr oder gehört er zum anderen Konto, ist sie
// tot – Resume löscht sie. Ist passkeys.json in diesem Lauf nicht lesbar,
// lebt sie weiter (nicht ausgesperrt zu werden wiegt schwerer, §8.1).
func TestSessionBoundToPasskey(t *testing.T) {
	t.Run("Sitzung trägt Schlüssel und Passkey", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		b.putPasskey(adminPasskeyID, "admin", 'a')
		value, s := b.beginPasskey(adminUser, "admin", adminPasskeyID)
		if s.PasskeyID != adminPasskeyID || s.Key != keyOfValue(value) {
			t.Errorf("begin: %+v", s)
		}
		if got := b.c.Store.Sessions().Sessions[keyOfValue(value)]; got.PasskeyID != adminPasskeyID {
			t.Errorf("gespeichert: %+v", got)
		}
		r, ok, _ := b.resume(value)
		if !ok || r.PasskeyID != adminPasskeyID || r.Key != keyOfValue(value) || r.Role != "admin" {
			t.Errorf("Resume: %v %+v", ok, r)
		}
		pw, ps := b.begin(adminUser, "admin")
		if ps.PasskeyID != "" || ps.Key != keyOfValue(pw) {
			t.Errorf("Passwort-Sitzung: %+v", ps)
		}
	})

	t.Run("Passkey gelöscht: Sitzung fort", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		b.putPasskey(adminPasskeyID, "admin", 'a')
		b.putPasskey(readerPasskeyID, "readonly", 'r')
		value, _ := b.beginPasskey(adminUser, "admin", adminPasskeyID)
		other, _ := b.beginPasskey(readerUser, "readonly", readerPasskeyID)
		pw, _ := b.begin(adminUser, "admin")
		b.removePasskey(adminPasskeyID)
		if _, ok, rec := b.resume(value); ok || len(rec.Result().Cookies()) != 0 {
			t.Errorf("Sitzung des gelöschten Passkeys lebt: %v %q", ok, rec.Header()["Set-Cookie"])
		}
		if _, there := b.c.Store.Sessions().Sessions[keyOfValue(value)]; there {
			t.Error("Sitzung des gelöschten Passkeys bleibt gespeichert")
		}
		for name, v := range map[string]string{"anderer Passkey": other, "Passwort": pw} {
			if _, ok, _ := b.resume(v); !ok {
				t.Errorf("%s: Sitzung beendet", name)
			}
		}
	})

	t.Run("Passkey des anderen Kontos: tot", func(t *testing.T) {
		b := newAuthBench(t, nil, true)
		b.putPasskey(readerPasskeyID, "readonly", 'r')
		value, _ := b.beginPasskey(adminUser, "admin", readerPasskeyID)
		if _, ok, _ := b.resume(value); ok {
			t.Error("Admin-Sitzung mit dem Passkey des Lese-Kontos lebt")
		}
		if _, there := b.c.Store.Sessions().Sessions[keyOfValue(value)]; there {
			t.Error("Sitzung bleibt gespeichert")
		}
	})

	t.Run("passkeys.json nicht lesbar: Sitzung lebt", func(t *testing.T) {
		b := newAuthBench(t, func(fs *storetest.FaultFS) {
			fs.Put(filepath.Join(filepath.FromSlash("/daten"), "passkeys.json"), []byte("{}"))
			fs.FailOp(filepath.Join(filepath.FromSlash("/daten"), "passkeys.json"), "ReadFile", errors.New("E/A-Fehler"))
		}, true)
		if _, ok := b.c.Store.Passkeys(); ok {
			t.Fatal("Passkeys lesbar – die Probe prüft nichts")
		}
		value, _ := b.beginPasskey(adminUser, "admin", adminPasskeyID)
		if _, ok, _ := b.resume(value); !ok {
			t.Error("Passkey-Sitzung beendet, obwohl passkeys.json nur nicht lesbar ist")
		}
		SweepSessions(b.c)
		if _, there := b.c.Store.Sessions().Sessions[keyOfValue(value)]; !there {
			t.Error("Sweep entfernt die Sitzung")
		}
	})
}

// SweepSessions entfernt Sitzungen, deren Passkey fort ist; die übrigen
// bleiben.
func TestSweepSessionsPasskeys(t *testing.T) {
	b := newAuthBench(t, nil, true)
	b.putPasskey(adminPasskeyID, "admin", 'a')
	b.putPasskey(readerPasskeyID, "readonly", 'r')
	const secondAdmin = "00000000000000c3"
	b.putPasskey(secondAdmin, "admin", 'c')
	gone, _ := b.beginPasskey(adminUser, "admin", adminPasskeyID)
	wrongRole, _ := b.beginPasskey(readerUser, "readonly", secondAdmin)
	kept, _ := b.beginPasskey(readerUser, "readonly", readerPasskeyID)
	pw, _ := b.begin(adminUser, "admin")
	b.removePasskey(adminPasskeyID)
	SweepSessions(b.c)
	got := b.c.Store.Sessions().Sessions
	for name, v := range map[string]string{"gelöschter Passkey": gone, "anderes Konto": wrongRole} {
		if _, there := got[keyOfValue(v)]; there {
			t.Errorf("%s: Sitzung bleibt", name)
		}
	}
	for name, v := range map[string]string{"Passkey da": kept, "Passwort": pw} {
		if _, there := got[keyOfValue(v)]; !there {
			t.Errorf("%s: Sitzung fehlt", name)
		}
	}
}

// EndPasskeySessions nimmt genau die Sitzungen des Passkeys aus
// sessions.json – nie Passwort-Sitzungen (auch nicht mit id "") und nie die
// eines anderen Passkeys.
func TestEndPasskeySessions(t *testing.T) {
	b := newAuthBench(t, nil, true)
	b.putPasskey(adminPasskeyID, "admin", 'a')
	b.putPasskey(readerPasskeyID, "readonly", 'b')
	gone1, _ := b.beginPasskey(adminUser, "admin", adminPasskeyID)
	gone2, _ := b.beginPasskey(adminUser, "admin", adminPasskeyID)
	other, _ := b.beginPasskey(readerUser, "readonly", readerPasskeyID)
	password, _ := b.begin(adminUser, "admin")
	EndPasskeySessions(b.c, "")
	if n := len(b.c.Store.Sessions().Sessions); n != 4 {
		t.Fatalf("id \"\": %d Sitzungen, erwartet 4", n)
	}
	EndPasskeySessions(b.c, adminPasskeyID)
	got := b.c.Store.Sessions().Sessions
	for value, want := range map[string]bool{gone1: false, gone2: false, other: true, password: true} {
		if _, there := got[keyOfValue(value)]; there != want {
			t.Errorf("Sitzung %s…: da=%v, erwartet %v", value[:6], there, want)
		}
	}
}
