package system

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/behavior"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
	"github.com/lixenwraith/vif/internal/fsm/std"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vmath"
	"github.com/lixenwraith/vmath/physics"
)

// BehaviorSystem runs the data species: each program of the scenario's steps its
// instances through its compiled machine, over the scaffold every composite species
// shares of spawn, contacts and lifecycle
type BehaviorSystem struct {
	world *engine.World
	set   *BehaviorSet
	ctx   behaviorCtx // the instance being stepped, refilled per entity

	// chanceRoot seeds the Chance guard from the tick, entity and site, so no
	// stream is drawn and a predicted death shifts no later draw (D-8)
	chanceRoot uint64

	// Telemetry
	statActive          *atomic.Bool
	statCount           *atomic.Int64
	statProtected       *atomic.Int64
	statProtectedPlayer *atomic.Int64
	statUnknown         *atomic.Int64
	programs            []behaviorTelemetry // by program index
	motion              bounceTelemetry
	sweep               cellSweep
	hearing             []core.Entity // the instances a signal request may raise its signal on
	arming              uint64        // a bit by program: one flagging a state Armed fires its mount in those alone

	toggle
}

// behaviorTelemetry is one program's rows, keyed behavior.<program>
type behaviorTelemetry struct {
	count     *atomic.Int64
	left      *atomic.Int64   // instances its own Leave ended, no kill
	stalls    *atomic.Int64   // transitions that retried or held, none of their candidates committing
	states    []*atomic.Int64 // by state, instances standing in it: behavior.<program>.state.<State>
	standing  []int64         // this tick's count toward states
	lifecycle lifecycleTelemetry
}

// BehaviorSet is a scenario's compiled programs, loot and maps, named without the
// context its verbs read
type BehaviorSet = behavior.Set[*behaviorCtx]

// CompileBehaviors compiles a scenario's loot and maps, its entry's [loot], [drops]
// and [maps], then its programs, keyed by name, against the game vocabulary
func CompileBehaviors(byName map[string]map[string]any, loot map[string]any) (*BehaviorSet, error) {
	return behavior.Compile(BehaviorVocabulary(), byName, loot)
}

// NewBehaviorSystem runs set's programs; Resources.Behaviors holds their prototypes
func NewBehaviorSystem(world *engine.World, set *BehaviorSet) engine.System {
	s := &BehaviorSystem{world: world, set: set}

	reg := world.Resources.Status
	s.statActive = reg.Bools.Get("behavior.active")
	s.statCount = reg.Ints.Get("behavior.count")
	s.statProtected = reg.Ints.Get("behavior.protected_rejects")
	s.statProtectedPlayer = reg.Ints.Get("behavior.protected_player_rejects")
	s.statUnknown = reg.Ints.Get("behavior.unknown_program_rejects")
	s.motion = newBounceTelemetry(reg, "behavior")
	for i, name := range set.Names() {
		t := behaviorTelemetry{
			count:     reg.Ints.Get("behavior." + name + ".count"),
			left:      reg.Ints.Get("behavior." + name + ".left"),
			stalls:    reg.Ints.Get("behavior." + name + ".transition_stalls"),
			lifecycle: newLifecycleTelemetry(reg, "behavior."+name),
		}
		graph := set.Graph(i)
		for _, state := range graph.States() {
			t.states = append(t.states, reg.Ints.Get("behavior."+name+".state."+graph.Name(state)))
			if graph.Flags(state)&behaviorArmed != 0 {
				s.arming |= 1 << i
			}
		}
		t.standing = make([]int64, len(t.states))
		s.programs = append(s.programs, t)
		nameStates(world, component.SpeciesDataFirst+component.SpeciesType(i), graph)
	}
	return s
}

func (s *BehaviorSystem) Init() {
	s.chanceRoot = vmath.DeriveSeed(s.world.Resources.Rand.DomainRoot(core.DomainShared), s.Name())
	s.statActive.Store(false)
	s.statCount.Store(0)
	s.statProtected.Store(0)
	s.statProtectedPlayer.Store(0)
	s.statUnknown.Store(0)
	for i := range s.programs {
		s.programs[i].count.Store(0)
		s.programs[i].left.Store(0)
		s.programs[i].stalls.Store(0)
		for _, state := range s.programs[i].states {
			state.Store(0)
		}
		s.programs[i].lifecycle.Reset()
	}
	s.motion.Reset()
	s.enabled = true
}

func (s *BehaviorSystem) Name() string { return "behavior" }

func (s *BehaviorSystem) Priority() int { return parameter.PriorityBehavior }

func (s *BehaviorSystem) EventTypes() []event.EventType {
	return []event.EventType{
		event.EventBehaviorSpawnRequest,
		event.EventBehaviorCancelRequest,
		event.EventBehaviorSignalRequest,
		event.EventMapLayRequest,
		event.EventSpeciesLandRequest,
		event.EventCompositeIntegrityBreach,
		event.EventSpeciesKilled,
		event.EventMetaSystemCommandRequest,
	}
}

func (s *BehaviorSystem) HandleEvent(ev event.GameEvent) {
	switch ev.Type {
	case event.EventMetaSystemCommandRequest:
		if payload, ok := ev.Payload.(*event.MetaSystemCommandPayload); ok && payload.SystemName == s.Name() {
			s.enabled = payload.Enabled
		}
		return
	case event.EventSpeciesKilled:
		if payload, ok := ev.Payload.(*event.SpeciesKilledPayload); ok {
			if i, ok := s.programOf(payload.Species); ok {
				s.programs[i].lifecycle.RecordKill(s.world, payload.KillerEntity)
			}
		}
		return
	}

	switch payload := ev.Payload.(type) {
	case *event.BehaviorSpawnRequestPayload:
		i, ok := s.set.Lookup(payload.Program)
		if !ok {
			s.statUnknown.Add(1)
			return
		}
		x, y := payload.Cell(s.world.Positions.Width, s.world.Positions.Height)
		s.request(i, x, y)

	case *event.MapLayRequestPayload:
		// Each instance its legend names stands as its own request would stand it, in
		// the map's row order, which numbers them alike on every instance
		layouts := s.set.Maps()
		if payload.Map == 0 || int(payload.Map) > len(layouts) {
			s.statUnknown.Add(1)
			return
		}
		for _, sp := range layouts[payload.Map-1].Spawns {
			s.request(int(sp.Program), payload.X+sp.X, payload.Y+sp.Y)
		}

	case *event.SpeciesLandRequestPayload:
		// An entrance's end or a fusion's, which every instance applies alike
		if i, ok := s.programOf(payload.Species); ok {
			if !s.enabled {
				s.programs[i].lifecycle.spawnFailures.Add(1)
				return
			}
			s.spawn(i, payload.X, payload.Y, payload.Gateway, payload.Wave)
		}

	case *event.BehaviorCancelRequestPayload:
		if s.enabled {
			s.cancel(payload.Program)
		}

	case *event.BehaviorSignalRequestPayload:
		if s.enabled {
			s.signal(payload)
		}

	case *event.CompositeIntegrityBreachPayload:
		// OOB or another mechanic destroyed members
		if s.enabled && payload.Behavior == component.BehaviorData {
			if b, ok := s.world.Components.Behavior.GetComponent(payload.HeaderEntity); ok && int(b.Program) < len(s.programs) {
				s.programs[b.Program].lifecycle.despawned.Add(1)
			}
			s.terminate(payload.HeaderEntity, component.DeathSilent)
		}
	}
}

