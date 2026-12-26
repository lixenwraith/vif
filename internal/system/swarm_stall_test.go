package system

import (
	"math"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vif/pkg/machine"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
	"github.com/lixenwraith/vmath/physics"
)

// newStalledSwarm builds one chasing swarm in a world with no resolvable target,
// which the lock's probe refuses. Its chase is about to expire, so the first
// update tries the lock.
func newStalledSwarm(t *testing.T) (*engine.World, *SwarmSystem, core.Entity) {
	t.Helper()
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 80, 40, engine.NewManualClock())
	s := ready(NewSwarmSystem(w)).(*SwarmSystem)
	s.enabled = true

	header := w.CreateEntity(core.DomainShared)
	w.Positions.SetPosition(header, component.PositionComponent{X: 20, Y: 10})
	w.Components.Kinetic.SetComponent(header, component.KineticComponent{
		Kinetic: physics.Kinetic{PreciseX: 20.5, PreciseY: 10.5},
	})
	w.Components.Combat.SetComponent(header, component.CombatComponent{
		HitPoints:        100,
		CombatEntityType: component.CombatEntitySwarm,
	})
	w.Components.Swarm.SetComponent(header, component.SwarmComponent{
		Machine: aboutToExpire(component.SwarmStateChase, parameter.SwarmChargeInterval),
	})
	w.Components.Header.SetComponent(header, component.HeaderComponent{
		Behavior: component.BehaviorSwarm,
		Type:     component.CompositeTypeUnit,
	})

	// Target group 0 is left empty on purpose: resolveBaseTarget answers false,
	// which is exactly what the lock's probe refuses.
	if w.Resources.Target == nil {
		w.Resources.Target = &engine.TargetResource{}
	}
	w.Resources.Target.SetGroup(0, engine.TargetGroupState{})
	return w, s, header
}

// aboutToExpire is an entry of state s whose duration d runs out on the next step
func aboutToExpire[S ~uint8](s S, d time.Duration) machine.Instance[S] {
	return machine.Instance[S]{State: s, Elapsed: d - time.Nanosecond, Duration: d}
}

func stepSwarm(w *engine.World, s *SwarmSystem) {
	w.Resources.Time.Update(engine.SimTime(0, parameter.GameUpdateInterval),
		engine.SimTime(0, parameter.GameUpdateInterval), parameter.GameUpdateInterval)
	s.Update()
}

// TestSwarmKeepsIntegratingWhenLockCannotResolve: when no lock target resolves,
// Chase re-arms and keeps homing and integrating. An early return on every tick
// would park the swarm inside a shield that strikes and knocks it back without
// damage, with nothing turning that velocity into movement.
func TestSwarmKeepsIntegratingWhenLockCannotResolve(t *testing.T) {
	w, s, header := newStalledSwarm(t)

	// A knockback of the kind the shield applies: velocity only. Integration is
	// what has to turn it into movement.
	kin, _ := w.Components.Kinetic.GetPtr(header)
	kin.VelX, kin.VelY = 12, 0

	start, _ := w.Positions.GetPosition(header)
	for range 20 {
		stepSwarm(w, s)
	}

	end, ok := w.Positions.GetPosition(header)
	if !ok {
		t.Fatal("swarm lost its position")
	}
	if end.X == start.X && end.Y == start.Y {
		t.Fatalf("swarm never moved from (%d,%d) in 20 ticks while carrying velocity; "+
			"a failed lock entry froze its integrator", start.X, start.Y)
	}

	if stalls := w.Resources.Status.Ints.Get("swarm.transition_stalls").Load(); stalls == 0 {
		t.Fatal("a refused lock entry was not counted; the condition is invisible in a session log")
	}
}

