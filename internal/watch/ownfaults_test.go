package watch

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fwalarm/internal/bark"
	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/notify"
	"fwalarm/internal/store"
)

// Meldungen über Störungen des Servers selbst (Spec §7, Aufgabe 23): alle
// über die Art nas_web, feste Texte; einmalige vorgemerkt, bis Bark sie
// annimmt, wiederkehrende sofort und dann alle 24 h, solange der Zustand
// dauert. Prüfstand wie in helpers_test.go: FaultFS, gestellte Uhr,
// Bark-Attrappe auf 127.0.0.1, erfundene Keys.

const (
	keyAnna = "annakey0001"
	keyBert = "bertkey0002"
)

// Die festen Texte (ASCII).
const (
	textRewindPrev = "Der Server ist auf der Vorfassung gestartet (state.prev.json) - state.json fehlte oder war nicht lesbar. " +
		"Die letzte Aenderung kann fehlen (z.B. Stumm/Laut, Empfaenger): bitte die Empfaenger pruefen. " +
		"Ein offener Befehl an die Box wurde ggf. abgebrochen."
	textRuntime = "runtime.json war nicht lesbar und liegt beiseite (runtime.corrupt-*.json), der Server hat leer angefangen. " +
		"Die Box gilt bis zu ihrem naechsten Status als nie gesehen; Merker der Meldungen und Sperren nach Fehlversuchen beginnen neu."
	textSessions = "sessions.json war nicht lesbar und liegt beiseite (sessions.corrupt-*.json): Alle muessen sich neu anmelden."
	textConfig   = "config.toml ist fehlerhaft - es gilt weiter die letzte gueltige Fassung. Alle Sitzungen wurden beendet. " +
		"Den Fehler nennt: fw-alarm check-config"
	emergencyHead = "Die Empfaengerliste ist nicht lesbar - der Server laeuft im Notbetrieb und speichert keine Aenderungen. "
	emergencyTail = " Ausweg: War es ein Lesefehler (Rechte, Platte), Rechte bzw. Platte reparieren und den Dienst neu starten; " +
		"sonst Sicherung zurueckspielen (server/README.md)."
)

// settle wartet, bis die sofortigen Versuche (OnStart, OnConfig, Queue)
// durch sind.
func settle(w *Watcher) { w.flights.Wait() }

// pendingIDs: die ids der vorgemerkten Meldungen.
func (b *bench) pendingIDs() []string {
	var ids []string
	for _, p := range b.c.Store.Runtime().Watch.Pending {
		ids = append(ids, p.ID)
	}
	return ids
}

// minuteAt stellt die Uhr auf t0+d und lässt den Minutentakt laufen.
func (b *bench) minuteAt(w *Watcher, d time.Duration) {
	b.t.Helper()
	if diff := t0.Add(d).Sub(b.clk.Now()); diff > 0 {
		b.clk.Advance(diff)
	}
	w.RunMinute(context.Background())
}

// emergencyBench: ein Server im Notbetrieb (state.json unlesbar, keine
// Vorfassung) mit dieser Not-Kopie ("" = keine) und dieser Not-Liste der
// Konfiguration. good: die Bytes einer lesbaren state.json (zum
// Zurückspielen).
func emergencyBench(t *testing.T, rescue string, cfgKeys []string) (b *bench, good []byte) {
	t.Helper()
	b = newBench(t)
	b.configure(func(c *config.Config) { c.BarkKeysAlarm = cfgKeys })
	b.closeStore()
	good, _ = b.fs.Get(filepath.Join(dir, "state.json"))
	b.fs.Put(filepath.Join(dir, "state.json"), []byte("{kaputt"))
	_ = b.fs.Remove(filepath.Join(dir, "state.prev.json"))
	if rescue != "" {
		b.fs.Put(filepath.Join(dir, "recipients.rescue.json"), []byte(rescue))
	}
	b.open()
	if !b.c.Store.Emergency() {
		t.Fatal("kein Notbetrieb")
	}
	return b, good
}

