#!/usr/bin/env bash
# Rückweg von der Go-Fassung auf die PHP-Fassung – NUR am Abend des
# Umschaltens (Entwurf §12.5). Danach wird nach vorn repariert: Je länger Go
# läuft, desto mehr fehlt in den alten Daten und desto mehr Geister-Meldungen
# brächte der Rückweg.
#
# Aufruf auf der VM, als root:
#     sudo bash ~/fw-server-go/rollback.sh [--force]
# --force nur, wenn das Umschalten länger als 12 h her ist und es trotzdem
# sein muss.
#
# Ablauf:
#  1. fw-alarm check-state --list → /root/fw-rueckweg-liste-<Zeit>.txt (und
#     auf den Bildschirm): Empfänger und Stumm-Zustände, wie Go sie zuletzt
#     hatte – zum Vergleich danach.
#  2. fw-alarm (und den Ballast) abschalten und anhalten; warten, bis auf
#     Port 8080 niemand mehr lauscht.
#  3. Nginx und PHP-FPM freigeben (unmask), einschalten und starten. PHP
#     arbeitet auf seinen alten, seit dem Umschalten unberührten Daten.
#  4. Bis zu 5 min warten, bis im Zugriffsprotokoll von Nginx ein Status-Push
#     der Box (POST /api/status.php 200) UND ein Aufruf des Außen-Wächters
#     (POST /api/alive.php 200) stehen – erst dann den Wächter-Timer wieder
#     einschalten (sonst meldete sein erster Lauf aus alten Zeitstempeln „Box
#     OFFLINE“ und „Aussen-Waechter meldet sich nicht“). Fehlt eins, bleibt
#     der Timer aus, und das Skript sagt, wie man ihn später startet.
#  5. Was von Hand bleibt.
#
# Rückgabe: 0 = PHP läuft, Timer an; 4 = PHP läuft, Timer bleibt aus (von
# Hand starten, siehe Ausgabe); 1 = nichts geändert; 2 = falscher Aufruf;
# 3 = ACHTUNG, gerade antwortet keine Fassung.
# Die Ausgabe steht zusätzlich in /root/fw-rueckweg-<Zeit>.log; ein Abbruch
# der SSH-Verbindung hält das Skript nicht an.
set -uo pipefail

bin=/usr/local/bin/fw-alarm
conf=/etc/fw-alarm/config.toml
access_log=/var/log/nginx/fw-alarm.access.log
switch_marker=/etc/fw-alarm/switched-at
root_home=/root
wait_tries=60
wait_step=5
port_tries=30

port=8080
max_age=43200

say() { printf '%s\n' "$*"; }
step() { printf '\n== %s\n' "$*"; }

force=0
case "$#:${1:-}" in
    0:) ;;
    1:--force) force=1 ;;
    *) echo "Aufruf: sudo bash rollback.sh [--force]" >&2; exit 2 ;;
esac
if [ "$(id -u)" -ne 0 ]; then
    echo "rollback.sh muss als root laufen: sudo bash $0" >&2
    exit 2
fi
cd / || exit 1
trap '' HUP PIPE
umask 077
stamp="$(date +%Y%m%d-%H%M%S)"
log="$root_home/fw-rueckweg-$stamp.log"
# tee ignoriert Strg+C (gleiche Prozessgruppe) – sonst endete mit ihm die
# Ausgabe mitten im Rückweg.
exec > >(trap '' INT TERM; exec tee -a -- "$log") 2>&1
say "Protokoll: $log"

unit_active() { systemctl is-active "$1" 2>/dev/null; }
port_users() {
    ss -ltnpH 2>/dev/null | awk -v p=":$port" '{ n = length($4) - length(p); if (n > 0 && substr($4, n + 1) == p) print }'
}

# --- nur am Abend des Umschaltens ---------------------------------------------
switched="$(cat "$switch_marker" 2>/dev/null || true)"
if ! [[ $switched =~ ^[0-9]+$ ]]; then
    say "Kein Zeitpunkt des Umschaltens ($switch_marker) – der Rückweg gilt nur am Abend des Umschaltens."
    if [ "$force" = 0 ]; then
        say "Abbruch, nichts geändert. Muss es trotzdem sein: sudo bash $0 --force"
        exit 1
    fi
    say "--force: es geht trotzdem zurück."
