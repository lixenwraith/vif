package system

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vmath"
)

// boostField is one local cursor at the middle of a wide map and the systems its
// boosts act through; step runs a tick of them and settles what they push
type boostField struct {
	w      *engine.World
	cursor core.Entity
	at     component.PositionComponent
	boost  *BoostSystem
	combat *CombatSystem
	timers engine.System
	tick   uint64
}

func newBoostField(t *testing.T) *boostField {
	t.Helper()
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 200, 80, engine.NewManualClock())
	at := component.PositionComponent{X: w.Positions.Width / 2, Y: w.Positions.Height / 2}
	ready(NewCursorSystem(w)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{X: at.X, Y: at.Y, Control: uint8(component.ControlLocal)}})
	w.Resources.Event.Queue.Consume()
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	return &boostField{w: w, cursor: w.Resources.Player.Slot(0), at: at,
		boost:  ready(NewBoostSystem(w)).(*BoostSystem),
		combat: ready(NewCombatSystem(w)).(*CombatSystem),
		timers: ready(NewTimerSystem(w)),
	}
}

func (f *boostField) light(kind component.BoostKind, d time.Duration) {
	f.boost.HandleEvent(event.GameEvent{Type: event.EventBoostActivate,
		Payload: &event.BoostActivatePayload{Entity: f.cursor, Kind: kind, Duration: d}})
}

func (f *boostField) step() (seen []event.GameEvent) {
	f.tick++
	now := engine.SimTime(f.tick, parameter.GameUpdateInterval)
	f.w.Resources.Time.Update(now, now, parameter.GameUpdateInterval)
	f.timers.Update()
	f.combat.Update()
	f.boost.Update()
	for {
		evs := slices.Clone(f.w.Resources.Event.Queue.Consume())
		if len(evs) == 0 {
			return seen
		}
		for _, ev := range evs {
			f.boost.HandleEvent(ev)
			f.combat.HandleEvent(ev)
		}
		seen = append(seen, evs...)
	}
}

// cell is the cell at an angle on screen and a distance in columns from the cursor
func (f *boostField) cell(angle, dist float64) (int, int) {
	aspect := f.w.Resources.Config.CellAspect
	return f.at.X + int(math.Round(dist*math.Cos(angle))), f.at.Y + int(math.Round(aspect.FromCircular(dist*math.Sin(angle))))
}

// far is a body's distance from the cursor in columns
func (f *boostField) far(e core.Entity) float64 {
	pos, _ := f.w.Positions.GetPosition(e)
	return math.Hypot(float64(pos.X-f.at.X), f.w.Resources.Config.CellAspect.Circular(float64(pos.Y-f.at.Y)))
}

// stand stands one kinetic body of a combat row at an angle and a distance from
// the cursor, a composite's header when a type names one
func (f *boostField) stand(row component.CombatEntityType, angle, dist float64, header ...component.CompositeType) core.Entity {
	x, y := f.cell(angle, dist)
	e := f.w.CreateEntity(core.DomainShared)
	f.w.Positions.SetPosition(e, component.PositionComponent{X: x, Y: y})
	var k component.KineticComponent
	k.PreciseX, k.PreciseY = vmath.Point{X: x, Y: y}.Center()
	f.w.Components.Kinetic.SetComponent(e, k)
	f.w.Components.Combat.SetComponent(e, component.CombatComponent{OwnerEntity: e, CombatEntityType: row, HitPoints: 100})
	for _, typ := range header {
		f.w.Components.Header.SetComponent(e, component.HeaderComponent{Type: typ})
	}
	return e
}

// member stands one member of a composite dx columns from its header, with hit points
// of its own where the body is ablative
func (f *boostField) member(header core.Entity, dx, hp int) core.Entity {
	h, _ := f.w.Components.Header.GetPtr(header)
	at, _ := f.w.Positions.GetPosition(header)
	row, _ := f.w.Components.Combat.GetComponent(header)
	e := f.w.CreateEntity(core.DomainShared)
	f.w.Positions.SetPosition(e, component.PositionComponent{X: at.X + dx, Y: at.Y})
	f.w.Components.Member.SetComponent(e, component.MemberComponent{HeaderEntity: header})
	if hp > 0 {
		f.w.Components.Combat.SetComponent(e, component.CombatComponent{OwnerEntity: header, CombatEntityType: row.CombatEntityType, HitPoints: hp})
	}
	h.MemberEntries = append(h.MemberEntries, component.MemberEntry{Entity: e, OffsetX: dx})
	return e
}

