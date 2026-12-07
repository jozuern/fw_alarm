package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/store/storetest"
	"fwalarm/internal/webauthn"
	"fwalarm/internal/webauthn/webauthntest"
)

// Anmelden mit Passkey über index.php (Passkey-Spec §5.1, §5.5, §7, §10):
// Reihenfolge fremde Seite → gesperrt → zählen → prüfen → verbrauchen,
// dieselbe Sitzung wie beim Passwort, nebenher die Nutzung sichern. Der
// Authenticator ist der aus webauthntest, angelegt wird über
// webauthn.VerifyRegistration wie später beim echten Anlegen.

const testPublicBase = "https://alarm.example.org"

var testRP = webauthn.RP{ID: "alarm.example.org", Origin: "https://alarm.example.org"}

var b64 = base64.RawURLEncoding

// passkeyBench: Prüfstand der Anmeldung mit brauchbarer RP (Passkeys an).
func passkeyBench(t *testing.T, prepare func(fs *storetest.FaultFS)) *authBench {
	t.Helper()
	b := newAuthBench(t, prepare, prepare == nil)
	b.setCfg(func(c *config.Config) { c.PublicBaseURL = testPublicBase })
	return b
}

// testKey: ein angelegter Passkey – Authenticator, id des Eintrags und der
// Handle seines Kontos.
type testKey struct {
	auth   *webauthntest.Authenticator
	id     string
	handle []byte
}

// newPasskeyEntry legt mit einem neuen Authenticator einen Passkey für
// role an (geprüft wie beim Anlegen) und liefert Eintrag und Authenticator;
// handle ist der Handle des Kontos (base64url).
func newPasskeyEntry(t testing.TB, cfg *config.Config, role, handle string) (model.Passkey, *webauthntest.Authenticator) {
	t.Helper()
	auth := webauthntest.New(webauthn.AlgES256)
	in := auth.Register(testRP, "anlage")
	reg, err := webauthn.VerifyRegistration(in, webauthn.RegistrationExpect{
		RP:              testRP,
		ChallengeOK:     func(string) bool { return true },
		CredentialTaken: func([]byte) bool { return false },
	})
	if err != nil {
		t.Fatalf("Anlage: %v", err)
	}
	user := cfg.DashboardReadonlyUser
	if role == "admin" {
		user = cfg.DashboardUser
	}
	return model.Passkey{
		ID: model.NewPasskeyID(), Role: role, User: user, Label: "Gerät",
		CredentialID: b64.EncodeToString(reg.CredentialID), Alg: reg.Alg,
		PublicKey: b64.EncodeToString(reg.PublicKeySPKI), SignCount: int64(reg.SignCount),
		BackupEligible: reg.BackupEligible, BackupState: reg.BackupState,
		AuthStamp: cfg.AuthStamp(role), CreatedAt: t0.Unix(),
		AttestationObject: b64.EncodeToString(in.AttestationObject),
		ClientDataJSON:    b64.EncodeToString(in.ClientDataJSON),
	}, auth
}

// addPasskey legt einen Passkey für role in der Ablage an.
func (b *authBench) addPasskey(role string) testKey {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var key testKey
	err := b.c.Store.UpdatePasskeys(ctx, func(d *model.Passkeys) error {
		random := make([]byte, 32)
		_, _ = rand.Read(random)
		h := d.EnsureHandle(role, random)
		e, auth := newPasskeyEntry(b.t, b.cfg.Load(), role, h)
		raw, _ := b64.DecodeString(h)
		key = testKey{auth: auth, id: e.ID, handle: raw}
		return d.Add(e)
	}, nil)
	if err != nil {
		b.t.Fatalf("Passkey anlegen: %v", err)
	}
	return key
}

// post schickt ein Formular an index.php von remote; hdr sind zusätzliche
// Kopfzeilen (Name, Wert).
func (b *authBench) post(remote string, form url.Values, hdr ...[2]string) *httptest.ResponseRecorder {
	b.t.Helper()
	r := b.request(http.MethodPost, remote, "", form)
	for _, h := range hdr {
		r.Header.Add(h[0], h[1])
	}
	return b.serveIndex(r)
}

// challenge holt Optionen und liefert die Challenge.
func (b *authBench) challenge(remote string) string {
	b.t.Helper()
	rec := b.post(remote, url.Values{"action": {"passkey_options"}})
	var body struct {
		OK        bool `json:"ok"`
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); rec.Code != 200 || err != nil || !body.OK {
		b.t.Fatalf("Optionen: %d %s", rec.Code, rec.Body.String())
	}
	return body.PublicKey.Challenge
}

// assertion: die Felder einer Anmeldung mit key für challenge.
func assertion(key testKey, challenge string, mut ...webauthntest.Mutation) url.Values {
	in := key.auth.Assert(testRP, challenge, key.handle, mut...)
	return url.Values{
		"action":             {"passkey_login"},
		"id":                 {b64.EncodeToString(in.CredentialID)},
		"client_data":        {b64.EncodeToString(in.ClientDataJSON)},
		"authenticator_data": {b64.EncodeToString(in.AuthenticatorData)},
		"signature":          {b64.EncodeToString(in.Signature)},
		"user_handle":        {b64.EncodeToString(in.UserHandle)},
	}
}

