package engine

import (
	"cmp"
	"encoding/binary"
	"errors"
	"math"
	"slices"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
)

// A player frame is one participant's player domain at a tick, as integers: every
// store's rows by entity, a component as its leaves in declaration order, a float
// as its count of parameter.FeedPlayerQuantum. A coder sends it against the frame
// before it, a store's rows gone, set whole and changed by their differences, a
// leaf a column, and a spectator's world takes what its coder decoded.
type playerFrame [playerStoreCount]storeLeaves

// storeLeaves is one store's rows in a frame: the entities ascending, where each
// row's leaves end, the leaves, and to a decoder the frame each row last changed in.
type storeLeaves struct {
	entities []core.Entity
	ends     []int32
	leaves   []int64
	stamps   []uint32
}

func (s *storeLeaves) reset() {
	s.entities, s.ends, s.leaves, s.stamps = s.entities[:0], s.ends[:0], s.leaves[:0], s.stamps[:0]
}

func (s *storeLeaves) row(i int) []int64 {
	start := int32(0)
	if i > 0 {
		start = s.ends[i-1]
	}
	return s.leaves[start:s.ends[i]]
}

// add closes the row whose leaves were appended last as e's, changed in frame stamp.
func (s *storeLeaves) add(e core.Entity, stamp uint32) {
	s.entities, s.ends, s.stamps = append(s.entities, e), append(s.ends, int32(len(s.leaves))), append(s.stamps, stamp)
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
		dst.add(entities[i], 0)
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

// reconcilePlayerStore brings a store's player rows to rows, which are by entity: those it
// lacks leave, then each one stamped past since, or that the store does not hold, is
// written. One past the ranges outside holds it to, nil for none, is left out until it is
// back inside them, with the rows beside it written. emptied names both.
func reconcilePlayerStore[T any](s *Store[T], rows []StoreEntry[T], stamps []uint32, since uint32, outside func(*T) string, emptied *[]core.Entity) {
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
		switch e := rows[i].Entity; {
		case stamps[i] <= since && s.HasEntity(e):
		case outside != nil && outside(&rows[i].Value) != "":
			s.RemoveEntity(e)
			*emptied = append(*emptied, e)
		default:
			s.SetComponent(e, rows[i].Value)
		}
	}
}

// reconcilePlayerPositions is reconcilePlayerStore for the placements.
func reconcilePlayerPositions(p *Position, rows []StoreEntry[component.PositionComponent], stamps []uint32, since uint32, emptied *[]core.Entity) {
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
		switch e := rows[i].Entity; {
		case stamps[i] <= since && p.HasPosition(e):
		case outsidePositions(&rows[i].Value) != "":
			p.RemoveEntity(e)
			*emptied = append(*emptied, e)
		default:
			p.SetPosition(e, rows[i].Value)
		}
	}
}

func holdsRow[T any](rows []StoreEntry[T], e core.Entity) bool {
	_, ok := slices.BinarySearchFunc(rows, e, func(r StoreEntry[T], e core.Entity) int { return cmp.Compare(r.Entity, e) })
	return ok
}

// A frame's flags: key stands alone, its decoder dropping what it held, and partial
// left some stores' changed rows for a later frame, past its budget. blasts and view
// follow the stores with the explosion centers, whole, and the cursor's view: what
// its player sees that no store holds, sent as it changes and with every key.
const (
	playerFrameKey     = 1
	playerFramePartial = 2
	playerFrameBlasts  = 4
	playerFrameView    = 8
)

// ErrPlayerFrameUnkeyed refuses a frame of differences with no frame to apply it to.
var ErrPlayerFrameUnkeyed = errors.New("player frame: differences from a frame not held")

// PlayerCoder holds the frame both ends of one player domain agreed on last: its
// encoder's as its world stood, less the changes still waiting their turn, and its
// decoder's as it was told.
type PlayerCoder struct {
	last, next playerFrame
	held       bool
	partial    bool   // the frame taken last left changes waiting
	frames     uint32 // frames decoded: what stamps a row with the last that changed it
	installed  uint32 // of them, the last an install wrote
	turn       int    // where the stores a budget leaves take their turn from

	order      []int32
	gone       []core.Entity
	set, moved storeLeaves // a frame's rows set whole, and its changed rows' differences
	from       []int32     // each changed row's row in last
	parts      [playerStoreCount]storePart
	body       []byte
	pairs      []int32
	sized      []int32 // the stores with changed rows, smallest first
	rows       PlayerWorldState
	emptied    []core.Entity

	blasts, view []int64 // the centers and the view as the frame carrying each last had them
	blastSeq     uint64  // to an encoder, the TransientResource.ExplosionSeq it sent last
	blasted      uint32  // to a decoder, the frame that carried the centers held
	scratch      []int64
	centers      []ExplosionCenter
}

