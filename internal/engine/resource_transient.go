package engine

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath"
)

// TransientResource holds player-domain spatial presentation: explosion centers,
// the Krakens burning away, the Devourers drawing back and the walls a maze laid
// fading in. Systems write, renderers read. All fields are render-frame stable.
type TransientResource struct {
	// Fixed backing, zero alloc
	ExplosionBacking [parameter.ExplosionCenterCap]ExplosionCenter
	ExplosionCount   int
	ExplosionSeq     uint64 // counts the changes to the centers aging does not make
	BurnBacking      [parameter.KrakenBurnCap]component.KrakenBurn
	BurnCount        int
	RecedeBacking    [parameter.DevourerRecedeCap]component.DevourerRecede
	RecedeCount      int
	WallFadeIn       component.WallFadeIn // the zero run while no walls fade in
}

// ViewResource holds player-domain screen-space effect state; never replicated.
type ViewResource struct {
	Grayout    GrayoutState
	Strobe     StrobeState
	ButtonEcho ButtonEchoState
	Sight      SightState
	Light      SightLight
}

// SightState is how the map shows: Dark leaves only what the light the cursor
// carries falls on, Lit lays that light over it whole, and Trail draws the cells
// the cursor walked. Of the carried light, each 0 to 1: Dim of its brightness is
// gone, Shrink of its reach, and Focus of it flows ahead of a walking cursor.
type SightState struct {
	Dark, Lit, Trail   bool
	Dim, Shrink, Focus float64
}

// SightLight is the light the viewed cursor carries through a dark map, as the last
// tick left it: the cell it stands on, the way it leans after the cursor's walk,
// and what of it falls on each cell about it, 0 to 1, a wall's what its lit side
// catches of it. TransientSystem carries it and the sight renderer shows it.
type SightLight struct {
	at   vmath.Point
	seen bool
	// The walk: the way of the cursor's last step as the screen shows it, how long
	// ago it was taken, and the way the light leans, eased after it, whole at length 1
	way, lean [2]float64
	still     time.Duration

	key          sightKey
	x0, y0, w, h int
	wall, rim    []bool
	light, depth []float32 // depth is how much of a lit side's light a wall cell keeps
}

// sightKey is what a cast light stands on: the cursor, the walls and its shape
type sightKey struct {
	at           vmath.Point
	seen         bool
	walls, moves uint64
	mapW, mapH   int
	aspect       vmath.Aspect
	reach        float64
	lean         [2]float64
}

// Carry brings the light to the cursor's cell dt on, or to none where seen is
// false: a step or a few along one axis carry the walk on, which the light leans
// after for SightWalkHold, and anything else, a spawn or a jump, leans it no way.
// There it falls on what the cell sees, round on the screen whatever the cell's
// shape, off to nothing at its reach, stopped by the walls it lights. Leaning, it
// keeps a pool round the cursor and reaches further the way it leans, by as much
// as holds its area.
func (l *SightLight) Carry(w *World, sight SightState, at vmath.Point, seen bool, dt time.Duration) {
	dx, dy := at.X-l.at.X, at.Y-l.at.Y
	switch {
	case l.seen && seen && dx == 0 && dy == 0:
	case l.seen && seen && (dx == 0 || dy == 0) && vmath.IntAbs(dx+dy) <= parameter.SightStepReach:
		l.way, l.still = [2]float64{float64(cmp.Compare(dx, 0)), float64(cmp.Compare(dy, 0))}, 0
	default:
		l.way, l.lean = [2]float64{}, [2]float64{}
	}
	l.at, l.seen = at, seen

	var to [2]float64
	if l.still += dt; l.still < parameter.SightWalkHold {
		to = l.way
	}
	ease := 1 - math.Exp(-float64(dt)/float64(parameter.SightLeanEase))
	for i := range l.lean {
		l.lean[i] += (to[i] - l.lean[i]) * ease
	}
	if math.Hypot(l.lean[0]-to[0], l.lean[1]-to[1]) < parameter.SightLeanStill {
		l.lean = to
	}
	l.cast(w, sight)
}

