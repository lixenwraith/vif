package system

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
	"github.com/lixenwraith/vmath/physics"
)

// particleBehaviorOrder is the update order: dust, then decay before blossom
var particleBehaviorOrder = [...]component.ParticleBehavior{
	component.ParticleDust,
	component.ParticleDecay,
	component.ParticleBlossom,
}

// particleAnchor names what particles orbit. A behavior's profile holds an orbit for
// each kind that pulls it; the nearest such anchor holds each particle, except that a
// vortex holds all of a behavior with a vortex orbit while it lasts.
type particleAnchor uint8

const (
	anchorCursor particleAnchor = iota // the local cursor while its energy is nonzero
	anchorKraken                       // a Kraken while it spins or charges
	anchorVortex                       // the button a vortex names
	anchorGale                         // that cursor again while its gale burns
	anchorCount
)

// particleOrbit tunes the spring holding a particle on its orbit; zero stiffness is an
// anchor kind that does not pull the behavior
type particleOrbit struct {
	stiffness            float64 // pull toward the orbit radius (1/s²)
	radiusMin, radiusMax float64 // cells past the anchor's edge, in its orbit's space
	damping              float64 // radial damping (1/s)
	drag                 float64 // quadratic drag while orbiting (1/cell)
	speed                float64 // tangential speed on entering orbit (cells/s)
	carry                float64 // how fast it is brought to that speed, less by its orbit's width (1/s); 0 lets it coast
	bounce               float64 // restitution off walls and bounds while held; 0 leaves the behavior's own
}

// particleProfile is everything that differs between behaviors. A falling
// behavior enters orbit with a tangential kick and leaves it back into its fall;
// dust orbits the cursor from spawn and only loses the pull while its anchor lapses.
type particleProfile struct {
	fall     float64          // spawn and gravity direction: 1 down, -1 up, 0 none
	color    [3]color.RGB     // by glyph level
	lifetime [3]time.Duration // by glyph level; 0 is no timer, an infinite life
	protect  component.ProtectionFlags
	runeSwap float64 // chance of a new rune on entering a cell
	bounce   float64 // restitution off walls and bounds; 0 destroys the particle instead
	jitter   float64 // random velocity added every tick (cells/s)
	drag     float64 // quadratic drag while not orbiting (1/cell)
	orbits   [anchorCount]particleOrbit
}

// A vortex draws its particles in from across the map, so its orbits take a slow
// entry and are damped hard: the angular momentum a far particle brings in would
// otherwise fling it off the map. Decay and blossom fall alike and share one.
var (
	fallVortexOrbit = particleOrbit{
		stiffness: parameter.VortexStiffness,
		radiusMin: parameter.VortexRadiusMin, radiusMax: parameter.VortexRadiusMax,
		damping: parameter.VortexDamping, drag: parameter.VortexDrag, speed: parameter.VortexSpeed,
	}
	particleProfiles = [component.ParticleBehaviorCount]particleProfile{
		component.ParticleDecay: {
			fall:     1,
			color:    [3]color.RGB{visual.RgbDecay, visual.RgbDecay, visual.RgbDecay},
			runeSwap: parameter.ParticleChangeChance,
			orbits: [anchorCount]particleOrbit{
				anchorKraken: {
					stiffness: parameter.DecayOrbitStiffness,
					radiusMin: parameter.DecayOrbitRadiusMin, radiusMax: parameter.DecayOrbitRadiusMax,
					damping: parameter.DecayOrbitDamping, drag: parameter.DecayOrbitDrag, speed: parameter.DecayOrbitSpeed,
				},
				anchorVortex: fallVortexOrbit,
			},
		},
		component.ParticleBlossom: {
			fall:     -1,
			color:    [3]color.RGB{visual.RgbBlossom, visual.RgbBlossom, visual.RgbBlossom},
			runeSwap: parameter.ParticleChangeChance,
			orbits: [anchorCount]particleOrbit{
				anchorVortex: fallVortexOrbit,
				anchorGale: {
					stiffness: parameter.BlossomOrbitStiffness,
					radiusMin: parameter.BlossomOrbitRadiusMin, radiusMax: parameter.BlossomOrbitRadiusMax,
					damping: parameter.BlossomOrbitDamping, speed: parameter.BlossomOrbitSpeed,
					carry: parameter.BlossomOrbitCarry, bounce: parameter.DustWallRestitution,
				},
			},
		},
		component.ParticleDust: {
			color:    [3]color.RGB{visual.RgbDustDark, visual.RgbDustNormal, visual.RgbDustBright},
			lifetime: [3]time.Duration{parameter.DustTimerDark, parameter.DustTimerNormal, parameter.DustTimerBright},
			protect:  component.ProtectFromSpecies,
			bounce:   parameter.DustWallRestitution,
			jitter:   parameter.DustJitter,
			drag:     parameter.DustGlobalDrag,
			orbits: [anchorCount]particleOrbit{
				anchorCursor: {
					stiffness: parameter.DustAttractionBase,
					radiusMin: parameter.DustOrbitRadiusMin, radiusMax: parameter.DustOrbitRadiusMax,
					damping: parameter.DustDamping, drag: parameter.DustGlobalDrag, speed: parameter.DustInitialSpeed,
				},
				anchorVortex: {
					stiffness: parameter.DustVortexStiffness,
					radiusMin: parameter.DustVortexRadiusMin, radiusMax: parameter.DustVortexRadiusMax,
					damping: parameter.DustVortexDamping, drag: parameter.DustVortexDrag, speed: parameter.DustVortexSpeed,
				},
			},
		},
	}
)

// validParticle reports a behavior ParticleSystem implements; zero is invalid so an
// omitted event discriminator cannot create the wrong particle
func validParticle(b component.ParticleBehavior) bool {
	return b > component.ParticleNone && b < component.ParticleBehaviorCount
}

// particleBehaviorState keeps behavior-specific collision bookkeeping and
// diagnostics separate while all particles share their system RNG.
type particleBehaviorState struct {
	hitThisFrame       map[core.Entity]bool
	processedGridCells map[int]bool

	statCount            *atomic.Int64
	statApplied          *atomic.Int64
	statWallCollisions   *atomic.Int64
	statBoundaryHits     *atomic.Int64
	statGridSteps        *atomic.Int64
	statProtectedRejects *atomic.Int64
	buffers              bufferTelemetry
}

// orbitCenter is one anchor this tick, in precise cells, and its orbit: round at
// aspect, its radii counted from edge, and spin the turn a particle takes on entering
// it, a random one where zero
type orbitCenter struct {
	x, y, spin, edge float64
	aspect           vmath.Aspect
	anchor           particleAnchor
}

