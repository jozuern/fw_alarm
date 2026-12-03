#!/usr/bin/env bash
# Umschalten von der PHP-Fassung auf die Go-Fassung des Dashboards – auf der
# VM, als root, aus einer Kopie von server/go im EIGENEN Home-Ordner (nie
# /tmp):
#     sudo bash ~/fw-server-go/cutover.sh preflight
#     sudo bash ~/fw-server-go/cutover.sh stop-timer
#     sudo bash ~/fw-server-go/cutover.sh switch [--force]
#     sudo bash ~/fw-server-go/cutover.sh stage /var/lib/fw-alarm-trial
# Der Ablauf des Abends (Brücke, Prüfungen, Rückweg): server/README.md,
# Teil „Go-Fassung“.
#
# preflight   Liest nur: letzte Zeile des PHP-Wächters (beginnt mit WEB_OK,
#             kein STATE_WRITE_FAILED, höchstens 60 min alt), bark_key_status
#             in config.php gesetzt (die Probe-Sperre braucht ihn),
#             fw-alarm import-php --preflight (Demo aus, kein Alarm, kein
#             offener Befehl, niemand „Evtl. stumm“ …). Nennt die
#             Offline-Schwelle = Frist für das Aufheben des Brücken-Halts.
# stop-timer  Wächter-Timer der PHP-Fassung anhalten und abschalten, einen
#             laufenden Lauf abwarten.
# switch      Nginx und PHP-FPM anhalten, abschalten UND maskieren (die VM
#             startet für Updates von selbst neu – PHP darf danach nicht
#             wieder antworten) → die Vorab-Prüfung noch einmal, jetzt auf
#             Daten, die sich nicht mehr ändern → letzte Sicherung der alten
#             Daten nach /root/fw-alarm-php-sicherung/ → Übernahme nach
#             /var/lib/fw-alarm, IMMER mit --send-guard-minutes 90 (der neue
#             Server sendet die ersten 90 min an niemanden außer den Admin),
#             nie mit --scrub-keys → config.toml an ihren Platz (root:fwalarm
#             0640) → check-config, check-state → Ballast (nur wenn
#             /etc/fw-alarm/ballast existiert) → fw-alarm einschalten und
#             starten → fw-alarm health.
#             Scheitert ein Schritt VOR dem Start von fw-alarm (auch Strg+C):
#             Ballast wieder aus, Nginx und PHP-FPM wieder freigeben und
#             starten, Rückgabe 1.
#             Danach nicht mehr – dann ist der Rückweg rollback.sh; ein
#             Strg+C beim Einschalten von fw-alarm nennt den wirklichen
#             Stand (systemctl) und gibt 3 zurück.
#             --force nur für ein zweites Umschalten (nach rollback.sh).
# stage       Übernahme für die Probe in /var/lib/fw-alarm-trial (nur dieser
#             Ordner, kein Verweis – er gehört der Probe-Unit): fasst keinen Dienst an,
#             IMMER --scrub-keys (in der Probe gibt es keinen echten
#             Bark-Key); schreibt /etc/fw-alarm-trial/config.toml mit
#             bark_host = "http://127.0.0.1:9" (geschlossener Port), listen
#             127.0.0.1:8082, eigenem Steuer-Socket und state_dir = /var/lib/fw-alarm-trial
#             und prüft als Letztes, dass bark_host genau dieser Port ist.
#
# config.php wird als JSON in einen eigenen Ordner von fwalarm ausgegeben
# (/var/lib/fw-alarm-cutover, 0700), nicht in den Home-Ordner von root: Die
# Übernahme muss als fwalarm laufen (ihm gehört der Datenordner) und die
# Datei lesen – /root darf fwalarm nicht lesen. fwalarm darf config.php
# ohnehin lesen; die Kopie gibt niemandem mehr als vorher. Der Ordner wird in
# jedem Ausgang gelöscht. Nie /tmp.
#
# Rückgabe: 0 = erledigt; 1 = abgebrochen (switch: nichts geändert bzw. PHP
# läuft wieder); 2 = falscher Aufruf; 3 = ACHTUNG, von Hand nachsehen
# (switch: fw-alarm läuft nicht gesund, Strg+C beim Einschalten von
# fw-alarm, oder PHP ließ sich nicht wieder starten).
#
# Jeder Lauf schreibt seine Ausgabe zusätzlich nach /root/fw-cutover-*.log.
# Ein Abbruch der SSH-Verbindung hält switch nicht an (HUP wird ignoriert) –
# danach dort nachlesen: sudo ls -t /root/fw-cutover-*.log
set -uo pipefail

