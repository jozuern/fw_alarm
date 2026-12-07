# Browser-Szenarien (Chrome, Ende-zu-Ende)

Die Szenarien unter `tests/dashboard/e2e/scenarios/` fahren die Oberfläche in
einem Headless-Chrome durch (Screenshots, Eingaben, Anfragen). Ihr Dashboard
und die Bark-Attrappe startet `run.mjs` selbst über denselben Prüfstand wie die
Server-Tests (`tests/backend/harness.mjs`): eigener freier Port, leerer
Datenordner im Temp-Ordner, am Ende wird alles entfernt. Eine Sandbox von Hand
gibt es nicht mehr. Der Server ist das Programm `fw-alarm` aus `FW_GO_BIN`.

```bash
# erst bin/fw-alarm bauen (bash tools/test-go.sh baut es wie das Produkt)
FW_GO_BIN="$(pwd -W)/bin/fw-alarm.exe" node tests/dashboard/e2e/run.mjs smoke                  # ein Szenario
FW_GO_BIN="$(pwd -W)/bin/fw-alarm.exe" node tests/dashboard/e2e/run.mjs overview --out shots   # Screenshots dorthin (sonst: Temp-Ordner fw-e2e-shots)
```

Die Screenshots heißen `<szenario>-<name>.png`. `FW_GO_BIN` braucht einen
absoluten Pfad (unter Git Bash in der Form `C:/...`, daher `pwd -W`).

Szenarien: `smoke shell overview recipients log settings switch passkey`. Voraussetzung:
Node 24, Chrome und das gebaute `bin/fw-alarm`.
Chrome läuft ohne Fenster (headless).
Anmeldung, Sitzungen und die Dashboard-Aktionen ohne Oberfläche prüfen die
Server-Tests in `tests/backend/` (siehe README dort). Die Unit-Tests laufen
ohne Prüfstand: `node --test "tests/dashboard/*.test.mjs"` (die Ordner-Form
scheitert unter Node 24).

Zugänge: Admin `admin` / `test`, Lese-Benutzer `leser` / `test`, Maschinen-Token
`box-token`, Status-Key `statuskey0001`. `offline_after_seconds` ist 30. Die
Bark-Attrappe antwortet nach Key-Präfix: `fail` = HTTP 500, `bad` = 400,
`slow` = 4 s Verzögerung.

Passkeys (`passkey`, Fälle `no-webauthn`, `add-and-login`, `rs256`,
`eddsa-refused`, `delete-current`): Das Szenario setzt `public_base_url` auf
`http://localhost:<port>` und ruft die Seiten über `localhost` auf (Passkeys
gibt es nur mit https oder localhost). Statt Face ID oder Windows Hello dient
der virtuelle Authenticator von Chrome: `page.addVirtualAuthenticator(opts)`
in `cdp.mjs` (CDP `WebAuthn.addVirtualAuthenticator`: ctap2, eingebaut,
auffindbare Passkeys, Nutzer geprüft, bestätigt von selbst; gilt nur für
diese Seite) und `page.removeVirtualAuthenticator(id)`. Es prüft Anlegen und
Anmelden (ES256), eine Anlage mit nur RS256 (wählt Chrome etwas anderes,
vermerkt es das und lässt den Fall aus), eine mit nur EdDSA (der Server
lehnt ab; legt Chrome kein EdDSA an, ebenso vermerkt und ausgelassen), die Anmeldeseite ohne WebAuthn und das Löschen des Passkeys der
eigenen Sitzung. Algorithmus und Schlüssel nennt keine Antwort des Servers –
dafür liest es `passkeys.json` über `backend.files` (nur lesen).

Prüf-Daten neu aufnehmen (etwa nach einem Wechsel der Chrome-Fassung):

```bash
FW_RECORD_FIXTURES=1 FW_GO_BIN="$(pwd -W)/bin/fw-alarm.exe" node tests/dashboard/e2e/run.mjs passkey
```

Das schreibt die gesendeten Felder der Anlage (ES256, RS256 und die
abgelehnte EdDSA, die an `algAllowed` scheitern muss) und der Anmeldung
(ES256) samt gespeichertem Schlüssel nach
`internal/webauthn/testdata/chrome-*.json`; `TestRecordedFixtures`
(`go test ./internal/webauthn -run Fixtures`) prüft sie mit der
aufgenommenen RP-ID und Herkunft. Sie enthalten nur Test-Schlüssel des
virtuellen Authenticators für localhost – keine Geheimnisse. Die Daten
echter Geräte (Windows Hello, iPhone) nimmt nicht dieses Szenario auf,
sondern der Mitschreiber `tests/backend/record-passkey.mjs` (Anleitung in
`tests/backend/README.md`, „Prüf-Daten echter Geräte“).

Von Hand ausprobieren: `node tests/backend/serve.mjs [--port 8787]` startet
dasselbe Dashboard samt Attrappe, gibt die Adresse aus und läuft bis Strg+C.

`tests/dashboard/e2e/sandbox.mjs` hält die Hilfen der Szenarien (Status-Push der
simulierten Box, Lauf des Wächters, Bark-Anfragen, Server anhalten/starten) als
dünne Hüllen um den Prüfstand. Zustand herstellen oder lesen geht nur über die
Absichts-Helfer `backend.state.*` und `backend.storage.*` (jeder Aufruf mit
`await`), nie über Dateien im Datenordner (einzige Ausnahme: `passkey` liest
`passkeys.json`, siehe oben). Ein Helfer, der den
Zustand ändert (z.B. `setStatusAge`), den Server an und startet ihn neu – eine
offene Seite zeigt währenddessen „Keine Verbindung“ (richtig so) und ist nach
ihrer nächsten Status-Abfrage wieder auf dem neuen Stand.

Stolpersteine in den Szenarien: Ein `page.goto()`, das nur den `#`-Teil der
aktuellen Adresse ändert (z.B. nach dem Login von `index.php` auf
`index.php#/empfaenger`), löst kein `load` aus und hängt – vorher
`about:blank` laden. Jeder Lauf beginnt mit leeren Daten: was ein Szenario
braucht (z.B. einen langen Verlauf), legt es selbst an. Unter Git Bash
schreibt `MSYS_NO_PATHCONV=1` Argumente um, die mit `/` beginnen, nicht um;
Chrome und `fw-alarm` bekommen Pfade als `C:/...`.
