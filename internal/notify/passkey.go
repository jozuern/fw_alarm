package notify

import (
	"context"
	"strconv"
	"sync"
	"time"

	"fwalarm/internal/core"
	"fwalarm/internal/model"
	"fwalarm/internal/textde"
)

// KindPasskeyChanged: ein Passkey wurde angelegt oder entfernt
// (Passkey-Spec §11) – ab Werk an und leise, anders als die übrigen neuen
// Arten: Es kommt selten vor und ist genau das, was ein Admin erfahren will.
const KindPasskeyChanged = "passkey_changed"

// passkeyNoticeWindow: je Konto höchstens eine Meldung zu Passkeys in
// diesem Abstand (Sicherheits-Durchsicht C-L2) – sonst könnte das
// Lese-Konto mit Anlegen und Löschen im Takt die Handys von Admin und
// Stellvertreter fluten (und Bark/APNs drosselten dann womöglich auch
// „Box OFFLINE“ an denselben Key). Die erste Änderung meldet sich sofort,
// was danach im Fenster kommt, gesammelt, sobald es vorbei ist
// (FlushPasskeyNotices jede Minute im Prüf-Lauf, auch bei
// check_interval_seconds = 0) – oder, falls die nächste Änderung früher
// kommt, in deren Meldung („Davor …“). Nur ein Beenden des Servers
// verliert Gesammeltes (es liegt nur im Speicher).
const passkeyNoticeWindow = 10 * time.Minute

// passkeyNotices: je Konto das laufende Fenster.
type passkeyNotices struct {
	mu       sync.Mutex
	accounts map[string]*passkeyWindow
}

// passkeyWindow: Fenster eines Kontos – seit wann (from), bis wann (until),
// wie viele Änderungen seitdem noch nicht gemeldet sind (pending) und wie
// die letzte davon lautet (last).
type passkeyWindow struct {
	from, until time.Time
	pending     int
	last        string
}

var passkeyNoticesByCore sync.Map // *core.Core → *passkeyNotices

func passkeyNoticesFor(c *core.Core) *passkeyNotices {
	if n, ok := passkeyNoticesByCore.Load(c); ok {
		return n.(*passkeyNotices)
	}
	n, _ := passkeyNoticesByCore.LoadOrStore(c, &passkeyNotices{accounts: map[string]*passkeyWindow{}})
	return n.(*passkeyNotices)
}

// open: Läuft für das Konto ein Fenster bis now? Eines, das mehr als
// passkeyNoticeWindow in der Zukunft endet (die Uhr sprang zurück), gilt
// als vorbei.
func (w *passkeyWindow) open(now time.Time) bool {
	return w != nil && now.Before(w.until) && w.until.Sub(now) <= passkeyNoticeWindow
}

// PasskeyNotice meldet, dass ein Passkey des Kontos account ("admin" |
// "readonly") mit dem Namen label angelegt (added) oder entfernt wurde, von
// wem (by) und von welcher Adresse (ip). Läuft nebenher (Core.Bg), nachdem
// die Änderung gesichert ist; das Ergebnis hat keine Folge (wie bei den
// Meldungen zur Anmeldung). Läuft für das Konto schon ein Fenster, wird
// die Änderung nur gezählt (passkeyNoticeWindow); ist die Art abgeschaltet,
// geschieht nichts.
func PasskeyNotice(c *core.Core, added bool, account, label, by, ip string) {
	what := "entfernt"
	if added {
		what = "angelegt"
	}
	if len(by) > userBytes {
		by = by[:userBytes]
	}
	from := by
	if ip != "" {
		from += ", " + ip
	}
	if !passkeyNoticesOn(c) {
		return // abgeschaltet: kein Fenster, das nach dem Einschalten aufhielte
	}
	now := c.Clock.Now()
	n := passkeyNoticesFor(c)
	n.mu.Lock()
	if w := n.accounts[account]; w.open(now) {
		w.pending++
		w.last = "Passkey '" + label + "' " + what + " von " + from
		n.mu.Unlock()
		return
	}
	text := "Passkey '" + label + "' fuer " + accountName(account) + " " + what + " (von " + from + ")."
	if w := n.accounts[account]; w != nil && w.pending > 0 {
		// Das Fenster ist vorbei, gesammelt hat noch niemand: mit dieser
		// Meldung hinaus, nie still verloren.
		text += " Davor " + w.summary(account, c.Cfg().Location())
	}
	n.accounts[account] = &passkeyWindow{from: now, until: now.Add(passkeyNoticeWindow)}
	n.mu.Unlock()
	sendPasskeyNotice(c, now, text)
}

// FlushPasskeyNotices meldet je Konto gesammelt, was in einem abgelaufenen
// Fenster noch nicht gemeldet ist, und öffnet damit ein neues Fenster; ein
// abgelaufenes Fenster ohne Offenes fällt weg, ebenso eines, solange die
// Art abgeschaltet ist (dann wird nichts gemeldet und kein Fenster hält
// die nächste Änderung auf). Für den Prüf-Lauf, jede Minute.
func FlushPasskeyNotices(c *core.Core) {
	now := c.Clock.Now()
	loc := c.Cfg().Location()
	on := passkeyNoticesOn(c)
	n := passkeyNoticesFor(c)
	var texts []string
	n.mu.Lock()
	for _, account := range []string{"admin", "readonly"} {
		w := n.accounts[account]
		switch {
		case w == nil || w.open(now):
			continue
		case w.pending == 0 || !on: // abgeschaltet: verworfen, kein neues Fenster
			delete(n.accounts, account)
			continue
		}
		texts = append(texts, w.summary(account, loc))
		n.accounts[account] = &passkeyWindow{from: now, until: now.Add(passkeyNoticeWindow)}
	}
	n.mu.Unlock()
	for _, text := range texts {
		sendPasskeyNotice(c, now, text)
	}
}

// summary: das Gesammelte eines Fensters (pending > 0) als Satz.
func (w *passkeyWindow) summary(account string, loc *time.Location) string {
	what := strconv.Itoa(w.pending) + " weitere Passkey-Aenderungen"
	if w.pending == 1 {
		what = "1 weitere Passkey-Aenderung"
	}
	return what + " fuer " + accountName(account) + " seit " + w.from.In(loc).Format("15:04") + " (zuletzt: " + w.last + ")."
}

// passkeyNoticesOn: Die Art ist eingeschaltet und ein Status-Key
// eingetragen (sonst meldete Send ohnehin nichts – off).
func passkeyNoticesOn(c *core.Core) bool {
	cfg := c.Cfg()
	return model.TrimPHP(cfg.BarkKeyStatus) != "" && resolve(cfg, source(c)).Types[KindPasskeyChanged].Enabled
}

// accountName: das Konto, wie die Meldung es nennt.
func accountName(account string) string {
	if account == "admin" {
		return "Admin"
	}
	return "Lese-Konto"
}

func sendPasskeyNotice(c *core.Core, now time.Time, text string) {
	ctx, cancel := context.WithTimeout(context.Background(), noticeLimit)
	defer cancel()
	Send(ctx, c, KindPasskeyChanged, "Dashboard: Passkey", textde.Stamp(now, c.Cfg().Location())+text, false)
}
