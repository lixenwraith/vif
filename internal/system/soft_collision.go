package system

import (
	"encoding/json"
	"fmt"
	"math"
	"sync/atomic"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vif/pkg/vmath"
	"github.com/lixenwraith/vif/pkg/vmath/physics"
)

// collisionEntry is one cached body: its entity, cell and species, and what a push
// or a flock reads and writes of it, nil where it has none
type collisionEntry struct {
	entity  core.Entity
	x, y    int
	species component.SpeciesType
	kinetic *component.KineticComponent
	combat  *component.CombatComponent
}

// flockSum is what one flocking target takes from the sources round it
type flockSum struct {
	x, y float64
	any  bool
	open bool // it flocks this tick
}

// The map is read in blocks of 4 by 2 cells once softBlocksMin bodies stand on it;
// fewer stand in one block, where every pair is read as it was
const (
	softBlockShiftX, softBlockShiftY = 2, 1
	softBlocksMin                    = 16
)

// SoftCollisionRule defines a single soft collision interaction
type SoftCollisionRule struct {
	Profile         *physics.CollisionProfile
	SourceInvRx     float64 // Source collision radius (inverse squared X)
	SourceInvRy     float64 // Source collision radius (inverse squared Y)
	MemberFootprint bool    // Irregular composites collide through their occupied cells
}

// SoftCollisionMatrix maps [Source][Target] → Rule
// Source pushes Target away; nil entry = no interaction
type SoftCollisionMatrix [component.SpeciesMax][component.SpeciesMax]*SoftCollisionRule

// FlockingRule defines a single flocking separation interaction
type FlockingRule struct {
	InvRxSq    float64 // Separation ellipse inverse X radius squared
	InvRySq    float64 // Separation ellipse inverse Y radius squared
	MaxDist    float64 // Max distance (cells) for weight calculation
	Strength   float64 // Base acceleration strength (cells/sec²)
	WeightMult float64 // Multiplier (e.g. for lower quasar influence)
}

// FlockingMatrix maps [Source][Target] → Rule
// Source repels Target. nil entry = no flocking interaction
type FlockingMatrix [component.SpeciesMax][component.SpeciesMax]*FlockingRule

// SoftCollisionSystem centralizes inter-species soft collision and flocking separation.
// Dual-domain (D-7): it observes both domains and may write kinetic in either, so its
// impulse stream is selected by the target's domain.
type SoftCollisionSystem struct {
	world *engine.World

	// sharedRoot seeds a shared impulse from the pair that produced it; rngPlayer
	// is an ordinary stream because a player impulse is this instance's alone.
	sharedRoot  uint64
	rngArtifact vmath.FastRand
	rngPlayer   *vmath.FastRand

	caches [component.SpeciesMax][]collisionEntry

	// Every cache's entries by map block, block b's being near[start[b]:start[b+1]]
	// in cache order, the reach in cells of each species' pushes and flocking, and
	// each near entry's flocking sum
	near                  []collisionEntry
	start                 []int32
	blockCols, blockRows  int
	pushReach, flockReach [component.SpeciesMax][2]int
	sums                  []flockSum
	collisions, rejects   int64 // this update's, told to the status once

	// feet is the footprint each species bounces off walls and the map's edge by,
	// none for one that moves otherwise
	feet [component.SpeciesMax]vmath.Footprint

	// Collision and flocking matrices
	matrix            SoftCollisionMatrix
	flockMatrix       FlockingMatrix
	statCollisions    *atomic.Int64
	statImmuneRejects *atomic.Int64
	buffers           bufferTelemetry

	toggle
}

// NewSoftCollisionSystem creates the centralized soft collision system
func NewSoftCollisionSystem(world *engine.World) engine.System {
	s := &SoftCollisionSystem{world: world}
	s.statCollisions = world.Resources.Status.Ints.Get("soft_collision.collisions")
	s.statImmuneRejects = world.Resources.Status.Ints.Get("soft_collision.immune_rejects")
	s.buffers = newBufferTelemetry(world.Resources.Status, "soft_collision", "drains", "swarms", "quasars", "storms", "pylons")

	s.initMatrix()
	s.initFlockingMatrix()
	for source := range s.matrix {
		for target := range s.matrix[source] {
			if rule := s.matrix[source][target]; rule != nil && !rule.MemberFootprint {
				s.pushReach[source] = widerReach(s.pushReach[source], rule.SourceInvRx, rule.SourceInvRy)
			}
			if rule := s.flockMatrix[source][target]; rule != nil {
				s.flockReach[source] = widerReach(s.flockReach[source], rule.InvRxSq, rule.InvRySq)
			}
		}
	}
	return s
}

