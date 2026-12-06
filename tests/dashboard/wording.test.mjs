// Ortsneutrale Texte: Seit dem Umzug (11/2026) läuft das Dashboard auf dem
// Server (Oracle-VM hinter dem Cloudflare Tunnel). Das NAS ist nur noch
// Brücke und Außen-Wächter. Sichtbare Texte (Oberfläche, Bark-Meldungen des
// Wächters, Fehlermeldungen) dürfen den alten Aufbau nicht mehr nennen.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { loadScripts } from './helpers.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');
const read = (rel) => fs.readFileSync(path.join(root, rel), 'utf8');
const L = loadScripts(['nas_dashboard/assets/app/logic.js']).FW.logic;

// Die Oberfläche, wie sie ausgeliefert wird - ohne die Vendor-Bibliothek.
const dash = path.join(root, 'nas_dashboard');
const sources = fs.readdirSync(path.join(dash, 'assets', 'app')).filter((f) => f.endsWith('.js'))
  .map((f) => `nas_dashboard/assets/app/${f}`);

// Die Go-Fassung des Servers: alle Go-Quellen unter internal/ und cmd/
// (ohne Tests – die werden nicht ausgeliefert) und die Vorlagen der Seiten.
// Kommentarzeilen zählen wie oben nicht; Ereignisnamen wie nas_alarm sind
// klein geschrieben und treffen „NAS“ nicht.
const walk = (rel) => fs.readdirSync(path.join(root, rel), { withFileTypes: true })
  .flatMap((e) => (e.isDirectory() ? walk(`${rel}/${e.name}`) : [`${rel}/${e.name}`]));
const goSources = ['internal', 'cmd']
  .flatMap((rel) => walk(rel))
  .filter((f) => (f.endsWith('.go') && !f.endsWith('_test.go') && !f.split('/').includes('testdata'))
    || /^internal\/web\/templates\/[^/]+\.html$/.test(f))
  .sort();
const shipped = [...sources, ...goSources];

test('die Wortregeln lesen auch die Go-Quellen', () => {
  assert.ok(goSources.filter((f) => f.endsWith('.go')).length >= 50, `nur ${goSources.length} Go-Dateien gefunden`);
  for (const t of ['app.html', 'head.html', 'login.html']) {
    assert.ok(goSources.includes(`internal/web/templates/${t}`), `Vorlage ${t} fehlt`);
  }
});

