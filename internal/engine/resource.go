package engine

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/genetic/registry"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/pattern"
	"github.com/lixenwraith/vif/internal/prof"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/pkg/linkpace"
	"github.com/lixenwraith/vif/pkg/navigation"
	link "github.com/lixenwraith/vif/pkg/network"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
)

// Resource holds singleton game resources, initialized during GameContext creation, accessed via World.Resources
type Resource struct {
	// World Resource
	Time   *TimeResource
	Config *ConfigResource
	Game   *GameStateResource
	Player *PlayerResource
	Event  *EventQueueResource
	Rand   *RandResource

	// Targeting
	Target *TargetResource

	// Route graphs for multi-path navigation
	RouteGraph *RouteGraphResource

	// Navigation's field toward each cursor, for what one cursor owns
	Pursuit *PursuitResource

	// Bandit adaptation resource for route distribution
	Adaptation *AdaptationResource

	// Genetics
	Genetics *GeneticResource

	// The bodies of this scenario's behavior programs, indexed by program; set
	// before the systems are built, which bind and size by them
	Behaviors []component.BehaviorPrototype

	// The loot kinds and drop tables this scenario declares, set with Behaviors;
	// the zero value declares none, every kill rolling the code's tables
	Loot component.LootSet

	// The maps this scenario declares, set with Behaviors, in sorted-name order
	Maps []component.MapLayout

	// Each machine species' state names by state, as the system that steps it
	// built its graph, for the overlay that labels its instances
	Machines [component.SpeciesMax][]string

	// Transient visual effects
	Transient *TransientResource

	// Tentacle samples the Kraken system built this tick, for its renderer
	KrakenShape *KrakenShapeResource

	// The Devourer's body as its system last built it, for its renderers at that frame
	DevourerShape *component.DevourerShape

	// The drift's layers as this tick left them, for the glyph spawner and renderer
	Drift *DriftResource

	// Scenario is the scenario machine's variables, which a behavior program's
	// guards read
	Scenario *ScenarioResource

	// The cave's scroll as this tick left it, for what rides the cave's frame
	Cave *CaveResource

	// The lines the glyph spawner is feeding onto the map, for the glyph renderer
	Entry *EntryResource

	// Player-domain view effects
	View *ViewResource

	// Per-runtime operator view of navigation internals
	NavigationDebug *NavigationDebugState

	// Telemetry
	Status *status.Registry
	Prof   *prof.Profiler

	// The images this game's visions show, as Picture first read each
	pictures map[string]picture

	// Bridged resources from services
	Files   *FileResource
	Content *ContentResource
	Network *NetworkResource
	audioResources
}

// Footprint is a species' body around its header, the one size every reader of a
// species' takes: a code species' row of component.Footprints, a data species' its
// prototype's, and none for a species this scenario does not declare
func (r *Resource) Footprint(s component.SpeciesType) vmath.Footprint {
	if s < component.SpeciesCount {
		return component.Footprints[s]
	}
	if i := int(s - component.SpeciesDataFirst); i < len(r.Behaviors) {
		return r.Behaviors[i].Footprint
	}
	return vmath.Footprint{}
}

// SpeciesDomain is the domain a species' bodies live in: a code species' row of
// component.SpeciesDomains, a data species' Shared
func (r *Resource) SpeciesDomain(s component.SpeciesType) core.Domain {
	if s < component.SpeciesCount {
		return component.SpeciesDomains[s]
	}
	return core.DomainShared
}

// MaterializeStyle is a spawn type's style: a code type's row of
// component.MaterializeStyles, a program's its prototype's, and false for a type
// neither holds
func (r *Resource) MaterializeStyle(t component.SpawnType) (component.MaterializeStyle, bool) {
	switch i := int(t - component.SpawnTypeDataFirst); {
	case t < 0:
		return component.MaterializeStyle{}, false
	case t < component.SpawnTypeCount:
		return component.MaterializeStyles[t], true
	case i < len(r.Behaviors):
		return r.Behaviors[i].Materialize, true
	}
	return component.MaterializeStyle{}, false
}

// === World Resources ===

// --- Time Resource ---

// TimeResource is time data snapshot for systems and is updated by Scheduler at the start of a tick
// Simulation code must not read wall time. CI guard:
// rg 'time\.Now\(\)|time\.Since' internal/system internal/mode must return zero hits.
type TimeResource struct {
	// GameTime is the current time in the game world (affected by pause)
	GameTime time.Time

	// RealTime is the clock's unpaused, unscaled instant. Wall time under
	// PausableClock, virtual under ManualClock — never read time.Now() instead.
	RealTime time.Time

	// DeltaTime is the duration since the last update
	DeltaTime time.Duration

	// PaceTime is the pacing clock's instant the tick ran at, zero before one has:
	// how far a frame stands past its tick, for drawing motion between ticks
	PaceTime time.Time
}

// Update overwrites all three fields
// Caller MUST hold updateMutex
func (tr *TimeResource) Update(gameTime, realTime time.Time, deltaTime time.Duration) {
	tr.GameTime = gameTime
	tr.RealTime = realTime
	tr.DeltaTime = deltaTime
}

// GameElapsed is game time since SimEpoch, a function of the tick alone. A shared
// reader takes a phase from it rather than from the instant, which carries the epoch.
func (tr *TimeResource) GameElapsed() time.Duration { return tr.GameTime.Sub(SimEpoch) }

// DeltaTimeNano returns the tick delta in nanoseconds
func (tr *TimeResource) DeltaTimeNano() int64 { return int64(tr.DeltaTime) }

// --- Drift Resource ---

// DriftResource is each drift layer as the environment left it this tick: its
// part-cell, its velocity and the cells it stepped per axis. The environment writes,
// the glyph spawner and renderers read; it is derived state and never copied with a
// world.
type DriftResource struct {
	Phase [len(parameter.DriftLayerFactor)][2]int64 // velocity times nanoseconds
	Rate  [len(parameter.DriftLayerFactor)][2]int64 // microcells a second
	Step  [len(parameter.DriftLayerFactor)][2]int   // whole cells this tick
}

// Carry is how far a layer moves in since past the tick, in whole cells per axis:
// as far as the next tick would step it, at the rate it has
func (r *DriftResource) Carry(level int, since time.Duration) (dx, dy int) {
	p, v := r.Phase[level], r.Rate[level]
	return int((p[0] + v[0]*int64(since)) / vmath.CellSpan), int((p[1] + v[1]*int64(since)) / vmath.CellSpan)
}

// --- Cave Resource ---

// CaveResource is the cave's scroll as the wall system left it this tick: the
// columns its rock and shared walls stepped left, its part-column and its rate, and
// how its rock draws. The wall system writes, the particle system reads to carry
// what rides the cave's frame and renderers to draw the scroll between ticks; it is
// derived state and never copied with a world.
type CaveResource struct {
	Steps int
	Phase int64    // rate times nanoseconds toward the next column
	Rate  int64    // microcolumns a second, 0 while no cave scrolls
	Look  RockLook // how the rock field draws, laid with it from the cave's record
}

// Carry is how many columns the scroll moves in since past the tick, at the rate it has
func (r *CaveResource) Carry(since time.Duration) int {
	return int((r.Phase + r.Rate*int64(since)) / vmath.CellSpan)
}

// --- Scenario Resource ---

// ScenarioResource is the scenario machine's variables as its scheduler reads them
// out, so a system reads what its scenario decided without reaching the machine. It
// is a view, never copied with a world: the machine's own capture carries the values.
type ScenarioResource struct {
	read func(name string) int64
}

// Bind sets where the variables are read from, a run's scheduler's machine
func (r *ScenarioResource) Bind(read func(name string) int64) { r.read = read }

