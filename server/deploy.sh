#!/usr/bin/env bash
# Spielt einen Stand von nas_dashboard/ auf die Oracle-VM ein.
#
# Aufruf vom PC (Git Bash), im Repo:
#     bash server/deploy.sh <git-rev>          z.B. HEAD
#
# Ablauf: Sicherung von Daten + config.php auf diesen PC (server/backup.sh)
# → git archive <rev> → VM (frischer Ordner unter /tmp) → rsync in den Webroot
# → PHP-FPM neu laden → Prüfsummen ALLER eingespielten Dateien gegen die
# Git-Blobs dieses Stands vergleichen. Ausgabe am Ende:
#     deployed <sha>: N files, 0 mismatches
# Rückgabe: 0 = eingespielt und gesichert; 1 = Einspielen gescheitert;
# 3 = eingespielt, aber die Sicherung ist gescheitert.
#
# Nie angefasst werden config.php (liegt nur auf der VM) und die Daten.
# Nicht eingespielt werden SETUP.md, config.example.php, data/ und
# webassets.go (bettet die Oberfläche in die Go-Fassung ein, gehört nicht in
# den Webroot).
# Eingespielt wird nur, was auf origin/main liegt (erst pushen).
# Läuft auf der VM schon die Go-Fassung (fw-alarm.service eingeschaltet oder aktiv), verweigert
# es sich: Dann gilt server/go/deploy.sh.
#
# Ziel: Die Adresse der VM steht bewusst NICHT im (öffentlichen) Repo. Sie
# kommt aus der Umgebung (FW_DEPLOY_HOST=ubuntu@<IP>) oder aus der lokalen,
# nicht versionierten Datei server/deploy.local mit der Zeile
#     FW_DEPLOY_HOST=ubuntu@<IP der VM>
# SSH-Schlüssel: FW_DEPLOY_KEY (Standard ~/.ssh/oci_fw_alarm).
set -euo pipefail

rev="${1:-}"
if [ -z "$rev" ]; then
    echo "Aufruf: bash server/deploy.sh <git-rev>" >&2
    exit 2
fi
cd "$(git rev-parse --show-toplevel)"

host="${FW_DEPLOY_HOST:-}"
if [ -z "$host" ] && [ -f server/deploy.local ]; then
    host="$(sed -n 's/^FW_DEPLOY_HOST=//p' server/deploy.local | head -n 1 | tr -d '\r" ')"
fi
if ! [[ $host =~ ^[A-Za-z0-9._-]+@[A-Za-z0-9.:_-]+$ ]]; then
    echo "Ziel fehlt: FW_DEPLOY_HOST=ubuntu@<IP der VM> setzen oder in server/deploy.local eintragen." >&2
    exit 2
fi
key="${FW_DEPLOY_KEY:-$HOME/.ssh/oci_fw_alarm}"
app="/srv/fw-alarm/app"

ssh_vm() { ssh -i "$key" -o BatchMode=yes -o ConnectTimeout=15 "$host" "$@"; }

sha="$(git rev-parse --verify --quiet "$rev^{commit}")" || {
    echo "Unbekannter Stand: $rev" >&2
    exit 2
}
git fetch --quiet origin main
if ! git merge-base --is-ancestor "$sha" origin/main; then
    echo "Abbruch: $sha liegt nicht auf origin/main - erst 'git push origin main'." >&2
    exit 1
fi

# Nach dem Umschalten auf die Go-Fassung bedient fw-alarm.service das
# Dashboard: Ein Einspielen hier ginge in einen toten Webroot. Eingeschaltet
# zählt schon (und "activating": ein Dienst in seiner Neustart-Schleife meldet
# nie "active").
go_state="$(ssh_vm 'echo "go=$(systemctl is-enabled fw-alarm 2>/dev/null)/$(systemctl is-active fw-alarm 2>/dev/null)"' 2>/dev/null || true)"
case "$go_state" in
    go=enabled*/* | go=*/active | go=*/activating | go=*/reloading | go=*/deactivating)
        echo "Abbruch: Auf der VM ist die Go-Fassung eingeschaltet oder läuft (fw-alarm.service: ${go_state#go=}) - einspielen mit: bash server/go/deploy.sh <git-rev>" >&2
        exit 1
        ;;
esac

