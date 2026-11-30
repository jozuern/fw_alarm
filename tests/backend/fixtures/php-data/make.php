<?php
// Erzeugt den künstlichen PHP-Datenordner für die Übernahme (fw-alarm
// import-php, Aufgabe 27) – mit den Schreibfunktionen der PHP-Fassung selbst
// (write_json_file aus nas_dashboard/lib/common.php: Guard-Zeile, Einrückung,
// Maskierung genau wie im Betrieb). Alles ist erfunden: Keys, Tokens, Namen,
// Hashes (Passwörter "erfunden-admin"/"erfunden-leser", Tokens
// "erfunden-maschine"/"erfunden-waechter").
//
// Aufruf im Repo:  php tests/backend/fixtures/php-data/make.php
// Schreibt data/ und config.json neben diese Datei (vorher data/ leeren).
// Bewusst mit Einträgen aus jeder Zeit: ohne mute_token, ohne muted_at,
// muted als 1, mute_volume als Text, ohne mute_permanent, ids als Text,
// Verlaufszeilen von vor 11/2026 (ohne "demo", Text "DEMO-MODUS …") und eine
// abgerissene Zeile.
declare(strict_types=1);

require __DIR__ . '/../../../../nas_dashboard/lib/common.php';

$dir = __DIR__ . '/data';
if (!is_dir($dir)) {
    mkdir($dir, 0700, true);
}
foreach (glob($dir . '/*') ?: [] as $old) {
    unlink($old);
}

// Fester Zeitpunkt: 20.11.2026 09:00 Europe/Berlin – die Tests rechnen mit
// diesem "jetzt".
const T = 1795161600;

function put(string $dir, string $name, array $data): void
{
    if (!write_json_file($dir . '/' . $name . '.php', $data)) {
        fwrite(STDERR, "nicht schreibbar: $name\n");
        exit(1);
    }
}

function log_line(array $entry): string
{
    // Wie append_command_log(): JSON ohne Einrückung, Zeilenende "\n".
    return json_encode($entry, JSON_UNESCAPED_SLASHES | JSON_INVALID_UTF8_SUBSTITUTE) . "\n";
}

// ---- Empfängerliste ---------------------------------------------------------
put($dir, 'alarm_keys.json', [
    'next_id' => 8,
    'version' => 12,
    'keys' => [
        // heutiger Eintrag, vollständig
        ['id' => 1, 'key' => 'annakey0001erfunden', 'label' => 'Anna Probe', 'added_at' => T - 90 * 86400,
            'muted' => false, 'muted_at' => 0, 'mute_volume' => 0, 'mute_permanent' => false,
            'mute_token' => 'tokanna00001', 'phone' => '0171 0000001'],
        // aus der Zeit vor den Tokens und vor muted_at; Lautstärke über 10
        ['id' => 2, 'key' => 'bertkey0002erfunden', 'label' => 'Bert Beispiel', 'added_at' => T - 400 * 86400,
            'muted' => false, 'mute_volume' => 11],
        // stumm als 1, Lautstärke als Text, ohne mute_permanent
        ['id' => 4, 'key' => 'carlakey0004erfunden', 'label' => 'Carla Muster', 'added_at' => T - 200 * 86400,
            'muted' => 1, 'muted_at' => T - 3600, 'mute_volume' => '3', 'mute_token' => 'tokcarla0004'],
        // dauerhaft stumm
        ['id' => 5, 'key' => 'dieterkey0005erfunden', 'label' => 'Dieter Dauer', 'added_at' => T - 150 * 86400,
            'muted' => true, 'muted_at' => T - 10 * 86400, 'mute_volume' => 2, 'mute_permanent' => true,
            'mute_token' => 'tokdieter005', 'phone' => '+49 (0)30 000005'],
        // von Hand nachgetragen: id und Zeitpunkt als Text, Leerraum um den Key
        ['id' => '7', 'key' => ' emil_key-0007erfunden ', 'label' => 'Emil Ümlaut-Test', 'added_at' => (string)(T - 30 * 86400),
            'muted' => false, 'muted_at' => 0, 'mute_volume' => 0, 'mute_permanent' => false,
            'mute_token' => 'tok_emil-0007'],
    ],
]);
// Vorige Fassung (backup_then_write) – gilt nur, wenn die Liste kaputt ist.
put($dir, 'alarm_keys.json.bak', [
    'next_id' => 7,
    'version' => 11,
    'keys' => [
        ['id' => 1, 'key' => 'annakey0001erfunden', 'label' => 'Anna Probe', 'added_at' => T - 90 * 86400,
            'muted' => false, 'muted_at' => 0, 'mute_volume' => 0, 'mute_permanent' => false,
            'mute_token' => 'tokanna00001'],
        ['id' => 2, 'key' => 'bertkey0002erfunden', 'label' => 'Bert Beispiel', 'added_at' => T - 400 * 86400,
            'muted' => false],
        ['id' => 4, 'key' => 'carlakey0004erfunden', 'label' => 'Carla Muster', 'added_at' => T - 200 * 86400,
            'muted' => false, 'muted_at' => 0, 'mute_volume' => 3, 'mute_token' => 'tokcarla0004'],
        ['id' => 5, 'key' => 'dieterkey0005erfunden', 'label' => 'Dieter Dauer', 'added_at' => T - 150 * 86400,
            'muted' => true, 'muted_at' => T - 10 * 86400, 'mute_volume' => 2, 'mute_permanent' => true,
            'mute_token' => 'tokdieter005'],
    ],
]);
// Hochwassermarken über den Nummern der Liste
put($dir, 'alarm_keys_version.json', ['high_water' => 13, 'next_id' => 9]);