// signCount: Mutation eines zählenden Authenticators.
func signCount(n uint32) webauthntest.Mutation {
	return func(p *webauthntest.Parts) { p.SignCount = n }
}

// expectJSON verlangt Status und Rumpf genau.
func expectJSON(t *testing.T, rec *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if rec.Code != status || rec.Body.String() != body {
		t.Errorf("Antwort %d %s, erwartet %d %s", rec.Code, rec.Body.String(), status, body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type %q", ct)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("ohne Sicherheits-Kopfzeilen")
	}
}

const (
	answerFailed = `{"ok":false,"code":"passkey"}`
	answerOff    = `{"ok":false,"code":"passkey_off"}`
	answerBlock  = `{"ok":false,"code":"blocked"}`
	answerForbid = `{"ok":false,"code":"forbidden"}`
	answerOK     = `{"ok":true,"redirect":"index.php"}`
)

func noCookies(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if sc := rec.Header()["Set-Cookie"]; len(sc) != 0 {
		t.Errorf("Cookie gesetzt: %q", sc)
	}
}

// Die Optionen: genau die Felder aus §5.1, allowCredentials leer (nie
// null), die Challenge ist eine gültige der Anmeldung. Kein Zustand, kein
// Cookie, nichts gezählt.
func TestPasskeyOptions(t *testing.T) {
	b := passkeyBench(t, nil)
	rec := b.post("192.0.2.1", url.Values{"action": {"passkey_options"}})
	pattern := regexp.MustCompile(`^\{"ok":true,"publicKey":\{"challenge":"([A-Za-z0-9_-]{56})","rpId":"alarm\.example\.org",` +
		`"timeout":120000,"userVerification":"required","allowCredentials":\[\]\}\}$`)
	m := pattern.FindStringSubmatch(rec.Body.String())
	if rec.Code != 200 || m == nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if !challengesFor(b.c).valid(m[1], purposeLogin, "", b.clk.Now()) {
		t.Error("Challenge ist keine gültige der Anmeldung")
	}
	if challengesFor(b.c).valid(m[1], purposeRegister, "", b.clk.Now()) {
		t.Error("Challenge gilt auch für die Anlage")
	}
	noCookies(t, rec)
	if _, there := b.loginCount("192.0.2.1"); there {
		t.Error("Optionen gezählt")
	}
	if other := b.challenge("192.0.2.1"); other == m[1] {
		t.Error("zweimal dieselbe Challenge")
	}
	// Mit Port und Pfad: RP-ID nur der Name.
	b.setCfg(func(c *config.Config) { c.PublicBaseURL = "https://Alarm.Example.org:8443/pfad" })
	if rec := b.post("192.0.2.1", url.Values{"action": {"passkey_options"}}); !strings.Contains(rec.Body.String(), `"rpId":"alarm.example.org"`) {
		t.Errorf("RP-ID: %s", rec.Body.String())
	}
}

// Passkeys aus: ohne brauchbare public_base_url oder ohne lesbare
// passkeys.json – Optionen und Anmeldung 404 passkey_off, nichts gezählt,
// die Anmeldeseite ohne Passkey.
func TestPasskeyOff(t *testing.T) {
	check := func(t *testing.T, b *authBench, form url.Values) {
		t.Helper()
		for _, f := range []url.Values{{"action": {"passkey_options"}}, form} {
			rec := b.post("192.0.2.1", f)
			expectJSON(t, rec, 404, answerOff)
			noCookies(t, rec)
		}
		if _, there := b.loginCount("192.0.2.1"); there {
			t.Error("gezählt")
		}
		rec := b.serveIndex(b.request(http.MethodGet, "192.0.2.1", "", nil))
		if strings.Contains(rec.Body.String(), "passkey") {
			t.Errorf("Anmeldeseite mit Passkey:\n%s", rec.Body.String())
		}
	}
	t.Run("ohne public_base_url", func(t *testing.T) {
		b := passkeyBench(t, nil)
		key := b.addPasskey("admin")
		form := assertion(key, b.challenge("192.0.2.9"))
		for _, base := range []string{"", "http://alarm.example.org", "https://192.0.2.1"} {
			b.setCfg(func(c *config.Config) { c.PublicBaseURL = base })
			check(t, b, form)
		}
	})
	t.Run("passkeys.json nicht lesbar", func(t *testing.T) {
		b := passkeyBench(t, func(fs *storetest.FaultFS) {
			fs.Put(filepath.Join(filepath.FromSlash("/daten"), "passkeys.json"), []byte("{kaputt"))
		})
		if _, ok := b.c.Store.Passkeys(); ok {
			t.Fatal("Passkeys lesbar – die Probe prüft nichts")
		}
		check(t, b, url.Values{"action": {"passkey_login"}})
	})
}

// Von einer fremden Seite: 403, nichts gezählt, keine Pause.
func TestPasskeyForeignSite(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("admin")
	form := assertion(key, b.challenge("192.0.2.1"))
	start := b.clk.Now()
	for _, site := range []string{"cross-site", "same-site"} {
		for _, f := range []url.Values{{"action": {"passkey_options"}}, form} {
			rec := b.post("192.0.2.1", f, [2]string{"Sec-Fetch-Site", site})
			expectJSON(t, rec, 403, answerForbid)
			noCookies(t, rec)
		}
	}
	if _, there := b.loginCount("192.0.2.1"); there {
		t.Error("gezählt")
	}
	if !b.clk.Now().Equal(start) {
		t.Error("Pause nach einer fremden Anfrage")
	}
	// Dasselbe Formular von dieser Seite gilt (die Challenge war nicht verbraucht).
	expectJSON(t, b.post("192.0.2.1", form, [2]string{"Sec-Fetch-Site", "same-origin"}), 200, answerOK)
}

// Gelungen: dieselbe Sitzung wie beim Passwort, am Passkey; Geräte-Ausweis;
// OnLogin per Passkey; nebenher backup_state und last_used_at gesichert.
// Der Authenticator zählt nicht (0 und 0, wie iCloud) – dasselbe Formular
// noch einmal scheitert also allein an der einmaligen Challenge.
func TestPasskeyLoginSuccessAndReplay(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("admin")
	var mu sync.Mutex
	var logins []string
	t.Cleanup(func() { OnLogin = nil })
	OnLogin = func(c *core.Core, role, user, ip string, viaPasskey bool) {
		mu.Lock()
		defer mu.Unlock()
		logins = append(logins, fmt.Sprint(role, " ", user, " ", ip, " ", viaPasskey))
	}
	const ip = "192.0.2.20"
	// Ein Fehlversuch vorher: Die Anmeldung als Admin setzt den Zähler zurück.
	if a := b.login(adminUser, "falsch", ip); a.res != LoginFailed {
		t.Fatalf("Fehlversuch: %v", a.res)
	}
	b.clk.Advance(30 * time.Second)
	at := b.clk.Now()
	form := assertion(key, b.challenge(ip))
	rec := b.post(ip, form)
	expectJSON(t, rec, 200, answerOK)
	sc := rec.Header()["Set-Cookie"]
	if len(sc) != 2 || !strings.HasPrefix(sc[0], sessionCookie+"=") || !strings.HasPrefix(sc[1], deviceCookie+"=") {
		t.Fatalf("Cookies: %q", sc)
	}
	s, ok, _ := b.resume(sessionCookieOf(t, rec).Value)
	if !ok || s.Role != "admin" || s.User != adminUser || s.PasskeyID != key.id {
		t.Errorf("Sitzung: %v %+v", ok, s)
	}
	if _, there := b.loginCount(ip); there {
		t.Error("Zähler des Absenders nicht zurückgesetzt")
	}
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	pks, _ := b.c.Store.Passkeys()
	if e, _ := pks.ByID(key.id); e.SignCount != 0 || e.LastUsedAt != at.Unix() || !e.BackupState {
		t.Errorf("Nutzung nicht gesichert: %+v", e)
	}
	mu.Lock()
	if len(logins) != 1 || logins[0] != "admin admin "+ip+" true" {
		t.Errorf("OnLogin: %q", logins)
	}
	mu.Unlock()

	// Dasselbe noch einmal: Die Challenge ist verbraucht – Fehlschlag, gezählt, 1 s Pause.
	before := b.clk.Now()
	rec = b.post(ip, form)
	expectJSON(t, rec, 401, answerFailed)
	noCookies(t, rec)
	if n, _ := b.loginCount(ip); n != 1 {
		t.Errorf("Wiederholung: %d gezählt, erwartet 1", n)
	}
	if got := b.clk.Now().Sub(before); got != failPause {
		t.Errorf("Pause %v, erwartet %v", got, failPause)
	}
}

// Ein zählender Authenticator: Der Zähler wird nebenher gesichert; mit
// neuer Challenge, aber nicht höherem Zähler (Klon-Verdacht) abgelehnt.
func TestPasskeyLoginSignCount(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("admin")
	const ip = "192.0.2.21"
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), signCount(7))), 200, answerOK)
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	pks, _ := b.c.Store.Passkeys()
	if e, _ := pks.ByID(key.id); e.SignCount != 7 {
		t.Errorf("Zähler %d, erwartet 7", e.SignCount)
	}
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), signCount(7))), 401, answerFailed)
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), signCount(8))), 200, answerOK)
}

