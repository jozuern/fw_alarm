# Server-Tests (Maßstab für den Alarm-Server `fw-alarm`)

Diese Tests prüfen die Server-Seite von außen: was die Box, der Außen-Wächter,
ein Kurzbefehl und das Dashboard über HTTP sehen, was bei Bark ankommt und was
der Server gespeichert hat. Sie kennen keine Go-Funktion beim Namen – sie
beschreiben das Verhalten, das bis 12/2026 auch die PHP-Fassung hatte, und
sind der Maßstab für jede Änderung am Server. Wer eine Regel der
Server-Seite ändert oder ergänzt, schreibt den Test dazu hier – wo die Box
beteiligt ist, für alte und neue Firmware.

```bash
bash tools/test-go.sh                                  # alles (mehrere Minuten)
bash tools/test-go.sh tests/backend/session.test.mjs   # genau diese Datei
```

`tools/test-go.sh` baut `bin/fw-alarm` wie das Produkt (ohne CGO,
`-trimpath`, mit `vendor/`) und startet `node --test` mit `FW_GO_BIN`.
GitHub lässt es bei jedem Push laufen (Job „server-tests“).

Voraussetzung: Node 24 und Go (das Skript findet die Installation pro
Benutzer selbst). Kein Chrome, kein npm, keine Sandbox von Hand: Jede
Testdatei startet über `harness.mjs` ihr eigenes Dashboard (`fw-alarm serve`
auf einem freien Port aus 20000–29999, leerer Datenordner im Temp-Ordner)
und eine Bark-Attrappe im Testprozess; am Ende wird alles entfernt
(`FW_KEEP=1` lässt den Ordner zum Nachsehen liegen). Von Hand:
`node tests/backend/serve.mjs [--port 8787]` startet dasselbe Dashboard und
gibt die Adresse aus (bis Strg+C). Denselben Prüfstand nutzen die
Chrome-Szenarien (`tests/dashboard/e2e/run.mjs`, README unter
`tests/dashboard/e2e/`). `FW_BACKEND` darf fehlen oder `go` sein; jeder
andere Wert (etwa ein alter Aufruf mit `php`) scheitert schon beim Einlesen
von `harness.mjs`.