// widerReach is reach grown to the cells an ellipse of the inverse squared radii
// spans from its center along each axis; no radius spans any map
func widerReach(reach [2]int, invRxSq, invRySq float64) [2]int {
	for axis, invSq := range [2]float64{invRxSq, invRySq} {
		cells := 1 << 20
		if invSq > 0 {
			cells = int(math.Sqrt(1/invSq) + 1e-9)
		}
		reach[axis] = max(reach[axis], cells)
	}
	return reach
}

// pylonPush is the ellipse about a pylon's center that it pushes a body's header
// out of, as inverse squared radii, which a fleeing body's way keeps out of too
func pylonPush(aspect vmath.Aspect) (invRx, invRy float64) {
	return vmath.EllipseInvRadiiSq(parameter.PylonCollisionRadiusX, aspect.Y(parameter.PylonCollisionRadiusY))
}

// initMatrix populates the collision rule matrix
func (s *SoftCollisionSystem) initMatrix() {
	aspect := s.world.Resources.Config.CellAspect
	for _, species := range []component.SpeciesType{component.SpeciesSwarm, component.SpeciesQuasar, component.SpeciesEye, component.SpeciesSnake} {
		s.feet[species] = component.Footprints[species]
	}
	stormInvRx, stormInvRy := vmath.EllipseInvRadiiSq(parameter.StormCircleRadiusX, aspect.Y(parameter.StormCircleRadiusY))
	pylonInvRx, pylonInvRy := pylonPush(aspect)

	// Swarm pushes Swarm (bidirectional via separate entries)
	s.matrix[component.SpeciesSwarm][component.SpeciesSwarm] = &SoftCollisionRule{
		Profile:     &profile.SoftSwarmToSwarm,
		SourceInvRx: parameter.SwarmCollisionInvRxSq,
		SourceInvRy: parameter.SwarmCollisionInvRySq,
	}

	// Swarm pushes Quasar
	s.matrix[component.SpeciesSwarm][component.SpeciesQuasar] = &SoftCollisionRule{
		Profile:     &profile.SoftSwarmToQuasar,
		SourceInvRx: parameter.SwarmCollisionInvRxSq,
		SourceInvRy: parameter.SwarmCollisionInvRySq,
	}

	// Quasar pushes Swarm
	s.matrix[component.SpeciesQuasar][component.SpeciesSwarm] = &SoftCollisionRule{
		Profile:     &profile.SoftQuasarToSwarm,
		SourceInvRx: parameter.QuasarCollisionInvRxSq,
		SourceInvRy: parameter.QuasarCollisionInvRySq,
	}

	// Quasar pushes Quasar (bidirectional)
	s.matrix[component.SpeciesQuasar][component.SpeciesQuasar] = &SoftCollisionRule{
		Profile:     &profile.SoftQuasarToQuasar,
		SourceInvRx: parameter.QuasarCollisionInvRxSq,
		SourceInvRy: parameter.QuasarCollisionInvRySq,
	}

	// Storm pushes Swarm (reuse quasar profile per existing code)
	s.matrix[component.SpeciesStorm][component.SpeciesSwarm] = &SoftCollisionRule{
		Profile:     &profile.SoftQuasarToSwarm,
		SourceInvRx: stormInvRx,
		SourceInvRy: stormInvRy,
	}

	// Storm pushes Quasar (reuse swarm-to-quasar profile per existing code)
	s.matrix[component.SpeciesStorm][component.SpeciesQuasar] = &SoftCollisionRule{
		Profile:     &profile.SoftSwarmToQuasar,
		SourceInvRx: stormInvRx,
		SourceInvRy: stormInvRy,
	}

	// Pylon pushes Swarm
	s.matrix[component.SpeciesPylon][component.SpeciesSwarm] = &SoftCollisionRule{
		Profile:     &profile.SoftPylonToSwarm,
		SourceInvRx: pylonInvRx,
		SourceInvRy: pylonInvRy,
	}

	// Pylon pushes Quasar
	s.matrix[component.SpeciesPylon][component.SpeciesQuasar] = &SoftCollisionRule{
		Profile:     &profile.SoftPylonToQuasar,
		SourceInvRx: pylonInvRx,
		SourceInvRy: pylonInvRy,
	}
	for species := component.SpeciesType(1); species < component.SpeciesCount; species++ {
		if profile.SoftKraken[species].MassRatio == 0 {
			continue
		}
		s.matrix[component.SpeciesKraken][species] = &SoftCollisionRule{
			Profile: &profile.SoftKraken[species], MemberFootprint: true,
		}
	}

	// A data species with mass pushes and is pushed as the swarm and quasar are,
	// across a footprint-sized ellipse; storm, pylon and kraken push it one way
	type body struct {
		species      component.SpeciesType
		mass         profile.Mass
		invRx, invRy float64
	}
	var data []body
	for _, p := range s.world.Resources.Behaviors {
		if p.Mass > 0 {
			invRx, invRy := vmath.EllipseInvRadiiSq(float64(p.Footprint.Width)/2, float64(p.Footprint.Height)/2)
			data = append(data, body{p.Species, p.Mass, invRx, invRy})
			s.feet[p.Species] = p.Footprint
		}
	}
	bodies := append([]body{
		{component.SpeciesSwarm, profile.MassSwarm, parameter.SwarmCollisionInvRxSq, parameter.SwarmCollisionInvRySq},
		{component.SpeciesQuasar, profile.MassQuasar, parameter.QuasarCollisionInvRxSq, parameter.QuasarCollisionInvRySq},
	}, data...)
	rule := func(mass profile.Mass, invRx, invRy float64, target profile.Mass, footprint bool) *SoftCollisionRule {
		soft := profile.Soft(mass, target)
		return &SoftCollisionRule{Profile: &soft, SourceInvRx: invRx, SourceInvRy: invRy, MemberFootprint: footprint}
	}
	for _, d := range data {
		for _, b := range bodies {
			s.matrix[d.species][b.species] = rule(d.mass, d.invRx, d.invRy, b.mass, false)
			s.matrix[b.species][d.species] = rule(b.mass, b.invRx, b.invRy, d.mass, false)
		}
		s.matrix[component.SpeciesStorm][d.species] = rule(profile.MassStorm, stormInvRx, stormInvRy, d.mass, false)
		s.matrix[component.SpeciesPylon][d.species] = rule(profile.MassPylon, pylonInvRx, pylonInvRy, d.mass, false)
		s.matrix[component.SpeciesKraken][d.species] = rule(profile.MassKraken, 0, 0, d.mass, true)
	}
}

