package system

import (
	"math"
	"slices"
	"sync/atomic"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vmath"
	"github.com/lixenwraith/vmath/physics"
)

// snakeLateralOffsets are the perpendicular offsets of a segment's three members
var snakeLateralOffsets = [3]int{0, -1, 1}

// SnakeSystem manages snake entity lifecycle
type SnakeSystem struct {
	world *engine.World

	// Telemetry
	statActive          *atomic.Bool
	statCount           *atomic.Int64
	statProtected       *atomic.Int64
	statProtectedPlayer *atomic.Int64
	lifecycle           lifecycleTelemetry
	motion              bounceTelemetry
	sweep               cellSweep
	resolved            []resolvedSegment // one body's segments, reused each tick

	toggle
}

func NewSnakeSystem(world *engine.World) engine.System {
	s := &SnakeSystem{
		world: world,
	}

	s.statActive = world.Resources.Status.Bools.Get("snake.active")
	s.statCount = world.Resources.Status.Ints.Get("snake.count")
	s.statProtected = world.Resources.Status.Ints.Get("snake.protected_rejects")
	s.statProtectedPlayer = world.Resources.Status.Ints.Get("snake.protected_player_rejects")
	s.lifecycle = newLifecycleTelemetry(world.Resources.Status, "snake")
	s.motion = newBounceTelemetry(world.Resources.Status, "snake")

	return s
}

func (s *SnakeSystem) Init() {
	s.statActive.Store(false)
	s.statCount.Store(0)
	s.statProtected.Store(0)
	s.statProtectedPlayer.Store(0)
	s.lifecycle.Reset()
	s.motion.Reset()
	s.enabled = true
}

func (s *SnakeSystem) Name() string {
	return "snake"
}

func (s *SnakeSystem) Priority() int {
	return parameter.PrioritySnake
}

func (s *SnakeSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventSnakeSpawnRequest,
		event.EventSpeciesLandRequest,
		event.EventSnakeCancelRequest,
		event.EventCompositeIntegrityBreach,
		event.EventSpeciesKilled,
		event.EventMetaSystemCommandRequest,
	}
}

func (s *SnakeSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
	}
	if ev.Type == event.EventSpeciesKilled {
		if payload, ok := ev.Payload.(*event.SpeciesKilledPayload); ok && payload.Species == component.SpeciesSnake {
			s.lifecycle.RecordKill(s.world, payload.KillerEntity)
		}
		return
	}

	request, spawn := s.spawnRequest(ev)
	if !s.enabled {
		if spawn {
			s.lifecycle.spawnFailures.Add(1)
		}
		return
	}
	if spawn {
		s.spawnSnake(request)
		return
	}

	switch ev.Type {
	case event.EventSnakeCancelRequest:
		s.lifecycle.despawned.Add(int64(s.world.Components.Snake.CountEntities()))
		s.terminateAll()

	case event.EventCompositeIntegrityBreach:
		if payload, ok := ev.Payload.(*event.CompositeIntegrityBreachPayload); ok {
			if payload.Behavior == component.BehaviorSnake {
				s.handleIntegrityBreach(payload)
			}
		}
	}
}

