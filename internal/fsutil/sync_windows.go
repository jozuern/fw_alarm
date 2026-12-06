package fsutil

// syncDir: Windows kennt kein fsync auf einen Ordner – nichts zu tun.
func syncDir(string) error { return nil }
