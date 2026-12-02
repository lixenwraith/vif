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

// Bodies a boost turns about its cursor: how many, the circle they ride in shield
// radii, a turn's time, and the columns each reaches either side of the circle
// (width) and along it (span). A gale's vanes curl back BoostGaleCurl radians a
// column out and narrow by BoostGaleTaper of their span from root to tip.
const (
	BoostGaleVanes  = 4
	BoostGaleOrbit  = 1.65
	BoostGalePeriod = 4 * time.Second
	BoostGaleWidth  = 3.5
	BoostGaleSpan   = 6.0
	BoostGaleCurl   = 0.13
	BoostGaleTaper  = 0.85

	BoostBladeCount  = 3
	BoostBladeOrbit  = 1.5
	BoostBladePeriod = 600 * time.Millisecond
	BoostBladeWidth  = 1.0
	BoostBladeSpan   = 5.0

	// BoostSweepRays turn once a BoostSweepPeriod, a third of the sweep, each thin
	// through its cursor's shield and BoostSweepWidth cells across past it
	BoostSweepRays   = 6
	BoostSweepPeriod = time.Second
	BoostSweepWidth  = 3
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
// last BoostChainDim, then dust
const (
	BoostChainReach = 80.0
	BoostChainRing  = 2.0
	BoostChainThrow = 200 * time.Millisecond
	BoostChainHaul  = 450 * time.Millisecond
	BoostChainDim   = 300 * time.Millisecond

	BoostChainDuration = BoostChainThrow + BoostChainHaul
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