func (f *boostField) hp(e core.Entity) int {
	c, _ := f.w.Components.Combat.GetComponent(e)
	return c.HitPoints
}

// TestAPlacedCursorStandsWardedAndPacifiedInItsGuard: its owner lights the guard as a
// cursor is placed, a peer's cursor's being its own owner's to light; while it burns
// no hit lands on the cursor and it fires nothing, and both do once it has ended
func TestAPlacedCursorStandsWardedAndPacifiedInItsGuard(t *testing.T) {
	f := newBoostField(t)
	weapon := ready(NewWeaponSystem(f.w)).(*WeaponSystem)
	remote := spawnRemoteCursor(t, f.w, 1, f.at.X+30, f.at.Y, 7)
	for slot, cursor := range []core.Entity{f.cursor, remote} {
		f.boost.HandleEvent(event.GameEvent{Type: event.EventCursorSpawned,
			Payload: &event.CursorSpawnedPayload{Entity: cursor, Slot: uint8(slot)}})
	}
	own, _ := f.w.Components.Boost.GetPtr(f.cursor)
	if peer, _ := f.w.Components.Boost.GetPtr(remote); own.Remaining[component.BoostGuard] != parameter.BoostGuardDuration || peer.Lit(component.BoostGuard) {
		t.Fatalf("placed, the cursor's guard burns %v and its peer's %v, want %v and none",
			own.Remaining[component.BoostGuard], peer.Remaining[component.BoostGuard], parameter.BoostGuardDuration)
	}

	arms, _ := f.w.Components.Weapon.GetPtr(f.cursor)
	acts := func() (struck, fired bool) {
		f.w.Resources.Event.Queue.Consume()
		strikeCursor(f.w, f.cursor, component.CursorDamage{EnergyDrain: 10, HeatDelta: -10})
		struck = len(f.w.Resources.Event.Queue.Consume()) != 0
		arms.MainFireCooldown = 0
		weapon.fire(f.cursor)
		return struck, arms.MainFireCooldown != 0
	}
	if struck, fired := acts(); struck || fired {
		t.Fatalf("in its guard the cursor was struck %t and fired %t, want neither", struck, fired)
	}
	for own.Lit(component.BoostGuard) {
		f.step()
	}
	if struck, fired := acts(); !struck || !fired || f.tick != uint64(parameter.BoostGuardDuration/parameter.GameUpdateInterval) {
		t.Fatalf("%d ticks on, its guard ended, the cursor was struck %t and fired %t, want both after %v",
			f.tick, struck, fired, parameter.BoostGuardDuration)
	}
}

// TestABoostTakenAgainStartsOver: a boost drop lights its kind for the kind's whole
// time, and another taken while it burns starts that over where a surge, a reward
// earned again, burns longer, as any kind extended does, on from how long it has burned
func TestABoostTakenAgainStartsOver(t *testing.T) {
	f := newBoostField(t)
	loot := ready(NewLootSystem(f.w)).(*LootSystem)
	take := func() {
		loot.spawnLootWithBurst(component.LootGale, f.at.X, f.at.Y, 0, 0, f.cursor, component.LootComponent{})
		drops := f.w.Components.Loot.GetAllEntities()
		drop, _ := f.w.Components.Loot.GetPtr(drops[0])
		loot.collectLoot(f.cursor, drops[0], drop)
		f.step()
	}
	b, _ := f.w.Components.Boost.GetPtr(f.cursor)

	take()
	for range 40 {
		f.step()
	}
	burnt := b.Remaining[component.BoostGale]
	take()
	if whole := parameter.BoostGaleDuration; burnt != whole-40*parameter.GameUpdateInterval || b.Remaining[component.BoostGale] != whole {
		t.Fatalf("a gale burnt down to %v burns %v once taken again, want its whole %v", burnt, b.Remaining[component.BoostGale], whole)
	}

	for range 2 {
		f.boost.HandleEvent(event.GameEvent{Type: event.EventBoostReward, Payload: &event.BoostRewardPayload{Entity: f.cursor}})
	}
	if got, want := b.Remaining[component.BoostSurge], parameter.BoostBaseDuration+parameter.BoostExtensionDuration; got != want {
		t.Fatalf("a surge earned twice burns %v, want %v", got, want)
	}
	f.step()
	f.boost.HandleEvent(event.GameEvent{Type: event.EventBoostExtend, Payload: &event.BoostExtendPayload{Entity: f.cursor, Kind: component.BoostGale, Duration: time.Minute}})
	if run := b.Run(component.BoostGale); run != parameter.GameUpdateInterval || b.Remaining[component.BoostGale] != parameter.BoostGaleDuration+time.Minute-run {
		t.Fatalf("a gale extended a minute burns %v, having burned %v, want its own time and the minute, %v into it",
			b.Remaining[component.BoostGale], run, parameter.GameUpdateInterval)
	}
}

