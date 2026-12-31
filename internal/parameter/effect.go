package parameter

import (
	"time"
)

// Materialization Effect
const (
	// A spawn's materialize: each beam's head runs from the map edge to the target
	// through the fill, the beam holds, then the tail runs after it through the
	// recede, the slow trail of something being ported in
	MaterializeFill   = 400 * time.Millisecond
	MaterializeHold   = 200 * time.Millisecond
	MaterializeRecede = 400 * time.Millisecond

	// The nugget beacon's materialize: quicker, and at one speed in and out, so
	// each beam reads as one pass rather than a sweep and a faster second one
	MaterializeNuggetFill   = 270 * time.Millisecond
	MaterializeNuggetHold   = 60 * time.Millisecond
	MaterializeNuggetRecede = 270 * time.Millisecond

	// An omen lights the reach of the boss it brings, rising through the whole of it
	MaterializeOmen = 3 * time.Second

	// Materialize visual parameters
	MaterializeTailIntensity = 0.35 // The lit segment's dim end; the gradient never falls to black
	MaterializePulseHz       = 4    // Pulse at the fill's head; 8 Hz aliased at the 20 Hz tick into a flicker
)

// Lightning Entity
const (
	LightningAlpha = 0.8

	// A zap settled before a driven tick must survive that tick to reach a frame.
	LightningZapDuration = 2 * GameUpdateInterval

	// LightningTrackedLease retires a tracked bolt its owner stopped renewing; a
	// renewal settles as the tick that raised it closes, after that tick's timer
	// pass, so the lease must outlast one pass
	LightningTrackedLease = 4 * GameUpdateInterval
)

// Spirit Entity
const (
	// SpiritAnimationDuration is the time for spirits to converge to target
	SpiritAnimationDuration = 500 * time.Millisecond

	// SpiritScatterDuration is the time a scattered body's glyphs fly and fade: short,
	// so the deaths of a busy screen never take it over
	SpiritScatterDuration = 350 * time.Millisecond
)

// Explosion Field
const (
	// ExplosionFieldRadius is visual radius in cells (aspect-corrected)
	ExplosionFieldRadius = 12.0

	// ExplosionFieldDuration is total fade time
	ExplosionFieldDuration = 300 * time.Millisecond

	// FireballDuration is a fireball's whole time, its swell to its last smoke
	FireballDuration = 900 * time.Millisecond

	// ExplosionCenterCap is maximum concurrent explosion centers and maximum centers one batch explosion can request
	ExplosionCenterCap = 256

	// ExplosionMergeThreshold is distance for center merging (cells)
	ExplosionMergeThreshold = 4.0

	// ExplosionIntensityBoost is intensity added on merge
	ExplosionIntensityBoost = 0.3

	// ExplosionRadiusBoost is radius expansion on merge (cells)
	ExplosionRadiusBoost = 0.5

	// ExplosionIntensityCap is maximum intensity after merges
	ExplosionIntensityCap = 3.0

	// ExplosionRadiusCapMultiplier caps radius growth (× base)
	ExplosionRadiusCapMultiplier = 1.5

	// Render intensity thresholds (0.0-1.0)
	ExplosionEdgeThreshold = 0.03

	// Explosion Visual Parameters (0.0-1.0)
	ExplosionAlphaMax         = 0.8
	ExplosionAlphaMin         = 0.1
	ExplosionGradientMidpoint = 0.5
)

// Visions
const (
	// VisionCap is the visions standing at once, the oldest giving way to one more
	VisionCap = 4

	// VisionMargin is the columns a vision sized by the view keeps clear of its edge, a
	// row's worth
	VisionMargin = 2.0

	// PictureCap is the images kept as they were read, begun anew past it
	PictureCap = 32
)

// Missile Phase
const (
	// MissileMaxSpeed is base homing velocity (cells/sec).
	MissileMaxSpeed = 180.0

	// MissileHomingAccel is steering acceleration (cells/sec²).
	MissileHomingAccel = 400.0

	// MissileDrag is velocity damping for stable turns
	MissileDrag = 4.0

	// MissileSpreadTurns preserves the original full-turn spread value.
	MissileSpreadTurns = 2.1

	// MissileStaggerFactor is velocity reduction per child index (0.05 = 5%)
	MissileStaggerFactor = 0.05

	// MissileArrivalRadius is distance to begin braking (cells)
	MissileArrivalRadius = 2.0

	// Inside the arrival radius the drag gains up to MissileArrivalDragBoost times
	// itself while MissileArrivalAccelMin of the homing accel stays; MissileDeadZone snaps
	MissileArrivalDragBoost = 2.0
	MissileArrivalAccelMin  = 1.0
	MissileDeadZone         = 0.1

	// MissileMaxLifetime is safety timeout for orphaned missiles
	MissileMaxLifetime = 3 * time.Second
)

// Missile Visuals
const (
	// MissileTrailMaxAge is duration before trail point fades completely
	MissileTrailMaxAge = 300 * time.Millisecond

	// MissileTrailInterval is duration between trail point emissions
	MissileTrailInterval = 50 * time.Millisecond

	// MissileExplosionRadius is visual radius for impact explosion (smaller than main)
	MissileExplosionRadius = 6.0
)

// Destruction
const (
	// DestructionFlashDuration is how long the destruction flash effect lasts in milliseconds
	DestructionFlashDuration = 500 * time.Millisecond

	// FadeoutDuration is how long the fadeout effect lasts
	FadeoutDuration = 400 * time.Millisecond
)

// Sight: the light a cursor carries through a dark map is gone SightReach cells out.
// A move of up to SightStepReach cells along one axis between ticks is its walk
// going on. A wall's lit side carries SightWallDepth of its light a cell further
// into the block. The light has reached a body where SightCatch of it falls on one
// of its cells: fainter, it shows on no wall beside it.
const (
	SightReach     = 44
	SightStepReach = 8
	SightWallDepth = 0.75
	SightCatch     = 0.1
)

// A focused light flows into the way its cursor walks: it keeps SightLeanPool of
// its reach round the cursor and gains SightLeanAhead times it ahead, which holds
// its area, whole within SightLeanFull of that way, a cosine, and eased back to the
// pool by SightLeanSoft. The cursor walks for SightWalkHold after a step, and the
// light follows its way, and settles back round it, by SightLeanEase.
const (
	SightLeanPool  = 0.35
	SightLeanAhead = 1.68
	SightLeanFull  = 0.707 // 45 degrees either side
	SightLeanSoft  = 0.259 // 75 degrees
	SightWalkHold  = 700 * time.Millisecond
	SightLeanEase  = 250 * time.Millisecond
	SightLeanStill = 0.01 // a lean this slight is none
)
