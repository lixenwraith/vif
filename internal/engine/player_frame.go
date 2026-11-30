package engine

import (
	"cmp"
	"encoding/binary"
	"errors"
	"math"
	"slices"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
)

// A player frame is one participant's player domain at a tick, as integers: every
// store's rows by entity, a component as its leaves in declaration order, a float
// as its count of parameter.FeedPlayerQuantum. A coder sends it against the frame
// before it, a store's rows gone, set whole and changed by their differences, a
// leaf a column, and a spectator's world takes what its coder decoded.
type playerFrame [playerStoreCount]storeLeaves

// storeLeaves is one store's rows in a frame: the entities ascending, where each
// row's leaves end, and the leaves.
type storeLeaves struct {
	entities []core.Entity
	ends     []int32
	leaves   []int64
}

func (s *storeLeaves) reset() {
	s.entities, s.ends, s.leaves = s.entities[:0], s.ends[:0], s.leaves[:0]
}

func (s *storeLeaves) row(i int) []int64 {
	start := int32(0)
	if i > 0 {
		start = s.ends[i-1]
	}
	return s.leaves[start:s.ends[i]]
}

// add closes the row whose leaves were appended last as e's.
func (s *storeLeaves) add(e core.Entity) {
	s.entities, s.ends = append(s.entities, e), append(s.ends, int32(len(s.leaves)))
}

// captureLeaves reads a store's player rows into dst, by entity.
func captureLeaves[T any](dst *storeLeaves, dense []T, entities []core.Entity, order *[]int32, flatten func([]int64, *T) []int64) {
	dst.reset()
	rows, sorted := (*order)[:0], true
	for i, e := range entities {
		if e.Domain() != core.DomainPlayer {
			continue
		}
		sorted = sorted && (len(rows) == 0 || entities[rows[len(rows)-1]] < e)
		rows = append(rows, int32(i))
	}
	if !sorted {
		slices.SortFunc(rows, func(a, b int32) int { return cmp.Compare(entities[a], entities[b]) })
	}
	for _, i := range rows {
		dst.leaves = flatten(dst.leaves, &dense[i])
		dst.add(entities[i])
	}
	*order = rows
}

// restoreRows reads a store's rows back as components over dst's storage.
func restoreRows[T any](dst []StoreEntry[T], s *storeLeaves, restore func(*T, *leafReader), ok bool) ([]StoreEntry[T], bool) {
	for i, e := range s.entities {
		row, r := StoreEntry[T]{Entity: e}, leafReader{src: s.row(i)}
		restore(&row.Value, &r)
		ok = ok && !r.bad && r.pos == len(r.src)
		dst = append(dst, row)
	}
	return dst, ok
}

// reconcilePlayerStore brings a store's player rows to rows, which are by entity:
// those it lacks leave, named in emptied, then each is written.
func reconcilePlayerStore[T any](s *Store[T], rows []StoreEntry[T], emptied *[]core.Entity) {
	n := len(*emptied)
	for _, e := range s.entities {
		if e.Domain() == core.DomainPlayer && !holdsRow(rows, e) {
			*emptied = append(*emptied, e)
		}
	}
	for _, e := range (*emptied)[n:] {
		s.RemoveEntity(e)
	}
	for i := range rows {
		s.SetComponent(rows[i].Entity, rows[i].Value)
	}
}

// reconcilePlayerPositions is reconcilePlayerStore for the placements.
func reconcilePlayerPositions(p *Position, rows []StoreEntry[component.PositionComponent], emptied *[]core.Entity) {
	n := len(*emptied)
	for _, e := range p.entities {
		if e.Domain() == core.DomainPlayer && !holdsRow(rows, e) {
			*emptied = append(*emptied, e)
		}
	}
	for _, e := range (*emptied)[n:] {
		p.RemoveEntity(e)
	}
	for i := range rows {
		p.SetPosition(rows[i].Entity, rows[i].Value)
	}
}

func holdsRow[T any](rows []StoreEntry[T], e core.Entity) bool {
	_, ok := slices.BinarySearchFunc(rows, e, func(r StoreEntry[T], e core.Entity) int { return cmp.Compare(r.Entity, e) })
	return ok
}