else
    age=$(($(date +%s) - switched))
    if [ "$age" -gt "$max_age" ]; then
        say "Umgeschaltet vor $((age / 3600)) h – der Rückweg gilt nur am Abend des Umschaltens; danach nach vorn reparieren."
        if [ "$force" = 0 ]; then
            say "Abbruch, nichts geändert. Muss es trotzdem sein: sudo bash $0 --force"
            exit 1
        fi
        say "--force: es geht trotzdem zurück."
    fi
fi

# --- 1. Liste aufheben --------------------------------------------------------
step "Empfänger und Stumm-Zustände der Go-Fassung aufheben"
list="$root_home/fw-rueckweg-liste-$stamp.txt"
if sudo -u fwalarm "$bin" check-state --list --config "$conf" > "$list" 2>&1; then
    cat -- "$list"
    say "Gespeichert: $list"
else
    cat -- "$list"
    say "WARNUNG: check-state --list gescheitert (oben) – ohne Liste weiter; Stand vergleichen mit der letzten Sicherung (bash server/go/backup.sh)."
fi

# --- 2. Go anhalten -------------------------------------------------------------
# Von hier, bis PHP läuft, werden Strg+C und TERM überhört (auch von den
# Befehlen dazwischen – sie erben das): Ein Abbruch zwischen „Go aus“ und
# „PHP an“ ließe keine Fassung laufen.
trap '' INT TERM
step "fw-alarm und Ballast abschalten und anhalten"
say "(Strg+C wirkt erst wieder, wenn die PHP-Fassung läuft.)"
systemctl disable --now fw-alarm
systemctl disable --now fw-alarm-ballast || say "Hinweis: fw-alarm-ballast war nicht eingeschaltet oder fehlt."
case "$(unit_active fw-alarm)" in
    active | activating | reloading | deactivating)
        say "Abbruch: fw-alarm läuft noch ($(unit_active fw-alarm)) – Nginx und PHP-FPM bleiben aus, die Go-Fassung antwortet weiter."
        # Abgeschaltet, aber laufend hieße: Nach einem Neustart der VM liefe
        # gar kein Server mehr. Also wieder einschalten – genau einer.
        if systemctl enable fw-alarm; then
            say "fw-alarm ist wieder eingeschaltet (startet auch nach einem Neustart der VM)."
        else
            say "ACHTUNG: fw-alarm ließ sich nicht wieder einschalten – nach einem Neustart liefe kein Server: sudo systemctl enable fw-alarm"
        fi
        say "Nachsehen: systemctl status fw-alarm; dann rollback.sh noch einmal."
        exit 1
        ;;
esac
i=0
while users="$(port_users)" && [ -n "$users" ]; do
    i=$((i + 1))
    if [ "$i" -gt "$port_tries" ]; then
        say ""
        say "ACHTUNG: fw-alarm ist aus, aber auf Port $port lauscht noch: $(tr '\n' ' ' <<<"$users")"
        say "Nginx wird so nicht gestartet – gerade antwortet keine Fassung. Nachsehen: sudo ss -ltnp"
        say "Ist der Port frei: rollback.sh noch einmal. Die Box alarmiert unabhängig davon direkt über Bark."
        exit 3
    fi
    sleep 1
done

# --- 3. PHP zurück --------------------------------------------------------------
step "Nginx und PHP-FPM freigeben und starten"
offset=0
[ -f "$access_log" ] && offset="$(wc -c < "$access_log" | tr -d ' ')"
systemctl unmask nginx php8.3-fpm
systemctl enable --now php8.3-fpm nginx
a1="$(unit_active php8.3-fpm)"
a2="$(unit_active nginx)"
if [ "$a1" != active ] || [ "$a2" != active ]; then
    say ""
    say "ACHTUNG: PHP-FPM ist '$a1', Nginx '$a2' – gerade antwortet keine Fassung."
    say "Von Hand: sudo systemctl unmask nginx php8.3-fpm && sudo systemctl enable --now php8.3-fpm nginx"
    say "          systemctl status nginx php8.3-fpm; journalctl -u nginx -u php8.3-fpm -n 30"
    say "Oder zurück nach vorn: sudo systemctl enable --now fw-alarm"
    exit 3
