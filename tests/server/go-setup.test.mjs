// Tests für server/setup.sh und die Units unter server/systemd/.
// setup.sh läuft als Kopie, deren Zielordner (Zeilen unit_dir=, conf_dir=,
// trial_conf_dir=) in einen Test-Ordner zeigen; id, useradd, install, stat
// und systemctl sind Attrappen. Kein root, keine echte VM.
// Aufruf: node --test "tests/server/*.test.mjs"
import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmodSync, cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { delimiter, join } from 'node:path';

const repo = join(import.meta.dirname, '..', '..');
const fwd = (p) => p.replace(/\\/g, '/');
// setup.sh verweigert den Start aus /tmp – der Test-Ordner liegt deshalb im
// Home-Ordner (unter Git Bash ist auch der Temp-Ordner von Windows /tmp).
const tmp = mkdtempSync(join(homedir(), '.fw-go-setup-'));
after(() => rmSync(tmp, { recursive: true, force: true }));

const LIVE = readFileSync(join(repo, 'server/systemd/fw-alarm.service'), 'utf8');
const directives = (text) => text.split('\n').filter((l) => l && !l.startsWith('#'));

// Die Probe-Unit: Das Programm selbst verlangt bei jedem Laden der
// Konfiguration genau den geschlossenen Port (Prüfung B-04).
const REQUIRE = 'Environment=FW_ALARM_REQUIRE_BARK_HOST=http://127.0.0.1:9';
const PRE = `ExecStartPre=/bin/grep -q '^bark_host = "http://127.0.0.1:9"$' /etc/fw-alarm-trial/config.toml`;

test('die Unit hat genau die Werte aus dem Plan (Aufgabe 30)', () => {
  const want = [
    '[Unit]', 'Description=FW-Alarm Dashboard (fw-alarm serve)', 'After=network-online.target',
    'Wants=network-online.target', 'StartLimitIntervalSec=0', '', '[Service]', 'Type=notify', 'NotifyAccess=main',
    'User=fwalarm', 'Group=fwalarm', 'Environment=GOMEMLIMIT=200MiB',
    'ExecStart=/usr/local/bin/fw-alarm serve --config /etc/fw-alarm/config.toml',
    // "-" (Aufgabe 31): Scheitert die Meldung, gilt der Dienst nicht als gescheitert.
    'ExecStopPost=-/usr/local/bin/fw-alarm report-failure --config /etc/fw-alarm/config.toml',
    'Restart=always', 'RestartSec=1', 'RestartSteps=6', 'RestartMaxDelaySec=60', 'WatchdogSec=180',
    'TimeoutStopSec=60', 'StateDirectory=fw-alarm', 'StateDirectoryMode=0700', 'RuntimeDirectory=fw-alarm',
    'RuntimeDirectoryMode=0750', 'RuntimeDirectoryPreserve=yes', 'ConfigurationDirectory=fw-alarm',
    'ConfigurationDirectoryMode=0750', 'MemoryMax=256M', 'UMask=0077', 'NoNewPrivileges=yes',
    'ProtectSystem=strict', 'ProtectHome=yes', 'PrivateTmp=yes', 'PrivateDevices=yes', 'ProtectKernelTunables=yes',
    'ProtectKernelModules=yes', 'ProtectKernelLogs=yes', 'ProtectControlGroups=yes', 'ProtectClock=yes',
    'ProtectHostname=yes',
    // Prüfung B-07: fremde Prozesse unsichtbar, von /proc nur die eigenen
    // Einträge (Go liest nur /proc/self), eigener IPC-Namensraum.
    'ProtectProc=invisible', 'ProcSubset=pid', 'PrivateIPC=yes', 'RemoveIPC=yes',
    'RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX', 'RestrictNamespaces=yes',
    'RestrictRealtime=yes', 'RestrictSUIDSGID=yes', 'LockPersonality=yes', 'MemoryDenyWriteExecute=yes',
    'SystemCallArchitectures=native', 'SystemCallFilter=@system-service', 'SystemCallErrorNumber=EPERM',
    'CapabilityBoundingSet=', 'AmbientCapabilities=', '', '[Install]', 'WantedBy=multi-user.target', '',
  ];
  assert.deepEqual(LIVE.split('\n').filter((l) => !l.startsWith('#')), want);
});

