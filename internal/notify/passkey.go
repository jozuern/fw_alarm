package notify

import (
	"context"

	"fwalarm/internal/core"
	"fwalarm/internal/textde"
)

// KindPasskeyChanged: ein Passkey wurde angelegt oder entfernt
// (Passkey-Spec §11) – ab Werk an und leise, anders als die übrigen neuen
// Arten: Es kommt selten vor und ist genau das, was ein Admin erfahren will.
const KindPasskeyChanged = "passkey_changed"

// PasskeyNotice meldet, dass ein Passkey des Kontos account ("admin" |
// "readonly") mit dem Namen label angelegt (added) oder entfernt wurde, und
// von wem (by). Läuft nebenher (Core.Bg), nachdem die Änderung gesichert ist;
// das Ergebnis hat keine Folge (wie bei den Meldungen zur Anmeldung).
func PasskeyNotice(c *core.Core, added bool, account, label, by string) {
	who := "Lese-Konto"
	if account == "admin" {
		who = "Admin"
	}
	what := "entfernt"
	if added {
		what = "angelegt"
	}
	if len(by) > userBytes {
		by = by[:userBytes]
	}
	ctx, cancel := context.WithTimeout(context.Background(), noticeLimit)
	defer cancel()
	cfg := c.Cfg()
	Send(ctx, c, KindPasskeyChanged, "Dashboard: Passkey",
		textde.Stamp(c.Clock.Now(), cfg.Location())+"Passkey '"+label+"' fuer "+who+" "+what+" (von "+by+").", false)
}
