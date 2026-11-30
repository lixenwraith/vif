package system

import (
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/help"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/status"
)

// MetaSystem handles meta-game commands like Reset, Telemetry, Debug, and Help
type MetaSystem struct {
	ctx *engine.GameContext

	world *engine.World

	// Context and player telemetry, published for the telemetry overlay and HUD
	statMapW    *atomic.Int64
	statMapH    *atomic.Int64
	statCameraX *atomic.Int64
	statCameraY *atomic.Int64
	statPlayerX *status.PlayerInt
	statPlayerY *status.PlayerInt

	// Kill counters gate FSM region transitions, so they live in a system with
	// no enable/disable toggle; a data species' row is bound only when its program is
	statKills            [component.SpeciesMax]*atomic.Int64
	statKillsTotal       *atomic.Int64
	statKillsUncredited  *atomic.Int64
	statAllDefeated      *atomic.Bool
	statAnyDefeated      *atomic.Bool
	statDamageMultiplier *atomic.Int64
	defeated             [parameter.MaxPlayers]bool
	downSince            [parameter.MaxPlayers]uint64 // the tick a slot's latch was set, to respawn a bot from
	defeatResetTick      uint64

	// Cycle difficulty scaling: a world property the shared FSM raises, applied
	// by EnergySystem to penalties
	damageMultiplier int64

	// holdUntil is the tick a hold this instance asked for is due by, zero when
	// none is on its way: a second ask before then asks nothing more.
	holdUntil uint64
	// endsAtLanding is a :pause off asked while the hold it ends was still crossing,
	// applied as that hold lands.
	endsAtLanding bool
}

// NewMetaSystem creates a new meta system
func NewMetaSystem(ctx *engine.GameContext) engine.System {
	s := &MetaSystem{
		ctx:   ctx,
		world: ctx.World,
	}
	reg := s.world.Resources.Status
	s.statMapW = reg.Ints.Get("context.map_w")
	s.statMapH = reg.Ints.Get("context.map_h")
	s.statCameraX = reg.Ints.Get("context.camera_x")
	s.statCameraY = reg.Ints.Get("context.camera_y")
	s.statPlayerX = status.NewPlayerInt(reg, parameter.MaxPlayers, "x", "player.x")
	s.statPlayerY = status.NewPlayerInt(reg, parameter.MaxPlayers, "y", "player.y")
	for i := component.SpeciesType(1); i < component.SpeciesCount; i++ {
		s.statKills[i] = reg.Ints.Get("kills." + component.SpeciesNames[i])
	}
	for _, p := range s.world.Resources.Behaviors {
		s.statKills[p.Species] = reg.Ints.Get("kills." + p.Name)
	}
	s.statKillsTotal = reg.Ints.Get("kills.total")
	s.statKillsUncredited = reg.Ints.Get("kills.uncredited")
	s.statAllDefeated = reg.Bools.Get("session.all_defeated")
	s.statAnyDefeated = reg.Bools.Get("session.any_defeated")
	s.statDamageMultiplier = reg.Ints.Get("energy.damage_multiplier")
	return s
}

// Init resets session telemetry without changing the frozen registry.
func (s *MetaSystem) Init() {
	s.statMapW.Store(0)
	s.statMapH.Store(0)
	s.statCameraX.Store(0)
	s.statCameraY.Store(0)
	s.statPlayerX.Reset()
	s.statPlayerY.Reset()
	s.defeated = [parameter.MaxPlayers]bool{}
	s.downSince = [parameter.MaxPlayers]uint64{}
	s.defeatResetTick = 0
	s.statAllDefeated.Store(false)
	s.statAnyDefeated.Store(false)
	s.setDamageMultiplier(1)
	s.resetKills()
	s.holdUntil = 0
}

// Name returns system's name
func (s *MetaSystem) Name() string {
	return "meta"
}

// Priority returns the system's priority
func (s *MetaSystem) Priority() int {
	return parameter.PriorityUI
}

// EventTypes returns the event types MetaSystem handles
func (s *MetaSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventDebugFlowToggle,
		event.EventDebugGraphToggle,
		event.EventMetaStatusMessageRequest,
		event.EventKeyCaptureRequest,
		event.EventInputReport,
		event.EventModeChanged,
		event.EventModeRequest,
		event.EventMapSetup,
		event.EventScreenResize,
		event.EventMetaTelemetryRequest,
		event.EventMetaDebugRequest,
		event.EventMetaHelpRequest,
		event.EventMetaAboutRequest,
		event.EventGamePauseRequest,
		event.EventGameSpeedRequest,
		event.EventGameStepRequest,
		event.EventGameHoldRequest,
		event.EventGameHold,
		event.EventGameSpeed,
		event.EventSessionAnnounce,
		event.EventSpeciesKilled,
		event.EventDrainDefeated,
		event.EventCursorDefeatState,
		event.EventCursorCrushed,
		event.EventCursorSpawned,
		event.EventCursorDespawned,
		event.EventCycleDamageMultiplierIncrease,
		event.EventCycleDamageMultiplierReset,
		event.EventGameResetRequest,
	}
}