// fillConsumed füllt die Menge „verbraucht“ mit maxConsumed fremden
// Einträgen, die erst in einer Stunde ablaufen.
func (b *authBench) fillConsumed() {
	set := challengesFor(b.c)
	set.mu.Lock()
	defer set.mu.Unlock()
	for i := range maxConsumed {
		var n [challengeNonceLen]byte
		n[0], n[1], n[2] = byte(i), byte(i>>8), 0xff
		set.consumed[n] = b.clk.Now().Add(time.Hour)
	}
}

const answerBusy = `{"ok":false,"code":"busy"}`

// Ist die Menge „verbraucht“ voll, kann consume eine gültige Anmeldung
// nicht verbrauchen – die Schuld des Servers, nicht des Absenders: 503 busy,
// der Versuch wird zurückgenommen (nie gezählt, nie OnLockout, keine
// Pause), keine Sitzung; das Journal sagt es unter eigenem Namen, höchstens
// einmal je Minute. Füllen kann die Menge nur, wer gültige Passkeys hat –
// ein Kollege mit Lese-Passkey sperrte sonst den Admin aus.
func TestPasskeyLoginConsumedFull(t *testing.T) {
	b := passkeyBench(t, nil)
	journal := b.captureJournal()
	var lockouts atomic.Int32
	t.Cleanup(func() { OnLockout = nil })
	OnLockout = func(*core.Core, string, int) { lockouts.Add(1) }
	b.setCfg(func(c *config.Config) { c.LoginMaxFailures = 2 })
	key := b.addPasskey("admin")
	const ip = "192.0.2.1"
	// Ein Fehlversuch vorher bleibt gezählt.
	if a := b.login(adminUser, "falsch", ip); a.res != LoginFailed {
		t.Fatalf("Fehlversuch: %v", a.res)
	}
	journal()
	b.fillConsumed()
	for i := range 3 {
		ch := b.challenge(ip)
		if !challengesFor(b.c).valid(ch, purposeLogin, "", b.clk.Now()) {
			t.Fatal("Challenge ungültig – die Probe prüft nichts")
		}
		before := b.clk.Now()
		rec := b.post(ip, assertion(key, ch))
		expectJSON(t, rec, 503, answerBusy)
		noCookies(t, rec)
		if n, _ := b.loginCount(ip); n != 1 {
			t.Errorf("Versuch %d: %d gezählt, erwartet 1 (der Fehlversuch davor)", i, n)
		}
		if !b.clk.Now().Equal(before) {
			t.Errorf("Versuch %d: Pause %v", i, b.clk.Now().Sub(before))
		}
		line := journal()
		switch {
		case i == 0 && !strings.Contains(line, `msg="Passkey-Anmeldung nicht möglich: Menge der verbrauchten Challenges voll`):
			t.Errorf("Journal: %q", line)
		case i > 0 && line != "":
			t.Errorf("Versuch %d: Journal %q, erwartet nichts (dieselbe Minute)", i, line)
		}
	}
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if n := lockouts.Load(); n != 0 {
		t.Errorf("OnLockout %d-mal", n)
	}
	if n := len(b.c.Store.Sessions().Sessions); n != 0 {
		t.Errorf("%d Sitzungen", n)
	}
}

