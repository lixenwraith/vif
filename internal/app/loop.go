//go:build !vif_headless

package app

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/terminal/tui"
	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// Run plays c on the platform's Host, or the terminal where it names no presentation.
// A scenario change rebuilds the run because its FSM metrics are frozen at startup.
// In a session the coordinator requests the change for every participant.
func Run(c Config, host Host) error {
	cfg := runConfig{Config: c, host: host}
	if cfg.Mode != ModePlay {
		return fmt.Errorf("%s mode is caller-driven; Run owns the frame loop", cfg.Mode)
	}
	// First, so the sounds render beside everything the launch does until its game
	prepareAudio(cfg.Config)
	if host.Rendered != nil {
		core.Go(func() { hearRendered(host.Rendered) })
	}
	// One keeper of each for every run of the process, so a run that replaces another
	// comes back to the place that one left and holds the sign-ins it held.
	cfg.wiring.membership.Places = membership.NewPlaceKeeper(cfg.Membership.PlaceStore)
	cfg.keepSignIns()
	cfg.wiring.membership.Subnets, cfg.wiring.membership.Listening = host.Subnets, host.Listening
	// A host with a player plays from its first tick and opens its door once the
	// clock runs, as :host does; only a run with nobody to play waits in a lobby.
	cfg.Membership.HostAddress, cfg.wiring.resumeHost = "", cfg.Membership.HostAddress
	// A port the player asked for that this run cannot have ends it before the
	// terminal starts, as a -join that cannot dial does.
	if cfg.wiring.resumeHost != "" && config.SocketNetwork {
		lns, err := membership.BindDoors(cfg.Membership, cfg.wiring.resumeHost)
		if err != nil {
			return fmt.Errorf("host %s: %w", cfg.wiring.resumeHost, err)
		}
		defer membership.CloseDoors(lns) // the run's port closes them first; one that never served them must not keep them
		cfg.wiring.membership.HostListeners = lns
	}
	// One terminal for every run: a replacement redraws on it instead of leaving
	// and re-entering the screen. The first run's hub opens it; Run releases it.
	if cfg.host.Presentation == nil {
		term := newTerminal(cfg.Config)
		term.Retain()
		defer term.Release()
		cfg.host.Presentation = term
	}
	// A join the player started at launch is seated at their press, unless the host
	// they launched from already took it.
	cfg.wiring.membership.JoinPress = cfg.Membership.JoinAddress != "" && !cfg.host.Pressed
	cfg.wiring.startScreen = !cfg.host.StartScreen
	// The start screen before the run is built, which only its press needs
	progress := cfg.Resources.Progress
	if bootShown(cfg) {
		if b := openBoot(cfg.host.Presentation, cfg.Config); b != nil {
			cfg.Resources.Progress = b
		}
	}
	rejoin := false
	var solo *runConfig // what a run plays on as when the session it asked for is not entered
	for {
		next, err := runScenario(cfg, rejoin)
		// The press the host took and the start screen were the first game's
		cfg.wiring.membership.HostListeners, cfg.host.Pressed, cfg.wiring.startScreen = nil, false, false
		cfg.Resources.Progress = progress
		if err != nil && solo != nil && !errors.Is(err, membership.ErrSessionSignaled) {
			failed := "Join failed: "
			if cfg.Membership.Watch {
				failed = "Spectate failed: "
			}
			vlog.Warn("session", "msg", "session not entered; playing solo",
				"join", cfg.Membership.JoinAddress, "watch", cfg.Membership.Watch, "error", err.Error())
			cfg, solo = *solo, nil
			cfg.Notice = failed + err.Error()
			continue
		}
		if err != nil && !errors.Is(err, membership.ErrSessionCanceled) {
			return err
		}
		if next == nil {
			return nil
		}
		cfg, solo = cfg.restarted(next)
		rejoin = next.Rejoin
		vlog.Info("app", "msg", "run restarting", "scenario", cfg.Resources.Scenario,
			"host", next.Host, "join", cfg.Membership.JoinAddress, "rejoin", rejoin)
	}
}

// runScenario owns one App from construction to teardown. What it returns is the
// run to build next; nil means the player quit.
func runScenario(cfg runConfig, rejoin bool) (next *restartRequest, err error) {
	a, err := openRun(cfg, rejoin)
	if err != nil {
		return nil, err
	}
	defer func() {
		if r := recover(); r != nil {
			core.HandleCrash(r) // does not return under unix
		}
		a.Close()
	}()
	next, err = a.Loop()
	// What the player changed since the last input tick, a quit's or a restart's, set
	// for Close to write
	a.persistPlay()
	a.persistCell()
	if next != nil {
		// Written before the console goes to the next run, which says what it met
		a.cfg.Settings.Flush()
		a.sayUnsaved(a.cfg.Settings.Unsaved())
		next.Play = a.livePlay()
		next.Journal = a.scribe.Journaling()
		next.Console, _ = a.ctx.ConsoleLines(nil)
		next.Fitted, next.keys, next.left = a.fitted(), a.keys, a.left
		// A seat's journal closes with this run, which is the last its holder hears of it
		for _, line := range a.seatJournalNotices() {
			next.Notice = JoinNotice(next.Notice, line)
		}
	}
	return next, err
}

