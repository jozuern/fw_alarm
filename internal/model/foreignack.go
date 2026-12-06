package model

import "time"

// ForeignAck ist die Quittung eines Boards, das keine Befehle bekommt (ist
// box_device_id gesetzt, ein anderes als die eingestellte Box – ein
// Bastel-Board mit demselben Maschinen-Token): Sie gilt wie eine verspätete
// Quittung (Ack, Fall AckLate/AckUnknown). Der Zustand bleibt, wie er ist –
// ein fremdes Board darf den Befehl der Box nie als "ausgeführt" erscheinen
// lassen –, und der Eintrag late_ack (id, type, result, message,
// device_id) kommt zurück, damit er über die flüchtige outbox (Store.Log)
// in den Verlauf geht. Der Typ wie bei Ack: vom laufenden Befehl mit dieser
// Nummer oder aus recent_types, sonst leer.
func (s *State) ForeignAck(id int, by, result, message string, now time.Time) Entry {
	typ := ""
	if cur := s.Commands.Current; cur != nil && cur.ID == id {
		typ = cur.Type
	} else if t, ok := s.typeOf(id); ok {
		typ = t
	}
	return NewEntry(EvLateAck, now, map[string]any{"id": id, "type": typ, "result": result, "message": message, "device_id": by})
}
