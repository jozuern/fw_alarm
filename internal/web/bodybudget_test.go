package web

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Speicher für Rümpfe (Prüfung C-1): belegt wird nur, was frei ist – ohne
// Warten; Freigaben machen wieder Platz.
func TestByteBudget(t *testing.T) {
	b := newByteBudget(100)
	if !b.take(60) || !b.take(40) {
		t.Fatal("Belegung innerhalb der Obergrenze abgelehnt")
	}
	if b.take(1) {
		t.Error("über die Obergrenze belegt")
	}
	b.release(40)
	if b.take(41) {
		t.Error("mehr belegt als frei")
	}
	if !b.take(40) {
		t.Error("nach der Freigabe kein Platz")
	}
	if n := b.inUse(); n != 100 {
		t.Errorf("belegt %d, erwartet 100", n)
	}
}

// chunkedBody: body in der Form "Transfer-Encoding: chunked".
func chunkedBody(body string) string {
	return fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(body), body)
}

// Halten viele Verbindungen große Rümpfe fest und warten noch mehr mit
// angekündigten Rümpfen (8 kB, 64 kB, chunked), ohne ein Byte zu senden,
// kommt jeder kleine Rumpf sofort durch – mit Content-Length und chunked:
// Die ersten 8 kB eines Rumpfs belegen nichts, angekündigte Längen auch
// nicht. Nur wer über 8 kB hinaus sendet, während der Speicher voll ist,
// bekommt 503; die Lese-Frist trennt die Festhaltenden und gibt frei.
func TestBodyBudgetUnderFlood(t *testing.T) {
	const budget = 160 << 10
	oldBodies, oldRead := bodies, bodyReadTimeout
	bodies, bodyReadTimeout = newByteBudget(budget), 3*time.Second
	t.Cleanup(func() { bodies, bodyReadTimeout = oldBodies, oldRead })

	// srv.Close wartet nicht auf laufende Handler: Vor dem Zurücktauschen von
	// bodies müssen alle fertig sein (sonst ein Wettlauf, den -race meldet).
	var (
		mu      sync.Mutex
		closing bool
		running sync.WaitGroup
	)
	rt := NewRouter(testCore(nil))
	rt.Handle("/api/status.php", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if closing {
			mu.Unlock()
			Text(w, 503, "Test endet")
			return
		}
		running.Add(1)
		mu.Unlock()
		defer running.Done()
		if f, ok := ParseForm(w, r); ok {
			Text(w, 200, fmt.Sprintf("angenommen %s %d", f.Get("device_id"), len(f.Get("a"))))
		}
	})
	addr := serveTCP(t, rt)
	// Läuft nach dem Schließen der Verbindungen (später angemeldet, früher
	// ausgeführt) und vor dem Zurücktauschen.
	t.Cleanup(func() {
		mu.Lock()
		closing = true
		mu.Unlock()
		running.Wait()
	})
	dial := func(data string) net.Conn {
		t.Helper()
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if _, err := io.WriteString(conn, data); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	head := func(extra string) string {
		return "POST /api/status.php HTTP/1.1\r\nHost: x\r\nContent-Type: " + formType + "\r\n" + extra + "\r\n"
	}

	// 6 Verbindungen kündigen 64 kB an, senden ein Byte weniger und
	// schweigen. Jede braucht über die ersten 8 kB hinaus 56 kB – Platz ist
	// für höchstens zwei; wer keinen bekommt, erhält sofort 503.
	big := head(fmt.Sprintf("Content-Length: %d\r\n", maxBody)) + "a=" + strings.Repeat("x", maxBody-3)
	conns := make([]net.Conn, 6)
	for i := range conns {
		conns[i] = dial(big)
	}
	answers := make([]string, len(conns))
	var wg sync.WaitGroup
	for i, conn := range conns {
		wg.Go(func() {
			_ = conn.SetReadDeadline(time.Now().Add(700 * time.Millisecond))
			buf := make([]byte, 64)
			n, _ := conn.Read(buf)
			answers[i] = string(buf[:n])
		})
	}
	wg.Wait()
	var stalled []net.Conn
	refused := 0
	for i, a := range answers {
		switch {
		case a == "":
			stalled = append(stalled, conns[i])
		case strings.HasPrefix(a, "HTTP/1.1 503"):
			refused++
		default:
			t.Fatalf("unerwartete Antwort %q", a)
		}
	}
	if refused < 4 || len(stalled) > 2 {
		t.Fatalf("festgehalten %d, abgewiesen %d – erwartet höchstens 2 und mindestens 4", len(stalled), refused)
	}
	held := bodies.inUse()
	if held > budget {
		t.Fatalf("belegt %d Bytes – mehr als die Obergrenze", held)
	}
	// Den Rest füllen: Der Speicher ist jetzt sicher voll.
	rest := budget - held
	if !bodies.take(rest) {
		t.Fatal("Rest nicht belegbar")
	}

	// Viele Verbindungen kündigen Rümpfe an und senden nichts: Sie belegen
	// nichts.
	for range 40 {
		dial(head("Content-Length: 8192\r\n"))
		dial(head(fmt.Sprintf("Content-Length: %d\r\n", maxBody)))
		dial(head("Transfer-Encoding: chunked\r\n"))
	}
	time.Sleep(200 * time.Millisecond)
	if n := bodies.inUse(); n != budget {
		t.Errorf("angekündigte Rümpfe ohne Daten belegen %d Bytes", n-budget)
	}

	// Kleine Rümpfe (300 Bytes, wie ein Status-Push oder „Alarm an alle“)
	// kommen sofort durch, mit Content-Length und chunked; ebenso einer von
	// genau 8 kB.
	small := "device_id=box&a=" + strings.Repeat("x", 300-16)
	exact := "device_id=box&a=" + strings.Repeat("x", smallBody-16)
	for _, c := range []struct {
		name, head, body, want string
	}{
		{"300 Bytes", head(fmt.Sprintf("Content-Length: %d\r\n", len(small))), small, "angenommen box 284"},
		{"300 Bytes chunked", head("Transfer-Encoding: chunked\r\n"), chunkedBody(small), "angenommen box 284"},
		{"genau 8 kB", head(fmt.Sprintf("Content-Length: %d\r\n", len(exact))), exact,
			fmt.Sprintf("angenommen box %d", smallBody-16)},
		{"genau 8 kB chunked", head("Transfer-Encoding: chunked\r\n"), chunkedBody(exact),
			fmt.Sprintf("angenommen box %d", smallBody-16)},
	} {
		start := time.Now()
		if a := rawBody(t, addr, c.head, c.body, false); a.status != 200 || a.body != c.want {
			t.Errorf("%s bei vollem Speicher: %d %q", c.name, a.status, a.body)
		}
		if d := time.Since(start); d > 300*time.Millisecond {
			t.Errorf("%s erst nach %v", c.name, d)
		}
	}

	// Wer über 8 kB hinaus sendet, während der Speicher voll ist: sofort
	// 503 mit "Connection: close" – mit Content-Length und chunked.
	over := "device_id=box&a=" + strings.Repeat("x", smallBody)
	for _, c := range []struct{ name, head, body string }{
		{"8 kB + 16", head(fmt.Sprintf("Content-Length: %d\r\n", len(over))), over},
		{"8 kB + 16 chunked", head("Transfer-Encoding: chunked\r\n"), chunkedBody(over)},
	} {
		if a := rawBody(t, addr, c.head, c.body, true); a.status != 503 || !a.connClose || !a.closed {
			t.Errorf("%s bei vollem Speicher: %d close=%v closed=%v", c.name, a.status, a.connClose, a.closed)
		}
	}
	if n := bodies.inUse(); n != budget {
		t.Errorf("abgewiesene Rümpfe: belegt %d statt %d", n, budget)
	}

	// Ist wieder Platz, kommt auch ein großer Rumpf durch.
	bodies.release(rest)
	if a := rawBody(t, addr, head(fmt.Sprintf("Content-Length: %d\r\n", len(over))), over, false); a.status != 200 {
		t.Errorf("großer Rumpf mit Platz: %d %q", a.status, a.body)
	}

	// Die Lese-Frist (hier 3 s) trennt die Festhaltenden und gibt alles frei.
	deadline := time.Now().Add(6 * time.Second)
	for bodies.inUse() != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if n := bodies.inUse(); n != 0 {
		t.Errorf("nach der Lese-Frist noch %d Bytes belegt", n)
	}
	for _, c := range stalled {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 64)
		n, err := c.Read(buf)
		if n > 0 && !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 400") {
			t.Errorf("festgehaltene Verbindung nach der Frist: %q %v", buf[:n], err)
		}
	}
}

