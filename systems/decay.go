package systems

import (
	"math/rand"
	"sync"
	"time"

	"github.com/lixenwraith/vi-fighter/components"
	"github.com/lixenwraith/vi-fighter/constants"
	"github.com/lixenwraith/vi-fighter/core"
	"github.com/lixenwraith/vi-fighter/engine"
	"github.com/lixenwraith/vi-fighter/events"
)

// DecaySystem handles character decay animation and logic
type DecaySystem struct {
	mu    sync.RWMutex
	world *engine.World

	// Internal state (migrated from GameState)
	timerActive bool
	nextTime    time.Time
	animating   bool
	startTime   time.Time

	// Per-frame tracking
	currentRow         int
	decayedThisFrame   map[core.Entity]bool
	processedGridCells map[int]bool // Key is flat index: (y * gameWidth) + x
}

// NewDecaySystem creates a new decay system
func NewDecaySystem(world *engine.World) *DecaySystem {
	return &DecaySystem{
		world:              world,
		decayedThisFrame:   make(map[core.Entity]bool),
		processedGridCells: make(map[int]bool),
	}
}

// Priority returns the system's priority
func (s *DecaySystem) Priority() int {
	return constants.PriorityDecay
}

// EventTypes returns the event types DecaySystem handles
func (s *DecaySystem) EventTypes() []events.EventType {
	return []events.EventType{
		events.EventPhaseChange,
	}
}

// HandleEvent processes decay-related events
func (s *DecaySystem) HandleEvent(world *engine.World, event events.GameEvent) {
	if event.Type == events.EventPhaseChange {
		if payload, ok := event.Payload.(*events.PhaseChangePayload); ok {
			if payload.NewPhase == int(engine.PhaseDecayWait) {
				s.startDecayTimer(world, event.Timestamp)
			}
		}
	} else if event.Type == events.EventGameReset {
		s.mu.Lock()
		s.timerActive = false
		s.animating = false
		s.nextTime = time.Time{}
		s.startTime = time.Time{}
		s.currentRow = 0
		clear(s.decayedThisFrame)
		clear(s.processedGridCells)
		s.mu.Unlock()
	}
}

// Update runs the decay system logic
func (s *DecaySystem) Update(world *engine.World, dt time.Duration) {
	timeRes := engine.MustGetResource[*engine.TimeResource](world.Resources)
	now := timeRes.GameTime

	s.mu.Lock()
	timerActive := s.timerActive
	nextTime := s.nextTime
	animating := s.animating
	s.mu.Unlock()

	// Timer expiration check
	if timerActive && now.After(nextTime) {
		s.triggerAnimation(world, now)
		return
	}

	// Animation update
	if animating {
		s.updateAnimation(world, dt)
	}
}

// pushEvent is resource event wrapper
func (s *DecaySystem) pushEvent(eventType events.EventType, payload any, now time.Time) {
	stateRes := engine.MustGetResource[*engine.GameStateResource](s.world.Resources)
	eqRes := engine.MustGetResource[*engine.EventQueueResource](s.world.Resources)
	event := events.GameEvent{
		Type:      eventType,
		Payload:   payload,
		Frame:     stateRes.State.GetFrameNumber(),
		Timestamp: now,
	}
	eqRes.Queue.Push(event)
}

// startDecayTimer calculates interval based on heat and starts timer
func (s *DecaySystem) startDecayTimer(world *engine.World, now time.Time) {
	cursorRes := engine.MustGetResource[*engine.CursorResource](world.Resources)

	heatValue := 0
	if hc, ok := world.Heats.Get(cursorRes.Entity); ok {
		heatValue = int(hc.Current.Load())
	}

	// Heat-based interval calculation
	heatPercentage := float64(heatValue) / float64(constants.MaxHeat)
	if heatPercentage > 1.0 {
		heatPercentage = 1.0
	}
	if heatPercentage < 0.0 {
		heatPercentage = 0.0
	}

	intervalSeconds := constants.DecayIntervalBaseSeconds - constants.DecayIntervalRangeSeconds*heatPercentage
	interval := time.Duration(intervalSeconds * float64(time.Second))

	s.mu.Lock()
	s.timerActive = true
	s.nextTime = now.Add(interval)
	s.mu.Unlock()
}

// triggerAnimation starts decay animation
func (s *DecaySystem) triggerAnimation(world *engine.World, now time.Time) {
	s.mu.Lock()
	s.timerActive = false
	s.animating = true
	s.startTime = now
	s.currentRow = 0
	clear(s.decayedThisFrame)
	s.mu.Unlock()

	s.spawnDecayEntities(world)
	s.pushEvent(events.EventDecayStart, nil, now)
}

