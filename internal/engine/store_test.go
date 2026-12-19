package engine

import (
	"math"
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
)

// A capture installs entities under IDs a peer chose. Whatever they are, the index
// finds, moves and drops each one, holding no more than its byte bound.
func TestStoreIndexHoldsPeerIDsWithinBound(t *testing.T) {
	s := NewWorld().Components.Member
	var es []core.Entity
	for i := range 3000 {
		es = append(es, core.MakeEntity(core.DomainShared, uint64(i+1)<<parameter.StoreIndexPageBits))
	}
	es = append(es, 0, core.MakeEntity(core.DomainPlayer, core.EntityIDMax), core.Entity(math.MaxUint64), core.Entity(2)<<56|5)
	for i, e := range es {
		s.SetComponent(e, component.MemberComponent{HeaderEntity: core.Entity(i)})
	}
	if bound := parameter.StoreIndexFloorBytes + s.index.n*parameter.StoreIndexEntityBytes; s.index.held > bound || len(s.index.far) == 0 {
		t.Fatalf("index holds %d B of %d B bound with %d far, want within and some far", s.index.held, bound, len(s.index.far))
	}
	for i := 0; i < len(es); i += 2 {
		s.RemoveEntity(es[i])
	}
	for i, e := range es {
		got, ok := s.GetComponent(e)
		if want := i%2 == 1; ok != want || ok && got.HeaderEntity != core.Entity(i) {
			t.Fatalf("entity %x: got %v %v, want held %v as %d", uint64(e), got.HeaderEntity, ok, want, i)
		}
	}
	s.RemoveBatch(es)
	if s.CountEntities() != 0 || s.index.n != 0 || s.index.far != nil {
		t.Fatalf("after removing all: %d entities, %d indexed, far %v", s.CountEntities(), s.index.n, s.index.far)
	}
}

// A store counts its Shared entities through every way one enters or leaves: an
// insert but no overwrite, a removal, a clear and a copy installed. An entity of
// neither domain, an ID a peer chose, is none of them.
func TestStoreCountsItsSharedEntities(t *testing.T) {
	w := NewWorld()
	s := w.Components.Member
	shared := []core.Entity{core.MakeEntity(core.DomainShared, 7), core.MakeEntity(core.DomainShared, 8), core.MakeEntity(core.DomainShared, core.EntityIDMax)}
	others := []core.Entity{core.MakeEntity(core.DomainPlayer, 7), core.Entity(2)<<56 | 7, core.Entity(math.MaxUint64)}
	held := func(want int, when string) {
		t.Helper()
		if got := s.SharedCount(); got != want {
			t.Fatalf("%s: %d shared entities counted, want %d", when, got, want)
		}
	}
	for _, e := range append(slices.Clone(shared), others...) {
		s.SetComponent(e, component.MemberComponent{})
		s.SetComponent(e, component.MemberComponent{HeaderEntity: e})
	}
	held(3, "after inserts and overwrites")
	c := s.copyOut(storeCopy[component.MemberComponent]{})
	s.RemoveEntity(shared[0])
	s.RemoveEntity(shared[0])
	s.RemoveBatch(others[:2])
	held(2, "after removals")
	s.ClearAllComponents()
	held(0, "after a clear")
	s.SetComponent(shared[1], component.MemberComponent{})
	s.copyIn(c)
	held(3, "after a copy installed")
}