bin=/usr/local/bin/fw-alarm
conf=/etc/fw-alarm/config.toml
state_dir=/var/lib/fw-alarm
work=/var/lib/fw-alarm-cutover
php_root=/srv/fw-alarm
ballast_flag=/etc/fw-alarm/ballast
switch_marker=/etc/fw-alarm/switched-at
unit_file=/etc/systemd/system/fw-alarm.service
trial_conf=/etc/fw-alarm-trial/config.toml
trial_dir=/var/lib/fw-alarm-trial
root_home=/root
health_tries=30
port_tries=10
cron_wait_tries=160

php_data="$php_root/data"
php_conf="$php_root/app/config.php"
conf_dir="${conf%/*}"
old_backup_dir="$root_home/fw-alarm-php-sicherung"
port=8080
# Die alte Fassung muss mindestens so lange still sein, wie ein Lauf des
# Wächter-Timers höchstens auseinanderliegt (15 min) – 60 min heißt: der
# Timer lief zuletzt noch.
checker_max_age=3600

usage() {
    echo "Aufruf: sudo bash cutover.sh preflight | stop-timer | switch [--force] | stage /var/lib/fw-alarm-trial" >&2
    exit 2
}

say() { printf '%s\n' "$*"; }
step() { printf '\n== %s\n' "$*"; }

need_root() {
    if [ "$(id -u)" -ne 0 ]; then
        echo "cutover.sh muss als root laufen: sudo bash $0 $*" >&2
        exit 2
    fi
}

# Ausgabe zusätzlich in ein Protokoll im Home-Ordner von root (0600).
start_log() {
    umask 077
    local log
    log="$root_home/fw-cutover-$1-$(date +%Y%m%d-%H%M%S).log"
    # tee ignoriert Strg+C (gleiche Prozessgruppe) – sonst endete mit ihm die
    # Ausgabe, während die Wiederherstellung noch läuft.
    exec > >(trap '' INT TERM; exec tee -a -- "$log") 2>&1
    say "Protokoll: $log"
}

remove_work() { rm -rf -- "$work"; }
trap remove_work EXIT

# Die Daten der PHP-Fassung gehören fwalarm; alles, was sie liest, läuft als
# fwalarm (auch die Ausgabe von config.php – root führt keinen PHP-Code aus).
as_fw() { sudo -u fwalarm "$@"; }

php_export='$c = require $argv[1];
if (!is_array($c)) { fwrite(STDERR, "config.php liefert kein Array\n"); exit(1); }
$j = json_encode($c, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE);
if ($j === false) { fwrite(STDERR, "json_encode: " . json_last_error_msg() . "\n"); exit(1); }
umask(077);
exit(file_put_contents($argv[2], $j . "\n") === false ? 1 : 0);'
php_has_status='$c = require $argv[1];
exit(is_array($c) && trim((string)($c["bark_key_status"] ?? "")) !== "" ? 0 : 1);'

# config.php → $work/config.json (frischer Ordner, fwalarm, 0700).
export_json() {
    remove_work
    install -d -o fwalarm -g fwalarm -m 0700 "$work" || return 1
    as_fw php -r "$php_export" "$php_conf" "$work/config.json" || return 1
    [ -s "$work/config.json" ]
}

unit_active() { systemctl is-active "$1" 2>/dev/null; }
unit_enabled() { systemctl is-enabled "$1" 2>/dev/null; }

