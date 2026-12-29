package engine

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/prof"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
	"github.com/lixenwraith/vif/pkg/navigation"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
)

// Auto-fire is a mask of what fires by itself: AutoFireWeapon every weapon the
// cursor holds, as the fire key does, and AutoFireSpecial the special
const (
	AutoFireWeapon uint32 = 1 << iota
	AutoFireSpecial
	AutoFireBoth = AutoFireWeapon | AutoFireSpecial
)

// AutoFireKinds names each bit of the mask, by its position, as :auto spells it
var AutoFireKinds = [...]string{"weapon", "special"}

// Chosen marks a [play] key that a pin or a purge also sets as its player's choice:
// each auto-fire bit its own, ChosenHUD the HUD and ChosenFree the free mouse
const (
	ChosenHUD = AutoFireSpecial << (1 + iota)
	ChosenFree
)

// NavigationDebugState is one runtime's operator view of navigation internals.
type NavigationDebugState struct {
	Flow                 *navigation.FlowFieldCache
	CompositeFlow        *navigation.FlowFieldCache
	CompositePassability *navigation.CompositePassability
	ShowFlow             bool
	ShowComposite        bool
	GroupID              uint8
}

// SessionController methods run under the world lock; taking it again deadlocks.
type SessionController interface {
	// Empty authority keeps the run's policy, empty listing its listing. Doors a
	// passphrase gates open after it returns, and the status line says how it went.
	BeginHosting(addr, authority, listing string) error
	// Join shows target's door phrase, "" for none, which that door must prove it
	// holds too; without one a door that asks is shown the run's own.
	Join(target, phrase string) error
	// Spectate replaces the run with one that only watches target's session, from
	// the slot named first: it takes no place there.
	Spectate(target string, slot uint8) error
	// Register, Login and Logout run against a site's account service in the
	// background and report on the status line; a native run keeps the sign-in for
	// the site's front door, a page's browser keeps the cookie the site set.
	Register(site, name, password string) error
	Login(site, name, password string) error
	Logout(site string) error
	// SetPassphrase sets what this run's doors take, the phrase given, one made for
	// "new", which BeginHosting shows as they open, or none for "off"; a run in a
	// session others hold is refused, since that session's doors keep theirs.
	SetPassphrase(phrase string) error
	RequestSession(site string, players, bots int, scenario string) error
	// SiteScenarios is what site offers a requested session to play, as it last
	// listed it, with what to say while there is no list: still asked, or why
	// none came. AskSiteScenarios has it asked off the lock unless an answer stands.
	SiteScenarios(site string) ([]SiteScenario, string)
	AskSiteScenarios(site string)
	HostError() error
	JoinError() error
	// Leave takes the run out of its session into one of its own, the world as it
	// stands; the run's loop serves it and the status line says how it went.
	Leave() error
	LeaveError() error
	// ResetIdentity has the join this run waits at its gate with give up the place
	// its game kept for the run, so its press joins under a new identity.
	ResetIdentity() error
	ResetIdentityError() error
	// False means the current scenario can reset without replacing the run.
	ChangeScenario(name string) (bool, error)
	// Scenarios names what ChangeScenario starts by name, and the one running.
	Scenarios() (names []string, current string)
	SessionSummary() string
	// A solo run opens a session with no listener for its bots. BotError is why
	// AddBot would refuse whatever it is asked, nil when it would try.
	AddBot(graph string) error
	BotError() error
	DropBot(slot int) error
	RemoveBot(id uint64) error
	BotSummary() string
	Bots() []BotSeat
	// BotFiles runs one of BotVerbs that keeps bot files, its word first, and
	// returns what it tells the operator, a line each.
	BotFiles(words []string) ([]string, error)
	// BotGraphs names the graphs a seat of this run can play and whose each is
	BotGraphs() []BotGraph
	Participants() []SessionParticipant
	DropPlayer(slot int) error
	RemovePlayer(entity core.Entity) error
	// StartJournal asks for a journal from where the run stands, this instance's
	// with slot -1 or else the bot seat's this run holds on slot, and StopJournal
	// for one to close; the run's loop serves either once the command has settled
	// and the status line says how it went. Journaling is whether this instance
	// records once its asks are served, and JournalSummary names its journal and seats'.
	StartJournal(slot int) error
	StopJournal(slot int) error
	JournalError() error
	Journaling() bool
	JournalSummary() string
	// Nearby lists the sessions found on the local network and keeps the run
	// looking for them a while longer; ReportNearby says them on the status line
	// once the hosts there had a moment to answer. Announce has the run read
	// GameContext.Lan again, which its player just changed.
	Nearby() []NearbySession
	ReportNearby()
	Announce()
}

// BotVerbs are the words after :bot and -bot that name no graph, each with what
// follows it: add and drop seat and unseat, and the rest keep bot files. A
// graph's networks are one or several, joined by commas, and @<scenario> reads
// a graph and what it learned in that scenario, not the run's.
var BotVerbs = [][2]string{
	{"add", "[N[:graph]|graph]"},
	{"drop", "<slot>"},
	{"list", "[<scenario>]"},
	{"create", "<name> [import <graph>[.<networks>]]"},
	{"import", "<graph>[.<networks>] <name>"},
	{"export", "<graph>[@<scenario>][.<networks>] <file>"},
	{"clear", "<graph>[@<scenario>][.<networks>]"},
}

// BotWords splits what follows :bot or -bot at its spaces. What stands between
// double quotes is one word whatever it holds, so a path may hold a space.
func BotWords(text string) []string {
	var words []string
	var word strings.Builder
	quoted, begun := false, false
	for _, r := range text {
		switch {
		case r == '"':
			quoted, begun = !quoted, true
		case (r == ' ' || r == '\t') && !quoted:
			if begun {
				words, begun = append(words, word.String()), false
				word.Reset()
			}
		default:
			word.WriteRune(r)
			begun = true
		}
	}
	if begun {
		words = append(words, word.String())
	}
	return words
}

// BotVerb splits the words after :bot and -bot into a verb and what follows it:
// add where the first word is no verb, so a graph or a count alone seats bots.
func BotVerb(words []string) (string, []string) {
	if len(words) > 0 && BotUsage(words[0]) != "" {
		return words[0], words[1:]
	}
	return "add", words
}