# Was nicht auf den Server gehört (gleiche Liste wie die rsync-Ausnahmen unten).
skip='^nas_dashboard/(config\.php|SETUP\.md|config\.example\.php|data/|webassets\.go)'

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# Soll-Liste: sha256 jedes Git-Blobs dieses Stands (unabhängig davon, wie die
# Dateien im Arbeitsverzeichnis des PCs gerade aussehen - CRLF/LF).
git ls-tree -r --name-only "$sha" nas_dashboard/ | grep -vE "$skip" | LC_ALL=C sort > "$tmp/files"
count="$(wc -l < "$tmp/files" | tr -d ' ')"
if [ "$count" -lt 10 ]; then
    echo "Abbruch: nur $count Dateien unter nas_dashboard/ in $sha - falscher Stand?" >&2
    exit 1
fi
: > "$tmp/want"
while IFS= read -r f; do
    sum="$(git cat-file blob "$sha:$f" | sha256sum | cut -d' ' -f1)"
    printf '%s  %s\n' "$sum" "${f#nas_dashboard/}" >> "$tmp/want"
done < "$tmp/files"

# Vor jeder Änderung auf dem Server: Daten und config.php auf diesen PC
# sichern (server/backup.sh). Scheitert das, wird trotzdem eingespielt - ein
# Deploy kann eilig sein und fasst weder Daten noch config.php an -, der Lauf
# endet dann aber mit einer Warnung und Rückgabe 3.
backup_ok=1
if ! FW_DEPLOY_HOST="$host" FW_DEPLOY_KEY="$key" bash server/backup.sh; then
    backup_ok=0
    echo "ACHTUNG: Sicherung vor dem Einspielen gescheitert - es wird trotzdem eingespielt." >&2
fi

# Archiv ohne Zeilenenden-Umwandlung (core.autocrlf des PCs darf nicht
# mitreden): Auf dem Server liegen exakt die Bytes aus Git.
# Zwischenablage auf der VM: frisch angelegter Ordner mit zufälligem Namen,
# nur für den eigenen Benutzer (mktemp -d). Ein fester Pfad unter /tmp ließe
# sich von einem anderen Benutzer der VM vorab anlegen und austauschen -
# danach kopiert rsync als root daraus in den Webroot.
remote_tmp="$(ssh_vm 'mktemp -d /tmp/fw-deploy.XXXXXXXXXX')"
if ! [[ $remote_tmp =~ ^/tmp/fw-deploy\.[A-Za-z0-9]{10}$ ]]; then
    echo "Zwischenablage auf der VM konnte nicht angelegt werden: $remote_tmp" >&2
    exit 1
fi
git -c core.autocrlf=false -c core.eol=lf archive --format=tar "$sha" nas_dashboard \
    | ssh_vm "tar -x -C '$remote_tmp'"

# --delay-updates: Alle Dateien werden erst am Ende gemeinsam umbenannt (die
# Box fragt alle 10 s an - das Fenster mit gemischtem Stand bleibt winzig).
# --delete-after entfernt, was es im neuen Stand nicht mehr gibt; die
# Ausnahmen (config.php!) bleiben dabei unberührt.
ssh_vm "sudo rsync -rlt --delete-after --delay-updates --chmod=D755,F644 \
    --exclude=/config.php --exclude=/SETUP.md --exclude=/config.example.php --exclude=/data/ \
    --exclude=/webassets.go \
    '$remote_tmp/nas_dashboard/' '$app/' \
  && sudo systemctl reload php8.3-fpm \
  && printf '%s %s\n' '$sha' \"\$(date -Is)\" | sudo tee /srv/fw-alarm/deployed-rev >/dev/null \
  && rm -rf '$remote_tmp'"

# Ist-Liste vom Server: alles im Webroot außer config.php.
ssh_vm "cd '$app' && sudo find . -type f ! -path ./config.php -print0 | LC_ALL=C sort -z | sudo xargs -0 sha256sum" \
    | sed 's#  \./#  #' | tr -d '\r' | LC_ALL=C sort -k2 > "$tmp/have"
LC_ALL=C sort -k2 "$tmp/want" > "$tmp/want.sorted"

if diff "$tmp/want.sorted" "$tmp/have" > "$tmp/diff"; then
    echo "deployed $sha: $count files, 0 mismatches"
else
    bad="$(grep -c '^[<>]' "$tmp/diff" || true)"
    echo "FEHLER: Server weicht von $sha ab ($bad Zeilen; < = erwartet, > = auf dem Server):" >&2
    sed 's/^\([<>]\) [0-9a-f]\{64\}  /\1 /' "$tmp/diff" | grep '^[<>]' | sort -u >&2
    exit 1
fi

if [ "$backup_ok" != 1 ]; then
    echo "ACHTUNG: Eingespielt, aber die Sicherung ist gescheitert (Meldung weiter oben) - 'bash server/backup.sh' erneut versuchen." >&2
    exit 3
fi