func (s *SnakeSystem) Update() {
	if !s.enabled {
		return
	}

	dt := s.world.Resources.Time.DeltaTime
	dtSec := min(dt.Seconds(), parameter.MaxSimulationDeltaSeconds)

	snakes := s.world.Components.Snake
	snakeEntities := snakes.Entities()
	activeCount := 0

	for _, rootEntity := range snakeEntities {
		snakeComp, ok := snakes.GetPtr(rootEntity)
		if !ok {
			continue
		}

		// Validate head exists
		if !s.world.Components.Header.HasEntity(snakeComp.HeadEntity) {
			s.lifecycle.despawned.Add(1)
			s.terminateSnake(rootEntity, component.DeathSilent)
			continue
		}

		headComp, ok := s.world.Components.SnakeHead.GetPtr(snakeComp.HeadEntity)
		if !ok {
			s.lifecycle.despawned.Add(1)
			s.terminateSnake(rootEntity, component.DeathSilent)
			continue
		}

		// Head combat state
		// Growth can append Combat components later in this iteration, so keep the
		// head value detached until the growth phase has finished.
		headCombat, ok := s.world.Components.Combat.GetComponent(snakeComp.HeadEntity)
		if !ok {
			continue
		}

		// Check head death (unshielded and HP <= 0)
		if !snakeComp.IsShielded && headCombat.HitPoints <= 0 {
			s.handleSnakeDeath(rootEntity, snakeComp, headCombat.LastDamagedBy)
			continue
		}

		// Process spawn sequence
		if !snakeComp.SpawnComplete {
			s.processSpawnSequence(snakeComp, headComp)
		}

		// A stunned head stays put; a displaced one coasts without steering, as the
		// other composite movers do, so a knockback carries
		if !headCombat.Held() {
			s.updateHeadMovement(snakeComp.HeadEntity, headComp, headCombat.RemainingKineticImmunity == 0, dtSec)
		}

		// Sync head members to header position (CompositeSystem already ran this tick)
		if headPos, ok := s.world.Positions.GetPosition(snakeComp.HeadEntity); ok {
			headHeader, ok := s.world.Components.Header.GetComponent(snakeComp.HeadEntity)
			if ok {
				for _, member := range headHeader.MemberEntries {
					if member.Entity == 0 {
						continue
					}
					newX := headPos.X + member.OffsetX
					newY := headPos.Y + member.OffsetY
					s.world.Positions.SetPosition(member.Entity, component.PositionComponent{X: newX, Y: newY})
				}
			}
		}

		// Update trail
		s.updateTrail(snakeComp.HeadEntity, headComp)

		// Process body if exists
		if snakeComp.BodyEntity != 0 && s.world.Components.Header.HasEntity(snakeComp.BodyEntity) {
			// Sync body header position to head (body header has SkipPositionSync, CompositeSystem won't update it; keep spatial queries consistent)
			if headPos, ok := s.world.Positions.GetPosition(snakeComp.HeadEntity); ok {
				s.world.Positions.SetPosition(snakeComp.BodyEntity, component.PositionComponent{
					X: headPos.X, Y: headPos.Y,
				})
			}

			bodyComp, ok := s.world.Components.SnakeBody.GetPtr(snakeComp.BodyEntity)
			if ok {
				// Resolve living members from HeaderComponent (single source of truth) and emit deaths for HP<=0 members in one pass
				resolved := s.resolveAndProcessCombat(snakeComp.BodyEntity, len(bodyComp.Segments))

				// Update segment rest positions from trail
				s.updateSegmentRestPositions(headComp, bodyComp)

				// Cascade disconnection from first dead segment
				s.checkConnectivity(snakeComp.BodyEntity, bodyComp, resolved)

				// Apply spring physics to living connected members
				s.applyBodySpringPhysics(bodyComp, headComp, resolved, dtSec)

				// Update shield state from resolved liveness
				s.updateShieldState(snakeComp, bodyComp, resolved)
			}
		} else {
			// No body: unshield head
			if snakeComp.IsShielded {
				snakeComp.IsShielded = false
			}
		}

		// A shield wards the head and, as enrage does, refuses every knockback; the
		// kinetic window then means only displacement, which steering reads
		if snakeComp.IsShielded {
			headCombat.Status[component.StatusWard] = component.Status{Remaining: parameter.CombatDamageImmunityDuration}
		}
		headCombat.IsEnraged = snakeComp.IsShielded

		// Process interactions
		s.handleInteractions(snakeComp)

		// Process growth
		s.processGrowth(snakeComp, headComp)

		s.world.Components.Combat.SetComponent(snakeComp.HeadEntity, headCombat)

		activeCount++
	}

	s.statCount.Store(int64(activeCount))
	s.statActive.Store(activeCount > 0)
}

// spawnRequest reads a request for a snake: its own spawn request, or a land request
// naming it, at that request's defaults
func (s *SnakeSystem) spawnRequest(ev event.GameEvent) (*event.SnakeSpawnRequestPayload, bool) {
	switch p := ev.Payload.(type) {
	case *event.SnakeSpawnRequestPayload:
		return p, true
	case *event.SpeciesLandRequestPayload:
		return &event.SnakeSpawnRequestPayload{X: p.X, Y: p.Y}, p.Species == component.SpeciesSnake
	}
	return nil, false
}

