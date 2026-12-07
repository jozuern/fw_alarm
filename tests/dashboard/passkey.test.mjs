// Tests für web/assets/app/passkey.js (FW.passkey, Passkey-Spec §5.1, §5.2,
// §12): base64url, Optionen in Bytes wandeln, Antworten in Formularfelder,
// die Anmeldeseite (Knopf, Optionen vorab, get() im Klick, Meldungen) und
// die zwei Schritte der Anlage. Ohne Browser: navigator.credentials, fetch,
// location, performance und das Dokument sind Attrappen.
import test from 'node:test';
import assert from 'node:assert/strict';
import { loadScripts, plain } from './helpers.mjs';

const FILES = ['web/assets/app/api.js', 'web/assets/app/passkey.js'];

const bytes = (...list) => Uint8Array.from(list).buffer;
const view = (buf) => Array.from(new Uint8Array(buf));
const isBuffer = (v) => Object.prototype.toString.call(v) === '[object ArrayBuffer]';
const flush = async () => { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); };

function reply(status, body) {
  return {
    status,
    ok: status >= 200 && status < 300,
    text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
  };
}

class FakeFormData {
  constructor() { this.map = new Map(); }
  set(key, value) { this.map.set(key, String(value)); }
  get(key) { return this.map.has(key) ? this.map.get(key) : null; }
}

// Ein Element mit dem, was passkey.js braucht: Klassen, Kinder, Text, Klick.
function element(tag) {
  const classes = new Set();
  const e = {
    tagName: tag, children: [], className: '', attrs: {}, listeners: {}, disabled: false, own: '',
    classList: { add: (c) => classes.add(c), remove: (c) => classes.delete(c), contains: (c) => classes.has(c) },
    setAttribute(k, v) { this.attrs[k] = String(v); },
    appendChild(c) { this.children.push(c); return c; },
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); },
    get textContent() { return this.own + this.children.map((c) => c.textContent).join(''); },
    set textContent(v) { this.children = []; this.own = String(v); },
  };
  return e;
}

// Die Anmeldeseite mit Passkeys: Knopf und „oder mit Passwort“ versteckt,
// Meldungszeile leer. meta = false: ohne <meta name="passkey">.
function loginDoc({ meta = true } = {}) {
  const button = element('button');
  button.classList.add('is-hidden');
  const or = element('p');
  or.classList.add('is-hidden');
  const msg = element('p');
  msg.className = 'msg login-passkey-msg';
  const ids = { 'passkey-login': button, 'passkey-msg': msg };
  const doc = {
    button, or, msg,
    getElementById: (id) => ids[id] || null,
    querySelector: (sel) => {
      if (sel === 'meta[name="passkey"]') return meta ? { getAttribute: (n) => (n === 'content' ? '1' : null) } : null;
      if (sel === '.login-or') return or;
      return null;
    },
    createElement: (tag) => element(tag),
  };
  // Klick wie im Browser; liefert, was der Handler zurückgibt (sein Ablauf).
  doc.click = () => button.listeners.click.map((fn) => fn({ preventDefault() {} }))[0];
  return doc;
}

const LOGIN_OPTIONS = (challenge = 'Y2hhbGxlbmdl') => ({
  ok: true,
  publicKey: { challenge, rpId: 'alarm.example.org', timeout: 120000, userVerification: 'required', allowCredentials: [] },
});

// Eine Antwort des Browsers auf get(): ArrayBuffer wie im Browser.
const ASSERTION = {
  id: '-_8',
  rawId: bytes(0xfb, 0xff),
  type: 'public-key',
  response: {
    clientDataJSON: bytes(1, 2, 3),
    authenticatorData: bytes(4, 5),
    signature: bytes(6),
    userHandle: bytes(0xff, 0xfe, 0xfd, 0xfc),
  },
};

