// Gleichlauf (parity.mjs) selbst: Ausgabe ohne persönliche Daten, Zeiten
// nur mit Grenzen, Bark-Keys der Kopie vollständig ersetzt. Läuft ohne
// Server (die Übernahme-Zusammenfassung nur mit FW_GO_BIN, also unter
// bash tools/test-go.sh) - immer auf einer Kopie der künstlichen Fixture.
import assert from 'node:assert/strict';
import { execFile, execFileSync } from 'node:child_process';
import { appendFileSync, cpSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';
import {
  FIXTURE, RUN_START, agedBy, closeText, closeTimes, diff, formatDifference, makeRedactor, scrubCopy, stampDifference,
  stampsOf, stepTimes,
} from './parity.mjs';
import { REPO } from './harness.mjs';

const DATA_FILE_GUARD = '<?php http_response_code(404); exit; ?>\n';
const readPhp = (path) => JSON.parse(readFileSync(path, 'utf8').replace(/^<\?php[^\n]*\n/, ''));

// Eine frische, ersetzte Kopie der Fixture (wie parity.mjs sie anlegt).
const works = [];
function copyFixture({ edit } = {}) {
  const work = mkdtempSync(join(tmpdir(), 'fw-parity-test-'));
  works.push(work);
  cpSync(join(FIXTURE, 'data'), join(work, 'data'), { recursive: true });
  cpSync(join(FIXTURE, 'config.json'), join(work, 'config.json'));
  edit?.(work);
  return work;
}
after(() => { for (const w of works) rmSync(w, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 }); });

// Was die Fixture an persönlichen Daten und Geheimnissen trägt (aus den
// Originaldateien, nicht aus parity.mjs abgeleitet).
function fixtureSecrets() {
  const list = readPhp(join(FIXTURE, 'data', 'alarm_keys.json.php'));
  const config = JSON.parse(readFileSync(join(FIXTURE, 'config.json'), 'utf8'));
  const entries = Object.values(list.keys);
  const log = ['commands.log.php', 'commands.log.1.php'].flatMap((name) => readFileSync(join(FIXTURE, 'data', name), 'utf8')
    .split('\n').flatMap((line) => { try { return [JSON.parse(line)]; } catch { return []; } }));
  return {
    tokens: entries.map((e) => e.mute_token).filter(Boolean),
    phones: entries.map((e) => e.phone).filter(Boolean),
    labels: [...new Set([...entries.map((e) => e.label), ...log.filter((e) => !/^(notify|setting)_/.test(e.event)).map((e) => e.label)].filter(Boolean))],
    users: [config.dashboard_user, config.dashboard_readonly_user],
  };
}

function assertClean(text, secrets) {
  for (const [kind, values] of Object.entries(secrets)) {
    for (const v of values) {
      // Benutzernamen als ganzes Wort (ein „admin“ steckt sonst in „Admin…“ nicht, wohl aber in anderen Wörtern).
      const hit = kind === 'users' ? new RegExp(`(?<![\\p{L}\\p{N}])${v}(?![\\p{L}\\p{N}])`, 'u').test(text) : text.includes(v);
      assert.equal(hit, false, `${kind}: „${v}“ steht in der Ausgabe:\n${text}`);
    }
  }
}