// Var is a variable's value, 0 for one never set or in a world no machine runs
func (r *ScenarioResource) Var(name string) int64 {
	if r == nil || r.read == nil {
		return 0
	}
	return r.read(name)
}

// --- Entry Resource ---

// EntryResource is the text the glyph spawner is feeding onto the map across an
// upwind edge, as it left it this tick. The spawner writes, renderers read; it is
// derived state and never copied with a world.
type EntryResource struct {
	Lines []EntryLine
}

// EntryLine is a line still entering: its runes yet to place in entry order, the
// next at X, Y as its layer stood before this tick's step and each after it a cell
// on along Dir, +1 or -1 on X
type EntryLine struct {
	X       int                  `json:"x"`
	Y       int                  `json:"y"`
	Dir     int                  `json:"dir"`
	Text    string               `json:"text"`
	Type    component.GlyphType  `json:"type"`
	Level   component.GlyphLevel `json:"level"`
	Scenery bool                 `json:"scenery,omitempty"`
}

// --- Config Resource ---

// ConsolePalette is a text console's sixteen colors in ANSI order and how many of them a
// background can take. The zero value stands for the VGA palette the Linux console boots with.
type ConsolePalette struct {
	Colors   [16]color.RGB
	BgColors int
}

// ConfigResource holds static or semi-static configuration data
type ConfigResource struct {
	// Map Dimensions (simulation bounds)
	// Defines playable area within the fixed spatial grid
	MapWidth  int `toml:"map_width"`
	MapHeight int `toml:"map_height"`

	// Viewport Dimensions (render window)
	// Terminal-derived visible area; may differ from Map
	ViewportWidth  int `toml:"viewport_width"`
	ViewportHeight int `toml:"viewport_height"`

	// Camera Position (top-left corner of viewport in map coordinates)
	// When Map > Viewport: scrollable, clamped to [0, Map - Viewport]
	// When Map <= Viewport: fixed at 0, map centered by renderer
	CameraX int `toml:"camera_x"`
	CameraY int `toml:"camera_y"`

	// CropOnResize controls terminal resize behavior
	// true: Map resizes to match Viewport, OOB entities destroyed
	// false: Map persists, Viewport/Camera updated, entities preserved
	CropOnResize bool `toml:"crop_on_resize"`

	// MapMinWidth and MapMinHeight are the scenario's floor under every map size this
	// instance writes: a terminal below it crops the view, never the map
	MapMinWidth  int `toml:"-"`
	MapMinHeight int `toml:"-"`

	// CursorsOffMap is the scenario's [map] cursors = false: a rostered cursor is its
	// slot, owner and control alone, with no cell or anything a cell carries.
	// CursorsFixed is its cursors = "fixed": no input moves a cursor, and none is drawn.
	CursorsOffMap bool `toml:"-"`
	CursorsFixed  bool `toml:"-"`

	// CursorStepX and CursorStepY are the scenario's [map] step: a cursor walks
	// blocks of that many columns and rows, a cell at a time, and nothing else moves
	// it (World.PushCursorWalk); zero for a cursor free to go anywhere
	CursorStepX, CursorStepY int `toml:"-"`

	// ContentBlocks is the scenario's [content] blocks: the spawner lays a corpus
	// block's lines together where a slot holds them, else a line at a time
	ContentBlocks bool `toml:"-"`

	// NavRefreshTicks is the scenario's [navigation] field_refresh_ticks, how often a
	// navigator or drop out of sight reads its field, and NavRebuildTicks its
	// route_rebuild_ticks, how often a stale route graph may rebuild; zero is unset
	NavRefreshTicks, NavRebuildTicks int `toml:"-"`

	// ColorMode for rendering pipeline (256-color vs TrueColor)
	// Set after terminal initialization
	ColorMode terminal.ColorMode `toml:"color_mode"`

	// CellAspect is the cell's width over its height the geometry runs at: session
	// identity a joiner adopts with the map bounds, the terminal's reference by default
	CellAspect vmath.Aspect `toml:"cell_aspect"`

	// ConsolePalette is the text console a 256-color frame is drawn on; set with ColorMode
	ConsolePalette ConsolePalette `toml:"-"`

	// TextConsole is a 256-color frame shown on a text console; false is an emulator in 256
	// colors, whose theme draws entries 0-15 but xterm's cube as it is
	TextConsole bool `toml:"-"`
}

// Stepped reports a map whose cursors walk its step's blocks alone
func (c *ConfigResource) Stepped() bool { return c.CursorStepX > 0 && c.CursorStepY > 0 }

// FloorMapSize raises a map size to the scenario's floor and bounds it to the grid,
// the one rule every writer of the map's size applies. The cell cap trims height,
// so a wide map keeps the floor's height and gives up width instead; the floor
// itself always fits, which the scenario loader checks.
func (c *ConfigResource) FloorMapSize(width, height int) (int, int) {
	width, height = position.Clamp(max(width, c.MapMinWidth), max(height, c.MapMinHeight))
	if height < c.MapMinHeight {
		height = c.MapMinHeight
		width = parameter.MaxMapCells / height
	}
	return width, height
}

// Standing is where a cell that stood still on a map of oldW by oldH stands on this
// one: as far from the edge whose third of the map it lay in, or from the middle
func (c *ConfigResource) Standing(x, y, oldW, oldH int) (int, int) {
	stand := func(v, old, size int) int {
		switch {
		case v >= old-old/3:
			v += size - old
		case v >= old/3:
			v += size/2 - old/2
		}
		return max(0, min(v, size-1))
	}
	return stand(x, oldW, c.MapWidth), stand(y, oldH, c.MapHeight)
}

// MapOffset returns the map's top-left corner in viewport coordinates: zero when
// the camera crops a map at least as large as the viewport, and the centering
// offset when the map is smaller. One definition, because the render and pointer
// transforms are inverses: where the renderer draws a cell is where a click lands.
func (c *ConfigResource) MapOffset() (int, int) {
	offsetX, offsetY := 0, 0
	if c.MapWidth < c.ViewportWidth {
		offsetX = (c.ViewportWidth - c.MapWidth) / 2
	}
	if c.MapHeight < c.ViewportHeight {
		offsetY = (c.ViewportHeight - c.MapHeight) / 2
	}
	return offsetX, offsetY
}

// ViewportToMap converts a viewport coordinate to the map cell drawn there,
// inverting MapOffset and the camera. ok is false when the coordinate names no
// map cell, which on a centered map is every cell of the surrounding margin.
func (c *ConfigResource) ViewportToMap(vx, vy int) (mapX, mapY int, ok bool) {
	if vx < 0 || vx >= c.ViewportWidth || vy < 0 || vy >= c.ViewportHeight {
		return 0, 0, false
	}
	offsetX, offsetY := c.MapOffset()
	mapX = vx - offsetX + c.CameraX
	mapY = vy - offsetY + c.CameraY
	if mapX < 0 || mapX >= c.MapWidth || mapY < 0 || mapY >= c.MapHeight {
		return 0, 0, false
	}
	return mapX, mapY, true
}

// MapToViewport is ViewportToMap's inverse: the viewport coordinate a map cell is
// drawn at, and whether the viewport shows that cell.
func (c *ConfigResource) MapToViewport(mapX, mapY int) (vx, vy int, ok bool) {
	offsetX, offsetY := c.MapOffset()
	vx, vy = mapX-c.CameraX+offsetX, mapY-c.CameraY+offsetY
	ok = mapX >= 0 && mapX < c.MapWidth && mapY >= 0 && mapY < c.MapHeight &&
		vx >= 0 && vx < c.ViewportWidth && vy >= 0 && vy < c.ViewportHeight
	return vx, vy, ok
}