// BotUsage spells verb with what follows it, "" for a word that is no verb, and
// with no verb the whole grammar.
func BotUsage(verb string) string {
	var all []string
	for _, v := range BotVerbs {
		spelled := strings.TrimSpace(v[0] + " " + v[1])
		if v[0] == verb {
			return spelled
		}
		all = append(all, spelled)
	}
	if verb != "" {
		return ""
	}
	return "[" + strings.Join(all, " | ") + "]"
}

// SiteScenario is a scenario a site offers a requested session, as the menu lists it
type SiteScenario struct {
	Name, Description string
}

// NearbySession is a session found on the local network, as the menu lists it.
type NearbySession struct {
	ID       string // its own among the sessions listed
	Name     string // what the session answers to, empty for none
	Scenario string
	Address  string // where its door is
	Target   string // the link a join dials
	Players  int
	Ceiling  int
	Waiting  bool   // its game has not started
	Refusal  string // why this build cannot join it, empty when it can
}

type SessionParticipant struct {
	Entity core.Entity
	Slot   uint8
	Holder uint32
	Bot    bool   // a bot drives it: a seat its holder brought, or a run a bot plays itself
	Name   string // the account's, attested by the site; empty for an anonymous player
	Local  bool
	Away   bool // a Wraith waits in the slot for the participant's return
}

// BotGraph is a graph a seat can play: its name, whose it is, the player's, an
// installed one, the scenario's or the shipped, and what it has learned in the
// run's scenario, "" on a host that keeps none
type BotGraph struct{ Name, Owner, Learned string }

type BotSeat struct {
	ID       uint64 // Holder-local identity; roster slots and participant IDs can be reused
	Slot     uint8
	Graph    string
	Joining  bool
	Stopping bool
}

// GameContext holds all game state including the ECS world
type GameContext struct {
	// === Immutable After Init ===

	// Set once in NewGameContext, and pointers/values never modified, safe for concurrent read without sync

	World   *World       // ECS world; has internal lock
	State   *GameState   // Centralized game state; has internal lock
	TimeCtl *TimeControl // Sole time surface: reads, rate, pause, step; registry-bound

	// How the run started, which a purge returns to
	StartScale     TimeScale
	StartAutoFire  uint32
	StartMouseFree bool

	KeyTable        *input.KeyTable
	Log             *vlog.Log
	NavigationDebug NavigationDebugState

	// SessionCtl is the App-level session lifecycle the operator surface reaches
	// through. It is nil in a harness that builds no transport, so every caller
	// checks. The context cannot own this itself: opening a session binds a socket
	// and starts goroutines, which belong to the runtime rather than to the world.
	SessionCtl SessionController

	// === Atomic (Self-Synchronized) ===

	FrameNumber atomic.Int64 // Render frame counter; incremented by main loop

	MacroRecording      atomic.Bool  // True when macro is recording
	MacroRecordingLabel atomic.Int32 // Current recording label (rune), 0 if not recording
	MacroPlaying        atomic.Bool  // True when any macro is playing
	MacroClearFlag      atomic.Bool  // Set by :new to signal macro reset

	MouseFreeMode atomic.Bool // Free cursor movement (motion tracking)
	MouseDisabled atomic.Bool // All mouse input ignored

	AutoFire atomic.Uint32 // AutoFireWeapon and AutoFireSpecial, each set while on

	// Relaying carries any participant's artifacts toward the authority, not only
	// those that joined through this run; off unless its player turns it on
	Relaying atomic.Bool

	// Takeover lets a session whose host chose migrate move to this run when that
	// host goes, as [play] takeover sets it: a session joined with it on is told a
	// port this run listens on. Off unless its player turns it on
	Takeover atomic.Bool

	// Lan announces the games this run hosts to the local network, as [play] lan
	// sets it; off unless its player turns it on
	Lan atomic.Bool

	// SpectatePlayer shows the spectators of a session this run hosts the player
	// domain of each cursor its process plays beside the shared world, as [play]
	// spectate_domain sets it; off, the shared domain, unless its player asks
	SpectatePlayer atomic.Bool

	// WaitStart holds each new game this run starts until its player's first press;
	// only a run a person plays turns it on
	WaitStart atomic.Bool

	// MaxFPS caps the frames this run draws a second, as [play] max_fps sets it; 0
	// leaves the rate to the presentation
	MaxFPS atomic.Int32

	// PauseMenu and PauseCommand pause a run that may pause while an overlay or the
	// command line is open, as [play] pause_menu and pause_command set them
	PauseMenu, PauseCommand atomic.Bool

	// OcclusionDim darkens the background under a glyph or an effect, and DimPause
	// and DimMenu the world while it is paused or a window is open over it
	OcclusionDim, DimPause, DimMenu atomic.Bool

	// NoCheats refuses the commands that set this run's player's own state, by its
	// own -no-cheats, and SessionNoCheats by its session host's; the membership keeps both
	NoCheats, SessionNoCheats atomic.Bool

	KeyCapture input.KeyCapture // Keys the scenario takes from play-mode parsing
	modeAsk    atomic.Int32     // A play mode the scenario asked for, plus one, till the router takes it

	// Viewer marks the command line as a replay viewer's: the recording authors the
	// world, so a command may inspect it but not change it.
	Viewer atomic.Bool

	// ReplaySeek hands :replay to the player presenting this world: tick of the run
	// it shows, or the recording's start on restart. Nil outside a replay.
	ReplaySeek func(tick uint64, restart bool)

	// === Main-Loop Exclusive ===

	// Terminal geometry, written only by MetaSystem's EventScreenResize handler
	// under the world lock. Every reader holds the same lock: HandleResizeLocked,
	// SnapshotContext, and the RenderContext build in App.frame.

	Width, Height            int // Terminal dimensions
	GameXOffset, GameYOffset int // Game area offset from terminal origin

	// The surface overlays are placed on when it is not the simulated terminal;
	// zero when it is. Written by a replay's presenting loop, which runs its ticks.
	presentW, presentH int

	// The rows at the surface's foot a touch host's keyboard and the strip it draws
	// above it hide, none while it is down; written by the frame's build
	keyboardRows int

	// === Context Exclusive ===

	// No sync required
	lastFPSUpdate time.Time
	frameCountFPS int64

	// === Atomic States ===

	// The command line or overlay open over the play mode GameState holds; ModeNormal for none
	operatorMode atomic.Int32

	// Status bar state (atomic pointers for lock-free access)
	line          atomic.Pointer[Line]       // nil when none is typed
	statusMessage atomic.Pointer[statusLine] // nil when none was posted
	statusGoal    atomic.Pointer[string]     // the held line (parameter.StatusKinds' Held)
	lastCommand   atomic.Pointer[string]
	// Every message posted, for the console; it locks only itself
	console consoleLog

	// Overlay state (atomic for lock-free access)
	overlayActive  atomic.Bool
	overlayTitle   atomic.Pointer[string]
	overlayScroll  atomic.Int32
	overlayContent atomic.Pointer[core.OverlayContent]

	// Overlay geometry, recomputed on resize; content height published by the renderer
	overlayGeom     atomic.Pointer[OverlayGeometry]
	consoleGeom     atomic.Pointer[OverlayGeometry]
	overlayContentH atomic.Int32

	// Card selection and pinning; snapshots are immutable once published
	overlaySelectable atomic.Bool
	overlaySelKey     atomic.Pointer[string]
	overlayCards      atomic.Pointer[[]OverlayCardRef]
	overlayPins       atomic.Pointer[[]string]

	// Telemetry card filter; editing routes text input to the query
	overlayFilter        atomic.Pointer[string]
	overlayFilterEditing atomic.Bool

	// OverlayHUD draws pinned metric groups over the game area
	OverlayHUD atomic.Bool
	// Chosen marks, by ChosenHUD, ChosenFree and the auto-fire bits, what its player
	// set since the loop that applies their input last read it
	Chosen atomic.Uint32
	// ChosenOn is the value each Chosen key was chosen at
	ChosenOn atomic.Uint32

	// OverlayMachine labels each instance of a machine species with its state
	OverlayMachine atomic.Bool

	// Cached status pointers
	statFPS       *atomic.Int64
	statFrame     *atomic.Int64
	statScreenW   *atomic.Int64
	statScreenH   *atomic.Int64
	statMapLocked *atomic.Bool
	statMode      *status.AtomicString
}