// Prüfstand: fetch beantwortet index.php nach action aus der Liste answers
// (je action eine Reihe, die letzte bleibt stehen); navigator.credentials
// zeichnet Aufrufe auf.
function bench({ answers = {}, get, create, supported = true } = {}) {
  const calls = [];
  const queues = Object.fromEntries(Object.entries(answers).map(([k, v]) => [k, [...v]]));
  const clock = { t: 1000 };
  const creds = { getCalls: [], createCalls: [] };
  const globals = {
    FormData: FakeFormData,
    performance: { now: () => clock.t },
    location: { href: 'index.php?alt' },
    console: { error() {}, log() {} },
    setTimeout, clearTimeout,
    fetch: async (url, opts = {}) => {
      let fields;
      if (typeof opts.body === 'string') fields = Object.fromEntries(new URLSearchParams(opts.body));
      else if (opts.body instanceof FakeFormData) fields = Object.fromEntries(opts.body.map);
      else fields = {};
      calls.push({ url, opts, fields });
      const q = queues[fields.action] || [];
      const next = q.length > 1 ? q.shift() : q[0];
      if (!next) throw new TypeError('Failed to fetch');
      if (next === 'network') throw new TypeError('Failed to fetch');
      return reply(next[0], next[1]);
    },
    navigator: {
      credentials: {
        get: (o) => { creds.getCalls.push(o); return get ? get(o) : Promise.resolve(ASSERTION); },
        create: (o) => { creds.createCalls.push(o); return create ? create(o) : Promise.resolve(null); },
      },
    },
  };
  if (supported) globals.PublicKeyCredential = function PublicKeyCredential() {};
  const ctx = loadScripts(FILES, globals);
  return { ctx, P: ctx.FW.passkey, calls, clock, creds };
}

const domError = (name) => Object.assign(new Error(name), { name });

// ---- base64url -------------------------------------------------------------

test('base64url hin und zurück: 0 bis 3 und 32 Bytes, - und _, ohne =', () => {
  const { P } = bench();
  const cases = [[], [0], [0xfb], [0xfb, 0xff], [0xfb, 0xff, 0xbf], Array.from({ length: 32 }, (_, i) => (i * 37 + 250) % 256)];
  for (const list of cases) {
    const s = P.toB64url(Uint8Array.from(list).buffer);
    assert.equal(s, Buffer.from(list).toString('base64url'), `Bytes ${list}`);
    assert.doesNotMatch(s, /[=+/]/);
    assert.deepEqual(view(P.fromB64url(s)), list);
    assert.ok(isBuffer(P.fromB64url(s)), 'ArrayBuffer');
  }
  assert.equal(P.toB64url(Uint8Array.from([0xfb, 0xff])), '-_8', 'auch ein Uint8Array');
  assert.deepEqual(view(P.fromB64url('-_8')), [0xfb, 0xff]);
  for (const bad of ['+/8', '-_8=', 'A', 'ab c', 'äb']) {
    assert.throws(() => P.fromB64url(bad), `kein base64url: ${bad}`);
  }
});

// ---- Optionen und Antworten ------------------------------------------------

test('decodeRequest wandelt nur challenge und allowCredentials[].id, die Vorlage bleibt', () => {
  const { P } = bench();
  const pk = { ...LOGIN_OPTIONS('AQID').publicKey, allowCredentials: [{ type: 'public-key', id: '-_8' }] };
  const before = JSON.stringify(pk);
  const out = P.decodeRequest(pk);
  assert.ok(isBuffer(out.challenge));
  assert.deepEqual(view(out.challenge), [1, 2, 3]);
  assert.deepEqual(view(out.allowCredentials[0].id), [0xfb, 0xff]);
  assert.equal(out.allowCredentials[0].type, 'public-key');
  assert.equal(out.rpId, 'alarm.example.org');
  assert.equal(out.timeout, 120000);
  assert.equal(out.userVerification, 'required');
  assert.equal(JSON.stringify(pk), before, 'Vorlage unverändert');
});