// ---- Demo, Einstellungen, Meldungen -----------------------------------------
put($dir, 'demo_mode.json', ['enabled' => false, 'changed_at' => T - 5 * 86400, 'by' => 'admin']);
put($dir, 'demo_mode.json.bak', ['enabled' => true, 'key_id' => 1, 'key' => 'annakey0001erfunden',
    'label' => 'Anna Probe', 'changed_at' => T - 6 * 86400, 'by' => 'admin']);
put($dir, 'app_settings.json', ['mute_max_seconds' => 14400]);
// So speichert notify_set: Zahlen und Wahrheitswerte; "global" leer als [].
put($dir, 'notify_settings.json', [
    'global' => [],
    'types' => [
        'box_offline' => ['enabled' => true, 'level' => 'timeSensitive', 'offline_after_s' => 900, 'repeat_hours' => 6],
        'nas_web' => ['enabled' => 1, 'recovery' => 0],
        'login_success' => ['enabled' => '1', 'who' => 'admin'],
        'weekly_report' => ['enabled' => false, 'weekday' => 5, 'hour' => 7],
        'mute_changed' => ['enabled' => '0'],
        // ein Wert, den es nicht (mehr) gibt, und eine unbekannte Art
        'box_restart' => ['enabled' => true, 'scope' => 'all', 'level' => 'laut'],
        'alte_art' => ['enabled' => true],
    ],
]);

// ---- Befehle -----------------------------------------------------------------
put($dir, 'command_state.json', [
    'next_id' => 8,
    'current' => ['id' => 7, 'type' => 'TEST', 'state' => 'delivered', 'created_at' => T - 600,
        'created_by' => 'admin', 'delivered_at' => T - 590, 'delivered_to' => 'fw-box-1'],
    'recent_types' => ['5' => 'TEST', '6' => 'ALARM', '7' => 'TEST'],
]);

