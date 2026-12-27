package system

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/pattern"
	"github.com/lixenwraith/vif/pkg/cave"
	"github.com/lixenwraith/vif/pkg/maze"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
)

// WallSystem manages wall lifecycle, spawning, and entity displacement
type WallSystem struct {
	world *engine.World

	pendingPushChecks []vmath.Point
	cursors           []cursorCell // the roster's cursors as a push check found them

	pushCheckEveryTick bool

	// Maze layouts and cave seeds draw from a PCG outside RandResource, whose
	// position needs a D-19 snapshot
	genPCG *rand.PCG
	genRng *rand.Rand

	cave caveState
	// The cave's rock as last laid, and the map it was laid across
	rockCols []engine.RockColumn
	rockMap  [2]int
	// A cave step's scratch: the rock's columns and the walls' cells before the step
	// (then the cells rock arrived on as well), the walls it moves, those that left
	// the map, and the cells rock arrived on
	rockPrev   []engine.RockColumn
	rockAhead  []engine.RockColumn
	caveRock   map[int]bool
	caveMovers []core.Entity
	caveHeads  map[core.Entity]bool
	caveDoomed []core.Entity
	caveLanded []vmath.Point
	// The composites a push check reached, each moved once as one body
	bodyHits  []compositeHit
	bodySeen  map[core.Entity]bool
	bodyCells []vmath.Point
	body      []core.Entity

	statEnabled    *atomic.Bool
	statWallCount  *atomic.Int64
	statPushEvents *atomic.Int64
	buffers        bufferTelemetry

	toggle
}

// cursorCell is a roster cursor and the cell it stood on as a push check began; a
// cave's scroll carries it from step to step, pushed or crushed
type cursorCell struct {
	entity          core.Entity
	x, y            int
	pushed, crushed bool
}

// compositeHit is a composite a wall reached, and the cell where it first did
type compositeHit struct {
	header core.Entity
	x, y   int
}

// caveState is a cave and its D-19 record. Column i of the profile stands at
// x = i − Offset as the Position's rock field, which the record alone derives.
type caveState struct {
	Active bool        `json:"active"` // its rock stands
	Config cave.Config `json:"config"`
	// Pace is the scroll in microcolumns a second, easing to a new one; at 0 it holds
	Pace   vmath.Ramp                 `json:"pace"`
	Phase  int64                      `json:"phase"` // carried toward the next column, a CellSpan to it
	Offset int64                      `json:"offset"`
	Mask   component.WallBlockMask    `json:"mask"`
	Visual component.WallVisualConfig `json:"visual"`
	Art    string                     `json:"art,omitempty"` // the stone art preset its rock draws in place of Visual, if any
}

func NewWallSystem(world *engine.World) engine.System {
	s := &WallSystem{
		world: world,
	}

	s.statEnabled = world.Resources.Status.Bools.Get("wall.enabled")
	s.statWallCount = world.Resources.Status.Ints.Get("wall.count")
	s.statPushEvents = world.Resources.Status.Ints.Get("wall.push_events")
	s.buffers = newBufferTelemetry(world.Resources.Status, "wall", "pending_push_checks")

	return s
}

func (s *WallSystem) Init() {
	s.pendingPushChecks = make([]vmath.Point, 0, 64)
	s.pushCheckEveryTick = false
	s.genPCG = rand.NewPCG(
		vmath.DeriveSeed(s.world.Resources.Rand.DomainRoot(core.DomainShared), s.Name()+":maze"), 0)
	s.genRng = rand.New(s.genPCG)
	s.liftCave()
	s.statEnabled.Store(true)
	s.statWallCount.Store(0)
	s.statPushEvents.Store(0)
	s.buffers.Reset()
	s.enabled = true
}

func (s *WallSystem) Name() string {
	return "wall"
}

func (s *WallSystem) Priority() int {
	return parameter.PriorityWall
}

func (s *WallSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventWallSpawnRequest,
		event.EventWallBatchSpawnRequest,
		event.EventWallCompositeSpawnRequest,
		event.EventWallPatternSpawnRequest,
		event.EventWallDespawnRequest,
		event.EventWallMaskChangeRequest,
		event.EventWallPushCheckRequest,
		event.EventMazeSpawnRequest,
		event.EventCaveStart,
		event.EventCaveStop,
		event.EventCavePace,
		event.EventCaveOpen,
		event.EventWallDespawnAll,
		event.EventMetaSystemCommandRequest,
	}
}

func (s *WallSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
				s.statEnabled.Store(payload.Enabled)
			}
		}
		return
	}

	if !s.enabled {
		return
	}

	switch ev.Type {
	case event.EventWallSpawnRequest:
		if payload, ok := ev.Payload.(*event.WallSpawnRequestPayload); ok {
			s.handleSpawnSingle(payload)
		}

	case event.EventWallBatchSpawnRequest:
		if payload, ok := ev.Payload.(*event.WallBatchSpawnRequestPayload); ok {
			s.executeBatchSpawn(payload)
		}

	case event.EventWallCompositeSpawnRequest:
		if payload, ok := ev.Payload.(*event.WallCompositeSpawnRequestPayload); ok {
			s.handleSpawnComposite(payload)
		}

	case event.EventWallPatternSpawnRequest:
		if payload, ok := ev.Payload.(*event.WallPatternSpawnRequestPayload); ok {
			s.handlePatternSpawn(payload)
		}

	case event.EventWallDespawnRequest:
		if payload, ok := ev.Payload.(*event.WallDespawnRequestPayload); ok {
			s.handleDespawn(payload)
		}

	case event.EventWallMaskChangeRequest:
		if payload, ok := ev.Payload.(*event.WallMaskChangeRequestPayload); ok {
			s.handleMaskChange(payload)
		}

	case event.EventWallPushCheckRequest:
		s.runFullPushCheck()

	case event.EventMazeSpawnRequest:
		if payload, ok := ev.Payload.(*event.MazeSpawnRequestPayload); ok {
			s.handleMazeSpawn(payload)
		}

	case event.EventCaveStart:
		if payload, ok := ev.Payload.(*event.CaveStartPayload); ok {
			s.startCave(payload)
			s.publishCave()
		}

	case event.EventCaveStop:
		var ease int64
		if p, ok := ev.Payload.(*event.CaveStopPayload); ok {
			ease = p.EaseMs
		}
		s.paceCave(0, ease)
		s.publishCave()

	case event.EventCavePace:
		if p, ok := ev.Payload.(*event.CavePacePayload); ok && p.Speed > 0 {
			s.paceCave(p.Speed, p.EaseMs)
			s.publishCave()
		}

	case event.EventCaveOpen:
		var open event.CaveOpenPayload
		if p, ok := ev.Payload.(*event.CaveOpenPayload); ok {
			open = *p
		}
		s.openCave(open)
		s.publishCave()

	case event.EventWallDespawnAll:
		s.handleDespawnAllSilent()
	}
}

func (s *WallSystem) Update() {
	s.world.Resources.Cave.Steps = 0
	defer s.publishCave()
	if !s.enabled {
		return
	}

	// Spawned walls push from the cells they took, before a cave step moves them
	s.processPendingPushChecks()

	// Optional full check (toggled for performance testing or special game states)
	if s.pushCheckEveryTick {
		s.runFullPushCheck()
	}

	s.scrollCave()

	s.statWallCount.Store(int64(s.world.Components.Wall.CountEntities()))
}

