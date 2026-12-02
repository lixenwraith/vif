package renderer

import (
	"math"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/pkg/vmath"
)

// halfSample is one of a cell's two samples, one over the other: a color at an opacity
type halfSample struct{ r, g, b, a float32 }

// halfCanvas is a box of the map round a cursor at two samples a cell, which a
// frame's boosts are painted into before the cells they cover are written. A sample
// is as tall as wide at the reference aspect, so a round body draws round at half a
// cell. Offsets count from the cursor's cell in columns, rows by the aspect.
type halfCanvas struct {
	x0, y0, w, h int
	cx, cy       int
	aspect       vmath.Aspect
	samples      []halfSample
}

// reset lays the canvas over the visible cells within reach columns of (cx, cy)
func (c *halfCanvas) reset(ctx *render.RenderContext, cx, cy int, reach float64) {
	spanX, spanY := int(math.Ceil(reach)), int(math.Ceil(ctx.CellAspect.FromCircular(reach)))
	minX, minY, maxX, maxY := ctx.VisibleMapBounds()
	c.x0, c.y0 = max(minX, cx-spanX), max(minY, cy-spanY)
	c.w, c.h = max(min(maxX, cx+spanX)-c.x0+1, 0), max(min(maxY, cy+spanY)-c.y0+1, 0)
	c.cx, c.cy, c.aspect = cx, cy, ctx.CellAspect
	c.samples = resized(c.samples, c.w*c.h*2)
	clear(c.samples)
}

// each hands paint every sample within reach columns of the cursor: its place and
// its offset from the cursor's middle
func (c *halfCanvas) each(reach float64, paint func(i, j int, dx, dy float64)) {
	spanX, spanY := int(math.Ceil(reach)), int(math.Ceil(c.aspect.FromCircular(reach)))
	i0, i1 := max(c.cx-spanX-c.x0, 0), min(c.cx+spanX-c.x0, c.w-1)
	j0, j1 := max(2*(c.cy-spanY-c.y0), 0), min(2*(c.cy+spanY-c.y0)+1, 2*c.h-1)
	for j := j0; j <= j1; j++ {
		dy := c.aspect.Circular(float64(c.y0-c.cy) + (float64(j)+0.5)/2 - vmath.CellCenter)
		for i := i0; i <= i1; i++ {
			paint(i, j, float64(c.x0+i-c.cx), dy)
		}
	}
}

// over lays a color at an opacity over what a sample holds
func (c *halfCanvas) over(i, j int, col color.RGB, a float64) {
	if a <= 0 {
		return
	}
	s := &c.samples[j*c.w+i]
	top := float32(min(a, 1))
	under := s.a * (1 - top)
	out := top + under
	s.r = (float32(col.R)*top + s.r*under) / out
	s.g = (float32(col.G)*top + s.g*under) / out
	s.b = (float32(col.B)*top + s.b*under) / out
	s.a = out
}

// flush writes the cells the canvas lit, each sample over the background its cell
// shows at blend of its opacity. A cell whose samples are alike, or faint under a
// glyph, keeps its glyph and takes their mean; any other shows the pair as a half
// block. The cursor's own cell is left when skip says so.
func (c *halfCanvas) flush(buf *render.RenderBuffer, ctx *render.RenderContext, blend float64, skip bool) {
	offX := ctx.GameXOffset + ctx.MapOffsetX - ctx.CameraX
	offY := ctx.GameYOffset + ctx.MapOffsetY - ctx.CameraY
	for cy := range c.h {
		for cx := range c.w {
			top, bottom := c.samples[2*cy*c.w+cx], c.samples[(2*cy+1)*c.w+cx]
			ta, ba := float64(top.a)*blend, float64(bottom.a)*blend
			if ta < 0.02 && ba < 0.02 || skip && c.x0+cx == c.cx && c.y0+cy == c.cy {
				continue
			}
			x, y := c.x0+cx+offX, c.y0+cy+offY
			under := buf.BackgroundAt(x, y, visual.RgbBackground)
			tc, bc := under.Lerp(top.rgb(), ta), under.Lerp(bottom.rgb(), ba)
			shows := buf.CellAt(x, y).Rune
			if halfAlike(tc, bc) || max(ta, ba) < visual.BoostHalfMin && shows != 0 && shows != ' ' {
				buf.SetBgOnly(x, y, tc.Lerp(bc, 0.5))
				continue
			}
			buf.SetWithBg(x, y, '▀', tc, bc)
		}
	}
}

