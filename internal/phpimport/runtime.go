package phpimport

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"

	"fwalarm/internal/config"
	"fwalarm/internal/model"
	"fwalarm/internal/notify"
)

// readCommands übernimmt den Stand der Befehle (command_state.json): nächste
// Nummer, laufender Befehl, zuletzt gesehene Typen (PHP: id → Typ; neu: eine
// Liste nach id, höchstens 20 – die mit den höchsten Nummern).
func readCommands(dir string) (model.Commands, []string) {
	c := model.Commands{NextID: 1}
	var notes []string
	doc := readPHP(dir, "command_state.json")
	switch {
	case doc.status == fileMissing:
		return c, nil
	case doc.status != fileOK || !isObject(doc.value):
		return c, []string{"Befehle: command_state.json kaputt – nächste Nummer aus dem Verlauf"}
	}
	o := doc.value.(*object)
	e, _ := entryOf(o)
	c.NextID = max(1, int(e.Int("next_id")))
	if cur := o.get("current"); cur != nil {
		if ce, ok := entryOf(cur); ok {
			c.Current = &model.Command{
				ID:            int(ce.Int("id")),
				Type:          ce.Str("type"),
				State:         ce.Str("state"),
				CreatedAt:     ce.Int("created_at"),
				CreatedBy:     ce.Str("created_by"),
				DemoChangedAt: ce.Int("demo_changed_at"),
				DeliveredAt:   ce.Int("delivered_at"),
				DeliveredTo:   ce.Str("delivered_to"),
				AckedAt:       ce.Int("acked_at"),
				AckedBy:       ce.Str("acked_by"),
				AckResult:     ce.Str("ack_result"),
				AckMessage:    ce.Str("ack_message"),
				CancelledAt:   ce.Int("cancelled_at"),
				CancelledBy:   ce.Str("cancelled_by"),
				CancelReason:  ce.Str("cancel_reason"),
				ExpiredAt:     ce.Int("expired_at"),
			}
			if c.Current.ID <= 0 {
				notes = append(notes, "Befehle: der laufende Befehl hatte keine Nummer – nicht übernommen (PHP lieferte ihn so nicht aus)")
				c.Current = nil
			}
		} else {
			notes = append(notes, "Befehle: „current“ war kein Befehl – nicht übernommen (PHP sah darin keinen)")
		}
	}
	if keys, vals, ok := pairs(o.get("recent_types")); ok {
		byID := map[int]string{}
		for i, k := range keys {
			id, err := strconv.Atoi(k)
			if err != nil || id <= 0 {
				continue
			}
			byID[id] = model.StrOf(vals[i])
		}
		for id, typ := range byID {
			c.RecentTypes = append(c.RecentTypes, model.RecentType{ID: id, Type: typ})
		}
		slices.SortFunc(c.RecentTypes, func(a, b model.RecentType) int { return a.ID - b.ID })
		if over := len(c.RecentTypes) - model.MaxRecentTypes; over > 0 {
			c.RecentTypes = c.RecentTypes[over:]
		}
	}
	return c, notes
}

// maxBoxCommandID: größte Befehlsnummer der Box, die zählt (wie in
// internal/model).
const maxBoxCommandID = model.MaxPlausibleBoxNumber

// readSettings übernimmt app_settings.json: mute_max_seconds nur als ganze
// Zahl (PHP: is_int), sonst gilt die Konfiguration (0).
func readSettings(dir string) (model.Settings, []string) {
	doc := readPHP(dir, "app_settings.json")
	o, ok := doc.value.(*object)
	if doc.status != fileOK || !ok {
		if doc.status == fileCorrupt {
			return model.Settings{}, []string{"Einstellungen: app_settings.json kaputt – es gilt die Konfiguration (wie in PHP)"}
		}
		return model.Settings{}, nil
	}
	v := o.get("mute_max_seconds")
	if v == nil {
		return model.Settings{}, nil
	}
	n, ok := isInteger(v)
	if !ok {
		return model.Settings{}, []string{"Einstellungen: mute_max_seconds keine ganze Zahl – es gilt die Konfiguration (wie in PHP)"}
	}
	return model.Settings{MuteMaxSeconds: int(n)}, nil
}

