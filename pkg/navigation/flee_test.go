package navigation

import (
	"math/bits"
	"math/rand/v2"
	"testing"

	"github.com/lixenwraith/vmath"
)

// FuzzFleeScoresEveryCellWithinReach: from any open cell a flee search settles the
// cells a plain Dijkstra entering no shut cell finds within reach, at its cost, and
// scores each by the threats' field against it; the first of the best leads, every
// way runs back one open step at a time, a cell ahead lies on it, and a pick lands
// within the band, moving if any cell there does. No search's scratch reaches the next.
func FuzzFleeScoresEveryCellWithinReach(f *testing.F) {
	for seed := range uint64(16) {
		f.Add(seed, uint8(seed*5), uint16(seed*41))
	}
	f.Fuzz(func(t *testing.T, seed uint64, density uint8, reach uint16) {
		rng := rand.New(rand.NewPCG(seed, uint64(density)))
		w, h, walls := randomWalls(rng, density)
		isBlocked := func(x, y int) bool { return x < 0 || y < 0 || x >= w || y >= h || walls[y*w+x] }
		blocked := bitsOf(w, h, isBlocked)
		g := new(SearchGrid)
		g.Fill(w, h, blocked)
		threats := make([]vmath.Point, 1+rng.IntN(3))
		for i := range threats {
			threats[i] = vmath.Point{X: rng.IntN(w), Y: rng.IntN(h)}
		}
		threat := NewFlowField(w, h)
		threat.Compute(threats, blocked)
		terms := FleeTerms{Reach: int32(reach % 700), Weight: int32(rng.IntN(4000)), Unreached: int32(rng.IntN(1000))}
		away := func(idx int32) int64 {
			if d := threat.GetDistance(int(idx)%w, int(idx)/w); d >= 0 {
				return int64(d)
			}
			return int64(terms.Unreached)
		}

		var fl Flee
		for range 3 {
			from := vmath.Point{X: rng.IntN(w), Y: rng.IntN(h)}
			if isBlocked(from.X, from.Y) {
				continue
			}
			// The start shut at times, and a cell off the grid
			shut, isShut, rate := []vmath.Point{{X: w, Y: -1}}, make([]bool, w*h), rng.IntN(40)
			for i := range isShut {
				if isShut[i] = rng.IntN(100) < rate; isShut[i] {
					shut = append(shut, vmath.Point{X: i % w, Y: i / w})
				}
			}
			if !fl.Search(g, &refCosts, from.X, from.Y, threat, shut, terms) {
				t.Fatalf("an open start %v settled nothing", from)
			}
			start := int32(from.Y*w + from.X)
			cost := fleeCosts(g, start, isShut)
			var best int64
			var bestAt vmath.Point
			settled := 0
			for idx, c := range cost {
				p := fl.point(int32(idx))
				score, way, ok := fl.Score(p)
				if want := c >= 0 && c <= terms.Reach; ok != want {
					t.Fatalf("from %v: %v settled %v, %d away within reach %d", from, p, ok, c, terms.Reach)
				}
				if !ok {
					continue
				}
				if way != c {
					t.Fatalf("from %v: %v is %d away, want %d", from, p, way, c)
				}
				if want := away(int32(idx))*int64(terms.Weight)/1000 - int64(c); score != want {
					t.Fatalf("from %v: %v scored %d, want %d", from, p, score, want)
				}
				if settled == 0 || score > best {
					best, bestAt = score, p
				}
				settled++
			}
			if settled != len(fl.settled) {
				t.Fatalf("from %v: %d cells settle, the search lists %d", from, settled, len(fl.settled))
			}
			// The first of equals is the first settled, not the first in row order
			got, at, _ := fl.Best()
			if got != best {
				t.Fatalf("from %v: best %d at %v, want %d (at %v in row order)", from, got, at, best, bestAt)
			}
			for _, idx := range fl.settled {
				if fl.score[idx] == best {
					if fl.point(idx) != at {
						t.Fatalf("from %v: the best is %v, the first of equals settled %v", from, at, fl.point(idx))
					}
					break
				}
			}

			for _, idx := range fl.settled {
				p := fl.point(idx)
				parent := fl.from[idx]
				if parent < 0 {
					if p != from {
						t.Fatalf("from %v: %v starts a way", from, p)
					}
					continue
				}
				if fl.seen[parent] != fl.gen {
					t.Fatalf("from %v: %v is reached from a cell not settled", from, p)
				}
				step := -1
				for m := g.open[parent]; m != 0; m &= m - 1 {
					if k := bits.TrailingZeros8(m); parent+g.step[k] == idx {
						step = k
					}
				}
				if step < 0 || fl.dist[parent]+refCosts.dir[step] != fl.dist[idx] {
					t.Fatalf("from %v: %v is no open step from %v at its cost", from, p, fl.point(parent))
				}
				ahead := int32(rng.IntN(int(fl.dist[idx]) + 1))
				q, ok := fl.Toward(p, ahead)
				_, qWay, _ := fl.Score(q)
				if !ok || qWay < ahead || qWay > fl.dist[idx] {
					t.Fatalf("from %v: %d ahead toward %v is %v at %d", from, ahead, p, q, qWay)
				}
				if again, _ := fl.Toward(p, qWay); again != q {
					t.Fatalf("from %v: %v is not on the way to %v", from, q, p)
				}
			}

			band := int64(rng.IntN(300)) - 20
			moves := false
			for _, idx := range fl.settled {
				moves = moves || fl.from[idx] >= 0 && fl.score[idx] >= best-max(band, 0)
			}
			for range 4 {
				p, ok := fl.Pick(band, rng.Uint64())
				score, way, settledP := fl.Score(p)
				if !ok || !settledP || score < best-max(band, 0) || moves != (way > 0) {
					t.Fatalf("from %v: band %d picked %v scoring %d at way %d; best %d, a move within %v", from, band, p, score, way, best, moves)
				}
			}
		}
	})
}

