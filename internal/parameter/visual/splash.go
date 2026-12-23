package visual

import (
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
)

// SplashTurn turns a splash from From to To and back, from From as it starts: every
// Period of its countdown, or with none while EventSplashTimerFlash asks, from Slow
// turns a second to Fast; with neither it holds its own color. A console steps between
// Palette256's two entries, or where they are none takes the nearest to the color.
type SplashTurn struct {
	From, To   color.RGB
	Period     time.Duration
	Slow, Fast float64
	Palette256 [2]uint8
}

// SplashTurns is indexed by component.SplashEffect. Gold dims without turning orange,
// which is danger's, and on a console flashes over white, as its darker yellow is the
// rim of the shield that picks it up.
var SplashTurns = [component.SplashEffectCount]SplashTurn{
	component.SplashDanger: {From: color.Yellow, To: color.BrightRed, Period: 500 * time.Millisecond},
	component.SplashPickup: {From: RgbGlyphGold, To: color.RGB{R: 140, G: 120}, Slow: 1.2, Fast: 7, Palette256: [2]uint8{ConBrightYellow, ConWhite}},
}

// Rate is the turns a second with done of the work behind it, 0 to 1, eased so that it
// quickens most toward the end
func (t *SplashTurn) Rate(done float64) float64 {
	return t.Slow + (t.Fast-t.Slow)*done*done
}
