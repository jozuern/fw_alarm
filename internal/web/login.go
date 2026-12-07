package web

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
)

// Die Anmeldung (PHP: index.php, Zweig action=login; Spec §6.8, §8, §10).
// Login entscheidet nur – die Seite (Weiterleitung, Fehlerseite mit
// Statuscode und Text) baut der Aufrufer.

// LoginResult ist der Ausgang eines Anmeldeversuchs.
type LoginResult int

const (
	// LoginOK: angemeldet, die Sitzung ist angelegt und ihr Cookie gesetzt
	// (PHP: 302 auf index.php).
	LoginOK LoginResult = iota + 1
	// LoginFailed: Benutzer oder Passwort falsch – nach 1 s Pause (PHP: 200,
	// "Login fehlgeschlagen.").
	LoginFailed
	// LoginBlocked: zu viele Fehlversuche von diesem Absender, nichts geprüft
	// (PHP: 429, "Zu viele Fehlversuche von dieser Adresse – bitte später
	// erneut versuchen.").
	LoginBlocked
	// LoginForbidden: Das Formular kam von einer fremden Seite (Sec-Fetch-Site),
	// nichts gezählt (PHP: 403, "Anmeldung nur direkt über diese Seite
	// möglich.").
	LoginForbidden
	// LoginBusy: Fünf Sekunden kein Platz für die Passwortprüfung (oder der
	// Aufrufer ist gegangen), nichts gezählt (Spec §6.8: 503, "Gerade zu viele
	// Anmeldungen gleichzeitig – bitte in ein paar Sekunden noch einmal
	// versuchen.").
	LoginBusy
)

func (r LoginResult) String() string {
	switch r {
	case LoginOK:
		return "LoginOK"
	case LoginFailed:
		return "LoginFailed"
	case LoginBlocked:
		return "LoginBlocked"
	case LoginForbidden:
		return "LoginForbidden"
	case LoginBusy:
		return "LoginBusy"
	}
	return fmt.Sprintf("LoginResult(%d)", int(r))
}

// Meldungen nach einer Anmeldung – gesetzt beim Start (Aufgabe 15), nil =
// keine. Sie laufen nebenher (Core.Bg), nachdem die Antwort feststeht, und
// halten sie nie auf.
var (
	// OnLogin: erfolgreich angemeldet (PHP: Meldungsart login_success); ip
	// ist die Adresse des Besuchers (ClientIP), nicht der Schlüssel der
	// Bremse; viaPasskey: mit Passkey statt Passwort.
	OnLogin func(c *core.Core, role, user, ip string, viaPasskey bool)
	// OnLockout: Dieser Fehlversuch hat die Sperre ausgelöst – einmal je
	// Sperre (PHP: Meldungsart login_lockout); windowSeconds ist das
	// geltende Fenster.
	OnLockout func(c *core.Core, ip string, windowSeconds int)
)

const (
	// failPause: einfache Bremse nach jedem Fehlversuch (PHP: sleep(1)).
	failPause = time.Second
	// shownUserBytes: so viel vom eingegebenen Namen bleibt im Formular
	// stehen (PHP: substr($user, 0, 80)).
	shownUserBytes = 80
)

// Login prüft einen Anmeldeversuch (Felder user und password aus f). Der
// zweite Wert ist der eingegebene Name, gekürzt, für das Formular der
// Fehlerseite. In dieser Reihenfolge:
//
//  1. Sec-Fetch-Site: Kam das Formular von einer fremden Seite → Forbidden,
//     bevor irgendetwas gezählt wird (sonst ließe jede Webseite den Browser
//     des Admins Fehlversuche absenden und sperrte ihn aus).
//  2. Ist der Absender gesperrt → Blocked: keine Prüfung, kein Platz.
//  3. Platz für die Prüfung (slots.go): mit gültigem Geräte-Ausweis
//     (device.go) in der Vorzugsreihe seines Kontos (Admin vor Lese-Konto),
//     sonst in der allgemeinen; höchstens 5 s, und ist die allgemeine Reihe
//     voll, sofort → sonst Busy, nicht gezählt.
//  4. Der Versuch wird gezählt (ThrottleHit), VOR der Prüfung: gleichzeitige
//     Versuche bekommen nicht mehr Versuche als erlaubt. Wurde der Absender
//     inzwischen gesperrt → Blocked.
//  5. Genau EINE Prüfung (passwordTarget), dann ist der Platz wieder frei.
//  6. Erfolg: der Abschluss finishLogin (Zähler, Sitzung, Geräte-Ausweis,
//     OnLogin) → OK. Fehlschlag: hat er die Sperre ausgelöst, OnLockout;
//     dann 1 s Pause (außerhalb der Plätze) → Failed.
//
// Die Reihe ändert nur die Wartezeit, nie Antwort, Zählung oder Pause.
//
// Alles läuft im Speicher: Anmelden geht im Notbetrieb und wenn nichts
// gesichert werden kann. Es gelten die Passwörter der geltenden Fassung –
// ist config.toml fehlerhaft, die der letzten gültigen.
func Login(c *core.Core, w http.ResponseWriter, r *http.Request, f *Form) (LoginResult, string) {
	if f == nil {
		f = &Form{}
	}
	user, pass := f.Get("user"), f.Get("password")
	shown := ClipBytes(user, shownUserBytes)
	if fromForeignSite(r) {
		return LoginForbidden, shown
	}
	cfg := c.Cfg() // eine Fassung für Grenzen, Prüfung und Sitzung
	limit, window, windowSeconds := loginLimits(cfg)
	ip := ClientIP(c, r)
	who := ThrottleKey(ip)
	if throttleBlocked(c, "login", who, limit, window) {
		return LoginBlocked, shown
	}
	passes := devicePassesOf(c, r, cfg)
	release, ok := slotsFor(c).acquire(r.Context(), c.Clock, who, passes)
	if !ok {
		return LoginBusy, shown
	}
	hit, good, role := checkInSlot(c, release, cfg, who, user, pass, limit, window)
	if hit.Blocked {
		return LoginBlocked, shown
	}
	if good {
		finishLogin(c, w, r, cfg, user, role, ip, who, hit, passes, "")
		return LoginOK, shown
	}
	loginFailed(c, ip, hit, limit, windowSeconds)
	return LoginFailed, shown
}

