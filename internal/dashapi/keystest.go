package dashapi

import (
	"context"
	"net/http"
	"strconv"

	"fwalarm/internal/bark"
	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/web"
)

// Test-Push an EINEN Empfänger (PHP: dashboard_api.php, Zweig keys_test, und
// bark_send_test in lib/common.php): eine normale Mitteilung (level=active,
// kein Critical Alert, kein call) mit dem Alarmton – prüft beim Einrichten
// eines Kollegen Key und Ton auf einmal, ohne Demo-Modus und ohne echten
// Alarm. Ändert nichts an Liste oder Version (also keine Änderung der
// Ablage); der Verlaufseintrag key_test reist in den flüchtigen Daten.

func init() {
	Register("keys_test", Action{Handle: handleKeysTest})
}

// testTries: so viele Versuche hat ein Test-Push (PHP: bark_post_many(…, 2)).
const testTries = 2

// handleKeysTest: id = Empfänger aus dem Schnappschuss (sonst "Empfänger
// nicht gefunden.", nichts gesendet, nichts im Verlauf). Gesendet wird mit
// einem Kontext, der nicht am Aufrufer hängt. Verlauf key_test mit Name,
// maskiertem Key, ok und http. Antwort wie PHP; hielt die Probe-Sperre den
// Push zurück, steht ihr fester Satz davor und statt "keine Verbindung" ihr
// Fehlertext.
func handleKeysTest(x *Ctx) {
	c := x.Core
	cfg, now := c.Cfg(), c.Clock.Now()
	found := c.Store.State().Find(formID(x))
	if found == nil {
		reply(x, msgNotFound)
		return
	}
	r := *found // eine Abschrift: der Schnappschuss wird nie verändert
	res := bark.Result{}
	if key := config.TrimPHP(r.Key); model.ValidKey(key) {
		res = c.Bark.PostMany(context.WithoutCancel(x.R.Context()), []bark.Job{{Key: key, Fields: bark.TestFields(cfg, now)}}, testTries)[0]
	}
	c.Store.Log(keyEvent(model.EvKeyTest, r, x.Sess.User, now, map[string]any{"ok": res.OK, "http": res.HTTP}))
	if res.OK {
		web.JSON(x.W, http.StatusOK, web.Object{{Key: "ok", Value: true}, {Key: "message", Value: "Test-Push an „" + r.Label +
			"“ gesendet – Bark hat ihn angenommen. Kommt er mit dem Alarmton an, ist das iPhone richtig eingerichtet."}})
		return
	}
	var why, lock string
	switch {
	case res.Err == bark.GuardErr:
		why, lock = bark.GuardErr, guardSentence(c)
	case res.HTTP == 0:
		why = "keine Verbindung zu Bark/Zeitüberschreitung"
	default:
		why = "HTTP " + strconv.Itoa(res.HTTP)
		if res.HTTP >= 400 && res.HTTP < 500 {
			why += " – Bark-Key prüfen"
		}
	}
	reply(x, lock+"Test-Push an „"+r.Label+"“ FEHLGESCHLAGEN ("+why+").")
}
