package system

import (
	"cmp"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath"
)

func testDrainInteractionWorld(
	t *testing.T,
	cursorX, cursorY, drainX, drainY int,
) (*engine.World, core.Entity, core.Entity, *DrainSystem, *CombatSystem) {
	t.Helper()

	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())

	cursors := ready(NewCursorSystem(w)).(*CursorSystem)
	cursors.HandleEvent(event.GameEvent{
		Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{
			X: cursorX, Y: cursorY, Slot: 0, Control: uint8(component.ControlLocal),
		},
	})
	cursor := w.Resources.Player.Slot(0)
	if cursor == 0 {
		t.Fatal("cursor was not created")
	}
	w.Resources.Event.Queue.Consume()

	drains := ready(NewDrainSystem(w)).(*DrainSystem)
	drains.materializeDrainAt(drainX, drainY)
	drainEntities := w.Components.Drain.Entities()
	if len(drainEntities) != 1 {
		t.Fatalf("drain count = %d, want 1", len(drainEntities))
	}
	drain := drainEntities[0]
	w.Resources.Event.Queue.Consume()

	return w, cursor, drain, drains, ready(NewCombatSystem(w)).(*CombatSystem)
}

func applyQueuedCombatArea(t *testing.T, w *engine.World, combat *CombatSystem) {
	t.Helper()

	hits := 0
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if ev.Type != event.EventCombatAttackAreaRequest {
			continue
		}
		combat.HandleEvent(ev)
		hits++
	}
	if hits != 1 {
		t.Fatalf("combat area events = %d, want 1", hits)
	}
}

func assertDrainKnockbackIntegrated(
	t *testing.T,
	w *engine.World,
	drain core.Entity,
	drains *DrainSystem,
) {
	t.Helper()

	before, ok := w.Components.Kinetic.GetComponent(drain)
	if !ok {
		t.Fatal("drain has no kinetic component")
	}
	combat, ok := w.Components.Combat.GetComponent(drain)
	if !ok || combat.RemainingKineticImmunity <= 0 {
		t.Fatalf("kinetic immunity = %v, want active knockback window", combat.RemainingKineticImmunity)
	}
	if before.VelX == 0 && before.VelY == 0 {
		t.Fatal("combat did not apply a knockback impulse")
	}
	beforePos, ok := w.Positions.GetPosition(drain)
	if !ok {
		t.Fatal("drain has no position")
	}

	beginDrainTick(t, drains)
	drains.updateDrainMovement()

	after, _ := w.Components.Kinetic.GetComponent(drain)
	if after.PreciseX == before.PreciseX && after.PreciseY == before.PreciseY {
		t.Fatal("drain did not integrate its knockback while kinetic immunity was active")
	}
	afterPos, _ := w.Positions.GetPosition(drain)
	if afterPos == beforePos {
		t.Fatalf("drain remained in cell (%d, %d) after knockback", beforePos.X, beforePos.Y)
	}
}

func TestDrainIntegratesShieldKnockbackDuringKineticImmunity(t *testing.T) {
	w, cursor, drain, drains, combat := testDrainInteractionWorld(t, 10, 10, 10, 10)

	shield := ready(NewShieldSystem(w)).(*ShieldSystem)
	shield.HandleEvent(event.GameEvent{
		Type:    event.EventShieldActivate,
		Payload: &event.ShieldActivatePayload{Entity: cursor},
	})
	beginDrainTick(t, drains)
	drains.handleDrainInteractions()
	applyQueuedCombatArea(t, w, combat)

	assertDrainKnockbackIntegrated(t, w, drain, drains)
}

func TestDrainIntegratesExplosionKnockbackDuringKineticImmunity(t *testing.T) {
	w, cursor, drain, drains, combat := testDrainInteractionWorld(t, 5, 5, 8, 5)

	// Player-domain half of a blast: the producer strikes its own domain before
	// the shared explosion request crosses, so no shared system sees the drain
	var area blastArea
	area.reset([]event.ExplosionCenterEntry{{X: 5, Y: 5}}, 4, vmath.RefAspect)
	strikePlayerTargets(w, cursor, &area, component.CombatAttackExplosion, false, 1)
	applyQueuedCombatArea(t, w, combat)

	assertDrainKnockbackIntegrated(t, w, drain, drains)
}