// VisibleMapRect is the inclusive range of map cells the viewport shows, the cells
// MapToViewport accepts; ok is false when it shows none.
func (c *ConfigResource) VisibleMapRect() (minX, minY, maxX, maxY int, ok bool) {
	offsetX, offsetY := c.MapOffset()
	minX, minY = max(c.CameraX-offsetX, 0), max(c.CameraY-offsetY, 0)
	maxX = min(c.CameraX-offsetX+c.ViewportWidth, c.MapWidth) - 1
	maxY = min(c.CameraY-offsetY+c.ViewportHeight, c.MapHeight) - 1
	return minX, minY, maxX, maxY, minX <= maxX && minY <= maxY
}

// --- EventQueue Resource ---

// EventQueueResource wraps the event queue for systems access
type EventQueueResource struct {
	Queue *event.EventQueue
}

// --- GameState Resource ---

// GameStateResource wraps GameState for read access by systems
type GameStateResource struct {
	State *GameState
}

// --- Player Resource ---

// PlayerResource indexes the cursor roster. Components.Cursor is the truth;
// this is the hot-path lookup and is written only by CursorSystem.
type PlayerResource struct {
	// Entity is the local cursor, 0 when none exists. Every read is under updateMutex.
	Entity core.Entity

	// status is where the bare per-player metric keys live. The roster owns which
	// slot they describe, because the roster is what decides which cursor "the
	// player" names on this instance; see status/player.go.
	status *status.Registry

	slots [parameter.MaxPlayers]core.Entity
	local uint8
	count int

	// view is the slot a viewer looks from, and follows marks its run: one that
	// drives no cursor and shows the session from one of its players'.
	view    uint8
	follows bool

	// The first scripted spawn declares the configuration's cursor template.
	// Session admission and late arrivals reuse the declaration instead of
	// hard-coding one game's values in app or NetworkSystem.
	template    CursorTemplate
	templateSet bool

	// A full game reset clears every entity. MetaSystem snapshots the closed
	// roster here first; CursorSystem consumes it when the reset FSM emits its
	// ordinary boot spawn, preserving deterministic shared creation order.
	restore      [parameter.MaxPlayers]CursorRosterEntry
	restoreCount int
	restoreLocal uint8

	// D-18: the cells this instance's own input has placed the local cursor on and
	// not yet seen announced, oldest first. A placement crosses as a D-3 artifact
	// and reaches the store a playout lead later, so a producer that resolved its
	// next motion from the store would resolve it from a cell the player has
	// already left. Ring rather than slice: prediction must not allocate on input.
	prediction cursorPrediction
}

// cursorPrediction is the D-18 queue as one value, so an install that keeps the
// cursor can keep what it has requested. Shed counts own placements still in
// flight whose cells the ring no longer holds, so each is consumed when it lands
// rather than taken for the placement after it.
type cursorPrediction struct {
	cells  [parameter.MaxPredictedCursorCells]component.PositionComponent
	head   int
	count  int
	shed   int
	latest component.PositionComponent

	// pointer is the placement the pointer has named since the last tick, not yet
	// crossed. Its cell is the ring's newest, retargeted by every later report, so
	// a sweep crosses one placement a tick however many cells it passed.
	pointer pendingPointer
}

// pendingPointer is one uncrossed pointer placement and the origin it was reported
// under, which it keeps for the journal and APM when it crosses.
type pendingPointer struct {
	x, y   int
	origin event.Origin
	set    bool
}

// CursorRosterEntry is the instance-local control assignment for one shared
// cursor. Every participant stores the same slots and peer IDs, but marks only
// its own assignment non-remote.
type CursorRosterEntry struct {
	Key     string // the participant key its participant comes back with
	Name    string // the account's, attested; empty keeps the slot's label
	Holder  uint32
	Slot    uint8
	Control component.ControlKind
	PeerID  uint32
	Bot     bool          // a bot drives it
	Wraith  bool          // its participant is away, so the reset rebuilds it as a Wraith
	Waited  time.Duration // how long it has been away, which the new game's wait goes on from
}

// PingAbsoluteBounds is the cells a cursor's ping reaches, as the index takes a
// bounds; Active while the ping's radius sets them
type PingAbsoluteBounds struct {
	position.Rect
	Active bool
}

// Valid reports whether a local cursor exists
func (pr *PlayerResource) Valid() bool { return pr.Entity != 0 }

// IsLocal reports whether e explicitly names the local cursor.
func (pr *PlayerResource) IsLocal(e core.Entity) bool {
	return pr.Entity != 0 && e == pr.Entity
}

// LocalSlot returns the roster slot the local cursor occupies
func (pr *PlayerResource) LocalSlot() uint8 { return pr.local }

// SetLocal rebinds which slot input and camera follow. parameter.NoPlayerSlot
// leaves this instance driving nothing, which is what a dedicated host does: it
// authors the shared world and puts no cursor on the map.
func (pr *PlayerResource) SetLocal(slot uint8) {
	if slot == parameter.NoPlayerSlot {
		pr.local, pr.Entity = slot, 0
		pr.publishLocalSlot()
		pr.DropPrediction()
		return
	}
	if int(slot) >= parameter.MaxPlayers {
		return
	}
	pr.local = slot
	pr.Entity = pr.slots[slot]
	pr.publishLocalSlot()
	pr.DropPrediction()
}

// publishLocalSlot points the bare per-player metric keys at the slot this
// instance looks from. A slot outside the roster mirrors nothing.
func (pr *PlayerResource) publishLocalSlot() {
	if pr.status == nil {
		return
	}
	slot := pr.ViewSlot()
	if int(slot) >= parameter.MaxPlayers {
		pr.status.SetLocalSlot(-1)
		return
	}
	pr.status.SetLocalSlot(int(slot))
}

// Follow points a viewer at slot: its camera and the bare per-player metrics
// describe the cursor there, as they describe its own on a run that plays.
func (pr *PlayerResource) Follow(slot uint8) {
	pr.follows, pr.view = true, slot
	pr.publishLocalSlot()
}

// ViewSlot is the slot this instance looks from: the one it drives, or the one a
// viewer follows.
func (pr *PlayerResource) ViewSlot() uint8 {
	if pr.follows {
		return pr.view
	}
	return pr.local
}

// Viewed is the cursor on ViewSlot, 0 when none exists
func (pr *PlayerResource) Viewed() core.Entity {
	if pr.follows {
		return pr.Slot(pr.view)
	}
	return pr.Entity
}

// Slot returns the entity in a roster slot, 0 when empty
func (pr *PlayerResource) Slot(i uint8) core.Entity {
	if int(i) >= parameter.MaxPlayers {
		return 0
	}
	return pr.slots[i]
}

// Count returns the number of occupied slots
func (pr *PlayerResource) Count() int { return pr.count }

// CursorTemplate is what a scenario's boot request declares for every cursor: the
// heat and energy it starts with, and the cell it lands on, counted from an anchor
// so each instance resolves it alike on the map standing as a cursor arrives
type CursorTemplate struct {
	Heat, Energy int
	Origin       event.MapAnchor
	X, Y         int
}

// SetTemplate records the cursor template, the first request's
func (pr *PlayerResource) SetTemplate(t CursorTemplate) {
	if pr.templateSet {
		return
	}
	pr.template, pr.templateSet = t, true
}

// Template returns the cursor template declared by the boot script
func (pr *PlayerResource) Template() CursorTemplate { return pr.template }

