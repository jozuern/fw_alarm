#!/usr/bin/env bash
# Prüft den Aufbau des Alarm-Servers fw-alarm – ohne etwas auszulösen.
#
#     sudo bash ~/fw-server/check.sh local                    auf der VM
#     bash server/check.sh public https://alarm.tunero.dev    von überall
#
# Pro Fall eine Zeile "PASS <fall>" oder "FAIL <fall>: <warum>"; Rückgabe 1,
# sobald ein Fall scheitert. "INFO …"-Zeilen sind keine Fehler: Eine aktive
# Probe-Sperre steht als "INFO send-guard aktiv bis <HH:MM>" da (nur während
# einer bewusst gesetzten Probe erwartet, sonst nie), ebenso die Hinweise von
# fw-alarm health.
#
# local (als root): fw-alarm health; Besitzer und Rechte von Datenordner
# (fwalarm, 0700) und config.toml (root:fwalarm, 0640); Stand des Programms
# = eingespielter Stand = Stand des laufenden Servers; Dienst aktiv und
# eingeschaltet; nginx und php8.3-fpm nicht aktiv und maskiert oder gar
# nicht installiert, der Wächter-Timer der PHP-Fassung weder aktiv noch
# eingeschaltet (oder fort); listen aus config.toml: Seit dem 06.12.2026 ist
# das der Unix-Socket (unix:/run/fw-alarm/http.sock) – dann lauscht auf 8080
# niemand mehr; bei einer TCP-Adresse (Rückweg, Standard 127.0.0.1:8080)
# lauscht dort fw-alarm und sonst niemand. Danach die Seitenabrufe gegen den
# Server direkt (über den Socket bzw. die Adresse).
# public: die Seitenabrufe über die öffentliche Adresse, dazu ein Aufruf wie
# von der Box (TLS 1.2, kein Accept), ein Kurzbefehl ohne Accept und TLS 1.2.
#
# Gesendet werden nur harmlose Anfragen: Seitenabrufe, ein Status-Push OHNE
# gültiges Token, Mute-Aufrufe mit einem ungültigen Token (ändern nichts;
# der Fall no-accept zählt als EIN Fehlversuch in der Mute-Bremse des
# Absenders - Grenze 20 in 15 min). Mit CHECK_USER/CHECK_PASS in der
# Umgebung wird zusätzlich die Anmeldung geprüft (nur Test-Zugänge).
set -uo pipefail

bin=/usr/local/bin/fw-alarm
conf=/etc/fw-alarm/config.toml
state_dir=/var/lib/fw-alarm
rev_file=/usr/local/lib/fw-alarm/deployed-rev

mode="${1:-}"
base=""
case "$mode" in
    local) ;;
    public)
        base="${2:-}"
        base="${base%/}"
        [ -n "$base" ] || mode=""
        ;;
    *) mode="" ;;
esac
if [ -z "$mode" ]; then
    echo "Aufruf: sudo bash check.sh local | bash check.sh public <https://adresse>" >&2
    exit 2
fi

fails=0
pass() { echo "PASS $1"; }
fail() { echo "FAIL $1: $2"; fails=$((fails + 1)); }
info() { echo "INFO $*"; }

# curl-Zusatz für einen Server auf einem Unix-Socket (nur local).
curl_via=()

