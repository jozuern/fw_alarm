package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fwalarm/internal/clock"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/store/storetest"
)

// Jeder Fehlerwert der Ablage: der feste Satz, Status, JSON- und Textform –
// und nie ein Pfad oder sonst etwas aus dem Fehler selbst.
func TestStorageError(t *testing.T) {
	const (
		storageSentence   = "Fehler: Datenordner nicht beschreibbar (Rechte des Dienst-Benutzers fwalarm auf dem Server prüfen)."
		lateSentence      = "Fehler: Speichern dauert zu lange – bitte den angezeigten Stand prüfen."
		invalidSentence   = "Fehler: Änderung abgelehnt – nichts gespeichert. Fehler im Programm: journalctl -u fw-alarm ansehen."
		emergencySentence = "Fehler: Notbetrieb – die Empfängerliste ist nicht lesbar, Änderungen sind gerade nicht möglich. Ausweg: Sicherung zurückspielen (server/README.md)."
	)
	// Wie der Fehler aus der Ablage kommen kann: verpackt, mit Pfad.
	wrap := func(err error) error {
		return fmt.Errorf("sichern: open /var/lib/fw-alarm/state.json.tmp: permission denied: %w", err)
	}
	cases := []struct {
		name     string
		err      error
		status   int // JSON-Form
		code     string
		sentence string
	}{
		{"ErrStorage", store.ErrStorage, 500, "storage", storageSentence},
		{"ErrLate", store.ErrLate, 500, "storage", lateSentence},
		{"ErrDropped", store.ErrDropped, 500, "storage", lateSentence},
		// Wie PHP bei unlesbarer Liste: ok=false mit dem Satz, ohne code.
		{"ErrEmergency", store.ErrEmergency, 200, "", emergencySentence},
		// Eine verletzte Regel (ein Fehler im Programm): eigener Satz statt
		// "Datenordner nicht beschreibbar" (ohne Regel, wenn keine dabei ist).
		{"ErrInvalid", store.ErrInvalid, 500, "invalid", invalidSentence},
		{"unbekannt", errors.New("irgendwas in /var/lib/fw-alarm"), 500, "storage", storageSentence},
	}
	for _, tc := range cases {
		for _, err := range []error{tc.err, wrap(tc.err)} {
			rec := httptest.NewRecorder()
			StorageError(rec, err, true)
			if rec.Code != tc.status || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
				t.Errorf("%s (JSON): %d %q", tc.name, rec.Code, rec.Header().Get("Content-Type"))
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s: %v %q", tc.name, err, rec.Body.String())
			}
			want := map[string]any{"ok": false, "message": tc.sentence}
			order := `{"ok":false,"message":`
			if tc.code != "" {
				want["code"] = tc.code
				order = `{"ok":false,"code":"` + tc.code + `","message":`
			}
			if fmt.Sprint(body) != fmt.Sprint(want) || !strings.HasPrefix(rec.Body.String(), order) {
				t.Errorf("%s (JSON): %s", tc.name, rec.Body.String())
			}

			rec = httptest.NewRecorder()
			StorageError(rec, err, false)
			if rec.Code != 500 || rec.Body.String() != tc.sentence || rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
				t.Errorf("%s (Text): %d %q %q", tc.name, rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
			}
		}
		for _, form := range []bool{true, false} {
			rec := httptest.NewRecorder()
			StorageError(rec, wrap(tc.err), form)
			if b := rec.Body.String(); strings.Contains(b, "/var/lib") || strings.Contains(b, "state.json") ||
				strings.Contains(b, "permission") {
				t.Errorf("%s: Einzelheiten des Fehlers in der Antwort: %q", tc.name, b)
			}
		}
	}
}

// Die verletzte Regel steht in der JSON-Antwort (nur angemeldete Aufrufer
// von dashboard_api.php); als Text (der öffentliche Kurzbefehl-Link) bleibt
// es beim festen Satz.
func TestStorageErrorInvalidRule(t *testing.T) {
	s, _, err := store.Open(filepath.FromSlash("/daten"), storetest.New(), clock.NewFake(time.Unix(1794909600, 0)), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	add := func(d *model.State) error {
		d.Recipients = append(d.Recipients, model.Recipient{ID: d.AllocateID(), Key: "testkey-anna-01", Label: "Anna", MuteToken: "tokAnna0001"})
		return nil
	}
	if err := s.Update(ctx, add); err != nil {
		t.Fatal(err)
	}
	err = s.Update(ctx, func(d *model.State) error {
		d.Recipients = append(d.Recipients, d.Recipients[0])
		d.Recipients[1].ID = d.AllocateID()
		return nil
	})
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("Update: %v", err)
	}
	rec := httptest.NewRecorder()
	StorageError(rec, fmt.Errorf("verpackt in /var/lib: %w", err), true)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body) // ein Fehler zeigt sich am Vergleich
	want := map[string]any{"ok": false, "code": "invalid",
		"message": "Fehler: Änderung abgelehnt (Empfänger 2 (id 2): Bark-Key doppelt) – nichts gespeichert. Fehler im Programm: journalctl -u fw-alarm ansehen."}
	if rec.Code != 500 || fmt.Sprint(body) != fmt.Sprint(want) {
		t.Errorf("JSON: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	StorageError(rec, err, false)
	if rec.Code != 500 || rec.Body.String() != "Fehler: Änderung abgelehnt – nichts gespeichert. Fehler im Programm: journalctl -u fw-alarm ansehen." {
		t.Errorf("Text: %d %q", rec.Code, rec.Body.String())
	}
}
