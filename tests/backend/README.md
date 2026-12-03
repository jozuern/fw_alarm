# Server-Tests (Maßstab für jede Fassung des Dashboard-Servers)

Diese Tests prüfen die Server-Seite von außen: was die Box, der Außen-Wächter,
ein Kurzbefehl und das Dashboard über HTTP sehen, was bei Bark ankommt und was
der Server gespeichert hat. Sie kennen keine PHP-Funktion und keine Datei beim
Namen – dieselben Tests besteht auch die Go-Fassung (gebaut, bis zum
Umschalten nicht in Betrieb; Treiber `harness-go.mjs`, siehe unten). Wer
eine Regel der Server-Seite ändert oder ergänzt, schreibt den Test dazu hier
– gemeinsam für beide Fassungen und, wo die Box beteiligt ist, für alte und
neue Firmware.

```bash
node --test "tests/backend/*.test.mjs"            # alles gegen PHP (ca. 1 min)
node --test "tests/backend/box-poll-ack.test.mjs" # eine Datei
bash tools/test-go.sh                             # alles gegen Go (ca. 2 min)
bash tools/test-go.sh tests/backend/session.test.mjs   # gegen Go: genau diese Datei
node tests/backend/parity.mjs                     # Gleichlauf PHP und Go auf der Fixture (ca. 3 min)
```

GitHub lässt bei jedem Push `bash tools/test-go.sh` laufen (Job
„server-tests“); gegen PHP laufen sie bisher nur auf dem PC.

Voraussetzung: Node 24 und `php` (8.3) im Pfad, für Go zusätzlich Go (das
Skript findet die Installation pro Benutzer selbst). Kein Chrome, kein npm,
keine Sandbox von Hand: Jede Testdatei startet über `harness.mjs` ihr eigenes
Dashboard (`php -S` bzw. `fw-alarm serve` auf einem freien Port, leerer
Datenordner im Temp-Ordner) und eine Bark-Attrappe im Testprozess; am Ende
wird alles entfernt (`FW_KEEP=1` lässt den Ordner zum Nachsehen liegen).
Von Hand: `node tests/backend/serve.mjs [--port 8787]` startet dasselbe Dashboard
und gibt die Adresse aus (bis Strg+C). Dieselbe Fassung (`FW_BACKEND`) fahren
die Chrome-Szenarien (`tests/dashboard/e2e/run.mjs`, README unter `tests/dashboard/e2e/`).

