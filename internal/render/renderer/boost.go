package renderer

import (
	"math"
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

// boostTone is one flat tone a boost draws in: a color at an opacity over what lies
// under it, and the console entry that stands for it, 0 where a console draws none.
// A shape in few tones changes a cell only as a tone's edge crosses it.
type boostTone struct {
	c     color.RGB
	a     float32
	entry uint8
}

// halfSample is one of a cell's two samples, one over the other: a color at an opacity
type halfSample struct{ r, g, b, a float32 }

// halfCanvas is a boostField's samples as a frame's boosts have painted them, and
// the span each sample row was painted over, before the cells are written
type halfCanvas struct {
	field   *boostField
	samples []halfSample
	lo, hi  []int16
}

// reset lays the canvas over a field, clear of what the last frame painted
func (c *halfCanvas) reset(f *boostField) {
	if c.field != f || len(c.samples) != f.w*f.h {
		c.field, c.samples = f, resized(c.samples, f.w*f.h)
		c.lo, c.hi = resized(c.lo, f.h), resized(c.hi, f.h)
		clear(c.samples)
		for j := range c.lo {
			c.lo[j], c.hi[j] = int16(f.w), -1
		}
		return
	}
	for j := range c.lo {
		if lo, hi := int(c.lo[j]), int(c.hi[j]); lo <= hi {
			clear(c.samples[j*f.w+lo : j*f.w+hi+1])
			c.lo[j], c.hi[j] = int16(f.w), -1
		}
	}
}

// over lays a tone over what a sample holds
func (c *halfCanvas) over(idx int32, t *boostTone) {
	s := &c.samples[idx]
	if s.a == 0 || t.a >= 1 {
		s.r, s.g, s.b, s.a = float32(t.c.R), float32(t.c.G), float32(t.c.B), t.a
	} else {
		under := s.a * (1 - t.a)
		out := t.a + under
		s.r = (float32(t.c.R)*t.a + s.r*under) / out
		s.g = (float32(t.c.G)*t.a + s.g*under) / out
		s.b = (float32(t.c.B)*t.a + s.b*under) / out
		s.a = out
	}
	j, i := c.field.row[idx], c.field.col[idx]
	c.lo[j], c.hi[j] = min(c.lo[j], i), max(c.hi[j], i)
}

// halfAlike reports two samples' colors too near to tell apart as a half block
func halfAlike(a, b color.RGB) bool {
	near := func(x, y uint8) bool { return max(x, y)-min(x, y) <= visual.BoostHalfStep }
	return near(a.R, b.R) && near(a.G, b.G) && near(a.B, b.B)
}

func (s halfSample) rgb() color.RGB {
	return color.RGB{R: uint8(s.r + 0.5), G: uint8(s.g + 0.5), B: uint8(s.b + 0.5)}
}

// boostTurn is a full turn in the units a boostField holds its angles in
const boostTurn = 1 << 16

// turnUnits is an angle in radians as a share of a turn, wrapped
func turnUnits(angle float64) uint16 {
	return uint16(int64(math.Round(angle / vmath.TwoPi * boostTurn)))
}

// boostField is the half-cell samples about a cursor's cell out to the farthest a
// boost draws, none past the map from any cell of it, built once for a shield radius,
// a cell aspect and a map: each sample's offset from the cell's middle in columns, its
// distance and its angle. The shapes each kind reads hang off it, so a frame spends
// on arithmetic, not on geometry.
type boostField struct {
	radius       float64
	aspect       vmath.Aspect
	mapW, mapH   int // the map it was cut to
	spanX, spanY int
	w, h         int
	dx, dy, rad  []float32
	ang          []uint16
	row, col     []int16

	guard *guardShape
	gale  *galeShape
	blade *bladeShape
	quad  *quadShape
	chain *chainShape
}

func newBoostField(radius float64, aspect vmath.Aspect, mapW, mapH int) *boostField {
	blade := &component.BoostSpecs[component.BoostBlade]
	reach := max(radius+max(visual.BoostGuardMargin, visual.BoostQuadMargin, visual.BoostChainRingOut), (blade.Orbit+blade.Width)*radius) + 1
	f := &boostField{radius: radius, aspect: aspect, mapW: mapW, mapH: mapH}
	f.spanX, f.spanY = min(int(math.Ceil(reach)), mapW), min(int(math.Ceil(aspect.FromCircular(reach))), mapH)
	f.w, f.h = 2*f.spanX+1, 2*(2*f.spanY+1)
	n := f.w * f.h
	f.dx, f.dy, f.rad, f.ang = make([]float32, n), make([]float32, n), make([]float32, n), make([]uint16, n)
	f.row, f.col = make([]int16, n), make([]int16, n)
	for j := range f.h {
		dy := aspect.Circular(float64(-f.spanY) + (float64(j)+0.5)/2 - vmath.CellCenter)
		for i := range f.w {
			dx, at := float64(i-f.spanX), j*f.w+i
			f.dx[at], f.dy[at], f.rad[at] = float32(dx), float32(dy), float32(math.Hypot(dx, dy))
			f.ang[at], f.row[at], f.col[at] = turnUnits(math.Atan2(dy, dx)), int16(j), int16(i)
		}
	}
	return f
}

// boostFrame is one cursor's boosts at a frame's moment: its cell, its field, the
// game time into the run and how far that stands past the tick that last aged the
// boosts, none for a cursor another instance ages
type boostFrame struct {
	b       *component.BoostComponent
	field   *boostField
	x, y    int
	radius  float64
	elapsed time.Duration
	since   time.Duration
	blend   float64
}

// run is how long a kind has burned at the frame's moment
func (f *boostFrame) run(kind component.BoostKind) time.Duration { return f.b.Run(kind) + f.since }

// phase is how far in a kind's look has come and how much of its way out is left, each
// 0 to 1: at the pace visual.BoostLooks gives it whatever the burn, a burn shorter
// than the two sharing itself between them
func (f *boostFrame) phase(kind component.BoostKind) (in, left float64) {
	look, total := &visual.BoostLooks[kind], max(f.b.Total[kind], 1)
	share := min(float64(total)/float64(look.In+look.Out), 1)
	run := f.run(kind)
	return vmath.Clamp(float64(run)/(share*float64(look.In)), 0, 1), vmath.Clamp(float64(total-run)/(share*float64(look.Out)), 0, 1)
}

// boostFielded are the kinds painted into their cursor's field, each over the one
// before it. A gale's wind blows under them and a sweep draws its rays over them, both
// past the field; a surge is the shield's own turning glow, and a chain rings the
// shield here, its chains being entities.
var boostFielded = [component.BoostKindCount]bool{
	component.BoostGuard: true, component.BoostBlade: true, component.BoostQuad: true, component.BoostChain: true,
}

// BoostRenderer draws every rostered cursor's lit boosts from its BoostComponent,
// a peer's dimmed as its shield is, and the chains this instance holds
type BoostRenderer struct {
	gameCtx *engine.GameContext
	console bool
	rayCell rayCellRenderer
	fields  []*boostField
	canvas  halfCanvas

	// The frame's sink: a console's cells are written as they are painted
	buf        *render.RenderBuffer
	cellX      int // screen column of the field's first
	cellY      int
	minX, maxX int // the field's columns the map shows
	minY, maxY int

	ground color.RGB // what a cell nothing drew on shows as the frame ends

	quadTones [quadToneCount]boostTone
	quadStep  int

	// The lit guards' cracks, a frame's count to tell the guards gone, how many have
	// lit to seed each new pattern, and while a pattern is laid the cracks yet to run
	// and a crack's way
	guards     []guardCracks
	frame      uint32
	guardsLit  uint64
	crackQueue []crack
	crackWay   []crackPoint
}

// NewBoostRenderer creates the boost renderer
func NewBoostRenderer(gameCtx *engine.GameContext) *BoostRenderer {
	mode := gameCtx.World.Resources.Config.ColorMode
	r := &BoostRenderer{gameCtx: gameCtx, console: mode == terminal.ColorMode256, rayCell: sweepCell, quadStep: -1}
	if r.console {
		r.rayCell = rayCell256
	}
	return r
}

// Render draws the peers' boosts, then the cursor's this run looks from, then the chains
func (r *BoostRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	world := r.gameCtx.World
	roster := world.Resources.Player
	since, _ := sinceTick(ctx, world.Resources.Time)
	elapsed := world.Resources.Time.GameElapsed() + since

	// A strobe fills the cells nothing drew on, so air laid on the theme's color would
	// stand in its flash as a dark shape
	r.ground = visual.RgbBackground
	if strobe := world.Resources.View.Strobe; strobe.Active && !r.console {
		if at := computeEnvelopeIntensity(strobe); at > 0 {
			r.ground = color.Scale(strobe.Color, at)
		}
	}
	r.frame++
	local := roster.Viewed()
	for slot := range parameter.MaxPlayers {
		if e := roster.Slot(uint8(slot)); e != 0 && e != local {
			r.renderCursor(&ctx, buf, e, elapsed, since, false)
		}
	}
	if local != 0 {
		r.renderCursor(&ctx, buf, local, elapsed, since, true)
	}
	r.guards = slices.DeleteFunc(r.guards, func(c guardCracks) bool { return c.seen != r.frame })
	if world.Components.Chain.CountEntities() != 0 {
		r.renderChains(&ctx, buf)
	}
}

// fieldFor is the field of a shield radius at the frame's aspect and map, kept for
// the cursors that share it
func (r *BoostRenderer) fieldFor(radius float64, ctx *render.RenderContext) *boostField {
	for _, f := range r.fields {
		if f.radius == radius && f.aspect == ctx.CellAspect && f.mapW == ctx.MapWidth && f.mapH == ctx.MapHeight {
			return f
		}
	}
	if len(r.fields) >= visual.ShieldGeometryCacheMax {
		r.fields = r.fields[1:]
	}
	f := newBoostField(radius, ctx.CellAspect, ctx.MapWidth, ctx.MapHeight)
	r.fields = append(r.fields, f)
	return f
}

func (r *BoostRenderer) renderCursor(ctx *render.RenderContext, buf *render.RenderBuffer, e core.Entity, elapsed, since time.Duration, local bool) {
	world := r.gameCtx.World
	b, ok := world.Components.Boost.GetPtr(e)
	if !ok || b.Remaining == [component.BoostKindCount]time.Duration{} {
		return
	}
	// D-18 prediction supplies the local cell; every other cursor uses the store
	pos, ok := world.CursorCell(e)
	if !ok {
		return
	}
	f := boostFrame{b: b, x: pos.X, y: pos.Y, radius: parameter.PlayerShieldRadius, elapsed: elapsed, blend: visual.PeerFieldBlend}
	if local {
		f.blend = 1
	}
	if shield, ok := world.Components.Shield.GetPtr(e); ok && shield.Radius > 0 {
		f.radius = shield.Radius
	}
	if world.SimulatesLocally(e) {
		f.since = since
	}

	fielded := false
	for kind := range b.Remaining {
		fielded = fielded || b.Remaining[kind] > 0 && boostFielded[kind]
	}
	buf.SetWriteMask(visual.MaskField)
	if fielded || b.Lit(component.BoostGale) {
		f.field = r.fieldFor(f.radius, ctx)
	}
	if b.Lit(component.BoostGale) {
		r.drawGale(ctx, buf, f)
	}
	if fielded {
		r.open(ctx, buf, &f)
		// Called by name: through a table the frame would be the heap's every frame
		if b.Lit(component.BoostGuard) {
			r.paintGuard(&f, e)
		}
		if b.Lit(component.BoostBlade) {
			r.paintBlade(&f)
		}
		if b.Lit(component.BoostQuad) {
			r.paintQuad(&f)
		}
		if b.Lit(component.BoostChain) {
			r.paintChain(&f)
		}
		if !r.console {
			r.flush(buf, &f, local)
		}
	}
	if b.Lit(component.BoostSweep) {
		buf.SetWriteMask(visual.MaskTransient)
		r.drawSweep(ctx, buf, &f)
	}
}

// open lays a cursor's field on the frame: where its cells stand on screen and
// which of them the map shows
func (r *BoostRenderer) open(ctx *render.RenderContext, buf *render.RenderBuffer, f *boostFrame) {
	fld := f.field
	minX, minY, maxX, maxY := ctx.VisibleMapBounds()
	x0, y0 := f.x-fld.spanX, f.y-fld.spanY
	r.buf = buf
	r.cellX = x0 + ctx.GameXOffset + ctx.MapOffsetX - ctx.CameraX
	r.cellY = y0 + ctx.GameYOffset + ctx.MapOffsetY - ctx.CameraY
	r.minX, r.maxX = max(minX-x0, 0), min(maxX-x0, fld.w-1)
	r.minY, r.maxY = max(minY-y0, 0), min(maxY-y0, fld.h/2-1)
	if !r.console {
		r.canvas.reset(fld)
	}
}

// put paints one sample of the frame's field in a tone: into the canvas, or on a
// console as its whole cell
func (r *BoostRenderer) put(f *boostFrame, idx int32, t *boostTone) {
	if !r.console {
		r.canvas.over(idx, t)
		return
	}
	if t.entry == 0 {
		return
	}
	if i, j := int(f.field.col[idx]), int(f.field.row[idx])/2; i >= r.minX && i <= r.maxX && j >= r.minY && j <= r.maxY {
		r.buf.SetBg256(r.cellX+i, r.cellY+j, t.entry)
	}
}

// flush writes the cells the canvas lit, each sample over the background its cell
// shows at blend of its opacity. A cell whose samples are alike, or faint under a
// glyph, keeps its glyph and takes their mean; any other shows the pair as a half
// block. The cursor's own cell is left when skip says so.
func (r *BoostRenderer) flush(buf *render.RenderBuffer, f *boostFrame, skip bool) {
	c, fld, blend := &r.canvas, f.field, f.blend
	for cy := r.minY; cy <= r.maxY; cy++ {
		lo := max(int(min(c.lo[2*cy], c.lo[2*cy+1])), r.minX)
		hi := min(int(max(c.hi[2*cy], c.hi[2*cy+1])), r.maxX)
		for cx := lo; cx <= hi; cx++ {
			top, bottom := &c.samples[2*cy*fld.w+cx], &c.samples[(2*cy+1)*fld.w+cx]
			ta, ba := float64(top.a)*blend, float64(bottom.a)*blend
			if ta < 0.02 && ba < 0.02 || skip && cx == fld.spanX && cy == fld.spanY {
				continue
			}
			x, y := r.cellX+cx, r.cellY+cy
			// A letter that stays takes no field's mask, so a grayout keeps it gray; a
			// vision's cell takes one, so its image is drawn again over the air
			shows, mask := buf.CellAt(x, y).Rune, visual.MaskField
			if buf.MaskAt(x, y)&visual.GrayoutMask != 0 {
				mask = visual.MaskNone
			}
			buf.SetWriteMask(mask)
			tc, bc := top.rgb(), bottom.rgb()
			if *top == *bottom && ta < 1 {
				buf.SetBgOnly(x, y, buf.BackgroundAt(x, y, r.ground).Lerp(tc, ta))
				continue
			}
			if ta < 1 || ba < 1 {
				under := buf.BackgroundAt(x, y, r.ground)
				tc, bc = under.Lerp(tc, ta), under.Lerp(bc, ba)
			} else if tc == bc {
				buf.SetBgOnly(x, y, tc)
				continue
			}
			if !halfAlike(tc, bc) {
				if max(ta, ba) >= visual.BoostHalfMin || shows == 0 || shows == ' ' {
					buf.SetWriteMask(visual.MaskField)
					buf.SetWithBg(x, y, '▀', tc, bc)
					continue
				}
			}
			buf.SetBgOnly(x, y, tc.Lerp(bc, 0.5))
		}
	}
	buf.SetWriteMask(visual.MaskField)
}

// guardShape is the glass dome's samples: each one's tone as the light it stands in
// leaves it, the light that falls on it, where it lies along the glint's way and
// how much of the glint it takes
type guardShape struct {
	idx    []int32
	base   []uint8
	light  []float32
	streak []float32
	inner  []float32
}

// A guard's tones: guardBases of glass from its thin middle to its rim, each at
// guardLights of light, then the crack
const (
	guardBases  = 16
	guardLights = 6
	guardCrack  = guardBases * guardLights
)

// guardTones is the glass by base and light, built once
var guardTones = func() (tones [guardCrack + 1]boostTone) {
	for base := range guardBases {
		// The body thickens through the first ten, the rim brightens through the next
		// four, and the last two fall away past it
		a, rim := visual.BoostGuardBody+visual.BoostGuardThick*math.Pow(min(float64(base)/9, 1)*0.82, 3), 0.0
		switch {
		case base >= 14:
			a, rim = visual.BoostGuardRim*float64(16-base)/3, 1
		case base >= 10:
			rim = float64(base-9) / 4
			a = vmath.Lerp(a, visual.BoostGuardRim, rim)
		}
		c := visual.RgbBoostGlass.Lerp(visual.RgbBoostGlassRim, rim)
		for light := range guardLights {
			l := float64(light) / (guardLights - 1)
			t := &tones[light*guardBases+base]
			t.c, t.a = c.Lerp(color.White, l), float32(a+(1-a)*l*0.8)
			if base >= 10 && base < 14 {
				t.entry = visual.Boost256Glass
			}
		}
	}
	tones[guardCrack] = boostTone{c: visual.RgbBoostGlassCrack, a: 0.8}
	return tones
}()

func newGuardShape(f *boostField) *guardShape {
	g := &guardShape{}
	rg := f.radius + visual.BoostGuardMargin
	for at := range f.rad {
		d := float64(f.rad[at]) / rg
		if d > 1.05 {
			continue
		}
		base := int(d / 0.82 * 9)
		switch {
		case d > 0.98:
			base = 14 + min(int((d-0.98)/0.035), 1)
		case d > 0.82:
			base = 10 + min(int((d-0.82)/0.04), 3)
		}
		nx, ny := float64(f.dx[at])/rg, float64(f.dy[at])/rg
		hx, hy := nx+0.40, ny+0.46
		g.idx = append(g.idx, int32(at))
		g.base = append(g.base, uint8(base))
		g.light = append(g.light, float32(0.8*math.Exp(-(hx*hx+hy*hy)/0.06)))
		g.streak = append(g.streak, float32((nx+ny)/1.4))
		g.inner = append(g.inner, float32(max(1-d*d, 0)))
	}
	return g
}

// guardCracks is one cursor's lit guard's cracks over a field, drawn afresh from a
// new seed each time it lights and kept while it burns: for each of the field's
// samples how far the cracks must have run, 1 to 255 of their way, to reach it,
// 0 where none passes
type guardCracks struct {
	cursor core.Entity
	field  *boostField
	seed   uint64
	run    time.Duration
	seen   uint32
	reach  []uint8
}

// crackPoint is a point on a crack's way, in columns from the dome's middle with
// heights circular, and how far along the way it lies
type crackPoint struct{ x, y, s float64 }

// crack is one yet to run: from (x, y) on heading to the rim or for length columns,
// starting at share from of the guard's cracking, branching depth times more
type crack struct {
	x, y, heading, length, from float64
	depth                       int
}

// A crack's way is walked at most crackSteps steps, and stamped onto the samples
// every crackDot columns so no sample it crosses is skipped
const (
	crackSteps = 96
	crackDot   = 0.35
)

// cracksFor is the cracks of a cursor's lit guard over a field. One that lights, or
// lights again over itself, draws a new pattern; peers' guards step back a little
// as corrections land, which BoostGuardRelit leaves alone.
func (r *BoostRenderer) cracksFor(cursor core.Entity, f *boostField, run time.Duration) []uint8 {
	var c *guardCracks
	for i := range r.guards {
		if r.guards[i].cursor == cursor {
			c = &r.guards[i]
			break
		}
	}
	if c == nil {
		r.guards = append(r.guards, guardCracks{cursor: cursor})
		c = &r.guards[len(r.guards)-1]
	}
	if c.field == nil || run < c.run-visual.BoostGuardRelit {
		r.guardsLit++
		c.seed, c.field = vmath.MixChain(uint64(cursor), r.guardsLit), nil
	}
	if c.field != f {
		r.layCracks(c, f)
	}
	c.run, c.seen = run, r.frame
	return c.reach
}

// layCracks draws a guard's cracks over a field from its seed: crooked cracks out
// from its middle, evenly all round, each reaching the rim as the guard ends, and
// branches off them, and off those, that start as their crack passes and end with it
func (r *BoostRenderer) layCracks(c *guardCracks, f *boostField) {
	c.field = f
	c.reach = resized(c.reach, len(f.rad))
	clear(c.reach)
	var rng vmath.FastRand
	rng.Reseed(c.seed)
	rg := f.radius + visual.BoostGuardMargin
	rim := rg * visual.BoostGuardCrackRim
	n := visual.BoostGuardCracksMin + rng.Intn(visual.BoostGuardCracksMax-visual.BoostGuardCracksMin+1)
	turn, queue := rng.Float64()*vmath.TwoPi, r.crackQueue[:0]
	for k := range n {
		heading := turn + vmath.TwoPi*(float64(k)+(rng.Float64()-0.5)*visual.BoostGuardCrackSpread)/float64(n)
		queue = append(queue, crack{heading: heading, length: math.Inf(1), depth: visual.BoostGuardCrackDepth})
	}
	for i := 0; i < len(queue); i++ {
		k := queue[i]
		r.crackWay = crackWalk(r.crackWay[:0], &rng, k.x, k.y, k.heading, rim, k.length)
		stampCrack(c.reach, f, r.crackWay, k.from, rg)
		if k.depth == 0 {
			continue
		}
		total := r.crackWay[len(r.crackWay)-1].s
		for range rng.Intn(visual.BoostGuardCrackBranches + 1) {
			share := vmath.Lerp(visual.BoostGuardBranchFrom, visual.BoostGuardBranchTo, rng.Float64())
			x, y, along := wayAt(r.crackWay, share*total)
			off := vmath.Lerp(visual.BoostGuardBranchNarrow, visual.BoostGuardBranchWide, rng.Float64())
			if rng.Float64() < 0.5 {
				off = -off
			}
			length := (1 - share) * total * vmath.Lerp(visual.BoostGuardBranchShort, 1, rng.Float64())
			queue = append(queue, crack{x, y, along + off, length, k.from + (1-k.from)*share, k.depth - 1})
		}
	}
	r.crackQueue = queue
}

// crackWalk appends a crooked way from (x, y) along heading to the rim, or for
// length columns: steps of BoostGuardCrackStep, each turned off heading by a bend
// that keeps BoostGuardCrackCalm of the last and takes a new draw
func crackWalk(way []crackPoint, rng *vmath.FastRand, x, y, heading, rim, length float64) []crackPoint {
	way = append(way, crackPoint{x: x, y: y})
	s, bend := 0.0, 0.0
	for range crackSteps {
		if s >= length {
			break
		}
		bend = bend*visual.BoostGuardCrackCalm + (2*rng.Float64()-1)*visual.BoostGuardCrackTurn
		step := min(visual.BoostGuardCrackStep, length-s)
		dx, dy := step*vmath.Cos(heading+bend), step*vmath.Sin(heading+bend)
		if (x+dx)*(x+dx)+(y+dy)*(y+dy) >= rim*rim {
			t := rimCrossing(x, y, dx, dy, rim)
			return append(way, crackPoint{x + dx*t, y + dy*t, s + step*t})
		}
		x, y, s = x+dx, y+dy, s+step
		way = append(way, crackPoint{x, y, s})
	}
	return way
}

// rimCrossing is the share of a step from (x, y) by (dx, dy) at which it reaches
// the rim, for a step that ends on or past it
func rimCrossing(x, y, dx, dy, rim float64) float64 {
	a, b, c := dx*dx+dy*dy, 2*(x*dx+y*dy), x*x+y*y-rim*rim
	return min(max((-b+math.Sqrt(max(b*b-4*a*c, 0)))/(2*a), 0), 1)
}

// wayAt is the point a way reaches s columns along it and the heading it runs there
func wayAt(way []crackPoint, s float64) (x, y, heading float64) {
	for i := 1; i < len(way); i++ {
		if a, b := way[i-1], way[i]; s <= b.s || i == len(way)-1 {
			t := 0.0
			if b.s > a.s {
				t = min(max((s-a.s)/(b.s-a.s), 0), 1)
			}
			return a.x + (b.x-a.x)*t, a.y + (b.y-a.y)*t, math.Atan2(b.y-a.y, b.x-a.x)
		}
	}
	return way[0].x, way[0].y, 0
}

// stampCrack marks the samples inside the dome that a way crosses with how far the
// cracks must have run to reach them, from at its start to 1 at its end, keeping
// the soonest where ways cross
func stampCrack(reach []uint8, f *boostField, way []crackPoint, from, rg float64) {
	total := way[len(way)-1].s
	if total <= 0 {
		return
	}
	for i := 1; i < len(way); i++ {
		a, b := way[i-1], way[i]
		dots := max(int(math.Ceil((b.s-a.s)/crackDot)), 1)
		for j := range dots + 1 {
			t := float64(j) / float64(dots)
			col := int(math.Floor(a.x+(b.x-a.x)*t+0.5)) + f.spanX
			row := int(math.Floor(2 * (f.aspect.FromCircular(a.y+(b.y-a.y)*t) + float64(f.spanY) + vmath.CellCenter)))
			if col < 0 || col >= f.w || row < 0 || row >= f.h {
				continue
			}
			at := row*f.w + col
			if float64(f.rad[at]) >= rg {
				continue
			}
			if c, ran := reach[at], uint8(max(math.Ceil((from+(1-from)*(a.s+(b.s-a.s)*t)/total)*255), 1)); c == 0 || ran < c {
				reach[at] = ran
			}
		}
	}
}

// paintGuard paints the glass dome: thin at its middle and thick toward a bright
// rim, a highlight up and to the left, a glint crossing it, and over its way out the
// cracks running from where it will give, reaching the rim as it does
func (r *BoostRenderer) paintGuard(f *boostFrame, cursor core.Entity) {
	if f.field.guard == nil {
		f.field.guard = newGuardShape(f.field)
	}
	g := f.field.guard
	_, left := f.phase(component.BoostGuard)
	cracks, cracked := r.cracksFor(cursor, f.field, f.run(component.BoostGuard)), uint8(math.Round(255*(1-left)))
	glint := float32(math.Mod(f.elapsed.Seconds()/visual.BoostGuardGlintPeriod.Seconds(), 1)*3.4 - 1.7)
	for k, at := range g.idx {
		if c := cracks[at]; c != 0 && c <= cracked {
			r.put(f, at, &guardTones[guardCrack])
			continue
		}
		light := g.light[k]
		if s := g.streak[k] - glint; s > -0.25 && s < 0.25 {
			light += 0.4 * g.inner[k] * float32(math.Exp(float64(-s*s)/0.012))
		}
		r.put(f, at, &guardTones[min(int(light*guardLights), guardLights-1)*guardBases+int(g.base[k])])
	}
}

// bladeShape is the samples the turning blades can cover: how far each lies behind a
// blade's leading edge as the run begins, how far behind it a blade reaches there and
// where its shade begins, all in 1/65536 of the way from one blade to the next, and the
// first of the sample's tones; and how deep a leading edge is
type bladeShape struct {
	idx                []int32
	lies, width, shade []uint16
	tone               []uint8
	edge               uint16
}

// newBladeShape reads the blades off their spec about a field's shield
func newBladeShape(f *boostField, spec *component.BoostSpec) *bladeShape {
	bodies := float64(spec.Bodies)
	o := &bladeShape{edge: shareUnits(visual.BoostBladeEdge * bodies / vmath.TwoPi)}
	inner, whole := visual.BoostBladeClear*f.radius, visual.BoostBladeWhole*f.radius
	for at := range f.rad {
		rad := float64(f.rad[at])
		if rad < inner || rad > (spec.Orbit+spec.Width)*f.radius {
			continue
		}
		off := rad - spec.Orbit*f.radius
		half := max(spec.Half(off, f.radius), 0)
		// Blades that meet fill the circle between them
		width := min(half*bodies/math.Pi*boostTurn, boostTurn-1)
		lies := (min(half, math.Pi/bodies)-spec.Lag(off, f.radius))/vmath.TwoPi - float64(f.ang[at])/boostTurn
		fade := (rad - inner) / (whole - inner) * visual.BoostBladeFades
		o.idx, o.lies = append(o.idx, int32(at)), append(o.lies, shareUnits(lies*bodies))
		o.width, o.shade = append(o.width, uint16(width)), append(o.shade, uint16(width*(1-visual.BoostBladeShade)))
		o.tone = append(o.tone, uint8(min(int(fade), visual.BoostBladeFades)*bladeParts))
	}
	return o
}

// shareUnits is how far past its last whole share a count of a turn's shares stands, in
// 1/65536 of one
func shareUnits(shares float64) uint16 { return uint16((shares - math.Floor(shares)) * boostTurn) }

// A blade's tones: its leading edge, its body and its trailing shade, by how far they
// have faded toward the cursor, the last whole, and by how far in or out the star is.
// A console draws the edge alone.
const (
	bladeEdge = iota
	bladeBody
	bladeShade
	bladeParts

	bladeStar = (visual.BoostBladeFades + 1) * bladeParts // the tones of a star in one step in or out
)

var bladeTones = func() (tones [visual.BoostBladeSteps * bladeStar]boostTone) {
	parts := [bladeParts]boostTone{
		bladeEdge:  {c: visual.RgbBoostBladeEdge, a: visual.BoostBladeEdgeAlpha, entry: visual.Boost256Blade},
		bladeBody:  {c: visual.RgbBoostBladeSteel, a: visual.BoostBladeBodyAlpha},
		bladeShade: {c: visual.RgbBoostBladeSteel, a: visual.BoostBladeShadeAlpha},
	}
	for i := range tones {
		step, fade := i/bladeStar+1, i%bladeStar/bladeParts+1
		tones[i] = parts[i%bladeParts]
		tones[i].a *= float32(step*fade) / (visual.BoostBladeSteps * (visual.BoostBladeFades + 1))
	}
	return tones
}()

// paintBlade paints the star of four bent blades turning about the cursor in air dense
// enough to see and too thin to hide what is behind it: brightest along the edge that
// leads, thinning toward the one that trails, and fading toward the cursor
func (r *BoostRenderer) paintBlade(f *boostFrame) {
	spec := &component.BoostSpecs[component.BoostBlade]
	in, left := f.phase(component.BoostBlade)
	step := int(math.Ceil(min(in, left)*visual.BoostBladeSteps)) - 1
	if step < 0 {
		return
	}
	if f.field.blade == nil {
		f.field.blade = newBladeShape(f.field, spec)
	}
	tones, o := bladeTones[step*bladeStar:][:bladeStar], f.field.blade
	turned := shareUnits(spec.Turn(f.elapsed) / vmath.TwoPi * float64(spec.Bodies))
	for k, at := range o.idx {
		behind := o.lies[k] + turned
		part := bladeBody
		switch {
		case behind > o.width[k]:
			continue
		case behind <= o.edge:
			part = bladeEdge
		case behind > o.shade[k]:
			part = bladeShade
		}
		r.put(f, at, &tones[int(o.tone[k])+part])
	}
}

// quadShape is the samples of a quad's bands and of the ring round their crossing:
// each one's tone by how the light falls on it and how near a band's middle it
// lies, which of the three it belongs to and, on a band, where along it
type quadShape struct {
	idx  []int32
	tone []uint8
	part []uint8
	phi  []float32
	ring float32
}

// A quad's tones: quadShades of light by quadMids from a band's dark edge to its
// middle, the glint, then the piece's by the same mids
const (
	quadShades    = 8
	quadMids      = 4
	quadGlint     = quadShades * quadMids
	quadPieceTone = quadGlint + 1
	quadToneCount = quadPieceTone + quadMids

	quadRing = 2 // a sample's part: 0 and 1 are the bands
)

// quadMidShare is how much of its middle's color each mid takes, edge to middle
var quadMidShare = [quadMids]float64{0, 0.4, 0.8, 1}

// quadLight is where the bands' light falls from, and the half-way to the eye
// their gloss is read by
var quadLight, quadGloss = [3]float64{-0.38, -0.56, 0.74}, [3]float64{-0.204, -0.300, 0.932}

func dot3(a [3]float64, x, y, z float64) float64 { return a[0]*x + a[1]*y + a[2]*z }

func newQuadShape(f *boostField) *quadShape {
	q := &quadShape{}
	rs := f.radius + visual.BoostQuadMargin
	in, out := visual.BoostQuadRingIn, visual.BoostQuadRingOut
	q.ring = float32(math.Asin(out))
	s := math.Sqrt2 / 2
	for at := range f.rad {
		nx, ny := float64(f.dx[at])/rs, float64(f.dy[at])/rs
		rho := math.Hypot(nx, ny)
		if rho > 1 {
			continue
		}
		// The sphere's face toward the eye, or the ring's own, which rounds outward
		part, across, phi := -1, 0.0, 0.0
		lx, ly, lz := nx, ny, math.Sqrt(1-rho*rho)
		if rho >= in && rho <= out {
			part, across = quadRing, (2*rho-in-out)/(out-in)
			lean := 0.8 * across / max(rho, 1e-6)
			lx, ly, lz = nx*lean, ny*lean, math.Sqrt(1-0.64*across*across)
		} else if rho > out {
			for band, side := range [2]float64{1, -1} {
				if v := (nx*s*side - ny*s) / visual.BoostQuadWidth; math.Abs(v) <= 1 {
					part, across, phi = band, v, math.Asin(vmath.Clamp(nx*s*side+ny*s, -1, 1))
				}
			}
		}
		if part < 0 {
			continue
		}
		mid := 1 - smooth(0.5, 0.95, math.Abs(across))
		tone := min(int((0.30+0.74*max(dot3(quadLight, lx, ly, lz), 0))*quadShades), quadShades-1)*quadMids + min(int(mid*quadMids), quadMids-1)
		if math.Pow(max(dot3(quadGloss, lx, ly, lz), 0), 40)*(0.35+0.65*mid) > 0.5 {
			tone = quadGlint
		}
		q.idx = append(q.idx, int32(at))
		q.tone = append(q.tone, uint8(tone))
		q.part = append(q.part, uint8(part))
		q.phi = append(q.phi, float32(phi))
	}
	return q
}

// smooth is 0 at from and 1 at to, eased, whichever way they lie
func smooth(from, to, v float64) float64 {
	t := vmath.Clamp((v-from)/(to-from), 0, 1)
	return t * t * (3 - 2*t)
}

// quadMiddle is the color along a band's middle a share of the way it wears
func quadMiddle(progress float64) color.RGB {
	if progress < 0.5 {
		return visual.RgbBoostQuadFresh.Lerp(visual.RgbBoostQuadWarm, progress*2)
	}
	return visual.RgbBoostQuadWarm.Lerp(visual.RgbBoostQuadSpent, progress*2-1)
}

// quadPiece is the angle the cyan pieces stand at along their bands run into a burn
// of total, 0 at the crossing and past a quarter turn behind the sphere: they turn at
// one pace until visual.BoostQuadRush is left, then faster as it runs out
func quadPiece(run, total time.Duration) float64 {
	rush := min(visual.BoostQuadRush, total).Seconds()
	rushed := max(1-(total-run).Seconds()/rush, 0)
	turns := visual.BoostQuadTurnsFrom*run.Seconds() + (visual.BoostQuadTurnsTo-visual.BoostQuadTurnsFrom)*rushed*rushed*rushed/3*rush
	return vmath.NormalizeAngle(vmath.TwoPi*turns+math.Pi) - math.Pi
}

// quadPalette rebuilds the bands' tones for a step of their wear
func (r *BoostRenderer) quadPalette(step int) {
	progress := float64(step) / (visual.BoostQuadSteps - 1)
	middle := quadMiddle(progress)
	entry := [...]uint8{visual.Boost256Quad, visual.Boost256QuadWarm, visual.Boost256QuadSpent}[min(int(progress*3), 2)]
	for mid, share := range quadMidShare {
		metal, piece := visual.RgbBoostQuadEdge.Lerp(middle, share), visual.RgbBoostQuadEdge.Lerp(visual.RgbBoostQuadPiece, share)
		for shade := range quadShades {
			t := &r.quadTones[shade*quadMids+mid]
			*t = boostTone{c: color.Scale(metal, float64(shade+1)/quadShades), a: 1}
			if mid >= quadMids/2 {
				t.entry = entry
			}
		}
		r.quadTones[quadPieceTone+mid] = boostTone{c: piece, a: 1}
		if mid >= quadMids/2 {
			r.quadTones[quadPieceTone+mid].entry = visual.Boost256QuadPiece
		}
	}
	r.quadTones[quadGlint] = boostTone{c: visual.RgbBoostQuadGlint, a: 1, entry: entry}
	r.quadStep = step
}

// paintQuad paints the two bands across the sphere's face and the ring round their
// crossing as shaded metal, dark at its edges, its middle the burn's color. A cyan
// piece runs each band; the two reach the ring as one, light it, and run on.
func (r *BoostRenderer) paintQuad(f *boostFrame) {
	if f.field.quad == nil {
		f.field.quad = newQuadShape(f.field)
	}
	q := f.field.quad
	in, left := f.phase(component.BoostQuad)
	if step := int((in + 1 - left) / 2 * (visual.BoostQuadSteps - 1)); step != r.quadStep {
		r.quadPalette(step)
	}
	piece, half := float32(quadPiece(f.run(component.BoostQuad), f.b.Total[component.BoostQuad])), float32(visual.BoostQuadPiece/2)
	merged := piece > -q.ring-half && piece < q.ring+half
	for k, at := range q.idx {
		tone := int(q.tone[k])
		lit := merged
		if q.part[k] != quadRing {
			away := q.phi[k] - piece
			lit = away > -half && away < half
		}
		if lit && tone != quadGlint {
			tone = quadPieceTone + tone%quadMids
		}
		r.put(f, at, &r.quadTones[tone])
	}
}

// chainShape is a chain's ring about a field's shield: each sample's index in the
// field and whether it lies in the ring's outer halves, where its links fade
type chainShape struct {
	idx  []int32
	edge []bool
}

func newChainShape(f *boostField) *chainShape {
	c := &chainShape{}
	mid := f.radius + (visual.BoostChainRingIn+visual.BoostChainRingOut)/2
	half := (visual.BoostChainRingOut - visual.BoostChainRingIn) / 2
	for at, rad := range f.rad {
		if d := math.Abs(float64(rad) - mid); d <= half {
			c.idx = append(c.idx, int32(at))
			c.edge = append(c.edge, d > half/2)
		}
	}
	return c
}

// A chain's ring: its links' middle and their faded edges, which a console leaves
var chainTones = [2]boostTone{
	{c: visual.RgbBoostChainRing, a: 1, entry: visual.Boost256ChainRing},
	{c: visual.RgbBoostChainRing, a: 0.45},
}

// paintChain rings the shield with a link for each throw a lit chain has left,
// turning once each visual.BoostChainRingTurn: a sign it burns between its throws
func (r *BoostRenderer) paintChain(f *boostFrame) {
	fld := f.field
	if fld.chain == nil {
		fld.chain = newChainShape(fld)
	}
	// It throws each BoostChainEvery it has burned, but as it ends
	last := (f.b.Total[component.BoostChain] - 1) / parameter.BoostChainEvery
	left := min(int(last-f.run(component.BoostChain)/parameter.BoostChainEvery), parameter.BoostChainThrows)
	if left <= 0 {
		return
	}
	slot := uint32(boostTurn / parameter.BoostChainThrows)
	link := uint32(float64(slot) * visual.BoostChainLink)
	turn := turnUnits(vmath.TwoPi * float64(f.elapsed%visual.BoostChainRingTurn) / float64(visual.BoostChainRingTurn))
	for k, at := range fld.chain.idx {
		if rel := uint32(fld.ang[at] - turn); int(rel/slot) < left && rel%slot <= link {
			tone := &chainTones[0]
			if fld.chain.edge[k] {
				tone = &chainTones[1]
			}
			r.put(f, at, tone)
		}
	}
}

// galeShape is the cells a gale's wind covers about a field's shield on a map that
// gives it a reach: where each stands from the cursor's, how far out in columns, and
// where between two arms it lies as the run begins, in 1/65536 of the way
type galeShape struct {
	reach  float64
	dx, dy []int16
	out    []int16
	lies   []uint16
}

func newGaleShape(f *boostField, spec *component.BoostSpec, reach float64) *galeShape {
	g := &galeShape{reach: reach}
	spanX, spanY := int(reach), int(f.aspect.FromCircular(reach))
	for y := -spanY; y <= spanY; y++ {
		for x := -spanX; x <= spanX; x++ {
			dy := f.aspect.Circular(float64(y))
			out := math.Hypot(float64(x), dy)
			if out < f.radius+visual.BoostGaleEye || out > reach {
				continue
			}
			g.dx, g.dy, g.out = append(g.dx, int16(x)), append(g.dy, int16(y)), append(g.out, int16(out))
			g.lies = append(g.lies, shareUnits(spec.Passed(0, math.Atan2(dy, float64(x)), out, f.radius)))
		}
	}
	return g
}

// drawGale draws the wind round the cursor between the calm over its shield and its
// reach: a hint of cloud along each arm, then the streaks. It opens outward as it
// lights and thins out as it ends. A console draws the brighter streaks alone.
func (r *BoostRenderer) drawGale(ctx *render.RenderContext, buf *render.RenderBuffer, f boostFrame) {
	f.elapsed -= f.elapsed % visual.BoostGaleStep
	spec := &component.BoostSpecs[component.BoostGale]
	g, reach := f.field.gale, component.WindReach(ctx.MapWidth, ctx.MapHeight)
	if g == nil || g.reach != reach {
		g = newGaleShape(f.field, spec, reach)
		f.field.gale = g
	}
	in, left := f.phase(component.BoostGale)
	front := vmath.Lerp(f.radius+visual.BoostGaleEye, reach, in)
	if !r.console {
		cloud := visual.BoostGaleCloud * f.blend * math.Ceil(left*visual.BoostGaleTones) / visual.BoostGaleTones
		bare := r.ground.Lerp(visual.RgbBoostGaleShade, cloud)
		turned, band := shareUnits(spec.Passed(f.elapsed, 0, 0, f.radius)), shareUnits(visual.BoostGaleBand)
		// So faint a light keeps off letters and takes no field's mask: a grayout keeps them
		// gray, and a pause, which dims what a field lit, leaves no dark arms
		buf.SetWriteMask(visual.MaskNone)
		for k, lies := range g.lies {
			if lies+turned > band || float64(g.out[k]) > front {
				continue
			}
			sx, sy, ok := ctx.MapToScreen(f.x+int(g.dx[k]), f.y+int(g.dy[k]))
			if under := buf.CellAt(sx, sy).Rune; !ok || under != 0 && under != ' ' {
				continue
			}
			tint := bare
			if under := buf.BackgroundAt(sx, sy, r.ground); under != r.ground {
				tint = under.Lerp(visual.RgbBoostGaleShade, cloud)
			}
			buf.SetBgOnly(sx, sy, tint)
		}
		buf.SetWriteMask(visual.MaskField)
	}
	for i := range int(reach * visual.BoostGaleStreaks) {
		r.drawStreak(ctx, buf, &f, spec, uint64(i), front, left)
	}
}

// drawStreak draws one streak of a gale's wind where its life has carried it by the
// frame's moment, all of it drawn from its number and that life's. It winds in along
// a log spiral at a speed that falls as its distance grows, so the square of its
// distance falls evenly, and is brightest just behind an arm's edge.
func (r *BoostRenderer) drawStreak(ctx *render.RenderContext, buf *render.RenderBuffer, f *boostFrame, spec *component.BoostSpec, streak uint64, front, left float64) {
	own := vmath.MixChain(streak)
	life := vmath.Lerp(visual.BoostGaleLifeMin, visual.BoostGaleLifeMax, hashShare(own, 0))
	lives, lived := math.Modf(f.elapsed.Seconds()/life + hashShare(own, 1))
	drawn := vmath.MixChain(streak, uint64(lives)+1)
	eye := f.radius + visual.BoostGaleEye
	from := vmath.Lerp(eye, component.WindReach(ctx.MapWidth, ctx.MapHeight), hashShare(drawn, 0))
	out := math.Sqrt(max(from*from-2*visual.BoostGaleSpeed*f.radius*galeDip*lived*life, 0))
	if out < eye || out > front || hashShare(own, 2) >= left {
		return
	}
	angle := hashShare(drawn, 1)*vmath.TwoPi + math.Log(from/out)*galeAlong/galeDip
	behind := spec.Passed(f.elapsed, angle, out, f.radius)
	behind -= math.Floor(behind)
	light := max(1-behind/visual.BoostGaleBand, 0)
	if hashShare(own, 3) < 0.5 {
		light = max(light, visual.BoostGaleCalm) // half of them show between the arms too
	}
	tone := math.Ceil(light * min(4*lived, 3*(1-lived), 1) * visual.BoostGaleTones)
	if tone <= 0 || r.console && tone < visual.BoostGaleTones-1 {
		return
	}

	long := visual.BoostGaleSpeed * f.radius / out * visual.BoostGaleTail * vmath.Lerp(0.6, 1.4, hashShare(own, 3))
	long = vmath.Clamp(long, visual.BoostGaleShort, visual.BoostGaleLong)
	last := vmath.Point{X: math.MinInt}
	for k := 0.0; k < long; k++ {
		at := vmath.Point{X: f.x + int(math.Floor(out*vmath.Cos(angle)+vmath.CellCenter)),
			Y: 2*f.y + int(math.Floor(2*(ctx.CellAspect.FromCircular(out*vmath.Sin(angle))+vmath.CellCenter)))}
		c, lit := visual.RgbBoostGale, tone
		if k >= long/2 {
			c, lit = visual.RgbBoostGaleShade, tone-1
		}
		if lit <= 0 {
			break
		}
		if at != last {
			last = at
			r.tintHalf(ctx, buf, at.X, at.Y, c, lit/visual.BoostGaleTones*visual.BoostGaleAlpha*f.blend)
		}
		out += galeDip
		angle -= galeAlong / out
	}
}

// galeDip and galeAlong are the shares of a streak's way in toward the cursor and round it
var galeDip, galeAlong = math.Sincos(visual.BoostGalePitch)

// hashShare is one of four draws a hash holds, 0 to 1
func hashShare(h uint64, draw uint) float64 { return float64(h>>(16*draw)&0xffff) / (1 << 16) }

// tintHalf lays a color at an opacity over one half of a cell, half rows counted from
// the map's top, or over all of one that shows a glyph, at half of it; a console fills
// the cell
func (r *BoostRenderer) tintHalf(ctx *render.RenderContext, buf *render.RenderBuffer, x, half int, c color.RGB, a float64) {
	sx, sy, ok := ctx.MapToScreen(x, half>>1)
	if !ok {
		return
	}
	if r.console {
		buf.SetBg256(sx, sy, visual.Boost256Gale)
		return
	}
	under := buf.BackgroundAt(sx, sy, r.ground)
	halves := [2]color.RGB{under, under}
	switch cell := buf.CellAt(sx, sy); cell.Rune {
	case '▀':
		halves[0] = cell.Fg
	case 0, ' ':
	default:
		if buf.MaskAt(sx, sy)&visual.GrayoutMask != 0 {
			buf.SetWriteMask(visual.MaskNone)
		}
		buf.SetBgOnly(sx, sy, under.Lerp(c, a/2))
		buf.SetWriteMask(visual.MaskField)
		return
	}
	halves[half&1] = halves[half&1].Lerp(c, a)
	buf.SetWithBg(sx, sy, '▀', halves[0], halves[1])
}

// sweepLook is a sweep's ray: vermilion, deeper at its sides, dark beads running
// out along it
var sweepLook = rayLook{
	core: visual.RgbBoostSweepCore, sides: visual.RgbBoostSweepSides, piece: visual.RgbBoostSweepPiece,
	core256: visual.Boost256Sweep, sides256: visual.Boost256Sweep,
}

// sweepCell lights a cell for a share of the way from what it shows to its color with
// the ray's screened on, so a faint ray tints it: an emitter's, which screens onto
// black where nothing is painted, is a dark bar until it is bright
func sweepCell(buf *render.RenderBuffer, screenX, screenY int, alpha float64, c color.RGB, _ uint8) {
	lit := color.Screen(buf.BackgroundAt(screenX, screenY, visual.RgbBlack), c, 1)
	buf.SetBgOnly(screenX, screenY, buf.BackgroundAt(screenX, screenY, visual.RgbBackground).Lerp(lit, alpha))
}

// drawSweep draws the rays where they stand at the frame's moment, each to the
// first wall, the dark beads running out from the cursor along them all alike.
func (r *BoostRenderer) drawSweep(ctx *render.RenderContext, buf *render.RenderBuffer, f *boostFrame) {
	spec := &component.BoostSpecs[component.BoostSweep]
	world := r.gameCtx.World
	in, left := f.phase(component.BoostSweep)
	alpha := f.blend * min(in, left)
	if alpha <= 0 {
		return
	}
	beads := rayBeads{
		gap: visual.BoostSweepPieceGap, half: visual.BoostSweepPiece / 2,
		ran: math.Mod(visual.BoostSweepPieceSpeed*f.elapsed.Seconds(), visual.BoostSweepPieceGap),
	}
	turn, spacing := spec.Turn(f.elapsed), vmath.TwoPi/float64(spec.Bodies)
	buf.SetCoarseBg(true)
	for i := range spec.Bodies {
		ray := spec.Ray(f.x, f.y, turn+float64(i)*spacing, f.radius, ctx.CellAspect)
		ray.Length = traceRay(world, ray)
		beads.pace = ray.Pace(ctx.CellAspect)
		drawRay(*ctx, buf, world, r.rayCell, &ray, false, &sweepLook, beads, alpha, visual.BoostSweepSides, false)
	}
	buf.SetCoarseBg(false)
}

// traceRay is how many steps a ray runs before the first wall that blocks kinetics
// or the map edge
func traceRay(w *engine.World, ray vmath.Ray) int {
	cfg := w.Resources.Config
	for i := 1; i <= cfg.MapWidth+cfg.MapHeight; i++ {
		if x, y := ray.Center(i); w.Positions.IsBlocked(vmath.Point{X: x, Y: y}, component.WallBlockKinetic) {
			return i - 1
		}
	}
	return cfg.MapWidth + cfg.MapHeight
}

// chainBars are the bar a chain shows between two rings by how its line runs:
// across, down, or along either diagonal
var chainBars = [4]rune{'=', '|', '\\', '/'}

// renderChains draws each chain link by link from its cursor toward its body: as
// far as it has been thrown, bright with a glint running out along it, darkening to
// the dust it leaves as its body comes to rest
func (r *BoostRenderer) renderChains(ctx *render.RenderContext, buf *render.RenderBuffer) {
	world := r.gameCtx.World
	buf.SetWriteMask(visual.MaskTransient)
	for _, e := range world.Components.Chain.Entities() {
		chain, ok := world.Components.Chain.GetPtr(e)
		if !ok {
			continue
		}
		progress, ok := deadlineProgress(*ctx, world, e)
		from, placed := world.CursorCell(chain.Owner)
		if !ok || !placed {
			continue
		}
		toX, toY := chain.ToX, chain.ToY
		if pos, ok := world.Positions.GetPosition(chain.Target); ok {
			toX, toY = pos.X, pos.Y
		}
		run := time.Duration(progress * float64(parameter.BoostChainLife))
		dark := 1 - float64(parameter.BoostChainLife-run)/float64(parameter.BoostChainDim)
		dx, dy := toX-from.X, toY-from.Y
		thrown := int(float64(vmath.IntAbs(dx)+vmath.IntAbs(dy)) * min(float64(run)/float64(parameter.BoostChainThrow), 1))

		bar := chainBars[0]
		switch wide, tall := vmath.IntAbs(dx), 2*vmath.IntAbs(dy); {
		case tall > 2*wide:
			bar = chainBars[1]
		case 2*tall > wide && (dx > 0) == (dy > 0):
			bar = chainBars[2]
		case 2*tall > wide:
			bar = chainBars[3]
		}
		fromX, fromY := vmath.Point{X: from.X, Y: from.Y}.Center()
		endX, endY := vmath.Point{X: toX, Y: toY}.Center()
		line := vmath.NewGridTraverser(fromX, fromY, endX, endY)
		for k := 0; line.Next() && k <= thrown; k++ {
			x, y := line.Pos()
			screenX, screenY, visible := ctx.MapToScreen(x, y)
			if k == 0 || !visible {
				continue
			}
			link := visual.BoostChainLinks[0]
			if k%len(visual.BoostChainLinks) != 0 {
				link = bar
			}
			if r.console {
				buf.SetFgOnly(screenX, screenY, link, color.RGB{R: visual.Boost256Chain}, terminal.AttrFg256)
				continue
			}
			glint := max(vmath.Sin(0.7*float64(k)-22*run.Seconds()), 0)
			c := visual.RgbBoostChain.Lerp(visual.RgbBoostChainGlint, glint)
			buf.SetFgOnly(screenX, screenY, link, c.Lerp(visual.RgbBoostChainDark, vmath.Clamp(dark, 0, 1)), terminal.AttrNone)
		}
	}
}