// readNotify übernimmt notify_settings.json: nur, was der Admin ausdrücklich
// gesetzt hat, jeden Wert als Auswahl-Schlüssel in Textform. PHP speichert
// Zahlen und Wahrheitswerte und vergleicht beim Lesen als Text (notify_pick);
// "enabled" liest es mit !empty() – also "1"/"0". Jeder Wert wird mit
// notify.CheckSetting geprüft; was es so nicht gibt (unbekannte Art,
// unbekannte Einstellung, kein angebotener Wert, ein Stellvertreter, der nicht
// in der Liste steht), fällt auf den Standard und wird genannt.
func readNotify(dir string, cfg *config.Config, list []model.Recipient) (model.NotifyChoices, []string) {
	out := model.NotifyChoices{}.Clone()
	doc := readPHP(dir, "notify_settings.json")
	o, ok := doc.value.(*object)
	if doc.status != fileOK || !ok {
		if doc.status == fileCorrupt {
			return out, []string{"Meldungen an den Admin: notify_settings.json kaputt – es gelten die Standards (wie in PHP)"}
		}
		return out, nil
	}
	var notes []string
	drop := func(where, why string) {
		notes = append(notes, "Meldungen an den Admin: "+where+" "+why+" – es gilt der Standard")
	}
	ids := map[string]bool{}
	for _, r := range list {
		ids[strconv.Itoa(r.ID)] = true
	}
	if g := o.get("global"); g != nil {
		keys, vals, ok := pairs(g)
		if !ok {
			drop("global", "ist keine Tabelle")
		}
		for i, k := range keys {
			v, ok := scalarText(vals[i])
			switch {
			case !ok:
				drop("global/"+k, "hat keinen einfachen Wert")
			case notify.CheckSetting(cfg, "global", k, v) != nil:
				drop("global/"+k, "ist unbekannt oder kein angebotener Wert")
			case k == "extra_id" && v != "0" && !ids[v]:
				drop("global/extra_id", "nennt niemanden aus der Liste")
			default:
				out.Global[k] = v
			}
		}
	}
	if t := o.get("types"); t != nil {
		kinds, rows, ok := pairs(t)
		if !ok {
			drop("types", "ist keine Tabelle")
		}
		for i, kind := range kinds {
			keys, vals, ok := pairs(rows[i])
			if !ok {
				drop(kind, "ist keine Tabelle")
				continue
			}
			row := map[string]string{}
			for j, k := range keys {
				var v string
				if k == "enabled" {
					v = "0"
					if model.BoolOf(plain(vals[j])) {
						v = "1"
					}
				} else if s, ok := scalarText(vals[j]); ok {
					v = s
				} else {
					drop(kind+"/"+k, "hat keinen einfachen Wert")
					continue
				}
				if notify.CheckSetting(cfg, kind, k, v) != nil {
					drop(kind+"/"+k, "ist unbekannt oder kein angebotener Wert")
					continue
				}
				row[k] = v
			}
			if len(row) > 0 {
				out.Types[kind] = row
			}
		}
	}
	return out, notes
}

// scalarText: ein einfacher Wert als Text wie PHPs (string) (true = "1",
// false = ""); null, Listen und Objekte haben keinen (PHP: is_scalar).
func scalarText(v any) (string, bool) {
	switch v.(type) {
	case nil, *object, []any:
		return "", false
	}
	return model.StrOf(v), true
}

