// Prüfstand für die Skripte unter server/ (deploy.sh, backup.sh): Die VM
// ist ein Ordner, ssh eine Attrappe. Die Attrappe schreibt jeden Befehl ins
// Protokoll und führt ihn dann WIRKLICH aus – nur mit den Pfaden der VM
// (/usr/local/, /etc/, /var/lib/fw-alarm, /home/ubuntu/) im Test-Ordner und
// mit Attrappen für sudo, systemctl, install und sleep. So läuft das
// Skript, das deploy.sh auf der VM ausführt, Zeile für Zeile mit.
// Das "Programm" fw-alarm ist ein Bash-Skript, das eine go-Attrappe baut:
// Es antwortet auf version, check-config, check-state, flush und health;
// FAKE_FAIL="<Etikett>-<Befehl> …" lässt einzelne Aufrufe scheitern
// (Etikett new = frisch gebaut, old = vorher installiert; <Etikett>-start:
// systemctl kann dieses Programm nicht starten; prev-<Befehl>: nur der
// Aufruf als fw-alarm.prev scheitert, etwa prev-check-state;
// prev-<Befehl>-schema: ebenso, mit der Meldung "neueres Schema").
// FAKE_SSH_FAIL=<Teilstück>: ein ssh-Aufruf, dessen Befehl es enthält,
// scheitert wie eine abgerissene Verbindung (Rückgabe 255).
// Die VM hat die systemd-Units des Repos unter /etc/systemd/system/.
// Keine echte VM, kein echtes ssh, kein Netz.
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import { spawnSync } from 'node:child_process';

export const fwd = (p) => p.replace(/\\/g, '/');

const SSH = String.raw`#!/usr/bin/env bash
for a in "$@"; do cmd=$a; done
printf '%s\n' "$cmd" >> "$FAKE_SSH_LOG"
if [ -n "${'$'}{FAKE_SSH_FAIL:-}" ] && [[ "$cmd" == *"$FAKE_SSH_FAIL"* ]]; then exit 255; fi
unix() { cygpath -u "$1" 2>/dev/null || printf '%s' "$1"; }
vm=$(unix "$FAKE_VM")
map() {
    sed -e "s#/home/ubuntu/#$vm/home/ubuntu/#g" -e "s#/usr/local/#$vm/usr/local/#g" \
        -e "s#/etc/#$vm/etc/#g" -e "s#/var/lib/fw-alarm#$vm/var/lib/fw-alarm#g" \
        -e "s#/run/fw-alarm#$vm/run/fw-alarm#g" -e "s# -C / # -C $vm/ #g"
}
export FAKE_VM="$vm" HOME="$vm/home/ubuntu" PATH="$(unix "$FAKE_VMBIN"):$PATH"
case "$cmd" in
    "mktemp -d ~/fw-deploy."*)
        out=${'$'}{FAKE_MKTEMP_OUT:-/home/ubuntu/fw-deploy.AbCdEfGhIj}
        case "$out" in /home/ubuntu/*) mkdir -p "$(printf '%s' "$out" | map)" ;; esac
        echo "$out"
        exit 0 ;;
esac
real=$(printf '%s' "$cmd" | map)
case "$cmd" in
    "sudo bash -s"*)
        # Das Skript für die VM kommt über stdin: mitschreiben, Pfade umbiegen.
        tee -a "$FAKE_SSH_LOG.stdin" | map > "$vm/remote-script.sh"
        eval "$real" < "$vm/remote-script.sh"
        exit ;;
    "cat > "*)
        eval "$real"
        rc=$?
        if [ -n "${'$'}{FAKE_CORRUPT_UPLOAD:-}" ]; then
            printf x >> "$(printf '%s' "$real" | sed "s/^cat > '\(.*\)'$/\1/")"
        fi
        exit $rc ;;
    "sudo tar "*)
        # Die Maske, unter der das Skript auf dem PC die .part-Datei anlegt.
        umask > "$FAKE_SSH_LOG.umask"
        if [ -n "${'$'}{FAKE_CUT:-}" ]; then eval "$real" | head -c "$FAKE_CUT"; exit 0; fi ;;
esac
eval "$real"
`;

