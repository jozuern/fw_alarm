// Die Adressen und Rümpfe der Go-Fassung (Entwurf §6.4): Es antwortet nur,
// was in der Tabelle der Adressen steht - alles andere 404 ohne Rumpf und
// ohne Umleitung; mehrfache Schrägstriche werden zusammengezogen, nie
// umgeleitet (eine Umleitung machte aus dem POST der Box ein GET); ein Rumpf
// über 64 kB bekommt 413. Unter PHP antwortet hier der Test-Server von PHP
// (php -S), nicht Nginx - der Gleichlauf führt die Unterschiede als
// webserver-des-pruefstands. Nur Go.
import assert from 'node:assert/strict';
import { request as httpRequest } from 'node:http';
import { after, before, beforeEach, describe, it } from 'node:test';
import { BACKEND_KIND, MACHINE_TOKEN, box, postForm, request, startBackend } from './harness.mjs';

const LIMIT = 64 * 1024;

// POST mit "Expect: 100-continue": Der Rumpf geht erst hinaus, wenn der Server
// ihn haben will. Lehnt er nach Content-Length ab (413, ohne den Rumpf zu
// lesen), kommt die Antwort sofort - ohne dass ein halb gesendeter Rumpf die
// Verbindung zurücksetzt. Liefert { status, text }.
function postExpecting(url, body) {
  return new Promise((resolve, reject) => {
    const req = httpRequest(url, {
      method: 'POST',
      headers: {
        'content-type': 'application/x-www-form-urlencoded',
        'content-length': Buffer.byteLength(body),
        expect: '100-continue',
        connection: 'close',
      },
      timeout: 10000,
    });
    req.on('continue', () => req.end(body));
    req.on('response', (res) => {
      let text = '';
      res.setEncoding('utf8');
      res.on('data', (chunk) => { text += chunk; });
      res.on('end', () => { resolve({ status: res.statusCode, text }); req.destroy(); });
    });
    req.on('timeout', () => req.destroy(new Error('keine Antwort nach 10 s')));
    req.on('error', reject);
  });
}

describe('Adressen und Rümpfe (nur Go)', { skip: BACKEND_KIND !== 'go' && 'nur Go' }, () => {
  let backend;
  before(async () => { backend = await startBackend(); });
  after(async () => { await backend?.stop(); });
  beforeEach(async () => { await backend.reset(); });

  it('nur die Adressen der Tabelle antworten: alles andere 404 ohne Rumpf und ohne Umleitung', async () => {
    const targets = [
      '/api/health.php', '/config.toml', '/state.json', '/lib/common.php', '/data/x', '/.git/config',
      '/assets/', '/assets', '/assets/app/', '/api/', '/api', '/api/poll.php/', '/API/POLL.PHP',
      '/api/poll.php.bak', '/api/poll', '/manifest.json/', '/nas_dashboard/manifest.json', '/web/manifest.json',
      '/config.last-good.toml', '/runtime.json', '/sessions.json', '/history.jsonl', '/cron/check_offline.php',
    ];
    for (const target of targets) {
      for (const method of ['GET', 'POST', 'HEAD']) {
        const r = await request(`${backend.base}${target}`, { method });
        assert.equal(r.status, 404, `${method} ${target}`);
        assert.equal(r.text, '', `${method} ${target}: Rumpf`);
        assert.equal(r.headers.get('location'), null, `${method} ${target}: Umleitung`);
      }
    }
  });

  it('mehrfache Schrägstriche: dieselbe Adresse, ohne Umleitung - der POST der Box bleibt ein POST', async () => {
    const fields = { token: MACHINE_TOKEN, device_id: 'fw-box-1', nonce: 'n1', last_command_id: 0 };
    for (const path of ['//api//poll.php', '/api///poll.php', '///api/poll.php']) {
      const r = await postForm(`${backend.base}${path}`, fields);
      assert.equal(r.status, 200, path);
      assert.equal(r.headers.get('location'), null, path);
      assert.equal(r.text, 'ok=1\nnonce=n1\nid=0\ntype=NONE\nkeys_version=0\n', path);
    }
  });

  it('ein Rumpf über 64 kB: 413, nichts angenommen - genau 64 kB gehen', async () => {
    const url = `${backend.base}/api/status.php`;
    const send = (bytes) => {
      const head = `token=${MACHINE_TOKEN}&device_id=fw-box-1&uptime_s=10&rssi=-70&pad=`;
      return postExpecting(url, head + 'x'.repeat(bytes - head.length));
    };
    const tooLarge = await send(LIMIT + 1);
    assert.equal(tooLarge.status, 413);
    assert.equal(tooLarge.text, '');
    assert.equal(await backend.state.boxStatus(), null, 'nichts gespeichert');

    const fits = await send(LIMIT);
    assert.equal(fits.status, 200);
    assert.equal(fits.text, 'OK\n');
    assert.equal((await backend.state.boxStatus()).rssi, '-70');
    // Danach geht es ganz normal weiter.
    assert.equal((await box(backend).status({ rssi: '-61' })).text, 'OK\n');
  });
});
