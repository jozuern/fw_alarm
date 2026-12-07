# Server des Dashboards (Oracle-VM)

Das Dashboard läuft auf einer kostenlosen Oracle-VM und ist unter
**`https://alarm.tunero.dev/`** erreichbar. Seit dem 03.12.2026 bedient es
**ein Programm**, `fw-alarm` (Go, Quelltext unter `cmd/` und `internal/`,
Oberfläche unter `web/`), als Dienst `fw-alarm.service`. Dieser Ordner
enthält alles, um die VM einzurichten, einen Stand einzuspielen, zu sichern
und den Aufbau zu prüfen. (Bis 11/2026 lief das Dashboard als PHP auf dem
NAS, danach bis 03.12.2026 als PHP mit Nginx auf dieser VM – beides ist
abgelöst; der PHP-Code steht nur noch in der Git-Geschichte.)

```
Box (ESP32) ──► NAS-Brücke (bis zum Flashen) ──┐
Kurzbefehl-Links (alte Adresse) ──► NAS-Brücke ─┤
Browser, neue Links ────────────────────────────┴─► Cloudflare ══Tunnel══► VM
                                                      fw-alarm unix:/run/fw-alarm/http.sock (Benutzer fwalarm)
                                                      Zustand /var/lib/fw-alarm, Konfiguration /etc/fw-alarm/config.toml
NAS (DSM-Aufgabe fw-alarm-watch) ──► prüft den Server alle 5 min von außen
```

- Die VM hat **keinen offenen Port** außer SSH. Der einzige Weg zum
  Dashboard ist der Cloudflare Tunnel (`cloudflared` baut ihn von innen auf).
- Den Wächter (Box offline, Erinnerungen, Selbsttest, Wochenbericht)
  erledigt das Programm selbst: ein voller Prüf-Lauf alle 15 min, „Box
  offline/wieder da“ jede Minute.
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
| Zugang | `ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP der VM>` – die IP steht in der Oracle-Konsole (sie kann sich ändern) |

**Warum nur 1 GB:** Oracle stoppt Always-Free-VMs, die es für unbenutzt hält
(über 7 Tage CPU, Netz **und** Speicher unter 20 %). Mit 2 GB lag die
Speicherauslastung bei ca. 21 %, mit 1 GB und PHP bei ca. 40 %, mit
`fw-alarm` (03.12.2026, Nginx/PHP-FPM aus) bei ca. 37 %, nach dem
Entfernen von Nginx und PHP (06.12.2026, Ballast aus) bei ca. 39 %. Fällt der Anteil
unter 25 %, hält der Dienst `fw-alarm-ballast` zusätzlich Speicher belegt
(unten). Die Auslagerungsdatei fängt Spitzen ab. Nicht auf „Pay As You Go“
umstellen – das Konto bleibt kostenlos, solange es ein Free-Tier-Konto ist.
Fällt die VM trotzdem aus, meldet das der Außen-Wächter auf dem NAS; in der
Konsole unter Compute → Instances lässt sie sich wieder starten.

## Wo was liegt

| Pfad | Inhalt | Besitzer / Rechte |
|---|---|---|
| `/usr/local/bin/fw-alarm` | das Programm (`fw-alarm version` = Git-Stand) | root 0755 |
| `/usr/local/bin/fw-alarm.prev` | das vorige Programm (vom letzten Einspielen) | root 0755 |
| `/usr/local/lib/fw-alarm/deployed-rev` | eingespielter Stand und Zeitpunkt | root |
| `/etc/fw-alarm/config.toml` | Konfiguration mit Geheimnissen (Passwort-Hashes, Token-Hashes, Bark-Keys) | root:fwalarm 0640 |
| `/etc/fw-alarm/ballast` | nur da, wenn der Speicher-Ballast laufen soll (Oracles 20-%-Regel) | root |
| `/var/lib/fw-alarm/` | `state.json` (Empfänger, Demo, Einstellungen, Befehle) und `state.prev.json` (Vorfassung), `runtime.json`, `sessions.json`, `passkeys.json` (Passkeys beider Konten – nur öffentliche Schlüssel, Namen, Zeiten; fehlt, solange niemand einen angelegt hat), `history.jsonl` (Verlauf), `recipients.rescue.json` (Not-Kopie der Liste), `config.last-good.toml` | fwalarm 0700 |
| `/run/fw-alarm/control.sock` | Steuer-Zugang (`health`, `check`, `flush`, `reload`, `stop`) | fwalarm 0600 |
| `/run/fw-alarm/http.sock` | hier lauscht `fw-alarm` (`listen`), nur `cloudflared` (root) spricht ihn an; Port 8080 ist frei | fwalarm 0600 |
| `/etc/cloudflared/` | `config.yml` und die Zugangsdatei des Tunnels (`<UUID>.json`, root 0600); `config.yml.tcp` = die Fassung für TCP (Rückweg) | root |
| `~/fw-server` (Benutzer `ubuntu`) | Kopie dieses Ordners für `setup.sh` und `check.sh local` | ubuntu 0700 |
| `journalctl -u fw-alarm` | Journal und Zugriffsprotokoll (Pfad ohne Query, nie ein Token) | |

