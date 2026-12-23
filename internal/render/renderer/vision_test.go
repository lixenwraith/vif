package renderer

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/lixenwraith/ascimage"
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// oneImage serves one image under every name
type oneImage []byte

func (f oneImage) Open(string, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f)), nil
}

// checks is a square image of cells checked in two bright colors, two samples to each
// quadrant glyph's half, so a fitted cell carries a glyph
func checks(t *testing.T) oneImage {
	t.Helper()
	img := &ascimage.DualModeImage{Width: 48, Height: 24, RenderMode: ascimage.ModeQuadrant}
	for range img.Width * img.Height {
		img.Cells = append(img.Cells, ascimage.DualCell{Rune: '▌', TrueFg: color.PaleGold, TrueBg: color.LightBlue})
	}
	var file bytes.Buffer
	if err := ascimage.WriteDualMode(&file, img); err != nil {
		t.Fatal(err)
	}
	return file.Bytes()
}

// visionAt is a vision standing on a map of width by height in true color, and the
// buffer its renderers draw it on elapsed into its opening, hold and burning, a second
// each, over whatever between draws
func visionAt(t *testing.T, v component.VisionComponent, width, height int) func(elapsed time.Duration, between func(*render.RenderBuffer)) *render.RenderBuffer {
	t.Helper()
	w := engine.NewWorld()
	game := engine.NewGameContextWithClock(w, width, height, engine.NewManualClock())
	cfg := w.Resources.Config
	cfg.ColorMode = terminal.ColorModeTrueColor
	cfg.MapWidth, cfg.MapHeight, cfg.ViewportWidth, cfg.ViewportHeight = width, height, width, height
	w.Resources.Files = &engine.FileResource{Provider: checks(t)}
	v.Path, v.In, v.Hold, v.Out = "checks.aimg", time.Second, time.Second, time.Second
	e := w.CreateEntity(core.DomainPlayer)
	w.Components.Vision.SetComponent(e, v)
	under, over := NewVisionRenderer(game), NewVisionLiftRenderer(game)
	return func(elapsed time.Duration, between func(*render.RenderBuffer)) *render.RenderBuffer {
		var timer component.TimerComponent
		timer.Slots[component.TimerLifetime] = component.Countdown{Remaining: 3*time.Second - elapsed, Duration: 3 * time.Second}
		w.Components.Timer.SetComponent(e, timer)
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, width, height)
		ctx := render.RenderContext{MapWidth: width, MapHeight: height, ViewportWidth: width, ViewportHeight: height, CellAspect: cfg.CellAspect}
		under.Render(ctx, buf)
		if between != nil {
			between(buf)
		}
		over.Render(ctx, buf)
		return buf
	}
}

// TestAVisionOpensStandsAndBurnsAwayNeverDarkeningTheGround: a vision opens from its
// middle out, stands without a cell changing and burns away to the bare ground, and no
// cell of it is ever darker than the ground it lies on, its image being brighter
func TestAVisionOpensStandsAndBurnsAwayNeverDarkeningTheGround(t *testing.T) {
	const width, height = 100, 40
	at := visionAt(t, component.VisionComponent{X: 50, Y: 20, Tint: color.Gold}, width, height)
	drawn := func(buf *render.RenderBuffer) (cells []terminal.Cell, reach int) {
		ground := color.Luma(visual.RgbBackground)
		for y := range height {
			for x := range width {
				cell := buf.CellAt(x, y)
				if cells = append(cells, cell); cell == (terminal.Cell{}) {
					continue
				}
				reach = max(reach, x-50)
				if color.Luma(cell.Bg) < ground || cell.Rune != 0 && color.Luma(cell.Fg) < ground {
					t.Fatalf("the cell at (%d,%d) is %+v, darker than the ground's %v", x, y, cell, visual.RgbBackground)
				}
			}
		}
		return cells, reach
	}
	widest := 0
	for elapsed := 50 * time.Millisecond; elapsed < time.Second; elapsed += 50 * time.Millisecond {
		_, reach := drawn(at(elapsed, nil))
		if want := int(float64(elapsed) / float64(time.Second) * 38); reach < widest || reach < want-2 || reach > want+2 {
			t.Fatalf("%v into its second of opening the vision reaches %d columns, want about %d", elapsed, reach, want)
		}
		widest = reach
	}
	stands, _ := drawn(at(1500*time.Millisecond, nil))
	for _, elapsed := range []time.Duration{1600 * time.Millisecond, 1999 * time.Millisecond} {
		again, _ := drawn(at(elapsed, nil))
		for i := range stands {
			if stands[i] != again[i] {
				t.Fatalf("the standing vision changes its cell at (%d,%d) from %+v to %+v", i%width, i/width, stands[i], again[i])
			}
		}
	}
	for elapsed := 2050 * time.Millisecond; elapsed < 3*time.Second; elapsed += 50 * time.Millisecond {
		drawn(at(elapsed, nil))
	}
	if left, reach := drawn(at(3*time.Second, nil)); reach != 0 || left[20*width+50] != (terminal.Cell{}) {
		t.Fatalf("burnt away, the vision still reaches %d columns", reach)
	}
}

