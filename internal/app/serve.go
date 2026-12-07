package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"fwalarm/internal/alarmto"
	"fwalarm/internal/alive"
	"fwalarm/internal/bark"
	"fwalarm/internal/bg"
	"fwalarm/internal/box"
	"fwalarm/internal/clock"
	"fwalarm/internal/config"
	"fwalarm/internal/control"
	"fwalarm/internal/core"
	"fwalarm/internal/dashapi"
	"fwalarm/internal/model"
	"fwalarm/internal/mutelink"
	"fwalarm/internal/notify"
	"fwalarm/internal/store"
	"fwalarm/internal/watch"
	"fwalarm/internal/web"
)

// ServeOptions sind die Angaben für Serve.
type ServeOptions struct {
	ConfigPath   string       // config.toml
	LastGoodPath string       // Kopie der letzten gültigen Fassung, gelesen, wenn config.toml nicht ladbar ist
	Version      string       // Stand des Programms (fw-alarm version)
	Log          *slog.Logger // nil = Text auf stdout
	Access       io.Writer    // Zugriffsprotokoll; nil = stdout

	// wrapListener: nur für die Tests dieses Pakets (von außen nicht
	// erreichbar) – legt eine Hülle um den Lauscher von listen ("http") und
	// den des Steuer-Zugangs ("control"), um ein unerwartetes Ende beim
	// Annehmen zu prüfen. nil = die Lauscher, wie sie sind.
	wrapListener func(which string, ln net.Listener) net.Listener
}

