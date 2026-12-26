package parameter

import (
	"time"

	"github.com/lixenwraith/vmath"
)

const MaxPlayers = 16

// NoPlayerSlot is the roster slot of a peer that drives no cursor. A dedicated
// host is one: it authors the shared world, holds an identity and a roster entry,
// and is not a participant. It is outside the slot range by construction, so every
// "is this my slot" test answers no without a special case.
const NoPlayerSlot uint8 = 0xFF

// MaxPredictedCursorCells bounds D-18's ring of cells this instance has requested
// and not yet seen announced. A pointer sweep outruns it inside one playout lead;
// the oldest cell is then shed, which the view never shows since it reads the
// newest, and its placement is consumed without a cell when it lands.
const MaxPredictedCursorCells = 64

// Shield
const (
	// ShieldPassiveEnergyPercentDrain is the energy percentage of total per second while shield is active
	ShieldPassiveEnergyPercentDrain = 1

	// ShieldPassiveDrainInterval is the interval for passive shield drain
	ShieldPassiveDrainInterval = 1 * time.Second

	// ShieldSteps is how many steps of energy a stepped shield shows, a color to each
	ShieldSteps = 7

	// ShieldBoostRotationDuration is the animation speed at which the boost indicator rotates once around the shield
	ShieldBoostRotationDuration = 500 * time.Millisecond

	// WraithGlowPeriod is one turn of the field round a Wraith: the boost's look,
	// slower, so who is away never reads as who is boosted
	WraithGlowPeriod = 1500 * time.Millisecond
)

// Shield visuals
const (
	// PlayerShieldRadius is the cursor shield's and the ember's reach in columns
	PlayerShieldRadius = 10.0

	// ShieldRadiusMax is past any shield a game sizes or a sync carries, the largest
	// map's diagonal in columns with its rows several columns tall
	ShieldRadiusMax = 4 * (MaxMapWidth + MaxMapHeight)

	// ShieldMaxOpacity is peak alpha at the shield's edge
	ShieldMaxOpacity = 0.3

	// ShieldFeatherStartRatio is normalized distance where fade begins (0.85)
	ShieldFeatherStartRatio = 0.85
	// ShieldFeatherEndRatio is normalized distance where rendering stops (1.10)
	ShieldFeatherEndRatio = 1.10

	// ShieldHitSoundInterval spaces the hit sound of a drain landing every tick at
	// main fire's cadence
	ShieldHitSoundInterval = WeaponCooldownMain
)

// Weapon Cooldowns
const (
	WeaponCooldownMain      = 250 * time.Millisecond
	WeaponCooldownRod       = 500 * time.Millisecond
	WeaponCooldownLauncher  = 1000 * time.Millisecond
	WeaponCooldownDisruptor = 2000 * time.Millisecond
	WeaponCooldownTurret    = 500 * time.Millisecond
	WeaponCooldownEmitter   = 6000 * time.Millisecond // from firing, so more charges fire for more of it

	WeaponCooldownLauncherMaxed = WeaponCooldownLauncher / 2 // at the charge cap
	WeaponStreamInterval        = WeaponCooldownMain         // between a capped kind's stream shots
)

// Weapon Max Charges, read through component.WeaponSpecs
const (
	WeaponMaxChargeRod       = 10
	WeaponMaxChargeLauncher  = 10
	WeaponMaxChargeDisruptor = 2
	WeaponMaxChargeTurret    = 5
	WeaponMaxChargeEmitter   = 3
	WeaponMaxChargeGun       = 3 // lanes per direction; no code drop table holds the gun: a scenario's drops, :w or god mode add one

	// GunPathMax is the levels a scenario's gun upgrade path holds at most; a gun on
	// one takes a charge per level in place of WeaponMaxChargeGun
	GunPathMax = 16
)

// Weapon Orb Configuration
const (
	// OrbOrbitRadiusX is horizontal orbital radius in cells
	OrbOrbitRadiusX = 12.0

	// OrbOrbitRadiusY is vertical orbital radius in cells (aspect-corrected)
	OrbOrbitRadiusY = 6.0

	// OrbOrbitRotationsPerSec is the orbit rate in full rotations per second
	OrbOrbitRotationsPerSec = 0.5

	// OrbOrbitSpeed is the orbit rate in radians per second
	OrbOrbitSpeed = OrbOrbitRotationsPerSec * vmath.TwoPi

	// OrbRedistributeDuration is time for orbs to animate to new positions
	OrbRedistributeDuration = 200 * time.Millisecond

	// OrbFlashDuration is visual flash duration when orb fires
	OrbFlashDuration = 100 * time.Millisecond

	// OrbCoronaRadiusX is horizontal glow radius in cells
	OrbCoronaRadiusX = 3.0

	// OrbCoronaRadiusY is vertical glow radius in cells (2:1 aspect)
	OrbCoronaRadiusY = 1.5

	// OrbCoronaPeriodMs is corona rotation period (ms)
	OrbCoronaPeriodMs = int64(500)

	// OrbCoronaIntensity is peak corona glow alpha
	OrbCoronaIntensity = 0.6
)