// Zeilen, die nur Kommentar sind, zählen nicht (dort darf die Geschichte stehen).
const codeLines = (rel) => read(rel).split(/\r?\n/)
  .map((text, i) => ({ text, no: i + 1 }))
  .filter((l) => !/^\s*(\/\/|\*|\/\*|#)/.test(l.text));

test('kein sichtbarer Text nennt den alten Aufbau', () => {
  const old = /Web Station|Aufgabenplaner|Oracle|Cloud-VM|Cloud\)|File Station|Gruppe http|Benutzer http|Synology/;
  const hits = [];
  for (const rel of shipped) {
    for (const l of codeLines(rel)) {
      if (old.test(l.text)) hits.push(`${rel}:${l.no}: ${l.text.trim().slice(0, 120)}`);
    }
  }
  assert.deepEqual(hits, []);
});

// Kein sichtbarer Text der Oberfläche nennt den Wächter-Timer oder
// config.php (die Datei heißt config.toml). Ebenso die Go-Quellen, deren
// Texte den Browser oder Bark erreichen. Ausgenommen sind die Erklärungen
// der Konfigurationsvorlage (internal/config/write.go – sie landen als
// Kommentar in config.toml: „Vorhandene bcrypt-Hashes aus config.php …“).
const phpNamedOnPurpose = (f) => f === 'internal/config/write.go';
test('kein sichtbarer Text der Oberfläche und der Go-Fassung nennt Wächter-Timer oder config.php', () => {
  const scanned = [...sources, ...goSources.filter((f) => !phpNamedOnPurpose(f))];
  assert.ok(scanned.filter((f) => f.endsWith('.go')).length >= 50, `nur ${scanned.length} Dateien`);
  const hits = [];
  for (const rel of scanned) {
    for (const l of codeLines(rel)) {
      if (/Wächter-Timer|config\.php/.test(l.text)) hits.push(`${rel}:${l.no}: ${l.text.trim().slice(0, 120)}`);
    }
  }
  assert.deepEqual(hits, []);
});

test('„DSM“ kommt nur noch beim Außen-Wächter auf dem NAS vor', () => {
  const hits = [];
  for (const rel of shipped) {
    for (const l of codeLines(rel)) {
      if (/DSM/.test(l.text) && !/fw-alarm-watch/.test(l.text)) hits.push(`${rel}:${l.no}: ${l.text.trim().slice(0, 120)}`);
    }
  }
  assert.deepEqual(hits, []);
});

// Go: Sichtbare Texte sagen „Server“; „NAS“ steht nur dort, wo vom NAS zu
// Hause die Rede ist – Außen-Wächter oder die Brücke, über die die Box bis
// zum Flashen meldet.
test('Go: „NAS“ nur beim Außen-Wächter und bei der Brücke zu Hause', () => {
  const allowed = /Aussen-Waechter|Außen-Wächter|zu Hause|Brücke|von außen|von AUSSEN|fw-alarm-watch/;
  const hits = [];
  for (const rel of goSources) {
    for (const l of codeLines(rel)) {
      if (/\bNAS\b/.test(l.text) && !allowed.test(l.text)) hits.push(`${rel}:${l.no}: ${l.text.trim().slice(0, 120)}`);
    }
  }
  assert.deepEqual(hits, []);
});

// Der Wächter läuft im Server selbst (kein Timer).
test('Offline-Wächter: Texte nennen den Wächter auf dem Server', () => {
  assert.equal(L.watchdogState({ configured: true, last_run: 0 }, 1).text,
    'noch nie gelaufen – läuft der Wächter auf dem Server?');
  assert.equal(L.watchdogState({ configured: true, last_run: 1000 }, 1000 + 2400).text,
    'seit 40 Min nicht gelaufen – Wächter auf dem Server prüfen!');
  assert.equal(L.watchdogState({ configured: false }, 1).text,
    'nicht konfiguriert (bark_key_status in config.toml setzen)');
  assert.equal(L.watchdogState({ configured: true, last_run: 1000, web_alert: false }, 1010).text,
    'läuft, aber die Meldung „Dashboard defekt“ ist abgeschaltet');
});

test('Außen-Wächter: Texte nennen das NAS und was dort zu prüfen ist', () => {
  assert.equal(L.outsideState({ outside_seen_at: 0 }, 1000).text,
    'eingerichtet, hat sich aber noch nie gemeldet – läuft die DSM-Aufgabe fw-alarm-watch auf dem NAS?');
  assert.equal(L.outsideState({ outside_seen_at: 1000, outside_silent_after_s: 3600 }, 1000 + 7200).text,
    'meldet sich seit 2 Std 0 Min nicht – NAS zu Hause prüfen (Strom/Internet, DSM-Aufgabe fw-alarm-watch)');
  assert.match(L.outsideState({ outside_seen_at: 1000, outside_bark_failed_at: 900 }, 1100).text,
    /BARK_KEY in fw-alarm-watch\.conf auf dem NAS prüfen$/);
  assert.match(L.outsideState({ outside_seen_at: 1000, outside_alert: false }, 1100).text,
    /fiele das NAS aus, käme keine Warnung$/);
});

test('Prüfzeilen und Hinweise: Server innen, NAS außen', () => {
  const rows = L.boxRows({ keys_count: '6', keys_version: '3' },
    { offline: false, seenAge: 5, watchdog: { warn: false, text: 'läuft' }, nasKeysVersion: 3, stale: false });
  assert.equal(rows.find((r) => r.id === 'watchdog').label, 'Offline-Wächter (Server)');
  assert.equal(rows.find((r) => r.id === 'outside').label, 'Außen-Wächter (NAS)');
  assert.equal(rows.find((r) => r.id === 'keys').value, '6 Empfänger · v3 (= Server)');
  const tips = rows.map((r) => (typeof r.tip === 'string' ? r.tip : '')).join(' ');
  assert.doesNotMatch(tips, /Cloud|DSM-Aufgabe auf dem NAS prüft/);
  assert.match(tips, /Das NAS zu Hause ruft den Server alle 5 Minuten von außen auf/);
  assert.match(tips, /Der Wächter auf dem Server prüft alle 15 Minuten/);
  assert.match(tips, /oder wenn der Wächter dort nicht mehr läuft/);
  // Kein Text nennt einen Timer oder die Konfigurationsdatei einer Fassung.
  assert.doesNotMatch(tips, /Timer|config\.php|config\.toml/);
  // Außer beim Außen-Wächter nennt kein Hilfetext das NAS.
  for (const r of rows.filter((x) => x.id !== 'outside')) {
    const tip = typeof r.tip === 'function' ? r.tip({ offline: false }) + r.tip({ offline: true }) : String(r.tip || '');
    assert.doesNotMatch(tip, /NAS/, r.id);
  }
  assert.ok(rows.every((r) => r.tip), 'jede Prüfzeile hat einen Hilfetext');

  const ov = L.overviewRows({ status: { relay: 'open', wifi: 'up', rssi: '-61', uptime_s: '100' }, offline: false,
    stale: false, statusError: null, demo: null, seenAge: 5,
    watchdog: { warn: true, text: 'A', outside: { warn: true, text: 'B' } },
    keysSummary: null, keysCorrupt: '', alarmFact: { text: 'keiner', tone: '' } });
  assert.equal(ov.find((r) => r.id === 'watch').value, 'Server: A · NAS: B');
  const quiet = L.overviewRows({ status: { relay: 'open', wifi: 'up', rssi: '-61', uptime_s: '100' }, offline: false,
    stale: false, statusError: null, demo: null, seenAge: 5, watchdog: { warn: false, text: 'ok' },
    keysSummary: null, keysCorrupt: '', alarmFact: { text: 'keiner', tone: '' } });
  assert.equal(quiet.find((r) => r.id === 'watch').value, 'Server aktiv');
});

test('Verlauf: Ereignisse des Servers und des Außen-Wächters', () => {
  const text = (e) => L.describeLogEntry(e).text;
  assert.equal(text({ event: 'nas_alarm', message: 'x' }), 'REAL ALARM direkt vom Server: x');
  assert.equal(text({ event: 'nas_web_failed', detail: 'd' }), 'Dashboard gestört: d');
  assert.equal(text({ event: 'nas_web_recovered', minutes: 5 }), 'Dashboard wieder in Ordnung (Störung ca. 5 min)');
  assert.equal(text({ event: 'watcher_silent', minutes: 70 }), 'Außen-Wächter (NAS) meldet sich nicht (seit 70 min)');
  assert.equal(text({ event: 'watcher_recovered', minutes: 9 }), 'Außen-Wächter (NAS) wieder da (Pause ca. 9 min)');
});