// Serve ist der Server (fw-alarm serve). Start: Konfiguration (sonst die
// Kopie) → Datenordner mit Sperre (ein zweiter Server dort: Abbruch) →
// Steuer-Socket (ein verwaister wird ersetzt) → listen → Kopie der
// Konfiguration in den Datenordner → Meldungen über Störungen des Servers
// und unterbrochene Versände → Anfragen → READY=1 an systemd. Er läuft, bis
// ctx endet (Signal), fw-alarm stop kommt oder der HTTP-Server bzw. der
// Steuer-Zugang unerwartet endet (dann mit Fehler). Beim Beenden (Schritte
// unten): STOPPING=1, Prüf-Lauf, offene Anfragen samt laufendem "Alarm an
// alle" und die Arbeit nebenher laufen zu Ende (zusammen höchstens 40 s),
// kein reload/flush/check mehr, letztes Lebenszeichen, Ablage schließen
// (alles sichern, Sperre frei), zuletzt der Steuer-Socket. Neben den
// Anfragen laufen der Prüf-Lauf (internal/watch) und – unter systemd – der
// Watchdog mit der Selbst-Probe. Gelöscht wird eine Socket-Datei nur,
// solange sie noch die eigene ist. nil nach einem geordneten Ende; ein
// Fehler, wenn der Start scheiterte, der Server unerwartet endete oder beim
// Beenden nicht alles gesichert wurde. Gibt die Ablage hängende Schreiber
// auf (store.ErrWritersHang), bleibt der Steuer-Socket offen: Erst das Ende
// des Prozesses schließt ihn und gibt server.lock frei – fw-alarm stop
// meldet so nie "fort", solange die Sperre noch gilt.
func Serve(ctx context.Context, o ServeOptions) error {
	log := o.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(os.Stdout, nil))
	}
	access := o.Access
	if access == nil {
		access = os.Stdout
	}
	clk := clock.Real()

	prov, err := config.NewProvider(o.ConfigPath, o.LastGoodPath, clk, log)
	if err != nil {
		return fmt.Errorf("Konfiguration nicht ladbar: %w", err)
	}
	cfg := prov.Get()

	// Von Hand als root gestartet, legte der Server seine Dateien als root
	// an – der Dienst könnte sie danach nicht lesen (wie state-bump).
	if err := serveTarget(cfg.StateDir, os.Geteuid()); err != nil {
		return fmt.Errorf("Start abgebrochen – %w", err)
	}

	st, info, err := store.Open(cfg.StateDir, store.OSFS(), clk, log)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			return fmt.Errorf("Start abgebrochen – %w (%s)", err, cfg.StateDir)
		}
		return fmt.Errorf("Datenordner %s: %w", cfg.StateDir, err)
	}
	startedAt := clk.Now()
	closeStore := func() error {
		cctx, cancel := context.WithTimeout(context.Background(), closeLimit)
		defer cancel()
		if err := st.Close(cctx); err != nil {
			return fmt.Errorf("beim Beenden nicht alles gesichert: %w", err)
		}
		return nil
	}

	c := &core.Core{
		Cfg:     prov.Get,
		CfgOK:   prov.OK,
		Store:   st,
		Bark:    bark.New(prov.Get, clk, log),
		Clock:   clk,
		Bg:      bg.New(log),
		Log:     log,
		Version: o.Version,
	}
	watchConfig(c, prov)
	setLoginNotices()
	checker := watch.New(c, startedAt)
	checker.ApplyStart(info)
	// Die Abschnitte des vollen Laufs in der Reihenfolge von
	// cron/check_offline.php, "Box offline/wieder da" auch im Minutentakt.
	watch.NewChecks().Register(checker)
	rt := web.NewRouter(c)
	routes(c, rt, startedAt)

	stopRequested := make(chan struct{})
	var stopOnce sync.Once
	// stopping endet, sobald das Beenden beginnt: Ein laufendes flush bricht
	// dann ab. ops lässt reload und flush nur zu, solange der Server nicht
	// schon schließt – danach fasst über den Steuer-Zugang nichts mehr den
	// Datenordner an.
	stopping, stopNow := context.WithCancel(context.Background())
	defer stopNow()
	var ops gate
	hooks := control.Hooks{
		// Ein voller Prüf-Lauf: hinter derselben Schranke wie flush und reload
		// (er fasst den Datenordner an) – sobald der Server schließt, keiner
		// mehr. Läuft schon einer, kommt dessen Zeile.
		Check: func(ctx context.Context) (string, error) {
			if !ops.enter() {
				return "", errStopping
			}
			defer ops.leave()
			line, err := checker.Full(ctx)
			if errors.Is(err, watch.ErrStopped) {
				return "", errStopping
			}
			return line, err
		},
		Health: func() control.Health { return health(c, prov, info) },
		Flush: func(ctx context.Context) error {
			if !ops.enter() {
				return errStopping
			}
			defer ops.leave()
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			defer context.AfterFunc(stopping, cancel)()
			return st.Flush(ctx)
		},
		Reload: func() error {
			if !ops.enter() {
				return errStopping
			}
			defer ops.leave()
			return prov.Reload()
		},
		Stop: func() { stopOnce.Do(func() { close(stopRequested) }) },
	}

	ctlLn, err := control.ListenUnix(cfg.ControlSocket)
	if err != nil {
		return errors.Join(fmt.Errorf("Steuer-Zugang: %w", err), closeStore())
	}
	httpLn, httpSock, err := listen(cfg.Listen)
	if err != nil {
		closeSocket(ctlLn, log)
		return errors.Join(fmt.Errorf("listen = %q: %w", cfg.Listen, err), closeStore())
	}
	if err := prov.KeepCopies(cfg.StateDir); err != nil {
		log.Warn("Kopie der Konfiguration nicht geschrieben", "err", err)
	}
	// Meldungen über Störungen des Servers selbst (Rücksprung, verworfene
	// Laufzeitdaten, Notbetrieb, fehlerhafte Konfiguration): erst jetzt, da
	// der Start nicht mehr scheitern kann – sie werden sofort versucht, und
	// erst Run wartet beim Beenden auf diesen Versuch. Vor dem Steuer-Zugang
	// (reload) und dem Konfig-Prüfer.
	//
	// Zuerst ein Versand, der beim letzten Ende lief: Eintrag und Meldung –
	// nie ein Nachsenden. Vor dem ersten Annehmen (kein eigener Versand
	// läuft) und vor OnStart (die Meldung darf erst hinaus, wenn Eintrag und
	// Vormerkung gesichert sind).
	reportInterrupted(c, checker)
	prov.OnChange(checker.OnConfig)
	checker.OnStart(info)
	checker.OnConfig(prov.OK())
	// Was die Server annehmen; Schließen schließt immer auch das Original.
	var httpAccept, ctlAccept net.Listener = httpLn, ctlLn
	if o.wrapListener != nil {
		httpAccept, ctlAccept = o.wrapListener("http", httpLn), o.wrapListener("control", ctlLn)
	}

	ctlCtx, ctlCancel := context.WithCancel(context.Background())
	// keepControl: Die Ablage hängt – der Steuer-Socket bleibt offen, bis der
	// Prozess endet (siehe unten).
	keepControl := false
	defer func() {
		if !keepControl {
			ctlCancel()
		}
	}()
	ctlDone := make(chan error, 1)
	go func() { ctlDone <- control.ServeListener(ctlCtx, ctlAccept, hooks, log) }()

	provCtx, provCancel := context.WithCancel(context.Background())
	defer provCancel()
	provDone := make(chan struct{})
	go func() {
		defer close(provDone)
		prov.Run(provCtx)
	}()

	// Der Prüf-Lauf: Lebenszeichen jede Minute, volle Läufe und Minutentakt.
	watchCtx, watchCancel := context.WithCancel(context.Background())
	defer watchCancel()
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		defer func() {
			if r := recover(); r != nil { // Run fängt seine Schleifen selbst; dies ist der Rahmen
				log.Error("Laufzeitfehler im Prüf-Lauf abgefangen – er steht bis zum Neustart", "art", fmt.Sprintf("%T", r))
			}
		}()
		checker.Run(watchCtx)
	}()

	// Zugriffsprotokoll und Zählung der laufenden Handler um die Tabelle;
	// die Selbst-Probe trägt eine Kennung, die nur dieser Prozess kennt.
	probeToken := model.NewUID()
	alog := newAccessLog(access, clk, func() *time.Location { return prov.Get().Location() }, probeToken)
	defer alog.stop(time.Second) // auch nach einem frühen Ende
	handlers := newInflight()
	srv := rt.Server(httpSock != nil)
	srv.Handler = alog.wrap(handlers.wrap(srv.Handler))
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Serve(httpAccept) }()

	// systemd: bereit, sobald listen offen ist und angenommen wird; danach
	// alle 30 s die Selbst-Probe und WATCHDOG=1, solange sie antwortet.
	sd := newSdNotifier(os.Getenv)
	if err := sd.send("READY=1"); err != nil {
		log.Warn("Meldung an systemd nicht gesendet", "meldung", "READY=1", "err", err)
	}
	wdCtx, wdCancel := context.WithCancel(context.Background())
	defer wdCancel()
	wdDone := make(chan struct{})
	go func() {
		defer close(wdDone)
		if !sd.enabled() {
			return
		}
		defer func() {
			if r := recover(); r != nil { // die Probe fängt nichts selbst; dies ist der Rahmen
				log.Error("Laufzeitfehler im Watchdog abgefangen – kein Lebenszeichen mehr an systemd", "art", fmt.Sprintf("%T", r))
			}
		}()
		runWatchdog(wdCtx, clk, log, newProbe(cfg.Listen, probeToken).ok, sd.send)
	}()

	log.Info("Server läuft", "version", o.Version, "adresse", httpLn.Addr().String(),
		"steuer", cfg.ControlSocket, "datenordner", cfg.StateDir, "start", info.Mode.String(),
		"konfiguration_ok", prov.OK())

	srvEnded, ctlEnded, runErr := waitForStop(ctx, stopRequested, srvDone, ctlDone, log)
	stopNow()

	// Beenden, in dieser Reihenfolge – ist der Steuer-Socket fort (darauf
	// wartet fw-alarm stop), fasst dieser Server weder den Datenordner noch
	// einen der beiden Socket-Pfade mehr an. Ein Signal oder ein stop, das
	// jetzt noch kommt, ändert nichts: Hier wartet nichts mehr darauf, und
	// jedes Warten unten endet von selbst (Frist, oder der Server ist schon
	// fort und wird nicht noch einmal abgewartet).
	// 0. systemd erfährt, dass der Dienst endet; kein Watchdog mehr (eine
	//    laufende Probe bricht ab).
	if err := sd.send("STOPPING=1"); err != nil {
		log.Warn("Meldung an systemd nicht gesendet", "meldung", "STOPPING=1", "err", err)
	}
	wdCancel()
	<-wdDone
	// 1. Zu Ende laufen lassen, zusammen höchstens 40 s (drain): HTTP nimmt
	//    sofort keine neuen Verbindungen mehr an (offene Anfragen, auch ein
	//    laufender "Alarm an alle", laufen zu Ende), daneben der Prüf-Lauf
	//    (kein neuer, ein laufender bricht ab; Run schreibt danach ein
	//    Lebenszeichen), dann die Arbeit nebenher (Core.Bg). Nach der
	//    Frist: HTTP hart zu, noch laufende
	//    Handler höchstens 2 s – was sie danach schreiben, lehnt die
	//    geschlossene Ablage ab.
	watchCancel()
	drain(drainParts{clk: clk, log: log, watch: watchDone, srv: srv, handlers: handlers, bg: c.Bg})
	if !srvEnded { // sonst hat waitForStop sein Ergebnis schon genommen
		if err := <-srvDone; !errors.Is(err, http.ErrServerClosed) {
			log.Warn("HTTP-Server endete beim Beenden mit einem Fehler", "err", err)
		}
	}
	// Der Socket von listen ist zu (seine Datei fort, wenn sie noch die eigene ist).
	if err := httpLn.Close(); err != nil && httpSock != nil {
		log.Warn("Socket von listen nicht sauber geschlossen", "pfad", httpSock.Path(), "err", err)
	}
	alog.stop(time.Second)
	// 2. Kein reload, flush oder check mehr (laufende werden abgewartet).
	ops.close()
	// 3. Der Prüfer der Konfiguration (er schreibt die Kopie).
	provCancel()
	<-provDone
	// 4. Das letzte Lebenszeichen, dann die Ablage: alles sichern, Sperre frei.
	st.Lifebeat()
	closeErr := closeStore()
	if closeErr != nil {
		log.Error("Ablage nicht sauber geschlossen", "err", closeErr)
	}
	if errors.Is(closeErr, store.ErrWritersHang) {
		// server.lock gilt, bis der Prozess endet: Der Steuer-Socket bleibt
		// offen, bis main beendet – erst dann sieht fw-alarm stop den
		// Server fort, und ein Nachfolger findet die Sperre frei.
		keepControl = true
		log.Error("Ablage hängt – der Prozess endet jetzt, erst dann ist die Sperre frei")
		return errors.Join(runErr, closeErr)
	}
	// 5. Zuletzt der Steuer-Zugang.
	if !ctlEnded {
		ctlCancel()
		if err := <-ctlDone; err != nil {
			log.Warn("Steuer-Zugang endete mit Fehler", "err", err)
		}
	}
	log.Info("Server beendet")
	return errors.Join(runErr, closeErr)
}