// TestAChargesLastSliverAsksNoMoreThanItsBodyMay: a tick that does not divide a charge
// leaves nanoseconds of it, in which what a wind carried the body off is still to be flown.
// It lands by its cell all the same, and one left far short flies no faster than its row says.
func TestAChargesLastSliverAsksNoMoreThanItsBodyMay(t *testing.T) {
	const tick = 10 * time.Millisecond
	for _, tc := range []struct{ short, lands float64 }{{0.4, 4}, {150, 500}} {
		w, s, header := newStalledSwarm(t)
		w.SetupMap(position.MaxWidth, 40, false, false, false)
		sw, _ := w.Components.Swarm.GetPtr(header)
		k, _ := w.Components.Kinetic.GetPtr(header)
		sw.Machine = machine.Instance[component.SwarmState]{State: component.SwarmStateCharge,
			Duration: parameter.SwarmChargeDuration, Elapsed: parameter.SwarmChargeDuration - tick - 8}
		sw.ChargeTargetX, sw.ChargeTargetY = k.PreciseX+tc.short, k.PreciseY
		w.Resources.Time.Update(engine.SimTime(0, tick), engine.SimTime(0, tick), tick)
		s.Update()
		if off := math.Abs(k.PreciseX - sw.ChargeTargetX); off > tc.lands {
			t.Errorf("%g columns short with nanoseconds left, a charge lands %g from its cell, want %g at most", tc.short, off, tc.lands)
		}
		if speed := math.Hypot(k.VelX, k.VelY); speed > bodySpeedMax*(1+1e-9) {
			t.Errorf("%g columns short with nanoseconds left, a charge flies at %g, want %g at most", tc.short, speed, bodySpeedMax)
		}
	}
}

// TestAStunnedSwarmStillDies: the hit-point check runs ahead of the step and a
// stunned swarm still counts as active, so a swarm held in stun can neither
// outlive zero hit points nor drop out of swarm.count.
func TestAStunnedSwarmStillDies(t *testing.T) {
	w, s, header := newStalledSwarm(t)

	combat, _ := w.Components.Combat.GetPtr(header)
	combat.Status[component.StatusStun].Remaining = parameter.PulseStunDuration

	// A stun suspends movement, not membership: swarm.count and combat.live.swarm
	// disagreeing is what named this defect in the session log.
	stepSwarm(w, s)
	if n := w.Resources.Status.Ints.Get("swarm.count").Load(); n != 1 {
		t.Fatalf("swarm.count = %d while stunned, want 1", n)
	}

	combat.HitPoints = 0
	w.Resources.Event.Queue.Consume()
	stepSwarm(w, s)

	killed, destroyed := false, false
	for _, ev := range w.Resources.Event.Queue.Consume() {
		switch ev.Type {
		case event.EventSpeciesKilled:
			killed = true
		case event.EventCompositeDestroyRequest:
			destroyed = true
		}
	}
	if !killed || !destroyed {
		t.Fatalf("stunned swarm at zero hit points: killed=%v destroyed=%v, want both",
			killed, destroyed)
	}
}

// TestAStunIsNotRefreshedWhileItRuns: the window belongs to the target, so a
// later hit — the other participant's included — cannot extend it.
func TestAStunIsNotRefreshedWhileItRuns(t *testing.T) {
	w, _, header := newStalledSwarm(t)
	combat := ready(NewCombatSystem(w)).(*CombatSystem)

	c, _ := w.Components.Combat.GetPtr(header)
	pulse := profile.Attack(component.CombatAttackPulse, component.CombatEntityCursor, component.CombatEntitySwarm)
	if !combat.applyStatus(header, header, c, nil, false, pulse, 0) {
		t.Fatal("the first stun was refused")
	}
	c.Status[component.StatusStun].Remaining -= parameter.GameUpdateInterval
	held := c.Status[component.StatusStun].Remaining

	if combat.applyStatus(header, header, c, nil, false, pulse, 0) {
		t.Fatal("a second stun was applied while one was running")
	}
	if c.Status[component.StatusStun].Remaining != held {
		t.Fatalf("stun = %v, want %v: a refused stun still moved the timer",
			c.Status[component.StatusStun].Remaining, held)
	}
}

