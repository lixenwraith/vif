package system

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
)

// GoldSystem manages the gold sequence mechanic autonomously
type GoldSystem struct {
	world *engine.World

	rng *vmath.FastRand

	// Internal state; the sequence's deadline rides its header's timer
	headerEntity core.Entity                         // Phantom Head
	contrib      [parameter.MaxPlayers]time.Duration // Work per roster slot, a typed member a whole glyph's: who completion credits
	active       bool

	// An installed sequence this instance never spawned has no timer splash:
	// spawnGold raises it and an install replaces state without replaying it (D-6)
	splashDue bool

	// Footprint clearing collector
	sweep cellSweep

	// A lane walk's draws, seeded for each walk from one drawn ahead, and its cells
	walk vmath.FastRand
	lane []vmath.Point

	// Cached metric pointers
	statActive        *atomic.Bool
	stateHeaderEntity *atomic.Int64
	statTimer         *atomic.Int64
	statSpawnFailures *atomic.Int64
	rejects           rejectionTelemetry

	toggle
}

// NewGoldSystem creates a new gold sequence system
func NewGoldSystem(world *engine.World) engine.System {
	s := &GoldSystem{
		world: world,
	}

	s.statActive = s.world.Resources.Status.Bools.Get("gold.active")
	s.stateHeaderEntity = s.world.Resources.Status.Ints.Get("gold.header_entity")
	s.statTimer = s.world.Resources.Status.Ints.Get("gold.timer")
	s.statSpawnFailures = s.world.Resources.Status.Ints.Get("gold.spawn_failures")
	s.rejects = newRejectionTelemetry(s.world.Resources.Status, "gold")

	return s
}

// Init resets session state for new game
func (s *GoldSystem) Init() {
	s.active = false
	s.rng = s.world.Rand(core.DomainShared, s.Name())
	s.headerEntity = 0
	s.contrib = [parameter.MaxPlayers]time.Duration{}
	s.splashDue = false
	s.statActive.Store(false)
	s.stateHeaderEntity.Store(0)
	s.statTimer.Store(0)
	s.statSpawnFailures.Store(0)
	s.rejects.Reset()
	s.enabled = true
}

// Name returns system's name
func (s *GoldSystem) Name() string {
	return "gold"
}

// Priority returns the system's priority
func (s *GoldSystem) Priority() int {
	return parameter.PriorityGold
}

// EventTypes returns the event types GoldSystem handles
func (s *GoldSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventGoldSpawnRequest,
		event.EventGoldCancel,
		event.EventGoldJumpRequest,
		event.EventGoldPickup,
		event.EventCompositeMemberDestroyed,
		event.EventCompositeIntegrityBreach,
		event.EventMetaSystemCommandRequest,
	}
}

// HandleEvent processes gold events
func (s *GoldSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
	}

	if !s.enabled {
		if ev.Type != event.EventMetaSystemCommandRequest {
			s.rejects.disabled.Add(1)
		}
		return
	}

	switch ev.Type {
	case event.EventGoldCancel:
		s.cancelGold()

	case event.EventGoldJumpRequest:
		if payload, ok := ev.Payload.(*event.GoldJumpRequestPayload); ok {
			if cursor := s.world.ResolveCursor(payload.Entity); cursor != 0 {
				s.handleJumpRequest(cursor)
			} else {
				s.rejects.cursor.Add(1)
			}
		}

	case event.EventGoldSpawnRequest:
		var lay event.GoldSpawnRequestPayload
		if payload, ok := ev.Payload.(*event.GoldSpawnRequestPayload); ok && payload != nil {
			lay = *payload
		}
		switch {
		case s.active:
			// A region taking over a running sequence adopts it instead of a new one
			s.announceRunning()
		case !s.spawnGold(lay.CellWidth, lay.CellHeight):
			s.statSpawnFailures.Add(1)
			s.world.PushEvent(event.EventGoldSpawnFailed, nil)
		}

	case event.EventGoldPickup:
		if payload, ok := ev.Payload.(*event.GoldPickupPayload); ok {
			s.handlePickup(payload)
		}

	case event.EventCompositeMemberDestroyed:
		if payload, ok := ev.Payload.(*event.CompositeMemberDestroyedPayload); ok {
			if payload.HeaderEntity != s.headerEntity {
				return
			}
			s.recordContribution(payload.Entity, parameter.GoldPickupTime)
			// Counted as it applies: its producer could not count what else took
			// members inside the lead
			if s.living(payload.MemberEntity) == 0 {
				s.handleGoldComplete()
			}
		}

	case event.EventCompositeIntegrityBreach:
		if payload, ok := ev.Payload.(*event.CompositeIntegrityBreachPayload); ok {
			if payload.HeaderEntity == s.headerEntity {
				// Gold: any external member loss = full destruction
				s.handleGoldDestroyed()
			}
		}
	}
}