// openRun builds the App, retrying while the coordinator this participant follows
// rebuilds itself, each dial after a wait that grows (network.Redial) and for any place
// once the one named has run out. A first -join retries only a refusal that passes in
// moments: it reports a host that is not there at once, which is what an operator dialing
// by hand wants.
func openRun(cfg runConfig, rejoin bool) (*App, error) {
	// Once, so each dial proves its phrase with the keys the one before derived
	cfg.Normalize()
	deadline := time.Now().Add(parameter.SessionRejoinWindow) // [wall] a link bound
	var pace network.Redial
	for {
		a, err := newSessionApp(cfg)
		retry := network.RetryOf(err)
		switch {
		case err == nil:
			return a, nil
		case retry == network.RetryNever || !rejoin && retry != network.RetrySoon || !time.Now().Before(deadline):
			cfg.Membership.ForgetKeys()
			return nil, err
		}
		// A dial the run before handed over ends with the attempt that failed on it,
		// as a seat refused once the world was built does: the next one dials afresh.
		cfg.wiring.dialed = nil
		if errors.Is(err, membership.ErrPlaceGone) {
			cfg.Membership.JoinPlace = JoinPlace{}
		}
		time.Sleep(pace.Next()) // [wall] a link wait
	}
}

// Loop starts the services and runs the frame loop until the player quits or this
// run is replaced, which it describes on the way out.
func (a *App) Loop() (*restartRequest, error) {
	if a.cfg.Mode != ModePlay {
		return nil, fmt.Errorf("%s mode has no interactive loop", a.cfg.Mode)
	}
	a.left = a.cfg.wiring.left // ahead of any return, which hands it on
	sigChan, stopSignals := notifySignals()
	defer stopSignals()

	if a.membership.HasPendingJoin() {
		// The terminal is polled before the rest of the hub, and only it: the gate
		// owns the dialed stream until it hands it over, so the network service
		// must not start yet — and without an event source the gate is a wait with
		// no key and no signal to leave on.
		if err := a.pollTerminalEarly(); err != nil {
			return nil, err
		}
		// A viewer takes no place to press for.
		if !a.membership.HoldsPlace() && !a.cfg.Membership.Watch {
			if next, err := a.awaitJoinPress(sigChan); next != nil || err != nil {
				return next, err
			}
		}
		if next, err := a.joinAnew(a.membership.StartJoinSession(sigChan), a.cfg.Membership.JoinPlace); next != nil || err != nil {
			return next, err
		}
	}
	if err := a.hub.StartAll(); err != nil {
		return nil, err
	}
	a.audioStarted()
	if a.cfg.Notice != "" {
		a.ctx.SetStatusMessage(a.cfg.Notice, parameter.StatusAlert)
	}
	if a.cfg.Membership.JoinAddress != "" {
		a.membership.ActivateNetworkSession()
		if err := a.membership.ResumeJoinedSession(); err != nil {
			return nil, err
		}
		// A guest applies corrections between two ticks, and nothing on this side
		// calls Tick: the scheduler owns the tick loop, so the apply loop needs a
		// goroutine of its own. A tick runs inside one acquisition of the update
		// mutex, which is what makes World.RunSafe "between two ticks".
		a.corrections.StartCorrector()
		// Paused directly during construction, without emitting an operator event:
		// the start gate is the authority that releases tick-zero game time.
		a.ctx.TimeCtl.SetPaused(false)
	}

	var awayChan <-chan bool
	if p, ok := a.pres.(awayPresentation); ok {
		awayChan = p.Away()
	}
	var menuOps <-chan mode.MenuOp
	if a.menuHost != nil {
		menuOps = a.menuHost.MenuOps()
	}
	// A host that took the press before the run, the page, shows the launch's steps
	// until the first frame, which a game of its own holds for the sounds
	if a.cfg.host.Pressed && a.cfg.Membership.JoinAddress == "" && a.sounds != nil {
		select {
		case <-a.sounds:
		case sig := <-sigChan:
			a.log.Info("app", "msg", "signal received", "signal", sig.String())
			return nil, nil
		}
	}
	a.holdFirstGame(awayChan)

	// Prime the first tick, then start the game clock
	a.frameReady <- struct{}{}
	a.scheduler.Start()
	// After the clock, not before it: from here a dial is a mid-run join rather than
	// a lobby member, and the gate that serves one reads a capture a playout lead
	// ahead of the current tick. It also ends the lobby's closing window, which is
	// what a run that opens a session later with :host needs even when it never had
	// a lobby of its own.
	a.membership.OpenMidRunJoins()
	// After the clock: the mid-run gate reads a capture a playout lead ahead of a
	// tick that has to be running. A door a rebuilt run cannot reopen costs the
	// session, not the game.
	if a.cfg.wiring.resumeHost != "" {
		if err := a.BeginHosting(a.cfg.wiring.resumeHost); err != nil {
			a.log.Warn("session", "msg", "hosting not opened; playing solo", "address", a.cfg.wiring.resumeHost, "error", err.Error())
			a.ctx.SetStatusMessage(err.Error()+"; playing solo", parameter.StatusAlert)
		}
	}
	// After the door opens, for the same reason: every bot arrives through it. One
	// that cannot be seated costs the bot, not the game.
	if err := a.membership.SeatBots(); err != nil {
		a.log.Warn("app", "msg", "bots not seated", "error", err.Error())
		a.ctx.SetStatusMessage("Bots: "+err.Error(), parameter.StatusAlert)
	}

	interval := a.frameInterval()
	frameTicker := time.NewTicker(interval)
	defer frameTicker.Stop()

	inputTicker := time.NewTicker(parameter.InputTickInterval)
	defer inputTicker.Stop()

	// A paused run its player left sleeps: one frame of the world as they left it,
	// then no frame or input tick until they return or a tick runs, which something
	// else unpausing it (a joiner admitted to a seats-only session) shows. It looks now
	// and then all the same at what its session latched, which wakes nothing else
	frames, inputs := frameTicker.C, inputTicker.C
	var looks <-chan time.Time
	var ticked <-chan struct{}
	var asleep bool
	sleep := func() {
		if asleep || !a.left || !a.ctx.TimeCtl.IsPaused() {
			return
		}
		a.frame(true)
		frameTicker.Stop()
		inputTicker.Reset(parameter.AwayLookInterval)
		frames, inputs, looks, ticked, asleep = nil, nil, inputTicker.C, a.gameUpdateDone, true
	}
	wake := func() {
		if !asleep {
			return
		}
		frameTicker.Reset(interval)
		inputTicker.Reset(parameter.InputTickInterval)
		frames, inputs, looks, ticked, asleep = frameTicker.C, inputTicker.C, nil, nil, false
	}

	eventChan := a.pres.Events()
	if a.left {
		a.setAway(true) // as the run before had them
	}

	for {
		// Before the wait, not inside it: a latched restart is serviced on the
		// iteration after the intent that asked for one, and every other path
		// through the loop arrives back here too.
		if a.membership.Dismissed() {
			if a.membership.Shed() {
				return &restartRequest{Notice: "Removed by the host to keep its tick; started a local game"}, nil
			}
			return &restartRequest{Notice: "Removed by the host; started a local game"}, nil
		}
		if req := a.restart.Load(); req != nil {
			a.frame(true) // the notice of what the next run waits on, drawn while it is built
			return req, nil
		}
		if a.membership.Leaving() {
			a.membership.LeaveSession()
			if a.left {
				a.setAway(true) // the session left would not pause for them
			}
			continue // a replacement latched while it ran is taken first
		}
		a.scribe.ServeJournal()
		select {
		case sig := <-sigChan:
			a.log.Info("app", "msg", "signal received", "signal", sig.String())
			return nil, nil

		case ev := <-eventChan:
			if !a.takeEvent(ev) {
				return nil, nil // player quit
			}
			// A resize is drawn at once, not up to a frame later, over a frame held
			// at the old size, which the terminal drops
			if ev.Type == terminal.EventResize && !asleep {
				if !a.frame(true) {
					return nil, nil
				}
				frameTicker.Reset(interval)
			}

		case a.left = <-awayChan:
			a.takeAway(a.left, menuOps)
			if a.left { // what the player set as they left, for a process the system may end
				a.persistPlay()
				a.persistCell()
				sleep()
			} else {
				wake()
			}

		case op := <-menuOps:
			a.menuOp(op)

		case <-inputs:
			if !a.inputTick() {
				return nil, nil
			}
			sleep() // a run paused since its player left

		case <-frames:
			a.startOnceIn()
			if !a.frame(false) {
				return nil, nil
			}
			if d := a.frameInterval(); d != interval { // :fps changed it
				interval = d
				frameTicker.Reset(d)
			}

		case <-looks:

		case <-ticked:
			// The tick took the frame token the handshake owes it; the frame draws next
			wake()
			select {
			case a.frameReady <- struct{}{}:
			default:
			}

		case err := <-a.membership.DoorErrors():
			a.showDoorError(err)
		}
	}
}

