package app

import (
	"crypto/subtle"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"fwalarm/internal/clock"
)

// Zugriffsprotokoll (Spec §6.4) auf stdout (journald), eine Zeile je Anfrage:
//
//	<RFC 3339> "<METHODE> <Pfad ohne Query>" <Status> <ms>ms bridge=<0|1> "<User-Agent>"
//
// Nie die Query: Der Kurzbefehl-Link trägt dort geheime Tokens (t=, key=).
// Die Zeilen laufen über eine Warteschlange von accessQueue Zeilen; ist sie
// voll (die Ausgabe hängt), wird die Zeile verworfen – eine Anfrage wartet
// nie auf das Protokoll. Wie viele verworfen wurden, sagt die nächste Zeile,
// die hinausgeht. Die Selbst-Probe des Watchdogs steht nicht darin.

const (
	accessQueue = 1000
	// maxLogField: so viele Bytes von Pfad und User-Agent kommen höchstens
	// in die Zeile.
	maxLogField = 512
)

// probeHeader trägt die Kennung der Selbst-Probe (je Start zufällig): Nur
// Anfragen mit genau ihr fehlen im Protokoll – wer sie nicht kennt, kann
// sich nicht verstecken.
const probeHeader = "X-FW-Self-Probe"

type accessLog struct {
	out      io.Writer
	clk      clock.Clock
	loc      func() *time.Location
	probe    string
	lines    chan string
	dropped  atomic.Int64
	quit     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

// newAccessLog startet das Protokoll nach out; loc liefert die Zeitzone der
// Zeilen (die der Konfiguration), probe die Kennung der Selbst-Probe.
func newAccessLog(out io.Writer, clk clock.Clock, loc func() *time.Location, probe string) *accessLog {
	a := &accessLog{out: out, clk: clk, loc: loc, probe: probe,
		lines: make(chan string, accessQueue), quit: make(chan struct{}), done: make(chan struct{})}
	go a.run()
	return a
}

// run schreibt die Zeilen, bis stop kommt; dann noch, was in der
// Warteschlange steht. Schreibfehler werden nicht ausgewertet: Es gäbe
// keinen anderen Weg, sie zu melden.
func (a *accessLog) run() {
	defer close(a.done)
	write := func(line string) {
		if n := a.dropped.Swap(0); n > 0 {
			_, _ = io.WriteString(a.out, "Zugriffsprotokoll: "+strconv.FormatInt(n, 10)+" Zeilen verworfen (Ausgabe zu langsam)\n")
		}
		_, _ = io.WriteString(a.out, line)
	}
	for {
		select {
		case line := <-a.lines:
			write(line)
		case <-a.quit:
			for {
				select {
				case line := <-a.lines:
					write(line)
				default:
					if n := a.dropped.Swap(0); n > 0 {
						_, _ = io.WriteString(a.out, "Zugriffsprotokoll: "+strconv.FormatInt(n, 10)+" Zeilen verworfen (Ausgabe zu langsam)\n")
					}
					return
				}
			}
		}
	}
}

// stop beendet das Protokoll: Was noch in der Warteschlange steht, geht
// hinaus – gewartet wird darauf höchstens wait (hängt die Ausgabe, bleibt
// es dort). Zeilen danach werden verworfen. Mehrfach rufbar.
func (a *accessLog) stop(wait time.Duration) {
	a.stopOnce.Do(func() { close(a.quit) })
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-a.done:
	case <-timer.C:
	}
}

// push legt eine Zeile in die Warteschlange; voll = verworfen und gezählt.
func (a *accessLog) push(line string) {
	select {
	case <-a.quit:
		a.dropped.Add(1)
		return
	default:
	}
	select {
	case a.lines <- line:
	default:
		a.dropped.Add(1)
	}
}

// wrap schreibt eine Zeile je Anfrage an h – auch wenn h mit einem
// Laufzeitfehler endet (der Router hat dann schon 500 geantwortet bzw. die
// Verbindung abgebrochen).
func (a *accessLog) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.isProbe(r) {
			h.ServeHTTP(w, r)
			return
		}
		start := a.clk.Now()
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			status := sw.status
			if status == 0 {
				status = http.StatusOK
			}
			bridge := "0"
			if len(r.Header.Values("X-FW-Bridge")) > 0 {
				bridge = "1"
			}
			ms := a.clk.Now().Sub(start).Milliseconds()
			a.push(fmt.Sprintf("%s \"%s %s\" %d %dms bridge=%s \"%s\"\n",
				start.In(a.loc()).Format(time.RFC3339), logField(r.Method), logField(r.URL.EscapedPath()),
				status, max(0, ms), bridge, logField(r.UserAgent())))
		}()
		h.ServeHTTP(sw, r)
	})
}

// isProbe: trägt die Anfrage die Kennung der Selbst-Probe?
func (a *accessLog) isProbe(r *http.Request) bool {
	v := r.Header.Get(probeHeader)
	return v != "" && a.probe != "" && subtle.ConstantTimeCompare([]byte(v), []byte(a.probe)) == 1
}

// logField macht einen Wert der Anfrage zeilensicher: höchstens maxLogField
// Bytes, Anführungszeichen und Backslash maskiert, Steuerzeichen und
// ungültiges UTF-8 als \xNN – eine Anfrage kann keine Zeile vortäuschen.
func logField(s string) string {
	if len(s) > maxLogField {
		s = s[:maxLogField]
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size <= 1, r < 0x20, r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// statusWriter merkt sich den Status der Antwort.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 && code >= 200 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap gibt http.ResponseController den eigentlichen Writer (Flush).
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
