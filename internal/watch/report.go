package watch

import (
	"context"
	"time"

	"fwalarm/internal/model"
)

// ==== 6) Wochenbericht (nur wenn eingeschaltet) ==============================
// Am gewählten Wochentag ab der gewählten Stunde (Zeitzone der
// Konfiguration), höchstens einmal pro Woche: kurze Zusammenfassung aus dem
// Verlauf. Fällt der Server an dem Tag aus, entfällt der Bericht dieser Woche.

// reportHistory: so viele Einträge des Verlaufs liest der Bericht höchstens
// (PHP: read_command_log_tail($config, 3000)).
const reportHistory = 3000

func (k *Checks) weeklyReport(ctx context.Context, w *Watcher, now time.Time) string {
	return k.listSection(ctx, w, func(p *pass) string {
		c := w.c
		kind := p.kind("weekly_report")
		local := now.In(p.loc)
		weekday := (int(local.Weekday())+6)%7 + 1 // PHP date('N'): Montag 1 … Sonntag 7
		at := now.Unix()
		if !kind.Enabled || weekday != kind.Int("weekday") || local.Hour() < kind.Int("hour") ||
			at-c.Store.Runtime().Watch.WeeklyReportAt <= 6*86400 {
			return ""
		}
		rt := c.Store.Runtime()
		since, known := w.boxSilentIn(rt, now)
		boxOnline := known && at-since.Unix() <= p.offlineAfter(rt.Box)
		st := c.Store.State()
		muteMax := st.MuteMax(p.cfg.MuteMaxSeconds)
		muted := 0
		for _, r := range st.Recipients {
			if r.Muted && !model.MuteIsStale(r, now, muteMax) {
				muted++
			}
		}
		text := weeklyReportText(now, c.Store.History(reportHistory, nil), boxOnline, len(st.Recipients), muted, st.DemoEnabled())
		ok, _ := p.notify(ctx, w, "weekly_report", "Alarm-Waechter: Wochenbericht", text, now)
		if !ok {
			return "WEEKLY_REPORT_FAILED"
		}
		c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.WeeklyReportAt = at })
		return "WEEKLY_REPORT"
	})
}
