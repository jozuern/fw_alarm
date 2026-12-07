import test from 'node:test';
import assert from 'node:assert/strict';
import { loadScripts, plain } from './helpers.mjs';

const L = loadScripts(['web/assets/app/logic.js']).FW.logic;
const base = { relay: 'open', wifi: 'up', rssi: '-61', alarm_pending: '0', key_progress: '0/0', last_alarm: 'nie',
  heartbeat_ok: '0', last_heartbeat: 'nie', uptime_s: '360000', free_heap: '180000', reset_reason: 'poweron', keys_version: '3' };
const v = (o) => L.verdict({ authLost: false, statusError: null, stale: false, alarmInFlight: false, offline: false,
  status: base, demo: { enabled: false }, readOnly: false, hints: [], ...o });

test('ranking', () => {
  assert.equal(v({}).key, 'ok');
  assert.equal(v({ offline: true, status: { ...base, alarm_pending: '1' } }).key, 'offline');
  assert.equal(v({ status: { ...base, alarm_pending: '1', key_progress: '2/6' } }).tone, 'alarm');
  assert.equal(v({ status: { ...base, relay: 'closed', stuck_warned: '1' } }).key, 'stuck');
  assert.equal(v({ status: { ...base, relay: 'closed', key_progress: '6/6', last_alarm: '[13.11. 21:42] x' } }).key, 'standing');
  assert.equal(v({ demo: { enabled: true, label: 'Anna' } }).key, 'demo');
  assert.equal(v({ hints: [{ tone: 'warn', text: 'x' }] }).title, 'Bereit – 1 Hinweis');
  assert.equal(v({ hints: [{ tone: 'warn', text: 'x' }, { tone: 'crit', text: 'y' }] }).tone, 'crit');
  assert.equal(v({ hints: [{ tone: 'crit', text: 'y' }] }).raiseActions, true);
  assert.equal(v({ authLost: true, offline: true }).key, 'auth');
});
test('nas problem keeps red when last known offline', () => {
  const r = v({ statusError: { kind: 'network' }, offline: true });
  assert.equal(r.key, 'nas'); assert.equal(r.tone, 'crit'); assert.equal(r.title, 'Server nicht erreichbar');
  assert.equal(v({ statusError: { kind: 'timeout' }, alarmInFlight: true }).title, 'Server beschäftigt');
  assert.equal(v({ stale: true }).title, 'Status veraltet');
  assert.equal(v({ statusError: { kind: 'http', status: 500, message: 'x' } }).title, 'Server-Störung');
});
test('hints', () => {
  const h = (o) => L.collectHints({ status: base, offline: false, stale: false, watchdog: null, keysSummary: { total: 3, muted: 1, permanent: 0, overdue: 0 },
    keysCorrupt: '', demoOn: false, deviceHint: '', mismatchMs: 0, readOnly: false, ...o });
  assert.deepEqual(plain(h({})), []);                                                        // one muted is not a hint
  assert.equal(h({ keysSummary: { total: 3, muted: 3, permanent: 0, overdue: 0 } })[0].tone, 'warn');
  assert.equal(h({ status: { ...base, last_alarm: 'x', key_progress: '5/6' } })[0].tone, 'crit');
  assert.equal(h({ status: { ...base, last_alarm: 'x', alarm_gaveup: '1', key_progress: '6/6' } })[0].tone, 'crit');
  assert.equal(h({ status: { ...base, rssi: '-80' } })[0].tone, 'warn');
  assert.equal(h({ status: { ...base, heartbeat_ok: '0', last_heartbeat: 'nie' } }).length, 0);
  assert.equal(h({ status: { ...base, heartbeat_ok: '0', last_heartbeat: '14.11. 08:00' } }).length, 1);
  assert.equal(h({ status: { ...base, reset_reason: 'task_wdt', uptime_s: '3600' } }).length, 1);
  assert.equal(h({ status: { ...base, reset_reason: 'task_wdt', uptime_s: '90000' } }).length, 0);
  assert.equal(h({ mismatchMs: 61000 }).length, 1);
  assert.equal(h({ mismatchMs: 59000 }).length, 0);
  assert.equal(h({ keysCorrupt: 'kaputt' })[0].tone, 'crit');
  assert.equal(h({ stale: true, keysCorrupt: 'kaputt' }).length, 0);
});
test('hints: more branches', () => {
  const h = (o) => L.collectHints({ status: base, offline: false, stale: false, watchdog: null, keysSummary: null,
    keysCorrupt: '', demoOn: false, deviceHint: '', mismatchMs: 0, readOnly: false, ...o });
  // alle stumm zählt im Demo-Modus nicht
  assert.equal(h({ demoOn: true, keysSummary: { total: 2, muted: 2, permanent: 0, overdue: 0 } }).length, 0);
  // überfällige Rückschaltung
  assert.equal(h({ keysSummary: { total: 3, muted: 1, permanent: 0, overdue: 1 } }).length, 1);
  // Wächter-Hinweise auch bei offline Box; Box-Hinweise nicht
  const wd = { warn: true, text: 'x', outside: { warn: true, text: 'y' } };
  assert.equal(h({ watchdog: wd, offline: true, status: { ...base, rssi: '-90' } }).length, 2);
  assert.equal(h({ deviceHint: 'Fremdes Board' })[0].text, 'Fremdes Board');
  // wenig Speicher: Summe bzw. größter Block
  assert.equal(h({ status: { ...base, free_heap: '40000' } }).length, 1);
  assert.equal(h({ status: { ...base, max_alloc_heap: '20000' } }).length, 1);
  // Lese-Rolle bekommt anderen Text
  const del = { ...base, last_alarm: 'x', key_progress: '5/6' };
  assert.match(h({ status: del, readOnly: true })[0].text, /Admin verständigen/);
  assert.equal(h({ status: null }).length, 0);
});
test('watchdog', () => {
  assert.equal(L.watchdogState({ configured: true, last_run: 1000 }, 1000 + 2101).warn, true);
  assert.equal(L.watchdogState({ configured: true, last_run: 1000 }, 1000 + 2000).warn, false);
  assert.equal(L.watchdogState({ configured: true, last_run: 1000, last_send_failed_at: 900, last_send_ok_at: 800 }, 1100).warn, true);
  assert.equal(L.outsideState({ outside_seen_at: 1000, outside_silent_after_s: 3600 }, 1000 + 3601).warn, true);
  assert.equal(L.outsideState({}, 1000), null);
});
test('watchdog: remaining branches', () => {
  assert.equal(L.watchdogState(null, 1), null);
  assert.equal(L.watchdogState({ configured: false }, 1).warn, true);
  assert.equal(L.watchdogState({ configured: false }, 1).text, 'nicht konfiguriert (bark_key_status in config.toml setzen)');
  assert.equal(L.watchdogState({ configured: true, last_run: 0 }, 1).text, 'noch nie gelaufen – läuft der Wächter auf dem Server?');
  assert.equal(L.watchdogState({ configured: true, last_run: 0 }, 1).warn, true);
  assert.equal(L.watchdogState({ configured: true, last_run: 1000, offline_alert: false }, 1010).warn, true);
  assert.equal(L.watchdogState({ configured: true, last_run: 1000, web_alert: false }, 1010).warn, true);
  assert.equal(L.watchdogState({ configured: true, last_run: 1000 }, 1010).text, 'läuft (zuletzt gerade eben)');
  assert.equal(L.outsideState({ outside_seen_at: 0 }, 1000).warn, true);
  assert.equal(L.outsideState({ outside_seen_at: 1000, outside_bark_failed_at: 900 }, 1100).warn, true);
  assert.equal(L.outsideState({ outside_seen_at: 1000, outside_alert: false }, 1100).warn, true);
  // Fallback-Frist: eine Stunde
  assert.equal(L.outsideState({ outside_seen_at: 1000 }, 1000 + 3600).warn, false);
  assert.equal(L.outsideState({ outside_seen_at: 1000 }, 1000 + 3601).warn, true);
});
test('box rows grey out when offline except live rows', () => {
  const rows = L.boxRows(base, { offline: true, seenAge: 1380, watchdog: { warn: false, text: 'läuft' }, nasKeysVersion: 3, stale: false });
  assert.equal(rows.find((r) => r.id === 'wifi').tone, 'unknown');
  assert.equal(rows.find((r) => r.id === 'uptime').label, 'Offline seit');
  assert.equal(rows.find((r) => r.id === 'uptime').tone, 'crit');
});
test('box rows: ids, groups, stale, values', () => {
  const rows = L.boxRows({ ...base, relay: 'closed', keys_count: '6', keys_muted: '1' },
    { offline: false, seenAge: NaN, watchdog: null, nasKeysVersion: 4, stale: false });
  assert.deepEqual(plain(rows.map((r) => r.id)), ['relay', 'ready', 'delivery', 'lastAlarm', 'wifi', 'keys', 'heartbeat',
    'ack', 'firmware', 'uptime', 'reset', 'memory', 'watchdog', 'outside']);
  assert.deepEqual(plain([...new Set(rows.map((r) => r.group))]), ['Alarmkette', 'Verbindung', 'Wartung']);
  assert.equal(rows[0].tone, 'crit');
  assert.equal(rows.find((r) => r.id === 'keys').value, '6 Empfänger (1 stumm) · v3 (Server: v4 – Übernahme steht aus)');
  assert.equal(rows.find((r) => r.id === 'keys').tone, 'warn');
  assert.equal(rows.find((r) => r.id === 'uptime').label, 'Läuft seit');
  assert.equal(rows.find((r) => r.id === 'outside').value, 'nicht eingerichtet');
  const stale = L.boxRows(base, { offline: false, seenAge: NaN, watchdog: { warn: true, text: 'x' }, nasKeysVersion: 3, stale: true });
  assert.equal(stale.find((r) => r.id === 'relay').tone, 'unknown');
  // R6: bei unsicherer Datenlage ist ausnahmslos alles unbekannt
  assert.ok(stale.every((r) => r.tone === 'unknown'));
  const errRows = L.boxRows(base, { offline: false, seenAge: NaN, watchdog: { warn: true, text: 'x' }, nasKeysVersion: 3, stale: false, statusError: { kind: 'network' } });
  assert.ok(errRows.every((r) => r.tone === 'unknown'));
  const staleOff = L.boxRows(base, { offline: true, seenAge: 100, watchdog: { warn: true, text: 'x' }, nasKeysVersion: 3, stale: true });
  assert.ok(staleOff.every((r) => r.tone === 'unknown'));
  // online und sicher: Wächter-Zeile behält ihre echte Farbe
  const fresh = L.boxRows(base, { offline: false, seenAge: NaN, watchdog: { warn: true, text: 'x' }, nasKeysVersion: 3, stale: false });
  assert.equal(fresh.find((r) => r.id === 'watchdog').tone, 'warn');
  assert.equal(fresh.find((r) => r.id === 'uptime').tone, '');
  // Zustellung unvollständig ist rot
  const del = L.boxRows({ ...base, last_alarm: 'x', key_progress: '5/6' }, { offline: false, stale: false });
  assert.equal(del.find((r) => r.id === 'delivery').tone, 'crit');
});
test('statusError alone: no hints, overview watch unknown', () => {
  const ctx = { status: { ...base, rssi: '-90' }, offline: false, stale: false, statusError: { kind: 'network' }, watchdog: null,
    keysSummary: null, keysCorrupt: 'x', demoOn: false, deviceHint: 'h', mismatchMs: 0, readOnly: false };
  assert.equal(L.collectHints(ctx).length, 0);
  const rows = L.overviewRows({ ...ctx, demo: null, seenAge: 5, watchdog: { warn: false, text: 'ok' }, alarmFact: null });
  assert.equal(rows.find((r) => r.id === 'watch').tone, 'unknown');
  const rows2 = L.overviewRows({ ...ctx, statusError: null, stale: false, demo: null, seenAge: 5, watchdog: { warn: false, text: 'ok' }, alarmFact: null });
  assert.equal(rows2.find((r) => r.id === 'watch').tone, '');
});
test('verdict ranking: adjacent pairs', () => {
  const crit = [{ tone: 'crit', text: 'y' }];
  const demo = { enabled: true, label: 'Anna' };
  const closed = { ...base, relay: 'closed' };
  assert.equal(v({ authLost: true, statusError: { kind: 'network' } }).key, 'auth');
  assert.equal(v({ statusError: { kind: 'network' }, offline: true, status: { ...base, alarm_pending: '1' } }).key, 'nas');
  assert.equal(v({ offline: true, status: { ...base, alarm_pending: '1' } }).key, 'offline');
  assert.equal(v({ status: { ...closed, alarm_pending: '1', stuck_warned: '1' } }).key, 'alarm');
  assert.equal(v({ status: { ...closed, stuck_warned: '1' } }).key, 'stuck');
  assert.equal(v({ status: closed, demo, hints: crit }).key, 'standing');
  assert.equal(v({ demo, hints: crit }).key, 'demo');
  assert.equal(v({ hints: crit }).key, 'hints');
  assert.equal(v({ hints: [] }).key, 'ok');
  const so = v({ stale: true, offline: true });
  assert.equal(so.key, 'nas'); assert.equal(so.tone, 'crit');
  assert.equal(v({ status: null }).key, 'loading');
});
test('verdict: auth variants and error kinds', () => {
  assert.match(v({ authLost: true, alarmInFlight: true }).sub, /Alarm-Ergebnisses/);
  assert.match(v({ authLost: true }).sub, /Anmeldeseite/);
  for (const kind of ['http', 'csrf', 'readonly', 'mode_changed']) {
    const r = v({ statusError: { kind, status: 403, message: 'Nein' } });
    assert.equal(r.title, 'Server-Störung');
    assert.equal(r.detail, 'Der Server meldet einen Fehler (HTTP 403): Nein');
  }
  assert.equal(v({ statusError: {} }).detail, 'Die Antwort des Servers konnte nicht ausgewertet werden');
  assert.match(v({ offline: true }).sub, /Alarm an alle senden/);
  assert.doesNotMatch(v({ offline: true }).sub, /REAL ALARM/);
});
test('format', () => {
  assert.equal(L.fmtUptime(360000), '4 T 4 Std 0 Min');
  assert.equal(L.fmtRssi('-61'), '-61 dBm (gut)');
  assert.equal(L.fmtDateTime(0), 'nie');
});
test('format: more', () => {
  assert.equal(L.fmtUptime(12600), '3 Std 30 Min');
  assert.equal(L.fmtUptime(720), '12 Min');
  assert.equal(L.rssiQuality('-90'), 'sehr schwach');
  assert.equal(L.rssiQuality('x'), null);
  assert.equal(L.fmtHeap('180000'), '176 kB frei');
  assert.equal(L.fmtAgeShort(30), 'vor 30 s');
  assert.equal(L.fmtAgeShort(1260), 'vor 21 Min');
  assert.equal(L.fmtAgeShort(NaN), null);
  assert.equal(L.tz(), 'Europe/Berlin');
  L.setTimezone('Nicht/Vorhanden');
  assert.equal(L.tz(), 'Europe/Berlin');
  // 2026-11-13 22:40 UTC = 23:40 Berlin
  const e = Date.UTC(2026, 10, 13, 22, 40) / 1000;
  assert.equal(L.fmtDayClock(e), '13.11. 23:40');
  assert.equal(L.dayKey(e), '2026-11-13');
  assert.equal(L.fmtDayTime(e, e + 60), 'heute 23:40 Uhr');
  assert.equal(L.fmtDayTime(e, e + 86400), 'gestern 23:40 Uhr');
  assert.equal(L.fmtDayLabel(e, e + 86400 * 5).startsWith('Freitag'), true);
  assert.equal(L.fmtRelTime(e, e + 30), 'gerade eben');
  assert.equal(L.fmtRelTime(e, e + 600), 'vor 10 min');
  assert.equal(L.fmtRelTime(e, e + 7200), 'vor 2 Std');
});
test('overview rows and recipients fact', () => {
  assert.equal(L.recipientsFact({ total: 6, muted: 1, permanent: 0, overdue: 0 }, { enabled: false }, '').text, '6, 1 stumm');
  assert.equal(L.recipientsFact({ total: 6, muted: 6, permanent: 0, overdue: 0 }, null, '').tone, 'warn');
  assert.equal(L.recipientsFact(null, { enabled: true, label: 'Anna' }, '').text, 'nur Anna (Demo)');
  assert.equal(L.recipientsFact(null, null, 'x').text, 'Liste beschädigt');
  assert.deepEqual(plain(L.keysSummary({ keys: [{ muted: true, mute_permanent: true }, { mute_overdue: true }] })),
    { total: 2, muted: 1, permanent: 1, overdue: 1 });
  assert.equal(L.keysSummary({}), null);
  const rows = L.overviewRows({ status: base, offline: false, stale: false, statusError: null, demo: null, seenAge: 5,
    watchdog: { warn: false, text: 'ok', outside: { warn: false, text: 'ok' } },
    keysSummary: { total: 6, muted: 1, permanent: 0, overdue: 0 }, keysCorrupt: '', alarmFact: { text: 'keiner', tone: '' } });
  assert.deepEqual(plain(rows.map((r) => r.id)), ['box', 'wifi', 'watch', 'keys', 'alarm']);
  assert.equal(rows[0].value, 'online · läuft seit 4 T 4 Std 0 Min');
  assert.equal(rows[1].value, 'gut · -61 dBm');
  assert.equal(rows[2].value, 'Server + NAS aktiv');
  assert.deepEqual(plain(rows.map((r) => r.href)), ['#/einstellungen/box', null, '#/einstellungen/box', '#/empfaenger', '#/verlauf?filter=alarm']);
  const off = L.overviewRows({ status: base, offline: true, stale: false, statusError: null, demo: null, seenAge: 1380,
    watchdog: null, keysSummary: null, keysCorrupt: '', alarmFact: null });
  assert.equal(off[0].value, 'offline seit 23 Min'); assert.equal(off[0].tone, 'crit');
  assert.equal(off[1].tone, 'unknown');
});
test('Hinweis im Browser: Text je Übergang, „wieder in Ordnung“ nur nach einer Störungs-Meldung', () => {
  for (const to of ['offline', 'alarm', 'standing', 'nas', 'delivery']) {
    const r = L.browserAlertFor(to, false);
    assert.equal(r.problem, true, to);
    assert.ok(r.body.length > 10, to);
  }
  assert.ok(L.browserAlertFor('offline', false).body.startsWith('Box offline'));
  assert.ok(L.browserAlertFor('alarm', false).body.startsWith('Alarm läuft'));
  assert.ok(L.browserAlertFor('standing', false).body.startsWith('Alarm ausgelöst'));
  assert.ok(L.browserAlertFor('nas', false).body.startsWith('Server nicht erreichbar'));
  assert.ok(L.browserAlertFor('delivery', false).body.startsWith('Zustellung unvollständig'));
  // Zurück ins Ruhige: nur, wenn vorher eine Störung gemeldet wurde.
  assert.equal(L.browserAlertFor('ok', false), null);
  assert.equal(L.browserAlertFor('hints', false), null);
  const ok = L.browserAlertFor('ok', true);
  assert.equal(ok.problem, false);
  assert.ok(ok.body.startsWith('Wieder in Ordnung'));
  assert.ok(L.browserAlertFor('hints', true).body.startsWith('Wieder in Ordnung'));
  assert.ok(L.browserAlertFor('demo', true).body.includes('Demo-Modus'));
  // Weder Störung noch „in Ordnung“: nichts melden.
  for (const to of ['stuck', 'auth', 'loading', 'irgendwas']) {
    assert.equal(L.browserAlertFor(to, true), null, to);
    assert.equal(L.browserAlertFor(to, false), null, to);
  }
});