// ---- Box, Boards, Alarme, Außen-Wächter, Wächter ------------------------------
// Letzter Push der Box im Betrieb (ältere Firmware: ohne core, alarm_seq …).
put($dir, 'latest_status.json', [
    'device_id' => 'fw-box-1', 'fw_build' => 'main-2026-11-01', 'uptime_s' => '360000',
    'wifi' => 'up', 'rssi' => '-61', 'ip' => '192.168.1.50', 'relay' => 'open', 'cooldown' => '0',
    'waiting_for_release' => '0', 'alarm_pending' => '0', 'isr_latched' => '0', 'key_progress' => '5/5',
    'last_alarm' => '20.11. 08:12', 'last_heartbeat' => '20.11. 07:00', 'heartbeat_ok' => '1',
    'stuck_warned' => '0', 'ack_pending' => '0', 'keys_count' => '5', 'keys_version' => '14',
    'keys_muted' => '2', 'reset_reason' => 'poweron', 'free_heap' => '180000',
    'seen_at' => T - 30, 'remote_addr' => '127.0.0.1', 'via_bridge' => '1',
]);
// Kennungen, die wie Zahlen aussehen, werden in PHP zu int-Schlüsseln.
put($dir, 'alarm_seen.json', [
    'fw-box-1' => ['last_alarm' => '20.11. 08:12', 'alarm_seq' => '', 'at' => T - 2900],
    4711 => ['last_alarm' => 'nie', 'alarm_seq' => '0', 'at' => T - 6 * 86400],
]);
put($dir, 'devices_seen.json', [
    'fw-box-1' => ['seen_at' => T - 30, 'fw_build' => 'main-2026-11-01'],
    4711 => ['seen_at' => T - 6 * 86400, 'fw_build' => 'bastel'],
]);
put($dir, 'watcher_seen.json', ['seen_at' => T - 120, 'bark_failed_at' => 0]);
// Jeder Schlüssel, den der Wächter je schrieb (watcher_unknown_at liest die
// Übernahme bewusst nicht).
put($dir, 'watchdog_state.json', [
    'last_run_at' => T - 300,
    'offline_notified' => false, 'offline_since' => 0, 'offline_seen_at' => T - 8 * 86400,
    'offline_reminded_at' => 0, 'offline_push_pending' => false,
    'web_fail_count' => 0, 'web_fail_since' => 0, 'web_fail_notified_at' => T - 20 * 86400,
    'web_push_pending' => false,
    'watcher_watch_since' => T - 30 * 86400, 'watcher_silent_seen_at' => 0, 'watcher_notified_at' => 0,
    'watcher_push_pending' => false, 'watcher_unknown_at' => 0,
    'demo_reminded_at' => T - 6 * 86400 + 14400, 'demo_reminded_for' => T - 6 * 86400,
    'mute_reminded_at' => T - 3 * 3600, 'permanent_mute_reminded_at' => T - 2 * 86400,
    'health_bad_runs' => 0, 'health_notified_at' => 0, 'weekly_report_at' => T - 4 * 86400,
    'last_send_ok_at' => T - 3 * 3600, 'last_send_failed_at' => 0,
]);

// ---- Was nicht übernommen wird -------------------------------------------------
put($dir, 'login_throttle.json', []);
put($dir, 'mute_throttle.json', ['192.0.2.7' => ['count' => 2, 'first_at' => T - 100]]);
put($dir, 'log_cache.json', ['alarm' => ['size' => 1, 'mtime' => T, 'entries' => []]]);
foreach (['keys', 'command', 'status', 'log', 'notify', 'settings', 'watchdog'] as $lock) {
    file_put_contents($dir . '/' . $lock . '.lock.php', '');
}

// ---- Verlauf ---------------------------------------------------------------
$cmd = static fn(int $id, string $type, string $state, int $at, array $more = []): array =>
    array_merge(['id' => $id, 'type' => $type, 'state' => $state, 'created_at' => $at, 'created_by' => 'admin'], $more);
$old = DATA_FILE_GUARD;
$a = T - 40 * 86400;
// vor 11/2026: Alarm-Einträge ohne "demo", Demo am Text "DEMO-MODUS" erkennbar
$old .= log_line(['event' => 'created', 'command' => $cmd(3, 'TEST', 'pending', $a), 'log_at' => $a]);
$old .= log_line(['event' => 'delivered', 'command' => $cmd(3, 'TEST', 'delivered', $a, ['delivered_at' => $a + 5, 'delivered_to' => 'fw-box-1']), 'log_at' => $a + 5]);
$old .= log_line(['event' => 'acked', 'command' => $cmd(3, 'TEST', 'acked', $a, ['delivered_at' => $a + 5, 'delivered_to' => 'fw-box-1', 'acked_at' => $a + 9, 'ack_result' => 'executed', 'ack_message' => '', 'acked_by' => 'fw-box-1']), 'log_at' => $a + 9]);
$old .= log_line(['event' => 'demo_enabled', 'by' => 'admin', 'label' => 'Anna Probe', 'log_at' => $a + 60]);
$old .= log_line(['event' => 'nas_alarm_started', 'by' => 'admin', 'log_at' => $a + 120]);
$old .= log_line(['event' => 'nas_alarm', 'by' => 'admin', 'ok' => true,
    'message' => 'DEMO-MODUS: Alarm an 1 von 1 Empfaengern gesendet.',
    'results' => [['key' => 'anna...', 'ok' => true, 'code' => 200]], 'log_at' => $a + 121]);
