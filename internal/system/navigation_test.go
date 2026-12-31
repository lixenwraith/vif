package system

import (
	"bytes"
	"encoding/json"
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
	"github.com/lixenwraith/vmath"
)

// Navigation re-testing only the cells the wall log names stands where one
// re-reading every cell each tick does: the walls, every tier's passability and
// grid, every field, the phase it captures and how it steers, through walls
// spawned, destroyed and moved, a cursor moving and a cave scrolling
func TestNavigationOnTheWallLogStandsAsAWholeReread(t *testing.T) {
	for seed := range uint64(4) {
		rng := rand.New(rand.NewPCG(seed, 11))
		world := engine.NewWorld()
		engine.NewGameContextWithClock(world, 81, 30, engine.NewManualClock())
		walls := ready(NewWallSystem(world)).(*WallSystem)
		cfg := world.Resources.Config
		if seed%2 == 0 {
			walls.HandleEvent(event.GameEvent{Type: event.EventCaveStart, Payload: &event.CaveStartPayload{
				Seed: seed + 3, Speed: 8, MinGap: 9, MaxGap: 18, MinWall: 2, Wavelength: 24, Swing: 5, Detail: 1, Ramp: 30,
			}})
		}
		world.Resources.Time.DeltaTime = 50 * time.Millisecond
		ready(NewCursorSystem(world)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
			Payload: &event.CursorSpawnRequestPayload{X: 10, Y: cfg.MapHeight / 2, Control: uint8(component.ControlLocal)}})
		world.Resources.Event.Queue.Consume()
		var navs, wallEs []core.Entity
		for i := range 8 {
			x, y := 16+rng.IntN(cfg.MapWidth-24), 3+rng.IntN(cfg.MapHeight-6)
			e := newBody(world, x, y, 4, 2)
			if i%2 == 1 {
				e = world.CreateEntity(core.DomainShared)
				world.Positions.SetPosition(e, component.PositionComponent{X: x, Y: y})
			}
			world.Components.Navigation.SetComponent(e, component.NavigationComponent{Footprint: vmath.Footprint{Width: 4 - 3*(i%2), Height: 2 - i%2}})
			navs = append(navs, e)
		}
		spawn := func() {
			e := world.CreateEntity(core.DomainShared)
			world.Positions.SetPosition(e, component.PositionComponent{X: rng.IntN(cfg.MapWidth), Y: rng.IntN(cfg.MapHeight)})
			world.Components.Wall.SetComponent(e, component.WallComponent{BlockMask: component.WallBlockKinetic})
			wallEs = append(wallEs, e)
		}
		for range 80 {
			spawn()
		}
		logged := ready(NewNavigationSystem(world)).(*NavigationSystem)
		reread := ready(NewNavigationSystem(world)).(*NavigationSystem)
		cursor := world.Resources.Player.Slot(0)
		for tick := range 240 {
			switch r := rng.IntN(10); {
			case r < 3:
				for range 1 + rng.IntN(5) {
					spawn()
				}
			case r < 5 && len(wallEs) > 0:
				for range 1 + rng.IntN(5) {
					i := rng.IntN(len(wallEs))
					world.DestroyEntity(wallEs[i])
					wallEs = slices.Delete(wallEs, i, i+1)
				}
			case r < 7 && len(wallEs) > 0:
				for range 1 + rng.IntN(5) {
					e := wallEs[rng.IntN(len(wallEs))]
					if pos, ok := world.Positions.GetPosition(e); ok {
						world.Positions.Move(e, component.PositionComponent{
							X: min(max(pos.X+rng.IntN(3)-1, 0), cfg.MapWidth-1), Y: min(max(pos.Y+rng.IntN(3)-1, 0), cfg.MapHeight-1)})
					}
				}
			case r == 7:
				if pos, ok := world.Positions.GetPosition(cursor); ok {
					world.Positions.Move(cursor, component.PositionComponent{
						X: min(max(pos.X+rng.IntN(5)-2, 0), cfg.MapWidth-1), Y: min(max(pos.Y+rng.IntN(3)-1, 0), cfg.MapHeight-1)})
				}
			}
			walls.Update()
			world.Resources.Event.Queue.Consume()

			logged.Update()
			var steer []component.NavigationComponent
			for _, e := range navs {
				n, _ := world.Components.Navigation.GetComponent(e)
				steer = append(steer, n)
			}
			reread.wallsSeq = 0 // a lost log: every cell is read again
			reread.Update()
			for i, e := range navs {
				if n, _ := world.Components.Navigation.GetComponent(e); n != steer[i] {
					t.Fatalf("seed %d tick %d: navigator %d steers %+v on the log, %+v on a reread", seed, tick, i, steer[i], n)
				}
			}
			if !slices.Equal(logged.walls.Words, reread.walls.Words) || logged.gen != reread.gen || len(logged.tiers) != len(reread.tiers) {
				t.Fatalf("seed %d tick %d: walls, generations or tiers differ", seed, tick)
			}
			for i, lt := range logged.tiers {
				rt := reread.tiers[i]
				if lt.foot != rt.foot || lt.gen != rt.gen || lt.pass != nil && !slices.Equal(lt.pass.Bits().Words, rt.pass.Bits().Words) {
					t.Fatalf("seed %d tick %d: tier %d differs", seed, tick, i)
				}
				for y := range cfg.MapHeight {
					for x := range cfg.MapWidth {
						if lt.grid.Blocked(x, y) != rt.grid.Blocked(x, y) {
							t.Fatalf("seed %d tick %d: tier %d's grid differs at (%d,%d)", seed, tick, i, x, y)
						}
					}
				}
			}
			a, _ := logged.SaveShared()
			b, _ := reread.SaveShared()
			if !bytes.Equal(a, b) {
				t.Fatalf("seed %d tick %d: captured phases differ\n  log:    %s\n  reread: %s", seed, tick, a, b)
			}
			if tick%8 != 0 {
				continue
			}
			for id, g := range logged.groups {
				for tier := range logged.tiers {
					f, o := logged.flow(g, tier), reread.flow(reread.groups[id], tier)
					for y := range cfg.MapHeight {
						for x := range cfg.MapWidth {
							if f.GetDirection(x, y) != o.GetDirection(x, y) || f.GetDistance(x, y) != o.GetDistance(x, y) {
								t.Fatalf("seed %d tick %d: group %d field on tier %d differs at (%d,%d)", seed, tick, id, tier, x, y)
							}
						}
					}
				}
			}
		}
	}
}