test('die Ballast-Unit hält BALLAST_MB (64) belegt, darf nicht auslagern und geht vor dem Dashboard', () => {
  const b = readFileSync(join(repo, 'server/systemd/fw-alarm-ballast.service'), 'utf8');
  assert.match(b, /^Environment=BALLAST_MB=64$/m);
  assert.match(b, /^MemoryMax=96M$/m);
  assert.match(b, /^MemorySwapMax=0$/m);
  assert.match(b, /^OOMScoreAdjust=1000$/m);
  assert.match(b, /^ExecStart=\/usr\/bin\/python3 -c ".*os\.environ\['BALLAST_MB'\].*signal\.pause\(\)"$/m);
  // systemd ersetzte $… und %… im Befehl – keins davon darin.
  const exec = b.match(/^ExecStart=(.*)$/m)[1];
  assert.doesNotMatch(exec, /[$%\\]/);
});

function run(args, env = {}, script = join(repo, 'server/setup.sh')) {
  const r = spawnSync('bash', [fwd(script), ...args], { encoding: 'utf8', env: { ...process.env, ...env } });
  return { code: r.status, out: r.stdout, err: r.stderr };
}

test('--print-trial-unit: dieselbe Unit, eigene Ordner und Konfiguration, kein Bark erreichbar, nicht einschaltbar', () => {
  const r = run(['--print-trial-unit']);
  assert.equal(r.code, 0, r.err);
  const trial = r.out;
  for (const line of [
    'ExecStart=/usr/local/bin/fw-alarm serve --config /etc/fw-alarm-trial/config.toml',
    'ExecStopPost=-/usr/local/bin/fw-alarm report-failure --config /etc/fw-alarm-trial/config.toml',
    'StateDirectory=fw-alarm-trial', 'RuntimeDirectory=fw-alarm-trial', 'ConfigurationDirectory=fw-alarm-trial',
    'IPAddressDeny=any', 'IPAddressAllow=localhost', PRE, REQUIRE,
    // Die Probe gibt nach 5 Starts in 10 min auf (verweigert ExecStartPre den Start).
    'StartLimitIntervalSec=10min', 'StartLimitBurst=5',
  ]) {
    assert.ok(trial.split('\n').includes(line), `fehlt: ${line}\n${trial}`);
  }
  assert.doesNotMatch(trial, /\/etc\/fw-alarm\/|=fw-alarm$|\[Install\]|WantedBy|^StartLimitIntervalSec=0$/m);
  // Alles andere ist Zeile für Zeile die Unit des echten Dienstes.
  const changed = /^(Description|ExecStart|ExecStopPost|StateDirectory|RuntimeDirectory|ConfigurationDirectory|StartLimitIntervalSec)=|^\[Install\]$|^WantedBy=/;
  const added = new Set(['IPAddressDeny=any', 'IPAddressAllow=localhost', 'StartLimitBurst=5', PRE, REQUIRE]);
  assert.deepEqual(
    directives(trial).filter((l) => !changed.test(l) && !added.has(l)),
    directives(LIVE).filter((l) => !changed.test(l)),
  );
  // Die Prüfung vor dem Start vor ExecStart.
  const lines = trial.split('\n');
  assert.ok(lines.indexOf(PRE) < lines.findIndex((l) => l.startsWith('ExecStart=')));
});

test('die Prüfung vor dem Start lässt nur den geschlossenen Bark-Port durch', () => {
  const dir = mkdtempSync(join(tmp, 'pre-'));
  const conf = join(dir, 'config.toml');
  // So zerlegt systemd die Zeile: einfache Anführungszeichen wie die Shell.
  const cmd = PRE.slice('ExecStartPre='.length).replace('/bin/grep', 'grep').replace('/etc/fw-alarm-trial/config.toml', `"${fwd(conf)}"`);
  const cases = [
    ['bark_host = "http://127.0.0.1:9"\n', 0],
    ['bark_host = "https://api.day.app"\n', 1],
    ['bark_host = "http://127.0.0.1:9/"\n', 1],
    ['bark_host = "http://127.0.0.1:90"\n', 1],
    ['# bark_host = "http://127.0.0.1:9"\n', 1],
    ['', 1],
  ];
  for (const [text, want] of cases) {
    writeFileSync(conf, text);
    const r = spawnSync('bash', ['-c', cmd], { encoding: 'utf8' });
    assert.equal(r.status, want, JSON.stringify(text));
  }
});