fi
say "Die PHP-Fassung läuft wieder (auf ihren Daten vom Umschalten)."
trap - INT TERM

# --- 4. Box und Außen-Wächter abwarten, dann der Timer ----------------------------
step "Warten auf einen Status-Push der Box und einen Aufruf des Außen-Wächters (höchstens $((wait_tries * wait_step / 60)) min)"
box=0
watcher=0
for ((i = 0; i <= wait_tries; i++)); do
    if [ -f "$access_log" ]; then
        size="$(wc -c < "$access_log" | tr -d ' ')"
        [ "$size" -ge "$offset" ] || offset=0 # neu angefangen (logrotate)
        fresh="$(tail -c +$((offset + 1)) -- "$access_log")"
        grep -q '"POST /api/status\.php" 200 ' <<<"$fresh" && box=1
        grep -q '"POST /api/alive\.php" 200 ' <<<"$fresh" && watcher=1
    fi
    [ "$box" = 1 ] && [ "$watcher" = 1 ] && break
    [ "$i" -lt "$wait_tries" ] && sleep "$wait_step"
done
[ "$box" = 1 ] && say "Status-Push der Box: angekommen" || say "Status-Push der Box: NICHT angekommen"
[ "$watcher" = 1 ] && say "Aufruf des Außen-Wächters: angekommen" || say "Aufruf des Außen-Wächters: NICHT angekommen"

rc=0
if [ "$box" = 1 ] && [ "$watcher" = 1 ]; then
    step "Wächter-Timer der PHP-Fassung einschalten"
    systemctl enable --now fw-alarm-cron.timer
    if [ "$(unit_active fw-alarm-cron.timer)" = active ]; then
        say "Wächter-Timer läuft."
    else
        say "WARNUNG: fw-alarm-cron.timer läuft nicht (systemctl status fw-alarm-cron.timer)."
        rc=4
    fi
else
    rc=4
    say ""
    say "Der Wächter-Timer bleibt AUS – sein erster Lauf meldete sonst aus alten Zeitstempeln Ausfälle."
    [ "$box" = 1 ] || say "  Es fehlt der Status-Push der Box: Ist die Brücke auf dem NAS noch im Halt (bridge_hold.php)? Läuft die Box?"
    [ "$watcher" = 1 ] || say "  Es fehlt der Aufruf des Außen-Wächters: DSM-Aufgabe fw-alarm-watch auf dem NAS (läuft alle 5 min)."
    say "Später, sobald beide im Protokoll stehen –"
    say "    sudo grep -E '\"POST /api/(status|alive)\\.php\" 200 ' $access_log | tail -n 4"
    say "– den Timer von Hand starten:"
    say "    sudo systemctl enable --now fw-alarm-cron.timer"
fi

# --- 5. Was von Hand bleibt ---------------------------------------------------------
step "Noch von Hand"
say "1. Empfänger und Stumm-Zustände im Dashboard mit der aufgehobenen Liste vergleichen:"
say "       sudo cat $list"
say "   Wer nach dem Umschalten laut oder stumm geschaltet hat, steht in den alten Daten"
say "   anders – im Dashboard nachziehen. Das Gleiche für Empfänger, die in der Zeit dazu-"
say "   kamen oder gingen. Die Box holt sich die Liste danach von selbst neu."
say "2. Ist die Brücke auf dem NAS noch im Halt: bridge_hold.php löschen und die notierten"
say "   Stumm/Laut-Aufrufe nachholen (nas_bridge/README.md)."
say "3. Einspielen und Sichern wieder mit den Skripten der PHP-Fassung (vom PC):"
say "   bash server/deploy.sh HEAD, bash server/backup.sh."
say "4. Ein späteres zweites Umschalten: cutover.sh preflight, stop-timer, Brücke in den Halt,"
say "   cutover.sh switch --force (die Go-Daten von heute bleiben dafür liegen)."
exit "$rc"