// Auch bei voller Menge gilt eine schon verbrauchte Challenge nie: Die
// Wiederholung einer gelungenen Anmeldung scheitert, gezählt, 401.
func TestPasskeyLoginReplayOnFullSet(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("readonly")
	const ip = "192.0.2.2"
	form := assertion(key, b.challenge(ip))
	expectJSON(t, b.post(ip, form), 200, answerOK)
	b.fillConsumed()
	rec := b.post(ip, form)
	expectJSON(t, rec, 401, answerFailed)
	noCookies(t, rec)
	if n, _ := b.loginCount(ip); n != 1 {
		t.Errorf("%d gezählt, erwartet 1", n)
	}
}

// Die Anlage verbraucht ihre Challenge über dieselbe Menge: voll →
// ErrChallengesFull (die Anlage antwortet 503 busy), schon verbraucht oder
// fremd → ErrChallengeUsed.
func TestConsumeRegisterChallenge(t *testing.T) {
	b := passkeyBench(t, nil)
	_, s := b.begin(adminUser, "admin")
	binding := registrationBinding(s.Key, "admin")
	tok := challengesFor(b.c).issue(purposeRegister, binding, b.clk.Now())
	if err := ConsumeRegisterChallenge(b.c, s, tok); err != nil {
		t.Fatalf("erste: %v", err)
	}
	if err := ConsumeRegisterChallenge(b.c, s, tok); !errors.Is(err, ErrChallengeUsed) {
		t.Errorf("zweite: %v", err)
	}
	b.fillConsumed()
	fresh := challengesFor(b.c).issue(purposeRegister, binding, b.clk.Now())
	if err := ConsumeRegisterChallenge(b.c, s, fresh); !errors.Is(err, ErrChallengesFull) {
		t.Errorf("volle Menge: %v", err)
	}
	if err := ConsumeRegisterChallenge(b.c, s, tok); !errors.Is(err, ErrChallengeUsed) {
		t.Errorf("verbrauchte bei voller Menge: %v", err)
	}
	_, other := b.begin(adminUser, "admin")
	if err := ConsumeRegisterChallenge(b.c, other, fresh); !errors.Is(err, ErrChallengeUsed) {
		t.Errorf("fremde Sitzung bei voller Menge: %v", err)
	}
}

// passkeyWrites: wie oft passkeys.json bisher geschrieben wurde.
func (b *authBench) passkeyWrites() int {
	n := 0
	tmp := filepath.Join(filepath.FromSlash("/daten"), "passkeys.json.tmp")
	for _, c := range b.fs.Log() {
		if c.Op == "WriteFileSync" && len(c.Names) == 1 && c.Names[0] == tmp {
			n++
		}
	}
	return n
}