// NewGameContext creates a GameContext on the interactive clock
func NewGameContext(world *World, width, height int) *GameContext {
	return newGameContext(world, width, height, NewPausableClock(), vlog.Default())
}

// NewGameContextWithClock creates a GameContext on a caller-supplied time source.
// Headless and replay runs pass a ManualClock.
func NewGameContextWithClock(world *World, width, height int, clock Clock) *GameContext {
	return newGameContext(world, width, height, clock, vlog.NewLog(""))
}

func newGameContext(world *World, width, height int, clock Clock, log *vlog.Log) *GameContext {
	ctx := &GameContext{
		World:          world,
		Width:          width,
		Height:         height,
		Log:            log,
		StartScale:     ScaleNormal,
		StartAutoFire:  AutoFireBoth,
		StartMouseFree: parameter.DefaultMouseFreeMode,
	}

	ctx.PauseMenu.Store(true)
	ctx.OcclusionDim.Store(true)
	ctx.DimPause.Store(true)
	ctx.DimMenu.Store(true)
	ctx.PauseCommand.Store(true)

	// Calculate game area
	viewportWidth, viewportHeight := ctx.updateGameArea()

	// -- Initialize Resources --

	// 1. Status Registry (before other resources that may use it)
	world.Resources.Status = status.NewRegistry()
	world.Resources.Status.SetLog(log)
	world.Resources.Status.SetSnapshotInterval(parameter.StatSnapshotTicks)
	world.updateMutex.BindStatus(world.Resources.Status)
	world.Positions.BindTelemetry(world.Resources.Status)
	world.BindPredictionTelemetry(world.Resources.Status)
	world.Resources.Prof = prof.New(world.Resources.Status)
	world.Resources.NavigationDebug = &ctx.NavigationDebug

	// 2. Context metrics; registered before Freeze, written by their owners
	reg := world.Resources.Status
	ctx.statFPS = reg.Ints.Get("engine.fps")
	ctx.statFrame = reg.Ints.Get("context.frame")
	ctx.statScreenW = reg.Ints.Get("context.screen_w")
	ctx.statScreenH = reg.Ints.Get("context.screen_h")
	ctx.statMapLocked = reg.Bools.Get("context.map_locked")
	ctx.statMode = reg.Strings.Get("context.mode")

	// 3. Time control; registers its metrics before Freeze
	ctx.TimeCtl = NewTimeControl(clock, reg)

	// 4. Config Resource
	// Initial: Map = Viewport, CropOnResize on until a map setup says otherwise
	world.Resources.Config = &ConfigResource{
		MapWidth:       viewportWidth,
		MapHeight:      viewportHeight,
		ViewportWidth:  viewportWidth,
		ViewportHeight: viewportHeight,
		CameraX:        0,
		CameraY:        0,
		CropOnResize:   true,
		CellAspect:     vmath.RefAspect,
	}
	world.Positions.Resize(viewportWidth, viewportHeight)

	// 5. Time Resource (Initial state). Boot FSM actions can create deadlines
	// before tick one, while a network lobby is paused. Seed their game clock at
	// the same tick-derived origin processTick uses, never at the pacing clock's
	// wall instant.
	world.Resources.Time = &TimeResource{}
	world.Resources.Time.Update(SimEpoch, ctx.TimeCtl.RealTime(), world.tick)

	// 6. Event Queue Resource
	world.Resources.Event = &EventQueueResource{Queue: event.NewEventQueue()}

	// 7. Game GameState
	ctx.State = NewGameState()
	world.Resources.Game = &GameStateResource{State: ctx.State}

	// 8. Transient Resource
	world.Resources.Transient = NewTransientResource()
	world.Resources.View = NewViewResource()
	world.Resources.KrakenShape = NewKrakenShapeResource()
	world.Resources.DevourerShape = &component.DevourerShape{}
	world.Resources.Drift = &DriftResource{}
	world.Resources.Cave = &CaveResource{}
	world.Resources.Scenario = &ScenarioResource{}
	world.Resources.Entry = &EntryResource{}

	// 9. Cursor roster; the FSM spawns cursors, so the world starts with none
	world.Resources.Player = &PlayerResource{status: world.Resources.Status}

	// 10. Target Resource
	world.Resources.Target = &TargetResource{}

	// 11. Initialize atomic string pointers to empty strings
	empty := ""
	ctx.lastCommand.Store(&empty)
	ctx.overlayTitle.Store(&empty)

	// 12. Operator session state; see the session state contract above ResetSessionState
	ctx.recomputeOverlayGeometry()
	ctx.SetMode(core.ModeNormal)
	ctx.lastFPSUpdate = time.Now() // [wall] see IncrementFrameNumber

	// 13. Initial input state; a plain reset keeps it and a purge restores it
	ctx.MouseFreeMode.Store(ctx.StartMouseFree)
	ctx.AutoFire.Store(ctx.StartAutoFire)

	return ctx
}