// updateAnimation progresses the decay animation
func (s *DecaySystem) updateAnimation(world *engine.World, dt time.Duration) {
	timeRes := engine.MustGetResource[*engine.TimeResource](world.Resources)
	now := timeRes.GameTime

	// Use Delta Time (dt) for physics integration
	s.updateDecayEntities(world, dt.Seconds())

	// Check entity count from the Store to prevents "Zombie Phase" by ensuring phase ends exactly when entities are gone
	count := world.Decays.Count()
	if count == 0 {
		s.mu.Lock()
		s.currentRow = 0
		s.animating = false
		s.startTime = time.Time{}
		s.mu.Unlock()

		// Ensure cleanup of any artifacts
		s.cleanupDecayEntities(world)
		s.pushEvent(events.EventDecayComplete, nil, now)
	}
}

// spawnDecayEntities creates one decay entity per column
func (s *DecaySystem) spawnDecayEntities(world *engine.World) {
	config := engine.MustGetResource[*engine.ConfigResource](world.Resources)
	gameWidth := config.GameWidth

	// Spawn one decay entity per column for full-width coverage
	for column := 0; column < gameWidth; column++ {
		speed := constants.DecayMinSpeed + rand.Float64()*(constants.DecayMaxSpeed-constants.DecayMinSpeed)
		char := constants.AlphanumericRunes[rand.Intn(len(constants.AlphanumericRunes))]

		entity := world.CreateEntity()

		world.Positions.Add(entity, components.PositionComponent{X: column, Y: 0})
		// Initialize DecayComponent with PreciseX/Y float overlay and coordinate history
		world.Decays.Add(entity, components.DecayComponent{
			PreciseX:      float64(column),
			PreciseY:      0.0,
			Speed:         speed,
			Char:          char,
			LastChangeRow: -1,
			LastIntX:      -1,
			LastIntY:      -1,
			PrevPreciseX:  float64(column),
			PrevPreciseY:  0.0,
		})
	}
}

// updateDecayEntities updates entity positions and applies decay
func (s *DecaySystem) updateDecayEntities(world *engine.World, dtSeconds float64) {
	config := engine.MustGetResource[*engine.ConfigResource](world.Resources)
	gameHeight := config.GameHeight
	gameWidth := config.GameWidth

	if dtSeconds > 0.1 {
		dtSeconds = 0.1
	}

	decayEntities := world.Decays.All()

	// Clear frame deduplication maps
	for k := range s.processedGridCells {
		delete(s.processedGridCells, k)
	}

	var collisionBuf [constants.MaxEntitiesPerCell]core.Entity

	for _, entity := range decayEntities {
		fall, ok := world.Decays.Get(entity)
		if !ok {
			continue
		}

		pos, hasPos := world.Positions.Get(entity)
		if !hasPos {
			continue
		}

		// Physics Integration: Update float position (overlay state)
		startY := fall.PreciseY
		fall.PreciseY += fall.Speed * dtSeconds
		fall.PrevPreciseY = startY

		// Destroy if entity falls below game area
		if fall.PreciseY >= float64(gameHeight) {
			world.DestroyEntity(entity)
			continue
		}

		// Swept Traversal: Check all rows between previous and current position for collisions
		y1 := int(startY)
		y2 := int(fall.PreciseY)

		startRow, endRow := y1, y2
		if y1 > y2 {
			startRow, endRow = y2, y1
		}
		if startRow < 0 {
			startRow = 0
		}
		if endRow >= gameHeight {
			endRow = gameHeight - 1
		}

		col := int(fall.PreciseX)

		// Check each traversed row for entity collisions
		for row := startRow; row <= endRow; row++ {
			// Coordinate latch: skip if already processed this exact coordinate
			if col == fall.LastIntX && row == fall.LastIntY {
				continue
			}
			if col < 0 || col >= gameWidth {
				continue
			}

			// Frame deduplication: skip if this cell was already processed this frame
			flatIdx := (row * gameWidth) + col
			if s.processedGridCells[flatIdx] {
				continue
			}

			// Query entities at position using zero-alloc buffer
			n := world.Positions.GetAllAtInto(col, row, collisionBuf[:])

			// Process collisions with self-exclusion
			for i := 0; i < n; i++ {
				targetEntity := collisionBuf[i]
				if targetEntity == 0 || targetEntity == entity {
					continue // Self-exclusion
				}

				// Entity deduplication: skip if already hit this frame
				s.mu.RLock()
				alreadyHit := s.decayedThisFrame[targetEntity]
				s.mu.RUnlock()

				if alreadyHit {
					continue
				}

				if world.Nuggets.Has(targetEntity) {
					if char, ok := world.Characters.Get(targetEntity); ok {
						timeRes := engine.MustGetResource[*engine.TimeResource](world.Resources)
						s.pushEvent(events.EventFlashRequest, &events.FlashRequestPayload{
							X: col, Y: row, Char: char.Rune,
						}, timeRes.GameTime)
					}
					// Signal nugget destruction to NuggetSystem
					timeRes := engine.MustGetResource[*engine.TimeResource](world.Resources)
					s.pushEvent(events.EventNuggetDestroyed, &events.NuggetDestroyedPayload{
						Entity: targetEntity,
					}, timeRes.GameTime)
					world.DestroyEntity(targetEntity)
				} else {
					s.applyDecayToCharacter(world, targetEntity)
				}

				s.mu.Lock()
				s.decayedThisFrame[targetEntity] = true
				s.mu.Unlock()
			}

			s.processedGridCells[flatIdx] = true
		}

		// Coordinate Latch Update: Track last processed position to prevent re-processing
		fall.LastIntX = col
		fall.LastIntY = int(fall.PreciseY)

		// Visual character randomization (digital-rain effect)
		currentRow := int(fall.PreciseY)
		if currentRow != fall.LastChangeRow {
			fall.LastChangeRow = currentRow
			if currentRow > 0 && rand.Float64() < constants.DecayChangeChance {
				fall.Char = constants.AlphanumericRunes[rand.Intn(len(constants.AlphanumericRunes))]
			}
		}

		fall.PrevPreciseX = fall.PreciseX

		// Grid Sync Protocol: Update PositionStore if integer position changed
		newGridY := int(fall.PreciseY)
		if newGridY != pos.Y {
			world.Positions.Add(entity, components.PositionComponent{X: pos.X, Y: newGridY})
		}

		world.Decays.Add(entity, fall)
	}
}

