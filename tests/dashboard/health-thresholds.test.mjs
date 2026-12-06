// Die Schwellen für Auffälligkeiten der Box stehen doppelt: als Warnfarben
// und Hinweise im Dashboard (web/assets/app/logic.js) und als Meldung
// „box_health“ im Prüf-Lauf des Servers (internal/watch/health.go). Dieser
// Test liest die Go-Quelle als Text und prüft, dass beide dieselben Grenzen
// ziehen - ändert sich eine Seite allein, schlägt er fehl.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { loadScripts } from './helpers.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');
const go = fs.readFileSync(path.join(root, 'internal', 'watch', 'health.go'), 'utf8');
const L = loadScripts(['web/assets/app/logic.js']).FW.logic;

function goNumber(re, what) {
  const m = re.exec(go);
  assert.ok(m, `Schwelle ${what} in health.go nicht gefunden (${re})`);
  return Number(m[1]);
}

test('WLAN: gleiche Grenze in Dashboard und Prüf-Lauf', () => {
  const limit = goNumber(/rssi\s*<\s*0\s*&&\s*rssi\s*<=\s*(-\d+)/, 'rssi');
  assert.equal(L.weakWifi({ rssi: String(limit) }), true);
  assert.equal(L.weakWifi({ rssi: String(limit + 1) }), false);
  assert.equal(L.weakWifi({ rssi: '' }), false);
});

test('Speicher: gleiche Grenzen, 0 = unbekannt (nicht „wenig“)', () => {
  const heap = goNumber(/heap\s*>\s*0\s*&&\s*heap\s*<\s*(\d+)/, 'free_heap');
  const block = goNumber(/maxAlloc\s*>\s*0\s*&&\s*maxAlloc\s*<\s*(\d+)/, 'max_alloc_heap');
  assert.equal(L.HEAP_WARN, heap);
  assert.equal(L.MAX_ALLOC_WARN, block);
  const ok = { free_heap: String(heap), max_alloc_heap: String(block) };
  assert.equal(L.lowMemory(ok), false);
  assert.equal(L.lowMemory({ ...ok, free_heap: String(heap - 1) }), true);
  assert.equal(L.lowMemory({ ...ok, max_alloc_heap: String(block - 1) }), true);
  assert.equal(L.lowMemory({ free_heap: '0', max_alloc_heap: '0' }), false);
  assert.equal(L.lowMemory({}), false);
});

test('Heartbeat: genau "0" und schon ein Versuch – wie im Prüf-Lauf', () => {
  assert.match(go, /hbOK\s*:=\s*"1"/, 'fehlendes Feld = in Ordnung');
  assert.match(go, /hbOK == "0" && last != "" && last != "nie"/);
  const f = (heartbeat_ok, last_heartbeat) => L.heartbeatFailed({ heartbeat_ok, last_heartbeat });
  assert.equal(f('0', '14.11. 08:00'), true);
  assert.equal(f(' 0 ', ' 14.11. 08:00 '), true);
  assert.equal(f('0', 'nie'), false);
  assert.equal(f('0', ' nie '), false);
  assert.equal(f('0', ''), false);
  assert.equal(f(undefined, '14.11. 08:00'), false);
  assert.equal(f('1', '14.11. 08:00'), false);
  assert.equal(f('false', '14.11. 08:00'), false);   // Go: nur genau "0"
});