| Datei | Was sie festhält |
|---|---|
| `box-status.test.mjs` | Status-Push: Token, gespeicherte Felder, Relaisalarm und Neustart im Verlauf, veraltete Pushs, fremde Boards samt Zeitfenster des Hinweises (7 Tage, 24 Std) – jede Regel auch mit der alten Firmware |
| `box-poll-ack.test.mjs` | Befehle: Klartext-Antwort, Token nur im Rumpf, Auslieferung höchstens einmal, Quittung, Verfall, Nummern, Sicherungen des Demo-Alarms (auch alte Firmware), Hinweis auf die Sperrzeit nach einem Demo-Alarm (nur alte Firmware), Aufräumen im Poll samt Meldung `mute_expired` erst nach dem Sichern |
| `box-keys.test.mjs` | Empfängerliste für die Box: Format, Stumm, Demo, Grenzen der Liste, Versionen und ids |
| `alive.test.mjs` | Lebenszeichen für den Außen-Wächter |
| `mute-link.test.mjs` | Kurzbefehl-Link: Text und Browser-Seite, Vorschauen, Bremse (übersteht einen Neustart, höchstens 500 gezählte Absender), dauerhaft stumm |
| `watchdog.test.mjs` | Wächter: Box offline/wieder da, Selbsttest, Erinnerungen, Außen-Wächter, wie Meldungen rausgehen; Box offline und Auffälligkeiten auch mit der alten Firmware (ohne `max_alloc_heap`) |
| `alarm-send.test.mjs` | Alarm, Entwarnung und Test-Push direkt an Bark: Felder, Empfänger, bestätigter Modus, Teilausfall (auch Umleitung und große Antwort von Bark), Nachsendung |
| `session.test.mjs` | Anmeldung und Sitzung: Cookie, keine Sitzung für Unbekannte, `Sec-Fetch-Site`, Passwortwechsel, Abmelden, `classic.php`, Bremse gegen Durchprobieren (IPv4 einzeln, IPv6 je /64, übersteht einen Neustart, 1 s Pause je Fehlversuch), hinter einem Proxy, Anmeldung ohne Sichern, Sicherheits-Kopfzeilen an jeder Antwort (auch an einer 404 der App) |
| `dashboard-access.test.mjs` | Zugangsregeln aller Dashboard-Aktionen (Anmeldung, Methode, CSRF als Kopfzeile oder Feld, Rolle), Felder der Status-Antwort |
| `dashboard-keys.test.mjs` | Empfänger pflegen: umbenennen, Key ersetzen (entwertet den alten `key=`-Link), Telefonnummer, neue Kurzbefehl-Links, „laut“ beendet „dauerhaft stumm“, Datenordner nicht beschreibbar |
| `dashboard-settings.test.mjs` | Einstellung „Automatisch wieder laut nach“: Stufen, Wert aus der Konfiguration, Verlauf |
| `dashboard-notify.test.mjs` | Meldungen an den Admin: Liste, Einstellen, Probe-Meldung, Meldungen bei der Anmeldung |
| `dashboard-log.test.mjs` | Verlauf im Dashboard: freigegebene Felder, Filter, Menge, rotierte Datei, Rotation ab 5 MB |
| `php-storage.test.mjs` | Nur PHP (unter einer anderen Fassung übersprungen): was allein an PHPs Ablage hängt (Sperren, kaputte Dateien, `.bak`, `health_check_url`, Wächter als eigener Prozess) und was die Go-Fassung bewusst anders regelt – die Fälle stehen unverändert so da wie in ihrer Herkunftsdatei |
| `php-health.test.mjs` | Nur PHP: Selbsttest des Datenordners (`api/health.php`): Antwort, Störungen, über einen Proxy 404 |
| `go-box.test.mjs` | Nur Go: Box-Protokoll, wo die Go-Fassung bewusst anders regelt – eine höhere Listen-Version der Box hebt die des Servers sofort darüber (nur die eingestellte Box) |
| `go-storage.test.mjs` | Nur Go: die Gegenstücke zu `php-storage.test.mjs` – was gilt, wenn nichts gesichert werden kann (der Status-Push gilt im Speicher und wird mit 200 bestätigt; der Poll antwortet 200 `type=NONE` und liefert einen Befehl erst aus, wenn „ausgeliefert“ gesichert ist; ein Poll ohne Neues schreibt keine Datei; der Alarm geht raus) und der Notbetrieb (Alarm an die Not-Kopie, ohne sie an die Not-Liste; eine im Demo-Modus gesicherte Not-Kopie zeigt der Status als Demo-Modus; eine von Hand verdorbene Not-Kopie: die gültigen, einmaligen, ersten 10; eine verlorene Not-Kopie schreibt der nächste Start neu) |
| `go-web.test.mjs` | Nur Go: nur die Adressen der Tabelle antworten (alles andere 404 ohne Rumpf und ohne Umleitung), mehrfache Schrägstriche ohne Umleitung, Rumpf über 64 kB: 413 (unter PHP antwortet hier `php -S`, nicht Nginx) |
| `go-guard.test.mjs` | Nur Go: Probe-Sperre – Alarm, Entwarnung, Test-Push und Info „wieder laut“ nur an die freigegebenen Keys, eine abgelaufene hält nichts, eine mehr als 3 Stunden voraus wird nicht angenommen |
| `go-session.test.mjs` | Nur Go: keine gespeicherte Sitzung für Unbekannte (`sessions.json` des Servers), welche Antwort welches Cookie setzt – Sitzung und Geräte-Ausweis `boss925_device` (Sitzung zuerst), Abmelden löscht nur die Sitzung |
| `go-concurrency.test.mjs` | Nur Go: viele Anfragen zugleich – ein Befehl geht bei 20 gleichzeitigen Polls genau einmal hinaus, die Bremse der Anmeldung zählt gleichzeitige Versuche richtig, gleichzeitige Änderungen gehen nicht verloren (ids, Tokens, Version), und keine Antwort an Box, Kurzbefehl oder Dashboard wartet auf Bark (auch nicht auf Meldungen an den Admin wie `box_restart`, `mute_changed`); festgehaltene große Rümpfe und viele Verbindungen, die einen Rumpf nur ankündigen, halten Box und „Alarm an alle“ nicht auf |
| `go-restart.test.mjs` | Nur Go: Neustart und hartes Ende – ein Neustart verliert nichts, Anhalten wartet einen laufenden Alarm ab, nach einem harten Ende kein Befehl doppelt, kein Relaisalarm doppelt oder verloren, ein unterbrochener Alarm wird gemeldet und nie von selbst nachgesendet; zweites `serve` auf demselben Ordner; kaputte Zustandsdatei: Rückfall auf die Vorfassung mit Rücksprung der Nummern (+ 1000), beide kaputt: Notbetrieb |
| `go-config.test.mjs` | Nur Go: kaputte `config.toml` im Betrieb – es gilt die letzte gültige Fassung, alle Sitzungen enden, Meldung an den Admin; ein Neustart nimmt die Kopie, die reparierte Datei gilt wieder; ein bloßer Hinweis beendet keine Sitzung; eine geänderte Fassung gilt erst nach 2 s Ruhe; `listen = "unix:…"` ohne oder mit vertipptem `proxy_client_ip_header` ist fehlerhaft; die Kopie ist 0600 (nur Linux) |
| `go-watch.test.mjs` | Nur Go: der Prüf-Lauf im Server, wo er bewusst anders regelt – „Dashboard DEFEKT“ ab dem zweiten vollen Lauf (Speicher-Selbsttest statt `api/health.php`), ein unbrauchbarer Status-Key ist ein Fehlschlag, nach gescheitertem Versand frühestens 15 min später, keine Geister-Meldung nach einer Auszeit des Servers, verworfene Laufzeitdaten: genau eine Meldung |
| `parity.test.mjs` | Der Gleichlauf selbst (ohne Server, ein Fall nur mit `FW_GO_BIN`): Ausgabe ohne Token, Telefonnummer, Namen und Benutzer der Daten (auch in der ASCII-Form der Bark-Texte, erst ersetzen, dann kürzen), Zeiten nur mit Grenzen, jeder Bark-Key der Kopie ersetzt, `FW_PARITY_DUMP` mit `--data` abgelehnt |
| `go-driver.test.mjs` | Nur Go: der Treiber selbst – Starten, Anhalten, hartes Beenden, zweiter Server auf demselben Ordner, Konfiguration und der Wächter, der nie ein fremdes `bark_host` schreibt, Neustarts ohne tote Verbindungen, jeder Helfer schreibt, was der Server annimmt, die Prüfung nach jedem Start, Sichern scheitern lassen |

