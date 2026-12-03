package web

import (
	"io"
	"net/http"
	"sync"
	"time"
)

// Speicher für Rümpfe (Prüfung C-1, neu gefasst nach der Nachprüfung):
// Jeder Rumpf wird ganz gelesen, BEVOR Token, Sitzung oder Link geprüft
// sind – das geht nicht anders, das Token der Box steht im Rumpf. Ohne
// Grenze hielte ein Angreifer mit ein paar tausend Verbindungen, die je
// fast 64 kB senden und dann schweigen, so viel Speicher fest, dass der
// Dienst an MemoryMax stirbt (und nach jedem Neustart wieder). Darum:
//
//   - Gezählt wird nur, was wirklich ankommt – nie die angekündigte Länge
//     (Content-Length), und der Puffer wächst mit den Daten. Wer einen
//     Rumpf ankündigt und nichts sendet, belegt nichts.
//   - Die ersten smallBody (8 kB) jedes Rumpfs liest der Server ohne
//     Zählung. Jeder echte Rumpf hier ist kleiner (Status-Push, Poll,
//     Quittung und Liste der Box, „Alarm an alle“, Entwarnung, Nachsendung,
//     Anmeldung, Kurzbefehl-Link: wenige hundert Bytes) – mit
//     Content-Length oder chunked. So ein Rumpf wartet nie und bekommt nie
//     503: Der Alarmweg berührt den Speicher für Rümpfe gar nicht. Sein
//     Speicher liegt in der Größenordnung dessen, was jede offene
//     Verbindung ohnehin kostet.
//   - Erst was darüber hinaus ankommt, belegt Platz aus bodyBudgetBytes
//     (16 MiB – weit unter GOMEMLIMIT 200 MiB), in Stücken von bodyChunk
//     (8 kB), bevor es gelesen wird. Ist für das nächste Stück kein Platz:
//     sofort 503 mit "Connection: close" (kein Warten).
//   - Wer liest, hat dafür höchstens bodyReadTimeout (10 s); wer danach
//     nicht fertig ist, wird getrennt und gibt frei. Belegtes wird auf
//     jedem Weg wieder frei.
//
// Was bleibt, ist die schiere Zahl offener Verbindungen (je bis zu 8 kB
// Rumpf plus Puffer von net/http) – davor steht Cloudflare.
const (
	bodyBudgetBytes = 16 << 20
	smallBody       = 8 << 10
	bodyChunk       = 8 << 10
	bodyFirstBuf    = 512 // erster Puffer eines Rumpfs; wächst mit den Daten
)

// bodyReadTimeout: Frist für das Lesen eines Rumpfs (Variable nur für die
// Tests).
var bodyReadTimeout = 10 * time.Second

// bodies ist der Speicher für Rümpfe des ganzen Programms (Variable nur für
// die Tests).
var bodies = newByteBudget(bodyBudgetBytes)

// byteBudget zählt belegte Bytes gegen eine Obergrenze total.
type byteBudget struct {
	mu          sync.Mutex
	total, used int64
}

func newByteBudget(total int64) *byteBudget { return &byteBudget{total: total} }

// take belegt n Bytes, wenn sie frei sind – sonst nichts (false).
func (b *byteBudget) take(n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used+n > b.total {
		return false
	}
	b.used += n
	return true
}

// release gibt n Bytes frei.
func (b *byteBudget) release(n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= n
}

// inUse: belegte Bytes (für die Tests).
func (b *byteBudget) inUse() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// readBody liest den Rumpf von r (höchstens maxBody+1 Bytes – eins mehr
// heißt "zu groß") unter den Regeln oben. busy: über 8 kB hinaus war kein
// Platz mehr – die Anfrage ist mit 503 beantwortet, nichts bleibt belegt.
// Sonst ist der Speicher bis zum Aufruf von done belegt (der Aufrufer ruft
// es, sobald er den Rumpf zerlegt hat).
func readBody(w http.ResponseWriter, r *http.Request) (body []byte, done func(), busy bool, err error) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(bodyReadTimeout)) // nicht jede Verbindung kann das (Tests)
	// Das Budget einmal festhalten: Freigegeben wird genau dort, wo genommen
	// wurde – auch wenn done erst später läuft (ein Test tauscht bodies aus).
	budget := bodies
	var taken int64
	release := func() { budget.release(taken) }
	src := io.LimitReader(r.Body, maxBody+1)
	// free: so viel Platz gibt es ohne Zählung – 8 kB und das eine Byte, an
	// dem sich zeigt, dass der Rumpf dort endet.
	const free = smallBody + 1
	b := make([]byte, 0, bodyFirstBuf)
	for {
		if len(b) == cap(b) {
			if cap(b) >= maxBody+1 {
				break // voll: zu groß, der Aufrufer sieht es an der Länge
			}
			size := min(2*cap(b), free)
			if cap(b) >= free {
				chunk := min(bodyChunk, maxBody+1-cap(b))
				if !budget.take(int64(chunk)) {
					release()
					// Den Rest nicht mehr abwarten: Sonst läse net/http beim
					// Schließen noch bis zu 256 kB davon – bis zur Frist der
					// Anfrage (30 s), wenn der Absender schweigt –, und die
					// Verbindung bliebe so lange offen.
					_ = rc.SetReadDeadline(time.Now())
					w.Header().Set("Connection", "close")
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(http.StatusServiceUnavailable)
					return nil, nil, true, nil
				}
				taken += int64(chunk)
				size = cap(b) + chunk
			}
			grown := make([]byte, len(b), size)
			copy(grown, b)
			b = grown
		}
		n, rerr := src.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			err = rerr
			break
		}
	}
	if err == nil {
		// Danach wieder die Frist einer ganzen Anfrage: Läuft eine Frist ab,
		// während der Handler noch arbeitet, beendete net/http seinen
		// Kontext (Lesen im Hintergrund).
		_ = rc.SetReadDeadline(time.Now().Add(readTimeout))
	}
	return b, release, false, err
}