test('decodeCreation wandelt challenge, user.id und excludeCredentials[].id', () => {
  const { P } = bench();
  const pk = {
    rp: { id: 'alarm.example.org', name: 'Alarm-Wächter' },
    user: { id: 'AAEC', name: 'admin', displayName: 'Alarm-Wächter (Admin)' },
    challenge: 'AQID',
    pubKeyCredParams: [{ type: 'public-key', alg: -7 }, { type: 'public-key', alg: -257 }],
    timeout: 120000,
    excludeCredentials: [{ type: 'public-key', id: '-_8' }],
    authenticatorSelection: { residentKey: 'required', requireResidentKey: true, userVerification: 'required' },
    attestation: 'none',
  };
  const before = JSON.stringify(pk);
  const out = P.decodeCreation(pk);
  assert.deepEqual(view(out.challenge), [1, 2, 3]);
  assert.deepEqual(view(out.user.id), [0, 1, 2]);
  assert.equal(out.user.name, 'admin');
  assert.equal(out.user.displayName, 'Alarm-Wächter (Admin)');
  assert.deepEqual(view(out.excludeCredentials[0].id), [0xfb, 0xff]);
  assert.deepEqual(plain(out.rp), pk.rp);
  assert.deepEqual(plain(out.pubKeyCredParams), pk.pubKeyCredParams);
  assert.deepEqual(plain(out.authenticatorSelection), pk.authenticatorSelection);
  assert.equal(out.attestation, 'none');
  assert.equal(JSON.stringify(pk), before, 'Vorlage unverändert');
});

test('encodeAssertion und encodeAttestation: die Felder des Servers', () => {
  const { P } = bench();
  assert.deepEqual(plain(P.encodeAssertion(ASSERTION)), {
    id: '-_8', client_data: 'AQID', authenticator_data: 'BAU', signature: 'Bg', user_handle: '__79_A',
  });
  const att = { rawId: bytes(1), response: { clientDataJSON: bytes(1, 2, 3), attestationObject: bytes(0xa0) } };
  assert.deepEqual(plain(P.encodeAttestation(att)), { client_data: 'AQID', attestation_object: 'oA' });
});

test('supported(): ohne PublicKeyCredential nein, sonst ja', () => {
  assert.equal(bench({ supported: false }).P.supported(), false);
  assert.equal(bench().P.supported(), true);
});

test('errorText: Abbruch und schon vorhandener Passkey', () => {
  const { P } = bench();
  assert.equal(P.errorText(domError('NotAllowedError')), 'Abgebrochen.');
  assert.equal(P.errorText(domError('InvalidStateError')), 'Auf diesem Gerät gibt es schon einen Passkey für dieses Konto.');
  assert.match(P.errorText(domError('SecurityError')), /SecurityError/);
  assert.equal(typeof P.errorText(null), 'string');
});

test('ohne document geladen: kein Fehler, nichts geholt', () => {
  const { calls } = bench();
  assert.equal(calls.length, 0);
});

// ---- Anmeldeseite ------------------------------------------------------------

test('Anmeldeseite ohne meta passkey: Knopf bleibt versteckt, nichts geholt', async () => {
  const { P, calls } = bench({ answers: { passkey_options: [[200, LOGIN_OPTIONS()]] } });
  const doc = loginDoc({ meta: false });
  P.initLoginPage(doc);
  await flush();
  assert.equal(doc.button.classList.contains('is-hidden'), true);
  assert.equal(doc.or.classList.contains('is-hidden'), true);
  assert.equal(doc.button.listeners.click, undefined);
  assert.equal(calls.length, 0);
});

test('Anmeldeseite ohne WebAuthn im Browser: Knopf bleibt versteckt', async () => {
  const { P, calls } = bench({ supported: false, answers: { passkey_options: [[200, LOGIN_OPTIONS()]] } });
  const doc = loginDoc();
  P.initLoginPage(doc);
  await flush();
  assert.equal(doc.button.classList.contains('is-hidden'), true);
  assert.equal(calls.length, 0);
});

test('Anmelden: Optionen beim Laden, get() direkt im Klick, die fünf Felder, dann index.php', async () => {
  const { P, calls, creds, ctx } = bench({
    answers: { passkey_options: [[200, LOGIN_OPTIONS('AQID')]], passkey_login: [[200, { ok: true, redirect: 'index.php' }]] },
  });
  const doc = loginDoc();
  P.initLoginPage(doc);
  assert.equal(doc.button.classList.contains('is-hidden'), false, 'Knopf sichtbar');
  assert.equal(doc.or.classList.contains('is-hidden'), false, '„oder mit Passwort“ sichtbar');
  await flush();
  assert.equal(calls.length, 1, 'Optionen vorab geholt');
  assert.equal(calls[0].url, 'index.php');
  assert.equal(calls[0].opts.method, 'POST');
  assert.equal(calls[0].opts.credentials, 'same-origin');
  assert.equal(calls[0].opts.headers['Content-Type'], 'application/x-www-form-urlencoded');
  assert.deepEqual(calls[0].fields, { action: 'passkey_options' });

  const run = doc.click();
  assert.equal(creds.getCalls.length, 1, 'get() noch im Klick – ohne Warten');
  assert.deepEqual(view(creds.getCalls[0].publicKey.challenge), [1, 2, 3]);
  assert.equal(creds.getCalls[0].publicKey.rpId, 'alarm.example.org');
  await run;
  const login = calls[1];
  assert.deepEqual(login.fields, {
    action: 'passkey_login', id: '-_8', client_data: 'AQID', authenticator_data: 'BAU', signature: 'Bg', user_handle: '__79_A',
  });
  assert.equal(login.opts.credentials, 'same-origin');
  assert.equal(ctx.location.href, 'index.php');
});

