package model

import (
	"bytes"
	"encoding/json"
	"time"
)

// RescueSchema ist die Nummer des Dateiformats von recipients.rescue.json.
// Gelesen wird die Not-Kopie nachsichtig, die Nummer dort nicht geprüft.
const RescueSchema = 1

// Rescue ist die Not-Kopie nur für den Alarm (recipients.rescue.json):
// gelesen nur im Notbetrieb, und dann nachsichtig.
type Rescue struct {
	Schema     int               `json:"schema"`
	WrittenAt  int64             `json:"written_at"`
	DemoKeyID  int               `json:"demo_key_id"` // 0 = kein Demo-Modus
	Recipients []RescueRecipient `json:"recipients"`
	// Notify: die gespeicherten Einstellungen der Meldungen an den Admin, wie
	// in state.json (Aufgabe 23) – im Notbetrieb gelten sie (notify.Settings),
	// damit "Dashboard NOTBETRIEB" so dringlich ankommt, wie der Admin es
	// eingestellt hat, abgeschaltete Arten abgeschaltet bleiben und der
	// Stellvertreter erreicht wird. Fehlt das Feld (ältere Kopie), sind die
	// Tabellen leer: Es gelten die Standards.
	Notify NotifyChoices `json:"notify"`
	// Settings: die im Dashboard eingestellte Höchstdauer der
	// Stummschaltung (wie in state.json, 0 = die der Konfiguration) – damit
	// eine überfällige Stummschaltung im Notbetrieb genau so als laut zählt
	// wie sonst (MuteMax). Fehlt das Feld (ältere Kopie), gilt die
	// Konfiguration.
	Settings Settings `json:"settings"`
}

// RescueRecipient ist ein Empfänger der Not-Kopie.
type RescueRecipient struct {
	ID            int    `json:"id"`
	Key           string `json:"key"`
	Label         string `json:"label"`
	Muted         bool   `json:"muted"`
	MutedAt       int64  `json:"muted_at"`
	MuteVolume    int    `json:"mute_volume"`
	MutePermanent bool   `json:"mute_permanent"`
}

// MarshalJSON schreibt eine fehlende Liste als [] und fehlende Tabellen als
// {} statt null.
func (r Rescue) MarshalJSON() ([]byte, error) {
	type plain Rescue
	if r.Recipients == nil {
		r.Recipients = []RescueRecipient{}
	}
	r.Notify = r.Notify.Clone()
	return json.Marshal(plain(r))
}

// Clone liefert eine tiefe Kopie der Einstellungen; fehlende Tabellen
// (nil) legt sie leer an.
func (n NotifyChoices) Clone() NotifyChoices {
	out := NotifyChoices{Global: copyMap(n.Global), Types: make(map[string]map[string]string, len(n.Types))}
	for kind, values := range n.Types {
		out.Types[kind] = copyMap(values)
	}
	return out
}

// RescueFrom baut die Not-Kopie aus dem festen Zustand (Spec §6.3): je
// Empfänger id, Key, Name und Stumm-Zustand – nie Telefonnummer oder
// Stumm-Token –, dazu der Demo-Empfänger, wenn der Demo-Modus an ist, und
// die gespeicherten Einstellungen der Meldungen an den Admin; now ist
// der Zeitpunkt des Schreibens. Was Targets daraus macht, ist genau das, was
// Effective aus dem Zustand macht (TestRescueFrom).
func RescueFrom(st *State, now time.Time) Rescue {
	r := Rescue{Schema: RescueSchema, WrittenAt: now.Unix(), Recipients: make([]RescueRecipient, 0, len(st.Recipients)),
		Notify: st.Notify.Clone(), Settings: st.Settings}
	if st.Demo.Enabled {
		r.DemoKeyID = st.Demo.KeyID
	}
	for _, x := range st.Recipients {
		r.Recipients = append(r.Recipients, RescueRecipient{
			ID:            x.ID,
			Key:           x.Key,
			Label:         x.Label,
			Muted:         x.Muted,
			MutedAt:       x.MutedAt,
			MuteVolume:    x.MuteVolume,
			MutePermanent: x.MutePermanent,
		})
	}
	return r
}

// MuteMax: wirksame Höchstdauer der Stummschaltung im Notbetrieb – dieselbe
// Regel wie State.MuteMax mit der Einstellung, die die Kopie trägt.
func (r Rescue) MuteMax(cfgSeconds int) int {
	return (&State{Settings: r.Settings}).MuteMax(cfgSeconds)
}