| Datei | Was sie festhält |
|---|---|
| `box-status.test.mjs` | Status-Push: Token, gespeicherte Felder, Relaisalarm und Neustart im Verlauf, veraltete Pushs, fremde Boards samt Zeitfenster des Hinweises (7 Tage, 24 Std) – jede Regel auch mit der alten Firmware |
| `box-poll-ack.test.mjs` | Befehle: Klartext-Antwort, Token nur im Rumpf, Auslieferung höchstens einmal, Quittung, Verfall, Nummern, Sicherungen des Demo-Alarms (auch alte Firmware), Hinweis auf die Sperrzeit nach einem Demo-Alarm (nur alte Firmware), Aufräumen im Poll samt Meldung `mute_expired` erst nach dem Sichern |
| `box-keys.test.mjs` | Empfängerliste für die Box: Format, Stumm, Demo, Grenzen der Liste, Versionen und ids |
| `alive.test.mjs` | Lebenszeichen für den Außen-Wächter |
| `mute-link.test.mjs` | Kurzbefehl-Link: Text und Browser-Seite, Vorschauen, Bremse (übersteht einen Neustart, höchstens 500 gezählte Absender), dauerhaft stumm |
| `watchdog.test.mjs` | Wächter: Box offline/wieder da, Selbsttest, Erinnerungen, Außen-Wächter, wie Meldungen rausgehen; Box offline und Auffälligkeiten auch mit der alten Firmware (ohne `max_alloc_heap`) |
| `alarm-send.test.mjs` | Alarm, Entwarnung und Test-Push direkt an Bark: Felder, Empfänger, bestätigter Modus, Teilausfall (auch Umleitung und große Antwort von Bark), Nachsendung |
| `session.test.mjs` | Anmeldung und Sitzung: Cookie, keine Sitzung für Unbekannte, `Sec-Fetch-Site`, Passwortwechsel, Abmelden, `classic.php` (Umleitung), Bremse gegen Durchprobieren (IPv4 einzeln, IPv6 je /64, übersteht einen Neustart, 1 s Pause je Fehlversuch), hinter einem Proxy, Anmeldung ohne Sichern, Sicherheits-Kopfzeilen an jeder Antwort (auch an einer 404 der App) |
| `dashboard-access.test.mjs` | Zugangsregeln aller Dashboard-Aktionen (Anmeldung, Methode, CSRF als Kopfzeile oder Feld, Rolle), Felder der Status-Antwort |
| `dashboard-keys.test.mjs` | Empfänger pflegen: umbenennen, Key ersetzen (entwertet den alten `key=`-Link), Telefonnummer, neue Kurzbefehl-Links, „laut“ beendet „dauerhaft stumm“, Datenordner nicht beschreibbar |
| `dashboard-settings.test.mjs` | Einstellung „Automatisch wieder laut nach“: Stufen, Wert aus der Konfiguration, Verlauf |
| `dashboard-notify.test.mjs` | Meldungen an den Admin: Liste, Einstellen, Probe-Meldung, Meldungen bei der Anmeldung |
| `dashboard-passkey.test.mjs` | Anmelden mit Passkey und Passkeys verwalten (Software-Authenticator, ES256 und RS256): Anlegen nur mit dem Passwort des eigenen Kontos, Optionen, verdorbene Anlage, Sitzung über den Passkey (`current`, `last_used_at`), jede verdorbene Anmeldung 401 (Wiederholung, Challenge einer Anlage, Herkunft, UV, UP, unbekannter Passkey, fremder Handle, Zähler), Passwortwechsel entwertet (`valid`, `excludeCredentials`), Löschen beendet die Sitzungen des Passkeys, das Lese-Konto sieht nur seine eigenen, dieselbe Bremse wie das Passwort, `Sec-Fetch-Site`, ohne brauchbare `public_base_url` keine Passkeys, Meldungen `passkey_changed`/`login_success` und Verlauf |
| `dashboard-log.test.mjs` | Verlauf im Dashboard: freigegebene Felder, Filter, Menge, rotierte Datei, Rotation ab 5 MB |
| `go-box.test.mjs` | Box-Protokoll, wo die Go-Fassung bewusst anders regelt als PHP – eine höhere Listen-Version der Box hebt die des Servers sofort darüber (nur die eingestellte Box); `alive.php` bei klemmendem Datenordner |
| `go-storage.test.mjs` | Was gilt, wenn nichts gesichert werden kann (der Status-Push gilt im Speicher und wird mit 200 bestätigt; der Poll antwortet 200 `type=NONE` und liefert einen Befehl erst aus, wenn „ausgeliefert“ gesichert ist; ein Poll ohne Neues schreibt keine Datei; der Alarm geht raus) und der Notbetrieb (Alarm an die Not-Kopie, ohne sie an die Not-Liste; eine im Demo-Modus gesicherte Not-Kopie zeigt der Status als Demo-Modus; eine von Hand verdorbene Not-Kopie: die gültigen, einmaligen, ersten 10; eine verlorene Not-Kopie schreibt der nächste Start neu) |
| `go-web.test.mjs` | Nur die Adressen der Tabelle antworten (alles andere 404 ohne Rumpf und ohne Umleitung), mehrfache Schrägstriche ohne Umleitung, Rumpf über 64 kB: 413 |
| `go-guard.test.mjs` | Probe-Sperre – Alarm, Entwarnung, Test-Push und Info „wieder laut“ nur an die freigegebenen Keys, eine abgelaufene hält nichts, eine mehr als 3 Stunden voraus wird nicht angenommen |
| `go-passkey.test.mjs` | Passkeys im Datenordner – überstehen einen Neustart, `state.json` bleibt bei Schema 1 (`passkeys.json` Schema 1, `sessions.json` Schema 2), eine kaputte oder neuere `passkeys.json` bleibt unberührt und schaltet nur die Passkeys ab (Passwort geht, `health` gesund mit `passkeys=unreadable`), im Notbetrieb Anmelden ja, Anlegen und Löschen `emergency`, nichts geschrieben; `sessions.json` Schema 1 behält ihre Sitzungen |
| `go-session.test.mjs` | Keine gespeicherte Sitzung für Unbekannte (`sessions.json` des Servers), welche Antwort welches Cookie setzt – Sitzung und Geräte-Ausweis `boss925_device` (Sitzung zuerst), Abmelden löscht nur die Sitzung |
| `go-concurrency.test.mjs` | Viele Anfragen zugleich – ein Befehl geht bei 20 gleichzeitigen Polls genau einmal hinaus, die Bremse der Anmeldung zählt gleichzeitige Versuche richtig, gleichzeitige Änderungen gehen nicht verloren (ids, Tokens, Version), und keine Antwort an Box, Kurzbefehl oder Dashboard wartet auf Bark (auch nicht auf Meldungen an den Admin wie `box_restart`, `mute_changed`); festgehaltene große Rümpfe und viele Verbindungen, die einen Rumpf nur ankündigen, halten Box und „Alarm an alle“ nicht auf |
| `go-restart.test.mjs` | Neustart und hartes Ende – ein Neustart verliert nichts, Anhalten wartet einen laufenden Alarm ab, nach einem harten Ende kein Befehl doppelt, kein Relaisalarm doppelt oder verloren, ein unterbrochener Alarm wird gemeldet und nie von selbst nachgesendet; zweites `serve` auf demselben Ordner; kaputte Zustandsdatei: Rückfall auf die Vorfassung mit Rücksprung der Nummern (+ 1000), beide kaputt: Notbetrieb |
| `go-config.test.mjs` | Kaputte `config.toml` im Betrieb – es gilt die letzte gültige Fassung, alle Sitzungen enden, Meldung an den Admin; ein Neustart nimmt die Kopie, die reparierte Datei gilt wieder; ein bloßer Hinweis beendet keine Sitzung; eine geänderte Fassung gilt erst nach 2 s Ruhe; `listen = "unix:…"` ohne oder mit vertipptem `proxy_client_ip_header` ist fehlerhaft; die Kopie ist 0600 (nur Linux) |
| `go-watch.test.mjs` | Der Prüf-Lauf im Server, wo er bewusst anders regelt als der PHP-Wächter – „Dashboard DEFEKT“ ab dem zweiten vollen Lauf (Speicher-Selbsttest statt `api/health.php`), ein unbrauchbarer Status-Key ist ein Fehlschlag, nach gescheitertem Versand frühestens 15 min später, keine Geister-Meldung nach einer Auszeit des Servers, verworfene Laufzeitdaten: genau eine Meldung |
| `go-driver.test.mjs` | Der Treiber selbst – Starten, Anhalten, hartes Beenden, zweiter Server auf demselben Ordner, Konfiguration und der Wächter, der nie ein fremdes `bark_host` schreibt, Neustarts ohne tote Verbindungen, jeder Helfer schreibt, was der Server annimmt, die Prüfung nach jedem Start, Sichern scheitern lassen |