func TestDrainStunStillStopsKineticIntegration(t *testing.T) {
	w, _, drain, drains, _ := testDrainInteractionWorld(t, 5, 5, 10, 10)

	kinetic, _ := w.Components.Kinetic.GetPtr(drain)
	kinetic.VelX = 20
	combat, _ := w.Components.Combat.GetPtr(drain)
	combat.Status[component.StatusStun].Remaining = time.Second
	combat.RemainingKineticImmunity = parameter.CombatKineticImmunityDuration
	beforeX, beforeY := kinetic.PreciseX, kinetic.PreciseY

	beginDrainTick(t, drains)
	drains.updateDrainMovement()

	if kinetic.PreciseX != beforeX || kinetic.PreciseY != beforeY {
		t.Fatalf("stunned drain moved from (%v, %v) to (%v, %v)",
			beforeX, beforeY, kinetic.PreciseX, kinetic.PreciseY)
	}
}

func TestDrainCollisionHealsSharedSpeciesThroughCombatEvent(t *testing.T) {
	tests := []struct {
		name       string
		combatType component.CombatEntityType
		setSpecies func(*engine.World, core.Entity)
	}{
		{
			name:       "swarm",
			combatType: component.CombatEntitySwarm,
			setSpecies: func(w *engine.World, entity core.Entity) {
				w.Components.Swarm.SetComponent(entity, component.SwarmComponent{})
			},
		},
		{
			name:       "quasar",
			combatType: component.CombatEntityQuasar,
			setSpecies: func(w *engine.World, entity core.Entity) {
				w.Components.Quasar.SetComponent(entity, component.QuasarComponent{})
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, _, drain, drains, combat := testDrainInteractionWorld(t, 2, 2, 10, 10)
			drainCombat, _ := w.Components.Combat.GetPtr(drain)
			drainCombat.HitPoints = 7

			header := w.CreateEntity(core.DomainShared)
			member := w.CreateEntity(core.DomainShared)
			tc.setSpecies(w, header)
			w.Components.Header.SetComponent(header, component.HeaderComponent{
				Type: component.CompositeTypeUnit,
				MemberEntries: []component.MemberEntry{
					{Entity: member},
				},
			})
			w.Components.Member.SetComponent(member, component.MemberComponent{HeaderEntity: header})
			w.Components.Protection.SetComponent(member, component.ProtectionComponent{
				Mask: component.ProtectFromSpecies,
			})
			w.Components.Combat.SetComponent(header, component.CombatComponent{
				OwnerEntity:      header,
				CombatEntityType: tc.combatType,
				HitPoints:        11,
			})
			w.Positions.SetPosition(header, component.PositionComponent{X: 12, Y: 10})
			w.Positions.SetPosition(member, component.PositionComponent{X: 10, Y: 10})

			beginDrainTick(t, drains)
			drains.handleEntityCollisions()

			healCount := 0
			deathCount := 0
			for _, ev := range w.Resources.Event.Queue.Consume() {
				switch ev.Type {
				case event.EventCombatHealRequest:
					payload, ok := ev.Payload.(*event.CombatHealRequestPayload)
					if !ok {
						t.Fatalf("heal payload = %T, want *event.CombatHealRequestPayload", ev.Payload)
					}
					if payload.TargetEntity != header || payload.Amount != 7 {
						t.Fatalf("heal payload = %+v, want target %d amount 7", payload, header)
					}
					combat.HandleEvent(ev)
					healCount++

				case event.EventDeathBatch:
					payload, ok := ev.Payload.(*event.DeathRequestPayload)
					if !ok {
						t.Fatalf("death payload = %T, want *event.DeathRequestPayload", ev.Payload)
					}
					if len(payload.Entities) != 1 || payload.Entities[0] != drain || payload.Effect != component.DeathSilent {
						t.Fatalf("death payload = %+v, want silent death of drain %d", payload, drain)
					}
					event.ReleaseDeathRequest(payload)
					deathCount++

				case event.EventSpeciesKilled:
					t.Fatal("consumed drain must not emit a species kill event")
				}
			}

			if healCount != 1 || deathCount != 1 {
				t.Fatalf("events: heal=%d death=%d, want 1 each", healCount, deathCount)
			}
			if got, _ := w.Components.Combat.GetComponent(header); got.HitPoints != 18 {
				t.Fatalf("%s HP = %d, want 18", tc.name, got.HitPoints)
			}
			if !drains.drainCache[0].dying {
				t.Fatal("consumed drain was not marked dying")
			}
		})
	}
}