func rescueDoc(demoID int, notifyJSON string, entries ...string) string {
	doc := `{"schema":1,"written_at":1,"demo_key_id":` + itoa(demoID) + `,"recipients":[` + strings.Join(entries, ",") + `]`
	if notifyJSON != "" {
		doc += `,"notify":` + notifyJSON
	}
	return doc + "}"
}

func rescueEntry(id int, key, label string, mutedAgo time.Duration) string {
	muted, at := "false", "0"
	if mutedAgo > 0 {
		muted, at = "true", itoa(int(t0.Add(-mutedAgo).Unix()))
	}
	return `{"id":` + itoa(id) + `,"key":"` + key + `","label":"` + label + `","muted":` + muted + `,"muted_at":` + at + `}`
}

func itoa(n int) string { return strconv.Itoa(n) }

// withCfgOK: Der Core fragt diesen Schalter, ob die Konfiguration gültig ist.
func (b *bench) withCfgOK() *atomic.Bool {
	var ok atomic.Bool
	ok.Store(true)
	b.c.CfgOK = ok.Load
	return &ok
}

// one: genau eine Meldung seit mark, an den Status-Key, mit diesem Titel und
// Text (hinter dem Zeitstempel); liefert sie.
func (b *bench) one(mark int, title, body string) barkMsg {
	b.t.Helper()
	msgs := b.msgsSince(mark)
	if len(msgs) != 1 {
		b.t.Fatalf("%d Meldungen statt einer: %v", len(msgs), b.titles(mark))
	}
	m := msgs[0]
	if m.Key != statusKey || m.Fields["title"] != title {
		b.t.Errorf("an %s: %q, erwartet %q", m.Key, m.Fields["title"], title)
	}
	if got := text(b.t, m); got != body {
		b.t.Errorf("Text:\n%s\nerwartet:\n%s", got, body)
	}
	return m
}