// ==== Abschluss-Prüfung des Neubaus ==========================================
test('I1c: Band bei unsicherem Stand – Wortlaut wie im Urteil, rot nach „offline“', () => {
  const at = 1800000000000;
  const clock = L.fmtClockMs(at);
  const band = (o) => L.unsureBand({ authLost: false, alarmInFlight: false, stale: false, statusError: null, offline: false, lastOkMs: at, ...o });
  assert.equal(band({}), null);
  assert.deepEqual(plain(band({ stale: true })), { tone: 'warn', text: `Keine aktuelle Antwort vom Server – angezeigte Werte können veraltet sein (Stand ${clock})` });
  assert.equal(band({ statusError: { kind: 'network' } }).text, `Keine Verbindung zum Server – angezeigte Werte können veraltet sein (Stand ${clock})`);
  assert.equal(band({ statusError: { kind: 'http', status: 500, message: 'x' } }).text, `Der Server meldet einen Fehler (HTTP 500): x – angezeigte Werte können veraltet sein (Stand ${clock})`);
  assert.equal(band({ statusError: { kind: 'timeout' }, alarmInFlight: true }).text, `Keine Status-Antwort, solange der Alarm-Versand läuft – angezeigte Werte können veraltet sein (Stand ${clock})`);
  assert.deepEqual(plain(band({ statusError: { kind: 'network' }, offline: true })), { tone: 'crit', text: `Keine Verbindung zum Server – letzter bekannter Stand (${clock}): Box OFFLINE` });
  // Noch nie eine Antwort: nichts, was veralten könnte.
  assert.equal(band({ statusError: { kind: 'network' }, lastOkMs: 0 }).text, 'Keine Verbindung zum Server – es liegen noch keine Werte vom Server vor');
  // Abgemeldet: nur, solange das Ergebnis eines Alarms stehen bleibt.
  assert.equal(band({ authLost: true }), null);
  assert.match(band({ authLost: true, alarmInFlight: true }).text, /^Abgemeldet – angezeigte Werte werden nicht mehr aktualisiert/);
});