// beginDrainTick rebuilds the per-tick cache the movement and interaction passes
// iterate; Update does this at the top of every tick. The emptiness check keeps a
// missing cache from turning a negative assertion into a vacuous pass.
func beginDrainTick(t *testing.T, drains *DrainSystem) {
	t.Helper()

	drains.cacheDrainData()
	if len(drains.drainCache) == 0 {
		t.Fatal("drain cache is empty; movement and interaction passes would no-op")
	}
}

func TestDrainPopulationScalesToTenWithoutOverheat(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	drains := ready(NewDrainSystem(w)).(*DrainSystem)
	for _, tc := range []struct{ heat, want int }{
		{-1, 0}, {0, 0}, {1, 1}, {9, 1}, {10, 1}, {11, 2}, {50, 5}, {90, 9}, {91, 10}, {100, 10}, {101, 10},
	} {
		w.Components.Heat.SetComponent(cursor, component.HeatComponent{Current: tc.heat, Overheat: 99})
		if got := drains.calcTargetDrainCount(); got != tc.want {
			t.Fatalf("heat %d plus overheat: drains=%d, want %d", tc.heat, got, tc.want)
		}
	}
	w.Components.Heat.SetComponent(cursor, component.HeatComponent{Current: 100, Overheat: 99})
	drains.reconcilePopulation()
	if len(drains.pendingSpawns) != 10 {
		t.Fatalf("heat 100 queued %d drains, want 10", len(drains.pendingSpawns))
	}
	w.Resources.Game.State.SetGameTicks(uint64(parameter.DrainSpawnStaggerTicks * 10))
	drains.reconcilePopulation()
	spawns := append([]pendingDrainSpawn(nil), drains.pendingSpawns...)
	passMaterialize(w)
	for _, spawn := range spawns {
		if !spawn.materializeStarted {
			t.Fatal("due drain did not start materializing")
		}
		drains.HandleEvent(event.GameEvent{Type: event.EventMaterializeComplete,
			Payload: &event.MaterializeCompletedPayload{X: spawn.targetX, Y: spawn.targetY, Type: component.SpawnTypeDrain}})
	}
	drains.cacheDrainData()
	drains.reconcilePopulation()
	if got := drains.liveDrainCount(); got != 10 || len(drains.pendingSpawns) != 0 {
		t.Fatalf("heat 100: live=%d pending=%d, want 10/0", got, len(drains.pendingSpawns))
	}
}

// passMaterialize moves the clock on by a drain's whole materialize, as one that started
// now completes.
func passMaterialize(w *engine.World) {
	g := w.Resources.Game.State
	g.SetGameTicks(g.GetGameTicks() + uint64(component.MaterializeStyles[component.SpawnTypeDrain].Duration()/w.TickInterval()))
}

