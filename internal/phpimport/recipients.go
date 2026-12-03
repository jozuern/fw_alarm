package phpimport

import (
	"fmt"
	"strconv"
	"strings"

	"fwalarm/internal/model"
	"fwalarm/internal/textde"
)

// RefusalError: Die Übernahme ginge nicht verlustfrei – nichts geschrieben.
// Problems nennt jeden Fall (Einträge mit Stelle, id und Name, nie Key oder
// Token). Error gibt jeden Fall als eine Zeile aus (textde.OneLine: Namen
// aus den alten Dateien schieben keine Zeile ein).
type RefusalError struct{ Problems []string }

func (e *RefusalError) Error() string {
	var b strings.Builder
	b.WriteString("Abgebrochen – nichts geschrieben. Nicht verlustfrei übernehmbar:")
	for _, p := range e.Problems {
		b.WriteString("\n  - " + textde.OneLine(p))
	}
	return b.String()
}

// drops: die Empfänger, die ausdrücklich wegfallen dürfen
// (--drop-recipient <id> bzw. @<Stelle> für einen Eintrag ohne brauchbare id).
type drops struct {
	ids  map[int]bool
	pos  map[int]bool
	used map[string]bool
}

func parseDrops(list []string) (drops, error) {
	d := drops{ids: map[int]bool{}, pos: map[int]bool{}, used: map[string]bool{}}
	for _, s := range list {
		if rest, ok := strings.CutPrefix(s, "@"); ok {
			n, err := strconv.Atoi(rest)
			if err != nil || n < 1 {
				return d, fmt.Errorf("--drop-recipient %s: nach @ gehört die Stelle in der Liste (1, 2, …)", s)
			}
			d.pos[n] = true
			continue
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return d, fmt.Errorf("--drop-recipient %s: erwartet eine id (oder @<Stelle>)", s)
		}
		d.ids[n] = true
	}
	return d, nil
}

// unused nennt die Angaben, die keinen Eintrag trafen (vertippt?).
func (d drops) unused() []string {
	var out []string
	for id := range d.ids {
		if !d.used["id"+strconv.Itoa(id)] {
			out = append(out, strconv.Itoa(id))
		}
	}
	for p := range d.pos {
		if !d.used["@"+strconv.Itoa(p)] {
			out = append(out, "@"+strconv.Itoa(p))
		}
	}
	return out
}

// recipientsRead ist die gelesene Empfängerliste.
type recipientsRead struct {
	source      string // alarm_keys.json oder alarm_keys.json.bak
	list        []model.Recipient
	listVersion int
	listNextID  int
	maxID       int      // höchste id aller Einträge der Quelle (auch weggelassener)
	oldKeys     []string // jeder Key, der in der Quelle steht (für --scrub-keys)
	newTokens   []string // Einträge, die ein neues Stumm-Token bekamen
	dropped     []string
	notes       []string
}

// who beschreibt einen Eintrag ohne Key und Token.
func who(pos, id int, label string) string {
	if id > 0 {
		return fmt.Sprintf("Eintrag %d (id %d, „%s“)", pos, id, label)
	}
	return fmt.Sprintf("Eintrag %d („%s“)", pos, label)
}

func short(id int, label string) string { return fmt.Sprintf("id %d „%s“", id, label) }

// keysStateValid: PHPs alarm_keys_state_valid() – "keys" fehlt oder ist ein
// Array, "version" und "next_id" fehlen oder sind Zahlen.
func keysStateValid(o *object) bool {
	if k := o.get("keys"); k != nil {
		if _, _, ok := pairs(k); !ok {
			return false
		}
	}
	for _, f := range []string{"version", "next_id"} {
		if v := o.get(f); v != nil && !phpNumeric(v) {
			return false
		}
	}
	return true
}

