#!/usr/bin/env bash
# Sichert Zustand und Konfiguration der Go-Fassung von der Oracle-VM auf
# diesen PC.
#
# Aufruf vom PC (Git Bash), im Repo:
#     bash server/backup.sh
# server/deploy.sh ruft es vor jedem Einspielen selbst auf.
#
# Ablauf: auf der VM "fw-alarm flush" (alles Ausstehende liegt danach auf der
# Platte; läuft der Server nicht, gilt der Stand auf der Platte ohnehin) und
# "fw-alarm check-state" (state.json lesbar), beide als fwalarm; dann
# /var/lib/fw-alarm (Empfängerliste samt Bark-Keys und Kurzbefehl-Tokens,
# Verlauf, Laufzeitdaten, Sitzungen) und /etc/fw-alarm/config.toml als EIN
# Archiv holen. Beides gibt es sonst nur auf der VM. Das Archiv enthält also
# GEHEIMNISSE: Es liegt außerhalb des (öffentlichen) Repos im eigenen
# Benutzerordner und gehört in keinen Ordner, der in eine Cloud abgeglichen
# wird.
#
# Ein Archiv zählt erst nach der Prüfung auf diesem PC: lesbar, enthält
# state.json (nicht leer) und config.toml; liegt ein gebautes bin/fw-alarm
# im Repo (bash tools/test-go.sh), muss dessen check-state die state.json
# des Archivs streng lesen können – außer es ist nur älter als das Programm
# auf der VM ("neueres Schema"): Dann zählt die Prüfung auf der VM, mit
# Hinweis. Eine gescheiterte Sicherung löscht keine ältere und hinterlässt
# nichts.
#
# Zielordner: FW_BACKUP_DIR  (Standard ~/fw-alarm-backups)
# Anzahl:     FW_BACKUP_KEEP (Standard 30; ältere Sicherungen dieser Art,
#             fw-alarm-go-<Zeit>.tgz, werden gelöscht – die der PHP-Fassung,
#             fw-alarm-<Zeit>.tgz, bleiben unberührt)
# VM und Schlüssel wie bei deploy.sh: FW_DEPLOY_HOST bzw. server/deploy.local,
# FW_DEPLOY_KEY (Standard ~/.ssh/oci_fw_alarm).
#
# Ausgabe am Ende:
#     Sicherung: <Datei> (N Dateien) - M Sicherungen im Ordner
# Rückgabe: 0 = gesichert; 1 = gescheitert; 2 = falsch aufgerufen.
set -euo pipefail
# Alles, was dieses Skript anlegt (auch die halbe .part-Datei), liest nur der
# eigene Benutzer.
umask 077

here="$(cd "$(dirname "$0")" && pwd -P)"
repo="$(cd "$(git -C "$here" rev-parse --show-toplevel)" && pwd -P)"

host="${FW_DEPLOY_HOST:-}"
if [ -z "$host" ] && [ -f "$repo/server/deploy.local" ]; then
    host="$(sed -n 's/^FW_DEPLOY_HOST=//p' "$repo/server/deploy.local" | head -n 1 | tr -d '\r" ')"
fi
if ! [[ $host =~ ^[A-Za-z0-9._-]+@[A-Za-z0-9.:_-]+$ ]]; then
    echo "Ziel fehlt: FW_DEPLOY_HOST=ubuntu@<IP der VM> setzen oder in server/deploy.local eintragen." >&2
    exit 2
fi
key="${FW_DEPLOY_KEY:-$HOME/.ssh/oci_fw_alarm}"

keep="${FW_BACKUP_KEEP:-30}"
if ! [[ $keep =~ ^[1-9][0-9]*$ ]]; then
    echo "FW_BACKUP_KEEP muss eine Zahl ab 1 sein (ist: $keep)." >&2
    exit 2
fi

