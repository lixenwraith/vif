package system

import (
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
)

// devourerFixture is a Devourer risen on a 120 by 40 map, its cursors parked in the
// middle the bezel leaves open
func devourerFixture(t *testing.T) (*engine.World, *DevourerSystem, core.Entity) {
	t.Helper()
	w, first, second := testCursorWorld(t)
	w.SetupMap(120, 40, false, false, false)
	w.Resources.Time.DeltaTime = parameter.GameUpdateInterval
	for _, cursor := range []core.Entity{first, second} {
		w.Positions.SetPosition(cursor, component.PositionComponent{X: 60, Y: 20})
	}
	s := ready(NewDevourerSystem(w)).(*DevourerSystem)
	s.HandleEvent(event.GameEvent{Type: event.EventDevourerSpawnRequest, Payload: &event.DevourerSpawnRequestPayload{}})
	if w.Components.Devourer.CountEntities() != 1 {
		t.Fatal("no Devourer rose")
	}
	w.Resources.Event.Queue.Consume()
	return w, s, w.Components.Devourer.Entities()[0]
}

// stepDevourer runs n ticks of the system alone, returning what they pushed
func stepDevourer(w *engine.World, s *DevourerSystem, n int) (pushed []event.GameEvent) {
	for range n {
		s.Update()
		pushed = append(pushed, w.Resources.Event.Queue.Consume()...)
	}
	return pushed
}

// grown runs a fixture past its creep
func grown(w *engine.World, s *DevourerSystem) {
	stepDevourer(w, s, int(parameter.DevourerCreep/parameter.GameUpdateInterval)+1)
}

// TestADevourerCreepsInFromTheEdgesToABezel: it rises a band along every edge and
// over its creep reaches a bezel its share of the shorter side thick, give or take
// its walls' reach, the middle left open, a member on each cell it covers; on a map
// this size each frame of its creep's first half covers more cells than the last
func TestADevourerCreepsInFromTheEdgesToABezel(t *testing.T) {
	w, s, e := devourerFixture(t)
	cfg := w.Resources.Config
	if !s.body.covers(0, cfg.MapHeight/2) || !s.body.covers(cfg.MapWidth/2, 0) || s.body.covers(5, cfg.MapHeight/2) {
		t.Fatal("it did not rise as a band along the edges")
	}
	d, _ := w.Components.Devourer.GetPtr(e)
	for covered, frame := len(s.body.cells), d.Frame(); d.Grown() < 1; {
		if stepDevourer(w, s, 1); d.Frame() == frame {
			continue
		}
		if d.Grown() <= 0.5 && len(s.body.cells) <= covered {
			t.Fatalf("frame %d covers %d cells, the one before %d", d.Frame(), len(s.body.cells), covered)
		}
		covered, frame = len(s.body.cells), d.Frame()
	}
	stepDevourer(w, s, 1)
	bezel := parameter.DevourerBezel * min(float64(cfg.MapWidth), 2*float64(cfg.MapHeight))
	reach := parameter.DevourerSwell + parameter.DevourerBreath
	for _, r := range parameter.DevourerRipples {
		reach += r.Amp
	}
	reach *= bezel
	left, right := int(bezel-reach)-1, int(bezel+reach)+1
	top, bottom := int((bezel-reach)/2)-1, int((bezel+reach)/2)+1
	if !s.body.covers(left, cfg.MapHeight/2) || s.body.covers(right, cfg.MapHeight/2) ||
		!s.body.covers(cfg.MapWidth/2, top) || s.body.covers(cfg.MapWidth/2, bottom) ||
		!s.body.covers(0, 0) || s.body.covers(cfg.MapWidth/2, cfg.MapHeight/2) {
		t.Fatalf("a bezel %.1f thick within %.1f is not what stands", bezel, reach)
	}
	header, _ := w.Components.Header.GetComponent(e)
	standing := 0
	for _, m := range header.MemberEntries {
		if pos, ok := w.Positions.GetPosition(m.Entity); ok {
			standing++
			if !s.body.covers(pos.X, pos.Y) {
				t.Fatalf("a member stands off the body at %d,%d", pos.X, pos.Y)
			}
		}
	}
	if standing != len(s.body.cells) {
		t.Fatalf("%d members stand on %d covered cells", standing, len(s.body.cells))
	}
}

