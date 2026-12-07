// Mitschreiber für Passkey-Prüf-Daten echter Geräte (Passkey-Spec §14
// Punkt 3, §17 Schritt 3): schreibt, was ein echter Authenticator schickte,
// im Format von TestRecordedFixtures (internal/webauthn/fixtures_test.go)
// nach internal/webauthn/testdata/.
//
//   node tests/backend/record-passkey.mjs serve --name <präfix> [--port <n>] [--out <ordner>]
//       Startet den Prüfstand (fw-alarm aus FW_GO_BIN, Bark-Attrappe) und
//       davor einen kleinen Proxy auf diesem Rechner (127.0.0.1 und ::1).
//       public_base_url ist http://localhost:<port des Proxys> – im Browser
//       genau diese Adresse öffnen, als admin / test anmelden, unter
//       Einstellungen → Passkeys einen Passkey hinzufügen (Windows Hello),
//       abmelden, mit dem Passkey anmelden. Jede ANGENOMMENE Anlage bzw.
//       Anmeldung wird <präfix>-<alg>-registration-<n>.json bzw.
//       <präfix>-<alg>-assertion-<n>.json (alg es256 oder rs256 – so prüft
//       TestRecordedFixtures ihn mit); Strg+C beendet.
//   node tests/backend/record-passkey.mjs from-passkeys <passkeys.json> --label <name> --name <präfix> [--out <ordner>]
//       Eine Anlage aus einer passkeys.json (iPhone: aus einer Sicherung):
//       attestation_object und client_data_json des einen Eintrags mit
//       diesem Namen werden <präfix>-<alg>-registration-<n>.json.
//   node tests/backend/record-passkey.mjs self-test
//       Prüft beides mit dem Software-Authenticator (webauthn-soft.mjs) in
//       einem Temp-Ordner und lässt go test ./internal/webauthn -run
//       Fixtures mit FW_WEBAUTHN_FIXTURES=<Temp-Ordner> (absoluter Pfad)
//       darüber laufen.
//       Unter testdata/ bleibt nichts.
//
// Der Proxy reicht jede Anfrage unverändert weiter und sieht nur zu: bei
// POST action=passkey_register (dashboard_api.php) und action=passkey_login
// (index.php) die Felder der Prüf-Daten und die Antwort des Servers. Nie
// geschrieben oder ausgegeben werden Cookies, Passwörter, CSRF-Token oder
// andere Felder des Formulars. Für eine Anmeldung kommen Algorithmus,
// öffentlicher Schlüssel, Handle, Zähler und BE-Bit aus der passkeys.json
// des Prüfstands, gelesen VOR dem Weiterreichen (der Server zählt danach
// hoch) – backend.files nur lesend.
//
// Die Prüf-Daten enthalten nur öffentliche Schlüssel, Zufalls-IDs und die
// Adresse der Aufnahme – keine Geheimnisse.
import { spawnSync } from 'node:child_process';
import { existsSync, mkdtempSync, readFileSync, readdirSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { createServer, request as httpRequest } from 'node:http';
import { homedir, tmpdir } from 'node:os';
import { delimiter, dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { ADMIN, session, startBackend } from './harness.mjs';
import { SoftAuthenticator, addPasskey, passkeyLogin } from './webauthn-soft.mjs';

const here = dirname(fileURLToPath(import.meta.url));
const REPO = resolve(here, '../..');
const TESTDATA = join(REPO, 'internal', 'webauthn', 'testdata');

// Felder einer Datei, in dieser Reihenfolge (wie die Chrome-Daten).
const REGISTRATION_KEYS = ['name', 'kind', 'rp_id', 'origin', 'client_data_json', 'attestation_object', 'expect'];
const ASSERTION_KEYS = ['name', 'kind', 'rp_id', 'origin', 'client_data_json', 'authenticator_data', 'signature',
  'user_handle', 'credential_id', 'alg', 'public_key_spki', 'stored_sign_count', 'backup_eligible', 'expect'];
const ALG_NAMES = { '-7': 'ES256', '-257': 'RS256' };

class UsageError extends Error {}

// ---- Prüf-Daten ---------------------------------------------------------------

// Präfix des Dateinamens: klein, Ziffern, einzelne Bindestriche.
function checkPrefix(prefix, out) {
  if (typeof prefix !== 'string' || !/^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(prefix) || prefix.length > 40) {
    throw new UsageError('--name: nur a-z, 0-9 und einzelne Bindestriche, höchstens 40 Zeichen (etwa windows-hello)');
  }
  // Den Algorithmus setzt der Mitschreiber selbst in den Namen; stünde schon
  // einer im Präfix, prüfte TestRecordedFixtures (algOfName) womöglich den falschen.
  if (prefix.split('-').some((part) => ['es256', 'rs256', 'eddsa'].includes(part))) {
    throw new UsageError('--name ohne es256, rs256 oder eddsa – den Algorithmus setzt der Mitschreiber selbst in den Namen');
  }
  if (prefix.startsWith('selftest') && resolve(out) === TESTDATA) {
    throw new UsageError('--name selftest… gehört dem Selbsttest, nicht testdata/');
  }
}

// Text in der einen kanonischen Schreibweise von base64url ohne Auffüllung.
function canonicalB64(s, field) {
  if (typeof s !== 'string' || !/^[A-Za-z0-9_-]+$/.test(s) || Buffer.from(s, 'base64url').toString('base64url') !== s) {
    throw new Error(`${field}: kein base64url`);
  }
  return s;
}

// Herkunft und RP-ID aus den Client-Daten: https://<Name>[:port] (RP-ID der
// Name) oder http://localhost[:port] (RP-ID localhost) – wie der Server
// sie aus public_base_url ableitet (Spec §9).
function originOf(clientDataB64, type) {
  let cd;
  try {
    cd = JSON.parse(Buffer.from(canonicalB64(clientDataB64, 'client_data_json'), 'base64url').toString('utf8'));
  } catch {
    throw new Error('client_data_json: kein JSON');
  }
  if (!cd || cd.type !== type || typeof cd.origin !== 'string') throw new Error(`client_data_json: nicht ${type} mit origin`);
  let url;
  try { url = new URL(cd.origin); } catch { throw new Error('client_data_json: origin ist keine Adresse'); }
  const ok = url.origin === cd.origin
    && (url.protocol === 'https:' || (url.protocol === 'http:' && url.hostname === 'localhost'))
    && !/^\[|^\d+(?:\.\d+){3}$/.test(url.hostname);
  if (!ok) throw new Error('client_data_json: origin taugt nicht als RP (nur https://<Name> oder http://localhost)');
  return { origin: cd.origin, rpId: url.hostname };
}

// Schreibt doc als <prefix>-<alg>-<kind>-<n>.json mit der kleinsten freien
// Zahl – nie über eine vorhandene Datei; ohne bekannten Algorithmus fehlt
// <alg>-. Liefert den Pfad.
function writeFixture(out, prefix, alg, doc, keys) {
  const ordered = Object.fromEntries(keys.map((k) => {
    if (!(k in doc)) throw new Error(`Prüf-Daten ohne ${k}`);
    return [k, doc[k]];
  }));
  const text = `${JSON.stringify(ordered, null, 2)}\n`;
  const stem = ALG_NAMES[alg] ? `${prefix}-${ALG_NAMES[alg].toLowerCase()}-${doc.kind}` : `${prefix}-${doc.kind}`;
  for (let n = 1; n < 1000; n++) {
    const path = join(out, `${stem}-${n}.json`);
    try {
      writeFileSync(path, text, { flag: 'wx' });
      return path;
    } catch (error) {
      if (error.code !== 'EEXIST') throw error;
    }
  }
  throw new Error(`${out}: keine freie Nummer für ${stem}`);
}

function registrationFixture(name, clientData, attestationObject) {
  const { origin, rpId } = originOf(clientData, 'webauthn.create');
  return {
    name, kind: 'registration', rp_id: rpId, origin,
    client_data_json: clientData, attestation_object: canonicalB64(attestationObject, 'attestation_object'),
    expect: 'ok',
  };
}

// stored: der Eintrag aus passkeys.json VOR der Anmeldung, handle der seines Kontos.
function assertionFixture(name, fields, stored, handle) {
  const { origin, rpId } = originOf(fields.client_data, 'webauthn.get');
  return {
    name, kind: 'assertion', rp_id: rpId, origin,
    client_data_json: fields.client_data,
    authenticator_data: canonicalB64(fields.authenticator_data, 'authenticator_data'),
    signature: canonicalB64(fields.signature, 'signature'),
    user_handle: canonicalB64(handle, 'user_handle'),
    credential_id: canonicalB64(stored.credential_id, 'credential_id'),
    alg: stored.alg,
    public_key_spki: canonicalB64(stored.public_key, 'public_key_spki'),
    stored_sign_count: stored.sign_count,
    backup_eligible: stored.backup_eligible === true,
    expect: 'ok',
  };
}

// Browser und System aus der Kopfzeile User-Agent, nur grob (für name).
function deviceOf(ua) {
  const s = String(ua || '');
  const browser = /\b(Edg|OPR|Firefox|Chrome)\/(\d+(?:\.\d+)*)/.exec(s)
    || /\bVersion\/(\d+(?:\.\d+)*).*\bSafari\//.exec(s);
  const name = browser ? (browser.length === 3 ? `${browser[1]}/${browser[2]}` : `Safari/${browser[1]}`) : 'Browser';
  const os = /Windows NT/.test(s) ? 'Windows' : /iPhone|iPad/.test(s) ? 'iOS' : /Mac OS X/.test(s) ? 'macOS'
    : /Android/.test(s) ? 'Android' : /Linux/.test(s) ? 'Linux' : '';
  return os ? `${name}, ${os}` : name;
}

// ---- Formulare ------------------------------------------------------------------

// Felder eines Rumpfs (urlencoded oder multipart/form-data); bei doppelten
// Namen gilt wie beim Server das letzte Auftreten.
function parseForm(body, type) {
  const m = /boundary=(?:"([^"]+)"|([^\s;]+))/i.exec(type || '');
  if (!/^multipart\/form-data/i.test(type || '') || !m) {
    return Object.fromEntries(new URLSearchParams(body.toString('utf8')));
  }
  const delim = Buffer.from(`--${m[1] || m[2]}`);
  const out = {};
  let pos = body.indexOf(delim);
  while (pos >= 0) {
    const start = pos + delim.length;
    if (body.subarray(start, start + 2).toString('latin1') === '--') break;
    const next = body.indexOf(delim, start);
    if (next < 0) break;
    const part = body.subarray(start + 2, Math.max(start + 2, next - 2)); // CRLF danach und davor
    const sep = part.indexOf('\r\n\r\n');
    if (sep >= 0) {
      const head = part.subarray(0, sep).toString('utf8');
      const name = /content-disposition:\s*form-data;\s*name="([^"]*)"/i.exec(head);
      if (name && !/filename=/i.test(head)) out[name[1]] = part.subarray(sep + 4).toString('utf8');
    }
    pos = next;
  }
  return out;
}

