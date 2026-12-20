package app

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/manifest"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/internal/render/renderer"
	"github.com/lixenwraith/vif/internal/resource"
)

// tdMaze lays td's maze anew, fading in over fadeMs, as td's own lay draws it
func tdMaze(a *App, fadeMs int64) {
	gc := a.Context()
	gc.PushEventOrigin(event.EventWallDespawnAll, nil, event.OriginDebug)
	gc.PushEventOrigin(event.EventMazeSpawnRequest, &event.MazeSpawnRequestPayload{
		CellWidth: 5, CellHeight: 3, Braiding: 0.5, BlockMask: component.WallBlockAll, FadeInMs: fadeMs,
		Visual: component.WallVisualConfig{BoxStyle: component.BoxDrawSingle,
			FgColor: color.RGB{R: 200, G: 200, B: 200}, RenderFg: true, BgColor: color.RGB{R: 40, G: 40, B: 45}, RenderBg: true},
	}, event.OriginDebug)
	a.Settle()
}

// TestTDWallsDrawnAgainMatchAWalk: td's walls drawn again from the last walk are
// what a new renderer draws, frame after frame, three a tick as play draws them,
// through mazes laid, one fading in, and the view held and moving across the map
func TestTDWallsDrawnAgainMatchAWalk(t *testing.T) {
	for _, mode := range []terminal.ColorMode{terminal.ColorModeTrueColor, terminal.ColorMode256} {
		a, err := NewHeadless(Config{Seed: 42, Width: 120, Height: 40, Resources: resource.Options{Dir: soakRoot, Scenario: "td"}})
		if err != nil {
			t.Fatal(err)
		}
		w, gc := a.World(), a.Context()
		w.Resources.Config.ColorMode = mode
		var under []render.Registration
		for _, reg := range manifest.BuildRenderers(gc) {
			if reg.Priority < render.PriorityWall {
				under = append(under, reg)
			}
		}
		sort.SliceStable(under, func(i, j int) bool { return under[i].Priority < under[j].Priority })
		draw := func(ctx render.RenderContext, walls *renderer.WallRenderer) *render.RenderBuffer {
			buf := render.NewRenderBuffer(mode, gc.Width, gc.Height)
			buf.SetClip(ctx.PlayfieldRect())
			for _, reg := range under {
				reg.Renderer.Render(ctx, buf)
			}
			walls.Render(ctx, buf)
			return buf
		}

		a.Tick(5)
		kept := renderer.NewWallRenderer(gc)
		interval, frames := w.TickInterval(), 0
		for tick := range 60 {
			switch tick {
			case 10:
				tdMaze(a, 1000)
			case 45:
				tdMaze(a, 0)
			}
			a.Tick(1)
			for k := range 3 {
				tr := *w.Resources.Time
				tr.GameTime = tr.GameTime.Add(time.Duration(k) * interval / 3)
				ctx := render.NewRenderContextFromGame(gc, tr, 0, 0, false)
				// Held six frames, then moved a step across the map
				step := frames / 6
				ctx.CameraX = step * 37 % (ctx.MapWidth - ctx.ViewportWidth)
				ctx.CameraY = step * 11 % (ctx.MapHeight - ctx.ViewportHeight)
				frames++
				want, got := draw(ctx, renderer.NewWallRenderer(gc)), draw(ctx, kept)
				for y := range gc.Height {
					for x := range gc.Width {
						if c, d := want.CellAt(x, y), got.CellAt(x, y); c != d {
							a.Close()
							t.Fatalf("%v, tick %d frame %d: cell %d,%d drawn again is %+v, a walk draws %+v", mode, tick, k, x, y, d, c)
						}
					}
				}
			}
		}
		a.Close()
	}
}

// BenchmarkTDWalls measures td's walls drawn at three terminal sizes in truecolor
// and 256 colors: "held" draws them again while the view stands, "moving" walks the
// store as a view moving every frame makes it. -benchtime=<n>x keeps runs alike.
func BenchmarkTDWalls(b *testing.B) {
	for _, size := range [][2]int{{80, 24}, {240, 66}, {400, 120}} {
		for _, mode := range []terminal.ColorMode{terminal.ColorModeTrueColor, terminal.ColorMode256} {
			for _, moving := range []bool{false, true} {
				name := fmt.Sprintf("%dx%d/%s/held", size[0], size[1], map[terminal.ColorMode]string{terminal.ColorModeTrueColor: "tc", terminal.ColorMode256: "256"}[mode])
				if moving {
					name = name[:len(name)-len("held")] + "moving"
				}
				b.Run(name, func(b *testing.B) {
					a, err := NewHeadless(Config{Seed: 42, Width: size[0], Height: size[1], Resources: resource.Options{Dir: soakRoot, Scenario: "td"}})
					if err != nil {
						b.Fatal(err)
					}
					defer a.Close()
					a.Tick(5)
					w, gc := a.World(), a.Context()
					w.Resources.Config.ColorMode = mode
					walls := renderer.NewWallRenderer(gc)
					ctx := render.NewRenderContextFromGame(gc, *w.Resources.Time, 0, 0, false)
					buf := render.NewRenderBuffer(mode, gc.Width, gc.Height)
					span := ctx.MapWidth - ctx.ViewportWidth
					b.ReportAllocs()
					for i := 0; b.Loop(); i++ {
						if moving {
							ctx.CameraX = i % span
						}
						walls.Render(ctx, buf)
					}
				})
			}
		}
	}
}