// PrepareRestore snapshots a closed roster before World.Clear. The caller walks
// slots in order, so consuming this fixed array recreates identical shared IDs.
func (pr *PlayerResource) PrepareRestore(entries []CursorRosterEntry) {
	pr.restore = [parameter.MaxPlayers]CursorRosterEntry{}
	pr.restoreCount = min(len(entries), parameter.MaxPlayers)
	copy(pr.restore[:], entries[:pr.restoreCount])
	pr.restoreLocal = pr.local
}

// Restores reports whether the reset pending behind World.Clear rebuilds a cursor
// for a participant: one the cleared world no longer shows, which still has a place.
func (pr *PlayerResource) Restores(peerID uint32) bool {
	for i := range pr.restoreCount {
		if pr.restore[i].PeerID == peerID {
			return true
		}
	}
	return false
}

// JoinRestore adds a participant arriving at a reset's own tick to the roster pending
// behind World.Clear, in slot order or over the entry its own cursor left, a Wraith
// or one its departure had yet to turn, and reports whether a reset is pending: its
// spawn is then the boot's to make.
func (pr *PlayerResource) JoinRestore(e CursorRosterEntry) bool {
	if pr.restoreCount == 0 {
		return false
	}
	i := 0
	for i < pr.restoreCount && pr.restore[i].Slot < e.Slot {
		i++
	}
	held := i < pr.restoreCount && pr.restore[i].Slot == e.Slot
	if int(e.Slot) >= len(pr.restore) || held && pr.restore[i].PeerID != e.PeerID {
		return true // no such slot, or another's: refused as a spawn is
	}
	if !held {
		copy(pr.restore[i+1:], pr.restore[i:pr.restoreCount])
		pr.restoreCount++
	}
	pr.restore[i] = e
	if e.Control == component.ControlLocal {
		pr.restoreLocal = e.Slot
	}
	return true
}

// RestartWaits starts over the wait of each Wraith the reset pending behind
// World.Clear rebuilds, as a restart reaching the cleared world starts the others'.
func (pr *PlayerResource) RestartWaits() {
	for i := range pr.restoreCount {
		pr.restore[i].Waited = 0
	}
}

// TakeRestore returns and clears the reset roster pending behind World.Clear.
func (pr *PlayerResource) TakeRestore() ([parameter.MaxPlayers]CursorRosterEntry, int, uint8) {
	entries, count, local := pr.restore, pr.restoreCount, pr.restoreLocal
	pr.restore = [parameter.MaxPlayers]CursorRosterEntry{}
	pr.restoreCount = 0
	return entries, count, local
}

// FreeSlot returns the lowest unoccupied slot
func (pr *PlayerResource) FreeSlot() (uint8, bool) {
	for i := range parameter.MaxPlayers {
		if pr.slots[i] == 0 {
			return uint8(i), true
		}
	}
	return 0, false
}

// Bind installs a cursor in a slot; CursorSystem only
func (pr *PlayerResource) Bind(slot uint8, e core.Entity) {
	if int(slot) >= parameter.MaxPlayers || pr.slots[slot] != 0 {
		return
	}
	pr.slots[slot] = e
	pr.count++
	if slot == pr.local {
		pr.Entity = e
		pr.DropPrediction()
	}
}

// Unbind releases a slot; CursorSystem only
func (pr *PlayerResource) Unbind(slot uint8) {
	if int(slot) >= parameter.MaxPlayers || pr.slots[slot] == 0 {
		return
	}
	pr.slots[slot] = 0
	pr.count--
	if slot == pr.local {
		pr.Entity = 0
		pr.DropPrediction()
	}
}

// Clear empties the roster; paired with World.Clear
func (pr *PlayerResource) Clear() {
	pr.slots = [parameter.MaxPlayers]core.Entity{}
	pr.Entity = 0
	pr.count = 0
	pr.DropPrediction()
}

// Predict records a cell this instance has requested for its own cursor (D-18).
// The caller has already resolved the cell CursorSystem will announce, so a
// prediction that survives to its announcement matches it exactly.
func (pr *PlayerResource) Predict(pos component.PositionComponent) {
	q := &pr.prediction
	if q.count == len(q.cells) {
		// A pointer sweep outruns the ring inside one lead. The oldest cell goes,
		// not the queue: its placement is still in flight and lands as shed.
		q.head = (q.head + 1) % len(q.cells)
		q.count--
		q.shed++
	}
	q.cells[(q.head+q.count)%len(q.cells)] = pos
	q.count++
	q.latest = pos
}

// Retarget moves the newest prediction to a cell the pointer named since, for a
// pointer placement that has not crossed yet.
func (pr *PlayerResource) Retarget(pos component.PositionComponent) {
	q := &pr.prediction
	if q.count == 0 {
		pr.Predict(pos)
		return
	}
	q.cells[(q.head+q.count-1)%len(q.cells)] = pos
	q.latest = pos
}

// Reconcile settles one announced placement of the local cursor. Own placements
// land in production order, so each consumes the oldest outstanding one whatever a
// clamp made of it; without that identity (solo, replay) cells must match. Anything
// else is an authoritative value: D-18 snaps to it and sheds what was in flight.
func (pr *PlayerResource) Reconcile(pos component.PositionComponent, own bool) {
	q := &pr.prediction
	switch {
	case own && q.shed > 0:
		q.shed--
	case own && q.count > 0, q.count > 0 && q.cells[q.head] == pos:
		q.head = (q.head + 1) % len(q.cells)
		q.count--
	case !own && q.count > 0:
		// A pointer placement not yet crossed is a request still to send, not a
		// prediction, so the snap keeps it
		pr.prediction = cursorPrediction{shed: q.shed + q.count, pointer: q.pointer}
	}
}

// SettleHeld settles the oldest n own placements in flight: a world this instance wrote
// held them, or a roster change it is past dropped them, so none is announced.
func (pr *PlayerResource) SettleHeld(n uint64) {
	for q := &pr.prediction; n > 0 && q.shed+q.count > 0; n-- {
		pr.Reconcile(component.PositionComponent{}, true)
	}
}

// PredictionState is the D-18 queue's cells, oldest first, for a journal's opening to
// carry: they are in flight, and land in its replay by record. A pointer placement not
// yet crossed is carried as its cell, the newest, not as a request: the run crosses it
// next tick, by record too.
type PredictionState struct {
	Cells  []component.PositionComponent `json:"cells,omitempty"`
	Shed   int                           `json:"shed"`
	Latest component.PositionComponent   `json:"latest"`
}

// Prediction reads the D-18 queue
func (pr *PlayerResource) Prediction() PredictionState {
	q := &pr.prediction
	s := PredictionState{Shed: q.shed, Latest: q.latest}
	for i := range q.count {
		s.Cells = append(s.Cells, q.cells[(q.head+i)%len(q.cells)])
	}
	return s
}

// SetPrediction resumes a D-18 queue beside the pending pointer placement; cells past
// the ring, which a file may hold, are shed as a sweep that outran it would be.
func (pr *PlayerResource) SetPrediction(s PredictionState) {
	q := cursorPrediction{shed: max(s.Shed, 0), latest: s.Latest, pointer: pr.prediction.pointer}
	if over := len(s.Cells) - len(q.cells); over > 0 {
		q.shed += over
		s.Cells = s.Cells[over:]
	}
	q.count = copy(q.cells[:], s.Cells)
	pr.prediction = q
}

// KeepPointer takes prior's pointer placement not yet crossed when this roster still
// drives the cursor prior did, for a write of a world that left it out.
func (pr *PlayerResource) KeepPointer(prior *PlayerResource) {
	if pr.Entity != 0 && pr.Entity == prior.Entity {
		pr.prediction.pointer = prior.prediction.pointer
	}
}

