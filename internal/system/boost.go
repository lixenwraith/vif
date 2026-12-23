package system

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
)

// boostTune is what a tune may set of one kind: what a grant lights it for, and
// the damage multiple it gives which attack families
type boostTune struct {
	Duration time.Duration              `json:"duration"`
	Scale    int                        `json:"scale"`
	Scaled   component.CombatAttackMask `json:"scaled"`
}

// chainReach is a body a chain boost reaches and how far it stands, in columns
type chainReach struct {
	entity core.Entity
	x, y   int
	dist   float64
}

// BoostSystem owns BoostComponent; every cursor carries its own boosts. On the
// cursors this instance simulates it ages each kind, lands what a lit kind's
// bodies, rays and wind cover as their cursor's hits, turns the red glyphs a wind
// reaches to blossom and throws a chain boost's chains; for every cursor it leaves
// what a kind's end leaves on this screen.
type BoostSystem struct {
	world *engine.World

	// tuned is each kind as the scenario or the operator last tuned it
	tuned [component.BoostKindCount]boostTune
	// was is the kinds each roster slot had lit as the last tick ended
	was [parameter.MaxPlayers][component.BoostKindCount]bool

	// blown is when each arm of a wind last threw each body, which it does once as it passes
	blown map[core.Entity][parameter.BoostGaleArms]time.Duration

	rays    []vmath.Ray
	reached []chainReach
	batch   []core.Entity // the glyphs a wind turned or the chains whose time has run
	shards  [][2]int      // an outline's sampled cells, kept between shatters

	statActive    *status.PlayerBool
	statRemaining *status.PlayerInt
	statLit       *status.PlayerInt                       // a bit a lit kind
	statStruck    [component.BoostKindCount]*atomic.Int64 // nil for a kind that lands nothing
	statChains    *atomic.Int64
	statTruncated *atomic.Int64
	rejects       rejectionTelemetry

	toggle
}

// NewBoostSystem creates a new boost system
func NewBoostSystem(world *engine.World) engine.System {
	s := &BoostSystem{world: world, blown: make(map[core.Entity][parameter.BoostGaleArms]time.Duration)}

	reg := world.Resources.Status
	s.statActive = status.NewPlayerBool(reg, parameter.MaxPlayers, "boost.active", "boost.active")
	s.statRemaining = status.NewPlayerInt(reg, parameter.MaxPlayers, "boost.remaining", "boost.remaining")
	s.statLit = status.NewPlayerInt(reg, parameter.MaxPlayers, "boost.lit", "boost.lit")
	for kind, spec := range component.BoostSpecs {
		if spec.Attack != component.CombatAttackNone {
			s.statStruck[kind] = reg.Ints.Get("boost." + spec.Name + "_struck")
		}
	}
	s.statChains = reg.Ints.Get("boost.chains")
	s.statTruncated = reg.Ints.Get("boost.truncated")
	s.rejects = newRejectionTelemetry(reg, "boost")

	return s
}

// Init resets session state for a new game, each kind back on its own tuning
func (s *BoostSystem) Init() {
	s.statActive.Reset()
	s.statRemaining.Reset()
	s.statLit.Reset()
	for kind, spec := range component.BoostSpecs {
		if s.statStruck[kind] != nil {
			s.statStruck[kind].Store(0)
		}
		s.tuned[kind] = boostTune{Duration: spec.Duration, Scale: spec.Scale, Scaled: spec.Scaled}
	}
	s.statChains.Store(0)
	s.statTruncated.Store(0)
	s.rejects.Reset()
	s.was = [parameter.MaxPlayers][component.BoostKindCount]bool{}
	clear(s.blown)
	s.enabled = true
}

// Name returns system's name
func (s *BoostSystem) Name() string { return "boost" }

// Priority returns the system's priority
func (s *BoostSystem) Priority() int { return parameter.PriorityBoost }