// finishLogin ist der Schluss jeder gelungenen Anmeldung – mit Passwort
// (Login) wie mit Passkey (passkeyID, Passkey-Spec §5.1 Schritt 6), damit
// beide genau dieselbe Sitzung ergeben:
//
//   - Den Zähler des Absenders who setzt NUR eine Anmeldung als Admin
//     zurück: Wer das Passwort des Lese-Kontos kennt (es geht an mehr
//     Leute), darf damit nicht zwischen seinen Versuchen am Admin-Passwort
//     die Bremse leeren. Eine Anmeldung mit dem Lese-Konto nimmt nur ihren
//     eigenen Versuch (hit) zurück (sonst sperrten sich Leser mit ein paar
//     gelungenen Anmeldungen selbst aus).
//   - Neue Sitzung (begin) an den Zugangsdaten aus cfg – der Fassung, gegen
//     die geprüft wurde – und am Passkey. Gibt es den Passkey danach nicht
//     mehr, fällt sie gleich wieder weg, ohne Cookie, und finishLogin
//     liefert false: Die Anmeldung ist gescheitert, nichts weiter
//     geschieht (der Aufrufer zählt den Fehlschlag). Mit Passwort immer
//     true.
//   - Gilt unter den Ausweisen der Anfrage (passes) keiner für diese Rolle,
//     ein neuer Geräte-Ausweis.
//   - OnLogin nebenher, mit der Adresse ip des Besuchers.
func finishLogin(c *core.Core, w http.ResponseWriter, r *http.Request, cfg *config.Config,
	user, role, ip, who string, hit Hit, passes []devicePass, passkeyID string) bool {
	s := begin(c, w, r, cfg, user, role, passkeyID)
	if passkeyID != "" && !passkeyLives(c, passkeyID, role) {
		// Inzwischen gelöscht (R3 der Durchsicht): Die Sitzung steht schon
		// – das Löschen setzt erst den Zeiger um und nimmt danach die
		// Sitzungen des Passkeys aus sessions.json (EndPasskeySessions).
		// Sieht diese Prüfung ihn noch, findet das Löschen danach die neue
		// Sitzung; sieht sie ihn nicht mehr, fällt die Sitzung hier weg.
		c.Store.UpdateSessions(func(d *model.Sessions) { delete(d.Sessions, s.Key) })
		w.Header().Del("Set-Cookie")
		return false
	}
	if role == "admin" {
		ThrottleClear(c, "login", who)
	} else {
		throttleRefund(c, "login", who, hit)
	}
	if !slices.ContainsFunc(passes, func(p devicePass) bool { return p.role == role }) {
		setDeviceCookie(c, w, r, cfg, role) // ein vorhandener gültiger bleibt (keine neuen ids)
	}
	if fn := OnLogin; fn != nil {
		viaPasskey := passkeyID != ""
		c.Bg.Go("Meldung: Anmeldung", func() { fn(c, role, user, ip, viaPasskey) })
	}
	return true
}

// passkeyLives: Den Passkey id gibt es noch, mit der Rolle role.
func passkeyLives(c *core.Core, id, role string) bool {
	pks, ok := c.Store.Passkeys()
	if !ok {
		return true // Passkeys aus: dann gab es keine Anmeldung mit ihm
	}
	e, there := pks.ByID(id)
	return there && e.Role == role
}

// loginFailed ist der Schluss eines gezählten Fehlversuchs: Hat er die
// Sperre ausgelöst (hit.Count erreicht limit – einmal je Sperre), OnLockout
// nebenher; dann 1 s Pause (außerhalb der Plätze).
func loginFailed(c *core.Core, ip string, hit Hit, limit, windowSeconds int) {
	if fn := OnLockout; fn != nil && hit.Count == limit {
		c.Bg.Go("Meldung: Anmeldung gesperrt", func() { fn(c, ip, windowSeconds) })
	}
	c.Clock.Sleep(failPause)
}