type impulseAcc struct {
	vx, vy float64
	hits   int
}

func posKey(x, y int) uint64 {
	return uint64(x)<<32 | uint64(uint32(y))
}

// ParticleSystem moves dust, decay and blossom particles and detonates dust.
type ParticleSystem struct {
	world *engine.World
	rng   *vmath.FastRand

	behavior [component.ParticleBehaviorCount]particleBehaviorState
	entities []core.Entity
	deathBuf []core.Entity
	carried  []core.Entity // what the cave's steps carry, refilled in place
	centers  []orbitCenter

	// The dust chase boost follows cursor jumps, one stagger group (0-2) per jump
	lastCursorX, lastCursorY int
	staggerTick              uint8

	// The behavior a vortex holds round the button in slot vortexButton until it lapses
	vortexBehavior  component.ParticleBehavior
	vortexButton    int
	vortexRemaining time.Duration

	// Dust's drain contacts: one drain per cell, as co-located drains destroy each other
	drains   map[uint64]core.Entity
	impulses map[core.Entity]impulseAcc

	// Conversion and detonation scratch; refilled in place
	transformBuf []event.ParticleSpawnEntry
	destroyBuf   []core.Entity
	flashBuf     []core.Entity
	centerCells  map[uint64]struct{}
	centerBuf    []event.ExplosionCenterEntry
	blast        blastArea

	statDustCreated    *atomic.Int64
	statDustDestroyed  *atomic.Int64
	statCentersDropped *atomic.Int64
	rejects            rejectionTelemetry
	dustBuffers        bufferTelemetry

	toggle
}

// Buffer telemetry slots for dust conversion and detonation
const (
	bufDustTransform = iota
	bufDustFlash
	bufDustImpulses
	bufDustCenters
)

// NewParticleSystem creates the unified particle system.
func NewParticleSystem(world *engine.World) engine.System {
	s := &ParticleSystem{
		world:        world,
		entities:     make([]core.Entity, 0, 256),
		deathBuf:     make([]core.Entity, 0, 128),
		drains:       make(map[uint64]core.Entity, 16),
		impulses:     make(map[core.Entity]impulseAcc, 16),
		transformBuf: make([]event.ParticleSpawnEntry, 0, 256),
		destroyBuf:   make([]core.Entity, 0, 256),
		flashBuf:     make([]core.Entity, 0, 64),
		centerCells:  make(map[uint64]struct{}, 256),
		centerBuf:    make([]event.ExplosionCenterEntry, 0, parameter.ExplosionCenterCap),
	}

	reg := world.Resources.Status
	for _, behavior := range particleBehaviorOrder {
		state := &s.behavior[behavior]
		state.hitThisFrame = make(map[core.Entity]bool)
		state.processedGridCells = make(map[int]bool)

		name := component.ParticleBehaviorNames[behavior]
		state.statCount = reg.Ints.Get(name + ".count")
		state.statApplied = reg.Ints.Get(name + ".applied")
		state.statWallCollisions = reg.Ints.Get(name + ".wall_collisions")
		state.statBoundaryHits = reg.Ints.Get(name + ".boundary_hits")
		state.statGridSteps = reg.Ints.Get(name + ".grid_steps")
		state.statProtectedRejects = reg.Ints.Get(name + ".protected_rejects")
		state.buffers = newBufferTelemetry(reg, name, "hit_entities", "processed_cells")
	}
	s.statDustCreated = reg.Ints.Get("dust.created")
	s.statDustDestroyed = reg.Ints.Get("dust.destroyed")
	s.statCentersDropped = reg.Ints.Get("dust.centers_dropped")
	s.rejects = newRejectionTelemetry(reg, "particle")
	s.dustBuffers = newBufferTelemetry(reg, "dust", "transform", "flash", "impulses", "centers")

	return s
}

// Init resets session state for a new game.
func (s *ParticleSystem) Init() {
	s.entities = s.entities[:0]
	s.deathBuf = s.deathBuf[:0]
	s.centers = s.centers[:0]
	s.rng = s.world.Rand(core.DomainPlayer, s.Name())
	s.lastCursorX, s.lastCursorY, s.staggerTick = 0, 0, 0
	s.vortexBehavior, s.vortexButton, s.vortexRemaining = component.ParticleNone, 0, 0
	clear(s.drains)
	clear(s.impulses)
	for _, behavior := range particleBehaviorOrder {
		state := &s.behavior[behavior]
		clear(state.hitThisFrame)
		clear(state.processedGridCells)
		state.statCount.Store(0)
		state.statApplied.Store(0)
		state.statWallCollisions.Store(0)
		state.statBoundaryHits.Store(0)
		state.statGridSteps.Store(0)
		state.statProtectedRejects.Store(0)
		state.buffers.Reset()
	}
	s.statDustCreated.Store(0)
	s.statDustDestroyed.Store(0)
	s.statCentersDropped.Store(0)
	s.rejects.Reset()
	s.dustBuffers.Reset()
	s.enabled = true
}

// Name returns the system's registry name.
func (s *ParticleSystem) Name() string {
	return "particle"
}

// Priority returns the system's update priority.
func (s *ParticleSystem) Priority() int {
	return parameter.PriorityParticle
}

// EventTypes returns the particle events handled by the system.
func (s *ParticleSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventParticleWave,
		event.EventParticleVortex,
		event.EventParticleSpawnOne,
		event.EventParticleSpawnBatch,
		event.EventDustAllRequest,
		event.EventFireSpecialRequest,
		event.EventMetaSystemCommandRequest,
	}
}