func (s *WallSystem) handleSpawnSingle(payload *event.WallSpawnRequestPayload) {
	config := s.world.Resources.Config
	if payload.X < 0 || payload.X >= config.MapWidth ||
		payload.Y < 0 || payload.Y >= config.MapHeight {
		return
	}

	isBlocked := s.world.Positions.IsBlocked(vmath.Point{X: payload.X, Y: payload.Y}, component.WallBlockAll)

	if isBlocked {
		switch payload.CollisionMode {
		case event.WallBatchOverwrite:
			var entityBuf [parameter.MaxEntitiesPerCell]core.Entity
			var toDestroy []core.Entity
			n := copy(entityBuf[:], s.world.Positions.EntitiesAt(vmath.Point{X: payload.X, Y: payload.Y}, position.ScopeShared))
			for j := range n {
				if s.world.Components.Wall.HasEntity(entityBuf[j]) {
					toDestroy = append(toDestroy, entityBuf[j])
				}
			}
			if len(toDestroy) > 0 {
				s.world.DestroyEntitiesBatch(toDestroy)
			}
		default:
			// SkipBlocked (0) and FailIfBlocked both skip for single spawn
			return
		}
	}

	entity := s.world.CreateEntity(core.DomainShared)
	s.world.Positions.SetPosition(entity, component.PositionComponent{
		X: payload.X,
		Y: payload.Y,
	})

	s.world.Components.Wall.SetComponent(entity, component.WallComponent{
		BlockMask: payload.BlockMask,
		Rune:      payload.Char,
		FgColor:   payload.FgColor,
		BgColor:   payload.BgColor,
		RenderFg:  payload.RenderFg,
		RenderBg:  payload.RenderBg,
	})

	if payload.BoxStyle != component.BoxDrawNone {
		wallComp := component.WallComponent{
			BlockMask: payload.BlockMask,
			Rune:      s.computeBoxChar(payload.X, payload.Y, payload.BoxStyle),
			FgColor:   payload.FgColor,
			BgColor:   payload.BgColor,
			RenderFg:  payload.RenderFg,
			RenderBg:  payload.RenderBg,
			BoxStyle:  payload.BoxStyle,
		}
		s.world.Components.Wall.SetComponent(entity, wallComp)
		s.invalidateBoxNeighbors(payload.X, payload.Y)
	}

	if payload.BlockMask != component.WallBlockNone {
		s.pendingPushChecks = append(s.pendingPushChecks, vmath.Point{X: payload.X, Y: payload.Y})
		s.buffers.Observe(0, len(s.pendingPushChecks))
	}

	s.world.PushEvent(event.EventWallSpawned, &event.WallSpawnedPayload{
		X: payload.X, Y: payload.Y, Width: 1, Height: 1, Count: 1,
	})
}

type batchSpawnResult struct {
	count        int
	headerEntity core.Entity
	first, last  core.Entity // the walls laid, numbered in a run
	minX, minY   int
	maxX, maxY   int
}

// executeBatchSpawn is the one path every batch of walls is laid by
func (s *WallSystem) executeBatchSpawn(payload *event.WallBatchSpawnRequestPayload) batchSpawnResult {
	result := batchSpawnResult{}

	if len(payload.Cells) == 0 {
		return result
	}

	config := s.world.Resources.Config

	type resolvedCell struct {
		x, y int
		idx  int // Index into payload.Cells
	}
	resolved := make([]resolvedCell, 0, len(payload.Cells))

	for i, cell := range payload.Cells {
		x := payload.X + cell.OffsetX
		y := payload.Y + cell.OffsetY
		if x < 0 || x >= config.MapWidth || y < 0 || y >= config.MapHeight {
			continue
		}
		resolved = append(resolved, resolvedCell{x: x, y: y, idx: i})
	}

	if len(resolved) == 0 {
		return result
	}

	switch payload.CollisionMode {
	case event.WallBatchSkipBlocked:
		filtered := resolved[:0]
		for _, rc := range resolved {
			if !s.world.Positions.IsBlocked(vmath.Point{X: rc.x, Y: rc.y}, component.WallBlockAll) {
				filtered = append(filtered, rc)
			}
		}
		resolved = filtered

	case event.WallBatchOverwrite:
		var toDestroy []core.Entity
		var entityBuf [parameter.MaxEntitiesPerCell]core.Entity

		for _, rc := range resolved {
			n := copy(entityBuf[:], s.world.Positions.EntitiesAt(vmath.Point{X: rc.x, Y: rc.y}, position.ScopeShared))
			for j := range n {
				if s.world.Components.Wall.HasEntity(entityBuf[j]) {
					toDestroy = append(toDestroy, entityBuf[j])
				}
			}
		}

		if len(toDestroy) > 0 {
			s.world.DestroyEntitiesBatch(toDestroy)
		}

	case event.WallBatchFailIfBlocked:
		for _, rc := range resolved {
			if s.world.Positions.IsBlocked(vmath.Point{X: rc.x, Y: rc.y}, component.WallBlockAll) {
				return result
			}
		}
	}

	if len(resolved) == 0 {
		return result
	}

	// A header anchored past an edge stands at it, so its members' offsets and what a
	// cave's scroll carries it to stay cells a component may hold
	var headerEntity core.Entity
	anchor := component.PositionComponent{X: min(max(payload.X, 0), config.MapWidth-1), Y: min(max(payload.Y, 0), config.MapHeight-1)}
	if payload.Composite {
		headerEntity = s.world.CreateEntity(core.DomainShared)
		s.world.Positions.SetPosition(headerEntity, anchor)
		s.world.Components.Protection.SetComponent(headerEntity, component.ProtectionComponent{
			Mask: component.ProtectAll ^ component.ProtectFromDeath,
		})
	}

	var members []component.MemberEntry
	if payload.Composite {
		members = make([]component.MemberEntry, 0, len(resolved))
	}
	posBatch := s.world.Positions.BeginBatch(len(resolved))

	result.minX, result.minY = config.MapWidth, config.MapHeight
	result.maxX, result.maxY = 0, 0
	if payload.BlockMask != component.WallBlockNone {
		s.pendingPushChecks = slices.Grow(s.pendingPushChecks, len(resolved))
	}

	for _, rc := range resolved {
		cell := payload.Cells[rc.idx]
		entity := s.world.CreateEntity(core.DomainShared)
		if result.count == 0 {
			result.first = entity
		}
		result.last = entity

		s.world.Components.Wall.SetComponent(entity, component.WallComponent{
			BlockMask: payload.BlockMask,
			Rune:      cell.Char,
			FgColor:   cell.FgColor,
			BgColor:   cell.BgColor,
			RenderFg:  cell.RenderFg,
			RenderBg:  cell.RenderBg,
			BoxStyle:  payload.BoxStyle,
			Attrs:     cell.Attrs,
		})

		if payload.Composite {
			s.world.Components.Member.SetComponent(entity, component.MemberComponent{
				HeaderEntity: headerEntity,
			})
			s.world.Components.Protection.SetComponent(entity, component.ProtectionComponent{
				Mask: component.ProtectAll ^ component.ProtectFromDeath,
			})
			members = append(members, component.MemberEntry{
				Entity:  entity,
				OffsetX: rc.x - anchor.X,
				OffsetY: rc.y - anchor.Y,
			})
		}

		posBatch.Add(entity, component.PositionComponent{X: rc.x, Y: rc.y})

		if rc.x < result.minX {
			result.minX = rc.x
		}
		if rc.x > result.maxX {
			result.maxX = rc.x
		}
		if rc.y < result.minY {
			result.minY = rc.y
		}
		if rc.y > result.maxY {
			result.maxY = rc.y
		}

		if payload.BlockMask != component.WallBlockNone {
			s.pendingPushChecks = append(s.pendingPushChecks, vmath.Point{X: rc.x, Y: rc.y})
			s.buffers.Observe(0, len(s.pendingPushChecks))
		}

		result.count++
	}

	posBatch.CommitForce()

	if payload.Composite {
		if result.count > 0 {
			s.world.Components.Header.SetComponent(headerEntity, component.HeaderComponent{
				Behavior:      component.BehaviorNone,
				MemberEntries: members,
			})
			result.headerEntity = headerEntity
		} else {
			s.world.DestroyEntity(headerEntity)
		}
	}

	if payload.BoxStyle != component.BoxDrawNone && result.count > 0 {
		s.computeBoxCharsInArea(
			result.minX, result.minY,
			result.maxX-result.minX+1, result.maxY-result.minY+1,
			payload.BoxStyle,
		)
	}

	if result.count > 0 {
		s.world.PushEvent(event.EventWallSpawned, &event.WallSpawnedPayload{
			X: result.minX, Y: result.minY,
			Width: result.maxX - result.minX + 1, Height: result.maxY - result.minY + 1,
			Count:        result.count,
			HeaderEntity: result.headerEntity,
		})
	}

	return result
}

func (s *WallSystem) handleSpawnComposite(payload *event.WallCompositeSpawnRequestPayload) {
	if len(payload.Cells) == 0 {
		return
	}

	s.executeBatchSpawn(&event.WallBatchSpawnRequestPayload{
		X:             payload.X,
		Y:             payload.Y,
		BlockMask:     payload.BlockMask,
		BoxStyle:      payload.BoxStyle,
		CollisionMode: payload.CollisionMode,
		Composite:     true,
		Cells:         payload.Cells,
	})
}

