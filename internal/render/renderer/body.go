package renderer

import (
	"math"
	"math/bits"
	"slices"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vmath"
)

// A body's cells are shaded on bodyCols by bodyRows samples, square on a cell twice as
// tall as wide, each cell shown as the block glyph and two colors nearest its samples
const (
	bodyCols    = 2
	bodyRows    = 4
	bodySamples = bodyCols * bodyRows
)

// bodySplits are the glyphs a cell's samples are fitted with, by the samples each
// draws in its foreground, a bit each along the rows: the quadrants, and a quarter
// of the cell off its top or its bottom, which rounds a hull lying level
var bodySplits = [...]struct {
	r  rune
	fg uint8
}{
	{'▀', 0x0f}, {'▌', 0x55}, {'▘', 0x05}, {'▝', 0x0a}, {'▖', 0x50}, {'▗', 0xa0}, {'▚', 0xa5}, {'▂', 0xc0}, {'▆', 0xfc},
}

// bodyRGB is a color in floats, as samples are mixed in
type bodyRGB [3]float32

func bodyRGBOf(c color.RGB) bodyRGB { return bodyRGB{float32(c.R), float32(c.G), float32(c.B)} }

func (c bodyRGB) rgb() color.RGB {
	return color.RGB{R: uint8(c[0] + 0.5), G: uint8(c[1] + 0.5), B: uint8(c[2] + 0.5)}
}

func (c bodyRGB) mix(o bodyRGB, t float64) bodyRGB {
	k := float32(t)
	return bodyRGB{c[0] + (o[0]-c[0])*k, c[1] + (o[1]-c[1])*k, c[2] + (o[2]-c[2])*k}
}

// screen lays o as light over c at an opacity, which only brightens it
func (c bodyRGB) screen(o bodyRGB, a float64) bodyRGB {
	k := float32(a) / 255
	return bodyRGB{c[0] + (255-c[0])*o[0]*k, c[1] + (255-c[1])*o[1]*k, c[2] + (255-c[2])*o[2]*k}
}

// bodyWayMax is how many places a wake lies along: at visual.BodyStep apart, enough for
// a dash up the map, where a cell is two columns long
const bodyWayMax = 28

// bodyPlace is a point of the map in cells, and the game time a body stood there
type bodyPlace struct {
	x, y float64
	at   time.Duration
}

// bodyPose is a body's place at a tick and the way its nose pointed, a unit on screen
type bodyPose struct {
	bodyPlace
	noseX, noseY float64
}

// bodyFlight is one body's way as the ticks drawn found it, in the places it is drawn
// at: those its kinetic state gives less offX and offY, how far off its cell's middle
// it has been flying. A frame draws it between its last two poses.
type bodyFlight struct {
	entity     core.Entity
	seen       uint32
	was, is    bodyPose
	offX, offY float64
	way        [bodyWayMax]bodyPlace // newest first
	kept       int
}

// bodyShown is a body at the frame's moment
type bodyShown struct {
	look                          *visual.BodyLook
	bodyPose                              // its core's
	midX, midY                    float64 // its core from its header, in cells
	nose, tail, girth             float64 // its hull's reach in columns
	lampA, lampB                  float64 // the way to the lamp along its flight and across
	cruise                        float64 // cells a second
	rim, core, light, shade, tint bodyRGB
	tinted, alpha                 float64
	mark                          rune
	markColor                     color.RGB
	markAttr                      terminal.Attr
}

// bodyPainter renders the bodies of visual.BodyLooks in truecolor. The way each one
// flew lives here, as nothing in the simulation reads it: a body whose clock went
// back, or that stands where no flight took it, starts its wake over.
type bodyPainter struct {
	gameCtx *engine.GameContext
	flights []bodyFlight
	frame   uint32

	// The cells about the body being drawn, w across and h down from x0, y0: the
	// light its wake leaves on each one's samples, and whether it leaves any
	x0, y0, w, h int
	wake         []float32
	lit          []bool
}

// begin opens a frame, and end forgets the bodies it did not draw
func (p *bodyPainter) begin() { p.frame++ }