// EventTypes returns the event types BoostSystem handles
func (s *BoostSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventBoostActivate,
		event.EventBoostDeactivate,
		event.EventBoostExtend,
		event.EventBoostReward,
		event.EventBoostTuneRequest,
		event.EventSpeciesKilled,
		event.EventSpeciesKillConfirmed,
		event.EventCursorSpawned,
		event.EventCursorDespawned,
		event.EventMetaSystemCommandRequest,
	}
}

// HandleEvent processes boost commands, each naming the cursor it acts on
func (s *BoostSystem) HandleEvent(ev event.GameEvent) {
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
	case event.EventCursorSpawned:
		// A cursor is placed in its guard: its owner lights it, as it lights every boost
		if p, ok := ev.Payload.(*event.CursorSpawnedPayload); ok {
			if cursor := s.world.ResolveOwnedCursor(p.Entity); cursor != 0 {
				s.light(cursor, component.BoostGuard, 0)
			}
		}

	case event.EventCursorDespawned:
		if p, ok := ev.Payload.(*event.CursorDespawnedPayload); ok && int(p.Slot) < parameter.MaxPlayers {
			s.clearSlot(p.Slot)
		}

	case event.EventBoostTuneRequest:
		if p, ok := ev.Payload.(*event.BoostTunePayload); ok && p.Kind < component.BoostKindCount {
			s.tune(p)
		}

	case event.EventBoostActivate:
		if p, ok := ev.Payload.(*event.BoostActivatePayload); ok && p.Kind < component.BoostKindCount {
			if cursor := s.owned(p.Entity); cursor != 0 {
				s.light(cursor, p.Kind, p.Duration)
			}
		}

	case event.EventBoostDeactivate:
		if p, ok := ev.Payload.(*event.BoostDeactivatePayload); ok && p.Kind < component.BoostKindCount {
			if cursor := s.owned(p.Entity); cursor != 0 {
				s.quench(cursor, p.Kind)
			}
		}

	case event.EventBoostExtend:
		if p, ok := ev.Payload.(*event.BoostExtendPayload); ok && p.Kind < component.BoostKindCount {
			if cursor := s.owned(p.Entity); cursor != 0 {
				s.extend(cursor, p.Kind, p.Duration)
			}
		}

	case event.EventBoostReward:
		if p, ok := ev.Payload.(*event.BoostRewardPayload); ok {
			if cursor := s.owned(p.Entity); cursor != 0 {
				s.reward(cursor)
			}
		}

	case event.EventSpeciesKilled, event.EventSpeciesKillConfirmed:
		// The grant is owner-authored and survives an install, so a predicted death
		// would extend the surge once per re-derivation. It waits for the ledger's
		// confirmed form, as the drop does.
		if ev.Phase == event.PhasePredicted {
			return
		}
		if payload, ok := ev.Payload.(*event.SpeciesKilledPayload); ok {
			// The tower's death rides the shared species event for the FSM's sake;
			// it is the players' own loss, not a failed reward request.
			if payload.Species == component.SpeciesTower {
				return
			}
			cursor := s.owned(payload.KillerEntity)
			if cursor == 0 {
				return
			}
			// Under a stepped shield every touch counts: its cursor's kills earn none
			if shield, ok := s.world.Components.Shield.GetComponent(cursor); !ok || shield.Step == 0 {
				s.reward(cursor)
			}
		}
	}
}

// owned is the cursor an event names when this instance simulates it, counted
// as a reject otherwise
func (s *BoostSystem) owned(e core.Entity) core.Entity {
	cursor := s.world.ResolveOwnedCursor(e)
	if cursor == 0 {
		s.rejects.cursor.Add(1)
	}
	return cursor
}

// tune sets what a kind's next grants light, a zero field keeping what it holds
func (s *BoostSystem) tune(p *event.BoostTunePayload) {
	t := &s.tuned[p.Kind]
	if p.DurationMs > 0 && p.DurationMs <= int64(math.MaxInt64/time.Millisecond) {
		t.Duration = time.Duration(p.DurationMs) * time.Millisecond
	}
	if p.Scale > 0 {
		t.Scale = min(p.Scale, parameter.BoostScaleMax)
	}
	if p.Attacks != 0 {
		t.Scaled = p.Attacks
	}
}