describe('Gleichlauf: Ausgabe ohne persönliche Daten', () => {
  it('eine erzwungene Abweichung in keys_list und im Verlauf nennt kein Token, keine Telefonnummer, keinen Namen, keinen Benutzer', () => {
    const work = copyFixture();
    scrubCopy(work);
    const redact = makeRedactor(work);
    const secrets = fixtureSecrets();
    const entries = Object.values(readPhp(join(work, 'data', 'alarm_keys.json.php')).keys).map((e) => ({
      id: Number(e.id), label: e.label, phone: e.phone ?? '', mute_token: e.mute_token ?? 'neuesTokenXY12', key_masked: 'ersa...',
    }));
    const php = { antwort: { body: { keys: entries, entries: [{ event: 'key_muted', by: 'admin', label: entries[0].label }] } } };
    const go = JSON.parse(JSON.stringify(php));
    go.antwort.body.keys.pop();                       // Länge weicht ab: ganzer Eintrag in der Ausgabe
    go.antwort.body.keys[0].mute_token = 'anderesToken99'; // unbekanntes Token
    go.antwort.body.keys[0].phone = '0999 999999';         // unbekannte Nummer
    go.antwort.body.keys[1].label = 'Ganz Neuer Name';     // unbekannter Name
    go.antwort.body.entries[0].by = 'leser';
    const found = [];
    diff([], php, go, found);
    assert.ok(found.length >= 4, JSON.stringify(found));
    const out = redact(found.map((d) => formatDifference(d, redact)).join('\n'));
    assertClean(out, secrets);
    assert.ok(!out.includes('anderesToken99') && !out.includes('Ganz Neuer Name') && !out.includes('0999 999999'), out);
    assert.match(out, /<token#\d+>/);
    assert.match(out, /<telefon#\d+>/);
    assert.match(out, /<name#\d+>/);
    assert.match(out, /<benutzer#\d+>/);
    assert.match(out, /<mute_token maskiert>/);
  });

  it('auch Fließtext (Fehler, Bark-Texte) wird ersetzt - jeder bekannte Wert, auch in PHPs \\u-Form', () => {
    const work = copyFixture();
    scrubCopy(work);
    const redact = makeRedactor(work);
    const secrets = fixtureSecrets();
    const text = [
      `Fehler: Server startet nicht – Empfänger ${secrets.labels.join(', ')} (${secrets.phones.join(' / ')})`,
      `mute.php?t=${secrets.tokens[0]}&state=on`,
      'label":"Emil \\u00dcmlaut-Test"',
      "Admin 'admin' hat sich angemeldet",
    ].join('\n');
    const out = redact(text);
    assertClean(out, secrets);
    assert.ok(!out.includes('\\u00dcmlaut'), out);
    assert.match(out, /^Admin '<benutzer#\d+>'/m, 'das Wort „Admin“ bleibt, nur der Benutzername wird ersetzt');
  });

  it('die Zusammenfassung der Übernahme nennt danach keinen Namen und kein Token', { skip: !process.env.FW_GO_BIN && 'nur mit FW_GO_BIN (bash tools/test-go.sh)' }, () => {
    const work = copyFixture();
    scrubCopy(work);
    const redact = makeRedactor(work);
    const out = execFileSync(process.env.FW_GO_BIN, ['import-php', '--data', join(work, 'data'), '--config-json', join(work, 'config.json'),
      '--out-state', join(work, 'state'), '--out-config', join(work, 'config.toml')], { encoding: 'utf8' });
    assert.match(out, /Bert Beispiel/, 'die Zusammenfassung nennt Namen - sonst prüfte der Test nichts');
    assertClean(redact(out), fixtureSecrets());
  });

  it('FW_PARITY_DUMP mit --data wird abgelehnt, bevor etwas kopiert wird', async () => {
    const before = readdirSync(tmpdir()).filter((n) => n.startsWith('fw-parity-') && !n.startsWith('fw-parity-test-'));
    const result = await new Promise((resolve) => {
      execFile(process.execPath, [join(REPO, 'tests', 'backend', 'parity.mjs'), '--data', join(FIXTURE, 'data'), '--config-json', join(FIXTURE, 'config.json')],
        { env: { ...process.env, FW_PARITY_DUMP: 'Box' }, encoding: 'utf8', timeout: 30000 },
        (error, stdout, stderr) => resolve({ code: error?.code ?? 0, stdout, stderr }));
    });
    assert.equal(result.code, 2, result.stdout + result.stderr);
    assert.match(result.stderr, /FW_PARITY_DUMP gibt es nur für die Fixture/);
    const now = readdirSync(tmpdir()).filter((n) => n.startsWith('fw-parity-') && !n.startsWith('fw-parity-test-'));
    assert.deepEqual(now.filter((n) => !before.includes(n)), []);
  });
});

// Namen mit Umlauten, ß, Akzent, Schrägstrich und kyrillischen Buchstaben:
// Die Server schreiben sie in Bark-Texten als ASCII (bark_ascii in PHP,
// bark.ASCII in Go - dieselbe Tabelle): ä→ae, ß→ss, ë→e, sonst „?“.
const ODD_LABELS = ['Jürgen Weiß', 'Zoë Brontë/Smith', 'Олег Иванов'];
function oddCopy() {
  return copyFixture({
    edit: (w) => {
      const path = join(w, 'data', 'alarm_keys.json.php');
      const list = readPhp(path);
      ODD_LABELS.forEach((label, i) => { list.keys[i].label = label; });
      // Wie PHP schreibt: JSON_PRETTY_PRINT|JSON_UNESCAPED_SLASHES, Umlaute als \u-Folge.
      const text = JSON.stringify(list, null, 4).replace(/[^\x00-\x7f]/g, (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, '0')}`);
      writeFileSync(path, DATA_FILE_GUARD + text);
    },
  });
}

describe('Gleichlauf: Namen auch in der ASCII-Form der Bark-Texte', () => {
  it('eine erzwungene Abweichung im Text einer Bark-Meldung nennt die Namen nicht – weder roh noch als ASCII', () => {
    const work = oddCopy();
    scrubCopy(work);
    const redact = makeRedactor(work);
    const body = '[<stempel>] 3 Empfaenger sind stumm: Juergen Weiss, Zoe Bronte/Smith, ???? ??????. Noch aktuell?';
    const php = { bark: [{ key: 'ersatzkey0007', fields: { body, title: 'Stumm' } }, { key: 'ersatzkey0001', fields: { body: 'Juergen Weiss ist laut' } }] };
    const go = { bark: [{ key: 'ersatzkey0007', fields: { body: body.replace(', Zoe Bronte/Smith', ''), title: 'Stumm' } }] };
    const found = [];
    diff([], php, go, found);
    const out = redact(found.map((d) => formatDifference(d, redact)).join('\n'));
    for (const clear of ['Juergen', 'Weiss', 'Bronte', 'Zoe Bronte', 'Jürgen', 'Weiß', 'Zoë']) {
      assert.ok(!out.includes(clear), `„${clear}“ steht in der Ausgabe:\n${out}`);
    }
    assert.match(out, /<name#\d+>/);
  });

  it('ß, Akzente, Schrägstrich (auch als \\/), kyrillisch: jede Form des Namens wird ersetzt', () => {
    const work = oddCopy();
    scrubCopy(work);
    const redact = makeRedactor(work);
    const out = redact([
      'Jürgen Weiß', 'Juergen Weiss', 'Zoë Brontë/Smith', 'Zoe Bronte/Smith', 'Zoe Bronte\\/Smith', 'Олег Иванов',
    ].join(' | '));
    assert.equal(out.split(' | ').filter((part) => !/^<name#\d+>$/.test(part)).length, 0, out);
    // Ein Name ganz aus nicht-lateinischen Buchstaben hat keine brauchbare
    // ASCII-Form („???? ??????“): sie wird nicht ersetzt (sonst träfe sie jedes ????).
    assert.equal(redact('Frage ???? ??????'), 'Frage ???? ??????');
  });

  it('ein Name mit angehängtem s (Genitiv) wird als Ganzes ersetzt, nicht ein kürzerer Teil', () => {
    const work = copyFixture();
    scrubCopy(work);
    const redact = makeRedactor(work);
    const out = redact('Anna Probes Handy, Dieter Dauers Meldung');
    assert.ok(!out.includes('Anna') && !out.includes('Probe') && !out.includes('Dauer'), out);
    assert.match(out, /^<name#\d+>s Handy, <name#\d+>s Meldung$/);
  });

  it('gekürzt wird erst NACH dem Ersetzen: ein Name an der 400-Zeichen-Grenze bleibt verdeckt', () => {
    const work = oddCopy();
    scrubCopy(work);
    const redact = makeRedactor(work);
    for (let pad = 380; pad <= 400; pad++) {
      const d = { path: 'bark.0.fields.body', php: `${'x'.repeat(pad)} Juergen Weiss`, go: undefined };
      const out = redact(formatDifference(d, redact));
      assert.ok(!/Juerg|Jürg/.test(out), `bei ${pad}: ${out}`);
    }
  });

  it('ein Name unter 2 Zeichen ist in einer Abweichung als Feld maskiert', () => {
    const work = copyFixture({
      edit: (w) => {
        const path = join(w, 'data', 'alarm_keys.json.php');
        const list = readPhp(path);
        list.keys[0].label = 'Q';
        writeFileSync(path, DATA_FILE_GUARD + JSON.stringify(list, null, 4));
      },
    });
    scrubCopy(work);
    const redact = makeRedactor(work);
    const out = formatDifference({ path: 'antwort.body.keys.0', php: { id: 1, label: 'Q' }, go: undefined }, redact);
    assert.ok(!out.includes('"Q"'), out);
    assert.match(out, /<label maskiert>/);
  });

  it('eine kaputte config.json: Abbruch ohne einen Ausschnitt der Datei', () => {
    const work = copyFixture({
      edit: (w) => writeFileSync(join(w, 'config.json'), '{ "bark_key_status": "geheimwert0815", kaputt'),
    });
    assert.throws(() => scrubCopy(work), (error) => {
      assert.equal(error.message, 'config.json nicht lesbar (kein gültiges JSON-Objekt)');
      return true;
    });
  });
});

describe('Gleichlauf: Zeiten nur mit Grenzen', () => {
  it('Uhrzeiten in Text-Zeilen: HH:MM bis 1 min, HH:MM:SS bis 3 s – eine Stunde Versatz ist eine Abweichung', () => {
    assert.equal(closeText('OFFLINE seit 10:05', 'OFFLINE seit 10:06', true), true);
    assert.equal(closeText('OFFLINE seit 23:59', 'OFFLINE seit 00:00', true), true);
    assert.equal(closeText('OFFLINE seit 10:05', 'OFFLINE seit 09:05', true), false);
    assert.equal(closeText('Stand 10:05:03', 'Stand 10:05:05', true), true);
    assert.equal(closeText('Stand 10:05:03', 'Stand 10:05:13', true), false);
    assert.equal(closeText('Stand 10:05', 'Stand 10:05:00', true), false);
    assert.equal(closeText('seit 10:05', 'seit 10:06', false), false, 'außerhalb von Text-Zeilen keine Uhrzeiten');
  });

  it('Unix-Zeiten nur aus dem Lauf (oder einem Helfer „vor s“), sonst wörtlich', async () => {
    const now = Math.floor(Date.now() / 1000);
    assert.equal(closeText(`at=${now}`, `at=${now + 2}`, false), true);
    assert.equal(closeText(`at=${now}`, `at=${now + 9}`, false), false);
    assert.equal(closeText('at=1795161600', 'at=1795161601', false), false, 'ein Zeitpunkt der Daten muss gleich sein');
    assert.equal(closeTimes(['seen_at'], 1795161600, 1795161601), false);
    assert.equal(closeTimes(['seen_at'], RUN_START, RUN_START + 1), true);
    assert.equal(closeTimes(['seen_at'], now - 3600, now - 3599), false);
    await agedBy(3600, async () => {});
    assert.equal(closeTimes(['seen_at'], now - 3600, now - 3599), true, 'Fenster eines Helfers');
  });

  it('ein Alter nur, wenn beide auf denselben Zeitpunkt zurückführen; andere Zahlen auf _s wörtlich', () => {
    const t = Math.floor(Date.now() / 1000);
    stepTimes.php = [t, t];
    stepTimes.go = [t + 1, t + 1];
    // Go fragte eine Sekunde später: eine Sekunde älter ist derselbe Zeitpunkt.
    assert.equal(closeTimes(['cron_age_s'], 917114, 917115), true);
    assert.equal(closeTimes(['cron_age_s'], 917114, 917118), false);
    assert.equal(closeTimes(['cron_age_s'], 917114, 917111), false);
    assert.equal(closeTimes(['offline_after_s'], 120, 121), false);
    assert.equal(closeTimes(['count'], 3, 4), false);
  });

  it('der Stempel der Bark-Texte: maskiert, aber eine Stunde Versatz fällt auf', () => {
    const req = (stamp) => ({ key: 'k', fields: { body: `[${stamp}] Text` } });
    assert.equal(stampDifference(stampsOf([req('30.11.2026 10:05')]), stampsOf([req('30.11.2026 10:06')])), null);
    assert.notEqual(stampDifference(stampsOf([req('30.11.2026 10:05')]), stampsOf([req('30.11.2026 09:05')])), null);
  });
});

describe('Gleichlauf: Bark-Keys der Kopie', () => {
  it('ein voller Key, der nur in einer Verlaufszeile oder einer Adresse steht, wird ersetzt', () => {
    const work = copyFixture({
      edit: (w) => {
        appendFileSync(join(w, 'data', 'commands.log.php'), `${JSON.stringify({ event: 'key_removed', key: 'verloren0099vollerkey', log_at: 1 })}\n`);
        appendFileSync(join(w, 'data', 'commands.log.php'), `${JSON.stringify({ event: 'x', message: 'mute.php?key=adresse0098vollerkey&state=on', log_at: 2 })}\n`);
      },
    });
    const { invented } = scrubCopy(work);
    const text = readFileSync(join(work, 'data', 'commands.log.php'), 'utf8');
    assert.ok(!text.includes('verloren0099vollerkey') && !text.includes('adresse0098vollerkey'), text);
    assert.ok(invented.size >= 9);
    // Der Name einer Einstellung (notify_changed key=level) ist kein Key.
    assert.match(readFileSync(join(work, 'data', 'commands.log.php'), 'utf8'), /"key":"level"/);
  });

  it('ein ungültiger Key unter 5 Zeichen bricht ab, statt Teiltexte zu ersetzen', () => {
    const work = copyFixture({
      edit: (w) => {
        const path = join(w, 'data', 'alarm_keys.json.php');
        const list = readPhp(path);
        list.keys[0].key = 'abc';
        writeFileSync(path, DATA_FILE_GUARD + JSON.stringify(list, null, 4));
      },
    });
    assert.throws(() => scrubCopy(work), /kürzer als 5 Zeichen/);
  });
});