for (const [what, answer, kind, text] of [
  ['401', [401, { ok: false, code: 'passkey' }], 'error', 'Anmeldung mit Passkey fehlgeschlagen – bitte mit Passwort anmelden.'],
  ['429', [429, { ok: false, code: 'blocked' }], 'error', 'Zu viele Fehlversuche von dieser Adresse – bitte später erneut versuchen.'],
  ['403', [403, { ok: false, code: 'forbidden' }], 'error', 'Anmeldung nur direkt über diese Seite möglich.'],
  ['404 (Passkeys inzwischen aus)', [404, { ok: false, code: 'passkey_off' }], 'error',
    'Anmeldung mit Passkey fehlgeschlagen – bitte mit Passwort anmelden.'],
  ['503 busy (Menge der verbrauchten Challenges voll)', [503, { ok: false, code: 'busy' }], 'error',
    'Gerade zu viele Anmeldungen mit Passkey – bitte in ein paar Minuten noch einmal versuchen oder mit Passwort anmelden.'],
  ['503 ohne JSON', [503, '<html>Service Unavailable</html>'], 'error', 'Server nicht erreichbar – bitte noch einmal versuchen.'],
  ['403 ohne JSON (etwa Cloudflare)', [403, '<html>Forbidden</html>'], 'error', 'Server nicht erreichbar – bitte noch einmal versuchen.'],
  ['429 ohne JSON (etwa Cloudflare)', [429, '<html>Too Many Requests</html>'], 'error', 'Server nicht erreichbar – bitte noch einmal versuchen.'],
  ['403 mit fremdem code', [403, { ok: false, code: 'csrf' }], 'error', 'Server nicht erreichbar – bitte noch einmal versuchen.'],
  ['500', [500, 'kaputt'], 'error', 'Server nicht erreichbar – bitte noch einmal versuchen.'],
  ['Netz', 'network', 'error', 'Server nicht erreichbar – bitte noch einmal versuchen.'],
]) {
  test(`Anmelden abgelehnt (${what}): Meldung, Knopf wieder frei, neue Optionen`, async () => {
    const { P, calls, ctx } = bench({ answers: { passkey_options: [[200, LOGIN_OPTIONS()]], passkey_login: [answer] } });
    const doc = loginDoc();
    P.initLoginPage(doc);
    await flush();
    const run = doc.click();
    assert.equal(doc.button.disabled, true, 'während des Versuchs gesperrt');
    await run;
    await flush();
    assert.equal(doc.msg.textContent, (kind === 'error' ? '✕' : '') + text);
    assert.match(doc.msg.className, new RegExp(`\\bmsg-${kind}\\b`));
    assert.match(doc.msg.className, /\blogin-passkey-msg\b/);
    assert.equal(doc.button.disabled, false);
    assert.equal(ctx.location.href, 'index.php?alt', 'nicht weitergeleitet');
    assert.deepEqual(calls.map((c) => c.fields.action), ['passkey_options', 'passkey_login', 'passkey_options'],
      'die benutzten Optionen werden ersetzt');
  });
}

test('Abbruch (NotAllowedError): „Abgebrochen.“, nichts gesendet, Optionen bleiben', async () => {
  const { P, calls, creds } = bench({
    answers: { passkey_options: [[200, LOGIN_OPTIONS()]] },
    get: () => Promise.reject(domError('NotAllowedError')),
  });
  const doc = loginDoc();
  P.initLoginPage(doc);
  await flush();
  await doc.click();
  assert.equal(doc.msg.textContent, 'Abgebrochen.');
  assert.match(doc.msg.className, /\bmsg-info\b/);
  assert.deepEqual(calls.map((c) => c.fields.action), ['passkey_options']);
  doc.click();
  assert.equal(creds.getCalls.length, 2, 'der nächste Klick nimmt dieselben Optionen sofort');
});