// handlePatternSpawn loads an .aimg pattern and spawns it as a composite wall.
func (s *WallSystem) handlePatternSpawn(payload *event.WallPatternSpawnRequestPayload) {
	file, err := s.world.Resources.Files.Open(paths.ImageDirName, payload.Path)
	if err != nil {
		s.world.DebugPrint("pattern file failed: " + err.Error())
		return
	}
	defer file.Close()

	result, err := pattern.ReadDualModePattern(file, s.world.Resources.Config.ColorMode)
	if err != nil {
		s.world.DebugPrint("pattern load failed: " + err.Error())
		return
	}
	if result.Empty() {
		return
	}

	s.executeBatchSpawn(&event.WallBatchSpawnRequestPayload{
		X:             payload.X,
		Y:             payload.Y,
		BlockMask:     payload.BlockMask,
		CollisionMode: payload.CollisionMode,
		Composite:     true,
		Cells:         result.ToWallCellDefs(),
	})
}

func (s *WallSystem) handleDespawn(payload *event.WallDespawnRequestPayload) {
	if payload.All {
		s.despawnAllWalls()
		return
	}

	width := max(1, payload.Width)
	height := max(1, payload.Height)

	var flashTargets []core.Entity
	var fadeoutTargets []core.Entity
	var silentTargets []core.Entity

	// The area's cells rather than every wall: a footprint asks one cell at a time
	gridW, gridH := s.world.Positions.Width, s.world.Positions.Height
	var entities [parameter.MaxEntitiesPerCell]core.Entity
	for y := max(payload.Y, 0); y < min(payload.Y+height, gridH); y++ {
		for x := max(payload.X, 0); x < min(payload.X+width, gridW); x++ {
			n := copy(entities[:], s.world.Positions.EntitiesAt(vmath.Point{X: x, Y: y}, position.ScopeShared))
			for _, entity := range entities[:n] {
				if wall, ok := s.world.Components.Wall.GetPtr(entity); ok {
					s.classifyWallForDespawn(entity, *wall, &flashTargets, &fadeoutTargets, &silentTargets)
				}
			}
		}
	}

	count := len(flashTargets) + len(fadeoutTargets) + len(silentTargets)

	if len(flashTargets) > 0 {
		event.EmitDeath(s.world.Resources.Event.Queue, component.DeathFlash, flashTargets...)
	}
	if len(fadeoutTargets) > 0 {
		event.EmitDeath(s.world.Resources.Event.Queue, component.DeathFadeout, fadeoutTargets...)
	}
	if len(silentTargets) > 0 {
		s.world.DestroyEntitiesBatch(silentTargets)
	}

	if count > 0 {
		s.world.PushEvent(event.EventWallDespawned, &event.WallDespawnedPayload{
			X: payload.X, Y: payload.Y,
			Width: width, Height: height,
			Count: count,
		})
	}
}

// despawnAllWalls handles All=true despawn with proper effects; the cave's rock
// lifts at once
func (s *WallSystem) despawnAllWalls() {
	s.liftCave()
	var flashTargets []core.Entity
	var fadeoutTargets []core.Entity
	var silentTargets []core.Entity

	wallEntities := s.world.Components.Wall.Entities()
	for _, entity := range wallEntities {
		wall, ok := s.world.Components.Wall.GetPtr(entity)
		if !ok {
			silentTargets = append(silentTargets, entity)
			continue
		}

		s.classifyWallForDespawn(entity, *wall, &flashTargets, &fadeoutTargets, &silentTargets)
	}

	count := len(flashTargets) + len(fadeoutTargets) + len(silentTargets)

	if len(flashTargets) > 0 {
		event.EmitDeath(s.world.Resources.Event.Queue, component.DeathFlash, flashTargets...)
	}
	if len(fadeoutTargets) > 0 {
		event.EmitDeath(s.world.Resources.Event.Queue, component.DeathFadeout, fadeoutTargets...)
	}
	if len(silentTargets) > 0 {
		s.world.DestroyEntitiesBatch(silentTargets)
	}

	if count > 0 {
		config := s.world.Resources.Config
		s.world.PushEvent(event.EventWallDespawned, &event.WallDespawnedPayload{
			X: 0, Y: 0,
			Width: config.MapWidth, Height: config.MapHeight,
			Count: count,
		})
	}
}

// classifyWallForDespawn sends a glyph alone to the flash, a wall with ground to the
// fadeout, and one that draws nothing to a silent end
func (s *WallSystem) classifyWallForDespawn(
	entity core.Entity,
	wall component.WallComponent,
	flashTargets *[]core.Entity,
	fadeoutTargets *[]core.Entity,
	silentTargets *[]core.Entity,
) {
	hasFg := wall.RenderFg && wall.Rune != 0
	hasBg := wall.RenderBg

	if hasFg && !hasBg {
		*flashTargets = append(*flashTargets, entity)
	} else if hasBg {
		*fadeoutTargets = append(*fadeoutTargets, entity)
	} else {
		*silentTargets = append(*silentTargets, entity)
	}
}

func (s *WallSystem) handleMaskChange(payload *event.WallMaskChangeRequestPayload) {
	width := max(1, payload.Width)
	height := max(1, payload.Height)

	wallEntities := s.world.Components.Wall.Entities()
	for _, entity := range wallEntities {
		pos, ok := s.world.Positions.GetPosition(entity)
		if !ok {
			continue
		}

		if pos.X < payload.X || pos.X >= payload.X+width ||
			pos.Y < payload.Y || pos.Y >= payload.Y+height {
			continue
		}

		wall, ok := s.world.Components.Wall.GetPtr(entity)
		if !ok {
			continue
		}

		wasBlocking := wall.BlockMask != component.WallBlockNone
		if wall.BlockMask != payload.BlockMask {
			wall.BlockMask = payload.BlockMask
			s.world.Positions.WallChanged(entity)
		}

		if !wasBlocking && payload.BlockMask != component.WallBlockNone {
			s.pendingPushChecks = append(s.pendingPushChecks, vmath.Point{X: pos.X, Y: pos.Y})
			s.buffers.Observe(0, len(s.pendingPushChecks))
		}
	}
}

// processPendingPushChecks displaces entities from newly blocking positions
func (s *WallSystem) processPendingPushChecks() {
	if len(s.pendingPushChecks) == 0 {
		return
	}

	var pushCount int64
	cursors := s.readCursors()

	for _, pt := range s.pendingPushChecks {
		pushCount += s.pushEntitiesAtPosition(pt.X, pt.Y, cursors)
	}
	pushCount += s.displaceBodies(false)

	s.statPushEvents.Add(pushCount)
	s.pendingPushChecks = s.pendingPushChecks[:0]
}

func (s *WallSystem) runFullPushCheck() {
	var pushCount int64
	cursors := s.readCursors()

	wallEntities := s.world.Components.Wall.Entities()
	for _, wallEntity := range wallEntities {
		wallComp, ok := s.world.Components.Wall.GetPtr(wallEntity)
		if !ok || wallComp.BlockMask == component.WallBlockNone {
			continue
		}

		wallPos, ok := s.world.Positions.GetPosition(wallEntity)
		if !ok {
			continue
		}

		pushCount += s.pushEntitiesAtPosition(wallPos.X, wallPos.Y, cursors)
	}
	s.inRock(func(x, y int) { pushCount += s.pushEntitiesAtPosition(x, y, cursors) })
	pushCount += s.displaceBodies(false)

	s.statPushEvents.Add(pushCount)
}

// readCursors takes the roster's cursors and their cells once a push check, in slot
// order: a push only queues a cursor's move, so the cells hold for the whole check
func (s *WallSystem) readCursors() []cursorCell {
	s.cursors = s.cursors[:0]
	for i := range parameter.MaxPlayers {
		cursor := s.world.Resources.Player.Slot(uint8(i))
		if pos, ok := s.world.Positions.GetPosition(cursor); ok {
			s.cursors = append(s.cursors, cursorCell{entity: cursor, x: pos.X, y: pos.Y})
		}
	}
	return s.cursors
}

