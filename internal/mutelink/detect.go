package mutelink

import (
	"net/http"
	"regexp"
	"strings"
)

// Wer ruft den Link auf (PHP: api/mute.php, Zeilen 34–63)?

// previewAgents: Kennungen der Vorschau-Abrufer von Messengern, Mail-Scannern
// und Suchmaschinen (PHP: der Ausdruck in api/mute.php). iMessage, WhatsApp,
// Signal und Co. holen einen verschickten Link schon beim ABSENDER ab – ohne
// diese Sperre schaltete der Admin einen Kollegen unbemerkt stumm, nur indem
// er ihm seinen Link schickt. Verglichen wird auf der nur in ASCII klein
// geschriebenen Kennung (PHP: preg_match /i ohne /u faltet nur ASCII; Gos
// (?i) faltete auch das lange s und das Kelvin-Zeichen). \b ist in beiden
// nur die Grenze eines ASCII-Worts.
var previewAgents = regexp.MustCompile(`facebookexternalhit|facebot|twitterbot|whatsapp|telegrambot|slackbot|discordbot|` +
	`linkedinbot|skypeuripreview|signal|bingpreview|embedly|ms-office|safelinks|` +
	`preview|crawler|spider|bot/|\bbot\b`)

// previewPurposes: Vorab-Abrufe des Browsers selbst (Chrome: Sec-Purpose
// prefetch/prerender, Firefox: X-Moz/Purpose) – sonst schaltete schon das
// Eintippen eines bekannten Links in die Adresszeile unbemerkt um.
var previewPurposes = regexp.MustCompile(`prefetch|prerender|preview`)

// isPreview: Diese Anfrage schaltet nichts – jede Methode außer GET und
// POST (genau so geschrieben; HEAD holen Vorschauen gern), ein Vorab-Abruf
// des Browsers (Sec-Purpose, Purpose, X-Purpose, X-Moz) oder ein bekannter
// Vorschau-Abrufer (User-Agent). Ein echter Kurzbefehl ("URL abrufen")
// sendet GET oder POST mit iOS-Kennung.
func isPreview(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		return true
	}
	purpose := asciiLower(strings.Join([]string{
		header(r, "Sec-Purpose"), header(r, "Purpose"), header(r, "X-Purpose"), header(r, "X-Moz"),
	}, " "))
	return previewPurposes.MatchString(purpose) || previewAgents.MatchString(asciiLower(header(r, "User-Agent")))
}

// wantsHTML: Ein Mensch öffnet den Link im Browser (Kurzbefehl "URL öffnen",
// Antippen in den Notizen, Test am PC) – erkannt an einer Seiten-Navigation:
// GET mit Sec-Fetch-Dest genau "document" oder text/html irgendwo in Accept
// (Groß/Klein egal, PHP: stripos). Kurzbefehle mit "Inhalte von URL
// abrufen" und Skripte senden das nicht und bekommen unverändert die
// Text-Antwort.
func wantsHTML(r *http.Request) bool {
	return r.Method == http.MethodGet &&
		(header(r, "Sec-Fetch-Dest") == "document" || strings.Contains(asciiLower(header(r, "Accept")), "text/html"))
}

// header: alle Zeilen einer Kopfzeile, mit ", " verbunden – mehrere Zeilen
// derselben Art zählen alle.
func header(r *http.Request, name string) string { return strings.Join(r.Header.Values(name), ", ") }

// asciiLower schreibt nur A–Z klein (PHP 8: strtolower), alle anderen Bytes
// bleiben, wie sie sind – auch ungültiges UTF-8.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
