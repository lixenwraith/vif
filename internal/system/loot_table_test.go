package system

import (
	"math"
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
)

// upgradeKind is a kind a scenario declares, LootCount the first of its kinds
var upgradeKind = component.LootKind{
	LootSpec: component.LootSpec{Name: "upgrade", Reward: component.RewardWeapon, Weapon: component.WeaponGun},
	Look:     component.LootLook{Rune: 'U', Color: color.RGB{R: 255, G: 255}, Glow: color.RGB{R: 100, G: 220, B: 100}},
}

// raiderLoot declares the upgrade and a table only a player's kill rolls, which
// drops one, named by the scenario's one program
func raiderLoot(w *engine.World) {
	w.Resources.Loot = component.LootSet{
		Kinds: []component.LootKind{upgradeKind},
		Tables: map[string]component.DropTable{"raider": {Killer: component.DropKillerPlayer, Tiers: []component.DropTier{
			{Entries: []component.DropEntry{{Loot: component.LootCount, BaseRate: 1, Count: 1}}},
		}}},
	}
	w.Resources.Behaviors = []component.BehaviorPrototype{{Name: "scarab", Species: component.SpeciesDataFirst, Drops: "raider"}}
}

func TestAScenarioTableNamedForACodeSpeciesReplacesItsCodeTable(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	w.Resources.Loot.Tables = map[string]component.DropTable{"drain": {Tiers: []component.DropTier{
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 1, Count: 2}}},
	}}}
	loot := ready(NewLootSystem(w)).(*LootSystem)
	for range 20 {
		got := loot.rollDropTable(component.SpeciesDrain, cursor, 0)
		if len(got) != 1 || got[0] != (DropResult{Loot: component.LootEnergy, Count: 2}) {
			t.Fatalf("a drain dropped %v, want the scenario's two energy every kill", got)
		}
	}
	if got := loot.rollDropTable(component.SpeciesStorm, cursor, 0); len(got) == 0 {
		t.Fatal("a storm the scenario names no table for dropped nothing, want its code table")
	}
}

func TestAPlayerKillTableDropsOnlyForAKillACursorDealt(t *testing.T) {
	w, first, second := testCursorWorld(t)
	raiderLoot(w)
	loot := ready(NewLootSystem(w)).(*LootSystem)

	loot.onSpeciesKilled(&event.SpeciesKilledPayload{Species: component.SpeciesDataFirst, X: 10, Y: 10})
	if n := w.Components.Loot.CountEntities(); n != 0 {
		t.Fatalf("a raider nobody shot dropped %d, want none", n)
	}
	loot.onSpeciesKilled(&event.SpeciesKilledPayload{Species: component.SpeciesDataFirst, X: 10, Y: 10, KillerEntity: first})
	owners := map[core.Entity]int{}
	for _, e := range w.Components.Loot.GetAllEntities() {
		if c, ok := w.Components.Loot.GetComponent(e); ok && c.Type == component.LootCount {
			owners[c.Owner]++
		}
	}
	if owners[first] != 1 || owners[second] != 1 || len(owners) != 2 {
		t.Fatalf("a raider a cursor shot dropped upgrades to %v, want one to each local cursor", owners)
	}
}

func TestADropCarriesItsKindsLookAndGrantsItsReward(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	raiderLoot(w)
	loot := ready(NewLootSystem(w)).(*LootSystem)
	loot.spawnLootWithBurst(component.LootCount, 10, 10, 0, 0, cursor, component.LootComponent{})
	drops := w.Components.Loot.GetAllEntities()
	if len(drops) != 1 {
		t.Fatalf("%d drops, want one", len(drops))
	}
	if c, _ := w.Components.Loot.GetComponent(drops[0]); c.Look != upgradeKind.Look {
		t.Fatalf("the drop looks %+v, want its kind's %+v", c.Look, upgradeKind.Look)
	}

	w.Resources.Event.Queue.Consume()
	drop, _ := w.Components.Loot.GetPtr(drops[0])
	loot.collectLoot(cursor, drops[0], drop)
	var granted, flashed bool
	for _, ev := range w.Resources.Event.Queue.Consume() {
		switch p := ev.Payload.(type) {
		case *event.WeaponAddRequestPayload:
			granted = p.Entity == cursor && p.Weapon == component.WeaponGun
		case *event.FlashRequestPayload:
			flashed = p.Char == upgradeKind.Look.Rune
		}
	}
	if !granted || !flashed || w.Components.Loot.HasEntity(drops[0]) {
		t.Fatalf("collecting the upgrade granted a gun charge %t and flashed its rune %t, want both and the drop gone", granted, flashed)
	}
}

