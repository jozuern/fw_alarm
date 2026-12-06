package dashapi

import (
	"net/http"

	"fwalarm/internal/model"
	"fwalarm/internal/web"
)

// Die Aktion status (PHP: dashboard_api.php, Zweig status): der Stand für
// das Dashboard, alle 5 s je offenem Tab. Gebaut aus den Schnappschüssen im
// Speicher – sie liest keine Datei und ändert nichts (die Sitzung erneuert
// Resume schon vorher). Jeder Teil der Antwort wird hier ausgerechnet, mit
// den Regeln aus model (Befehl, Demo-Modus, Boards, Box offline) – es gibt
// keine Teile, die andere Pakete beim Start einhängen.

func init() { Register("status", Action{Handle: handleStatus}) }

// handleStatus: die Felder in PHPs Reihenfolge (TestStatusKeySet).
func handleStatus(x *Ctx) {
	cfg := x.Core.Cfg()
	now := x.Core.Clock.Now()
	box := x.Core.Store.Runtime().Box
	status, seenAge, offline := boxView(box, cfg.OfflineAfterSeconds, now.Unix())
	web.JSON(x.W, http.StatusOK, web.Object{
		{Key: "ok", Value: true},
		{Key: "status", Value: status},
		{Key: "seen_age_seconds", Value: seenAge},
		{Key: "offline", Value: offline},
		{Key: "command", Value: commandPart(x)},
		// Demo-Modus + Listen-Version: Damit zeigt das Dashboard, ob die Box
		// die aktuelle Liste schon übernommen hat.
		{Key: "demo", Value: demoInfo(modeNow(x.Core, x.Core.Store.State(), cfg, now))},
		{Key: "nas_keys_version", Value: listVersion(x)},
		{Key: "demo_sync_ok", Value: demoSyncOK(x)},
		// Hinweis auf mehrere bzw. fremde Boards mit dem Maschinen-Token (PHP:
		// device_hint($config), für jede Rolle) – aus der Liste der Boards, die
		// der Status-Push führt.
		{Key: "device_hint", Value: model.DeviceHint(x.Core.Store.Runtime(), cfg.BoxDeviceID, now, cfg.OfflineAfterSeconds)},
		// Zeitzone für die Zeitangaben im Browser.
		{Key: "timezone", Value: cfg.Location().String()},
		// Das aktuelle Token: Ein alter Tab übernimmt es nach einer
		// Neuanmeldung in einem anderen – sonst scheiterte sein erster Alarm.
		{Key: "csrf", Value: x.Sess.CSRF},
		{Key: "watchdog", Value: watchdogPart(x)},
		{Key: "server_time", Value: now.Unix()},
	})
}

// boxView: der letzte Push für die Anzeige, sein Alter und ob die Box als
// offline gilt (PHP: latest_status.json im Zweig status).
//
// status: die gepushten Felder in ihrer Reihenfolge, dahinter seen_at und
// via_bridge – hieß ein Feld der Box schon so, steht der Wert des Servers an
// dessen Stelle (wie PHP sie ins Array setzte); die Adresse der Wache
// (remote_addr) nie. Hat sich die Box nie gemeldet: [] (PHPs leeres Array).
// seenAge: Sekunden seit dem Push, nil ohne Ankunftszeit. offline: kein
// Push oder älter als die Schwelle model.OfflineAfter (offline_after_seconds,
// während einer Alarm-Zustellung der Box mindestens 600 s) – dieselbe Regel
// wie im Prüf-Lauf.
func boxView(box *model.BoxStatus, offlineAfter int, now int64) (status, seenAge any, offline bool) {
	if box == nil {
		return []any{}, nil, true
	}
	var obj web.Object
	at := map[string]int{}
	put := func(key string, v any) {
		if i, ok := at[key]; ok {
			obj[i].Value = v
			return
		}
		at[key] = len(obj)
		obj = append(obj, web.Member{Key: key, Value: v})
	}
	for _, f := range box.Fields {
		put(f.Name, f.Value)
	}
	put("seen_at", box.SeenAt)
	put("remote_addr", nil) // Stelle wie in PHP, gleich wieder fort
	put("via_bridge", box.ViaBridge)
	out := obj[:0:0]
	for _, m := range obj {
		if m.Key != "remote_addr" {
			out = append(out, m)
		}
	}
	if box.SeenAt <= 0 {
		return out, nil, true
	}
	age := now - box.SeenAt
	return out, age, age > int64(model.OfflineAfter(box, offlineAfter))
}
