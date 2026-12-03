// Tests für server/go/cutover.sh (preflight, stop-timer, switch, stage) und
// server/go/rollback.sh. Die Skripte laufen als Kopie, deren Pfade (Zeilen
// bin=, conf=, state_dir= … oben im Skript) in eine "VM" im Test-Ordner
// zeigen; id, sudo, systemctl, php, ss, journalctl, install, chown, tar und
// sleep sind Attrappen (tar ruft das echte tar und protokolliert nur). Die
// Attrappe systemctl führt den Zustand jeder Unit in einer Datei
// (<aktiv> <eingeschaltet>), ss sieht, wer gerade läuft. Jeder Aufruf landet
// in EINEM Protokoll (calls.log, mit dem Benutzer, als der er lief) – so
// prüfen die Tests Reihenfolgen. Kein root, keine echte VM, kein Netz.
// Aufruf: node --test "tests/server/*.test.mjs"
import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { delimiter, join } from 'node:path';

const repo = join(import.meta.dirname, '..', '..');
// stage verweigert Ordner unter /tmp – der Test-Ordner liegt deshalb im
// Home-Ordner (unter Git Bash ist auch der Temp-Ordner von Windows /tmp).
const tmp = mkdtempSync(join(homedir(), '.fw-go-cutover-'));
after(() => rmSync(tmp, { recursive: true, force: true }));
const posix = (p) => (process.platform === 'win32'
  ? spawnSync('bash', ['-c', 'cygpath -u "$1"', '_', p], { encoding: 'utf8' }).stdout.trim()
  : p);

const bin = join(tmp, 'bin');
mkdirSync(bin);
const put = (dir, name, text) => { writeFileSync(join(dir, name), text); chmodSync(join(dir, name), 0o755); };
const LOG = 'printf \'%s %s\\n\' "${FAKE_AS:-root}"';
const FAILS = 'fails() { case " ${FAKE_FAIL:-} " in *" $1 "*) return 0 ;; esac; return 1; }';

put(bin, 'id', '#!/usr/bin/env bash\necho 0\n');
put(bin, 'sudo', '#!/usr/bin/env bash\nas=root\nif [ "$1" = -u ]; then as=$2; shift 2; fi\nexport FAKE_AS=$as\nexec "$@"\n');
put(bin, 'chown', `#!/usr/bin/env bash\n${LOG} "chown $*" >> "$FAKE_VM/calls.log"\n`);
put(bin, 'journalctl', `#!/usr/bin/env bash\n${LOG} "journalctl $*" >> "$FAKE_VM/calls.log"\n[ -z "\${FAKE_JOURNAL:-}" ] || printf '%s\\n' "$FAKE_JOURNAL"\nexit 0\n`);
put(bin, 'install', [
  '#!/usr/bin/env bash',
  `${LOG} "install $*" >> "$FAKE_VM/calls.log"`,
  'dir=0; args=()',
  'while [ $# -gt 0 ]; do case "$1" in -o|-g|-m) shift 2 ;; -d) dir=1; shift ;; *) args+=("$1"); shift ;; esac; done',
  '[ "$dir" = 1 ] && exec mkdir -p "${args[@]}"',
  'exec cp "${args[0]}" "${args[1]}"',
  '',
].join('\n'));
put(bin, 'tar', [
  '#!/usr/bin/env bash',
  `${LOG} "tar $*" >> "$FAKE_VM/calls.log"`,
  FAILS,
  'case "$1" in -c*) fails tar && exit 1 ;; esac',
  'for t in $(type -ap tar); do case "$t" in "$FAKE_BIN"/*) ;; *) exec "$t" "$@" ;; esac; done',
  'exit 127',
  '',
].join('\n'));
// php -r <code> <config.php> <ziel>: Ausgabe als JSON; php -r <code>
// <config.php>: ist bark_key_status gesetzt?
put(bin, 'php', [
  '#!/usr/bin/env bash',
  FAILS,
  'if [ "$#" -eq 4 ]; then',
  `  ${LOG} "php export $4" >> "$FAKE_VM/calls.log"`,
  '  fails php-export && exit 1',
  '  printf \'{\\n    "bark_key_status": "statuskey00001",\\n    "data_dir": "/srv/fw-alarm/data"\\n}\\n\' > "$4"',
  '  exit 0',
  'fi',
  `${LOG} "php status-check $3" >> "$FAKE_VM/calls.log"`,
  'fails bark-status && exit 1',
  'exit 0',
  '',
].join('\n'));
put(bin, 'systemctl', [
  '#!/usr/bin/env bash',
  `${LOG} "systemctl $*" >> "$FAKE_VM/calls.log"`,
  FAILS,
  'f() { printf \'%s/units/%s\' "$FAKE_VM" "${1%.service}"; }',
  'get() { if [ -f "$(f "$1")" ]; then cat "$(f "$1")"; else echo "inactive not-found"; fi; }',
  'set_() { printf \'%s %s\\n\' "$2" "$3" > "$(f "$1")"; }',
  'cmd=$1; shift; now=0; units=()',
  'for a in "$@"; do case "$a" in --now) now=1 ;; --quiet|-q) ;; *) units+=("${a%.service}") ;; esac; done',
  // FAKE_SIG "<befehl>-<erste Unit> …": wie Strg+C im Terminal – das Skript
  // und dieser Aufruf bekommen SIGINT (überhört das Skript es, erbt der
  // Aufruf das und läuft weiter). "<befehl>-<erste Unit>+": erst nachdem der
  // Aufruf getan ist, nur das Skript.
  'case " ${FAKE_SIG:-} " in *" $cmd-${units[0]} "*) kill -INT "$PPID"; kill -INT $$ ;; esac',
  'rc=0',
  'case "$cmd" in',
  '  is-active)',
  '    if [ "${units[0]}" = fw-alarm-cron ] && [ -f "$FAKE_VM/cron-runs" ]; then',
  '      n=$(cat "$FAKE_VM/cron-runs"); if [ "$n" -gt 0 ]; then echo $((n - 1)) > "$FAKE_VM/cron-runs"; echo activating; exit 3; fi',
  '    fi',
  '    read -r a e < <(get "${units[0]}"); echo "$a"; [ "$a" = active ]; exit ;;',
  '  is-enabled) read -r a e < <(get "${units[0]}"); echo "$e"; [ "$e" = enabled ]; exit ;;',
  '  disable) for u in "${units[@]}"; do if fails "disable-$u"; then rc=1; continue; fi; read -r a e < <(get "$u"); [ "$e" = masked ] || e=disabled; [ "$now" = 1 ] && ! fails "stop-$u" && a=inactive; set_ "$u" "$a" "$e"; done ;;',
  '  mask) for u in "${units[@]}"; do if fails "mask-$u"; then rc=1; continue; fi; read -r a e < <(get "$u"); set_ "$u" "$a" masked; done ;;',
  '  unmask) for u in "${units[@]}"; do read -r a e < <(get "$u"); [ "$e" = masked ] && e=disabled; set_ "$u" "$a" "$e"; done ;;',
  '  enable)',
  '    for u in "${units[@]}"; do',
  '      read -r a e < <(get "$u")',
  '      if [ "$e" = masked ]; then echo "Failed to enable unit: Unit file $u.service is masked." >&2; rc=1; continue; fi',
  '      [ "$u" = fw-alarm ] && { [ -e "$FAKE_WORK" ] && echo "work-da" || echo "work-weg"; } >> "$FAKE_VM/calls.log"',
  '      e=enabled',
  '      if [ "$now" = 1 ]; then if fails "start-$u"; then a=failed; rc=1; else a=active; fi; fi',
  '      set_ "$u" "$a" "$e"',
  '    done ;;',
  '  *) echo "systemctl-Attrappe: unbekannt: $cmd $*" >&2; exit 99 ;;',
  'esac',
  'case " ${FAKE_SIG:-} " in *" $cmd-${units[0]}+ "*) kill -INT "$PPID" ;; esac',
  'exit $rc',
  '',
].join('\n'));
put(bin, 'ss', [
  '#!/usr/bin/env bash',
  `${LOG} "ss $*" >> "$FAKE_VM/calls.log"`,
  'st() { [ -f "$FAKE_VM/units/$1" ] && cut -d" " -f1 "$FAKE_VM/units/$1"; }',
  '[ "$(st nginx)" = active ] && echo \'LISTEN 0 511 127.0.0.1:8080 0.0.0.0:* users:(("nginx",pid=700,fd=6),("nginx",pid=701,fd=6))\'',
  '[ "$(st fw-alarm)" = active ] && echo \'LISTEN 0 4096 127.0.0.1:8080 0.0.0.0:* users:(("fw-alarm",pid=811,fd=7))\'',
  '[ -n "${FAKE_PORT_STUCK:-}" ] && echo \'LISTEN 0 4096 127.0.0.1:8080 0.0.0.0:* users:(("fremd",pid=999,fd=3))\'',
  'exit 0',
  '',
].join('\n'));
// sleep: zählt mit; beim n-ten Mal trifft (wie im Betrieb) ein Status-Push
// der Box bzw. ein Aufruf des Außen-Wächters bei Nginx ein.
put(bin, 'sleep', [
  '#!/usr/bin/env bash',
  'n=$(( $(cat "$FAKE_VM/sleeps" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$FAKE_VM/sleeps"',
  'line() { echo "2026-12-01T20:0$n:00+01:00 \\"POST /api/$1.php\\" ${FAKE_CODE:-200} 2 rt=0.010 bridge=$2 \\"$3\\"" >> "$FAKE_ACCESS_LOG"; }',
  '[ "${FAKE_BOX_AFTER:-0}" = "$n" ] && line status 1 ESP32HTTPClient',
  '[ "${FAKE_WATCHER_AFTER:-0}" = "$n" ] && line alive - curl/8.5.0',
  'exit 0',
  '',
].join('\n'));