func (s *BehaviorSystem) Update() {
	if !s.enabled {
		return
	}

	dt := s.world.Resources.Time.DeltaTime
	var counts [parameter.BehaviorProgramsMax]int64
	total := int64(0)
	for i := range s.programs {
		clear(s.programs[i].standing)
	}

	// An entrance in flight is an instance arriving, so a cap the count is read
	// against holds it as it holds one flying
	for _, e := range s.world.Components.Materialize.Entities() {
		if i, ok := s.entering(e); ok {
			counts[i]++
			total++
		}
	}

	for _, header := range s.world.Components.Behavior.Entities() {
		b, ok := s.world.Components.Behavior.GetPtr(header)
		if !ok || !s.fill(header, b, dt) {
			continue
		}
		c := &s.ctx

		// Hit points ahead of everything, as every species orders it: a stunned
		// instance still dies
		if c.combat.HitPoints <= 0 {
			killX, killY := -1, -1
			if pos, ok := s.world.Positions.GetPosition(header); ok {
				killX, killY = pos.X, pos.Y
			}
			s.world.PushEvent(event.EventSpeciesKilled, &event.SpeciesKilledPayload{
				Entity:       header,
				KillerEntity: c.combat.LastDamagedBy,
				Species:      c.proto.Species,
				X:            killX,
				Y:            killY,
			})
			effect := c.proto.Death
			if a := c.combat.LastAttack; a >= 0 && a < component.CombatAttackTypeCount {
				effect = c.proto.Attacks[a].Death
			}
			s.terminate(header, effect)
			continue
		}
		if timer, ok := s.world.Components.Timer.GetPtr(header); ok && timer.Expired(component.TimerDeadline) {
			s.programs[b.Program].lifecycle.killedLifecycle.Add(1)
			s.terminate(header, component.DeathFadeout)
			continue
		}

		// A stun freezes the animation as it freezes the step
		if !c.combat.Held() && len(c.proto.Look.Frames) > 1 {
			if b.PatternElapsed += dt; b.PatternElapsed >= c.proto.Pattern {
				frames := len(c.proto.Look.Frames)
				b.PatternIndex = (b.PatternIndex + int(b.PatternElapsed/c.proto.Pattern%time.Duration(frames))) % frames
				b.PatternElapsed %= c.proto.Pattern
			}
		}

		flags, suspended := s.set.Graph(int(b.Program)).Step(&b.Machine, c, dt)
		if c.left {
			s.leave(header, b.Program, c.leaving)
			continue
		}

		// The state's outputs, written every step; the ward needs its refresh
		shielded := flags&behaviorShielded != 0
		c.combat.IsEnraged = flags&behaviorEnraged != 0
		b.Shielded = shielded
		b.TeleportLine = flags&behaviorTeleportLine != 0
		b.ChargeLine = flags&behaviorChargeLine != 0
		b.Landing = flags&behaviorLanding != 0
		if shielded {
			c.combat.Status[component.StatusWard] = component.Status{Remaining: parameter.CombatDamageImmunityDuration}
		}
		// The mount lands after the spawn's step, so its trigger is set where it is armed
		if s.arming&(1<<b.Program) != 0 {
			if mount, ok := s.world.Components.Mount.GetPtr(header); ok {
				mount.Trigger, mount.Armed = component.MountArmed, flags&behaviorArmed != 0 && !suspended
			}
		}

		if !suspended {
			breakGoldUnder(s.world, &s.sweep, header)
			strikeContacts(s.world, header, c.proto.Contact, true)
		}
		counts[b.Program]++
		if standing := s.programs[b.Program].standing; int(b.Machine.State) < len(standing) {
			standing[b.Machine.State]++
		}
		total++
	}

	for i := range s.programs {
		s.programs[i].count.Store(counts[i])
		for state, cell := range s.programs[i].states {
			cell.Store(s.programs[i].standing[state])
		}
	}
	s.statCount.Store(total)
	s.statActive.Store(total > 0)
}

// request stands program i with its header at the cell, at once or through its
// entrance, as a spawn request asks
func (s *BehaviorSystem) request(i, x, y int) {
	switch {
	case !s.enabled:
		s.programs[i].lifecycle.spawnFailures.Add(1)
	case s.set.Prototypes()[i].Entrance == component.EntranceMaterialize:
		s.enter(i, x, y)
	default:
		s.spawn(i, x, y, 0, false)
	}
}

// fill points the context at one instance, false when it lacks a component every
// verb may read
func (s *BehaviorSystem) fill(header core.Entity, b *component.BehaviorComponent, dt time.Duration) bool {
	combat, hasCombat := s.world.Components.Combat.GetPtr(header)
	kinetic, hasKinetic := s.world.Components.Kinetic.GetPtr(header)
	if !hasCombat || !hasKinetic || int(b.Program) >= s.set.Len() {
		return false
	}
	s.ctx = behaviorCtx{
		sys:      s,
		entity:   header,
		behavior: b,
		combat:   combat,
		kinetic:  kinetic,
		proto:    &s.set.Prototypes()[b.Program],
		dt:       dt,
		dtSec:    min(dt.Seconds(), parameter.MaxSimulationDeltaSeconds),
	}
	return true
}

// programOf is the program whose species a data species is
func (s *BehaviorSystem) programOf(species component.SpeciesType) (int, bool) {
	i := int(species) - int(component.SpeciesDataFirst)
	return i, i >= 0 && i < len(s.programs)
}

// entering reads a materialize as an entrance in flight, a Shared one naming a data
// species, and the program it brings
func (s *BehaviorSystem) entering(e core.Entity) (int, bool) {
	m, ok := s.world.Components.Materialize.GetPtr(e)
	if !ok || e.Domain() != core.DomainShared {
		return 0, false
	}
	return s.programOf(m.Species)
}

// enter opens program i's entrance: a Shared materialize in its own style naming
// the species over the footprint found as a spawn finds it, for as long as its
// prototype gives, so the body lands as it ends, and a capture meanwhile carries
// the pending spawn as it carries any store (D-19)
func (s *BehaviorSystem) enter(i, x, y int) {
	p := &s.set.Prototypes()[i]
	left, top, found := s.findFootprint(p, x, y)
	if !found {
		s.programs[i].lifecycle.spawnFailures.Add(1)
		return
	}
	s.world.PushEvent(event.EventMaterializeRequest, &event.MaterializeRequestPayload{
		X:          left + p.Footprint.HeaderX,
		Y:          top + p.Footprint.HeaderY,
		Type:       component.SpawnTypeDataFirst + component.SpawnType(i),
		Species:    p.Species,
		DurationMs: p.EntranceDuration.Milliseconds(),
	})
	s.countNow(i)
}

// findFootprint finds the nearest place the footprint fits with its header at the
// cell, searched over the whole map: a scenario names a cell blind to the walls, a
// cave's rock among them, and to the body, a cell on an edge or past it searching
// from the footprint flush against it
func (s *BehaviorSystem) findFootprint(p *component.BehaviorPrototype, x, y int) (int, int, bool) {
	corner, found := s.world.Positions.FindFreeAreaInside(vmath.Point{X: x, Y: y}, p.Footprint, component.WallBlockSpawn, -1)
	return corner.X, corner.Y, found
}

// countNow counts an instance of program i the moment it is asked for or lands, not
// at the next step: an entrance lands after this tick's, and a region reading the
// count meanwhile must not see it missing
func (s *BehaviorSystem) countNow(i int) {
	s.programs[i].count.Add(1)
	s.statCount.Add(1)
	s.statActive.Store(true)
}