test('anderer Fehler des Browsers: Satz der gescheiterten Anmeldung', async () => {
  const { P } = bench({ answers: { passkey_options: [[200, LOGIN_OPTIONS()]] }, get: () => Promise.reject(domError('SecurityError')) });
  const doc = loginDoc();
  P.initLoginPage(doc);
  await flush();
  await doc.click();
  assert.equal(doc.msg.textContent, '✕Anmeldung mit Passkey fehlgeschlagen – bitte mit Passwort anmelden.');
});

test('Optionen älter als 240 s: neu geholt; lehnt get() danach ab, „Bitte noch einmal tippen.“ – der nächste Klick geht sofort', async () => {
  let refuse = true;
  const { P, calls, clock, creds, ctx } = bench({
    answers: {
      passkey_options: [[200, LOGIN_OPTIONS('AQID')], [200, LOGIN_OPTIONS('BAUG')]],
      passkey_login: [[200, { ok: true, redirect: 'index.php' }]],
    },
    get: () => (refuse ? Promise.reject(domError('NotAllowedError')) : Promise.resolve(ASSERTION)),
  });
  const doc = loginDoc();
  P.initLoginPage(doc);
  await flush();
  clock.t += 240001;
  const run = doc.click();
  assert.equal(creds.getCalls.length, 0, 'alte Optionen nicht benutzt');
  await run;
  assert.deepEqual(calls.map((c) => c.fields.action), ['passkey_options', 'passkey_options']);
  assert.equal(creds.getCalls.length, 1);
  assert.deepEqual(view(creds.getCalls[0].publicKey.challenge), [4, 5, 6], 'mit den frischen Optionen');
  assert.equal(doc.msg.textContent, '!Bitte noch einmal tippen.');
  assert.match(doc.msg.className, /\bmsg-warn\b/);

  refuse = false;
  const second = doc.click();
  assert.equal(creds.getCalls.length, 2, 'jetzt get() direkt im Klick');
  assert.deepEqual(view(creds.getCalls[1].publicKey.challenge), [4, 5, 6]);
  assert.equal(doc.msg.textContent, '', 'Meldung beim neuen Versuch geleert');
  await second;
  assert.equal(ctx.location.href, 'index.php');
});

test('Optionen genau 240 s alt: noch benutzt; eine Millisekunde später neu geholt', async () => {
  const { P, calls, clock } = bench({ answers: { passkey_options: [[200, LOGIN_OPTIONS()]] }, get: () => Promise.reject(domError('NotAllowedError')) });
  const doc = loginDoc();
  P.initLoginPage(doc);
  await flush();
  clock.t += 240000;
  await doc.click();
  assert.equal(calls.length, 1);
  clock.t += 1;
  await doc.click();
  assert.equal(calls.length, 2);
});

test('Vorab-Holen gescheitert (429): der Klick holt neu und sagt es', async () => {
  const { P, calls, creds } = bench({ answers: { passkey_options: [[429, { ok: false, code: 'blocked' }]] } });
  const doc = loginDoc();
  P.initLoginPage(doc);
  await flush();
  assert.equal(doc.msg.textContent, '', 'beim Laden noch keine Meldung');
  await doc.click();
  assert.equal(calls.length, 2);
  assert.equal(creds.getCalls.length, 0);
  assert.equal(doc.msg.textContent, '✕Zu viele Fehlversuche von dieser Adresse – bitte später erneut versuchen.');
});

test('Vorab-Holen mit 429 ohne JSON: kein Satz der Sperre, sondern „Server nicht erreichbar“', async () => {
  const { P } = bench({ answers: { passkey_options: [[429, '<html>Too Many Requests</html>']] } });
  const doc = loginDoc();
  P.initLoginPage(doc);
  await flush();
  await doc.click();
  assert.equal(doc.msg.textContent, '✕Server nicht erreichbar – bitte noch einmal versuchen.');
});

