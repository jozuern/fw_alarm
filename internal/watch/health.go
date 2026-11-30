package watch

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"fwalarm/internal/model"
)

// ==== 5) Auffälligkeiten an der Box (nur wenn eingeschaltet) =================
// Schwaches WLAN, knapper Speicher oder ein gescheiterter Heartbeat-Versand
// sind Vorboten eines Ausfalls. Gleiche Schwellen wie die Warnfarben im
// Dashboard (assets/app/logic.js: weakWifi, HEAP_WARN, MAX_ALLOC_WARN,
// heartbeatFailed) – bei Änderungen BEIDE Stellen anpassen. Gemeldet wird
// erst, wenn die Auffälligkeit in ZWEI vollen Läufen in Folge besteht, und
// höchstens im eingestellten Abstand; nur bei frischem Status – die Werte
// einer Box, die offline ist, sagen nichts mehr.

// boxIssues: die Auffälligkeiten im Status f (PHP: Abschnitt 5).
func boxIssues(f model.Fields) []string {
	var issues []string
	if rssi := model.IntOf(f.Get("rssi")); rssi < 0 && rssi <= -80 {
		issues = append(issues, "WLAN schwach ("+strconv.FormatInt(rssi, 10)+" dBm)")
	}
	if heap := model.IntOf(f.Get("free_heap")); heap > 0 && heap < 50000 {
		issues = append(issues, "wenig freier Speicher ("+kB(heap)+" kB)")
	}
	// Größter zusammenhängender freier Block (nur neuere Firmware): Ein
	// zerstückelter Speicher lässt HTTPS scheitern, obwohl in Summe genug frei ist.
	if maxAlloc := model.IntOf(f.Get("max_alloc_heap")); maxAlloc > 0 && maxAlloc < 30000 {
		issues = append(issues, "Speicher zerstueckelt (groesster Block "+kB(maxAlloc)+" kB)")
	}
	// heartbeat_ok=0 heißt nur dann "gescheitert", wenn es schon einen
	// Versuch gab: Nach einem Neustart meldet die Box 0 und "nie", bis der
	// erste Heartbeat fällig ist – das ist kein Fehler.
	hbOK := "1"
	if v, ok := fieldOf(f, "heartbeat_ok"); ok {
		hbOK = v
	}
	last := strings.Trim(f.Get("last_heartbeat"), " \t\n\r\x00\x0b")
	if hbOK == "0" && last != "" && last != "nie" {
		issues = append(issues, "der taegliche Heartbeat der Box konnte nicht gesendet werden")
	}
	return issues
}

// fieldOf: der Wert des ersten Felds name und ob es das Feld gibt.
func fieldOf(f model.Fields, name string) (string, bool) {
	for _, x := range f {
		if x.Name == name {
			return x.Value, true
		}
	}
	return "", false
}

// kB: Bytes in kB, kaufmännisch gerundet (PHP: (int)round($n / 1024)).
func kB(n int64) string { return strconv.FormatInt(int64(math.Round(float64(n)/1024)), 10) }

func (k *Checks) boxHealth(ctx context.Context, w *Watcher, now time.Time) string {
	return k.fullSection(ctx, w, func(p *pass) string {
		c := w.c
		rt := c.Store.Runtime()
		since, known := w.boxSilentIn(rt, now)
		at := now.Unix()
		if !p.kind("box_health").Enabled || !known || at-since.Unix() > p.threshold {
			// Abgeschaltet oder Box offline: Die Zählung "zwei Läufe IN FOLGE"
			// beginnt danach von vorn.
			resetHealthRuns(w, rt)
			return ""
		}
		issues := boxIssues(rt.Box.Fields)
		if len(issues) == 0 {
			resetHealthRuns(w, rt)
			return ""
		}
		runs := rt.Watch.HealthBadRuns + 1
		c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.HealthBadRuns = runs })
		repeat := int64(max(1, p.kind("box_health").Int("repeat_hours"))) * 3600
		if runs < 2 || at-rt.Watch.HealthNotifiedAt <= repeat {
			return "HEALTH_ISSUES (" + strconv.Itoa(len(issues)) + ")"
		}
		text := strings.Join(issues, "; ")
		text = strings.ToUpper(text[:1]) + text[1:] // PHP ucfirst: die Texte beginnen mit ASCII
		ok, _ := p.notify(ctx, w, "box_health", "Alarm-Box: Auffaelligkeit",
			text+". Details im Dashboard unter \"Status der Box\".", now)
		if !ok {
			return "HEALTH_SEND_FAILED"
		}
		c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.HealthNotifiedAt = at })
		return "HEALTH_NOTIFIED"
	})
}

func resetHealthRuns(w *Watcher, rt *model.Runtime) {
	if rt.Watch.HealthBadRuns != 0 {
		w.c.Store.UpdateRuntime(func(d *model.Runtime) { d.Watch.HealthBadRuns = 0 })
	}
}