// Update runs the gold sequence system logic
func (s *GoldSystem) Update() {
	if !s.enabled {
		return
	}

	s.statActive.Store(s.active)
	if !s.active {
		s.statTimer.Store(0)
		s.splashDue = false
		return
	}

	timer, timed := s.world.Components.Timer.GetPtr(s.headerEntity)
	var remaining time.Duration
	if timed {
		remaining = timer.Slots[component.TimerDeadline].Remaining
	}
	s.statTimer.Store(int64(remaining))
	s.stateHeaderEntity.Store(int64(s.headerEntity))
	if s.splashDue {
		s.splashDue = false
		s.requestTimerSplash(remaining)
	}

	// Integrity ends through a breach. A header gone with no pass to report one, a
	// map cleared or cut under it, is breached here; one the composite emptied this
	// tick has its breach ahead of this. A live one without its deadline has no
	// time left
	switch {
	case !s.world.Components.Header.HasEntity(s.headerEntity):
		s.world.PushEvent(event.EventCompositeIntegrityBreach, &event.CompositeIntegrityBreachPayload{
			HeaderEntity: s.headerEntity, Behavior: component.BehaviorGold,
		})
	case !timed || timer.Expired(component.TimerDeadline):
		s.handleGoldTimeout()
	}
}

// handleJumpRequest jumps one cursor to the first living member of the gold sequence.
func (s *GoldSystem) handleJumpRequest(cursorEntity core.Entity) {
	if !s.active || s.headerEntity == 0 {
		return
	}

	// 1. Find target position (First living member)
	header, ok := s.world.Components.Header.GetPtr(s.headerEntity)
	if !ok {
		return
	}

	var targetEntity core.Entity
	for _, m := range header.MemberEntries {
		if m.Entity != 0 {
			targetEntity = m.Entity
			break
		}
	}

	if targetEntity == 0 {
		// No living members, should rely on update loop to clean up, but exit here
		return
	}

	targetPos, ok := s.world.Positions.GetPosition(targetEntity)
	if !ok {
		return
	}

	// 2. Move Cursor
	s.world.PushEvent(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{
		Entity: cursorEntity,
		X:      targetPos.X,
		Y:      targetPos.Y,
	})

	// 3. Pay Energy Cost (spend, non-convergent)
	s.world.PushLocal(event.EventEnergyAddRequest, &event.EnergyAddPayload{
		Entity:     cursorEntity,
		Delta:      parameter.GoldJumpCostPercent,
		Percentage: true,
		Type:       component.EnergyDeltaSpend,
	})
}

