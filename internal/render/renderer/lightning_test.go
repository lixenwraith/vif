package renderer

import (
	"maps"
	"math/bits"
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// spawnBolt puts a bolt on the world with left of a zap's life to run
func spawnBolt(w *engine.World, l component.LightningComponent, left time.Duration) {
	e := w.CreateEntity(core.DomainPlayer)
	w.Components.Lightning.SetComponent(e, l)
	var timer component.TimerComponent
	timer.Slots[component.TimerLifetime] = component.Countdown{Remaining: left, Duration: parameter.LightningZapDuration}
	w.Components.Timer.SetComponent(e, timer)
}

// layBolts is every cell a world's bolts light, their runs' together
func layBolts(gameCtx *engine.GameContext) map[uint64]boltCell {
	r := NewLightningRenderer(gameCtx)
	r.aspect = vmath.RefAspect
	r.gather()
	all := make(map[uint64]boltCell)
	for bolts := r.bolts; len(bolts) > 0; {
		n := runLength(bolts)
		r.lay(bolts[:n])
		bolts = bolts[n:]
		maps.Copy(all, r.cells)
	}
	return all
}

// countTone is how many cells a tone lights
func countTone(cells map[uint64]boltCell, tone boltTone) (n int) {
	for _, cell := range cells {
		if cell[tone] != 0 {
			n++
		}
	}
	return n
}

// TestBoltMeetsItsEndCellsOnTheSideItComesFrom: a bolt aims between cell centers, so
// it draws one quadrant of the cell it leaves and one of the cell it strikes, and along
// its axis that quadrant faces the other end, whichever way it is fired. Neither a
// trunk, wider than a cell, nor what leaves it crosses any end of its bolts.
func TestBoltMeetsItsEndCellsOnTheSideItComesFrom(t *testing.T) {
	t.Parallel()
	r := &LightningRenderer{aspect: vmath.RefAspect, cells: make(map[uint64]boltCell)}
	const ox, oy = 40, 40
	shows := func(x, y int) (lit uint8) {
		key, _ := quadrantHit(quadrant{X: 2 * x, Y: 2 * y})
		for _, bit := range r.cells[key] {
			lit |= bit
		}
		return lit
	}
	for _, d := range [][2]int{{0, -1}, {0, 1}, {-1, 0}, {1, 0}, {-1, -1}, {1, -1}, {-1, 1}, {1, 1}} {
		for _, reach := range []int{4, 9, 30} {
			tx, ty := ox+d[0]*reach, oy+d[1]*reach
			for seed := range uint64(64) {
				bolt := func(side int) liveBolt {
					return liveBolt{root: r.end(0, ox, oy), tip: r.end(0, tx+side*d[1], ty-side*d[0]), seed: seed + 1}
				}
				r.lay([]liveBolt{bolt(0)})
				for _, end := range []struct{ x, y, dx, dy int }{{ox, oy, d[0], d[1]}, {tx, ty, -d[0], -d[1]}} {
					got := shows(end.x, end.y)
					if bits.OnesCount8(got) != 1 {
						t.Fatalf("bolt (%d,%d)->(%d,%d) seed %d: cell (%d,%d) shows quadrants %04b, want one",
							ox, oy, tx, ty, seed, end.x, end.y, got)
					}
					q := bits.TrailingZeros8(got)
					qx, qy := q&1, q>>1
					// Facing +1 is the right column or bottom row; a diagonal's corner is the path's to pick
					axial := end.dx == 0 || end.dy == 0
					if axial && (end.dx != 0 && qx != (end.dx+1)/2 || end.dy != 0 && qy != (end.dy+1)/2) {
						t.Fatalf("bolt (%d,%d)->(%d,%d) seed %d: cell (%d,%d) shows quadrant %04b, not the side toward (%+d,%+d)",
							ox, oy, tx, ty, seed, end.x, end.y, got, end.dx, end.dy)
					}
				}
				run := []liveBolt{bolt(0), bolt(3), bolt(-3)}
				r.lay(run)
				for _, at := range []vmath.Vec3{run[0].root.now, run[0].tip.now, run[1].tip.now, run[2].tip.now} {
					if got := shows(int(at.X)/2, int(at.Y)/2); bits.OnesCount8(got) != 1 {
						t.Fatalf("three bolts to and round (%d,%d) seed %d: end cell (%d,%d) shows quadrants %04b, want one",
							tx, ty, seed, int(at.X)/2, int(at.Y)/2, got)
					}
				}
			}
		}
	}
}

// TestBoltsShareATrunkWhereTheirWaysLieClose: the bolts of one end, color and tick whose
// ways lie within LightningFan on the screen, none too near for one, leave as a trunk,
// or join as one into the target they all strike; a tracked bolt keeps to itself.
func TestBoltsShareATrunkWhereTheirWaysLieClose(t *testing.T) {
	t.Parallel()
	const zap = parameter.LightningZapDuration
	bolt := func(ox, oy, tx, ty int) component.LightningComponent {
		return component.LightningComponent{OriginX: ox, OriginY: oy, TargetX: tx, TargetY: ty, PathSeed: uint64(tx<<8 | ty + 1)}
	}
	red, tracked := bolt(10, 12, 60, 14), bolt(10, 12, 60, 14)
	red.ColorType, tracked.Tracked = component.LightningRed, true
	for _, tt := range []struct {
		name   string
		second component.LightningComponent
		left   time.Duration
		want   bool
	}{
		{"close", bolt(10, 12, 60, 14), zap, true},
		{"into one target", bolt(12, 14, 60, 10), zap, true},
		{"far apart on the screen, if not on the grid", bolt(10, 12, 40, 40), zap, false},
		{"too near", bolt(10, 12, 13, 12), zap, false},
		{"a tick older", bolt(10, 12, 60, 14), zap / 2, false},
		{"another color", red, zap, false},
		{"tracked", tracked, zap, false},
	} {
		gameCtx, _ := peerWorld(t, 1)
		spawnBolt(gameCtx.World, bolt(10, 12, 60, 10), zap)
		spawnBolt(gameCtx.World, tt.second, tt.left)
		if got := countTone(layBolts(gameCtx), boltCore) > 0; got != tt.want {
			t.Errorf("%s: a trunk shared = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestATrunkHoldsItsBoltsWhileTheirEndsMove: who shares a trunk is settled where the
// bolts spawned, whatever the order of their store, so no end that moves in a bolt's
// life regroups the volley it is drawn in
func TestATrunkHoldsItsBoltsWhileTheirEndsMove(t *testing.T) {
	t.Parallel()
	volley := func(order ...int) (*engine.GameContext, []core.Entity) {
		gameCtx, _ := peerWorld(t, 1)
		w := gameCtx.World
		targets := make([]core.Entity, 3)
		for i := range targets {
			targets[i] = w.CreateEntity(core.DomainShared)
			w.Positions.SetPosition(targets[i], component.PositionComponent{X: 60 + 2*i, Y: 8 + 3*i})
		}
		for _, i := range order {
			spawnBolt(w, component.LightningComponent{OriginX: 10, OriginY: 12, TargetX: 60 + 2*i, TargetY: 8 + 3*i,
				TargetEntity: targets[i], PathSeed: uint64(i + 1)}, parameter.LightningZapDuration)
		}
		return gameCtx, targets
	}
	gameCtx, targets := volley(0, 1, 2)
	still := layBolts(gameCtx)
	if other, _ := volley(2, 0, 1); !maps.Equal(still, layBolts(other)) {
		t.Fatal("the order bolts were stored in changed what they draw")
	}
	// Fanned past any trunk's angle now, had they spawned there
	gameCtx.World.Positions.SetPosition(targets[0], component.PositionComponent{X: 14, Y: 1})
	gameCtx.World.Positions.SetPosition(targets[2], component.PositionComponent{X: 14, Y: 22})
	if moved := layBolts(gameCtx); countTone(moved, boltCore) == 0 || countTone(moved, boltAlone) != 0 {
		t.Fatalf("a volley whose targets moved apart draws %d trunk cells and %d of bolts alone, want its trunk still",
			countTone(moved, boltCore), countTone(moved, boltAlone))
	}
}

// TestATrunkFadesIntoWhatItCrosses: a sheath, a fork and a twig never leave a cell darker
// than it was, at any step of their fade, over the bare background or a bright one
func TestATrunkFadesIntoWhatItCrosses(t *testing.T) {
	t.Parallel()
	for _, under := range []color.RGB{visual.RgbBackground, visual.RgbWhite} {
		for kind := range visual.LightningTrueColorLUT {
			for step, fade := range visual.LightningFade {
				for _, cell := range []boltCell{{boltTwig: 1}, {boltFork: 1}, {boltSheath: 1}, {boltSheath: 14, boltCore: 1}} {
					buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 1, 1)
					if under != visual.RgbBackground {
						buf.SetBgOnly(0, 0, under)
					}
					boltCellTrueColor(buf, 0, 0, cell, boltLook{fade, component.LightningColorType(kind)})
					got := buf.CellAt(0, 0)
					drawn := buf.BackgroundAt(0, 0, visual.RgbBackground)
					if cell[boltCore] == 0 && got.Rune != 0 {
						drawn = got.Fg
					}
					if drawn.R < under.R || drawn.G < under.G || drawn.B < under.B {
						t.Fatalf("color %d step %d cell %v over %v draws %v, darker", kind, step, cell, under, drawn)
					}
				}
			}
		}
	}
}

// TestALightningFrameDrawsWithoutAllocating: once a volley's size has been met, a frame of
// one takes nothing from the heap
func TestALightningFrameDrawsWithoutAllocating(t *testing.T) {
	gameCtx, _ := peerWorld(t, 1)
	for i := range 10 {
		spawnBolt(gameCtx.World, component.LightningComponent{OriginX: 40, OriginY: 12, TargetX: 4 + 8*i, TargetY: 2 + 18*(i%2),
			PathSeed: uint64(i + 1)}, parameter.LightningZapDuration)
	}
	rc, r := peerContext(gameCtx), NewLightningRenderer(gameCtx)
	buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
	r.Render(rc, buf)
	if n := testing.AllocsPerRun(50, func() {
		buf.Clear()
		r.Render(rc, buf)
	}); n != 0 {
		t.Fatalf("a frame of a volley allocated %v times, want none", n)
	}
}

// TestABoltEndsWhereTheLocalCursorIsDrawn: an end naming this instance's cursor is
// drawn at its D-18 prediction, which the cursor is drawn at, not at the stored cell
// a playout lead behind it on a guest.
func TestABoltEndsWhereTheLocalCursorIsDrawn(t *testing.T) {
	t.Parallel()
	gameCtx, cursors := peerWorld(t, 1)
	w := gameCtx.World
	w.PushCursorMove(cursors[0], 9, 3)
	r := &LightningRenderer{gameCtx: gameCtx}
	if x, y := r.endpoint(cursors[0], 0, 0); x != 9 || y != 3 {
		t.Fatalf("bolt end = (%d,%d), want the drawn cursor at (9,3)", x, y)
	}
}

// TestALifeFadesThroughTheStepsThereAre: a life is at one of the fade's steps however
// much of it is left, the first before it began and the last once it is over
func TestALifeFadesThroughTheStepsThereAre(t *testing.T) {
	last := len(visual.LightningFade) - 1
	for _, c := range []struct {
		remaining, since time.Duration
		want             int
	}{
		{time.Second, 0, 0}, {time.Hour, 0, 0}, {time.Second, -time.Hour, 0}, {0, 0, last}, {-time.Hour, time.Hour, last},
	} {
		if got := fadeStep(component.Countdown{Remaining: c.remaining, Duration: time.Second}, c.since); got != c.want {
			t.Errorf("%v left and %v on, a life of a second is at step %d, want %d", c.remaining, c.since, got, c.want)
		}
	}
}