// TestADevourersHitboxStepsWithItsFrame: a tick inside a frame moves no member, and
// each frame's footprint is the shape its frame builds, which moves as frames pass
func TestADevourersHitboxStepsWithItsFrame(t *testing.T) {
	w, s, e := devourerFixture(t)
	grown(w, s)
	d, _ := w.Components.Devourer.GetPtr(e)
	cfg := w.Resources.Config
	positions := func() map[core.Entity]component.PositionComponent {
		header, _ := w.Components.Header.GetComponent(e)
		out := make(map[core.Entity]component.PositionComponent, len(header.MemberEntries))
		for _, m := range header.MemberEntries {
			if pos, ok := w.Positions.GetPosition(m.Entity); ok {
				out[m.Entity] = pos
			}
		}
		return out
	}
	moved := false
	var shape component.DevourerShape
	for range 40 {
		frame, before := d.Frame(), positions()
		stepDevourer(w, s, 1)
		after := positions()
		if d.Frame() == frame {
			for m, pos := range before {
				if after[m] != pos {
					t.Fatalf("frame %d: a tick inside it moved a member", frame)
				}
			}
			continue
		}
		shape.Build(d.Seed, d.Frame(), d.Grown(), cfg.MapWidth, cfg.MapHeight)
		for y := range cfg.MapHeight {
			for x := range cfg.MapWidth {
				if s.body.covers(x, y) != shape.Covers(x, y) {
					t.Fatalf("frame %d: cell %d,%d covered %v, its shape %v", d.Frame(), x, y, s.body.covers(x, y), shape.Covers(x, y))
				}
			}
		}
		moved = moved || len(after) != len(before)
		for m, pos := range before {
			moved = moved || after[m] != pos
		}
	}
	if !moved {
		t.Fatal("twenty frames left the walls where they stood")
	}
}

// TestAnOmenFormsAGutAlongItsRayAndFourAtMost: an omen lights on the Devourer's
// first tick, before it has crept in, and the next as each gut forms; each ends in
// a gut of its own hit points hanging between the walls it named, over the open
// space alone, and none lights while four guts stand
func TestAnOmenFormsAGutAlongItsRayAndFourAtMost(t *testing.T) {
	w, s, e := devourerFixture(t)
	d, _ := w.Components.Devourer.GetPtr(e)
	omen := int(parameter.DevourerOmen / parameter.GameUpdateInterval)
	if stepDevourer(w, s, 1); d.Grown() >= 1 {
		t.Fatal("the Devourer rose already crept in")
	}
	for slot := range parameter.DevourerGutCap {
		lit := d.Omen
		if lit.Remaining != parameter.DevourerOmen {
			t.Fatalf("slot %d: the omen has %v to run, want it lit this tick", slot, lit.Remaining)
		}
		stepDevourer(w, s, omen)
		gut := d.Guts[slot]
		g, ok := w.Components.DevourerGut.GetComponent(gut)
		combat, _ := w.Components.Combat.GetComponent(gut)
		if !ok || g.From != lit.From || g.To != lit.To || combat.HitPoints != parameter.DevourerGutHP {
			t.Fatalf("slot %d: the omen ended in %+v at %d hit points", slot, g, combat.HitPoints)
		}
		header, _ := w.Components.Header.GetComponent(gut)
		standing := 0
		for _, m := range header.MemberEntries {
			if pos, ok := w.Positions.GetPosition(m.Entity); ok {
				standing++
				if s.body.covers(pos.X, pos.Y) {
					t.Fatalf("slot %d: a gut member stands on the body at %d,%d", slot, pos.X, pos.Y)
				}
			}
		}
		if standing == 0 {
			t.Fatalf("slot %d: the gut stands on no cell", slot)
		}
	}
	if stepDevourer(w, s, 1); d.Omen.Remaining > 0 {
		t.Fatal("an omen lit with four guts standing")
	}
}

// formGut runs a fixture until its next gut forms, which it returns
func formGut(t *testing.T, w *engine.World, s *DevourerSystem, d *component.DevourerComponent) core.Entity {
	t.Helper()
	stood := d.Guts
	for range 1 + int(parameter.DevourerOmen/parameter.GameUpdateInterval) {
		stepDevourer(w, s, 1)
		for slot, gut := range d.Guts {
			if gut != 0 && gut != stood[slot] {
				return gut
			}
		}
	}
	t.Fatal("no gut formed")
	return 0
}

