package dashapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fwalarm/internal/alarmto"
	"fwalarm/internal/bark"
	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/store/storetest"
	"fwalarm/internal/textde"
)

// Alarm an alle, Entwarnung und Test-Push direkt an Bark (PHP:
// run_nas_broadcast, bark_broadcast, bark_send_test). Bark ist immer die
// Attrappe des Prüfstands auf 127.0.0.1, die Keys sind erfunden.

const (
	alarmText = "Manuelle Alarmierung ueber das Dashboard!"
	clearText = "Der letzte Alarm war ein FEHLALARM - kein Einsatz."
	lateText  = " (verspaetet zugestellt)"
	resendNo  = "Keiner der ausgewählten Empfänger steht (noch) in der aktuellen Empfängerliste – es wurde NICHTS gesendet."
	notKey    = "notkey00001" // Not-Liste der Konfiguration
)

var berlin = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		panic(err)
	}
	return loc
}()

// alarmDefaults: die Werte der Konfiguration ab Werk, die ein Versand liest.
func alarmDefaults(c *config.Config) {
	c.BarkAlarmTitle, c.BarkAlarmBody, c.BarkAlarmSound = "FEUERWEHR-ALARM", alarmText, "alarm_fw"
	c.BarkAlarmVolume, c.BarkAlarmCall, c.BarkMaxTries = 10, true, 3
	c.BarkFalseAlarmSound, c.BarkFalseAlarmVolume = "glass", 10
	c.MuteMaxSeconds = 43200
	c.BarkKeysAlarm = []string{notKey}
}

// alarmBench: der Prüfstand mit diesen Werten; die Ablage mit der echten Uhr
// (LogAndWait wartet auf ihr höchstens 300 ms).
func alarmBench(t *testing.T, f *storetest.FaultFS) *bench {
	t.Helper()
	b := newBenchWith(t, f, clock.Real())
	b.setCfg(alarmDefaults)
	return b
}

// onBark setzt den Haken der Attrappe (unter ihrer Sperre).
func (b *bench) onBark(fn func(r barkReq)) {
	b.barkMu.Lock()
	defer b.barkMu.Unlock()
	b.barkHook = fn
}

// sent: die bisherigen Anfragen an Bark (ohne sie zu vergessen).
func (b *bench) sent() []barkReq {
	b.barkMu.Lock()
	defer b.barkMu.Unlock()
	return slices.Clone(b.barkReqs)
}

// to: die Anfragen an diesen Key.
func to(reqs []barkReq, key string) []url.Values {
	var out []url.Values
	for _, r := range reqs {
		if r.Key == key {
			out = append(out, r.Fields)
		}
	}
	return out
}

// keysOf: die Keys der Anfragen, sortiert, jeder einmal.
func keysOf(reqs []barkReq) []string {
	var out []string
	for _, r := range reqs {
		if !slices.Contains(out, r.Key) {
			out = append(out, r.Key)
		}
	}
	slices.Sort(out)
	return out
}

// answer: Status und gelesene Antwort einer Aktion.
type answer struct {
	code int
	raw  string
	m    map[string]any
}

func (a answer) str(k string) string { s, _ := a.m[k].(string); return s }

// call: ein POST an dashboard_api.php (Paare Name, Wert) – ohne t.Fatal,
// also auch aus einer Goroutine.
func (p person) call(kv ...string) answer {
	form := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}
	rec := p.b.serve(req("POST", "", form, p.cookie, [2]string{"X-CSRF-Token", p.csrf}))
	a := answer{code: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &a.m) // ein Test, der m braucht, sieht das leere Ergebnis
	return a
}

