package web

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fwalarm/internal/core"
)

// Challenges als unterschriebene Einmal-Tokens (Entwurf §7, §13): Zweck,
// Bindung, Ablauf und MAC im Token; verbraucht wird erst bei Erfolg, je
// Zufallsteil höchstens einmal, höchstens 10 000 Einträge.

var challengeNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

// testBinding: Bindung einer Anlage an eine Sitzung des Admins.
var testBinding = registrationBinding(sessionKey("Sitzung-1"), "admin")

// newTestChallenges: eine Menge mit eigenem Schlüssel (eigener Core).
func newTestChallenges() *challenges { return challengesFor(&core.Core{}) }

// rawChallenge: die 42 Bytes eines Tokens.
func rawChallenge(t *testing.T, token string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != challengeLen {
		t.Fatalf("Token %q: %d Bytes, %v", token, len(b), err)
	}
	return b
}

// consumedLen: Einträge in der Menge „verbraucht“ (unter der Sperre).
func consumedLen(ch *challenges) int {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return len(ch.consumed)
}

func TestChallengeRoundTrip(t *testing.T) {
	ch := newTestChallenges()
	for _, tc := range []struct {
		name    string
		p       challengePurpose
		binding string
	}{
		{"Anmeldung", purposeLogin, ""},
		{"Anlage", purposeRegister, testBinding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tok := ch.issue(tc.p, tc.binding, challengeNow)
			if len(tok) != 56 || strings.ContainsAny(tok, "=+/") {
				t.Fatalf("Token %q: erwartet 56 Zeichen base64url ohne Auffüllung", tok)
			}
			b := rawChallenge(t, tok)
			if b[0] != 0x01 || b[1] != byte(tc.p) {
				t.Errorf("Version/Zweck %#x %q", b[0], b[1])
			}
			if exp := int64(binary.BigEndian.Uint64(b[2:10])); exp != challengeNow.Add(challengeTTL).Unix() {
				t.Errorf("Ablauf %d, erwartet %d", exp, challengeNow.Add(challengeTTL).Unix())
			}
			if !ch.valid(tok, tc.p, tc.binding, challengeNow) {
				t.Fatal("frisches Token ungültig")
			}
			if ch.issue(tc.p, tc.binding, challengeNow) == tok {
				t.Error("zwei Tokens gleich (Zufallsteil fehlt)")
			}
		})
	}
}

// TestChallengeWrongPurposeOrBinding: Eine Challenge der Anlage taugt nicht
// für die Anmeldung und umgekehrt; eine der Anlage gilt nur für die
// Sitzung und Rolle, an die sie gebunden ist (Entwurf §13).
func TestChallengeWrongPurposeOrBinding(t *testing.T) {
	ch := newTestChallenges()
	login := ch.issue(purposeLogin, "", challengeNow)
	reg := ch.issue(purposeRegister, testBinding, challengeNow)
	for _, tc := range []struct {
		name, tok, binding string
		p                  challengePurpose
	}{
		{"Anmelde-Token für die Anlage", login, "", purposeRegister},
		{"Anlage-Token für die Anmeldung", reg, testBinding, purposeLogin},
		{"Anlage-Token ohne Bindung", reg, "", purposeRegister},
		{"Anlage-Token einer anderen Sitzung", reg, registrationBinding(sessionKey("Sitzung-2"), "admin"), purposeRegister},
		{"Anlage-Token für die andere Rolle", reg, registrationBinding(sessionKey("Sitzung-1"), "readonly"), purposeRegister},
		{"Anmelde-Token mit Bindung", login, testBinding, purposeLogin},
		{"unbekannter Zweck", login, "", challengePurpose('X')},
	} {
		if ch.valid(tc.tok, tc.p, tc.binding, challengeNow) {
			t.Errorf("%s: gültig", tc.name)
		}
		if ch.consume(tc.tok, tc.p, tc.binding, challengeNow) == consumed {
			t.Errorf("%s: verbraucht", tc.name)
		}
	}
	if consumedLen(ch) != 0 {
		t.Error("ein ungültiges Token steht in der Menge „verbraucht“")
	}
}

