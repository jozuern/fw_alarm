package dashapi

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/store/storetest"
	"fwalarm/internal/web"
	"fwalarm/internal/webauthn"
	"fwalarm/internal/webauthn/webauthntest"
)

// Passkeys verwalten über dashboard_api.php (Passkey-Spec §5.2–§5.5, §11):
// Liste, Optionen der Anlage (mit dem Passwort des eigenen Kontos), Anlage
// und Löschen – Rolle und Konto immer aus der Sitzung, das Lese-Konto sieht
// und löscht nur seine eigenen. Der Authenticator ist der aus webauthntest.

const (
	pkBase       = "https://alarm.example.org"
	pkAdminPass  = "admin-pass"
	pkReaderPass = "leser-pass"
)

var pkRP = webauthn.RP{ID: "alarm.example.org", Origin: pkBase}

var b64 = base64.RawURLEncoding

// pkHashes: bcrypt mit dem kleinsten Aufwand – schnell.
var pkHashes = sync.OnceValues(func() (admin, reader string) {
	hash := func(pw string) string {
		h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
		if err != nil {
			panic(err)
		}
		return string(h)
	}
	return hash(pkAdminPass), hash(pkReaderPass)
})

// pkBench: der Prüfstand mit brauchbarer RP und echten Passwort-Hashes –
// vor dem ersten Anmelden (die Sitzung hängt an den Hashes).
func pkBench(t *testing.T) *bench {
	t.Helper()
	return pkBenchOn(t, storetest.New())
}

func pkBenchOn(t *testing.T, f *storetest.FaultFS) *bench {
	t.Helper()
	b := newBenchOn(t, f)
	admin, reader := pkHashes()
	b.setCfg(func(c *config.Config) {
		c.PublicBaseURL = pkBase
		c.DashboardPasswordHash, c.DashboardReadonlyPasswordHash = admin, reader
	})
	return b
}

// pkAnswer: Status und gelesener Rumpf einer Antwort.
type pkAnswer struct {
	code int
	raw  string
	v    map[string]any
}

func (a pkAnswer) str(key string) string { s, _ := a.v[key].(string); return s }

// pkDo: ein POST an dashboard_api.php; schläft die Aktion (1 s Pause nach
// einem falschen Passwort), wird die gestellte Uhr weitergestellt.
func (p person) pkDo(kv ...string) pkAnswer {
	p.b.t.Helper()
	form := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}
	return p.b.pkServe(req("POST", "", form, p.cookie, [2]string{"X-CSRF-Token", p.csrf}))
}

func (b *bench) pkServe(r *http.Request) pkAnswer {
	b.t.Helper()
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.h(rec, r)
	}()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case <-done:
			a := pkAnswer{code: rec.Code, raw: rec.Body.String()}
			if err := json.Unmarshal(rec.Body.Bytes(), &a.v); err != nil {
				b.t.Fatalf("keine JSON-Antwort: %d %s", rec.Code, a.raw)
			}
			return a
		case <-deadline:
			b.t.Fatal("dashboard_api.php antwortet nicht")
		case <-time.After(time.Millisecond):
			if b.clk.Pending() > 0 {
				b.clk.Advance(time.Second)
			}
		}
	}
}

// pkList: die Antwort von passkey_list.
func (p person) pkList() pkAnswer {
	p.b.t.Helper()
	return p.b.pkServe(req("GET", "action=passkey_list", nil, p.cookie))
}

// pkListed: die Einträge von passkey_list.
func (p person) pkListed() []map[string]any {
	p.b.t.Helper()
	a := p.pkList()
	if a.code != 200 || a.v["ok"] != true {
		p.b.t.Fatalf("passkey_list: %d %s", a.code, a.raw)
	}
	var out []map[string]any
	for _, e := range a.v["passkeys"].([]any) {
		out = append(out, e.(map[string]any))
	}
	return out
}

// pkOptions holt die Optionen der Anlage; liefert die Antwort und publicKey.
func (p person) pkOptions(label, password string) (pkAnswer, map[string]any) {
	p.b.t.Helper()
	a := p.pkDo("action", "passkey_register_options", "label", label, "password", password)
	pk, _ := a.v["publicKey"].(map[string]any)
	return a, pk
}

// pkRegister schickt die Anlage mit auth für challenge.
func (p person) pkRegister(auth *webauthntest.Authenticator, label, challenge string, mut ...webauthntest.Mutation) pkAnswer {
	p.b.t.Helper()
	in := auth.Register(pkRP, challenge, mut...)
	return p.pkDo("action", "passkey_register", "label", label,
		"client_data", b64.EncodeToString(in.ClientDataJSON), "attestation_object", b64.EncodeToString(in.AttestationObject))
}

// pkKey: ein angelegter Passkey – Authenticator, id und Handle des Kontos.
type pkKey struct {
	auth   *webauthntest.Authenticator
	id     string
	handle []byte
}

// pkAdd legt über Optionen und Anlage einen Passkey an.
func (p person) pkAdd(label, password string) pkKey {
	p.b.t.Helper()
	a, pk := p.pkOptions(label, password)
	if a.code != 200 || pk == nil {
		p.b.t.Fatalf("Optionen: %d %s", a.code, a.raw)
	}
	handle, err := b64.DecodeString(pk["user"].(map[string]any)["id"].(string))
	if err != nil {
		p.b.t.Fatal(err)
	}
	auth := webauthntest.New(webauthn.AlgES256)
	r := p.pkRegister(auth, label, pk["challenge"].(string))
	if r.code != 200 || r.v["ok"] != true || r.str("id") == "" {
		p.b.t.Fatalf("Anlage: %d %s", r.code, r.raw)
	}
	return pkKey{auth: auth, id: r.str("id"), handle: handle}
}

