// Software-Authenticator für die Server-Tests der Passkeys (Passkey-Spec
// §14): baut mit selbst erzeugten Schlüsseln (P-256 für ES256, RSA-2048 für
// RS256) genau die Felder, die passkey.js aus der Antwort des Browsers
// schickt – bei der Anlage client_data und attestation_object (Format
// "none"), bei der Anmeldung id, client_data, authenticator_data, signature
// und user_handle, alle base64url ohne Auffüllung. Ein Test verdirbt über
// die Optionen von register()/assert() gezielt einen Teil (flags, Herkunft,
// Art, Zähler, Handle).
//
// Dazu der Prüfstand mit Passkeys (passkeyBackend) und die Wege über HTTP:
// Passkey anlegen (addPasskey), mit Passkey anmelden (passkeyLogin) und eine
// Sitzung aus dem Cookie einer Passkey-Anmeldung (cookieSession).
//
// Der Prüfstand lauscht auf 127.0.0.1, die RP-ID kann aber keine IP sein
// (§9): public_base_url ist deshalb http://localhost:<port>. Die Herkunft
// in clientDataJSON ist genau diese; die Anfragen selbst gehen weiter an
// 127.0.0.1 – der Server vergleicht die Herkunft aus clientDataJSON, nie
// den Host der Anfrage.
import { createHash, generateKeyPairSync, randomBytes, sign } from 'node:crypto';
import { postForm, request, startBackend } from './harness.mjs';

// Bits der flags in der authenticatorData (WebAuthn §6.1).
export const FLAG_UP = 0x01; // Benutzer anwesend
export const FLAG_UV = 0x04; // Benutzer bestätigt
export const FLAG_BE = 0x08; // kann gesichert werden
export const FLAG_BS = 0x10; // ist gesichert
export const FLAG_AT = 0x40; // attestedCredentialData folgen

export const RP_ID = 'localhost';

const ALGS = { ES256: -7, RS256: -257 };
const SESSION_COOKIE = 'boss925_dashboard';

const sha256 = (data) => createHash('sha256').update(data).digest();
const b64url = (buf) => Buffer.from(buf).toString('base64url');

// ---- CBOR ------------------------------------------------------------------
// Minimal und deterministisch (RFC 8949): ganze Zahlen, Buffer (Bytes),
// Text, Array und Map (Reihenfolge der Map wie eingefügt), Längen und
// Zahlen in der kürzesten Form. Alles andere ist ein Fehler im Test.
function head(major, n) {
  const big = BigInt(n);
  if (big < 24n) return Buffer.from([(major << 5) | Number(big)]);
  if (big < 0x100n) return Buffer.from([(major << 5) | 24, Number(big)]);
  if (big < 0x10000n) {
    const b = Buffer.alloc(3);
    b[0] = (major << 5) | 25;
    b.writeUInt16BE(Number(big), 1);
    return b;
  }
  if (big < 0x100000000n) {
    const b = Buffer.alloc(5);
    b[0] = (major << 5) | 26;
    b.writeUInt32BE(Number(big), 1);
    return b;
  }
  const b = Buffer.alloc(9);
  b[0] = (major << 5) | 27;
  b.writeBigUInt64BE(big, 1);
  return b;
}

export function cborEncode(value) {
  if (typeof value === 'number') {
    if (!Number.isSafeInteger(value)) throw new Error(`cborEncode: nur ganze Zahlen, nicht ${value}`);
    return value >= 0 ? head(0, value) : head(1, -1 - value);
  }
  if (Buffer.isBuffer(value)) return Buffer.concat([head(2, value.length), value]);
  if (typeof value === 'string') {
    const text = Buffer.from(value, 'utf8');
    return Buffer.concat([head(3, text.length), text]);
  }
  if (Array.isArray(value)) return Buffer.concat([head(4, value.length), ...value.map(cborEncode)]);
  if (value instanceof Map) {
    const parts = [head(5, value.size)];
    for (const [k, v] of value) parts.push(cborEncode(k), cborEncode(v));
    return Buffer.concat(parts);
  }
  throw new Error(`cborEncode: ${Object.prototype.toString.call(value)} gibt es hier nicht`);
}

