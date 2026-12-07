package web

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/webauthn/webauthntest"
)

// Nutzung der Passkeys im Speicher (Sicherheits-Durchsicht C-L1, R1, R3):
// der höchste angenommene Zähler je Passkey, das Sichern der Nutzung –
// höchstens eines je Passkey unterwegs, das nächste trägt die neuesten
// Werte – und die Grenze gelungener Anmeldungen je Absender und Konto.

// passkeysTmp ist die Datei, über die jedes Sichern von passkeys.json läuft.
var passkeysTmp = filepath.Join(filepath.FromSlash("/daten"), "passkeys.json.tmp")

// storedEntry: der gespeicherte Eintrag id.
func (b *authBench) storedEntry(id string) model.Passkey {
	b.t.Helper()
	pks, _ := b.c.Store.Passkeys()
	e, ok := pks.ByID(id)
	if !ok {
		b.t.Fatalf("Passkey %s fehlt", id)
	}
	return e
}

// Solange das Sichern des Zählers noch unterwegs ist (die Platte hängt),
// prüft die nächste Anmeldung gegen den höchsten schon angenommenen Zähler
// – nicht gegen den alten aus passkeys.json: Ein Klon mit einem kleineren
// oder gleichen Zähler scheitert auch dann.
func TestPasskeySignCountHighWater(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("admin")
	const ip = "192.0.2.60"
	release := b.fs.Hang(passkeysTmp)
	defer release()
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), signCount(7))), 200, answerOK)
	for _, n := range []uint32{5, 7} {
		expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), signCount(n))), 401, answerFailed)
	}
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), signCount(8))), 200, answerOK)
	release()
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if e := b.storedEntry(key.id); e.SignCount != 8 {
		t.Errorf("Zähler %d gesichert, erwartet 8", e.SignCount)
	}
}

// 200 gelungene Anmeldungen mit steigendem Zähler, während das erste
// Sichern hängt: passkeys.json wird danach genau einmal geschrieben – mit
// den neuesten Werten –, nicht 200-mal. Ein kleinerer Zähler scheitert die
// ganze Zeit.
func TestPasskeyTouchBounded(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("readonly")
	writes := b.passkeyWrites() // die Anlage
	release := b.fs.Hang(passkeysTmp)
	defer release()
	var last int64
	for n := uint32(1); n <= 200; n++ {
		ip := fmt.Sprintf("198.51.100.%d", n) // je ein Absender: die Grenze je Absender greift hier nicht
		b.clk.Advance(time.Second)
		last = b.clk.Now().Unix()
		expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), signCount(n))), 200, answerOK)
	}
	expectJSON(t, b.post("192.0.2.61", assertion(key, b.challenge("192.0.2.61"), signCount(150))), 401, answerFailed)
	release()
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if n := b.passkeyWrites() - writes; n != 2 {
		t.Errorf("%d Schreibvorgänge für 200 Anmeldungen, erwartet 2 (das hängende und eins mit dem neuesten Stand)", n)
	}
	if e := b.storedEntry(key.id); e.SignCount != 200 || e.LastUsedAt != last {
		t.Errorf("gesichert: Zähler %d, last_used_at %d – erwartet 200, %d", e.SignCount, e.LastUsedAt, last)
	}
}

// Ist das Sichern der Nutzung unterwegs, bleibt es das, bis es wirklich
// gelandet ist – ohne Frist nach der Uhr der Wand (R1): Eine Anmeldung
// eines Passkeys ohne Zähler sichert dann nichts zusätzlich, auch wenn die
// Platte länger hängt als die Frist der Oberfläche.
func TestPasskeyTouchInFlightUntilLanded(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("readonly")
	const ip = "192.0.2.62"
	release := b.fs.Hang(passkeysTmp)
	defer release()
	first := b.clk.Now().Unix()
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip))), 200, answerOK)
	if !touchBusyFor(b.c, key.id) {
		t.Fatal("erstes Sichern nicht unterwegs")
	}
	if b.c.Bg.Wait(6 * time.Second) { // länger als die Frist der Oberfläche (5 s)
		t.Fatal("das Sichern endete, obwohl die Platte hängt")
	}
	if !touchBusyFor(b.c, key.id) {
		t.Fatal("nach der Frist der Oberfläche gilt das Sichern nicht mehr als unterwegs")
	}
	b.clk.Advance(2 * time.Minute)
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip))), 200, answerOK)
	release()
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if n := b.passkeyWrites(); n != 2 { // Anlage und die erste Nutzung
		t.Errorf("%d Schreibvorgänge, erwartet 2", n)
	}
	if e := b.storedEntry(key.id); e.LastUsedAt != first {
		t.Errorf("last_used_at %d, erwartet %d", e.LastUsedAt, first)
	}
	if touchBusyFor(b.c, key.id) {
		t.Error("nach dem Landen noch unterwegs")
	}
}

