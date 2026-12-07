package web

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"errors"
	"net/http"
	"sync"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/webauthn"
)

// Anmelden mit Passkey über index.php (Passkey-Spec §5.1, §5.5, §7, §10):
// POST action=passkey_options liefert die Optionen für
// navigator.credentials.get(), POST action=passkey_login prüft die Antwort
// des Browsers und meldet an – mit demselben Schluss wie das Passwort
// (finishLogin). Antworten sind JSON; abgelehnte nennen nur den code (§5.5),
// nie die Prüfung, ein Konto oder einen Passkey.
//
// Dazu die Bausteine der Anlage für dashboard_api.php (Passkey-Spec §5.2):
// Optionen (RegisterOptions), Felder (RegistrationFields) und die an die
// Sitzung gebundene Challenge (RegisterChallengeOK,
// ConsumeRegisterChallenge).

// Codes der Antworten (Passkey-Spec §5.5).
const (
	codePasskeyOff = "passkey_off" // 404: Passkeys nicht möglich oder Ablage nicht lesbar
	codeForbidden  = "forbidden"   // 403: von einer fremden Seite
	codeBlocked    = "blocked"     // 429: Absender gesperrt
	codePasskey    = "passkey"     // 401: Anmeldung gescheitert (jede Prüfung)
	codeBusy       = "busy"        // 503: Menge der verbrauchten Challenges voll – nichts gezählt
)

// Werte der Optionen (Passkey-Spec §5.1): 120 s für Face ID und Co.,
// Bestätigung (PIN, Biometrie) Pflicht.
const (
	passkeyTimeoutMS        = 120000
	passkeyUserVerification = "required"
)

// passkeyTouchTimeout: so lange darf das Sichern der Nutzung nebenher
// warten (Frist der Oberfläche).
const passkeyTouchTimeout = 5 * time.Second

// passkeyTouchEvery: Ändert eine Anmeldung nur last_used_at (kein Zähler,
// backup_state gleich), wird das höchstens so oft gesichert.
const passkeyTouchEvery = 60

// Namen im Journal für Ablehnungen außerhalb von webauthn.VerifyAssertion.
const (
	checkFormField     = "formField"     // ein Feld fehlt, ist kein kanonisches base64url oder zu lang
	checkChallengeUsed = "challengeUsed" // consume lehnte ab: schon verbraucht (gleichzeitige Wiederholung)
)

// passkeyFields: die Felder einer Anmeldung (base64url) mit ihrer Grenze in
// Bytes nach dem Dekodieren (Passkey-Spec §13 „Grenzen je Feld“).
var passkeyFields = []struct {
	name string
	max  int
}{
	{"id", 1023},
	{"client_data", 4096},
	{"authenticator_data", 2048},
	{"signature", 1024},
	{"user_handle", 64},
}

// errPasskeyGone: Der Passkey wurde gelöscht, bevor seine Nutzung gesichert
// war – dann wird nichts geschrieben.
var errPasskeyGone = errors.New("Passkey inzwischen gelöscht")

// PasskeysOn: Passkeys sind möglich – die RP aus public_base_url der
// Fassung cfg ist brauchbar (Passkey-Spec §9) UND passkeys.json war beim
// Start lesbar (§8.1). Liefert die RP und den Schnappschuss der Passkeys.
// Auch im Notbetrieb an (Anmelden geht, nur gesichert wird nichts). Der
// Aufrufer gibt die Fassung mit, damit RP, Gültigkeit der Einträge und
// Sitzung aus EINER Fassung kommen.
func PasskeysOn(c *core.Core, cfg *config.Config) (config.PasskeyRP, *model.Passkeys, bool) {
	rp, ok := cfg.PasskeyRP()
	if !ok {
		return config.PasskeyRP{}, nil, false
	}
	pks, ok := c.Store.Passkeys()
	if !ok {
		return config.PasskeyRP{}, nil, false
	}
	return rp, pks, true
}

