package app

import (
	"math"
	"testing"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vmath"
)

// TestShadowsWalkedToItsGoalLightsTheMazeAndLaysTheNext plays the shipped shadows
// headless: the cursor stands in the dark far from the goal with a light that holds
// its energy at level 1 and that Enter switches, the walk along the maze's way
// reaches the goal, the maze lights with the walk's trail, and a key lays the next
// level's maze in the dark, where the light burns its energy down, goes out at
// none and is lit again dim once some has come back. No beholder walks a level
// before the sixth, whose own stands at the goal and comes at a cursor its way is
// clear to; the light falling on it takes the cursor, and a key then starts the
// game over at level 1.
func TestShadowsWalkedToItsGoalLightsTheMazeAndLaysTheNext(t *testing.T) {
	t.Parallel()
	opts := resource.Options{Dir: soakRoot, Scenario: "shadows"}
	if _, err := resource.ScenarioPath(opts); err != nil {
		t.Skip("shadows scenario not present")
	}
	a, err := NewHeadless(Config{Mode: ModeHeadless, Seed: fixtureSeed, Width: 90, Height: 32, Resources: opts})
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	t.Cleanup(a.Close)
	w := a.World()
	var at, goal vmath.Point
	var sight engine.SightState
	var level, energy int64
	var beholders []core.Entity
	read := func() (placed bool) {
		w.RunSafe(func() {
			pos, ok := w.LocalCursor()
			at, placed = vmath.Point{X: pos.X, Y: pos.Y}, ok
			beholders = w.Components.Behavior.Entities()
			goal = vmath.Point{X: int(w.Resources.Scenario.Var("goal_x")), Y: int(w.Resources.Scenario.Var("goal_y"))}
			sight, level = w.Resources.View.Sight, w.Resources.Scenario.Var("level")
			if held, ok := w.Components.Energy.GetPtr(w.Resources.Player.Entity); ok {
				energy = held.Current
			}
		})
		return placed
	}
	enter := func() {
		a.Inject(a.inputMachine.Process(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyEnter}))
		a.Tick(1)
		a.InputTick()
		a.Tick(2)
		read()
	}
	for range 100 {
		if read() && sight.Dark {
			break
		}
		a.Tick(1)
	}
	if !sight.Dark || at == goal || goal == (vmath.Point{}) {
		t.Fatalf("the game stands with the cursor at %v, the goal at %v, sight %+v: want a dark maze to cross", at, goal, sight)
	}
	a.Tick(60)
	if read(); level != 1 || energy != 100 || sight.Dim != 0 {
		t.Fatalf("three seconds in, level %d holds %d energy under sight %+v: want level 1's light on and full", level, energy, sight)
	}
	if enter(); sight.Dim != 1 {
		t.Fatalf("after Enter the sight is %+v, want the light out", sight)
	}
	if enter(); sight.Dim != 0 {
		t.Fatalf("after Enter again the sight is %+v, want the light on", sight)
	}

	// The blocks' way to the goal, as the walk takes it
	walk := func() {
		t.Helper()
		open := func(b vmath.Point) (free bool) {
			w.RunSafe(func() {
				free = !w.Positions.IsBlocked(vmath.Point{X: b.X*5 + 2, Y: b.Y*3 + 1}, component.WallBlockCursor)
			})
			return free
		}
		ways := []struct {
			d vmath.Point
			m input.MotionOp
		}{{vmath.Point{X: 1}, input.MotionRight}, {vmath.Point{X: -1}, input.MotionLeft}, {vmath.Point{Y: 1}, input.MotionDown}, {vmath.Point{Y: -1}, input.MotionUp}}
		from, to := vmath.Point{X: at.X / 5, Y: at.Y / 3}, vmath.Point{X: goal.X / 5, Y: goal.Y / 3}
		came := map[vmath.Point]vmath.Point{from: from}
		for queue := []vmath.Point{from}; len(queue) > 0; queue = queue[1:] {
			for _, way := range ways {
				if n := (vmath.Point{X: queue[0].X + way.d.X, Y: queue[0].Y + way.d.Y}); open(n) {
					if _, seen := came[n]; !seen {
						came[n], queue = queue[0], append(queue, n)
					}
				}
			}
		}
		if _, reached := came[to]; !reached {
			t.Fatalf("no way through the maze from %v to the goal %v", at, goal)
		}
		var path []vmath.Point
		for b := to; b != from; b = came[b] {
			path = append([]vmath.Point{b}, path...)
		}
		prev := from
		for _, b := range path {
			step := vmath.Point{X: b.X - prev.X, Y: b.Y - prev.Y}
			for _, way := range ways {
				if way.d == step {
					a.Inject(&input.Intent{Type: input.IntentMotion, Motion: way.m, Count: 1})
				}
			}
			want := vmath.Point{X: b.X*5 + 2, Y: b.Y*3 + 1}
			for i := 0; i < 20 && at != want; i++ {
				a.Tick(1)
				a.InputTick()
				read()
			}
			if at != want {
				t.Fatalf("the walk to block %v stands at %v, want %v", b, at, want)
			}
			prev = b
		}
	}
	walk()
	a.Tick(2)
	if read(); sight.Dark || !sight.Lit || !sight.Trail || !a.Context().KeyCapture.Has('x') {
		t.Fatalf("at the goal the sight is %+v and x captured %t: want the maze lit with the trail, keys taken",
			sight, a.Context().KeyCapture.Has('x'))
	}

	a.Tick(12)
	a.Inject(a.inputMachine.Process(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'x'}))
	for i := 0; i < 50 && (!sight.Dark || at == goal); i++ {
		a.Tick(1)
		read()
	}
	if !sight.Dark || at == goal || level != 2 {
		t.Fatalf("after a key level %d's cursor stands at %v by the goal %v, sight %+v: want level 2's dark maze", level, at, goal, sight)
	}

	// Level 2 burns 11 of the 10 that come in a tick: a point of energy in 100
	a.Tick(300)
	if read(); energy >= 100 || energy < 96 || sight.Dim != 0 {
		t.Fatalf("300 ticks into level 2 the light holds %d energy under sight %+v: want about 3 burned, the light whole", energy, sight)
	}
	for i := 0; i < 11000 && sight.Dim != 1; i += 5 {
		a.Tick(5)
		read()
	}
	if sight.Dim != 1 || energy != 0 {
		t.Fatalf("burned down, the light holds %d energy under sight %+v: want it out at none", energy, sight)
	}
	a.Tick(40)
	if enter(); energy < 2 || energy > 6 || math.Abs(sight.Dim-(1-float64(energy)/20)) > 1e-9 {
		t.Fatalf("lit again two seconds on, the light holds %d energy under sight %+v: want it on and dim by what it lacks of 20", energy, sight)
	}

	// Level 2 found as if it were the fifth, so the next laid is the sixth
	if len(beholders) != 0 {
		t.Fatalf("%d beholders walk level 2, want none before the sixth", len(beholders))
	}
	walk()
	w.RunSafe(func() {
		state := a.scheduler.ExportFSM()
		for i := range state.Variables {
			if state.Variables[i].Name == "level" {
				state.Variables[i].Value = 5
			}
		}
		if err := a.scheduler.ImportFSM(state, false); err != nil {
			t.Fatalf("setting the level: %v", err)
		}
	})
	a.Tick(12)
	a.Inject(a.inputMachine.Process(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'x'}))
	for i := 0; i < 50 && (!sight.Dark || at == goal); i++ {
		a.Tick(1)
		read()
	}
	var beholder component.SpeciesType
	w.RunSafe(func() {
		if len(beholders) == 1 {
			b, _ := w.Components.Behavior.GetComponent(beholders[0])
			beholder = w.Resources.Behaviors[b.Program].Species
		}
	})
	if level != 6 || !sight.Dark || beholder == 0 {
		t.Fatalf("level %d stands under sight %+v with %d beholders, want the sixth's dark maze and its one", level, sight, len(beholders))
	}

	// The light out and the cursor stood where the beholder's way to it is clear, it
	// comes at the cursor; the cursor out of its sight again, it walks its patrol
	start, chasing := at, w.Resources.Status.Ints.Get("behavior.beholder.state.Chase")
	if sight.Dim != 1 {
		enter()
	}
	apart := func() (cells int) {
		w.RunSafe(func() {
			pos, _ := w.Positions.GetPosition(beholders[0])
			cursor, _ := w.LocalCursor()
			cells = max(pos.X-cursor.X, cursor.X-pos.X, pos.Y-cursor.Y, cursor.Y-pos.Y)
		})
		return cells
	}
	stand := func(c vmath.Point) {
		w.RunSafe(func() {
			w.Positions.SetPosition(w.Resources.Player.Entity, component.PositionComponent{X: c.X, Y: c.Y})
		})
		a.Tick(2)
	}
	var seen vmath.Point
	for i := 0; i < 200 && seen == (vmath.Point{}); i++ {
		a.Tick(1)
		w.RunSafe(func() {
			pos, _ := w.Positions.GetPosition(beholders[0])
			b, _ := w.Components.Behavior.GetComponent(beholders[0])
			for _, d := range []vmath.Point{{X: 15}, {X: -15}, {Y: 9}, {Y: -9}} {
				c := vmath.Point{X: pos.X + d.X, Y: pos.Y + d.Y}
				if !w.Positions.IsBlocked(c, component.WallBlockCursor) &&
					w.Positions.HasAreaLineOfSight(vmath.Point{X: pos.X, Y: pos.Y}, c, w.Resources.Behaviors[b.Program].Footprint, component.WallBlockKinetic) {
					seen = c
				}
			}
		})
	}
	if stand(seen); seen == (vmath.Point{}) || chasing.Load() != 1 {
		t.Fatalf("the cursor stood at %v in the beholder's sight, %d chase: want a clear way found and the beholder on it", seen, chasing.Load())
	}
	far := apart()
	if a.Tick(20); chasing.Load() != 1 || apart() > far-3 {
		t.Fatalf("a second on %d chase, %d cells off from %d: want the beholder closing on the cursor", chasing.Load(), apart(), far)
	}
	if stand(start); chasing.Load() != 0 {
		t.Fatalf("the cursor back at %v out of its sight, %d still chase", start, chasing.Load())
	}
	if enter(); sight.Dim == 1 {
		t.Fatalf("lit again, the sight is %+v", sight)
	}

	// The light on the beholder, as the transient system tells it
	w.RunSafe(func() {
		w.PushLocal(event.EventSightReached, &event.SightReachedPayload{Entity: beholders[0], Species: beholder})
	})
	a.Tick(3)
	if placed := read(); placed || !sight.Dark || !a.Context().KeyCapture.Has('x') {
		t.Fatalf("caught, the cursor stands %t under sight %+v with x captured %t: want it gone in the dark, keys taken",
			placed, sight, a.Context().KeyCapture.Has('x'))
	}
	a.Tick(12)
	a.Inject(a.inputMachine.Process(terminal.Event{Type: terminal.EventKey, Key: terminal.KeyRune, Rune: 'x'}))
	for i := 0; i < 50 && (level != 1 || !read() || !sight.Dark); i++ {
		a.Tick(1)
	}
	if read(); level != 1 || len(beholders) != 0 || energy != 100 {
		t.Fatalf("after a key level %d holds %d energy with %d beholders: want level 1 anew, the light full and no beholder", level, energy, len(beholders))
	}
}