// Welche Anfrage mitgeschrieben wird: POST an index.php mit
// action=passkey_login bzw. an dashboard_api.php mit action=passkey_register.
function observed(req, body) {
  if (req.method !== 'POST') return null;
  const path = new URL(req.url, 'http://x').pathname;
  if (path !== '/index.php' && path !== '/' && path !== '/dashboard_api.php') return null;
  const fields = parseForm(body, req.headers['content-type']);
  if (path === '/dashboard_api.php' && fields.action === 'passkey_register') return { kind: 'registration', fields };
  if (path !== '/dashboard_api.php' && fields.action === 'passkey_login') return { kind: 'assertion', fields };
  return null;
}

// ---- serve: Prüfstand mit Proxy ------------------------------------------------

function listen(server, port, host) {
  return new Promise((resolveListen, reject) => {
    server.once('error', reject);
    server.listen(port, host, () => {
      server.off('error', reject);
      resolveListen();
    });
  });
}

// Startet Proxy und Prüfstand. log(text): was der Mitschreiber meldet.
// Liefert { origin, base, backend, stop }.
async function startRecorder({ prefix, out = TESTDATA, port = 0, log = console.log }) {
  checkPrefix(prefix, out);
  if (!existsSync(out) || !statSync(out).isDirectory()) throw new UsageError(`--out ${out}: kein Ordner`);
  let backend = null;
  const servers = [];

  // passkeys.json des Prüfstands; die Meldung von JSON.parse zitierte Teile
  // der Datei, deshalb ein fester Text.
  const stored = () => {
    try {
      return backend.files.read('passkeys.json');
    } catch {
      throw new Error('passkeys.json des Prüfstands nicht lesbar');
    }
  };

  // Prüf-Daten aus einer angenommenen Anfrage; Fehler dabei hält den Proxy nicht auf.
  const record = (seen, status, answer, before, ua) => {
    let json = null;
    try { json = JSON.parse(answer.toString('utf8')); } catch { /* keine JSON-Antwort */ }
    const what = seen.kind === 'registration' ? 'Anlage' : 'Anmeldung';
    if (status !== 200 || !json || json.ok !== true) {
      const code = json && typeof json.code === 'string' ? json.code : `HTTP ${status}`;
      log(`${what} abgelehnt (${code}) – nichts geschrieben`);
      return;
    }
    try {
      const device = deviceOf(ua);
      let path;
      let alg;
      if (seen.kind === 'registration') {
        alg = stored()?.entries?.find((e) => e.id === json.id)?.alg;
        path = writeFixture(out, prefix, alg, registrationFixture(`${prefix}: ${device}, Anlage über den Mitschreiber`,
          seen.fields.client_data, seen.fields.attestation_object), REGISTRATION_KEYS);
      } else {
        if (!before) throw new Error('Passkey stand vor der Anmeldung nicht in passkeys.json');
        alg = before.entry.alg;
        path = writeFixture(out, prefix, alg, assertionFixture(`${prefix}: ${device}, Anmeldung über den Mitschreiber`,
          seen.fields, before.entry, before.handle), ASSERTION_KEYS);
      }
      log(`${what} mitgeschrieben (${ALG_NAMES[alg] ?? `alg ${alg}`}): ${path}`);
    } catch (error) {
      log(`${what} angenommen, aber nicht geschrieben: ${error.message}`);
    }
  };

  const handle = (req, res) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('error', () => res.destroy());
    req.on('end', () => {
      const body = Buffer.concat(chunks);
      let seen = null;
      let before = null;
      try {
        seen = observed(req, body);
        if (seen?.kind === 'assertion') {
          // Der gespeicherte Stand VOR der Anmeldung (der Server zählt danach hoch).
          const doc = stored();
          const entry = doc?.entries?.find((e) => e.credential_id === seen.fields.id);
          const handleOf = entry && doc.accounts?.[entry.role]?.handle;
          if (entry && handleOf) before = { entry, handle: handleOf };
        }
      } catch {
        // Fester Text: Die Meldung könnte Teile der Anfrage oder der Datei zitieren.
        log('Mitschreiben: Anfrage oder passkeys.json nicht lesbar – diese Anfrage wird nicht mitgeschrieben');
        seen = null;
      }
      const up = httpRequest({
        host: '127.0.0.1', port: backendPort, method: req.method, path: req.url, headers: req.headers,
      }, (upRes) => {
        if (!seen) {
          res.writeHead(upRes.statusCode, upRes.statusMessage, upRes.rawHeaders);
          upRes.pipe(res);
          return;
        }
        const answer = [];
        upRes.on('data', (c) => answer.push(c));
        upRes.on('error', () => res.destroy());
        upRes.on('end', () => {
          const buf = Buffer.concat(answer);
          record(seen, upRes.statusCode, buf, before, req.headers['user-agent']);
          res.writeHead(upRes.statusCode, upRes.statusMessage, upRes.rawHeaders);
          res.end(buf);
        });
      });
      up.on('error', () => {
        if (!res.headersSent) res.writeHead(502, { 'content-type': 'text/plain; charset=utf-8' });
        res.end('Prüfstand nicht erreichbar');
      });
      up.end(body);
    });
  };

  let backendPort = 0;
  try {
    const v4 = createServer(handle);
    await listen(v4, port, '127.0.0.1');
    servers.push(v4);
    const proxyPort = v4.address().port;
    // Browser fragen localhost oft zuerst unter ::1 an; ohne IPv6 genügt 127.0.0.1.
    const v6 = createServer(handle);
    try {
      await listen(v6, proxyPort, '::1');
      servers.push(v6);
    } catch { /* kein ::1 auf diesem Rechner */ }
    const origin = `http://localhost:${proxyPort}`;
    backend = await startBackend({ config: { public_base_url: origin } });
    backendPort = Number(new URL(backend.base).port);
    const health = await backend.health();
    if (!/passkey_rp=localhost\b/.test(health.text)) throw new Error('Prüfstand bietet keine Passkeys für localhost an');
    return {
      origin,
      base: `http://127.0.0.1:${proxyPort}`,
      backend,
      async stop() {
        await Promise.all(servers.map((s) => new Promise((r) => { s.close(() => r()); s.closeAllConnections(); })));
        await backend.stop();
      },
    };
  } catch (error) {
    for (const s of servers) s.close();
    if (backend) await backend.stop();
    throw error;
  }
}

