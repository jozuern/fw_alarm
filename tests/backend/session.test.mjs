// Anmeldung und Sitzung am Dashboard (POST index.php, Cookie boss925_dashboard):
// Das Cookie gilt 12 Std (übersteht das Schließen der iPhone-App), wird bei
// jeder angemeldeten Anfrage erneuert und beim Abmelden gelöscht. Dazu die
// Sicherungen: keine Sitzung für Unbekannte, Anmeldung nur vom eigenen
// Formular, ein geändertes Passwort meldet ab, die Bremse gegen
// Durchprobieren und das Verhalten hinter einem Proxy/Tunnel.
// Diese Datei braucht nur Anmelden/Abmelden, die Seiten index.php und
// classic.php, die Aktion status und abgelehnte Aufrufe - keinen Status-Push
// der Box.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import {
  ADMIN, MACHINE_TOKEN, OTHER_PASSWORD_HASH, READER, postForm, rawLogin, request, session, sha256, startBackend,
} from './harness.mjs';

let backend;
before(async () => { backend = await startBackend(); });
after(async () => { await backend.stop(); });
beforeEach(async () => { await backend.reset(); });

const NAME = 'boss925_dashboard';
// Bei HTTPS heißt das Cookie __Host-boss925_dashboard (keine
// Nachbar-Adresse kann so eins unterschieben).
const HTTPS_NAME = `__Host-${NAME}`;
const FAILED = 'Login fehlgeschlagen.';
const IDLE_MAX = 43200;   // 12 Stunden

// ---- Cookies einer Antwort ---------------------------------------------------
const cookies = (res) => res.headers.getSetCookie?.() ?? [];
const find = (res) => cookies(res).find((c) => c.startsWith(`${NAME}=`));
const pairOf = (c) => c.split(';')[0];
const attr = (c, n) => c.split(';').map((p) => p.trim())
  .find((p) => p.toLowerCase().startsWith(`${n.toLowerCase()}=`))?.split('=')[1];
// Restlaufzeit in Sekunden: Max-Age, sonst aus expires.
function expiresIn(c) {
  const maxAge = attr(c, 'Max-Age');
  if (maxAge !== undefined) return Number(maxAge);
  const expires = attr(c, 'expires');
  return expires === undefined ? null : (Date.parse(expires) - Date.now()) / 1000;
}
const isSecure = (c) => /;\s*secure/i.test(c);

// ---- Aufrufe ---------------------------------------------------------------
const statusUrl = () => `${backend.base}/dashboard_api.php?action=status`;
const status = (cookie) => request(statusUrl(), { headers: cookie ? { cookie } : {} });
// Als Admin anmelden und das Sitzungs-Cookie (name=wert) liefern.
async function loginCookie() {
  const r = await rawLogin(backend, ADMIN.user, ADMIN.password);
  assert.equal(r.status, 302, `Anmeldung: HTTP ${r.status}`);
  return pairOf(find(r));
}
const csrfOf = async (cookie) => JSON.parse((await status(cookie)).text).csrf;
const logout = (cookie, fields) => postForm(`${backend.base}/index.php`, { action: 'logout', ...fields }, { cookie });

