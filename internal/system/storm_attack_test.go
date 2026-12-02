package system

import (
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/machine"
	"github.com/lixenwraith/vif/pkg/vmath"
)

func consumeStormBullet(t *testing.T, events []event.GameEvent) *event.BulletSpawnRequestPayload {
	t.Helper()
	for _, ev := range events {
		if payload, ok := ev.Payload.(*event.BulletSpawnRequestPayload); ok && ev.Type == event.EventBulletSpawnRequest {
			return payload
		}
	}
	t.Fatalf("events = %#v, want EventBulletSpawnRequest", events)
	return nil
}

// openingCircle adds a circle of one color at (10, 5) and depth z, its first
// cooldown about to run out, and a storm that holds it alone
func openingCircle(storm *StormSystem, kind component.StormCircleType, z float64) (*component.StormComponent, *component.StormCircleComponent) {
	w := storm.world
	circle := storm.createCircleHeader(w.CreateEntity(core.DomainShared), int(kind),
		vmath.Vec3{X: 10.5, Y: 5.5, Z: z}, vmath.Vec3{})
	circleComp, _ := w.Components.StormCircle.GetPtr(circle)
	circleComp.Machine = aboutToExpire(component.StormCircleCooldown, circleVariants[kind].initial)
	stormComp := &component.StormComponent{}
	stormComp.Circles[kind] = circle
	stormComp.CirclesAlive[kind] = true
	w.Resources.Event.Queue.Consume()
	return stormComp, circleComp
}

// redTick is one tick of a red circle's burst: the timers, the storm's step, then
// the mount it armed; it returns what they pushed
func redTick(w *engine.World, storm *StormSystem, mounts, timers engine.System, stormComp *component.StormComponent) []event.GameEvent {
	timers.Update()
	storm.updateCircleAttacks(stormComp, parameter.GameUpdateInterval)
	mounts.Update()
	return w.Resources.Event.Queue.Consume()
}

// TestAHeldStormCircleStandsWhereItWasDrawn: a circle a status holds flies no
// orbit, and takes the place a haul drew its body to as its own
func TestAHeldStormCircleStandsWhereItWasDrawn(t *testing.T) {
	w, _, _ := testCursorWorld(t)
	storm := ready(NewStormSystem(w)).(*StormSystem)
	stormComp, circleComp := openingCircle(storm, component.StormCircleRed, parameter.StormZMid)
	circle := stormComp.Circles[component.StormCircleRed]
	combat, _ := w.Components.Combat.GetPtr(circle)
	kinetic, _ := w.Components.Kinetic.GetPtr(circle)

	combat.Status[component.StatusHaul].Remaining = time.Second
	kinetic.PreciseX, kinetic.PreciseY = 20.5, 9.5
	storm.updateCirclePhysics(stormComp, parameter.GameUpdateInterval.Seconds())
	if circleComp.Pos3D.X != 20.5 || circleComp.Pos3D.Y != 9.5 || kinetic.PreciseX != 20.5 || kinetic.PreciseY != 9.5 {
		t.Fatalf("a held circle drawn to (20.5, 9.5) stands at (%v, %v), its body at (%v, %v)",
			circleComp.Pos3D.X, circleComp.Pos3D.Y, kinetic.PreciseX, kinetic.PreciseY)
	}
}

