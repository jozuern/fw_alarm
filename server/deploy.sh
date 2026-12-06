#!/usr/bin/env bash
# Spielt einen Stand der Go-Fassung (Programm fw-alarm) auf die Oracle-VM ein.
#
# Aufruf vom PC (Git Bash), im Repo:
#     bash server/deploy.sh <git-rev>                  z.B. HEAD
#     bash server/deploy.sh --install-only <git-rev>   neue VM, Dienst noch aus
#
# Ablauf (Entwurf §13):
#   1. Nur ein Stand, der auf origin/main liegt (erst pushen).
#   2. Bauen auf dem PC aus genau diesem Stand (git archive, ohne
#      Zeilenenden-Umwandlung) für linux/arm64, ohne CGO, Prüfsumme (sha256).
#   3. Sicherung (backup.sh daneben). Scheitert sie, wird trotzdem
#      eingespielt; der Lauf endet dann mit Warnung und Rückgabe 3.
#   4. Hochladen in einen frischen Ordner im Home-Ordner der VM (nie /tmp),
#      dort die Prüfsumme vergleichen.
#   5. Auf der VM als root: als /usr/local/bin/fw-alarm.new ablegen (root,
#      0755), Prüfsumme noch einmal; das NEUE Programm prüft als fwalarm
#      config.toml (check-config) und den Zustand (check-state) – scheitert
#      eins, bleibt das alte Programm. Sonst: altes Programm als
#      fw-alarm.prev aufheben, in einem Schritt tauschen (mv -f),
#      systemctl restart fw-alarm, fw-alarm health und fw-alarm version.
#      Meldet health binnen 20 s keinen gesunden Server mit diesem Stand,
#      kommt fw-alarm.prev zurück und der Dienst startet erneut – außer
#      check-state von fw-alarm.prev (als fwalarm) meldet ein neueres Schema:
#      Dann hat der neue Stand state.json schon angehoben, das vorige
#      Programm liefe im Notbetrieb; der neue Stand bleibt, und der Weg
#      zurück steht in server/README.md („Zurück über einen Wechsel des
#      Dateiformats“). Andere Fehler von check-state halten den Rückweg nicht
#      auf.
#   6. Weichen die systemd-Units auf der VM von denen dieses Stands ab
#      (server/systemd/), sagt der Lauf es am Ende (Rückgabe 4): Units
#      spielt nur setup.sh ein.
# Letzte Zeile:
#     deployed <sha>: fw-alarm sha256 <64 hex> ok
#
# --install-only (neu eingerichtete VM: der Dienst ist noch nicht
# eingeschaltet, es gibt evtl. noch keinen Zustand und keine Konfiguration): bauen, hochladen, Prüfsumme, Programm
# ablegen – keine Sicherung, kein check-*, kein systemctl, kein health.
# Verweigert sich, sobald fw-alarm eingeschaltet ist. Letzte Zeile:
#     installed <sha>: fw-alarm sha256 <64 hex>
#
# Rückgabe: 0 = eingespielt (und gesichert); 1 = nicht eingespielt (das
# vorige Programm läuft bzw. liegt weiter da – die Meldung sagt, was war);
# 2 = falsch aufgerufen; 3 = eingespielt, aber die Sicherung ist gescheitert;
# 4 = eingespielt, aber die Units auf der VM weichen vom Stand ab (setup.sh
# fehlt) oder ließen sich nicht prüfen; 5 = der neue Stand ist nicht gesund
# und das vorige Programm kennt das neuere Schema von state.json nicht –
# nichts zurückgelegt, sofort nachsehen.
#
# Ziel: Die Adresse der VM steht NICHT im (öffentlichen) Repo, sondern in
# FW_DEPLOY_HOST=ubuntu@<IP der VM> oder der nicht versionierten Datei
# server/deploy.local (Zeile FW_DEPLOY_HOST=ubuntu@<IP der VM>).
# SSH-Schlüssel: FW_DEPLOY_KEY (Standard ~/.ssh/oci_fw_alarm).
set -euo pipefail

usage() {
    echo "Aufruf: bash server/deploy.sh [--install-only] <git-rev>" >&2
    exit 2
}
mode=deploy
case "${1:-}" in
    --install-only) mode=install-only; shift ;;
    -*) usage ;;
esac
[ "$#" -eq 1 ] && [ -n "$1" ] || usage
rev=$1

