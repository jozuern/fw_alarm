// Tests für server/deploy.sh (Go-Fassung einspielen). ssh, go, sudo,
// systemctl und das Programm selbst sind Attrappen (go-vm.mjs); git, tar und
// sha256sum laufen echt. Die echte VM wird nie angesprochen.
// Aufruf: node --test "tests/server/*.test.mjs"
import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { existsSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { UNITS, fwd, label, lines, makeBench, makeRepo, makeVm, runScript } from './go-vm.mjs';

const bench = makeBench('fw-go-deploy-');
after(() => rmSync(bench.tmp, { recursive: true, force: true }));

function setup(opts = {}) {
  const t = makeVm(bench, opts);
  const r = makeRepo(bench, t);
  return { ...t, ...r };
}
const deploy = (t, args, env) => runScript(bench, t, 'server/deploy.sh', args, env, t.work);
const binOf = (t, suffix = '') => join(t.vm, 'usr/local/bin', `fw-alarm${suffix}`);
const sha256 = (file) => createHash('sha256').update(readFileSync(file)).digest('hex');
const lastLine = (s) => s.trim().split('\n').at(-1);
const vmCalls = (t) => lines(t.sshLog);
const restarts = (t) => lines(join(t.vm, 'systemctl.log')).filter((l) => l === 'restart fw-alarm');

test('spielt ein: baut für linux/arm64, prüft mit dem NEUEN Programm, tauscht, startet neu – letzte Zeile mit Prüfsumme', () => {
  const t = setup();
  const r = deploy(t, ['HEAD']);
  assert.equal(r.code, 0, r.out + r.err);
  const sum = sha256(binOf(t));
  assert.match(sum, /^[0-9a-f]{64}$/);
  assert.equal(lastLine(r.out), `deployed ${t.sha}: fw-alarm sha256 ${sum} ok`);
  // Installiert ist das neue Programm, das alte liegt als .prev daneben, es läuft das neue.
  assert.equal(label(binOf(t)), 'new');
  assert.equal(label(binOf(t, '.prev')), 'old');
  assert.equal(label(join(t.vm, 'running')), 'new');
  assert.equal(existsSync(binOf(t, '.new')), false);
  assert.match(readFileSync(join(t.vm, 'usr/local/lib/fw-alarm/deployed-rev'), 'utf8'), new RegExp(`^${t.sha} `));
  // Bau: genau wie das Produkt.
  const go = lines(t.goLog);
  assert.equal(go.length, 1, go.join('\n'));
  assert.match(go[0], / CGO_ENABLED=0 GOOS=linux GOARCH=arm64 args=build -mod=vendor -trimpath -buildvcs=false -ldflags -s -w -X main\.version=([0-9a-f]{40}) -o /);
  assert.ok(go[0].includes(`main.version=${t.sha} `), go[0]);
  // check-config und check-state liefen mit dem NEUEN Programm als fwalarm, vor dem Tausch.
  const sudo = lines(join(t.vm, 'sudo.log'));
  const cc = sudo.findIndex((l) => /^fwalarm \S*fw-alarm\.new check-config --config \S*etc\/fw-alarm\/config\.toml$/.test(l));
  const cs = sudo.findIndex((l) => /^fwalarm \S*fw-alarm\.new check-state --config \S*etc\/fw-alarm\/config\.toml$/.test(l));
  const health = sudo.findIndex((l) => /^fwalarm \S*\/fw-alarm health --config /.test(l));
  assert.ok(cc >= 0 && cs > cc && health > cs, sudo.join('\n'));
  assert.deepEqual(restarts(t), ['restart fw-alarm']);
  // Erst die Sicherung (flush, check-state, tar), dann das Hochladen.
  const calls = vmCalls(t);
  const backupAt = calls.findIndex((c) => c.startsWith('sudo tar '));
  const uploadAt = calls.findIndex((c) => c.startsWith('cat > '));
  assert.ok(backupAt >= 0 && uploadAt > backupAt, calls.join('\n'));
  assert.equal(readdirSync(t.dest).filter((f) => f.startsWith('fw-alarm-go-')).length, 1);
  // Der Ordner für das Hochladen ist wieder weg.
  assert.equal(existsSync(join(t.vm, 'home/ubuntu/fw-deploy.AbCdEfGhIj')), false);
});

test('nichts auf der VM läuft über /tmp', () => {
  const t = setup();
  const r = deploy(t, ['HEAD']);
  assert.equal(r.code, 0, r.out + r.err);
  const sent = [...vmCalls(t), ...lines(`${t.sshLog}.stdin`)];
  assert.ok(sent.length > 10, sent.join('\n'));
  assert.deepEqual(sent.filter((c) => /\/tmp|\/var\/tmp|\/dev\/shm|mktemp -d\s*$|mktemp\s*$/.test(c)), []);
  assert.ok(vmCalls(t).some((c) => c.startsWith('mktemp -d ~/fw-deploy.')), vmCalls(t).join('\n'));
});

test('legt die VM den Ordner für das Hochladen unter /tmp an, bricht es ab, bevor etwas hochgeladen wird', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_MKTEMP_OUT: '/tmp/fw-deploy.AbCdEfGhIj' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.equal(vmCalls(t).some((c) => c.startsWith('cat > ')), false);
  assert.equal(label(binOf(t)), 'old');
});