// === Screen ===

// updateGameArea calculates the game area dimensions
func (ctx *GameContext) updateGameArea() (gameWidth, gameHeight int) {
	ctx.GameXOffset = parameter.LeftMargin
	ctx.GameYOffset = parameter.TopMargin
	return Viewport(ctx.Width, ctx.Height)
}

// Viewport is the game area a terminal of width by height leaves inside its
// margins. It is what the resize and reset paths write the map from, so it is
// bounded here rather than at each of them: a terminal the grid cannot hold is
// presented at the largest map there is, never at bounds no cell exists for.
func Viewport(width, height int) (int, int) {
	return position.Clamp(max(width-parameter.LeftMargin, 1), max(height-parameter.BottomMargin-parameter.TopMargin, 1))
}

// ScreenSize inverts updateGameArea: terminal dimensions recovered from the viewport
// the world already carries, for world-scoped consumers holding no GameContext — the
// journal anchor. Exact for every size the resize path admits, which rejects the
// degenerate ones updateGameArea would clamp to 1.
func ScreenSize(cfg *ConfigResource) (width, height int) {
	return cfg.ViewportWidth + parameter.LeftMargin,
		cfg.ViewportHeight + parameter.TopMargin + parameter.BottomMargin
}

// ViewportFits reports whether terminal dimensions leave a game area of at least one
// cell, which is exactly the range over which ScreenSize inverts updateGameArea
func ViewportFits(width, height int) bool {
	return width > parameter.LeftMargin && height > parameter.TopMargin+parameter.BottomMargin
}

// SpectateDomain is SpectatePlayer by its parameter.SpectateDomains word.
func (ctx *GameContext) SpectateDomain() string {
	if ctx.SpectatePlayer.Load() {
		return parameter.SpectateDomainPlayer
	}
	return parameter.SpectateDomainShared
}

// mapSizeLocal reports whether this instance may derive map bounds from its own terminal.
// Crop rewrites shared simulation state, so it is admissible only while nobody else shares the world.
// When more than one player is present, crop is disabled and map size is locked.
func (ctx *GameContext) mapSizeLocal() bool { return ctx.World.MapSizeLocal() }

// PublishMapLock republishes context.map_locked from current state. The flag is
// a derivation of CropOnResize and mapSizeLocal (D-14), so every writer of
// either republishes it or the last resize's verdict outlives its inputs.
func (ctx *GameContext) PublishMapLock() {
	ctx.statMapLocked.Store(ctx.World.Resources.Config.CropOnResize && !ctx.mapSizeLocal())
}

// HandleResizeLocked applies terminal dimensions already written to the context and
// reflows viewport, map, grid, camera and cursor. Caller MUST hold updateMutex;
// MetaSystem's EventScreenResize handler is the only entry point.
func (ctx *GameContext) HandleResizeLocked() {
	// New Height and Width already set in context by main
	viewportWidth, viewportHeight := ctx.updateGameArea()
	ctx.recomputeOverlayGeometry()

	config := ctx.World.Resources.Config
	config.ViewportWidth = viewportWidth
	config.ViewportHeight = viewportHeight

	cropped := config.CropOnResize && ctx.mapSizeLocal()
	ctx.PublishMapLock()
	oldW, oldH := config.MapWidth, config.MapHeight
	if cropped {
		config.MapWidth, config.MapHeight = config.FloorMapSize(viewportWidth, viewportHeight)
		// What stands still keeps its place on the new map; the rest past it goes
		stand := func(x, y int) (int, int) { return config.Standing(x, y, oldW, oldH) }
		for _, s := range ctx.World.Systems() {
			if r, ok := s.(Reflower); ok {
				r.Reflow(stand)
			}
		}
		ctx.World.killOutOfBounds(config.MapWidth, config.MapHeight)
		// Reset camera
		config.CameraX = 0
		config.CameraY = 0
	} else {
		if config.CropOnResize {
			ctx.Log.Info("app", "msg", "map size locked",
				"map_w", config.MapWidth, "map_h", config.MapHeight,
				"viewport_w", viewportWidth, "viewport_h", viewportHeight)
		}
		// Map persists, clamp camera to valid range
		ctx.clampCamera(config)
	}

	// Grid tracks map dimensions (grow-only, no reallocation on shrink)
	ctx.World.Positions.Resize(config.MapWidth, config.MapHeight)

	if !cropped {
		// The map did not move, so no cursor needs reconciling. A same-cell move
		// would be a shared event from one terminal: EventCursorMoved dirties the
		// flow-field throttle, whose phase is shared state. The camera re-anchors.
		ctx.World.FollowLocalCursor()
		return
	}

	// Clamp every cursor into the new map bounds, a fixed one standing as what it
	// stands on does, and free it if the reflow blocked it; CursorSystem applies the
	// move, which is what re-anchors the camera
	ctx.World.Components.Cursor.Each(func(e core.Entity, _ *component.CursorComponent) bool {
		pos, ok := ctx.World.Positions.GetPosition(e)
		if !ok {
			return true
		}
		if config.CursorsFixed {
			pos.X, pos.Y = config.Standing(pos.X, pos.Y, oldW, oldH)
		}
		x, y, _ := ctx.World.ResolveFreeCell(
			max(0, min(pos.X, config.MapWidth-1)),
			max(0, min(pos.Y, config.MapHeight-1)),
			component.WallBlockCursor)
		ctx.PushEvent(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{Entity: e, X: x, Y: y})
		return true
	})
}

// === Overlay ===

// OverlayGeometry returns the overlay window placement for the current terminal size,
// the console's band while the console is the overlay shown
func (ctx *GameContext) OverlayGeometry() OverlayGeometry {
	g := ctx.overlayGeom.Load()
	if ctx.IsConsoleShown() {
		g = ctx.consoleGeom.Load()
	}
	if g != nil {
		return *g
	}
	return OverlayGeometry{}
}

// IsConsoleShown reports the console as the overlay open, under the command line too
func (ctx *GameContext) IsConsoleShown() bool {
	c := ctx.overlayContent.Load()
	return c != nil && c.Layout == core.OverlayLayoutConsole
}

