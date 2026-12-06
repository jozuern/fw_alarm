// Neustart, hartes Ende und kaputte Zustandsdateien (Entwurf §6.3, §6.7):
// Ein geordneter Neustart verliert nichts, ein harter Abbruch liefert keinen
// Befehl zweimal aus, zählt keinen Relaisalarm doppelt und sendet keinen
// Alarm von selbst nach; die Start-Tabelle fällt auf die Vorfassung zurück
// (mit Rücksprung der Nummern) und sonst in den Notbetrieb. Nur Go.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import {
  STATUS_KEY, box, now, request, session, settle, sleep, startBackend, waitFor,
} from './harness.mjs';

const SLOW_KEY = 'slowkey00001';
const EMERGENCY_SENTENCE = 'Fehler: Notbetrieb – die Empfängerliste ist nicht lesbar, Änderungen sind gerade nicht möglich. '
  + 'Ausweg: Sicherung zurückspielen (server/README.md).';
const INTERRUPTED_TITLE = 'Dashboard: Versand unterbrochen';
const STAMP = /^\[\d{2}\.\d{2}\.\d{4} \d{2}:\d{2}\] /;

describe('Neustart und hartes Ende (nur Go)', () => {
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

  const ok = async (pending) => {
    const res = await pending;
    assert.equal(res.ok, true, JSON.stringify(res));
    return res;
  };
  const alarm = () => admin.post({ action: 'alarm', expect_demo: '0' });
  const stored = async (name) => (await backend.state.log()).filter((e) => e.event === name);
  const toAdmin = (mark, title) => backend.bark.to(STATUS_KEY, mark).filter((r) => r.fields.title === title);
  const restart = async () => {
    await backend.stopServer();
    await backend.startServer();
  };

  it('ein Neustart verliert nichts: Sitzung, Status der Box, Merker, ausgelieferter Befehl, Verlauf', async () => {
    await admin.addKey('Anna', 'annakey00001');
    await backend.runWatchdog();
    const t = now();
    await backend.state.setMarks({ demo_reminded_at: t - 100, mute_reminded_at: t - 200, weekly_report_at: t - 300 });
    assert.equal((await b.status({ uptime_s: '360000' })).text, 'OK\n');
    assert.equal((await b.status({ uptime_s: '360010', rssi: '-55', last_alarm: '30.11.2026 10:05:00', alarm_seq: '1' })).text,
      'OK\n');
    await ok(admin.post({ action: 'enqueue', type: 'TEST' }));
    assert.equal((await b.poll({ nonce: 'v1' })).kv.type, 'TEST');

    const before = {
      box: await backend.state.boxStatus(),
      marks: await backend.state.marks(),
      command: await backend.state.command(),
      recipients: await backend.state.recipients(),
      log: await backend.state.log(),
    };
    assert.ok(before.marks.last_run_at > 0, 'der Prüf-Lauf hat seinen Merker gesetzt');
    assert.equal(before.command.state, 'delivered');
    assert.equal(before.log.filter((e) => e.event === 'relay_alarm').length, 1);

    await restart();

    const st = await admin.get('status');
    assert.equal(st.http, 200, 'die Sitzung gilt weiter');
    assert.equal(st.status.rssi, '-55');
    assert.equal(st.command.state, 'delivered');
    assert.deepEqual(await backend.state.boxStatus(), before.box);
    assert.deepEqual(await backend.state.marks(), before.marks);
    assert.deepEqual(await backend.state.command(), before.command);
    assert.deepEqual(await backend.state.recipients(), before.recipients);
    const after = await backend.state.log();
    for (const entry of before.log) {
      assert.deepEqual(after.find((e) => e.uid === entry.uid), entry, `Verlauf: ${entry.event}`);
    }
    // Der ausgelieferte Befehl geht nicht noch einmal hinaus, derselbe Alarm
    // zählt nicht noch einmal.
    assert.equal((await b.poll({ nonce: 'v2' })).kv.type, 'NONE');
    assert.equal((await b.status({ uptime_s: '360070', rssi: '-56', last_alarm: '30.11.2026 10:05:00', alarm_seq: '1' })).text,
      'OK\n');
    assert.equal((await stored('relay_alarm')).length, 1);
  });

  it('Anhalten während "Alarm an alle" an einen langsamen Empfänger: er wird bedient, das Ergebnis steht im Verlauf', async () => {
    await admin.addKey('Langsam', SLOW_KEY);
    backend.bark.slowMs = 3000;
    const mark = backend.bark.mark();
    const running = alarm();
    const sent = await waitFor(() => backend.bark.to(SLOW_KEY, mark)[0], 'Alarm-Anfrage an den langsamen Empfänger');
    await backend.stopServer();
    // fw-alarm stop kam erst zurück, als Bark geantwortet hatte.
    assert.ok(Date.now() >= sent.t + backend.bark.slowMs - 50, `stop nach ${Date.now() - sent.t} ms zurück`);
    const res = await running;
    assert.equal(res.http, 200);
    assert.equal(res.ok, true, JSON.stringify(res));
    assert.equal(res.message, '1/1 Empfänger erreicht.');
    assert.equal(backend.bark.to(SLOW_KEY, mark).length, 1);

    const later = backend.bark.mark();
    await backend.startServer();
    const started = await stored('nas_alarm_started');
    const done = await stored('nas_alarm');
    assert.equal(started.length, 1);
    assert.equal(done.length, 1);
    assert.equal(done[0].ok, true);
    assert.equal(done[0].started_uid, started[0].uid);
    assert.equal((await stored('send_interrupted')).length, 0);
    await settle();
    assert.deepEqual(toAdmin(later, INTERRUPTED_TITLE), []);
    assert.deepEqual(backend.bark.to(SLOW_KEY, later), [], 'nichts nachgesendet');
  });

  it('hartes Ende nach einem Poll, der einen Befehl auslieferte: danach trägt ihn kein Poll mehr', async () => {
    await ok(admin.post({ action: 'enqueue', type: 'TEST' }));
    const first = await b.poll({ nonce: 'h1' });
    assert.equal(first.kv.type, 'TEST');
    await backend.hardKill();
    await backend.startServer();
    for (const nonce of ['h2', 'h3', 'h4']) {
      const r = await b.poll({ nonce, last_command_id: 0 });
      assert.equal(r.status, 200);
      assert.equal(r.kv.type, 'NONE', `Poll ${nonce}: ${r.text}`);
      assert.equal(r.kv.id, '0');
    }
    assert.equal((await admin.get('status')).command.state, 'delivered');
    assert.equal((await stored('delivered')).length, 1);
  });

  // Die Box ist bekannt (ihr letzter Status ist gesichert), dann kommt der
  // Push mit dem Alarm. Der Server antwortet darauf, bevor er etwas sichert
  // (vor der Antwort nur Flüchtiges). Zwei Wege, beide erzwungen:
  //   verloren:  Die flüchtigen Daten lassen sich nicht sichern
  //              (storage.fail('volatile')), dann hartes Ende - der Push
  //              samt Eintrag ist fort; der nächste Push der Box (sie meldet
  //              denselben Alarm weiter) verbucht ihn, genau einmal.
  //   gesichert: Der Eintrag steht im Verlauf, dann hartes Ende - der
  //              nächste Push verbucht ihn nicht noch einmal.
  const pushes = [['neue Firmware', (x) => (f) => x.status(f)], ['alte Firmware', (x) => (f) => x.oldStatus(f)]];
  for (const [firmware, push] of pushes) {
    for (const [when, lost] of [['bevor der Push gesichert ist', true], ['nach dem Sichern', false]]) {
      it(`hartes Ende ${when}: genau ein relay_alarm (${firmware})`, async () => {
        const send = push(b);
        const alarmFields = { last_alarm: '30.11.2026 10:05:00', ...(firmware === 'neue Firmware' ? { alarm_seq: '1' } : {}) };
        assert.equal((await send({ uptime_s: '360000' })).text, 'OK\n');
        assert.equal((await backend.state.boxStatus()).uptime_s, '360000', 'die Box ist bekannt und gesichert');
        if (lost) await backend.storage.fail('volatile');
        assert.equal((await send({ uptime_s: '360010', ...alarmFields })).text, 'OK\n');
        if (lost) {
          const onDisk = backend.files.read('runtime.json');
          assert.equal(onDisk.box.fields.find(([name]) => name === 'uptime_s')[1], '360000', 'der Push ist nicht gesichert');
          assert.equal((backend.files.read('history.jsonl') ?? []).some((e) => e.event === 'relay_alarm'), false,
            'der Eintrag ist nicht im Verlauf');
        } else {
          assert.equal((await stored('relay_alarm')).length, 1, 'gesichert vor dem Abbruch');
        }
        await backend.hardKill();
        if (lost) await backend.storage.repair('volatile');
        await backend.startServer();
        for (const uptime of ['360070', '360130']) {
          assert.equal((await send({ uptime_s: uptime, ...alarmFields })).text, 'OK\n');
        }
        const alarms = await stored('relay_alarm');
        assert.equal(alarms.length, 1, JSON.stringify(alarms));
        assert.equal(alarms[0].info, '30.11.2026 10:05:00');
        assert.equal(alarms[0].source, 'relay');
        assert.equal((await admin.log('alarm')).filter((e) => e.event === 'relay_alarm').length, 1);
      });
    }
  }

  it('hartes Ende während "Alarm an alle": "gestartet" steht da, nach dem Start send_interrupted und die Meldung, nichts erneut gesendet', async () => {
    await admin.addKey('Langsam', SLOW_KEY);
    backend.bark.slowMs = 5000;
    const mark = backend.bark.mark();
    const running = alarm().then((res) => ({ res }), (error) => ({ error }));
    await waitFor(() => backend.bark.to(SLOW_KEY, mark).length > 0, 'Alarm-Anfrage an den langsamen Empfänger');
    await backend.hardKill();
    const outcome = await running;
    assert.ok(outcome.error || !outcome.res.ok, `ohne Ergebnis: ${JSON.stringify(outcome.res)}`);
    const onDisk = backend.files.read('history.jsonl') ?? [];
    const started = onDisk.filter((e) => e.event === 'nas_alarm_started');
    assert.equal(started.length, 1, 'gestartet steht auf der Platte');
    assert.equal(onDisk.some((e) => e.event === 'nas_alarm'), false);

    const later = backend.bark.mark();
    await backend.startServer();
    const message = await waitFor(() => toAdmin(later, INTERRUPTED_TITLE)[0], 'Meldung "Versand unterbrochen"');
    assert.equal(message.fields.level !== 'critical', true);
    const body = message.fields.body.replace(STAMP, '');
    assert.match(body, /^Ein Alarm von \d{2}:\d{2} lief beim Neustart des Servers - Ergebnis unbekannt\. /);
    const interrupted = await stored('send_interrupted');
    assert.equal(interrupted.length, 1);
    assert.equal(interrupted[0].kind, 'nas_alarm');
    assert.equal(interrupted[0].started_at, started[0].log_at);
    assert.equal((await stored('nas_alarm')).length, 0, 'kein Ergebnis erfunden');
    assert.ok((await admin.log('alarm')).some((e) => e.event === 'send_interrupted'), 'im Verlauf des Dashboards');
    await sleep(1000);
    assert.deepEqual(backend.bark.to(SLOW_KEY, later), [], 'nichts erneut an den Empfänger');

    // Ein weiterer Neustart meldet denselben Versand nicht noch einmal.
    await restart();
    await settle();
    assert.equal(toAdmin(later, INTERRUPTED_TITLE).length, 1);
    assert.equal((await stored('send_interrupted')).length, 1);
    assert.deepEqual(backend.bark.to(SLOW_KEY, later), []);
  });

  it('Neuanfang mit leerem Datenordner: einmal "mit leerem Datenordner gestartet" an den Admin und ein Hinweis in health - ein Neustart danach nicht mehr', async () => {
    // reset() startete gerade auf leerem Datenordner; der Treiber nahm die Meldung aus der Attrappe.
    const fresh = backend.freshNotices();
    assert.ok(fresh.length >= 1, 'Meldung über den Neuanfang');
    const last = fresh.at(-1);
    assert.equal(last.key, STATUS_KEY);
    assert.equal(last.fields.title, 'Dashboard: mit leerem Datenordner gestartet');
    assert.match(last.fields.body, STAMP);
    assert.match(last.fields.body, /leeren Datenordner angefangen .*state_dir .*Sicherung zurueckspielen/);
    let h = await backend.health();
    assert.ok(h.hints.some((x) => x.startsWith('Gestartet mit leerem Datenordner')), h.text);

    const before = backend.freshNotices().length;
    const mark = backend.bark.mark();
    await restart();
    await settle();
    assert.equal(backend.freshNotices().length, before, 'kein Neuanfang beim Neustart');
    assert.deepEqual(toAdmin(mark, 'Dashboard: mit leerem Datenordner gestartet'), []);
    h = await backend.health();
    assert.equal(h.hints.some((x) => x.startsWith('Gestartet mit leerem Datenordner')), false, h.text);
  });

  it('ein zweites serve auf demselben Ordner endet mit Fehler und dem Satz über das andere Programm', async () => {
    const second = await backend.cli(['serve'], { timeoutMs: 15000 });
    assert.equal(second.code, 1, `${second.stdout}${second.stderr}`);
    assert.match(second.stderr, /anderes fw-alarm arbeitet schon in diesem Datenordner/);
    assert.equal((await admin.get('status')).http, 200, 'der erste läuft weiter');
    assert.equal((await backend.health()).state, 'normal');
  });

  it('kaputte Zustandsdatei: Rückfall mit Rücksprung, dann Notbetrieb', async () => {
    const anna = await admin.addKey('Anna', 'annakey00001');
    // Ein Befehl, ausgeliefert, aber nicht quittiert.
    await ok(admin.post({ action: 'enqueue', type: 'TEST' }));
    assert.equal((await b.poll({ nonce: 'r0' })).kv.type, 'TEST');
    await admin.addKey('Ben', 'benkey000001');
    // Der gesicherte Stand nach Ben (jede Änderung ist vor ihrer Antwort
    // gesichert) - er wird gleich die Vorfassung.
    const older = backend.files.text('state.json');
    const prev = JSON.parse(older);
    assert.deepEqual(prev.recipients.map((k) => k.label), ['Anna', 'Ben']);
    assert.equal(prev.commands.current.state, 'delivered');
    await admin.addKey('Carla', 'carlakey0001');
    await backend.stopServer();
    const cur = backend.files.read('state.json');
    assert.ok(prev.keys_version < cur.keys_version, 'die Vorfassung ist älter');
    const everId = Math.max(...cur.recipients.map((k) => k.id));
    // Beim geordneten Anhalten sichert der Server noch einmal (die Vorfassung
    // hält dann denselben Stand); hier wird sie der Stand davor (ohne Carla),
    // wie im Betrieb nach jeder Änderung.
    backend.files.remove('state.prev.json');
    backend.files.write('state.prev.json', older);

    // --- state.json kaputt: Start auf der Vorfassung, Nummern + 1000 ---
    backend.files.corrupt('state.json');
    let mark = backend.bark.mark();
    await backend.startServer({ expectUnhealthy: true });
    let h = await backend.health();
    assert.equal(h.state, 'normal', h.text);
    const list = await admin.keys();
    assert.deepEqual(list.keys.map((k) => [k.id, k.label]), prev.recipients.map((k) => [k.id, k.label]),
      'die Empfänger der Vorfassung');
    assert.equal(list.version, prev.keys_version + 1000);
    assert.ok(list.version > cur.keys_version);
    const poll1 = await b.poll({ nonce: 'r1' });
    assert.equal(poll1.kv.keys_version, String(prev.keys_version + 1000));
    assert.equal(poll1.kv.type, 'NONE', 'der abgebrochene Befehl geht nicht noch einmal hinaus');
    // Der ausgelieferte, nicht quittierte Befehl ist abgebrochen (die Box
    // könnte ihn sonst ein zweites Mal ausführen).
    const cancelledCmd = await backend.state.command();
    assert.equal(cancelledCmd.id, prev.commands.current.id);
    assert.equal(cancelledCmd.state, 'cancelled');
    assert.equal(cancelledCmd.cancelled_by, 'system');
    assert.equal(cancelledCmd.cancel_reason, 'Stand des Servers zurückgesetzt – nicht ausgeliefert.');
    assert.equal((await admin.get('status')).command.state, 'cancelled');
    // Die Befehlsnummer springt ebenfalls um 1000.
    await ok(admin.post({ action: 'enqueue', type: 'TEST' }));
    const poll2 = await b.poll({ nonce: 'r2' });
    assert.equal(poll2.kv.type, 'TEST');
    assert.equal(poll2.kv.id, String(prev.commands.next_id + 1000));
    assert.ok(Number(poll2.kv.id) > cur.commands.next_id);
    const history = await backend.state.log();
    assert.equal(history.filter((e) => e.event === 'cancelled' && e.command?.id === prev.commands.current.id).length, 1,
      'der Abbruch steht im Verlauf');
    assert.equal(history.filter((e) => e.event === 'state_rewound').length, 1);
    assert.equal(new Set(history.map((e) => e.uid)).size, history.length, 'kein Eintrag doppelt im Verlauf');
    assert.equal(history.filter((e) => e.event === 'key_added' && e.label === 'Carla').length, 1,
      'der Verlauf behält, was die verlorene Fassung tat');
    const rewound = await waitFor(() => toAdmin(mark, 'Dashboard: Stand zurueckgesetzt')[0], 'Meldung "Stand zurueckgesetzt"');
    assert.match(rewound.fields.body, STAMP);
    assert.ok(backend.files.list().some((name) => name.startsWith('state.corrupt-')), 'die kaputte Datei liegt beiseite');

    const dora = await admin.addKey('Dora', 'dorakey00001');
    assert.ok(dora.id >= prev.next_id + 1000, `id ${dora.id}, alte next_id ${prev.next_id}`);
    assert.ok(dora.id > everId);
    const changed = await admin.keys();
    assert.equal(changed.version, prev.keys_version + 1001);

    // Die Änderung von jetzt übersteht einen weiteren Neustart - ohne neuen
    // Rücksprung (der Start prüft start=normal, ruecksprung=false).
    mark = backend.bark.mark();
    await restart();
    const again = await admin.keys();
    assert.deepEqual(again.keys.map((k) => k.id), changed.keys.map((k) => k.id));
    assert.equal(again.version, changed.version);
    assert.equal((await stored('state_rewound')).length, 1);
    await settle();
    assert.deepEqual(toAdmin(mark, 'Dashboard: Stand zurueckgesetzt'), []);

    // --- beide Zustandsdateien kaputt: Notbetrieb ---
    await backend.stopServer();
    backend.files.corrupt('state.json');
    backend.files.corrupt('state.prev.json');
    mark = backend.bark.mark();
    await backend.startServer({ expectUnhealthy: true });
    h = await backend.health();
    assert.equal(h.code, 1, h.text);
    assert.equal(h.state, 'emergency');
    // Die Ursache aus dem Start steht im Hinweis - samt Ausweg ohne Sicherung bei einem Lesefehler.
    assert.ok(h.hints.some((x) => /^Notbetrieb – Ursache: .*state\.json.*Lesefehler \(Rechte, Platte\).*neu zu starten/.test(x)), h.text);

    const keysList = await admin.get('keys_list');
    assert.equal(keysList.ok, false);
    assert.equal(keysList.code, 'keys_corrupt');
    const poll = await b.poll({ nonce: 'e1' });
    assert.equal(poll.status, 200);
    assert.equal(poll.kv.keys_version, '0');
    const keys = await b.keys({ nonce: 'e2' });
    assert.equal(keys.status, 200);
    assert.equal(keys.kv.version, '0');
    assert.equal(keys.kv.count, '0');
    const link = await request(`${backend.base}/api/mute.php?${new URLSearchParams({ t: anna.mute_token, state: 'on' })}`);
    assert.equal(link.status, 500);

    const fresh = await session(backend);   // Anmelden geht
    assert.equal((await fresh.get('status')).http, 200);
    const add = await fresh.post({ action: 'keys_add', label: 'Emil', key: 'emilkey00001' });
    assert.equal(add.ok, false);
    assert.equal(add.message, EMERGENCY_SENTENCE);
    const notice = await waitFor(() => toAdmin(mark, 'Dashboard NOTBETRIEB')[0], 'Meldung "Dashboard NOTBETRIEB"');
    assert.match(notice.fields.body, STAMP);
    assert.match(notice.fields.body, /Ursache: .*state\.json/);
    assert.match(notice.fields.body, /Lesefehler \(Rechte, Platte\), Rechte bzw\. Platte reparieren und den Dienst neu starten/);
  });
});