if [ "$mode" = local ]; then
    if [ "$(id -u)" -ne 0 ]; then
        echo "check.sh local braucht root: sudo bash check.sh local" >&2
        exit 2
    fi

    # --- health -------------------------------------------------------------
    health="$(sudo -u fwalarm "$bin" health --config "$conf" 2>&1)"
    health_rc=$?
    if [ "$health_rc" -eq 0 ]; then
        pass health
    else
        fail health "$(tr '\n' ' ' <<<"$health" | head -c 300)"
    fi
    guard="$(sed -n 's/^send_guard=aktiv bis \([0-9][0-9]:[0-9][0-9]\).*/\1/p' <<<"$health" | head -n 1)"
    [ -z "$guard" ] || info "send-guard aktiv bis $guard"
    while IFS= read -r h; do
        [ -z "$h" ] || info "hint: $h"
    done < <(sed -n 's/^hint=//p' <<<"$health")

    # --- Rechte -------------------------------------------------------------
    st="$(stat -c '%U %a' "$state_dir" 2>/dev/null || true)"
    if [ "$st" = "fwalarm 700" ]; then pass state-dir; else fail state-dir "$state_dir ist '${st:-fehlt}', erwartet 'fwalarm 700'"; fi
    st="$(stat -c '%U:%G %a' "$conf" 2>/dev/null || true)"
    if [ "$st" = "root:fwalarm 640" ]; then pass config-file; else fail config-file "$conf ist '${st:-fehlt}', erwartet 'root:fwalarm 640'"; fi

    # --- Stand: Programm = eingespielt = laufender Server -------------------
    prog="$("$bin" version 2>/dev/null || true)"
    deployed="$(cut -d' ' -f1 "$rev_file" 2>/dev/null || true)"
    running="$(sed -n 's/^version=//p' <<<"$health" | head -n 1)"
    if [ -n "$prog" ] && [ "$prog" = "$deployed" ] && [ "$prog" = "$running" ]; then
        pass version
    else
        fail version "Programm '${prog:-?}', eingespielt '${deployed:-?}' ($rev_file), laufender Server '${running:-?}'"
    fi

    # --- Dienste ------------------------------------------------------------
    a="$(systemctl is-active fw-alarm 2>/dev/null)"
    e="$(systemctl is-enabled fw-alarm 2>/dev/null)"
    if [ "$a" = active ] && [ "$e" = enabled ]; then pass unit; else fail unit "fw-alarm ist ${a:-?}/${e:-?}, erwartet active/enabled"; fi
    # Nginx und PHP-FPM der abgelösten PHP-Fassung dürfen nie wieder laufen
    # (die VM startet für Updates von selbst neu – PHP antwortete sonst auf
    # alten Daten): nicht aktiv UND maskiert – oder gar nicht mehr
    # installiert (is-enabled sagt dann not-found oder nichts). Ebenso
    # der Wächter-Timer der PHP-Fassung: Er liefe auf den eingefrorenen
    # Daten und meldete „Box OFFLINE“ und „wieder laut“.
    bad=""
    for u in nginx php8.3-fpm; do
        a="$(systemctl is-active "$u" 2>/dev/null)"
        e="$(systemctl is-enabled "$u" 2>/dev/null)"
        case "$a" in active | activating | reloading | deactivating) bad="$bad $u=$a" ;; esac
        case "$e" in masked | masked-runtime | not-found | '') ;; *) bad="$bad $u=$e" ;; esac
    done
    a="$(systemctl is-active fw-alarm-cron.timer 2>/dev/null)"
    e="$(systemctl is-enabled fw-alarm-cron.timer 2>/dev/null)"
    case "$a" in active | activating | reloading) bad="$bad fw-alarm-cron.timer=$a" ;; esac
    case "$e" in enabled | enabled-runtime | alias | static | indirect | generated) bad="$bad fw-alarm-cron.timer=$e" ;; esac
    if [ -z "$bad" ]; then pass old-services; else fail old-services "noch aktiv, eingeschaltet oder nicht maskiert:$bad"; fi

    # --- Port: genau fw-alarm -----------------------------------------------
    # listen aus config.toml: nur Schlüssel vor der ersten [Tabelle], Wert in
    # "…" oder '…', danach höchstens ein Kommentar. Fehlt die Zeile, gilt der
    # Standard des Programms; steht sie da, ist aber so nicht lesbar: FAIL.
    listen_raw="$(awk '
        /^[ \t]*\[/ { exit }
        /^[ \t]*listen[ \t]*=/ { n++ }
        {
            if (!match($0, /^[ \t]*listen[ \t]*=[ \t]*/)) next
            rest = substr($0, RLENGTH + 1)
            q = substr(rest, 1, 1)
            if (q != "\"" && q != "\047") { v = ""; ok = 0; next }
            rest = substr(rest, 2)
            i = index(rest, q)
            if (i == 0 || substr(rest, i + 1) !~ /^[ \t]*(#.*)?$/) { v = ""; ok = 0; next }
            v = substr(rest, 1, i - 1); ok = 1
        }
        END { if (n == 0) print "-"; else if (ok) print "=" v; else print "?" }
    ' "$conf" 2>/dev/null)"
    listen_bad=""
    case "$listen_raw" in
        "=") listen_bad="listen in $conf ist leer" ;;
        =*) listen="${listen_raw#=}" ;;
        "-" | "") listen="127.0.0.1:8080" ;;
        *) listen_bad="listen in $conf nicht lesbar (erwartet listen = \"…\")" ;;
    esac
    sockets="$(ss -ltnpH 2>/dev/null || true)"
    on_port() { awk -v p=":$1" '{ n = length($4) - length(p); if (n > 0 && substr($4, n + 1) == p) print }' <<<"$sockets"; }
    port_bad="$listen_bad"
    [ -z "$listen_bad" ] || listen="ungelesen:"
    case "$listen" in
        ungelesen:) ;;
        unix:*)
            sock="${listen#unix:}"
            curl_via=(--unix-socket "$sock")
            base="http://localhost"
            other="$(on_port 8080)"
            [ -z "$other" ] || port_bad="auf 8080 lauscht noch: $(tr '\n' ' ' <<<"$other")"
            ;;
        *)
            base="http://$listen"
            port="${listen##*:}"
            mine="$(on_port "$port")"
            [ "$port" = 8080 ] || mine="$mine"$'\n'"$(on_port 8080)"
            mine="$(sed '/^$/d' <<<"$mine")"
            if [ -z "$mine" ]; then
                port_bad="auf $listen lauscht niemand"
            else
                # Jede Zeile: Adresse genau listen, Prozess(e) nur fw-alarm.
                while IFS= read -r l; do
                    addr="$(awk '{print $4}' <<<"$l")"
                    procs="$(grep -o '("[^"]*",' <<<"$l" | sort -u | tr -d '(",' | tr '\n' ' ')"
                    if [ "$addr" != "$listen" ] || [ "$procs" != "fw-alarm " ]; then
                        port_bad="$port_bad $addr=${procs:-?}"
                    fi
                done <<<"$mine"
                [ -z "$port_bad" ] || port_bad="erwartet nur fw-alarm auf $listen, gefunden:$port_bad"
            fi
            ;;
    esac
    if [ -z "$port_bad" ]; then pass port; else fail port "$port_bad"; fi
fi

# --- Seitenabrufe ---------------------------------------------------------------
VENDOR_PATH="/assets/vendor/htm-preact-3.1.1.umd.js"
VENDOR_SHA256_B64="YsT/6kAAeMDtp/Q1sicmtJYevfdMhQbxiOkr7EHYrFE="

tmp="$(mktemp -d "${HOME:?}/.fw-check.XXXXXXXXXX")"
trap 'rm -rf "$tmp"' EXIT
chmod 700 "$tmp"
ftmp="$tmp"
if command -v cygpath >/dev/null 2>&1; then
    ftmp="$(cygpath -m "$tmp")"
fi

# req <curl-Argumente…>: setzt $code (000 = keine Verbindung), Kopfzeilen in
# $tmp/h, Rumpf in $tmp/b.
code=000
req() {
    : > "$tmp/h"
    : > "$tmp/b"
    code="$(curl -sS --max-time 25 "${curl_via[@]}" -o "$ftmp/b" -D "$ftmp/h" -w '%{http_code}' "$@" 2> "$tmp/e")" || code=000
}
hdr() { grep -i "^$1:" "$tmp/h" | tail -n 1 | sed 's/^[^:]*:[[:space:]]*//' | tr -d '\r'; }
has_hdr() { grep -qi "^$1:" "$tmp/h"; }
snip() { head -c 80 "$tmp/b" | tr '\r\n' '  '; }
why() { echo "HTTP $code $(snip)$(head -c 120 "$tmp/e" | tr '\r\n' '  ')"; }

# --- login-page + headers ---------------------------------------------------
req "$base/"
if [ "$code" = 200 ] && grep -q 'login-card' "$tmp/b"; then pass login-page; else fail login-page "$(why)"; fi
miss=""
has_hdr 'Content-Security-Policy' || miss="$miss Content-Security-Policy"
hdr 'Cache-Control' | grep -qi 'no-store' || miss="$miss Cache-Control:no-store"
if [ "$mode" = public ]; then
    has_hdr 'Strict-Transport-Security' || miss="$miss Strict-Transport-Security"
fi
if [ -z "$miss" ]; then pass headers; else fail headers "fehlt:$miss"; fi

# --- classic (alte Lesezeichen: nur 302 auf index.php) ------------------------
req "$base/classic.php"
loc="$(hdr Location)"
case "$code $loc" in
    "302 index.php" | "302 "*/index.php) pass classic ;;
    *) fail classic "$(why) Location: ${loc:-fehlt}" ;;