// spawnSnake creates the complete snake entity structure
func (s *SnakeSystem) spawnSnake(payload *event.SnakeSpawnRequestPayload) {
	segmentCount := payload.SegmentCount
	if segmentCount <= 0 {
		segmentCount = parameter.SnakeDefaultSegmentCount
	}

	// The head's footprint the request names, pulled inside the map, or the nearest
	// free one
	corner, found := s.world.Positions.FindFreeAreaInside(vmath.Point{X: payload.X, Y: payload.Y}, component.Footprints[component.SpeciesSnake], component.WallBlockSpawn, 0)
	if !found {
		s.lifecycle.spawnFailures.Add(1)
		return
	}
	headX := corner.X + parameter.SnakeHeadHeaderOffsetX
	headY := corner.Y + parameter.SnakeHeadHeaderOffsetY

	// Clear spawn area
	s.clearSpawnArea(headX, headY, parameter.SnakeHeadWidth, parameter.SnakeHeadHeight,
		parameter.SnakeHeadHeaderOffsetX, parameter.SnakeHeadHeaderOffsetY)

	// Create root entity (container) - does not have a position
	rootEntity := s.world.CreateEntity(core.DomainShared)
	s.world.Components.Protection.SetComponent(rootEntity, component.ProtectionComponent{
		Mask: component.ProtectAll ^ component.ProtectFromDeath,
	})

	// Create head
	headEntity := s.createHead(rootEntity, headX, headY)

	// Create body header (empty, segments added during spawn sequence)
	bodyEntity := s.createBodyHeader(rootEntity, headX, headY)

	// Root snake component
	s.world.Components.Snake.SetComponent(rootEntity, component.SnakeComponent{
		HeadEntity:     headEntity,
		BodyEntity:     bodyEntity,
		SpawnOriginX:   headX,
		SpawnOriginY:   headY,
		SpawnRemaining: segmentCount,
		SpawnComplete:  false,
		IsShielded:     true, // Start shielded
	})

	// Root header (container type)
	s.world.Components.Header.SetComponent(rootEntity, component.HeaderComponent{
		Behavior: component.BehaviorSnake,
		Type:     component.CompositeTypeContainer,
		MemberEntries: []component.MemberEntry{
			{Entity: headEntity, OffsetX: 0, OffsetY: 0},
			{Entity: bodyEntity, OffsetX: 0, OffsetY: 0},
		},
	})

	s.world.PushEvent(event.EventSpeciesCreated, &event.SpeciesCreatedPayload{
		Entity:      rootEntity,
		Species:     component.SpeciesSnake,
		X:           headX,
		Y:           headY,
		MemberCount: 2,
	})
	s.lifecycle.spawned.Add(1)
}

func (s *SnakeSystem) createHead(rootEntity core.Entity, headX, headY int) core.Entity {
	headEntity := s.world.CreateEntity(core.DomainShared)
	s.world.Positions.SetPosition(headEntity, component.PositionComponent{X: headX, Y: headY})

	// Protected header
	s.world.Components.Protection.SetComponent(headEntity, component.ProtectionComponent{
		Mask: component.ProtectAll ^ component.ProtectFromDeath,
	})

	// Snake head component with initial trail
	headComp := component.SnakeHeadComponent{
		FacingX:    1.0, // Initial facing right
		FacingY:    0,
		LastTrailX: headX,
		LastTrailY: headY,
	}
	// Seed trail with spawn point, enough copies for initial body formation
	for i := range component.SnakeTrailCapacity {
		headComp.Trail[i] = vmath.Point{X: headX, Y: headY}
	}
	headComp.TrailHead = 0
	headComp.TrailLen = component.SnakeTrailCapacity
	s.world.Components.SnakeHead.SetComponent(headEntity, headComp)

	// Combat component
	s.world.Components.Combat.SetComponent(headEntity, component.CombatComponent{
		OwnerEntity:      rootEntity,
		CombatEntityType: component.CombatEntitySnakeHead,
		HitPoints:        parameter.CombatInitialHPSnakeHead,
	})

	// Kinetic component
	preciseX, preciseY := vmath.Point{X: headX, Y: headY}.Center()
	s.world.Components.Kinetic.SetComponent(headEntity, component.KineticComponent{
		Kinetic: physics.Kinetic{
			PreciseX: preciseX,
			PreciseY: preciseY,
		},
	})

	// Navigation component (same pattern as Quasar)
	s.world.Components.Navigation.SetComponent(headEntity, component.NavigationComponent{
		Footprint:     component.Footprints[component.SpeciesSnake],
		FlowLookahead: parameter.NavFlowLookaheadDefault,
		LockTicks:     parameter.NavFlowMinTicksBetweenCompute,
	})

	// Create head members (5×3 grid)
	members := s.createHeadMembers(headEntity, headX, headY)
	s.world.Components.Header.SetComponent(headEntity, component.HeaderComponent{
		Behavior:      component.BehaviorSnake,
		Type:          component.CompositeTypeUnit,
		MemberEntries: members,
		ParentHeader:  rootEntity,
	})

	// Backlink to root
	s.world.Components.Member.SetComponent(headEntity, component.MemberComponent{
		HeaderEntity: rootEntity,
	})

	return headEntity
}

func (s *SnakeSystem) createHeadMembers(headEntity core.Entity, headX, headY int) []component.MemberEntry {
	members := make([]component.MemberEntry, 0, parameter.SnakeHeadWidth*parameter.SnakeHeadHeight)

	for row := range parameter.SnakeHeadHeight {
		for col := range parameter.SnakeHeadWidth {
			offsetX := col - parameter.SnakeHeadHeaderOffsetX
			offsetY := row - parameter.SnakeHeadHeaderOffsetY

			memberX := headX + offsetX
			memberY := headY + offsetY

			memberEntity := s.world.CreateEntity(core.DomainShared)
			s.world.Positions.SetPosition(memberEntity, component.PositionComponent{X: memberX, Y: memberY})

			s.world.Components.Protection.SetComponent(memberEntity, component.ProtectionComponent{
				Mask: component.ProtectFromParticle | component.ProtectFromSpecies,
			})

			s.world.Components.Member.SetComponent(memberEntity, component.MemberComponent{
				HeaderEntity: headEntity,
			})

			members = append(members, component.MemberEntry{
				Entity:  memberEntity,
				OffsetX: offsetX,
				OffsetY: offsetY,
			})
		}
	}

	return members
}