// TestStormRedTurretTracksTheNearestCursor: the storm arms its red circle's turret
// for the ticks a burst runs, and the mount aims at the nearest cursor by Shared
// positions, ties to the lower slot, so its hostile bullets turn with the target.
func TestStormRedTurretTracksTheNearestCursor(t *testing.T) {
	w, first, second := testCursorWorld(t)
	storm := ready(NewStormSystem(w)).(*StormSystem)
	mounts := ready(NewMountSystem(w)).(*MountSystem)
	timers := ready(NewTimerSystem(w))
	stormComp, circleComp := openingCircle(storm, component.StormCircleRed, parameter.StormZMid-1)
	mount, _ := w.Components.Mount.GetPtr(stormComp.Circles[component.StormCircleRed])
	tick := func() []event.GameEvent { return redTick(w, storm, mounts, timers, stormComp) }

	// The cooldown runs out, so the burst opens and fires this tick; both cursors are
	// five cells away
	if bullet := consumeStormBullet(t, tick()); circleComp.Machine.State != component.StormCircleActive || bullet.VelX >= 0 {
		t.Fatalf("state = %v bullet = %#v, want an active burst firing left", circleComp.Machine.State, bullet)
	}
	if mount.AimX != 5 || mount.AimY != 5 {
		t.Fatalf("aim = (%d, %d), want cursor %d at (5, 5)", mount.AimX, mount.AimY, first)
	}

	w.Positions.SetPosition(first, component.PositionComponent{X: 20, Y: 5})
	w.Positions.SetPosition(second, component.PositionComponent{X: 35, Y: 5})
	if bullet := consumeStormBullet(t, tick()); !bullet.Hostile || bullet.VelX <= 0 || mount.AimX != 20 {
		t.Fatalf("bullet = %#v aim x = %d, want a hostile right-facing bullet at x 20", bullet, mount.AimX)
	}

	w.Positions.SetPosition(first, component.PositionComponent{X: 0, Y: 5})
	if bullet := consumeStormBullet(t, tick()); bullet.VelX >= 0 {
		t.Fatalf("left-facing bullet velocity = (%f, %f), want negative X", bullet.VelX, bullet.VelY)
	}

	w.DestroyEntity(first)
	tick()
	if mount.AimX != 35 || mount.AimY != 5 {
		t.Fatalf("replacement aim = (%d, %d), want cursor %d at (35, 5)", mount.AimX, mount.AimY, second)
	}
}

// TestAStunHoldsAnAttackAndItsTurret: a stun suspends the circle's machine, so a
// burst keeps the time it has left and its turret, disarmed, fires nothing until
// the stun ends
func TestAStunHoldsAnAttackAndItsTurret(t *testing.T) {
	w, _, _ := testCursorWorld(t)
	storm := ready(NewStormSystem(w)).(*StormSystem)
	mounts := ready(NewMountSystem(w)).(*MountSystem)
	timers := ready(NewTimerSystem(w))
	stormComp, circleComp := openingCircle(storm, component.StormCircleRed, parameter.StormZMid-1)
	circle := stormComp.Circles[component.StormCircleRed]
	mount, _ := w.Components.Mount.GetPtr(circle)
	combat, _ := w.Components.Combat.GetPtr(circle)
	tick := func() []event.GameEvent { return redTick(w, storm, mounts, timers, stormComp) }

	for range 3 {
		tick()
	}
	held := circleComp.Machine
	combat.Status[component.StatusStun] = component.Status{Remaining: parameter.PulseStunDuration}
	for range 10 {
		if events := tick(); len(events) != 0 || mount.Armed || circleComp.Machine != held {
			t.Fatalf("stunned: events = %#v armed = %v machine = %+v, want nothing fired from %+v", events, mount.Armed, circleComp.Machine, held)
		}
	}

	combat.Status[component.StatusStun] = component.Status{}
	consumeStormBullet(t, tick())
	if !mount.Armed || circleComp.Machine.Elapsed != held.Elapsed+parameter.GameUpdateInterval {
		t.Fatalf("after the stun: armed = %v elapsed = %v, want the burst going on from %v", mount.Armed, circleComp.Machine.Elapsed, held.Elapsed)
	}
}