// HandleEvent resolves generic particle requests by their behavior field.
func (s *ParticleSystem) HandleEvent(ev event.GameEvent) {
	if ev.Type == event.EventMetaSystemCommandRequest {
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok {
			if payload.SystemName == s.Name() {
				s.enabled = payload.Enabled
			}
		}
	}

	// A pooled payload is released on every path, disabled included
	if !s.enabled {
		s.rejects.disabled.Add(1)
		if batch, ok := ev.Payload.(*event.BatchPayload[event.ParticleSpawnEntry]); ok {
			event.ParticleBatchPool.Release(batch)
		}
		return
	}

	switch ev.Type {
	case event.EventParticleWave:
		if payload, ok := ev.Payload.(*event.ParticleWavePayload); ok {
			s.spawnWave(payload)
		}

	case event.EventParticleVortex:
		if payload, ok := ev.Payload.(*event.ParticleVortexPayload); ok {
			s.vortex(payload)
		}

	case event.EventParticleSpawnOne:
		if p, ok := ev.Payload.(*event.ParticleSpawnPayload); ok {
			s.spawnRequested(event.ParticleSpawnEntry{
				Behavior: p.Behavior, X: p.X, Y: p.Y, Char: p.Char, Level: p.Level, SkipStartCell: p.SkipStartCell,
			})
		}

	case event.EventParticleSpawnBatch:
		if batch, ok := ev.Payload.(*event.BatchPayload[event.ParticleSpawnEntry]); ok {
			for i := range batch.Entries {
				s.spawnRequested(batch.Entries[i])
			}
			event.ParticleBatchPool.Release(batch)
		}

	case event.EventFireSpecialRequest:
		if p, ok := ev.Payload.(*event.FireSpecialRequestPayload); ok {
			if cursor := s.world.ResolveOwnedCursor(p.Entity); cursor != 0 {
				s.detonateDust(cursor, p.Repeat)
			} else {
				s.rejects.cursor.Add(1)
			}
		}

	case event.EventDustAllRequest:
		if cursorPos, ok := s.world.LocalCursor(); ok {
			s.convertGlyphs(cursorPos.X, cursorPos.Y, nil, nil)
		}
	}
}

// Update carries the particles the cave's scroll moves this tick, then advances dust,
// then decay, then blossom. A detached reusable entity list permits immediate
// removals from the shared component store.
func (s *ParticleSystem) Update() {
	if !s.enabled {
		return
	}

	if steps := s.world.Resources.Cave.Steps; steps > 0 {
		s.carry(steps)
	}
	particles := s.world.Components.Particle
	if particles.CountEntities() > 0 {
		s.entities = append(s.entities[:0], particles.Entities()...)
		var present [component.ParticleBehaviorCount]bool
		for _, entity := range s.entities {
			if particle, ok := particles.GetPtr(entity); ok {
				present[particle.Behavior] = true
			}
		}
		for _, behavior := range particleBehaviorOrder {
			if present[behavior] {
				s.updateBehavior(behavior)
			}
		}
	}

	s.vortexRemaining = max(s.vortexRemaining-s.world.Resources.Time.DeltaTime, 0)

	var counts [component.ParticleBehaviorCount]int64
	for _, entity := range particles.Entities() {
		particle, ok := particles.GetComponent(entity)
		if ok && validParticle(particle.Behavior) {
			counts[particle.Behavior]++
		}
	}
	for _, behavior := range particleBehaviorOrder {
		s.behavior[behavior].statCount.Store(counts[behavior])
	}
}

// spawnRequested spawns a requested particle on a cell of the map. Dust orbits the local
// cursor, so it needs one, and a dark glyph carries no dust; a mote is dust at any level.
func (s *ParticleSystem) spawnRequested(e event.ParticleSpawnEntry) {
	if !s.world.Positions.InBounds(vmath.Point{X: e.X, Y: e.Y}) {
		return
	}
	if e.Behavior != component.ParticleDust {
		s.spawnOne(e, 0, 0)
		return
	}
	if e.Level == component.GlyphDark && !e.Mote {
		return
	}
	cursor, ok := s.world.LocalCursor()
	if !ok {
		return
	}
	s.spawnOne(e, cursor.X, cursor.Y)
	s.statDustCreated.Add(1)
}

// spawnOne creates one particle. A falling one takes its fall; any other enters
// orbit at once around the cursor cell (cx, cy), or is thrown straight out from it.
func (s *ParticleSystem) spawnOne(e event.ParticleSpawnEntry, cx, cy int) {
	if !validParticle(e.Behavior) {
		return
	}
	prof := &particleProfiles[e.Behavior]
	level := min(max(e.Level, component.GlyphDark), component.GlyphBright)

	particle := component.ParticleComponent{
		Behavior: e.Behavior, Rune: e.Char, LastIntX: -1, LastIntY: -1, ChaseBoost: 1,
	}
	if e.SkipStartCell {
		particle.LastIntX, particle.LastIntY = e.X, e.Y
	}
	preciseX, preciseY := vmath.Point{X: e.X, Y: e.Y}.Center()
	kinetic := physics.Kinetic{PreciseX: preciseX, PreciseY: preciseY}
	if prof.fall != 0 {
		kinetic.VelY = prof.fall * s.fallSpeed()
		kinetic.AccelY = prof.fall * parameter.ParticleAcceleration
	} else {
		// Draw order: radius, turn, stagger group
		orbit := &prof.orbits[anchorCursor]
		particle.OrbitRadius = orbit.radiusMin + s.rng.Float64()*(orbit.radiusMax-orbit.radiusMin)
		particle.Anchor = uint8(anchorCursor)
		spin := s.turn()
		aspect := s.world.Resources.Config.CellAspect
		centerX, centerY := vmath.Point{X: cx, Y: cy}.Center()
		dx, dy := preciseX-centerX, aspect.Circular(preciseY-centerY)
		kinetic.VelX, kinetic.VelY = orbitKick(dx, dy, orbit.speed, spin, aspect)
		if e.Throw > 0 && e.Ripen > 0 {
			// The pull alone would stand it as it ripens; the drag turns it back before that
			outX, outY := vmath.Normalize2D(dx, dy)
			kinetic.VelX, kinetic.VelY = e.Throw*outX, aspect.FromCircular(e.Throw*outY)
			kinetic.AccelX, kinetic.AccelY = -kinetic.VelX/e.Ripen.Seconds(), -kinetic.VelY/e.Ripen.Seconds()
		}
		particle.ResponseGroup = uint8(s.rng.Intn(3))
		particle.Orbiting = true
	}

	entity := s.world.CreateEntity(core.DomainPlayer)
	s.world.Positions.SetPosition(entity, component.PositionComponent{X: e.X, Y: e.Y})
	s.world.Components.Particle.SetComponent(entity, particle)
	s.world.Components.Kinetic.SetComponent(entity, component.KineticComponent{Kinetic: kinetic})
	s.world.Components.Sigil.SetComponent(entity, component.SigilComponent{Rune: e.Char, Color: prof.color[level]})
	if prof.protect != 0 {
		s.world.Components.Protection.SetComponent(entity, component.ProtectionComponent{Mask: prof.protect})
	}
	if life := prof.lifetime[level]; life > 0 {
		armTimer(s.world, entity, component.TimerLifetime, life)
	}
	if e.Ripen > 0 {
		armTimer(s.world, entity, component.TimerCooldown, e.Ripen)
	}
}