// HandleEvent processes command events
func (s *MetaSystem) HandleEvent(ev event.GameEvent) {
	switch ev.Type {
	case event.EventGameResetRequest:
		p, _ := ev.Payload.(*event.GameResetPayload)
		// Purge is operator-local. A crossed coordinator reset restarts every
		// participant, but it must not erase each peer's own command history; the
		// wait is the new game's, so every participant takes it.
		s.handleGameReset(p != nil && p.Purge && ev.Origin != event.OriginNetwork, p != nil && p.Wait)

	case event.EventMetaStatusMessageRequest:
		if payload, ok := ev.Payload.(*event.MetaStatusMessagePayload); ok {
			s.handleMessageRequest(payload)
		}

	case event.EventKeyCaptureRequest:
		if p, ok := ev.Payload.(*event.KeyCapturePayload); ok && (p.Entity == 0 || p.Entity == s.world.Resources.Player.Entity) {
			if refused := s.ctx.KeyCapture.Set(p.Keys, p.Modes, p.Idle, p.Releases); refused != "" {
				s.world.Log().Warn("input", "msg", "capture refused keys", "keys", refused)
			}
		}

	case event.EventInputReport:
		// The player whose keys can't hold where the scenario asked for holds hears why
		p, ok := ev.Payload.(*event.InputReportPayload)
		if ok && !p.Releases && p.Slot == s.world.Resources.Player.LocalSlot() && s.ctx.KeyCapture.Releases() {
			s.ctx.SetStatusMessage("This terminal reports no key releases: a held key plays as taps", parameter.StatusNotice)
		}

	case event.EventModeChanged:
		p, ok := ev.Payload.(*event.ModeChangedPayload)
		if !ok || int(p.Mode) >= len(core.ModeNames) || p.Mode.Operator() {
			return // the run hears of play modes only
		}
		s.ctx.SetPlayMode(p.Mode)
		s.ctx.World.UpdateBoundsRadius()

	case event.EventModeRequest:
		// A replay's play mode is the recording's, whose journal holds the change: an
		// ask left there would be taken by its viewer's next key
		if p, ok := ev.Payload.(*event.ModeChangedPayload); ok && core.ModeMaskPlay.Has(p.Mode) && !s.world.FollowsJournal() {
			s.ctx.AskMode(p.Mode)
		}

	case event.EventMapSetup:
		if payload, ok := ev.Payload.(*event.MapSetupPayload); ok {
			s.handleMapSetup(payload)
		}

	case event.EventScreenResize:
		if p, ok := ev.Payload.(*event.ScreenResizePayload); ok {
			s.handleScreenResize(p)
		}

	case event.EventDebugFlowToggle:
		dbg := &s.ctx.NavigationDebug
		if payload, ok := ev.Payload.(*event.DebugFlowGroupPayload); ok {
			dbg.GroupID = payload.GroupID
			dbg.ShowFlow = true
		} else {
			dbg.ShowFlow = !dbg.ShowFlow
		}

	case event.EventDebugGraphToggle:
		dbg := &s.ctx.NavigationDebug
		if payload, ok := ev.Payload.(*event.DebugFlowGroupPayload); ok {
			dbg.GroupID = payload.GroupID
			dbg.ShowComposite = true
		} else {
			dbg.ShowComposite = !dbg.ShowComposite
		}

	case event.EventMetaTelemetryRequest:
		s.handleTelemetryRequest()

	case event.EventMetaDebugRequest:
		s.handleDebugRequest()

	case event.EventMetaHelpRequest:
		s.handleHelpRequest()

	case event.EventMetaAboutRequest:
		s.handleAboutRequest()

	case event.EventGamePauseRequest:
		if p, ok := ev.Payload.(*event.GamePausePayload); ok {
			s.handlePauseRequest(p.Paused)
		}

	case event.EventGameSpeedRequest:
		p, _ := ev.Payload.(*event.GameSpeedPayload)
		s.handleSpeedRequest(p)

	case event.EventGameStepRequest:
		p, _ := ev.Payload.(*event.GameStepPayload)
		s.handleStepRequest(p)

	case event.EventGameHoldRequest:
		if p, ok := ev.Payload.(*event.GamePausePayload); ok {
			s.handleHoldRequest(p.Paused, ev.Origin == event.OriginSession)
		}

	case event.EventGameHold:
		s.handleHold(ev.Origin == event.OriginNetwork)

	case event.EventGameSpeed:
		if p, ok := ev.Payload.(*event.GameSpeedPayload); ok {
			s.handleSpeed(engine.TimeScale{Num: p.Num, Den: p.Den}, ev.Origin == event.OriginNetwork)
		}

	case event.EventSessionAnnounce:
		if p, ok := ev.Payload.(*event.SessionAnnouncePayload); ok {
			s.handleAnnounce(p.Text)
		}

	case event.EventSpeciesKilled:
		if p, ok := ev.Payload.(*event.SpeciesKilledPayload); ok {
			s.recordKill(p)
		}

	case event.EventDrainDefeated:
		s.statKills[component.SpeciesDrain].Add(1)
		s.statKillsTotal.Add(1)

	case event.EventCursorDefeatState:
		if p, ok := ev.Payload.(*event.CursorDefeatStatePayload); ok && p.ProducedTick >= s.defeatResetTick {
			s.setCursorDefeated(p.Entity, p.Defeated)
		}

	// Every instance's walls crush the same cursor on the same tick, so the latch
	// needs no owner to author it
	case event.EventCursorCrushed:
		if p, ok := ev.Payload.(*event.CursorCrushedPayload); ok {
			s.setCursorDefeated(p.Entity, true)
		}

	case event.EventCursorSpawned:
		if p, ok := ev.Payload.(*event.CursorSpawnedPayload); ok && int(p.Slot) < len(s.defeated) {
			s.latch(p.Slot, false)
		}

	case event.EventCursorDespawned:
		if p, ok := ev.Payload.(*event.CursorDespawnedPayload); ok && int(p.Slot) < len(s.defeated) {
			s.latch(p.Slot, false)
		}

	case event.EventCycleDamageMultiplierIncrease:
		s.setDamageMultiplier(s.damageMultiplier * 2)

	case event.EventCycleDamageMultiplierReset:
		s.setDamageMultiplier(1)
	}
}