// --- Einrichtung mit Attrappen ----------------------------------------------
const bin = join(tmp, 'bin');
mkdirSync(bin);
const put = (name, text) => { writeFileSync(join(bin, name), text); chmodSync(join(bin, name), 0o755); };
put('id', '#!/usr/bin/env bash\nprintf \'id %s\\n\' "$*" >> "$LOG"\nif [ "$1" = -u ] && [ -n "$2" ]; then [ -n "$FAKE_USER" ] && echo 990; [ -n "$FAKE_USER" ]; exit; fi\necho 0\n');
put('useradd', '#!/usr/bin/env bash\nprintf \'useradd %s\\n\' "$*" >> "$LOG"\n');
put('systemctl', '#!/usr/bin/env bash\nprintf \'systemctl %s\\n\' "$*" >> "$LOG"\n');
put('stat', '#!/usr/bin/env bash\nif [ "$1" = -c ] && [ "$2" = %U ]; then echo root; exit; fi\nexec /usr/bin/stat "$@"\n');
put('install', [
  '#!/usr/bin/env bash',
  'printf \'install %s\\n\' "$*" >> "$LOG"',
  'mode=; dir=0; args=()',
  'while [ $# -gt 0 ]; do case "$1" in -o|-g) shift 2 ;; -m) mode=$2; shift 2 ;; -d) dir=1; shift ;; *) args+=("$1"); shift ;; esac; done',
  'if [ "$dir" = 1 ]; then mkdir -p "${args[@]}"; exit; fi',
  'cp "${args[0]}" "${args[1]}" && chmod "$mode" "${args[1]}"',
  '',
].join('\n'));

let seq = 0;
function setupRun(args, env = {}) {
  seq += 1;
  const root = join(tmp, `root${seq}`);
  // Nur, was setup.sh braucht (im Ordner server/ liegt auch die nicht
  // versionierte deploy.local).
  const copy = join(tmp, `fw-server${seq}`);
  mkdirSync(copy);
  cpSync(join(repo, 'server/setup.sh'), join(copy, 'setup.sh'));
  cpSync(join(repo, 'server/systemd'), join(copy, 'systemd'), { recursive: true });
  const script = join(copy, 'setup.sh');
  const src = readFileSync(script, 'utf8');
  const mapped = src
    .replace(/^unit_dir=.*$/m, `unit_dir=${fwd(join(root, 'units'))}`)
    .replace(/^conf_dir=.*$/m, `conf_dir=${fwd(join(root, 'etc-fw-alarm'))}`)
    .replace(/^trial_conf_dir=.*$/m, `trial_conf_dir=${fwd(join(root, 'etc-fw-alarm-trial'))}`)
    .replace(/^python=.*$/m, `python=${fwd(join(root, 'python3'))}`);
  assert.notEqual(mapped, src);
  for (const v of ['unit_dir', 'conf_dir', 'trial_conf_dir']) assert.match(src, new RegExp(`^${v}=/etc/`, 'm'));
  writeFileSync(script, mapped);
  mkdirSync(join(root, 'units'), { recursive: true });
  const log = join(root, 'calls.log');
  const r = run(args, { PATH: bin + delimiter + process.env.PATH, LOG: fwd(log), FAKE_USER: '1', SUDO_USER: '', ...env }, script);
  const calls = existsSync(log) ? readFileSync(log, 'utf8').split('\n').filter(Boolean) : [];
  return { ...r, root, calls };
}

