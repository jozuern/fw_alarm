package web

import (
	"context"
	"errors"
	"sync"
	"time"

	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/store"
	"fwalarm/internal/webauthn"
)

// Nutzung der Passkeys im Speicher (Passkey-Spec §8.1, §16; Sicherheits-
// Durchsicht C-L1): Gelungene Anmeldungen schreiben passkeys.json nicht im
// Takt, und ein Klon wird auch erkannt, solange der Zähler noch nicht
// gesichert ist.
//
//   - Je Passkey der höchste angenommene Zähler (seit dem Start): Die
//     Prüfung rechnet mit dem größeren von ihm und dem gespeicherten Wert,
//     und eine Anmeldung gilt erst, wenn sie ihren Zähler hier eingetragen
//     hat (raiseSignCount) – von zwei Anmeldungen mit demselben Zähler gilt
//     so nur eine, auch wenn beide gegen denselben alten Stand geprüft
//     wurden.
//   - Je Passkey höchstens EIN Sichern der Nutzung unterwegs (touchPasskey);
//     was währenddessen dazukommt, sichert das nächste in einem Zug mit den
//     neuesten Werten. Unterwegs ist es, bis es wirklich gelandet oder
//     gescheitert ist – ohne Frist: Es wartet höchstens eine Goroutine je
//     Passkey.
//   - Je Absender und Konto höchstens passkeyLoginCap gelungene Anmeldungen
//     in passkeyLoginCapWindow (loginCapped): Darüber antwortet die
//     Anmeldung 503 busy, ohne zu prüfen und ohne zu zählen – das bremst nur
//     ein Skript, das mit einem gültigen Passkey im Takt anmeldet (Platte,
//     Sitzungen, Menge der verbrauchten Challenges), nie den Admin: Er hat
//     ein eigenes Konto, und so oft meldet sich kein Mensch an. Das Passwort
//     geht weiter.
//
// Alles nur im Speicher: Nach einem Neustart gilt wieder der gespeicherte
// Zähler (höchstens die letzten, noch nicht gesicherten Anmeldungen fehlen –
// das schwächt nur die Erkennung eines Klons über einen Neustart hinweg).

// Grenze der gelungenen Anmeldungen mit Passkey je Absender (ThrottleKey)
// und Konto. 20 je Minute: Kein Mensch meldet sich so oft an – auch nicht
// zehn Kollegen hinter derselben Adresse der Wache auf einmal –, ein Skript
// mit dutzenden je Sekunde schon.
const (
	passkeyLoginCap       = 20
	passkeyLoginCapWindow = 60 * time.Second
)

// passkeyLoginSenders: höchstens so viele Absender und Konten merkt sich die
// Grenze (wie die Bremsen: 500); darüber wird ein NEUER nicht gemerkt, also
// nicht begrenzt – nie ein Sammel-Zähler, den ein anderer füllen könnte.
// Füllen kann die Liste ohnehin nur, wer gültige Passkeys hat.
const passkeyLoginSenders = 500

// passkeyHighKept: Merkt sich die Liste der Zähler so viele Passkeys,
// vergisst sie vor dem nächsten die gelöschten (zwei Konten zu je 20 – das
// Doppelte, damit sie nicht bei jedem Eintrag aufräumt).
const passkeyHighKept = 4 * model.MaxPasskeysPerAccount

// passkeyLoginVerified ist ein Hebel nur für Tests (im Programm nil): Er
// läuft, wenn eine Anmeldung bestanden und ihre Challenge verbraucht hat,
// bevor sie ihren Zähler einträgt und die Sitzung anlegt.
var passkeyLoginVerified func(c *core.Core, id string)

// passkeyUse ist die Nutzung der Passkeys eines Core.
type passkeyUse struct {
	mu     sync.Mutex
	high   map[string]uint32      // Passkey-id → höchster angenommener Zähler
	touch  map[string]*touchQueue // Passkey-id → Sichern unterwegs
	logins map[string][]time.Time // Absender ‖ Konto → Zeiten gelungener Anmeldungen
}