test('ein Stand, der nicht auf origin/main liegt, wird abgelehnt – bevor gebaut oder die VM angesprochen wird', () => {
  const t = setup();
  writeFileSync(join(t.work, 'neu.txt'), 'nicht gepusht\n');
  t.git(['add', 'neu.txt']);
  t.git(['commit', '-q', '-m', 'lokal']);
  const r = deploy(t, ['HEAD']);
  assert.equal(r.code, 1, r.out + r.err);
  assert.match(r.err, /origin\/main/);
  assert.equal(existsSync(t.sshLog), false);
  assert.equal(existsSync(t.goLog), false);
});

test('git archive mit beiden -c-Schaltern: der Quellbaum kommt ohne CR an, auch bei core.autocrlf=true und core.eol=crlf', () => {
  const t = setup({ old: false });
  const r = deploy(t, ['--install-only', 'HEAD']);
  assert.equal(r.code, 0, r.out + r.err);
  assert.doesNotMatch(r.err, /CR im Quellbaum/);
  const src = readFileSync(join(t.work, 'server/deploy.sh'), 'utf8');
  assert.match(src, /git -c core\.autocrlf=false -c core\.eol=lf archive/);
});

test('weicht die Prüfsumme auf der VM ab, bleibt das alte Programm – kein Neustart', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_CORRUPT_UPLOAD: '1' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.match(r.err, /Prüfsumme/);
  assert.equal(label(binOf(t)), 'old');
  assert.equal(existsSync(binOf(t, '.new')), false);
  assert.deepEqual(restarts(t), []);
  assert.equal(label(join(t.vm, 'running')), 'old');
  assert.equal(existsSync(join(t.vm, 'home/ubuntu/fw-deploy.AbCdEfGhIj')), false);
});

for (const step of ['check-state', 'check-config']) {
  test(`scheitert ${step} des NEUEN Programms, bleibt das alte – kein Tausch, kein Neustart`, () => {
    const t = setup();
    const r = deploy(t, ['HEAD'], { FAKE_FAIL: `new-${step}` });
    assert.equal(r.code, 1, r.out + r.err);
    assert.equal(label(binOf(t)), 'old');
    assert.equal(existsSync(binOf(t, '.new')), false);
    assert.equal(existsSync(binOf(t, '.prev')), false);
    assert.deepEqual(restarts(t), []);
    assert.equal(label(join(t.vm, 'running')), 'old');
    assert.match(r.err, /altes Programm bleibt|das alte Programm bleibt/);
  });
}

test('meldet health nach dem Neustart keinen gesunden Server, kommt fw-alarm.prev zurück und läuft wieder', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_FAIL: 'new-health' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.equal(label(binOf(t)), 'old');
  assert.equal(label(join(t.vm, 'running')), 'old');
  assert.deepEqual(restarts(t), ['restart fw-alarm', 'restart fw-alarm']);
  assert.match(r.err, /zurück/);
  assert.doesNotMatch(r.out, /^deployed /m);
  // 20 Versuche (je 1 s) für den neuen Stand, bevor zurückgelegt wird.
  const healthNew = lines(join(t.vm, 'fw-alarm.log')).filter((l) => /^(new|old) health /.test(l));
  assert.ok(healthNew.length >= 20, healthNew.join('\n'));
});