// TestACutGutFadesAndFreesItsSlotUncounted: a gut shot through fades where it hung
// and is no kill, and with four standing the omen of the one to take its slot
// lights that tick
func TestACutGutFadesAndFreesItsSlotUncounted(t *testing.T) {
	w, s, e := devourerFixture(t)
	d, _ := w.Components.Devourer.GetPtr(e)
	for range parameter.DevourerGutCap {
		formGut(t, w, s, d)
	}
	gut := d.Guts[2]
	combat, _ := w.Components.Combat.GetPtr(gut)
	combat.HitPoints = 0
	faded := false
	for _, ev := range stepDevourer(w, s, 1) {
		if p, ok := ev.Payload.(*event.CompositeDestroyRequestPayload); ok && p.HeaderEntity == gut {
			faded = p.Effect == component.DeathFadeout
		}
		if ev.Type == event.EventSpeciesKilled {
			t.Fatal("a cut gut counted as a kill")
		}
	}
	if !faded || d.Guts[2] != 0 || d.Omen.Remaining != parameter.DevourerOmen {
		t.Fatalf("a cut gut faded %v, its slot holds %d, and the next omen has %v to run", faded, d.Guts[2], d.Omen.Remaining)
	}
}

// TestOnlyItsGutsWoundADevourer: its body is no target and no blast's, so it loses
// what its guts lose, no more than each had, credited to the gut's attacker, a blast
// on a gut naming its middle member struck; a gut cut on its last hit points kills
// it that tick, the gut ending once, and the kill is the cutter's though another gut
// is nicked in that tick
func TestOnlyItsGutsWoundADevourer(t *testing.T) {
	w, s, e := devourerFixture(t)
	d, _ := w.Components.Devourer.GetPtr(e)
	gut := formGut(t, w, s, d)
	cursor := w.Resources.Player.Slot(0)
	combat := ready(NewCombatSystem(w)).(*CombatSystem)
	explosion := ready(NewExplosionSystem(w)).(*ExplosionSystem)
	body, _ := w.Components.Combat.GetPtr(e)
	if _, _, ok := CombatTargetAt(w, 0, w.Resources.Config.MapHeight/2, position.ScopeAll, 0, cursor); ok {
		t.Fatal("a body cell is a target")
	}
	for _, a := range FindNearestTargets(w, 60.5, 20.5, 4, position.ScopeAll, cursor) {
		if a.Target != gut {
			t.Fatalf("nearest target %d, want the gut %d", a.Target, gut)
		}
	}
	explosion.HandleEvent(event.GameEvent{Type: event.EventExplosionRequest, Payload: &event.ExplosionRequestPayload{
		Entity: cursor, X: 2, Y: 2, Radius: 6, Attack: component.CombatAttackExplosion,
	}})
	for _, ev := range w.Resources.Event.Queue.Consume() {
		if p, ok := ev.Payload.(*event.CombatAttackAreaRequestPayload); ok && p.TargetEntity == e {
			t.Fatal("a blast named the body")
		}
		combat.HandleEvent(ev)
	}
	if body.HitPoints != parameter.DevourerInitialHP {
		t.Fatalf("the body took %d", parameter.DevourerInitialHP-body.HitPoints)
	}

	header, _ := w.Components.Header.GetComponent(gut)
	var hits []core.Entity
	for _, m := range header.MemberEntries[:10] {
		hits = append(hits, m.Entity)
	}
	combat.applyHitArea(&event.CombatAttackAreaRequestPayload{
		AttackType: component.CombatAttackExplosion, OriginEntity: cursor, OwnerEntity: cursor, TargetEntity: gut, HitEntities: hits,
	})
	g, _ := w.Components.Combat.GetPtr(gut)
	lost := parameter.DevourerGutHP - g.HitPoints
	stepDevourer(w, s, 1)
	if lost <= 0 || body.HitPoints != parameter.DevourerInitialHP-lost || body.LastDamagedBy != cursor || g.HitEntity != hits[len(hits)/2] {
		t.Fatalf("the gut lost %d at %d, the body %d, credited to %d", lost, g.HitEntity, parameter.DevourerInitialHP-body.HitPoints, body.LastDamagedBy)
	}

	body.HitPoints, g.HitPoints = g.HitPoints+100, -500
	if stepDevourer(w, s, 1); body.HitPoints != 100 || d.Guts[0] != 0 {
		t.Fatalf("a gut shot past nothing left the body %d, its slot %d", body.HitPoints, d.Guts[0])
	}
	gut = formGut(t, w, s, d)
	formGut(t, w, s, d)
	g, _ = w.Components.Combat.GetPtr(gut)
	nicked, _ := w.Components.Combat.GetPtr(d.Guts[1])
	g.HitPoints, g.LastDamagedBy = 0, cursor
	nicked.HitPoints, nicked.LastDamagedBy = nicked.HitPoints-5, w.Resources.Player.Slot(1)
	fades, killer := 0, core.Entity(0)
	for _, ev := range stepDevourer(w, s, 1) {
		switch p := ev.Payload.(type) {
		case *event.CompositeDestroyRequestPayload:
			if p.HeaderEntity == gut {
				fades++
			}
		case *event.SpeciesKilledPayload:
			killer = p.KillerEntity
		}
	}
	if killer != cursor || fades != 1 || body.HitPoints != 0 {
		t.Fatalf("killed by %d, the gut ended %d times, the body holds %d", killer, fades, body.HitPoints)
	}
}