// setDamageMultiplier is the single writer of the cycle scaling factor, held from
// one to DamageMultiplierMax so a doubling at the cap, or a capture past it, stays there
func (s *MetaSystem) setDamageMultiplier(v int64) {
	v = min(max(v, 1), parameter.DamageMultiplierMax)
	s.damageMultiplier = v
	s.statDamageMultiplier.Store(v)
}

// setCursorDefeated applies an owner-authored lifecycle artifact to one roster slot.
func (s *MetaSystem) setCursorDefeated(entity core.Entity, defeated bool) {
	slot, ok := s.world.CursorSlot(entity)
	if !ok || s.world.Resources.Player.Slot(slot) != entity {
		return
	}
	s.latch(slot, defeated)
}

// latch sets or lifts one slot's defeat, keeping the tick it first went down
func (s *MetaSystem) latch(slot uint8, defeated bool) {
	switch {
	case !defeated:
		s.downSince[slot] = 0
	case !s.defeated[slot]:
		s.downSince[slot] = s.world.Resources.Game.State.GetGameTicks()
	}
	s.defeated[slot] = defeated
	s.publishDefeatState()
}

// respawnBots asks for each bot's cursor that has been down BotRespawn of game time
// beside a person to be equipped again: its defeat decides nothing there, so it
// comes back as a new game would make it. Every instance holds the latch from one
// tick and plays one tick interval, so each asks at the same one. A cursor no cell
// could take is asked for again after as long.
func (s *MetaSystem) respawnBots() {
	now := s.world.Resources.Game.State.GetGameTicks()
	due := uint64(parameter.BotRespawn / s.world.TickInterval())
	roster := s.world.Resources.Player
	for i := range parameter.MaxPlayers {
		if !s.defeated[i] || now-s.downSince[i] < due {
			continue
		}
		e := roster.Slot(uint8(i))
		if c, ok := s.world.Components.Cursor.GetComponent(e); !ok || !c.Bot || s.world.DefeatDecides(e) || s.world.Components.Wraith.HasEntity(e) {
			continue
		}
		s.downSince[i] = now
		s.world.PushEvent(event.EventCursorRespawnRequest, &event.CursorRespawnRequestPayload{Slot: uint8(i)})
	}
}

// Shared guards fold owner-authored defeat latches, never stale energy/heat mirrors.
// The cursors whose defeat decides are folded (World.DefeatDecides): the persons' in
// play, or every bot's in play where no person holds a place. With none, nobody lost.
func (s *MetaSystem) publishDefeatState() {
	roster := s.world.Resources.Player
	deciding, lost := 0, 0
	for i := range parameter.MaxPlayers {
		if !s.world.DefeatDecides(roster.Slot(uint8(i))) {
			continue
		}
		deciding++
		if s.defeated[i] {
			lost++
		}
	}
	s.statAllDefeated.Store(deciding > 0 && lost == deciding)
	s.statAnyDefeated.Store(lost > 0)
}