// pkLogin meldet über index.php mit dem Passkey k an und liefert die
// Sitzung als person (CSRF aus dem Status).
func (b *bench) pkLogin(k pkKey) person {
	b.t.Helper()
	index := web.SecurityHeaders(b.c, web.IndexHandler(b.c))
	post := func(form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/index.php", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = "192.0.2.9:40000"
		rec := httptest.NewRecorder()
		index(rec, r)
		return rec
	}
	var opts struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	}
	rec := post(url.Values{"action": {"passkey_options"}})
	if err := json.Unmarshal(rec.Body.Bytes(), &opts); rec.Code != 200 || err != nil {
		b.t.Fatalf("Optionen der Anmeldung: %d %s", rec.Code, rec.Body.String())
	}
	in := k.auth.Assert(pkRP, opts.PublicKey.Challenge, k.handle)
	rec = post(url.Values{"action": {"passkey_login"},
		"id": {b64.EncodeToString(in.CredentialID)}, "client_data": {b64.EncodeToString(in.ClientDataJSON)},
		"authenticator_data": {b64.EncodeToString(in.AuthenticatorData)}, "signature": {b64.EncodeToString(in.Signature)},
		"user_handle": {b64.EncodeToString(in.UserHandle)}})
	if rec.Code != 200 {
		b.t.Fatalf("Anmeldung mit Passkey: %d %s", rec.Code, rec.Body.String())
	}
	cookie := ""
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == "boss925_dashboard" {
			cookie = ck.Value
		}
	}
	var st struct {
		CSRF string `json:"csrf"`
	}
	if err := json.Unmarshal([]byte(b.statusOf(cookie)), &st); err != nil || st.CSRF == "" {
		b.t.Fatalf("Status der Passkey-Sitzung: %v", err)
	}
	return person{b, cookie, st.CSRF}
}

// alive: Die Sitzung gilt noch (status 200 statt 401).
func (p person) alive() bool {
	p.b.t.Helper()
	return p.b.serve(req("GET", "action=status", nil, p.cookie)).Code == 200
}