func (s *SnakeSystem) createBodyHeader(rootEntity core.Entity, headX, headY int) core.Entity {
	bodyEntity := s.world.CreateEntity(core.DomainShared)
	s.world.Positions.SetPosition(bodyEntity, component.PositionComponent{X: headX, Y: headY})

	s.world.Components.Protection.SetComponent(bodyEntity, component.ProtectionComponent{
		Mask: component.ProtectAll ^ component.ProtectFromDeath,
	})

	s.world.Components.SnakeBody.SetComponent(bodyEntity, component.SnakeBodyComponent{
		Segments: make([]component.SnakeSegment, 0, parameter.SnakeMaxSegments),
	})

	s.world.Components.Combat.SetComponent(bodyEntity, component.CombatComponent{
		OwnerEntity:      rootEntity,
		CombatEntityType: component.CombatEntitySnakeBody,
		HitPoints:        0,
	})

	s.world.Components.Header.SetComponent(bodyEntity, component.HeaderComponent{
		Behavior:         component.BehaviorSnake,
		Type:             component.CompositeTypeAblative,
		MemberEntries:    make([]component.MemberEntry, 0, parameter.SnakeMaxSegments*3),
		ParentHeader:     rootEntity,
		SkipPositionSync: true, // SnakeSystem owns body member positions via spring physics
	})

	s.world.Components.Member.SetComponent(bodyEntity, component.MemberComponent{
		HeaderEntity: rootEntity,
	})

	return bodyEntity
}

func (s *SnakeSystem) processSpawnSequence(snakeComp *component.SnakeComponent, headComp *component.SnakeHeadComponent) {
	if snakeComp.SpawnRemaining <= 0 {
		snakeComp.SpawnComplete = true
		return
	}

	snakeComp.SpawnTickCounter++
	if snakeComp.SpawnTickCounter < parameter.SnakeSpawnIntervalTicks {
		return
	}
	snakeComp.SpawnTickCounter = 0

	bodyComp, ok := s.world.Components.SnakeBody.GetPtr(snakeComp.BodyEntity)
	if !ok {
		snakeComp.SpawnComplete = true
		return
	}

	segmentIndex := len(bodyComp.Segments)
	totalSegments := segmentIndex + snakeComp.SpawnRemaining
	memberHP := calculateSegmentHP(segmentIndex, totalSegments)

	if !s.createBodySegmentMembers(snakeComp.BodyEntity, snakeComp.SpawnOriginX, snakeComp.SpawnOriginY, segmentIndex, headComp, memberHP) {
		snakeComp.SpawnComplete = true
		return
	}

	restX, restY := vmath.Point{X: snakeComp.SpawnOriginX, Y: snakeComp.SpawnOriginY}.Center()
	bodyComp.Segments = append(bodyComp.Segments, component.SnakeSegment{
		RestX:     restX,
		RestY:     restY,
		Connected: true,
	})
	snakeComp.SpawnRemaining--

	if snakeComp.SpawnRemaining <= 0 {
		snakeComp.SpawnComplete = true
	}

}

// calculateSegmentHP returns HP for segment based on position (head-adjacent = max, tail = min)
func calculateSegmentHP(segmentIndex, totalSegments int) int {
	if totalSegments <= 1 {
		return parameter.CombatInitialHPSnakeMemberMax
	}

	// Linear interpolation: index 0 = max HP, index N-1 = min HP
	t := float64(segmentIndex) / float64(totalSegments-1)
	hp := float64(parameter.CombatInitialHPSnakeMemberMax) - t*float64(parameter.CombatInitialHPSnakeMemberMax-parameter.CombatInitialHPSnakeMemberMin)
	return int(hp)
}