// throws is the throws a gale's arms asked for in a tick, by body
func throws(evs []event.GameEvent) map[core.Entity]int {
	thrown := map[core.Entity]int{}
	for _, ev := range evs {
		if p, ok := ev.Payload.(*event.CombatAttackDirectRequestPayload); ok && p.AttackType == component.CombatAttackGale {
			thrown[p.TargetEntity]++
		}
	}
	return thrown
}

// TestAGalesArmThrowsEachBodyInReachOnceByItsMassAndDistance: over a turn each arm
// throws a body once, one wide enough to lie under two too, along the wind and out from
// the cursor, unhurt: the lighter the faster and a Kraken still shoved, the farther out
// the slower; one past the reach, and one nothing moves, it leaves, asking no throw
func TestAGalesArmThrowsEachBodyInReachOnceByItsMassAndDistance(t *testing.T) {
	f := newBoostField(t)
	reach := component.WindReach(f.w.Resources.Config.MapWidth, f.w.Resources.Config.MapHeight)
	near := parameter.PlayerShieldRadius + 2
	drain := f.stand(component.CombatEntityDrain, 0.3, near)
	quasar := f.stand(component.CombatEntityQuasar, 0.9, near)
	kraken := f.stand(component.CombatEntityKraken, 1.7, near)
	outer := f.stand(component.CombatEntityDrain, 0.1, reach-1)
	beyond := f.stand(component.CombatEntityDrain, 0.1, reach+3)
	pylon := f.stand(component.CombatEntityPylon, 2.5, near)
	wide := f.stand(component.CombatEntitySwarm, math.Pi, near+10, component.CompositeTypeUnit)
	for dx := -10; dx <= 10; dx++ {
		f.member(wide, dx, 0)
	}
	f.light(component.BoostGale, 0)

	aspect := f.w.Resources.Config.CellAspect
	count, speed := map[core.Entity]int{}, map[core.Entity]float64{}
	for range int(parameter.BoostGalePeriod / parameter.GameUpdateInterval) {
		for e, n := range throws(f.step()) {
			count[e] += n
			k, _ := f.w.Components.Kinetic.GetPtr(e)
			pos, _ := f.w.Positions.GetPosition(e)
			// As the screen shows them, rows as tall as they are
			dx, dy, vx, vy := float64(pos.X-f.at.X), aspect.Circular(float64(pos.Y-f.at.Y)), k.VelX, aspect.Circular(k.VelY)
			if vx*dx+vy*dy <= 0 || vy*dx-vx*dy <= 0 || f.hp(e) != 100 {
				t.Fatalf("a body at (%+.0f, %+.0f) was thrown (%.1f, %.1f) with %d hit points, want out and clockwise, unhurt",
					dx, dy, vx, vy, f.hp(e))
			}
			speed[e] += math.Hypot(vx, vy) / parameter.BoostGaleArms
			k.VelX, k.VelY = 0, 0
		}
	}
	for _, e := range []core.Entity{drain, quasar, kraken, outer, wide} {
		if count[e] != parameter.BoostGaleArms {
			t.Fatalf("over a turn a body in reach was thrown %d times, want once by each of %d arms", count[e], parameter.BoostGaleArms)
		}
	}
	if len(count) != 5 {
		t.Fatalf("over a turn %d bodies were thrown, want none of the one past the reach (%d) and the pylon (%d)", len(count), count[beyond], count[pylon])
	}
	if !(speed[drain] > 1.5*speed[quasar] && speed[quasar] > 5*speed[kraken] && speed[kraken] > 0 && speed[drain] > 1.5*speed[outer]) {
		t.Fatalf("a drain, a quasar and a Kraken thrown at %.0f, %.0f and %.0f, a drain at the reach at %.0f, want each well slower than the first",
			speed[drain], speed[quasar], speed[kraken], speed[outer])
	}
}