test('startet das neue Programm gar nicht, kommt ebenfalls fw-alarm.prev zurück', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_FAIL: 'new-start' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.equal(label(binOf(t)), 'old');
  assert.equal(label(join(t.vm, 'running')), 'old');
});

test('kennt das vorige Programm das Schema nicht mehr (neueres Schema), wird es NICHT zurückgelegt – eigene Rückgabe, Verweis auf die Anleitung', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_FAIL: 'new-health prev-check-state-schema' });
  assert.equal(r.code, 5, r.out + r.err);
  // Der neue Stand bleibt installiert; kein zweiter Neustart mit dem alten Programm.
  assert.equal(label(binOf(t)), 'new');
  assert.deepEqual(restarts(t), ['restart fw-alarm']);
  assert.match(r.err, /Zurück über einen Wechsel des Dateiformats/);
  assert.doesNotMatch(r.out, /^deployed /m);
  // Geprüft wurde mit dem vorigen Programm, als fwalarm, gegen die echte Konfiguration.
  const sudo = lines(join(t.vm, 'sudo.log'));
  assert.ok(sudo.some((l) => /^fwalarm \S*fw-alarm\.prev check-state --config \S*etc\/fw-alarm\/config\.toml$/.test(l)), sudo.join('\n'));
});

test('scheitert check-state des vorigen Programms aus einem anderen Grund als dem Schema, läuft der Rückweg trotzdem', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_FAIL: 'new-health prev-check-state' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.equal(label(binOf(t)), 'old');
  assert.equal(label(join(t.vm, 'running')), 'old');
  assert.deepEqual(restarts(t), ['restart fw-alarm', 'restart fw-alarm']);
  assert.match(r.err, /nicht am Schema - der Rückweg läuft trotzdem/);
  assert.match(r.err, /vorige Programm läuft wieder/);
});

test('der Rückweg prüft vor dem Zurücklegen den Zustand mit dem vorigen Programm', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_FAIL: 'new-health' });
  assert.equal(r.code, 1, r.out + r.err);
  const sudo = lines(join(t.vm, 'sudo.log'));
  const check = sudo.findIndex((l) => /fw-alarm\.prev check-state /.test(l));
  assert.ok(check >= 0, sudo.join('\n'));
  assert.equal(label(binOf(t)), 'old');
});

test('nennt das vorige Programm keinen Stand, zählt beim Rückweg allein "gesund"', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_FAIL: 'new-health old-version' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.match(r.err, /vorige Programm läuft wieder \(Stand unbekannt\)/);
  assert.doesNotMatch(r.err, /ACHTUNG/);
  assert.equal(label(join(t.vm, 'running')), 'old');
});

test('weicht eine Unit auf der VM vom Stand ab, wird eingespielt, aber laut gewarnt – Rückgabe 4', () => {
  for (const u of UNITS) {
    const t = setup();
    writeFileSync(join(t.vm, 'etc/systemd/system', u), '[Unit]\nDescription=alt\n');
    const r = deploy(t, ['HEAD']);
    assert.equal(r.code, 4, u + r.out + r.err);
    assert.match(lastLine(r.out), new RegExp(`^deployed ${t.sha}: `));
    assert.match(r.err, new RegExp(`${u.replace('.', '\\.')} auf der VM weicht`));
    assert.match(r.err, /setup\.sh/);
    assert.equal(label(binOf(t)), 'new');
  }
  // Fehlt eine Unit ganz, ebenso.
  const t = setup();
  rmSync(join(t.vm, 'etc/systemd/system/fw-alarm-ballast.service'));
  const r = deploy(t, ['HEAD']);
  assert.equal(r.code, 4, r.out + r.err);
  assert.match(r.err, /fw-alarm-ballast\.service auf der VM fehlt/);
});

test('reißt die Verbindung beim Vergleich der Units ab, heißt es "Units nicht geprüft" – nicht "fehlt"', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_SSH_FAIL: 'sha256sum fw-alarm.service' });
  assert.equal(r.code, 4, r.out + r.err);
  assert.match(lastLine(r.out), new RegExp(`^deployed ${t.sha}: `));
  assert.match(r.err, /Units nicht geprüft/);
  assert.doesNotMatch(r.err, /fehlt oder ist nicht lesbar|Units nicht auf dem Stand/);
});