// A body the eye's footprint does not hold steers by a tier of its own, which its
// field and a route graph requested for it both search, so neither leads through a
// gap only the eye fits; an install derives the tier from the capture naming it
func TestABodyTheEyeDoesNotHoldRoutesByATierOfItsOwn(t *testing.T) {
	world := engine.NewWorld()
	engine.NewGameContextWithClock(world, 60, 30, engine.NewManualClock())
	ready(NewCursorSystem(world)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{X: 50, Y: 7, Control: uint8(component.ControlLocal)}})
	world.Resources.Event.Queue.Consume()
	narrow, wide := func(y int) bool { return y >= 5 && y <= 8 }, func(y int) bool { return y >= 18 && y <= 26 }
	for y := range 30 {
		if !narrow(y) && !wide(y) {
			wall := world.CreateEntity(core.DomainShared)
			world.Positions.SetPosition(wall, component.PositionComponent{X: 30, Y: y})
			world.Components.Wall.SetComponent(wall, component.WallComponent{BlockMask: component.WallBlockKinetic})
		}
	}
	big := vmath.Footprint{Width: 7, Height: 5, HeaderX: 3, HeaderY: 2}
	body := world.CreateEntity(core.DomainShared)
	world.Positions.SetPosition(body, component.PositionComponent{X: 12, Y: 7})
	world.Components.Navigation.SetComponent(body, component.NavigationComponent{Footprint: big})
	nav := ready(NewNavigationSystem(world)).(*NavigationSystem)
	nav.Update()

	tier := nav.tierOf(big)
	if tier < 2 {
		t.Fatalf("the 7x5 body rides tier %d, want one of its own", tier)
	}
	own, eye := nav.flow(nav.groups[0], tier), nav.flow(nav.groups[0], 1)
	if own.GetDistance(30, 7) >= 0 || own.GetDistance(30, 22) < 0 || eye.GetDistance(30, 7) < 0 {
		t.Fatal("the body's field leads through the gap only the eye fits, or not through the wide one")
	}
	nav.handleRouteGraphRequest(&event.RouteGraphRequestPayload{RouteGraphID: 9, SourceX: 12, SourceY: 7, Footprint: big})
	rg := world.Resources.RouteGraph.Get(9)
	if rg == nil || rg.Footprint != big || !nav.routeGraphFresh(rg, 0) {
		t.Fatal("no fresh route graph for the body the request named")
	}
	for _, r := range rg.Routes {
		for y := range 30 {
			if narrow(y) && r.Field.GetDistance(30, y) >= 0 {
				t.Fatalf("route %d leads through the gap only the eye fits", r.ID)
			}
		}
	}

	phase, _ := nav.SaveShared()
	joiner := ready(NewNavigationSystem(world)).(*NavigationSystem)
	if err := joiner.LoadShared(phase); err != nil {
		t.Fatal(err)
	}
	again, _ := joiner.SaveShared()
	if !bytes.Equal(phase, again) || joiner.tierOf(big) != tier || !slices.Equal(joiner.tiers[tier].pass.Bits().Words, nav.tiers[tier].pass.Bits().Words) {
		t.Fatal("an install did not derive the tier its capture names")
	}
}