// spawnGold creates a new gold sequence: along the middles of a maze's open
// blocks when the request names its cells, on a free row otherwise
func (s *GoldSystem) spawnGold(cellWidth, cellHeight int) bool {
	// Generate random 10-character sequence
	sequence := make([]rune, parameter.GoldSequenceLength)
	for i := range parameter.GoldSequenceLength {
		sequence[i] = parameter.AlphanumericRunes[s.rng.Intn(len(parameter.AlphanumericRunes))]
	}

	// Find the cells to lay it on, in typing order
	var cells []vmath.Point
	if cellWidth > 0 && cellHeight > 0 {
		cells = s.findLane(cellWidth, cellHeight, parameter.GoldSequenceLength)
	} else if x, y := s.findValidPosition(parameter.GoldSequenceLength); x >= 0 && y >= 0 {
		cells = s.lane[:0]
		for i := range parameter.GoldSequenceLength {
			cells = append(cells, vmath.Point{X: x + i, Y: y})
		}
		s.lane = cells
	}
	if len(cells) == 0 {
		return false
	}
	x, y := cells[0].X, cells[0].Y

	// 1. Create Phantom Head entity (NO position yet)
	headerEntity := s.world.CreateEntity(core.DomainShared)

	// 2. Create member entities, and commit their positions as one batch (anchor
	// NOT in grid - no collision at x,y)
	members := make([]component.MemberEntry, 0, len(cells))
	batch := s.world.Positions.BeginBatch(len(cells))
	for _, cell := range cells {
		entity := s.world.CreateEntity(core.DomainShared)
		members = append(members, component.MemberEntry{Entity: entity, OffsetX: cell.X - x, OffsetY: cell.Y - y})
		batch.Add(entity, component.PositionComponent{X: cell.X, Y: cell.Y})
	}
	if err := batch.CommitShared(); err != nil {
		for _, m := range members {
			s.world.DestroyEntity(m.Entity)
		}
		s.world.DestroyEntity(headerEntity)
		return false
	}

	// 3. Clear the footprint of this instance's own occupants, then set the
	// Phantom Head position AFTER batch success
	s.clearGoldSpawnArea(cells)
	s.world.Positions.SetPosition(headerEntity, component.PositionComponent{X: x, Y: y})
	s.world.Components.Protection.SetComponent(headerEntity, component.ProtectionComponent{
		Mask: component.ProtectAll ^ component.ProtectFromDeath,
	})

	// 4. Set components to members
	for i, m := range members {
		// Typing target
		s.world.Components.Glyph.SetComponent(m.Entity, component.GlyphComponent{
			Rune:  sequence[i],
			Type:  component.GlyphGold,
			Level: component.GlyphBright,
		})

		// Composite membership
		s.world.Components.Member.SetComponent(m.Entity, component.MemberComponent{
			HeaderEntity: headerEntity,
		})
		s.world.Components.Gold.SetComponent(m.Entity, component.GoldComponent{Left: parameter.GoldPickupTime})

		// Protect gold entities from particles and explicit deletion.
		s.world.Components.Protection.SetComponent(m.Entity, component.ProtectionComponent{
			Mask: component.ProtectFromDelete | component.ProtectFromParticle,
		})
	}

	// 5. Create composite header, its members in typing order
	s.world.Components.Header.SetComponent(headerEntity, component.HeaderComponent{
		Behavior:      component.BehaviorGold,
		Type:          component.CompositeTypeContainer,
		MemberEntries: members,
	})

	// 6. Activate internal state
	s.active = true
	s.headerEntity = headerEntity
	armTimer(s.world, headerEntity, component.TimerDeadline, parameter.GoldDuration)

	// Emit spawn event
	s.world.PushEvent(event.EventGoldSpawned, &event.GoldSpawnedPayload{
		HeaderEntity: headerEntity,
		Length:       parameter.GoldSequenceLength,
		Duration:     parameter.GoldDuration,
	})
	s.splashDue = false
	s.requestTimerSplash(parameter.GoldDuration)

	return true
}

// announceRunning answers a spawn request with the running sequence and its time left
func (s *GoldSystem) announceRunning() {
	var remaining time.Duration
	if timer, ok := s.world.Components.Timer.GetPtr(s.headerEntity); ok {
		remaining = timer.Slots[component.TimerDeadline].Remaining
	}
	s.world.PushEvent(event.EventGoldSpawned, &event.GoldSpawnedPayload{
		HeaderEntity: s.headerEntity,
		Length:       parameter.GoldSequenceLength,
		Duration:     remaining,
	})
}

// clearGoldSpawnArea empties the sequence footprint of player-domain occupants.
// The cells are shared geometry claimed by a shared spawn (D-12), and each
// participant's own glyphs, drains and nuggets sit in them differently; leaving
// them there is a per-instance difference inside a replicated footprint. Shared
// occupancy stays CommitShared's to refuse.
func (s *GoldSystem) clearGoldSpawnArea(cells []vmath.Point) {
	s.sweep.reset()
	for _, cell := range cells {
		s.sweep.collect(s.world, cell.X, cell.Y, func(e core.Entity) bool {
			return e.Domain() == core.DomainPlayer && speciesClearable(s.world, e, nil, nil)
		})
	}
	s.sweep.destroy(s.world)
}

