// Anmelden mit Passkey und Passkeys verwalten (Passkey-Spec §5, §7, §10,
// §11), von außen mit einem Software-Authenticator (webauthn-soft.mjs):
// Anlegen nur mit dem Passwort des eigenen Kontos, Anmelden mit ES256 und
// RS256 über dieselbe Sitzung wie das Passwort, jede verdorbene Antwort
// 401 ohne zu sagen warum, ein Passwortwechsel entwertet, Löschen beendet
// die Sitzungen des Passkeys, das Lese-Konto sieht nur seine eigenen,
// dieselbe Bremse wie das Passwort, Meldungen und Verlauf.
// public_base_url ist http://localhost:<port> (passkeyBackend); ohne sie
// gibt es keine Passkeys.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import {
  ADMIN, OTHER_PASSWORD_HASH, READER, STATUS_KEY, rawLogin, request, session, settle, waitFor,
} from './harness.mjs';
import {
  FLAG_AT, FLAG_BE, FLAG_BS, FLAG_UP, FLAG_UV, SoftAuthenticator, addPasskey, cookieSession, loginOptions, passkeyBackend, passkeyLogin,
  sendPasskeyLogin,
} from './webauthn-soft.mjs';

let backend;
let admin;
before(async () => { backend = await passkeyBackend(); });
after(async () => { await backend.stop(); });
beforeEach(async () => {
  await backend.reset();
  admin = await session(backend);
});

const OTHER = { user: ADMIN.user, password: 'anderes' }; // Passwort zu OTHER_PASSWORD_HASH
const STAMP = /^\[\d\d\.\d\d\.\d{4} \d\d:\d\d\] /;
const REFUSED = { ok: false, code: 'passkey', http: 401 };

const device = (alg = 'ES256') => new SoftAuthenticator({ alg, origin: backend.passkeyOrigin });

// Ein angelegter Passkey: Authenticator und id aus der Antwort.
async function registered(s, label = 'iPhone', { alg = 'ES256', password = ADMIN.password } = {}) {
  const auth = device(alg);
  const res = await addPasskey(s, auth, label, password);
  assert.equal(res.ok, true, JSON.stringify(res));
  assert.match(res.id, /^\S+$/);
  return { auth, id: res.id };
}

async function listOf(s) {
  const res = await s.get('passkey_list');
  assert.equal(res.ok, true, JSON.stringify(res));
  return res.passkeys;
}

// Eine gelungene Anmeldung mit Passkey: 200 mit Cookie; liefert die Sitzung.
async function loggedIn(auth, opts = {}) {
  const res = await passkeyLogin(backend, auth, opts);
  assert.deepEqual(res.json, { ok: true, redirect: 'index.php', http: 200 });
  assert.notEqual(res.cookie, '', 'Sitzungs-Cookie');
  return cookieSession(backend, res.cookie);
}

// Eine abgelehnte Anmeldung: Status und code, kein Cookie.
function refused(res, expected = REFUSED) {
  assert.deepEqual(res.json, expected);
  assert.equal(res.cookie, '', 'kein Sitzungs-Cookie');
}

const statusOf = async (s) => (await request(`${backend.base}/dashboard_api.php?action=status`,
  { headers: { cookie: s.cookie } })).status;

// Die gespeicherte Nutzung läuft nebenher – erst danach zählt der neue Zähler.
const usedAt = (s, id) => waitFor(async () => (await listOf(s)).find((e) => e.id === id)?.last_used_at,
  'Nutzung des Passkeys gesichert');

