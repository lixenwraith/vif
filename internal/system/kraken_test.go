package system

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vif/pkg/vmath"
)

func krakenFixture(t *testing.T) (*engine.World, *KrakenSystem, core.Entity, vmath.Point) {
	t.Helper()
	w, _, _ := testCursorWorld(t)
	w.SetupMap(180, 90, false, false, false)
	s := ready(NewKrakenSystem(w)).(*KrakenSystem)
	s.spawn(&event.KrakenSpawnRequestPayload{X: 90, Y: 45})
	if w.Components.Kraken.CountEntities() != 1 {
		t.Fatal("Kraken did not spawn")
	}
	e := w.Components.Kraken.Entities()[0]
	k, _ := w.Components.Kraken.GetPtr(e)
	k.RotSpeed = 0
	s.syncMembers(e, k, 90.5, 45.5)
	leg := vmath.Point{}
	for _, cell := range s.foot.cells {
		if cell.Y == 45 && cell.X > leg.X {
			leg = cell
		}
	}
	if leg.X <= 98 {
		t.Fatal("fixture needs a tentacle outside the body")
	}
	w.Resources.Event.Queue.Consume()
	return w, s, e, leg
}

// A spawn request's hit points are the Kraken's, its bar's full length too, and none
// asked for take the parameter's
func TestAKrakenRisesWithTheHitPointsItsRequestNames(t *testing.T) {
	for _, tc := range []struct{ asked, want int }{{120, 120}, {0, parameter.KrakenInitialHP}, {-5, parameter.KrakenInitialHP}} {
		w, _, _ := testCursorWorld(t)
		w.SetupMap(180, 90, false, false, false)
		s := ready(NewKrakenSystem(w)).(*KrakenSystem)
		s.spawn(&event.KrakenSpawnRequestPayload{X: 90, Y: 45, HP: tc.asked})
		e := w.Components.Kraken.Entities()[0]
		combat, _ := w.Components.Combat.GetComponent(e)
		k, _ := w.Components.Kraken.GetComponent(e)
		if combat.HitPoints != tc.want || k.MaxHitPoints != tc.want {
			t.Fatalf("asked for %d: %d hit points of %d, want %d", tc.asked, combat.HitPoints, k.MaxHitPoints, tc.want)
		}
	}
}

// TestAThrownKrakenIsShovedWhileItsWindowRuns: a throw's velocity carries the body
// until its window closes; a push source otherwise, it then stands and keeps none
func TestAThrownKrakenIsShovedWhileItsWindowRuns(t *testing.T) {
	w, s, e, _ := krakenFixture(t)
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	k, _ := w.Components.Kraken.GetPtr(e)
	k.State, k.StateRemaining = component.KrakenIdle, time.Minute
	motion, _ := w.Components.Kinetic.GetPtr(e)
	combat, _ := w.Components.Combat.GetPtr(e)

	motion.VelX, combat.RemainingKineticImmunity = 4, parameter.BoostGaleImmunity
	s.Update()
	shoved := motion.PreciseX
	if want := 90.5 + 4*parameter.GameUpdateInterval.Seconds(); math.Abs(shoved-want) > 1e-9 {
		t.Fatalf("thrown at 4 columns a second the body stands at %v after a tick, want %v", shoved, want)
	}
	combat.RemainingKineticImmunity = 0
	s.Update()
	if motion.PreciseX != shoved || motion.VelX != 0 {
		t.Fatalf("its window closed, the body moved to %v at %v a second, want it standing at %v", motion.PreciseX, motion.VelX, shoved)
	}
}

func TestKrakenWaitsThenAttacksOrSpinsBeforeAimedCharge(t *testing.T) {
	w, s, e, _ := krakenFixture(t)
	k, _ := w.Components.Kraken.GetPtr(e)
	motion, _ := w.Components.Kinetic.GetPtr(e)
	first, second := w.Resources.Player.Slot(0), w.Resources.Player.Slot(1)
	w.Positions.SetPosition(first, component.PositionComponent{X: 0, Y: 0})
	w.Positions.SetPosition(second, component.PositionComponent{X: 179, Y: 89})
	attacks, charges := 0, 0
	previous, repeats, previousLegs := component.KrakenIdle, 0, -1
	for i := range 64 {
		s.rng.Reseed(uint64(i + 1))
		s.wait(k)
		if k.StateRemaining < parameter.KrakenWaitMin || k.StateRemaining > parameter.KrakenWaitMax {
			t.Fatalf("idle duration %v outside wait bounds", k.StateRemaining)
		}
		s.animate(k, motion, 0.05, false)
		if motion.PreciseX != 90.5 || motion.PreciseY != 45.5 {
			t.Fatal("idle moved the body")
		}
		s.chooseState(k, motion.PreciseX, motion.PreciseY)
		if k.State == previous {
			repeats++
		} else {
			previous, repeats = k.State, 1
		}
		if repeats > 2 {
			t.Fatal("Kraken repeated the same action more than twice")
		}
		switch k.State {
		case component.KrakenAttack:
			attacks++
			if k.AttackLegs == previousLegs {
				t.Fatal("consecutive leg attacks reused the same four legs")
			}
			previousLegs = k.AttackLegs
		case component.KrakenSpin:
			charges++
			if k.StateRemaining != parameter.KrakenSpinDuration || !s.bodyFits(k.TargetX, k.TargetY) {
				t.Fatalf("invalid spin or padded target: %+v", k)
			}
			x, y := k.TargetX, k.TargetY
			s.chooseState(k, motion.PreciseX, motion.PreciseY)
			if k.State != component.KrakenMove || k.TargetX != x || k.TargetY != y {
				t.Fatal("spin did not charge at its locked target")
			}
		default:
			t.Fatalf("idle entered state %v", k.State)
		}
		s.chooseState(k, motion.PreciseX, motion.PreciseY)
		if k.State != component.KrakenIdle {
			t.Fatal("action did not return to the common wait")
		}
	}
	if attacks == 0 || charges == 0 {
		t.Fatalf("attacks=%d charges=%d", attacks, charges)
	}
	for y := range 90 {
		spawnWall(w, 105, y)
	}
	w.Positions.RemoveEntity(first)
	s.aimCharge(k, 90.5, 45.5)
	if k.TargetX <= 105 || !s.bodyFits(k.TargetX, k.TargetY) {
		t.Fatalf("wall prevented a bounds-padded charge: (%f,%f)", k.TargetX, k.TargetY)
	}
}

