package dashapi

import (
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/notify"
	"fwalarm/internal/web"
)

// Der Teil watchdog der Antwort von status (PHP: dashboard_api.php, Zweig
// status): Selbstüberwachung des Prüf-Laufs – das Dashboard warnt, wenn er
// nie oder zu lange nicht lief und wenn er zwar läuft, seine Meldungen aber
// nicht zustellen kann. Aus dem Speicher, ohne Sperre.
//
// Die Felder in dieser Reihenfolge:
//
//   - Für jede Rolle: configured (bark_key_status eingetragen, ohne Leerraum
//     außen); last_run, last_send_ok_at, last_send_failed_at (die Merker des
//     Prüf-Laufs, 0 = nie); check_interval_s (der Abstand der selbsttätigen
//     vollen Läufe in Sekunden, wie er gerade gilt – 0 = keine; daran misst
//     die Oberfläche "Prüf-Lauf hängt").
//   - Ist der Außen-Wächter eingerichtet, für jede Rolle: wann er zuletzt
//     api/alive.php aufrief (outside_seen_at) und ob er seine eigenen
//     Meldungen zustellen kann (outside_bark_failed_at, 0 = ja) – nur Zeiten,
//     keine Adresse, kein Token.
//   - NUR für den Admin (Regel (6) der Meldungen an den Admin: die
//     Einstellungen seiner Meldungen gehen die Lese-Rolle nichts an): ab wann
//     der Außen-Wächter als stumm gilt (outside_silent_after_s, dieselbe
//     Schwelle wie die Meldung; nur eingerichtet), ob die
//     sicherheitsrelevanten Meldungen an sind (offline_alert, web_alert,
//     eingerichtet auch outside_alert).
func watchdogPart(x *Ctx) web.Object {
	c := x.Core
	cfg := c.Cfg()
	rt := c.Store.Runtime()
	w := rt.Watch
	obj := web.Object{
		{Key: "configured", Value: model.TrimPHP(cfg.BarkKeyStatus) != ""},
		{Key: "last_run", Value: w.LastRunAt},
		{Key: "last_send_ok_at", Value: w.LastSendOkAt},
		{Key: "last_send_failed_at", Value: w.LastSendFailedAt},
		{Key: "check_interval_s", Value: int64(cfg.CheckInterval() / time.Second)},
	}
	outside := notify.OutsideWatcherConfigured(cfg)
	if outside {
		var seen, failed int64
		if ow := rt.Watcher; ow != nil {
			seen, failed = ow.SeenAt, ow.BarkFailedAt
		}
		obj = append(obj,
			web.Member{Key: "outside_seen_at", Value: seen},
			web.Member{Key: "outside_bark_failed_at", Value: failed},
		)
	}
	if x.Sess.Role != "admin" {
		return obj
	}
	if outside {
		silentAfter := 3600 // PHP: ?? 3600 – die Tabelle liefert immer einen Wert
		if ks, ok := notify.Settings(c).Types[notify.KindOutsideWatcher]; ok {
			silentAfter = ks.Int("silent_after_s")
		}
		obj = append(obj, web.Member{Key: "outside_silent_after_s", Value: silentAfter})
	}
	boxOffline, nasWeb, outsideOn := notify.ImportantFlags(c)
	obj = append(obj, web.Member{Key: "offline_alert", Value: boxOffline}, web.Member{Key: "web_alert", Value: nasWeb})
	if outside {
		obj = append(obj, web.Member{Key: "outside_alert", Value: outsideOn})
	}
	return obj
}
