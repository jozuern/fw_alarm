// Sitzungen und Cookies der Go-Fassung – was sich nur dort fragen lässt:
// welche Sitzungen der Server gespeichert hat (sessions.json in seinem
// Datenordner; session.test.mjs kann das nur von außen prüfen) und der
// Geräte-Ausweis boss925_device, den es nur unter Go gibt (Entwurf §6.8,
// "bekannte Geräte zuerst"). Nur Go - backend.files nur in go-*.test.mjs.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import {
  ADMIN, READER, postForm, rawLogin, request, startBackend,
} from './harness.mjs';

const SESSION = 'boss925_dashboard';
const DEVICE = 'boss925_device';

// Namen der Cookies, die eine Antwort setzt, in ihrer Reihenfolge.
const setNames = (res) => (res.headers.getSetCookie?.() ?? []).map((c) => c.split('=')[0]);
const setCookie = (res, name) => (res.headers.getSetCookie?.() ?? []).find((c) => c.startsWith(`${name}=`));
const pairOf = (c) => c.split(';')[0];
const maxAge = (c) => Number(c.split(';').map((p) => p.trim()).find((p) => /^max-age=/i.test(p))?.split('=')[1]);
// Ein Cookie in der Form einer Sitzungs-ID (43 Zeichen URL-Base64), das
// keine Sitzung nennt, und eins in ganz anderer Form.
const FORGED = [`${SESSION}=${'A'.repeat(43)}`, `${SESSION}=abcdefabcdefabcdefabcdefabcdef12`];