describe('Passkey anlegen', () => {
  it('die Optionen verlangen das Passwort des eigenen Kontos – falsch oder fehlend: 403 password, nichts angelegt', async () => {
    for (const fields of [{ password: 'falsch' }, { password: '' }, {}]) {
      const res = await admin.post({ action: 'passkey_register_options', label: 'iPhone', ...fields });
      assert.deepEqual(res, { ok: false, code: 'password', http: 403 }, JSON.stringify(fields));
    }
    assert.deepEqual(await listOf(admin), []);

    const res = await admin.post({ action: 'passkey_register_options', label: 'iPhone', password: ADMIN.password });
    assert.equal(res.ok, true, JSON.stringify(res));
    const { user, challenge, ...rest } = res.publicKey;
    assert.match(challenge, /^[A-Za-z0-9_-]{56}$/, '42 Bytes base64url');
    assert.match(user.id, /^[A-Za-z0-9_-]{43}$/, 'Handle: 32 Bytes base64url');
    assert.deepEqual({ ...user, id: '' }, { id: '', name: 'admin', displayName: 'Alarm-Wächter (Admin)' });
    assert.deepEqual(rest, {
      rp: { id: 'localhost', name: 'Alarm-Wächter' },
      pubKeyCredParams: [{ type: 'public-key', alg: -7 }, { type: 'public-key', alg: -257 }],
      timeout: 120000,
      excludeCredentials: [],
      authenticatorSelection: { residentKey: 'required', requireResidentKey: true, userVerification: 'required' },
      attestation: 'none',
    });
  });

  it('eine verdorbene Anlage: 400 passkey_invalid, nichts angelegt', async () => {
    const cases = {
      'fremde Herkunft': { origin: 'http://localhost:1' },
      'ohne UV': { flags: FLAG_UP | FLAG_AT },
      'Art webauthn.get': { type: 'webauthn.get' },
      'Format packed ohne alg und sig': { fmt: 'packed' },
      'Format tpm': { fmt: 'tpm' },
      'packed mit x5c': { selfAttest: true, editStmt: (st) => st.set('x5c', [Buffer.from([0x30, 0])]) },
      'packed, Signatur falsch': { selfAttest: true, editStmt: (st) => st.set('sig', Buffer.concat([st.get('sig'), Buffer.from([0])])) },
      'packed, AAGUID nicht null': { selfAttest: true, aaguid: Buffer.alloc(16, 0xad) },
      'packed, alg passt nicht': { selfAttest: true, editStmt: (st) => st.set('alg', -257) },
    };
    for (const [what, opts] of Object.entries(cases)) {
      const options = await admin.post({ action: 'passkey_register_options', label: 'iPhone', password: ADMIN.password });
      const res = await admin.post({ action: 'passkey_register', label: 'iPhone', ...device().register(options.publicKey, opts) });
      assert.deepEqual(res, { ok: false, code: 'passkey_invalid', http: 400 }, what);
    }
    assert.deepEqual(await listOf(admin), []);
  });

  for (const alg of ['ES256', 'RS256']) {
    it(`${alg}: Selbstattestierung „packed“ (Touch ID im Chrome-Profil) – angelegt, Anmelden geht`, async () => {
      const auth = device(alg);
      const options = await admin.post({ action: 'passkey_register_options', label: 'Mac', password: ADMIN.password });
      const res = await admin.post({ action: 'passkey_register', label: 'Mac', ...auth.register(options.publicKey, { selfAttest: true }) });
      assert.equal(res.ok, true, JSON.stringify(res));
      assert.deepEqual((await listOf(admin)).map((e) => e.label), ['Mac']);
      await loggedIn(auth);
    });

    it(`${alg}: anlegen und anmelden – die Sitzung gilt, current, last_used_at gesetzt`, async () => {
      const { auth, id } = await registered(admin, `Gerät ${alg}`, { alg });
      const [entry] = await listOf(admin);
      assert.ok(entry.created_at > 0);
      assert.deepEqual({ ...entry, created_at: 0 }, {
        id, role: 'admin', user: 'admin', label: `Gerät ${alg}`, created_at: 0, last_used_at: 0, valid: true, current: false,
      });

      const s = await loggedIn(auth);
      assert.equal(await statusOf(s), 200, 'angemeldet');
      assert.ok(await usedAt(s, id) > 0, 'last_used_at');
      const mine = (await listOf(s)).find((e) => e.id === id);
      assert.equal(mine.current, true, 'diese Sitzung kam über ihn');
      assert.equal((await listOf(admin)).find((e) => e.id === id).current, false, 'die Passwort-Sitzung nicht');
    });
  }
});

