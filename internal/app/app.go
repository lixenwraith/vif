package app

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/app/internal/corrector"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/app/internal/scribe"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/manifest"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/service"
	"github.com/lixenwraith/vif/internal/system"
	"github.com/lixenwraith/vif/internal/vlog"
)

// fallbackColorMode is published when no terminal exists to detect against
const fallbackColorMode = terminal.ColorMode256

// restartRequest is what one run asks the next one to be. Loop returns it and
// runConfig.restarted builds the next run from it on the command line Run was given,
// so the operator's own flags still decide everything a restart does not name — a
// pinned -seed most of all.
type restartRequest struct {
	// RestartAsk is what the membership asks of the next run, the whole of a
	// request the membership makes.
	membership.RestartAsk

	// provided is the scenario a join already holds, which a run joining the same
	// session again has no need to fetch twice.
	provided *resource.Scenario

	// Bots are the graphs of the seats this run held, which the next one seats again,
	// or with Seated unset those it was still to seat. Passphrase is the phrase its
	// doors took and its dials showed, the next one's too, with the keys kept of it.
	Bots       []string
	Seated     bool
	Passphrase string
	PhraseKeys *auth.KeyCache

	// Place is what a join that was not seated asked its session for, which the next
	// run asks again; its player's word is for that join alone (JoinPlace).
	Place JoinPlace

	// Play is how this run was left, which the next one starts as.
	Play paths.Play

	// Journal opens a journal in the next run from its start: this run was
	// journaling, or asked to start, when it was replaced.
	Journal bool

	// Console is what this run's console listed, which the next one lists on from
	Console []engine.ConsoleLine

	// Fitted is the screen this run fixed its map at as it fitted it (-size fit),
	// which the next one keeps as the size named, zeros where it fitted none
	Fitted screen

	// keys is this run's keymap (App.keys), which the next keeps where its own fails, and
	// left that its player was away (App.left), which nothing tells the next again
	keys *input.KeyTable
	left bool
}

// replaceWith latches req as the run to build next, as joinAnew alone does beside it.
// Its seats are read now rather than at the switch: what asks for a restart may be the
// session closing, which ends them before this run is replaced. The first request
// stands; a later one is refused.
func (a *App) replaceWith(req *restartRequest) bool {
	req.Bots, req.Seated = a.membership.SeatGraphs(), true
	req.Passphrase, req.PhraseKeys = a.membership.Passphrase()
	return a.restart.CompareAndSwap(nil, req)
}

