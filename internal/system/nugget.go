package system

import (
	"encoding/json"
	"fmt"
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

// nuggetClear is the body exclusion about a nugget's cell
var nuggetClear = vmath.Footprint{
	Width: 2*parameter.BodyExclusionX + 1, Height: 2*parameter.BodyExclusionY + 1,
	HeaderX: parameter.BodyExclusionX, HeaderY: parameter.BodyExclusionY,
}

// NuggetSystem owns one participant's personal nugget lifecycle.
type NuggetSystem struct {
	world *engine.World

	rng *vmath.FastRand

	lastSpawnAttempt   time.Time
	activeNuggetEntity core.Entity

	statActive        *atomic.Bool
	statSpawned       *atomic.Int64
	statCollected     *atomic.Int64
	statJumps         *atomic.Int64
	statSpawnFailures *atomic.Int64
	rejects           rejectionTelemetry

	toggle
}

// NewNuggetSystem creates a new nugget system
func NewNuggetSystem(world *engine.World) engine.System {
	s := &NuggetSystem{
		world: world,
	}

	s.statActive = world.Resources.Status.Bools.Get("nugget.active")
	s.statSpawned = world.Resources.Status.Ints.Get("nugget.spawned")
	s.statCollected = world.Resources.Status.Ints.Get("nugget.collected")
	s.statJumps = world.Resources.Status.Ints.Get("nugget.jumps")
	s.statSpawnFailures = world.Resources.Status.Ints.Get("nugget.spawn_failures")
	s.rejects = newRejectionTelemetry(world.Resources.Status, "nugget")

	return s
}

// Init resets session state for new game
func (s *NuggetSystem) Init() {
	s.rng = s.world.Rand(core.DomainPlayer, s.Name())
	s.lastSpawnAttempt = time.Time{}
	s.activeNuggetEntity = 0
	s.statActive.Store(false)
	s.statSpawned.Store(0)
	s.statCollected.Store(0)
	s.statJumps.Store(0)
	s.statSpawnFailures.Store(0)
	s.rejects.Reset()
	s.enabled = true
}

// Name returns system's name
func (s *NuggetSystem) Name() string {
	return "nugget"
}

// Priority returns the system's priority
func (s *NuggetSystem) Priority() int {
	return parameter.PriorityNugget
}

// EventTypes returns the event types NuggetSystem handles
func (s *NuggetSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventNuggetJumpRequest,
		event.EventNuggetCollected,
		event.EventNuggetDestroyed,
		event.EventMetaSystemCommandRequest,
	}
}

// HandleEvent processes nugget-related events
func (s *NuggetSystem) HandleEvent(ev event.GameEvent) {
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
	case event.EventNuggetJumpRequest:
		if payload, ok := ev.Payload.(*event.NuggetJumpRequestPayload); ok {
			if cursor := s.world.ResolveOwnedCursor(payload.Entity); cursor != 0 {
				s.handleJumpRequest(cursor)
			} else {
				s.rejects.cursor.Add(1)
			}
		}

	case event.EventNuggetCollected:
		if payload, ok := ev.Payload.(*event.NuggetCollectedPayload); ok {
			if s.activeNuggetEntity == payload.Entity {
				s.activeNuggetEntity = 0
			}
		}
		s.statCollected.Add(1)

	case event.EventNuggetDestroyed:
		if payload, ok := ev.Payload.(*event.NuggetDestroyedPayload); ok {
			if s.activeNuggetEntity == payload.Entity {
				s.activeNuggetEntity = 0
			}
		}
	}
}