// initFlockingMatrix populates the flocking separation rules
func (s *SoftCollisionSystem) initFlockingMatrix() {
	// Shared species flock together. Drains are a separate, local flock: they
	// react to shared species, but never contribute acceleration back into the
	// shared flock. Pylons (stationary) and Storms (complex orbital physics) are
	// intentionally excluded from continuous flocking.
	sharedSpecies := []component.SpeciesType{
		component.SpeciesSwarm,
		component.SpeciesQuasar,
	}
	for _, p := range s.world.Resources.Behaviors {
		if p.Mass > 0 {
			sharedSpecies = append(sharedSpecies, p.Species)
		}
	}

	flockInvRx, flockInvRy := vmath.EllipseInvRadiiSq(parameter.FlockingSeparationRadiusX,
		s.world.Resources.Config.CellAspect.Y(parameter.FlockingSeparationRadiusY))
	defaultRule := FlockingRule{
		InvRxSq:    flockInvRx,
		InvRySq:    flockInvRy,
		MaxDist:    parameter.FlockingSeparationRadiusX,
		Strength:   parameter.SwarmSeparationStrength,
		WeightMult: 1.0,
	}

	for _, src := range sharedSpecies {
		for _, tgt := range sharedSpecies {
			// Allocate individual rule configs
			rule := defaultRule

			// Specific overrides based on behavioral design
			if src == component.SpeciesQuasar && tgt == component.SpeciesSwarm {
				rule.WeightMult = parameter.SwarmQuasarSeparationWeight
			}

			s.flockMatrix[src][tgt] = &rule
		}
	}

	// Local drain flock: drains separate from each other and observe the shared
	// flock. The reverse entries deliberately remain nil so shared motion never
	// reads or depends on drain positions.
	drainRule := defaultRule
	s.flockMatrix[component.SpeciesDrain][component.SpeciesDrain] = &drainRule
	for _, src := range sharedSpecies {
		rule := defaultRule
		s.flockMatrix[src][component.SpeciesDrain] = &rule
	}
}