// A charge locks on the farthest cursor, so it crosses the most ground; cursors equally
// far are a random pick.
func TestKrakenChargesTheFarthestCursor(t *testing.T) {
	w, s, e, _ := krakenFixture(t)
	k, _ := w.Components.Kraken.GetPtr(e)
	first, second := w.Resources.Player.Slot(0), w.Resources.Player.Slot(1)
	w.Positions.SetPosition(first, component.PositionComponent{X: 100, Y: 45})
	w.Positions.SetPosition(second, component.PositionComponent{X: 150, Y: 60})
	for seed := range 16 {
		s.rng.Reseed(uint64(seed + 1))
		if !s.aimCharge(k, 90.5, 45.5) || k.TargetX != 150.5 || k.TargetY != 60.5 {
			t.Fatalf("charge aimed at (%v, %v), want the farther cursor", k.TargetX, k.TargetY)
		}
	}
	w.Positions.SetPosition(first, component.PositionComponent{X: 60, Y: 45})
	w.Positions.SetPosition(second, component.PositionComponent{X: 120, Y: 45})
	picked := map[float64]bool{}
	for seed := range 32 {
		s.rng.Reseed(uint64(seed + 1))
		s.aimCharge(k, 90.5, 45.5)
		picked[k.TargetX] = true
	}
	if len(picked) != 2 || !picked[60.5] || !picked[120.5] {
		t.Fatalf("equally far cursors picked %v, want both", picked)
	}
}

func TestKrakenWindupKeepsSpinningUntilItsLockedCharge(t *testing.T) {
	w, s, e, _ := krakenFixture(t)
	k, _ := w.Components.Kraken.GetPtr(e)
	motion, _ := w.Components.Kinetic.GetPtr(e)
	k.LastAction, k.ActionStreak, k.StateRemaining = component.KrakenAttack, 2, 0
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	s.Update()
	if k.State != component.KrakenSpin {
		t.Fatal("charge did not start with a spin")
	}
	x, y, tx, ty := motion.PreciseX, motion.PreciseY, k.TargetX, k.TargetY
	for slot := range 2 {
		w.Positions.SetPosition(w.Resources.Player.Slot(uint8(slot)), component.PositionComponent{X: 170, Y: 80})
	}
	rotation := 0.0
	for elapsed := parameter.GameUpdateInterval; elapsed < parameter.KrakenSpinDuration; elapsed += parameter.GameUpdateInterval {
		angle := k.Angle
		w.Resources.Game.State.IncrementGameTicks()
		s.Update()
		rotation += math.Abs(math.Remainder(k.Angle-angle, 2*math.Pi))
		if k.State != component.KrakenSpin || motion.PreciseX != x || motion.PreciseY != y {
			t.Fatal("spin ended or moved before its wind-up completed")
		}
		if elapsed >= time.Second && math.Abs(k.RotSpeed) < parameter.KrakenSpinRotSpeed*0.9 {
			t.Fatal("spin lost its rotation before the charge")
		}
	}
	if rotation < 2*math.Pi {
		t.Fatal("wind-up did not visibly rotate at least a full turn")
	}
	maxBend, leg := 0.0, -1
	for _, p := range k.AppendTentacleSamples(nil, x, y, 0) {
		if p.Step == 0 {
			leg++
		}
		if p.Step < 0.95 {
			continue
		}
		base := k.Angle + float64(leg)*math.Pi/4
		bend := math.Abs(math.Remainder(math.Atan2((p.Y-y)*2, p.X-x)-base, 2*math.Pi))
		maxBend = max(maxBend, bend)
	}
	if maxBend > math.Pi/4 {
		t.Fatal("spinning tentacles curved behind the adjacent leg")
	}
	direction, speed := k.TurnDir, math.Abs(k.RotSpeed)
	s.Update()
	if k.State != component.KrakenMove || (motion.PreciseX == x && motion.PreciseY == y) || k.TargetX != tx || k.TargetY != ty {
		t.Fatal("spin failed to move immediately toward the locked cursor position")
	}
	for k.State == component.KrakenMove {
		if k.TurnDir != direction || k.RotSpeed*direction <= 0 || math.Abs(k.RotSpeed) < speed*0.99 {
			t.Fatal("charge interrupted or slowed the wind-up's rotation")
		}
		s.Update()
	}
}