func (p *bodyPainter) end() {
	p.flights = slices.DeleteFunc(p.flights, func(f bodyFlight) bool { return f.seen != p.frame })
}

// draw lays a body over what is drawn: its glow and its wake as light, under which a
// glyph stays, then its hull and the glyph in its core. A hit's flash or rage takes
// the hull toward tint, and a lifetime's end puts it out.
func (p *bodyPainter) draw(ctx *render.RenderContext, buf *render.RenderBuffer, header core.Entity, b *component.BehaviorComponent, proto *component.BehaviorPrototype, tint color.RGB, tinted bool) {
	world := p.gameCtx.World
	kinetic, ok := world.Components.Kinetic.GetPtr(header)
	if !ok {
		return
	}
	tall := ctx.CellAspect.Circular(1)
	clock := world.Resources.Time
	look, foot := &proto.Look, proto.Footprint
	body := &visual.BodyLooks[look.Body]
	f := p.fly(header, kinetic, body.Wake, clock.GameElapsed(), clock.DeltaTime, tall)

	since, _ := sinceTick(*ctx, clock)
	share := 1.0
	if clock.DeltaTime > 0 {
		share = float64(since) / float64(clock.DeltaTime)
	}
	side := min(float64(foot.Width), float64(foot.Height)*tall)
	mark := &look.Frames[b.PatternIndex%len(look.Frames)][foot.Height/2*foot.Width+foot.Width/2]
	s := bodyShown{
		look:   body,
		midX:   float64(foot.Width)/2 - float64(foot.HeaderX) - vmath.CellCenter,
		midY:   float64(foot.Height)/2 - float64(foot.HeaderY) - vmath.CellCenter,
		cruise: max(proto.Homing.BaseSpeed, 1),
		rim:    bodyRGBOf(look.Fg[visual.BodyRim]), core: bodyRGBOf(look.Fg[visual.BodyCore]),
		light: bodyRGBOf(look.Fg[visual.BodyLight]), shade: bodyRGBOf(look.Bg[visual.BodyShade]),
		alpha: 1,
		mark:  mark.Rune, markColor: look.Fg[visual.BodyMark], markAttr: mark.Attr,
	}
	s.nose, s.tail, s.girth = s.look.Nose*side, s.look.Tail*side, s.look.Girth*side
	s.bodyPose = f.poseAt(share)
	s.x, s.y = s.x+s.midX, s.y+s.midY
	s.lampA, s.lampB = s.axes(visual.BodyLamp[0], visual.BodyLamp[1])
	if tinted {
		s.tint, s.tinted = bodyRGBOf(tint), visual.BodyTint
	}
	if timer, ok := world.Components.Timer.GetPtr(header); ok {
		if end := timer.Slots[component.TimerDeadline]; end.Duration > 0 {
			s.alpha = vmath.Clamp(float64(end.Remaining-since)/float64(visual.BodyFade), 0, 1)
		}
	}

	if s.alpha > 0 && p.open(ctx, &s, f, tall) {
		p.layWake(&s, f, tall)
		p.paint(ctx, buf, &s, tall)
	}
}