// ---- from-passkeys: Anlage aus einer passkeys.json --------------------------

// Schreibt die Anlage des einen Eintrags mit dem Namen label. Gibt aus der
// Datei nichts aus – sie stammt aus einer Sicherung.
function fromPasskeys(file, label, prefix, out = TESTDATA) {
  checkPrefix(prefix, out);
  if (typeof label !== 'string' || label === '') throw new UsageError('--label fehlt');
  let doc;
  try {
    if (statSync(file).size > 4 << 20) throw new Error('zu groß');
    doc = JSON.parse(readFileSync(file, 'utf8'));
  } catch {
    // Die Meldung von JSON.parse zitierte Teile der Datei.
    throw new Error(`${file}: keine lesbare passkeys.json`);
  }
  if (!doc || doc.schema !== 1 || !Array.isArray(doc.entries)) throw new Error(`${file}: keine passkeys.json (Schema 1)`);
  const matches = doc.entries.filter((e) => e && e.label === label);
  if (matches.length === 0) throw new Error(`kein Passkey mit dem Namen ${JSON.stringify(label)}`);
  if (matches.length > 1) throw new Error(`${matches.length} Passkeys mit dem Namen ${JSON.stringify(label)} – nicht eindeutig`);
  const [entry] = matches;
  const fixture = registrationFixture(`${prefix}: Anlage aus passkeys.json (Sicherung)`,
    entry.client_data_json, entry.attestation_object);
  return writeFixture(out, prefix, entry.alg, fixture, REGISTRATION_KEYS);
}