# Zeilen von ss, die auf Port $port lauschen.
port_users() {
    ss -ltnpH 2>/dev/null | awk -v p=":$port" '{ n = length($4) - length(p); if (n > 0 && substr($4, n + 1) == p) print }'
}

# Die letzte Zeile des PHP-Wächters aus dem Journal: nur seine eigene
# Ausgabe (stdout des Dienstes), nicht die Zeilen von systemd.
checker_line() {
    journalctl _SYSTEMD_UNIT=fw-alarm-cron.service _TRANSPORT=stdout -n 1 -o short-unix --no-pager -q 2>/dev/null | tail -n 1
}

check_checker_line() {
    local line ts msg age bad=0
    line="$(checker_line)"
    if [ -z "$line" ]; then
        say "VERBIETET: keine Ausgabe des PHP-Wächters im Journal (journalctl -u fw-alarm-cron.service) – läuft der Wächter-Timer?"
        return 1
    fi
    ts="${line%% *}"
    ts="${ts%%.*}"
    msg="$(sed 's/^[^ ]* [^ ]* [^ ]*: //' <<<"$line")"
    say "Letzte Zeile des PHP-Wächters: $msg"
    case "$ts" in
        '' | *[!0-9]*)
            say "VERBIETET: Zeitpunkt der letzten Zeile des PHP-Wächters nicht lesbar"
            return 1
            ;;
    esac
    age=$(($(date +%s) - ts))
    if [ "$age" -gt "$checker_max_age" ]; then
        say "VERBIETET: der PHP-Wächter lief zuletzt vor $((age / 60)) min (höchstens $((checker_max_age / 60)) min) – läuft der Wächter-Timer?"
        bad=1
    fi
    case "$msg" in
        WEB_OK*) ;;
        *) say "VERBIETET: die letzte Zeile des PHP-Wächters beginnt nicht mit WEB_OK – erst die Störung beheben"; bad=1 ;;
    esac
    case "$msg" in
        *STATE_WRITE_FAILED*) say "VERBIETET: der PHP-Wächter konnte seinen Zustand nicht speichern (STATE_WRITE_FAILED)"; bad=1 ;;
    esac
    return "$bad"
}

check_bark_status() {
    if as_fw php -r "$php_has_status" "$php_conf"; then
        say "bark_key_status: in config.php gesetzt"
        return 0
    fi
    say "VERBIETET: bark_key_status ist in config.php nicht gesetzt – die Probe-Sperre braucht ihn (nur an ihn darf der neue Server in den ersten 90 min senden)"
    return 1
}

# Die ganze Vorab-Prüfung; setzt $threshold (Zeile „Offline-Schwelle: …“).
threshold=""
run_preflight() {
    local bad=0 out rc
    check_checker_line || bad=1
    check_bark_status || bad=1
    if export_json; then
        out="$(as_fw "$bin" import-php --preflight --data "$php_data" --config-json "$work/config.json" 2>&1)"
        rc=$?
        printf '%s\n' "$out"
        threshold="$(grep '^Offline-Schwelle:' <<<"$out" | head -n 1)"
        if [ "$rc" -ne 0 ]; then
            say "VERBIETET: fw-alarm import-php --preflight nennt Gründe dagegen (Rückgabe $rc, siehe oben)"
            bad=1
        fi
    else
        say "VERBIETET: config.php ließ sich nicht als JSON ausgeben (Meldung oben)"
        bad=1
    fi
    return "$bad"
}

# ---------------------------------------------------------------------------
cmd_preflight() {
    step "Vorab-Prüfung (liest nur, ändert nichts)"
    if run_preflight; then
        remove_work
        say ""
        say "Ergebnis: Umschalten möglich."
        say "${threshold:-Offline-Schwelle: nicht ermittelt (Ausgabe von import-php oben ansehen)}"
        say "Merken: Der Halt der Brücke muss innerhalb dieser Frist nach dem Start von fw-alarm aufgehoben sein."
        exit 0
    fi
    remove_work
    say ""
    say "Ergebnis: heute NICHT umschalten (Gründe oben, jeweils „VERBIETET“)."
    exit 1
}