func TestDrainReconciliationRespectsHeatChangesAndPause(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	drains := ready(NewDrainSystem(w)).(*DrainSystem)
	heat, _ := w.Components.Heat.GetPtr(cursor)
	heat.Current = 1
	drains.Update()
	if len(drains.pendingSpawns) != 1 || drains.pendingSpawns[0].materializeStarted {
		t.Fatal("first heat point did not queue a drain")
	}
	drains.Update()
	spawn := drains.pendingSpawns[0]
	if !spawn.materializeStarted {
		t.Fatal("due drain did not begin materializing")
	}
	drains.queueDrainSpawn(20, 15, 1)
	heat.Current = 0
	drains.Update()
	if len(drains.pendingSpawns) != 1 || !drains.pendingSpawns[0].materializeStarted {
		t.Fatal("heat drop must cancel unstarted spawns and retain in-flight reservations")
	}
	complete := event.GameEvent{Type: event.EventMaterializeComplete,
		Payload: &event.MaterializeCompletedPayload{X: spawn.targetX, Y: spawn.targetY, Type: component.SpawnTypeDrain}}
	passMaterialize(w)
	drains.HandleEvent(complete)
	if len(drains.pendingSpawns) != 0 || w.Components.Drain.CountEntities() != 0 {
		t.Fatal("materialization exceeded the lowered heat target")
	}

	heat.Current = 1
	drains.HandleEvent(event.GameEvent{Type: event.EventDrainPause})
	drains.Update()
	if len(drains.pendingSpawns) != 0 {
		t.Fatal("paused drains scheduled a spawn")
	}
	drains.HandleEvent(event.GameEvent{Type: event.EventDrainResume})
	drains.Update()
	drains.Update()
	spawn = drains.pendingSpawns[0]
	complete.Payload = &event.MaterializeCompletedPayload{X: spawn.targetX, Y: spawn.targetY, Type: component.SpawnTypeDrain}
	passMaterialize(w)
	drains.HandleEvent(complete)
	drains.HandleEvent(complete)
	if w.Components.Drain.CountEntities() != 1 {
		t.Fatal("completion did not respect population capacity")
	}
	first := w.Components.Drain.Entities()[0]
	drains.materializeDrainAt(20, 15)
	drains.Update()
	firstDying := func(c drainCacheEntry) bool { return c.entity == first && c.dying }
	if drains.liveDrainCount() != 1 || slices.ContainsFunc(drains.drainCache, firstDying) {
		t.Fatal("excess drains were not removed newest first")
	}
}

// TestADrainStandsOnlyAsTheMaterializeItsSystemAskedForEnds: a cursor's drain takes its
// style's materialize to stand, whatever else ends in that style meanwhile: a scenario's own,
// beside it or over its cell, brings none and is no failure, and one a pause let go of, which
// is, brings none and keeps nothing asked for since waiting. A copy opened on the run while
// one is in flight, as a replay's is, stands it at the same tick.
func TestADrainStandsOnlyAsTheMaterializeItsSystemAskedForEnds(t *testing.T) {
	t.Parallel()
	type during func(t *testing.T, b *materializeWorld, drains **DrainSystem)
	scenarios := func(x, y int) event.GameEvent { // a scenario's own, two ticks long
		return event.GameEvent{Type: event.EventMaterializeRequest, Domain: core.DomainPlayer,
			Payload: &event.MaterializeRequestPayload{X: x, Y: y, Type: component.SpawnTypeDrain, DurationMs: 100}}
	}
	for name, tc := range map[string]struct {
		interval time.Duration // the default tick unless named
		off      uint64        // the ticks its system is off for, the drain queued
		during   during        // what comes a tick into its materialize
		failures int64
	}{
		"alone":                   {},
		"alone at a finer tick":   {interval: parameter.TickIntervalMin},
		"alone, its system off":   {off: 200},
		"beside a scenario's own": {during: func(_ *testing.T, b *materializeWorld, _ **DrainSystem) { b.deliver(scenarios(20, 15)) }},
		"under a scenario's own": {during: func(_ *testing.T, b *materializeWorld, drains **DrainSystem) {
			own := (*drains).pendingSpawns[0]
			b.deliver(scenarios(own.targetX, own.targetY))
		}},
		"behind one a pause let go of": {during: func(_ *testing.T, b *materializeWorld, _ **DrainSystem) {
			b.deliver(event.GameEvent{Type: event.EventDrainPause})
			b.deliver(event.GameEvent{Type: event.EventDrainResume})
		}, failures: 1},
		"in a copy opened on the run": {during: func(t *testing.T, b *materializeWorld, drains **DrainSystem) {
			saved, err := (*drains).SaveLocal()
			opened := ready(NewDrainSystem(b.w)).(*DrainSystem)
			if err == nil {
				err = opened.LoadLocal(saved)
			}
			if err != nil {
				t.Fatal(err)
			}
			b.handlers[slices.Index(b.handlers, event.Handler(*drains))] = opened
			*drains = opened
		}},
	} {
		w := engine.NewWorld()
		ctx, interval := engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock()), cmp.Or(tc.interval, w.TickInterval())
		ctx.SetTickInterval(interval)
		ready(NewCursorSystem(w)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
			Payload: &event.CursorSpawnRequestPayload{X: 5, Y: 5, Control: uint8(component.ControlLocal)}})
		w.Components.Heat.SetComponent(w.Resources.Player.Entity, component.HeatComponent{Current: 1}) // one drain's worth
		drains := ready(NewDrainSystem(w)).(*DrainSystem)
		b := newMaterializeWorld(w, drains)
		w.Resources.Time.DeltaTime = interval
		var at, asked, stood uint64 // the tick, the last its system asked for one at, and the first a drain stands at
		asks := 0
		step := func() {
			at++
			drains.Update()
			b.tick()
			w.Resources.Game.State.SetGameTicks(at)
			own := slices.DeleteFunc(b.sent(event.EventMaterializeRequest, 0), func(ev event.GameEvent) bool {
				return ev.Payload.(*event.MaterializeRequestPayload).DurationMs != 0
			})
			if len(own) != asks {
				asks, asked = len(own), at
			}
			if stood == 0 && w.Components.Drain.CountEntities() != 0 {
				stood = at
			}
		}
		step() // which queues it
		at += tc.off
		w.Resources.Game.State.SetGameTicks(at)
		for end := at + 10; asks == 0 && at < end; {
			step()
		}
		if step(); tc.during != nil {
			tc.during(t, b, &drains)
		}
		came, whole := at, uint64(component.MaterializeStyles[component.SpawnTypeDrain].Duration()/interval)
		for at < came+2*whole {
			step()
		}
		n, failed := w.Components.Drain.CountEntities(), drains.statSpawnFailure.Load()
		if asks != 1+int(tc.failures) || asked > came+2 || stood != asked+whole || n != 1 || failed != tc.failures {
			t.Errorf("%s: asked for %d time(s), last at tick %d, %d after what came, a drain stood at %d, %d of them in the end and %d failures counted; want it %d ticks on, one and %d",
				name, asks, asked, int64(asked)-int64(came), stood, n, failed, whole, tc.failures)
		}
	}
}