const FW = [
  '#!/usr/bin/env bash',
  // Eine Vorgabe für bark_host (FW_ALARM_REQUIRE_BARK_HOST) steht mit im Protokoll.
  `${LOG} "fw-alarm \${FW_ALARM_REQUIRE_BARK_HOST:+(bark_host=$FW_ALARM_REQUIRE_BARK_HOST) }$*" >> "$FAKE_VM/calls.log"`,
  FAILS,
  'cmd=$1; shift',
  'case "$cmd" in',
  '  import-php)',
  '    pre=0; st=; oc=; cj=; scrub=0; guard=',
  '    while [ $# -gt 0 ]; do case "$1" in --preflight) pre=1 ;; --scrub-keys) scrub=1 ;; --out-state) st=$2; shift ;; --out-config) oc=$2; shift ;; --config-json) cj=$2; shift ;; --send-guard-minutes) guard=$2; shift ;; esac; shift; done',
  '    [ -s "$cj" ] || { echo "Fehler: --config-json $cj fehlt" >&2; exit 1; }',
  '    if [ "$pre" = 1 ]; then',
  '      echo "Vorab-Prüfung der PHP-Daten (nur gelesen):"',
  '      fails preflight && echo "VERBIETET: Demo-Modus ist an – erst im Dashboard ausschalten"',
  '      echo "Offline-Schwelle: 900 s (15 min) – den Halt der Brücke spätestens 15 min nach dem Start von fw-alarm aufheben (sonst meldet der Server „Box OFFLINE“)."',
  '      if fails preflight; then echo "Ergebnis: Umschalten NICHT möglich (1 Punkte)."; exit 1; fi',
  '      echo "Ergebnis: nichts spricht gegen das Umschalten."; exit 0',
  '    fi',
  '    fails import && { echo "Fehler: Übernahme gescheitert (Attrappe)" >&2; exit 1; }',
  '    cp "$cj" "$FAKE_VM/json-bei-import"',
  '    ls "$FAKE_VM/root/fw-alarm-php-sicherung" > "$FAKE_VM/sicherung-bei-import" 2>&1',
  '    mkdir -p "$st" && printf \'{"schema": 1}\\n\' > "$st/state.json"',
  '    {',
  '      echo \'bark_host = "https://api.day.app"\'',
  '      echo "state_dir = \\"$st\\""',
  '      echo \'# listen = "0.0.0.0:80"\'',
  '      echo \'listen = "127.0.0.1:8080"\'',
  '      echo \'control_socket = "/run/fw-alarm/control.sock"\'',
  '      if [ -n "$guard" ]; then echo \'send_guard_keys = ["statuskey00001"]\'; echo \'send_guard_until = "2026-12-01 21:35"\'',
  '      else echo \'send_guard_keys = []\'; echo \'send_guard_until = ""\'; fi',
  '    } > "$oc"',
  '    [ "$scrub" = 1 ] && echo "Bark-Keys ersetzt: 6, verblieben: ${FAKE_SCRUB_LEFT:-0}"',
  '    echo "Zustand lesbar: 5 Empfänger, Listen-Version 15."; exit 0 ;;',
  '  check-config|check-state)',
  '    fails "$cmd" && { echo "Fehler: $cmd (Attrappe)" >&2; exit 1; }',
  '    echo "Zustand lesbar: 2 Empfänger, Listen-Version 15."',
  '    case " $* " in *" --list "*) printf \'3\\tAnna Probe\\tannake...\\tlaut\\n4\\tCarla Muster\\tcarlak...\\tstumm\\n\' ;; esac',
  '    exit 0 ;;',
  '  health)',
  '    a=$(cut -d" " -f1 "$FAKE_VM/units/fw-alarm" 2>/dev/null)',
  '    [ "$a" = active ] || { echo running=0; exit 1; }',
  '    printf \'running=1\\nversion=abc\\nstate=normal\\nsave_ok=1\\nconfig_ok=1\\nalarm_mode=live\\nalarm_targets=1\\nsend_guard=%s\\n\' "${FAKE_GUARD:-aktiv bis 21:35 (1 Keys)}"',
  '    fails health && exit 1; exit 0 ;;',
  '  version) echo abc ;;',
  '  *) echo "fw-alarm-Attrappe: unbekannt: $cmd" >&2; exit 2 ;;',
  'esac',
  '',
].join('\n');