// createBodySegmentMembers creates member entities for a body segment and adds to header.
// Returns true if at least one member was created.
func (s *SnakeSystem) createBodySegmentMembers(bodyEntity core.Entity, centerX, centerY, segmentIndex int, headComp *component.SnakeHeadComponent, memberHP int) bool {
	bodyHeader, ok := s.world.Components.Header.GetComponent(bodyEntity)
	if !ok {
		return false
	}

	perpX, perpY := vmath.Perpendicular(headComp.FacingX, headComp.FacingY)
	createdAny := false

	for _, lateralOffset := range snakeLateralOffsets {
		// Floor keeps negative offsets in the preceding grid cell.
		memberX := centerX + int(math.Floor(perpX*float64(lateralOffset)))
		memberY := centerY + int(math.Floor(perpY*float64(lateralOffset)))

		if s.world.Positions.Blocks(vmath.Point{X: memberX, Y: memberY}, component.WallBlockSpawn) {
			continue
		}

		memberEntity := s.world.CreateEntity(core.DomainShared)
		s.world.Positions.SetPosition(memberEntity, component.PositionComponent{X: memberX, Y: memberY})

		s.world.Components.Protection.SetComponent(memberEntity, component.ProtectionComponent{
			Mask: component.ProtectFromParticle | component.ProtectFromSpecies,
		})

		s.world.Components.Combat.SetComponent(memberEntity, component.CombatComponent{
			OwnerEntity:      bodyEntity,
			CombatEntityType: component.CombatEntitySnakeBody,
			HitPoints:        memberHP,
		})

		preciseX, preciseY := vmath.Point{X: memberX, Y: memberY}.Center()
		s.world.Components.Kinetic.SetComponent(memberEntity, component.KineticComponent{
			Kinetic: physics.Kinetic{
				PreciseX: preciseX,
				PreciseY: preciseY,
			},
		})

		s.world.Components.Member.SetComponent(memberEntity, component.MemberComponent{
			HeaderEntity: bodyEntity,
		})

		s.world.Components.SnakeMember.SetComponent(memberEntity, component.SnakeMemberComponent{
			SegmentIndex:  segmentIndex,
			LateralOffset: lateralOffset,
			MaxHitPoints:  memberHP,
		})

		bodyHeader.MemberEntries = append(bodyHeader.MemberEntries, component.MemberEntry{
			Entity:  memberEntity,
			OffsetX: 0, // Unused: SkipPositionSync
			OffsetY: 0,
		})

		createdAny = true
	}

	s.world.Components.Header.SetComponent(bodyEntity, bodyHeader)
	return createdAny
}

func (s *SnakeSystem) updateHeadMovement(headEntity core.Entity, headComp *component.SnakeHeadComponent, steer bool, dtSec float64) {
	headPos, ok := s.world.Positions.GetPosition(headEntity)
	if !ok {
		return
	}

	kineticComp, ok := s.world.Components.Kinetic.GetPtr(headEntity)
	if !ok {
		return
	}

	if steer {
		targetX, targetY, usingDirectPath := ResolveMovementTarget(s.world, headEntity, kineticComp)

		// Homing drag is off on the flow field, so the cornering brake is what bounds
		// the cruise there and spends the overshoot where the route turns
		turnSeverity := physics.TurnSeverity(&kineticComp.Kinetic, targetX, targetY,
			parameter.NavCorneringBase, 1.0)

		physics.ApplyHomingScaled(
			&kineticComp.Kinetic,
			targetX, targetY,
			&profile.SnakeHoming,
			1.0,
			dtSec,
			usingDirectPath,
		)

		if turnSeverity > 0 {
			physics.ApplyLinearDrag(&kineticComp.Kinetic,
				turnSeverity*parameter.NavCorneringBrake, dtSec)
		}
	}

	kineticComp.VelX, kineticComp.VelY = vmath.ClampMagnitude(kineticComp.VelX, kineticComp.VelY, parameter.SnakeMaxSpeed)

	// A near-stopped head keeps its last facing rather than jittering
	velMag := vmath.Magnitude(kineticComp.VelX, kineticComp.VelY)
	if velMag > 0.5 {
		headComp.FacingX, headComp.FacingY = vmath.Normalize2D(kineticComp.VelX, kineticComp.VelY)
	}

	config := s.world.Resources.Config
	wallCheck := func(topLeftX, topLeftY int) bool {
		return s.world.Positions.BlocksArea(
			vmath.Area{X: topLeftX, Y: topLeftY, Width: parameter.SnakeHeadWidth, Height: parameter.SnakeHeadHeight},
			component.WallBlockKinetic,
		)
	}

	minHeaderX := parameter.SnakeHeadHeaderOffsetX
	maxHeaderX := config.MapWidth - (parameter.SnakeHeadWidth - parameter.SnakeHeadHeaderOffsetX)
	minHeaderY := parameter.SnakeHeadHeaderOffsetY
	maxHeaderY := config.MapHeight - (parameter.SnakeHeadHeight - parameter.SnakeHeadHeaderOffsetY)

	newX, newY, motion := physics.IntegrateWithBounce(
		&kineticComp.Kinetic,
		dtSec,
		parameter.SnakeHeadHeaderOffsetX, parameter.SnakeHeadHeaderOffsetY,
		minHeaderX, maxHeaderX,
		minHeaderY, maxHeaderY,
		parameter.SnakeRestitution,
		wallCheck,
	)
	s.motion.Record(motion)

	if newX != headPos.X || newY != headPos.Y {
		s.world.Positions.SetPosition(headEntity, component.PositionComponent{X: newX, Y: newY})
	}

}