func (a *App) showDoorError(err error) {
	a.ctx.SetStatusMessage(membership.PortReport(err), parameter.StatusAlert)
}

// takeEvent passes a presentation's event down the dumb pipe: key event → machine →
// intent → router, a waiting game's start press taken on the way. The key cell shows
// what the machine holds, pending or completed, whatever the router does. False
// means the player quit.
func (a *App) takeEvent(ev terminal.Event) bool { return a.takeEventWith(ev, a.takeStart) }

// takeEventWith is takeEvent with press deciding what a waiting run's press does, a
// held game's start or the seat a join waits for; the operator's intents reach the
// router on either path alike.
func (a *App) takeEventWith(ev terminal.Event, press func(terminal.Event, *input.Intent) bool) bool {
	if ev.Type == terminal.EventPaste {
		return pasteKeys(ev.Text, a.takeTap)
	}
	intent := a.inputMachine.Process(ev)
	if ev.Type == terminal.EventMouse && ev.MouseAction == terminal.MouseActionPress {
		a.touched = ev.Touch
	}
	if a.startHelp(ev) {
		intent = &input.Intent{Type: input.IntentHelp}
	}
	if press(ev, intent) {
		intent = nil // the press that starts or seats a waiting run is nothing else
	}
	if ev.Type == terminal.EventKey {
		a.ctx.SetLastCommand(a.inputMachine.Feedback())
	}
	// A repeated change owes the text Insert typed after it, each key settled in turn
	for ; intent != nil; intent = a.inputMachine.Next() {
		before := a.pushed()
		if !a.handleIntent(intent) {
			return false
		}
		// Input events bypass the game tick wait; an intent that emitted
		// nothing has nothing of its own to settle
		if a.pushed() != before {
			a.scheduler.DispatchEventsImmediately()
		}
	}
	if ev.Type == terminal.EventResize {
		a.handleResize(ev.Width, ev.Height)
	}
	if ev.Type == terminal.EventKeyReport {
		a.keyReported(ev.Report == terminal.KeyReportReleases)
	}
	return true
}

