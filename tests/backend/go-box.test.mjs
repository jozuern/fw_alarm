// Box-Protokoll der Go-Fassung – was nur sie so regelt (Entwurf §6.3, §7):
// Meldet die Box eine höhere Listen-Version als der Server (etwa nach dem
// Zurückspielen einer älteren Sicherung), hebt der Server seine sofort
// darüber – PHP zählte sie erst bei der nächsten Änderung mit
// (PHP-Fassung: "nach Verlust des Datenordners zählt die Version
// weiter …"). Und api/alive.php ohne "noch nie": Der Prüf-Lauf läuft im
// Server, cron_age_s ist vor dem ersten vollen Lauf die Zeit seit dem Start
// (Entwurf §6.5) – die PHP-Fassung sagte -1.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import {
  WATCHER_TOKEN, box, now, postForm, session, settle, sha256, sleep, startBackend, waitFor,
} from './harness.mjs';

describe('Box-Protokoll (nur Go)', () => {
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

  const version = () => backend.state.listVersion();
  const reaches = (v, what) => waitFor(async () => (await version()) === v, what);

  describe('Status-Push', () => {
    it('meldet die Box eine höhere Listen-Version, hebt der Server seine sofort darüber', async () => {
      assert.equal(await version(), 0);
      await b.status({ keys_version: '41' });
      await reaches(42, 'Listen-Version 42 nach dem Push mit 41');
      // Die Box holt die Liste unter der neuen Version.
      assert.equal((await b.keys()).kv.version, '42');
      // Dieselbe Meldung noch einmal ändert nichts mehr ...
      await b.status({ keys_version: '41' });
      await settle();
      assert.equal(await version(), 42);
      // ... und die nächste Änderung zählt darüber weiter (nie eine Nummer,
      // die die Box mit anderem Inhalt kennt).
      await admin.addKey('Anna', 'annakey00001');
      assert.equal(await version(), 43);
      // Die alte Firmware ebenso.
      await b.oldStatus({ keys_version: '50' });
      await reaches(51, 'Listen-Version 51 nach dem Push der alten Firmware');
    });

    it('nur die eingestellte Box hebt die Version, ein fremdes Board nicht', async () => {
      await backend.configure({ box_device_id: 'fw-box-1' });
      await box(backend, { device_id: 'bastel-1' }).status({ keys_version: '99' });
      await box(backend, { device_id: 'bastel-1' }).oldStatus({ keys_version: '99' });
      await settle();
      assert.equal(await version(), 0);
      await b.status({ keys_version: '7' });
      await reaches(8, 'Listen-Version 8 nach dem Push der eingestellten Box');
    });
  });

  // Die drei alive-Fälle, die in der PHP-Fassung eigene Tests hatten: alles,
  // was dort galt, gilt weiter – nur cron_age_s ist nie -1.
  describe('alive.php', () => {
    const WATCHER = { watcher_token_sha256: sha256(WATCHER_TOKEN) };
    const LINES = ['ok', 'nonce', 'stored', 'box_age_s', 'cron_age_s', 'cron_configured', 'nas_send_failed'];
    const knock = (fields = {}) => postForm(`${backend.base}/api/alive.php`, { token: WATCHER_TOKEN, nonce: 'n1', ...fields });
    const recent = (age) => Number(age) >= 0 && Number(age) <= 30;
    beforeEach(async () => { await backend.configure(WATCHER); });

    it('alive.php: sieben Zeilen in fester Reihenfolge, als Klartext und nicht zwischenspeicherbar', async () => {
      const r = await knock({ nonce: 'abc123' });
      assert.equal(r.status, 200);
      assert.match(r.headers.get('content-type'), /^text\/plain/);
      assert.match(r.headers.get('cache-control'), /no-store/);
      assert.ok(r.text.endsWith('\n'));
      const lines = r.text.slice(0, -1).split('\n');
      assert.deepEqual(lines.map((line) => line.slice(0, line.indexOf('='))), LINES);
      // Frisch aufgesetzt: noch kein Status der Box, noch kein voller Lauf –
      // cron_age_s ist die Zeit seit dem Start.
      assert.match(r.text,
        /^ok=1\nnonce=abc123\nstored=1\nbox_age_s=-1\ncron_age_s=\d+\ncron_configured=1\nnas_send_failed=0\n$/);
      assert.ok(recent(r.kv.cron_age_s), `frisch: ${r.kv.cron_age_s}`);
    });

    it('cron_age_s: vor dem ersten Lauf die Zeit seit dem Start, danach sein Alter - ein Neustart setzt es nicht zurück', async () => {
      const testStart = now();   // reset (beforeEach) begann kurz davor
      const first = Number((await knock()).kv.cron_age_s);
      assert.ok(recent(first), `vor dem ersten Lauf: ${first}`);
      await sleep(2100);
      const later = Number((await knock()).kv.cron_age_s);
      assert.ok(later >= first + 1 && recent(later), `die Zeit seit dem Start wächst: ${first} → ${later}`);
      await backend.runWatchdog();
      const ran = now();
      const fresh = await knock();
      assert.equal(fresh.kv.cron_configured, '1');
      assert.ok(recent(fresh.kv.cron_age_s), `frisch: ${fresh.kv.cron_age_s}`);
      await sleep(3100);
      // Ein kurzer Neustart (keine Auszeit): weiter das Alter des Laufs, nicht
      // die Zeit seit dem Neustart - sonst verdeckten häufige Neustarts einen
      // hängenden Prüf-Lauf.
      await backend.stopServer();
      await backend.startServer();
      const t0 = now();
      const older = Number((await knock()).kv.cron_age_s);
      assert.ok(older >= 3 && older <= now() - ran + 1, `nach dem Neustart: ${older} (gelaufen vor ${t0 - ran} s)`);
      // Ein Lauf vor der Auszeit, nach der dieser Server (reset: ohne
      // Lebenszeichen) anfing: gezählt ab diesem Anfang, nicht 1000 s.
      await backend.state.setMarks({ last_run_at: now() - 1000 });
      const aged = Number((await knock()).kv.cron_age_s);
      assert.ok(recent(aged) && aged <= now() - testStart + 30, `Lauf vor der Auszeit: ${aged} (Test läuft seit ${now() - testStart} s)`);
    });

    it('cron_configured=0 ohne bark_key_status (leer und nur Leerzeichen)', async () => {
      assert.equal((await knock()).kv.cron_configured, '1');
      await backend.configure({ ...WATCHER, bark_key_status: '' });
      assert.equal((await knock()).kv.cron_configured, '0');
      await backend.configure({ ...WATCHER, bark_key_status: '   ' });
      assert.equal((await knock()).kv.cron_configured, '0');
      // Auch ein Lauf ohne Status-Key ist ein voller Lauf: Er hält seinen
      // Zeitpunkt fest (PHP: keiner, -1).
      await backend.configure({ ...WATCHER, bark_key_status: '' });
      await backend.runWatchdog();
      const r = await knock();
      assert.equal(r.kv.cron_configured, '0');
      assert.ok(recent(r.kv.cron_age_s), `nach dem Lauf: ${r.kv.cron_age_s}`);
    });
  });
});