// pkFill legt n Passkeys für role direkt in der Ablage an (gültig mit den
// Zugangsdaten von jetzt, außer stale).
func (b *bench) pkFill(role string, n int, stale bool) []model.Passkey {
	b.t.Helper()
	cfg := b.cfg.Load()
	stamp := cfg.AuthStamp(role)
	if stale {
		stamp = "alter-stempel"
	}
	user := cfg.DashboardReadonlyUser
	if role == "admin" {
		user = cfg.DashboardUser
	}
	var made []model.Passkey
	err := b.c.Store.UpdatePasskeys(b.t.Context(), func(d *model.Passkeys) error {
		random := make([]byte, 32)
		_, _ = rand.Read(random)
		d.EnsureHandle(role, random)
		for range n {
			cred := make([]byte, 32)
			_, _ = rand.Read(cred)
			e := model.Passkey{ID: model.NewPasskeyID(), Role: role, User: user, Label: "Gerät",
				CredentialID: b64.EncodeToString(cred), Alg: -7, PublicKey: b64.EncodeToString([]byte("spki")),
				AuthStamp: stamp, CreatedAt: t0.Unix()}
			if err := d.Add(e); err != nil {
				return err
			}
			made = append(made, e)
		}
		return nil
	}, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	return made
}

// stored: die gespeicherten Passkeys.
func (b *bench) stored() []model.Passkey {
	pks, _ := b.c.Store.Passkeys()
	return pks.Entries
}

func (b *bench) loginTries() int {
	return b.c.Store.Runtime().Throttle.Login["192.0.2.1"].Count
}

func wantCode(t *testing.T, a pkAnswer, status int, code string) {
	t.Helper()
	if a.code != status || a.v["ok"] != false || a.str("code") != code {
		t.Errorf("Antwort %d %s, erwartet %d code=%s", a.code, a.raw, status, code)
	}
}

// Die Optionen verlangen einen gültigen Namen (kostet keinen Versuch) und das
// Passwort des eigenen Kontos (zählt in der Bremse login); falsch → 403,
// gesperrt → 429. Angelegt wird dabei nichts außer dem Handle des Kontos.
func TestPasskeyRegisterOptionsPassword(t *testing.T) {
	b := pkBench(t)
	b.setCfg(func(c *config.Config) { c.LoginMaxFailures = 2 })
	admin := b.admin()

	for _, label := range []string{"", strings.Repeat("x", 41), "a\x01b"} {
		a, _ := admin.pkOptions(label, pkAdminPass)
		wantCode(t, a, 400, "label")
	}
	if n := b.loginTries(); n != 0 {
		t.Errorf("ungültiger Name zählt %d Versuche", n)
	}

	before := b.clk.Now()
	a, _ := admin.pkOptions("iPhone", "falsch")
	wantCode(t, a, 403, "password")
	if b.loginTries() != 1 {
		t.Errorf("falsches Passwort: %d gezählt", b.loginTries())
	}
	if got := b.clk.Now().Sub(before); got != time.Second {
		t.Errorf("Pause %v", got)
	}
	// Das Passwort des anderen Kontos gilt nicht.
	a, _ = admin.pkOptions("iPhone", pkReaderPass)
	wantCode(t, a, 403, "password")
	pks, _ := b.c.Store.Passkeys()
	if len(pks.Accounts) != 0 || len(pks.Entries) != 0 {
		t.Errorf("angelegt: %+v", pks)
	}
	a, _ = admin.pkOptions("iPhone", pkAdminPass)
	wantCode(t, a, 429, "blocked")
}

// Die Optionen der Anlage (§5.2): RP, Konto mit Handle, ES256 und RS256,
// auffindbar und bestätigt, keine Attestierung; ausgeschlossen werden nur
// die GÜLTIGEN Passkeys des eigenen Kontos. Der Handle bleibt.
func TestPasskeyRegisterOptions(t *testing.T) {
	b := pkBench(t)
	valid := b.pkFill("admin", 1, false)[0]
	b.pkFill("admin", 1, true)
	pks, _ := b.c.Store.Passkeys()
	handle := pks.Accounts["admin"].Handle

	// Lese-Konto: Der Handle entsteht bei den ersten Optionen und bleibt;
	// displayName „(Lese-Konto)“; nichts vom Admin ausgeschlossen.
	reader := b.reader()
	_, pk := reader.pkOptions("Handy", pkReaderPass)
	user := pk["user"].(map[string]any)
	if user["name"] != "leser" || user["displayName"] != "Alarm-Wächter (Lese-Konto)" {
		t.Errorf("Lese-Konto: %v", user)
	}
	if ex := pk["excludeCredentials"].([]any); len(ex) != 0 {
		t.Errorf("Lese-Konto schließt aus: %v", ex)
	}
	first := user["id"].(string)
	_, pk = reader.pkOptions("Handy", pkReaderPass)
	if pk["user"].(map[string]any)["id"] != first {
		t.Error("Handle des Lese-Kontos gewechselt")
	}
	pks, _ = b.c.Store.Passkeys()
	if pks.Accounts["readonly"].Handle != first || pks.Accounts["admin"].Handle != handle || len(pks.Entries) != 2 {
		t.Errorf("Ablage: %+v", pks)
	}
	theirs := b.pkFill("readonly", 1, false)[0]
	_, pk = reader.pkOptions("Handy", pkReaderPass)
	if ex := pk["excludeCredentials"].([]any); len(ex) != 1 || ex[0].(map[string]any)["id"] != theirs.CredentialID {
		t.Errorf("Lese-Konto schließt aus: %v", ex)
	}

	admin := b.admin()
	a, pk := admin.pkOptions("iPhone", pkAdminPass)
	if a.code != 200 || a.v["ok"] != true {
		t.Fatalf("%d %s", a.code, a.raw)
	}
	challenge := pk["challenge"].(string)
	want := `{"ok":true,"publicKey":{"rp":{"id":"alarm.example.org","name":"Alarm-Wächter"},` +
		`"user":{"id":"` + handle + `","name":"admin","displayName":"Alarm-Wächter (Admin)"},` +
		`"challenge":"` + challenge + `",` +
		`"pubKeyCredParams":[{"type":"public-key","alg":-7},{"type":"public-key","alg":-257}],` +
		`"timeout":120000,"excludeCredentials":[{"type":"public-key","id":"` + valid.CredentialID + `"}],` +
		`"authenticatorSelection":{"residentKey":"required","requireResidentKey":true,"userVerification":"required"},` +
		`"attestation":"none"}}`
	if a.raw != phpText(want) {
		t.Errorf("Optionen\n%s\nerwartet\n%s", a.raw, phpText(want))
	}
	if b.loginTries() != 0 {
		t.Errorf("richtiges Passwort zählt %d", b.loginTries())
	}
}

// Anlegen (ES256): gelistet, im Verlauf (nur für den Admin, Credential
// maskiert) und als Meldung an den Admin; die Challenge gilt einmal.
func TestPasskeyRegister(t *testing.T) {
	b := pkBench(t)
	admin := b.admin()
	_, pk := admin.pkOptions("iPhone", pkAdminPass)
	challenge := pk["challenge"].(string)
	auth := webauthntest.New(webauthn.AlgES256)

	// Eine gescheiterte Prüfung: 400, nichts gespeichert, die Challenge
	// bleibt gültig.
	a := admin.pkRegister(auth, "iPhone", challenge, func(p *webauthntest.Parts) { p.Flags &^= webauthntest.FlagUV })
	wantCode(t, a, 400, "passkey_invalid")
	a = admin.pkRegister(auth, "", challenge)
	wantCode(t, a, 400, "label")
	if len(b.stored()) != 0 {
		t.Fatal("trotz Fehlschlag gespeichert")
	}

	in := auth.Register(pkRP, challenge)
	form := []string{"action", "passkey_register", "label", "iPhone",
		"client_data", b64.EncodeToString(in.ClientDataJSON), "attestation_object", b64.EncodeToString(in.AttestationObject)}
	a = admin.pkDo(form...)
	if a.code != 200 || a.v["ok"] != true || len(a.v) != 2 {
		t.Fatalf("Anlage: %d %s", a.code, a.raw)
	}
	id := a.str("id")
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Meldung endet nicht")
	}

	st := b.stored()
	cred := b64.EncodeToString(auth.CredentialID())
	if len(st) != 1 || st[0].ID != id || st[0].Role != "admin" || st[0].User != "admin" || st[0].Label != "iPhone" ||
		st[0].CredentialID != cred || st[0].Alg != -7 || st[0].AuthStamp != b.cfg.Load().AuthStamp("admin") ||
		st[0].CreatedAt != t0.Unix() || st[0].LastUsedAt != 0 ||
		st[0].ClientDataJSON != b64.EncodeToString(in.ClientDataJSON) ||
		st[0].AttestationObject != b64.EncodeToString(in.AttestationObject) {
		t.Errorf("gespeichert: %+v", st)
	}

	listed := admin.pkListed()
	wantList := `{"ok":true,"enabled":true,"limit":20,"passkeys":[{"id":"` + id + `","role":"admin","user":"admin",` +
		`"label":"iPhone","created_at":` + jsonInt(t0.Unix()) + `,"last_used_at":0,"valid":true,"current":false}]}`
	if got := admin.pkList().raw; got != wantList || len(listed) != 1 {
		t.Errorf("Liste\n%s\nerwartet\n%s", got, wantList)
	}

	ev := b.events(model.EvPasskeyAdded)
	if len(ev) != 1 || ev[0].Str("by") != "admin" || ev[0].Str("account") != "admin" || ev[0].Str("label") != "iPhone" ||
		ev[0].Str("credential") != cred[:6]+"…" || ev[0].Str("ip") != "192.0.2.1" {
		t.Errorf("Verlauf: %v", ev)
	}
	for _, e := range ev {
		raw, _ := json.Marshal(e)
		for _, secret := range []string{cred, st[0].PublicKey, b64.EncodeToString(in.AttestationObject)} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("Verlauf nennt %q", secret)
			}
		}
	}
	// Im Verlauf nur für den Admin.
	logOf := func(p person) string {
		return b.serve(req("GET", "action=log_view&filter=system", nil, p.cookie)).Body.String()
	}
	if got := logOf(admin); !strings.Contains(got, `"event":"passkey_added"`) || !strings.Contains(got, `"credential":"`+cred[:6]) ||
		!strings.Contains(got, `"ip":"192.0.2.1"`) {
		t.Errorf("Verlauf des Admins: %s", got)
	}
	if got := logOf(b.reader()); strings.Contains(got, "passkey_") {
		t.Errorf("Verlauf des Lese-Kontos: %s", got)
	}

	reqs := b.barkTake()
	if len(reqs) != 1 || reqs[0].Key != "statuskey01" ||
		!strings.HasSuffix(reqs[0].Fields.Get("body"), "Passkey 'iPhone' fuer Admin angelegt (von admin, 192.0.2.1).") ||
		reqs[0].Fields.Get("level") != "passive" {
		t.Errorf("Bark: %+v", reqs)
	}

	// Dieselbe Anlage noch einmal: Die Challenge ist verbraucht.
	wantCode(t, admin.pkDo(form...), 400, "passkey_invalid")
	// Derselbe Authenticator mit neuer Challenge: schon vergeben.
	_, pk = admin.pkOptions("iPhone", pkAdminPass)
	wantCode(t, admin.pkRegister(auth, "iPhone 2", pk["challenge"].(string)), 409, "passkey_exists")
	if len(b.stored()) != 1 {
		t.Errorf("%d gespeichert", len(b.stored()))
	}
}