func TestKrakenChargeTargetsThroughWallsAndSkipsCoveredCursors(t *testing.T) {
	w, s, e, _ := krakenFixture(t)
	k, _ := w.Components.Kraken.GetPtr(e)
	motion, _ := w.Components.Kinetic.GetPtr(e)
	first, second := w.Resources.Player.Slot(0), w.Resources.Player.Slot(1)
	for y := range 90 {
		spawnWall(w, 100, y)
	}
	w.Positions.SetPosition(first, component.PositionComponent{X: 90, Y: 45})
	w.Positions.SetPosition(second, component.PositionComponent{X: 120, Y: 70})
	for seed := range 8 {
		s.rng.Reseed(uint64(seed + 1))
		if !s.aimCharge(k, motion.PreciseX, motion.PreciseY) || k.TargetX != 120.5 || k.TargetY != 70.5 {
			t.Fatal("covered cursor prevented selecting a useful charge through walls")
		}
	}
	k.State, k.StateRemaining = component.KrakenMove, parameter.KrakenMoveDuration
	for range 20 {
		s.animate(k, motion, parameter.GameUpdateInterval.Seconds(), false)
	}
	if motion.PreciseX != k.TargetX || motion.PreciseY != k.TargetY {
		t.Fatal("charge stopped before reaching the cursor across the wall")
	}
	w.Positions.RemoveEntity(first)
	k.State, k.LastAction, k.ActionStreak = component.KrakenIdle, component.KrakenAttack, 2
	s.chooseState(k, motion.PreciseX, motion.PreciseY)
	if k.State != component.KrakenAttack {
		t.Fatal("covered cursor should receive a leg attack, not an empty spin/wait")
	}
}

func TestKrakenDestroysWallsAtSpawnAndAcrossItsFootprint(t *testing.T) {
	w, _, _ := testCursorWorld(t)
	w.SetupMap(180, 90, false, false, false)
	s := ready(NewKrakenSystem(w)).(*KrakenSystem)
	walls, death := ready(NewWallSystem(w)).(*WallSystem), ready(NewDeathSystem(w)).(*DeathSystem)
	var leg vmath.Point
	shape := component.KrakenComponent{}
	for _, p := range shape.AppendTentacleSamples(nil, 90.5, 45.5, 0) {
		if p.Step >= 0.5 {
			leg = vmath.PointAt(p.X, p.Y)
			break
		}
	}
	for _, cell := range []vmath.Point{{X: 90, Y: 45}, leg, {X: 150, Y: 80}} {
		spawnWall(w, cell.X, cell.Y)
	}
	decorative := w.CreateEntity(core.DomainShared)
	w.Components.Wall.SetComponent(decorative, component.WallComponent{})
	w.Positions.SetPosition(decorative, component.PositionComponent{X: 90, Y: 46})
	s.spawn(&event.KrakenSpawnRequestPayload{X: 90, Y: 45})
	if w.Components.Kraken.CountEntities() != 1 {
		t.Fatal("walls prevented Kraken from spawning")
	}
	e := w.Components.Kraken.Entities()[0]
	walls.pushEntitiesAtPosition(90, 45, walls.readCursors())
	pos, _ := w.Positions.GetPosition(e)
	if pos.X != 90 || pos.Y != 45 {
		t.Fatal("walls displaced Kraken from its requested spawn center")
	}
	settle := func() {
		for range 12 {
			evs := w.Resources.Event.Queue.Consume()
			if len(evs) == 0 {
				return
			}
			for _, ev := range evs {
				walls.HandleEvent(ev)
				death.HandleEvent(ev)
			}
		}
		t.Fatal("wall destruction did not settle")
	}
	settle()
	for _, cell := range []vmath.Point{{X: 90, Y: 45}, leg, {X: 90, Y: 46}} {
		if w.Positions.Blocks(cell, 0) {
			t.Fatalf("spawn footprint left wall at %+v", cell)
		}
	}
	spawnWall(w, 125, 45)
	k, _ := w.Components.Kraken.GetPtr(e)
	k.State, k.StateRemaining, k.TargetX, k.TargetY = component.KrakenMove, parameter.KrakenMoveDuration, 140.5, 45.5
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	for range 20 {
		s.Update()
		settle()
	}
	motion, _ := w.Components.Kinetic.GetComponent(e)
	if motion.PreciseX < 125 || w.Positions.Blocks(vmath.Point{X: 125, Y: 45}, 0) || !w.Positions.Blocks(vmath.Point{X: 150, Y: 80}, 0) {
		t.Fatal("charge failed to demolish its path or destroyed a wall outside its footprint")
	}
}