// TestABodyAheadOfTheArmThatThrewItIsThrownByTheNext: a throw outruns the arm that
// made it, which reaches the body again and passes it by, on a copy of the system too,
// and the arm behind throws it
func TestABodyAheadOfTheArmThatThrewItIsThrownByTheNext(t *testing.T) {
	f := newBoostField(t)
	angle, dist, ahead := 0.5, 20.0, 0.8
	body := f.stand(component.CombatEntityDrain, angle, dist)
	f.light(component.BoostGale, 0)
	next := func(limit time.Duration) time.Duration {
		for waited := parameter.GameUpdateInterval; waited <= limit; waited += parameter.GameUpdateInterval {
			if throws(f.step())[body] != 0 {
				return waited
			}
		}
		return 0
	}
	spacing := parameter.BoostGalePeriod / parameter.BoostGaleArms
	if next(spacing+parameter.GameUpdateInterval) == 0 {
		t.Fatalf("no arm threw a body within the %v between two", spacing)
	}
	x, y := f.cell(angle+ahead, dist)
	f.w.Positions.SetPosition(body, component.PositionComponent{X: x, Y: y})
	record, err := f.boost.SaveLocal()
	f.boost = ready(NewBoostSystem(f.w)).(*BoostSystem)
	if err == nil {
		err = f.boost.LoadLocal(record)
	}
	if err != nil {
		t.Fatal(err)
	}
	// Its own arm comes round to it a share of a turn on, the next one a spacing later
	own := time.Duration(ahead / vmath.TwoPi * float64(parameter.BoostGalePeriod))
	if waited := next(own + spacing + 2*parameter.GameUpdateInterval); waited < own+spacing/2 {
		t.Fatalf("%v on, the arm that threw a body threw it again; want the next one, some %v on", waited, own+spacing)
	}
}

// TestAGaleTurnsRedGlyphsToBlossomAsItsWindReachesThem: the loose red glyphs turn as
// its front passes, the nearer first and the whole map within BoostGaleFront, one that
// reddens later as an arm passes it; other colors, gold, a composite's letters, a
// protected glyph and one behind rock stand
func TestAGaleTurnsRedGlyphsToBlossomAsItsWindReachesThem(t *testing.T) {
	f := newBoostField(t)
	glyph := func(domain core.Domain, x, y int, typ component.GlyphType) core.Entity {
		e := f.w.CreateEntity(domain)
		f.w.Positions.SetPosition(e, component.PositionComponent{X: x, Y: y})
		f.w.Components.Glyph.SetComponent(e, component.GlyphComponent{Rune: 'a', Type: typ, Level: component.GlyphNormal})
		return e
	}
	near := glyph(core.DomainPlayer, f.at.X+15, f.at.Y, component.GlyphRed)
	corner := glyph(core.DomainPlayer, 0, 0, component.GlyphRed)
	later := glyph(core.DomainPlayer, f.w.Positions.Width-1, 1, component.GlyphGreen)
	stand := []core.Entity{glyph(core.DomainPlayer, f.at.X+16, f.at.Y, component.GlyphBlue), glyph(core.DomainShared, f.at.X+17, f.at.Y, component.GlyphRed)}
	member := glyph(core.DomainPlayer, f.at.X+18, f.at.Y, component.GlyphRed)
	f.w.Components.Member.SetComponent(member, component.MemberComponent{HeaderEntity: f.cursor})
	guarded := glyph(core.DomainPlayer, f.at.X+19, f.at.Y, component.GlyphRed)
	f.w.Components.Protection.SetComponent(guarded, component.ProtectionComponent{Mask: component.ProtectFromParticle})
	hidden := glyph(core.DomainPlayer, f.at.X+20, f.at.Y, component.GlyphRed)
	spawnWall(f.w, f.at.X+20, f.at.Y)
	stand = append(stand, member, guarded, hidden)

	turned := map[core.Entity]time.Duration{}
	at := time.Duration(0)
	run := func(d time.Duration) {
		for end := at + d; at < end; {
			at += parameter.GameUpdateInterval
			for _, ev := range f.step() {
				if p, ok := ev.Payload.(*event.DeathRequestPayload); ok && p.Behavior == component.ParticleBlossom {
					for _, e := range p.Entities {
						turned[e] = at
						f.w.DestroyEntity(e)
					}
				}
			}
		}
	}
	f.light(component.BoostGale, 0)
	run(parameter.BoostGaleFront)
	if !(turned[near] > 0 && turned[near] < turned[corner]) || len(turned) != 2 {
		t.Fatalf("as the front crossed the map the near glyph turned %v on and the corner's %v, %d in all, want both, the near one first",
			turned[near], turned[corner], len(turned))
	}
	g, _ := f.w.Components.Glyph.GetPtr(later)
	g.Type = component.GlyphRed
	run(parameter.BoostGalePeriod/parameter.BoostGaleArms + parameter.GameUpdateInterval)
	if turned[later] == 0 || len(turned) != 3 {
		t.Fatalf("a glyph that reddened later turned: %t, and %d in all; want it and no other", turned[later] != 0, len(turned))
	}
	for _, e := range stand {
		if !f.w.Components.Glyph.HasEntity(e) {
			t.Fatal("a glyph no gale turns turned")
		}
	}
}