# Zielordner auflösen, OHNE ihn schon anzulegen: Liegt er im Repo, wird
# abgebrochen - das Repo ist öffentlich, ein "git add" nähme das Archiv mit.
dest="${FW_BACKUP_DIR:-$HOME/fw-alarm-backups}"
probe="$dest"
rest=""
while [ ! -d "$probe" ]; do
    rest="/$(basename "$probe")$rest"
    probe="$(dirname "$probe")"
done
dest="$(cd "$probe" && pwd -P)$rest"
# Ohne Rücksicht auf Groß-/Kleinschreibung (unter Windows ist C:/Users/X/Repo
# derselbe Ordner wie c:/users/x/repo) und zusätzlich über git selbst: Liegt
# der nächste vorhandene Ordner in einem Arbeitsbaum, dessen Wurzel dieses
# Repo ist (auch über einen anderen Pfad dorthin), ebenfalls Abbruch.
in_repo=0
case "${dest,,}/" in
    "${repo,,}"/*) in_repo=1 ;;
esac
top="$(git -C "$probe" rev-parse --show-toplevel 2>/dev/null || true)"
if [ -n "$top" ]; then
    top="$(cd "$top" && pwd -P)"
    [ "${top,,}" != "${repo,,}" ] || in_repo=1
fi
if [ "$in_repo" = 1 ]; then
    echo "Abbruch: Der Zielordner $dest liegt im Repo. Sicherungen enthalten Geheimnisse und gehören nicht dorthin (FW_BACKUP_DIR ändern)." >&2
    exit 2
fi
# … und in keinem Ordner, den ein Cloud-Dienst abgleicht.
if grep -qiE 'onedrive|dropbox|icloud|google[ _-]?drive' <<<"$dest"; then
    echo "Abbruch: Der Zielordner $dest liegt in einem Cloud-Ordner. Sicherungen enthalten Geheimnisse und gehören nicht dorthin (FW_BACKUP_DIR ändern)." >&2
    exit 2
fi

bin=/usr/local/bin/fw-alarm
conf=/etc/fw-alarm/config.toml

# ServerAlive*: Bricht die Verbindung mitten im Holen weg, merkt ssh das nach
# etwa einer Minute, statt ewig zu warten.
ssh_vm() { ssh -i "$key" -o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=15 -o ServerAliveCountMax=4 "$host" "$@"; }
fail() {
    echo "FEHLER: Sicherung gescheitert - $*" >&2
    exit 1
}

# --- auf der VM: flush, check-state ------------------------------------------
# Läuft der Server, muss flush gelingen (sonst fehlte Ausstehendes im Archiv);
# läuft er nicht, ist der Stand auf der Platte schon vollständig.
if ! ssh_vm "if sudo -u fwalarm $bin flush --config $conf >&2; then :; elif systemctl is-active --quiet fw-alarm; then exit 1; else echo 'Hinweis: fw-alarm läuft nicht - gesichert wird der Stand auf der Platte.' >&2; fi"; then
    fail "fw-alarm flush auf der VM gescheitert (Server läuft, sichert aber nicht) - ältere Sicherungen bleiben."
fi
if ! ssh_vm "sudo -u fwalarm $bin check-state --config $conf" >&2; then
    fail "fw-alarm check-state auf der VM kann state.json nicht lesen (Meldung oben) - ältere Sicherungen bleiben."
fi

mkdir -p "$dest"
chmod 700 "$dest" 2>/dev/null || true
part="$dest/.fw-alarm-go-$$.part"
check="$dest/.fw-alarm-go-$$.check"
trap 'rm -rf "$part" "$check"' EXIT

# --- holen ------------------------------------------------------------------
# tar meldet 1, wenn sich eine Datei ändert, während es sie liest (Verlauf,
# Laufzeitdaten) - das Archiv ist dann trotzdem vollständig. Ob wirklich
# alles drin ist, wird gleich am Archiv selbst geprüft.
if ! ssh_vm "sudo tar -czf - -C / var/lib/fw-alarm etc/fw-alarm/config.toml || [ \$? -eq 1 ]" > "$part"; then
    fail "die VM hat kein vollständiges Archiv geliefert (Verbindung, sudo oder tar)."
fi

# --- prüfen, bevor die Datei ihren endgültigen Namen bekommt ------------------
# (Erst einlesen, dann suchen: "tar | grep -q" scheitert mit pipefail.)
members="$(tar -tzf - < "$part" 2>/dev/null)" || fail "das Archiv ist beschädigt oder unvollständig (Übertragung abgebrochen?)."
for need in var/lib/fw-alarm/state.json etc/fw-alarm/config.toml; do
    grep -qxF "$need" <<<"$members" || fail "im Archiv fehlt $need - ältere Sicherungen bleiben."
done
(umask 077 && mkdir "$check")
tar -xzf - -C "$check" var/lib/fw-alarm/state.json etc/fw-alarm/config.toml < "$part" \
    || fail "das Archiv lässt sich nicht auspacken."
[ -s "$check/var/lib/fw-alarm/state.json" ] || fail "state.json im Archiv ist leer - ältere Sicherungen bleiben."
[ -s "$check/etc/fw-alarm/config.toml" ] || fail "config.toml im Archiv ist leer - ältere Sicherungen bleiben."

# Mit dem Programm dieses Repos (falls gebaut): state.json streng lesbar?
local_bin=""
for b in "$repo/bin/fw-alarm" "$repo/bin/fw-alarm.exe"; do
    if [ -x "$b" ]; then local_bin="$b"; break; fi
done
if [ -n "$local_bin" ]; then
    # Nur der ausgepackte Zustand: eine Konfiguration, die allein state_dir
    # nennt (das Programm unter Windows versteht nur C:/…-Pfade).
    sdir="$check/var/lib/fw-alarm"
    if command -v cygpath >/dev/null 2>&1; then sdir="$(cygpath -m "$sdir")"; fi
    case "$sdir" in *'"'* | *'\'*) fail "unbrauchbarer Pfad für die Prüfung: $sdir" ;; esac
    printf 'state_dir = "%s"\n' "$sdir" > "$check/check.toml"
    if ! local_out="$("$local_bin" check-state --config "$check/check.toml" 2>&1)"; then
        printf '%s\n' "$local_out" >&2
        # Ein älteres bin/fw-alarm auf dem PC kennt ein neueres Schema nicht.
        # Das eingespielte Programm hat die Datei auf der VM eben gelesen
        # (check-state oben) - dann ist nur das Programm auf dem PC veraltet.
        if grep -q 'neueres Schema' <<<"$local_out"; then
            echo "Hinweis: bin/fw-alarm auf diesem PC ist älter als das Programm auf der VM (kennt das Schema nicht) - geprüft hat das Programm auf der VM. Neu bauen: bash tools/test-go.sh" >&2
        else
            fail "bin/fw-alarm check-state kann die state.json der Sicherung nicht lesen (Meldung oben) - ältere Sicherungen bleiben."
        fi
    else
        printf '%s\n' "$local_out" >&2
    fi
fi
rm -rf "$check"

name="fw-alarm-go-$(date -u +%Y%m%dT%H%M%SZ).tgz"
chmod 600 "$part" 2>/dev/null || true
mv -f "$part" "$dest/$name"

# Aufräumen: nur eigene Dateien (Namensmuster), die ältesten zuerst.
shopt -s nullglob
all=("$dest"/fw-alarm-go-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z.tgz)
shopt -u nullglob
extra=$(( ${#all[@]} - keep ))
if [ "$extra" -gt 0 ]; then
    rm -f -- "${all[@]:0:extra}"
else
    extra=0
fi

files="$(grep -vc '/$' <<<"$members" || true)"
echo "Sicherung: $dest/$name ($files Dateien) - $(( ${#all[@]} - extra )) Sicherungen im Ordner"
