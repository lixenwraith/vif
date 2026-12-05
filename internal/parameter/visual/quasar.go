package visual

import (
	"time"

	"github.com/lixenwraith/color"
)

// QuasarChars is a quasar's body: a disk across its middle row and jets up and down
// its middle column, crossing at its core; a corner shows its plasma alone
var QuasarChars = [3][5]rune{
	{0, 0, '║', 0, 0},
	{'═', '═', '╬', '═', '═'},
	{0, 0, '║', 0, 0},
}

const (
	// A clump runs round the disk each QuasarDiskPeriod, the jets beat outward each
	// QuasarJetPeriod in waves QuasarJetWave column units long, and the core breathes
	// each QuasarCoreBeat; a charge runs all three up to QuasarArmedRate times as fast
	QuasarDiskPeriod = 1600 * time.Millisecond
	QuasarJetPeriod  = 500 * time.Millisecond
	QuasarCoreBeat   = 800 * time.Millisecond
	QuasarJetWave    = 4.0
	QuasarArmedRate  = 3.0

	// The disk and the jets glow out to QuasarGlowReach column units from the core,
	// QuasarGlowAlpha at the body's edge, and a halo out to QuasarHaloReach,
	// QuasarHaloAlpha there; a hit tints the plasma QuasarHitTint of the way to its flash
	QuasarGlowReach = 6.2
	QuasarGlowAlpha = 0.48
	QuasarHaloReach = 4.6
	QuasarHaloAlpha = 0.28
	QuasarHitTint   = 0.3
)

// RgbQuasarCool and RgbQuasarHot are the plasma's ramps from its void to its core,
// homing and armed: a charge heats the body from the core out
var (
	RgbQuasarCool = [5]color.RGB{{R: 3, G: 12, B: 36}, {R: 0, G: 62, B: 125}, {R: 0, G: 165, B: 205}, {R: 110, G: 235, B: 255}, {R: 235, G: 255, B: 255}}
	RgbQuasarHot  = [5]color.RGB{{R: 32, G: 0, B: 12}, {R: 120, G: 0, B: 48}, {R: 236, G: 52, B: 40}, {R: 255, G: 176, B: 64}, {R: 255, G: 246, B: 226}}
)

// Quasar256 is the quasar's body on a console, homing then armed: its corners'
// ground, the cross's ground and its lines, lit at the core and where the disk's
// clump or a jet's beat passes
var Quasar256 = [2]struct{ Corner, Arm, Line, Lit uint8 }{
	{ConBlack, ConBlue, ConBrightCyan, ConBrightWhite},
	{ConBlack, ConRed, ConBrightYellow, ConBrightWhite},
}