// DropPrediction abandons every outstanding prediction, so the local cell reads
// the store again. Paired with anything that rebinds or retires the local cursor:
// a queue outliving the entity it described would place its successor.
func (pr *PlayerResource) DropPrediction() { pr.prediction = cursorPrediction{} }

// PredictedCell returns the cell this instance's own input has placed the local
// cursor on, valid only while a prediction is outstanding.
func (pr *PlayerResource) PredictedCell() (component.PositionComponent, bool) {
	return pr.prediction.latest, pr.prediction.count > 0
}

// PredictedDepth returns the number of outstanding predictions, for the view record
func (pr *PlayerResource) PredictedDepth() int { return pr.prediction.count }

// --- Random Resource ---

// RandResource is the root of every simulation RNG stream.
// Systems draw a labeled generator in Init and keep it for their lifetime; no
// simulation path seeds from a clock.
type RandResource struct {
	root    uint64
	session atomic.Uint64

	// The generator most recently issued per domain and label: the very pointers
	// systems hold from Init, so a snapshot resumes them all. NextSession keeps it,
	// since the counter advances once a game's systems have drawn; a re-Init replaces
	// each key with the generator it just drew, as the system does its own field.
	streamMu sync.Mutex
	streams  map[streamKey]*vmath.FastRand
}

// streamKey names one labeled generator. Domain is part of the identity: a dual
// system draws the same label in both domains and the two must not collapse (D-8).
type streamKey struct {
	domain core.Domain
	label  string
}

// StreamState is one generator's position, named by the domain and label that
// identify it rather than by an index, so a snapshot survives a system being
// added, removed or reordered.
type StreamState struct {
	Domain core.Domain `toml:"domain"`
	Label  string      `toml:"label"`
	State  uint64      `toml:"state"`
}

// NewRandResource creates the stream factory for a root seed
func NewRandResource(root uint64) *RandResource {
	return &RandResource{root: root, streams: make(map[streamKey]*vmath.FastRand, 64)}
}

// Root returns the seed the run was started with
func (r *RandResource) Root() uint64 { return r.root }

// Session returns the current session counter
func (r *RandResource) Session() uint64 { return r.session.Load() }

// NextSession advances the session counter. Called once a game's systems have
// finished initializing, so the next game draws different streams from one root.
func (r *RandResource) NextSession() uint64 { return r.session.Add(1) }

// SetSession places the counter, for a run reproducing a session rather than
// starting one. Call before any system draws a stream: a generator is seeded from
// the counter's value at the moment it is issued, so moving the counter afterwards
// leaves a world holding two sessions' streams.
func (r *RandResource) SetSession(n uint64) { r.session.Store(n) }

// Stream returns a fresh labeled generator for a domain in the current session and
// records it for SaveStreams; a re-Init after a reset needs a fresh one. Two live
// holders of one name would be one stream by name and two by behavior, so each
// system draws under its own Name().
func (r *RandResource) Stream(d core.Domain, label string) *vmath.FastRand {
	g := vmath.NewSeededRand(r.DomainRoot(d), label)
	r.streamMu.Lock()
	r.streams[streamKey{domain: d, label: label}] = g
	r.streamMu.Unlock()
	return g
}

// SaveStreams reports one domain's issued generator positions, sorted by label so
// two instances that issued the same streams serialize identically (D-19). By
// domain because a capture is the *shared* world (D-8): a Player stream is drawn by
// mechanics only its own participant simulates, so carrying one installed the
// sender's position over every receiver's.
func (r *RandResource) SaveStreams(d core.Domain) []StreamState {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	out := make([]StreamState, 0, len(r.streams))
	for k, g := range r.streams {
		if k.domain != d {
			continue
		}
		out = append(out, StreamState{Domain: k.domain, Label: k.label, State: g.State()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// LoadStreams resumes each named generator in place, so the pointer a system drew
// in Init continues from the captured position without knowing a transfer happened.
// A name this build does not issue, or one naming another domain, is reported
// rather than dropped: the two sides disagree about which streams exist, and a
// stream silently restarting from its seed is a divergence nothing else catches.
func (r *RandResource) LoadStreams(d core.Domain, states []StreamState) []string {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()
	var unknown []string
	for _, st := range states {
		g, ok := r.streams[streamKey{domain: st.Domain, label: st.Label}]
		if !ok || st.Domain != d {
			name := strconv.Itoa(int(st.Domain))
			if st.Domain < core.DomainCount {
				name = core.DomainNames[st.Domain]
			}
			unknown = append(unknown, name+":"+st.Label)
			continue
		}
		g.SetState(st.State)
	}
	return unknown
}

// DomainRoot returns a domain's root seed, for packages that build their own
// generator instead of a vmath stream.
func (r *RandResource) DomainRoot(d core.Domain) uint64 {
	return vmath.DeriveSeed(r.sessionRoot(), core.DomainNames[d])
}

// sessionRoot folds the session counter into the root; session 0 is the root itself
func (r *RandResource) sessionRoot() uint64 {
	s := r.session.Load()
	if s == 0 {
		return r.root
	}
	return vmath.DeriveSeed(r.root, "session:"+strconv.FormatUint(s, 10))
}

// EdgeCells is the camera's edge in cells from each side: pct percent of the side of
// a square of the view's area, as far in from every side, until the short side's
// edges meet; then the long side's close in, so at CameraEdgeMost every move
// follows. 0 is the edge cell itself, which a pointer can reach.
func (c *ConfigResource) EdgeCells(pct int) (x, y int) {
	if c.ViewportWidth <= 0 || c.ViewportHeight <= 0 {
		return 0, 0
	}
	aspect := float64(cmp.Or(c.CellAspect, vmath.RefAspect))
	wide, tall := float64(c.ViewportWidth), float64(c.ViewportHeight)/aspect // in cell widths
	short, long := min(wide, tall), max(wide, tall)
	side := math.Sqrt(wide * tall)
	p := float64(min(max(pct, 0), parameter.CameraEdgeMost)) / parameter.CameraEdgeMost
	dx, dy := p*side/2, p*side/2
	if met := short / side; p > met {
		closing := short/2 + (p-met)/(1-met)*(long-short)/2
		if wide >= tall {
			dx, dy = closing, short/2
		} else {
			dx, dy = short/2, closing
		}
	}
	x = min(max(1, int(math.Round(dx))), c.ViewportWidth/2)
	y = min(max(1, int(math.Round(dy*aspect))), c.ViewportHeight/2)
	return x, y
}

// FollowCamera soft-follows one cursor: the camera shifts by the least amount that
// keeps the cell edge percent of the screen (EdgeCells) inside every side, then
// clamps to the map. It lives here so a resize re-anchors the view without
// announcing a cursor move, a shared event whose flow-field throttle would put two
// instances on different phases.
func (c *ConfigResource) FollowCamera(cursorX, cursorY, edge int) {
	if !parameter.CameraEnabled {
		return
	}
	// Nothing to scroll: the renderer centers a map smaller than its viewport
	if c.MapWidth <= c.ViewportWidth && c.MapHeight <= c.ViewportHeight {
		c.CameraX, c.CameraY = 0, 0
		return
	}

	marginX, marginY := c.EdgeCells(edge)

	shift := func(v, camera, viewport, margin int, scroll bool) int {
		if !scroll {
			return 0
		}
		// Edges that meet leave the cursor one cell: on an even view the near edge
		// stops a cell short, or the view would flip between the two middle cells
		near := min(margin, (viewport-1)/2)
		rel := v - camera
		switch {
		case rel < near:
			return rel - near
		case rel > viewport-margin-1:
			return rel - (viewport - margin - 1)
		}
		return 0
	}
	shiftX := shift(cursorX, c.CameraX, c.ViewportWidth, marginX, c.MapWidth > c.ViewportWidth)
	shiftY := shift(cursorY, c.CameraY, c.ViewportHeight, marginY, c.MapHeight > c.ViewportHeight)
	if shiftX == 0 && shiftY == 0 {
		return
	}
	// Clamped low last, so an axis whose map is shorter than the viewport settles at
	// zero rather than at a negative bound
	c.CameraX = max(0, min(c.CameraX+shiftX, c.MapWidth-c.ViewportWidth))
	c.CameraY = max(0, min(c.CameraY+shiftY, c.MapHeight-c.ViewportHeight))
}

// === Target Resource ===

// TargetData holds coordinates and entity ID for a single target instance
type TargetData struct {
	Entity core.Entity `json:"entity"`
	PosX   int         `json:"pos_x"`
	PosY   int         `json:"pos_y"`
}

// TargetGroupState holds resolved navigation targets for a group
type TargetGroupState struct {
	Type    component.TargetType                     `json:"type"`
	Targets [parameter.MaxTargetsPerGroup]TargetData `json:"targets"`
	Count   int                                      `json:"count"`
	Valid   bool                                     `json:"valid"` // False if target entity destroyed or uninitialized
}

// TargetResource provides per-group target resolution accessible by all systems
// Written by NavigationSystem, read by species systems
type TargetResource struct {
	mu     sync.RWMutex
	groups [component.MaxTargetGroups]TargetGroupState
}

// GetGroup returns the resolved target state for a group
// Group 0 is always cursor; uninitialized groups return zero-value (Valid=false)
func (tr *TargetResource) GetGroup(groupID uint8) TargetGroupState {
	tr.mu.RLock()
	defer tr.mu.RUnlock()
	if int(groupID) >= len(tr.groups) {
		return TargetGroupState{}
	}
	return tr.groups[groupID]
}

// SetGroup configures a target group
func (tr *TargetResource) SetGroup(groupID uint8, state TargetGroupState) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if int(groupID) < len(tr.groups) {
		tr.groups[groupID] = state
	}
}

func (tr *TargetResource) SetGroupTarget(groupID uint8, targetID int, td TargetData) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.groups[groupID].Targets[targetID] = td
}

func (tr *TargetResource) SetGroupCount(groupID uint8, count int) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.groups[groupID].Count = count
}

func (tr *TargetResource) SetGroupValidity(groupID uint8, valid bool) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.groups[groupID].Valid = valid
}