// ---- Authenticator ---------------------------------------------------------
// Ein Passkey auf einem Gerät: Schlüssel, Credential-ID (32 Zufallsbytes) und
// – nach register() – der Handle des Kontos, den der Server in den Optionen
// vergab (er kommt bei der Anmeldung als user_handle zurück).
export class SoftAuthenticator {
  constructor({ alg = 'ES256', origin, rpId = RP_ID } = {}) {
    if (!(alg in ALGS)) throw new Error(`SoftAuthenticator: Algorithmus ${alg} (ES256 oder RS256)`);
    if (!origin) throw new Error('SoftAuthenticator: origin fehlt');
    this.alg = alg;
    this.origin = origin;
    this.rpId = rpId;
    this.credId = randomBytes(32);
    this.handle = null;
    const pair = alg === 'ES256'
      ? generateKeyPairSync('ec', { namedCurve: 'P-256' })
      : generateKeyPairSync('rsa', { modulusLength: 2048 });
    this.privateKey = pair.privateKey;
    this.publicKey = pair.publicKey;
  }

  // Die Credential-ID, wie der Server sie in excludeCredentials nennt.
  get credentialId() { return b64url(this.credId); }

  // Der öffentliche Schlüssel als COSE-Map, wie Authenticatoren ihn
  // schreiben (RFC 9053, RFC 8230).
  coseKey() {
    const jwk = this.publicKey.export({ format: 'jwk' });
    if (this.alg === 'ES256') {
      return new Map([[1, 2], [3, ALGS.ES256], [-1, 1],
        [-2, Buffer.from(jwk.x, 'base64url')], [-3, Buffer.from(jwk.y, 'base64url')]]);
    }
    return new Map([[1, 3], [3, ALGS.RS256], [-1, Buffer.from(jwk.n, 'base64url')], [-2, Buffer.from(jwk.e, 'base64url')]]);
  }

  // clientDataJSON in der Reihenfolge von Chrome.
  clientData(type, challenge, origin) {
    return Buffer.from(JSON.stringify({ type, challenge, origin, crossOrigin: false }), 'utf8');
  }

  authData(flags, counter, attested, aaguid = Buffer.alloc(16)) {
    const fixed = Buffer.alloc(5);
    fixed[0] = flags;
    fixed.writeUInt32BE(counter, 1);
    const parts = [sha256(this.rpId), fixed];
    if (attested) {
      const len = Buffer.alloc(2);
      len.writeUInt16BE(this.credId.length);
      parts.push(aaguid, len, this.credId, cborEncode(this.coseKey()));
    }
    return Buffer.concat(parts);
  }

  // Signatur über data – ES256: ASN.1-DER, RS256: PKCS#1 v1.5 (Standard von
  // sign für RSA).
  sign(data) {
    return this.alg === 'ES256'
      ? sign('sha256', data, { key: this.privateKey, dsaEncoding: 'der' })
      : sign('sha256', data, this.privateKey);
  }

  // Antwort auf navigator.credentials.create() mit den Optionen publicKey
  // aus passkey_register_options. Merkt sich den Handle des Kontos.
  // selfAttest: Selbstattestierung im Format „packed“ (attStmt {alg, sig},
  // sig über authData ‖ SHA-256(clientDataJSON) mit dem eigenen Schlüssel,
  // AAGUID aaguid), editStmt ändert diese Map danach.
  register(publicKey, {
    flags = FLAG_UP | FLAG_UV | FLAG_AT, origin = this.origin, type = 'webauthn.create', fmt, selfAttest = false,
    aaguid, editStmt,
  } = {}) {
    this.handle = publicKey.user.id;
    const clientData = this.clientData(type, publicKey.challenge, origin);
    const authData = this.authData(flags, 0, true, aaguid);
    let attStmt = new Map();
    if (selfAttest) {
      attStmt = new Map([['alg', ALGS[this.alg]], ['sig', this.sign(Buffer.concat([authData, sha256(clientData)]))]]);
      editStmt?.(attStmt);
    }
    const att = new Map([['fmt', fmt ?? (selfAttest ? 'packed' : 'none')], ['attStmt', attStmt], ['authData', authData]]);
    return {
      client_data: b64url(clientData),
      attestation_object: b64url(cborEncode(att)),
    };
  }

  // Antwort auf navigator.credentials.get() mit den Optionen publicKey aus
  // passkey_options. handle: ein anderer Benutzer-Handle (base64url) statt
  // des eigenen.
  assert(publicKey, { flags = FLAG_UP | FLAG_UV, counter = 0, origin = this.origin, type = 'webauthn.get', handle } = {}) {
    const clientData = this.clientData(type, publicKey.challenge, origin);
    const authData = this.authData(flags, counter, false);
    const signature = this.sign(Buffer.concat([authData, sha256(clientData)]));
    return {
      id: this.credentialId,
      client_data: b64url(clientData),
      authenticator_data: b64url(authData),
      signature: b64url(signature),
      user_handle: handle ?? this.handle ?? '',
    };
  }
}