here="$(cd "$(dirname "$0")" && pwd -P)"
repo="$(cd "$(git -C "$here" rev-parse --show-toplevel)" && pwd -P)"
cd "$repo"

host="${FW_DEPLOY_HOST:-}"
if [ -z "$host" ] && [ -f "$repo/server/deploy.local" ]; then
    host="$(sed -n 's/^FW_DEPLOY_HOST=//p' "$repo/server/deploy.local" | head -n 1 | tr -d '\r" ')"
fi
if ! [[ $host =~ ^[A-Za-z0-9._-]+@[A-Za-z0-9.:_-]+$ ]]; then
    echo "Ziel fehlt: FW_DEPLOY_HOST=ubuntu@<IP der VM> setzen oder in server/deploy.local eintragen." >&2
    exit 2
fi
key="${FW_DEPLOY_KEY:-$HOME/.ssh/oci_fw_alarm}"

# ServerAlive*: Bricht die Verbindung mitten im Lauf weg, merkt ssh das nach
# etwa einer Minute, statt ewig zu warten (die VM läuft ihren Teil trotzdem
# zu Ende, siehe unten).
ssh_vm() { ssh -i "$key" -o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=4 "$host" "$@"; }

sha="$(git rev-parse --verify --quiet "$rev^{commit}")" || {
    echo "Unbekannter Stand: $rev" >&2
    exit 2
}
git fetch --quiet origin main
if ! git merge-base --is-ancestor "$sha" origin/main; then
    echo "Abbruch: $sha liegt nicht auf origin/main - erst 'git push origin main'." >&2
    exit 1
fi

# Go liegt auf dem PC pro Benutzer installiert und evtl. nicht im PATH.
if ! command -v go >/dev/null 2>&1; then
    for dir in "$HOME/go/bin" "$HOME/AppData/Local/Programs/go/bin"; do
        if [ -d "$dir" ]; then PATH="$dir:$PATH"; fi
    done
fi