// halfAlike reports two samples' colors too near to tell apart as a half block
func halfAlike(a, b color.RGB) bool {
	near := func(x, y uint8) bool { return max(x, y)-min(x, y) <= visual.BoostHalfStep }
	return near(a.R, b.R) && near(a.G, b.G) && near(a.B, b.B)
}

func (s halfSample) rgb() color.RGB {
	return color.RGB{R: uint8(s.r + 0.5), G: uint8(s.g + 0.5), B: uint8(s.b + 0.5)}
}

// boostFrame is one cursor's boosts at a frame's moment: its cell, its shield's
// reach, the game time into the run and how far that stands past the tick that last
// aged the boosts, none for a cursor another instance ages
type boostFrame struct {
	b       *component.BoostComponent
	x, y    int
	radius  float64
	elapsed time.Duration
	since   time.Duration
	blend   float64
	local   bool
}

// boostPaint is how a boost kind draws: the columns its field reaches from its
// cursor and its painting into the canvas, its whole cells where a console draws
// it instead, and what it draws straight over both
type boostPaint struct {
	reach func(radius float64) float64
	field func(r *BoostRenderer, f *boostFrame)
	cells func(r *BoostRenderer, ctx *render.RenderContext, buf *render.RenderBuffer, f *boostFrame)
	over  func(r *BoostRenderer, ctx *render.RenderContext, buf *render.RenderBuffer, f *boostFrame)
}

// boostPaints is indexed by component.BoostKind, in the order the kinds lie over
// one another; a surge is the shield's own turning glow and a chain its entities
var boostPaints [component.BoostKindCount]boostPaint

func init() {
	orbit := func(kind component.BoostKind, halo float64) func(float64) float64 {
		spec := &component.BoostSpecs[kind]
		return func(radius float64) float64 { return spec.Orbit*radius + spec.Width + halo }
	}
	boostPaints = [component.BoostKindCount]boostPaint{
		component.BoostGuard: {
			reach: func(radius float64) float64 { return radius + visual.BoostGuardMargin + 1 },
			field: (*BoostRenderer).paintGuard, cells: (*BoostRenderer).cellsGuard,
		},
		component.BoostQuad: {
			reach: func(radius float64) float64 { return radius + visual.BoostQuadMargin + 1 },
			field: (*BoostRenderer).paintQuad, cells: (*BoostRenderer).cellsQuad,
		},
		component.BoostGale: {
			reach: orbit(component.BoostGale, 1),
			field: (*BoostRenderer).paintGale, cells: cellsOrbit(component.BoostGale, visual.Boost256Gale),
		},
		component.BoostBlade: {
			reach: orbit(component.BoostBlade, 2),
			field: (*BoostRenderer).paintBlade, cells: cellsOrbit(component.BoostBlade, visual.Boost256Blade),
		},
		component.BoostSweep: {over: (*BoostRenderer).drawSweep},
	}
}

// BoostRenderer draws every rostered cursor's lit boosts from its BoostComponent,
// a peer's dimmed as its shield is, and the chains this instance holds
type BoostRenderer struct {
	gameCtx *engine.GameContext
	console bool
	rayCell rayCellRenderer
	canvas  halfCanvas
}

// NewBoostRenderer creates the boost renderer
func NewBoostRenderer(gameCtx *engine.GameContext) *BoostRenderer {
	mode := gameCtx.World.Resources.Config.ColorMode
	return &BoostRenderer{gameCtx: gameCtx, console: mode == terminal.ColorMode256, rayCell: rayCellFor(mode)}
}

// Render draws the peers' boosts, then the cursor's this run looks from, then the chains
func (r *BoostRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	world := r.gameCtx.World
	roster := world.Resources.Player
	since, _ := sinceTick(ctx, world.Resources.Time)
	elapsed := world.Resources.Time.GameElapsed() + since

	local := roster.Viewed()
	for slot := range parameter.MaxPlayers {
		if e := roster.Slot(uint8(slot)); e != 0 && e != local {
			r.renderCursor(&ctx, buf, e, elapsed, since, false)
		}
	}
	if local != 0 {
		r.renderCursor(&ctx, buf, local, elapsed, since, true)
	}
	r.renderChains(&ctx, buf)
}