// Jeder der fünf Anlässe: Titel, Text, Art nas_web (ihre Dringlichkeit gilt).
func TestOwnFaultMessages(t *testing.T) {
	onStart := func(name string, info store.StartInfo, title, body string) {
		t.Run(name, func(t *testing.T) {
			b, w, _ := newChecked(t)
			b.setNotify(notify.KindNasWeb, "level", "timeSensitive")
			mark := b.mark()
			w.OnStart(info)
			settle(w)
			m := b.one(mark, title, body)
			if m.Fields["level"] != "timeSensitive" {
				t.Errorf("level %q – nicht die Art nas_web?", m.Fields["level"])
			}
			if ids := b.pendingIDs(); len(ids) != 0 {
				t.Errorf("noch vorgemerkt: %v", ids)
			}
		})
	}
	onStart("Rücksprung", store.StartInfo{Rewound: true, RewindSource: model.RewindPrev},
		"Dashboard: Stand zurueckgesetzt", textRewindPrev)
	onStart("runtime.json verworfen", store.StartInfo{RuntimeDiscarded: true},
		"Dashboard: Laufzeitdaten verworfen", textRuntime)
	onStart("sessions.json verworfen", store.StartInfo{SessionsDiscarded: true},
		"Dashboard: Laufzeitdaten verworfen", textSessions)

	t.Run("Rücksprung: woraus gestartet wurde", func(t *testing.T) {
		for src, start := range map[model.RewindSource]string{
			model.RewindRestore: "Der Server ist auf einer zurueckgespielten Sicherung gestartet (fw-alarm state-bump). ",
			// Ältere Quelle (die Übernahme der PHP-Daten schrieb "import")
			// und jede unbekannte: nur der Rücksprung, nicht woher.
			"import": "Der Server ist auf einem zurueckgesetzten Stand gestartet (Nummern um 1000 angehoben). ",
			"anders": "Der Server ist auf einem zurueckgesetzten Stand gestartet (Nummern um 1000 angehoben). ",
		} {
			if got := rewindBody(src); !strings.HasPrefix(got, start) || !strings.HasSuffix(textRewindPrev, strings.TrimPrefix(got, start)) {
				t.Errorf("%s: %q", src, got)
			}
		}
	})

	t.Run("Konfiguration fehlerhaft", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.setNotify(notify.KindNasWeb, "level", "critical")
		ok := b.withCfgOK()
		ok.Store(false)
		mark := b.mark()
		w.OnConfig(false)
		settle(w)
		if m := b.one(mark, "Dashboard: Konfiguration fehlerhaft", textConfig); m.Fields["level"] != "critical" {
			t.Errorf("level %q", m.Fields["level"])
		}
	})

	// Notbetrieb: an wie viele und woher (alarmto.Now); die
	// Einstellungen der Meldungen kommen aus der Not-Kopie.
	emergency := []struct {
		name, rescue string
		cfgKeys      []string
		body         string
	}{
		{"Not-Kopie", rescueDoc(0, `{"types":{"nas_web":{"level":"critical"}}}`,
			rescueEntry(1, keyAnna, "Anna", 0), rescueEntry(2, keyBert, "Bert", time.Minute)), nil,
			"Ein Alarm vom Dashboard ginge jetzt an 2 Empfaenger aus der Not-Kopie (recipients.rescue.json), davon 1 stumm. " +
				"Die Box behaelt ihre gespeicherte Liste."},
		{"Not-Kopie im Demo-Modus", rescueDoc(2, `{"types":{"nas_web":{"level":"critical"}}}`,
			rescueEntry(1, keyAnna, "Anna", 0), rescueEntry(2, keyBert, "Bert Müller", 0)), nil,
			"Ein Alarm vom Dashboard ginge jetzt nur an den Demo-Empfaenger 'Bert Mueller' - in der Not-Kopie " +
				"(recipients.rescue.json) steht der Demo-Modus. Die Box behaelt ihre gespeicherte Liste: evtl. nur 'Bert Mueller', evtl. noch alle."},
		{"Not-Liste der Konfiguration", "", []string{keyAnna, keyBert, keyAnna},
			"Ein Alarm vom Dashboard ginge jetzt an 2 Empfaenger aus der Not-Liste der Konfiguration (bark_keys_alarm). " +
				"Die Box behaelt ihre gespeicherte Liste."},
		{"niemand", rescueDoc(0, "", rescueEntry(1, "kurz", "Anna", 0)), nil,
			"Ein Alarm vom Dashboard ginge jetzt an NIEMANDEN: keine brauchbare Not-Kopie, und die Not-Liste der Konfiguration " +
				"(bark_keys_alarm) ist leer. Die Box behaelt ihre gespeicherte Liste."},
	}
	for _, tc := range emergency {
		t.Run("Notbetrieb: "+tc.name, func(t *testing.T) {
			b, _ := emergencyBench(t, tc.rescue, tc.cfgKeys)
			w := New(b.c, t0)
			NewChecks().Register(w)
			mark := b.mark()
			w.OnStart(b.info)
			settle(w)
			if b.info.EmergencyCause == "" {
				t.Fatal("Notbetrieb ohne Ursache aus store.Open")
			}
			// Die Ursache aus store.Open steht hinter dem ersten Satz (ASCII).
			cause := "Ursache: " + bark.ASCII(strings.TrimSuffix(b.info.EmergencyCause, ".")) + ". "
			m := b.one(mark, "Dashboard NOTBETRIEB", emergencyHead+cause+tc.body+emergencyTail)
			wantLevel := "passive"
			if strings.Contains(tc.rescue, "critical") {
				wantLevel = "critical" // die Einstellung aus der Not-Kopie gilt
			}
			if m.Fields["level"] != wantLevel {
				t.Errorf("level %q, erwartet %q", m.Fields["level"], wantLevel)
			}
		})
	}
}

