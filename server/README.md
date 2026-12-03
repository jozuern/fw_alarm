# Server des Dashboards (Oracle-VM)

Seit 11/2026 läuft das Dashboard (`nas_dashboard/`, PHP) nicht mehr auf dem
Synology-NAS, sondern auf einer kostenlosen Oracle-VM und ist unter
**`https://alarm.tunero.dev/`** erreichbar. Dieser Ordner enthält alles, um
die VM einzurichten, einen Stand einzuspielen und den Aufbau zu prüfen.

**Seit dem 03.12.2026 bedient EIN Go-Programm `fw-alarm` das Dashboard**
(Betrieb, Einspielen, Sicherung: letzter Teil [„Go-Fassung“](#go-fassung),
Skripte unter `server/go/`). Alles bis „Sicherung und Rückweg“ beschreibt die
PHP-Fassung: Nginx und PHP-FPM sind abgeschaltet und maskiert, bleiben aber
bis zum Aufräumen (Aufgabe 37 des Plans) installiert – nur für den Rückweg
und als Nachschlagewerk; `server/deploy.sh` und `server/backup.sh`
verweigern sich, solange `fw-alarm` läuft.

```
Box (ESP32) ──► NAS-Brücke (bis zum Flashen) ──┐
Kurzbefehl-Links (alte Adresse) ──► NAS-Brücke ─┤
Browser, neue Links ────────────────────────────┴─► Cloudflare ══Tunnel══► VM
                                                      fw-alarm 127.0.0.1:8080 (Benutzer fwalarm)
NAS (DSM-Aufgabe fw-alarm-watch) ──► prüft den Server alle 5 min von außen
```

- Die VM hat **keinen offenen Port** außer SSH. Der einzige Weg zum
  Dashboard ist der Cloudflare Tunnel (`cloudflared` baut ihn von innen auf).
- Das NAS reicht die Aufrufe der Box und alte Kurzbefehl-Links weiter
  (`nas_bridge/README.md`) und überwacht den Server von außen
  (`cloud_watcher/README.md`).
- Bark-Alarme der Box laufen wie immer direkt zu Bark – unabhängig vom
  Server.

## Die VM

| | |
|---|---|
| Anbieter | Oracle Cloud, Always Free, Region Frankfurt, Instanz `fw-alarm-watch` |
| Größe | VM.Standard.A1.Flex, 1 OCPU, **1 GB** Speicher + 1 GB Auslagerungsdatei |
| System | Ubuntu 24.04 (aarch64), Zeitzone Europe/Berlin, Sicherheits-Updates automatisch (Neustart bei Bedarf 04:30) |
| Zugang | `ssh -i ~/.ssh/oci_fw_alarm ubuntu@<öffentliche IP>` – die IP steht in der Oracle-Konsole (sie kann sich ändern) |

**Warum nur 1 GB:** Oracle stoppt Always-Free-VMs, die es für unbenutzt hält
(über 7 Tage CPU, Netz **und** Speicher unter 20 %). Mit 2 GB lag die
Speicherauslastung bei ca. 21 %, mit 1 GB und PHP bei ca. 40 %, mit der
Go-Fassung (03.12.2026, Nginx/PHP-FPM aus) bei ca. 37 %. Die
Auslagerungsdatei fängt Spitzen ab. Nicht auf „Pay As You Go“ umstellen –
das Konto bleibt kostenlos, solange es ein Free-Tier-Konto ist. Fällt die VM
trotzdem aus, meldet das der Außen-Wächter auf dem NAS; in der Konsole
unter Compute → Instances lässt sie sich wieder starten.

## Wo was liegt

| Pfad | Inhalt | Besitzer / Rechte |
|---|---|---|
| `/srv/fw-alarm/app` | Webroot = `nas_dashboard/` ohne `SETUP.md`, `config.example.php`, `data/`, `webassets.go` | root, lesbar |
| `/srv/fw-alarm/app/config.php` | Konfiguration mit Geheimnissen – liegt **nur hier**, wird beim Einspielen nie angefasst | root:fwalarm 0640 |
| `/srv/fw-alarm/data` | Laufzeitdaten (Empfängerliste, Verlauf, Zustände) | fwalarm 0750 |
| `/srv/fw-alarm/sessions` | PHP-Sitzungen (eigener Ordner, sonst endete das 12-h-Login nach 24 min) | fwalarm 0700 |
| `/srv/fw-alarm/deployed-rev` | welcher Git-Stand eingespielt ist und wann | root |
| `/var/log/fw-alarm/php.log` | PHP-Fehlerlog (8 Wochen) | fwalarm |
| `/var/log/nginx/fw-alarm.access.log` | Zugriffe: Zeit, Methode, **Pfad ohne Query**, Status, Dauer, `bridge=1` für Aufrufe über die NAS-Brücke | 14 Tage |
| `/etc/cloudflared/` | `config.yml` und die Zugangsdatei des Tunnels (`<UUID>.json`, root 0600) | root |

Dienste: `nginx`, `php8.3-fpm` (Pool `fw-alarm`, Benutzer `fwalarm`),
`cloudflared`, `fw-alarm-cron.timer` (Wächter `cron/check_offline.php` alle
15 min).

`config.php` enthält gegenüber der Vorlage diese Werte für den Betrieb
hinter dem Tunnel:

```php
'data_dir' => '/srv/fw-alarm/data',
'public_base_url' => 'https://alarm.tunero.dev/',
'health_check_url' => 'http://127.0.0.1:8080/api/health.php',
'trusted_proxies' => ['127.0.0.1', '::1'],
'proxy_client_ip_header' => 'CF-Connecting-IP',
```

Ohne die letzten beiden zählte die Login-Bremse alle Besucher als eine
Adresse, und das Sitzungs-Cookie ginge ohne `Secure` raus.

## Einrichten (einmalig, wiederholbar)

```bash
ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP> 'rm -rf ~/fw-server'
scp -i ~/.ssh/oci_fw_alarm -r server ubuntu@<IP>:fw-server
ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP> 'sudo bash ~/fw-server/setup.sh'
```

Immer in den **eigenen Home-Ordner** kopieren, nie nach `/tmp`: Was root
ausführt (oder was Geheimnisse enthält, z. B. eine `config.php` auf dem Weg
an ihren Platz), darf nicht dort liegen, wo ein anderer Benutzer der VM
Dateien unterschieben oder mitlesen kann. `setup.sh` verweigert den Start aus
`/tmp`.

`setup.sh` installiert die Pakete, legt Benutzer, Ordner und die
Auslagerungsdatei an, richtet Nginx, den PHP-FPM-Pool, den Wächter-Timer
und logrotate ein und prüft am Ende, dass Nginx nur auf `127.0.0.1:8080`
hört und SSH keine Passwort-Anmeldung erlaubt. Ein zweiter Lauf ändert
nichts (er startet nur PHP-FPM neu). Es fasst weder `config.php` noch Daten
an und schaltet den Wächter-Timer weder ein noch aus
(`sudo systemctl enable --now fw-alarm-cron.timer`).

### Tunnel

```bash
cloudflared tunnel login          # gibt eine Adresse aus: im Browser öffnen, Zone tunero.dev freigeben
cloudflared tunnel create fw-alarm
cloudflared tunnel route dns fw-alarm alarm.tunero.dev
# /etc/cloudflared/config.yml aus cloudflared/config.yml.example (UUID eintragen),
# ~/.cloudflared/<UUID>.json nach /etc/cloudflared/ (root, 0600)
sudo cloudflared service install
rm ~/.cloudflared/cert.pem        # wird nur für create/route gebraucht
```

Die Anmeldedatei `cert.pem` liegt bewusst nicht mehr auf der VM. Für eine
Änderung am Tunnel (neuer Name, weitere Adresse) einfach erneut
`cloudflared tunnel login` ausführen und sie danach wieder löschen.
`cloudflared` aktualisiert sich nicht selbst (per Paket installiert):
`sudo apt-get update && sudo apt-get install --only-upgrade cloudflared &&
sudo systemctl restart cloudflared` – alle paar Monate, Cloudflare
unterstützt Versionen etwa ein Jahr.

### Cloudflare (Zone tunero.dev) – muss so bleiben

- **Bot Fight Mode aus** (lässt sich im Free-Plan nicht pro Adresse
  ausnehmen und blockte sonst Box, NAS und Kurzbefehle).
- SSL/TLS → Edge Certificates: Mindestversion **TLS 1.2** (die Box kann nur
  1.2), „Always Use HTTPS“ an.
- Rules → Configuration Rule „alarm.tunero.dev - keine Browser-Pruefungen“
  (`http.host eq "alarm.tunero.dev"`): Browser Integrity Check aus, Email
  Obfuscation aus, Rocket Loader aus, I'm Under Attack aus, RUM aus.
- Caching → Cache Rule „alarm.tunero.dev - Cache umgehen“: Bypass cache.
- DNS: `alarm` ist ein CNAME auf den Tunnel (proxied). Die übrigen Einträge
  (Hauptadresse = GitHub Pages, Mail) gehören nicht dazu.

HSTS setzt die App selbst. Cloudflare beendet TLS und sieht damit
Maschinen-Token, Bark-Keys und Stumm-Tokens im Klartext (bewusst in Kauf
genommen).

## Einspielen (Deploy)

Vom PC, im Repo (Git Bash):

```bash
git push origin main
bash server/deploy.sh HEAD
bash server/check.sh public https://alarm.tunero.dev
```

Die Adresse der VM steht bewusst nicht im (öffentlichen) Repo. `deploy.sh`
liest sie aus `FW_DEPLOY_HOST` oder aus der lokalen, nicht versionierten Datei
`server/deploy.local`:

```
FW_DEPLOY_HOST=ubuntu@<IP der VM>
```

`deploy.sh` spielt genau den genannten Git-Stand von `nas_dashboard/` ein
(nur was auf `origin/main` liegt), lädt PHP-FPM neu und vergleicht danach
die Prüfsumme **jeder** Datei auf dem Server mit Git:
`deployed <sha>: N files, 0 mismatches`. Ein laufender „Alarm an alle“
darf beim Neuladen ausreden (bis 40 s). Zurück auf einen älteren Stand:
`bash server/deploy.sh <älterer-commit>`.

Bevor sich auf dem Server etwas ändert, holt `deploy.sh` eine **Sicherung**
von Daten und `config.php` auf diesen PC (`server/backup.sh`, siehe
„Sicherung und Rückweg“). Scheitert sie, wird trotzdem eingespielt – der
Lauf endet dann mit einer Warnung und Rückgabe 3; danach
`bash server/backup.sh` von Hand wiederholen.

Ist auf der VM schon die Go-Fassung eingeschaltet oder läuft sie
(`fw-alarm.service`), verweigern sich `deploy.sh` und `backup.sh` – sie
spielten in einen toten Webroot ein bzw. sicherten eingefrorene Daten. Dann
gelten die Skripte unter `server/go/` (Teil „Go-Fassung“ unten).

`check.sh` prüft, ohne etwas auszulösen: Anmeldeseite, Sicherheits-Kopfzeilen,
gesperrte Pfade (`config.php`, `lib/`, `cron/`, `data/`), Dateitypen, die
Antwort auf einen Aufruf wie von der Box (TLS 1.2, kein `Accept`) und auf
einen Kurzbefehl ohne `Accept` – beides muss die App selbst beantworten,
nicht Cloudflare. Auf der VM zusätzlich Selbsttest und Sitzungsordner:
`sudo bash ~/fw-server/check.sh local`.

## Betrieb

```bash
cat /srv/fw-alarm/deployed-rev                              # was läuft?
systemctl status nginx php8.3-fpm cloudflared fw-alarm-cron.timer
journalctl -u fw-alarm-cron.service -n 20                   # letzte Läufe des Wächters
journalctl -u cloudflared -n 50                             # Tunnel
sudo tail -f /var/log/nginx/fw-alarm.access.log             # Zugriffe (bridge=1 = über das NAS)
sudo tail -n 50 /var/log/fw-alarm/php.log                   # PHP-Fehler
sudo -u fwalarm php /srv/fw-alarm/app/cron/check_offline.php   # Wächter von Hand
```

| Meldung / Anzeige | Wo nachsehen |
|---|---|
| Bark „Alarm-Server NICHT ERREICHBAR“ (vom NAS) | Oracle-Konsole: läuft die Instanz? Dann `systemctl status cloudflared nginx php8.3-fpm` |
| Bark „Dashboard DEFEKT“ | Die Meldung nennt den Schritt: Datenordner → `sudo chown -R fwalarm: /srv/fw-alarm/data`; Webserver → `systemctl status nginx php8.3-fpm`. Danach `sudo bash ~/fw-server/check.sh local` |
| Bark „Aussen-Waechter meldet sich nicht“ | NAS zu Hause: Strom/Internet, DSM → Aufgabenplaner → `fw-alarm-watch` |
| Bark „Alarm-Server-Waechter laeuft nicht“ (vom NAS) | `systemctl status fw-alarm-cron.timer`, `journalctl -u fw-alarm-cron.service` – oder der Datenordner ist für `fwalarm` nicht beschreibbar (siehe unten) |
| Bark „Alarm-Box OFFLINE“ | Bis zum Flashen meldet sich die Box über das NAS zu Hause. Die Meldung sagt, ob vermutlich das NAS die Ursache ist (dann schweigt auch der Außen-Wächter). Kommt der tägliche Heartbeat der Box noch, läuft sie und alarmiert weiter. |
| Dashboard: „Offline-Wächter (Server)“ läuft nicht | `systemctl status fw-alarm-cron.timer`, `journalctl -u fw-alarm-cron.service` |
| Box im Dashboard offline, Heartbeat kommt aber | bis zum Flashen: läuft die Brücke auf dem NAS? (`nas_bridge/README.md`) |

### Bekannte Grenzen

- **Der Wächter läuft als `fwalarm`, nicht als root.** Kann `fwalarm` den
  Datenordner nicht beschreiben (falscher Besitzer nach einer Wiederherstellung,
  Platte voll), scheitert auch der Wächter selbst an seiner Sperrdatei – dann
  kommt weder „Dashboard DEFEKT“ noch „Box OFFLINE“. Auffangnetz: Der
  Außen-Wächter auf dem NAS meldet nach 45 min „Alarm-Server-Waechter laeuft
  nicht“. Nach jedem Eingriff in `/srv/fw-alarm/data` deshalb
  `sudo bash ~/fw-server/check.sh local` laufen lassen (Fall `health`).
- **Geheim-Tokens in Protokollen:** Ist Nginx oder PHP-FPM gerade nicht
  erreichbar, schreibt `cloudflared` die ganze Adresse eines Aufrufs ins
  Journal und Nginx ins Fehlerprotokoll – bei einem Kurzbefehl-Link samt
  Token. Beide sind nur für root und die Gruppe `adm` lesbar; das
  Zugriffsprotokoll enthält nie eine Query.
- **`setup.sh` startet PHP-FPM neu** – nicht während eines laufenden „Alarm an
  alle“ ausführen (`deploy.sh` lädt dagegen schonend neu).

## Sicherheit

- **Konten:** Wer das Cloudflare-Konto hat, sieht jedes Passwort und Token auf
  dem Weg zum Dashboard und bestimmt, wohin `alarm.tunero.dev` zeigt – dort,
  bei Oracle und bei GitHub zweistufige Anmeldung benutzen.
- **SSH-Schlüssel:** `~/.ssh/oci_fw_alarm` ist root auf der VM
  (`ubuntu` hat sudo ohne Passwort). Mit Passphrase schützen
  (`ssh-keygen -p -f ~/.ssh/oci_fw_alarm`).
- **Öffentliches Repo:** keine echten Adressen (NAS, VM) in versionierten
  Dateien – Platzhalter verwenden.
- Von außen ist auf der VM nur SSH erreichbar (nur mit Schlüssel);
  `setup.sh` prüft das bei jedem Lauf.

## Sicherung und Rückweg

Die Empfängerliste (Bark-Keys und die Kurzbefehl-Tokens der Kollegen), der
Verlauf, die Einstellungen und `config.php` liegen nur auf der VM. Geht sie
verloren, braucht ohne Sicherung jeder Kollege neue Kurzbefehl-Links. Die Box
alarmiert in jedem Fall weiter (sie hat ihre Liste selbst gespeichert).

### Kopie auf dem PC

```bash
bash server/backup.sh
```

holt `/srv/fw-alarm/data` und `config.php` als ein Archiv nach
`~/fw-alarm-backups` (`fw-alarm-<Zeit in UTC>.tgz`; die letzten 30 bleiben,
`FW_BACKUP_KEEP`). `deploy.sh` macht das vor jedem Einspielen von selbst;
nach einer Änderung an den Empfängern lohnt ein Aufruf von Hand. Ein Archiv
wird erst nach einer Prüfung abgelegt (lesbar, Empfängerliste und
`config.php` enthalten) – scheitert sie, bleibt nichts liegen und keine
ältere Sicherung wird gelöscht.

Das Archiv enthält **Geheimnisse** (alle Bark-Keys, Tokens, Passwort-Hashes):
Es liegt im eigenen Benutzerordner, nie im Repo (das Skript bricht dann ab)
und in keinem Ordner, der in eine Cloud abgeglichen wird.

### Wöchentliche Sicherung des Boot-Volumes (Oracle)

In der Oracle-Konsole (Storage → Block Storage → Backup Policies) gibt es die
Richtlinie `fw-alarm-weekly`: jeden Montag 00:00 UTC eine inkrementelle
Sicherung, Aufbewahrung 15 Tage. Sie ist dem Boot-Volume
`fw-alarm-watch (Boot Volume)` zugewiesen; die Sicherungen stehen unter
„Boot Volume Backups“. Dort liegt auch die manuelle Sicherung von vor dem
Umzug (`pre-move-2026-11`).

Always Free erlaubt insgesamt **5** Volume-Sicherungen. Mit 15 Tagen liegen
höchstens 3 automatische dort, dazu die manuelle. Die Aufbewahrung deshalb
nicht verlängern und keine weiteren manuellen Sicherungen ansammeln – über
der Grenze scheitern die automatischen, ohne dass es jemand merkt.

Aus einer Sicherung lässt sich in der Konsole ein neues Boot-Volume erzeugen
und damit eine Instanz starten. Sie bekommt eine neue öffentliche Adresse
(`server/deploy.local` anpassen); der Tunnel verbindet sich von selbst wieder.
Die Daten sind dann so alt wie die Sicherung – danach die jüngste Kopie vom
PC zurückspielen (nächster Abschnitt).

### Zurückspielen

Auf einer neuen VM zuerst „Einrichten“, Tunnel und ein `deploy.sh`. Dann:

```bash
# vom PC: Archiv in einen eigenen Ordner auf der VM (nie /tmp)
ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP> 'install -d -m 700 ~/fw-restore'
scp -i ~/.ssh/oci_fw_alarm ~/fw-alarm-backups/fw-alarm-<Zeit>.tgz ubuntu@<IP>:fw-restore/

# auf der VM
sudo systemctl stop nginx fw-alarm-cron.timer        # niemand schreibt mehr
sudo mv /srv/fw-alarm/data /srv/fw-alarm/data.alt    # den jetzigen Stand aufheben
sudo tar -xzf ~/fw-restore/fw-alarm-<Zeit>.tgz -C /srv/fw-alarm
sudo chown -R fwalarm:fwalarm /srv/fw-alarm/data && sudo chmod 750 /srv/fw-alarm/data
sudo chown root:fwalarm /srv/fw-alarm/app/config.php && sudo chmod 640 /srv/fw-alarm/app/config.php
rm -rf ~/fw-restore
sudo systemctl start nginx fw-alarm-cron.timer
sudo bash ~/fw-server/check.sh local
```

Danach im Dashboard die Empfänger ansehen: Die Stumm-Zustände sind die vom
Zeitpunkt der Sicherung. Einmal den eigenen Eintrag stumm und wieder laut
schalten – das erhöht die Version der Liste, und die Box holt sie sicher neu.
`data.alt` löschen, wenn alles stimmt.

### Rückzug auf das NAS

Ein Rückzug hieße: Brücke anhalten (`bridge_hold.php`), die Daten aus einer
Sicherung in den Datenordner des NAS kopieren, die alten Dashboard-Dateien
aus Git (`bf1a7c8`) samt einer `config.php` wieder einspielen, DSM-Aufgabe
`check_offline.php` wieder anlegen. Auf dem NAS selbst liegen seit dem
Aufräumen (11/2026) weder alte Daten noch eine `config.php`: Beides kommt aus
einer Sicherung, und in der `config.php` von dort stehen die Pfade der VM
(`data_dir`, `health_check_url`) – die müssen auf das NAS umgestellt werden.

## Go-Fassung

Ab dem Umschalten bedient **ein Programm** das Dashboard: `fw-alarm serve`
als Dienst `fw-alarm.service` auf `127.0.0.1:8080` – an der Stelle von Nginx
und PHP-FPM. Den Wächter (bisher `fw-alarm-cron.timer`) erledigt es selbst
alle 15 min. Von außen ändert sich nichts: gleiche Adressen, gleiche
Antworten an die Box, die Brücke und die Kurzbefehle. Der Tunnel bleibt, wie
er ist.

```
Cloudflare ══Tunnel══► VM: fw-alarm 127.0.0.1:8080 (Benutzer fwalarm)
                           Zustand /var/lib/fw-alarm, Konfiguration /etc/fw-alarm/config.toml
```

Die Skripte liegen unter `server/go/` und kommen in den **eigenen**
Home-Ordner der VM (nie nach `/tmp`):

```bash
ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP> 'rm -rf ~/fw-server-go'
scp -i ~/.ssh/oci_fw_alarm -r server/go ubuntu@<IP>:fw-server-go
```

### Dienste und Pfade

| Pfad | Inhalt | Besitzer / Rechte |
|---|---|---|
| `/usr/local/bin/fw-alarm` | das Programm (`fw-alarm version` = Git-Stand) | root 0755 |
| `/usr/local/bin/fw-alarm.prev` | das vorige Programm (vom letzten Einspielen) | root 0755 |
| `/usr/local/lib/fw-alarm/deployed-rev` | eingespielter Stand und Zeitpunkt | root |
| `/etc/fw-alarm/config.toml` | Konfiguration mit Geheimnissen (Passwort-Hashes, Token-Hashes, Bark-Keys) | root:fwalarm 0640 |
| `/etc/fw-alarm/ballast` | nur da, wenn der Speicher-Ballast laufen soll (Oracles 20-%-Regel) | root |
| `/var/lib/fw-alarm/` | `state.json` (Empfänger, Demo, Einstellungen, Befehle) und `state.prev.json` (Vorfassung), `runtime.json`, `sessions.json`, `history.jsonl` (Verlauf), `recipients.rescue.json` (Not-Kopie der Liste), `config.last-good.toml` | fwalarm 0700 |
| `/run/fw-alarm/control.sock` | Steuer-Zugang (`health`, `check`, `flush`, `reload`, `stop`) | fwalarm 0600 |
| `journalctl -u fw-alarm` | Journal und Zugriffsprotokoll (Pfad ohne Query, nie ein Token) | |
| `/root/fw-cutover-*.log`, `/root/fw-rueckweg-*` | Protokolle von Umschalten und Rückweg | root 0600 |
| `/root/fw-alarm-php-sicherung/` | letzte Sicherung der PHP-Daten, beim Umschalten angelegt | root 0700 |

Dienste: `fw-alarm` (immer), `fw-alarm-ballast` (nur mit
`/etc/fw-alarm/ballast`), `cloudflared`. Nach jedem Ende von `fw-alarm` ruft
systemd `fw-alarm report-failure` (eine Bark-Meldung nach einem Absturz,
höchstens eine je 30 min) – von Hand nicht aufrufen: Als root lehnt es ab,
und ohne `SERVICE_RESULT` von systemd meldet es nichts.

Cookies des Dashboards: Über die öffentliche Adresse (HTTPS) heißen sie
`__Host-boss925_dashboard` (Sitzung) und `__Host-boss925_device`
(Geräte-Ausweis) – nur so kann keine andere Seite unter `tunero.dev` eins
unterschieben. Direkt auf der VM über http (`curl http://127.0.0.1:8080`)
heißen sie ohne `__Host-`. Beim Umschalten meldet sich deshalb jeder einmal
neu an (die PHP-Cookies hießen anders). Nginx, PHP-FPM und
`fw-alarm-cron.timer` sind nach dem Umschalten aus, Nginx und PHP-FPM
zusätzlich **maskiert** (die VM startet für Updates von selbst neu – PHP darf
danach nie wieder auf alten Daten antworten); bis zum Aufräumen bleiben sie
installiert.

```bash
systemctl status fw-alarm cloudflared
sudo -u fwalarm fw-alarm health          # Zustand, siehe unten
sudo -u fwalarm fw-alarm check           # einen Prüf-Lauf jetzt (Zeile wie beim PHP-Wächter)
journalctl -u fw-alarm -n 50             # was zuletzt geschah
sudo bash ~/fw-server-go/check.sh local  # alles prüfen (nur PASS = gut)
```

### Was `fw-alarm health` sagt

Rückgabe 0 nur, wenn der Server gesund ist. Die Zeilen:

| Zeile | Bedeutung |
|---|---|
| `running=1` | der Server antwortet (`running=0`: er läuft nicht – `systemctl status fw-alarm`) |
| `version=<sha>` | laufender Git-Stand |
| `state=normal` | `emergency` = **Notbetrieb**: Empfängerliste nicht lesbar, ein Alarm geht an die Not-Kopie bzw. die Not-Liste der Konfiguration – Sicherung zurückspielen |
| `save_ok=1` | `0`: Speichern scheitert gerade (Platz, Rechte von `/var/lib/fw-alarm`) |
| `config_ok=1` | `0`: `config.toml` ist fehlerhaft, es gilt die letzte gültige – `sudo fw-alarm check-config` |
| `alarm_mode=live` / `demo` | an wen ein Alarm vom Dashboard JETZT ginge … |
| `alarm_source=list` | … aus welcher Liste (`rescue` = Not-Kopie, `config` = Not-Liste aus `config.toml`) … |
| `alarm_targets=<n>`, je `alarm_target=<Name> <Key gekürzt>` | … und an wen genau. Steht dahinter `(Probe-Sperre: wuerde NICHT gesendet)`, hielte die Probe-Sperre ihn zurück |
| `send_guard=aus` | `aktiv bis HH:MM (n Keys)`: die Probe-Sperre gilt noch – nur diese Keys bekämen etwas |
| `hint=…` | Hinweise (Rücksprung beim Start, Not-Liste kürzer als die Liste …) – lesen, nicht zwingend ein Fehler |

### Konfiguration ändern

```bash
sudo fw-alarm edit-config        # öffnet eine Kopie (nano), prüft sie, ersetzt erst dann, lädt neu
sudo fw-alarm check-config       # nennt den Fehler einer config.toml
```

**Nie** `config.toml` direkt mit einem Editor bearbeiten: `edit-config`
prüft vorher und lässt den Server die neue Fassung sofort laden. Ist die
Datei trotzdem einmal fehlerhaft, gilt die letzte gültige weiter (Meldung
„Konfiguration fehlerhaft“). `state_dir`, `listen` und `control_socket`
gelten erst nach `sudo systemctl restart fw-alarm`. Erklärungen zu jedem
Wert stehen in der Datei selbst (Vorlage `server/go/config.example.toml`).

**Neues Passwort** für das Dashboard (Pflicht, wenn ein angemeldetes Handy
verloren ging – das meldet alle Sitzungen dieses Kontos ab):

```bash
fw-alarm hash-password           # Passwort zweimal eingeben; ausgegeben wird nur der Hash
sudo fw-alarm edit-config        # den Hash bei dashboard_password_hash (bzw. dashboard_readonly_password_hash) eintragen
```

### Einspielen, Sichern, Prüfen (vom PC)

```bash
git push origin main
bash server/go/deploy.sh HEAD
bash server/go/check.sh public https://alarm.tunero.dev
```

`deploy.sh` baut das Programm auf dem PC aus genau diesem Git-Stand, holt
vorher eine Sicherung (`server/go/backup.sh`), lässt das neue Programm
`check-config` und `check-state` gegen die echten Dateien laufen, tauscht in
einem Schritt, startet neu und fragt `fw-alarm health`. Ist der Server danach
nicht gesund, legt es das vorige Programm von selbst zurück. Letzte Zeile:
`deployed <sha>: fw-alarm sha256 <…> ok`. Zurück auf einen älteren Stand:
`bash server/go/deploy.sh <älterer-commit>`.

```bash
bash server/go/backup.sh         # Sicherung nach ~/fw-alarm-backups/fw-alarm-go-<Zeit>.tgz
```

Das Archiv enthält `/var/lib/fw-alarm` und `/etc/fw-alarm/config.toml` –
also **Geheimnisse**: nie ins Repo, in keinen Cloud-Ordner (das Skript
verweigert beides). Die letzten 30 bleiben; die Sicherungen der PHP-Fassung
(`fw-alarm-<Zeit>.tgz`) rührt es nicht an.

### Sicherung zurückspielen

Pflicht nach „Dashboard NOTBETRIEB“; sonst nur, wenn Daten verloren sind.
Was seit der Sicherung geändert wurde, fehlt danach.

```bash
# vom PC: Archiv in einen eigenen Ordner auf der VM (nie /tmp)
ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP> 'install -d -m 700 ~/fw-restore'
scp -i ~/.ssh/oci_fw_alarm ~/fw-alarm-backups/fw-alarm-go-<Zeit>.tgz ubuntu@<IP>:fw-restore/

# auf der VM
sudo systemctl stop fw-alarm
sudo install -d -m 700 ~/fw-restore/aus
sudo tar -xzf ~/fw-restore/fw-alarm-go-<Zeit>.tgz -C ~/fw-restore/aus
sudo mv /var/lib/fw-alarm /var/lib/fw-alarm.alt-$(date +%Y%m%d-%H%M)   # heutigen Stand beiseitelegen, nicht löschen
sudo mv ~/fw-restore/aus/var/lib/fw-alarm /var/lib/fw-alarm
sudo chown -R fwalarm:fwalarm /var/lib/fw-alarm && sudo chmod 700 /var/lib/fw-alarm
# nur wenn auch die Konfiguration zurück soll:
#   sudo install -o root -g fwalarm -m 0640 ~/fw-restore/aus/etc/fw-alarm/config.toml /etc/fw-alarm/config.toml
sudo -u fwalarm fw-alarm check-state --list   # Empfänger der Sicherung
sudo -u fwalarm fw-alarm state-bump           # Pflicht: Nummern +1000, offener Befehl abgebrochen
sudo rm -f /var/lib/fw-alarm/sessions.json    # Sitzungen der Sicherung weg (doppelt hält besser)
sudo systemctl start fw-alarm
sudo -u fwalarm fw-alarm health
sudo rm -rf ~/fw-restore
sudo bash ~/fw-server-go/check.sh local
```

`state-bump` ist Pflicht: Sonst vergäbe der Server Listen-Versionen,
Empfänger-ids und Befehlsnummern noch einmal, die die Box schon mit anderem
Inhalt kennt. Der nächste Start meldet „Dashboard: Stand zurueckgesetzt“ –
das ist hier erwartet. Dieser Start beendet auch alle Sitzungen (sonst
kämen mit `sessions.json` die zurück, die nach der Sicherung abgemeldet
wurden) – jeder meldet sich einmal neu an. Das Löschen von
`sessions.json` davor sichert das zusätzlich ab: Scheiterte genau bei
diesem Start das Sichern der geleerten Datei, kämen die Sitzungen der
Sicherung sonst beim nächsten Start zurück. Wurde auch `config.toml`
zurückgespielt, gilt wieder das Passwort der Sicherung: ein seitdem
geändertes Passwort danach erneut ändern. Danach im Dashboard Empfänger und
Stumm-Zustände ansehen. `/var/lib/fw-alarm.alt-*` löschen, wenn alles stimmt.

**Zurück über einen Wechsel des Dateiformats.** Hat ein neueres Programm
`state.json` auf ein neues Schema gehoben, liegt die alte Fassung als
`state.schema-<n>.json` daneben. Das ältere Programm liest das neue Schema
nicht (`deploy.sh <älterer-commit>` verweigert deshalb den Tausch). Dann:

```bash
sudo systemctl stop fw-alarm
/usr/local/bin/fw-alarm.prev version          # ist das das ältere Programm (vom letzten Einspielen)?
sudo -u fwalarm cp -p /var/lib/fw-alarm/state.json /var/lib/fw-alarm/state.json.neues-schema
sudo -u fwalarm cp -p /var/lib/fw-alarm/state.schema-<n>.json /var/lib/fw-alarm/state.json
sudo cp -p /usr/local/bin/fw-alarm.prev /usr/local/bin/fw-alarm
sudo -u fwalarm fw-alarm check-state --list
sudo -u fwalarm fw-alarm state-bump           # Pflicht, wie oben
sudo systemctl start fw-alarm
sudo -u fwalarm fw-alarm health
# vom PC, damit "eingespielter Stand" wieder stimmt (check.sh, Fall version):
bash server/go/deploy.sh <älterer-commit>
```

Was nach dem Formatwechsel geändert wurde, fehlt danach (wie bei jeder
Sicherung).

### Meldung → wo nachsehen

| Meldung (Bark an den Status-Key) | Wo nachsehen |
|---|---|
| „Dashboard DEFEKT“ (Speichern scheitert, nennt den Schritt) | `journalctl -u fw-alarm -n 50`; Platz: `df -h /var/lib`; Rechte: `ls -ld /var/lib/fw-alarm` muss `fwalarm`, 0700 sein (sonst `sudo chown -R fwalarm:fwalarm /var/lib/fw-alarm`). Danach `sudo bash ~/fw-server-go/check.sh local` |
| „Dashboard NOTBETRIEB“ | Empfängerliste nicht lesbar – Sicherung zurückspielen (oben). Bis dahin geht ein Alarm an die Not-Kopie bzw. die Not-Liste; die Box alarmiert mit ihrer eigenen Liste |
| „Dashboard: Stand zurueckgesetzt“ | Nach einem Rückfall auf `state.prev.json`, einem Zurückspielen oder einer erneuten Übernahme: Empfänger und Stumm/Laut im Dashboard prüfen. Kam sie unerwartet: `journalctl -u fw-alarm` (die kaputte Datei liegt als `state.corrupt-<Zeit>.json` daneben) |
| „Dashboard: Laufzeitdaten verworfen“ | `runtime.json` bzw. `sessions.json` war nicht lesbar (liegt als `*.corrupt-<Zeit>.json` daneben). Nur Platz und Rechte prüfen; alle melden sich neu an bzw. die Box gilt bis zu ihrem nächsten Status als nie gesehen |
| „Dashboard: Konfiguration fehlerhaft“ | `sudo fw-alarm check-config` nennt den Fehler, `sudo fw-alarm edit-config` behebt ihn |
| „Dashboard: Versand unterbrochen“ | Ein Alarm bzw. eine Entwarnung lief beim Neustart des Servers: im Dashboard unter Verlauf → Alarme prüfen und ggf. erneut senden – der Server sendet nicht von selbst nach |
| „Dashboard-Dienst abgestuerzt“ | systemd startet ihn neu. `journalctl -u fw-alarm -n 50`; `sudo -u fwalarm fw-alarm health` |
| „Alarm-Server NICHT ERREICHBAR“ (vom NAS) | Oracle-Konsole: läuft die Instanz? Dann `systemctl status fw-alarm cloudflared` |
| „Alarm-Server-Waechter laeuft nicht“ (vom NAS) | Die Prüf-Läufe stecken im Programm: `sudo -u fwalarm fw-alarm health`, `journalctl -u fw-alarm -n 100` (der Text nennt bis zum Aufräumen noch den alten Wächter) |
| „Aussen-Waechter meldet sich nicht“, „Alarm-Box OFFLINE“ | wie in der Tabelle unter „Betrieb“ oben |
| `check.sh local`: `INFO send-guard aktiv bis HH:MM` | Die Probe-Sperre vom Umschalten gilt noch – am Abend des Umschaltens erwartet, danach nicht: `sudo fw-alarm edit-config`, `send_guard_keys = []` und `send_guard_until = ""` |

### Umschalten (ein Abend, ca. 30 min, mit dem Nutzer)

**Voraussetzungen (alle Pflicht):** Probe auf der VM bestanden (Abschnitt
„Probe“ unten); GitHub für den Stand grün; kein Flashen der Box in den 3
Tagen davor oder danach; nicht zu Arbeitsbeginn oder Feierabend (dann laufen
die meisten Kurzbefehle); der Nutzer ist da. Einmal vorher, auf der VM:
`sudo bash ~/fw-server-go/setup.sh` (Units da, nichts eingeschaltet).

Die Schritte – genau in dieser Reihenfolge:

1. **PC:** `bash server/backup.sh` (Sicherung der PHP-Fassung) → ok.
   `bash server/go/deploy.sh --install-only HEAD` → letzte Zeile
   `installed <sha>: …`. Die Skripte frisch auf die VM (sonst liefe ein
   älteres `cutover.sh` aus der Probe):

   ```bash
   ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP> 'rm -rf ~/fw-server-go'
   scp -i ~/.ssh/oci_fw_alarm -r server/go ubuntu@<IP>:fw-server-go
   ```

   Auf der VM die folgenden Schritte **in `tmux`** ausführen (bricht die
   SSH-Verbindung ab, läuft alles weiter und ist wieder da):
   `tmux new -s umschalten`; nach einem Abbruch neu verbinden und
   `tmux attach -t umschalten` (fehlt `tmux`: `sudo apt-get install tmux`).
2. **VM:** `sudo bash ~/fw-server-go/cutover.sh preflight` → `Ergebnis:
   Umschalten möglich.` Es prüft: letzte Zeile des PHP-Wächters `WEB_OK`
   (ohne `STATE_WRITE_FAILED`, höchstens 60 min alt), Demo-Modus aus, kein
   Alarm läuft, kein Befehl offen, niemand „Evtl. stumm“, `bark_key_status`
   gesetzt. Die Zeile **`Offline-Schwelle: …` notieren** – so lange darf der
   Halt der Brücke nach dem Start von `fw-alarm` höchstens dauern. Steht
   irgendwo `VERBIETET`: heute nicht.
3. **VM:** `sudo bash ~/fw-server-go/cutover.sh stop-timer` (der alte
   Wächter darf nicht mitten im Umschalten laufen).
4. **NAS:** Brücke in den Halt setzen – `bridge_hold.php` anlegen
   (`nas_bridge/README.md`, „Wartung“). Ab jetzt erreicht die Box den
   Server nicht; sie alarmiert weiter selbst über Bark.
5. **VM:** `sudo bash ~/fw-server-go/cutover.sh switch` – von hier bis zu
   seiner letzten Zeile **kein Dashboard und kein Alarm von Hand** (erwartet
   3–5 min). Es hält Nginx und PHP-FPM an, schaltet sie ab und maskiert sie,
   prüft noch einmal (jetzt auf Daten, die sich nicht mehr ändern), legt eine
   letzte Sicherung der alten Daten nach
   `/root/fw-alarm-php-sicherung/fw-alarm-<Zeit>.tgz`, übernimmt die Daten
   **mit Probe-Sperre für 90 min** (der neue Server kann dann an niemanden
   außer den Status-Key des Admins senden), prüft, startet `fw-alarm` und
   fragt `fw-alarm health`. Letzte Zeilen bei Erfolg: `Umgeschaltet: …`.
   - Scheitert etwas **vor** dem Start (Rückgabe 1), laufen Nginx und
     PHP-FPM von selbst wieder: dann Brücken-Halt aufheben, Timer wieder an
     (`sudo systemctl enable --now fw-alarm-cron.timer`), heute nicht weiter.
   - Endet es mit `ACHTUNG` (Rückgabe 3): `journalctl -u fw-alarm -n 50`;
     lässt es sich nicht gleich beheben: Rückweg (unten).
   - Bricht die SSH-Verbindung ab, läuft es trotzdem zu Ende (in `tmux`
     ohnehin); die ganze Ausgabe steht in `/root/fw-cutover-switch-<Zeit>.log`.
   - Strg+C vor dem Start von `fw-alarm` (auch beim Ballast): Es stellt PHP
     wieder her und schaltet den Ballast wieder aus (wie bei einem Fehler,
     Rückgabe 1) und überhört dabei jedes weitere Strg+C – abwarten. Strg+C
     beim Einschalten von `fw-alarm`: `ACHTUNG` mit dem Stand, wie `systemctl`
     ihn meldet (eingeschaltet?/läuft? für `fw-alarm`, `nginx`, `php8.3-fpm`;
     die Probe-Sperre ist nicht geprüft), Rückgabe 3 – `health` ansehen,
     sonst Rückweg.
6. **NAS, sofort danach:** Halt aufheben (`bridge_hold.php` löschen), die
   im Halt notierten Stumm/Laut-Aufrufe nachholen (`nas_bridge/README.md`).
7. **Prüfen:** `sudo bash ~/fw-server-go/check.sh local` (VM) und
   `bash server/go/check.sh public https://alarm.tunero.dev` (PC) → nur
   `PASS` (und `INFO send-guard aktiv bis …`). Im Journal von `cloudflared`
   nachsehen, ob in der Lücke ein Aufruf von `api/mute.php` scheiterte
   (`journalctl -u cloudflared --since "-30 min" | grep mute`), und nachfassen.
8. **Nur harmlose Prüfungen** (alles unter der Probe-Sperre): Box online
   (`journalctl -u fw-alarm | grep 'POST /api/status.php'` mit `200`),
   TEST-Befehl kommt an, der eigene Kurzbefehl-Link an und aus,
   `sudo -u fwalarm fw-alarm check` zeigt eine `WEB_OK`-Zeile; alle melden
   sich neu an.
9. **Der eine echte Versand – gemeinsam:** Demo-Modus auf den Nutzer selbst,
   warten, bis das Band bestätigt, dass die Box die Demo-Liste hat. Dann
   `sudo -u fwalarm fw-alarm health` – genau `alarm_mode=demo`,
   `alarm_targets=1` und EINE `alarm_target=`-Zeile mit dem Namen des
   Nutzers OHNE `(Probe-Sperre: …)`. (Trägt sie den Vermerk, ist sein Key
   nicht der Status-Key: ihn – nur ihn – mit `sudo fw-alarm edit-config` in
   `send_guard_keys` ergänzen.) Alles andere: heute kein Versand. Dann ein
   Alarm und eine Entwarnung; beide kommen beim Nutzer an. Zurück auf LIVE;
   `health` zeigt `alarm_mode=live` und alle Empfänger MIT Vermerk.
10. **Probe-Sperre aufheben** – bewusst, als Letztes:
    `sudo fw-alarm edit-config`, `send_guard_keys = []` und
    `send_guard_until = ""`; `health` zeigt `send_guard=aus`. (Vergessen,
    endet sie 90 min nach dem Umschalten von selbst.)
11. **Nur wenn etwas nicht zu beheben ist – nur an diesem Abend:** Rückweg
    (unten).
12. **Danach (Pflicht):** die letzte Sicherung der alten Daten auf den PC
    holen (`server/backup.sh` verweigert sich nach dem Umschalten):

    ```bash
    ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP> 'sudo ls /root/fw-alarm-php-sicherung'
    ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP> 'sudo cat /root/fw-alarm-php-sicherung/fw-alarm-<Zeit>.tgz' > ~/fw-alarm-backups/fw-alarm-<Zeit>.tgz
    chmod 600 ~/fw-alarm-backups/fw-alarm-<Zeit>.tgz
    tar -tzf ~/fw-alarm-backups/fw-alarm-<Zeit>.tgz | grep -c '^data/'   # lesbar und mit Daten?
    ```

    Sie hat dasselbe Format wie die Sicherungen von `server/backup.sh`
    (zurückspielen wie unter „Zurückspielen“ der PHP-Fassung). Dann
    `CLAUDE.md` („Wo was läuft“, Deploy = `server/go/deploy.sh`) und dieses
    README nachziehen.

Ein **zweites Umschalten** (nach einem Rückweg): dieselben Schritte, in
Schritt 5 `cutover.sh switch --force` (die Go-Daten vom ersten Versuch
werden Vorfassung, die Nummern springen um 1000).

### Rückweg – nur am Abend des Umschaltens

Danach wird nach vorn repariert: Je länger Go läuft, desto mehr fehlt in den
alten Daten, und desto mehr Geister-Meldungen brächte der Rückweg (das
Skript verweigert sich 12 h nach dem Umschalten; `--force` nur in echter
Not).

```bash
tmux new -s rueckweg             # nach einem Verbindungsabbruch: tmux attach -t rueckweg
sudo bash ~/fw-server-go/rollback.sh
```

Vom Anhalten von `fw-alarm` bis PHP läuft überhört es Strg+C (sonst liefe
danach keine Fassung). Es hebt die Empfängerliste der Go-Fassung auf
(`/root/fw-rueckweg-liste-<Zeit>.txt`, auch auf dem Bildschirm), schaltet
`fw-alarm` (und den Ballast) ab, wartet, bis Port 8080 frei ist, gibt Nginx
und PHP-FPM frei und startet sie. Dann wartet es **bis zu 5 min** auf einen
Status-Push der Box und einen Aufruf des Außen-Wächters im
Zugriffsprotokoll von Nginx – **erst dann** schaltet es den alten
Wächter-Timer wieder ein (sein erster Lauf meldete sonst aus alten
Zeitstempeln „Box OFFLINE“). Fehlt eins (Rückgabe 4), bleibt der Timer aus
und das Skript sagt, was fehlt. Hält `fw-alarm` nicht an (Rückgabe 1),
schaltet das Skript es wieder ein – nach einem Neustart der VM läuft dann
genau ein Server, die Go-Fassung. Den Timer später von Hand:

```bash
sudo grep -E '"POST /api/(status|alive)\.php" 200 ' /var/log/nginx/fw-alarm.access.log | tail -n 4
sudo systemctl enable --now fw-alarm-cron.timer      # erst wenn beide Zeilen da sind
```

Danach von Hand (Pflicht): Empfänger und Stumm-Zustände im Dashboard mit
der aufgehobenen Liste vergleichen (`sudo cat /root/fw-rueckweg-liste-*.txt`)
und nachziehen – wer nach dem Umschalten laut geschaltet hat, wäre in den
alten Daten wieder stumm. Ist die Brücke noch im Halt: aufheben. Einspielen
und Sichern gehen wieder mit `server/deploy.sh` und `server/backup.sh`.

### Probe vor dem Umschalten (auf der VM, ohne den Betrieb)

Die Probe läuft als eigener Dienst `fw-alarm-trial` auf `127.0.0.1:8082`
mit einer Kopie der echten Daten, in der **jeder Bark-Key ersetzt** ist; sie
erreicht nur Adressen der VM selbst und startet nur mit dem geschlossenen
Bark-Port – senden kann sie nichts.

```bash
sudo bash ~/fw-server-go/setup.sh --trial
# vom PC: bash server/go/deploy.sh --install-only HEAD
sudo systemd-run --wait -p IPAddressDeny=any -p IPAddressAllow=localhost curl -m 5 -sS https://api.day.app/   # MUSS scheitern
sudo bash ~/fw-server-go/cutover.sh stage /var/lib/fw-alarm-trial
```

Die Probe-Unit setzt `FW_ALARM_REQUIRE_BARK_HOST=http://127.0.0.1:9`: Das
Programm lehnt dann jede Konfiguration ab, deren `bark_host` (so wie es ihn
liest) anders lautet – beim Start, bei jedem Neuladen und bei
`check-config`; eine im Betrieb geänderte Datei bringt die Probe so nie an
Bark (es gilt weiter die letzte gültige). Wer die Probe-Konfiguration von
Hand prüft, setzt die Variable ebenso:
`sudo -u fwalarm env FW_ALARM_REQUIRE_BARK_HOST=http://127.0.0.1:9 fw-alarm check-config --config /etc/fw-alarm-trial/config.toml`.

`stage` liest die PHP-Daten nur, schreibt den Zustand nach
`/var/lib/fw-alarm-trial` (nur genau dieser Ordner wird angenommen – er
gehört der Probe-Unit; ein Verweis dort wird abgelehnt) und die
Konfiguration nach `/etc/fw-alarm-trial/config.toml`
(`bark_host = "http://127.0.0.1:9"`, `listen = "127.0.0.1:8082"`). Es zeigt
`Bark-Keys ersetzt: <n>, verblieben: 0` und als letzte Zeile die
Bestätigung des geschlossenen Ports (geprüft mit `check-config` unter
`FW_ALARM_REQUIRE_BARK_HOST` und am Text der Datei). Ein **zweites `stage`** braucht einen
leeren Ordner: vorher `sudo systemctl stop fw-alarm-trial` und
`sudo rm -rf /var/lib/fw-alarm-trial`.

Dann die Empfänger der Probe mit denen im Dashboard vergleichen (gleiche
Namen, ids und Stumm-Zustände; die Keys sind ersetzt):

```bash
sudo -u fwalarm fw-alarm check-state --list --config /etc/fw-alarm-trial/config.toml
```

Dann `sudo systemctl start fw-alarm-trial` und
`sudo -u fwalarm fw-alarm health --config /etc/fw-alarm-trial/config.toml`.
Bei der Probe zusätzlich bestätigen: Ein Abbruch der SSH-Verbindung mitten
in einem Skript (ohne `tmux`) hält es nicht an, und die Ausgabe steht danach
vollständig im Protokoll unter `/root`.
Am Ende alles wieder weg: `sudo systemctl stop fw-alarm-trial`,
`sudo rm -rf /var/lib/fw-alarm-trial /etc/fw-alarm-trial /run/fw-alarm-trial /etc/systemd/system/fw-alarm-trial.service`,
`sudo systemctl daemon-reload`.
