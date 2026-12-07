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

// Codes der Antworten (Passkey-Spec §5.5).
const (
	codePasskeyOff = "passkey_off" // 404: Passkeys nicht möglich oder Ablage nicht lesbar
	codeForbidden  = "forbidden"   // 403: von einer fremden Seite
	codeBlocked    = "blocked"     // 429: Absender gesperrt
	codePasskey    = "passkey"     // 401: Anmeldung gescheitert (jede Prüfung)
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

// Namen im Journal für Ablehnungen außerhalb von webauthn.VerifyAssertion.
const (
	checkFormField     = "formField"     // ein Feld fehlt, ist kein kanonisches base64url oder zu lang
	checkChallengeUsed = "challengeUsed" // consume lehnte ab: schon verbraucht (gleichzeitige Wiederholung) oder Menge voll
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

// passkeysOn: Passkeys sind möglich – die RP aus public_base_url der
// Fassung cfg ist brauchbar (Passkey-Spec §9) UND passkeys.json war beim
// Start lesbar (§8.1). Liefert die RP und den Schnappschuss der Passkeys.
// Auch im Notbetrieb an (Anmelden geht, nur gesichert wird nichts). Der
// Aufrufer gibt die Fassung mit, damit RP, Gültigkeit der Einträge und
// Sitzung aus EINER Fassung kommen.
func passkeysOn(c *core.Core, cfg *config.Config) (config.PasskeyRP, *model.Passkeys, bool) {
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
	rp, _, on := passkeysOn(c, cfg)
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
//     einer gleichzeitigen Wiederholung), ist es ein Fehlschlag.
//  6. Erfolg: finishLogin mit Rolle aus dem Eintrag, nie aus der Anfrage;
//     nebenher Zähler, backup_state und last_used_at sichern → 200
//     {"ok":true,"redirect":"index.php"} samt Cookies.
//  7. Fehlschlag: Journal mit dem Namen der Prüfung (nie id, Handle oder
//     Schlüssel; höchstens eine Zeile je Prüfung und Minute); loginFailed (OnLockout an der Grenze, 1 s Pause); 401
//     passkey – die Antwort nennt die Prüfung nie.
//
// Kein Platz aus den Passwort-Reihen: Die Prüfung kostet eine
// Signaturprüfung, keine Argon2-Rechnung.
func PasskeyLogin(c *core.Core, w http.ResponseWriter, r *http.Request, f *Form) {
	cfg := c.Cfg() // eine Fassung für RP, Grenzen, Prüfung und Sitzung
	rp, pks, on := passkeysOn(c, cfg)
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
	if failed == "" && !challengesFor(c).consume(a.Challenge, purposeLogin, "", c.Clock.Now()) {
		failed = checkChallengeUsed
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
	finishLogin(c, w, r, cfg, accountUser(cfg, entry.Role), entry.Role, ip, who, hit, devicePassesOf(c, r, cfg), entry.ID)
	touchPasskey(c, entry.ID, a, c.Clock.Now().Unix())
	JSON(w, http.StatusOK, Object{{"ok", true}, {"redirect", "index.php"}})
}

// loginLimits: Grenze und Fenster der Bremse login aus cfg (wie Login).
func loginLimits(cfg *config.Config) (limit int, window time.Duration, windowSeconds int) {
	windowSeconds = cfg.LoginLockoutWindow() // 60 s bis ein Jahr: als Dauer nie übergelaufen
	return max(1, cfg.LoginMaxFailures), time.Duration(windowSeconds) * time.Second, windowSeconds
}

// accountUser: der Benutzer des Kontos role in cfg.
func accountUser(cfg *config.Config, role string) string {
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
	stamp := cfg.AuthStamp(e.Role)
	return webauthn.StoredCredential{
		Alg:            e.Alg,
		PublicKeySPKI:  spki,
		SignCount:      uint32(e.SignCount), // Validate: 0 bis 2^32-1
		BackupEligible: e.BackupEligible,
		UserHandle:     handle,
		Valid:          stamp != "" && hmac.Equal([]byte(stamp), []byte(e.AuthStamp)),
	}
}

// passkeyAssertionInput liest die fünf Felder: jedes muss als Text da sein,
// in der einen kanonischen Schreibweise von base64url ohne Auffüllung (der
// Dekodierer überginge CR und LF – deshalb der Vergleich mit der
// Neukodierung) und dekodiert innerhalb seiner Grenze. Die Länge zählt
// zuerst: Ein zu langes Feld wird gar nicht erst dekodiert.
func passkeyAssertionInput(f *Form) (webauthn.AssertionInput, bool) {
	var b [5][]byte
	for i, fd := range passkeyFields {
		s := f.Get(fd.name)
		if !f.Has(fd.name) || len(s) > base64.RawURLEncoding.EncodedLen(fd.max) {
			return webauthn.AssertionInput{}, false
		}
		v, err := base64.RawURLEncoding.Strict().DecodeString(s)
		if err != nil || len(v) > fd.max || base64.RawURLEncoding.EncodeToString(v) != s {
			return webauthn.AssertionInput{}, false
		}
		b[i] = v
	}
	return webauthn.AssertionInput{CredentialID: b[0], ClientDataJSON: b[1], AuthenticatorData: b[2],
		Signature: b[3], UserHandle: b[4]}, true
}

// touchPasskey sichert nebenher (Core.Bg) die Nutzung des Passkeys id:
// Zähler und backup_state aus a, last_used_at = at (Passkey-Spec §5.1
// Schritt 6). Gibt es ihn nicht mehr, wird nichts geschrieben. Im
// Notbetrieb wird nichts Festes gesichert (ErrEmergency, still); ErrLate
// heißt, es landet noch. Alles andere steht im Journal – höchstens einmal
// je Minute.
func touchPasskey(c *core.Core, id string, a webauthn.Assertion, at int64) {
	c.Bg.Go("Passkey: Nutzung sichern", func() {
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
