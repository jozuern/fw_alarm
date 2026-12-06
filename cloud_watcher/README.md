# Außen-Wächter

Der Wächter im Server des Dashboards (der Prüf-Lauf von `fw-alarm`,
`server/README.md`) meldet, wenn die Box schweigt. Fällt aber der **Server
selbst** aus – gestoppt, Tunnel oder Internet gestört, Zertifikat,
Absturz –, fällt er mit aus und meldet nichts. Dann geht auch der manuelle REAL ALARM über das Dashboard nicht.

Der Außen-Wächter schließt diese Lücke von **außen**: Ein *anderer* Rechner
ruft alle 5 Minuten `api/alive.php` über die öffentliche Adresse des
Dashboards auf und meldet per Bark an den Status-Key.

> **Wer überwacht wen?** Bis 11/2026 lief das Dashboard auf dem NAS und eine
> Cloud-VM überwachte es (daher der Ordnername `cloud_watcher/` und die
> Variable `NAS_ALIVE_URL`). Seit dem Umzug ist es umgekehrt: Das Dashboard
> läuft auf der VM (`server/README.md`), und das **NAS zu Hause** führt
> dieses Skript als DSM-Aufgabe aus. Wie das überwachte Ziel in den
> Meldungen heißt, steht in `TARGET_NAME` (hier: `Alarm-Server`).

| Meldung (mit `TARGET_NAME="Alarm-Server"`) | Wann | Danach |
|---|---|---|
| `Alarm-Server NICHT ERREICHBAR` | nach 3 Fehlschlägen in Folge (ca. 10–15 min) | Erinnerung `… weiterhin nicht erreichbar` alle 24 h, einmal `… wieder erreichbar` (mit Dauer und letztem Fehler) |
| `Alarm-Server-Waechter laeuft nicht` | der Prüf-Lauf des Servers lief dort > 45 min nicht (dann würde ein Ausfall der Box nicht gemeldet) | Erinnerung alle 24 h, einmal `…-Waechter laeuft wieder` |
| `Alarm-Server-Waechter meldet nichts` | in `config.toml` des Servers fehlt `bark_key_status` – dann meldet der Wächter dort bewusst gar nichts | wie oben |
| `Alarm-Server kann Bark nicht erreichen` | die letzte Meldung des Wächters dort an Bark ist gescheitert und seitdem ging keine durch (3 Läufe in Folge) – dann geht auch der manuelle REAL ALARM nicht raus | Erinnerung alle 24 h, einmal `… erreicht Bark wieder` |
| `Aussen-Waechter kann wieder melden` | eine eigene Meldung kam nicht bei Bark an, hat sich aber erledigt, bevor ein neuer Versuch durchging | – |

Eine Meldung gilt erst als erledigt, wenn Bark sie angenommen hat (HTTP 200) –
sonst versucht es der nächste Lauf erneut. Scheitert der eigene Versand,
erfährt das Dashboard es beim nächsten Aufruf (`bark_failed_at`) und warnt in
der Zeile „Außen-Wächter (NAS)“: „… kann aber nicht melden“.

**Einstellungen:** Für den Außen-Wächter gelten nur `BARK_KEY` und
`BARK_LEVEL` (alle Meldungen gleich dringend) sowie die Schwellen in seiner
Konfiguration. Ruhezeit, Stellvertreter, Ton und Dringlichkeit aus dem
Dashboard („Meldungen an mich“) gelten **nicht** für ihn – er liest die
Einstellungen des Servers nicht (er soll ja gerade dann melden, wenn der
Server weg ist).

**Gegenseitig:** `alive.php` merkt sich jeden Aufruf. Verstummt der
Außen-Wächter – NAS aus, Strom oder Internet zu Hause weg, DSM-Aufgabe
abgeschaltet –, meldet das der Wächter auf dem Server („Aussen-Waechter meldet
sich nicht“, einstellbar im Dashboard). Das Dashboard zeigt den Zustand unter
Einstellungen → „Box“ (Gruppe „Wartung“) als Zeile „Außen-Wächter (NAS)“.

