package dashapi

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"

	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/notify"
	"fwalarm/internal/store"
	"fwalarm/internal/web"
	"fwalarm/internal/webauthn"
)

// Passkeys verwalten (Passkey-Spec §5.2–§5.5, §11): Liste, Optionen der
// Anlage (mit dem Passwort des eigenen Kontos), Anlage und Löschen. Beide
// Rollen dürfen das; Rolle und Konto kommen IMMER aus der Sitzung, nie aus
// der Anfrage. Der Admin sieht und löscht die Passkeys beider Konten (so
// nimmt er einem einzelnen Kollegen den Passkey, ohne das gemeinsame
// Passwort zu ändern – eine Sitzung, die dessen Gerät mit dem Passwort
// begann, endet erst mit einem neuen Passwort), das Lese-Konto nur seine
// eigenen – eine fremde id ist
// wie eine unbekannte 404 not_found. Jede Änderung: erst sichern, dann
// gelten (Store.UpdatePasskeys); Verlauf und Meldung an den Admin erst
// danach (after → Store.Log, Core.Bg).

func init() {
	Register("passkey_list", Action{Handle: handlePasskeyList})
	Register("passkey_register_options", Action{Handle: handlePasskeyRegisterOptions})
	Register("passkey_register", Action{Handle: handlePasskeyRegister})
	Register("passkey_delete", Action{Handle: handlePasskeyDelete})
}

// Codes der Antworten (Passkey-Spec §5.5).
const (
	codePasskeyOff     = "passkey_off"     // 409: Passkeys nicht möglich oder Ablage nicht lesbar
	codeLabel          = "label"           // 400: Name ungültig
	codePassword       = "password"        // 403: Passwort falsch
	codeBlocked        = "blocked"         // 429: Absender gesperrt
	codeBusy           = "busy"            // 503: kein Platz für die Passwortprüfung bzw. Menge der verbrauchten Challenges voll
	codePasskeyInvalid = "passkey_invalid" // 400: Anlage gescheitert (jede Prüfung)
	codePasskeyExists  = "passkey_exists"  // 409: Credential-ID schon vergeben
	codePasskeyLimit   = "passkey_limit"   // 409: Höchstzahl erreicht
	codeNotFound       = "not_found"       // 404: unbekannt oder fremd
)

// Namen im Journal für Ablehnungen der Anlage außerhalb von
// webauthn.VerifyRegistration.
const (
	checkFormField     = "formField"     // ein Feld fehlt, ist kein kanonisches base64url oder zu lang
	checkChallengeUsed = "challengeUsed" // die Challenge war inzwischen verbraucht
	checkNoHandle      = "accountHandle" // das Konto hat keinen Handle (die Optionen legen ihn an)
)

// errNotMine: Den Passkey gibt es nicht – oder er gehört einem Konto, das
// die Sitzung nicht sehen darf (dieselbe Antwort).
var errNotMine = errors.New("Passkey nicht gefunden oder fremd")

// errNoHandle: Das Konto hat (noch) keinen Handle.
var errNoHandle = errors.New("Konto ohne Handle")

// passkeyRefused antwortet mit {"ok":false,"code":code}.
func passkeyRefused(x *Ctx, status int, code string) {
	web.JSON(x.W, status, web.Object{{Key: "ok", Value: false}, {Key: "code", Value: code}})
}

// passkeyStoreError beantwortet einen Fehler von Store.UpdatePasskeys:
// Passkeys aus → 409 passkey_off; Notbetrieb → die bekannte Antwort plus
// code emergency (web.EmergencyError); sonst die bekannten Antworten zum
// Sichern (web.StorageError).
func passkeyStoreError(x *Ctx, err error) {
	switch {
	case errors.Is(err, store.ErrPasskeysOff):
		passkeyRefused(x, http.StatusConflict, codePasskeyOff)
	case errors.Is(err, store.ErrEmergency):
		web.EmergencyError(x.W)
	default:
		web.StorageError(x.W, err, true)
	}
}

