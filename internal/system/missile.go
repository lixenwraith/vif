package system

import (
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
	"github.com/lixenwraith/vmath/physics"
)

// MissileSystem manages missile lifecycle
type MissileSystem struct {
	world *engine.World

	// Player-domain blast scratch for impact resolution
	blast blastArea

	statCount          *atomic.Int64
	statSpawned        *atomic.Int64
	statImpacts        *atomic.Int64
	statExpired        *atomic.Int64
	statWallCollisions *atomic.Int64
	statBoundaryHits   *atomic.Int64
	statGridSteps      *atomic.Int64
	statDisabled       *atomic.Int64

	toggle
}

func NewMissileSystem(world *engine.World) engine.System {
	s := &MissileSystem{world: world}

	s.statCount = world.Resources.Status.Ints.Get("missile.count")
	s.statSpawned = world.Resources.Status.Ints.Get("missile.spawned")
	s.statImpacts = world.Resources.Status.Ints.Get("missile.impacts")
	s.statExpired = world.Resources.Status.Ints.Get("missile.expired")
	s.statWallCollisions = world.Resources.Status.Ints.Get("missile.wall_collisions")
	s.statBoundaryHits = world.Resources.Status.Ints.Get("missile.boundary_hits")
	s.statGridSteps = world.Resources.Status.Ints.Get("missile.grid_steps")
	s.statDisabled = world.Resources.Status.Ints.Get("missile.disabled_rejects")

	return s
}

func (s *MissileSystem) Init() {
	s.destroyAll()
	s.statCount.Store(0)
	s.statSpawned.Store(0)
	s.statImpacts.Store(0)
	s.statExpired.Store(0)
	s.statWallCollisions.Store(0)
	s.statBoundaryHits.Store(0)
	s.statGridSteps.Store(0)
	s.statDisabled.Store(0)
	s.enabled = true
}

func (s *MissileSystem) Name() string { return "missile" }

func (s *MissileSystem) Priority() int { return parameter.PriorityMissile }

func (s *MissileSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventMissileSpawnRequest,
		event.EventMetaSystemCommandRequest,
	}
}

func (s *MissileSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
		return
	}
	if !s.enabled {
		if ev.Type == event.EventMissileSpawnRequest {
			s.statDisabled.Add(1)
		}
		return
	}
	if ev.Type == event.EventMissileSpawnRequest {
		if p, ok := ev.Payload.(*event.MissileSpawnRequestPayload); ok {
			s.handleSpawnRequest(p)
		}
	}
}

func (s *MissileSystem) Update() {
	if !s.enabled {
		return
	}

	dt := s.world.Resources.Time.DeltaTime
	dtSec := dt.Seconds()

	missiles := s.world.Components.Missile
	s.statCount.Store(int64(missiles.CountEntities()))
	if missiles.CountEntities() == 0 {
		return
	}

	var toDestroy []core.Entity

	// Live view: no removals during the loop (deferred to toDestroy),
	// no missile spawns during Update (spawn is event-driven)
	for _, missileEntity := range missiles.Entities() {
		missileComp, ok := missiles.GetPtr(missileEntity)
		if !ok {
			continue
		}
		kineticComp, ok := s.world.Components.Kinetic.GetPtr(missileEntity)
		if !ok {
			continue
		}

		// The flight deadline only arms at spawn; a missile without one flies on
		timer, timed := s.world.Components.Timer.GetPtr(missileEntity)
		var flight time.Duration
		if timed {
			flight = timer.Elapsed(component.TimerDeadline)
		}

		if s.updateMissile(missileComp, kineticComp, dtSec) {
			s.detonate(missileComp, kineticComp)
			toDestroy = append(toDestroy, missileEntity)
			continue
		}

		gridX, gridY := physics.GridPos(&kineticComp.Kinetic)

		// OOB check only (wall collision handled in traversal)
		if !s.world.Positions.InBounds(vmath.Point{X: gridX, Y: gridY}) {
			s.statBoundaryHits.Add(1)
			toDestroy = append(toDestroy, missileEntity)
			s.statExpired.Add(1)
			continue
		}

		// An orphaned missile out of flight time detonates where this move left it
		if timed && timer.Expired(component.TimerDeadline) {
			s.detonate(missileComp, kineticComp)
			toDestroy = append(toDestroy, missileEntity)
			continue
		}

		// Update spatial grid position
		if missilePos, ok := s.world.Positions.GetPosition(missileEntity); !ok || missilePos.X != gridX || missilePos.Y != gridY {
			s.world.Positions.SetPosition(missileEntity, component.PositionComponent{X: gridX, Y: gridY})
		}

		// Trail emission based on flight time
		if flight-missileComp.LastTrailEmit >= parameter.MissileTrailInterval {
			s.pushTrail(missileComp, kineticComp.PreciseX, kineticComp.PreciseY)
			missileComp.LastTrailEmit = flight
		}
		s.ageTrail(missileComp, dt)
	}

	s.world.DestroyEntitiesBatch(toDestroy)
}