// TestAKilledDevourerDropsFromTheOpenSpaceAndRecedes: its kill names the map's
// middle, where its drops burst from, its body draws back from how far it had grown,
// and its guts fade with it
func TestAKilledDevourerDropsFromTheOpenSpaceAndRecedes(t *testing.T) {
	w, s, e := devourerFixture(t)
	grown(w, s)
	d, _ := w.Components.Devourer.GetPtr(e)
	gut := formGut(t, w, s, d)
	combat, _ := w.Components.Combat.GetPtr(e)
	combat.HitPoints = 0
	cfg := w.Resources.Config
	var killed, receded, body, guts bool
	for _, ev := range stepDevourer(w, s, 1) {
		switch p := ev.Payload.(type) {
		case *event.SpeciesKilledPayload:
			killed = p.Species == component.SpeciesDevourer && p.X == cfg.MapWidth/2 && p.Y == cfg.MapHeight/2
		case *component.DevourerRecede:
			receded = p.Entity == e && p.Grown == 1 && p.Width == cfg.MapWidth
		case *event.CompositeDestroyRequestPayload:
			body = body || p.HeaderEntity == e
			guts = guts || p.HeaderEntity == gut && p.Effect == component.DeathFadeout
		}
	}
	if !killed || !receded || !body || !guts {
		t.Fatalf("killed %v, receded %v, body ended %v, gut faded %v", killed, receded, body, guts)
	}
}