esac

# --- api-401 ----------------------------------------------------------------
req "$base/dashboard_api.php?action=status"
if [ "$code" = 401 ]; then pass api-401; else fail api-401 "$(why)"; fi

# --- health.php gibt es nicht mehr (auch nicht von innen) --------------------
req "$base/api/health.php"
if [ "$code" = 404 ]; then pass health-hidden; else fail health-hidden "$(why)"; fi

# --- status-403 (Status-Push ohne Token) --------------------------------------
req -d '' "$base/api/status.php"
if [ "$code" = 403 ]; then pass status-403; else fail status-403 "$(why)"; fi

# --- deny: alles außerhalb der Tabelle ist 404 ---------------------------------
bad=""
for p in /config.php /config.toml /state.json /data/index.php /lib/common.php /cron/check_offline.php /SETUP.md; do
    req "$base$p"
    [ "$code" = 404 ] || bad="$bad $p=$code"
done
if [ -z "$bad" ]; then pass deny; else fail deny "nicht 404:$bad"; fi

# --- mime: Dateitypen der festen Dateien --------------------------------------
bad=""
req "$base/assets/app/main.js"
case "$code $(hdr 'Content-Type')" in
    "200 application/javascript"*) ;;
    *) bad="$bad main.js=$code/$(hdr 'Content-Type')" ;;
