// Ablage der Go-Fassung: was gilt, wenn nichts gesichert werden kann
// (Entwurf §6.2, §7) – die Gegenstücke zu den Fällen in php-storage.test.mjs,
// die dort nur unter PHP gelten. Nur Go.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import { BACKEND_KIND, box, request, session, startBackend } from './harness.mjs';

describe('Ablage (nur Go)', { skip: BACKEND_KIND !== 'go' && 'nur Go' }, () => {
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

  const relayAlarms = async () => (await admin.log('alarm')).filter((e) => e.event === 'relay_alarm');

  describe('box-status.test.mjs', () => {
    // Gegenstück zu "lässt sich die Sperre des Datenordners nicht öffnen: HTTP
    // 500 …" und "lässt sich der Status nicht speichern: HTTP 500
    // WRITE_FAILED …": Der Push gilt im Speicher und wird mit 200 bestätigt
    // (Entwurf §7) – sonst ginge die Box in ihren Fehler-Backoff.
    it('Status wird angenommen, wenn nichts gesichert werden kann', async () => {
      await b.status();
      await backend.storage.fail('volatile');
      await backend.storage.fail('durable');
      try {
        const r = await b.status({ rssi: '-70', last_alarm: '17.11.2026 10:05:00', alarm_seq: '1' });
        assert.equal(r.status, 200);
        assert.equal(r.text, 'OK\n');
        assert.match(r.headers.get('content-type'), /^text\/plain/);
        let st = await admin.get('status');
        assert.equal(st.status.rssi, '-70', 'das Dashboard zeigt den Push');
        assert.equal(st.offline, false);
        // Der Relaisalarm steht im Verlauf (aus dem Speicher), obwohl nichts
        // gesichert ist.
        assert.deepEqual((await relayAlarms()).map((e) => e.info), ['17.11.2026 10:05:00']);

        const old = await b.oldStatus({ rssi: '-66', last_alarm: '17.11.2026 10:09:00' });
        assert.equal(old.status, 200);
        assert.equal(old.text, 'OK\n');
        st = await admin.get('status');
        assert.equal(st.status.rssi, '-66', 'auch die alte Firmware');
        assert.equal('alarm_seq' in st.status, false);
        assert.deepEqual((await relayAlarms()).map((e) => e.info), ['17.11.2026 10:09:00', '17.11.2026 10:05:00']);
      } finally {
        await backend.storage.repair('durable');
        await backend.storage.repair('volatile');
      }
      assert.equal((await b.status({ rssi: '-61' })).text, 'OK\n', 'danach geht es wieder');
      assert.equal((await backend.state.boxStatus()).rssi, '-61');
      // Gesichert landet jeder Alarm genau einmal im Verlauf.
      const saved = (await backend.state.log()).filter((e) => e.event === 'relay_alarm').map((e) => e.info);
      assert.deepEqual(saved, ['17.11.2026 10:05:00', '17.11.2026 10:09:00']);
    });
  });

  describe('box-poll-ack.test.mjs', () => {
    // Gegenstück zu PHPs Poll bei klemmendem Datenordner (je nach Ursache
    // HTTP 500 "ok=0" oder type=NONE): immer 200 type=NONE mit der
    // Listen-Version - ein Befehl geht nur hinaus, wenn "ausgeliefert"
    // gesichert ist (Entwurf §6.2, §7), sonst wartet er weiter. Auch die
    // Quittung bleibt 200 OK.
    it('Poll liefert ohne Speichern keinen Befehl aus', async () => {
      await admin.addKey('Anna', 'annakey00001');
      const version = (await admin.keys()).version;
      assert.ok(version >= 1);
      assert.equal((await admin.post({ action: 'enqueue', type: 'TEST' })).ok, true);
      const none = (nonce) => `ok=1\nnonce=${nonce}\nid=0\ntype=NONE\nkeys_version=${version}\n`;
      await backend.storage.fail('durable');
      try {
        for (const nonce of ['s1', 's2']) {
          const r = await b.poll({ nonce });
          assert.equal(r.status, 200);
          assert.equal(r.text, none(nonce));
          assert.match(r.headers.get('content-type'), /^text\/plain/);
        }
        assert.equal((await admin.get('status')).command.state, 'pending', 'der Befehl wartet weiter');
        const ack = await b.ack({ id: 1, result: 'executed' });
        assert.equal(ack.status, 200);
        assert.equal(ack.text, 'OK\n');
      } finally {
        await backend.storage.repair('durable');
      }
      assert.equal((await b.poll({ nonce: 's3' })).text, `ok=1\nnonce=s3\nid=1\ntype=TEST\nkeys_version=${version}\n`,
        'danach liefert der nächste Poll ihn aus');
      assert.equal((await b.poll({ nonce: 's4' })).text, none('s4'), 'und nur einmal');
      assert.equal((await admin.get('status')).command.state, 'delivered');
      const delivered = (await backend.state.log()).filter((e) => e.event === 'delivered');
      assert.equal(delivered.length, 1);
    });
  });

  describe('mute-link.test.mjs', () => {
    const ANNA_KEY = 'annakey00001';
    const STORAGE = 'ok=0\nerror=speichern fehlgeschlagen\n';
    // So meldet sich ein Browser, der eine Seite öffnet.
    const BROWSER = { accept: 'text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8' };
    let anna;
    beforeEach(async () => { anna = await admin.addKey('Anna', ANNA_KEY); });
    const muteUrl = (query) => `${backend.base}/api/mute.php?${new URLSearchParams(query)}`;
    const link = (state, token = anna.mute_token) => muteUrl({ t: token, state });
    const call = (state, headers = {}) => request(link(state), { headers });
    // Eine Seite für Menschen ohne Token und Bark-Key.
    function assertStoragePage(r) {
      assert.equal(r.status, 500);
      assert.match(r.headers.get('content-type'), /^text\/html/);
      assert.match(r.headers.get('cache-control'), /no-store/);
      assert.match(r.text, /^<!doctype html>/i);
      assert.match(r.text, /Nicht gespeichert/);
      assert.equal(r.text.includes(anna.mute_token), false);
      assert.equal(r.text.includes(ANNA_KEY), false);
    }
    // Wäre etwas gezählt worden, käme unter den nächsten 20 Fehlversuchen
    // schon ein 429.
    async function nothingCounted() {
      assert.equal(await backend.state.muteFailures(), 0);
      for (let i = 0; i < 20; i++) {
        assert.equal((await request(link('on', 'gibtesnicht12'))).status, 404, `Fehlversuch ${i + 1}`);
      }
      assert.equal((await request(link('on', 'gibtesnicht12'))).status, 429);
    }

    // Scheitert das Sichern, antwortet der Link wie PHP mute_storage_failed
    // (500, als Text und als Seite) - und keiner dieser Aufrufe zählt als
    // Fehlversuch, auch nicht in der Bremse, die nicht auf die Platte wartet.
    // (Hängt das Sichern statt zu scheitern: TestLinkDeadline in Go.)
    it('Kurzbefehl-Link ohne Speichern: 500, nichts gezählt', async () => {
      await backend.storage.fail('durable');
      try {
        // Immer "stumm": "laut" stimmt bei Anna schon und braucht kein Sichern.
        for (let i = 0; i < 5; i++) {
          const r = await call('on');
          assert.equal(r.status, 500);
          assert.equal(r.text, STORAGE);
          assert.match(r.headers.get('cache-control'), /no-store/);
        }
        assertStoragePage(await call('on', BROWSER));
        assert.equal(await backend.state.muteFailures(), 0);
      } finally {
        await backend.storage.repair('durable');
      }
      assert.equal((await admin.keys()).keys.find((k) => k.id === anna.id).muted, false);
      await nothingCounted();
      assert.equal((await call('on')).text, 'ok=1\nmuted=1\n', 'danach schaltet derselbe Link');
    });

    // Gegenstück zu "Liste samt Sicherung unlesbar: 500 'speichern
    // fehlgeschlagen' - und kein Fehlversuch" (php-storage): In Go heißt das
    // Notbetrieb (state.json und state.prev.json unlesbar). Statt die Dateien
    // zu löschen (in Go ein Neuanfang ohne Annas Token) kommt danach der
    // gesicherte Stand zurück - die Fehlversuche zählen dann wie in PHP.
    it('Notbetrieb: 500 "speichern fehlgeschlagen" - und kein Fehlversuch', async () => {
      await backend.stopServer();
      const saved = { state: backend.files.text('state.json'), prev: backend.files.text('state.prev.json') };
      backend.files.corrupt('state.json');
      if (saved.prev !== null) backend.files.corrupt('state.prev.json');
      await backend.startServer({ expectUnhealthy: true });
      assert.equal((await backend.health()).state, 'emergency', 'Notbetrieb');
      for (let i = 0; i < 5; i++) {
        const r = await call(i % 2 ? 'off' : 'on');
        assert.equal(r.status, 500);
        assert.equal(r.text, STORAGE);
        assert.match(r.headers.get('cache-control'), /no-store/);
      }
      assertStoragePage(await call('on', BROWSER));
      assert.equal(await backend.state.muteFailures(), 0);

      await backend.stopServer();
      backend.files.write('state.json', saved.state);
      if (saved.prev !== null) backend.files.write('state.prev.json', saved.prev);
      await backend.startServer();
      await nothingCounted();
      assert.equal((await call('on')).text, 'ok=1\nmuted=1\n', 'mit lesbarer Liste schaltet der Link wieder');
    });
  });

});