// requestTimerSplash raises the countdown anchored to the sequence header. It dies
// with its anchor, or with the install that replaces the header (LoadShared).
func (s *GoldSystem) requestTimerSplash(remaining time.Duration) {
	// The countdown keeps clear of the box the sequence stands in, about its header
	left, right, top, bottom := 0, 1, 0, 1
	if header, ok := s.world.Components.Header.GetPtr(s.headerEntity); ok {
		for _, m := range header.MemberEntries {
			left, right = max(left, -m.OffsetX), max(right, m.OffsetX+1)
			top, bottom = max(top, -m.OffsetY), max(bottom, m.OffsetY+1)
		}
	}
	s.world.PushLocal(event.EventSplashTimerRequest, &event.SplashTimerRequestPayload{
		AnchorEntity: s.headerEntity,
		Color:        visual.RgbSplashWhite,
		Effect:       component.SplashPickup,
		MarginLeft:   left,
		MarginRight:  right,
		MarginTop:    top,
		MarginBottom: bottom,
		Duration:     remaining,
	})
}

// recordContribution tallies work on the sequence against its cursor's roster slot
func (s *GoldSystem) recordContribution(cursor core.Entity, work time.Duration) {
	if slot, ok := s.world.CursorSlot(cursor); ok && int(slot) < parameter.MaxPlayers {
		s.contrib[slot] += work
	}
}

// handlePickup takes a cursor's tick of work off the time left of each member it
// names that is this sequence's here, and ends a member it leaves none. The work is
// held to a tick's, and sums whatever order two cursors' crossings apply in (D-3).
func (s *GoldSystem) handlePickup(p *event.GoldPickupPayload) {
	cursor := s.world.ResolveCursor(p.Entity)
	if !s.active || p.HeaderEntity != s.headerEntity || len(p.Members) == 0 {
		return
	}
	if cursor == 0 {
		s.rejects.cursor.Add(1)
		return
	}
	work := min(p.Work, s.world.Resources.Time.DeltaTime/time.Duration(len(p.Members)))
	for _, m := range p.Members {
		member, ok := s.world.Components.Member.GetComponent(m)
		gold, live := s.world.Components.Gold.GetPtr(m)
		if !ok || !live || member.HeaderEntity != s.headerEntity || gold.Left <= 0 || work <= 0 {
			continue
		}
		done := min(work, gold.Left)
		gold.Left -= done
		s.recordContribution(cursor, done)
		if gold.Left > 0 {
			continue
		}
		s.flashPicked(m)
		// No typist: the work is already tallied
		s.world.PushEvent(event.EventCompositeMemberDestroyed, &event.CompositeMemberDestroyedPayload{
			HeaderEntity: s.headerEntity,
			MemberEntity: m,
		})
	}
}

// living counts the sequence's members with time left, but for one
func (s *GoldSystem) living(but core.Entity) int {
	header, ok := s.world.Components.Header.GetPtr(s.headerEntity)
	if !ok {
		return 0
	}
	n := 0
	for _, m := range header.MemberEntries {
		if g, ok := s.world.Components.Gold.GetPtr(m.Entity); ok && m.Entity != but && g.Left > 0 {
			n++
		}
	}
	return n
}

// flashPicked lights a member a shield picked up where it stood, on this instance
func (s *GoldSystem) flashPicked(member core.Entity) {
	pos, ok := s.world.Positions.GetPosition(member)
	glyph, drawn := s.world.Components.Glyph.GetPtr(member)
	if !ok || !drawn {
		return
	}
	cells := event.EffectBatchPool.Acquire()
	cells.Entries = append(cells.Entries, component.EffectCell{X: pos.X, Y: pos.Y, Rune: glyph.Rune, Fg: visual.RgbGlyphGold})
	s.world.PushLocal(event.EventFlashSpawnBatchRequest, cells)
}