# ---------------------------------------------------------------------------
cron_running() {
    case "$(unit_active fw-alarm-cron.service)" in
        active | activating | deactivating | reloading | refreshing) return 0 ;;
    esac
    return 1
}

cmd_stop_timer() {
    local i
    step "Wächter-Timer der PHP-Fassung anhalten und abschalten"
    if ! systemctl disable --now fw-alarm-cron.timer; then
        say "FEHLER: systemctl disable --now fw-alarm-cron.timer gescheitert."
        exit 1
    fi
    i=0
    while cron_running; do
        [ "$i" -gt 0 ] || say "Ein Lauf des Wächters läuft noch – warte, bis er fertig ist …"
        i=$((i + 1))
        if [ "$i" -gt "$cron_wait_tries" ]; then
            say "FEHLER: Der Lauf (fw-alarm-cron.service) ist noch nicht fertig. Nachsehen: journalctl -u fw-alarm-cron.service -n 20 – dann cutover.sh stop-timer noch einmal."
            exit 1
        fi
        sleep 2
    done
    case "$(unit_active fw-alarm-cron.timer) $(unit_enabled fw-alarm-cron.timer)" in
        "active "* | *" enabled" | *" enabled-runtime")
            say "FEHLER: fw-alarm-cron.timer ist noch aktiv oder eingeschaltet (systemctl status fw-alarm-cron.timer)."
            exit 1
            ;;
    esac
    say "Wächter-Timer aus, kein Lauf mehr offen."
    say "Letzte Zeile des PHP-Wächters: $(checker_line | sed 's/^[^ ]* [^ ]* [^ ]*: //')"
    say "Weiter: Brücke auf dem NAS in den Halt setzen (bridge_hold.php), dann cutover.sh switch."
    exit 0
}

# ---------------------------------------------------------------------------
php_touched=0
ballast_touched=0
phase=before

restore_php() {
    step "Nginx und PHP-FPM wieder freigeben und starten"
    systemctl unmask nginx php8.3-fpm
    systemctl enable --now php8.3-fpm nginx
    local a1 a2
    a1="$(unit_active php8.3-fpm)"
    a2="$(unit_active nginx)"
    if [ "$a1" != active ] || [ "$a2" != active ]; then
        say ""
        say "ACHTUNG: PHP-FPM ist '$a1', Nginx '$a2' – gerade antwortet WEDER die PHP- NOCH die Go-Fassung."
        say "Von Hand: sudo systemctl unmask nginx php8.3-fpm && sudo systemctl enable --now php8.3-fpm nginx"
        say "          systemctl status nginx php8.3-fpm; journalctl -u nginx -u php8.3-fpm -n 30"
        say "Die Box alarmiert unabhängig davon weiter direkt über Bark."
        exit 3
    fi
    say "Die PHP-Fassung läuft wieder (Nginx, PHP-FPM) – auf ihren unveränderten Daten."
}

fail_before_start() {
    say ""
    say "ABBRUCH: $*"
    if [ "$ballast_touched" = 1 ]; then
        step "Ballast wieder ausschalten"
        systemctl disable --now fw-alarm-ballast || say "WARNUNG: fw-alarm-ballast ließ sich nicht ausschalten (systemctl status fw-alarm-ballast)."
    fi
    if [ "$php_touched" = 1 ]; then
        restore_php
        say "Der Wächter-Timer bleibt aus. Erst den Halt der Brücke auf dem NAS aufheben"
        say "(bridge_hold.php löschen, im Halt notierte Stumm/Laut-Aufrufe nachholen), dann:"
        say "    sudo systemctl enable --now fw-alarm-cron.timer"
        if [ -e "$state_dir/state.json" ] || [ -e "$conf" ]; then
            say "Die Übernahme hat schon geschrieben – ein neuer Versuch braucht: cutover.sh switch --force"
        fi
    else
        say "Nichts geändert."
    fi
    remove_work
    exit 1
}

