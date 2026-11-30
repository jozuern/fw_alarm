//go:build !windows

package app

import (
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fwalarm/internal/clock"
)

// Meldungen an systemd über NOTIFY_SOCKET (ein Datagramm-Socket, ohne
// Bibliothek): READY=1, sobald listen offen ist, STOPPING=1 beim Beenden,
// WATCHDOG=1 nur, solange die Probe antwortet. Ohne NOTIFY_SOCKET nichts.
// Nur unter Unix (Windows kennt keine Datagramm-Sockets dieser Art) – läuft
// auf GitHub.
func TestSdNotify(t *testing.T) {
	dir, err := os.MkdirTemp("", "fws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "notify.sock")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	read := func(wait time.Duration) (string, bool) {
		t.Helper()
		buf := make([]byte, 256)
		if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
			t.Fatal(err)
		}
		n, _, err := conn.ReadFromUnix(buf)
		if err != nil {
			return "", false
		}
		return string(buf[:n]), true
	}

	// Ohne NOTIFY_SOCKET: nichts, kein Fehler.
	if err := newSdNotifier(func(string) string { return "" }).send("READY=1"); err != nil {
		t.Errorf("ohne NOTIFY_SOCKET: %v", err)
	}
	if msg, ok := read(50 * time.Millisecond); ok {
		t.Fatalf("ohne NOTIFY_SOCKET gesendet: %q", msg)
	}

	// Der Server: READY=1 nach dem Start, STOPPING=1 beim Beenden.
	t.Setenv("NOTIFY_SOCKET", sock)
	b := newBench(t)
	done, _ := b.start()
	if msg, ok := read(5 * time.Second); !ok || msg != "READY=1" {
		t.Fatalf("nach dem Start %q %v", msg, ok)
	}

	// WATCHDOG=1 nur, solange die Probe antwortet.
	clk := clock.NewFake(time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC))
	n := newSdNotifier(os.Getenv)
	p := newProbe("unix:"+b.http, "x")
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		runWatchdog(ctx, clk, slog.New(slog.DiscardHandler), p.ok, n.send)
	}()
	waitTimers(t, clk, 1)
	clk.Advance(30 * time.Second)
	if msg, ok := read(5 * time.Second); !ok || msg != "WATCHDOG=1" {
		t.Fatalf("Probe antwortet: %q %v", msg, ok)
	}

	if code, _, errOut := b.run("stop"); code != 0 {
		t.Fatalf("stop: %q", errOut)
	}
	if err := waitEnded(t, done); err != nil {
		t.Fatal(err)
	}
	if msg, ok := read(5 * time.Second); !ok || msg != "STOPPING=1" {
		t.Fatalf("beim Beenden %q %v", msg, ok)
	}
	waitTimers(t, clk, 1)
	clk.Advance(30 * time.Second)
	if msg, ok := read(500 * time.Millisecond); ok {
		t.Errorf("WATCHDOG, obwohl die Probe nicht antwortet: %q", msg)
	}
	cancel()
	<-ended
}