// handleGoldComplete processes successful gold sequence completion
func (s *GoldSystem) handleGoldComplete() {
	if !s.active {
		return
	}

	headerEntity := s.headerEntity

	// One completion for each cursor that did any of the work, in slot order, so
	// the FSM pays each; with none of them left on the roster, one naming nobody
	credited := 0
	for slot, work := range s.contrib {
		if cursor := s.world.Resources.Player.Slot(uint8(slot)); work > 0 && cursor != 0 {
			credited++
			s.world.PushEvent(event.EventGoldCompleted, &event.GoldCompletionPayload{
				HeaderEntity: headerEntity,
				Entity:       cursor,
			})
		}
	}
	if credited == 0 {
		s.world.PushEvent(event.EventGoldCompleted, &event.GoldCompletionPayload{HeaderEntity: headerEntity})
	}
	if pos, ok := s.world.Positions.GetPosition(headerEntity); ok {
		s.world.PushLocal(event.EventSoundRequest, &event.SoundRequestPayload{
			Name: parameter.SoundCoin, X: pos.X, Y: pos.Y, Placed: true,
		})
	}

	// Silent destruction - members already dead from typing
	s.world.PushEvent(event.EventCompositeDestroyRequest, &event.CompositeDestroyRequestPayload{
		HeaderEntity: headerEntity,
	})

	s.clearState()
}

// handleGoldTimeout processes gold sequence expiration
func (s *GoldSystem) handleGoldTimeout() {
	if !s.active {
		return
	}

	headerEntity := s.headerEntity

	s.world.PushEvent(event.EventGoldTimeout, &event.GoldCompletionPayload{
		HeaderEntity: headerEntity,
	})

	s.world.PushEvent(event.EventCompositeDestroyRequest, &event.CompositeDestroyRequestPayload{
		HeaderEntity: headerEntity,
	})

	s.clearState()
}

// handleGoldDestroyed processes external gold destruction
func (s *GoldSystem) handleGoldDestroyed() {
	if !s.active {
		return
	}

	headerEntity := s.headerEntity

	// Emit event for FSM
	s.world.PushEvent(event.EventGoldDestroyed, &event.GoldCompletionPayload{
		HeaderEntity: headerEntity,
	})

	// Request centralized destruction with flash effect
	s.world.PushEvent(event.EventCompositeDestroyRequest, &event.CompositeDestroyRequestPayload{
		HeaderEntity: headerEntity,
		Effect:       component.DeathFlash,
	})

	s.clearState()
}

// cancelGold handles explicit cancellation
func (s *GoldSystem) cancelGold() {
	if !s.active || s.headerEntity == 0 {
		return
	}

	s.world.PushEvent(event.EventCompositeDestroyRequest, &event.CompositeDestroyRequestPayload{
		HeaderEntity: s.headerEntity,
	})

	s.clearState()
}

// clearState resets gold tracking
func (s *GoldSystem) clearState() {
	s.active = false
	s.headerEntity = 0
	s.contrib = [parameter.MaxPlayers]time.Duration{}
	s.statActive.Store(false)
	s.statTimer.Store(0)
	s.stateHeaderEntity.Store(0)
}

// findValidPosition draws the left end of a free row of seqLength cells, off every
// cursor's rows and columns of spawn exclusion and clear of walls: -1, -1 for none
func (s *GoldSystem) findValidPosition(seqLength int) (int, int) {
	config := s.world.Resources.Config
	if s.world.Resources.Player.Count() == 0 {
		return -1, -1
	}

	var cells [parameter.GoldSpawnMaxAttempts]vmath.Point
	drawSpawnCells(s.rng, cells[:], 0, config.MapWidth, 0, config.MapHeight)

	for i := range cells {
		x, y := cells[i].X, cells[i].Y

		// Check if far enough from every cursor.
		nearCursor := false
		s.world.Components.Cursor.Each(func(e core.Entity, _ *component.CursorComponent) bool {
			cursorPos, ok := s.world.Positions.GetPosition(e)
			if ok && (math.Abs(float64(x-cursorPos.X)) <= parameter.CursorExclusionX ||
				math.Abs(float64(y-cursorPos.Y)) <= parameter.CursorExclusionY) {
				nearCursor = true
				return false
			}
			return true
		})
		if nearCursor {
			continue
		}

		// Check if sequence fits within game width
		if x+seqLength > config.MapWidth {
			continue
		}

		// A wall or a shared occupant under any cell refuses the row, a species' body
		// among them, so the next cell drawn is tried rather than the spawn failed
		overlaps := false
		for c := range seqLength {
			at := vmath.Point{X: x + c, Y: y}
			if s.world.Positions.IsBlocked(at, component.WallBlockParticle) || s.world.Positions.HasAnyEntityAt(at, position.ScopeShared) {
				overlaps = true
				break
			}
		}

		if !overlaps {
			return x, y
		}
	}

	return -1, -1
}