func TestDrainPlacementBackoffDoublesAndResets(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	drains := ready(NewDrainSystem(w)).(*DrainSystem)
	w.Components.Heat.SetComponent(cursor, component.HeatComponent{Current: 1})
	// Without a cursor position every placement fails deterministically.
	w.Positions.RemoveEntity(cursor)
	for _, want := range []uint64{8, 16, 32, 60, 60} {
		tick := drains.spawnCooldownUntil
		w.Resources.Game.State.SetGameTicks(tick)
		drains.reconcilePopulation()
		if drains.spawnBackoff != want || drains.spawnCooldownUntil != tick+want {
			t.Fatalf("backoff=%d until=%d, want %d/%d", drains.spawnBackoff, drains.spawnCooldownUntil, want, tick+want)
		}
		failures := drains.statSpawnFailure.Load()
		drains.reconcilePopulation()
		if drains.statSpawnFailure.Load() != failures {
			t.Fatal("placement retried before cooldown")
		}
	}
	w.Positions.SetPosition(cursor, component.PositionComponent{X: 5, Y: 5})
	w.Resources.Game.State.SetGameTicks(drains.spawnCooldownUntil)
	drains.reconcilePopulation()
	if len(drains.pendingSpawns) != 1 || drains.spawnBackoff != 0 || drains.spawnCooldownUntil != 0 {
		t.Fatal("successful placement did not reset backoff")
	}
}

// A drain destroys the gold member it crosses as any species body does: one flash
// death for the member, through which the composite's breach ends the sequence.
func TestDrainBreaksTheGoldMemberItCrosses(t *testing.T) {
	w, _, _, drains, _ := testDrainInteractionWorld(t, 2, 2, 10, 10)
	header := w.CreateEntity(core.DomainShared)
	member := w.CreateEntity(core.DomainShared)
	w.Components.Glyph.SetComponent(member, component.GlyphComponent{Rune: 'A', Type: component.GlyphGold})
	w.Components.Member.SetComponent(member, component.MemberComponent{HeaderEntity: header})
	w.Components.Header.SetComponent(header, component.HeaderComponent{Behavior: component.BehaviorGold, MemberEntries: []component.MemberEntry{{Entity: member}}})
	w.Components.Protection.SetComponent(header, component.ProtectionComponent{Mask: component.ProtectAll ^ component.ProtectFromDeath})
	w.Positions.SetPosition(header, component.PositionComponent{X: 10, Y: 10})
	w.Positions.SetPosition(member, component.PositionComponent{X: 10, Y: 10})

	beginDrainTick(t, drains)
	drains.handleEntityCollisions()
	deaths := 0
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if p, ok := ev.Payload.(*event.DeathRequestPayload); ok {
			if len(p.Entities) != 1 || p.Entities[0] != member || p.Effect != component.DeathFlash {
				t.Fatalf("death = %+v, want the member with a flash", p)
			}
			deaths++
		}
	}
	if deaths != 1 {
		t.Fatalf("deaths = %d, want 1", deaths)
	}
}

