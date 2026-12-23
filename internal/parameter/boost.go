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
// along it (span). The blades are one star out to where BoostBladeSpan stops filling
// the circle, 1.8 radii, and end as points four radii out, each bent back
// BoostBladeCurl radians a radius.
const (
	BoostBladeCount  = 4
	BoostBladeOrbit  = 2.1
	BoostBladePeriod = time.Second
	BoostBladeWidth  = 1.9
	BoostBladeSpan   = 2.6
	BoostBladeCurl   = 0.25
	BoostBladeTaper  = 1.0

	// BoostSweepRays turn once in the sweep's time, each thin through its cursor's
	// shield and BoostSweepWidth columns across on screen past it
	BoostSweepRays   = 6
	BoostSweepPeriod = BoostSweepDuration
	BoostSweepWidth  = 3.0
	// BoostSweepSteps is the places a ray lands between a tick's start and its end
	BoostSweepSteps = 3
)

// A gale turns BoostGaleArms spiral arms about its cursor over the whole of its reach
// (component.WindReach), each trailing BoostGaleCurl radians back for each e-fold
// of its distance past the shield
const (
	BoostGaleArms   = 5
	BoostGalePeriod = 6 * time.Second
	BoostGaleCurl   = 2.6

	// A body an arm passes is thrown at the wind's speed there in cells a second, from
	// BoostGaleWind at the shield to BoostGaleLull at the reach and BoostGaleGust of it
	// either way, less by the cube root of the body's mass, so a Kraken is shoved where
	// a drain is thrown; a body takes the next throw BoostGaleImmunity after one
	BoostGaleWind     = 110.0
	BoostGaleLull     = 40.0
	BoostGaleGust     = 0.15
	BoostGaleImmunity = 250 * time.Millisecond
	// BoostGaleTangent is the share of a throw along the wind's way, the rest
	// straight out from the cursor
	BoostGaleTangent = 0.5
	// BoostGaleFront is how long the wind takes from its cursor to the map's farthest
	// corner as it lights
	BoostGaleFront = 800 * time.Millisecond
)

// A chain is thrown at every drain and unshielded composite within BoostChainReach
// columns, rows by the cell aspect, bites it and hauls it to BoostChainRing shield
// radii: a BoostChainThrow out and a BoostChainHaul in or back, darkening over the
// haul's last BoostChainDim, then dust. A chain boost throws as it lights and every
// BoostChainEvery while it burns, BoostChainThrows times, until the last is dust.
const (
	BoostChainReach = 160.0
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