// Dieselbe Anlage zweimal zugleich abgeschickt (je mit eigener Challenge):
// Die zweite nahm ihren Schnappschuss, bevor die erste gesichert war – ihre
// Prüfung findet die Credential-ID also noch nicht. model.Passkeys.Add fängt
// sie in der Änderung ab → 409 passkey_exists, ein Eintrag gespeichert.
func TestPasskeyRegisterConcurrentDouble(t *testing.T) {
	b := pkBench(t)
	admin := b.admin()
	auth := webauthntest.New(webauthn.AlgES256)
	_, pk1 := admin.pkOptions("iPhone", pkAdminPass)
	_, pk2 := admin.pkOptions("iPhone", pkAdminPass)
	clk := &callerClock{Fake: b.clk, caller: "fwalarm/internal/dashapi.handlePasskeyRegister"}
	b.c.Clock = clk
	// Die erste Anlage läuft ganz durch, wenn die zweite die Uhr für
	// created_at abliest: nach Schnappschuss, Prüfung und Verbrauch ihrer
	// Challenge, vor ihrer Änderung.
	var first pkAnswer
	run := func() { first = admin.pkRegister(auth, "iPhone", pk1["challenge"].(string)) }
	clk.fn.Store(&run)
	second := admin.pkRegister(auth, "iPhone 2", pk2["challenge"].(string))
	if clk.fn.Load() != nil {
		t.Fatal("die erste Anlage lief nicht dazwischen")
	}
	if first.code != 200 || first.v["ok"] != true {
		t.Fatalf("erste Anlage: %d %s", first.code, first.raw)
	}
	wantCode(t, second, 409, "passkey_exists")
	if st := b.stored(); len(st) != 1 || st[0].ID != first.str("id") {
		t.Errorf("gespeichert: %+v", st)
	}
	// Die zweite kam wirklich bis in die Änderung: Ihre Challenge ist
	// verbraucht (eine Ablehnung schon in der Prüfung ließe sie gültig).
	a := admin.pkRegister(webauthntest.New(webauthn.AlgES256), "iPad", pk2["challenge"].(string))
	wantCode(t, a, 400, "passkey_invalid")
}

// callerClock: die gestellte Uhr, die einmal fn ausführt, sobald die
// Funktion caller sie unmittelbar abliest – so schiebt ein Test etwas genau
// an diese Stelle.
type callerClock struct {
	*clock.Fake
	caller string
	fn     atomic.Pointer[func()]
}

func (k *callerClock) Now() time.Time {
	pcs := make([]uintptr, 1)
	if runtime.Callers(2, pcs) == 1 {
		if f, _ := runtime.CallersFrames(pcs).Next(); f.Function == k.caller {
			if fn := k.fn.Swap(nil); fn != nil {
				(*fn)()
			}
		}
	}
	return k.Fake.Now()
}

