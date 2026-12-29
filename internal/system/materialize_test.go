package system

import (
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath"
)

// TestAMaterializeLastsItsRequestsDuration: a request's duration_ms times its
// materialize, which completes on the tick it ends; one of 0 or less takes its
// style's, a cell's and an area's alike
func TestAMaterializeLastsItsRequestsDuration(t *testing.T) {
	ticks := func(d time.Duration) int { return int(d / parameter.GameUpdateInterval) }
	nugget := component.MaterializeStyles[component.SpawnTypeNugget].Duration()
	swarm := component.MaterializeStyles[component.SpawnTypeSwarm].Duration()
	area := vmath.Footprint{Width: 4, Height: 2}
	for _, tc := range []struct {
		name    string
		payload *event.MaterializeRequestPayload
		want    int
	}{
		{"a cell at its style's", &event.MaterializeRequestPayload{X: 10, Y: 10, Type: component.SpawnTypeNugget}, ticks(nugget)},
		{"a cell at 150 ms", &event.MaterializeRequestPayload{X: 10, Y: 10, Type: component.SpawnTypeNugget, DurationMs: 150}, 3},
		{"an area at its style's", &event.MaterializeRequestPayload{X: 10, Y: 10, Footprint: area, Type: component.SpawnTypeSwarm}, ticks(swarm)},
		{"an area at 250 ms", &event.MaterializeRequestPayload{X: 10, Y: 10, Footprint: area, Type: component.SpawnTypeSwarm, DurationMs: 250}, 5},
		{"an area below zero", &event.MaterializeRequestPayload{X: 10, Y: 10, Footprint: area, Type: component.SpawnTypeSwarm, DurationMs: -250}, ticks(swarm)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _, _ := testCursorWorld(t)
			b := newMaterializeWorld(w)
			b.deliver(event.GameEvent{Type: event.EventMaterializeRequest, Domain: core.DomainShared, Payload: tc.payload})
			mark := len(b.delivered)
			for n := 1; n <= 2*ticks(swarm); n++ {
				b.tick()
				if len(b.sent(event.EventMaterializeComplete, mark)) > 0 {
					if n != tc.want {
						t.Fatalf("completed on tick %d, want %d", n, tc.want)
					}
					return
				}
			}
			t.Fatal("never completed")
		})
	}
}

// TestAMaterializeCoversTheFootprintItsRequestResolves: a request's own footprint,
// else its species', else one cell, with the header on the cell it names
func TestAMaterializeCoversTheFootprintItsRequestResolves(t *testing.T) {
	big := vmath.Footprint{Width: 9, Height: 5, HeaderX: 4, HeaderY: 2}
	for _, tc := range []struct {
		name    string
		payload *event.MaterializeRequestPayload
		want    vmath.Footprint
	}{
		{"its own", &event.MaterializeRequestPayload{X: 30, Y: 12, Footprint: big, Species: component.SpeciesSwarm}, big},
		{"its species'", &event.MaterializeRequestPayload{X: 30, Y: 12, Species: component.SpeciesKraken}, component.Footprints[component.SpeciesKraken]},
		{"one cell", &event.MaterializeRequestPayload{X: 30, Y: 12, Footprint: vmath.Footprint{Width: 3}}, vmath.CellFootprint},
		{"one cell for a body past every map", &event.MaterializeRequestPayload{X: 30, Y: 12, Footprint: vmath.Footprint{Width: component.CellMax + 1, Height: 1}}, vmath.CellFootprint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _, _ := testCursorWorld(t)
			newMaterializeWorld(w).deliver(event.GameEvent{Type: event.EventMaterializeRequest, Domain: core.DomainShared, Payload: tc.payload})
			materializes := w.Components.Materialize.Entities()
			if len(materializes) != 1 {
				t.Fatalf("%d materializes, want one", len(materializes))
			}
			if m, _ := w.Components.Materialize.GetComponent(materializes[0]); m.Footprint != tc.want || m.X != 30 || m.Y != 12 {
				t.Fatalf("materialize %+v, want %+v with its header on (30, 12)", m, tc.want)
			}
		})
	}
}

// TestAMaterializeHoldsItsFootprintInsideTheMap: a request's cell past an edge
// moves in until the footprint lies inside the map, as its species' landing keeps
// its body, so an omen lights where the body will stand
func TestAMaterializeHoldsItsFootprintInsideTheMap(t *testing.T) {
	foot := component.Footprints[component.SpeciesKraken]
	for _, tc := range []struct {
		name string
		x, y int
		want func(width, height int) (int, int)
	}{
		{"past the top left", -50, -50, func(int, int) (int, int) { return foot.HeaderX, foot.HeaderY }},
		{"past the bottom right", 1000, 1000, func(width, height int) (int, int) {
			return width - foot.Width + foot.HeaderX, height - foot.Height + foot.HeaderY
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _, _ := testCursorWorld(t)
			newMaterializeWorld(w).deliver(event.GameEvent{Type: event.EventMaterializeRequest, Domain: core.DomainShared,
				Payload: &event.MaterializeRequestPayload{X: tc.x, Y: tc.y, Type: component.SpawnTypeOmen, Species: component.SpeciesKraken}})
			m, _ := w.Components.Materialize.GetComponent(w.Components.Materialize.Entities()[0])
			if x, y := tc.want(w.Resources.Config.MapWidth, w.Resources.Config.MapHeight); m.X != x || m.Y != y {
				t.Fatalf("the omen stands its header on (%d, %d), want (%d, %d)", m.X, m.Y, x, y)
			}
		})
	}
}