// playerFrameKey flags a frame that stands alone: its decoder drops what it held.
const playerFrameKey = 1

// ErrPlayerFrameUnkeyed refuses a frame of differences with no frame to apply it to.
var ErrPlayerFrameUnkeyed = errors.New("player frame: differences from a frame not held")

// PlayerCoder holds the frame both ends of one player domain agreed on last: its
// encoder's as its world stood, its decoder's as it was told.
type PlayerCoder struct {
	last, next playerFrame
	held       bool

	order      []int32
	gone       []core.Entity
	set, moved storeLeaves // a frame's rows set whole, and its changed rows' differences
	from       []int32     // each changed row's row in last
	body       []byte
	rows       PlayerWorldState
	emptied    []core.Entity
}

// Reset drops the frame held: the next Encode is whole, and Decode waits for one.
func (c *PlayerCoder) Reset() { c.held = false }

// Encode appends w's player domain as it differs from the frame encoded last, whole
// where key says so or none is held. Caller MUST hold w's updateMutex.
func (c *PlayerCoder) Encode(dst []byte, w *World, key bool) []byte {
	w.capturePlayerLeaves(&c.next, &c.order)
	flags := byte(0)
	if key || !c.held {
		flags = playerFrameKey
		for i := range c.last {
			c.last[i].reset()
		}
	}
	var stores uint64
	body := c.body[:0]
	for i := range c.next {
		n := len(body)
		if body = c.encodeStore(body, &c.last[i], &c.next[i]); len(body) > n {
			stores |= 1 << i
		}
	}
	dst = binary.AppendUvarint(append(dst, flags), stores)
	dst = append(dst, body...)
	c.body, c.last, c.next, c.held = body, c.next, c.last, true
	return dst
}

// encodeStore appends next's rows against last's, nothing where they are the same:
// the entities gone, the rows set whole with their widths, and the changed rows'
// differences, each list's leaves a column.
func (c *PlayerCoder) encodeStore(dst []byte, last, next *storeLeaves) []byte {
	// moved pairs a changed row's index in next with its index in last
	gone, set, moved := c.gone[:0], c.order[:0], c.from[:0]
	for i, j := 0, 0; i < len(last.entities) || j < len(next.entities); {
		switch {
		case j == len(next.entities) || i < len(last.entities) && last.entities[i] < next.entities[j]:
			gone = append(gone, last.entities[i])
			i++
		case i == len(last.entities) || next.entities[j] < last.entities[i]:
			set = append(set, int32(j))
			j++
		default:
			if a, b := last.row(i), next.row(j); len(a) != len(b) {
				set = append(set, int32(j))
			} else if !slices.Equal(a, b) {
				moved = append(moved, int32(j), int32(i))
			}
			i, j = i+1, j+1
		}
	}
	c.gone, c.order, c.from = gone, set, moved
	if len(gone)+len(set)+len(moved) == 0 {
		return dst
	}
	dst = binary.AppendUvarint(dst, uint64(len(gone)))
	var prev uint64
	for _, e := range gone {
		dst = binary.AppendUvarint(dst, e.ID()-prev)
		prev = e.ID()
	}
	dst = binary.AppendUvarint(dst, uint64(len(set)))
	prev = 0
	for _, j := range set {
		id := next.entities[j].ID()
		dst = binary.AppendUvarint(dst, id-prev)
		prev = id
	}
	widest := 0
	for _, j := range set {
		n := len(next.row(int(j)))
		dst = binary.AppendUvarint(dst, uint64(n))
		widest = max(widest, n)
	}
	for k := range widest {
		for _, j := range set {
			if row := next.row(int(j)); k < len(row) {
				dst = binary.AppendVarint(dst, row[k])
			}
		}
	}
	dst = binary.AppendUvarint(dst, uint64(len(moved)/2))
	prev, widest = 0, 0
	for m := 0; m < len(moved); m += 2 {
		id := next.entities[moved[m]].ID()
		dst = binary.AppendUvarint(dst, id-prev)
		prev = id
		widest = max(widest, len(next.row(int(moved[m]))))
	}
	for k := range widest {
		for m := 0; m < len(moved); m += 2 {
			if row := next.row(int(moved[m])); k < len(row) {
				dst = binary.AppendVarint(dst, row[k]-last.row(int(moved[m+1]))[k])
			}
		}
	}
	return dst
}

