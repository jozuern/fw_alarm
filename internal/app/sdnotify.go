package app

import (
	"net"
)

// Meldungen an systemd (Type=notify, sd_notify-Protokoll) – ohne
// Bibliothek: ein Datagramm an den Unix-Socket aus NOTIFY_SOCKET (beginnt
// er mit "@", ein abstrakter; Go setzt das selbst um). Ohne NOTIFY_SOCKET
// (von Hand gestartet, Tests, Windows) tut send nichts.

type sdNotifier struct {
	socket string // "" = kein systemd
}

// newSdNotifier liest NOTIFY_SOCKET über getenv (os.Getenv).
func newSdNotifier(getenv func(string) string) *sdNotifier {
	return &sdNotifier{socket: getenv("NOTIFY_SOCKET")}
}

// enabled: Läuft der Server unter systemd mit Type=notify?
func (n *sdNotifier) enabled() bool { return n != nil && n.socket != "" }

// send schickt state ("READY=1", "WATCHDOG=1", "STOPPING=1") an systemd.
func (n *sdNotifier) send(state string) error {
	if !n.enabled() {
		return nil
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: n.socket, Net: "unixgram"})
	if err != nil {
		return err
	}
	_, werr := conn.Write([]byte(state))
	cerr := conn.Close()
	if werr != nil {
		return werr
	}
	return cerr
}