// sudo auf der VM: merkt sich, als wer was lief.
const SUDO = String.raw`#!/usr/bin/env bash
user=root
if [ "$1" = "-u" ]; then user=$2; shift 2; fi
printf '%s %s\n' "$user" "$*" >> "$FAKE_VM/sudo.log"
if [ "$1" = tar ] && [ -n "${'$'}{FAKE_TAR_EXIT:-}" ]; then "$@"; exit "$FAKE_TAR_EXIT"; fi
exec "$@"
`;

// systemctl auf der VM: restart "startet" das installierte Programm (Kopie
// nach $FAKE_VM/running); is-enabled/is-active nach FAKE_ENABLED/FAKE_ACTIVE.
const SYSTEMCTL = String.raw`#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_VM/systemctl.log"
bin="$FAKE_VM/usr/local/bin/fw-alarm"
case "$*" in
    "restart fw-alarm")
        rm -f "$FAKE_VM/running"
        label=$(sed -n 's/^# LABEL=//p' "$bin")
        case " ${'$'}{FAKE_FAIL:-} " in *" $label-start "*) exit 1 ;; esac
        cp "$bin" "$FAKE_VM/running" ;;
    "is-enabled fw-alarm")
        s=${'$'}{FAKE_ENABLED:-enabled}; echo "$s"; [ "$s" = enabled ] ;;
    "is-active fw-alarm")
        s=${'$'}{FAKE_ACTIVE:-active}; echo "$s"; [ "$s" = active ] ;;
    "is-active --quiet fw-alarm")
        [ "${'$'}{FAKE_ACTIVE:-active}" = active ] ;;
    *) echo "systemctl-Attrappe: unbekannt: $*" >&2; exit 99 ;;
esac
`;

// install wie coreutils, nur ohne Besitzer (es gibt keinen root im Test).
const INSTALL = String.raw`#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_VM/install.log"
mode=; dir=0; args=()
while [ $# -gt 0 ]; do
    case "$1" in
        -o|-g) shift 2 ;;
        -m) mode=$2; shift 2 ;;
        -d) dir=1; shift ;;
        *) args+=("$1"); shift ;;
    esac
done
if [ "$dir" = 1 ]; then mkdir -p "${'$'}{args[@]}"; exit; fi
cp "${'$'}{args[0]}" "${'$'}{args[1]}" && { [ -z "$mode" ] || chmod "$mode" "${'$'}{args[1]}"; }
`;

// Das Programm fw-alarm als Bash-Skript (Etikett und Stand in den Kopfzeilen).
export function fakeProgram(label, version) {
  return String.raw`#!/usr/bin/env bash
# LABEL=${label}
# VERSION=${version}
label=${label}
cmd=$1
printf '%s %s\n' "$label" "$*" >> "$FAKE_VM/fw-alarm.log"
fails() { case " ${'$'}{FAKE_FAIL:-} " in *" $1 "*) return 0 ;; esac; return 1; }
case "$0" in
    *.prev)
        if fails "prev-$cmd-schema"; then echo "Fehler: state.json hat ein neueres Schema als dieses Programm: Schema 2 (prev)" >&2; exit 1; fi
        if fails "prev-$cmd"; then echo "Fehler: $cmd (prev)" >&2; exit 1; fi ;;
esac
case "$cmd" in
    version)
        if fails "$label-version"; then exit 1; fi
        echo "${version}" ;;
    check-config|check-state|flush)
        if fails "$label-$cmd"; then echo "Fehler: $cmd ($label)" >&2; exit 1; fi
        echo "ok $cmd ($label)" ;;
    health)
        run="$FAKE_VM/running"
        if [ ! -f "$run" ]; then echo running=0; exit 1; fi
        rl=$(sed -n 's/^# LABEL=//p' "$run"); rv=$(sed -n 's/^# VERSION=//p' "$run")
        printf 'running=1\nversion=%s\nstate=normal\nsave_ok=1\nconfig_ok=1\nsend_guard=aus\n' "$rv"
        if fails "$rl-health"; then exit 1; fi ;;
    *) echo "fw-alarm-Attrappe: unbekannt: $*" >&2; exit 2 ;;
esac
`;
}

