import test from 'node:test';
import assert from 'node:assert/strict';
import { loadScripts } from './helpers.mjs';

const L = loadScripts(['web/assets/app/logic.js']).FW.logic;

test('every known log event has a text', () => {
  for (const ev of ['created','delivered','acked','expired','cancelled','late_ack','demo_enabled','demo_disabled','demo_repaired',
    'key_added','key_removed','key_muted','key_unmuted','key_mute_volume','key_mute_permanent','key_test','notify_changed',
    'nas_alarm_started','false_alarm_started','nas_alarm','false_alarm','relay_alarm','box_offline','box_recovered','box_restart',
    'nas_web_failed','nas_web_recovered','watcher_silent','watcher_recovered','key_renamed','key_replaced','key_phone_changed','key_token_renewed','setting_changed',
    'state_rewound','send_interrupted','passkey_added','passkey_removed'])
    assert.notEqual(L.describeLogEntry({ event: ev, label: 'A', old_label: 'B', id: 1, type: 'TEST' }).text, ev);
  assert.equal(L.describeLogEntry({ event: 'relay_alarm', source: 'relay', info: '[13.11. 21:42] x' }).tone, 'alarm');
  assert.ok(L.logMatches({ event: 'key_added', label: 'Anna', key: 'ab…cd' }, 'anna'));
});

test('new events', () => {
  const d = (o) => L.describeLogEntry(o);
  assert.equal(d({ event: 'key_renamed', label: 'Neu', old_label: 'Alt', by: 'josh' }).text, 'Empfänger "Alt" umbenannt in "Neu" – von josh');
  assert.equal(d({ event: 'key_replaced', label: 'A', old_key: 'ab…cd', key: 'ef…gh' }).text, 'Bark-Key von "A" ersetzt (ab…cd → ef…gh)');
  assert.equal(d({ event: 'key_phone_changed', label: 'A', by: 'x' }).text, 'Telefonnummer von "A" geändert – von x');
  assert.equal(d({ event: 'key_token_renewed', label: 'A', by: 'x' }).text, 'Neue Kurzbefehl-Links für "A" erzeugt (die alten gelten nicht mehr) – von x');
  assert.equal(d({ event: 'setting_changed', label: 'Ruhezeit', value: 'aus', by: 'x' }).text, 'Einstellung „Ruhezeit“: aus – von x');
});

// Passkeys (Passkey-Spec §11): wer, welches Konto, welcher Name.
test('Passkey angelegt und entfernt', () => {
  const d = (o) => L.describeLogEntry(o);
  const added = d({ event: 'passkey_added', by: 'admin', account: 'admin', label: 'iPhone', credential: 'AbCdEf…' });
  assert.equal(added.text, 'Passkey „iPhone“ für Admin angelegt (von admin)');
  assert.equal(added.icon, 'add');
  assert.equal(d({ event: 'passkey_added', by: 'leser', account: 'readonly', label: 'Handy' }).text,
    'Passkey „Handy“ für das Lese-Konto angelegt (von leser)');
  const removed = d({ event: 'passkey_removed', by: 'admin', account: 'readonly', label: 'iPhone', credential: 'AbCdEf…' });
  assert.equal(removed.text, 'Passkey „iPhone“ des Lese-Kontos entfernt (von admin)');
  assert.equal(removed.icon, 'remove');
  assert.equal(d({ event: 'passkey_removed', by: 'admin', account: 'admin', label: 'PC' }).text,
    'Passkey „PC“ des Admins entfernt (von admin)');
  assert.ok(L.logMatches({ event: 'passkey_added', account: 'admin', label: 'iPhone', by: 'admin' }, 'iphone'));
  // Seit der Sicherheits-Durchsicht mit der Adresse des Absenders.
  assert.equal(d({ event: 'passkey_added', by: 'leser', ip: '198.51.100.7', account: 'readonly', label: 'Handy' }).text,
    'Passkey „Handy“ für das Lese-Konto angelegt (von leser, 198.51.100.7)');
  assert.equal(d({ event: 'passkey_removed', by: 'admin', ip: '2001:db8::1', account: 'readonly', label: 'Handy' }).text,
    'Passkey „Handy“ des Lese-Kontos entfernt (von admin, 2001:db8::1)');
  assert.ok(L.logMatches({ event: 'passkey_added', account: 'readonly', label: 'Handy', by: 'leser', ip: '198.51.100.7' }, '198.51.100.7'));
});

