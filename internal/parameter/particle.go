package parameter

import (
	"time"
)

// Falling particles (decay and blossom behaviors)
const (
	// ParticleMinSpeed is the minimum initial particle velocity in cells per second
	ParticleMinSpeed = 8.0
	// ParticleMaxSpeed is the maximum initial particle velocity in cells per second
	ParticleMaxSpeed = 15.0
	// ParticleAcceleration is acceleration (velocity increase) per second
	ParticleAcceleration = 2.0
	// ParticleChangeChance is the chance a falling particle changes its glyph as it moves into the next cell
	ParticleChangeChance = 0.4
)

// Dust particles orbiting the local cursor
const (
	// DustAttractionBase is orbital attraction strength (cells/sec²)
	DustAttractionBase = 60.0

	// DustOrbitRadiusMin/Max for varied orbital radii (cells)
	DustOrbitRadiusMin = 3.0
	DustOrbitRadiusMax = 10.0

	// DustDamping for orbit circularization (1/sec)
	DustDamping = 2.0

	// DustChaseBoost - attraction multiplier on large cursor movement
	DustChaseBoost = 3.0

	// DustChaseThreshold - cursor delta (cells) triggering chase boost and jitter
	DustChaseThreshold = 3

	// DustChaseDecay - boost decay rate (1/sec)
	DustChaseDecay = 4.0

	// DustInitialSpeed - tangential velocity magnitude at spawn (cells/sec)
	DustInitialSpeed = 32.0

	// DustGlobalDrag - quadratic drag coefficient (1/cell), prevents overshoot: drag scales with speed²
	DustGlobalDrag = 0.02

	// DustJitter - constant random velocity added per frame (cells/sec)
	DustJitter = 2.0

	// Lifetime of dust by glyph level. Requested dust skips dark glyphs, so dark dust
	// is a chain boost's motes, special fire's conversion of dark glyphs or the last
	// fade step of brighter dust
	DustTimerDark   = 2 * time.Second
	DustTimerNormal = 4 * time.Second
	DustTimerBright = 8 * time.Second

	// DustWallRestitution is velocity retained on wall/boundary bounce
	DustWallRestitution = 0.5
)

// Decay particles orbiting a spinning or charging Kraken
const (
	// DecayOrbitStiffness pulls toward the orbit radius (1/s²); it keeps pace with a charge
	DecayOrbitStiffness = 30.0
	// DecayOrbitRadiusMin/Max sit inside the leg span, where the legs have cleared walls (cells)
	DecayOrbitRadiusMin = 12.0
	DecayOrbitRadiusMax = 26.0
	// DecayOrbitDamping circularizes the orbit (1/sec)
	DecayOrbitDamping = 2.0
	// DecayOrbitSpeed is the tangential speed a particle takes on entering orbit (cells/sec)
	DecayOrbitSpeed = 40.0
	// DecayOrbitDrag is quadratic drag while orbiting (1/cell); a falling particle has none
	DecayOrbitDrag = 0.005
)

// Blossom a gale carries round its cursor
const (
	// BlossomOrbitStiffness pulls toward the orbit radius (1/s²), soft enough that one
	// drawn from across the map drifts in rather than darts
	BlossomOrbitStiffness = 14.0
	// BlossomOrbitRadiusMin/Max lie past the shield's edge (cells)
	BlossomOrbitRadiusMin = 1.5
	BlossomOrbitRadiusMax = 16.0
	// BlossomOrbitDamping settles it on its orbit with little overshoot (1/sec)
	BlossomOrbitDamping = 6.0
	// BlossomOrbitSpeed is the wind's at the innermost orbit, a wider one's slower as it
	// is wider (cells/sec), and BlossomOrbitCarry how fast the wind brings it to that (1/sec)
	BlossomOrbitSpeed = 42.0
	BlossomOrbitCarry = 4.0
)

// Decay and blossom a vortex holds round a button
const (
	// VortexStiffness pulls toward the orbit radius (1/s²)
	VortexStiffness = 60.0
	// VortexRadiusMin/Max lie past the button's edge, at its proportions (cells)
	VortexRadiusMin = 1.0
	VortexRadiusMax = 5.0
	// VortexDamping settles a particle drawn from across the map without overshoot (1/sec)
	VortexDamping = 7.0
	// VortexSpeed is the tangential speed on entering orbit; a far particle gains
	// speed as it closes, keeping its angular momentum (cells/sec)
	VortexSpeed = 12.0
	// VortexDrag is quadratic drag while orbiting (1/cell)
	VortexDrag = 0.005
)

// Dust a vortex holds round a button: drag that bleeds off the speed it closes with,
// so it swirls at a pace near its cursor orbit's
const (
	DustVortexStiffness = 60.0
	DustVortexRadiusMin = 1.0
	DustVortexRadiusMax = 5.0
	DustVortexDamping   = 7.0
	DustVortexSpeed     = 20.0
	DustVortexDrag      = 0.01
)