Die `go-*.test.mjs` sind die Fälle, die beim Neubau (bis 12/2026) nur für
die Go-Fassung galten oder sich nur bei ihr fragen ließen; sie fassen als
einzige den Datenordner roh an (`backend.files`, dazu `hardKill()`,
`writeRawConfig()`, `health()`, `cli()`; nur lesend auch der Mitschreiber
unten). Dazu, ohne eigene Fälle:
`harness.mjs` (Prüfstand, Bark-Attrappe, Helfer der Tests, gemeinsame
Prüfung der Eingaben), `harness-go.mjs` (der Treiber für `fw-alarm serve`),
`webauthn-soft.mjs` (Software-Authenticator für Passkeys samt
`passkeyBackend` – `public_base_url` = `http://localhost:<port>`, auch nach
`configure()` und `reset()` – und den Wegen `addPasskey`, `passkeyLogin`,
`cookieSession`), `serve.mjs` (ein Dashboard von Hand) und
`record-passkey.mjs` (Mitschreiber für Prüf-Daten echter Geräte, siehe
unten).

## Regeln für neue Tests

- **Nur Beobachtbares prüfen:** HTTP-Antwort, Bark-Attrappe (`backend.bark`),
  Antworten der Dashboard-API (`session()`), gespeicherter Zustand über
  `backend.state` (Liste der Helfer und ihr Vertrag oben in `harness.mjs`,
  „ABSICHTS-HELFER“). Nie interne Namen der Implementierung; eine Datei des
  Servers nur in `go-*.test.mjs` über `backend.files`.