// fleeCosts is the shortest way from start to each cell, -1 for none, entering no
// shut cell: a Dijkstra selecting the nearest cell by a scan
func fleeCosts(g *SearchGrid, start int32, shut []bool) []int32 {
	cost, done := make([]int32, g.w*g.h), make([]bool, g.w*g.h)
	for i := range cost {
		cost[i] = -1
	}
	cost[start] = 0
	for {
		at := int32(-1)
		for i, c := range cost {
			if !done[i] && c >= 0 && (at < 0 || c < cost[at]) {
				at = int32(i)
			}
		}
		if at < 0 {
			return cost
		}
		done[at] = true
		for m := g.open[at]; m != 0; m &= m - 1 {
			k := bits.TrailingZeros8(m)
			if n := at + g.step[k]; !shut[n] && (cost[n] < 0 || cost[at]+refCosts.dir[k] < cost[n]) {
				cost[n] = cost[at] + refCosts.dir[k]
			}
		}
	}
}

// TestAFleeRunsDownACorridorAwayFromItsThreat: in a corridor a threat holds one end
// of, the far end of the reach scores best, a pick with no band takes it, and the
// cell ahead on the way is as far along as asked; a start in the wall beside the
// corridor searches from the cells a step away, each at its step's cost.
func TestAFleeRunsDownACorridorAwayFromItsThreat(t *testing.T) {
	w, h := 40, 3
	blocked := bitsOf(w, h, func(x, y int) bool { return y != 1 })
	g := new(SearchGrid)
	g.Fill(w, h, blocked)
	threat := NewFlowField(w, h)
	threat.Compute([]vmath.Point{{X: 0, Y: 1}}, blocked)
	terms := FleeTerms{Reach: 100, Weight: 2000, Unreached: 100}

	var fl Flee
	if !fl.Search(g, &refCosts, 10, 1, threat, nil, terms) {
		t.Fatal("the corridor settled nothing")
	}
	if score, at, _ := fl.Best(); at != (vmath.Point{X: 20, Y: 1}) || score != 2*200-100 {
		t.Fatalf("best %d at %v, want 300 at (20,1)", score, at)
	}
	if p, _ := fl.Pick(0, 12345); p != (vmath.Point{X: 20, Y: 1}) {
		t.Fatalf("a pick with no band took %v", p)
	}
	if p, _ := fl.Toward(vmath.Point{X: 20, Y: 1}, 40); p != (vmath.Point{X: 14, Y: 1}) {
		t.Fatalf("40 ahead toward (20,1) is %v, want (14,1)", p)
	}
	if p, _ := fl.Toward(vmath.Point{X: 12, Y: 1}, 40); p != (vmath.Point{X: 12, Y: 1}) {
		t.Fatalf("40 ahead toward (12,1), 20 away, is %v, want it", p)
	}
	if _, _, ok := fl.Score(vmath.Point{X: 21, Y: 1}); ok {
		t.Fatal("a cell past the reach settled")
	}
	if _, _, ok := fl.Score(vmath.Point{X: 12, Y: 1 + 1<<(bits.UintSize-3)}); ok {
		t.Fatal("a cell far below the grid is read as the one its index wraps to")
	}

	// Walled in on the row above the corridor
	fl.Search(g, &refCosts, 10, 0, threat, nil, terms)
	for _, c := range []struct {
		p   vmath.Point
		way int32
	}{{vmath.Point{X: 10, Y: 1}, refCosts.Y}, {vmath.Point{X: 9, Y: 1}, refCosts.Diag}, {vmath.Point{X: 11, Y: 1}, refCosts.Diag}} {
		if _, way, ok := fl.Score(c.p); !ok || way != c.way {
			t.Fatalf("from the wall, %v is %d away (settled %v), want %d", c.p, way, ok, c.way)
		}
	}
	if p, _ := fl.Pick(1000, 0); p == (vmath.Point{X: 10, Y: 1}) || p == (vmath.Point{X: 9, Y: 1}) || p == (vmath.Point{X: 11, Y: 1}) {
		t.Fatalf("a pick from the wall stayed on a start, %v, with moves to take", p)
	}

	// With no threat every cell counts as unreached, so the nearest scores best
	fl.Search(g, &refCosts, 10, 1, nil, nil, terms)
	if _, at, _ := fl.Best(); at != (vmath.Point{X: 10, Y: 1}) {
		t.Fatalf("with no threat the best is %v, want the start", at)
	}

	// A far search scores a cell by its way alone, whatever threatens it: the end of
	// the corridor nearer the threat, 100 off, scores as the end away from it
	fl.Search(g, &refCosts, 10, 1, threat, nil, FleeTerms{Reach: 100, Far: true})
	for _, x := range []int{0, 20} {
		if score, way, ok := fl.Score(vmath.Point{X: x, Y: 1}); !ok || score != 100 || way != 100 {
			t.Fatalf("a far search scores (%d,1) %d over a way of %d, want 100 and 100", x, score, way)
		}
	}
}
