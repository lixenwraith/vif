package visual

import (
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
)

// SplashTurn turns a splash from From to To and back every Period of its countdown,
// from From as it starts; a zero Period holds the splash in its own color
type SplashTurn struct {
	From, To color.RGB
	Period   time.Duration
}

// SplashTurns is indexed by component.SplashEffect
var SplashTurns = [component.SplashEffectCount]SplashTurn{
	component.SplashDanger: {From: color.Yellow, To: color.BrightRed, Period: 500 * time.Millisecond},
}
