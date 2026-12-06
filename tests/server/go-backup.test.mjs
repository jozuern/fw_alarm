// Tests für server/backup.sh (Zustand und config.toml der Go-Fassung auf
// den PC sichern). ssh, sudo und das Programm sind Attrappen (go-vm.mjs);
// tar läuft echt gegen den Test-Ordner der "VM".
// Aufruf: node --test "tests/server/*.test.mjs"
import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fwd, lines, makeBench, makeRepo, makeVm, runScript } from './go-vm.mjs';

const bench = makeBench('fw-go-backup-');
after(() => rmSync(bench.tmp, { recursive: true, force: true }));

const repoRoot = join(import.meta.dirname, '..', '..');
const ARCHIVE = /^fw-alarm-go-\d{8}T\d{6}Z\.tgz$/;
const filesIn = (dir) => (existsSync(dir) ? readdirSync(dir).sort() : []);

function setup(files) {
  const t = makeVm(bench);
  return { ...t, ...makeRepo(bench, t, files) };
}
const backup = (t, env) => runScript(bench, t, 'server/backup.sh', [], env, t.work);

function unpack(archive) {
  const out = mkdtempSync(join(bench.tmp, 'aus-'));
  const r = spawnSync('bash', ['-c', 'tar -xzf - -C "$(cygpath -u "$OUT" 2>/dev/null || printf %s "$OUT")" < "$ARCHIVE"'], {
    encoding: 'utf8', env: { ...process.env, OUT: fwd(out), ARCHIVE: fwd(archive) },
  });
  assert.equal(r.status, 0, r.stderr);
  return out;
}

test('sichert Zustand und config.toml als ein Archiv – flush und check-state laufen vorher als fwalarm', () => {
  const t = setup();
  const r = backup(t);
  assert.equal(r.code, 0, r.out + r.err);
  const files = filesIn(t.dest);
  assert.equal(files.length, 1, files.join(' '));
  assert.match(files[0], ARCHIVE);
  assert.ok(r.out.includes(files[0]), r.out);
  const out = unpack(join(t.dest, files[0]));
  assert.equal(readFileSync(join(out, 'var/lib/fw-alarm/state.json'), 'utf8'), readFileSync(join(t.vm, 'var/lib/fw-alarm/state.json'), 'utf8'));
  assert.equal(readFileSync(join(out, 'var/lib/fw-alarm/history.jsonl'), 'utf8'), readFileSync(join(t.vm, 'var/lib/fw-alarm/history.jsonl'), 'utf8'));
  assert.equal(readFileSync(join(out, 'etc/fw-alarm/config.toml'), 'utf8'), readFileSync(join(t.vm, 'etc/fw-alarm/config.toml'), 'utf8'));
  const calls = lines(t.sshLog);
  const flush = calls.findIndex((c) => /fw-alarm flush --config \/etc\/fw-alarm\/config\.toml/.test(c));
  const check = calls.findIndex((c) => /fw-alarm check-state --config \/etc\/fw-alarm\/config\.toml/.test(c));
  const fetch = calls.findIndex((c) => c.startsWith('sudo tar '));
  assert.ok(flush >= 0 && check > flush && fetch > check, calls.join('\n'));
  const sudo = lines(join(t.vm, 'sudo.log'));
  assert.ok(sudo.some((l) => /^fwalarm \S+fw-alarm flush /.test(l)), sudo.join('\n'));
  assert.ok(sudo.some((l) => /^fwalarm \S+fw-alarm check-state /.test(l)), sudo.join('\n'));
  assert.deepEqual(calls.filter((c) => /\/tmp/.test(c)), []);
});