// detonate blasts a missile's surroundings where it stands
func (s *MissileSystem) detonate(m *component.MissileComponent, k *component.KineticComponent) {
	x, y := physics.GridPos(&k.Kinetic)
	// A body it struck past the map's edge takes the blast from the edge
	x = max(0, min(x, s.world.Resources.Config.MapWidth-1))
	y = max(0, min(y, s.world.Resources.Config.MapHeight-1))
	s.blast.resetOne(x, y, parameter.MissileExplosionRadius, s.world.Resources.Config.CellAspect)
	s.world.PushLocal(event.EventExplosionVisualRequest, &event.ExplosionVisualRequestPayload{
		X: x, Y: y, Radius: parameter.MissileExplosionRadius,
		Type: event.ExplosionTypeMissile,
	})
	if m.Hostile {
		strikeCursorsIn(s.world, s.blast.contains, m.Damage)
	} else {
		// Missile is player-domain: resolve its own half before the request crosses
		scale := damageScale(s.world, m.Owner, component.CombatAttackMissile)
		strikePlayerTargets(s.world, m.Owner, &s.blast, component.CombatAttackMissile, false, scale)
		s.world.PushCrossing(event.EventExplosionRequest, &event.ExplosionRequestPayload{
			Entity: m.Owner,
			X:      x,
			Y:      y,
			Radius: parameter.MissileExplosionRadius,
			Attack: component.CombatAttackMissile,
			Scale:  scale,
		})
	}
	s.statImpacts.Add(1)
}

func (s *MissileSystem) updateMissile(m *component.MissileComponent, k *component.KineticComponent, dt float64) (impacted bool) {
	prevX, prevY := k.PreciseX, k.PreciseY

	// Resolve target for homing
	targetX, targetY, hasTarget := s.resolveTarget(m, k.PreciseX, k.PreciseY)

	if !hasTarget {
		// Ballistic drift if target is lost
		physics.IntegratePosition(&k.Kinetic, dt)
	} else {
		// Impact check before homing (specific target proximity)
		dx := targetX - k.PreciseX
		dy := targetY - k.PreciseY
		if vmath.MagnitudeSq(dx, dy) < parameter.MissileImpactRadiusSq {
			k.PreciseX = targetX
			k.PreciseY = targetY
			return true
		}

		// Homing via physics
		physics.ApplyHoming(&k.Kinetic, targetX, targetY, &profile.MissileHoming, dt)
		k.VelX, k.VelY = vmath.ClampMagnitude(k.VelX, k.VelY, missileSpeed(m.Hostile))

		// Integrate position
		physics.IntegratePosition(&k.Kinetic, dt)
	}

	// General combat collision: the missile detonates on any target contact.
	impactX, impactY, hitType := s.traverseForImpact(prevX, prevY, k.PreciseX, k.PreciseY, m)
	if hitType != impactNone {
		k.PreciseX, k.PreciseY = vmath.Point{X: impactX, Y: impactY}.Center()
		return true
	}

	return false
}