// reward is a surge earned: it lights for BoostBaseDuration, or burns
// BoostExtensionDuration longer. The contract is applied at handling time, so no
// producer decides between them from a read that a later dispatch invalidates.
func (s *BoostSystem) reward(cursor core.Entity) {
	if b, ok := s.world.Components.Boost.GetPtr(cursor); ok && b.Lit(component.BoostSurge) {
		// No look of a surge comes in by its run: its total is the most it has stood at,
		// which a bot reads its share against
		b.Remaining[component.BoostSurge] += parameter.BoostExtensionDuration
		b.Total[component.BoostSurge] = max(b.Total[component.BoostSurge], b.Remaining[component.BoostSurge])
		s.publish(cursor, b)
		return
	}
	s.light(cursor, component.BoostSurge, 0)
}

// light starts a kind over on one cursor for d, its tuned duration when d is zero,
// with what it scales as it is tuned now; a chain kind throws its chains
func (s *BoostSystem) light(cursor core.Entity, kind component.BoostKind, d time.Duration) {
	b, ok := s.world.Components.Boost.GetPtr(cursor)
	if !ok {
		return // CursorSystem attaches BoostComponent, so a miss is not a cursor
	}
	if d <= 0 {
		d = s.tuned[kind].Duration
	}
	// A grant shortening a live surge is a producer bug, not a reward
	if kind == component.BoostSurge && b.Remaining[kind] > d {
		s.statTruncated.Add(1)
	}
	b.Remaining[kind], b.Total[kind] = d, d
	if t := &s.tuned[kind]; t.Scale > 1 {
		b.Scale, b.Scaled = uint8(t.Scale), t.Scaled
	}
	if spec := &component.BoostSpecs[kind]; spec.Bodies == 0 && spec.Attack != component.CombatAttackNone {
		s.throw(cursor, kind, spec)
	}
	s.publish(cursor, b)
}

// quench puts one kind out on one cursor
func (s *BoostSystem) quench(cursor core.Entity, kind component.BoostKind) {
	b, ok := s.world.Components.Boost.GetPtr(cursor)
	if !ok {
		return
	}
	s.end(b, kind)
	s.publish(cursor, b)
}

// end leaves a kind out, and what it scaled at one
func (s *BoostSystem) end(b *component.BoostComponent, kind component.BoostKind) {
	b.Remaining[kind] = 0
	if component.BoostSpecs[kind].Scale > 1 {
		b.Scale, b.Scaled = 0, 0
	}
}

// extend adds duration to a lit kind and to what it was lit for, so how long it has
// burned, which its look comes in by, stands
func (s *BoostSystem) extend(cursor core.Entity, kind component.BoostKind, duration time.Duration) {
	b, ok := s.world.Components.Boost.GetPtr(cursor)
	if !ok || !b.Lit(kind) || duration <= 0 {
		return
	}
	b.Remaining[kind] += duration
	b.Total[kind] += duration
	s.publish(cursor, b)
}

// Update ages each cursor's boosts and lands their hits, then leaves what the
// kinds that ended leave and ends the chains whose time has run
func (s *BoostSystem) Update() {
	if !s.enabled {
		return
	}

	dt := s.world.Resources.Time.DeltaTime
	blowing := false
	s.world.Components.Cursor.Each(func(e core.Entity, _ *component.CursorComponent) bool {
		// D-2: a remote cursor's boosts run on its owner, not here
		if !s.world.SimulatesLocally(e) {
			return true
		}
		b, ok := s.world.Components.Boost.GetPtr(e)
		if !ok {
			return true
		}
		for kind := range component.BoostKindCount {
			if !b.Lit(kind) {
				continue
			}
			if b.Remaining[kind] -= dt; b.Remaining[kind] <= 0 {
				s.end(b, kind)
				continue
			}
			switch spec := &component.BoostSpecs[kind]; {
			case spec.Attack == component.CombatAttackNone:
			case spec.Wind > 0:
				blowing = true
				s.blow(e, kind, spec, b.Run(kind), dt)
			case spec.Bodies > 0:
				s.turn(e, kind, spec, dt)
			case spec.Every > 0:
				// Read off its burn, so a copy of the boost throws when its source would
				if run := b.Run(kind); run/spec.Every > (run-dt)/spec.Every {
					s.throw(e, kind, spec)
				}
			}
		}
		return true
	})
	if !blowing {
		clear(s.blown)
	}

	s.haulChains()
	s.publishSlots()
}

