//go:build !windows

package app

import (
	"io/fs"
	"os"
	"syscall"
)

// ownerOf: Besitzer und Gruppe einer Datei.
func ownerOf(info fs.FileInfo) (uid, gid int, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

// copyOwner gibt path Besitzer und Gruppe der Datei info (edit-config läuft
// als root: Die Kopie gehörte sonst root, und der Dienst könnte die
// Konfiguration nicht mehr lesen). Gehört sie schon so, geschieht nichts –
// ein Nicht-root darf chown nicht.
func copyOwner(path string, info fs.FileInfo) error {
	uid, gid, ok := ownerOf(info)
	if !ok {
		return nil
	}
	cur, err := os.Stat(path)
	if err != nil {
		return err
	}
	if cu, cg, ok := ownerOf(cur); ok && cu == uid && cg == gid {
		return nil
	}
	return os.Chown(path, uid, gid)
}