func (s *SoftCollisionSystem) Init() {
	s.sharedRoot = vmath.DeriveSeed(s.world.Resources.Rand.DomainRoot(core.DomainShared), s.Name())
	s.rngPlayer = s.world.Rand(core.DomainPlayer, s.Name())
	s.clearCaches()
	s.statCollisions.Store(0)
	s.statImmuneRejects.Store(0)
	s.buffers.Reset()
	s.enabled = true
}

func (s *SoftCollisionSystem) Name() string {
	return "soft_collision"
}

func (s *SoftCollisionSystem) Priority() int {
	return parameter.PrioritySoftCollision
}

func (s *SoftCollisionSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventMetaSystemCommandRequest,
	}
}

func (s *SoftCollisionSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
	}
}

func (s *SoftCollisionSystem) Update() {
	if !s.enabled {
		return
	}

	dtSec := min(s.world.Resources.Time.DeltaTime.Seconds(), parameter.MaxSimulationDeltaSeconds)

	s.rebuildCaches()
	s.processAllCollisions()
	s.processAllFlocking(dtSec)
	s.statCollisions.Add(s.collisions)
	s.statImmuneRejects.Add(s.rejects)
	s.collisions, s.rejects = 0, 0
}

// clearCaches resets all cache slices
func (s *SoftCollisionSystem) clearCaches() {
	for i := range s.caches {
		s.caches[i] = s.caches[i][:0]
	}
}

// rebuildCaches populates position caches from component stores
func (s *SoftCollisionSystem) rebuildCaches() {
	s.clearCaches()

	// Storms (circle positions, not root)
	for _, rootEntity := range s.world.Components.Storm.Entities() {
		stormComp, ok := s.world.Components.Storm.GetPtr(rootEntity)
		if !ok {
			continue
		}
		for i := range component.StormCircleCount {
			if !stormComp.CirclesAlive[i] {
				continue
			}
			circleEntity := stormComp.Circles[i]
			if pos, ok := s.world.Positions.GetPosition(circleEntity); ok {
				s.caches[component.SpeciesStorm] = append(s.caches[component.SpeciesStorm], collisionEntry{entity: circleEntity, x: pos.X, y: pos.Y})
			}
		}
	}

	// Pylons (use spawn position - stationary)
	for _, entity := range s.world.Components.Pylon.Entities() {
		pylonComp, ok := s.world.Components.Pylon.GetPtr(entity)
		if !ok {
			continue
		}
		s.caches[component.SpeciesPylon] = append(s.caches[component.SpeciesPylon], collisionEntry{entity: entity, x: pylonComp.SpawnX, y: pylonComp.SpawnY})
	}
	for _, group := range []struct {
		species  component.SpeciesType
		entities []core.Entity
	}{
		{component.SpeciesDrain, s.world.Components.Drain.Entities()},
		{component.SpeciesSwarm, s.world.Components.Swarm.Entities()},
		{component.SpeciesQuasar, s.world.Components.Quasar.Entities()},
		{component.SpeciesKraken, s.world.Components.Kraken.Entities()},
		{component.SpeciesEye, s.world.Components.Eye.Entities()},
		{component.SpeciesSnake, s.world.Components.SnakeHead.Entities()},
		{component.SpeciesSnake, s.world.Components.SnakeBody.Entities()},
	} {
		for _, entity := range group.entities {
			if pos, ok := s.world.Positions.GetPosition(entity); ok {
				s.caches[group.species] = append(s.caches[group.species], collisionEntry{entity: entity, x: pos.X, y: pos.Y})
			}
		}
	}
	for _, entity := range s.world.Components.Behavior.Entities() {
		b, ok := s.world.Components.Behavior.GetComponent(entity)
		pos, placed := s.world.Positions.GetPosition(entity)
		if ok && placed && int(b.Program) < len(s.world.Resources.Behaviors) {
			species := s.world.Resources.Behaviors[b.Program].Species
			s.caches[species] = append(s.caches[species], collisionEntry{entity: entity, x: pos.X, y: pos.Y})
		}
	}
	s.indexCaches()
	s.buffers.Observe(0, len(s.caches[component.SpeciesDrain]))
	s.buffers.Observe(1, len(s.caches[component.SpeciesSwarm]))
	s.buffers.Observe(2, len(s.caches[component.SpeciesQuasar]))
	s.buffers.Observe(3, len(s.caches[component.SpeciesStorm]))
	s.buffers.Observe(4, len(s.caches[component.SpeciesPylon]))
}