// Update asks for the downed bots due back and publishes context and player
// telemetry; every read is world state already guarded by the update mutex
func (s *MetaSystem) Update() {
	s.respawnBots()

	cfg := s.world.Resources.Config
	s.statMapW.Store(int64(cfg.MapWidth))
	s.statMapH.Store(int64(cfg.MapHeight))
	s.statCameraX.Store(int64(cfg.CameraX))
	s.statCameraY.Store(int64(cfg.CameraY))

	// Per-slot placement; -1 marks an empty slot
	roster := s.world.Resources.Player
	for i := range parameter.MaxPlayers {
		slot := uint8(i)
		x, y := int64(-1), int64(-1)
		if pos, ok := s.world.Positions.GetPosition(roster.Slot(slot)); ok {
			x, y = int64(pos.X), int64(pos.Y)
		}
		s.statPlayerX.Store(slot, x)
		s.statPlayerY.Store(slot, y)
	}
}

// recordKill counts one hostile-species death, tracking deaths no cursor is
// credited with. The tower is the players' own: its loss is the region's defeat and
// its lifecycle's record, never a kill or progress toward a species-kill gate.
func (s *MetaSystem) recordKill(p *event.SpeciesKilledPayload) {
	if p.Species <= component.SpeciesNone || p.Species >= component.SpeciesMax || s.statKills[p.Species] == nil {
		return
	}
	if p.Species == component.SpeciesDrain {
		return // Shared progression consumes EventDrainDefeated; local rewards consume this event.
	}
	if p.Species == component.SpeciesTower {
		return
	}
	killer := s.world.ResolveCursor(p.KillerEntity)
	s.statKills[p.Species].Add(1)
	s.statKillsTotal.Add(1)
	if killer == 0 {
		s.statKillsUncredited.Add(1)
	}
}

// metaSnapshot is this system's D-19 record. Kill tallies, the combined defeat
// latch and the cycle damage multiplier all steer shared FSM transitions, and none
// of them is re-derivable on a receiver: the compared status surface excludes
// kills.* as a mixed-domain aggregate, an installed state never runs the on_enter
// action that raises the multiplier, and a pruned crossing never reaches a counter.
type metaSnapshot struct {
	Kills            [component.SpeciesMax]int64  `json:"kills"`
	KillsTotal       int64                        `json:"kills_total"`
	KillsUncredited  int64                        `json:"kills_uncredited"`
	Defeated         [parameter.MaxPlayers]bool   `json:"defeated"`
	DownSince        [parameter.MaxPlayers]uint64 `json:"down_since"`
	DefeatResetTick  uint64                       `json:"defeat_reset_tick"`
	DamageMultiplier int64                        `json:"damage_multiplier"`
}

// SaveShared carries shared progression (D-19).
func (s *MetaSystem) SaveShared() ([]byte, error) {
	snap := metaSnapshot{
		KillsTotal:       s.statKillsTotal.Load(),
		KillsUncredited:  s.statKillsUncredited.Load(),
		Defeated:         s.defeated,
		DownSince:        s.downSince,
		DefeatResetTick:  s.defeatResetTick,
		DamageMultiplier: s.damageMultiplier,
	}
	for i, kills := range s.statKills {
		if kills != nil {
			snap.Kills[i] = kills.Load()
		}
	}
	return json.Marshal(snap)
}

// LoadShared installs captured progression and republishes what derives from it.
func (s *MetaSystem) LoadShared(data []byte) error {
	var snap metaSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return fmt.Errorf("meta: %w", err)
	}
	for i, kills := range s.statKills {
		if kills != nil {
			kills.Store(snap.Kills[i])
		}
	}
	s.statKillsTotal.Store(snap.KillsTotal)
	s.statKillsUncredited.Store(snap.KillsUncredited)
	s.defeated = snap.Defeated
	s.downSince = snap.DownSince
	s.defeatResetTick = snap.DefeatResetTick
	s.publishDefeatState()
	s.setDamageMultiplier(snap.DamageMultiplier)
	return nil
}

// resetKills zeroes every species counter for a new game
func (s *MetaSystem) resetKills() {
	for _, kills := range s.statKills {
		if kills != nil {
			kills.Store(0)
		}
	}
	s.statKillsTotal.Store(0)
	s.statKillsUncredited.Store(0)
}