// TestANavigationRecordNoRunLeavesIsRefused: a record names the groups and bodies this
// system could keep, no more of either than a run holds, a route graph a gateway at
// most, and targets no map is far from, or it is refused with nothing of it written.
func TestANavigationRecordNoRunLeavesIsRefused(t *testing.T) {
	world := engine.NewWorld()
	engine.NewGameContextWithClock(world, 60, 30, engine.NewManualClock())
	ready(NewCursorSystem(world)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{X: 50, Y: 7, Control: uint8(component.ControlLocal)}})
	world.Resources.Event.Queue.Consume()
	world.Components.Gateway.SetComponent(world.CreateEntity(core.DomainShared), component.GatewayComponent{RouteDistID: 9})
	nav := ready(NewNavigationSystem(world)).(*NavigationSystem)
	nav.HandleEvent(event.GameEvent{Type: event.EventTargetGroupUpdate, Payload: &event.TargetGroupUpdatePayload{
		GroupID: 3, Type: component.TargetPosition, PosX: math.MaxInt, PosY: math.MinInt}})
	nav.Update()
	nav.handleRouteGraphRequest(&event.RouteGraphRequestPayload{RouteGraphID: 9, SourceX: 12, SourceY: 7})
	good, _ := nav.SaveShared()
	if at := nav.targets[3].Targets[0]; at.PosX != component.CellMax || at.PosY != component.CellMin {
		t.Fatalf("a target set off every map stands at %+v", at)
	}
	if err := nav.LoadShared(good); err != nil || world.Resources.RouteGraph.Get(9) == nil {
		t.Fatalf("the record a run leaves: %v", err)
	}
	wide := vmath.Footprint{Width: parameter.BehaviorFootprintMax + 1, Height: 1}
	bodies := func(n int) (fields []navFieldPhase) {
		for i := range n {
			foot := vmath.Footprint{Width: i%parameter.BehaviorFootprintMax + 1, Height: i/parameter.BehaviorFootprintMax + 1}
			fields = append(fields, navFieldPhase{Footprint: foot})
		}
		return fields
	}
	for i, bad := range []func(s *navSnapshot){
		func(s *navSnapshot) { s.Groups[0].GroupID = component.MaxTargetGroups + parameter.MaxPlayers },
		func(s *navSnapshot) { s.Groups[0].Fields[0].Footprint = wide },
		func(s *navSnapshot) { s.Groups[0].Fields = bodies(maxTiers + 1) },
		func(s *navSnapshot) {
			s.Groups[0].Fields[0].LastTargets = make([]vmath.Point, parameter.MaxTargetsPerGroup+1)
		},
		func(s *navSnapshot) { s.Routes[0].Footprint = wide },
		func(s *navSnapshot) { s.Routes = append(s.Routes, s.Routes[0]) },
		func(s *navSnapshot) { s.Targets[0].GroupID = component.MaxTargetGroups },
		func(s *navSnapshot) { s.Targets[0].State.Count = parameter.MaxTargetsPerGroup + 1 },
		func(s *navSnapshot) { s.Targets[0].State.Count = -1 },
		func(s *navSnapshot) { s.Targets[1].State.Targets[0].PosX = component.CellMax + 1 },
		func(s *navSnapshot) { s.Targets[1].State.Targets[0].PosY = component.CellMin - 1 },
	} {
		var snap navSnapshot
		if err := json.Unmarshal(good, &snap); err != nil {
			t.Fatal(err)
		}
		snap.RouteRebuildTicks++
		bad(&snap)
		record, _ := json.Marshal(snap)
		if err := nav.LoadShared(record); err == nil {
			t.Errorf("record %d loaded", i)
		}
		if held, _ := nav.SaveShared(); !bytes.Equal(held, good) {
			t.Fatalf("record %d left the system at\n%s\nwant\n%s", i, held, good)
		}
	}
	var most navSnapshot
	most.Groups = []navGroupPhase{{Fields: bodies(maxTiers)}}
	record, _ := json.Marshal(most)
	if err := nav.LoadShared(record); err != nil {
		t.Fatalf("a record of every tier a run could keep: %v", err)
	}
}