test('scheitert flush bei laufendem Server, gibt es keine Sicherung – ältere bleiben', () => {
  const t = setup();
  mkdirSync(t.dest, { recursive: true });
  writeFileSync(join(t.dest, 'fw-alarm-go-20260101T000000Z.tgz'), 'alt');
  const r = backup(t, { FAKE_FAIL: 'old-flush', FW_BACKUP_KEEP: '1' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.deepEqual(filesIn(t.dest), ['fw-alarm-go-20260101T000000Z.tgz']);
  assert.equal(lines(t.sshLog).some((c) => c.startsWith('sudo tar ')), false);
});

test('läuft der Server nicht, gilt der Stand auf der Platte – gesichert wird trotzdem', () => {
  const t = setup();
  const r = backup(t, { FAKE_FAIL: 'old-flush', FAKE_ACTIVE: 'inactive' });
  assert.equal(r.code, 0, r.out + r.err);
  assert.match(r.err, /läuft nicht/);
  assert.equal(filesIn(t.dest).length, 1);
});

test('scheitert check-state auf der VM, wird nichts geholt', () => {
  const t = setup();
  const r = backup(t, { FAKE_FAIL: 'old-check-state' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.deepEqual(filesIn(t.dest), []);
  assert.equal(lines(t.sshLog).some((c) => c.startsWith('sudo tar ')), false);
});

test('ein Archiv ohne state.json ist keine Sicherung und löscht keine ältere', () => {
  const t = setup();
  rmSync(join(t.vm, 'var/lib/fw-alarm/state.json'));
  mkdirSync(t.dest, { recursive: true });
  const old = ['fw-alarm-go-20260101T000000Z.tgz', 'fw-alarm-go-20260201T000000Z.tgz'];
  for (const name of old) writeFileSync(join(t.dest, name), 'alt');
  const r = backup(t, { FW_BACKUP_KEEP: '1' });
  assert.equal(r.code, 1, r.out + r.err);
  assert.match(r.err, /state\.json/);
  assert.deepEqual(filesIn(t.dest), old);
});

test('ein Archiv ohne config.toml ist keine Sicherung', () => {
  const t = setup();
  rmSync(join(t.vm, 'etc/fw-alarm/config.toml'));
  const r = backup(t);
  assert.equal(r.code, 1, r.out + r.err);
  assert.deepEqual(filesIn(t.dest), []);
});

test('eine leere state.json ist keine Sicherung', () => {
  const t = setup();
  writeFileSync(join(t.vm, 'var/lib/fw-alarm/state.json'), '');
  const r = backup(t);
  assert.equal(r.code, 1, r.out + r.err);
  assert.deepEqual(filesIn(t.dest), []);
});

test('scheitert tar oder kommt nur ein Teil an, bleibt nichts liegen', () => {
  for (const env of [{ FAKE_TAR_EXIT: '2' }, { FAKE_CUT: '60' }]) {
    const t = setup();
    const r = backup(t, env);
    assert.equal(r.code, 1, JSON.stringify(env) + r.out + r.err);
    assert.deepEqual(filesIn(t.dest), []);
  }
});

test('ändert sich beim Packen eine Datei (tar meldet 1), gilt die geprüfte Sicherung trotzdem', () => {
  const t = setup();
  const r = backup(t, { FAKE_TAR_EXIT: '1' });
  assert.equal(r.code, 0, r.out + r.err);
  assert.equal(filesIn(t.dest).length, 1);
});

test('ein Zielordner im Repo wird abgelehnt, bevor die VM angesprochen wird', () => {
  const t = setup();
  const inside = join(t.work, 'sicherung');
  const r = backup(t, { FW_BACKUP_DIR: fwd(inside) });
  assert.equal(r.code, 2, r.out + r.err);
  assert.equal(existsSync(inside), false);
  assert.equal(existsSync(t.sshLog), false);
});

test('ein Zielordner in einem Cloud-Ordner wird abgelehnt, bevor die VM angesprochen wird', () => {
  for (const cloud of ['OneDrive', 'OneDrive - Firma', 'Dropbox', 'iCloudDrive', 'Google Drive', 'GoogleDrive', 'onedrive']) {
    const t = setup();
    const target = join(bench.tmp, `wolke-${cloud.replace(/\W/g, '')}`, cloud, 'fw-alarm-backups');
    const r = backup(t, { FW_BACKUP_DIR: fwd(target) });
    assert.equal(r.code, 2, cloud + r.out + r.err);
    assert.match(r.err, /Cloud/);
    assert.equal(existsSync(target), false);
    assert.equal(existsSync(t.sshLog), false);
  }
});

test('die Sicherung entsteht unter umask 077 – auch die halbe Datei liest niemand sonst', () => {
  const t = setup();
  const r = backup(t);
  assert.equal(r.code, 0, r.out + r.err);
  assert.equal(readFileSync(`${t.sshLog}.umask`, 'utf8').trim(), '0077');
});

test('über der Grenze gehen die ältesten eigenen Sicherungen – PHP-Sicherungen und fremde Dateien bleiben', () => {
  const t = setup();
  mkdirSync(t.dest, { recursive: true });
  const keepAlways = ['fw-alarm-20260101T000000Z.tgz', 'notizen.txt'];
  for (const name of ['fw-alarm-go-20260101T000000Z.tgz', 'fw-alarm-go-20260201T000000Z.tgz', ...keepAlways]) {
    writeFileSync(join(t.dest, name), 'alt');
  }
  const r = backup(t, { FW_BACKUP_KEEP: '2' });
  assert.equal(r.code, 0, r.out + r.err);
  const files = filesIn(t.dest);
  assert.equal(files.length, 4, files.join(' '));
  assert.ok(files.includes('fw-alarm-go-20260201T000000Z.tgz'));
  assert.ok(!files.includes('fw-alarm-go-20260101T000000Z.tgz'));
  for (const f of keepAlways) assert.ok(files.includes(f), f);
});

test('ein unbrauchbares Ziel (FW_DEPLOY_HOST) wird abgelehnt, bevor die VM angesprochen wird', () => {
  const t = setup();
  const r = backup(t, { FW_DEPLOY_HOST: 'ubuntu@vm.test; touch x' });
  assert.equal(r.code, 2, r.out + r.err);
  assert.equal(existsSync(t.sshLog), false);
});

// --- Prüfung auf dem PC mit bin/fw-alarm -----------------------------------
// Ein lokales bin/fw-alarm (Attrappe): liest state_dir aus der übergebenen
// Konfiguration und verlangt dort eine state.json mit "schema". Mit
// LOCAL_NEWER=1 lehnt es ab wie ein Programm, das älter ist als der Zustand.
const LOCAL = `#!/usr/bin/env bash
printf '%s\\n' "$*" >> "$LOCAL_LOG"
[ "$1" = check-state ] && [ "$2" = --config ] || exit 2
if [ -n "\${LOCAL_NEWER:-}" ]; then echo "Fehler: state.json hat ein neueres Schema als dieses Programm: Schema 2" >&2; exit 1; fi
dir=$(sed -n 's/^state_dir = "\\(.*\\)"$/\\1/p' "$3")
grep -q '"schema"' "$dir/state.json" 2>/dev/null || { echo "Fehler: state.json nicht lesbar" >&2; exit 1; }
echo "Zustand lesbar: 0 Empfänger, Listen-Version 1."
`;

function withLocal(t) {
  mkdirSync(join(t.work, 'bin'), { recursive: true });
  writeFileSync(join(t.work, 'bin', 'fw-alarm'), LOCAL);
  chmodSync(join(t.work, 'bin', 'fw-alarm'), 0o755);
  return { LOCAL_LOG: fwd(join(t.vm, 'local.log')) };
}

test('mit bin/fw-alarm prüft ein lokales check-state die state.json des Archivs', () => {
  const t = setup();
  const env = withLocal(t);
  const r = backup(t, env);
  assert.equal(r.code, 0, r.out + r.err);
  const calls = lines(join(t.vm, 'local.log'));
  assert.equal(calls.length, 1, calls.join('\n'));
  assert.match(calls[0], /^check-state --config /);
  // Die ausgepackte Kopie (Geheimnisse!) ist danach weg; im Zielordner nur das Archiv.
  assert.equal(filesIn(t.dest).length, 1, filesIn(t.dest).join(' '));
});

test('ist bin/fw-alarm nur älter als das Programm auf der VM (neueres Schema), zählt die Prüfung auf der VM – mit Hinweis', () => {
  const t = setup();
  writeFileSync(join(t.vm, 'var/lib/fw-alarm/state.json'), '{"schema": 2, "recipients": []}\n');
  const env = withLocal(t);
  const r = backup(t, { ...env, LOCAL_NEWER: '1' });
  assert.equal(r.code, 0, r.out + r.err);
  assert.match(r.err, /neueres Schema/);
  assert.match(r.err, /Hinweis: bin\/fw-alarm auf diesem PC ist älter/);
  assert.equal(filesIn(t.dest).length, 1);
});

test('ein Zielordner im Repo wird auch in anderer Schreibweise abgelehnt (Windows)', { skip: process.platform === 'win32' ? false : 'nur unter Windows sind Pfade ohne Groß-/Kleinschreibung' }, () => {
  const t = setup();
  const inside = fwd(join(t.work, 'sicherung')).toUpperCase();
  const r = backup(t, { FW_BACKUP_DIR: inside });
  assert.equal(r.code, 2, r.out + r.err);
  assert.match(r.err, /liegt im Repo/);
  assert.equal(existsSync(t.sshLog), false);
});

test('lehnt das lokale check-state die state.json ab, ist das keine Sicherung', () => {
  const t = setup();
  writeFileSync(join(t.vm, 'var/lib/fw-alarm/state.json'), '{"kaputt": true}\n');
  const r = backup(t, withLocal(t));
  assert.equal(r.code, 1, r.out + r.err);
  assert.match(r.err, /check-state/);
  assert.deepEqual(filesIn(t.dest), []);
});

// Mit dem echten Programm (bin/fw-alarm aus tools/test-go.sh), wenn es gebaut ist.
const realBin = ['fw-alarm', 'fw-alarm.exe'].map((n) => join(repoRoot, 'bin', n)).find((p) => existsSync(p));
test('mit dem echten bin/fw-alarm: eine gültige state.json zählt, eine abgeschnittene nicht', { skip: realBin ? false : 'bin/fw-alarm nicht gebaut (bash tools/test-go.sh)' }, () => {
  // Ein vollständiger Zustand mit erfundenen Daten.
  const recipient = {
    id: 1, key: 'annakey0001erfunden', label: 'Anna Probe', phone: '', added_at: 1787385600, muted: false,
    muted_at: 0, mute_volume: 0, mute_permanent: false, mute_token: 'tokanna00001',
  };
  const command = {
    id: 7, type: 'TEST', state: 'acked', created_at: 1795161000, created_by: 'admin', demo_changed_at: 0,
    delivered_at: 1795161010, delivered_to: 'fw-box-1', acked_at: 1795161012, acked_by: 'fw-box-1',
    ack_result: 'executed', ack_message: '', cancelled_at: 0, cancelled_by: '', cancel_reason: '', expired_at: 0,
  };
  const good = Buffer.from(JSON.stringify({
    schema: 1, keys_version: 15, next_id: 2, recipients: [recipient],
    demo: { enabled: false, key_id: 0, key: '', label: '', changed_at: 1794729600, by: 'admin' },
    settings: { mute_max_seconds: 14400 },
    notify: { global: {}, types: { box_offline: { enabled: '1', offline_after_s: '900' } } },
    commands: { next_id: 8, current: command, recent_types: [{ id: 7, type: 'TEST' }] },
    outbox: [],
  }, null, 2) + '\n');
  // Ein Zustand aus der Zukunft (neueres Schema): Das Programm auf dem PC ist
  // dann nur veraltet – es zählt die Prüfung auf der VM (Hinweis, keine Absage).
  const newer = Buffer.from(good.toString('utf8').replace('"schema": 1', '"schema": 99'));
  assert.notDeepEqual(newer, good);
  for (const [state, want] of [[good, 0], [good.subarray(0, good.length - 20), 1], [newer, 0]]) {
    const t = setup();
    writeFileSync(join(t.vm, 'var/lib/fw-alarm/state.json'), state);
    mkdirSync(join(t.work, 'bin'), { recursive: true });
    copyFileSync(realBin, join(t.work, 'bin', realBin.endsWith('.exe') ? 'fw-alarm.exe' : 'fw-alarm'));
    const r = backup(t);
    assert.equal(r.code, want, r.out + r.err);
    assert.equal(filesIn(t.dest).length, want === 0 ? 1 : 0);
  }
});