Bark-Alarme der Box laufen davon völlig unabhängig. Der Außen-Wächter ist –
wie das ganze Projekt – ein **Zusatz, kein Ersatz**.

## Sicherheit: als root nur aus einem Ordner, der root gehört

Als DSM-Aufgabe läuft das Skript als **root**, und es *führt seine
Konfiguration aus* (`. fw-alarm-watch.conf`). Liegen Skript, Konfiguration
oder der Zustandsordner dort, wo ein anderer Benutzer schreiben darf, hat
dieser Benutzer damit root. Auf dem Synology-NAS darf der Web-Benutzer `http`
in den Freigaben `web` und `web_packages` schreiben – auch in neu angelegten
Unterordnern.

Deshalb:

- Skript, Konfiguration und Zustand liegen in einem Ordner **außerhalb der
  Freigaben**, der nur root gehört: `/volume1/@fw_alarm_watch` (Rechte 700).
- Das Skript prüft das selbst: Läuft es als root und gehört eine dieser
  Dateien oder einer der Ordner nicht root (oder ist für Gruppe/Andere
  schreibbar), bricht es mit „Unsichere Rechte: …“ ab, **bevor** es die
  Konfiguration liest (Rückgabewert 2).

## Einrichtung auf dem NAS (DSM-Aufgabe)

Voraussetzungen auf dem NAS (bei DSM 7 vorhanden): `bash` ≥ 4.3, `curl` ≥ 7.71,
`flock`.

1. **Token:** Der Server kennt nur den Hash (`watcher_token_sha256` in
   `config.toml`, `sudo fw-alarm edit-config`). Neues Paar erzeugen – Zeile 1
   = Klartext für den Wächter, Zeile 2 = Hash für `config.toml`:
   ```bash
   t=$(openssl rand -hex 32); echo "$t"; printf '%s' "$t" | sha256sum | cut -d' ' -f1
   ```
   Eigenes Token, **nicht** das Maschinen-Token der Box (derselbe Hash wie
   `machine_token_sha256` wird mit 404 abgelehnt).
2. **Konfiguration:** `fw-alarm-watch.conf.example` kopieren und ausfüllen
   (`TARGET_NAME`, `NAS_ALIVE_URL` = Adresse von `api/alive.php` des
   Dashboards, `WATCHER_TOKEN`, `BARK_KEY`). LF-Zeilenenden – unter Windows
   bearbeitet: `sed -i 's/\r$//' fw-alarm-watch.conf`.