// TestTheGreenAttacksAsOnePulseHeldWithIt: the storm arms its green circle's
// disruptor for each attack, which fires one Shared pulse riding the circle and
// striking every tick of the attack; a stun holds the attack and the pulse alike,
// the pulse ends with the attack, and the next attack fires the next one
func TestTheGreenAttacksAsOnePulseHeldWithIt(t *testing.T) {
	w, first, _ := testCursorWorld(t)
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	storm := ready(NewStormSystem(w)).(*StormSystem)
	mounts := ready(NewMountSystem(w)).(*MountSystem)
	pulses := ready(NewPulseSystem(w)).(*PulseSystem)
	timers := ready(NewTimerSystem(w))
	stormComp, _ := openingCircle(storm, component.StormCircleGreen, parameter.StormZMid-1)
	circle := stormComp.Circles[component.StormCircleGreen]
	combat, _ := w.Components.Combat.GetPtr(circle)
	tick := func() (strikes int) {
		timers.Update()
		storm.updateCircleAttacks(stormComp, parameter.GameUpdateInterval)
		mounts.Update()
		pulses.Update()
		for _, ev := range w.Resources.Event.Queue.Consume() {
			if p, ok := ev.Payload.(*event.HeatAddRequestPayload); ok && p.Entity == first {
				strikes++
			}
		}
		return strikes
	}

	strikes := 0
	for range 5 {
		strikes += tick()
	}
	live := w.Components.Pulse.GetAllEntities()
	if len(live) != 1 || live[0].Domain() != core.DomainShared || strikes != 5 {
		t.Fatalf("pulses %v after %d strikes, want one Shared pulse striking each tick", live, strikes)
	}
	fired := live[0]
	pulse, _ := w.Components.Pulse.GetPtr(fired)
	if pulse.Anchor != circle || pulse.Style != component.PulseGlow {
		t.Fatalf("pulse = %#v, want a glow riding circle %d", pulse, circle)
	}

	held := pulse.Elapsed
	combat.Status[component.StatusStun] = component.Status{Remaining: parameter.PulseStunDuration}
	for range 10 {
		if n := tick(); n != 0 || pulse.Elapsed != held {
			t.Fatalf("stunned: %d strikes, elapsed %v, want the pulse held at %v", n, pulse.Elapsed, held)
		}
	}
	combat.Status[component.StatusStun] = component.Status{}

	attack := int(parameter.StormGreenRepeatInterval / parameter.StormGreenHitInterval)
	for range 2 * attack {
		if !w.Components.Pulse.HasEntity(fired) {
			break
		}
		strikes += tick()
	}
	if w.Components.Pulse.HasEntity(fired) || strikes != attack {
		t.Fatalf("%d strikes over the attack, want %d and the pulse ended with it", strikes, attack)
	}
	for range 2 * attack {
		if n := tick(); w.Components.Pulse.CountEntities() > 0 {
			break
		} else if n != 0 {
			t.Fatalf("%d strikes between attacks", n)
		}
	}
	if next := w.Components.Pulse.Entities(); len(next) != 1 || next[0] == fired {
		t.Fatalf("pulses %v at the next attack, want a new one", next)
	}
}

// TestACircleWithNoCursorKeepsItsOutputsCurrent: with no cursor to attack the
// machine holds, its cooldown frozen, while IsInvulnerable follows the circle's
// depth and its attack on every step
func TestACircleWithNoCursorKeepsItsOutputsCurrent(t *testing.T) {
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	storm := ready(NewStormSystem(w)).(*StormSystem)
	stormComp, circleComp := openingCircle(storm, component.StormCircleGreen, parameter.StormZMid+1)
	held := circleComp.Machine

	for _, z := range []float64{parameter.StormZMid + 1, parameter.StormZMid - 1, parameter.StormZMid + 1} {
		circleComp.Pos3D.Z = z
		storm.updateCircleAttacks(stormComp, parameter.GameUpdateInterval)
		if circleComp.IsInvulnerable != (z >= parameter.StormZMid) || circleComp.Machine != held {
			t.Fatalf("z %.1f: invulnerable = %v machine = %+v, want the depth's answer and %+v", z, circleComp.IsInvulnerable, circleComp.Machine, held)
		}
	}

	// An attack leaves the circle open to hits whatever its depth
	circleComp.Machine = machine.Instance[component.StormCircleState]{State: component.StormCircleActive, Duration: parameter.StormGreenRepeatInterval}
	storm.updateCircleAttacks(stormComp, parameter.GameUpdateInterval)
	if circleComp.IsInvulnerable {
		t.Fatal("a concave circle mid-attack reads invulnerable")
	}
}

