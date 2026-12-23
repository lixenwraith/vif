package event

import (
	"time"

	"github.com/lixenwraith/vif/internal/component"
)

// ParticleSpawnEntry is a value type for behavior-selected batch particle spawning.
type ParticleSpawnEntry struct {
	Behavior      component.ParticleBehavior
	X             int
	Y             int
	Char          rune
	Level         component.GlyphLevel
	SkipStartCell bool
	Mote          bool // dust of any level: a dark glyph's death leaves none, a chain's end does

	// Dust thrown straight out from its cursor at Throw columns a second slows, falls
	// back and is ripe Ripen later, till when a repeated special fire leaves it; zero is
	// ripe and orbits as it spawns
	Throw float64
	Ripen time.Duration
}

// ExplosionCenterEntry is one explosion center position
type ExplosionCenterEntry struct {
	X int `toml:"x"`
	Y int `toml:"y"`
}