// Ein Passkey ohne Zähler (0 und 0, wie iCloud) mit unverändertem
// backup_state: Eine Anmeldung ändert nur last_used_at – das wird höchstens
// einmal je Minute gesichert. Ein Zähler oder ein anderer backup_state wird
// immer gesichert.
func TestPasskeyTouchCoalesced(t *testing.T) {
	b := passkeyBench(t, nil)
	b.setCfg(func(c *config.Config) { c.LoginMaxFailures = 1000 })
	key := b.addPasskey("readonly")
	const ip = "192.0.2.40"
	login := func(mut ...webauthntest.Mutation) {
		t.Helper()
		expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), mut...)), 200, answerOK)
		if !b.c.Bg.Wait(10 * time.Second) {
			t.Fatal("Arbeit nebenher endet nicht")
		}
	}
	stored := func() model.Passkey {
		pks, _ := b.c.Store.Passkeys()
		e, _ := pks.ByID(key.id)
		return e
	}
	first := b.clk.Now().Unix()
	login()
	writes := b.passkeyWrites()
	if e := stored(); e.LastUsedAt != first {
		t.Fatalf("erste Nutzung: %+v", e)
	}
	b.clk.Advance(59 * time.Second)
	login()
	if e := stored(); e.LastUsedAt != first || b.passkeyWrites() != writes {
		t.Errorf("nach 59 s geschrieben: last_used_at %d, %d Schreibvorgänge statt %d", e.LastUsedAt, b.passkeyWrites(), writes)
	}
	b.clk.Advance(time.Second)
	login()
	if e := stored(); e.LastUsedAt != b.clk.Now().Unix() || b.passkeyWrites() != writes+1 {
		t.Errorf("nach 60 s nicht gesichert: last_used_at %d, %d Schreibvorgänge", e.LastUsedAt, b.passkeyWrites())
	}
	// backup_state ändert sich: sofort gesichert.
	b.clk.Advance(time.Second)
	login(func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagBS })
	if e := stored(); e.BackupState || e.LastUsedAt != b.clk.Now().Unix() {
		t.Errorf("backup_state nicht gesichert: %+v", e)
	}
	// Ein Zähler: jede Anmeldung gesichert.
	for n := uint32(1); n <= 2; n++ {
		b.clk.Advance(time.Second)
		login(signCount(n), func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagBS })
		if e := stored(); e.SignCount != int64(n) || e.LastUsedAt != b.clk.Now().Unix() {
			t.Errorf("Zähler %d nicht gesichert: %+v", n, e)
		}
	}
}

// Ist das Sichern der Nutzung eines Passkeys ohne Zähler noch unterwegs
// (die Platte hängt), sichert eine weitere Anmeldung damit nichts
// zusätzlich – auch nach mehr als einer Minute nicht.
func TestPasskeyTouchInFlight(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("readonly")
	const ip = "192.0.2.41"
	release := b.fs.Hang(filepath.Join(filepath.FromSlash("/daten"), "passkeys.json.tmp"))
	defer release()
	first := b.clk.Now().Unix()
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip))), 200, answerOK)
	b.clk.Advance(2 * time.Minute)
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip))), 200, answerOK)
	release()
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if n := b.passkeyWrites(); n != 2 { // Anlage und die erste Nutzung
		t.Errorf("%d Schreibvorgänge, erwartet 2", n)
	}
	pks, _ := b.c.Store.Passkeys()
	if e, _ := pks.ByID(key.id); e.LastUsedAt != first {
		t.Errorf("last_used_at %d, erwartet %d", e.LastUsedAt, first)
	}
}

