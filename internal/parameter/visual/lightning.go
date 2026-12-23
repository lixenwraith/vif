package visual

import "math"

// How bolts that leave or strike one end share a trunk. Angles and lengths are the
// screen's, the cell aspect applied, and lengths are in columns.
const (
	// LightningFan is the widest angle the bolts of one trunk lie within, in radians
	LightningFan = 64 * math.Pi / 180
	// A trunk forks LightningForkFar of the way to its nearest target when its bolts lie
	// along one line, LightningForkNear at LightningFan, and by chance up to
	// LightningForkStray of that nearer or farther
	LightningForkFar   = 0.78
	LightningForkNear  = 0.42
	LightningForkStray = 0.12
	// LightningTrunkMin is the shortest trunk; a target too near for one has its own bolt
	LightningTrunkMin = 5.0

	// A trunk is LightningTrunkWidth times the root of the bolts it carries wide, up to
	// LightningTrunkMax, and LightningCore of that is its core
	LightningTrunkWidth = 2.0
	LightningTrunkMax   = 3.9
	LightningCore       = 0.44
	// LightningNeck is a trunk's width at the end it leaves, from which it widens to its own
	LightningNeck = 1.2
	// LightningTaper is the share of a pair's width a trunk forks at when no trunk goes on
	LightningTaper = 0.7

	// A dead twig leaves a trunk every LightningTwigGap on average, from half to all of
	// LightningTwigMax long, LightningTwigLean to twice that, in radians, off its line
	LightningTwigGap  = 16.0
	LightningTwigMax  = 10.0
	LightningTwigLean = 0.5
)

// LightningStep is how a quarter of a trunk's life lights it: its core's share of the hot
// color over the bolt's own, and the shares of a lone bolt's strength its sheath, its
// forks and its twigs keep
type LightningStep struct{ Core, Sheath, Fork, Twig float64 }

// LightningFade is a trunk's life, a step a quarter: its twigs go out first and its forks
// after them, while it still glows
var LightningFade = [4]LightningStep{
	{Core: 1, Sheath: 0.8, Fork: 1, Twig: 0.8},
	{Core: 0.85, Sheath: 0.7, Fork: 1, Twig: 0.45},
	{Core: 0.6, Sheath: 0.5, Fork: 0.65},
	{Core: 0.35, Sheath: 0.3, Fork: 0.35},
}

// LightningJag is how a path strays from its line, kink by kink
type LightningJag struct {
	Step  float64 // half columns from a kink to the next
	Least int     // the stretches of a path too short for more
	Reach float64 // how far a kink may stray, a lone bolt's 1
	Span  float64 // columns of path to a reach of 1, so a short one strays less; 0 at any length
	Floor float64 // the least share of its reach a kink strays, so that no stretch runs flat
	Round bool    // strays evenly on the screen, not as many quadrants up and down as across
}

// LightningBoltJag is a lone bolt's, and LightningTrunkJag a trunk's and what leaves it
var (
	LightningBoltJag  = LightningJag{Step: 10, Least: 4, Reach: 1}
	LightningTrunkJag = LightningJag{Step: 8, Least: 2, Reach: 0.7, Span: 30, Floor: 0.4, Round: true}
)