esac
req "$base/assets/app.css"
case "$code $(hdr 'Content-Type')" in
    "200 text/css"*) ;;
    *) bad="$bad app.css=$code/$(hdr 'Content-Type')" ;;
esac
req "$base/manifest.json"
case "$code $(hdr 'Content-Type')" in
    "200 application/json"*) ;;
    *) bad="$bad manifest.json=$code/$(hdr 'Content-Type')" ;;
esac
req "$base$VENDOR_PATH"
sum="$(openssl dgst -sha256 -binary < "$tmp/b" | openssl base64)"
if [ "$code" != 200 ] || [ "$sum" != "$VENDOR_SHA256_B64" ]; then
    bad="$bad vendor=$code/$sum"
fi
if [ -z "$bad" ]; then pass mime; else fail mime "$bad"; fi

if [ "$mode" = public ]; then
    # --- esp32-ua: Aufruf wie von der Box (HTTP/1.1, TLS 1.2, kein Accept) --
    # Erwartet: das 403 der APP ("FORBIDDEN"), keine Sperrseite von Cloudflare.
    req --http1.1 --tlsv1.2 --tls-max 1.2 -A 'ESP32HTTPClient' -H 'Accept:' \
        -d 'token=check-sh-kein-token&device_id=check-sh' "$base/api/status.php"
    if [ "$code" = 403 ] && [ "$(tr -d '\r\n' < "$tmp/b")" = "FORBIDDEN" ] \
        && ! has_hdr 'cf-mitigated' && ! grep -qi 'cloudflare' "$tmp/b"; then
        pass esp32-ua
    else
        fail esp32-ua "$(why) cf-mitigated=$(hdr 'cf-mitigated')"
    fi

    # --- no-accept: Kurzbefehl ohne Accept-Kopfzeile ------------------------
    req -A 'Kurzbefehle/1.0' -H 'Accept:' "$base/api/mute.php?t=invalid&state=on"
    if { [ "$code" = 404 ] || [ "$code" = 429 ]; } && head -n 1 "$tmp/b" | tr -d '\r' | grep -qx 'ok=0' \
        && ! has_hdr 'cf-mitigated'; then
        pass no-accept
    else
        fail no-accept "$(why) cf-mitigated=$(hdr 'cf-mitigated')"
    fi

    # --- tls12: Die Box kann nur TLS 1.2 ------------------------------------
    req --tlsv1.2 --tls-max 1.2 -I "$base/"
    if [ "$code" = 200 ]; then pass tls12; else fail tls12 "$(why)"; fi