// Update runs the nugget system logic
func (s *NuggetSystem) Update() {
	// A nugget is a player's own, and a viewer's world has no player
	if !s.enabled || s.world.Watches() {
		return
	}

	now := s.world.Resources.Time.GameTime

	// Validate active nugget still exists
	if s.activeNuggetEntity != 0 && !s.world.Components.Nugget.HasEntity(s.activeNuggetEntity) {
		s.activeNuggetEntity = 0
	}

	// Check for auto-collection (ember/shield area or exact co-location)
	if s.activeNuggetEntity != 0 {
		nuggetPos, ok := s.world.Positions.GetPosition(s.activeNuggetEntity)
		if ok {
			if cursor := s.collectionCursor(nuggetPos.X, nuggetPos.Y); cursor != 0 {
				s.collectNugget(cursor)
			}
		}
	}

	// Spawn if no active nugget and cooldown elapsed
	if s.activeNuggetEntity == 0 {
		s.statActive.Store(false)
		if now.Sub(s.lastSpawnAttempt) >= parameter.NuggetSpawnInterval {
			s.lastSpawnAttempt = now
			s.spawnNugget()
		}
		return
	}

	// Emit beacon when interval elapses
	if !timerRunning(s.world, s.activeNuggetEntity, component.TimerCooldown) {
		if nuggetPos, posOk := s.world.Positions.GetPosition(s.activeNuggetEntity); posOk {
			s.emitBeacon(nuggetPos.X, nuggetPos.Y)
		}
		armTimer(s.world, s.activeNuggetEntity, component.TimerCooldown, parameter.NuggetBeaconInterval)
	}

	s.statActive.Store(true)
}

// handleJumpRequest attempts to jump one cursor to the active nugget.
func (s *NuggetSystem) handleJumpRequest(cursorEntity core.Entity) {
	// 1. Check Active Nugget
	nuggetEntity := s.activeNuggetEntity

	if nuggetEntity == 0 {
		return
	}

	// 2. Get Nugget Positions
	nuggetPos, ok := s.world.Positions.GetPosition(nuggetEntity)
	if !ok {
		// Stale reference - clear it
		if s.activeNuggetEntity == nuggetEntity {
			s.activeNuggetEntity = 0
		}
		return
	}

	// 3. Move Cursor; the jump is answered locally and crosses unchanged (D-18)
	s.world.PushCursorMove(cursorEntity, nuggetPos.X, nuggetPos.Y)

	// 4. Pay Energy Cost (spend, non-convergent)
	s.world.PushLocal(event.EventEnergyAddRequest, &event.EnergyAddPayload{
		Entity:     cursorEntity,
		Delta:      parameter.NuggetJumpCostPercent,
		Percentage: true,
		Type:       component.EnergyDeltaSpend,
	})

	// 5. Collect nugget that overlaps with cursor
	s.collectNugget(cursorEntity)

	// 6. Update stats
	s.statJumps.Add(1)
}

// emitBeacon plays a materialize over the personal nugget; nothing spawns when it ends
func (s *NuggetSystem) emitBeacon(x, y int) {
	s.world.PushLocal(event.EventMaterializeRequest, &event.MaterializeRequestPayload{
		X: x, Y: y, Type: component.SpawnTypeNugget,
	})
}

// spawnNugget creates a personal nugget at a random valid position.
func (s *NuggetSystem) spawnNugget() {
	cell, ok := s.findCell()
	if !ok {
		s.statSpawnFailures.Add(1)
		return
	}

	entity := s.world.CreateEntity(core.DomainPlayer)
	s.world.Positions.SetPosition(entity, cell)

	randomChar := parameter.AlphanumericRunes[s.rng.Intn(len(parameter.AlphanumericRunes))]
	s.world.Components.Nugget.SetComponent(entity, component.NuggetComponent{Char: randomChar})
	// Render component
	s.world.Components.Sigil.SetComponent(entity, component.SigilComponent{
		Rune:  randomChar,
		Color: visual.RgbNuggetOrange,
	})

	s.activeNuggetEntity = entity

	s.statSpawned.Add(1)

	// The beacon announces the spawn and repeats each interval
	s.emitBeacon(cell.X, cell.Y)
	armTimer(s.world, entity, component.TimerCooldown, parameter.NuggetBeaconInterval)
}