func (r *BoostRenderer) renderCursor(ctx *render.RenderContext, buf *render.RenderBuffer, e core.Entity, elapsed, since time.Duration, local bool) {
	world := r.gameCtx.World
	b, ok := world.Components.Boost.GetPtr(e)
	if !ok {
		return
	}
	// D-18 prediction supplies the local cell; every other cursor uses the store
	pos, ok := world.CursorCell(e)
	if !ok {
		return
	}
	f := boostFrame{b: b, x: pos.X, y: pos.Y, radius: parameter.PlayerShieldRadius, elapsed: elapsed, blend: visual.PeerFieldBlend, local: local}
	if shield, ok := world.Components.Shield.GetPtr(e); ok && shield.Radius > 0 {
		f.radius = shield.Radius
	}
	if local {
		f.blend = 1
	}
	if world.SimulatesLocally(e) {
		f.since = since
	}

	reach := 0.0
	for kind := range b.Remaining {
		if p := &boostPaints[kind]; b.Remaining[kind] > 0 && p.reach != nil {
			reach = max(reach, p.reach(f.radius))
		}
	}
	buf.SetWriteMask(visual.MaskField)
	if reach > 0 && !r.console {
		r.canvas.reset(ctx, f.x, f.y, reach)
	}
	for kind := range b.Remaining {
		p := &boostPaints[kind]
		if b.Remaining[kind] <= 0 || p.reach == nil {
			continue
		}
		if r.console {
			p.cells(r, ctx, buf, &f)
		} else if r.canvas.w > 0 && r.canvas.h > 0 {
			p.field(r, &f)
		}
	}
	if reach > 0 && !r.console {
		r.canvas.flush(buf, ctx, f.blend, local)
	}
	buf.SetWriteMask(visual.MaskTransient)
	for kind := range b.Remaining {
		if p := &boostPaints[kind]; b.Remaining[kind] > 0 && p.over != nil {
			p.over(r, ctx, buf, &f)
		}
	}
}

// smooth is 0 at from and 1 at to, eased, whichever way they lie
func smooth(from, to, v float64) float64 {
	t := vmath.Clamp((v-from)/(to-from), 0, 1)
	return t * t * (3 - 2*t)
}

// paintGuard paints the glass dome: thin at its middle and thick toward a bright
// rim, a highlight up and to the left, a glint crossing it, and near its end the
// cracks running out from where it will give
func (r *BoostRenderer) paintGuard(f *boostFrame) {
	rg := f.radius + visual.BoostGuardMargin
	progress := f.b.Progress(component.BoostGuard, f.since)
	cracked := max(progress-visual.BoostGuardCrackFrom, 0) / (1 - visual.BoostGuardCrackFrom)
	glint := math.Mod(f.elapsed.Seconds()/visual.BoostGuardGlintPeriod.Seconds(), 1)*3.4 - 1.7
	r.canvas.each(rg+1, func(i, j int, dx, dy float64) {
		nx, ny := dx/rg, dy/rg
		d := math.Hypot(nx, ny)
		if d > 1.05 {
			return
		}
		rim := smooth(0.82, 0.96, d)
		a := vmath.Lerp(visual.BoostGuardBody+visual.BoostGuardThick*d*d*d, visual.BoostGuardRim, rim)
		c := visual.RgbBoostGlass.Lerp(visual.RgbBoostGlassRim, rim)
		hx, hy := nx+0.40, ny+0.46
		streak := (nx+ny)/1.4 - glint
		light := min(0.8*math.Exp(-(hx*hx+hy*hy)/0.06)+0.4*math.Exp(-streak*streak/0.012)*(1-d*d), 1)
		c = c.Lerp(color.White, light)
		a += (1 - a) * light * 0.8
		if cracked > 0 && d < 1 {
			if w := guardCrack(dx, dy, rg, cracked); w > 0 {
				c, a = c.Lerp(visual.RgbBoostGlassCrack, 0.75*w), a+(1-a)*0.7*w
			}
		}
		r.canvas.over(i, j, c, a*smooth(1.05, 0.98, d))
	})
}