// Zwei Ereignisse schreibt nur der Go-Server (die Texte stimmen für beide
// Fassungen: PHP schreibt sie nie).
test('Go-Ereignisse: Rücksprung und unterbrochener Versand', () => {
  const d = (o) => L.describeLogEntry(o);
  const rew = d({ event: 'state_rewound', by: 'system', source: 'restore' });
  assert.equal(rew.text, 'Server: Stand zurückgesetzt – die letzte Änderung kann fehlen');
  assert.equal(rew.tone, 'warn');
  assert.equal(d({ event: 'state_rewound', source: 'prev' }).text, rew.text);
  const alarm = d({ event: 'send_interrupted', kind: 'nas_alarm', started_at: 100, demo: false });
  assert.equal(alarm.text, 'Versand unterbrochen (Neustart des Servers) – Ergebnis unbekannt');
  assert.equal(alarm.tone, 'warn');
  assert.equal(alarm.icon, 'alarm');
  assert.equal(d({ event: 'send_interrupted', kind: 'false_alarm', started_at: 100 }).icon, 'clear');
  assert.ok(L.logMatches({ event: 'send_interrupted', kind: 'nas_alarm' }, 'unterbrochen'));
});

// „Letzter Alarm“ der Übersicht: Ein Versand, der beim Neustart des Servers
// lief (send_interrupted, nennt started_at seines „gestartet“), heißt dort
// „unterbrochen – Ergebnis unbekannt“ statt „Ergebnis offen“.
test('Letzter Alarm: unterbrochener Versand', () => {
  const now = 1800000000;
  const started = now - 600;
  const info = L.deriveAlarmInfo([
    { event: 'send_interrupted', at: now - 60, kind: 'nas_alarm', started_at: started, demo: false },
    { event: 'nas_alarm_started', at: started, by: 'x', resend: 0, demo: false }]);
  assert.equal(info.kind, 'manual_interrupted');
  assert.equal(info.at, started);
  const f = L.alarmFact(info, null, now);
  assert.match(f.text, /^vor 10 min \(.*Uhr\), manueller Alarm – unterbrochen \(Neustart des Servers\), Ergebnis unbekannt$/);
  assert.equal(f.tone, 'crit');
  const demo = L.deriveAlarmInfo([
    { event: 'send_interrupted', at: now - 60, kind: 'nas_alarm', started_at: started, demo: true },
    { event: 'nas_alarm_started', at: started, demo: true }]);
  assert.equal(demo.kind, 'manual_demo_interrupted');
  assert.match(L.alarmFact(demo, null, now).text, /Demo-Alarm \(Dashboard\) – unterbrochen \(Neustart des Servers\), Ergebnis unbekannt$/);
  // Ein anderes, abgeschlossenes "gestartet" bleibt, was es war.
  assert.equal(L.deriveAlarmInfo([
    { event: 'send_interrupted', at: now - 60, kind: 'nas_alarm', started_at: started - 5 },
    { event: 'nas_alarm_started', at: started }]).kind, 'manual_open');

  // Eine unterbrochene Entwarnung nach dem Alarm: Ergebnis unbekannt, nie
  // „gesendet“ – und die Zeile bleibt rot.
  const cleared = L.deriveAlarmInfo([
    { event: 'send_interrupted', at: now - 30, kind: 'false_alarm', started_at: now - 120, demo: false },
    { event: 'false_alarm_started', at: now - 120, demo: false },
    { event: 'nas_alarm', at: started, ok: true, demo: false }]);
  assert.equal(cleared.kind, 'manual');
  assert.equal(cleared.clearedAt, now - 120);
  assert.equal(cleared.clearedOk, false);
  assert.equal(cleared.clearedUnknown, true);
  const g = L.alarmFact(cleared, null, now);
  assert.match(g.text, /\. Entwarnung um .* Uhr – unterbrochen, Ergebnis unbekannt$/);
  assert.equal(g.tone, 'crit');
  // Eine unterbrochene Demo-Entwarnung entwarnt keinen echten Alarm.
  assert.equal(L.deriveAlarmInfo([
    { event: 'send_interrupted', at: now - 30, kind: 'false_alarm', started_at: now - 120, demo: true },
    { event: 'false_alarm_started', at: now - 120, demo: true },
    { event: 'relay_alarm', at: started }]).clearedAt, undefined);
});