// App owns the wired runtime: services, world, input, scheduler, and the selected
// presentation adapter.
type App struct {
	cfg runConfig

	hub *service.Hub
	log *vlog.Log
	presentationState
	networkSvc *service.NetworkService

	world    *engine.World
	ctx      *engine.GameContext
	scenario resource.Scenario
	// behaviors is the scenario's programs compiled once, which every world this
	// run builds steps and draws its data species by
	behaviors *system.BehaviorSet

	// restart is what this run is to be replaced by, latched either by the operator
	// command surface or by the authority's notice on the tick goroutine, and read
	// by Loop between two waits. Nil means this run ends when the player quits.
	restart atomic.Pointer[restartRequest]
	// gate says this run's join waits for its player's press (awaitJoinPress), where
	// alone its identity in the game it joins can be reset (sessionControl.ResetIdentity)
	gate         atomic.Bool
	inputMachine *input.Machine
	router       *mode.Router
	// keys is the built-in table with this run's keymap over it, the scenario's keys
	// not: what a restart whose keymap no longer reads keeps (loadKeymap)
	keys *input.KeyTable

	// seatScreen is this run's terminal as its seats follow it, published on each
	// resize by a run whose terminal is its geometry; nil until the first. seatRuns
	// are the runs it plays for its seats while they play (PlaySeat); seatRunsMu is
	// never held across a seat's own work.
	seatScreen atomic.Pointer[screen]
	seatRunsMu sync.Mutex
	seatRuns   []*seatRun

	scheduler      *engine.Scheduler
	frameReady     chan struct{}
	gameUpdateDone <-chan struct{}

	// probe is the supervised run's endpoint, nil when none was configured.
	// probeTick and probeAt are its stall detector: the last tick a probe read and
	// when it read it, so a stall is measured across reads rather than inside one.
	probe     io.Closer
	probeMu   sync.Mutex
	probeTick uint64
	probeAt   time.Time

	// life is the allocated session's lifetime policy: the first-guest window, the
	// empty-roster grace, and the drain a termination request opens. It exists on
	// every run and governs only the ones whose Config asked it to, so the dial and
	// probe paths can consult it without knowing which shape this run is.
	life *lifecycle.Controller

	// parked marks a dedicated host whose clock this run stopped because nobody is
	// in it, and vacantReset that the parked world has already been restarted for
	// this vacancy. They are separate from TimeControl's own paused flag because
	// only what parked a session may unpark it: an operator pause is refused in a
	// live session, and the lobby's pause is released by the start gate.
	parked      atomic.Bool
	vacantReset atomic.Bool

	// glue is the correction glue over this run's world: what the authority protocol
	// reads and writes, and what a journal's written worlds and a join's install go
	// through. It reads the run through correctionRun.
	glue corrector.Corrector

	// membership is this run's place in its session, and the protocol's view of it
	// beside the glue. It holds cfg's session half and reads the rest of the run
	// through membershipRun.
	membership membership.Membership

	// scribe keeps this run's journal and reads one back. It reads the run through
	// scribeRun.
	scribe scribe.Scribe

	// The three halves of the authority protocol, built together because they hold
	// references to each other: corrections is what this instance publishes and
	// installs, authority whether it is allowed to, and reach the links a
	// succession needs. See internal/converge.
	corrections *converge.Corrections
	authority   *converge.Authority
	reach       *converge.Reach
}

// startedIn is the size of the terminal this process was started in, read off the
// first standard stream still on it, since a run that shows nothing often has its
// output sent elsewhere; none for a process with no terminal
var startedIn = func() (int, int, bool) {
	for _, f := range []*os.File{os.Stdout, os.Stderr, os.Stdin} {
		if w, h, ok := terminal.WindowSize(f); ok {
			return w, h, true
		}
	}
	return 0, 0, false
}

// fitTerminal is the size of a run that shows nothing: the terminal it was started
// in where it fits (runConfig.fit) and that leaves a game area, else width by height
func (a *App) fitTerminal(width, height int) (int, int) {
	if !a.cfg.fit() {
		return width, height
	}
	if w, h, ok := startedIn(); ok && engine.ViewportFits(w, h) {
		return w, h
	}
	return width, height
}

// newApp wires the runtime for a run built with its wiring, releasing anything
// already started on failure.
func newApp(cfg runConfig) (*App, error) {
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	log := cfg.wiring.log
	if log == nil {
		// A driven run stamps its own ticks: a process may step several at once.
		log = vlog.Default()
		if cfg.Mode.Driven() {
			log = vlog.NewLog("")
		}
	}
	a := &App{
		cfg:  cfg,
		log:  log,
		hub:  service.NewHub(log),
		life: lifecycle.New(cfg.Lifetime),
	}
	a.membership.Open(membershipRun{a}, &a.cfg.Membership, &a.cfg.wiring.membership, &a.scenario, log, &a.glue, a.life)
	a.scribe.Open(scribeRun{a}, &a.scenario, log, a.hub, &a.glue)
	if a.cfg.Membership.JoinAddress != "" && a.cfg.wiring.networkConfig == nil {
		return nil, errors.New("join sessions must be started with app.Run")
	}
	if err := a.init(); err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
}