// watchConfig beendet alle Sitzungen, sobald config.toml fehlerhaft wird
// (Spec §6.8) – einmal je Wechsel, nicht bei jeder Prüfung der noch
// fehlerhaften Datei: Wer sich danach mit den Passwörtern der letzten
// gültigen Fassung anmeldet, bleibt angemeldet. Ist sie schon beim Start
// fehlerhaft (Start mit der Kopie), gleich jetzt – eine Passwort-Änderung
// mit Tippfehler, die erst ein Neustart einliest, sperrt ein verlorenes Handy
// ebenso aus. Jede neue gültige Fassung räumt sofort die Sitzungen ab, deren
// Zugangsdaten nicht mehr passen (Spec §8: Passwort geändert – ein
// verlorenes Handy ist draußen, auch wenn es gerade nicht abfragt); die
// übrigen bleiben. Muss vor prov.Run und dem Steuer-Zugang (reload) laufen.
func watchConfig(c *core.Core, prov *config.Provider) {
	// "false" meldet der Provider nur beim Wechsel von gut auf fehlerhaft,
	// "true" bei jeder neuen gültigen Fassung. Die Meldung läuft unter seiner
	// Sperre; EndAll und SweepSessions lesen nur Get (erlaubt).
	prov.OnChange(func(ok bool) {
		if ok {
			web.SweepSessions(c)
			return
		}
		web.EndAll(c)
	})
	if !prov.OK() {
		web.EndAll(c)
	}
}