// SetPresentationSize places overlays on a surface other than the simulated
// terminal: a replay simulates the recorded screen and draws on the viewer's.
func (ctx *GameContext) SetPresentationSize(width, height int) {
	ctx.presentW, ctx.presentH = width, height
	ctx.recomputeOverlayGeometry()
}

// SetKeyboardRows takes the rows a touch host's keyboard and its strip hide, which
// the console stays above
func (ctx *GameContext) SetKeyboardRows(rows int) {
	if rows != ctx.keyboardRows {
		ctx.keyboardRows = rows
		ctx.recomputeOverlayGeometry()
	}
}

// recomputeOverlayGeometry republishes window placement and screen telemetry
func (ctx *GameContext) recomputeOverlayGeometry() {
	w, h := ctx.Width, ctx.Height
	if ctx.presentW > 0 {
		w, h = ctx.presentW, ctx.presentH
	}
	g, c := ComputeOverlayGeometry(w, h), ComputeConsoleGeometry(w, h, ctx.keyboardRows)
	ctx.overlayGeom.Store(&g)
	ctx.consoleGeom.Store(&c)
	ctx.statScreenW.Store(int64(ctx.Width))
	ctx.statScreenH.Store(int64(ctx.Height))
}

// GetOverlayContentH returns the laid-out overlay content height in rows
func (ctx *GameContext) GetOverlayContentH() int {
	return int(ctx.overlayContentH.Load())
}

// SetOverlayContentH publishes the laid-out content height; renderer-owned
func (ctx *GameContext) SetOverlayContentH(h int) {
	ctx.overlayContentH.Store(int32(h))
}

// OverlayCardRef locates one laid-out overlay card in content coordinates,
// published by the renderer so input can resolve selection without geometry
type OverlayCardRef struct {
	Key        string
	X, Y, W, H int
}

// IsOverlaySelectable reports whether the active overlay supports card selection
func (ctx *GameContext) IsOverlaySelectable() bool {
	return ctx.overlaySelectable.Load()
}

// GetOverlaySelection returns the selected card key, empty when none
func (ctx *GameContext) GetOverlaySelection() string {
	if p := ctx.overlaySelKey.Load(); p != nil {
		return *p
	}
	return ""
}

// SetOverlaySelection selects a card by key
func (ctx *GameContext) SetOverlaySelection(key string) {
	ctx.overlaySelKey.Store(&key)
}

// OverlayCards returns the published card index; the slice is immutable
func (ctx *GameContext) OverlayCards() []OverlayCardRef {
	if p := ctx.overlayCards.Load(); p != nil {
		return *p
	}
	return nil
}

// SetOverlayCards publishes a fresh card index; renderer-owned
func (ctx *GameContext) SetOverlayCards(refs []OverlayCardRef) {
	ctx.overlayCards.Store(&refs)
}

// OverlayPins returns the pinned group keys in pin order; the slice is immutable
func (ctx *GameContext) OverlayPins() []string {
	if p := ctx.overlayPins.Load(); p != nil {
		return *p
	}
	return nil
}

// OverlayPinsRef returns the pin snapshot pointer, for consumers that rebind on change
func (ctx *GameContext) OverlayPinsRef() *[]string {
	return ctx.overlayPins.Load()
}

// ToggleOverlayPin adds or removes a group key, preserving pin order; a new pin
// turns the HUD on. Copy-on-write: readers keep the snapshot they loaded.
func (ctx *GameContext) ToggleOverlayPin(key string) {
	cur := ctx.OverlayPins()
	next := make([]string, 0, len(cur)+1)
	found := false
	for _, k := range cur {
		if k == key {
			found = true
			continue
		}
		next = append(next, k)
	}
	if !found {
		next = append(next, key)
		ctx.OverlayHUD.Store(true)
	}
	ctx.overlayPins.Store(&next)
}

// ClearOverlayPins removes every pin
func (ctx *GameContext) ClearOverlayPins() {
	var empty []string
	ctx.overlayPins.Store(&empty)
}

// OverlayFilter returns the telemetry card query, empty when unfiltered
func (ctx *GameContext) OverlayFilter() string {
	if p := ctx.overlayFilter.Load(); p != nil {
		return *p
	}
	return ""
}

func (ctx *GameContext) SetOverlayFilter(query string) {
	ctx.overlayFilter.Store(&query)
}

// IsOverlayFilterEditing reports whether text input edits the card query
func (ctx *GameContext) IsOverlayFilterEditing() bool {
	return ctx.overlayFilterEditing.Load()
}

func (ctx *GameContext) SetOverlayFilterEditing(editing bool) {
	ctx.overlayFilterEditing.Store(editing)
}

// Session state is operator-owned — mouse free mode, auto-fire, simulation rate,
// overlay HUD and pins, standing breakpoints, the mode with its lines and overlay —
// and survives EventGameResetRequest; anything else is world state. Logging is
// process configuration and is excluded; pending step requests name what a reset
// destroys and are canceled.

// ResetSessionState returns the operator's state to its startup values: the HUD,
// pins, overlay content and standing breakpoints cleared, free mouse, auto-fire and
// the rate as the run began. Called only on the purge path, never by a plain reset.
func (ctx *GameContext) ResetSessionState() {
	ctx.OverlayHUD.Store(false)
	ctx.ClearOverlayPins()
	ctx.SetOverlayContent(nil)
	ctx.TimeCtl.ClearBreaks(nil)
	ctx.MouseFreeMode.Store(ctx.StartMouseFree)
	ctx.AutoFire.Store(ctx.StartAutoFire)
	// A live session's rate is its host's, so a purge there leaves it as well.
	if !ctx.World.Session().Live {
		ctx.TimeCtl.SetScale(ctx.StartScale)
	}
}

// SetTickInterval fixes the run's tick before its scheduler is built, the boot's
// game clock with it.
func (ctx *GameContext) SetTickInterval(d time.Duration) {
	ctx.World.tick = d
	ctx.World.Resources.Time.Update(SimEpoch, ctx.TimeCtl.RealTime(), d)
}

// FrameInterval is how often the run is drawn: a third of its tick, so each tick is
// drawn three times, and no faster than parameter.FrameMinInterval.
func (ctx *GameContext) FrameInterval() time.Duration {
	return max(ctx.World.tick/3, parameter.FrameMinInterval)
}

// === Viewport and Bounds ===