// passkeyRefused antwortet mit {"ok":false,"code":code}.
func passkeyRefused(w http.ResponseWriter, status int, code string) {
	JSON(w, status, Object{{"ok", false}, {"code", code}})
}

// PasskeyOptions ist POST index.php action=passkey_options: Optionen für
// navigator.credentials.get() mit einer neuen Challenge der Anmeldung (ohne
// Bindung) und leerem allowCredentials (auffindbare Passkeys). Kein Zustand
// je Aufruf (Passkey-Spec §7) – deshalb keine eigene Bremse; nichts wird
// gezählt. Aus: 404 passkey_off; fremde Seite: 403; gesperrter Absender:
// 429, damit die Seite es gleich sagt.
func PasskeyOptions(c *core.Core, w http.ResponseWriter, r *http.Request) {
	cfg := c.Cfg()
	rp, _, on := PasskeysOn(c, cfg)
	if !on {
		passkeyRefused(w, http.StatusNotFound, codePasskeyOff)
		return
	}
	if fromForeignSite(r) {
		passkeyRefused(w, http.StatusForbidden, codeForbidden)
		return
	}
	limit, window, _ := loginLimits(cfg)
	if throttleBlocked(c, "login", ThrottleKey(ClientIP(c, r)), limit, window) {
		passkeyRefused(w, http.StatusTooManyRequests, codeBlocked)
		return
	}
	token := challengesFor(c).issue(purposeLogin, "", c.Clock.Now())
	JSON(w, http.StatusOK, Object{{"ok", true}, {"publicKey", Object{
		{"challenge", token},
		{"rpId", rp.ID},
		{"timeout", passkeyTimeoutMS},
		{"userVerification", passkeyUserVerification},
		{"allowCredentials", []any{}}, // [] – nie null
	}}})
}