// fieldsText: Felder einer Anfrage sortiert als Text, ohne body.
func fieldsText(v url.Values) string {
	var out []string
	for k := range v {
		if k != "body" {
			out = append(out, k+"="+v.Get(k))
		}
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

const (
	loudAlarm = "call=1 level=critical sound=alarm_fw title=FEUERWEHR-ALARM volume=10"
	loudClear = "level=critical sound=glass title=ENTWARNUNG - Fehlalarm volume=10"
)

// stampAt: der Zeitstempel im Bark-Text für t (Zeitzone der Konfiguration).
func stampAt(t time.Time) string { return textde.Stamp(t, berlin) }

// historyOnDisk: der Verlauf, wie er in der Dateischicht steht.
func historyOnDisk(f *storetest.FaultFS) []byte {
	data, _ := f.Get(filepath.Join(benchDir, "history.jsonl"))
	return data
}

// Prüfung und Versand sehen DIESELBE Momentaufnahme: Ein demo_set, das
// zwischen der Prüfung des bestätigten Modus und dem Versand landet (hier:
// während "gestartet" auf eine hängende Platte wartet), ändert nicht, wer
// den Alarm bekommt.
func TestSnapshotUsedForCheckAndSend(t *testing.T) {
	f := storetest.New()
	b := alarmBench(t, f)
	b.seed(3, anna, bert)
	b.quiet()
	admin := b.admin()
	release := f.Hang(filepath.Join(benchDir, "history.jsonl"))
	t.Cleanup(release)

	done := make(chan answer, 1)
	go func() { done <- admin.call("action", "alarm", "expect_demo", "0") }()
	time.Sleep(100 * time.Millisecond) // die Prüfung ist durch, "gestartet" wartet
	b.update(func(d *model.State) {
		d.Demo = model.Demo{Enabled: true, KeyID: 1, Key: anna.Key, Label: "Anna", ChangedAt: t0.Unix(), By: "admin"}
		d.Bump(0)
	})
	a := <-done
	release()
	if a.code != 200 || a.m["ok"] != true || a.m["demo"] != false || a.str("message") != "2/2 Empfänger erreicht." {
		t.Fatalf("Antwort: %d %s", a.code, a.raw)
	}
	if got := keysOf(b.sent()); !slices.Equal(got, []string{anna.Key, bert.Key}) {
		t.Errorf("gesendet an %v, erwartet beide (LIVE bestätigt)", got)
	}
	if !b.c.Store.State().DemoEnabled() {
		t.Fatal("der Wechsel auf Demo galt nicht – der Test prüft nichts")
	}
	// Danach gilt der neue Modus: als LIVE bestätigt → 409, nichts gesendet.
	b.barkTake()
	if a := admin.call("action", "alarm", "expect_demo", "0"); a.code != 409 || a.str("code") != "mode_changed" {
		t.Errorf("nach dem Wechsel: %d %s", a.code, a.raw)
	}
	if got := b.barkTake(); len(got) != 0 {
		t.Errorf("409 sendete %d", len(got))
	}
}

// Lässt sich gar nichts sichern (jedes Schreiben scheitert), gehen Alarm,
// Entwarnung und Test-Push trotzdem hinaus und werden beantwortet; die
// Zeilen im Verlauf fehlen dann einfach, ebenso die Rückschaltung einer
// überfälligen Stummschaltung (also auch keine Info "wieder laut").
func TestBroadcastWhenNothingSaves(t *testing.T) {
	f := storetest.New()
	b := alarmBench(t, f)
	stale := anna
	stale.Muted, stale.MutedAt = true, t0.Unix()-43300
	b.seed(3, stale, bert)
	b.quiet()
	admin := b.admin()
	f.ReadOnly(errors.New("Platte kaputt"))
	t.Cleanup(f.Heal) // vor dem Schließen der Ablage

	for _, tc := range []struct{ action, message, fields string }{
		{"alarm", "2/2 Empfänger erreicht.", loudAlarm},
		{"false_alarm", "Entwarnung an 2/2 Empfänger zugestellt.", loudClear},
	} {
		began := time.Now()
		a := admin.call("action", tc.action, "expect_demo", "0")
		if took := time.Since(began); took > 4*time.Second {
			t.Errorf("%s: Antwort nach %v", tc.action, took)
		}
		if a.code != 200 || a.m["ok"] != true || a.str("message") != tc.message {
			t.Errorf("%s: %d %s", tc.action, a.code, a.raw)
		}
		got := b.barkTake()
		for _, k := range []string{anna.Key, bert.Key} {
			if r := to(got, k); len(r) != 1 || fieldsText(r[0]) != tc.fields {
				t.Errorf("%s an %s: %v", tc.action, k, r)
			}
		}
	}
	if a := admin.call("action", "keys_test", "id", "2"); a.code != 200 || a.m["ok"] != true {
		t.Errorf("keys_test: %d %s", a.code, a.raw)
	}
	if got := b.barkTake(); len(got) != 1 || got[0].Key != bert.Key {
		t.Errorf("keys_test: %v", got)
	}
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if got := b.barkTake(); len(got) != 0 {
		t.Errorf("ohne gesicherte Rückschaltung keine Info: %v", got)
	}
	if !b.c.Store.State().Find(1).Muted {
		t.Error("die Rückschaltung galt, obwohl nichts gesichert wurde")
	}
	disk := historyOnDisk(f)
	for _, ev := range []string{"nas_alarm", "false_alarm", "key_test"} {
		if bytes.Contains(disk, []byte(`"event":"`+ev)) {
			t.Errorf("%s steht auf der Platte, obwohl nichts gesichert werden kann", ev)
		}
	}
}

// "Gestartet" steht auf der Platte, bevor die erste Anfrage an Bark geht; mit
// hängender Platte geht sie nach etwa 300 ms trotzdem.
func TestStartedOnDiskBeforeFirstSend(t *testing.T) {
	f := storetest.New()
	b := alarmBench(t, f)
	b.seed(3, anna)
	b.quiet()
	admin := b.admin()

	var mu sync.Mutex
	var first time.Time
	onDisk := 0 // 1 = "gestartet" stand bei der ersten Anfrage da, 2 = nicht
	b.onBark(func(barkReq) {
		mu.Lock()
		defer mu.Unlock()
		if onDisk == 0 {
			first = time.Now()
			onDisk = 2
			if bytes.Contains(historyOnDisk(f), []byte(`"event":"nas_alarm_started"`)) {
				onDisk = 1
			}
		}
	})
	if a := admin.call("action", "alarm", "expect_demo", "0"); a.m["ok"] != true {
		t.Fatalf("Alarm: %s", a.raw)
	}
	if onDisk != 1 {
		t.Fatalf("bei der ersten Anfrage an Bark stand nas_alarm_started nicht auf der Platte (%d)", onDisk)
	}

	// Hängende Platte: höchstens 300 ms gewartet, dann geht der Alarm.
	b.quiet()
	release := f.Hang(filepath.Join(benchDir, "history.jsonl"))
	t.Cleanup(release)
	mu.Lock()
	onDisk = 0
	mu.Unlock()
	began := time.Now()
	a := admin.call("action", "false_alarm", "expect_demo", "0")
	release()
	mu.Lock()
	waited := first.Sub(began)
	mu.Unlock()
	if a.m["ok"] != true {
		t.Fatalf("Entwarnung: %s", a.raw)
	}
	if waited < 280*time.Millisecond || waited > 2*time.Second {
		t.Errorf("erste Anfrage nach %v, erwartet etwa 300 ms", waited)
	}
	b.quiet()
	if !bytes.Contains(historyOnDisk(f), []byte(`"event":"false_alarm_started"`)) {
		t.Error("nach dem Lösen der Platte steht false_alarm_started nicht im Verlauf")
	}
}

// Trennt der Browser die Verbindung, nachdem der erste Empfänger angenommen
// hat, wird der zweite (der 1 s braucht) trotzdem versorgt, und das Ergebnis
// steht im Verlauf.
func TestBroadcastSurvivesClientDisconnect(t *testing.T) {
	b := alarmBench(t, storetest.New())
	b.seed(3, anna, bert)
	admin := b.admin()
	b.onBark(func(r barkReq) {
		if r.Key == bert.Key {
			time.Sleep(time.Second)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	form := url.Values{"action": {"alarm"}, "expect_demo": {"0"}}
	r := req("POST", "", form, admin.cookie, [2]string{"X-CSRF-Token", admin.csrf}).WithContext(ctx)
	done := make(chan string, 1)
	go func() { done <- b.serve(r).Body.String() }()
	deadline := time.Now().Add(5 * time.Second)
	for len(to(b.sent(), anna.Key)) == 0 || len(to(b.sent(), bert.Key)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("Anfragen kommen nicht an")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // Anna hat angenommen, Bert lässt auf sich warten
	cancel()
	body := <-done
	if !strings.Contains(body, `"ok":true`) {
		t.Errorf("Antwort: %s", body)
	}
	got := b.sent()
	if len(to(got, anna.Key)) != 1 || len(to(got, bert.Key)) != 1 {
		t.Errorf("Anfragen: %v", got)
	}
	ev := b.events(model.EvNasAlarm)
	if len(ev) != 1 || !ev[0].Bool("ok") || ev[0].Str("message") != "2/2 Empfänger erreicht." {
		t.Fatalf("Ergebnis im Verlauf: %v", ev)
	}
}

// Eine Nachsendung (only_ids) kann die Liste nur verkleinern: im Demo-Modus
// bleibt es beim Test-Empfänger, unbekannte und gelöschte Nummern fallen
// weg, eine leere Schnittmenge sendet nichts – auch nicht an die Not-Liste;
// eine unbrauchbare Auswahl (auch als Liste) wird mit 400 abgelehnt.
func TestOnlyIDsNeverWidens(t *testing.T) {
	b := alarmBench(t, storetest.New())
	b.seed(3, anna, bert, cara)
	b.update(func(d *model.State) {
		d.Demo = model.Demo{Enabled: true, KeyID: 1, Key: anna.Key, Label: "Anna", ChangedAt: t0.Unix(), By: "admin"}
	})
	admin := b.admin()
	for _, action := range []string{"alarm", "false_alarm"} {
		a := admin.call("action", action, "expect_demo", "1", "only_ids", "2,3")
		if a.code != 200 || a.m["ok"] != false || a.str("message") != resendNo || a.m["demo"] != true ||
			!strings.Contains(a.raw, `"results":[]`) {
			t.Errorf("%s, Demo, andere Nummern: %d %s", action, a.code, a.raw)
		}
		if got := b.barkTake(); len(got) != 0 {
			t.Errorf("%s: %d Anfragen", action, len(got))
		}
		a = admin.call("action", action, "expect_demo", "1", "only_ids", "3,1")
		if got := keysOf(b.barkTake()); a.m["ok"] != true || !slices.Equal(got, []string{anna.Key}) {
			t.Errorf("%s, Demo, mit dem Test-Empfänger: %v %s", action, got, a.raw)
		}
	}
	// Unbrauchbare Auswahl: 400, nichts gesendet, nichts im Verlauf.
	b.update(func(d *model.State) { d.Demo = model.Demo{} })
	before := len(b.events(model.EvNasAlarmStarted))
	for _, bad := range []string{"", " ", "abc", "1,,x", "1,", "0", "-1", "1.5", "1;2", "01", "1234567890",
		"1,2,3,4,5,6,7,8,9,10,11"} {
		a := admin.call("action", "alarm", "expect_demo", "0", "only_ids", bad)
		if a.code != 400 || a.str("message") != "Ungültige Empfänger-Auswahl für die Nachsendung – es wurde NICHTS gesendet." {
			t.Errorf("only_ids=%q: %d %s", bad, a.code, a.raw)
		}
	}
	// Als Liste geschickt (PHP: gesetzt, aber kein Text) – nie ersatzweise an alle.
	if a := admin.call("action", "alarm", "expect_demo", "0", "only_ids[]", "1"); a.code != 400 {
		t.Errorf("only_ids als Liste: %d %s", a.code, a.raw)
	}
	if got := b.barkTake(); len(got) != 0 {
		t.Errorf("unbrauchbare Auswahl sendete %d", len(got))
	}
	if n := len(b.events(model.EvNasAlarmStarted)); n != before {
		t.Errorf("unbrauchbare Auswahl im Verlauf (%d → %d)", before, n)
	}
	// Doppelte Nummern zählen einmal; Leerraum um eine Nummer zählt nicht.
	if a := admin.call("action", "alarm", "expect_demo", "0", "only_ids", " 2 ,2, 999"); a.m["ok"] != true {
		t.Errorf("2,2,999: %s", a.raw)
	} else if got := b.barkTake(); len(got) != 1 || got[0].Key != bert.Key {
		t.Errorf("2,2,999: %v", got)
	}
	// Leere Liste: eine Nachsendung geht nicht an die Not-Liste.
	b.seed(4)
	if a := admin.call("action", "alarm", "expect_demo", "0", "only_ids", "1"); a.m["ok"] != false || a.str("message") != resendNo {
		t.Errorf("leere Liste: %s", a.raw)
	}
	if got := b.barkTake(); len(got) != 0 {
		t.Errorf("leere Liste: %v", got)
	}
}

// callRaw: ein POST an dashboard_api.php mit genau diesem urlencoded-Rumpf
// (Reihenfolge und doppelte Namen wie geschrieben).
func (p person) callRaw(body string) answer {
	r := req("POST", "", url.Values{}, p.cookie, [2]string{"X-CSRF-Token", p.csrf})
	r.Body = io.NopCloser(strings.NewReader(body))
	r.ContentLength = int64(len(body))
	rec := p.b.serve(r)
	a := answer{code: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &a.m)
	return a
}

// Feldnamen wie PHP (Aufgabe 20b): only.ids, " only_ids" und only[ids kommen
// in PHP als only_ids an und schränken die Nachsendung ein; beim selben
// Namen gilt das letzte Auftreten – eine Liste danach ist "vorhanden, aber
// kein Text" (only_ids → 400, expect_demo → 409), ein Text danach gilt.
// Ermittelt mit dashboard_api.php (FW_BACKEND=php, alarm-send.test.mjs).
func TestFieldNamesLikePHP(t *testing.T) {
	b := alarmBench(t, storetest.New())
	b.seed(3, anna, bert, cara)
	admin := b.admin()
	all := []string{anna.Key, bert.Key, cara.Key}
	slices.Sort(all)
	for _, tc := range []struct {
		body string
		code int
		to   []string
	}{
		{"action=alarm&expect_demo=0&only.ids=2", 200, []string{bert.Key}},
		{"action=alarm&expect_demo=0&+only_ids=2", 200, []string{bert.Key}},
		{"action=false_alarm&expect_demo=0&only%20ids=2", 200, []string{bert.Key}},
		{"action=alarm&expect_demo=0&only[ids=2", 200, []string{bert.Key}},
		{"action=alarm&expect_demo=0&only_ids[]=1&only_ids=2", 200, []string{bert.Key}},
		{"action=alarm&expect_demo=0&only_ids=2&only_ids[]=1", 400, nil},
		{"action=false_alarm&expect_demo=0&only.ids=2&only_ids[]=1", 400, nil},
		{"action=alarm&expect_demo=0&expect_demo[]=x", 409, nil},
		{"action=false_alarm&expect_demo=0&expect.demo[]=x", 409, nil},
		{"action=alarm&expect.demo=0", 200, all},
	} {
		a := admin.callRaw(tc.body)
		got := keysOf(b.barkTake())
		if a.code != tc.code || !slices.Equal(got, tc.to) {
			t.Errorf("%s: %d an %v, erwartet %d an %v (%s)", tc.body, a.code, got, tc.code, tc.to, a.raw)
		}
		switch tc.code {
		case 400:
			if a.str("message") != msgBadOnlyIDs {
				t.Errorf("%s: %s", tc.body, a.raw)
			}
		case 409:
			if a.str("code") != "mode_changed" || a.str("message") != msgModeStale {
				t.Errorf("%s: %s", tc.body, a.raw)
			}
		}
	}
}

// Der Zeitstempel einer Nachsendung (PHP: resend_stamped_body): orig_at bis
// 24 h alt (nicht in der Zukunft), sonst der jüngste *_started desselben
// Versands ohne resend bis 6 h alt, sonst jetzt – immer mit dem Zusatz.
func TestResendStamp(t *testing.T) {
	b := alarmBench(t, storetest.New())
	b.seed(3, anna)
	admin := b.admin()
	body := func(kv ...string) string {
		t.Helper()
		a := admin.call(append([]string{"expect_demo", "0"}, kv...)...)
		got := b.barkTake()
		if a.m["ok"] != true || len(got) != 1 {
			t.Fatalf("%v: %s, %d Anfragen", kv, a.raw, len(got))
		}
		return got[0].Fields.Get("body")
	}
	want := func(name, got string, at time.Time, text string) {
		t.Helper()
		if exp := stampAt(at) + text; got != exp {
			t.Errorf("%s: %q, erwartet %q", name, got, exp)
		}
	}
	first := t0
	want("frisch", body("action", "alarm"), first, alarmText)
	b.clk.Advance(2 * time.Hour)
	now := t0.Add(2 * time.Hour)
	want("aus dem Verlauf", body("action", "alarm", "only_ids", "1"), first, alarmText+lateText)
	want("eine Nachsendung zählt nicht", body("action", "alarm", "only_ids", "1"), first, alarmText+lateText)
	orig := t0.Add(30 * time.Minute)
	want("orig_at", body("action", "alarm", "only_ids", "1", "orig_at", fmt.Sprint(orig.Unix())), orig, alarmText+lateText)
	want("orig_at in der Zukunft", body("action", "alarm", "only_ids", "1", "orig_at", fmt.Sprint(now.Unix()+60)), first, alarmText+lateText)
	want("orig_at älter als 24 h", body("action", "alarm", "only_ids", "1", "orig_at", fmt.Sprint(now.Unix()-86401)), first, alarmText+lateText)
	want("orig_at genau 24 h", body("action", "alarm", "only_ids", "1", "orig_at", fmt.Sprint(now.Unix()-86400)), now.Add(-24*time.Hour), alarmText+lateText)
	// Die Entwarnung sucht nur ihre eigenen: ohne frühere Entwarnung gilt jetzt.
	want("Entwarnung ohne frühere", body("action", "false_alarm", "only_ids", "1"), now, clearText+lateText)
	// Der Alarm ist jetzt mehr als 6 h her: es gilt jetzt.
	b.clk.Advance(4*time.Hour + time.Minute)
	now = now.Add(4*time.Hour + time.Minute)
	want("älter als 6 h", body("action", "alarm", "only_ids", "1"), now, alarmText+lateText)
	want("Entwarnung frisch", body("action", "false_alarm"), now, clearText)
}

// emergencyBench: ein Server im Notbetrieb (state.json unlesbar, keine
// Vorfassung), mit dieser Not-Kopie ("" = keine) und dieser Not-Liste der
// Konfiguration.
func emergencyBench(t *testing.T, rescue string, cfgKeys []string) *bench {
	t.Helper()
	f := storetest.New()
	f.Put(filepath.Join(benchDir, "state.json"), []byte("{kaputt"))
	if rescue != "" {
		f.Put(filepath.Join(benchDir, "recipients.rescue.json"), []byte(rescue))
	}
	b := alarmBench(t, f)
	b.setCfg(func(c *config.Config) { c.BarkKeysAlarm = cfgKeys })
	if !b.c.Store.Emergency() {
		t.Fatal("kein Notbetrieb")
	}
	return b
}

func rescueJSON(demoID int, entries ...string) string {
	return fmt.Sprintf(`{"schema":1,"written_at":%d,"demo_key_id":%d,"recipients":[%s]}`,
		t0.Unix()-60, demoID, strings.Join(entries, ","))
}

func rescueEntry(id int, key, label string, muted bool, mutedAt int64, volume int) string {
	return fmt.Sprintf(`{"id":%d,"key":%q,"label":%q,"muted":%v,"muted_at":%d,"mute_volume":%d,"mute_permanent":false}`,
		id, key, label, muted, mutedAt, volume)
}

// Wer im Notbetrieb alarmiert wird: die Not-Kopie (überfällig Stumme laut);
// mit einem Demo-Empfänger darin nur er; ohne gültigen Key in der Kopie oder
// ganz ohne Kopie die Not-Liste der Konfiguration (bereinigt); ohne beides
// niemand – und die Antwort sagt warum.
func TestEmergencyRecipients(t *testing.T) {
	type target struct {
		id    int
		key   string
		muted bool
		vol   int
	}
	targetsOf := func(r alarmto.Recipients) []target {
		var out []target
		for _, x := range r.Targets {
			out = append(out, target{x.ID, x.Key, x.Muted, x.MuteVolume})
		}
		return out
	}
	three := rescueJSON(0,
		rescueEntry(1, anna.Key, "Anna", false, 0, 0),
		rescueEntry(2, bert.Key, "Bert", true, t0.Unix()-50000, 0), // überfällig: laut
		rescueEntry(3, cara.Key, "Cara", true, t0.Unix()-100, 3))
	cases := []struct {
		name, rescue string
		cfgKeys      []string
		want         alarmto.Recipients
		targets      []target
		message      string
		sentTo       []string
	}{
		{"Not-Kopie", three, []string{notKey},
			alarmto.Recipients{Source: "rescue"},
			[]target{{1, anna.Key, false, 0}, {2, bert.Key, false, 0}, {3, cara.Key, true, 3}},
			"3/3 Empfänger erreicht. 1 davon stumm (Arbeitsmodus, leise/lautlos).", []string{anna.Key, bert.Key, cara.Key}},
		// Im Dashboard 2 h eingestellt, in der Konfiguration 12 h: Cara ist
		// seit 3 h stumm – überfällig, also laut wie außerhalb des
		// Notbetriebs.
		{"Not-Kopie mit Höchstdauer aus dem Dashboard",
			strings.Replace(rescueJSON(0, rescueEntry(1, anna.Key, "Anna", false, 0, 0), rescueEntry(3, cara.Key, "Cara", true, t0.Unix()-10800, 3)),
				`"recipients"`, `"settings":{"mute_max_seconds":7200},"recipients"`, 1),
			[]string{notKey},
			alarmto.Recipients{Source: "rescue"},
			[]target{{1, anna.Key, false, 0}, {3, cara.Key, false, 3}},
			"2/2 Empfänger erreicht.", []string{anna.Key, cara.Key}},
		{"Not-Kopie mit Demo-Empfänger", rescueJSON(2, rescueEntry(1, anna.Key, "Anna", false, 0, 0), rescueEntry(2, bert.Key, "Bert", false, 0, 0)),
			[]string{notKey},
			alarmto.Recipients{Source: "rescue", Demo: true},
			[]target{{2, bert.Key, false, 0}},
			"DEMO-MODUS: nur Test-Empfänger alarmiert. 1/1 Empfänger erreicht.", []string{bert.Key}},
		{"Not-Kopie ohne gültigen Key", rescueJSON(0, rescueEntry(1, "kurz", "Anna", false, 0, 0)), []string{notKey},
			alarmto.Recipients{Source: "config", UsedFallback: true},
			[]target{{0, notKey, false, 0}},
			"1/1 Empfänger erreicht. ACHTUNG: Fallback-Liste aus config.toml verwendet, die Dashboard-Liste ist leer!", []string{notKey}},
		{"keine Not-Kopie", "", []string{" " + notKey + " ", notKey, "x"},
			alarmto.Recipients{Source: "config", UsedFallback: true},
			[]target{{0, notKey, false, 0}},
			"1/1 Empfänger erreicht. ACHTUNG: Fallback-Liste aus config.toml verwendet, die Dashboard-Liste ist leer!", []string{notKey}},
		{"weder noch", "", nil,
			alarmto.Recipients{Source: "config"},
			nil,
			`Keine Alarm-Empfänger: Liste im Dashboard pflegen (Bereich „Empfänger“).`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := emergencyBench(t, tc.rescue, tc.cfgKeys)
			got := alarmto.Now(b.c)
			if got.Source != tc.want.Source || got.Demo != tc.want.Demo || got.UsedFallback != tc.want.UsedFallback ||
				!slices.Equal(targetsOf(got), tc.targets) {
				t.Errorf("alarmto.Now: %+v, erwartet %+v mit %v", got, tc.want, tc.targets)
			}
			// Bestätigt wird der Modus, den der Status zeigt (Aufgabe 20b): mit
			// Demo-Empfänger in der Not-Kopie DEMO mit seiner id.
			expect := "0"
			if tc.want.Demo {
				expect = strconv.Itoa(tc.targets[0].id)
			}
			a := b.admin().call("action", "alarm", "expect_demo", expect)
			if a.code != 200 || a.str("message") != tc.message || (a.m["ok"] == true) != (tc.sentTo != nil) {
				t.Errorf("Antwort: %d %s", a.code, a.raw)
			}
			if sent := keysOf(b.barkTake()); !slices.Equal(sent, tc.sentTo) {
				t.Errorf("gesendet an %v, erwartet %v", sent, tc.sentTo)
			}
		})
	}
}

// Notbetrieb mit einer im Demo-Modus gesicherten Not-Kopie (Aufgabe 20b):
// Der Alarm geht nur an den Demo-Empfänger der Kopie – also muss der Status
// den Demo-Modus mit ihm zeigen, und die Prüfung des bestätigten Modus
// vergleicht mit ihm: Wer LIVE bestätigt, bekommt 409 mode_changed, und
// nichts geht hinaus. Mit einer LIVE-Kopie bleibt alles wie zuvor.
func TestEmergencyDemoRescueShowsDemo(t *testing.T) {
	demoCopy := rescueJSON(2, rescueEntry(1, anna.Key, "Anna", false, 0, 0), rescueEntry(2, bert.Key, "Bert", false, 0, 0))
	liveCopy := rescueJSON(0, rescueEntry(1, anna.Key, "Anna", false, 0, 0), rescueEntry(2, bert.Key, "Bert", false, 0, 0))
	demoOf := func(m map[string]any) string {
		d, _ := m["demo"].(map[string]any)
		return fmt.Sprintf("enabled=%v key_id=%v label=%v key_masked=%v", d["enabled"], d["key_id"], d["label"], d["key_masked"])
	}
	status := func(b *bench, p person) map[string]any {
		t.Helper()
		rec := b.serve(req("GET", "action=status", nil, p.cookie))
		var m map[string]any
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &m) != nil {
			t.Fatalf("status: %d %s", rec.Code, rec.Body.String())
		}
		return m
	}
	const demoBert = "enabled=true key_id=2 label=Bert key_masked=bert..."
	const live = "enabled=false key_id=0 label= key_masked="

	t.Run("Demo-Kopie", func(t *testing.T) {
		b := emergencyBench(t, demoCopy, []string{notKey})
		admin := b.admin()
		if got := demoOf(status(b, admin)); got != demoBert {
			t.Errorf("Status: %s, erwartet %s", got, demoBert)
		}
		if got := demoOf(status(b, b.reader())); got != demoBert {
			t.Errorf("Status (Lese-Rolle): %s, erwartet %s", got, demoBert)
		}
		for _, action := range []string{"alarm", "false_alarm"} {
			a := admin.call("action", action, "expect_demo", "0")
			if a.code != 409 || a.str("code") != "mode_changed" || demoOf(a.m) != demoBert ||
				a.str("message") != "Der Modus wurde inzwischen geändert (jetzt DEMO – nur an „Bert“). Es wurde NICHTS gesendet – bitte neu bestätigen." {
				t.Errorf("%s LIVE bestätigt: %d %s", action, a.code, a.raw)
			}
			if got := b.barkTake(); len(got) != 0 {
				t.Errorf("%s LIVE bestätigt: %d Anfragen", action, len(got))
			}
			a = admin.call("action", action, "expect_demo", "2")
			if got := keysOf(b.barkTake()); a.code != 200 || a.m["ok"] != true || a.m["demo"] != true || !slices.Equal(got, []string{bert.Key}) {
				t.Errorf("%s für Bert bestätigt: %d an %v (%s)", action, a.code, got, a.raw)
			}
		}
		if r := alarmto.Now(b.c); !r.Demo || r.Source != alarmto.SourceRescue || len(r.Targets) != 1 || r.Targets[0].ID != 2 {
			t.Errorf("alarmto.Now: %+v", r)
		}
	})
	t.Run("LIVE-Kopie", func(t *testing.T) {
		b := emergencyBench(t, liveCopy, []string{notKey})
		admin := b.admin()
		if got := demoOf(status(b, admin)); got != live {
			t.Errorf("Status: %s, erwartet %s", got, live)
		}
		if a := admin.call("action", "alarm", "expect_demo", "2"); a.code != 409 || demoOf(a.m) != live {
			t.Errorf("DEMO bestätigt: %d %s", a.code, a.raw)
		}
		a := admin.call("action", "alarm", "expect_demo", "0")
		if got := keysOf(b.barkTake()); a.code != 200 || !slices.Equal(got, []string{anna.Key, bert.Key}) {
			t.Errorf("LIVE: %d an %v (%s)", a.code, got, a.raw)
		}
	})
	t.Run("Demo-Kopie mit Verweis ins Leere", func(t *testing.T) {
		// Steht der Demo-Empfänger nicht (gültig) in der Kopie, gehen Alarme
		// an alle – der Status sagt LIVE.
		b := emergencyBench(t, rescueJSON(7, rescueEntry(1, anna.Key, "Anna", false, 0, 0)), []string{notKey})
		admin := b.admin()
		if got := demoOf(status(b, admin)); got != live {
			t.Errorf("Status: %s, erwartet %s", got, live)
		}
		a := admin.call("action", "alarm", "expect_demo", "0")
		if got := keysOf(b.barkTake()); a.code != 200 || !slices.Equal(got, []string{anna.Key}) {
			t.Errorf("LIVE: %d an %v (%s)", a.code, got, a.raw)
		}
	})
}

// Jede Aktion der Tabelle hat ihren Handler; fehlte einer, bräche schon der
// Bau des Handlers ab.
func TestNoUnbuiltActionLeft(t *testing.T) {
	for _, r := range table {
		if a, ok := actions.lookup(r.name); !ok || a.Handle == nil {
			t.Errorf("Aktion %q ohne Handler", r.name)
		}
	}
	withHandle(t, "alarm", nil)
	defer func() {
		if recover() == nil {
			t.Error("Handler ohne Abbruch gebaut, obwohl alarm keinen Handler hat")
		}
	}()
	Handler(nil)
}

// Felder, Antwort und Verlauf eines Alarms und einer Entwarnung: laut mit
// voller Lautstärke (Alarm mit call=1), stumm mit der Stumm-Lautstärke und
// ohne call; die Entwarnung kritisch mit ihrem kurzen Ton und nie call.
func TestBroadcastAnswerAndFields(t *testing.T) {
	b := alarmBench(t, storetest.New())
	quiet := bert
	quiet.Muted, quiet.MutedAt, quiet.MuteVolume = true, t0.Unix()-60, 4
	b.seed(3, anna, quiet)
	admin := b.admin()
	stamp := stampAt(t0)
	results := `"results":[{"id":1,"key":"anna...","ok":true,"http":200,"err":"","muted":false,"label":"Anna"},` +
		`{"id":2,"key":"bert...","ok":true,"http":200,"err":"","muted":true,"label":"Bert"}]`
	admin.want(`{"ok":true,"demo":false,"message":"2/2 Empfänger erreicht. 1 davon stumm (Arbeitsmodus, leise/lautlos).",`+
		results+fmt.Sprintf(`,"started_at":%d}`, t0.Unix()), "action", "alarm", "expect_demo", "0")
	got := b.barkTake()
	if r := to(got, anna.Key); len(r) != 1 || fieldsText(r[0]) != loudAlarm || r[0].Get("body") != stamp+alarmText {
		t.Errorf("Alarm an Anna: %v", r)
	}
	if r := to(got, bert.Key); len(r) != 1 || fieldsText(r[0]) != "level=critical sound=alarm_fw title=FEUERWEHR-ALARM volume=4" {
		t.Errorf("Alarm an Bert (stumm): %v", r)
	}
	admin.want(`{"ok":true,"demo":false,"message":"Entwarnung an 2/2 Empfänger zugestellt. 1 davon stumm (Arbeitsmodus, leise/lautlos).",`+
		results+fmt.Sprintf(`,"started_at":%d}`, t0.Unix()), "action", "false_alarm", "expect_demo", "0")
	got = b.barkTake()
	if r := to(got, anna.Key); len(r) != 1 || fieldsText(r[0]) != loudClear || r[0].Get("body") != stamp+clearText {
		t.Errorf("Entwarnung an Anna: %v", r)
	}
	if r := to(got, bert.Key); len(r) != 1 || fieldsText(r[0]) != "level=critical sound=glass title=ENTWARNUNG - Fehlalarm volume=4" {
		t.Errorf("Entwarnung an Bert (stumm): %v", r)
	}

	// Verlauf: gestartet (by, resend, demo) und das Ergebnis mit started_uid.
	started, sent := b.events(model.EvNasAlarmStarted), b.events(model.EvNasAlarm)
	if len(started) != 1 || len(sent) != 1 {
		t.Fatalf("Verlauf: %v %v", started, sent)
	}
	if s := started[0]; s.Str("by") != "admin" || s.Int("resend") != 0 || s.Bool("demo") || len(s) != 6 {
		t.Errorf("nas_alarm_started: %v", s)
	}
	s := sent[0]
	if s.Str("started_uid") != started[0].Str("uid") || s.Str("by") != "admin" || !s.Bool("ok") || s.Int("resend") != 0 ||
		s.Bool("demo") || !strings.HasPrefix(s.Str("message"), "2/2 ") {
		t.Errorf("nas_alarm: %v", s)
	}
	raw, _ := json.Marshal(s["results"])
	if want := `[{"err":"","http":200,"id":1,"key":"anna...","label":"Anna","muted":false,"ok":true},` +
		`{"err":"","http":200,"id":2,"key":"bert...","label":"Bert","muted":true,"ok":true}]`; string(raw) != want {
		t.Errorf("results im Verlauf: %s", raw)
	}
	if len(s) != 10 { // event log_at uid by ok message results resend demo started_uid
		t.Errorf("nas_alarm hat %d Felder: %v", len(s), s)
	}
}

// Test-Push an EINEN Empfänger: normale Mitteilung mit dem Alarmton, zwei
// Versuche, ein abgelehnter Key nur einer; keine neue Listen-Version;
// key_test im Verlauf (Key maskiert).
func TestKeysTest(t *testing.T) {
	b := alarmBench(t, storetest.New())
	b.seed(5, anna, bert)
	admin := b.admin()
	admin.want(`{"ok":true,"message":"Test-Push an „Anna“ gesendet – Bark hat ihn angenommen. Kommt er mit dem Alarmton an, ist das iPhone richtig eingerichtet."}`,
		"action", "keys_test", "id", "1")
	got := b.barkTake()
	if len(got) != 1 || got[0].Key != anna.Key || fieldsText(got[0].Fields) != "level=active sound=alarm_fw title=TEST - kein Alarm" ||
		got[0].Fields.Get("body") != stampAt(t0)+"Test-Nachricht vom Alarm-Waechter. Hoerst du dabei den Alarmton, ist dein iPhone richtig eingerichtet." {
		t.Errorf("Test-Push: %v", got)
	}
	if v := b.c.Store.State().KeysVersion; v != 5 {
		t.Errorf("Version %d nach dem Test-Push", v)
	}
	if ev := b.events(model.EvKeyTest); len(ev) != 1 || fields(ev[0]) != "event=key_test by=admin label=Anna key=anna..." ||
		!ev[0].Bool("ok") || ev[0].Int("http") != 200 {
		t.Errorf("Verlauf: %v", ev)
	}

	b.barkAnswers(500)
	admin.want(`{"ok":false,"message":"Test-Push an „Bert“ FEHLGESCHLAGEN (HTTP 500)."}`, "action", "keys_test", "id", "2")
	if got := b.barkTake(); len(got) != 2 {
		t.Errorf("500: %d Versuche, erwartet 2", len(got))
	}
	b.barkAnswers(400)
	admin.want(`{"ok":false,"message":"Test-Push an „Bert“ FEHLGESCHLAGEN (HTTP 400 – Bark-Key prüfen)."}`, "action", "keys_test", "id", "2")
	if got := b.barkTake(); len(got) != 1 {
		t.Errorf("400: %d Versuche, erwartet 1", len(got))
	}
	for _, id := range []string{"999", "0", "", "abc"} {
		admin.want(`{"ok":false,"message":"Empfänger nicht gefunden."}`, "action", "keys_test", "id", id)
	}
	if got := b.barkTake(); len(got) != 0 {
		t.Errorf("unbekannte Nummer sendete %d", len(got))
	}
	if n := len(b.events(model.EvKeyTest)); n != 3 {
		t.Errorf("%d key_test im Verlauf, erwartet 3", n)
	}
}

// Die Probe-Sperre hält genau die nicht freigegebenen Keys zurück: Die
// Antwort beginnt mit dem festen Satz, die Zurückgehaltenen stehen als nicht
// erreicht mit dem festen Fehlertext darin; ebenso für die Entwarnung, den
// Test-Push und die Info "wieder laut". Eine abgelaufene Sperre hält nichts.
func TestSendGuardHoldsBack(t *testing.T) {
	b := alarmBench(t, storetest.New())
	stale := bert
	stale.Muted, stale.MutedAt = true, t0.Unix()-50000 // überfällig: zählt als laut, wird zurückgeschaltet
	b.seed(3, anna, stale, cara)
	admin := b.admin()
	// Der Bark-Client misst die Sperre an der echten Uhr.
	until := time.Now().In(berlin).Add(30 * time.Minute).Format("2006-01-02 15:04")
	b.setCfg(func(c *config.Config) { c.SendGuardKeys, c.SendGuardUntil = []string{anna.Key}, until })
	lock := "Probe-Sperre aktiv bis " + until[11:] + " – gesendet wurde nur an freigegebene Keys. "
	for _, tc := range []struct{ action, message string }{
		{"alarm", "1/3 Empfänger erreicht."},
		{"false_alarm", "Entwarnung an 1/3 Empfänger zugestellt."},
	} {
		a := admin.call("action", tc.action, "expect_demo", "0")
		if a.code != 200 || a.m["ok"] != false || a.str("message") != lock+tc.message {
			t.Errorf("%s: %d %s", tc.action, a.code, a.raw)
		}
		held := `{"id":2,"key":"bert...","ok":false,"http":0,"err":"` + bark.GuardErr + `","muted":false,"label":"Bert"},` +
			`{"id":3,"key":"cara...","ok":false,"http":0,"err":"` + bark.GuardErr + `","muted":false,"label":"Cara"}]`
		if !strings.Contains(a.raw, phpText(held)) {
			t.Errorf("%s: Zurückgehaltene nicht als nicht erreicht: %s", tc.action, a.raw)
		}
		if got := b.barkTake(); len(got) != 1 || got[0].Key != anna.Key {
			t.Errorf("%s: gesendet %v", tc.action, got)
		}
	}
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if b.c.Store.State().Find(2).Muted {
		t.Error("die überfällige Stummschaltung wurde nicht zurückgeschaltet")
	}
	if got := b.barkTake(); len(got) != 0 {
		t.Errorf("die Info \"wieder laut\" ging trotz Sperre hinaus: %v", got)
	}
	admin.want(`{"ok":false,"message":"`+lock+`Test-Push an „Bert“ FEHLGESCHLAGEN (Probe-Sperre: nicht gesendet)."}`,
		"action", "keys_test", "id", "2")
	admin.want(`{"ok":true,"message":"Test-Push an „Anna“ gesendet – Bark hat ihn angenommen. Kommt er mit dem Alarmton an, ist das iPhone richtig eingerichtet."}`,
		"action", "keys_test", "id", "1")
	if got := b.barkTake(); len(got) != 1 || got[0].Key != anna.Key {
		t.Errorf("Test-Pushs: %v", got)
	}

	// Die Sperre ist abgelaufen: alles geht wieder, die Nachsendung an die
	// Zurückgehaltenen auch.
	past := time.Now().In(berlin).Add(-time.Minute).Format("2006-01-02 15:04")
	b.setCfg(func(c *config.Config) { c.SendGuardUntil = past })
	a := admin.call("action", "alarm", "expect_demo", "0", "only_ids", "2,3")
	if a.m["ok"] != true || a.str("message") != "Nachsendung: 2/2 Empfänger erreicht." {
		t.Errorf("Nachsendung nach der Sperre: %s", a.raw)
	}
	if got := keysOf(b.barkTake()); !slices.Equal(got, []string{bert.Key, cara.Key}) {
		t.Errorf("Nachsendung an %v", got)
	}
}

// callMultipart: ein POST an dashboard_api.php als multipart/form-data;
// ein Name "datei:x" wird ein Datei-Teil namens x.
func (p person) callMultipart(kv ...string) answer {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for i := 0; i+1 < len(kv); i += 2 {
		var w io.Writer
		if file, ok := strings.CutPrefix(kv[i], "datei:"); ok {
			w, _ = mw.CreateFormFile(file, "auswahl.txt")
		} else {
			w, _ = mw.CreateFormField(kv[i])
		}
		_, _ = io.WriteString(w, kv[i+1])
	}
	_ = mw.Close()
	r := req("POST", "", url.Values{}, p.cookie, [2]string{"X-CSRF-Token", p.csrf})
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Body = io.NopCloser(bytes.NewReader(buf.Bytes()))
	r.ContentLength = int64(buf.Len())
	rec := p.b.serve(r)
	a := answer{code: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &a.m)
	return a
}

// Kam das Formular unvollständig an (mehr als 1000 Paare, ein Datei-Teil,
// ein kaputter multipart-Rumpf), senden „Alarm an alle“, Entwarnung und
// Nachsendung NICHTS (400) – eine Auswahl (only_ids), die wegfiel, darf nie
// still zum Versand an alle werden (Prüfung C-5). Nichts im Verlauf.
func TestTruncatedFormSendsNothing(t *testing.T) {
	b := alarmBench(t, storetest.New())
	b.seed(3, anna, bert, cara)
	admin := b.admin()
	filler := func(n int) string {
		var s strings.Builder
		for i := range n {
			fmt.Fprintf(&s, "&f%d=1", i)
		}
		return s.String()
	}
	for _, action := range []string{"alarm", "false_alarm"} {
		for what, a := range map[string]answer{
			"1001 Paare, Auswahl dahinter": admin.callRaw("action=" + action + "&expect_demo=0" + filler(998) + "&only_ids=1"),
			"1001 Paare, ohne Auswahl":     admin.callRaw("action=" + action + "&expect_demo=0" + filler(999)),
			"Auswahl als Datei-Teil":       admin.callMultipart("action", action, "expect_demo", "0", "datei:only_ids", "1"),
		} {
			if a.code != 400 || a.m["ok"] != false || a.str("message") != msgTruncated {
				t.Errorf("%s, %s: %d %s", action, what, a.code, a.raw)
			}
		}
	}
	if got := b.barkTake(); len(got) != 0 {
		t.Errorf("gesendet: %v", keysOf(got))
	}
	for _, ev := range []string{model.EvNasAlarmStarted, model.EvFalseAlarmStarted} {
		if e := b.events(ev); len(e) != 0 {
			t.Errorf("%s im Verlauf: %v", ev, e)
		}
	}
	// Gegenprobe: genau 1000 Paare – die Auswahl gilt.
	if a := admin.callRaw("action=alarm&expect_demo=0" + filler(997) + "&only_ids=1"); a.code != 200 || a.m["ok"] != true {
		t.Errorf("1000 Paare: %d %s", a.code, a.raw)
	}
	if got := keysOf(b.barkTake()); !slices.Equal(got, []string{anna.Key}) {
		t.Errorf("1000 Paare: an %v, erwartet nur Anna", got)
	}
	// multipart ohne Datei-Teil gilt ebenso.
	if a := admin.callMultipart("action", "alarm", "expect_demo", "0", "only_ids", "2"); a.code != 200 || a.m["ok"] != true {
		t.Errorf("multipart: %d %s", a.code, a.raw)
	}
	if got := keysOf(b.barkTake()); !slices.Equal(got, []string{bert.Key}) {
		t.Errorf("multipart: an %v, erwartet nur Bert", got)
	}
}