// === RouteGraph ===

// PursuitResource is navigation's point field toward each cursor, which a
// player-domain system steering something one cursor owns reads for its owner's
// slot. Navigation publishes it every tick; a field is computed at its first
// read, which is local and leaves the shared throttle phase alone (D-17).
type PursuitResource struct {
	grid   *navigation.SearchGrid
	hold   bool
	fields [parameter.MaxPlayers]*navigation.FlowFieldCache
}

// Publish names the tick's grid, whether a reader out of sight holds the way it read
// last rather than reading its field this tick, and one slot's field, nil where no
// cursor stands.
func (r *PursuitResource) Publish(grid *navigation.SearchGrid, hold bool, slot uint8, c *navigation.FlowFieldCache) {
	if int(slot) < len(r.fields) {
		r.grid, r.hold, r.fields[slot] = grid, hold, c
	}
}

// Fresh reports whether a drop out of sight reads its field this tick, rather than
// holding the way it read last.
func (r *PursuitResource) Fresh() bool { return r == nil || !r.hold }

// Field is the field toward the cursor in slot, or nil while it reaches nothing.
func (r *PursuitResource) Field(slot uint8) navigation.Source {
	if r == nil || r.grid == nil || int(slot) >= len(r.fields) || r.fields[slot] == nil {
		return nil
	}
	c := r.fields[slot]
	c.Materialize(r.grid)
	if !c.IsValid() {
		return nil
	}
	return c
}

// RouteGraphResource provides route graph geometry and constrained flow fields.
// Written by NavigationSystem, read by AdaptationSystem and movement logic.
type RouteGraphResource struct {
	graphs map[uint32]*navigation.RouteGraph
}

// Get returns the route graph for the given ID, or nil
func (r *RouteGraphResource) Get(id uint32) *navigation.RouteGraph {
	if r == nil || r.graphs == nil {
		return nil
	}
	return r.graphs[id]
}

// Set stores a route graph under the given ID
func (r *RouteGraphResource) Set(id uint32, rg *navigation.RouteGraph) {
	if r.graphs == nil {
		r.graphs = make(map[uint32]*navigation.RouteGraph)
	}
	r.graphs[id] = rg
}

// Remove deletes a route graph by ID
func (r *RouteGraphResource) Remove(id uint32) {
	if r.graphs != nil {
		delete(r.graphs, id)
	}
}

// Graphs returns the held graphs by ID. A graph is never written once set, so a
// copy of the world may hold the same ones.
func (r *RouteGraphResource) Graphs() map[uint32]*navigation.RouteGraph { return maps.Clone(r.graphs) }

// SetGraphs replaces every held graph.
func (r *RouteGraphResource) SetGraphs(g map[uint32]*navigation.RouteGraph) { r.graphs = maps.Clone(g) }

// Clear removes all route graphs
func (r *RouteGraphResource) Clear() {
	if r.graphs != nil {
		clear(r.graphs)
	}
}

// === Adaptation ===

// AdaptationEntry holds the discrete probability distribution and pools for a gateway
type AdaptationEntry struct {
	RouteCount  int
	Populations map[uint8]*RoutePopulation // Keyed by species SubType (e.g. EyeType)
	Draining    bool
	DrainTime   time.Time
}

// RoutePopulation holds the EXP3 weights and a pre-sampled consumer pool
type RoutePopulation struct {
	Weights []float64 // Read-only for consumers, written by AdaptationSystem
	Pool    []int     // Pre-sampled route assignments
	Head    int       // Consumer index
	spin    int       // Fallback rotation when the pool is exhausted
}

// AdaptationResource provides lock-free route allocations for spawners.
// AdaptationSystem's tick updates the weights and refills the pools.
type AdaptationResource struct {
	Entries map[uint32]*AdaptationEntry
}

// PopRoute returns the next pre-sampled route for the spawner. An exhausted pool
// rotates through the routes deterministically; a missing, draining or routeless
// entry returns -1.
func (ar *AdaptationResource) PopRoute(id uint32, subType uint8) int {
	if ar.Entries == nil {
		return -1
	}

	entry, ok := ar.Entries[id]
	if !ok || entry.Draining || entry.RouteCount == 0 {
		return -1
	}

	if entry.Populations == nil {
		entry.Populations = make(map[uint8]*RoutePopulation)
	}

	pop, ok := entry.Populations[subType]
	if !ok {
		pop = &RoutePopulation{
			Weights: make([]float64, entry.RouteCount),
			Pool:    make([]int, 0),
			Head:    0,
		}

		// Clone baseline topological weights from subType 0 if available
		if basePop, hasBase := entry.Populations[0]; hasBase && len(basePop.Weights) == entry.RouteCount {
			copy(pop.Weights, basePop.Weights)
		} else {
			// Uniform fallback
			uniform := 1.0 / float64(entry.RouteCount)
			for i := range entry.RouteCount {
				pop.Weights[i] = uniform
			}
		}

		entry.Populations[subType] = pop
	}

	if pop.Head >= len(pop.Pool) {
		// Exhausted pool: rotate deterministically rather than draw from a
		// global generator no seed reaches
		route := pop.spin % entry.RouteCount
		pop.spin++
		return route
	}

	route := pop.Pool[pop.Head]
	pop.Head++
	return route
}