// spawnWave creates one particle per column at a falling behavior's starting edge,
// across the map or the columns of the button the payload names
func (s *ParticleSystem) spawnWave(p *event.ParticleWavePayload) {
	behavior := p.Behavior
	if !validParticle(behavior) || particleProfiles[behavior].fall == 0 {
		return
	}
	config := s.world.Resources.Config
	y := 0
	if particleProfiles[behavior].fall < 0 {
		y = config.MapHeight - 1
	}
	from, to := 0, config.MapWidth
	if p.Button != 0 {
		x, _, w, _, _ := s.buttonRect(p.Button)
		from, to = max(x, 0), min(x+w, config.MapWidth)
	}
	for column := from; column < to; column++ {
		char := parameter.AlphanumericRunes[s.rng.Intn(len(parameter.AlphanumericRunes))]
		s.spawnOne(event.ParticleSpawnEntry{Behavior: behavior, X: column, Y: y, Char: char}, 0, 0)
	}
}

// vortex turns the glyph field into particles of one behavior, as a Kraken turns what
// it covers into decay, and holds all of that behavior round one button until the
// duration lapses, if its profile has a vortex orbit; a new vortex replaces the last
func (s *ParticleSystem) vortex(p *event.ParticleVortexPayload) {
	if !validParticle(p.Behavior) {
		return
	}
	s.vortexBehavior, s.vortexButton = p.Behavior, p.Button
	s.vortexRemaining = time.Duration(p.DurationMs) * time.Millisecond
	s.destroyBuf = s.destroyBuf[:0]
	for _, e := range s.world.Components.Glyph.Entities() {
		// Glyph mechanics are player-domain; a shared glyph is a gold member
		if e.Domain() == core.DomainPlayer && !s.world.Components.Death.HasEntity(e) && !s.behindWall(e) {
			s.destroyBuf = append(s.destroyBuf, e)
		}
	}
	event.EmitParticleDeath(s.world.Resources.Event.Queue, p.Behavior, s.destroyBuf...)
	s.destroyBuf = s.destroyBuf[:0]
}

// behindWall reports a glyph standing in rock or a wall, as scenery may: it is
// behind them, where no conversion reaches
func (s *ParticleSystem) behindWall(e core.Entity) bool {
	pos, ok := s.world.Positions.GetPosition(e)
	return ok && s.world.Positions.Blocks(pos, component.WallBlockSpawn)
}

// carry moves every particle no anchor holds left with the cave's steps, the cell it
// last entered with it, so it falls, rises or wanders in the cave's frame and enters
// a cell only by its own motion; one carried off the map is gone
func (s *ParticleSystem) carry(steps int) {
	particles, kinetics := s.world.Components.Particle, s.world.Components.Kinetic
	s.carried = s.carried[:0]
	for _, e := range particles.Entities() {
		if p, ok := particles.GetPtr(e); ok && !p.Orbiting && kinetics.HasEntity(e) {
			p.LastIntX -= steps
			s.carried = append(s.carried, e)
		}
	}
	if len(s.carried) == 0 {
		return
	}
	s.destroyBuf = s.world.Positions.Shift(s.carried, -steps, 0, s.destroyBuf[:0])
	for _, e := range s.carried {
		if k, ok := kinetics.GetPtr(e); ok {
			k.PreciseX -= float64(steps)
		}
	}
	// One a full cell refused is placed by its next move; one off the map is gone
	s.destroyBuf = slices.DeleteFunc(s.destroyBuf, func(e core.Entity) bool {
		pos, _ := s.world.Positions.GetPosition(e)
		return pos.X >= 0
	})
	for _, e := range s.destroyBuf {
		if p, ok := particles.GetComponent(e); ok && validParticle(p.Behavior) {
			s.behavior[p.Behavior].statBoundaryHits.Add(1)
		}
	}
	s.world.DestroyEntitiesBatch(s.destroyBuf)
}

// buttonRect places the button in slot on this map; ok is false when none is there
func (s *ParticleSystem) buttonRect(slot int) (x, y, w, h int, ok bool) {
	buttons := s.world.Components.Button
	buttons.Each(func(_ core.Entity, b *component.ButtonComponent) bool {
		if b.Slot != slot {
			return true
		}
		config := s.world.Resources.Config
		x, y, w, h = component.ButtonRect(slot, buttons.CountEntities(), config.MapWidth, config.MapHeight)
		ok = true
		return false
	})
	return x, y, w, h, ok
}

// turn draws a particle's direction round its orbit
func (s *ParticleSystem) turn() float64 {
	if s.rng.Intn(2) == 0 {
		return -1
	}
	return 1
}

func (s *ParticleSystem) fallSpeed() float64 {
	return parameter.ParticleMinSpeed + s.rng.Float64()*(parameter.ParticleMaxSpeed-parameter.ParticleMinSpeed)
}

// orbitKick is a tangential velocity of speed around a center at circular-space
// offset (dx, dy), turning the way the Kraken's legs do for a positive spin
func orbitKick(dx, dy, speed, spin float64, aspect vmath.Aspect) (vx, vy float64) {
	tx, ty := vmath.Normalize2D(vmath.Perpendicular(dx, dy))
	return tx * speed * spin, aspect.FromCircular(ty * speed * spin)
}

