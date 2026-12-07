// Passkeys im Datenordner (Passkey-Spec §8, §15) – was sich nur mit dem
// Datenordner fragen lässt: Sie überstehen einen Neustart, state.json bleibt
// bei Schema 1 (der Rückweg mit deploy.sh braucht das), eine kaputte oder
// neuere passkeys.json bleibt unberührt und schaltet nur die Passkeys ab
// (Passwort geht, health gesund), im Notbetrieb geht Anmelden mit Passkey,
// geschrieben wird nichts, und eine sessions.json im alten Format (Schema 1)
// behält ihre Sitzungen. Nur Go – backend.files nur in go-*.test.mjs.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import { ADMIN, request, session, waitFor } from './harness.mjs';
import {
  SoftAuthenticator, addPasskey, cookieSession, loginOptions, passkeyBackend, passkeyLogin,
} from './webauthn-soft.mjs';

const EMERGENCY_SENTENCE = 'Fehler: Notbetrieb – die Empfängerliste ist nicht lesbar, Änderungen sind gerade nicht möglich. '
  + 'Ausweg: Sicherung zurückspielen (server/README.md).';
const OFF_HINT = 'passkeys.json nicht lesbar – Anmelden mit Passkey ist aus (Passwort geht)';

describe('Passkeys im Datenordner (nur Go)', () => {
  let backend;
  let admin;
  before(async () => { backend = await passkeyBackend(); });
  after(async () => { await backend?.stop(); });
  beforeEach(async () => {
    await backend.reset();
    admin = await session(backend);
  });

  const device = () => new SoftAuthenticator({ origin: backend.passkeyOrigin });
  async function registered(label = 'iPhone') {
    const auth = device();
    const res = await addPasskey(admin, auth, label, ADMIN.password);
    assert.equal(res.ok, true, JSON.stringify(res));
    return { auth, id: res.id };
  }
  async function loggedIn(auth) {
    const res = await passkeyLogin(backend, auth);
    assert.deepEqual(res.json, { ok: true, redirect: 'index.php', http: 200 });
    return cookieSession(backend, res.cookie);
  }
  const statusOf = async (cookie) => (await request(`${backend.base}/dashboard_api.php?action=status`,
    { headers: { cookie } })).status;
  const page = async () => (await request(`${backend.base}/index.php`)).text;
  // Die gespeicherten Dokumente: Server geordnet anhalten (er sichert dabei
  // alles), lesen, wieder starten.
  async function storedDocs(...names) {
    await backend.stopServer();
    const docs = Object.fromEntries(names.map((name) => [name, backend.files.read(name)]));
    await backend.startServer();
    return docs;
  }

  it('Passkeys überstehen einen Neustart – samt Nutzung', async () => {
    const { auth, id } = await registered();
    await loggedIn(auth);
    // Die Nutzung wird nebenher gesichert.
    const before = await waitFor(async () => (await admin.get('passkey_list')).passkeys[0].last_used_at,
      'Nutzung des Passkeys gesichert');
    assert.ok(before > 0, 'Nutzung vor dem Anhalten');
    await backend.stopServer();
    await backend.startServer();
    assert.equal((await backend.health()).passkeys, '1');
    const [entry] = (await admin.get('passkey_list')).passkeys;
    assert.equal(entry.id, id);
    assert.equal(entry.last_used_at, before, 'die Nutzung hat den Neustart überstanden');
    await loggedIn(auth);
  });

  it('state.json bleibt nach Anlegen, Anmelden und Löschen bei Schema 1; passkeys.json Schema 1, sessions.json Schema 2', async () => {
    const { auth, id } = await registered();
    const second = await registered('iPad');
    await loggedIn(auth);
    assert.equal((await admin.post({ action: 'passkey_delete', id: second.id })).ok, true);
    const docs = await storedDocs('state.json', 'runtime.json', 'recipients.rescue.json', 'sessions.json', 'passkeys.json');
    assert.equal(docs['state.json'].schema, 1);
    assert.equal(docs['runtime.json'].schema, 1);
    assert.equal(docs['recipients.rescue.json'].schema, 1);
    assert.equal(docs['sessions.json'].schema, 2);
    assert.equal(docs['passkeys.json'].schema, 1);
    assert.deepEqual(docs['passkeys.json'].entries.map((e) => e.id), [id]);
    assert.equal(JSON.stringify(docs['state.json']).includes(auth.credentialId), false, 'nichts davon in state.json');
    assert.deepEqual(Object.values(docs['sessions.json'].sessions).map((s) => s.passkey_id).sort(), ['', id],
      'die Passwort-Sitzung ohne, die Passkey-Sitzung mit passkey_id');
  });

  // Kaputt bzw. mit neuerem Schema: unberührt, Passkeys aus, Passwort geht,
  // health gesund mit Hinweis; eine Sitzung über einen Passkey bleibt.
  for (const [what, spoil] of [
    ['kaputte passkeys.json', () => backend.files.corrupt('passkeys.json')],
    ['passkeys.json mit neuerem Schema', () => {
      const doc = backend.files.read('passkeys.json');
      backend.files.write('passkeys.json', { ...doc, schema: doc.schema + 1 });
    }],
  ]) {
    it(`${what}: bleibt unberührt, Passwort geht, health passkeys=unreadable und gesund`, async () => {
      const { auth } = await registered();
      const viaPasskey = await loggedIn(auth);
      await backend.stopServer();
      spoil();
      const bytes = backend.files.text('passkeys.json');
      await backend.startServer(); // gesund: der Prüfstand prüft state=normal, save_ok, nichts beiseitegelegt

      const h = await backend.health();
      assert.equal(h.ok, true, h.text);
      assert.equal(h.passkeys, 'unreadable');
      assert.equal(h.passkey_rp, 'localhost');
      assert.deepEqual(h.hints.filter((x) => x.startsWith('passkeys.json')), [OFF_HINT]);

      const fresh = await session(backend); // Passwort geht
      assert.equal(await statusOf(viaPasskey.cookie), 200, 'die Sitzung über den Passkey bleibt');
      assert.equal((await page()).includes('name="passkey"'), false, 'Anmeldeseite ohne Passkey');
      assert.deepEqual(await loginOptions(backend), { ok: false, code: 'passkey_off', http: 404 });
      assert.deepEqual(await fresh.get('passkey_list'), { ok: true, enabled: false, limit: 20, passkeys: [], http: 200 });
      assert.deepEqual(await fresh.post({ action: 'passkey_register_options', label: 'iPad', password: ADMIN.password }),
        { ok: false, code: 'passkey_off', http: 409 });

      await backend.stopServer();
      assert.equal(backend.files.text('passkeys.json'), bytes, 'unberührt');
      assert.deepEqual(backend.files.list().filter((n) => n.startsWith('passkeys.') && n !== 'passkeys.json'), []);
      await backend.startServer();
    });
  }

  it('Löschen nimmt die Sitzungen des Passkeys aus sessions.json – mit unlesbarer passkeys.json nach dem Neustart leben sie nicht wieder auf', async () => {
    const gone = await registered();
    const kept = await registered('iPad');
    const viaGone = await loggedIn(gone.auth);
    const viaKept = await loggedIn(kept.auth);
    assert.equal((await admin.post({ action: 'passkey_delete', id: gone.id })).ok, true);
    const { 'sessions.json': stored } = await storedDocs('sessions.json');
    assert.deepEqual(Object.values(stored.sessions).map((s) => s.passkey_id).sort(), ['', kept.id],
      'die Passwort-Sitzung und die des anderen Passkeys bleiben');

    await backend.stopServer();
    backend.files.corrupt('passkeys.json');
    await backend.startServer();
    assert.equal((await backend.health()).passkeys, 'unreadable');
    assert.equal(await statusOf(viaGone.cookie), 401, 'die Sitzung des gelöschten Passkeys bleibt fort');
    assert.equal(await statusOf(viaKept.cookie), 200, 'die des anderen lebt (passkeys.json nicht lesbar)');
    assert.equal(await statusOf(admin.cookie), 200, 'die Passwort-Sitzung lebt');
  });

  it('Notbetrieb: Anmelden mit Passkey geht, Anlegen und Löschen antworten emergency, nichts geschrieben', async () => {
    const { auth, id } = await registered();
    await backend.stopServer();
    const bytes = backend.files.text('passkeys.json');
    backend.files.corrupt('state.json');
    if (backend.files.exists('state.prev.json')) backend.files.corrupt('state.prev.json');
    await backend.startServer({ expectUnhealthy: true });
    assert.equal((await backend.health()).state, 'emergency');

    const s = await loggedIn(auth);
    const emergency = { ok: false, code: 'emergency', message: EMERGENCY_SENTENCE, http: 200 };
    assert.deepEqual(await s.post({ action: 'passkey_register_options', label: 'iPad', password: ADMIN.password }), emergency);
    const options = await admin.post({ action: 'passkey_register_options', label: 'iPad', password: ADMIN.password });
    assert.deepEqual(options, emergency, 'auch über das Passwort');
    assert.deepEqual(await s.post({ action: 'passkey_register', label: 'iPad', client_data: 'e30', attestation_object: 'oA' }),
      emergency);
    assert.deepEqual(await s.post({ action: 'passkey_delete', id }), emergency);
    assert.deepEqual((await s.get('passkey_list')).passkeys.map((e) => [e.id, e.current]), [[id, true]]);

    await backend.stopServer();
    assert.equal(backend.files.text('passkeys.json'), bytes, 'nichts geschrieben – auch nicht die Nutzung');
  });

  it('sessions.json im alten Format (Schema 1): die Sitzungen bleiben, Passkeys gehen weiter', async () => {
    const { auth, id } = await registered();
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

    assert.equal(await statusOf(admin.cookie), 200, 'weiter angemeldet');
    await loggedIn(auth);
    const { 'sessions.json': lifted } = await storedDocs('sessions.json');
    assert.equal(lifted.schema, 2, 'angehoben gesichert');
    assert.deepEqual(Object.values(lifted.sessions).map((s) => s.passkey_id).sort(), ['', id]);
  });
});