// TestABladeKillsWhatItTouchesButAWardedBody: a blade takes every hit point of a
// body it touches, of an ablative body only the cells it touches, and none of one
// its species wards
func TestABladeKillsWhatItTouchesButAWardedBody(t *testing.T) {
	f := newBoostField(t)
	spec := &component.BoostSpecs[component.BoostBlade]
	orbit, apart := spec.Orbit*parameter.PlayerShieldRadius, vmath.TwoPi/float64(spec.Bodies)
	past := orbit + spec.Width*parameter.PlayerShieldRadius + 2
	whole := f.stand(component.CombatEntitySwarm, 0.2, orbit)
	warded := f.stand(component.CombatEntitySwarm, 2*apart+0.2, orbit)
	ward, _ := f.w.Components.Combat.GetPtr(warded)
	ward.Status[component.StatusWard].Remaining = time.Minute

	pylon := f.stand(component.CombatEntityPylon, 0.4, past, component.CompositeTypeAblative)
	header, _ := f.w.Components.Header.GetPtr(pylon)
	var cells [2]core.Entity
	for i, dist := range [2]float64{orbit, past} {
		cells[i] = f.stand(component.CombatEntityPylon, 0.4, dist)
		f.w.Components.Kinetic.RemoveEntity(cells[i])
		f.w.Components.Member.SetComponent(cells[i], component.MemberComponent{HeaderEntity: pylon})
		header.MemberEntries = append(header.MemberEntries, component.MemberEntry{Entity: cells[i]})
	}
	f.light(component.BoostBlade, 0)
	f.step()

	if f.hp(whole) != 0 || f.hp(warded) != 100 {
		t.Fatalf("touched, a body holds %d hit points and a warded one %d, want 0 and 100", f.hp(whole), f.hp(warded))
	}
	if f.hp(cells[0]) != 0 || f.hp(cells[1]) != 100 {
		t.Fatalf("an ablative body's touched cell holds %d hit points and its other %d, want 0 and 100", f.hp(cells[0]), f.hp(cells[1]))
	}
}

// TestASweepsRayEndsAtTheFirstWall: a body a ray crosses dies, however far, one it
// passed over between two ticks too, and one behind a wall on its ray stands
func TestASweepsRayEndsAtTheFirstWall(t *testing.T) {
	f := newBoostField(t)
	spec := &component.BoostSpecs[component.BoostSweep]
	tick := parameter.GameUpdateInterval
	angle := spec.Turn(tick)
	open := f.stand(component.CombatEntitySwarm, angle, 60)
	passed := f.stand(component.CombatEntitySwarm, spec.Turn(tick-tick/parameter.BoostSweepSteps), 60)
	hidden := f.stand(component.CombatEntitySwarm, angle+math.Pi, 60)
	x, y := f.cell(angle+math.Pi, 40)
	for dy := -6; dy <= 6; dy++ {
		spawnWall(f.w, x, y+dy)
	}
	f.light(component.BoostSweep, 0)
	f.step()

	if f.hp(open) != 0 || f.hp(passed) != 0 || f.hp(hidden) != 100 {
		t.Fatalf("on a ray a body holds %d hit points, one it passed over %d and one behind a wall %d, want 0, 0 and 100",
			f.hp(open), f.hp(passed), f.hp(hidden))
	}
}