// init wires the runtime in dependency order; a headless run skips presentation
func (a *App) init() error {
	a.log.Info("app", "msg", "init started", "mode", a.cfg.Mode.String())

	// Root RNG seed; resolved first, since services and systems both derive
	// from it. A drawn seed is logged so any run replays with -seed.
	if a.cfg.Seed == 0 {
		a.cfg.Seed = uint64(time.Now().UnixNano()) // [wall] once per process
	}
	a.log.Info("app", "msg", "seed resolved", "seed", a.cfg.Seed)

	// Before the services, so a scenario that does not resolve fails before anything
	// is built for it, and before the journal anchor, which names what this run
	// turned out to be reading.
	if err := a.readScenario(); err != nil {
		return err
	}
	// After the scenario, whose max_players bounds what the transport admits.
	if a.cfg.Membership.HostAddress != "" && a.cfg.wiring.networkConfig == nil {
		a.cfg.wiring.networkConfig = a.membership.HostNetworkConfig()
	}
	// A guest's own port takes joins beside its peer links: as the host once it
	// authors the session, a successor taking players where its session reaches it,
	// and as its -relay door would while its player relays for others.
	if c := a.cfg.wiring.networkConfig; c != nil && c.AcceptPeer != nil {
		c.AcceptSession, c.OnAdmit = a.membership.GuestDoor()
	}
	if err := a.initServices(); err != nil {
		return err
	}
	if err := a.initWorld(); err != nil {
		return err
	}
	if a.cfg.Journal {
		notice, err := a.scribe.InitJournal(a.cfg.wiring.journalCarried)
		if err != nil {
			return err
		}
		a.cfg.Notice = JoinNotice(a.cfg.Notice, notice)
	}
	// After the journal opens, so a run that starts in a session notes it first.
	a.world.RunSafe(a.world.LatchSession)
	if a.cfg.Mode.Presents() {
		a.initPresentation()
	}
	if err := a.initInput(); err != nil {
		return err
	}
	if err := a.initScheduler(); err != nil {
		return err
	}
	a.ctx.SessionCtl = sessionControl{a.membership.Control(), a}

	a.log.Info("app", "msg", "init completed",
		"width", a.ctx.Width,
		"height", a.ctx.Height,
		"systems", len(a.world.Systems()))
	return nil
}

// initServices registers and initializes the I/O boundary. A driven run registers
// only what its mode presents, so no goroutine exists that the caller does not own.
func (a *App) initServices() error {
	// Event registry backs FSM trigger resolution and :emit; precedes FSM load
	event.EnsureRegistry()

	if err := a.initPresentationService(); err != nil {
		return err
	}
	if err := a.initNetworkService(); err != nil {
		return err
	}
	if err := a.initAudioService(); err != nil {
		return err
	}
	_ = a.hub.Register(service.NewFileService(resource.Files(a.cfg.Resources)))

	contentSrc, err := resource.Corpus(a.cfg.Resources, a.scenario)
	if err != nil {
		return fmt.Errorf("content path: %w", err)
	}
	_ = a.hub.Register(service.NewContentService(contentSrc, a.cfg.Seed))

	// Init in dependency order; rolls back internally on failure
	return a.hub.InitAll()
}