const now = () => Math.floor(Date.now() / 1000);
const journal = (msg, age = 300) => `${now() - age}.123456 fw-alarm-vm php[4242]: ${msg}`;
const GOOD_LINE = 'WEB_OK | OK | WATCHER_OK';

let seq = 0;
// Eine VM wie am Abend des Umschaltens: Nginx und PHP-FPM laufen, Timer aus
// (nach stop-timer), fw-alarm installiert, aber nicht eingeschaltet.
function makeVm({ units = {}, files = {} } = {}) {
  seq += 1;
  const W = join(tmp, `vm${seq}`);
  const P = posix(W);
  for (const d of ['usr/local/bin', 'etc/fw-alarm', 'etc/fw-alarm-trial', 'etc/systemd/system', 'srv/fw-alarm/app',
    'srv/fw-alarm/data', 'var/lib', 'var/log/nginx', 'root', 'units']) {
    mkdirSync(join(W, d), { recursive: true });
  }
  put(join(W, 'usr/local/bin'), 'fw-alarm', FW);
  writeFileSync(join(W, 'etc/systemd/system/fw-alarm.service'), '[Unit]\n');
  writeFileSync(join(W, 'srv/fw-alarm/app/config.php'), "<?php\nreturn ['bark_key_status' => 'statuskey00001'];\n");
  writeFileSync(join(W, 'srv/fw-alarm/data/alarm_keys.json.php'), '<?php exit; ?>\n{"version": 14}\n');
  writeFileSync(join(W, 'var/log/nginx/fw-alarm.access.log'), '');
  const all = {
    nginx: 'active enabled', 'php8.3-fpm': 'active enabled', 'fw-alarm': 'inactive disabled',
    'fw-alarm-ballast': 'inactive disabled', 'fw-alarm-cron.timer': 'inactive disabled', 'fw-alarm-cron': 'inactive static',
    ...units,
  };
  for (const [u, s] of Object.entries(all)) writeFileSync(join(W, 'units', u), `${s}\n`);
  for (const [rel, text] of Object.entries(files)) writeFileSync(join(W, rel), text);
  const vm = {
    W, P,
    calls: () => (existsSync(join(W, 'calls.log')) ? readFileSync(join(W, 'calls.log'), 'utf8').split('\n').filter(Boolean) : []),
    unit: (u) => readFileSync(join(W, 'units', u), 'utf8').trim(),
    has: (rel) => existsSync(join(W, rel)),
    read: (rel) => readFileSync(join(W, rel), 'utf8'),
  };
  return vm;
}

// Kopie des Skripts, deren Pfad-Zeilen in die VM zeigen. Jede Zeile muss im
// Original mit dem Wert stehen, den der Test erwartet (sonst ginge eine
// Änderung am echten Pfad durch).
function mapScript(vm, name, vars) {
  const src = readFileSync(join(repo, 'server/go', name), 'utf8');
  let mapped = src;
  for (const [v, [orig, val]] of Object.entries(vars)) {
    const re = new RegExp(`^${v}=.*$`, 'm');
    assert.equal((src.match(new RegExp(`^${v}=`, 'gm')) || []).length, 1, `${name}: ${v}= genau einmal`);
    assert.equal(src.match(re)[0], `${v}=${orig}`, `${name}: ${v}`);
    mapped = mapped.replace(re, `${v}=${val}`);
  }
  const script = join(vm.W, name);
  writeFileSync(script, mapped);
  return script;
}

function cutoverVars(vm, fast = true) {
  const p = (rel) => `${vm.P}/${rel}`;
  return {
    bin: ['/usr/local/bin/fw-alarm', p('usr/local/bin/fw-alarm')],
    conf: ['/etc/fw-alarm/config.toml', p('etc/fw-alarm/config.toml')],
    state_dir: ['/var/lib/fw-alarm', p('var/lib/fw-alarm')],
    work: ['/var/lib/fw-alarm-cutover', p('var/lib/fw-alarm-cutover')],
    php_root: ['/srv/fw-alarm', p('srv/fw-alarm')],
    ballast_flag: ['/etc/fw-alarm/ballast', p('etc/fw-alarm/ballast')],
    switch_marker: ['/etc/fw-alarm/switched-at', p('etc/fw-alarm/switched-at')],
    unit_file: ['/etc/systemd/system/fw-alarm.service', p('etc/systemd/system/fw-alarm.service')],
    trial_conf: ['/etc/fw-alarm-trial/config.toml', p('etc/fw-alarm-trial/config.toml')],
    trial_dir: ['/var/lib/fw-alarm-trial', p('var/lib/fw-alarm-trial')],
    root_home: ['/root', p('root')],
    health_tries: ['30', fast ? '3' : '30'],
    port_tries: ['10', fast ? '2' : '10'],
    cron_wait_tries: ['160', fast ? '5' : '160'],
  };
}

function runBash(vm, script, args, env) {
  const r = spawnSync('bash', [posix(script), ...args], {
    encoding: 'utf8',
    env: {
      ...process.env,
      PATH: bin + delimiter + process.env.PATH,
      HOME: vm.P,
      FAKE_VM: vm.P,
      FAKE_BIN: posix(bin),
      FAKE_WORK: `${vm.P}/var/lib/fw-alarm-cutover`,
      FAKE_ACCESS_LOG: `${vm.P}/var/log/nginx/fw-alarm.access.log`,
      FAKE_FAIL: '',
      FAKE_JOURNAL: journal(GOOD_LINE),
      FAKE_GUARD: '',
      FAKE_SCRUB_LEFT: '',
      FAKE_PORT_STUCK: '',
      FAKE_BOX_AFTER: '',
      FAKE_WATCHER_AFTER: '',
      FAKE_CODE: '',
      FAKE_SIG: '',
      ...env,
    },
  });
  const out = r.stdout + r.stderr;
  return { code: r.status, out, lines: out.split('\n').filter(Boolean), calls: vm.calls() };
}

function cutover(vm, args, env = {}) {
  return runBash(vm, mapScript(vm, 'cutover.sh', cutoverVars(vm)), args, env);
}

// Index des ersten Aufrufs, der zu re passt (-1: keiner).
const at = (calls, re) => calls.findIndex((c) => re.test(c));
const changing = /^root systemctl (disable|enable|mask|unmask|start|stop|restart)\b/;

// --- switch --------------------------------------------------------------------

