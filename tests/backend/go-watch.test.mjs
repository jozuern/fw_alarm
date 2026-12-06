// Prüf-Lauf (Entwurf §6.5, §7): die Gegenstücke zu den Fällen des Wächters,
// die in der PHP-Fassung eigene Tests hatten (Selbsttest über
// api/health.php, "der nächste Lauf versucht es erneut"), und die
// Auszeit-Regel.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import {
  STATUS_KEY, box, now, session, startBackend, waitFor,
} from './harness.mjs';

describe('Prüf-Lauf (nur Go)', () => {
  let backend;
  let admin;
  let b;
  before(async () => { backend = await startBackend(); });
  after(async () => { await backend?.stop(); });
  beforeEach(async () => {
    await backend.reset();
    admin = await session(backend);
    b = box(backend);
  });

  const run = () => backend.runWatchdog();
  const parts = (out) => out.split(' | ');
  const says = (out, word) => parts(out).some((p) => p === word || p.startsWith(`${word} `));
  const silentBox = async (seconds = 700) => {
    await b.status();
    await backend.state.ageBoxStatus(seconds);
  };
  const systemLog = async (event) => (await admin.log('system')).filter((e) => e.event === event);
  const watchdogStatus = async () => (await admin.get('status')).watchdog;
  const toAdmin = (mark) => backend.bark.to(STATUS_KEY, mark);
  const STAMP = /^\[\d{2}\.\d{2}\.\d{4} \d{2}:\d{2}\] /;
  const text = (message) => {
    assert.match(message.fields.body, STAMP);
    return message.fields.body.replace(STAMP, '');
  };

  // Gegenstück zu "ab dem zweiten Fehlschlag in Folge "Dashboard DEFEKT",
  // danach einmal "Dashboard wieder OK"": Der Selbsttest ist der des
  // Speichers (Probe-Datei im Datenordner), der Text der feste aus dem Plan.
  it('Dashboard DEFEKT ab dem zweiten vollen Lauf, danach einmal wieder OK', async () => {
    await backend.storage.fail('selftest');
    const mark = backend.bark.mark();
    let out = await run();
    assert.match(out, /^WEB_FAIL \(1\) Speichern scheitert \(Schritt: write\)/);
    assert.deepEqual(backend.bark.since(mark), []);

    out = await run();
    assert.ok(says(out, 'WEB_FAIL_NOTIFIED'), out);
    let sent = backend.bark.since(mark);
    assert.equal(sent.length, 1);
    assert.equal(sent[0].key, STATUS_KEY);
    assert.equal(sent[0].fields.title, 'Dashboard DEFEKT');
    assert.equal(sent[0].fields.level, 'passive');
    assert.equal(text(sent[0]), 'Speichern scheitert (Schritt: write). Weiter laufen: Alarm an alle, Status der Box, '
      + 'Anmeldung. NICHT mehr: Aenderungen (Empfaenger, Stumm/Laut, Einstellungen) werden nicht gespeichert, '
      + 'Befehle an die Box nicht ausgeliefert. Nachsehen: journalctl -u fw-alarm, Platz und Rechte von /var/lib/fw-alarm.');
    const failed = await systemLog('nas_web_failed');
    assert.equal(failed.length, 1);
    assert.equal(failed[0].detail, 'Speichern scheitert (Schritt: write)');

    // Weiter gestört: gezählt, aber nicht bei jedem Lauf erneut gemeldet.
    out = await run();
    assert.match(out, /^WEB_FAIL \(3\) /);
    assert.equal(backend.bark.since(mark).length, 1);

    await backend.storage.repair('selftest');
    out = await run();
    assert.ok(says(out, 'WEB_RECOVERED'), out);
    sent = backend.bark.since(mark);
    assert.equal(sent.length, 2);
    assert.equal(sent[1].fields.title, 'Dashboard wieder OK');
    assert.match(text(sent[1]), /^Der Datenordner ist wieder beschreibbar \(Stoerung ca\. \d+ min\)\.$/);
    assert.equal((await systemLog('nas_web_recovered')).length, 1);
    assert.equal((await systemLog('nas_web_failed')).length, 1);

    out = await run();
    assert.ok(says(out, 'WEB_OK'), out);
    assert.equal(backend.bark.since(mark).length, 2);
  });

  // Gegenstück zum gleichnamigen Fall der PHP-Fassung: Mit einem
  // brauchbaren Key holt der Lauf die Meldung nach - frühestens 15 min nach
  // dem Fehlschlag (Sperrfrist), nicht schon im nächsten Lauf.
  it('ein unbrauchbarer Status-Key ist ein Fehlschlag (SEND_FAILED), kein \'abgeschaltet\'', async () => {
    await backend.configure({ bark_key_status: 'https://x' });
    await silentBox();
    // Die Meldung über den Neuanfang (reset) ging in derselben Sekunde an
    // den Status-Key: last_send_ok_at weiter zurück, sonst wären beide gleich.
    await backend.state.ageMark('last_send_ok_at', 100);
    const mark = backend.bark.mark();
    let out = await run();
    assert.ok(says(out, 'SEND_FAILED'), out);
    assert.ok(!says(out, 'OHNE_PUSH'), out);
    assert.deepEqual(backend.bark.since(mark), []);
    assert.deepEqual(await systemLog('box_offline'), []);
    const wd = await watchdogStatus();
    assert.ok(wd.last_send_failed_at > wd.last_send_ok_at);

    await backend.configure({});
    out = await run();
    assert.ok(says(out, 'SEND_FAILED'), `in der Sperrfrist: ${out}`);
    assert.deepEqual(backend.bark.since(mark), []);
    await backend.state.ageRetry('box_offline', 901);
    assert.ok(parts(await run()).includes('NOTIFIED_OFFLINE'));
    assert.equal(toAdmin(mark).length, 1);
  });

  // Gegenstück zu "nimmt Bark die Meldung nicht an: SEND_FAILED, nichts gilt
  // als gemeldet – der nächste Lauf versucht es erneut".
  it('nach gescheitertem Versand frühestens 15 min später', async () => {
    await silentBox();
    await backend.configure({ bark_key_status: 'failstatus001' });   // Attrappe antwortet 500
    await backend.state.ageMark('last_send_ok_at', 100);              // Meldung über den Neuanfang (reset)
    let out = await run();
    assert.ok(says(out, 'SEND_FAILED'), out);
    const tried = backend.bark.to('failstatus001').length;
    assert.ok(tried >= 1);
    assert.deepEqual(await systemLog('box_offline'), []);
    let wd = await watchdogStatus();
    assert.ok(wd.last_send_failed_at > wd.last_send_ok_at, 'das Dashboard erfährt: Der Wächter kann nicht melden');
    assert.ok(Math.abs(wd.last_send_failed_at - now()) <= 5);

    out = await run();
    assert.ok(says(out, 'SEND_FAILED'), out);
    assert.equal(backend.bark.to('failstatus001').length, tried, 'kein zweiter Versuch vor 15 min');
    assert.deepEqual(await systemLog('box_offline'), []);

    await backend.configure({});
    await backend.state.ageRetry('box_offline', 901);
    const mark = backend.bark.mark();
    out = await run();
    assert.ok(parts(out).includes('NOTIFIED_OFFLINE'), out);
    assert.equal(toAdmin(mark).length, 1);
    assert.equal((await systemLog('box_offline')).length, 1);
    wd = await watchdogStatus();
    assert.ok(wd.last_send_ok_at >= wd.last_send_failed_at);
  });

  // Auszeit-Regel (Entwurf §6.5): Solange der Server aus war, konnte ihn
  // niemand erreichen - die Stille der Box zählt erst ab dem Wiederanlauf.
  it('nach einer Auszeit des Servers keine Geister-Meldung', async () => {
    await b.status();
    const shift = async (lifebeatAgo, silenceFrom) => {
      await backend.stopServer();
      const rt = backend.files.read('runtime.json');
      rt.lifebeat_at = now() - lifebeatAgo;
      rt.silence_from = silenceFrom;
      rt.box.seen_at = now() - 1200;
      backend.files.write('runtime.json', rt);
      await backend.startServer();
    };
    await shift(300, 0);   // 5 min weg: eine Auszeit
    const mark = backend.bark.mark();
    let out = await run();
    assert.ok(parts(out).includes('OK'), out);
    assert.deepEqual(backend.bark.since(mark), []);
    assert.deepEqual(await systemLog('box_offline'), []);

    // Gegenprobe: Lief der Server die ganze Zeit, ist dieselbe Box offline.
    await shift(30, 0);
    out = await run();
    assert.ok(parts(out).includes('NOTIFIED_OFFLINE'), out);
    assert.equal(toAdmin(mark).length, 1);
  });
  // Störungen des Servers selbst (Entwurf §7): Eine unlesbare runtime.json
  // legt der Start beiseite und fängt leer an - die Meldung darüber geht
  // sofort hinaus, genau einmal; ein weiterer Neustart sendet nichts.
  it('verworfene Laufzeitdaten: eine Meldung', async () => {
    await backend.stopServer();
    backend.files.corrupt('runtime.json');
    const mark = backend.bark.mark();
    await backend.startServer({ expectUnhealthy: true });
    await waitFor(() => toAdmin(mark).length > 0, 'Meldung "Laufzeitdaten verworfen"');
    let sent = toAdmin(mark);
    assert.equal(sent.length, 1);
    assert.equal(sent[0].fields.title, 'Dashboard: Laufzeitdaten verworfen');
    assert.match(text(sent[0]), /^runtime\.json war nicht lesbar und liegt beiseite /);

    await backend.stopServer();
    await backend.startServer();
    const out = await run(); // ein voller Lauf versucht alles Vorgemerkte
    assert.ok(!says(out, 'PENDING_NOTIFIED'), out);
    sent = toAdmin(mark);
    assert.equal(sent.length, 1, `nach dem Neustart: ${sent.map((m) => m.fields.title).join(', ')}`);
  });
});