// TestAQuadMultipliesTheHitsOfTheFamiliesItScales: a hit of a scaled family carries
// the quad's scale and takes that many times its damage; another family's, and
// every hit once it has ended, carry 1, and a tune sets what its next grant scales
func TestAQuadMultipliesTheHitsOfTheFamiliesItScales(t *testing.T) {
	f := newBoostField(t)
	scale := func(attack component.CombatAttackType) int { return int(damageScale(f.w, f.cursor, attack)) }
	dealt := func() int {
		body := f.stand(component.CombatEntitySwarm, 0, 30)
		f.combat.applyHitDirect(&event.CombatAttackDirectRequestPayload{
			AttackType: component.CombatAttackTracer, OwnerEntity: f.cursor, OriginEntity: f.cursor,
			TargetEntity: body, HitEntity: body, Scale: damageScale(f.w, f.cursor, component.CombatAttackTracer),
		})
		f.w.Resources.Event.Queue.Consume()
		return 100 - f.hp(body)
	}
	bare := dealt()
	if want := profile.Attack(component.CombatAttackTracer, component.CombatEntityCursor, component.CombatEntitySwarm).DamageValue; bare != want || bare == 0 {
		t.Fatalf("a tracer deals %d, want its profile's %d", bare, want)
	}

	f.light(component.BoostQuad, 0)
	lightning, gale := scale(component.CombatAttackLightning), scale(component.CombatAttackGale)
	if got := dealt(); got != parameter.BoostQuadScale*bare || lightning != parameter.BoostQuadScale || gale != 1 {
		t.Fatalf("under a quad a tracer deals %d, lightning scales %d and a gale %d, want %d, %d and 1",
			got, lightning, gale, parameter.BoostQuadScale*bare, parameter.BoostQuadScale)
	}

	f.boost.HandleEvent(event.GameEvent{Type: event.EventBoostTuneRequest, Payload: &event.BoostTunePayload{
		Kind: component.BoostQuad, Scale: 2, Attacks: component.AttackMaskOf(component.CombatAttackTracer)}})
	if scale(component.CombatAttackTracer) != parameter.BoostQuadScale {
		t.Fatal("a tune changed a quad already lit")
	}
	f.light(component.BoostQuad, 2*parameter.GameUpdateInterval)
	if got, lightning := dealt(), scale(component.CombatAttackLightning); got != 2*bare || lightning != 1 {
		t.Fatalf("tuned to twice a tracer's, a quad's tracer deals %d and lightning scales %d, want %d and 1", got, lightning, 2*bare)
	}
	f.step()
	f.step()
	if got := dealt(); got != bare {
		t.Fatalf("a quad ended, a tracer deals %d, want %d", got, bare)
	}
}