describe('Anmelden mit Passkey – abgelehnt', () => {
  it('dieselbe Antwort noch einmal: 401', async () => {
    const { auth } = await registered(admin);
    const first = await passkeyLogin(backend, auth);
    assert.equal(first.status, 200);
    refused(await sendPasskeyLogin(backend, first.fields));
  });

  it('die Challenge einer Anlage gilt nicht für die Anmeldung: 401', async () => {
    const { auth } = await registered(admin);
    const options = await admin.post({ action: 'passkey_register_options', label: 'iPad', password: ADMIN.password });
    refused(await passkeyLogin(backend, auth, { challenge: options.publicKey.challenge }));
    await loggedIn(auth); // die eigene geht
  });

  it('fremde Herkunft, ohne UV, ohne UP: 401 – die Antwort sagt nie warum', async () => {
    const { auth } = await registered(admin);
    for (const opts of [{ origin: 'http://localhost:1' }, { origin: 'https://localhost' }, { flags: FLAG_UP }, { flags: FLAG_UV },
      { type: 'webauthn.create' }]) {
      refused(await passkeyLogin(backend, auth, opts));
    }
    await loggedIn(auth);
  });

  it('ein gesicherter Passkey (BE und BS, etwa im Schlüsselbund): Anmeldung geht; BE fällt weg: 401', async () => {
    const synced = FLAG_UP | FLAG_UV | FLAG_BE | FLAG_BS;
    const auth = device();
    const options = await admin.post({ action: 'passkey_register_options', label: 'iPhone', password: ADMIN.password });
    const res = await admin.post({ action: 'passkey_register', label: 'iPhone', ...auth.register(options.publicKey, { flags: synced | FLAG_AT }) });
    assert.equal(res.ok, true, JSON.stringify(res));
    refused(await passkeyLogin(backend, auth, { flags: FLAG_UP | FLAG_UV }));
    await loggedIn(auth, { flags: synced });
    await loggedIn(auth, { flags: FLAG_UP | FLAG_UV | FLAG_BE }); // gerade nicht gesichert: BE bleibt
  });

  it('BS ohne BE bei der Anmeldung: 401, auch wenn BE wie bei der Anlage fehlt', async () => {
    const { auth } = await registered(admin); // ohne BE angelegt
    refused(await passkeyLogin(backend, auth, { flags: FLAG_UP | FLAG_UV | FLAG_BS }));
    await loggedIn(auth, { flags: FLAG_UP | FLAG_UV });
  });

  it('unbekannter Passkey und der Handle eines anderen Kontos: 401', async () => {
    const mine = await registered(admin);
    const reader = await session(backend, READER);
    const theirs = await registered(reader, 'iPad', { password: READER.password });
    const stranger = device();
    refused(await passkeyLogin(backend, stranger, { handle: mine.auth.handle }));
    refused(await passkeyLogin(backend, mine.auth, { handle: theirs.auth.handle }));
    refused(await passkeyLogin(backend, theirs.auth, { handle: mine.auth.handle }));
    await loggedIn(mine.auth);
    await loggedIn(theirs.auth);
  });

  it('höchstens 20 gelungene Anmeldungen je Absender und Konto in einer Minute: danach 503 busy ohne Prüfung – das Admin-Konto trifft es nicht', async () => {
    const mine = await registered(admin);
    const reader = await session(backend, READER);
    const theirs = await registered(reader, 'iPad', { password: READER.password });
    for (let i = 0; i < 20; i += 1) await loggedIn(theirs.auth);
    const BUSY = { ok: false, code: 'busy', http: 503 };
    refused(await passkeyLogin(backend, theirs.auth), BUSY);
    const { fields } = await passkeyLogin(backend, theirs.auth);
    refused(await sendPasskeyLogin(backend, { ...fields, signature: 'MAA' }), BUSY); // nicht geprüft
    await loggedIn(mine.auth);
    assert.equal((await rawLogin(backend, READER.user, READER.password)).status, 302, 'das Passwort geht');
  });

  it('ein Zähler, der nicht wächst: 401', async () => {
    const { auth, id } = await registered(admin);
    await loggedIn(auth, { counter: 5 });
    await usedAt(admin, id);
    refused(await passkeyLogin(backend, auth, { counter: 5 }));
    refused(await passkeyLogin(backend, auth, { counter: 3 }));
    await loggedIn(auth, { counter: 6 });
  });
});