- **Sagen, was man will – jeder Helfer mit `await`:** „Seit 20 Minuten
  offline“ entsteht durch `await backend.state.ageBoxStatus(1200)`, nicht
  durch Warten; Merker des Wächters über `ageMark`/`setMarks`, Stummschaltungen
  über `ageMute`, der laufende Befehl über `ageCommand`/`setCommand`, die
  Bremse am Kurzbefehl-Link über `ageMuteThrottle`, Verlaufs-Einträge über
  `ageLog` (als einziger relativ: „um s älter“). Herstellen: `seedRecipients`
  (nur gültige Einträge), `seedLog`, `setWatcher`. Lesen, wie gespeichert:
  `recipients()`, `recipient(id)`, `listVersion()`, `demo()`, `command()`,
  `log()`, `muteFailures()`, `notifyStored()` …
- **Speichern scheitern lassen:** `backend.storage.fail('selftest' | 'durable'
  | 'history' | 'volatile')` und `repair(...)`; was das im Datenordner
  heißt, steht oben in `harness-go.mjs`.
- **Langer Verlauf:** `backend.state.seedLog([...])` legt Einträge roh in den
  Verlauf (`{ rotated: true }` = die ältere Datei) – statt hunderter Aktionen.
- **Texte mit dem Namen der Konfigurationsdatei** bauen die Erwartung aus
  `backend.words.configFile` (`config.toml`).
- **Bark-Attrappe steuern:** `backend.bark` merkt sich jede Anfrage
  (`mark()`, `since(mark)`, `to(key, mark)`); die Antwort folgt dem Anfang
  des Keys (`fail…` 500, `bad…` 400, `slow…` nach `slowMs`, `drop…`
  Verbindung gekappt) oder `bark.respond = (anfrage) => ({ status, delayMs,
  drop, headers, body })` – `headers` (z.B. `location` für eine Umleitung)
  und `body` (Rumpf statt der kleinen JSON-Antwort).
- **Neustart:** `backend.stopServer()` und `backend.startServer()` (z.B. „die
  Sperre übersteht einen Neustart des Servers“); `hardKill()` und
  `startServer({ expectUnhealthy: true })` nur in `go-*.test.mjs`.
- **„Während“ wirklich während:** Wer prüft, was geschieht, solange ein Alarm
  läuft, wartet auf die Anfrage des langsamen Empfängers bei der Attrappe
  und merkt das Ende in einem Merker (`go-concurrency.test.mjs`,
  `alarmRunning()` liefert `{ result, settled }`) – eine async-Funktion, die
  das Promise des Alarms zurückgibt, ließe `await` bis zu dessen Ende
  warten, und der Fall prüfte nichts.
- **Regel geändert:** Eine bewusst geänderte Regel bekommt ihren Test hier
  und eine Zeile in der Tabelle „Rule → test“ im Plan
  (`docs/superpowers/plans/2026-11-17-go-server-neubau.md`); ein Fall wird
  nie verbogen, damit er grün wird.
- **Anmelden:** `session(backend, READER)` für die API, `rawLogin(...)` für die
  rohe Antwort des Anmeldeformulars (Weiterleitung, Cookie, Fehlerseite).
- **Meldungen nach der Antwort:** Der Server verschickt manches erst, nachdem
  er geantwortet hat – dafür `waitFor(...)`, für „es darf nichts kommen“
  `settle()`.
- **Jeder Test für sich:** `beforeEach` setzt Datenordner, Konfiguration und
  Attrappe zurück (`backend.reset()`).
- **Alte und neue Firmware:** `box().status()` sendet die Felder des Stands
  auf `main`, `box().oldStatus()` die der Box im Betrieb (ohne `alarm_seq`,
  `alarm_source`, `core`, `max_alloc_heap`, `alarm_gaveup`).
- Übersprungen nur unter Windows: „die Kopie config.last-good.toml darf nur
  der Server lesen (0600)“ (`go-config.test.mjs`, Rechte-Bits).

## Der Treiber (`harness-go.mjs`)

`harness.mjs` hält alles Gemeinsame: Prüfstand, Bark-Attrappe, die Helfer
der Tests und die Prüfungen der Eingaben. Der Treiber liefert `kind`,
`base`, `dataDir`, `words`, `barkHost`, `configure()`, `reset()`,
`runWatchdog()`, `startServer()`/`stopServer()`, `serverLog()`, `stop()`
und jeden Absichts-Helfer unter `state` und `storage`; `startBackend()`
prüft all das gleich nach dem Start und bricht ab, wenn etwas fehlt.
`barkHost` ist das `bark_host`, das der Server wirklich liest (die eine
Zeile in `config.toml`): Der Treiber prüft VOR dem Start, dass es genau die
eigene Bark-Attrappe ist, sonst startet er nicht. `startBackend({ config,
port })`: Abweichungen von der Standard-Konfiguration ab dem Start bzw. ein
fester Port (Handarbeit, `serve.mjs`).