// takeTap takes a key with no release of its own to come, a paste's: with releases
// reported it lets go as it presses, lost, as a host's tapped key does
func (a *App) takeTap(ev terminal.Event) bool {
	if !a.takeEvent(ev) {
		return false
	}
	if !a.releases {
		return true
	}
	ev.Action, ev.Lost = terminal.KeyRelease, true
	return a.takeEvent(ev)
}

// pasteKeys types a paste a key at a time, as a keyboard would: a line break is
// Enter, and another control character types nothing. A host posts a paste as one
// event, so a long one fits its queue whole. False when take quit.
func pasteKeys(text string, take func(terminal.Event) bool) bool {
	for _, r := range strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text) {
		ev := terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: r}
		switch {
		case r == '\n':
			ev.Key, ev.Rune = terminal.KeyEnter, 0
		case unicode.IsControl(r):
			continue
		}
		if !take(ev) {
			return false
		}
	}
	return true
}

// handleResize records the terminal change and dispatches it synchronously, so the
// orchestrator resizes against what the handler wrote. The push takes the lock as any
// input: a journaled record landing mid-tick would settle where no reproduction can put
// it. A geometry-owning run publishes the size for its seats. A solo game held at its
// start begins over at the new size, uncropped; its hold outlasts that reset.
func (a *App) handleResize(width, height int) {
	a.log.Info("app", "msg", "screen resized", "width", width, "height", height)
	a.world.RunSafe(func() {
		a.ctx.PushLocalOrigin(event.EventScreenResize,
			&event.ScreenResizePayload{Width: width, Height: height}, event.OriginInput)
		if a.ctx.TimeCtl.Holds(engine.HoldStart) && a.world.MapSizeLocal() {
			a.ctx.PushEventOrigin(event.EventGameResetRequest, &event.GameResetPayload{}, event.OriginInput)
		}
	})
	a.scheduler.DispatchEventsImmediately()
	a.orchestrator.Resize(a.ctx.Width, a.ctx.Height)
	if a.cfg.Mode.OwnsGeometry() {
		a.seatScreen.Store(&screen{a.ctx.Width, a.ctx.Height})
	}
}

// takeAway takes the player's leaving or return after the menu ops their host
// queued before it, in the order it sent them. A page closes its menu on the way to
// its start screen, and that close taken after the away would end the pause the away
// found standing, leaving a solo game running behind the screen.
func (a *App) takeAway(away bool, ops <-chan mode.MenuOp) {
	for queued := true; queued; {
		select {
		case op := <-ops:
			a.menuOp(op)
		default:
			queued = false
		}
	}
	a.setAway(away)
}

// setAway pauses a solo run while its player is away and resumes it on return; a
// pause the player made before leaving stays theirs to end. The first return to an
// unseen game, Android's start screen's tap, is the press that starts it.
func (a *App) setAway(away bool) {
	a.world.RunSafe(func() {
		switch {
		case !away && a.unseen && a.ctx.TimeCtl.Holds(engine.HoldStart) && !a.soundsIn():
			a.startKept = a.startUnseen
		case !away && a.unseen && a.ctx.TimeCtl.Holds(engine.HoldStart):
			a.ctx.PushLocalOrigin(event.EventGameHoldRequest, &event.GamePausePayload{Paused: false}, event.OriginInput)
		case away && !a.ctx.TimeCtl.IsPaused() && a.world.Session().Pausable():
			a.ctx.PauseForInput()
			a.awayPaused = true
		case !away && a.awayPaused:
			a.ctx.SetPaused(false)
			a.awayPaused = false
		}
	})
	if !away {
		a.unseen = false
	}
	a.scheduler.DispatchEventsImmediately()
}

// holdFirstGame holds the run's first game at its first tick until its player's press. One
// away before the clock starts, behind Android's start screen, is unseen until they come,
// and their return is that press, as it is of one the run before had away where no press is
// asked for. Otherwise the setting decides, unless the run joined a host, whose game it lands
// in, or its host took the press. The launch waits behind a start screen of its own.
func (a *App) holdFirstGame(reports <-chan bool) {
	if a.cfg.Membership.Watch {
		return // a viewer's game is its session's, held and started by its host
	}
	a.unseen = a.left && a.cfg.Membership.JoinAddress == "" && !a.ctx.WaitStart.Load()
	for drained := false; !drained; {
		select {
		case a.unseen = <-reports:
			a.left = a.left && a.unseen
		default:
			drained = true
		}
	}
	if !a.unseen && (!a.ctx.WaitStart.Load() || a.cfg.Membership.JoinAddress != "" || a.cfg.host.Pressed) {
		return
	}
	a.scheduler.Prepare() // the hold settles before the clock starts
	a.world.RunSafe(func() { a.ctx.HoldAs(engine.HoldStart) })
	a.scheduler.DispatchEventsImmediately()
	a.startScreen = a.cfg.wiring.startScreen
}

// takeStart starts a waiting game at its player's press: a key going down that Ctrl
// or Alt does not chord, or a pointer button's, as the router admits it
func (a *App) takeStart(ev terminal.Event, intent *input.Intent) bool {
	press := ev.Type == terminal.EventKey && ev.Action == terminal.KeyPress &&
		ev.Modifiers&(terminal.ModCtrl|terminal.ModAlt) == 0 && (ev.Key < terminal.KeyCtrlA || ev.Key > terminal.KeyCtrlUnderscore) ||
		ev.Type == terminal.EventMouse && ev.MouseAction == terminal.MouseActionPress &&
			(ev.MouseBtn == terminal.MouseBtnLeft || ev.MouseBtn == terminal.MouseBtnRight)
	if !press || !a.ctx.TimeCtl.Holds(engine.HoldStart) {
		return false
	}
	if !a.soundsIn() {
		kept := false
		a.world.RunSafe(func() { kept = a.router.Starts(intent) })
		if kept {
			a.startKept = func() { a.startHeld(nil) }
		}
		return kept
	}
	return a.startHeld(intent)
}

