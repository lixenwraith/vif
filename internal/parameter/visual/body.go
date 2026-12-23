package visual

import "time"

// BodyLook is how truecolor renders a species in place of its look's frames: a hull
// of dark glass flying nose first, a core burning in it behind the glyph at its
// frame's middle, a wake of light along the way it flew and a glow under it. Its
// hull is sized by its footprint's shorter side on screen, the rest in columns.
type BodyLook struct {
	Name string // what a prototype's body names

	// The hull's reach ahead of its core, behind it and to either side, shares of
	// that side, and how much of its tail is whole before it thins into the wake
	Nose, Tail, Girth, Whole float64

	Core            float64       // how far the core burns through the hull
	Glow, GlowAlpha float64       // how far the glow reaches, and its opacity at the core
	Wake            time.Duration // how long the wake takes to go out once the hull has passed

	WakeWide, WakeThin float64 // the wake's reach to either side, as it is left and as it goes out
}

// BodyLooks are the bodies a prototype may name, none in row 0
var BodyLooks = [...]BodyLook{
	{},
	{
		Name: "craft",
		Nose: 0.6, Tail: 1.1, Girth: 0.43, Whole: 0.6,
		Core: 2.1, Glow: 7.0, GlowAlpha: 0.45,
		Wake: time.Second, WakeWide: 2.2, WakeThin: 0.5,
	},
}

// BodyNames are the names a prototype's body may take
func BodyNames() []string {
	names := make([]string, 0, len(BodyLooks)-1)
	for _, b := range BodyLooks[1:] {
		names = append(names, b.Name)
	}
	return names
}

// What a rendered body takes its look's palettes as: the first BodyFg entries of fg
// and the first BodyBg of bg
const (
	BodyRim   = iota // the light along the hull's crest and where its wake burns
	BodyMark         // its glyph
	BodyCore         // the core behind that glyph
	BodyLight        // the hull where light falls on it, its wake and its glow
	BodyFg

	BodyShade = 0 // the hull out of the light
	BodyBg    = 1
)

// BodyLamp is the way to the light on a hull, a unit across, down and out of the
// screen: from the upper left, as pictures are lit
var BodyLamp = [3]float64{-0.42, -0.62, 0.66}

const (
	// A hull keeps BodyAmbient of its light out of the lamp, its tail takes BodyAft
	// less of the lamp than its nose, and past BodyCrest of the lamp the rim's light
	// comes in
	BodyAmbient = 0.15
	BodyAft     = 0.45
	BodyCrest   = 0.65

	// BodyCoreWhole is the share of its reach the core burns whole over, enough to
	// back its glyph wherever in the hull its cell stands
	BodyCoreWhole = 0.4

	// BodyGlowDrop is how many columns under the body its glow lies
	BodyGlowDrop = 0.6

	// A wake is left BodyWakeIdle bright by a body at rest and BodyWakePace more at
	// its cruising speed, twice that in a dash at twice it; it flares as the hull
	// passes, falling fast to BodyWakeEmber of that, and whole it takes BodyWakeRim of
	// the rim's light
	BodyWakeIdle  = 0.3
	BodyWakePace  = 0.5
	BodyWakeEmber = 0.5
	BodyWakeRim   = 0.3

	// BodyOverText is the share of its light a wake keeps under a glyph, so text in it
	// stays readable, and BodyOwns the share of a cell the hull covers to hide one
	BodyOverText = 0.5
	BodyOwns     = 0.35

	// BodyTint is how far a hit or rage takes the hull to its color, short of whole
	// so the hull keeps its shape
	BodyTint = 0.65

	// A body comes to rest on its cells' middle within about BodySettle, since the
	// glyph in its core can stand nowhere else, and gets its nose round to the way
	// it flies within about BodyTurn, so a bounce swings it
	BodySettle = 250 * time.Millisecond
	BodyTurn   = 60 * time.Millisecond

	// BodyStep is how far apart the places a wake lies along are kept, in columns:
	// near enough to run round a turn
	BodyStep = 1.5

	// BodyJump is a speed no body flies at, in cells a second: one that moved faster
	// was put there, and leaves no wake between
	BodyJump = 120.0

	// BodyFade is how long a body takes to go out as its lifetime ends
	BodyFade = 800 * time.Millisecond
)