// turn lands a kind's bodies on what they cover this tick: every combat target
// with a cell in the arcs the bodies swept about their circle, or under its rays
func (s *BoostSystem) turn(cursor core.Entity, kind component.BoostKind, spec *component.BoostSpec, dt time.Duration) {
	at, ok := s.world.CursorCell(cursor)
	if !ok {
		return
	}
	radius := s.shieldRadius(cursor)
	aspect := s.world.Resources.Config.CellAspect
	elapsed := s.world.Resources.Time.GameElapsed()
	spacing := vmath.TwoPi / float64(spec.Bodies)

	var covers func(x, y int) bool
	if spec.Orbit > 0 {
		orbit, width := spec.Orbit*radius, spec.Width*radius
		from, turned := spec.Turn(elapsed-dt), float64(dt)/float64(spec.Period)*vmath.TwoPi
		covers = func(x, y int) bool {
			dx, dy := float64(x-at.X), aspect.Circular(float64(y-at.Y))
			off := math.Hypot(dx, dy) - orbit
			if math.Abs(off) > width {
				return false
			}
			// A body's arc at this distance, as far back as its bend and its turn carry it
			half := spec.Half(off, radius)
			return math.Mod(vmath.NormalizeAngle(math.Atan2(dy, dx)+spec.Lag(off, radius)-from+half), spacing) <= turned+2*half
		}
	} else {
		// Where each ray stood through the tick, so one sweeping fast skips nothing
		s.rays = s.rays[:0]
		for step := range parameter.BoostSweepSteps {
			back := dt * time.Duration(step) / parameter.BoostSweepSteps
			for i := range spec.Bodies {
				ray := spec.Ray(at.X, at.Y, spec.Turn(elapsed-back)+float64(i)*spacing, radius, aspect)
				ray.Length = traceRay(s.world, ray)
				s.rays = append(s.rays, ray)
			}
		}
		covers = func(x, y int) bool {
			for i := range s.rays {
				if s.rays[i].Contains(x, y) {
					return true
				}
			}
			return false
		}
	}

	for _, g := range FindTargetsIn(s.world, covers, position.ScopeAll, cursor) {
		s.strike(cursor, at, g, spec.Attack)
		s.statStruck[kind].Add(1)
	}
}

// shieldRadius is the shield a cursor's boosts are drawn and land about, in columns
func (s *BoostSystem) shieldRadius(cursor core.Entity) float64 {
	if shield, ok := s.world.Components.Shield.GetComponent(cursor); ok && shield.Radius > 0 {
		return shield.Radius
	}
	return parameter.PlayerShieldRadius
}

// strike lands an area family on one target group: a player target's locally, a
// Shared one's as one crossing naming its members and the owner (D-3)
func (s *BoostSystem) strike(cursor core.Entity, at component.PositionComponent, g TargetGroup, attack component.CombatAttackType) {
	hit := &event.CombatAttackAreaRequestPayload{
		AttackType:   attack,
		OwnerEntity:  cursor,
		OriginEntity: cursor,
		TargetEntity: g.Target,
		HitEntities:  g.Members,
		HasOrigin:    true,
		OriginX:      at.X,
		OriginY:      at.Y,
	}
	if g.Target.Domain() == core.DomainShared {
		s.world.PushCrossing(event.EventCombatAttackAreaCrossingRequest, hit)
	} else {
		s.world.PushLocal(event.EventCombatAttackAreaRequest, hit)
	}
}

// galeWind is a gale's wind about its cursor's cell in one tick
type galeWind struct {
	spec          *component.BoostSpec
	at            component.PositionComponent
	aspect        vmath.Aspect
	radius, reach float64 // its cursor's shield and how far it blows, in columns
	elapsed, dt   time.Duration
}