// TestAnExpiredCooldownWaitsForTheConvex: a circle attacks only from the convex, so
// a cooldown that runs out while it is concave holds until it turns
func TestAnExpiredCooldownWaitsForTheConvex(t *testing.T) {
	w, _, _ := testCursorWorld(t)
	storm := ready(NewStormSystem(w)).(*StormSystem)
	stormComp, circleComp := openingCircle(storm, component.StormCircleGreen, parameter.StormZMid+1)

	for range 3 {
		storm.updateCircleAttacks(stormComp, parameter.GameUpdateInterval)
		if circleComp.Machine.State != component.StormCircleCooldown || !circleComp.IsInvulnerable {
			t.Fatalf("concave: machine %+v invulnerable %v, want the cooldown held", circleComp.Machine, circleComp.IsInvulnerable)
		}
	}
	circleComp.Pos3D.Z = parameter.StormZMid - 1
	storm.updateCircleAttacks(stormComp, parameter.GameUpdateInterval)
	if circleComp.Machine.State != component.StormCircleActive {
		t.Fatalf("convex: machine %+v, want the attack open", circleComp.Machine)
	}
}

// TestTheBlueCueMaterializesOnceAnAttack: the blue finds its landing as its attack
// opens and materializes a swarm onto it at 800 ‰ of the attack, once an attack
// however many ticks follow; an attack that found no landing materializes nothing
func TestTheBlueCueMaterializesOnceAnAttack(t *testing.T) {
	materializes := func(walled bool) []int {
		w, _, _ := testCursorWorld(t)
		if walled {
			for y := range 24 {
				for x := range 40 {
					spawnWall(w, x, y)
				}
			}
		}
		storm := ready(NewStormSystem(w)).(*StormSystem)
		stormComp, _ := openingCircle(storm, component.StormCircleBlue, parameter.StormZMid-1)
		var ticks []int
		for tick := range 250 {
			storm.updateCircleAttacks(stormComp, parameter.GameUpdateInterval)
			for _, ev := range w.Resources.Event.Queue.Consume() {
				if ev.Type == event.EventMaterializeRequest {
					ticks = append(ticks, tick)
				}
			}
		}
		return ticks
	}

	// Attacks open on ticks 0 and 150 (2.5 s, then the 5 s cooldown); each cue is
	// 2 s in
	if got := materializes(false); !slices.Equal(got, []int{40, 190}) {
		t.Fatalf("materializes on ticks %v, want 40 and 190", got)
	}
	if got := materializes(true); len(got) != 0 {
		t.Fatalf("materializes on ticks %v with no landing anywhere, want none", got)
	}
}

// TestStormDrawsBeforeItReadsLivePositions is D-8 for the storm's conditional draws.
// Spawn placement sits behind a wall search that abandons the whole storm, and a
// blue attack's landing behind one that may find no room, so a draw behind either
// would leave the stream at a different position on each instance.
func TestStormDrawsBeforeItReadsLivePositions(t *testing.T) {
	draws := func(blocked bool) [2]uint64 {
		w, _, _ := testCursorWorld(t)
		storm := ready(NewStormSystem(w)).(*StormSystem)
		if blocked {
			for y := range 24 {
				for x := range 40 {
					spawnWall(w, x, y)
				}
			}
		}
		storm.spawnStorm(w.Resources.Config.MapWidth/2, w.Resources.Config.MapHeight/2)
		spawned := storm.rng.State()
		stormComp, _ := openingCircle(storm, component.StormCircleBlue, parameter.StormZMid-1)
		storm.updateCircleAttacks(stormComp, parameter.GameUpdateInterval)
		return [2]uint64{spawned, storm.rng.State()}
	}
	if open, walled := draws(false), draws(true); open != walled {
		t.Fatalf("streams after the spawn and the landing = %#x with room, %#x with none", open, walled)
	}
}