// startHeld starts the waiting game as its player's press does (Router.TakeStart)
func (a *App) startHeld(intent *input.Intent) bool {
	started := false
	a.world.RunSafe(func() {
		a.world.WithOrigin(event.OriginInput, func() { started = a.router.TakeStart(intent) })
	})
	if started {
		a.scheduler.DispatchEventsImmediately()
	}
	return started
}

// startUnseen starts the game Android's start screen covered, as its player's return does
func (a *App) startUnseen() {
	a.world.RunSafe(func() {
		if a.ctx.TimeCtl.Holds(engine.HoldStart) {
			a.ctx.PushLocalOrigin(event.EventGameHoldRequest, &event.GamePausePayload{Paused: false}, event.OriginInput)
		}
	})
	a.scheduler.DispatchEventsImmediately()
}

// soundsIn reports whether the run's sounds play, or it has none to wait for
func (a *App) soundsIn() bool {
	select {
	case <-a.sounds:
		return true
	default:
		return a.sounds == nil
	}
}

// startOnceIn makes the start a press asked for before the sounds played, once they do
func (a *App) startOnceIn() {
	if start := a.startKept; start != nil && a.soundsIn() {
		a.startKept = nil
		start()
	}
}

// hearRendered tells hear how far the launch's sounds have rendered, every
// StartStepInterval until they all have
func hearRendered(hear func(share float64)) {
	tick := time.NewTicker(parameter.StartStepInterval)
	defer tick.Stop()
	for range tick.C {
		share, rendering := launchSounds()
		hear(share)
		if !rendering {
			return
		}
	}
}

// awaitJoinPress seats this joining run, its world built and its session told, at its
// player's press, in the place that asks for (joinPlace). Keys go down the loop's pipe,
// so the operator's work over the wait and seat nobody. A press past the host's ready
// period dials again (TakeSeat), one made once the session plays another game seats the
// run that joins that, and one refused leaves the gate standing with why.
func (a *App) awaitJoinPress(signals <-chan os.Signal) (*restartRequest, error) {
	a.gate.Store(true)
	defer a.gate.Store(false)
	defer func() { a.asking = false }()
	a.showJoinAsk()
	for {
		select {
		case <-signals:
			return nil, membership.ErrSessionSignaled
		case ev := <-a.lobbyEvents():
			pressed, place := false, a.cfg.Membership.JoinPlace
			if !a.takeEventWith(ev, func(ev terminal.Event, intent *input.Intent) bool {
				// The start screen's identity button and its window come first
				if a.askIdentity(ev) {
					return true
				}
				if pressed = a.joinPressed(ev, intent); pressed {
					place = joinPlace(ev, a.cfg.Membership.JoinPlace, append(a.membership.KeptPlaces(), a.membership.PlacesElsewhere()...))
				}
				return pressed
			}) {
				return nil, membership.ErrSessionCanceled
			}
			if !pressed {
				a.showJoinAsk() // drawn again with what the key opened, typed or resized
				continue
			}
			a.showJoinStatus("Joining " + link.Shown(a.cfg.Membership.JoinAddress) + "...")
			err := a.membership.TakeSeat(true, place, signals)
			if err == nil || a.membership.HoldsPlace() || errors.Is(err, membership.ErrSessionCanceled) ||
				errors.Is(err, membership.ErrSessionMoved) {
				return a.joinAnew(err, place)
			}
			a.log.Info("session", "msg", "join refused at its press", "join", link.Shown(a.cfg.Membership.JoinAddress),
				"error", err.Error())
			a.showJoinRefused(err)
		}
	}
}

// joinAnew answers a seat or a start gate that found its session playing another
// game with the run that joins that one: pressed already, asking for place, and holding
// the bots this run was to seat once it was in. Any other failure is the join's own.
func (a *App) joinAnew(err error, place JoinPlace) (*restartRequest, error) {
	if !errors.Is(err, membership.ErrSessionMoved) {
		return nil, err
	}
	a.log.Info("session", "msg", "joining the session's new game", "join", link.Shown(a.cfg.Membership.JoinAddress))
	next := &restartRequest{RestartAsk: membership.RestartAsk{Rejoin: true, Follow: a.cfg.Membership.Follow},
		provided: a.cfg.Resources.Provided, Bots: a.cfg.Membership.Bots, Passphrase: a.cfg.Membership.Passphrase,
		PhraseKeys: a.cfg.Membership.PhraseKeys, Place: place}
	a.restart.Store(next) // for Close to read, which forgets the keys nobody takes up
	return next, nil
}

// joinPressed reports whether ev is the press that seats a waiting join: one that
// types, moves or clicks (joinPress) with no command line or overlay open to take it
// and no meaning of the operator's, as a held game's start press is admitted
func (a *App) joinPressed(ev terminal.Event, intent *input.Intent) bool {
	if a.ctx.IsCommandMode() || a.ctx.IsOverlayMode() || !joinPress(ev, a.ctx.MouseDisabled.Load()) {
		return false
	}
	operates := false
	if intent != nil {
		a.world.RunSafe(func() { operates = a.router.Operates(intent) })
	}
	return !operates
}

