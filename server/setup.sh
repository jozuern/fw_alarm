#!/usr/bin/env bash
# Richtet die Oracle-VM für die Go-Fassung des Dashboards ein: Benutzer
# fwalarm, /etc/fw-alarm, die Units fw-alarm.service und
# fw-alarm-ballast.service – und mit --trial die Probe-Unit
# fw-alarm-trial.service samt /etc/fw-alarm-trial.
#
# Aufruf auf der VM (als root), aus einer Kopie des Ordners server/ im
# EIGENEN Home-Ordner – nicht in /tmp: Dort könnte ein anderer Benutzer der
# VM den Ordner vorher anlegen und root fremde Units unterschieben. Kopiert
# wird mit git archive, also nur, was im Repo steht (nie die nicht
# versionierte server/deploy.local):
#     git archive HEAD server | ssh ubuntu@<IP der VM> 'rm -rf ~/fw-server && mkdir -m 0700 ~/fw-server && tar -x --strip-components=1 -C ~/fw-server'
#     ssh ubuntu@<IP der VM> 'sudo bash ~/fw-server/setup.sh [--trial]'
#
# Was es bewusst NICHT tut: einen Dienst einschalten oder starten (das tut
# das Umschalten), Nginx oder PHP anfassen (laufen bis zum Umschalten
# weiter), das Programm ablegen (deploy.sh --install-only), eine
# config.toml schreiben (kommt aus der Übernahme). Wiederholbar; geänderte
# Units gelten erst nach "systemctl restart" des jeweiligen Dienstes.
#
# Die Probe-Unit ist die Unit des echten Dienstes mit eigenen Ordnern
# (fw-alarm-trial: Zustand, Laufzeit, Konfiguration) und drei Zeilen, die
# einen echten Alarm unmöglich machen, was auch immer in ihrer
# Konfiguration steht: Sie darf nur Adressen dieses Rechners erreichen und
# startet nur, wenn bark_host genau der geschlossene Port ist. Sie hat
# keinen [Install]-Teil – sie lässt sich nicht einschalten, startet nie von
# selbst. Ansehen ohne root und ohne etwas zu ändern:
#     bash setup.sh --print-trial-unit
set -euo pipefail

unit_dir=/etc/systemd/system
conf_dir=/etc/fw-alarm
trial_conf_dir=/etc/fw-alarm-trial
python=/usr/bin/python3

usage() {
    echo "Aufruf: sudo bash setup.sh [--trial] | bash setup.sh --print-trial-unit" >&2
    exit 2
}
trial=0
print_only=0
case "$#:${1:-}" in
    0:) ;;
    1:--trial) trial=1 ;;
    1:--print-trial-unit) print_only=1 ;;
    *) usage ;;
esac

here="$(cd "$(dirname "$0")" && pwd -P)"
live_unit="$here/systemd/fw-alarm.service"
ballast_unit="$here/systemd/fw-alarm-ballast.service"
for f in "$live_unit" "$ballast_unit"; do
    if [ ! -f "$f" ]; then
        echo "Datei fehlt neben setup.sh: ${f#"$here"/}" >&2
        exit 1
    fi
done