// loginNoticesOnce: Die Meldungen bei der Anmeldung sind Werte des Pakets
// web – gesetzt genau einmal, auch wenn Serve öfter läuft (Tests): Ein
// zweites Setzen, während ein anderer Server sie liest, wäre ein
// Wettlauf.
var loginNoticesOnce sync.Once

// setLoginNotices hängt die Meldungen bei der Anmeldung ein (Art
// login_success und login_lockout): web.Login ruft sie über Core.Bg, nachdem
// die Antwort feststeht. Vor dem ersten Annehmen von Anfragen aufzurufen.
func setLoginNotices() {
	loginNoticesOnce.Do(func() {
		web.OnLogin = notify.LoginNotice
		web.OnLockout = notify.LockoutNotice
	})
}

// routes trägt die dynamischen Adressen ein (die statischen Dateien hat
// NewRouter schon), jede mit den Sicherheits-Kopfzeilen: "/" wie index.php
// (bei Nginx die Index-Datei), classic.php leitet nur um.
func routes(c *core.Core, rt *web.Router, startedAt time.Time) {
	index := web.SecurityHeaders(c, web.IndexHandler(c))
	rt.Handle("/", index)
	rt.Handle("/index.php", index)
	rt.Handle("/classic.php", web.SecurityHeaders(c, web.ClassicHandler()))
	rt.Handle("/dashboard_api.php", web.SecurityHeaders(c, dashapi.Handler(c)))
	rt.Handle("/api/keys.php", web.SecurityHeaders(c, box.KeysHandler(c)))
	rt.Handle("/api/status.php", web.SecurityHeaders(c, box.StatusHandler(c)))
	rt.Handle("/api/poll.php", web.SecurityHeaders(c, box.PollHandler(c)))
	rt.Handle("/api/ack.php", web.SecurityHeaders(c, box.AckHandler(c)))
	rt.Handle("/api/mute.php", web.SecurityHeaders(c, mutelink.Handler(c)))
	rt.Handle("/api/alive.php", web.SecurityHeaders(c, alive.Handler(c, startedAt)))
}