$old .= log_line(['event' => 'demo_disabled', 'by' => 'admin', 'label' => 'Anna Probe', 'log_at' => $a + 300]);
$old .= log_line(['event' => 'demo_repaired', 'log_at' => $a + 400]);
$old .= log_line(['event' => 'key_added', 'by' => 'admin', 'label' => 'Emil Ümlaut-Test', 'key' => 'emil...', 'log_at' => $a + 500]);
$old .= log_line(['event' => 'key_removed', 'by' => 'admin', 'label' => 'Fritz Weg', 'key' => 'frit...', 'log_at' => $a + 600]);
$old .= '{"event":"key_muted","by":"Kurzbefehl","label":"Carla Mus' . "\n";   // abgerissen
$old .= log_line(['event' => 'key_muted', 'by' => 'Kurzbefehl', 'label' => 'Carla Muster', 'key' => 'carl...', 'source' => 'link', 'log_at' => $a + 700]);
$old .= log_line(['event' => 'key_unmuted', 'by' => 'Sicherheitsnetz', 'label' => 'Carla Muster', 'key' => 'carl...', 'source' => 'auto', 'log_at' => $a + 800]);
$old .= log_line(['event' => 'relay_alarm', 'device_id' => 'fw-box-1', 'info' => '01.10. 14:03', 'log_at' => $a + 900]);
$old .= log_line(['event' => 'box_offline', 'log_at' => $a + 1000]);
$old .= log_line(['event' => 'box_recovered', 'log_at' => $a + 1500]);
$old .= log_line(['event' => 'expired', 'command' => $cmd(4, 'TEST', 'expired', $a + 2000, ['expired_at' => $a + 2400]), 'log_at' => $a + 2400]);
file_put_contents($dir . '/commands.log.1.php', $old);

$b = T - 3 * 86400;
$cur = DATA_FILE_GUARD;
$cur .= log_line(['event' => 'created', 'command' => $cmd(5, 'TEST', 'pending', $b), 'log_at' => $b]);
$cur .= log_line(['event' => 'cancelled', 'command' => $cmd(5, 'TEST', 'cancelled', $b, ['cancelled_at' => $b + 30, 'cancelled_by' => 'admin']), 'log_at' => $b + 30]);
$cur .= log_line(['event' => 'created', 'command' => $cmd(6, 'ALARM', 'pending', $b + 100, ['demo_changed_at' => $b - 50]), 'log_at' => $b + 100]);
$cur .= log_line(['event' => 'late_ack', 'id' => 6, 'result' => 'executed', 'type' => 'ALARM', 'log_at' => $b + 200]);
$cur .= log_line(['event' => 'key_renamed', 'by' => 'admin', 'label' => 'Carla Muster', 'old_label' => 'Carla', 'key' => 'carl...', 'log_at' => $b + 300]);
$cur .= log_line(['event' => 'key_replaced', 'by' => 'admin', 'label' => 'Bert Beispiel', 'key' => 'bert...', 'old_key' => 'bxyz...', 'log_at' => $b + 400]);
$cur .= log_line(['event' => 'key_phone_changed', 'by' => 'admin', 'label' => 'Anna Probe', 'log_at' => $b + 500]);
$cur .= log_line(['event' => 'key_token_renewed', 'by' => 'admin', 'label' => 'Anna Probe', 'log_at' => $b + 600]);
$cur .= log_line(['event' => 'key_mute_volume', 'by' => 'admin', 'label' => 'Dieter Dauer', 'volume' => 2, 'log_at' => $b + 700]);
$cur .= log_line(['event' => 'key_mute_permanent', 'by' => 'admin', 'label' => 'Dieter Dauer', 'permanent' => true, 'source' => 'dashboard', 'log_at' => $b + 800]);
$cur .= log_line(['event' => 'key_test', 'by' => 'admin', 'label' => 'Emil Ümlaut-Test', 'ok' => true, 'log_at' => $b + 900]);
$cur .= log_line(['event' => 'notify_changed', 'by' => 'admin', 'type' => 'box_offline', 'key' => 'level', 'label' => 'Box offline / wieder online', 'value' => 'timeSensitive', 'log_at' => $b + 1000]);
$cur .= log_line(['event' => 'setting_changed', 'by' => 'admin', 'key' => 'mute_max_seconds', 'value' => 14400, 'log_at' => $b + 1100]);
$cur .= log_line(['event' => 'box_restart', 'device_id' => 'fw-box-1', 'reason' => 'task_wdt', 'log_at' => $b + 1200]);
$cur .= log_line(['event' => 'nas_alarm_started', 'by' => 'admin', 'demo' => false, 'log_at' => $b + 1300]);
$cur .= log_line(['event' => 'nas_alarm', 'by' => 'admin', 'ok' => true, 'demo' => false,
    'message' => 'Alarm an 5 von 5 Empfaengern gesendet.', 'results' => [], 'log_at' => $b + 1301]);