func TestChallengeExpiry(t *testing.T) {
	ch := newTestChallenges()
	tok := ch.issue(purposeLogin, "", challengeNow)
	expiry := challengeNow.Add(challengeTTL)
	for _, tc := range []struct {
		now  time.Time
		want bool
	}{
		{expiry.Add(-time.Second), true},
		{expiry.Add(-time.Nanosecond), true},
		{expiry, false},
		{expiry.Add(time.Second), false},
	} {
		if got := ch.valid(tok, purposeLogin, "", tc.now); got != tc.want {
			t.Errorf("um %v: gültig %v, erwartet %v", tc.now.Sub(expiry), got, tc.want)
		}
	}
	if ch.consume(tok, purposeLogin, "", expiry) == consumed {
		t.Error("abgelaufenes Token verbraucht")
	}
	if ch.consume(tok, purposeLogin, "", expiry.Add(-time.Second)) != consumed {
		t.Error("gültiges Token nicht verbraucht")
	}
}

// TestChallengeTampered: Jedes einzelne veränderte Byte macht das Token
// ungültig – auch Version, Zweck, Ablauf und Zufallsteil, die der MAC
// abdeckt.
func TestChallengeTampered(t *testing.T) {
	ch := newTestChallenges()
	for _, p := range []challengePurpose{purposeLogin, purposeRegister} {
		binding := map[challengePurpose]string{purposeLogin: "", purposeRegister: testBinding}[p]
		raw := rawChallenge(t, ch.issue(p, binding, challengeNow))
		for i := range raw {
			for _, bit := range []byte{0x01, 0x80} {
				b := append([]byte(nil), raw...)
				b[i] ^= bit
				tok := base64.RawURLEncoding.EncodeToString(b)
				if ch.valid(tok, p, binding, challengeNow) || ch.consume(tok, p, binding, challengeNow) == consumed {
					t.Errorf("Zweck %q, Byte %d ^ %#x: angenommen", p, i, bit)
				}
			}
		}
	}
	if consumedLen(ch) != 0 {
		t.Error("ein verändertes Token steht in der Menge „verbraucht“")
	}
}

// TestChallengeOtherKey: Ein Token eines anderen Schlüssels (anderer Core,
// oder derselbe Server nach einem Neustart) gilt nicht; ein Core behält
// seinen Schlüssel.
func TestChallengeOtherKey(t *testing.T) {
	c := &core.Core{}
	if first, again := challengesFor(c), challengesFor(c); first != again {
		t.Fatal("zwei Mengen für denselben Core")
	}
	tok := challengesFor(c).issue(purposeLogin, "", challengeNow)
	if !challengesFor(c).valid(tok, purposeLogin, "", challengeNow) {
		t.Fatal("eigenes Token ungültig")
	}
	other := newTestChallenges()
	if other.valid(tok, purposeLogin, "", challengeNow) || other.consume(tok, purposeLogin, "", challengeNow) == consumed {
		t.Error("Token eines anderen Schlüssels angenommen")
	}
}

// TestChallengeMalformed: Nur genau die eine Schreibweise eines Tokens
// gilt – sonst ließe sich ein verbrauchtes Token anders geschrieben noch
// einmal vorlegen.
func TestChallengeMalformed(t *testing.T) {
	ch := newTestChallenges()
	// Ein Token mit „-“ oder „_“, damit es im Standard-Alphabet anders
	// aussieht (je Token zu rund 83 %).
	var tok string
	for range 100 {
		if tok = ch.issue(purposeLogin, "", challengeNow); strings.ContainsAny(tok, "-_") {
			break
		}
	}
	if !strings.ContainsAny(tok, "-_") {
		t.Fatal("100 Tokens ohne „-“ und „_“")
	}
	raw := rawChallenge(t, tok)
	std := base64.StdEncoding.EncodeToString(raw)
	for _, tc := range []struct{ name, tok string }{
		{"leer", ""},
		{"kein base64", strings.Repeat("!", 56)},
		{"41 Bytes", base64.RawURLEncoding.EncodeToString(raw[:41])},
		{"43 Bytes", base64.RawURLEncoding.EncodeToString(append(raw, 0))},
		{"mit Auffüllung", base64.URLEncoding.EncodeToString(append(raw, 0))},
		{"mit Auffüllung angehängt", tok + "=="},
		{"Standard-Alphabet", strings.TrimRight(std, "=")},
		{"Zeilenumbruch darin", tok[:28] + "\n" + tok[28:]},
		{"Zeilenumbruch am Ende", tok + "\n"},
		{"Leerzeichen am Ende", tok + " "},
	} {
		if ch.valid(tc.tok, purposeLogin, "", challengeNow) || ch.consume(tc.tok, purposeLogin, "", challengeNow) == consumed {
			t.Errorf("%s (%q): angenommen", tc.name, tc.tok)
		}
	}
	// Ein Token mit einem anderen Ende im letzten Zeichen (nicht kanonische
	// Restbits) gibt es bei 42 Bytes nicht – 56 Zeichen tragen genau 336 Bits.
	if base64.RawURLEncoding.EncodedLen(challengeLen)*6 != challengeLen*8 {
		t.Error("42 Bytes füllen die Zeichen nicht genau")
	}
}