test('I1: Prüfzeilen Empfänger und Letzter Alarm grau, solange unsicher bzw. ihr Abruf scheitert', () => {
  const ctx = { status: base, offline: false, stale: false, statusError: null, demo: null, seenAge: 5,
    watchdog: { warn: false, text: 'ok' }, keysSummary: { total: 6, muted: 0, permanent: 0, overdue: 0 }, keysCorrupt: false,
    alarmFact: { text: 'vor 5 min (14:00 Uhr), Relaisalarm (Melder)', tone: 'crit' }, alarmInfoFailed: false, alarmInfoKnown: true };
  const row = (o, id) => L.overviewRows({ ...ctx, ...o }).find((r) => r.id === id);
  assert.equal(row({}, 'alarm').tone, 'crit');
  assert.equal(row({}, 'keys').tone, '');
  assert.equal(row({ stale: true }, 'alarm').tone, 'unknown');
  assert.equal(row({ stale: true }, 'alarm').value, ctx.alarmFact.text);
  assert.equal(row({ statusError: { kind: 'network' } }, 'keys').tone, 'unknown');
  assert.equal(row({ statusError: { kind: 'network' }, keysCorrupt: true }, 'keys').tone, 'unknown');
  // Nur der Abruf von „Letzter Alarm“ scheitert: grau und gesagt.
  const f = row({ alarmInfoFailed: true }, 'alarm');
  assert.equal(f.tone, 'unknown');
  assert.equal(f.value, `${ctx.alarmFact.text} (nicht aktualisiert)`);
  assert.equal(row({ alarmInfoFailed: true, alarmInfoKnown: false, alarmFact: { text: '…', tone: '' } }, 'alarm').value, 'nicht abrufbar');
  assert.equal(row({ alarmInfoFailed: true }, 'keys').tone, '');
  // Abgemeldet (Ergebnis bleibt stehen): Abfragen ruhen - alles grau.
  for (const id of ['box', 'wifi', 'watch', 'keys', 'alarm']) assert.equal(row({ authLost: true }, id).tone, 'unknown', id);
  assert.ok(L.boxRows(base, { authLost: true }).every((r) => r.tone === 'unknown'));
});