test('ein zweiter Klick während des Versuchs tut nichts', async () => {
  let release;
  const { P, creds } = bench({ answers: { passkey_options: [[200, LOGIN_OPTIONS()]] }, get: () => new Promise((r) => { release = r; }) });
  const doc = loginDoc();
  P.initLoginPage(doc);
  await flush();
  const run = doc.click();
  doc.click();
  assert.equal(creds.getCalls.length, 1);
  release(null);
  await run;
  assert.equal(doc.msg.textContent, 'Abgebrochen.', 'null vom Browser = abgebrochen');
});

// ---- Anlage (Einstellungen) --------------------------------------------------

const REGISTER_OPTIONS = {
  rp: { id: 'alarm.example.org', name: 'Alarm-Wächter' },
  user: { id: 'AAEC', name: 'admin', displayName: 'Alarm-Wächter (Admin)' },
  challenge: 'AQID',
  pubKeyCredParams: [{ type: 'public-key', alg: -7 }],
  timeout: 120000,
  excludeCredentials: [],
  authenticatorSelection: { residentKey: 'required', requireResidentKey: true, userVerification: 'required' },
  attestation: 'none',
};

test('prepare: Name und Passwort über FW.api (CSRF), liefert die Optionen unverändert', async () => {
  const { ctx, P, calls } = bench({ answers: { passkey_register_options: [[200, { ok: true, publicKey: REGISTER_OPTIONS }]] } });
  ctx.FW.api.setCsrf('tok');
  const res = await P.prepare('iPhone', 'geheim');
  assert.deepEqual(plain(res), { ok: true, publicKey: REGISTER_OPTIONS });
  assert.equal(calls[0].url, 'dashboard_api.php');
  assert.equal(calls[0].opts.headers['X-CSRF-Token'], 'tok');
  assert.deepEqual(calls[0].fields, { action: 'passkey_register_options', label: 'iPhone', password: 'geheim' });
});

for (const [answer, code, message] of [
  [[403, { ok: false, code: 'password' }], 'password', 'Passwort falsch.'],
  [[429, { ok: false, code: 'blocked' }], 'blocked', 'Zu viele Fehlversuche von dieser Adresse – bitte später erneut versuchen.'],
  [[503, { ok: false, code: 'busy' }], 'busy', 'Gerade zu viele Anmeldungen gleichzeitig – bitte in ein paar Sekunden noch einmal versuchen.'],
  [[400, { ok: false, code: 'label' }], 'label', 'Name ungültig – 1 bis 40 Zeichen, ohne Steuer- und unsichtbare Zeichen.'],
  [[409, { ok: false, code: 'passkey_limit' }], 'passkey_limit', 'Höchstzahl erreicht – erst einen Passkey löschen.'],
  [[409, { ok: false, code: 'passkey_off' }], 'passkey_off', 'Passkeys sind auf diesem Server gerade nicht möglich.'],
  [[429, { ok: false, code: 'too_many' }], 'too_many', 'Zu viele neue Passkeys von dieser Adresse in der letzten Stunde – bitte später noch einmal versuchen.'],
  [[200, { ok: false, code: 'emergency', message: 'Fehler: Notbetrieb – X.' }], 'emergency', 'Fehler: Notbetrieb – X.'],
]) {
  test(`prepare abgelehnt: ${code}`, async () => {
    const { P } = bench({ answers: { passkey_register_options: [answer] } });
    assert.deepEqual(plain(await P.prepare('iPhone', 'geheim')), { ok: false, code, message });
  });
}

test('prepare ohne Verbindung: Satz von FW.api, nie das Passwort', async () => {
  const { P } = bench({ answers: {} });
  const res = await P.prepare('iPhone', 'geheim');
  assert.equal(res.ok, false);
  assert.equal(res.code, 'network');
  assert.doesNotMatch(JSON.stringify(res), /geheim/);
});