// Endet das Sichern der Nutzung mit einem Laufzeitfehler, gilt es danach
// nicht mehr als unterwegs: Die nächste Anmeldung sichert wieder.
func TestPasskeyTouchPanicClears(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("readonly")
	const ip = "192.0.2.65"
	t.Cleanup(func() { saveTouchFunc = saveTouch })
	saveTouchFunc = func(*core.Core, string, touchValues) { panic("Test") }
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip))), 200, answerOK)
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if touchBusyFor(b.c, key.id) {
		t.Fatal("nach dem Laufzeitfehler noch unterwegs")
	}
	saveTouchFunc = saveTouch
	b.clk.Advance(2 * time.Minute)
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip))), 200, answerOK)
	if !b.c.Bg.Wait(10 * time.Second) {
		t.Fatal("Arbeit nebenher endet nicht")
	}
	if e := b.storedEntry(key.id); e.LastUsedAt != b.clk.Now().Unix() {
		t.Errorf("last_used_at %d, erwartet %d", e.LastUsedAt, b.clk.Now().Unix())
	}
}

// Zwei Anmeldungen desselben Passkeys mit demselben Zähler gegen denselben
// alten Stand: Nur die erste, die ihren Zähler einträgt, gilt – die zweite
// scheitert an signCount, obwohl ihre Prüfung bestand.
func TestPasskeySignCountRace(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("admin")
	const ip, other = "192.0.2.63", "192.0.2.64"
	nested := false
	var inner int
	t.Cleanup(func() { passkeyLoginVerified = nil })
	passkeyLoginVerified = func(*core.Core, string) {
		if nested {
			return
		}
		nested = true
		inner = b.post(other, assertion(key, b.challenge(other), signCount(3))).Code
	}
	expectJSON(t, b.post(ip, assertion(key, b.challenge(ip), signCount(3))), 401, answerFailed)
	if inner != 200 {
		t.Errorf("die Anmeldung dazwischen: %d, erwartet 200", inner)
	}
}

// Wird der Passkey zwischen der Prüfung und dem Anlegen der Sitzung
// gelöscht (R3), bleibt keine Sitzung mit ihm: 401, kein Cookie.
func TestPasskeyLoginDeletedMeanwhile(t *testing.T) {
	b := passkeyBench(t, nil)
	key := b.addPasskey("readonly")
	const ip = "192.0.2.65"
	t.Cleanup(func() { passkeyLoginVerified = nil })
	passkeyLoginVerified = func(*core.Core, string) {
		b.removePasskey(key.id)
		EndPasskeySessions(b.c, key.id)
	}
	rec := b.post(ip, assertion(key, b.challenge(ip)))
	expectJSON(t, rec, 401, answerFailed)
	noCookies(t, rec)
	for _, s := range b.c.Store.Sessions().Sessions {
		if s.PasskeyID == key.id {
			t.Errorf("Sitzung mit dem gelöschten Passkey: %+v", s)
		}
	}
}

// Höchstens passkeyLoginCap gelungene Anmeldungen je Absender und Konto in
// passkeyLoginCapWindow: Darüber 503 busy, OHNE Prüfung (auch eine falsche
// Signatur bekommt busy), nichts gezählt, keine Pause. Das andere Konto
// desselben Absenders und andere Absender trifft es nicht – der Admin wird
// nie von einem Kollegen ausgebremst.
func TestPasskeyLoginSuccessCap(t *testing.T) {
	b := passkeyBench(t, nil)
	reader := b.addPasskey("readonly")
	admin := b.addPasskey("admin")
	const ip = "192.0.2.66"
	for i := range passkeyLoginCap {
		if rec := b.post(ip, assertion(reader, b.challenge(ip))); rec.Code != 200 {
			t.Fatalf("Anmeldung %d: %d %s", i+1, rec.Code, rec.Body.String())
		}
	}
	before := b.clk.Now()
	expectJSON(t, b.post(ip, assertion(reader, b.challenge(ip))), 503, answerBusy)
	bad := assertion(reader, b.challenge(ip), func(p *webauthntest.Parts) { p.Signature = []byte{0x30, 0} })
	rec := b.post(ip, bad)
	expectJSON(t, rec, 503, answerBusy)
	noCookies(t, rec)
	if _, there := b.loginCount(ip); there {
		t.Error("über der Grenze gezählt")
	}
	if !b.clk.Now().Equal(before) {
		t.Errorf("Pause %v", b.clk.Now().Sub(before))
	}
	expectJSON(t, b.post(ip, assertion(admin, b.challenge(ip))), 200, answerOK)
	expectJSON(t, b.post("192.0.2.67", assertion(reader, b.challenge("192.0.2.67"))), 200, answerOK)
	b.clk.Advance(passkeyLoginCapWindow)
	expectJSON(t, b.post(ip, assertion(reader, b.challenge(ip))), 200, answerOK)
	// Eine falsche Signatur unter der Grenze ist ein Fehlschlag wie immer.
	expectJSON(t, b.post("192.0.2.68", assertion(reader, b.challenge("192.0.2.68"),
		func(p *webauthntest.Parts) { p.Signature = []byte{0x30, 0} })), 401, answerFailed)
}