// updateBehavior integrates every particle of one behavior: anchor pull or fall,
// then a swept path that applies the behavior's contact rule to each entered cell.
func (s *ParticleSystem) updateBehavior(behavior component.ParticleBehavior) {
	prof := &particleProfiles[behavior]
	state := &s.behavior[behavior]
	clear(state.processedGridCells)
	clear(state.hitThisFrame)
	s.deathBuf = s.deathBuf[:0]
	if behavior == component.ParticleDust {
		s.collectDrains()
	}

	dtSec := min(s.world.Resources.Time.DeltaTime.Seconds(), parameter.MaxSimulationDeltaSeconds)
	gameWidth := s.world.Resources.Config.MapWidth
	gameHeight := s.world.Resources.Config.MapHeight
	centers, chase := s.anchors(behavior)
	particles := s.world.Components.Particle

	for _, entity := range s.entities {
		// Live pointers: the only structural change in the body is the annihilation
		// that destroys this particle too, after which neither is read
		particle, ok := particles.GetPtr(entity)
		if !ok || particle.Behavior != behavior {
			continue
		}
		kineticComp, ok := s.world.Components.Kinetic.GetPtr(entity)
		if !ok {
			continue
		}
		kinetic := &kineticComp.Kinetic

		if prof.jitter > 0 {
			angle := s.rng.Float64() * vmath.TwoPi
			kinetic.VelX += vmath.Cos(angle) * prof.jitter
			kinetic.VelY += vmath.Sin(angle) * prof.jitter
		}
		center, anchored := nearestCenter(centers, kinetic.PreciseX, kinetic.PreciseY)
		s.steer(prof, particle, kinetic, center, anchored, chase, dtSec)
		bounce := prof.bounce
		if anchored {
			bounce = max(bounce, prof.orbits[center.anchor].bounce)
		}

		prevX, prevY := kinetic.PreciseX, kinetic.PreciseY
		curX, curY := physics.Integrate(kinetic, dtSec)
		if bounce > 0 {
			rx := physics.ReflectBoundsDampedX(kinetic, 0, gameWidth-1, bounce)
			ry := physics.ReflectBoundsDampedY(kinetic, 0, gameHeight-1, bounce)
			if rx || ry {
				state.statBoundaryHits.Add(1)
				curX, curY = physics.GridPos(kinetic)
			}
		}

		destroyParticle := false
		if curX != particle.LastIntX || curY != particle.LastIntY {
			lastSafe := vmath.PointAt(prevX, prevY)
			lastSafeX, lastSafeY := lastSafe.X, lastSafe.Y
			traverser := vmath.NewGridTraverser(prevX, prevY, kinetic.PreciseX, kinetic.PreciseY)
			for traverser.Next() {
				state.statGridSteps.Add(1)
				x, y := traverser.Pos()
				if x == particle.LastIntX && y == particle.LastIntY {
					continue
				}
				if !s.world.Positions.InBounds(vmath.Point{X: x, Y: y}) {
					if bounce == 0 {
						state.statBoundaryHits.Add(1)
						destroyParticle = true
						break
					}
					continue // bound reflection already holds a bouncing particle in
				}
				if s.world.Positions.Blocks(vmath.Point{X: x, Y: y}, component.WallBlockParticle) {
					state.statWallCollisions.Add(1)
					if bounce == 0 {
						destroyParticle = true
						break
					}
					if x != lastSafeX {
						physics.ReflectVelocityX(kinetic, bounce)
					}
					if y != lastSafeY {
						physics.ReflectVelocityY(kinetic, bounce)
					}
					kinetic.PreciseX, kinetic.PreciseY = vmath.Point{X: lastSafeX, Y: lastSafeY}.Center()
					curX, curY = lastSafeX, lastSafeY
					break
				}
				lastSafeX, lastSafeY = x, y
				if s.touch(behavior, state, entity, kinetic, x, y, gameWidth) {
					destroyParticle = true
					break
				}
			}
		}

		if destroyParticle {
			// Collision, wall and boundary removal share one immediate path with no death effect
			s.world.DestroyEntity(entity)
			continue
		}

		if particle.LastIntX != curX || particle.LastIntY != curY {
			if prof.runeSwap > 0 && s.rng.Float64() < prof.runeSwap {
				particle.Rune = parameter.AlphanumericRunes[s.rng.Intn(len(parameter.AlphanumericRunes))]
				if sigil, ok := s.world.Components.Sigil.GetPtr(entity); ok {
					sigil.Rune = particle.Rune
				}
			}
			particle.LastIntX = curX
			particle.LastIntY = curY
			s.world.Positions.SetPosition(entity, component.PositionComponent{X: curX, Y: curY})
		}
		s.fade(prof, entity)
	}

	switch behavior {
	case component.ParticleDust:
		s.dustBuffers.Observe(bufDustImpulses, len(s.impulses))
		s.applyDrainImpulses()
	case component.ParticleDecay, component.ParticleBlossom:
		if len(s.deathBuf) > 0 {
			event.EmitDeath(s.world.Resources.Event.Queue, component.DeathFlash, s.deathBuf...)
		}
	}
	state.buffers.Observe(0, len(state.hitThisFrame))
	state.buffers.Observe(1, len(state.processedGridCells))
}

// anchors resolves this tick's orbit centers for one behavior; chase reports a cursor
// jump, which boosts the stagger group it selects
func (s *ParticleSystem) anchors(behavior component.ParticleBehavior) (centers []orbitCenter, chase bool) {
	s.centers = s.centers[:0]
	prof := &particleProfiles[behavior]
	// A live vortex holds all of its behavior, round at the button's own proportions
	// so the orbit hugs the block
	if s.vortexRemaining > 0 && s.vortexBehavior == behavior && prof.orbits[anchorVortex].stiffness > 0 {
		if x, y, w, h, ok := s.buttonRect(s.vortexButton); ok {
			s.centers = append(s.centers, orbitCenter{x: float64(x) + float64(w)/2, y: float64(y) + float64(h)/2,
				spin: 1, edge: float64(w) / 2, aspect: vmath.Aspect(float64(h) / float64(w)), anchor: anchorVortex})
			return s.centers, false
		}
	}
	aspect := s.world.Resources.Config.CellAspect
	for anchor := range anchorCount {
		if prof.orbits[anchor].stiffness == 0 {
			continue
		}
		switch anchor {
		case anchorCursor:
			// The visible cursor, a viewer's the one it follows: the D-18 prediction while
			// this instance's placements are outstanding
			viewed := s.world.Resources.Player.Viewed()
			cursorPos, ok := s.world.CursorCell(viewed)
			if !ok {
				continue
			}
			dx, dy := cursorPos.X-s.lastCursorX, cursorPos.Y-s.lastCursorY
			s.lastCursorX, s.lastCursorY = cursorPos.X, cursorPos.Y
			if vmath.Magnitude(float64(dx), float64(dy)) > parameter.DustChaseThreshold {
				chase = true
				s.staggerTick = (s.staggerTick + 1) % 3
			}
			// Energy of either sign pulls, as it raises the shield; a fixed cursor pulls
			// none, so its dust drifts where it was thrown
			if energy, ok := s.world.Components.Energy.GetComponent(viewed); ok && energy.Current != 0 &&
				!s.world.Resources.Config.CursorsFixed {
				x, y := vmath.Point{X: cursorPos.X, Y: cursorPos.Y}.Center()
				s.centers = append(s.centers, orbitCenter{x: x, y: y, aspect: aspect, anchor: anchor})
			}
		case anchorKraken:
			for _, e := range s.world.Components.Kraken.Entities() {
				kraken, ok := s.world.Components.Kraken.GetComponent(e)
				if !ok || (kraken.State != component.KrakenSpin && kraken.State != component.KrakenMove) {
					continue
				}
				body, ok := s.world.Components.Kinetic.GetComponent(e)
				if !ok {
					continue
				}
				s.centers = append(s.centers, orbitCenter{x: body.PreciseX, y: body.PreciseY, spin: kraken.TurnDir,
					aspect: aspect, anchor: anchor})
			}
		case anchorGale:
			// The cursor dust would circle, about its shield and the way its wind turns
			viewed := s.world.Resources.Player.Viewed()
			cell, ok := s.world.CursorCell(viewed)
			boost, held := s.world.Components.Boost.GetPtr(viewed)
			if !ok || !held || !boost.Lit(component.BoostGale) {
				continue
			}
			edge := parameter.PlayerShieldRadius
			if shield, ok := s.world.Components.Shield.GetPtr(viewed); ok && shield.Radius > 0 {
				edge = shield.Radius
			}
			x, y := vmath.Point{X: cell.X, Y: cell.Y}.Center()
			s.centers = append(s.centers, orbitCenter{x: x, y: y, spin: 1, edge: edge, aspect: aspect, anchor: anchor})
		}
	}
	return s.centers, chase
}