// Jede gescheiterte Prüfung: gezählt, 1 s Pause, 401 passkey – die Antwort
// nennt die Prüfung nie, das Journal schon (ohne id, Handle oder Schlüssel).
// Kaputte Felder zählen als Versuch.
func TestPasskeyLoginFailures(t *testing.T) {
	b := passkeyBench(t, nil)
	journal := b.captureJournal()
	admin := b.addPasskey("admin")
	reader := b.addPasskey("readonly")
	fresh := func() url.Values { return assertion(admin, b.challenge("192.0.2.30"), signCount(1)) }
	with := func(name, value string) url.Values {
		f := fresh()
		f.Set(name, value)
		return f
	}
	without := func(name string) url.Values {
		f := fresh()
		f.Del(name)
		return f
	}
	valid := fresh()
	cases := []struct {
		name  string
		form  url.Values
		check string
	}{
		{"Signatur falsch", assertion(admin, b.challenge("192.0.2.30"), func(p *webauthntest.Parts) {
			p.Signature = bytes.Repeat([]byte{0x30}, 70)
		}), "signature"},
		{"andere Herkunft", assertion(admin, b.challenge("192.0.2.30"), func(p *webauthntest.Parts) {
			p.ClientData["origin"] = "https://alarm.example.org.evil"
		}), "origin"},
		{"ohne Bestätigung (UV)", assertion(admin, b.challenge("192.0.2.30"), func(p *webauthntest.Parts) {
			p.Flags &^= webauthntest.FlagUV
		}), "userVerified"},
		{"erfundene Challenge", assertion(admin, b64.EncodeToString(bytes.Repeat([]byte{1}, 42))), "challenge"},
		{"Handle des anderen Kontos", assertion(testKey{auth: reader.auth, handle: admin.handle}, b.challenge("192.0.2.30")), "userHandle"},
		{"unbekannte Credential", assertion(testKey{auth: webauthntest.New(webauthn.AlgES256), handle: admin.handle}, b.challenge("192.0.2.30")), "credentialKnown"},
		{"id fehlt", without("id"), "formField"},
		{"Signatur fehlt", without("signature"), "formField"},
		{"Handle fehlt", without("user_handle"), "formField"},
		{"mit Auffüllung", with("id", valid.Get("id")+"="), "formField"},
		{"Zeilenumbruch", with("client_data", valid.Get("client_data")[:10]+"\n"+valid.Get("client_data")[10:]), "formField"},
		{"Standard-base64", with("signature", strings.NewReplacer("-", "+", "_", "/").Replace(valid.Get("signature"))+"+/"), "formField"},
		{"Handle zu lang", with("user_handle", b64.EncodeToString(make([]byte, 65))), "formField"},
		{"clientData zu lang", with("client_data", b64.EncodeToString(make([]byte, 4097))), "formField"},
		{"authenticatorData zu lang", with("authenticator_data", b64.EncodeToString(make([]byte, 2049))), "formField"},
		{"Signatur zu lang", with("signature", b64.EncodeToString(make([]byte, 1025))), "formField"},
		{"id zu lang", with("id", b64.EncodeToString(make([]byte, 1024))), "formField"},
		{"Handle leer", with("user_handle", ""), "inputSize"},
	}
	b.setCfg(func(c *config.Config) { c.LoginMaxFailures = 1000 })
	// Das Journal: höchstens eine Zeile je Prüfung und Minute (alle Fälle
	// liegen in einer Minute: je 1 s Pause) – die erste je Prüfung steht da,
	// Wiederholungen nicht.
	seen := map[string]int{}
	for i, tc := range cases {
		before := b.clk.Now()
		rec := b.post("192.0.2.30", tc.form)
		expectJSON(t, rec, 401, answerFailed)
		noCookies(t, rec)
		if n, _ := b.loginCount("192.0.2.30"); n != i+1 {
			t.Errorf("%s: %d gezählt, erwartet %d", tc.name, n, i+1)
		}
		if got := b.clk.Now().Sub(before); got != failPause {
			t.Errorf("%s: Pause %v", tc.name, got)
		}
		line := journal()
		seen[tc.check]++
		if seen[tc.check] > 1 {
			if line != "" {
				t.Errorf("%s: Journal %q, erwartet nichts (dieselbe Prüfung in derselben Minute)", tc.name, line)
			}
			continue
		}
		if !strings.Contains(line, `msg=Passkey-Anmeldung abgelehnt`) && !strings.Contains(line, `msg="Passkey-Anmeldung abgelehnt"`) ||
			!strings.Contains(line, "pruefung="+tc.check+" unterdrueckt=0\n") {
			t.Errorf("%s: Journal %q, erwartet pruefung=%s", tc.name, line, tc.check)
		}
		for _, secret := range []string{tc.form.Get("id"), tc.form.Get("user_handle"), admin.id, b64.EncodeToString(admin.handle)} {
			if secret != "" && strings.Contains(line, secret) {
				t.Errorf("%s: Journal nennt %q", tc.name, secret)
			}
		}
	}
	// Eine Minute später steht die Prüfung wieder da, mit der Zahl der
	// dazwischen weggelassenen Zeilen.
	b.clk.Advance(time.Minute)
	expectJSON(t, b.post("192.0.2.30", without("id")), 401, answerFailed)
	if line, want := journal(), fmt.Sprintf("pruefung=formField unterdrueckt=%d\n", seen["formField"]-1); !strings.Contains(line, want) {
		t.Errorf("nach einer Minute: Journal %q, erwartet %q", line, want)
	}
	// Ein ungeprüfter Versuch danach mit der gültigen Antwort gilt – keine
	// der Prüfungen hat die Challenge verbraucht.
	expectJSON(t, b.post("192.0.2.30", valid), 200, answerOK)
}

// captureJournal leitet das Journal des Prüfstands in einen Puffer; die
// gelieferte Funktion gibt zurück, was seit ihrem letzten Aufruf kam.
func (b *authBench) captureJournal() func() string {
	j := &lockedJournal{}
	b.c.Log = slog.New(slog.NewTextHandler(j, nil))
	return j.take
}

// lockedJournal: ein Journal für mehrere Goroutinen.
type lockedJournal struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (j *lockedJournal) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.buf.Write(p)
}

func (j *lockedJournal) take() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	s := j.buf.String()
	j.buf.Reset()
	return s
}

// Gesperrt: Optionen und Anmeldung 429 – auch mit gültiger Antwort; die
// Sperre löst einmal OnLockout aus und gilt auch fürs Passwort (dieselbe
// Bremse).
func TestPasskeyLoginLockout(t *testing.T) {
	b := passkeyBench(t, nil)
	b.setCfg(func(c *config.Config) { c.LoginMaxFailures = 3; c.LoginLockoutWindowSeconds = 60 })
	key := b.addPasskey("admin")
	var mu sync.Mutex
	var lockouts []string
	t.Cleanup(func() { OnLockout = nil })
	OnLockout = func(c *core.Core, ip string, windowSeconds int) {
		mu.Lock()
		defer mu.Unlock()
		lockouts = append(lockouts, fmt.Sprint(ip, " ", windowSeconds))
	}
	const ip = "192.0.2.40"
	valid := assertion(key, b.challenge(ip))
	for range 3 {
		expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagUP })), 401, answerFailed)
	}
	before := b.clk.Now()
	rec := b.post(ip, valid)
	expectJSON(t, rec, 429, answerBlock)
	noCookies(t, rec)
	expectJSON(t, b.post(ip, url.Values{"action": {"passkey_options"}}), 429, answerBlock)
	if !b.clk.Now().Equal(before) {
		t.Error("Pause trotz Sperre")
	}
	if a := b.login(adminUser, adminPass, ip); a.res != LoginBlocked {
		t.Errorf("Passwort nach der Sperre: %v", a.res)
	}
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Meldungen enden nicht")
	}
	mu.Lock()
	if len(lockouts) != 1 || lockouts[0] != ip+" 60" {
		t.Errorf("OnLockout: %q", lockouts)
	}
	mu.Unlock()
	// Anderer Absender: unberührt.
	expectJSON(t, b.post("192.0.2.41", valid), 200, answerOK)
}

