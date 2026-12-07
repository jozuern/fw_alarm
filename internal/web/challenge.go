package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"sync"
	"time"

	"fwalarm/internal/core"
)

// Challenges der Passkeys (Entwurf §7): kein Eintrag in einer Tabelle,
// sondern ein vom Server unterschriebenes Token, 42 Bytes, base64url ohne
// Auffüllung in den Optionen:
//
//	Version 0x01 (1) ‖ Zweck (1) ‖ Ablauf (8, Unix-Sekunden, big endian) ‖
//	Zufall (16) ‖ MAC (16)
//
// MAC = die ersten 16 Bytes von HMAC-SHA256 mit dem Schlüssel des Prozesses
// (beim ersten Gebrauch gewürfelt, nur im Speicher – ein Neustart macht
// alle offenen Challenges ungültig) über die ersten 26 Bytes plus Bindung.
// Bindung: bei der Anlage Schlüssel der Sitzung und Rolle
// (registrationBinding), bei der Anmeldung "".
//
// Einmalig: Verbraucht wird erst nach der geprüften Anlage bzw. Anmeldung
// (consume); die Menge „verbraucht“ hält je Zufallsteil den Ablauf und
// räumt beim Eintragen Abgelaufenes weg (ein Token, das nicht später
// abläuft als das späteste weggeräumte, gilt danach nie mehr – auch nach
// einem Rücksprung der Uhr nicht). Ab maxConsumed Einträgen wird
// nichts mehr verbraucht – jeder Erfolg scheitert dann (sichere Richtung;
// füllen kann die Menge nur, wer gültige Passkeys hat). Das ist dann die
// Last des Servers, kein Fehlversuch (consumeFull): Anmeldung und Anlage
// antworten 503 busy und zählen nichts – sonst sperrte ein Kollege, der mit
// seinem Passkey die Menge füllt, über die Bremse alle anderen samt
// Passwort aus.
// Kein Zustand je ausgegebenem Token: Wer nur Optionen abruft, füllt nichts.

// challengePurpose: der Zweck im Token – eine Challenge der Anlage taugt
// nicht für die Anmeldung und umgekehrt (Entwurf §13).
type challengePurpose byte

const (
	purposeLogin    challengePurpose = 'L'
	purposeRegister challengePurpose = 'R'
)

const (
	challengeTTL = 300 * time.Second // Face ID darf dauern
	maxConsumed  = 10000             // Einträge in der Menge „verbraucht“
)

const (
	challengeVersion   = 0x01
	challengeNonceLen  = 16
	challengeSignedLen = 2 + 8 + challengeNonceLen // Version ‖ Zweck ‖ Ablauf ‖ Zufall
	challengeMACLen    = 16
	challengeLen       = challengeSignedLen + challengeMACLen // 42
)

// challengeTextLen: Zeichen eines Tokens – 42 Bytes füllen 56 Zeichen
// genau, es gibt also keine Restbits und nur eine Schreibweise.
var challengeTextLen = base64.RawURLEncoding.EncodedLen(challengeLen)

// challenges: der Schlüssel des Prozesses und die Menge „verbraucht“.
type challenges struct {
	key [32]byte

	mu       sync.Mutex
	consumed map[[challengeNonceLen]byte]time.Time // Zufallsteil → Ablauf
	// prunedUpTo: der späteste Ablauf aller weggeräumten Einträge. Ein
	// Token, das nicht später abläuft, gilt nie mehr – es könnte ein
	// weggeräumtes, verbrauchtes sein, das nach einem Rücksprung der Uhr
	// wieder gültig aussähe. Preis: Nach einem Rücksprung um mehr als
	// challengeTTL scheitern Passkeys, bis die Uhr aufgeholt hat (sichere
	// Richtung; das Passwort geht weiter).
	prunedUpTo time.Time
}

// challengesByCore: eine Menge je Core (im Programm gibt es genau einen; in
// Tests hat jeder Prüfstand seinen eigenen Schlüssel).
var challengesByCore sync.Map // *core.Core → *challenges

func challengesFor(c *core.Core) *challenges {
	if ch, ok := challengesByCore.Load(c); ok {
		return ch.(*challenges)
	}
	fresh := &challenges{consumed: map[[challengeNonceLen]byte]time.Time{}}
	_, _ = rand.Read(fresh.key[:]) // crypto/rand.Read scheitert nie (Go ≥ 1.24 bricht sonst das Programm ab)
	ch, _ := challengesByCore.LoadOrStore(c, fresh)
	return ch.(*challenges)
}

// registrationBinding: die Bindung einer Challenge der Anlage an die
// Sitzung (sessionKey, SHA-256 der Sitzungs-ID) und die Rolle – eine
// Challenge einer fremden Sitzung oder des anderen Kontos gilt nicht.
func registrationBinding(sessionKey, role string) string {
	return sessionKey + "\n" + role
}

