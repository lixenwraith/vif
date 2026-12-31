package parameter

import (
	"time"
)

// Heat loot reward value
const LootHeatRewardValue = 10

// Energy loot reward value
const LootEnergyRewardValue = 10000

// The loot a scenario declares, bounded as everything a scenario holds is, since one
// arrives from a peer as readily as from disk
const (
	// LootKindsMax is how many kinds a scenario may declare, the rows LootType
	// reserves after the code's kinds
	LootKindsMax = 32
	// LootNameMax bounds a kind's or a drop table's name in bytes
	LootNameMax = 24
	// LootTiersMax bounds a drop table's tiers, each one roll per kill and cursor
	LootTiersMax = 8
	// LootDropCountMax bounds an entry's count and its fallback, the drops one roll
	// scatters or adds to each later tier
	LootDropCountMax = 8
)

// A boost's drop lying still blows up uncollected LootBoostLife after it falls: a blast
// LootBlastRadius columns about it, a little past a special-fire center's, landing
// LootBlastScale times its damage
const (
	LootBoostLife   = 10 * time.Second
	LootBlastRadius = 13.0 // columns
	LootBlastScale  = 5
)

// Homing physics, read together: a drop cruises at LootHomingMaxSpeed under
// LootHomingAccel. Alone the pair holds a circular orbit at speed² / accel, about 19
// cells, outside LootHomingArrivalRadius; the cornering brake LootSystem applies
// forecloses that orbit and, with LootHomingDrag, holds a straight approach near the
// cruising speed.
const (
	LootHomingAccel    = 60.0
	LootHomingMaxSpeed = 34.0
)

// Homing profile shape (see profile.LootHoming)
const (
	// LootHomingDrag is the deceleration applied above the cruising speed (1/s)
	LootHomingDrag = 6.0
	// LootHomingArrivalRadius is where approach damping begins (cells)
	LootHomingArrivalRadius = 5.0
	// LootHomingArrivalDrag is the drag's added multiple at the target
	LootHomingArrivalDrag = 25.0
	// LootHomingDeadZone is the snap-to-target radius (cells)
	LootHomingDeadZone = 0.5
)

// Collection radius (Chebyshev)
const LootCollectRadius = 2

// A sounding drop sounds every LootSoundPeriod of its flight, pitched up as it
// covers its owner's route, by LootSoundRise semitones at its end; the period
// clears the mixer's rapid-fire cooldown, which would quieten a ping. A twinkling
// drop's flight shows as LootTwinkleRune, a flash a tick.
const (
	LootSoundPeriod = 300 * time.Millisecond
	LootSoundRise   = 12.0
	LootTwinkleRune = '·'
)

// LootSpeedMax is the most times the usual a kind may have its drops fly
const LootSpeedMax = 4

// LootWayClear is how many times as far to one side as to the other a tick of a
// twinkling drop's flight goes for that side to be its way
const LootWayClear = 2.0

// Shield (shared across all loot types)
const (
	LootShieldRadius     = 2.75
	LootShieldMaxOpacity = 0.5
)

// Glow effect
const (
	LootGlowRotationPeriod = 500 * time.Millisecond
	LootGlowIntensity      = 0.7

	// Over the last LootGlowWindUp of a drop's life its glow turns ever faster, up to
	// LootGlowWindUpRate times its steady rate as it blows up
	LootGlowWindUp     = 4 * time.Second
	LootGlowWindUpRate = 3.5
)

// Movement
const (
	// LootBurstSpeed is initial scatter velocity on drop (cells/sec)
	LootBurstSpeed = 8.0
	// LootRestitution is velocity retained on wall bounce
	LootRestitution = 0.4
	// LootFlowLookahead caps the flow-field target lookahead when the way to the
	// owner is blocked (cells). It is a cap rather than a fixed distance: a target
	// held a constant distance ahead recedes exactly as fast as the drop closes on
	// it, so the profile's arrival damping never engages and the drop takes a
	// corner at full cruising speed.
	LootFlowLookahead = 4.0
	// LootVelocityBleed is velocity decay when stuck with no flow (1/sec)
	LootVelocityBleed = 6.0
	// LootStopSpeed is the per-axis speed below which a stuck loot snaps to rest
	LootStopSpeed = 0.1
)
