package engine

import "github.com/lixenwraith/vif/internal/core"

// ComponentBit indexes a store's bit in an entity's Mask
type ComponentBit uint8

// Mask is the stores an entity is in, a bit each
type Mask [maskWords]uint64

func (m *Mask) set(b ComponentBit)   { m[(b>>6)&(maskWords-1)] |= 1 << (b & 63) }
func (m *Mask) unset(b ComponentBit) { m[(b>>6)&(maskWords-1)] &^= 1 << (b & 63) }

func (m *Mask) or(o Mask) {
	for i := 0; i < maskWords; i++ {
		m[i] |= o[i]
	}
}

// Has reports whether the mask holds the store's bit
func (m Mask) Has(b ComponentBit) bool { return m[(b>>6)&(maskWords-1)]&(1<<(b&63)) != 0 }

func (m Mask) empty() bool { return m == Mask{} }

// MaskOf is the mask of the stores named
func MaskOf(bits ...ComponentBit) (m Mask) {
	for _, b := range bits {
		m.set(b)
	}
	return m
}

// maskTable is every entity's mask as a sparse set, a store's shape: rows[i] is
// entities[i]'s mask and index finds the row, so memory follows the live entities
// and a write hashes nothing.
type maskTable struct {
	index    sparseIndex
	rows     []Mask
	entities []core.Entity // parallel to rows
}

func (t *maskTable) init(n int) {
	t.rows, t.entities = make([]Mask, 0, n), make([]core.Entity, 0, n)
}

// add sets a store's bit, tracking an entity new to the world
func (t *maskTable) add(e core.Entity, b ComponentBit) {
	if i, ok := t.index.get(e); ok {
		t.rows[i].set(b)
		return
	}
	t.index.set(e, int32(len(t.rows)))
	var m Mask
	m.set(b)
	t.rows = append(t.rows, m)
	t.entities = append(t.entities, e)
}

func (t *maskTable) remove(e core.Entity, b ComponentBit) {
	if i, ok := t.index.get(e); ok {
		t.rows[i].unset(b)
	}
}

func (t *maskTable) get(e core.Entity) (Mask, bool) {
	if i, ok := t.index.get(e); ok {
		return t.rows[i], true
	}
	return Mask{}, false
}

func (t *maskTable) has(e core.Entity) bool {
	_, ok := t.index.get(e)
	return ok
}

// drop stops tracking e, moving the last row into its place
func (t *maskTable) drop(e core.Entity) {
	i, ok := t.index.get(e)
	if !ok {
		return
	}
	last := int32(len(t.rows) - 1)
	if i != last {
		moved := t.entities[last]
		t.rows[i], t.entities[i] = t.rows[last], moved
		t.index.set(moved, i)
	}
	t.rows, t.entities = t.rows[:last], t.entities[:last]
	t.index.del(e)
}

func (t *maskTable) len() int { return len(t.rows) }

func (t *maskTable) clear() {
	t.index.clear()
	t.rows, t.entities = t.rows[:0], t.entities[:0]
}

// each visits every tracked entity; the visitor drops none
func (t *maskTable) each(yield func(core.Entity, Mask) bool) {
	for i, e := range t.entities {
		if !yield(e, t.rows[i]) {
			return
		}
	}
}

// maskCopy is the table detached from its world, in row order
type maskCopy struct {
	rows     []Mask
	entities []core.Entity
}

// copyOut detaches the table into reuse's storage, which nothing may read after
func (t *maskTable) copyOut(reuse maskCopy) maskCopy {
	return maskCopy{rows: append(reuse.rows[:0], t.rows...), entities: append(reuse.entities[:0], t.entities...)}
}

func (t *maskTable) copyIn(c maskCopy) {
	t.clear()
	t.rows, t.entities = append(t.rows, c.rows...), append(t.entities, c.entities...)
	for i, e := range t.entities {
		t.index.set(e, int32(i))
	}
}
