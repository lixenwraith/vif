package parameter

import (
	"time"
)

// Gold Mechanics
const (
	// GoldDuration is how long the gold sequence remains on screen
	GoldDuration = 10 * time.Second

	// GoldSequenceLength is the number of characters in the gold sequence
	GoldSequenceLength = 10

	// GoldJumpCostPercent is the energy cost to jump to gold
	GoldJumpCostPercent = 10

	// GoldPickupTime is how long one cursor's shield, covering one gold glyph
	// alone, takes to pick it up; covering more, it splits its time among them
	GoldPickupTime = 500 * time.Millisecond

	// GoldHumNear and GoldHumFar are the level a sequence hums at beside the
	// cursor that hears it and a map's diagonal from it. GoldResonanceLevel is
	// the resonance a cursor covering a member hears in the hum's place, which
	// climbs GoldResonanceRise semitones as that member's time runs out.
	GoldHumNear        = 0.30
	GoldHumFar         = 0.10
	GoldResonanceLevel = 0.35
	GoldResonanceRise  = 5.0

	// GoldHumPan is how far to a side a sequence half a view across sounds
	GoldHumPan = 0.6
)

// Nugget System
const (
	// NuggetHeatIncrease is the amount of heat increased by consuming a nugget
	NuggetHeatIncrease = 10

	// NuggetSpawnInterval is the minimum interval between nugget spawns
	NuggetSpawnInterval = 1000 * time.Millisecond

	// NuggetMaxAttempts is the maximum number of random placement attempts (occupied cell results in retry)
	NuggetMaxAttempts = 100

	// NuggetJumpCostPercent is the energy cost to jump to a nugget
	NuggetJumpCostPercent = 1

	// NuggetBeaconInterval is the interval between the beacon's materializes
	NuggetBeaconInterval = 2 * time.Second
)
