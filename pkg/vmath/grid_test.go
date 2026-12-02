package vmath

import (
	"math"
	"testing"
)

const traceCap = 8192

func randFloat(rng *FastRand, cells int) float64 {
	return float64(rng.Intn(cells)) + rng.Float64()
}

func collectIter(x1, y1, x2, y2 float64) [][2]int {
	out := make([][2]int, 0, 64)
	tr := NewGridTraverser(x1, y1, x2, y2)
	for tr.Next() {
		x, y := tr.Pos()
		out = append(out, [2]int{x, y})
		if len(out) >= traceCap {
			break
		}
	}
	return out
}

// assertPath validates supercover invariants: correct endpoints, no gaps,
// no repeats, and bounded length
func assertPath(t *testing.T, path [][2]int, sx, sy, tx, ty int) {
	t.Helper()
	if len(path) == 0 {
		t.Fatal("empty path")
	}
	if len(path) >= traceCap {
		t.Fatalf("path did not terminate within %d cells", traceCap)
	}
	if path[0] != [2]int{sx, sy} {
		t.Fatalf("first cell %v, want (%d,%d)", path[0], sx, sy)
	}
	last := path[len(path)-1]
	if last != [2]int{tx, ty} {
		t.Fatalf("last cell %v, want (%d,%d)", last, tx, ty)
	}
	for i := 1; i < len(path); i++ {
		dx := path[i][0] - path[i-1][0]
		dy := path[i][1] - path[i-1][1]
		if dx < -1 || dx > 1 || dy < -1 || dy > 1 {
			t.Fatalf("gap between %v and %v", path[i-1], path[i])
		}
		if dx == 0 && dy == 0 {
			t.Fatalf("repeated cell at index %d: %v", i, path[i])
		}
	}
}

func TestTraverseSameCell(t *testing.T) {
	x, y := 3.25, 7.75
	if p := collectIter(x, y, x+0.1, y+0.1); len(p) != 1 || p[0] != [2]int{3, 7} {
		t.Fatalf("sub-cell iterator = %v, want a single cell", p)
	}
}

func TestTraverseAxisAligned(t *testing.T) {
	sx, sy := 2.5, 4.5
	p := collectIter(sx, sy, 7.5, sy)
	assertPath(t, p, 2, 4, 7, 4)
	if len(p) != 6 {
		t.Fatalf("horizontal run length %d, want 6", len(p))
	}
	for _, c := range p {
		if c[1] != 4 {
			t.Fatalf("horizontal run left its row: %v", c)
		}
	}
}

func TestTraverseNegativeCoordinates(t *testing.T) {
	p := collectIter(-3.5, -2.5, 2.5, 1.5)
	assertPath(t, p, -4, -3, 2, 1)
}

func TestGridTraverserInvariants(t *testing.T) {
	rng := NewFastRand(0x6218)
	for range 5000 {
		x1, y1 := randFloat(rng, 48), randFloat(rng, 48)
		x2, y2 := randFloat(rng, 48), randFloat(rng, 48)
		p := collectIter(x1, y1, x2, y2)
		start := PointAt(x1, y1)
		target := PointAt(x2, y2)
		assertPath(t, p, start.X, start.Y, target.X, target.Y)
	}
}