// TestAnOmenLandsItsKrakenWithItsRequestsHitPoints: a boss's omen holds the hit
// points its request names until it ends, and the Kraken it lands rises with them
func TestAnOmenLandsItsKrakenWithItsRequestsHitPoints(t *testing.T) {
	w, _, _ := testCursorWorld(t)
	w.SetupMap(180, 90, false, false, false)
	b := newMaterializeWorld(w, ready(NewKrakenSystem(w)))
	b.deliver(event.GameEvent{Type: event.EventMaterializeRequest, Domain: core.DomainShared,
		Payload: &event.MaterializeRequestPayload{X: 90, Y: 45, Type: component.SpawnTypeOmen, Species: component.SpeciesKraken, HP: 120}})
	for range int(parameter.MaterializeOmen / parameter.GameUpdateInterval) {
		b.tick()
	}
	krakens := w.Components.Kraken.Entities()
	if len(krakens) != 1 {
		t.Fatalf("%d Krakens rose as the omen ended, want one", len(krakens))
	}
	if combat, _ := w.Components.Combat.GetComponent(krakens[0]); combat.HitPoints != 120 {
		t.Fatalf("the Kraken rose with %d hit points, want the omen's 120", combat.HitPoints)
	}
}

// TestABossCancelEndsTheOmenStillBringingIt: a Kraken's or a storm's cancel ends an
// omen bringing one, so none lands after its scenario let it go
func TestABossCancelEndsTheOmenStillBringingIt(t *testing.T) {
	for _, tc := range []struct {
		species component.SpeciesType
		system  func(*engine.World) engine.System
		cancel  event.EventType
	}{
		{component.SpeciesKraken, NewKrakenSystem, event.EventKrakenCancelRequest},
		{component.SpeciesStorm, NewStormSystem, event.EventStormCancelRequest},
	} {
		t.Run(component.SpeciesNames[tc.species], func(t *testing.T) {
			w, _, _ := testCursorWorld(t)
			w.SetupMap(180, 90, false, false, false)
			b := newMaterializeWorld(w, ready(tc.system(w)))
			b.deliver(event.GameEvent{Type: event.EventMaterializeRequest, Domain: core.DomainShared,
				Payload: &event.MaterializeRequestPayload{X: 90, Y: 45, Type: component.SpawnTypeOmen, Species: tc.species}})
			b.tick()
			b.deliver(event.GameEvent{Type: tc.cancel, Domain: core.DomainShared})
			for range int(parameter.MaterializeOmen / parameter.GameUpdateInterval) {
				b.tick()
			}
			if lands := b.landings(tc.species, 0); len(lands) != 0 || w.Components.Materialize.CountEntities() != 0 {
				t.Fatalf("%d landings and %d omens after the cancel, want none", len(lands), w.Components.Materialize.CountEntities())
			}
		})
	}
}

// TestACarrierLandsItsSpeciesInItsOwnDomain: a materialize or spirit naming a
// species asks for it as it ends with its header on the carrier's cell, Shared and naming
// no cursor where every instance ran the carrier, and stamped player, a crossing naming
// this instance's own, where it alone did; one naming none asks for nothing
func TestACarrierLandsItsSpeciesInItsOwnDomain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		carrier func(core.Domain, component.SpeciesType) event.GameEvent
	}{
		{"materialize", func(d core.Domain, species component.SpeciesType) event.GameEvent {
			return event.GameEvent{Type: event.EventMaterializeRequest, Domain: d,
				Payload: &event.MaterializeRequestPayload{X: 30, Y: 12, Type: component.SpawnTypeSwarm, Species: species}}
		}},
		{"spirit", func(d core.Domain, species component.SpeciesType) event.GameEvent {
			return event.GameEvent{Type: event.EventSpiritSpawnRequest, Domain: d,
				Payload: &event.SpiritSpawnRequestPayload{StartX: 2, StartY: 2, TargetX: 30, TargetY: 12, Char: 'x',
					Species: species, LandX: 30, LandY: 12}}
		}},
	} {
		for _, domain := range []core.Domain{core.DomainShared, core.DomainPlayer} {
			t.Run(tc.name+" "+domain.String(), func(t *testing.T) {
				w, cursor, _ := testCursorWorld(t)
				spirits := ready(NewSpiritSystem(w))
				b := newMaterializeWorld(w, spirits)
				b.spirits = spirits
				b.deliver(tc.carrier(domain, component.SpeciesQuasar), tc.carrier(domain, component.SpeciesNone))
				for range 2 * materializeTicks() {
					b.tick()
				}
				lands := b.sent(event.EventSpeciesLandRequest, 0)
				if len(lands) != 1 || lands[0].Domain != domain {
					t.Fatalf("land requests = %+v, want one in the %s domain", lands, domain)
				}
				want := event.SpeciesLandRequestPayload{Species: component.SpeciesQuasar, X: 30, Y: 12}
				if domain == core.DomainPlayer {
					want.Cursor = cursor
				}
				if p, _ := lands[0].Payload.(*event.SpeciesLandRequestPayload); p == nil || *p != want {
					t.Fatalf("the land request carries %+v, want %+v", lands[0].Payload, want)
				}
			})
		}
	}
}
