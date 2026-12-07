package dashapi

import (
	"sync"
	"time"

	"fwalarm/internal/core"
)

// Grenze der Anlagen von Passkeys (Sicherheits-Durchsicht C-L2): je
// Absender (web.ThrottleKey) und Konto höchstens passkeyRegisterCap neue
// Passkeys in passkeyRegisterCapWindow. Darüber 429 too_many – bei den
// Optionen vor dem Passwort (kein Versuch verbraucht), bei der Anlage vor
// der Prüfung. Sonst könnte das Lese-Konto mit Anlegen und Löschen im Takt
// Verlauf und Platte füllen (Löschen braucht kein Passwort, und die
// Passwortprüfung der Anlage nimmt ihren Versuch zurück). Kein Mensch legt
// in einer Stunde zehn Passkeys an; das Konto des Admins hat seine eigene
// Grenze, ein Kollege trifft sie nie. Nur im Speicher (ein Neustart beginnt
// von vorn).
const (
	codeTooMany              = "too_many" // 429: zu viele neue Passkeys von diesem Absender
	passkeyRegisterCap       = 10
	passkeyRegisterCapWindow = time.Hour
)

// passkeyRegisterSenders: höchstens so viele Absender und Konten merkt sich
// die Grenze (wie die Bremsen: 500); darüber wird ein NEUER nicht gemerkt,
// also nicht begrenzt – nie ein Sammel-Zähler, den ein anderer füllen
// könnte. Füllen kann die Liste ohnehin nur, wer angemeldet ist und das
// Passwort seines Kontos kennt.
const passkeyRegisterSenders = 500

type passkeyRegistrations struct {
	mu    sync.Mutex
	times map[string][]time.Time // Absender ‖ Konto → Zeiten der Anlagen
}

var passkeyRegistrationsByCore sync.Map // *core.Core → *passkeyRegistrations

func registrationsFor(c *core.Core) *passkeyRegistrations {
	if r, ok := passkeyRegistrationsByCore.Load(c); ok {
		return r.(*passkeyRegistrations)
	}
	r, _ := passkeyRegistrationsByCore.LoadOrStore(c, &passkeyRegistrations{times: map[string][]time.Time{}})
	return r.(*passkeyRegistrations)
}

// capped: Hat der Absender who für das Konto role in den letzten
// passkeyRegisterCapWindow schon passkeyRegisterCap Passkeys angelegt?
func (p *passkeyRegistrations) capped(who, role string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.recent(who+"\n"+role, now)) >= passkeyRegisterCap
}

// note merkt sich eine Anlage des Absenders who für das Konto role.
func (p *passkeyRegistrations) note(who, role string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := who + "\n" + role
	times := p.recent(key, now)
	if _, known := p.times[key]; !known && len(p.times) >= passkeyRegisterSenders {
		for k := range p.times {
			p.recent(k, now)
		}
		if len(p.times) >= passkeyRegisterSenders {
			return
		}
	}
	p.times[key] = append(times, now)
}

// recent: die Zeiten von key im Fenster bis now (ältere fallen fort; eine
// Zeit in der Zukunft – die Uhr sprang zurück – zählt mit). Unter p.mu.
func (p *passkeyRegistrations) recent(key string, now time.Time) []time.Time {
	times := p.times[key]
	i := 0
	for i < len(times) && !times[i].After(now.Add(-passkeyRegisterCapWindow)) {
		i++
	}
	if i == len(times) {
		delete(p.times, key)
		return nil
	}
	times = times[i:]
	p.times[key] = times
	return times
}