// Two species naming one table roll on its one streak, which a copy carries: a
// U at even odds, certain after a miss, never misses twice running between them
func TestEverySpeciesNamingATableRollsOnItsStreaks(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	raiderLoot(w)
	w.Resources.Loot.Tables["raider"] = component.DropTable{Tiers: []component.DropTier{
		{Entries: []component.DropEntry{{Loot: component.LootCount, BaseRate: 0.5, Count: 1}}},
	}}
	w.Resources.Behaviors = append(w.Resources.Behaviors, component.BehaviorPrototype{Name: "crab", Species: component.SpeciesDataFirst + 1, Drops: "raider"})
	loot := ready(NewLootSystem(w)).(*LootSystem)

	missed, misses := false, 0
	for i := range 200 {
		dropped := len(loot.rollDropTable(component.SpeciesDataFirst+component.SpeciesType(i%2), cursor, 0)) > 0
		if !dropped && missed {
			t.Fatalf("roll %d: a second miss in a row across the table's two species", i)
		}
		if missed = !dropped; missed {
			misses++
		}
	}
	if misses == 0 || len(loot.pity) != 1 {
		t.Fatalf("%d misses over %d streaks, want some on the table's one", misses, len(loot.pity))
	}

	for !missed {
		missed = len(loot.rollDropTable(component.SpeciesDataFirst, cursor, 0)) == 0
	}
	data, err := loot.SaveLocal()
	if err != nil {
		t.Fatal(err)
	}
	copied := ready(NewLootSystem(w)).(*LootSystem)
	if err := copied.LoadLocal(data); err != nil {
		t.Fatal(err)
	}
	if got := copied.rollDropTable(component.SpeciesDataFirst+1, cursor, 0); len(got) != 1 {
		t.Fatalf("a copy rolled %v after the streak's miss, want the U it makes certain", got)
	}
}

// A gun on a scenario's path is full at the path's last level, not the code gun's
// third charge: only then does a unique tier pass its U over, for its fallback
func TestAUniqueGunOnAPathIsFullAtItsLastLevel(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	raiderLoot(w)
	w.Resources.Loot.Tables["raider"] = component.DropTable{Tiers: []component.DropTier{
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootCount, BaseRate: 1, Count: 1, FallbackCount: 1}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 1, Count: 1}}},
	}}
	loot := ready(NewLootSystem(w)).(*LootSystem)
	roll := func(charges int) map[component.LootType]int {
		weapons, _ := w.Components.Weapon.GetPtr(cursor)
		weapons.GunLevels, weapons.Charges[component.WeaponGun] = 9, charges
		got := map[component.LootType]int{}
		for _, r := range loot.rollDropTable(component.SpeciesDataFirst, cursor, 0) {
			got[r.Loot] += r.Count
		}
		return got
	}
	if got := roll(component.WeaponSpecs[component.WeaponGun].MaxCharges); got[component.LootCount] != 1 || got[component.LootEnergy] != 1 {
		t.Fatalf("a gun three levels up its path of nine dropped %v, want a U and one energy", got)
	}
	if got := roll(9); len(got) != 1 || got[component.LootEnergy] != 2 {
		t.Fatalf("a gun at its path's last level dropped %v, want no U and two energy", got)
	}
}

// A unique tier that rolls and misses adds no fallback; only loot it skips does
func TestAUniqueTiersMissAddsNoFallback(t *testing.T) {
	w, cursor, _ := testCursorWorld(t)
	w.Resources.Loot.Tables = map[string]component.DropTable{"drain": {Tiers: []component.DropTier{
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootRod, BaseRate: 0.01, Count: 1, FallbackCount: 2}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 1, Count: 1}}},
	}}}
	loot := ready(NewLootSystem(w)).(*LootSystem)
	misses := 0
	for range 20 {
		got := map[component.LootType]int{}
		for _, r := range loot.rollDropTable(component.SpeciesDrain, cursor, 0) {
			got[r.Loot] += r.Count
		}
		if got[component.LootRod] == 0 {
			if misses++; got[component.LootEnergy] != 1 {
				t.Fatalf("a missed rod roll dropped %v, want the one energy alone", got)
			}
		}
	}
	if misses == 0 {
		t.Fatal("no rod roll missed at 1%")
	}
}

