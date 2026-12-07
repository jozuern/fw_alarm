// Passkeys in einem echten Browser (Passkey-Spec §5, §12, §14 Punkt 3):
// Chrome mit dem virtuellen Authenticator des DevTools-Protokolls
// (WebAuthn.addVirtualAuthenticator) gegen den Prüfstand. Passkeys gibt es
// nur mit public_base_url https oder http://localhost – das Szenario setzt
// sie auf http://localhost:<port> und ruft die Seiten über localhost auf.
//
// Fälle:
//   no-webauthn     Seite ohne PublicKeyCredential: kein Knopf, Passwort geht
//   add-and-login   iPhone-Breite: Passwort → Einstellungen → Passkeys →
//                   „iPhone“ anlegen → in der Liste; abmelden; Knopf → App
//   rs256           Seite verlangt nur RS256 (−257) → angelegt mit RS256 –
//                   oder ein vermerktes Auslassen, wenn Chrome anders wählt
//   eddsa-refused   nur EdDSA (−8) → passkey_invalid, nichts angelegt – oder
//                   ein vermerktes Auslassen, wenn Chrome kein EdDSA anlegt
//   delete-current  Passkey der eigenen Sitzung löschen → Anmeldeseite
//
// Mit FW_RECORD_FIXTURES=1 schreibt es die gesendeten Felder der Anlage
// (ES256, RS256, die abgelehnte EdDSA mit expect algAllowed) und der
// Anmeldung (ES256) samt dem gespeicherten Schlüssel als Prüf-Daten nach
// internal/webauthn/testdata/ (TestRecordedFixtures).
// Sie enthalten nur Test-Schlüssel des virtuellen Authenticators für
// localhost – keine Geheimnisse.
//
// passkeys.json liest das Szenario nur (backend.files): Algorithmus und
// öffentlichen Schlüssel nennt keine Antwort des Servers.
import { mkdirSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const RECORD = process.env.FW_RECORD_FIXTURES === '1';
const FIXTURES = resolve(dirname(fileURLToPath(import.meta.url)), '../../../../internal/webauthn/testdata');
const ALG_ES256 = -7;
const ALG_RS256 = -257;

const q = (s) => JSON.stringify(s);
const text = (page, sel) => page.eval(`(document.querySelector(${q(sel)})?.textContent || '').replace(/\\s+/g, ' ').trim()`);

// Seite neu laden: Ein reiner Wechsel des #-Teils löst kein load-Ereignis aus.
async function open(page, base, hash) {
  await page.goto('about:blank');
  await page.goto(`${base}/index.php${hash}`);
}

// Wie ein Tipp des Nutzers: Runtime.evaluate mit Nutzer-Geste (WebAuthn
// darf eine verlangen).
async function gesture(page, expr) {
  const r = await page.send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true, userGesture: true });
  if (r.exceptionDetails) throw new Error('eval: ' + (r.exceptionDetails.exception?.description || r.exceptionDetails.text));
  return r.result.value;
}
const tap = (page, sel) => gesture(page, `document.querySelector(${q(sel)}).click()`);

// Feld fokussieren, Inhalt markieren und wie per Tastatur ersetzen.
async function typeInto(page, sel, value) {
  await page.waitFor(`!!document.querySelector(${q(sel)})`);
  await page.eval(`(() => { const el = document.querySelector(${q(sel)}); el.focus(); el.select(); })()`);
  await page.send('Input.insertText', { text: value });
}

async function settle(page) {
  await page.waitFor(`Array.from(document.querySelectorAll('.sheet')).every((s) => s.getAnimations().every((a) => a.playState !== 'running'))`);
}

// Design des Geräts (localStorage fwAlarm.theme) für die nächste geladene Seite.
const setTheme = (page, theme) => page.eval(`localStorage.setItem('fwAlarm.theme', ${q(theme)})`);

// Zeilen der Passkey-Liste: [{ id, label, current }].
const rows = (page) => page.eval(`Array.from(document.querySelectorAll('#pk-list .pk-row')).map((r) => ({
  id: r.id.replace(/^pk-/, ''), label: r.querySelector('.row-label').textContent.trim(), current: !!r.querySelector('.pk-current') }))`);