// findCell draws an empty cell for a nugget past the cursor's exclusion and its reach:
// the first off the cursor's rows and columns and clear of a body by its exclusion,
// else, where a tight field leaves none, the best drawn, clear of the body before off
// the cursor's lines
func (s *NuggetSystem) findCell() (cell component.PositionComponent, found bool) {
	config := s.world.Resources.Config
	cursor := s.world.ResolveOwnedCursor(s.world.Resources.Player.Entity)
	cursorPos, ok := s.world.CursorCell(cursor)
	if !ok {
		return cell, false
	}

	const offLines, offBody = 1, 2
	best := -1
	for range parameter.NuggetMaxAttempts {
		at := component.PositionComponent{X: s.rng.Intn(config.MapWidth), Y: s.rng.Intn(config.MapHeight)}
		farX := vmath.IntAbs(at.X-cursorPos.X) > parameter.CursorExclusionX
		farY := vmath.IntAbs(at.Y-cursorPos.Y) > parameter.CursorExclusionY
		if !farX && !farY || cursorCollects(s.world, cursor, cursorPos.X, cursorPos.Y, at.X, at.Y) ||
			s.world.Positions.IsBlocked(at, component.WallBlockSpawn) || s.world.Positions.HasAnyEntityAt(at, position.ScopeAll) {
			continue
		}
		rank := 0
		if farX && farY {
			rank |= offLines
		}
		if !s.world.Positions.Devoured(nuggetClear.At(at.X, at.Y)) {
			rank |= offBody
		}
		if rank > best {
			cell, best = at, rank
		}
		if rank == offLines|offBody {
			break
		}
	}
	return cell, best >= 0
}

// collectNugget rewards the cursor that collected the active nugget.
func (s *NuggetSystem) collectNugget(cursor core.Entity) {
	s.world.PushLocal(event.EventSoundRequest, &event.SoundRequestPayload{
		Name: parameter.SoundWhoosh,
	})

	s.world.DestroyEntity(s.activeNuggetEntity)

	s.world.PushLocal(event.EventHeatAddRequest, &event.HeatAddRequestPayload{
		Entity: cursor,
		Delta:  parameter.NuggetHeatIncrease,
	})

	s.activeNuggetEntity = 0
	s.statCollected.Add(1)
}

// collectionCursor returns the local cursor when its personal collection area contains
// the nugget. The area is keyed to the D-18 prediction, which is where the renderer
// draws the shield and the ember: absorption is wholly player-domain — the heat it
// pays is owner-authored and crosses nothing — so waiting for the announced cell
// would delay it by a playout lead for no shared outcome.
func (s *NuggetSystem) collectionCursor(nuggetX, nuggetY int) core.Entity {
	cursor := s.world.ResolveOwnedCursor(s.world.Resources.Player.Entity)
	cursorPos, ok := s.world.CursorCell(cursor)
	if !ok {
		return 0
	}

	if cursorCollects(s.world, cursor, cursorPos.X, cursorPos.Y, nuggetX, nuggetY) {
		return cursor
	}
	return 0
}

type nuggetLocal struct {
	LastSpawnAttempt time.Time   `json:"last_spawn_attempt"`
	Active           core.Entity `json:"active"`
}

func (s *NuggetSystem) SaveLocal() ([]byte, error) {
	return json.Marshal(nuggetLocal{LastSpawnAttempt: s.lastSpawnAttempt, Active: s.activeNuggetEntity})
}

func (s *NuggetSystem) LoadLocal(data []byte) error {
	var l nuggetLocal
	if err := json.Unmarshal(data, &l); err != nil {
		return fmt.Errorf("nugget: %w", err)
	}
	s.lastSpawnAttempt, s.activeNuggetEntity = l.LastSpawnAttempt, l.Active
	return nil
}
