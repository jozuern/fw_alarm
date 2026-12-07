# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Was dieses Projekt ist

ESP32-Firmware (Arduino-Framework, Board `esp32dev`) für eine inoffizielle
Feuerwehr-**Zusatz**alarmierung. Der ESP32 überwacht den potenzialfreien
Relaiskontakt eines Swissphone-Laders (DIN Pin 1→GND, Pin 3→GPIO27,
`INPUT_PULLUP`, LOW = Alarm). Schließt der Kontakt, sendet die Box über den Dienst
**Bark** einen iOS Critical Alert an alle Empfänger. Es wird **kein Funk/POCSAG
dekodiert** – einziger Eingang ist der trockene Relaiskontakt.

Kernprinzip im README betont und einzuhalten: **Zusatz, kein Ersatz** für den Melder.

## Wo was läuft

- **Dashboard**: auf der Oracle-VM (Always Free, Frankfurt, 1 OCPU / 1 GB +
  Auslagerungsdatei), erreichbar nur über den Cloudflare Tunnel als
  `https://alarm.tunero.dev/`. Seit dem 03.12.2026 ist es EIN Go-Programm,
  `fw-alarm`: der Dienst `fw-alarm.service` (`fw-alarm serve`, Benutzer
  `fwalarm`) hört seit dem 06.12.2026 nur auf dem Unix-Socket
  `/run/fw-alarm/http.sock` (`cloudflared` → `unix:/run/fw-alarm/http.sock`;
  Rückweg auf `127.0.0.1:8080` in `server/README.md`), Zustand
  `/var/lib/fw-alarm`, Konfiguration `/etc/fw-alarm/config.toml` (nur auf
  der VM); den Wächter erledigt das Programm selbst. Bis 11/2026 lief das
  Dashboard als PHP auf dem NAS, bis 03.12.2026 als PHP auf der VM; der
  PHP-Code steht nur noch in der Git-Geschichte, Nginx und PHP sind seit dem
  06.12.2026 von der VM entfernt (die PHP-Sicherungen auf dem PC sind
  ebenfalls gelöscht). Einrichtung, Einspielen, Prüfungen, Betrieb: `server/README.md`.
- **NAS (zu Hause)**: hält keine Daten des Dashboards mehr. Es ist (a) die
  **Brücke** (`nas_bridge/`): reicht die Aufrufe der Box (bis sie neu
  geflasht ist) und alte Kurzbefehl-Links serverseitig an die VM weiter, und
  (b) der **Außen-Wächter**: führt `cloud_watcher/fw-alarm-watch.sh` als
  DSM-Aufgabe aus und prüft die VM von außen.
- **Box**: unverändert; sie ruft bis zum Flashen weiter die alte NAS-Adresse
  auf. Ihre Bark-Alarme hängen an nichts davon.
- **Namen im Code** sind historisch geblieben (`nas_web`, `nas_alarm`,
  `NAS_ALIVE_URL`, die Adressen `api/*.php` und `dashboard_api.php`,
  Kommentare mit „NAS“ und Verweise der Go-Kommentare auf die frühere
  PHP-Fassung): Wo unten „NAS“ den Ort des Dashboards meint, ist heute der
  Server gemeint. Die Adressen samt `.php` bleiben – Box, Brücke,
  Kurzbefehle und Lesezeichen kennen sie. **Sichtbare** Texte sagen
  „Server“; „NAS“ steht dort nur noch für den Außen-Wächter
  (`tests/dashboard/wording.test.mjs` prüft das).
- **Einspielen**: `git push origin main`, dann `bash server/deploy.sh HEAD`
  (sichert zuerst mit `server/backup.sh`, spielt das Programm ein, altes
  Programm als `fw-alarm.prev`, Rückweg bei ungesundem `fw-alarm health`) und
  `bash server/check.sh public https://alarm.tunero.dev`. Die Oberfläche
  steckt im Programm (`web/webassets.go`). Die Skripte für root liegen auf
  der VM in `~/fw-server` (Kopie per `git archive HEAD server`, ohne die
  nicht versionierte `server/deploy.local`; `server/README.md`). Die Brücke
  wird per SMB auf das NAS kopiert (`nas_bridge/README.md`).
- **Sicherung**: Empfängerliste (Bark-Keys, Kurzbefehl-Tokens), Verlauf,
  Passkeys und Konfiguration gibt es nur auf der VM. `server/backup.sh` ruft
  vorher `fw-alarm flush` und `check-state` und holt `/var/lib/fw-alarm` samt
  `config.toml` als ein Archiv auf den PC (`~/fw-alarm-backups`,
  `fw-alarm-go-<Zeit>.tgz`, die letzten 30); `deploy.sh` ruft es VOR jeder
  Änderung auf dem Server auf und spielt auch dann ein, wenn die Sicherung
  scheitert (Warnung, Rückgabe 3). Weichen die Units auf der VM vom
  eingespielten Stand ab oder ließen sie sich nicht prüfen: Warnung,
  Rückgabe 4. Ist der neue Stand nicht gesund und meldet `check-state` von
  `fw-alarm.prev` ein neueres Schema, bleibt der neue Stand – Rückgabe 5,
  Weg zurück in `server/README.md` („Zurück über einen Wechsel des
  Dateiformats“); jeder andere Fehler von `check-state` hält den Rückweg
  nicht auf. Die Archive enthalten Geheimnisse: nie im
  Repo (das Skript bricht dann ab; `.gitignore` sperrt `*.tgz`,
  `config.toml` und die Zustandsdateien), in keinem Cloud-Ordner. Ein Archiv
  gilt erst nach der Prüfung als Sicherung (lesbar, `state.json` und
  `config.toml` enthalten, mit gebautem `bin/fw-alarm` auch `check-state` –
  meldet dieses nur ein neueres Schema, zählt mit Hinweis das `check-state`
  auf der VM) –
  eine gescheiterte löscht keine älteren. Zurückspielen: `server/README.md`.
  Tests: `node --test "tests/server/*.test.mjs"` (ssh als Attrappe).
- **Das Repo ist öffentlich**: keine echten Adressen (NAS, VM) in
  versionierten Dateien, nur Platzhalter (`dein-name.synology.me`, `<NAS>`,
  `<IP der VM>`); die VM-Adresse für `deploy.sh` steht in der nicht
  versionierten `server/deploy.local`.

## Der Server: `fw-alarm` (Go)

Der Server des Dashboards ist EIN Go-Programm `fw-alarm`. Es löste am
03.12.2026 die PHP-Fassung ab – innen neu gebaut, außen gleich (dieselben
Adressen, Antworten, Oberfläche und Regeln). Entwurf (§18 nennt, was der Bau
anders entschied): `docs/superpowers/specs/2026-11-17-go-server-neubau-design.md`,
Plan samt Tabelle „Rule → test“: `docs/superpowers/plans/2026-11-17-go-server-neubau.md`
(beide mit den Pfaden ihrer Zeit). Eine neue oder geänderte Server-Regel
gehört in den Go-Code samt Test in `tests/backend/` (siehe „Server-Tests“
unter „Architektur“). Kommentare im Go-Code nennen oft noch die PHP-Funktion,
deren Regel sie übernommen haben – das ist Geschichte, maßgeblich ist der
Go-Code.
- Aufbau: Modul `fwalarm` (`go.mod`, Go-Version festgeschrieben);
  `cmd/fw-alarm/` verteilt nur auf die Unterbefehle (einzige Stelle mit
  `os.Exit`), alles andere liegt in `internal/`: `clock`, `bg` (Arbeit
  nebenher, fängt Laufzeitfehler ab), `textde`, `fsutil` (Dateien dauerhaft
  schreiben: fsync, Umbenennen, fsync des Ordners), `config`, `model`
  (Dokumente und reine Regeln), `store` (Ablage), `bark`, `core`, `notify`,
  `alarmto` (an wen ein Alarm jetzt ginge: Liste, Not-Kopie, Not-Liste –
  genutzt von `dashapi`, `watch` und `app`), `logview`,
  `mutes`, `web` (Adressen, Formulare, Kopfzeilen, Proxy, Bremsen,
  Sitzungen, Anmeldung samt Passkey und Challenges, Seiten), `webauthn`
  (eigene, reine WebAuthn-Teilmenge: CBOR, COSE, authenticatorData,
  clientDataJSON, Prüfung von Anlage und Anmeldung – keine Dateien, kein
  Netz), `box` (`api/{status,poll,ack,keys}.php`),
  `mutelink` (Kurzbefehl-Link `api/mute.php`), `dashapi`
  (`dashboard_api.php`), `alive` (`api/alive.php`), `watch` (Prüf-Lauf),
  `control` (Steuer-Socket) und `app` (Verdrahtung von `serve` und alle
  Unterbefehle, systemd, Zugriffsprotokoll, geordnetes Beenden). Die
  Oberfläche liegt unter `web/` und wird über `web/webassets.go` (Paket
  `fwalarm/web`) ins Programm eingebettet. Die Zugangsregeln aller
  Dashboard-Aktionen stehen als EINE Tabelle in `internal/dashapi/actions.go`,
  die Arten der Meldungen an den Admin samt Möglichkeiten in
  `internal/notify/types.go` (`TestTablesMatchGolden` vergleicht sie mit
  `internal/notify/testdata/tables.golden.json` – neu schreiben mit
  `FW_WRITE_GOLDEN=1`; jede Meldung an den Admin geht durch `notify.Send`,
  Ausnahme `report-failure`),
  das Zurückschalten überfälliger Stummschaltungen samt Meldungen danach in
  `mutes.Expire` (Meldungen, die erst nach dem Sichern hinausdürfen, hängen
  über `Store.UpdateThen` am Sichern – auch an einem, das erst nach der Frist
  landet), die Regeln des Status-Pushs (Relaisalarm je Board, Quelle,
  veralteter Push, Neustart, fremdes Board) als reine Rechnung in
  `internal/model/status.go` (`EvaluatePush`, je Regel eine Zeile in
  `TestEvaluatePush` für alte und neue Firmware; `api/status.php`
  beantwortet jeden angenommenen Push sofort mit 200 `OK` – vor der Antwort
  nur Flüchtiges; die Übernahme einer höheren Listen-Version der Box läuft
  danach), der Hinweis auf mehrere Boards in `internal/model/devices.go`,
  der Lebenslauf eines Befehls an die Box (anlegen, ausliefern, quittieren,
  verfallen, abbrechen, Nummern der Box, Sicherung des Demo-Alarms) als
  reine Regeln in `internal/model/command.go` (je Übergang eine Zeile in
  `TestCommandLifeCycle`; `api/poll.php` trägt einen Befehl nur, wenn
  „ausgeliefert“ innerhalb der Frist der Box gesichert ist, sonst 200
  `type=NONE` mit `keys_version` – höchstens einmal, auch wenn das Sichern
  erst nach der Frist landet; ein Poll ohne Neues sichert nichts;
  `api/ack.php` antwortet immer `OK`; ein `late_ack` sichert nichts Festes
  (ebenso die Quittung eines fremden Boards bei gesetztem `box_device_id`,
  `model.ForeignAck`),
  `State.Ack` liefert den Eintrag mit, er geht nur über den flüchtigen
  Verlauf; Journal-Zeilen zu gescheitertem Sichern höchstens einmal pro
  Minute und Art über `Core.WarnRarely`), die Verlaufs-Ereignisse
  (Kategorie, nur Admin, freigegebene Felder) in `internal/logview/events.go`
  (ein neues Ereignis braucht dort eine Zeile, in `internal/model` seinen
  Namen samt Eintrag in `AllEvents` und in `logic.js` einen Text), an wen
  Alarm und Entwarnung jetzt gingen (Liste, Not-Kopie, Not-Liste) in
  `alarmto.Now`, die Schwelle „Box offline“ (während einer Zustellung der
  Box, `alarm_pending=1`, mindestens 600 s) EINMAL in `model.OfflineAfter`
  (Dashboard und Prüf-Lauf); die Antwort von `status` rechnet `dashapi`
  vollständig selbst (keine Teile, die andere Pakete beim Start einhängen;
  der Teil `watchdog` trägt für beide Rollen `check_interval_s`,
  `outside_silent_after_s` nur für den Admin); der Demo-Modus, den Status und Prüfung von
  `expect_demo` sehen, in `dashapi.modeOf` (im Notbetrieb aus der Not-Kopie –
  so sagt der Bildschirm, wen der Alarm erreicht; `web.Form` legt Feldnamen
  ab wie früher PHP: `only.ids` = `only_ids`, das letzte Auftreten zählt);
  Anmeldeseite und App-Hülle kommen aus `internal/web/templates/` (Byte für
  Byte festgehalten in `internal/web/testdata/`). Abhängigkeiten nur
  Standardbibliothek plus `golang.org/x/crypto`, `x/sys`, `x/term` und
  `github.com/BurntSushi/toml`, mitgeliefert in `vendor/` (gebaut wird mit
  `-mod=vendor`, ohne CGO).
- Ablage (`internal/store`, Entwurf §6.2/§6.3; Pfade auf der VM:
  `server/README.md`): Der Zustand liegt als unveränderlicher Schnappschuss
  im Speicher, Anfragen lesen nie von der Platte; geändert wird nur über
  `Store.Update` (ein Schreiber, kein Bark-Versand und keine Datei darin).
  Fest (erst sichern, dann gelten; zurückgelesen vor dem Umbenennen;
  scheitert danach nur das fsync des Ordners, gilt die Änderung, gilt als
  nicht dauerhaft gesichert und `Resave` holt es nach – `state-bump` meldet
  dann einen Fehler): `state.json` mit Vorfassung `state.prev.json`; Fristen je Anfrage samt
  Warten 1,5 s Box, 2 s Kurzbefehl-Link, 5 s Oberfläche. Flüchtig (gilt
  sofort, nebenher gesichert): `runtime.json`, `sessions.json`; Verlauf
  `history.jsonl` (jede Zeile mit `uid`, reist in der `outbox` der Änderung;
  gelesen Zeile für Zeile, im Speicher nur die jüngsten Zeilen).
  Not-Kopie `recipients.rescue.json` (Keys, Namen, Stumm-Zustand,
  Demo-Empfänger, Meldungs-Einstellungen, Höchstdauer der Stummschaltung):
  nach jeder Änderung daran und bei jedem Start außerhalb des Notbetriebs neu
  geschrieben, gelesen nur im Notbetrieb. `passkeys.json`
  (`internal/store/passkeys.go`, Passkey-Entwurf §8): fest, aber mit
  EIGENEM Schreiber (`Store.UpdatePasskeys`, Frist 5 s, `ErrLate`/
  `ErrStorage`/`ErrDropped`/`ErrInvalid` wie `Store.Update` – ein hängendes
  Sichern der einen Datei hält die andere nicht auf; scheitert nur das
  fsync des Ordners, gilt die Änderung wie bei `state.json` als nicht
  dauerhaft gesichert – `SaveHealth.Passkeys`, Selbsttest „save“,
  `save_ok=0` – und `Resave` sichert sie nach), ohne Vorfassung;
  Verlaufszeilen dazu nach dem Sichern über `Store.Log`. Fehlt sie: keine
  Passkeys; nicht lesbar, kaputt oder neueres Schema: Datei unberührt (nie
  beiseitegelegt, nie geschrieben), Passkeys für diesen Lauf aus, Passwort
  geht, `health` bleibt gesund (`passkeys=unreadable` samt `hint=`), heraus
  über Sicherung oder Löschen und Neustart; im Notbetrieb gelesen (Anmelden
  geht), nie geschrieben (Anlegen/Löschen `code: "emergency"`, Nutzungsdaten
  entfallen); sie ist eine Spur früherer Nutzung. Schema-Nummer je Dokument
  (`model.StateSchema`/`RuntimeSchema`/`RescueSchema`/`PasskeysSchema` = 1,
  `SessionsSchema` = 2 – `passkey_id` je Sitzung, Umstellung 1→2 in
  `store/migrate.go`, niemand wird beim Einspielen abgemeldet). Rückweg von
  `deploy.sh` auf ein Programm vor den Passkeys: `state.json` ist
  unverändert, der Rückweg läuft; die schon beim Start als Schema 2 neu
  geschriebene `sessions.json` legt das alte Programm beiseite – ALLE melden
  sich einmal neu an, auch ohne Anmeldung dazwischen; `passkeys.json` bleibt
  unberührt (Runbook). Start: lesbar → normal; kaputt mit
  lesbarer Vorfassung → Rückfall mit Rücksprung-Regel (Listen-Version, ids,
  Befehlsnummer +1000, offener Befehl abgebrochen, `state_rewound`);
  nichts da und keine Spur → Neuanfang; sonst **Notbetrieb** (Alarm an die
  Not-Kopie, sonst an `bark_keys_alarm`; Änderungen abgelehnt; heraus nur
  über eine zurückgespielte Sicherung – oder, war es nur ein Lesefehler,
  über Reparieren und Neustart; der Grund steht in
  `StartInfo.EmergencyCause`, im Hinweis von `health` und in der Meldung).
  Ein Lesefehler (Rechte, Platte) auf `state.json` heißt Notbetrieb – nie
  beiseitelegen, nie Rückfall; `runtime.json`/`sessions.json` mit
  Lesefehler: leer anfangen, die Datei wird als
  `<name>.unreadable-<Zeit>.json` beiseitegelegt (geht das nicht, bleibt
  sie liegen; kaputte werden `*.corrupt-<Zeit>.json`). Ein Start nach `state-bump` beendet
  alle Sitzungen (ebenso ein Start mit einem Rücksprung-Vermerk älterer
  Herkunft, etwa `import` von der Übernahme aus PHP – er wird als
  „zurückgesetzter Stand“ gemeldet); je Konto höchstens 32
  Sitzungen (Admin und Lese-Konto getrennt, `model.MaxSessionsPerAccount`):
  eine Anmeldung darüber beendet die am längsten unbenutzten dieses Kontos,
  nie die neue; ein Start kürzt eine größere `sessions.json` ebenso. Nummern,
  die die Box meldet (`keys_version`, Befehlsnummer), zählen nur bis 2^30;
  einen Zustand mit Version oder Befehlsnummer über 2^31−1 sichert die
  Ablage nicht. Eine Änderung, die eine Regel des Zustands verletzt (Fehler
  im Programm), steht im Journal und wird mit `code: invalid` abgelehnt. Ein
  Programm pro Datenordner (`server.lock`; lässt sie sich nicht anlegen,
  startet der Server trotzdem – ein Neustart-Kreis nähme den Alarm von Hand
  mit – mit Hinweis und, ist der Ordner dabei beschreibbar
  (`StartInfo.LockDirWritable`), einer Meldung); wer dort schreibt
  (`serve`, `state-bump`), muss Besitzer des Ordners sein – als root
  abgelehnt, ausdrücklich, auch wenn der Ordner root gehört.