const hasRow = (label) => `Array.from(document.querySelectorAll('#pk-list .pk-row .row-label')).some((l) => l.textContent.trim() === ${q(label)})`;

// Formularfelder einer mitgeschnittenen POST-Anfrage (urlencoded oder multipart).
function parseForm(body, type) {
  const m = /boundary=("?)([^";]+)\1/i.exec(type || '');
  if (!m) return Object.fromEntries(new URLSearchParams(body));
  const out = {};
  for (const part of body.split('--' + m[2])) {
    const f = /^\r\nContent-Disposition: form-data; name="([^"]+)"\r\n\r\n([\s\S]*)\r\n$/i.exec(part);
    if (f) out[f[1]] = f[2];
  }
  return out;
}
const header = (headers, name) => Object.entries(headers || {}).find(([k]) => k.toLowerCase() === name)?.[1] || '';

// Schneidet die POST-Anfragen der Seite mit: liefert eine Funktion, die die
// Felder aller Anfragen mit action=<action> liefert.
function recordPosts(page) {
  const posts = [];
  page.on('Network.requestWillBeSent', (p) => {
    const r = p.request;
    if (r.method !== 'POST') return;
    const body = (async () => {
      if (typeof r.postData === 'string') return r.postData;
      if (Array.isArray(r.postDataEntries)) return r.postDataEntries.map((e) => Buffer.from(e.bytes || '', 'base64').toString('utf8')).join('');
      if (r.hasPostData) {
        try { return (await page.send('Network.getRequestPostData', { requestId: p.requestId })).postData; } catch { return ''; }
      }
      return '';
    })();
    posts.push(body.then((b) => parseForm(b, header(r.headers, 'content-type'))));
  });
  return async (action) => (await Promise.all(posts)).filter((f) => f.action === action);
}

// Der gespeicherte Eintrag eines Passkeys (passkeys.json, nur gelesen).
function stored(backend, label) {
  const doc = backend.files.read('passkeys.json');
  return { doc, entry: doc ? doc.entries.find((e) => e.label === label) : undefined };
}

function writeFixture(file, doc) {
  mkdirSync(FIXTURES, { recursive: true });
  const path = join(FIXTURES, `${file}.json`);
  writeFileSync(path, `${JSON.stringify(doc, null, 2)}\n`);
  console.log('Prüf-Daten:', path);
}

// Anlage mit nur einem Algorithmus, direkt über FW.passkey (prepare, dann
// create mit geänderten pubKeyCredParams) - wie die Seite, nur mit anderer
// Auswahl. Liefert das Ergebnis von create (bzw. prepare, wenn das scheitert).
const createWithOnly = (page, label, alg) => gesture(page, `(async () => {
  const prep = await FW.passkey.prepare(${q(label)}, 'test');
  if (!prep.ok) return Object.assign({ stage: 'prepare' }, prep);
  const publicKey = Object.assign({}, prep.publicKey, { pubKeyCredParams: [{ type: 'public-key', alg: ${alg} }] });
  return FW.passkey.create(publicKey, ${q(label)});
})()`);

