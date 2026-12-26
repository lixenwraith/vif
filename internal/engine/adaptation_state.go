package engine

import (
	"fmt"
	"sort"
	"time"

	"github.com/lixenwraith/vif/pkg/navigation"
)

// AdaptationState is AdaptationResource's export contract (D-19): the weights,
// pre-sampled pool, consumer head and fallback rotation together decide which
// route the next spawned eye takes. It lives here because the rotation is
// unexported, so an export written outside this package would leave it behind.
type AdaptationState struct {
	Entries []AdaptationEntryState `json:"entries"`
}

// AdaptationEntryState is one gateway's learned routing, named by its gateway ID.
type AdaptationEntryState struct {
	ID         uint32 `json:"id"`
	RouteCount int    `json:"route_count"`
	Draining   bool   `json:"draining"`
	// DrainAge is how long the entry had been draining at the capture's tick
	// (D-19); LoadState rebases it onto the instant the receiving world resumes at.
	DrainAge    time.Duration          `json:"drain_age"`
	Populations []RoutePopulationState `json:"populations"`
}

// RoutePopulationState is one species sub-type's EXP3 population.
type RoutePopulationState struct {
	SubType uint8     `json:"sub_type"`
	Weights []float64 `json:"weights"`
	Pool    []int     `json:"pool"`
	Head    int       `json:"head"`
	Spin    int       `json:"spin"`
}

// SaveState exports the learned routing as of now, the capture's simulation
// instant, so ages are measured against the captured tick. Entries and
// populations are emitted in key order: a capture is compared as well as
// installed, so map iteration order must not reach the bytes.
func (ar *AdaptationResource) SaveState(now time.Time) AdaptationState {
	var out AdaptationState
	if ar == nil || len(ar.Entries) == 0 {
		return out
	}
	ids := make([]uint32, 0, len(ar.Entries))
	for id := range ar.Entries {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	out.Entries = make([]AdaptationEntryState, 0, len(ids))
	for _, id := range ids {
		entry := ar.Entries[id]
		if entry == nil {
			continue
		}
		es := AdaptationEntryState{
			ID:         id,
			RouteCount: entry.RouteCount,
			Draining:   entry.Draining,
		}
		if entry.Draining && !entry.DrainTime.IsZero() {
			es.DrainAge = now.Sub(entry.DrainTime)
		}
		subs := make([]uint8, 0, len(entry.Populations))
		for sub := range entry.Populations {
			subs = append(subs, sub)
		}
		sort.Slice(subs, func(i, j int) bool { return subs[i] < subs[j] })
		for _, sub := range subs {
			pop := entry.Populations[sub]
			if pop == nil {
				continue
			}
			es.Populations = append(es.Populations, RoutePopulationState{
				SubType: sub,
				Weights: append([]float64(nil), pop.Weights...),
				Pool:    append([]int(nil), pop.Pool...),
				Head:    pop.Head,
				Spin:    pop.spin,
			})
		}
		out.Entries = append(out.Entries, es)
	}
	return out
}

// LoadState installs exported routing whole, rebasing every age onto the instant the
// receiving world is resuming at. A state PopRoute could not draw from leaves the
// resource as it stood: more routes than a graph holds, a population without a weight
// for each, or a head outside its pool.
func (ar *AdaptationResource) LoadState(state AdaptationState, now time.Time) error {
	if ar == nil {
		return nil
	}
	for _, es := range state.Entries {
		if es.RouteCount < 0 || es.RouteCount > navigation.RouteGraphMaxRoutes {
			return fmt.Errorf("gateway %d has %d routes", es.ID, es.RouteCount)
		}
		for _, ps := range es.Populations {
			if len(ps.Weights) != es.RouteCount || ps.Head < 0 || ps.Head > len(ps.Pool) {
				return fmt.Errorf("gateway %d's sub-type %d weighs %d of %d routes and stands at %d of %d draws",
					es.ID, ps.SubType, len(ps.Weights), es.RouteCount, ps.Head, len(ps.Pool))
			}
		}
	}
	ar.Entries = make(map[uint32]*AdaptationEntry, len(state.Entries))
	for _, es := range state.Entries {
		entry := &AdaptationEntry{
			RouteCount:  es.RouteCount,
			Draining:    es.Draining,
			Populations: make(map[uint8]*RoutePopulation, len(es.Populations)),
		}
		if es.Draining {
			entry.DrainTime = now.Add(-es.DrainAge)
		}
		for _, ps := range es.Populations {
			entry.Populations[ps.SubType] = &RoutePopulation{
				Weights: append([]float64(nil), ps.Weights...),
				Pool:    append([]int(nil), ps.Pool...),
				Head:    ps.Head,
				spin:    ps.Spin,
			}
		}
		ar.Entries[es.ID] = entry
	}
	return nil
}