func (s *SnakeSystem) updateTrail(headEntity core.Entity, headComp *component.SnakeHeadComponent) {
	headPos, ok := s.world.Positions.GetPosition(headEntity)
	if !ok {
		return
	}

	// Sub-cell threshold against a cell-integer delta: any cell change passes
	dx := float64(headPos.X - headComp.LastTrailX)
	dy := float64(headPos.Y - headComp.LastTrailY)
	if vmath.MagnitudeSq(dx, dy) < parameter.SnakeTrailSampleIntervalSq {
		return
	}

	// Add to ring buffer
	headComp.Trail[headComp.TrailHead] = vmath.Point{X: headPos.X, Y: headPos.Y}
	headComp.TrailHead = (headComp.TrailHead + 1) % component.SnakeTrailCapacity
	if headComp.TrailLen < component.SnakeTrailCapacity {
		headComp.TrailLen++
	}

	headComp.LastTrailX = headPos.X
	headComp.LastTrailY = headPos.Y
}

func (s *SnakeSystem) updateSegmentRestPositions(headComp *component.SnakeHeadComponent, bodyComp *component.SnakeBodyComponent) {
	if headComp.TrailLen == 0 {
		return
	}

	spacingCells := int(parameter.SnakeSegmentSpacing)

	for i := range bodyComp.Segments {
		// Sample trail at position based on segment index
		trailOffset := (i + 1) * spacingCells
		if trailOffset >= headComp.TrailLen {
			trailOffset = headComp.TrailLen - 1
		}

		// Ring buffer read: TrailHead - 1 is most recent
		idx := (headComp.TrailHead - 1 - trailOffset + component.SnakeTrailCapacity) % component.SnakeTrailCapacity
		if idx < 0 {
			idx += component.SnakeTrailCapacity
		}

		pos := headComp.Trail[idx]
		bodyComp.Segments[i].RestX, bodyComp.Segments[i].RestY = pos.Center()
	}
}

func (s *SnakeSystem) applyBodySpringPhysics(bodyComp *component.SnakeBodyComponent, headComp *component.SnakeHeadComponent, resolved []resolvedSegment, dtSec float64) {
	perpX, perpY := vmath.Perpendicular(headComp.FacingX, headComp.FacingY)

	for i := range bodyComp.Segments {
		seg := &bodyComp.Segments[i]
		if !seg.Connected {
			continue
		}

		members := [3]core.Entity{resolved[i].Center, resolved[i].Left, resolved[i].Right}

		for j, memberEntity := range members {
			if memberEntity == 0 {
				continue
			}

			kineticComp, ok := s.world.Components.Kinetic.GetPtr(memberEntity)
			if !ok {
				continue
			}

			// Per-member rest position with perpendicular offset
			memberRestX := seg.RestX + perpX*float64(snakeLateralOffsets[j])
			memberRestY := seg.RestY + perpY*float64(snakeLateralOffsets[j])

			// Check if member was knocked away (has kinetic immunity from combat hit)
			combatComp, hasCombat := s.world.Components.Combat.GetPtr(memberEntity)
			isDisplaced := hasCombat && combatComp.RemainingKineticImmunity > 0

			if isDisplaced {
				physics.SpringToRest(&kineticComp.Kinetic, memberRestX, memberRestY,
					parameter.SnakeSpringStiffness, parameter.SnakeSpringVelocityScale,
					parameter.SnakeSpringMaxForce, dtSec)
				physics.IntegratePosition(&kineticComp.Kinetic, dtSec)
				// No edge stops it: it goes no further than a placement may say
				kineticComp.PreciseX = vmath.Clamp(kineticComp.PreciseX, component.CellMin, component.CellMax)
				kineticComp.PreciseY = vmath.Clamp(kineticComp.PreciseY, component.CellMin, component.CellMax)
			} else {
				// Direct follow: snap to rest position
				kineticComp.PreciseX = memberRestX
				kineticComp.PreciseY = memberRestY
				kineticComp.VelX = 0
				kineticComp.VelY = 0
			}

			// Update grid position
			newX, newY := physics.GridPos(&kineticComp.Kinetic)

			if pos, ok := s.world.Positions.GetPosition(memberEntity); ok {
				if pos.X != newX || pos.Y != newY {
					s.world.Positions.SetPosition(memberEntity, component.PositionComponent{X: newX, Y: newY})
				}
			}

		}
	}
}