// joinPress reports whether ev is the press that seats a waiting join: a key going
// down, unchorded by Ctrl or Alt, that types or moves, or a pointer button's press
// while the mouse is on. Escape, Tab and the function keys seat nobody, so a key
// reached for out of habit is not a join.
func joinPress(ev terminal.Event, mouseOff bool) bool {
	switch ev.Type {
	case terminal.EventKey:
		return ev.Action == terminal.KeyPress && ev.Modifiers&(terminal.ModCtrl|terminal.ModAlt) == 0 &&
			(ev.Key == terminal.KeyRune || ev.Key == terminal.KeyEnter ||
				ev.Key >= terminal.KeyBackspace && ev.Key <= terminal.KeyInsert)
	case terminal.EventMouse:
		return !mouseOff && ev.MouseAction == terminal.MouseActionPress &&
			(ev.MouseBtn == terminal.MouseBtnLeft || ev.MouseBtn == terminal.MouseBtnRight)
	}
	return false
}

// joinPlace is the place a press at the gate asks for, with places of this run's
// waiting in the session: the digit a waiting slot is labeled with that slot's, and
// any other press the one the join names, a new identity's once it was reset
// (ResetIdentity), the first that waits where it names none.
func joinPlace(ev terminal.Event, named config.JoinPlace, kept []membership.KeptPlace) config.JoinPlace {
	if ev.Type != terminal.EventKey || ev.Key != terminal.KeyRune || len(kept) == 0 || named.New {
		return named
	}
	key := unicode.ToUpper(ev.Rune)
	for _, k := range kept {
		if key == rune(fmt.Sprintf("%X", k.Slot)[0]) {
			return config.JoinPlace{Named: true, Slot: k.Slot}
		}
	}
	return named
}

// joinPrompt is the status line a join waiting for its press stands with, asking for
// the press the player's last suggests, as startPrompt does, and saying which places
// of this run's wait in the session: one, which the press comes back to, or several,
// which it chooses among, a touch taking the first; then each kept at another host,
// which this one is shown at its digit's press alone.
func (a *App) joinPrompt() string {
	prompt := a.joinAsk()
	if a.cfg.Membership.JoinPlace == (config.JoinPlace{}) {
		for _, k := range a.membership.PlacesElsewhere() {
			prompt += fmt.Sprintf("; %X takes back your place from %s", k.Slot, link.Shown(k.At))
		}
	}
	return prompt
}

// joinAsk is joinPrompt of the places this run's dial proved.
func (a *App) joinAsk() string {
	host := link.Shown(a.cfg.Membership.JoinAddress)
	press := "Click or press a key"
	switch {
	case a.touched:
		press = "Tap"
	case a.ctx.MouseDisabled.Load():
		press = "Press a key"
	}
	kept, named := a.membership.KeptPlaces(), a.cfg.Membership.JoinPlace
	switch {
	case len(kept) == 0:
		return press + " to join " + host
	case named.New:
		return press + " to join " + host + " under a new identity"
	case named.Named:
		return fmt.Sprintf("%s to rejoin %s on slot %X", press, host, named.Slot)
	case len(kept) == 1 || a.touched:
		return fmt.Sprintf("%s to rejoin %s on slot %X", press, host, kept[0].Slot)
	}
	slots := make([]string, len(kept))
	for i, k := range kept {
		slots[i] = fmt.Sprintf("%X", k.Slot)
	}
	return "Press " + strings.Join(slots[:len(slots)-1], ", ") + " or " + slots[len(slots)-1] +
		" to rejoin " + host + " on that slot"
}

// identityOffered says the start screen shows the button that asks to reset this
// run's identity: a join waits behind it for its press, in a game that keeps a
// place for this run, which the join has not given up.
func (a *App) identityOffered() bool {
	return a.gate.Load() && !a.cfg.Membership.JoinPlace.New &&
		len(a.membership.KeptPlaces()) > 0
}

// askIdentity takes the events that are the identity button's and its window's, and
// reports whether ev was one. The button's click or its key (StartIdentityKey) opens
// the window; there Enter, Y or its first button resets the identity (ResetIdentity),
// Escape, N, its second button or a click outside closes it, and all else is the
// window's to ignore. The command line and an overlay keep their own keys.
func (a *App) askIdentity(ev terminal.Event) bool {
	if a.ctx.IsCommandMode() || a.ctx.IsOverlayMode() || a.orchestrator == nil {
		return false
	}
	key := ev.Type == terminal.EventKey && ev.Action == terminal.KeyPress
	click := ev.Type == terminal.EventMouse && ev.MouseAction == terminal.MouseActionPress &&
		ev.MouseBtn == terminal.MouseBtnLeft && !a.ctx.MouseDisabled.Load()
	if !a.identityOffered() {
		a.asking = false
		return false
	}
	if !key && !click {
		return a.asking && ev.Type == terminal.EventKey // a release under the window is its own too
	}
	lay := a.startLayout()
	if !a.asking {
		opens := key && ev.Key == terminal.KeyRune && ev.Rune == parameter.StartIdentityKey &&
			ev.Modifiers&(terminal.ModCtrl|terminal.ModAlt) == 0 || click && lay.Identity.Contains(ev.MouseX, ev.MouseY)
		a.asking = opens
		return opens
	}
	yes := key && (ev.Key == terminal.KeyEnter || ev.Key == terminal.KeyRune && unicode.ToUpper(ev.Rune) == 'Y') ||
		click && lay.AskYes.Contains(ev.MouseX, ev.MouseY)
	no := key && (ev.Key == terminal.KeyEscape || ev.Key == terminal.KeyRune && unicode.ToUpper(ev.Rune) == 'N') ||
		click && !lay.Ask.Contains(ev.MouseX, ev.MouseY) || click && lay.AskNo.Contains(ev.MouseX, ev.MouseY)
	switch {
	case yes:
		a.asking = false
		a.world.RunSafe(func() {
			if err := a.session().ResetIdentity(); err != nil {
				a.ctx.SetStatusMessage("Identity: "+err.Error(), parameter.StatusError)
			}
		})
	case no:
		a.asking = false
	}
	return true
}