3. **Bereitlegen (auf dem PC):** Das Skript aus dem Repo (LF-Zeilenenden,
   `.gitattributes`) und die ausgefüllte Konfiguration in einen Ordner legen
   und dort **beide Prüfsummen notieren** – vor dem Kopieren auf das NAS:
   ```bash
   sed -i 's/\r$//' fw-alarm-watch.conf      # nur nötig, wenn unter Windows bearbeitet
   sha256sum fw-alarm-watch.sh fw-alarm-watch.conf
   ```
   Dann beide Dateien per SMB in einen Zwischenordner auf dem NAS kopieren –
   möglichst einen, in den der Web-Benutzer `http` **nicht** schreiben (und
   den er nicht lesen) kann, z. B. den eigenen Benutzerordner
   `\\<NAS>\home\fw_alarm_watch_stage\` (auf dem NAS
   `/volume1/homes/<Benutzer>/fw_alarm_watch_stage`; dafür muss in DSM der
   Benutzer-Home-Dienst eingeschaltet sein). Nur wenn das nicht geht:
   `\\<NAS>\web_packages\fw_alarm_watch_stage\` – dort kann `http` die
   Konfiguration (Token, Bark-Key) lesen und die Dateien unterwegs
   austauschen; die Prüfung in Schritt 4 fängt einen Austausch ab, das
   Mitlesen nicht. Danach gleich weiter mit Schritt 4.
4. **Einmalige DSM-Aufgabe als root** (Systemsteuerung → Aufgabenplaner →
   Erstellen → Geplante Aufgabe → Benutzerdefiniertes Skript; anlegen, einmal
   „Ausführen“, danach löschen). Die Zeilen zwischen `<<'EOF'` und `EOF`
   sind genau die Ausgabe von `sha256sum` aus Schritt 3. Alle Zeilen ohne
   Einrückung in das Feld der Aufgabe einfügen – vor allem das schließende
   `EOF` muss ganz am Zeilenanfang stehen, sonst endet das Here-Dokument
   nicht und verschluckt den Rest des Skripts. Jede eingetragene Datei
   wird einzeln geprüft; eine Zeile, die keine 64-stellige Prüfsumme samt
   einem der beiden Dateinamen ist, bricht ab:
   ```sh
   set -eu
   S=/volume1/homes/<Benutzer>/fw_alarm_watch_stage
   D=/volume1/@fw_alarm_watch
   umask 077
   mkdir -p "$D/state"
   chown root:root "$D" "$D/state"
   chmod 700 "$D" "$D/state"
   rm -rf "$D/neu" && mkdir "$D/neu" && cd "$D/neu"
   cat > "$D/pruefsummen" <<'EOF'
   <Prüfsumme>  fw-alarm-watch.sh
   <Prüfsumme>  fw-alarm-watch.conf
   EOF
   weg() { cd /; rm -rf "$D/neu" "$D/pruefsummen"; echo "$1 - nichts installiert" >&2; exit 1; }
   # Je Zeile: 1. kopieren (einem Verweis nicht folgen), 2. Besitzer und
   # Rechte, 3. erst dann die Kopie gegen ihre Prüfsumme prüfen
   n=0
   while read -r sum name; do
       [ -n "$sum$name" ] || continue
       name=${name#\*}   # sha256sum unter Windows schreibt "*" vor den Namen
       case "$name" in
           fw-alarm-watch.sh | fw-alarm-watch.conf) ;;
           *) weg "unbekannte Zeile in den Prüfsummen: '$sum $name'" ;;
       esac
       printf '%s\n' "$sum" | grep -Eq '^[0-9a-f]{64}$' || weg "Prüfsumme für $name ist keine 64-stellige Hex-Zahl"
       cp -P "$S/$name" "$name" || weg "$name fehlt im Zwischenordner"
       { [ -f "$name" ] && [ ! -L "$name" ]; } || weg "$name ist keine gewöhnliche Datei"
       chown root:root "$name"
       chmod 600 "$name"
       [ "$(sha256sum < "$name" | cut -c1-64)" = "$sum" ] || weg "Prüfsumme von $name falsch"
       n=$((n + 1))
   done < "$D/pruefsummen"
   [ "$n" -gt 0 ] || weg "keine Prüfsumme eingetragen"
   [ ! -f fw-alarm-watch.sh ] || chmod 700 fw-alarm-watch.sh
   mv -f ./* "$D/"
   cd / && rm -rf "$D/neu" "$D/pruefsummen" "$S"
   ```
   Geprüft werden die **Kopien** im Ordner, der nur root gehört – was danach
   im Zwischenordner geschieht, ändert sie nicht mehr. Stimmt eine
   Prüfsumme nicht, löscht die Aufgabe die Kopien und installiert nichts
   (das bisher installierte Skript bleibt unverändert). Ist der
   Zwischenordner danach verschwunden, lief alles durch; sonst zeigt DSM
   unter „Aktion → Ergebnis anzeigen“ den Grund.
5. **Wiederkehrende DSM-Aufgabe als root**, täglich, alle 5 Minuten:
   ```sh
   FW_WATCH_CONF=/volume1/@fw_alarm_watch/fw-alarm-watch.conf STATE_DIRECTORY=/volume1/@fw_alarm_watch/state /bin/bash /volume1/@fw_alarm_watch/fw-alarm-watch.sh > /volume1/@fw_alarm_watch/last-run.log 2>&1
   ```
   Einmal von Hand ausführen. Ob es läuft, sieht man ohne das NAS:
   Im Dashboard unter Einstellungen → „Box“ (Gruppe „Wartung“) steht „Außen-Wächter (NAS): meldet sich
   (zuletzt …)“, und im Zugriffsprotokoll des Servers erscheint alle 5 Minuten
   `POST /api/alive.php` mit Status 200. Scheitert ein Lauf, zeigt DSM den
   Grund unter „Aktion → Ergebnis anzeigen“ (dafür in den Einstellungen des
   Aufgabenplaners die Ausgabe speichern lassen).

**Aktualisieren:** genauso wie Schritt 3–4 – nur die neuen Dateien
bereitlegen, ihre Prüfsummen auf dem PC notieren und in der einmaligen
Aufgabe zwischen `<<'EOF'` und `EOF` nur deren Zeilen eintragen (soll die
Konfiguration bleiben, nur die Zeile für `fw-alarm-watch.sh`). Erst prüfen,
dann ersetzen: Bei einer falschen Prüfsumme bleibt der bisherige Stand.

## Betrieb

- **Rückgabewerte:** `0` = Lauf erledigt (auch wenn das Ziel nicht erreichbar
  war – dann steht `FAIL n: …` in der Ausgabe), `1` = Zustand nicht
  speicherbar bzw. Probe-Meldung gescheitert, `2` = Konfiguration ungültig
  (z. B. `http://` statt `https://`, Zahl mit Buchstaben, unbekanntes
  `BARK_LEVEL`, ungültiger `TARGET_NAME`, Windows-Zeilenenden) oder unsichere
  Rechte. Bei `1` und `2` ruft das Skript das Ziel gar nicht erst auf: Ein
  Wächter, der nicht sauber arbeiten kann, soll dort als verstummt auffallen
  („Aussen-Waechter meldet sich nicht“), statt sich als gesund zu melden.
- **Geheimnisse:** Token und Bark-Key gibt das Skript per `curl -K -` über
  stdin weiter, nicht als Argument – sie tauchen also nicht in `ps` auf. Eine
  Sperre (`state/lock`) verhindert, dass zwei Läufe gleichzeitig arbeiten.
- **Probe-Meldung:** `… fw-alarm-watch.sh --test` schickt eine Meldung an den
  Status-Key (mit denselben Umgebungsvariablen wie in der Aufgabe).
- **Kommt „Aussen-Waechter meldet sich nicht“:** NAS zu Hause prüfen – Strom
  und Internet da? Läuft die DSM-Aufgabe `fw-alarm-watch` (Aufgabenplaner,
  „Ergebnis anzeigen“)?
- **Token wechseln:** neues Paar erzeugen, Hash in `config.toml` des Servers,
  Klartext in die Konfiguration des Wächters – beides zusammen, sonst meldet
  er „HTTP 403“.
- **Abschalten:** die DSM-Aufgabe deaktivieren und `watcher_token_sha256` in
  `config.toml` leeren (dann antwortet `alive.php` 404 und der Wächter auf dem
  Server prüft den Außen-Wächter nicht mehr).

## Tests

```bash
node --test "tests/watcher/*.test.mjs"
```

Prüft die Meldungstexte mit `TARGET_NAME`, die Schwelle von Fehlschlägen,
was als Fehlschlag zählt (keine Verbindung, HTTP-Fehler, falsche Nonce,
`ok=0`), die Wiederholung einer gescheiterten Bark-Meldung, eine Antwort
eines älteren `alive.php`, die Prüfung der Konfiguration und die
Rechteprüfung als root (curl, flock, sleep, id und stat sind dabei
Attrappen – es gibt keinen Netzzugriff).