// MarkDraining flags an entry for deferred cleanup
func (ar *AdaptationResource) MarkDraining(id uint32, t time.Time) {
	if ar.Entries == nil {
		return
	}
	if entry, ok := ar.Entries[id]; ok {
		entry.Draining = true
		entry.DrainTime = t
	}
}

// === Genetics ===

// GeneticResource exposes the GA registry for synchronous gene sampling by
// spawners; the registry keeps one population per species.
type GeneticResource struct {
	Registry *registry.Registry
}

// Sample requests a genotype from the species' population
func (gr *GeneticResource) Sample(speciesID uint8) ([]float64, uint64) {
	if gr == nil || gr.Registry == nil {
		return nil, 0
	}
	return gr.Registry.Sample(registry.SpeciesID(speciesID))
}

// SampleScout requests a stratified probe genotype covering all phenotype bins.
func (gr *GeneticResource) SampleScout(speciesID uint8) ([]float64, uint64) {
	if gr == nil || gr.Registry == nil {
		return nil, 0
	}
	return gr.Registry.SampleScout(registry.SpeciesID(speciesID))
}

// === Bridged Resources from Service ===

// ErrFileCapabilityUnavailable reports a World composed without FileService.
var ErrFileCapabilityUnavailable = errors.New("file capability unavailable")

// FileProvider opens categorized external files without exposing filesystem
// discovery or host paths to simulation code.
type FileProvider interface {
	Open(category, name string) (io.ReadCloser, error)
}

// FileResource is the narrow filesystem capability contributed by FileService.
type FileResource struct {
	Provider FileProvider
}

func (r *FileResource) Open(category, name string) (io.ReadCloser, error) {
	if r == nil || r.Provider == nil {
		return nil, ErrFileCapabilityUnavailable
	}
	return r.Provider.Open(category, name)
}

// picture is an image as it was first read, or why it could not be
type picture struct {
	shown   *pattern.Picture
	refused error
}

// Picture is the image a vision names below image/, opened and decoded the first time
// it is asked for and kept, a refusal alike: whatever asks again reads no file
func (r *Resource) Picture(name string) (*pattern.Picture, error) {
	p, held := r.pictures[name]
	if !held {
		p.shown, p.refused = r.readPicture(name)
		if r.pictures == nil || len(r.pictures) >= parameter.PictureCap {
			r.pictures = make(map[string]picture)
		}
		r.pictures[name] = p
	}
	return p.shown, p.refused
}