// spawn builds program i's composite with its header at the cell, or the nearest
// place its footprint fits (findFootprint), keeping the gateway that sent it; an
// entrance's landing searches again, for rock may have come over its footprint
func (s *BehaviorSystem) spawn(i, x, y int, gateway core.Entity, wave bool) {
	p := &s.set.Prototypes()[i]
	left, top, found := s.findFootprint(p, x, y)
	if !found {
		s.programs[i].lifecycle.spawnFailures.Add(1)
		return
	}
	foot := p.Footprint
	headerX, headerY := left+foot.HeaderX, top+foot.HeaderY
	s.clearFootprint(p, headerX, headerY, component.DeathSilent)

	header := s.world.CreateEntity(core.DomainShared)
	s.world.Positions.SetPosition(header, component.PositionComponent{X: headerX, Y: headerY})
	s.world.Components.Protection.SetComponent(header, component.ProtectionComponent{
		Mask: component.ProtectAll ^ component.ProtectFromDeath,
	})
	s.world.Components.Behavior.SetComponent(header, component.BehaviorComponent{
		Program: uint8(i), PostX: headerX, PostY: headerY, Gateway: gateway, Wave: wave,
	})

	preciseX, preciseY := vmath.Point{X: headerX, Y: headerY}.Center()
	s.world.Components.Kinetic.SetComponent(header, component.KineticComponent{
		Kinetic: physics.Kinetic{PreciseX: preciseX, PreciseY: preciseY},
	})
	s.world.Components.Navigation.SetComponent(header, component.NavigationComponent{
		Footprint:     foot,
		FlowLookahead: parameter.NavFlowLookaheadDefault,
	})
	s.world.Components.Combat.SetComponent(header, component.CombatComponent{
		OwnerEntity:      header,
		CombatEntityType: p.Combat,
		HitPoints:        p.HitPoints,
	})
	if p.Lifetime > 0 {
		armTimer(s.world, header, component.TimerDeadline, p.Lifetime)
	}

	members := make([]component.MemberEntry, 0, foot.Width*foot.Height)
	for row := range foot.Height {
		for col := range foot.Width {
			member := s.world.CreateEntity(core.DomainShared)
			s.world.Positions.SetPosition(member, component.PositionComponent{X: left + col, Y: top + row})
			s.world.Components.Protection.SetComponent(member, component.ProtectionComponent{
				Mask: component.ProtectFromParticle | component.ProtectFromSpecies,
			})
			s.world.Components.Member.SetComponent(member, component.MemberComponent{HeaderEntity: header})
			members = append(members, component.MemberEntry{Entity: member, OffsetX: col - foot.HeaderX, OffsetY: row - foot.HeaderY})
		}
	}
	s.world.Components.Header.SetComponent(header, component.HeaderComponent{
		Behavior:      component.BehaviorData,
		Type:          component.CompositeTypeUnit,
		MemberEntries: members,
	})

	// Sampled once placed, so a spawn that found no room costs no evaluation
	genes, evalID := s.world.Resources.Genetics.Sample(uint8(p.Species))

	// The machine starts once every component a verb may read is in place, the body
	// fitted with what its prototype carries
	b, _ := s.world.Components.Behavior.GetPtr(header)
	s.fill(header, b, 0)
	if fit := s.set.Fit(i); fit != nil {
		fit(&s.ctx)
	}
	s.set.Graph(i).Start(&b.Machine, &s.ctx, s.set.Initial(i), 0)

	s.world.PushEvent(event.EventSpeciesCreated, &event.SpeciesCreatedPayload{
		Entity:      header,
		Species:     p.Species,
		X:           headerX,
		Y:           headerY,
		MemberCount: len(members),
		Genes:       genes,
		EvalID:      evalID,
	})
	s.programs[i].lifecycle.spawned.Add(1)
	if s.ctx.left {
		s.leave(header, uint8(i), s.ctx.leaving)
		return
	}
	s.countNow(i)
}

// clearFootprint empties a footprint in both domains (D-12), each victim leaving
// with effect
func (s *BehaviorSystem) clearFootprint(p *component.BehaviorPrototype, headerX, headerY int, effect component.DeathEffect) {
	s.sweep.reset()
	area := p.Footprint.At(headerX, headerY)
	for row := range area.Height {
		for col := range area.Width {
			s.sweep.collect(s.world, area.X+col, area.Y+row, func(e core.Entity) bool {
				return speciesClearable(s.world, e, s.statProtected, s.statProtectedPlayer)
			})
		}
	}
	s.sweep.emit(s.world, effect)
}

// place moves a header and its members with it
func (s *BehaviorSystem) place(header core.Entity, x, y int) {
	s.world.Positions.SetPosition(header, component.PositionComponent{X: x, Y: y})
	h, ok := s.world.Components.Header.GetPtr(header)
	if !ok {
		return
	}
	for _, m := range h.MemberEntries {
		if m.Entity != 0 {
			s.world.Positions.SetPosition(m.Entity, component.PositionComponent{X: x + m.OffsetX, Y: y + m.OffsetY})
		}
	}
}

// cancel ends one program's instances and its entrances in flight, or every
// program's when it names none, so none lands after its cancel
func (s *BehaviorSystem) cancel(program string) {
	i, known := s.set.Lookup(program)
	if program != "" && !known {
		s.statUnknown.Add(1)
		return
	}
	var entrances []core.Entity
	for _, e := range s.world.Components.Materialize.Entities() {
		if j, ok := s.entering(e); ok && (program == "" || j == i) {
			entrances = append(entrances, e)
		}
	}
	event.EmitDeath(s.world.Resources.Event.Queue, component.DeathSilent, entrances...)
	for _, header := range s.world.Components.Behavior.Entities() {
		b, ok := s.world.Components.Behavior.GetComponent(header)
		if !ok || int(b.Program) >= len(s.programs) || program != "" && int(b.Program) != i {
			continue
		}
		s.programs[b.Program].lifecycle.despawned.Add(1)
		s.terminate(header, component.DeathSilent)
	}
}

// signal raises a signal on the instances of its program that an edge out of their
// state takes it on and that do not hold it yet: count of them, or all for a count
// of 0. Which is a draw from the tick and each entity, so every instance, whatever
// order its store holds them in, raises it on the same ones (D-8).
func (s *BehaviorSystem) signal(p *event.BehaviorSignalRequestPayload) {
	i, ok := s.programOf(p.Program)
	if !ok || p.Signal == 0 || int(p.Signal) > len(s.set.Signals(i)) {
		s.statUnknown.Add(1)
		return
	}
	bit := uint8(1) << (p.Signal - 1)
	s.hearing = s.hearing[:0]
	for _, header := range s.world.Components.Behavior.Entities() {
		b, ok := s.world.Components.Behavior.GetPtr(header)
		if ok && int(b.Program) == i && b.Signals&bit == 0 && s.set.Hears(i, b.Machine.State)&bit != 0 {
			s.hearing = append(s.hearing, header)
		}
	}
	if p.Count > 0 && p.Count < len(s.hearing) {
		tick := s.world.Resources.Game.State.GetGameTicks()
		draw := func(e core.Entity) uint64 { return vmath.MixChain(s.chanceRoot, tick, uint64(e), uint64(bit)) }
		slices.SortFunc(s.hearing, func(a, b core.Entity) int {
			return cmp.Or(cmp.Compare(draw(a), draw(b)), cmp.Compare(a, b))
		})
		s.hearing = s.hearing[:p.Count]
	}
	for _, header := range s.hearing {
		if b, ok := s.world.Components.Behavior.GetPtr(header); ok {
			b.Signals |= bit
		}
	}
}