// PasskeyLogin ist POST index.php action=passkey_login (Felder id,
// client_data, authenticator_data, signature, user_handle – base64url). In
// dieser Reihenfolge (Passkey-Spec §5.1):
//
//  0. Passkeys aus → 404 passkey_off, nichts gezählt.
//  1. Von einer fremden Seite → 403, nichts gezählt.
//  2. Absender gesperrt → 429.
//  3. Den Versuch zählen (Bremse login), VOR der Prüfung – auch einen mit
//     kaputten Feldern: Wer probiert, zahlt mit einem Versuch. Inzwischen
//     gesperrt → 429.
//  4. Felder streng lesen und prüfen (webauthn.VerifyAssertion) gegen EINEN
//     Schnappschuss der Passkeys und EINE Fassung der Konfiguration: RP,
//     Gültigkeit des Eintrags (auth_stamp) und Sitzung kommen aus ihr.
//  5. Challenge verbrauchen – lehnt consume ab (schon verbraucht, auch von
//     einer gleichzeitigen Wiederholung), ist es ein Fehlschlag. Ist nur
//     die Menge „verbraucht“ voll (consumeFull), ist es die Last des
//     Servers: Versuch zurückgenommen, keine Pause, kein OnLockout, Journal
//     (ChallengesFull), 503 busy.
//  6. Erfolg: finishLogin mit Rolle aus dem Eintrag, nie aus der Anfrage;
//     nebenher Zähler, backup_state und last_used_at sichern (touchNeeded)
//     → 200 {"ok":true,"redirect":"index.php"} samt Cookies.
//  7. Fehlschlag: Journal mit dem Namen der Prüfung (nie id, Handle oder
//     Schlüssel; höchstens eine Zeile je Prüfung und Minute); loginFailed
//     (OnLockout an der Grenze, 1 s Pause); 401 passkey – die Antwort
//     nennt die Prüfung nie.
//
// Kein Platz aus den Passwort-Reihen: Die Prüfung kostet eine
// Signaturprüfung, keine Argon2-Rechnung.
func PasskeyLogin(c *core.Core, w http.ResponseWriter, r *http.Request, f *Form) {
	cfg := c.Cfg() // eine Fassung für RP, Grenzen, Prüfung und Sitzung
	rp, pks, on := PasskeysOn(c, cfg)
	if !on {
		passkeyRefused(w, http.StatusNotFound, codePasskeyOff)
		return
	}
	if fromForeignSite(r) {
		passkeyRefused(w, http.StatusForbidden, codeForbidden)
		return
	}
	limit, window, windowSeconds := loginLimits(cfg)
	ip := ClientIP(c, r)
	who := ThrottleKey(ip)
	if throttleBlocked(c, "login", who, limit, window) {
		passkeyRefused(w, http.StatusTooManyRequests, codeBlocked)
		return
	}
	hit := ThrottleHit(c, "login", who, limit, window)
	if hit.Blocked {
		passkeyRefused(w, http.StatusTooManyRequests, codeBlocked)
		return
	}
	entry, a, failed := verifyPasskeyLogin(c, cfg, rp, pks, f)
	if failed == "" {
		switch challengesFor(c).consume(a.Challenge, purposeLogin, "", c.Clock.Now()) {
		case consumed:
		case consumeFull:
			// Die Last des Servers, kein Fehlversuch: den Versuch
			// zurücknehmen, keine Pause, kein OnLockout.
			throttleRefund(c, "login", who, hit)
			ChallengesFull(c, "Passkey-Anmeldung")
			passkeyRefused(w, http.StatusServiceUnavailable, codeBusy)
			return
		default:
			failed = checkChallengeUsed
		}
	}
	if failed != "" {
		// Höchstens eine Zeile je Prüfung und Minute: Über 500 gezählten
		// Absendern zählt die Bremse neue nicht mehr – viele /64-Netze
		// füllten sonst das Journal.
		c.WarnRarely("passkey-login:"+failed, "Passkey-Anmeldung abgelehnt", "pruefung", failed)
		loginFailed(c, ip, hit, limit, windowSeconds)
		passkeyRefused(w, http.StatusUnauthorized, codePasskey)
		return
	}
	finishLogin(c, w, r, cfg, AccountUser(cfg, entry.Role), entry.Role, ip, who, hit, devicePassesOf(c, r, cfg), entry.ID)
	if now := c.Clock.Now().Unix(); touchNeeded(c, entry, a, now) {
		touchPasskey(c, entry.ID, a, now)
	}
	JSON(w, http.StatusOK, Object{{"ok", true}, {"redirect", "index.php"}})
}

// loginLimits: Grenze und Fenster der Bremse login aus cfg (wie Login).
func loginLimits(cfg *config.Config) (limit int, window time.Duration, windowSeconds int) {
	windowSeconds = cfg.LoginLockoutWindow() // 60 s bis ein Jahr: als Dauer nie übergelaufen
	return max(1, cfg.LoginMaxFailures), time.Duration(windowSeconds) * time.Second, windowSeconds
}

// AccountUser: der Benutzer des Kontos role in cfg.
func AccountUser(cfg *config.Config, role string) string {
	if role == "admin" {
		return cfg.DashboardUser
	}
	return cfg.DashboardReadonlyUser
}

// verifyPasskeyLogin liest die Felder und prüft die Anmeldung gegen pks und
// cfg. Liefert den Eintrag und die geprüfte Anmeldung, sonst den Namen der
// gescheiterten Prüfung (nie "").
func verifyPasskeyLogin(c *core.Core, cfg *config.Config, rp config.PasskeyRP, pks *model.Passkeys,
	f *Form) (model.Passkey, webauthn.Assertion, string) {
	in, ok := passkeyAssertionInput(f)
	if !ok {
		return model.Passkey{}, webauthn.Assertion{}, checkFormField
	}
	var entry model.Passkey
	found := false
	a, err := webauthn.VerifyAssertion(in, webauthn.AssertionExpect{
		RP: webauthn.RP{ID: rp.ID, Origin: rp.Origin},
		ChallengeOK: func(token string) bool {
			return challengesFor(c).valid(token, purposeLogin, "", c.Clock.Now())
		},
		Lookup: func(credID []byte) (webauthn.StoredCredential, bool) {
			e, ok := pks.ByCredential(base64.RawURLEncoding.EncodeToString(credID))
			if !ok {
				return webauthn.StoredCredential{}, false
			}
			entry, found = e, true
			return storedCredential(cfg, pks, e), true
		},
	})
	if err != nil {
		name := webauthn.CheckName(err)
		if name == "" {
			name = "unbekannt"
		}
		return model.Passkey{}, webauthn.Assertion{}, name
	}
	if !found { // kann nicht sein: credentialKnown ruft Lookup immer
		return model.Passkey{}, webauthn.Assertion{}, "credentialKnown"
	}
	return entry, a, ""
}

