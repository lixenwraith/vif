package navigation

import (
	"math/bits"
	"math/rand/v2"
	"testing"

	"github.com/lixenwraith/vif/pkg/vmath"
)

// FuzzFleeScoresEveryCellWithinReach: from any open cell, on any walls, a flee
// search settles exactly the cells a field seeded there puts within its reach, at
// that field's distance, scoring each by the threats' field against that way; the
// best is the first of the highest, every way runs back to the start one open step
// at a time, a cell ahead on a way lies on it, and a pick lands within the band,
// moving whenever any cell within it does. The scratch one search leaves does not
// reach the next.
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

		var fl Flee
		for range 3 {
			from := vmath.Point{X: rng.IntN(w), Y: rng.IntN(h)}
			if isBlocked(from.X, from.Y) {
				continue
			}
			if !fl.Search(g, &refCosts, from.X, from.Y, threat, terms) {
				t.Fatalf("an open start %v settled nothing", from)
			}
			ref := NewFlowField(w, h)
			ref.Compute([]vmath.Point{from}, blocked)
			var best int64
			var bestAt vmath.Point
			settled := 0
			for y := range h {
				for x := range w {
					p := vmath.Point{X: x, Y: y}
					d := ref.GetDistance(x, y)
					score, way, ok := fl.Score(p)
					if want := d >= 0 && d <= int(terms.Reach); ok != want {
						t.Fatalf("from %v: %v settled %v, field reads %d within reach %d", from, p, ok, d, terms.Reach)
					}
					if !ok {
						continue
					}
					if int(way) != d {
						t.Fatalf("from %v: %v way %d, field reads %d", from, p, way, d)
					}
					away := int64(terms.Unreached)
					if td := threat.GetDistance(x, y); td >= 0 {
						away = int64(td)
					}
					if want := away*int64(terms.Weight)/1000 - int64(way); score != want {
						t.Fatalf("from %v: %v scored %d, want %d", from, p, score, want)
					}
					if settled == 0 || score > best {
						best, bestAt = score, p
					}
					settled++
				}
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
	if !fl.Search(g, &refCosts, 10, 1, threat, terms) {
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

	// Walled in on the row above the corridor
	fl.Search(g, &refCosts, 10, 0, threat, terms)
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
	fl.Search(g, &refCosts, 10, 1, nil, terms)
	if _, at, _ := fl.Best(); at != (vmath.Point{X: 10, Y: 1}) {
		t.Fatalf("with no threat the best is %v, want the start", at)
	}
}
