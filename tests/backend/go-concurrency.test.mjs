// Viele Anfragen zugleich (Entwurf §6.2): Befehle höchstens einmal, die
// Bremse der Anmeldung zählt gleichzeitige Versuche richtig, gleichzeitige
// Änderungen gehen nicht verloren, und keine Antwort wartet auf Bark. Unter
// PHP lässt sich das nicht prüfen (der Test-Server von PHP bedient nur eine
// Anfrage zugleich, README). Nur Go.
import assert from 'node:assert/strict';
import net from 'node:net';
import { after, before, beforeEach, describe, it } from 'node:test';
import {
  ADMIN, BACKEND_KIND, STATUS_KEY, box, rawLogin, request, session, sleep, startBackend, waitFor,
} from './harness.mjs';

const FAILED = 'Login fehlgeschlagen.';
const SLOW_KEY = 'slowkey00001';
const ANNA_KEY = 'annakey00001';
const INFO_TITLE = 'Alarmton wieder LAUT';
const MUTE_MAX = 43200;   // Standard: nach 12 Std wieder laut
const QUICK_MS = 1000;    // so schnell muss jede Antwort hier kommen

// Wie lange fn braucht; liefert { ms, value }.
async function timed(fn) {
  const start = performance.now();
  const value = await fn();
  return { ms: performance.now() - start, value };
}

