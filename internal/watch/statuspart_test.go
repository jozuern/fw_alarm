package watch

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"fwalarm/internal/config"
	"fwalarm/internal/dashapi"
	"fwalarm/internal/model"
	"fwalarm/internal/web"
)

// watchdogPart: der Teil watchdog der Antwort von status für eine Rolle
// (admin oder readonly) – die Schlüssel in ihrer Reihenfolge und die Werte.
func (b *bench) watchdogPart(role string) (keys []string, values map[string]any) {
	b.t.Helper()
	user := "admin"
	if role != "admin" {
		user = "leser"
		b.configure(func(c *config.Config) { c.DashboardReadonlyUser, c.DashboardReadonlyPasswordHash = user, "hash-leser" })
	}
	rec := httptest.NewRecorder()
	web.Begin(b.c, rec, httptest.NewRequest(http.MethodPost, "/index.php", nil), user, role)
	var cookie string
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == "boss925_dashboard" {
			cookie = ck.Value
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/dashboard_api.php?action=status", nil)
	r.Header.Set("Cookie", "boss925_dashboard="+cookie)
	w := httptest.NewRecorder()
	web.SecurityHeaders(b.c, dashapi.Handler(b.c))(w, r)
	var out struct {
		Watchdog json.RawMessage `json:"watchdog"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		b.t.Fatalf("status: %d %s", w.Code, w.Body.String())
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

// Der Teil watchdog wie PHP ihn in dashboard_api.php baut: für jede Rolle
// configured, last_run, last_send_ok_at, last_send_failed_at und – ist der
// Außen-Wächter eingerichtet – outside_seen_at, outside_bark_failed_at,
// outside_silent_after_s; NUR für den Admin offline_alert, web_alert und
// (eingerichtet) outside_alert. Die Lese-Rolle erfährt nichts über die
// Einstellungen der Meldungen.
func TestWatchdogStatusPartPerRole(t *testing.T) {
	b := newBench(t)
	base := []string{"configured", "last_run", "last_send_ok_at", "last_send_failed_at"}
	outside := []string{"outside_seen_at", "outside_bark_failed_at", "outside_silent_after_s"}
	alerts := []string{"offline_alert", "web_alert"}
	cat := func(parts ...[]string) (out []string) {
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	check := func(name, role string, wantKeys []string, want map[string]any) {
		t.Helper()
		keys, values := b.watchdogPart(role)
		if !reflect.DeepEqual(keys, wantKeys) {
			t.Errorf("%s (%s): Schlüssel %v, erwartet %v", name, role, keys, wantKeys)
		}
		for k, v := range want {
			if !reflect.DeepEqual(values[k], v) {
				t.Errorf("%s (%s): %s = %#v, erwartet %#v", name, role, k, values[k], v)
			}
		}
	}

	// Frischer Datenordner, ohne Außen-Wächter.
	fresh := map[string]any{"configured": true, "last_run": 0.0, "last_send_ok_at": 0.0, "last_send_failed_at": 0.0}
	check("frisch", "admin", cat(base, alerts), merge(fresh, map[string]any{"offline_alert": true, "web_alert": true}))
	check("frisch", "readonly", base, fresh)

	// Nach Läufen und Meldungen; der Admin hat box_offline abgeschaltet.
	b.runtime(func(d *model.Runtime) {
		d.Watch.LastRunAt, d.Watch.LastSendOkAt, d.Watch.LastSendFailedAt = t0.Unix()-60, t0.Unix()-900, t0.Unix()-30
		d.Watcher = &model.OutsideWatcher{SeenAt: t0.Unix() - 120, BarkFailedAt: t0.Unix() - 4000}
	})
	setNotify(b, "box_offline", "enabled", "0")
	marks := map[string]any{"last_run": float64(t0.Unix() - 60), "last_send_ok_at": float64(t0.Unix() - 900),
		"last_send_failed_at": float64(t0.Unix() - 30)}
	check("nach Läufen", "admin", cat(base, alerts), merge(marks, map[string]any{"offline_alert": false, "web_alert": true}))
	check("nach Läufen", "readonly", base, marks)

	// Mit Außen-Wächter.
	b.configure(func(c *config.Config) { c.WatcherTokenSHA256 = "ab" + string(bytes.Repeat([]byte("0"), 62)) })
	seen := map[string]any{"outside_seen_at": float64(t0.Unix() - 120), "outside_bark_failed_at": float64(t0.Unix() - 4000),
		"outside_silent_after_s": 3600.0}
	check("Außen-Wächter", "admin", cat(base, outside, alerts, []string{"outside_alert"}),
		merge(seen, map[string]any{"outside_alert": true, "offline_alert": false}))
	check("Außen-Wächter", "readonly", cat(base, outside), seen)
	setNotify(b, "outside_watcher", "silent_after_s", "7200")
	setNotify(b, "outside_watcher", "enabled", "0")
	check("Außen-Wächter eingestellt", "admin", cat(base, outside, alerts, []string{"outside_alert"}),
		map[string]any{"outside_silent_after_s": 7200.0, "outside_alert": false})

	// Nie gesehen: 0; ohne Status-Key ist er nicht eingerichtet.
	b.runtime(func(d *model.Runtime) { d.Watcher = nil })
	b.configure(func(c *config.Config) { c.BarkKeyStatus = " \t" })
	check("nie gesehen", "readonly", cat(base, outside),
		map[string]any{"configured": false, "outside_seen_at": 0.0, "outside_bark_failed_at": 0.0})
}

func merge(a, b map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// setNotify speichert eine Einstellung der Meldungen, wie notify_set sie
// ablegt (Wert als Auswahl-Schlüssel in Textform).
func setNotify(b *bench, kind, key, value string) {
	b.t.Helper()
	ctx, cancel := contextWithTimeout()
	defer cancel()
	if err := b.c.Store.Update(ctx, func(d *model.State) error {
		if d.Notify.Types == nil {
			d.Notify.Types = map[string]map[string]string{}
		}
		if d.Notify.Types[kind] == nil {
			d.Notify.Types[kind] = map[string]string{}
		}
		d.Notify.Types[kind][key] = value
		return nil
	}); err != nil {
		b.t.Fatal(err)
	}
}