- HTTP-Regeln aus der Sicherheits-Durchsicht (Aufgabe 33, `internal/web`):
  Cookies bei HTTPS (direkt TLS oder `X-Forwarded-Proto: https` vom
  vertrauten Proxy – dieselbe Regel wie `Secure`) heißen
  `__Host-boss925_dashboard`/`__Host-boss925_device` (`Path=/`, `Secure`,
  nie `Domain`), und nur diese Namen zählen; über http (Prüfstand) die Namen
  ohne Vorsilbe. Unter mehreren Cookies eines Namens werden die ersten 16
  angesehen, beim Sitzungs-Cookie gilt eine lebende Sitzung des Admins vor
  einer des Lese-Kontos (eine untergeschobene Lese-Sitzung stuft ihn nie
  zurück). Rümpfe (`bodybudget.go`): gezählt wird nur, was ankommt, nie die
  angekündigte Länge, der Puffer wächst mit den Daten; die ersten 8 kB jedes
  Rumpfs (Content-Length oder chunked) zählen nicht – jeder echte Rumpf (Box,
  Alarm, Entwarnung, Anmeldung, Kurzbefehl) wartet so nie und bekommt nie 503;
  erst was darüber hinaus ankommt, belegt in Stücken von 8 kB Platz aus
  zusammen 16 MiB, ist keiner frei, sofort 503; Lesen höchstens 10 s. Was
  bleibt, ist die Zahl offener Verbindungen (Cloudflare davor). Fiel vom
  Formular etwas weg (über 1000 Paare,
  ein Teil, der kein Feld ist, kaputtes multipart – `web.Form.Truncated`),
  senden „Alarm an alle“, Entwarnung, Nachsendung und Demo-Alarm NICHTS
  (400). Anmeldung: Prüft schon ein Versuch aus der Lese-Ausweis-Reihe, geht
  ein frei werdender Platz zuerst an die allgemeine Reihe.
- Anmelden mit Passkey (seit 12/2026; Entwurf
  `docs/superpowers/specs/2026-12-06-passkey-login-design.md`, Plan
  `docs/superpowers/plans/2026-12-06-passkey-login.md`): kommt ZUM Passwort
  dazu, das immer geht. RP allein aus `public_base_url` (`cfg.PasskeyRP()`:
  `https://<Name>[:port]` oder `http://localhost[:port]`, nie eine IP, nie
  der `Host` der Anfrage; sonst aus, `check-config` nennt eine gesetzte,
  unbrauchbare Adresse – als eine Zeile, `textde.OneLine`, denn der Hinweis
  landet auch im Journal und in `health`; eine andere Adresse entwertet
  alle Passkeys).
  Möglich (`web.PasskeysOn`, EINE Fassung der Konfiguration je Anfrage für
  RP, Gültigkeit und Sitzung) nur mit brauchbarer RP und lesbarer
  `passkeys.json`, auch im Notbetrieb. `internal/webauthn`: ES256 (−7) und
  RS256 (−257, 2048–4096 Bit, e = 65537), Attestierung `none` oder
  Selbstattestierung `packed` (nur ohne `x5c`, AAGUID null, `attStmt` genau
  `alg`+`sig`, `alg` = Schlüssel, Signatur mit dem Schlüssel der Anlage –
  Prüfung `selfAttestation`; gespeichert wird dasselbe wie bei `none`), UV
  Pflicht, auffindbare Passkeys; CBOR nur bestimmte Längen, Tiefe ≤ 4, ≤ 64
  Elemente, keine Tags, Gleitkommazahlen oder doppelten Schlüssel; jede
  Prüfung benannt (`registrationChecks`/`assertionChecks`, der erste
  Fehlschlag beendet, Reihenfolge Entwurf §6), `TestEveryCheckIsLoadBearing`
  beweist je Prüfung, dass ohne sie der passende falsche Fall durchginge,
  `TestSpecStepsMapped` ordnet jeden Schritt von WebAuthn §7.1/§7.2 einer
  Prüfung oder „entfällt“ zu und vergleicht das Zeile für Zeile mit den
  Tabellen §6.1/§6.2 des Entwurfs (liest die Datei; wer dort eine Zeile
  ändert, ändert sie auch in `spec_test.go`). Challenges (`internal/web/challenge.go`):
  unterschriebene 42-Byte-Tokens (Zweck, Ablauf 300 s, MAC mit einem
  Schlüssel nur im Speicher – ein Neustart macht alle ungültig; die der
  Anlage an Sitzung und Rolle gebunden), kein Zustand je Ausgabe; verbraucht
  erst nach bestandener Prüfung (`consume` prüft alles selbst:
  `consumeRefused` = Fehlschlag, auch bei voller Menge), höchstens 10 000 –
  ist die Menge voll (`consumeFull`), ist das die Last des Servers, kein
  Fehlversuch: Anmeldung und Anlage 503 `busy`, der Versuch der Bremse wird
  zurückgenommen (keine Pause, kein `OnLockout`), Journal über
  `web.ChallengesFull` (sonst sperrte ein Lese-Passkey im Takt alle samt
  Passwort aus); Weggeräumtes gilt auch nach einem Rücksprung der Uhr nie
  wieder. `index.php` `action=passkey_options`/
  `passkey_login` (`internal/web/passkey.go`): aus → 404 `passkey_off`;
  fremde Seite (`Sec-Fetch-Site` wie beim Passwort) → 403 `forbidden`, auch
  für die Optionen; gesperrt → 429 `blocked`; der Versuch zählt in der
  Bremse `login` VOR der Prüfung, auch mit kaputtem Formular; hat der
  Absender mit dem Konto des genannten Passkeys schon 20 gelungene
  Anmeldungen in 60 s (`passkeyLoginCap`, `internal/web/passkeyuse.go`, nur
  im Speicher, je Absender UND Konto – der Admin trifft nie die Grenze des
  Lese-Kontos), 503 `busy` OHNE Prüfung, Versuch zurückgenommen, keine
  Pause; Felder nur
  kanonisches base64url in ihren Grenzen; KEIN Platz aus den
  Passwort-Reihen; Fehlschlag: Journal mit dem Namen der Prüfung
  (`Core.WarnRarely` je Prüfung, nie Schlüssel, Handle oder Credential),
  `OnLockout` an der Grenze, 1 s Pause, 401 `passkey` – die Antwort nennt
  die Prüfung nie; Erfolg: `finishLogin`, derselbe Schluss wie beim
  Passwort (Admin leert den Zähler, Lese-Konto nimmt nur seinen Versuch
  zurück, Sitzung mit `passkey_id`, Geräte-Ausweis, `OnLogin` „per
  Passkey“), Rolle aus dem Eintrag, nie aus der Anfrage; gibt es den
  Passkey nach dem Anlegen der Sitzung nicht mehr (dazwischen gelöscht),
  fällt sie gleich wieder weg (401, kein Cookie). Zähler: geprüft gegen
  max(gespeichert, höchster seit dem Start angenommener – im Speicher), und
  eine Anmeldung gilt erst, wenn sie ihren Zähler dort eingetragen hat (von
  zweien mit demselben Zähler gilt nur eine); ein sinkender Zähler ist ein
  harter Fehlschlag. Zähler, `backup_state` und `last_used_at` sichert
  `Core.Bg` danach (die Antwort wartet nie): je Passkey höchstens EIN
  Sichern unterwegs, ohne Frist, bis es gelandet ist; was dazukommt, schreibt
  dasselbe danach in einem Zug mit den neuesten Werten; ändert sich nur
  `last_used_at` – Zähler 0 und 0, gleicher `backup_state` –, höchstens
  einmal je Minute und nie, solange ein Sichern unterwegs ist
  (`touchNeeded`). Ein Passkey gilt nur, solange sein `auth_stamp` =
  `cfg.AuthStamp(role)` ist (Passwortwechsel entwertet alle des Kontos; sie
  bleiben rot sichtbar); eine Sitzung mit `passkey_id` lebt nur, solange es
  ihn mit derselben Rolle gibt (Löschen beendet NUR die Sitzungen, die mit
  ihm begannen – eine Passwort-Sitzung desselben Geräts lebt weiter – und
  nimmt sie gleich aus `sessions.json`, `web.EndPasskeySessions`; bei
  unlesbarer `passkeys.json` leben die übrigen weiter, die eines gelöschten
  nicht: eine Anmeldung, die das Löschen überholt, prüft nach dem Anlegen
  ihrer Sitzung, ob es den Passkey noch gibt). Verwalten
  (`internal/dashapi/passkeys.go`, beide Rollen, Konto IMMER aus der
  Sitzung; Admin sieht und löscht die Passkeys BEIDER Konten, das
  Lese-Konto nur seine – fremd = 404 `not_found`): `passkey_list` (GET; nie
  Credential-ID, Schlüssel oder Handle; `valid`, `current`, `enabled`,
  `limit`), `passkey_register_options` (Name → höchstens 10 neue Passkeys
  je Absender und Konto in einer Stunde, sonst 429 `too_many`
  (`internal/dashapi/passkeyrate.go`, gezählt im `after` der Anlage, auch
  bei der Anlage vor der Prüfung) → 20 je Konto, 409
  `passkey_limit` → Passwort des EIGENEN Kontos über
  `web.CheckAccountPassword`: Bremse `login`, Platz in den Reihen, 403
  `password`/429 `blocked`/503 `busy`, ein richtiges nimmt nur seinen
  Versuch zurück → Handle des Kontos anlegen; `excludeCredentials` = die
  Credential-IDs der gültigen des Kontos – beim Lese-Konto also auch die
  der Kollegen, WebAuthn braucht sie), `passkey_register` (Prüfung, Challenge verbrauchen,
  erst sichern, dann gelten; 400 `passkey_invalid`, 409 `passkey_exists`,
  Ablehnung im Journal über `Core.WarnRarely` je Prüfung und Konto),
  `passkey_delete` (`ended_own_session`) – die drei
  POST+CSRF; alle vier als Zeilen der EINEN Tabelle in `actions.go`, keine
  nur für den Admin; Optionen und Anlage binden an den Stempel, gegen den
  `web.Resume` die Sitzung prüfte (`Session.AuthStamp`/`StampCurrent`) –
  passt die im Handler gelesene Fassung nicht mehr (Passwort dazwischen
  geändert), 401 `{ok:false}` wie ohne Sitzung; im Notbetrieb die bekannte Antwort plus `code:
  "emergency"` (`web.EmergencyError`). Name eines neuen Passkeys:
  `model.ValidPasskeyLabel` (wie `ValidLabel`, dazu keine Zeichen, die
  `textde.OneLine` ersetzt – `textde.Unsafe` –, und kein U+200B–U+200D/
  U+FEFF; 400 `label`) – nur bei der Eingabe, gespeicherte Dateien prüft
  weiter `ValidLabel`. Verlauf `passkey_added`/`passkey_removed`
  (`system`, nur Admin, `by`, `ip` = Adresse des Absenders, `account`,
  `label`, `credential` maskiert), Meldungsart `passkey_changed`
  (`notify.PasskeyNotice`, ab Werk an, leise; mit Adresse; je Konto
  höchstens eine in 10 min – die erste sofort, weitere gesammelt über
  `notify.FlushPasskeyNotices` jede Minute im Prüf-Lauf (`AddEveryMinute`:
  auch im vollen Lauf und bei `check_interval_seconds = 0`) oder, kommt
  die nächste Änderung früher, in deren Meldung („Davor …“); abgeschaltet
  öffnet weder eine Änderung noch das Sammeln ein Fenster).
- Prüf-Lauf im Server (`internal/watch`, früher `cron/check_offline.php`
  per Timer): voller Lauf 60 s nach dem Start, dann alle
  `check_interval_seconds` (900) und bei `fw-alarm check` – Abschnitte in
  fester Reihenfolge (Außen-Wächter zuletzt, `internal/watch/checks.go`).
  Jeder Lauf ergibt EINE Zeile aus Kennwörtern (`WEB_OK`, `WEB_FAIL`,
  `NOTIFIED_OFFLINE`, `STILL_OFFLINE`, `WATCHER_SILENT`, `SEND_FAILED`,
  `OHNE_PUSH …` usw., gebildet in den Abschnitten unter `internal/watch/`):
  Ausgabe von `fw-alarm check` und im Journal (`Prüf-Lauf zeile=…`). Die
  Kennwörter sind dieselben wie beim früheren PHP-Wächter und bleiben
  stabil – die tägliche Prüfung, `server/README.md` („Betrieb“) und
  `tests/backend/go-watch.test.mjs` suchen danach; die drei Ausfall-Abläufe
  getrennt in `selfcheck.go`/`offline.go`/`outside.go`; jede Minute „Box
  offline/wieder da“ und die Meldungen über Störungen des Servers selbst
  (Minutentakt), gesammelte Meldungen zu Passkeys
  (`notify.FlushPasskeyNotices`) jede Minute auch bei
  `check_interval_seconds = 0` (`Watcher.AddEveryMinute`);
  `cron_age_s` (für den Außen-Wächter) = Alter des letzten vollen Laufs;
  nach einer Auszeit des Servers (Auszeit-Regel, `silence_from`) zählt ein
  Lauf von davor erst ab dem Wiederanlauf – ein bloßer Neustart setzt die
  Zählung nicht zurück; nach gescheitertem Versand frühestens 15 min später;
  Lebenszeichen jede Minute in `runtime.json`, nach einer Auszeit > 90 s
  zählt die Stille von Box und Außen-Wächter ab dem Wiederanlauf. Störungen
  des Servers selbst (Notbetrieb samt Grund, Rücksprung, verworfene oder
  unlesbare Laufzeitdaten, Neuanfang mit leerem Datenordner, `server.lock`
  fehlt bei beschreibbarem Ordner, Konfiguration fehlerhaft, Versand
  unterbrochen) in `ownfaults.go`, alle unter der Art `nas_web`; einmalige
  in `watch.pending` vorgemerkt, bis Bark annimmt – auch solange `nas_web`
  abgeschaltet ist oder der Status-Key fehlt (höchstens 20). Im Notbetrieb gelten die Meldungs-Einstellungen der Not-Kopie,
  Erinnerungen und Wochenbericht entfallen.