// touchValues sind die Nutzungsdaten einer Anmeldung.
type touchValues struct {
	signCount   uint32
	backupState bool
	at          int64
}

// touchQueue: Ein Sichern ist unterwegs; next ist, was danach noch zu
// sichern ist (nil = nichts).
type touchQueue struct{ next *touchValues }

var passkeyUseByCore sync.Map // *core.Core → *passkeyUse

func passkeyUseFor(c *core.Core) *passkeyUse {
	if u, ok := passkeyUseByCore.Load(c); ok {
		return u.(*passkeyUse)
	}
	u, _ := passkeyUseByCore.LoadOrStore(c, &passkeyUse{
		high: map[string]uint32{}, touch: map[string]*touchQueue{}, logins: map[string][]time.Time{},
	})
	return u.(*passkeyUse)
}

// signCountFloor: der Zähler, gegen den eine Anmeldung des Passkeys id
// geprüft wird – der größere vom gespeicherten (stored) und vom höchsten
// seit dem Start angenommenen.
func (u *passkeyUse) signCountFloor(id string, stored uint32) uint32 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return max(stored, u.high[id])
}

// raiseSignCount trägt den Zähler cur einer bestandenen Anmeldung des
// Passkeys id ein (stored: der gespeicherte Zähler, gegen den sie geprüft
// wurde) – mit derselben Regel wie die Prüfung signCount, aber gegen den
// jetzt höchsten: 0 und 0 gilt (der Authenticator zählt nicht), sonst muss
// cur größer sein. false: Eine andere Anmeldung kam mit diesem oder einem
// höheren Zähler zuvor – dann gilt diese nicht.
func (u *passkeyUse) raiseSignCount(c *core.Core, id string, stored, cur uint32) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	floor := max(stored, u.high[id])
	if (floor != 0 || cur != 0) && cur <= floor {
		return false
	}
	if cur > u.high[id] {
		if _, known := u.high[id]; !known && len(u.high) >= passkeyHighKept {
			u.pruneHigh(c)
		}
		u.high[id] = cur
	}
	return true
}

// pruneHigh vergisst die Zähler gelöschter Passkeys.
func (u *passkeyUse) pruneHigh(c *core.Core) {
	pks, _ := c.Store.Passkeys()
	for id := range u.high {
		if _, there := pks.ByID(id); !there {
			delete(u.high, id)
		}
	}
}

// loginCapped: Hat der Absender who mit dem Konto role in den letzten
// passkeyLoginCapWindow schon passkeyLoginCap gelungene Anmeldungen?
func (u *passkeyUse) loginCapped(who, role string, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.recent(who+"\n"+role, now)) >= passkeyLoginCap
}

// noteLogin merkt sich eine gelungene Anmeldung des Absenders who mit dem
// Konto role.
func (u *passkeyUse) noteLogin(who, role string, now time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	key := who + "\n" + role
	times := u.recent(key, now)
	if _, known := u.logins[key]; !known && len(u.logins) >= passkeyLoginSenders {
		for k := range u.logins {
			if len(u.recent(k, now)) == 0 {
				delete(u.logins, k)
			}
		}
		if len(u.logins) >= passkeyLoginSenders {
			return
		}
	}
	u.logins[key] = append(times, now)
}

// recent: die Zeiten von key im Fenster bis now (ältere fallen fort; eine
// Zeit in der Zukunft – die Uhr sprang zurück – zählt mit). Unter u.mu.
func (u *passkeyUse) recent(key string, now time.Time) []time.Time {
	times := u.logins[key]
	i := 0
	for i < len(times) && !times[i].After(now.Add(-passkeyLoginCapWindow)) {
		i++
	}
	if i == len(times) {
		delete(u.logins, key)
		return nil
	}
	times = times[i:]
	u.logins[key] = times
	return times
}

// touchBusyFor: Ist das Sichern der Nutzung des Passkeys id unterwegs?
func touchBusyFor(c *core.Core, id string) bool {
	u := passkeyUseFor(c)
	u.mu.Lock()
	defer u.mu.Unlock()
	_, busy := u.touch[id]
	return busy
}