// storedCredential: der Eintrag e, wie die Prüfung ihn braucht. Der Handle
// ist der des Kontos von e; gültig ist e nur, wenn sein auth_stamp der des
// Kontos in cfg ist (ein Passwort- oder Namenswechsel entwertet ihn) und das
// Konto überhaupt Zugangsdaten hat. Was sich nicht lesen lässt (Validate
// lässt es nicht zu), bleibt leer und scheitert an seiner Prüfung.
func storedCredential(cfg *config.Config, pks *model.Passkeys, e model.Passkey) webauthn.StoredCredential {
	spki, _ := base64.RawURLEncoding.DecodeString(e.PublicKey)
	handle, _ := base64.RawURLEncoding.DecodeString(pks.Accounts[e.Role].Handle)
	return webauthn.StoredCredential{
		Alg:            e.Alg,
		PublicKeySPKI:  spki,
		SignCount:      uint32(e.SignCount), // Validate: 0 bis 2^32-1
		BackupEligible: e.BackupEligible,
		UserHandle:     handle,
		Valid:          PasskeyValid(cfg, e),
	}
}

// PasskeyValid: Der Passkey e gilt mit den Zugangsdaten aus cfg – sein
// auth_stamp ist der seines Kontos (ein Passwort- oder Namenswechsel
// entwertet ihn), und das Konto hat überhaupt Zugangsdaten.
func PasskeyValid(cfg *config.Config, e model.Passkey) bool {
	stamp := cfg.AuthStamp(e.Role)
	return stamp != "" && hmac.Equal([]byte(stamp), []byte(e.AuthStamp))
}

// passkeyAssertionInput liest die fünf Felder der Anmeldung (passkeyField).
func passkeyAssertionInput(f *Form) (webauthn.AssertionInput, bool) {
	var b [5][]byte
	for i, fd := range passkeyFields {
		v, ok := passkeyField(f, fd.name, fd.max)
		if !ok {
			return webauthn.AssertionInput{}, false
		}
		b[i] = v
	}
	return webauthn.AssertionInput{CredentialID: b[0], ClientDataJSON: b[1], AuthenticatorData: b[2],
		Signature: b[3], UserHandle: b[4]}, true
}

// passkeyField liest das Feld name: Es muss als Text da sein, in der einen
// kanonischen Schreibweise von base64url ohne Auffüllung (der Dekodierer
// überginge CR und LF – deshalb der Vergleich mit der Neukodierung) und
// dekodiert höchstens limit Bytes lang. Die Länge zählt zuerst: Ein zu
// langes Feld wird gar nicht erst dekodiert.
func passkeyField(f *Form, name string, limit int) ([]byte, bool) {
	s := f.Get(name)
	if !f.Has(name) || len(s) > base64.RawURLEncoding.EncodedLen(limit) {
		return nil, false
	}
	v, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(v) > limit || base64.RawURLEncoding.EncodeToString(v) != s {
		return nil, false
	}
	return v, true
}

// RegistrationFields liest die Felder einer Anlage (Passkey-Spec §5.2,
// Grenzen §13): client_data höchstens 4 096, attestation_object höchstens
// 8 192 Bytes, beide wie bei der Anmeldung streng als base64url.
func RegistrationFields(f *Form) (webauthn.RegistrationInput, bool) {
	cd, ok := passkeyField(f, "client_data", 4096)
	if !ok {
		return webauthn.RegistrationInput{}, false
	}
	att, ok := passkeyField(f, "attestation_object", 8192)
	if !ok {
		return webauthn.RegistrationInput{}, false
	}
	return webauthn.RegistrationInput{ClientDataJSON: cd, AttestationObject: att}, true
}