# Die Probe-Unit aus der Unit des echten Dienstes (stdin → stdout).
trial_pre="ExecStartPre=/bin/grep -q '^bark_host = \"http://127.0.0.1:9\"\$' /etc/fw-alarm-trial/config.toml"
# Dazu prüft das Programm selbst bei JEDEM Laden der Konfiguration (Start,
# Neuladen im Betrieb, check-config, report-failure), dass bark_host genau
# der geschlossene Port ist – die Zeile oben prüft nur den Text.
trial_env="Environment=FW_ALARM_REQUIRE_BARK_HOST=http://127.0.0.1:9"
make_trial_unit() {
    local line in_install=0
    echo "# Probe-Unit für die Go-Fassung (erzeugt von setup.sh --trial aus"
    echo "# fw-alarm.service). Kein Versand möglich: nur Adressen dieses Rechners,"
    echo "# Start nur mit bark_host = \"http://127.0.0.1:9\". Nicht einschaltbar."
    while IFS= read -r line || [ -n "$line" ]; do
        line="${line%$'\r'}"
        case "$line" in
            '#'*) continue ;;
            '[Install]') in_install=1; continue ;;
            '['*) in_install=0 ;;
        esac
        [ "$in_install" = 0 ] || continue
        case "$line" in
            Description=*) line="Description=FW-Alarm Dashboard - PROBE ohne Versand (fw-alarm serve)" ;;
            # Die Probe gibt nach 5 Starts in 10 min auf (der echte Dienst
            # nie): Verweigert ExecStartPre den Start, versuchte systemd es
            # sonst endlos weiter.
            StartLimitIntervalSec=*)
                echo "StartLimitIntervalSec=10min"
                line="StartLimitBurst=5"
                ;;
            StateDirectory=fw-alarm) line="StateDirectory=fw-alarm-trial" ;;
            RuntimeDirectory=fw-alarm) line="RuntimeDirectory=fw-alarm-trial" ;;
            ConfigurationDirectory=fw-alarm) line="ConfigurationDirectory=fw-alarm-trial" ;;
            ExecStart=*)
                printf '%s\n' "$trial_env"
                printf '%s\n' "$trial_pre"
                ;;
        esac
        line="${line//\/etc\/fw-alarm\/config.toml//etc/fw-alarm-trial/config.toml}"
        printf '%s\n' "$line"
        case "$line" in
            ExecStopPost=*)
                echo "IPAddressDeny=any"
                echo "IPAddressAllow=localhost"
                ;;
        esac
    done
}

# Prüft die erzeugte Probe-Unit, bevor sie irgendwo landet.
check_trial_unit() {
    local u=$1 need
    for need in "$trial_pre" "$trial_env" "IPAddressDeny=any" "IPAddressAllow=localhost" \
        "ExecStart=/usr/local/bin/fw-alarm serve --config /etc/fw-alarm-trial/config.toml" \
        "ExecStopPost=-/usr/local/bin/fw-alarm report-failure --config /etc/fw-alarm-trial/config.toml" \
        "StateDirectory=fw-alarm-trial" "RuntimeDirectory=fw-alarm-trial" "ConfigurationDirectory=fw-alarm-trial" \
        "StartLimitIntervalSec=10min" "StartLimitBurst=5"; do
        if ! grep -qxF -- "$need" <<<"$u"; then
            echo "FEHLER: Probe-Unit unvollständig, es fehlt: $need" >&2
            return 1
        fi
    done
    if grep -qE '/etc/fw-alarm/|=fw-alarm$|^\[Install\]|^WantedBy=|^StartLimitIntervalSec=0$' <<<"$u"; then
        echo "FEHLER: Probe-Unit verweist noch auf den echten Dienst oder startet endlos neu." >&2
        return 1
    fi
}

if [ "$print_only" = 1 ]; then
    unit="$(make_trial_unit < "$live_unit")"
    check_trial_unit "$unit"
    printf '%s\n' "$unit"
    exit 0
fi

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
# config.toml selbst (root:fwalarm 0640) kommt aus der Übernahme.
install -d -o root -g fwalarm -m 0750 "$conf_dir"

step "Units (nicht eingeschaltet, nicht gestartet)"
install -o root -g root -m 0644 "$live_unit" "$unit_dir/fw-alarm.service"
install -o root -g root -m 0644 "$ballast_unit" "$unit_dir/fw-alarm-ballast.service"
if [ ! -x "$python" ]; then
    echo "Hinweis: $python fehlt - fw-alarm-ballast.service liefe so nicht (Paket python3 installieren)."
fi

if [ "$trial" = 1 ]; then
    step "Probe: fw-alarm-trial.service und $trial_conf_dir"
    unit="$(make_trial_unit < "$live_unit")"
    check_trial_unit "$unit"
    printf '%s\n' "$unit" > "$unit_dir/.fw-alarm-trial.service.neu"
    install -o root -g root -m 0644 "$unit_dir/.fw-alarm-trial.service.neu" "$unit_dir/fw-alarm-trial.service"
    rm -f "$unit_dir/.fw-alarm-trial.service.neu"
    install -d -o root -g fwalarm -m 0750 "$trial_conf_dir"
fi

systemctl daemon-reload

echo
echo "setup.sh fertig. Eingeschaltet oder gestartet wurde nichts."
[ -x /usr/local/bin/fw-alarm ] || echo "Programm fehlt noch: vom PC aus bash server/deploy.sh --install-only <git-rev>"
