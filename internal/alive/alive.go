// Package alive ist api/alive.php: das Lebenszeichen für den Außen-Wächter
// (cloud_watcher/fw-alarm-watch.sh, heute auf dem NAS zu Hause). Er ruft
// alle 5 min über die ÖFFENTLICHE Adresse an; antwortet niemand, ist der
// Server von außen nicht erreichbar – das kann der Prüf-Lauf im Server nie
// selbst bemerken (er fällt mit aus). Umgekehrt merkt sich der Server jeden
// gültigen Aufruf: Verstummt der Außen-Wächter, meldet das der Prüf-Lauf.
//
// Eigenes Token (watcher_token_sha256), bewusst NIE das Maschinen-Token der
// Box: Wer den Außen-Wächter übernimmt, darf weder Status-Pushs der Box
// fälschen noch ihre Befehle abholen. Nur per POST (Felder der Adresse
// landen in Protokollen).
//
// Absichtlich schlicht: Die Antwort kommt aus dem Speicher und wartet nie –
// weder auf die Platte noch auf Bark. Der Aufruf ändert nur flüchtige Daten
// (runtime.watcher), das Sichern läuft nebenher. "Von außen erreichbar"
// meldet ok=1 auch dann, wenn nichts gesichert werden kann – dafür gibt es
// die Meldung "Dashboard DEFEKT"; stored sagt, ob das letzte Sichern der
// flüchtigen Daten gelang. Die Zeilen bleiben die von PHP: Das Skript des
// Außen-Wächters bleibt dasselbe.
package alive

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/web"
)

// maxNonce: so viele Zeichen der (gefilterten) Nonce kommen zurück.
const maxNonce = 64

// Handler ist api/alive.php – jede Methode. startedAt ist der Start des
// Servers (cron_age_s vor dem ersten vollen Lauf). In dieser Reihenfolge
// (wie PHP):
//
//  1. watcher_token_sha256 leer: 404 ohne Rumpf – nicht eingerichtet,
//     nichts verraten.
//  2. Derselbe Hash wie machine_token_sha256 (beide ohne Leerraum außen,
//     klein): 404 ohne Rumpf und eine Zeile im Journal – der Außen-Wächter
//     besäße sonst das Token der Box.
//  3. Kein POST, kein oder ein falsches Token (SHA-256 in konstanter Zeit
//     verglichen, nur aus dem Rumpf): 403 FORBIDDEN.
//  4. Merken (flüchtig): seen_at = jetzt, bark_failed_at aus dem Rumpf (wie
//     PHPs (int), negativ = 0, Zukunft = jetzt; fehlt das Feld, ist die
//     Störung vorbei: 0).
//  5. Antwort: ok=1, nonce (nur A-Z a-z 0-9, höchstens 64), stored (das
//     letzte Sichern der flüchtigen Daten VOR diesem Aufruf gelang),
//     box_age_s (-1 ohne Status der Box), cron_age_s (CronAge, nie -1),
//     cron_configured (bark_key_status eingetragen), nas_send_failed (die
//     letzte Meldung des Prüf-Laufs scheiterte, seitdem keine angenommen).
func Handler(c *core.Core, startedAt time.Time) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := c.Cfg()
		expected := strings.ToLower(model.TrimPHP(cfg.WatcherTokenSHA256))
		if expected == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		machine := strings.ToLower(model.TrimPHP(cfg.MachineTokenSHA256))
		if subtle.ConstantTimeCompare([]byte(expected), []byte(machine)) == 1 {
			c.WarnRarely("alive-token", "watcher_token_sha256 ist gleich machine_token_sha256 – api/alive.php abgeschaltet. "+
				"Für den Außen-Wächter ein EIGENES Token erzeugen.")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f, ok := web.ParseForm(w, r)
		if !ok {
			return
		}
		token := f.Get("token")
		if r.Method != http.MethodPost || token == "" || !tokenMatches(expected, token) {
			web.Forbidden(w)
			return
		}

		now := c.Clock.Now()
		stored := c.Store.SaveHealth().Volatile // vor dem eigenen Merken: das Sichern läuft nebenher
		failedAt := min(max(0, intField(f, "bark_failed_at")), now.Unix())
		c.Store.UpdateRuntime(func(d *model.Runtime) {
			d.Watcher = &model.OutsideWatcher{SeenAt: now.Unix(), BarkFailedAt: failedAt}
		})

		rt := c.Store.Runtime()
		boxAge := int64(-1)
		if rt.Box != nil && rt.Box.SeenAt > 0 {
			boxAge = max(0, now.Unix()-rt.Box.SeenAt)
		}
		var b strings.Builder
		b.WriteString("ok=1")
		b.WriteString("\nnonce=" + nonce(textField(f, "nonce")))
		b.WriteString("\nstored=" + bit(stored))
		b.WriteString("\nbox_age_s=" + strconv.FormatInt(boxAge, 10))
		b.WriteString("\ncron_age_s=" + strconv.FormatInt(CronAge(c, startedAt, now), 10))
		b.WriteString("\ncron_configured=" + bit(model.TrimPHP(cfg.BarkKeyStatus) != ""))
		b.WriteString("\nnas_send_failed=" + bit(rt.Watch.LastSendFailedAt > rt.Watch.LastSendOkAt))
		b.WriteString("\n")
		web.Text(w, http.StatusOK, b.String())
	}
}