test('switch: Nginx und PHP-FPM zuerst abschalten UND maskieren, dann die Schritte in Reihenfolge', () => {
  const vm = makeVm();
  const r = cutover(vm, ['switch']);
  assert.equal(r.code, 0, r.out);
  const c = r.calls;
  const disable = at(c, /^root systemctl disable --now nginx php8\.3-fpm$/);
  const mask = at(c, /^root systemctl mask nginx php8\.3-fpm$/);
  assert.ok(disable >= 0 && mask === disable + 1, c.join('\n'));
  // Vor dem Abschalten nur Abfragen: kein php, kein fw-alarm, kein install, keine Änderung.
  for (const call of c.slice(0, disable)) {
    assert.match(call, /^root systemctl is-(active|enabled) /, `vor dem Abschalten: ${call}`);
  }
  const order = [
    /^root systemctl mask nginx php8\.3-fpm$/,
    /^fwalarm php export /,
    /^fwalarm fw-alarm import-php --preflight /,
    /^root tar -czf .*fw-alarm-php-sicherung\/fw-alarm-\d{8}T\d{6}Z\.tgz\.part -C \S+srv\/fw-alarm data app\/config\.php$/,
    /^fwalarm fw-alarm import-php --data /,
    /^fwalarm fw-alarm check-config --config /,
    /^fwalarm fw-alarm check-state --config /,
    /^root systemctl enable --now fw-alarm$/,
    /^fwalarm fw-alarm health --config /,
  ];
  const idx = order.map((re) => at(c, re));
  for (let i = 0; i < order.length; i++) assert.ok(idx[i] >= 0, `fehlt: ${order[i]}\n${c.join('\n')}`);
  for (let i = 1; i < order.length; i++) assert.ok(idx[i - 1] < idx[i], `Reihenfolge: ${order[i - 1]} vor ${order[i]}\n${c.join('\n')}`);
  assert.equal(vm.unit('nginx'), 'inactive masked');
  assert.equal(vm.unit('php8.3-fpm'), 'inactive masked');
  assert.equal(vm.unit('fw-alarm'), 'active enabled');
  // config.toml an ihrem Platz, mit Probe-Sperre; Besitzer root:fwalarm.
  const conf = vm.read('etc/fw-alarm/config.toml');
  assert.match(conf, /^send_guard_keys = \["statuskey00001"\]$/m);
  assert.match(conf, /^send_guard_until = "2026-12-01 21:35"$/m);
  assert.ok(at(c, /^root chown root:fwalarm \S+etc\/fw-alarm\/\.config\.toml\.cutover-\d+$/) >= 0, c.join('\n'));
  assert.ok(vm.has('var/lib/fw-alarm/state.json'));
  assert.match(vm.read('etc/fw-alarm/switched-at'), /^\d+\n$/);
  // Letzte Sicherung der alten Daten: lag vor der Übernahme da.
  assert.match(vm.read('sicherung-bei-import'), /^fw-alarm-\d{8}T\d{6}Z\.tgz$/m);
  const backups = readdirSync(join(vm.W, 'root/fw-alarm-php-sicherung'));
  assert.deepEqual(backups.filter((f) => !/^fw-alarm-\d{8}T\d{6}Z\.tgz$/.test(f)), []);
  assert.equal(backups.length, 1);
  // Kein Ballast ohne /etc/fw-alarm/ballast.
  assert.equal(at(c, /fw-alarm-ballast/), -1);
  assert.match(r.out, /Halt der Brücke .*aufheben/);
  assert.match(r.out, /Offline-Schwelle: 900 s/);
});

test('switch: die Übernahme immer mit --send-guard-minutes 90, nie mit --scrub-keys; --force wird weitergereicht', () => {
  for (const force of [false, true]) {
    const vm = makeVm();
    if (force) {
      writeFileSync(join(vm.W, 'etc/fw-alarm/config.toml'), 'alt = 1\n');
      mkdirSync(join(vm.W, 'var/lib/fw-alarm'));
      writeFileSync(join(vm.W, 'var/lib/fw-alarm/state.json'), '{}\n');
    }
    const r = cutover(vm, force ? ['switch', '--force'] : ['switch']);
    assert.equal(r.code, 0, r.out);
    const imports = r.calls.filter((c) => /fw-alarm import-php /.test(c) && !/--preflight/.test(c));
    assert.equal(imports.length, 1, r.calls.join('\n'));
    assert.match(imports[0], / --send-guard-minutes 90( |$)/);
    assert.match(imports[0], new RegExp(` --out-state ${vm.P}/var/lib/fw-alarm `));
    assert.doesNotMatch(imports[0], /--scrub-keys/);
    assert.equal(/ --force( |$)/.test(imports[0]), force);
    assert.doesNotMatch(r.calls.join('\n'), /--scrub-keys/);
    if (force) {
      // Die alte config.toml bleibt als Kopie daneben.
      const kept = readdirSync(join(vm.W, 'etc/fw-alarm')).filter((f) => f.startsWith('config.toml.vor-umschalten-'));
      assert.equal(kept.length, 1);
      assert.equal(vm.read(`etc/fw-alarm/${kept[0]}`), 'alt = 1\n');
    }
  }
});

test('switch: die JSON-Ausgabe von config.php ist in jedem Ausgang gelöscht – vor dem Start von fw-alarm', () => {
  const vm = makeVm();
  const r = cutover(vm, ['switch']);
  assert.equal(r.code, 0, r.out);
  // Bei der Übernahme lag sie da …
  assert.ok(vm.has('json-bei-import'));
  // … beim Start von fw-alarm nicht mehr.
  assert.ok(r.calls.includes('work-weg'), r.calls.join('\n'));
  assert.equal(vm.has('var/lib/fw-alarm-cutover'), false);
});

const FAILURES = [
  ['disable-nginx', {}],
  ['mask-php8.3-fpm', {}],
  ['php-export', {}],
  ['bark-status', {}],
  ['preflight', {}],
  ['tar', {}],
  ['import', {}],
  ['check-config', {}],
  ['check-state', {}],
  ['', { FAKE_JOURNAL: journal('WEB_FAIL (1) Datenordner nicht beschreibbar') }],
  ['', { FAKE_JOURNAL: journal('WEB_OK | OK | STATE_WRITE_FAILED (watchdog_state.json nicht speicherbar)') }],
  ['', { FAKE_JOURNAL: journal(GOOD_LINE, 7200) }],
  ['', { FAKE_JOURNAL: '' }],
];