// ---- self-test ------------------------------------------------------------------

function check(cond, msg) {
  if (!cond) throw new Error(`Selbsttest: ${msg}`);
}

// Go wie tools/check-go.sh: PATH, dann die Installation pro Benutzer.
function findGo() {
  const exe = process.platform === 'win32' ? 'go.exe' : 'go';
  const dirs = [...String(process.env.PATH || '').split(delimiter),
    join(homedir(), 'go', 'bin'), join(homedir(), 'AppData', 'Local', 'Programs', 'go', 'bin')];
  for (const dir of dirs) {
    if (dir && existsSync(join(dir, exe))) return join(dir, exe);
  }
  throw new Error('go nicht gefunden (PATH, ~/AppData/Local/Programs/go/bin)');
}

async function selfTest() {
  const dir = mkdtempSync(join(tmpdir(), 'fw-passkey-record-'));
  const before = new Set(readdirSync(TESTDATA));
  const lines = [];
  let rec = null;
  try {
    rec = await startRecorder({ prefix: 'selftest', out: dir, log: (l) => lines.push(l) });
    const bench = { base: rec.base };
    const s = await session(bench, ADMIN);

    const es = new SoftAuthenticator({ alg: 'ES256', origin: rec.origin });
    check((await addPasskey(s, es, 'Selbsttest ES256', ADMIN.password)).ok === true, 'Anlage ES256');
    check((await passkeyLogin(bench, es, { counter: 1 })).status === 200, 'Anmeldung ES256');
    // RS256 als multipart/form-data wie die Oberfläche (api.js: FormData).
    const rs = new SoftAuthenticator({ alg: 'RS256', origin: rec.origin });
    const options = await s.post({ action: 'passkey_register_options', label: 'Selbsttest RS256', password: ADMIN.password });
    check(options.ok === true, 'Optionen RS256');
    const form = new FormData();
    form.set('action', 'passkey_register');
    form.set('label', 'Selbsttest RS256');
    for (const [k, v] of Object.entries(rs.register(options.publicKey))) form.set(k, v);
    const multipart = await fetch(`${rec.base}/dashboard_api.php`, {
      method: 'POST', body: form, headers: { cookie: s.cookie, 'x-csrf-token': (await s.get('status')).csrf },
    });
    check(multipart.status === 200 && (await multipart.json()).ok === true, 'Anlage RS256 (multipart)');
    check((await passkeyLogin(bench, rs, { counter: 7 })).status === 200, 'Anmeldung RS256');
    // Abgelehnt: nichts geschrieben.
    const foreign = new SoftAuthenticator({ alg: 'ES256', origin: 'http://localhost:1' });
    check((await addPasskey(s, foreign, 'Fremd', ADMIN.password)).ok === false, 'Anlage mit fremder Herkunft abgelehnt');
    check((await passkeyLogin(bench, es, { counter: 2, origin: 'http://localhost:1' })).status === 401,
      'Anmeldung mit fremder Herkunft abgelehnt');

    const want = ['selftest-es256-assertion-1.json', 'selftest-es256-registration-1.json',
      'selftest-rs256-assertion-1.json', 'selftest-rs256-registration-1.json'];
    check(JSON.stringify(readdirSync(dir).sort()) === JSON.stringify(want), `Dateien ${readdirSync(dir)}`);
    check(lines.filter((l) => l.includes('abgelehnt')).length === 2, `zwei Ablehnungen gemeldet: ${lines.join(' | ')}`);
    const a1 = JSON.parse(readFileSync(join(dir, 'selftest-es256-assertion-1.json'), 'utf8'));
    check(a1.stored_sign_count === 0 && a1.alg === -7 && a1.credential_id === es.credentialId,
      'Anmeldung ES256 mit dem Stand VOR ihr (Zähler 0)');
    check(a1.rp_id === 'localhost' && a1.origin === rec.origin, 'RP und Herkunft der Aufnahme');
    // Nur die Felder der Prüf-Daten, nichts aus Cookie oder Formular.
    const cookieValue = s.cookie.split('=')[1];
    for (const f of want) {
      const text = readFileSync(join(dir, f), 'utf8');
      const doc = JSON.parse(text);
      const keys = doc.kind === 'registration' ? REGISTRATION_KEYS : ASSERTION_KEYS;
      check(JSON.stringify(Object.keys(doc)) === JSON.stringify(keys), `${f}: Felder ${Object.keys(doc)}`);
      check(!text.includes(cookieValue) && !text.includes('Selbsttest') && !/"(?:password|csrf|label|action)"/.test(text),
        `${f}: nichts außer den Prüf-Daten`);
    }

    // from-passkeys aus der passkeys.json des Prüfstands.
    const stored = rec.backend.files.path('passkeys.json');
    const fromBackup = fromPasskeys(stored, 'Selbsttest RS256', 'selftest-backup', dir);
    check(fromBackup.endsWith('selftest-backup-rs256-registration-1.json'), 'from-passkeys schreibt');
    for (const bad of ['windows-hello-rs256', 'es256', 'pc-eddsa-1']) {
      try {
        fromPasskeys(stored, 'Selbsttest RS256', bad, dir);
        check(false, `--name ${bad} angenommen`);
      } catch (error) {
        check(error instanceof UsageError && /ohne es256/.test(error.message), `--name ${bad}: ${error.message}`);
      }
    }
    try {
      fromPasskeys(stored, 'fehlt', 'selftest-backup', dir);
      check(false, 'from-passkeys ohne Treffer');
    } catch (error) {
      check(error.message.startsWith('kein Passkey mit dem Namen'), `from-passkeys: ${error.message}`);
    }
    // Zwei Einträge mit demselben Namen: nicht eindeutig.
    const twin = new SoftAuthenticator({ alg: 'ES256', origin: rec.origin });
    check((await addPasskey(s, twin, 'Selbsttest ES256', ADMIN.password)).ok === true, 'zweite Anlage mit demselben Namen');
    try {
      fromPasskeys(stored, 'Selbsttest ES256', 'selftest-backup', dir);
      check(false, 'from-passkeys mit zwei Treffern');
    } catch (error) {
      check(/2 Passkeys .* nicht eindeutig/.test(error.message), `from-passkeys: ${error.message}`);
    }
    // Die dritte Anlage schrieb der Proxy mit: weg damit, sie prüft nichts Neues.
    rmSync(join(dir, 'selftest-es256-registration-2.json'));

    await rec.stop();
    rec = null;

    // TestRecordedFixtures über die Aufnahmen.
    const run = spawnSync(findGo(), ['test', '-mod=vendor', '-count=1', '-v', '-run', 'Fixtures', './internal/webauthn'], {
      cwd: REPO, env: { ...process.env, FW_WEBAUTHN_FIXTURES: dir }, encoding: 'utf8',
    });
    const output = `${run.stdout || ''}${run.stderr || ''}`;
    check(run.status === 0, `go test:\n${output}`);
    for (const f of [...want, 'selftest-backup-rs256-registration-1.json']) {
      check(output.includes(`--- PASS: TestRecordedFixtures/${f.replace(/\.json$/, '')} `), `go test prüfte ${f} nicht:\n${output}`);
    }
  } finally {
    if (rec) await rec.stop().catch(() => {});
    rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 });
  }
  const left = readdirSync(TESTDATA).filter((f) => !before.has(f));
  check(left.length === 0, `unter testdata/ liegt Neues: ${left.join(', ')}`);
  check(!existsSync(dir), `Temp-Ordner ${dir} blieb liegen`);
  console.log('Selbsttest bestanden: 5 Prüf-Daten aufgenommen und von TestRecordedFixtures geprüft, testdata/ unberührt.');
}