func TestChallengeConsume(t *testing.T) {
	ch := newTestChallenges()
	tok := ch.issue(purposeRegister, testBinding, challengeNow)
	if ch.consume(tok, purposeRegister, testBinding, challengeNow) != consumed {
		t.Fatal("erstes Verbrauchen gescheitert")
	}
	if ch.consume(tok, purposeRegister, testBinding, challengeNow) == consumed {
		t.Error("zweites Verbrauchen gelungen")
	}
	if ch.valid(tok, purposeRegister, testBinding, challengeNow) {
		t.Error("verbrauchtes Token gültig")
	}
	// Andere Tokens bleiben unberührt.
	if !ch.valid(ch.issue(purposeRegister, testBinding, challengeNow), purposeRegister, testBinding, challengeNow) {
		t.Error("ein anderes Token ist mit verbraucht")
	}
}

// TestChallengeConsumeConcurrent: Zwei (und mehr) gleichzeitige Versuche
// mit demselben Token – genau einer gelingt.
func TestChallengeConsumeConcurrent(t *testing.T) {
	ch := newTestChallenges()
	for range 50 {
		tok := ch.issue(purposeLogin, "", challengeNow)
		var wins atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 8 {
			wg.Go(func() {
				<-start
				if ch.consume(tok, purposeLogin, "", challengeNow) == consumed {
					wins.Add(1)
				}
			})
		}
		close(start)
		wg.Wait()
		if n := wins.Load(); n != 1 {
			t.Fatalf("%d gleichzeitige Versuche gelungen, erwartet 1", n)
		}
	}
}

// TestChallengeConsumedPruned: Abgelaufene Einträge fliegen beim
// Verbrauchen heraus – sie sind ohnehin ungültig.
func TestChallengeConsumedPruned(t *testing.T) {
	ch := newTestChallenges()
	for range 5 {
		if ch.consume(ch.issue(purposeLogin, "", challengeNow), purposeLogin, "", challengeNow) != consumed {
			t.Fatal("Verbrauchen gescheitert")
		}
	}
	later := challengeNow.Add(time.Minute)
	young := ch.issue(purposeLogin, "", later)
	if ch.consume(young, purposeLogin, "", later) != consumed {
		t.Fatal("Verbrauchen gescheitert")
	}
	if n := consumedLen(ch); n != 6 {
		t.Fatalf("%d Einträge, erwartet 6", n)
	}
	// Die ersten fünf laufen ab, das junge noch nicht.
	afterFirst := challengeNow.Add(challengeTTL)
	if ch.consume(ch.issue(purposeLogin, "", afterFirst), purposeLogin, "", afterFirst) != consumed {
		t.Fatal("Verbrauchen gescheitert")
	}
	if n := consumedLen(ch); n != 2 {
		t.Errorf("%d Einträge, erwartet 2 (das junge und das neue)", n)
	}
	if ch.valid(young, purposeLogin, "", afterFirst) {
		t.Error("das junge Token ist nach dem Aufräumen wieder gültig")
	}
}