// clampCamera constrains camera position to valid range
// When Viewport >= Map on an axis, camera is 0 and ConfigResource.MapOffset
// centers that axis in the renderer and inverse input transform.
func (ctx *GameContext) clampCamera(config *ConfigResource) {
	maxCameraX := config.MapWidth - config.ViewportWidth
	maxCameraY := config.MapHeight - config.ViewportHeight

	if maxCameraX <= 0 {
		config.CameraX = 0
	} else {
		config.CameraX = max(0, min(config.CameraX, maxCameraX))
	}

	if maxCameraY <= 0 {
		config.CameraY = 0
	} else {
		config.CameraY = max(0, min(config.CameraY, maxCameraY))
	}
}

// === Frame Number Accessories ===

// GetFrameNumber returns the live render frame index
func (ctx *GameContext) GetFrameNumber() int64 {
	return ctx.FrameNumber.Load()
}

// IncrementFrameNumber advances the frame authority (called by Render Loop).
// The count is a metric rather than a log stamp: nothing logs from the render
// goroutine, and a headless run never calls this at all.
func (ctx *GameContext) IncrementFrameNumber() int64 {
	// [wall] Frames per wall second: a replay's manual clock stands still through a
	// pause or a step, which read as over a hundred frames once play resumed.
	ctx.frameCountFPS++
	now := time.Now()
	if now.Sub(ctx.lastFPSUpdate) >= time.Second {
		ctx.statFPS.Store(ctx.frameCountFPS)
		ctx.frameCountFPS = 0
		ctx.lastFPSUpdate = now
	}

	n := ctx.FrameNumber.Add(1)
	ctx.statFrame.Store(n)
	return n
}

// === EVENT QUEUE METHODS ===

// PushEvent adds an event to the queue carrying the ambient producer tag,
// so a call site inside a WithOrigin scope needs no change
func (ctx *GameContext) PushEvent(eventType event.EventType, payload any) {
	ctx.World.PushEvent(eventType, payload)
}

// PushLocal stamps the player domain, for producers whose effect is this
// instance's alone: operator commands and per-instance input (D-10)
func (ctx *GameContext) PushLocal(eventType event.EventType, payload any) {
	ctx.World.PushLocal(eventType, payload)
}

// PushCrossing emits a D-3 crossing from a producer outside the world lock; see
// World.PushCrossing
func (ctx *GameContext) PushCrossing(eventType event.EventType, payload any) {
	ctx.World.PushCrossing(eventType, payload)
}

// PushCursorMove requests a cursor placement from a producer outside the world
// lock, advancing the D-18 prediction with it; see World.PushCursorMove
func (ctx *GameContext) PushCursorMove(e core.Entity, x, y int) {
	ctx.World.PushCursorMove(e, x, y)
}

// PushEventFull emits with explicit origin and domain tags, for replay and
// transport, which restore both from a record rather than from the ambient tags
func (ctx *GameContext) PushEventFull(eventType event.EventType, payload any, origin event.Origin, domain core.Domain) {
	ctx.World.PushEventFull(eventType, payload, origin, domain)
}

// PushEventDomain emits with an explicit domain tag, for producers that run
// outside the world lock and therefore outside any WithDomain scope
func (ctx *GameContext) PushEventDomain(eventType event.EventType, payload any, domain core.Domain) {
	ctx.World.PushEventDomain(eventType, payload, domain)
}

// PushEventOrigin emits with an explicit producer tag, for producers that run
// outside the world lock and therefore outside any WithOrigin scope
func (ctx *GameContext) PushEventOrigin(eventType event.EventType, payload any, origin event.Origin) {
	ctx.World.PushEventOrigin(eventType, payload, origin)
}

// PushLocalOrigin stamps both an explicit producer and the player domain.
func (ctx *GameContext) PushLocalOrigin(eventType event.EventType, payload any, origin event.Origin) {
	ctx.World.PushLocalOrigin(eventType, payload, origin)
}

// WithOrigin scopes the ambient producer tag; caller MUST hold updateMutex.
// CI guard: rg 'WithOrigin' internal/ must show only locked call sites.
func (ctx *GameContext) WithOrigin(o event.Origin, fn func()) { ctx.World.WithOrigin(o, fn) }

// === MODE ACCESSORS ===

// GetMode returns the current game mode: the operator's, else the play mode
func (ctx *GameContext) GetMode() core.GameMode {
	if m := core.GameMode(ctx.operatorMode.Load()); m.Operator() {
		return m
	}
	return ctx.World.Resources.Game.State.GetMode()
}

// SetMode applies the mode and publishes context.mode; the applier path, no event.
// An operator mode opens over the play mode, and a play mode closes it.
func (ctx *GameContext) SetMode(m core.GameMode) {
	if m.Operator() {
		ctx.operatorMode.Store(int32(m))
		ctx.publishMode()
		return
	}
	ctx.operatorMode.Store(int32(core.ModeNormal))
	ctx.SetPlayMode(m)
}

// SetPlayMode applies a play mode under whatever the operator has open, as a
// replayed one lands under a viewer's own command line.
func (ctx *GameContext) SetPlayMode(m core.GameMode) {
	ctx.World.Resources.Game.State.SetMode(m)
	ctx.publishMode()
}

func (ctx *GameContext) publishMode() {
	if m := ctx.GetMode(); int(m) < len(core.ModeNames) {
		ctx.statMode.StoreIfChanged(core.ModeNames[m])
	}
}

// BindLog makes l the handle this context's world writes through, for a runtime
// whose log is not the one its clock implies. Call before anything logs.
func (ctx *GameContext) BindLog(l *vlog.Log) {
	ctx.Log = l
	ctx.World.Resources.Status.SetLog(l)
}

// RequestMode applies a mode change and announces a changed play mode, so the run's
// mode is a function of the event stream; the operator's stays out of it. Decision
// sites call this; MetaSystem's handler applies the play mode, so the emit is not
// folded into SetMode. Caller MUST hold updateMutex: UpdateBoundsRadius reads
// component stores.
func (ctx *GameContext) RequestMode(m core.GameMode) {
	played := ctx.World.Resources.Game.State.GetMode()
	ctx.SetMode(m)
	if ctx.Viewer.Load() || m.Operator() || m == played {
		return // a replay viewer borrows the play mode; the recording authors the world
	}
	ctx.World.UpdateBoundsRadius()
	ctx.PushLocal(event.EventModeChanged, &event.ModeChangedPayload{Mode: m})
}

