package watch

import (
	"context"
	"testing"
	"time"

	"fwalarm/internal/config"
)

// Nach einem gescheiterten Versand wird dieselbe Art frühestens 15 min
// später erneut versucht – auch im Minutentakt: Bei gestörtem Bark gehen in
// 60 Minuten Minutentakt höchstens 5 Versuche dieser Art hinaus (zu den
// Minuten 0, 15, 30, 45, 60; je Versuch höchstens 2 Anfragen des
// Bark-Clients), nicht 61. Eine andere Art ist davon unberührt.
func TestNotifyRetryNotBefore15Min(t *testing.T) {
	b := newBench(t)
	b.barkCode.Store(503)
	w := New(b.c, t0)
	var results []string
	w.AddMinute(func(ctx context.Context, w *Watcher, now time.Time) string {
		results = append(results, w.Notify(ctx, "box_offline", "Box OFFLINE", "Die Box schweigt.", now))
		return ""
	})
	for i := 0; i <= 60; i++ {
		w.RunMinute(context.Background())
		b.clk.Advance(time.Minute)
	}
	tried := 0
	for i, r := range results {
		switch r {
		case "failed":
			tried++
			if i%15 != 0 {
				t.Errorf("Versuch in Minute %d", i)
			}
		case Wait:
		default:
			t.Errorf("Minute %d: %q", i, r)
		}
	}
	if len(results) != 61 || tried != 5 {
		t.Fatalf("%d Takte, %d Versuche", len(results), tried)
	}
	if n := b.barkReqs.Load(); n < 5 || n > 10 {
		t.Errorf("%d Anfragen an Bark", n)
	}
	rt := b.c.Store.Runtime()
	last := t0.Add(60 * time.Minute)
	if rt.Watch.LastSendFailedAt != last.Unix() || rt.Watch.LastSendOkAt != 0 ||
		rt.Watch.RetryAfter["box_offline"] != last.Add(retryBlock).Unix() {
		t.Errorf("Merker: %+v", rt.Watch)
	}

	// Eine andere Art wartet nicht.
	now := last.Add(time.Minute)
	b.barkCode.Store(0)
	if got := w.Notify(context.Background(), "nas_web", "Dashboard DEFEKT", "x", now); got != "sent" {
		t.Errorf("andere Art: %q", got)
	}
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", now); got != Wait {
		t.Errorf("gesperrte Art: %q", got)
	}
	rt = b.c.Store.Runtime()
	if rt.Watch.LastSendOkAt != now.Unix() || rt.Watch.LastSendFailedAt != last.Unix() {
		t.Errorf("Zeiten nach dem Erfolg: %+v", rt.Watch)
	}
}

// "off" (kein Status-Key, Art abgeschaltet) zählt nicht als Versuch: keine
// Sperrfrist, kein Zeitpunkt; "failed" auch für einen unbrauchbaren Key.
func TestNotifyOffAndFailed(t *testing.T) {
	b := newBench(t)
	w := New(b.c, t0)
	b.configure(func(c *config.Config) { c.BarkKeyStatus = "" })
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", t0); got != "off" {
		t.Errorf("ohne Status-Key: %q", got)
	}
	if rt := b.c.Store.Runtime(); len(rt.Watch.RetryAfter) != 0 || rt.Watch.LastSendFailedAt != 0 || rt.Watch.LastSendOkAt != 0 {
		t.Errorf("Merker nach off: %+v", rt.Watch)
	}
	b.configure(func(c *config.Config) { c.BarkKeyStatus = "kein key!" })
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", t0); got != "failed" {
		t.Errorf("unbrauchbarer Key: %q", got)
	}
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", t0.Add(time.Minute)); got != Wait {
		t.Errorf("danach: %q", got)
	}
	if b.barkReqs.Load() != 0 {
		t.Errorf("%d Anfragen an Bark", b.barkReqs.Load())
	}
}

// Bricht das Beenden des Servers einen Versand ab (ctx), sagt das nichts
// über Bark: kein Zeitpunkt, keine Sperrfrist.
func TestNotifyCancelledLeavesNoMarks(t *testing.T) {
	b := newBench(t)
	w := New(b.c, t0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := w.Notify(ctx, "box_offline", "Box OFFLINE", "x", t0); got != "failed" {
		t.Errorf("abgebrochen: %q", got)
	}
	if rt := b.c.Store.Runtime(); len(rt.Watch.RetryAfter) != 0 || rt.Watch.LastSendFailedAt != 0 {
		t.Errorf("Merker: %+v", rt.Watch)
	}
	if got := w.Notify(context.Background(), "box_offline", "Box OFFLINE", "x", t0); got != "sent" {
		t.Errorf("danach: %q", got)
	}
}
