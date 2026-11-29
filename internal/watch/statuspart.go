package watch

import (
	"fwalarm/internal/config"
	"fwalarm/internal/dashapi"
	"fwalarm/internal/notify"
	"fwalarm/internal/web"
)

// Der Teil watchdog der Antwort von status (PHP: dashboard_api.php, Zweig
// status): Selbstüberwachung des Prüf-Laufs – das Dashboard warnt, wenn er
// nie oder zu lange nicht lief und wenn er zwar läuft, seine Meldungen aber
// nicht zustellen kann. Aus dem Speicher, ohne Sperre.
func init() { dashapi.StatusPart("watchdog", statusPart) }

// statusPart: die Felder in PHPs Reihenfolge.
//
//   - configured: bark_key_status eingetragen (ohne Leerraum außen);
//     last_run, last_send_ok_at, last_send_failed_at: die Merker des
//     Prüf-Laufs (0 = nie).
//   - Ist der Außen-Wächter eingerichtet: wann er zuletzt api/alive.php
//     aufrief, ob er seine eigenen Meldungen zustellen kann (bark_failed_at,
//     0 = ja) und ab wann er als stumm gilt (dieselbe Schwelle wie die
//     Meldung) – nur Zeiten, keine Adresse, kein Token.
//   - NUR für den Admin: ob die sicherheitsrelevanten Meldungen an sind
//     (offline_alert, web_alert, eingerichtet auch outside_alert) – die
//     Einstellungen seiner Meldungen gehen die Lese-Rolle nichts an.
func statusPart(x *dashapi.Ctx) any {
	c := x.Core
	cfg := c.Cfg()
	w := c.Store.Runtime().Watch
	obj := web.Object{
		{Key: "configured", Value: config.TrimPHP(cfg.BarkKeyStatus) != ""},
		{Key: "last_run", Value: w.LastRunAt},
		{Key: "last_send_ok_at", Value: w.LastSendOkAt},
		{Key: "last_send_failed_at", Value: w.LastSendFailedAt},
	}
	outside := notify.OutsideWatcherConfigured(cfg)
	if outside {
		var seen, failed int64
		if ow := c.Store.Runtime().Watcher; ow != nil {
			seen, failed = ow.SeenAt, ow.BarkFailedAt
		}
		silentAfter := 3600 // PHP: ?? 3600 – die Tabelle liefert immer einen Wert
		if ks, ok := notify.Settings(c).Types[notify.KindOutsideWatcher]; ok {
			silentAfter = ks.Int("silent_after_s")
		}
		obj = append(obj,
			web.Member{Key: "outside_seen_at", Value: seen},
			web.Member{Key: "outside_bark_failed_at", Value: failed},
			web.Member{Key: "outside_silent_after_s", Value: silentAfter},
		)
	}
	if x.Sess.Role == "admin" {
		boxOffline, nasWeb, outsideOn := notify.ImportantFlags(c)
		obj = append(obj, web.Member{Key: "offline_alert", Value: boxOffline}, web.Member{Key: "web_alert", Value: nasWeb})
		if outside {
			obj = append(obj, web.Member{Key: "outside_alert", Value: outsideOn})
		}
	}
	return obj
}