// TestSwarmLeavesLockWhenChargeCannotResolve pins the other half. Lock freezes the
// swarm in place and holds IsEnraged, which is one of the two gates that make the
// shield's ejection a no-op, so a lock that cannot reach charge must not be held.
func TestSwarmLeavesLockWhenChargeCannotResolve(t *testing.T) {
	w, s, header := newStalledSwarm(t)

	// A lock about to expire with no position, which refuses both the charge and
	// the teleport
	w.Components.Swarm.SetComponent(header, component.SwarmComponent{
		Machine: aboutToExpire(component.SwarmStateLock, parameter.SwarmLockDuration),
	})
	w.Positions.RemoveEntity(header, false)

	for range 10 {
		stepSwarm(w, s)
	}

	sw, ok := w.Components.Swarm.GetComponent(header)
	if !ok {
		t.Fatal("swarm component vanished")
	}
	if sw.Machine.State == component.SwarmStateLock {
		t.Fatal("swarm held in lock with an expired timer: frozen, enraged, and " +
			"immune to the shield that is supposed to eject it")
	}

	combat, _ := w.Components.Combat.GetComponent(header)
	if combat.IsEnraged && sw.Machine.State == component.SwarmStateLock {
		t.Fatal("swarm latched enraged in a state it cannot leave")
	}
}

// TestSwarmLifetimeDespawnsTheWholeComposite: an expired lifetime ends the swarm
// through the composite, as the charge limit does, so its members go with the
// header; a lifetime ending the header alone left them behind. A stunned swarm
// still expires.
func TestSwarmLifetimeDespawnsTheWholeComposite(t *testing.T) {
	w, s, header := newStalledSwarm(t)
	combat, _ := w.Components.Combat.GetPtr(header)
	combat.Status[component.StatusStun].Remaining = time.Second
	timers := ready(NewTimerSystem(w))
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	armTimer(w, header, component.TimerDeadline, parameter.GameUpdateInterval)

	timers.Update()
	s.Update()
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if p, ok := ev.Payload.(*event.CompositeDestroyRequestPayload); ok && p.HeaderEntity == header {
			return
		}
	}
	t.Fatal("an expired swarm lifetime did not despawn its composite")
}

// TestAStunSendsAnAttackBackToTheChaseWithTheWholeInterval: a stun in any attack
// state returns the swarm to the chase with the whole interval, where one in the
// chase freezes what is left of it. Nothing moves while it holds, a teleport
// included: its landing belongs to its timeout, not to the edge the stun takes.
func TestAStunSendsAnAttackBackToTheChaseWithTheWholeInterval(t *testing.T) {
	for _, entry := range []struct {
		name     string
		state    component.SwarmState
		duration time.Duration
	}{
		{"chase", component.SwarmStateChase, parameter.SwarmChargeInterval},
		{"lock", component.SwarmStateLock, parameter.SwarmLockDuration},
		{"charge", component.SwarmStateCharge, parameter.SwarmChargeDuration},
		{"teleport", component.SwarmStateTeleport, parameter.SwarmTeleportDuration},
		{"arrive", component.SwarmStateArrive, parameter.SwarmArriveDuration},
		{"decelerate", component.SwarmStateDecelerate, parameter.SwarmDecelerationDuration},
	} {
		t.Run(entry.name, func(t *testing.T) {
			w, s, header := newStalledSwarm(t)
			sw, _ := w.Components.Swarm.GetPtr(header)
			sw.Machine = machine.Instance[component.SwarmState]{
				State: entry.state, Elapsed: entry.duration / 2, Duration: entry.duration,
			}
			sw.TeleportTargetX, sw.TeleportTargetY = 40, 20
			combat, _ := w.Components.Combat.GetPtr(header)
			combat.Status[component.StatusStun] = component.Status{Remaining: parameter.PulseStunDuration}
			start, _ := w.Positions.GetPosition(header)

			want := machine.Instance[component.SwarmState]{
				State: component.SwarmStateChase, Duration: parameter.SwarmChargeInterval,
			}
			if entry.state == component.SwarmStateChase {
				want = sw.Machine
			}
			for range 3 {
				stepSwarm(w, s)
			}

			if sw.Machine != want {
				t.Fatalf("stunned %s: instance %+v, want %+v", entry.name, sw.Machine, want)
			}
			if pos, _ := w.Positions.GetPosition(header); pos != start || combat.IsEnraged {
				t.Fatalf("stunned %s: at %+v enraged %v, want still at %+v and calm",
					entry.name, pos, combat.IsEnraged, start)
			}
		})
	}
}

