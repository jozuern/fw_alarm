// Tests für server/check.sh local: die Prüfungen auf der VM selbst
// (health, Rechte, Stand, Dienste, Port). check.sh läuft als Kopie, deren
// Pfade (Zeilen bin=, conf=, state_dir=, rev_file=) in einen Test-Ordner
// zeigen; id, sudo, systemctl, ss, stat und curl sind Attrappen (curl
// erreicht nichts – die Seitenabrufe scheitern hier, geprüft werden nur die
// Zeilen der System-Prüfungen). Kein root, keine echte VM.
// Aufruf: node --test "tests/server/*.test.mjs"
import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';

const repo = join(import.meta.dirname, '..', '..');
const fwd = (p) => p.replace(/\\/g, '/');
const tmp = mkdtempSync(join(tmpdir(), 'fw-go-check-'));
after(() => rmSync(tmp, { recursive: true, force: true }));

const SHA = 'a'.repeat(40);
const bin = join(tmp, 'bin');
mkdirSync(bin);
const put = (dir, name, text) => { writeFileSync(join(dir, name), text); chmodSync(join(dir, name), 0o755); };
put(bin, 'id', '#!/usr/bin/env bash\necho 0\n');
put(bin, 'sudo', '#!/usr/bin/env bash\nif [ "$1" = -u ]; then shift 2; fi\nexec "$@"\n');
put(bin, 'curl', '#!/usr/bin/env bash\nexit 7\n');
put(bin, 'ss', '#!/usr/bin/env bash\nprintf \'%s\\n\' "$FAKE_SS"\n');
// FAKE_UNITS: "<unit>=<is-active>,<is-enabled> …"; is-enabled "-" = nichts
// auf stdout, Rückgabe 1 (so antworten ältere systemd für eine Unit, die es
// nicht gibt); eine Unit, die nicht in der Liste steht, ist "not-found".
put(bin, 'systemctl', [
  '#!/usr/bin/env bash',
  'what=$1; [ "$2" = --quiet ] && shift; unit=${2%.service}',
  'for e in $FAKE_UNITS; do',
  '  [ "${e%%=*}" = "$unit" ] || continue',
  '  v=${e#*=}; a=${v%,*}; n=${v#*,}',
  '  [ "$what" = is-enabled ] && [ "$n" = - ] && { echo "Failed to get unit file state for $unit: No such file or directory" >&2; exit 1; }',
  '  case "$what" in is-active) echo "$a"; [ "$a" = active ]; exit ;; is-enabled) echo "$n"; [ "$n" = enabled ]; exit ;; esac',
  'done',
  'case "$what" in is-active) echo inactive; exit 3 ;; is-enabled) echo not-found; exit 4 ;; esac',
  'exit 99',
  '',
].join('\n'));
// stat -c FORMAT PFAD: Antwort aus FAKE_STAT_STATE bzw. FAKE_STAT_CONF.
put(bin, 'stat', '#!/usr/bin/env bash\ncase "$3" in *var-lib-fw-alarm) echo "$FAKE_STAT_STATE" ;; *config.toml) echo "$FAKE_STAT_CONF" ;; *) exit 1 ;; esac\n');

const GOOD = {
  FAKE_UNITS: 'fw-alarm=active,enabled nginx=inactive,masked php8.3-fpm=inactive,masked',
  FAKE_SS: 'LISTEN 0 4096 127.0.0.1:8080 0.0.0.0:* users:(("fw-alarm",pid=811,fd=7))',
  FAKE_STAT_STATE: 'fwalarm 700',
  FAKE_STAT_CONF: 'root:fwalarm 640',
  FAKE_VERSION: SHA,
  FAKE_RUNNING: SHA,
  FAKE_REV: SHA,
  FAKE_HEALTH_EXIT: '0',
  FAKE_SEND_GUARD: 'aus',
  FAKE_LISTEN: '127.0.0.1:8080',
};