# Strg+C oder TERM während switch. Danach wird jedes weitere überhört (auch
# von den Befehlen, die jetzt noch laufen – sie erben das): Ein zweites
# Strg+C mitten im Wiederherstellen ließe sonst weder PHP noch Go laufen.
on_signal() {
    trap '' INT TERM
    if [ "$phase" = before ]; then
        fail_before_start "abgebrochen (Signal)"
    fi
    say ""
    say "ACHTUNG: abgebrochen (Signal) beim Einschalten von fw-alarm – kein Rückweg von selbst."
    say "Stand jetzt (systemctl is-enabled, is-active):"
    local u
    for u in fw-alarm nginx php8.3-fpm; do
        say "$(printf '    %-11s %s, %s' "$u:" "$(unit_enabled "$u" || true)" "$(unit_active "$u" || true)")"
    done
    say "Ob fw-alarm gesund ist und unter der Probe-Sperre läuft, wurde NICHT mehr geprüft."
    say "Nachsehen: sudo -u fwalarm $bin health --config $conf (send_guard=aktiv bis …?); journalctl -u fw-alarm -n 50"
    say "Zurück auf PHP: sudo bash ~/fw-server-go/rollback.sh"
    exit 3
}

# Letzte Sicherung der alten Daten, im Format von server/backup.sh (Mitglieder
# data/… und app/config.php unter /srv/fw-alarm) – für den Rückweg und für
# das Aufräumen (Aufgabe 37), wenn server/backup.sh sich längst verweigert.
backup_old_data() {
    local name
    install -d -o root -g root -m 0700 "$old_backup_dir" || return 1
    name="$old_backup_dir/fw-alarm-$(date -u +%Y%m%dT%H%M%SZ).tgz"
    if ! tar -czf "$name.part" -C "$php_root" data app/config.php; then
        rm -f -- "$name.part"
        return 1
    fi
    local list
    list="$(tar -tzf "$name.part" 2>/dev/null)" || { rm -f -- "$name.part"; return 1; }
    if ! grep -q '^data/' <<<"$list" || ! grep -qx 'app/config.php' <<<"$list"; then
        say "Sicherung unvollständig (data/ oder app/config.php fehlt)."
        rm -f -- "$name.part"
        return 1
    fi
    chmod 600 "$name.part" && mv -f -- "$name.part" "$name" || return 1
    say "Sicherung der alten Daten: $name"
}

# config.toml aus dem Arbeitsordner an ihren Platz (root:fwalarm 0640). Als
# fwalarm gelesen: Ein Verweis im Ordner von fwalarm brächte root so nie
# dazu, eine fremde Datei zu kopieren.
place_config() {
    local tmpf="$conf_dir/.config.toml.cutover-$$"
    if [ -e "$conf" ]; then
        cp -p -- "$conf" "$conf.vor-umschalten-$(date +%Y%m%d-%H%M%S)" || return 1
    fi
    if ! (umask 077 && as_fw cat -- "$work/config.toml" > "$tmpf") || [ ! -s "$tmpf" ]; then
        rm -f -- "$tmpf"
        return 1
    fi
    chown root:fwalarm "$tmpf" && chmod 0640 "$tmpf" && mv -f -- "$tmpf" "$conf"
}

