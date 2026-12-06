package model

// AlarmPendingOfflineAfter: so lange (s) gilt die Box mindestens noch nicht
// als offline, solange ihr letzter Push eine laufende Alarm-Zustellung meldet
// (alarm_pending=1) – sie blockiert dann zwischen ihren Bark-Versuchen
// länger als sonst und pusht seltener (PHP: dashboard_api.php, Zweig status).
const AlarmPendingOfflineAfter = 600

// OfflineAfter ist die Schwelle "Box offline" in Sekunden für den letzten
// Push box: base (die Schwelle des Aufrufers – offline_after_seconds im
// Dashboard, im Prüf-Lauf die größere aus ihr und der Einstellung der
// Meldung), aber mindestens AlarmPendingOfflineAfter, solange der Push
// alarm_pending=1 meldet. Die EINE Regel für Dashboard und Prüf-Lauf – sonst
// meldete der Server "Box OFFLINE", während das Dashboard sie mitten in
// einer Zustellung noch als online zeigt. Steht das Feld mehrfach im Push,
// gilt das letzte (wie die Anzeige im Dashboard, PHPs Array).
func OfflineAfter(box *BoxStatus, base int) int {
	if box == nil {
		return base
	}
	pending := ""
	for _, f := range box.Fields {
		if f.Name == "alarm_pending" {
			pending = f.Value
		}
	}
	if pending == "1" {
		return max(base, AlarmPendingOfflineAfter)
	}
	return base
}