type impactType uint8

const (
	impactNone impactType = iota
	impactWall
	impactCombatant
)

// traverseForImpact walks the path checking for wall and combatant collisions;
// a hostile missile's combatants are cursors and their shields.
func (s *MissileSystem) traverseForImpact(fromX, fromY, toX, toY float64, m *component.MissileComponent) (x, y int, hit impactType) {
	from := vmath.PointAt(fromX, fromY)
	to := vmath.PointAt(toX, toY)

	// No movement or same cell
	if from == to {
		return 0, 0, impactNone
	}

	traverser := vmath.NewGridTraverser(fromX, fromY, toX, toY)
	lastSafeX, lastSafeY := from.X, from.Y

	for traverser.Next() {
		s.statGridSteps.Add(1)
		currX, currY := traverser.Pos()

		// Skip starting cell
		if currX == from.X && currY == from.Y {
			continue
		}

		// Wall collision
		if s.world.Positions.Blocks(vmath.Point{X: currX, Y: currY}, component.WallBlockKinetic) {
			s.statWallCollisions.Add(1)
			return lastSafeX, lastSafeY, impactWall
		}

		// Combatant collision: a hostile missile's are cursors and their shields; a
		// player missile's span both domains, so a drain detonates it too
		if m.Hostile {
			if CursorContactAt(s.world, currX, currY) != 0 {
				return currX, currY, impactCombatant
			}
		} else if HasCombatTargetAt(s.world, currX, currY, position.ScopeAll, 0, m.Owner) {
			return currX, currY, impactCombatant
		}

		lastSafeX, lastSafeY = currX, currY
	}

	return 0, 0, impactNone
}

// resolveTarget updates target/hit entity state and returns homing coordinates
func (s *MissileSystem) resolveTarget(m *component.MissileComponent, missileX, missileY float64) (float64, float64, bool) {
	// 1. Sticky hit entity
	if m.HitEntity != 0 {
		if pos, ok := s.world.Positions.GetPosition(m.HitEntity); ok {
			x, y := vmath.Point{X: pos.X, Y: pos.Y}.Center()
			return x, y, true
		}
		m.HitEntity = 0
	}

	// 2. Parent target — resolve new closest member
	if m.TargetEntity != 0 {
		if s.world.Components.Header.HasEntity(m.TargetEntity) {
			member, x, y, ok := ResolveClosestMember(s.world, m.TargetEntity, missileX, missileY)
			if ok {
				m.HitEntity = member
				return x, y, true
			}
			m.TargetEntity = 0
		} else if pos, ok := s.world.Positions.GetPosition(m.TargetEntity); ok {
			x, y := vmath.Point{X: pos.X, Y: pos.Y}.Center()
			m.HitEntity = m.TargetEntity
			return x, y, true
		} else {
			m.TargetEntity = 0
		}
	}

	// 3. Retarget: nearest cursor for a hostile missile, nearest combatant otherwise
	if m.Hostile {
		cell := vmath.PointAt(missileX, missileY)
		cursor, x, y, ok := ClosestCursor(s.world, cell.X, cell.Y)
		if !ok {
			return 0, 0, false
		}
		m.TargetEntity, m.HitEntity = cursor, cursor
		cx, cy := vmath.Point{X: x, Y: y}.Center()
		return cx, cy, true
	}
	targets := FindNearestTargets(s.world, missileX, missileY, 1, position.ScopeAll, m.Owner)
	if len(targets) == 0 {
		return 0, 0, false
	}

	nearest := targets[0]
	m.TargetEntity = nearest.Target
	m.HitEntity = nearest.Hit

	if pos, ok := s.world.Positions.GetPosition(nearest.Hit); ok {
		x, y := vmath.Point{X: pos.X, Y: pos.Y}.Center()
		return x, y, true
	}

	return 0, 0, false
}

// --- Spawning ---