Dienste: `fw-alarm` (immer), `fw-alarm-ballast` (nur mit
`/etc/fw-alarm/ballast`), `cloudflared`. Nach jedem Ende von `fw-alarm` ruft
systemd `fw-alarm report-failure` (eine Bark-Meldung nach einem Absturz,
höchstens eine je 30 min) – von Hand nicht aufrufen: Als root lehnt es ab,
und ohne `SERVICE_RESULT` von systemd meldet es nichts.

Cookies des Dashboards: Über die öffentliche Adresse (HTTPS) heißen sie
`__Host-boss925_dashboard` (Sitzung) und `__Host-boss925_device`
(Geräte-Ausweis) – nur so kann keine andere Seite unter `tunero.dev` eins
unterschieben. Direkt auf der VM über http (`sudo curl --unix-socket
/run/fw-alarm/http.sock http://localhost/`) heißen sie ohne `__Host-`.

## Die Skripte auf die VM

`setup.sh` und `check.sh local` laufen auf der VM aus einer Kopie dieses
Ordners im **eigenen** Home-Ordner – nie in `/tmp`: Was root ausführt, darf
nicht dort liegen, wo ein anderer Benutzer der VM Dateien unterschieben
kann (`setup.sh` verweigert den Start aus `/tmp`). Vom PC, im Repo (Git
Bash):

```bash
git archive HEAD server | ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP der VM> 'rm -rf ~/fw-server && mkdir -m 0700 ~/fw-server && tar -x --strip-components=1 -C ~/fw-server'
```

`git archive` nimmt nur, was im Repo steht – die nicht versionierte
`server/deploy.local` (Adresse der VM) bleibt auf dem PC. Nach jeder
Änderung an `server/` die Kopie so erneuern.

## Einrichten (neue VM, einmalig)

Die bestehende VM ist eingerichtet; dieser Teil gilt für eine neue
(z. B. nach Verlust der alten). Voraussetzungen von Hand: Ubuntu 24.04
(aarch64) mit SSH nur per Schlüssel (so legt Oracle die Instanz an), dann
auf der VM:

```bash
# Zeitzone
sudo timedatectl set-timezone Europe/Berlin
# 1 GB Auslagerungsdatei, bleibt nach einem Neustart
sudo fallocate -l 1G /swapfile && sudo chmod 600 /swapfile && sudo mkswap /swapfile && sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
# automatische Sicherheits-Updates, Neustart bei Bedarf um 04:30
sudo apt-get update && sudo apt-get install -y unattended-upgrades python3
sudo dpkg-reconfigure -f noninteractive unattended-upgrades
printf '%s\n' 'Unattended-Upgrade::Automatic-Reboot "true";' 'Unattended-Upgrade::Automatic-Reboot-Time "04:30";' \
    | sudo tee /etc/apt/apt.conf.d/52fw-alarm-reboot
# cloudflared aus der Paketquelle von Cloudflare
sudo mkdir -p --mode=0755 /usr/share/keyrings
curl -fsSL https://pkg.cloudflare.com/cloudflare-main.gpg | sudo tee /usr/share/keyrings/cloudflare-main.gpg >/dev/null
echo 'deb [signed-by=/usr/share/keyrings/cloudflare-main.gpg] https://pkg.cloudflare.com/cloudflared any main' \
    | sudo tee /etc/apt/sources.list.d/cloudflared.list
sudo apt-get update && sudo apt-get install -y cloudflared
```

Prüfen: `swapon --show` (1 GB), `systemctl is-enabled unattended-upgrades`
(enabled), `cloudflared --version`.

1. Skripte kopieren (oben), dann auf der VM:
   `sudo bash ~/fw-server/setup.sh` – legt den Benutzer `fwalarm`,
   `/etc/fw-alarm` (root:fwalarm 0750) und die Units `fw-alarm.service` und
   `fw-alarm-ballast.service` an. Es schaltet nichts ein und startet nichts;
   ein zweiter Lauf ändert nichts.
2. Programm, vom PC: `bash server/deploy.sh --install-only HEAD` (legt nur
   `/usr/local/bin/fw-alarm` ab; letzte Zeile `installed <sha>: …`).
3. Konfiguration: entweder aus einer Sicherung (unter „Sicherung
   zurückspielen“) oder neu aus der Vorlage:

   ```bash
   sudo install -o root -g fwalarm -m 0640 ~/fw-server/config.example.toml /etc/fw-alarm/config.toml
   sudo fw-alarm edit-config        # Werte eintragen (Erklärungen stehen in der Datei)
   ```

   Hinter dem Tunnel gehören hinein: `public_base_url =
   "https://alarm.tunero.dev/"`, `listen = "unix:/run/fw-alarm/http.sock"`
   und `proxy_client_ip_header = "CF-Connecting-IP"` – ohne die Kopfzeile
   zählte die Login-Bremse alle Besucher als eine Adresse (die Datei gilt
   dann als fehlerhaft). Nur wer zuerst über TCP startet (`listen =
   "127.0.0.1:8080"`, Standard der Vorlage), braucht zusätzlich
   `trusted_proxies = ["127.0.0.1", "::1"]` – sonst ginge das
   Sitzungs-Cookie ohne `Secure` raus.