// guardCrack is how deep in a crack an offset from the dome's middle lies, 0 for
// clear glass: the cracks run out from one point as far as grown of the dome, each
// its own crooked way
func guardCrack(dx, dy, rg, grown float64) float64 {
	vx, vy := dx-0.28*rg, dy+0.22*rg
	deepest := 0.0
	for k := range visual.BoostGuardCracks {
		angle := vmath.TwoPi*float64(k)/visual.BoostGuardCracks + 0.4
		ux, uy := vmath.Cos(angle), vmath.Sin(angle)
		along := vx*ux + vy*uy
		if along < 0 || along > grown*rg*(1.2+0.5*vmath.Sin(float64(k)*2.3)) {
			continue
		}
		off := math.Abs(vy*ux - vx*uy - 0.7*vmath.Sin(1.1*along+1.7*float64(k)))
		deepest = max(deepest, 1-off/0.55)
	}
	return deepest
}

// cellsGuard draws the dome on a console as the rim of cells its edge crosses
func (r *BoostRenderer) cellsGuard(ctx *render.RenderContext, buf *render.RenderBuffer, f *boostFrame) {
	rg := f.radius + visual.BoostGuardMargin
	r.eachCell(ctx, f, rg, func(x, y int, dx, dy float64) {
		if d := math.Hypot(dx, dy); d <= rg && d > rg-1.3 {
			buf.SetBg256(x, y, visual.Boost256Glass)
		}
	})
}

// eachCell hands draw every visible cell within reach columns of a frame's cursor:
// its screen cell and its offset from the cursor's
func (r *BoostRenderer) eachCell(ctx *render.RenderContext, f *boostFrame, reach float64, draw func(x, y int, dx, dy float64)) {
	spanX, spanY := int(math.Ceil(reach)), int(math.Ceil(ctx.CellAspect.FromCircular(reach)))
	minX, minY, maxX, maxY := ctx.VisibleMapBounds()
	offX := ctx.GameXOffset + ctx.MapOffsetX - ctx.CameraX
	offY := ctx.GameYOffset + ctx.MapOffsetY - ctx.CameraY
	for mapY := max(minY, f.y-spanY); mapY <= min(maxY, f.y+spanY); mapY++ {
		dy := ctx.CellAspect.Circular(float64(mapY - f.y))
		for mapX := max(minX, f.x-spanX); mapX <= min(maxX, f.x+spanX); mapX++ {
			draw(mapX+offX, mapY+offY, float64(mapX-f.x), dy)
		}
	}
}

// orbitAt reads an offset against a kind's turning bodies: how far out from their
// circle it lies, the angle back to the body ahead of it there and the angle on to
// the one behind, each body standing where its curl carries it at that distance, and
// which body the nearer is
func orbitAt(spec *component.BoostSpec, turn, orbit, dx, dy float64) (off, back, ahead float64, body int) {
	spacing := vmath.TwoPi / float64(spec.Bodies)
	off = math.Hypot(dx, dy) - orbit
	behind := vmath.NormalizeAngle(turn - math.Atan2(dy, dx) - spec.Curl*off)
	back = math.Mod(behind, spacing)
	body = int(behind / spacing)
	if back > spacing/2 {
		body++
	}
	return off, back, spacing - back, body % spec.Bodies
}

// paintGale paints the curved vanes turning about the cursor, sand, pale along the
// edge that leads and in shade toward the one that trails, and between them a light
// that pulses, nearly clear
func (r *BoostRenderer) paintGale(f *boostFrame) {
	spec := &component.BoostSpecs[component.BoostGale]
	orbit, turn, t := spec.Orbit*f.radius, spec.Turn(f.elapsed), f.elapsed.Seconds()
	pulse := 0.5 + 0.5*vmath.Sin(vmath.TwoPi*t/visual.BoostGalePulse.Seconds())
	glow := vmath.Lerp(visual.BoostGaleGlowMin, visual.BoostGaleGlowMax, pulse)
	r.canvas.each(orbit+spec.Width+1, func(i, j int, dx, dy float64) {
		off, back, ahead, _ := orbitAt(spec, turn, orbit, dx, dy)
		if math.Abs(off) > spec.Width+0.6 {
			return
		}
		out := (off + spec.Width) / (2 * spec.Width)
		rim := smooth(spec.Width+0.6, spec.Width-0.4, math.Abs(off))
		r.canvas.over(i, j, visual.RgbBoostGaleGlow, glow*rim*(1-math.Abs(2*out-1)))

		// Its place across the vane: -1 on the edge that leads, 1 on the one that trails
		half := spec.Half(off, orbit)
		across := back / half
		if ahead < back {
			across = -ahead / half
		}
		if math.Abs(across) >= 1 {
			return
		}
		c := visual.RgbBoostGale.Lerp(visual.RgbBoostGaleEdge, 0.9*smooth(0, -1, across))
		c = c.Lerp(visual.RgbBoostGaleRoot, 0.75*smooth(0.15, 1, across))
		grain := 0.9 + 0.1*vmath.Sin(1.9*off+7*across-5*t)
		edge := (1 - math.Abs(across)) * half * (orbit + off)
		r.canvas.over(i, j, color.Scale(c, grain), 0.92*rim*smooth(0, 0.9, edge))
	})
}