// passed is how far a cell stands from the cursor in columns, and the arm whose edge
// passed it this tick, below zero for none. An edge is a column deep, which a body
// walking over it between two ticks cannot slip.
func (w *galeWind) passed(x, y int) (dist float64, arm int) {
	dx, dy := float64(x-w.at.X), w.aspect.Circular(float64(y-w.at.Y))
	dist = math.Hypot(dx, dy)
	arms := w.spec.Passed(w.elapsed, math.Atan2(dy, dx), dist, w.radius)
	last := math.Floor(arms)
	deep := vmath.TwoPi*float64(w.dt)/float64(w.spec.Period) + math.Hypot(w.spec.Curl, 1)/max(dist, w.radius)
	if arms-last >= float64(w.spec.Bodies)*deep/vmath.TwoPi {
		return dist, -1
	}
	return dist, (int(last)%w.spec.Bodies + w.spec.Bodies) % w.spec.Bodies
}

// blow is a tick of a wind run into its burn: each body in reach an arm's edge passed
// is thrown, once an arm, and each red glyph the wind reached turns to blossom
func (s *BoostSystem) blow(cursor core.Entity, kind component.BoostKind, spec *component.BoostSpec, run, dt time.Duration) {
	at, ok := s.world.CursorCell(cursor)
	if !ok {
		return
	}
	cfg := s.world.Resources.Config
	w := &galeWind{spec: spec, at: at, aspect: cfg.CellAspect, radius: s.shieldRadius(cursor),
		reach: component.WindReach(cfg.MapWidth, cfg.MapHeight), elapsed: s.world.Resources.Time.GameElapsed(), dt: dt}
	for _, g := range FindTargetsIn(s.world, func(x, y int) bool {
		dist, arm := w.passed(x, y)
		return dist <= w.reach && arm >= 0
	}, position.ScopeAll, cursor) {
		if s.gust(cursor, w, g) {
			s.statStruck[kind].Add(1)
		}
	}
	s.bloom(w, run)
}

// gust throws one target group along the wind and out from the cursor, at the wind's
// speed there, reporting whether it did: a body no gale moves is left alone, one still
// flying from a throw to fly, as combat's window would, and one this arm has thrown on
// its way over, though it lies under another as well
func (s *BoostSystem) gust(cursor core.Entity, w *galeWind, g TargetGroup) bool {
	c, ok := s.world.Components.Combat.GetPtr(g.Target)
	if !ok || c.RemainingKineticImmunity > 0 {
		return false
	}
	if p := profile.Defending(w.spec.Attack, c.CombatEntityType); p == nil || p.Collision == nil {
		return false
	}
	hit := g.Target
	if len(g.Members) > 0 {
		hit = g.Members[0]
	}
	pos, ok := s.world.Positions.GetPosition(hit)
	if !ok {
		return false
	}
	dist, arm := w.passed(pos.X, pos.Y)
	thrown := s.blown[g.Target]
	if at := thrown[arm]; at != 0 && w.elapsed-at < w.spec.Period/2 {
		return false
	}
	thrown[arm] = w.elapsed
	s.blown[g.Target] = thrown

	outX, outY := vmath.Normalize2D(float64(pos.X-w.at.X), w.aspect.Circular(float64(pos.Y-w.at.Y)))
	if outX == 0 && outY == 0 {
		outX = 1
	}
	along, speed := parameter.BoostGaleTangent, w.spec.Blows(dist, w.radius, w.reach)
	dirX, dirY := vmath.Normalize2D(outX*(1-along)-outY*along, outY*(1-along)+outX*along)
	// Resolved by the target: a throw of a Shared body crosses, a drain's does not (D-3, D-10)
	s.world.PushEventDomain(event.EventCombatAttackDirectRequest, &event.CombatAttackDirectRequestPayload{
		AttackType:   w.spec.Attack,
		OwnerEntity:  cursor,
		OriginEntity: cursor,
		TargetEntity: g.Target,
		HitEntity:    hit,
		HasOrigin:    true,
		OriginX:      pos.X,
		OriginY:      pos.Y,
		HasVelocity:  true,
		OriginVelX:   dirX * speed,
		OriginVelY:   w.aspect.FromCircular(dirY * speed),
	}, g.Target.Domain())
	return true
}