// fly takes a body's way on to now, the tick the frame follows; one unseen for as long
// as its wake lasts starts it over
func (p *bodyPainter) fly(e core.Entity, k *component.KineticComponent, wake, now, dt time.Duration, tall float64) *bodyFlight {
	i := 0
	for i < len(p.flights) && p.flights[i].entity != e {
		i++
	}
	if i == len(p.flights) {
		p.flights = append(p.flights, bodyFlight{entity: e, is: bodyPose{noseX: 1}})
	}
	f := &p.flights[i]
	f.seen = p.frame
	gap := now - f.is.at
	if f.kept > 0 && gap == 0 {
		return f
	}

	flown := vmath.Magnitude(k.PreciseX-f.offX-f.is.x, k.PreciseY-f.offY-f.is.y)
	if f.kept > 0 && (gap < 0 || gap > wake || flown > visual.BodyJump*max(gap.Seconds(), dt.Seconds())) {
		f.kept = 0
	}
	settle, turn := 1.0, 1.0
	if f.kept > 0 {
		settle -= vmath.DecayDt(1/visual.BodySettle.Seconds(), gap.Seconds())
		turn -= vmath.DecayDt(1/visual.BodyTurn.Seconds(), gap.Seconds())
	}
	cellX, cellY := vmath.PointAt(k.PreciseX, k.PreciseY).Center()
	f.offX = vmath.Lerp(f.offX, k.PreciseX-cellX, settle)
	f.offY = vmath.Lerp(f.offY, k.PreciseY-cellY, settle)

	f.was = f.is
	f.is.bodyPlace = bodyPlace{k.PreciseX - f.offX, k.PreciseY - f.offY, now}
	if vx, vy := vmath.Normalize2D(k.VelX, k.VelY*tall); vx != 0 || vy != 0 {
		f.is.turn(vx, vy, turn)
	}
	if f.kept == 0 || gap != dt {
		// The tick before went undrawn, and the body came from there the way it flies
		f.was = f.is
		f.was.x, f.was.y, f.was.at = f.is.x-k.VelX*dt.Seconds(), f.is.y-k.VelY*dt.Seconds(), now-dt
	}
	if f.kept == 0 || vmath.Magnitude(f.is.x-f.way[0].x, (f.is.y-f.way[0].y)*tall) >= visual.BodyStep {
		copy(f.way[1:], f.way[:])
		f.way[0], f.kept = f.is.bodyPlace, min(f.kept+1, bodyWayMax)
	}
	return f
}

// turn takes the nose a share of the way to x, y, and straight there from its opposite
func (o *bodyPose) turn(x, y, share float64) {
	if nx, ny := vmath.Normalize2D(vmath.Lerp(o.noseX, x, share), vmath.Lerp(o.noseY, y, share)); nx != 0 || ny != 0 {
		x, y = nx, ny
	}
	o.noseX, o.noseY = x, y
}

// poseAt is the body a share of the way from the tick before to the last
func (f *bodyFlight) poseAt(share float64) bodyPose {
	o := f.was
	o.x, o.y = vmath.Lerp(o.x, f.is.x, share), vmath.Lerp(o.y, f.is.y, share)
	o.at += time.Duration(share * float64(f.is.at-o.at))
	o.turn(f.is.noseX, f.is.noseY, share)
	return o
}

// open bounds the cells a body and its light may reach on the visible map, clear of
// any wake, and is false where there is none
func (p *bodyPainter) open(ctx *render.RenderContext, s *bodyShown, f *bodyFlight, tall float64) bool {
	loX, hiX, loY, hiY := s.x, s.x, s.y, s.y
	for i := range f.way[:f.kept] {
		x, y := f.way[i].x+s.midX, f.way[i].y+s.midY
		loX, hiX, loY, hiY = min(loX, x), max(hiX, x), min(loY, y), max(hiY, y)
	}
	reach := s.reach()
	from, to := vmath.PointAt(loX-reach, loY-reach/tall), vmath.PointAt(hiX+reach, hiY+reach/tall)
	minX, minY, maxX, maxY := ctx.VisibleMapBounds()
	p.x0, p.y0 = max(from.X, minX), max(from.Y, minY)
	p.w, p.h = min(to.X, maxX)-p.x0+1, min(to.Y, maxY)-p.y0+1
	if p.w <= 0 || p.h <= 0 {
		return false
	}
	p.wake, p.lit = resized(p.wake, p.w*p.h*bodySamples), resized(p.lit, p.w*p.h)
	clear(p.wake)
	clear(p.lit)
	return true
}