// paintBlade paints each blade as a crescent on the circle, white along its edge
// and steel toward its back, shaking in and out, its light trailing behind it
func (r *BoostRenderer) paintBlade(f *boostFrame) {
	spec := &component.BoostSpecs[component.BoostBlade]
	orbit, turn, t := spec.Orbit*f.radius, spec.Turn(f.elapsed), f.elapsed.Seconds()
	half := spec.Half(0, orbit)
	flicker := 0.85 + 0.15*vmath.Sin(vmath.TwoPi*17*t)
	r.canvas.each(orbit+spec.Width+2, func(i, j int, dx, dy float64) {
		off, back, ahead, body := orbitAt(spec, turn, orbit, dx, dy)
		off -= visual.BoostBladeShake * vmath.Sin(vmath.TwoPi*visual.BoostBladeShakeHz*t+2.4*float64(body))
		if trail := back - half; trail > 0 && trail < visual.BoostBladeTail && math.Abs(off) < 1.4 {
			left := 1 - trail/visual.BoostBladeTail
			r.canvas.over(i, j, visual.RgbBoostBladeTrail.Lerp(visual.RgbBoostBladeSteel, left), 0.6*left*left*(1-off*off/1.96))
		}
		along := min(back, ahead) / half
		if along >= 1 {
			return
		}
		// A crescent: widest at its middle, its edge the side that leads out
		width := 1.7 * spec.Width * math.Pow(1-along*along, 0.7)
		if edge := math.Abs(off) / max(width, 0.01); edge < 1 {
			c := visual.RgbBoostBladeSteel.Lerp(visual.RgbBoostBladeEdge, math.Pow(1-edge, 0.6)*flicker)
			r.canvas.over(i, j, c, smooth(1, 0.55, edge))
		}
	})
}

// cellsOrbit is a turning kind's bodies on a console: each cell a body covers, solid
func cellsOrbit(kind component.BoostKind, entry uint8) func(*BoostRenderer, *render.RenderContext, *render.RenderBuffer, *boostFrame) {
	spec := &component.BoostSpecs[kind]
	return func(r *BoostRenderer, ctx *render.RenderContext, buf *render.RenderBuffer, f *boostFrame) {
		orbit, turn := spec.Orbit*f.radius, spec.Turn(f.elapsed)
		r.eachCell(ctx, f, orbit+spec.Width+1, func(x, y int, dx, dy float64) {
			if off, back, ahead, _ := orbitAt(spec, turn, orbit, dx, dy); math.Abs(off) <= spec.Width && min(back, ahead) <= spec.Half(off, orbit) {
				buf.SetBg256(x, y, entry)
			}
		})
	}
}

// quadBand is one of a quad's two bands: its great circle's unit normal, and the
// two unit vectors its circle turns through, the second toward the eye
type quadBand struct{ n, a, b [3]float64 }

// quadBands are the pair, mirrored left to right and tilted alike, so they cross
// above the sphere's middle in front and below it behind
var quadBands = func() (bands [2]quadBand) {
	s := math.Sqrt2 / 2
	norm := 1 / math.Sqrt(1+visual.BoostQuadTilt*visual.BoostQuadTilt)
	for k, side := range [2]float64{1, -1} {
		bands[k] = quadBand{
			n: [3]float64{side * s * norm, s * norm, visual.BoostQuadTilt * norm},
			a: [3]float64{s, -side * s, 0},
			b: [3]float64{-side * visual.BoostQuadTilt * s * norm, -visual.BoostQuadTilt * s * norm, norm},
		}
	}
	return bands
}()