// AskMode leaves a play mode for the router to enter, which it does before its next
// intent or on its input tick: the router alone moves a live run's mode (TakeModeAsk)
func (ctx *GameContext) AskMode(m core.GameMode) { ctx.modeAsk.Store(int32(m) + 1) }

// TakeModeAsk returns the play mode asked for since the last take, if any
func (ctx *GameContext) TakeModeAsk() (core.GameMode, bool) {
	v := ctx.modeAsk.Swap(0)
	return core.GameMode(v - 1), v != 0
}

// IsInsertMode returns true if in insert mode
func (ctx *GameContext) IsInsertMode() bool {
	return ctx.GetMode() == core.ModeInsert
}

// IsSearchMode returns true if in search mode
func (ctx *GameContext) IsSearchMode() bool {
	return ctx.GetMode() == core.ModeSearch
}

// IsCommandMode returns true if in command mode
func (ctx *GameContext) IsCommandMode() bool {
	return ctx.GetMode() == core.ModeCommand
}

// IsOverlayMode returns true if in overlay mode
func (ctx *GameContext) IsOverlayMode() bool {
	return ctx.GetMode() == core.ModeOverlay
}

// IsNormalMode returns true if in normal mode
func (ctx *GameContext) IsNormalMode() bool {
	return ctx.GetMode() == core.ModeNormal
}

// IsVisualMode returns true if in visual mode
func (ctx *GameContext) IsVisualMode() bool {
	return ctx.GetMode() == core.ModeVisual
}

// === STATUS BAR ACCESSORS ===

// Line is the line typed on the status bar, search's or the command's, which are
// never open together, and its cursor, a rune offset; one value, so a reader never
// sees the text of one write with the cursor of another
type Line struct {
	Text   string
	Cursor int
}

func (ctx *GameContext) GetLine() Line {
	if p := ctx.line.Load(); p != nil {
		return *p
	}
	return Line{}
}

func (ctx *GameContext) SetLine(l Line) {
	ctx.line.Store(&l)
}

// statusLine is one posted message: what it says, how it ranks, and when it was
// posted, in wall-clock Unix nano. One value, so a reader never sees half of a write.
type statusLine struct {
	text  string
	kind  parameter.StatusKind
	since int64
}

// ConsoleLine is a message as the console lists it: its text and kind, the wall time
// it was last posted at (Unix nano), and how many times in a row it was posted
type ConsoleLine struct {
	Text  string
	Kind  parameter.StatusKind
	At    int64
	Count int
}

// consoleLog keeps the last parameter.ConsoleHistory messages posted, from any
// goroutine; seq counts its changes, so a reader copies them again only then
type consoleLog struct {
	mu    sync.Mutex
	lines [parameter.ConsoleHistory]ConsoleLine
	head  int // the next slot written
	n     int
	seq   atomic.Uint64
}

// add appends a line, or counts it again when it repeats the newest
func (l *consoleLog) add(text string, kind parameter.StatusKind, at int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.put(ConsoleLine{Text: text, Kind: kind, At: at, Count: 1})
}

// put appends line, or folds it into the newest when it repeats it; l.mu is held
func (l *consoleLog) put(line ConsoleLine) {
	defer l.seq.Add(1)
	if l.n > 0 {
		if last := &l.lines[(l.head+len(l.lines)-1)%len(l.lines)]; last.Text == line.Text && last.Kind == line.Kind {
			last.At, last.Count = line.At, last.Count+line.Count
			return
		}
	}
	l.lines[l.head] = line
	l.head = (l.head + 1) % len(l.lines)
	l.n = min(l.n+1, len(l.lines))
}

// appendTo appends the lines to dst, oldest first; l.mu is held
func (l *consoleLog) appendTo(dst []ConsoleLine) []ConsoleLine {
	for i := range l.n {
		dst = append(dst, l.lines[(l.head-l.n+i+len(l.lines))%len(l.lines)])
	}
	return dst
}

// ConsoleLines appends the console's lines to dst, oldest first, and returns the
// change count they are as of
func (ctx *GameContext) ConsoleLines(dst []ConsoleLine) ([]ConsoleLine, uint64) {
	l := &ctx.console
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.appendTo(dst), l.seq.Load()
}

// ConsoleSeq is the console's change count, which moves with every message posted
func (ctx *GameContext) ConsoleSeq() uint64 { return ctx.console.seq.Load() }

// ClearConsole drops every line the console lists
func (ctx *GameContext) ClearConsole() {
	l := &ctx.console
	l.mu.Lock()
	defer l.mu.Unlock()
	l.head, l.n = 0, 0
	l.seq.Add(1)
}

// AdoptConsole puts the lines of the run this one replaces before the ones this
// run has posted since it started, so the console reads on across the change
func (ctx *GameContext) AdoptConsole(lines []ConsoleLine) {
	l := &ctx.console
	l.mu.Lock()
	defer l.mu.Unlock()
	own := l.appendTo(nil)
	l.head, l.n = 0, 0
	for _, line := range lines {
		l.put(line)
	}
	for _, line := range own {
		l.put(line)
	}
}

// SetStatusMessage posts msg, unless the message shown outranks it and has been up
// for less than its kind's Min (parameter.StatusKinds), or holds it where its kind is
// Held. The console lists it either way.
func (ctx *GameContext) SetStatusMessage(msg string, kind parameter.StatusKind) {
	now := ctx.TimeCtl.RealTime().UnixNano()
	ctx.console.add(msg, kind, now)
	if parameter.StatusKinds[kind].Held {
		ctx.statusGoal.Store(&msg)
		return
	}
	next := &statusLine{text: msg, kind: kind, since: now}
	for {
		cur := ctx.statusMessage.Load()
		if cur != nil && cur.kind > kind && now < cur.since+parameter.StatusKinds[cur.kind].Min.Nanoseconds() {
			return
		}
		if ctx.statusMessage.CompareAndSwap(cur, next) {
			return
		}
	}
}

// GetStatusMessage returns the message last posted, whether or not it is still shown
func (ctx *GameContext) GetStatusMessage() string {
	if l := ctx.statusMessage.Load(); l != nil {
		return l.text
	}
	return ""
}

// ShownStatus is the message the bar draws at now (Unix nano), its kind and how long
// it has been up: the one last posted, until its kind's Shown has passed.
func (ctx *GameContext) ShownStatus(now int64) (string, parameter.StatusKind, time.Duration) {
	if l := ctx.statusMessage.Load(); l != nil && now < l.since+parameter.StatusKinds[l.kind].Shown.Nanoseconds() {
		return l.text, l.kind, time.Duration(now - l.since)
	}
	return "", parameter.StatusNotice, 0
}