// indexCaches reads what a push or a flock touches of each cached body and files
// the bodies by map block, in cache order
func (s *SoftCollisionSystem) indexCaches() {
	n := 0
	for species := range s.caches {
		entries := s.caches[species]
		n += len(entries)
		for i := range entries {
			e := &entries[i]
			e.species = component.SpeciesType(species)
			e.kinetic, _ = s.world.Components.Kinetic.GetPtr(e.entity)
			e.combat, _ = s.world.Components.Combat.GetPtr(e.entity)
		}
	}
	s.blockCols, s.blockRows = 1, 1
	if cfg := s.world.Resources.Config; n >= softBlocksMin {
		s.blockCols, s.blockRows = cfg.MapWidth>>softBlockShiftX+1, cfg.MapHeight>>softBlockShiftY+1
	}
	blocks := s.blockCols * s.blockRows
	s.start = append(s.start[:0], make([]int32, blocks+1)...)
	s.near = append(s.near[:0], make([]collisionEntry, n)...)
	for species := range s.caches {
		for i := range s.caches[species] {
			s.start[s.block(s.caches[species][i].x, s.caches[species][i].y)+1]++
		}
	}
	for b := 1; b <= blocks; b++ {
		s.start[b] += s.start[b-1]
	}
	// Each block fills from its start, which then stands at its end
	for species := range s.caches {
		for i := range s.caches[species] {
			b := s.block(s.caches[species][i].x, s.caches[species][i].y)
			s.near[s.start[b]] = s.caches[species][i]
			s.start[b]++
		}
	}
	copy(s.start[1:], s.start)
	s.start[0] = 0
}

// block is the block of a cell, one off the map taking the nearest
func (s *SoftCollisionSystem) block(x, y int) int {
	return min(max(y>>softBlockShiftY, 0), s.blockRows-1)*s.blockCols + min(max(x>>softBlockShiftX, 0), s.blockCols-1)
}

// blocksNear is the blocks a reach about a cell crosses: the first, the first of
// its last row, and how many more blocks each row runs
func (s *SoftCollisionSystem) blocksNear(x, y int, reach [2]int) (first, last, more int) {
	first, end := s.block(x-reach[0], y-reach[1]), s.block(x+reach[0], y+reach[1])
	more = end%s.blockCols - first%s.blockCols
	return first, end - more, more
}

// processAllCollisions pushes every target each source overlaps, the sources in
// species and cache order, so a target takes its pushes in the order they stand
func (s *SoftCollisionSystem) processAllCollisions() {
	for sourceType := component.SpeciesType(1); sourceType < component.SpeciesMax; sourceType++ {
		rules := &s.matrix[sourceType]
		sources := s.caches[sourceType]
		if len(sources) == 0 {
			continue
		}
		footprint := false
		for _, rule := range rules {
			footprint = footprint || rule != nil && rule.MemberFootprint
		}
		for i := range sources {
			src := &sources[i]
			// A footprint is read cell by cell against every target of its rules
			for targetType := component.SpeciesType(1); footprint && targetType < component.SpeciesMax; targetType++ {
				if rule := rules[targetType]; rule != nil && rule.MemberFootprint {
					targets := s.caches[targetType]
					for j := range targets {
						if src.entity != targets[j].entity {
							s.tryApplyCollision(src, &targets[j], rule)
						}
					}
				}
			}
			// Apart as most pairs are, which the cached cells say with no store
			// read: a crowd's pairs number its square
			first, last, more := s.blocksNear(src.x, src.y, s.pushReach[sourceType])
			for b := first; b <= last; b += s.blockCols {
				for k := s.start[b]; k < s.start[b+more+1]; k++ {
					tgt := &s.near[k]
					rule := rules[tgt.species]
					if rule == nil || rule.MemberFootprint || src.entity == tgt.entity ||
						!vmath.EllipseContainsPoint(tgt.x, tgt.y, src.x, src.y, rule.SourceInvRx, rule.SourceInvRy) {
						continue
					}
					s.tryApplyCollision(src, tgt, rule)
				}
			}
		}
	}
}