// readList liest die Empfängerliste wie read_alarm_keys_state(): die Liste,
// sonst (kaputt oder fehlend) die Sicherung .bak. Fehlen beide, ist das für
// PHP eine Neuinstallation – für die Übernahme ein falscher Ordner.
func readList(dir string) (*object, string, []string, error) {
	main := readPHP(dir, "alarm_keys.json")
	if o, ok := main.value.(*object); main.status == fileOK && ok && keysStateValid(o) {
		return o, "alarm_keys.json", nil, nil
	}
	bak := readPHP(dir, "alarm_keys.json.bak")
	if o, ok := bak.value.(*object); bak.status == fileOK && ok && keysStateValid(o) {
		why := "nicht lesbar"
		if main.status == fileMissing {
			why = "fehlt"
		}
		return o, "alarm_keys.json.bak", []string{"Empfängerliste: alarm_keys.json " + why +
			" – übernommen aus der Sicherung alarm_keys.json.bak (wie PHP sie nutzt)"}, nil
	}
	if main.status == fileMissing && bak.status == fileMissing {
		return nil, "", nil, &RefusalError{Problems: []string{
			"alarm_keys.json fehlt (auch keine .bak) – ist --data der Datenordner der PHP-Fassung?"}}
	}
	return nil, "", nil, &RefusalError{Problems: []string{
		"Empfängerliste beschädigt: alarm_keys.json UND alarm_keys.json.bak unlesbar"}}
}

// readRecipients übernimmt die Empfänger eins zu eins (Spec §9): id, Key,
// Name, Telefon, Zeitpunkt des Anlegens, Stumm-Zustand samt Zeitpunkt,
// Stumm-Lautstärke, "dauerhaft" und das Kurzbefehl-Token. Ein Eintrag, der
// sich nicht so übernehmen lässt (kein Objekt, id ≤ 0 oder doppelt, Key
// ungültig oder doppelt, Token ungültig oder doppelt, mehr als 10), ist ein
// Abbruch – außer er ist mit --drop-recipient ausdrücklich freigegeben.
// Angepasst (und in der Zusammenfassung genannt) wird nur, was am Verhalten
// nichts ändert: Leerraum um den Key (PHP alarmiert ihn ohne),
// Stumm-Lautstärke außerhalb 0–10 (PHP begrenzt sie), "dauerhaft" bei einem
// lauten Eintrag (PHP wertet es nur bei stummen aus), ein fehlendes Token
// (neu – es gab keinen Link, der brechen könnte).
func readRecipients(dir string, d drops) (recipientsRead, error) {
	top, source, notes, err := readList(dir)
	if err != nil {
		return recipientsRead{}, err
	}
	r, err := recipientsFrom(top, d)
	r.source, r.notes = source, append(notes, r.notes...)
	return r, err
}