// Review Focus 3: Bark beim Start nicht erreichbar – die Meldung über den
// Rücksprung bleibt vorgemerkt, übersteht einen Neustart, geht beim ersten
// Versuch nach 15 min hinaus, genau einmal, mit dem Zeitpunkt des Ereignisses.
func TestPendingMessagesSurviveFailedSend(t *testing.T) {
	b, w, _ := newChecked(t)
	b.barkCode.Store(500)
	mark := b.mark()
	w.OnStart(store.StartInfo{Rewound: true, RewindSource: model.RewindPrev})
	settle(w)
	if len(b.msgsSince(mark)) == 0 {
		t.Fatal("kein Versuch beim Start")
	}
	if ids := b.pendingIDs(); !slices.Equal(ids, []string{"rewind"}) {
		t.Fatalf("vorgemerkt: %v", ids)
	}

	// Neustart nach 5 min; Bark geht wieder.
	b.barkCode.Store(0)
	b.restart(5 * time.Minute)
	if ids := b.pendingIDs(); !slices.Equal(ids, []string{"rewind"}) {
		t.Fatalf("nach dem Neustart vorgemerkt: %v", ids)
	}
	w = New(b.c, b.clk.Now())
	NewChecks().Register(w)
	mark = b.mark()
	w.OnStart(b.info)
	settle(w)
	b.minuteAt(w, 10*time.Minute)
	b.minuteAt(w, 14*time.Minute+59*time.Second)
	if got := b.msgsSince(mark); len(got) != 0 {
		t.Fatalf("vor Ablauf der 15 min versucht: %v", b.titles(mark))
	}
	b.minuteAt(w, 15*time.Minute)
	m := b.one(mark, "Dashboard: Stand zurueckgesetzt", textRewindPrev)
	if !strings.HasPrefix(m.Fields["body"], "[17.11.2026 11:00] ") {
		t.Errorf("Zeitstempel nicht der des Ereignisses: %q", m.Fields["body"])
	}
	if ids := b.pendingIDs(); len(ids) != 0 {
		t.Errorf("nach dem Versand noch vorgemerkt: %v", ids)
	}
	b.minuteAt(w, 16*time.Minute)
	if line := b.full(w); strings.Contains(line, "PENDING") {
		t.Errorf("Zeile: %q", line)
	}
	b.restart(time.Minute)
	w = New(b.c, b.clk.Now())
	NewChecks().Register(w)
	w.OnStart(b.info)
	settle(w)
	w.RunMinute(context.Background())
	if n := len(b.msgsSince(mark)); n != 1 {
		t.Errorf("%d Meldungen statt genau einer: %v", n, b.titles(mark))
	}
}

// Abgeschaltet: Die vorgemerkte Meldung bleibt vorgemerkt und geht nach dem
// Wiedereinschalten hinaus (Regel (4)) – ob die Art schon beim Vormerken aus
// ist oder erst danach (auch in der Sperrfrist); ohne Status-Key ebenso.
func TestPendingKeptWhileKindOff(t *testing.T) {
	queue := func(w *Watcher, id, title, body string) {
		w.Prepare(id, title, body)
		w.Kick()
		settle(w)
	}
	t.Run("schon aus", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.setNotify(notify.KindNasWeb, "enabled", "0")
		mark := b.mark()
		queue(w, "rewind", "Dashboard: Stand zurueckgesetzt", textRewindPrev)
		if len(b.msgsSince(mark)) != 0 || !slices.Equal(b.pendingIDs(), []string{"rewind"}) {
			t.Errorf("gesendet %v, vorgemerkt %v", b.titles(mark), b.pendingIDs())
		}
		b.minuteAt(w, 5*time.Minute)
		if len(b.msgsSince(mark)) != 0 || len(b.pendingIDs()) != 1 {
			t.Errorf("abgeschaltet im Minutentakt: gesendet %v, vorgemerkt %v", b.titles(mark), b.pendingIDs())
		}
		b.setNotify(notify.KindNasWeb, "enabled", "1")
		b.minuteAt(w, 6*time.Minute)
		if got := b.titles(mark); !slices.Equal(got, []string{"Dashboard: Stand zurueckgesetzt"}) || len(b.pendingIDs()) != 0 {
			t.Errorf("nach dem Wiedereinschalten: gesendet %v, vorgemerkt %v", got, b.pendingIDs())
		}
	})
	t.Run("nach einem Fehlschlag ausgeschaltet", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.barkCode.Store(500)
		queue(w, "rewind", "Dashboard: Stand zurueckgesetzt", textRewindPrev)
		if ids := b.pendingIDs(); len(ids) != 1 {
			t.Fatalf("vorgemerkt: %v", ids)
		}
		b.barkCode.Store(0)
		b.setNotify(notify.KindNasWeb, "enabled", "0")
		mark := b.mark()
		b.minuteAt(w, 5*time.Minute)
		if len(b.msgsSince(mark)) != 0 || len(b.pendingIDs()) != 1 {
			t.Errorf("abgeschaltet: gesendet %v, vorgemerkt %v", b.titles(mark), b.pendingIDs())
		}
		b.setNotify(notify.KindNasWeb, "enabled", "1")
		b.minuteAt(w, 20*time.Minute)
		if got := b.titles(mark); !slices.Equal(got, []string{"Dashboard: Stand zurueckgesetzt"}) || len(b.pendingIDs()) != 0 {
			t.Errorf("nach dem Wiedereinschalten: gesendet %v, vorgemerkt %v", got, b.pendingIDs())
		}
	})
	t.Run("dieselbe id zweimal: eine Meldung", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.barkCode.Store(500)
		queue(w, "rewind", "A", "eins")
		queue(w, "rewind", "B", "zwei")
		if ids := b.pendingIDs(); !slices.Equal(ids, []string{"rewind"}) {
			t.Errorf("vorgemerkt: %v", ids)
		}
	})
	t.Run("höchstens maxPending vorgemerkt, die ältesten fallen weg", func(t *testing.T) {
		b, w, _ := newChecked(t)
		b.setNotify(notify.KindNasWeb, "enabled", "0")
		for i := range maxPending + 2 {
			w.Prepare("id"+strconv.Itoa(i), "T", "x")
		}
		if ids := b.pendingIDs(); len(ids) != maxPending || ids[0] != "id2" {
			t.Errorf("vorgemerkt: %v", ids)
		}
	})
}