// go auf dem PC: prüft den Quellbaum (keine CR – sonst hätte git archive
// Zeilenenden umgewandelt) und baut das Programm-Skript mit Etikett new.
const GO = String.raw`#!/usr/bin/env bash
printf 'pwd=%s CGO_ENABLED=%s GOOS=%s GOARCH=%s args=%s\n' "$(pwd)" "${'$'}{CGO_ENABLED-}" "${'$'}{GOOS-}" "${'$'}{GOARCH-}" "$*" >> "$FAKE_GO_LOG"
[ "$1" = build ] || { echo "go-Attrappe: $*" >&2; exit 99; }
# -U: grep unter Git Bash entfernte CR sonst vor dem Vergleich.
if grep -rlIU $'\r' . > "$FAKE_GO_LOG.crlf" 2>/dev/null; then echo "go-Attrappe: CR im Quellbaum: $(cat "$FAKE_GO_LOG.crlf")" >&2; exit 1; fi
[ -f go.mod ] || { echo "go-Attrappe: go.mod fehlt" >&2; exit 1; }
out=; ver=; prev=
for a in "$@"; do
    case "$prev" in
        -o) out=$a ;;
        -ldflags) ver=$(printf '%s' "$a" | sed -n 's/.*-X main\.version=\([^ ]*\).*/\1/p') ;;
    esac
    prev=$a
done
[ -n "$out" ] || { echo "go-Attrappe: -o fehlt" >&2; exit 1; }
if [ -n "${'$'}{FAKE_GO_FAIL:-}" ]; then echo "go-Attrappe: Bau scheitert" >&2; exit 1; fi
sed "s/@VERSION@/$ver/g" "$FAKE_TEMPLATE" > "$out"
chmod 755 "$out"
`;

export function makeBench(prefix) {
  const tmp = mkdtempSync(join(tmpdir(), prefix));
  const bin = join(tmp, 'bin');
  const vmbin = join(tmp, 'vmbin');
  mkdirSync(bin);
  mkdirSync(vmbin);
  const put = (dir, name, text) => {
    writeFileSync(join(dir, name), text);
    chmodSync(join(dir, name), 0o755);
  };
  put(bin, 'ssh', SSH);
  put(bin, 'go', GO);
  put(vmbin, 'sudo', SUDO);
  put(vmbin, 'systemctl', SYSTEMCTL);
  put(vmbin, 'install', INSTALL);
  put(vmbin, 'chown', '#!/usr/bin/env bash\nprintf \'%s\\n\' "$*" >> "$FAKE_VM/chown.log"\n');
  put(vmbin, 'sleep', '#!/usr/bin/env bash\nexit 0\n');
  const template = join(tmp, 'fw-alarm.template');
  writeFileSync(template, fakeProgram('new', '@VERSION@'));
  return { tmp, bin, vmbin, template };
}

export const UNITS = ['fw-alarm.service', 'fw-alarm-ballast.service'];

let seq = 0;
// Eine VM: /usr/local/bin/fw-alarm = altes Programm (läuft), Konfiguration
// und ein Zustand. old = false: frische VM ohne Programm und Dienst.
export function makeVm(bench, { old = true } = {}) {
  seq += 1;
  const vm = join(bench.tmp, `vm${seq}`);
  for (const d of ['usr/local/bin', 'etc/fw-alarm', 'var/lib/fw-alarm', 'home/ubuntu', 'etc/systemd/system/multi-user.target.wants']) {
    mkdirSync(join(vm, d), { recursive: true });
  }
  if (old) {
    writeFileSync(join(vm, 'usr/local/bin/fw-alarm'), fakeProgram('old', 'alt0000'));
    chmodSync(join(vm, 'usr/local/bin/fw-alarm'), 0o755);
    writeFileSync(join(vm, 'running'), fakeProgram('old', 'alt0000'));
    writeFileSync(join(vm, 'etc/systemd/system/multi-user.target.wants/fw-alarm.service'), '');
    for (const u of UNITS) writeFileSync(join(vm, 'etc/systemd/system', u), readFileSync(new URL(`../../server/systemd/${u}`, import.meta.url)));
    writeFileSync(join(vm, 'etc/fw-alarm/config.toml'), 'state_dir = "/var/lib/fw-alarm"\n');
    writeFileSync(join(vm, 'var/lib/fw-alarm/state.json'), '{"schema": 1, "recipients": []}\n');
    writeFileSync(join(vm, 'var/lib/fw-alarm/history.jsonl'), '{"event":"created","log_at":1}\n');
  }
  return { vm, dest: join(bench.tmp, `ziel${seq}`), sshLog: join(vm, 'ssh.log'), goLog: join(vm, 'go.log') };
}