test('switch: scheitert ein Schritt vor dem Start, laufen Nginx und PHP-FPM wieder – fw-alarm startet nie', () => {
  for (const [fail, env] of FAILURES) {
    const vm = makeVm();
    const r = cutover(vm, ['switch'], { FAKE_FAIL: fail, ...env });
    const what = `${fail} ${JSON.stringify(env)}\n${r.out}`;
    assert.equal(r.code, 1, what);
    assert.equal(vm.unit('nginx'), 'active enabled', what);
    assert.equal(vm.unit('php8.3-fpm'), 'active enabled', what);
    assert.ok(at(r.calls, /^root systemctl unmask nginx php8\.3-fpm$/) >= 0, what);
    assert.ok(at(r.calls, /^root systemctl enable --now php8\.3-fpm nginx$/) >= 0, what);
    assert.equal(at(r.calls, /systemctl enable .*\bfw-alarm(-ballast)?$/), -1, what);
    assert.equal(at(r.calls, /fw-alarm health/), -1, what);
    assert.equal(vm.unit('fw-alarm'), 'inactive disabled', what);
    assert.equal(vm.has('etc/fw-alarm/switched-at'), false, what);
    // Der Wächter-Timer bleibt aus – sein erster Lauf käme vor der Box.
    assert.equal(at(r.calls, /systemctl enable .*fw-alarm-cron/), -1, what);
    assert.match(r.out, /PHP-Fassung läuft wieder/, what);
    assert.match(r.out, /sudo systemctl enable --now fw-alarm-cron\.timer/, what);
    assert.equal(vm.has('var/lib/fw-alarm-cutover'), false, `JSON-Ordner liegt noch da: ${what}`);
  }
});

// Strg+C während des Abschaltens, dann noch einmal während der
// Wiederherstellung: Die zweite wird überhört, PHP läuft danach wieder.
test('switch: Strg+C vor dem Start – PHP wieder an, ein zweites Strg+C bricht das nicht ab', () => {
  for (const sig of ['disable-nginx', 'disable-nginx unmask-nginx', 'disable-nginx enable-php8.3-fpm']) {
    const vm = makeVm();
    const r = cutover(vm, ['switch'], { FAKE_SIG: sig });
    const what = `${sig}\n${r.out}`;
    assert.equal(r.code, 1, what);
    assert.match(r.out, /ABBRUCH: abgebrochen \(Signal\)/, what);
    assert.equal(vm.unit('nginx'), 'active enabled', what);
    assert.equal(vm.unit('php8.3-fpm'), 'active enabled', what);
    assert.match(r.out, /PHP-Fassung läuft wieder/, what);
    assert.equal(at(r.calls, /systemctl enable .*\bfw-alarm$/), -1, what);
    assert.equal(vm.has('var/lib/fw-alarm-cutover'), false, what);
  }
});

// Strg+C beim Einschalten von fw-alarm: kein Rückweg von selbst, aber ein
// lautes ACHTUNG mit dem WIRKLICHEN Stand (systemctl, nicht geraten) und dem
// Weg zurück (rollback.sh) – mitten im Einschalten ebenso wie danach.
test('switch: Strg+C beim Einschalten von fw-alarm – ACHTUNG mit dem wirklichen Stand und rollback.sh (Rückgabe 3)', () => {
  for (const [sig, fw] of [['enable-fw-alarm', 'disabled, inactive'], ['enable-fw-alarm+', 'enabled, active']]) {
    const vm = makeVm();
    const r = cutover(vm, ['switch'], { FAKE_SIG: sig });
    const what = `${sig}\n${r.out}`;
    assert.equal(r.code, 3, what);
    assert.match(r.out, /ACHTUNG: .*abgebrochen/, what);
    assert.match(r.out, new RegExp(`^ *fw-alarm: +${fw}$`, 'm'), what);
    assert.match(r.out, /^ *nginx: +masked, inactive$/m, what);
    assert.match(r.out, /^ *php8\.3-fpm: +masked, inactive$/m, what);
    assert.doesNotMatch(r.out, /läuft vielleicht/, what);
    assert.match(r.out, /fw-alarm health/, what);
    assert.match(r.out, /rollback\.sh/, what);
    assert.equal(vm.unit('nginx'), 'inactive masked', what);
    assert.equal(vm.has('etc/fw-alarm/switched-at'), true, what);
  }
});

// Strg+C beim Einschalten des Ballasts: Der kommt VOR fw-alarm, es gibt
// also noch den Rückweg von selbst – PHP läuft wieder, der Ballast ist
// wieder aus, fw-alarm wurde nie eingeschaltet.
test('switch: Strg+C beim Ballast – PHP wieder an, Ballast wieder aus (Rückgabe 1)', () => {
  for (const sig of ['enable-fw-alarm-ballast', 'enable-fw-alarm-ballast+']) {
    const vm = makeVm({ files: { 'etc/fw-alarm/ballast': '' } });
    const r = cutover(vm, ['switch'], { FAKE_SIG: sig });
    const what = `${sig}\n${r.out}`;
    assert.equal(r.code, 1, what);
    assert.match(r.out, /ABBRUCH: abgebrochen \(Signal\)/, what);
    assert.equal(vm.unit('nginx'), 'active enabled', what);
    assert.equal(vm.unit('php8.3-fpm'), 'active enabled', what);
    assert.equal(vm.unit('fw-alarm-ballast'), 'inactive disabled', what);
    assert.equal(vm.unit('fw-alarm'), 'inactive disabled', what);
    assert.equal(at(r.calls, /systemctl enable .*\bfw-alarm$/), -1, what);
    assert.equal(vm.has('etc/fw-alarm/switched-at'), false, what);
  }
});

test('switch: lässt sich PHP nicht wieder starten, sagt es laut ACHTUNG (Rückgabe 3)', () => {
  const vm = makeVm();
  const r = cutover(vm, ['switch'], { FAKE_FAIL: 'import start-nginx' });
  assert.equal(r.code, 3, r.out);
  assert.match(r.out, /ACHTUNG: .*WEDER die PHP- NOCH die Go-Fassung/);
  assert.equal(vm.has('var/lib/fw-alarm-cutover'), false);
});

test('switch: Voraussetzungen fehlen – abgebrochen, bevor sich etwas ändert', () => {
  const cases = [
    [{ units: { 'fw-alarm-cron.timer': 'active enabled' } }, /stop-timer/],
    [{ units: { 'fw-alarm-cron.timer': 'inactive enabled' } }, /stop-timer/],
    [{ units: { 'fw-alarm': 'active enabled' } }, /läuft schon/],
    [{ files: { 'etc/fw-alarm/config.toml': 'x = 1\n' } }, /--force/],
  ];
  for (const [opts, why] of cases) {
    const vm = makeVm(opts);
    const r = cutover(vm, ['switch']);
    assert.equal(r.code, 1, r.out);
    assert.match(r.out, why);
    assert.match(r.out, /Nichts geändert/);
    assert.deepEqual(r.calls.filter((c) => changing.test(c) || /php|fw-alarm import|install/.test(c)), [], r.calls.join('\n'));
    assert.equal(vm.unit('nginx'), 'active enabled');
  }
  // läuft gerade ein Lauf des PHP-Wächters
  const vm = makeVm();
  writeFileSync(join(vm.W, 'cron-runs'), '9\n');
  const r = cutover(vm, ['switch']);
  assert.equal(r.code, 1, r.out);
  assert.deepEqual(r.calls.filter((c) => changing.test(c)), []);
});