func (s *SnakeSystem) checkConnectivity(bodyEntity core.Entity, bodyComp *component.SnakeBodyComponent, resolved []resolvedSegment) {
	if len(bodyComp.Segments) == 0 {
		return
	}

	// Find first dead segment from head
	firstDeadIdx := -1
	for i := range bodyComp.Segments {
		if !bodyComp.Segments[i].Connected {
			continue
		}
		if !resolvedSegmentAlive(&resolved[i]) {
			firstDeadIdx = i
			break
		}
	}

	if firstDeadIdx == -1 {
		return
	}

	// Cascade: disconnect all segments after gap, kill their living members
	for i := firstDeadIdx + 1; i < len(bodyComp.Segments); i++ {
		if !bodyComp.Segments[i].Connected {
			continue
		}
		bodyComp.Segments[i].Connected = false

		members := [3]core.Entity{resolved[i].Center, resolved[i].Left, resolved[i].Right}
		for _, memberEntity := range members {
			if memberEntity == 0 {
				continue
			}
			s.world.PushEvent(event.EventCompositeMemberDestroyed, &event.CompositeMemberDestroyedPayload{
				HeaderEntity: bodyEntity,
				MemberEntity: memberEntity,
			})
		}

		// Zero resolved so physics skips this segment
		resolved[i] = resolvedSegment{}
	}
}

// resolveAndProcessCombat resolves living body members from HeaderComponent and emits
// deaths for HP<=0 members. Returns per-segment resolved members excluding dead.
// HeaderComponent.MemberEntries is the single source of truth for member liveness.
func (s *SnakeSystem) resolveAndProcessCombat(bodyEntity core.Entity, segmentCount int) []resolvedSegment {
	s.resolved = slices.Grow(s.resolved[:0], segmentCount)[:segmentCount]
	clear(s.resolved)
	resolved := s.resolved
	headerComp, ok := s.world.Components.Header.GetComponent(bodyEntity)
	if !ok {
		return resolved
	}

	for _, entry := range headerComp.MemberEntries {
		if entry.Entity == 0 {
			continue
		}

		sm, ok := s.world.Components.SnakeMember.GetPtr(entry.Entity)
		if !ok {
			continue
		}
		if sm.SegmentIndex >= segmentCount {
			continue
		}

		// Combat death check
		if combatComp, ok := s.world.Components.Combat.GetPtr(entry.Entity); ok {
			if combatComp.HitPoints <= 0 {
				s.world.PushEvent(event.EventCompositeMemberDestroyed, &event.CompositeMemberDestroyedPayload{
					HeaderEntity: bodyEntity,
					MemberEntity: entry.Entity,
				})
				continue
			}
		}

		switch sm.LateralOffset {
		case 0:
			resolved[sm.SegmentIndex].Center = entry.Entity
		case -1:
			resolved[sm.SegmentIndex].Left = entry.Entity
		case 1:
			resolved[sm.SegmentIndex].Right = entry.Entity
		}
	}

	return resolved
}

func (s *SnakeSystem) updateShieldState(snakeComp *component.SnakeComponent, bodyComp *component.SnakeBodyComponent, resolved []resolvedSegment) {
	hasLiving := false
	for i := range bodyComp.Segments {
		if bodyComp.Segments[i].Connected && resolvedSegmentAlive(&resolved[i]) {
			hasLiving = true
			break
		}
	}
	snakeComp.IsShielded = hasLiving
}

// handleInteractions strikes cursors on the head's cell, heating them only while the
// snake is unshielded, and shields the body reaches; the body never heats.
func (s *SnakeSystem) handleInteractions(snakeComp *component.SnakeComponent) {
	breakGoldUnder(s.world, &s.sweep, snakeComp.HeadEntity)
	breakGoldUnder(s.world, &s.sweep, snakeComp.BodyEntity)
	damage := profile.Contact[component.SpeciesSnake]
	head := CheckCursorOverlaps(s.world, snakeComp.HeadEntity)
	for i := range head.Count {
		if o := &head.Entries[i]; o.OnCursor && (o.ShieldActive || !snakeComp.IsShielded) {
			strikeCursor(s.world, o.Cursor, damage)
		}
	}
	if snakeComp.BodyEntity != 0 {
		strikeContacts(s.world, snakeComp.BodyEntity, damage, false)
	}
}