// TestAVisionsCircleKeepsClearOfTheViewsEdge: a vision whose request names no radius
// takes the largest circle about its cell that leaves every edge of the view a margin,
// whatever the view's shape and wherever its cell stands, and one that names a radius
// past the view is cut to the map
func TestAVisionsCircleKeepsClearOfTheViewsEdge(t *testing.T) {
	for _, c := range []struct{ width, height, x, y, radius int }{
		{120, 36, 60, 18, 0}, {77, 20, 38, 10, 0}, {40, 60, 20, 30, 0}, {120, 36, 20, 12, 0}, {60, 20, 30, 10, 500},
	} {
		buf := visionAt(t, component.VisionComponent{X: c.x, Y: c.y, Radius: float64(c.radius)}, c.width, c.height)(1500*time.Millisecond, nil)
		minX, minY, maxX, maxY := c.width, c.height, -1, -1
		for y := range c.height {
			for x := range c.width {
				if buf.CellAt(x, y) != (terminal.Cell{}) {
					minX, minY, maxX, maxY = min(minX, x), min(minY, y), max(maxX, x), max(maxY, y)
				}
			}
		}
		// The room about the cell in columns, a row counting two
		room := min(minX, c.width-1-maxX, 2*minY, 2*(c.height-1-maxY))
		if c.radius == 0 && (room < 2 || room > 3) {
			t.Errorf("about (%d,%d) of a %dx%d view the vision draws columns %d to %d and rows %d to %d, %d clear of the nearest edge, want two or three",
				c.x, c.y, c.width, c.height, minX, maxX, minY, maxY, room)
		}
		if c.radius != 0 && room != 0 {
			t.Errorf("a vision of %d columns leaves %d clear in a %dx%d view, want it filled", c.radius, room, c.width, c.height)
		}
	}
}

// TestNoFieldVeilsAVisionAndWhatStandsOnItStays: a field drawn over a vision, whose
// light a fitted cell's glyph would not take, leaves its cells as they were, and a
// body's glyph drawn on it stays, the image behind it
func TestNoFieldVeilsAVisionAndWhatStandsOnItStays(t *testing.T) {
	at := visionAt(t, component.VisionComponent{X: 50, Y: 20}, 100, 40)
	clean := at(1500*time.Millisecond, nil)
	if clean.CellAt(50, 20).Rune == 0 {
		t.Fatal("the image fits no glyph, so this proves nothing")
	}
	buf := at(1500*time.Millisecond, func(buf *render.RenderBuffer) {
		buf.SetWriteMask(visual.MaskComposite)
		buf.SetFgOnly(52, 20, '@', color.White, terminal.AttrNone)
		buf.SetWriteMask(visual.MaskField)
		for x := 40; x < 60; x++ {
			buf.SetBgScreen(x, 20, color.Red, visual.RgbBackground, 0.5)
		}
	})
	for x := 40; x < 60; x++ {
		if got, want := buf.CellAt(x, 20), clean.CellAt(x, 20); x != 52 && got != want {
			t.Fatalf("a field over the vision leaves column %d %+v, want %+v", x, got, want)
		}
	}
	if body := buf.CellAt(52, 20); body.Rune != '@' || body.Bg == visual.RgbBackground {
		t.Fatalf("a body on the vision draws %+v, want its glyph over the image", body)
	}
}