test('switch: gesund erst mit Probe-Sperre; sonst ACHTUNG und rollback.sh, PHP bleibt aus', () => {
  for (const env of [{ FAKE_FAIL: 'health' }, { FAKE_GUARD: 'aus' }, { FAKE_FAIL: 'start-fw-alarm' }]) {
    const vm = makeVm();
    const r = cutover(vm, ['switch'], env);
    assert.equal(r.code, 3, `${JSON.stringify(env)}\n${r.out}`);
    assert.match(r.out, /ACHTUNG/);
    assert.match(r.out, /rollback\.sh/);
    assert.equal(vm.unit('nginx'), 'inactive masked');
    assert.equal(at(r.calls, /systemctl unmask/), -1);
    assert.equal(vm.has('var/lib/fw-alarm-cutover'), false);
    if (env.FAKE_GUARD) assert.match(r.out, /OHNE Probe-Sperre/);
  }
});

test('switch: Ballast nur, wenn /etc/fw-alarm/ballast existiert – vor fw-alarm', () => {
  const vm = makeVm({ files: { 'etc/fw-alarm/ballast': '' } });
  const r = cutover(vm, ['switch']);
  assert.equal(r.code, 0, r.out);
  const b = at(r.calls, /^root systemctl enable --now fw-alarm-ballast$/);
  const f = at(r.calls, /^root systemctl enable --now fw-alarm$/);
  assert.ok(b >= 0 && b < f, r.calls.join('\n'));
  // Scheitert der Ballast, ist das nur eine Warnung.
  const vm2 = makeVm({ files: { 'etc/fw-alarm/ballast': '' } });
  const r2 = cutover(vm2, ['switch'], { FAKE_FAIL: 'start-fw-alarm-ballast' });
  assert.equal(r2.code, 0, r2.out);
  assert.match(r2.out, /WARNUNG: fw-alarm-ballast/);
  assert.equal(vm2.unit('fw-alarm'), 'active enabled');
});

test('switch: lauscht nach dem Anhalten noch jemand auf 8080, startet fw-alarm nicht', () => {
  const vm = makeVm();
  const r = cutover(vm, ['switch'], { FAKE_PORT_STUCK: '1' });
  assert.equal(r.code, 1, r.out);
  assert.match(r.out, /auf Port 8080 lauscht noch/);
  assert.equal(at(r.calls, /fw-alarm import-php/), -1);
  assert.equal(vm.unit('nginx'), 'active enabled');
});

// --- stage -----------------------------------------------------------------------