// bloom turns to blossom each loose red glyph a wind reached this tick: with its front,
// which runs from the cursor to the map's farthest corner in parameter.BoostGaleFront
// as it lights, and after that as an arm passes one, wherever on the map
func (s *BoostSystem) bloom(w *galeWind, run time.Duration) {
	cfg := s.world.Resources.Config
	corner := math.Hypot(float64(max(w.at.X, cfg.MapWidth-w.at.X)), w.aspect.Circular(float64(max(w.at.Y, cfg.MapHeight-w.at.Y))))
	front := corner * float64(run) / float64(parameter.BoostGaleFront)
	behind := corner * float64(run-w.dt) / float64(parameter.BoostGaleFront)
	s.batch = s.batch[:0]
	for _, e := range s.world.Components.Glyph.Entities() {
		glyph, ok := s.world.Components.Glyph.GetPtr(e)
		// Glyph mechanics are player-domain; a shared glyph is a gold member
		if !ok || glyph.Type != component.GlyphRed || e.Domain() != core.DomainPlayer ||
			s.world.Components.Member.HasEntity(e) || s.world.Components.Death.HasEntity(e) {
			continue
		}
		if protection, ok := s.world.Components.Protection.GetComponent(e); ok && protection.Mask&component.ProtectFromParticle != 0 {
			continue
		}
		pos, ok := s.world.Positions.GetPosition(e)
		if !ok || s.world.Positions.Blocks(pos, component.WallBlockSpawn) {
			continue
		}
		if dist, arm := w.passed(pos.X, pos.Y); dist <= front && (dist >= behind || arm >= 0) {
			s.batch = append(s.batch, e)
		}
	}
	event.EmitParticleDeath(s.world.Resources.Event.Queue, component.ParticleBlossom, s.batch...)
}

// throw sends a chain at every body the kind's family hauls within reach of the
// cursor, the nearest first: a chain entity to draw each, which hauls once it is out
func (s *BoostSystem) throw(cursor core.Entity, kind component.BoostKind, spec *component.BoostSpec) {
	at, ok := s.world.CursorCell(cursor)
	if !ok {
		return
	}
	aspect := s.world.Resources.Config.CellAspect
	s.reached = s.reached[:0]
	reach := func(e core.Entity, ablative bool) {
		c, ok := s.world.Components.Combat.GetPtr(e)
		// An ablative body's hit points are its members', none its header's
		if !ok || c.HitPoints <= 0 && !ablative || profile.Defending(spec.Attack, c.CombatEntityType) == nil ||
			!s.world.Components.Kinetic.HasEntity(e) || isPlayerSide(s.world, e, cursor) || unmovable(s.world, e) {
			return
		}
		x, y, ok := targetCell(s.world, e)
		if !ok {
			return
		}
		if d := math.Hypot(float64(x-at.X), aspect.Circular(float64(y-at.Y))); d <= parameter.BoostChainReach {
			s.reached = append(s.reached, chainReach{entity: e, x: x, y: y, dist: d})
		}
	}
	for _, e := range s.world.Components.Drain.Entities() {
		reach(e, false)
	}
	s.world.Components.Header.Each(func(e core.Entity, h *component.HeaderComponent) bool {
		if h.Type != component.CompositeTypeContainer {
			reach(e, h.Type == component.CompositeTypeAblative)
		}
		return true
	})
	// Store order differs between instances after a correction; the nearest are the same
	slices.SortFunc(s.reached, func(a, b chainReach) int {
		return cmp.Or(cmp.Compare(a.dist, b.dist), cmp.Compare(a.entity, b.entity))
	})
	for _, r := range s.reached[:min(len(s.reached), parameter.BoostChainsMax)] {
		e := s.world.CreateEntity(core.DomainPlayer)
		s.world.Components.Chain.SetComponent(e, component.ChainComponent{
			Owner: cursor, Target: r.entity, Attack: spec.Attack, ToX: r.x, ToY: r.y,
		})
		armTimer(s.world, e, component.TimerDeadline, parameter.BoostChainLife)
		s.statChains.Add(1)
		s.statStruck[kind].Add(1)
	}
}