// initWorld builds the ECS world, the game context and the system set
func (a *App) initWorld() error {
	// Services take no world argument, so placement relative to InitAll is free
	a.world = engine.NewWorld()
	if a.cfg.Membership.Watch {
		a.world.Watch()
	}
	if a.cfg.wiring.membership.Bot {
		a.world.DriveByBot()
	}
	a.world.Resources.Rand = engine.NewRandResource(a.cfg.Seed)
	// A run reproducing a session draws that session's streams, and a session's
	// streams are drawn one below the number it reports: construction draws them and
	// then advances, so the game a host calls session N ran on the streams of N-1.
	// A host that has restarted is several games in, so a joiner counting from zero
	// would build a different world and be refused on the identity check for it.
	if a.cfg.Session > 1 {
		a.world.Resources.Rand.SetSession(a.cfg.Session - 1)
	}

	// Service resources bridged into the ECS
	a.hub.BindResources(a.world.Resources)
	if r := a.world.Resources.Network; r != nil {
		// A joiner is nobody until its seat names it (bindSeat), not the coordinator
		// a port with no identity otherwise stands for.
		if a.cfg.Membership.JoinAddress != "" && a.cfg.wiring.networkConfig != nil && a.cfg.wiring.networkConfig.ParticipantID == 0 {
			r.ParticipantID = 0
		}
		a.membership.BindSessionHooks(r)
		// A session endpoint exists, so this run is shared for its whole life whether
		// or not a peer is attached at a given tick. Latching here rather than
		// reading the port keeps the anchor, the D-14 verdict and the playout barrier
		// answering one question, which is what a reproduction adopts.
		a.world.MarkSessionShared()
	}

	// The terminal supplies color whenever one exists, but dimensions only when the
	// mode says so; a replay's come from the journal, via config
	width, height, colorMode, aspect := a.presentationGeometry(a.cfg.Width, a.cfg.Height)
	if a.cfg.fit() {
		// What its screen gave is the run's size: its seats' and the games' beside it
		a.cfg.Width, a.cfg.Height, a.cfg.wiring.geometryDefaulted = width, height, false
	}

	// GameContext initializes the remaining world resources.
	// A driven run uses the manual clock: game time is a pure function of ticks.
	if a.cfg.Mode.Driven() {
		a.ctx = engine.NewGameContextWithClock(a.world, width, height, engine.NewManualClock())
	} else {
		a.ctx = engine.NewGameContext(a.world, width, height)
	}
	a.ctx.AdoptConsole(a.cfg.wiring.console)
	a.membership.Bind(a.world, a.ctx)
	a.scribe.Bind(a.world, a.ctx)
	a.ctx.BindLog(a.log)
	a.ctx.SetTickInterval(cmp.Or(a.cfg.TickInterval, parameter.GameUpdateInterval))
	a.applyPlay()
	a.world.Resources.Config.ColorMode = colorMode
	a.world.Resources.Config.CellAspect = aspect

	// The floor applies before the latch and the boot script, which places the
	// first cursor from the map's size, or puts it on no cell at all
	cfg := a.world.Resources.Config
	cfg.MapMinWidth, cfg.MapMinHeight = a.scenario.MapMinWidth, a.scenario.MapMinHeight
	cfg.CursorsOffMap, cfg.CursorsFixed, cfg.ContentBlocks = a.scenario.CursorsOffMap, a.scenario.CursorsFixed, a.scenario.ContentBlocks
	cfg.CursorStepX, cfg.CursorStepY = a.scenario.MapStepWidth, a.scenario.MapStepHeight
	cfg.NavRefreshTicks, cfg.NavRebuildTicks = a.scenario.NavRefreshTicks, a.scenario.NavRebuildTicks
	if w, h := cfg.FloorMapSize(cfg.MapWidth, cfg.MapHeight); w != cfg.MapWidth || h != cfg.MapHeight {
		a.world.SetupMap(w, h, false, cfg.CropOnResize, false)
	}
	a.applyMapLatch()

	if n := a.cfg.StatTicks; n != 0 {
		if n < 0 {
			n = 0 // explicit disable
		}
		a.world.Resources.Status.SetSnapshotInterval(uint64(n))
	}

	// Recorder is laid out at Freeze; enabling it here only sizes the ring.
	// Opt-in: an explicit depth always wins, the default applies only when a
	// log session is configured. A bare run installs no recorder, so no
	// trigger can write a file the operator did not ask for.
	recDepth := a.cfg.RecTicks
	if recDepth == 0 && vlog.Enabled() {
		recDepth = parameter.RecorderDepthTicks
	}
	a.world.Resources.Status.EnableRecorder(recDepth)

	// Corpus telemetry needs the registry NewGameContext creates
	content := service.MustGet[*service.ContentService](a.hub, "content")
	content.PublishStatus(a.world.Resources.Status)
	a.glue.Open(correctionRun{a}, a.world, a.log, content, &a.scenario)
	// The protocol is built here rather than before init because it reads the
	// telemetry cells and the status registry this world owns. Nothing can reach
	// it earlier: the transport hooks bound above answer nothing until the service
	// is started, which is after construction returns.
	a.corrections, a.authority, a.reach =
		converge.New(a.instance(), a.glue.Telemetry(), a.world.Resources.Status)
	a.membership.SetConverge(a.corrections, a.authority, a.reach)
	if a.cfg.Membership.SlowPolicy != nil {
		a.authority.SetSlowPolicy(*a.cfg.Membership.SlowPolicy)
	}
	if a.cfg.Membership.ShedPolicy != nil {
		a.authority.SetShedPolicy(*a.cfg.Membership.ShedPolicy)
	}

	// Initial rate; ParseScale rejects "" so a bare run stays at real time
	if s, ok := engine.ParseScale(a.cfg.TimeScaleSpec); ok {
		a.ctx.StartScale = s
		a.ctx.TimeCtl.SetScale(s)
	}
	// The host can wait in the lobby much longer than a joiner. Freeze both clocks
	// before the FSM creates any game-time deadline, then release them only after
	// the common start gate. Otherwise the lobby wait ages every absolute deadline
	// before tick one.
	if a.cfg.Membership.HostAddress != "" || a.cfg.Membership.JoinAddress != "" {
		a.ctx.TimeCtl.SetPaused(true)
	}

	// Systems; AddSystem sorts by Priority(), manifest order breaks ties.
	// MetaSystem takes the context and BehaviorSystem the compiled programs, so
	// the generator constructs neither; their profiles stay in
	// manifest.ContextSystems. The prototypes and the scenario's loot go in first:
	// loot, soft collision and meta size their data rows by them.
	a.world.Resources.Behaviors = a.behaviors.Prototypes()
	a.world.Resources.Loot = *a.behaviors.Loot()
	a.world.Resources.Maps = a.behaviors.Maps()
	for _, sys := range manifest.BuildSystems(a.world) {
		a.world.AddSystem(sys, manifest.ProfileFor(sys.Name()))
	}
	for _, sys := range []engine.System{system.NewMetaSystem(a.ctx), system.NewBehaviorSystem(a.world, a.behaviors)} {
		a.world.AddSystem(sys, manifest.ProfileFor(sys.Name()))
	}
	// One ordered pass initializes the complete set, as a reset does; an unknown
	// dependency or a cycle is a startup error. Before the session advances, so
	// the streams drawn here are this game's and the journal anchor reads the
	// session that follows them.
	if err := a.world.InitSystems(); err != nil {
		return fmt.Errorf("system dependencies: %w", err)
	}
	a.world.Resources.Rand.NextSession()
	return nil
}