func TestKrakenConvertsGlyphsAndDestroysWholeGoldAndNuggets(t *testing.T) {
	w, s, _, leg := krakenFixture(t)
	gold := ready(NewGoldSystem(w)).(*GoldSystem)
	nuggets := ready(NewNuggetSystem(w)).(*NuggetSystem)
	death := ready(NewDeathSystem(w)).(*DeathSystem)
	composite := ready(NewCompositeSystem(w)).(*CompositeSystem)
	header := w.CreateEntity(core.DomainShared)
	w.Positions.SetPosition(header, component.PositionComponent{X: leg.X, Y: leg.Y})
	var members []component.MemberEntry
	for i, ch := range "AZ" {
		member := w.CreateEntity(core.DomainShared)
		w.Components.Glyph.SetComponent(member, component.GlyphComponent{Rune: ch, Type: component.GlyphGold})
		w.Components.Member.SetComponent(member, component.MemberComponent{HeaderEntity: header})
		w.Positions.SetPosition(member, component.PositionComponent{X: leg.X + i*20, Y: leg.Y})
		members = append(members, component.MemberEntry{Entity: member, OffsetX: i * 20})
	}
	w.Components.Header.SetComponent(header, component.HeaderComponent{Type: component.CompositeTypeContainer, Behavior: component.BehaviorGold, MemberEntries: members})
	gold.headerEntity, gold.active = header, true
	nugget := w.CreateEntity(core.DomainPlayer)
	w.Components.Nugget.SetComponent(nugget, component.NuggetComponent{})
	w.Positions.SetPosition(nugget, component.PositionComponent{X: leg.X, Y: leg.Y})
	nuggets.activeNuggetEntity = nugget
	for _, typ := range []component.GlyphType{component.GlyphGreen, component.GlyphRed, component.GlyphBlue, component.GlyphWhite} {
		glyph := w.CreateEntity(core.DomainPlayer)
		w.Components.Glyph.SetComponent(glyph, component.GlyphComponent{Rune: 'a' + rune(typ), Type: typ})
		w.Positions.SetPosition(glyph, component.PositionComponent{X: leg.X, Y: leg.Y})
	}
	s.interact()
	decays, goldDeaths := 0, 0
	for range 12 {
		evs := w.Resources.Event.Queue.Consume()
		if len(evs) == 0 {
			break
		}
		for _, ev := range evs {
			if ev.Type == event.EventParticleSpawnBatch {
				p := ev.Payload.(*event.BatchPayload[event.ParticleSpawnEntry])
				for _, entry := range p.Entries {
					if entry.Behavior != component.ParticleDecay || !entry.SkipStartCell {
						t.Fatalf("glyph did not become decay: %+v", entry)
					}
					decays++
				}
			}
			if ev.Type == event.EventGoldDestroyed {
				goldDeaths++
			}
			gold.HandleEvent(ev)
			nuggets.HandleEvent(ev)
			composite.HandleEvent(ev)
			death.HandleEvent(ev)
		}
		composite.Update()
	}
	if decays != 4 || goldDeaths != 1 || w.Components.Glyph.CountEntities() != 0 || w.Components.Nugget.HasEntity(nugget) || nuggets.activeNuggetEntity != 0 {
		t.Fatalf("decays=%d gold deaths=%d glyphs=%d nugget=%d", decays, goldDeaths, w.Components.Glyph.CountEntities(), nuggets.activeNuggetEntity)
	}
}

func TestKrakenTracerAndGlyphExplosionsSpendSeparatePlayerWeaponBudgets(t *testing.T) {
	w, _, kraken, leg := krakenFixture(t)
	weapon := ready(NewWeaponSystem(w)).(*WeaponSystem)
	combat := ready(NewCombatSystem(w)).(*CombatSystem)
	explosion := ready(NewExplosionSystem(w)).(*ExplosionSystem)
	dust := ready(NewParticleSystem(w)).(*ParticleSystem)
	heat := ready(NewHeatSystem(w)).(*HeatSystem)
	settle := func() {
		for range 10 {
			evs := w.Resources.Event.Queue.Consume()
			if len(evs) == 0 {
				break
			}
			for _, ev := range evs {
				explosion.HandleEvent(ev)
				combat.HandleEvent(ev)
				heat.HandleEvent(ev)
			}
		}
	}
	hp, _ := w.Components.Combat.GetPtr(kraken)
	before := hp.HitPoints
	for slot := range 2 {
		cursor := w.Resources.Player.Slot(uint8(slot))
		w.Components.Energy.SetComponent(cursor, component.EnergyComponent{Current: 50})
		heat.setHeat(cursor, 10)
		weapon.tracerStrike(leg.X, leg.Y, 0, cursor, 1, 0, component.PalettePositive)
		settle()
		if hp.HitPoints != before-parameter.CombatDamageTracer {
			t.Fatalf("player %d tracer damage=%d, want %d", slot, before-hp.HitPoints, parameter.CombatDamageTracer)
		}
		before = hp.HitPoints
		combat.applyHitDirect(&event.CombatAttackDirectRequestPayload{
			OwnerEntity: cursor, OriginEntity: cursor, TargetEntity: kraken, HitEntity: kraken, AttackType: component.CombatAttackLightning,
		})
		if hp.HitPoints != before-parameter.CombatDamageRod {
			t.Fatal("tracer follow-up consumed the rod's damage allowance")
		}
		before = hp.HitPoints
		glyph := w.CreateEntity(core.DomainPlayer)
		w.Components.Glyph.SetComponent(glyph, component.GlyphComponent{Rune: 'x', Type: component.GlyphGreen})
		w.Positions.SetPosition(glyph, component.PositionComponent{X: leg.X - 2, Y: leg.Y})
		dust.HandleEvent(event.GameEvent{Type: event.EventFireSpecialRequest, Payload: &event.FireSpecialRequestPayload{Entity: cursor}})
		settle()
		if hp.HitPoints >= before || w.Components.Glyph.HasEntity(glyph) {
			t.Fatalf("player %d glyph explosion lost its damage allowance", slot)
		}
		before = hp.HitPoints
		weapon.tracerStrike(leg.X, leg.Y, 0, cursor, 1, 0, component.PalettePositive)
		explosion.HandleEvent(event.GameEvent{Type: event.EventExplosionRequest, Payload: &event.ExplosionRequestPayload{
			Entity: cursor, X: leg.X, Y: leg.Y, Radius: 4, Attack: component.CombatAttackExplosion,
		}})
		settle()
		if hp.HitPoints != before {
			t.Fatal("repeat tracer or explosion bypassed its own allowance")
		}
	}
	hp.Status[component.StatusWard] = component.Status{Remaining: parameter.CombatDamageImmunityDuration}
	combat.applyHitDirect(&event.CombatAttackDirectRequestPayload{
		OwnerEntity: w.Resources.Player.Slot(0), TargetEntity: kraken, HitEntity: kraken, AttackType: component.CombatAttackBullet,
	})
	if hp.HitPoints != before {
		t.Fatal("weapon separation bypassed species-authored invulnerability")
	}
	w.Resources.Time.DeltaTime = parameter.CombatDamageImmunityDuration
	combat.Update()
	combat.applyHitDirect(&event.CombatAttackDirectRequestPayload{
		OwnerEntity: w.Resources.Player.Slot(0), TargetEntity: kraken, HitEntity: kraken, AttackType: component.CombatAttackBullet,
	})
	if hp.HitPoints != before-parameter.CombatDamageBullet {
		t.Fatal("weapon allowance did not reopen after immunity expired")
	}
}