let seq = 0;
function check(env = {}) {
  seq += 1;
  const root = join(tmp, `vm${seq}`);
  mkdirSync(join(root, 'var-lib-fw-alarm'), { recursive: true });
  const e = { ...GOOD, ...env };
  writeFileSync(join(root, 'config.toml'), e.FAKE_CONF_TEXT ?? `listen = "${e.FAKE_LISTEN}"\n`);
  writeFileSync(join(root, 'deployed-rev'), `${e.FAKE_REV} 2026-12-01T10:00:00+01:00\n`);
  put(root, 'fw-alarm', [
    '#!/usr/bin/env bash',
    'case "$1" in',
    `  version) echo ${e.FAKE_VERSION} ;;`,
    `  health) printf 'running=1\\nversion=${e.FAKE_RUNNING}\\nstate=normal\\nsave_ok=1\\nconfig_ok=1\\nsend_guard=${e.FAKE_SEND_GUARD}\\n'; exit ${e.FAKE_HEALTH_EXIT} ;;`,
    '  *) exit 2 ;;',
    'esac',
    '',
  ].join('\n'));
  const src = readFileSync(join(repo, 'server/check.sh'), 'utf8');
  const mapped = src
    .replace(/^bin=.*$/m, `bin=${fwd(join(root, 'fw-alarm'))}`)
    .replace(/^conf=.*$/m, `conf=${fwd(join(root, 'config.toml'))}`)
    .replace(/^state_dir=.*$/m, `state_dir=${fwd(join(root, 'var-lib-fw-alarm'))}`)
    .replace(/^rev_file=.*$/m, `rev_file=${fwd(join(root, 'deployed-rev'))}`);
  for (const v of ['bin', 'conf', 'state_dir', 'rev_file']) assert.match(src, new RegExp(`^${v}=/`, 'm'));
  const script = join(root, 'check.sh');
  writeFileSync(script, mapped);
  const r = spawnSync('bash', [fwd(script), 'local'], {
    encoding: 'utf8', env: { ...process.env, PATH: bin + delimiter + process.env.PATH, HOME: fwd(root), ...e },
  });
  const out = r.stdout.split('\n').filter(Boolean);
  return { code: r.status, out, err: r.stderr, line: (name) => out.find((l) => new RegExp(`^(PASS|FAIL) ${name}(:|$)`).test(l)) };
}

test('alles in Ordnung: die System-Prüfungen sagen PASS, keine Probe-Sperre', () => {
  const r = check();
  for (const name of ['health', 'state-dir', 'config-file', 'version', 'unit', 'old-services', 'port']) {
    assert.equal(r.line(name), `PASS ${name}`, r.out.join('\n') + r.err);
  }
  assert.deepEqual(r.out.filter((l) => l.startsWith('INFO send-guard')), []);
  assert.equal(r.code, 1); // die Seitenabrufe erreichen hier nichts
});

test('Nginx oder PHP-FPM aktiv oder eingeschaltet: FAIL old-services', () => {
  for (const units of [
    'fw-alarm=active,enabled nginx=active,masked php8.3-fpm=inactive,masked',
    'fw-alarm=active,enabled nginx=inactive,disabled php8.3-fpm=inactive,enabled',
  ]) {
    const r = check({ FAKE_UNITS: units });
    assert.match(r.line('old-services'), /^FAIL old-services: /, units);
  }
  // Nur abgeschaltet statt maskiert genügt nicht: Das Umschalten maskiert.
  assert.match(check({ FAKE_UNITS: 'fw-alarm=active,enabled nginx=inactive,disabled php8.3-fpm=inactive,masked' }).line('old-services'),
    /^FAIL old-services: .*nginx=disabled/);
  // Nach dem Aufräumen gibt es die Units nicht mehr – auch gut.
  assert.equal(check({ FAKE_UNITS: 'fw-alarm=active,enabled' }).line('old-services'), 'PASS old-services');
});

test('Nginx, PHP-FPM und der alte Timer entfernt (apt-get purge): PASS old-services – in beiden Antworten von systemd', () => {
  for (const units of [
    // neuere systemd: not-found (hier: die Unit steht nicht in der Liste)
    'fw-alarm=active,enabled',
    // ältere: nichts auf stdout, Fehlermeldung auf stderr
    'fw-alarm=active,enabled nginx=inactive,- php8.3-fpm=inactive,- fw-alarm-cron.timer=inactive,-',
    // gemischt: eines entfernt, das andere noch maskiert
    'fw-alarm=active,enabled nginx=inactive,- php8.3-fpm=inactive,masked fw-alarm-cron.timer=inactive,not-found',
  ]) {
    const r = check({ FAKE_UNITS: units });
    assert.equal(r.line('old-services'), 'PASS old-services', `${units}\n${r.out.join('\n')}`);
    assert.equal(r.line('port'), 'PASS port', units);
  }
  // Läuft eines doch noch (oder ist eingeschaltet), bleibt es ein lauter Fehler.
  assert.match(check({ FAKE_UNITS: 'fw-alarm=active,enabled nginx=active,- php8.3-fpm=inactive,-' }).line('old-services'),
    /^FAIL old-services: .*nginx=active/);
  assert.match(check({ FAKE_UNITS: 'fw-alarm=active,enabled nginx=inactive,- php8.3-fpm=inactive,enabled' }).line('old-services'),
    /^FAIL old-services: .*php8\.3-fpm=enabled/);
});