// applyPlay starts the run as its [play] says; a purge returns to these values.
func (a *App) applyPlay() {
	p := a.cfg.Play
	a.ctx.StartAutoFire = 0
	if p.AutoWeapon {
		a.ctx.StartAutoFire |= engine.AutoFireWeapon
	}
	if p.AutoSpecial {
		a.ctx.StartAutoFire |= engine.AutoFireSpecial
	}
	a.ctx.StartMouseFree = p.FollowMouse
	a.ctx.AutoFire.Store(a.ctx.StartAutoFire)
	a.ctx.MouseFreeMode.Store(p.FollowMouse)
	a.ctx.MouseDisabled.Store(!p.Mouse)
	a.ctx.OverlayHUD.Store(p.HUD)
	a.ctx.Relaying.Store(p.Relay)
	a.ctx.Takeover.Store(p.Takeover)
	a.ctx.Lan.Store(p.Lan)
	a.ctx.SpectatePlayer.Store(p.SpectateDomain == parameter.SpectateDomainPlayer)
	a.ctx.WaitStart.Store(p.Wait && a.cfg.Mode.OwnsInput())
	a.ctx.MaxFPS.Store(int32(p.MaxFPS))
	a.ctx.PauseMenu.Store(p.PauseMenu)
	a.ctx.PauseCommand.Store(p.PauseCommand)
	a.ctx.OcclusionDim.Store(p.OcclusionDim)
	a.ctx.DimPause.Store(p.DimPause)
	a.ctx.DimMenu.Store(p.DimMenu)
	a.world.SetCameraEdge(p.CameraEdge)
}