func TestKrakenLegInterceptsMissilesAndSharesUnstunnableHealth(t *testing.T) {
	w, _, e, leg := krakenFixture(t)
	cursor := w.Resources.Player.Slot(0)
	target, hit, ok := CombatTargetAt(w, leg.X, leg.Y, position.ScopeAll, 0, cursor)
	if !ok || target != e || hit == e {
		t.Fatalf("leg resolved to (%d, %d, %v)", target, hit, ok)
	}
	missiles := ready(NewMissileSystem(w)).(*MissileSystem)
	x, y, impact := missiles.traverseForImpact(135.5, 45.5, 90.5, 45.5, &component.MissileComponent{
		Owner: cursor, TargetEntity: e, HitEntity: e,
	})
	if impact != impactCombatant || x <= 98 || y != 45 {
		t.Fatalf("missile passed the leg: impact=(%d,%d,%d)", x, y, impact)
	}
	combat := ready(NewCombatSystem(w)).(*CombatSystem)
	combat.applyHitDirect(&event.CombatAttackDirectRequestPayload{
		AttackType: component.CombatAttackBullet, OriginEntity: cursor, OwnerEntity: cursor, TargetEntity: e, HitEntity: hit,
	})
	hp, _ := w.Components.Combat.GetPtr(e)
	if hp.HitPoints != parameter.KrakenInitialHP-parameter.CombatDamageBullet || !w.Components.Member.HasEntity(hit) {
		t.Fatalf("leg hit did not damage the intact composite: %+v", hp)
	}
	hp.RemainingDamageImmunity = 0
	before := hp.HitPoints
	combat.applyHitArea(&event.CombatAttackAreaRequestPayload{
		AttackType: component.CombatAttackPulse, OriginEntity: cursor, OwnerEntity: cursor, TargetEntity: e, HitEntities: []core.Entity{hit},
	})
	if hp.HitPoints != before-parameter.CombatDamagePulse || hp.Status[component.StatusStun].Remaining > 0 {
		t.Fatalf("pulse must damage without stunning: %+v", hp)
	}
	for _, attack := range []component.CombatAttackType{component.CombatAttackShield, component.CombatAttackExplosion} {
		combat.applyHitArea(&event.CombatAttackAreaRequestPayload{
			AttackType: attack, OriginEntity: cursor, OwnerEntity: cursor, TargetEntity: e, HitEntities: []core.Entity{hit},
		})
	}
	motion, _ := w.Components.Kinetic.GetPtr(e)
	if motion.VelX != 0 || motion.VelY != 0 {
		t.Fatal("Kraken received combat knockback")
	}
}

func TestKrakenOnlyBodyStopsAtMapEdges(t *testing.T) {
	w, s, e, leg := krakenFixture(t)
	_, member, _ := CombatTargetAt(w, leg.X, leg.Y, position.ScopeShared, 0, 0)
	spawnWall(w, leg.X, leg.Y)
	walls := ready(NewWallSystem(w)).(*WallSystem)
	walls.pushEntitiesAtPosition(leg.X, leg.Y, walls.readCursors())
	if pos, ok := w.Positions.GetPosition(member); !ok || pos.X != leg.X || pos.Y != leg.Y {
		t.Fatal("wall displaced a Kraken leg")
	}
	motion, _ := w.Components.Kinetic.GetPtr(e)
	s.moveBody(motion, -40, -40)
	if !s.bodyFits(motion.PreciseX, motion.PreciseY) {
		t.Fatal("body crossed the map edge")
	}
	k, _ := w.Components.Kraken.GetPtr(e)
	k.State, k.AttackT = component.KrakenAttack, 1
	s.syncMembers(e, k, motion.PreciseX, motion.PreciseY)
	outside := false
	for _, p := range k.AppendTentacleSamples(nil, motion.PreciseX, motion.PreciseY, 0) {
		outside = outside || p.X < 0 || p.Y < 0
	}
	if !outside {
		t.Fatal("expected unclamped tentacles beyond the map")
	}
	for _, cell := range s.foot.cells {
		if !w.Positions.InBounds(cell) {
			t.Fatal("off-map tentacle got a spatial hitbox")
		}
	}
	motion.PreciseX, motion.PreciseY = 170.5, 80.5
	w.SetupMap(80, 30, false, false, false)
	s.Update()
	if !s.bodyFits(motion.PreciseX, motion.PreciseY) {
		t.Fatal("map shrink left Kraken's body out of bounds")
	}
	for _, cell := range s.foot.cells {
		if !w.Positions.InBounds(cell) {
			t.Fatal("map shrink left an off-map interaction cell")
		}
	}
}