test('create: create() noch im Aufruf, dann label, client_data, attestation_object über FW.api', async () => {
  const att = { rawId: bytes(1), response: { clientDataJSON: bytes(1, 2, 3), attestationObject: bytes(0xa0) } };
  const { P, calls, creds } = bench({
    answers: { passkey_register: [[200, { ok: true, id: 'abc' }]] },
    create: () => Promise.resolve(att),
  });
  const run = P.create(REGISTER_OPTIONS, 'iPhone');
  assert.equal(creds.createCalls.length, 1, 'create() ohne Warten');
  const pk = creds.createCalls[0].publicKey;
  assert.deepEqual(view(pk.challenge), [1, 2, 3]);
  assert.deepEqual(view(pk.user.id), [0, 1, 2]);
  assert.deepEqual(plain(await run), { ok: true, id: 'abc' });
  assert.deepEqual(calls[0].fields, { action: 'passkey_register', label: 'iPhone', client_data: 'AQID', attestation_object: 'oA' });
});

for (const [name, message] of [
  ['NotAllowedError', 'Abgebrochen – nichts angelegt.'],
  ['InvalidStateError', 'Auf diesem Gerät gibt es schon einen Passkey für dieses Konto.'],
]) {
  test(`create: ${name} im Browser – nichts gesendet`, async () => {
    const { P, calls } = bench({ create: () => Promise.reject(domError(name)) });
    assert.deepEqual(plain(await P.create(REGISTER_OPTIONS, 'iPhone')), { ok: false, code: 'browser', error: name, message });
    assert.equal(calls.length, 0);
  });
}

test('create: null vom Browser = abgebrochen, nichts gesendet', async () => {
  const { P, calls } = bench({ create: () => Promise.resolve(null) });
  assert.deepEqual(plain(await P.create(REGISTER_OPTIONS, 'iPhone')),
    { ok: false, code: 'browser', error: 'NotAllowedError', message: 'Abgebrochen – nichts angelegt.' });
  assert.equal(calls.length, 0);
});

test('create: Server lehnt ab (passkey_exists, passkey_invalid, too_many)', async () => {
  const att = { rawId: bytes(1), response: { clientDataJSON: bytes(1), attestationObject: bytes(2) } };
  for (const [code, message, status] of [['passkey_exists', 'Diesen Passkey gibt es schon.', 409],
    ['passkey_invalid', 'Der Server hat den Passkey nicht angenommen – nichts angelegt.', 400],
    ['too_many', 'Zu viele neue Passkeys von dieser Adresse in der letzten Stunde – nichts angelegt; bitte später noch einmal versuchen.', 429]]) {
    const { P } = bench({ answers: { passkey_register: [[status, { ok: false, code }]] }, create: () => Promise.resolve(att) });
    assert.deepEqual(plain(await P.create(REGISTER_OPTIONS, 'iPhone')), { ok: false, code, message });
  }
});

// Wurde das Passwort mitten in der Anlage geändert, gilt die Sitzung nicht
// mehr: Der Server antwortet wie einer abgelaufenen Sitzung (401) – die
// Seite sagt das und lädt die Anmeldung (FW.api), nichts angelegt.
test('create: 401 (Passwort inzwischen geändert) – Sitzung abgelaufen', async () => {
  const att = { rawId: bytes(1), response: { clientDataJSON: bytes(1), attestationObject: bytes(2) } };
  const { P } = bench({ answers: { passkey_register: [[401, { ok: false }]] }, create: () => Promise.resolve(att) });
  assert.deepEqual(plain(await P.create(REGISTER_OPTIONS, 'iPhone')), {
    ok: false, code: 'auth', message: 'Sitzung abgelaufen – die Anmeldeseite wird geladen…',
  });
});

// Die Anlage scheitert an der Last des Servers (Menge der verbrauchten
// Challenges voll): ein eigener Satz – nicht der der Passwortprüfung
// („ein paar Sekunden“), denn das kann bis zu 5 Minuten dauern.
test('create: 503 busy – nichts angelegt, in ein paar Minuten noch einmal', async () => {
  const att = { rawId: bytes(1), response: { clientDataJSON: bytes(1), attestationObject: bytes(2) } };
  const { P } = bench({ answers: { passkey_register: [[503, { ok: false, code: 'busy' }]] }, create: () => Promise.resolve(att) });
  assert.deepEqual(plain(await P.create(REGISTER_OPTIONS, 'iPhone')), {
    ok: false, code: 'busy',
    message: 'Gerade zu viele Anmeldungen mit Passkey – nichts angelegt; bitte in ein paar Minuten noch einmal versuchen.',
  });
});