// livePlay is the run's [play] as it stands: what the next run starts from and
// what the settings file is kept at.
func (a *App) livePlay() paths.Play {
	p := a.cfg.Play
	auto := a.ctx.AutoFire.Load()
	p.AutoWeapon, p.AutoSpecial = auto&engine.AutoFireWeapon != 0, auto&engine.AutoFireSpecial != 0
	p.Mouse = !a.ctx.MouseDisabled.Load()
	p.FollowMouse = a.ctx.MouseFreeMode.Load()
	p.HUD = a.ctx.OverlayHUD.Load()
	p.Relay = a.ctx.Relaying.Load()
	p.Takeover = a.ctx.Takeover.Load()
	p.Lan = a.ctx.Lan.Load()
	p.SpectateDomain = a.ctx.SpectateDomain()
	p.MaxFPS = int(a.ctx.MaxFPS.Load())
	p.PauseMenu = a.ctx.PauseMenu.Load()
	p.PauseCommand = a.ctx.PauseCommand.Load()
	p.OcclusionDim, p.DimPause, p.DimMenu = a.ctx.OcclusionDim.Load(), a.ctx.DimPause.Load(), a.ctx.DimMenu.Load()
	p.CameraEdge = a.world.CameraEdge()
	if a.cfg.Mode.OwnsInput() { // a run nobody plays never waits, whatever the setting
		p.Wait = a.ctx.WaitStart.Load()
	}
	a.audioPlay(&p)
	return p
}

// persistPlay sets each [play] value the player changed on the process's settings,
// which their save goroutine writes back
func (a *App) persistPlay() {
	s := a.cfg.Settings
	if s == nil || a.livePlay() == a.cfg.Play && a.ctx.Chosen.Load() == 0 {
		return
	}
	var was, now paths.Play
	a.world.RunSafe(func() { // as a choice marks what it sets, and a redial copies the config
		live := a.livePlay()
		was, now = a.chosen(a.cfg.Play, live)
		a.cfg.Play = live
	})
	a.sayUnsaved(s.SetPlay(was, now))
}

// chosen is was and now as SetPlay takes them: of the keys a pin or a purge also
// sets, what its player chose since the last call is set, changed or not, and no
// other change, which the run keeps but never writes back
func (a *App) chosen(was, now paths.Play) (paths.Play, paths.Play) {
	marks, on := a.ctx.Chosen.Swap(0), a.ctx.ChosenOn.Load()
	for _, key := range []struct {
		chosen   uint32
		was, now *bool
	}{
		{engine.AutoFireWeapon, &was.AutoWeapon, &now.AutoWeapon},
		{engine.AutoFireSpecial, &was.AutoSpecial, &now.AutoSpecial},
		{engine.ChosenHUD, &was.HUD, &now.HUD},
		{engine.ChosenFree, &was.FollowMouse, &now.FollowMouse},
	} {
		if marks&key.chosen != 0 {
			*key.now = on&key.chosen != 0 // as chosen, whatever a pin or a purge set since
			*key.was = !*key.now
		} else {
			*key.now = *key.was
		}
	}
	return was, now
}

// sayUnsaved reports err, a change the settings refused or a write of them that
// failed, which the next change or the run's end tries again; nil is none to say
func (a *App) sayUnsaved(err error) {
	if err == nil {
		return
	}
	a.log.Warn("app", "msg", "settings not saved", "error", err.Error())
	if a.ctx != nil {
		a.ctx.SetStatusMessage("Settings not saved: "+err.Error(), parameter.StatusAlert)
	}
}