// issue gibt ein neues Token für Zweck p und Bindung binding aus, gültig
// bis now + challengeTTL.
func (ch *challenges) issue(p challengePurpose, binding string, now time.Time) string {
	var b [challengeLen]byte
	b[0] = challengeVersion
	b[1] = byte(p)
	binary.BigEndian.PutUint64(b[2:10], uint64(now.Add(challengeTTL).Unix()))
	_, _ = rand.Read(b[10:challengeSignedLen]) // scheitert nie, siehe challengesFor
	copy(b[challengeSignedLen:], ch.mac(b[:challengeSignedLen], binding))
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// valid: token ist genau so ausgegeben worden (Länge, Version, Zweck p,
// MAC über Bindung binding), noch nicht abgelaufen (now < Ablauf) und noch
// nicht verbraucht. Verbraucht nichts.
func (ch *challenges) valid(token string, p challengePurpose, binding string, now time.Time) bool {
	nonce, expiry, ok := ch.open(token, p, binding, now)
	if !ok {
		return false
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return !ch.usedLocked(nonce, expiry)
}

// usedLocked: das Token mit Zufallsteil nonce und Ablauf expiry ist
// verbraucht – in der Menge oder womöglich schon weggeräumt (unter mu).
func (ch *challenges) usedLocked(nonce [challengeNonceLen]byte, expiry time.Time) bool {
	if !expiry.After(ch.prunedUpTo) {
		return true
	}
	_, used := ch.consumed[nonce]
	return used
}

// consumeResult ist der Ausgang von consume.
type consumeResult int

const (
	// consumed: verbraucht – genau einmal je Token.
	consumed consumeResult = iota + 1
	// consumeRefused: ungültig (Form, Zweck, Bindung, Ablauf) oder schon
	// verbraucht – ein Fehlschlag des Absenders.
	consumeRefused
	// consumeFull: gültig und unverbraucht, aber die Menge „verbraucht“
	// ist auch nach dem Aufräumen voll – nichts verbraucht, kein Erfolg.
	// Die Schuld des Servers, nicht des Absenders: Der Aufrufer zählt es
	// nicht als Fehlversuch (sonst sperrte, wer mit gültigen Passkeys die
	// Menge füllt, alle anderen samt Passwort aus).
	consumeFull
)

func (r consumeResult) String() string {
	switch r {
	case consumed:
		return "consumed"
	case consumeRefused:
		return "consumeRefused"
	case consumeFull:
		return "consumeFull"
	}
	return "consumeResult(?)"
}

// consume verbraucht token – erst nach der geprüften Anlage bzw.
// Anmeldung. Es prüft selbst alles, was valid prüft (dem Aufrufer wird
// nichts geglaubt), deshalb braucht es Zweck und Bindung. consumed genau
// einmal je Token, auch bei gleichzeitigen Aufrufen. Ein ungültiges oder
// schon verbrauchtes Token ist consumeRefused – auch bei voller Menge (die
// Prüfung kommt vor dem Platz); consumeFull nur für ein gültiges,
// unverbrauchtes.
func (ch *challenges) consume(token string, p challengePurpose, binding string, now time.Time) consumeResult {
	nonce, expiry, ok := ch.open(token, p, binding, now)
	if !ok {
		return consumeRefused
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.usedLocked(nonce, expiry) {
		return consumeRefused
	}
	// Abgelaufene Einträge sind ohnehin ungültig (open prüft den Ablauf
	// vor der Menge) – weg damit, ihr Ablauf hebt prunedUpTo. Höchstens
	// maxConsumed Schritte.
	for n, exp := range ch.consumed {
		if !now.Before(exp) {
			delete(ch.consumed, n)
			if exp.After(ch.prunedUpTo) {
				ch.prunedUpTo = exp
			}
		}
	}
	if len(ch.consumed) >= maxConsumed {
		return consumeFull
	}
	ch.consumed[nonce] = expiry
	return consumed
}

// open prüft token ohne die Menge „verbraucht“: genau 56 Zeichen
// base64url ohne Auffüllung (strikt), Version, Zweck p, MAC über binding,
// now vor dem Ablauf. Liefert Zufallsteil und Ablauf.
func (ch *challenges) open(token string, p challengePurpose, binding string, now time.Time) (nonce [challengeNonceLen]byte, expiry time.Time, ok bool) {
	// Die Länge zuerst: Der Dekodierer überspringt Zeilenumbrüche (auch
	// strikt), und eine lange Eingabe wird so gar nicht erst dekodiert.
	if len(token) != challengeTextLen {
		return nonce, expiry, false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(b) != challengeLen {
		return nonce, expiry, false
	}
	if b[0] != challengeVersion || b[1] != byte(p) {
		return nonce, expiry, false
	}
	if !hmac.Equal(b[challengeSignedLen:], ch.mac(b[:challengeSignedLen], binding)) {
		return nonce, expiry, false
	}
	expiry = time.Unix(int64(binary.BigEndian.Uint64(b[2:10])), 0)
	if !now.Before(expiry) {
		return nonce, expiry, false
	}
	copy(nonce[:], b[10:challengeSignedLen])
	return nonce, expiry, true
}

// mac: die ersten 16 Bytes von HMAC-SHA256(Schlüssel, signed ‖ binding).
func (ch *challenges) mac(signed []byte, binding string) []byte {
	m := hmac.New(sha256.New, ch.key[:])
	m.Write(signed)
	m.Write([]byte(binding))
	return m.Sum(nil)[:challengeMACLen]
}