// quadLight is where the bands' light falls from, and the half-way to the eye
// their gloss is read by
var quadLight, quadGloss = [3]float64{-0.38, -0.56, 0.74}, [3]float64{-0.204, -0.300, 0.932}

func dot3(a [3]float64, x, y, z float64) float64 { return a[0]*x + a[1]*y + a[2]*z }

// quadMiddle is the color along a band's middle a share of the way through its burn
func quadMiddle(progress float64) color.RGB {
	if progress < 0.5 {
		return visual.RgbBoostQuadFresh.Lerp(visual.RgbBoostQuadWarm, progress*2)
	}
	return visual.RgbBoostQuadWarm.Lerp(visual.RgbBoostQuadSpent, progress*2-1)
}

// quadPiece is the angle the cyan piece stands at on the first band a share of the
// way through a burn of total: it turns faster as the burn runs out, and the second
// band's stands half a turn from it
func quadPiece(progress float64, total time.Duration) float64 {
	turns := visual.BoostQuadTurnsFrom*progress + (visual.BoostQuadTurnsTo-visual.BoostQuadTurnsFrom)*progress*progress*progress/3
	return vmath.TwoPi * turns * total.Seconds()
}

// paintQuad paints the two bands round the sphere as shaded metal: the halves
// behind it first, dimmed, then the halves before it, each dark at its edges, its
// middle the burn's color, lit from up and to the left, with its cyan piece
func (r *BoostRenderer) paintQuad(f *boostFrame) {
	rs := f.radius + visual.BoostQuadMargin
	progress := f.b.Progress(component.BoostQuad, f.since)
	middle, piece := quadMiddle(progress), quadPiece(progress, f.b.Total[component.BoostQuad])
	soft := 0.5 / rs / visual.BoostQuadWidth
	r.canvas.each(rs+1, func(i, j int, dx, dy float64) {
		nx, ny := dx/rs, dy/rs
		rr := nx*nx + ny*ny
		if rr > 1 {
			return
		}
		nz := math.Sqrt(1 - rr)
		for _, z := range [2]float64{-nz, nz} {
			for k := range quadBands {
				band := &quadBands[k]
				across := math.Abs(dot3(band.n, nx, ny, z)) / visual.BoostQuadWidth
				if across >= 1+soft {
					continue
				}
				mid := 1 - smooth(0.36, 0.74, across)
				c := visual.RgbBoostQuadEdge.Lerp(middle, mid)
				at := math.Atan2(dot3(band.b, nx, ny, z), dot3(band.a, nx, ny, z))
				away := vmath.AngleDiff(at, piece+math.Pi*float64(k)) / (visual.BoostQuadPiece / 2)
				c = c.Lerp(visual.RgbBoostQuadPiece, 0.9*mid*math.Exp(-away*away))
				if z < 0 {
					// The far half shows its inside, lit through the sphere
					lit := visual.BoostQuadBack * (0.55 + 0.45*max(dot3(quadLight, -nx, -ny, nz), 0))
					r.canvas.over(i, j, color.Scale(c, lit), smooth(1+soft, 1-soft, across))
					continue
				}
				lit := 0.36 + 0.74*max(dot3(quadLight, nx, ny, z), 0)
				gloss := math.Pow(max(dot3(quadGloss, nx, ny, z), 0), 40) * (0.35 + 0.65*mid)
				c = color.Scale(c, min(lit, 1)).Lerp(visual.RgbBoostQuadGlint, min(0.85*gloss, 1))
				r.canvas.over(i, j, c, smooth(1+soft, 1-soft, across))
			}
		}
	})
}