// readBox übernimmt den letzten Status der Box (latest_status.json): seen_at,
// remote_addr, via_bridge und die gepushten Felder in ihrer Reihenfolge (die
// ersten 40, wie gepusht).
func readBox(dir string) (*model.BoxStatus, []string) {
	doc := readPHP(dir, "latest_status.json")
	o, ok := doc.value.(*object)
	if doc.status != fileOK || !ok {
		if doc.status == fileCorrupt {
			return nil, []string{"Letzter Status der Box: latest_status.json kaputt – die Box gilt bis zu ihrem nächsten Status als nie gesehen"}
		}
		return nil, nil
	}
	b := &model.BoxStatus{
		SeenAt:     model.IntOf(o.get("seen_at")),
		ViaBridge:  model.StrOf(o.get("via_bridge")),
		RemoteAddr: model.StrOf(o.get("remote_addr")),
		Fields:     model.Fields{},
	}
	var notes []string
	for _, k := range o.keys {
		switch k {
		case "seen_at", "remote_addr", "via_bridge":
			continue
		}
		v, ok := scalarText(o.m[k])
		if !ok {
			notes = append(notes, "Letzter Status der Box: Feld "+k+" ohne einfachen Wert – nicht übernommen")
			continue
		}
		if len(b.Fields) >= 40 {
			notes = append(notes, "Letzter Status der Box: mehr als 40 Felder – nur die ersten 40 übernommen")
			break
		}
		b.Fields = append(b.Fields, model.Field{Name: k, Value: v})
	}
	return b, notes
}

// readBoards übernimmt alarm_seen.json und devices_seen.json je device_id
// (eine Kennung, die wie eine Zahl aussieht, ist in PHP ein int-Schlüssel –
// als Text übernommen).
func readBoards(dir string) (map[string]model.AlarmSeen, map[string]model.Device, []string) {
	seen := map[string]model.AlarmSeen{}
	devices := map[string]model.Device{}
	var notes []string
	each := func(name string, fn func(id string, e model.Entry)) {
		doc := readPHP(dir, name)
		if doc.status == fileCorrupt {
			notes = append(notes, name+" kaputt – nicht übernommen")
			return
		}
		keys, vals, _ := pairs(doc.value)
		for i, id := range keys {
			e, ok := entryOf(vals[i])
			if !ok {
				notes = append(notes, fmt.Sprintf("%s: Eintrag „%s“ ist kein Objekt – nicht übernommen", name, id))
				continue
			}
			fn(id, e)
		}
	}
	each("alarm_seen.json", func(id string, e model.Entry) {
		seen[id] = model.AlarmSeen{LastAlarm: e.Str("last_alarm"), AlarmSeq: e.Str("alarm_seq"), At: e.Int("at")}
	})
	each("devices_seen.json", func(id string, e model.Entry) {
		devices[id] = model.Device{SeenAt: e.Int("seen_at"), FwBuild: e.Str("fw_build")}
	})
	return seen, devices, notes
}

// readWatcher übernimmt das letzte Lebenszeichen des Außen-Wächters
// (watcher_seen.json).
func readWatcher(dir string) (*model.OutsideWatcher, []string) {
	doc := readPHP(dir, "watcher_seen.json")
	e, ok := entryOf(doc.value)
	if doc.status != fileOK || !ok {
		if doc.status == fileCorrupt {
			return nil, []string{"Außen-Wächter: watcher_seen.json kaputt – gilt bis zu seinem nächsten Aufruf als nie gesehen"}
		}
		return nil, nil
	}
	if e.Int("seen_at") <= 0 {
		return nil, nil
	}
	return &model.OutsideWatcher{SeenAt: e.Int("seen_at"), BarkFailedAt: e.Int("bark_failed_at")}, nil
}

// watchFields: die Merker aus watchdog_state.json unter PHPs Namen.
func watchFields(w *model.Watch) (ints map[string]*int64, counts map[string]*int, flags map[string]*bool) {
	ints = map[string]*int64{
		"last_run_at": &w.LastRunAt, "offline_since": &w.OfflineSince, "offline_seen_at": &w.OfflineSeenAt,
		"offline_reminded_at": &w.OfflineRemindedAt, "web_fail_since": &w.WebFailSince,
		"web_fail_notified_at": &w.WebFailNotifiedAt, "watcher_watch_since": &w.WatcherWatchSince,
		"watcher_silent_seen_at": &w.WatcherSilentSeenAt, "watcher_notified_at": &w.WatcherNotifiedAt,
		"demo_reminded_at": &w.DemoRemindedAt, "demo_reminded_for": &w.DemoRemindedFor,
		"mute_reminded_at": &w.MuteRemindedAt, "permanent_mute_reminded_at": &w.PermanentMuteRemindedAt,
		"health_notified_at": &w.HealthNotifiedAt, "weekly_report_at": &w.WeeklyReportAt,
		"last_send_ok_at": &w.LastSendOkAt, "last_send_failed_at": &w.LastSendFailedAt,
	}
	counts = map[string]*int{"web_fail_count": &w.WebFailCount, "health_bad_runs": &w.HealthBadRuns}
	flags = map[string]*bool{
		"offline_notified": &w.OfflineNotified, "offline_push_pending": &w.OfflinePushPending,
		"web_push_pending": &w.WebPushPending, "watcher_push_pending": &w.WatcherPushPending,
	}
	return ints, counts, flags
}