// tokenMatches: SHA-256 des Tokens (hex) gleich dem Hash der Konfiguration –
// in konstanter Zeit.
func tokenMatches(expected, token string) bool {
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare([]byte(expected), []byte(hex.EncodeToString(sum[:]))) == 1
}

// textField: ein Feld des Rumpfs, wie PHP es mit (string) läse – trug der
// Rumpf den Namen als Liste (name[]=…), ist das dort der Text "Array".
func textField(f *web.Form, name string) string {
	if f.IsList(name) {
		return "Array"
	}
	return f.Get(name)
}

// intField: ein Feld des Rumpfs, wie PHP es mit (int) läse – eine (nicht
// leere) Liste ist dort 1, ein fehlendes Feld 0.
func intField(f *web.Form, name string) int64 {
	if f.IsList(name) {
		return 1
	}
	return model.IntOf(f.Get(name))
}

// nonce: nur A-Z a-z 0-9, dann höchstens 64 Zeichen (PHP: preg_replace, dann
// substr) – beweist dem Außen-Wächter, dass die Antwort frisch von hier kommt.
func nonce(raw string) string {
	out := make([]byte, 0, min(len(raw), maxNonce))
	for i := 0; i < len(raw) && len(out) < maxNonce; i++ {
		c := raw[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
			out = append(out, c)
		}
	}
	return string(out)
}

func bit(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// CronAge ist cron_age_s: das Alter des letzten abgeschlossenen vollen
// Prüf-Laufs in Sekunden. Der Lauf steht in runtime.json (last_run_at,
// gesetzt am Ende jedes vollen Laufs); der erste volle Lauf kommt 60 s nach
// dem Start. Nach einer echten Auszeit des Servers (Auszeit-Regel: das
// Lebenszeichen war beim Start älter als 90 s oder fehlte – dann steht
// silence_from auf dem Start danach) zählt ein Lauf von davor erst ab
// silence_from, sonst meldete der Außen-Wächter gleich nach dem
// Wiederanlauf "Prüf-Lauf hängt". Ein bloßer Neustart setzt die Zählung
// NICHT zurück: Startete der Server öfter neu, als der erste Lauf braucht,
// käme sonst nie ein Lauf zustande, und niemand merkte es. Gab es weder Lauf
// noch silence_from: die Zeit seit dem Start (startedAt; nie -1 – "noch
// nie" löste beim Außen-Wächter eine Geister-Meldung aus). Ein Zeitpunkt in
// der Zukunft zählt als jetzt (0).
func CronAge(c *core.Core, startedAt, now time.Time) int64 {
	rt := c.Store.Runtime()
	ref := max(rt.Watch.LastRunAt, rt.SilenceFrom)
	if ref <= 0 {
		ref = startedAt.Unix()
	}
	return max(0, now.Unix()-ref)
}
