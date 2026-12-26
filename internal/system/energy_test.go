package system

import (
	"math"
	"testing"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
)

func TestEnergyRewardKeepsPolarityUntilDrainReachesZero(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	s := ready(NewEnergySystem(w)).(*EnergySystem)
	energy, _ := w.Components.Energy.GetPtr(cursor)

	energy.Current = -1000
	s.addEnergy(cursor, parameter.LootEnergyRewardValue, false, component.EnergyDeltaReward)
	if got, want := energy.Current, int64(-1000-parameter.LootEnergyRewardValue); got != want {
		t.Fatalf("negative reward = %d, want %d", got, want)
	}

	energy.Current = -50
	s.addEnergy(cursor, 100, false, component.EnergyDeltaPassive)
	if energy.Current != 0 {
		t.Fatalf("drained energy = %d, want zero", energy.Current)
	}
	s.addEnergy(cursor, parameter.LootEnergyRewardValue, false, component.EnergyDeltaReward)
	if got, want := energy.Current, int64(parameter.LootEnergyRewardValue); got != want {
		t.Fatalf("reward after zero = %d, want %d", got, want)
	}
}

// TestChainedEnergyDrainZapsBetweenOwnerAndTarget pins the geometry a tracer hit
// produces: the chain is authored by the cursor, so the zap spans cursor to
// species instead of collapsing onto the projectile's impact cell, and names the
// cursor, so it follows the cell the cursor is drawn at.
func TestChainedEnergyDrainZapsBetweenOwnerAndTarget(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	combat := ready(NewCombatSystem(w)).(*CombatSystem)

	target := w.CreateEntity(core.DomainShared)
	w.Positions.SetPosition(target, component.PositionComponent{X: 10, Y: 5})
	w.Components.Combat.SetComponent(target, component.CombatComponent{
		OwnerEntity: target, CombatEntityType: component.CombatEntityDrain, HitPoints: 100,
	})

	// The impact cell a tracer reports: the species cell, not the cursor's.
	combat.HandleEvent(event.GameEvent{
		Type: event.EventCombatAttackDirectRequest,
		Payload: &event.CombatAttackDirectRequestPayload{
			AttackType:   component.CombatAttackTracer,
			OwnerEntity:  cursor,
			OriginEntity: cursor,
			TargetEntity: target,
			HitEntity:    target,
			HasOrigin:    true,
			OriginX:      10,
			OriginY:      5,
		},
	})

	var chain *event.CombatAttackDirectRequestPayload
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if p, ok := ev.Payload.(*event.CombatAttackDirectRequestPayload); ok &&
			p.AttackType == component.CombatAttackLightning {
			chain = p
		}
	}
	if chain == nil {
		t.Fatal("projectile hit produced no chained lightning attack")
	}
	combat.HandleEvent(event.GameEvent{Type: event.EventCombatAttackDirectRequest, Payload: chain})

	cursorPos, _ := w.Positions.GetPosition(cursor)
	for _, ev := range w.Resources.Event.Queue.Consume() {
		p, ok := ev.Payload.(*event.LightningSpawnRequestPayload)
		if !ok {
			continue
		}
		if p.OriginEntity != cursor || p.OriginX != cursorPos.X || p.OriginY != cursorPos.Y || p.TargetEntity != target {
			t.Fatalf("zap = entity %d (%d,%d)->entity %d, want cursor %d (%d,%d)->species %d",
				p.OriginEntity, p.OriginX, p.OriginY, p.TargetEntity, cursor, cursorPos.X, cursorPos.Y, target)
		}
		lightning := ready(NewLightningSystem(w)).(*LightningSystem)
		lightning.HandleEvent(ev)
		tick := newTimerTick(w)
		tick.open()
		lightning.Update()
		if timer, ok := w.Components.Timer.GetPtr(lightningEntity(w)); !ok || timer.Expired(component.TimerLifetime) {
			t.Fatal("a zap settled before a driven tick disappeared before presentation")
		}
		tick.open()
		lightning.Update()
		if timer, ok := w.Components.Timer.GetPtr(lightningEntity(w)); !ok || !timer.Expired(component.TimerLifetime) {
			t.Fatal("a transient zap outlived its duration")
		}
		tick.open()
		if w.Components.Lightning.CountEntities() != 0 {
			t.Fatal("an expired zap outlived the settle that closes its tick")
		}
		return
	}
	t.Fatal("energy drain spawned no zap")
}

