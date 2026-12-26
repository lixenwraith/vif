package renderer

import (
	"cmp"
	"math"
	"math/bits"
	"slices"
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

// LightningRenderer draws transient energy bolts: quadrant characters at 2x2 sub-cell
// resolution in TrueColor, background-filled cells in 256 colors. The bolts that leave
// one end in one tick, or strike one, are a run: those whose ways lie close share a
// trunk, which forks where they part.
type LightningRenderer struct {
	gameCtx  *engine.GameContext
	drawCell boltCellRenderer // the color mode's, selected at construction
	aspect   vmath.Aspect

	// The frame's bolts, then a run's paths, end quadrants and cells, reused so a frame
	// allocates nothing
	bolts []liveBolt
	trunk []quadrant
	arc   []quadrant
	ends  []boltMark
	cells map[uint64]boltCell
	rng   vmath.FastRand
}

// liveBolt is a bolt as a frame draws it, out from the end its run shares
type liveBolt struct {
	entity    core.Entity
	root, tip boltEnd
	color     component.LightningColorType
	life      component.Countdown
	seed      uint64
	alone     core.Entity // itself when tracked: a bolt that dances shares no run
	angle     float64     // its way on the screen from the point it is being drawn from
}

// boltEnd is an end of a bolt, its cell's center in quadrants: where it stood at the
// spawn, which alone settles who shares a trunk, so no bolt is regrouped while its ends
// move, and where it is drawn
type boltEnd struct {
	entity     core.Entity
	spawn, now vmath.Vec3
}

// quadrant is a quarter of a cell, two a cell each way
type quadrant = vmath.Point

// boltTone is what lights a quadrant
type boltTone uint8

const (
	boltTwig   boltTone = iota // a dead fork of a trunk
	boltFork                   // a trunk's fork to its target
	boltAlone                  // a bolt with no trunk
	boltSheath                 // a trunk's edges
	boltCore                   // a trunk's middle
	boltToneCount
)

// boltCell is the quadrants each tone lights of a cell, bit0=UL, bit1=UR, bit2=LL, bit3=LR
type boltCell [boltToneCount]uint8

type boltMark struct {
	at   quadrant
	tone boltTone
}

// boltLook is what a run is drawn in this frame
type boltLook struct {
	visual.LightningStep
	color component.LightningColorType
}

// boltCellRenderer draws one cell of a run
type boltCellRenderer func(buf *render.RenderBuffer, x, y int, cell boltCell, look boltLook)

// NewLightningRenderer creates a new lightning renderer with mode-appropriate rendering path
func NewLightningRenderer(ctx *engine.GameContext) *LightningRenderer {
	r := &LightningRenderer{gameCtx: ctx, drawCell: boltCellTrueColor, cells: make(map[uint64]boltCell)}
	if ctx.World.Resources.Config.ColorMode == terminal.ColorMode256 {
		r.drawCell = boltCell256
	}
	return r
}

// Render draws all active lightning bolts, run by run
func (r *LightningRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	if r.gameCtx.World.Components.Lightning.CountEntities() == 0 {
		return
	}
	// MaskNone keeps OcclusionDim off the background under a TrueColor bolt
	buf.SetWriteMask(visual.MaskNone)
	r.aspect = ctx.CellAspect
	since, _ := sinceTick(ctx, r.gameCtx.World.Resources.Time)
	r.gather()
	for bolts := r.bolts; len(bolts) > 0; {
		run := bolts[:runLength(bolts)]
		bolts = bolts[len(run):]
		r.lay(run)
		look := boltLook{visual.LightningFade[fadeStep(run[0].life, since)], run[0].color}
		for key, cell := range r.cells {
			if x, y, visible := ctx.MapToScreen(int(int32(key>>32)), int(int32(key))); visible {
				r.drawCell(buf, x, y, cell, look)
			}
		}
	}
}

// fadeStep is the step of LightningFade a life is at, since past the tick that aged it
func fadeStep(life component.Countdown, since time.Duration) int {
	steps := time.Duration(len(visual.LightningFade))
	return int(max(min(steps*(life.Duration-life.Remaining+since)/max(life.Duration, 1), steps-1), 0))
}

// gather lists the live bolts run by run. One no other left its end with is turned about,
// to be drawn out from its target, so those that strike one end are a run as well.
func (r *LightningRenderer) gather() {
	world := r.gameCtx.World
	r.bolts = r.bolts[:0]
	world.Components.Lightning.Each(func(e core.Entity, l *component.LightningComponent) bool {
		timer, ok := world.Components.Timer.GetPtr(e)
		if !ok || !timer.Running(component.TimerLifetime) {
			return true
		}
		b := liveBolt{entity: e, color: l.ColorType, life: timer.Slots[component.TimerLifetime],
			root: r.end(l.OriginEntity, l.OriginX, l.OriginY), tip: r.end(l.TargetEntity, l.TargetX, l.TargetY),
			// Deterministic path per PathSeed and AnimFrame
			seed: vmath.MixChain(l.PathSeed, uint64(l.AnimFrame))}
		if l.Tracked {
			b.alone = e
		}
		r.bolts = append(r.bolts, b)
		return true
	})
	slices.SortFunc(r.bolts, byRun)
	for bolts := r.bolts; len(bolts) > 0; {
		n := runLength(bolts)
		if n == 1 {
			bolts[0].root, bolts[0].tip = bolts[0].tip, bolts[0].root
		}
		bolts = bolts[n:]
	}
	slices.SortFunc(r.bolts, byRun)
}

// end is a bolt's end spawned at a cell, drawn where its entity is
func (r *LightningRenderer) end(e core.Entity, x, y int) boltEnd {
	atX, atY := r.endpoint(e, x, y)
	return boltEnd{e, vmath.Vec3{X: float64(2*x + 1), Y: float64(2*y + 1)}, vmath.Vec3{X: float64(2*atX + 1), Y: float64(2*atY + 1)}}
}

// endpoint is where a bolt's end is drawn this frame: its entity's cell, the local
// cursor's being the D-18 prediction the cursor is drawn at, else the spawn's cell
func (r *LightningRenderer) endpoint(e core.Entity, x, y int) (int, int) {
	if e != 0 {
		if pos, ok := r.gameCtx.World.CursorCell(e); ok {
			return pos.X, pos.Y
		}
	}
	return x, y
}

// compareRuns orders bolts by what a run shares: its end, its color and its tick
func compareRuns(a, b *liveBolt) int {
	return cmp.Or(cmp.Compare(a.root.entity, b.root.entity),
		cmp.Compare(a.root.spawn.X, b.root.spawn.X), cmp.Compare(a.root.spawn.Y, b.root.spawn.Y),
		cmp.Compare(a.color, b.color), cmp.Compare(a.life.Duration, b.life.Duration),
		cmp.Compare(a.life.Remaining, b.life.Remaining), cmp.Compare(a.alone, b.alone))
}

// byRun and byAngle leave no tie, so nothing drawn hangs on the order of a store
func byRun(a, b liveBolt) int {
	return cmp.Or(compareRuns(&a, &b), cmp.Compare(a.entity, b.entity))
}

func byAngle(a, b liveBolt) int {
	return cmp.Or(cmp.Compare(a.angle, b.angle), cmp.Compare(a.entity, b.entity))
}

// runLength is how many bolts at the head of a sorted list are one run
func runLength(bolts []liveBolt) int {
	n := 1
	for n < len(bolts) && compareRuns(&bolts[0], &bolts[n]) == 0 {
		n++
	}
	return n
}

// lay gathers the quadrants a run lights, per cell. Each end cell keeps only its end
// quadrant, so what wanders back over a cell it leaves or strikes passes behind it
// rather than across it.
func (r *LightningRenderer) lay(run []liveBolt) {
	clear(r.cells)
	r.ends = r.ends[:0]
	r.grow(run[0].root, run, false)
	for _, end := range r.ends {
		key, bit := quadrantHit(end.at)
		var cell boltCell
		cell[end.tone] = bit
		r.cells[key] = cell
	}
}

// grow draws bolts on from a point, the end they share or a trunk's fork. Those that fan
// too wide part there, and a target too near for a trunk has its own bolt; the rest
// share a trunk to where they part, and grow on from its fork.
func (r *LightningRenderer) grow(from boltEnd, bolts []liveBolt, forked bool) {
	if len(bolts) == 1 {
		r.strike(from, &bolts[0], forked)
		return
	}
	span, part := r.fan(from.spawn, bolts)
	if span > visual.LightningFan {
		r.grow(from, bolts[:part], forked)
		r.grow(from, bolts[part:], forked)
		return
	}

	var way, moved vmath.Vec3
	near, nearest, seed := math.Inf(1), 0, uint64(0)
	for i := range bolts {
		tip := &bolts[i].tip
		to := r.onScreen(tip.spawn.Sub(from.spawn))
		if far := to.Magnitude(); far < near {
			near, nearest = far, i
		}
		way, moved = way.Add(to.Normalize()), moved.Add(tip.now.Sub(tip.spawn))
		seed ^= bolts[i].seed
	}
	r.rng.Reseed(seed)
	share := vmath.Lerp(visual.LightningForkFar, visual.LightningForkNear, span/visual.LightningFan) *
		(1 + visual.LightningForkStray*r.jitter())
	if near*share < visual.LightningTrunkMin {
		bolts[0], bolts[nearest] = bolts[nearest], bolts[0]
		r.grow(from, bolts[:1], forked)
		r.grow(from, bolts[1:], forked)
		return
	}

	// The fork is drawn moved with the ends it lies between, by its share of the way
	fork := boltEnd{spawn: from.spawn.Add(r.inQuadrants(way.Normalize().Scale(near * share)))}
	fork.now = fork.spawn.Add(from.now.Sub(from.spawn).Scale(1 - share)).Add(moved.Scale(share / float64(len(bolts))))
	_, part = r.fan(fork.spawn, bolts)
	r.stem(from, fork, len(bolts), max(part, len(bolts)-part), forked)
	r.grow(fork, bolts[:part], true)
	r.grow(fork, bolts[part:], true)
}

// fan sorts bolts round a point by their way from it, and is the angle they span and the
// first bolt past the gap they part at: the widest, unless one nearer the middle of them
// is about as wide
func (r *LightningRenderer) fan(from vmath.Vec3, bolts []liveBolt) (span float64, part int) {
	for i := range bolts {
		to := r.onScreen(bolts[i].tip.spawn.Sub(from))
		bolts[i].angle = math.Atan2(to.Y, to.X)
	}
	slices.SortFunc(bolts, byAngle)
	n := len(bolts)
	// The widest gap round the circle is what the fan leaves open, so it starts past it
	open, first := bolts[0].angle+vmath.TwoPi-bolts[n-1].angle, 0
	for i := 1; i < n; i++ {
		if gap := bolts[i].angle - bolts[i-1].angle; gap > open {
			open, first = gap, i
		}
	}
	slices.Reverse(bolts[:first])
	slices.Reverse(bolts[first:])
	slices.Reverse(bolts)

	span = vmath.TwoPi - open
	best, before := -1.0, 0.0
	for i := 1; i < n; i++ {
		gap := vmath.NormalizeAngle(bolts[i].angle - bolts[i-1].angle)
		if fit := gap * (span + min(before, span-before-gap)); fit > best {
			best, part = fit, i
		}
		before += gap
	}
	return span, part
}

// strike draws a bolt to its target, from the end its run shares or from a fork
func (r *LightningRenderer) strike(from boltEnd, b *liveBolt, forked bool) {
	jag, tone := &visual.LightningBoltJag, boltAlone
	if forked {
		jag, tone = &visual.LightningTrunkJag, boltFork
	}
	r.rng.Reseed(b.seed)
	r.arc = r.boltPath(r.arc[:0], from.now, b.tip.now, jag)
	last := len(r.arc) - 1
	if last < 1 {
		return
	}
	r.arc[last] = endQuadrant(b.tip.now, r.arc[last-1])
	r.ends = append(r.ends, boltMark{r.arc[last], tone})
	if !forked {
		r.arc[0] = endQuadrant(from.now, r.arc[1])
		r.ends = append(r.ends, boltMark{r.arc[0], tone})
	}
	r.trace(r.arc, tone)
}

// stem draws a trunk of n bolts to its fork and the dead twigs that leave it. It thins on
// the way to the width of the thicker part that goes on, most of its bolts.
func (r *LightningRenderer) stem(from, fork boltEnd, n, most int, forked bool) {
	r.trunk = r.boltPath(r.trunk[:0], from.now, fork.now, &visual.LightningTrunkJag)
	last := len(r.trunk) - 1
	if last < 1 {
		return
	}
	if !forked {
		r.trunk[0] = endQuadrant(from.now, r.trunk[1])
		r.ends = append(r.ends, boltMark{r.trunk[0], boltCore})
	}
	r.trace(r.trunk, boltCore)
	wide, thin := trunkWidth(n), trunkWidth(most)
	if most == 1 {
		thin = trunkWidth(2) * visual.LightningTaper
	}
	for i := range last {
		r.stroke(r.trunk[i], r.trunk[i+1], vmath.Lerp(wide, thin, float64(i)/float64(last)),
			vmath.Lerp(wide, thin, float64(i+1)/float64(last)), i == 0 && !forked)
	}

	line := r.onScreen(fork.now.Sub(from.now))
	for i := 1; i < last; i++ {
		if r.rng.Float64()*visual.LightningTwigGap*float64(last) > line.Magnitude() {
			continue
		}
		lean := math.Copysign(visual.LightningTwigLean*(1+r.rng.Float64()), r.jitter())
		var twig vmath.Vec3
		twig.X, twig.Y = vmath.RotateVector(line.X, line.Y, lean)
		twig = twig.Normalize().Scale(visual.LightningTwigMax / 2 * (1 + r.rng.Float64()))
		at := center(r.trunk[i])
		r.arc = r.boltPath(r.arc[:0], at, at.Add(r.inQuadrants(twig)), &visual.LightningTrunkJag)
		r.trace(r.arc, boltTwig)
	}
}

// trunkWidth is how wide a trunk of n bolts starts, in columns
func trunkWidth(n int) float64 {
	return min(visual.LightningTrunkWidth*math.Sqrt(float64(n)), visual.LightningTrunkMax)
}

// boltPath appends a jagged path from one point in quadrants to another, or nothing when
// one quadrant holds both
func (r *LightningRenderer) boltPath(points []quadrant, from, to vmath.Vec3, jag *visual.LightningJag) []quadrant {
	first, end := vmath.PointAt(from.X, from.Y), vmath.PointAt(to.X, to.Y)
	if first == end {
		return points
	}
	d := to.Sub(from)
	tall, stray := 1.0, min(r.onScreen(d).Magnitude()/jag.Span, jag.Reach)
	if jag.Round {
		tall = r.aspect.Circular(1) // a quadrant's height over its width
	}
	long := vmath.Magnitude(d.X, d.Y*tall)
	segments := min(max(int(long/jag.Step), jag.Least), 32)
	across := vmath.Vec3{X: -d.Y * tall * tall / long, Y: d.X / long}

	// Two octaves: one spine offset bends the whole path into a gentle arc, so
	// bolts do not bundle straight; per-segment detail adds the jag
	spine := r.jitter() * 4.0
	points = append(points, first)
	for i := 1; i < segments; i++ {
		t := float64(i) / float64(segments)
		kink := r.jitter()
		kink = math.Copysign(jag.Floor+(1-jag.Floor)*math.Abs(kink), kink)
		// Spine on a parabola, detail on a sine, both peaking mid-path; the detail's
		// floor keeps the points next to the ends dancing
		off := spine*4.0*t*(1.0-t) + kink*6.0*max(vmath.Sin(t*vmath.TwoPi/2.0), 0.15)
		p := from.Add(d.Scale(t)).Add(across.Scale(off * stray))
		points = append(points, vmath.PointAt(p.X, p.Y))
	}
	return append(points, end)
}

// jitter draws from [-1, 1)
func (r *LightningRenderer) jitter() float64 {
	return float64(int64(r.rng.Next()>>32))/(1<<31) - 1.0
}

// endQuadrant is the quadrant nearest p of the cell centered at c. A center is the corner
// its cell's four quadrants share, so a bolt aimed at one meets the cell on the side
// facing its next point, from any direction.
func endQuadrant(c vmath.Vec3, p quadrant) quadrant {
	x, y := int(c.X)-1, int(c.Y)-1
	return quadrant{X: min(max(p.X, x), x+1), Y: min(max(p.Y, y), y+1)}
}

// trace lights the quadrants a path crosses by Bresenham
func (r *LightningRenderer) trace(points []quadrant, tone boltTone) {
	for i := range len(points) - 1 {
		for line := vmath.NewLine(points[i].X, points[i].Y, points[i+1].X, points[i+1].Y); ; line = line.Next() {
			r.light(quadrant{X: line.X(), Y: line.Y()}, tone)
			if line.AtEnd() {
				break
			}
		}
	}
}

// stroke lights the quadrants within a trunk's width of a stretch of it, wide where it
// starts and thin where it ends. A necked one leaves an end, with nothing lit behind it.
func (r *LightningRenderer) stroke(from, to quadrant, wide, thin float64, necked bool) {
	d := r.onScreen(center(to).Sub(center(from)))
	long := max(d.Magnitude(), 0.5)
	reach := r.inQuadrants(vmath.Vec3{X: wide / 2, Y: wide / 2})
	reachX, reachY := int(math.Ceil(reach.X)), int(math.Ceil(reach.Y))
	for y := min(from.Y, to.Y) - reachY; y <= max(from.Y, to.Y)+reachY; y++ {
		for x := min(from.X, to.X) - reachX; x <= max(from.X, to.X)+reachX; x++ {
			at := quadrant{X: x, Y: y}
			p := r.onScreen(center(at).Sub(center(from)))
			along := p.Dot(d) / long
			if necked && along < 0 {
				continue
			}
			t := min(max(along/long, 0), 1)
			width := vmath.Lerp(wide, thin, t)
			if necked {
				width = min(width, visual.LightningNeck+2*along)
			}
			switch off := 2 * p.Sub(d.Scale(t)).Magnitude(); {
			case off <= width*visual.LightningCore:
				r.light(at, boltCore)
			case off <= width:
				r.light(at, boltSheath)
			}
		}
	}
}

// center is a quadrant's middle, in quadrants
func center(q quadrant) vmath.Vec3 {
	return vmath.Vec3{X: float64(q.X) + 0.5, Y: float64(q.Y) + 0.5}
}

// onScreen is a distance in quadrants as the screen shows it, in columns each way
func (r *LightningRenderer) onScreen(d vmath.Vec3) vmath.Vec3 {
	return vmath.Vec3{X: d.X / 2, Y: r.aspect.Circular(d.Y / 2)}
}

// inQuadrants is onScreen's inverse
func (r *LightningRenderer) inQuadrants(d vmath.Vec3) vmath.Vec3 {
	return vmath.Vec3{X: d.X * 2, Y: r.aspect.FromCircular(d.Y) * 2}
}

func (r *LightningRenderer) light(q quadrant, tone boltTone) {
	key, bit := quadrantHit(q)
	cell := r.cells[key]
	cell[tone] |= bit
	r.cells[key] = cell
}

// quadrantHit is a quadrant's cell, its coordinates the key's 32-bit halves, and its bit
// in the cell's bitmap. A shift, not a division, keeps a quadrant past the map's top or
// left edge in its own cell.
func quadrantHit(q quadrant) (uint64, uint8) {
	return uint64(uint32(q.X>>1))<<32 | uint64(uint32(q.Y>>1)), uint8(1 << ((q.Y&1)*2 + q.X&1))
}

// boltCellTrueColor draws a cell's quadrants in the brightest tone that lights any. A
// sheath goes into the background where the cell has another color to show: round a
// core, and under a glyph, which stays.
func boltCellTrueColor(buf *render.RenderBuffer, x, y int, cell boltCell, look boltLook) {
	own, hot := visual.LightningTrueColorLUT[look.color][0], visual.LightningTrueColorLUT[look.color][1]
	arc := cell[boltTwig] | cell[boltFork] | cell[boltAlone]
	if cell[boltAlone] != 0 && cell[boltCore] == 0 {
		// Screen blend foreground only - background untouched for theme preservation
		buf.Set(x, y, visual.QuadrantChars[arc|cell[boltSheath]], own, visual.RgbBlack, render.BlendScreenFg, parameter.LightningAlpha, terminal.AttrNone)
		return
	}

	// What fades lightens the background it goes out into
	under, strong := buf.BackgroundAt(x, y, visual.RgbBackground), color.Scale(own, parameter.LightningAlpha)
	sheath := color.Max(under, strong, look.Sheath)
	if lit := cell[boltCore]; lit != 0 {
		if cell[boltSheath]&^lit != 0 {
			buf.SetBgOnly(x, y, sheath)
			buf.ResetMask(x, y)
		} else {
			lit |= cell[boltFork] | cell[boltAlone]
		}
		buf.SetFgOnly(x, y, visual.QuadrantChars[lit], own.Lerp(hot, look.Core), terminal.AttrNone)
		return
	}
	lit, keep := arc|cell[boltSheath], look.Sheath
	switch {
	case cell[boltFork] != 0:
		keep = max(keep, look.Fork)
	case cell[boltSheath] == 0:
		keep = look.Twig
	case arc == 0:
		if glyph := buf.CellAt(x, y).Rune; glyph != 0 && glyph != ' ' {
			buf.SetBgOnly(x, y, color.Lerp(under, sheath, float64(bits.OnesCount8(lit))/4))
			return
		}
	}
	if keep > 0 {
		buf.SetFgOnly(x, y, visual.QuadrantChars[lit], color.Max(under, strong, keep), terminal.AttrNone)
	}
}

// boltCell256 fills a cell's background: console fonts lack the half blocks, and the text
// under the bolt stays readable. A cell is as wide as a sheath, so a trunk is its core
// alone, and a fork or a twig stays till it has nearly faded.
func boltCell256(buf *render.RenderBuffer, x, y int, cell boltCell, look boltLook) {
	switch {
	case cell[boltCore] != 0:
		buf.SetBg256(x, y, visual.Lightning256Core)
	case cell[boltAlone] != 0, cell[boltFork] != 0 && look.Fork >= visual.Effect256Threshold,
		cell[boltTwig] != 0 && look.Twig >= visual.Effect256Threshold:
		buf.SetBg256(x, y, visual.Lightning256ColorLUT[look.color])
	}
}