// Shared impulses use the tick and pair so predicted deaths cannot shift later
// draws (D-8). Player targets keep their local stream; entity domain bits are mixed.
func (s *SoftCollisionSystem) impulseStream(source, target core.Entity) *vmath.FastRand {
	if target.Domain() == core.DomainPlayer {
		return s.rngPlayer
	}
	tick := s.world.Resources.Game.State.GetGameTicks()
	s.rngArtifact.Reseed(vmath.MixChain(s.sharedRoot, tick, uint64(source), uint64(target)))
	return &s.rngArtifact
}

// tryApplyCollision checks and applies collision from a source to a target
func (s *SoftCollisionSystem) tryApplyCollision(src, tgt *collisionEntry, rule *SoftCollisionRule) {
	if tgt.kinetic == nil || tgt.combat == nil {
		return
	}

	// Skip if immune or enraged
	if tgt.combat.RemainingKineticImmunity > 0 || tgt.combat.IsEnraged {
		s.rejects++
		return
	}

	var radialX, radialY float64
	if rule.MemberFootprint {
		if !s.footprintsOverlap(src.entity, tgt.entity, component.PositionComponent{X: tgt.x, Y: tgt.y}) {
			return
		}
		radialX, radialY = float64(tgt.x-src.x), float64(tgt.y-src.y)
	} else {
		var hit bool
		radialX, radialY, hit = physics.CheckSoftCollision(
			tgt.x, tgt.y, src.x, src.y, rule.SourceInvRx, rule.SourceInvRy,
		)
		if !hit {
			return
		}
	}
	if tgt.x == src.x && tgt.y == src.y {
		radialX, radialY = s.apart(src.entity, tgt.entity)
	}
	// A push the walls take whole is none, and leaves the target free to steer
	if radialX, radialY = s.open(tgt, radialX, radialY); radialX == 0 && radialY == 0 {
		return
	}

	impulseX, impulseY := physics.ImpulseFromProfile(radialX, radialY, rule.Profile,
		s.impulseStream(src.entity, tgt.entity))

	physics.ApplyImpulse(&tgt.kinetic.Kinetic, impulseX, impulseY)
	s.collisions++

	// Steering and flocking read this window as displacement
	tgt.combat.RemainingKineticImmunity = parameter.SoftCollisionImmunityDuration
}

// apart is the way a body standing on its source's cell parts from it: one the
// pair draws anew each tick, so a pile scatters every way and no side of the map
// draws it, nor a wall at its back sends it there again
func (s *SoftCollisionSystem) apart(source, target core.Entity) (float64, float64) {
	tick := s.world.Resources.Game.State.GetGameTicks()
	angle := float64(vmath.MixChain(tick, uint64(source), uint64(target), s.sharedRoot)>>11) / (1 << 53) * vmath.TwoPi
	return vmath.Cos(angle), vmath.Sin(angle)
}

// open drops each part of a push that runs into a side its target stands against,
// the map's edge or a wall it bounces off by its footprint, as the bounce would
func (s *SoftCollisionSystem) open(tgt *collisionEntry, dirX, dirY float64) (float64, float64) {
	foot, cfg := s.feet[tgt.species], s.world.Resources.Config
	if foot.Width == 0 {
		return dirX, dirY
	}
	closed := func(x, y int) bool {
		return x < foot.HeaderX || y < foot.HeaderY ||
			x > cfg.MapWidth-foot.Width+foot.HeaderX || y > cfg.MapHeight-foot.Height+foot.HeaderY ||
			s.world.Positions.BlocksArea(vmath.Area{X: x - foot.HeaderX, Y: y - foot.HeaderY,
				Width: foot.Width, Height: foot.Height}, component.WallBlockKinetic)
	}
	if dirX != 0 && closed(tgt.x+int(math.Copysign(1, dirX)), tgt.y) {
		dirX = 0
	}
	if dirY != 0 && closed(tgt.x, tgt.y+int(math.Copysign(1, dirY))) {
		dirY = 0
	}
	return dirX, dirY
}