// StatusGoal is the held line, which the bar shows under any message and the start
// prompt: what the scenario waits on the player for
func (ctx *GameContext) StatusGoal() string {
	if p := ctx.statusGoal.Load(); p != nil {
		return *p
	}
	return ""
}

// ClearStatusMessage removes the message and the held line, as a new game does. An
// announcement still shown stays: it is the server's word, not the game's.
func (ctx *GameContext) ClearStatusMessage() {
	now := ctx.TimeCtl.RealTime().UnixNano()
	for {
		cur := ctx.statusMessage.Load()
		announced := cur != nil && cur.kind == parameter.StatusAnnounce &&
			now < cur.since+parameter.StatusKinds[cur.kind].Shown.Nanoseconds()
		if cur == nil || announced || ctx.statusMessage.CompareAndSwap(cur, nil) {
			break
		}
	}
	ctx.statusGoal.Store(nil)
}

func (ctx *GameContext) GetLastCommand() string {
	if p := ctx.lastCommand.Load(); p != nil {
		return *p
	}
	return ""
}

func (ctx *GameContext) SetLastCommand(cmd string) {
	ctx.lastCommand.Store(&cmd)
}

// === OVERLAY ACCESSORS ===

func (ctx *GameContext) IsOverlayActive() bool {
	return ctx.overlayActive.Load()
}

func (ctx *GameContext) GetOverlayTitle() string {
	if p := ctx.overlayTitle.Load(); p != nil {
		return *p
	}
	return ""
}

func (ctx *GameContext) GetOverlayScroll() int {
	return int(ctx.overlayScroll.Load())
}

func (ctx *GameContext) SetOverlayScroll(scroll int) {
	ctx.overlayScroll.Store(int32(scroll))
}

func (ctx *GameContext) GetOverlayContent() *core.OverlayContent {
	return ctx.overlayContent.Load()
}

func (ctx *GameContext) SetOverlayState(active bool, title string, scroll int) {
	ctx.overlayContent.Store(nil)
	ctx.overlayActive.Store(active)
	ctx.overlayTitle.Store(&title)
	ctx.overlayScroll.Store(int32(scroll))
}

func (ctx *GameContext) SetOverlayContent(content *core.OverlayContent) {
	ctx.overlayContent.Store(content)
	if content != nil {
		ctx.overlayTitle.Store(&content.Title)
		ctx.overlayActive.Store(true)
	} else {
		ctx.overlayActive.Store(false)
		empty := ""
		ctx.overlayTitle.Store(&empty)
		// The filter belongs to one viewing; the next open starts unfiltered
		ctx.overlayFilter.Store(&empty)
		ctx.overlayFilterEditing.Store(false)
	}
	ctx.overlayScroll.Store(0)
	ctx.overlayContentH.Store(0)
	ctx.overlayCards.Store(nil)
	ctx.syncOverlaySelection(content)
}

// Rebuilds retain the selected key when it still exists.
func (ctx *GameContext) syncOverlaySelection(content *core.OverlayContent) {
	if content != nil && content.Layout == core.OverlayLayoutMenu && content.Menu != nil {
		ctx.overlaySelectable.Store(false)
		prev := ctx.GetOverlaySelection()
		for _, row := range content.Menu.Rows {
			if row.Key == prev && !row.Header {
				return
			}
		}
		key := ""
		if i := slices.IndexFunc(content.Menu.Rows, func(row core.OverlayMenuRow) bool { return !row.Header }); i >= 0 {
			key = content.Menu.Rows[i].Key
		}
		ctx.SetOverlaySelection(key)
		return
	}
	if content == nil || content.Layout != core.OverlayLayoutCards {
		ctx.overlaySelectable.Store(false)
		ctx.SetOverlaySelection("")
		return
	}

	prev := ctx.GetOverlaySelection()
	first, keep := "", false
	for _, item := range content.Items {
		card, ok := item.(core.OverlayCard)
		if !ok {
			continue
		}
		if first == "" {
			first = card.Key
		}
		if card.Key == prev && prev != "" {
			keep = true
			break
		}
	}

	ctx.overlaySelectable.Store(first != "")
	if !keep {
		ctx.SetOverlaySelection(first)
	}
}

// === Pause ===

// SetPaused requests a pause change. A replay viewer's command line holds playback
// itself and leaves the recorded clock alone.
func (ctx *GameContext) SetPaused(paused bool) {
	if ctx.Viewer.Load() {
		return
	}
	ctx.PushLocalOrigin(event.EventGamePauseRequest, &event.GamePausePayload{Paused: paused}, event.OriginDevice)
}

// Hold starts or ends this instance's hold and, when that changed, tells its systems
// what the clock now does; what the player is told is the caller's.
func (ctx *GameContext) Hold(held bool) bool {
	if !ctx.TimeCtl.SetHeld(held) {
		return false
	}
	ctx.PushLocalOrigin(event.EventGamePauseChanged, &event.GamePausePayload{Paused: ctx.TimeCtl.IsPaused()}, event.OriginDevice)
	if r := ctx.World.Resources.Network; !held && r != nil && r.OnHoldEnded != nil {
		r.OnHoldEnded()
	}
	return true
}

// HoldAs is Hold for a hold that waits for what kind does; see TimeControl.HoldAs.
func (ctx *GameContext) HoldAs(kind HoldKind) {
	if ctx.TimeCtl.HoldAs(kind) {
		ctx.PushLocalOrigin(event.EventGamePauseChanged, &event.GamePausePayload{Paused: true}, event.OriginDevice)
	}
}

// PauseForInput pauses a solo run while its player is away or a reset rebuilds it.
// A live session keeps ticking for every participant, so there the request is not
// made: it would only earn the refusal an explicit pause does.
func (ctx *GameContext) PauseForInput() {
	if ctx.World.Session().Pausable() {
		ctx.SetPaused(true)
	}
}

// PauseForMenu is PauseForInput while an overlay is open, unless its player turned
// [play] pause_menu off
func (ctx *GameContext) PauseForMenu() {
	if ctx.PauseMenu.Load() {
		ctx.PauseForInput()
	}
}

// PauseForCommand is PauseForInput while the command line is open, unless its player
// turned [play] pause_command off
func (ctx *GameContext) PauseForCommand() {
	if ctx.PauseCommand.Load() {
		ctx.PauseForInput()
	}
}