// Der Puffer wächst mit den Daten: Eine angekündigte Länge reserviert
// nichts, belegt wird erst, was über die ersten 8 kB hinaus ankommt – in
// Stücken, nie mehr als die Obergrenze des Rumpfs.
func TestReadBodyChargesReceivedBytes(t *testing.T) {
	oldBodies := bodies
	bodies = newByteBudget(1 << 20)
	t.Cleanup(func() { bodies = oldBodies })

	for _, c := range []struct {
		name   string
		size   int
		charge bool
	}{
		{"leer", 0, false},
		{"300 Bytes", 300, false},
		{"genau 8 kB", smallBody, false},
		{"8 kB + 1", smallBody + 1, true},
		{"64 kB", maxBody, true},
		{"64 kB + 1", maxBody + 1, true},
	} {
		body := strings.Repeat("x", c.size)
		r, _ := http.NewRequest(http.MethodPost, "/", trickle{strings.NewReader(body)})
		r.ContentLength = maxBody // angekündigt: das Höchste – reserviert nichts
		w := &recorder{header: http.Header{}}
		got, done, busy, err := readBody(w, r)
		if busy || err != nil {
			t.Fatalf("%s: busy=%v err=%v", c.name, busy, err)
		}
		want := min(c.size, maxBody+1)
		if len(got) != want || cap(got) > maxBody+1 || cap(got) > max(512, 2*want+1) {
			t.Errorf("%s: %d Bytes gelesen (Puffer %d), erwartet %d", c.name, len(got), cap(got), want)
		}
		charged := bodies.inUse()
		if (charged > 0) != c.charge || charged > int64(maxBody+1-smallBody) {
			t.Errorf("%s: belegt %d", c.name, charged)
		}
		if c.charge && charged < int64(want-smallBody-1) {
			t.Errorf("%s: belegt %d – weniger als über 8 kB hinaus ankam", c.name, charged)
		}
		done()
		if n := bodies.inUse(); n != 0 {
			t.Errorf("%s: nach done noch %d belegt", c.name, n)
		}
	}
}

// trickle liefert r in Häppchen von höchstens 1000 Bytes – wie das Netz.
type trickle struct{ r io.Reader }

func (t trickle) Read(b []byte) (int, error) { return t.r.Read(b[:min(len(b), 1000)]) }

// recorder: ein schlichter ResponseWriter für readBody.
type recorder struct {
	header http.Header
	status int
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return len(b), nil }
func (r *recorder) WriteHeader(s int)           { r.status = s }