// storePart is one store's share of a frame being encoded, as ranges: its gone and
// set lists and its changed list in the body, and its changed rows among the pairs,
// each a row of next and then its row in last.
type storePart struct{ lists, changes, pairs [2]int }

// Reset drops the frame held: the next Encode is whole, and Decode waits for one.
func (c *PlayerCoder) Reset() { c.held = false }

// Partial reports that the frame decoded last left changes waiting for a later one.
func (c *PlayerCoder) Partial() bool { return c.partial }

// Encode appends w's player domain as it differs from the frame encoded last, whole
// where key says so or none is held. budget, 0 for none, bounds its changed rows
// (choose): the stores left wait for a later frame, and the rows gone and set never
// wait. Caller MUST hold w's updateMutex.
func (c *PlayerCoder) Encode(dst []byte, w *World, key bool, budget int) []byte {
	w.capturePlayerLeaves(&c.next, &c.order)
	flags := byte(0)
	if key || !c.held {
		flags = playerFrameKey
		for i := range c.last {
			c.last[i].reset()
		}
	}
	seq, centers := uint64(0), []ExplosionCenter(nil)
	if t := w.Resources.Transient; t != nil {
		seq, centers = t.ExplosionSeq, t.ExplosionCenters()
	}
	if flags&playerFrameKey != 0 || seq != c.blastSeq {
		flags |= playerFrameBlasts
		c.blasts, c.blastSeq = c.blasts[:0], seq
		for i := range centers {
			c.blasts = blastLeaves(c.blasts, &centers[i])
		}
	}
	var view component.CursorViewComponent
	if p := w.Resources.Player; p != nil {
		view, _ = w.Components.CursorView.GetComponent(p.Entity)
	}
	if c.scratch = viewLeaves(c.scratch[:0], &view); flags&playerFrameKey != 0 || !slices.Equal(c.scratch, c.view) {
		flags |= playerFrameView
		c.view, c.scratch = c.scratch, c.view
	}
	body, pairs := c.body[:0], c.pairs[:0]
	for i := range c.next {
		p, last, next := &c.parts[i], &c.last[i], &c.next[i]
		p.pairs[0], p.lists[0] = len(pairs), len(body)
		pairs = c.diffStore(pairs, last, next)
		if len(c.gone)+len(c.order) > 0 {
			body = appendSet(appendIDs(body, len(c.gone), func(n int) core.Entity { return c.gone[n] }), c.order, next)
		}
		p.pairs[1], p.lists[1], p.changes[0] = len(pairs), len(body), len(body)
		if moved := pairs[p.pairs[0]:]; len(moved) > 0 {
			body = appendChanges(body, moved, last, next)
		}
		p.changes[1] = len(body)
	}
	var stores uint64
	sent := c.choose(budget)
	for i := range c.parts {
		p := &c.parts[i]
		if sent&(1<<i) == 0 && p.changes[1] > p.changes[0] {
			// What waits is still what the decoder holds
			for m := p.pairs[0]; m < p.pairs[1]; m += 2 {
				copy(c.next[i].row(int(pairs[m])), c.last[i].row(int(pairs[m+1])))
			}
			flags |= playerFramePartial
		}
		if sent&(1<<i) != 0 || p.lists[1] > p.lists[0] {
			stores |= 1 << i
		}
	}
	dst = binary.AppendUvarint(append(dst, flags), stores)
	for i := range c.parts {
		p := &c.parts[i]
		if stores&(1<<i) == 0 {
			continue
		}
		if dst = append(dst, body[p.lists[0]:p.lists[1]]...); p.lists[1] == p.lists[0] {
			dst = append(dst, 0, 0)
		}
		if sent&(1<<i) != 0 {
			dst = append(dst, body[p.changes[0]:p.changes[1]]...)
		} else {
			dst = append(dst, 0)
		}
	}
	if flags&playerFrameBlasts != 0 {
		dst = appendLeaves(dst, c.blasts)
	}
	if flags&playerFrameView != 0 {
		dst = appendLeaves(dst, c.view)
	}
	c.body, c.pairs, c.last, c.next, c.held = body, pairs, c.next, c.last, true
	return dst
}

// appendLeaves appends a section of leaves: their count, then each.
func appendLeaves(dst []byte, leaves []int64) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(leaves)))
	for _, v := range leaves {
		dst = binary.AppendVarint(dst, v)
	}
	return dst
}

// readLeaves reads a section appendLeaves wrote over dst.
func readLeaves(r *columnReader, dst []int64) []int64 {
	dst = dst[:0]
	for n := r.rows(); n > 0; n-- {
		dst = append(dst, r.varint())
	}
	return dst
}