// haulChains has each chain that is out haul its body, as its cursor's hit, and
// ends each whose time has run in the dust it leaves
func (s *BoostSystem) haulChains() {
	chains := s.world.Components.Chain
	if chains.CountEntities() == 0 {
		return
	}
	s.batch = s.batch[:0]
	for _, e := range chains.Entities() {
		chain, ok := chains.GetPtr(e)
		if !ok {
			continue
		}
		timer, timed := s.world.Components.Timer.GetPtr(e)
		if !timed || !timer.Running(component.TimerDeadline) {
			s.batch = append(s.batch, e)
			continue
		}
		if pos, ok := s.world.Positions.GetPosition(chain.Target); ok {
			chain.ToX, chain.ToY = pos.X, pos.Y
		}
		out := timer.Slots[component.TimerDeadline].Duration - timer.Slots[component.TimerDeadline].Remaining
		if chain.Hauled || out < parameter.BoostChainThrow {
			continue
		}
		chain.Hauled = true
		cursor := s.world.ResolveOwnedCursor(chain.Owner)
		if at, ok := s.world.CursorCell(cursor); ok && s.world.Components.Combat.HasEntity(chain.Target) {
			// It bites the member nearest its cursor, which an ablative body takes damage on
			hit := chain.Target
			if member, _, _, ok := ResolveClosestMember(s.world, chain.Target, float64(at.X), float64(at.Y)); ok {
				hit = member
			}
			s.world.PushEventDomain(event.EventCombatAttackDirectRequest, &event.CombatAttackDirectRequestPayload{
				AttackType:   chain.Attack,
				OwnerEntity:  cursor,
				OriginEntity: cursor,
				TargetEntity: chain.Target,
				HitEntity:    hit,
				HasOrigin:    true,
				OriginX:      at.X,
				OriginY:      at.Y,
				Scale:        damageScale(s.world, cursor, chain.Attack),
			}, chain.Target.Domain())
		}
	}
	if len(s.batch) == 0 {
		return
	}
	// Store order may differ after a copy; the dust draws from the player stream in entity order
	slices.Sort(s.batch)
	motes := event.ParticleBatchPool.Acquire()
	for _, e := range s.batch {
		if chain, ok := chains.GetPtr(e); ok {
			motes.Entries = s.dust(motes.Entries, chain)
		}
	}
	s.world.DestroyEntitiesBatch(s.batch)
	if len(motes.Entries) == 0 {
		event.ParticleBatchPool.Release(motes)
		return
	}
	s.world.PushLocal(event.EventParticleSpawnBatch, motes)
}

// dust adds the motes a chain leaves along its length, a link's glyph every
// BoostChainDustStep cells from the cursor out, in dust's darkest shade
func (s *BoostSystem) dust(motes []event.ParticleSpawnEntry, chain *component.ChainComponent) []event.ParticleSpawnEntry {
	from, ok := s.world.CursorCell(chain.Owner)
	if !ok {
		return motes
	}
	cfg := s.world.Resources.Config
	fromX, fromY := vmath.Point{X: from.X, Y: from.Y}.Center()
	toX, toY := vmath.Point{X: chain.ToX, Y: chain.ToY}.Center()
	line := vmath.NewGridTraverser(fromX, fromY, toX, toY)
	for i := 0; line.Next(); i++ {
		x, y := line.Pos()
		if i == 0 || i%parameter.BoostChainDustStep != 0 || x < 0 || y < 0 || x >= cfg.MapWidth || y >= cfg.MapHeight ||
			s.world.Positions.IsBlocked(vmath.Point{X: x, Y: y}, component.WallBlockParticle) {
			continue
		}
		motes = append(motes, event.ParticleSpawnEntry{
			Behavior: component.ParticleDust, X: x, Y: y, Char: visual.BoostChainLinks[i/parameter.BoostChainDustStep%len(visual.BoostChainLinks)],
			Level: component.GlyphDark, Mote: true,
		})
	}
	return motes
}

