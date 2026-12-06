// Package alarmto rechnet aus, an wen ein Alarm vom Dashboard JETZT ginge
// (PHP: alarm_recipients in lib/common.php) – die EINE Rechnung für den
// Versand (dashapi), die Meldung "Dashboard NOTBETRIEB" des Prüf-Laufs
// (watch) und fw-alarm health (app). Reine Regel über die Momentaufnahme
// der Ablage: kein HTTP, kein Versand.
package alarmto

import (
	"time"

	"fwalarm/internal/config"
	"fwalarm/internal/core"
	"fwalarm/internal/model"
)

// Woher die Empfänger eines Versands stammen (Recipients.Source).
const (
	SourceList   = "list"   // die gepflegte Empfängerliste
	SourceRescue = "rescue" // Notbetrieb: die Not-Kopie recipients.rescue.json
	SourceConfig = "config" // die Not-Liste der Konfiguration (bark_keys_alarm)
)

// Recipients sind die Empfänger, an die ein Alarm JETZT ginge: Demo = nur
// der Demo-Empfänger, UsedFallback = die Not-Liste der Konfiguration griff
// (und hat mindestens einen Key).
type Recipients struct {
	Targets            []model.Target
	Demo, UsedFallback bool
	Source             string // SourceList | SourceRescue | SourceConfig
}

// Now: an wen ein Alarm jetzt ginge – aus EINER Momentaufnahme von Liste
// und Demo-Zustand, mit derselben Rechnung wie beim Versand (Of).
func Now(c *core.Core) Recipients {
	return Of(c, c.Store.State(), c.Cfg(), c.Clock.Now())
}

// Of rechnet die Empfänger aus der Momentaufnahme st:
//   - Notbetrieb: die Not-Kopie, wie sie beim Start gelesen wurde
//     (model.Rescue.Targets mit der Höchstdauer der Stummschaltung, die
//     die Kopie trägt, sonst der aus der Konfiguration – überfällig Stumme
//     zählen als laut; steht ein gültiger Demo-Empfänger darin, nur er).
//     Keine lesbare Kopie oder keiner ihrer Keys gültig: die Not-Liste der
//     Konfiguration.
//   - Sonst die effektive Liste (model.State.Effective: gültig, einmalig,
//     höchstens 10, überfällig Stumme laut, im Demo-Modus nur der
//     Demo-Empfänger); ist sie leer, die Not-Liste der Konfiguration.
func Of(c *core.Core, st *model.State, cfg *config.Config, now time.Time) Recipients {
	if c.Store.Emergency() {
		if r, ok := c.Store.Rescue(); ok {
			if targets, demo, ok := r.Targets(now, r.MuteMax(cfg.MuteMaxSeconds)); ok {
				return Recipients{Targets: targets, Demo: demo, Source: SourceRescue}
			}
		}
		return fromConfig(cfg, false)
	}
	if targets := st.Effective(now, st.MuteMax(cfg.MuteMaxSeconds)); len(targets) > 0 {
		return Recipients{Targets: targets, Demo: st.DemoEnabled(), Source: SourceList}
	}
	return fromConfig(cfg, st.DemoEnabled())
}

// Config: die Not-Liste der Konfiguration, bereinigt wie beim Versand –
// fw-alarm health vergleicht ihre Länge mit der Empfängerliste.
func Config(cfg *config.Config) Recipients { return fromConfig(cfg, false) }

// fromConfig: die Not-Liste der Konfiguration, bereinigt wie die Firmware –
// gültig (Leerraum außen zählt nicht), einmalig (sonst zwei Critical Alerts
// mit call=1), höchstens 10; id 0 und ohne Namen (sie lassen sich deshalb
// nicht gezielt nachsenden), laut.
func fromConfig(cfg *config.Config, demo bool) Recipients {
	out := Recipients{Demo: demo, Source: SourceConfig}
	for _, raw := range cfg.BarkKeysAlarm {
		key := model.TrimPHP(raw)
		if !model.ValidKey(key) || len(out.Targets) >= model.MaxRecipients || hasKey(out.Targets, key) {
			continue
		}
		out.Targets = append(out.Targets, model.Target{Key: key})
	}
	out.UsedFallback = len(out.Targets) > 0
	return out
}

func hasKey(ts []model.Target, key string) bool {
	for _, t := range ts {
		if t.Key == key {
			return true
		}
	}
	return false
}