test('Prüf-Lauf: Grenze aus check_interval_s (2 × Abstand + 5 min), sonst 15 min', () => {
  const w = (info, age) => L.watchdogState({ configured: true, last_run: 1000, ...info }, 1000 + age);
  // Ohne Feld: 900 s → Warnung erst nach 2100 s.
  assert.equal(w({}, 2100).warn, false);
  assert.equal(w({}, 2101).warn, true);
  assert.equal(w({}, 10).intervalS, 900);
  // 60 s Abstand → nach 420 s.
  assert.equal(w({ check_interval_s: 60 }, 420).warn, false);
  assert.equal(w({ check_interval_s: 60 }, 421).warn, true);
  // 1 h Abstand: 2 h ohne Lauf sind noch normal.
  assert.equal(w({ check_interval_s: 3600 }, 7200).warn, false);
  // 0 = selbsttätige Läufe abgeschaltet: Warnung wie beim Standard, der Hilfetext sagt es.
  assert.equal(w({ check_interval_s: 0 }, 10).intervalS, 0);
  assert.equal(w({ check_interval_s: 0 }, 2100).warn, false);
  assert.equal(w({ check_interval_s: 0 }, 2101).warn, true);
  // Unbrauchbare Werte: Standard.
  assert.equal(w({ check_interval_s: 'x' }, 10).intervalS, 900);
  // Hilfetext der Prüfzeile nennt den tatsächlichen Abstand.
  const tip = (info) => L.boxRows({}, { offline: false, watchdog: L.watchdogState({ configured: true, last_run: 1000, ...info }, 1010) })
    .find((r) => r.id === 'watchdog').tip;
  assert.match(tip({}), /prüft alle 15 Minuten,/);
  assert.match(tip({ check_interval_s: 60 }), /prüft alle 1 Minute,/);
  assert.match(tip({ check_interval_s: 90 }), /prüft alle 90 Sekunden,/);
  assert.match(tip({ check_interval_s: 0 }), /selbsttätigen Läufe des Wächters auf dem Server sind in seiner Konfiguration abgeschaltet – er prüft nur auf Befehl/);
  assert.doesNotMatch(tip({ check_interval_s: 0 }), /alle \d+/);
  assert.match(L.boxRows({}, { offline: false, watchdog: null }).find((r) => r.id === 'watchdog').tip, /prüft alle 15 Minuten,/);
  // Bark-Versand gescheitert: kein „cURL“ mehr im Text.
  const failed = L.watchdogState({ configured: true, last_run: 1000, last_send_failed_at: 900, last_send_ok_at: 800 }, 1100).text;
  assert.match(failed, /Status-Key und Verbindung zu Bark prüfen$/);
  assert.doesNotMatch(failed, /cURL/);
});