// shatter bursts shards out from the outline a kind stood on round a cursor, in
// the kind's color, on this screen alone
func (s *BoostSystem) shatter(cursor core.Entity, kind component.BoostKind) {
	look := &visual.BoostLooks[kind]
	center, ok := s.world.CursorCell(cursor)
	if !ok || look.Outline <= 0 {
		return
	}
	radius := s.shieldRadius(cursor)
	cfg := s.world.Resources.Config
	glyphs, c := visual.DensityChars[:], look.Shard
	if cfg.ColorMode == terminal.ColorMode256 {
		glyphs, c = visual.Density256Chars[:], visual.Palette256RGB(look.Shard256)
	}
	rx := radius + look.Outline
	shards := shellShards(&s.shards, center, rx, cfg.CellAspect.FromCircular(rx), cfg.CellAspect, glyphs, c)
	s.world.PushLocal(event.EventSpiritScatterRequest, shards)
}

// publishSlots mirrors every rostered cursor's boosts, a peer's included (see
// eachRosterSlot), and bursts the shards of each kind a slot's cursor just lost
func (s *BoostSystem) publishSlots() {
	eachRosterSlot(s.world, func(slot uint8, cursor core.Entity) {
		b, ok := s.world.Components.Boost.GetPtr(cursor)
		if !ok {
			s.clearSlot(slot)
			return
		}
		s.publish(cursor, b)
		for kind := range component.BoostKindCount {
			lit := b.Lit(kind)
			if s.was[slot][kind] && !lit && component.BoostSpecs[kind].Effects&component.BoostShatters != 0 {
				s.shatter(cursor, kind)
			}
			s.was[slot][kind] = lit
		}
	})
}

// clearSlot zeroes a retired slot's cells, and what it had lit with them
func (s *BoostSystem) clearSlot(slot uint8) {
	s.statActive.Store(slot, false)
	s.statRemaining.Store(slot, 0)
	s.statLit.Store(slot, 0)
	s.was[slot] = [component.BoostKindCount]bool{}
}

// publish mirrors one cursor's boosts into its roster slot, the surge under the
// keys the boost had before it had kinds
func (s *BoostSystem) publish(cursor core.Entity, b *component.BoostComponent) {
	slot, ok := s.world.CursorSlot(cursor)
	if !ok {
		return
	}
	s.statActive.Store(slot, b.Lit(component.BoostSurge))
	s.statRemaining.Store(slot, int64(b.Remaining[component.BoostSurge]))
	lit := int64(0)
	for kind := range b.Remaining {
		if b.Remaining[kind] > 0 {
			lit |= 1 << kind
		}
	}
	s.statLit.Store(slot, lit)
}

// boostLocal is the system whole: the tuning a copy's grants go on lighting by, what
// each slot had lit, so a copy bursts the shards its source still owed alone, and when
// each arm last threw each body, so none is thrown again
type boostLocal struct {
	Tuned [component.BoostKindCount]boostTune                    `json:"tuned"`
	Was   [parameter.MaxPlayers][component.BoostKindCount]bool   `json:"was"`
	Blown map[core.Entity][parameter.BoostGaleArms]time.Duration `json:"blown"`
}

func (s *BoostSystem) SaveLocal() ([]byte, error) {
	return json.Marshal(boostLocal{Tuned: s.tuned, Was: s.was, Blown: s.blown})
}

func (s *BoostSystem) LoadLocal(data []byte) error {
	var l boostLocal
	if err := json.Unmarshal(data, &l); err != nil {
		return fmt.Errorf("boost: %w", err)
	}
	s.tuned, s.was = l.Tuned, l.Was
	clear(s.blown)
	maps.Copy(s.blown, l.Blown)
	return nil
}