- Konfiguration: `config.toml`, Vorlage `server/config.example.toml` (sie
  ist genau die Ausgabe von `config.Write`, das nur sie und die
  Test-Konfigurationen erzeugt, nie `config.toml` im Betrieb – Erklärungen nur dort ändern,
  dann `FW_WRITE_EXAMPLE=1 go test ./internal/config -run
  TestExampleIsWriteOutput`). Die Schlüssel sind die der früheren
  `config.php` ohne `data_dir`/`health_check_url`, dazu `state_dir`,
  `listen`, `control_socket`, `check_interval_seconds` und die Probe-Sperre
  `send_guard_keys`/`send_guard_until`; fehlt ein Schlüssel, gilt der
  Standard aus `defaults()` in `internal/config/config.go`; eine Datei ohne einen einzigen Wert ist
  fehlerhaft, ebenso `listen = "unix:…"` ohne brauchbares
  `proxy_client_ip_header` (über den Socket gilt jede Anfrage als vom
  Tunnel – ohne Absender-Adresse teilten sich alle eine Login-Bremse;
  brauchbar ist nur `CF-Connecting-IP`, `X-Forwarded-For`, `X-Real-IP` oder
  `True-Client-IP`, über TCP mit `trusted_proxies` ist ein anderer Name ein
  Hinweis), eine Probe-Sperre mehr als 3 h voraus ebenso; `bark_max_tries`
  gilt höchstens mit 5 (darüber ein Hinweis), und `config.Write` schreibt
  die Probe-Sperre als Erstes (`send_guard_keys`, `timezone`,
  `send_guard_until`). Die Probe-Sperre
  (`send_guard_keys`/`send_guard_until`, Entwurf §10) setzt die EINE
  Funktion durch, über die jeder Versand geht: Bis zur Zeit geht nichts an
  andere Keys; sie endet von selbst – spätestens 3 h nach dem Laden der
  Fassung, gemessen als vergangene Zeit (monoton; ein Rücksprung der Uhr
  verlängert sie nie, ohne monotone Ablesung endet sie dann). Ist die
  Umgebungsvariable `FW_ALARM_REQUIRE_BARK_HOST` gesetzt (für eine Probe
  etwa `http://127.0.0.1:9`), ist jede Fassung mit anderem wirksamem
  `bark_host` fehlerhaft – bei jedem Laden, Neuladen, für die Kopie und
  `check-config`. Bark nie über einen Proxy der Umgebung (`Proxy: nil`). Im
  laufenden Server prüft ein Hintergrund-Prüfer die Datei alle 2 s; eine
  geänderte Fassung – gültig oder fehlerhaft – gilt bzw. gilt als fehlerhaft
  erst, wenn sie 2 s später unverändert ist (eine halb geschriebene Datei
  wird so nie übernommen; `reload` urteilt sofort). Fehlerhaft: Es gilt die
  letzte gültige Fassung. Nach jeder in Kraft gesetzten Fassung liegt eine
  Kopie als `config.last-good.toml` im Datenordner (0600) – mit ihr startet
  er, wenn `config.toml` nicht ladbar ist. `state_dir`, `listen` und
  `control_socket` gelten erst nach einem Neustart. Befehle (`fw-alarm help`):
  `fw-alarm version`, `fw-alarm check-config [--config <datei>]`,
  `fw-alarm edit-config [--config <datei>]` (Kopie neben der Datei, 0600, im
  Editor `$VISUAL`/`$EDITOR`/`nano`; fehlerhaft → „(b)earbeiten oder
  (v)erwerfen?“; Ersetzen in einem Schritt, Besitzer und Rechte bleiben –
  nicht, wenn sich `config.toml` inzwischen geändert hat (zweite Sitzung);
  `reload` beim laufenden Server; Ctrl-C/SIGTERM/SIGHUP löschen die Kopie,
  über eine Stunde alte Kopien eines abgebrochenen Laufs räumt der nächste
  weg),
  `fw-alarm check-state [--config <datei>] [--list]` (Rückgabe 0 nur bei
  lesbarer `state.json` – die Vorfassung zählt nicht; `--list` je Empfänger
  id, Name, Key maskiert, laut/stumm/dauerhaft, nie Key oder Token, dann je
  Passkey `passkey konto= name= angelegt= zuletzt= gueltig=` – nie IDs,
  Schlüssel oder Handles; eine unlesbare `passkeys.json` ist eine Zeile und
  ändert die Rückgabe nicht; Namen
  wie alle Ausgaben ins Terminal über `textde.OneLine`:
  C0, DEL, C1, alle `unicode.Bidi_Control`-Zeichen und U+2028/U+2029 werden
  Leerzeichen),
  `fw-alarm state-bump [--config <datei>]` (nach dem Zurückspielen einer
  Sicherung, nur unter `server.lock` und nur als Besitzer des Datenordners –
  `sudo -u fwalarm fw-alarm state-bump`, als root abgelehnt: Rücksprung-Regel
  +1000, offener Befehl abgebrochen; der nächste Start meldet den Rücksprung),
  `fw-alarm hash-password` (Argon2id; ältere bcrypt-Hashes gelten weiter),
  `fw-alarm serve` (beim Beenden nimmt
  HTTP sofort nichts Neues mehr an, offene Anfragen, ein „Alarm an alle“ und
  `Core.Bg` laufen höchstens 40 s zu Ende;
  unter systemd `READY=1` und `WATCHDOG=1` nur, solange die Selbst-Probe
  `GET /index.php` antwortet; Zugriffsprotokoll ohne Query auf stdout; ein beim
  Neustart unterbrochener Versand wird `send_interrupted` plus Meldung – erst
  gesichert, dann gesendet, nie nachgesendet), `fw-alarm report-failure` (für
  `ExecStopPost`: nach einem Absturz EINE Bark-Meldung an `bark_key_status`
  direkt über den Bark-Client (eigener Prozess, nicht über `notify.Send`),
  höchstens eine je 30 min, Merker `crash-reported` neben dem Steuer-Socket,
  sonst im Datenordner, wenn er dem Aufrufer gehört – ohne schreibbaren
  Merker keine Meldung; nur eine gewöhnliche Datei, nie über einen Verweis
  geöffnet oder angelegt; als root abgelehnt, ohne `SERVICE_RESULT` (von
  Hand) nichts gemeldet – beides Rückgabe 1) und die
  Befehle an den laufenden Server über den Steuer-Socket `control_socket`:
  `health` (`running=1`, `version=`, `state=`, `save_ok=`, `config_ok=`, wen
  ein Alarm jetzt erreichte aus `alarmto.Now` – `alarm_mode=`,
  `alarm_source=`, `alarm_targets=`, je Empfänger `alarm_target=<Name> <Key
  maskiert>` samt Vermerk der Probe-Sperre –, `send_guard=` gemessen beim
  Aufruf, `passkeys=<n>|unreadable`, `passkey_rp=<RP-ID>|aus`, `hint=`;
  Rückgabe 0 nur gesund, eine Probe-Sperre oder unlesbare `passkeys.json`
  ändert sie nicht), `check`, `flush`, `reload`, `stop` (kehrt zurück, wenn
  der Server fort ist; unter systemd startet `Restart=always` ihn neu – ganz anhalten:
  `systemctl stop fw-alarm`) – alle mit `[--config <datei>] [--last-good <datei>]`.
- Server-Dateien unter `server/` (alle LF, finden ihren Ordner selbst, nie
  `/tmp` auf der VM; Runbook in einfachen Worten: `server/README.md`; Tests
  mit Attrappen: `tests/server/go-*.test.mjs`): `systemd/fw-alarm.service`
  (Benutzer `fwalarm`, Härtung, `Restart=always`, `WatchdogSec=180`,
  `MemoryMax=256M`, `ExecStopPost=-…report-failure` – das `-`, damit eine
  gescheiterte Meldung nicht als Fehlschlag des Dienstes zählt; dazu
  `ProtectProc=invisible`, `ProcSubset=pid`, `PrivateIPC=yes`,
  `RemoveIPC=yes` – Go liest unter `/proc` nur `/proc/self`),
  `systemd/fw-alarm-ballast.service` (Oracles 20-%-Regel, läuft nur, wenn
  `/etc/fw-alarm/ballast` existiert – `ConditionPathExists`), `setup.sh` (Units und
  `/etc/fw-alarm`, schaltet nichts ein; ohne Argumente), `deploy.sh
  [--install-only] <rev>` (liest die VM-Adresse aus `server/deploy.local`),
  `backup.sh`, `check.sh local|public`, `config.example.toml`,
  `cloudflared/config.yml.example` (Ziel: Unix-Socket, Rückweg auf TCP
  darin beschrieben).
- Prüfen auf dem PC: `bash tools/check-go.sh` (gofmt für `cmd`, `internal`,
  `web`, `go mod tidy -diff`, `go vet` für PC und `linux/arm64`,
  staticcheck, govulncheck, `go test` ohne Race-Detektor) und
  `bash tools/test-go.sh [dateien…]` (baut `bin/fw-alarm` wie das Produkt –
  ohne CGO, `-trimpath` – und lässt die Server-Tests aus `tests/backend/`
  dagegen laufen; ohne Angabe alle); die Chrome-Szenarien mit
  `FW_GO_BIN=<absoluter Pfad> node tests/dashboard/e2e/run.mjs <name>`. Go
  ist auf dem PC pro Benutzer installiert, die Skripte finden es selbst.
  staticcheck ohne ST1005 (`staticcheck.conf`: deutsche Fehlertexte beginnen
  mit Hauptwörtern). Kommentare deutsch mit Umlauten, Bezeichner englisch.
  Fuzz-Ziele in `internal/webauthn` (`FuzzCBOR`, `FuzzCOSEKey`,
  `FuzzAuthData`, `FuzzClientData`, `FuzzVerifyAssertion`; ihre Startmengen
  laufen in jedem `go test`) länger: `go test ./internal/webauthn -run '^$'
  -fuzz=FuzzCBOR -fuzztime=10m -fuzzminimizetime=200x` (ohne die letzte
  Angabe bleibt der Zähler beim Verkleinern stehen). `TestRecordedFixtures`
  prüft echte Browser-Daten unter `internal/webauthn/testdata/` (Chrome:
  Szenario `passkey` mit `FW_RECORD_FIXTURES=1`; echte Geräte:
  `tests/backend/record-passkey.mjs`, README in `tests/backend/`).
- **GitHub prüft jeden Push auf `main`** und einmal pro Woche
  (`.github/workflows/ci.yml`): Job „go“ – gofmt, `go mod tidy -diff`,
  `go vet`, staticcheck, govulncheck, `go test -race` (läuft auf dem PC
  mangels C-Compiler nicht) und Bau für `linux/arm64` und `windows/amd64`;
  Job „server-tests“ – `bash tools/test-go.sh` (alle Server-Tests unter
  `tests/backend/`); Job „node“ – baut `bin/fw-alarm` und lässt die
  Node-Tests unter `tests/dashboard/`, `tests/server/`, `tests/watcher/` und
  `tests/bridge/` (PHP mit cURL) laufen; Job „e2e“ – alle Szenarien unter
  `tests/dashboard/e2e/scenarios/` in Chrome ohne Fenster; Job „firmware“ –
  `pio run` mit `config.example.h` als `config.h` (Core 2.0.17) und
  `arduino-cli compile` mit dem ESP32-Core 3.3.13. Auf `main` bekommt jeder
  Push seinen eigenen Lauf (Gruppe = Commit), anderswo ersetzt ein neuer
  Push den laufenden Lauf desselben Zweigs. Nur Leserechte, keine Geheimnisse,
  kein Einspielen; die Aktionen sind an feste Stände gebunden.
- Zeilenenden (`.gitattributes`): Go-Dateien, `tools/*.sh`, `.github/`,
  alles unter `server/` und alle eingebetteten Text-Dateien unter `web/`
  (`assets/app/`, `app.css`, `favicon.svg`, `manifest.json`) LF; `vendor/`,
  `testdata/` und die PNG-Bilder unter `web/assets/` bytegenau
  (`web/assets/vendor/` war es schon).

## Build / Flash / Monitor