// Werte der Optionen einer Anlage (Passkey-Spec §5.2).
const passkeyRPName = "Alarm-Wächter"

// RegisterOptions sind die Optionen für navigator.credentials.create() einer
// angemeldeten Sitzung s (Passkey-Spec §5.2): RP aus rp, das Konto der
// Sitzung mit seinem Handle (base64url) und dem Benutzer aus cfg, eine neue
// Challenge der Anlage – gebunden an diese Sitzung und Rolle –, ES256 und
// RS256, auffindbar und bestätigt, keine Attestierung. excludeCredentials:
// die GÜLTIGEN Passkeys des eigenen Kontos in pks (ein ungültiger darf
// ersetzt werden – so legt ein iPhone nach einem Passwortwechsel neu an).
func RegisterOptions(c *core.Core, cfg *config.Config, s *Session, pks *model.Passkeys, rp config.PasskeyRP, handle string) Object {
	role := sessionRole(s.Role)
	display := passkeyRPName + " (Lese-Konto)"
	if role == "admin" {
		display = passkeyRPName + " (Admin)"
	}
	exclude := []any{} // [] – nie null
	for _, e := range pks.Entries {
		if e.Role == role && PasskeyValid(cfg, e) {
			exclude = append(exclude, Object{{"type", "public-key"}, {"id", e.CredentialID}})
		}
	}
	return Object{
		{"rp", Object{{"id", rp.ID}, {"name", passkeyRPName}}},
		{"user", Object{{"id", handle}, {"name", AccountUser(cfg, role)}, {"displayName", display}}},
		{"challenge", challengesFor(c).issue(purposeRegister, registrationBinding(s.Key, role), c.Clock.Now())},
		{"pubKeyCredParams", []any{
			Object{{"type", "public-key"}, {"alg", webauthn.AlgES256}},
			Object{{"type", "public-key"}, {"alg", webauthn.AlgRS256}},
		}},
		{"timeout", passkeyTimeoutMS},
		{"excludeCredentials", exclude},
		{"authenticatorSelection", Object{{"residentKey", "required"}, {"requireResidentKey", true},
			{"userVerification", passkeyUserVerification}}},
		{"attestation", "none"},
	}
}

// RegisterChallengeOK prüft für webauthn.VerifyRegistration, ob ein Token
// eine gültige, unverbrauchte Challenge der Anlage für GENAU diese Sitzung
// und Rolle ist – eine aus einer anderen Sitzung gilt nie (Passkey-Spec
// §13). Verbraucht nichts.
func RegisterChallengeOK(c *core.Core, s *Session) func(string) bool {
	binding := registrationBinding(s.Key, sessionRole(s.Role))
	return func(token string) bool {
		return challengesFor(c).valid(token, purposeRegister, binding, c.Clock.Now())
	}
}

// Fehler von ConsumeRegisterChallenge.
var (
	// ErrChallengeUsed: Die Challenge ist ungültig oder schon verbraucht
	// (auch von einer gleichzeitigen Wiederholung) – die Anlage scheitert.
	ErrChallengeUsed = errors.New("Challenge ungültig oder schon verbraucht")
	// ErrChallengesFull: Die Menge „verbraucht“ ist voll – die Anlage
	// scheitert an der Last, nicht am Passkey (503 busy).
	ErrChallengesFull = errors.New("Menge der verbrauchten Challenges voll")
)