// nearestCenter returns the center closest to (x, y) in its own orbit's space
func nearestCenter(centers []orbitCenter, x, y float64) (orbitCenter, bool) {
	best, bestDist := orbitCenter{}, math.Inf(1)
	for _, c := range centers {
		dx, dy := x-c.x, c.aspect.Circular(y-c.y)
		if d := dx*dx + dy*dy; d < bestDist {
			best, bestDist = c, d
		}
	}
	return best, len(centers) > 0
}

// steer applies an anchor's pull, or a falling particle's release back into its fall
func (s *ParticleSystem) steer(prof *particleProfile, p *component.ParticleComponent, k *physics.Kinetic,
	c orbitCenter, anchored, chase bool, dtSec float64) {
	drag := prof.drag
	switch {
	case anchored:
		// Orbit physics runs in the anchor's space, where its orbit is round
		aspect, orbit := c.aspect, &prof.orbits[c.anchor]
		dx, dy := k.PreciseX-c.x, aspect.Circular(k.PreciseY-c.y)
		// A falling particle enters each time an anchor catches it; any particle enters
		// an orbit of another kind, which its radius was not drawn for
		if !p.Orbiting && prof.fall != 0 || p.Anchor != uint8(c.anchor) {
			p.OrbitRadius = c.edge + orbit.radiusMin + s.rng.Float64()*(orbit.radiusMax-orbit.radiusMin)
			p.Anchor = uint8(c.anchor)
			spin := c.spin
			if spin == 0 {
				spin = s.turn()
			}
			k.VelX, k.VelY = orbitKick(dx, dy, orbit.speed, spin, aspect)
		}
		if chase && p.ResponseGroup == s.staggerTick {
			p.ChaseBoost = parameter.DustChaseBoost
		} else if p.ChaseBoost > 1 {
			p.ChaseBoost = max(p.ChaseBoost-parameter.DustChaseDecay*dtSec, 1)
		}

		ax, ay := physics.OrbitalEquilibrium(dx, dy, p.OrbitRadius, orbit.stiffness*max(p.ChaseBoost, 1))
		k.VelX += ax * dtSec
		k.VelY += aspect.FromCircular(ay) * dtSec

		// Radial damping turns radial velocity into tangential
		velYCirc := aspect.Circular(k.VelY)
		k.VelX, velYCirc = physics.OrbitalDamp(k.VelX, velYCirc, dx, dy, orbit.damping, dtSec)
		if dist := vmath.Magnitude(dx, dy); orbit.carry > 0 && dist > 0 {
			// The wind brings it to its orbit's pace and turns it at that pace, which would
			// swing it wide of an orbit this soft. The damping above took its share of half
			// the tick's turn, which reads as radial speed.
			outX, outY := dx/dist, dy/dist
			wayX, wayY := vmath.Perpendicular(outX*c.spin, outY*c.spin)
			pace := k.VelX*wayX + velYCirc*wayY
			gain := (orbit.speed*(c.edge+orbit.radiusMin)/p.OrbitRadius - pace) * min(orbit.carry*dtSec, 1)
			// No more than the pace it turns: beside the center a tick is longer than the turn,
			// and would add to the speed each time.
			hold := min(pace*pace/dist*dtSec, math.Abs(pace)) * (1 - orbit.damping*dtSec/2)
			k.VelX, velYCirc = k.VelX+gain*wayX-hold*outX, velYCirc+gain*wayY-hold*outY
		}
		k.VelY = aspect.FromCircular(velYCirc)
		drag = orbit.drag
	case p.Orbiting && prof.fall != 0:
		k.VelX = 0
		k.VelY = prof.fall * s.fallSpeed()
	}
	p.Orbiting = anchored
	if drag > 0 {
		physics.ApplyQuadraticDrag(k, drag, dtSec)
	}
}

// touch applies the behavior's contact rule to one entered cell and reports
// whether the particle is consumed
func (s *ParticleSystem) touch(behavior component.ParticleBehavior, state *particleBehaviorState,
	entity core.Entity, k *physics.Kinetic, x, y, gameWidth int) bool {
	if behavior == component.ParticleDust {
		// A drain is the only body dust interacts with
		if target, hit := s.drains[posKey(x, y)]; hit && !s.world.Components.Death.HasEntity(target) {
			impulseX, impulseY := physics.ImpulseFromProfile(k.VelX, k.VelY, &profile.DustToDrain, s.rng)
			acc := s.impulses[target]
			acc.vx += impulseX
			acc.vy += impulseY
			acc.hits++
			s.impulses[target] = acc
			state.statApplied.Add(1)
		}
		return false
	}

	flatIdx := y*gameWidth + x
	if state.processedGridCells[flatIdx] {
		return false
	}
	state.processedGridCells[flatIdx] = true
	var collisionBuf [parameter.MaxEntitiesPerCell]core.Entity
	targets := collisionBuf[:copy(collisionBuf[:], s.world.Positions.EntitiesAt(vmath.Point{X: x, Y: y}, position.ScopeAll))]
	if behavior == component.ParticleDecay {
		return s.processDecayTargets(state, entity, targets)
	}
	return s.processBlossomTargets(state, entity, targets)
}

// fade steps a timed particle's color down one level once its remaining life
// falls below the lower level's lifetime
func (s *ParticleSystem) fade(prof *particleProfile, entity core.Entity) {
	timer, ok := s.world.Components.Timer.GetPtr(entity)
	if !ok || !timer.Running(component.TimerLifetime) {
		return
	}
	sigil, ok := s.world.Components.Sigil.GetPtr(entity)
	if !ok {
		return
	}
	remaining := timer.Slots[component.TimerLifetime].Remaining
	for level := component.GlyphBright; level > component.GlyphDark; level-- {
		if sigil.Color == prof.color[level] && remaining < prof.lifetime[level-1] {
			sigil.Color = prof.color[level-1]
			return
		}
	}
}