// applyMapLatch installs this run's D-14 position before any system is built and
// before the FSM boot script spawns cursor slot zero at the center of the map.
// LockMap alone closes the crop path and engages the playout barrier; a run
// reproducing a session also carries the bounds it must start on. A person's run
// that names its size, in no session, plays a map fixed at it or, to fit, as built.
func (a *App) applyMapLatch() {
	if a.cfg.LockMap {
		a.world.MarkSessionShared()
	} else if a.cfg.Mode.OwnsGeometry() && (a.cfg.FitSize || a.cfg.Width > 0 && a.cfg.Height > 0) {
		a.cfg.FixMap = true
		if a.cfg.FitSize {
			a.cfg.Width, a.cfg.Height = a.ctx.Width, a.ctx.Height
		}
		a.cfg.MapWidth, a.cfg.MapHeight = engine.Viewport(a.cfg.Width, a.cfg.Height)
		a.cfg.CropOnResize = true
	}
	if a.cfg.FixMap {
		a.world.FixMap()
		a.ctx.PublishMapLock()
	}
	cfg := a.world.Resources.Config
	if a.cfg.MapWidth <= 0 || a.cfg.MapHeight <= 0 {
		return
	}
	if a.cfg.MapWidth == cfg.MapWidth && a.cfg.MapHeight == cfg.MapHeight &&
		a.cfg.CropOnResize == cfg.CropOnResize {
		return
	}
	a.world.SetupMap(a.cfg.MapWidth, a.cfg.MapHeight, false, a.cfg.CropOnResize, false)
}

// initInput builds the intent pipeline. Kept headless because intents are the
// injection path; only the terminal mouse sink is skipped.
func (a *App) initInput() error {
	a.inputMachine = input.NewMachine()
	if err := a.loadKeymap(); err != nil {
		return err
	}
	a.router = mode.NewRouter(a.ctx, a.inputMachine)
	if a.cfg.Mode.OwnsInput() {
		a.router.SetMouseModeApplier(a.applyMouseMode)
		a.router.SetKeyReportApplier(a.keyReportApplier())
	}
	return nil
}

// handleIntent tags the producer and keeps the whole router path under the world
// lock; mode must never acquire that lock itself.
func (a *App) handleIntent(intent *input.Intent) bool {
	origin := event.OriginInput
	if intent.MacroPlayback {
		origin = event.OriginMacro
	}
	cont := true
	a.world.RunSafe(func() {
		a.world.WithOrigin(origin, func() {
			cont = a.router.Handle(intent)
		})
	})
	return cont
}

// processInputTick takes the lock here because no input event wraps timer-driven
// reads of cursor state.
func (a *App) processInputTick() bool {
	emitted := false
	a.world.RunSafe(func() {
		emitted = a.router.ProcessInputTick()
	})
	return emitted
}

// initScheduler wires the scheduler, loads the FSM, and registers the
// systems that handle events
func (a *App) initScheduler() error {
	a.frameReady = make(chan struct{}, 1)
	a.scheduler, a.gameUpdateDone = engine.NewScheduler(
		a.world,
		a.ctx.TimeCtl,
		a.world.TickInterval(),
		a.frameReady,
	)
	a.glue.SetScheduler(a.scheduler)
	a.membership.SetScheduler(a.scheduler)
	a.scribe.SetScheduler(a.scheduler)
	a.scheduler.SetJournalDigest(a.scribe.JournalDigestLocked)

	register := func(m *fsm.Machine[*engine.World]) { manifest.RegisterFSMComponents(m, a.behaviors.Declared()) }
	doc, err := a.scenario.Document()
	if err == nil {
		err = a.scheduler.LoadScenario(doc, register)
	}
	if err != nil {
		return fmt.Errorf("load scenario %s: %w", a.scenario.Name, a.scenario.Place(err))
	}
	if err := resource.CheckLocalTriggers(a.scenario, a.scheduler.LocalTriggers()); err != nil {
		return fmt.Errorf("scenario %s: %w", a.scenario.Name, a.scenario.Place(err))
	}

	for _, sys := range a.world.Systems() {
		if h, ok := sys.(event.Handler); ok {
			a.scheduler.RegisterEventHandler(h)
		}
	}
	return nil
}