// recipientsFrom: die Regeln von readRecipients auf einer gelesenen Liste
// (top hat keysStateValid bestanden).
func recipientsFrom(top *object, d drops) (recipientsRead, error) {
	var r recipientsRead
	r.listVersion = int(model.IntOf(top.get("version")))
	r.listNextID = int(model.IntOf(top.get("next_id")))
	_, items, _ := pairs(top.get("keys")) // keysStateValid hat die Form geprüft

	// Welche Stellen eine id tragen: Steht sie bei mehreren, ließe
	// --drop-recipient <id> alle weg – dann nur einzeln über @<Stelle>.
	idPos := map[int][]int{}
	for i, item := range items {
		if e, ok := entryOf(item); ok {
			if n := e.Int("id"); n > 0 && n <= maxNumber {
				idPos[int(n)] = append(idPos[int(n)], i+1)
			}
		}
	}
	var problems []string
	keys := map[string]int{}
	ids := map[int]int{}
	tokens := map[string]int{}
	for i, item := range items {
		pos := i + 1
		e, isObj := entryOf(item)
		id := 0
		label := ""
		if isObj {
			if n := e.Int("id"); n > 0 && n <= maxNumber {
				id = int(n) // größer ist Unsinn (keine gültige id)
			}
			label = e.Str("label")
			r.maxID = max(r.maxID, id)
			if k := strings.Trim(e.Str("key"), " \t\n\r\x00\x0b"); k != "" {
				r.oldKeys = append(r.oldKeys, k)
			}
		}
		if d.pos[pos] {
			d.used["@"+strconv.Itoa(pos)] = true
			r.dropped = append(r.dropped, who(pos, id, label))
			continue
		}
		if id > 0 && d.ids[id] && len(idPos[id]) > 1 {
			// Nicht weglassen: Die Angabe träfe auch den gültigen Eintrag.
			if !d.used["id"+strconv.Itoa(id)] {
				var at []string
				for _, p := range idPos[id] {
					at = append(at, strconv.Itoa(p))
				}
				problems = append(problems, fmt.Sprintf("--drop-recipient %d: die id %d steht bei mehreren Einträgen (%s) – einzeln weglassen mit --drop-recipient @<Stelle>",
					id, id, strings.Join(at, ", ")))
			}
			d.used["id"+strconv.Itoa(id)] = true
		} else if id > 0 && d.ids[id] {
			d.used["id"+strconv.Itoa(id)] = true
			r.dropped = append(r.dropped, who(pos, id, label))
			continue
		}
		if !isObj {
			problems = append(problems, fmt.Sprintf("Eintrag %d ist kein Empfänger (kein Objekt) – weglassen nur mit --drop-recipient @%d", pos, pos))
			continue
		}
		w := who(pos, id, label)
		hint := fmt.Sprintf(" – weglassen nur mit --drop-recipient %d", id)
		if id <= 0 || len(idPos[id]) > 1 {
			hint = fmt.Sprintf(" – weglassen nur mit --drop-recipient @%d", pos)
		}
		rawKey := e.Str("key")
		key := strings.Trim(rawKey, " \t\n\r\x00\x0b")
		token := e.Str("mute_token")
		switch {
		case id <= 0:
			problems = append(problems, w+": keine gültige id"+hint)
			continue
		case ids[id] > 0:
			problems = append(problems, fmt.Sprintf("%s: id doppelt (wie Eintrag %d)%s", w, ids[id], hint))
			continue
		case !model.ValidKey(key):
			problems = append(problems, w+": Bark-Key ungültig"+hint)
			continue
		case keys[key] > 0:
			problems = append(problems, fmt.Sprintf("%s: Bark-Key doppelt (wie Eintrag %d)%s", w, keys[key], hint))
			continue
		case token != "" && !model.ValidMuteToken(token):
			problems = append(problems, w+": Kurzbefehl-Token ungültig"+hint)
			continue
		case token != "" && tokens[token] > 0:
			problems = append(problems, fmt.Sprintf("%s: Kurzbefehl-Token doppelt (wie Eintrag %d)%s", w, tokens[token], hint))
			continue
		}
		ids[id], keys[key] = pos, pos
		if key != rawKey {
			r.notes = append(r.notes, short(id, label)+": Leerraum um den Bark-Key entfernt (PHP alarmierte ihn ohne)")
		}
		if token == "" {
			token = model.NewMuteToken()
			r.newTokens = append(r.newTokens, short(id, label))
		}
		tokens[token] = pos
		vol := e.Int("mute_volume")
		if vol < 0 || vol > 10 {
			r.notes = append(r.notes, fmt.Sprintf("%s: Stumm-Lautstärke %d auf %d begrenzt (wie PHP sie nutzte)",
				short(id, label), vol, min(10, max(0, vol))))
		}
		muted := e.Bool("muted")
		permanent := e.Bool("mute_permanent")
		if permanent && !muted {
			r.notes = append(r.notes, short(id, label)+": „dauerhaft stumm“ bei einem lauten Empfänger entfernt (PHP wertete es nur bei stummen aus)")
			permanent = false
		}
		r.list = append(r.list, model.Recipient{
			ID:            id,
			Key:           key,
			Label:         label,
			Phone:         e.Str("phone"),
			AddedAt:       e.Int("added_at"),
			Muted:         muted,
			MutedAt:       e.Int("muted_at"),
			MuteVolume:    int(min(10, max(0, vol))),
			MutePermanent: permanent,
			MuteToken:     token,
		})
	}
	if len(r.list) > model.MaxRecipients {
		for _, x := range r.list[model.MaxRecipients:] {
			problems = append(problems, fmt.Sprintf("%s: mehr als %d Empfänger (PHP alarmierte ihn nie) – weglassen nur mit --drop-recipient %d",
				short(x.ID, x.Label), model.MaxRecipients, x.ID))
		}
	}
	if u := d.unused(); len(u) > 0 {
		problems = append(problems, "--drop-recipient "+strings.Join(u, ", ")+": kein solcher Eintrag in der Liste")
	}
	if len(problems) == 0 && len(r.list) == 0 {
		problems = append(problems, "keine Empfänger übrig – ein Alarm erreichte niemanden")
	}
	if len(problems) > 0 {
		return r, &RefusalError{Problems: problems}
	}
	return r, nil
}