test('ssh mit ServerAlive: eine abgerissene Verbindung hängt nicht ewig', () => {
  const src = readFileSync(join(import.meta.dirname, '..', '..', 'server', 'deploy.sh'), 'utf8');
  assert.match(src, /ssh_vm\(\) \{ ssh .*-o ServerAliveInterval=15 -o ServerAliveCountMax=4 /);
  const b = readFileSync(join(import.meta.dirname, '..', '..', 'server', 'backup.sh'), 'utf8');
  assert.match(b, /ssh_vm\(\) \{ ssh .*-o ServerAliveInterval=15 -o ServerAliveCountMax=4 /);
});

test('ist auch das zurückgelegte Programm nicht gesund, sagt der Lauf es laut', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_FAIL: 'new-health old-health' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.equal(label(binOf(t)), 'old');
  assert.match(r.err, /ACHTUNG/);
});

test('scheitert die Sicherung, wird trotzdem eingespielt – Rückgabe 3, Warnung als letzte Zeile', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_FAIL: 'old-flush' });
  assert.equal(r.code, 3, r.out + r.err);
  assert.match(lastLine(r.out), new RegExp(`^deployed ${t.sha}: fw-alarm sha256 [0-9a-f]{64} ok$`));
  assert.match(lastLine(r.err), /ACHTUNG.*Sicherung/);
  assert.equal(label(binOf(t)), 'new');
});

test('ohne eingeschalteten Dienst kein normales Einspielen (vor dem Umschalten: --install-only)', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_ENABLED: 'disabled' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.match(r.err, /--install-only/);
  assert.equal(vmCalls(t).some((c) => c.startsWith('cat > ') || c.startsWith('sudo tar ')), false);
  assert.equal(label(binOf(t)), 'old');
});

test('--install-only: nur das Programm ablegen – keine Sicherung, kein check-*, kein systemctl, kein health', () => {
  const t = setup({ old: false });
  const r = deploy(t, ['--install-only', 'HEAD']);
  assert.equal(r.code, 0, r.out + r.err);
  const sum = sha256(binOf(t));
  assert.equal(lastLine(r.out), `installed ${t.sha}: fw-alarm sha256 ${sum}`);
  assert.equal(label(binOf(t)), 'new');
  assert.equal(existsSync(join(t.vm, 'systemctl.log')), false);
  assert.equal(existsSync(t.dest), false);
  assert.deepEqual(vmCalls(t).filter((c) => /flush|check-state|sudo tar |systemctl/.test(c)), []);
  const prog = lines(join(t.vm, 'fw-alarm.log'));
  assert.deepEqual(prog.filter((l) => /health|check-|flush/.test(l)), []);
});

test('--install-only verweigert sich, sobald fw-alarm eingeschaltet ist (dann normal einspielen)', () => {
  const t = setup();
  const r = deploy(t, ['--install-only', 'HEAD']);
  assert.equal(r.code, 1, r.out + r.err);
  assert.equal(label(binOf(t)), 'old');
  assert.equal(existsSync(join(t.vm, 'systemctl.log')), false);
});

test('falsche Aufrufe und ein unbrauchbares Ziel werden abgelehnt, bevor etwas geschieht', () => {
  const t = setup();
  for (const [args, env] of [[[], {}], [['--bogus', 'HEAD'], {}], [['HEAD', 'zuviel'], {}], [['HEAD'], { FW_DEPLOY_HOST: 'ubuntu@vm.test; touch x' }]]) {
    const r = deploy(t, args, env);
    assert.equal(r.code, 2, `${args.join(' ')}: ${r.out}${r.err}`);
  }
  assert.equal(existsSync(t.sshLog), false);
  assert.equal(existsSync(t.goLog), false);
});

test('scheitert der Bau, wird nichts hochgeladen', () => {
  const t = setup();
  const r = deploy(t, ['HEAD'], { FAKE_GO_FAIL: '1' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.equal(existsSync(t.sshLog), false);
});

test('das Skript findet seinen Ordner selbst (Aufruf von außerhalb des Repos)', () => {
  const t = setup();
  const r = runScript(bench, t, fwd(join(t.work, 'server/deploy.sh')), ['--install-only', 'HEAD'], {}, bench.tmp);
  assert.equal(r.code, 1, r.out + r.err); // VM hat einen eingeschalteten Dienst
  assert.doesNotMatch(r.err, /not a git repository|Unbekannter Stand/);
});