// errStopping: reload, flush oder check, während der Server schon schließt.
var errStopping = errors.New("der Server wird gerade beendet")

// gate lässt Arbeit herein, bis close gerufen wird; close wartet auf die,
// die schon drin ist.
type gate struct {
	mu     sync.RWMutex
	closed bool
}

func (g *gate) enter() bool {
	g.mu.RLock()
	if g.closed {
		g.mu.RUnlock()
		return false
	}
	return true
}

func (g *gate) leave() { g.mu.RUnlock() }

func (g *gate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
}

// waitForStop wartet auf den Grund zum Beenden: Signal (ctx), fw-alarm stop
// – oder das unerwartete Ende des HTTP-Servers oder des Steuer-Zugangs. Ein
// Server, den niemand mehr fragen oder beenden kann, ist nicht gesund: Er
// beendet sich geordnet mit einem Fehler (systemd startet ihn neu).
// srvEnded/ctlEnded: Dessen Ergebnis ist schon genommen – der HTTP-Server
// bzw. der Steuer-Zugang ist fort und wird nicht noch einmal abgewartet.
func waitForStop(ctx context.Context, stop <-chan struct{}, srvDone, ctlDone <-chan error, log *slog.Logger) (srvEnded, ctlEnded bool, err error) {
	select {
	case <-ctx.Done():
		log.Info("Beenden angefordert (Signal)")
	case <-stop:
		log.Info("Beenden angefordert (fw-alarm stop)")
	case err := <-srvDone:
		log.Error("HTTP-Server unerwartet beendet – der Server beendet sich", "err", err)
		return true, false, fmt.Errorf("HTTP-Server unerwartet beendet: %w", err)
	case err := <-ctlDone:
		if err == nil {
			err = errors.New("ohne Fehlermeldung")
		}
		log.Error("Steuer-Zugang unerwartet beendet – der Server beendet sich", "err", err)
		return false, true, fmt.Errorf("Steuer-Zugang unerwartet beendet: %w", err)
	}
	return false, false, nil
}

// health ist die Antwort auf fw-alarm health (info: wie der Start verlief).
// Alles aus dem Speicher, gemessen beim Aufruf – auch die Probe-Sperre
// (Config.SendGuard(jetzt)), nie aus den Hinweisen beim Laden der Datei:
// Die nennten eine Sperre, die schon geendet hat.
func health(c *core.Core, prov *config.Provider, info store.StartInfo) control.Health {
	saved := c.Store.SaveHealth()
	state := "normal"
	if c.Store.Emergency() {
		state = "emergency"
	}
	alarm := alarmTargets(c)
	var hints []string
	if len(alarm.Targets) == 0 {
		hints = append(hints, "Ein Alarm erreichte gerade niemanden – keine gültigen Empfänger und keine Not-Liste der Konfiguration (bark_keys_alarm)")
	}
	hints = append(hints, healthHints(c, info, saved)...)
	passkeys, passkeysOK := c.Store.Passkeys()
	rp, _ := c.Cfg().PasskeyRP() // aus: ID leer
	return control.Health{
		Version:     c.Version,
		State:       state,
		SaveOK:      saved.Durable && saved.Volatile && saved.Sessions && saved.History && saved.Rescue,
		ConfigOK:    prov.OK(),
		Alarm:       alarm,
		Hints:       append(hints, prov.Hints()...),
		Passkeys:    len(passkeys.Entries),
		PasskeysOff: !passkeysOK,
		PasskeyRP:   rp.ID,
	}
}

