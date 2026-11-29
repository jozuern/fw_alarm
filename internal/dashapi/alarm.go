package dashapi

import (
	"fmt"

	"fwalarm/internal/bark"
	"fwalarm/internal/config"
	"fwalarm/internal/model"
)

// Alarm an alle und Entwarnung (PHP: dashboard_api.php, Zweige alarm und
// false_alarm; bark_send_alarm_all und bark_send_false_alarm_all in
// lib/common.php). Beide laufen bewusst DIREKT vom Server an Bark, ohne
// Umweg über die Box: Die manuelle Alarmierung braucht man vor allem dann,
// wenn die Kette der Box gerade NICHT funktioniert. Den Ablauf hat
// runBroadcast; hier steht, was die beiden unterscheidet.

func init() {
	Register("alarm", Action{Handle: func(x *Ctx) { runBroadcast(x, alarmKind) }})
	Register("false_alarm", Action{Handle: func(x *Ctx) { runBroadcast(x, falseAlarmKind) }})
}

// alarmKind: der REAL ALARM. Titel und Text gehen so hinaus, wie sie in der
// Konfiguration stehen (auch mit Umlauten); bewusst KEIN Demo-Zusatz – ein
// Demo-Alarm sieht und klingt genau wie ein echter, er geht nur an weniger
// Empfänger. Das Probealarm-Fenster der Firmware kennt er nicht: Ein Mensch
// löst nie den Probealarm aus. Felder: bark.AlarmFields (Critical Alert mit
// dem Alarmton; stumm mit der Stumm-Lautstärke und ohne call=1).
var alarmKind = broadcastKind{
	event:   model.EvNasAlarm,
	started: model.EvNasAlarmStarted,
	text:    func(cfg *config.Config) string { return cfg.BarkAlarmBody },
	fields: func(cfg *config.Config, body string, t model.Target) map[string]string {
		return bark.AlarmFields(cfg, body, t.Muted, t.MuteVolume)
	},
	summary: func(okCount, count, mutedCount int, demo, resend, fallback bool) string {
		return summaryText("DEMO-MODUS: nur Test-Empfänger alarmiert. ",
			fmt.Sprintf("%d/%d Empfänger erreicht.", okCount, count), mutedCount, demo, resend, fallback)
	},
	empty: `Keine Alarm-Empfänger: Liste im Dashboard pflegen (Panel "Alarm-Empfänger").`,
}

// Bark-Texte der Entwarnung (ASCII).
const (
	falseAlarmTitle = "ENTWARNUNG - Fehlalarm"
	falseAlarmText  = "Der letzte Alarm war ein FEHLALARM - kein Einsatz."
)

// falseAlarmKind: die ENTWARNUNG. Ebenfalls ein Critical Alert an dieselben
// Empfänger – wer schon unterwegs ist, muss sie sicher mitbekommen –, aber
// mit dem kurzen Ton bark_false_alarm_sound und nie call=1
// (bark.FalseAlarmFields); stumm wie beim Alarm mit der Stumm-Lautstärke.
var falseAlarmKind = broadcastKind{
	event:   model.EvFalseAlarm,
	started: model.EvFalseAlarmStarted,
	text:    func(*config.Config) string { return falseAlarmText },
	fields: func(cfg *config.Config, body string, t model.Target) map[string]string {
		return bark.FalseAlarmFields(cfg, falseAlarmTitle, body, t.Muted, t.MuteVolume)
	},
	summary: func(okCount, count, mutedCount int, demo, resend, fallback bool) string {
		return summaryText("DEMO-MODUS: Entwarnung nur an den Test-Empfänger. ",
			fmt.Sprintf("Entwarnung an %d/%d Empfänger zugestellt.", okCount, count), mutedCount, demo, resend, fallback)
	},
	empty: `Keine Empfänger: Liste im Dashboard pflegen (Panel "Alarm-Empfänger").`,
}

// summaryText setzt die Zusammenfassung zusammen wie PHP: Demo-Hinweis,
// "Nachsendung: ", die Zählung, die Stummen, der Hinweis auf die Not-Liste.
func summaryText(demoNote, counted string, mutedCount int, demo, resend, fallback bool) string {
	s := ""
	if demo {
		s += demoNote
	}
	if resend {
		s += msgResendPrefix
	}
	s += counted
	if mutedCount > 0 {
		s += fmt.Sprintf(msgMutedSuffix, mutedCount)
	}
	if fallback {
		s += msgFallbackUsed
	}
	return s
}