func jsonInt(n int64) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}

// Die Challenge der Anlage gehört zu EINER Sitzung (und Rolle): Eine aus einer
// anderen Sitzung – auch desselben Kontos – oder eine der Anmeldung gilt
// nicht (§13).
func TestPasskeyRegisterChallengeBinding(t *testing.T) {
	b := pkBench(t)
	one, two, reader := b.admin(), b.admin(), b.reader()
	_, pk := one.pkOptions("iPhone", pkAdminPass)
	challenge := pk["challenge"].(string)
	auth := webauthntest.New(webauthn.AlgES256)
	wantCode(t, two.pkRegister(auth, "iPhone", challenge), 400, "passkey_invalid")
	wantCode(t, reader.pkRegister(auth, "iPhone", challenge), 400, "passkey_invalid")
	// Eine Challenge der Anmeldung (index.php) taugt nicht für die Anlage.
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/index.php", strings.NewReader("action=passkey_options"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	web.IndexHandler(b.c)(rec, r)
	var opts struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &opts); err != nil {
		t.Fatal(err)
	}
	wantCode(t, one.pkRegister(auth, "iPhone", opts.PublicKey.Challenge), 400, "passkey_invalid")
	if len(b.stored()) != 0 {
		t.Fatal("gespeichert")
	}
	// Mit der eigenen Sitzung gilt sie.
	if a := one.pkRegister(auth, "iPhone", challenge); a.code != 200 {
		t.Errorf("eigene Sitzung: %d %s", a.code, a.raw)
	}
}

// Höchstens 20 Passkeys je Konto (§5.4): Die Optionen lehnen schon ab (vor
// dem Passwort), und die Anlage noch einmal, wenn es inzwischen voll wurde.
// Das andere Konto ist davon unberührt.
func TestPasskeyLimit(t *testing.T) {
	b := pkBench(t)
	b.pkFill("admin", model.MaxPasskeysPerAccount-1, false)
	admin := b.admin()
	_, pk := admin.pkOptions("Nr. 20", pkAdminPass)
	b.pkFill("admin", 1, true) // ungültige zählen mit
	a, _ := admin.pkOptions("Nr. 21", pkAdminPass)
	wantCode(t, a, 409, "passkey_limit")
	wantCode(t, admin.pkRegister(webauthntest.New(webauthn.AlgES256), "Nr. 20", pk["challenge"].(string)), 409, "passkey_limit")
	if n := len(b.stored()); n != model.MaxPasskeysPerAccount {
		t.Errorf("%d gespeichert", n)
	}
	if b.loginTries() != 0 {
		t.Errorf("%d Versuche gezählt", b.loginTries())
	}
	b.reader().pkAdd("Handy", pkReaderPass)
}

// Das Lese-Konto legt seine eigenen an, sieht und löscht nur diese; eine
// fremde id ist wie eine unbekannte 404 (§5.3). Der Admin sieht beide Konten
// und löscht auch die des Lese-Kontos – dessen Sitzungen mit diesem Passkey
// enden.
func TestPasskeyScope(t *testing.T) {
	b := pkBench(t)
	admin, reader := b.admin(), b.reader()
	mine := admin.pkAdd("iPhone", pkAdminPass)
	theirs := reader.pkAdd("Handy", pkReaderPass)
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Meldungen enden nicht")
	}
	b.barkTake()
	if st := b.stored(); len(st) != 2 || st[1].Role != "readonly" || st[1].User != "leser" ||
		st[1].AuthStamp != b.cfg.Load().AuthStamp("readonly") {
		t.Fatalf("gespeichert: %+v", st)
	}

	ids := func(p person) []string {
		var out []string
		for _, e := range p.pkListed() {
			out = append(out, e["id"].(string)+"/"+e["role"].(string))
		}
		return out
	}
	if got := ids(reader); !slices.Equal(got, []string{theirs.id + "/readonly"}) {
		t.Errorf("Lese-Konto sieht %v", got)
	}
	if got := ids(admin); !slices.Equal(got, []string{mine.id + "/admin", theirs.id + "/readonly"}) {
		t.Errorf("Admin sieht %v", got)
	}

	foreign := reader.pkDo("action", "passkey_delete", "id", mine.id)
	unknown := reader.pkDo("action", "passkey_delete", "id", "0123456789abcdef")
	wantCode(t, foreign, 404, "not_found")
	if foreign.raw != unknown.raw || foreign.code != unknown.code {
		t.Errorf("fremd %s, unbekannt %s", foreign.raw, unknown.raw)
	}
	if len(b.stored()) != 2 || len(b.events(model.EvPasskeyRemoved)) != 0 {
		t.Fatal("fremder Passkey gelöscht")
	}

	// Eine Sitzung des Lese-Kontos mit seinem Passkey; der Admin löscht ihn.
	session := b.pkLogin(theirs)
	if got := session.pkListed(); len(got) != 1 || got[0]["current"] != true {
		t.Errorf("current: %v", got)
	}
	b.clk.Advance(10 * time.Minute) // die Meldung zur Anlage ist länger her (notify: je Konto eine in 10 min)
	a := admin.pkDo("action", "passkey_delete", "id", theirs.id)
	if a.code != 200 || a.raw != `{"ok":true,"ended_own_session":false}` {
		t.Errorf("Löschen: %d %s", a.code, a.raw)
	}
	if session.alive() {
		t.Error("Sitzung des gelöschten Passkeys lebt")
	}
	if !reader.alive() || !admin.alive() {
		t.Error("Passwort-Sitzungen beendet")
	}
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Meldung endet nicht")
	}
	ev := b.events(model.EvPasskeyRemoved)
	if len(ev) != 1 || ev[0].Str("by") != "admin" || ev[0].Str("account") != "readonly" || ev[0].Str("label") != "Handy" ||
		ev[0].Str("credential") != b64.EncodeToString(theirs.auth.CredentialID())[:6]+"…" || ev[0].Str("ip") != "192.0.2.1" {
		t.Errorf("Verlauf: %v", ev)
	}
	if reqs := b.barkTake(); len(reqs) != 1 ||
		!strings.HasSuffix(reqs[0].Fields.Get("body"), "Passkey 'Handy' fuer Lese-Konto entfernt (von admin, 192.0.2.1).") {
		t.Errorf("Bark: %+v", reqs)
	}
	wantCode(t, admin.pkDo("action", "passkey_delete", "id", theirs.id), 404, "not_found")
}

