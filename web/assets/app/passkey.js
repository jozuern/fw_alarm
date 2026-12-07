// Passkeys im Browser (FW.passkey, Passkey-Spec §5.1, §5.2, §12):
// base64url hin und zurück, Optionen des Servers in ArrayBuffer wandeln,
// Antworten des Browsers in Formularfelder, die Anmeldeseite (Knopf
// „Mit Passkey anmelden“, Optionen vorab holen, Meldungen) und die zwei
// Schritte der Anlage unter Einstellungen → Konto → Passkeys
// (prepare → create).
//
// Klassisches Skript ohne Preact. Geladen auf der Anmeldeseite (dort gibt
// es weder Preact noch FW.api – Anfragen gehen über fetch) und in der
// App-Hülle nach api.js (prepare/create nutzen FW.api samt CSRF). Es wirft
// beim Laden in keinem der beiden Fälle.
//
// Safari verlangt für get()/create() eine Nutzer-Geste: Beide laufen direkt
// im Klick, ohne eine Anfrage davor (ein fetch dazwischen kann die Geste
// verbrauchen). Die Optionen holt die Anmeldeseite deshalb schon beim
// Laden, die Anlage im Schritt „Weiter“ (prepare).
//
// Das Passwort der Anlage geht nur an den Server – nie in localStorage,
// die Konsole oder das DOM.
(function (root) {
  'use strict';
  const FW = root.FW = root.FW || {};

  // Optionen der Anmeldeseite gelten beim Server 300 s; älter als 240 s
  // werden sie vor get() neu geholt (Passkey-Spec §5.1).
  const OPTIONS_MAX_AGE_MS = 240000;
  // Zeitlimit der Anfragen der Anmeldeseite: Ein Fehlschlag kostet beim
  // Server 1 s Pause.
  const REQUEST_TIMEOUT_MS = 20000;

  // Texte der Anmeldeseite (Passkey-Spec §12; 429/403 = die Sätze der
  // Passwort-Anmeldung, internal/web/pages.go).
  const TEXT = Object.freeze({
    cancelled: 'Abgebrochen.',
    // Abbruch bei der Anlage (Einstellungen): sagt, dass nichts entstand.
    createCancelled: 'Abgebrochen – nichts angelegt.',
    existsHere: 'Auf diesem Gerät gibt es schon einen Passkey für dieses Konto.',
    failed: 'Anmeldung mit Passkey fehlgeschlagen – bitte mit Passwort anmelden.',
    blocked: 'Zu viele Fehlversuche von dieser Adresse – bitte später erneut versuchen.',
    forbidden: 'Anmeldung nur direkt über diese Seite möglich.',
    unreachable: 'Server nicht erreichbar – bitte noch einmal versuchen.',
    // 503 busy: Die Menge der verbrauchten Challenges ist voll (frei nach
    // höchstens 5 Minuten) – nicht gezählt, das Passwort geht.
    busy: 'Gerade zu viele Anmeldungen mit Passkey – bitte in ein paar Minuten noch einmal versuchen oder mit Passwort anmelden.',
    tapAgain: 'Bitte noch einmal tippen.'
  });

  // Antworten der Anlage (Passkey-Spec §5.5). emergency und storage bringen
  // ihren Satz selbst mit.
  const CODE_TEXT = Object.freeze({
    password: 'Passwort falsch.',
    blocked: TEXT.blocked,
    busy: 'Gerade zu viele Anmeldungen gleichzeitig – bitte in ein paar Sekunden noch einmal versuchen.',
    label: 'Name ungültig – 1 bis 40 Zeichen, ohne Steuer- und unsichtbare Zeichen.',
    passkey_limit: 'Höchstzahl erreicht – erst einen Passkey löschen.',
    passkey_exists: 'Diesen Passkey gibt es schon.',
    passkey_invalid: 'Der Server hat den Passkey nicht angenommen – nichts angelegt.',
    passkey_off: 'Passkeys sind auf diesem Server gerade nicht möglich.',
    // 429 too_many: höchstens 10 neue Passkeys je Adresse und Konto in einer
    // Stunde (Sicherheits-Durchsicht C-L2).
    too_many: 'Zu viele neue Passkeys von dieser Adresse in der letzten Stunde – bitte später noch einmal versuchen.'
  });

  // Antworten des zweiten Schritts (create): busy heißt dort nicht „kein
  // Platz für die Passwortprüfung“ (Sekunden), sondern „Menge der
  // verbrauchten Challenges voll“ (bis zu 5 Minuten).
  const CREATE_TEXT = Object.freeze(Object.assign({}, CODE_TEXT, {
    busy: 'Gerade zu viele Anmeldungen mit Passkey – nichts angelegt; bitte in ein paar Minuten noch einmal versuchen.',
    too_many: 'Zu viele neue Passkeys von dieser Adresse in der letzten Stunde – nichts angelegt; bitte später noch einmal versuchen.'
  }));

  // ==== base64url (ohne Auffüllung, '-' und '_') ===========================
  const ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';
  const INDEX = Object.create(null);
  for (let i = 0; i < ALPHABET.length; i++) INDEX[ALPHABET[i]] = i;

  // Die Bytes eines ArrayBuffer bzw. einer Ansicht darauf. Der Vergleich
  // über das Tag gilt auch für Puffer aus einem anderen Fenster (Realm).
  function bytesOf(buf) {
    if (Object.prototype.toString.call(buf) === '[object ArrayBuffer]') return new Uint8Array(buf);
    if (ArrayBuffer.isView(buf)) return new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
    throw new TypeError('Keine Bytes');
  }

  function toB64url(buf) {
    const b = bytesOf(buf);
    let out = '';
    for (let i = 0; i < b.length; i += 3) {
      const n = (b[i] << 16) | ((i + 1 < b.length ? b[i + 1] : 0) << 8) | (i + 2 < b.length ? b[i + 2] : 0);
      out += ALPHABET[(n >> 18) & 63] + ALPHABET[(n >> 12) & 63];
      if (i + 1 < b.length) out += ALPHABET[(n >> 6) & 63];
      if (i + 2 < b.length) out += ALPHABET[n & 63];
    }
    return out;
  }

  // Streng: nur das Alphabet, keine Auffüllung, keine unmögliche Länge.
  function fromB64url(s) {
    if (typeof s !== 'string' || s.length % 4 === 1) throw new TypeError('Kein base64url');
    const out = new Uint8Array(Math.floor(s.length * 3 / 4));
    let bits = 0;
    let acc = 0;
    let j = 0;
    for (let i = 0; i < s.length; i++) {
      const v = INDEX[s[i]];
      if (v === undefined) throw new TypeError('Kein base64url');
      acc = (acc << 6) | v;
      bits += 6;
      if (bits >= 8) {
        bits -= 8;
        out[j++] = (acc >> bits) & 255;
      }
    }
    return out.buffer;
  }

  // ==== Optionen und Antworten =============================================
  const withIds = (list) => (Array.isArray(list)
    ? list.map((c) => Object.assign({}, c, { id: fromB64url(c.id) }))
    : list);

  // Optionen für navigator.credentials.get(): challenge und
  // allowCredentials[].id als ArrayBuffer, alles andere wie geliefert. Die
  // Vorlage bleibt unverändert.
  function decodeRequest(publicKey) {
    const out = Object.assign({}, publicKey);
    out.challenge = fromB64url(publicKey.challenge);
    if (publicKey.allowCredentials !== undefined) out.allowCredentials = withIds(publicKey.allowCredentials);
    return out;
  }

  // Optionen für navigator.credentials.create(): challenge, user.id und
  // excludeCredentials[].id als ArrayBuffer.
  function decodeCreation(publicKey) {
    const out = Object.assign({}, publicKey);
    out.challenge = fromB64url(publicKey.challenge);
    out.user = Object.assign({}, publicKey.user, { id: fromB64url(publicKey.user.id) });
    if (publicKey.excludeCredentials !== undefined) out.excludeCredentials = withIds(publicKey.excludeCredentials);
    return out;
  }

  // Die Felder von action=passkey_login (Passkey-Spec §5.1).
  function encodeAssertion(cred) {
    const r = cred.response;
    return {
      id: toB64url(cred.rawId),
      client_data: toB64url(r.clientDataJSON),
      authenticator_data: toB64url(r.authenticatorData),
      signature: toB64url(r.signature),
      user_handle: r.userHandle ? toB64url(r.userHandle) : ''
    };
  }

  // Die Felder von passkey_register ohne label (Passkey-Spec §5.2).
  function encodeAttestation(cred) {
    const r = cred.response;
    return { client_data: toB64url(r.clientDataJSON), attestation_object: toB64url(r.attestationObject) };
  }

  function supported() {
    const nav = root.navigator;
    return !!(root.PublicKeyCredential && nav && nav.credentials
      && typeof nav.credentials.get === 'function' && typeof nav.credentials.create === 'function');
  }

  // Ein Fehler des Browsers bei get()/create() als Satz.
  function errorText(err) {
    const name = err && typeof err.name === 'string' ? err.name : '';
    if (name === 'NotAllowedError') return TEXT.cancelled;
    if (name === 'InvalidStateError') return TEXT.existsHere;
    return `Passkey im Browser fehlgeschlagen${name ? ` (${name})` : ''}.`;
  }

  // get()/create() sofort aufrufen – auch ein synchroner Fehler wird ein
  // abgelehntes Promise.
  function callCredentials(method, publicKey) {
    try {
      return Promise.resolve(root.navigator.credentials[method]({ publicKey }));
    } catch (err) {
      return Promise.reject(err);
    }
  }

  // ==== Anmeldeseite =========================================================
  // Monotone Zeit, wo vorhanden (eine verstellte Uhr verlängert nichts).
  const now = () => (root.performance && typeof root.performance.now === 'function'
    ? root.performance.now() : Date.now());

  function timeoutSignal(ms) {
    if (typeof AbortSignal !== 'undefined' && AbortSignal && typeof AbortSignal.timeout === 'function') {
      return { signal: AbortSignal.timeout(ms), cancel: () => {} };
    }
    if (typeof AbortController === 'undefined') return { signal: undefined, cancel: () => {} };
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), ms);
    return { signal: ctrl.signal, cancel: () => clearTimeout(timer) };
  }

  const formBody = (fields) => Object.keys(fields)
    .map((k) => `${encodeURIComponent(k)}=${encodeURIComponent(fields[k])}`).join('&');

  // POST index.php als Formular. Liefert {status, json}; status 0 = keine
  // Antwort (Netz, Zeitlimit).
  async function postIndex(fields) {
    const t = timeoutSignal(REQUEST_TIMEOUT_MS);
    try {
      const res = await root.fetch('index.php', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        body: formBody(fields),
        signal: t.signal
      });
      let json = null;
      try { json = JSON.parse(await res.text()); } catch (e) { json = null; }
      return { status: res.status, json: json && typeof json === 'object' ? json : null };
    } catch (err) {
      return { status: 0, json: null };
    } finally {
      t.cancel();
    }
  }

  // Satz zu einer abgelehnten Antwort von index.php (Passkey-Spec §12).
  // 429 und 403 gelten nur mit dem code des Servers als Sperre bzw. fremde
  // Seite – ohne JSON (etwa von Cloudflare) sind sie ein HTTP-Fehler.
  function loginText(status, json) {
    const code = json && typeof json.code === 'string' ? json.code : '';
    if (status === 429 && code === 'blocked') return TEXT.blocked;
    if (status === 403 && code === 'forbidden') return TEXT.forbidden;
    if (status === 503 && code === 'busy') return TEXT.busy;
    if (status === 401 || status === 404 || status === 200) return TEXT.failed;
    return TEXT.unreachable;
  }

  // Meldungszeile wie ui.Msg: Farbe UND Zeichen (✕/!), „info“ ohne Zeichen.
  const SYMBOL = { error: '✕', warn: '!' };
  function showMessage(doc, el, kind, text) {
    el.textContent = '';
    el.className = 'msg login-passkey-msg' + (text && kind ? ` msg-${kind}` : '');
    if (!text) return;
    if (SYMBOL[kind]) {
      const sym = doc.createElement('span');
      sym.className = 'msg-sym';
      sym.setAttribute('aria-hidden', 'true');
      sym.textContent = SYMBOL[kind];
      el.appendChild(sym);
    }
    const span = doc.createElement('span');
    span.className = 'msg-text';
    span.textContent = text;
    el.appendChild(span);
  }

  // Zeigt den Knopf, wenn die Seite Passkeys anbietet (meta passkey=1) und
  // der Browser WebAuthn kann, holt die Optionen vorab und verdrahtet den
  // Klick. Liefert, ob der Knopf gezeigt wird. Sonst bleibt die Seite, wie
  // sie ohne JavaScript ist.
  function initLoginPage(doc) {
    if (!doc || typeof doc.querySelector !== 'function') return false;
    const meta = doc.querySelector('meta[name="passkey"]');
    if (!meta || meta.getAttribute('content') !== '1' || !supported()) return false;
    const button = doc.getElementById('passkey-login');
    const msg = doc.getElementById('passkey-msg');
    if (!button || !msg) return false;
    const or = doc.querySelector('.login-or');

    let options = null;   // { publicKey (gewandelt), at }
    let loading = null;   // laufendes Holen der Optionen
    let busy = false;
    const say = (kind, text) => showMessage(doc, msg, kind, text);

    // Optionen holen; ein schon laufendes Holen wird mitbenutzt.
    function load() {
      if (!loading) {
        loading = postIndex({ action: 'passkey_options' }).then((res) => {
          let fresh = null;
          if (res.status === 200 && res.json && res.json.ok === true && res.json.publicKey) {
            try { fresh = decodeRequest(res.json.publicKey); } catch (e) { fresh = null; }
          }
          options = fresh ? { publicKey: fresh, at: now() } : null;
          loading = null;
          // 200 ohne brauchbare Optionen zählt wie keine Antwort.
          return fresh ? { ok: true } : { ok: false, status: res.status === 200 ? 0 : res.status, json: res.json };
        });
      }
      return loading;
    }

    // get() SOFORT (noch im Klick, wenn nicht neu geholt wurde), dann die
    // Antwort an den Server. refetched: Die Optionen wurden in diesem Klick
    // erst geholt – Safari kann die Geste dabei verbraucht haben.
    function attempt(publicKey, refetched) {
      return callCredentials('get', publicKey).then(async (cred) => {
        if (!cred) {
          say('info', TEXT.cancelled);
          return false;
        }
        options = null; // benutzt: Der nächste Versuch bekommt eine neue Challenge.
        const res = await postIndex(Object.assign({ action: 'passkey_login' }, encodeAssertion(cred)));
        if (res.status === 200 && res.json && res.json.ok === true) {
          root.location.href = 'index.php';
          return true;
        }
        say('error', loginText(res.status, res.json));
        load();
        return false;
      }, (err) => {
        if (err && err.name === 'NotAllowedError') {
          if (refetched) say('warn', TEXT.tapAgain);
          else say('info', TEXT.cancelled);
        } else {
          say('error', TEXT.failed);
        }
        return false;
      });
    }

    function onClick(event) {
      if (event && typeof event.preventDefault === 'function') event.preventDefault();
      if (busy) return Promise.resolve();
      busy = true;
      button.disabled = true;
      say('', '');
      let run;
      if (options && now() - options.at <= OPTIONS_MAX_AGE_MS) {
        run = attempt(options.publicKey, false);
      } else {
        options = null;
        run = load().then((res) => {
          if (!res.ok) {
            say('error', loginText(res.status, res.json));
            return false;
          }
          return attempt(options.publicKey, true);
        });
      }
      return run.then((done) => {
        if (done) return; // weiter zur App: Knopf bleibt gesperrt
        busy = false;
        button.disabled = false;
      }, () => {
        busy = false;
        button.disabled = false;
        say('error', TEXT.failed);
      });
    }

    button.classList.remove('is-hidden');
    if (or) or.classList.remove('is-hidden');
    button.addEventListener('click', onClick);
    load();
    return true;
  }

  // ==== Anlage (Einstellungen → Konto → Passkeys) =========================
  // Eine Ablehnung mit Satz: der des Servers (emergency, storage), sonst der
  // zum code aus texts (CODE_TEXT bzw. CREATE_TEXT).
  function refusal(code, message, texts) {
    const c = typeof code === 'string' && code ? code : 'error';
    const own = Object.prototype.hasOwnProperty.call(texts || CODE_TEXT, c) ? (texts || CODE_TEXT)[c] : '';
    return { ok: false, code: c, message: (typeof message === 'string' && message) || own || 'Anfrage abgelehnt.' };
  }

  function apiRefusal(err, texts) {
    const api = FW.api;
    const data = err && err.data;
    if (api && err instanceof api.ApiError) {
      if (err.kind === 'http' && data && typeof data.code === 'string' && data.code) return refusal(data.code, data.message, texts);
      return { ok: false, code: err.kind, message: api.errorText(err) };
    }
    return { ok: false, code: 'error', message: 'Anfrage fehlgeschlagen.' };
  }

  // Schritt 1 („Weiter“): Name und aktuelles Passwort an den Server, zurück
  // kommen die Optionen für create() – unverändert (base64url).
  async function prepare(label, password) {
    try {
      const json = await FW.api.post({ action: 'passkey_register_options', label, password });
      if (json && json.ok === true && json.publicKey && typeof json.publicKey === 'object') {
        return { ok: true, publicKey: json.publicKey };
      }
      return refusal(json && json.code, json && json.message);
    } catch (err) {
      return apiRefusal(err);
    }
  }

  // Schritt 2: MUSS direkt im Klick aufgerufen werden – create() läuft
  // sofort, danach geht die Antwort mit dem Namen an den Server. Ein
  // Abbruch heißt hier „Abgebrochen – nichts angelegt.“ (Passkey-Spec §12).
  function create(publicKey, label) {
    let pending;
    try {
      pending = callCredentials('create', decodeCreation(publicKey));
    } catch (err) {
      pending = Promise.reject(err);
    }
    return pending.then(async (cred) => {
      if (!cred) return { ok: false, code: 'browser', error: 'NotAllowedError', message: TEXT.createCancelled };
      let fields;
      try {
        fields = encodeAttestation(cred);
      } catch (err) {
        return { ok: false, code: 'browser', error: 'TypeError', message: errorText(err) };
      }
      try {
        const json = await FW.api.post(Object.assign({ action: 'passkey_register', label }, fields));
        if (json && json.ok === true) return { ok: true, id: json.id };
        return refusal(json && json.code, json && json.message, CREATE_TEXT);
      } catch (err) {
        return apiRefusal(err, CREATE_TEXT);
      }
    }, (err) => {
      const name = err && typeof err.name === 'string' ? err.name : '';
      return { ok: false, code: 'browser', error: name, message: name === 'NotAllowedError' ? TEXT.createCancelled : errorText(err) };
    });
  }

  FW.passkey = {
    supported,
    toB64url, fromB64url,
    decodeRequest, decodeCreation,
    encodeAssertion, encodeAttestation,
    initLoginPage,
    prepare, create,
    errorText
  };

  // Auf der Anmeldeseite (defer: das Dokument ist geparst) sofort; in der
  // App-Hülle fehlt meta passkey – dann geschieht nichts.
  if (root.document) {
    try {
      initLoginPage(root.document);
    } catch (err) {
      if (root.console && root.console.error) root.console.error(err);
    }
  }
})(typeof window !== 'undefined' ? window : globalThis);
