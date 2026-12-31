package engine

import (
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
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
}

// SightState is how the map shows: Dark leaves only what the light the cursor
// carries falls on, Lit lays that light over it whole, and Trail draws the cells
// the cursor walked. Of the carried light, each 0 to 1: Dim of its brightness is
// gone, Shrink of its reach, and Focus of it flows ahead of a walking cursor.
type SightState struct {
	Dark, Lit, Trail   bool
	Dim, Shrink, Focus float64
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