// TestAChargeThatMeetsAWallDeceleratesInThatStep: a charge that meets a wall, here
// the map's edge, which bounces it as a wall does, decelerates in the step it hits
// and keeps the bounce, rather than charging into the wall again on the next
func TestAChargeThatMeetsAWallDeceleratesInThatStep(t *testing.T) {
	w, s, header := newStalledSwarm(t)
	w.Positions.SetPosition(header, component.PositionComponent{X: 75, Y: 10})
	kin, _ := w.Components.Kinetic.GetPtr(header)
	kin.PreciseX, kin.PreciseY = 75.5, 10.5
	sw, _ := w.Components.Swarm.GetPtr(header)
	sw.Machine = machine.Instance[component.SwarmState]{
		State:    component.SwarmStateCharge,
		Elapsed:  parameter.SwarmChargeDuration - 2*parameter.GameUpdateInterval,
		Duration: parameter.SwarmChargeDuration,
	}
	// The last column, past the farthest cell the header reaches
	sw.ChargeTargetX, sw.ChargeTargetY = 79.5, 10.5

	stepSwarm(w, s)

	if sw.Machine.State != component.SwarmStateDecelerate || sw.Machine.Elapsed != 0 || sw.ChargesCompleted != 1 {
		t.Fatalf("after the hit: instance %+v with %d charges, want a deceleration just entered counting one",
			sw.Machine, sw.ChargesCompleted)
	}
	if kin.VelX >= 0 {
		t.Fatalf("velocity %v after the hit, want the bounce back off the edge", kin.VelX)
	}
}

// TestASwarmReachesTheMapsLastColumn: a swarm whose body stands on the map's last
// column and row is inside the bounds the integrator keeps, so a step leaves it there
// rather than reflecting it inward without the wall check a move takes
func TestASwarmReachesTheMapsLastColumn(t *testing.T) {
	w, s, header := newStalledSwarm(t)
	cfg := w.Resources.Config
	last := component.PositionComponent{X: cfg.MapWidth - parameter.SwarmWidth + parameter.SwarmHeaderOffsetX,
		Y: cfg.MapHeight - parameter.SwarmHeight + parameter.SwarmHeaderOffsetY}
	w.Positions.SetPosition(header, last)
	kin, _ := w.Components.Kinetic.GetPtr(header)
	kin.PreciseX, kin.PreciseY = float64(last.X)+0.5, float64(last.Y)+0.5
	sw, _ := w.Components.Swarm.GetPtr(header)
	sw.Machine = machine.Instance[component.SwarmState]{
		State: component.SwarmStateDecelerate, Duration: parameter.SwarmDecelerationDuration,
	}

	stepSwarm(w, s)

	if pos, _ := w.Positions.GetPosition(header); pos != last {
		t.Fatalf("at %+v after a step braking at rest, want still at %+v", pos, last)
	}
}

// rockRows lays rock over the rows [0, ceil) and [floor, 40) of the columns
// [x0, x1) of an 80-column map, leaving every other cell open
func rockRows(w *engine.World, x0, x1, ceil, floor int) {
	cols := make([]engine.RockColumn, 80)
	for x := range cols {
		cols[x] = engine.RockColumn{Floor: 40}
		if x >= x0 && x < x1 {
			cols[x] = engine.RockColumn{Ceil: ceil, Floor: floor}
		}
	}
	w.Positions.SetRock(component.WallBlockAll, 0, cols)
}