// Decode takes one frame Encode wrote and holds what it makes of the frame held. A
// frame it cannot apply drops that: the next whole one starts it again.
func (c *PlayerCoder) Decode(frame []byte) error {
	if len(frame) == 0 || frame[0]&^playerFrameKey != 0 {
		c.held = false
		return errors.New("player frame: no flags it knows")
	}
	switch {
	case frame[0]&playerFrameKey != 0:
		for i := range c.last {
			c.last[i].reset()
		}
	case !c.held:
		return ErrPlayerFrameUnkeyed
	}
	r := newColumnReader(frame[1:])
	stores := r.uvarint()
	if stores>>playerStoreCount != 0 {
		r.fail("a store past the last")
	}
	for i := range c.next {
		if stores&(1<<i) != 0 {
			c.decodeStore(r, &c.last[i], &c.next[i])
		}
	}
	if err := r.done(); err != nil {
		c.held = false
		return err
	}
	for i := range c.next {
		if stores&(1<<i) != 0 {
			c.last[i], c.next[i] = c.next[i], c.last[i]
		}
	}
	c.held = true
	return nil
}

// readIDs reads a list's entities, ascending, each the player domain's.
func readIDs(r *columnReader, dst []core.Entity) []core.Entity {
	var id uint64
	for n := r.rows(); n > 0; n-- {
		step := r.uvarint()
		if step == 0 || step > core.EntityIDMax-id {
			r.fail("an entity out of order")
			return dst
		}
		id += step
		dst = append(dst, core.MakeEntity(core.DomainPlayer, id))
	}
	return dst
}

// readColumns fills s's leaves, a column a leaf, under the widths its ends give.
func readColumns(r *columnReader, s *storeLeaves) {
	total, widest := 0, 0
	if n := len(s.ends); n > 0 {
		total = int(s.ends[n-1])
	}
	s.leaves = slices.Grow(s.leaves[:0], total)[:total]
	for i := range s.entities {
		widest = max(widest, len(s.row(i)))
	}
	for k := range widest {
		for i := range s.entities {
			if row := s.row(i); k < len(row) {
				row[k] = r.varint()
			}
		}
	}
}

// decodeStore reads one store's lists and writes next as last with them applied.
func (c *PlayerCoder) decodeStore(r *columnReader, last, next *storeLeaves) {
	c.gone = readIDs(r, c.gone[:0])

	c.set.reset()
	c.set.entities = readIDs(r, c.set.entities)
	total := 0
	for range c.set.entities {
		total += r.promise(r.uvarint())
		c.set.ends = append(c.set.ends, int32(total))
	}
	readColumns(r, &c.set)

	c.moved.reset()
	c.moved.entities = readIDs(r, c.moved.entities)
	c.from, total = c.from[:0], 0
	for p, m := 0, 0; m < len(c.moved.entities); m++ {
		for p < len(last.entities) && last.entities[p] < c.moved.entities[m] {
			p++
		}
		if p == len(last.entities) || last.entities[p] != c.moved.entities[m] {
			r.fail("a change to an entity not held")
			return
		}
		total += r.promise(uint64(len(last.row(p))))
		c.from, c.moved.ends = append(c.from, int32(p)), append(c.moved.ends, int32(total))
	}
	readColumns(r, &c.moved)
	if r.err != nil {
		return
	}

	next.reset()
	g, s, m := 0, 0, 0
	for i := 0; i < len(last.entities) || s < len(c.set.entities); {
		if s < len(c.set.entities) && (i == len(last.entities) || c.set.entities[s] <= last.entities[i]) {
			if i < len(last.entities) && last.entities[i] == c.set.entities[s] {
				i++
			}
			next.leaves = append(next.leaves, c.set.row(s)...)
			next.add(c.set.entities[s])
			s++
			continue
		}
		e, row := last.entities[i], last.row(i)
		if g < len(c.gone) && c.gone[g] < e {
			break
		}
		switch {
		case g < len(c.gone) && c.gone[g] == e:
			g++
		case m < len(c.from) && int(c.from[m]) == i:
			for k, d := range c.moved.row(m) {
				next.leaves = append(next.leaves, row[k]+d)
			}
			next.add(e)
			m++
		default:
			next.leaves = append(next.leaves, row...)
			next.add(e)
		}
		i++
	}
	if g != len(c.gone) {
		r.fail("an entity gone that was not held")
	}
}