// findLane lays length cells along the middles of the open blocks a maze of
// cellWidth by cellHeight cells leaves, in typing order: nil when no walk from a
// drawn block holds them clear of every cursor. Its start cells and the seed of
// its walks are drawn before a wall or a cursor is read (D-8).
func (s *GoldSystem) findLane(cellWidth, cellHeight, length int) []vmath.Point {
	config := s.world.Resources.Config
	if s.world.Resources.Player.Count() == 0 {
		return nil
	}
	var starts [parameter.GoldSpawnMaxAttempts]vmath.Point
	drawSpawnCells(s.rng, starts[:], 0, config.MapWidth, 0, config.MapHeight)
	seed := s.rng.Next()

	cols, rows := config.MapWidth/cellWidth, config.MapHeight/cellHeight
	open := func(bx, by int) bool {
		block := vmath.Area{X: bx * cellWidth, Y: by * cellHeight, Width: cellWidth, Height: cellHeight}
		return bx >= 0 && bx < cols && by >= 0 && by < rows &&
			s.world.Positions.IsAreaFree(block, component.WallBlockSpawn) && !s.world.Positions.Devoured(block)
	}
	for i, start := range starts {
		bx, by := start.X/cellWidth, start.Y/cellHeight
		if !open(bx, by) {
			continue
		}
		// A line runs one way across and one way up or down: each pair in turn, and
		// of those that fit, one along a single row before one that turns or runs down
		s.walk.Reseed(vmath.MixChain(seed, uint64(i)))
		first := s.walk.Intn(4)
		var other []vmath.Point
		for k := range 4 {
			way := (first + k) % 4
			cells := s.walkLane(bx, by, 1-2*(way&1), 1-(way&2), cellWidth, cellHeight, length, open)
			if cells == nil || s.nearCursor(cells) {
				continue
			}
			if cells[0].Y == cells[length-1].Y {
				return cells
			}
			if other == nil {
				other = slices.Clone(cells)
			}
		}
		if other != nil {
			return other
		}
	}
	return nil
}

// walkLane walks open blocks from (bx, by), each step a block across by hx or a
// block down by vy, and returns length cells of the line through their middles,
// cut at a drawn place and read from its left end, or its top. It never turns
// back, so the line follows its corridor's bends without doubling up, and lies
// straight where no wall stands. The cells are its own until the next walk.
func (s *GoldSystem) walkLane(bx, by, hx, vy, cellWidth, cellHeight, length int, open func(bx, by int) bool) []vmath.Point {
	x, y := bx*cellWidth+cellWidth/2, by*cellHeight+cellHeight/2
	lane, across := s.lane[:0], true
	for steps := 0; len(lane) < length+cellWidth; steps++ {
		a, d := open(bx+hx, by), open(bx, by+vy)
		if !a && !d {
			break
		}
		// Where both ways are open it turns one time in three, and only round a
		// corner that stands: with the block between them open too it goes on
		step := a
		if a && d {
			step = across
			if !open(bx+hx, by+vy) {
				step = across != (s.walk.Intn(3) == 0)
				if steps == 0 {
					step = s.walk.Intn(2) == 0
				}
			}
		}
		if steps == 0 {
			// The line begins at the block's edge behind its first step
			for k := cellWidth / 2; step && k > 0; k-- {
				lane = append(lane, vmath.Point{X: x - hx*k, Y: y})
			}
			for k := cellHeight / 2; !step && k > 0; k-- {
				lane = append(lane, vmath.Point{X: x, Y: y - vy*k})
			}
			lane = append(lane, vmath.Point{X: x, Y: y})
		}
		n, dx, dy := cellHeight, 0, vy
		if step {
			n, dx, dy = cellWidth, hx, 0
			bx += hx
		} else {
			by += vy
		}
		for range n {
			x, y = x+dx, y+dy
			lane = append(lane, vmath.Point{X: x, Y: y})
		}
		across = step
	}
	// And ends at the edge ahead of its last, or lies across the one block it has
	if len(lane) == 0 {
		lane = append(lane, vmath.Point{X: x - hx*(cellWidth/2), Y: y})
		x -= hx * (cellWidth / 2)
		for range cellWidth - 1 {
			x += hx
			lane = append(lane, vmath.Point{X: x, Y: y})
		}
	} else {
		for k := 1; across && k <= cellWidth/2; k++ {
			lane = append(lane, vmath.Point{X: x + hx*k, Y: y})
		}
		for k := 1; !across && k <= cellHeight/2; k++ {
			lane = append(lane, vmath.Point{X: x, Y: y + vy*k})
		}
	}
	s.lane = lane
	if len(lane) < length {
		return nil
	}
	at := s.walk.Intn(len(lane) - length + 1)
	lane = lane[at : at+length]
	if head, tail := lane[0], lane[length-1]; head.X > tail.X || head.X == tail.X && head.Y > tail.Y {
		slices.Reverse(lane)
	}
	return lane
}

