package renderer

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/render"
)

// blastWorld is a renderer over a world where a drop of each kind, two at most, blew up
// in the middle of its half of the screen, and what sets their age
func blastWorld(t *testing.T, mode terminal.ColorMode, kinds ...component.LootType) (*ExplosionRenderer, render.RenderContext, func(time.Duration)) {
	t.Helper()
	gameCtx, _ := peerWorld(t, 1)
	w := gameCtx.World
	w.Resources.Config.ColorMode = mode
	transient := w.Resources.Transient
	for i, kind := range kinds {
		look := &visual.LootVisuals[kind]
		transient.ExplosionBacking[i] = engine.ExplosionCenter{
			X: 19 + 40*i, Y: 9, Radius: parameter.LootBlastRadius, Intensity: 1, DurNano: int64(parameter.FireballDuration),
			Type: event.ExplosionTypeFireball, Color: look.Color, Glow: look.Glow,
		}
	}
	transient.ExplosionCount = len(kinds)
	return NewExplosionRenderer(gameCtx), peerContext(gameCtx), func(age time.Duration) {
		for i := range kinds {
			transient.ExplosionBacking[i].Age = int64(age)
		}
	}
}

// TestFireballsBurnInTheirOwnFewTones: two drops blowing up at once each light their
// cells in the flat tones of their own kind's look alone, from white to smoke, or on a
// console in the entries that stand for them
func TestFireballsBurnInTheirOwnFewTones(t *testing.T) {
	kinds := []component.LootType{component.LootQuad, component.LootSweep}
	for _, mode := range []terminal.ColorMode{terminal.ColorModeTrueColor, terminal.ColorMode256} {
		console := mode == terminal.ColorMode256
		r, rc, age := blastWorld(t, mode, kinds...)
		for i, kind := range kinds {
			look := &visual.LootVisuals[kind]
			tones, entries := ballTones(look.Color, look.Glow, console)
			lit := map[int]bool{}
			show := func(c color.RGB) (own bool) {
				for tone := range tones {
					if console && tone > 0 && c.R == entries[tone] || !console && c == color.Screen(visual.RgbBackground, tones[tone], 1) {
						lit[tone], own = true, true
					}
				}
				return own
			}
			for at := time.Duration(0); at < parameter.FireballDuration; at += 25 * time.Millisecond {
				age(at)
				buf := render.NewRenderBuffer(mode, 80, 24)
				r.Render(rc, buf)
				for y := range 20 {
					for x := 40 * i; x < 40*(i+1); x++ {
						cell := buf.CellAt(x, y)
						if cell.Rune != 0 && !show(cell.Fg) || !console && !show(buf.BackgroundAt(x, y, visual.RgbBackground)) {
							t.Fatalf("mode %v, %v into a %s's fireball, cell %d,%d shows %+v, no tone of its own",
								mode, at, component.LootSpecs[kind].Name, x, y, cell)
						}
					}
				}
			}
			if !lit[visual.FireballTones] || !lit[ballSmoke] {
				t.Errorf("mode %v: a %s's fireball lit tones %v, want them from white to smoke", mode, component.LootSpecs[kind].Name, lit)
			}
		}
	}
}

// TestAFireballDarkensNothing: whatever lies under a fireball, from its first frame to
// its last smoke, shows as bright through it or brighter
func TestAFireballDarkensNothing(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 5))
	r, rc, age := blastWorld(t, terminal.ColorModeTrueColor, component.LootBlade)
	for at := time.Duration(0); at < parameter.FireballDuration; at += 40 * time.Millisecond {
		age(at)
		buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
		var under [24][80]color.RGB
		for y := range under {
			for x := range under[y] {
				under[y][x] = color.RGB{R: uint8(rng.IntN(256)), G: uint8(rng.IntN(256)), B: uint8(rng.IntN(256))}
				buf.SetBgOnly(x, y, under[y][x])
			}
		}
		r.Render(rc, buf)
		for y := range under {
			for x, was := range under[y] {
				cell := buf.CellAt(x, y)
				for _, c := range []color.RGB{cell.Bg, cell.Fg} {
					if (cell.Rune != 0 || c == cell.Bg) && (c.R < was.R || c.G < was.G || c.B < was.B) {
						t.Fatalf("%v in, cell %d,%d went from %v to %+v", at, x, y, was, cell)
					}
				}
			}
		}
	}
}

// TestAnExplosionFramePaintsWithoutAllocating: once a first frame has laid its fields
// and the turbulence, a frame of every type together takes nothing from the heap
func TestAnExplosionFramePaintsWithoutAllocating(t *testing.T) {
	r, rc, age := blastWorld(t, terminal.ColorModeTrueColor, component.LootQuad)
	age(100 * time.Millisecond)
	transient := r.gameCtx.World.Resources.Transient
	for kind := range event.ExplosionTypeFireball {
		transient.ExplosionBacking[transient.ExplosionCount] = engine.ExplosionCenter{
			X: 30 + 10*int(kind), Y: 9, Radius: 6, Intensity: 1, DurNano: int64(parameter.ExplosionFieldDuration), Type: kind}
		transient.ExplosionCount++
	}
	buf := render.NewRenderBuffer(terminal.ColorModeTrueColor, 80, 24)
	r.Render(rc, buf)
	if n := testing.AllocsPerRun(50, func() {
		buf.Clear()
		r.Render(rc, buf)
	}); n != 0 {
		t.Fatalf("a frame of every explosion allocated %v times, want none", n)
	}
}
