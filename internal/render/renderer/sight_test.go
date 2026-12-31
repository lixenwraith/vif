package renderer

import (
	"testing"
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

// sightFrame draws a frame of a map full of x, an effect's * at (17, 5), under the
// sight renderer, the cursor and the light it carries at (x, 5) at the moment at
func sightFrame(game *engine.GameContext, r *SightRenderer, x int, at time.Duration) *render.RenderBuffer {
	config, view := game.World.Resources.Config, game.World.Resources.View
	var passed time.Duration
	if now := engine.SimEpoch.Add(at).UnixNano(); r.last != 0 {
		passed = time.Duration(now - r.last)
	}
	view.Light.Carry(game.World, view.Sight, vmath.Point{X: x, Y: 5}, true, passed)
	buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, config.MapWidth, config.MapHeight)
	for y := range config.MapHeight {
		for x := range config.MapWidth {
			buf.SetFgOnly(x, y, 'x', color.RGB{R: 200}, terminal.AttrNone)
		}
	}
	buf.SetWriteMask(visual.MaskTransient)
	buf.SetFgOnly(17, 5, '*', color.RGB{G: 200}, terminal.AttrNone)
	r.Render(render.RenderContext{GameTime: engine.SimEpoch.Add(at), CursorX: x, CursorY: 5, CursorValid: true,
		MapWidth: config.MapWidth, MapHeight: config.MapHeight, ViewportWidth: config.MapWidth,
		ViewportHeight: config.MapHeight, CellAspect: 0.5}, buf)
	return buf
}

// TestADarkMapShowsWhatTheCursorsLightFallsOn: on a dark map a cell shows where the
// light the cursor carries falls, all round it, over ground the dimmer the further
// out; a wall in the way is lit, and the cell past it and one out of reach are dark,
// where an effect still shows as drawn.
func TestADarkMapShowsWhatTheCursorsLightFallsOn(t *testing.T) {
	w, game := glyphWorld()
	w.Resources.View.Sight.Dark = true
	wall := w.CreateEntity(core.DomainShared)
	w.Positions.SetPosition(wall, component.PositionComponent{X: 14, Y: 5})
	w.Components.Wall.SetComponent(wall, component.WallComponent{BlockMask: component.WallBlockAll})
	r := NewSightRenderer(game)

	buf := sightFrame(game, r, 10, 0)
	for _, c := range []struct {
		x, y int
		lit  bool
	}{{13, 5, true}, {7, 5, true}, {10, 9, true}, {14, 5, true}, {16, 5, false}, {39, 23, false}} {
		if shows := buf.CellAt(c.x, c.y).Rune == 'x'; shows != c.lit {
			t.Errorf("with the cursor at (10, 5), (%d, %d) shows %t, want %t", c.x, c.y, shows, c.lit)
		}
	}
	near, out, hid := buf.CellAt(11, 5).Bg, buf.CellAt(10, 15).Bg, buf.CellAt(16, 5).Bg
	if color.Luma(near) <= color.Luma(out) || color.Luma(out) <= color.Luma(hid) || hid != r.dark[sightTile(16, 5)] {
		t.Errorf("the ground shows %v by the cursor, %v far from it and %v behind the wall: want it dimmer each, the last the dark's", near, out, hid)
	}
	if own := buf.CellAt(17, 5); own.Rune != '*' || own.Fg != (color.RGB{G: 200}) || own.Bg != r.dark[sightTile(17, 5)] {
		t.Errorf("an effect behind the wall shows as %+v, want its glyph as drawn on the dark", own)
	}
}

// TestAGlowingBodyShowsInTheDark: out of the light's reach a body that glows stands
// as drawn, a cell with a background whole and a bare glyph on the dark, where the
// same body not glowing is hidden
func TestAGlowingBodyShowsInTheDark(t *testing.T) {
	for _, glow := range []bool{true, false} {
		w, game := glyphWorld()
		w.Resources.View.Sight.Dark = true
		wall := w.CreateEntity(core.DomainShared)
		w.Positions.SetPosition(wall, component.PositionComponent{X: 8, Y: 5})
		w.Components.Wall.SetComponent(wall, component.WallComponent{BlockMask: component.WallBlockAll})
		teal, navy := color.RGB{G: 160, B: 160}, color.RGB{B: 80}
		look, err := visual.CompileLook(2, 1, visual.LookArt{Bg: []color.RGB{navy}, Color: teal,
			Frames: []visual.LookFrame{{Glyphs: []string{"ab"}}, {Glyphs: []string{"cd"}, Bg: []string{" 0"}}}})
		if err != nil {
			t.Fatal(err)
		}
		wardenAt(w, component.BehaviorPrototype{Name: "warden", Footprint: vmath.Footprint{Width: 2, Height: 1, HeaderX: 1}, HitPoints: 40, Look: look, Glow: glow})
		w.Components.Combat.SetComponent(w.Components.Behavior.Entities()[0], component.CombatComponent{CombatEntityType: component.CombatEntitySwarm, HitPoints: 40})

		config := w.Resources.Config
		ctx := render.RenderContext{GameTime: engine.SimEpoch, CursorX: 3, CursorY: 5, CursorValid: true, MapWidth: config.MapWidth,
			MapHeight: config.MapHeight, ViewportWidth: config.MapWidth, ViewportHeight: config.MapHeight, CellAspect: 0.5}
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, config.MapWidth, config.MapHeight)
		w.Resources.View.Light.Carry(w, w.Resources.View.Sight, vmath.Point{X: 3, Y: 5}, true, 0)
		NewBehaviorRenderer(game).Render(ctx, buf)
		r := NewSightRenderer(game)
		r.Render(ctx, buf)

		bare, filled := buf.CellAt(10, 5), buf.CellAt(11, 5)
		dark := r.dark[sightTile(10, 5)]
		if shows := bare.Rune == 'c' && bare.Fg == teal && bare.Bg == dark && filled.Rune == 'd' && filled.Fg == teal && filled.Bg == navy; shows != glow {
			t.Errorf("glowing %t, behind a wall its cells show %+v and %+v: want them as drawn, the bare glyph on the dark, only where it glows", glow, bare, filled)
		}
	}
}