// Reset rebuilds the world and closed roster before state and FSM scheduling;
// purge additionally clears operator state, and wait holds the new game for its
// player's press.
func (s *MetaSystem) handleGameReset(purge, wait bool) {
	// 1. Pause and stop audio
	s.ctx.PauseForInput()

	// 2. Synchronous World Cleanup
	// Already inside world.RunSafe from main -> DispatchEventsImmediately
	var roster []engine.CursorRosterEntry
	for i := range parameter.MaxPlayers {
		e := s.world.Resources.Player.Slot(uint8(i))
		if c, ok := s.world.Components.Cursor.GetComponent(e); ok {
			entry := engine.CursorRosterEntry{Slot: c.Slot, Control: c.Control, PeerID: c.PeerID, Holder: c.Holder, Bot: c.Bot, Key: c.Key, Name: c.Name}
			if w, away := s.world.Components.Wraith.GetComponent(e); away {
				entry.Wraith, entry.Waited = true, w.Waited
			}
			roster = append(roster, entry)
		}
	}
	s.world.Resources.Player.PrepareRestore(roster)
	s.ctx.World.Clear()

	// 3. GameState reset (counters, NextID → 1)
	s.ctx.State.Reset()
	s.resetKills()

	// 4. Journal run advances with the tick counter it re-bases; both are world-lock state,
	// so no producer can observe one without the other
	run := s.world.Resources.Event.Queue.NextRun()
	s.ctx.Log.SetRun(run)

	// 5. Config reset (map dimensions to viewport). Every participant applies a reset
	// from one artifact, so its bounds are no function of this terminal: while the
	// map is not this instance's to derive (D-14) the session's carry across it, and
	// only a run that owns them returns them to its viewport, at the scenario's floor.
	config := s.ctx.World.Resources.Config
	if s.ctx.World.MapSizeLocal() {
		config.MapWidth, config.MapHeight = config.FloorMapSize(config.ViewportWidth, config.ViewportHeight)
	}
	config.CameraX = 0
	config.CameraY = 0
	config.CropOnResize = true

	// Crop and the roster are both rebuilt above, and map_locked derives from
	// them; without this the last resize's verdict outlives the session
	s.ctx.PublishMapLock()

	// Grid tracks map dimensions; one sized to the last map would outlive it
	s.ctx.World.Positions.Resize(config.MapWidth, config.MapHeight)

	// 6. Release the scenario's captured keys and clear the status. The play mode and
	// the operator's, with its lines and overlay, outlive the reset, so a command line
	// stays open across resets that keep coming. The FSM reset below spawns the cursor.
	s.ctx.KeyCapture.Set("", 0, false, false)
	s.ctx.ClearStatusMessage()

	// 7. Cancel pending step requests; the rate survives a plain reset
	s.ctx.TimeCtl.CancelBreak()

	// 8. The new game stands at its first tick until the press, which the scheduler's
	//    unpause leaves alone: it ends a pause, not a hold
	if wait {
		s.ctx.HoldAs(engine.HoldStart)
	}

	// 9. Signal FSM reset - Non-blocking

	// On return from this function main releases the world lock and scheduler acquires it for reset
	select {
	case s.ctx.ResetChan <- struct{}{}:
	default:
	}

	// 10. Purge operator session state; last, so it wins over anything reset restored
	if purge {
		s.ctx.ResetSessionState()
		s.world.Log().Info("app", "msg", "session purged")
	}
}

// handleMessageRequest displays a message in status bar. An announcement is the
// server's to post (handleAnnounce) and holds the line from all else, so a scenario
// that names one posts an alert.
func (s *MetaSystem) handleMessageRequest(payload *event.MetaStatusMessagePayload) {
	kind := payload.Kind
	if kind == parameter.StatusAnnounce {
		kind = parameter.StatusAlert
	}
	s.ctx.SetStatusMessage(payload.Message, kind)
}

// handleAnnounce shows what the session's server told everyone in it. The line
// crossed a link, so it is held to what prints and to SessionAnnounceMax.
func (s *MetaSystem) handleAnnounce(text string) {
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, text)
	for len(text) > parameter.SessionAnnounceMax {
		_, size := utf8.DecodeLastRuneInString(text)
		text = text[:len(text)-size]
	}
	if text != "" {
		s.ctx.SetStatusMessage(text, parameter.StatusAnnounce)
	}
}