// TestGridTraverser3VisitsTheCellsASegmentPasses: a traversal through a volume
// starts and ends on the segment's cells, each step a cell on toward the end on
// an axis or more, every cell one the segment passes; in one plane it visits
// GridTraverser's cells, and through a corner the axes that meet there step as one.
func TestGridTraverser3VisitsTheCellsASegmentPasses(t *testing.T) {
	corner := NewGridTraverser3(Vec3{0.5, 0.5, 0.5}, Vec3{3.5, 3.5, 3.5})
	for i := range 4 {
		if !corner.Next() || corner.Pos() != (Point3{X: i, Y: i, Z: i}) {
			t.Fatalf("the diagonal's cell %d is %v", i, corner.Pos())
		}
	}
	if corner.Next() {
		t.Fatalf("the diagonal goes on to %v", corner.Pos())
	}
	rng := NewFastRand(0x6218)
	for i := range 5000 {
		a := Vec3{randFloat(rng, 48), randFloat(rng, 48), randFloat(rng, 12)}
		b := Vec3{randFloat(rng, 48), randFloat(rng, 48), randFloat(rng, 12)}
		if i%2 == 0 {
			b.Z = a.Z
		}
		start, target := PointAt3(a), PointAt3(b)
		var cells []Point3
		for tr := NewGridTraverser3(a, b); tr.Next() && len(cells) < traceCap; {
			cells = append(cells, tr.Pos())
		}
		if len(cells) == 0 || cells[0] != start || cells[len(cells)-1] != target {
			t.Fatalf("%v→%v visits %v", a, b, cells)
		}
		d := V3Sub(b, a)
		for j, c := range cells {
			if j > 0 {
				s := c.Sub(cells[j-1])
				if s == (Point3{}) || s.X*s.X > 1 || s.Y*s.Y > 1 || s.Z*s.Z > 1 ||
					float64(s.X)*d.X < 0 || float64(s.Y)*d.Y < 0 || float64(s.Z)*d.Z < 0 {
					t.Fatalf("%v→%v steps from %v to %v", a, b, cells[j-1], c)
				}
			}
			// The segment's stretch inside the cell's slab on each axis: one stretch holds all three
			lo, hi := 0.0, 1.0
			for _, ax := range [3][3]float64{{a.X, d.X, float64(c.X)}, {a.Y, d.Y, float64(c.Y)}, {a.Z, d.Z, float64(c.Z)}} {
				if ax[1] == 0 {
					continue
				}
				t0, t1 := (ax[2]-ax[0])/ax[1], (ax[2]+1-ax[0])/ax[1]
				lo, hi = max(lo, min(t0, t1)), min(hi, max(t0, t1))
			}
			if lo > hi+1e-9 {
				t.Fatalf("%v→%v visits %v, a cell it does not pass", a, b, c)
			}
		}
		if b.Z != a.Z {
			continue
		}
		flat := collectIter(a.X, a.Y, b.X, b.Y)
		for j, c := range cells {
			if len(flat) != len(cells) || flat[j] != [2]int{c.X, c.Y} || c.Z != start.Z {
				t.Fatalf("%v→%v in one plane visits %v, GridTraverser %v", a, b, cells, flat)
			}
		}
	}
}

func TestGridConversionsUseCellCentersAndFloor(t *testing.T) {
	for _, p := range []Point{{X: 0, Y: 0}, {X: 3, Y: -4}, {X: -9, Y: 9}} {
		x, y := CenteredFromGrid(p.X, p.Y)
		wantX, wantY := p.Center()
		if x != wantX || y != wantY {
			t.Errorf("CenteredFromGrid(%v) = (%v,%v), want (%v,%v)", p, x, y, wantX, wantY)
		}
		gx, gy := GridFromCentered(x, y)
		if gx != p.X || gy != p.Y {
			t.Errorf("GridFromCentered(%v.Center()) = (%d,%d)", p, gx, gy)
		}
	}

	if x, y := GridFromCentered(-0.25, -1.75); x != -1 || y != -2 {
		t.Errorf("GridFromCentered negative = (%d,%d), want (-1,-2)", x, y)
	}
}

func TestCalculateCentroid(t *testing.T) {
	if x, y := CalculateCentroid([]float64{0, 0, 4, 8}); x != 2 || y != 4 {
		t.Errorf("centroid = (%v,%v), want (2,4)", x, y)
	}
	if x, y := CalculateCentroid(nil); x != 0 || y != 0 {
		t.Error("nil centroid must be origin")
	}
	if x, y := CalculateCentroid([]float64{1, 2, 3}); x != 0 || y != 0 {
		t.Error("odd-length centroid must be origin")
	}
}

// TestARayIsAsWideOnScreenWhicheverWayItRuns: widened to a count of columns, a ray
// spans the odd count of cells across its line that stands nearest that on screen,
// three rows along the columns and five columns along the rows for five, at any
// angle within a cell of it; and a step along it covers the columns its run does
func TestARayIsAsWideOnScreenWhicheverWayItRuns(t *testing.T) {
	const aspect, width = RefAspect, 5.0
	for deg := 0; deg < 360; deg += 5 {
		angle := float64(deg) * math.Pi / 180
		r := Ray{DX: math.Cos(angle), DY: aspect.FromCircular(math.Sin(angle))}
		r.Widen(1, width, aspect)
		// A cell across the line is a row's height where the ray runs along the columns
		cell, lean, pace := 1.0, math.Abs(math.Sin(angle)), 1/math.Abs(math.Cos(angle))
		if r.xMajor() {
			cell, lean = aspect.Circular(1), math.Abs(math.Cos(angle))
		} else {
			pace = aspect.Circular(1) / math.Abs(math.Sin(angle))
		}
		across := float64(2*r.Far+1) * cell * lean
		if r.Near != 0 || math.Abs(across-width) > cell*lean+1e-9 || math.Abs(r.Pace(aspect)-pace) > 1e-9 {
			t.Fatalf("a ray at %d degrees stands %d and %d cells either side, %.2f columns across at %.3f a step; want 0, about %v and %.3f",
				deg, r.Near, r.Far, across, r.Pace(aspect), width, pace)
		}
		if want := map[int]int{0: 1, 90: 2, 180: 1, 270: 2}[deg]; deg%90 == 0 && r.Far != want {
			t.Fatalf("a ray at %d degrees reaches %d cells either side, want %d", deg, r.Far, want)
		}
	}
}