// Wer den Passkey seiner eigenen Sitzung löscht, ist danach abgemeldet
// (ended_own_session); das Lese-Konto darf seine eigenen löschen.
func TestPasskeyDeleteOwn(t *testing.T) {
	b := pkBench(t)
	reader := b.reader()
	k := reader.pkAdd("Handy", pkReaderPass)
	session := b.pkLogin(k)
	a := session.pkDo("action", "passkey_delete", "id", k.id)
	if a.code != 200 || a.raw != `{"ok":true,"ended_own_session":true}` {
		t.Errorf("%d %s", a.code, a.raw)
	}
	if session.alive() || len(b.stored()) != 0 {
		t.Error("nicht gelöscht oder Sitzung lebt")
	}
	if !reader.alive() {
		t.Error("Passwort-Sitzung beendet")
	}
}

// Löschen nimmt die Sitzungen des Passkeys gleich aus sessions.json – nicht
// erst, wenn sie sich wieder melden: Wäre passkeys.json nach einem
// Neustart nicht lesbar, lebten sie sonst wieder auf. Passwort-Sitzungen
// und Sitzungen anderer Passkeys bleiben.
func TestPasskeyDeleteDropsSessions(t *testing.T) {
	b := pkBench(t)
	admin := b.admin()
	gone := admin.pkAdd("iPhone", pkAdminPass)
	kept := admin.pkAdd("iPad", pkAdminPass)
	first, second, other := b.pkLogin(gone), b.pkLogin(gone), b.pkLogin(kept)
	byPasskey := func() map[string]int {
		out := map[string]int{}
		for _, s := range b.c.Store.Sessions().Sessions {
			out[s.PasskeyID]++
		}
		return out
	}
	if got := byPasskey(); got[gone.id] != 2 || got[kept.id] != 1 || got[""] != 1 {
		t.Fatalf("vorher: %v", got)
	}
	if a := admin.pkDo("action", "passkey_delete", "id", gone.id); a.code != 200 {
		t.Fatalf("%d %s", a.code, a.raw)
	}
	if got := byPasskey(); got[gone.id] != 0 || got[kept.id] != 1 || got[""] != 1 {
		t.Errorf("nachher: %v", got)
	}
	if first.alive() || second.alive() || !other.alive() || !admin.alive() {
		t.Error("falsche Sitzungen beendet")
	}
}

// Passkeys aus (keine brauchbare public_base_url): Liste leer mit
// enabled=false, alles andere 409 passkey_off – nichts gezählt.
func TestPasskeyActionsOff(t *testing.T) {
	b := pkBench(t)
	b.pkFill("admin", 1, false)
	b.setCfg(func(c *config.Config) { c.PublicBaseURL = "http://192.0.2.5/" })
	admin := b.admin()
	if a := admin.pkList(); a.code != 200 || a.raw != `{"ok":true,"enabled":false,"limit":20,"passkeys":[]}` {
		t.Errorf("Liste: %d %s", a.code, a.raw)
	}
	a, _ := admin.pkOptions("iPhone", pkAdminPass)
	wantCode(t, a, 409, "passkey_off")
	wantCode(t, admin.pkRegister(webauthntest.New(webauthn.AlgES256), "iPhone", strings.Repeat("A", 56)), 409, "passkey_off")
	wantCode(t, admin.pkDo("action", "passkey_delete", "id", b.stored()[0].ID), 409, "passkey_off")
	if b.loginTries() != 0 || len(b.stored()) != 1 {
		t.Error("gezählt oder gelöscht")
	}
}

// passkeys.json nicht lesbar: Passkeys aus für diesen Lauf – auch dann 409.
func TestPasskeyActionsStoreOff(t *testing.T) {
	f := storetest.New()
	f.Put(filepath.Join(benchDir, "passkeys.json"), []byte("{kaputt"))
	b := pkBenchOn(t, f)
	admin := b.admin()
	if a := admin.pkList(); a.raw != `{"ok":true,"enabled":false,"limit":20,"passkeys":[]}` {
		t.Errorf("Liste: %s", a.raw)
	}
	a, _ := admin.pkOptions("iPhone", pkAdminPass)
	wantCode(t, a, 409, "passkey_off")
}