// Notbetrieb: sofort, dann alle 24 h; ein Fehlschlag frühestens nach 15 min
// erneut; ein Neustart im Notbetrieb innerhalb der 24 h sendet nichts;
// endet er, nichts mehr.
func TestEmergencyReminder24h(t *testing.T) {
	b, good := emergencyBench(t, rescueDoc(0, "", rescueEntry(1, keyAnna, "Anna", 0)), nil)
	w := New(b.c, t0)
	NewChecks().Register(w)
	mark := b.mark()
	w.OnStart(b.info)
	settle(w)
	if got := b.titles(mark); !slices.Equal(got, []string{"Dashboard NOTBETRIEB"}) {
		t.Fatalf("beim Start: %v", got)
	}
	b.minuteAt(w, time.Hour)
	if line := b.full(w); !strings.Contains(line, "EMERGENCY (bereits gemeldet)") {
		t.Errorf("Zeile: %q", line)
	}
	b.restart(time.Hour) // t0+2h, weiter im Notbetrieb
	w = New(b.c, b.clk.Now())
	NewChecks().Register(w)
	w.OnStart(b.info)
	settle(w)
	b.minuteAt(w, 23*time.Hour+59*time.Minute)
	if n := len(b.msgsSince(mark)); n != 1 {
		t.Fatalf("vor 24 h %d Meldungen: %v", n, b.titles(mark))
	}
	b.minuteAt(w, 24*time.Hour)
	if got := b.titles(mark); len(got) != 2 || got[1] != "Dashboard NOTBETRIEB" {
		t.Fatalf("nach 24 h: %v", got)
	}

	// Fehlschlag nach weiteren 24 h: frühestens 15 min später erneut.
	b.barkCode.Store(500)
	b.minuteAt(w, 48*time.Hour)
	tried := len(b.msgsSince(mark))
	if tried <= 2 {
		t.Fatal("kein Versuch nach 48 h")
	}
	b.barkCode.Store(0)
	b.minuteAt(w, 48*time.Hour+10*time.Minute)
	if len(b.msgsSince(mark)) != tried {
		t.Fatal("in der Sperrfrist versucht")
	}
	b.minuteAt(w, 48*time.Hour+15*time.Minute)
	if got := b.msgsSince(mark); len(got) != tried+1 || got[tried].Fields["title"] != "Dashboard NOTBETRIEB" {
		t.Fatalf("nach der Sperrfrist: %v", b.titles(mark))
	}

	// Sicherung zurückgespielt: kein Notbetrieb mehr – nichts mehr.
	b.closeStore()
	b.fs.Put(filepath.Join(dir, "state.json"), good)
	b.open()
	if b.c.Store.Emergency() {
		t.Fatal("noch im Notbetrieb")
	}
	w = New(b.c, b.clk.Now())
	NewChecks().Register(w)
	sent := len(b.msgsSince(mark))
	w.OnStart(b.info)
	settle(w)
	if at := b.c.Store.Runtime().Watch.EmergencyNotifiedAt; at != 0 {
		t.Errorf("Merker bleibt: %d", at)
	}
	b.minuteAt(w, 80*time.Hour)
	b.full(w)
	if n := len(b.msgsSince(mark)); n != sent {
		t.Errorf("nach dem Ende gesendet: %v", b.titles(mark))
	}
}