// layWake lights the samples along the way the body flew, stretch by stretch: whole
// under the hull, then thinning and going out by how long ago the hull's end passed,
// so a wake is as long as the body is fast
func (p *bodyPainter) layWake(s *bodyShown, f *bodyFlight, tall float64) {
	from, hull, passed := s.bodyPlace, s.tail*s.look.Whole, time.Duration(0)
	age := func(at time.Duration) float64 {
		if hull > 0 {
			return 0
		}
		return max((passed-at).Seconds()/s.look.Wake.Seconds(), 0)
	}
	for _, to := range f.way[:f.kept] {
		if to.at >= s.at {
			continue // not flown yet at the frame's moment
		}
		to.x, to.y = to.x+s.midX, to.y+s.midY
		if hull > 0 {
			length := vmath.Magnitude(to.x-from.x, (to.y-from.y)*tall)
			if hull -= length; hull <= 0 {
				passed = to.at + time.Duration(-hull/length*float64(from.at-to.at))
			}
		}
		if age(from.at) >= 1 {
			return
		}
		p.layStretch(s, from, to, age(from.at), age(to.at), tall)
		from = to
	}
}

// layStretch lights the samples about the way between two places by how fast the body
// went there, ages being how far into its going out the wake is at each: the brighter
// light stands where stretches overlap
func (p *bodyPainter) layStretch(s *bodyShown, a, b bodyPlace, ageA, ageB, tall float64) {
	pace := vmath.Magnitude(b.x-a.x, b.y-a.y) / (a.at - b.at).Seconds() / s.cruise
	left := func(age float64) (light, wide float64) {
		k := max(1-age, 0)
		flare := k * k * k * k
		k *= math.Sqrt(k)
		bright := (visual.BodyWakeIdle + visual.BodyWakePace*pace) * vmath.Lerp(visual.BodyWakeEmber, 1, flare*flare)
		return k * bright, vmath.Lerp(s.look.WakeThin, s.look.WakeWide, k)
	}
	lightA, wideA := left(ageA)
	lightB, wideB := left(ageB)
	dx, dy := b.x-a.x, (b.y-a.y)*tall
	span := max(dx*dx+dy*dy, 1e-12)
	// near is the squared distance of a point off a to the way, and how far along it
	near := func(px, py float64) (off2, along float64) {
		along = min(max((px*dx+py*dy)/span, 0), 1)
		ex, ey := px-along*dx, py-along*dy
		return ex*ex + ey*ey, along
	}
	reach := wideA + vmath.Magnitude(0.5, tall/2) // of a cell's middle the light may touch
	from := vmath.PointAt(min(a.x, b.x)-wideA, min(a.y, b.y)-wideA/tall)
	to := vmath.PointAt(max(a.x, b.x)+wideA, max(a.y, b.y)+wideA/tall)
	for cy := max(from.Y, p.y0); cy <= min(to.Y, p.y0+p.h-1); cy++ {
		for cx := max(from.X, p.x0); cx <= min(to.X, p.x0+p.w-1); cx++ {
			off2, _ := near(float64(cx)+vmath.CellCenter-a.x, (float64(cy)+vmath.CellCenter-a.y)*tall)
			if off2 > reach*reach {
				continue
			}
			cell := (cy-p.y0)*p.w + cx - p.x0
			samples := p.wake[cell*bodySamples:][:bodySamples]
			for i := range samples {
				off2, along := near(bodySampleAt(cx, cy, i, a.x, a.y, tall))
				wide := vmath.Lerp(wideA, wideB, along)
				if fall := 1 - off2/(wide*wide); fall > 0 {
					samples[i] = max(samples[i], float32(vmath.Lerp(lightA, lightB, along)*fall*fall))
					p.lit[cell] = true
				}
			}
		}
	}
}

// bodySampleAt is where a cell's sample lies from a point of the map, in columns
func bodySampleAt(cx, cy, i int, x, y, tall float64) (dx, dy float64) {
	return float64(cx) + (float64(i%bodyCols)+0.5)/bodyCols - x, (float64(cy) + (float64(i/bodyCols)+0.5)/bodyRows - y) * tall
}