test('stage: --scrub-keys, kein systemctl, die Konfiguration der Probe mit dem geschlossenen Port', () => {
  const vm = makeVm();
  const dir = `${vm.P}/var/lib/fw-alarm-trial`;
  const r = cutover(vm, ['stage', dir]);
  assert.equal(r.code, 0, r.out);
  assert.deepEqual(r.calls.filter((c) => / systemctl /.test(` ${c}`)), []);
  const imports = r.calls.filter((c) => /fw-alarm import-php /.test(c));
  assert.equal(imports.length, 1, r.calls.join('\n'));
  assert.match(imports[0], /^fwalarm fw-alarm import-php /);
  assert.match(imports[0], / --scrub-keys( |$)/);
  assert.match(imports[0], new RegExp(` --out-state ${dir} `));
  assert.doesNotMatch(imports[0], /--send-guard-minutes|--force|--preflight/);
  const conf = vm.read('etc/fw-alarm-trial/config.toml');
  assert.match(conf, /^bark_host = "http:\/\/127\.0\.0\.1:9"$/m);
  assert.equal(conf.match(/^\s*bark_host\s*=/gm).length, 1);
  assert.match(conf, /^listen = "127\.0\.0\.1:8082"$/m);
  assert.equal(conf.match(/^listen\s*=/gm).length, 1);
  assert.match(conf, /^# listen = "0\.0\.0\.0:80"$/m); // Kommentare bleiben
  assert.match(conf, /^control_socket = "\/run\/fw-alarm-trial\/control\.sock"$/m);
  assert.match(conf, new RegExp(`^state_dir = "${dir}"$`, 'm'));
  // check-config prüft die Probe mit der Vorgabe des geschlossenen Ports –
  // das Programm liest bark_host selbst (Prüfung B-04), nicht nur die Zeile.
  assert.ok(at(r.calls, /^fwalarm fw-alarm \(bark_host=http:\/\/127\.0\.0\.1:9\) check-config --config \S+etc\/fw-alarm-trial\/config\.toml$/) >= 0,
    r.calls.join('\n'));
  assert.equal(r.lines.at(-1), 'bark_host = "http://127.0.0.1:9" – geschlossener Port: die Probe kann nichts an Bark senden.');
  assert.equal(vm.has('var/lib/fw-alarm-cutover'), false);
  // Der Betrieb bleibt unberührt.
  assert.equal(vm.has('etc/fw-alarm/config.toml'), false);
  assert.equal(vm.has('var/lib/fw-alarm'), false);
  assert.equal(vm.unit('nginx'), 'active enabled');
});

test('stage: verbleibt ein echter Key, gibt es keine Konfiguration der Probe', () => {
  const vm = makeVm();
  const r = cutover(vm, ['stage', `${vm.P}/var/lib/fw-alarm-trial`], { FAKE_SCRUB_LEFT: '1' });
  assert.equal(r.code, 1, r.out);
  assert.equal(vm.has('etc/fw-alarm-trial/config.toml'), false);
  assert.equal(vm.has('var/lib/fw-alarm-cutover'), false);
});

test('stage: nur genau /var/lib/fw-alarm-trial – alles andere verweigert, bevor ein Ordner angelegt oder umgestellt wird', () => {
  const vm = makeVm();
  const trial = `${vm.P}/var/lib/fw-alarm-trial`;
  for (const dir of ['fw-alarm-trial', '/tmp/fw-alarm-trial', '/var/tmp/x', `${vm.P}/var/lib/fw-alarm`,
    `${vm.P}/var/lib/fw-alarm/probe`, `${vm.P}/srv/fw-alarm/data`, `${vm.P}/var/lib`, `${vm.P}/var/lib/../lib/x`, '/',
    // install -d stellte einen vorhandenen Ordner auf fwalarm 0700 um.
    '/etc/fw-alarm', '/etc', '/etc/fw-alarm-trial', '/usr', '/home', '/run',
    `${vm.P}/etc/fw-alarm`, `${vm.P}/etc`, `${vm.P}/etc/fw-alarm-trial`,
    `${trial}2`, `${trial}/probe`, `${trial}/`, '/var/lib/fw-alarm-trial-x']) {
    const r = cutover(vm, ['stage', dir]);
    assert.equal(r.code, 2, `${dir}\n${r.out}`);
  }
  assert.equal(at(vm.calls(), /import-php|php export|^root install /), -1, vm.calls().join('\n'));
});

test('stage: ist /var/lib/fw-alarm-trial ein Verweis, verweigert es', (t) => {
  const vm = makeVm();
  mkdirSync(join(vm.W, 'woanders'));
  try {
    symlinkSync(join(vm.W, 'woanders'), join(vm.W, 'var/lib/fw-alarm-trial'), 'junction');
  } catch (e) {
    t.skip(`kein Verweis anlegbar: ${e.code}`);
    return;
  }
  const seen = spawnSync('bash', ['-c', '[ -L "$1" ]', '_', `${vm.P}/var/lib/fw-alarm-trial`]);
  if (seen.status !== 0) {
    t.skip('bash sieht den Verweis hier nicht als Verweis (Windows-Junction)');
    return;
  }
  const r = cutover(vm, ['stage', `${vm.P}/var/lib/fw-alarm-trial`]);
  assert.equal(r.code, 2, r.out);
  assert.match(r.out, /Verweis/);
  assert.equal(at(r.calls, /import-php|php export|^root install /), -1, r.calls.join('\n'));
});

test('stage: ohne /etc/fw-alarm-trial (setup.sh --trial) bricht es ab', () => {
  const vm = makeVm();
  rmSync(join(vm.W, 'etc/fw-alarm-trial'), { recursive: true });
  const r = cutover(vm, ['stage', `${vm.P}/var/lib/fw-alarm-trial`]);
  assert.equal(r.code, 1, r.out);
  assert.match(r.out, /setup\.sh --trial/);
  assert.equal(at(r.calls, /import-php/), -1);
});

// --- preflight, stop-timer ----------------------------------------------------------

test('preflight: liest nur, nennt die Offline-Schwelle, JSON danach gelöscht', () => {
  const vm = makeVm();
  const r = cutover(vm, ['preflight']);
  assert.equal(r.code, 0, r.out);
  assert.match(r.out, /Letzte Zeile des PHP-Wächters: WEB_OK \| OK \| WATCHER_OK/);
  assert.match(r.out, /Ergebnis: Umschalten möglich\./);
  assert.ok(r.lines.some((l) => l.startsWith('Offline-Schwelle: 900 s')));
  assert.deepEqual(r.calls.filter((c) => / systemctl /.test(` ${c}`)), []);
  assert.ok(at(r.calls, /^fwalarm php status-check /) >= 0);
  assert.ok(at(r.calls, /^fwalarm fw-alarm import-php --preflight --data \S+srv\/fw-alarm\/data --config-json \S+fw-alarm-cutover\/config\.json$/) >= 0, r.calls.join('\n'));
  assert.equal(vm.has('var/lib/fw-alarm-cutover'), false);
  assert.equal(vm.has('var/lib/fw-alarm'), false);
});

test('preflight: Wächter-Zeile, Status-Key oder Vorab-Prüfung der Übernahme dagegen → Rückgabe 1', () => {
  const cases = [
    [{ FAKE_JOURNAL: journal('WEB_FAIL (2) Datenordner') }, /beginnt nicht mit WEB_OK/],
    [{ FAKE_JOURNAL: journal('WEB_OK | OK | STATE_WRITE_FAILED (x)') }, /STATE_WRITE_FAILED/],
    [{ FAKE_JOURNAL: journal(GOOD_LINE, 3700) }, /vor 61 min/],
    [{ FAKE_JOURNAL: '' }, /keine Ausgabe des PHP-Wächters/],
    [{ FAKE_FAIL: 'bark-status' }, /bark_key_status/],
    [{ FAKE_FAIL: 'preflight' }, /VERBIETET: Demo-Modus/],
    [{ FAKE_FAIL: 'php-export' }, /nicht als JSON/],
  ];
  for (const [env, why] of cases) {
    const vm = makeVm();
    const r = cutover(vm, ['preflight'], env);
    assert.equal(r.code, 1, `${JSON.stringify(env)}\n${r.out}`);
    assert.match(r.out, why);
    assert.match(r.out, /heute NICHT umschalten/);
    assert.equal(vm.has('var/lib/fw-alarm-cutover'), false);
  }
});

test('stop-timer: schaltet den Timer ab und wartet einen laufenden Lauf ab', () => {
  const vm = makeVm({ units: { 'fw-alarm-cron.timer': 'active enabled' } });
  writeFileSync(join(vm.W, 'cron-runs'), '3\n');
  const r = cutover(vm, ['stop-timer']);
  assert.equal(r.code, 0, r.out);
  assert.equal(r.calls.filter((c) => changing.test(c)).join('\n'), 'root systemctl disable --now fw-alarm-cron.timer');
  assert.equal(r.calls.filter((c) => /is-active fw-alarm-cron\.service$/.test(c)).length, 4);
  assert.equal(vm.unit('fw-alarm-cron.timer'), 'inactive disabled');
  // Endet der Lauf nicht: Rückgabe 1.
  const vm2 = makeVm({ units: { 'fw-alarm-cron.timer': 'active enabled' } });
  writeFileSync(join(vm2.W, 'cron-runs'), '99\n');
  assert.equal(cutover(vm2, ['stop-timer']).code, 1);
});

test('cutover.sh: falsche Aufrufe → 2', () => {
  const vm = makeVm();
  for (const args of [[], ['bogus'], ['switch', '--bogus'], ['stage'], ['preflight', 'x'], ['switch', '--force', 'x']]) {
    assert.equal(cutover(vm, args).code, 2, args.join(' '));
  }
  assert.deepEqual(vm.calls(), []);
});

// --- rollback ------------------------------------------------------------------------

function rollbackVm({ marker = now() - 600, units = {} } = {}) {
  const vm = makeVm({
    units: {
      nginx: 'inactive masked', 'php8.3-fpm': 'inactive masked', 'fw-alarm': 'active enabled',
      'fw-alarm-ballast': 'active enabled', ...units,
    },
  });
  if (marker !== null) writeFileSync(join(vm.W, 'etc/fw-alarm/switched-at'), `${marker}\n`);
  // Alte Zeilen von vor dem Umschalten zählen nicht.
  writeFileSync(join(vm.W, 'var/log/nginx/fw-alarm.access.log'), [
    '2026-12-01T18:00:00+01:00 "POST /api/status.php" 200 2 rt=0.010 bridge=1 "ESP32HTTPClient"',
    '2026-12-01T18:00:05+01:00 "POST /api/alive.php" 200 40 rt=0.010 bridge=- "curl/8.5.0"',
    '',
  ].join('\n'));
  return vm;
}

function rollback(vm, args = [], env = {}) {
  const p = (rel) => `${vm.P}/${rel}`;
  const script = mapScript(vm, 'rollback.sh', {
    bin: ['/usr/local/bin/fw-alarm', p('usr/local/bin/fw-alarm')],
    conf: ['/etc/fw-alarm/config.toml', p('etc/fw-alarm/config.toml')],
    access_log: ['/var/log/nginx/fw-alarm.access.log', p('var/log/nginx/fw-alarm.access.log')],
    switch_marker: ['/etc/fw-alarm/switched-at', p('etc/fw-alarm/switched-at')],
    root_home: ['/root', p('root')],
    wait_tries: ['60', '6'],
    wait_step: ['5', '5'],
    port_tries: ['30', '3'],
  });
  return runBash(vm, script, args, env);
}

test('rollback: Liste aufheben, Go aus, PHP frei und an – den Timer erst nach Box UND Außen-Wächter', () => {
  const vm = rollbackVm();
  const r = rollback(vm, [], { FAKE_BOX_AFTER: '2', FAKE_WATCHER_AFTER: '4' });
  assert.equal(r.code, 0, r.out);
  const c = r.calls;
  const order = [
    /^fwalarm fw-alarm check-state --list --config /,
    /^root systemctl disable --now fw-alarm$/,
    /^root systemctl disable --now fw-alarm-ballast$/,
    /^root systemctl unmask nginx php8\.3-fpm$/,
    /^root systemctl enable --now php8\.3-fpm nginx$/,
    /^root systemctl enable --now fw-alarm-cron\.timer$/,
  ];
  const idx = order.map((re) => at(c, re));
  for (let i = 0; i < order.length; i++) assert.ok(idx[i] >= 0, `fehlt: ${order[i]}\n${c.join('\n')}`);
  for (let i = 1; i < order.length; i++) assert.ok(idx[i - 1] < idx[i], `Reihenfolge: ${order[i]}\n${c.join('\n')}`);
  // Der Timer kam erst nach dem vierten Warten (da stand der Außen-Wächter im Protokoll).
  assert.equal(vm.read('sleeps').trim(), '4');
  assert.equal(vm.unit('fw-alarm'), 'inactive disabled');
  assert.equal(vm.unit('fw-alarm-ballast'), 'inactive disabled');
  assert.equal(vm.unit('nginx'), 'active enabled');
  assert.equal(vm.unit('php8.3-fpm'), 'active enabled');
  assert.equal(vm.unit('fw-alarm-cron.timer'), 'active enabled');
  // Die Liste liegt im Home-Ordner von root.
  const lists = readdirSync(join(vm.W, 'root')).filter((f) => /^fw-rueckweg-liste-\d{8}-\d{6}\.txt$/.test(f));
  assert.equal(lists.length, 1);
  assert.match(vm.read(`root/${lists[0]}`), /Carla Muster\tcarlak\.\.\.\tstumm/);
  assert.match(r.out, /mit der aufgehobenen Liste vergleichen/);
});

test('rollback: fehlt Box oder Außen-Wächter, bleibt der Timer aus – mit Ansage, was fehlt', () => {
  const cases = [
    [{ FAKE_BOX_AFTER: '1' }, /Es fehlt der Aufruf des Außen-Wächters/, /Es fehlt der Status-Push/],
    [{ FAKE_WATCHER_AFTER: '1' }, /Es fehlt der Status-Push der Box/, /Es fehlt der Aufruf/],
    [{}, /Es fehlt der Status-Push der Box[\s\S]*Es fehlt der Aufruf des Außen-Wächters/, null],
    // Nur angenommene Aufrufe zählen (503 = die Brücke ist noch im Halt).
    [{ FAKE_BOX_AFTER: '1', FAKE_WATCHER_AFTER: '2', FAKE_CODE: '503' }, /Es fehlt der Status-Push der Box/, null],
  ];
  for (const [env, says, not] of cases) {
    const vm = rollbackVm();
    const r = rollback(vm, [], env);
    assert.equal(r.code, 4, `${JSON.stringify(env)}\n${r.out}`);
    assert.equal(at(r.calls, /fw-alarm-cron\.timer/), -1, r.calls.join('\n'));
    assert.equal(vm.unit('fw-alarm-cron.timer'), 'inactive disabled');
    assert.match(r.out, says);
    if (not) assert.doesNotMatch(r.out, not);
    assert.match(r.out, /sudo systemctl enable --now fw-alarm-cron\.timer/);
    assert.equal(vm.unit('nginx'), 'active enabled');
    // Höchstens 5 min (60 × 5 s; im Test 6 Runden).
    assert.equal(vm.read('sleeps').trim(), '6');
  }
});

test('rollback: hält fw-alarm nicht an, wird es wieder eingeschaltet – nach einem Neustart genau ein Server', () => {
  const vm = rollbackVm();
  const r = rollback(vm, [], { FAKE_FAIL: 'stop-fw-alarm' });
  assert.equal(r.code, 1, r.out);
  assert.equal(vm.unit('fw-alarm'), 'active enabled');
  assert.ok(at(r.calls, /^root systemctl enable fw-alarm$/) > at(r.calls, /^root systemctl disable --now fw-alarm$/), r.calls.join('\n'));
  assert.match(r.out, /wieder eingeschaltet/);
  assert.equal(at(r.calls, /systemctl (unmask|enable --now)/), -1);
  assert.equal(vm.unit('nginx'), 'inactive masked');
});

// Strg+C zwischen dem Anhalten von Go und dem Start von PHP: überhört –
// sonst liefe danach keine Fassung.
test('rollback: Strg+C zwischen Go aus und PHP an wird überhört – PHP läuft danach', () => {
  for (const sig of ['disable-fw-alarm', 'disable-fw-alarm unmask-nginx', 'enable-php8.3-fpm']) {
    const vm = rollbackVm();
    const r = rollback(vm, [], { FAKE_SIG: sig, FAKE_BOX_AFTER: '1', FAKE_WATCHER_AFTER: '1' });
    const what = `${sig}\n${r.out}`;
    assert.equal(r.code, 0, what);
    assert.equal(vm.unit('fw-alarm'), 'inactive disabled', what);
    assert.equal(vm.unit('nginx'), 'active enabled', what);
    assert.equal(vm.unit('php8.3-fpm'), 'active enabled', what);
  }
});

test('rollback: lauscht noch jemand auf 8080, startet Nginx nicht (ACHTUNG, 3)', () => {
  const vm = rollbackVm();
  const r = rollback(vm, [], { FAKE_PORT_STUCK: '1' });
  assert.equal(r.code, 3, r.out);
  assert.match(r.out, /ACHTUNG/);
  assert.equal(at(r.calls, /systemctl (unmask|enable)/), -1);
  assert.equal(vm.unit('nginx'), 'inactive masked');
});

test('rollback: nur am Abend des Umschaltens – sonst nur mit --force', () => {
  for (const marker of [now() - 13 * 3600, null]) {
    const vm = rollbackVm({ marker });
    const r = rollback(vm);
    assert.equal(r.code, 1, r.out);
    assert.match(r.out, /nichts geändert/);
    assert.deepEqual(r.calls, []);
    assert.equal(vm.unit('fw-alarm'), 'active enabled');
    const f = rollback(vm, ['--force'], { FAKE_BOX_AFTER: '1', FAKE_WATCHER_AFTER: '1' });
    assert.equal(f.code, 0, f.out);
    assert.equal(vm.unit('nginx'), 'active enabled');
  }
  assert.equal(rollback(rollbackVm(), ['--bogus']).code, 2);
});
