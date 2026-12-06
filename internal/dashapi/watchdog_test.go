package dashapi

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
)

// watchdogOf: der Teil watchdog der Antwort von status für die Sitzung
// cookie – die Schlüssel in ihrer Reihenfolge und die Werte.
func (b *bench) watchdogOf(cookie string) (keys []string, values map[string]any) {
	b.t.Helper()
	var out struct {
		Watchdog json.RawMessage `json:"watchdog"`
	}
	if err := json.Unmarshal([]byte(b.statusOf(cookie)), &out); err != nil {
		b.t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(out.Watchdog))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		b.t.Fatalf("watchdog ist kein Objekt: %s", out.Watchdog)
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			b.t.Fatal(err)
		}
		keys = append(keys, tok.(string))
		var v any
		if err := dec.Decode(&v); err != nil {
			b.t.Fatal(err)
		}
	}
	if err := json.Unmarshal(out.Watchdog, &values); err != nil {
		b.t.Fatal(err)
	}
	return keys, values
}

// Der Teil watchdog: für jede Rolle configured, last_run, last_send_ok_at,
// last_send_failed_at, check_interval_s und – ist der Außen-Wächter
// eingerichtet – outside_seen_at, outside_bark_failed_at; NUR für den Admin
// outside_silent_after_s (eingerichtet), offline_alert, web_alert und
// (eingerichtet) outside_alert. Die Lese-Rolle erfährt nichts über die
// Einstellungen der Meldungen (Regel (6)).
func TestWatchdogPartPerRole(t *testing.T) {
	b := newBench(t)
	admin, _ := b.login("admin", "admin")
	reader, _ := b.login("leser", "readonly")
	base := []string{"configured", "last_run", "last_send_ok_at", "last_send_failed_at", "check_interval_s"}
	outside := []string{"outside_seen_at", "outside_bark_failed_at"}
	alerts := []string{"offline_alert", "web_alert"}
	cat := func(parts ...[]string) (out []string) {
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	merge := func(a, c map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range a {
			out[k] = v
		}
		for k, v := range c {
			out[k] = v
		}
		return out
	}
	check := func(name, cookie string, wantKeys []string, want map[string]any) {
		t.Helper()
		keys, values := b.watchdogOf(cookie)
		if !reflect.DeepEqual(keys, wantKeys) {
			t.Errorf("%s: Schlüssel %v, erwartet %v", name, keys, wantKeys)
		}
		for k, v := range want {
			if !reflect.DeepEqual(values[k], v) {
				t.Errorf("%s: %s = %#v, erwartet %#v", name, k, values[k], v)
			}
		}
	}
	setNotify := func(kind, key, value string) {
		t.Helper()
		b.update(func(d *model.State) {
			if d.Notify.Types == nil {
				d.Notify.Types = map[string]map[string]string{}
			}
			if d.Notify.Types[kind] == nil {
				d.Notify.Types[kind] = map[string]string{}
			}
			d.Notify.Types[kind][key] = value
		})
	}

	// Frischer Datenordner, ohne Außen-Wächter, ohne selbsttätige Läufe.
	fresh := map[string]any{"configured": true, "last_run": 0.0, "last_send_ok_at": 0.0, "last_send_failed_at": 0.0,
		"check_interval_s": 0.0}
	check("frisch (Admin)", admin, cat(base, alerts), merge(fresh, map[string]any{"offline_alert": true, "web_alert": true}))
	check("frisch (Lese-Rolle)", reader, base, fresh)

	// check_interval_s: der geltende Abstand der vollen Läufe; aus = 0.
	for _, tc := range []struct{ set, want int }{{900, 900}, {60, 60}, {-5, 0}, {0, 0}} {
		b.setCfg(func(c *config.Config) { c.CheckIntervalSeconds = tc.set })
		for _, cookie := range []string{admin, reader} {
			if _, v := b.watchdogOf(cookie); v["check_interval_s"] != float64(tc.want) {
				t.Errorf("check_interval_seconds %d: %v, erwartet %d", tc.set, v["check_interval_s"], tc.want)
			}
		}
	}
	b.setCfg(func(c *config.Config) { c.CheckIntervalSeconds = 900 })

	// Nach Läufen und Meldungen; der Admin hat box_offline abgeschaltet.
	b.c.Store.UpdateRuntime(func(d *model.Runtime) {
		d.Watch.LastRunAt, d.Watch.LastSendOkAt, d.Watch.LastSendFailedAt = t0.Unix()-60, t0.Unix()-900, t0.Unix()-30
		d.Watcher = &model.OutsideWatcher{SeenAt: t0.Unix() - 120, BarkFailedAt: t0.Unix() - 4000}
	})
	setNotify("box_offline", "enabled", "0")
	marks := map[string]any{"last_run": float64(t0.Unix() - 60), "last_send_ok_at": float64(t0.Unix() - 900),
		"last_send_failed_at": float64(t0.Unix() - 30), "check_interval_s": 900.0}
	check("nach Läufen (Admin)", admin, cat(base, alerts), merge(marks, map[string]any{"offline_alert": false, "web_alert": true}))
	check("nach Läufen (Lese-Rolle)", reader, base, marks)

	// Mit Außen-Wächter: die Schwelle "stumm" nur für den Admin.
	b.setCfg(func(c *config.Config) { c.WatcherTokenSHA256 = "ab" + strings.Repeat("0", 62) })
	seen := map[string]any{"outside_seen_at": float64(t0.Unix() - 120), "outside_bark_failed_at": float64(t0.Unix() - 4000)}
	check("Außen-Wächter (Admin)", admin, cat(base, outside, []string{"outside_silent_after_s"}, alerts, []string{"outside_alert"}),
		merge(seen, map[string]any{"outside_silent_after_s": 3600.0, "outside_alert": true, "offline_alert": false}))
	check("Außen-Wächter (Lese-Rolle)", reader, cat(base, outside), seen)
	setNotify("outside_watcher", "silent_after_s", "7200")
	setNotify("outside_watcher", "enabled", "0")
	check("Außen-Wächter eingestellt", admin, cat(base, outside, []string{"outside_silent_after_s"}, alerts, []string{"outside_alert"}),
		map[string]any{"outside_silent_after_s": 7200.0, "outside_alert": false})
	if _, v := b.watchdogOf(reader); v["outside_silent_after_s"] != nil {
		t.Errorf("Lese-Rolle sieht die Schwelle: %v", v)
	}

	// Nie gesehen: 0; ohne Status-Key: configured=false.
	b.c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watcher = nil })
	b.setCfg(func(c *config.Config) { c.BarkKeyStatus = " \t" })
	check("nie gesehen", reader, cat(base, outside),
		map[string]any{"configured": false, "outside_seen_at": 0.0, "outside_bark_failed_at": 0.0})
}