func TestKrakenContactsDamageEachOwnerAndPushOtherSpecies(t *testing.T) {
	w, s, e, leg := krakenFixture(t)
	first, second := w.Resources.Player.Slot(0), w.Resources.Player.Slot(1)
	remote := spawnRemoteCursor(t, w, 2, leg.X, leg.Y, 77)
	for _, cursor := range []core.Entity{first, second, remote} {
		w.Positions.SetPosition(cursor, component.PositionComponent{X: leg.X, Y: leg.Y})
	}
	w.Components.Shield.SetComponent(first, component.ShieldComponent{Active: true, Radius: 4})
	s.interact()
	shieldHits, heatHits := 0, 0
	for _, ev := range w.Resources.Event.Queue.Consume() {
		switch p := ev.Payload.(type) {
		case *event.ShieldDrainRequestPayload:
			if p.Entity != first || p.Value != parameter.KrakenShieldDrain {
				t.Fatalf("unexpected shield contact: %+v", p)
			}
			shieldHits++
		case *event.HeatAddRequestPayload:
			if p.Entity != second || p.Delta != -parameter.KrakenDamageHeat {
				t.Fatalf("unexpected heat contact: %+v", p)
			}
			heatHits++
		}
	}
	if shieldHits != 1 || heatHits != 1 {
		t.Fatalf("contacts = (%d,%d), want one of each", shieldHits, heatHits)
	}
	other := w.CreateEntity(core.DomainShared)
	w.Components.Swarm.SetComponent(other, component.SwarmComponent{})
	w.Components.Kinetic.SetComponent(other, component.KineticComponent{})
	w.Components.Combat.SetComponent(other, component.CombatComponent{HitPoints: 100})
	w.Positions.SetPosition(other, component.PositionComponent{X: leg.X, Y: leg.Y})
	soft := ready(NewSoftCollisionSystem(w)).(*SoftCollisionSystem)
	soft.Update()
	motion, _ := w.Components.Kinetic.GetPtr(other)
	if math.Hypot(motion.VelX, motion.VelY) == 0 {
		t.Fatal("Kraken tentacle did not push the swarm")
	}
	motion, _ = w.Components.Kinetic.GetPtr(e)
	if motion.VelX != 0 || motion.VelY != 0 {
		t.Fatal("Kraken received a reciprocal impulse")
	}
}

// A member keeps its cell while the footprint covers it, so a slight turn moves only
// the outline's members and a missile's sticky member stays where it was.
func TestKrakenMembersHoldTheirCellsWhileCovered(t *testing.T) {
	w, s, e, _ := krakenFixture(t)
	k, _ := w.Components.Kraken.GetPtr(e)
	header, _ := w.Components.Header.GetPtr(e)
	before := map[core.Entity]component.PositionComponent{}
	for _, member := range header.MemberEntries {
		if pos, ok := w.Positions.GetPosition(member.Entity); ok {
			before[member.Entity] = pos
		}
	}
	k.Angle += 0.02
	s.syncMembers(e, k, 90.5, 45.5)
	held, moved, cells := 0, 0, map[component.PositionComponent]bool{}
	for _, member := range header.MemberEntries {
		pos, ok := w.Positions.GetPosition(member.Entity)
		if !ok {
			continue
		}
		if cells[pos] {
			t.Fatalf("two members stand on %+v", pos)
		}
		cells[pos] = true
		if old, ok := before[member.Entity]; ok && s.foot.covers(old.X, old.Y) {
			if old != pos {
				t.Fatalf("member left covered cell %+v for %+v", old, pos)
			}
			held++
		} else {
			moved++
		}
	}
	if len(cells) != len(s.foot.cells) || held == 0 || moved == 0 || moved > held/4 {
		t.Fatalf("cells=%d footprint=%d held=%d moved=%d", len(cells), len(s.foot.cells), held, moved)
	}
}