// pushEntitiesAtPosition displaces all non-wall entities at given position
func (s *WallSystem) pushEntitiesAtPosition(x, y int, cursors []cursorCell) int64 {
	var pushCount int64

	for _, cursor := range cursors {
		if cursor.x != x || cursor.y != y {
			continue
		}
		newX, newY, found := s.world.ResolveFreeCell(x, y, component.WallBlockCursor)
		if found && (newX != x || newY != y) {
			s.world.PushEvent(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{
				Entity: cursor.entity,
				X:      newX,
				Y:      newY,
			})
			pushCount++
		}
	}

	// Both domains: a new wall claims its cell and displaces whoever holds it (D-12)
	var entities [parameter.MaxEntitiesPerCell]core.Entity
	count := copy(entities[:], s.world.Positions.EntitiesAt(vmath.Point{X: x, Y: y}, position.ScopeAll))
	for i := range count {
		entity := entities[i]
		if s.world.Components.Cursor.HasEntity(entity) {
			continue
		}
		if s.world.Components.Wall.HasEntity(entity) || s.reachBody(entity, x, y) || s.passesWalls(entity) ||
			s.breaksGold(entity, x, y) {
			continue
		}

		mask := s.getMaskForEntity(entity)
		if mask == component.WallBlockNone {
			continue
		}

		pushCount += s.pushOut(entity, x, y, mask)
	}

	return pushCount
}

// reachBody queues the composite e moves with, a header with a body to fly or one of
// its members, to move as one body once the check has reached all it reaches
func (s *WallSystem) reachBody(e core.Entity, x, y int) bool {
	header := e
	if member, ok := s.world.Components.Member.GetComponent(e); ok {
		header = member.HeaderEntity
	}
	if !s.world.Components.Header.HasEntity(header) || !s.world.Components.Kinetic.HasEntity(header) ||
		s.getMaskForEntity(header) == component.WallBlockNone {
		return false
	}
	if s.bodySeen == nil {
		s.bodySeen = make(map[core.Entity]bool)
	}
	if !s.bodySeen[header] {
		s.bodySeen[header] = true
		s.bodyHits = append(s.bodyHits, compositeHit{header: header, x: x, y: y})
	}
	return true
}

// displaceBodies moves every composite the check reached, in the order it reached
// them, and forgets them for the next check
func (s *WallSystem) displaceBodies(cave bool) int64 {
	var pushes int64
	for _, hit := range s.bodyHits {
		pushes += s.displaceComposite(hit, cave)
	}
	s.bodyHits = s.bodyHits[:0]
	clear(s.bodySeen)
	return pushes
}

// displaceComposite moves a composite a wall reached as one body: in a cave a column
// left and a row toward the channel, else straight left, as the rock travels; else to
// the nearest place its footprint fits. One with nowhere to go is crushed, and no
// one is rewarded for it.
func (s *WallSystem) displaceComposite(hit compositeHit, cave bool) int64 {
	positions := s.world.Positions
	header, ok := s.world.Components.Header.GetComponent(hit.header)
	headerPos, placed := positions.GetPosition(hit.header)
	if !ok || !placed {
		return 0
	}
	mask := s.getMaskForEntity(hit.header)
	s.bodyCells = s.bodyCells[:0]
	for _, m := range header.MemberEntries {
		if pos, ok := positions.GetPosition(m.Entity); ok && m.Entity != 0 {
			s.bodyCells = append(s.bodyCells, vmath.Point{X: pos.X, Y: pos.Y})
		}
	}
	if len(s.bodyCells) == 0 {
		s.bodyCells = append(s.bodyCells, vmath.Point{X: headerPos.X, Y: headerPos.Y})
	}
	fits := func(dx, dy int) bool {
		for _, c := range s.bodyCells {
			if positions.IsBlocked(vmath.Point{X: c.X + dx, Y: c.Y + dy}, mask) {
				return false
			}
		}
		return true
	}
	if fits(0, 0) {
		return 0
	}

	dx, dy, found := 0, 0, false
	if cave {
		if row := s.towardChannel(hit.x, hit.y, mask); row != 0 && fits(-1, row) {
			dx, dy, found = -1, row, true
		} else if fits(-1, 0) {
			dx, found = -1, true
		}
	}
	if !found {
		left, top := s.bodyCells[0].X, s.bodyCells[0].Y
		right, bottom := left, top
		for _, c := range s.bodyCells[1:] {
			left, top, right, bottom = min(left, c.X), min(top, c.Y), max(right, c.X), max(bottom, c.Y)
		}
		var corner vmath.Point
		body := vmath.Footprint{Width: right - left + 1, Height: bottom - top + 1, HeaderX: headerPos.X - left, HeaderY: headerPos.Y - top}
		corner, found = positions.FindFreeAreaSpiral(headerPos, body, mask, 0)
		dx, dy = corner.X-left, corner.Y-top
	}
	if !found {
		s.world.PushEvent(event.EventCompositeDestroyRequest, &event.CompositeDestroyRequestPayload{HeaderEntity: hit.header})
		return 0
	}
	s.body = s.world.ShiftComposite(hit.header, dx, dy, s.body)
	return sharedCount(hit.header)
}

// pushOut moves a non-cursor entity to the nearest cell its wall leaves free, or
// destroys it stuck if it is a combatant no cursor owns. Only a shared entity counts:
// the count is compared between instances, which hold their own player entities.
func (s *WallSystem) pushOut(entity core.Entity, x, y int, mask component.WallBlockMask) int64 {
	if _, _, moved := s.world.PushEntityFromBlocked(entity, mask); moved {
		return sharedCount(entity)
	}
	// Not moved: either this wall does not block the entity, or no free cell exists
	if !s.world.Positions.IsBlocked(vmath.Point{X: x, Y: y}, mask) {
		return 0
	}
	if combat, ok := s.world.Components.Combat.GetPtr(entity); ok {
		if !s.world.Components.Cursor.HasEntity(combat.OwnerEntity) {
			event.EmitDeath(s.world.Resources.Event.Queue, component.DeathSilent, entity)
		}
	}
	return 0
}

// sharedCount is 1 for a shared entity: what a push counts toward the compared total
func sharedCount(e core.Entity) int64 {
	if e.Domain() == core.DomainShared {
		return 1
	}
	return 0
}

// breaksGold reports a gold member, and breaks one the wall at its cell shuts in:
// its composite places it, so no push moves it, and it goes as under a species body
func (s *WallSystem) breaksGold(e core.Entity, x, y int) bool {
	if !goldMember(s.world, e) {
		return false
	}
	if s.world.Positions.Blocks(vmath.Point{X: x, Y: y}, component.WallBlockSpawn) {
		event.EmitDeath(s.world.Resources.Event.Queue, component.DeathFlash, e)
	}
	return true
}

// passesWalls reports a glyph that rock and walls leave where it stands, behind them
func (s *WallSystem) passesWalls(e core.Entity) bool {
	if !s.world.Components.Glyph.HasEntity(e) {
		return false
	}
	prot, _ := s.world.Components.Protection.GetComponent(e)
	return prot.Mask&component.ProtectFromWall != 0
}

func (s *WallSystem) getMaskForEntity(entity core.Entity) component.WallBlockMask {
	header := entity
	if member, ok := s.world.Components.Member.GetPtr(entity); ok {
		header = member.HeaderEntity
	}
	if h, ok := s.world.Components.Header.GetPtr(header); ok && component.BehaviorDevours[h.Behavior] {
		return component.WallBlockNone
	}

	// A particle moves as a kinetic does but meets walls by its own bit
	if s.world.Components.Particle.HasEntity(entity) {
		return component.WallBlockParticle
	}
	if s.world.Components.Kinetic.HasEntity(entity) {
		return component.WallBlockKinetic
	}
	// Phantom heads are non-physical anchors, not subject to wall displacement
	if s.world.Components.Header.HasEntity(entity) {
		return component.WallBlockNone
	}
	return component.WallBlockSpawn
}

func (s *WallSystem) SetPushCheckEveryTick(enabled bool) {
	s.pushCheckEveryTick = enabled
}

