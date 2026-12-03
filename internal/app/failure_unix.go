//go:build !windows

package app

import (
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// markerNoFollow: Der Merker wird nie über einen Verweis geöffnet (Prüfung
// B-02) – liegt an seiner Stelle einer, scheitert das Öffnen (ELOOP).
const markerNoFollow = syscall.O_NOFOLLOW

// setMarkerTime setzt die Zeit des Merkers path, ohne einem Verweis zu
// folgen (an seiner Stelle träfe es den Verweis selbst, nie sein Ziel).
func setMarkerTime(path string, t time.Time) error {
	ts := unix.NsecToTimespec(t.UnixNano())
	return unix.UtimesNanoAt(unix.AT_FDCWD, path, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
}