4. Zustand: ohne Sicherung beginnt der Server leer (Empfänger im Dashboard
   neu anlegen, jeder Kollege braucht neue Kurzbefehl-Links); mit Sicherung
   wie unter „Sicherung zurückspielen“.
5. `sudo systemctl enable --now fw-alarm`, dann
   `sudo -u fwalarm fw-alarm health` und Tunnel (nächster Abschnitt).
6. Prüfen: `sudo bash ~/fw-server/check.sh local` und vom PC
   `bash server/check.sh public https://alarm.tunero.dev` – nur `PASS`.

### Tunnel

```bash
cloudflared tunnel login          # gibt eine Adresse aus: im Browser öffnen, Zone tunero.dev freigeben
cloudflared tunnel create fw-alarm
cloudflared tunnel route dns fw-alarm alarm.tunero.dev
# /etc/cloudflared/config.yml anlegen (UUID eintragen, Dienst siehe unten),
# ~/.cloudflared/<UUID>.json nach /etc/cloudflared/ (root, 0600)
sudo cloudflared service install
rm ~/.cloudflared/cert.pem        # wird nur für create/route gebraucht
```

Der Tunnel zeigt auf den Unix-Socket (`service:
unix:/run/fw-alarm/http.sock`, wie in der Vorlage
`cloudflared/config.yml.example`; `listen` in `config.toml` gleich). Für
den Rückweg zu TCP liegt daneben `/etc/cloudflared/config.yml.tcp` (nächster
Abschnitt) – auf einer neuen VM einmal als Kopie der `config.yml` mit
`service: http://127.0.0.1:8080` anlegen.

Die Anmeldedatei `cert.pem` liegt bewusst nicht mehr auf der VM. Für eine
Änderung am Tunnel (neuer Name, weitere Adresse) einfach erneut
`cloudflared tunnel login` ausführen und sie danach wieder löschen.
`cloudflared` aktualisiert sich nicht selbst (per Paket installiert):
`sudo apt-get update && sudo apt-get install --only-upgrade cloudflared &&
sudo systemctl restart cloudflared` – alle paar Monate, Cloudflare
unterstützt Versionen etwa ein Jahr.

### Unix-Socket statt Port 8080 (umgestellt am 06.12.2026)

Seit dem 06.12.2026 lauscht `fw-alarm` nur noch auf
`/run/fw-alarm/http.sock` (Entwurf §12.6), kein anderer Prozess der VM
erreicht es über TCP; auf 8080 lauscht niemand mehr (`check.sh local`
prüft das). So wurde umgestellt (Vorlage für eine neue VM, die zuerst über
TCP läuft), auf der VM:

```bash
sudo cp -p /etc/cloudflared/config.yml /etc/cloudflared/config.yml.tcp    # für den Rückweg
sudo fw-alarm edit-config     # listen = "unix:/run/fw-alarm/http.sock"
                              # proxy_client_ip_header = "CF-Connecting-IP" muss stehen (sonst ist die Datei fehlerhaft)
sudo nano /etc/cloudflared/config.yml    # service: unix:/run/fw-alarm/http.sock (wie cloudflared/config.yml.example)
sudo systemctl restart fw-alarm cloudflared
sudo bash ~/fw-server/check.sh local
```

Vom PC danach `bash server/check.sh public https://alarm.tunero.dev` – nur
`PASS`. **Rückweg:** `sudo cp -p /etc/cloudflared/config.yml.tcp
/etc/cloudflared/config.yml`, mit `sudo fw-alarm edit-config` wieder
`listen = "127.0.0.1:8080"` – und dabei prüfen, dass `trusted_proxies =
["127.0.0.1", "::1"]` und `proxy_client_ip_header = "CF-Connecting-IP"`
stehen (über TCP gilt nur der Tunnel auf 127.0.0.1/::1 als Proxy; fehlt
`trusted_proxies`, teilen sich alle Besucher eine Login-Bremse und das
Sitzungs-Cookie geht ohne `Secure` raus) –, dann `sudo systemctl restart
fw-alarm cloudflared` und dieselben Prüfungen. Vorher klären, als wer `cloudflared`
läuft (`ps -o user= -C cloudflared`): Als root (so richtet es `cloudflared
service install` ein) darf es den Socket – `fwalarm` 0600 in
`/run/fw-alarm`, 0750 – öffnen; sonst braucht es eine eigene Gruppe für den
Socket, nie `fwalarm` (Kommentar in der Vorlage).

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

## Einspielen, Sichern, Prüfen (vom PC)

```bash
git push origin main
bash server/deploy.sh HEAD
bash server/check.sh public https://alarm.tunero.dev
```

Die Adresse der VM steht bewusst nicht im (öffentlichen) Repo. `deploy.sh`
und `backup.sh` lesen sie aus `FW_DEPLOY_HOST` oder aus der lokalen, nicht
versionierten Datei `server/deploy.local`:

```
FW_DEPLOY_HOST=ubuntu@<IP der VM>
```