# --- Bauen (auf dem PC) -------------------------------------------------------
tmp="$(mktemp -d)"
remote_dir=""
cleanup() {
    rm -rf "$tmp"
    if [ -n "$remote_dir" ]; then
        ssh_vm "rm -rf -- '$remote_dir'" >/dev/null 2>&1 || true
    fi
}
trap cleanup EXIT
mkdir "$tmp/src"
# Ohne Zeilenenden-Umwandlung (core.autocrlf/core.eol des PCs reden nicht
# mit): gebaut wird aus genau den Bytes in Git.
git -c core.autocrlf=false -c core.eol=lf archive --format=tar "$sha" | tar -x -C "$tmp/src"
echo "Baue fw-alarm $sha für linux/arm64 ..." >&2
if ! (cd "$tmp/src" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 GOFLAGS='' \
    go build -mod=vendor -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$sha" \
    -o ../fw-alarm ./cmd/fw-alarm); then
    echo "FEHLER: Bau gescheitert - nichts eingespielt." >&2
    exit 1
fi
sum="$(sha256sum < "$tmp/fw-alarm" | cut -c1-64)"
if ! [[ $sum =~ ^[0-9a-f]{64}$ ]]; then
    echo "FEHLER: Prüfsumme nicht ermittelbar: $sum" >&2
    exit 1
fi

# --- Dienst da? Sicherung ---------------------------------------------------
backup_ok=1
if [ "$mode" = deploy ]; then
    # Nur einspielen, wo der Dienst eingeschaltet ist: Auf einer neu
    # eingerichteten VM ohne Konfiguration startete ein Neustart einen Dienst,
    # der nicht laufen kann (dann --install-only).
    enabled="$(ssh_vm 'systemctl is-enabled fw-alarm' 2>/dev/null || true)"
    if [ "$enabled" != enabled ]; then
        echo "Abbruch: fw-alarm.service ist auf der VM nicht eingeschaltet (${enabled:-keine Antwort}). Solange er aus ist, nur: bash server/deploy.sh --install-only <git-rev>" >&2
        exit 1
    fi
    # Vor jeder Änderung auf dem Server: Zustand und config.toml sichern.
    if ! FW_DEPLOY_HOST="$host" FW_DEPLOY_KEY="$key" bash "$here/backup.sh"; then
        backup_ok=0
        echo "ACHTUNG: Sicherung vor dem Einspielen gescheitert - es wird trotzdem eingespielt." >&2
    fi
fi

# --- Hochladen: frischer Ordner im Home-Ordner der VM -----------------------
# mktemp -d legt ihn mit zufälligem Namen und Rechten 0700 an. Nie /tmp: Dort
# könnte ein anderer Benutzer der VM den Ordner vorab anlegen und das
# Programm austauschen, bevor root es installiert.
dir="$(ssh_vm 'mktemp -d ~/fw-deploy.XXXXXXXXXX' | tr -d '\r')" || dir=""
case "$dir" in
    /tmp/* | /var/tmp/* | /dev/shm/* | *..*) dir_ok=0 ;;
    *) if [[ $dir =~ ^/[A-Za-z0-9._/-]+/fw-deploy\.[A-Za-z0-9]{10}$ ]]; then dir_ok=1; else dir_ok=0; fi ;;
esac
if [ "$dir_ok" != 1 ]; then
    echo "FEHLER: Ordner für das Hochladen auf der VM unbrauchbar: '${dir}' - nichts eingespielt." >&2
    exit 1
fi
remote_dir="$dir"
if ! ssh_vm "cat > '$dir/fw-alarm'" < "$tmp/fw-alarm"; then
    echo "FEHLER: Hochladen gescheitert - nichts eingespielt." >&2
    exit 1
fi

# --- Auf der VM als root ------------------------------------------------------
# Das Skript ist eine Funktion, die erst in der letzten Zeile aufgerufen
# wird: bash liest es ganz, bevor etwas geschieht. HUP und PIPE werden
# ignoriert – bricht die Verbindung zum PC ab, läuft der Tausch samt
# Gesundheitsprüfung und Rückweg trotzdem zu Ende.
# Rückgabe: 0 ok; 10 Prüfsumme weicht ab; 11 neues Programm lehnt
# Konfiguration/Zustand ab; 12 nicht gesund, voriges Programm läuft wieder;
# 13 auch das vorige Programm nicht gesund; 14 abgelehnt (Vorbedingung);
# 15 nicht gesund, und das vorige Programm kennt das Schema von state.json
# nicht (der neue Stand bleibt); 1 sonst (nichts getauscht).
read -r -d '' remote <<'REMOTE' || true
fw_remote() {
    trap '' HUP PIPE
    local dir=$1 sha=$2 sum=$3 mode=$4
    local bin=/usr/local/bin/fw-alarm
    local conf=/etc/fw-alarm/config.toml
    local rev_dir=/usr/local/lib/fw-alarm
    local wants=/etc/systemd/system/multi-user.target.wants/fw-alarm.service
    local health_out='' prev_ver='' i
    say() { printf '%s\n' "$*" >&2 || true; }
    sum_of() { sha256sum < "$1" | cut -c1-64; }
    record() {
        install -d -o root -g root -m 0755 "$rev_dir" &&
            printf '%s %s\n' "$sha" "$(date -Is)" > "$rev_dir/deployed-rev.tmp" &&
            mv -f "$rev_dir/deployed-rev.tmp" "$rev_dir/deployed-rev"
    }
    # healthy <stand>: läuft ein gesunder Server mit genau diesem Stand?
    # Leerer Stand (das vorige Programm nannte keinen): nur gesund.
    # Höchstens 20 Versuche im Abstand von 1 s.
    healthy() {
        for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
            if health_out="$(sudo -u fwalarm "$bin" health --config "$conf" 2>&1)" &&
                { [ -z "$1" ] ||
                    { grep -qx "version=$1" <<<"$health_out" &&
                        [ "$("$bin" version 2>/dev/null)" = "$1" ]; }; }; then
                return 0
            fi
            sleep 1
        done
        return 1
    }
    cd / || return 1

    if [ "$(sum_of "$dir/fw-alarm")" != "$sum" ]; then
        rm -rf -- "$dir"
        say "FEHLER: Die Prüfsumme der hochgeladenen Datei weicht ab - das alte Programm bleibt."
        return 10
    fi
    if [ "$mode" = install-only ] && [ -e "$wants" ]; then
        rm -rf -- "$dir"
        say "Abbruch: fw-alarm ist eingeschaltet - jetzt ohne --install-only einspielen."
        return 14
    fi
    if [ "$mode" = deploy ] && [ ! -x "$bin" ]; then
        rm -rf -- "$dir"
        say "Abbruch: $bin fehlt - erst mit --install-only ablegen."
        return 14
    fi
    rm -f -- "$bin.new"
    if ! install -o root -g root -m 0755 "$dir/fw-alarm" "$bin.new"; then
        rm -rf -- "$dir"; rm -f -- "$bin.new"
        say "FEHLER: $bin.new nicht anlegbar - das alte Programm bleibt."
        return 1
    fi
    rm -rf -- "$dir"
    if [ "$(sum_of "$bin.new")" != "$sum" ]; then
        rm -f -- "$bin.new"
        say "FEHLER: Die Prüfsumme von $bin.new weicht ab - das alte Programm bleibt."
        return 10
    fi

    if [ "$mode" = deploy ]; then
        # Das NEUE Programm gegen die echten Dateien, als Besitzer des
        # Datenordners: Was es nicht lesen kann, wird nie eingespielt (so
        # landet auch ein Zurückgehen auf einen älteren Stand nie im
        # Notbetrieb).
        if ! sudo -u fwalarm "$bin.new" check-config --config "$conf" >&2 ||
            ! sudo -u fwalarm "$bin.new" check-state --config "$conf" >&2; then
            rm -f -- "$bin.new"
            say "FEHLER: Das neue Programm lehnt Konfiguration oder Zustand ab (Meldung oben) - das alte Programm bleibt."
            return 11
        fi
    fi

    if [ -e "$bin" ]; then
        prev_ver="$("$bin" version 2>/dev/null || true)"
        if ! cp -p -- "$bin" "$bin.prev.tmp" || ! mv -f -- "$bin.prev.tmp" "$bin.prev"; then
            rm -f -- "$bin.new" "$bin.prev.tmp"
            say "FEHLER: Das alte Programm ließ sich nicht als $bin.prev aufheben - nichts getauscht."
            return 1
        fi
    fi
    if ! mv -f -- "$bin.new" "$bin"; then
        rm -f -- "$bin.new"
        say "FEHLER: Tausch gescheitert - das alte Programm bleibt."
        return 1
    fi

    if [ "$mode" = install-only ]; then
        record || say "Hinweis: $rev_dir/deployed-rev nicht geschrieben."
        return 0
    fi

    if systemctl restart fw-alarm && healthy "$sha"; then
        record || say "Hinweis: $rev_dir/deployed-rev nicht geschrieben."
        say "$health_out"
        return 0
    fi
    say "FEHLER: Der neue Stand meldet sich binnen 20 s nicht gesund:"
    say "${health_out:-(keine Antwort)}"
    if [ ! -e "$bin.prev" ]; then
        say "ACHTUNG: $bin.prev fehlt - sofort nachsehen: systemctl status fw-alarm"
        return 13
    fi
    # Hat der neue Stand state.json schon auf ein neueres Schema gehoben,
    # liefe das vorige Programm nur im Notbetrieb - dann (und NUR dann)
    # bleibt der neue Stand. Jeder andere Fehler von check-state (etwa eine
    # beschädigte state.json mit lesbarer Vorfassung oder ein Schlüssel in
    # config.toml, den das alte Programm nicht kennt - serve nähme dann
    # config.last-good.toml) hält den Rückweg nicht auf.
    local prev_check
    if ! prev_check="$(sudo -u fwalarm "$bin.prev" check-state --config "$conf" 2>&1)"; then
        say "$prev_check"
        if grep -q 'neueres Schema' <<<"$prev_check"; then
            say "ACHTUNG: Das vorige Programm ($bin.prev) kennt das Schema von state.json nicht (Meldung oben) - es wird NICHT zurückgelegt, der neue Stand bleibt."
            say "Weiter: server/README.md, Abschnitt „Zurück über einen Wechsel des Dateiformats“; Lage: sudo -u fwalarm fw-alarm health, journalctl -u fw-alarm -n 50"
            return 15
        fi
        say "Hinweis: check-state des vorigen Programms scheiterte (Meldung oben), aber nicht am Schema - der Rückweg läuft trotzdem."
    fi
    say "Das vorige Programm ($bin.prev) kommt zurück ..."
    if ! cp -p -- "$bin.prev" "$bin.back" || ! mv -f -- "$bin.back" "$bin"; then
        say "ACHTUNG: $bin.prev ließ sich nicht zurücklegen - sofort nachsehen: systemctl status fw-alarm"
        return 13
    fi
    systemctl restart fw-alarm || true
    if healthy "$prev_ver"; then
        say "Das vorige Programm läuft wieder (Stand ${prev_ver:-unbekannt})."
        return 12
    fi
    say "${health_out:-(keine Antwort)}"
    say "ACHTUNG: Auch das vorige Programm meldet sich nicht gesund - sofort nachsehen: systemctl status fw-alarm, journalctl -u fw-alarm -n 50"
    return 13
}
fw_remote "$@"
REMOTE

remote_dir=""   # ab hier räumt die VM den Ordner selbst weg
set +e
ssh_vm "sudo bash -s -- '$dir' '$sha' '$sum' '$mode'" <<<"$remote"
rc=$?
set -e
case "$rc" in
    0) ;;
    10 | 11 | 14) echo "Nicht eingespielt - das alte Programm bleibt." >&2; exit 1 ;;
    12) echo "FEHLER: $sha nicht eingespielt - der neue Stand war nicht gesund, das vorige Programm läuft wieder." >&2; exit 1 ;;
    13) echo "ACHTUNG: $sha nicht eingespielt und der Server ist NICHT gesund - sofort auf der VM nachsehen (sudo -u fwalarm fw-alarm health)." >&2; exit 1 ;;
    15) echo "ACHTUNG: $sha ist nicht gesund, das vorige Programm kennt das neuere Schema von state.json nicht - der neue Stand bleibt installiert. Sofort auf der VM nachsehen (sudo -u fwalarm fw-alarm health); Weg zurück: server/README.md, „Zurück über einen Wechsel des Dateiformats“." >&2; exit 5 ;;
    255) echo "ACHTUNG: Verbindung zur VM abgebrochen - Zustand unklar. Auf der VM: sudo -u fwalarm fw-alarm health; fw-alarm version" >&2; exit 1 ;;
    *) echo "FEHLER: Einspielen gescheitert (Rückgabe $rc, Meldung oben)." >&2; exit 1 ;;
esac

if [ "$mode" = install-only ]; then
    echo "installed $sha: fw-alarm sha256 $sum"
    exit 0
fi
# --- Units auf der VM = Units dieses Stands? ----------------------------------
# deploy.sh tauscht nur das Programm. Eine geänderte Unit (Härtung, Grenzen)
# spielt allein setup.sh ein - das soll nicht unbemerkt ausbleiben.
units_ok=1
units_checked=1
# Fehlt eine Unit, endet sha256sum mit 1 (die übrigen Zeilen kommen
# trotzdem); Rückgabe 255 heißt: ssh selbst kam nicht durch.
set +e
unit_sums="$(ssh_vm 'cd /etc/systemd/system && sha256sum fw-alarm.service fw-alarm-ballast.service' 2>/dev/null)"
unit_rc=$?
set -e
unit_sums="$(tr -d '\r' <<<"$unit_sums")"
if [ "$unit_rc" = 255 ]; then
    units_checked=0
    units_ok=0
    echo "ACHTUNG: Units nicht geprüft - keine Verbindung zur VM für den Vergleich mit server/systemd/ (von Hand auf der VM: sha256sum /etc/systemd/system/fw-alarm*.service)." >&2
fi
for u in fw-alarm.service fw-alarm-ballast.service; do
    [ "$units_checked" = 1 ] || break
    git cat-file -e "$sha:server/systemd/$u" 2>/dev/null || continue
    want="$(git cat-file blob "$sha:server/systemd/$u" | sha256sum | cut -c1-64)"
    have="$(awk -v u="$u" '$2 == u || $2 == "*" u { print $1 }' <<<"$unit_sums")"
    if [ "$have" != "$want" ]; then
        units_ok=0
        echo "ACHTUNG: /etc/systemd/system/$u auf der VM ${have:+weicht vom Stand $sha ab}${have:-fehlt oder ist nicht lesbar}." >&2
    fi
done

echo "deployed $sha: fw-alarm sha256 $sum ok"
if [ "$units_ok" != 1 ] && [ "$units_checked" = 1 ]; then
    echo "ACHTUNG: Units nicht auf dem Stand - Skripte nach ~/fw-server kopieren (server/README.md), dann auf der VM: sudo bash ~/fw-server/setup.sh && sudo systemctl restart fw-alarm" >&2
fi
if [ "$backup_ok" != 1 ]; then
    echo "ACHTUNG: Eingespielt, aber die Sicherung ist gescheitert (Meldung weiter oben) - 'bash server/backup.sh' erneut versuchen." >&2
    exit 3
fi
if [ "$units_ok" != 1 ]; then
    exit 4
fi