// paint writes the cells the body and its light reach
func (p *bodyPainter) paint(ctx *render.RenderContext, buf *render.RenderBuffer, s *bodyShown, tall float64) {
	toX, toY := ctx.GameXOffset+ctx.MapOffsetX-ctx.CameraX, ctx.GameYOffset+ctx.MapOffsetY-ctx.CameraY
	mark := vmath.PointAt(s.x, s.y)
	corner, reach := vmath.Magnitude(0.5, tall/2), s.reach()
	for cy := p.y0; cy < p.y0+p.h; cy++ {
		for cx := p.x0; cx < p.x0+p.w; cx++ {
			cell := (cy-p.y0)*p.w + cx - p.x0
			dx, dy := float64(cx)+vmath.CellCenter-s.x, (float64(cy)+vmath.CellCenter-s.y)*tall
			if !p.lit[cell] && dx*dx+dy*dy > reach*reach {
				continue
			}
			along, across := s.axes(dx, dy)
			near := along > -s.tail-corner && along < s.nose+corner && math.Abs(across) < s.girth+corner
			glow := max(1-vmath.Magnitude(dx, dy-visual.BodyGlowDrop)/s.look.Glow, 0)
			glow *= glow * s.look.GlowAlpha * s.alpha
			if !near && !p.lit[cell] && glow < 0.01 {
				continue
			}
			x, y := cx+toX, cy+toY
			under := bodyRGBOf(buf.BackgroundAt(x, y, visual.RgbBackground)).screen(s.light, glow)
			if !near && !p.lit[cell] {
				buf.SetBgOnly(x, y, under.rgb())
				continue
			}
			var samples [bodySamples]bodyRGB
			covered := 0.0
			for i := range samples {
				samples[i] = under
				if light := min(float64(p.wake[cell*bodySamples+i]), 1); light > 0 {
					samples[i] = under.screen(s.light.mix(s.rim, light*light*visual.BodyWakeRim), light*s.alpha)
				}
				if near {
					hull, cover := s.hullAt(bodySampleAt(cx, cy, i, s.x, s.y, tall))
					samples[i] = samples[i].mix(hull, cover*s.alpha)
					covered += cover / bodySamples
				}
			}
			p.put(buf, x, y, s, under, &samples, covered, cx == mark.X && cy == mark.Y)
		}
	}
}

// reach is how far from its core the body shows, but for its wake
func (s *bodyShown) reach() float64 {
	return max(s.look.Glow+visual.BodyGlowDrop, s.nose, s.tail)
}

// axes is a point off the core on screen as the body lies: ahead along its flight, and
// to its side
func (s *bodyShown) axes(dx, dy float64) (along, across float64) {
	return dx*s.noseX + dy*s.noseY, dy*s.noseX - dx*s.noseY
}

// hullAt is the hull's color at a point off its core, and how much of the sample there
// it covers: a body of revolution, an ellipse ahead of its core and a taper behind it
// that thins into the wake, shaded under visual.BodyLamp, its core burning through
func (s *bodyShown) hullAt(dx, dy float64) (bodyRGB, float64) {
	along, across := s.axes(dx, dy)
	if along <= -s.tail || along > s.nose+1 || math.Abs(across) > s.girth+1 {
		return bodyRGB{}, 0
	}
	// How far the point lies out of the outline, and which way the surface faces there:
	// along the flight, across it and up out of the screen
	var out, faceA, faceB, faceUp float64
	if along >= 0 {
		blunt := s.girth / s.nose
		ahead := along * blunt / s.girth
		out = vmath.Magnitude(along*blunt, across) - s.girth
		faceA, faceB = ahead*blunt, across/s.girth
		faceUp = math.Sqrt(max(1-ahead*ahead-faceB*faceB, 0))
	} else {
		bend := -along / s.tail * math.Pi / 2
		wide, slope := s.girth*vmath.Cos(bend), s.girth/s.tail*math.Pi/2*vmath.Sin(bend)
		out = (math.Abs(across) - wide) / math.Sqrt(1+slope*slope)
		faceA, faceB = -slope, across/max(wide, 1e-6)
		faceUp = math.Sqrt(max(1-faceB*faceB, 0))
	}
	cover := vmath.Clamp(0.5-out*bodyCols, 0, 1) * vmath.Smoothstep(-s.tail, -s.look.Whole*s.tail, along)
	if cover == 0 {
		return bodyRGB{}, 0
	}
	lit := max(faceA*s.lampA+faceB*s.lampB+faceUp*visual.BodyLamp[2], 0) / max(math.Sqrt(faceA*faceA+faceB*faceB+faceUp*faceUp), 1e-6)

	fore := vmath.Smoothstep(-s.tail, s.nose, along)
	c := s.shade.mix(s.light, min(visual.BodyAmbient+lit*(1-visual.BodyAft*(1-fore)), 1))
	c = c.mix(s.rim, vmath.Smoothstep(visual.BodyCrest, 1, lit)*fore)
	c = c.mix(s.core, vmath.Smoothstep(s.look.Core, s.look.Core*visual.BodyCoreWhole, vmath.Magnitude(dx, dy)))
	return c.mix(s.tint, s.tinted), cover
}