`deploy.sh` nimmt nur einen Stand, der auf `origin/main` liegt, baut das
Programm auf dem PC aus genau diesem Git-Stand (linux/arm64, ohne CGO), holt
vorher eine Sicherung (`backup.sh`), lässt das neue Programm `check-config`
und `check-state` gegen die echten Dateien laufen, tauscht in einem
Schritt, startet neu und fragt `fw-alarm health`. Ist der Server danach
nicht gesund, legt es das vorige Programm von selbst zurück – aber nur,
wenn dessen `check-state` den Zustand noch lesen kann. Hat der neue Stand
`state.json` schon auf ein neueres Schema gehoben, bleibt er (Rückgabe 5,
„ACHTUNG“): dann sofort `sudo -u fwalarm fw-alarm health` und weiter wie
unter „Zurück über einen Wechsel des Dateiformats“. Letzte Zeile:
`deployed <sha>: fw-alarm sha256 <…> ok`. Scheitert nur die Sicherung, wird
trotzdem eingespielt (Warnung, Rückgabe 3 – dann `bash server/backup.sh`
von Hand wiederholen). Weichen die Units auf der VM von denen des Stands ab
(`server/systemd/`), sagt es das am Ende (Rückgabe 4): `deploy.sh` tauscht
nur das Programm – Units spielt `setup.sh` ein (Skripte neu kopieren, oben,
dann `sudo bash ~/fw-server/setup.sh && sudo systemctl restart fw-alarm`).
Zurück auf einen älteren Stand: `bash server/deploy.sh <älterer-commit>`.
Ein laufender „Alarm an alle“ darf beim Neustart ausreden (bis 40 s).

**Zurück auf ein Programm von vor den Passkeys** (vor 12/2026 – von selbst,
weil der neue Stand ungesund war, oder von Hand): Das geht ohne
Handarbeit, denn `state.json` ist unverändert. Aber: **Alle melden sich
einmal neu an**, auch du, mit dem Passwort. Der neue Stand hat
`sessions.json` gleich beim Start in sein neues Format gebracht; das alte
Programm legt sie deshalb beiseite (`sessions.corrupt-<Zeit>.json`) und
meldet „Dashboard: Laufzeitdaten verworfen“ – hier erwartet. Passkeys bietet
das alte Programm einfach nicht an; `passkeys.json` bleibt unberührt liegen,
und mit dem neuen Stand sind die Passkeys wieder da.

```bash
bash server/backup.sh         # Sicherung nach ~/fw-alarm-backups/fw-alarm-go-<Zeit>.tgz
```

Das Archiv enthält `/var/lib/fw-alarm` und `/etc/fw-alarm/config.toml` –
also **Geheimnisse** (alle Bark-Keys, Tokens, Passwort-Hashes): Es liegt im
eigenen Benutzerordner, nie im Repo, in keinem Cloud-Ordner (das Skript
verweigert beides). Vorher ruft es auf der VM `fw-alarm flush` und
`check-state`. Ein Archiv gilt erst nach der Prüfung als Sicherung (lesbar,
`state.json` und `config.toml` enthalten, mit gebautem `bin/fw-alarm` auch
`check-state` – ist dieses nur älter als das Programm auf der VM und kennt
das Schema nicht, zählt mit einem Hinweis die Prüfung auf der VM); scheitert
sie, bleibt nichts liegen und keine ältere wird gelöscht. Die letzten 30 bleiben (`FW_BACKUP_KEEP`); andere Dateien im Ordner
rührt es nicht an. Nach einer Änderung
an den Empfängern lohnt ein Aufruf von Hand.

`check.sh` prüft, ohne etwas auszulösen – `public`: Seitenabrufe,
Sicherheits-Kopfzeilen, gesperrte Pfade, die Antwort auf einen Aufruf wie
von der Box (TLS 1.2, kein `Accept`) und auf einen Kurzbefehl ohne `Accept`
(beides muss die App selbst beantworten, nicht Cloudflare); `local` (auf der
VM, `sudo bash ~/fw-server/check.sh local`) zusätzlich `fw-alarm health`,
Besitzer und Rechte, eingespielter = laufender Stand, Dienst aktiv und
eingeschaltet, dass Nginx und PHP-FPM nicht (wieder) laufen und dass – da
`listen` in `config.toml` der Unix-Socket ist – auf 8080 niemand lauscht
(bei einer TCP-Adresse: dort nur `fw-alarm`). Die Seitenabrufe gehen dann
über den Socket. Jede Zeile `PASS`/`FAIL`; `INFO …` ist kein Fehler.

## Betrieb

```bash
systemctl status fw-alarm cloudflared
sudo -u fwalarm fw-alarm health          # Zustand, siehe unten
sudo -u fwalarm fw-alarm check           # einen Prüf-Lauf jetzt
journalctl -u fw-alarm -n 50             # was zuletzt geschah
journalctl -u cloudflared -n 50          # Tunnel
sudo bash ~/fw-server/check.sh local     # alles prüfen (nur PASS = gut)
# Prüf-Läufe seit gestern, bei denen etwas nicht klappte (leer = gut):
journalctl -u fw-alarm --since yesterday -o cat | grep -E 'SEND_FAILED|WEB_FAIL'
```

**Anhalten:** `fw-alarm stop` beendet den Server – unter systemd
(`Restart=always`) startet er danach sofort neu, es ist also ein Neustart.
Wirklich anhalten (Wartung, Zurückspielen): `sudo systemctl stop fw-alarm`,
wieder an: `sudo systemctl start fw-alarm`.