test('installiert beide Units und /etc/fw-alarm (root:fwalarm 0750) – schaltet nichts ein, startet nichts', () => {
  const r = setupRun([]);
  assert.equal(r.code, 0, r.out + r.err);
  assert.equal(readFileSync(join(r.root, 'units/fw-alarm.service'), 'utf8'), LIVE);
  assert.equal(readFileSync(join(r.root, 'units/fw-alarm-ballast.service'), 'utf8'),
    readFileSync(join(repo, 'server/systemd/fw-alarm-ballast.service'), 'utf8'));
  assert.equal(existsSync(join(r.root, 'units/fw-alarm-trial.service')), false);
  assert.ok(r.calls.some((c) => /^install -d -o root -g fwalarm -m 0750 \S*etc-fw-alarm$/.test(c)), r.calls.join('\n'));
  assert.ok(r.calls.some((c) => /^install -o root -g root -m 0644 \S*fw-alarm\.service \S*units\/fw-alarm\.service$/.test(c)), r.calls.join('\n'));
  assert.deepEqual(r.calls.filter((c) => c.startsWith('systemctl ')), ['systemctl daemon-reload']);
  assert.deepEqual(r.calls.filter((c) => c.startsWith('useradd')), []);
  // Nginx und PHP fasst es nicht an.
  assert.doesNotMatch(readFileSync(join(repo, 'server/setup.sh'), 'utf8').split('\n').filter((l) => !/^\s*#/.test(l)).join('\n'),
    /nginx|php8|php-fpm|apt-get/);
});

test('--trial installiert zusätzlich die Probe-Unit und /etc/fw-alarm-trial', () => {
  const r = setupRun(['--trial']);
  assert.equal(r.code, 0, r.out + r.err);
  const trial = readFileSync(join(r.root, 'units/fw-alarm-trial.service'), 'utf8');
  assert.equal(trial, run(['--print-trial-unit']).out);
  assert.ok(trial.includes(`\n${PRE}\n`));
  assert.ok(r.calls.some((c) => /^install -d -o root -g fwalarm -m 0750 \S*etc-fw-alarm-trial$/.test(c)), r.calls.join('\n'));
  assert.deepEqual(r.calls.filter((c) => c.startsWith('systemctl ')), ['systemctl daemon-reload']);
});

test('fehlt der Benutzer fwalarm, wird er angelegt (ohne Anmeldung)', () => {
  const r = setupRun([], { FAKE_USER: '' });
  assert.equal(r.code, 0, r.out + r.err);
  const add = r.calls.filter((c) => c.startsWith('useradd'));
  assert.equal(add.length, 1, r.calls.join('\n'));
  assert.match(add[0], /--system .*--shell \/usr\/sbin\/nologin fwalarm$/);
});

test('verweigert falsche Aufrufe', () => {
  for (const args of [['--bogus'], ['--trial', '--trial'], ['--trial', 'x']]) {
    const r = setupRun(args);
    assert.equal(r.code, 2, args.join(' '));
    assert.deepEqual(r.calls.filter((c) => !c.startsWith('id ')), []);
  }
});

test('verweigert den Start aus /tmp, bevor es etwas anlegt', () => {
  // Kopie nach /tmp (unter Git Bash ist das der Temp-Ordner von MSYS).
  const r = spawnSync('bash', ['-c', [
    'set -u; d=$(mktemp -d /tmp/fw-setup.XXXXXXXX) || exit 90',
    'mkdir "$d/srv" && cp "$SRC/setup.sh" "$d/srv/" && cp -r "$SRC/systemd" "$d/srv/" || exit 91',
    'bash "$d/srv/setup.sh"; rc=$?; rm -rf "$d"; exit $rc',
  ].join('\n')], {
    encoding: 'utf8',
    env: { ...process.env, SRC: fwd(join(repo, 'server')), PATH: bin + delimiter + process.env.PATH, LOG: fwd(join(tmp, 'tmp-run.log')), FAKE_USER: '1' },
  });
  assert.equal(r.status, 1, r.stdout + r.stderr);
  assert.match(r.stderr, /Ordner für alle Benutzer/);
  const calls = existsSync(join(tmp, 'tmp-run.log')) ? readFileSync(join(tmp, 'tmp-run.log'), 'utf8') : '';
  assert.doesNotMatch(calls, /install|useradd|systemctl/);
});