// TestARodDrawsItsBoltAsItFires: the bolt leaves from the emitter it names, which
// the renderer follows, when the rod fires; the hit it sends lands a playout lead
// later on a guest and pays the drain without drawing a second bolt.
func TestARodDrawsItsBoltAsItFires(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	weapon := ready(NewWeaponSystem(w)).(*WeaponSystem)
	combat := ready(NewCombatSystem(w)).(*CombatSystem)
	orb := w.CreateEntity(core.DomainPlayer)
	w.Positions.SetPosition(orb, component.PositionComponent{X: 7, Y: 5})
	target := capTarget(w, 12, 5)

	weapon.fireLightning(cursor, orb, 7, 5, component.CombatAttackLightning,
		[]TargetAssignment{{Target: target, Hit: target}}, 0)
	var hit *event.CombatAttackDirectRequestPayload
	bolts := 0
	for _, ev := range w.Resources.Event.Queue.Consume() {
		switch p := ev.Payload.(type) {
		case *event.CombatAttackDirectRequestPayload:
			hit = p
		case *event.LightningSpawnRequestPayload:
			bolts++
			if p.OriginEntity != orb || p.TargetEntity != target {
				t.Fatalf("bolt = entity %d->%d, want orb %d->target %d", p.OriginEntity, p.TargetEntity, orb, target)
			}
		}
	}
	if hit == nil || bolts != 1 {
		t.Fatalf("fire pushed hit %v and %d bolts, want a hit and one bolt", hit != nil, bolts)
	}

	combat.HandleEvent(event.GameEvent{Type: event.EventCombatAttackDirectRequest, Payload: hit})
	paid := false
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if ev.Type == event.EventLightningSpawnRequest {
			t.Fatal("the rod's hit drew a second bolt")
		}
		paid = paid || ev.Type == event.EventEnergyAddRequest
	}
	if !paid {
		t.Fatal("the rod's hit paid no drain")
	}
}

// TestASteppedShieldsEnergyOnlyRunsDown: a shield with a step takes the color of the
// steps of energy it holds, asks no passive drain where a plain one does, and takes
// no reward
func TestASteppedShieldsEnergyOnlyRunsDown(t *testing.T) {
	w, stepped, plain := testCursorWorld(t)
	shields, energies := ready(NewShieldSystem(w)).(*ShieldSystem), ready(NewEnergySystem(w)).(*EnergySystem)
	const step = 600
	for _, cursor := range []core.Entity{stepped, plain} {
		energy, _ := w.Components.Energy.GetPtr(cursor)
		shield, _ := w.Components.Shield.GetPtr(cursor)
		energy.Current, shield.Active = 5*step+step/2, true
	}
	shield, _ := w.Components.Shield.GetPtr(stepped)
	shield.Step = step

	now := engine.SimTime(0, parameter.GameUpdateInterval)
	w.Resources.Time.Update(now, now, 2*parameter.ShieldPassiveDrainInterval)
	shields.Update()
	var drained []core.Entity
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if p, ok := ev.Payload.(*event.EnergyAddPayload); ok && p.Type == component.EnergyDeltaPassive {
			drained = append(drained, p.Entity)
		}
	}
	if len(drained) != 1 || drained[0] != plain {
		t.Fatalf("passive drain asked of %v, want the plain shield's cursor %d alone", drained, plain)
	}
	if shield.Color != visual.ShieldRamp[5] {
		t.Fatalf("five and a half steps of energy color the shield %v, want the ramp's sixth %v", shield.Color, visual.ShieldRamp[5])
	}

	energies.addEnergy(stepped, 100*step, false, component.EnergyDeltaReward)
	if energy, _ := w.Components.Energy.GetPtr(stepped); energy.Current != 5*step+step/2 {
		t.Fatalf("a reward leaves a stepped shield %d, want the %d it held", energy.Current, 5*step+step/2)
	}
}

