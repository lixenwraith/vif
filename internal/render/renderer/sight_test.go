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
)

// sightFrame draws a frame of a map full of x, an effect's * at (17, 5), under the
// sight renderer, the cursor at (x, 5) at the moment at
func sightFrame(game *engine.GameContext, r *SightRenderer, x int, at time.Duration) *render.RenderBuffer {
	config := game.World.Resources.Config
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