// Konfiguration fehlerhaft: sofort, dann alle 24 h, solange sie es bleibt;
// wieder gültig – nichts mehr, und ein neuer Fehler meldet sich sofort.
func TestConfigBrokenReminder24h(t *testing.T) {
	b, w, _ := newChecked(t)
	ok := b.withCfgOK()
	ok.Store(false)
	mark := b.mark()
	w.OnConfig(false)
	settle(w)
	b.minuteAt(w, time.Hour)
	b.minuteAt(w, 23*time.Hour+59*time.Minute)
	if got := b.titles(mark); !slices.Equal(got, []string{"Dashboard: Konfiguration fehlerhaft"}) {
		t.Fatalf("erster Tag: %v", got)
	}
	b.minuteAt(w, 24*time.Hour)
	if n := len(b.msgsSince(mark)); n != 2 {
		t.Fatalf("nach 24 h %d Meldungen", n)
	}

	// Wieder gültig, ohne dass OnConfig(true) kam (der Minutentakt sieht es).
	ok.Store(true)
	b.minuteAt(w, 30*time.Hour)
	b.minuteAt(w, 72*time.Hour)
	if n := len(b.msgsSince(mark)); n != 2 {
		t.Errorf("gültig, trotzdem %d Meldungen", n)
	}
	if at := b.c.Store.Runtime().Watch.ConfigBrokenNotifiedAt; at != 0 {
		t.Errorf("Merker bleibt: %d", at)
	}

	// Ein neuer Fehler: sofort; die gültige Fassung (OnConfig(true)) beendet ihn.
	ok.Store(false)
	w.OnConfig(false)
	settle(w)
	if n := len(b.msgsSince(mark)); n != 3 {
		t.Fatalf("neuer Fehler: %d Meldungen", n)
	}
	ok.Store(true)
	w.OnConfig(true)
	if at := b.c.Store.Runtime().Watch.ConfigBrokenNotifiedAt; at != 0 {
		t.Errorf("Merker nach OnConfig(true): %d", at)
	}
	b.minuteAt(w, 200*time.Hour)
	if n := len(b.msgsSince(mark)); n != 3 {
		t.Errorf("danach %d Meldungen", n)
	}
}

