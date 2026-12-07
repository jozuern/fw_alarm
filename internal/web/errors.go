package web

import (
	"errors"
	"net/http"
	"strings"

	"fwalarm/internal/store"
)

// Antworten, wenn eine Änderung nicht gesichert wurde (Plan, "Texts this plan
// fixes"; PHP: LOCK_FAILED_MESSAGE in with_lock(), die Meldung bei
// unlesbarer Liste). Nur feste Sätze: Pfad, Ursache und Wortlaut des Fehlers
// stehen nie darin – die Antwort erreicht jeden Aufrufer, das Journal hat
// die Einzelheiten schon von der Ablage. Einzige Ausnahme: die verletzte
// Regel bei ErrInvalid in der JSON-Form (Positionen und ids).
const (
	sentenceStorage = "Fehler: Datenordner nicht beschreibbar (Rechte des Dienst-Benutzers fwalarm auf dem Server prüfen)."
	sentenceLate    = "Fehler: Speichern dauert zu lange – bitte den angezeigten Stand prüfen."
	// sentenceInvalid: eine verletzte Regel – mit ihr in Klammern nach
	// "abgelehnt" (nur in JSON, siehe StorageError).
	sentenceInvalid   = "Fehler: Änderung abgelehnt – nichts gespeichert. Fehler im Programm: journalctl -u fw-alarm ansehen."
	sentenceEmergency = "Fehler: Notbetrieb – die Empfängerliste ist nicht lesbar, Änderungen sind gerade nicht möglich. Ausweg: Sicherung zurückspielen (server/README.md)."
)

// StorageError beantwortet eine Anfrage, deren Änderung nicht gesichert
// wurde – jsonAPI: für dashboard_api.php als JSON, sonst als Text.
//
//   - store.ErrStorage: Status 500, code "storage", "Datenordner nicht
//     beschreibbar …" (wie PHP).
//   - store.ErrLate, store.ErrDropped: Status 500, code "storage",
//     "Speichern dauert zu lange …" – die Änderung kann bei ErrLate noch
//     gelten (Spec §7).
//   - store.ErrEmergency: wie PHP bei unlesbarer Empfängerliste – Status
//     200, ok=false mit dem Satz zum Notbetrieb, ohne code.
//   - store.ErrInvalid (eine verletzte Regel – ein Fehler im Programm, die
//     Ablage schreibt sie ins Journal): Status 500, code "invalid",
//     "Änderung abgelehnt (<Regel>) – nichts gespeichert …". Die Regel
//     nennt nur Positionen und ids und steht nur in der JSON-Form
//     (dashboard_api.php, angemeldet); als Text (auch der öffentliche
//     Kurzbefehl-Link) der Satz ohne sie.
//   - alles andere: nicht gesichert – wie ErrStorage.
//
// Als Text immer Status 500 mit dem Satz (Klartext kennt kein ok=false).
func StorageError(w http.ResponseWriter, err error, jsonAPI bool) {
	status, code, sentence := http.StatusInternalServerError, "storage", sentenceStorage
	switch {
	case errors.Is(err, store.ErrEmergency):
		status, code, sentence = http.StatusOK, "", sentenceEmergency
	case errors.Is(err, store.ErrLate), errors.Is(err, store.ErrDropped):
		sentence = sentenceLate
	case errors.Is(err, store.ErrInvalid):
		code, sentence = "invalid", sentenceInvalid
	}
	if !jsonAPI {
		Text(w, http.StatusInternalServerError, sentence)
		return
	}
	if rule, ok := store.InvalidRule(err); ok {
		sentence = strings.Replace(sentence, "abgelehnt", "abgelehnt ("+rule+")", 1)
	}
	if code == "" {
		JSON(w, status, Object{{"ok", false}, {"message", sentence}})
		return
	}
	JSON(w, status, Object{{"ok", false}, {"code", code}, {"message", sentence}})
}

// EmergencyError beantwortet eine im Notbetrieb abgelehnte Änderung für
// Aktionen, deren Ablehnungen immer einen code tragen (Passkeys,
// Passkey-Spec §5.5): wie StorageError bei store.ErrEmergency (Status 200,
// ok=false, der Satz zum Notbetrieb) plus code "emergency". Die übrigen
// Aktionen antworten weiter wie PHP ohne code.
func EmergencyError(w http.ResponseWriter) {
	JSON(w, http.StatusOK, Object{{"ok", false}, {"code", "emergency"}, {"message", sentenceEmergency}})
}