// startLayout is the start screen's parts as the frame a join's wait draws lays them
// out (showJoinAsk), for a click to be read by.
func (a *App) startLayout() render.StartLayout {
	w, h := a.orchestrator.Size()
	ctx := a.joinScreen(true)
	h = min(ctx.GameYOffset+ctx.ViewportHeight+1, h)
	label := tui.Truncate(ctx.Prompt, w-2*parameter.StartButtonPadX)
	return render.LayStart(w, h, ctx.CellAspect, tui.RuneLen(label), ctx.StartIdentity, ctx.StartAsk,
		func(width int) int { return tui.WrapCount(parameter.StartAskText, width) }, len(ctx.StartSteps))
}

// startPrompt is the status line a waiting game stands with: a guest waits for its
// host, and a player is asked for the press their last one suggests. A replay's
// hold is the recording's, which no press ends.
func (a *App) startPrompt() string {
	switch {
	case !a.cfg.Mode.OwnsInput() || !a.ctx.TimeCtl.Holds(engine.HoldStart):
		return ""
	case a.startKept != nil:
		return parameter.StartWaiting
	case a.world.LiveSession() && !a.world.IsSessionCoordinator():
		return "Waiting for the host to start"
	case a.touched:
		return "Tap to start"
	case a.ctx.MouseDisabled.Load():
		return "Press a key to start"
	}
	return "Click or press a key to start"
}

// menuOp applies what the host's menu asked and dispatches what it pushed, as a
// key's intent is
func (a *App) menuOp(op mode.MenuOp) {
	before := a.pushed()
	a.world.RunSafe(func() { a.router.MenuOp(op) })
	if a.pushed() != before {
		a.scheduler.DispatchEventsImmediately()
	}
}

// pushMenu hands a host drawing the menu itself the snapshot when it changed. The
// first frame hands over the menu as it stands, closed or not, so a run replacing
// another dismisses what that one left up.
func (a *App) pushMenu(snapshot []byte) {
	if a.menuHost == nil || a.menuSent && bytes.Equal(snapshot, a.menu) {
		return
	}
	a.menu, a.menuSent = snapshot, true
	a.menuHost.Menu(snapshot)
}

// renderContext reads everything a frame draws from in one critical section: map setup
// and reset handlers mutate Config under updateMutex, so it is read with the cursor and
// the continuous clock, tick-written stamps being quantized and stepping a slowed
// animation. Each is a local copy: a render writes no tick-owned resource. The menu's
// snapshot is built here, after its refresh, and pushed off the lock.
func (a *App) renderContext() render.RenderContext {
	var (
		snapTime         engine.TimeResource
		cursorX, cursorY int
		cursorValid      bool
		out              render.RenderContext
		menu             []byte
		covered          int
	)
	if p, ok := a.pres.(coveredPresentation); ok {
		covered = p.Covered()
	}
	a.world.RunSafe(func() {
		a.ctx.SetKeyboardRows(covered)
		a.router.RefreshConfigMenu()
		if a.menuHost != nil {
			menu = a.router.MenuSnapshot()
		}
		snapTime.GameTime = a.ctx.TimeCtl.Now()
		snapTime.RealTime = a.ctx.TimeCtl.RealTime()
		if pos, ok := a.world.CursorCell(a.world.Resources.Player.Viewed()); ok {
			cursorX, cursorY, cursorValid = pos.X, pos.Y, true
		}
		out = render.NewRenderContextFromGame(a.ctx, snapTime, cursorX, cursorY, cursorValid)
		out.Prompt = a.startPrompt()
		// The start screen lifts with the launch's hold, whatever ended it
		a.startScreen = a.startScreen && a.ctx.TimeCtl.Holds(engine.HoldStart)
	})
	a.pushMenu(menu)
	out.NativeMenu = a.menuHost != nil
	out.StartScreen = a.startScreen
	if a.startScreen {
		out.StartHelp = a.startHelpLabel()
		out.StartSteps = launchSteps()
	}
	out.StatusCovered = covered > 0
	// A pause made for an away player is not theirs, and a game waiting for its start
	// has not begun: either is drawn as it is, the picture Android's start screen
	// lifts off at its tap
	out.IsPaused = out.IsPaused && !a.awayPaused && !a.ctx.TimeCtl.Holds(engine.HoldStart)
	return out
}

// frameInterval is how often the run is drawn: the context's interval, held to the
// player's max_fps or else to the floor of a presentation that cannot show frames
// faster, but never past a tick, since at real time each tick waits for a frame
func (a *App) frameInterval() time.Duration {
	var floor time.Duration
	if p, ok := a.pres.(pacedPresentation); ok {
		floor = p.FrameFloor()
	}
	if fps := a.ctx.MaxFPS.Load(); fps > 0 {
		floor = time.Second / time.Duration(fps)
	}
	return max(a.ctx.FrameInterval(), min(floor, a.ctx.World.TickInterval()))
}

