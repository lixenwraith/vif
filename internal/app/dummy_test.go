package app

import (
	"cmp"
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/resource"
)

// TestTheTargetDummyTakesItsHitPointsFromThePads plays the shipped dummy on its
// smallest map: the range lies still, comes back after a pickup and gives each drop
// alone to a cursor walking its lanes; a pad press moves the standing dummy's hit
// points at once and again after its countdown; a dummy shot down rises on its spot
// once the cursor has stood there and left its shield's reach; energy at 0 brings a drop.
func TestTheTargetDummyTakesItsHitPointsFromThePads(t *testing.T) {
	t.Parallel()
	opts := resource.Options{Dir: soakRoot, Scenario: "dummy"}
	if _, err := resource.ScenarioPath(opts); err != nil {
		t.Skip("dummy scenario not present")
	}
	a, err := NewHeadless(Config{Mode: ModeHeadless, Seed: fixtureSeed, Width: 120, Height: 44, Resources: opts})
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	defer a.Close()

	w := a.World()
	state := func(region string) string { return w.Resources.Status.Strings.Get("fsm." + region + ".state").Load() }
	await := func(region, want string) {
		t.Helper()
		for range 200 {
			if state(region) == want {
				return
			}
			a.Tick(1)
		}
		t.Fatalf("%s stayed in %s, never reached %s", region, state(region), want)
	}
	// Each standing pylon's member hit points
	dummies := func() (hp [][]int) {
		w.RunSafe(func() {
			for _, header := range w.Components.Pylon.Entities() {
				var members []int
				for _, m := range pylonMembers(w, header) {
					c, _ := w.Components.Combat.GetComponent(m)
					members = append(members, c.HitPoints)
				}
				hp = append(hp, members)
			}
		})
		return hp
	}
	// One dummy stands with every member at want hit points within a countdown's span
	awaitDummy := func(want int) {
		t.Helper()
		var hp [][]int
		for range 100 {
			if hp = dummies(); len(hp) == 1 && len(hp[0]) > 0 && !slices.ContainsFunc(hp[0], func(v int) bool { return v != want }) {
				return
			}
			a.Tick(1)
		}
		t.Fatalf("the dummies stand at %v, want one at %d hit points", hp, want)
	}
	var cursor core.Entity
	move := func(x, y int) {
		t.Helper()
		a.Context().PushEventOrigin(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{Entity: cursor, X: x, Y: y}, event.OriginDebug)
		a.Settle()
		a.Tick(1)
	}
	drops := func() (still, homing []component.LootComponent) {
		w.RunSafe(func() {
			w.Components.Loot.Each(func(_ core.Entity, l *component.LootComponent) bool {
				if l.Still {
					still = append(still, *l)
				} else {
					homing = append(homing, *l)
				}
				return true
			})
		})
		return still, homing
	}

	// The cursor starts on (68, 22), 8 columns right of the map's center: the range
	// left, its rod at (20, 2), the dummy at (88, 22), the pads at (112, 15) and (112, 29)
	await("dummy", "DummyUp")
	awaitDummy(1)
	cursor = w.Resources.Player.Slot(0)
	if still, homing := drops(); len(still) != 13 || len(homing) != 0 {
		t.Fatalf("the range laid %d still drops and %d homing, want 13 and 0", len(still), len(homing))
	}
	if n := w.Components.Wall.CountEntities(); n != 26 {
		t.Fatalf("the pads stand on %d wall cells, want two frames of 12 and their signs", n)
	}

	// A rod charge from the range, its drop back three seconds on
	move(20, 2)
	if wc, _ := w.Components.Weapon.GetComponent(cursor); wc.Charges[component.WeaponRod] != 1 {
		t.Fatalf("the rod drop gave %d charges", wc.Charges[component.WeaponRod])
	}
	move(68, 22)
	a.Tick(60)
	if still, _ := drops(); len(still) != 13 || slices.ContainsFunc(still, func(l component.LootComponent) bool { return l.Away > 0 }) {
		t.Fatal("the rod drop did not lie back on the range")
	}

	// + presses as the cursor arrives and again after its countdown, - once
	move(112, 15)
	awaitDummy(2)
	awaitDummy(3)
	move(112, 29)
	awaitDummy(2)

	// Shot down, the dummy waits for the cursor on its spot and rises as it leaves
	w.RunSafe(func() {
		for _, header := range w.Components.Pylon.Entities() {
			for _, m := range pylonMembers(w, header) {
				if c, ok := w.Components.Combat.GetPtr(m); ok {
					c.HitPoints = 0
				}
			}
		}
	})
	await("dummy", "DummyDown")
	move(88, 22)
	await("dummy", "DummyArmed")
	move(80, 22)
	if state("dummy") != "DummyArmed" || len(dummies()) != 0 {
		t.Fatal("the dummy rose with the cursor's shield still over its spot")
	}
	move(68, 22)
	await("dummy", "DummyUp")
	awaitDummy(2)

	// Energy at 0 brings one drop from the dummy's center, homing on the cursor
	a.Context().PushEventOrigin(event.EventEnergySetRequest, &event.EnergySetPayload{Entity: cursor}, event.OriginDebug)
	a.Settle()
	await("player", "PlayerRecharge")
	if _, homing := drops(); len(homing) != 1 || homing[0].Type != component.LootEnergy {
		t.Fatalf("energy at 0 brought %d homing drops", len(homing))
	}
	await("player", "PlayerActive")
	if e, _ := w.Components.Energy.GetComponent(cursor); e.Current <= 0 {
		t.Fatalf("the energy drop left the cursor at %d energy", e.Current)
	}

	// Rows of drops stand a lane apart, the cursor's own row in the lower: up its column
	// to a lane, along it and in at a drop's column, a walk takes that drop alone
	rows := []struct {
		y, lane int
		kinds   []component.LootType
	}{
		{2, 9, []component.LootType{component.LootHeat, component.LootRod, component.LootLauncher, component.LootDisruptor}},
		{16, 22, []component.LootType{component.LootEnergy, component.LootTurret, component.LootEmitter, component.LootGun}},
		{30, 22, []component.LootType{component.LootGale, component.LootQuad, component.LootChain, component.LootSweep, component.LootBlade}},
	}
	for _, row := range rows {
		for i, kind := range row.kinds {
			x, y := 68, 22
			move(x, y)
			a.Tick(60)
			for _, to := range [][2]int{{x, row.lane}, {6 + 14*i, row.lane}, {6 + 14*i, row.y}} {
				for x != to[0] || y != to[1] {
					x, y = x+cmp.Compare(to[0], x), y+cmp.Compare(to[1], y)
					move(x, y)
				}
			}
			var taken []component.LootType
			still, _ := drops()
			for _, l := range still {
				if l.Away > 0 {
					taken = append(taken, l.Type)
				}
			}
			if !slices.Equal(taken, []component.LootType{kind}) {
				t.Fatalf("the walk to the %s drop took %v", component.LootSpecs[kind].Name, taken)
			}
		}
	}
}

// pylonMembers lists a pylon's member entities
func pylonMembers(w *engine.World, header core.Entity) (members []core.Entity) {
	h, _ := w.Components.Header.GetComponent(header)
	for _, m := range h.MemberEntries {
		if m.Entity != 0 {
			members = append(members, m.Entity)
		}
	}
	return members
}