// readWatch übernimmt die Merker des Wächters (sonst kämen "OFFLINE" und
// Erinnerungen ein zweites Mal). watcher_unknown_at liest sie bewusst nicht
// (Spec §9: umgeschaltet wird nur aus einem gesunden Zustand).
func readWatch(dir string) (model.Watch, int, []string) {
	w := model.Watch{RetryAfter: map[string]int64{}, Pending: []model.PendingNotice{}}
	doc := readPHP(dir, "watchdog_state.json")
	o, ok := doc.value.(*object)
	if doc.status != fileOK || !ok {
		if doc.status == fileCorrupt {
			return w, 0, []string{"Wächter: watchdog_state.json kaputt – keine Merker übernommen"}
		}
		return w, 0, nil
	}
	ints, counts, flags := watchFields(&w)
	n := 0
	var skipped []string
	for _, k := range o.keys {
		v := plain(o.m[k])
		switch {
		case ints[k] != nil:
			*ints[k] = model.IntOf(v)
		case counts[k] != nil:
			*counts[k] = int(model.IntOf(v))
		case flags[k] != nil:
			*flags[k] = model.BoolOf(v)
		default:
			skipped = append(skipped, k)
			continue
		}
		n++
	}
	var notes []string
	if len(skipped) > 0 {
		notes = append(notes, fmt.Sprintf("Wächter: nicht übernommen (gibt es in der Go-Fassung nicht): %v", skipped))
	}
	return w, n, notes
}

// historyFile: eine gelesene Verlaufsdatei.
type historyFile struct {
	entries []model.Entry
	broken  int
}

// readHistory liest commands.log(.1).php Zeile für Zeile: jede Zeile, die
// genau ein JSON-Objekt ist, wird ein Eintrag mit einer neuen uid (in der
// Reihenfolge der Datei); die Guard-Zeile und leere Zeilen zählen nicht,
// jede andere Zeile wird übersprungen und gezählt.
func readHistory(dir, name string) (historyFile, bool, error) {
	var h historyFile
	raw, err := readLimited(filepath.Join(dir, name+".php"), maxHistoryBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return h, false, nil
	}
	if err != nil {
		return h, false, fmt.Errorf("%s nicht lesbar: %w", name, err)
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), len(raw)+1)
	first := true
	for sc.Scan() {
		line := bytes.TrimRight(sc.Bytes(), "\r")
		if first && bytes.HasPrefix(line, []byte("<?php")) {
			first = false
			continue
		}
		first = false
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		v, err := decodeJSON(line)
		e, ok := entryOf(v)
		if err != nil || !ok {
			h.broken++
			continue
		}
		e["uid"] = model.NewUID()
		h.entries = append(h.entries, e)
	}
	if err := sc.Err(); err != nil {
		return h, true, fmt.Errorf("%s nicht lesbar: %w", name, err)
	}
	return h, true, nil
}

// maxCommandID: die höchste Befehlsnummer im Verlauf (command.id, late_ack
// id) – neue Nummern liegen darüber, auch wenn command_state.json verloren
// war.
func maxCommandID(files ...historyFile) int {
	m := int64(0)
	for _, f := range files {
		for _, e := range f.entries {
			id := e.Int("command.id")
			if e.Str("event") == model.EvLateAck {
				id = e.Int("id")
			}
			// Über maxBoxCommandID ist eine Nummer Unsinn und höbe die
			// Nummern über das, was die Box noch lesen kann.
			if id <= maxBoxCommandID {
				m = max(m, id)
			}
		}
	}
	return int(m)
}
