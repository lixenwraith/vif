package system

import (
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vmath"
)

// TestASpeciesAskedForAtAMapCornerStandsWholeInsideIt: a spawn request names the
// header's cell blind to the footprint around it, so a species asked for at either
// corner stands every cell of its body inside the map, none past an edge
func TestASpeciesAskedForAtAMapCornerStandsWholeInsideIt(t *testing.T) {
	const width, height = 80, 40
	for _, kind := range []struct {
		name    string
		system  func(*engine.World) engine.System
		request func(x, y int) event.GameEvent
	}{
		{"swarm", NewSwarmSystem, func(x, y int) event.GameEvent {
			return event.GameEvent{Type: event.EventSwarmSpawnRequest, Payload: &event.SwarmSpawnRequestPayload{X: x, Y: y}}
		}},
		{"quasar", NewQuasarSystem, func(x, y int) event.GameEvent {
			return event.GameEvent{Type: event.EventQuasarSpawnRequest, Payload: &event.QuasarSpawnRequestPayload{X: x, Y: y}}
		}},
		{"eye", NewEyeSystem, func(x, y int) event.GameEvent {
			return event.GameEvent{Type: event.EventEyeSpawnRequest, Payload: &event.EyeSpawnRequestPayload{X: x, Y: y, RouteID: -1}}
		}},
		{"snake", NewSnakeSystem, func(x, y int) event.GameEvent {
			return event.GameEvent{Type: event.EventSnakeSpawnRequest, Payload: &event.SnakeSpawnRequestPayload{X: x, Y: y}}
		}},
	} {
		for _, corner := range [][2]int{{0, 0}, {width - 1, height - 1}} {
			w := engine.NewWorld()
			engine.NewGameContextWithClock(w, width, height, engine.NewManualClock())
			ready(kind.system(w)).(event.Handler).HandleEvent(kind.request(corner[0], corner[1]))
			if w.Positions.CountEntities() == 0 {
				t.Fatalf("%s asked for at %v: nothing stood", kind.name, corner)
			}
			for _, e := range w.Positions.Entities() {
				if pos, _ := w.Positions.GetPosition(e); !w.Positions.InBounds(pos) {
					t.Fatalf("%s asked for at %v: a cell stands at (%d, %d), past the %dx%d map", kind.name, corner, pos.X, pos.Y, width, height)
				}
			}
		}
	}
}

// TestNoSpawnerPlacesInAFleshThatWouldTakeIt: with a Devourer grown and its four guts
// hung, everything a spawner places lies on cells they leave open, a body whole and a
// nugget clear of them by the body exclusion, and text asked for on a cell they cover
// is refused
func TestNoSpawnerPlacesInAFleshThatWouldTakeIt(t *testing.T) {
	w, devourer, e := devourerFixture(t)
	grown(w, devourer)
	d, _ := w.Components.Devourer.GetPtr(e)
	for emptyGut(d) >= 0 {
		formGut(t, w, devourer, d)
	}
	nuggets, gold := ready(NewNuggetSystem(w)).(*NuggetSystem), ready(NewGoldSystem(w)).(*GoldSystem)
	glyphs, loot := ready(NewGlyphSystem(w)).(*GlyphSystem), ready(NewLootSystem(w)).(*LootSystem)
	swarms := ready(NewSwarmSystem(w)).(*SwarmSystem)
	middle := w.Resources.Config.MapHeight / 2
	for _, sp := range []struct {
		name  string
		place func()
		clear vmath.Footprint // the cells about each it places the flesh leaves open
	}{
		{"a nugget", nuggets.spawnNugget, nuggetClear},
		{"gold on a row", func() { gold.spawnGold(0, 0) }, vmath.CellFootprint},
		{"gold along a maze's corridors", func() { gold.spawnGold(5, 3) }, vmath.CellFootprint},
		{"a swarm asked for at the edge", func() {
			swarms.HandleEvent(event.GameEvent{Type: event.EventSwarmSpawnRequest, Payload: &event.SwarmSpawnRequestPayload{X: 0, Y: middle}})
		}, vmath.CellFootprint},
		{"a drop at rest asked for at the edge", func() {
			loot.HandleEvent(event.GameEvent{Type: event.EventLootSpawnRequest, Payload: &event.LootSpawnRequestPayload{X: 1, Y: middle, Still: true}})
		}, vmath.CellFootprint},
	} {
		placed := 0
		for range 40 {
			standing := w.Positions.CountEntities()
			sp.place()
			came := slices.Clone(w.Positions.Entities()[standing:])
			for _, e := range came {
				at, _ := w.Positions.GetPosition(e)
				if w.Positions.Devoured(sp.clear.At(at.X, at.Y)) {
					t.Fatalf("%s stands on %v, in the flesh or beside it", sp.name, at)
				}
			}
			placed += min(len(came), 1)
			w.DestroyEntitiesBatch(came)
			w.Resources.Event.Queue.Consume()
		}
		if placed < 40 {
			t.Errorf("%s stood %d times of 40, the open space holding room for it", sp.name, placed)
		}
	}
	if w.Positions.TakesGlyph(1, middle) || glyphs.placeLineAt(&event.GlyphLinePayload{Text: "a line", X: 1, Y: middle}) {
		t.Error("text asked for in the flesh was laid there")
	}
}