// Zwischen der Vorab-Prüfung (throttleBlocked: nicht gesperrt) und dem
// Zählen sperren gleichzeitige Versuche den Absender: ThrottleHit meldet
// gesperrt → 429, keine Prüfung, keine Pause, nichts verbraucht. Der
// Prüfstand schiebt die Versuche deterministisch ein: beim ersten Ablesen
// der Uhr in PasskeyLogin – in throttleBlocked, nachdem es den Stand der
// Bremse gelesen hat. Dass die 429 aus ThrottleHit kommt und nicht schon aus
// throttleBlocked, zeigt der Stapel: Die anderen Versuche laufen in
// throttleBlocked, danach liest ThrottleHit die Uhr (throttleBlocked
// antwortete also „nicht gesperrt“).
func TestPasskeyLoginBlockedWhileCounting(t *testing.T) {
	b := passkeyBench(t, nil)
	b.setCfg(func(c *config.Config) { c.LoginMaxFailures = 3; c.LoginLockoutWindowSeconds = 60 })
	journal := b.captureJournal()
	key := b.addPasskey("admin")
	const ip = "192.0.2.42"
	ch := b.challenge(ip)
	form := assertion(key, ch)
	form.Del("action")
	r := b.request(http.MethodPost, ip, "", form)
	rec := httptest.NewRecorder()
	f, ok := ParseForm(rec, r)
	if !ok {
		t.Fatal("ParseForm")
	}
	fired, counted := false, false
	afterwards := func() { counted = inStack("fwalarm/internal/web.ThrottleHit") }
	others := func() {
		fired = true
		if !inStack("fwalarm/internal/web.throttleBlocked") {
			t.Error("die anderen Versuche liefen nicht in throttleBlocked")
		}
		if throttleBlocked(b.c, "login", ThrottleKey(ip), 3, time.Minute) {
			t.Error("schon vor den anderen Versuchen gesperrt – die Probe prüft nichts")
		}
		for range 3 {
			ThrottleHit(b.c, "login", ThrottleKey(ip), 3, time.Minute)
		}
		b.clk.onNow.Store(&afterwards) // das nächste Ablesen der Uhr in PasskeyLogin
	}
	start := b.clk.Fake.Now() // Fake: löst others nicht aus
	b.clk.onNow.Store(&others)
	SecurityHeaders(b.c, func(w http.ResponseWriter, r *http.Request) { PasskeyLogin(b.c, w, r, f) })(rec, r)
	if !fired {
		t.Fatal("die anderen Versuche liefen nicht")
	}
	if !counted {
		t.Error("ThrottleHit lief nicht – die 429 kam schon aus throttleBlocked")
	}
	expectJSON(t, rec, 429, answerBlock)
	noCookies(t, rec)
	if n, _ := b.loginCount(ip); n != 3 {
		t.Errorf("%d gezählt, erwartet 3 (der gesperrte Versuch zählt nicht)", n)
	}
	if !b.clk.Fake.Now().Equal(start) || len(b.clk.sleeps) != 0 {
		t.Error("Pause trotz Sperre")
	}
	if line := journal(); line != "" {
		t.Errorf("geprüft trotz Sperre: %q", line)
	}
	if !challengesFor(b.c).valid(ch, purposeLogin, "", b.clk.Fake.Now()) {
		t.Error("Challenge verbraucht")
	}
}

// inStack: Die Funktion name (voller Name samt Paket) steht im Stapel des
// Aufrufers.
func inStack(name string) bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	for {
		f, more := frames.Next()
		if f.Function == name {
			return true
		}
		if !more {
			return false
		}
	}
}

// Eine Passkey-Anmeldung des Lese-Kontos nimmt nur ihren eigenen Versuch
// zurück: Fehlversuche am Admin davor bleiben (§10, wie beim Passwort).
func TestPasskeyLoginReaderRefund(t *testing.T) {
	b := passkeyBench(t, nil)
	reader := b.addPasskey("readonly")
	const ip = "192.0.2.50"
	for range 2 {
		if a := b.login(adminUser, "falsch", ip); a.res != LoginFailed {
			t.Fatalf("Fehlversuch: %v", a.res)
		}
	}
	rec := b.post(ip, assertion(reader, b.challenge(ip)))
	expectJSON(t, rec, 200, answerOK)
	if s, ok, _ := b.resume(sessionCookieOf(t, rec).Value); !ok || s.Role != "readonly" || s.User != readerUser || s.PasskeyID != reader.id {
		t.Errorf("Sitzung: %v %+v", ok, s)
	}
	if n, _ := b.loginCount(ip); n != 2 {
		t.Errorf("nach der Leser-Anmeldung %d gezählt, erwartet 2", n)
	}
}