PlatformIO (CLI-Weg):
```bash
pio run                 # kompilieren
pio run -t upload       # auf den ESP32 flashen
pio device monitor      # serielle Ausgabe, 115200 Baud
```
`platformio.ini` setzt `src_dir = boss925_alarm_bark`, damit der Ordnername exakt
zur `.ino` passt – dadurch lässt sich dasselbe Projekt **ohne Änderung auch in der
Arduino IDE** öffnen (Board: „ESP32 Dev Module"). Für die Firmware gibt es
keine Tests und kein Lint (die Tests der Server-Seite stehen unter „Architektur“);
GitHub baut sie bei jedem Push mit Core 2.0.17 und 3.3.13 (Job „firmware“).
Die Plattform ist gepinnt (`espressif32@7.0.1` = Arduino-ESP32-Core 2.0.17,
damit getestet); Änderungen trotzdem so schreiben, dass sie auch mit Core 3.x
bauen (Versions-Weichen über `ESP_ARDUINO_VERSION_MAJOR`).

## Architektur

Alles liegt in `boss925_alarm_bark/`:
- `boss925_alarm_bark.ino` — die gesamte Firmware-Logik.
- `config.h` — **alle** vom Nutzer editierbaren Werte (Secrets). Per `.gitignore`
  ausgeschlossen; existiert lokal als Kopie von `config.example.h`.
- `config.example.h` — Vorlage mit Platzhaltern, im Git.

Der `.ino`-Code liest **nichts** fest verdrahtet; jeder konfigurierbare Wert kommt
als `#define` (bzw. das Array `BARK_KEYS_ALARM[]`) aus `config.h`. Beim Ändern von
Verhalten/Defaults daher **immer beide** Config-Dateien synchron halten.
`config.h` gehört dem Nutzer (gitignored): Jeder NEUE Wert bekommt im `.ino`
einen `#ifndef`-Fallback (Block „FALLBACKS FÜR NEUERE WERTE“), damit eine
ältere `config.h` weiter kompiliert; geänderte Mindestwerte greifen im `.ino`
(z.B. `WDT_EFFECTIVE_TIMEOUT_S` = max(`WDT_TIMEOUT_S`, Minimum)).
Einzige Laufzeit-Ausnahme: Die aktiven Alarm-Empfänger (`alarmKeys[]`) kommen
nach dem ersten Dashboard-Sync aus dem NVS, nicht mehr aus `config.h`
(siehe Empfängerlisten-Bullet unten).

Zusätzlich gibt es das Dashboard: das Go-Programm `fw-alarm` (`cmd/`,
`internal/`, siehe „Der Server: `fw-alarm` (Go)“) mit der Oberfläche unter
`web/` (eingebettet, kein Webserver davor, kein Docker, keine DB; läuft auf
der Oracle-VM – siehe „Wo was läuft“). Das Dashboard ist ein optionales
Rendezvous-System für Monitoring und manuelle Befehle. Der ESP32 bleibt
outbound-only: Status-Push nach oben, Command-Polling nach oben. Bark muss auch
bei Ausfall des Servers unverändert unabhängig funktionieren. Die Oberfläche
ist Preact/htm ohne Build-Schritt und ohne npm (siehe „Frontend des
Dashboards“ unter „Bewusste Entscheidungen“).

**Server-Tests** (`tests/backend/`, README dort): Die Regeln der Server-Seite –
Box-Protokoll (`api/{status,poll,ack,keys}.php`), `api/alive.php`,
Kurzbefehl-Link, Wächter, Alarm-Versand, Oberfläche – prüft
`bash tools/test-go.sh` von außen: Jede Testdatei startet ein eigenes
`fw-alarm serve` (leerer Datenordner im Temp-Ordner, freier Port) und eine
Bark-Attrappe im Testprozess (`harness.mjs` mit dem Treiber
`harness-go.mjs`, der den Server zum Ändern des Zustands anhält und neu
startet; `FW_BACKEND` gibt es nur noch als `go`, alles andere bricht beim
Laden ab), spricht nur HTTP und sagt über `backend.state`/`backend.storage`,
welchen gespeicherten Zustand sie braucht (den Datenordner direkt,
`backend.files`, nur in `go-*.test.mjs`): nur Beobachtbares prüfen, nie
interne Namen. Eine neue oder geänderte Server-Regel bekommt dort ihren
Test – für die alte UND die neue Firmware (`box().oldStatus()`). Jedes
`fw-alarm` des Prüfstands läuft mit `FW_ALARM_REQUIRE_BARK_HOST` =
Bark-Attrappe (außer bei `bark_host = ""`); die Attrappe prüft die Form
jeder Anfrage und lässt `backend.stop()` bei einer falschen scheitern.
Passkeys von außen: `webauthn-soft.mjs` (Software-Authenticator ES256/RS256,
`passkeyBackend` mit `public_base_url` = `http://localhost:<port>`),
`dashboard-passkey.test.mjs` (Abläufe, Fehlerfälle, Bremse, Rollen) und
`go-passkey.test.mjs` (Ablage, Notbetrieb, Schema).

Und `cloud_watcher/`: der **Außen-Wächter** – ein Bash-Skript, das ein
ANDERER Rechner als der Server alle 5 min ausführt. Seit dem Umzug ist das
das NAS (nur als DSM-Aufgabe als root; Einrichtung mit Prüfsummen an den
root-eigenen Kopien von Skript UND Konfiguration: `cloud_watcher/README.md`;
bis 11/2026 war es umgekehrt: eine Cloud-VM
mit systemd-Timer überwachte das NAS – daher Ordnername, `NAS_ALIVE_URL` und
die Formulierungen „VM“/„NAS“ im Rest dieses Absatzes, der die Regeln
beschreibt). Wie das überwachte Ziel in den Meldungen heißt, steht in
`TARGET_NAME` (Standard und hier `Alarm-Server`). **Als root läuft das Skript nur, wenn
Skript, Konfiguration, ihre Ordner und der Zustandsordner root gehören und
für niemanden sonst schreibbar sind** (es führt seine Konfiguration aus):
auf dem NAS deshalb in `/volume1/@fw_alarm_watch`, NIE in den Freigaben
`web`/`web_packages` – dort darf der Web-Benutzer `http` schreiben.
Es ruft alle 5 min `api/alive.php` über die ÖFFENTLICHE Adresse des Dashboards
auf und meldet per Bark an den Status-Key, wenn es von außen nicht erreichbar
ist (3 Fehlschläge in Folge) oder der Prüf-Lauf dort > 45 min nicht lief.
Gegenrichtung: `api/alive.php` (`internal/alive`) merkt sich jeden gültigen
Aufruf (im Speicher, flüchtig nach `runtime.json` gesichert), der Prüf-Lauf
des Servers meldet eine verstummte VM (Art `outside_watcher`, nur vorhanden,
wenn `watcher_token_sha256` gesetzt ist – `notify.OutsideWatcherConfigured`;
anders als in PHP gibt es KEINE Stummschaltung bei kaputter Platte:
`alive.php` merkt sich jeden Aufruf im Speicher, auch wenn das Sichern
klemmt). Die drei Ausfall-Abläufe im Prüf-Lauf (Server selbst, Box,
Außen-Wächter: `internal/watch/selfcheck.go`, `offline.go`, `outside.go`)
folgen denselben Regeln, sind aber bewusst getrennt geblieben (eigene
Merker; „Box OFFLINE“ ist die wichtigste Meldung; der Speicher-Selbsttest
läuft als erster Abschnitt, „Box OFFLINE“ gibt aber nie dem Server die
Schuld) – Regeländerungen in allen drei Abschnitten nachziehen. Nach einer Auszeit
des Servers zählt die Stille der VM erst ab dem Wiederanlauf. Regeln: eigenes Token (`watcher_token_sha256`,
nur POST), NIE das Maschinen-Token der Box (die VM darf weder Status fälschen
noch Befehle abholen); `alive.php` bleibt schlicht (Antwort aus dem
Speicher, wartet nie auf Platte oder Bark), sichert nebenher und meldet
`ok=1` auch bei klemmendem Datenordner (dafür gibt es `nas_web`); antwortet 404,
wenn `watcher_token_sha256` gleich `machine_token_sha256` ist. Die VM schickt
`bark_failed_at` mit (ihre eigenen Bark-Meldungen scheitern → Dashboard
warnt), `alive.php` liefert zusätzlich `cron_configured` (bark_key_status
gesetzt) und `nas_send_failed` (letzte Meldung des Prüf-Laufs gescheitert,
seitdem keine angenommen) –
das Skript muss mit älteren `alive.php`-Ständen ohne diese Zeilen
weiterlaufen. Kann die VM ihren Zustand nicht speichern, ruft sie
`alive.php` gar nicht erst auf (dann greift die Gegenüberwachung).
Bark-Texte des Außen-Wächters ASCII; Meldungen gelten nur bei angenommener
Zustellung als erledigt. Die Oracle-VM (heute der Server des Dashboards)
bleibt bewusst im Always-Free-Kontingent (kein Pay-as-you-go). Oracle stoppt
VMs, deren CPU-, Netz- UND Speicherauslastung 7 Tage unter 20 % bleibt –
deshalb hat sie nur 1 GB Speicher (mit `fw-alarm` ohne Nginx/PHP ca. 39 % belegt, mit 2 GB waren es 21 %;
fällt sie darunter, hält der Ballast-Dienst sie darüber, `server/README.md`);
einen Ausfall meldet der Außen-Wächter. Alles unter `cloud_watcher/`,
`server/` und `nas_bridge/` ist LF (`.gitattributes`). Tests des Skripts:
`node --test "tests/watcher/*.test.mjs"` (curl/flock/sleep/id/stat als
Attrappen).

**Die Brücke (`nas_bridge/`)** auf dem NAS reicht genau
`api/{status,poll,ack,keys,mute}.php` per PHP-cURL (PHP des NAS) an die VM weiter (festes
Ziel in `bridge_config.php`, kein offener Proxy, keine Daten, keine
Geheimnisse). Regeln, die bleiben müssen: nur die in `lib/bridge.php`
aufgezählten Kopfzeilen gehen in beide Richtungen (nie Cookies; fehlende
`Accept`/`User-Agent` werden NICHT ergänzt – `mute.php` unterscheidet Browser,
Kurzbefehl und Link-Vorschau daran); Zeitlimits 3 s/3,5 s (unter den 4 s der
Box); die Brücke antwortet **nie selbst mit 403** und reicht ein 403 nur
weiter, wenn es von der App stammt (Rumpf `FORBIDDEN`) – jedes andere 403
(Cloudflare oder ein anderer Server dazwischen) wird 502, denn die Box wertet 403 als „Token abgelehnt“
und warnt per Bark; Wartung („Halt“) allein über das Vorhandensein von
`bridge_hold.php` (dann 503, im Halt abgewiesene Mute-Aufrufe landen ohne
Token im `held_log` und werden nachgeholt); `index.php`/`classic.php` leiten
mit 302 (nicht 301) um. Die Brücke setzt `X-FW-Bridge: 1`: Das
Zugriffsprotokoll von `fw-alarm` vermerkt das (`bridge=1`), und
`api/status.php` merkt es sich als `via_bridge` – daran
hängt der Text von „Box OFFLINE“ (siehe „Meldungen an den Admin“). Tests:
`node --test "tests/bridge/*.test.mjs"`. Nach dem Flashen der Box entfallen
die vier Box-Pfade, `api/mute.php` bleibt für alte Links.

Ablauf in `loop()`: `feedWatchdog()` → `maintainWiFi()` (nicht-blockierend; erst
der AutoReconnect des Cores, harter Neuaufbau frühestens nach
`WIFI_RECONNECT_MS`) → `handleRelayInput()` (Cooldown-Ende,
Wiederbewaffnungs-/Klemm-Logik, Gate, Erkennung per Pegel-Abfrage **plus**
Interrupt-Latch → `startAlarm()`) → `processPendingAlarm()` (Nachsende-Runden)
→ periodische RTC-Sicherung → [Startphase `STARTUP_DETECT_MS` nach `setup()`:
bis hierher, sonst nichts] → Start-Meldung (einmalig, nicht während
`alarmPending`) → `handleHeartbeat()` → `relayCheckpoint()` →
`handleRemoteMonitor()` (ACK/Poll/Status, kurze Timeouts + Backoff,
dazwischen `relayCheckpoint()` = Erkennung + fällige Nachsende-Runde) →
`relayCheckpoint()` → `processOwnerNotices()` → `handleHeapSelfHeal()`. Die
Erkennung läuft so immer VOR Nebenlogik und zwischen den blockierenden
Schritten, auch im ersten Durchlauf nach einem Neustart. Alarm geht als `level=critical` an alle Keys,
Status/Heartbeat/Test als `level=passive` nur an `BARK_KEY_STATUS`.

Wichtige Eigenschaften, die beim Refactoring erhalten bleiben müssen:
- **Pro Key isoliert senden** mit Retry (`BARK_MAX_TRIES`); ein toter Key darf die
  anderen nicht blockieren. `sendBark()` gibt `bool` zurück (Code des letzten
  Versuchs über `int* httpCode`, < 0 = Transportfehler); bei HTTP 4xx wird
  **nicht** wiederholt (Client-Fehler). `sendStatus()` gibt ebenfalls `bool` zurück.
  400/401/403/404 = dauerhaft abgelehnt – aber NUR, wenn Bark in derselben
  Runde mindestens einen anderen Empfänger angenommen hat (Beweis, dass Bark
  selbst funktioniert): Dann ist der Key für diesen Alarm endgültig gescheitert
  (`keyFailed[]`, keine Nachsende-Runden mehr), Owner wird sofort gewarnt (Key
  nur maskiert, `maskKey()` – auch im seriellen Log). Lehnt Bark ALLE ab
  (Störung, Firewall), bleiben die Keys offen und werden in jeder Runde erneut
  versucht – sonst ginge ein echter Alarm nach der ersten Runde nie wieder
  raus. Hat Bark in dieser Runde niemanden angenommen, aber früher in diesem
  Alarm schon (`deliveryDone > 0`), bleibt ein mit 400/401/403/404
  abgelehnter Key offen und wird weiter versucht; der Owner bekommt pro Key
  und Alarm EINE Warnung „Alarm-Empfaenger evtl. abgelehnt“
  (`NOTICE_KEY_SUSPECT`, `noteSuspectKey()`). Die übrigen Keys laufen
  weiter; der Startindex rotiert pro Runde und pro Alarm. Zwei Transportfehler in Folge brechen eine Runde ab (die
  nächste beginnt beim nächsten Key); 5xx/andere 4xx bleiben pro Key isoliert.
  Jede HTTPS-Anfrage hat ein Handshake-Limit (`setHandshakeTimeout()`, Bark 8 s,
  NAS = `REMOTE_HTTP_TIMEOUT_MS`, mind. 4 s) – der Core-Standard (120 s) läge
  über dem Watchdog.
- **Nachsende-Puffer**: `startAlarm()` merkt den Alarm (`alarmPending`, `keyDone[]`,
  Zeitstempel der Erkennung im Text); `processPendingAlarm()` versucht alle
  `ALARM_RETRY_MS` (ab Rundenbeginn; nach einem gescheiterten WLAN-Aufbau
  oder einer Runde ohne jede HTTP-Antwort `ALARM_RETRY_NET_MS` = 15 s nach
  dem ENDE des Versuchs, nach einem WLAN-Reconnect sofort,
  `alarmRoundDueNow()`) erneut die noch offenen Keys, bis alle versorgt sind oder
  `ALARM_RETRY_GIVEUP_MS` erreicht ist (auch mitten in einer Runde geprüft;
  dann Status-Warnung an den Owner und Status-Feld `alarm_gaveup=1` bis zum
  nächsten Alarm). Nachgesendete Alarme bekommen den Zusatz „(verspaetet
  zugestellt)". Ein eingerasteter Impuls trägt den Zeitpunkt seines Beginns
  (`isrLatchedAt`, eine über eine Probenlücke erkannte Schließung den aus
  `isrClosedSince()`), nicht den der späteren Verarbeitung. „erreicht/gesamt“
  (`key_progress`) kommt aus beim Alarm festgehaltenen Zahlen
  (`deliveryDone`/`deliveryTotal`); ein Alarm ohne Empfänger gilt NICHT als
  zugestellt (Owner-Warnung, auch schon beim Boot).
- **Alarmzustand übersteht Neustarts**: `RtcAlarmState` (`RTC_NOINIT_ATTR`,
  Magic + Größe + FNV-Prüfsumme) hält Wiederbewaffnung, Cooldown, offene
  Zustellung (Masken, Lautstärke, Zeitstempel, vergangene Zeiten), Klemm-Status,
  `alarm_seq`, Quelle, die offenen Warnungen 0–3 samt Text, verworfene
  Auslösungen und den Grund eines Selbstheilungs-Neustarts (Magic `FWA3`);
  `saveRtcState()` bei jeder Änderung und periodisch.
  `restoreRtcState()` übernimmt ihn nur nach einem NICHT-Power-on-Reset mit
  gültiger Prüfsumme (sonst verwerfen) und setzt die Zustellung als Nachsendung
  fort; passt die Empfängerliste nicht mehr (Listen-Prüfsumme), geht ein
  Relaisalarm an alle erneut, ein Demo-Alarm wird verworfen.
- **Echte Flankenerkennung**: Nach einem Alarm erst wieder scharf, wenn der Kontakt
  `REARM_OPEN_MS` stabil offen war (`waitingForRelease`) — ein dauerhaft
  geschlossener Kontakt darf NICHT periodisch neu alarmieren (auch nicht nach
  einem Watchdog-/Absturz-Neustart, siehe RTC). Zusätzlich
  **Cooldown** `COOLDOWN_MS` als Mindestabstand (Merker `cooldownActive`, kein
  millis-Vergleich mit `lastAlarm != 0` – der kippte nach 49,7 Tagen). Bleibt der Kontakt
  `STUCK_CONTACT_WARN_MS` geschlossen → „Kontakt klemmt?"-Statuswarnung (mit
  Wiederholung); beim Wiederbewaffnen wird `stuckWarned` zurückgesetzt und –
  nur wenn die Warnung zugestellt war – leise „Kontakt wieder offen“ gemeldet.
- **Interrupt-Latch** (`relayEdge`, `IRAM_ATTR`): misst die Impulsdauer per
  Pin-Interrupt und rastet Impulse ≥ `DEBOUNCE_MS` ein (`isrLatched`), damit kein
  Alarm verloren geht, während `loop()` in einer blockierenden HTTPS-Sendung steckt.
  Der Interrupt führt auch die Wiederbewaffnung mit (`isrOpenAt`,
  `isrWaitRelease`, `isrRearmed`, abgeglichen über `isrSetWaiting()`):
  Schließt der Kontakt, nachdem alle Eingänge ≥ `REARM_OPEN_MS` offen waren,
  ist die Box wieder scharf – auch wenn `loop()` blockiert war;
  `handleRelayInput()` übernimmt das VOR der Sperr-Prüfung und bewertet erst
  danach den eingerasteten Impuls. Nur eine Schließung, die im scharfen
  Zustand begann, rastet ein; die Pegel-Abfrage (`openSince`) ist
  Rückfallebene und beginnt nach jeder Probenlücke neu. Vom Cooldown
  verworfene Impulse zählt `suppressedCount` (RTC, Status-Feld
  `suppressed_count`).
- **Entprellung** `DEBOUNCE_MS` gilt in beiden Pfaden (Pegel-Abfrage und ISR),
  auch über blockierende Aufrufe hinweg: Die Pegel-Abfrage verwirft
  `activeSince` nach einer Probenlücke > `LEVEL_SAMPLE_GAP_MS`; über eine
  Lücke hinweg zählt nur, was der Interrupt sieht (`isrClosedSince()`:
  Kontakt seit ≥ `DEBOUNCE_MS` ununterbrochen geschlossen und jetzt noch aktiv).
  `ACTIVE_LOW false` schaltet `INPUT_PULLDOWN` statt `INPUT_PULLUP`.
  Heartbeat/WLAN laufen auch während Cooldown/Wiederbewaffnung weiter.
- **Warnungen an den Owner** (`queueNotice()`/`processOwnerNotices()`): gelten
  erst bei angenommener Zustellung als erledigt, Wiederholung nach
  `STATUS_RETRY_MS`, nie während `alarmPending` (Ausnahme: abgelehnter und
  evtl. abgelehnter Key – je ein Versuch direkt nach der Runde), höchstens
  eine pro `loop()`, nach einem Fehlschlag Pause für alle. Zeitstempel =
  Ereignis. Die Warnungen 0–3 (Alarm ohne Empfänger, Key abgelehnt, Key
  evtl. abgelehnt, Zustellung aufgegeben) gehen als `timeSensitive` raus und
  überstehen mit ihrem Text einen Neustart (RTC); „Server lehnt Token ab“
  läuft ebenfalls über `queueNotice()` (`NOTICE_TOKEN`). Auch bei 400/403/404 auf
  den Status-Key wird eine Warnung NICHT verworfen (kann eine Bark-Störung
  sein), nur später wiederholt. Die Start-Meldung kommt erst nach der
  Startphase und nie vor einer offenen Zustellung.
- **Heartbeat** mit NTP = 1×/Kalendertag ab `HEARTBEAT_HOUR`; ohne NTP Fallback auf
  millis-Abstand (`HEARTBEAT_MS`). Als erledigt markiert wird **nur bei Erfolg**;
  nach Fehlversuch neuer Versuch nach `HEARTBEAT_RETRY_MS`. Solange ein Alarm
  offen ist (`alarmPending`), pausiert der Heartbeat (Alarm hat Vorrang).
- **NAS-Monitoring ist Nebenlogik**: `REMOTE_*` sendet Status per
  `application/x-www-form-urlencoded` an `api/status.php`, pollt `api/poll.php`
  und quittiert `api/ack.php`. Keine JSON-/HTTP-Zusatzbibliothek in der Firmware.
  NAS-Fehler/TLS/Timeouts sind nicht fatal, nutzen kurze Timeouts und Backoff und
  dürfen die Bark-Alarmierung nicht verhindern. Der Status-Push hat einen
  eigenen Backoff (`lastStatusError`), Poll/ACK/Key-Sync teilen sich
  `lastRemoteError`; eine ACK wird nach `REMOTE_ACK_MAX_TRIES` Fehlversuchen
  verworfen (`lastRemoteCommandId` bleibt – kein Replay). HTTP 403 gilt nur
  mit dem Rumpf genau `FORBIDDEN` als „Token abgelehnt“; Antworten liest
  `readBodyCapped()` selbst (Content-Length, bis Verbindungsende oder
  chunked) mit Gesamt-Frist `REMOTE_HTTP_TIMEOUT_MS` und höchstens 2 kB –
  nicht über `getString()`/`writeToStream()` des Cores, deren Leseschleife
  keine Gesamt-Frist hat; Befehls-id und `keys_version` gelten nur von 1 bis
  2^30 (`lineNumber()`). WLAN ohne Modem-Sleep (`WiFi.setSleep(false)`).