// Im Notbetrieb ist der Zustand leer (Liste unlesbar): Erinnerungen und
// Wochenbericht setzen aus – sonst meldete der Bericht "0 Empfaenger". Was
// sie sagen würden, trägt die Meldung "Dashboard NOTBETRIEB" (alle 24 h:
// Empfänger, Demo-Empfänger, Stumme).
func TestEmergencySkipsRemindersAndReport(t *testing.T) {
	// Dienstag, 11:00 in Berlin: Wochenbericht fällig (in der Not-Kopie an).
	b, _ := emergencyBench(t, rescueDoc(2, `{"types":{"weekly_report":{"enabled":"1","weekday":"2","hour":"8"},"demo_reminder":{"after_s":"3600"}}}`,
		rescueEntry(1, keyAnna, "Anna", time.Minute), rescueEntry(2, keyBert, "Bert", 0)), nil)
	// Gesetzte Merker der Erinnerungen und des Berichts bleiben, wie sie
	// sind (Durchsicht Aufgabe 23 (b)): Der Notbetrieb setzt sie weder
	// zurück noch auf jetzt.
	preset := model.Watch{
		DemoRemindedAt: t0.Add(-30 * time.Hour).Unix(), DemoRemindedFor: t0.Add(-50 * time.Hour).Unix(),
		MuteRemindedAt: t0.Add(-26 * time.Hour).Unix(), PermanentMuteRemindedAt: t0.Add(-8 * 24 * time.Hour).Unix(),
		WeeklyReportAt: t0.Add(-8 * 24 * time.Hour).Unix(),
	}
	b.runtime(func(d *model.Runtime) {
		d.Watch.DemoRemindedAt, d.Watch.DemoRemindedFor = preset.DemoRemindedAt, preset.DemoRemindedFor
		d.Watch.MuteRemindedAt, d.Watch.PermanentMuteRemindedAt = preset.MuteRemindedAt, preset.PermanentMuteRemindedAt
		d.Watch.WeeklyReportAt = preset.WeeklyReportAt
	})
	w := New(b.c, t0)
	NewChecks().Register(w)
	mark := b.mark()
	line := b.full(w)
	got := b.c.Store.Runtime().Watch
	for name, pair := range map[string][2]int64{
		"demo_reminded_at":           {got.DemoRemindedAt, preset.DemoRemindedAt},
		"demo_reminded_for":          {got.DemoRemindedFor, preset.DemoRemindedFor},
		"mute_reminded_at":           {got.MuteRemindedAt, preset.MuteRemindedAt},
		"permanent_mute_reminded_at": {got.PermanentMuteRemindedAt, preset.PermanentMuteRemindedAt},
		"weekly_report_at":           {got.WeeklyReportAt, preset.WeeklyReportAt},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s nach dem Lauf %d, vorher %d", name, pair[0], pair[1])
		}
	}
	for _, tok := range []string{"WEEKLY", "DEMO", "MUTE"} {
		if strings.Contains(line, tok) {
			t.Errorf("Zeile mit %s: %q", tok, line)
		}
	}
	if got := b.titles(mark); !slices.Equal(got, []string{"Dashboard NOTBETRIEB"}) {
		t.Errorf("Meldungen: %v", got)
	}
	if !strings.Contains(line, "EMERGENCY_NOTIFIED") {
		t.Errorf("Zeile: %q", line)
	}
}

// Durchsicht Aufgabe 23 (a): Eine wiederkehrende Meldung, die fällig war,
// als die Art abgeschaltet war (oder kein Status-Key eingetragen), wird
// gleich nach dem Wiedereinschalten nachgeholt – wie Regel (4) der
// Meldungen an den Admin – und wartet nicht bis zu 24 h. Abgeschaltet setzt
// deshalb keinen Merker.
func TestRepeatingCaughtUpAfterReenable(t *testing.T) {
	t.Run("Konfiguration fehlerhaft, Art aus, dann an", func(t *testing.T) {
		b, w, _ := newChecked(t)
		ok := b.withCfgOK()
		ok.Store(false)
		b.setNotify(notify.KindNasWeb, "enabled", "0")
		mark := b.mark()
		w.OnConfig(false)
		settle(w)
		b.minuteAt(w, time.Minute)
		if got := b.titles(mark); len(got) != 0 {
			t.Fatalf("abgeschaltet gesendet: %v", got)
		}
		if at := b.c.Store.Runtime().Watch.ConfigBrokenNotifiedAt; at != 0 {
			t.Errorf("Merker gesetzt, obwohl nichts gesendet: %d", at)
		}
		if line := b.full(w); !strings.Contains(line, "OHNE_PUSH") || !strings.Contains(line, notify.KindNasWeb) {
			t.Errorf("Zeile nennt nas_web nicht unter OHNE_PUSH: %q", line)
		}
		b.setNotify(notify.KindNasWeb, "enabled", "1")
		b.minuteAt(w, 2*time.Minute)
		if got := b.titles(mark); !slices.Equal(got, []string{"Dashboard: Konfiguration fehlerhaft"}) {
			t.Fatalf("nach dem Einschalten: %v", got)
		}
		b.minuteAt(w, 3*time.Minute)
		if n := len(b.msgsSince(mark)); n != 1 {
			t.Errorf("danach %d Meldungen statt einer", n)
		}
	})
	t.Run("Notbetrieb ohne Status-Key, dann mit", func(t *testing.T) {
		b, _ := emergencyBench(t, rescueDoc(0, "", rescueEntry(1, keyAnna, "Anna", 0)), nil)
		b.configure(func(c *config.Config) { c.BarkKeyStatus = "" })
		w := New(b.c, t0)
		NewChecks().Register(w)
		mark := b.mark()
		w.OnStart(b.info)
		settle(w)
		b.minuteAt(w, time.Minute)
		if got := b.titles(mark); len(got) != 0 {
			t.Fatalf("ohne Status-Key gesendet: %v", got)
		}
		if at := b.c.Store.Runtime().Watch.EmergencyNotifiedAt; at != 0 {
			t.Errorf("Merker gesetzt, obwohl nichts gesendet: %d", at)
		}
		b.configure(func(c *config.Config) { c.BarkKeyStatus = statusKey })
		b.minuteAt(w, 2*time.Minute)
		if got := b.titles(mark); !slices.Equal(got, []string{"Dashboard NOTBETRIEB"}) {
			t.Fatalf("mit Status-Key: %v", got)
		}
		b.minuteAt(w, 3*time.Minute)
		if n := len(b.msgsSince(mark)); n != 1 {
			t.Errorf("danach %d Meldungen statt einer", n)
		}
	})
}