// TestAChainBitesAndHaulsEveryUnshieldedBodyInReachToItsRing: a body nearer than the
// ring is drawn out to it and a farther one in within the chain's time, each bitten once,
// all a drain holds and its cursor's kill, an ablative one on its nearest member, whose
// loss it outlives; one out of reach and one its species shields stand unhurt, and each
// chain ends as dust, dark as none other is
func TestAChainBitesAndHaulsEveryUnshieldedBodyInReachToItsRing(t *testing.T) {
	f := newBoostField(t)
	f.at = component.PositionComponent{X: 21, Y: f.at.Y} // room on its right for the whole reach
	f.w.Positions.SetPosition(f.cursor, f.at)
	particles := ready(NewParticleSystem(f.w)).(*ParticleSystem)
	ring := parameter.BoostChainRing * parameter.PlayerShieldRadius
	near := f.stand(component.CombatEntitySwarm, 0.3, 8, component.CompositeTypeUnit)
	distant := f.stand(component.CombatEntitySwarm, 0.1, parameter.BoostChainReach-5, component.CompositeTypeUnit)
	beyond := f.stand(component.CombatEntitySwarm, 0, parameter.BoostChainReach+10, component.CompositeTypeUnit)
	shielded := f.stand(component.CombatEntityQuasar, 0.6, 40, component.CompositeTypeUnit)
	f.w.Components.Quasar.SetComponent(shielded, component.QuasarComponent{IsShielded: true})
	drain := f.stand(component.CombatEntityDrain, 6, 30)
	f.w.Components.Drain.SetComponent(drain, component.DrainComponent{})
	held, _ := f.w.Components.Combat.GetPtr(drain)
	held.HitPoints = parameter.CombatInitialHPDrain
	circle := f.stand(component.CombatEntityStorm, 0.2, 60, component.CompositeTypeAblative)
	held, _ = f.w.Components.Combat.GetPtr(circle)
	held.HitPoints = 0
	bitten, spared := f.member(circle, -3, parameter.CombatDamageChain), f.member(circle, 3, parameter.CombatDamageChain)

	f.light(component.BoostChain, 0)
	if n := f.w.Components.Chain.CountEntities(); n != 4 {
		t.Fatalf("%d chains thrown, want one at each of the four bodies in reach", n)
	}
	var motes []event.ParticleSpawnEntry
	for range int(parameter.BoostChainLife/parameter.GameUpdateInterval) + 1 {
		for _, ev := range f.step() {
			if p, ok := ev.Payload.(*event.BatchPayload[event.ParticleSpawnEntry]); ok {
				motes = append(motes, p.Entries...)
				particles.HandleEvent(ev)
			}
		}
	}

	if math.Abs(f.far(near)-ring) > 1 || math.Abs(f.far(distant)-ring) > 1 || math.Abs(f.far(circle)-ring) > 1 {
		t.Fatalf("hauled, the near body stands %.1f columns off, the far one %.1f and the circle %.1f, want all at the ring's %.0f",
			f.far(near), f.far(distant), f.far(circle), ring)
	}
	if f.hp(bitten) != 0 || f.hp(spared) != parameter.CombatDamageChain {
		t.Fatalf("the circle's nearest member holds %d hit points and its farthest %d, want the first bitten alone", f.hp(bitten), f.hp(spared))
	}
	if math.Abs(f.far(beyond)-(parameter.BoostChainReach+10)) > 1 || math.Abs(f.far(shielded)-40) > 1 {
		t.Fatalf("a body out of reach stands %.1f columns off and a shielded one %.1f, want them where they stood", f.far(beyond), f.far(shielded))
	}
	if bit := 100 - parameter.CombatDamageChain; f.hp(near) != bit || f.hp(distant) != bit || f.hp(beyond) != 100 || f.hp(shielded) != 100 {
		t.Fatalf("the hauled bodies hold %d and %d hit points, the others %d and %d, want %d, and 100 of those no chain bit",
			f.hp(near), f.hp(distant), f.hp(beyond), f.hp(shielded), bit)
	}
	if held, _ := f.w.Components.Combat.GetPtr(drain); held.HitPoints != 0 || held.LastDamagedBy != f.cursor {
		t.Fatalf("a bitten drain holds %d hit points, credited to %v, want none, the cursor's kill", held.HitPoints, held.LastDamagedBy)
	}
	if dust := f.w.Components.Particle.CountEntities(); f.w.Components.Chain.CountEntities() != 0 || dust == 0 || dust != len(motes) ||
		slices.ContainsFunc(motes, func(m event.ParticleSpawnEntry) bool { return m.Level != component.GlyphDark }) {
		t.Fatalf("%d chains stand over %d dust of %d motes, want no chain and each mote dark dust", f.w.Components.Chain.CountEntities(), dust, len(motes))
	}
}

// TestAChainThrowsSixTimesFiveSecondsApart: a chain boost throws as it lights and
// again each BoostChainEvery it burns, BoostChainThrows times in all, and burns
// until the last throw's chains are dust
func TestAChainThrowsSixTimesFiveSecondsApart(t *testing.T) {
	f := newBoostField(t)
	f.stand(component.CombatEntitySwarm, 2.5, 60, component.CompositeTypeUnit)
	f.light(component.BoostChain, 0)
	thrown, at := f.boost.statChains.Load(), []time.Duration{0}
	ticks := int(parameter.BoostChainDuration / parameter.GameUpdateInterval)
	for tick := 1; tick <= ticks+1; tick++ {
		f.step()
		now := time.Duration(tick) * parameter.GameUpdateInterval
		if n := f.boost.statChains.Load(); n != thrown {
			thrown, at = n, append(at, now)
		}
		if b, _ := f.w.Components.Boost.GetComponent(f.cursor); b.Lit(component.BoostChain) != (tick < ticks) {
			t.Fatalf("%v after it lit a chain boost is lit %v, want it out from %v", now, !(tick < ticks), parameter.BoostChainDuration)
		}
	}
	var want []time.Duration
	for k := range parameter.BoostChainThrows {
		want = append(want, time.Duration(k)*parameter.BoostChainEvery)
	}
	if !slices.Equal(at, want) || thrown != parameter.BoostChainThrows {
		t.Fatalf("a chain boost threw %d chains, at %v, want one at each of %v", thrown, at, want)
	}
	if n := f.w.Components.Chain.CountEntities(); n != 0 {
		t.Fatalf("%d chains outlived the boost that threw them", n)
	}
}