Der Treiber startet `fw-alarm serve` mit eigenem `config.toml`, Datenordner
und Steuer-Socket im Temp-Ordner. Zustand ändert er, indem er den Server
geordnet anhält (`fw-alarm stop`), die Dateien des Datenordners ändert und
neu startet; gelesen wird nach `fw-alarm flush`. Nach jedem Start prüft er,
dass der Server gesund ist und nichts abgelehnt hat – sonst wirft er mit
der Ausgabe des Servers (Einzelheiten oben in `harness-go.mjs`). Keine
Konfiguration, die er schreibt, zeigt je auf einen fremden Bark-Server: Jeder
Konfigurationstext, gültig oder kaputt, trägt genau eine Zeile
`bark_host = "http://127.0.0.1:<port>"` (oder `bark_host = ""`), sonst
nirgends `bark_host` vor einem `=` und nie `"""`/`'''` – wer eine kaputte
Datei braucht, schreibt die Zeile plus seinen Unsinn. Dateinamen in
`backend.files` gibt es nur in einer Schreibweise (klein, `a-z 0-9 . _ -`,
kein Punkt am Ende). `backend.cli()` nimmt einen eigenen Schalter für
Konfiguration oder Kopie (jede Schreibweise) nur bei `check-config` an; jeder
Befehl, der `--last-good` kennt (`serve`, `health`, `check`, `flush`,
`reload`, `stop`, `report-failure`), bekommt die Kopie des Prüfstands – nie
die am Standardort, die der Wächter nie sah. `reset()` vor jedem Fall
kostet etwa eine halbe Sekunde.

## Passkeys: was wo geprüft wird

Von außen (hier): `dashboard-passkey.test.mjs` und `go-passkey.test.mjs`
mit dem Software-Authenticator `webauthn-soft.mjs`; die Oberfläche in
Chrome das Szenario `passkey` (`tests/dashboard/e2e/`). Den Leser und die
Prüfungen selbst prüft Go in `internal/webauthn` (`go test
./internal/webauthn`, auch in `bash tools/check-go.sh`): je benannter
Prüfung ein Fall (`TestEveryCheckIsLoadBearing`), jeder Schritt von
WebAuthn §7.1/§7.2 zugeordnet (`TestSpecStepsMapped`), Prüf-Daten echter
Browser (`TestRecordedFixtures`, unten) und Fuzz-Ziele, deren Startmengen
in jedem Lauf mitlaufen. Länger fuzzen, je Ziel (`FuzzCBOR`,
`FuzzCOSEKey`, `FuzzAuthData`, `FuzzClientData`, `FuzzVerifyAssertion`):

```bash
go test ./internal/webauthn -run '^$' -fuzz=FuzzCBOR -fuzztime=10m -fuzzminimizetime=200x
```

Ohne `-fuzzminimizetime=200x` bleibt der Zähler beim Verkleinern einer
neuen Eingabe stehen. Findet der Fuzzer etwas, legt Go die Eingabe unter
`internal/webauthn/testdata/fuzz/<Ziel>/` ab – committen, dann läuft sie in
jedem `go test` mit.

## Prüf-Daten echter Geräte (Mitschreiber)

`TestRecordedFixtures` (`go test ./internal/webauthn -run Fixtures`) prüft,
dass der Server echte Passkey-Daten weiter annimmt. Die Daten von Chrome
schreibt das Chrome-Szenario `passkey`; die eines echten Windows-PCs und
eines echten iPhones nimmt `record-passkey.mjs` auf. Die Dateien landen
unter `internal/webauthn/testdata/` und enthalten nur öffentliche
Schlüssel, Zufalls-IDs und die Adresse der Aufnahme – keine Passwörter,
Cookies oder Tokens. Beides ist ein **einmaliger** Schritt nach dem Bau
(Spec §17 Schritt 3, am echten Gerät – das kann nur der Admin). Die Tests
brauchen die Dateien nicht: Ohne sie prüft `TestRecordedFixtures` die von
Chrome, und alles läuft wie bisher.

**Windows Hello (am PC, etwa 5 Minuten).** In Git Bash im Repo:

1. Programm bauen: `bash tools/test-go.sh tests/backend/go-web.test.mjs`
   (baut `bin/fw-alarm.exe` und lässt nur eine kurze Testdatei laufen).