// Install brings w's player domain to the frame decoded last: what w held of its
// own leaves, and its allocator stands past the frame's. Caller MUST hold updateMutex.
func (c *PlayerCoder) Install(w *World) error {
	if !c.held {
		return ErrPlayerFrameUnkeyed
	}
	if !restorePlayerRows(&c.rows, &c.last) {
		c.held = false
		return errors.New("player frame: a row's leaves do not make its component")
	}
	c.emptied = c.emptied[:0]
	w.reconcilePlayerWorld(&c.rows, &c.emptied)
	// A store that let its last row of an entity go leaves the entity's empty mask
	for _, e := range c.emptied {
		if mask, ok := w.componentMask[e]; ok && mask == 0 {
			delete(w.componentMask, e)
		}
	}
	top := uint64(0)
	for i := range c.last {
		if n := len(c.last[i].entities); n > 0 {
			top = max(top, c.last[i].entities[n-1].ID())
		}
	}
	w.nextEntityID[core.DomainPlayer] = max(w.nextEntityID[core.DomainPlayer], top+1)
	return nil
}

// leafLimit bounds a float's count of quanta, so a leaf never wraps.
const leafLimit = 1 << 52

func putBool[T ~bool](dst []int64, v T) []int64 {
	if v {
		return append(dst, 1)
	}
	return append(dst, 0)
}

func putInt[T ~int | ~int8 | ~int16 | ~int32 | ~int64](dst []int64, v T) []int64 {
	return append(dst, int64(v))
}

func putUint[T ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr](dst []int64, v T) []int64 {
	return append(dst, int64(v))
}

// putFloat appends v's count of quanta: no number for none, the limit past it, and
// one quantum at least for a value that is not zero, which may divide.
func putFloat[T ~float32 | ~float64](dst []int64, v T) []int64 {
	q := math.Round(float64(v) * parameter.FeedPlayerQuantum)
	switch {
	case q != q:
		q = 0
	case q > leafLimit:
		q = leafLimit
	case q < -leafLimit:
		q = -leafLimit
	case q == 0 && v != 0:
		q = math.Copysign(1, float64(v))
	}
	return append(dst, int64(q))
}

func putString[T ~string](dst []int64, v T) []int64 {
	dst = append(dst, int64(len(v)))
	for i := range len(v) {
		dst = append(dst, int64(v[i]))
	}
	return dst
}

func putLen[T any](dst []int64, s []T) []int64 {
	if s == nil {
		return append(dst, 0)
	}
	return append(dst, int64(len(s))+1)
}

// leafReader reads a row's leaves back, bad once it was asked for more than it has
// or for a length they cannot cover.
type leafReader struct {
	src []int64
	pos int
	bad bool
}

func (r *leafReader) next() int64 {
	if r.pos >= len(r.src) {
		r.bad = true
		return 0
	}
	r.pos++
	return r.src[r.pos-1]
}

func takeBool[T ~bool](p *T, r *leafReader) { *p = r.next() != 0 }

func takeInt[T ~int | ~int8 | ~int16 | ~int32 | ~int64](p *T, r *leafReader) { *p = T(r.next()) }

func takeUint[T ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr](p *T, r *leafReader) {
	*p = T(r.next())
}

func takeFloat[T ~float32 | ~float64](p *T, r *leafReader) {
	*p = T(float64(r.next()) / parameter.FeedPlayerQuantum)
}

func takeString[T ~string](p *T, r *leafReader) {
	n := r.next()
	if n < 0 || n > int64(len(r.src)-r.pos) {
		r.bad = true
		return
	}
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.next())
	}
	*p = T(b)
}

func takeSlice[T any](p *[]T, r *leafReader) {
	switch n := r.next(); {
	case n == 0:
		*p = nil
	case n < 0 || n-1 > int64(len(r.src)-r.pos):
		r.bad = true
		*p = nil
	default:
		*p = make([]T, n-1)
	}
}
