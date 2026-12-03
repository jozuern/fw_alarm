package web

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"
)

// Speicher für Rümpfe (Prüfung C-1): Jeder Rumpf wird ganz gelesen, BEVOR
// Token, Sitzung oder Link geprüft sind – das geht nicht anders, das Token
// der Box steht im Rumpf. Ohne Grenze hielte ein Angreifer mit ein paar
// tausend Verbindungen, die je fast 64 kB senden und dann schweigen, so
// viel Speicher fest, dass der Dienst an MemoryMax stirbt (und nach jedem
// Neustart wieder). Darum:
//
//   - Alle Rümpfe, die gerade gelesen oder ausgewertet werden, belegen
//     zusammen höchstens bodyBudgetBytes (16 MiB – weit unter GOMEMLIMIT
//     200 MiB). Jeder belegt, was er braucht: seine angekündigte Länge
//     (ohne Angabe, chunked: die Obergrenze 64 kB).
//   - Wer einmal liest, hat dafür höchstens bodyReadTimeout (10 s); wer
//     danach noch nicht fertig ist, wird getrennt und gibt frei.
//   - Ein großer Rumpf (über smallBody) bekommt nur, was frei ist, ohne
//     den Rückhalt bodyReserveBytes – und wartet nicht: sonst sofort 503
//     mit "Connection: close".
//   - Ein kleiner Rumpf (höchstens smallBody = 8 kB – jeder echte Rumpf
//     hier: Status-Push, Poll, Quittung und Liste der Box, „Alarm an alle“,
//     Entwarnung, Anmeldung, Kurzbefehl-Link sind wenige hundert Bytes)
//     darf auch den Rückhalt nehmen und wartet bis zu bodyWaitSmall
//     (1 s – die Box gibt nach 4 s auf, dazu kommt die Frist ihrer
//     Änderung von 1,5 s), bis etwas frei wird.
//
// Warum kein eigener Rückhalt für angemeldete Aufrufe: Der Rumpf wird vor
// jeder Prüfung gelesen – das Token der Box steht darin, eine Sitzung ließe
// sich zwar am Cookie erkennen, die Box aber hätte nichts davon. Wer den
// Alarmweg blockieren will, muss so den Rückhalt von 4 MiB mit kleinen,
// angekündigten Rümpfen füllen (über 500 Verbindungen gleichzeitig, jede
// nach 10 s getrennt) – nur das braucht einen Angreifer mit vielen
// Verbindungen, gegen den ohnehin Cloudflare vor dem Server steht. Große
// Rümpfe, mit denen ein paar hundert Verbindungen bisher reichten, kommen
// an den Rückhalt nie heran.
const (
	bodyBudgetBytes  = 16 << 20
	bodyReserveBytes = 4 << 20
	smallBody        = 8 << 10
)

// Fristen des Rumpfs (Variablen nur für die Tests).
var (
	bodyReadTimeout = 10 * time.Second
	bodyWaitSmall   = time.Second
)

// bodies ist der Speicher für Rümpfe des ganzen Programms (Variable nur für
// die Tests).
var bodies = newByteBudget(bodyBudgetBytes, bodyReserveBytes)

// byteBudget zählt belegte Bytes gegen eine Obergrenze total; reserve davon
// bleibt kleinen Belegungen vorbehalten.
type byteBudget struct {
	mu             sync.Mutex
	total, reserve int64
	used           int64
	freed          chan struct{} // wird bei jeder Freigabe geschlossen und ersetzt
}

func newByteBudget(total, reserve int64) *byteBudget {
	return &byteBudget{total: total, reserve: reserve, freed: make(chan struct{})}
}

// take belegt n Bytes, wenn frei; small darf den Rückhalt nehmen. Sonst
// liefert es den Kanal, der bei der nächsten Freigabe schließt.
func (b *byteBudget) take(n int64, small bool) (bool, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	limit := b.total
	if !small {
		limit -= b.reserve
	}
	if b.used+n <= limit {
		b.used += n
		return true, nil
	}
	return false, b.freed
}

// acquire belegt n Bytes; ist nichts frei, wartet es höchstens wait (0 =
// gar nicht) oder bis ctx endet. false = nicht belegt.
func (b *byteBudget) acquire(ctx context.Context, n int64, small bool, wait time.Duration) bool {
	ok, freed := b.take(n, small)
	if ok || wait <= 0 {
		return ok
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-freed:
		case <-timer.C:
			return false
		case <-ctx.Done():
			return false
		}
		if ok, freed = b.take(n, small); ok {
			return true
		}
	}
}

// release gibt n Bytes frei und weckt alle Wartenden.
func (b *byteBudget) release(n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= n
	close(b.freed)
	b.freed = make(chan struct{})
}

// inUse: belegte Bytes (für die Tests).
func (b *byteBudget) inUse() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// readBody liest den Rumpf von r (höchstens maxBody+1 Bytes – eins mehr
// heißt "zu groß") unter den Regeln oben. busy: kein Platz frei – die
// Anfrage ist mit 503 beantwortet. Der Speicher ist bis zum Aufruf von
// done belegt (der Aufrufer ruft es, sobald er den Rumpf zerlegt hat).
func readBody(w http.ResponseWriter, r *http.Request) (body []byte, done func(), busy bool, err error) {
	need := r.ContentLength + 1 // +1: das Byte, an dem "zu groß" auffiele
	if r.ContentLength < 0 {
		need = maxBody + 1
	}
	small, wait := need <= smallBody+1, time.Duration(0)
	if small {
		wait = bodyWaitSmall
	}
	if !bodies.acquire(r.Context(), need, small, wait) {
		// Den Rest nicht mehr abwarten: Sonst läse net/http beim Schließen
		// noch bis zu 256 kB davon – bis zur Frist der Anfrage (30 s), wenn
		// der Absender schweigt –, und die Verbindung bliebe so lange offen.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		w.Header().Set("Connection", "close")
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		return nil, nil, true, nil
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(bodyReadTimeout)) // nicht jede Verbindung kann das (Tests)
	body, err = readAtMost(io.LimitReader(r.Body, maxBody+1), int(need))
	if err == nil {
		// Danach wieder die Frist einer ganzen Anfrage: Läuft eine Frist ab,
		// während der Handler noch arbeitet, beendete net/http seinen
		// Kontext (Lesen im Hintergrund).
		_ = rc.SetReadDeadline(time.Now().Add(readTimeout))
	}
	return body, func() { bodies.release(need) }, false, err
}

// readAtMost liest r bis zum Ende in einen Puffer mit genau size Bytes
// Platz – nie mehr Speicher als belegt. Ist der Puffer voll, ehe r endet,
// liefert es ihn voll (der Aufrufer erkennt daran "zu groß").
func readAtMost(r io.Reader, size int) ([]byte, error) {
	b := make([]byte, 0, size)
	for len(b) < cap(b) {
		n, err := r.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if err == io.EOF {
			return b, nil
		}
		if err != nil {
			return b, err
		}
	}
	return b, nil
}
