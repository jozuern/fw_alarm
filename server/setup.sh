#!/usr/bin/env bash
# Richtet die Oracle-VM für den Alarm-Server fw-alarm ein: Benutzer
# fwalarm, /etc/fw-alarm und die Units fw-alarm.service und
# fw-alarm-ballast.service.
#
# Aufruf auf der VM (als root), aus einer Kopie des Ordners server/ im
# EIGENEN Home-Ordner – nicht in /tmp: Dort könnte ein anderer Benutzer der
# VM den Ordner vorher anlegen und root fremde Units unterschieben. Kopiert
# wird mit git archive, also nur, was im Repo steht (nie die nicht
# versionierte server/deploy.local):
#     git archive HEAD server | ssh ubuntu@<IP der VM> 'rm -rf ~/fw-server && mkdir -m 0700 ~/fw-server && tar -x --strip-components=1 -C ~/fw-server'
#     ssh ubuntu@<IP der VM> 'sudo bash ~/fw-server/setup.sh'
#
# Was es bewusst NICHT tut: einen Dienst einschalten oder starten, das
# Programm ablegen (deploy.sh --install-only), eine config.toml schreiben
# (aus server/config.example.toml von Hand oder aus einer Sicherung, siehe
# server/README.md). Wiederholbar; geänderte Units gelten erst nach
# "systemctl daemon-reload" (macht dieses Skript) und "systemctl restart"
# des jeweiligen Dienstes.
set -euo pipefail

unit_dir=/etc/systemd/system
conf_dir=/etc/fw-alarm
python=/usr/bin/python3

if [ "$#" -ne 0 ]; then
    echo "Aufruf: sudo bash setup.sh" >&2
    exit 2
fi

here="$(cd "$(dirname "$0")" && pwd -P)"
live_unit="$here/systemd/fw-alarm.service"
ballast_unit="$here/systemd/fw-alarm-ballast.service"
for f in "$live_unit" "$ballast_unit"; do
    if [ ! -f "$f" ]; then
        echo "Datei fehlt neben setup.sh: ${f#"$here"/}" >&2
        exit 1
    fi
done

if [ "$(id -u)" -ne 0 ]; then
    echo "setup.sh muss als root laufen: sudo bash $0" >&2
    exit 1
fi

# Als root wird installiert, was neben diesem Skript liegt - also nur aus
# einem Ordner starten, in dem niemand sonst etwas ablegen oder ändern kann.
here_owner="$(stat -c '%U' "$here")"
case "$here/" in
    /tmp/*|/var/tmp/*|/dev/shm/*) here_unsafe="liegt in einem Ordner für alle Benutzer" ;;
    *) here_unsafe="" ;;
esac
if [ -z "$here_unsafe" ] && [ "$here_owner" != root ] && [ "$here_owner" != "${SUDO_USER:-root}" ]; then
    here_unsafe="gehört $here_owner"
fi
if [ -z "$here_unsafe" ] && [ -n "$(find "$here" ! -type l -perm -0002 -print -quit)" ]; then
    here_unsafe="enthält Dateien, die jeder ändern darf"
fi
if [ -n "$here_unsafe" ]; then
    echo "Abbruch: $here $here_unsafe. Den Ordner server/ in den eigenen Home-Ordner kopieren (siehe Kopf dieser Datei)." >&2
    exit 1
fi

step() { printf '\n== %s\n' "$*"; }

step "Benutzer fwalarm"
if ! id -u fwalarm >/dev/null 2>&1; then
    useradd --system --user-group --no-create-home --home-dir /nonexistent \
        --shell /usr/sbin/nologin fwalarm
fi

step "Konfigurationsordner $conf_dir (root:fwalarm 0750)"
# config.toml selbst (root:fwalarm 0640) legt man danach an (server/README.md).
install -d -o root -g fwalarm -m 0750 "$conf_dir"

step "Units (nicht eingeschaltet, nicht gestartet)"
install -o root -g root -m 0644 "$live_unit" "$unit_dir/fw-alarm.service"
install -o root -g root -m 0644 "$ballast_unit" "$unit_dir/fw-alarm-ballast.service"
if [ ! -x "$python" ]; then
    echo "Hinweis: $python fehlt - fw-alarm-ballast.service liefe so nicht (Paket python3 installieren)."
fi

systemctl daemon-reload

echo
echo "setup.sh fertig. Eingeschaltet oder gestartet wurde nichts."
[ -x /usr/local/bin/fw-alarm ] || echo "Programm fehlt noch: vom PC aus bash server/deploy.sh --install-only <git-rev>"