- **Speicher-Selbstheilung**: Ist `ESP.getMaxAllocHeap()`
  `HEAP_SELFHEAL_AFTER_MS` (10 min) lang unter `HEAP_SELFHEAL_MIN_BLOCK`
  (30000 = Warnschwelle des Dashboards, 0 = aus), startet die Box neu – nur
  in Ruhe (kein Alarm/Cooldown/Warten auf Öffnen, Kontakt offen, kein Latch,
  keine offene Warnung/ACK; unmittelbar vor `ESP.restart()` erneut geprüft),
  frühestens 1 h nach dem Start; die Start-Meldung nennt den Grund.
  `setup()` richtet Eingänge und Interrupt vor der 300-ms-Wartezeit der
  seriellen Konsole ein.
- **Manueller REAL ALARM läuft DIREKT vom Server zu Bark** (`runBroadcast` in
  `internal/dashapi/broadcast.go` über `bark.Client.PostMany`,
  `level=critical`, an alle Keys PARALLEL, pro Key isoliert mit Retry,
  HTTP 4xx ohne Retry (außer 408/429, die wie 5xx wiederholt werden); ein
  laufender Versand läuft zu Ende, auch wenn der Browser
  abbricht, und beim Beenden des Servers erst nach höchstens 40 s; Titel/Text
  gehen unverändert raus wie in `config.toml` eingetragen — `bark.ASCII`
  sichert nur die Statusmeldungen mit Nutzereingaben ab). Der Alarmpfad
  braucht KEIN Sichern vorab: überfällige Stummschaltungen rechnet er beim
  Lesen als laut (`model.MuteIsStale`), zurückgeschaltet wird erst NACH dem
  Versand (`mutes.Expire`). Vorher/nachher landen `nas_alarm_started`/
  `nas_alarm` im Verlauf (beide mit `demo`=bool; Alt-Einträge ohne das Feld
  erkennt man am Text „DEMO-MODUS“). `runBroadcast` nimmt EINE
  Momentaufnahme von Liste und Demo-Zustand, prüft damit `expect_demo` und
  sendet mit genau ihr; die Antwort trägt `started_at`. Fehlerursachen
  (DNS/TLS/Timeout, Probe-Sperre) stehen als `err` im Ergebnis (das
  Dashboard zeigt sie je Empfänger) und im Journal. Bewusste
  Entscheidung: Die manuelle Alarmierung braucht man gerade dann, wenn die
  ESP32-Kette klemmt — sie darf deshalb nicht am Poll des ESP32 hängen.
  `ALARM`-Commands legt das Dashboard nur noch als **Demo-Werkzeug** an
  (Button „Demo-Alarm über die Box"): serverseitig gesichert
  (`model.DemoBlockReason`) — nur bei aktivem Demo-Modus UND nur, wenn der
  letzte Status-Push des ESP32 die aktuelle `keys_version` bestätigt, genau
  EINEN Empfänger (`keys_count=1`) meldet und jünger als
  `offline_after_seconds` ist (sonst könnte der Testalarm noch an die volle
  Liste gehen). Geprüft beim Anlegen (in derselben Änderung des Zustands)
  UND beim Ausliefern in `poll.php` (`model.DemoAlarmStillSafe`): Hat sich
  der Demo-Stand seit dem Anlegen geändert (`demo_changed_at` im Befehl),
  wird der Befehl als `cancelled` verworfen. REAL ALARM, ENTWARNUNG und
  DEMO-ALARM senden `expect_demo` mit (`'0'` = LIVE, sonst `key_id`) –
  Pflichtfeld; fehlt es oder weicht der Modus ab, antwortet der Server mit
  409 `mode_changed` und sendet NICHTS.
  **Nachsendung nach einem Teilausfall**: REAL ALARM und ENTWARNUNG nehmen
  optional `only_ids="3,5"` an (`requestedOnlyIDs` → `narrow`); die Auswahl
  kann die effektive Empfängerliste nur VERKLEINERN (Demo-Modus bleibt beim
  Test-Empfänger, gelöschte ids fallen heraus). Ein vorhandenes, aber
  unbrauchbares Feld wird mit 400 abgelehnt, eine leere Schnittmenge sendet
  nichts — NIE ersatzweise an alle. Dafür tragen die Sende-Ergebnisse und
  `model.Effective` die `id` (`api/keys.php` gibt sie nicht aus); im Verlauf
  steht `resend` = Anzahl. Eine Nachsendung trägt wie in der Firmware die
  Zeit des URSPRÜNGLICHEN Versands (das Dashboard schickt `orig_at` =
  `started_at` der ersten Antwort, angenommen bis 24 h; sonst jüngster
  `*_started` ohne `resend` im Verlauf, aber nur bis 6 h alt, sonst jetzt)
  plus „(verspaetet zugestellt)“ (`stampedBody`); das Dashboard behält die
  Liste der nicht Erreichten (`unreached` im Store, gemerkt in
  `localStorage`) sichtbar, bis ein neueres Ergebnis sie ersetzt oder der
  Admin „Ausblenden“ klickt. Der `ALARM`-Zweig in der Firmware
  läuft durch dieselbe Zustellung wie ein Relaisalarm
  (`startAlarm(true, …)`/`processPendingAlarm()`, Merker `pendingIsRemote`),
  setzt aber KEINEN Cooldown und keine Wiederbewaffnung (sonst würde ein echter
  Relaisalarm danach `COOLDOWN_MS` lang verworfen); ein Relaisalarm während der
  Demo-Zustellung hat Vorrang und ersetzt sie. Läuft schon eine Zustellung,
  antwortet die Box `skipped_busy`. Die Box führt `ALARM` nur aus, wenn die
  `keys_version` derselben Poll-Antwort (≥ 1) ihrer eigenen gleicht und sie
  genau EINEN Empfänger hat – sonst ACK `skipped_unsafe_list`; immer mit
  `ALARM_VOLUME` (das Probealarm-Fenster gilt nur für Relaisalarme). Der Status-Push meldet `alarm_source`
  (`relay`|`remote`) und den Zähler `alarm_seq`.
  **TEST** läuft dagegen absichtlich über den ESP32 (Poll → `sendStatus()` an
  `BARK_KEY_STATUS`) — er testet die halbe Kette mit — und darf die
  Alarm-Zustandsmaschine nicht verändern; während `alarmPending` antwortet
  die Box `skipped_busy`. **ENTWARNUNG** (`false_alarm`,
  Felder aus `bark.FalseAlarmFields`): ebenfalls **Critical Alert**
  (ASCII-Texte) an die effektive Empfängerliste, direkt vom Server — muss
  durchdringen, sonst fährt jemand umsonst los. Unterschied zum Alarm
  (`bark.AlarmFields`): kurzer Standardton (`bark_false_alarm_sound`, Default
  `glass`) statt `alarm_fw` und **kein** `call=1`. Stummschaltungen
  (Arbeitsmodus) gelten wie beim Alarm (überfällige rechnet die Leseseite
  schon vorher als laut, `mutes.Expire` schaltet sie nach dem Versand
  zurück). Im Demo-Modus geht auch sie nur an den Test-Empfänger.
- **Empfängerliste wird im Dashboard gepflegt** (eine Quelle für beide
  Alarmwege): versioniert in `state.json` (`recipients`, `keys_version`,
  `next_id`), verwaltet über `dashboard_api.php` (`internal/dashapi/keys.go`:
  `keys_list`/`keys_add`/`keys_delete`, dazu `keys_test` = Test-Push an EINEN
  Empfänger, `internal/dashapi/keystest.go` mit `bark.TestFields`: normale
  Mitteilung `level=active` mit dem Alarmton, bewusst KEIN Critical Alert und
  ohne Versions-Bump — prüft Key und Ton ohne Demo-Modus; das Dashboard
  fragt vorher nach, weil dabei der Alarmton spielt; letzter
  Empfänger nicht löschbar, max. 10 = `model.MaxRecipients`, Key-Format
  validiert). Jede Änderung läuft als EINE Änderung über `Store.Update`
  (`internal/dashapi/change.go`); Versionen nur über `model.Bump` — monoton
  (Hochwassermarke `keys_version` in `state.json`, dazu die zuletzt von der
  Box gemeldete `keys_version` im Maximum: nach Verlust des Datenordners
  liefe die Version sonst auf eine Nummer, die die Box mit anderem Inhalt
  kennt; ein zurückgespielter Stand braucht `fw-alarm state-bump`). Neue ids
  vergibt `model.AllocateID` ebenso über eine Hochwassermarke (`next_id`).
  `model.Effective` bereinigt (gültige Keys, keine Duplikate, max. 10) —
  genau das, was die Firmware akzeptiert. `poll.php` liefert
  `keys_version=N` mit; weicht sie ab, holt der ESP32 die Liste über
  `api/keys.php` (Plain Text: `version=`, `count=`, `key0=`…, Nonce gespiegelt)
  und persistiert sie per `Preferences` im NVS (`syncAlarmKeys()`), damit sie
  Reboot/NAS-Ausfall übersteht. Sync **nie** während eines offenen
  RELAIS-Alarms; ein offener Demo-Alarm hält ihn nicht auf, wird aber
  verworfen, wenn sich das Key-Set ändert (seine `keyDone[]` gehören zur alten
  Liste – sonst ginge sein Rest z.B. an die volle LIVE-Liste). Leere oder
  unplausible Listen (`ok`≠1, falsche Nonce, `version` < 1, `count`, ungültiger
  Key) werden verworfen – mit eigenem Backoff (`KEY_SYNC_REJECT_BACKOFF_MS`)
  und EINER Owner-Warnung bis zur nächsten angenommenen Liste. NVS-Schreib-
  reihenfolge in `saveAlarmKeys()`: `v=0` → Einträge → `n` → echte Version
  (Rückgaben geprüft); `loadAlarmKeys()` prüft `n`, `v` ≥ 1 und jeden Key per
  `validAlarmKey()` – sonst config.h-Liste mit Version 0 (erzwingt Sync). Eine
  Übernahme wird nur dann (als Owner-Warnung mit Wiederholung) an den Owner
  gemeldet, wenn sich das **Key-Set** geändert hat
  (Anzahl oder Keys, inkl. Demo-Wechsel) — reine Stumm-Wechsel (Arbeitsmodus)
  laufen bewusst still, sonst käme bei jedem Kurzbefehl-Aufruf der Kollegen
  ein Push. `BARK_KEYS_ALARM` (config.h) und `bark_keys_alarm`
  (`config.toml`) sind nur noch Start-/Fallback-Listen: die Firmware nutzt
  ihre nur bis zum ersten Sync (Version 0), der Server seine, solange die
  EFFEKTIVE Liste leer ist (auch bei Version > 0, z.B. alle Keys ungültig;
  entdoppelt) und im Notbetrieb ohne Not-Kopie (`alarmto.Now`).
  Liste und Demo-Zustand stehen im selben Schnappschuss – `api/keys.php`
  sieht nie eine halbe Änderung.
  `keys_list` liefert `muted` effektiv (überfällig = laut) plus
  `mute_overdue`: Die Rückschaltung ist fällig, aber nicht gespeichert – die
  BOX alarmiert dann weiter stumm, denn sie holt die Liste nur bei neuer
  Version (das Dashboard zeigt die Zeile orange als „Evtl. stumm“). Im
  Notbetrieb (Zustand nicht lesbar) antwortet `keys_list` mit
  `code=keys_corrupt`.
  Weitere Empfänger-Aktionen (alle Admin+CSRF, Verlauf über `keyEvent` in
  derselben Änderung): `keys_rename` (Name wie bei `keys_add`; KEIN
  Versions-Bump, die Box kennt den Namen nicht; ist es der aktive
  Demo-Empfänger, zieht der Name im Demo-Zustand mit; Ereignis
  `key_renamed`), `keys_replace_key` (neuer Bark-Key für denselben
  Empfänger, Name/Stumm-Zustand/`mute_token`/Telefon bleiben; bumpt die
  Version; für den AKTIVEN Demo-Empfänger abgelehnt, weil der Demo-Modus den
  Key hält; Duplikat-Prüfung wie `keys_add`; `key_replaced` mit
  beiden Keys nur maskiert) und `keys_set_phone` (Telefonnummer `''` = löschen,
  sonst `/^[0-9+\-\/() ]{3,30}$/`, `model.NormalizePhone`; KEIN Bump;
  `key_phone_changed` ohne Nummer)
  sowie `keys_new_mute_token` (neuer Geheim-Token = neue Kurzbefehl-Links, die
  bisherigen gelten sofort nicht mehr – der Ausweg, wenn ein Link in falsche
  Hände geraten ist; Stumm-Zustand bleibt; KEIN Bump; der Token steht weder in
  der Antwort noch im Verlauf, Ereignis `key_token_renewed`; der alte
  `key=`-Link hängt am Bark-Key und wird nur durch `keys_replace_key`
  entwertet).
  `keys_add` nimmt optional `phone` (gleiche Prüfung; ungültig = nichts
  angelegt). Die Telefonnummer ist reine Dashboard-Anzeige: `keys_list` liefert
  sie nur der Admin-Rolle, NIE `api/keys.php`, Bark-Texte oder der Verlauf.
- **Demo-Modus (Dashboard, nur Admin)**: leitet beide Alarmwege auf genau einen
  Test-Empfänger aus der gepflegten Liste um — ohne Firmware-Änderung, über
  denselben Empfängerlisten-Mechanismus: `demo` in `state.json` hält den
  Zustand (`model.Demo`), `model.Effective` liefert im Demo-Modus nur den
  Demo-Key (genutzt von `api/keys.php` UND dem Alarm des Servers), jeder
  Moduswechsel erhöht die `keys_version` → ESP32 holt die Liste beim nächsten
  Poll. `demo_set` (`internal/dashapi/demo.go`) ändert Modus und Version in
  EINER Änderung – Liste, Demo-Zustand und Version können nicht
  auseinanderlaufen. Ausschalten ist idempotent und erhöht immer die Version
  (Reparaturweg: die Box holt die Liste dann sicher neu). Schutzregeln:
  Demo-Empfänger muss aus der Liste stammen (beim Zurückschalten existiert
  so garantiert eine nicht-leere Liste, die der ESP32 akzeptiert), der
  aktive Demo-Empfänger ist nicht löschbar, das Dashboard zeigt auf jeder
  Seite ein oranges Demo-Band mit Sync-Status (`demo_sync_ok` bzw. Vergleich
  ESP32-`keys_version` vs. Server-Version). Der Alarm selbst ist im
  Demo-Modus bewusst zeichengenau identisch mit einem echten (gleicher
  Text/Ton/Level, kein Demo-Zusatz) — nur die Empfängerliste ist kürzer.
  (`demo_repaired` und `code=inconsistent` stammen aus der PHP-Fassung mit
  getrennten Dateien; alte Verlaufseinträge bleiben lesbar.)
- **Arbeitsmodus (Stummschaltung pro Empfänger)**: `muted`/`muted_at`/
  `mute_volume` pro Empfänger in `state.json`; stumme Keys bekommen
  weiterhin denselben Critical Alert, aber mit ihrer **Stumm-Lautstärke**
  (`mute_volume` 0–10, Default 0 = lautlos) und ohne `call=1` — durchbricht
  trotzdem Stummschalter/Fokus (beide Alarmwege: `bark.AlarmFields` mit
  Stumm-Zustand und -Lautstärke und die Firmware über `alarmKeyMuted[]`/
  `alarmKeyMuteVolume[]`). Umschalten per öffentlichem GET/POST-Endpoint
  `api/mute.php?t=<GEHEIM_TOKEN>&state=on|off` (`internal/mutelink`; Token
  `mute_token` pro Eintrag, im Dashboard kopierbar und nur an die
  Admin-Rolle ausgeliefert; Alt-Form `key=<BARK_KEY>` bleibt gültig; Bremse
  gegen Durchprobieren über einen Zähler pro Absender in `runtime.json`
  (`web.ThrottleHit`, Bucket `mute`, ohne künstliches Warten) — gezählt und
  gebremst werden NUR Fehlversuche, ein gültiger Token funktioniert immer
  (sonst könnte jemand hinter derselben Adresse die Links aller Kollegen
  sperren); idempotent; ruft ein BROWSER den Link auf
  (`Sec-Fetch-Dest: document` bzw. `Accept: text/html`, `wantsHTML`),
  antwortet `reply` mit einer kleinen lesbaren HTML-Seite
  (`internal/mutelink/templates/mute.html`, ohne Token/Key, Stylesheet des
  Dashboards) — Kurzbefehle und Skripte bekommen UNVERÄNDERT den Text
  `ok=1`/`muted=…`; HEAD-Anfragen und bekannte Link-Vorschau-Abrufer
  (iMessage/WhatsApp/… User-Agents, `isPreview`) schalten bewusst NICHTS um;
  bewusst KEIN `name=`-Parameter — Namen wären erratbar) oder per
  Dashboard-Aktion `keys_mute` (Admin+CSRF); Stumm-Lautstärke über
  `keys_set_mute_volume` (Admin+CSRF). Jeder Wechsel erhöht die
  `keys_version`; `api/keys.php` liefert `muted{i}=0|1`- und
  `mutevol{i}=0..10`-Zeilen mit (NIE die Tokens), die Firmware persistiert
  sie im NVS (`m{i}`/`mv{i}`, fehlend = laut bzw. 0 — alte Firmware/alter
  Server bleiben so in sicheren Modi). Jeder Empfänger hat ab dem Anlegen
  einen Token (`model.NewMuteToken`). Sicherheitsnetz: Zurückschalten
  überfälliger Stummschaltungen (`model.ExpireStaleMutes`, aufgerufen über
  `mutes.Expire`; Höchstdauer `model.MuteMax` = EINE Stelle: der im
  Dashboard über `settings_list`/`settings_set` (nur Admin) eingestellte
  Wert in `state.json`, Stufen 2/4/6/8/12/16/24 h plus der Wert aus
  `config.toml`, sonst `mute_max_seconds` aus `config.toml`, Default 12 h,
  0 = aus): läuft in `api/poll.php` (damit es den Relaisweg auch OHNE
  Prüf-Lauf erreicht), im Kurzbefehl-Link, in `api/keys.php`, in
  `keys_list` und vor jeder Empfänger-Änderung, nach jedem Alarm-Versand und
  im Prüf-Lauf (dort auch ohne `bark_key_status`); die Leseseite rechnet
  überfällige Stummschaltungen schon vorher als laut (`model.MuteIsStale` —
  EINE Definition für beide). Die Info-Pushs dazu laufen erst NACH dem
  Sichern und nie vor der Antwort an die Box (über `Store.UpdateThen` und
  `Core.Bg`) — der ESP32 hat nur 4 s Timeout. Der Prüf-Lauf erinnert
  zusätzlich am Status-Key (Standard max. 1×/Tag), solange jemand stumm ist
  (`internal/watch/reminders.go`).
  Beim **manuellen** Umschalten geht bewusst KEINE Bestätigung mehr an den
  betroffenen Key (Nutzerentscheidung, störte nur); nur die **automatische**
  Rückschaltung meldet sich weiterhin (ASCII-Texte!).
- **Dauerhaft stumm (`mute_permanent`)**: Pro Eintrag abschaltbares
  Sicherheitsnetz für längere Abwesenheiten. Ist das Flag gesetzt, überspringt
  die automatische Rückschaltung den Eintrag — die Stummschaltung läuft dann
  NIE von selbst aus. Bewusst **reine Server-Logik**:
  Die Firmware kennt weiterhin nur `muted`/`mutevol`, `api/keys.php` liefert
  das Flag NICHT aus, und es gibt **keine** Firmware-Änderung dafür. Deshalb
  bumpt `keys_set_mute_permanent` (Admin+CSRF) die `keys_version` nur, wenn
  sich dabei auch `muted` ändert — sonst löst es einen sinnlosen Key-Sync aus.
  Einschalten setzt immer zugleich `muted=true` (kein Zustand „permanent, aber
  laut"). Beenden geht über `keys_set_mute_permanent`, `keys_mute` (Laut) und
  `api/mute.php?state=off` — alle drei löschen das Flag, weil „laut" immer die
  sichere Richtung ist. Diese Regel steht EINMAL in `model.ApplyMute`, über
  die alle Stumm/Laut-Schalter laufen (Dashboard, Kurzbefehl-Link,
  automatische Rückschaltung); sie meldet zurück, ob eine
  Dauer-Stummschaltung endete (→ zusätzlicher `key_mute_permanent`-Eintrag).
  Der öffentliche Kurzbefehl-Link kann es bewusst **nur
  beenden, nie setzen**. `keys_list` liefert `mute_permanent` mit und lässt
  `mute_until` dann weg (es gibt keine Endzeit); das Dashboard zeigt eine
  eigene rote Pille „Dauerhaft“. Der Prüf-Lauf zählt dauerhaft Stumme
  getrennt und erinnert für sie nur 1×/Woche statt 1×/Tag —
  eine bewusste Dauereinstellung darf nicht täglich pingen. (Beides sind
  Standardwerte — die Abstände stellt der Admin im Dashboard ein, siehe
  nächster Punkt.)
- **Meldungen an den Admin (einstellbar)**: Was der Server an `bark_key_status`
  schickt und wie, stellt der Admin im Dashboard ein (Einstellungen →
  „Meldungen an mich“; `notify_list`/`notify_set`/`notify_test` in
  `internal/dashapi/notify.go`, alle nur Admin; gespeichert in `state.json`).
  EINE Quelle für Arten und Möglichkeiten: `notify.Types` und
  die globalen Einstellungen (`globalSpecsFor`, nach außen über
  `notify.Settings`) in `internal/notify/types.go`. Jeder Wert ist eine
  Auswahl aus festen `choices`; `notify.Settings` liefert immer einen
  vollständigen, geprüften Stand (Unbekanntes fällt auf den Standard),
  `notify_set` lehnt unbekannte Werte ab und speichert NUR ausdrücklich
  Gesetztes — alles andere folgt weiter den Standards bzw. `config.toml`
  (`watchdog_offline_after_seconds`, `demo_reminder_after_seconds`). Pro Art:
  ein/aus, Dringlichkeit (Bark-Level passive/active/timeSensitive/critical),
  Verhalten in der Ruhezeit und Artspezifisches (Offline-Schwelle,
  Wiederholungen, „wieder da“-Meldung …); global: Ruhezeit (kappt die
  Dringlichkeit auf leise, außer bei Arten mit `ignore_quiet`), Ton,
  Lautstärke kritischer Meldungen und ein Stellvertreter (`extra_id` aus der
  Empfängerliste, best effort). ALLE Admin-Meldungen des Servers laufen über
  `notify.Send` (Rückgabe `sent`/`failed`/`off`, Texte per `bark.ASCII`;
  Ausnahme: `report-failure`, eigener Prozess);
  `notify.SendToAll` bleibt nur für die Info an BETROFFENE Empfänger
  (automatische Laut-Rückschaltung). Standard: die alten Arten sind an und
  leise; NEUE Arten (`login_success`, `mute_changed`, `mute_expired`,
  `box_restart`, `box_health`, `weekly_report`) sind AUS – Ausnahme
  `passkey_changed`: an und leise (selten, sicherheitsrelevant). Im
  Prüf-Lauf gilt eine abgeschaltete alte Art als erledigt (Einmal-Logik und
  Verlaufseintrag laufen weiter, Zeile `OHNE_PUSH …`); die neuen Arten
  wertet er abgeschaltet gar nicht erst aus. `box_offline` und `nas_web`
  sind sicherheitsrelevant (`important`): Das Dashboard fragt vor dem
  Abschalten nach und zeigt den Zustand als Hinweis
  (`watchdog.offline_alert`/`web_alert` im Status).
  Meldungen aus Web-Anfragen (Login, Kurzbefehl-Link, Status-Push der Box)
  gehen erst NACH der Antwort raus (`Core.Bg`) — keine Antwort wartet auf
  Bark. `box_restart` erkennt `api/status.php` an der gesunkenen `uptime_s`
  derselben `device_id` ODER an einem nach hinten gesprungenen
  Startzeitpunkt (`seen_at − uptime_s`, fängt Absturz-Schleifen mit einem
  Push pro Start) – Letzteres nur, wenn `uptime_s` nicht länger ist als der
  Abstand zum vorigen Push (sonst täuscht eine NTP-Korrektur der
  Server-Uhr bei einer seit Wochen laufenden Box einen Neustart vor;
  `model.EvaluatePush`).
  Regeln, die bleiben müssen: (1) `notify.Send` liefert
  `off` NUR bei abgeschalteter Art oder leerem Status-Key — ein eingetragener,
  aber ungültiger Key ist `failed` (sonst hakt der Prüf-Lauf einen Ausfall
  still als gemeldet ab), eine unbekannte Art ebenfalls. Hat nur der
  Stellvertreter angenommen, ist das `sent` (kein Wiederholen alle 15 min an
  ihn) mit `Used.PrimaryFailed` – der Prüf-Lauf führt den Status-Key dann
  trotzdem als gestört. (2) Die Standards aus `config.toml` gelten
  SEKUNDENGENAU (Auswahl-Schlüssel sind Sekunden: `offline_after_s`,
  `after_s`), nichts wird gerundet. (3) „Wieder online“ gibt es erst nach
  einem NEUEN Status-Push, nicht schon, weil die Schwelle hochgesetzt wurde.
  (4) War eine fällige Meldung abgeschaltet, wird sie nach dem
  Wiedereinschalten sofort nachgeholt; ohne zugestellte Ausfall-Meldung gibt
  es kein „wieder da“. (5) Die Erinnerung „weiterhin OFFLINE“ nutzt
  denselben Text wie die erste Meldung. Der Text kommt aus `boxOfflineText`
  (`internal/watch/texts.go`) und gibt nie dem Server die Schuld (Status-Pushs
  kommen auch bei kaputter Platte an): Solange der letzte Status der
  Box über die Brücke kam (`via_bridge`, also bis zum Flashen), nennt er das
  NAS zu Hause als möglichen Grund – und als wahrscheinlichen, wenn auch der
  Außen-Wächter (er läuft auf demselben NAS) seit > 9 min schweigt; dann
  entfällt der Satz „Relaisalarm wuerde NICHT ausgeloest“, denn die Box
  alarmiert weiter direkt über Bark. „Dashboard DEFEKT“ hat einen festen
  Text (`defektBody`, Ursache aus dem Speicher-Selbsttest). (6) Die
  Lese-Rolle erfährt nichts über diese Einstellungen (auch nicht
  `outside_silent_after_s` – ihr Urteil über den Außen-Wächter rechnet mit
  dem Standard und kann von dem des Admins abweichen): kein `notify_changed`
  in `log_view`, kein `offline_alert`/`web_alert`/`outside_alert` im Status
  (dort liest `notify.ImportantFlags` nur diese Schalter, nicht die ganze
  Tabelle). (7) `heartbeat_ok=0` zählt
  nur als Fehler, wenn `last_heartbeat` nicht `nie` ist (nur genau „0“;
  Speicherwerte 0 = unbekannt) — Schwellen für
  `box_health` stehen doppelt (`internal/watch/health.go` und
  `web/assets/app/logic.js`), beide Stellen anpassen;
  `tests/dashboard/health-thresholds.test.mjs` vergleicht sie.
  Der Kurzbefehl-Link leitet Browser nach dem Umschalten per 303 auf
  `mute.php?done=…` um (ohne Token, schaltet nichts), damit Neu-Laden nicht
  erneut schaltet. NICHT einstellbar ist, was die Firmware selbst sendet
  (Heartbeat, Start-Meldung, „Kontakt klemmt?“, Listen-Übernahme, TEST).
- **Command-Protokoll** ist Plain Text (`ok=1`, `nonce=...`, `id=...`,
  `type=...`). Der ESP32 schickt pro Poll eine Nonce, die der Server spiegeln
  muss. Der Server vergibt monotone IDs, markiert einen gepollten Befehl
  sofort persistent als `delivered` und sendet ihn nicht erneut; der ESP32
  ACKt danach. Diese at-most-once-Auslieferung verhindert
  Replay-Doppelalarme bei einem Neustart des Servers oder verlorenen alten
  Antworten. ACK-Verlust führt zu Dashboard-Status `delivered`, nicht zu
  heimlichem Neuauslösen. `poll.php` und `ack.php` sind bei klemmender
  Ablage NICHT fatal: Poll antwortet ohne Befehl (`type=NONE`, aber mit
  `keys_version`), ACK antwortet `OK` und protokolliert nur – ein HTTP 500
  schickte die Box in ihren Fehler-Backoff, in dem sie auch keinen Status
  mehr pusht (Regeln in `internal/model/command.go`, siehe oben). Eine
  wiederholte, gleiche ACK wird nur bestätigt (kein zweites `acked` im
  Verlauf). Ein nicht abgeholter `pending`-Befehl
  verfällt nach `pending_command_ttl_seconds` (Default 300 s) als `expired` und
  ist im Dashboard abbrechbar (`cancelled`) — ein Befehl an einen toten ESP32
  darf nicht Stunden später noch ausgeführt werden.
- **Probealarm-Fenster dämpft nur die Lautstärke, unterdrückt nichts**: Der
  wöchentliche ILS-Probealarm löst weiterhin bewusst den vollen Alarm aus (testet
  die ganze Kette wöchentlich mit) — er geht nur leiser raus. Erkennt die Firmware
  einen Alarm im Fenster (`inProbeAlarmWindow()`: `PROBE_WEEKDAY`,
  `PROBE_WINDOW_START_MIN`…`PROBE_WINDOW_END_MIN`, alles aus `config.h`), sendet sie
  `PROBE_ALARM_VOLUME` (5) statt `ALARM_VOLUME` (10) — sonst zeichengenau identisch
  (gleicher Text/Ton, weiterhin `level=critical`, weiterhin `call=1`). Das Fenster
  darf **niemals** dazu führen, dass ein Alarm ausbleibt. Sicherungen, die bleiben
  müssen: ohne NTP-Zeit (`getLocalTime()` schlägt fehl) gilt die volle Lautstärke;
  außerhalb von `PROBE_WEEKDAY` ebenso; die Lautstärke wird **einmal bei der
  Erkennung** in `pendingVolume` festgehalten (wie `pendingBody`; beides in
  `alarmTimingFor()` – bei einem eingerasteten Impuls für den Zeitpunkt seines
  Beginns), damit Nachsende-Runden nach Fensterende nicht plötzlich laut
  werden (auch nicht nach einem Neustart: `pendingVolume` liegt im RTC). Stumme Empfänger
  (Arbeitsmodus) bleiben unabhängig davon bei ihrer Stumm-Lautstärke. Der manuelle
  Dashboard-Alarm des Servers kennt das Fenster bewusst **nicht** —
  ein Mensch löst nie den Probealarm aus.
- Bark-Versand: simple `application/x-www-form-urlencoded`-POST mit manuellem
  `urlEncode()` — **keine JSON-/HTTP-Bibliothek** hinzufügen. Nur ESP32-Core-Libs
  (`WiFi`, `HTTPClient`, `WiFiClientSecure`, `time.h`, `esp_task_wdt`,
  `esp_timer`, `esp_system`, `esp_attr`, `Preferences`).
- Watchdog-Init ist core-versionsabhängig (`ESP_ARDUINO_VERSION_MAJOR >= 3` vs. 2.x)
  — beide Zweige beibehalten. Im 3.x-Zweig ist der Task-Watchdog ab Werk schon
  initialisiert: liefert `esp_task_wdt_init()` `ESP_ERR_INVALID_STATE`, muss
  `esp_task_wdt_reconfigure()` folgen, sonst bleiben die Default-Werte (5 s, kein
  Reset) aktiv. Scheitert die Einrichtung, warnt die Box den Owner. Wirksam ist
  `WDT_EFFECTIVE_TIMEOUT_S` = max(`WDT_TIMEOUT_S`, 60 s bzw. ungünstigster
  HTTPS-Versuch + 10 s) – ein Versuch (DNS ~15 s + Verbindung + Handshake +
  Senden + Antwort) muss sicher darunter bleiben; gefüttert wird vor/nach jedem
  Versuch und zwischen den Keys.

## Bewusste Entscheidungen (nicht „wegoptimieren")

- TLS via `client.setInsecure()` (keine Zertifikatsprüfung) — gewollt, einfach/robust.
  Gilt auch für das NAS; Authentifizierung läuft über ein langes Maschinen-Token.
- OTA ist **nicht** eingebaut, nur als README-TODO dokumentiert.
- **Cloudflare vor dem Dashboard** (Zone `tunero.dev`, Einstellungen müssen so
  bleiben): Bot Fight Mode AUS (lässt sich im Free-Plan nicht pro Adresse
  ausnehmen), Mindest-TLS 1.2 (die Box kann nur 1.2), „Always Use HTTPS“ an;
  für `alarm.tunero.dev` eine Konfigurationsregel (Browser Integrity Check,
  E-Mail-Verschleierung, Rocket Loader, Under-Attack, RUM aus) und eine
  Cache-Regel (Cache umgehen) – sonst blockt oder verändert Cloudflare die
  Antworten für Box, NAS-Brücke und Kurzbefehle. Bewusst KEIN Cloudflare
  Access davor (Mail-Code wäre im Notfall Reibung). Cloudflare beendet TLS
  und sieht Maschinen-Token, Bark-Keys und Stumm-Tokens im Klartext – in
  Kauf genommen; das Cloudflare-Konto braucht deshalb zweistufige Anmeldung.
  Lokal verwalteter Tunnel (`cloudflared`, Konfiguration
  `server/cloudflared/config.yml.example`). `server/check.sh public` prüft,
  dass ein Aufruf wie von der Box (TLS 1.2, kein `Accept`) und einer ohne
  `Accept` die Antwort der APP bekommen.
- **Auf der VM nichts über `/tmp`**: Was root ausführt (`server/setup.sh`,
  `check.sh`) oder was Geheimnisse enthält, wird in einen Ordner im
  Home-Verzeichnis kopiert (`~/fw-server`, Rechte 700 für Geheimnisse) –
  `/tmp` ließe einen anderen lokalen Benutzer Dateien unterschieben oder
  mitlesen. `setup.sh` verweigert den Start aus `/tmp`, `deploy.sh` nutzt
  `mktemp -d`.
- Alarm-Sound `alarm_fw` ist ein **eigener importierter** Bark-Ton; muss auf jedem
  Empfänger-iPhone vorhanden sein, sonst Standardton.
- Anmeldung und Zugang zum Dashboard (`internal/web`, `internal/box`):
  separate Auth für Maschine (`REMOTE_MACHINE_TOKEN`, auf dem Server nur
  SHA-256-Hash `machine_token_sha256`, **nur per POST**, Hash-Vergleich
  case-/whitespace-tolerant, `internal/web/machine.go`) und Mensch
  (Dashboard-Login mit Passwort-Hash + CSRF, `internal/web/login.go`: 1 s
  Pause nach einem Fehlversuch plus Sperrfenster pro Absender (IPv4 einzeln,
  IPv6 als /64, `web.ThrottleKey`) nach zu vielen Fehlversuchen als
  Brute-Force-Bremse — der Versuch wird VOR der Passwortprüfung gezählt
  (`web.ThrottleHit`); nur eine Anmeldung als Admin setzt den Zähler des
  Absenders zurück, eine mit dem Lese-Konto nimmt nur ihren eigenen Versuch
  zurück (im selben Sperrfenster), Login-POSTs von fremden Seiten (maßgeblich ist allein
  `Sec-Fetch-Site`: erlaubt sind `same-origin`, `none` und ein fehlender
  Header; `cross-site` UND `same-site` werden abgelehnt – unter
  `alarm.tunero.dev` wäre `same-site` jede andere Seite auf tunero.dev —
  bewusst KEIN Origin/Host-Vergleich, der hinter einem Host-umschreibenden
  Proxy jeden Login sperren würde) werden vorher abgewiesen; die Zähler
  liegen flüchtig in `runtime.json`, ein klemmendes Sichern sperrt den Login
  nie; höchstens 500 gezählte Absender pro Bremse, darüber werden NEUE nicht
  gezählt – bewusst kein Sammel-Zähler, den ein Angreifer füllen und so den
  Admin aussperren könnte), Session-Idle-Timeout 12 h (`sessionMaxIdle`;
  das Sitzungs-Cookie ist ein DAUERHAFTES 12-h-Cookie, bei jeder
  angemeldeten Anfrage erneuert – iOS wirft Cookies ohne Ablaufdatum weg,
  sobald die Home-Bildschirm-App geschlossen wird; Name und Eigenschaften
  siehe „HTTP-Regeln“ oben; Logout löscht auch das Cookie; die
  Status-Antwort liefert das aktuelle CSRF-Token mit, damit ein alter Tab
  nach Neu-Login nicht am veralteten Token scheitert; eine Sitzung gibt es
  NUR für Angemeldete: `web.Resume` setzt sie nur fort, wenn ein
  Sitzungs-Cookie mitkommt; eine unbekannte Sitzung wird ohne Lösch-Cookie
  verworfen – das überschriebe bei einer verspäteten Anfrage das Cookie
  einer Neuanmeldung; angelegt wird sie erst bei erfolgreicher Anmeldung
  (`web.Begin`) – anonyme Aufrufe bekommen weder Cookie noch Sitzung (sonst
  füllte jeder Scanner `sessions.json`); die Sitzung ist an die
  Zugangsdaten gebunden (`auth_stamp` = `Config.AuthStamp`, HMAC über
  Rolle+Benutzer mit dem Passwort-Hash aus `config.toml`): Passwort ändern
  meldet ALLE Sitzungen dieses Kontos ab und entwertet seine Passkeys – der
  einzige sichere Weg, ein verlorenes, angemeldetes Handy auszusperren, denn
  eine pollende Sitzung läuft sonst nie ab; das Löschen seines Passkeys
  beendet nur die Sitzungen, die mit ihm begannen, nicht die mit dem
  Passwort, die es zum Anlegen fast immer gab), ein
  laufender REAL ALARM blockiert keine anderen Anfragen
  derselben Sitzung, ändernde Aktionen nur per POST, Sicherheits-Header/CSP
  zentral in `web.SecurityHeaders` (dazu `Cache-Control: no-store` für JEDE
  Antwort außer den statischen Dateien – ein von einem Proxy/CDN
  zwischengespeichertes `ok=1` des Kurzbefehl-Links hieße, dass nichts
  geschaltet wurde), Verlauf `history.jsonl` mit Rotation ab 5 MB, Assets
  mit `?v=<Hash des Inhalts>` (`web.AssetVersion`) und ETag. Hinter dem
  Tunnel sieht der Server nur die Adresse des Proxys und kein HTTPS: Dafür
  gibt es `trusted_proxies` + `proxy_client_ip_header` in `config.toml`
  (beide leer = nur die Adresse der Verbindung; über einen Unix-Socket gilt
  jede Anfrage als vom Tunnel). NUR bei Anfragen von einem dieser Proxys
  zählen `X-Forwarded-Proto` (`web.IsHTTPS` → Secure-Cookie, HSTS) und die
  Adress-Kopfzeile (`web.ClientIP`, bei `X-Forwarded-For` der LETZTE
  Eintrag) – alle Bremsen pro Absender laufen über `web.ThrottleKey`.
  Nie eine Forwarded-Kopfzeile ohne diese Prüfung auswerten (sonst sucht sich
  jeder Besucher seine Adresse aus; `internal/web/proxy.go`).
  Bark-Antworten werden nicht eingelesen (`bark.Client` verwirft den
  Inhalt, es zählt nur der HTTP-Code; keine Weiterleitungen). Zusätzlich
  optionaler Lese-Benutzer (`dashboard_readonly_user`/`..._password_hash`,
  Rolle in der Sitzung, fehlende oder unbekannte Rolle = `readonly`,
  fail-closed): sieht Status + Empfängerliste, alle ändernden/auslösenden
  Aktionen werden **serverseitig** geblockt (UI-Ausblendung ist nur
  Komfort). Die Zugangsregeln ALLER Aktionen stehen an einer Stelle: die
  Tabelle in `internal/dashapi/actions.go` (`post`/`csrf`/`admin`, jeweils
  ausdrücklich); geprüft wird zentral vor jedem Handler (Methode 405 → CSRF
  403 `csrf` → Rolle 403 `readonly`), die Handler prüfen das NICHT noch
  einmal. Eine Aktion ohne Eintrag ist gesperrt (GET 405, POST 400) – neue
  Aktion = neuer Eintrag. Das Verlaufs-Panel liest die letzten Zeilen von
  `history.jsonl` (`log_view`, `logview.Read`; optional
  `filter=alarm|keys|system` über die Kategorie aus der Tabelle — sonst
  verdrängen die täglichen Stumm-Wechsel der Kurzbefehle die Alarme aus dem
  Fenster; `filter=alarm_core` = nur die Versand-Ereignisse für „Letzter
  Alarm“ auf der Übersicht, ohne die Befehls-Ereignisse der Demo-Alarme; was
  die Lese-Rolle nicht sehen darf (`notify_changed`, `passkey_added`,
  `passkey_removed`) wird VOR dem Abzählen
  aussortiert; ein `late_ack` trägt den Befehlstyp aus den gemerkten Typen
  der letzten Befehle) und liefert **nur serverseitig whitelistete Felder**
  aus (Keys stehen im Verlauf nur maskiert). EINE Tabelle für alle
  Verlaufs-Ereignisse: `internal/logview/events.go` (Kategorie, `core` =
  Versand-Ereignis, `admin` = nur für den Admin, freigegebene Felder mit
  Typ/Pfad/Standard; `TestEventTableMatchesGolden`); daraus folgen Kategorie,
  Vorprüfung und Ausgabe in `internal/logview/view.go`. Ein neues Ereignis
  braucht dort einen Eintrag, in `internal/model` seinen Namen samt
  `AllEvents` und in `web/assets/app/logic.js` einen Text (`describeLogEntry`)
  – sonst taucht es nicht auf. Einträge zu einem Empfänger schreibt
  `keyEvent` in `internal/dashapi/change.go` bzw. `internal/mutelink` (Key
  immer maskiert). Dauerhaft im Verlauf landen auch: Relaisalarme
  (`relay_alarm` — `api/status.php` loggt, wenn sich `last_alarm` (oder der
  Zähler `alarm_seq` – sendet erst die Firmware ab Stand 11/2026 (main),
  ebenso `alarm_source`/`core`/`max_alloc_heap`/`alarm_gaveup`; die Box im
  Betrieb kann noch einen älteren Stand ohne diese Felder haben, der Server
  muss mit beiden auskommen) gegenüber dem zuletzt gemerkten Stand DIESER
  Box ändert — gemerkt pro `device_id` (`alarms_seen` in `runtime.json`),
  damit ein zweites Board mit demselben Token nichts unterdrückt; Wechsel zu
  „nie" = ESP32-Reboot, kein Alarm; `source=remote` = Demo-Alarm, wenn die
  Box den ALARM-Befehl kurz zuvor (< 300 s nach der Auslieferung) mit
  `executed` quittiert hat ODER er vor weniger als 60 s ausgeliefert und
  noch nicht quittiert ist (die Box pusht ihren Status VOR der ACK – das ist
  der Normalfall) — sonst `relay`; die Fenster setzen `COOLDOWN_MS` ≥ 300 s
  voraus. Ein VERALTETER Push (traf früher ein als der gespeicherte,
  kleinere Laufzeit, < 60 s Versatz – passiert, wenn der Server hängt) wird
  nur bestätigt, nicht verarbeitet (sonst Status-Rücksprung,
  Doppel-`relay_alarm`, falscher Neustart); ein Neustart zählt nur, wenn die
  Laufzeit nicht länger ist als der Abstand zum vorigen Push (alles in
  `model.EvaluatePush`). Optional `box_device_id` in `config.toml`
  (= `REMOTE_DEVICE_ID` der echten Box): Dann zählen nur deren Pushs für
  Status/Wächter/Demo-Sicherung, nur sie bekommt Befehle (die Quittung eines
  anderen Boards gilt wie eine verspätete: `late_ack`, nichts quittiert); andere Boards mit
  dem Token werden angenommen, aber nur unter `devices` in `runtime.json`
  geführt (`model.DeviceHint` im Status: fremdes Board bzw. ohne die
  Einstellung „mehrere Boards melden sich“, sobald sich in den letzten 7
  Tagen mehr als eins gemeldet hat – mit ausdrücklichem „ACHTUNG … ist sie
  AUSGEFALLEN“, wenn eins davon schweigt, während ein anderes weiterpusht;
  ein Hinweis nur über gerade aktive Boards verschwände genau dann, wenn die
  echte Box tot ist)) und Wächter-Ereignisse (`box_offline`/`box_recovered`,
  gleiche Einmal-Semantik wie die Bark-Meldung), außerdem `box_restart` (nur
  nach Absturz/Watchdog/Brownout), `key_test`, `notify_changed`,
  `passkey_added`/`passkey_removed` und
  `watcher_silent`/`watcher_recovered` (Außen-Wächter verstummt/wieder da).
  Der ESP32-Status-Push enthält als Diagnose-Felder
  zusätzlich `reset_reason` (Token, im Frontend übersetzt und bei
  Watchdog/Panic/Brownout orange markiert), `free_heap` (Warnfarbe < 50 kB),
  `keys_muted`, `core` (Core-Version), `alarm_seq`, `alarm_source`,
  `max_alloc_heap`, `alarm_gaveup` und `suppressed_count` (verworfene
  Auslösungen, im Dashboard nur bei > 0 als graue Zeile „Verworfene
  Auslösungen (Sperrzeit)“, nie als Hinweis); `fw_build` = `FW_BUILD_MARKER` plus
  Kompilier-Zeitpunkt. Wie das Frontend diese Werte zeigt, steht unten im
  Punkt „Frontend des Dashboards“. Die CSP kommt ohne `unsafe-inline` aus
  (keine `style=`-Attribute in den Vorlagen und keine Inline-Skripte
  einführen – Startwerte gehen als meta-Tags an das Frontend).
  Offline-Wächter = der Prüf-Lauf im Server (siehe „Prüf-Lauf im Server“
  oben; kein Timer, keine DSM-Aufgabe): meldet per `notify.Send`
  (ASCII-Texte! Dringlichkeit, Abstände und Ein/Aus laut „Meldungen an den
  Admin“, Standard level=passive) einmalig Offline/Recovery an
  `bark_key_status`, erinnert an einen zu lange aktiven Demo-Modus
  (`demo_reminder_after_seconds`, danach max. 1×/Tag) und schreibt bei jedem
  vollen Lauf `last_run_at` in `runtime.json` — das Dashboard warnt daraus,
  wenn der Prüf-Lauf länger als 2 × `check_interval_s` + 300 s nicht lief
  (ohne das Feld 900 s; bei 0 = selbsttätige Läufe aus sagt es das). Er prüft per Speicher-Selbsttest
  (`store.SelfTest`: `selftest.tmp` schreiben, zurücklesen, löschen, dazu das
  Ergebnis des letzten Sicherns), ob der Server noch sichern kann. Ab 2
  Fehlschlägen in Folge Bark „Dashboard DEFEKT“, Erinnerung alle 24 h,
  einmal „wieder OK“; Verlaufs-Events `nas_web_failed`/`nas_web_recovered`.
  Kann der Server nichts sichern, scheitert auch das Sichern des Prüf-Laufs –
  dann greift der Außen-Wächter nach 45 min (`server/README.md`, „Bekannte
  Grenzen“). Antworten an nicht angemeldete Aufrufer nennen nie Pfade oder
  Benutzernamen; was zu tun ist, steht nur in der Bark-Meldung an den Admin
  und im Journal. Kein Bark-Versand innerhalb von `Store.Update`. Derselbe
  Key aktiviert die Meldung bei ausgelöster Login-IP-Sperre. Ohne
  `bark_key_status` in `config.toml` sind alle Meldewege inaktiv. Keine
  Geheimnisse in clientseitigem JavaScript. Der Datenordner liegt außerhalb
  von allem, was der Server ausliefert; ausgeliefert werden nur die
  eingebetteten Dateien und die Adressen der festen Tabelle
  (`web.NewRouter`), alles andere ist 404.
- **Frontend des Dashboards** (neu seit 11/2026, Spec
  `docs/superpowers/specs/2026-11-15-dashboard-redesign-design.md`). Dateien:
  `index.php` (`web.IndexHandler`: Login/Logout-Logik, dann Anmeldeseite
  bzw. App-Hülle aus `internal/web/templates/` – `login.html`/`app.html`,
  gemeinsamer Kopf `head.html`); alle Dateien der Oberfläche liegen unter
  `web/` und sind ins Programm eingebettet:
  `web/assets/vendor/htm-preact-3.1.1.umd.js`
  (Preact + Hooks + htm, feste Version, LICENSE-Dateien daneben, in
  `.gitattributes` `-text`, läuft nie außerhalb des Browsers; ihr SHA-256
  steht in `tests/dashboard/vendor.test.mjs`);
  `web/assets/app/{logic,api,passkey,store,ui,view-overview,view-recipients,view-log,view-settings,main}.js`
  als klassische Skripte mit gemeinsamem Namensraum `window.FW` – bewusst
  KEINE ES-Module (Importe trügen kein `?v=`, Import-Maps wären
  Inline-Skripte); feste Reihenfolge in `appScripts`
  (`internal/web/pages.go`), alle `defer`, jedes Tag mit `?v=` aus dem
  Inhalt (`web.AssetVersion`). `web/assets/app/theme-boot.js` setzt synchron im
  `<head>` VOR dem Stylesheet das Design aus `localStorage` (`fwAlarm.theme`),
  sonst blitzt bei „Hell“ Schwarz auf. `web/assets/app.css` ist das einzige
  Stylesheet (Tokens oben; Hell-Block und „System“-Block identisch halten).
  `logic.js` = reine Logik ohne DOM/Preact (Urteil, Hinweise, Prüfzeilen,
  Verlaufs-Texte `describeLogEntry`, Bestätigungsfragen, nicht Erreichte),
  `store.js` = zentraler Zustand, Poller und Aktionen – die Ansichten lesen nur
  daraus. Startwerte kommen als meta-Tags (`csrf`, `role`, `user`,
  `public-base`, `mute-max`; auf der Anmeldeseite `passkey`). `passkey.js`
  (`FW.passkey`, ohne Preact) dient Anmeldeseite und App: Sind Passkeys
  möglich, trägt die Anmeldeseite `meta passkey=1`, `passkey.js` und den
  versteckten Knopf „Mit Passkey anmelden“ (sonst ist sie die Seite ohne
  Passkeys); das Skript zeigt ihn nur, wo der Browser `PublicKeyCredential`
  kennt, holt die Optionen schon beim Laden (ab 240 s alt neu) und ruft
  `navigator.credentials.get()`/`create()` DIREKT im Klick (Safari will die
  Geste, ein `fetch` davor kann sie verbrauchen). Einstellungen → Konto →
  „Passkeys“ (`#/einstellungen/passkeys`, beide Rollen; Slice `passkeys`,
  KEIN Takt – geladen beim Betreten und nach jeder Änderung): Liste (beim
  Admin mit Konto, „diese Sitzung“, rot „ungültig“), Anlegen in zwei
  Schritten (Name und Passwort → „Weiter“, dann „Passkey anlegen“ im Klick),
  Löschen über das Sheet (beim Passkey der eigenen Sitzung: „Du wirst dabei
  abgemeldet.“); ohne WebAuthn im Browser ein Satz statt „hinzufügen“. Das
  Passwort der Anlage geht nur an den Server. Home-Bildschirm-App:
  `web/manifest.json` + `web/assets/icons/` (+ `apple-touch-icon.png`) + Apple-meta-Tags
  (`black-translucent`), bewusst KEIN Service Worker (das Notfall-Werkzeug
  lädt immer frisch). Die alte Oberfläche ist entfernt: `classic.php` leitet
  nur noch mit 302 auf `index.php` um (`web.ClassicHandler`; alte
  Lesezeichen; ohne Sitzung und ohne Cookie). Die Kurzbefehl-Seite
  (`internal/mutelink/templates/mute.html`) nutzt `app.css` mit dem Rahmen der
  Anmeldeseite.
  Aufbau (bewusst so, nicht „aufräumen“): vier Bereiche Übersicht/Empfänger/
  Verlauf/Einstellungen – unter 900 px Tab-Leiste unten, ab 900 px
  Seitenleiste; Adressen per Hash (`#/uebersicht`, `#/empfaenger/3`,
  `#/verlauf?filter=alarm`, `#/einstellungen/meldungen/box_offline` …), damit
  Zurück und Neuladen gehen. Die Status-Karte der Übersicht zeigt das Urteil
  (`verdict()`), Rangfolge: `auth` (abgemeldet) > `nas` (NAS nicht
  erreichbar/Störung/Status veraltet/beschäftigt – orange, ROT, wenn der
  letzte bekannte Stand „Box offline“ war) > `loading` (noch kein Status) >
  `offline` > `alarm` (läuft, rot pulsierend) > `stuck` (Kontakt klemmt) >
  `standing` („Alarm ausgelöst“: Zustellung durch, Kontakt noch geschlossen –
  rot, ruhig, nie grün) > `demo` > `hints` („Bereit – N Hinweise“, Farbe =
  schlimmster Hinweis) > `ok`. Hinweise (`collectHints()`, abschließend): rot
  = letzte Zustellung der Box unvollständig, Empfängerliste beschädigt;
  orange = Offline- bzw. Außen-Wächter mit Problem, WLAN getrennt oder
  ≤ −80 dBm, Heartbeat gescheitert, Neustart durch Watchdog/Absturz/Brownout
  (nur am ersten Tag), wenig Speicher, Box hat die Liste seit > 60 s nicht
  übernommen, ALLE stumm, `device_hint`, Rückschaltung überfällig. KEIN
  Hinweis: einzelne (auch dauerhaft) Stumme und ein Alarm der letzten Stunde –
  beides steht in der Prüfliste. Bei NAS-Störung keine Hinweise aus alten
  Daten. Farb-Regel überall: rot = offline/kaputt/nicht zugestellt, orange =
  unregelmäßig, grau = gerade unbekannt (veraltete Werte sehen nie normal
  aus); Farbe nie allein (Symbol ✓/!/✕ und Text). Die Gruppe „Auslösen“
  (Alarm an alle, Entwarnung, Test, im Demo-Modus Demo-Alarm über die Box)
  steht normal unter der Prüfliste und rückt bei ROTEM Urteil direkt unter die
  Status-Karte – der Alarm-Knopf muss bei „Box offline“ auch auf kleinen
  iPhones ohne Scrollen sichtbar sein (unter 360 px rückt die Übersicht bei
  rotem Urteil enger zusammen, Klasse `is-raised`; `overview.mjs` verlangt
  bei 320×568 mit beiden Bändern auch mit einer breiten Ersatzschrift
  mindestens 24 px Spielraum). Die Lese-Rolle hat keine Gruppe
  „Auslösen“ (nur den Satz, einen Admin zu verständigen). Badge am Eintrag
  Übersicht und Status-Symbol im Seitentitel, solange das Urteil nicht grün
  ist; im Demo-Modus ein oranges Band auf jeder Seite. Das Ergebnis von Alarm/
  Entwarnung steht direkt unter „Auslösen“, nennt die nicht Erreichten zuerst
  (mit „Anrufen“, wenn eine Telefonnummer hinterlegt ist) und bietet die
  Nachsendung nur an sie an. Rückmeldungen stehen bei der auslösenden Aktion
  (`ui.Msg`: Farbe UND Zeichen ✓/✕/!, Erfolg verschwindet von selbst, Fehler
  bleiben). Sichtbare Texte sagen „die Box“ statt „ESP32“.
  Sicherheitsregeln im Frontend (nicht abschwächen): Bestätigungen nur über
  `store.openConfirm()`/`confirmAlarm()`/`confirmResend()` – Frage und
  `expect_demo` aus EINER Momentaufnahme, Frist 10–25 s je nach Länge der
  Frage (gegen die Uhrzeit gerechnet; nach Ablauf löst Bestätigen nichts
  aus), geschlossen bei verstecktem Tab und bei Moduswechsel, Schließen und
  Auslösen nur für genau ihre id. Schließt sich eine Halten-Bestätigung ohne
  Bestätigung (Frist, versteckter Tab), steht bei „Auslösen“ über dem
  Ergebnis der Hinweis „Bestätigung abgelaufen – NICHTS gesendet.“
  (`state.confirmNote`; das bisherige Ergebnis bleibt unverändert, gelöscht
  wird er mit der nächsten Aktion); die Restzeit gehört zur Beschreibung für
  Screenreader, 5 s vor Ablauf kommt eine Ansage. Alles, was einen Alarm sendet (Alarm an
  alle, Entwarnung, Demo-Alarm über die Box, Nachsendung), braucht „Gedrückt
  halten zum Senden“ (1,5 s, `ui.HoldButton`); andere Aktionen mit Folgen ein
  Sheet mit rotem Bestätigen-Knopf, Fokus startet auf „Abbrechen“. Nach einer
  unklaren Antwort gibt es KEINE Nachsendung (auch nicht über den Hinweis
  nach einem Moduswechsel). Die nicht Erreichten merkt sich der Store in
  `localStorage` (`fwAlarm.lastUnreached`, max. 12 h – iOS verwirft
  `sessionStorage` mit der Home-Bildschirm-App; Alter nach der Uhr des
  Geräts, Feld `saved`; mehr als 5 min in der Zukunft = verworfen); angezeigt wird
  `unreached.entries` (zusammengeführt), nie nur das frische `failed`. Die
  Nachsendung geht nur an ids, die in der geladenen Liste noch stehen; nach
  einer Antwort ohne Versand und abgemeldet wird sie nicht angeboten.
  Abmelden von Hand löscht beides vom Gerät (`store.forgetDevice()`: die
  Namen und den Merker „Versand ohne Ergebnis“ – sonst läse sie der Nächste
  an diesem Browser); während ein Versand läuft, lehnt `ui.logout()` das
  Abmelden mit Begründung ab; läuft die Sitzung nur ab (401), bleiben sie bewusst
  stehen. Design und Browser-Hinweis bleiben immer.
  Scheitert ein Speichern, erhöht der Store `state.rev[slice]` – Bedienelemente
  mit eigenem Zustand sind darauf geschlüsselt und springen zurück.
  Alarm an alle, Entwarnung und die Nachsendung sperrt NUR `alarmInFlight`
  (andere laufende Aktionen sperren sie nicht); „Demo-Alarm über die Box“
  hängt zusätzlich am Zähler laufender Aktionen (`busyCount`), weil er sich
  die Befehlsschlange der Box mit TEST teilt. Der Halten-Knopf nennt die
  Aktion („Halten: Alarm senden“, „… Entwarnung senden“, „… Demo-Alarm
  senden“, „… erneut senden“; 19 px fett, Beschreibung „Zum Senden gedrückt
  halten“). Beim Öffnen einer Alarm-Frage holt der Store die Empfängerliste
  neu (die offene Frage bleibt ihre Momentaufnahme); bei beschädigter Liste
  nennt sie die Not-Liste aus der Server-Konfiguration.
  **Versand ohne Ergebnis**: `sendNasAlarm()` setzt beim Start den Merker
  `fwAlarm.sendPending` (localStorage, max. 12 h), löscht ihn bei jedem
  eindeutigen Ergebnis (Antwort mit Ergebnis, sicher NICHT gesendet) und bei
  „Ausblenden“ – nach „Antwort unklar“ bleibt er stehen. Steht er beim
  Laden noch da (unklar, oder iOS hat die Seite während des Versands
  verworfen), zeigt die Übersicht „Letzter Versand ohne Ergebnis … – erst
  Verlauf prüfen“ OHNE Nachsende-Angebot. „Im Verlauf prüfen“
  (`store.verifyInLog()`) öffnet „Alarme“ ohne Suche und lädt IMMER frisch
  (kein gemerkter Stand, der wie „nichts gesendet“ aussähe); eine Adresse
  mit `?filter=` leert die Suche ebenfalls. „Ausblenden“ fragt nach,
  solange nicht Erreichte gemerkt sind (`store.dismissResult()`).
  **Unsicherer Stand sieht nie frisch aus**: Solange keine frische
  NAS-Antwort da ist (Status-Fehler oder 15 s ohne Antwort) bzw. nach der
  Abmeldung mit stehen gebliebenem Alarm-Ergebnis, steht auf JEDER Seite das
  Band `logic.unsureBand()` („Keine Verbindung zum Server – angezeigte Werte
  können veraltet sein (Stand HH:MM:SS)“, rot mit „letzter bekannter Stand
  …: Box OFFLINE“) über dem Demo-Band; auf der Übersicht ersetzt es die
  Problemzeile der Status-Karte. Dann sind auch alle Prüfzeilen grau; ein
  gescheiterter Abruf von „Letzter Alarm“ macht die Zeile grau mit
  „(nicht aktualisiert)“, ebenso ein gescheiterter Abruf der Empfängerliste
  (`keysFailed`: Prüfzeile grau, graue Pillen, die Alarm-Frage nennt die
  Liste „evtl. veraltet“), „Letzte Ereignisse“ und Meldungen/Einstellungen
  („Nicht aktualisiert – angezeigt ist der letzte bekannte Stand“); eine
  abgerissene Verbindung nach einem POST gilt wie die Zeitüberschreitung
  als unklar, eine 403 ohne JSON (z.B. von Cloudflare) ist ein HTTP-Fehler,
  kein CSRF-Fehler; ein gescheiterter Verlauf-Abruf zeigt über den
  gemerkten Einträgen „Verlauf konnte nicht aktualisiert werden – Stand von
  HH:MM“. Der Wechsel in den Verlauf lädt sofort (auch am PC). `pageshow`/
  `focus` bei sichtbarer Seite starten angehaltene Abfragen wieder (der
  Sekundentakt für „veraltet“ hängt daran). Abgemeldet mit Ergebnis:
  „Neu anmelden“ in Status- und Ergebnis-Karte (erst nach dem Versand).
  **Nie ohne Ausweg**: `#app` enthält in `internal/web/templates/app.html` eine statische
  Ersatzanzeige („wird geladen…“, nach 2 s „Neu laden“), die `main.js` erst
  vor dem ersten Zeichnen leert; fehlt
  ein Baustein (Preact, Store, UI, Übersicht), zeigt `main.js` statt der App
  eine Meldung mit demselben Link (ohne Preact gebaut). Fehlergrenzen
  (`ui.Boundary`/`ui.Fallback`, immer mit „Neu laden“): um die ganze App,
  um jede Ansicht, um jedes Band, Tab-Leiste und Seitenleiste und auf der
  Übersicht um jeden Teil – stürzt z.B. die Prüfliste ab, bleibt „Auslösen“
  bedienbar; eine abgestürzte Bestätigung ersetzt `ui.ConfirmFallback` in
  der Sheet-Ebene (Schließen, Neu laden – löst nichts aus).
  „Automatisch wieder laut nach“ fragt beim
  Verkürzen nach, wenn dadurch Stumme sofort laut würden
  (`logic.muteShortenImpact()`, Regel wie `model.MuteIsStale`).
  Eine überfällige, nicht gespeicherte
  Rückschaltung (`mute_overdue`) erscheint orange als „Evtl. stumm“, nie als
  grünes „Laut“. Live-Aktualisierungen ändern keine offene Bestätigung, kein
  offenes Sheet, keinen gezogenen Regler und keine Eingabe.
  Abfragen (`store.js`): Status 5 s, Empfänger 30 s, Verlauf 30 s, Alarm-Info
  60 s, Meldungen/Einstellungen 60 s (Verlauf nur auf seiner Seite und der
  PC-Übersicht mit „Letzte Ereignisse“, Meldungen/Einstellungen nur auf ihrer
  Seite); Poller mit „läuft noch“-Schutz; ohne erfolgreiche
  Antwort seit 15 s gilt der Stand als veraltet (Urteil `nas`). Tab versteckt:
  alle Abfragen aus, jede offene Bestätigung zu; bei Rückkehr sofort
  aktualisieren. Ausnahme „Hinweis im Browser bei Störung“ (pro Gerät, nur wo
  der Browser Benachrichtigungen kann): Dann läuft bei verstecktem Tab nur die
  Status-Abfrage alle 60 s weiter und meldet Übergänge (Box offline, Alarm
  läuft/ausgelöst, NAS nicht erreichbar ab dem 3. Fehlschlag in Folge,
  Zustellung unvollständig, einmal „wieder in Ordnung“). HTTP 401 →
  „Abgemeldet“ und Neuladen zur Anmeldung – außer während ein Alarm-Versand
  läuft (dann bleibt das Ergebnis lesbar; nur der Sekundentakt läuft weiter,
  `pageshow`/`focus` starten ihn wieder, alle Auslöse-Knöpfe sind gesperrt).
  CSRF-Token aus jeder
  Status-Antwort (auch ins Abmelde-Formular); nach einem CSRF-Fehler kein
  automatischer Neuversuch. Design (Dunkel/Hell/System) und Browser-Hinweis
  pro Gerät in `localStorage`, jeder Zugriff in try/catch.
  Tests: `node --test "tests/dashboard/*.test.mjs"` (Logik, Anfragen, Store,
  `passkey.js` mit Attrappen, Kontrast, ortsneutrale Texte samt der Texte
  der Go-Quellen – die Ordner-Form `node --test tests/dashboard/` scheitert unter Node 24);
  Ende-zu-Ende: `node tests/dashboard/e2e/run.mjs <name>` startet das
  Dashboard über denselben Prüfstand wie die Server-Tests
  (`tests/backend/harness.mjs`, braucht `FW_GO_BIN` = absoluter Pfad des
  gebauten `bin/fw-alarm`; leerer Datenordner pro Lauf, README in `tests/dashboard/e2e/`; Szenarien in
  `tests/dashboard/e2e/scenarios/`, Headless Chrome über CDP – `passkey`
  mit dem virtuellen Authenticator von Chrome; von Hand:
  `FW_GO_BIN=… node tests/backend/serve.mjs`). Neue Farbklassen gehören in `pairs()` von
  `tests/dashboard/contrast.test.mjs` (WCAG AA in beiden Designs).
- `REMOTE_HTTP_TIMEOUT_MS` nicht wieder unter ~4 s drücken: Der TLS-Handshake
  ESP32↔Synology braucht typischerweise 1–3 s; zu knappe Timeouts führen zu
  Dauer-Backoff und einem flappenden ONLINE/OFFLINE-Status.

## Konventionen

- Kommentare und Nutzertexte auf **Deutsch mit echten Umlauten (ä/ö/ü/ß)**, UTF-8 –
  auch in Git-Commit-Nachrichten. **Ausnahme:** Strings, die als `title`/`body` an
  Bark gehen (`ALARM_TITLE`, `ALARM_BODY`, die `sendStatus()`-Texte), müssen **ASCII
  (ae/ue/oe)** sein, weil die Bark-Notification keine Umlaute korrekt darstellt.
- Editierbare Werte in den Config-Dateien klar oben markiert lassen
  (`>>> HIER STEHEN ALLE WERTE … <<<`).
- Secrets niemals in `config.example.h` oder die `.ino` schreiben.