// TestTheFleshTakesWhatComesToStandInIt: what is set down in flesh that stands
// already goes that tick, a glyph, a nugget and a drop at rest in a flash of what they
// showed and a data species killed by nobody, in the body and in a gut alike; a drop
// flying home passes, and what stands in the open stays
func TestTheFleshTakesWhatComesToStandInIt(t *testing.T) {
	w, s, e := devourerFixture(t)
	death := ready(NewDeathSystem(w)).(*DeathSystem)
	grown(w, s)
	d, _ := w.Components.Devourer.GetPtr(e)
	gut, _ := w.Components.Header.GetComponent(formGut(t, w, s, d))
	hung, _ := w.Positions.GetPosition(gut.MemberEntries[0].Entity)
	open := component.PositionComponent{X: 60, Y: 19}
	if w.Positions.Devoured(vmath.CellFootprint.At(open.X, open.Y)) {
		t.Fatalf("the flesh stands on %v, which the test takes for open", open)
	}
	stand := func(domain core.Domain, at component.PositionComponent) core.Entity {
		e := w.CreateEntity(domain)
		w.Positions.SetPosition(e, at)
		return e
	}
	drop := func(at component.PositionComponent, still bool) core.Entity {
		e := stand(core.DomainPlayer, at)
		w.Components.Loot.SetComponent(e, component.LootComponent{Look: component.LootLook{Rune: 'L'}, Still: still})
		// As every drop wears it, which keeps the other species off
		w.Components.Protection.SetComponent(e, component.ProtectionComponent{Mask: component.ProtectFromSpecies})
		return e
	}
	runner := func(at component.PositionComponent) core.Entity {
		e := stand(core.DomainShared, at)
		w.Components.Behavior.SetComponent(e, component.BehaviorComponent{})
		w.Components.Combat.SetComponent(e, component.CombatComponent{HitPoints: 100, LastDamagedBy: w.Resources.Player.Slot(0)})
		return e
	}
	for _, in := range []component.PositionComponent{{X: 1, Y: 20}, hung} {
		glyph, nugget := stand(core.DomainPlayer, in), stand(core.DomainPlayer, in)
		w.Components.Glyph.SetComponent(glyph, component.GlyphComponent{Rune: 'g', Type: component.GlyphBlue})
		w.Components.Nugget.SetComponent(nugget, component.NuggetComponent{})
		w.Components.Sigil.SetComponent(nugget, component.SigilComponent{Rune: 'n'})
		want := []core.Entity{glyph, nugget, drop(in, true)}
		drop(in, false)
		drop(open, true)
		dead, spared := runner(in), runner(open)
		var gone []core.Entity
		for _, ev := range stepDevourer(w, s, 1) {
			if p, ok := ev.Payload.(*event.DeathRequestPayload); ok {
				gone = append(gone, p.Entities...)
				death.HandleEvent(ev)
			}
		}
		flashed := ""
		for _, ev := range w.Resources.Event.Queue.Consume() {
			if p, ok := ev.Payload.(*event.BatchPayload[component.EffectCell]); ok && ev.Type == event.EventFlashSpawnBatchRequest {
				for _, cell := range p.Entries {
					flashed += string(cell.Rune)
				}
			}
		}
		if !slices.Equal(gone, want) || flashed != "gnL" {
			t.Fatalf("at %v the flesh took %v in a flash of %q, want the glyph, the nugget and the drop at rest %v", in, gone, flashed, want)
		}
		if c, _ := w.Components.Combat.GetPtr(dead); c.HitPoints != 0 || c.LastDamagedBy != 0 {
			t.Fatalf("at %v a data species holds %d hit points, credited to %d, want it dead by nobody", in, c.HitPoints, c.LastDamagedBy)
		}
		if c, _ := w.Components.Combat.GetPtr(spared); c.HitPoints != 100 {
			t.Fatalf("a data species in the open lost %d", 100-c.HitPoints)
		}
		w.DestroyEntitiesBatch([]core.Entity{dead, spared})
	}
}

// TestADevourerStrikesWhatItTouchesOnceATick: a bare cursor on its body pays its heat
// and a shield reaching its body and a gut pays its drain, once a tick each
func TestADevourerStrikesWhatItTouchesOnceATick(t *testing.T) {
	w, s, e := devourerFixture(t)
	grown(w, s)
	d, _ := w.Components.Devourer.GetPtr(e)
	gut := formGut(t, w, s, d)
	first, second := w.Resources.Player.Slot(0), w.Resources.Player.Slot(1)
	w.Positions.SetPosition(first, component.PositionComponent{X: 0, Y: 0})
	// The second stands on the gut's cell nearest a wall, its shield reaching both
	header, _ := w.Components.Header.GetComponent(gut)
	near, best := component.PositionComponent{}, 1e9
	for _, m := range header.MemberEntries {
		pos, ok := w.Positions.GetPosition(m.Entity)
		if !ok {
			continue
		}
		if depth := -s.shape.Depth(float64(pos.X)+0.5, 2*float64(pos.Y)+1); depth < best {
			near, best = pos, depth
		}
	}
	w.Positions.SetPosition(second, near)
	w.Components.Shield.SetComponent(second, component.ShieldComponent{Active: true, Radius: 6})
	heat, drain := 0, 0
	for _, ev := range stepDevourer(w, s, 1) {
		switch p := ev.Payload.(type) {
		case *event.HeatAddRequestPayload:
			if p.Entity == first && p.Delta == -parameter.DevourerDamageHeat {
				heat++
			}
		case *event.ShieldDrainRequestPayload:
			if p.Entity == second && p.Value == parameter.DevourerShieldDrain {
				drain++
			}
		}
	}
	if heat != 1 || drain != 1 {
		t.Fatalf("a tick struck the bare cursor %d times and the shield %d", heat, drain)
	}
}