// layLoot lays one still drop of a kind for owner and returns it
func layLoot(w *engine.World, loot *LootSystem, kind component.LootType, x, y int, owner core.Entity, back time.Duration) core.Entity {
	loot.spawnLootWithBurst(kind, x, y, 0, 0, owner, component.LootComponent{Still: true, Return: back})
	drops := w.Components.Loot.GetAllEntities()
	return drops[len(drops)-1]
}

// TestABoostsDropBlowsUpAsItsLifeEnds: a boost's drop nobody collects is gone on its
// life's last tick, in a fireball of its own look whose blast crosses for its owner,
// and counts as on the map no longer; one whose owner is gone burns and hits nothing.
// A drop of a kind with no life, one that comes back to its cell and one that homes stay.
func TestABoostsDropBlowsUpAsItsLifeEnds(t *testing.T) {
	w, owner := soloCursorWorld(t)
	tick := newTimerTick(w)
	loot := ready(NewLootSystem(w)).(*LootSystem)
	gale := layLoot(w, loot, component.LootGale, 30, 14, owner, 0)
	orphan := layLoot(w, loot, component.LootSweep, 20, 14, w.CreateEntity(core.DomainShared), 0)
	rod := layLoot(w, loot, component.LootRod, 26, 14, owner, 0)
	back := layLoot(w, loot, component.LootQuad, 22, 14, owner, 3*time.Second)
	loot.spawnLootWithBurst(component.LootBlade, 24, 14, 0, 0, w.CreateEntity(core.DomainShared), component.LootComponent{})
	drops := w.Components.Loot.GetAllEntities()
	homing := drops[len(drops)-1]

	life := int(component.LootSpecs[component.LootGale].Life / parameter.GameUpdateInterval)
	var balls []event.ExplosionVisualRequestPayload
	var blasts []event.ExplosionRequestPayload
	for n := 1; n <= 2*life; n++ {
		tick.open()
		loot.Update()
		if standing := w.Components.Loot.HasEntity(gale) && w.Components.Loot.HasEntity(orphan); standing != (n < life) {
			t.Fatalf("tick %d of a life of %d: the boosts lie there %t", n, life, standing)
		}
		if active := loot.activeLootTypes(owner)[component.LootGale]; active != (n < life) {
			t.Fatalf("tick %d of a life of %d: a unique tier passes the gale over %t", n, life, active)
		}
		for _, ev := range w.Resources.Event.Queue.Consume() {
			switch p := ev.Payload.(type) {
			case *event.ExplosionVisualRequestPayload:
				balls = append(balls, *p)
			case *event.ExplosionRequestPayload:
				blasts = append(blasts, *p)
			}
		}
	}
	look := visual.LootVisuals[component.LootGale]
	if len(balls) != 2 || balls[0].Type != event.ExplosionTypeFireball || balls[0].X != 30 || balls[0].Y != 14 ||
		balls[0].Color != look.Color || balls[0].Glow != look.Glow || balls[1].Color != visual.LootVisuals[component.LootSweep].Color {
		t.Fatalf("the boosts burnt as %+v, want a fireball each where it lay, in its look", balls)
	}
	if len(blasts) != 1 || blasts[0].Entity != owner || blasts[0].X != 30 || blasts[0].Y != 14 || blasts[0].Radius != parameter.LootBlastRadius {
		t.Fatalf("the boosts' blasts crossed as %+v, want the owned one's alone", blasts)
	}
	if !w.Components.Loot.HasEntity(rod) || !w.Components.Loot.HasEntity(back) || !w.Components.Loot.HasEntity(homing) {
		t.Fatal("a weapon's drop, one that comes back to its cell or one that homes ran out of life")
	}
}