describe('Sitzungen und Cookies (nur Go)', () => {
  let backend;
  before(async () => { backend = await startBackend(); });
  after(async () => { await backend?.stop(); });
  beforeEach(async () => { await backend.reset(); });

  const index = (cookie) => request(`${backend.base}/index.php`, { headers: cookie ? { cookie } : {} });
  const status = (cookie) => request(`${backend.base}/dashboard_api.php?action=status`, { headers: cookie ? { cookie } : {} });
  // Die gespeicherten Sitzungen: Server geordnet anhalten (er sichert dabei
  // alles), sessions.json lesen, wieder starten.
  async function storedSessions() {
    await backend.stopServer();
    const doc = backend.files.read('sessions.json');
    await backend.startServer();
    return doc === null ? {} : doc.sessions;
  }

  it('ein anonymer Aufruf legt keine Sitzung an', async () => {
    const calls = [
      await index(),
      await status(),
      await rawLogin(backend, ADMIN.user, 'falsch'),
      await rawLogin(backend, 'niemand', ADMIN.password),
    ];
    for (const forged of FORGED) calls.push(await status(forged), await index(forged));
    for (const r of calls) assert.ok([200, 401].includes(r.status), `HTTP ${r.status}`);
    assert.deepEqual(Object.keys(await storedSessions()), [], 'keine Sitzung gespeichert');

    // Gegenprobe: Eine gelungene Anmeldung steht danach in derselben Datei.
    const ok = await rawLogin(backend, ADMIN.user, ADMIN.password);
    assert.equal(ok.status, 302);
    assert.equal(Object.keys(await storedSessions()).length, 1, 'die Anmeldung ist gespeichert');
  });

  it('anonym, Fehlversuch und erfundenes Cookie setzen weder Sitzungs-Cookie noch Ausweis', async () => {
    const calls = {
      'Anmeldeseite': await index(),
      'API ohne Anmeldung': await status(),
      'classic.php': await request(`${backend.base}/classic.php`),
      'Fehlversuch': await rawLogin(backend, ADMIN.user, 'falsch'),
      'unbekannter Name': await rawLogin(backend, 'niemand', ADMIN.password),
    };
    for (const forged of FORGED) {
      calls[`API mit ${forged}`] = await status(forged);
      calls[`Seite mit ${forged}`] = await index(forged);
      calls[`Fehlversuch mit ${forged}`] = await rawLogin(backend, ADMIN.user, 'falsch', { cookie: forged });
    }
    for (const [what, r] of Object.entries(calls)) assert.deepEqual(setNames(r), [], what);
  });

  it('die Anmeldung setzt beide Cookies, das Sitzungs-Cookie zuerst; Abmelden löscht nur das Sitzungs-Cookie', async () => {
    const login = await rawLogin(backend, ADMIN.user, ADMIN.password);
    assert.equal(login.status, 302);
    assert.deepEqual(setNames(login), [SESSION, DEVICE], 'Sitzung, dann Ausweis');
    const session = pairOf(setCookie(login, SESSION));
    const device = pairOf(setCookie(login, DEVICE));
    const both = `${session}; ${device}`;

    // Angemeldete Anfragen erneuern nur die Sitzung, den Ausweis nicht.
    const st = await status(both);
    assert.equal(st.status, 200);
    assert.deepEqual(setNames(st), [SESSION]);
    const csrf = JSON.parse(st.text).csrf;

    const out = await postForm(`${backend.base}/index.php`, { action: 'logout', csrf }, { cookie: both });
    assert.equal(out.status, 302);
    assert.deepEqual(setNames(out), [SESSION], 'nur das Sitzungs-Cookie');
    assert.ok(maxAge(setCookie(out, SESSION)) <= 0, `gelöscht: ${setCookie(out, SESSION)}`);
    assert.equal((await status(both)).status, 401, 'abgemeldet');

    // Mit dem Ausweis von vorher: neue Sitzung, kein neuer Ausweis.
    const again = await rawLogin(backend, ADMIN.user, ADMIN.password, { cookie: device });
    assert.equal(again.status, 302);
    assert.deepEqual(setNames(again), [SESSION]);
  });
  it('höchstens 32 Sitzungen je Konto: viele Anmeldungen des Lese-Kontos verdrängen nur dessen Sitzungen', async () => {
    const login = async (account) => {
      const r = await rawLogin(backend, account.user, account.password);
      assert.equal(r.status, 302);
      return pairOf(setCookie(r, SESSION));
    };
    const admin = await login(ADMIN);
    const readers = [];
    for (let i = 0; i < 40; i++) readers.push(await login(READER));
    let live = 0;
    for (const c of readers) if ((await status(c)).status === 200) live++;
    assert.equal(live, 32, 'lebende Lese-Sitzungen');
    assert.equal((await status(admin)).status, 200, 'die Admin-Sitzung lebt');
    assert.equal((await status(readers.at(-1))).status, 200, 'die neueste Lese-Sitzung lebt');
    assert.equal(Object.keys(await storedSessions()).length, 33, 'gespeichert: 32 + Admin');
  });
  it('Sitzung aus sessions.json Schema 1 bleibt angemeldet', async () => {
    const login = await rawLogin(backend, ADMIN.user, ADMIN.password);
    assert.equal(login.status, 302);
    const session = pairOf(setCookie(login, SESSION));
    assert.equal((await status(session)).status, 200);

    // Wie vor den Passkeys gesichert: Schema 1, ohne passkey_id.
    await backend.stopServer();
    const doc = backend.files.read('sessions.json');
    assert.equal(doc.schema, 2);
    const old = { schema: 1, sessions: {} };
    for (const [key, { passkey_id: passkeyID, ...rest }] of Object.entries(doc.sessions)) {
      assert.equal(passkeyID, '', 'mit Passwort angemeldet');
      old.sessions[key] = rest;
    }
    backend.files.write('sessions.json', old);
    await backend.startServer();

    assert.equal((await status(session)).status, 200, 'weiter angemeldet');
    assert.ok(!backend.files.list().some((n) => n.startsWith('sessions.corrupt-')), 'nicht beiseitegelegt');
    await backend.stopServer();
    const lifted = backend.files.read('sessions.json');
    await backend.startServer();
    assert.equal(lifted.schema, 2, 'angehoben gesichert');
    assert.deepEqual(Object.keys(lifted.sessions), Object.keys(old.sessions));
  });
  it('eine lebende Lese-Sitzung vor der des Admins (untergeschoben) verdrängt sie nicht', async () => {
    const login = async (account) => pairOf(setCookie(await rawLogin(backend, account.user, account.password), SESSION));
    const admin = await login(ADMIN);
    const reader = await login(READER);
    const adminCsrf = JSON.parse((await status(admin)).text).csrf;
    const both = `${reader}; ${admin}`;
    const st = await status(both);
    assert.equal(st.status, 200);
    assert.equal(JSON.parse(st.text).csrf, adminCsrf, 'die Sitzung des Admins gilt');
    assert.match((await index(both)).text, /<meta name="role" content="admin">/);
    const notify = await request(`${backend.base}/dashboard_api.php?action=notify_list`, { headers: { cookie: both } });
    assert.equal(notify.status, 200, 'Admin-Aktion geht');
  });

  it('bei HTTPS vom vertrauten Proxy heißen beide Cookies __Host-…, und nur diese zählen', async () => {
    await backend.configure({ trusted_proxies: ['127.0.0.1', '::1'], proxy_client_ip_header: 'X-Forwarded-For' });
    const https = { 'x-forwarded-proto': 'https' };
    const login = await rawLogin(backend, ADMIN.user, ADMIN.password, https);
    assert.equal(login.status, 302);
    assert.deepEqual(setNames(login), [`__Host-${SESSION}`, `__Host-${DEVICE}`]);
    for (const c of login.headers.getSetCookie()) {
      assert.match(c, /;\s*Path=\/(;|$)/i, c);
      assert.match(c, /;\s*Secure(;|$)/i, c);
      assert.doesNotMatch(c, /domain/i, c);
    }
    const value = pairOf(setCookie(login, `__Host-${SESSION}`)).split('=')[1];
    const get = (cookie, headers = {}) => request(`${backend.base}/dashboard_api.php?action=status`, { headers: { cookie, ...headers } });
    assert.equal((await get(`__Host-${SESSION}=${value}`, https)).status, 200, 'HTTPS mit Vorsilbe');
    assert.equal((await get(`${SESSION}=${value}`, https)).status, 401, 'HTTPS ohne Vorsilbe zählt nicht');
    assert.equal((await get(`__Host-${SESSION}=${value}`)).status, 401, 'http mit Vorsilbe zählt nicht');
    assert.equal((await get(`${SESSION}=${value}`)).status, 200, 'http ohne Vorsilbe');

    const st = await get(`__Host-${SESSION}=${value}`, https);
    const csrf = JSON.parse(st.text).csrf;
    const out = await postForm(`${backend.base}/index.php`, { action: 'logout', csrf }, { cookie: `__Host-${SESSION}=${value}`, ...https });
    assert.equal(out.status, 302);
    assert.deepEqual(setNames(out), [`__Host-${SESSION}`], 'gelöscht wird das Cookie mit Vorsilbe');
    assert.ok(maxAge(setCookie(out, `__Host-${SESSION}`)) <= 0);
  });
});
