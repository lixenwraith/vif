package parameter

import "time"

// Boosts: what a grant lights each kind for, read through component.BoostSpecs
const (
	// BoostBaseDuration is the surge a correct character or a credited kill lights
	BoostBaseDuration = 500 * time.Millisecond
	// BoostExtensionDuration is what each further one adds while the surge burns
	BoostExtensionDuration = 500 * time.Millisecond

	BoostGuardDuration = 3 * time.Second
	BoostGaleDuration  = 10 * time.Second
	BoostBladeDuration = 3 * time.Second
	BoostQuadDuration  = 10 * time.Second
	BoostSweepDuration = 3 * time.Second
)

// Bodies a boost turns about its cursor: how many, a turn's time and, in shield
// radii, the circle they ride, what each reaches either side of it (width) and
// along it (span). A gale's blades are one star out to where BoostGaleSpan stops
// filling the circle, 0.9 of a radius, and end as points two radii out, each bent
// back BoostGaleCurl radians a radius.
const (
	BoostGaleVanes  = 4
	BoostGaleOrbit  = 1.05
	BoostGalePeriod = 2 * time.Second
	BoostGaleWidth  = 0.95
	BoostGaleSpan   = 1.3
	BoostGaleCurl   = 0.5
	BoostGaleTaper  = 1.0

	BoostBladeCount  = 3
	BoostBladeOrbit  = 2.0
	BoostBladePeriod = 600 * time.Millisecond
	BoostBladeWidth  = 0.12
	BoostBladeSpan   = 0.6

	// BoostSweepRays turn once in the sweep's time, each thin through its cursor's
	// shield and BoostSweepWidth columns across on screen past it
	BoostSweepRays   = 6
	BoostSweepPeriod = BoostSweepDuration
	BoostSweepWidth  = 3.0
	// BoostSweepSteps is the places a ray lands between a tick's start and its end
	BoostSweepSteps = 3
)

// A gale's vane throws what it touches BoostGaleImpulseMin to BoostGaleImpulseMax
// cells a second, less by the cube root of the body's mass, so a Kraken is shoved
// where a drain is thrown; a body takes the next throw BoostGaleImmunity after one
const (
	BoostGaleImpulseMin = 45.0
	BoostGaleImpulseMax = 60.0
	BoostGaleImmunity   = 250 * time.Millisecond
	// BoostGaleTangent is the share of a throw along the vane's way, the rest
	// straight out from the cursor
	BoostGaleTangent = 0.5
)

// A chain is thrown at every unshielded composite within BoostChainReach columns,
// rows by the cell aspect, and hauls it to BoostChainRing shield radii: a
// BoostChainThrow out and a BoostChainHaul in or back, darkening over the haul's
// last BoostChainDim, then dust. A chain boost throws as it lights and every
// BoostChainEvery while it burns, BoostChainThrows times, until the last is dust.
const (
	BoostChainReach = 80.0
	BoostChainRing  = 2.0
	BoostChainThrow = 200 * time.Millisecond
	BoostChainHaul  = 450 * time.Millisecond
	BoostChainDim   = 300 * time.Millisecond

	BoostChainLife     = BoostChainThrow + BoostChainHaul
	BoostChainEvery    = 5 * time.Second
	BoostChainThrows   = 6
	BoostChainDuration = (BoostChainThrows-1)*BoostChainEvery + BoostChainLife
	// BoostChainsMax bounds the chains one throw makes, the nearest bodies first
	BoostChainsMax = 32
	// BoostChainDustStep is the cells between the motes a faded chain leaves
	BoostChainDustStep = 2
)

// Quad multiplies its cursor's weapon damage BoostQuadScale times; a tune may set
// a kind's scale up to BoostScaleMax, which a ray of three charges still carries
const (
	BoostQuadScale = 4
	BoostScaleMax  = 64
)