fi

# --- head-mute: Link-Vorschau per HEAD darf nichts kaputt machen -------------
req --http1.1 -I "$base/api/mute.php?t=invalid&state=on"
if [ "$code" != 000 ] && [ "$code" -lt 500 ]; then
    pass head-mute
else
    fail head-mute "HTTP $code $(head -c 120 "$tmp/e" | tr '\r\n' '  ')"
fi

# --- login (nur mit CHECK_USER/CHECK_PASS) ------------------------------------
if [ -n "${CHECK_USER:-}" ]; then
    # Passwort über eine Datei übergeben, nicht in der Prozessliste zeigen.
    printf '%s' "${CHECK_PASS:-}" > "$tmp/p"
    req -c "$ftmp/jar" -H 'Sec-Fetch-Site: same-origin' \
        --data-urlencode 'action=login' --data-urlencode "user=$CHECK_USER" \
        --data-urlencode "password@$ftmp/p" "$base/"
    rm -f "$tmp/p"
    # Über HTTPS heißt das Sitzungs-Cookie __Host-boss925_dashboard (nur so
    # kann keine Seite unter einer Nachbar-Adresse eins unterschieben), direkt
    # auf der VM über http boss925_dashboard.
    name=boss925_dashboard
    [ "$mode" = public ] && name=__Host-boss925_dashboard
    cookie="$(grep -i '^Set-Cookie:' "$tmp/h" | grep "^[^:]*:[[:space:]]*$name=" | grep -vi 'deleted' | tail -n 1 | tr -d '\r')"
    bad=""
    [ "$code" = 302 ] || bad="$bad HTTP=$code"
    [ -n "$cookie" ] || bad="$bad Cookie-$name-fehlt"
    [ "$(hdr 'Location')" = "index.php" ] || bad="$bad Location=$(hdr 'Location')"
    grep -qi 'HttpOnly' <<< "$cookie" || bad="$bad HttpOnly"
    grep -qiE 'path=/(;|$)' <<< "$cookie" || bad="$bad Path=/"
    grep -qi 'expires=' <<< "$cookie" || bad="$bad Expires"
    if [ "$mode" = public ]; then
        grep -qiE '; *secure' <<< "$cookie" || bad="$bad Secure"
    fi
    ! grep -qi 'domain=' <<< "$cookie" || bad="$bad Domain"
    if [ -z "$bad" ]; then
        req -b "$ftmp/jar" "$base/dashboard_api.php?action=status"
        if [ "$code" != 200 ] || [ "$(head -c 1 "$tmp/b")" != "{" ]; then
            bad="$bad status-nach-login=$code"
        fi
    fi
    if [ -z "$bad" ]; then pass login; else fail login "$bad"; fi
fi

[ "$fails" -eq 0 ]