// ---- Aufruf ---------------------------------------------------------------------

const USAGE = `Aufruf:
  node tests/backend/record-passkey.mjs serve --name <präfix> [--port <n>] [--out <ordner>]
  node tests/backend/record-passkey.mjs from-passkeys <passkeys.json> --label <name> --name <präfix> [--out <ordner>]
  node tests/backend/record-passkey.mjs self-test
serve und self-test brauchen FW_GO_BIN (absoluter Pfad von bin/fw-alarm, bauen mit bash tools/test-go.sh).`;

function option(args, name) {
  const i = args.indexOf(name);
  if (i < 0) return undefined;
  if (i + 1 >= args.length) throw new UsageError(`${name} ohne Wert`);
  return args[i + 1];
}

async function main(argv) {
  const [cmd, ...args] = argv;
  if (cmd === 'self-test') return selfTest();
  if (cmd === 'from-passkeys') {
    const file = args[0];
    if (!file || file.startsWith('--')) throw new UsageError('passkeys.json fehlt');
    const path = fromPasskeys(file, option(args, '--label'), option(args, '--name'), resolve(option(args, '--out') ?? TESTDATA));
    console.log(`Anlage geschrieben: ${path}`);
    console.log('Prüfen: go test ./internal/webauthn -run Fixtures');
    return undefined;
  }
  if (cmd === 'serve') {
    const portText = option(args, '--port');
    const port = portText === undefined ? 0 : Number(portText);
    if (!(Number.isInteger(port) && port >= 0 && port < 65536)) throw new UsageError('--port: 0 bis 65535');
    const rec = await startRecorder({ prefix: option(args, '--name'), out: resolve(option(args, '--out') ?? TESTDATA), port });
    console.log(`Im Browser öffnen: ${rec.origin}/  (genau so, mit localhost)`);
    console.log('Anmelden als admin / test, Einstellungen → Passkeys → „Passkey hinzufügen“; abmelden; „Mit Passkey anmelden“.');
    console.log('Beenden mit Strg+C.');
    let stopping = false;
    const shutdown = async () => {
      if (stopping) return;
      stopping = true;
      let code = 0;
      try {
        await rec.stop();
      } catch (error) {
        console.error(`FEHLER beim Beenden: ${error.message}`);
        code = 1;
      } finally {
        process.exit(code);
      }
    };
    process.on('SIGINT', shutdown);
    process.on('SIGTERM', shutdown);
    return new Promise(() => {}); // läuft bis Strg+C
  }
  throw new UsageError(cmd ? `unbekannter Befehl ${cmd}` : 'Befehl fehlt');
}

try {
  await main(process.argv.slice(2));
} catch (error) {
  if (error instanceof UsageError) {
    console.error(`${error.message}\n${USAGE}`);
    process.exit(2);
  }
  console.error(`FEHLER: ${error.message}`);
  process.exit(1);
}