// touchNeeded: Muss die Anmeldung a mit dem Eintrag e (Stand vor der
// Anmeldung) ihre Nutzung zur Zeit now sichern? Immer, wenn sich Zähler
// oder backup_state ändern (der Zähler schützt vor Klonen) – touchPasskey
// fasst das zusammen. Ohne Zähler (0 und 0, wie iCloud) und mit gleichem
// backup_state ändert sich nur last_used_at: Das wird höchstens alle
// passkeyTouchEvery Sekunden gesichert und nicht, solange ein Sichern für
// diesen Passkey unterwegs ist. Ein last_used_at in der Zukunft (die Uhr
// sprang zurück) wird gesichert.
func touchNeeded(c *core.Core, e model.Passkey, a webauthn.Assertion, now int64) bool {
	if a.SignCount != 0 || e.SignCount != 0 || a.BackupState != e.BackupState {
		return true
	}
	if e.LastUsedAt <= now && now-e.LastUsedAt < passkeyTouchEvery {
		return false
	}
	return !touchBusyFor(c, e.ID)
}

// touchPasskey sichert nebenher (Core.Bg) die Nutzung des Passkeys id:
// Zähler und backup_state aus a, last_used_at = at (Passkey-Spec §5.1
// Schritt 6). Ist schon ein Sichern für ihn unterwegs, startet nichts
// Neues: Die Werte warten, und dasselbe Sichern schreibt sie danach in
// einem Zug (der Zähler nie kleiner als ein schon wartender). Gibt es den
// Passkey nicht mehr, wird nichts geschrieben. Im Notbetrieb wird nichts
// Festes gesichert (ErrEmergency, still), nach Close ebenso (ErrDropped).
// Alles andere steht im Journal – höchstens einmal je Minute.
func touchPasskey(c *core.Core, id string, a webauthn.Assertion, at int64) {
	u := passkeyUseFor(c)
	v := touchValues{signCount: a.SignCount, backupState: a.BackupState, at: at}
	u.mu.Lock()
	if q, busy := u.touch[id]; busy {
		if q.next != nil {
			v.signCount = max(v.signCount, q.next.signCount)
			if q.next.at > v.at {
				v.at, v.backupState = q.next.at, q.next.backupState
			}
		}
		q.next = &v
		u.mu.Unlock()
		return
	}
	u.touch[id] = &touchQueue{}
	u.mu.Unlock()

	c.Bg.Go("Passkey: Nutzung sichern", func() {
		done := false
		defer func() {
			if !done { // Laufzeitfehler (Bg fängt ihn): nicht ewig „unterwegs“
				u.mu.Lock()
				delete(u.touch, id)
				u.mu.Unlock()
			}
		}()
		for {
			saveTouchFunc(c, id, v)
			u.mu.Lock()
			q := u.touch[id]
			if q.next == nil {
				delete(u.touch, id)
				u.mu.Unlock()
				done = true
				return
			}
			v, q.next = *q.next, nil
			u.mu.Unlock()
		}
	})
}

// saveTouch schreibt die Nutzung v des Passkeys id und wartet, bis das
// Sichern gelandet oder gescheitert ist (ohne Frist; touchPasskey).
// saveTouchFunc: saveTouch, im Test austauschbar.
var saveTouchFunc = saveTouch

func saveTouch(c *core.Core, id string, v touchValues) {
	err := c.Store.UpdatePasskeys(context.Background(), func(d *model.Passkeys) error {
		if !d.Touch(id, v.signCount, v.backupState, v.at) {
			return errPasskeyGone
		}
		return nil
	}, nil)
	switch {
	case err == nil, errors.Is(err, errPasskeyGone), errors.Is(err, store.ErrEmergency), errors.Is(err, store.ErrDropped):
		return
	}
	c.WarnRarely("passkey-touch", "Passkey: Nutzung nicht gesichert", "err", err)
}