// handleMapSetup reconfigures map dimensions and clears entities
func (s *MetaSystem) handleMapSetup(payload *event.MapSetupPayload) {
	width := payload.Width
	height := payload.Height
	cropOnResize := payload.CropOnResize

	// Zero dimensions = reset to viewport with crop enabled. A map script runs
	// identically on every participant, so under a locked map the viewport is the
	// one input it must not read: the current bounds stand instead, which is the
	// value every instance agrees on (D-14).
	if width <= 0 || height <= 0 {
		config := s.world.Resources.Config
		width, height = config.MapWidth, config.MapHeight
		if s.world.MapSizeLocal() {
			width, height = config.ViewportWidth, config.ViewportHeight
		}
		cropOnResize = true
	}

	s.world.SetupMap(width, height, payload.ClearEntities, cropOnResize, payload.PreserveLoot)
	// Encounter transitions preserve defeat; a reset clears it before rearming.
	if payload.ClearEntities && !payload.PreserveLoot {
		s.defeated = [parameter.MaxPlayers]bool{}
		s.downSince = [parameter.MaxPlayers]uint64{}
		// Reports already in flight describe the previous attempt.
		s.defeatResetTick = s.world.Resources.Game.State.GetGameTicks() + 1
		s.publishDefeatState()
	}
}

// Only this handler writes terminal geometry. Refuse an empty game area so
// recorded geometry and the world cannot diverge.
func (s *MetaSystem) handleScreenResize(p *event.ScreenResizePayload) {
	if !engine.ViewportFits(p.Width, p.Height) {
		return
	}
	if p.Width == s.ctx.Width && p.Height == s.ctx.Height {
		return
	}
	s.ctx.Width = p.Width
	s.ctx.Height = p.Height
	s.ctx.HandleResizeLocked()
}

// handleTelemetryRequest shows the telemetry overlay narrowed by the operator's
// filter, pinned groups first
func (s *MetaSystem) handleTelemetryRequest() {
	reg := s.world.Resources.Status
	views := reg.VisibleViews()
	pins := s.ctx.OverlayPins()
	terms := strings.Fields(strings.ToLower(s.ctx.OverlayFilter()))

	content := &core.OverlayContent{
		Title: "TELEMETRY",
		Items: make([]core.OverlayItem, 0, len(views)),
	}

	// Pinned groups lead in pin order; the rest keep the registry's sorted order
	for _, key := range pins {
		if v, ok := reg.GroupView(key); ok && v.Visible() && groupMatches(v, terms) {
			content.Items = append(content.Items, telemetryCard(v, true))
		}
	}
	for i := range views {
		if slices.Contains(pins, views[i].Name()) || !groupMatches(views[i], terms) {
			continue
		}
		content.Items = append(content.Items, telemetryCard(views[i], false))
	}
	if len(terms) > 0 {
		content.Title = fmt.Sprintf("TELEMETRY %d/%d", len(content.Items), len(views))
	}

	s.ctx.SetOverlayContent(content)
}

// groupMatches reports whether every term occurs in the group name or in one of
// its metric names
func groupMatches(v status.GroupView, terms []string) bool {
	for _, term := range terms {
		found := strings.Contains(v.Name(), term)
		for i := 0; !found && i < v.Len(); i++ {
			found = strings.Contains(v.MetricName(i), term)
		}
		if !found {
			return false
		}
	}
	return true
}

// telemetryCard projects one metric group into an overlay card
func telemetryCard(v status.GroupView, pinned bool) core.OverlayCard {
	entries := make([]core.CardEntry, v.Len())
	for i := range entries {
		entries[i] = core.CardEntry{Key: v.MetricName(i), Value: v.Value(i)}
	}
	return core.OverlayCard{
		Key:     v.Name(),
		Title:   strings.ToUpper(strings.ReplaceAll(v.Name(), ".", " ")),
		Entries: entries,
		Pinned:  pinned,
	}
}

// handleDebugRequest shows the profiler report: its state, the phase and process
// groups, and every timed module ranked by its share of the last window
func (s *MetaSystem) handleDebugRequest() {
	p := s.world.Resources.Prof
	content := &core.OverlayContent{Title: "DEBUG", Layout: core.OverlayLayoutDoc}
	section := func(key, title string, entries []core.CardEntry) {
		content.Items = append(content.Items, core.OverlayCard{Key: key, Title: title, Entries: entries})
	}

	if !p.Profiling() {
		section("profiler", "PROFILER", []core.CardEntry{
			{Key: "off", Value: ":d prof on times every system, event handler and renderer and pins the prof cards to the HUD"},
			{Key: "captures", Value: ":d cpu, :d heap and :d trace write pprof and trace files beside the logs"},
		})
		s.ctx.SetOverlayContent(content)
		return
	}

	for _, g := range [...]struct{ key, title string }{{"prof", "PHASES"}, {"proc", "PROCESS"}} {
		if v, ok := s.world.Resources.Status.GroupView(g.key); ok {
			section(g.key, g.title, telemetryCard(v, false).Entries)
		}
	}
	report := p.Report()
	modules := make([]core.CardEntry, 0, len(report))
	for _, m := range report {
		modules = append(modules, core.CardEntry{Key: m.Label, Value: m.Detail()})
	}
	if len(modules) == 0 {
		modules = append(modules, core.CardEntry{Key: "collecting", Value: "the first window closes after a second of play"})
	}
	section("modules", "MODULES BY SHARE OF THE LAST SECOND OF PLAY", modules)
	s.ctx.SetOverlayContent(content)
}