// Die Rolle kommt aus dem Eintrag, und er gilt nur mit den Zugangsdaten,
// mit denen er angelegt wurde: Nach einem Passwortwechsel ist er ungültig.
func TestPasskeyLoginStaleStamp(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("admin")
	_, reader := testHashes()
	b.setCfg(func(c *config.Config) { c.DashboardPasswordHash = reader })
	expectJSON(t, b.post("192.0.2.60", assertion(key, b.challenge("192.0.2.60"))), 401, answerFailed)
	// Anderer Benutzername (gleiches Passwort): ebenso.
	admin, _ := testHashes()
	b.setCfg(func(c *config.Config) { c.DashboardPasswordHash = admin; c.DashboardUser = "chef" })
	expectJSON(t, b.post("192.0.2.60", assertion(key, b.challenge("192.0.2.60"))), 401, answerFailed)
	// Zurück: gilt wieder.
	b.setCfg(func(c *config.Config) { c.DashboardUser = adminUser })
	expectJSON(t, b.post("192.0.2.60", assertion(key, b.challenge("192.0.2.60"))), 200, answerOK)
}

// Im Notbetrieb mit lesbarer passkeys.json geht die Anmeldung; die Nutzung
// wird nicht gesichert (nichts Festes im Notbetrieb).
func TestPasskeyLoginEmergency(t *testing.T) {
	admin, reader := testHashes()
	cfg := &config.Config{DashboardUser: adminUser, DashboardPasswordHash: admin,
		DashboardReadonlyUser: readerUser, DashboardReadonlyPasswordHash: reader}
	handle := bytes.Repeat([]byte{7}, 32)
	doc := model.NewPasskeys()
	h := doc.EnsureHandle("admin", handle)
	e, auth := newPasskeyEntry(t, cfg, "admin", h)
	if err := doc.Add(e); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.FromSlash("/daten")
	b := passkeyBench(t, func(fs *storetest.FaultFS) {
		fs.Put(filepath.Join(dir, "state.json"), []byte("{kaputt"))
		fs.Put(filepath.Join(dir, "passkeys.json"), data)
	})
	if !b.c.Store.Emergency() {
		t.Fatal("kein Notbetrieb")
	}
	key := testKey{auth: auth, id: e.ID, handle: handle}
	rec := b.post("192.0.2.70", assertion(key, b.challenge("192.0.2.70"), signCount(3)))
	expectJSON(t, rec, 200, answerOK)
	if s, ok, _ := b.resume(sessionCookieOf(t, rec).Value); !ok || s.PasskeyID != e.ID {
		t.Errorf("Sitzung im Notbetrieb: %v %+v", ok, s)
	}
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if got, _ := b.fs.Get(filepath.Join(dir, "passkeys.json")); !bytes.Equal(got, data) {
		t.Error("passkeys.json im Notbetrieb geändert")
	}
}

// Ist der Passkey gelöscht, bevor das Nebenher die Nutzung sichert, sichert
// es nichts (Touch findet ihn nicht) und legt ihn nicht wieder an.
func TestPasskeyTouchGone(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("admin")
	other := b.addPasskey("admin")
	b.removePasskey(key.id)
	file := filepath.Join(filepath.FromSlash("/daten"), "passkeys.json")
	before, _ := b.fs.Get(file)
	touchPasskey(b.c, key.id, webauthn.Assertion{SignCount: 9}, b.clk.Now().Unix())
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	pks, _ := b.c.Store.Passkeys()
	if _, there := pks.ByID(key.id); there {
		t.Error("gelöschter Passkey wieder da")
	}
	if _, there := pks.ByID(other.id); !there {
		t.Error("anderer Passkey fort")
	}
	if after, _ := b.fs.Get(file); !bytes.Equal(after, before) {
		t.Error("passkeys.json neu geschrieben, obwohl sich nichts änderte")
	}
}

// Die Anmeldeseite mit Passkeys: meta, Knopf (versteckt), Zeilen und
// passkey.js mit der Version, unter der es ausgeliefert wird; ohne Passkeys
// wie bisher (TestPagesEqualGolden).
func TestLoginPagePasskeyParts(t *testing.T) {
	b := passkeyBench(t, nil)
	rec := b.serveIndex(b.request(http.MethodGet, "192.0.2.1", "", nil))
	body := rec.Body.String()
	v := AssetVersion("assets/app/passkey.js")
	if v == "" {
		t.Fatal("passkey.js nicht eingebettet")
	}
	for _, want := range []string{
		`<meta name="passkey" content="1">`,
		`<script src="assets/app/passkey.js?v=` + v + `" defer></script>`,
		`<button type="button" id="passkey-login" class="btn btn-block is-hidden">Mit Passkey anmelden</button>`,
		`<p class="login-or is-hidden">oder mit Passwort</p>`,
		`<p id="passkey-msg" class="msg login-passkey-msg" aria-live="polite"></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("fehlt: %s", want)
		}
	}
	if strings.Contains(body, "style=") || strings.Contains(body, "<script>") {
		t.Error("Inline-Stil oder -Skript")
	}
}
