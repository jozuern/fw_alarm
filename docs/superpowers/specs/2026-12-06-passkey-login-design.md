# Anmelden mit Passkey (WebAuthn) — Design

Stand: 06.12.2026. Plan dazu: `docs/superpowers/plans/2026-12-06-passkey-login.md`.
**Status: gebaut** (07.12.2026, Aufgaben 1–20 des Plans auf `main`). Wo der
Bau anders entschied als der ursprüngliche Text, steht es in §18; §5.2,
§5.3, §5.5, §6, §8.3, §13, §15 und §16 sind an ihrer Stelle angepasst.
Maßgeblich ist der Code.
Ersetzt den geparkten PHP-Plan vom 16.11.2026 (`2026-11-16-passkey-login.md`,
gelöscht; er steht in der Git-Geschichte). Dessen Regeln gelten weiter und
sind hier übernommen (§2). Der Nutzer war für Rückfragen nicht da; er hatte
vorab entschieden: „Design-Details selbst entscheiden, nur fragen, was seine
Schritte sind“. Jede Entscheidung steht deshalb mit ihrem Grund da (§15).

Maßgeblich bleibt `CLAUDE.md`. Wo dieses Dokument eine Regel aus `CLAUDE.md`
ändert, sagt es das ausdrücklich.

## 1. Absicht und Warum

Admin und Lese-Konto melden sich heute nur mit Passwort an – am iPhone
(Home-Bildschirm-App) und am PC. Ein Passkey (Face ID, Windows Hello) ist
schneller, lässt sich nicht abfischen und nicht erraten. Er kommt **dazu**;
das Passwort bleibt der Weg, der immer geht („Anmelden geht immer“, Spec
Go-Neubau §6.2).

## 2. Ziele, Nicht-Ziele, Anti-Ziele

**Ziele**

1. Anmelden mit Passkey an iPhone (Safari und Home-Bildschirm-App) und PC
   (Chrome/Edge mit Windows Hello), für beide Konten.
2. Je Konto eine Liste der Passkeys mit Name, angelegt, zuletzt benutzt,
   gültig/ungültig – und Löschen.
3. Eine Passkey-Anmeldung ergibt **dieselbe** Sitzung wie eine mit Passwort
   (gleiche Bindung an `auth_stamp`, gleiches Cookie, gleicher
   Geräte-Ausweis, gleiche Meldung `login_success`).
4. Keine neue Abhängigkeit (§4).

**Übernommen aus dem PHP-Plan** (gelten unverändert)

- RP-ID nie aus der Kopfzeile `Host`.
- Benutzer-Prüfung (UV) ist Pflicht.
- Einen Passkey anlegen verlangt das Passwort des Kontos (zählt in der
  Login-Bremse).
- Ein Passwortwechsel entwertet die Passkeys dieses Kontos.
- Eine unlesbare Passkey-Ablage sperrt niemanden aus: Das Passwort geht
  weiter, laufende Sitzungen bleiben.
- Das Passwort bleibt. Kein Cloudflare Access davor.
- Löschen eines Passkeys beendet die Sitzungen, die mit ihm angemeldet
  wurden.
- Höchstzahl je Konto, Name 1–40 Zeichen nach der Regel der Empfänger-Namen
  (`model.ValidLabel`).

**Nicht-Ziele**

- Keine Prüfung von Attestierungen (nur Format `none`), keine FIDO-MDS,
  keine Hardware-Schlüssel-Politik.
- Keine Anmeldung „nur mit Passkey“ (Passwort abschalten) – das wäre ein
  eigener Entwurf.
- Kein „Autofill“-Passkey im Namensfeld (`mediation: "conditional"`), kein
  Umbenennen von Passkeys.
- Keine Änderung an Firmware, Brücke, Außen-Wächter.

**Anti-Ziele** (gescheitert, auch wenn es „läuft“)

- Jemand kommt ohne gültigen Passkey **und** ohne Passwort hinein (Replay,
  fremde Seite, falsche RP-ID, fehlendes UV, fremder Benutzer-Handle).
- Der Admin kommt wegen der Passkeys nicht mehr hinein (Ablage kaputt,
  Notbetrieb, Rückweg auf das vorige Programm).
- Ein Rückweg mit `deploy.sh` endet im Notbetrieb.
- Ein gestohlenes, angemeldetes Handy kann sich einen dauerhaften Passkey
  anlegen, ohne das Passwort zu kennen.

## 3. Ausgangslage

- Anmeldung: `internal/web/login.go` (Sec-Fetch-Site, Bremse vor der
  Prüfung, Plätze für Passwortprüfungen mit Vorzugsreihe für bekannte
  Geräte, 1 s Pause), Sitzungen `internal/web/session.go` (`sessions.json`,
  flüchtig, Bindung über `auth_stamp`), Geräte-Ausweis
  `internal/web/device.go`.
- Ablage: `internal/store` – ein fester Zustand (`state.json`) mit einem
  Schreiber und Fristen, flüchtige Dokumente (`runtime.json`,
  `sessions.json`). **Alle Dokumente teilen heute eine Schema-Nummer**
  (`model.Schema = 1`). Ein Programm, das ein neueres Schema in
  `state.json` findet, startet im Notbetrieb; `deploy.sh` legt in diesem Fall
  das vorige Programm nicht zurück (Rückgabe 5).
- Oberfläche: klassische Skripte unter `web/assets/app/`, CSP ohne
  `unsafe-inline`, Startwerte als meta-Tags; die Anmeldeseite hat heute kein
  Skript außer `theme-boot.js`.
- `public_base_url` steht in `config.toml` (heute für die Kurzbefehl-Links)
  und ist auf der VM `https://alarm.tunero.dev/`.

## 4. Eigene Teilmenge oder Bibliothek

Gewogen wurde ehrlich: Selbst geschriebene WebAuthn-Prüfung ist eine
klassische Quelle für Umgehungen der Anmeldung. Gemessen am 06.12.2026 in
einem Wegwerf-Modul (nicht im Repo) mit `go mod tidy` und `go list`:

`github.com/go-webauthn/webauthn v0.18.2` bringt in den Bau **zehn neue
Module** (ohne die schon vorhandenen `x/crypto`, `x/sys`), zusammen rund
**71 000 Zeilen** Go ohne Tests:

| Modul | Zeilen | Wozu in der Bibliothek | brauchen wir es? |
|---|---|---|---|
| go-webauthn/webauthn | 18 500 | Protokoll, alle Attestierungs-Formate | nur ein kleiner Teil |
| go-webauthn/x | 11 200 | Hilfen (u.a. Zertifikate, Ableitungen) | nein |
| google/go-tpm | 16 600 | TPM-Attestierung (Windows Hello „tpm“) | nein (nur `none`) |
| fxamacker/cbor/v2 | 8 900 | CBOR | ein Bruchteil |
| tinylib/msgp + philhofer/fwd | 9 400 | Serialisierung der Sitzungsdaten | nein |
| go-viper/mapstructure/v2 | 3 000 | Metadaten-Dienst (MDS) | nein |
| golang-jwt/jwt/v5 | 2 200 | MDS-Blob (JWT) | nein |
| google/uuid | 1 300 | AAGUIDs | nein |
| x448/float16 | 300 | CBOR-Gleitkomma | nein |

Dazu hebt sie `x/crypto` auf ihren Stand (heute vorhanden: neuer; kein
Problem, aber eine Bindung mehr). Fast alles davon ist Code für Fälle, die
wir bewusst nicht haben (Attestierung, MDS, TPM). Jede Zeile davon liegt in
`vendor/`, läuft durch govulncheck und ist Teil der Angriffsfläche des
Bausteins, der die Anmeldung entscheidet.

Die eigene Teilmenge ist klein: Attestierung `none`, zwei Algorithmen
(ES256, RS256), ein CBOR-Leser für genau zwei Strukturen. Geschätzt
1 200–1 500 Zeilen ohne Tests. Die Kryptografie selbst (ECDSA, RSA,
SHA-256, SPKI) kommt aus der Standardbibliothek – Umgehungen entstehen beim
Lesen und in der Reihenfolge der Prüfungen, nicht in der Mathematik.

**Entscheidung: eigene Teilmenge**, unter vier Bedingungen, die das Risiko
der Eigenbau-Prüfung abfangen – ohne sie wäre die Bibliothek besser:

1. **Jeder Prüfschritt aus WebAuthn Level 3 §7.1 und §7.2 ist eine benannte
   Prüfung im Code** (Tabelle §6), und ein automatischer Test beweist für
   jede: Ohne sie ginge der passende falsche Fall durch
   (`TestEveryCheckIsLoadBearing`, §14.1).
2. **Abgleich mit echter Browser-Ausgabe:** der virtuelle Authenticator von
   Chrome (ES256, RS256; EdDSA als Ablehnungs-Fall) in den Chrome-Szenarien
   und aufgezeichnete Daten eines echten iPhones und von Windows Hello
   (§14.3).