func (r *Resource) readPicture(name string) (*pattern.Picture, error) {
	f, err := r.Files.Open(paths.ImageDirName, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	p, err := pattern.ReadPicture(f)
	if err != nil {
		return nil, fmt.Errorf("image file %q: %w", name, err)
	}
	return p, nil
}

// ForgetPictures drops the images kept, so a new game reads them as they stand
func (r *Resource) ForgetPictures() { clear(r.pictures) }

// ContentProvider supplies spawn content; implementations are goroutine-safe
type ContentProvider interface {
	NextBlock() (core.CodeBlock, bool)
}

// ContentResource wraps a ContentProvider for the Resource
type ContentResource struct {
	Provider ContentProvider
}

// NetworkPort is the service-side endpoint driven by NetworkSystem.
// Outbound: direct calls. Inbound: Drain per game tick (poll model keeps
// network goroutines out of the world event queue). network.SocketPort
// implements it over sockets and network.MeshPort over the in-process test mesh.
type NetworkPort interface {
	Send(peerID uint32, msgType uint8, payload []byte) bool
	Broadcast(msgType uint8, payload []byte)
	// BroadcastExcept sends to every connected participant but one. It is how a
	// relayed artifact reaches the rest of a mesh without going back down the link
	// it arrived on, where the sender already holds it.
	BroadcastExcept(exclude uint32, msgType uint8, payload []byte)
	PeerCount() int
	IsRunning() bool
	// Drain fills dst with pending inbound notifications, returns count
	Drain(dst []link.Inbound) int
}

// LinkState is what p's links read, by the words of network.state: those to this run's own
// bots, all there are where seatsOnly, are no network's. A port that does not tell a wait
// for its first peer from a loss is taken to wait.
func LinkState(p NetworkPort, seatsOnly bool) string {
	state := link.StateConnected
	if port, ok := p.(interface{ ConnectionState(bool) link.ConnState }); ok {
		state = port.ConnectionState(seatsOnly)
	} else if !p.IsRunning() {
		state = link.StateDisconnected
	} else if p.PeerCount() == 0 {
		state = link.StateConnecting
	}
	switch state {
	case link.StateConnected:
		return "connected"
	case link.StateConnecting:
		return "waiting"
	case link.StateIdle:
		return "idle"
	}
	return "down"
}

// OffTickDrainPort is a transport that can be polled between two ticks without the
// poll counting as one: a virtual link's clock, shaping credit and probe interval
// are denominated in Drains, and a correction exchange must read what arrived
// without moving them. A socket need not implement it; the caller falls back to
// Drain, which for it is the same operation.
type OffTickDrainPort interface {
	DrainOffTick(dst []link.Inbound) int
}

// BundlingPort holds what a link is sent of the kinds that travel bundled
// (MessageType.Bundles) until Release sends it as one frame, or a frame of another
// kind follows it on that link and sends it first: a link reads its frames in the
// order they were sent. A port without it sends a frame per artifact.
type BundlingPort interface {
	Release()
}

// PeerDialingPort is a transport a participant may open its own links on, which is
// what makes a session more than the star `-join` builds. It is asserted for rather
// than required for the same reason LinkMeasuringPort is: a transport that cannot
// dial is still a perfectly good one, and a session on it is simply a star. A dial
// names whom it expects at addr, and links nobody else that answers there.
type PeerDialingPort interface {
	Connected(peerID uint32) bool
	DialPeer(peerID uint32, addr string) error
}

// PeerDroppingPort is a transport the session may close one link on, rather than
// waiting for the peer to close it, and reads when that link last carried a frame.
// Asserted for like the dialing and measuring ports: a transport that cannot drop a
// peer is still a working one.
type PeerDroppingPort interface {
	Disconnect(peerID uint32) bool
	Heard(peerID uint32) (time.Time, bool)
}

// NetworkSessionPort exposes the identity negotiated before simulation starts.
type NetworkSessionPort interface {
	ParticipantID() uint32
}

// FollowingPort is a viewer's transport: it delivers the ticks its session's host
// closed, whole. Ready reports that all the host committed by tick has arrived,
// and releases it to Drain: what lets that tick run with nothing late. Backlog is
// how many closed ticks wait behind the one last released.
type FollowingPort interface {
	Ready(tick uint64) bool
	Backlog() int
}

// FeedSink takes what the authority commits, in the order it commits it, and the
// close of each tick's intake, for an audience that follows the session without a
// link of its own (link.FeedWriter). Every call is made under the world lock.
type FeedSink interface {
	Frame(kind link.MessageType, payload []byte)
	Mark(tick uint64)
}

// LinkMeasuringPort is a transport that measures its own links; optional, since
// only the cadence depends on it. SetLinkReport is the one hint the world gives the
// transport and LinkMetric the one reading it gets back, for transport scheduling
// only: no round trip, rate or jitter reaches a store, a stream or a game decision.
type LinkMeasuringPort interface {
	// Peers lists the directly connected participants in a stable order.
	Peers() []uint32

	// SetLinkReport publishes what this instance tells a probing peer about its
	// own picture: the tick it stands on, how far behind it believes it is, how
	// much the last correction had to move, and where its cursor is.
	SetLinkReport(link.LinkReport)

	// LinkMetric returns one link's estimate. The zero value is an unmeasured
	// link, which a controller must read as "no evidence" rather than as a slow
	// one.
	LinkMetric(peer uint32) linkpace.Metrics

	// ObserveTransfer folds a completed bulk transfer into a link's estimate —
	// the join's own capture, which is the only throughput measurement available
	// before a probe has completed a round trip.
	ObserveTransfer(peer uint32, bytes int64, elapsed time.Duration)

	// Ingress is the frame bytes one link has delivered, counted as they are decoded
	// and zero with no such link: what the authority budgets a link by.
	Ingress(peer uint32) uint64

	// ObserveHold records whether this instance's frames for a peer are waiting on
	// its link now, or would: the link stands past the bound the sender paces to.
	// A paced sender never shows a backlog near the meter's own threshold; frames
	// that wait are its evidence that the link is the limit.
	ObserveHold(peer uint32, held bool)
}

// NetworkResource wraps the network endpoint for ECS access
type NetworkResource struct {
	Port              NetworkPort
	ParticipantID     uint32
	BarrierDelayTicks uint64
	// Relay is the participant this instance joined through when that is not the
	// authority: its path to the authority until a link to it exists. Zero again once
	// the network system knows that relay for no way up.
	Relay uint32

	// Superseding is set while this run holds a place whose cursor the run it took
	// the place back from left live: that run's until its departure applies, so this
	// one neither drives it nor crosses in its name (multi-player.md §5.4). Set by
	// World.Supersede; the simulation reads it latched (SessionState).
	Superseding atomic.Bool

	// OnDeparture is called under the world lock when a participant leaves. A final
	// departure returns its identity to the pool; any other leaves the identity and
	// slot to the Wraith that waits for it. It reports a place a dial is taking back,
	// whose link is that dial's. It must not take a lock that a world-lock
	// acquisition waits behind.
	OnDeparture func(participant uint32, final bool) (back bool)
	OnDismissed func(shed, dropped bool)
	// OnDropped takes the key and slot of a participant the host dropped, which the
	// session keeps out from the tick the departure applies, on every instance alike.
	OnDropped func(key string, slot uint8)

	// OnCorrection hands one reassembled authoritative correction to the session
	// layer, with the link its last chunk came on, under the world lock from the tick
	// that drained it, so it only takes the bytes: decoding is costly and installing
	// needs the lock it already holds. The corrector drains the queue between two ticks.
	OnCorrection func(from uint32, body []byte)

	// OnSelective hands one selective-correction frame — a manifest, an answer or a
	// repair — to the session layer. Like OnCorrection it runs under the world lock
	// and only takes the bytes. kind is the network.MessageType it arrived as: one
	// seam keeps the transport's knowledge to "a selective frame from that peer".
	OnSelective func(kind uint8, from uint32, body []byte)

	// OnAuthority hands one succession frame — a report, a handoff record or the
	// succession chain — to the session layer, under the same rule as the two seams
	// above: called under the world lock, so it takes the bytes and decides
	// nothing. Succession is a decision about who may author, which belongs beside
	// the correction protocol rather than inside the transport.
	OnAuthority func(kind uint8, from uint32, body []byte)

	// OnSessionRestart reports the authority's notice that the session is
	// rebuilding on another scenario, so this participant rebuilds with it. doors is
	// what the authority reopens, which is not always where this participant came from.
	// Called under the world lock from the tick that drained the frame, and only
	// for a frame the authority sent.
	OnSessionRestart func(participant uint32, doors string)

	// OnRelayJoin hands one step of a relayed admission — a relay's request or the
	// coordinator's answer — to the session layer, under the world lock from the
	// tick that drained it. The coordinator decides there; a relay only wakes the
	// join waiting on the answer.
	OnRelayJoin func(kind uint8, from uint32, body []byte)

	// SeatsOnly reports whether every participant linked to this instance is a bot
	// seat it holds, which stands still with its clock. Called under the world lock.
	SeatsOnly func() bool

	// DismissWraith takes the participant whose Wraith the session layer wants gone
	// at once, to give a full session's place to a newcomer; zero for none. The
	// authority reads it as it closes each tick, under the world lock.
	DismissWraith func() uint32

	// WraithKept reports a participant the session layer is giving its Wraith back
	// to, which no wait may run out on while its arrival is on its way.
	WraithKept func(participant uint32) bool

	// OnReturn reports a participant heard at this authority on a link of its own while
	// its place waits, which has it back. Called under the world lock as its epoch commits.
	OnReturn func(participant uint32)

	// Relaying reports that this run's player lets it carry any participant's
	// artifacts toward the authority, not only those that joined through it. Called
	// under the world lock; it must not block.
	Relaying func() bool

	// OnPeerLost reports a direct neighbor's departure to the session layer, which
	// starts a succession if it was the one authoring; OnDeparture's identity
	// release is local bookkeeping. It reports whether the departure was this
	// instance's own doing, a seat it dropped, which is news to nobody.
	OnPeerLost func(participant uint32) bool

	// Authority is the participant currently authoring the Shared world, and Term
	// the generation it authors under. Both are written by the session layer when
	// a handoff is adopted and read here per tick, so the roster artifacts only
	// the authority may produce follow the authority rather than the participant
	// that opened the session.
	Authority atomic.Uint32
	Term      atomic.Uint64

	// Pace is the permille a guest's tick interval is trimmed by and PaceStep the
	// whole ticks its clock is still owed; NetworkSystem writes both from where the
	// authority's epochs land, and the scheduler reads them. Wall pacing only.
	Pace     atomic.Int32
	PaceStep atomic.Int64

	// CommitLate counts, per source, the epochs that reached this instance with a
	// crossing past the tick it named while it was authoring: the eviction input.
	CommitLate [parameter.MaxPlayers + 2]atomic.Uint64

	// Heard counts, per participant, the epochs this instance admitted while it was
	// authoring and the roster changes it crossed, its news of one it holds no link to,
	// and as a guest its authority's epochs, its news of that one's loop.
	Heard [parameter.MaxPlayers + 2]atomic.Uint64

	// OnTickClosed runs under the world lock after every completed tick, so the
	// session layer can read a world at exactly the tick a held manifest names. It
	// must not block.
	OnTickClosed func(completedTick uint64)

	// OnAuthorityAhead reports an epoch the authority produced past this instance's own
	// tick, its word that a later run is under way, or a tick a viewer's feed closed past its
	// own: what ends a hold, since a host that resumed sends one. Called under the world
	// lock; it must not block.
	OnAuthorityAhead func()

	// OnHoldEnded runs in the pass that ends this instance's hold, ahead of the tick after,
	// for an authority to say so while it still can. Called under the world lock; it must
	// not block.
	OnHoldEnded func()

	// Feed is where the authority copies what it commits while an audience watches,
	// nil with none. Set and cleared under the world lock by the session layer.
	Feed FeedSink

	// OnPlayerFrame hands a viewer's session layer one played cursor's player domain
	// as its feed carried it, under the world lock from the tick that drained it.
	OnPlayerFrame func(body []byte)
}

// NewNetworkResource binds a poll endpoint and its deterministic barrier identity.
func NewNetworkResource(port NetworkPort) *NetworkResource {
	r := &NetworkResource{Port: port, ParticipantID: CoordinatorParticipant, BarrierDelayTicks: parameter.NetworkBarrierDelayTicks}
	r.Authority.Store(CoordinatorParticipant)
	r.Term.Store(uint64(1))
	if session, ok := port.(NetworkSessionPort); ok {
		if id := session.ParticipantID(); id != 0 {
			r.ParticipantID = id
		}
	}
	return r
}