func (s *WallSystem) handleMazeSpawn(payload *event.MazeSpawnRequestPayload) {
	if payload.CellWidth <= 0 || payload.CellHeight <= 0 {
		return
	}

	config := s.world.Resources.Config
	if payload.FaultOn(config.MapWidth, config.MapHeight) != "" {
		return
	}

	mazeWidth := config.MapWidth / payload.CellWidth
	mazeHeight := config.MapHeight / payload.CellHeight

	if mazeWidth < 3 || mazeHeight < 3 {
		return
	}

	vis := orStone(payload.Visual)

	// The generator's blocks are odd a side, and it stands a room three blocks or more
	// across no nearer an edge than its third: one it has no blocks for is left to the
	// clearing below
	cols, rows := (mazeWidth-1)|1, (mazeHeight-1)|1
	var rooms []maze.RoomSpec
	for _, r := range payload.Rooms {
		mCX := r.CenterX / payload.CellWidth
		if mCX%2 == 0 {
			if r.CenterX%payload.CellWidth > payload.CellWidth/2 {
				mCX++
			} else {
				mCX--
			}
		}
		mCY := r.CenterY / payload.CellHeight
		if mCY%2 == 0 {
			if r.CenterY%payload.CellHeight > payload.CellHeight/2 {
				mCY++
			} else {
				mCY--
			}
		}

		if min(cols, rows) < 7 || mCX >= cols || mCY >= rows {
			continue
		}
		rooms = append(rooms, maze.RoomSpec{
			CenterX: mCX,
			CenterY: mCY,
			Width:   r.Width / payload.CellWidth,
			Height:  r.Height / payload.CellHeight,
		})
	}

	cfg := maze.Config{
		Width:             mazeWidth,
		Height:            mazeHeight,
		Braiding:          payload.Braiding,
		RemoveBorders:     !payload.Walled,
		RoomCount:         min(payload.RoomCount, payload.RoomsOn(config.MapWidth, config.MapHeight)),
		Rooms:             rooms,
		DefaultRoomWidth:  payload.DefaultRoomWidth / payload.CellWidth,
		DefaultRoomHeight: payload.DefaultRoomHeight / payload.CellHeight,
		Rng:               s.genRng,
	}

	result := maze.Generate(cfg)

	// Derive actual dimensions post-ensureOdd adjustment in the generator
	mazeCols := len(result.Grid[0])
	mazeRows := len(result.Grid)

	// Force-clear explicit rooms in world space post-generation
	// Generator may reject rooms near edges due to margin constraints;
	// this guarantees room areas are passable regardless
	// Pad by 1 maze cell on each side for entity visual overflow (glow, radius)
	for _, r := range payload.Rooms {
		if r.CenterX == 0 && r.CenterY == 0 {
			continue
		}
		roomW := r.Width
		if roomW <= 0 {
			roomW = payload.DefaultRoomWidth
		}
		roomH := r.Height
		if roomH <= 0 {
			roomH = payload.DefaultRoomHeight
		}

		x0 := r.CenterX - roomW/2
		y0 := r.CenterY - roomH/2

		mx0 := max(0, x0/payload.CellWidth-1)
		my0 := max(0, y0/payload.CellHeight-1)
		mx1 := min(mazeCols-1, (x0+roomW-1)/payload.CellWidth+1)
		my1 := min(mazeRows-1, (y0+roomH-1)/payload.CellHeight+1)

		for my := my0; my <= my1; my++ {
			for mx := mx0; mx <= mx1; mx++ {
				result.Grid[my][mx] = false
			}
		}
	}

	walls := 0
	for _, row := range result.Grid {
		for _, isWall := range row {
			if isWall {
				walls++
			}
		}
	}
	batch := event.AcquireWallBatchSpawn(walls * payload.CellWidth * payload.CellHeight)
	defer event.ReleaseWallBatchSpawn(batch)
	for my, row := range result.Grid {
		for mx, isWall := range row {
			if !isWall {
				continue
			}
			bx := mx * payload.CellWidth
			by := my * payload.CellHeight

			for dy := range payload.CellHeight {
				for dx := range payload.CellWidth {
					batch.Cells = append(batch.Cells, component.WallCellDef{
						OffsetX: bx + dx,
						OffsetY: by + dy,
						WallVisualConfig: component.WallVisualConfig{
							Char:     vis.Char,
							FgColor:  vis.FgColor,
							BgColor:  vis.BgColor,
							RenderFg: vis.RenderFg,
							RenderBg: vis.RenderBg,
						},
					})
				}
			}
		}
	}

	// Anchored at the origin: the offsets are absolute positions
	batch.BlockMask, batch.BoxStyle, batch.CollisionMode = payload.BlockMask, vis.BoxStyle, payload.CollisionMode
	laid := s.executeBatchSpawn(batch)
	// The walls block at once and only their look fades in, on each instance alone
	if payload.FadeInMs > 0 && laid.count > 0 {
		s.world.PushLocal(event.EventWallFadeInRequest, &component.WallFadeIn{
			First: laid.first, Last: laid.last, Duration: time.Duration(payload.FadeInMs) * time.Millisecond,
		})
	}
	s.world.PushEvent(event.EventMazeSpawned, s.mazeLaid(payload, result))
}

// mazeLaid names a maze as laid: the middle of its first room's middle block, the
// one asked for or else the one drawn, and an open block drawn from those within
// the last quarter of the way from that room, or from the maze's start with none
func (s *WallSystem) mazeLaid(p *event.MazeSpawnRequestPayload, result maze.Result) *event.MazeSpawnedPayload {
	laid := &event.MazeSpawnedPayload{CellWidth: p.CellWidth, CellHeight: p.CellHeight, RoomX: -1, RoomY: -1, FarX: -1, FarY: -1}
	cell := func(at maze.Point) (int, int) {
		return at.X*p.CellWidth + p.CellWidth/2, at.Y*p.CellHeight + p.CellHeight/2
	}
	from, room := result.Start, false
	switch {
	case len(p.Rooms) > 0 && (p.Rooms[0].CenterX != 0 || p.Rooms[0].CenterY != 0):
		from, room = maze.Point{X: p.Rooms[0].CenterX / p.CellWidth, Y: p.Rooms[0].CenterY / p.CellHeight}, true
	case len(result.Rooms) > 0:
		r := result.Rooms[0]
		from, room = maze.Point{X: r.X + r.Width/2, Y: r.Y + r.Height/2}, true
	}
	if room {
		laid.RoomX, laid.RoomY = cell(from)
	}
	dist := maze.Distances(result.Grid, from)
	far := slices.Max(dist)
	var picks []int
	for i, d := range dist {
		if far > 0 && 4*d >= 3*far {
			picks = append(picks, i)
		}
	}
	if len(picks) > 0 {
		i, cols := picks[s.genRng.IntN(len(picks))], len(result.Grid[0])
		laid.FarX, laid.FarY = cell(maze.Point{X: i % cols, Y: i / cols})
	}
	return laid
}

// computeBoxCharsInArea draws a batch's box characters once all its walls stand, since
// each reads its neighbors
func (s *WallSystem) computeBoxCharsInArea(x, y, width, height int, style component.BoxDrawStyle) {
	if style == component.BoxDrawNone {
		return
	}

	config := s.world.Resources.Config

	endX := x + width
	endY := y + height
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	if endX > config.MapWidth {
		endX = config.MapWidth
	}
	if endY > config.MapHeight {
		endY = config.MapHeight
	}

	walls := s.world.Components.Wall
	var entities [parameter.MaxEntitiesPerCell]core.Entity
	for cy := y; cy < endY; cy++ {
		for cx := x; cx < endX; cx++ {
			count := copy(entities[:], s.world.Positions.EntitiesAt(vmath.Point{X: cx, Y: cy}, position.ScopeShared))
			for i := range count {
				e := entities[i]
				wall, ok := walls.GetComponent(e)
				if !ok || wall.BoxStyle != style {
					continue
				}
				wall.Rune = s.computeBoxChar(cx, cy, style)
				walls.SetComponent(e, wall)
			}
		}
	}
}

// handleDespawnAllSilent destroys all walls bypassing death system, and lifts the
// cave's rock
func (s *WallSystem) handleDespawnAllSilent() {
	s.liftCave()
	wallEntities := s.world.Components.Wall.GetAllEntities()
	if len(wallEntities) == 0 {
		return
	}
	// Detached copy is required because batch destruction mutates Wall.Entities().
	// Direct destruction bypasses protection; the death pipeline freezes on large map clears.
	s.world.DestroyEntitiesBatch(wallEntities)

	config := s.world.Resources.Config
	s.world.PushEvent(event.EventWallDespawned, &event.WallDespawnedPayload{
		X: 0, Y: 0,
		Width: config.MapWidth, Height: config.MapHeight,
		Count: len(wallEntities),
	})
}