// nearCursor reports a cell within the spawn exclusion of a cursor, both ways
func (s *GoldSystem) nearCursor(cells []vmath.Point) (near bool) {
	s.world.Components.Cursor.Each(func(e core.Entity, _ *component.CursorComponent) bool {
		pos, ok := s.world.Positions.GetPosition(e)
		for _, c := range cells {
			if ok && vmath.IntAbs(c.X-pos.X) <= parameter.CursorExclusionX && vmath.IntAbs(c.Y-pos.Y) <= parameter.CursorExclusionY {
				near = true
			}
		}
		return !near
	})
	return near
}

// goldSnapshot is this system's D-19 record. The gold sequence is shared state
// that lives mostly outside the component stores: whether a sequence is
// running, which header it belongs to, and which participant has typed how much
// of it. Its deadline is the header's timer, which the stores carry.
type goldSnapshot struct {
	Active       bool                                `json:"active"`
	HeaderEntity core.Entity                         `json:"header_entity"`
	Contrib      [parameter.MaxPlayers]time.Duration `json:"contrib"`
}

// SaveShared carries the gold sequence's private state (D-19).
func (s *GoldSystem) SaveShared() ([]byte, error) {
	snap := goldSnapshot{
		Active:       s.active,
		HeaderEntity: s.headerEntity,
		Contrib:      s.contrib,
	}
	return json.Marshal(snap)
}

// LoadShared installs a captured sequence and republishes the cells derived from
// it; the store pass has already installed the header and its timer.
func (s *GoldSystem) LoadShared(data []byte) error {
	var snap goldSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return fmt.Errorf("gold: %w", err)
	}
	// A header this instance did not spawn arrived with the capture rather than
	// through spawnGold, so its timer splash was never raised here. The one it
	// replaces loses its timer: an install can hand that id to another composite,
	// which would otherwise keep the countdown alive.
	s.splashDue = snap.Active && snap.HeaderEntity != s.headerEntity
	if s.headerEntity != 0 && snap.HeaderEntity != s.headerEntity {
		s.world.PushLocal(event.EventSplashTimerCancel, &event.SplashTimerCancelPayload{AnchorEntity: s.headerEntity})
	}
	s.active = snap.Active
	s.headerEntity = snap.HeaderEntity
	s.contrib = snap.Contrib

	s.statActive.Store(s.active)
	s.stateHeaderEntity.Store(int64(s.headerEntity))
	s.statTimer.Store(0)
	if timer, ok := s.world.Components.Timer.GetPtr(s.headerEntity); ok && s.active {
		s.statTimer.Store(int64(timer.Slots[component.TimerDeadline].Remaining))
	}
	return nil
}

type goldLocal struct {
	goldSnapshot
	SplashDue bool `json:"splash_due"`
}

// SaveLocal carries the sequence as it stands, including the timer splash still
// owed, which LoadShared re-derives as a joiner would.
func (s *GoldSystem) SaveLocal() ([]byte, error) {
	return json.Marshal(goldLocal{goldSnapshot: goldSnapshot{Active: s.active,
		HeaderEntity: s.headerEntity, Contrib: s.contrib}, SplashDue: s.splashDue})
}

func (s *GoldSystem) LoadLocal(data []byte) error {
	var l goldLocal
	if err := json.Unmarshal(data, &l); err != nil {
		return fmt.Errorf("gold: %w", err)
	}
	s.headerEntity, s.contrib = l.HeaderEntity, l.Contrib
	s.active, s.splashDue = l.Active, l.SplashDue
	return nil
}
