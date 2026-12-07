(function (root) {
  'use strict';
  const FW = root.FW = root.FW || {};
  const L = FW.logic;
  const api = FW.api;

  // ==== Zentraler Zustand des Dashboards ====================================
  // EIN Store für alles, was die Ansichten anzeigen: Status, Empfänger, Demo,
  // Verlauf, Meldungen, laufende Aktionen, offene Bestätigung, Ergebnis nach
  // Alarm/Entwarnung. Die Ansichten lesen über useStore() und lösen nur
  // Aktionen aus; die Regeln stehen hier bzw. in FW.logic (rein, getestet).
  // Portiert aus dem bisherigen app.js (refresh, handleAuthLoss, sendNasAlarm,
  // armInline, Polling) - Spec §7 ist der Vertrag.
  // Kein DOM-Zugriff außer: Sichtbarkeit des Tabs (env.hidden), Neuladen bei
  // abgelaufener Sitzung (env.reload) und - über FW.api.setCsrf - das
  // CSRF-Feld im Abmelde-Formular.

  // Abfrage-Intervalle (Spec §7.1); versteckt mit "Hinweis im Browser" nur
  // der Status, und nur jede Minute (Spec §8.6).
  const INTERVAL = Object.freeze({
    STATUS: 5000, KEYS: 30000, LOG: 30000, ALARM_INFO: 60000, NOTIFY: 60000, SETTINGS: 60000,
    TICK: 1000, BACKGROUND: 60000
  });
  // So lange darf die letzte erfolgreiche Status-Abfrage höchstens her sein,
  // bevor die Status-Karte auf "Status veraltet" wechselt.
  const STALE_AFTER_MS = 15000;
  const AUTH_RELOAD_MS = 1500;
  // Nach "Antwort unklar" den Verlauf nachladen: Er zeigt, ob der Versand
  // gestartet bzw. abgeschlossen wurde (nas_alarm_started / nas_alarm).
  const UNCLEAR_RECHECK_MS = [5000, 40000];
  // "NAS nicht erreichbar" meldet der Browser-Hinweis erst ab so vielen
  // Fehlschlägen in Folge (ein einzelner Aussetzer ist kein Ausfall).
  const NAS_ALERT_AFTER_FAILS = 3;
  const RECENT_LIMIT = 5;
  const UNREACHED_STORE = 'fwAlarm.lastUnreached';
  // Versand ohne (bisher) eindeutiges Ergebnis - siehe L.validateSendMarker.
  const SEND_STORE = 'fwAlarm.sendPending';
  const BROWSER_ALERT_STORE = 'fwAlarm.browserAlert';
  const MODE_CHANGED_NOTE = 'Der Demo-/LIVE-Modus hat sich gerade geändert – Bestätigung zurückgesetzt. Bitte Lage prüfen und bei Bedarf neu auslösen.';
  const RESTORED_NOTE = 'Auf diesem Gerät gemerkt (vor dem Neuladen der Seite):';
  const BUSY_TEXT = 'Es läuft noch eine andere Aktion – bitte kurz warten und dann erneut versuchen.';

  // Austauschbar für Tests bzw. main.js.
  const env = {
    hidden: () => !!(root.document && root.document.hidden),
    reload: () => { root.location.reload(); }
  };

  function report(err) {
    if (root.console && root.console.error) root.console.error(err);
  }

  // ---- Zustand -------------------------------------------------------------
  function initialState(o) {
    const role = String(o.role || 'admin');
    return {
      role,
      readOnly: role !== 'admin',
      user: String(o.user || ''),
      publicBase: String(o.publicBase || '').trim(),
      muteMax: Number(o.muteMax) > 0 ? Number(o.muteMax) : 0,
      route: 'uebersicht',
      wide: false,
      authLost: false,
      authReloading: false,     // Neuladen zur Anmeldung ist geplant
      status: null,             // Rohwerte der Box (status.status)
      statusData: null,         // letzte erfolgreiche Status-Antwort
      statusError: null,        // Fehler der letzten Status-Abfrage (ApiError)
      stale: false,             // seit STALE_AFTER_MS keine erfolgreiche Antwort
      lastOkAt: 0,              // Browser-Zeit (ms) der letzten erfolgreichen Abfrage
      failStreak: 0,            // Fehlschläge der Status-Abfrage in Folge
      serverOffset: 0,          // Server-Zeit minus Browser-Zeit (s)
      demo: null,
      nasKeysVersion: null,
      demoSyncOk: null,         // Server: Box hat die Demo-Liste übernommen (null = älterer Server)
      demoSyncFor: null,        // für welchen Modus (expectDemoOf) demoSyncOk galt
      deviceHint: '',
      mismatchSince: 0,         // seit wann (ms) die Box eine andere Listen-Version meldet
      keys: null,               // letzte Antwort von keys_list
      keysCorrupt: '',          // Meldung: Liste samt Sicherung unlesbar
      keysError: '',            // Liste konnte noch nie geladen werden
      keysFailed: false,        // letzter Abruf der Liste gescheitert (alter Stand steht noch)
      alarmInfo: undefined,     // undefined = noch nicht geladen, null = nichts im Verlauf
      alarmInfoFailed: false,   // letzter Abruf von „Letzter Alarm“ gescheitert
      // error: Text zum Verlauf; moreFailed: er gehört zu „Ältere laden“ (steht
      // dann unten am Knopf), sonst oben über der Liste.
      log: { filter: 'all', limit: L.LOG_STEP, entries: null, more: false, error: '', moreFailed: false, query: '', serverTime: 0, loadingMore: false },
      // "Letzte Ereignisse" der breiten Übersicht; failed: letzter Abruf gescheitert.
      recent: { entries: null, serverTime: 0, failed: false },
      notify: null,
      notifyError: '',
      notifyFailed: false,      // letzter Abruf gescheitert (alter Stand steht noch)
      settings: null,
      settingsError: '',
      settingsFailed: false,
      // Passkeys des Kontos (beim Admin beider Konten): list null = noch nie
      // geladen, enabled null = unbekannt; error: letzter Abruf gescheitert
      // (ein geladener Stand bleibt dann stehen). Keine Abfrage im Takt.
      passkeys: { list: null, enabled: null, limit: 0, error: '' },
      busyCount: 0,
      alarmInFlight: false,
      keyTestInFlight: false,
      keyTestId: null,
      probeInFlight: false,
      probeType: null,
      unreached: null,
      result: null,
      confirm: null,
      // Hinweis an der Aktion, wenn eine Halten-Bestätigung ohne Bestätigung
      // zuging ({text, id}) - steht NEBEN dem Ergebnis, ersetzt es nie.
      confirmNote: null,
      browserAlert: false,
      // Revision je Bereich: steigt, wenn eine Änderung NICHT gespeichert
      // wurde (Bedienelemente auf den Stand des Servers zurücksetzen).
      rev: { keys: 0, notify: 0, settings: 0, passkeys: 0 },
      nowMs: Date.now()
    };
  }

  let state = initialState({});
  const listeners = new Set();
  let mismatchPair = '';      // für welches Versionspaar "Box|NAS" mismatchSince gilt
  let lastAlarmMark = null;   // woran ein neuer Alarm erkannt wird

  function set(patch) {
    state = Object.assign({}, state, patch);
    Array.from(listeners).forEach((fn) => {
      try { fn(state); } catch (err) { report(err); }
    });
  }
  const getState = () => state;
  function subscribe(fn) {
    listeners.add(fn);
    return () => { listeners.delete(fn); };
  }
  const setLog = (patch) => set({ log: Object.assign({}, state.log, patch) });
  const sameJson = (a, b) => JSON.stringify(a) === JSON.stringify(b);
  // Unveränderte Daten behalten ihre Referenz: Ansichten (offene Sheets,
  // Zeilen) zeichnen dann bei einer Abfrage ohne Änderung nicht neu.
  const keep = (prev, next) => (prev !== null && prev !== undefined && sameJson(prev, next) ? prev : next);
  const outcome = (ok, text, kind) => ({ ok, text, kind });
  const busyUp = () => set({ busyCount: state.busyCount + 1 });
  const busyDown = () => set({ busyCount: Math.max(0, state.busyCount - 1) });
  const isAuth = (err) => err instanceof api.ApiError && err.kind === 'auth';
  const keyList = () => (state.keys && Array.isArray(state.keys.keys) ? state.keys.keys : null);

  // Preact-Hook: liest einen Ausschnitt und zeichnet nur neu, wenn sich
  // genau dieser Ausschnitt ändert (Object.is).
  function useStore(selector) {
    const hooks = root.htmPreact;
    const pick = typeof selector === 'function' ? selector : (s) => s;
    const [, force] = hooks.useState(0);
    const ref = hooks.useRef(null);
    const value = pick(state);
    ref.current = { pick, value };
    hooks.useEffect(() => {
      const check = () => {
        const cur = ref.current;
        const next = cur.pick(state);
        if (!Object.is(next, cur.value)) {
          cur.value = next;
          force((n) => n + 1);
        }
      };
      const off = subscribe(check);
      check();   // Änderung zwischen Zeichnen und Anmelden nicht verpassen
      return off;
    }, []);
    return value;
  }

  // ---- Ableitungen (rein, über FW.logic) -----------------------------------
  let memo = { from: null, out: null };
  function derive(s) {
    s = s || state;
    if (memo.from === s) return memo.out;
    const data = s.statusData;
    const status = s.status;
    const offline = !!(data && data.offline);
    const unsure = !!(s.stale || s.statusError);
    const responseTime = data ? Number(data.server_time) : 0;
    const serverTime = s.nowMs / 1000 + s.serverOffset;
    // seen_age_seconds ist null, wenn sich die Box noch NIE gemeldet hat
    // (Number(null) wäre 0 und hieße "offline seit 0 Min").
    const seenAge = data && data.seen_age_seconds != null ? Number(data.seen_age_seconds) : NaN;
    const watchdog = data ? L.watchdogState(data.watchdog, responseTime) : null;
    if (watchdog) watchdog.outside = L.outsideState(data.watchdog, responseTime);
    const keysSummary = s.keysCorrupt ? null : L.keysSummary(s.keys);
    const demoOn = !!(s.demo && s.demo.enabled);
    const mismatchMs = s.mismatchSince ? Math.max(0, s.nowMs - s.mismatchSince) : 0;
    const ctx = {
      status, offline, seenAge, watchdog,
      stale: s.stale, statusError: s.statusError,
      // Server-Zeit (ms) der letzten erfolgreichen Status-Antwort (Band).
      lastOkMs: s.lastOkAt ? s.lastOkAt + s.serverOffset * 1000 : 0,
      nasKeysVersion: s.nasKeysVersion,
      keysSummary, keysCorrupt: !!s.keysCorrupt, keysError: !!s.keysError, keysFailed: !!s.keysFailed,
      alarmInfoFailed: !!s.alarmInfoFailed, alarmInfoKnown: s.alarmInfo !== undefined,
      demo: s.demo, demoOn, deviceHint: s.deviceHint, mismatchMs,
      readOnly: s.readOnly, authLost: s.authLost,
      // Abgemeldet, aber NICHT neu geladen (ein Alarm lief): dann bleibt der
      // Satz "nach dem Lesen des Alarm-Ergebnisses neu laden" stehen - auch
      // nachdem der Versand fertig ist. Bei authLost zählt nur dieser Zweig.
      alarmInFlight: s.alarmInFlight || (s.authLost && !s.authReloading)
    };
    const hints = L.collectHints(ctx);
    ctx.hints = hints;
    const alarmFact = L.alarmFact(s.alarmInfo, status, serverTime);
    ctx.alarmFact = alarmFact;
    const out = {
      verdict: L.verdict(ctx),
      hints,
      overviewRows: L.overviewRows(ctx),
      unsureBand: L.unsureBand(ctx),
      boxRows: L.boxRows(status, ctx),
      keysSummary,
      alarmFact,
      commandLine: L.commandLine(data ? data.command : null, responseTime),
      offline, unsure, seenAge, watchdog, serverTime, mismatchMs, demoOn,
      demoSync: demoSyncOf(s, offline, unsure),
      retry: retryOf(s)
    };
    memo = { from: s, out };
    return out;
  }

  // Hat die Box die Demo-Liste übernommen? (Regeln wie bisher renderDemo.)
  // null = kein Demo-Modus; 'unknown' = keine aktuellen Daten (eine alte
  // "übernommen"-Aussage stehen zu lassen, wäre gefährlich); 'offline';
  // 'synced'; 'pending' = ein Relaisalarm ginge noch an ALLE.
  function demoSyncOf(s, offline, unsure) {
    if (!s.demo || !s.demo.enabled) return null;
    if (unsure || !s.status) return 'unknown';
    if (offline) return 'offline';
    const espVersion = s.status.keys_version;
    // "Übernommen" nur, wenn der Server es mit SEINER Regel bestätigt (wie
    // die Sperre des DEMO-ALARMs); älterer Server: Versionsvergleich.
    const synced = typeof s.demoSyncOk === 'boolean'
      ? (s.demoSyncOk && s.demoSyncFor === L.expectDemoOf(s.demo))
      : (espVersion !== undefined && s.nasKeysVersion !== null && String(espVersion) === String(s.nasKeysVersion));
    return synced ? 'synced' : 'pending';
  }

  // Nachsende-Angebot für die gemerkten nicht Erreichten - nur an Einträge
  // der gepflegten Liste (id > 0), nicht an die Not-Liste aus config.toml.
  // Ist die Empfängerliste geladen, nur an ids, die es dort noch gibt (ein
  // inzwischen Gelöschter bekäme ohnehin nichts; der Knopf nennt dann die
  // richtige Zahl). Abgemeldet gibt es kein Angebot.
  function retryOf(s) {
    const u = s.unreached;
    const r = s.result;
    if (!u || !r || !r.offerRetry || r.phase === 'sending' || s.authLost) return null;
    const known = s.keys && Array.isArray(s.keys.keys) && !s.keysCorrupt
      ? new Set(s.keys.keys.map((k) => Number(k.id))) : null;
    const list = u.entries.filter((e) => e.id > 0 && (!known || known.has(e.id)));
    if (!list.length) return null;
    return {
      ids: list.map((e) => e.id),
      names: list.map((e) => e.name),
      label: list.length === 1 ? `Nur an ${list[0].name} erneut senden` : `Nur an die ${list.length} nicht Erreichten erneut senden`
    };
  }

  // ---- Route: welche Abfragen gerade gebraucht werden ----------------------
  function routePath(route) {
    if (route && typeof route === 'object') {
      const path = Array.isArray(route) ? route : route.path;
      return (Array.isArray(path) ? path : []).filter(Boolean).join('/');
    }
    return String(route || '').replace(/^#?\/*/, '').split('?')[0].replace(/\/+$/, '');
  }
  const section = (s) => (s.route.split('/')[0] || 'uebersicht');
  const wantsLog = (s) => section(s) === 'verlauf';
  const wantsRecent = (s) => section(s) === 'uebersicht' && s.wide;
  const wantsSettings = (s) => section(s) === 'einstellungen' && !s.readOnly;
  // Passkeys: die Liste der Einstellungen (Anzahl) und ihre eigene Seite -
  // beide Rollen.
  const PASSKEY_ROUTES = ['einstellungen', 'einstellungen/passkeys'];

  // Verlauf und „Letzte Ereignisse“ getrennt betrachten: Am PC braucht die
  // Übersicht schon den Verlauf-Poller - der Wechsel in den Verlauf muss
  // trotzdem sofort laden (sonst stünde bis zu 30 s der Stand vom letzten
  // Besuch da, als wäre er frisch).
  function setRoute(route, wide) {
    const before = { log: wantsLog(state), recent: wantsRecent(state), settings: wantsSettings(state), route: state.route };
    set({ route: routePath(route) || 'uebersicht', wide: wide === undefined ? state.wide : !!wide });
    if ((!before.log && wantsLog(state)) || (!before.recent && wantsRecent(state))) refreshLog();
    if (!before.settings && wantsSettings(state)) {
      refreshNotify();
      refreshSettings();
    }
    if (state.route !== before.route && PASSKEY_ROUTES.includes(state.route)) loadPasskeys();
  }

  // ---- Demo-Zustand --------------------------------------------------------
  // EINZIGE Stelle, an der demo neu gesetzt wird: Wechselt der Modus
  // (LIVE <-> Demo oder anderer Test-Empfänger), während eine Alarm-
  // Bestätigung offen ist, passt deren Frage nicht mehr -> schließen.
  function updateDemo(next) {
    if (!next || typeof next !== 'object') return;
    if (!sameJson(state.demo, next)) set({ demo: next });
    const c = state.confirm;
    if (c && typeof c.expectDemo === 'string' && L.expectDemoOf(state.demo) !== c.expectDemo) {
      closeConfirm();
      showModeChangedNote();
    }
  }

  // Hinweis "Modus geändert": Eine gemerkte Nachsendung wird wieder
  // angeboten (ihre Frage nennt dann den neuen Modus) - aber NUR, wenn das
  // bisherige Ergebnis sie anbot. Aus "Antwort unklar" darf ein Moduswechsel
  // nie ein Nachsende-Angebot machen (erst Verlauf prüfen).
  function showModeChangedNote() {
    showNote(MODE_CHANGED_NOTE, 'warn', state.result ? !!state.result.offerRetry : true);
  }

  // HTTP 409 mode_changed: Der Server hat NICHTS gesendet, weil sein Modus
  // nicht zur Bestätigung passte - seinen Stand übernehmen, nichts neu senden.
  function applyModeChanged(err) {
    if (err && err.kind === 'mode_changed' && err.data && err.data.demo) updateDemo(err.data.demo);
  }

  // ---- Abfragen ------------------------------------------------------------
  const refreshStatus = api.makePoller(async () => {
    if (state.authLost) return;
    try {
      const data = await api.get('status', {}, api.TIMEOUT.POLL);
      if (!data.ok) throw new api.ApiError('http', data.message || 'Unerwartete Antwort vom Server.', 200, data);
      adoptStatus(data);
    } catch (err) {
      if (isAuth(err)) return;   // handleAuthLoss() übernimmt
      set({ statusError: err || new api.ApiError('http', '', 0, null), failStreak: state.failStreak + 1 });
    }
    checkTransition();
  });

  function adoptStatus(data) {
    const status = data.status || {};
    // Aktuelles CSRF-Token der Sitzung übernehmen (auch ins Abmelde-Formular).
    if (typeof data.csrf === 'string' && data.csrf) api.setCsrf(data.csrf, true);
    L.setTimezone(data.timezone);
    updateDemo(data.demo);
    const now = Date.now();
    const nasKeysVersion = data.nas_keys_version ?? state.nasKeysVersion;
    const offline = !!data.offline;
    const patch = {
      status: keep(state.status, status), statusData: data, statusError: null, stale: false, lastOkAt: now, failStreak: 0, nowMs: now,
      nasKeysVersion,
      demoSyncOk: typeof data.demo_sync_ok === 'boolean' ? data.demo_sync_ok : null,
      demoSyncFor: L.expectDemoOf(state.demo),
      deviceHint: typeof data.device_hint === 'string' ? data.device_hint.trim() : ''
    };
    const serverTime = Number(data.server_time);
    if (Number.isFinite(serverTime) && serverTime > 0) patch.serverOffset = serverTime - now / 1000;
    // Hält die Abweichung der Listen-Version an? Die Messung gilt für EIN
    // Versionspaar Box|NAS: Ändert sich eine der beiden, beginnt sie von
    // vorn - sonst meldete eine frische Änderung sofort "seit 10 min".
    const differ = !offline && !L.na(status.keys_version) && nasKeysVersion !== null && nasKeysVersion !== undefined
      && String(status.keys_version) !== String(nasKeysVersion);
    const pair = `${status.keys_version}|${nasKeysVersion}`;
    if (!differ) {
      patch.mismatchSince = 0;
      mismatchPair = '';
    } else if (!state.mismatchSince || mismatchPair !== pair) {
      patch.mismatchSince = now;
      mismatchPair = pair;
    }
    set(patch);
    // Neuer Alarm aus Sicht der Box (anderer Text, Zustellung begonnen/
    // beendet, neuer Zähler)? Dann Alarm-Info und Verlauf sofort nachladen.
    const mark = `${status.last_alarm}|${status.alarm_pending}|${status.alarm_seq}`;
    if (lastAlarmMark !== null && mark !== lastAlarmMark) {
      refreshAlarmInfo();
      refreshLog();
    }
    lastAlarmMark = mark;
  }

  function showKeysCorrupt(data) {
    set({
      keysCorrupt: (data && typeof data.message === 'string' && data.message)
        || 'Empfängerliste auf dem Server beschädigt (Liste und Sicherung unlesbar) – bitte die Dateien im Datenordner prüfen.',
      keys: null,
      keysError: ''
    });
  }

  const refreshKeys = api.makePoller(async () => {
    if (state.authLost) return;
    try {
      const data = await api.get('keys_list', {}, api.TIMEOUT.POLL);
      if (!data.ok) {
        if (data.code === 'keys_corrupt') showKeysCorrupt(data);
        else markKeysFailed();
        return;
      }
      if (!Array.isArray(data.keys)) {
        markKeysFailed();
        return;
      }
      updateDemo(data.demo);
      set({ keys: keep(state.keys, data), keysCorrupt: '', keysError: '', keysFailed: false, nasKeysVersion: data.version ?? state.nasKeysVersion });
    } catch (err) {
      if (isAuth(err)) return;
      // Je nach Server-Stand kommt "Liste beschädigt" auch als HTTP-Fehler.
      if (err instanceof api.ApiError && err.data && err.data.code === 'keys_corrupt') {
        showKeysCorrupt(err.data);
        return;
      }
      markKeysFailed();
    }
  });

  // Abruf gescheitert (Netz, HTTP-Fehler, Antwort ohne ok): die zuletzt
  // bekannte Liste stehen lassen (alles andere sähe nach Datenverlust aus),
  // aber als „nicht aktualisiert“ markieren - grau in Prüfliste und Liste,
  // Hinweis in der Alarm-Frage. Fehlertext, solange noch nichts da ist.
  function markKeysFailed() {
    const patch = { keysFailed: true };
    if (!state.keys && !state.keysCorrupt) patch.keysError = 'Empfängerliste konnte nicht geladen werden – neuer Versuch läuft automatisch.';
    set(patch);
  }

  const LOG_MORE_ERROR = 'Ältere Einträge konnten nicht geladen werden – bitte noch einmal versuchen.';
  const LOG_LOAD_ERROR = 'Verlauf konnte nicht geladen werden – neuer Versuch läuft automatisch.';

  // Abruf gescheitert (Netz, HTTP-Fehler oder Antwort ohne ok). Stehen schon
  // Einträge da, bleiben sie lesbar - aber NIE ohne Hinweis: Wer nach
  // „Antwort unklar“ im Verlauf prüft, darf einen alten Stand nicht für
  // „nichts gesendet“ halten.
  function logFailed() {
    const log = state.log;
    if (log.entries === null) setLog({ error: LOG_LOAD_ERROR, moreFailed: false, loadingMore: false });
    else if (log.loadingMore) setLog({ loadingMore: false, error: LOG_MORE_ERROR, moreFailed: true });
    else setLog({ error: `Verlauf konnte nicht aktualisiert werden – Stand von ${L.fmtClock(log.serverTime)}`, moreFailed: false });
  }

  async function loadLog() {
    const { filter, limit } = state.log;
    try {
      const data = await api.get('log_view', { limit, filter }, api.TIMEOUT.POLL);
      // Filter/Umfang inzwischen gewechselt: Diese Antwort gehört zum alten
      // Stand - die Abfrage für den neuen läuft schon hinterher (Poller).
      if (filter !== state.log.filter || limit !== state.log.limit) return;
      if (!data.ok) {
        logFailed();
        return;
      }
      const entries = Array.isArray(data.entries) ? data.entries : [];
      setLog({
        entries: keep(state.log.entries, entries),
        // "Ältere laden" nur, wenn die Seite voll zurückkam und der
        // Server-Deckel noch nicht erreicht ist.
        more: limit < L.LOG_MAX && entries.length >= limit,
        error: '',
        moreFailed: false,
        loadingMore: false,
        serverTime: Number(data.server_time) || Math.floor(Date.now() / 1000)
      });
    } catch (err) {
      if (isAuth(err)) return;
      if (filter !== state.log.filter || limit !== state.log.limit) return;
      logFailed();
    }
  }

  // Scheitert der Abruf, bleibt der letzte Stand - mit failed (die Ansicht
  // sagt dann „nicht aktualisiert“).
  async function loadRecent() {
    const failed = () => set({ recent: Object.assign({}, state.recent, { failed: true }) });
    try {
      const data = await api.get('log_view', { limit: RECENT_LIMIT, filter: 'all' }, api.TIMEOUT.POLL);
      if (!data.ok) {
        failed();
        return;
      }
      set({ recent: { entries: keep(state.recent.entries, Array.isArray(data.entries) ? data.entries : []), serverTime: Number(data.server_time) || 0, failed: false } });
    } catch (err) {
      if (!isAuth(err)) failed();
    }
  }

  // Verlauf nur, solange seine Seite (bzw. die breite Übersicht mit
  // "Letzte Ereignisse") sichtbar ist.
  const refreshLog = api.makePoller(async () => {
    if (state.authLost) return;
    if (wantsLog(state)) await loadLog();
    if (wantsRecent(state)) await loadRecent();
  });

  // Jüngster Alarm für "Letzter Alarm": nur die Versand-Ereignisse
  // (filter=alarm_core) - unabhängig vom Filter des Verlaufs und ohne die
  // Befehls-Ereignisse der Demo-Alarme.
  const refreshAlarmInfo = api.makePoller(async () => {
    if (state.authLost) return;
    try {
      const data = await api.get('log_view', { limit: 12, filter: 'alarm_core' }, api.TIMEOUT.POLL);
      if (!data.ok) {
        set({ alarmInfoFailed: true });
        return;
      }
      set({ alarmInfo: keep(state.alarmInfo, L.deriveAlarmInfo(data.entries || [])), alarmInfoFailed: false });
    } catch (err) {
      // Die Zeile behält den letzten bekannten Stand - grau und mit Zusatz
      // „nicht aktualisiert“ (overviewRows).
      if (!isAuth(err)) set({ alarmInfoFailed: true });
    }
  });

  // Meldungen/Einstellungen: nur für den Admin und nur auf ihren Seiten.
  // Wie bei der Empfängerliste: Fehlertext nur, solange noch nichts geladen
  // ist; danach bleibt der alte Stand stehen, markiert als nicht aktualisiert.
  function adminPoller(action, dataKey, pick) {
    const errorKey = `${dataKey}Error`;
    const failedKey = `${dataKey}Failed`;
    const failed = () => {
      const patch = { [failedKey]: true };
      if (state[dataKey] === null) patch[errorKey] = 'Einstellungen konnten nicht geladen werden – neuer Versuch läuft automatisch.';
      set(patch);
    };
    return api.makePoller(async () => {
      if (state.authLost || !wantsSettings(state)) return;
      try {
        const data = await api.get(action, {}, api.TIMEOUT.POLL);
        if (!data.ok) {
          failed();
          return;
        }
        set({ [dataKey]: keep(state[dataKey], pick(data)), [errorKey]: '', [failedKey]: false });
      } catch (err) {
        if (!isAuth(err)) failed();
      }
    });
  }
  const refreshNotify = adminPoller('notify_list', 'notify', (data) => data);
  const refreshSettings = adminPoller('settings_list', 'settings', (data) => data.settings || null);

  // Passkeys: geladen beim Betreten (setRoute) und nach jeder Änderung -
  // bewusst KEIN Takt (Passkey-Spec §12). makePoller nur als „läuft
  // noch“-Schutz: Ein Aufruf während eines Abrufs folgt einmal hinterher.
  const PASSKEYS_LOAD_ERROR = 'Passkeys konnten nicht geladen werden.';
  const setPasskeys = (patch) => set({ passkeys: Object.assign({}, state.passkeys, patch) });
  const loadPasskeys = api.makePoller(async () => {
    if (state.authLost) return;
    try {
      const data = await api.get('passkey_list', {}, api.TIMEOUT.POLL);
      if (!data.ok || !Array.isArray(data.passkeys)) throw new api.ApiError('http', '', 200, data);
      setPasskeys({
        list: keep(state.passkeys.list, data.passkeys),
        enabled: data.enabled === true,
        limit: Number(data.limit) > 0 ? Number(data.limit) : 0,
        error: ''
      });
    } catch (err) {
      if (!isAuth(err)) setPasskeys({ error: PASSKEYS_LOAD_ERROR });
    }
  });

  function refreshAll() {
    return Promise.all([refreshStatus(), refreshKeys(), refreshAlarmInfo(), refreshLog(), refreshNotify(), refreshSettings()]);
  }

  // ---- Takt, Start/Stopp, Sichtbarkeit -------------------------------------
  let timers = [];
  let backgroundTimer = null;

  // Sekündlich: Zeitangaben laufen weiter, und ohne erfolgreiche Antwort
  // seit 15 s gilt der Stand als veraltet (Status-Karte nicht mehr grün).
  function tick() {
    const now = Date.now();
    const patch = { nowMs: now };
    if (!state.authLost) patch.stale = !!state.lastOkAt && now - state.lastOkAt > STALE_AFTER_MS;
    set(patch);
    if (state.confirm && now >= state.confirm.deadline) expireConfirm(state.confirm.id);
  }

  function stopBackground() {
    if (backgroundTimer !== null) clearInterval(backgroundTimer);
    backgroundTimer = null;
  }

  // Abgemeldet, die Seite bleibt aber für ein Alarm-Ergebnis stehen: dann
  // läuft nur noch der Sekundentakt (Zeitangaben wie „Status vor …“ sollen
  // nicht stehen bleiben) - keine Abfragen.
  function start() {
    if (timers.length) return;
    if (state.authLost) {
      if (!state.authReloading) {
        tick();
        timers = [setInterval(tick, INTERVAL.TICK)];
      }
      return;
    }
    stopBackground();
    // Sofort einmal takten: Nach langer Zeit im Hintergrund gilt der alte
    // Stand gleich als veraltet - nicht erst nach dem ersten Sekundentakt.
    tick();
    refreshStatus();
    refreshKeys();
    refreshLog();
    refreshAlarmInfo();
    refreshNotify();
    refreshSettings();
    // .tick: Der Timer lässt einen Takt aus, solange die vorige Abfrage
    // noch läuft (siehe makePoller).
    timers = [
      setInterval(refreshStatus.tick, INTERVAL.STATUS),
      setInterval(refreshKeys.tick, INTERVAL.KEYS),
      setInterval(refreshLog.tick, INTERVAL.LOG),
      setInterval(refreshAlarmInfo.tick, INTERVAL.ALARM_INFO),
      setInterval(refreshNotify.tick, INTERVAL.NOTIFY),
      setInterval(refreshSettings.tick, INTERVAL.SETTINGS),
      setInterval(tick, INTERVAL.TICK)
    ];
  }

  function stop() {
    timers.forEach((id) => clearInterval(id));
    timers = [];
    stopBackground();
  }

  function resetMismatch() {
    mismatchPair = '';
    if (state.mismatchSince) set({ mismatchSince: 0 });
  }

  // Tab im Hintergrund: Abfragen aus UND jede offene Bestätigung schließen -
  // wer zurückkommt, soll keine (evtl. veraltete) Alarm-Frage mit einem Tipp
  // bestätigen können. Die Messung "Liste nicht übernommen" beginnt neu:
  // Während der Tab versteckt war, wurde nichts beobachtet.
  function handleVisibility() {
    resetMismatch();
    if (env.hidden()) {
      if (state.confirm) expireConfirm(state.confirm.id);
      stop();
      if (state.browserAlert && !state.authLost) backgroundTimer = setInterval(refreshStatus.tick, INTERVAL.BACKGROUND);
    } else {
      start();
    }
  }

  // Selbstheilung: Die Erkennung „veraltet“ hängt am Sekundentakt, und den
  // hält stop() mit an. Kommt die Seite zurück, ohne dass visibilitychange
  // feuert (iOS-Seitencache, Home-Bildschirm-App), läuft sonst nichts mehr -
  // der alte Stand sähe frisch aus. pageshow/focus bei sichtbarer Seite
  // starten deshalb wieder (start() tut nichts, wenn schon alles läuft).
  // Abgemeldet startet start() nur den Sekundentakt (bzw. nichts, wenn die
  // Anmeldeseite gleich geladen wird).
  function heal() {
    if (!env.hidden() && !timers.length) start();
  }

  // Sitzung serverseitig abgelaufen (HTTP 401): Abfragen aus, "Abgemeldet",
  // dann zur Anmeldung neu laden. Läuft gerade ein REAL ALARM/eine
  // ENTWARNUNG, wird NICHT neu geladen: Die Anfrage läuft auf dem NAS weiter -
  // ihr Ergebnis (wer NICHT erreicht wurde) muss lesbar bleiben.
  function handleAuthLoss() {
    if (state.authLost) return;
    stop();
    const keep = state.alarmInFlight;
    set({ authLost: true, authReloading: !keep });
    if (keep) {
      if (!env.hidden()) start();   // nur der Sekundentakt
      return;
    }
    setTimeout(() => {
      // Inzwischen doch ein Versand gestartet? Dann ebenfalls stehen lassen.
      if (state.alarmInFlight) {
        set({ authReloading: false });
        if (!env.hidden()) start();
        return;
      }
      env.reload();
    }, AUTH_RELOAD_MS);
  }

  // ---- "Hinweis im Browser bei Störung": Übergänge (Spec §8.6) -------------
  // Schlüssel = Urteil, mit zwei Abweichungen: 'nas' erst ab dem 3.
  // Fehlschlag in Folge (bis dahin gilt der vorige Stand), und "Bereit mit
  // Hinweisen" heißt 'delivery', wenn die letzte Zustellung unvollständig ist.
  const transitionListeners = new Set();
  let watchKey = null;
  function onTransition(fn) {
    transitionListeners.add(fn);
    return () => { transitionListeners.delete(fn); };
  }
  function checkTransition() {
    const d = derive();
    let next = d.verdict.key;
    if (next === 'nas' && state.failStreak < NAS_ALERT_AFTER_FAILS) next = watchKey;
    if (next === 'hints' && !d.offline && L.deliveryIncomplete(state.status)) next = 'delivery';
    if (next === null || next === watchKey) return;
    const from = watchKey;
    watchKey = next;
    if (from === null || !state.browserAlert) return;
    const event = { from, to: next, hidden: env.hidden(), failStreak: state.failStreak };
    Array.from(transitionListeners).forEach((fn) => {
      try { fn(event); } catch (err) { report(err); }
    });
  }

  function readStored(key) {
    try { return root.localStorage.getItem(key); } catch (err) { return null; }
  }
  function writeStored(key, value) {
    try {
      if (value === null) root.localStorage.removeItem(key);
      else root.localStorage.setItem(key, value);
    } catch (err) {
      // Speicher gesperrt (privates Fenster o.ä.) - dann nur in dieser Seite.
    }
  }

  function setBrowserAlert(on) {
    set({ browserAlert: !!on });
    writeStored(BROWSER_ALERT_STORE, on ? '1' : null);
  }

  // ---- Bestätigungen -------------------------------------------------------
  // Höchstens EINE offene Bestätigung. Die Frist rechnet gegen eine feste
  // Uhrzeit (iOS pausiert Timer im Hintergrund); bestätigt nach Ablauf löst
  // NICHT aus. expectDemo (nur Alarm-Bestätigungen): der Modus, den die Frage
  // beschreibt - weicht der tatsächliche ab, wird geschlossen.
  let confirmSeq = 0;
  let confirmAction = null;
  let confirmTimer = null;

  function openConfirm(opts) {
    const o = opts || {};
    closeConfirm();
    clearConfirmNote();
    const expectDemo = typeof o.expectDemo === 'string' ? o.expectDemo : null;
    // Frage aus einem schon überholten Stand: gar nicht erst öffnen.
    if (expectDemo !== null && L.expectDemoOf(state.demo) !== expectDemo) {
      showModeChangedNote();
      return null;
    }
    const text = String(o.text || '');
    const id = ++confirmSeq;
    const deadline = Date.now() + L.armTimeoutFor(text) * 1000;
    confirmAction = typeof o.onConfirm === 'function' ? o.onConfirm : null;
    set({
      confirm: {
        id, deadline, text, expectDemo,
        title: String(o.title || ''),
        // Steht auf dem Knopf - beim Halten-Knopf ebenfalls (die Aktion, z.B.
        // „Halten: Alarm senden“).
        confirmLabel: String(o.confirmLabel || (o.hold ? 'Gedrückt halten zum Senden' : 'Bestätigen')),
        hold: !!o.hold,
        tag: o.tag ? String(o.tag) : null
      }
    });
    confirmTimer = setTimeout(() => expireConfirm(id), deadline - Date.now());
    return id;
  }

  // Eine Halten-Bestätigung (Alarm, Entwarnung, Demo-Alarm über die Box,
  // Nachsendung) schließt sich ohne Bestätigung - Frist abgelaufen oder Tab
  // versteckt: Das steht danach an der Aktion (confirmNote), damit niemand
  // glaubt, es sei etwas gesendet worden. Das bisherige Ergebnis (z.B.
  // „Antwort unklar – erst Verlauf prüfen“) bleibt UNVERÄNDERT stehen - ein
  // rotes „NICHT gesendet“ an seiner Stelle lüde zum blinden zweiten Alarm
  // ein. Gelöscht wird der Hinweis mit der nächsten Aktion. Andere
  // Bestätigungen schließen still.
  const EXPIRED_NOTE = 'Bestätigung abgelaufen – NICHTS gesendet.';
  let confirmNoteSeq = 0;
  function expireConfirm(id) {
    const c = state.confirm;
    if (!c || (id !== undefined && id !== null && id !== c.id)) return;
    closeConfirm(c.id);
    if (c.hold) set({ confirmNote: { text: EXPIRED_NOTE, id: ++confirmNoteSeq } });
  }
  const clearConfirmNote = () => { if (state.confirmNote) set({ confirmNote: null }); };

  // Ohne id: die offene schließen; mit id nur genau diese (ein veraltetes
  // Sheet darf keine neuere Bestätigung schließen).
  function closeConfirm(id) {
    const c = state.confirm;
    if (!c || (id !== undefined && id !== null && id !== c.id)) return;
    clearTimeout(confirmTimer);
    confirmTimer = null;
    confirmAction = null;
    set({ confirm: null });
  }

  // Liefert das Ergebnis der bestätigten Aktion (Promise) bzw. null, wenn
  // nichts ausgelöst wurde (Frist abgelaufen, Modus gewechselt, andere id).
  function confirmNow(id) {
    const c = state.confirm;
    if (!c || (id !== undefined && id !== null && id !== c.id)) return Promise.resolve(null);
    const action = confirmAction;
    const expired = Date.now() >= c.deadline;
    const modeChanged = c.expectDemo !== null && L.expectDemoOf(state.demo) !== c.expectDemo;
    if (modeChanged) {
      closeConfirm();
      showModeChangedNote();
      return Promise.resolve(null);
    }
    if (expired) {
      expireConfirm(c.id);
      return Promise.resolve(null);
    }
    closeConfirm();
    if (!action) return Promise.resolve(null);
    try {
      return Promise.resolve(action());
    } catch (err) {
      return Promise.reject(err);
    }
  }

  // Alarm-Bestätigungen (Halten zum Senden): Frage UND expect_demo aus
  // DERSELBEN Momentaufnahme. Der Server sendet nur, wenn der Modus beim
  // Senden noch stimmt (sonst 409). kind: 'alarm' | 'false_alarm' | 'box_alarm'.
  // onResult (optional): bekommt das Ergebnis {ok, text, kind} der
  // bestätigten Aktion - z.B. für die Rückmeldung am Knopf, wenn das NAS den
  // Demo-Alarm über die Box ablehnt (die Bestätigung selbst verwirft es).
  // Die Beschriftung des Halten-Knopfs nennt die Aktion.
  // Beim Öffnen wird die Empfängerliste neu geholt (sie läuft sonst nur alle
  // 30 s): Die OFFENE Frage bleibt dabei, wie sie ist (Momentaufnahme), die
  // nächste kennt den neuen Stand.
  const CONFIRM_LABELS = {
    alarm: 'Halten: Alarm senden',
    false_alarm: 'Halten: Entwarnung senden',
    box_alarm: 'Halten: Demo-Alarm senden'
  };
  function confirmAlarm(kind, onResult) {
    if (state.alarmInFlight || state.authLost || !CONFIRM_LABELS[kind]) return null;
    const demo = state.demo;
    const demoOn = !!(demo && demo.enabled);
    // Der Alarm über die Box ist ein reines Demo-Werkzeug - im LIVE-Modus
    // wäre er ein echter Alarm an alle (der Server blockt das zusätzlich).
    if (kind === 'box_alarm' && !demoOn) return null;
    const expect = L.expectDemoOf(demo);
    const q = L.alarmQuestion(kind, demo, keyList(), { keysCorrupt: !!state.keysCorrupt, keysStale: !!state.keysFailed });
    const run = kind === 'box_alarm' ? () => enqueueBoxAlarm(expect) : () => sendNasAlarm(kind, expect);
    const send = () => run().then((res) => {
      if (typeof onResult === 'function') {
        try { onResult(res); } catch (err) { report(err); }
      }
      return res;
    });
    const label = kind === 'alarm' && demoOn ? 'Halten: Demo-Alarm senden' : CONFIRM_LABELS[kind];
    const id = openConfirm({ title: q.title, text: q.text, confirmLabel: label, hold: true, expectDemo: expect, onConfirm: send });
    if (id) refreshKeys();
    return id;
  }

  // "Nur an die nicht Erreichten erneut senden" - immer aus dem gemerkten
  // Stand; die Frage nennt den Modus, der JETZT gilt. Nur, solange das
  // Ergebnis die Nachsendung anbietet (retryOf): Nach "Antwort unklar" steht
  // die Liste zwar noch da, eine Nachsendung gibt es aber bewusst NICHT -
  // auch nicht über einen veralteten Knopf.
  function confirmResend() {
    const u = state.unreached;
    const retry = retryOf(state);
    if (state.alarmInFlight || state.authLost || !u || !retry) return null;
    const ids = retry.ids;
    const demo = state.demo;
    const expect = L.expectDemoOf(demo);
    const q = L.alarmQuestion('resend', demo, keyList(), { names: retry.names, what: u.what, ids, keysStale: !!state.keysFailed });
    const id = openConfirm({
      title: q.title, text: q.text, confirmLabel: 'Halten: erneut senden', hold: true, expectDemo: expect, tag: 'resend',
      onConfirm: () => sendNasAlarm(u.action, expect, ids, u.startedAt)
    });
    if (id) refreshKeys();
    return id;
  }

  // ---- Ergebnis nach Alarm/Entwarnung --------------------------------------
  // result.phase: 'sending' (läuft), 'done' (Antwort mit Ergebnis), 'note'
  // (Fehler/Hinweis). Die nicht Erreichten stehen in state.unreached (die
  // zusammengeführte Liste - die Ansicht zeigt unreached.entries, nie nur
  // result.failed). fresh: dieses Ergebnis hat unreached neu gesetzt.
  function makeResult(fields) {
    return Object.assign({
      phase: 'note', tone: '', head: '', action: null, what: null, resend: false, fresh: false,
      failed: [], reached: [], total: 0, offerRetry: false, at: 0
    }, fields);
  }

  // Ein neues Ergebnis schließt eine offene Nachsende- bzw. Ausblenden-
  // Bestätigung (sie gehörte zum alten Ergebnis).
  const RESULT_TAGS = ['resend', 'dismiss'];
  function closeResultConfirm() {
    if (state.confirm && RESULT_TAGS.includes(state.confirm.tag)) closeConfirm();
  }
  function setResult(result) {
    closeResultConfirm();
    set({ result });
  }

  function showNote(head, tone, offerRetry) {
    setResult(makeResult({ phase: tone ? 'note' : 'sending', tone: tone || '', head, offerRetry: !!offerRetry }));
  }

  // Wer zuletzt NICHT erreicht wurde, bleibt stehen, bis ein neueres
  // Ergebnis es ersetzt oder "Ausblenden" - auch über ein Neuladen hinweg
  // (localStorage, max. 12 h; iOS verwirft sessionStorage mit der App).
  // at ist Server-Zeit (Anzeige), saved die Uhr dieses Geräts (Höchstalter,
  // siehe L.validateUnreached) - beim Prüfen nach dem Neuladen kennt der
  // Store die Server-Zeit noch nicht.
  function setUnreached(value) {
    set({ unreached: value });
    writeStored(UNREACHED_STORE, value ? JSON.stringify(Object.assign({}, value, { saved: Date.now() })) : null);
  }

  function restoreUnreached() {
    const raw = readStored(UNREACHED_STORE);
    if (!raw) return null;
    const value = L.validateUnreached(raw, Date.now());
    if (!value) writeStored(UNREACHED_STORE, null);
    return value;
  }

  // Merker „Versand ohne Ergebnis“ (siehe L.validateSendMarker).
  function markSend(action, atMs) {
    writeStored(SEND_STORE, JSON.stringify({ action, at: atMs, saved: Date.now() }));
  }
  const clearSendMark = () => writeStored(SEND_STORE, null);

  function restoreSendMark() {
    const raw = readStored(SEND_STORE);
    if (!raw) return null;
    const value = L.validateSendMarker(raw, Date.now());
    if (!value) clearSendMark();
    return value;
  }

  // „Ausblenden“ = die Person hat das Ergebnis gelesen und erledigt: auch die
  // gemerkte Liste und der Merker „ohne Ergebnis“ gehen.
  function clearResult() {
    closeResultConfirm();
    setUnreached(null);
    clearSendMark();
    set({ result: null });
  }

  // Ein Tipp auf „Ausblenden“ löscht sonst die Namen der nicht Erreichten
  // (auch auf diesem Gerät) - solange welche gemerkt sind, erst nachfragen.
  // Liefert die id der Bestätigung bzw. null (sofort ausgeblendet).
  function dismissResult() {
    const u = state.unreached;
    if (!u || !Array.isArray(u.entries) || !u.entries.length) {
      clearResult();
      return null;
    }
    const n = u.entries.length;
    const names = u.entries.map((e) => e.name).join(', ');
    return openConfirm({
      title: 'Liste der nicht Erreichten ausblenden?',
      text: `${n === 1 ? 'Der Name verschwindet' : `Die ${n} Namen verschwinden`} auch auf diesem Gerät: ${names}. Erst ausblenden, wenn alle anders verständigt sind.`,
      confirmLabel: 'Ja, ausblenden',
      hold: false,
      tag: 'dismiss',
      onConfirm: clearResult
    });
  }

  function showSendResult(action, what, data, resend) {
    // Uhrzeit nach der Uhr des NAS, nicht nach der evtl. falschen Geräte-Uhr.
    const nowMs = (Date.now() / 1000 + state.serverOffset) * 1000;
    const results = Array.isArray(data.results) ? data.results : [];
    // Eindeutige Antwort: kein „ohne Ergebnis“ mehr.
    clearSendMark();
    const r = L.buildUnreached(state.unreached, action, data, resend, nowMs);
    // Nur ein Ergebnis MIT Versand ändert die gemerkte Liste - "nichts
    // gesendet" lässt die Namen stehen.
    if (results.length) setUnreached(r.unreached);
    const head = `${L.fmtClockMs(nowMs)} Uhr, ${what}: ${data.message || (data.ok ? 'Gesendet.' : 'Fehler.')}`;
    // Nachsendung nur nach einem Ergebnis MIT Versand: „nichts gesendet“
    // (z.B. keiner der Gewählten mehr in der Liste) bietet sie nicht erneut an.
    setResult(makeResult({
      phase: 'done', tone: data.ok === false ? 'fail' : 'ok', head, action, what, resend: !!resend,
      fresh: results.length > 0, failed: r.failed, reached: r.reached, total: results.length, offerRetry: results.length > 0, at: nowMs
    }));
    return outcome(data.ok !== false, head, data.ok === false ? 'error' : 'ok');
  }

  // REAL ALARM und ENTWARNUNG gehen direkt vom NAS an Bark (meist ~35 s,
  // schlimmstenfalls ~60 s); währenddessen sind alle Alarm-Knöpfe gesperrt.
  // "NICHT gesendet" nur, wenn das sicher ist - sonst "Antwort unklar", damit
  // niemand blind ein zweites Mal alarmiert. onlyIds = Nachsendung nur an
  // diese Empfänger (nie ersatzweise an alle), origAt = Server-Zeit (s) des
  // ursprünglichen Versands. expect_demo geht IMMER mit.
  async function sendNasAlarm(action, expect, onlyIds = null, origAt = 0) {
    if (action !== 'alarm' && action !== 'false_alarm') return outcome(false, 'Unbekannte Aktion – nichts gesendet.', 'error');
    if (state.alarmInFlight) return outcome(false, 'Es läuft bereits ein Versand – bitte dessen Ergebnis abwarten.', 'error');
    const what = L.whatOf(action);
    const resend = onlyIds !== null && onlyIds !== undefined;
    set({ alarmInFlight: true, busyCount: state.busyCount + 1, confirmNote: null });
    // Verwirft der Browser die Seite vor der Antwort (iOS beim Wechsel in die
    // Telefon-App), weiß die neu geladene Seite so: Ergebnis unbekannt.
    markSend(action, (Date.now() / 1000 + state.serverOffset) * 1000);
    showNote(`${what} wird gesendet… (kann bis zu einer Minute dauern – Seite nicht schließen)`, '');
    try {
      const fields = { action, expect_demo: expect === null || expect === undefined ? undefined : String(expect) };
      if (resend) {
        fields.only_ids = Array.isArray(onlyIds) ? onlyIds.join(',') : String(onlyIds);
        // So trägt die Nachsendung die Uhrzeit des ERSTEN Versands.
        if (origAt > 0) fields.orig_at = String(Math.floor(origAt));
      }
      const data = await api.post(fields, api.TIMEOUT.ALARM);
      return showSendResult(action, what, data, resend ? { ids: onlyIds, origAt } : null);
    } catch (err) {
      const kind = err instanceof api.ApiError ? err.kind : 'network';
      let text;
      let unclear = false;
      if (kind === 'auth') {
        text = `${what} NICHT gesendet – Sitzung abgelaufen, bitte neu anmelden.`;
      } else if (kind === 'csrf') {
        text = `${what} NICHT gesendet – ${api.csrfHint()}.`;
      } else if (kind === 'readonly') {
        text = `${what} NICHT gesendet – ${err.message || 'nur Lesezugriff'}`;
      } else if (kind === 'mode_changed') {
        applyModeChanged(err);
        text = err.message || `${what} NICHT gesendet – der Demo-/LIVE-Modus hat sich geändert. Bitte Lage prüfen und neu auslösen.`;
      } else if (kind === 'http' && err.status >= 400 && err.status < 500) {
        // Vom Server abgelehnt, bevor etwas rausging.
        text = `${what} NICHT gesendet – ${err.message || `HTTP ${err.status}`}`;
      } else {
        // Zeitlimit, abgerissene Verbindung, 5xx oder kaputte Antwort: Der
        // Server kann bereits (teilweise) gesendet haben.
        unclear = true;
        let detail = 'Verbindung abgebrochen';
        if (kind === 'timeout') detail = 'Zeitüberschreitung';
        else if (kind === 'http') detail = `HTTP ${err.status}${err.message ? `: ${err.message}` : ''}`;
        text = `Antwort unklar (${detail}) – ${what} wurde evtl. gesendet. Erst Verlauf prüfen, nicht sofort erneut auslösen!`;
      }
      // Eine sicher NICHT rausgegangene Nachsendung wird wieder angeboten
      // (mit neuer Bestätigung) - nach "unklar" bewusst nicht. Der Merker
      // „ohne Ergebnis“ bleibt nur nach "unklar" stehen.
      if (!unclear) clearSendMark();
      showNote(text, unclear ? 'warn' : 'fail', resend && !unclear);
      if (unclear) {
        UNCLEAR_RECHECK_MS.forEach((ms) => setTimeout(() => { refreshLog(); refreshAlarmInfo(); }, ms));
      }
      return outcome(false, text, unclear ? 'warn' : 'error');
    } finally {
      set({ alarmInFlight: false, busyCount: Math.max(0, state.busyCount - 1) });
      refreshStatus();
      refreshLog();
      refreshAlarmInfo();
    }
  }

  // ---- Einfache Aktionen ---------------------------------------------------
  // EIN Muster: Zähler laufender Aktionen hoch, POST, Ergebnis als
  // {ok, text, kind}, danach nachladen, was die Aktion verändert haben kann.
  // o.slice: Bereich, dessen Bedienelemente die Aktion verändert ('keys',
  // 'notify', 'settings') - siehe freshen().
  async function runAction(fields, opts) {
    const o = opts || {};
    let failed = true;
    busyUp();
    try {
      const data = await api.post(fields, o.timeoutMs || api.TIMEOUT.POST);
      failed = !data.ok;
      if (o.onData) o.onData(data);
      const text = o.text ? o.text(data) : (data.message || (data.ok ? (o.okText || 'Gespeichert.') : 'Fehler.'));
      return outcome(!!data.ok, text, api.kindOf(data));
    } catch (err) {
      applyModeChanged(err);
      return outcome(false, api.errorText(err), api.errorKind(err));
    } finally {
      busyDown();
      if (failed && o.slice) freshen(o.slice);
      (o.after || []).forEach((fn) => fn());
    }
  }

  // Nicht gespeichert: Ein umgestelltes Bedienelement (Schalter, Auswahl,
  // Regler) zeigt sonst weiter den Wert, den die Person gewählt hat - der
  // Server hat aber den alten, und unveränderte Daten behalten ihre Referenz
  // (keep), also zeichnete nichts neu ("Box offline" sähe eingeschaltet aus,
  // obwohl die Meldung aus ist). Deshalb: neue Referenz für den Bereich plus
  // Revisionszähler (state.rev[slice]), an dem Ansichten ihren lokalen
  // Bedienzustand verwerfen können (z.B. als key).
  function freshen(slice) {
    const patch = { rev: Object.assign({}, state.rev, { [slice]: (state.rev[slice] || 0) + 1 }) };
    if (state[slice] !== null && state[slice] !== undefined) patch[slice] = JSON.parse(JSON.stringify(state[slice]));
    set(patch);
  }

  // Doppelklick-Schutz für TEST, DEMO-ALARM, Abbrechen, Hinzufügen und den
  // Demo-Schalter: Läuft noch eine Aktion, wird nichts angelegt. Die
  // Alarm-Knöpfe hängen NICHT daran (ein langsamer Test-Push darf den Alarm
  // nicht sperren).
  const refusedBusy = () => Promise.resolve(outcome(false, BUSY_TEXT, 'error'));

  // Befehl an die Box (TEST bzw. im Demo-Modus ALARM): Die Befehlszeile zeigt
  // ihn ab jetzt - "Befehl angelegt." wäre nur eine Doppelung.
  function enqueue(fields) {
    clearConfirmNote();
    return runAction(fields, {
      text: (data) => (data.ok ? '' : (data.message || 'Fehler.')),
      after: [refreshStatus, refreshLog]
    });
  }

  function enqueueTest() {
    if (state.busyCount > 0) return refusedBusy();
    return enqueue({ action: 'enqueue', type: 'TEST' });
  }

  // DEMO-Alarm über die Box: teilt sich die Befehls-Warteschlange mit TEST
  // und sperrt währenddessen die Alarm-Knöpfe.
  async function enqueueBoxAlarm(expect) {
    if (state.alarmInFlight) return outcome(false, 'Es läuft bereits ein Versand – bitte dessen Ergebnis abwarten.', 'error');
    if (state.busyCount > 0) return refusedBusy();
    set({ alarmInFlight: true });
    try {
      return await enqueue({ action: 'enqueue', type: 'ALARM', expect_demo: expect === null || expect === undefined ? undefined : String(expect) });
    } finally {
      set({ alarmInFlight: false });
    }
  }

  function cancelCommand() {
    if (state.busyCount > 0) return refusedBusy();
    return runAction({ action: 'cancel' }, { okText: 'Befehl abgebrochen.', after: [refreshStatus, refreshLog] });
  }

  function demoSet(enabled, id) {
    if (state.busyCount > 0) return refusedBusy();
    if (!state.demo) return Promise.resolve(outcome(false, 'Der Demo-Zustand ist noch nicht geladen – bitte kurz warten.', 'error'));
    const fields = { action: 'demo_set', enabled: enabled ? '1' : '0' };
    if (enabled) {
      if (id === undefined || id === null || id === '') {
        return Promise.resolve(outcome(false, 'Bitte zuerst einen Empfänger in der Liste anlegen und als Test-Empfänger auswählen.', 'error'));
      }
      fields.id = String(id);
    }
    // Kein slice: Der Demo-Zustand ändert sich nur über updateDemo (sonst
    // ginge eine offene Alarm-Frage am Modus-Abgleich vorbei); der Knopf hat
    // keinen eigenen Bedienzustand, den ein Fehlschlag zurücksetzen müsste.
    return runAction(fields, {
      onData: (data) => { if (data.ok && data.demo) updateDemo(data.demo); },
      after: [refreshStatus, refreshKeys, refreshLog]
    });
  }

  // Eine Aktion an EINEM Empfänger; danach Liste und Verlauf nachladen.
  function keyAction(fields, opts) {
    return runAction(fields, Object.assign({ slice: 'keys', after: [refreshKeys, refreshLog] }, opts));
  }

  // Neue id im Ergebnis (keys_add liefert keine): nach dem Nachladen der
  // Liste der Eintrag, den es vorher nicht gab - für "Test-Push senden".
  async function keyAdd(label, key, phone) {
    if (state.busyCount > 0) return refusedBusy();
    const before = new Set((keyList() || []).map((k) => Number(k.id)));
    const fields = { action: 'keys_add', label: String(label || '').trim(), key: String(key || '').trim() };
    const tel = String(phone || '').trim();
    if (tel) fields.phone = tel;
    const res = await runAction(fields, { after: [refreshLog] });
    if (!res.ok) {
      refreshKeys();   // nicht abwarten: die Fehlermeldung soll sofort stehen
      return res;
    }
    await refreshKeys();
    const added = (keyList() || []).filter((k) => !before.has(Number(k.id)));
    res.id = added.length === 1 ? Number(added[0].id) : null;
    return res;
  }

  const keyDelete = (id) => keyAction({ action: 'keys_delete', id: String(id) });
  const keyMute = (id, muted) => keyAction({ action: 'keys_mute', id: String(id), muted: muted ? '1' : '0' });
  const keyPermanent = (id, on) => keyAction({ action: 'keys_set_mute_permanent', id: String(id), permanent: on ? '1' : '0' });
  const keyVolume = (id, vol) => keyAction({ action: 'keys_set_mute_volume', id: String(id), volume: String(vol) });
  const keyRename = (id, label) => keyAction({ action: 'keys_rename', id: String(id), label: String(label || '').trim() });
  const keyReplace = (id, key) => keyAction({ action: 'keys_replace_key', id: String(id), key: String(key || '').trim() });
  const keyPhone = (id, phone) => keyAction({ action: 'keys_set_phone', id: String(id), phone: String(phone || '').trim() });
  // Neue Kurzbefehl-Links (neuer Geheim-Token): Die bisherigen Links gelten
  // danach nicht mehr. Den neuen Token bringt das Nachladen der Liste.
  const keyNewLinks = (id) => keyAction({ action: 'keys_new_mute_token', id: String(id) });

  // Abmelden von Hand: Was dieses Gerät sich gemerkt hat (Namen der zuletzt
  // nicht Erreichten, Merker „Versand ohne Ergebnis“), geht mit - sonst läse
  // es der Nächste an diesem Browser. Design und Browser-Hinweis bleiben
  // (nichts Persönliches). Läuft die Sitzung nur AB (401), bleibt die Liste
  // bewusst stehen: Sie wird nach der Neuanmeldung noch gebraucht.
  function forgetDevice() {
    writeStored(UNREACHED_STORE, null);
    writeStored(SEND_STORE, null);
  }

  // Test-Push: höchstens einer gleichzeitig (der Versand dauert bis ~20 s).
  // slice: null - er ändert keine Listendaten; scheitert er, darf er die
  // Bedienelemente der Empfänger (Regler, Telefon-Feld …) nicht zurücksetzen.
  async function keyTest(id) {
    if (state.keyTestInFlight) return outcome(false, 'Es läuft bereits ein Test-Push – bitte kurz warten.', 'error');
    set({ keyTestInFlight: true, keyTestId: String(id) });
    try {
      return await keyAction({ action: 'keys_test', id: String(id) }, { slice: null, timeoutMs: api.TIMEOUT.SEND_ONE, okText: 'Gesendet.' });
    } finally {
      set({ keyTestInFlight: false, keyTestId: null });
    }
  }

  // Meldungen an den Admin: der Wächter-Hinweis im Status hängt an zwei
  // dieser Einstellungen - deshalb auch den Status neu holen.
  function notifySet(type, key, value) {
    return runAction({ action: 'notify_set', type: String(type), key: String(key), value: String(value) },
      { slice: 'notify', after: [refreshNotify, refreshLog, refreshStatus] });
  }

  async function notifyTest(type) {
    if (state.probeInFlight) return outcome(false, 'Es läuft bereits eine Probe-Meldung – bitte kurz warten.', 'error');
    set({ probeInFlight: true, probeType: String(type) });
    try {
      return await runAction({ action: 'notify_test', type: String(type) }, { timeoutMs: api.TIMEOUT.SEND_ONE, okText: 'Gesendet.' });
    } finally {
      set({ probeInFlight: false, probeType: null });
    }
  }

  // "Automatisch wieder laut nach": ändert auch mute_until in der Liste.
  function settingsSet(key, value) {
    return runAction({ action: 'settings_set', key: String(key), value: String(value) },
      { slice: 'settings', after: [refreshSettings, refreshKeys, refreshLog] });
  }

  // ---- Passkeys (Passkey-Spec §5.2–§5.5, §12) --------------------------------
  // Sätze zu den codes der Ablehnungen, die nicht schon passkey.js kennt.
  const PASSKEY_DELETE_TEXT = {
    not_found: 'Diesen Passkey gibt es nicht mehr.',
    passkey_off: 'Passkeys sind auf diesem Server gerade nicht möglich.'
  };

  // Ablehnungen, nach denen sich die Liste geändert haben kann (Höchstzahl,
  // schon vorhanden, aus) - dann nachladen. Nach password/blocked/busy/label
  // ist die Liste dieselbe.
  const PASSKEY_RELOAD_CODES = ['passkey_limit', 'passkey_exists', 'passkey_off'];

  // Ergebnis von FW.passkey.prepare/create als {ok, text, kind, code}. Ein
  // Abbruch im Browser ist kein Fehler (kind info). afterCreate: Der Browser
  // hat schon angelegt - jede Antwort außer Abbruch und Abmeldung (auch eine
  // unklare) kann die Liste geändert haben.
  function passkeyOutcome(res, okText, afterCreate) {
    if (res && res.ok) return outcome(true, okText, 'ok');
    const code = res && typeof res.code === 'string' ? res.code : 'error';
    const kind = code === 'browser' && res.error === 'NotAllowedError' ? 'info'
      : (code === 'timeout' || code === 'network' ? 'warn' : 'error');
    const reload = afterCreate ? (code !== 'browser' && code !== 'auth') : PASSKEY_RELOAD_CODES.includes(code);
    if (reload) loadPasskeys();
    return Object.assign(outcome(false, (res && res.message) || 'Fehler.', kind), { code });
  }

  const passkeyMissing = () => Object.assign(outcome(false, 'Passkeys werden von dieser Seite nicht unterstützt – bitte neu laden.', 'error'), { code: 'error' });

  // Schritt 1 der Anlage: Name und Passwort gehen nur durch - das Passwort
  // landet nie im Zustand. Liefert zusätzlich publicKey für Schritt 2.
  async function preparePasskey(label, password) {
    if (!FW.passkey) return passkeyMissing();
    const res = await FW.passkey.prepare(String(label || '').trim(), String(password || ''));
    if (res && res.ok) return Object.assign(outcome(true, '', 'ok'), { publicKey: res.publicKey });
    return passkeyOutcome(res, '');
  }

  // Schritt 2: MUSS direkt im Klick aufgerufen werden - create() des
  // Browsers läuft noch in diesem Aufruf (kein await davor).
  function createPasskey(publicKey, label) {
    if (!FW.passkey) return Promise.resolve(passkeyMissing());
    const name = String(label || '').trim();
    return FW.passkey.create(publicKey, name).then((res) => {
      const out = passkeyOutcome(res, `Passkey „${name}“ angelegt.`, true);
      if (out.ok) {
        loadPasskeys();
        refreshLog();
      }
      return out;
    });
  }

  // Löschen: erst die Rückfrage (rot, ohne Halten, Fokus auf „Abbrechen“ -
  // ui.ConfirmSheet), aus dem Stand der geladenen Liste. Liefert die id der
  // Bestätigung (null: unbekannter Passkey). onResult bekommt das Ergebnis
  // {ok, text, kind}. War es der Passkey dieser Sitzung, ist sie danach
  // beendet: derselbe Weg wie bei einer 401 (handleAuthLoss).
  function deletePasskey(id, onResult) {
    const list = Array.isArray(state.passkeys.list) ? state.passkeys.list : [];
    const entry = list.find((e) => e && String(e.id) === String(id));
    if (!entry || state.authLost) return null;
    const q = L.passkeyDeleteQuestion(entry, !state.readOnly);
    const run = () => removePasskey(entry).then((res) => {
      if (typeof onResult === 'function') {
        try { onResult(res); } catch (err) { report(err); }
      }
      return res;
    });
    return openConfirm({ title: q.title, text: q.text, confirmLabel: 'Ja, löschen', hold: false, onConfirm: run });
  }

  // Satz zu einer Ablehnung des Löschens: der des Servers, sonst der zum
  // code; '' = keiner (dann der allgemeine Text).
  function deleteRefusalText(data) {
    if (!data || typeof data !== 'object') return '';
    const message = typeof data.message === 'string' ? data.message : '';
    const code = typeof data.code === 'string' ? data.code : '';
    return message || PASSKEY_DELETE_TEXT[code] || '';
  }

  async function removePasskey(entry) {
    let failed = true;
    busyUp();
    try {
      const data = await api.post({ action: 'passkey_delete', id: String(entry.id) });
      if (!data.ok) return outcome(false, deleteRefusalText(data) || 'Fehler.', 'error');
      failed = false;
      // Gleich aus der Liste - auch wenn danach kein Nachladen folgt
      // (eigene Sitzung beendet).
      if (Array.isArray(state.passkeys.list)) {
        setPasskeys({ list: state.passkeys.list.filter((e) => !(e && String(e.id) === String(entry.id))) });
      }
      if (data.ended_own_session === true) {
        handleAuthLoss();
        return outcome(true, `Passkey „${entry.label}“ gelöscht – du bist abgemeldet.`, 'ok');
      }
      return outcome(true, `Passkey „${entry.label}“ gelöscht.`, 'ok');
    } catch (err) {
      const text = err instanceof api.ApiError && err.kind === 'http' ? deleteRefusalText(err.data) : '';
      if (text) return outcome(false, text, 'error');
      return outcome(false, api.errorText(err), api.errorKind(err));
    } finally {
      busyDown();
      if (failed) freshen('passkeys');
      if (!state.authLost) {
        loadPasskeys();
        refreshLog();
      }
    }
  }

  // ---- Verlauf -------------------------------------------------------------
  // opts.clearQuery: die Suche leeren (Filter aus der Adresse, z.B. über
  // „Letzter Alarm“ - eine alte Suche würde die Alarme sonst verstecken);
  // auch beim gleichen Filter. Filterwechsel per Hand behält die Suche.
  function setLogFilter(filter, opts) {
    const f = L.LOG_FILTERS.includes(filter) ? filter : 'all';
    const clear = opts && opts.clearQuery ? { query: '' } : {};
    if (f === state.log.filter) {
      if (clear.query === '' && state.log.query) setLog(clear);
      return;
    }
    setLog(Object.assign({ filter: f, limit: L.LOG_STEP, entries: null, more: false, error: '', moreFailed: false, loadingMore: false }, clear));
    refreshLog();
  }

  // „Im Verlauf prüfen“ (nach „Antwort unklar“ bzw. „ohne Ergebnis“): Alarme,
  // ohne Suche, und IMMER frisch geladen - der gemerkte Stand vom letzten
  // Besuch enthielte den neuen Versand evtl. noch nicht und läse sich wie
  // „nichts gesendet“. Den Abruf stößt der Seitenwechsel an (setRoute);
  // steht der Verlauf schon da, sofort.
  function verifyInLog() {
    setLog({ filter: 'alarm', limit: L.LOG_STEP, entries: null, more: false, error: '', moreFailed: false, loadingMore: false, query: '' });
    if (state.authLost) {
      setLog({ error: 'Abgemeldet – zum Prüfen des Verlaufs bitte neu anmelden.' });
      return;
    }
    if (wantsLog(state)) refreshLog();
  }

  // Suche: filtert clientseitig die geladenen Einträge (L.logMatches).
  function setLogQuery(query) {
    setLog({ query: String(query || '') });
  }

  // Läuft schon ein „Ältere laden“, tut ein weiterer Aufruf nichts (sonst
  // wüchse der Umfang bei Doppeltipp um 50). Fertig ist es mit der Antwort
  // (loadLog) oder einem Fehler.
  function loadMoreLog() {
    if (state.log.loadingMore || !state.log.more) return;
    setLog({ limit: Math.min(L.LOG_MAX, state.log.limit + L.LOG_STEP), loadingMore: true, error: '' });
    refreshLog();
  }

  // ---- Start ---------------------------------------------------------------
  let wired = false;
  // opts aus den meta-Tags der Seite: role, user, csrf, publicBase, muteMax.
  function init(opts) {
    const o = opts || {};
    stop();
    closeConfirm();
    state = initialState(o);
    memo = { from: null, out: null };
    mismatchPair = '';
    lastAlarmMark = null;
    watchKey = null;
    api.setCsrf(String(o.csrf || ''));
    const restored = restoreUnreached();
    const pending = restoreSendMark();
    set({ unreached: restored, browserAlert: readStored(BROWSER_ALERT_STORE) === '1' });
    // Gemerkte nicht Erreichte (z.B. vor einem Neuladen nach Ablauf der
    // Anmeldung) wieder anzeigen - samt Nachsende-Angebot. Ging der letzte
    // Versand ohne eindeutiges Ergebnis zu Ende (unklar oder Seite vorher
    // verworfen), gibt es KEIN Angebot: erst Verlauf prüfen (Spec §7.4).
    if (pending) showNote(L.sendMarkerNote(pending), 'warn', false);
    else if (restored) showNote(RESTORED_NOTE, 'warn', true);
    if (!wired) {
      wired = true;
      api.onAuthLoss(handleAuthLoss);
      // Bei einem CSRF-Fehler sofort den Status neu holen - er bringt das
      // aktuelle Token mit (kein automatischer Neuversuch der Aktion).
      api.onCsrfError(() => { refreshStatus(); });
      const doc = root.document;
      if (doc && typeof doc.addEventListener === 'function') doc.addEventListener('visibilitychange', handleVisibility);
      if (typeof root.addEventListener === 'function') {
        root.addEventListener('pageshow', heal);
        root.addEventListener('focus', heal);
      }
    }
  }

  FW.store = {
    INTERVAL, STALE_AFTER_MS, env,
    init, start, stop, tick, getState, subscribe, useStore, derive, setRoute,
    refreshAll, refreshStatus, refreshKeys, refreshLog, refreshAlarmInfo, refreshNotify, refreshSettings,
    openConfirm, closeConfirm, confirmNow, confirmAlarm, confirmResend, clearConfirmNote,
    enqueueTest, enqueueBoxAlarm, cancelCommand, sendNasAlarm, clearResult, dismissResult,
    demoSet, keyAdd, keyDelete, keyMute, keyPermanent, keyVolume, keyTest, keyRename, keyReplace, keyPhone, keyNewLinks,
    notifySet, notifyTest, settingsSet, forgetDevice,
    loadPasskeys, preparePasskey, createPasskey, deletePasskey,
    setLogFilter, setLogQuery, loadMoreLog, verifyInLog,
    setBrowserAlert, onTransition
  };
})(typeof window !== 'undefined' ? window : globalThis);