test('der Wächter-Timer der PHP-Fassung läuft noch oder ist eingeschaltet: FAIL old-services', () => {
  const base = 'fw-alarm=active,enabled nginx=inactive,masked php8.3-fpm=inactive,masked';
  for (const timer of ['active,enabled', 'inactive,enabled', 'active,disabled']) {
    assert.match(check({ FAKE_UNITS: `${base} fw-alarm-cron.timer=${timer}` }).line('old-services'),
      /^FAIL old-services: .*fw-alarm-cron\.timer=/, timer);
  }
  for (const timer of ['inactive,disabled', 'inactive,masked']) {
    assert.equal(check({ FAKE_UNITS: `${base} fw-alarm-cron.timer=${timer}` }).line('old-services'), 'PASS old-services', timer);
  }
});

test('hält ein anderer Prozess den Port, oder lauscht noch etwas auf 8080: FAIL port', () => {
  const nginx = check({ FAKE_SS: 'LISTEN 0 511 127.0.0.1:8080 0.0.0.0:* users:(("nginx",pid=700,fd=6),("nginx",pid=701,fd=6))' });
  assert.match(nginx.line('port'), /^FAIL port: .*nginx/);
  const both = check({ FAKE_SS: `${GOOD.FAKE_SS}\nLISTEN 0 511 [::]:8080 [::]:* users:(("nginx",pid=700,fd=7))` });
  assert.match(both.line('port'), /^FAIL port: /);
  const none = check({ FAKE_SS: '' });
  assert.match(none.line('port'), /^FAIL port: /);
});

test('Stand: Programm, laufender Server und eingespielter Stand müssen gleich sein', () => {
  assert.match(check({ FAKE_REV: 'b'.repeat(40) }).line('version'), /^FAIL version: /);
  assert.match(check({ FAKE_RUNNING: 'b'.repeat(40) }).line('version'), /^FAIL version: /);
});

test('Rechte von Datenordner und config.toml', () => {
  assert.match(check({ FAKE_STAT_STATE: 'root 700' }).line('state-dir'), /^FAIL state-dir: /);
  assert.match(check({ FAKE_STAT_STATE: 'fwalarm 750' }).line('state-dir'), /^FAIL state-dir: /);
  assert.match(check({ FAKE_STAT_CONF: 'root:root 640' }).line('config-file'), /^FAIL config-file: /);
  assert.match(check({ FAKE_STAT_CONF: 'root:fwalarm 644' }).line('config-file'), /^FAIL config-file: /);
});

test('health ungesund oder Dienst nicht aktiv: FAIL', () => {
  assert.match(check({ FAKE_HEALTH_EXIT: '1' }).line('health'), /^FAIL health: /);
  assert.match(check({ FAKE_UNITS: 'fw-alarm=failed,enabled nginx=inactive,masked php8.3-fpm=inactive,masked' }).line('unit'), /^FAIL unit: /);
});

test('eine Probe-Sperre steht als eigene Zeile da – kein Fehler', () => {
  const r = check({ FAKE_SEND_GUARD: 'aktiv bis 21:35 (1 Keys)' });
  assert.deepEqual(r.out.filter((l) => l.startsWith('INFO send-guard')), ['INFO send-guard aktiv bis 21:35']);
  assert.equal(r.line('health'), 'PASS health');
});

test('listen auf einem Unix-Socket: auf 8080 darf dann niemand lauschen', () => {
  assert.equal(check({ FAKE_LISTEN: 'unix:/run/fw-alarm/http.sock', FAKE_SS: '' }).line('port'), 'PASS port');
  assert.match(check({ FAKE_LISTEN: 'unix:/run/fw-alarm/http.sock' }).line('port'), /^FAIL port: /);
});

