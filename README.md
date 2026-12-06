# BOSS-925 Alarm-Wächter → Bark (iOS Critical Alerts)

Ein kleines ESP32-Projekt, das den **potenzialfreien Relaiskontakt eines
Swissphone-Ladegeräts** überwacht. Steckt ein **BOSS 925** im Ladegerät und
empfängt eine Alarmierung, schließt der Kontakt für einige Sekunden. Der ESP32
erkennt das und schickt über den Dienst **Bark** einen **lauten Critical Alert**
auf die iPhones aller Empfänger – **auch wenn das Handy stumm ist oder „Nicht
stören" aktiv ist.**

> ⚠️ **WICHTIG – nur ZUSATZ, kein Ersatz!**
> Diese Box ist eine **zusätzliche** Alarmierung. Sie ersetzt **NICHT** den
> Funkmelder. Verlasse dich für die Einsatzalarmierung immer auf den offiziellen
> Melder. Diese Lösung kann ausfallen (WLAN weg, Strom weg, Internet weg,
> Bark-Server-Störung, iPhone-Einstellung falsch). Sie ist ein nettes
> „Sicherheitsnetz", mehr nicht.

---

## Inhaltsverzeichnis
1. [Wie funktioniert das Ganze? (in einfachen Worten)](#1-wie-funktioniert-das-ganze)
2. [Teileliste (was du kaufen musst)](#2-teileliste)
3. [Verkabelung](#3-verkabelung)
4. [Bark auf dem iPhone einrichten](#4-bark-auf-dem-iphone-einrichten)
5. [Software vorbereiten: `config.h`](#5-software-vorbereiten-configh)
6. [Flashen – Variante A: Arduino IDE (einfachster Einstieg)](#6-flashen--variante-a-arduino-ide)
7. [Flashen – Variante B: PlatformIO (Kommandozeile)](#7-flashen--variante-b-platformio)
8. [Testen](#8-testen)
9. [Was die Einstellungen bedeuten](#9-was-die-einstellungen-bedeuten)
10. [Heartbeat: der „ich lebe noch"-Ping](#10-heartbeat-der-ich-lebe-noch-ping)
11. [Dashboard: Fernüberwachung und manueller Test](#11-dashboard-fernüberwachung-und-manueller-test)
12. [Troubleshooting (wenn etwas nicht klappt)](#12-troubleshooting)
13. [Sicherheit & offene Punkte (TODO)](#13-sicherheit--offene-punkte-todo)

---

## 1. Wie funktioniert das Ganze?

Stell dir eine Kette aus vier Gliedern vor:

```
 [BOSS-925 im Lader]  -->  [Relaiskontakt im Lader]  -->  [ESP32]  -->  [Bark / iPhones]
   empfängt Alarm          schließt 2 Drähte           merkt das      lauter Alarm-Ton
```

1. **Der Melder** (BOSS 925) steckt im Ladegerät und empfängt wie gewohnt seinen
   Funkalarm.
2. **Das Ladegerät** hat einen eingebauten **Relaiskontakt**. Das ist im Grunde
   ein **Schalter**, der bei Alarm kurz **zwei Drähte verbindet** (er „schließt").
   „Potenzialfrei" / „trockener Kontakt" heißt: Da kommt **kein Strom** raus, es
   ist nur ein Schalter ohne eigene Spannung – ungefährlich für den ESP32.
3. **Der ESP32** (ein kleiner WLAN-Mikrocontroller) hat einen seiner Pins so
   eingestellt, dass er merkt, wenn dieser Schalter schließt.
4. Sobald der Kontakt **mindestens 0,3 Sekunden** geschlossen ist, schickt der
   ESP32 über WLAN/Internet eine Nachricht an den **Bark-Dienst**, und der löst
   auf den iPhones den lauten Alarm aus.

Mehr „Magie" steckt nicht dahinter. Es wird **kein Funk dekodiert** – der ESP32
„hört" nur, ob der Schalter im Lader auf oder zu ist.

Optional gibt es zusätzlich ein kleines **Dashboard** auf einem Server im
Internet (Abschnitt 11). Die Box bleibt dabei weiterhin **outbound-only**: Sie
pusht Status zum Server und pollt dort auf manuelle Befehle. Das Dashboard ist nur Überwachung und manueller Test/Trigger; der
eigentliche Bark-Alarmweg funktioniert unabhängig davon weiter.

---

## 2. Teileliste

| Teil | Beschreibung | ca. Preis |
|------|--------------|-----------|
| **ESP32 DevKit (WROOM-32)** | Der Mikrocontroller mit WLAN. „DevKit" = fertige Platine mit USB-Buchse. | 6–12 € |
| **USB-Kabel + 5 V/1 A Netzteil** | Stromversorgung (z. B. altes Handy-Ladegerät). | vorhanden / 5 € |
| **5-poliger DIN-Stecker, 180°, männlich** | Passt in die DIN-Buchse des Swissphone-Laders (LGRA-Familie, z. B. beim BOSS-925). Bestellbegriff: „DIN-Stecker 5-polig 180° Lötversion". | 1–3 € |
| **2 Dupont-/Litzendrähte** | Verbinden DIN-Stecker mit dem ESP32. | Cent-Beträge |
| optional: kleines Gehäuse | Damit alles geschützt ist. | 5–10 € |

> Du brauchst **keinen** Lötkolben zwingend, aber ein klein wenig Löten am
> DIN-Stecker macht die Verbindung zuverlässiger. Wer gar nicht löten will, nimmt
> einen **5-poligen DIN-Stecker mit Schraubklemmen** (~5 €, Bestellbegriff
> „DIN-Stecker 5-polig Schraubklemme") und klemmt die Drähte nur fest.
>
> ⚠️ **Anderer Lader?** Der **5-polige DIN** gilt für die **LGRA-Familie** (LGRA /
> LGRA-Expert / LGRA Pro), in der der BOSS-925 steckt. **Neuere s.QUAD-Lader** nutzen
> dagegen einen **6-poligen Mini-DIN** (klein, wie ein alter PS/2-Stecker) – dann
> brauchst du den passenden 6-pol-Mini-DIN-Stecker. Der Relaiskontakt liegt aber auch
> dort auf **Pin 1 + Pin 3**, die Verdrahtung unten bleibt also gleich.

---

## 3. Verkabelung

Der Lader (Swissphone **LGRA-Familie**, in der der BOSS-925 steckt) gibt den
Relaiskontakt an der **5-poligen DIN-Buchse** auf **Pin 1 und Pin 3** aus. Diese
beiden Pins werden bei Alarm intern verbunden. Der Kontakt schließt, sobald
**Melder im Lader steckt + Netzstecker dran + Alarm empfangen** – je nach
Einstellung für ca. 10 s oder bis zur Quittierung am Melder.

**So verdrahtest du es:**

| DIN-Pin (Lader) | geht an ESP32 |
|-----------------|---------------|
| **Pin 1** | **GND** (Minus / Masse) |
| **Pin 3** | **GPIO27** |

```
   Swissphone-Lader (DIN-Buchse)             ESP32 DevKit
   ┌───────────────────────────┐
   │  Pin 1  ──────────────────┼──────────►  GND
   │  Pin 3  ──────────────────┼──────────►  GPIO27
   └───────────────────────────┘
        (potenzialfreier Kontakt,
         schließt bei Alarm)
```

> 🔧 **Welche zwei Stifte nimmst du?** Welcher der beiden „Pin 1" und welcher
> „Pin 3" heißt, ist **egal** – es ist ein potenzialfreier Relaiskontakt, kein Plus/
> Minus. Du musst nur die **richtigen zwei von fünf** Stiften erwischen, denn an der
> Buchse liegen auch **Pin 2 = Masse** und **Pin 4 = Versorgungsspannung** (da darf
> der ESP32 **nicht** dran!). **Sicherer Weg:** Multimeter auf
> **Durchgangsprüfung (Piepton)**, am Lader einen **Probealarm** auslösen – die zwei
> Pins, zwischen denen es genau dann piept, sind dein Relaiskontakt. Diese beiden an
> GND und GPIO27 (Reihenfolge beliebig) – fertig.

**Warum funktioniert das ohne weitere Bauteile?**
Der ESP32-Pin ist im Programm als `INPUT_PULLUP` eingestellt. Das bedeutet: Ein
winziger interner Widerstand zieht den Pin im Ruhezustand auf **HIGH** (Plus).
Schließt der Relaiskontakt, wird GPIO27 mit GND verbunden und damit auf **LOW**
(Minus) gezogen. **LOW = Alarm.** Genau das wertet die Firmware aus
(`ACTIVE_LOW = true`).

> 🔌 **Strom:** Den ESP32 einfach per USB ans 5-V-Netzteil. Fertig.
>
> ⚠️ **Welche Pins gehen NICHT?** GPIO34–39 können **keinen** internen Pull-up und
> dürfen hier nicht verwendet werden. **GPIO27** ist ideal (kein „Strapping-Pin",
> der beim Booten stört). Andere gute Pins: 25, 26, 32, 33. Den Pin kannst du in
> `config.h` über `RELAY_PIN` ändern.
>
> 🔎 **Lötbrücke im Lader:** Je nach Einstellung im Ladegerät schließt der Kontakt
> entweder **ca. 10 s** oder **bis zur Quittierung am Melder**. Beides ist für
> dieses Projekt in Ordnung – die Firmware reagiert auf die steigende Flanke und
> hat danach einen 5-Minuten-Cooldown.

---

## 4. Bark auf dem iPhone einrichten

**Bark** ist eine kostenlose App + Dienst, mit dem man von „irgendwo" eine
Push-Nachricht an ein bestimmtes iPhone schicken kann. Jedes iPhone bekommt einen
eigenen geheimen **Device-Key** (eine zufällige Zeichenfolge). Wer den Key kennt,
kann diesem iPhone eine Nachricht schicken.

**Schritt für Schritt – auf JEDEM Empfänger-iPhone:**

1. **App installieren:** „**Bark – Customed Notifications**" aus dem App Store.
2. **App öffnen.** Sie zeigt oben eine Beispiel-URL an, z. B.
   `https://api.day.app/AbCdEf123456/...`. Der Teil **`AbCdEf123456`** ist der
   **Device-Key** dieses iPhones. Diesen Key brauchst du gleich für `config.h`.
   (Über den Kopier-Button bekommst du ihn sauber.)
3. **„Kritische Hinweise" erlauben (GANZ WICHTIG!):**
   Nur damit kommt der Alarm auch durch, wenn das iPhone **stumm** ist oder
   **„Nicht stören"** an ist.
   - iPhone-**Einstellungen** → **Mitteilungen** → in der App-Liste **Bark** suchen.
   - Den Schalter **„Kritische Hinweise"** (engl. *Critical Alerts*) **einschalten.**
   - Falls iOS beim ersten kritischen Alarm nachfragt: **erlauben**.
4. **Testen direkt in der App:** Bark hat einen „Test"-Knopf, der eine
   Beispiel-Nachricht schickt. Kommt sie an, funktioniert die App-Seite.

> Wiederhole das für **jede Person**, die alarmiert werden soll. Sammle alle
> Device-Keys – sie kommen gleich in die `config.h`.

### 4a. Alarm-Ton `alarm_fw` auf JEDEM iPhone installieren (PFLICHT)

Dieses Projekt benutzt als Alarmton den eigenen, langen Ton **`alarm_fw`**
(eingestellt in `config.h` über `ALARM_SOUND`). Damit der Alarm bei jedem
Empfänger **laut und ~30 Sekunden lang** klingelt, muss die Tondatei in der
**Bark-App auf JEDEM Empfänger-iPhone** importiert sein. Fehlt sie, spielt Bark
nur einen kurzen Standardton ab.

Die fertige Datei liegt im Projekt: **`alarm_fw.caf`** (im Wurzelverzeichnis,
auch im GitHub-Repo, **28 s** lang). **Nimm die `.caf`, nicht die `.mp3`:**
`alarm_fw.mp3` ist mit gut 30,4 s minimal zu lang für das iOS-Limit (siehe
unten) – iOS spielt dann statt der Sirene nur den Standardton. Wer die MP3
schon importiert hat, ersetzt sie in Bark durch die `.caf`.

**So bekommst du sie auf jedes iPhone und in Bark:**

1. **Datei aufs iPhone bringen** – ein Weg genügt:
   - Im **Safari** auf dem iPhone die Datei im GitHub-Repo öffnen
     (`alarm_fw.caf` → „Download"), **oder**
   - per **AirDrop** / **iMessage** / **E-Mail** an das iPhone schicken.
2. **In Bark importieren:** Die Datei antippen → **Teilen-Symbol** (Quadrat mit
   Pfeil nach oben) → in der App-Liste **„Bark"** wählen bzw. **„In Bark öffnen / In
   Bark importieren"**. Alternativ in der Bark-App unten **„Settings/Einstellungen"
   → „Sounds"** → Ton hinzufügen.
3. **Prüfen:** In Bark unter **Sounds** sollte **`alarm_fw`** jetzt in der Liste
   stehen (antippen = Vorhören).

> ⏱️ **Wichtig:** iOS erlaubt für Mitteilungstöne **maximal 30 Sekunden** Länge –
> ist ein Ton auch nur knapp länger, spielt iOS stattdessen den Standardton.
> `alarm_fw.caf` (28 s) hält das ein, `alarm_fw.mp3` (~30,4 s) **nicht**. Eigene
> Töne also deutlich unter 30 s halten.
>
> 💡 **Alternative ohne Import:** Wer sich den Import sparen will, trägt in `config.h`
> einen der **eingebauten** Bark-Töne ein (z. B. `multiwayinvitation` – ein langer
> Klingelton, oder `alarm`, `bell`). Diese sind auf jedem iPhone sofort verfügbar,
> klingen aber weniger nach „Sirene".

> **Eigener Server (optional):** Bark kann man auch selbst hosten. Dann trägst du
> in `config.h` bei `BARK_HOST` deine eigene Adresse ein (ohne `/` am Ende). Für
> den Anfang ist der öffentliche Server `https://api.day.app` völlig ausreichend.

---

## 5. Software vorbereiten: `config.h`

Alle Werte, die **du** anpassen musst, stehen in **einer einzigen Datei**:
`boss925_alarm_bark/config.h`.

Diese Datei ist absichtlich **nicht** im Projekt enthalten (sie enthält ja deine
Passwörter). Es gibt stattdessen eine **Vorlage** namens `config.example.h`.

**So legst du deine `config.h` an:**
- Kopiere `config.example.h` und nenne die Kopie `config.h` (im selben Ordner).
  - PlatformIO/Terminal: `cp boss925_alarm_bark/config.example.h boss925_alarm_bark/config.h`
  - In der Arduino IDE die Datei einfach im selben Ordner als `config.h` speichern.
- Danach die Platzhalter in `config.h` durch deine echten Werte ersetzen (WLAN,
  Bark-Keys usw.). `config.h` ist per `.gitignore` ausgeschlossen und landet
  **nicht** im Git – deine Zugangsdaten bleiben lokal.

**Was du mindestens ausfüllen musst:**

```c
#define WIFI_SSID       "DEIN_WLAN_NAME"      // Name deines WLANs
#define WIFI_PASSWORD   "DEIN_WLAN_PASSWORT"  // WLAN-Passwort

static const char* BARK_KEYS_ALARM[] = {
  "KEY_PERSON_1",     // Device-Key von iPhone 1
  "KEY_PERSON_2",     // Device-Key von iPhone 2  (Komma nicht vergessen!)
  // ... bis zu 10
};

#define BARK_KEY_STATUS "DEIN_EIGENER_KEY"     // nur DEIN iPhone (leise Status-Pings)
```

> 📋 `BARK_KEYS_ALARM` ist seit der Dashboard-Empfängerverwaltung nur noch die
> **Startliste** für den allerersten Boot. Sobald im Dashboard Empfänger
> gepflegt sind, übernimmt der ESP32 diese Liste automatisch und dauerhaft
> (siehe Abschnitt 11).

> 💡 Die geschweiften Klammern `{ }` und die Anführungszeichen `" "` müssen genau
> so stehen bleiben. Jeder Key kommt in `"..."`, danach ein **Komma**. Zeilen mit
> `//` am Anfang sind „auskommentiert" = ausgeschaltet.
>
> 🔐 **Sicherheit:** Behandle die Bark-Keys wie Passwörter – wer einen Key kennt,
> kann diesem iPhone Nachrichten schicken. Trage sie nur in deine lokale `config.h`
> (bzw. ins Dashboard) ein und teile sie nicht öffentlich. Landet ein Key doch
> einmal in falschen Händen, erstelle in der Bark-App einen neuen und ersetze ihn.

**Optional für das Dashboard** – **ohne eigenen Server** unbedingt
`REMOTE_MONITOR_ENABLED false` setzen: Steht in `REMOTE_BASE_URL` noch ein
Platzhalter oder eine fremde Adresse, könnte deren Besitzer über das
Poll-Protokoll Alarme auslösen oder die Empfängerliste ersetzen.
`REMOTE_BASE_URL` ist die öffentliche Adresse des Dashboards plus `/api`
(`public_base_url` in `config.toml` des Servers plus `api`, hier
`https://alarm.tunero.dev/api`).

```c
#define REMOTE_MONITOR_ENABLED true
#define REMOTE_BASE_URL        "https://<Server>/api"
#define REMOTE_MACHINE_TOKEN   "DEIN_LANGER_ZUFAELLIGER_TOKEN"
#define REMOTE_DEVICE_ID       "boss925-01"
#define FW_BUILD_MARKER        "boss925-monitor-2026-07-07"
```

`REMOTE_MACHINE_TOKEN` ist ein anderes Geheimnis als deine Bark-Keys. Auf dem
Server steht davon nur der SHA-256-Hash in `config.toml`
(`machine_token_sha256`, Vorlage `server/config.example.toml`).

`REMOTE_DEVICE_ID` kannst du zusätzlich in `config.toml` als `box_device_id`
eintragen (optional, gleicher Wert). Dann zählen für Online-Anzeige,
Offline-Wächter und Demo-Sicherung nur die Status-Pushs **dieser** Box, und nur
sie bekommt Befehle (TEST, DEMO-ALARM). Ein Bastel- oder Ersatz-ESP32 mit
demselben Token wird weiter angenommen, aber nur als Hinweis „fremdes Board
meldet sich" geführt – ohne den Eintrag könnte ein weiter pushendes
Bastel-Board den Ausfall der echten Box verdecken. Leer gelassen zählt wie
bisher jeder Push mit dem Token; melden sich dann mehrere Boards, warnt das
Dashboard.

---

## 6. Flashen – Variante A: Arduino IDE

„Flashen" = das Programm auf den ESP32 übertragen.

**Vor jedem Flashen kurz prüfen** (gilt auch für Variante B):

- `config.h`: `REMOTE_BASE_URL` = öffentliche Adresse des Dashboards plus
  `/api` (hier `https://alarm.tunero.dev/api`) – **nicht** mehr die alte
  NAS-Adresse; `REMOTE_MACHINE_TOKEN` und `REMOTE_DEVICE_ID` unverändert.
- Vom PC: `bash server/check.sh public https://alarm.tunero.dev` – `esp32-ua`
  und `tls12` müssen `PASS` sein (so spricht die Box den Server an).
- Danach: Im Zugriffsprotokoll des Servers (`journalctl -u fw-alarm`) stehen
  `status.php`/`poll.php` ohne `bridge=1`; die Box-Pfade der Brücke fallen
  dann weg (`nas_bridge/README.md`, „Nach dem Flashen der Box“).

1. **Arduino IDE installieren** (Version 2.x) von arduino.cc.
2. **ESP32-Unterstützung hinzufügen:**
   - **Datei → Einstellungen** → Feld „Zusätzliche Boardverwalter-URLs":
     `https://espressif.github.io/arduino-esp32/package_esp32_index.json`
   - **Werkzeuge → Board → Boardverwalter…** → nach „**esp32**" suchen → von
     Espressif **installieren**. Getestet ist die Firmware mit Version
     **2.0.17** (dieselbe, die PlatformIO verwendet, siehe Abschnitt 7); 3.x
     sollte ebenfalls bauen, ist aber nicht getestet.
3. **Projekt öffnen:** Doppelklick auf
   `boss925_alarm_bark/boss925_alarm_bark.ino`. Die IDE öffnet automatisch auch
   die `config.h` als Tab.
4. **Board wählen:** **Werkzeuge → Board → ESP32 Arduino → „ESP32 Dev Module".**
5. **Port wählen:** ESP32 per USB anstecken. **Werkzeuge → Port** → den neuen
   COM-Port (Windows) bzw. `/dev/cu.*` (Mac) auswählen.
   - *Windows erkennt nichts?* Dann fehlt der USB-Treiber (CP210x oder CH340) –
     siehe [Troubleshooting](#12-troubleshooting).
6. **Hochladen:** Auf den **Pfeil-Knopf (→)** oben links klicken. Beim ersten Mal
   muss man manchmal beim Erscheinen von „Connecting…" kurz den **BOOT**-Taster
   am ESP32 gedrückt halten.
7. **Serielle Ausgabe ansehen:** **Werkzeuge → Serieller Monitor**, rechts unten
   **115200 Baud** einstellen. Du solltest den Selbsttest-Text sehen.

---

## 7. Flashen – Variante B: PlatformIO

Für alle, die lieber die Kommandozeile nutzen (oder VS Code).

1. **VS Code** installieren, darin die Erweiterung **„PlatformIO IDE"**.
2. Projektordner `FW_Alarm` in VS Code öffnen.
3. ESP32 per USB anstecken.
4. Im Terminal (im Projektordner):

```bash
pio run                 # kompilieren (Test, ob alles baut)
pio run -t upload       # auf den ESP32 flashen
pio device monitor      # serielle Ausgabe ansehen (115200 Baud)
```

PlatformIO lädt die ESP32-Toolchain beim ersten `pio run` automatisch herunter.
Externe Libraries sind **keine** nötig. Die Plattform-Version ist in
`platformio.ini` fest eingetragen (`espressif32@7.0.1` = Arduino-ESP32-Core
**2.0.17**, damit getestet) – ein späteres Plattform-Update zieht so nicht
unbemerkt einen anderen Core.

---

## 8. Testen

**A) Ohne Lader – „Schalter von Hand simulieren":**
Verbinde kurz mit einem Stück Draht **GPIO27 mit GND** (das macht genau das, was
der Relaiskontakt tut). Halte die Verbindung ca. **1 Sekunde**.
→ Im seriellen Monitor erscheint `>>> ALARM erkannt …`, und auf den iPhones
sollte der laute Alarm losgehen.

**B) Mit Lader:**
Manche Swissphone-Lader haben einen **Test-/Probealarm**. Wenn der Melder
korrekt steckt und der Lader auslöst, schließt der Kontakt und der ESP32
alarmiert.

**Was du beim Start sehen solltest (serieller Monitor):**
```
BOSS-925 Alarm-Wächter startet...
Firmware boss925-monitor-2026-11-15 Nov 15 2026 12:00:00, Arduino-ESP32-Core 2.0.17, Neustart-Grund: poweron
Empfaengerliste aus config.h uebernommen: 2 Keys.
Watchdog aktiv (60 s).
Zeit synchronisiert: 14:23:05
=== SELBSTTEST ===
Eingang Pin 27, ACTIVE_LOW=ja, aktueller Stand: offen (Ruhe)
Alarm-Empfänger: 2 (Listen-Version 0, 0 = config.h-Startliste)
WLAN: verbunden
IP-Adresse: 192.168.x.x
=== SELBSTTEST ENDE ===
```
Kurz danach (die Box prüft zuerst den Relaiskontakt) kommt auf **dein** iPhone
eine leise Nachricht „Alarm-Wächter online".

---

## 9. Was die Einstellungen bedeuten

Alle in `config.h`:

| Einstellung | Bedeutung |
|-------------|-----------|
| `WIFI_SSID` / `WIFI_PASSWORD` | Dein WLAN-Zugang. |
| `BARK_HOST` | Bark-Server. Standard `https://api.day.app`. Eigener Server möglich. |
| `BARK_KEYS_ALARM[]` | Startliste der Empfänger-Keys für den allerersten Boot; danach ist die im Dashboard gepflegte Liste führend (Abschnitt 11). |
| `BARK_KEY_STATUS` | Nur dein Key für leise Status-/Heartbeat-Pings. |
| `ALARM_TITLE` / `ALARM_BODY` | Überschrift und Text des Alarms. |
| `ALARM_SOUND` | Bark-Soundname (z. B. `alarm`, `alarm_fw`, `bell`). |
| `ALARM_VOLUME` | 0–10, nur bei kritischem Alarm wirksam. |
| `ALARM_CALL` | `true` = Ton wiederholt sich ~30 s (`call=1`). |
| `RELAY_PIN` | Eingangs-Pin (Standard 27). |
| `ACTIVE_LOW` | `true` = Kontakt gegen GND, LOW = Alarm (interner Pull-up). `false` = Kontakt gegen 3,3 V, HIGH = Alarm (die Firmware schaltet dann den internen Pull-down ein). |
| `RELAY_PIN2_ENABLED` / `RELAY_PIN2` | Optionaler zweiter Eingang als Reserve. |
| `DEBOUNCE_MS` | Wie lange der Kontakt mind. zu sein muss (Standard 300 ms). |
| `COOLDOWN_MS` | Mindestabstand zwischen zwei Alarmen (Standard 5 min). |
| `REARM_OPEN_MS` | Kontakt muss nach einem Alarm erst so lange **offen** gewesen sein, bevor ein neuer Alarm möglich ist (Standard 2 s). Verhindert Dauerfeuer bei dauerhaft geschlossenem Kontakt. |
| `STUCK_CONTACT_WARN_MS` | Bleibt der Kontakt nach einem Alarm so lange zu (Standard 30 min), bekommst du eine leise „Kontakt klemmt?"-Warnung – und sobald er wieder offen ist, eine leise Entwarnung. |
| `BARK_MAX_TRIES` | Sende-Versuche pro Key bei Netzfehler (Standard 3). |
| `ALARM_RETRY_MS` / `ALARM_RETRY_GIVEUP_MS` | Nachsenden: War WLAN/Internet beim Alarm weg, wird jede Minute erneut versucht, bis alle Empfänger versorgt sind – nach 15 min wird aufgegeben (und du bekommst eine Warnung). Scheitern zwei Empfänger hintereinander am Netz, bricht die Runde ab und läuft in der nächsten weiter. Lehnt Bark einen Key ab (HTTP 400/401/403/404), während andere Empfänger in derselben Runde durchkommen, gibt die Box ihn sofort auf und warnt dich (Key nur maskiert). Lehnt Bark dagegen ALLE ab (Störung bei Bark), versucht sie es weiter wie bei einem Netzfehler. |
| `STATUS_RETRY_MS` | Warnungen an dich (Zustellung unvollständig, Kontakt klemmt, Liste übernommen …) gelten erst als erledigt, wenn Bark sie angenommen hat; sonst neuer Versuch nach dieser Zeit (Standard 5 min). |
| `WIFI_RECONNECT_MS` | Bei WLAN-Abbruch verbindet der ESP32 zuerst selbst neu; erst nach dieser Zeit ohne Verbindung baut die Firmware sie hart neu auf (Standard 60 s). |
| `HEARTBEAT_*` | Täglicher „ich lebe noch"-Ping (siehe unten), inkl. Wiederholung nach Fehlversuch (`HEARTBEAT_RETRY_MS`). |
| `NTP_*` | Holt die Uhrzeit aus dem Internet (für Zeitstempel & Heartbeat-Uhrzeit). |
| `REMOTE_*` | Optionales Dashboard (`REMOTE_BASE_URL` = öffentliche Adresse des Dashboards plus `/api`): Status-Push, Command-Polling, kurze Timeouts und Backoff (Status-Push mit eigenem Backoff). `REMOTE_ACK_MAX_TRIES`: so viele Fehlversuche, dann wird eine Befehls-Quittung verworfen (Standard 10). `KEY_SYNC_REJECT_BACKOFF_MS`: Pause nach einer verworfenen Empfängerliste (Standard 60 s). |
| `FW_BUILD_MARKER` | Frei wählbare Kennung, die im Dashboard angezeigt wird (z. B. Datum/Version des Flashs); die Firmware hängt automatisch Datum und Uhrzeit des Kompilierens an. |
| `WDT_*` | Hardware-Watchdog: startet den ESP32 neu, falls er hängt. Mindestens 60 s (kleinere Werte hebt die Firmware an, weil ein einzelner HTTPS-Versuch im ungünstigsten Fall knapp 50 s dauern kann). Eine offene Alarm-Zustellung läuft nach dem Neustart weiter. |

---

## 10. Heartbeat: der „ich lebe noch"-Ping

Einmal am Tag (Standard: **8:00 Uhr**, einstellbar über `HEARTBEAT_HOUR`) schickt
die Box **nur an dich** eine leise Nachricht „System läuft". Damit weißt du, dass
die Box **Strom hat, im WLAN ist und das Internet erreicht.**

> 📭 **Kommt der tägliche Ping NICHT?** → Geh zur Box und prüfe:
> Strom da? WLAN/Router okay? Internet okay? Im Zweifel ESP32 kurz vom Strom
> trennen und wieder anstecken.

**Noch sicherer (optionaler externer „Totmann-Schalter"):**
Der Heartbeat sagt dir nur etwas, wenn die Box **noch funktioniert**. Fällt sie
komplett aus, kommt logischerweise **gar nichts** – und du müsstest das aktive
Fehlen bemerken. Profis lösen das mit einem **„Dead Man's Switch"-Monitor**: ein
externer Dienst, der **dich** alarmiert, wenn der erwartete Ping **ausbleibt**.

> ✅ **Schon eingebaut, wenn du das Dashboard nutzt:** Der Offline-Wächter im
> Server (`fw-alarm` prüft jede Minute) meldet dir
> **einmal** leise per Bark, wenn die Box zu lange keinen Status mehr gepusht hat –
> und **einmal**, wenn sie wieder da ist. Fällt der Server selbst aus, meldet
> das der **Außen-Wächter** ([`cloud_watcher/`](cloud_watcher/README.md); er
> läuft als DSM-Aufgabe auf dem NAS zu Hause und prüft den Server alle
> 5 Minuten von außen; Server und NAS überwachen sich gegenseitig).
> Die Box zusätzlich direkt bei einem externen Dienst zu überwachen, bleibt
> optional (siehe [TODO](#13-sicherheit--offene-punkte-todo)).

### 10a. Wöchentlicher Probealarm der ILS = automatischer Wochentest

Ein **Probealarm der Leitstelle** (Mittwoch ~19 Uhr) alarmiert deinen Melder
genauso wie ein echter Einsatz – der Relaiskontakt im Lader schließt also auch
dabei, und die Box sendet **den vollen Alarm an alle**.

Das ist **Absicht**: Der wöchentliche Probealarm testet damit automatisch die
**komplette Kette** (Melder → Relais → ESP32 → WLAN → Bark → iPhones) – ein viel
stärkerer Nachweis als der reine Heartbeat. Kommt am Probealarm-Tag der Alarm
**nicht**, weißt du sofort, dass etwas in der Kette klemmt.

Alle Empfänger sollten also wissen: **Der Alarm zur wöchentlichen Probezeit ist
der Test.**

**Damit der Wochentest nicht jedes Mal erschreckt**, geht ein Alarm, den die Box
im Probealarm-Fenster erkennt, mit **halber Lautstärke** raus (`volume=5` statt
`volume=10`). Alles andere bleibt gleich: gleicher Text, gleicher Ton, weiterhin
`level=critical`, also weiterhin durch Stummschalter und Fokus hindurch. Das
Fenster steht in `config.h`:

| Wert | Standard | Bedeutung |
|---|---|---|
| `PROBE_WEEKDAY` | `3` | 0 = So, 1 = Mo … 6 = Sa. `-1` = jeden Tag |
| `PROBE_WINDOW_START_MIN` | `18*60 + 55` | Fensterbeginn 18:55 |
| `PROBE_WINDOW_END_MIN` | `19*60 + 5` | Fensterende 19:05 (einschließlich) |
| `PROBE_ALARM_VOLUME` | `5` | Lautstärke im Fenster (0–10) |

Drei Sicherungen sind bewusst eingebaut:

- **Nur am Probealarm-Wochentag.** Ein echter Einsatzalarm am Dienstag um 19:00
  kommt mit voller Lautstärke.
- **Nur mit gültiger NTP-Uhrzeit.** Weiß die Box nicht, wie spät es ist, alarmiert
  sie laut. Im Zweifel lieber zu laut als zu leise.
- **Die Lautstärke wird im Moment der Erkennung festgelegt**, nicht beim Senden.
  Ein Alarm um 19:04, der wegen WLAN-Ausfall erst um 19:20 nachgesendet wird,
  bleibt ein leiser Probealarm – und umgekehrt.

Der **manuell im Dashboard ausgelöste REAL ALARM ist immer laut**, auch im
Fenster: Den löst ein Mensch bewusst aus, das ist nie der Probealarm.
Stummgeschaltete Empfänger (Arbeitsmodus, siehe unten) bleiben unabhängig davon
bei ihrer eingestellten Stumm-Lautstärke (Standard 0 = lautlos).

---

## 11. Dashboard: Fernüberwachung und manueller Test

Das Dashboard ist ein einzelnes Go-Programm, `fw-alarm` (Quelltext unter
`cmd/` und `internal/`, die Oberfläche unter `web/` ist ins Programm
eingebettet). Es braucht keine Datenbank, kein Docker und keinen Webserver
davor; es läuft auf einem kleinen Linux-Server hinter einem Cloudflare
Tunnel (Einrichtung, Einspielen, Sicherung: `server/README.md`), hier unter
`https://alarm.tunero.dev/`. Das NAS zu Hause hält keine Daten des
Dashboards mehr: Es reicht die Aufrufe der Box weiter, bis sie mit der neuen
`REMOTE_BASE_URL` geflasht ist, und alte Kurzbefehl-Links
(`nas_bridge/README.md`), und es ist der Außen-Wächter
(`cloud_watcher/README.md`). (Bis 11/2026 lief das
Dashboard als PHP auf dem NAS, bis 03.12.2026 als PHP auf dem Server; der
PHP-Code steht nur noch in der Git-Geschichte.) Bei jedem Push prüft GitHub
(`.github/workflows/ci.yml`) das Programm – gofmt, `go mod tidy -diff`,
`go vet`, staticcheck, govulncheck, `go test -race` und den Bau für
`linux/arm64` und `windows/amd64` –, lässt die Server-Tests unter
`tests/backend/` gegen das gebaute Programm und die Node-Tests unter
`tests/dashboard/`, `tests/server/`, `tests/watcher/` und `tests/bridge/`,
die Ende-zu-Ende-Szenarien im Browser (`tests/dashboard/e2e/`) laufen und
baut die Firmware (PlatformIO mit Core 2.0.17, `arduino-cli` mit Core 3.x);
auf dem PC
prüft `bash tools/check-go.sh` das Programm (gofmt, `go mod tidy -diff`,
`go vet` auch für `linux/arm64`, staticcheck, govulncheck, `go test` ohne
Race-Detektor) und `bash tools/test-go.sh` die Server-Tests.

Funktionen:

- Status-Push vom ESP32 an `api/status.php`: WLAN, RSSI, IP, Uptime, Kontaktstand,
  ISR-Latch, offener Alarm samt Empfänger-Fortschritt, Heartbeat-Ergebnis,
  Cooldown/Wiederbewaffnung, Klemm-Warnung, Firmware-Kennung (mit
  Kompilier-Zeitpunkt) und Core-Version, Alarmzähler und -quelle
  (Relais/DEMO-Alarm), „Zustellung aufgegeben“ sowie freier Speicher samt
  größtem freien Block.
- Command-Polling über `api/poll.php`: `TEST` läuft über den ESP32 (wartet auf
  dessen Poll) und sendet eine leise Bark-Nachricht nur an `BARK_KEY_STATUS` –
  damit wird die halbe Kette (WLAN, Anbindung an den Server, Bark-Versand vom ESP32)
  mitgetestet.
- `REAL ALARM` wird dagegen **direkt vom Server** per Bark Critical Alert an alle
  Empfänger gesendet – bewusst ohne Umweg über den ESP32, denn manuell
  alarmieren muss man vor allem dann, wenn die ESP32-Kette gerade klemmt.
- `ENTWARNUNG (Fehlalarm)`: schickt allen Empfängern ebenfalls einen **Critical
  Alert** („Der letzte Alarm war ein FEHLALARM“) – aber mit einem **kurzen,
  normalen Ton** (`bark_false_alarm_sound`, Standard `glass`) statt des
  Alarmtons und ohne Ton-Wiederholung (`call=1`). Absichtlich critical: Wer
  schon zum Einsatz aufgebrochen ist, muss die Entwarnung genauso sicher
  mitbekommen wie den Alarm – also auch durch Stummschalter und Fokus hindurch.
  Wer im **Arbeitsmodus** (stumm) steht, bekommt die Entwarnung mit derselben
  Stumm-Lautstärke wie den Alarm.
- `DEMO-ALARM über die Box` (nur im Demo-Modus sichtbar): löst den Alarm über
  die **komplette** ESP32-Kette aus (Poll → Alarm-Zustandsmaschine → Bark),
  geht dank Demo-Modus aber nur an den Test-Empfänger. Der Server erlaubt den
  Befehl nur, wenn der ESP32 die Demo-Liste nachweislich übernommen hat und
  online ist. Der Demo-Alarm setzt keinen Cooldown: Ein echter Relaisalarm
  geht danach sofort durch und hat während der Demo-Zustellung Vorrang.
- **Empfängerverwaltung im Dashboard**: Bark-Keys lassen sich im Bereich
  „Empfänger“ hinzufügen und löschen. Die Liste ist versioniert und gilt
  für beide Alarmwege; der ESP32 sieht die Version bei jedem Poll, holt sich
  Änderungen automatisch über `api/keys.php` und speichert sie dauerhaft im
  NVS-Flash (übersteht Reboot und Ausfall des Servers). Ändern sich dabei die Empfänger
  selbst, meldet er das mit einer leisen Statusmeldung (reine Stumm-Wechsel
  laufen still). `BARK_KEYS_ALARM` in `config.h` ist nur noch die
  Startliste für den allerersten Boot; sobald die Dashboard-Liste gepflegt ist,
  ist sie führend. Der letzte Empfänger lässt sich nicht löschen.
- Dashboard mit Login, Offline-Anzeige, Aktionsknöpfen (`TEST`, `REAL ALARM`
  und `ENTWARNUNG` – beide mit zusätzlicher Bestätigung und Ergebnis pro
  Empfänger – sowie im Demo-Modus `DEMO-ALARM über die Box`) und einem
  Abbrechen-Knopf für noch nicht abgeholte Befehle.
- **Demo-Modus** (Einstellungen → „Demo-Modus“, nur Admin): leitet **alle**
  Alarme –
  Relaisalarm über den ESP32 und `REAL ALARM` vom Server – auf genau **einen**
  Test-Empfänger aus der gepflegten Liste um, damit du gefahrlos üben kannst.
  Der Alarm ist dabei zeichengenau identisch mit einem echten (gleicher
  Text/Ton/Level), nur die Empfängerliste ist kürzer. Ein Warn-Banner zeigt, ob
  der ESP32 die Demo-Liste schon übernommen hat – **vorher nicht testen**.
- **Optionaler Lese-Benutzer** (`dashboard_readonly_user` in `config.toml`): sieht
  Status und Empfängerliste (Keys maskiert), kann aber weder `TEST` noch
  `REAL ALARM` auslösen und die Liste nicht ändern – die Sperre greift
  serverseitig, nicht nur im Browser.
- **Arbeitsmodus (Stummschaltung pro Empfänger)**: Wer gerade auf der Arbeit ist,
  bekommt den Alarm **leise oder lautlos** (derselbe Critical Alert, nur mit der
  pro Empfänger einstellbaren **Stumm-Lautstärke** 0–10; Standard 0 = lautlos)
  – er bleibt aber in der Liste und **sieht** jeden Alarm
  weiterhin. Umschaltbar im Dashboard (dreiteiliger Schalter
  „Laut | Stumm | Dauerhaft stumm" am Eintrag; beenden = „Laut" wählen) oder per
  persönlichem Kurzbefehl-Link, siehe Abschnitt unten. Sicherheitsnetz: Nach
  der Höchstdauer (im Dashboard unter Einstellungen wählbar: 2, 4, 6, 8, 12,
  16 oder 24 Stunden oder der Wert aus `config.toml`; ohne Auswahl gilt
  `mute_max_seconds` aus `config.toml`, Standard 12 Stunden – ganz
  abschalten lässt sich die Rückschaltung nur dort mit
  `mute_max_seconds = 0`) schaltet der Server automatisch
  zurück auf laut, und der Offline-Wächter erinnert dich max. 1×/Tag, solange
  jemand stumm ist.
- **Dauerhaft stumm** (Stellung „Dauerhaft stumm" des Schalters am Eintrag, nur
  Admin): schaltet
  genau dieses Sicherheitsnetz **für einen einzelnen Empfänger ab** – gedacht für
  längere Abwesenheiten (Schichtdienst, Krankheit, Urlaub), bei denen jemand in
  der Liste bleiben, aber auf unbestimmte Zeit keinen Ton bekommen soll. Die
  Stummschaltung läuft dann **nicht** mehr nach der Höchstdauer aus, sondern gilt, bis
  ein Mensch sie beendet: am Schalter („Laut" wählen – oder „Stumm", dann gilt
  wieder die automatische Rückschaltung) oder über den persönlichen
  Laut-Kurzbefehl der Person. Der Alarm kommt weiterhin als
  Critical Alert an und bleibt auf dem Sperrbildschirm **sichtbar** – niemand
  fällt aus der Alarmierung heraus. In der Liste trägt so ein Eintrag einen
  roten Badge „Dauerhaft stumm"; der Offline-Wächter erinnert zusätzlich
  1×/Woche daran, wer dauerhaft stumm geschaltet ist. Einschalten geht bewusst
  **nur** im Dashboard – der öffentliche Kurzbefehl-Link kann eine dauerhafte
  Stummschaltung nur beenden, nie beginnen.
- **Offline-Wächter** (im Server eingebaut, ein voller Prüf-Lauf alle
  15 Minuten, „Box offline/wieder da“ jede Minute): meldet leise per Bark,
  wenn die Box zu lange keinen Status mehr pusht (und wenn sie wieder da
  ist). Details in `server/README.md`.
- **Außen-Wächter** (optional, `cloud_watcher/`): ein anderer Rechner (heute
  das NAS zu Hause, als DSM-Aufgabe) prüft den Server alle 5 Minuten von außen
  und meldet, wenn er nicht erreichbar ist – das kann der Wächter auf dem
  Server nicht, er fällt ja mit aus. Einrichtung in
  [`cloud_watcher/README.md`](cloud_watcher/README.md).

### Arbeitsmodus per iPhone-Kurzbefehl (automatisch beim Betreten der Arbeit)

Jeder Empfänger kann seinen Eintrag selbst stumm/laut schalten, indem er einen
persönlichen Link aufruft. Den fertigen Link kopierst du als Admin im Dashboard:
Bereich „Empfänger“ → Person antippen → „Kurzbefehl-Link „Stumm““ bzw.
„Kurzbefehl-Link „Laut““ – als Kennung dient ein zufälliger Geheim-Token. Die
Adresse vorne ist `public_base_url` aus `config.toml` des Servers:

```text
https://alarm.tunero.dev/api/mute.php?t=GEHEIM_TOKEN&state=on    (stumm)
https://alarm.tunero.dev/api/mute.php?t=GEHEIM_TOKEN&state=off   (wieder laut)
```

(Die ältere Link-Form `?key=EIGENER_BARK_KEY` funktioniert weiterhin, damit
bestehende Kurzbefehle nicht kaputtgehen. Ebenso Links, die noch auf die
alte NAS-Adresse zeigen – die Brücke auf dem NAS reicht sie weiter,
`nas_bridge/README.md`.)

Ist ein Link in falsche Hände geraten (weitergeleitete Nachricht,
Bildschirmfoto, altes Handy), erzeugst du am Empfänger mit „Neue Links
erzeugen" neue – die bisherigen funktionieren dann sofort nicht mehr.

Das lässt sich auf dem iPhone vollautomatisch machen (App **Kurzbefehle**):

1. Kurzbefehle-App → Reiter **Automation** → **Neue Automation** → **Ankommen**.
2. Ort der Arbeit wählen, **„Sofort ausführen"** aktivieren (sonst fragt iOS jedes Mal nach).
3. Als Aktion **„Inhalte der URL abrufen"** hinzufügen und den `state=on`-Link eintragen.
4. Das Ganze wiederholen mit **„Verlassen"** und dem `state=off`-Link.

Beim Umschalten kommt bewusst **keine** Bestätigungs-Nachricht mehr aufs
iPhone (das störte nur). Ob es geklappt hat, sieht man im Dashboard am
Badge „Stumm bis ~HH:MM" (bzw. „Dauerhaft stumm") am Eintrag; die
**automatische** Rückschaltung nach der eingestellten Höchstdauer
(Standard 12 Stunden; falls die Verlassen-Automation mal nicht auslöst) meldet sich weiterhin –
die passiert ja ohne eigenes Zutun.

Hinweis zur Technik: „Stumm" heißt derselbe Critical Alert wie sonst, nur mit
der im Dashboard pro Person einstellbaren **Stumm-Lautstärke** (0–10, Standard
0 = lautlos; ohne `call=1`-Tonwiederholung) – die Meldung durchbricht also
weiterhin Stummschalter und Fokus-Modi und erscheint prominent auf dem
Sperrbildschirm. Der ESP32 übernimmt jeden Wechsel wie eine Listenänderung beim
nächsten Poll (wenige Sekunden); das Dashboard zeigt stumme Empfänger mit dem
Badge „Stumm bis ~HH:MM" bzw. „Dauerhaft stumm".

Die Dashboard-URL ist die öffentliche Adresse des Servers
(`public_base_url`), hier:

```text
https://alarm.tunero.dev/
```

Die ESP32-API-Basis-URL für `config.h` (`REMOTE_BASE_URL`) ist dieselbe
Adresse plus `api`:

```text
https://alarm.tunero.dev/api
```

Eine Portweiterleitung ist nicht nötig: Der Server ist nur über den
Cloudflare Tunnel erreichbar (`server/README.md`). Bis die Box mit dieser
Adresse geflasht ist, ruft sie noch die alte NAS-Adresse
(`https://<NAS>/fw_alarm/api`) auf, die die Brücke auf dem NAS weiterreicht.

### Design

Das Command-Protokoll ist bewusst kein JSON, sondern ein kleines Textformat:

```text
ok=1
nonce=esp32nonce
id=17
type=TEST
```

Jeder Befehl bekommt auf dem Server eine monotone ID. Der ESP32 schickt pro Poll eine
Nonce, die der Server spiegeln muss; alte Antworten mit falscher Nonce werden
verworfen. Beim Poll wird ein `pending` Befehl sofort und gesichert als
`delivered` markiert; der ESP32 führt nur IDs aus, die größer als die zuletzt im
laufenden Boot gesehene ID sind, und schickt danach eine ACK. Alte oder bereits
ausgelieferte Kommandos werden nicht erneut gesendet. Diese Entscheidung schützt
vor Replay-Doppelalarmen; wenn eine ACK verloren geht, zeigt das Dashboard den
Zustand an, aber der Server feuert denselben Befehl nicht heimlich noch einmal.
Holt der ESP32 einen `pending`-Befehl nicht innerhalb von 5 Minuten ab
(einstellbar über `pending_command_ttl_seconds`), verfällt er automatisch als
`expired` – er darf nicht Stunden später noch „nachschlagen". Über das
Dashboard lässt er sich auch manuell abbrechen.

Status wird alle 60 Sekunden und zusätzlich bei wichtigen Ereignissen gepusht
(Alarm, WLAN wieder da, Heartbeat-Ergebnis). Polling läuft alle 10 Sekunden; bei
Fehlern gibt es 30 Sekunden Backoff und 4 Sekunden HTTP-Timeout (der
TLS-Handshake des ESP32 braucht typischerweise 1–3 s, knappere Timeouts
würden dauernd fehlschlagen). So bleibt der manuelle TEST flott, ohne bei
einem Ausfall des Servers die Relais-Erkennung oder den Bark-Alarmweg zu blockieren. Das
Dashboard markiert die Box nach 180 Sekunden ohne Status-Push als offline.

Zustand, Verlauf und Laufzeitdaten speichert der Server in einem eigenen
Ordner außerhalb von allem, was er ausliefert (`/var/lib/fw-alarm`); er
antwortet nur auf die Adressen seiner festen Tabelle, alles andere ist 404.

TLS beendet Cloudflare vor dem Server (bzw. bis zum Flashen das
Let's-Encrypt-Zertifikat der Synology für die Brücke). Der ESP32 nutzt wie beim
Bark-Pfad `setInsecure()`, weil das auf Mikrocontrollern robuster gegen
Root-CA-/Uhrzeit-Probleme ist. Authentifiziert wird trotzdem: ESP32-Endpunkte
prüfen ein langes Maschinen-Token (nur per POST), das Dashboard nutzt ein
separates Login mit Passwort-Hash und CSRF-Schutz.

---

## 12. Troubleshooting

| Problem | Mögliche Ursache & Lösung |
|---------|---------------------------|
| **Windows zeigt keinen COM-Port** | USB-Seriell-Treiber fehlt. Schau auf den Chip neben der USB-Buchse: **CP2102** → Silicon-Labs-CP210x-Treiber installieren; **CH340** → CH340-Treiber. Anderes/„Daten"-USB-Kabel probieren (manche sind nur Ladekabel!). |
| **Upload bricht bei „Connecting…" ab** | Beim Erscheinen von „Connecting…" den **BOOT**-Taster am ESP32 gedrückt halten, bis der Upload startet. `upload_speed` ggf. auf `115200` senken. |
| **`config.h: No such file`** | Du hast noch keine `config.h`. Kopiere `config.example.h` → `config.h`. |
| **WLAN verbindet nicht** | SSID/Passwort prüfen (Groß/Klein!). ESP32 kann **nur 2,4-GHz-WLAN**, **kein** reines 5-GHz. Ggf. im Router ein 2,4-GHz-Netz aktivieren. |
| **Bark-POST liefert nicht HTTP 200** | Im Monitor erscheint z. B. `HTTP 400/404`. → Device-Key falsch/Tippfehler. `HTTP -1`/`-11` → kein Internet/Timeout. |
| **Dashboard bleibt OFFLINE** | Prüfe `REMOTE_BASE_URL` und `REMOTE_MACHINE_TOKEN`. Ruft die Box noch die alte NAS-Adresse auf: zuerst die Brücke auf dem NAS prüfen (`nas_bridge/README.md`). Auf dem Server: `bash server/check.sh public https://alarm.tunero.dev` und `sudo -u fwalarm fw-alarm health` (`server/README.md`). Ist in `config.toml` `box_device_id` gesetzt, muss es exakt `REMOTE_DEVICE_ID` aus `config.h` entsprechen – sonst gilt die Box als „fremdes Board". |
| **Dashboard-Befehl bleibt „delivered"** | Der ESP32 hat den Befehl vom Server abgeholt, aber die ACK kam nicht zurück. Aus Sicherheitsgründen wird dieselbe ID nicht erneut ausgeliefert; bei Bedarf neuen Befehl senden. |
| **Dashboard-Befehl wird „expired"** | Der ESP32 hat innerhalb der TTL (Standard 5 min) nicht gepollt – Box offline? Absichtliches Verhalten: Ein liegengebliebener Befehl darf nicht Stunden später noch ausgeführt werden. |
| **Nachricht kommt, aber leise / kein Alarm bei Stumm** | „**Kritische Hinweise**" für Bark im iPhone **nicht** aktiviert (siehe Abschnitt 4). Das ist der häufigste Fehler! |
| **Alarm löst „grundlos" aus** | Eingang schwingt/prellt. `DEBOUNCE_MS` erhöhen (z. B. 500). Verkabelung/Masseverbindung prüfen. |
| **Ständige Neustarts** | Watchdog schlägt an, weil etwas blockiert (oft schlechtes WLAN). `WDT_TIMEOUT_S` testweise erhöhen und Monitor beobachten. |

---

## 13. Sicherheit & offene Punkte (TODO)

**Bereits umgesetzt:**
- ✅ Secrets (`config.h`) per `.gitignore` aus Git herausgehalten.
- ✅ Pro Key einzeln senden, 1–2 Wiederholungen bei Fehler, ein toter Key
  blockiert die anderen nicht.
- ✅ **Nachsenden bei Netzausfall:** War WLAN/Internet im Alarm-Moment weg, wird
  der Alarm gemerkt und bis 15 min lang jede Minute nachgesendet (pro Empfänger,
  mit Zeitstempel der Erkennung und Hinweis „verspaetet zugestellt").
- ✅ **Kein Dauerfeuer:** Nach einem Alarm muss der Kontakt erst wieder öffnen,
  bevor ein neuer Alarm ausgelöst wird; klemmt er länger, kommt eine Warnung.
- ✅ **Pin-Interrupt-Latch:** Auch kurze Alarm-Impulse, die während einer
  laufenden Sendung eintreffen, gehen nicht verloren.
- ✅ **Neustart-fest:** Offene Zustellung, Wiederbewaffnung und Cooldown liegen
  zusätzlich im RTC-Speicher. Nach einem Watchdog-, Absturz- oder
  Brownout-Neustart setzt die Box die Zustellung fort, und ein noch
  geschlossener Kontakt alarmiert nicht erneut (nur nach dem Einschalten
  beginnt alles von vorn).
- ✅ WLAN-Auto-Reconnect (nicht-blockierend).
- ✅ Selbsttest beim Start.
- ✅ Hardware-Watchdog (Auto-Reboot bei Hänger; funktioniert auch mit
  ESP32-Core 3.x korrekt); jede HTTPS-Anfrage hat ein Handshake-Limit, damit
  sie den Watchdog nicht überholt.
- ✅ NTP-Zeitstempel in Nachrichten + feste Heartbeat-Uhrzeit; Heartbeat wird
  bei Fehlversuch nach 5 min wiederholt statt erst am nächsten Tag.
- ✅ Optionaler zweiter Eingangs-Pin (`RELAY_PIN2_ENABLED`).
- ✅ Optionales Dashboard (ein Go-Programm auf dem Server) mit Status-Push, Command-Polling, separatem
  Maschinen-Token, Dashboard-Login und höchstens-einmal-Auslieferung pro Command-ID;
  Befehle verfallen per TTL und sind abbrechbar.
- ✅ Manueller `REAL ALARM` direkt vom Server an Bark – unabhängig vom ESP32, als
  Rückfallebene, wenn dessen Kette klemmt.
- ✅ Empfängerverwaltung im Dashboard (versioniert, für beide Alarmwege, vom ESP32
  automatisch in den NVS-Flash übernommen) plus **Demo-Modus** und optionaler
  **Lese-Benutzer**.
- ✅ **Offline-Wächter** (im Server eingebaut): meldet leise per Bark,
  wenn die Box zu lange schweigt bzw. wieder da ist (Dead-Man's-Switch auf dem
  Server).
- ✅ **Außen-Wächter** (`cloud_watcher/`, läuft als DSM-Aufgabe auf dem NAS):
  prüft den Server alle 5 Minuten von außen und meldet per Bark, wenn er nicht
  erreichbar ist, sein Wächter nicht läuft oder er Bark nicht erreicht;
  umgekehrt meldet der Server, wenn das NAS verstummt.

**Noch offen / bewusst nicht eingebaut (TODO):**
- 🔧 **OTA-Update (drahtlos flashen):** Auf Wunsch nicht eingebaut (kleinere
  Angriffsfläche). Wer es nachrüsten will: `ArduinoOTA`-Bibliothek (im Core),
  `ArduinoOTA.begin()` in `setup()` und `ArduinoOTA.handle()` in `loop()`,
  unbedingt mit Passwort. Dann kann man die Box ohne USB-Kabel neu flashen.
- 🔧 **Box direkt extern überwachen (optional):** Offline-Wächter und
  Außen-Wächter decken Ausfälle von Box, Server und NAS schon ab; die Box selbst
  meldet sich dabei aber nur beim Dashboard (bis zum nächsten Flashen über die
  NAS-Brücke). Wer zusätzlich davon unabhängig sein will, lässt
  die Box einen externen Dienst wie **healthchecks.io** anpingen (Ping-URL
  zusätzlich zum Bark-Heartbeat; braucht eine Firmware-Änderung).
- 🔧 **TLS-Zertifikatsprüfung:** Aktuell `setInsecure()` (keine Prüfung) – einfach
  und robust gegen abgelaufene Root-Zertifikate, theoretisch aber MITM-anfällig.
  Wer es härten will, kann das Root-CA-Zertifikat des Bark-Servers einpinnen.

---

### Lizenz / Haftung
Veröffentlicht unter der **MIT-Lizenz** (siehe [`LICENSE`](LICENSE)) – du darfst das
Projekt frei nutzen, anpassen und weitergeben. **Ohne Gewähr**, Nutzung auf eigenes
Risiko. Nochmals: **Zusatz, kein Ersatz** für die offizielle Melder-Alarmierung.

Das Repository enthält **keine Geheimnisse** – WLAN-Zugang, Bark-Keys, Tokens und
Passwort-Hashes stehen ausschließlich in den lokalen, per `.gitignore`
ausgeschlossenen Dateien `config.h` bzw. `config.toml` (nur auf dem Server) und – beim Außen-Wächter –
in dessen `fw-alarm-watch.conf` auf dem Rechner, der ihn ausführt. Lege dir diese
aus den mitgelieferten `*.example*`-Vorlagen an.