// terminate ends an instance: its state's exit, then the composite, leaving effect
// of its body
func (s *BehaviorSystem) terminate(header core.Entity, effect component.DeathEffect) {
	// The exit ends what the state started, a telegraph above all
	if b, ok := s.world.Components.Behavior.GetPtr(header); ok && s.fill(header, b, 0) {
		s.set.Graph(int(b.Program)).Stop(&b.Machine, &s.ctx)
	}
	s.world.PushEvent(event.EventCompositeDestroyRequest, &event.CompositeDestroyRequestPayload{
		HeaderEntity: header,
		Effect:       effect,
	})
}

// leave ends an instance its own program's Leave took off the map: counted apart
// from a kill, which it is not, so nothing drops
func (s *BehaviorSystem) leave(header core.Entity, program uint8, effect component.DeathEffect) {
	s.programs[program].left.Add(1)
	s.terminate(header, effect)
}

// integrate is every tick's movement unless Freeze ran: the footprint bounces off
// walls and the map edge, and the members follow the header. The header's last
// column and row keep the footprint inside the map, and the edge's reflection
// sets it back on the cell it stood on, which the walls left free.
func (s *BehaviorSystem) integrate(c *behaviorCtx) {
	k := &c.kinetic.Kinetic
	k.VelX, k.VelY = vmath.ClampMagnitude(k.VelX, k.VelY, bodySpeedMax)
	pos, ok := s.world.Positions.GetPosition(c.entity)
	if c.frozen || !ok {
		return
	}
	foot, config := c.proto.Footprint, s.world.Resources.Config
	wallCheck := func(left, top int) bool {
		return s.world.Positions.BlocksArea(vmath.Area{X: left, Y: top, Width: foot.Width, Height: foot.Height}, component.WallBlockKinetic)
	}
	x, y, motion := physics.IntegrateWithBounce(
		k,
		c.dtSec,
		foot.HeaderX, foot.HeaderY,
		foot.HeaderX, config.MapWidth-(foot.Width-foot.HeaderX),
		foot.HeaderY, config.MapHeight-(foot.Height-foot.HeaderY),
		c.proto.Restitution,
		wallCheck,
	)
	s.motion.Record(motion)
	c.hitWall = motion.Hit()
	if x != pos.X || y != pos.Y {
		s.place(c.entity, x, y)
	}
}

// chargeTo flies a body at x, y over what is left of its charge, no faster than bodySpeedMax:
// a wind or a wall may leave it short of there with a sliver of the time.
func chargeTo(k *physics.Kinetic, x, y float64, left time.Duration) {
	seconds := max(left, parameter.BehaviorChargeRemainingMin).Seconds()
	k.VelX, k.VelY = vmath.ClampMagnitude((x-k.PreciseX)/seconds, (y-k.PreciseY)/seconds, bodySpeedMax)
}

// teleport moves the composite to the stored cell, or the nearest place its
// footprint fits, clearing the landing with a flash
func (s *BehaviorSystem) teleport(c *behaviorCtx) {
	p := c.proto
	corner, found := s.world.Positions.FindFreeAreaInside(vmath.Point{X: c.behavior.TargetX, Y: c.behavior.TargetY}, p.Footprint, component.WallBlockSpawn, 0)
	if !found {
		return
	}
	x, y := corner.X+p.Footprint.HeaderX, corner.Y+p.Footprint.HeaderY
	s.clearFootprint(p, x, y, component.DeathFlash)
	c.kinetic.PreciseX, c.kinetic.PreciseY = vmath.Point{X: x, Y: y}.Center()
	c.kinetic.VelX, c.kinetic.VelY = 0, 0
	s.place(c.entity, x, y)
}

func (s *BehaviorSystem) SaveLocal() ([]byte, error) { return json.Marshal(s.chanceRoot) }

func (s *BehaviorSystem) LoadLocal(data []byte) error {
	if err := json.Unmarshal(data, &s.chanceRoot); err != nil {
		return fmt.Errorf("behavior: %w", err)
	}
	return nil
}

// === The vocabulary ===

// Behavior flags, which Update writes to the components after every step
const (
	behaviorEnraged      uint64 = 1 << iota // combat's enrage, which refuses kinetic knockback
	behaviorShielded                        // ward held and stun refused: no damage, no stun
	behaviorTeleportLine                    // a teleport line from the header to the stored cell
	behaviorChargeLine                      // the charge line pulsing toward the stored cell
	behaviorLanding                         // the landing marker blinking where the body lands on the stored cell
	behaviorArmed                           // the body's mount fires, in a program that names it
)

// behaviorCtx is what one instance's step reads and its verbs write through. Verbs
// reach the world only through sys, so one vocabulary serves every program.
type behaviorCtx struct {
	sys      *BehaviorSystem
	entity   core.Entity
	behavior *component.BehaviorComponent
	combat   *component.CombatComponent
	kinetic  *component.KineticComponent
	proto    *component.BehaviorPrototype
	dt       time.Duration
	dtSec    float64 // dt capped against tunneling

	probeX, probeY int  // the cell the entry's probe resolved
	probed         bool // a probe resolved one for the entry being taken
	hitWall        bool // this step's movement met a wall or the map edge
	frozen         bool // Freeze ran: this tick does not move

	left    bool                  // Leave ran: the instance ends as its step returns
	leaving component.DeathEffect // what its Leave leaves of the body
}

// target is the cell the instance's group aims at, the cursor's by default
func (c *behaviorCtx) target() (int, int, bool) { return resolveBaseTarget(c.sys.world, c.entity) }

// distance measures header to the cell aim reads with rows scaled by the cell
// aspect, so a distance reads alike on both axes
func (c *behaviorCtx) distance(aim func(*behaviorCtx) (int, int, bool)) (float64, bool) {
	x, y, ok := aim(c)
	pos, placed := c.sys.world.Positions.GetPosition(c.entity)
	if !ok || !placed {
		return 0, false
	}
	dy := c.sys.world.Resources.Config.CellAspect.Circular(float64(y - pos.Y))
	return vmath.Magnitude(float64(x-pos.X), dy), true
}

func (c *behaviorCtx) probe(x, y int) { c.probeX, c.probeY, c.probed = x, y, true }

// mapCell is the header's cell at fractions x, y of the places the footprint can
// stand, 0 flush against the left or top edge and 1 against the right or bottom
func (c *behaviorCtx) mapCell(x, y float64) (int, int) {
	foot, config := c.proto.Footprint, c.sys.world.Resources.Config
	return foot.HeaderX + int(math.Round(x*float64(max(config.MapWidth-foot.Width, 0)))),
		foot.HeaderY + int(math.Round(y*float64(max(config.MapHeight-foot.Height, 0))))
}

// mirrored reports a body posted left of the map's middle, which flies a route
// written for an entry on the right reflected
func (c *behaviorCtx) mirrored() bool {
	foot, config := c.proto.Footprint, c.sys.world.Resources.Config
	return 2*(c.behavior.PostX-foot.HeaderX) < config.MapWidth-foot.Width
}

