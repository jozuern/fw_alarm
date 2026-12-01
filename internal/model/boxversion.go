package model

// FirmwareMaxNumber: die größte Zahl, die die Firmware lesen kann – sie
// liest Listen-Version und Befehlsnummer mit toInt() als long (32 Bit).
// Darüber käme bei ihr etwas anderes an (bei der Listen-Version: endloses
// Neuholen der Liste); Validate lässt einen Zustand mit größerer
// Listen-Version oder nächster Befehlsnummer nicht sichern.
const FirmwareMaxNumber = 1<<31 - 1

// MaxPlausibleBoxNumber: größte Listen-Version bzw. Befehlsnummer, die die
// Box melden kann und die zählt (2^30; ebenso die Obergrenze der Übernahme
// der PHP-Daten). Die Firmware zählt ihre Nummern klein hoch; was darüber
// liegt, ist Unsinn – und so bleibt bis FirmwareMaxNumber Platz für die
// eigenen Erhöhungen und Rücksprünge (+RewindJump) des Servers.
const MaxPlausibleBoxNumber = 1 << 30

// BoxKeysVersion: die Listen-Version, die die Box mit ihrem letzten Status
// gemeldet hat – so zählt sie bei jeder Erhöhung mit (Bump,
// ExpireStaleMutes; PHP: (int)(latest_status.json['keys_version'] ?? 0) in
// bump_keys_version). box nil (nie gemeldet), ein fehlendes Feld und eine
// unplausible Zahl (negativ oder über MaxPlausibleBoxNumber) zählen als 0.
func BoxKeysVersion(box *BoxStatus) int {
	if box == nil {
		return 0
	}
	v := phpInt(box.Fields.Get("keys_version"))
	if v < 0 || v > MaxPlausibleBoxNumber {
		return 0
	}
	return int(v)
}
