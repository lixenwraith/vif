package system

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/pkg/navigation"
)

func newAdaptationFixture(t *testing.T) *AdaptationSystem {
	t.Helper()
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	return ready(NewAdaptationSystem(w)).(*AdaptationSystem)
}

// A death is scored the tick after its event, from the route its eye took, so a
// capture at the tick boundary carries both or a joiner scores nothing for it.
func TestAdaptationCaptureCarriesTrackedRoutesAndPendingDeaths(t *testing.T) {
	authority := newAdaptationFixture(t)
	authority.tracking[7] = trackedRoute{GraphID: 3, RouteID: 1, SubType: 2}
	authority.tracking[5] = trackedRoute{GraphID: 3, RouteID: 0, SubType: 1}
	authority.pendingDeaths = append(authority.pendingDeaths,
		event.SpeciesKilledPayload{Entity: 7, X: 4, Y: 5, SubType: 2})
	record, err := authority.SaveShared()
	if err != nil {
		t.Fatalf("save: %v", err)
	}

	joiner := newAdaptationFixture(t)
	if err := joiner.LoadShared(record); err != nil {
		t.Fatalf("load: %v", err)
	}
	if !maps.Equal(joiner.tracking, authority.tracking) ||
		!slices.Equal(joiner.pendingDeaths, authority.pendingDeaths) {
		t.Fatalf("installed tracking %v and deaths %v, want %v and %v",
			joiner.tracking, joiner.pendingDeaths, authority.tracking, authority.pendingDeaths)
	}
	// The record is compared as well as installed, so its bytes must not depend on
	// which instance wrote them.
	again, err := joiner.SaveShared()
	if err != nil {
		t.Fatalf("save again: %v", err)
	}
	if !bytes.Equal(again, record) {
		t.Fatalf("the joiner's record differs from the authority's:\n%s\n%s", again, record)
	}
}

// TestARecordOfRoutesNoGraphHoldsIsRefused: an entry has no more routes than a graph
// holds, a population a weight for each of them, and a head inside its pool, or the
// record is refused and the system left as it stood; a graph computed for more routes
// than one holds makes no entry either.
func TestARecordOfRoutesNoGraphHoldsIsRefused(t *testing.T) {
	const most = navigation.RouteGraphMaxRoutes
	s := newAdaptationFixture(t)
	s.HandleEvent(event.GameEvent{Type: event.EventRouteGraphComputed, Payload: &event.RouteGraphComputedPayload{RouteGraphID: 4, RouteCount: most}})
	s.tracking[7] = trackedRoute{GraphID: 4, SubType: 2}
	good, err := s.SaveShared()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LoadShared(good); err != nil {
		t.Fatalf("a record at every bound: %v", err)
	}
	for i, bad := range []func(e *engine.AdaptationEntryState){
		func(e *engine.AdaptationEntryState) { e.RouteCount, e.Populations = -1, nil },
		func(e *engine.AdaptationEntryState) { e.RouteCount, e.Populations = most+1, nil },
		func(e *engine.AdaptationEntryState) { e.Populations[0].Weights = e.Populations[0].Weights[1:] },
		func(e *engine.AdaptationEntryState) { e.Populations[0].Head = -1 },
		func(e *engine.AdaptationEntryState) { e.Populations[0].Head = len(e.Populations[0].Pool) + 1 },
	} {
		var snap adaptationSnapshot
		if err := json.Unmarshal(good, &snap); err != nil {
			t.Fatal(err)
		}
		bad(&snap.Entries[0])
		snap.Tracking = nil
		record, _ := json.Marshal(snap)
		if err := s.LoadShared(record); err == nil {
			t.Errorf("record %d loaded", i)
		}
		if held, _ := s.SaveShared(); !bytes.Equal(held, good) {
			t.Fatalf("record %d left the system at\n%s\nwant\n%s", i, held, good)
		}
	}
	for _, routes := range []int{-1, most + 1} {
		s.HandleEvent(event.GameEvent{Type: event.EventRouteGraphComputed, Payload: &event.RouteGraphComputedPayload{RouteGraphID: 5, RouteCount: routes}})
		if e := s.world.Resources.Adaptation.Entries[5]; e != nil {
			t.Errorf("a graph of %d routes made an entry of %d", routes, e.RouteCount)
		}
	}
}