// orbit sets the velocity carrying the body round the center of cell (x, y) at
// radius, rows read by the cell aspect so the circle shows round. What lies between
// the body and the circle closes at BehaviorOrbitPull, never faster than the orbit.
func (c *behaviorCtx) orbit(x, y int, radius, speed float64, clockwise bool) {
	aspect := c.sys.world.Resources.Config.CellAspect
	cx, cy := vmath.Point{X: x, Y: y}.Center()
	k := &c.kinetic.Kinetic
	dx, dy := k.PreciseX-cx, aspect.Circular(k.PreciseY-cy)
	d := vmath.Magnitude(dx, dy)
	ux, uy := 1.0, 0.0
	if d > 0 {
		ux, uy = dx/d, dy/d
	}
	radial := max(-speed, min(speed, (radius-d)*parameter.BehaviorOrbitPull))
	// Rows grow downward, so turning from x toward y is clockwise on screen
	tx, ty := -uy, ux
	if !clockwise {
		tx, ty = uy, -ux
	}
	k.VelX = tx*speed + ux*radial
	k.VelY = aspect.FromCircular(ty*speed + uy*radial)
}

// paceOf is a Flee's or a Roam's pace, 1 where its verb names none
func paceOf(pace float64) (float64, error) {
	switch {
	case pace == 0:
		return 1, nil
	case !(pace > 0) || pace > component.SpeedMax:
		return 0, fmt.Errorf("pace %v is not a positive multiple of the prototype's speed, %v at most", pace, float64(component.SpeedMax))
	}
	return pace, nil
}

// wander asks navigation for a way, from the cursors or to anywhere far off, and
// steers the body at the point it set on the last one: asked every tick, so
// navigation answers the next and keeps the goal. Until it has, a fleeing body
// runs straight from its target and a roaming one stands. One that only keeps its
// way asks and leaves the steering to the state's other verbs.
func (c *behaviorCtx) wander(pace float64, flee, keep bool) {
	nav, ok := c.sys.world.Components.Navigation.GetPtr(c.entity)
	if !ok {
		return
	}
	nav.Flee, nav.Roam = flee, !flee
	// A knocked-back body flies before it steers again, as under Home
	if keep || c.combat.RemainingKineticImmunity > 0 {
		return
	}
	x, y, ok := nav.FleeX, nav.FleeY, nav.FleeUntil != 0
	if !ok && flee {
		x, y, ok = c.away(nav.FlowLookahead)
	}
	if !ok {
		return
	}
	k := &c.kinetic.Kinetic
	turn := physics.TurnSeverity(k, x, y, parameter.NavCorneringBase, 1.0)
	physics.ApplyHomingScaled(k, x, y, &c.proto.Homing, pace, c.dtSec, true)
	if turn > 0 {
		physics.ApplyLinearDrag(k, turn*parameter.NavCorneringBrake, c.dtSec)
	}
}

// away is the point reach cells from the body straight away from its target, rows
// read by the cell aspect, which a fleeing body steers at until navigation has read
// it a way; false with no target, or the body on it
func (c *behaviorCtx) away(reach float64) (float64, float64, bool) {
	tx, ty, ok := c.target()
	if !ok {
		return 0, 0, false
	}
	aspect := c.sys.world.Resources.Config.CellAspect
	cx, cy := vmath.Point{X: tx, Y: ty}.Center()
	k := &c.kinetic.Kinetic
	dx, dy := k.PreciseX-cx, aspect.Circular(k.PreciseY-cy)
	d := vmath.Magnitude(dx, dy)
	if d == 0 {
		return 0, 0, false
	}
	return k.PreciseX + dx/d*reach, k.PreciseY + aspect.FromCircular(dy/d*reach), true
}

// aim reads the cell a verb's to names: the target by default, with "stored" the
// cell StoreTarget kept, which holds still however the cursors move after it, or
// with "post" the cell the instance spawned on
func aim(to string) (func(*behaviorCtx) (int, int, bool), error) {
	switch to {
	case "", "target":
		return (*behaviorCtx).target, nil
	case "stored":
		return func(c *behaviorCtx) (int, int, bool) { return c.behavior.TargetX, c.behavior.TargetY, true }, nil
	case "post":
		return func(c *behaviorCtx) (int, int, bool) { return c.behavior.PostX, c.behavior.PostY, true }, nil
	}
	return nil, fmt.Errorf("to %q is not one of target, stored, post", to)
}

// emitFrom reads an EmitEvent's origin, a name or { at, x, y }, into the payload
// as it leaves counted from it: a point of the map, as a scenario's, or a cell of
// the body's own, where it stands (self), the one it stored or its post
func emitFrom(names *dialect.Names, et event.EventType, origin, payload any) (func(*behaviorCtx) (any, bool), error) {
	table, _ := origin.(map[string]any)
	if name, ok := origin.(string); ok {
		table = map[string]any{"at": name}
	}
	var cell func(*behaviorCtx) (int, int, bool)
	switch at, _ := table["at"].(string); at {
	case "self":
		cell = func(c *behaviorCtx) (int, int, bool) {
			pos, ok := c.sys.world.Positions.GetPosition(c.entity)
			return pos.X, pos.Y, ok
		}
	case "stored", "post":
		cell, _ = aim(at)
	default:
		onMap, err := std.OriginOf(names, et, origin, payload)
		if _, known := names.Value[event.MapAnchor](at); err != nil && at != "" && !known {
			err = fmt.Errorf("%w, self, stored, post", err)
		}
		return func(c *behaviorCtx) (any, bool) {
			config := c.sys.world.Resources.Config
			return onMap(config.MapWidth, config.MapHeight), true
		}, err
	}

	a, err := dialect.Decode[emitOriginArgs](table)
	if err != nil {
		return nil, err
	}
	x, y := cmp.Or(a.X, "x"), cmp.Or(a.Y, "y")
	if _, missed := std.MoveCell(payload, x, y, 0, 0); len(missed) > 0 {
		return nil, fmt.Errorf("event '%s' carries no number field '%s'", event.GetEventName(et), strings.Join(missed, "', '"))
	}
	return func(c *behaviorCtx) (any, bool) {
		cx, cy, ok := cell(c)
		if !ok {
			return nil, false
		}
		moved, _ := std.MoveCell(payload, x, y, cx, cy)
		return moved, true
	}, nil
}

// mapEdges are the map's edges as AtEdge names them, in the order it tests them
var mapEdges = [...]string{"left", "right", "top", "bottom"}

// telegraphColors are the colors a program names a telegraph's splash by
var telegraphColors = []struct {
	name string
	rgb  color.RGB
}{{"cyan", visual.RgbSplashCyan}, {"white", visual.RgbSplashWhite}}