// TestChallengeClockStepBack: Springt die Uhr zurück, nachdem ein
// verbrauchtes Token aus der Menge geräumt wurde, gilt es trotzdem nicht
// wieder – sonst ließe sich eine aufgezeichnete Anmeldung erneut senden
// (iCloud zählt nicht, die Challenge ist dann die einzige Sperre).
func TestChallengeClockStepBack(t *testing.T) {
	ch := newTestChallenges()
	a := ch.issue(purposeLogin, "", challengeNow)
	if ch.consume(a, purposeLogin, "", challengeNow) != consumed {
		t.Fatal("A nicht verbraucht")
	}
	// Nach dem Ablauf von A räumt das Verbrauchen von B es weg.
	afterA := challengeNow.Add(challengeTTL + time.Second)
	if ch.consume(ch.issue(purposeLogin, "", afterA), purposeLogin, "", afterA) != consumed {
		t.Fatal("B nicht verbraucht")
	}
	if n := consumedLen(ch); n != 1 {
		t.Fatalf("%d Einträge, erwartet 1 (A geräumt)", n)
	}
	// Die Uhr springt zurück, A wäre seinem Ablauf nach noch gültig.
	back := challengeNow.Add(challengeTTL - time.Second)
	if ch.valid(a, purposeLogin, "", back) {
		t.Error("A nach dem Rücksprung gültig")
	}
	if ch.consume(a, purposeLogin, "", back) == consumed {
		t.Error("A nach dem Rücksprung erneut verbraucht")
	}
	// Ein danach ausgegebenes Token geht.
	fresh := ch.issue(purposeLogin, "", afterA)
	if !ch.valid(fresh, purposeLogin, "", afterA) || ch.consume(fresh, purposeLogin, "", afterA) != consumed {
		t.Error("ein neues Token nach dem Aufräumen gilt nicht")
	}
}

// TestChallengeConsumedFull: Bei 10 000 Einträgen wird nichts mehr
// verbraucht – consumeFull, kein Erfolg (Entwurf §7); ein schon verbrauchtes
// oder ungültiges Token bleibt auch bei voller Menge consumeRefused (der
// Aufrufer zählt es als Fehlschlag). Sobald welche ablaufen, wieder.
func TestChallengeConsumedFull(t *testing.T) {
	ch := newTestChallenges()
	var first string
	for i := range maxConsumed {
		now := challengeNow.Add(time.Duration(i%2) * time.Minute)
		tok := ch.issue(purposeLogin, "", now)
		if i == 1 {
			first = tok // läuft eine Minute später ab als die Hälfte
		}
		if ch.consume(tok, purposeLogin, "", now) != consumed {
			t.Fatalf("Eintrag %d nicht verbraucht", i)
		}
	}
	if n := consumedLen(ch); n != maxConsumed {
		t.Fatalf("%d Einträge, erwartet %d", n, maxConsumed)
	}
	later := challengeNow.Add(time.Minute)
	tok := ch.issue(purposeLogin, "", later)
	if got := ch.consume(tok, purposeLogin, "", later); got != consumeFull {
		t.Fatalf("volle Menge: %v, erwartet consumeFull", got)
	}
	if got := ch.consume(first, purposeLogin, "", later); got != consumeRefused {
		t.Errorf("verbrauchtes Token bei voller Menge: %v, erwartet consumeRefused", got)
	}
	if got := ch.consume(tok, purposeRegister, "", later); got != consumeRefused {
		t.Errorf("Token mit falschem Zweck bei voller Menge: %v, erwartet consumeRefused", got)
	}
	if consumedLen(ch) != maxConsumed {
		t.Error("die volle Menge ist gewachsen")
	}
	// Die Hälfte der Einträge läuft ab: Platz wird frei.
	afterHalf := challengeNow.Add(challengeTTL)
	if ch.consume(tok, purposeLogin, "", afterHalf) != consumed {
		t.Error("nach dem Ablauf der Hälfte nicht verbraucht")
	}
	if n := consumedLen(ch); n != maxConsumed/2+1 {
		t.Errorf("%d Einträge, erwartet %d", n, maxConsumed/2+1)
	}
}