cmd_switch() {
    local force=$1 a e

    step "Voraussetzungen (ändert nichts)"
    [ -x "$bin" ] || fail_before_start "$bin fehlt – vom PC: bash server/go/deploy.sh --install-only HEAD"
    [ -f "$unit_file" ] || fail_before_start "$unit_file fehlt – erst: sudo bash ~/fw-server-go/setup.sh"
    [ -d "$conf_dir" ] || fail_before_start "$conf_dir fehlt – erst: sudo bash ~/fw-server-go/setup.sh"
    a="$(unit_active fw-alarm-cron.timer)"
    e="$(unit_enabled fw-alarm-cron.timer)"
    case "$a $e" in
        "active "* | *" enabled" | *" enabled-runtime")
            fail_before_start "der Wächter-Timer der PHP-Fassung läuft noch ($a/$e) – erst: sudo bash ~/fw-server-go/cutover.sh stop-timer"
            ;;
    esac
    cron_running && fail_before_start "ein Lauf des PHP-Wächters läuft gerade – erst: sudo bash ~/fw-server-go/cutover.sh stop-timer"
    case "$(unit_active fw-alarm)" in
        active | activating | reloading)
            fail_before_start "fw-alarm läuft schon (systemctl status fw-alarm) – umgeschaltet ist schon"
            ;;
    esac
    if [ "$force" = 0 ] && { [ -e "$conf" ] || [ -e "$state_dir/state.json" ]; }; then
        fail_before_start "es gibt schon eine Übernahme ($conf bzw. $state_dir/state.json) – ein zweites Umschalten nur mit: cutover.sh switch --force"
    fi
    say "ok"

    # Ab hier gilt: Scheitert etwas vor dem Start von fw-alarm, laufen Nginx
    # und PHP-FPM wieder.
    php_touched=1
    step "Nginx und PHP-FPM anhalten, abschalten und maskieren"
    say "Ab jetzt bis zum Ende dieses Skripts: kein Dashboard, kein Alarm von Hand (die Box alarmiert selbst)."
    systemctl disable --now nginx php8.3-fpm || fail_before_start "systemctl disable --now nginx php8.3-fpm gescheitert"
    systemctl mask nginx php8.3-fpm || fail_before_start "systemctl mask nginx php8.3-fpm gescheitert"
    for u in nginx php8.3-fpm; do
        a="$(unit_active "$u")"
        e="$(unit_enabled "$u")"
        [ "$a" != active ] && [ "$e" = masked ] || fail_before_start "$u ist danach '$a/$e' (erwartet: nicht aktiv, masked)"
    done
    local i=0 users
    while users="$(port_users)" && [ -n "$users" ]; do
        i=$((i + 1))
        [ "$i" -le "$port_tries" ] || fail_before_start "auf Port $port lauscht noch: $(tr '\n' ' ' <<<"$users")"
        sleep 1
    done

    step "Vorab-Prüfung noch einmal – jetzt auf Daten, die sich nicht mehr ändern"
    run_preflight || fail_before_start "die Vorab-Prüfung verbietet das Umschalten (siehe oben)"

    step "Letzte Sicherung der alten Daten"
    backup_old_data || fail_before_start "Sicherung der alten Daten nach $old_backup_dir gescheitert"

    step "Übernahme nach $state_dir (Probe-Sperre 90 min)"
    install -d -o fwalarm -g fwalarm -m 0700 "$state_dir" || fail_before_start "$state_dir nicht anlegbar"
    local args=(import-php --data "$php_data" --config-json "$work/config.json"
        --out-state "$state_dir" --out-config "$work/config.toml" --send-guard-minutes 90)
    [ "$force" = 0 ] || args+=(--force)
    as_fw "$bin" "${args[@]}" || fail_before_start "fw-alarm import-php gescheitert (Meldung oben)"

    step "config.toml an ihren Platz ($conf, root:fwalarm 0640)"
    place_config || fail_before_start "config.toml ließ sich nicht nach $conf legen"
    if ! grep -q '^send_guard_keys = \[ *"' "$conf" || ! grep -q '^send_guard_until = "[0-9]' "$conf"; then
        fail_before_start "in $conf fehlt die Probe-Sperre (send_guard_keys/send_guard_until) – so startet der neue Server nicht"
    fi

    step "Prüfen: check-config, check-state"
    as_fw "$bin" check-config --config "$conf" || fail_before_start "fw-alarm check-config lehnt $conf ab"
    as_fw "$bin" check-state --config "$conf" || fail_before_start "fw-alarm check-state kann den übernommenen Zustand nicht lesen"

    remove_work
    [ ! -e "$work" ] || fail_before_start "$work ließ sich nicht löschen (enthält die Geheimnisse aus config.php)"

    if [ -e "$ballast_flag" ]; then
        step "Ballast einschalten ($ballast_flag existiert)"
        ballast_touched=1
        systemctl enable --now fw-alarm-ballast || say "WARNUNG: fw-alarm-ballast ließ sich nicht starten (systemctl status fw-alarm-ballast) – das Dashboard betrifft das nicht."
    fi

    # Ab hier kein selbsttätiger Rückweg mehr: Der Rückweg ist rollback.sh.
    phase=started
    date +%s > "$switch_marker"
    step "fw-alarm einschalten und starten"
    systemctl enable --now fw-alarm || say "WARNUNG: systemctl enable --now fw-alarm meldet einen Fehler."

    local health="" ok=0
    for ((i = 1; i <= health_tries; i++)); do
        health="$(as_fw "$bin" health --config "$conf" 2>&1)"
        if [ $? -eq 0 ] && grep -q '^send_guard=aktiv bis ' <<<"$health"; then
            ok=1
            break
        fi
        sleep 1
    done
    printf '%s\n' "$health"
    if [ "$ok" = 0 ]; then
        say ""
        if grep -q '^running=1' <<<"$health" && ! grep -q '^send_guard=aktiv bis ' <<<"$health"; then
            say "ACHTUNG: fw-alarm läuft, aber OHNE Probe-Sperre – nichts auslösen."
        else
            say "ACHTUNG: fw-alarm meldet sich nicht gesund."
        fi
        say "Nachsehen: journalctl -u fw-alarm -n 50; sudo -u fwalarm $bin health --config $conf"
        say "Lässt es sich nicht gleich beheben, zurück auf PHP: sudo bash ~/fw-server-go/rollback.sh"
        exit 3
    fi
    say ""
    say "Umgeschaltet: fw-alarm läuft gesund, unter der Probe-Sperre."
    say "JETZT: den Halt der Brücke auf dem NAS aufheben (bridge_hold.php löschen) und die dort"
    say "notierten Stumm/Laut-Aufrufe nachholen (nas_bridge/README.md)."
    [ -z "$threshold" ] || say "$threshold"
    say "Danach: sudo bash ~/fw-server-go/check.sh local und (PC) bash server/go/check.sh public https://alarm.tunero.dev"
    exit 0
}