func TestKrakenDeathRetiresWholeMemberPool(t *testing.T) {
	w, s, e, _ := krakenFixture(t)
	k, _ := w.Components.Kraken.GetPtr(e)
	k.State, k.AttackT = component.KrakenAttack, 1
	s.syncMembers(e, k, 90.5, 45.5)
	k.State, k.AttackT = component.KrakenIdle, 0
	s.syncMembers(e, k, 90.5, 45.5)
	header, _ := w.Components.Header.GetComponent(e)
	if len(header.MemberEntries) <= len(s.foot.cells) {
		t.Fatal("fixture needs spare hitbox identities after contraction")
	}
	positioned := 0
	for _, member := range header.MemberEntries {
		if pos, ok := w.Positions.GetPosition(member.Entity); ok {
			positioned++
			if !s.foot.covers(pos.X, pos.Y) {
				t.Fatal("retracted hitbox still occupies a cell")
			}
		}
	}
	if positioned != len(s.foot.cells) {
		t.Fatalf("%d positioned hitboxes for %d footprint cells", positioned, len(s.foot.cells))
	}
	hp, _ := w.Components.Combat.GetPtr(e)
	hp.HitPoints, hp.LastDamagedBy = 0, w.Resources.Player.Slot(0)
	s.Update()
	composite, death := ready(NewCompositeSystem(w)), ready(NewDeathSystem(w))
	kills := 0
	for round := 0; round < 8; round++ {
		events := w.Resources.Event.Queue.Consume()
		if len(events) == 0 {
			break
		}
		for _, ev := range events {
			if ev.Type == event.EventSpeciesKilled {
				p := ev.Payload.(*event.SpeciesKilledPayload)
				if p.Entity != e || p.Species != component.SpeciesKraken || p.KillerEntity != w.Resources.Player.Slot(0) {
					t.Fatalf("unexpected kill credit: %+v", p)
				}
				kills++
			}
			composite.(*CompositeSystem).HandleEvent(ev)
			death.(*DeathSystem).HandleEvent(ev)
		}
	}
	if kills != 1 || w.Components.Kraken.HasEntity(e) {
		t.Fatal("Kraken death did not retire the root exactly once")
	}
	for _, member := range header.MemberEntries {
		_, positioned := w.Positions.GetPosition(member.Entity)
		if w.Components.Member.HasEntity(member.Entity) || positioned {
			t.Fatal("Kraken death left a live hitbox")
		}
	}
}

// A killed Kraken leaves the pose it died in to burn away, its legs waving faster
// until it is through. A cancel leaves none, a Kraken standing again as an install
// brings it back ends its own, and the oldest gives way to one past the cap.
func TestAKilledKrakenBurnsAwayFromItsLastPose(t *testing.T) {
	w, s, e, _ := krakenFixture(t)
	composite, death := ready(NewCompositeSystem(w)).(*CompositeSystem), ready(NewDeathSystem(w)).(*DeathSystem)
	transient := ready(NewTransientSystem(w)).(*TransientSystem)
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	settle := func(leaves bool) {
		for range 8 {
			for _, ev := range w.Resources.Event.Queue.Consume() {
				if ev.Type == event.EventKrakenBurnRequest && ev.Domain != core.DomainPlayer {
					t.Fatal("a burn is asked for outside the player domain")
				}
				if leaves {
					composite.HandleEvent(ev)
					death.HandleEvent(ev)
				}
				transient.HandleEvent(ev)
			}
		}
	}
	kill := func(e core.Entity) component.KrakenBurn {
		k, _ := w.Components.Kraken.GetPtr(e)
		motion, _ := w.Components.Kinetic.GetPtr(e)
		hp, _ := w.Components.Combat.GetPtr(e)
		hp.HitPoints = 0
		last := component.KrakenBurn{Entity: e, Kraken: *k, X: motion.PreciseX, Y: motion.PreciseY}
		s.Update()
		return last
	}
	burns := w.Resources.Transient.KrakenBurns

	s.Update()
	last := kill(e)
	settle(true)
	if got := burns(); len(got) != 1 || got[0] != last || w.Components.Kraken.HasEntity(e) {
		t.Fatalf("a killed Kraken left %+v, want its last pose %+v and no Kraken", got, last)
	}
	transient.Update()
	last.Kraken.Time += parameter.GameUpdateInterval.Seconds() * parameter.KrakenBurnThrash
	last.Burn = parameter.GameUpdateInterval.Seconds() / parameter.KrakenBurnDuration.Seconds()
	if got := burns(); len(got) != 1 || got[0] != last {
		t.Fatalf("a tick burnt it to %+v, want %+v", got, last)
	}
	ticks := int(parameter.KrakenBurnDuration / parameter.GameUpdateInterval)
	for range ticks - 3 {
		transient.Update()
	}
	if len(burns()) != 1 {
		t.Fatalf("the burn was through %d ticks into its %d", ticks-2, ticks)
	}
	for range 3 {
		transient.Update()
	}
	if len(burns()) != 0 {
		t.Fatalf("the burn stands %d ticks into its %d", ticks+1, ticks)
	}

	s.spawn(&event.KrakenSpawnRequestPayload{X: 90, Y: 45})
	s.HandleEvent(event.GameEvent{Type: event.EventKrakenCancelRequest})
	settle(true)
	if len(burns()) != 0 || w.Components.Kraken.CountEntities() != 0 {
		t.Fatalf("a cancel left %d burns and %d Krakens", len(burns()), w.Components.Kraken.CountEntities())
	}

	// Its destruction unheard, the Kraken stands as one an install brought back
	s.spawn(&event.KrakenSpawnRequestPayload{X: 90, Y: 45})
	w.Resources.Event.Queue.Consume()
	back := w.Components.Kraken.Entities()[0]
	kill(back)
	settle(false)
	if len(burns()) != 1 {
		t.Fatalf("%d burns for the Kraken killed, want 1", len(burns()))
	}
	transient.Update()
	if len(burns()) != 0 {
		t.Fatal("a Kraken standing again still burns")
	}

	for i := range parameter.KrakenBurnCap + 1 {
		transient.HandleEvent(event.GameEvent{Type: event.EventKrakenBurnRequest, Payload: &component.KrakenBurn{Entity: core.Entity(1000 + i)}})
	}
	if got := burns(); len(got) != parameter.KrakenBurnCap || got[0].Entity != 1001 || got[len(got)-1].Entity != core.Entity(1000+parameter.KrakenBurnCap) {
		t.Fatalf("past the cap the burns are %+v, want the oldest gone", got)
	}
}