// Notbetrieb: Die Liste bleibt lesbar; anlegen und löschen gehen nicht –
// die Antwort ist die bekannte des Notbetriebs plus code emergency
// (Passkey-Spec §5.5), kein Versuch gezählt. Die übrigen Aktionen antworten
// im Notbetrieb weiter ohne code.
func TestPasskeyActionsEmergency(t *testing.T) {
	f := storetest.New()
	f.Put(filepath.Join(benchDir, "state.json"), []byte("{kaputt"))
	b := pkBenchOn(t, f)
	if !b.c.Store.Emergency() {
		t.Fatal("kein Notbetrieb")
	}
	admin := b.admin()
	if a := admin.pkList(); a.raw != `{"ok":true,"enabled":true,"limit":20,"passkeys":[]}` {
		t.Errorf("Liste: %s", a.raw)
	}
	emergency := phpText(`{"ok":false,"code":"emergency","message":"Fehler: Notbetrieb – die Empfängerliste ist nicht lesbar, Änderungen sind gerade nicht möglich. Ausweg: Sicherung zurückspielen (server/README.md)."}`)
	for _, a := range []pkAnswer{
		admin.pkDo("action", "passkey_register_options", "label", "iPhone", "password", pkAdminPass),
		admin.pkRegister(webauthntest.New(webauthn.AlgES256), "iPhone", strings.Repeat("A", 56)),
		admin.pkDo("action", "passkey_delete", "id", "0123456789abcdef"),
	} {
		if a.code != 200 || a.raw != emergency {
			t.Errorf("%d %s", a.code, a.raw)
		}
	}
	if b.loginTries() != 0 {
		t.Errorf("%d gezählt", b.loginTries())
	}
	other := admin.pkDo("action", "keys_rename", "id", "1", "label", "Anna B.")
	if other.code != 200 || other.raw != phpText(`{"ok":false,"message":"Fehler: Notbetrieb – die Empfängerliste ist nicht lesbar, Änderungen sind gerade nicht möglich. Ausweg: Sicherung zurückspielen (server/README.md)."}`) {
		t.Errorf("andere Aktion im Notbetrieb: %d %s", other.code, other.raw)
	}
}

// Eine abgelehnte Anlage steht mit dem Namen der Prüfung im Journal – nie
// mit Schlüssel oder Credential.
func TestPasskeyRegisterJournal(t *testing.T) {
	b := pkBench(t)
	var journal bytes.Buffer
	var mu sync.Mutex
	b.c.Log = slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return journal.Write(p)
	}), nil))
	admin := b.admin()
	_, pk := admin.pkOptions("iPhone", pkAdminPass)
	auth := webauthntest.New(webauthn.AlgES256)
	wantCode(t, admin.pkRegister(auth, "iPhone", pk["challenge"].(string), func(p *webauthntest.Parts) {
		p.ClientData["origin"] = "https://evil.example.org"
	}), 400, "passkey_invalid")
	wantCode(t, admin.pkDo("action", "passkey_register", "label", "iPhone", "client_data", "a=", "attestation_object", "AA"),
		400, "passkey_invalid")
	mu.Lock()
	got := journal.String()
	mu.Unlock()
	if !strings.Contains(got, "pruefung=origin") || !strings.Contains(got, "pruefung=formField") {
		t.Errorf("Journal: %s", got)
	}
	if strings.Contains(got, b64.EncodeToString(auth.CredentialID())) {
		t.Error("Journal nennt die Credential")
	}
}

// Ändert sich das Passwort zwischen der Prüfung der Sitzung (web.Resume)
// und dem Lesen der Konfiguration im Handler, gilt die Sitzung mit der
// neuen Fassung nicht mehr: Optionen und Anlage antworten wie eine
// abgelaufene Sitzung (401 {"ok":false}) – kein Passkey mit dem Stempel des
// NEUEN Passworts, kein Versuch gezählt, kein Handle angelegt.
func TestPasskeyRegisterStampChanged(t *testing.T) {
	b := pkBench(t)
	admin := b.admin()
	_, pk := admin.pkOptions("iPhone", pkAdminPass)
	if pk == nil {
		t.Fatal("keine Optionen")
	}
	_, readerHash := pkHashes()
	changePassword := func() {
		b.setCfg(func(c *config.Config) { c.DashboardPasswordHash = readerHash })
	}
	withHandle(t, "passkey_register", func(x *Ctx) {
		changePassword()
		handlePasskeyRegister(x)
	})
	a := admin.pkRegister(webauthntest.New(webauthn.AlgES256), "iPhone", pk["challenge"].(string))
	if a.code != 401 || a.raw != `{"ok":false}` {
		t.Errorf("Anlage: %d %s, erwartet 401 {\"ok\":false}", a.code, a.raw)
	}
	if got := b.stored(); len(got) != 0 {
		t.Errorf("angelegt: %+v", got)
	}

	// Die Optionen ebenso – vor der Passwortprüfung, nichts gezählt.
	b2 := pkBench(t)
	other := b2.admin()
	withHandle(t, "passkey_register_options", func(x *Ctx) {
		b2.setCfg(func(c *config.Config) { c.DashboardPasswordHash = readerHash })
		handlePasskeyRegisterOptions(x)
	})
	a, _ = other.pkOptions("iPhone", pkAdminPass)
	if a.code != 401 || a.raw != `{"ok":false}` {
		t.Errorf("Optionen: %d %s, erwartet 401 {\"ok\":false}", a.code, a.raw)
	}
	if n := b2.loginTries(); n != 0 {
		t.Errorf("%d gezählt", n)
	}
	if pks, _ := b2.c.Store.Passkeys(); len(pks.Accounts) != 0 {
		t.Errorf("Handle angelegt: %+v", pks.Accounts)
	}
}