func blastLeaves(dst []int64, b *ExplosionCenter) []int64 {
	dst = putFloat(putFloat(putInt(putInt(dst, b.X), b.Y), b.Radius), b.Intensity)
	dst = putUint(putInt(putInt(dst, b.Age), b.DurNano), b.Type)
	for _, c := range [...]color.RGB{b.Color, b.Glow} {
		dst = putUint(putUint(putUint(dst, c.R), c.G), c.B)
	}
	return dst
}

func takeBlast(b *ExplosionCenter, r *leafReader) {
	takeInt(&b.X, r)
	takeInt(&b.Y, r)
	takeFloat(&b.Radius, r)
	takeFloat(&b.Intensity, r)
	takeInt(&b.Age, r)
	takeInt(&b.DurNano, r)
	takeUint(&b.Type, r)
	for _, c := range [...]*color.RGB{&b.Color, &b.Glow} {
		takeUint(&c.R, r)
		takeUint(&c.G, r)
		takeUint(&c.B, r)
	}
	r.bad = r.bad || b.Type >= event.ExplosionTypeCount
}

func viewLeaves(dst []int64, v *component.CursorViewComponent) []int64 {
	dst = putBool(putInt(putInt(dst, v.ErrorFlashRemaining), v.BurstFlashRemaining), v.BlinkActive)
	return putInt(putInt(putInt(dst, v.BlinkType), v.BlinkLevel), v.BlinkRemaining)
}

func takeView(v *component.CursorViewComponent, r *leafReader) {
	takeInt(&v.ErrorFlashRemaining, r)
	takeInt(&v.BurstFlashRemaining, r)
	takeBool(&v.BlinkActive, r)
	takeInt(&v.BlinkType, r)
	takeInt(&v.BlinkLevel, r)
	takeInt(&v.BlinkRemaining, r)
}

// choose names the stores whose changed rows a frame of budget bytes of them
// carries: the smallest first while they fit, so a few rows never wait behind a
// storm's, then of those left the one first in turn, whatever its size.
func (c *PlayerCoder) choose(budget int) (sent uint64) {
	size := func(i int32) int { return c.parts[i].changes[1] - c.parts[i].changes[0] }
	sized := c.sized[:0]
	for i := range c.parts {
		if size(int32(i)) > 0 {
			sized = append(sized, int32(i))
		}
	}
	c.sized = sized
	slices.SortFunc(sized, func(a, b int32) int { return cmp.Or(cmp.Compare(size(a), size(b)), cmp.Compare(a, b)) })
	used, left := 0, uint64(0)
	for _, i := range sized {
		if budget <= 0 || used+size(i) <= budget {
			sent, used = sent|1<<i, used+size(i)
		} else {
			left |= 1 << i
		}
	}
	for n := range c.parts {
		if i := (c.turn + n) % len(c.parts); left&(1<<i) != 0 {
			c.turn = (i + 1) % len(c.parts)
			return sent | 1<<i
		}
	}
	return sent
}

// diffStore reads next's rows against last's: the entities gone into c.gone, the
// rows new or of another width into c.order, and each changed row appended to pairs,
// its index in next and then in last.
func (c *PlayerCoder) diffStore(pairs []int32, last, next *storeLeaves) []int32 {
	gone, set := c.gone[:0], c.order[:0]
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
				pairs = append(pairs, int32(j), int32(i))
			}
			i, j = i+1, j+1
		}
	}
	c.gone, c.order = gone, set
	return pairs
}

// appendIDs appends a list's count and its entities, ascending, each as its step
// from the one before.
func appendIDs(dst []byte, n int, at func(int) core.Entity) []byte {
	dst = binary.AppendUvarint(dst, uint64(n))
	var prev uint64
	for i := range n {
		id := at(i).ID()
		dst = binary.AppendUvarint(dst, id-prev)
		prev = id
	}
	return dst
}

// appendSet appends the rows of next that set names, whole: their entities, their
// widths, then their leaves, a column a leaf.
func appendSet(dst []byte, set []int32, next *storeLeaves) []byte {
	dst = appendIDs(dst, len(set), func(n int) core.Entity { return next.entities[set[n]] })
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
	return dst
}

