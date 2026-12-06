// Die mitgelieferte Preact-Bibliothek (web/assets/vendor/) ist fest
// eingecheckt und läuft im Browser jedes Admins: Eine Änderung daran - auch
// eine versehentliche (Zeilenenden, Editor) - fällt hier auf. Eine neue
// Fassung bekommt eine neue Datei samt neuem Hash hier.
import test from 'node:test';
import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');

test('Preact/htm-Bündel ist unverändert (SHA-256)', () => {
  const file = path.join(root, 'web', 'assets', 'vendor', 'htm-preact-3.1.1.umd.js');
  const hash = crypto.createHash('sha256').update(fs.readFileSync(file)).digest('hex');
  assert.equal(hash, '62c4ffea400078c0eda7f435b22726b4961ebdf74c8506f188e92bec41d8ac51');
});
