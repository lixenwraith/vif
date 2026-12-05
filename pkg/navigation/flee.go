package navigation

import (
	"math/bits"

	"github.com/lixenwraith/vif/pkg/vmath"
)

// FleeTerms weigh a Flee search: Reach is the farthest weighted distance it
// settles, Weight how many thousandths of a unit of the way one unit of the
// threats' distance is worth, and Unreached the threats' distance a cell their
// field does not reach counts at. A step ending nearer the threats than Danger and
// than the start costs Closing thousandths of a unit more for each unit nearer.
type FleeTerms struct {
	Reach     int32
	Weight    int32
	Unreached int32
	Danger    int32
	Closing   int32
}

// Flee is where a body running from threats may head: a search out from its cell
// over one grid as far as a reach, scoring each cell it settles by how far the
// threats' field puts it from them, weighed against the way there, which costs
// more where it runs nearer them. The search's tree answers the way to every cell
// it settled until the next. Scratch is reused.
type Flee struct {
	w       int
	dist    []int32 // the way's cost, its closing included
	way     []int32 // the way's length, its steps' costs alone
	from    []int32 // the cell each one was reached from, -1 at a start
	score   []int64
	seen    []uint32 // the search a cell was settled in
	shut    []uint32 // the search a cell was shut to
	gen     uint32
	settled []int32 // in the order the search settled them
	best    int32   // the cell scoring highest, the first of equals; -1 for none
}

// Search runs from (x, y) over g, a blocked cell searching from its passable
// neighbors a step away, against threat, a field on g's size; a field of another
// size, or none valid, reaches no cell. It enters none of the cells shut lists but
// a start. It reports whether it settled any cell.
func (f *Flee) Search(g *SearchGrid, c *Costs, x, y int, threat *FlowField, shut []vmath.Point, t FleeTerms) bool {
	n := g.w * g.h
	f.w = g.w
	f.dist, f.way, f.from, f.score = grow(f.dist, n), grow(f.way, n), grow(f.from, n), grow(f.score, n)
	f.seen, f.shut = grow(f.seen, n), grow(f.shut, n)
	if f.gen++; f.gen == 0 {
		clear(f.seen[:cap(f.seen)])
		clear(f.shut[:cap(f.shut)])
		f.gen = 1
	}
	f.settled, f.best = f.settled[:0], -1
	if x < 0 || y < 0 || x >= g.w || y >= g.h {
		return false
	}
	for _, p := range shut {
		if g.inside(p) {
			f.shut[p.Y*g.w+p.X] = f.gen
		}
	}
	known := threat != nil && threat.Valid && threat.Width == g.w && threat.Height == g.h
	away := func(idx int32) int32 {
		if known && threat.VisitedGen[idx] == threat.CurrentGen && threat.Distances[idx] < CostUnreachable {
			return threat.Distances[idx]
		}
		return t.Unreached
	}
	wary := min(away(int32(y*g.w+x)), t.Danger)

	// No queued cost runs past the reach, however dear a step
	g.reset(0, max(t.Reach, c.Diag))
	start := func(idx, cost int32) {
		f.dist[idx], f.way[idx], f.from[idx], f.seen[idx] = cost, cost, -1, f.gen
		g.push(idx, cost)
	}
	if !g.Blocked(x, y) {
		start(int32(y*g.w+x), 0)
	} else {
		for k, d := range DirVectors {
			if nx, ny := x+d[0], y+d[1]; !g.Blocked(nx, ny) {
				start(int32(ny*g.w+nx), c.dir[k])
			}
		}
	}

	for idx, d, ok := g.pop(); ok; idx, d, ok = g.pop() {
		if f.dist[idx] != d {
			continue
		}
		f.score[idx] = int64(away(idx))*int64(t.Weight)/1000 - int64(d)
		if f.best < 0 || f.score[idx] > f.score[f.best] {
			f.best = idx
		}
		f.settled = append(f.settled, idx)

		for m := g.open[idx]; m != 0; m &= m - 1 {
			k := bits.TrailingZeros8(m)
			nIdx := idx + g.step[k]
			if f.shut[nIdx] == f.gen {
				continue
			}
			nd := d + c.dir[k] + int32(int64(max(wary-away(nIdx), 0))*int64(t.Closing)/1000)
			if nd <= t.Reach && (f.seen[nIdx] != f.gen || nd < f.dist[nIdx]) {
				f.dist[nIdx], f.way[nIdx], f.from[nIdx], f.seen[nIdx] = nd, f.way[idx]+c.dir[k], idx, f.gen
				g.push(nIdx, nd)
			}
		}
	}
	return f.best >= 0
}

// Best is the highest score the last search found, and the cell holding it
func (f *Flee) Best() (int64, vmath.Point, bool) {
	if f.best < 0 {
		return 0, vmath.Point{}, false
	}
	return f.score[f.best], f.point(f.best), true
}

// Score is a cell's score and the length of the way to it, ok false for a cell
// the last search did not settle
func (f *Flee) Score(p vmath.Point) (score int64, way int32, ok bool) {
	idx, ok := f.index(p)
	if !ok {
		return 0, 0, false
	}
	return f.score[idx], f.way[idx], true
}

// Pick draws a cell among those the last search scored within band of the best:
// the draw's share of how many qualify picks one in the order they were settled,
// a start only when nothing else qualifies, so a pick moves the body
func (f *Flee) Pick(band int64, draw uint64) (vmath.Point, bool) {
	if f.best < 0 {
		return vmath.Point{}, false
	}
	floor := f.score[f.best] - max(band, 0)
	moves, stays := 0, 0
	for _, idx := range f.settled {
		switch {
		case f.score[idx] < floor:
		case f.from[idx] >= 0:
			moves++
		default:
			stays++
		}
	}
	away, n := moves > 0, moves
	if !away {
		n = stays
	}
	k := int(draw % uint64(n))
	for _, idx := range f.settled {
		if f.score[idx] >= floor && (f.from[idx] >= 0) == away {
			if k == 0 {
				return f.point(idx), true
			}
			k--
		}
	}
	return vmath.Point{}, false
}

// Toward is the first cell on the way to p as far along as ahead from where the
// search began, p itself when the way is no longer; ok false for a cell the last
// search did not settle
func (f *Flee) Toward(p vmath.Point, ahead int32) (vmath.Point, bool) {
	at, ok := f.index(p)
	if !ok {
		return p, false
	}
	for f.from[at] >= 0 && f.way[f.from[at]] >= ahead {
		at = f.from[at]
	}
	return f.point(at), true
}

// index is p's cell index, ok when the last search settled it
func (f *Flee) index(p vmath.Point) (int32, bool) {
	if f.w == 0 || p.X < 0 || p.Y < 0 || p.X >= f.w || p.Y*f.w+p.X >= len(f.seen) {
		return 0, false
	}
	idx := int32(p.Y*f.w + p.X)
	return idx, f.seen[idx] == f.gen
}

func (f *Flee) point(idx int32) vmath.Point { return vmath.Point{X: int(idx) % f.w, Y: int(idx) / f.w} }