# ---------------------------------------------------------------------------
cmd_stage() {
    local dir=$1 out rc

    # Nur genau der Ordner der Probe-Unit (StateDirectory=fw-alarm-trial):
    # install -d stellte jeden anderen vorhandenen Ordner (/etc/fw-alarm,
    # /etc …) auf fwalarm 0700 um.
    if [ "$dir" != "$trial_dir" ]; then
        echo "stage: nur $trial_dir ist erlaubt (der Ordner der Probe-Unit), nicht: $dir" >&2
        exit 2
    fi
    if [ -L "$dir" ] || { [ -e "$dir" ] && [ ! -d "$dir" ]; }; then
        echo "stage: $dir ist ein Verweis oder kein Ordner – nichts geändert. Entfernen: sudo rm $dir" >&2
        exit 2
    fi
    [ -x "$bin" ] || { say "FEHLER: $bin fehlt – vom PC: bash server/go/deploy.sh --install-only HEAD"; exit 1; }
    [ -d "${trial_conf%/*}" ] || { say "FEHLER: ${trial_conf%/*} fehlt – erst: sudo bash ~/fw-server-go/setup.sh --trial"; exit 1; }

    step "Übernahme der echten Daten in die Probe $dir – alle Bark-Keys ersetzt"
    install -d -o fwalarm -g fwalarm -m 0700 "$dir" || { say "FEHLER: $dir nicht anlegbar"; exit 1; }
    export_json || { say "FEHLER: config.php ließ sich nicht als JSON ausgeben"; exit 1; }
    out="$(as_fw "$bin" import-php --data "$php_data" --config-json "$work/config.json" \
        --out-state "$dir" --out-config "$work/config.toml" --scrub-keys 2>&1)"
    rc=$?
    printf '%s\n' "$out"
    [ "$rc" -eq 0 ] || { say "FEHLER: fw-alarm import-php gescheitert (Meldung oben)"; exit 1; }
    if ! grep -qE '^Bark-Keys ersetzt: [0-9]+, verblieben: 0$' <<<"$out"; then
        say "FEHLER: Die Übernahme bestätigt nicht „Bark-Keys ersetzt: …, verblieben: 0“ – die Probe startet so nicht."
        exit 1
    fi

    step "Werte der Probe in ${trial_conf}"
    local tmpf="${trial_conf%/*}/.config.toml.stage-$$"
    if ! (umask 077 && as_fw cat -- "$work/config.toml" | awk -v d="$dir" '
        BEGIN {
            v["bark_host"] = "\"http://127.0.0.1:9\""
            v["listen"] = "\"127.0.0.1:8082\""
            v["control_socket"] = "\"/run/fw-alarm-trial/control.sock\""
            v["state_dir"] = "\"" d "\""
        }
        {
            k = $0
            sub(/[ \t]*=.*/, "", k)
            if ((k in v) && $0 ~ /^[a-z_]+[ \t]*=/) { print k " = " v[k]; seen[k]++; next }
            print
        }
        END {
            for (k in v) if (!(k in seen)) print k " = " v[k]
            for (k in seen) if (seen[k] > 1) exit 1
        }' > "$tmpf") || [ ! -s "$tmpf" ]; then
        rm -f -- "$tmpf"
        say "FEHLER: config.toml der Probe ließ sich nicht schreiben"
        exit 1
    fi
    chown root:fwalarm "$tmpf" && chmod 0640 "$tmpf" && mv -f -- "$tmpf" "$trial_conf" \
        || { rm -f -- "$tmpf"; say "FEHLER: $trial_conf nicht ersetzbar"; exit 1; }
    remove_work

    step "Prüfen: check-config, check-state"
    # Mit der Vorgabe der Probe-Unit: Das Programm selbst verlangt den
    # geschlossenen Port (es liest bark_host wie beim Start, nicht als Zeile).
    as_fw env FW_ALARM_REQUIRE_BARK_HOST=http://127.0.0.1:9 "$bin" check-config --config "$trial_conf" \
        || { rm -f -- "$trial_conf"; say "FEHLER: check-config lehnt $trial_conf ab (bark_host muss genau http://127.0.0.1:9 sein) – entfernt."; exit 1; }
    as_fw "$bin" check-state --config "$trial_conf" || { say "FEHLER: check-state kann $dir nicht lesen"; exit 1; }

    # Als Letztes: Die Probe darf Bark nicht erreichen können.
    if [ "$(grep -c '^[[:space:]]*bark_host[[:space:]]*=' "$trial_conf")" != 1 ] \
        || ! grep -qx 'bark_host = "http://127.0.0.1:9"' "$trial_conf"; then
        rm -f -- "$trial_conf"
        say "FEHLER: bark_host in der Probe ist nicht genau der geschlossene Port – $trial_conf entfernt."
        exit 1
    fi
    say ""
    say "bark_host = \"http://127.0.0.1:9\" – geschlossener Port: die Probe kann nichts an Bark senden."
    exit 0
}

# ---------------------------------------------------------------------------
sub="${1:-}"
case "$sub:$#" in
    preflight:1 | stop-timer:1 | switch:1) force=0 ;;
    switch:2) [ "$2" = --force ] || usage; force=1 ;;
    stage:2) ;;
    *) usage ;;
esac
need_root
cd / || exit 1
trap '' HUP PIPE
start_log "$sub"
case "$sub" in
    preflight) cmd_preflight ;;
    stop-timer) cmd_stop_timer ;;
    switch)
        trap on_signal INT TERM
        cmd_switch "$force"
        ;;
    stage) cmd_stage "$2" ;;
esac