// TestABoostThatShattersBurstsItsShardsWhereItEnded: a guard or a quad ending on any
// rostered cursor, a peer's as its state arrives, bursts shards about that cursor on
// this screen; a kind that leaves nothing bursts none
func TestABoostThatShattersBurstsItsShardsWhereItEnded(t *testing.T) {
	f := newBoostField(t)
	remote := spawnRemoteCursor(t, f.w, 1, f.at.X+50, f.at.Y, 7)
	peer, _ := f.w.Components.Boost.GetPtr(remote)
	// bursts is how many shards a tick burst, and the column they center on
	bursts := func() (n int, x float64) {
		for _, ev := range f.step() {
			if p, ok := ev.Payload.(*event.BatchPayload[component.EffectCell]); ok && ev.Type == event.EventSpiritScatterRequest {
				for _, c := range p.Entries {
					n, x = n+1, x+float64(c.X)
				}
			}
		}
		return n, x / float64(max(n, 1))
	}

	f.light(component.BoostGale, 2*parameter.GameUpdateInterval)
	f.light(component.BoostQuad, 3*parameter.GameUpdateInterval)
	peer.Remaining[component.BoostGuard] = time.Second
	for range 2 {
		if n, _ := bursts(); n != 0 {
			t.Fatalf("a gale burning and ending burst %d shards, want none", n)
		}
	}
	if n, x := bursts(); n == 0 || math.Abs(x-float64(f.at.X)) > 1 {
		t.Fatalf("a quad ending burst %d shards about column %.1f, want some about its cursor's %d", n, x, f.at.X)
	}
	peer.Remaining[component.BoostGuard] = 0
	if n, x := bursts(); n == 0 || math.Abs(x-float64(f.at.X+50)) > 1 {
		t.Fatalf("a peer's guard ending burst %d shards about column %.1f, want some about its cursor's %d", n, x, f.at.X+50)
	}
}

// TestACopyOfTheBoostSystemBurstsOnlyTheShardsItsSourceOwed: a system loaded from
// another's record, as a journal's opening loads one, holds what each slot had lit
// there: a kind still burning on its source bursts as it ends on the copy, and one
// that ended there is no end to a copy whose own boot had lit it
func TestACopyOfTheBoostSystemBurstsOnlyTheShardsItsSourceOwed(t *testing.T) {
	f := newBoostField(t)
	b, _ := f.w.Components.Boost.GetPtr(f.cursor)
	bursts := func() (n int) {
		for _, ev := range f.step() {
			if ev.Type == event.EventSpiritScatterRequest {
				n++
			}
		}
		return n
	}
	load := func(into, from *BoostSystem) {
		t.Helper()
		record, err := from.SaveLocal()
		if err == nil {
			err = into.LoadLocal(record)
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	f.light(component.BoostGuard, 2*parameter.GameUpdateInterval)
	bursts()
	source := f.boost
	f.boost = ready(NewBoostSystem(f.w)).(*BoostSystem)
	load(f.boost, source)
	if n := bursts(); n != 1 {
		t.Fatalf("a guard burning on its source ended on the copy in %d bursts, want one", n)
	}

	source, f.boost = f.boost, ready(NewBoostSystem(f.w)).(*BoostSystem)
	f.light(component.BoostGuard, 0)
	bursts()
	b.Remaining[component.BoostGuard] = 0
	load(f.boost, source)
	if n := bursts(); n != 0 {
		t.Fatalf("a guard that ended on its source burst %d times on a copy that had lit its own, want none", n)
	}
}