// TestADropAndAFireballStandOnAVision: neither is a field, so the image drawn again over
// the fields leaves every cell of a drop's halo and letter and of a fireball as it was
func TestADropAndAFireballStandOnAVision(t *testing.T) {
	const width, height = 100, 40
	w := engine.NewWorld()
	game := engine.NewGameContextWithClock(w, width, height, engine.NewManualClock())
	cfg := w.Resources.Config
	cfg.ColorMode = terminal.ColorModeTrueColor
	cfg.MapWidth, cfg.MapHeight, cfg.ViewportWidth, cfg.ViewportHeight = width, height, width, height
	drop := w.CreateEntity(core.DomainPlayer)
	w.Positions.SetPosition(drop, component.PositionComponent{X: 60, Y: 18})
	w.Components.Loot.SetComponent(drop, component.LootComponent{Look: visual.LootVisuals[component.LootRod]})
	w.Components.Shield.SetComponent(drop, component.ShieldComponent{Active: true, Type: component.ShieldTypeLoot, Radius: parameter.LootShieldRadius})
	w.Resources.Transient.ExplosionBacking[0] = engine.ExplosionCenter{X: 40, Y: 20, Radius: 10, Intensity: 1,
		Age: int64(parameter.FireballDuration / 3), DurNano: int64(parameter.FireballDuration), Type: event.ExplosionTypeFireball, Color: color.Red, Glow: color.Red}
	w.Resources.Transient.ExplosionCount = 1
	ctx := render.RenderContext{MapWidth: width, MapHeight: height, ViewportWidth: width, ViewportHeight: height, CellAspect: cfg.CellAspect}

	at := visionAt(t, component.VisionComponent{X: 50, Y: 20}, width, height)
	clean, drawn, lit := at(1500*time.Millisecond, nil), [height][width]terminal.Cell{}, 0
	buf := at(1500*time.Millisecond, func(buf *render.RenderBuffer) {
		NewExplosionRenderer(game).Render(ctx, buf)
		NewShieldRenderer(game).Render(ctx, buf)
		for y := range height {
			for x := range width {
				if drawn[y][x] = buf.CellAt(x, y); drawn[y][x] != clean.CellAt(x, y) {
					lit++
				}
			}
		}
	})
	if lit == 0 || drawn[18][60].Rune != visual.LootVisuals[component.LootRod].Rune {
		t.Fatalf("the drop and the fireball changed %d cells, the drop's to %q, so this proves nothing", lit, drawn[18][60].Rune)
	}
	for y := range height {
		for x := range width {
			if got := buf.CellAt(x, y); got != drawn[y][x] {
				t.Fatalf("the vision drawn again leaves (%d, %d) %+v, want what stood on it, %+v", x, y, got, drawn[y][x])
			}
		}
	}
}

// TestABoostsAirVeilsNoVision: a boost's air is a field's light, so the image drawn again
// over the fields leaves no cell of it lit behind its glyph alone, whichever kind burns
func TestABoostsAirVeilsNoVision(t *testing.T) {
	const width, height = 100, 40
	for _, kind := range []component.BoostKind{component.BoostGale, component.BoostBlade, component.BoostGuard, component.BoostQuad, component.BoostChain} {
		game, cursors := peerWorld(t, 1)
		w := game.World
		cfg := w.Resources.Config
		cfg.ColorMode = terminal.ColorModeTrueColor
		cfg.MapWidth, cfg.MapHeight, cfg.ViewportWidth, cfg.ViewportHeight = width, height, width, height
		w.Positions.Resize(width, height)
		w.Positions.SetPosition(cursors[0], component.PositionComponent{X: 50, Y: 20})
		var lit component.BoostComponent
		lit.Total[kind] = component.BoostSpecs[kind].Duration
		lit.Remaining[kind] = lit.Total[kind] / 2
		w.Components.Boost.SetComponent(cursors[0], lit)

		at := visionAt(t, component.VisionComponent{X: 50, Y: 20}, width, height)
		clean := at(1500*time.Millisecond, nil)
		buf := at(1500*time.Millisecond, func(buf *render.RenderBuffer) { NewBoostRenderer(game).Render(peerContext(game), buf) })
		for y := range height {
			for x := range width {
				if was, got := clean.CellAt(x, y), buf.CellAt(x, y); was.Rune != 0 && was.Rune == got.Rune && was.Fg == got.Fg && was.Bg != got.Bg {
					t.Fatalf("a %s lights the image at (%d, %d) behind its glyph, %v for %v", component.BoostSpecs[kind].Name, x, y, got.Bg, was.Bg)
				}
			}
		}
	}
}