// sessionStale: Die Sitzung gilt mit der Fassung cfg nicht mehr – das
// Passwort ihres Kontos wurde nach Resume geändert. Dann antwortet es wie
// eine abgelaufene Sitzung (401 {"ok":false}, wie Handler ohne Sitzung)
// und true: Nichts darf den Stempel des NEUEN Passworts bekommen, nichts
// wird gezählt.
func sessionStale(x *Ctx, cfg *config.Config) bool {
	if x.Sess.StampCurrent(cfg) {
		return false
	}
	web.JSON(x.W, http.StatusUnauthorized, answerNotAuthed)
	return true
}

// mayManage: Die Sitzung darf den Passkey e sehen und löschen – der Admin
// alle, das Lese-Konto nur die des Lese-Kontos.
func mayManage(s *web.Session, e model.Passkey) bool {
	return s.Role == "admin" || e.Role == "readonly"
}

// handlePasskeyList (GET): die Passkeys, die die Sitzung sehen darf – je
// Eintrag id, Konto, Benutzer, Name, Zeiten, ob er mit dem geltenden
// Passwort noch gilt (valid) und ob diese Sitzung über ihn kam (current);
// nie Credential-ID, Schlüssel oder Handle. Sind Passkeys aus: enabled
// false und eine leere Liste.
func handlePasskeyList(x *Ctx) {
	cfg := x.Core.Cfg() // eine Fassung für „möglich“ und „gültig“
	_, pks, on := web.PasskeysOn(x.Core, cfg)
	list := []web.Object{}
	if on {
		for _, e := range pks.Entries {
			if !mayManage(x.Sess, e) {
				continue
			}
			list = append(list, web.Object{
				{Key: "id", Value: e.ID},
				{Key: "role", Value: e.Role},
				{Key: "user", Value: e.User},
				{Key: "label", Value: e.Label},
				{Key: "created_at", Value: e.CreatedAt},
				{Key: "last_used_at", Value: e.LastUsedAt},
				{Key: "valid", Value: web.PasskeyValid(cfg, e)},
				{Key: "current", Value: x.Sess.PasskeyID == e.ID},
			})
		}
	}
	web.JSON(x.W, http.StatusOK, web.Object{
		{Key: "ok", Value: true},
		{Key: "enabled", Value: on},
		{Key: "limit", Value: model.MaxPasskeysPerAccount},
		{Key: "passkeys", Value: list},
	})
}

