// Probe-Sperre (send_guard_keys/send_guard_until, Entwurf §10): Solange sie
// gilt, sendet der Server an KEINEN Key außer den freigegebenen - Alarm,
// Entwarnung, Test-Push und Infos an Empfänger. Sie endet von selbst; eine
// Sperre mehr als 3 Stunden voraus nimmt der Server nicht an (die vorige
// Konfiguration gilt weiter). Nur Go - PHP kennt keine Probe-Sperre.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import { BACKEND_KIND, session, settle, startBackend, waitFor } from './harness.mjs';

describe('Probe-Sperre (nur Go)', { skip: BACKEND_KIND !== 'go' && 'nur Go' }, () => {
  let backend;
  let admin;
  before(async () => { backend = await startBackend(); });
  after(async () => { await backend?.stop(); });
  beforeEach(async () => {
    await backend.reset();
    admin = await session(backend);
  });

  const KEY_A = 'annakey00001';
  const KEY_B = 'benkey000001';
  const KEY_C = 'carlakey0001';
  const MUTE_MAX = 43200;            // mute_max_seconds ab Werk (12 h)
  const HELD = 'Probe-Sperre: nicht gesendet';
  const alarm = (fields = {}) => admin.post({ action: 'alarm', expect_demo: '0', ...fields });
  const entwarnung = (fields = {}) => admin.post({ action: 'false_alarm', expect_demo: '0', ...fields });
  const keysHit = (mark) => [...new Set(backend.bark.since(mark).map((r) => r.key))].sort();

  // Ortszeit des Servers (Europe/Berlin) in Minuten von jetzt an, so wie
  // send_guard_until sie verlangt: "JJJJ-MM-TT HH:MM".
  const local = new Intl.DateTimeFormat('en-GB', {
    timeZone: 'Europe/Berlin', year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
  });
  function guardTime(minutes) {
    const p = Object.fromEntries(local.formatToParts(new Date(Date.now() + minutes * 60000)).map((x) => [x.type, x.value]));
    return `${p.year}-${p.month}-${p.day} ${p.hour}:${p.minute}`;
  }
  const lockSentence = (until) => `Probe-Sperre aktiv bis ${until.slice(11)} – gesendet wurde nur an freigegebene Keys. `;

  // Drei Empfänger; Ben ist seit mehr als 12 h stumm (seine Stummschaltung
  // ist überfällig: Der Alarm zählt ihn als laut, danach wird er
  // zurückgeschaltet - mit der Info "wieder laut" an ihn).
  async function three() {
    const anna = await admin.addKey('Anna', KEY_A);
    const ben = await admin.addKey('Ben', KEY_B);
    const carla = await admin.addKey('Carla', KEY_C);
    assert.equal((await admin.post({ action: 'keys_mute', id: ben.id, muted: '1' })).ok, true);
    await backend.state.ageMute(ben.id, MUTE_MAX + 100);
    return { anna, ben, carla };
  }

  it('Probe-Sperre: Alarm an alle erreicht nur den freigegebenen Key', async () => {
    const { anna, ben, carla } = await three();
    const until = guardTime(30);
    await backend.configure({ send_guard_keys: [KEY_A], send_guard_until: until });
    const mark = backend.bark.mark();

    const res = await alarm();
    assert.equal(res.http, 200);
    assert.equal(res.ok, false, 'nicht alle erreicht');
    assert.equal(res.message, `${lockSentence(until)}1/3 Empfänger erreicht.`);
    assert.deepEqual(res.results.map((r) => [r.id, r.ok, r.http, r.err]),
      [[anna.id, true, 200, ''], [ben.id, false, 0, HELD], [carla.id, false, 0, HELD]]);
    // Ben wird zurückgeschaltet - seine Info "wieder laut" hält die Sperre ebenso zurück.
    await waitFor(async () => (await admin.log('keys')).find((e) => e.event === 'key_unmuted' && e.source === 'auto'),
      'automatische Rückschaltung');
    assert.equal((await backend.state.recipient(ben.id)).muted, false);

    const clear = await entwarnung();
    assert.equal(clear.http, 200);
    assert.equal(clear.ok, false);
    assert.equal(clear.message, `${lockSentence(until)}Entwarnung an 1/3 Empfänger zugestellt.`);
    assert.deepEqual(clear.results.filter((r) => !r.ok).map((r) => [r.id, r.err]), [[ben.id, HELD], [carla.id, HELD]]);

    const test = await admin.post({ action: 'keys_test', id: carla.id });
    assert.equal(test.ok, false);
    assert.equal(test.message, `${lockSentence(until)}Test-Push an „Carla“ FEHLGESCHLAGEN (${HELD}).`);
    assert.equal((await admin.post({ action: 'keys_test', id: anna.id })).ok, true, 'an den freigegebenen geht er');

    await settle();
    assert.deepEqual(keysHit(mark), [KEY_A], 'nichts an einen anderen Key');
    const toAnna = backend.bark.since(mark).map((r) => r.fields.level);
    assert.deepEqual(toAnna, ['critical', 'critical', 'active'], 'Alarm, Entwarnung, Test-Push an Anna');
  });

  it('abgelaufene Probe-Sperre: alles geht wieder', async () => {
    const { ben, carla } = await three();
    await backend.configure({ send_guard_keys: [KEY_A], send_guard_until: guardTime(-1) });
    const mark = backend.bark.mark();
    const res = await alarm();
    assert.equal(res.ok, true, JSON.stringify(res));
    assert.equal(res.message, '3/3 Empfänger erreicht.');
    const clear = await entwarnung({ only_ids: `${ben.id},${carla.id}` });
    assert.equal(clear.ok, true, JSON.stringify(clear));
    assert.equal(clear.message, 'Nachsendung: Entwarnung an 2/2 Empfänger zugestellt.');
    assert.equal((await admin.post({ action: 'keys_test', id: carla.id })).ok, true);
    await waitFor(() => backend.bark.since(mark).find((r) => r.key === KEY_B && r.fields.title === 'Alarmton wieder LAUT'),
      'Info "wieder laut" an Ben');
    assert.deepEqual(keysHit(mark), [KEY_A, KEY_B, KEY_C].sort());
  });

  it('eine Probe-Sperre von mehr als 3 Stunden wird nicht angenommen', async () => {
    await three();
    const h = await backend.writeRawConfig(backend.configText({ send_guard_keys: [KEY_A], send_guard_until: guardTime(4 * 60) }));
    assert.equal(h.config_ok, '0', 'die Konfiguration gilt als fehlerhaft');
    // Es gilt die vorige Fassung - ohne Sperre.
    admin = await session(backend);
    const mark = backend.bark.mark();
    const res = await alarm();
    assert.equal(res.ok, true, JSON.stringify(res));
    assert.equal(res.message, '3/3 Empfänger erreicht.');
    assert.deepEqual(keysHit(mark), [KEY_A, KEY_B, KEY_C].sort());
  });
});