$cur .= log_line(['event' => 'false_alarm_started', 'by' => 'admin', 'demo' => false, 'log_at' => $b + 1400]);
$cur .= log_line(['event' => 'false_alarm', 'by' => 'admin', 'ok' => true, 'demo' => false,
    'message' => 'Entwarnung an 5 von 5 Empfaengern gesendet.', 'results' => [], 'log_at' => $b + 1401]);
$cur .= log_line(['event' => 'nas_web_failed', 'step' => 'write', 'log_at' => $b + 1500]);
$cur .= log_line(['event' => 'nas_web_recovered', 'minutes' => 30, 'log_at' => $b + 3300]);
$cur .= log_line(['event' => 'watcher_silent', 'minutes' => 61, 'log_at' => $b + 4000]);
$cur .= log_line(['event' => 'watcher_recovered', 'minutes' => 90, 'log_at' => $b + 5800]);
$cur .= log_line(['event' => 'relay_alarm', 'device_id' => 'fw-box-1', 'info' => '20.11. 08:12', 'source' => 'relay', 'log_at' => T - 2900]);
$cur .= log_line(['event' => 'created', 'command' => $cmd(7, 'TEST', 'pending', T - 600), 'log_at' => T - 600]);
$cur .= log_line(['event' => 'delivered', 'command' => $cmd(7, 'TEST', 'delivered', T - 600, ['delivered_at' => T - 590, 'delivered_to' => 'fw-box-1']), 'log_at' => T - 590]);
file_put_contents($dir . '/commands.log.php', $cur);

// ---- config.php als JSON -------------------------------------------------------
// So gibt die Umschalt-Anleitung config.php aus (PHP auf der VM).
$config = [
    'machine_token_sha256' => '5c10f323017ceaa7df682c3ee4ae6b725e997c5175ca9074c11b3a163693e1b7',
    'dashboard_user' => 'admin',
    'dashboard_password_hash' => '$2y$10$KMEg6CxX156O7RcttYjbM.h4XX5Petlwc8E.C/eLa0NaCDnjCodcW',
    'dashboard_readonly_user' => 'leser',
    'dashboard_readonly_password_hash' => '$2y$10$mLjHfCDf0ML84t7NqJ1/tO619lUTgub7iFl8hJblxv21GXAp6t6UO',
    'login_max_failures' => 8,
    'login_lockout_window_seconds' => 900,
    'trusted_proxies' => ['127.0.0.1', '::1'],
    'proxy_client_ip_header' => 'CF-Connecting-IP',
    'offline_after_seconds' => 180,
    'box_device_id' => '',
    'bark_key_status' => 'adminstatus0001',
    'watchdog_offline_after_seconds' => 600,
    'demo_reminder_after_seconds' => 14400,
    'health_check_url' => 'https://127.0.0.1/api/health.php',
    'watcher_token_sha256' => '8778d2b9aa86ee4479b8c96b7be2163dbca97709616e0eeab81e3f34155240f2',
    'mute_max_seconds' => 43200,
    'public_base_url' => 'https://alarm.example.org/',
    'delivered_command_lock_seconds' => 120,
    'pending_command_ttl_seconds' => '300',
    'bark_host' => 'http://127.0.0.1:9',
    // die alte, nicht gepflegte Not-Liste: kürzer als die Liste, ein Key ist
    // längst nicht mehr darin
    'bark_keys_alarm' => ['annakey0001erfunden', 'altkey0099erfunden'],
    'bark_alarm_title' => 'FEUERWEHR-ALARM (manuell)',
    'bark_alarm_body' => "Manuell \"ALARM\" \\ C:\\pfad\n2. Zeile\tTab # kein Kommentar ''' \"\"\" Ümlaut \u{1F692} \x01 Ende",
    'bark_alarm_sound' => 'alarm_fw',
    'bark_alarm_volume' => 10,
    'bark_alarm_call' => true,
    'bark_max_tries' => 3,
    'bark_false_alarm_sound' => 'glass',
    'bark_false_alarm_volume' => 8,
    'timezone' => 'Europe/Berlin',
    'data_dir' => '/srv/fw-alarm/data',
];
file_put_contents(__DIR__ . '/config.json',
    json_encode($config, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE) . "\n");
echo "ok\n";