Jeder Prüf-Lauf schreibt EINE Zeile aus festen Kennwörtern ins Journal
(`Prüf-Lauf zeile=…`, dieselbe Zeile gibt `fw-alarm check` aus): z. B.
`WEB_OK`, `NOTIFIED_OFFLINE`, `SEND_FAILED` (eine Meldung kam nicht bei
Bark an), `WEB_FAIL` (Speichern scheitert), `OHNE_PUSH …` (Meldung im
Dashboard abgeschaltet).

### Was `fw-alarm health` sagt

Rückgabe 0 nur, wenn der Server gesund ist. Die Zeilen:

| Zeile | Bedeutung |
|---|---|
| `running=1` | der Server antwortet (`running=0`: er läuft nicht – `systemctl status fw-alarm`) |
| `version=<sha>` | laufender Git-Stand |
| `state=normal` | `emergency` = **Notbetrieb**: Empfängerliste nicht lesbar, ein Alarm geht an die Not-Kopie bzw. die Not-Liste der Konfiguration – Sicherung zurückspielen |
| `save_ok=1` | `0`: Speichern scheitert gerade (Platz, Rechte von `/var/lib/fw-alarm`) – das gilt auch für `passkeys.json`; der Prüf-Lauf versucht es von selbst wieder |
| `config_ok=1` | `0`: `config.toml` ist fehlerhaft, es gilt die letzte gültige – `sudo fw-alarm check-config` |
| `alarm_mode=live` / `demo` | an wen ein Alarm vom Dashboard JETZT ginge … |
| `alarm_source=list` | … aus welcher Liste (`rescue` = Not-Kopie, `config` = Not-Liste aus `config.toml`) … |
| `alarm_targets=<n>`, je `alarm_target=<Name> <Key gekürzt>` | … und an wen genau. Steht dahinter `(Probe-Sperre: wuerde NICHT gesendet)`, hielte die Probe-Sperre ihn zurück |
| `send_guard=aus` | `aktiv bis HH:MM (n Keys)`: die Probe-Sperre gilt noch – nur diese Keys bekämen etwas |
| `passkeys=<n>` | so viele Passkeys sind angelegt (beide Konten). `unreadable`: `passkeys.json` ist nicht lesbar – Anmelden mit Passkey ist aus, alles andere läuft (unten, „Passkeys“). Der Server bleibt dabei gesund |
| `passkey_rp=alarm.tunero.dev` | für diese Adresse gelten die Passkeys. `aus`: `public_base_url` in `config.toml` taugt nicht dafür (muss `https://alarm.tunero.dev/` sein) – Anmelden mit Passkey ist aus |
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
Wert stehen in der Datei selbst (Vorlage `server/config.example.toml`).

**Neues Passwort** für das Dashboard (Pflicht, wenn ein angemeldetes Handy
verloren ging – das meldet alle Sitzungen dieses Kontos ab):

```bash
fw-alarm hash-password           # Passwort zweimal eingeben; ausgegeben wird nur der Hash
sudo fw-alarm edit-config        # den Hash bei dashboard_password_hash (bzw. dashboard_readonly_password_hash) eintragen
```

Ein neues Passwort entwertet auch alle Passkeys dieses Kontos (sie stehen
dann rot als „ungültig“ im Dashboard): auf jedem Gerät neu anlegen und den
alten löschen.

**Speicher-Ballast** (Oracles 20-%-Regel): Liegt der belegte Anteil des
Speichers (`free -m`: (gesamt − verfügbar) / gesamt) über Tage unter 25 %,
`sudo touch /etc/fw-alarm/ballast && sudo systemctl enable --now
fw-alarm-ballast` (hält 64 MB belegt, geht bei Knappheit als Erstes). Aus:
`sudo systemctl disable --now fw-alarm-ballast && sudo rm
/etc/fw-alarm/ballast`. Ohne die Datei startet die Unit auch eingeschaltet
nicht (`ConditionPathExists`).

### Passkeys

Admin und Lese-Konto können sich statt mit dem Passwort auch mit einem
**Passkey** anmelden: am iPhone mit Face ID, am PC mit Windows Hello. Das
Passwort geht trotzdem **immer** – ein Passkey kommt nur dazu. Anlegen,
ansehen und löschen im Dashboard unter Einstellungen → Konto → Passkeys
(zum Anlegen fragt es das Passwort des Kontos). Du als Admin siehst dort
auch die Passkeys des Lese-Kontos und kannst den Passkey eines einzelnen
Kollegen löschen, ohne das gemeinsame Passwort zu ändern.

**Was Löschen bewirkt – und was nicht:** Mit einem gelöschten Passkey
kann sich niemand mehr anmelden, und Sitzungen, die **mit diesem Passkey
begonnen** haben, enden sofort. Eine Sitzung, die auf dem Gerät mit dem
**Passwort** begann, bleibt aber bestehen – und so eine gibt es fast
immer, denn zum Anlegen eines Passkeys war das Gerät schon angemeldet. Sie
endet erst mit einem neuen Passwort (oder nach 12 h ohne jede Anfrage; ein
offenes Dashboard fragt alle paar Sekunden, sie läuft dann nie ab).

