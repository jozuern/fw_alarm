// Gleichlauf: PHP- und Go-Fassung nebeneinander auf DENSELBEN Daten.
//
//   node tests/backend/parity.mjs [--data <Datenordner der PHP-Fassung> --config-json <config.php als JSON>]
//
// Ohne Angabe: die künstliche Fixture tests/backend/fixtures/php-data/. Das
// Skript kopiert Ordner und JSON in einen eigenen Temp-Ordner (0700),
// ersetzt dort JEDEN Bark-Key durch einen erfundenen und beweist, dass keiner
// übrig ist (ohne Schalter zum Abschalten - auch die Fixture geht diesen
// Weg). Erst dann startet es beide Server auf der Kopie (harness.mjs,
// options.seed: PHP liest den Ordner, Go übernimmt ihn mit fw-alarm
// import-php), prüft, dass beide genau an ihre eigene Bark-Attrappe auf
// 127.0.0.1 senden würden, schickt beiden dieselbe Liste von Anfragen
// (ANFRAGEN unten) und vergleicht je Anfrage die Antwort (Status, die
// Kopfzeilen unten, Rumpf) und was der Server dabei an seine Bark-Attrappe
// schickte (Key, Felder; der Zeitstempel im Text maskiert). Jede Abweichung
// steht mit beiden Werten in der Ausgabe; Rückgabe 1, sobald eine nicht in
// ALLOWED steht (dort jede bewusste Abweichung mit ihrem § des Entwurfs
// docs/superpowers/specs/2026-11-17-go-server-neubau-design.md). Am Ende
// prüft es, dass jede Anfrage an beide Attrappen einen erfundenen Key trug.
//
// Go: FW_GO_BIN (sonst baut das Skript bin/fw-alarm wie tools/test-go.sh).
// FW_KEEP=1 lässt den Temp-Ordner liegen (Achtung bei echten Daten: dann
// selbst löschen).
import { execFileSync } from 'node:child_process';
import {
  chmodSync, cpSync, existsSync, lstatSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync,
} from 'node:fs';
import { homedir, tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import {
  ADMIN, MACHINE_TOKEN, READER, REPO, WATCHER_TOKEN, box, parseKv, postForm, rawLogin, request, session, sleep,
  startBackend,
} from './harness.mjs';

const FIXTURE = join(REPO, 'tests', 'backend', 'fixtures', 'php-data');
const BARK_KEY = /^[A-Za-z0-9_-]{5,64}$/;   // wie valid_bark_key()
const MOCK_HOST = /^http:\/\/127\.0\.0\.1:\d{1,5}$/;

// ============================ ANGABEN =======================================
function parseArgs(argv) {
  const out = {};
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === '--data' || arg === '--config-json') {
      if (i + 1 >= argv.length) throw new Error(`${arg} ohne Wert`);
      out[arg === '--data' ? 'data' : 'configJson'] = resolve(argv[++i]);
    } else {
      throw new Error(`unbekannte Angabe ${arg}`);
    }
  }
  if (('data' in out) !== ('configJson' in out)) throw new Error('--data und --config-json nur zusammen');
  return out;
}

// ============================ BARK-KEYS ERSETZEN ============================
// Liest eine Laufzeitdatei von PHP (<name>.php: Guard-Zeile, dann JSON) -
// null, wenn sie fehlt oder kein JSON ist.
function readPhpJson(path) {
  if (!existsSync(path)) return null;
  let text = readFileSync(path, 'utf8');
  if (text.startsWith('<?php')) text = text.slice(text.indexOf('\n') + 1);
  try { return JSON.parse(text); } catch { return null; }
}

// Alle Texte, die als "key": "…" in einem Text stehen (auch in kaputtem
// JSON) - zusätzlich zum geparsten Inhalt, damit eine halb kaputte Liste
// ihre Keys nicht versteckt.
function keyFieldsInText(text) {
  const found = [];
  for (const m of text.matchAll(/"key"\s*:\s*("(?:[^"\\]|\\.)*")/g)) {
    try { found.push(JSON.parse(m[1])); } catch { /* kein gültiger JSON-Text: dann auch kein Key */ }
  }
  return found;
}

// Jeder Bark-Key der Kopie: Empfänger in alarm_keys.json und ihrer .bak, der
// Demo-Empfänger in demo_mode.json und ihrer .bak, bark_keys_alarm und
// bark_key_status der Konfiguration. Getrimmt, ohne leere.
function collectKeys(dataDir, config) {
  const keys = new Set();
  const add = (value) => {
    if (typeof value !== 'string') return;
    const key = value.trim();
    if (key !== '') keys.add(key);
  };
  for (const name of ['alarm_keys.json', 'alarm_keys.json.bak', 'demo_mode.json', 'demo_mode.json.bak']) {
    const path = join(dataDir, `${name}.php`);
    if (!existsSync(path)) continue;
    for (const key of keyFieldsInText(readFileSync(path, 'utf8'))) add(key);
    const doc = readPhpJson(path);
    if (name.startsWith('alarm_keys') && doc && typeof doc === 'object') {
      for (const entry of Object.values(doc.keys ?? {})) if (entry && typeof entry === 'object') add(entry.key);
    }
    if (name.startsWith('demo_mode') && doc && typeof doc === 'object') add(doc.key);
  }
  const list = config.bark_keys_alarm;
  if (Array.isArray(list)) list.forEach(add);
  else if (list && typeof list === 'object') Object.values(list).forEach(add);
  else add(list);
  add(config.bark_key_status);
  return [...keys];
}