// TestTheBlueSwarmLandsAsItsMaterializeEnds: the swarm a blue attack materializes
// in rides its materialize, a Shared entity naming the species, and stands on the
// landing the tick the materialize, and so its visual, ends: the attack opens on
// tick 0, the materialize on 40 (2 s). Its land request is Shared, every instance
// landing its own copy.
func TestTheBlueSwarmLandsAsItsMaterializeEnds(t *testing.T) {
	w, _, _ := testCursorWorld(t)
	storm := ready(NewStormSystem(w)).(*StormSystem)
	b := newMaterializeWorld(w, storm, ready(NewSwarmSystem(w)))
	stormComp, circle := openingCircle(storm, component.StormCircleBlue, parameter.StormZMid-1)

	for tick := range 40 + materializeTicks() + 1 {
		storm.updateCircleAttacks(stormComp, parameter.GameUpdateInterval)
		b.tick()
		materializes, swarms := w.Components.Materialize.Entities(), w.Components.Swarm.Entities()
		switch {
		case tick < 40:
			if len(materializes) != 0 || len(swarms) != 0 {
				t.Fatalf("tick %d: %d materializes and %d swarms before the cue", tick, len(materializes), len(swarms))
			}
		case tick < 40+materializeTicks():
			if len(materializes) != 1 || len(swarms) != 0 {
				t.Fatalf("tick %d: %d materializes and %d swarms while the materialize flies, want the materialize alone", tick, len(materializes), len(swarms))
			}
			if materialize, _ := w.Components.Materialize.GetComponent(materializes[0]); materializes[0].Domain() != core.DomainShared || materialize.Species != component.SpeciesSwarm {
				t.Fatalf("tick %d: the materialize is %v naming %d, want a Shared one naming the swarm", tick, materializes[0], materialize.Species)
			}
		default:
			requests := b.landings(component.SpeciesSwarm, 0)
			if len(materializes) != 0 || len(swarms) != 1 || len(requests) != 1 || requests[0].Domain != core.DomainShared {
				t.Fatalf("tick %d: %d materializes, %d swarms and requests %+v as the materialize ended, want one Shared request and its swarm", tick, len(materializes), len(swarms), requests)
			}
			if pos, _ := w.Positions.GetPosition(swarms[0]); pos.X != circle.AttackTargetX || pos.Y != circle.AttackTargetY {
				t.Fatalf("the swarm stands at (%d, %d), want the landing (%d, %d)", pos.X, pos.Y, circle.AttackTargetX, circle.AttackTargetY)
			}
		}
	}
}

// TestAStormsEndEndsItsMaterializes: a materialize in flight is a swarm the storm
// has yet to land, so the storm's end ends it and it lands nothing. A fusion's
// player-domain materialize and a Shared one naming no species are not the
// storm's: both fly on, the fusion's landing its swarm and the other nothing.
func TestAStormsEndEndsItsMaterializes(t *testing.T) {
	w, _, _ := testCursorWorld(t)
	storm := ready(NewStormSystem(w)).(*StormSystem)
	b := newMaterializeWorld(w, storm, ready(NewSwarmSystem(w)))
	storm.spawnStorm(w.Resources.Config.MapWidth/2, w.Resources.Config.MapHeight/2)
	if storm.rootEntity == 0 {
		t.Fatal("no storm spawned")
	}
	storm.materializeIn(&circleCtx{circle: &component.StormCircleComponent{LandingFound: true, AttackTargetX: 20, AttackTargetY: 12}})
	others := []event.GameEvent{
		{Type: event.EventMaterializeRequest, Domain: core.DomainPlayer, Payload: &event.MaterializeRequestPayload{
			X: 4, Y: 16, Type: component.SpawnTypeSwarm, Species: component.SpeciesSwarm}},
		{Type: event.EventMaterializeRequest, Domain: core.DomainShared, Payload: &event.MaterializeRequestPayload{
			X: 30, Y: 16, Footprint: component.Footprints[component.SpeciesSwarm], Type: component.SpawnTypeSwarm}},
	}
	b.deliver(append(w.Resources.Event.Queue.Consume(), others...)...)
	b.tick()

	b.deliver(event.GameEvent{Type: event.EventStormCancelRequest})
	if n := w.Components.Materialize.CountEntities(); n != len(others) {
		t.Fatalf("%d materializes after the storm's end, want the %d not its own", n, len(others))
	}
	for range materializeTicks() {
		b.tick()
	}
	lands := b.landings(component.SpeciesSwarm, 0)
	if len(lands) != 1 || lands[0].Domain != core.DomainPlayer || w.Components.Swarm.CountEntities() != 1 {
		t.Fatalf("land requests %+v landed %d swarms after the storm ended, want the fusion's alone", lands, w.Components.Swarm.CountEntities())
	}
}