// The args the verbs decode, each strictly, once at load
type (
	behaviorNoArgs struct{}
	distanceArgs   struct {
		To    string     `toml:"to"`
		Op    dialect.Op `toml:"op"`
		Cells float64    `toml:"cells"`
	}
	targetArgs struct {
		To string `toml:"to"`
	}
	fractionArgs struct {
		Op    dialect.Op `toml:"op"`
		Value float64    `toml:"value"`
	}
	chanceArgs struct {
		Percent int   `toml:"percent"`
		MeanMs  int64 `toml:"mean_ms"`
	}
	edgeArgs struct {
		Edge string `toml:"edge"`
	}
	statusArgs struct {
		Key   string     `toml:"key"`
		Op    dialect.Op `toml:"op"`
		Value int64      `toml:"value"`
	}
	varArgs struct {
		Name  string     `toml:"name"`
		Op    dialect.Op `toml:"op"`
		Value int64      `toml:"value"`
	}
	leaveArgs struct {
		Effect string `toml:"effect"`
	}
	paramArgs struct {
		Index int        `toml:"index"`
		Op    dialect.Op `toml:"op"`
		Value float64    `toml:"value"`
	}
	colorArgs struct {
		Color string `toml:"color"`
	}
	materializeArgs struct {
		Spawn      string `toml:"spawn"`
		DurationMs int64  `toml:"duration_ms"`
	}
	spawnSpeciesArgs struct {
		Species string `toml:"species"`
		X       int    `toml:"x"`
		Y       int    `toml:"y"`
	}
	dragArgs struct {
		Rate float64 `toml:"rate"`
	}
	fleeArgs struct {
		Pace float64 `toml:"pace"`
	}
	roamArgs struct {
		Pace float64 `toml:"pace"`
		Keep bool    `toml:"keep"`
	}
	droneArgs struct {
		Sound string  `toml:"sound"`
		Slot  uint8   `toml:"slot"`
		Level float64 `toml:"level"`
		Pitch float64 `toml:"pitch"`
	}
	waypointArgs struct {
		X      float64 `toml:"x"`
		Y      float64 `toml:"y"`
		Mirror bool    `toml:"mirror"`
	}
	orbitArgs struct {
		To        string  `toml:"to"`
		Radius    float64 `toml:"radius"`
		LapMs     int64   `toml:"lap_ms"`
		Clockwise bool    `toml:"clockwise"`
		Mirror    bool    `toml:"mirror"`
	}
	emitOriginArgs struct {
		At string `toml:"at"`
		X  string `toml:"x"`
		Y  string `toml:"y"`
	}
)

// BehaviorVocabulary is the game's verbs over a data species, which every program
// compiles against and -schema lists
var BehaviorVocabulary = sync.OnceValue(newBehaviorVocabulary)