// TestANavigatorOfNoGroupTakesTheCursors: a system that lost its cursors' group, to a
// removal or a record without it, makes it again for the body that steers by it.
func TestANavigatorOfNoGroupTakesTheCursors(t *testing.T) {
	world := engine.NewWorld()
	engine.NewGameContextWithClock(world, 60, 30, engine.NewManualClock())
	ready(NewCursorSystem(world)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{X: 50, Y: 7, Control: uint8(component.ControlLocal)}})
	world.Resources.Event.Queue.Consume()
	for y := range 20 {
		wall := world.CreateEntity(core.DomainShared)
		world.Positions.SetPosition(wall, component.PositionComponent{X: 30, Y: y})
		world.Components.Wall.SetComponent(wall, component.WallComponent{BlockMask: component.WallBlockKinetic})
	}
	body := world.CreateEntity(core.DomainShared)
	world.Positions.SetPosition(body, component.PositionComponent{X: 12, Y: 7})
	world.Components.Navigation.SetComponent(body, component.NavigationComponent{Footprint: vmath.CellFootprint})
	nav := ready(NewNavigationSystem(world)).(*NavigationSystem)
	nav.HandleEvent(event.GameEvent{Type: event.EventTargetGroupRemove, Payload: &event.TargetGroupRemovePayload{GroupID: 0}})
	nav.Update()
	nav.Update()
	if got, _ := world.Components.Navigation.GetComponent(body); got.FlowX == 0 && got.FlowY == 0 {
		t.Fatal("the body steers by no field")
	}
}

// A body asking to flee is read a way from the cursors: a goal further from them
// than it stands, round a wall the way they would come, and the point on its way it
// steers at; the goal holds while it keeps asking and drops the tick it stops. No
// field toward the cursors is computed on its tier for it, only theirs it flees.
func TestAFleeingBodyIsReadAWayFromTheCursors(t *testing.T) {
	world := engine.NewWorld()
	engine.NewGameContextWithClock(world, 80, 30, engine.NewManualClock())
	ready(NewCursorSystem(world)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{X: 10, Y: 15, Control: uint8(component.ControlLocal)}})
	world.Resources.Event.Queue.Consume()
	for y := 5; y < 30; y++ {
		wall := world.CreateEntity(core.DomainShared)
		world.Positions.SetPosition(wall, component.PositionComponent{X: 25, Y: y})
		world.Components.Wall.SetComponent(wall, component.WallComponent{BlockMask: component.WallBlockKinetic})
	}
	foot := vmath.Footprint{Width: 4, Height: 2}
	body := newBody(world, 35, 15, 4, 2)
	world.Components.Navigation.SetComponent(body, component.NavigationComponent{Footprint: foot, Flee: true})
	nav := ready(NewNavigationSystem(world)).(*NavigationSystem)
	nav.Update()

	n, _ := world.Components.Navigation.GetPtr(body)
	if n.Flee || n.FleeUntil == 0 {
		t.Fatalf("the ask stands %v with no goal read (until %d)", n.Flee, n.FleeUntil)
	}
	threat := nav.flow(nav.groups[0], 0)
	goal := vmath.Point{X: n.FleeGoalX, Y: n.FleeGoalY}
	if from, to := threat.GetDistance(35, 15), threat.GetDistance(goal.X, goal.Y); goal.X <= 25 || to <= from {
		t.Fatalf("the goal %v lies %d from the cursor, the body %d", goal, to, from)
	}
	steer := vmath.PointAt(n.FleeX, n.FleeY)
	_, goalWay, _ := nav.fleeing.Score(goal)
	if _, way, ok := nav.fleeing.Score(steer); !ok || way < min(parameter.NavFleeAhead, goalWay) || way > goalWay {
		t.Fatalf("the body steers at %v, %d along a way of %d", steer, way, goalWay)
	}
	if tier := nav.tierOf(foot); nav.groups[0].fields[tier].cache.IsValid() || !threat.IsValid() {
		t.Fatal("a field toward the cursors was computed on the fleeing body's tier, or the cursors' own was not")
	}

	n.Flee = true
	nav.Update()
	if n.FleeGoalX != goal.X || n.FleeGoalY != goal.Y {
		t.Fatalf("asking again moved the goal from %v to (%d,%d)", goal, n.FleeGoalX, n.FleeGoalY)
	}
	nav.Update()
	if n.FleeUntil != 0 {
		t.Fatal("a body no longer asking kept its goal")
	}
}