func (s *MissileSystem) handleSpawnRequest(p *event.MissileSpawnRequestPayload) {
	if p.Count <= 0 || p.Fault() != "" {
		return
	}

	// The spread arc's center aims at the centroid of the targets still standing
	var held [16]vmath.Point
	targets := held[:0]
	for _, t := range p.Targets {
		if pos, ok := s.world.Positions.GetPosition(t); ok {
			targets = append(targets, vmath.Point{X: pos.X, Y: pos.Y})
		}
	}

	originX, originY := vmath.Point{X: p.OriginX, Y: p.OriginY}.Center()

	baseDirX, baseDirY := 0.0, -1.0 // Default UP
	if len(targets) > 0 {
		centroidX, centroidY := vmath.Centroid(targets)
		dirX, dirY := vmath.Normalize2D(centroidX-originX, centroidY-originY)
		if dirX != 0 || dirY != 0 {
			baseDirX, baseDirY = dirX, dirY
		}
	}

	// Preserve the fixed-path contract: spread is measured in full turns.
	spread := parameter.MissileSpreadTurns
	step := 0.0
	if p.Count > 1 {
		step = spread / float64(p.Count-1)
	}
	startAngle := -spread / 2

	for i := range p.Count {
		angle := startAngle + step*float64(i)
		dirX, dirY := vmath.RotateVector(baseDirX, baseDirY, angle*vmath.TwoPi)

		// Stagger initial speed slightly for visual spread
		speedFactor := 1.0 - parameter.MissileStaggerFactor*float64(i)
		speed := missileSpeed(p.Hostile) * speedFactor

		vx := dirX * speed
		vy := dirY * speed

		var target, hit core.Entity
		if len(p.Targets) > 0 {
			target = p.Targets[i%len(p.Targets)]
			hit = p.HitEntities[i%len(p.HitEntities)]
		}

		s.spawnMissile(p, originX, originY, vx, vy, target, hit)
	}
}

// missileSpeed is the cap a missile homes under; a mounted launcher's is outrunnable
func missileSpeed(hostile bool) float64 {
	if hostile {
		return parameter.MissileHostedMaxSpeed
	}
	return parameter.MissileMaxSpeed
}

func (s *MissileSystem) spawnMissile(p *event.MissileSpawnRequestPayload, x, y, vx, vy float64, target, hit core.Entity) {
	e := s.world.CreateEntity(core.DomainPlayer)

	s.world.Components.Missile.SetComponent(e, component.MissileComponent{
		Owner:        p.OwnerEntity,
		Hostile:      p.Hostile,
		Damage:       p.Damage,
		TargetEntity: target,
		HitEntity:    hit,
	})

	s.world.Components.Kinetic.SetComponent(e, component.KineticComponent{
		Kinetic: physics.Kinetic{
			PreciseX: x,
			PreciseY: y,
			VelX:     vx,
			VelY:     vy,
		},
	})

	cell := vmath.PointAt(x, y)
	s.world.Positions.SetPosition(e, component.PositionComponent{X: cell.X, Y: cell.Y})
	armTimer(s.world, e, component.TimerDeadline, parameter.MissileMaxLifetime)
	s.statSpawned.Add(1)
}

// --- Helpers ---

func (s *MissileSystem) pushTrail(m *component.MissileComponent, x, y float64) {
	m.Trail[m.TrailHead] = component.MissileTrailPoint{X: x, Y: y, Age: 0}
	m.TrailHead = (m.TrailHead + 1) % component.TrailCapacity
	if m.TrailLen < component.TrailCapacity {
		m.TrailLen++
	}
}

func (s *MissileSystem) ageTrail(m *component.MissileComponent, dt time.Duration) {
	for i := range m.TrailLen {
		idx := (m.TrailHead - m.TrailLen + i + component.TrailCapacity) % component.TrailCapacity
		m.Trail[idx].Age += dt
	}
}

func (s *MissileSystem) destroyAll() {
	// Batch destruction mutates the live missile slice, so detach it first.
	entities := s.world.Components.Missile.GetAllEntities()
	s.world.DestroyEntitiesBatch(entities)
}
