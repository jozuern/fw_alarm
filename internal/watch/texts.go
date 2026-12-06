package watch

import (
	"math"
	"strconv"
	"strings"
	"time"

	"fwalarm/internal/model"
	"fwalarm/internal/textde"
)

// Texte der Meldungen des Prüf-Laufs (Bark, ASCII) – wörtlich aus
// der früheren PHP-Fassung (cron/check_offline.php, lib/common.php), bis auf die
// Ausnahmen, die der Plan festlegt (Spec §7): "Dashboard DEFEKT" hat einen
// festen Text, und "Box OFFLINE" gibt nie dem Server die Schuld (Status-Pushs
// kommen auch bei kaputter Platte an).

// Text "Dashboard DEFEKT" hinter dem Zeitstempel (Plan, "Texts this plan
// fixes"); defektDetail ist zugleich der Zusatz im Kennwort WEB_FAIL und das
// Feld detail von nas_web_failed.
func defektDetail(step string) string { return "Speichern scheitert (Schritt: " + step + ")" }

func defektBody(step string) string {
	return defektDetail(step) + ". Weiter laufen: Alarm an alle, Status der Box, Anmeldung. " +
		"NICHT mehr: Aenderungen (Empfaenger, Stumm/Laut, Einstellungen) werden nicht gespeichert, " +
		"Befehle an die Box nicht ausgeliefert. Nachsehen: journalctl -u fw-alarm, Platz und Rechte von /var/lib/fw-alarm."
}

// bridgeWatcherSilent: Ab so viel Stille (s) gilt der Außen-Wächter für den
// Text von "Box OFFLINE" als stumm – er klopft alle 5 min an, mehr als 9 min
// heißt: mindestens ein Lauf fehlt sicher (PHP: BRIDGE_WATCHER_SILENT_S).
const bridgeWatcherSilent = 540

// boxOfflineText: Text von "Alarm-Box OFFLINE" hinter dem Zeitstempel – für
// die erste Meldung UND jede Erinnerung (PHP: box_offline_notice_text, ohne
// den Zweig, der dem Server die Schuld gibt). viaBridge: Der letzte Status
// kam über die Brücke auf dem NAS. watcherSilent: Sekunden seit dem letzten
// Aufruf des Außen-Wächters; watcherKnown = false: nicht eingerichtet oder
// nie gesehen (PHP: null).
func boxOfflineText(duration string, viaBridge bool, watcherSilent int64, watcherKnown bool) string {
	if viaBridge && watcherKnown && watcherSilent > bridgeWatcherSilent {
		silent := textde.OutageDuration(roundMinutes(watcherSilent))
		return "Kein Status vom ESP32 seit " + duration + " - vermutlich liegt es aber am NAS zu Hause, " +
			"nicht an der Box: Sie meldet sich noch ueber das NAS, und auch der Aussen-Waechter dort " +
			"meldet sich seit " + silent + " nicht. NAS und Internet zu Hause pruefen. " +
			"Kommen die taeglichen Bark-Heartbeats der Box noch an, laeuft sie normal und alarmiert " +
			"weiter direkt ueber Bark."
	}
	text := "Kein Status vom ESP32 seit " + duration + ". " +
		"Strom/WLAN/Box pruefen! Der Relaisalarm wuerde gerade NICHT ausgeloest. " +
		"(Manueller REAL ALARM ueber das Dashboard geht weiterhin.)"
	if viaBridge {
		text += " Die Box meldet sich noch ueber das NAS zu Hause - ist nur dieser Weg gestoert, " +
			"alarmiert sie trotzdem direkt ueber Bark."
	}
	return text
}

// roundMinutes: Sekunden in ganze Minuten, kaufmännisch gerundet, mindestens
// 1 (PHP: max(1, (int)round($s / 60))).
func roundMinutes(seconds int64) int {
	return max(1, int(math.Round(float64(seconds)/60)))
}

// roundHours: wie roundMinutes, in Stunden.
func roundHours(seconds int64) int {
	return max(1, int(math.Round(float64(seconds)/3600)))
}

// weeklyReportText: Text des Wochenberichts hinter dem Zeitstempel (PHP:
// weekly_report_text). history: Einträge des Verlaufs, neueste zuerst;
// gezählt wird bis zum ersten, der älter als 7 Tage ist. recipients und
// muted: die Zahl der Empfänger und der davon (wirksam) Stummen; demo: der
// Demo-Modus ist wirksam an.
func weeklyReportText(now time.Time, history []model.Entry, boxOnline bool, recipients, muted int, demo bool) string {
	since := now.Unix() - 7*86400
	var relay, manual, cleared, outages int
	for _, e := range history {
		if e.Int("log_at") < since {
			break // neueste zuerst – alles Weitere ist älter
		}
		// Neuere Einträge tragen demo selbst; bei alten bleibt nur der Text.
		isDemo := strings.HasPrefix(e.Str("message"), "DEMO-MODUS")
		if _, ok := e["demo"]; ok {
			isDemo = e.Bool("demo")
		}
		switch e.Str("event") {
		case model.EvRelayAlarm:
			if e.Str("source") != "remote" {
				relay++
			}
		case model.EvNasAlarm:
			if !e.Bool("resend") && !isDemo {
				manual++
			}
		case model.EvFalseAlarm:
			if !e.Bool("resend") && !isDemo {
				cleared++
			}
		case model.EvBoxOffline:
			outages++
		}
	}
	state := "OFFLINE"
	if boxOnline {
		state = "online"
	}
	text := "Letzte 7 Tage - Relaisalarme: " + strconv.Itoa(relay) + ", manuelle Alarme: " + strconv.Itoa(manual) +
		", Entwarnungen: " + strconv.Itoa(cleared) + ", Ausfaelle der Box: " + strconv.Itoa(outages) + ". " +
		"Jetzt: Box " + state + ", " + strconv.Itoa(recipients) + " Empfaenger"
	if muted > 0 {
		text += " (davon " + strconv.Itoa(muted) + " stumm)"
	}
	if demo {
		text += ", DEMO-MODUS AKTIV"
	}
	return text + "."
}
