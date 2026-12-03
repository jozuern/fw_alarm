package web

import (
	"crypto/rand"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"fwalarm/internal/core"
)

// Was Sitzungs-Cookie und Geräte-Ausweis teilen: Lesen und Setzen eines
// Cookies, Zufall.

// maxSameNameCookies: So viele Cookies eines Namens sieht der Server an.
// Schickt der Browser mehrere (eine Seite unter einer Nachbar-Adresse kann
// über http Cookies mit längerem Pfad oder ohne Namen unterschieben, die er
// dann zuerst schickt – höchstens zwei je passendem Pfad), zählt unter ihnen
// beim Sitzungs-Cookie eine lebende Sitzung des Admins vor einer des
// Lese-Kontos, beim Geräte-Ausweis der gültige der besten Klasse (Admin vor
// Lese-Konto) – so verdeckt ein untergeschobenes das echte nicht (Prüfung
// A-2). 16 decken jede erreichbare Mischung ab; die Grenze hält die Arbeit
// je Anfrage klein (je Wert höchstens zwei HMAC bzw. ein SHA-256).
const maxSameNameCookies = 16

// hostPrefix: Vorsilbe beider Cookie-Namen bei HTTPS. Ein Cookie dieses
// Namens nimmt der Browser nur mit Secure, Path=/ und ohne Domain an – eine
// Seite unter einer Nachbar-Adresse (*.tunero.dev) kann keins setzen
// ("cookie tossing", Prüfung A-2). Über http (Prüfstand, 127.0.0.1) nähme
// der Browser es nicht an; dort gelten die Namen ohne Vorsilbe.
const hostPrefix = "__Host-"

// cookieName ist der Name des Cookies base in dieser Anfrage: bei HTTPS
// (IsHTTPS – dieselbe Regel wie für Secure) mit hostPrefix, sonst base.
func cookieName(c *core.Core, r *http.Request, base string) string {
	if IsHTTPS(c, r) {
		return hostPrefix + base
	}
	return base
}

// requestCookies liefert die Werte der ersten maxSameNameCookies Cookies
// des Namens, der in dieser Anfrage gilt (cookieName): bei HTTPS NUR die mit
// Vorsilbe – eines ohne kann eine Nachbar-Adresse untergeschoben haben –,
// über http nur die ohne.
func requestCookies(c *core.Core, r *http.Request, base string) []string {
	return firstCookies(r, cookieName(c, r, base))
}

// firstCookies liefert die Werte der ersten maxSameNameCookies Cookies namens
// name, in der Reihenfolge der Anfrage (jedes zählt, auch eines, das danach
// nicht passt).
func firstCookies(r *http.Request, name string) []string {
	var vals []string
	for _, ck := range r.CookiesNamed(name) {
		if len(vals) == maxSameNameCookies {
			break
		}
		vals = append(vals, ck.Value)
	}
	return vals
}

// putCookie ergänzt ck (Name ohne Vorsilbe) um die Eigenschaften, die jedes
// Cookie des Servers trägt (PHP: dashboard_cookie_options – Pfad hier "/",
// der Server hat nur diesen einen Ort; HttpOnly, SameSite=Strict, nie
// Domain; bei HTTPS Secure und der Name mit hostPrefix), und ersetzt ein
// Cookie desselben Namens, das diese Antwort schon trägt: Eine Antwort setzt
// jedes höchstens einmal (die Erneuerung durch Resume weicht der Abmeldung
// oder der neuen ID).
func putCookie(c *core.Core, w http.ResponseWriter, r *http.Request, ck *http.Cookie) {
	https := IsHTTPS(c, r)
	if https {
		ck.Name = hostPrefix + ck.Name
	}
	ck.Path = "/"
	ck.Domain = ""
	ck.HttpOnly = true
	ck.SameSite = http.SameSiteStrictMode
	ck.Secure = https
	h := w.Header()
	h["Set-Cookie"] = slices.DeleteFunc(h["Set-Cookie"], func(line string) bool {
		return strings.HasPrefix(line, ck.Name+"=")
	})
	h.Add("Set-Cookie", ck.String())
}

// randomBytes liefert n Bytes aus crypto/rand (scheitert nie: Kann das
// System keinen Zufall liefern, beendet Go das Programm, statt eine
// vorhersagbare ID auszugeben).
func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b) // liefert seit Go 1.24 nie einen Fehler
	return b
}

func logger(c *core.Core) *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}