Dazu, ohne eigene Fälle: `harness.mjs` (Prüfstand, Bark-Attrappe, Helfer
der Tests, gemeinsame Prüfung der Eingaben), `harness-php.mjs` und
`harness-go.mjs` (die Treiber), `serve.mjs` (ein Dashboard von Hand),
`parity.mjs` (Gleichlauf, unten) und `fixtures/php-data/` (künstlicher
Datenordner der PHP-Fassung samt `config.json` für Übernahme und Gleichlauf,
erzeugt von `make.php` darin). Mit PHP verschwinden beim Aufräumen
(Aufgabe 37): `php-*.test.mjs`, `harness-php.mjs`, `parity.mjs`,
`parity.test.mjs` und die Fixture.

## Regeln für neue Tests

- **Nur Beobachtbares prüfen:** HTTP-Antwort, Bark-Attrappe (`backend.bark`),
  Antworten der Dashboard-API (`session()`), gespeicherter Zustand über
  `backend.state` (Liste der Helfer und ihr Vertrag oben in `harness.mjs`,
  „ABSICHTS-HELFER“). Nie interne Namen der Implementierung, nie eine Datei
  des Servers.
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
  | 'history' | 'volatile')` und `repair(...)`; was das bei PHP heißt, steht
  über `PHP_STORAGE` in `harness-php.mjs`, bei Go oben in `harness-go.mjs`.
- **Langer Verlauf:** `backend.state.seedLog([...])` legt Einträge roh in den
  Verlauf (`{ rotated: true }` = die ältere Datei) – statt hunderter Aktionen.
- **Texte mit dem Namen der Konfigurationsdatei** bauen die Erwartung aus
  `backend.words.configFile` (`config.php` bzw. `config.toml`).
- **Nur eine Fassung:** `php-*.test.mjs` prüfen, was allein an PHPs Ablage
  hängt, und fassen als einzige die Dateien von PHP an (`backend.data`);
  `go-*.test.mjs` prüfen, was sich nur die Go-Fassung fragen lässt, und
  fassen als einzige ihren Datenordner roh an (`backend.files`, dazu
  `hardKill()`, `writeRawConfig()`, `health()`, `cli()`). Eine
  solche Datei hängt alles an EIN `describe` mit
  `{ skip: BACKEND_KIND !== 'php' && 'nur PHP' }` (bzw. `'go'`). Auch die
  Chrome-Szenarien unter `tests/dashboard/e2e/` kommen ohne `backend.data`
  aus.
- **Bark-Attrappe steuern:** `backend.bark` merkt sich jede Anfrage
  (`mark()`, `since(mark)`, `to(key, mark)`); die Antwort folgt dem Anfang
  des Keys (`fail…` 500, `bad…` 400, `slow…` nach `slowMs`, `drop…`
  Verbindung gekappt) oder `bark.respond = (anfrage) => ({ status, delayMs,
  drop, headers, body })` – `headers` (z.B. `location` für eine Umleitung)
  und `body` (Rumpf statt der kleinen JSON-Antwort) gibt es seit
  Aufgabe 32.
- **Neustart in einem gemeinsamen Fall:** `backend.stopServer()` und
  `backend.startServer()` kennen beide Treiber (z.B. „die Sperre übersteht
  einen Neustart des Servers“); was nur Go kann (`hardKill()`,
  `startServer({ expectUnhealthy: true })` …), gehört nach `go-*.test.mjs`.
- **„Während“ wirklich während:** Wer prüft, was geschieht, solange ein Alarm
  läuft, wartet auf die Anfrage des langsamen Empfängers bei der Attrappe
  und merkt das Ende in einem Merker (`go-concurrency.test.mjs`,
  `alarmRunning()` liefert `{ result, settled }`) – eine async-Funktion, die
  das Promise des Alarms zurückgibt, ließe `await` bis zu dessen Ende
  warten, und der Fall prüfte nichts.
- **Abweichung nach Plan:** Wird ein gemeinsamer Fall unter Go rot, weil der
  Entwurf (`docs/superpowers/specs/2026-11-17-go-server-neubau-design.md`,
  §7) die Regel ändert, wird er NICHT verbogen: Er zieht unverändert und als
  Ganzes nach `php-*.test.mjs`, sein Gegenstück mit allem, was weiter gilt,
  kommt nach `go-*.test.mjs`, und die Tabelle „Rule → test“ im Plan bekommt
  eine Zeile. Eine Abweichung, die der Entwurf nicht nennt, ist ein Befund –
  anhalten und melden.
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
- Der Test-Server von PHP bedient unter Windows nur eine Anfrage zugleich:
  Regeln über gleichzeitige Anfragen lassen sich hier nicht prüfen (unter Go:
  `go-concurrency.test.mjs`). Er
  antwortet außerdem erst, wenn auch die Arbeit „nach der Antwort“ erledigt
  ist (`fastcgi_finish_request()` gibt es nur unter PHP-FPM).
- Unter PHP übersprungen (`backend.kind === 'php'`, Hinweis in der Ausgabe):
  „länger als 12 Std ohne Anfrage“ (`session.test.mjs`, die Sitzungen von PHP
  liegen außerhalb des Prüfstands) und „die Antwort auf die Anmeldung wartet
  nicht auf Bark“ (`dashboard-notify.test.mjs`, siehe oben); ohne
  `FW_GO_BIN` außerdem „die Zusammenfassung der Übernahme nennt danach
  keinen Namen und kein Token“ (`parity.test.mjs`, braucht `fw-alarm`). Unter
  Go übersprungen nur unter Windows: „die Kopie config.last-good.toml darf nur
  der Server lesen (0600)“ (`go-config.test.mjs`, Rechte-Bits).

## Eine andere Server-Fassung prüfen

`FW_BACKEND` wählt den Treiber (im Test als `BACKEND_KIND`): `php` (Standard,
`harness-php.mjs`) oder `go` (`harness-go.mjs`, Programm aus `FW_GO_BIN`).
`harness.mjs` lädt ihn und hält alles Gemeinsame: Prüfstand, Bark-Attrappe,
die Helfer der Tests und die Prüfungen der Eingaben, die für jeden Treiber
gleich sind (dieselbe falsche Eingabe, derselbe Fehler). Ein Treiber liefert
`kind`, `base`, `dataDir`, `words`, `barkHost`, `configure()`, `reset()`,
`runWatchdog()`, `startServer()`/`stopServer()`, `serverLog()`, `stop()`
und jeden Absichts-Helfer unter `state` und `storage`; `startBackend()`
prüft all das gleich nach dem Start des Treibers und bricht ab, wenn etwas
fehlt. Alles andere (Attrappe, übrige Helfer, Tests) bleibt gleich.
`barkHost` ist das `bark_host`, das der Server wirklich liest (PHP: was
`config.php` liefert, Go: die eine Zeile in `config.toml`): Jeder Treiber
prüft VOR dem Start, dass es genau seine Bark-Attrappe ist, sonst startet
er nicht.

`startBackend({ kind, seed })`: `kind` (`'php'`/`'go'`) schlägt
`FW_BACKEND`; `seed = { data: <Datenordner der PHP-Fassung>, configJson:
<config.php als JSON> }` startet statt auf einem leeren Ordner auf diesen
Daten – PHP kopiert den Ordner in seinen Datenordner und nimmt NUR das JSON
als Konfiguration (ohne `config.example.php` darunter: ein fehlender
Schlüssel hat wie im Betrieb den Standard aus dem PHP-Code), Go übernimmt die Daten mit `fw-alarm import-php` und
nimmt die dabei geschriebene `config.toml`. Beide ersetzen gleich (Namen in
`backend.seedReplaced`): `bark_host` (die eigene Attrappe), die Hashes der
Tokens (Box; Außen-Wächter nur, wenn die Daten einen tragen), die Zugänge
`ADMIN`/`READER`, und jeder behält seinen Ablageort (PHP `data_dir`,
`health_check_url`; Go `state_dir`, `listen`, `control_socket`,
`check_interval_seconds = 0`). `reset()` stellt dann die übernommenen Daten
wieder her.

## Gleichlauf: PHP und Go auf denselben Daten (`parity.mjs`)

```bash
node tests/backend/parity.mjs                                      # die Fixture
node tests/backend/parity.mjs --data <ordner> --config-json <datei>  # andere Daten (nur auf dem PC)
```

Startet beide Fassungen nebeneinander auf einer Kopie derselben Daten
(Standard: die künstliche Fixture `fixtures/php-data/`, neu erzeugt mit
`php tests/backend/fixtures/php-data/make.php`), schickt beiden dieselbe
Liste von Anfragen (jede Adresse mit GET/POST/HEAD/PUT/DELETE, Anmeldung,
Lesen in beiden Rollen, Box alt und neu, Außen-Wächter, Kurzbefehl-Link,
Wächter in vier Lagen, Alarm/Entwarnung LIVE und im Demo-Modus mit einem
scheiternden Empfänger, Test-Push, Nachsendung) und vergleicht je Anfrage
Status, die wichtigen Kopfzeilen, den Rumpf und was bei der Bark-Attrappe
ankam (Zeitstempel maskiert, aber eigens verglichen: höchstens 1 min
auseinander; `server_time`/`csrf`/`seen_age_seconds` und Cookie-Werte fort,
`?v=` maskiert). Zeiten dürfen nur abweichen, wenn sie von „jetzt“ abhängen:
Unix-Zeiten aus dem Lauf oder aus einem Helfer „vor s“ bis 3 s, ein Alter
(`…age…`) nur, wenn beide Antworten auf denselben Zeitpunkt zurückführen,
in Text-Zeilen HH:MM:SS bis 3 s und HH:MM bis 1 min. Jede Abweichung steht
mit beiden Werten in der Ausgabe; Rückgabe 1, sobald eine nicht in
`ALLOWED` steht (dort jede bewusste Abweichung mit ihrem § des Entwurfs).
Go baut das Skript selbst (oder `FW_GO_BIN`); `FW_PARITY_DUMP=<Teil des
Namens>` zeigt beide Antworten der passenden Anfragen ganz – nur für die
Fixture, mit `--data` lehnt das Skript ab.

**Ausgabe ohne persönliche Daten:** Alles, was das Skript ausgibt
(Abweichungen, Zusammenfassung der Übernahme, Fehler samt Ausgabe der
Server), ersetzt jedes Kurzbefehl-Token, jede Telefonnummer, jeden Namen
eines Empfängers und jeden Benutzernamen, den die Kopie kennt, durch
`<token#n>`, `<telefon#n>`, `<name#n>`, `<benutzer#n>` – in jeder Form, in
der er stehen kann (roh, als JSON, wie PHP ihn maskiert, und in der
ASCII-Form der Bark-Texte: „Jürgen Weiß“ auch als „Juergen Weiss“), auch
mit angehängtem s/es; in Abweichungen werden solche Felder mit unbekanntem
Wert ganz maskiert, gekürzt wird erst nach dem Ersetzen. Die Bark-Keys der
Kopie sind ohnehin erfunden. Geprüft in `parity.test.mjs` (läuft ohne
Server, die Zusammenfassung der Übernahme nur mit `FW_GO_BIN`).