func (s *SnakeSystem) processGrowth(snakeComp *component.SnakeComponent, headComp *component.SnakeHeadComponent) {
	if headComp.GrowthPending <= 0 {
		return
	}

	bodyComp, ok := s.world.Components.SnakeBody.GetPtr(snakeComp.BodyEntity)
	if !ok {
		return
	}

	if len(bodyComp.Segments) >= parameter.SnakeMaxSegments {
		headComp.GrowthPending = 0
		return
	}

	var tailX, tailY int
	if len(bodyComp.Segments) > 0 {
		lastSeg := &bodyComp.Segments[len(bodyComp.Segments)-1]
		tail := vmath.PointAt(lastSeg.RestX, lastSeg.RestY)
		tailX, tailY = tail.X, tail.Y
	} else {
		headPos, ok := s.world.Positions.GetPosition(snakeComp.HeadEntity)
		if !ok {
			return
		}
		tailX = headPos.X
		tailY = headPos.Y
	}

	if s.createBodySegmentMembers(snakeComp.BodyEntity, tailX, tailY, len(bodyComp.Segments), headComp, parameter.CombatInitialHPSnakeMemberMin) {
		restX, restY := vmath.Point{X: snakeComp.SpawnOriginX, Y: snakeComp.SpawnOriginY}.Center()
		bodyComp.Segments = append(bodyComp.Segments, component.SnakeSegment{
			RestX:     restX,
			RestY:     restY,
			Connected: true,
		})
		headComp.GrowthPending--
	}
}

func (s *SnakeSystem) handleSnakeDeath(rootEntity core.Entity, snakeComp *component.SnakeComponent, killerEntity core.Entity) {
	headPos, ok := s.world.Positions.GetPosition(snakeComp.HeadEntity)
	posX, posY := -1, -1
	if ok {
		posX, posY = headPos.X, headPos.Y
	}

	s.world.PushEvent(event.EventSpeciesKilled, &event.SpeciesKilledPayload{
		Entity:       rootEntity,
		KillerEntity: killerEntity,
		Species:      component.SpeciesSnake,
		X:            posX,
		Y:            posY,
	})

	s.terminateSnake(rootEntity, component.KillEffects[component.SpeciesSnake])
}

func (s *SnakeSystem) handleIntegrityBreach(payload *event.CompositeIntegrityBreachPayload) {
	// Find root for this header
	rootEntities := s.world.Components.Snake.Entities()
	for _, rootEntity := range rootEntities {
		snakeComp, ok := s.world.Components.Snake.GetPtr(rootEntity)
		if !ok {
			continue
		}

		if payload.HeaderEntity == snakeComp.HeadEntity || payload.HeaderEntity == snakeComp.BodyEntity {
			// Body breach: update shield state
			if payload.HeaderEntity == snakeComp.BodyEntity && payload.RemainingCount == 0 {
				snakeComp.IsShielded = false
			}
			return
		}
	}
}

// terminateSnake ends a snake: its head leaves effect and its body fades out
// behind it, or both leave nothing where effect is none
func (s *SnakeSystem) terminateSnake(rootEntity core.Entity, effect component.DeathEffect) {
	snakeComp, ok := s.world.Components.Snake.GetComponent(rootEntity)
	if !ok {
		return
	}

	// Destroy body composite
	if snakeComp.BodyEntity != 0 {
		bodyEffect := component.DeathFadeout
		if effect == component.DeathSilent {
			bodyEffect = component.DeathSilent
		}
		s.world.PushEvent(event.EventCompositeDestroyRequest, &event.CompositeDestroyRequestPayload{
			HeaderEntity: snakeComp.BodyEntity,
			Effect:       bodyEffect,
		})
	}

	// Destroy head composite
	if snakeComp.HeadEntity != 0 {
		s.world.PushEvent(event.EventCompositeDestroyRequest, &event.CompositeDestroyRequestPayload{
			HeaderEntity: snakeComp.HeadEntity,
			Effect:       effect,
		})
	}

	// Destroy root
	s.world.PushEvent(event.EventCompositeDestroyRequest, &event.CompositeDestroyRequestPayload{
		HeaderEntity: rootEntity,
	})
}

func (s *SnakeSystem) terminateAll() {
	for _, entity := range s.world.Components.Snake.Entities() {
		s.terminateSnake(entity, component.DeathSilent)
	}
}

// clearSpawnArea empties a snake footprint in both domains (D-12)
func (s *SnakeSystem) clearSpawnArea(centerX, centerY, width, height, offsetX, offsetY int) {
	topLeftX := centerX - offsetX
	topLeftY := centerY - offsetY

	s.sweep.reset()
	for row := range height {
		for col := range width {
			s.sweep.collect(s.world, topLeftX+col, topLeftY+row, func(e core.Entity) bool {
				return speciesClearable(s.world, e, s.statProtected, s.statProtectedPlayer)
			})
		}
	}
	s.sweep.emit(s.world, component.DeathSilent)
}

// resolvedSegment holds per-segment member entities resolved from HeaderComponent
type resolvedSegment struct {
	Center core.Entity
	Left   core.Entity
	Right  core.Entity
}

func resolvedSegmentAlive(r *resolvedSegment) bool {
	return r.Center != 0 || r.Left != 0 || r.Right != 0
}