// put shows a cell's samples: the body's glyph on their mean where it stands, a glyph
// the hull does not cover on half the light, else the block glyph and colors nearest
// them. under is the cell without the body.
func (p *bodyPainter) put(buf *render.RenderBuffer, x, y int, s *bodyShown, under bodyRGB, samples *[bodySamples]bodyRGB, covered float64, mark bool) {
	var sum bodyRGB
	for i := range samples {
		sum[0], sum[1], sum[2] = sum[0]+samples[i][0], sum[1]+samples[i][1], sum[2]+samples[i][2]
	}
	mean := bodyRGB{sum[0] / bodySamples, sum[1] / bodySamples, sum[2] / bodySamples}
	stands := buf.CellAt(x, y).Rune
	switch {
	case mark && s.mark != 0:
		// The core stays behind it as it crosses the hull from cell to cell
		bg := mean.mix(s.core.mix(s.tint, s.tinted), 0.5*s.alpha).rgb()
		buf.SetWithBg(x, y, ' ', bg, bg)
		buf.SetFgOnly(x, y, s.mark, s.markColor, s.markAttr)
		return
	case covered < visual.BodyOwns && stands != 0 && stands != ' ':
		buf.SetBgOnly(x, y, under.mix(mean, visual.BodyOverText).rgb())
		return
	}
	glyph, fore, back := bodyFit(samples, &sum)
	switch fg, bg := fore.rgb(), back.rgb(); {
	case glyph != ' ' && !halfAlike(fg, bg):
		buf.SetWithBg(x, y, glyph, fg, bg)
	case covered < visual.BodyOwns:
		buf.SetBgOnly(x, y, mean.rgb())
	default:
		buf.SetWithBg(x, y, ' ', mean.rgb(), mean.rgb())
	}
}

// bodyFit is the glyph of bodySplits and the two colors that show a cell's samples
// with the least squared error, each color its side's mean. A space is their one mean,
// where no split takes away half its error: a light too thin for any of them would
// else jump from one side of its cell to the other as it moves.
func bodyFit(samples *[bodySamples]bodyRGB, sum *bodyRGB) (glyph rune, fore, back bodyRGB) {
	square := func(c *bodyRGB, n float32) float32 { return (c[0]*c[0] + c[1]*c[1] + c[2]*c[2]) / n }
	whole := float32(0)
	for i := range samples {
		whole += square(&samples[i], 1)
	}
	glyph, best := ' ', (whole+square(sum, bodySamples))/2
	for i := range bodySplits {
		split := &bodySplits[i]
		var f bodyRGB
		for set := split.fg; set != 0; set &= set - 1 {
			at := &samples[bits.TrailingZeros8(set)]
			f[0], f[1], f[2] = f[0]+at[0], f[1]+at[1], f[2]+at[2]
		}
		b := bodyRGB{sum[0] - f[0], sum[1] - f[1], sum[2] - f[2]}
		n := float32(bits.OnesCount8(split.fg))
		m := bodySamples - n
		if kept := square(&f, n) + square(&b, m); kept > best {
			glyph, best = split.r, kept
			fore, back = bodyRGB{f[0] / n, f[1] / n, f[2] / n}, bodyRGB{b[0] / m, b[1] / m, b[2] / m}
		}
	}
	return glyph, fore, back
}