- **Handy verloren:** **Pflicht** ist ein neues Passwort für das Konto
  (oben, „Neues Passwort“) – nur das beendet sicher alle Sitzungen auf dem
  Gerät und entwertet zugleich alle Passkeys des Kontos. Den Passkey des
  Handys zusätzlich im Dashboard löschen (dann steht er nicht mehr rot in
  der Liste). Nur den Passkey zu löschen, reicht NICHT.
- **An die Adresse gebunden:** Passkeys gelten nur für
  `https://alarm.tunero.dev/` (`public_base_url` in `config.toml`). Ändert
  sich die Adresse, gilt keiner mehr – dann alle neu anlegen.
- **`health` zeigt `passkeys=unreadable`** (dazu `hint=passkeys.json nicht
  lesbar …`): Der Server läuft normal weiter und bleibt gesund, Alarme und
  das Anmelden mit Passwort gehen; nur der Knopf „Mit Passkey anmelden“
  fehlt. Die Datei fasst der Server dann **nicht an** (nicht verschoben,
  nicht überschrieben). Den Grund nennt `journalctl -u fw-alarm | grep
  passkeys.json`. Dann:
  1. Rechte prüfen: `sudo ls -l /var/lib/fw-alarm/passkeys.json` – sie muss
     `fwalarm` gehören (sonst `sudo chown fwalarm:fwalarm
     /var/lib/fw-alarm/passkeys.json`).
  2. Ist sie kaputt: nur diese eine Datei aus der neuesten Sicherung
     zurückholen. Das Archiv kommt wie unter „Sicherung zurückspielen“ nach
     `~/fw-restore` (die zwei Befehle vom PC), dann auf der VM:

     ```bash
     sudo systemctl stop fw-alarm
     sudo mv /var/lib/fw-alarm/passkeys.json /var/lib/fw-alarm/passkeys.kaputt-$(date +%Y%m%d-%H%M).json
     sudo install -d -m 700 ~/fw-restore/aus
     sudo tar -xzf ~/fw-restore/fw-alarm-go-<Zeit>.tgz -C ~/fw-restore/aus var/lib/fw-alarm/passkeys.json
     sudo install -o fwalarm -g fwalarm -m 0600 ~/fw-restore/aus/var/lib/fw-alarm/passkeys.json /var/lib/fw-alarm/passkeys.json
     sudo rm -rf ~/fw-restore
     ```

     Kein `state-bump` – die Empfänger sind nicht betroffen. Passkeys, die
     nach der Sicherung angelegt wurden, fehlen danach (neu anlegen). Ohne
     Sicherung: die Datei nur beiseitelegen (erste zwei Zeilen) – dann legt
     jeder seinen Passkey neu an und löscht den alten auf dem Gerät.
  3. `sudo systemctl restart fw-alarm`, dann
     `sudo -u fwalarm fw-alarm health` – jetzt `passkeys=<Zahl>`.
- **Anmeldeseite sagt „Gerade zu viele Anmeldungen mit Passkey“:** In 5
  Minuten gab es über 10 000 Anmeldungen mit Passkey – praktisch nur, wenn
  jemand mit einem gültigen Passkey im Takt anmeldet (ein Skript). Gezählt
  wird dabei nichts, niemand wird gesperrt, das Passwort geht; nach
  höchstens 5 Minuten geht es wieder. Im Journal: `journalctl -u fw-alarm |
  grep "Challenges voll"`. Kommt es wieder: in der Liste der Passkeys
  nachsehen, welcher gerade benutzt wurde („zuletzt benutzt“), und ihn
  löschen.
- **Anmeldeseite sagt dasselbe, aber nur für ein Konto und eine
  Adresse:** Von dieser Adresse gab es mit diesem Konto in einer Minute
  über 20 gelungene Anmeldungen mit Passkey – ebenfalls nur ein Skript.
  Nichts gezählt, niemand gesperrt, das Passwort geht, nach einer Minute
  geht es wieder. Gezählt wird je Konto: Anmeldungen mit dem Lese-Konto
  begrenzen den Admin nie, der Admin hat seine eigene Grenze (ebenfalls
  20 in einer Minute). Im Journal:
  `journalctl -u fw-alarm | grep "zu viele gelungene Anmeldungen"`.
- **Beim Anlegen „Zu viele neue Passkeys von dieser Adresse“:** Höchstens
  10 neue Passkeys je Adresse und Konto in einer Stunde (gezählt wird nur
  im Speicher, ein Neustart beginnt von vorn). Kam das unerwartet, im
  Verlauf (System) nachsehen, wer von welcher Adresse anlegt und löscht.
- **Uhr der VM:** Lief die Uhr der VM einmal weit vor und wurde in der Zeit
  ein Passkey benutzt, kann das Anmelden mit Passkey danach scheitern, bis
  die Uhr diesen Zeitpunkt wieder erreicht. Abhilfe:
  `sudo systemctl restart fw-alarm`. Das Passwort geht in jedem Fall.

### Meldung → wo nachsehen