// TestADrainEndsNoOtherSharedBody: a wall that lets a drain through stands after it, as
// a Shared body's death by a personal drain would cross.
func TestADrainEndsNoOtherSharedBody(t *testing.T) {
	w, _, drain, drains, _ := testDrainInteractionWorld(t, 2, 2, 10, 10)
	wall := w.CreateEntity(core.DomainShared)
	w.Components.Wall.SetComponent(wall, component.WallComponent{BlockMask: component.WallBlockNone})
	w.Positions.SetPosition(wall, component.PositionComponent{X: 11, Y: 10})
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	kinetic, _ := w.Components.Kinetic.GetPtr(drain)
	kinetic.VelX = 1 / w.Resources.Time.DeltaTime.Seconds()

	beginDrainTick(t, drains)
	drains.updateDrainMovement()
	if at, _ := w.Positions.GetPosition(drain); at.X < 11 {
		t.Fatalf("the drain stands at column %d, short of the wall", at.X)
	}
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if ev.Type == event.EventDeathBatch {
			t.Fatalf("the drain sent %+v over the wall it passed", ev.Payload)
		}
	}
}

// TestADrainPursuesItsOwnCursorPastANearerOne: a drain homes on the cursor whose heat
// raised it, never on another participant's standing nearer, which never sees it
func TestADrainPursuesItsOwnCursorPastANearerOne(t *testing.T) {
	w, _, drain, drains, _ := testDrainInteractionWorld(t, 34, 12, 10, 12)
	spawnRemoteCursor(t, w, 1, 4, 12, 3)
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	nav := ready(NewNavigationSystem(w)).(*NavigationSystem)
	for range 5 {
		nav.Update()
		beginDrainTick(t, drains)
		drains.updateDrainMovement()
	}
	if k, _ := w.Components.Kinetic.GetComponent(drain); k.VelX <= 0 {
		t.Fatalf("drain velocity (%.2f, %.2f), want toward its own cursor on its right", k.VelX, k.VelY)
	}
}

// TestADrainMeetsOnlyItsOwnCursor: another participant's shield over a drain knocks
// it back no more than its cell takes it or counts a defeat, while its own cursor's
// cell does both
func TestADrainMeetsOnlyItsOwnCursor(t *testing.T) {
	w, cursor, drain, drains, _ := testDrainInteractionWorld(t, 34, 12, 10, 12)
	other := spawnRemoteCursor(t, w, 1, 10, 12, 3)
	met := func() (knockbacks, defeats int) {
		beginDrainTick(t, drains)
		drains.handleDrainInteractions()
		for _, ev := range w.Resources.Event.Queue.Consume() {
			switch ev.Type {
			case event.EventCombatAttackAreaRequest:
				knockbacks++
			case event.EventDrainDefeated:
				defeats++
			}
		}
		return knockbacks, defeats
	}

	for _, shielded := range []bool{true, false} {
		if s, ok := w.Components.Shield.GetPtr(other); ok {
			s.Active = shielded
		}
		if k, d := met(); k != 0 || d != 0 || !w.Components.Drain.HasEntity(drain) {
			t.Fatalf("another's cursor, shield up %t: %d knockbacks and %d defeats, drain standing %t; want none and standing",
				shielded, k, d, w.Components.Drain.HasEntity(drain))
		}
	}
	w.Positions.SetPosition(cursor, component.PositionComponent{X: 10, Y: 12})
	if _, d := met(); d != 1 {
		t.Fatalf("its own cursor's cell counted %d defeats, want 1", d)
	}
}