// collectDrains refills the tick's drain cell lookup; dust never enumerates the grid
func (s *ParticleSystem) collectDrains() {
	clear(s.drains)
	clear(s.impulses)
	for _, e := range s.world.Components.Drain.Entities() {
		if pos, ok := s.world.Positions.GetPosition(e); ok {
			s.drains[posKey(pos.X, pos.Y)] = e
		}
	}
}

// applyDrainImpulses applies each drain's dust hits at once, scaled by sqrt(hits)
// so a swarm of dust cannot fling a drain
func (s *ParticleSystem) applyDrainImpulses() {
	for entity, acc := range s.impulses {
		kc, ok := s.world.Components.Kinetic.GetPtr(entity)
		if !ok {
			continue
		}
		scale := math.Sqrt(float64(acc.hits))
		kc.VelX += acc.vx / scale
		kc.VelY += acc.vy / scale
	}
}

// annihilateOpposingParticle applies the one collision rule shared by decay
// and blossom: the pair consumes each other immediately and without a death
// effect. Other behavior pairings remain available for future rules.
func (s *ParticleSystem) annihilateOpposingParticle(behavior component.ParticleBehavior, target core.Entity) bool {
	other, ok := s.world.Components.Particle.GetComponent(target)
	if !ok || !((behavior == component.ParticleDecay && other.Behavior == component.ParticleBlossom) ||
		(behavior == component.ParticleBlossom && other.Behavior == component.ParticleDecay)) {
		return false
	}
	s.world.DestroyEntity(target)
	return true
}

func (s *ParticleSystem) processDecayTargets(state *particleBehaviorState, particleEntity core.Entity, targets []core.Entity) bool {
	for _, target := range targets {
		if target == 0 || target == particleEntity || state.hitThisFrame[target] {
			continue
		}
		if s.annihilateOpposingParticle(component.ParticleDecay, target) {
			return true
		}

		if s.world.Components.Nugget.HasEntity(target) {
			s.world.PushLocal(event.EventNuggetDestroyed, &event.NuggetDestroyedPayload{Entity: target})
			event.EmitDeath(s.world.Resources.Event.Queue, component.DeathFlash, target)
		} else {
			// Glyph mechanics are Player-domain; a Shared glyph is a gold member.
			if target.Domain() != core.DomainPlayer {
				continue
			}
			if s.shouldDieByDecay(target) {
				s.deathBuf = append(s.deathBuf, target)
			} else {
				s.applyDecayToCharacter(state, target)
			}
		}

		state.hitThisFrame[target] = true
	}
	return false
}

// processBlossomTargets returns true when the current blossom is consumed.
func (s *ParticleSystem) processBlossomTargets(state *particleBehaviorState, particleEntity core.Entity, targets []core.Entity) bool {
	for _, target := range targets {
		if target == 0 || target == particleEntity {
			continue
		}
		// Glyph mechanics are Player-domain; a Shared glyph is a gold member.
		if target.Domain() != core.DomainPlayer || state.hitThisFrame[target] {
			continue
		}
		if s.annihilateOpposingParticle(component.ParticleBlossom, target) {
			return true
		}

		destroy := s.applyBlossomToCharacter(state, target)
		state.hitThisFrame[target] = true
		if destroy {
			s.deathBuf = append(s.deathBuf, target)
			return true
		}
	}
	return false
}

func (s *ParticleSystem) shouldDieByDecay(entity core.Entity) bool {
	glyph, ok := s.world.Components.Glyph.GetComponent(entity)
	return ok && glyph.Level == component.GlyphDark && glyph.Type == component.GlyphRed
}

func (s *ParticleSystem) applyDecayToCharacter(state *particleBehaviorState, entity core.Entity) {
	glyph, ok := s.world.Components.Glyph.GetPtr(entity)
	if !ok {
		return
	}
	if protection, ok := s.world.Components.Protection.GetComponent(entity); ok {
		if protection.Mask&component.ProtectFromParticle != 0 {
			state.statProtectedRejects.Add(1)
			return
		}
	}

	if glyph.Level > component.GlyphDark {
		glyph.Level--
	} else {
		switch glyph.Type {
		case component.GlyphBlue:
			glyph.Type = component.GlyphGreen
			glyph.Level = component.GlyphBright
		case component.GlyphGreen:
			glyph.Type = component.GlyphRed
			glyph.Level = component.GlyphBright
		default:
			event.EmitDeath(s.world.Resources.Event.Queue, component.DeathFlash, entity)
		}
	}
	state.statApplied.Add(1)
}

func (s *ParticleSystem) applyBlossomToCharacter(state *particleBehaviorState, entity core.Entity) bool {
	glyph, ok := s.world.Components.Glyph.GetPtr(entity)
	if !ok {
		return false
	}
	if protection, ok := s.world.Components.Protection.GetComponent(entity); ok {
		if protection.Mask&component.ProtectFromParticle != 0 {
			state.statProtectedRejects.Add(1)
			return false
		}
	}

	if glyph.Type == component.GlyphRed {
		return true
	}
	if glyph.Level < component.GlyphBright {
		glyph.Level++
		state.statApplied.Add(1)
	}
	return false
}