// TestABoltStandsOnCellsAComponentMayHold: a bolt asked for or moved further off than
// any cell a component holds stands at the nearest, and one of no color there is stays out
func TestABoltStandsOnCellsAComponentMayHold(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	bolts := ready(NewLightningSystem(w)).(*LightningSystem)
	spawn := func(c component.LightningColorType) {
		bolts.HandleEvent(event.GameEvent{Type: event.EventLightningSpawnRequest, Payload: &event.LightningSpawnRequestPayload{
			Owner: cursor, OriginX: math.MinInt, OriginY: 5, TargetX: math.MaxInt, TargetY: component.CellMax + 1, ColorType: c}})
	}
	if spawn(component.LightningPurple + 1); w.Components.Lightning.CountEntities() != 0 {
		t.Fatal("a bolt of no color stands")
	}
	spawn(component.LightningPurple)
	bolt, ok := w.Components.Lightning.GetPtr(w.Components.Lightning.Entities()[0])
	if !ok || bolt.OriginX != component.CellMin || bolt.OriginY != 5 || bolt.TargetX != component.CellMax || bolt.TargetY != component.CellMax {
		t.Fatalf("the bolt runs %+v", bolt)
	}
	bolts.HandleEvent(event.GameEvent{Type: event.EventLightningUpdateRequest, Payload: &event.LightningUpdateRequestPayload{
		Owner: cursor, TargetX: 7, TargetY: math.MinInt}})
	if bolt.TargetX != 7 || bolt.TargetY != component.CellMin {
		t.Fatalf("moved, the bolt runs to %d,%d", bolt.TargetX, bolt.TargetY)
	}
}

// TestAShieldShowsTheLeastEnergyAsTheMost: a stepped shield is colored by how much
// energy it holds of either sign, down to the least a count goes
func TestAShieldShowsTheLeastEnergyAsTheMost(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	shields := ready(NewShieldSystem(w)).(*ShieldSystem)
	shield, _ := w.Components.Shield.GetPtr(cursor)
	shield.Active, shield.Step = true, 1
	for _, energy := range []int64{math.MinInt64, -math.MaxInt64, math.MaxInt64} {
		w.Components.Energy.SetComponent(cursor, component.EnergyComponent{Current: energy})
		shield.Color = color.RGB{}
		if shields.Update(); shield.Color != visual.ShieldRamp[len(visual.ShieldRamp)-1] {
			t.Errorf("a shield of %d energy shows %v, want the ramp's last", energy, shield.Color)
		}
	}
}

// TestAnEmberRequestPutsOutTheEmberABurstLit: heat filling its overheat bursts and
// lights the ember, and an ember request puts it out with the heat where it stood
func TestAnEmberRequestPutsOutTheEmberABurstLit(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	heats := ready(NewHeatSystem(w)).(*HeatSystem)
	add := func(delta int) {
		heats.HandleEvent(event.GameEvent{Type: event.EventHeatAddRequest, Payload: &event.HeatAddRequestPayload{Entity: cursor, Delta: delta}})
	}
	add(parameter.HeatMax + parameter.HeatMaxOverheat)
	heat, _ := w.Components.Heat.GetPtr(cursor)
	if !heat.EmberActive || countEvents(w.Resources.Event.Queue.Consume(), event.EventHeatBurst) != 1 {
		t.Fatal("heat filling its overheat did not burst and light the ember")
	}
	heats.HandleEvent(event.GameEvent{Type: event.EventHeatEmberRequest, Payload: &event.HeatEmberRequestPayload{Entity: cursor}})
	now := engine.SimTime(0, parameter.GameUpdateInterval)
	w.Resources.Time.Update(now, now, 4*parameter.EmberDecayInterval)
	heats.Update()
	if heat.EmberActive || heat.Current != parameter.HeatMax {
		t.Fatalf("after the request the ember burns %t over %d heat, want it out over %d", heat.EmberActive, heat.Current, parameter.HeatMax)
	}
}