describe('Name eines Passkeys', () => {
  it('Zeichen, die die Anzeige verdrehen oder unsichtbar sind: 400 label, nichts angelegt', async () => {
    for (const label of ['iPhone\u202e', 'a\u200bb', 'a\u2028b']) {
      assert.deepEqual(await admin.post({ action: 'passkey_register_options', label, password: ADMIN.password }),
        { ok: false, code: 'label', http: 400 }, JSON.stringify(label));
    }
    assert.deepEqual(await listOf(admin), []);
    await registered(admin, 'Handy 🚒');
  });
});

describe('Passwortwechsel', () => {
  it('entwertet die Passkeys des Kontos: Anmeldung 401, Liste valid:false, excludeCredentials nur mit gültigen', async () => {
    const old = await registered(admin);
    const reader = await session(backend, READER);
    const theirs = await registered(reader, 'iPad', { password: READER.password });
    const excluded = async (s, password) => {
      const res = await s.post({ action: 'passkey_register_options', label: 'Neu', password });
      assert.equal(res.ok, true, JSON.stringify(res));
      return res.publicKey.excludeCredentials;
    };
    assert.deepEqual(await excluded(admin, ADMIN.password), [{ type: 'public-key', id: old.auth.credentialId }]);

    await backend.configure({ dashboard_password_hash: OTHER_PASSWORD_HASH });
    refused(await passkeyLogin(backend, old.auth));
    await loggedIn(theirs.auth); // das Lese-Konto ist unberührt

    const fresh = await session(backend, OTHER);
    const listed = await listOf(fresh);
    assert.equal(listed.find((e) => e.id === old.id).valid, false, 'der alte ist ungültig');
    assert.equal(listed.find((e) => e.id === theirs.id).valid, true);
    assert.deepEqual(await excluded(fresh, OTHER.password), [], 'der ungültige darf ersetzt werden');

    const renewed = await registered(fresh, 'iPhone neu', { password: OTHER.password });
    assert.deepEqual(await excluded(fresh, OTHER.password), [{ type: 'public-key', id: renewed.auth.credentialId }]);
    await loggedIn(renewed.auth);
  });

  it('zwischen Optionen und Anlage: Anlage 401 wie ohne Sitzung, nichts angelegt – auch kein Passkey mit dem neuen Passwort', async () => {
    const options = await admin.post({ action: 'passkey_register_options', label: 'iPhone', password: ADMIN.password });
    assert.equal(options.ok, true, JSON.stringify(options));
    await backend.configure({ dashboard_password_hash: OTHER_PASSWORD_HASH });
    const auth = device();
    assert.deepEqual(await admin.post({ action: 'passkey_register', label: 'iPhone', ...auth.register(options.publicKey) }),
      { ok: false, http: 401 });
    const fresh = await session(backend, OTHER);
    assert.deepEqual(await listOf(fresh), []);
    refused(await passkeyLogin(backend, auth));
  });
});