// appendChanges appends the changed rows moved pairs: their entities, then each
// leaf's difference from last's, a column a leaf.
func appendChanges(dst []byte, moved []int32, last, next *storeLeaves) []byte {
	dst = appendIDs(dst, len(moved)/2, func(n int) core.Entity { return next.entities[moved[2*n]] })
	widest := 0
	for m := 0; m < len(moved); m += 2 {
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

// Decode takes one frame Encode wrote and holds what it makes of the frame held, of
// parameter.FeedPlayerHeld rows and leaves at most, as frames of differences could add
// to it without end. A frame it cannot apply drops that: the next whole one starts it
// again.
func (c *PlayerCoder) Decode(frame []byte) error {
	if len(frame) == 0 || frame[0]&^(playerFrameKey|playerFramePartial|playerFrameBlasts|playerFrameView) != 0 {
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
	c.frames++
	r := newColumnReader(frame[1:])
	stores := r.uvarint()
	if stores>>playerStoreCount != 0 {
		r.fail("a store past the last")
	}
	held := 0
	for i := range c.next {
		holds := &c.last[i]
		if stores&(1<<i) != 0 {
			c.decodeStore(r, holds, &c.next[i])
			holds = &c.next[i]
		}
		if held += len(holds.entities) + len(holds.leaves); held > parameter.FeedPlayerHeld {
			r.fail("a domain of over %d rows and leaves", parameter.FeedPlayerHeld)
		}
	}
	if frame[0]&playerFrameBlasts != 0 {
		c.blasts, c.blasted = readLeaves(r, c.blasts), c.frames
	}
	if frame[0]&playerFrameView != 0 {
		c.view = readLeaves(r, c.view)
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
	c.held, c.partial = true, frame[0]&playerFramePartial != 0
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

// decodeStore reads one store's lists and writes next as last with them applied, a
// row set or changed stamped with this frame.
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
			next.add(c.set.entities[s], c.frames)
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
			next.add(e, c.frames)
			m++
		default:
			next.leaves = append(next.leaves, row...)
			next.add(e, last.stamps[i])
		}
		i++
	}
	if g != len(c.gone) {
		r.fail("an entity gone that was not held")
	}
}

// Install brings w's player domain to the frame decoded last, its allocator past the
// frame's, and the view to the cursor w looks from. While that frame is partial, and
// unless whole says otherwise, only the rows changed since the last install are
// written: w's own systems move what waits. The centers are written as a frame brings
// them, or whole, aged by the frames since. Caller MUST hold updateMutex.
func (c *PlayerCoder) Install(w *World, whole bool) error {
	if !c.held {
		return ErrPlayerFrameUnkeyed
	}
	var view component.CursorViewComponent
	if !restorePlayerRows(&c.rows, &c.last) || !c.restoreScene(&view) {
		c.held = false
		return errors.New("player frame: leaves that make no component")
	}
	if t := w.Resources.Transient; t != nil && (whole || c.blasted > c.installed) {
		late := int64(c.frames-c.blasted) * w.Resources.Time.DeltaTimeNano()
		t.ExplosionCount = 0
		for _, b := range c.centers {
			if b.Age += late; b.Age < b.DurNano {
				t.ExplosionBacking[t.ExplosionCount] = b
				t.ExplosionCount++
			}
		}
		t.ExplosionSeq++
	}
	if p := w.Resources.Player; p != nil {
		if v, ok := w.Components.CursorView.GetPtr(p.Viewed()); ok {
			*v = view
		}
	}
	since := c.installed
	if whole || !c.partial {
		since = 0
	}
	c.emptied, c.installed = c.emptied[:0], c.frames
	w.reconcilePlayerWorld(&c.rows, &c.last, since, &c.emptied)
	// A store that let its last row of an entity go leaves the entity's empty mask
	for _, e := range c.emptied {
		if mask, ok := w.masks.get(e); ok && mask.empty() {
			w.masks.drop(e)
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

// restoreScene reads the centers and the view back, reporting whether their leaves
// make them.
func (c *PlayerCoder) restoreScene(view *component.CursorViewComponent) bool {
	r := leafReader{src: c.blasts}
	c.centers = c.centers[:0]
	for r.pos < len(r.src) && len(c.centers) < parameter.ExplosionCenterCap {
		c.centers = append(c.centers, ExplosionCenter{})
		takeBlast(&c.centers[len(c.centers)-1], &r)
	}
	v := leafReader{src: c.view}
	if len(c.view) > 0 {
		takeView(view, &v)
	}
	return !r.bad && r.pos == len(r.src) && !v.bad && v.pos == len(v.src)
}

// Uninstall empties w's player domain and the cursor views Install wrote: what a
// viewer holds of a player its feed no longer shows. Caller MUST hold updateMutex.
func Uninstall(w *World) {
	w.DestroyDomainEntities(core.DomainPlayer)
	w.Components.CursorView.Each(func(_ core.Entity, v *component.CursorViewComponent) bool {
		*v = component.CursorViewComponent{}
		return true
	})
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

// takeSlice reads a slice's length, an element taking least leaves or more.
func takeSlice[T any](p *[]T, r *leafReader, least int) {
	switch n := r.next(); {
	case n == 0:
		*p = nil
	case n < 0 || n-1 > int64((len(r.src)-r.pos)/least):
		r.bad = true
		*p = nil
	default:
		*p = make([]T, n-1)
	}
}