2. Mitschreiber starten:
   ```bash
   FW_GO_BIN="$(pwd -W)/bin/fw-alarm.exe" node tests/backend/record-passkey.mjs serve --name windows-hello
   ```
   Er startet ein Übungs-Dashboard nur auf diesem PC (keine echten
   Empfänger, keine echten Bark-Meldungen) und nennt eine Adresse
   `http://localhost:<Zahl>/`.
3. Genau diese Adresse in Chrome oder Edge öffnen (mit `localhost`, nicht
   `127.0.0.1`), anmelden mit `admin` / `test`.
4. Einstellungen → Passkeys → „Passkey hinzufügen“: Name beliebig,
   Passwort `test`, „Weiter“, „Passkey anlegen“, dann mit Windows Hello
   bestätigen (PIN, Gesicht oder Finger). Im Fenster des Mitschreibers
   steht „Anlage mitgeschrieben (…)“.
5. Abmelden (Einstellungen → „Abmelden“), auf der Anmeldeseite „Mit Passkey
   anmelden“, mit Windows Hello bestätigen. Der Mitschreiber meldet
   „Anmeldung mitgeschrieben (…)“.
6. Im Fenster des Mitschreibers Strg+C.
7. Prüfen: `bash tools/check-go.sh` (enthält den Go-Test). Dann die neuen
   Dateien `internal/webauthn/testdata/windows-hello-*.json` committen.

Der Algorithmus steht schon im Dateinamen (etwa
`windows-hello-rs256-registration-1.json` und
`windows-hello-rs256-assertion-1.json`) – der Test prüft ihn mit.
Den Übungs-Passkey „localhost“ kann man danach in Windows löschen
(Einstellungen → Konten → Passkeys); er schadet aber auch nicht.

Eine Anlage oder Anmeldung, die der Server ablehnt, schreibt der
Mitschreiber nicht auf (er meldet „abgelehnt“ mit dem Code des Servers).

**iPhone (aus einer Sicherung, etwa 2 Minuten).** Voraussetzung: Am iPhone
ist im echten Dashboard ein Passkey angelegt (Spec §17 Schritt 2, etwa mit
dem Namen „iPhone“), und danach lief eine Sicherung (`bash
server/backup.sh`, siehe `server/README.md`). In Git Bash im Repo, mit dem
Namen der neuesten Sicherung statt `<Zeit>`:

```bash
mkdir ~/fw-passkey-tmp
tar -xzf ~/fw-alarm-backups/fw-alarm-go-<Zeit>.tgz -C ~/fw-passkey-tmp var/lib/fw-alarm/passkeys.json
node tests/backend/record-passkey.mjs from-passkeys ~/fw-passkey-tmp/var/lib/fw-alarm/passkeys.json --label iPhone --name iphone
rm -rf ~/fw-passkey-tmp
```

`--label` ist der Name des Passkeys, wie ihn das Dashboard zeigt. Das
schreibt `internal/webauthn/testdata/iphone-es256-registration-1.json` – nur die
Daten der Anlage dieses einen Passkeys; aus der Datei gibt es sonst nichts
aus. Gibt es keinen oder mehrere Passkeys mit diesem Namen, bricht es ab.
Die ausgepackte `passkeys.json` enthält mehr (etwa ein Kennzeichen der
Zugangsdaten): Den Ordner deshalb wie oben gleich wieder löschen, nie ins
Repo legen. Dann wie oben `bash tools/check-go.sh` und die neue Datei
committen.

**Selbsttest des Mitschreibers** (ohne Geräte, mit dem
Software-Authenticator):

```bash
FW_GO_BIN="$(pwd -W)/bin/fw-alarm.exe" node tests/backend/record-passkey.mjs self-test
```

Er nimmt Anlagen und Anmeldungen (ES256, RS256, auch als multipart wie die
Oberfläche) und eine Anlage aus der `passkeys.json` des Prüfstands in einem
Temp-Ordner auf, lässt `go test ./internal/webauthn -run Fixtures` mit
`FW_WEBAUTHN_FIXTURES=<Temp-Ordner>` darüber laufen (der Test liest diesen
Ordner zusätzlich zu `testdata/`; nur ein absoluter Pfad, denn `go test`
läuft in `internal/webauthn`) und räumt auf; unter `testdata/` bleibt
nichts.
