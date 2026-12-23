package renderer

import (
	"math"
	"slices"
	"time"

	"github.com/lixenwraith/ascimage"
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/pattern"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// VisionRenderer draws the visions over the ground and under all that stands on it:
// an image scaled to its circle, two samples a cell each way, and fitted as ascimage
// fits one. A cell is worked out as its circle first opens to it and drawn as it is
// from then on, but while a front passes it, so a standing vision repaints nothing.
type VisionRenderer struct {
	gameCtx *engine.GameContext
	lift    bool           // drawn after the fields, over the cells they alone drew on
	shades  *consoleShades // nil draws true color, an emulator in 256 colors its cube's
	exact   bool
	circles []visionCircle // the visions', each kept while nothing it was laid from changes
}

// visionCircle is a vision's circle laid on the screen, row by row
type visionCircle struct {
	visionPlan
	shown bool // this frame
	cells []visionCell
}

// visionPlan is what a circle is laid from: its image and tint, its middle on the
// screen, its radius in columns and the part of the screen it may take
type visionPlan struct {
	entity  core.Entity
	picture *pattern.Picture
	tint    color.RGB
	x, y    int
	radius  float64
	aspect  vmath.Aspect
	view    render.Rect
}

// visionCell is a cell of a circle by its samples, UL UR LL LR: how far each lies from
// the middle in shares of the radius, the least and the greatest of those, and once
// painted its image's colors and opacities, what noise adds to its turn to burn and
// the cell as it stands wholly open over what lay under it
type visionCell struct {
	x, y     int
	far      [4]float32
	from, to float32
	painted  bool
	whole    bool // the image hides all that lies under it
	burn     float32
	image    [4]color.RGB
	alpha    [4]float32
	under    color.RGB
	stands   terminal.Cell
}

// NewVisionRenderer draws the visions over the ground
func NewVisionRenderer(ctx *engine.GameContext) *VisionRenderer {
	cfg := ctx.World.Resources.Config
	r := &VisionRenderer{gameCtx: ctx}
	if cfg.ColorMode == terminal.ColorMode256 {
		if r.exact = !cfg.TextConsole; !r.exact {
			r.shades = newConsoleShades(render.ConsoleFor(cfg.ConsolePalette))
		}
	}
	return r
}

// NewVisionLiftRenderer draws again, over the shields and the other fields, each cell
// a vision hides the ground of that a field alone has drawn on since: a field's veil
// lights a fitted cell's background and not its glyph
func NewVisionLiftRenderer(ctx *engine.GameContext) *VisionRenderer {
	r := NewVisionRenderer(ctx)
	r.lift = true
	return r
}

func (r *VisionRenderer) Render(ctx render.RenderContext, buf *render.RenderBuffer) {
	world := r.gameCtx.World
	if world.Components.Vision.CountEntities() == 0 {
		return
	}
	for i := range r.circles {
		r.circles[i].shown = false
	}
	// The ground's own mask, so that a cell something else drew on tells
	buf.SetWriteMask(visual.MaskWall)
	since, _ := sinceTick(ctx, world.Resources.Time)
	world.Components.Vision.Each(func(e core.Entity, v *component.VisionComponent) bool {
		timer, timed := world.Components.Timer.GetPtr(e)
		picture, _ := world.Resources.Picture(v.Path)
		if !timed || picture == nil {
			return true
		}
		if plan, ok := planVision(ctx, e, v, picture); ok {
			r.draw(buf, r.circle(plan), v, timer.Elapsed(component.TimerLifetime)+since)
		}
		return true
	})
}

// planVision places a vision's circle on the screen, false where it has no room: its
// radius is the one its request named, or the most about its cell that keeps clear of
// every edge of the map in view
func planVision(ctx render.RenderContext, e core.Entity, v *component.VisionComponent, picture *pattern.Picture) (visionPlan, bool) {
	x, y, _ := ctx.MapToViewport(v.X, v.Y)
	x, y = ctx.ViewportToScreen(x, y)
	p := visionPlan{entity: e, picture: picture, tint: v.Tint, x: x, y: y,
		radius: v.Radius, aspect: ctx.CellAspect, view: ctx.PlayfieldRect()}
	if p.radius == 0 {
		cx, cy := float64(x)+vmath.CellCenter, float64(y)+vmath.CellCenter
		p.radius = min(cx-float64(p.view.X0), float64(p.view.X1)-cx,
			p.aspect.Circular(cy-float64(p.view.Y0)), p.aspect.Circular(float64(p.view.Y1)-cy)) - parameter.VisionMargin
	}
	return p, p.radius > 0
}

// circle is the circle a plan lays, as it stands while the plan does not change
func (r *VisionRenderer) circle(plan visionPlan) *visionCircle {
	at := -1
	for i := range r.circles {
		if r.circles[i].entity == plan.entity {
			at = i
			break
		}
		if at < 0 && !r.circles[i].shown {
			at = i
		}
	}
	if at < 0 {
		r.circles = append(r.circles, visionCircle{})
		at = len(r.circles) - 1
	}
	c := &r.circles[at]
	c.shown = true
	if c.visionPlan != plan {
		c.visionPlan = plan
		c.lay()
	}
	return c
}

// lay finds the cells the circle takes, none of them painted
func (c *visionCircle) lay() {
	c.cells = c.cells[:0]
	wide, tall := int(c.radius)+1, int(c.aspect.FromCircular(c.radius))+1
	for y := max(c.y-tall, c.view.Y0); y <= min(c.y+tall, c.view.Y1-1); y++ {
		for x := max(c.x-wide, c.view.X0); x <= min(c.x+wide, c.view.X1-1); x++ {
			cell := visionCell{x: x, y: y}
			for q := range cell.far {
				dx, dy := c.offset(&cell, q)
				cell.far[q] = float32(math.Hypot(dx, dy) / c.radius)
			}
			cell.from, cell.to = min(cell.far[0], cell.far[1], cell.far[2], cell.far[3]), max(cell.far[0], cell.far[1], cell.far[2], cell.far[3])
			if cell.from < 1 {
				c.cells = append(c.cells, cell)
			}
		}
	}
}

// offset is how far a cell's sample lies from the circle's middle, in columns
func (c *visionCircle) offset(cell *visionCell, q int) (dx, dy float64) {
	return float64(cell.x-c.x) + float64(q%2)/2 - 0.25, c.aspect.Circular(float64(cell.y-c.y) + float64(q/2)/2 - 0.25)
}

// paint works a cell's samples out: each the mean of what it covers of the image,
// scaled so that the image's shorter side spans the circle, the edge taking the tint
// as it fades out
func (r *VisionRenderer) paint(c *visionCircle, cell *visionCell) {
	// The image's samples are half a column wide and a column's width tall, and by is
	// how many of its columns the circle shows in one of its own
	p := c.picture
	by := min(float64(p.Width)/2, float64(p.Height)) / (2 * c.radius)
	wide, tall := max(by, 1)/2, max(by*c.aspect.Circular(0.5), 1)/2
	cell.painted, cell.whole = true, true
	for q := range cell.image {
		if cell.far[q] >= 1 {
			cell.whole = false
			continue
		}
		dx, dy := c.offset(cell, q)
		x, y := float64(p.Width)/2+2*dx*by, float64(p.Height)/2+dy*by
		mean, opaque := p.Over(x-wide, y-tall, x+wide, y+tall)
		if fade := vmath.Smoothstep(1-visual.VisionFade, 1, float64(cell.far[q])); fade > 0 {
			if opaque *= 1 - fade; c.tint != (color.RGB{}) {
				mean = color.Lerp(mean, c.tint, visual.VisionRim*fade)
			}
		}
		cell.image[q], cell.alpha[q] = mean, float32(opaque)
		cell.whole = cell.whole && opaque == 1
	}
	dx, dy := float64(cell.x-c.x), c.aspect.Circular(float64(cell.y-c.y))
	noise := component.DevourerField(uint64(c.entity), dx/visual.VisionPatch, dy/visual.VisionPatch, 0.5, 3)
	cell.burn = float32(visual.VisionRagged * min(max(0.5+noise, 0), 1))
	r.stand(cell, visual.RgbBackground)
}

// stand fits a cell wholly open over what lies under it
func (r *VisionRenderer) stand(cell *visionCell, under color.RGB) {
	cell.under, cell.stands = under, r.fit(&cell.image, &cell.alpha, under)
}

// draw draws a circle elapsed into its vision, open out to one front and burnt away
// out to another
func (r *VisionRenderer) draw(buf *render.RenderBuffer, c *visionCircle, v *component.VisionComponent, elapsed time.Duration) {
	const lit, embers = len(visual.VisionOpening) - 1, len(visual.VisionBurning) - 1
	light, ember := float32(visual.VisionOpening[lit].Behind), float32(visual.VisionBurning[embers].Behind)
	opened, burnt := float32(math.Inf(1)), float32(math.Inf(-1))
	if v.In > 0 {
		opened = float32(elapsed.Seconds() / v.In.Seconds())
	}
	if out := elapsed - v.In - v.Hold; out > 0 && v.Out > 0 {
		burnt = float32(out.Seconds()/v.Out.Seconds()) * (1 + ember)
	}
	if r.exact && !r.lift {
		wide, tall := int(c.radius)+1, int(c.aspect.FromCircular(c.radius))+1
		buf.KeepExact(render.RectWH(c.x-wide, c.y-tall, 2*wide+1, 2*tall+1).Intersect(c.view))
	}
	for i := range c.cells {
		cell := &c.cells[i]
		if opened <= cell.from || r.lift && buf.MaskAt(cell.x, cell.y) != visual.MaskWall|visual.MaskField {
			continue
		}
		if !cell.painted {
			r.paint(c, cell)
		}
		if opened >= cell.to+light && burnt <= cell.turn(cell.from) {
			if !cell.whole {
				if r.lift {
					continue
				}
				if under := buf.BackgroundAt(cell.x, cell.y, visual.RgbBackground); under != cell.under {
					r.stand(cell, under)
				}
			}
			r.put(buf, cell.x, cell.y, cell.stands)
			continue
		}

		image, alpha := cell.image, cell.alpha
		glows, hides := false, true
		for q := range image {
			if behind := opened - cell.far[q]; behind <= 0 {
				alpha[q] = 0
			} else if behind < light {
				glows, image[q] = true, c.glow(visual.VisionOpening[:], behind, image[q])
			}
			if past := burnt - cell.turn(cell.far[q]); past >= ember {
				alpha[q] = 0
			} else if past > 0 {
				image[q] = c.glow(visual.VisionBurning[:], past, image[q])
			}
			hides = hides && alpha[q] == 1
		}
		if alpha == ([4]float32{}) || r.lift && !hides {
			continue
		}
		// A lit cell is one tone, which the wave a front runs with then lights evenly
		if glows && hides {
			mean := meanColor(&image)
			image = [4]color.RGB{mean, mean, mean, mean}
		}
		under := visual.RgbBackground
		if !hides {
			under = buf.BackgroundAt(cell.x, cell.y, visual.RgbBackground)
		}
		r.put(buf, cell.x, cell.y, r.fit(&image, &alpha, under))
	}
}

// turn is the share of the burning that reaches a cell's sample, by how far it lies
func (cell *visionCell) turn(far float32) float32 { return (1-visual.VisionRagged)*far + cell.burn }

// glow is a sample's color by the step of a front's light it stands in, behind the
// front
func (c *visionCircle) glow(steps []visual.VisionLight, behind float32, image color.RGB) color.RGB {
	at := 0
	for behind >= float32(steps[at].Behind) {
		at++
	}
	light := c.tint
	if light == (color.RGB{}) {
		light = image
	}
	return color.Lerp(image, color.Lerp(light, visual.RgbVisionWhite, steps[at].White), steps[at].By)
}

// fit is the cell that shows four samples best over what lies under them. A field
// lights a cell's background and not its glyph, so a cell the ground shows through is
// one tone, and a sample open to the ground stands on the background's side.
func (r *VisionRenderer) fit(image *[4]color.RGB, alpha *[4]float32, under color.RGB) terminal.Cell {
	px, open, through := *image, 0, false
	for q := range px {
		if alpha[q] < 1 {
			px[q] = color.Lerp(under, px[q], float64(alpha[q]))
			through = through || alpha[q] > 0
		}
		if alpha[q] < alpha[open] {
			open = q
		}
	}
	if r.shades != nil {
		return r.shades.cell(meanColor(&px))
	}
	if through {
		return terminal.Cell{Bg: meanColor(&px)}
	}
	rn, fg, bg := ascimage.FitQuadrant(px)
	quadrants := slices.Index(ascimage.QuadrantChars[:], rn)
	if quadrants == 0 {
		return terminal.Cell{Bg: bg} // no space, a glyph the finalizer dims a cell under
	}
	if alpha[open] < 1 && quadrants>>open&1 != 0 {
		rn, fg, bg = ascimage.QuadrantChars[15^quadrants], bg, fg
	}
	return terminal.Cell{Rune: rn, Fg: fg, Bg: bg}
}

func meanColor(px *[4]color.RGB) color.RGB {
	var r, g, b int
	for _, c := range px {
		r, g, b = r+int(c.R), g+int(c.G), b+int(c.B)
	}
	return color.RGB{R: uint8(r / 4), G: uint8(g / 4), B: uint8(b / 4)}
}

// put draws a fitted cell, a console's in its entries
func (r *VisionRenderer) put(buf *render.RenderBuffer, x, y int, cell terminal.Cell) {
	buf.SetWithBg(x, y, cell.Rune, cell.Fg, cell.Bg)
	if r.shades != nil {
		buf.SetBg256(x, y, cell.Bg.R)
		buf.SetFgOnly(x, y, cell.Rune, cell.Fg, terminal.AttrFg256)
	}
}

// consoleShades finds the cell of a text console nearest a color: one of its
// backgrounds, bare or under the dots of a foreground, each color's worked out once
type consoleShades struct {
	mixes []consoleMix
	near  [1 << 15]uint16 // by the color at five bits a channel: 1 + its mix, 0 unknown
}

// consoleMix is a console cell, the color its dots blend to and how far its two
// entries stand apart
type consoleMix struct {
	cell  terminal.Cell
	lab   [3]float64
	apart float64
}

func newConsoleShades(console *render.Console) *consoleShades {
	s := &consoleShades{}
	for bg := range uint8(16) {
		if console.Background(bg) != bg {
			continue
		}
		under := console.Color(bg)
		s.mixes = append(s.mixes, consoleMix{cell: terminal.Cell{Rune: ' ', Bg: color.RGB{R: bg}}, lab: render.Lab(under)})
		for fg := range uint8(16) {
			over := console.Color(fg)
			for i, ink := range visual.VisionInk256 {
				if fg == bg || ink == 1 && bg != visual.ConBlack {
					continue
				}
				mix := consoleMix{lab: render.Lab(color.Lerp(under, over, ink)),
					cell: terminal.Cell{Rune: visual.Density256Chars[i+1], Fg: color.RGB{R: fg}, Bg: color.RGB{R: bg}}}
				if ink < 1 {
					mix.apart = render.LabDistance(render.Lab(under), render.Lab(over))
				}
				s.mixes = append(s.mixes, mix)
			}
		}
	}
	return s
}

// cell is the console cell nearest a color, one whose dots stand out losing to one as
// near whose do not
func (s *consoleShades) cell(c color.RGB) terminal.Cell {
	near := &s.near[int(c.R>>3)<<10|int(c.G>>3)<<5|int(c.B>>3)]
	if *near == 0 {
		lab, best := render.Lab(c), math.Inf(1)
		for i := range s.mixes {
			if d := render.LabDistance(lab, s.mixes[i].lab) + visual.VisionGrain256*s.mixes[i].apart; d < best {
				best, *near = d, uint16(i+1)
			}
		}
	}
	return s.mixes[*near-1].cell
}

// visionAlone reports a cell that shows a vision and nothing drawn on it since. A wall's
// mask is a vision's, so none is while no vision stands.
func visionAlone(w *engine.World, buf *render.RenderBuffer, sx, sy int) bool {
	return w.Components.Vision.CountEntities() > 0 && buf.MaskAt(sx, sy) == visual.MaskWall
}