| Meldung (Bark an den Status-Key) | Wo nachsehen |
|---|---|
| „Dashboard DEFEKT“ (Speichern scheitert, nennt den Schritt) | `journalctl -u fw-alarm -n 50`; Platz: `df -h /var/lib`; Rechte: `ls -ld /var/lib/fw-alarm` muss `fwalarm`, 0700 sein (sonst `sudo chown -R fwalarm:fwalarm /var/lib/fw-alarm`). Danach `sudo bash ~/fw-server/check.sh local` |
| „Dashboard NOTBETRIEB“ | Empfängerliste nicht lesbar – Sicherung zurückspielen (unten). Bis dahin geht ein Alarm an die Not-Kopie bzw. die Not-Liste; die Box alarmiert mit ihrer eigenen Liste |
| „Dashboard: Stand zurueckgesetzt“ | Nach einem Rückfall auf `state.prev.json` oder einem Zurückspielen: Empfänger und Stumm/Laut im Dashboard prüfen. Kam sie unerwartet: `journalctl -u fw-alarm` (die kaputte Datei liegt als `state.corrupt-<Zeit>.json` daneben) |
| „Dashboard: Laufzeitdaten verworfen“ | `runtime.json` bzw. `sessions.json` war nicht lesbar (liegt als `*.corrupt-<Zeit>.json` daneben). Nur Platz und Rechte prüfen; alle melden sich neu an bzw. die Box gilt bis zu ihrem nächsten Status als nie gesehen |
| „Dashboard: Konfiguration fehlerhaft“ | `sudo fw-alarm check-config` nennt den Fehler, `sudo fw-alarm edit-config` behebt ihn |
| „Dashboard: Passkey“ („Passkey '…' fuer Admin angelegt (von <Name>, <Adresse>)“ bzw. „… entfernt“; je Konto höchstens eine in 10 min, danach gesammelt: „N weitere Passkey-Aenderungen fuer … seit HH:MM“) | Ein Passkey wurde angelegt oder gelöscht. Warst du es nicht: im Dashboard unter Verlauf → System nachsehen (jede Änderung mit Adresse), unter Einstellungen → Konto → Passkeys den fremden löschen und das Passwort dieses Kontos ändern (oben) |
| „Dashboard: Versand unterbrochen“ | Ein Alarm bzw. eine Entwarnung lief beim Neustart des Servers: im Dashboard unter Verlauf → Alarme prüfen und ggf. erneut senden – der Server sendet nicht von selbst nach |
| „Dashboard-Dienst abgestuerzt“ | systemd startet ihn neu. `journalctl -u fw-alarm -n 50`; `sudo -u fwalarm fw-alarm health` |
| „Alarm-Server NICHT ERREICHBAR“ (vom NAS) | Oracle-Konsole: läuft die Instanz? Dann `systemctl status fw-alarm cloudflared` |
| „Alarm-Server-Waechter laeuft nicht“ (vom NAS) | Die Prüf-Läufe stecken im Programm: `sudo -u fwalarm fw-alarm health`, `journalctl -u fw-alarm -n 100`, `systemctl status fw-alarm` |
| „Aussen-Waechter meldet sich nicht“ | NAS zu Hause: Strom/Internet, DSM → Aufgabenplaner → `fw-alarm-watch` |
| „Alarm-Box OFFLINE“ | Bis zum Flashen meldet sich die Box über das NAS zu Hause. Die Meldung sagt, ob vermutlich das NAS die Ursache ist (dann schweigt auch der Außen-Wächter). Kommt der tägliche Heartbeat der Box noch, läuft sie und alarmiert weiter. Box im Dashboard offline, Heartbeat kommt aber: läuft die Brücke? (`nas_bridge/README.md`) |
| `check.sh local`: `INFO send-guard aktiv bis HH:MM` | Eine Probe-Sperre gilt noch – nur während einer bewusst gesetzten Probe erwartet: `sudo fw-alarm edit-config`, `send_guard_keys = []` und `send_guard_until = ""` (sie endet spätestens 3 h nach dem Laden von selbst) |

### Bekannte Grenzen

- **Läuft `fw-alarm` gar nicht** (hängt, startet nicht), kann es selbst
  nichts melden: Nach einem Absturz meldet `report-failure` einmal, sonst
  der Außen-Wächter auf dem NAS („NICHT ERREICHBAR“ nach 3 Fehlschlägen,
  „Waechter laeuft nicht“ nach 45 min).
- **Geheim-Tokens in Protokollen:** Ist `fw-alarm` gerade nicht erreichbar,
  schreibt `cloudflared` die ganze Adresse eines Aufrufs ins Journal – bei
  einem Kurzbefehl-Link samt Token. Das Journal ist nur für root und die
  Gruppe `adm` lesbar; das Zugriffsprotokoll von `fw-alarm` enthält nie
  eine Query.

## Sicherheit

- **Konten:** Wer das Cloudflare-Konto hat, sieht jedes Passwort und Token auf
  dem Weg zum Dashboard und bestimmt, wohin `alarm.tunero.dev` zeigt – dort,
  bei Oracle und bei GitHub zweistufige Anmeldung benutzen.
- **SSH-Schlüssel:** `~/.ssh/oci_fw_alarm` ist root auf der VM
  (`ubuntu` hat sudo ohne Passwort). Mit Passphrase schützen
  (`ssh-keygen -p -f ~/.ssh/oci_fw_alarm`).
- **Öffentliches Repo:** keine echten Adressen (NAS, VM) in versionierten
  Dateien – Platzhalter verwenden.