// handleHelpRequest projects the help topics against the active key bindings
func (s *MetaSystem) handleHelpRequest() {
	topics := help.Topics(s.ctx.KeyTable)

	content := &core.OverlayContent{
		Title:  core.OverlayHelpTitle,
		Layout: core.OverlayLayoutDoc,
		Items:  make([]core.OverlayItem, 0, len(topics)),
	}

	for _, t := range topics {
		entries := make([]core.CardEntry, len(t.Entries))
		for i, e := range t.Entries {
			entries[i] = core.CardEntry{Key: e.Keys, Value: e.Desc}
		}
		content.Items = append(content.Items, core.OverlayCard{
			Key: t.Key, Title: t.Title, Entries: entries,
		})
	}

	s.ctx.SetOverlayContent(content)
}

// === About ===

// handleAboutRequest shows the about overlay: the game as lixen.com describes it, and
// this build as -version and a refusal name it, with the Go that compiled it
func (s *MetaSystem) handleAboutRequest() {
	content := &core.OverlayContent{
		Title:  "ABOUT",
		Layout: core.OverlayLayoutAbout,
	}

	content.Items = append(content.Items, core.OverlayCard{
		Title: "ViF",
		Entries: []core.CardEntry{
			{Key: "desc", Value: "A real-time roguelike typing shooter, solo or multiplayer, on an HFSM-driven ECS engine of its own, played with vi-style motions on a keyboard, a mouse or a phone's touchscreen. Made with love for Go, terminal, and games."},
			{Key: "version", Value: asset.Build()},
			{Key: "go", Value: strings.TrimPrefix(runtime.Version(), "go")},
			{Key: "plays on", Value: "a terminal, a desktop window, Android, a browser"},
			{Key: "source", Value: "github.com/lixenwraith/vif"},
			{Key: "website", Value: "lixen.com/vif"},
			{Key: "author", Value: "Lixen Wraith"},
			{Key: "license", Value: "BSD-3-Clause"},
			// The file's name first: the window cuts a value at its column
			{Key: "notices", Value: "NOTICES, with this build"},
		},
	})

	s.ctx.SetOverlayContent(content)
}

// === Pause ===

// handlePauseRequest applies pause to game state and clock, then announces
// the change; each system applies it to its own domain (audio → AudioSystem)
func (s *MetaSystem) handlePauseRequest(paused bool) {
	if paused && !s.world.Session().Pausable() {
		s.ctx.SetStatusMessage("Pause is unavailable in a live session", parameter.StatusError)
		return
	}
	if !s.ctx.TimeCtl.SetPaused(paused) {
		return
	}
	s.ctx.PushLocalOrigin(event.EventGamePauseChanged, &event.GamePausePayload{Paused: s.ctx.TimeCtl.IsPaused()}, event.OriginDevice)
}

// handleHoldRequest starts or ends a hold. The start crosses, so a live session's
// participants all stop after one agreed tick, and a solo run, where nothing
// crosses, holds at once; one the session asks for is the freeze its host's loss
// takes, held here at once. The end is this instance's own: a guest's comes with
// the host's next tick.
func (s *MetaSystem) handleHoldRequest(held, session bool) {
	if !held {
		start := s.ctx.TimeCtl.Holds(engine.HoldStart)
		if s.ctx.Hold(false) {
			if !start {
				s.ctx.SetStatusMessage("Resumed", parameter.StatusNotice)
			}
			return
		}
		// An end asked while the hold it ends is still crossing applies as it lands.
		s.endsAtLanding = s.holdUntil != 0 && !s.ctx.TimeCtl.Held()
		return
	}
	if session {
		s.ctx.HoldAs(engine.HoldFreeze)
		return
	}
	s.endsAtLanding = false
	tick := s.world.Resources.Game.State.GetGameTicks()
	if s.ctx.TimeCtl.Held() || tick < s.holdUntil {
		return
	}
	s.holdUntil = tick + parameter.NetworkApplyHorizonTicks
	s.ctx.PushCrossing(event.EventGameHold, nil)
}