// readDemo übernimmt den Demo-Modus samt Zeitpunkt. Ist demo_mode.json
// kaputt oder fehlt sie trotz .bak, gilt LIVE (wie PHP rechnet; die Box holt
// die Liste dank der höheren Version ohnehin neu) – mit Hinweis. Ein
// eingeschalteter Demo-Modus mit unbrauchbarem Key alarmierte in PHP die
// volle Liste: LIVE, mit Hinweis. Steht der Demo-Empfänger (nach seinem Key,
// wie PHP ihn sucht) nicht in der Liste: Abbruch.
func readDemo(dir string, list []model.Recipient) (model.Demo, []string, error) {
	doc := readPHP(dir, "demo_mode.json")
	if doc.status != fileOK || !isObject(doc.value) {
		if doc.status == fileMissing && readPHP(dir, "demo_mode.json.bak").status == fileMissing {
			return model.Demo{}, nil, nil // nie umgeschaltet
		}
		why := "kaputt"
		if doc.status == fileMissing {
			why = "fehlt, obwohl es eine .bak gibt"
		}
		return model.Demo{}, []string{"Demo-Modus: demo_mode.json " + why +
			" – übernommen als LIVE (PHP rechnete so; die Box holt die volle Liste dank der neuen Version)"}, nil
	}
	e, _ := entryOf(doc.value)
	demo := model.Demo{ChangedAt: e.Int("changed_at"), By: e.Str("by")}
	if !e.Bool("enabled") {
		return demo, nil, nil
	}
	key := strings.Trim(e.Str("key"), " \t\n\r\x00\x0b")
	if !model.ValidKey(key) {
		return demo, []string{"Demo-Modus: eingeschaltet, aber ohne brauchbaren Key – PHP alarmierte die volle Liste, übernommen als LIVE"}, nil
	}
	for _, r := range list {
		if r.Key != key {
			continue
		}
		var notes []string
		if id := int(e.Int("key_id")); id != r.ID {
			notes = append(notes, fmt.Sprintf("Demo-Modus: key_id %d zeigte nicht auf den Empfänger mit dem Demo-Key – übernommen als %s (PHP suchte nach dem Key)",
				id, short(r.ID, r.Label)))
		}
		demo.Enabled, demo.KeyID, demo.Key, demo.Label = true, r.ID, r.Key, e.Str("label")
		return demo, notes, nil
	}
	return demo, nil, &RefusalError{Problems: []string{fmt.Sprintf(
		"Demo-Modus: der Demo-Empfänger (key_id %d, „%s“) steht nicht (mehr) in der Liste – erst im Dashboard den Demo-Modus ausschalten",
		e.Int("key_id"), e.Str("label"))}}
}

func isObject(v any) bool {
	_, ok := v.(*object)
	return ok
}

// bakNumbers: Version, next_id und höchste id der Sicherung
// alarm_keys.json.bak – auch wenn die Liste selbst gilt: Die Box oder ein
// Browser könnten die Nummern eines älteren Stands kennen, und die
// Hochwassermarke könnte fehlen. Keine lesbare Sicherung: alles 0.
func bakNumbers(dir string) (version, next, maxID int) {
	o, ok := readPHP(dir, "alarm_keys.json.bak").value.(*object)
	if !ok || !keysStateValid(o) {
		return 0, 0, 0
	}
	_, items, _ := pairs(o.get("keys"))
	for _, it := range items {
		if e, ok := entryOf(it); ok {
			if n := e.Int("id"); n > 0 && n <= maxNumber {
				maxID = max(maxID, int(n))
			}
		}
	}
	return int(min(model.IntOf(o.get("version")), maxNumber)), int(min(model.IntOf(o.get("next_id")), maxNumber)), maxID
}