test('texts, tones, icons ported from app.js', () => {
  const d = (o) => L.describeLogEntry(o);
  assert.equal(d({ event: 'acked', id: 3, type: 'TEST', result: 'executed', message: 'real alarm started' }).text, 'Befehl #3 TEST bestätigt: ausgeführt (Alarm gestartet)');
  assert.equal(d({ event: 'key_muted', label: 'A', source: 'shortcut' }).text, 'Empfänger "A" stummgeschaltet (Arbeitsmodus, Alarme mit Stumm-Lautstärke) – per Kurzbefehl-Link');
  assert.equal(d({ event: 'key_unmuted', label: 'A', source: 'auto' }).text, 'Empfänger "A" wieder laut geschaltet – automatisch (Zeitlimit erreicht)');
  assert.equal(d({ event: 'key_mute_volume', label: 'A', volume: 0 }).text, 'Stumm-Lautstärke für "A" auf 0 (lautlos) gestellt');
  assert.equal(d({ event: 'nas_alarm_started', resend: 2, demo: true, by: 'x' }).text, 'REAL ALARM: Nachsendung an 2 Empfänger gestartet (DEMO-MODUS) – von x');
  assert.equal(d({ event: 'nas_alarm_started' }).tone, 'alarm');
  assert.equal(d({ event: 'false_alarm' }).tone, 'warn');
  assert.equal(d({ event: 'relay_alarm', source: 'remote', info: '[13.11. 21:42] x' }).text, 'DEMO-Alarm über die Box ausgelöst (Dashboard-Befehl) (von der Box erkannt: 13.11. 21:42)');
  assert.equal(d({ event: 'box_restart', reason: 'task_wdt' }).text, 'Box neu gestartet – Grund: WATCHDOG-Reset (Task)');
  assert.equal(d({ event: 'notify_changed', key: 'enabled', label: 'L', value: 'abgeschaltet' }).tone, 'warn');
  assert.equal(d({ event: 'cancelled', id: 1, type: 'ALARM', message: 'x' }).tone, 'warn');
  assert.equal(d({ event: 'box_recovered', minutes: 4 }).tone, 'ok');
  assert.equal(d({ event: 'key_mute_permanent', label: 'A', permanent: false }).text, 'Dauerhafte Stummschaltung für "A" beendet (läuft wieder automatisch aus)');
  assert.equal(d({ event: 'unknown_thing' }).text, 'unknown_thing');
  assert.equal(d({ event: 'nas_alarm', message: 'm' }).icon, 'alarm');
  assert.equal(d({ event: 'key_test', ok: false, label: 'A' }).tone, 'warn');
});

test('log constants and filter', () => {
  assert.deepEqual(Array.from(L.LOG_FILTERS), ['all', 'alarm', 'keys', 'system']);
  assert.equal(L.LOG_STEP, 25); assert.equal(L.LOG_MAX, 100);
  assert.equal(L.LOG_EMPTY.alarm, 'Keine Alarme im Verlauf.');
  assert.equal(L.logMatches({ event: 'box_offline', minutes: 20 }, ''), true);
  assert.equal(L.logMatches({ event: 'box_offline', minutes: 20 }, 'OFFLINE'), true);
  assert.equal(L.logMatches({ event: 'box_offline', minutes: 20 }, 'nix'), false);
  assert.equal(L.failReason({ http: 0 }), 'keine Verbindung/Timeout');
  assert.equal(L.failReason({ http: 502 }), 'HTTP 502');
});

test('failReason nennt den Grund des Servers (err), z.B. die Probe-Sperre', () => {
  assert.equal(L.failReason({ http: 0, err: 'Probe-Sperre: nicht gesendet' }), 'Probe-Sperre: nicht gesendet');
  assert.equal(L.failReason({ http: 0, err: 'Zeitüberschreitung' }), 'Zeitüberschreitung');
  assert.equal(L.failReason({ http: 0, err: '' }), 'keine Verbindung/Timeout');
  assert.equal(L.failReason({ http: 500, err: 'x' }), 'HTTP 500 (x)');
  assert.equal(L.failReason({ http: 0, err: 'a'.repeat(300) }).length, 160);
  // Im Ergebnis eines Versands steht er bei den nicht Erreichten.
  const r = L.buildUnreached(null, 'alarm', { results: [{ id: 3, label: 'C', ok: false, http: 0, err: 'Probe-Sperre: nicht gesendet' }] }, null, 1);
  assert.equal(r.unreached.entries[0].reason, 'Probe-Sperre: nicht gesendet');
});