// Close stops the scheduler before the services it depends on
// Safe on a partially constructed App
func (a *App) Close() {
	a.log.Info("app", "msg", "shutdown started")
	begin := time.Now()
	// Its viewers watch again, and a routed game is resumed, where the run replacing
	// this one reopens the door.
	req := a.restart.Load()
	a.membership.CloseNearby()
	a.membership.CloseSeats(false)
	a.membership.CloseFeed(req != nil && req.Host != "")
	if a.scheduler != nil {
		a.scheduler.Stop()
	}
	a.membership.LeavePlace()
	a.membership.ClosePendingJoin()
	if a.corrections != nil {
		a.corrections.Close()
	}
	a.reach.Close()
	a.closeProbe()
	a.membership.CloseMidRunPort()
	a.glue.DiscardStaging()
	a.hub.StopAll()
	// Last of the links: a door's guests and its feed ride its control connection,
	// so what the run told them on its way out goes before the door ends.
	a.membership.CloseDoor(req != nil && req.Host != "")
	a.membership.AwaitDoors()
	a.membership.ClosePassphraseDoor(req != nil && req.PhraseKeys != nil && req.JoinPhrase == "")
	a.scribe.CloseAtExit()
	// What the process's runs set of the settings, written before it may end; a writer
	// holding their store holds the end no longer than a lock is waited for
	a.cfg.Settings.Flush()
	a.sayUnsaved(a.cfg.Settings.Unsaved())

	a.log.Info("app", "msg", "shutdown completed", "us", time.Since(begin).Microseconds())
}

// loadKeymap merges an external key table, read as this build brings it up to date
// (input.UpgradeKeymap), over the embedded default document, and the scenario's own
// keys over both for its run. It writes nothing: the process writes the player's
// own back once, at its start (resource.UpgradeKeymap). A restart whose keymap no
// longer reads, edited while the game ran, keeps the one the run before read.
func (a *App) loadKeymap() error {
	kt, err := readKeymap(a.cfg.Resources)
	switch {
	case err != nil && a.cfg.wiring.keys == nil:
		return fmt.Errorf("keymap %w", err)
	case err != nil:
		kt = a.cfg.wiring.keys
		a.cfg.Notice = JoinNotice(a.cfg.Notice, fmt.Sprintf("Keymap %v; the last one read is kept", err))
	}
	a.keys = kt
	if a.scenario.Keys != nil {
		kt = input.MergeKeyTable(kt, a.scenario.Keys)
	}
	a.inputMachine.SetKeyTable(kt)
	a.ctx.KeyTable = kt
	return nil
}

// readKeymap is the built-in key table with the keymap o names over it, read up to
// date; an error names what failed, for "keymap" to lead
func readKeymap(o resource.Options) (*input.KeyTable, error) {
	kt := input.DefaultKeyTable()
	data, path, err := resource.Keymap(o)
	if err != nil {
		return nil, fmt.Errorf("load: %w", err)
	}
	if data == nil {
		return kt, nil
	}
	if data, _, err = input.UpgradeKeymap(data); err == nil {
		var override *input.KeyTable
		if override, err = input.LoadKeyConfig(data); err == nil {
			return input.MergeKeyTable(kt, override), nil
		}
	}
	return nil, fmt.Errorf("%s: %w", path, err)
}

// readScenario reads this run's scenario whole. Reading it rather than pointing the
// loader at a directory is what gives the run a digest to be identified by, and the
// one seam a scenario that arrived from a peer enters through.
func (a *App) readScenario() error {
	sc, err := resource.LoadScenario(a.cfg.Resources)
	if err != nil {
		return fmt.Errorf("scenario: %w", err)
	}
	if err := a.membership.PlayersFit(sc); err != nil {
		return err
	}
	programs, err := sc.Behaviors()
	if err != nil {
		return fmt.Errorf("scenario: %w", err)
	}
	loot, err := sc.Loot()
	if err != nil {
		return fmt.Errorf("scenario: %w", err)
	}
	set, err := system.CompileBehaviors(programs, loot)
	if err != nil {
		return fmt.Errorf("scenario %s: %w", sc.Name, sc.Place(err))
	}
	a.behaviors, a.scenario = set, sc
	a.log.Info("app", "msg", "scenario loaded", "name", sc.Name, "digest", sc.Short(), "files", sc.Files())
	return nil
}