// handlePasskeyRegisterOptions (POST, label, password): die Optionen der
// Anlage für das Konto der Sitzung. In dieser Reihenfolge – alles, was
// nichts kostet, vor dem Passwort, damit es keinen Versuch verbraucht:
//
//  0. Gilt die Sitzung mit der gelesenen Fassung nicht mehr (Passwort nach
//     Resume geändert) → 401 {"ok":false} wie ohne Sitzung (sessionStale).
//  1. Passkeys aus → 409 passkey_off; Notbetrieb → die bekannte Antwort
//     plus code emergency.
//  2. Name ungültig → 400 label. Hat der Absender für dieses Konto in der
//     letzten Stunde schon passkeyRegisterCap Passkeys angelegt → 429
//     too_many (passkeyrate.go).
//  3. Konto voll (20, gültige und ungültige) → 409 passkey_limit (die
//     Anlage prüft es noch einmal).
//  4. Passwort des eigenen Kontos über denselben Weg wie die Anmeldung
//     (web.CheckAccountPassword): gesperrt → 429 blocked, kein Platz → 503
//     busy, falsch → 403 password.
//  5. Fehlt dem Konto der Handle, wird er angelegt (erst gesichert, dann
//     gilt er) – sonst entsteht nichts.
//  6. {ok, publicKey} (web.RegisterOptions) mit einer Challenge, die nur für
//     diese Sitzung und Rolle gilt.
func handlePasskeyRegisterOptions(x *Ctx) {
	c := x.Core
	cfg := c.Cfg() // eine Fassung für RP, Benutzer und Gültigkeit
	if sessionStale(x, cfg) {
		return
	}
	rp, pks, on := web.PasskeysOn(c, cfg)
	switch {
	case !on:
		passkeyRefused(x, http.StatusConflict, codePasskeyOff)
		return
	case c.Store.Emergency():
		web.EmergencyError(x.W)
		return
	}
	role := x.Sess.Role
	if !model.ValidPasskeyLabel(model.TrimPHP(x.Form.Get("label"))) {
		passkeyRefused(x, http.StatusBadRequest, codeLabel)
		return
	}
	if registrationsCapped(x, web.ThrottleKey(web.ClientIP(c, x.R)), role) {
		return
	}
	if accountFull(pks, role) {
		passkeyRefused(x, http.StatusConflict, codePasskeyLimit)
		return
	}
	switch web.CheckAccountPassword(c, x.R, role, x.Form.Get("password")) {
	case web.PasswordOK:
	case web.PasswordBlocked:
		passkeyRefused(x, http.StatusTooManyRequests, codeBlocked)
		return
	case web.PasswordBusy:
		passkeyRefused(x, http.StatusServiceUnavailable, codeBusy)
		return
	default:
		passkeyRefused(x, http.StatusForbidden, codePassword)
		return
	}
	handle := pks.Accounts[role].Handle
	if handle == "" {
		random := make([]byte, 32)
		_, _ = rand.Read(random) // crypto/rand.Read scheitert nie (Go ≥ 1.24 bricht sonst das Programm ab)
		ctx, cancel := web.Budget(web.BudgetUI)
		defer cancel()
		err := c.Store.UpdatePasskeys(ctx, func(d *model.Passkeys) error {
			handle = d.EnsureHandle(role, random) // inzwischen angelegt: dieser bleibt
			return nil
		}, nil)
		if err != nil {
			passkeyStoreError(x, err)
			return
		}
	}
	web.JSON(x.W, http.StatusOK, web.Object{{Key: "ok", Value: true},
		{Key: "publicKey", Value: web.RegisterOptions(c, cfg, x.Sess, pks, rp, handle)}})
}

// registrationsCapped: Hat der Absender who für das Konto role die Grenze
// der Anlagen erreicht (passkeyrate.go), antwortet es 429 too_many – mit
// höchstens einer Zeile im Journal je Konto und Minute.
func registrationsCapped(x *Ctx, who, role string) bool {
	c := x.Core
	if !registrationsFor(c).capped(who, role, c.Clock.Now()) {
		return false
	}
	c.WarnRarely("passkey-register-cap:"+role, "Passkey-Anlage abgewiesen: zu viele neue Passkeys von diesem Absender "+
		"in einer Stunde – 429 too_many", "konto", role)
	passkeyRefused(x, http.StatusTooManyRequests, codeTooMany)
	return true
}

// accountFull: Das Konto role hat schon die Höchstzahl an Passkeys.
func accountFull(pks *model.Passkeys, role string) bool {
	n := 0
	for _, e := range pks.Entries {
		if e.Role == role {
			n++
		}
	}
	return n >= model.MaxPasskeysPerAccount
}