// ---- Prüfstand und Wege über HTTP ---------------------------------------------
// startBackend mit Passkeys: public_base_url = http://localhost:<port>. Auch
// configure() und reset() behalten sie (configure ist nicht
// aufsummierend); configure({ public_base_url: null }) schaltet Passkeys ab.
// backend.passkeyOrigin ist die Herkunft für die Authenticatoren.
export async function passkeyBackend(options = {}) {
  const backend = await startBackend(options);
  const origin = backend.base.replace('://127.0.0.1:', '://localhost:');
  const configure = backend.configure;
  const reset = backend.reset;
  backend.passkeyOrigin = origin;
  backend.configure = (overrides = {}) => configure({ public_base_url: origin, ...overrides });
  backend.reset = async () => {
    await reset();
    await backend.configure();
  };
  await backend.configure(options.config ?? {});
  return backend;
}

const asJson = (res) => {
  try { return { ...JSON.parse(res.text), http: res.status }; } catch { return { http: res.status, raw: res.text }; }
};

// Legt über die Sitzung session (harness.session oder cookieSession) einen
// Passkey an: passkey_register_options mit label und password, dann
// passkey_register mit der Antwort von auth. Liefert die Antwort der Anlage
// ({ ok, id }) – bei abgelehnten Optionen deren Antwort.
export async function addPasskey(session, auth, label, password) {
  const options = await session.post({ action: 'passkey_register_options', label, password });
  if (!options.ok) return options;
  return session.post({ action: 'passkey_register', label, ...auth.register(options.publicKey) });
}

// Die Optionen der Anmeldung (POST index.php action=passkey_options).
export async function loginOptions(backend, headers = {}) {
  return asJson(await postForm(`${backend.base}/index.php`, { action: 'passkey_options' }, headers));
}

// Schickt die Felder einer Anmeldung genau so (POST index.php
// action=passkey_login) – auch für eine Wiederholung.
export async function sendPasskeyLogin(backend, fields, headers = {}) {
  const res = await postForm(`${backend.base}/index.php`, { action: 'passkey_login', ...fields }, headers);
  const set = (res.headers.getSetCookie?.() ?? []).find((c) => c.startsWith(`${SESSION_COOKIE}=`));
  return { status: res.status, json: asJson(res), cookie: set ? set.split(';')[0] : '' };
}

// Meldet mit auth an: Optionen holen (außer opts.publicKey ist gegeben),
// opts.challenge statt der geholten (z.B. die einer Anlage), dann
// assert(…, opts) und POST. opts.headers gehen nur an die Anmeldung.
// Liefert { status, json, cookie, fields } – cookie als 'name=wert' ('' ohne).
export async function passkeyLogin(backend, auth, opts = {}) {
  const { publicKey: given, challenge, headers = {}, ...assertOpts } = opts;
  let publicKey = given;
  if (!publicKey) {
    const options = await loginOptions(backend);
    if (!options.ok) throw new Error(`passkey_options: ${JSON.stringify(options)}`);
    publicKey = options.publicKey;
  }
  if (challenge) publicKey = { ...publicKey, challenge };
  const fields = auth.assert(publicKey, assertOpts);
  return { ...(await sendPasskeyLogin(backend, fields, headers)), fields };
}

// Die Dashboard-API mit dem Cookie einer Anmeldung (wie harness.session,
// aber ohne selbst anzumelden): get/post, CSRF aus dem Status.
export async function cookieSession(backend, cookie) {
  const api = (action, params = {}) => `${backend.base}/dashboard_api.php?` + new URLSearchParams({ action, ...params });
  const status = asJson(await request(api('status'), { headers: { cookie } }));
  if (status.http !== 200 || !status.csrf) throw new Error(`Sitzung aus dem Cookie: ${JSON.stringify(status)}`);
  const csrf = status.csrf;
  return {
    cookie,
    async get(action, params = {}) {
      return asJson(await request(api(action, params), { headers: { cookie } }));
    },
    async post(fields) {
      return asJson(await postForm(`${backend.base}/dashboard_api.php`, fields, { cookie, 'x-csrf-token': csrf }));
    },
  };
}