- Von außen ist auf der VM nur SSH erreichbar (nur mit Schlüssel).
- Der Dienst ist gehärtet (eigener Benutzer, Schreibrecht nur in
  `/var/lib/fw-alarm` und `/run/fw-alarm`, keine besonderen Rechte):
  `systemd-analyze security fw-alarm`.

## Sicherung und Zurückspielen

Die Empfängerliste (Bark-Keys und die Kurzbefehl-Tokens der Kollegen), der
Verlauf, die Einstellungen und `config.toml` liegen nur auf der VM. Geht sie
verloren, braucht ohne Sicherung jeder Kollege neue Kurzbefehl-Links. Die Box
alarmiert in jedem Fall weiter (sie hat ihre Liste selbst gespeichert).
Kopie auf dem PC: `bash server/backup.sh` (oben); `deploy.sh` macht das vor
jedem Einspielen von selbst.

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

### Sicherung zurückspielen

Pflicht nach „Dashboard NOTBETRIEB“; sonst nur, wenn Daten verloren sind.
Was seit der Sicherung geändert wurde, fehlt danach.

```bash
# vom PC: Archiv in einen eigenen Ordner auf der VM (nie /tmp)
ssh -i ~/.ssh/oci_fw_alarm ubuntu@<IP der VM> 'install -d -m 700 ~/fw-restore'
scp -i ~/.ssh/oci_fw_alarm ~/fw-alarm-backups/fw-alarm-go-<Zeit>.tgz ubuntu@<IP der VM>:fw-restore/

# auf der VM
sudo systemctl stop fw-alarm
sudo install -d -m 700 ~/fw-restore/aus
sudo tar -xzf ~/fw-restore/fw-alarm-go-<Zeit>.tgz -C ~/fw-restore/aus
sudo mv /var/lib/fw-alarm /var/lib/fw-alarm.alt-$(date +%Y%m%d-%H%M)   # heutigen Stand beiseitelegen, nicht löschen
sudo mv ~/fw-restore/aus/var/lib/fw-alarm /var/lib/fw-alarm
sudo chown -R fwalarm:fwalarm /var/lib/fw-alarm && sudo chmod 700 /var/lib/fw-alarm
# nur wenn auch die Konfiguration zurück soll:
#   sudo install -o root -g fwalarm -m 0640 ~/fw-restore/aus/etc/fw-alarm/config.toml /etc/fw-alarm/config.toml
sudo -u fwalarm fw-alarm check-state --list   # Empfänger und Passkeys der Sicherung
sudo -u fwalarm fw-alarm state-bump           # Pflicht: Nummern +1000, offener Befehl abgebrochen
sudo rm -f /var/lib/fw-alarm/sessions.json    # Sitzungen der Sicherung weg (doppelt hält besser)
sudo systemctl start fw-alarm
sudo -u fwalarm fw-alarm health
sudo rm -rf ~/fw-restore
sudo bash ~/fw-server/check.sh local
```

Auf einer neuen VM liegt `/var/lib/fw-alarm` erst nach dem ersten Start
(`StateDirectory` der Unit) – dort entfällt das Beiseitelegen.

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

**Passkeys nach dem Zurückspielen prüfen:** Mit der Sicherung kommen auch
die Passkeys von damals zurück – auch einer, der seitdem gelöscht wurde
(etwa der eines verlorenen Handys). `check-state --list` (oben) zeigt am
Ende je Passkey eine Zeile `passkey konto=… name=… angelegt=… zuletzt=…
gueltig=…`. Ist einer dabei, den du nicht (mehr) willst: im Dashboard unter
Einstellungen → Konto → Passkeys löschen – oder das Passwort dieses Kontos
ändern, das entwertet alle seine Passkeys. `state-bump` ändert an den
Passkeys nichts.

**Zurück über einen Wechsel des Dateiformats.** Hat ein neueres Programm
`state.json` auf ein neues Schema gehoben, liegt die alte Fassung als
`state.schema-<n>.json` daneben. Das ältere Programm liest das neue Schema
nicht (`deploy.sh <älterer-commit>` verweigert deshalb den Tausch, und der
automatische Rückweg von `deploy.sh` legt es dann nicht zurück – Rückgabe
5). Dann:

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
bash server/deploy.sh <älterer-commit>
```

Was nach dem Formatwechsel geändert wurde, fehlt danach (wie bei jeder
Sicherung).

## Reste der PHP-Fassung

Am 06.12.2026 entfernt: die Pakete Nginx und PHP (`nginx`, `nginx-common`,
`php-common`, `php8.3-*`, per `apt-get purge`), `/srv/fw-alarm` (alter
Webroot und alte Daten), `/etc/nginx`, `/etc/php`, ihre Protokolle samt
logrotate-Regeln, die Units `fw-alarm-cron.{service,timer}`,
`/etc/fw-alarm/switched-at`, `~/fw-server-go` und
`/root/fw-alarm-php-sicherung`. Die Sicherungen der PHP-Daten auf dem PC
sind am 06.12.2026 ebenfalls gelöscht.
`check.sh local` scheitert, sollten Nginx oder PHP-FPM je wieder laufen
oder eingeschaltet sein. Einen Weg zurück zur PHP-Fassung gibt es nicht.