describe('Viele Anfragen zugleich (nur Go)', { skip: BACKEND_KIND !== 'go' && 'nur Go' }, () => {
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
  const linkOf = (entry, state) => `${backend.base}/api/mute.php?${new URLSearchParams({ t: entry.mute_token, state })}`;
  const events = async (name) => (await backend.state.log()).filter((e) => e.event === name);
  // Ein Alarm an den langsamen Empfänger läuft: Er ist gestartet und die
  // Anfrage an Bark ist da (die Antwort kommt erst nach slowMs). Liefert
  // { result, settled }: result = die Antwort des Alarms (Promise), settled =
  // ob sie schon da ist. Bewusst KEIN Promise als Rückgabe – eine
  // async-Funktion, die ein Promise liefert, übernähme es, und
  // "await alarmRunning()" wartete dann das Ende des Alarms ab.
  async function alarmRunning() {
    const mark = backend.bark.mark();
    const run = { settled: false };
    run.result = alarm().finally(() => { run.settled = true; });
    await waitFor(() => run.settled || backend.bark.to(SLOW_KEY, mark).length > 0,
      'Alarm-Anfrage an den langsamen Empfänger');
    // (Die Meldung erst bilden, wenn er schon fertig ist - ein await im
    // Meldungstext wartete sonst immer das Ende des Alarms ab.)
    if (run.settled) assert.fail(`der Alarm ist schon beantwortet: ${JSON.stringify(await run.result)}`);
    return run;
  }

  it('20 Polls zugleich, ein wartender Befehl: genau eine Antwort trägt ihn, alle 200', async () => {
    await ok(admin.post({ action: 'enqueue', type: 'TEST' }));
    const answers = await Promise.all(Array.from({ length: 20 }, (_, i) => b.poll({ nonce: `p${i}` })));
    for (const [i, r] of answers.entries()) {
      assert.equal(r.status, 200, `Poll ${i}: ${r.text}`);
      assert.equal(r.kv.ok, '1');
      assert.equal(r.kv.nonce, `p${i}`, 'Nonce gespiegelt');
    }
    const carrying = answers.filter((r) => r.kv.type === 'TEST');
    assert.equal(carrying.length, 1, answers.map((r) => r.kv.type).join(','));
    assert.equal(carrying[0].kv.id, '1');
    assert.equal(answers.filter((r) => r.kv.type === 'NONE').length, 19);
    assert.equal((await b.poll({ nonce: 'danach' })).kv.type, 'NONE', 'auch danach nicht noch einmal');
    assert.equal((await events('delivered')).length, 1);
    assert.equal((await admin.get('status')).command.state, 'delivered');
  });

  it('30 falsche Anmeldungen zugleich bei login_max_failures 8: höchstens 8 "Login fehlgeschlagen.", der Rest 429 oder 503', async () => {
    await backend.configure({ login_max_failures: 8 });
    const answers = await Promise.all(Array.from({ length: 30 }, (_, i) => rawLogin(backend, ADMIN.user, `falsch${i}`)));
    const failed = answers.filter((r) => r.status === 200);
    for (const r of failed) assert.ok(r.text.includes(FAILED), r.text.slice(0, 200));
    assert.ok(failed.length >= 1 && failed.length <= 8, `${failed.length} Antworten "${FAILED}"`);
    const rest = answers.filter((r) => r.status !== 200);
    for (const r of rest) assert.ok([429, 503].includes(r.status), `Status ${r.status}`);
    assert.equal(failed.length + rest.length, 30);
    for (const r of answers) assert.equal((r.headers.getSetCookie?.() ?? []).some((c) => c.startsWith('boss925_dashboard=')), false);
  });

  it('10 keys_add zugleich: 10 Einträge, 10 verschiedene ids und Tokens, Version + 10', async () => {
    const before = await backend.state.listVersion();
    const answers = await Promise.all(Array.from({ length: 10 }, (_, i) => admin.post({
      action: 'keys_add', label: `Person ${i}`, key: `parallel${String(i).padStart(4, '0')}`,
    })));
    for (const res of answers) assert.equal(res.ok, true, JSON.stringify(res));
    const { keys } = await admin.keys();
    assert.equal(keys.length, 10);
    assert.equal(new Set(keys.map((k) => k.id)).size, 10, 'ids verschieden');
    assert.equal(new Set(keys.map((k) => k.mute_token)).size, 10, 'Tokens verschieden');
    assert.deepEqual(keys.map((k) => k.label).sort(), Array.from({ length: 10 }, (_, i) => `Person ${i}`).sort());
    assert.equal(await backend.state.listVersion(), before + 10);
    const stored = await backend.state.recipients();
    assert.equal(stored.keys.length, 10, 'auch gesichert');
    assert.equal((await events('key_added')).length, 10);
  });

  it('10 Kurzbefehl-Aufrufe "stumm" zugleich für einen Empfänger: ein key_muted, Version + 1', async () => {
    const anna = await admin.addKey('Anna', ANNA_KEY);
    const before = await backend.state.listVersion();
    const answers = await Promise.all(Array.from({ length: 10 }, () => request(linkOf(anna, 'on'))));
    for (const r of answers) {
      assert.equal(r.status, 200);
      assert.equal(r.text, 'ok=1\nmuted=1\n');
    }
    assert.equal((await events('key_muted')).length, 1);
    assert.equal(await backend.state.listVersion(), before + 1);
    assert.equal((await backend.state.recipient(anna.id)).muted, true);
  });

  it('Status-Push alle 20 ms während "Alarm an alle" an einen langsamen Empfänger: jede Antwort 200 in unter 1 s', async () => {
    await admin.addKey('Langsam', SLOW_KEY);
    backend.bark.slowMs = 3000;
    const run = await alarmRunning();
    const pushes = [];
    for (let i = 0; !run.settled; i++) {
      pushes.push(timed(() => b.status({ uptime_s: String(360000 + i), rssi: String(-60 - (i % 10)) })));
      await sleep(20);
    }
    const res = await run.result;
    assert.equal(res.ok, true, JSON.stringify(res));
    assert.equal(res.message, '1/1 Empfänger erreicht.');
    const results = await Promise.all(pushes);
    assert.ok(results.length >= 20, `nur ${results.length} Pushs während des Alarms`);
    for (const [i, { ms, value }] of results.entries()) {
      assert.equal(value.status, 200, `Push ${i}`);
      assert.equal(value.text, 'OK\n');
      assert.ok(ms < QUICK_MS, `Push ${i} brauchte ${Math.round(ms)} ms`);
    }
  });

  it('200 status-Abfragen des Dashboards zugleich: alle 200', async () => {
    await b.status();
    const answers = await Promise.all(Array.from({ length: 200 }, () => admin.get('status')));
    for (const [i, res] of answers.entries()) {
      assert.equal(res.http, 200, `Abfrage ${i}: ${JSON.stringify(res).slice(0, 200)}`);
      assert.equal(res.ok, true);
      assert.equal(res.status.device_id, 'fw-box-1');
    }
  });

  // Speicher für Rümpfe (Prüfung C-1): Jeder Rumpf wird vor jeder Prüfung
  // gelesen. 400 Verbindungen kündigen 64 kB an, senden ein Byte weniger und
  // schweigen - über die ersten 8 kB hinaus ist Platz für etwa 290; wer
  // keinen bekommt, erhält sofort 503. Die kleinen Anfragen von Box und
  // Dashboard kommen trotzdem durch.
  it('400 festgehaltene 64-kB-Rümpfe: Status, Poll und Liste der Box und "Alarm an alle" kommen durch', async () => {
    await admin.addKey('Anna', ANNA_KEY);
    const url = new URL(backend.base);
    const head = 'POST /api/status.php HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-www-form-urlencoded\r\n'
      + 'Content-Length: 65536\r\n\r\n';
    const body = 'a='.padEnd(65535, 'x');
    const socks = [];
    const firstLines = [];
    try {
      for (let i = 0; i < 400; i++) {
        const sock = net.connect(Number(url.port), url.hostname);
        sock.on('error', () => {});
        sock.once('data', (d) => firstLines.push(String(d).split('\r\n')[0]));
        sock.write(head + body);
        socks.push(sock);
      }
      await waitFor(() => firstLines.filter((l) => l.startsWith('HTTP/1.1 503')).length >= 100,
        '503 für die, die keinen Platz bekommen', 10000);
      for (const [name, call, want] of [
        ['Status-Push', () => b.status(), (r) => r.text === 'OK\n'],
        ['Status-Push (alte Firmware)', () => b.oldStatus(), (r) => r.text === 'OK\n'],
        ['Poll', () => b.poll(), (r) => r.status === 200 && r.text.startsWith('ok=1')],
        ['Liste', () => b.keys(), (r) => r.status === 200 && r.text.startsWith('ok=1')],
      ]) {
        const { ms, value } = await timed(call);
        assert.ok(want(value), `${name}: ${value.status} ${value.text.slice(0, 80)}`);
        assert.ok(ms < 2 * QUICK_MS, `${name} brauchte ${Math.round(ms)} ms`);
      }
      const res = await alarm();
      assert.equal(res.ok, true, JSON.stringify(res));
      assert.equal(res.message, '1/1 Empfänger erreicht.');
    } finally {
      for (const sock of socks) sock.destroy();
    }
  });

  // Nachprüfung zu C-1: Angekündigte Längen belegen nichts, und die ersten
  // 8 kB eines Rumpfs liest der Server ohne den Speicher für Rümpfe. Ist der
  // voll (400 festgehaltene 64-kB-Rümpfe) und warten dazu 1000 Verbindungen
  // mit angekündigten 8 kB, 200 mit 64 kB, 100 chunked und 300 mit ein paar
  // Bytes (füllten früher die Krümel), ohne ein Byte zu senden, kommen Box
  // und "Alarm an alle" trotzdem sofort durch.
  it('voller Speicher für Rümpfe plus 1600 angekündigte Rümpfe ohne Daten: Box und "Alarm an alle" kommen sofort durch', async () => {
    await admin.addKey('Anna', ANNA_KEY);
    const url = new URL(backend.base);
    const head = (extra) => 'POST /api/status.php HTTP/1.1\r\nHost: x\r\n'
      + `Content-Type: application/x-www-form-urlencoded\r\n${extra}\r\n`;
    const socks = [];
    const firstLines = [];
    const open = (data) => {
      const sock = net.connect(Number(url.port), url.hostname);
      sock.on('error', () => {});
      sock.once('data', (d) => firstLines.push(String(d).split('\r\n')[0]));
      sock.write(data);
      socks.push(sock);
    };
    try {
      for (let i = 0; i < 400; i++) open(head('Content-Length: 65536\r\n') + 'a='.padEnd(65535, 'x'));
      await waitFor(() => firstLines.filter((l) => l.startsWith('HTTP/1.1 503')).length >= 100,
        '503 für die, die keinen Platz bekommen', 10000);
      for (let i = 0; i < 1000; i++) open(head('Content-Length: 8192\r\n'));
      for (let i = 0; i < 200; i++) open(head('Content-Length: 65536\r\n'));
      for (let i = 0; i < 100; i++) open(head('Transfer-Encoding: chunked\r\n'));
      await sleep(500);
      for (let i = 0; i < 200; i++) open(head('Content-Length: 60\r\n'));
      for (let i = 0; i < 100; i++) open(head('Content-Length: 1\r\n'));
      await sleep(1500);
      for (const [name, call, want] of [
        ['Status-Push', () => b.status(), (r) => r.text === 'OK\n'],
        ['Status-Push (alte Firmware)', () => b.oldStatus(), (r) => r.text === 'OK\n'],
        ['Poll', () => b.poll(), (r) => r.status === 200 && r.text.startsWith('ok=1')],
        ['Liste', () => b.keys(), (r) => r.status === 200 && r.text.startsWith('ok=1')],
      ]) {
        const { ms, value } = await timed(call);
        assert.ok(want(value), `${name}: ${value.status} ${value.text.slice(0, 80)}`);
        assert.ok(ms < QUICK_MS, `${name} brauchte ${Math.round(ms)} ms`);
      }
      const { ms, value: res } = await timed(alarm);
      assert.equal(res.ok, true, JSON.stringify(res));
      assert.equal(res.message, '1/1 Empfänger erreicht.');
      assert.ok(ms < QUICK_MS, `"Alarm an alle" brauchte ${Math.round(ms)} ms`);
      assert.equal(backend.bark.to(ANNA_KEY).length, 1, 'Alarm bei der Bark-Attrappe');
    } finally {
      for (const sock of socks) sock.destroy();
    }
  });

  describe('Antworten warten nie auf Bark', () => {
    let slow;
    let anna;
    beforeEach(async () => {
      slow = await admin.addKey('Langsam', SLOW_KEY);
      anna = await admin.addKey('Anna', ANNA_KEY);
      backend.bark.slowMs = 4000;
    });
    // Der langsame Empfänger ist seit mehr als 12 Std stumm: Die nächste
    // Anfrage, die zurückschaltet, schickt ihm danach die Info "wieder laut".
    const overdue = async () => {
      await ok(admin.post({ action: 'keys_mute', id: slow.id, muted: '1' }));
      await backend.state.ageMute(slow.id, MUTE_MAX + 100);
    };
    // Jeder Aufruf schaltet selbst zurück (ohne Prüf-Läufe tut es sonst
    // niemand): Seine Antwort zeigt schon die neue Listen-Version v.
    const calls = {
      'Poll der Box': async (v) => {
        const r = await b.poll({ nonce: 'x1' });
        assert.equal(r.kv.type, 'NONE');
        assert.equal(r.kv.keys_version, String(v), 'zurückgeschaltet und gesichert vor der Antwort');
        return r;
      },
      'api/keys.php': async (v) => {
        const r = await b.keys({ nonce: 'x2' });
        assert.equal(r.kv.version, String(v), 'zurückgeschaltet und gesichert vor der Antwort');
        assert.equal(r.kv.count, '2');
        assert.equal(r.kv.muted0, '0', 'schon laut ausgeliefert');
        return r;
      },
      'Kurzbefehl-Link': async () => {
        const r = await request(linkOf(anna, 'off'));
        assert.equal(r.text, 'ok=1\nmuted=0\n');
        return r;
      },
    };
    // Was "die Info kommt danach" von außen beweist: Die Antwort kam in unter
    // 1 s, die Attrappe antwortet dem langsamen Empfänger erst nach 4 s – die
    // Antwort hat also nicht auf Barks Antwort gewartet; und die Info kommt
    // überhaupt an (nebenher, nach dem Zurückschalten). NICHT beweisbar von
    // außen: ob die Anfrage an Bark erst nach der Antwort abging (die
    // Attrappe merkt sich den Eingang, nicht das Ende) – das hält in Go
    // TestExpireMessagesAfterUpdate (internal/mutes) fest.
    for (const [name, call] of Object.entries(calls)) {
      it(`überfällige Stummschaltung: ${name} antwortet in unter 1 s, die Info "wieder laut" kommt danach`, async () => {
        await overdue();
        const version = await backend.state.listVersion() + 1;
        const mark = backend.bark.mark();
        const { ms, value } = await timed(() => call(version));
        assert.equal(value.status, 200, value.text);
        assert.ok(ms < QUICK_MS, `${name} brauchte ${Math.round(ms)} ms`);
        const info = await waitFor(() => backend.bark.to(SLOW_KEY, mark).find((r) => r.fields.title === INFO_TITLE),
          'Info "wieder laut"', 10000);
        assert.equal(info.fields.level, 'passive');
        assert.equal((await backend.state.recipient(slow.id)).muted, false);
        assert.equal(await backend.state.listVersion(), version);
      });
    }

    // Meldungen an den Admin aus Anfragen der Box und des Kurzbefehls: Der
    // Status-Key antwortet erst nach 4 s - die Antwort darf darauf nicht warten.
    const slowAdmin = () => {
      backend.bark.respond = (r) => (r.key === STATUS_KEY ? { status: 200, delayMs: 4000 } : null);
    };
    const notifyOn = async (type) => {
      assert.equal((await admin.post({ action: 'notify_set', type, key: 'enabled', value: '1' })).ok, true);
    };

    it('Status-Push nach einem Absturz mit eingeschaltetem box_restart: "OK" in unter 1 s, die Meldung kommt danach', async () => {
      await notifyOn('box_restart');
      await b.status({ uptime_s: '5000' });
      await backend.state.ageBoxStatus(100);
      slowAdmin();
      for (const [name, push] of [['neue Firmware', (f) => b.status(f)], ['alte Firmware', (f) => b.oldStatus(f)]]) {
        const mark = backend.bark.mark();
        const { ms, value } = await timed(() => push({ uptime_s: '20', reset_reason: 'panic' }));
        assert.equal(value.text, 'OK\n', name);
        assert.ok(ms < QUICK_MS, `${name}: Status-Push brauchte ${Math.round(ms)} ms`);
        await waitFor(() => backend.bark.to(STATUS_KEY, mark).find((r) => r.fields.title === 'Alarm-Box neu gestartet'),
          `${name}: Meldung "neu gestartet"`, 10000);
        // Für die nächste Runde: wieder eine lange laufende Box.
        await push({ uptime_s: '5000' });
        await backend.state.ageBoxStatus(100);
      }
    });

    it('Kurzbefehl-Link mit eingeschaltetem mute_changed: Antwort in unter 1 s, die Meldung kommt danach', async () => {
      await notifyOn('mute_changed');
      slowAdmin();
      const mark = backend.bark.mark();
      const { ms, value } = await timed(() => request(linkOf(anna, 'on')));
      assert.equal(value.text, 'ok=1\nmuted=1\n');
      assert.ok(ms < QUICK_MS, `Kurzbefehl-Link brauchte ${Math.round(ms)} ms`);
      await waitFor(() => backend.bark.to(STATUS_KEY, mark).length > 0, 'Meldung an den Admin', 10000);
    });

    it('während "Alarm an alle" an einen langsamen Empfänger antwortet keys_add in unter 1 s', async () => {
      const run = await alarmRunning();
      const { ms, value } = await timed(() => admin.post({ action: 'keys_add', label: 'Neu', key: 'neukey000001' }));
      assert.equal(run.settled, false, 'keys_add kam zurück, während der Alarm noch lief');
      assert.equal(value.ok, true, JSON.stringify(value));
      assert.ok(ms < QUICK_MS, `keys_add brauchte ${Math.round(ms)} ms`);
      const res = await run.result;
      assert.equal(res.ok, true, JSON.stringify(res));
      assert.equal(res.message, '2/2 Empfänger erreicht.');
    });
  });
});