3. **Fuzz-Tests** für CBOR-Leser, COSE-Schlüssel und authenticatorData
   (`go test -fuzz`), die Startmenge läuft bei jedem `go test`.
4. **Die getrennte Sicherheits-Durchsicht** (Schritt des Nutzers) nimmt sich
   Leser und Prüfung eigens vor, lässt die Fuzzer länger laufen und
   vergleicht die Entscheidungen mit go-webauthn in einem Wegwerf-Modul
   außerhalb des Repos (Differenztest).

## 5. Abläufe

### 5.1 Anmelden mit Passkey

1. Die Anmeldeseite trägt `<meta name="passkey" content="1">`, wenn
   Passkeys möglich sind (§9) und die Ablage lesbar ist. `passkey.js` zeigt
   dann den Knopf „Mit Passkey anmelden“ (nur, wenn der Browser
   `PublicKeyCredential` kennt) und holt **schon beim Laden** die Optionen:
   `POST index.php action=passkey_options` → `{ok, publicKey}` mit
   `challenge`, `rpId`, `timeout: 120000`, `userVerification: "required"`,
   leerem `allowCredentials` (auffindbare Passkeys).
2. Tippen ruft `navigator.credentials.get()` **direkt im Klick** (Safari
   verlangt eine Nutzer-Geste; ein `fetch` dazwischen kann sie verbrauchen).
   Sind die Optionen älter als 240 s, werden sie vorher neu geholt.
3. `POST index.php action=passkey_login` mit `id`, `client_data`,
   `authenticator_data`, `signature`, `user_handle` (alle base64url) →
   200 `{ok:true, redirect:"index.php"}` samt Cookies, sonst JSON mit
   `code` (§5.5).

Reihenfolge im Server (`web.PasskeyLogin`):

1. Kommt es von einer fremden Seite (`fromForeignSite`) → 403, nichts
   gezählt.
2. Ist der Absender gesperrt (`throttleBlocked`, Bremse `login`) → 429.
3. Versuch zählen (`ThrottleHit("login")`), **vor** der Prüfung. Hat der
   Absender mit dem Konto des genannten Passkeys (Feld `id`) schon 20
   gelungene Anmeldungen in 60 s, ist das kein Fehlversuch: Versuch
   zurückgenommen, keine Prüfung, keine Pause, Journal-Zeile, 503
   `{ok:false, code:"busy"}` (Sicherheits-Durchsicht C-L1; Grenze je
   Absender UND Konto, nur im Speicher – ein Skript mit einem gültigen
   Passkey schreibt so nicht im Takt Sitzungen und Platte voll; kein Mensch
   meldet sich so oft an, und das Konto des Admins hat seine eigene Grenze).
4. Prüfen (`webauthn.VerifyAssertion`, §6.2) gegen den Schnappschuss der
   Passkeys und die geltende Konfiguration. Kein Platz aus den
   Passwort-Reihen: Die Prüfung kostet eine Signaturprüfung (unter 1 ms),
   keine Argon2-Rechnung.
5. Challenge verbrauchen (§7) – war sie schon verbraucht: Fehlschlag. Ist
   nur die Menge „verbraucht“ voll, ist das die Last des Servers, kein
   Fehlversuch: Versuch zurückgenommen, keine Pause, kein `OnLockout`,
   Journal-Zeile, 503 `{ok:false, code:"busy"}`. Danach trägt die
   Anmeldung ihren Zähler in den höchsten angenommenen ein (§8.1) – kam eine
   andere mit diesem oder einem höheren zuvor, ist es ein Fehlschlag.
6. Erfolg: derselbe Schluss wie beim Passwort (`finishLogin`): Admin setzt
   den Zähler des Absenders zurück, das Lese-Konto nimmt nur seinen Versuch
   zurück; neue Sitzung mit `passkey_id`; Geräte-Ausweis, wenn keiner für
   die Rolle da ist; `OnLogin` (Text „… per Passkey angemeldet“). Gibt es
   den Passkey nach dem Anlegen der Sitzung nicht mehr (dazwischen
   gelöscht), fällt sie gleich wieder weg, ohne Cookie – ein Fehlschlag wie
   Schritt 7. Das Löschen setzt erst den Stand und nimmt danach die
   Sitzungen des Passkeys aus `sessions.json`: Entweder sieht diese Prüfung
   ihn nicht mehr, oder das Löschen findet die neue Sitzung.
   Nebenher (Core.Bg): `sign_count`, `backup_state` und `last_used_at`
   werden gesichert (§8.1).
7. Fehlschlag: Hat er die Sperre ausgelöst, `OnLockout`; 1 s Pause; 401
   `{ok:false, code:"passkey"}`. Die Antwort sagt nie, welche Prüfung
   scheiterte; das Journal nennt den Namen der Prüfung (nie Schlüssel oder
   Handle).

### 5.2 Passkey anlegen

Einstellungen → Konto → Passkeys → „Passkey hinzufügen“ (beide Rollen).

1. Blatt mit Name und aktuellem Passwort, „Weiter“ →
   `passkey_register_options` (POST, CSRF). Der Server prüft in dieser
   Reihenfolge – was nichts kostet, vor dem Passwort, damit es keinen
   Versuch verbraucht: Passkeys aus → 409 `passkey_off`, Notbetrieb →
   `emergency`; Name ungültig → 400 `label` (1–40 Zeichen, keine
   Steuerzeichen, keine Zeichen, die die Anzeige verdrehen – Bidi_Control
   wie U+202E, U+2028/U+2029 – und keine unsichtbaren der Breite null,
   U+200B–U+200D, U+FEFF: `model.ValidPasskeyLabel`; der Name kommt auch vom
   Lese-Konto und steht beim Admin roh in Liste und Verlauf); hat der
   Absender für dieses Konto in der letzten Stunde schon 10 Passkeys
   angelegt → 429 `too_many` (die Anlage prüft es vor der Prüfung noch
   einmal); Konto voll → 409
   `passkey_limit`; dann das Passwort des **angemeldeten** Kontos über
   denselben Weg wie die Anmeldung (`web.CheckAccountPassword`: Bremse
   `login`, Platz in der Reihe, eine Prüfung, 1 s Pause bei Fehlschlag,
   Sperre samt `OnLockout`; ein richtiges nimmt nur seinen eigenen Versuch
   zurück). Falsch → 403 `code:"password"`. Hat das Konto noch keinen
   Handle, legt dieser Schritt ihn an (erst sichern, dann gilt er).
   Richtig → `publicKey` mit `rp {id, name:"Alarm-Wächter"}`, `user {id:
   Handle des Kontos, name: Benutzername, displayName: "Alarm-Wächter
   (Admin)" bzw. "(Lese-Konto)"}`, `pubKeyCredParams [ES256, RS256]`,
   `authenticatorSelection {residentKey:"required", requireResidentKey:true,
   userVerification:"required"}`, `attestation:"none"`,
   `excludeCredentials` = die **gültigen** Passkeys dieses Kontos,
   `timeout: 120000`.
2. Das Blatt zeigt „Jetzt mit Face ID / Windows Hello bestätigen“; der Knopf
   ruft `navigator.credentials.create()` direkt im Klick (Safari-Regel wie
   oben).
3. `passkey_register` (POST, CSRF) mit `label`, `client_data`,
   `attestation_object` → Prüfung §6.1, dann **erst sichern, dann gelten**
   (§8.2), Verlauf `passkey_added`, Meldung `passkey_changed`.

Den Handle eines Kontos (32 Zufallsbytes) legt der erste Schritt 1 an
(`user.id` steht schon in den Optionen); er bleibt über Passwortwechsel
hinweg. So ersetzt ein iPhone beim erneuten
Anlegen seinen alten (ungültig gewordenen) Passkey für dieses Konto, statt
einen zweiten danebenzulegen.

### 5.3 Liste und Löschen

`passkey_list` (GET): je Eintrag `id`, `role`, `user`, `label`,
`created_at`, `last_used_at` (0 = nie), `valid` (Stempel passt zum geltenden
Passwort), `current` (diese Sitzung kam über ihn), dazu `enabled`
(Passkeys möglich) und `limit`. Nie Credential-ID, Schlüssel oder Handle.
Die Credential-IDs der gültigen Passkeys des eigenen Kontos stehen nur in
`excludeCredentials` der Optionen der Anlage (§5.2) – WebAuthn braucht sie,
damit ein Gerät keinen zweiten danebenlegt. Beim Lese-Konto sind das auch
die der Kollegen; eine Credential-ID ist kein Geheimnis (sie öffnet
nichts ohne den Schlüssel auf dem Gerät).

- **Admin** sieht und löscht die Passkeys **beider** Konten. Das Lese-Konto
  teilen sich die Kollegen; so nimmt der Admin einem einzelnen Kollegen den
  Passkey, ohne das gemeinsame Passwort zu ändern. Ganz ausgesperrt ist
  dessen Gerät damit nicht: Eine Sitzung, die dort mit dem Passwort begann
  (zum Anlegen war das Gerät angemeldet), lebt weiter – sie endet nur mit
  einem neuen Passwort (§10, §13).