// --- Cave ---

// orStone is vis, or the stone fill a zero visual asks for
func orStone(vis component.WallVisualConfig) component.WallVisualConfig {
	if vis == (component.WallVisualConfig{}) {
		return component.WallVisualConfig{BgColor: visual.RgbWallStone, RenderBg: true}
	}
	return vis
}

// startCave runs the payload's cave in place of any other and lays its rock across
// the map, its mouth at the left edge, over whatever walls stand there; what the
// rock lands on is pushed out as from any spawn
func (s *WallSystem) startCave(p *event.CaveStartPayload) {
	if !(p.Speed >= 0) {
		return
	}
	cfg := cave.Config{
		Seed:       p.Seed,
		Height:     s.world.Resources.Config.MapHeight,
		MinGap:     cmp.Or(p.MinGap, parameter.CaveDefaultMinGap),
		MaxGap:     cmp.Or(p.MaxGap, parameter.CaveDefaultMaxGap),
		MinWall:    p.MinWall,
		Wavelength: cmp.Or(p.Wavelength, parameter.CaveDefaultWavelength),
		Swing:      p.Swing,
		Detail:     p.Detail,
		Ramp:       p.Ramp,
		Octaves:    p.Octaves,
		Reach:      p.Reach,
		Mouth:      p.Mouth,
	}
	if err := cfg.Validate(); err != nil {
		s.world.DebugPrint(err.Error())
		return
	}
	if _, ok := pattern.ParseArtPreset(p.Art); p.Art != "" && !ok {
		s.world.DebugPrint(fmt.Sprintf("cave: unknown stone art %q", p.Art))
		return
	}
	if cfg.Seed == 0 {
		cfg.Seed = s.genRng.Uint64()
	}
	s.cave = caveState{
		Active: true, Config: cfg, Pace: vmath.Ramp{To: caveRate(cmp.Or(p.Speed, parameter.CaveDefaultSpeed))},
		Mask: cmp.Or(p.BlockMask, component.WallBlockAll), Visual: orStone(p.Visual), Art: p.Art,
	}
	s.layRock()
	s.pushOutOfRock()
}

// caveRate is a speed in columns a second as the scroll's rate, at most the soft cap;
// the cap clamps before the speed converts, so none overflows
func caveRate(speed float64) int64 {
	return int64(math.Round(min(speed, parameter.CaveMaxSpeed) * float64(vmath.MicroRate)))
}

// paceCave eases the running cave's scroll from its pace to speed columns a second
// over easeMs, at once when 0; a speed of 0 brings it to rest, and a later pace
// resumes it from there
func (s *WallSystem) paceCave(speed float64, easeMs int64) {
	if !s.cave.Active || easeMs < 0 || easeMs > int64(math.MaxInt64/time.Millisecond) {
		return
	}
	s.cave.Pace = s.cave.Pace.EaseTo(caveRate(speed), easeMs*int64(time.Millisecond))
}

// openCave widens the cave from the first column past the map's right edge, so no
// rock in view changes, to the opening the payload asks for; the scroll announces it
// once it fills the map. A cave opens once.
func (s *WallSystem) openCave(p event.CaveOpenPayload) {
	if !s.cave.Active || s.cave.Config.Open != (cave.Opening{}) || p.Gap < 0 || p.Ramp < 0 {
		return
	}
	cfg := s.cave.Config
	cfg.Open = cave.Opening{
		At:   s.cave.Offset + int64(s.world.Resources.Config.MapWidth),
		Gap:  p.Gap,
		Ramp: max(cmp.Or(p.Ramp, cfg.Ramp), 1),
	}
	if err := cfg.Validate(); err != nil {
		s.world.DebugPrint(err.Error())
		return
	}
	s.cave.Config = cfg
}

// liftCave ends any cave and lifts its rock
func (s *WallSystem) liftCave() {
	s.cave = caveState{}
	s.rockMap = [2]int{}
	s.world.Positions.SetRock(component.WallBlockNone, 0, nil)
	s.world.Resources.Cave.Look = engine.RockLook{}
	s.publishCave()
}

// publishCave leaves the scroll where it stands for what draws it between ticks: its
// part-column and rate, and the columns past the field's end the next tick can bring
// in, with those a stone face reads beyond them
func (s *WallSystem) publishCave() {
	res, rock := s.world.Resources.Cave, s.world.Positions.Rock()
	res.Phase, res.Rate = 0, 0
	if !s.enabled || !s.cave.Active || rock == nil {
		return
	}
	res.Phase, res.Rate = s.cave.Phase, s.cave.Pace.Rate()
	cfg := s.caveProfile()
	s.rockAhead = s.rockAhead[:0]
	for i := range res.Carry(s.tickElapsed()) + pattern.FaceReach {
		s.rockAhead = append(s.rockAhead, rockColumn(cfg, s.cave.Offset+int64(rock.Width()+i)))
	}
	s.world.Positions.SetRockAhead(s.rockAhead)
}

// tickElapsed is the time a tick scrolls the cave over, its delta within the integration cap
func (s *WallSystem) tickElapsed() time.Duration {
	return min(max(s.world.Resources.Time.DeltaTime, 0), time.Duration(parameter.MaxSimulationDeltaSeconds*float64(time.Second)))
}

// caveProfile is the cave's profile at the map's height, or at its start's height
// when the profile cannot fit the map
func (s *WallSystem) caveProfile() cave.Config {
	cfg := s.cave.Config
	if cfg.Height = s.world.Resources.Config.MapHeight; cfg.Validate() != nil {
		return s.cave.Config
	}
	return cfg
}

// rockColumn is profile column i as rock
func rockColumn(cfg cave.Config, i int64) engine.RockColumn {
	col := cfg.At(i)
	return engine.RockColumn{Ceil: col.Top, Floor: cfg.Height - col.Bottom}
}

// layRock lays the cave's rock across the map from its offset: a start, a resize
// and a load each derive the same field from the record and the map
func (s *WallSystem) layRock() {
	config := s.world.Resources.Config
	cfg := s.caveProfile()
	s.rockCols = s.rockCols[:0]
	for x := range config.MapWidth {
		s.rockCols = append(s.rockCols, rockColumn(cfg, s.cave.Offset+int64(x)))
	}
	s.rockMap = [2]int{config.MapWidth, config.MapHeight}
	look := engine.RockLook{Visual: s.cave.Visual}
	if art, ok := pattern.ParseArtPreset(s.cave.Art); ok {
		look.Stone, look.Art, look.Seed = true, uint8(art), s.cave.Config.Seed
	}
	s.world.Positions.SetRock(s.cave.Mask, s.cave.Offset, s.rockCols)
	s.world.Resources.Cave.Look = look
}

// pushOutOfRock queues a push check at every cell where something stands in the
// rock, as a spawn queues its cells
func (s *WallSystem) pushOutOfRock() {
	s.inRock(func(x, y int) { s.pendingPushChecks = append(s.pendingPushChecks, vmath.Point{X: x, Y: y}) })
}

// inRock calls fn with the cell of every entity standing in the rock field
func (s *WallSystem) inRock(fn func(x, y int)) {
	rock, h := s.world.Positions.Rock(), s.world.Resources.Config.MapHeight
	if rock == nil {
		return
	}
	for _, e := range s.world.Positions.Entities() {
		pos, _ := s.world.Positions.GetPosition(e)
		if col, ok := rock.Column(pos.X); ok && pos.Y >= 0 && pos.Y < h && col.Rock(pos.Y) {
			fn(pos.X, pos.Y)
		}
	}
}

// scrollCave carries the phase at the scroll's pace and steps the cave a column for
// each whole column carried, leaving the count for what rides the cave's frame. A
// cursor's push is a queued move, so the steps push each cursor from where the last
// one left it, and its move goes out once, to the last cell. A resized map takes the
// rock reshaped to its bounds first.
func (s *WallSystem) scrollCave() {
	if !s.cave.Active {
		return
	}
	if config := s.world.Resources.Config; s.rockMap != [2]int{config.MapWidth, config.MapHeight} {
		s.layRock()
		s.pushOutOfRock()
	}
	covered, pace := s.cave.Pace.Cover(int64(s.tickElapsed()))
	s.cave.Pace = pace
	s.cave.Phase += covered
	steps := s.cave.Phase / vmath.CellSpan
	if steps == 0 {
		return
	}
	s.cave.Phase -= steps * vmath.CellSpan
	cursors := s.readCursors()
	for range steps {
		s.stepCave(cursors)
	}
	s.world.Resources.Cave.Steps = int(steps)
	for _, cursor := range cursors {
		if cursor.pushed {
			s.world.PushEvent(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{
				Entity: cursor.entity, X: cursor.x, Y: cursor.y,
			})
		}
	}
}