describe('Löschen und wer was sieht', () => {
  it('Löschen beendet die Sitzungen über diesen Passkey; ended_own_session nur für die eigene', async () => {
    const { auth, id } = await registered(admin);
    const first = await loggedIn(auth);
    const second = await loggedIn(auth);
    assert.deepEqual(await first.post({ action: 'passkey_delete', id }), { ok: true, ended_own_session: true, http: 200 });
    assert.equal(await statusOf(first), 401, 'die löschende Sitzung');
    assert.equal(await statusOf(second), 401, 'die zweite Sitzung über ihn');
    assert.equal(await statusOf(admin), 200, 'die Passwort-Sitzung bleibt');
    refused(await passkeyLogin(backend, auth));

    const other = await registered(admin, 'iPad');
    assert.deepEqual(await admin.post({ action: 'passkey_delete', id: other.id }), { ok: true, ended_own_session: false, http: 200 });
    assert.deepEqual(await listOf(admin), []);
    assert.deepEqual(await admin.post({ action: 'passkey_delete', id: other.id }), { ok: false, code: 'not_found', http: 404 });
  });

  it('das Lese-Konto sieht und löscht keine Passkeys des Admins (404 not_found)', async () => {
    const mine = await registered(admin);
    const reader = await session(backend, READER);
    const theirs = await registered(reader, 'iPad', { password: READER.password });
    const seen = await listOf(reader);
    assert.deepEqual(seen.map((e) => [e.id, e.role, e.user]), [[theirs.id, 'readonly', 'leser']]);

    assert.deepEqual(await reader.post({ action: 'passkey_delete', id: mine.id }), { ok: false, code: 'not_found', http: 404 });
    assert.deepEqual(await reader.post({ action: 'passkey_delete', id: 'gibtesnicht' }), { ok: false, code: 'not_found', http: 404 });
    assert.deepEqual((await listOf(admin)).map((e) => e.id).sort(), [mine.id, theirs.id].sort(), 'nichts gelöscht');
    await loggedIn(mine.auth);
  });

  it('der Admin sieht und löscht den Passkey des Lese-Kontos', async () => {
    const reader = await session(backend, READER);
    const theirs = await registered(reader, 'iPad', { password: READER.password });
    const readerSession = await loggedIn(theirs.auth);
    const [entry] = await listOf(admin);
    assert.deepEqual([entry.id, entry.role, entry.user, entry.label], [theirs.id, 'readonly', 'leser', 'iPad']);

    assert.deepEqual(await admin.post({ action: 'passkey_delete', id: theirs.id }), { ok: true, ended_own_session: false, http: 200 });
    assert.deepEqual(await listOf(reader), []);
    assert.equal(await statusOf(readerSession), 401, 'die Sitzung über ihn endet');
    refused(await passkeyLogin(backend, theirs.auth));
  });
});

describe('Bremse und fremde Seiten', () => {
  it('login_max_failures verdorbene Anmeldungen: auch die gültige bekommt 429, ebenso das Passwort – Meldung einmal', async () => {
    const { auth } = await registered(admin);
    await backend.configure({ login_max_failures: 2 });
    // Die Optionen vorher: Gesperrt bekäme schon ihr Abruf 429.
    const { publicKey } = await loginOptions(backend);
    const mark = backend.bark.mark();
    for (let i = 0; i < 2; i++) refused(await passkeyLogin(backend, auth, { flags: FLAG_UP }));

    const blocked = await passkeyLogin(backend, auth, { publicKey });
    refused(blocked, { ok: false, code: 'blocked', http: 429 });
    assert.deepEqual(await loginOptions(backend), { ok: false, code: 'blocked', http: 429 }, 'auch die Optionen');
    assert.equal((await rawLogin(backend, ADMIN.user, ADMIN.password)).status, 429, 'auch das Passwort');

    const sent = await waitFor(() => backend.bark.to(STATUS_KEY, mark)[0], 'Meldung "Login gesperrt"');
    assert.equal(sent.fields.title, 'Dashboard: Login gesperrt');
    await settle();
    assert.equal(backend.bark.to(STATUS_KEY, mark).length, 1, 'einmal je Sperre');
  });

  it('Sec-Fetch-Site cross-site oder same-site: 403, nicht gezählt', async () => {
    const { auth } = await registered(admin);
    await backend.configure({ login_max_failures: 1 });
    for (const site of ['cross-site', 'same-site', 'cross-site']) {
      refused(await passkeyLogin(backend, auth, { headers: { 'sec-fetch-site': site } }),
        { ok: false, code: 'forbidden', http: 403 });
      assert.deepEqual(await loginOptions(backend, { 'sec-fetch-site': site }), { ok: false, code: 'forbidden', http: 403 });
    }
    await loggedIn(auth, { headers: { 'sec-fetch-site': 'same-origin' } });
  });
});