test('Prüfliste: Empfängerliste nicht aktualisiert → grau mit Zusatz', () => {
  const row = (o) => L.overviewRows({ status: base, offline: false, stale: false, statusError: null, demo: null, seenAge: 5,
    watchdog: null, keysSummary: { total: 3, muted: 0, permanent: 0, overdue: 0 }, keysCorrupt: false, alarmFact: { text: 'keiner', tone: '' }, ...o })
    .find((r) => r.id === 'keys');
  assert.deepEqual(plain(row({})), { id: 'keys', label: 'Empfänger', value: '3, alle laut', tone: '', href: '#/empfaenger' });
  assert.equal(row({ keysFailed: true }).value, '3, alle laut (nicht aktualisiert)');
  assert.equal(row({ keysFailed: true }).tone, 'unknown');
  // Beschädigt bleibt beschädigt (rot), noch nie geladen bleibt „nicht abrufbar“.
  assert.equal(row({ keysFailed: true, keysCorrupt: true, keysSummary: null }).value, 'Liste beschädigt');
  assert.equal(row({ keysFailed: true, keysError: true, keysSummary: null }).value, 'nicht abrufbar');
});

test('Box-Details: verworfene Auslösungen nur, wenn es welche gab - grau, kein Hinweis', () => {
  const row = (status) => L.boxRows(status, { offline: false, watchdog: null }).find((r) => r.id === 'suppressed');
  assert.equal(row({ ...base }), undefined);                       // ältere Firmware: kein Feld
  assert.equal(row({ ...base, suppressed_count: '0' }), undefined);
  const r = row({ ...base, suppressed_count: '3' });
  assert.equal(r.label, 'Verworfene Auslösungen (Sperrzeit)');
  assert.equal(r.value, '3');
  assert.equal(r.tone, 'unknown');
  assert.equal(r.group, 'Alarmkette');
  const h = L.collectHints({ status: { ...base, suppressed_count: '12' }, offline: false, stale: false, watchdog: null,
    keysSummary: null, keysCorrupt: '', demoOn: false, deviceHint: '', mismatchMs: 0, readOnly: false });
  assert.deepEqual(plain(h), []);
});