// guardMark steht hinter einem Empfänger, den die Probe-Sperre gerade
// zurückhielte (ASCII wie die Texte an Bark).
const guardMark = " (Probe-Sperre: wuerde NICHT gesendet)"

// alarmTargets: an wen ein Alarm vom Dashboard JETZT ginge – aus
// alarmto.Now, derselben Rechnung wie beim Versand –, und ob die
// Probe-Sperre ihn zurückhielte (dieselbe Regel wie bark.PostMany: nur die
// Keys aus send_guard_keys gehen hinaus). Keys nur maskiert.
func alarmTargets(c *core.Core) *control.AlarmTargets {
	r := alarmto.Now(c)
	cfg := c.Cfg()
	keys, until, locked := cfg.SendGuard(c.Clock.Now())
	allowed := make(map[string]bool, len(keys))
	for _, k := range keys {
		allowed[k] = true
	}
	a := &control.AlarmTargets{Mode: "live", Source: r.Source, Guard: "aus"}
	if r.Demo {
		a.Mode = "demo"
	}
	if locked {
		a.Guard = fmt.Sprintf("aktiv bis %s (%d Keys)", until.In(cfg.Location()).Format("15:04"), len(keys))
	}
	for _, t := range r.Targets {
		name := strings.TrimSpace(t.Label)
		if name == "" {
			name = "(ohne Namen)"
		}
		line := name + " " + model.MaskKey(t.Key)
		if locked && !allowed[t.Key] {
			line += guardMark
		}
		a.Targets = append(a.Targets, line)
	}
	return a
}