// A burning Kraken's legs draw in toward the body as they swing wider about their
// own lines, every leg alike
func TestABurningKrakensLegsDrawInAndSwingWider(t *testing.T) {
	k := component.KrakenComponent{Angle: 0.4, Time: 2}
	const x, y = 90.5, 45.5
	reach, swing := math.Inf(1), 0.0
	for _, burn := range []float64{0, 0.25, 0.5, 0.75, 1} {
		samples := k.AppendTentacleSamples(nil, x, y, burn)
		farthest, widest, legs := 0.0, 0.0, len(samples)/8
		for i, p := range samples {
			dx, dy := p.X-x, (p.Y-y)*parameter.KrakenRowSquash
			farthest = max(farthest, math.Hypot(dx, dy))
			if p.Index > 0 {
				off := math.Remainder(math.Atan2(dy, dx)-k.Angle-float64(i/legs)*math.Pi/4, 2*math.Pi)
				widest = max(widest, math.Abs(off))
			}
		}
		length, amplitude := parameter.KrakenLegLength*(1-burn*parameter.KrakenBurnShrink), parameter.KrakenWiggleAmp+burn*parameter.KrakenBurnSwing
		if len(samples)%8 != 0 || farthest > length+1e-9 || farthest < length-1 || widest > amplitude+1e-9 || widest < 0.9*amplitude {
			t.Fatalf("burnt %v: %d samples reach %.2f of %.2f and swing %.3f of %.3f", burn, len(samples), farthest, length, widest, amplitude)
		}
		if farthest >= reach || widest < swing {
			t.Fatalf("burnt %v the legs reach %.2f after %.2f and swing %.3f after %.3f", burn, farthest, reach, widest, swing)
		}
		reach, swing = farthest, widest
	}
}

func TestKrakenSharesItsSamplesWithTheRenderer(t *testing.T) {
	w, s, e, _ := krakenFixture(t)
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	s.Update()
	k, _ := w.Components.Kraken.GetPtr(e)
	motion, _ := w.Components.Kinetic.GetPtr(e)
	got, ok := w.Resources.KrakenShape.Samples(e, k, motion.PreciseX, motion.PreciseY)
	if !ok || !slices.Equal(got, k.AppendTentacleSamples(nil, motion.PreciseX, motion.PreciseY, 0)) {
		t.Fatalf("the tick's pose has no samples of its own: ok=%v, %d samples", ok, len(got))
	}
	moved := *k
	moved.Angle += 0.01
	if _, ok := w.Resources.KrakenShape.Samples(e, &moved, motion.PreciseX, motion.PreciseY); ok {
		t.Fatal("a pose the system never sampled took its samples")
	}
}

// The footprint lists each cell under the first disk covering it, disks in their
// order and each disk's cells row by row, which is the order members take them in.
func TestKrakenFootprintListsCellsByFirstCoveringDisk(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	for round := range 2000 {
		w, h := 1+rng.IntN(90), 1+rng.IntN(50)
		s := &KrakenSystem{foot: footprint{gridW: w, gridH: h, grid: make([]uint8, w*h)}}
		covered := make([]bool, w*h)
		var want []vmath.Point
		for range 1 + rng.IntN(60) {
			var x, y, radius float64
			switch rng.IntN(3) {
			case 0: // cell centers and corners with whole radii put cells on the rim
				x = float64(rng.IntN(w+10)-5) + vmath.CellCenter*float64(rng.IntN(2))
				y = float64(rng.IntN(h+6)-3) + vmath.CellCenter*float64(rng.IntN(2))
				radius = float64(rng.IntN(5))
			case 1:
				x, y, radius = rng.Float64()*float64(w+20)-10, rng.Float64()*float64(h+10)-5, rng.Float64()*18
			default:
				x, y, radius = rng.Float64()*float64(w), rng.Float64()*float64(h), rng.Float64()*parameter.KrakenLegThickness
			}
			s.addDisk(x, y, radius)
			for cy := max(0, int(y-radius)-2); cy < min(h, int(y+radius)+3); cy++ {
				for cx := max(0, int(x-radius)-2); cx < min(w, int(x+radius)+3); cx++ {
					dx, dy := float64(cx)+vmath.CellCenter-x, (float64(cy)+vmath.CellCenter-y)*parameter.KrakenRowSquash
					if dx*dx+dy*dy <= radius*radius && !covered[cy*w+cx] {
						covered[cy*w+cx] = true
						want = append(want, vmath.Point{X: cx, Y: cy})
					}
				}
			}
		}
		if !slices.Equal(s.foot.cells, want) {
			t.Fatalf("round %d: footprint %v, want %v", round, s.foot.cells, want)
		}
		for i, c := range covered {
			if c != (s.foot.grid[i] == footCovered) {
				t.Fatalf("round %d: grid cell %d covered=%v, grid %d", round, i, c, s.foot.grid[i])
			}
		}
	}
}