// applyDecayToCharacter applies decay logic to a single character entity
func (s *DecaySystem) applyDecayToCharacter(world *engine.World, entity core.Entity) {
	seq, ok := world.Sequences.Get(entity)
	if !ok {
		return
	}

	// TODO: change to protection from hard-code inter-system logic
	// Don't decay gold sequences
	if seq.Type == components.SequenceGold {
		return
	}

	// Apply decay logic
	if seq.Level > components.LevelDark {
		// Reduce level by 1 when not dark
		seq.Level--
		world.Sequences.Add(entity, seq)

		// Update character semantic info (renderer resolves color)
		if char, ok := world.Characters.Get(entity); ok {
			char.SeqLevel = seq.Level
			world.Characters.Add(entity, char)
		}
	} else {
		// Dark level decay color chain: Blue → Green → Red → destroy
		if seq.Type == components.SequenceBlue {
			seq.Type = components.SequenceGreen
			seq.Level = components.LevelBright
			world.Sequences.Add(entity, seq)
			if char, ok := world.Characters.Get(entity); ok {
				char.SeqType = seq.Type
				char.SeqLevel = seq.Level
				world.Characters.Add(entity, char)
			}
		} else if seq.Type == components.SequenceGreen {
			seq.Type = components.SequenceRed
			seq.Level = components.LevelBright
			world.Sequences.Add(entity, seq)
			if char, ok := world.Characters.Get(entity); ok {
				char.SeqType = seq.Type
				char.SeqLevel = seq.Level
				world.Characters.Add(entity, char)
			}
		} else {
			// Red at LevelDark - spawn flash then remove entity
			if pos, ok := world.Positions.Get(entity); ok {
				if char, ok := world.Characters.Get(entity); ok {
					timeRes := engine.MustGetResource[*engine.TimeResource](world.Resources)
					s.pushEvent(events.EventFlashRequest, &events.FlashRequestPayload{
						X: pos.X, Y: pos.Y, Char: char.Rune,
					}, timeRes.GameTime)
				}
			}
			world.DestroyEntity(entity)
		}
	}
}

// cleanupDecayEntities removes all decay entities
func (s *DecaySystem) cleanupDecayEntities(world *engine.World) {
	entities := world.Decays.All()
	for _, entity := range entities {
		world.DestroyEntity(entity)
	}

	s.mu.Lock()
	clear(s.decayedThisFrame)
	s.mu.Unlock()
}

// TriggerDecayAnimation is called by ClockScheduler to start decay animation
func (s *DecaySystem) TriggerDecayAnimation(world *engine.World) {
	s.mu.Lock()
	s.currentRow = 0
	// Reset the decay tracking map for the new animation sequence
	clear(s.decayedThisFrame)
	s.mu.Unlock()

	// Spawn falling decay entities
	s.spawnDecayEntities(world)
}