**Bark-Keys ersetzen, immer:** Vor jedem Start kopiert das Skript Ordner und
JSON in einen eigenen Temp-Ordner (0700), ersetzt jeden Bark-Key
(Empfänger in `alarm_keys.json` und `.bak`, Demo-Empfänger in
`demo_mode.json` und `.bak`, `bark_keys_alarm`, `bark_key_status`, dazu
jeder volle Wert eines Felds `key`/`old_key`/`new_key`/`bark_key*` oder
`key=…` in irgendeiner Datei der Kopie) als Text in JEDER Datei der Kopie
durch einen erfundenen (`ersatzkey0001` …), sucht danach jeden alten Key
und jeden Wert dieser Gestalt und bricht ab, wenn einer nicht erfunden ist
(ebenso bei einem Key unter 5 Zeichen) – es gibt keinen Schalter, das zu
lassen. Ausgabe `Bark-Keys ersetzt: <n>, verblieben: 0`. Erst dann starten
die Server; beide müssen genau an ihre eigene Attrappe auf 127.0.0.1
senden, und am Ende prüft das Skript, dass jede Anfrage an beide Attrappen
einen erfundenen Key trug. Die Kopie und die Ordner beider Server werden
danach gelöscht, bei Strg+C erst nach dem Beenden der Server; bleibt doch
einer liegen, nennt ihn das Skript und endet mit 1 (`FW_KEEP=1` lässt sie
liegen – bei echten Daten dann selbst löschen).

