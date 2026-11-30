package app

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"fwalarm/internal/bg"
	"fwalarm/internal/clock"
)

// Fristen beim Beenden (Spec §6.4, §13: TimeoutStopSec=60). Zusammen
// höchstens 40 s + 2 s + 10 s – systemd beendet den Prozess erst nach 60 s
// hart.
const (
	// stopLimit: So lange dürfen ein laufender Prüf-Lauf, offene Anfragen
	// (darunter ein laufender "Alarm an alle") und alles in Core.Bg
	// (Meldungen nach der Antwort) zusammen zu Ende laufen.
	stopLimit = 40 * time.Second
	// lateLimit: Nach stopLimit wird HTTP hart geschlossen; ein Handler, der
	// dann noch läuft (der Versand hängt nicht an der Verbindung), wird so
	// lange abgewartet. Was er danach noch schreibt, lehnt die geschlossene
	// Ablage ab – nie ein Schreiben nach Close.
	lateLimit = 2 * time.Second
	// closeLimit: Ablage schließen (alles Ausstehende sichern).
	closeLimit = 10 * time.Second
)

// httpStopper ist, was das Beenden vom http.Server braucht.
type httpStopper interface {
	Shutdown(ctx context.Context) error
	Close() error
}

// drainParts: was beim Beenden zu Ende laufen darf.
type drainParts struct {
	clk      clock.Clock
	log      *slog.Logger
	watch    <-chan struct{} // schließt, wenn der Prüf-Lauf fort ist (er bricht schon ab)
	srv      httpStopper
	handlers *inflight
	bg       *bg.Group
}

// drain lässt beim Beenden zu Ende laufen, was läuft – zusammen höchstens
// stopLimit (auf p.clk): HTTP nimmt sofort keine neuen Verbindungen mehr an
// (srv.Shutdown beginnt gleich, offene Anfragen laufen zu Ende), daneben
// endet der Prüf-Lauf; dann die laufenden Handler und die Arbeit nebenher
// (Core.Bg – auch die, die eine Anfrage eben noch angestoßen hat). Ist die
// Frist um, wird HTTP hart geschlossen und ein noch laufender Handler
// höchstens lateLimit abgewartet. true = alles rechtzeitig fertig.
func drain(p drainParts) bool {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	limit := p.clk.After(stopLimit)
	go func() {
		select {
		case <-limit:
			cancel()
		case <-ctx.Done():
		}
	}()

	// Zuerst: keine neuen Verbindungen – nicht erst, wenn der Prüf-Lauf fort
	// ist (er kann bis zur Frist brauchen).
	shut := make(chan error, 1)
	go func() { shut <- p.srv.Shutdown(ctx) }()
	ok := waitIdle(ctx, func() <-chan struct{} { return p.watch })
	if !ok {
		p.log.Warn("Prüf-Lauf nach der Frist nicht beendet", "frist", stopLimit)
	}
	if err := <-shut; err != nil { // endet spätestens mit ctx (Frist)
		if ok {
			p.log.Warn("offene Anfragen nach der Frist abgebrochen", "frist", stopLimit, "err", err)
		}
		ok = false
	}
	if ok && !waitIdle(ctx, p.handlers.idle) {
		ok = false
		p.log.Warn("Anfragen nach der Frist nicht beendet", "frist", stopLimit)
	}
	if ok && !waitIdle(ctx, p.bg.Idle) {
		ok = false
		p.log.Warn("Arbeit nebenher nach der Frist nicht beendet – sie wird nicht mehr gesichert", "frist", stopLimit)
	}
	if ok {
		return true
	}
	_ = p.srv.Close() // hart schließen; ein Fehler dabei ändert nichts mehr
	late, stop := context.WithCancel(context.Background())
	defer stop()
	after := p.clk.After(lateLimit)
	go func() {
		select {
		case <-after:
			stop()
		case <-late.Done():
		}
	}()
	if !waitIdle(late, p.handlers.idle) {
		p.log.Error("Handler laufen nach der Frist weiter – was sie noch schreiben, wird nicht mehr gesichert",
			"nachfrist", lateLimit)
	}
	return false
}

// waitIdle wartet, bis idle() einen Kanal liefert, der geschlossen ist und
// es nach dem Warten noch derselbe ist (keine neue Arbeit dazwischen) – oder
// ctx endet (false).
func waitIdle(ctx context.Context, idle func() <-chan struct{}) bool {
	for {
		ch := idle()
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		}
		if idle() == ch {
			return true
		}
	}
}

// inflight zählt die laufenden Handler: srv.Close beendet die Verbindungen,
// nicht die Handler – das Beenden wartet deshalb selbst auf sie.
type inflight struct {
	mu      sync.Mutex
	running int
	idleCh  chan struct{} // geschlossen, solange keiner läuft
}

func newInflight() *inflight {
	ch := make(chan struct{})
	close(ch)
	return &inflight{idleCh: ch}
}

// wrap zählt jede Anfrage an h, solange ihr Handler läuft (auch wenn er mit
// einem Laufzeitfehler endet).
func (f *inflight) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		if f.running == 0 {
			f.idleCh = make(chan struct{})
		}
		f.running++
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			f.running--
			if f.running == 0 {
				close(f.idleCh)
			}
			f.mu.Unlock()
		}()
		h.ServeHTTP(w, r)
	})
}

// idle: ein Kanal, der schließt, sobald kein Handler mehr läuft.
func (f *inflight) idle() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.idleCh
}