func newBehaviorVocabulary() *behavior.Vocabulary[*behaviorCtx] {
	v := behavior.NewVocabulary[*behaviorCtx]()
	reads := func(f func(*behaviorCtx) bool) func(*behaviorNoArgs) (func(*behaviorCtx) bool, error) {
		return func(*behaviorNoArgs) (func(*behaviorCtx) bool, error) { return f, nil }
	}
	does := func(f func(*behaviorCtx)) func(*behaviorNoArgs) (func(*behaviorCtx), error) {
		return func(*behaviorNoArgs) (func(*behaviorCtx), error) { return f, nil }
	}

	// --- Guards: read-only ---
	v.Predicate("TargetDistance", func(a *distanceArgs) (func(*behaviorCtx) bool, error) {
		aim, err := aim(a.To)
		if err != nil {
			return nil, err
		}
		return func(c *behaviorCtx) bool {
			d, ok := c.distance(aim)
			return ok && a.Op.Holds(d, a.Cells)
		}, nil
	})
	v.Predicate("LineOfSight", func(a *targetArgs) (func(*behaviorCtx) bool, error) {
		aim, err := aim(a.To)
		if err != nil {
			return nil, err
		}
		return func(c *behaviorCtx) bool {
			x, y, ok := aim(c)
			pos, placed := c.sys.world.Positions.GetPosition(c.entity)
			return ok && placed && bodyHasLineOfSight(c.sys.world, pos.X, pos.Y, x, y, c.proto.Footprint)
		}, nil
	})
	v.Predicate("HasTarget", reads(func(c *behaviorCtx) bool {
		_, _, ok := c.target()
		return ok
	}))
	v.Predicate("Stunned", reads(func(c *behaviorCtx) bool { return c.combat.Held() }))
	v.Predicate("HPFraction", func(a *fractionArgs) (func(*behaviorCtx) bool, error) {
		return func(c *behaviorCtx) bool {
			return a.Op.Holds(float64(c.combat.HitPoints)/float64(c.proto.HitPoints), a.Value)
		}, nil
	})
	v.Predicate("HitWall", reads(func(c *behaviorCtx) bool { return c.hitWall }))
	v.Seeded("Chance", func(a *chanceArgs, site int) (func(*behaviorCtx) bool, error) {
		roll := func(c *behaviorCtx) uint64 {
			tick := c.sys.world.Resources.Game.State.GetGameTicks()
			return vmath.MixChain(c.sys.chanceRoot, tick, uint64(c.entity), uint64(site))
		}
		switch {
		case a.MeanMs != 0 && a.Percent != 0:
			return nil, errors.New("takes percent, one roll, or mean_ms, a rate, not both")
		case a.MeanMs > 0:
			// Each step rolls its share of the mean wait, so the wait is the same at any tick
			mean := uint64(a.MeanMs) * uint64(time.Millisecond)
			return func(c *behaviorCtx) bool {
				step := uint64(c.dt)
				if step >= mean {
					return true
				}
				share, _ := bits.Div64(step, 0, mean)
				return roll(c) < share
			}, nil
		case a.MeanMs < 0:
			return nil, fmt.Errorf("mean_ms %d is not positive", a.MeanMs)
		case a.Percent < 1 || a.Percent > 100:
			return nil, fmt.Errorf("percent must be 1..100, got %d", a.Percent)
		}
		return func(c *behaviorCtx) bool { return roll(c)%100 < uint64(a.Percent) }, nil
	})
	v.Predicate("AtEdge", func(a *edgeArgs) (func(*behaviorCtx) bool, error) {
		edge := slices.Index(mapEdges[:], a.Edge)
		if edge < 0 {
			return nil, fmt.Errorf("edge %q is not one of %s", a.Edge, strings.Join(mapEdges[:], ", "))
		}
		return func(c *behaviorCtx) bool {
			pos, ok := c.sys.world.Positions.GetPosition(c.entity)
			if !ok {
				return false
			}
			body, config := c.proto.Footprint.At(pos.X, pos.Y), c.sys.world.Resources.Config
			return [...]bool{body.X <= 0, body.X+body.Width >= config.MapWidth,
				body.Y <= 0, body.Y+body.Height >= config.MapHeight}[edge]
		}, nil
	})
	// What its scenario decides: a status row every instance holds alike, as a
	// region's guard reads one, a bool row as 1 or 0, and a variable of the machine's
	v.Predicate("Status", func(a *statusArgs) (func(*behaviorCtx) bool, error) {
		switch {
		case a.Key == "":
			return nil, errors.New("requires 'key'")
		case !snapshot.SharedKey(a.Key):
			return nil, fmt.Errorf("key %q is one instance's own, and every instance steps a program alike", a.Key)
		}
		return func(c *behaviorCtx) bool {
			reg := c.sys.world.Resources.Status
			switch {
			case reg.Ints.Has(a.Key):
				return a.Op.Holds(reg.Ints.Get(a.Key).Load(), a.Value)
			case reg.Bools.Has(a.Key):
				row := int64(0)
				if reg.Bools.Get(a.Key).Load() {
					row = 1
				}
				return a.Op.Holds(row, a.Value)
			}
			return false
		}, nil
	})
	v.Predicate("Var", func(a *varArgs) (func(*behaviorCtx) bool, error) {
		if a.Name == "" {
			return nil, errors.New("requires 'name'")
		}
		return func(c *behaviorCtx) bool {
			return a.Op.Holds(c.sys.world.Resources.Scenario.Var(a.Name), a.Value)
		}, nil
	})
	v.Signals(func(c *behaviorCtx) *uint8 { return &c.behavior.Signals })
	v.Predicate("Param", func(a *paramArgs) (func(*behaviorCtx) bool, error) {
		if a.Index < 0 {
			return nil, fmt.Errorf("index %d is negative", a.Index)
		}
		return func(c *behaviorCtx) bool {
			g, ok := c.sys.world.Components.Genotype.GetComponent(c.entity)
			return ok && a.Index < len(g.Genes) && a.Op.Holds(g.Genes[a.Index], a.Value)
		}, nil
	})

	// --- Probes: read-only, the cell lands in the context ---
	v.Probe("ResolveTarget", reads(func(c *behaviorCtx) bool {
		x, y, ok := c.target()
		if ok {
			c.probe(x, y)
		}
		return ok
	}))
	v.Probe("FindLanding", func(a *targetArgs) (func(*behaviorCtx) bool, error) {
		aim, err := aim(a.To)
		if err != nil {
			return nil, err
		}
		return func(c *behaviorCtx) bool {
			x, y, ok := aim(c)
			if !ok {
				return false
			}
			foot := c.proto.Footprint
			corner, found := c.sys.world.Positions.FindFreeAreaInside(vmath.Point{X: x, Y: y}, foot, component.WallBlockSpawn, 0)
			if found {
				c.probe(corner.X+foot.HeaderX, corner.Y+foot.HeaderY)
			}
			return found
		}, nil
	})

	// --- Effects: each fixes its push ---
	v.Effect("StoreTarget", does(func(c *behaviorCtx) {
		x, y, ok := c.probeX, c.probeY, c.probed
		if !ok {
			x, y, ok = c.target()
		}
		if ok {
			c.behavior.TargetX, c.behavior.TargetY = x, y
		}
	}))
	// A route is written once, for an entry on the right, and mirror flies it from the left
	v.Effect("Waypoint", func(a *waypointArgs) (func(*behaviorCtx), error) {
		if !(a.X >= 0 && a.X <= 1 && a.Y >= 0 && a.Y <= 1) {
			return nil, fmt.Errorf("x %v and y %v are not fractions of the map, 0 to 1", a.X, a.Y)
		}
		return func(c *behaviorCtx) {
			x := a.X
			if a.Mirror && c.mirrored() {
				x = 1 - x
			}
			c.behavior.TargetX, c.behavior.TargetY = c.mapCell(x, a.Y)
		}, nil
	})
	v.Effect("ZeroVelocity", does(func(c *behaviorCtx) { c.kinetic.VelX, c.kinetic.VelY = 0, 0 }))
	v.Effect("Teleport", does(func(c *behaviorCtx) { c.sys.teleport(c) }))
	v.Effect("Telegraph", func(a *colorArgs) (func(*behaviorCtx), error) {
		i := slices.IndexFunc(telegraphColors, func(t struct {
			name string
			rgb  color.RGB
		}) bool {
			return t.name == a.Color
		})
		if i < 0 {
			return nil, fmt.Errorf("color %q is not one of cyan, white", a.Color)
		}
		rgb := telegraphColors[i].rgb
		// A countdown over what is left of the entry, so a cue's reads true too
		return func(c *behaviorCtx) {
			foot, m := c.proto.Footprint, c.behavior.Machine
			c.sys.world.PushLocal(event.EventSplashTimerRequest, &event.SplashTimerRequestPayload{
				AnchorEntity: c.entity,
				Color:        rgb,
				MarginLeft:   foot.HeaderX,
				MarginRight:  foot.Width - foot.HeaderX,
				MarginTop:    foot.HeaderY,
				MarginBottom: foot.Height - foot.HeaderY,
				Duration:     m.Duration - m.Elapsed,
			})
		}, nil
	})
	v.Effect("CancelTelegraph", does(func(c *behaviorCtx) {
		c.sys.world.PushLocal(event.EventSplashTimerCancel, &event.SplashTimerCancelPayload{AnchorEntity: c.entity})
	}))
	v.Effect("Leave", func(a *leaveArgs) (func(*behaviorCtx), error) {
		// What it leaves is an effect of the body, as a prototype's death is
		bodyEffects := component.DeathEffectNames[:component.DeathParticle]
		effect := component.DeathSilent
		if i := slices.Index(bodyEffects, a.Effect); i >= 0 {
			effect = component.DeathEffect(i)
		} else if a.Effect != "" {
			return nil, fmt.Errorf("effect %q is not one of %s", a.Effect, strings.Join(bodyEffects, ", "))
		}
		return func(c *behaviorCtx) { c.left, c.leaving = true, effect }, nil
	})
	v.Effect("Lightning", func(a *colorArgs) (func(*behaviorCtx), error) {
		i := slices.Index(component.LightningColorNames[:], a.Color)
		if i < 0 {
			return nil, fmt.Errorf("color %q is not one of %s", a.Color, strings.Join(component.LightningColorNames[:], ", "))
		}
		bolt := component.LightningColorType(i)
		// The bolt is presentation; the hit lands on the cursor's owner alone
		return func(c *behaviorCtx) {
			pos, ok := c.sys.world.Positions.GetPosition(c.entity)
			if !ok {
				return
			}
			cursor, x, y, ok := ClosestCursor(c.sys.world, pos.X, pos.Y)
			if !ok {
				return
			}
			strikeCursor(c.sys.world, cursor, c.proto.Contact)
			c.sys.world.PushLocal(event.EventLightningSpawnRequest, &event.LightningSpawnRequestPayload{
				Owner:        c.entity,
				OriginX:      pos.X,
				OriginY:      pos.Y,
				TargetX:      x,
				TargetY:      y,
				OriginEntity: c.entity,
				TargetEntity: cursor,
				ColorType:    bolt,
				Duration:     parameter.LightningZapDuration,
			})
		}, nil
	})
	v.Named("Materialize", func(names *dialect.Names, a *materializeArgs) (func(*behaviorCtx), error) {
		// The drain's style announces one its own system asked for, so only the others
		spawn, ok := names.Value[component.SpawnType](a.Spawn)
		if !ok || spawn == component.SpawnTypeDrain {
			return nil, fmt.Errorf("spawn %q is not swarm, nugget, omen or a program's style", a.Spawn)
		}
		if a.DurationMs < 0 {
			return nil, fmt.Errorf("duration_ms %d is negative", a.DurationMs)
		}
		return func(c *behaviorCtx) {
			x, y, ok := c.target()
			if !ok {
				return
			}
			c.sys.world.PushEvent(event.EventMaterializeRequest, &event.MaterializeRequestPayload{
				X:          x,
				Y:          y,
				Footprint:  c.proto.Footprint,
				Type:       spawn,
				DurationMs: a.DurationMs,
			})
		}, nil
	})
	v.Named("SpawnSpecies", func(names *dialect.Names, a *spawnSpeciesArgs) (func(*behaviorCtx), error) {
		// Any Shared species, a program's among them, stands by the land request its
		// own system answers; a drain is a participant's own
		species, ok := names.Value[component.SpeciesType](a.Species)
		if !ok || species == component.SpeciesNone ||
			species < component.SpeciesCount && component.SpeciesDomains[species] != core.DomainShared {
			return nil, fmt.Errorf("species %q is not a Shared species", a.Species)
		}
		return func(c *behaviorCtx) {
			if pos, ok := c.sys.world.Positions.GetPosition(c.entity); ok {
				c.sys.world.PushEvent(event.EventSpeciesLandRequest, &event.SpeciesLandRequestPayload{
					Species: species, X: pos.X + a.X, Y: pos.Y + a.Y,
				})
			}
		}, nil
	})
	v.Names(event.PayloadNames)
	v.Emit("EmitEvent", func(names *dialect.Names, name string, raw, origin any) (func(*behaviorCtx), error) {
		if name == "" {
			return nil, errors.New("requires 'event' field")
		}
		et, ok := event.GetEventType(name)
		if !ok {
			return nil, fmt.Errorf("unknown event type '%s'", name)
		}
		payload, err := event.AuthoredPayload(names, et, raw)
		if err != nil {
			return nil, err
		}
		var push func(c *behaviorCtx, payload any)
		switch event.ClassOf(et) {
		case event.ClassShared:
			push = func(c *behaviorCtx, payload any) { c.sys.world.PushEvent(et, payload) }
		case event.ClassLocal:
			push = func(c *behaviorCtx, payload any) { c.sys.world.PushLocal(et, payload) }
		default:
			return nil, fmt.Errorf("event '%s' is %s; EmitEvent takes shared or local events", name, event.ClassOf(et))
		}
		if origin == nil {
			return func(c *behaviorCtx) { push(c, payload) }, nil
		}
		from, err := emitFrom(names, et, origin, payload)
		if err != nil {
			return nil, fmt.Errorf("origin: %w", err)
		}
		return func(c *behaviorCtx) {
			if moved, ok := from(c); ok {
				push(c, moved)
			}
		}, nil
	})

	// --- Sustained: every tick the state holds ---
	v.Sustained("Home", func(a *targetArgs) (func(*behaviorCtx), error) {
		// The target is routed to as every species routes; a cell of its own is flown at
		at := func(c *behaviorCtx) (float64, float64, bool) {
			x, y, _ := ResolveMovementTarget(c.sys.world, c.entity, c.kinetic)
			return x, y, true
		}
		if a.To != "" && a.To != "target" {
			cell, err := aim(a.To)
			if err != nil {
				return nil, err
			}
			at = func(c *behaviorCtx) (float64, float64, bool) {
				x, y, ok := cell(c)
				px, py := vmath.Point{X: x, Y: y}.Center()
				return px, py, ok
			}
		}
		return func(c *behaviorCtx) {
			// A knocked-back body flies before it steers again
			x, y, ok := at(c)
			if c.combat.RemainingKineticImmunity > 0 || !ok {
				return
			}
			k := &c.kinetic.Kinetic
			turn := physics.TurnSeverity(k, x, y, parameter.NavCorneringBase, 1.0)
			physics.ApplyHoming(k, x, y, &c.proto.Homing, c.dtSec)
			if turn > 0 {
				physics.ApplyLinearDrag(k, turn*parameter.NavCorneringBrake, c.dtSec)
			}
		}, nil
	})
	v.Sustained("ChargeToStored", does(func(c *behaviorCtx) {
		m := c.behavior.Machine
		if m.Duration <= 0 {
			return
		}
		x, y := vmath.Point{X: c.behavior.TargetX, Y: c.behavior.TargetY}.Center()
		chargeTo(&c.kinetic.Kinetic, x, y, m.Duration-m.Elapsed)
	}))
	v.Sustained("Orbit", func(a *orbitArgs) (func(*behaviorCtx), error) {
		center, err := aim(a.To)
		switch {
		case err != nil:
			return nil, err
		case !(a.Radius > 0) || a.Radius > parameter.MaxMapWidth:
			return nil, fmt.Errorf("radius %v is not a positive number of cells, %d at most", a.Radius, parameter.MaxMapWidth)
		case a.LapMs <= 0:
			return nil, fmt.Errorf("lap_ms %d is not positive", a.LapMs)
		}
		speed := 2 * math.Pi * a.Radius * 1000 / float64(a.LapMs)
		return func(c *behaviorCtx) {
			// A knocked-back body flies before it steers again, as under Home
			x, y, ok := center(c)
			if c.combat.RemainingKineticImmunity > 0 || !ok {
				return
			}
			c.orbit(x, y, a.Radius, speed, a.Clockwise != (a.Mirror && c.mirrored()))
		}, nil
	})
	v.Sustained("Flee", func(a *fleeArgs) (func(*behaviorCtx), error) {
		pace, err := paceOf(a.Pace)
		return func(c *behaviorCtx) { c.wander(pace, true, false) }, err
	})
	v.Sustained("Roam", func(a *roamArgs) (func(*behaviorCtx), error) {
		pace, err := paceOf(a.Pace)
		return func(c *behaviorCtx) { c.wander(pace, false, a.Keep) }, err
	})
	v.Sustained("Drone", func(a *droneArgs) (func(*behaviorCtx), error) {
		switch {
		case a.Sound == "":
			return nil, errors.New("requires 'sound'")
		case a.Slot < parameter.DroneScenario || a.Slot >= parameter.DroneSlots:
			return nil, fmt.Errorf("slot %d is not one a scenario holds, %d to %d", a.Slot, parameter.DroneScenario, parameter.DroneSlots-1)
		case !(a.Level > 0) || a.Level > 1:
			return nil, fmt.Errorf("level %v is not above 0 and 1 at most", a.Level)
		}
		return func(c *behaviorCtx) {
			pos, ok := c.sys.world.Positions.GetPosition(c.entity)
			if !ok {
				return
			}
			c.sys.world.PushLocal(event.EventDroneRequest, &event.DroneRequestPayload{
				Name: a.Sound, Slot: a.Slot, Level: a.Level, Pitch: a.Pitch, X: pos.X, Y: pos.Y, Placed: true,
			})
		}, nil
	})
	v.Sustained("Drag", func(a *dragArgs) (func(*behaviorCtx), error) {
		if a.Rate < 0 {
			return nil, fmt.Errorf("rate %v is negative", a.Rate)
		}
		return func(c *behaviorCtx) { physics.ApplyLinearDrag(&c.kinetic.Kinetic, a.Rate, c.dtSec) }, nil
	})
	v.Sustained("Freeze", does(func(c *behaviorCtx) {
		c.kinetic.VelX, c.kinetic.VelY = 0, 0
		c.frozen = true
	}))

	// A mount of the body's own: an EventMountRequest less its host, which each spawn
	// asks the mount system for
	v.Fitting("mount", func(names *dialect.Names, raw any) (func(*behaviorCtx), error) {
		switch table, _ := raw.(map[string]any); {
		case table["host"] != nil:
			return nil, errors.New("host is the body it is mounted on")
		case table["weapon"] == nil:
			return nil, errors.New("weapon is required")
		}
		payload, err := event.AuthoredPayload(names, event.EventMountRequest, raw)
		if err != nil {
			return nil, err
		}
		mount := payload.(*event.MountRequestPayload)
		if fault := mountFault(mount); fault != "" {
			return nil, errors.New(fault)
		}
		return func(c *behaviorCtx) {
			own := *mount
			own.Host = c.entity
			c.sys.world.PushEvent(event.EventMountRequest, &own)
		}, nil
	})

	v.Flag("Enraged", behaviorEnraged)
	v.Flag("Shielded", behaviorShielded)
	v.Flag("TeleportLine", behaviorTeleportLine)
	v.Flag("ChargeLine", behaviorChargeLine)
	v.Flag("Landing", behaviorLanding)
	v.Flag("Armed", behaviorArmed)
	v.Integrate(func(c *behaviorCtx) { c.sys.integrate(c) })
	v.Entered(func(c *behaviorCtx) { c.probed = false })
	v.Stalled(func(c *behaviorCtx) { c.sys.programs[c.behavior.Program].stalls.Add(1) })
	return v
}