- **Lese-Konto** sieht und löscht nur die Passkeys des Lese-Kontos; eine
  fremde id ist 404 `not_found` (gleiche Antwort wie eine unbekannte).

`passkey_delete` (POST, CSRF, `id`) → erst sichern, dann gelten; Verlauf
`passkey_removed`, Meldung `passkey_changed`; Antwort `{ok,
ended_own_session}`. Sitzungen mit dieser `passkey_id` gelten ab sofort
nicht mehr (§10) – nur sie, nicht die mit dem Passwort.

### 5.4 Höchstzahl

20 Passkeys je Konto (gültige und ungültige zusammen). Darüber 409
`code:"passkey_limit"`.

### 5.5 Antworten

| Fall | Status | `code` |
|---|---|---|
| Passkeys nicht möglich (§9) oder Ablage nicht lesbar | 404 (index.php) bzw. 409 (dashboard_api.php) | `passkey_off` |
| fremde Seite | 403 | `forbidden` |
| gesperrt | 429 | `blocked` |
| Anmeldung gescheitert (jede Prüfung) | 401 | `passkey` |
| Passwort falsch beim Anlegen | 403 | `password` |
| kein Platz für die Passwortprüfung beim Anlegen | 503 | `busy` (Satz der Anmeldeseite) |
| Menge der verbrauchten Challenges voll (§7; Anmeldung und Anlage, nicht gezählt) | 503 | `busy` (eigener Satz, §12) |
| Sitzung gilt mit der gelesenen Fassung nicht mehr (Passwort zwischen Prüfung der Sitzung und Anlage geändert) | 401 | – (`{ok:false}` wie ohne Sitzung) |
| Anlage gescheitert (jede Prüfung) | 400 | `passkey_invalid` |
| Credential-ID schon vergeben | 409 | `passkey_exists` |
| Höchstzahl erreicht | 409 | `passkey_limit` |
| Name ungültig | 400 | `label` |
| 20 gelungene Anmeldungen je Absender und Konto in 60 s (nicht gezählt, nicht geprüft) | 503 | `busy` (Satz der Anmeldeseite) |
| 10 neue Passkeys je Absender und Konto in einer Stunde (Optionen und Anlage) | 429 | `too_many` |
| Notbetrieb (Anlegen, Löschen; Optionen der Anlage) | wie heute | die bekannte Antwort des Notbetriebs plus `code:"emergency"` (`web.EmergencyError` – nur die Passkey-Aktionen; die übrigen Aktionen antworten unverändert) |
| Sichern gescheitert / zu spät | wie heute | `storage` (bekannte Sätze) |

Die Texte der Anmeldeseite stehen in §12.

## 6. Die Prüfungen (Checkliste WebAuthn Level 3)

Jede Zeile ist eine benannte Prüfung im Paket `internal/webauthn` (Name in
der Spalte „Prüfung“) und hat einen Fall in `TestEveryCheckIsLoadBearing`,
der genau sie verletzt. Schritte ohne eigene Prüfung stehen mit Grund da
(„entfällt“).

### 6.1 Anlage (§7.1 „Registering a New Credential“)