describe('Ohne Passkeys', () => {
  it('ohne brauchbare public_base_url: Anmeldeseite ohne Passkey, Optionen 404, Verwalten 409', async () => {
    const page = async () => (await request(`${backend.base}/index.php`)).text;
    assert.ok((await page()).includes('<meta name="passkey" content="1">'), 'an: die Seite bietet Passkeys an');
    const { auth } = await registered(admin);

    for (const url of [null, backend.base]) { // leer bzw. eine IP: keine RP-ID
      await backend.configure({ public_base_url: url });
      assert.equal((await page()).includes('name="passkey"'), false, `${url}: Anmeldeseite`);
      const off = { ok: false, code: 'passkey_off', http: 404 };
      assert.deepEqual(await loginOptions(backend), off);
      const login = await sendPasskeyLogin(backend, auth.assert({ challenge: 'A'.repeat(56) }));
      refused(login, off);
      assert.deepEqual(await admin.get('passkey_list'), { ok: true, enabled: false, limit: 20, passkeys: [], http: 200 });
      assert.deepEqual(await admin.post({ action: 'passkey_register_options', label: 'iPad', password: ADMIN.password }),
        { ok: false, code: 'passkey_off', http: 409 });
    }
  });
});

describe('Meldungen und Verlauf', () => {
  const toStatus = (mark, title) => backend.bark.to(STATUS_KEY, mark).filter((r) => r.fields.title === title);
  const bodyOf = (r) => {
    assert.match(r.fields.body, STAMP);
    assert.equal(r.fields.level, 'passive');
    return r.fields.body.replace(STAMP, '');
  };

  it('passkey_changed beim Anlegen, login_success (eingeschaltet) mit "per Passkey"', async () => {
    let mark = backend.bark.mark();
    const { auth } = await registered(admin);
    let sent = await waitFor(() => toStatus(mark, 'Dashboard: Passkey')[0], 'Meldung "angelegt"');
    assert.equal(bodyOf(sent), "Passkey 'iPhone' fuer Admin angelegt (von admin, 127.0.0.1).");

    assert.equal((await admin.post({ action: 'notify_set', type: 'login_success', key: 'enabled', value: '1' })).ok, true);
    mark = backend.bark.mark();
    await loggedIn(auth);
    sent = await waitFor(() => toStatus(mark, 'Dashboard: Anmeldung')[0], 'Meldung "Anmeldung"');
    assert.equal(bodyOf(sent), "Admin 'admin' hat sich per Passkey angemeldet (von 127.0.0.1).");

    mark = backend.bark.mark();
    const reader = await session(backend, READER);
    sent = await waitFor(() => toStatus(mark, 'Dashboard: Anmeldung')[0], 'Meldung "Anmeldung" mit Passwort');
    assert.equal(bodyOf(sent), "Lese-Benutzer 'leser' hat sich angemeldet (von 127.0.0.1).", 'ohne "per Passkey"');
    await registered(reader, 'iPad', { password: READER.password });
    sent = await waitFor(() => toStatus(mark, 'Dashboard: Passkey')[0], 'Meldung "angelegt" (Lese-Konto)');
    assert.equal(bodyOf(sent), "Passkey 'iPad' fuer Lese-Konto angelegt (von leser, 127.0.0.1).");
  });

  it('passkey_changed beim Löschen – je Konto sofort, solange in den letzten 10 min nichts gemeldet wurde', async () => {
    const set = async (value) =>
      assert.equal((await admin.post({ action: 'notify_set', type: 'passkey_changed', key: 'enabled', value })).ok, true);
    await set('0'); // angelegt ohne Meldung: kein Fenster offen
    const mine = await registered(admin);
    const reader = await session(backend, READER);
    const theirs = await registered(reader, 'iPad', { password: READER.password });
    await settle();
    await set('1');
    const mark = backend.bark.mark();
    assert.equal((await admin.post({ action: 'passkey_delete', id: theirs.id })).ok, true);
    assert.equal((await admin.post({ action: 'passkey_delete', id: mine.id })).ok, true);
    await waitFor(() => toStatus(mark, 'Dashboard: Passkey').length === 2, 'zwei Meldungen "entfernt"');
    assert.deepEqual(toStatus(mark, 'Dashboard: Passkey').map(bodyOf).sort(), [
      "Passkey 'iPad' fuer Lese-Konto entfernt (von admin, 127.0.0.1).",
      "Passkey 'iPhone' fuer Admin entfernt (von admin, 127.0.0.1).",
    ]);
  });

  it('das Lese-Konto legt zehnmal an und löscht: eine Meldung, alle 20 Einträge im Verlauf mit Adresse; der elfte neue Passkey 429 too_many', async () => {
    const reader = await session(backend, READER);
    const mark = backend.bark.mark();
    for (let i = 0; i < 10; i += 1) {
      const { id } = await registered(reader, 'iPad', { password: READER.password });
      assert.equal((await reader.post({ action: 'passkey_delete', id })).ok, true);
    }
    assert.deepEqual(await reader.post({ action: 'passkey_register_options', label: 'iPad', password: READER.password }),
      { ok: false, code: 'too_many', http: 429 });
    await settle();
    assert.equal(toStatus(mark, 'Dashboard: Passkey').length, 1, 'je Konto eine Meldung in 10 min');
    const entries = (await admin.log('system')).filter((e) => e.event.startsWith('passkey_'));
    assert.equal(entries.length, 20);
    assert.ok(entries.every((e) => e.ip === '127.0.0.1' && e.by === 'leser'), JSON.stringify(entries[0]));
    await registered(admin); // das Konto des Admins: frei
  });

  it('passkey_added und passkey_removed im Verlauf – nur für den Admin, Credential-ID gekürzt', async () => {
    const mine = await registered(admin);
    const reader = await session(backend, READER);
    const theirs = await registered(reader, 'iPad', { password: READER.password });
    assert.equal((await admin.post({ action: 'passkey_delete', id: theirs.id })).ok, true);

    const short = (auth) => `${auth.credentialId.slice(0, 6)}…`;
    const entries = (await admin.log('system')).filter((e) => e.event.startsWith('passkey_'));
    assert.deepEqual(entries.map((e) => ({ ...e, at: 0 })).reverse(), [
      { at: 0, event: 'passkey_added', by: 'admin', account: 'admin', label: 'iPhone', credential: short(mine.auth), ip: '127.0.0.1' },
      { at: 0, event: 'passkey_added', by: 'leser', account: 'readonly', label: 'iPad', credential: short(theirs.auth), ip: '127.0.0.1' },
      { at: 0, event: 'passkey_removed', by: 'admin', account: 'readonly', label: 'iPad', credential: short(theirs.auth), ip: '127.0.0.1' },
    ]);
    const all = JSON.stringify(await admin.log('all'));
    for (const auth of [mine.auth, theirs.auth]) assert.equal(all.includes(auth.credentialId), false, 'nie die ganze Credential-ID');
    for (const filter of ['all', 'system']) {
      assert.equal((await reader.log(filter)).some((e) => e.event.startsWith('passkey_')), false, filter);
    }
  });
});