// TestABlastShowsOnAVisionAsOnBareGround: in 256 colors a blast leaves a cell that holds
// a glyph, which an image's blocks are no letter to be
func TestABlastShowsOnAVisionAsOnBareGround(t *testing.T) {
	const width, height = 100, 40
	for _, console := range []bool{false, true} {
		var lit [2]int
		for on := range lit {
			w := engine.NewWorld()
			game := engine.NewGameContextWithClock(w, width, height, engine.NewManualClock())
			cfg := w.Resources.Config
			cfg.ColorMode, cfg.TextConsole = terminal.ColorMode256, console
			cfg.MapWidth, cfg.MapHeight, cfg.ViewportWidth, cfg.ViewportHeight = width, height, width, height
			w.Resources.Files = &engine.FileResource{Provider: checks(t)}
			if on == 1 {
				e := w.CreateEntity(core.DomainPlayer)
				w.Components.Vision.SetComponent(e, component.VisionComponent{X: 50, Y: 20, Path: "checks.aimg", Hold: time.Minute})
				var timer component.TimerComponent
				timer.Slots[component.TimerLifetime] = component.Countdown{Remaining: 30 * time.Second, Duration: time.Minute}
				w.Components.Timer.SetComponent(e, timer)
			}
			ctx := render.RenderContext{MapWidth: width, MapHeight: height, ViewportWidth: width, ViewportHeight: height, CellAspect: cfg.CellAspect}
			bare, blown := render.NewRenderBuffer(terminal.ColorMode256, width, height), render.NewRenderBuffer(terminal.ColorMode256, width, height)
			NewVisionRenderer(game).Render(ctx, bare)
			NewVisionRenderer(game).Render(ctx, blown)
			w.Resources.Transient.ExplosionBacking[0] = engine.ExplosionCenter{X: 50, Y: 20, Radius: 10, Intensity: 1,
				Age: int64(parameter.FireballDuration / 3), DurNano: int64(parameter.FireballDuration), Type: event.ExplosionTypeFireball, Color: color.Red, Glow: color.Red}
			w.Resources.Transient.ExplosionCount = 1
			NewExplosionRenderer(game).Render(ctx, blown)
			for y := range height {
				for x := range width {
					if bare.CellAt(x, y) != blown.CellAt(x, y) {
						lit[on]++
					}
				}
			}
		}
		if lit[0] == 0 || lit[1] != lit[0] {
			t.Fatalf("console %v: a fireball shows on %d cells of bare ground and %d of an image, want as many", console, lit[0], lit[1])
		}
	}
}

// TestARayCrossesAVisionWhole: a ray lights a cell's background, so an image's cell goes
// to one tone under it rather than keep its glyph's color across it
func TestARayCrossesAVisionWhole(t *testing.T) {
	buf := visionAt(t, component.VisionComponent{X: 50, Y: 20}, 100, 40)(1500*time.Millisecond, nil)
	if !buf.GroundBlock(50, 20) {
		t.Fatal("the image fits no glyph, so this proves nothing")
	}
	rayCellTrueColor(buf, 50, 20, 1, visual.RgbRayPositive, 0)
	if cell := buf.CellAt(50, 20); cell.Rune != 0 || color.Luma(cell.Bg) < color.Luma(visual.RgbRayPositive) {
		t.Fatalf("a ray over the image draws %+v, want the ray alone", cell)
	}
}