// Neuanfang mit leerem Datenordner: einmal "Dashboard: mit leerem
// Datenordner gestartet" an den Admin (vorgemerkt, bis Bark annimmt); ein
// normaler Start sagt nichts.
func TestFreshStartNotice(t *testing.T) {
	b, w, _ := newChecked(t)
	mark := b.mark()
	w.OnStart(store.StartInfo{Mode: store.StartNormal})
	settle(w)
	if got := b.titles(mark); len(got) != 0 {
		t.Errorf("normaler Start: %v", got)
	}
	w.OnStart(store.StartInfo{Mode: store.StartFresh})
	settle(w)
	if got := b.titles(mark); !slices.Equal(got, []string{titleFresh}) || len(b.pendingIDs()) != 0 {
		t.Errorf("Neuanfang: gesendet %v, vorgemerkt %v", got, b.pendingIDs())
	}
}

// Lesefehler beim Start (runtime.json, sessions.json) und eine fehlende
// Sperre server.lock bei beschreibbarem Ordner: je eine einmalige Meldung
// mit eigenem Text; ohne beschreibbaren Ordner keine über die Sperre.
func TestUnreadableAndLockNotices(t *testing.T) {
	b, w, _ := newChecked(t)
	mark := b.mark()
	w.OnStart(store.StartInfo{Mode: store.StartNormal, LockUnavailable: true})
	settle(w)
	if got := b.titles(mark); len(got) != 0 {
		t.Errorf("Ordner nicht beschreibbar: %v", got)
	}
	w.OnStart(store.StartInfo{Mode: store.StartNormal, RuntimeUnreadable: true, SessionsUnreadable: true,
		LockUnavailable: true, LockDirWritable: true})
	settle(w)
	got := b.titles(mark)
	if !slices.Equal(got, []string{titleUnreadable, titleLock, titleUnreadable}) && !slices.Equal(got, []string{titleUnreadable, titleUnreadable, titleLock}) {
		t.Errorf("gesendet: %v", got)
	}
	for _, m := range b.msgsSince(mark) {
		body := m.Fields["body"]
		if m.Fields["title"] == titleUnreadable && !strings.Contains(body, ".unreadable-*.json") {
			t.Errorf("Lesefehler ohne den Namen der beiseitegelegten Datei: %s", body)
		}
		if strings.Contains(body, ".corrupt-") {
			t.Errorf("Lesefehler als kaputt beschrieben: %s", body)
		}
	}
	if len(b.pendingIDs()) != 0 {
		t.Errorf("vorgemerkt: %v", b.pendingIDs())
	}
}
