package app

import "io/fs"

// Unter Windows (nur Entwicklung und Tests) gibt es weder Besitzer im Sinne
// von chown noch ein Sichern des Ordners: beides entfällt.

func ownerOf(fs.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }

func copyOwner(string, fs.FileInfo) error { return nil }

func syncParent(string) error { return nil }