// stepCave moves the cave's rock and every shared wall a column left, and displaces
// what stands where rock arrived. A wall composite's header moves with its members,
// so the composite sync finds them in place.
func (s *WallSystem) stepCave(cursors []cursorCell) {
	positions, walls := s.world.Positions, s.world.Components.Wall
	w, h := s.world.Resources.Config.MapWidth, s.world.Resources.Config.MapHeight
	if s.caveRock == nil {
		s.caveRock, s.caveHeads = make(map[int]bool), make(map[core.Entity]bool)
	}
	clear(s.caveRock)
	clear(s.caveHeads)

	// Rock before the step: the field's columns, and the cells of the walls
	s.caveMovers = s.caveMovers[:0]
	for _, e := range walls.Entities() {
		pos, ok := positions.GetPosition(e)
		if !ok || e.Domain() != core.DomainShared {
			continue
		}
		s.caveMovers = append(s.caveMovers, e)
		if wall, _ := walls.GetComponent(e); wall.BlockMask != component.WallBlockNone &&
			pos.X >= 0 && pos.X < w && pos.Y >= 0 && pos.Y < h {
			s.caveRock[pos.Y*w+pos.X] = true
		}
		if member, ok := s.world.Components.Member.GetComponent(e); ok && !s.caveHeads[member.HeaderEntity] &&
			positions.HasPosition(member.HeaderEntity) {
			s.caveHeads[member.HeaderEntity] = true
			s.caveMovers = append(s.caveMovers, member.HeaderEntity)
		}
	}
	rock := positions.Rock()
	s.rockPrev = s.rockPrev[:0]
	if rock != nil {
		s.rockPrev = append(s.rockPrev, rock.Columns()...)
	}

	// A wall the map no longer holds is gone; a header past the edge still anchors
	if len(s.caveMovers) > 0 {
		s.caveDoomed = positions.Shift(s.caveMovers, -1, 0, s.caveDoomed[:0])
		s.caveDoomed = slices.DeleteFunc(s.caveDoomed, func(e core.Entity) bool { return !walls.HasEntity(e) })
		s.world.DestroyEntitiesBatch(s.caveDoomed)
	}
	if rock != nil {
		positions.ShiftRock(rockColumn(s.caveProfile(), s.cave.Offset+int64(rock.Width())))
	}
	s.cave.Offset++
	if open := s.cave.Config.Open; open.Ramp > 0 && s.cave.Offset == open.At+int64(open.Ramp) {
		s.world.PushEvent(event.EventCaveOpened, nil)
	}
	if mouth := int64(s.cave.Config.Mouth); mouth > 0 && s.cave.Offset == mouth+int64(s.cave.Config.Ramp) {
		s.world.PushEvent(event.EventCaveEntered, nil)
	}

	s.caveLanded = s.caveLanded[:0]
	land := func(x, y int) {
		idx := y*w + x
		if x < 0 || x >= w || y < 0 || y >= h || s.caveRock[idx] || (x < len(s.rockPrev) && s.rockPrev[x].Rock(y)) {
			return
		}
		s.caveRock[idx] = true
		s.caveLanded = append(s.caveLanded, vmath.Point{X: x, Y: y})
	}
	if rock != nil {
		for x := range min(w, rock.Width()) {
			was, now := s.rockPrev[x], rock.Columns()[x]
			for y := max(was.Ceil, 0); y < min(now.Ceil, h); y++ {
				land(x, y)
			}
			for y := max(now.Floor, 0); y < min(was.Floor, h); y++ {
				land(x, y)
			}
		}
	}
	for _, e := range s.caveMovers {
		if wall, ok := walls.GetComponent(e); ok && wall.BlockMask != component.WallBlockNone {
			pos, _ := positions.GetPosition(e)
			land(pos.X, pos.Y)
		}
	}

	var pushes int64
	for _, pt := range s.caveLanded {
		pushes += s.displaceCave(pt.X, pt.Y, cursors)
	}
	pushes += s.displaceBodies(true)
	s.statPushEvents.Add(pushes)
}

// displaceCave moves what stands where rock arrived a column left and toward the
// channel, the way the rock travels; a composite it reached waits to move as one
// body. Rock that finds a cursor no room crushes it where it stands, and a loose
// glyph goes, unless it is scenery the rock passes in front of. A cursor's cell is
// carried for the scroll to move it to once its steps are done.
func (s *WallSystem) displaceCave(x, y int, cursors []cursorCell) int64 {
	positions := s.world.Positions
	var pushes int64
	for i := range cursors {
		cursor := &cursors[i]
		if cursor.crushed || cursor.x != x || cursor.y != y || !positions.Blocks(vmath.Point{X: x, Y: y}, component.WallBlockCursor) {
			continue
		}
		newX, newY, found := s.caveRoom(x, y, component.WallBlockCursor)
		if !found {
			cursor.crushed = true
			s.world.PushEvent(event.EventCursorCrushed, &event.CursorCrushedPayload{Entity: cursor.entity})
			continue
		}
		cursor.x, cursor.y, cursor.pushed = newX, newY, true
		pushes++
	}

	var entities [parameter.MaxEntitiesPerCell]core.Entity
	n := copy(entities[:], positions.EntitiesAt(vmath.Point{X: x, Y: y}, position.ScopeAll))
	s.caveDoomed = s.caveDoomed[:0]
	for _, e := range entities[:n] {
		// A composite that flies moves whole wherever the rock reached it; any other
		// member is placed by its composite's owner
		if s.world.Components.Cursor.HasEntity(e) || s.world.Components.Wall.HasEntity(e) ||
			s.world.Components.Death.HasEntity(e) || s.reachBody(e, x, y) || s.breaksGold(e, x, y) ||
			s.world.Components.Member.HasEntity(e) {
			continue
		}
		if e.Domain() == core.DomainPlayer && s.world.Components.Glyph.HasEntity(e) {
			if !s.passesWalls(e) {
				s.caveDoomed = append(s.caveDoomed, e)
			}
			continue
		}
		mask := s.getMaskForEntity(e)
		if mask == component.WallBlockNone || !positions.Blocks(vmath.Point{X: x, Y: y}, mask) {
			continue
		}
		if newX, newY, found := s.caveRoom(x, y, mask); found {
			s.world.PlaceEntity(e, newX, newY)
			pushes += sharedCount(e)
			continue
		}
		pushes += s.pushOut(e, x, y, mask)
	}
	s.world.DestroyEntitiesBatch(s.caveDoomed)
	return pushes
}

// caveRoom is where rock arriving at (x, y) sends what it displaces: a column left
// and a row toward its column's nearer opening, else straight left
func (s *WallSystem) caveRoom(x, y int, mask component.WallBlockMask) (int, int, bool) {
	positions := s.world.Positions
	if dy := s.towardChannel(x, y, mask); dy != 0 && !positions.IsBlocked(vmath.Point{X: x - 1, Y: y + dy}, mask) {
		return x - 1, y + dy, true
	}
	if !positions.IsBlocked(vmath.Point{X: x - 1, Y: y}, mask) {
		return x - 1, y, true
	}
	return 0, 0, false
}

// towardChannel is the row step from (x, y) to the nearer open cell of its column,
// toward the middle row on a tie, or 0 when the column is rock throughout
func (s *WallSystem) towardChannel(x, y int, mask component.WallBlockMask) int {
	positions := s.world.Positions
	h := s.world.Resources.Config.MapHeight
	for d := 1; y-d >= 0 || y+d < h; d++ {
		up := y-d >= 0 && !positions.Blocks(vmath.Point{X: x, Y: y - d}, mask)
		down := y+d < h && !positions.Blocks(vmath.Point{X: x, Y: y + d}, mask)
		switch {
		case up && down && 2*y < h, down && !up:
			return 1
		case up:
			return -1
		}
	}
	return 0
}

