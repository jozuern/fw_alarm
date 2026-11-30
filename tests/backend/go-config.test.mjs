// Kaputte Konfiguration im Betrieb (Entwurf §6.8, §7): Ein Tippfehler in
// config.toml hält den Server nicht an - es gilt die letzte gültige Fassung,
// alle Sitzungen enden, der Admin wird gewarnt; ein Neustart startet mit der
// Kopie, die reparierte Datei gilt wieder. Ein bloßer Hinweis beendet keine
// Sitzung. Jeder Text kommt aus backend.configText() und behält seine
// bark_host-Zeile (der Prüfstand lehnt alles andere ab). Nur Go.
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import {
  ADMIN, BACKEND_KIND, OTHER_PASSWORD_HASH, READER, STATUS_KEY, rawLogin, session, settle, startBackend, waitFor,
} from './harness.mjs';

const FAILED = 'Login fehlgeschlagen.';
const OTHER_PASSWORD = 'anderes';
const BROKEN_TITLE = 'Dashboard: Konfiguration fehlerhaft';
const STAMP = /^\[\d{2}\.\d{2}\.\d{4} \d{2}:\d{2}\] /;

describe('Kaputte Konfiguration (nur Go)', { skip: BACKEND_KIND !== 'go' && 'nur Go' }, () => {
  let backend;
  before(async () => { backend = await startBackend(); });
  after(async () => { await backend?.stop(); });
  beforeEach(async () => { await backend.reset(); });

  // Ein neues Passwort für den Admin - mit einem Tippfehler in einer anderen
  // Zeile (eine Zahl mit Buchstaben). Die bark_host-Zeile bleibt die erste.
  const typoText = () => `${backend.configText({ dashboard_password_hash: OTHER_PASSWORD_HASH })}offline_after_seconds = 6oo\n`;
  const repairedText = () => backend.configText({ dashboard_password_hash: OTHER_PASSWORD_HASH, offline_after_seconds: 600 });
  const loginStatus = async (password) => {
    const r = await rawLogin(backend, ADMIN.user, password);
    if (r.status === 200) assert.ok(r.text.includes(FAILED), r.text.slice(0, 200));
    return r.status;
  };
  const toAdmin = (mark) => backend.bark.to(STATUS_KEY, mark).filter((r) => r.fields.title === BROKEN_TITLE);

  it('Tippfehler: das alte Passwort gilt, jede frühere Sitzung bekommt 401, Meldung "Konfiguration fehlerhaft", config_ok=0', async () => {
    const admin = await session(backend);
    const reader = await session(backend, READER);
    assert.equal((await admin.get('status')).http, 200);
    const mark = backend.bark.mark();

    const h = await backend.writeRawConfig(typoText());
    assert.equal(h.config_ok, '0', h.text);
    assert.equal(h.code, 1, 'health ist nicht gesund');
    assert.ok(h.hints.some((x) => x.startsWith('config.toml fehlerhaft – es gilt die letzte gültige Fassung')), h.text);

    for (const [name, s] of [['Admin', admin], ['Lese-Konto', reader]]) {
      const res = await s.get('status');
      assert.equal(res.http, 401, `${name}: ${JSON.stringify(res).slice(0, 200)}`);
    }
    assert.equal(await loginStatus(ADMIN.password), 302, 'das alte Passwort meldet an');
    assert.equal(await loginStatus(OTHER_PASSWORD), 200, 'das neue aus der kaputten Datei nicht');
    const fresh = await session(backend);
    assert.equal((await fresh.get('status')).http, 200, 'wer sich jetzt anmeldet, bleibt angemeldet');

    const notice = await waitFor(() => toAdmin(mark)[0], 'Meldung "Konfiguration fehlerhaft"');
    assert.match(notice.fields.body, STAMP);
    assert.match(notice.fields.body.replace(STAMP, ''), /^config\.toml ist fehlerhaft/);
    // Weiter kaputt: keine zweite Meldung bei jeder Prüfung (alle 2 s).
    await new Promise((resolve) => { setTimeout(resolve, 4500); });
    assert.equal(toAdmin(mark).length, 1);
  });

  it('ein Neustart mit der kaputten Datei startet mit der Kopie', async () => {
    const mark = backend.bark.mark();
    assert.equal((await backend.writeRawConfig(typoText())).config_ok, '0');
    await waitFor(() => toAdmin(mark)[0], 'Meldung "Konfiguration fehlerhaft"');
    await backend.stopServer();
    await backend.startServer();
    const h = await backend.health();
    assert.equal(h.running, '1');
    assert.equal(h.state, 'normal');
    assert.equal(h.config_ok, '0');
    assert.ok(h.hints.some((x) => x.startsWith('gestartet mit der Kopie ')), h.text);
    assert.equal(await loginStatus(ADMIN.password), 302, 'es gilt das Passwort der Kopie');
    assert.equal(await loginStatus(OTHER_PASSWORD), 200);
    await settle();
    assert.equal(toAdmin(mark).length, 1, 'innerhalb von 24 h keine zweite Meldung');
  });

  it('die reparierte Datei gilt: config_ok=1, ihr Passwort meldet an', async () => {
    assert.equal((await backend.writeRawConfig(typoText())).config_ok, '0');
    const mark = backend.bark.mark();
    const h = await backend.writeRawConfig(repairedText());
    assert.equal(h.config_ok, '1', h.text);
    assert.equal(h.code, 0, h.text);
    assert.equal(h.hints.some((x) => x.startsWith('config.toml fehlerhaft')), false, h.text);
    assert.equal(backend.files.text('config.last-good.toml'), repairedText(), 'die Kopie hält die reparierte Fassung');
    assert.equal(await loginStatus(OTHER_PASSWORD), 302);
    assert.equal(await loginStatus(ADMIN.password), 200);
    await settle();
    assert.deepEqual(toAdmin(mark), []);
  });

  it('eine Datei mit nur einem Hinweis (check_interval_seconds = 0) beendet keine Sitzung', async () => {
    await backend.configure({ check_interval_seconds: 900 });
    const admin = await session(backend);
    const reader = await session(backend, READER);
    const warning = 'hinweis="check_interval_seconds = 0';
    const warnedBefore = backend.serverLog().split(warning).length;
    const mark = backend.bark.mark();

    const h = await backend.writeRawConfig(backend.configText());
    assert.match(backend.configText(), /^check_interval_seconds = 0$/m);
    assert.equal(h.config_ok, '1', h.text);
    assert.equal(h.code, 0, h.text);
    await waitFor(() => backend.serverLog().split(warning).length > warnedBefore, 'Hinweis im Journal');
    for (const [name, s] of [['Admin', admin], ['Lese-Konto', reader]]) {
      assert.equal((await s.get('status')).http, 200, `${name}: Sitzung gilt weiter`);
    }
    await settle();
    assert.deepEqual(toAdmin(mark), []);
  });
});