**Echte Daten – nur am PC, nur so** (zuletzt am 01.12.2026: keine
Abweichung außerhalb von `ALLOWED`): das neueste Archiv aus
`~/fw-alarm-backups` in einen frischen Ordner mit Rechten 0700 außerhalb des
Repos und jedes Cloud-Ordners auspacken, `config.json` aus seiner
`config.php` mit `php -r` schreiben, die Ausgabe von `parity.mjs --data …
--config-json …` in eine Datei in diesem Ordner umleiten und davon NUR die
Zähl- und Urteilszeilen lesen:

```bash
grep -E '^(Bark-Keys ersetzt: |php: |go: |Ergebnis: |ABWEICHUNG – |  [a-z][a-z0-9_.-]*$|  in [0-9]+ Anfrage|FEHLER: |Gleichlauf abgebrochen|Gleichlauf nicht gestartet)' "$W/parity.txt"
grep -E '^  \| (Empfänger:|Listen-Version:|Nächste|Befehle:|Demo-Modus:|Zustand lesbar:)' "$W/parity.txt"
```

Nie die Wert-Zeilen einer Abweichung (`    PHP: …`/`    Go:  …`): Tokens,
Telefonnummern, Namen und Benutzer sind darin zwar ersetzt, andere Felder
(Freitext, Adresse der Box, Pfade) aber nicht – die liest nur der Nutzer
selbst. Erwartet: `Bark-Keys ersetzt: <n>, verblieben: 0`, beide Fassungen
senden an ihre eigene Attrappe, alle Bark-Anfragen mit erfundenem Key,
`Ergebnis: keine Abweichung außerhalb von ALLOWED.`. Danach den Ordner
löschen und nachsehen, dass er fort ist; nichts davon kommt ins Repo.

**Go:** `bash tools/test-go.sh [dateien…]` baut `bin/fw-alarm` (ohne CGO, mit
`vendor/`) und lässt die Dateien mit `FW_BACKEND=go` laufen; ohne Angabe alle
`tests/backend/*.test.mjs` (die nur für PHP überspringen sich selbst – so
auch GitHub, Job „server-tests“). Der Treiber startet `fw-alarm serve` auf einem freien
Port aus 20000–29999 mit eigenem `config.toml`, Datenordner und
Steuer-Socket im Temp-Ordner. Zustand ändert er, indem er den Server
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
die am Standardort, die der Wächter nie sah. Ein Lauf
mit `reset()` vor jedem Fall dauert dadurch etwa eine halbe Sekunde pro Fall
länger als unter PHP.

`FW_BACKEND_SRC=<Ordner>` prüft unter PHP eine Kopie von `nas_dashboard/`
statt des Repo-Stands – z.B. eine absichtlich verfälschte, um zu sehen, dass
die Tests anschlagen.