// handleHold applies a hold at the tick it crossed for; byHost is a hold another
// participant crossed, which only a live session's host may.
func (s *MetaSystem) handleHold(byHost bool) {
	s.holdUntil = 0
	if !s.ctx.Hold(true) {
		return
	}
	if s.endsAtLanding {
		// Ended before it landed: the hold stands for this tick alone, as the host's
		// next :pause would end it, and every guest resumes on the epoch that follows.
		s.endsAtLanding = false
		s.ctx.Hold(false)
		s.ctx.SetStatusMessage("Resumed", parameter.StatusNotice)
		return
	}
	if byHost {
		s.ctx.SetStatusMessage("Paused by the host", parameter.StatusNotice)
		return
	}
	s.ctx.SetStatusMessage("Paused", parameter.StatusNotice)
}

// handleSpeedRequest sets the time scale; a nil or non-positive payload restores
// real time. A live session's rate is its host's, which crosses so every
// participant changes it at one tick; the command refuses a guest's.
func (s *MetaSystem) handleSpeedRequest(p *event.GameSpeedPayload) {
	scale := engine.ScaleNormal
	if p != nil && p.Num > 0 && p.Den > 0 {
		scale = engine.TimeScale{Num: p.Num, Den: p.Den}
	}
	switch session := s.world.Session(); {
	case !session.Live:
		s.setScale(scale)
	case session.Coordinator():
		s.ctx.PushCrossing(event.EventGameSpeed, &event.GameSpeedPayload{Num: scale.Num, Den: scale.Den})
	}
}

// handleSpeed sets the rate a live session's host crossed, at the tick it crossed
// for; byHost is a rate another participant crossed. Only a ladder rate is taken.
func (s *MetaSystem) handleSpeed(scale engine.TimeScale, byHost bool) {
	if !slices.Contains(engine.ScaleLadder, scale) || !s.setScale(scale) || !byHost {
		return
	}
	s.ctx.SetStatusMessage("The host set the speed to "+scale.String()+"x", parameter.StatusNotice)
}

// setScale applies the rate through its single owner and announces it, reporting
// whether anything changed.
func (s *MetaSystem) setScale(scale engine.TimeScale) bool {
	if s.ctx.TimeCtl.Scale() == scale && s.ctx.TimeCtl.Armed() == nil {
		return false
	}
	s.ctx.TimeCtl.SetScale(scale)
	s.world.Log().Info("app", "msg", "time scale changed", "scale", scale.String())
	s.ctx.PushLocal(event.EventGameSpeedChanged, &event.GameSpeedPayload{Num: scale.Num, Den: scale.Den})
	return true
}

// handleStepRequest arms a tick allowance or a run-until breakpoint; pause and
// rate move through their single owner here
func (s *MetaSystem) handleStepRequest(p *event.GameStepPayload) {
	if s.world.Session().Live {
		s.ctx.SetStatusMessage("Step control is unavailable in a live session", parameter.StatusError)
		return
	}
	if p == nil || p.Off {
		s.handleSpeedRequest(nil) // restores 1x and disarms
		return
	}
	// A step moves a held run on, from the pause or at the rate it asks for
	s.ctx.Hold(false)

	if p.Ticks > 0 {
		n := min(p.Ticks, int64(parameter.StepBurstMax))
		s.handlePauseRequest(true)
		s.ctx.TimeCtl.StepTicks(n)
		s.world.Log().Info("app", "msg", "steps granted", "ticks", n)
		return
	}

	cur := s.ctx.TimeCtl.Scale()
	run := cur
	if p.Num > 0 && p.Den > 0 {
		run = engine.TimeScale{Num: p.Num, Den: p.Den}
	}

	bs := &engine.BreakState{
		Restore: cur,
		Pause:   p.Pause,
		Expiry:  s.world.Resources.Game.State.GetGameTicks() + parameter.StepRunMaxTicks,
	}

	switch strings.ToLower(p.Mode) {
	case "fsm":
		bs.Mode = engine.StepFSM
		bs.Region = p.Region
		bs.Label = "fsm:" + regionLabel(p.Region)
	case "event", "ev":
		et, ok := event.GetEventType(p.Event)
		if !ok || et == event.EventNone {
			s.ctx.SetStatusMessage("Unknown event: "+p.Event, parameter.StatusError)
			return
		}
		bs.Mode = engine.StepEvent
		bs.Event = et
		bs.Label = "ev:" + strings.TrimPrefix(event.GetEventName(et), "Event")
	default:
		return
	}
	if bs.Pause {
		bs.Label += "!"
	}
	s.ctx.TimeCtl.Arm(bs, run)
	s.world.Log().Info("app", "msg", "break armed", "on", bs.Label, "scale", run.String(), "expiry", bs.Expiry)
	s.ctx.SetStatusMessage("Run until "+bs.Label, parameter.StatusNotice)
}

// regionLabel renders an empty region filter as the wildcard it is
func regionLabel(r string) string {
	if r == "" {
		return "any"
	}
	return r
}