// handlePasskeyRegister (POST, label, client_data, attestation_object): die
// Anlage für das Konto der Sitzung.
//
//  0. Gilt die Sitzung mit der gelesenen Fassung nicht mehr (Passwort nach
//     Resume geändert) → 401 {"ok":false} wie ohne Sitzung (sessionStale).
//  1. Passkeys aus → 409 passkey_off; Notbetrieb → die bekannte Antwort
//     plus code emergency.
//  2. Name ungültig → 400 label.
//  3. Felder streng lesen, prüfen (webauthn.VerifyRegistration, §6.1) gegen
//     EINE Fassung und EINEN Schnappschuss; die Challenge muss eine der
//     Anlage für genau diese Sitzung sein. Gescheitert → 400 passkey_invalid
//     (Credential-ID schon vergeben → 409 passkey_exists); das Journal nennt
//     Prüfung und Konto (höchstens eine Zeile je Prüfung, Konto und Minute),
//     nie Schlüssel oder Credential.
//  4. Challenge verbrauchen – schon verbraucht: 400 passkey_invalid; die
//     Menge „verbraucht“ ist voll: 503 busy (web.ChallengesFull).
//  5. Erst sichern, dann gelten (model.Passkeys.Add prüft Credential und
//     Höchstzahl noch einmal → 409 passkey_exists bzw. passkey_limit);
//     auth_stamp aus derselben Fassung – nach Schritt 0 der, gegen den die
//     Sitzung geprüft wurde.
//  6. Danach Verlauf passkey_added und Meldung passkey_changed → {ok, id}.
//
// Nach 2, wie bei den Optionen: Hat der Absender für dieses Konto in der
// letzten Stunde schon passkeyRegisterCap Passkeys angelegt → 429 too_many
// (passkeyrate.go).
func handlePasskeyRegister(x *Ctx) {
	c := x.Core
	cfg := c.Cfg() // eine Fassung für RP, Benutzer und auth_stamp
	if sessionStale(x, cfg) {
		return
	}
	rp, pks, on := web.PasskeysOn(c, cfg)
	switch {
	case !on:
		passkeyRefused(x, http.StatusConflict, codePasskeyOff)
		return
	case c.Store.Emergency():
		web.EmergencyError(x.W)
		return
	}
	role, label := x.Sess.Role, model.TrimPHP(x.Form.Get("label"))
	if !model.ValidPasskeyLabel(label) {
		passkeyRefused(x, http.StatusBadRequest, codeLabel)
		return
	}
	ip := web.ClientIP(c, x.R)
	who := web.ThrottleKey(ip)
	if registrationsCapped(x, who, role) {
		return
	}
	refuse := func(check string) {
		// Höchstens eine Zeile je Prüfung, Konto und Minute – wer im Takt
		// kaputte Anlagen schickt, füllt das Journal nicht.
		c.WarnRarely("passkey-register:"+check+":"+role, "Passkey-Anlage abgelehnt", "pruefung", check, "konto", role)
		if check == webauthn.CheckCredentialIDUnique {
			passkeyRefused(x, http.StatusConflict, codePasskeyExists)
			return
		}
		passkeyRefused(x, http.StatusBadRequest, codePasskeyInvalid)
	}
	in, ok := web.RegistrationFields(x.Form)
	if !ok {
		refuse(checkFormField)
		return
	}
	reg, err := webauthn.VerifyRegistration(in, webauthn.RegistrationExpect{
		RP:          webauthn.RP{ID: rp.ID, Origin: rp.Origin},
		ChallengeOK: web.RegisterChallengeOK(c, x.Sess),
		CredentialTaken: func(id []byte) bool {
			_, taken := pks.ByCredential(base64.RawURLEncoding.EncodeToString(id))
			return taken
		},
	})
	if err != nil {
		name := webauthn.CheckName(err)
		if name == "" {
			name = "unbekannt"
		}
		refuse(name)
		return
	}
	switch err := web.ConsumeRegisterChallenge(c, x.Sess, reg.Challenge); {
	case errors.Is(err, web.ErrChallengesFull):
		web.ChallengesFull(c, "Passkey-Anlage")
		passkeyRefused(x, http.StatusServiceUnavailable, codeBusy)
		return
	case err != nil:
		refuse(checkChallengeUsed)
		return
	}
	now := c.Clock.Now().Unix()
	entry := model.Passkey{
		ID: model.NewPasskeyID(), Role: role, User: web.AccountUser(cfg, role), Label: label,
		CredentialID: base64.RawURLEncoding.EncodeToString(reg.CredentialID), Alg: reg.Alg,
		PublicKey: base64.RawURLEncoding.EncodeToString(reg.PublicKeySPKI), SignCount: int64(reg.SignCount),
		BackupEligible: reg.BackupEligible, BackupState: reg.BackupState,
		AuthStamp: cfg.AuthStamp(role), CreatedAt: now,
		AttestationObject: base64.RawURLEncoding.EncodeToString(in.AttestationObject),
		ClientDataJSON:    base64.RawURLEncoding.EncodeToString(in.ClientDataJSON),
	}
	ctx, cancel := web.Budget(web.BudgetUI)
	defer cancel()
	by := x.Sess.User
	err = c.Store.UpdatePasskeys(ctx, func(d *model.Passkeys) error {
		if _, ok := d.Accounts[role]; !ok {
			return errNoHandle
		}
		return d.Add(entry)
	}, func(*model.Passkeys) {
		registrationsFor(c).note(who, role, c.Clock.Now())
		passkeyChanged(c, true, entry, by, ip)
	})
	switch {
	case err == nil:
		web.JSON(x.W, http.StatusOK, web.Object{{Key: "ok", Value: true}, {Key: "id", Value: entry.ID}})
	case errors.Is(err, model.ErrPasskeyExists):
		refuse(webauthn.CheckCredentialIDUnique)
	case errors.Is(err, model.ErrPasskeyLimit):
		passkeyRefused(x, http.StatusConflict, codePasskeyLimit)
	case errors.Is(err, errNoHandle):
		refuse(checkNoHandle)
	default:
		passkeyStoreError(x, err)
	}
}