// Ablehnungen der Anlage stehen höchstens einmal je Prüfung, Konto und
// Minute im Journal (Core.WarnRarely) – wer im Takt kaputte Anlagen schickt,
// füllt das Journal nicht. Die Antwort bleibt jedes Mal dieselbe.
func TestPasskeyRegisterJournalRarely(t *testing.T) {
	b := pkBench(t)
	var journal bytes.Buffer
	var mu sync.Mutex
	b.c.Log = slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return journal.Write(p)
	}), nil))
	lines := func() []string {
		mu.Lock()
		defer mu.Unlock()
		var out []string
		for l := range strings.SplitSeq(strings.TrimSpace(journal.String()), "\n") {
			if strings.Contains(l, "Passkey-Anlage abgelehnt") {
				out = append(out, l)
			}
		}
		journal.Reset()
		return out
	}
	broken := func(p person) pkAnswer {
		return p.pkDo("action", "passkey_register", "label", "iPhone", "client_data", "a=", "attestation_object", "AA")
	}
	admin, reader := b.admin(), b.reader()
	for range 3 {
		wantCode(t, broken(admin), 400, "passkey_invalid")
	}
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], "pruefung=formField konto=admin unterdrueckt=0") {
		t.Errorf("drei gleiche Ablehnungen: %q", got)
	}
	// Ein anderes Konto und eine andere Prüfung haben ihre eigene Zeile.
	wantCode(t, broken(reader), 400, "passkey_invalid")
	_, pk := admin.pkOptions("iPhone", pkAdminPass)
	wantCode(t, admin.pkRegister(webauthntest.New(webauthn.AlgES256), "iPhone", pk["challenge"].(string), func(p *webauthntest.Parts) {
		p.ClientData["origin"] = "https://evil.example.org"
	}), 400, "passkey_invalid")
	got := lines()
	if len(got) != 2 || !strings.Contains(got[0], "pruefung=formField konto=readonly unterdrueckt=0") ||
		!strings.Contains(got[1], "pruefung=origin konto=admin unterdrueckt=0") {
		t.Errorf("anderes Konto, andere Prüfung: %q", got)
	}
	// Eine Minute später wieder eine Zeile – mit der Zahl der weggefallenen.
	b.clk.Advance(time.Minute)
	wantCode(t, broken(admin), 400, "passkey_invalid")
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], "pruefung=formField konto=admin unterdrueckt=2") {
		t.Errorf("nach einer Minute: %q", got)
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// Höchstens passkeyRegisterCap neue Passkeys je Absender und Konto in
// passkeyRegisterCapWindow (Sicherheits-Durchsicht C-L2): darüber 429
// too_many – bei den Optionen vor dem Passwort (kein Versuch verbraucht)
// und bei der Anlage vor der Prüfung. Das andere Konto desselben Absenders
// trifft es nicht; nach einer Stunde geht es wieder. Gezählt wird nur, was
// angelegt wurde; Löschen bleibt frei.
func TestPasskeyRegisterCap(t *testing.T) {
	b := pkBench(t)
	admin, reader := b.admin(), b.reader()
	for range passkeyRegisterCap - 1 {
		k := reader.pkAdd("Handy", pkReaderPass)
		if a := reader.pkDo("action", "passkey_delete", "id", k.id); a.code != 200 {
			t.Fatalf("Löschen: %d %s", a.code, a.raw)
		}
	}
	_, early := reader.pkOptions("Handy 2", pkReaderPass) // noch unter der Grenze
	reader.pkAdd("Handy", pkReaderPass)                   // die letzte erlaubte
	// Optionen von vorher, Anlage jetzt: abgelehnt, nichts angelegt.
	wantCode(t, reader.pkRegister(webauthntest.New(webauthn.AlgES256), "Handy 2", early["challenge"].(string)), 429, codeTooMany)
	if n := len(b.stored()); n != 1 {
		t.Errorf("%d gespeichert, erwartet 1", n)
	}
	tries := b.loginTries()
	a, _ := reader.pkOptions("Handy 3", "falsch")
	wantCode(t, a, 429, codeTooMany)
	if b.loginTries() != tries {
		t.Error("Passwort geprüft")
	}
	admin.pkAdd("iPhone", pkAdminPass) // das andere Konto: frei
	b.clk.Advance(passkeyRegisterCapWindow)
	reader.pkAdd("Handy 4", pkReaderPass) // nach einer Stunde wieder

	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Meldungen enden nicht")
	}
	if n := len(b.events(model.EvPasskeyAdded)) + len(b.events(model.EvPasskeyRemoved)); n != 2*passkeyRegisterCap+1 {
		t.Errorf("%d Einträge im Verlauf, erwartet %d", n, 2*passkeyRegisterCap+1)
	}
}

// Namen neuer Passkeys ohne Zeichen, die die Anzeige verdrehen oder
// unsichtbar sind (Sicherheits-Durchsicht C-I1, model.ValidPasskeyLabel):
// 400 label bei den Optionen und bei der Anlage, nichts angelegt.
func TestPasskeyLabelCharacters(t *testing.T) {
	b := pkBench(t)
	reader := b.reader()
	for _, label := range []string{"iPhone\u202e", "a\u200bb", "a\u2028b"} {
		a, _ := reader.pkOptions(label, pkReaderPass)
		wantCode(t, a, 400, codeLabel)
	}
	_, pk := reader.pkOptions("iPhone", pkReaderPass)
	wantCode(t, reader.pkRegister(webauthntest.New(webauthn.AlgES256), "iPhone\u202e", pk["challenge"].(string)), 400, codeLabel)
	if n := len(b.stored()); n != 0 {
		t.Errorf("%d gespeichert", n)
	}
	reader.pkAdd("Handy 🚒", pkReaderPass)
}