test('listen wird in jeder TOML-Schreibweise gelesen: "…" und \'…\', Leerzeichen, Kommentar dahinter', () => {
  const sock = 'unix:/run/fw-alarm/http.sock';
  for (const text of [
    `listen = "${sock}"\n`,
    `listen='${sock}'\n`,
    `  listen   =   "${sock}"   # seit 06.12.2026\n`,
    `listen = '${sock}' # Kommentar mit "Anführungszeichen"\n`,
    `# listen = "127.0.0.1:8080"\nlisten = "${sock}"\n[tabelle]\nlisten = "127.0.0.1:8080"\n`,
  ]) {
    // Auf dem Socket: 8080 muss frei sein – lauscht dort jemand, FAIL.
    assert.equal(check({ FAKE_CONF_TEXT: text, FAKE_SS: '' }).line('port'), 'PASS port', text);
    assert.match(check({ FAKE_CONF_TEXT: text }).line('port'), /^FAIL port: auf 8080 lauscht noch/, text);
  }
  // TCP mit Kommentar und einfachen Anführungszeichen.
  assert.equal(check({ FAKE_CONF_TEXT: "listen = '127.0.0.1:8080' # Rückweg\n" }).line('port'), 'PASS port');
  // Ohne listen gilt der Standard 127.0.0.1:8080.
  assert.equal(check({ FAKE_CONF_TEXT: 'state_dir = "/var/lib/fw-alarm"\n' }).line('port'), 'PASS port');
});

test('listen, das so nicht lesbar ist, ist ein Fehler – kein stilles Zurückfallen auf 8080', () => {
  for (const text of ['listen = unix:/run/fw-alarm/http.sock\n', 'listen = "unix:/run/fw-alarm/http.sock\n', 'listen = "127.0.0.1:8080" x\n', 'listen = ""\n']) {
    assert.match(check({ FAKE_CONF_TEXT: text }).line('port'), /^FAIL port: listen in /, text);
  }
});

// Die Anmeldung (CHECK_USER/CHECK_PASS) über die öffentliche Adresse: Bei
// HTTPS muss das Sitzungs-Cookie __Host-boss925_dashboard heißen (Secure,
// Path=/, ohne Domain). curl ist hier eine Attrappe, die nur die Anmeldung
// und den Status-Abruf danach beantwortet.
function publicLogin(setCookie) {
  seq += 1;
  const root = join(tmp, `pub${seq}`);
  const fake = join(root, 'bin');
  mkdirSync(fake, { recursive: true });
  put(fake, 'curl', [
    '#!/usr/bin/env bash',
    'out=; hdr=; login=0; jar=0; url=',
    'while [ $# -gt 0 ]; do',
    '  case "$1" in',
    '    -o) out=$2; shift ;;',
    '    -D) hdr=$2; shift ;;',
    '    --data-urlencode) [ "$2" = action=login ] && login=1; shift ;;',
    '    -b) jar=1; shift ;;',
    '    -w | -c | -H | -A | -d | --max-time | --tls-max) shift ;;',
    '    -*) ;;',
    '    *) url=$1 ;;',
    '  esac',
    '  shift',
    'done',
    'if [ $login = 1 ]; then',
    '  printf \'HTTP/1.1 302 Found\\r\\nLocation: index.php\\r\\nSet-Cookie: %s\\r\\n\\r\\n\' "$FAKE_COOKIE" > "$hdr"; : > "$out"; printf 302; exit 0',
    'fi',
    'case "$url" in *action=status) if [ $jar = 1 ]; then printf \'HTTP/1.1 200 OK\\r\\n\\r\\n\' > "$hdr"; printf \'{"ok":true}\' > "$out"; printf 200; exit 0; fi ;; esac',
    'exit 7',
    '',
  ].join('\n'));
  const r = spawnSync('bash', [fwd(join(repo, 'server/check.sh')), 'public', 'https://alarm.example.org'], {
    encoding: 'utf8',
    env: { ...process.env, PATH: fake + delimiter + process.env.PATH, HOME: fwd(root), CHECK_USER: 'admin', CHECK_PASS: 'x', FAKE_COOKIE: setCookie },
  });
  return r.stdout.split('\n').find((l) => /^(PASS|FAIL) login(:|$)/.test(l)) ?? r.stdout + r.stderr;
}

test('public: Anmeldung verlangt __Host-boss925_dashboard mit Secure, Path=/ und ohne Domain', () => {
  const attrs = 'Path=/; Expires=Thu, 01 Jan 2099 00:00:00 GMT; Max-Age=43200; HttpOnly; Secure; SameSite=Strict';
  assert.equal(publicLogin(`__Host-boss925_dashboard=abc; ${attrs}`), 'PASS login');
  assert.match(publicLogin(`boss925_dashboard=abc; ${attrs}`), /^FAIL login: .*Cookie-__Host-boss925_dashboard-fehlt/);
  assert.match(publicLogin(`__Host-boss925_dashboard=abc; ${attrs.replace('; Secure', '')}`), /^FAIL login: .*Secure/);
  assert.match(publicLogin(`__Host-boss925_dashboard=abc; Domain=example.org; ${attrs}`), /^FAIL login: .*Domain/);
});