describe('Ohne Anmeldung keine Sitzung', () => {
  it('die Anmeldeseite setzt kein Cookie und ist nicht zwischenspeicherbar', async () => {
    const r = await request(`${backend.base}/index.php`);
    assert.equal(r.status, 200);
    assert.deepEqual(cookies(r), []);
    assert.match(r.headers.get('cache-control'), /no-store/);
  });

  it('eine anonyme API-Anfrage: 401 {"ok":false}, kein Cookie, nicht zwischenspeicherbar', async () => {
    const r = await status();
    assert.equal(r.status, 401);
    assert.deepEqual(JSON.parse(r.text), { ok: false });
    assert.deepEqual(cookies(r), []);
    assert.match(r.headers.get('cache-control'), /no-store/);
  });

  it('eine erfundene Sitzungs-ID: 401, weder ein neues noch ein Lösch-Cookie', async () => {
    const r = await status(`${NAME}=abcdefabcdefabcdefabcdefabcdef12`);
    assert.equal(r.status, 401);
    assert.deepEqual(cookies(r), []);
  });

  it('ein Fehlversuch setzt kein Cookie', async () => {
    const r = await rawLogin(backend, ADMIN.user, 'falsch');
    assert.equal(r.status, 200);
    assert.ok(r.text.includes(FAILED));
    assert.deepEqual(cookies(r), []);
  });

  it('classic.php ohne Anmeldung: Weiterleitung ohne Cookie', async () => {
    const r = await request(`${backend.base}/classic.php`);
    assert.equal(r.status, 302);
    assert.deepEqual(cookies(r), []);
  });

  it('classic.php (alte Lesezeichen): 302 auf index.php - auch angemeldet, nie mit Cookie', async () => {
    const cookie = await loginCookie();
    for (const headers of [{}, { cookie }]) {
      const r = await request(`${backend.base}/classic.php`, { headers });
      assert.equal(r.status, 302, JSON.stringify(headers));
      const location = r.headers.get('location');
      assert.ok(location === 'index.php' || (/^https?:\/\//.test(location) && location.endsWith('/index.php')),
        `Weiterleitung auf index.php, war "${location}"`);
      assert.deepEqual(cookies(r), [], JSON.stringify(headers));
    }
    // Die Sitzung bleibt davon unberührt.
    assert.equal((await status(cookie)).status, 200);
  });
});

describe('Anmeldung nur vom eigenen Formular', () => {
  it('Sec-Fetch-Site cross-site und same-site: 403 ohne Cookie - und nicht als Fehlversuch gezählt', async () => {
    await backend.configure({ login_max_failures: 2 });
    for (const site of ['cross-site', 'same-site']) {
      for (const password of [ADMIN.password, 'falsch']) {
        const r = await rawLogin(backend, ADMIN.user, password, { 'sec-fetch-site': site });
        assert.equal(r.status, 403, `${site}, war HTTP ${r.status}`);
        assert.deepEqual(cookies(r), []);
        assert.ok(r.text.includes('Anmeldung nur direkt über diese Seite möglich.'));
      }
    }
    // Vier abgewiesene Versuche, Sperre ab zwei: Gezählt wurde keiner.
    const own = await rawLogin(backend, ADMIN.user, ADMIN.password);
    assert.equal(own.status, 302);
  });

  it('same-origin, none und ohne Sec-Fetch-Site: Anmeldung geht (302 mit Cookie)', async () => {
    for (const headers of [{ 'sec-fetch-site': 'same-origin' }, { 'sec-fetch-site': 'none' }, {}]) {
      const r = await rawLogin(backend, ADMIN.user, ADMIN.password, headers);
      assert.equal(r.status, 302, `${JSON.stringify(headers)}, war HTTP ${r.status}`);
      assert.ok(find(r), JSON.stringify(headers));
    }
  });
});

describe('Cookie', () => {
  it('die Anmeldung setzt boss925_dashboard: 12 Std, HttpOnly, SameSite=Strict - und leitet auf index.php', async () => {
    const r = await rawLogin(backend, ADMIN.user, ADMIN.password);
    assert.equal(r.status, 302);
    assert.equal(new URL(r.headers.get('location'), `${backend.base}/index.php`).pathname, '/index.php');
    const c = find(r);
    assert.ok(c, 'Login setzt das Cookie');
    const left = expiresIn(c);
    assert.ok(left !== null && Math.abs(left - IDLE_MAX) <= 60, `Login-Cookie ~12 h, war ${left}`);
    assert.match(c, /httponly/i);
    assert.match(c, /samesite=strict/i);
  });

  it('jede angemeldete Anfrage erneuert das Cookie: gleiche Eigenschaften, gleicher Pfad', async () => {
    const c1 = find(await rawLogin(backend, ADMIN.user, ADMIN.password));
    const cookie = pairOf(c1);
    for (const r of [await status(cookie), await request(`${backend.base}/index.php`, { headers: { cookie } })]) {
      assert.equal(r.status, 200);
      const c2 = find(r);
      assert.ok(c2, 'Anfrage erneuert das Cookie');
      assert.equal(pairOf(c2), cookie, 'dieselbe Sitzung');
      const left = expiresIn(c2);
      assert.ok(left !== null && Math.abs(left - IDLE_MAX) <= 60, `erneuertes Cookie ~12 h, war ${left}`);
      assert.equal(attr(c2, 'path'), attr(c1, 'path'));
      assert.match(c2, /httponly/i);
      assert.match(c2, /samesite=strict/i);
      assert.equal(isSecure(c2), isSecure(c1), 'Secure gleich');
    }
  });

  it('eine zweite Anmeldung vergibt eine neue Sitzungs-ID; die alte gilt nicht mehr, das CSRF-Token ist neu', async () => {
    const cookie = await loginCookie();
    const csrf = await csrfOf(cookie);
    assert.ok(csrf);

    // Die alte ID wird mitgeschickt - übernommen wird sie nicht.
    const relog = await rawLogin(backend, ADMIN.user, ADMIN.password, { cookie });
    assert.equal(relog.status, 302);
    const cookie2 = pairOf(find(relog));
    assert.notEqual(cookie2, cookie, 'Neuanmeldung vergibt eine neue Sitzungs-ID');
    assert.equal((await status(cookie)).status, 401, 'alte Sitzungs-ID nach Neuanmeldung ungültig');
    const csrf2 = await csrfOf(cookie2);
    assert.ok(csrf2 && csrf2 !== csrf, 'neue Sitzung, neues CSRF-Token');
  });
});

describe('Sitzung an die Zugangsdaten gebunden', () => {
  it('ein geändertes Passwort meldet die Sitzungen DIESES Kontos sofort ab', async () => {
    const admin = await session(backend);
    const reader = await session(backend, READER);
    await backend.configure({ dashboard_password_hash: OTHER_PASSWORD_HASH });
    assert.equal((await admin.get('status')).http, 401);
    assert.equal((await reader.get('status')).http, 200);
    await backend.configure({});
    assert.equal((await admin.get('status')).http, 401, 'verworfen, nicht nur gesperrt');
  });

  it('das Lese-Konto entfernt: seine Sitzung ist abgemeldet, die des Admins bleibt', async () => {
    const admin = await session(backend);
    const reader = await session(backend, READER);
    await backend.configure({ dashboard_readonly_user: '' });
    assert.equal((await reader.get('status')).http, 401);
    assert.equal((await admin.get('status')).http, 200);
  });

  it('länger als 12 Std ohne Anfrage: abgemeldet', async () => {
    const cookie = await loginCookie();
    assert.equal((await status(cookie)).status, 200);
    // Als wäre die letzte Anfrage 12 Std und eine Minute her.
    await backend.state.ageSession(cookie, IDLE_MAX + 60);
    assert.equal((await status(cookie)).status, 401);
  });
});

describe('Abmelden', () => {
  it('mit CSRF-Token: abgelaufenes Cookie, danach 401', async () => {
    const cookie = await loginCookie();
    const out = await logout(cookie, { csrf: await csrfOf(cookie) });
    assert.equal(out.status, 302);
    const c = find(out);
    assert.ok(c, 'Logout sendet Set-Cookie');
    const left = expiresIn(c);
    assert.ok(left !== null && left <= 0, `Logout-Cookie abgelaufen: ${c}`);
    assert.equal((await status(cookie)).status, 401, 'nach Logout 401');
  });

  it('ohne oder mit falschem CSRF-Token: nichts abgemeldet, kein Lösch-Cookie', async () => {
    const cookie = await loginCookie();
    for (const fields of [{}, { csrf: 'falsch' }]) {
      const out = await logout(cookie, fields);
      assert.equal(out.status, 302);
      for (const c of cookies(out).filter((x) => x.startsWith(`${NAME}=`))) {
        const left = expiresIn(c);
        assert.ok(left === null || left > 0, `kein Lösch-Cookie: ${c}`);
      }
      assert.equal((await status(cookie)).status, 200, `Sitzung bleibt (${JSON.stringify(fields)})`);
    }
  });
});

describe('Bremse gegen Durchprobieren', () => {
  it('8 Fehlversuche: "Login fehlgeschlagen."; der 9. bekommt 429 - auch mit richtigem Passwort', async () => {
    for (let i = 0; i < 8; i++) {
      const r = await rawLogin(backend, ADMIN.user, `falsch${i}`);
      assert.equal(r.status, 200, `Fehlversuch ${i + 1}`);
      assert.ok(r.text.includes(FAILED));
    }
    const blocked = await rawLogin(backend, ADMIN.user, 'falsch9');
    assert.equal(blocked.status, 429);
    assert.ok(blocked.text.includes('Zu viele Fehlversuche von dieser Adresse'));
    const right = await rawLogin(backend, ADMIN.user, ADMIN.password);
    assert.equal(right.status, 429);
    assert.deepEqual(cookies(right), []);
  });

  it('eine erfolgreiche Anmeldung setzt den Zähler zurück', async () => {
    await backend.configure({ login_max_failures: 3 });
    for (let i = 0; i < 2; i++) assert.equal((await rawLogin(backend, ADMIN.user, 'falsch')).status, 200);
    assert.equal((await rawLogin(backend, ADMIN.user, ADMIN.password)).status, 302);
    // Wieder drei volle Fehlversuche, erst der vierte ist gesperrt.
    for (let i = 0; i < 3; i++) {
      assert.equal((await rawLogin(backend, ADMIN.user, 'falsch')).status, 200, `Fehlversuch ${i + 1}`);
    }
    assert.equal((await rawLogin(backend, ADMIN.user, 'falsch')).status, 429);
  });

  it('eine Anmeldung mit dem Lese-Konto setzt den Zähler NICHT zurück (nur die als Admin) - sie zählt aber auch nicht mit', async () => {
    await backend.configure({ login_max_failures: 3 });
    assert.equal((await rawLogin(backend, ADMIN.user, 'falsch')).status, 200, 'Fehlversuch 1');
    assert.equal((await rawLogin(backend, READER.user, READER.password)).status, 302, 'Anmeldung als Leser');
    assert.equal((await rawLogin(backend, ADMIN.user, 'falsch')).status, 200, 'Fehlversuch 2');
    assert.equal((await rawLogin(backend, ADMIN.user, 'falsch')).status, 200, 'Fehlversuch 3');
    // Hätte die Lese-Anmeldung den Zähler geleert, ginge das jetzt noch durch.
    const blocked = await rawLogin(backend, ADMIN.user, ADMIN.password);
    assert.equal(blocked.status, 429, 'drei Fehlversuche: gesperrt, auch mit dem richtigen Admin-Passwort');
    assert.deepEqual(cookies(blocked), []);
  });

  it('viele gelungene Anmeldungen mit dem Lese-Konto sperren niemanden aus', async () => {
    await backend.configure({ login_max_failures: 3 });
    for (let i = 0; i < 6; i++) {
      assert.equal((await rawLogin(backend, READER.user, READER.password)).status, 302, `Anmeldung ${i + 1}`);
    }
    assert.equal((await rawLogin(backend, ADMIN.user, ADMIN.password)).status, 302);
  });

  it('unbekannter Benutzer und falsches Passwort: dieselbe Antwort, beide zählen', async () => {
    await backend.configure({ login_max_failures: 2 });
    const unknown = await rawLogin(backend, 'niemand', ADMIN.password);
    const wrong = await rawLogin(backend, ADMIN.user, 'falsch');
    for (const r of [unknown, wrong]) {
      assert.equal(r.status, 200);
      assert.ok(r.text.includes(FAILED));
      assert.deepEqual(cookies(r), []);
    }
    // Die Seite unterscheidet sich nur im stehen gebliebenen Benutzernamen.
    assert.equal(unknown.text.replace('value="niemand"', 'value="X"'), wrong.text.replace('value="admin"', 'value="X"'));
    assert.equal((await rawLogin(backend, ADMIN.user, ADMIN.password)).status, 429);
  });
});

describe('Hinter einem Proxy', () => {
  const PROXY = { trusted_proxies: ['127.0.0.1', '::1'], proxy_client_ip_header: 'X-Forwarded-For' };

  it('ohne trusted_proxies zählen X-Forwarded-Proto und X-Forwarded-For nicht', async () => {
    const plain = await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-proto': 'https' });
    assert.equal(plain.status, 302);
    assert.equal(isSecure(find(plain)), false, `kein Secure: ${find(plain)}`);
    assert.equal(plain.headers.get('strict-transport-security'), null, 'kein HSTS');
    // Jeder Besucher könnte sich sonst eine Adresse aussuchen: Gezählt wird der Absender selbst.
    await backend.configure({ login_max_failures: 2 });
    await rawLogin(backend, ADMIN.user, 'falsch', { 'x-forwarded-for': '198.51.100.1' });
    await rawLogin(backend, ADMIN.user, 'falsch', { 'x-forwarded-for': '198.51.100.2' });
    const other = await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-for': '198.51.100.3' });
    assert.equal(other.status, 429);
  });

  it('vom vertrauten Proxy mit HTTPS: Cookie mit Secure und HSTS', async () => {
    await backend.configure(PROXY);
    const r = await rawLogin(backend, ADMIN.user, ADMIN.password,
      { 'x-forwarded-proto': 'https', 'x-forwarded-for': '198.51.100.7' });
    assert.equal(r.status, 302);
    const c = cookies(r).find((x) => x.startsWith(`${HTTPS_NAME}=`));
    assert.equal(isSecure(c), true, `Cookie ${HTTPS_NAME} mit Secure: ${cookies(r)}`);
    assert.equal(r.headers.get('strict-transport-security'), 'max-age=31536000');
  });

  it('kommt die Anfrage nicht von einem eingetragenen Proxy, zählen die Kopfzeilen nicht', async () => {
    await backend.configure({ ...PROXY, trusted_proxies: ['10.0.0.1'] });
    const r = await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-proto': 'https' });
    assert.equal(r.status, 302);
    assert.equal(isSecure(find(r)), false);
    assert.equal(r.headers.get('strict-transport-security'), null);
  });

  it('nicht vom eingetragenen Proxy: auch X-Forwarded-For zählt nicht - die Bremse trifft den Absender selbst', async () => {
    await backend.configure({ ...PROXY, trusted_proxies: ['10.0.0.1'], login_max_failures: 2 });
    for (const forwarded of ['198.51.100.1', '198.51.100.2']) {
      const r = await rawLogin(backend, ADMIN.user, 'falsch', { 'x-forwarded-for': forwarded });
      assert.equal(r.status, 200, `Fehlversuch "von" ${forwarded}`);
    }
    const other = await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-for': '198.51.100.3' });
    assert.equal(other.status, 429, 'eine vorgegebene Adresse umgeht die Sperre nicht');
    assert.deepEqual(cookies(other), []);
  });

  it('die Sperre trifft den LETZTEN Eintrag von X-Forwarded-For; ein vorangestellter ändert nichts', async () => {
    await backend.configure({ ...PROXY, login_max_failures: 2 });
    const attacker = { 'x-forwarded-for': '10.9.9.9, 198.51.100.66' };
    for (let i = 0; i < 2; i++) await rawLogin(backend, ADMIN.user, 'falsch', attacker);
    const blocked = await rawLogin(backend, ADMIN.user, ADMIN.password, attacker);
    assert.equal(blocked.status, 429, 'Angreifer-Adresse gesperrt');
    // Eine andere Adresse hinter demselben Proxy bleibt frei.
    const other = await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-for': '198.51.100.7' });
    assert.equal(other.status, 302);
    assert.ok(find(other));
    // Frei erfundene Einträge davor ändern den gezählten Absender nicht.
    const spoof = await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-for': '1.2.3.4, 198.51.100.66' });
    assert.equal(spoof.status, 429, 'vorangestellter Eintrag umgeht die Sperre nicht');
  });
});

describe('Bremse: was sie zählt und wie lange sie hält', () => {
  const PROXY = { trusted_proxies: ['127.0.0.1', '::1'], proxy_client_ip_header: 'X-Forwarded-For' };

  it('IPv6: ein ganzes /64 teilt sich die Sperre, ein anderes /64 bleibt frei', async () => {
    await backend.configure({ ...PROXY, login_max_failures: 2 });
    for (const ip of ['2001:db8:1:2::1', '2001:db8:1:2::2']) {
      assert.equal((await rawLogin(backend, ADMIN.user, 'falsch', { 'x-forwarded-for': ip })).status, 200, ip);
    }
    const sameNet = await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-for': '2001:db8:1:2:ffff:ffff:ffff:ffff' });
    assert.equal(sameNet.status, 429, 'dieselbe /64: gesperrt');
    assert.deepEqual(cookies(sameNet), []);
    const otherNet = await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-for': '2001:db8:1:3::1' });
    assert.equal(otherNet.status, 302, 'anderes /64: frei');
    assert.ok(find(otherNet));
  });

  it('IPv4: jede Adresse für sich, auch im selben Netz', async () => {
    await backend.configure({ ...PROXY, login_max_failures: 2 });
    for (let i = 0; i < 2; i++) await rawLogin(backend, ADMIN.user, 'falsch', { 'x-forwarded-for': '198.51.100.10' });
    assert.equal((await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-for': '198.51.100.10' })).status, 429);
    assert.equal((await rawLogin(backend, ADMIN.user, ADMIN.password, { 'x-forwarded-for': '198.51.100.11' })).status, 302);
  });

  it('die Sperre übersteht einen Neustart des Servers', async () => {
    await backend.configure({ login_max_failures: 2 });
    for (let i = 0; i < 2; i++) assert.equal((await rawLogin(backend, ADMIN.user, 'falsch')).status, 200);
    await backend.stopServer();
    await backend.startServer();
    const right = await rawLogin(backend, ADMIN.user, ADMIN.password);
    assert.equal(right.status, 429, 'nach dem Neustart weiter gesperrt');
    assert.deepEqual(cookies(right), []);
  });

  it('ein Fehlversuch dauert mindestens 1 s, eine Anmeldung nicht', async () => {
    let start = performance.now();
    assert.equal((await rawLogin(backend, ADMIN.user, 'falsch')).status, 200);
    const failed = performance.now() - start;
    start = performance.now();
    assert.equal((await rawLogin(backend, ADMIN.user, ADMIN.password)).status, 302);
    const ok = performance.now() - start;
    assert.ok(failed >= 950, `Fehlversuch nach ${Math.round(failed)} ms beantwortet`);
    // Beide prüfen den Passwort-Hash (auf einem langsamen Rechner dauert das
    // spürbar); nur der Fehlversuch wartet zusätzlich 1 s. Gemessen gegen
    // ihn statt gegen eine feste Grenze.
    assert.ok(ok < failed - 500, `Anmeldung brauchte ${Math.round(ok)} ms, der Fehlversuch ${Math.round(failed)} ms`);
  });
});

describe('Anmeldung, wenn nichts gesichert werden kann', () => {
  const PARTS = ['durable', 'volatile', 'history'];

  it('die Anmeldung gelingt (302 mit Cookie), das Dashboard antwortet - und Fehlversuche zählen weiter', async () => {
    await backend.configure({ login_max_failures: 2 });
    for (const part of PARTS) await backend.storage.fail(part);
    try {
      const r = await rawLogin(backend, ADMIN.user, ADMIN.password);
      assert.equal(r.status, 302);
      const cookie = find(r);
      assert.ok(cookie, 'Sitzungs-Cookie gesetzt');
      const st = await status(pairOf(cookie));
      assert.equal(st.status, 200);
      assert.equal(JSON.parse(st.text).ok, true);

      for (let i = 0; i < 2; i++) assert.equal((await rawLogin(backend, ADMIN.user, 'falsch')).status, 200);
      assert.equal((await rawLogin(backend, ADMIN.user, ADMIN.password)).status, 429, 'die Bremse greift trotzdem');
    } finally {
      for (const part of PARTS) await backend.storage.repair(part);
    }
  });
});

describe('Sicherheits-Kopfzeilen an jeder Antwort', () => {
  const EXPECTED = {
    'x-frame-options': 'DENY',
    'content-security-policy': "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
    'x-content-type-options': 'nosniff',
    'referrer-policy': 'strict-origin-when-cross-origin',
    'permissions-policy': 'camera=(), microphone=(), geolocation=()',
    'x-robots-tag': 'noindex, nofollow',
  };
  const check = (what, res) => {
    for (const [name, value] of Object.entries(EXPECTED)) {
      assert.equal(res.headers.get(name), value, `${what}: ${name}`);
    }
    // Wo eine Sitzung beginnt, ergänzt PHP "no-cache, must-revalidate" - es
    // zählt, dass no-store dabei ist.
    assert.match(res.headers.get('cache-control') ?? '', /(^|,\s*)no-store(,|$)/, `${what}: cache-control`);
  };

  it('Anmeldeseite, App-Hülle, Dashboard-API (401 und 200), Box-Adressen, Kurzbefehl-Link, Außen-Wächter, classic.php', async () => {
    const base = backend.base;
    const cookie = await loginCookie();
    const box = (name) => postForm(`${base}/api/${name}.php`, { token: 'falsch' });
    const tries = {
      'Anmeldeseite': await request(`${base}/index.php`),
      'Anmeldeseite (/)': await request(`${base}/`),
      'Fehlversuch': await rawLogin(backend, ADMIN.user, 'falsch'),
      'Anmeldung (302)': await rawLogin(backend, ADMIN.user, ADMIN.password),
      'App-Hülle': await request(`${base}/index.php`, { headers: { cookie } }),
      'API ohne Anmeldung (401)': await status(),
      'API angemeldet (200)': await status(cookie),
      'API unbekannte Aktion': await request(`${base}/dashboard_api.php?action=gibtesnicht`, { headers: { cookie } }),
      'status.php (403)': await box('status'),
      'poll.php (403)': await box('poll'),
      'ack.php (403)': await box('ack'),
      'keys.php (403)': await box('keys'),
      'alive.php': await postForm(`${base}/api/alive.php`, { token: 'falsch' }),
      'mute.php (Text)': await request(`${base}/api/mute.php?t=gibtesnicht12&state=on`),
      'mute.php (Seite)': await request(`${base}/api/mute.php?t=gibtesnicht12&state=on`, { headers: { accept: 'text/html' } }),
      'classic.php': await request(`${base}/classic.php`),
    };
    for (const [what, res] of Object.entries(tries)) check(`${what} (HTTP ${res.status})`, res);
  });

  // Auch eine 404, die die App selbst gibt (api/alive.php ohne eigenes Token
  // bzw. mit dem Hash des Box-Tokens: "nichts verraten"), trägt alle
  // Kopfzeilen samt no-store. Nur Adressen, die die App beantwortet - eine
  // 404 des Webservers für eine unbekannte Datei kommt unter PHP nicht von
  // ihr.
  it('eine 404 der App (alive.php nicht eingerichtet) trägt alle Kopfzeilen', async () => {
    const url = `${backend.base}/api/alive.php`;
    for (const hash of ['', sha256(MACHINE_TOKEN)]) {
      await backend.configure({ watcher_token_sha256: hash });
      const tries = {
        'GET': await request(url),
        'POST': await postForm(url, { token: 'falsch', nonce: 'n1' }),
      };
      for (const [what, res] of Object.entries(tries)) {
        assert.equal(res.status, 404, `${what} mit ${hash ? 'Box-Hash' : 'leerem Token'}`);
        check(`alive.php ${what} (404, ${hash ? 'Box-Hash' : 'leeres Token'})`, res);
      }
    }
  });
});
