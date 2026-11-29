package mutelink

import (
	"bytes"
	"embed"
	"html/template"
	"io"
	"net/http"
	"strconv"
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/web"
)

// Die Antworten des Links (PHP: mute_answer, mute_page, der Zweig done=… und
// die Umleitung am Ende von api/mute.php): Klartext für Kurzbefehle und
// Skripte, eine kleine Seite für Browser. Die Seite enthält bewusst weder den
// Token noch den Bark-Key; sie nutzt das Stylesheet des Dashboards.

//go:embed templates/mute.html
var templateFiles embed.FS

var pageTemplate = template.Must(template.ParseFS(templateFiles, "templates/mute.html"))

// pageType: wie PHP mute_page (eigene Kopfzeile, utf-8 klein).
const pageType = "text/html; charset=utf-8"

// redirectType: Die Umleitung hat keinen Rumpf; PHP schickt dann seinen
// Standard (default_charset UTF-8).
const redirectType = "text/html; charset=UTF-8"

// Lampen der Seite (PHP: $lamp → $tone): ok grün, stale orange, crit rot.
const (
	toneOK   = "ok"
	toneWarn = "warn"
	toneCrit = "crit"
)

type pageData struct {
	Favicon, ThemeBoot, CSS string
	Tone, Headline, Detail  string
}

// answer ist eine Antwort, die es als Text und als Seite gibt (PHP:
// mute_answer).
type answer struct {
	status           int
	text             string
	headline, detail string
}

// Die Antworten, wörtlich aus api/mute.php (Texte ASCII, Seiten mit
// Umlauten; alle Seiten mit roter Lampe).
var (
	ansNoState = answer{http.StatusBadRequest, "ok=0\nerror=state fehlt (on oder off)\n", "Link unvollständig",
		"In diesem Link fehlt die Angabe, ob stumm oder laut geschaltet werden soll. " +
			"Bitte den Link im Dashboard neu kopieren. Es wurde nichts geändert."}
	ansTooMany = answer{http.StatusTooManyRequests, "ok=0\nerror=zu viele Fehlversuche - spaeter erneut\n", "Zu viele Fehlversuche",
		"Von dieser Adresse kamen zu viele ungültige Aufrufe. Bitte später erneut versuchen."}
	ansUnknown = answer{http.StatusNotFound, "ok=0\nerror=unbekannter Empfaenger\n", "Unbekannter Link",
		"Dieser Link gehört zu keinem Empfänger (mehr). Bitte beim Admin einen neuen Link holen. " +
			"Es wurde nichts geändert."}
	ansStorage = answer{http.StatusInternalServerError, "ok=0\nerror=speichern fehlgeschlagen\n", "Nicht gespeichert",
		"Die Änderung konnte gerade nicht gespeichert werden. Bitte später erneut versuchen " +
			"oder den Admin informieren."}
)

// ansPreview: Antwort an Vorschau-Abrufer – immer Text, auch für Browser.
const ansPreview = "ok=0\nerror=Vorschau - nichts geaendert\n"

// reply: a als Seite (html) oder als Text.
func reply(w http.ResponseWriter, html bool, a answer) {
	if !html {
		web.Text(w, a.status, a.text)
		return
	}
	writePage(w, a.status, toneCrit, a.headline, a.detail)
}

// storageFailed: Speichern gescheitert, Frist abgelaufen oder Notbetrieb –
// ehrlich melden, 500 (PHP: mute_storage_failed). Gezählt wird das nie.
func storageFailed(w http.ResponseWriter, html bool) { reply(w, html, ansStorage) }

// writePage schreibt die Seite. Die Vorlage füllt erst einen Puffer –
// scheitert sie (ein Fehler im Programm), geht eine 500 ohne Rumpf hinaus
// statt einer halben Seite – als Klartext ausgewiesen (sonst riete der
// Browser den Typ).
func writePage(w http.ResponseWriter, status int, tone, headline, detail string) {
	writePageWith(pageTemplate, w, status, tone, headline, detail)
}

// writePageWith: writePage mit der Vorlage tmpl.
func writePageWith(tmpl *template.Template, w http.ResponseWriter, status int, tone, headline, detail string) {
	var buf bytes.Buffer
	err := tmpl.Execute(&buf, pageData{
		Favicon: assetURL("assets/favicon.svg"), ThemeBoot: assetURL("assets/app/theme-boot.js"), CSS: assetURL("assets/app.css"),
		Tone: tone, Headline: headline, Detail: detail,
	})
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", pageType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.Copy(w, &buf) // scheitert nur, wenn der Aufrufer schon fort ist
}

// assetURL: die Adresse relativ zu api/ mit Versions-Parameter (PHP:
// '../' . $rel . '?v=' . filemtime – hier die Version der eingebetteten
// Datei; eine fehlende hätte wie dort 0).
func assetURL(p string) string {
	v := web.AssetVersion(p)
	if v == "" {
		v = "0"
	}
	return "../" + p + "?v=" + v
}

