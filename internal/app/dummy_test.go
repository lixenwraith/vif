package app

import (
	"cmp"
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/resource"
)

// TestTheTargetDummyTakesItsHitPointsFromThePads plays the shipped dummy on its
// smallest map: the range lies still, comes back after a pickup, its countdown clear
// of the next row, and gives each drop alone to a cursor walking its lanes; a touched
// pad's target rises once the cursor has left its reach, and the pads return when it
// is gone; a press moves the standing dummy's hit points; energy at 0 brings a drop.
func TestTheTargetDummyTakesItsHitPointsFromThePads(t *testing.T) {
	t.Parallel()
	opts := resource.Options{Dir: soakRoot, Scenario: "dummy"}
	if _, err := resource.ScenarioPath(opts); err != nil {
		t.Skip("dummy scenario not present")
	}
	// The cursor starts on (cx, cy), 2 columns right of the smallest map's center
	const cx, cy = 52, 14
	a, err := NewHeadless(Config{Mode: ModeHeadless, Seed: fixtureSeed, Width: 100, Height: 28, Resources: opts})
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

	// offered waits for the three target pads: 39 wall cells beside the 26 of + and -
	offered := func() {
		t.Helper()
		for range 400 {
			if s := state("dummy"); (s == "OfferLit" || s == "OfferLitAgain") && w.Components.Wall.CountEntities() == 65 {
				return
			}
			a.Tick(1)
		}
		t.Fatalf("the target pads never stood: the dummy region in %s over %d wall cells", state("dummy"), w.Components.Wall.CountEntities())
	}
	// raise touches the pad on a row, which arms its target, steps back inside its reach,
	// where nothing may rise, then out of it
	raise := func(y int, up string) {
		t.Helper()
		move(cx+20, y)
		move(cx+6, y)
		a.Tick(5)
		if s := state("dummy"); s != "ArmedLit" && s != "ArmedLitAgain" {
			t.Fatalf("the pad on row %d touched and the cursor still in reach, the dummy region is in %s, want it armed", y, s)
		}
		move(cx, cy)
		await("dummy", up)
	}

	// The range lies left of the cursor on the rows of the target pads, which stand 20
	// columns right and 9 rows apart, its rod at (cx-36, cy-9); the dummy's own pads
	// stand 20 beyond, 7 rows off
	offered()
	cursor = w.Resources.Player.Slot(0)
	if still, homing := drops(); len(still) != 13 || len(homing) != 0 || len(dummies()) != 0 {
		t.Fatalf("the range laid %d still drops and %d homing about %d dummies, want 13, 0 and none", len(still), len(homing), len(dummies()))
	}

	// A rod charge from the range, its countdown ending above the row below, its drop
	// back three seconds on
	move(cx-36, cy-9)
	if wc, _ := w.Components.Weapon.GetComponent(cursor); wc.Charges[component.WeaponRod] != 1 {
		t.Fatalf("the rod drop gave %d charges", wc.Charges[component.WeaponRod])
	}
	ends := -1
	w.RunSafe(func() {
		w.Components.Splash.Each(func(_ core.Entity, sp *component.SplashComponent) bool {
			if face := &asset.SplashFaces[sp.Font]; sp.Slot == component.SlotTimer && sp.AnchorX == cx-36 && sp.AnchorY == cy-9 {
				_, rows := face.Cells(face.Packed(false))
				ends = sp.AnchorY + sp.OffsetY + rows - 1
			}
			return true
		})
	})
	if ends < cy-9 || ends >= cy-2 {
		t.Fatalf("the taken rod's countdown ends on row %d, want below its cell and above the row below's reach from %d", ends, cy-2)
	}
	move(cx, cy)
	a.Tick(60)
	if still, _ := drops(); len(still) != 13 || slices.ContainsFunc(still, func(l component.LootComponent) bool { return l.Away > 0 }) {
		t.Fatal("the rod drop did not lie back on the range")
	}

	// The dummy rises with its one hit point; + presses as the cursor arrives and
	// again after its countdown, - once
	raise(cy, "DummyUp")
	awaitDummy(1)
	move(cx+40, cy-7)
	awaitDummy(2)
	awaitDummy(3)
	move(cx+40, cy+7)
	awaitDummy(2)

	// Shot down, the dummy gives way to the pads; a swarm and a snake rise and go alike
	w.RunSafe(func() {
		for _, header := range w.Components.Pylon.Entities() {
			for _, m := range pylonMembers(w, header) {
				if c, ok := w.Components.Combat.GetPtr(m); ok {
					c.HitPoints = 0
				}
			}
		}
	})
	offered()
	for _, target := range []struct {
		y      int
		up     string
		count  func() int
		cancel event.EventType
	}{
		{cy - 9, "SwarmUp", w.Components.Swarm.CountEntities, event.EventSwarmCancelRequest},
		{cy + 9, "SnakeUp", w.Components.Snake.CountEntities, event.EventSnakeCancelRequest},
	} {
		raise(target.y, target.up)
		if n := target.count(); n != 1 {
			t.Fatalf("%s holds %d targets, want one", target.up, n)
		}
		a.Context().PushEventOrigin(target.cancel, nil, event.OriginDebug)
		a.Settle()
		offered()
	}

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

	// Rows of drops stand a lane apart, the cursor's own row the middle one: along its
	// column to a lane, along that and in at a drop's column, a walk takes that drop alone
	rows := []struct {
		y, lane int
		kinds   []component.LootType
	}{
		{cy - 9, cy - 5, []component.LootType{component.LootHeat, component.LootRod, component.LootLauncher, component.LootDisruptor}},
		{cy, cy - 5, []component.LootType{component.LootEnergy, component.LootTurret, component.LootEmitter, component.LootGun}},
		{cy + 9, cy + 5, []component.LootType{component.LootGale, component.LootQuad, component.LootChain, component.LootSweep, component.LootBlade}},
	}
	for _, row := range rows {
		for i, kind := range row.kinds {
			x, y := cx, cy
			move(x, y)
			a.Tick(60)
			for _, to := range [][2]int{{x, row.lane}, {cx - 46 + 10*i, row.lane}, {cx - 46 + 10*i, row.y}} {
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