func (s *SoftCollisionSystem) footprintsOverlap(source, target core.Entity, pos component.PositionComponent) bool {
	contains := func(x, y int) bool {
		var occupants [parameter.MaxEntitiesPerCell]core.Entity
		n := copy(occupants[:], s.world.Positions.EntitiesAt(vmath.Point{X: x, Y: y}, position.ScopeShared))
		for _, occupant := range occupants[:n] {
			if member, ok := s.world.Components.Member.GetPtr(occupant); ok && member.HeaderEntity == source {
				return true
			}
		}
		return false
	}
	if contains(pos.X, pos.Y) {
		return true
	}
	if header, ok := s.world.Components.Header.GetPtr(target); ok {
		for _, member := range header.MemberEntries {
			if p, ok := s.world.Positions.GetPosition(member.Entity); ok && contains(p.X, p.Y) {
				return true
			}
		}
	}
	return false
}

// processAllFlocking calculates and integrates continuous separation acceleration:
// each source adds to the targets near it, the sources in species and cache order,
// so a target sums its sources in the order they stand
func (s *SoftCollisionSystem) processAllFlocking(dtSec float64) {
	s.sums = append(s.sums[:0], make([]flockSum, len(s.near))...)
	for k := range s.near {
		// Flocking does not apply if dead, immune to kinetic shifts (recently hit), enraged (attacking), or stunned
		c := s.near[k].combat
		s.sums[k].open = s.near[k].kinetic != nil && c != nil && c.HitPoints > 0 && c.RemainingKineticImmunity <= 0 &&
			!c.IsEnraged && !c.Held()
	}

	// Accumulate repulsion from all active sources
	for sourceType := component.SpeciesType(1); sourceType < component.SpeciesMax; sourceType++ {
		rules := &s.flockMatrix[sourceType]
		sources := s.caches[sourceType]
		for j := range sources {
			src := &sources[j]
			first, last, more := s.blocksNear(src.x, src.y, s.flockReach[sourceType])
			for b := first; b <= last; b += s.blockCols {
				for k := s.start[b]; k < s.start[b+more+1]; k++ {
					tgt, sum := &s.near[k], &s.sums[k]
					rule := rules[tgt.species]
					if rule == nil || !sum.open || src.entity == tgt.entity { // Prevent self-repulsion
						continue
					}

					accX, accY, applied := s.calculateFlockingAccel(src, tgt, rule)
					if applied {
						sum.x += accX
						sum.y += accY
						sum.any = true
					}
				}
			}
		}
	}

	// Integrate and apply accumulated acceleration
	for k := range s.sums {
		if sum := &s.sums[k]; sum.any {
			s.near[k].kinetic.VelX += sum.x * dtSec
			s.near[k].kinetic.VelY += sum.y * dtSec
		}
	}
}

// calculateFlockingAccel computes the separation vector pushed onto the target by the source
func (s *SoftCollisionSystem) calculateFlockingAccel(src, tgt *collisionEntry, rule *FlockingRule) (accelX, accelY float64, applied bool) {
	// Source is the center. Does its ellipse overlap the target?
	if !vmath.EllipseContainsPoint(tgt.x, tgt.y, src.x, src.y, rule.InvRxSq, rule.InvRySq) {
		return 0, 0, false
	}

	// Vector points from Source to Target (pushing Target away)
	dx := float64(tgt.x - src.x)
	dy := float64(tgt.y - src.y)

	if dx == 0 && dy == 0 {
		dx, dy = s.apart(src.entity, tgt.entity)
	}

	dist := vmath.Magnitude(dx, dy)
	dirX, dirY := dx/dist, dy/dist

	// Weight inversely proportional to distance: (MaxDist - dist) / MaxDist
	weight := max((rule.MaxDist-dist)/rule.MaxDist, 0)

	// Apply species-specific interaction modifier and base strength
	weight *= rule.WeightMult
	accelMag := rule.Strength * weight

	return dirX * accelMag, dirY * accelMag, true
}

func (s *SoftCollisionSystem) SaveLocal() ([]byte, error) { return json.Marshal(s.sharedRoot) }

func (s *SoftCollisionSystem) LoadLocal(data []byte) error {
	if err := json.Unmarshal(data, &s.sharedRoot); err != nil {
		return fmt.Errorf("soft_collision: %w", err)
	}
	return nil
}