// A body asking to roam is read a way to a far cell, whatever side of it a cursor
// stands on: a goal in the far half of what its search reaches, kept while it
// asks until it is there, then drawn anew, and dropped the tick it stops asking
func TestARoamingBodyIsReadAWayToAFarCell(t *testing.T) {
	world := engine.NewWorld()
	engine.NewGameContextWithClock(world, 80, 30, engine.NewManualClock())
	ready(NewCursorSystem(world)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{X: 70, Y: 15, Control: uint8(component.ControlLocal)}})
	world.Resources.Event.Queue.Consume()
	foot := vmath.Footprint{Width: 4, Height: 2}
	body := newBody(world, 5, 15, 4, 2)
	world.Components.Navigation.SetComponent(body, component.NavigationComponent{Footprint: foot, Roam: true})
	nav := ready(NewNavigationSystem(world)).(*NavigationSystem)
	nav.Update()

	n, _ := world.Components.Navigation.GetPtr(body)
	goal := vmath.Point{X: n.FleeGoalX, Y: n.FleeGoalY}
	best, _, _ := nav.fleeing.Best()
	if _, way, ok := nav.fleeing.Score(goal); n.Roam || n.FleeUntil == 0 || !ok || int64(way) < best-parameter.NavRoamBand {
		t.Fatalf("the ask stands %v, the goal %v read until %d lies %d off, the farthest %d", n.Roam, goal, n.FleeUntil, way, best)
	}
	n.Roam = true
	nav.Update()
	if n.FleeGoalX != goal.X || n.FleeGoalY != goal.Y {
		t.Fatalf("asking again moved the goal from %v to (%d,%d)", goal, n.FleeGoalX, n.FleeGoalY)
	}

	// Carried to its goal, it draws the next
	k, _ := world.Components.Kinetic.GetPtr(body)
	k.PreciseX, k.PreciseY = goal.Center()
	n.Roam = true
	nav.Update()
	if next := (vmath.Point{X: n.FleeGoalX, Y: n.FleeGoalY}); next == goal {
		t.Fatalf("a body on its goal %v kept it", goal)
	}
	nav.Update()
	if n.FleeUntil != 0 {
		t.Fatal("a body no longer asking kept its goal")
	}
}

// A fleeing body's search settles no cell a pylon pushes its header out of, so no
// way it is read runs through one, however open the cells round it
func TestAFleeingBodysWayKeepsOutOfThePylons(t *testing.T) {
	world := engine.NewWorld()
	engine.NewGameContextWithClock(world, 80, 30, engine.NewManualClock())
	ready(NewCursorSystem(world)).(*CursorSystem).HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest,
		Payload: &event.CursorSpawnRequestPayload{X: 10, Y: 15, Control: uint8(component.ControlLocal)}})
	world.Resources.Event.Queue.Consume()
	pylon := world.CreateEntity(core.DomainShared)
	world.Components.Pylon.SetComponent(pylon, component.PylonComponent{SpawnX: 32, SpawnY: 15})
	body := newBody(world, 25, 15, 4, 2)
	world.Components.Navigation.SetComponent(body, component.NavigationComponent{Footprint: vmath.Footprint{Width: 4, Height: 2}, Flee: true})
	nav := ready(NewNavigationSystem(world)).(*NavigationSystem)
	nav.Update()

	invRx, invRy := pylonPush(world.Resources.Config.CellAspect)
	pushed := 0
	for y := range 30 {
		for x := range 80 {
			if vmath.EllipseContainsPoint(x, y, 32, 15, invRx, invRy) {
				pushed++
				if _, _, ok := nav.fleeing.Score(vmath.Point{X: x, Y: y}); ok {
					t.Fatalf("the search settled (%d,%d), a cell the pylon pushes out of", x, y)
				}
			}
		}
	}
	if n, _ := world.Components.Navigation.GetPtr(body); pushed == 0 || n.FleeUntil == 0 {
		t.Fatalf("%d cells pushed, the goal read until %d", pushed, n.FleeUntil)
	}
}