// Targets liefert die Empfänger, an die ein Alarm im Notbetrieb aus dieser
// Not-Kopie ginge (Spec §6.3) – die Regel gehört hierher, Zeit und
// Höchstdauer kennt der Aufrufer:
//   - Steht ein gültiger Demo-Empfänger in der Kopie (DemoKeyID eines
//     gültigen, einmaligen Eintrags), nur er, und demo = true.
//   - Sonst alle gültigen, einmaligen Keys in ihrer Reihenfolge, höchstens
//     MaxRecipients – lieber die gültigen Einträge als keiner; ein
//     Demo-Verweis ins Leere alarmiert lieber alle als niemanden.
//   - Eine überfällige Stummschaltung zählt als laut, genau wie bei
//     MuteIsStale (dauerhaft = nie überfällig, muteMax ≤ 0 = nie); die
//     Stumm-Lautstärke bleibt (auf 0–10 begrenzt).
//   - ok = false, wenn kein gültiger Key übrig bleibt.
func (r Rescue) Targets(now time.Time, muteMax int) (targets []Target, demo bool, ok bool) {
	list := make([]Target, 0, min(len(r.Recipients), MaxRecipients))
	seen := make(map[string]bool, len(r.Recipients))
	for _, rr := range r.Recipients {
		key := TrimPHP(rr.Key)
		if !ValidKey(key) || seen[key] {
			continue
		}
		seen[key] = true
		stale := MuteIsStale(Recipient{Muted: rr.Muted, MutedAt: rr.MutedAt, MutePermanent: rr.MutePermanent}, now, muteMax)
		tg := Target{
			ID:         rr.ID,
			Key:        key,
			Label:      rr.Label,
			Muted:      rr.Muted && !stale,
			MuteVolume: min(10, max(0, rr.MuteVolume)),
		}
		if r.DemoKeyID != 0 && rr.ID == r.DemoKeyID {
			return []Target{tg}, true, true
		}
		if len(list) < MaxRecipients {
			list = append(list, tg)
		}
	}
	return list, false, len(list) > 0
}

// DecodeRescueLenient liest die Not-Kopie nachsichtig – lieber die gültigen
// Einträge als keiner (Spec §6.3): Einträge, die keine Objekte sind, keinen
// gültigen Key haben oder deren Key schon vorkam, fallen weg; es zählen die
// ersten MaxRecipients gültigen. Jedes Feld wird nachsichtig gelesen wie
// ein Verlaufseintrag (Entry), die Stumm-Lautstärke auf 0–10 begrenzt.
// Unbrauchbare Daten ergeben eine leere Kopie. DemoKeyID bleibt, wie sie
// steht – ob ein Empfänger dieser id übrig ist, entscheidet der Aufrufer.
func DecodeRescueLenient(data []byte) Rescue {
	out := Rescue{Recipients: []RescueRecipient{}, Notify: NotifyChoices{}.Clone()}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil {
		return out // kein JSON: nichts Brauchbares darin
	}
	top, ok := doc.(map[string]any)
	if !ok {
		return out
	}
	head := Entry(top)
	out.Schema = int(head.Int("schema"))
	out.WrittenAt = head.Int("written_at")
	out.DemoKeyID = int(head.Int("demo_key_id"))
	out.Notify = lenientNotify(top["notify"])
	if set, ok := top["settings"].(map[string]any); ok {
		out.Settings.MuteMaxSeconds = int(Entry(set).Int("mute_max_seconds"))
	}
	list, _ := top["recipients"].([]any) // keine Liste: keine Empfänger
	seen := make(map[string]bool, MaxRecipients)
	for _, item := range list {
		if len(out.Recipients) >= MaxRecipients {
			break
		}
		fields, ok := item.(map[string]any)
		if !ok {
			continue
		}
		e := Entry(fields)
		key := TrimPHP(e.Str("key"))
		if !ValidKey(key) || seen[key] {
			continue
		}
		seen[key] = true
		out.Recipients = append(out.Recipients, RescueRecipient{
			ID:            int(e.Int("id")),
			Key:           key,
			Label:         e.Str("label"),
			Muted:         e.Bool("muted"),
			MutedAt:       e.Int("muted_at"),
			MuteVolume:    int(min(10, max(0, e.Int("mute_volume")))),
			MutePermanent: e.Bool("mute_permanent"),
		})
	}
	return out
}

// lenientNotify liest die Einstellungen der Meldungen aus der Not-Kopie
// nachsichtig: nur Texte zählen (so speichert sie state.json), alles andere
// fällt weg – was notify daraus macht, prüft es ohnehin gegen die
// angebotenen Werte. Kein Objekt: leere Tabellen (die Standards).
func lenientNotify(v any) NotifyChoices {
	out := NotifyChoices{}.Clone()
	top, _ := v.(map[string]any)
	out.Global = stringsOf(top["global"])
	types, _ := top["types"].(map[string]any)
	for kind, row := range types {
		if m, ok := row.(map[string]any); ok {
			out.Types[kind] = stringsOf(m)
		}
	}
	return out
}

// stringsOf: die Texte eines Objekts; kein Objekt = leer.
func stringsOf(v any) map[string]string {
	out := map[string]string{}
	m, _ := v.(map[string]any)
	for k, x := range m {
		if s, ok := x.(string); ok {
			out[k] = s
		}
	}
	return out
}