// cellsQuad draws the near halves of the bands on a console: each cell on a band's
// middle in the burn's entry, the piece's cells in its own
func (r *BoostRenderer) cellsQuad(ctx *render.RenderContext, buf *render.RenderBuffer, f *boostFrame) {
	rs := f.radius + visual.BoostQuadMargin
	progress := f.b.Progress(component.BoostQuad, f.since)
	piece := quadPiece(progress, f.b.Total[component.BoostQuad])
	entry := [...]uint8{visual.Boost256Quad, visual.Boost256QuadWarm, visual.Boost256QuadSpent}[min(int(progress*3), 2)]
	r.eachCell(ctx, f, rs, func(x, y int, dx, dy float64) {
		nx, ny := dx/rs, dy/rs
		rr := nx*nx + ny*ny
		if rr > 1 {
			return
		}
		nz := math.Sqrt(1 - rr)
		for k := range quadBands {
			band := &quadBands[k]
			if math.Abs(dot3(band.n, nx, ny, nz)) > visual.BoostQuadWidth*0.7 {
				continue
			}
			at := math.Atan2(dot3(band.b, nx, ny, nz), dot3(band.a, nx, ny, nz))
			if math.Abs(vmath.AngleDiff(at, piece+math.Pi*float64(k))) < visual.BoostQuadPiece/2 {
				buf.SetBg256(x, y, visual.Boost256QuadPiece)
			} else {
				buf.SetBg256(x, y, entry)
			}
		}
	})
}

// sweepLook is a sweep's ray: vermilion, deeper at its sides, cyan pulses running
// out along it
var sweepLook = rayLook{
	core: visual.RgbBoostSweepCore, sides: visual.RgbBoostSweepSides, piece: visual.RgbBoostSweepPiece,
	core256: visual.Boost256Sweep, sides256: visual.Boost256Sweep, piece256: visual.Boost256SweepPiece,
}

// drawSweep draws the rays where they stand at the frame's moment, each to the
// first wall, the cyan pulses running out from the cursor along them all alike.
// They rise fast and die with the sweep.
func (r *BoostRenderer) drawSweep(ctx *render.RenderContext, buf *render.RenderBuffer, f *boostFrame) {
	spec := &component.BoostSpecs[component.BoostSweep]
	world := r.gameCtx.World
	blocked := func(x, y int) bool {
		return world.Positions.IsBlocked(vmath.Point{X: x, Y: y}, component.WallBlockKinetic)
	}
	progress := f.b.Progress(component.BoostSweep, f.since)
	alpha := f.blend * min(12*progress, 6*(1-progress), 1)
	ran := math.Mod(visual.BoostSweepPieceSpeed*f.elapsed.Seconds(), visual.BoostSweepPieceGap)
	pulse := func(step int) float64 {
		away := math.Mod(float64(step)-ran+visual.BoostSweepPieceGap, visual.BoostSweepPieceGap)
		away = min(away, visual.BoostSweepPieceGap-away) / (visual.BoostSweepPiece / 2)
		return math.Exp(-away * away)
	}
	turn, spacing := spec.Turn(f.elapsed), vmath.TwoPi/float64(spec.Bodies)
	for i := range spec.Bodies {
		ray := spec.Ray(f.x, f.y, turn+float64(i)*spacing, f.radius, ctx.CellAspect)
		ray.Length = ray.Run(ctx.MapWidth+ctx.MapHeight, blocked)
		drawRay(*ctx, buf, world, r.rayCell, &ray, false, &sweepLook, pulse, alpha, visual.BoostSweepSides, false)
	}
}

// chainBars are the bar a chain shows between two rings by how its line runs:
// across, down, or along either diagonal
var chainBars = [4]rune{'=', '|', '\\', '/'}

// renderChains draws each chain link by link from its cursor toward its body: as
// far as it has been thrown, bright with a glint running out along it, darkening to
// the dust it leaves as its body comes to rest
func (r *BoostRenderer) renderChains(ctx *render.RenderContext, buf *render.RenderBuffer) {
	world := r.gameCtx.World
	chains := world.Components.Chain
	if chains.CountEntities() == 0 {
		return
	}
	buf.SetWriteMask(visual.MaskTransient)
	chains.Each(func(e core.Entity, chain *component.ChainComponent) bool {
		progress, ok := deadlineProgress(*ctx, world, e)
		from, placed := world.CursorCell(chain.Owner)
		if !ok || !placed {
			return true
		}
		toX, toY := chain.ToX, chain.ToY
		if pos, ok := world.Positions.GetPosition(chain.Target); ok {
			toX, toY = pos.X, pos.Y
		}
		run := time.Duration(progress * float64(parameter.BoostChainDuration))
		dark := 1 - float64(parameter.BoostChainDuration-run)/float64(parameter.BoostChainDim)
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
		return true
	})
}