| Schritt der Spezifikation | Prüfung | Regel bei uns |
|---|---|---|
| Antwort ist eine Attestierungs-Antwort | – | entfällt: Felder kommen einzeln per Formular; fehlt eines → `form` |
| clientDataJSON als UTF-8 lesen, JSON parsen | `clientDataParse` | gültiges UTF-8, höchstens 4 096 Bytes, ein JSON-Objekt, `type`/`challenge`/`origin` als Texte |
| `C.type == "webauthn.create"` | `clientDataType` | genau dieser Text |
| `C.challenge` = Challenge der Optionen | `challenge` | Token gültig für Zweck „Anlage“, diese Sitzung, nicht abgelaufen, nicht verbraucht (§7) |
| `C.origin` erwartet | `origin` | genau die Herkunft aus `public_base_url` (§9) |
| `C.crossOrigin` / `C.topOrigin` | `crossOrigin` | `crossOrigin` fehlt oder `false`; `topOrigin` fehlt (wir laufen nie im iframe) |
| Hash von clientDataJSON | – | entfällt als eigener Schritt: nur `selfAttestation` braucht ihn (bei `packed`) |
| attestationObject CBOR-dekodieren: `fmt`, `authData`, `attStmt` | `attestationParse` | genau diese drei Schlüssel, Typen Text/Bytes/Map, nichts dahinter |
| authData lesen | `authDataParse` | mindestens 37 Bytes (rpIdHash, flags, signCount); was danach folgt, liest `attestedData` |
| `rpIdHash` = SHA-256(RP-ID) | `rpIDHash` | Vergleich in konstanter Zeit |
| UP gesetzt | `userPresent` | Bit 0 |
| UV gesetzt (verlangt) | `userVerified` | Bit 2 |
| BE nicht gesetzt ⇒ BS nicht gesetzt | `backupFlags` | BE=0 und BS=1 ist ungültig |
| AT gesetzt, attestedCredentialData lesbar | `attestedData` | AAGUID 16 B, Länge 2 B, Credential-ID, COSE-Schlüssel; ED-Bit ⇒ genau eine Extensions-Map danach; sonst nichts danach |
| `alg` des Schlüssels ∈ `pubKeyCredParams` | `algAllowed` | −7 (ES256: kty 2, crv 1, x/y je 32 B, Punkt auf der Kurve) oder −257 (RS256: kty 3, n 2048–4096 Bit, e = 65537) |
| Extensions wie erwartet | – | entfällt: wir verlangen keine; vorhandene werden gelesen und übergangen |
| `fmt` bekannt | `attestationFormat` | nur `none` und `packed` (genau diese Texte) |
| `attStmt` gemäß Format | `attestationStatement` | bei `none`: leere Map; bei `packed`: genau `alg` (Zahl) und `sig` (Bytes), sonst nichts – kein `x5c`, kein `ecdaaKeyId` |
| Attestierungs-Signatur prüfen (`packed` ohne `x5c` = Selbstattestierung) | `selfAttestation` | nur bei `packed`: AAGUID 16 Nullbytes; `alg` = `alg` des Schlüssels der Anlage; `sig` gültig über authData ‖ SHA-256(clientDataJSON) mit genau diesem Schlüssel (ES256 ASN.1-DER wie bei der Anmeldung, RS256 PKCS#1 v1.5) |
| Vertrauen in die Attestierung | – | entfällt: `none` und Selbstattestierung = keine Aussage über das Gerät (gewollt) |
| Credential-ID ≤ 1 023 Bytes | `credentialIDLength` | 16–1 023 Bytes (unter 16 hat kein echter Authenticator) |
| Credential-ID noch nirgends vergeben | `credentialIDUnique` | über **beide** Konten; geprüft in der Prüfung UND noch einmal in der Änderung (`model.Passkeys.Add`) |
| Datensatz anlegen | – | `model.Passkey` (§8.1) mit `sign_count`, `backup_eligible`, `backup_state`, attestationObject und clientDataJSON (L3 empfiehlt beides) |

### 6.2 Anmeldung (§7.2 „Verifying an Authentication Assertion“)

| Schritt der Spezifikation | Prüfung | Regel bei uns |
|---|---|---|
| `allowCredentials` enthält die id | – | entfällt: leer (auffindbare Passkeys); stattdessen `credentialKnown` |
| Benutzer bestimmen: `userHandle` vorhanden, gehört zum Besitzer | `userHandle` | Pflicht; gleich dem Handle des Kontos, dem der Eintrag gehört (konstante Zeit) |
| Datensatz zur Credential-ID | `credentialKnown` | unbekannt → Fehlschlag |
| Datensatz gilt noch | `credentialValid` | `auth_stamp` des Eintrags = `cfg.AuthStamp(role)` (Passwortwechsel entwertet) |
| clientDataJSON lesen | `clientDataParse` | wie oben |
| `C.type == "webauthn.get"` | `clientDataType` | genau dieser Text |
| `C.challenge` | `challenge` | Token gültig für Zweck „Anmeldung“, nicht abgelaufen, nicht verbraucht |
| `C.origin` | `origin` | wie oben |
| `crossOrigin`/`topOrigin` | `crossOrigin` | wie oben |
| authenticatorData lesen | `authDataParse` | mindestens 37 Bytes; AT darf nicht gesetzt sein; ED ⇒ genau eine Map; nichts danach |
| `rpIdHash` | `rpIDHash` | wie oben |
| UP | `userPresent` | Bit 0 |
| UV | `userVerified` | Bit 2 |
| BE/BS | `backupFlags` | BE=0 ⇒ BS=0; BE muss gleich `backup_eligible` des Datensatzes sein |
| Extensions | – | entfällt (wie oben) |
| Signatur über authData ‖ SHA-256(clientDataJSON) | `signature` | ES256: ASN.1-DER, `ecdsa.VerifyASN1`; RS256: PKCS#1 v1.5 mit SHA-256; Schlüssel aus dem gespeicherten SPKI |
| signCount | `signCount` | sind gespeicherter und neuer Zähler beide 0 → gut (iCloud-Passkeys zählen nicht); sonst muss der neue größer sein, sonst Fehlschlag (möglicher Klon; Journal-Zeile) |
| Datensatz fortschreiben | – | `sign_count`, `backup_state`, `last_used_at` (§8.2) |

Der erste Fehlschlag beendet die Prüfung; bestehen müssen alle. Die
Reihenfolge im Code (`registrationChecks` in `register.go`,
`assertionChecks` in `assert.go`) ist nicht ganz die der Tabellen:
Lese-Schritte stehen vor den Prüfungen, die ihr Ergebnis lesen.

- Anlage: `clientDataParse`, `clientDataType`, `challenge`, `origin`,
  `crossOrigin`, `attestationParse`, `attestationFormat`,
  `attestationStatement`, `authDataParse`, `attestedData`, `rpIDHash`,
  `userPresent`, `userVerified`, `backupFlags`, `algAllowed`,
  `selfAttestation`, `credentialIDLength`, `credentialIDUnique`.
- Anmeldung: `inputSize` (keine Prüfung der Spezifikation, sondern die
  Grenzen je Feld aus §13), `credentialKnown` (vor `userHandle`, denn der
  Handle wird mit dem Konto dieses Datensatzes verglichen), `userHandle`,
  `credentialValid`, `clientDataParse`, `clientDataType`, `challenge`,
  `origin`, `crossOrigin`, `authDataParse`, `rpIDHash`, `userPresent`,
  `userVerified`, `backupFlags`, `signature`, `signCount`.

Die Sicherheit hängt nicht an der Reihenfolge: Jede Prüfung muss bestehen.
Prüfungen, die vom Geheimnis abhängen (Handle, rpIdHash), vergleichen in
konstanter Zeit.

## 7. Challenges

Ein Challenge ist ein vom Server unterschriebenes Token, kein Eintrag in
einer Tabelle: `v(1) ‖ Zweck(1) ‖ Ablauf(8, Unix-Sekunden) ‖ Zufall(16) ‖
MAC(16)` = 42 Bytes, base64url in den Optionen. MAC = die ersten 16 Bytes
von HMAC-SHA256 mit einem Schlüssel, den der Prozess beim Start würfelt
(nur im Speicher), über die ersten 26 Bytes plus Bindung: bei der Anlage
Schlüssel der Sitzung (SHA-256 der Sitzungs-ID) und Rolle, bei der
Anmeldung nichts.

- **Kurzlebig:** 300 s (die Anmeldeseite holt die Optionen beim Laden;
  Face ID darf dauern).
- **Einmalig:** Eine Menge „verbraucht“ im Speicher (Zufallsteil →
  Ablauf), aufgeräumt beim Eintragen. Verbraucht wird **erst bei Erfolg**:
  So kann niemand die Menge ohne gültigen Passkey füllen; ein Fehlversuch
  mit demselben Token ist harmlos (er scheitert an der Signatur). Ab 10 000
  Einträgen wird nichts mehr verbraucht – dann scheitert jeder Erfolg
  (sichere Richtung; erreichbar nur mit gültigen Passkeys). Das ist die
  Last des Servers, kein Fehlversuch: Anmeldung und Anlage antworten 503
  `busy`, die Anmeldung nimmt ihren gezählten Versuch zurück (keine Pause,
  kein `OnLockout`), das Journal sagt es höchstens einmal je Minute. Sonst
  könnte ein Kollege, der mit seinem Lese-Passkey die Menge füllt, über die
  Bremse alle anderen samt Passwort aussperren. Ein schon verbrauchtes
  Token bleibt auch bei voller Menge ein gezählter Fehlschlag.
- **Neustart:** Der Schlüssel ist neu, alle offenen Challenges sind
  ungültig – man tippt noch einmal.
- Kein Zustand je Aufruf der Optionen: Ein Angreifer kann nichts füllen und
  keine fremde Challenge verdrängen; deshalb keine eigene Bremse für die
  Optionen (ein gesperrter Absender bekommt trotzdem 429, damit die Seite
  es gleich sagt).

## 8. Ablage

### 8.1 Eigene Datei `passkeys.json`

Passkeys liegen **nicht** in `state.json`, sondern in einer eigenen Datei
mit eigener Schema-Nummer:

```
{ "schema": 1,
  "accounts": { "admin": {"handle": "<b64url 32 B>"}, "readonly": {...} },
  "entries": [ { "id", "role", "user", "label", "credential_id", "alg",
                 "public_key" (SPKI-DER, b64url), "sign_count",
                 "backup_eligible", "backup_state", "auth_stamp",
                 "created_at", "last_used_at",
                 "attestation_object", "client_data_json" } ] }
```

Grund: Ein neues Feld in `state.json` hieße ein neues Schema von
`state.json`. Das vorige Programm startete dann im Notbetrieb, und
`deploy.sh` legte es nicht zurück (Rückgabe 5, Rückweg nur von Hand). Mit
einer eigenen Datei bleibt `state.json` bei Schema 1; das vorige Programm
kennt `passkeys.json` nicht und übergeht sie.

Regeln (strenges Lesen wie alle Dokumente, `model.DecodePasskeys`):

- **Fehlt** die Datei → keine Passkeys (erster Start).
- **Nicht lesbar, kaputt oder neueres Schema** → die Datei bleibt
  **unberührt**, Passkeys sind für diesen Lauf aus (keine Anmeldung damit,
  keine Anlage, die Liste antwortet `{ok:true, enabled:false, passkeys:[]}`,
  §5.3), Journal-Zeile,
  `fw-alarm health` nennt es (`passkeys=unreadable`, `hint=…`). Das Passwort
  geht weiter. Sitzungen mit `passkey_id` bleiben gültig (nicht ausgesperrt
  zu werden wiegt hier mehr als das Entziehen). Heraus: Datei aus einer
  Sicherung zurückspielen oder löschen (dann alle neu anlegen) – Runbook.
- **Feste Änderungen** (Anlegen, Löschen): erst sichern, dann gelten –
  derselbe Ablauf wie `state.json` (Kopie, Regel-Prüfung `Validate`,
  `<datei>.tmp`, `fsync`, Zurücklesen, Umbenennen, Ordner-`fsync`), mit
  **eigenem** Schreiber (eine hängende Sicherung von `passkeys.json` hält
  keine Änderung an `state.json` auf und umgekehrt) und der Frist der
  Oberfläche (5 s). `ErrLate`/`ErrStorage`/`ErrDropped`/`ErrInvalid` wie bei
  `Store.Update`. Scheitert nach dem Umbenennen nur der Ordner-`fsync`,
  gilt die Änderung, aber wie bei `state.json` als nicht dauerhaft
  gesichert (`SaveHealth`, Selbsttest „save“, `save_ok=0`); `Resave` über
  den Prüf-Lauf sichert die unveränderten Passkeys samt Ordner wieder –
  sonst käme ein gelöschter Passkey nach einem Absturz vielleicht zurück.
  Eine Vorfassung (`.prev`) gibt es nicht – eine kaputte
  Datei schaltet Passkeys ab, sie verliert keine Alarme.
- **Nutzungsdaten** (`sign_count`, `backup_state`, `last_used_at`) laufen
  nach einer Anmeldung **nebenher** (Core.Bg) als feste Änderung; die
  Anmeldung wartet nie darauf. Je Passkey ist höchstens EIN Sichern
  unterwegs – ohne Frist, bis es gelandet oder gescheitert ist (es wartet
  höchstens eine Goroutine je Passkey); was währenddessen dazukommt,
  schreibt dasselbe Sichern danach in einem Zug mit den neuesten Werten
  (Zähler nie kleiner). Gibt es den Eintrag nicht mehr, geschieht nichts.
  Kein zweiter Schreib-Weg für dieselbe Datei. Ändert eine Anmeldung nur
  `last_used_at` (Zähler 0 und 0, `backup_state` gleich), wird das
  höchstens einmal je Minute gesichert und nicht, solange ein Sichern für
  diesen Passkey unterwegs ist; Zähler und `backup_state` immer.
- **Zähler im Speicher:** Je Passkey merkt sich der Server den höchsten seit
  dem Start angenommenen Zähler. Die Prüfung rechnet mit dem größeren von
  ihm und dem gespeicherten, und eine Anmeldung gilt erst, wenn sie ihren
  Zähler dort eingetragen hat (gleiche Regel: 0 und 0 gilt, sonst größer) –
  ein geklonter Authenticator fällt so auch auf, solange der Zähler noch
  nicht in `passkeys.json` steht, und von zwei Anmeldungen mit demselben
  Zähler gilt nur eine. Nach einem Neustart gilt wieder der gespeicherte.
- **Notbetrieb** (`state.json` nicht lesbar): `passkeys.json` wird gelesen,
  Anmelden mit Passkey geht (aus dem Speicher), aber nichts wird
  geschrieben – Anlegen und Löschen antworten `emergency`, Nutzungsdaten
  entfallen. So bleibt „im Notbetrieb wird nichts Festes geschrieben“
  wörtlich wahr.
- `passkeys.json` ist eine **Spur früherer Nutzung** (`isTrace`).
- Verlaufseinträge reisen **nicht** in einer eigenen outbox: Nach dem
  Sichern (im `after` der Änderung) gehen sie über `Store.Log` (outbox der
  flüchtigen Daten). Bewusst in Kauf genommen: Ein harter Absturz in genau
  dieser Sekunde verliert die Verlaufszeile, nie die Änderung; dafür kein
  drittes outbox-Dokument im Verlauf-Schreiber.

### 8.2 Schema-Nummer je Dokument, Sitzungen Schema 2

Die eine Konstante `model.Schema` wird zu einer je Dokument:
`StateSchema = 1`, `RuntimeSchema = 1`, `RescueSchema = 1`,
`SessionsSchema = 2`, `PasskeysSchema = 1`. `SchemaError` nennt gefunden
und erwartet; die Umstellungs-Tabellen in `store/migrate.go` bleiben je
Dokument.

`model.Session` bekommt `passkey_id` (Text, `""` = mit Passwort
angemeldet). `sessions.json` geht deshalb auf Schema 2; die Umstellung
1→2 trägt `"passkey_id": ""` in jede Sitzung ein. Niemand wird beim
Einspielen abgemeldet.

### 8.3 Rückweg mit `deploy.sh`

Ist der neue Stand ungesund und legt `deploy.sh` das vorige Programm
zurück:

- `state.json` ist unverändert (Schema 1) → `check-state` des vorigen
  Programms besteht, der Rückweg läuft selbsttätig.
- `sessions.json` hat Schema 2 (der neue Stand schreibt sie gleich nach dem
  Start so, auch ohne eine Anmeldung dazwischen) → das vorige Programm hält sie für kaputt,
  legt sie als `sessions.corrupt-<Zeit>.json` beiseite und fängt leer an:
  **Alle melden sich einmal neu an** (mit Passwort), der Admin bekommt die
  bekannte Meldung über verworfene Sitzungen. Bewusst in Kauf genommen.
- `passkeys.json` bleibt liegen; das vorige Programm kennt sie nicht.
  Kommt der neue Stand später wieder, sind die Passkeys wieder da.

### 8.4 Zurückspielen einer Sicherung

`server/backup.sh` sichert den ganzen Datenordner, also auch
`passkeys.json`. Nach dem Zurückspielen gelten die Passkeys vom Stand der
Sicherung – ein seither gelöschter wäre wieder da. Deshalb im Runbook:
nach dem Zurückspielen die Liste prüfen (`fw-alarm check-state --list`
zeigt die Passkeys: Konto, Name, angelegt, zuletzt benutzt, gültig – nie
Schlüssel oder IDs), im Zweifel das Passwort des Kontos ändern (entwertet
alle seine Passkeys). `state-bump` ändert an `passkeys.json` nichts.

## 9. Konfiguration: RP aus `public_base_url`

Kein neuer Schlüssel. `cfg.PasskeyRP()` liefert RP-ID und erwartete
Herkunft aus `public_base_url`:

- Schema `https`, oder `http` nur mit dem Rechner `localhost` (Prüfstand
  und Chrome-Szenarien – eine IP kann keine RP-ID sein);
- Rechner ist ein Name, keine IP; keine Zugangsdaten;
- RP-ID = Rechner in Kleinbuchstaben; Herkunft = `schema://rechner[:port]`
  (Standard-Port weggelassen, wie der Browser sie schreibt); Pfad, Abfrage,
  Fragment zählen nicht.

Sonst sind Passkeys aus. `check-config` nennt einen Hinweis, wenn
`public_base_url` gesetzt, aber unbrauchbar ist (leer = kein Hinweis: der
Prüfstand und frische Installationen setzen ihn nicht); er nennt die
Adresse als eine Zeile (`textde.OneLine` – Steuer- und Bidi-Zeichen
werden Leerzeichen, denn der Hinweis landet auch im Journal und in
`health`). Die Erklärung zu
`public_base_url` in `config.Write` (und damit in
`server/config.example.toml`) sagt, dass Passkeys an genau dieser Adresse
hängen: Wer sie ändert, entwertet alle Passkeys (andere RP-ID).

## 10. Sitzung, Bremse, Reihe, Geräte-Ausweis

- **Dieselbe Sitzung:** `begin` bekommt die `passkey_id`; sonst alles gleich
  (`auth_stamp` aus derselben Fassung, gegen die geprüft wurde; Höchstzahl je
  Konto; Cookie-Regeln).
- **Gültigkeit:** `sessionLive` prüft zusätzlich: Trägt die Sitzung eine
  `passkey_id` und ist die Passkey-Ablage lesbar, muss es den Eintrag noch
  geben, mit derselben Rolle. Löschen beendet so jede Sitzung, die mit ihm
  begann; zusätzlich nimmt es sie gleich aus `sessions.json` (nur sie) –
  sonst lebten sie nach einem Neustart mit unlesbarer `passkeys.json`
  wieder auf. Ein Passwortwechsel beendet sie ohnehin (Stempel).
- **Stempel bei der Anlage:** Die Anlage bindet den Passkey an den Stempel,
  gegen den die Sitzung geprüft wurde. Wurde das Passwort zwischen der
  Prüfung der Sitzung und dem Lesen der Konfiguration geändert, antworten
  Optionen und Anlage 401 wie ohne Sitzung – kein Passkey bekommt den
  Stempel des neuen Passworts.
- **Bremse:** dieselbe (`login`), gezählt vor der Prüfung; Sperre gilt für
  Passwort und Passkey zusammen; `OnLockout` einmal je Sperre. Dazu, nur im
  Speicher, zwei Grenzen für Gelungenes (Sicherheits-Durchsicht): höchstens
  20 Anmeldungen mit Passkey je Absender und Konto in 60 s (darüber 503
  `busy`, ohne Prüfung, nichts gezählt) und höchstens 10 neue Passkeys je
  Absender und Konto in einer Stunde (darüber 429 `too_many`). Je Konto
  getrennt: Was das Lese-Konto tut, bremst den Admin nie. Je Grenze höchstens
  500 gemerkte Absender; ein neuer darüber wird nicht gemerkt (kein
  Sammel-Zähler).
- **Reihe „bekannte Geräte zuerst“:** gilt unverändert für jede
  Passwortprüfung – auch die beim Anlegen eines Passkeys. Die
  Passkey-Anmeldung braucht keinen Platz (keine teure Rechnung); sie kann
  deshalb von wartenden Passwort-Versuchen nie verdrängt werden.
- **Geräte-Ausweis:** Eine Passkey-Anmeldung ist „eine gelungene
  Anmeldung an diesem Gerät“ – das Gerät bekommt den Ausweis wie beim
  Passwort.
- **Konfiguration fehlerhaft** (`EndAll`): beendet auch Passkey-Sitzungen;
  Anmelden mit Passkey geht danach mit den Stempeln der letzten gültigen
  Fassung.

## 11. Verlauf und Meldungen

- Neue Ereignisse `passkey_added` und `passkey_removed`: Kategorie
  `system`, **nur Admin**, Felder `by` (wer), `ip` (Adresse des Absenders –
  `by` ist beim Lese-Konto ein geteilter Name; fehlt in Einträgen von vor
  der Sicherheits-Durchsicht), `account` (`admin` | `readonly`), `label`,
  `credential` (die ersten 6 Zeichen der base64url-Credential-ID plus „…“ –
  maskiert wie Keys). Texte in `describeLogEntry`: „Passkey „iPhone“ für
  Admin angelegt (von admin, 198.51.100.7)“, „Passkey „iPhone“ des
  Lese-Kontos entfernt (von admin, 198.51.100.7)“.
- Neue Meldungsart `passkey_changed` („Passkey angelegt oder entfernt“):
  **ab Werk an, leise** – Abweichung von der Gewohnheit „neue Arten aus“,
  weil es selten ist (wenige Male im Jahr) und genau das, was ein Admin
  erfahren will. Text ASCII: „Passkey 'iPhone' fuer Admin angelegt (von
  admin, 198.51.100.7).“ Geht nach dem Sichern hinaus (`after` → Core.Bg).
  Je Konto höchstens eine Meldung in 10 min (Sicherheits-Durchsicht C-L2 –
  sonst flutete das Lese-Konto mit Anlegen und Löschen die Handys von Admin
  und Stellvertreter): die erste sofort, was danach im Fenster kommt,
  gesammelt, sobald es abgelaufen ist („N weitere Passkey-Aenderungen fuer
  Lese-Konto seit HH:MM (zuletzt: Passkey 'iPad' entfernt von leser,
  198.51.100.7).“, jede Minute im Prüf-Lauf – auch bei
  `check_interval_seconds = 0` –, `notify.FlushPasskeyNotices`; kommt die
  nächste Änderung, bevor gesammelt wurde, hängt das Gesammelte an ihre
  Meldung an: „… Davor N weitere …“); die Sammelmeldung öffnet das nächste
  Fenster. Ist die Art abgeschaltet, öffnet weder eine Änderung noch das
  Sammeln ein Fenster. Der Verlauf bekommt jede Änderung.
- `login_success`: Bei einer Passkey-Anmeldung endet der Text auf
  „… hat sich per Passkey angemeldet (von <ip>).“.

## 12. Oberfläche

- **Neue Datei** `web/assets/app/passkey.js` (`FW.passkey`, klassisches
  Skript, ohne Preact): base64url hin und zurück, Optionen in
  `ArrayBuffer` wandeln, Antworten in Formularfelder, `supported()`,
  Anmeldeseite (Knopf, Vorab-Holen, Meldungen), zwei Schritte der Anlage
  (`prepare(label, password)` → Optionen; `create(options)` im Klick →
  Ergebnis). Geladen auf der Anmeldeseite (`defer`, mit `?v=`) und in der
  App-Hülle nach `api.js`, vor `store.js`.
- **Anmeldeseite:** über dem Formular ein Knopf „Mit Passkey anmelden“
  (versteckt, bis `passkey.js` ihn zeigt), darunter eine Zeile „oder mit
  Passwort“ und eine Meldungszeile (`aria-live`). Ohne JavaScript, ohne
  WebAuthn oder bei `passkey` ≠ 1 sieht die Seite aus wie heute. Texte:
  - Abgebrochen (Nutzer schließt Face ID): „Abgebrochen.“ (nichts gezählt –
    der Server sah nichts)
  - 401: „Anmeldung mit Passkey fehlgeschlagen – bitte mit Passwort
    anmelden.“
  - 429/403: die Sätze der Passwort-Anmeldung.
  - 503 `busy` (Menge der verbrauchten Challenges voll): „Gerade zu viele
    Anmeldungen mit Passkey – bitte in ein paar Minuten noch einmal
    versuchen oder mit Passwort anmelden.“ (beim Anlegen: „… – nichts
    angelegt; bitte in ein paar Minuten noch einmal versuchen.“)
  - Netz/Server: „Server nicht erreichbar – bitte noch einmal versuchen.“
  - Beim Anlegen 429 `too_many`: „Zu viele neue Passkeys von dieser Adresse
    in der letzten Stunde – bitte später noch einmal versuchen.“ (nach dem
    Bestätigen: „… – nichts angelegt; bitte später noch einmal
    versuchen.“); 400 `label`: „Name ungültig – 1 bis 40 Zeichen, ohne
    Steuer- und unsichtbare Zeichen.“
- **Einstellungen → Konto:** neue Zeile „Passkeys“ (Wert: Anzahl) →
  Seite `#/einstellungen/passkeys` für beide Rollen. Liste (Name, beim
  Admin das Konto, „angelegt am“, „zuletzt benutzt“, Pille „diese
  Sitzung“, rote Pille „ungültig (Passwort geändert)“), Knopf „Passkey
  hinzufügen“ (zwei Schritte wie §5.2; Abbruch: „Abgebrochen – nichts
  angelegt.“; `InvalidStateError`: „Auf diesem Gerät gibt es schon einen
  Passkey für dieses Konto.“), Löschen über das Blatt mit rotem Knopf und
  Fokus auf „Abbrechen“; beim Passkey der eigenen Sitzung warnt es „Du wirst
  dabei abgemeldet.“ – danach führt der bekannte 401-Weg zur Anmeldung.
  Ohne WebAuthn im Browser: Liste und Löschen gehen, „hinzufügen“ ist durch
  einen Satz ersetzt. Keine Abfrage im Takt: geladen beim Öffnen der Seite
  und nach jeder Änderung (Slice `passkeys`, `rev.passkeys`).
- CSP bleibt (`script-src 'self'`, `connect-src 'self'`). Keine
  `style=`-Attribute, keine Inline-Skripte.

## 13. Sicherheit

| Angriff | Antwort |
|---|---|
| Aufgezeichnete Anmeldung erneut senden | Challenge einmalig (§7); zusätzlich `signCount` wo der Authenticator zählt |
| Challenge einer Anlage für eine Anmeldung nutzen (oder umgekehrt) | Zweck im Token; `type` im clientData |
| Challenge einer fremden Sitzung für die Anlage | Bindung an den Sitzungs-Schlüssel |
| Phishing-Seite unter anderem Namen | `origin` und `rpIdHash` |
| Seite in einem iframe | `crossOrigin`/`topOrigin`; `X-Frame-Options: DENY` |
| Login-CSRF (fremde Seite meldet den Browser an) | `Sec-Fetch-Site`, Cookies `SameSite=Strict` |
| Gestohlene, angemeldete Sitzung legt sich einen Passkey an | verlangt das Passwort des Kontos |
| Lese-Konto greift auf Admin-Passkeys zu | Liste und Löschen auf das eigene Konto beschränkt (404) |
| Passkey eines Kontos für das andere | `userHandle` muss zum Konto des Eintrags passen; Rolle kommt aus dem Eintrag, nie aus der Anfrage |
| Verlorenes Handy | Passwort ändern (Pflicht: beendet alle Sitzungen des Kontos und entwertet alle seine Passkeys); den Passkey zusätzlich löschen – allein beendet das nur die Sitzungen, die mit ihm begannen, nicht die mit dem Passwort |
| Durchprobieren | Bremse `login` gemeinsam mit dem Passwort |
| Speicher füllen über Optionen | Optionen sind zustandslos (§7) |
| Kaputte Eingaben gegen den Leser | Grenzen je Feld, CBOR ohne unbestimmte Längen, Tiefe ≤ 4, ≤ 64 Elemente je Map/Liste, keine Tags/Gleitkommazahlen, Fuzz-Tests |
| Geklonter Authenticator | `signCount` darf nicht sinken (außer 0/0); geprüft auch gegen den höchsten schon angenommenen, noch nicht gesicherten Zähler (§8.1) |
| Anmelden im Takt mit einem gültigen Passkey (Platte, Sitzungen, Menge „verbraucht“) | je Passkey ein Sichern unterwegs, das nächste in einem Zug; 20 gelungene je Absender und Konto in 60 s, darüber 503 `busy` ohne Prüfung (§10) |
| Lese-Konto legt im Takt an und löscht (Meldungen, Verlauf) | `passkey_changed` je Konto höchstens einmal in 10 min, gesammelt (§11); 10 neue je Absender und Konto in einer Stunde (§10); Adresse im Verlauf |
| Namen, die die Anzeige beim Admin verdrehen | `model.ValidPasskeyLabel` (§5.2) |

Antworten an Nicht-Angemeldete sagen nie, welche Prüfung scheiterte, und
nennen weder Konten noch Passkeys.

## 14. Prüfungen

1. **Go, `internal/webauthn`:** je Prüfung aus §6 ein Fall mit
   selbst erzeugten Schlüsseln (P-256, RSA-2048), authenticatorData und
   Signaturen in Go gebaut. `TestEveryCheckIsLoadBearing`: Für jede benannte
   Prüfung gibt es einen Fall, der nur sie verletzt; mit allen Prüfungen
   scheitert er an genau ihr, mit genau dieser Prüfung abgeschaltet (Hebel
   nur im Test) geht er durch. Eine zweite Tabelle ordnet jeden
   Spezifikations-Schritt einer Prüfung oder einem „entfällt“ mit Grund zu;
   der Test verlangt, dass jede genannte Prüfung existiert, und liest die
   Tabellen §6.1 und §6.2 aus diesem Entwurf: Schritt und Prüfung (Name in
   Backticks oder „–“) müssen Zeile für Zeile mit seiner Zuordnung
   übereinstimmen – eine umbenannte, vertauschte, fehlende oder zusätzliche
   Zeile lässt ihn scheitern. Fuzz-Ziele:
   `FuzzCBOR`, `FuzzCOSEKey`, `FuzzAuthData`, `FuzzClientData`,
   `FuzzVerifyAssertion`, `FuzzVerifyRegistration` (nie ein Laufzeitfehler,
   nie ein Erfolg ohne gültige Signatur – bei der Anlage: keine
   Selbstattestierung ohne gültige Signatur).
2. **Server von außen** (`tests/backend/`): ein Software-Authenticator in
   Node (`node:crypto`, eigener kleiner CBOR-Schreiber) für ES256 und RS256;
   alle Abläufe und Fehlerfälle aus §5, §10, §13 über HTTP, dazu die
   Ablage-Fälle (§8) in einer `go-*`-Datei.
3. **Echte Browser-Ausgabe:** Chrome-Szenario `passkey` mit dem virtuellen
   Authenticator (CDP `WebAuthn.addVirtualAuthenticator`): Anlegen und
   Anmelden mit ES256, RS256 (Seite verlangt nur −257), EdDSA (nur −8 →
   Server lehnt ab), ohne WebAuthn (kein Knopf), Löschen des eigenen
   Passkeys. Die Anlage- und Anmelde-Daten des Szenarios werden als
   Prüf-Daten unter `internal/webauthn/testdata/` abgelegt; nach den
   Schritten des Nutzers kommen die eines echten iPhones (Anlage, aus der
   Sicherung) und von Windows Hello (Anlage und Anmeldung, über einen
   Mitschreiber am Prüfstand auf `localhost`) dazu. Sie enthalten keine
   Geheimnisse (öffentliche Schlüssel, Zufalls-IDs, die öffentliche Adresse).

## 15. Festlegungen (Entscheidung – Grund)

| Entscheidung | Grund |
|---|---|
| Eigene WebAuthn-Teilmenge, keine Bibliothek | 10 Module/71 000 Zeilen fast nur für ungenutzte Fälle; Risiko abgefangen durch §4 Punkte 1–4 |
| ES256 und RS256, kein EdDSA | Windows Hello liefert oft RS256; EdDSA braucht keines der Zielgeräte |
| RSA nur mit e = 65537, 2048–4096 Bit | alle Plattform-Authenticatoren nutzen das; weniger Sonderfälle |
| Nur Attestierung `none` und Selbstattestierung `packed` (§6.1 `selfAttestation`) | wir prüfen keine Geräte; jede andere Angabe brächte nur Lesefläche. Die Selbstattestierung lässt der Browser auch bei `attestation:"none"` stehen (WebAuthn L3 §5.1.3 Schritt 22.3.1: AAGUID null, kein `x5c`) – ohne sie könnten etwa Touch ID im Chrome-Profil unter macOS und Eigenbau-FIDO2-Schlüssel nicht anlegen; sie sagt nichts über das Gerät, wird aber vollständig geprüft, und gespeichert wird nichts, was `none` nicht auch liefert |
| UV Pflicht | ein Passkey ersetzt das Passwort, also muss er „wissen/sein“ prüfen, nicht nur „haben“ |
| Auffindbare Passkeys, leeres `allowCredentials` | kein Benutzername nötig, kein Verraten von Konten |
| Challenges als unterschriebene Tokens + Verbraucht-Menge nur bei Erfolg | nichts füllbar, nichts verdrängbar, einmalig |
| Challenge 300 s, Optionen auf der Anmeldeseite vorab | Safari verlangt den Aufruf im Klick; Face ID darf dauern |
| Anlage in zwei Schritten (Passwort, dann Bestätigen) | Safari-Geste; Passwort zuerst schützt vor gestohlenen Sitzungen |
| Eigene Datei `passkeys.json` mit eigenem Schema | `state.json` bleibt Schema 1 – Rückweg ohne Notbetrieb |
| Schema-Nummer je Dokument | sonst zöge eine neue Sitzungs-Spalte alle Dokumente mit |
| `passkey_id` in der Sitzung (Schema 2) | Löschen beendet die Sitzungen dieses Passkeys; Preis beim Rückweg: einmal neu anmelden |
| Nutzungsdaten als feste Änderung nebenher | ein Schreib-Weg je Datei; Anmeldung wartet nie |
| Kaputte `passkeys.json`: unberührt, Passkeys aus | Daten bleiben für die Diagnose; Passwort geht; nichts still verloren |
| Notbetrieb: Anmelden ja, schreiben nein | „Anmelden geht immer“ und „nichts Festes schreiben“ zugleich |
| Verlauf über `Store.Log` nach dem Sichern | kein drittes outbox-Dokument; Verlust nur bei Absturz in derselben Sekunde |
| Passkey-Anmeldung ohne Platz in den Passwort-Reihen | billige Prüfung; der Admin wartet nie hinter fremden Passwort-Versuchen |
| Admin verwaltet beide Konten, Lese-Konto nur seins | gemeinsames Lese-Passwort: einem einzelnen Kollegen den Passkey nehmen ohne Passwortwechsel (eine Passwort-Sitzung seines Geräts endet erst mit einem neuen Passwort) |
| 20 Passkeys je Konto | ≤ 10 Kollegen mit je bis zu zwei Geräten am Lese-Konto |
| Kein neuer Konfigurations-Schlüssel, RP aus `public_base_url` | eine Quelle; `http` nur für `localhost` |
| Meldungsart `passkey_changed` ab Werk an (leise) | selten und sicherheitsrelevant |
| Ungültige Passkeys bleiben sichtbar (rot), kein Selbst-Löschen | der Admin sieht, was ein Passwortwechsel bewirkt hat |
| `excludeCredentials` nur mit gültigen Passkeys | sonst verweigert das iPhone das Neu-Anlegen nach einem Passwortwechsel |
| Kein Umbenennen, kein Autofill-Passkey | nicht verlangt; weniger Fläche |
| `health` bleibt gesund bei unlesbarer `passkeys.json` | ein Passkey-Fehler darf `deploy.sh` nicht zum Rückweg treiben; Hinweis reicht. Das gilt nur für eine beim Start nicht lesbare Datei: Scheitert im Betrieb das Sichern von `passkeys.json` (auch nur der Ordner-`fsync` oder ein Laufzeitfehler darin), ist das wie bei `state.json` „nicht dauerhaft gesichert“ – `SaveHealth.Passkeys` false, Selbsttest „save“, `save_ok=0` –, bis `Resave` es nachholt |
| Zähler im Speicher, Nutzung zusammengefasst gesichert | Klon fällt auch vor dem Sichern auf; Anmelden im Takt schreibt `passkeys.json` nicht im Takt |
| Grenzen für Gelungenes je Absender UND Konto, nur im Speicher (20 Anmeldungen/60 s → 503 `busy`; 10 Anlagen/h → 429 `too_many`) | bremsen nur Skripte; der Admin trifft nie die Grenze des Lese-Kontos; `busy` statt `blocked`, weil es kein Fehlversuch ist und das Passwort weiter geht |
| `passkey_changed` je Konto höchstens einmal in 10 min | eine Meldung reicht, um aufzumerken; der Verlauf hat jede Änderung |
| Strengere Namen nur für neue Passkeys | `ValidLabel` prüft auch gespeicherte Dateien – verschärft machte es eine vorhandene `passkeys.json` oder `state.json` ungültig; Empfängernamen gibt nur der Admin ein |

## 16. Offene Risiken

- **Safari und die Nutzer-Geste:** Holt die Seite abgelaufene Optionen erst
  im Klick, kann Safari den Aufruf ablehnen; dann zeigt die Seite „Bitte noch
  einmal tippen“ (die frischen Optionen liegen dann bereit).
- **Home-Bildschirm-App:** WebAuthn in der App läuft seit iOS 16; bestätigt
  wird es erst im Schritt des Nutzers. Notfalls Passwort.
- **`fmt` weder `none` noch Selbstattestierung:** Ein Browser, der trotz
  `attestation:"none"` eine Attestierung mit Zertifikat (`x5c`) oder ein
  anderes Format schickt, kann nicht anlegen (Fehlermeldung, Passwort geht).
  Nach WebAuthn L3 §5.1.3 Schritt 22.3.1 ersetzen die Browser eine solche
  durch `none`; nur die Selbstattestierung (`packed`, AAGUID null, ohne
  `x5c`) lassen sie stehen – die nimmt die Anlage an (§6.1
  `selfAttestation`).
- **Windows Hello mit RS256 und e ≠ 65537:** nicht bekannt; träte es auf,
  scheitert nur die Anlage.
- **Rückweg** meldet alle einmal ab (§8.3).
- **Zurückgespielte Sicherung** bringt gelöschte Passkeys zurück (§8.4,
  Runbook).
- **Eigenbau-Prüfung:** abgefangen durch §4, endgültig erst nach der
  Sicherheits-Durchsicht.
- **Zeitunterschied bei unbekanntem Passkey:** Ein unbekannter oder
  ungültiger Eintrag scheitert vor der Signaturprüfung, also um Bruchteile
  einer Millisekunde schneller – unter der Pause von 1 s nach jedem
  Fehlschlag. Verraten könnte das nur, ob eine zufällige Credential-ID aus
  16 und mehr Bytes existiert. In Kauf genommen.
- **Zähler nebenher gesichert:** `sign_count` schreibt die Anmeldung erst
  nach der Antwort (Core.Bg). Solange der Server läuft, prüft die nächste
  Anmeldung gegen den höchsten schon angenommenen Zähler (§8.1); nur über
  einen Neustart hinweg fehlen höchstens die zuletzt noch nicht gesicherten
  – das schwächt nur die Erkennung geklonter Authenticatoren, nicht die
  Einmaligkeit der Challenge.
- **Sinkender Zähler ist ein harter Fehlschlag:** WebAuthn L3 §7.2 lässt
  offen, was die RP dann tut (go-webauthn warnt nur). Wir lehnen ab. Synct
  etwa ein Passwort-Manager eine alte Kopie, ist dieser Passkey gesperrt,
  bis sein Zähler den gespeicherten übersteigt (oder er neu angelegt wird);
  das Passwort geht.
- **`tokenBinding` mit erfundenem Status wird angenommen:** Nur `present`
  mit `id` würde etwas bedeuten; hinter Cloudflare gibt es kein Token
  Binding. In Kauf genommen.
- **ECDSA mit hohem S wird angenommen** (bei Anlage und Anmeldung): Eine
  verformbare Signatur nützt nichts, denn jede Challenge gilt nur einmal.
- **Gemeinsame Bremse hinter derselben Adresse:** Die Bremse `login` zählt
  je Absender (IPv4 einzeln, IPv6 als /64), Passwort und Passkey zusammen.
  Teilt der Admin die Adresse mit jemandem, der Fehlversuche macht (NAT der
  Wache, dasselbe /64), greift die Sperre auch bei seiner Anmeldung mit Passkey –
  wie heute schon die mit Passwort. Bewusst so gelassen (die Bremse zu
  ändern wäre eine Änderung des Entwurfs; schlechter als vorher wird es
  nicht).
- **Uhr weit vor:** Lief die Uhr des Servers weit vor und wurden in der Zeit
  Passkeys benutzt, gelten Challenges danach als verbraucht, bis die Uhr
  diesen Zeitpunkt wieder erreicht (Schutz gegen Wiederholung nach einem
  Rücksprung). Ein Neustart behebt es (neuer Schlüssel, leere Menge); das
  Passwort geht immer (Runbook).

## 17. Schritte des Nutzers (nach dem Bau)

1. Einspielen freigeben (`deploy.sh`, `check.sh public`).
2. Am iPhone (Home-Bildschirm-App) einen Passkey „iPhone“ anlegen,
   abmelden, mit Passkey anmelden; am PC (Chrome oder Edge) „PC“ mit Windows
   Hello ebenso; einen Probe-Passkey löschen.
3. Am PC einmal den Mitschreiber am Prüfstand laufen lassen (Windows Hello
   auf `localhost`), damit echte Windows-Daten als Prüf-Daten ins Repo
   kommen.
4. Sicherheits-Durchsicht in einer eigenen Sitzung (stärkeres Modell),
   die auf ein „go“ wartet.
5. Rückweg kennen (§8.3).

## 18. Was der Bau anders entschied

| Text oben | Gebaut | Grund |
|---|---|---|
| `consume(token, now)` bzw. `ConsumeChallenge(c, token)` | `consume(token, Zweck, Bindung, jetzt)` prüft alles noch einmal selbst; `consumeRefused` (ungültig oder schon verbraucht – auch von einer gleichzeitigen Wiederholung) ist ein Fehlschlag; `consumeFull` (gültig, aber die Menge ist voll) ist die Last des Servers: 503 `busy`, nicht gezählt (§7); was beim Aufräumen fortfiel, gilt über eine Hochwassermarke auch nach einem Rücksprung der Uhr nie wieder | zwei gleichzeitige Wiederholungen könnten sonst beide `valid` bestehen; eine volle Menge darf niemanden über die Bremse aussperren |
| Passkeys möglich, Konfiguration je Schritt | `web.PasskeysOn(c, cfg)` mit EINER Fassung der Konfiguration je Anfrage – RP, Gültigkeit der Einträge und Sitzung kommen aus ihr | ein Neuladen mitten in der Anfrage mischt keine zwei Fassungen |
| Optionen der Anmeldung ohne Prüfung der Seite | von einer fremden Seite 403 `forbidden` wie die Anmeldung | eine fremde Seite braucht keine Optionen |
| Versuch zählen, dann prüfen | auch ein kaputtes Formular (Feld fehlt, kein kanonisches base64url, zu lang) zählt als Versuch | wer probiert, zahlt mit einem Versuch |
| Passwort zuerst | `passkey_register_options` lehnt einen ungültigen Namen (400 `label`) und ein volles Konto (409 `passkey_limit`) VOR der Passwortprüfung ab | kostet keinen Versuch der Bremse |
| Passwortprüfung beim Anlegen „wie die Anmeldung“ | `web.CheckAccountPassword` nimmt bei Erfolg seinen eigenen Versuch zurück (nie `ThrottleClear` – Fehlversuche davor bleiben) | richtige Prüfungen allein (etwa nach einem abgebrochenen Anlegen) sperren nie; jede Sperre entsteht durch einen Fehlschlag samt `OnLockout` |
| Den Handle legt die erste Anlage an (§5.2) | ihn legt `passkey_register_options` an (erst gesichert, dann gilt er), wenn das Konto noch keinen hat | `user.id` steht schon in den Optionen |
| Anmeldeseite trägt `meta passkey` | meta, `passkey.js` und Knopf stehen nur auf der Seite, wenn Passkeys möglich sind; sonst ist sie Byte für Byte die Seite ohne Passkeys | nichts Neues, wo es nichts nützt |
| Journal nennt die Prüfung | Ablehnungen der Anmeldung über `Core.WarnRarely` (höchstens eine Zeile je Prüfung und Minute), der Anlage ebenso mit Prüfung und Konto (eine Zeile je Prüfung, Konto und Minute); zusätzliche Namen außerhalb von `internal/webauthn`: `formField`, `challengeUsed`, bei der Anlage auch `accountHandle` | viele Absender füllen das Journal nicht; nie Schlüssel, Handle oder Credential |
| Notbetrieb `emergency` | die bekannte Antwort plus `code:"emergency"` (`web.EmergencyError`), nur für die Passkey-Aktionen | §5.5; die übrigen Aktionen bleiben, wie sie sind |
| Reihenfolge der Prüfungen = Tabellen (§6) | Lese-Schritte vor ihren Lesern, `inputSize` zuerst, `credentialKnown` vor `userHandle`, eine Zeile `authDataParse` in §6.1 | §6, Sicherheit unverändert |
| Nutzungsdaten nach jeder Anmeldung sichern (§8.1) | ohne Zähler (0 und 0) und mit gleichem `backup_state` höchstens einmal je Minute und nicht, solange ein Sichern für diesen Passkey unterwegs ist; seit der Sicherheits-Durchsicht je Passkey höchstens ein Sichern unterwegs (ohne Frist), das nächste in einem Zug mit den neuesten Werten, der Zähler zusätzlich im Speicher (§8.1) | wer im Takt anmeldet, schreibt `passkeys.json` nicht im Takt; der Zähler (Schutz vor Klonen) gilt sofort |
| `auth_stamp` aus derselben Fassung (§10) | die Sitzung trägt den Stempel, gegen den `Resume` sie prüfte (`Session.AuthStamp`); passt die im Handler gelesene Fassung nicht mehr (`StampCurrent`), antworten Optionen und Anlage 401 `{ok:false}` wie ohne Sitzung | ein Passwortwechsel zwischen `Resume` und `c.Cfg()` gäbe dem neuen Passkey sonst den Stempel des NEUEN Passworts |
| Löschen beendet Sitzungen „ohne eigenen Aufräum-Schritt“ (§10) | das `after` des Löschens nimmt die Sitzungen mit dieser `passkey_id` gleich aus `sessions.json` (`web.EndPasskeySessions`) | bei unlesbarer `passkeys.json` nach einem Neustart lebten sie sonst wieder auf |
| Ordner-`fsync` von `passkeys.json` (§8.1) | gescheitert: die Änderung gilt, `SaveHealth.Passkeys` false (Selbsttest „save“, `save_ok=0`), `Resave` sichert nach – dieselbe Regel wie bei `state.json` | ein gelöschter Passkey könnte sonst nach einem Absturz zurückkommen |
| Attestierung nur `none` (§6.1, §15) | dazu die Selbstattestierung `packed` (Prüfung `selfAttestation` nach `algAllowed`: AAGUID null, `attStmt` genau `alg` und `sig`, `alg` = Schlüssel der Anlage, Signatur über authData ‖ SHA-256(clientDataJSON) mit ihm) | die Sicherheits-Durchsicht fand: Browser lassen sie bei `attestation:"none"` stehen (L3 §5.1.3 Schritt 22.3.1) – Touch ID im Chrome-Profil unter macOS konnte sonst nicht anlegen |
| Anmeldung: Bremse, prüfen, Sitzung (§5.1) | Grenze 20 gelungene je Absender und Konto in 60 s → 503 `busy` ohne Prüfung; nach der Prüfung den Zähler im Speicher eintragen; nach `begin` prüfen, ob es den Passkey noch gibt | Sicherheits-Durchsicht C-L1 und R3 |
| `passkey_changed` je Änderung (§11) | je Konto höchstens eine in 10 min, der Rest gesammelt; Adresse in Meldung und Verlauf (`ip`); 10 neue Passkeys je Absender und Konto in einer Stunde, sonst 429 `too_many` | Sicherheits-Durchsicht C-L2 |
| Name wie bei Empfängern (`ValidLabel`) | `model.ValidPasskeyLabel` für neue Passkeys | Sicherheits-Durchsicht C-I1 |