// Die Formen, in denen ein Key als Text in einer Datei stehen kann - als
// Bytes gelesen (latin1, siehe scrubCopy): roh in UTF-8, als JSON-Text
// (ohne Anführungszeichen), wie PHP mit \/ und mit \uXXXX für alles außer
// ASCII schreibt. (Ein gültiger Key ist reines ASCII ohne / - dann ist das
// alles dieselbe Form.)
function textForms(key) {
  const bytes = (text) => Buffer.from(text, 'utf8').toString('latin1');
  const json = JSON.stringify(key).slice(1, -1);
  const php = json.replace(/[\u0080-\uffff]/g, (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, '0')}`);
  return [...new Set([bytes(key), bytes(json), bytes(json).replace(/\//g, '\\/'), php, php.replace(/\//g, '\\/')])];
}

// Jede Datei unter dir (Lstat: nur gewöhnliche Dateien, keine Links).
function filesUnder(dir) {
  const out = [];
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    const st = lstatSync(path);
    if (st.isSymbolicLink()) throw new Error(`Verknüpfung in der Kopie: ${path} – nicht unterstützt`);
    if (st.isDirectory()) out.push(...filesUnder(path));
    else if (st.isFile()) out.push(path);
  }
  return out;
}

// Ersetzt in der Kopie (work/data, work/config.json) jeden Bark-Key durch
// einen erfundenen: ein gültiger Key wird ersatzkey0001 …, ein ungültiger
// bleibt ungültig (ersatz.ungueltig0001 …). Erst über die bekannten Stellen
// gesammelt, dann als Text in JEDER Datei der Kopie ersetzt (längste Keys
// zuerst - ein Key, der in einem anderen steckt, zerstört diesen so nicht),
// danach jede Datei nach jedem alten Key durchsucht: Ein Fund bricht ab.
// Liefert { map: alt → neu, invented: Set der neuen Keys }.
function scrubCopy(work) {
  const dataDir = join(work, 'data');
  const configPath = join(work, 'config.json');
  const config = JSON.parse(readFileSync(configPath, 'utf8'));
  if (!config || typeof config !== 'object' || Array.isArray(config)) throw new Error('config.json ist kein JSON-Objekt');
  const old = collectKeys(dataDir, config);
  const map = new Map();
  let valid = 0;
  let invalid = 0;
  for (const key of old) {
    map.set(key, BARK_KEY.test(key)
      ? `ersatzkey${String(++valid).padStart(4, '0')}`
      : `ersatz.ungueltig${String(++invalid).padStart(4, '0')}`);
  }
  const invented = new Set(map.values());
  for (const key of old) {
    for (const other of invented) {
      if (other.includes(key)) throw new Error('ein erfundener Key enthält einen alten – Abbruch (nichts gestartet)');
    }
  }
  const files = [...filesUnder(dataDir), configPath];
  const order = [...map.keys()].sort((a, b) => b.length - a.length);
  for (const path of files) {
    // latin1: jedes Byte bleibt, wie es war; die Keys sind ASCII.
    let text = readFileSync(path, 'latin1');
    const before = text;
    for (const key of order) {
      const fresh = map.get(key);
      for (const form of textForms(key)) text = text.split(form).join(fresh);
    }
    if (text !== before) writeFileSync(path, text, 'latin1');
  }
  // Beweis: Kein alter Key steht mehr irgendwo in der Kopie.
  const left = [];
  for (const path of files) {
    const text = readFileSync(path, 'latin1');
    for (const key of old) {
      if (textForms(key).some((form) => text.includes(form))) left.push(path);
    }
  }
  if (left.length) {
    throw new Error(`Bark-Keys ersetzt: ${old.length}, verblieben: ${left.length} (in ${[...new Set(left)].length} Datei(en)) – Abbruch, kein Server gestartet`);
  }
  // Auch die gesammelten Stellen tragen jetzt nur erfundene Keys.
  const again = collectKeys(dataDir, JSON.parse(readFileSync(configPath, 'utf8')));
  const foreign = again.filter((key) => !invented.has(key));
  if (foreign.length) throw new Error(`nach dem Ersetzen ${foreign.length} Key(s), die nicht erfunden sind – Abbruch, kein Server gestartet`);
  console.log(`Bark-Keys ersetzt: ${old.length}, verblieben: 0`);
  return { map, invented };
}

// ============================ GO BAUEN ======================================
function goBinary() {
  if (process.env.FW_GO_BIN) {
    if (!existsSync(process.env.FW_GO_BIN)) throw new Error(`FW_GO_BIN zeigt ins Leere: ${process.env.FW_GO_BIN}`);
    return process.env.FW_GO_BIN;
  }
  const exe = process.platform === 'win32' ? '.exe' : '';
  const out = join(REPO, 'bin', `fw-alarm${exe}`);
  const sep = process.platform === 'win32' ? ';' : ':';
  const extra = [join(homedir(), 'go', 'bin'), join(homedir(), 'AppData', 'Local', 'Programs', 'go', 'bin')]
    .filter((dir) => existsSync(dir));
  execFileSync('go', ['build', '-mod=vendor', '-trimpath', '-o', out, './cmd/fw-alarm'], {
    cwd: REPO, stdio: 'inherit',
    env: { ...process.env, CGO_ENABLED: '0', PATH: [...extra, process.env.PATH].join(sep) },
  });
  return out;
}

// ============================ NORMALISIEREN =================================
// Kopfzeilen, die zur Antwort gehören (der Rest - Date, Content-Length,
// Server … - ist Sache des Webservers).
const HEADERS = [
  'content-type', 'location', 'set-cookie', 'cache-control', 'content-security-policy', 'x-frame-options',
  'x-content-type-options', 'referrer-policy', 'strict-transport-security', 'allow', 'permissions-policy',
];
// Felder, die von der Uhr oder vom Zufall abhängen: fort.
const DROP_FIELDS = new Set(['server_time', 'csrf', 'seen_age_seconds']);

const maskText = (text) => String(text)
  .replace(/\?v=[^"'&\s>]*/g, '?v=<v>')
  .replace(/(<meta name="csrf" content=")[^"]*/g, '$1<csrf>')
  .replace(/(name="csrf"[^>]*value=")[^"]*/g, '$1<csrf>')
  .replace(/(value=")[0-9a-f]{64}(")/g, '$1<csrf>$2');

function sortKeys(value) {
  if (Array.isArray(value)) return value.map(sortKeys);
  if (value && typeof value === 'object') {
    const out = {};
    for (const key of Object.keys(value).sort()) {
      if (DROP_FIELDS.has(key)) continue;
      out[key] = sortKeys(value[key]);
    }
    return out;
  }
  return value;
}

// Set-Cookie: Name und Eigenschaften, der Wert maskiert (ein leerer bleibt
// leer - Löschen ist etwas anderes als Setzen); Expires/Max-Age gerundet.
function maskCookie(line) {
  const parts = line.split(';').map((p) => p.trim());
  const eq = parts[0].indexOf('=');
  const name = parts[0].slice(0, eq);
  const value = parts[0].slice(eq + 1);
  const attrs = parts.slice(1).map((attr) => {
    const [k, ...v] = attr.split('=');
    const lower = k.toLowerCase();
    if (lower === 'expires') return `${lower}=<zeit${Date.parse(v.join('=')) < Date.now() ? ':vergangen' : ':künftig'}>`;
    if (lower === 'max-age') return `${lower}=${Number(v.join('=')) <= 0 ? v.join('=') : '<s>'}`;
    return v.length ? `${lower}=${v.join('=')}` : lower;
  }).sort();
  return [`${name}=${value === '' || value === 'deleted' ? value : '<wert>'}`, ...attrs].join('; ');
}

// Eine Antwort als vergleichbares Objekt.
function normAnswer(res) {
  const headers = {};
  for (const name of HEADERS) {
    if (name === 'set-cookie') {
      const cookies = res.headers.getSetCookie?.() ?? [];
      if (cookies.length) headers[name] = cookies.map(maskCookie).sort();
    } else if (res.headers.has(name)) {
      headers[name] = maskText(res.headers.get(name));
    }
  }
  const type = res.headers.get('content-type') ?? '';
  let body;
  if (type.includes('json')) {
    try { body = sortKeys(JSON.parse(res.text)); } catch { body = { roh: maskText(res.text) }; }
  } else if (type.startsWith('text/plain') && /^[a-z_0-9]+=/m.test(res.text)) {
    body = { zeilen: maskText(res.text).split('\n') };
  } else if (type.startsWith('text/') || type.includes('javascript') || type === '') {
    body = { zeilen: maskText(res.text).split('\n') };
  } else {
    body = { bytes: res.text.length, anfang: res.text.slice(0, 64) };
  }
  return { status: res.status, headers, body };
}

// Bark-Anfragen eines Schritts: Key und Felder, Zeitstempel maskiert,
// sortiert (parallel gesendet - die Reihenfolge ist Zufall).
const STAMP = /\[\d{2}\.\d{2}\.\d{4} \d{2}:\d{2}\] /g;
const CLOCK = /\b\d{2}:\d{2}(:\d{2})?\b/g;
function normBark(requests) {
  return requests.map((r) => {
    const fields = {};
    for (const key of Object.keys(r.fields).sort()) {
      fields[key] = String(r.fields[key]).replace(STAMP, '[<stempel>] ');
    }
    return { key: r.key, fields };
  }).sort((a, b) => JSON.stringify(a).localeCompare(JSON.stringify(b)));
}

// ============================ VERGLEICHEN ===================================
const RUN_START = Math.floor(Date.now() / 1000);
// Zwei Zeitpunkte von "jetzt" (seit dem Start des Laufs) gelten als gleich,
// wenn sie höchstens 3 s auseinander liegen: Jede Anfrage geht erst an PHP,
// dann an Go. Ebenso ein Alter in Sekunden (Name endet auf age_s, _age,
// age_seconds) bis 3 s Unterschied.
function closeTimes(path, a, b) {
  const na = typeof a === 'string' && /^-?\d+$/.test(a) ? Number(a) : a;
  const nb = typeof b === 'string' && /^-?\d+$/.test(b) ? Number(b) : b;
  if (typeof na !== 'number' || typeof nb !== 'number') return false;
  if (Math.abs(na - nb) > 3) return false;
  const now = Math.floor(Date.now() / 1000);
  if (na >= RUN_START - 5 && na <= now + 5 && nb >= RUN_START - 5 && nb <= now + 5) return true;
  // Ein Zeitpunkt „vor s“ (state-Helfer wie ageWatcher) liegt vor dem Lauf,
  // ist aber ebenso je Server einen Augenblick anders gesetzt.
  const name = String(path.at(-1));
  if (na > 1e9 && nb > 1e9 && /(^at|_at|_since|_from)$/.test(name)) return true;
  return /age(_s|_seconds)?$|_ago$|_s$/.test(name);
}

// Zeilen wie name=wert: dasselbe für Zeitangaben in Text-Zeilen.
function closeLines(path, a, b) {
  if (typeof a !== 'string' || typeof b !== 'string') return false;
  const ma = /^([a-z_0-9]+)=(-?\d+)$/.exec(a);
  const mb = /^([a-z_0-9]+)=(-?\d+)$/.exec(b);
  if (ma && mb && ma[1] === mb[1]) return closeTimes([...path, ma[1]], ma[2], mb[2]);
  // HH:MM:SS bzw. Unix-Zeit in einer Text-Zeile (z.B. "Stand 10:05:03").
  const sa = a.replace(CLOCK, '<uhr>').replace(/\b1\d{9}\b/g, '<unix>');
  const sb = b.replace(CLOCK, '<uhr>').replace(/\b1\d{9}\b/g, '<unix>');
  return sa === sb && a.length === b.length;
}

// Ein Text mit Unix-Zeiten von „jetzt“ darin (z.B. die Umleitung des
// Kurzbefehl-Links mute.php?done=off&at=…): gleich, wenn er ohne die Zahlen
// gleich ist und jede Zahl seit dem Start des Laufs liegt und höchstens 3 s
// von ihrem Gegenstück abweicht.
function closeStrings(a, b) {
  if (typeof a !== 'string' || typeof b !== 'string') return false;
  const unix = /\b1\d{9}\b/g;
  if (a.replace(unix, '<unix>') !== b.replace(unix, '<unix>')) return false;
  const na = a.match(unix) ?? [];
  const nb = b.match(unix) ?? [];
  const now = Math.floor(Date.now() / 1000);
  return na.length > 0 && na.every((x, i) => {
    const p = Number(x);
    const q = Number(nb[i]);
    return Math.abs(p - q) <= 3 && p >= RUN_START - 5 && p <= now + 5;
  });
}

function diff(path, a, b, out) {
  if (a === b) return;
  if (closeStrings(a, b)) return;
  // Text-Zeilen (Klartext-Antworten, Ausgabe des Wächters) mit Uhrzeit: nur
  // dort - die Texte an Bark vergleichen sich wörtlich (nur der Stempel ist
  // maskiert).
  const inLines = path.includes('zeilen') || path.includes('ausgabe');
  if (closeTimes(path, a, b) || (inLines && closeLines(path, a, b))) return;
  const kindOf = (v) => (Array.isArray(v) ? 'list' : v === null ? 'null' : typeof v);
  if (kindOf(a) !== kindOf(b) || (typeof a !== 'object')) {
    out.push({ path: path.join('.'), php: a, go: b });
    return;
  }
  if (Array.isArray(a)) {
    const n = Math.max(a.length, b.length);
    for (let i = 0; i < n; i++) {
      if (i >= a.length) out.push({ path: [...path, i].join('.'), php: undefined, go: b[i] });
      else if (i >= b.length) out.push({ path: [...path, i].join('.'), php: a[i], go: undefined });
      else diff([...path, i], a[i], b[i], out);
    }
    return;
  }
  for (const key of new Set([...Object.keys(a), ...Object.keys(b)])) {
    if (!(key in a)) out.push({ path: [...path, key].join('.'), php: undefined, go: b[key] });
    else if (!(key in b)) out.push({ path: [...path, key].join('.'), php: a[key], go: undefined });
    else diff([...path, key], a[key], b[key], out);
  }
}

// ============================ BEWUSSTE ABWEICHUNGEN =========================
// Jede Zeile: was abweicht, warum (mit § des Entwurfs) und eine Prüfung, die
// GENAU diese Abweichung annimmt. adjust (optional) gleicht vor dem
// Vergleich an (z.B. die Listen-Version der Übernahme); match nimmt eine
// einzelne verbliebene Abweichung an. shared.plan: was das Skript aus der
// Kopie weiß (Versionen, Einträge ohne Token …).
const clone = (v) => (v === undefined ? v : JSON.parse(JSON.stringify(v)));
// Ruft fn(php, go) auf je einer Kopie auf; liefert die Kopien nur, wenn fn
// etwas angeglichen hat (true), sonst null - so zählt ALLOWED nur, was
// wirklich gebraucht wurde.
const adjustBoth = (a, g, fn) => {
  const ca = clone(a);
  const cg = clone(g);
  return fn(ca, cg) ? [ca, cg] : null;
};
// Statische Dateien und Pfade, die es nicht gibt: Im Betrieb beantwortet sie
// Nginx (nie PHP), im Prüfstand der eingebaute Webserver php -S.
const BENCH_PATHS = new Set(['/manifest.json', '/assets/app.css', '/assets/app/logic.js', '/gibtsnicht.php', '/assets/gibtsnicht.js']);
const VERSION_FIELDS = new Set(['version', 'keys_version', 'nas_keys_version']);

const ALLOWED = [
  {
    id: 'listen-version-nach-uebernahme',
    spec: '§9 „Die Listen-Version steigt um eins über alles, was es je gab“',
    // Go beginnt bei M + 1 (M = das Größte aus Liste, Hochwassermarke und
    // der Version im letzten Status der Box), PHP bei der Version der Liste
    // L. Bis PHP selbst erhöht, steht also PHP L gegen Go M + 1; ab dem
    // ersten Erhöhen (PHP: M + 1, danach je eins) liegt Go genau eins
    // darüber - in JSON-Feldern und in Klartext-Zeilen version=/keys_version=.
    adjust(step, a, g, shared) {
      const { list, max } = shared.plan.versions;
      return adjustBoth(a, g, (ca, cg) => {
        let changed = false;
        const same = (pv, gv) => {
          const p = Number(pv);
          const q = Number(gv);
          if (!Number.isSafeInteger(p) || !Number.isSafeInteger(q)) return false;
          return (p === list && q === max + 1) || (p > max && q === p + 1);
        };
        const walk = (x, y) => {
          if (!x || !y || typeof x !== 'object' || typeof y !== 'object') return;
          for (const key of Object.keys(x)) {
            if (!(key in y)) continue;
            if (VERSION_FIELDS.has(key) && x[key] !== y[key] && same(x[key], y[key])) {
              y[key] = x[key];
              changed = true;
            } else if (key === 'zeilen' && Array.isArray(x[key]) && Array.isArray(y[key])) {
              x[key].forEach((line, i) => {
                const m = /^(version|keys_version)=(\d+)$/.exec(line);
                const n = /^(version|keys_version)=(\d+)$/.exec(y[key][i] ?? '');
                if (m && n && m[1] === n[1] && m[2] !== n[2] && same(m[2], n[2])) {
                  y[key][i] = line;
                  changed = true;
                }
              });
            } else {
              walk(x[key], y[key]);
            }
          }
        };
        walk(ca.antwort, cg.antwort);
        return changed;
      });
    },
  },
  {
    id: 'neues-stumm-token',
    spec: '§9 (Kurzbefehl-Token übernommen; wer keins hatte, bekommt ein neues - PHP vergibt es ebenso zufällig, ensure_mute_tokens())',
    adjust(step, a, g, shared) {
      if (!shared.plan.noTokenIds.size) return null;
      return adjustBoth(a, g, (ca, cg) => {
        let changed = false;
        const pk = ca.antwort?.body?.keys;
        const gk = cg.antwort?.body?.keys;
        if (!Array.isArray(pk) || !Array.isArray(gk)) return false;
        pk.forEach((entry, i) => {
          const other = gk[i];
          if (!entry || !other || entry.id !== other.id || !shared.plan.noTokenIds.has(entry.id)) return;
          if (typeof entry.mute_token === 'string' && typeof other.mute_token === 'string'
            && /^[A-Za-z0-9_-]{8,32}$/.test(entry.mute_token) && /^[A-Za-z0-9_-]{8,32}$/.test(other.mute_token)
            && entry.mute_token !== other.mute_token) {
            entry.mute_token = other.mute_token = '<neu vergeben>';
            changed = true;
          }
        });
        return changed;
      });
    },
  },
  {
    id: 'key-ohne-leerraum',
    spec: '§9 (Übernahme passt an: Leerraum um den Bark-Key entfernt - PHP alarmierte ihn ohne)',
    match(step, d) {
      return /(^|\.)key_masked$/.test(d.path) && typeof d.php === 'string' && typeof d.go === 'string'
        && d.php !== d.php.trimStart() && d.go.endsWith('...') && d.go.startsWith(d.php.trim().slice(0, 3));
    },
  },
  {
    id: 'cache-control-ohne-php-sitzung',
    spec: '§6.4 („Cache-Control: no-store“) und §7 (PHP-Sitzungen entfallen - ihr session_cache_limiter schrieb mehr)',
    match(step, d) {
      return d.path === 'antwort.headers.cache-control' && d.php === 'no-store, no-cache, must-revalidate' && d.go === 'no-store';
    },
  },
  {
    id: 'geraete-cookie',
    spec: '§6.8 (Geräte-Ausweis boss925_device bei der Anmeldung; PHP setzte das Sitzungs-Cookie doppelt, der Browser nimmt das letzte)',
    adjust(step, a, g) {
      return adjustBoth(a, g, (ca, cg) => {
        const pc = ca.antwort?.headers?.['set-cookie'];
        const gc = cg.antwort?.headers?.['set-cookie'];
        if (!Array.isArray(pc) || !Array.isArray(gc) || !gc.some((c) => c.startsWith('boss925_device='))) return false;
        ca.antwort.headers['set-cookie'] = [...new Set(pc)];
        cg.antwort.headers['set-cookie'] = gc.filter((c) => !c.startsWith('boss925_device='));
        return true;
      });
    },
  },
  {
    id: 'hinweis-nas-web',
    spec: '§7 (Hinweis der Meldungsart nas_web nennt, was wirklich ausfällt)',
    match(step, d) {
      return /^antwort\.body\.types\.\d+\.hint$/.test(d.path)
        && d.php === 'Wenn das Dashboard nicht mehr in seinen Datenordner schreiben kann (Login und Status der Box scheitern dann).'
        && d.go === 'Wenn das Dashboard nicht mehr in seinen Datenordner schreiben kann (Änderungen werden dann nicht gespeichert, Befehle an die Box nicht ausgeliefert).';
    },
  },
  {
    id: 'health-php-entfaellt',
    spec: '§4.1 und §7 (api/health.php entfällt, Selbsttest im Prüf-Lauf; §6.6)',
    match(step) {
      return / \/api\/health\.php$/.test(step.name);
    },
  },
  {
    id: 'webserver-des-pruefstands',
    spec: '§4.1/§6.4 (statische Dateien und unbekannte Pfade beantwortet im Betrieb Nginx, im Prüfstand php -S; Go: eingebettete Dateien, 405 mit Allow: GET, HEAD wie Nginx, leeres 404)',
    match(step, d) {
      const m = /^(GET|POST|HEAD|PUT|DELETE) (\S+)$/.exec(step.name);
      if (!m || !BENCH_PATHS.has(m[2])) return false;
      // Bei GET/HEAD einer vorhandenen Datei müssen Status und Inhalt gleich sein.
      const exists = !m[2].includes('gibtsnicht');
      if (exists && (m[1] === 'GET' || m[1] === 'HEAD')) {
        return d.path === 'antwort.headers.x-content-type-options'
          || (d.path === 'antwort.headers.content-type' && String(d.php).split(';')[0] === String(d.go).split(';')[0]);
      }
      // Ein unbekannter Pfad bleibt bei GET/POST/HEAD 404.
      if (!exists && ['GET', 'POST', 'HEAD'].includes(m[1]) && d.path === 'antwort.status') return false;
      return true;
    },
  },
  {
    id: 'name-der-konfiguration',
    spec: '§4.7 und §7 (Texte, die config.php oder Nginx/PHP-FPM nennen, sagen config.toml bzw. systemctl status fw-alarm)',
    match(step, d) {
      if (typeof d.php !== 'string' || typeof d.go !== 'string') return false;
      const back = d.go.replaceAll('config.toml', 'config.php')
        .replaceAll('systemctl status fw-alarm', 'systemctl status nginx php8.3-fpm');
      return back !== d.go && back === d.php;
    },
  },
  {
    id: 'merker-beginn-null',
    spec: '§7 (Merker des Wächters liegen typisiert im Speicher, 0 = nicht gesetzt; §9 übernimmt sie so) - PHP rechnet „wieder da“ bei einem auf 0 stehenden Beginn (offline_since/web_fail_since) ab 1970, Go wie bei einem fehlenden ab jetzt (1 min)',
    // Nur der widersprüchliche Zustand „gemeldet, aber ohne Beginn“ (PHP
    // selbst schreibt ihn nie, die Fixture hat ihn absichtlich): PHP liefert
    // die Minuten seit 1970.
    match(step, d) {
      const nowMins = Math.floor(Date.now() / 60000);
      return /(^|\.)minutes$/.test(d.path) && d.go === 1 && typeof d.php === 'number' && Math.abs(d.php - nowMins) <= 2;
    },
  },
  {
    id: 'verlauf-unbekannte-ereignisse',
    spec: '§7 (log_view: Einträge, deren Ereignis nicht in der Tabelle steht, fallen VOR dem Abzählen weg - Go liefert bei all/system mehr; Task 14 TestHiddenBeforeCounting)',
    // PHPs Einträge sind der Anfang von Gos, PHP lieferte weniger als
    // verlangt (die unbekannten zählten mit und fielen danach weg).
    adjust(step, a, g) {
      if (!step.logView || !['all', 'system'].includes(step.logView.filter)) return null;
      const pe = a.antwort?.body?.entries;
      const ge = g.antwort?.body?.entries;
      if (!Array.isArray(pe) || !Array.isArray(ge) || ge.length <= pe.length || pe.length >= step.logView.limit) return null;
      if (JSON.stringify(ge.slice(0, pe.length)) !== JSON.stringify(pe)) return null;
      return adjustBoth(a, g, (ca, cg) => {
        cg.antwort.body.entries = cg.antwort.body.entries.slice(0, pe.length);
        if ('more' in ca.antwort.body && 'more' in cg.antwort.body) cg.antwort.body.more = ca.antwort.body.more;
        return true;
      });
    },
  },
];

function allowedFor(step, d, ctx) {
  return ALLOWED.find((a) => a.match && a.match(step, d, ctx));
}

// ============================ ANFRAGEN ======================================
// Je Schritt: name, run(b, c) → Antwort (request()/postForm()) oder ein
// eigenes Objekt { status, headers, text } bzw. { value } (dann nur der Wert
// verglichen). c ist der Kontext DIESES Servers (Sitzungen, Tokens …).
const ADDRESSES = [
  '/', '/index.php', '/dashboard_api.php', '/api/status.php', '/api/poll.php', '/api/ack.php', '/api/keys.php',
  '/api/mute.php', '/api/alive.php', '/manifest.json', '/assets/app.css', '/assets/app/logic.js', '/classic.php',
  '/api/health.php', '/gibtsnicht.php', '/assets/gibtsnicht.js',
];
const METHODS = ['GET', 'POST', 'HEAD', 'PUT', 'DELETE'];
const FILTERS = ['all', 'alarm', 'keys', 'system', 'alarm_core'];
const LIMITS = [1, 25, 100];

const value = (v) => ({ value: v });

function steps(plan) {
  const list = [];
  // Die Box der Daten (box_device_id, sonst die Kennung im letzten Status) -
  // mit einer fremden Kennung zählte ein Push nicht (box_device_id).
  const theBox = (b) => box(b, { device_id: plan.deviceId });
  const add = (name, run, opts = {}) => list.push({ name, run, ...opts });

  // ---- Jede Adresse, jede Methode, ohne Anmeldung ----
  for (const path of ADDRESSES) {
    for (const method of METHODS) {
      add(`${method} ${path}`, (b) => request(`${b.base}${path}`, method === 'POST'
        ? { method, headers: { 'content-type': 'application/x-www-form-urlencoded' }, body: '' }
        : { method }));
    }
  }

  // ---- Anmeldung ----
  add('Anmeldung Admin (roh)', (b) => rawLogin(b, ADMIN.user, ADMIN.password));
  add('Anmeldung Leser (roh)', (b) => rawLogin(b, READER.user, READER.password));
  add('Anmeldung falsches Passwort', (b) => rawLogin(b, ADMIN.user, 'falsch'));
  add('Sitzungen öffnen', async (b, c) => {
    c.admin = await session(b, ADMIN);
    c.reader = await session(b, READER);
    return value('ok');
  });
  add('App-Hülle angemeldet', (b, c) => request(`${b.base}/index.php`, { headers: { cookie: c.admin.cookie } }));
  // Die Seiten und die API angemeldet mit jeder Methode (ohne CSRF).
  for (const path of ['/', '/index.php', '/dashboard_api.php?action=status', '/classic.php']) {
    for (const method of METHODS) {
      add(`angemeldet ${method} ${path}`, (b, c) => request(`${b.base}${path}`, method === 'POST'
        ? { method, headers: { cookie: c.admin.cookie, 'content-type': 'application/x-www-form-urlencoded' }, body: '' }
        : { method, headers: { cookie: c.admin.cookie } }));
    }
  }

  // ---- Lesen über die Dashboard-API, beide Rollen ----
  const reads = (who) => {
    add(`${who}: status`, (b, c) => request(`${b.base}/dashboard_api.php?action=status`, { headers: { cookie: c[who].cookie } }));
    add(`${who}: keys_list`, (b, c) => request(`${b.base}/dashboard_api.php?action=keys_list`, { headers: { cookie: c[who].cookie } }));
    for (const filter of FILTERS) {
      for (const limit of LIMITS) {
        add(`${who}: log_view ${filter} ${limit}`, (b, c) => request(
          `${b.base}/dashboard_api.php?action=log_view&filter=${filter}&limit=${limit}`, { headers: { cookie: c[who].cookie } },
        ), { logView: { filter, limit } });
      }
    }
    add(`${who}: notify_list`, (b, c) => request(`${b.base}/dashboard_api.php?action=notify_list`, { headers: { cookie: c[who].cookie } }));
    add(`${who}: settings_list`, (b, c) => request(`${b.base}/dashboard_api.php?action=settings_list`, { headers: { cookie: c[who].cookie } }));
  };
  add('Tokens merken', async (b, c) => {
    const list = await c.admin.keys();
    c.recipients = list.keys;
    return value(list.keys.map((k) => k.id));
  });
  reads('admin');
  reads('reader');

  // ---- Die Box ----
  add('Box: poll', (b) => theBox(b).poll({ nonce: 'p1', last_command_id: 6 }));
  add('Box: keys', (b) => theBox(b).keys({ nonce: 'k1' }));
  add('Box: ack des laufenden Befehls', (b) => theBox(b).ack({ id: plan.commandId, result: 'executed', message: 'ok' }));
  add('Box: ack noch einmal', (b) => theBox(b).ack({ id: plan.commandId, result: 'executed', message: 'ok' }));
  add('Box: status alte Firmware', (b) => theBox(b).oldStatus({ uptime_s: '100' }));
  add('Box: status neue Firmware', (b) => theBox(b).status({ uptime_s: '160' }));
  add('Box: status über die Brücke', (b) => theBox(b).status({ uptime_s: '220' }, { 'x-fw-bridge': '1' }));
  add('Box: status mit seltsamen Feldnamen', (b) => request(`${b.base}/api/status.php`, {
    method: 'POST',
    headers: { 'content-type': 'application/x-www-form-urlencoded' },
    body: `token=${MACHINE_TOKEN}&device_id=${encodeURIComponent(plan.deviceId)}&uptime_s=280&a[]=1&a[b]=2&x.y=3&x+y=4&z%20w=5&relay=open`,
  }));
  add('Admin: status nach seltsamen Feldern', (b, c) => request(`${b.base}/dashboard_api.php?action=status`, { headers: { cookie: c.admin.cookie } }));
  add('Box: falsches Token', (b) => box(b, { device_id: plan.deviceId, token: 'falsch' }).poll());
  add('Box: poll ohne Neues', (b) => theBox(b).poll({ nonce: 'p2', last_command_id: plan.commandId }));

  // ---- Außen-Wächter ----
  add('alive', (b) => postForm(`${b.base}/api/alive.php`, { token: WATCHER_TOKEN, nonce: 'a1', bark_failed_at: 0 }));
  add('alive falsches Token', (b) => postForm(`${b.base}/api/alive.php`, { token: 'falsch', nonce: 'a2' }));

  // ---- Kurzbefehl-Link ----
  const link = (c, idx, state) => `/api/mute.php?t=${encodeURIComponent(c.recipients[idx].mute_token)}&state=${state}`;
  add('Link: Text (stumm)', (b, c) => request(`${b.base}${link(c, 0, 'on')}`, { headers: { accept: '*/*', 'user-agent': 'Kurzbefehle/1' } }));
  add('Link: Browser (laut)', (b, c) => request(`${b.base}${link(c, 0, 'off')}`, {
    headers: { accept: 'text/html', 'sec-fetch-dest': 'document', 'user-agent': 'Mozilla/5.0' },
  }));
  add('Link: Seite nach dem Umschalten', (b) => request(`${b.base}/api/mute.php?done=off`, {
    headers: { accept: 'text/html', 'sec-fetch-dest': 'document' },
  }));
  add('Link: Vorschau', (b, c) => request(`${b.base}${link(c, 0, 'on')}`, { headers: { 'user-agent': 'WhatsApp/2.23', accept: '*/*' } }));
  add('Link: HEAD schaltet nichts', (b, c) => request(`${b.base}${link(c, 0, 'on')}`, { method: 'HEAD', headers: { accept: '*/*' } }));
  add('Link: Alt-Form key= (stumm)', (b) => request(`${b.base}/api/mute.php?key=${encodeURIComponent(plan.testKey)}&state=on`, { headers: { accept: '*/*' } }));
  add('Link: Alt-Form key= (laut)', (b) => request(`${b.base}/api/mute.php?key=${encodeURIComponent(plan.testKey)}&state=off`, { headers: { accept: '*/*' } }));
  add('Link: unbekanntes Token', (b) => request(`${b.base}/api/mute.php?t=gibtsnichtxx&state=on`, { headers: { accept: '*/*' } }));
  add('Link: unbekanntes Token im Browser', (b) => request(`${b.base}/api/mute.php?t=gibtsnichtxx&state=on`, {
    headers: { accept: 'text/html', 'sec-fetch-dest': 'document' },
  }));
  add('Admin: keys_list nach den Links', (b, c) => request(`${b.base}/dashboard_api.php?action=keys_list`, { headers: { cookie: c.admin.cookie } }));

  // ---- Wächter in vier Lagen ----
  add('Wächter 1: wie übernommen (nach den Pushs oben)', (b) => b.runWatchdog().then((out) => ({ checker: out })));
  add('Lage 2: Box seit 20 min still', async (b) => { await b.state.ageBoxStatus(1200); return value('ok'); });
  add('Wächter 2: Box offline', (b) => b.runWatchdog().then((out) => ({ checker: out })));
  add('Lage 3: Box wieder da', (b) => theBox(b).status({ uptime_s: '400' }));
  add('Wächter 3: Box wieder da', (b) => b.runWatchdog().then((out) => ({ checker: out })));
  add('Lage 4: Außen-Wächter still, Stumme lange stumm', async (b) => {
    await b.state.ageWatcher(3600);
    await b.state.setMarks({ mute_reminded_at: null, permanent_mute_reminded_at: null, demo_reminded_at: null });
    return value('ok');
  });
  add('Wächter 4: Außen-Wächter still, Erinnerungen', (b) => b.runWatchdog().then((out) => ({ checker: out })));
  add('Admin: log_view nach dem Wächter', (b, c) => request(`${b.base}/dashboard_api.php?action=log_view&filter=all&limit=25`, { headers: { cookie: c.admin.cookie } }), { logView: { filter: 'all', limit: 25 } });

  // ---- Alarm, Entwarnung, Test, Nachsendung ----
  const post = (who, fields) => (b, c) => postForm(`${b.base}/dashboard_api.php`, fields, { cookie: c[who].cookie, 'x-csrf-token': c[who].csrf });
  add('CSRF holen', async (b, c) => {
    for (const who of ['admin', 'reader']) {
      const res = await request(`${b.base}/dashboard_api.php?action=status`, { headers: { cookie: c[who].cookie } });
      c[who].csrf = JSON.parse(res.text).csrf;
    }
    return value('ok');
  });
  add('Leser: alarm (verboten)', post('reader', { action: 'alarm', expect_demo: '0' }));
  add('Admin: alarm LIVE, einer scheitert', async (b, c) => {
    const res = await post('admin', { action: 'alarm', expect_demo: '0' })(b, c);
    c.firstAlarm = JSON.parse(res.text);
    return res;
  });
  add('Admin: Nachsendung (only_ids)', (b, c) => post('admin', {
    action: 'alarm', expect_demo: '0', only_ids: String(plan.failingId), orig_at: String(c.firstAlarm.started_at),
  })(b, c));
  add('Admin: false_alarm LIVE, einer scheitert', post('admin', { action: 'false_alarm', expect_demo: '0' }));
  add('Admin: keys_test', post('admin', { action: 'keys_test', id: String(plan.testId) }));
  add('Admin: falscher Modus (expect_demo)', post('admin', { action: 'alarm', expect_demo: String(plan.failingId) }));
  add('Admin: demo_set an', post('admin', { action: 'demo_set', enabled: '1', id: String(plan.failingId) }));
  add('Admin: status im Demo-Modus', (b, c) => request(`${b.base}/dashboard_api.php?action=status`, { headers: { cookie: c.admin.cookie } }));
  add('Box: poll im Demo-Modus', (b) => theBox(b).poll({ nonce: 'p3', last_command_id: plan.commandId }));
  add('Box: keys im Demo-Modus', (b) => theBox(b).keys({ nonce: 'k3' }));
  add('Admin: alarm DEMO, der eine scheitert', post('admin', { action: 'alarm', expect_demo: String(plan.failingId) }));
  add('Admin: false_alarm DEMO', post('admin', { action: 'false_alarm', expect_demo: String(plan.failingId) }));
  add('Admin: demo_set aus', post('admin', { action: 'demo_set', enabled: '0' }));
  add('Admin: log_view alarm danach', (b, c) => request(`${b.base}/dashboard_api.php?action=log_view&filter=alarm&limit=100`, { headers: { cookie: c.admin.cookie } }), { logView: { filter: 'alarm', limit: 100 } });
  add('Admin: log_view all danach', (b, c) => request(`${b.base}/dashboard_api.php?action=log_view&filter=all&limit=100`, { headers: { cookie: c.admin.cookie } }), { logView: { filter: 'all', limit: 100 } });
  add('Admin: status zum Schluss', (b, c) => request(`${b.base}/dashboard_api.php?action=status`, { headers: { cookie: c.admin.cookie } }));
  add('Admin: keys_list zum Schluss', (b, c) => request(`${b.base}/dashboard_api.php?action=keys_list`, { headers: { cookie: c.admin.cookie } }));
  return list;
}

// ============================ LAUF ==========================================
// Wartet, bis eine Bark-Attrappe 300 ms lang nichts Neues bekam (höchstens 10 s).
async function quiet(bark) {
  const end = Date.now() + 10000;
  let count = bark.requests.length;
  let since = Date.now();
  while (Date.now() < end) {
    await sleep(50);
    if (bark.requests.length !== count) {
      count = bark.requests.length;
      since = Date.now();
    } else if (Date.now() - since >= 300) {
      return;
    }
  }
}

function asComparable(result) {
  if (result && 'value' in result && Object.keys(result).length === 1) return { wert: sortKeys(result.value) };
  if (result && 'checker' in result) return { ausgabe: String(result.checker).split('\n').map((l) => l.trimEnd()) };
  return normAnswer(result);
}

function show(v) {
  if (v === undefined) return '(fehlt)';
  const text = typeof v === 'string' ? JSON.stringify(v) : JSON.stringify(v);
  return text.length > 400 ? `${text.slice(0, 400)}…` : text;
}

async function main() {
  const args = parseArgs(process.argv.slice(2));
  const source = args.data ? { data: args.data, configJson: args.configJson } : { data: join(FIXTURE, 'data'), configJson: join(FIXTURE, 'config.json') };
  if (!existsSync(source.data) || !statSync(source.data).isDirectory()) throw new Error(`--data ist kein Ordner: ${source.data}`);
  if (!existsSync(source.configJson) || !statSync(source.configJson).isFile()) throw new Error(`--config-json ist keine Datei: ${source.configJson}`);

  const work = mkdtempSync(join(tmpdir(), 'fw-parity-'));
  chmodSync(work, 0o700);
  const backends = [];
  let failures = 0;
  // Strg+C oder SIGTERM mitten im Lauf: Die Kopien der Daten (auch die in
  // den Ordnern der beiden Server) dürfen nicht liegen bleiben - die Server
  // selbst beendet harness.mjs beim Ende des Prozesses.
  const interrupted = (sig) => {
    const left = [];
    for (const dir of [work, ...backends.map((b) => b.root)]) {
      try { rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 }); } catch { left.push(dir); }
    }
    console.error(`Gleichlauf abgebrochen (${sig}).${left.length ? ` Bitte selbst löschen: ${left.join(', ')}` : ' Kopien gelöscht.'}`);
    process.exit(130);
  };
  if (!process.env.FW_KEEP) {
    process.once('SIGINT', interrupted);
    process.once('SIGTERM', interrupted);
  }
  try {
    cpSync(source.data, join(work, 'data'), { recursive: true });
    cpSync(source.configJson, join(work, 'config.json'));
    const { invented } = scrubCopy(work);
    const seed = { data: join(work, 'data'), configJson: join(work, 'config.json') };

    // Plan aus der (ersetzten) Kopie: der laufende Befehl, wer scheitert.
    const list = readPhpJson(join(seed.data, 'alarm_keys.json.php')) ?? readPhpJson(join(seed.data, 'alarm_keys.json.bak.php'));
    const entries = Object.values(list?.keys ?? {}).filter((e) => e && typeof e === 'object' && BARK_KEY.test(String(e.key ?? '').trim()));
    if (entries.length < 2) throw new Error('mindestens zwei gültige Empfänger nötig (einer scheitert, einer nicht)');
    const failing = entries[1];
    const plan = {
      failingId: Number(failing.id),
      failingKey: String(failing.key).trim(),
      testId: Number(entries[0].id),
      testKey: String(entries[0].key).trim(),
      deviceId: (() => {
        const configured = JSON.parse(readFileSync(seed.configJson, 'utf8')).box_device_id;
        if (typeof configured === 'string' && configured.trim() !== '') return configured.trim();
        const seen = readPhpJson(join(seed.data, 'latest_status.json.php'))?.device_id;
        return typeof seen === 'string' && seen !== '' ? seen : 'fw-box-1';
      })(),
      commandId: Number(readPhpJson(join(seed.data, 'command_state.json.php'))?.current?.id ?? 1),
      // Listen-Version der Liste und das Größte aus Liste, Hochwassermarke
      // und letztem Status der Box (§9).
      versions: (() => {
        const num = (v) => (Number.isSafeInteger(Number(v)) ? Number(v) : 0);
        const listVersion = num(list?.version);
        const high = num(readPhpJson(join(seed.data, 'alarm_keys_version.json.php'))?.high_water);
        const boxVersion = num(readPhpJson(join(seed.data, 'latest_status.json.php'))?.keys_version);
        return { list: listVersion, max: Math.max(listVersion, high, boxVersion, 0) };
      })(),
      // Wer kein gültiges Kurzbefehl-Token hatte (bekommt beim ersten Lesen ein neues).
      noTokenIds: new Set(entries.filter((e) => typeof e.mute_token !== 'string' || !/^[A-Za-z0-9_-]{8,32}$/.test(e.mute_token)).map((e) => Number(e.id))),
    };

    if (!process.env.FW_GO_BIN) process.env.FW_GO_BIN = goBinary();
    const php = await startBackend({ kind: 'php', seed });
    backends.push(php);
    const go = await startBackend({ kind: 'go', seed });
    backends.push(go);
    for (const b of backends) {
      // Doppelt hält besser: Ohne genau die eigene Attrappe keine Anfrage.
      if (b.barkHost !== b.bark.base || !MOCK_HOST.test(b.barkHost)) {
        throw new Error(`${b.kind}: bark_host ${JSON.stringify(b.barkHost)} ist nicht die eigene Attrappe – Abbruch`);
      }
      console.log(`${b.kind}: sendet an ${b.barkHost} (eigene Attrappe); ersetzt: ${b.seedReplaced.join(', ')}`);
      b.bark.respond = (req) => (req.key === plan.failingKey ? { status: 500 } : null);
    }
    // Die Zusammenfassung der Übernahme (ohne Keys und Tokens - was sie
    // anpassen musste, steht unter „Angepasst“).
    if (go.seedSummary) console.log(`Übernahme (Go):\n${go.seedSummary.trim().split('\n').map((l) => `  | ${l}`).join('\n')}`);

    const ctx = { php: {}, go: {} };
    const shared = { used: new Map(), plan };
    // Welche bewusste Abweichung in welchen Anfragen gebraucht wurde.
    const use = (id, name) => {
      if (!shared.used.has(id)) shared.used.set(id, new Set());
      shared.used.get(id).add(name);
    };
    for (const step of steps(plan)) {
      const results = {};
      const bark = {};
      for (const b of backends) {
        const mark = b.bark.mark();
        let result;
        try {
          result = await step.run(b, ctx[b.kind]);
        } catch (error) {
          result = { value: `FEHLER: ${error.message.split('\n')[0]}` };
        }
        // Manches geht erst nach der Antwort hinaus (Go nebenher, PHP am
        // Ende der Anfrage) - erst warten, bis die Attrappe ruhig ist.
        await quiet(b.bark);
        results[b.kind] = asComparable(result);
        bark[b.kind] = normBark(b.bark.since(mark));
      }
      let a = { antwort: results.php, bark: bark.php };
      let g = { antwort: results.go, bark: bark.go };
      if (process.env.FW_PARITY_DUMP && step.name.includes(process.env.FW_PARITY_DUMP)) {
        console.log(`\n--- ${step.name}\nPHP: ${JSON.stringify(a, null, 1)}\nGo:  ${JSON.stringify(g, null, 1)}`);
      }
      for (const allowed of ALLOWED) {
        if (!allowed.adjust) continue;
        const adjusted = allowed.adjust(step, a, g, shared);
        if (adjusted) {
          [a, g] = adjusted;
          use(allowed.id, step.name);
        }
      }
      const found = [];
      diff([], a, g, found);
      const open = [];
      for (const d of found) {
        const allowed = allowedFor(step, d, shared);
        if (allowed) use(allowed.id, step.name);
        else open.push(d);
      }
      if (open.length) {
        failures += open.length;
        console.log(`\nABWEICHUNG – ${step.name}`);
        for (const d of open) console.log(`  ${d.path}\n    PHP: ${show(d.php)}\n    Go:  ${show(d.go)}`);
      }
    }

    // Jede Anfrage an beide Attrappen trug einen erfundenen Key.
    for (const b of backends) {
      const foreign = b.bark.requests.filter((r) => !invented.has(r.key));
      if (foreign.length) {
        failures++;
        console.log(`\nFEHLER: ${b.kind} schickte ${foreign.length} Anfrage(n) mit einem nicht erfundenen Key an seine Attrappe`);
      } else {
        console.log(`${b.kind}: ${b.bark.requests.length} Bark-Anfragen, alle mit erfundenem Key`);
      }
    }
    console.log('\nBewusste Abweichungen (ALLOWED):');
    for (const a of ALLOWED) console.log(`  in ${shared.used.get(a.id)?.size ?? 0} Anfrage(n): ${a.id} – ${a.spec}`);
  } finally {
    for (const b of backends.reverse()) {
      try { await b.stop(); } catch (error) { console.error(`Anhalten ${b.kind}: ${error.message}`); failures++; }
    }
    if (!process.env.FW_KEEP) rmSync(work, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 });
    else console.log(`Bleibt liegen (FW_KEEP) – selbst löschen: ${[work, ...backends.map((b) => b.root)].join(', ')}`);
  }
  console.log(failures ? `\nErgebnis: ${failures} Abweichung(en) außerhalb von ALLOWED.` : '\nErgebnis: keine Abweichung außerhalb von ALLOWED.');
  return failures ? 1 : 0;
}

main().then((code) => { process.exitCode = code; }, (error) => {
  console.error(`Gleichlauf abgebrochen: ${error.message}`);
  process.exitCode = 2;
});