// Conversion commits before center collection; no queued spawn can miss this blast.
// A repeated request leaves the dust still ripening, which a press takes.
func (s *ParticleSystem) detonateDust(cursor core.Entity, repeat bool) {
	// An unaffordable blast converts nothing, so the gate precedes the conversion;
	// a cursor a boost pacifies fires none
	heat, ok := s.world.Components.Heat.GetPtr(cursor)
	if !ok || heat.Current+heat.Overheat < parameter.SpecialAttackHeatCost ||
		boostEffects(s.world, cursor)&component.BoostPacifies != 0 {
		return
	}
	cursorPos, ok := s.world.Positions.GetPosition(cursor)
	if !ok {
		return
	}
	polarity := component.GlyphBlue
	if energy, ok := s.world.Components.Energy.GetPtr(cursor); ok && energy.Current < 0 {
		polarity = component.GlyphRed
	}
	s.convertGlyphs(cursorPos.X, cursorPos.Y, nil, func(glyph *component.GlyphComponent) bool {
		return glyph.Level == component.GlyphDark &&
			(glyph.Type == component.GlyphGreen || glyph.Type == polarity)
	})

	s.destroyBuf = s.destroyBuf[:0]
	for _, e := range s.world.Components.Particle.Entities() {
		if particle, ok := s.world.Components.Particle.GetPtr(e); ok && particle.Behavior == component.ParticleDust &&
			!(repeat && timerRunning(s.world, e, component.TimerCooldown)) {
			s.destroyBuf = append(s.destroyBuf, e)
		}
	}
	if len(s.destroyBuf) == 0 {
		return
	}

	// One center per occupied cell, collected in dense store order so merge order is stable
	clear(s.centerCells)
	s.centerBuf = s.centerBuf[:0]
	for _, e := range s.destroyBuf {
		pos, ok := s.world.Positions.GetPosition(e)
		if !ok {
			continue
		}
		key := posKey(pos.X, pos.Y)
		if _, seen := s.centerCells[key]; seen {
			continue
		}
		s.centerCells[key] = struct{}{}
		if len(s.centerBuf) == parameter.ExplosionCenterCap {
			s.statCentersDropped.Add(1)
			continue
		}
		s.centerBuf = append(s.centerBuf, event.ExplosionCenterEntry{X: pos.X, Y: pos.Y})
	}
	s.dustBuffers.Observe(bufDustCenters, len(s.centerBuf))

	// This system owns the particle lifecycle, so destruction needs no death-system round trip
	destroyed := len(s.destroyBuf)
	s.world.DestroyEntitiesBatch(s.destroyBuf)
	s.destroyBuf = s.destroyBuf[:0]
	s.statDustDestroyed.Add(int64(destroyed))

	if len(s.centerBuf) == 0 {
		return
	}
	s.blast.reset(s.centerBuf, parameter.ExplosionFieldRadius, s.world.Resources.Config.CellAspect)

	// Glyphs caught in the blast seed the next detonation's dust
	s.convertGlyphs(cursorPos.X, cursorPos.Y, &s.blast, nil)

	s.world.PushLocal(event.EventHeatSpendRequest, &event.HeatSpendRequestPayload{
		Entity: cursor, Amount: parameter.SpecialAttackHeatCost,
	})
	scale := damageScale(s.world, cursor, component.CombatAttackExplosion)
	strikePlayerTargets(s.world, cursor, &s.blast, component.CombatAttackExplosion, false, scale)
	s.world.PushLocal(event.EventExplosionVisualBatchRequest, &event.ExplosionVisualBatchRequestPayload{
		Centers: append([]event.ExplosionCenterEntry(nil), s.centerBuf...),
		Radius:  parameter.ExplosionFieldRadius, Duration: parameter.ExplosionFieldDuration,
		Type: event.ExplosionTypeDust,
	})

	// The crossing carries combat geometry. Presentation stays with this producer.
	p := event.AcquireExplosionBatchRequest()
	p.Entity = cursor
	p.Radius = parameter.ExplosionFieldRadius
	p.Attack = component.CombatAttackExplosion
	p.Scale = scale
	p.Centers = append(p.Centers, s.centerBuf...)
	s.world.PushCrossing(event.EventExplosionBatchRequest, p)
}

// A nil area converts the whole field; a nil filter converts every level and
// flashes the dark glyphs instead, since they carry no dust.
func (s *ParticleSystem) convertGlyphs(cursorX, cursorY int, area *blastArea, match func(*component.GlyphComponent) bool) {
	glyphEntities := s.world.Components.Glyph.Entities()
	if len(glyphEntities) == 0 {
		return
	}

	s.transformBuf = s.transformBuf[:0]
	s.flashBuf = s.flashBuf[:0]
	s.destroyBuf = s.destroyBuf[:0]

	for _, glyphEntity := range glyphEntities {
		// Glyph mechanics are player-domain; a shared glyph is a gold member
		if glyphEntity.Domain() != core.DomainPlayer {
			continue
		}
		if s.world.Components.Member.HasEntity(glyphEntity) || s.world.Components.Death.HasEntity(glyphEntity) {
			continue
		}
		glyphComp, ok := s.world.Components.Glyph.GetPtr(glyphEntity)
		if !ok {
			continue
		}

		if match != nil && !match(glyphComp) {
			continue
		}

		glyphPos, ok := s.world.Positions.GetPosition(glyphEntity)
		if !ok || s.behindWall(glyphEntity) {
			continue
		}
		if area != nil {
			if _, _, inside := area.find(glyphPos.X, glyphPos.Y); !inside {
				continue
			}
		}
		if match == nil && glyphComp.Level == component.GlyphDark {
			s.flashBuf = append(s.flashBuf, glyphEntity)
			continue
		}

		s.destroyBuf = append(s.destroyBuf, glyphEntity)
		s.transformBuf = append(s.transformBuf, event.ParticleSpawnEntry{
			Behavior: component.ParticleDust, X: glyphPos.X, Y: glyphPos.Y,
			Char: glyphComp.Rune, Level: glyphComp.Level, SkipStartCell: true,
		})
	}
	s.dustBuffers.Observe(bufDustTransform, len(s.transformBuf))
	s.dustBuffers.Observe(bufDustFlash, len(s.flashBuf))

	if len(s.flashBuf) > 0 {
		event.EmitDeath(s.world.Resources.Event.Queue, component.DeathFlash, s.flashBuf...)
	}
	if len(s.transformBuf) == 0 {
		return
	}

	s.world.DestroyEntitiesBatch(s.destroyBuf)
	s.destroyBuf = s.destroyBuf[:0]
	for _, entry := range s.transformBuf {
		s.spawnOne(entry, cursorX, cursorY)
	}
	s.statDustCreated.Add(int64(len(s.transformBuf)))
}

type particleLocal struct {
	CursorX         int                        `json:"cursor_x"`
	CursorY         int                        `json:"cursor_y"`
	Stagger         uint8                      `json:"stagger"`
	VortexBehavior  component.ParticleBehavior `json:"vortex_behavior"`
	VortexButton    int                        `json:"vortex_button"`
	VortexRemaining time.Duration              `json:"vortex_remaining"`
}

func (s *ParticleSystem) SaveLocal() ([]byte, error) {
	return json.Marshal(particleLocal{CursorX: s.lastCursorX, CursorY: s.lastCursorY, Stagger: s.staggerTick,
		VortexBehavior: s.vortexBehavior, VortexButton: s.vortexButton, VortexRemaining: s.vortexRemaining})
}

func (s *ParticleSystem) LoadLocal(data []byte) error {
	var l particleLocal
	if err := json.Unmarshal(data, &l); err != nil {
		return fmt.Errorf("particle: %w", err)
	}
	s.lastCursorX, s.lastCursorY, s.staggerTick = l.CursorX, l.CursorY, l.Stagger
	s.vortexBehavior, s.vortexButton, s.vortexRemaining = l.VortexBehavior, l.VortexButton, max(l.VortexRemaining, 0)
	return nil
}
