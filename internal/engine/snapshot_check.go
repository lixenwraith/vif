package engine

import (
	"fmt"
	"math"
	"slices"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vmath"
)

// worldCheck holds a decoded world to what this one could run (ValidateSharedWorld),
// keeping the first fault: a check after it does nothing.
type worldCheck struct {
	next  uint64        // the allocator's, past every entity a row may name
	order []core.Entity // a store's entities in order, to find one it holds twice
	err   error
}

func (c *worldCheck) refuse(store string, e core.Entity, fault string) {
	if c.err == nil {
		c.err = fmt.Errorf("shared world: %s of entity %#x: %s", store, uint64(e), fault)
	}
}

// allocator holds the next id to one an allocator reaches, half of them left to issue.
func (c *worldCheck) allocator() {
	if c.next == 0 || c.next > core.EntityIDMax/2 {
		c.err = fmt.Errorf("shared world: next entity %d is none an allocator reaches", c.next)
	}
}

// checkRows holds one store's rows: each a shared entity the allocator has issued and
// the store names once, and the component inside its ranges where outside holds any.
func checkRows[T any](c *worldCheck, store string, rows []StoreEntry[T], outside func(*T) string) {
	if c.err != nil {
		return
	}
	ascending := true
	for i := range rows {
		e := rows[i].Entity
		if e.Domain() != core.DomainShared || !e.Valid() || e.ID() >= c.next {
			c.refuse(store, e, "no shared entity was issued it")
			return
		}
		if outside != nil {
			if field := outside(&rows[i].Value); field != "" {
				c.refuse(store, e, field+" is out of range")
				return
			}
		}
		ascending = ascending && (i == 0 || rows[i-1].Entity < e)
	}
	if ascending {
		return
	}
	c.order = c.order[:0]
	for i := range rows {
		c.order = append(c.order, rows[i].Entity)
	}
	slices.Sort(c.order)
	for i, e := range c.order[1:] {
		if e == c.order[i] {
			c.refuse(store, e, "held twice")
			return
		}
	}
}

// checkNone holds a store no shared entity may sit in to being empty.
func checkNone[T any](c *worldCheck, store string, rows []StoreEntry[T]) {
	if len(rows) > 0 {
		c.refuse(store, rows[0].Entity, "a shared entity holds none")
	}
}

// scenario holds what no field says alone, against this world's scenario and the rows
// beside it: a data species' place in its program, and no more footprints than there are
// species, navigation keeping a tier for each.
func (c *worldCheck) scenario(w *World, s *SharedWorldState) {
	if c.err != nil {
		return
	}
	programs := w.Resources.Behaviors
	for i := range s.Behavior {
		e, b := s.Behavior[i].Entity, &s.Behavior[i].Value
		switch {
		case int(b.Program) >= len(programs):
			c.refuse("behavior", e, "Program is none the scenario declares")
		case int(b.Machine.State) >= len(w.Resources.Machines[component.SpeciesDataFirst+component.SpeciesType(b.Program)]):
			c.refuse("behavior", e, "Machine.State is none its program has")
		case uint(b.PatternIndex) >= uint(len(programs[b.Program].Look.Frames)):
			c.refuse("behavior", e, "PatternIndex is no frame of its look")
		}
	}
	var feet []vmath.Footprint
	for i := range s.Navigation {
		if foot := s.Navigation[i].Value.Footprint; !slices.Contains(feet, foot) {
			if feet = append(feet, foot); len(feet) > int(component.SpeciesMax) {
				c.refuse("navigation", s.Navigation[i].Entity, "Footprint is one more than there are species")
				return
			}
		}
	}
}

// Finite reports a float a run can go on from: a number, and one so far from the last
// there is that its square is a number too
func Finite[T ~float32 | ~float64](v T) bool { return math.Abs(float64(v)) <= 1e100 }