// ConsumeRegisterChallenge verbraucht die Challenge der Anlage token dieser
// Sitzung – nach der bestandenen Prüfung, vor dem Sichern. Ein Fehler
// (ErrChallengeUsed, ErrChallengesFull): Die Anlage scheitert, nichts wird
// gesichert.
func ConsumeRegisterChallenge(c *core.Core, s *Session, token string) error {
	switch challengesFor(c).consume(token, purposeRegister, registrationBinding(s.Key, sessionRole(s.Role)), c.Clock.Now()) {
	case consumed:
		return nil
	case consumeFull:
		return ErrChallengesFull
	default:
		return ErrChallengeUsed
	}
}

// ChallengesFull schreibt ins Journal, dass what (Anmeldung oder Anlage)
// an der vollen Menge „verbraucht“ scheiterte – höchstens eine Zeile je
// Vorgang und Minute. Die Antwort (503 busy) gibt der Aufrufer.
func ChallengesFull(c *core.Core, what string) {
	c.WarnRarely("passkey-challenges-full:"+what, what+" nicht möglich: Menge der verbrauchten Challenges voll ("+
		"10 000 in 300 s) – 503 busy, nichts gezählt; geht wieder, sobald Einträge ablaufen (höchstens 300 s), Passwort geht immer")
}

// touchesInFlight: je Core und Passkey, ob das Sichern seiner Nutzung
// gerade unterwegs ist (touchPasskey).
var touchesInFlight sync.Map // touchKey → struct{}

type touchKey struct {
	c  *core.Core
	id string
}

// touchNeeded: Muss die Anmeldung a mit dem Eintrag e (Stand vor der
// Anmeldung) ihre Nutzung zur Zeit now sichern? Immer, wenn sich Zähler
// oder backup_state ändern (der Zähler schützt vor Klonen). Ohne Zähler
// (0 und 0, wie iCloud) und mit gleichem backup_state ändert sich nur
// last_used_at: Das wird höchstens alle passkeyTouchEvery Sekunden
// gesichert und nicht, solange ein Sichern für diesen Passkey unterwegs ist
// – wer im Takt anmeldet, schreibt passkeys.json nicht im Takt. Ein
// last_used_at in der Zukunft (die Uhr sprang zurück) wird gesichert.
func touchNeeded(c *core.Core, e model.Passkey, a webauthn.Assertion, now int64) bool {
	if a.SignCount != 0 || e.SignCount != 0 || a.BackupState != e.BackupState {
		return true
	}
	if e.LastUsedAt <= now && now-e.LastUsedAt < passkeyTouchEvery {
		return false
	}
	_, busy := touchesInFlight.Load(touchKey{c, e.ID})
	return !busy
}

// touchPasskey sichert nebenher (Core.Bg) die Nutzung des Passkeys id:
// Zähler und backup_state aus a, last_used_at = at (Passkey-Spec §5.1
// Schritt 6). Gibt es ihn nicht mehr, wird nichts geschrieben. Im
// Notbetrieb wird nichts Festes gesichert (ErrEmergency, still); ErrLate
// heißt, es landet noch. Alles andere steht im Journal – höchstens einmal
// je Minute.
func touchPasskey(c *core.Core, id string, a webauthn.Assertion, at int64) {
	key := touchKey{c, id}
	touchesInFlight.Store(key, struct{}{})
	c.Bg.Go("Passkey: Nutzung sichern", func() {
		defer touchesInFlight.Delete(key)
		ctx, cancel := context.WithTimeout(context.Background(), passkeyTouchTimeout)
		defer cancel()
		err := c.Store.UpdatePasskeys(ctx, func(d *model.Passkeys) error {
			if !d.Touch(id, a.SignCount, a.BackupState, at) {
				return errPasskeyGone
			}
			return nil
		}, nil)
		switch {
		case err == nil, errors.Is(err, errPasskeyGone), errors.Is(err, store.ErrEmergency), errors.Is(err, store.ErrLate):
			return
		}
		c.WarnRarely("passkey-touch", "Passkey: Nutzung nicht gesichert", "err", err)
	})
}

// passkeyScript: die Adresse von passkey.js mit Version, einmal
// ausgerechnet.
var passkeyScript = sync.OnceValue(func() string { return assetURL("assets/app/passkey.js") })