// TestRayCellsAreExactlyItsContents: the cells a ray enumerates are the cells it
// contains, solid at any angle, so what draws a ray and what it hits agree; and a
// ray aimed at a cell passes through it at its knee.
func TestRayCellsAreExactlyItsContents(t *testing.T) {
	dirs := [][2]int{{5, 2}, {-3, 7}, {1, -4}, {-6, -6}, {9, 0}, {0, -2}}
	for _, o := range Octants {
		dirs = append(dirs, o)
	}
	for _, d := range dirs {
		for near := range 2 {
			knee := max(IntAbs(d[0]), IntAbs(d[1]))
			r := Ray{X: 30, Y: 30, DX: float64(d[0]), DY: float64(d[1]), Length: 12, Knee: knee, Near: near, Far: near + 1}
			if x, y := r.Center(knee); x != 30+d[0] || y != 30+d[1] {
				t.Fatalf("ray %+v: step %d is (%d, %d), want the aimed cell (%d, %d)", r, knee, x, y, 30+d[0], 30+d[1])
			}
			cells, want := make(map[[2]int]bool), 0
			for i := 1; i <= r.Length; i++ {
				want += 2*r.Half(i) + 1
				for across := -r.Half(i); across <= r.Half(i); across++ {
					x, y := r.Cell(i, across)
					cells[[2]int{x, y}] = true
				}
			}
			for y := range 61 {
				for x := range 61 {
					if r.Contains(x, y) != cells[[2]int{x, y}] {
						t.Fatalf("ray %+v: cell (%d, %d) contained %v, enumerated %v", r, x, y, r.Contains(x, y), cells[[2]int{x, y}])
					}
				}
			}
			if len(cells) != want {
				t.Fatalf("ray %+v enumerates %d cells, want %d", r, len(cells), want)
			}
		}
	}
}

// TestAShadowCastLightsItsWedgeAndAWallShadesWhatIsBehindIt: in the open a cast
// lights each cell whose middle lies within its spread and none further out, and a
// wall across its way is lit while the cells straight behind it are not.
func TestAShadowCastLightsItsWedgeAndAWallShadesWhatIsBehindIt(t *testing.T) {
	cast := func(dx, dy int, spread float64, wall [2]int) map[[2]int]bool {
		lit := map[[2]int]bool{}
		ShadowCast(0, 0, dx, dy, spread, 8, func(x, y int) bool { return [2]int{x, y} == wall },
			func(x, y int) { lit[[2]int{x, y}] = true })
		return lit
	}
	for _, c := range []struct {
		dx, dy int
		spread float64
	}{{1, 0, 0.5}, {0, -1, 2}} {
		lit := cast(c.dx, c.dy, c.spread, [2]int{99, 99})
		for along := 1; along <= 8; along++ {
			for across := -20; across <= 20; across++ {
				x, y := along*c.dx+across*IntAbs(c.dy), along*c.dy+across*IntAbs(c.dx)
				if want := math.Abs(float64(across)) <= c.spread*float64(along); lit[[2]int{x, y}] != want {
					t.Fatalf("way (%d, %d): cell %d along, %d across lit %t, want %t", c.dx, c.dy, along, across, !want, want)
				}
			}
		}
	}
	lit := cast(1, 0, 0.5, [2]int{3, 0})
	if !lit[[2]int{3, 0}] || lit[[2]int{4, 0}] || lit[[2]int{7, 0}] {
		t.Fatalf("a wall at (3, 0) lit %t, the cells behind it at 4 and 7 %t and %t: want the wall alone",
			lit[[2]int{3, 0}], lit[[2]int{4, 0}], lit[[2]int{7, 0}])
	}
}
