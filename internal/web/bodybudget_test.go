package web

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Speicher für Rümpfe (Prüfung C-1): große Belegungen nie im Rückhalt,
// kleine auch dort; Warten endet mit einer Freigabe, der Frist oder dem
// Kontext.
func TestByteBudget(t *testing.T) {
	b := newByteBudget(100, 40)
	ctx := context.Background()
	if !b.acquire(ctx, 60, false, 0) {
		t.Fatal("großer Rumpf außerhalb des Rückhalts abgelehnt")
	}
	if b.acquire(ctx, 1, false, 0) {
		t.Error("großer Rumpf nimmt den Rückhalt")
	}
	if !b.acquire(ctx, 40, true, 0) {
		t.Error("kleiner Rumpf bekommt den Rückhalt nicht")
	}
	if b.acquire(ctx, 1, true, 0) {
		t.Error("über die Obergrenze belegt")
	}
	start := time.Now()
	if b.acquire(ctx, 1, true, 50*time.Millisecond) || time.Since(start) < 40*time.Millisecond {
		t.Error("Warten ohne Freigabe: belegt oder nicht gewartet")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if b.acquire(cancelled, 1, true, time.Minute) {
		t.Error("beendeter Kontext: belegt")
	}
	got := make(chan bool, 1)
	go func() { got <- b.acquire(ctx, 30, true, 5*time.Second) }()
	time.Sleep(20 * time.Millisecond)
	b.release(40)
	if !<-got {
		t.Error("Wartender bekommt nach der Freigabe nichts")
	}
	if n := b.inUse(); n != 90 {
		t.Errorf("belegt %d, erwartet 90", n)
	}
}

// Halten viele Verbindungen fast volle 64-kB-Rümpfe fest, bleibt der
// Speicher begrenzt: Wer keinen Platz bekommt, erhält sofort 503 und wird
// getrennt; die Festhaltenden trennt die Lese-Frist. Kleine Anfragen – der
// Alarmweg – kommen währenddessen durch.
func TestBodyBudgetUnderFlood(t *testing.T) {
	oldBodies, oldRead, oldWait := bodies, bodyReadTimeout, bodyWaitSmall
	bodies, bodyReadTimeout, bodyWaitSmall = newByteBudget(1<<20, 256<<10), 3*time.Second, time.Second
	t.Cleanup(func() { bodies, bodyReadTimeout, bodyWaitSmall = oldBodies, oldRead, oldWait })

	rt := NewRouter(testCore(nil))
	rt.Handle("/api/status.php", func(w http.ResponseWriter, r *http.Request) {
		if f, ok := ParseForm(w, r); ok {
			Text(w, 200, "angenommen "+f.Get("device_id"))
		}
	})
	addr := serveTCP(t, rt)

	// 24 Verbindungen kündigen 64 kB an, senden ein Byte weniger und
	// schweigen. Platz außerhalb des Rückhalts: 768 kB = 11 davon.
	big := fmt.Sprintf("POST /api/status.php HTTP/1.1\r\nHost: x\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n",
		formType, maxBody)
	conns := make([]net.Conn, 24)
	for i := range conns {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if _, err := io.WriteString(conn, big+"a="+strings.Repeat("x", maxBody-3)); err != nil {
			t.Fatal(err)
		}
		conns[i] = conn
	}
	// Antworten sammeln, alle zugleich – vor Ablauf der Lese-Frist (3 s).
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
	if len(stalled) != 11 || refused != 13 {
		t.Fatalf("festgehalten %d, abgewiesen %d – erwartet 11 und 13", len(stalled), refused)
	}
	if n := bodies.inUse(); n > (1<<20)-(256<<10) {
		t.Errorf("belegt %d Bytes – mehr als außerhalb des Rückhalts frei ist", n)
	}

	// Eine kleine Anfrage (wie ein Status-Push der Box) kommt sofort durch.
	small := func() rawBodyAnswer {
		body := "token=x&device_id=box"
		return rawBody(t, addr, fmt.Sprintf("POST /api/status.php HTTP/1.1\r\nHost: x\r\nContent-Type: %s"+
			"\r\nContent-Length: %d\r\n\r\n", formType, len(body)), body, false)
	}
	start := time.Now()
	if a := small(); a.status != 200 || a.body != "angenommen box" {
		t.Errorf("kleine Anfrage während der Flut: %d %q", a.status, a.body)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("kleine Anfrage erst nach %v", d)
	}

	// Ist auch der Rückhalt voll, wartet eine kleine Anfrage, bis etwas frei
	// wird. Die Lese-Frist trennt die Festhaltenden nach 3 s.
	hold := int64(1<<20) - bodies.inUse()
	if !bodies.acquire(context.Background(), hold, true, 0) {
		t.Fatal("Rückhalt nicht belegbar")
	}
	time.AfterFunc(500*time.Millisecond, func() { bodies.release(hold) })
	if a := small(); a.status != 200 {
		t.Errorf("kleine Anfrage bei vollem Rückhalt: %d", a.status)
	}
	deadline := time.Now().Add(5 * time.Second)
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