// TestALightFadesFromACellItLeaves: a light put out leaves what it showed fading,
// dimmer a moment on and dark once SightFade has run, and a dimmed light shows its
// ground dimmer than a whole one.
func TestALightFadesFromACellItLeaves(t *testing.T) {
	w, game := glyphWorld()
	sight := &w.Resources.View.Sight
	sight.Dark = true
	r := NewSightRenderer(game)
	whole := color.Luma(sightFrame(game, r, 10, 0).CellAt(11, 5).Bg)
	sight.Dim = 0.5
	dimmed := color.Luma(sightFrame(game, r, 10, 50*time.Millisecond).CellAt(11, 5).Bg)
	sight.Dim = 1
	fading := color.Luma(sightFrame(game, r, 10, 150*time.Millisecond).CellAt(11, 5).Bg)
	out := sightFrame(game, r, 10, 150*time.Millisecond+visual.SightFade)
	dark := color.Luma(r.dark[sightTile(11, 5)])
	if dimmed >= whole || fading >= dimmed || fading <= dark {
		t.Errorf("the ground by the cursor shows %v whole, %v dimmed by half and %v a moment after the light went out, over a dark of %v: want it dimmer each, the last still lit",
			whole, dimmed, fading, dark)
	}
	if out.CellAt(11, 5).Rune == 'x' || out.CellAt(11, 5).Bg != r.dark[sightTile(11, 5)] {
		t.Errorf("once its fade has run, a light put out shows %+v by the cursor, want the dark", out.CellAt(11, 5))
	}
}

// TestALightDrawsInAndFlowsAheadOfTheWalk: a shrunk light reaches less far; focused,
// it flows ahead of a walking cursor, past its standing reach, leaving a pool round
// it, and back round the cursor once it stands.
func TestALightDrawsInAndFlowsAheadOfTheWalk(t *testing.T) {
	w, game := glyphWorld()
	sight := &w.Resources.View.Sight
	sight.Dark = true
	r := NewSightRenderer(game)
	shows := func(buf *render.RenderBuffer, x, y int) bool { return buf.CellAt(x, y).Rune == 'x' }

	// 26 cells ahead of where the walk will stand, and 8 rows below it, as far
	// again on the screen as 16 cells
	if buf := sightFrame(game, r, 3, 0); !shows(buf, 29, 5) {
		t.Fatal("a whole light shows nothing 26 cells off")
	}
	sight.Shrink, sight.Focus = 0.5, 1
	at := 50 * time.Millisecond
	if buf := sightFrame(game, r, 3, at+visual.SightFade); shows(buf, 29, 5) || !shows(buf, 3, 13) {
		t.Fatalf("a light drawn in by half shows 26 cells off %t and 8 rows below %t, want only the nearer",
			shows(buf, 29, 5), shows(buf, 3, 13))
	}
	at += visual.SightFade
	var buf *render.RenderBuffer
	for x := 4; x <= 9; x++ {
		for range 2 {
			at += 50 * time.Millisecond
			buf = sightFrame(game, r, x, at)
		}
	}
	if !shows(buf, 35, 5) || shows(buf, 9, 13) || !shows(buf, 9, 7) {
		t.Errorf("walking, the light shows 26 cells ahead %t, 8 rows to the side %t and 2 rows to the side %t: want it ahead and round the cursor alone",
			shows(buf, 35, 5), shows(buf, 9, 13), shows(buf, 9, 7))
	}
	for range 60 {
		at += 50 * time.Millisecond
		buf = sightFrame(game, r, 9, at)
	}
	if shows(buf, 35, 5) || !shows(buf, 9, 13) {
		t.Errorf("standing again, the light shows 26 cells ahead %t and 8 rows to the side %t: want it back round the cursor",
			shows(buf, 35, 5), shows(buf, 9, 13))
	}
}

// TestATrailDrawsTheWalkFromWhereItBegan: a trail draws the cells the cursor
// stepped through, its first marked as the start, and a jump begins a new one.
func TestATrailDrawsTheWalkFromWhereItBegan(t *testing.T) {
	w, game := glyphWorld()
	w.Resources.View.Sight.Trail = true
	r := NewSightRenderer(game)
	var buf *render.RenderBuffer
	for i, x := range []int{10, 11, 14} {
		buf = sightFrame(game, r, x, time.Duration(i)*50*time.Millisecond)
	}
	for x, want := range map[int]rune{10: visual.SightStartRune, 12: visual.SightTrailRune, 13: visual.SightTrailRune} {
		if got := buf.CellAt(x, 5).Rune; got != want {
			t.Errorf("the walk from 10 to 14 drew %q at (%d, 5), want %q", got, x, want)
		}
	}
	buf = sightFrame(game, r, 30, time.Second)
	if buf.CellAt(10, 5).Rune != 'x' || buf.CellAt(30, 5).Rune != visual.SightStartRune {
		t.Errorf("a jump to (30, 5) left %q at the old start and drew %q at its own",
			buf.CellAt(10, 5).Rune, buf.CellAt(30, 5).Rune)
	}
}