// handlePasskeyDelete (POST, id): löscht einen Passkey, den die Sitzung
// sehen darf (sonst 404 not_found, wie eine unbekannte id) – erst sichern,
// dann gelten. Sitzungen mit diesem Passkey gelten ab da nicht mehr
// (web.Resume) und fallen gleich danach aus sessions.json
// (web.EndPasskeySessions, nur diese – Passwort-Sitzungen und die anderer
// Passkeys bleiben). Danach Verlauf passkey_removed und Meldung passkey_changed →
// {ok, ended_own_session}: true, wenn es der Passkey dieser Sitzung war (die
// Oberfläche ist dann abgemeldet).
func handlePasskeyDelete(x *Ctx) {
	c := x.Core
	if _, _, on := web.PasskeysOn(c, c.Cfg()); !on {
		passkeyRefused(x, http.StatusConflict, codePasskeyOff)
		return
	}
	id, by, ip := x.Form.Get("id"), x.Sess.User, web.ClientIP(c, x.R)
	ctx, cancel := web.Budget(web.BudgetUI)
	defer cancel()
	var removed model.Passkey
	err := c.Store.UpdatePasskeys(ctx, func(d *model.Passkeys) error {
		e, ok := d.ByID(id)
		if !ok || !mayManage(x.Sess, e) {
			return errNotMine
		}
		var err error
		removed, err = d.Remove(id)
		return err
	}, func(*model.Passkeys) {
		web.EndPasskeySessions(c, removed.ID)
		passkeyChanged(c, false, removed, by, ip)
	})
	switch {
	case err == nil:
		web.JSON(x.W, http.StatusOK, web.Object{{Key: "ok", Value: true},
			{Key: "ended_own_session", Value: x.Sess.PasskeyID == id}})
	case errors.Is(err, errNotMine), errors.Is(err, model.ErrPasskeyNotFound):
		passkeyRefused(x, http.StatusNotFound, codeNotFound)
	default:
		passkeyStoreError(x, err)
	}
}

// passkeyChanged: nach dem Sichern (after von UpdatePasskeys) – der
// Verlaufseintrag (nur für den Admin; Credential-ID maskiert, nie Handle
// oder Schlüssel; mit der Adresse ip des Absenders, denn by ist beim
// Lese-Konto ein geteilter Name) und nebenher die Meldung an den Admin
// (je Konto höchstens eine in 10 min, notify.PasskeyNotice). Kehrt sofort
// zurück; läuft auch, wenn das Sichern erst nach der Frist landet (die
// Anfrage ist dann schon beantwortet).
func passkeyChanged(c *core.Core, added bool, e model.Passkey, by, ip string) {
	event := model.EvPasskeyRemoved
	if added {
		event = model.EvPasskeyAdded
	}
	c.Store.Log(model.NewEntry(event, c.Clock.Now(), map[string]any{
		"by": by, "ip": ip, "account": e.Role, "label": e.Label, "credential": model.MaskCredential(e.CredentialID),
	}))
	c.Bg.Go("Meldung: Passkey", func() { notify.PasskeyNotice(c, added, e.Role, e.Label, by, ip) })
}