func (l *SightLight) cast(w *World, sight SightState) {
	positions, config := w.Positions, w.Resources.Config
	aspect := config.CellAspect
	if aspect <= 0 {
		aspect = vmath.RefAspect
	}
	reach := parameter.SightReach * (1 - sight.Shrink)
	lean := [2]float64{l.lean[0] * sight.Focus, l.lean[1] * sight.Focus}
	key := sightKey{l.at, l.seen, w.Components.Wall.Version(), positions.WallMoves(), config.MapWidth, config.MapHeight, aspect, reach, lean}
	if l.key == key && positions.Rock() == nil {
		return
	}
	focus := math.Hypot(lean[0], lean[1])
	far := reach * (1 + focus*(parameter.SightLeanAhead-1))
	across, down := int(math.Ceil(far)), int(math.Ceil(far*float64(aspect)))
	l.key, l.x0, l.y0, l.w, l.h = key, l.at.X-across, l.at.Y-down, 2*across+1, 2*down+1
	n := l.w * l.h
	l.wall, l.rim = slices.Grow(l.wall[:0], n)[:n], slices.Grow(l.rim[:0], n)[:n]
	l.light, l.depth = slices.Grow(l.light[:0], n)[:n], slices.Grow(l.depth[:0], n)[:n]
	clear(l.rim)
	clear(l.light)
	clear(l.depth)
	if !l.seen {
		return
	}
	for i := range l.wall {
		x, y := l.x0+i%l.w, l.y0+i/l.w
		l.wall[i] = x < 0 || y < 0 || x >= config.MapWidth || y >= config.MapHeight ||
			positions.IsBlocked(vmath.Point{X: x, Y: y}, component.WallBlockCursor)
	}
	fall := func(x, y int) float32 {
		dx, dy := float64(x-l.at.X), float64(y-l.at.Y)/float64(aspect)
		d, to := math.Hypot(dx, dy), reach
		if focus > 0 && d > 0 {
			// How far round from the lean's way the cell lies, as a cosine
			ahead := (dx*lean[0] + dy*lean[1]) / (d * focus)
			t := min(max((ahead-parameter.SightLeanSoft)/(parameter.SightLeanFull-parameter.SightLeanSoft), 0), 1)
			shape := parameter.SightLeanPool + (parameter.SightLeanAhead-parameter.SightLeanPool)*t*t*(3-2*t)
			to *= 1 - focus + focus*shape
		}
		if to <= 0 {
			return 0
		}
		return float32(max(1-d/to, 0))
	}
	opaque := func(x, y int) bool { i, in := l.index(x, y); return !in || l.wall[i] }
	lit := func(x, y int) {
		if i, in := l.index(x, y); in {
			l.light[i], l.rim[i] = fall(x, y), l.wall[i]
		}
	}
	lit(l.at.X, l.at.Y)
	for _, way := range [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}} {
		spread, reach := float64(aspect), across
		if way[0] == 0 {
			spread, reach = 1/float64(aspect), down
		}
		vmath.ShadowCast(l.at.X, l.at.Y, way[0], way[1], spread, reach, opaque, lit)
	}
	l.soak(fall)
}

func (l *SightLight) index(x, y int) (int, bool) {
	x, y = x-l.x0, y-l.y0
	return y*l.w + x, x >= 0 && y >= 0 && x < l.w && y < l.h
}

// soak carries the light from a wall's lit side into its block, a share of it a
// cell, so the block's top shows lit from that side
func (l *SightLight) soak(fall func(x, y int) float32) {
	const lost = 0.3 // a share of the light too faint to carry on
	depth := l.depth
	for i, rim := range l.rim {
		if rim {
			depth[i] = 1
		}
	}
	for share := float32(parameter.SightWallDepth); share >= lost; share *= parameter.SightWallDepth {
		for i := range depth {
			if !l.wall[i] || depth[i] != 0 {
				continue
			}
			x, y := i%l.w, i/l.w
			if x > 0 && depth[i-1] > share || x < l.w-1 && depth[i+1] > share ||
				y > 0 && depth[i-l.w] > share || y < l.h-1 && depth[i+l.w] > share {
				depth[i] = share
				l.light[i] = share * fall(l.x0+x, l.y0+y)
			}
		}
	}
}

// On is the light on a map cell, and whether it falls there on a wall's lit side
func (l *SightLight) On(x, y int) (float64, bool) {
	if i, in := l.index(x, y); in && i < len(l.light) {
		return float64(l.light[i]), l.rim[i]
	}
	return 0, false
}

// ButtonEchoState is this instance's latest own press of a button, lit at production;
// its crossing lights the shared button for everyone else a playout lead later
type ButtonEchoState struct {
	Key       rune
	Remaining time.Duration
	Held      bool
}

// GrayoutState controls screen desaturation effect
type GrayoutState struct {
	Active    bool
	Intensity float64
}

// StrobeState controls screen flash overlay
type StrobeState struct {
	Active          bool
	Color           color.RGB
	Intensity       float64       // Base intensity (0.0-1.0)
	InitialDuration time.Duration // Original duration for envelope calculation
	Remaining       time.Duration // Time until auto-deactivate
}

// ExplosionCenter represents a single explosion for rendering
type ExplosionCenter struct {
	X, Y      int
	Radius    float64             // Cells
	Intensity float64             // Scale = 1.0 base
	Age       int64               // Nanoseconds since spawn
	DurNano   int64               // Lifetime in nanoseconds
	Type      event.ExplosionType // Explosion variant for palette selection
	Color     color.RGB           // A fireball's, cooling into Glow; zero is its type's own
	Glow      color.RGB
}

func NewTransientResource() *TransientResource {
	return &TransientResource{}
}

func NewViewResource() *ViewResource {
	return &ViewResource{}
}

// Reset clears view-effect state for a new game
func (r *ViewResource) Reset() {
	r.Grayout = GrayoutState{}
	r.Strobe = StrobeState{}
	r.ButtonEcho = ButtonEchoState{}
	r.Sight = SightState{}
	r.Light = SightLight{}
}

// --- Explosion API ---

// ExplosionCenters returns active slice view (no allocation)
func (r *TransientResource) ExplosionCenters() []ExplosionCenter {
	return r.ExplosionBacking[:r.ExplosionCount]
}

// KrakenBurns returns active slice view (no allocation)
func (r *TransientResource) KrakenBurns() []component.KrakenBurn {
	return r.BurnBacking[:r.BurnCount]
}

// DevourerRecedes returns active slice view (no allocation)
func (r *TransientResource) DevourerRecedes() []component.DevourerRecede {
	return r.RecedeBacking[:r.RecedeCount]
}

// Clear drops every explosion center, every burn and recede and the walls' fade-in
func (r *TransientResource) Clear() {
	r.ExplosionCount, r.BurnCount, r.RecedeCount = 0, 0, 0
	r.ExplosionSeq++
	r.WallFadeIn = component.WallFadeIn{}
}
