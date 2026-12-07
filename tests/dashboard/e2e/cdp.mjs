// Minimaler Chrome-DevTools-Protocol-Client (nur Node-Bordmittel, keine npm-Pakete).
import { spawn } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const CHROME = process.env.CHROME || 'C:/Program Files/Google/Chrome/Application/chrome.exe';
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

class Page {
  constructor(ws, targetId, browser) {
    this.ws = ws;
    this.targetId = targetId;
    this.browser = browser;
    this.nextId = 1;
    this.pending = new Map();
    this.waiters = [];
    this.listeners = [];
    ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(ev.data);
      if (msg.id && this.pending.has(msg.id)) {
        const { resolve, reject } = this.pending.get(msg.id);
        this.pending.delete(msg.id);
        msg.error ? reject(new Error(msg.error.message)) : resolve(msg.result);
      } else if (msg.method) {
        this.waiters = this.waiters.filter((w) => !(w.method === msg.method && (w.resolve(msg.params), true)));
        this.listeners.forEach((l) => { if (l.method === msg.method) l.fn(msg.params); });
      }
    });
  }

  // Dauerhafter Empfänger für ein CDP-Ereignis (z.B. Konsolenfehler sammeln).
  on(method, fn) {
    this.listeners.push({ method, fn });
  }

  send(method, params = {}) {
    const id = this.nextId++;
    this.ws.send(JSON.stringify({ id, method, params }));
    return new Promise((resolve, reject) => this.pending.set(id, { resolve, reject }));
  }

  once(method) {
    return new Promise((resolve) => this.waiters.push({ method, resolve }));
  }

  // mobile: auch Touch (wie ein iPhone). Ohne Touch-Emulation bewegen
  // Input.dispatchTouchEvent-Gesten auf einem Rechner ohne Touch-Hardware
  // (Linux-Runner der CI) z.B. keinen Regler - auf einem PC mit Touchscreen
  // aber schon; so verhalten sich beide gleich.
  async viewport({ width, height, mobile = false, scale = 1 }) {
    await this.send('Emulation.setDeviceMetricsOverride', {
      width, height, mobile, deviceScaleFactor: scale,
    });
    await this.send('Emulation.setTouchEmulationEnabled', mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false });
  }

  async goto(url) {
    const loaded = this.once('Page.loadEventFired');
    await this.send('Page.navigate', { url });
    await loaded;
  }

  async eval(expr) {
    const r = await this.send('Runtime.evaluate', {
      expression: expr, awaitPromise: true, returnByValue: true,
    });
    if (r.exceptionDetails) {
      throw new Error('eval: ' + (r.exceptionDetails.exception?.description || r.exceptionDetails.text));
    }
    return r.result.value;
  }

  async waitFor(expr, timeoutMs = 10000) {
    const end = Date.now() + timeoutMs;
    let last;
    while (Date.now() < end) {
      try {
        last = await this.eval(expr);
        if (last) return last;
      } catch (e) {
        last = e.message; // Seite lädt evtl. gerade neu
      }
      await sleep(100);
    }
    throw new Error(`waitFor Timeout (${timeoutMs} ms): ${expr} (zuletzt: ${last})`);
  }

  // Virtueller Authenticator (CDP-Domäne WebAuthn): eingebaut wie Face ID
  // oder Windows Hello (ctap2, internal), auffindbare Passkeys, prüft den
  // Nutzer und bestätigt von selbst – kein Fenster, keine Geste nötig. Gilt
  // nur für diese Seite (Ziel). Liefert die id für
  // removeVirtualAuthenticator; opts ersetzt einzelne Optionen.
  async addVirtualAuthenticator(opts = {}) {
    if (!this.webauthnOn) {
      await this.send('WebAuthn.enable');
      this.webauthnOn = true;
    }
    const r = await this.send('WebAuthn.addVirtualAuthenticator', {
      options: {
        protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true,
        isUserVerified: true, automaticPresenceSimulation: true, ...opts,
      },
    });
    return r.authenticatorId;
  }

  // Entfernt den Authenticator samt seiner Passkeys.
  async removeVirtualAuthenticator(id) {
    await this.send('WebAuthn.removeVirtualAuthenticator', { authenticatorId: id });
  }

  async screenshot(path) {
    const r = await this.send('Page.captureScreenshot', { format: 'png' });
    writeFileSync(path, Buffer.from(r.data, 'base64'));
  }

  async click(selector) {
    const sel = JSON.stringify(selector);
    await this.waitFor(`!!document.querySelector(${sel})`);
    await this.eval(`document.querySelector(${sel}).click()`);
  }

  async login(base, user, pass) {
    await this.goto(`${base}/index.php`);
    await this.waitFor(`!!document.querySelector('#user')`);
    const loaded = this.once('Page.loadEventFired');
    await this.eval(`(() => {
      document.querySelector('#user').value = ${JSON.stringify(user)};
      document.querySelector('#password').value = ${JSON.stringify(pass)};
      document.querySelector('#password').form.submit();
    })()`);
    await loaded;
  }
}

class Browser {
  constructor(proc, port, profile) {
    this.proc = proc;
    this.port = port;
    this.profile = profile;
    this.pages = [];
  }

  async newPage() {
    const res = await fetch(`http://127.0.0.1:${this.port}/json/new?about:blank`, { method: 'PUT' });
    const target = await res.json();
    const ws = new WebSocket(target.webSocketDebuggerUrl);
    await new Promise((resolve, reject) => {
      ws.addEventListener('open', resolve);
      ws.addEventListener('error', () => reject(new Error('WebSocket-Fehler')));
    });
    const page = new Page(ws, target.id, this);
    await page.send('Page.enable');
    await page.send('Runtime.enable');
    this.pages.push(page);
    return page;
  }