// frame advances one render frame; false means the player quit. A hidden page draws
// nothing, so no frames queue behind it, and is handed the whole screen on its
// return. Neither does a terminal that stopped taking output or would hold the
// frame, but for one that must show. The tick handshake runs either way: the frame
// loop never waits on the terminal, so one nobody reads cannot slow the world.
func (a *App) frame(must bool) bool {
	a.ctx.IncrementFrameNumber()
	draw := !pageHidden() && a.terminalTaking() && (must || !a.frameWaits())
	var renderCtx render.RenderContext
	if draw {
		renderCtx = a.screenContext()
	}

	paused := a.ctx.TimeCtl.IsPaused()
	if paused {
		// Pause overlay still renders
		if draw {
			a.orchestrator.RenderFrame(renderCtx, a.world)
		}
		return true
	}

	updatePending := true
	select {
	case <-a.gameUpdateDone:
		updatePending = false
	default:
	}

	// All updates complete; RenderFrame locks internally for component access
	if draw {
		a.orchestrator.RenderFrame(renderCtx, a.world)
	}

	if !updatePending && !paused {
		select {
		case a.frameReady <- struct{}{}:
		default: // channel full, skip signal
		}
	}
	return true
}

// terminalTaking reports whether the terminal is taking output. One that has held a
// write for TerminalBlockedAfter (a hidden tab, a multiplexer client that went away)
// is not drawn for until it returns, and the hold is logged at both ends, since
// nothing else on screen or in the frame counter shows it.
func (a *App) terminalTaking() bool {
	held := a.pres.Blocked()
	switch blocked := held >= parameter.TerminalBlockedAfter; {
	case blocked && a.termBlocked.IsZero():
		a.termBlocked = time.Now().Add(-held) // [wall]
		a.log.Warn("app", "msg", "terminal stopped taking output; drawing paused",
			"held_ms", held.Milliseconds())
	case !blocked && held == 0 && !a.termBlocked.IsZero():
		a.log.Info("app", "msg", "terminal taking output again; drawing resumed",
			"held_ms", time.Since(a.termBlocked).Milliseconds()) // [wall]
		a.termBlocked = time.Time{}
	}
	return a.termBlocked.IsZero()
}

// frameWaits reports whether the presentation would hold a frame drawn now, which
// would go once the hold ends, as old as the hold; one that holds none takes each
func (a *App) frameWaits() bool {
	w, ok := a.pres.(waitingPresentation)
	return ok && w.Waits()
}

// applyMouseMode is the Router's terminal sink for mouse reporting state
func (a *App) applyMouseMode(enabled, motion bool) { a.pres.SetPointerMode(enabled, motion) }

// persistCell sets the zoom the player left the presentation at, as persistPlay
// sets [play], and says a write of the settings that failed: every presenting loop
// calls it
func (a *App) persistCell() {
	s := a.cfg.Settings
	a.sayUnsaved(s.Unsaved())
	z, ok := a.pres.(zoomPresentation)
	if !ok || s == nil {
		return
	}
	if cell := z.Cell(); cell != a.cell {
		a.cell = cell
		a.sayUnsaved(s.SetCell(cell))
	}
}

// sayLogFailure shows once what stopped the log or a journal writing, which the
// screen, the game's, leaves no other place to say until the process ends
func (a *App) sayLogFailure() {
	if msg := vlog.Unsaid(); msg != "" {
		a.ctx.SetStatusMessage("Logging failed: "+msg, parameter.StatusAlert)
	}
}

// keyReportApplier is the Router's sink for asking for key releases: from a terminal's
// protocol or a host's own key events, and a console keyboard's when the router says.
// Nil for a presentation that reports presses alone.
func (a *App) keyReportApplier() mode.KeyReportApplier {
	p, ok := a.pres.(keyReportPresentation)
	if !ok {
		return nil
	}
	return func(console bool) {
		allow := terminal.KeySourceProtocol | terminal.KeySourceHost
		if console {
			allow |= terminal.KeySourceConsole
		}
		p.SetKeyReport(terminal.KeyReportReleases, allow)
	}
}

// keyReported hands the presentation's answer to the router, which crosses it while
// keys are captured, and keeps it for the keys a paste taps
func (a *App) keyReported(releases bool) {
	a.releases = releases
	before := a.pushed()
	a.world.RunSafe(func() { a.router.KeyReported(releases) })
	if a.pushed() != before {
		a.scheduler.DispatchEventsImmediately()
	}
}

// inputTick advances input-driven work: mouse reporting reconciliation,
// auto-fire and button repeat, macro playback. Each macro intent settles
// before the next, so a chained motion observes the applied position.
// Returns false when the player quit.
func (a *App) inputTick() bool {
	a.persistPlay()
	a.persistCell()
	a.sayLogFailure()
	before := a.pushed()
	if a.processInputTick() || a.pushed() != before {
		a.scheduler.DispatchEventsImmediately()
	}

	for _, intent := range a.router.ProcessMacroTick() {
		before = a.pushed()
		if !a.handleIntent(intent) {
			return false
		}
		if a.pushed() != before {
			a.scheduler.DispatchEventsImmediately()
		}
	}
	return true
}