// healthHints: was health über diesen Start und den Betrieb sagt, ohne dass
// der Server deshalb ungesund wäre (die Hinweise zur Konfiguration selbst
// kommen vom Provider).
func healthHints(c *core.Core, info store.StartInfo, saved store.SaveHealth) []string {
	var hints []string
	cfg := c.Cfg()
	if info.Rewound {
		switch info.RewindSource {
		case model.RewindRestore:
			hints = append(hints, "Gestartet nach fw-alarm state-bump (zurückgespielte Sicherung) – Nummern um 1000 angehoben, die letzte Änderung vor der Sicherung kann fehlen")
		case model.RewindPrev:
			hints = append(hints, "Gestartet auf der Vorfassung (state.prev.json) – state.json fehlte oder war nicht lesbar; Nummern um 1000 angehoben, die letzte Änderung kann fehlen (Empfänger, Stumm/Laut prüfen)")
		default: // ältere Quelle (model.RewindSource)
			hints = append(hints, "Gestartet auf einem zurückgesetzten Stand – Nummern um 1000 angehoben, die letzte Änderung kann fehlen (Empfänger, Stumm/Laut prüfen)")
		}
	}
	if c.Store.Emergency() && info.EmergencyCause != "" {
		hints = append(hints, "Notbetrieb – Ursache: "+strings.TrimSuffix(info.EmergencyCause, ".")+
			". Bei einem Lesefehler (Rechte, Platte) genügt es, ihn zu beheben und den Dienst neu zu starten; sonst Sicherung zurückspielen (server/README.md)")
	}
	if info.RuntimeUnreadable {
		hints = append(hints, "runtime.json ließ sich beim Start nicht lesen (Rechte oder Platte) – leer angefangen, die Datei liegt "+
			"beiseite (runtime.unreadable-*.json) oder, ließ sie sich nicht umbenennen, unverändert da; Merker der Meldungen und "+
			"Sperren beginnen neu (Rechte von "+cfg.StateDir+" prüfen)")
	}
	if info.SessionsUnreadable {
		hints = append(hints, "sessions.json ließ sich beim Start nicht lesen (Rechte oder Platte) – alle müssen sich neu anmelden; "+
			"die Datei liegt beiseite (sessions.unreadable-*.json) oder, ließ sie sich nicht umbenennen, unverändert da "+
			"(Rechte von "+cfg.StateDir+" prüfen)")
	}
	if info.Mode == store.StartFresh {
		// Ohne Spur früherer Nutzung leer angefangen: bei der ersten
		// Einrichtung richtig – sonst zeigt state_dir woanders hin oder die
		// Daten gingen verloren (die Meldung "Dashboard: mit leerem
		// Datenordner gestartet" ging dazu an den Admin).
		hints = append(hints, "Gestartet mit leerem Datenordner "+cfg.StateDir+" (keine Empfänger, kein Verlauf) – "+
			"bei der ersten Einrichtung richtig; sonst zeigt state_dir auf den falschen Ordner oder die Daten gingen verloren: "+
			"Sicherung zurückspielen (server/README.md)")
	}
	if net, list := len(alarmto.Config(cfg).Targets), listLength(c); net < list {
		hints = append(hints, fmt.Sprintf("Not-Liste der Konfiguration (bark_keys_alarm) hat %d gültige Keys, die Empfängerliste %d – "+
			"wäre die Liste samt Not-Kopie nicht lesbar, erreichte ein Alarm nicht alle", net, list))
	}
	if cfg.CheckIntervalSeconds <= 0 {
		hints = append(hints, fmt.Sprintf("check_interval_seconds = %d – keine selbsttätigen Prüf-Läufe: "+
			"der Server meldet weder eine stumme Box noch andere Störungen", cfg.CheckIntervalSeconds))
	}
	switch {
	case info.LockUnavailable && info.LockDirWritable:
		hints = append(hints, "server.lock ließ sich beim Start nicht anlegen, obwohl der Datenordner beschreibbar ist – ein zweites "+
			"fw-alarm auf diesem Datenordner würde nicht abgewiesen. Besitzer und Rechte von "+cfg.StateDir+"/server.lock prüfen "+
			"(Dienst-Benutzer fwalarm, eine gewöhnliche Datei), dann den Dienst neu starten")
	case info.LockUnavailable:
		hints = append(hints, "server.lock ließ sich beim Start nicht anlegen – ein zweites fw-alarm auf diesem Datenordner würde nicht abgewiesen (Rechte von "+cfg.StateDir+" prüfen)")
	}
	if !saved.Rescue {
		hints = append(hints, "Not-Kopie (recipients.rescue.json) ließ sich zuletzt nicht schreiben – im Notbetrieb gälte ein älterer Stand der Empfänger")
	}
	if info.HistoryUnreadable {
		hints = append(hints, "Verlauf (history.jsonl) war beim Start nicht lesbar – ältere Einträge fehlen in der Oberfläche")
	}
	return hints
}

// listLength: so viele Empfänger alarmierte die volle Liste (ohne
// Demo-Modus), bereinigt wie beim Versand – im Notbetrieb die Not-Kopie.
func listLength(c *core.Core) int {
	now, cfg := c.Clock.Now(), c.Cfg()
	if c.Store.Emergency() {
		r, ok := c.Store.Rescue()
		if !ok {
			return 0
		}
		r.DemoKeyID = 0
		targets, _, _ := r.Targets(now, r.MuteMax(cfg.MuteMaxSeconds))
		return len(targets)
	}
	st := *c.Store.State() // flache Kopie: nur gelesen
	st.Demo.Enabled = false
	return len(st.Effective(now, st.MuteMax(cfg.MuteMaxSeconds)))
}

// listen öffnet die Adresse aus listen: "unix:<Pfad>" (Rechte 0600, ein
// verwaister Socket wird ersetzt; sock ist dann dieser Socket) oder
// "host:port".
func listen(addr string) (ln net.Listener, sock *control.Socket, err error) {
	if path, ok := strings.CutPrefix(addr, "unix:"); ok {
		s, err := control.ListenUnix(path)
		if err != nil {
			return nil, nil, err
		}
		return s, s, nil
	}
	ln, err = net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	return ln, nil, nil
}

// closeSocket schließt einen Unix-Socket, der nie benutzt wurde (seine
// Datei geht mit, wenn sie noch die eigene ist).
func closeSocket(s *control.Socket, log *slog.Logger) {
	if err := s.Close(); err != nil {
		log.Warn("Socket nicht geschlossen", "pfad", s.Path(), "err", err)
	}
}