  // Beendet Chrome und löscht das Profil - immer, auch unter Windows: Erst
  // geordnet über Browser.close (Chrome beendet dabei seine Kindprozesse -
  // Renderer, GPU -, die sonst Dateien im Profil offen halten), dann auf das
  // Ende des Prozesses warten (notfalls hart beenden) und das Profil mit
  // Wiederholungen löschen (Windows gibt Dateien oft erst kurz danach frei).
  // Liefert true, wenn das Profil fort ist; sonst nennt es den Ordner.
  async close() {
    for (const p of this.pages) {
      try { p.ws.close(); } catch { /* egal */ }
    }
    await endChrome(this.proc, this.port);
    return removeProfile(this.profile);
  }
}

// Wahr, sobald der Prozess beendet ist (oder nach ms: falsch).
function exitedWithin(proc, ms) {
  if (proc.exitCode !== null || proc.signalCode !== null) return Promise.resolve(true);
  return new Promise((resolve) => {
    const timer = setTimeout(() => { proc.off('exit', done); resolve(false); }, ms);
    function done() { clearTimeout(timer); resolve(true); }
    proc.once('exit', done);
  });
}

// Chrome über den Browser-Zugang des DevTools-Protokolls schließen.
async function askChromeToClose(port) {
  const res = await fetch(`http://127.0.0.1:${port}/json/version`, { signal: AbortSignal.timeout(2000) });
  const { webSocketDebuggerUrl } = await res.json();
  const ws = new WebSocket(webSocketDebuggerUrl);
  await new Promise((resolve, reject) => {
    ws.addEventListener('open', resolve);
    ws.addEventListener('error', () => reject(new Error('WebSocket-Fehler')));
    setTimeout(() => reject(new Error('keine Verbindung zum Browser')), 2000).unref();
  });
  // Eine Antwort kommt oft nicht mehr - Chrome schließt die Verbindung beim Beenden.
  ws.send(JSON.stringify({ id: 1, method: 'Browser.close' }));
}

async function endChrome(proc, port) {
  try { await askChromeToClose(port); } catch { /* läuft nicht (mehr) oder antwortet nicht - dann hart */ }
  if (await exitedWithin(proc, 5000)) return;
  proc.kill();
  if (await exitedWithin(proc, 5000)) return;
  proc.kill('SIGKILL');
  await exitedWithin(proc, 5000);
}

async function removeProfile(profile) {
  for (let i = 0; i < 40; i++) {
    try {
      rmSync(profile, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 });
      return true;
    } catch { /* unter Windows noch belegt - gleich noch einmal */ }
    await sleep(250);
  }
  console.error(`Chrome-Profil nicht gelöscht (bitte von Hand entfernen): ${profile}`);
  return false;
}

export async function launch({ port = 9333, headless = true } = {}) {
  const profile = mkdtempSync(join(tmpdir(), 'fw-cdp-'));
  const args = [
    `--remote-debugging-port=${port}`, `--user-data-dir=${profile}`,
    '--no-first-run', '--hide-scrollbars', 'about:blank',
  ];
  if (headless) args.unshift('--headless=new');
  const proc = spawn(CHROME, args, { stdio: 'ignore' });
  const browser = new Browser(proc, port, profile);
  for (let i = 0; i < 100; i++) {
    try {
      const r = await fetch(`http://127.0.0.1:${port}/json/version`);
      if (r.ok) return browser;
    } catch { /* noch nicht bereit */ }
    await sleep(100);
  }
  await endChrome(proc, port);
  await removeProfile(profile);
  throw new Error('Chrome nicht erreichbar');
}

// Kleiner HTTP-Client für die Dashboard-API (ohne Browser): Cookie-Jar von Hand,
// Login per Formular-POST, CSRF-Token aus der Status-Antwort.
export async function apiSession(base, user, pass) {
  let cookie = '';
  let csrf = '';
  const keep = (res) => {
    for (const c of res.headers.getSetCookie?.() ?? []) {
      const pair = c.split(';')[0];
      if (pair.startsWith('boss925_dashboard=')) cookie = pair;
    }
  };
  const api = (action, params = {}) => `${base}/dashboard_api.php?` + new URLSearchParams({ action, ...params });
  const refreshCsrf = async () => {
    const r = await fetch(api('status'), { headers: { cookie } });
    csrf = (await r.json()).csrf || '';
  };

  const login = await fetch(`${base}/index.php`, {
    method: 'POST',
    redirect: 'manual',
    headers: { 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ action: 'login', user, password: pass }),
  });
  keep(login);
  if (!cookie) throw new Error(`Login fehlgeschlagen (HTTP ${login.status})`);
  await refreshCsrf();

  return {
    async get(action, params = {}) {
      const r = await fetch(api(action, params), { headers: { cookie } });
      return { ...(await r.json()), status: r.status };
    },
    async post(fields) {
      const r = await fetch(`${base}/dashboard_api.php`, {
        method: 'POST',
        headers: { cookie, 'x-csrf-token': csrf, 'content-type': 'application/x-www-form-urlencoded' },
        body: new URLSearchParams(fields),
      });
      const body = { ...(await r.json()), status: r.status };
      if (r.status === 403 && body.code === 'csrf') await refreshCsrf();
      return body;
    },
  };
}