// TestATeleportArrivesBesideRockThatTookItsLanding: rock that came over the
// landing while the teleport ran never holds the swarm. The arrival stands on the
// nearest clear footprint, counted as a charge, and the chase follows it with
// the whole interval.
func TestATeleportArrivesBesideRockThatTookItsLanding(t *testing.T) {
	w, s, header := newStalledSwarm(t)
	sw, _ := w.Components.Swarm.GetPtr(header)
	sw.Machine = aboutToExpire(component.SwarmStateTeleport, parameter.SwarmTeleportDuration)
	sw.TeleportTargetX, sw.TeleportTargetY = 40, 20
	rockRows(w, 36, 46, 22, 40)

	stepSwarm(w, s)

	if sw.Machine.State != component.SwarmStateArrive || sw.ChargesCompleted != 1 {
		t.Fatalf("after the teleport: instance %+v with %d charges, want an arrival counting one",
			sw.Machine, sw.ChargesCompleted)
	}
	pos, _ := w.Positions.GetPosition(header)
	left, top := pos.X-parameter.SwarmHeaderOffsetX, pos.Y-parameter.SwarmHeaderOffsetY
	if !w.Positions.IsAreaFree(vmath.Area{X: left, Y: top, Width: parameter.SwarmWidth, Height: parameter.SwarmHeight}, component.WallBlockSpawn) {
		t.Fatalf("arrived at %+v, whose footprint holds rock", pos)
	}
	if kin, _ := w.Components.Kinetic.GetComponent(header); kin.VelX != 0 || kin.VelY != 0 ||
		kin.PreciseX != float64(pos.X)+0.5 || kin.PreciseY != float64(pos.Y)+0.5 {
		t.Fatalf("arrived at %+v with a body at (%v,%v) moving (%v,%v), want at rest on the cell",
			pos, kin.PreciseX, kin.PreciseY, kin.VelX, kin.VelY)
	}

	for range parameter.SwarmArriveDuration / parameter.GameUpdateInterval {
		stepSwarm(w, s)
	}
	want := machine.Instance[component.SwarmState]{State: component.SwarmStateChase, Duration: parameter.SwarmChargeInterval}
	if sw.Machine != want || sw.ChargesCompleted != 1 {
		t.Fatalf("after the arrival: instance %+v with %d charges, want %+v counting one", sw.Machine, sw.ChargesCompleted, want)
	}
	if stalls := w.Resources.Status.Ints.Get("swarm.transition_stalls").Load(); stalls != 0 {
		t.Fatalf("%d stalls counted for an arrival that found room", stalls)
	}
}

// TestATeleportWithNoRoomToArriveBrakesWhereItStands: with rock everywhere the
// arrival is refused, and the swarm brakes where it stood, counted as a charge
// and as a stall
func TestATeleportWithNoRoomToArriveBrakesWhereItStands(t *testing.T) {
	w, s, header := newStalledSwarm(t)
	sw, _ := w.Components.Swarm.GetPtr(header)
	sw.Machine = aboutToExpire(component.SwarmStateTeleport, parameter.SwarmTeleportDuration)
	sw.TeleportTargetX, sw.TeleportTargetY = 40, 20
	rockRows(w, 0, 80, 40, 40)
	start, _ := w.Positions.GetPosition(header)

	stepSwarm(w, s)

	if sw.Machine.State != component.SwarmStateDecelerate || sw.ChargesCompleted != 1 {
		t.Fatalf("after the teleport: instance %+v with %d charges, want a brake counting one",
			sw.Machine, sw.ChargesCompleted)
	}
	if pos, _ := w.Positions.GetPosition(header); pos != start {
		t.Fatalf("moved to %+v with no room anywhere, want still at %+v", pos, start)
	}
	if stalls := w.Resources.Status.Ints.Get("swarm.transition_stalls").Load(); stalls != 1 {
		t.Fatalf("%d stalls counted for a teleport with no room, want 1", stalls)
	}
}