// doneQuery: die Parameter der Bestätigungsseite – nur Zahlen und
// Schalter, nichts Persönliches. done on|off; vol 0–10; until Zeitpunkt der
// automatischen Rückschaltung (0 = keine); perm genau "1" = dauerhaft stumm;
// at Zeitpunkt des Umschaltens; same genau "1" = der Aufruf hat nichts
// geändert (at ist dann der Beginn der bestehenden Stummschaltung bzw. 0).
type doneQuery struct {
	on, same, perm bool
	at, until      int64
	vol            int
}

// parseDone liest die Bestätigungsseite aus der Adresse (PHP: done mit
// trim und klein geschrieben; Zahlen wie (int); at und until nicht unter 0,
// vol auf 0–10). ok = done ist on oder off.
func parseDone(r *http.Request) (q doneQuery, ok bool) {
	raw, _ := web.Query(r, "done")
	done := asciiLower(config.TrimPHP(raw))
	if done != "on" && done != "off" {
		return q, false
	}
	num := func(name string) int64 {
		v, _ := web.Query(r, name)
		return model.IntOf(v)
	}
	exact := func(name string) bool {
		v, _ := web.Query(r, name)
		return v == "1"
	}
	q.on = done == "on"
	q.at = max(0, num("at"))
	q.same = exact("same")
	q.vol = int(min(10, max(0, num("vol"))))
	q.until = max(0, num("until"))
	q.perm = exact("perm")
	return q, true
}

// donePage: Lampe, Überschrift und Text der Bestätigungsseite (PHP
// api/mute.php 112–136), Zeiten in der Zeitzone loc.
func donePage(q doneQuery, loc *time.Location) (tone, headline, detail string) {
	when := ""
	if q.at > 0 {
		when = dayAndTime(q.at, loc)
	}
	var stamp string
	switch {
	case q.same && when != "":
		stamp = " Unverändert – stumm seit " + when + "."
	case q.same:
		stamp = " Unverändert – war schon so eingestellt."
	case when != "":
		stamp = " Umgeschaltet am " + when + "."
	}
	if !q.on {
		headline = "Wieder laut"
		if q.same {
			headline = "Laut"
		}
		return toneOK, headline, "Alarme kommen bei dir mit vollem Ton an." + stamp
	}
	level := "lautlos"
	if q.vol != 0 {
		level = "nur leise (Lautstärke " + strconv.Itoa(q.vol) + " von 10)"
	}
	detail = "Alarme kommen bei dir weiterhin an und bleiben sichtbar, aber " + level + "."
	switch {
	case q.perm:
		detail += " Du bist dauerhaft stumm geschaltet: Das endet erst, wenn du oder der Admin wieder laut schaltet."
	case q.until > 0:
		detail += " Spätestens am " + dayAndTime(q.until, loc) + " wird automatisch wieder laut geschaltet."
	}
	return toneWarn, "Stumm geschaltet", detail + stamp
}

// dayAndTime: "16.11. um 14:05 Uhr" (PHP: date('d.m.') . ' um ' .
// date('H:i') . ' Uhr').
func dayAndTime(unix int64, loc *time.Location) string {
	t := time.Unix(unix, 0).In(loc)
	return t.Format("02.01.") + " um " + t.Format("15:04") + " Uhr"
}

// redirectQuery: die Adresse der Bestätigungsseite nach einem Aufruf im
// Browser, ohne Token und Key (PHP: http_build_query in dieser Reihenfolge).
// want = stumm; changed = der Aufruf hat umgeschaltet (at = jetzt), sonst
// same=1 und at = Beginn der bestehenden Stummschaltung bzw. 0 bei laut; r =
// der Eintrag danach; muteMax = wirksame Höchstdauer (0 = keine
// Rückschaltung). Bei stumm: vol, perm und until = muted_at + muteMax (0,
// wenn dauerhaft, ohne Rückschaltung oder ohne Beginn).
func redirectQuery(want, changed bool, r model.Recipient, now int64, muteMax int) string {
	done := "off"
	if want {
		done = "on"
	}
	q := "done=" + done
	switch {
	case changed:
		q += "&at=" + strconv.FormatInt(now, 10)
	case want:
		q += "&same=1&at=" + strconv.FormatInt(r.MutedAt, 10)
	default:
		q += "&same=1&at=0"
	}
	if !want {
		return q
	}
	perm, until := "0", int64(0)
	if r.MutePermanent {
		perm = "1"
	} else if muteMax > 0 && r.MutedAt > 0 {
		until = r.MutedAt + int64(muteMax)
	}
	return q + "&vol=" + strconv.Itoa(min(10, max(0, r.MuteVolume))) + "&perm=" + perm + "&until=" + strconv.FormatInt(until, 10)
}

// redirect: 303 auf die Bestätigungsseite – "danach per GET weiter". Die
// umschaltende Adresse (mit Token) steht so nicht im Tab; Neu laden,
// "Zurück" oder ein von iOS wiederhergestellter Tab zeigen nur noch die
// Bestätigung und schalten nichts. Location relativ wie PHP.
func redirect(w http.ResponseWriter, query string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Location", "mute.php?"+query)
	h.Set("Content-Type", redirectType)
	w.WriteHeader(http.StatusSeeOther)
}
