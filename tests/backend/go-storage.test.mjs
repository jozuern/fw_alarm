// Ablage der Go-Fassung: was gilt, wenn nichts gesichert werden kann
// (Entwurf §6.2, §7) – die Gegenstücke zu den Fällen in php-storage.test.mjs,
// die dort nur unter PHP gelten. Nur Go.
import assert from 'node:assert/strict';
import { statSync } from 'node:fs';
import { after, before, beforeEach, describe, it } from 'node:test';
import {
  BACKEND_KIND, WATCHER_TOKEN, box, now, postForm, request, session, settle, sha256, startBackend, waitFor,
} from './harness.mjs';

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

    // Der Poll ist der Takt der Box (alle paar Sekunden): Bringt er nichts
    // Neues, schreibt der Server keine Datei - sonst nutzte er die Platte im
    // Sekundentakt ab und ein klemmendes Sichern hielte jeden Poll auf.
    it('ein Poll ohne Neues sichert nichts', async () => {
      await admin.addKey('Anna', 'annakey00001');
      assert.equal((await admin.post({ action: 'enqueue', type: 'TEST' })).ok, true);
      assert.equal((await b.poll()).kv.type, 'TEST');
      assert.equal((await b.ack({ id: 1, result: 'executed' })).text, 'OK\n');
      await backend.state.listVersion();   // alles gesichert
      await settle();
      const snapshot = () => new Map(backend.files.list()
        .filter((name) => !name.endsWith('.tmp'))
        .map((name) => {
          const st = statSync(backend.files.path(name));
          return [name, st.isFile() ? `${st.mtimeMs}:${st.size}` : 'Ordner'];
        }));
      const before = snapshot();
      for (let i = 0; i < 20; i++) {
        const r = await b.poll({ nonce: `q${i}`, last_command_id: 1 });
        assert.equal(r.kv.type, 'NONE');
      }
      await settle();
      assert.deepEqual(snapshot(), before, 'keine Datei geschrieben');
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

  describe('alarm-send.test.mjs', () => {
    const KEY_A = 'annakey00001';
    const KEY_B = 'benkey000001';
    const NOT_KEY = 'startkey0001';    // Not-Liste (bark_keys_alarm) des Prüfstands
    const ALARM_TITLE = 'FEUERWEHR-ALARM (manuell)';
    const ALARM_BODY = 'Manuelle Alarmierung ueber das Dashboard!';
    const alarm = (who = admin) => who.post({ action: 'alarm', expect_demo: '0' });
    const keysHit = (mark) => [...new Set(backend.bark.since(mark).map((r) => r.key))].sort();
    // Die Felder eines lauten Alarms ohne den Text.
    const ALARM_FIELDS = { title: ALARM_TITLE, sound: 'alarm_fw', level: 'critical', volume: '10', call: '1' };
    // Zeitstempel im Bark-Text: "[TT.MM.JJJJ HH:MM]" in der Zeitzone des Servers.
    const clock = new Intl.DateTimeFormat('en-GB', {
      timeZone: 'Europe/Berlin', year: 'numeric', month: '2-digit', day: '2-digit',
      hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
    });
    function stamp(ts) {
      const p = Object.fromEntries(clock.formatToParts(new Date(ts * 1000)).map((x) => [x.type, x.value]));
      return `[${p.day}.${p.month}.${p.year} ${p.hour}:${p.minute}]`;
    }
    // Genau EINE Anfrage an jeden dieser Keys, mit den Feldern des Alarms und
    // dem Text mit Zeitstempel (zwischen started_at und dem Stempeln kann die
    // Minute umspringen - beides gilt); sonst nichts.
    function assertAlarmTo(keys, mark, res) {
      const sent = backend.bark.since(mark);
      assert.equal(sent.length, keys.length, `genau ${keys.length} Anfragen`);
      for (const key of keys) {
        const got = sent.filter((r) => r.key === key);
        assert.equal(got.length, 1, `genau eine Meldung an ${key}`);
        assert.equal(got[0].method, 'POST');
        const { body, ...rest } = Object.fromEntries(Object.entries(got[0].fields).map(([k, v]) => [k, String(v)]));
        assert.deepEqual(rest, ALARM_FIELDS, `Felder an ${key}`);
        const allowed = [res.started_at, res.started_at + 5].map((t) => `${stamp(t)} ${ALARM_BODY}`);
        assert.ok(allowed.includes(body), `Text "${body}" - erwartet "${allowed[0]}"`);
      }
    }
    // In den Notbetrieb: Server anhalten, Zustand und Vorfassung unlesbar
    // machen, prepare (etwa die Not-Kopie ändern), mit dem Rest neu starten;
    // liefert eine frische Anmeldung.
    async function emergency(prepare = () => {}) {
      await backend.stopServer();
      backend.files.corrupt('state.json');
      if (backend.files.exists('state.prev.json')) backend.files.corrupt('state.prev.json');
      prepare();
      await backend.startServer({ expectUnhealthy: true });
      assert.equal((await backend.health()).state, 'emergency', 'Notbetrieb');
      return session(backend);
    }

    // Gegenstück zu "der Alarm geht auch raus, wenn ..." (php-storage,
    // alarm-send): In Go sind das die drei Teile der Ablage zugleich - der
    // Alarm braucht kein Sichern (Entwurf §6.2).
    it('der Alarm geht raus, wenn nichts gesichert werden kann', async () => {
      await admin.addKey('Anna', KEY_A);
      await admin.addKey('Ben', KEY_B);
      await backend.storage.fail('durable');
      await backend.storage.fail('volatile');
      await backend.storage.fail('history');
      try {
        const mark = backend.bark.mark();
        const res = await alarm();
        assert.equal(res.http, 200);
        assert.equal(res.ok, true, JSON.stringify(res));
        assert.equal(res.message, '2/2 Empfänger erreicht.');
        assertAlarmTo([KEY_A, KEY_B], mark, res);
      } finally {
        await backend.storage.repair('history');
        await backend.storage.repair('volatile');
        await backend.storage.repair('durable');
      }
    });

    // Gegenstück zu "Liste UND Sicherung unlesbar: ebenfalls die Not-Liste"
    // (php-storage): Davor liegt in Go die Not-Kopie, die der Server selbst
    // aktuell hält; erst ohne sie gilt die Not-Liste der Konfiguration.
    it('Notbetrieb: Alarm geht an die Not-Kopie, ohne sie an die Not-Liste', async () => {
      await admin.addKey('Anna', KEY_A);
      await admin.addKey('Ben', KEY_B);
      let who = await emergency();
      assert.equal(backend.files.exists('recipients.rescue.json'), true, 'die Not-Kopie liegt da');
      let mark = backend.bark.mark();
      let res = await alarm(who);
      assert.equal(res.http, 200);
      assert.equal(res.ok, true, JSON.stringify(res));
      assert.equal(res.message, '2/2 Empfänger erreicht.');
      assert.deepEqual(res.results.map((r) => [r.label, r.key, r.ok]), [['Anna', 'anna...', true], ['Ben', 'benk...', true]]);
      assertAlarmTo([KEY_A, KEY_B], mark, res);

      who = await emergency(() => backend.files.remove('recipients.rescue.json'));
      mark = backend.bark.mark();
      res = await alarm(who);
      assert.equal(res.http, 200);
      assert.equal(res.ok, true, JSON.stringify(res));
      assert.equal(res.message,
        `1/1 Empfänger erreicht. ACHTUNG: Fallback-Liste aus ${backend.words.configFile} verwendet, die Dashboard-Liste ist leer!`);
      assert.deepEqual(res.results.map((r) => [r.id, r.label, r.key]), [[0, '', 'star...']]);
      assertAlarmTo([NOT_KEY], mark, res);
      assert.deepEqual(keysHit(mark), [NOT_KEY]);
    });

    // Die Not-Kopie wird bei jedem Start außerhalb des Notbetriebs neu
    // geschrieben: Eine fehlende Kopie bliebe sonst unbemerkt, und erst der
    // Notbetrieb zeigte, dass der Alarm nur noch die Not-Liste hat.
    it('eine verlorene Not-Kopie ist nach dem nächsten Start wieder da', async () => {
      await admin.addKey('Anna', KEY_A);
      await admin.addKey('Ben', KEY_B);
      await backend.stopServer();
      backend.files.remove('recipients.rescue.json');
      await backend.startServer();
      await waitFor(() => backend.files.exists('recipients.rescue.json'), 'Not-Kopie neu geschrieben');
      assert.deepEqual(backend.files.read('recipients.rescue.json').recipients.map((r) => r.label), ['Anna', 'Ben']);

      const who = await emergency();
      const mark = backend.bark.mark();
      const res = await alarm(who);
      assert.equal(res.message, '2/2 Empfänger erreicht.', JSON.stringify(res));
      assertAlarmTo([KEY_A, KEY_B], mark, res);
    });

    // Eine im Demo-Modus gesicherte Not-Kopie: Der Alarm geht im Notbetrieb
    // nur an ihren Demo-Empfänger - also sagen Status und Prüfung des
    // bestätigten Modus das auch (sonst bestätigte man "LIVE", und der Alarm
    // erreichte eine Person). Nie breiter: ein LIVE bestätigter Alarm geht
    // gar nicht hinaus.
    it('Notbetrieb mit Not-Kopie im Demo-Modus: der Status zeigt den Demo-Modus, ein LIVE-Alarm wird mit mode_changed abgewiesen', async () => {
      await admin.addKey('Anna', KEY_A);
      const ben = await admin.addKey('Ben', KEY_B);
      const on = await admin.post({ action: 'demo_set', enabled: '1', id: ben.id });
      assert.equal(on.ok, true, JSON.stringify(on));
      const who = await emergency();
      assert.equal(backend.files.read('recipients.rescue.json').demo_key_id, ben.id, 'die Not-Kopie trägt den Demo-Empfänger');

      const st = await who.get('status');
      assert.equal(st.http, 200);
      assert.deepEqual([st.demo.enabled, st.demo.key_id, st.demo.label, st.demo.key_masked], [true, ben.id, 'Ben', 'benk...']);

      let mark = backend.bark.mark();
      for (const action of ['alarm', 'false_alarm']) {
        const res = await who.post({ action, expect_demo: '0' });
        assert.equal(res.http, 409, JSON.stringify(res));
        assert.equal(res.code, 'mode_changed');
        assert.equal(res.message, 'Der Modus wurde inzwischen geändert (jetzt DEMO – nur an „Ben“). Es wurde NICHTS gesendet – bitte neu bestätigen.');
        assert.equal(res.demo.enabled, true);
        assert.equal(res.demo.key_id, ben.id);
      }
      await settle();
      assert.deepEqual(backend.bark.since(mark), [], 'nichts an Bark');

      mark = backend.bark.mark();
      const res = await who.post({ action: 'alarm', expect_demo: String(ben.id) });
      assert.equal(res.http, 200);
      assert.equal(res.ok, true, JSON.stringify(res));
      assert.equal(res.demo, true);
      assert.equal(res.message, 'DEMO-MODUS: nur Test-Empfänger alarmiert. 1/1 Empfänger erreicht.');
      assert.deepEqual(keysHit(mark), [KEY_B]);
    });

    // Gegenstück zu "von Hand verdorbene Liste: nur die gültigen, einmaligen,
    // ersten 10 werden alarmiert" (php-storage): In Go lässt sich eine solche
    // Liste nicht speichern (eine verdorbene state.json ist unlesbar) - die
    // nachsichtig gelesene Not-Kopie trägt dieselbe Regel.
    it('Notbetrieb mit von Hand verdorbener Not-Kopie: die gültigen, einmaligen, ersten 10', async () => {
      const valid = Array.from({ length: 12 }, (_, i) => `handkey${String(i + 1).padStart(5, '0')}`);
      const handEntry = (id, key) => ({
        id, label: `Hand ${id}`, key, muted: false, muted_at: 0, mute_volume: 0, mute_permanent: false,
      });
      await admin.addKey('Anna', KEY_A);
      const who = await emergency(() => backend.files.write('recipients.rescue.json', {
        schema: 1,
        written_at: now() - 60,
        demo_key_id: 0,
        recipients: [
          handEntry(1, valid[0]),
          handEntry(2, 'kurz'),                 // zu kurz
          'kein Eintrag',                       // gar kein Objekt
          handEntry(3, valid[0]),               // doppelt
          handEntry(4, 'un gueltig!'),          // verbotene Zeichen
          ...valid.slice(1).map((key, i) => handEntry(10 + i, key)),
        ],
      }));
      const mark = backend.bark.mark();
      const res = await alarm(who);
      assert.equal(res.http, 200);
      assert.equal(res.ok, true, JSON.stringify(res));
      assert.equal(res.message, '10/10 Empfänger erreicht.');
      assert.deepEqual(res.results.map((r) => r.id), [1, 10, 11, 12, 13, 14, 15, 16, 17, 18]);
      assert.deepEqual(res.results.map((r) => r.key), valid.slice(0, 10).map((k) => `${k.slice(0, 4)}...`));
      assertAlarmTo(valid.slice(0, 10), mark, res);
      assert.deepEqual(keysHit(mark), valid.slice(0, 10));
    });
  });

  describe('alive.test.mjs', () => {
    // Gegenstück zu "lässt sich der Aufruf nicht speichern: trotzdem 200 und
    // ok=1, aber stored=0": Der Aufruf wartet nie auf die Platte, stored ist
    // das Ergebnis des letzten Sicherns der flüchtigen Daten – 0 also ab dem
    // Aufruf NACH dem gescheiterten Sichern (Entwurf §7).
    const LINES = ['ok', 'nonce', 'stored', 'box_age_s', 'cron_age_s', 'cron_configured', 'nas_send_failed'];
    const knock = () => postForm(`${backend.base}/api/alive.php`, { token: WATCHER_TOKEN, nonce: 'abc' });

    it('`stored` meldet das letzte Sichern', async () => {
      await backend.configure({ watcher_token_sha256: sha256(WATCHER_TOKEN) });
      assert.equal((await knock()).kv.stored, '1');
      await backend.storage.fail('volatile');
      try {
        const r = await waitFor(async () => {
          const x = await knock();
          assert.equal(x.status, 200);
          assert.equal(x.kv.ok, '1');
          assert.equal(x.kv.nonce, 'abc');
          assert.deepEqual(x.text.slice(0, -1).split('\n').map((line) => line.slice(0, line.indexOf('='))), LINES);
          return x.kv.stored === '0' && x;
        }, 'ein Aufruf mit stored=0');
        assert.equal(r.kv.ok, '1');
      } finally {
        await backend.storage.repair('volatile');
      }
      // Danach wird wieder gesichert.
      await waitFor(async () => (await knock()).kv.stored === '1', 'wieder stored=1');
      const seen = await backend.state.watcher();
      assert.ok(Math.abs(seen.seen_at - now()) <= 3, `seen_at ${seen.seen_at}`);
    });
  });
});