// --- Box ---

// Box-drawing neighbor bitmask: N=1, E=2, S=4, W=8
const (
	boxNeighborN uint8 = 1
	boxNeighborE uint8 = 2
	boxNeighborS uint8 = 4
	boxNeighborW uint8 = 8
)

// computeBoxChar returns appropriate box character based on neighbor topology
// Uses void-aware arm selection:
// - Edges (1 cardinal void): arms parallel to boundary
// - Corners (2 adjacent voids): arms toward interior walls
// - Inner corners (all cardinals wall, diagonal void): arms toward cardinal neighbors adjacent to void
func (s *WallSystem) computeBoxChar(x, y int, style component.BoxDrawStyle) rune {
	if style == component.BoxDrawNone {
		return 0
	}

	// Unrolled for performance
	var voidBits, wallBits uint8

	if s.hasWallWithStyle(x, y-1, style) {
		wallBits |= boxNeighborN
	} else {
		voidBits |= boxNeighborN
	}
	if s.hasWallWithStyle(x+1, y, style) {
		wallBits |= boxNeighborE
	} else {
		voidBits |= boxNeighborE
	}
	if s.hasWallWithStyle(x, y+1, style) {
		wallBits |= boxNeighborS
	} else {
		voidBits |= boxNeighborS
	}
	if s.hasWallWithStyle(x-1, y, style) {
		wallBits |= boxNeighborW
	} else {
		voidBits |= boxNeighborW
	}

	// Outer perimeter: at least one cardinal void
	if voidBits != 0 {
		var mask uint8
		voidCount := popCount8(voidBits)

		if voidCount == 1 {
			// Edge: arms perpendicular to the single void
			switch voidBits {
			case boxNeighborN, boxNeighborS:
				mask = (boxNeighborE | boxNeighborW) & wallBits
			case boxNeighborE, boxNeighborW:
				mask = (boxNeighborN | boxNeighborS) & wallBits
			}
		} else {
			// Corner (2 adjacent), corridor (2 opposite), peninsula (3): arms toward all walls
			mask = wallBits
		}

		if style == component.BoxDrawDouble {
			return visual.BoxDrawDoubleLUT[mask]
		}
		return visual.BoxDrawSingleLUT[mask]
	}

	// Inner corner, every cardinal a wall: a diagonal void joins the two cardinals
	// beside it, which keeps the wall's line unbroken
	var mask uint8

	if !s.hasWallWithStyle(x+1, y-1, style) {
		mask |= boxNeighborN | boxNeighborE
	}
	if !s.hasWallWithStyle(x+1, y+1, style) {
		mask |= boxNeighborS | boxNeighborE
	}
	if !s.hasWallWithStyle(x-1, y+1, style) {
		mask |= boxNeighborS | boxNeighborW
	}
	if !s.hasWallWithStyle(x-1, y-1, style) {
		mask |= boxNeighborN | boxNeighborW
	}

	if mask == 0 {
		return 0 // True interior (all 8 neighbors are walls)
	}

	if style == component.BoxDrawDouble {
		return visual.BoxDrawDoubleLUT[mask]
	}
	return visual.BoxDrawSingleLUT[mask]
}

func popCount8(b uint8) int {
	b = b - ((b >> 1) & 0x55)
	b = (b & 0x33) + ((b >> 2) & 0x33)
	return int((b + (b >> 4)) & 0x0F)
}

// hasWallWithStyle reports whether a wall drawn in style stands at (x, y), by the
// index's plane of that kind
func (s *WallSystem) hasWallWithStyle(x, y int, style component.BoxDrawStyle) bool {
	kind := component.BoxKind(style)
	return kind != 0 && s.world.Positions.Blocks(vmath.Point{X: x, Y: y}, kind)
}

func (s *WallSystem) invalidateBoxNeighbors(x, y int) {
	config := s.world.Resources.Config
	offsets := [4][2]int{{0, -1}, {1, 0}, {0, 1}, {-1, 0}}
	var entities [parameter.MaxEntitiesPerCell]core.Entity

	for _, off := range offsets {
		nx, ny := x+off[0], y+off[1]
		if nx < 0 || nx >= config.MapWidth || ny < 0 || ny >= config.MapHeight {
			continue
		}

		count := copy(entities[:], s.world.Positions.EntitiesAt(vmath.Point{X: nx, Y: ny}, position.ScopeShared))
		for i := range count {
			e := entities[i]
			wall, ok := s.world.Components.Wall.GetComponent(e)
			if !ok || wall.BoxStyle == component.BoxDrawNone {
				continue
			}
			wall.Rune = s.computeBoxChar(nx, ny, wall.BoxStyle)
			s.world.Components.Wall.SetComponent(e, wall)
		}
	}
}

// genRecordLen is the generator's binary record, rand.PCG's "pcg:" and two words
const genRecordLen = 20

// SaveShared carries what the stores and RandResource cannot: the generator's
// position, then, only while a cave stands, its profile, period, phase and offset,
// from which a load lays its rock; a capture with no cave carries the generator
// alone.
func (s *WallSystem) SaveShared() ([]byte, error) {
	if s.genPCG == nil {
		return nil, errors.New("wall: generator is not initialized")
	}
	gen, err := s.genPCG.MarshalBinary()
	if err != nil || !s.cave.Active {
		return gen, err
	}
	cave, err := json.Marshal(s.cave)
	if err != nil {
		return nil, err
	}
	return append(gen, cave...), nil
}

// LoadShared resumes the generator and the cave at a captured position. The Rand
// wrapper reads through the same source, so no rewrap is needed.
func (s *WallSystem) LoadShared(data []byte) error {
	if s.genPCG == nil {
		return errors.New("wall: generator is not initialized")
	}
	gen, rest := data[:min(len(data), genRecordLen)], data[min(len(data), genRecordLen):]
	var cave caveState
	if len(rest) > 0 {
		if err := json.Unmarshal(rest, &cave); err != nil {
			return fmt.Errorf("wall: cave: %w", err)
		}
		if err := cave.validate(); err != nil {
			return err
		}
	}
	if err := s.genPCG.UnmarshalBinary(gen); err != nil {
		return fmt.Errorf("wall: generator state: %w", err)
	}
	if !cave.Active {
		s.liftCave()
		return nil
	}
	s.cave = cave
	s.layRock()
	return nil
}

// validate accepts exactly the standing caves a start and its steps leave behind
func (c caveState) validate() error {
	if !c.Active {
		return errors.New("wall: a record carries a cave only while one runs")
	}
	if err := c.Config.Validate(); err != nil {
		return fmt.Errorf("wall: %w", err)
	}
	limit := caveRate(parameter.CaveMaxSpeed)
	if p := c.Pace; p.From < 0 || p.From > limit || p.To < 0 || p.To > limit || p.Span < 0 || p.Done < 0 ||
		p.Span > 0 && p.Done >= p.Span || p.Span == 0 && (p.From != 0 || p.Done != 0) ||
		c.Phase < 0 || c.Phase >= vmath.CellSpan || c.Offset < 0 || c.Offset > cave.MaxColumn || c.Mask == component.WallBlockNone {
		return errors.New("wall: cave scroll out of range")
	}
	if _, ok := pattern.ParseArtPreset(c.Art); c.Art != "" && !ok {
		return fmt.Errorf("wall: unknown stone art %q", c.Art)
	}
	return nil
}

type wallLocal struct {
	Shared    []byte        `json:"shared"`
	Pending   []vmath.Point `json:"pending,omitempty"`
	EveryTick bool          `json:"every_tick"`
}

// SaveLocal is the shared record plus the push checks still owed.
func (s *WallSystem) SaveLocal() ([]byte, error) {
	shared, err := s.SaveShared()
	if err != nil {
		return nil, err
	}
	return json.Marshal(wallLocal{Shared: shared, Pending: s.pendingPushChecks, EveryTick: s.pushCheckEveryTick})
}

func (s *WallSystem) LoadLocal(data []byte) error {
	var l wallLocal
	if err := json.Unmarshal(data, &l); err != nil {
		return fmt.Errorf("wall: %w", err)
	}
	s.pendingPushChecks, s.pushCheckEveryTick = append(s.pendingPushChecks[:0], l.Pending...), l.EveryTick
	return s.LoadShared(l.Shared)
}