// PasswordResult ist der Ausgang von CheckAccountPassword.
type PasswordResult int

const (
	// PasswordOK: Das Passwort ist das des Kontos.
	PasswordOK PasswordResult = iota + 1
	// PasswordFailed: falsch – gezählt, nach 1 s Pause.
	PasswordFailed
	// PasswordBlocked: Der Absender ist gesperrt, nichts geprüft.
	PasswordBlocked
	// PasswordBusy: kein Platz für die Prüfung (oder der Aufrufer ist
	// gegangen), nichts gezählt.
	PasswordBusy
)

func (r PasswordResult) String() string {
	switch r {
	case PasswordOK:
		return "PasswordOK"
	case PasswordFailed:
		return "PasswordFailed"
	case PasswordBlocked:
		return "PasswordBlocked"
	case PasswordBusy:
		return "PasswordBusy"
	}
	return fmt.Sprintf("PasswordResult(%d)", int(r))
}

// CheckAccountPassword prüft das Passwort des eigenen Kontos einer
// angemeldeten Sitzung (role aus der Sitzung, der Benutzer aus der
// geltenden Konfiguration) – vor dem Anlegen eines Passkeys (Passkey-Spec
// §5.2). Derselbe Weg wie Login ab Schritt 2: gesperrt → Blocked; Platz in
// den Reihen (mit Geräte-Ausweisen; sonst Busy, nicht gezählt); Versuch
// zählen (Bremse login, vor der Prüfung); genau EINE Prüfung gegen den Hash
// des Kontos (passwordTarget – ein unbrauchbarer Hash wird wie beim Login
// gegen einen anderen geprüft und gilt nie). Fehlschlag: zählt wie eine
// gescheiterte Anmeldung, an der Grenze OnLockout, 1 s Pause → Failed.
// Erfolg nimmt nur den eigenen Versuch zurück (throttleRefund, nie
// ThrottleClear – Fehlversuche davor bleiben) → OK: Richtige Prüfungen
// allein (etwa nach einem abgebrochenen Anlegen erneut „Weiter“) sperren so
// nie, und jede Sperre entsteht durch einen Fehlschlag samt OnLockout.
// Sec-Fetch-Site wird hier nicht geprüft: Dashboard-Aktionen verlangen das
// CSRF-Token. Das Passwort steht nie im Journal.
func CheckAccountPassword(c *core.Core, r *http.Request, role, password string) PasswordResult {
	cfg := c.Cfg() // eine Fassung für Grenzen und Prüfung
	limit, window, windowSeconds := loginLimits(cfg)
	ip := ClientIP(c, r)
	who := ThrottleKey(ip)
	if throttleBlocked(c, "login", who, limit, window) {
		return PasswordBlocked
	}
	role = sessionRole(role)
	user := AccountUser(cfg, role)
	passes := devicePassesOf(c, r, cfg)
	release, ok := slotsFor(c).acquire(r.Context(), c.Clock, who, passes)
	if !ok {
		return PasswordBusy
	}
	hit, good, target := checkInSlot(c, release, cfg, who, user, password, limit, window)
	switch {
	case hit.Blocked:
		return PasswordBlocked
	case good && target == role:
		throttleRefund(c, "login", who, hit)
		return PasswordOK
	}
	loginFailed(c, ip, hit, limit, windowSeconds)
	return PasswordFailed
}

// checkInSlot zählt den Versuch und prüft das Passwort, solange der Platz
// belegt ist; release läuft in jedem Fall (auch nach einem Laufzeitfehler
// in der Prüfung – sonst wäre der Platz für immer fort). good: Passwort
// richtig für ein Konto mit Rolle role.
func checkInSlot(c *core.Core, release func(), cfg *config.Config, who, user, pass string,
	limit int, window time.Duration) (hit Hit, good bool, role string) {
	defer release()
	hit = ThrottleHit(c, "login", who, limit, window)
	if hit.Blocked {
		return hit, false, ""
	}
	hash, target := passwordTarget(cfg, user)
	ok := verifyPassword(hash, pass) // genau eine Prüfung je Versuch
	return hit, ok && target != "", target
}

// fromForeignSite: Sec-Fetch-Site sagt, dass das Formular nicht von dieser
// Seite kam (index.php:47-48). Erlaubt sind nur "same-origin" (das eigene
// Formular), "none" (vom Browser selbst, z.B. Neu-Laden) und eine fehlende
// oder leere Kopfzeile (alte Browser, http://). Auch "same-site" ist fremd:
// eine ANDERE Seite unter derselben Domain. Bewusst kein Vergleich von
// Origin und Host – hinter einem Proxy, der Host umschreibt, sperrte der
// jede Anmeldung. Mehrere Zeilen zählen wie bei Nginx → PHP mit ", "
// verbunden (und sind damit fremd).
func fromForeignSite(r *http.Request) bool {
	site := strings.ToLower(model.TrimPHP(strings.Join(r.Header.Values("Sec-Fetch-Site"), ", ")))
	return site != "" && site != "same-origin" && site != "none"
}