export default async function ({ browser, base, backend, assert, shot, config }) {
  // Passkeys an: RP localhost (configure ersetzt die Abweichungen von
  // run.mjs, also config hier noch einmal).
  const lbase = base.replace('://127.0.0.1:', '://localhost:');
  assert(lbase !== base, 'Adresse über localhost: ' + lbase);
  await backend.configure({ ...config, public_base_url: lbase });
  const health = await backend.health();
  assert(/passkey_rp=localhost/.test(health.text), 'health nennt die RP localhost: ' + health.text);
  const origin = lbase;
  const rpID = 'localhost';

  const watch = (page) => {
    const problems = [];
    page.on('Runtime.consoleAPICalled', (p) => {
      if (p.type === 'error' || p.type === 'assert') problems.push('console: ' + p.args.map((a) => a.value ?? a.description).join(' '));
    });
    page.on('Runtime.exceptionThrown', (p) => problems.push('exception: ' + (p.exceptionDetails.exception?.description || p.exceptionDetails.text)));
    page.on('Log.entryAdded', (p) => {
      if (p.entry.level === 'error' && p.entry.source !== 'network') problems.push('log: ' + p.entry.text + ' ' + (p.entry.url || ''));
    });
    return problems;
  };

  // ---- no-webauthn: Browser ohne PublicKeyCredential ----------------------
  {
    const bare = await browser.newPage();
    await bare.send('Log.enable');
    const problems = watch(bare);
    await bare.send('Page.addScriptToEvaluateOnNewDocument', { source: 'delete window.PublicKeyCredential;' });
    await bare.viewport({ width: 390, height: 844, mobile: true, scale: 2 });
    await bare.goto(`${lbase}/index.php`);
    await bare.waitFor(`!!document.querySelector('#passkey-login')`);
    assert(await bare.eval(`document.querySelector('meta[name="passkey"]')?.getAttribute('content') === '1'`), 'no-webauthn: Server bietet Passkeys an');
    assert(await bare.eval(`typeof window.PublicKeyCredential === 'undefined' && !!(window.FW && FW.passkey)`), 'no-webauthn: passkey.js geladen, WebAuthn fehlt');
    assert(await bare.eval(`document.querySelector('#passkey-login').classList.contains('is-hidden')
      && document.querySelector('.login-or').classList.contains('is-hidden')
      && getComputedStyle(document.querySelector('#passkey-login')).display === 'none'`), 'no-webauthn: kein Knopf, kein „oder mit Passwort“');
    await shot(bare, 'no-webauthn');
    await bare.login(lbase, 'admin', 'test');
    await bare.waitFor(`!!document.querySelector('.tabbar')`, 10000);
    assert(problems.length === 0, 'no-webauthn: keine Konsolenfehler:\n' + problems.join('\n'));
    await bare.goto('about:blank');
  }

  // ---- add-and-login: iPhone-Breite ---------------------------------------
  const page = await browser.newPage();
  await page.send('Log.enable');
  await page.send('Network.enable');
  const problems = watch(page);
  const posted = recordPosts(page);
  // Genaue Fassung für die Prüf-Daten (navigator.userAgent nennt nur die Hauptnummer).
  const browserName = (await page.send('Browser.getVersion')).product || 'Chrome';
  await page.viewport({ width: 390, height: 844, mobile: true, scale: 2 });
  let auth = await page.addVirtualAuthenticator();

  // Die Cookies teilen sich alle Seiten des Browsers: erst abmelden.
  await page.send('Network.clearBrowserCookies');
  await page.login(lbase, 'admin', 'test');
  await page.waitFor(`!!document.querySelector('.tabbar')`, 10000);
  await setTheme(page, 'dark');
  await open(page, lbase, '#/einstellungen/passkeys');
  await page.waitFor(`!!document.querySelector('#pk-add') && !!document.querySelector('.pk-empty')`, 10000);
  await shot(page, 'empty');

  await page.click('#pk-add');
  await settle(page);
  await typeInto(page, '#pk-label', 'iPhone');
  await typeInto(page, '#pk-password', 'test');
  await page.waitFor(`!document.querySelector('.pk-next').disabled`);
  await page.click('.pk-next');
  await page.waitFor(`!!document.querySelector('#pk-confirm-create')`, 10000);
  await settle(page);
  await shot(page, 'add-confirm');
  await tap(page, '#pk-confirm-create');
  await page.waitFor(hasRow('iPhone'), 15000);
  await page.waitFor(`(document.querySelector('.pk-msg')?.textContent || '').includes('Passkey „iPhone“ angelegt.')`, 5000);
  await page.waitFor(`!document.querySelector('#pk-confirm-create')`, 5000);   // Blatt zu

  const es = stored(backend, 'iPhone');
  assert(es.entry && es.entry.alg === ALG_ES256 && es.entry.role === 'admin', 'add-and-login: ES256 gespeichert: ' + JSON.stringify(es.entry));
  const esRegistration = (await posted('passkey_register')).find((f) => f.label === 'iPhone');
  assert(esRegistration && esRegistration.client_data && esRegistration.attestation_object, 'add-and-login: Anlage mitgeschnitten');
  await shot(page, 'list');
  await setTheme(page, 'light');
  await open(page, lbase, '#/einstellungen/passkeys');
  await page.waitFor(`document.documentElement.dataset.theme === 'light' && ${hasRow('iPhone')}`, 10000);
  await shot(page, 'list-light');
  await setTheme(page, 'dark');

  // Abmelden (Einstellungen → Konto), dann mit dem Passkey anmelden.
  await open(page, lbase, '#/einstellungen');
  await page.waitFor(`!!document.querySelector('#set-logout .row-main')`, 10000);
  await page.waitFor(`(document.querySelector('#set-passkeys .row-value')?.textContent || '').trim() === '1'`, 10000);
  await page.click('#set-logout .row-main');
  await page.waitFor(`!!document.querySelector('#passkey-login') && !document.querySelector('#passkey-login').classList.contains('is-hidden')`, 10000);
  assert(await page.eval(`!document.querySelector('.login-or').classList.contains('is-hidden')`), 'Anmeldeseite: „oder mit Passwort“');
  await shot(page, 'login');
  await setTheme(page, 'light');
  await page.goto(`${lbase}/index.php`);
  await page.waitFor(`document.documentElement.dataset.theme === 'light' && !document.querySelector('#passkey-login').classList.contains('is-hidden')`, 10000);
  await shot(page, 'login-light');
  await setTheme(page, 'dark');
  await page.goto(`${lbase}/index.php`);
  // Den Knopf zeigt passkey.js, sobald es die Optionen holt; sind sie beim
  // Tippen noch nicht da, holt der Klick sie selbst (Chrome braucht dafür
  // keine frische Geste).
  await page.waitFor(`!document.querySelector('#passkey-login').classList.contains('is-hidden')`, 10000);
  await tap(page, '#passkey-login');
  await page.waitFor(`!!document.querySelector('.tabbar')`, 15000);
  const esLogin = (await posted('passkey_login')).at(-1);
  assert(esLogin && esLogin.id === es.entry.credential_id, 'add-and-login: Anmeldung mit dem angelegten Passkey');
  assert(esLogin.user_handle === es.doc.accounts.admin.handle, 'add-and-login: Handle des Admin-Kontos');
  await open(page, lbase, '#/einstellungen/passkeys');
  await page.waitFor(`!!document.querySelector('#pk-list .pk-current')`, 10000);
  const afterLogin = await rows(page);
  assert(afterLogin.length === 1 && afterLogin[0].label === 'iPhone' && afterLogin[0].current, 'Sitzung über den Passkey: ' + JSON.stringify(afterLogin));
  await shot(page, 'current');

  if (RECORD) {
    writeFixture('chrome-es256-registration', {
      name: `${browserName}, virtueller Authenticator (ctap2, internal): Anlage ES256`,
      kind: 'registration', rp_id: rpID, origin,
      client_data_json: esRegistration.client_data, attestation_object: esRegistration.attestation_object,
      expect: 'ok',
    });
    writeFixture('chrome-es256-assertion', {
      name: `${browserName}, virtueller Authenticator (ctap2, internal): Anmeldung ES256`,
      kind: 'assertion', rp_id: rpID, origin,
      client_data_json: esLogin.client_data, authenticator_data: esLogin.authenticator_data,
      signature: esLogin.signature, user_handle: esLogin.user_handle, credential_id: esLogin.id,
      alg: es.entry.alg, public_key_spki: es.entry.public_key,
      stored_sign_count: es.entry.sign_count, backup_eligible: es.entry.backup_eligible,
      expect: 'ok',
    });
  }

  // ---- rs256: nur −257 verlangt -------------------------------------------
  // Ein neuer Authenticator: Auf dem alten liegt schon ein Passkey dieses
  // Kontos (excludeCredentials), und derselbe Handle ersetzte ihn dort.
  await page.removeVirtualAuthenticator(auth);
  auth = await page.addVirtualAuthenticator();
  const rs = await createWithOnly(page, 'Windows', ALG_RS256);
  if (rs && rs.ok) {
    await page.eval('FW.store.loadPasskeys()');
    await page.waitFor(hasRow('Windows'), 10000);
    const entry = stored(backend, 'Windows').entry;
    assert(entry, 'rs256: gespeichert');
    if (entry.alg === ALG_RS256) {
      const reg = (await posted('passkey_register')).find((f) => f.label === 'Windows');
      assert(reg && reg.client_data && reg.attestation_object, 'rs256: Anlage mitgeschnitten');
      if (RECORD) {
        writeFixture('chrome-rs256-registration', {
          name: `${browserName}, virtueller Authenticator (ctap2, internal): Anlage RS256`,
          kind: 'registration', rp_id: rpID, origin,
          client_data_json: reg.client_data, attestation_object: reg.attestation_object,
          expect: 'ok',
        });
      }
    } else {
      console.log(`rs256: ausgelassen – Chrome legte trotz −257 alg ${entry.alg} an`);
    }
  } else if (rs && rs.code === 'browser' && rs.error === 'NotSupportedError') {
    console.log('rs256: ausgelassen – Chrome legt kein RS256 an (NotSupportedError)');
  } else {
    assert(false, 'rs256: ' + JSON.stringify(rs));
  }

  // ---- eddsa-refused: nur −8 verlangt → Server lehnt ab ---------------------
  await page.removeVirtualAuthenticator(auth);
  auth = await page.addVirtualAuthenticator();
  const countBefore = stored(backend, 'EdDSA').doc.entries.length;
  const ed = await createWithOnly(page, 'EdDSA', -8);
  if (ed && ed.code === 'browser' && ed.error === 'NotSupportedError') {
    console.log('eddsa-refused: ausgelassen – Chrome legt kein EdDSA an (NotSupportedError)');
  } else {
    assert(ed && ed.ok === false && ed.code === 'passkey_invalid', 'eddsa-refused: ' + JSON.stringify(ed));
    const edPosted = (await posted('passkey_register')).find((f) => f.label === 'EdDSA');
    assert(edPosted && edPosted.client_data && edPosted.attestation_object, 'eddsa-refused: Chrome hat angelegt, der Server sah die Anlage');
    if (RECORD) {
      writeFixture('chrome-eddsa-registration', {
        name: `${browserName}, virtueller Authenticator (ctap2, internal): Anlage EdDSA (abgelehnt)`,
        kind: 'registration', rp_id: rpID, origin,
        client_data_json: edPosted.client_data, attestation_object: edPosted.attestation_object,
        expect: 'algAllowed',
      });
    }
  }
  // page.eval wartet das Promise ab: Die Liste ist danach neu geladen.
  await page.eval('FW.store.loadPasskeys()');
  assert(!(await page.eval(hasRow('EdDSA'))), 'eddsa-refused: nicht in der Liste');
  const after = stored(backend, 'EdDSA');
  assert(!after.entry && after.doc.entries.length === countBefore, 'eddsa-refused: nichts gespeichert');

  // ---- delete-current: Passkey dieser Sitzung löschen ----------------------
  await open(page, lbase, '#/einstellungen/passkeys');
  await page.waitFor(`!!document.querySelector('#pk-list .pk-current')`, 10000);
  const current = (await rows(page)).find((r) => r.current);
  assert(current && current.label === 'iPhone', 'delete-current: Passkey der Sitzung: ' + JSON.stringify(current));
  await page.click(`#pk-del-${current.id}`);
  await page.waitFor(`!!document.querySelector('.confirm')`, 5000);
  await settle(page);
  assert((await text(page, '.confirm-text')).endsWith('Du wirst dabei abgemeldet.'), 'delete-current: Frage warnt vor dem Abmelden');
  await shot(page, 'delete-confirm');
  await page.click('.confirm .btn-danger');
  await page.waitFor(`!!document.querySelector('.login-form') && !document.querySelector('.tabbar')`, 15000);
  assert(!stored(backend, 'iPhone').entry, 'delete-current: gelöscht');
  await shot(page, 'deleted');

  assert(problems.length === 0, 'keine Konsolenfehler:\n' + problems.join('\n'));
}