test('Passkeys: Datum, Zeilen der Liste, Anzahl in „Passkeys“', () => {
  // 2026-12-07 10:15 UTC = 11:15 Berlin; 23:30 UTC = 00:30 am Folgetag in Berlin.
  const e = Date.UTC(2026, 11, 7, 10, 15) / 1000;
  assert.equal(L.fmtDate(e), '07.12.2026');
  assert.equal(L.fmtDate(Date.UTC(2026, 11, 7, 23, 30) / 1000), '08.12.2026');
  assert.deepEqual(plain(L.passkeyDates({ created_at: e, last_used_at: e }, e + 60)),
    { created: 'angelegt am 07.12.2026', used: 'zuletzt benutzt heute 11:15 Uhr' });
  assert.equal(L.passkeyDates({ created_at: e, last_used_at: e }, e + 86400).used, 'zuletzt benutzt gestern 11:15 Uhr');
  assert.equal(L.passkeyDates({ created_at: e, last_used_at: e }, e + 3 * 86400).used, 'zuletzt benutzt 07.12. 11:15 Uhr');
  assert.deepEqual(plain(L.passkeyDates({ created_at: 0, last_used_at: 0 }, e)),
    { created: 'angelegt: unbekannt', used: 'noch nie benutzt' });
  assert.deepEqual(plain(L.passkeyDates({}, e)), { created: 'angelegt: unbekannt', used: 'noch nie benutzt' });

  const two = [{ id: 'a' }, { id: 'b' }];
  assert.deepEqual(plain(L.passkeyCount({ list: null, enabled: null, error: '' })), { text: '…', tone: '' });
  assert.deepEqual(plain(L.passkeyCount({ list: null, enabled: null, error: 'x' })), { text: 'nicht geladen', tone: 'unknown' });
  assert.deepEqual(plain(L.passkeyCount({ list: two, enabled: true, error: '' })), { text: '2', tone: '' });
  assert.deepEqual(plain(L.passkeyCount({ list: [], enabled: true, error: '' })), { text: '0', tone: '' });
  // Nachladen gescheitert: der alte Stand grau, nie wie ein frischer Wert.
  assert.deepEqual(plain(L.passkeyCount({ list: two, enabled: true, error: 'x' })), { text: '2 (nicht aktualisiert)', tone: 'unknown' });
  assert.deepEqual(plain(L.passkeyCount({ list: [], enabled: false, error: '' })), { text: 'aus', tone: '' });
  // „aus“ von früher, Nachladen gescheitert: ebenso grau.
  assert.deepEqual(plain(L.passkeyCount({ list: [], enabled: false, error: 'x' })), { text: 'aus (nicht aktualisiert)', tone: 'unknown' });
  assert.deepEqual(plain(L.passkeyCount(null)), { text: '…', tone: '' });
});