// Eigenes kleines Repo mit server/ (deploy.sh, backup.sh, systemd/), go.mod und
// einem lokalen "origin" (kein Netz). core.autocrlf=true und core.eol=crlf
// stehen in seiner Konfiguration: Nur ein git archive mit beiden -c-Schaltern
// liefert den Quellbaum ohne CR.
export function makeRepo(bench, t, files = {}) {
  const work = join(bench.tmp, `repo${seq}`);
  const origin = join(bench.tmp, `origin${seq}.git`);
  const all = {
    'go.mod': 'module fwalarm\n\ngo 1.24\n',
    'cmd/fw-alarm/main.go': 'package main\n\nfunc main() {}\n',
    '.gitattributes': '*.txt text\n',
    'notiz.txt': 'Zeile 1\nZeile 2\n',
    ...files,
  };
  for (const [name, content] of Object.entries(all)) {
    mkdirSync(join(work, name, '..'), { recursive: true });
    writeFileSync(join(work, name), content);
  }
  mkdirSync(join(work, 'server'), { recursive: true });
  for (const f of ['deploy.sh', 'backup.sh', ...UNITS.map((u) => `systemd/${u}`)]) {
    const src = new URL(`../../server/${f}`, import.meta.url);
    mkdirSync(join(work, 'server', f, '..'), { recursive: true });
    if (existsSync(src)) writeFileSync(join(work, 'server', f), readFileSync(src));
  }
  const git = (args, cwd = work) => {
    const r = spawnSync('git', ['-c', 'user.name=Test', '-c', 'user.email=test@example.invalid', '-c', 'core.autocrlf=false', ...args], { cwd, encoding: 'utf8' });
    if (r.status !== 0) throw new Error(`git ${args.join(' ')}: ${r.stderr}`);
    return r.stdout.trim();
  };
  git(['init', '-q', '-b', 'main', '.']);
  git(['init', '-q', '--bare', fwd(origin)], bench.tmp);
  git(['add', '-A']);
  git(['commit', '-q', '-m', 'Stand']);
  git(['remote', 'add', 'origin', fwd(origin)]);
  git(['push', '-q', 'origin', 'main']);
  git(['config', 'core.autocrlf', 'true']);
  git(['config', 'core.eol', 'crlf']);
  return { work, git, sha: git(['rev-parse', 'HEAD']) };
}

export function runScript(bench, t, script, args, env = {}, cwd = undefined) {
  const r = spawnSync('bash', [script, ...args], {
    encoding: 'utf8',
    cwd,
    env: {
      ...process.env,
      PATH: bench.bin + delimiter + process.env.PATH,
      HOME: fwd(join(bench.tmp, 'pc-home')),
      FW_DEPLOY_HOST: 'ubuntu@vm.test',
      FW_DEPLOY_KEY: fwd(join(bench.tmp, 'kein-schluessel')),
      FW_BACKUP_DIR: fwd(t.dest),
      FW_BACKUP_KEEP: '',
      FAKE_VM: fwd(t.vm),
      FAKE_VMBIN: fwd(bench.vmbin),
      FAKE_SSH_LOG: fwd(t.sshLog),
      FAKE_GO_LOG: fwd(t.goLog),
      FAKE_TEMPLATE: fwd(bench.template),
      FAKE_FAIL: '',
      FAKE_ENABLED: '',
      FAKE_ACTIVE: '',
      FAKE_MKTEMP_OUT: '',
      FAKE_CORRUPT_UPLOAD: '',
      FAKE_CUT: '',
      FAKE_TAR_EXIT: '',
      FAKE_GO_FAIL: '',
      FAKE_SSH_FAIL: '',
      ...env,
    },
  });
  return { code: r.status, out: r.stdout, err: r.stderr };
}

export const lines = (file) => (existsSync(file) ? readFileSync(file, 'utf8').split('\n').filter(Boolean) : []);
export const label = (file) => (existsSync(file) ? (readFileSync(file, 'utf8').match(/^# LABEL=(\w+)$/m) || [])[1] : undefined);