// TestABoostsDropGrantsToItsLastTick: collected on the tick its life ends, a drop
// lights its boost and blows nothing up
func TestABoostsDropGrantsToItsLastTick(t *testing.T) {
	w, owner := soloCursorWorld(t)
	tick := newTimerTick(w)
	loot := ready(NewLootSystem(w)).(*LootSystem)
	drop := layLoot(w, loot, component.LootGale, 30, 14, owner, 0)
	for range int(component.LootSpecs[component.LootGale].Life/parameter.GameUpdateInterval) - 1 {
		tick.open()
		loot.Update()
	}
	w.Positions.SetPosition(owner, component.PositionComponent{X: 30, Y: 14})
	tick.open()
	loot.Update()
	var lit, blown bool
	for _, ev := range w.Resources.Event.Queue.Consume() {
		switch p := ev.Payload.(type) {
		case *event.BoostActivatePayload:
			lit = p.Entity == owner && p.Kind == component.BoostGale
		case *event.ExplosionRequestPayload, *event.ExplosionVisualRequestPayload:
			blown = true
		}
	}
	if !lit || blown || w.Components.Loot.HasEntity(drop) {
		t.Fatalf("on its last tick the gale was lit %t and blown up %t, want it collected", lit, blown)
	}
}

// TestALootBlastLandsFiveTimesSpecialFires: a drop's blast takes of a drain and of a
// shared body alike LootBlastScale times what a special-fire center does, a lit quad's
// scale times that, and at most what a hit's scale holds
func TestALootBlastLandsFiveTimesSpecialFires(t *testing.T) {
	w, owner := soloCursorWorld(t)
	loot := ready(NewLootSystem(w)).(*LootSystem)
	explosion, combat := ready(NewExplosionSystem(w)).(*ExplosionSystem), ready(NewCombatSystem(w)).(*CombatSystem)

	// dealt is what a blow at (25, 10) takes of a drain and a swarm beside it
	const whole = 1 << 20
	dealt := func(blow func()) [2]int {
		drain, swarm, member := w.CreateEntity(core.DomainPlayer), w.CreateEntity(core.DomainShared), w.CreateEntity(core.DomainShared)
		w.Components.Drain.SetComponent(drain, component.DrainComponent{})
		w.Components.Header.SetComponent(swarm, component.HeaderComponent{
			Type: component.CompositeTypeUnit, MemberEntries: []component.MemberEntry{{Entity: member}}})
		w.Components.Member.SetComponent(member, component.MemberComponent{HeaderEntity: swarm})
		w.Positions.SetPosition(drain, component.PositionComponent{X: 22, Y: 10})
		w.Positions.SetPosition(member, component.PositionComponent{X: 28, Y: 11})
		w.Components.Combat.SetComponent(drain, component.CombatComponent{CombatEntityType: component.CombatEntityDrain, HitPoints: whole})
		w.Components.Combat.SetComponent(swarm, component.CombatComponent{CombatEntityType: component.CombatEntitySwarm, HitPoints: whole})
		w.Resources.Event.Queue.Consume()
		blow()
		for evs := w.Resources.Event.Queue.Consume(); len(evs) > 0; evs = w.Resources.Event.Queue.Consume() {
			for _, ev := range evs {
				explosion.HandleEvent(ev)
				combat.HandleEvent(ev)
			}
		}
		d, _ := w.Components.Combat.GetComponent(drain)
		s, _ := w.Components.Combat.GetComponent(swarm)
		w.DestroyEntitiesBatch([]core.Entity{drain, swarm, member})
		return [2]int{whole - d.HitPoints, whole - s.HitPoints}
	}
	blast := func() [2]int {
		return dealt(func() { blastLoot(w, layLoot(w, loot, component.LootGale, 25, 10, owner, 0)) })
	}

	special := dealt(func() {
		var area blastArea
		area.resetOne(25, 10, parameter.ExplosionFieldRadius, w.Resources.Config.CellAspect)
		strikePlayerTargets(w, owner, &area, component.CombatAttackExplosion, false, 1)
		w.PushCrossing(event.EventExplosionRequest, &event.ExplosionRequestPayload{Entity: owner, X: 25, Y: 10, Attack: component.CombatAttackExplosion})
	})
	if special[0] == 0 || special[1] == 0 {
		t.Fatalf("a special-fire center took %v, want some of both", special)
	}
	for _, c := range []struct {
		quad uint8
		want int
	}{
		{1, parameter.LootBlastScale},
		{parameter.BoostQuadScale, parameter.LootBlastScale * parameter.BoostQuadScale},
		{parameter.BoostScaleMax, math.MaxUint8},
	} {
		w.Components.Boost.SetComponent(owner, component.BoostComponent{Scale: c.quad, Scaled: component.BoostSpecs[component.BoostQuad].Scaled})
		if got, want := blast(), [2]int{special[0] * c.want, special[1] * c.want}; got != want {
			t.Errorf("under a quad of %d a drop's blast took %v, want %v", c.quad, got, want)
		}
	}
}