// TestAStormLandsItsCirclesWhereItsReachStands: on an open map each circle stands
// where its reach does, so an omen lights where the storm's three circles land
func TestAStormLandsItsCirclesWhereItsReachStands(t *testing.T) {
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 120, 60, engine.NewManualClock())
	s := ready(NewStormSystem(w)).(*StormSystem)
	x, y := w.Resources.Config.MapWidth/2, w.Resources.Config.MapHeight/2
	s.spawnStorm(x, y)
	storm, ok := w.Components.Storm.GetComponent(s.rootEntity)
	if !ok {
		t.Fatal("no storm stood")
	}
	for i, reach := range component.Reaches[component.SpeciesStorm] {
		if pos, _ := w.Positions.GetPosition(storm.Circles[i]); pos.X != x+reach.X || pos.Y != y+reach.Y {
			t.Errorf("circle %d stands on (%d, %d), its reach on (%d, %d)", i, pos.X, pos.Y, x+reach.X, y+reach.Y)
		}
	}
}

// TestALandRequestStandsTheCodeSpeciesItNames: every Shared code species' own system
// answers a land request naming it as its spawn request at that request's defaults,
// so a fusion or a program lands any of them; one naming another species stands
// nothing
func TestALandRequestStandsTheCodeSpeciesItNames(t *testing.T) {
	systems := map[component.SpeciesType]func(*engine.World) engine.System{
		component.SpeciesSwarm: NewSwarmSystem, component.SpeciesQuasar: NewQuasarSystem,
		component.SpeciesStorm: NewStormSystem, component.SpeciesPylon: NewPylonSystem,
		component.SpeciesSnake: NewSnakeSystem, component.SpeciesEye: NewEyeSystem,
		component.SpeciesTower: NewTowerSystem, component.SpeciesKraken: NewKrakenSystem,
		component.SpeciesDevourer: NewDevourerSystem,
	}
	for species := component.SpeciesNone + 1; species < component.SpeciesCount; species++ {
		if component.SpeciesDomains[species] != core.DomainShared {
			continue
		}
		build, ok := systems[species]
		if !ok {
			t.Fatalf("%s is a Shared species no case stands", component.SpeciesNames[species])
		}
		t.Run(component.SpeciesNames[species], func(t *testing.T) {
			w := engine.NewWorld()
			engine.NewGameContextWithClock(w, 120, 60, engine.NewManualClock())
			s := ready(build(w)).(event.Handler)
			land := func(named component.SpeciesType) (created []component.SpeciesType) {
				// Delivered as the router does, to a system that takes it
				if slices.Contains(s.EventTypes(), event.EventSpeciesLandRequest) {
					s.HandleEvent(event.GameEvent{Type: event.EventSpeciesLandRequest,
						Payload: &event.SpeciesLandRequestPayload{Species: named, X: 60, Y: 30}})
				}
				for _, ev := range w.Resources.Event.Queue.Consume() {
					if p, ok := ev.Payload.(*event.SpeciesCreatedPayload); ok {
						created = append(created, p.Species)
					}
				}
				return created
			}
			if created := land(component.SpeciesDrain); len(created) != 0 {
				t.Fatalf("a land request naming the drain stood %v", created)
			}
			if created := land(species); len(created) != 1 || created[0] != species {
				t.Fatalf("a land request naming it stood %v", created)
			}
		})
	}
}
