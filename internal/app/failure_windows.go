package app

import (
	"os"
	"time"
)

// Unter Windows (nur Entwicklung und Tests): ohne O_NOFOLLOW; Verweise legt
// dort ohne Sonderrechte niemand an. Die Prüfung mit os.Lstat davor gilt
// trotzdem (failure.go).
const markerNoFollow = 0

func setMarkerTime(path string, t time.Time) error { return os.Chtimes(path, t, t) }
