package parameter

import (
	"time"
)

// Hit Points
const (
	// CombatInitialHPQuasar is quasar starting hit points
	CombatInitialHPQuasar = 100

	// CombatInitialHPDrain is drain starting hit points
	CombatInitialHPDrain = 10

	// CombatInitialHPSwarm is swarm starting hit points
	CombatInitialHPSwarm = 20

	// CombatInitialHPCursor is a cursor's starting hit points, which nothing raises
	CombatInitialHPCursor = 100

	// CombatDamageEyeSelfDestruct is damage applied to target on eye self-destruct
	CombatDamageEyeSelfDestruct = 5
)

// Damage
const (
	// CombatDamageTracer is damage per tracer hit
	CombatDamageTracer = 1

	// CombatDamageRod is damage caused by lightning rod buff hit
	CombatDamageRod = 1

	// CombatDamageExplosion is damage caused by each explosion center hit
	CombatDamageExplosion = 2

	// CombatDamageMissile is damage per missile impact
	CombatDamageMissile = 1

	// CombatDamagePulse is damage per pulse stun hit
	CombatDamagePulse = 1

	// CombatDamageBullet is damage per turret bullet hit
	CombatDamageBullet = 5

	// CombatDamageRay is damage per member a ray covers, times its charges
	CombatDamageRay = 1

	// CombatDamageSquareStrike is a magic square's strike: more than any body holds
	CombatDamageSquareStrike = 1 << 20

	// CombatDamageDeathWave is a death wave's, as much
	CombatDamageDeathWave = CombatDamageSquareStrike

	// CombatDamageBlade is a blade boost's edge and a sweep boost's ray, as much
	CombatDamageBlade = CombatDamageSquareStrike

	// CombatDamageChain is a chain boost's chain as it bites, all a drain holds
	CombatDamageChain = CombatInitialHPDrain
)

// Timers
const (
	// CombatKineticImmunityDuration is the duration of immunity from homing/drag after collision
	CombatKineticImmunityDuration = 350 * time.Millisecond

	// CombatDamageImmunityDuration is the duration of immunity from damage after taking damage
	CombatDamageImmunityDuration = 150 * time.Millisecond

	// CombatHitFlashDuration is the hit flash's length on any damaging hit
	CombatHitFlashDuration = 150 * time.Millisecond
)

// Kinetic Collision Impulse
const (
	// CollisionKineticImpulseMin is minimum knockback velocity (cells/sec)
	CollisionKineticImpulseMin = 15.0

	// CollisionKineticImpulseMax is maximum knockback velocity (cells/sec)
	CollisionKineticImpulseMax = 40.0
)

// Soft collision parameters (inter-species repulsion)
const (
	// SoftCollisionImmunityDuration is immunity window after soft repulsion
	SoftCollisionImmunityDuration = 100 * time.Millisecond

	// SoftCollisionImpulseMin is minimum repulsion velocity (cells/sec)
	SoftCollisionImpulseMin = 5.0

	// SoftCollisionImpulseMax is maximum repulsion velocity (cells/sec)
	SoftCollisionImpulseMax = 16.0

	// SoftCollisionAngleSpread is random angle spread (radians, ~8°)
	SoftCollisionAngleSpread = 0.15
)

// Swarm flocking separation parameters
const (
	// SwarmSeparationStrength is separation acceleration (cells/sec²)
	SwarmSeparationStrength = 3.0

	// SwarmQuasarSeparationWeight is weight multiplier for quasar in separation calc
	SwarmQuasarSeparationWeight = 0.3
)

// Entity collision radii (ellipse semi-axes from center)
const (
	// QuasarCollisionRadiusX is quasar horizontal collision radius (5/2 cells)
	QuasarCollisionRadiusX = 2.5

	// QuasarCollisionRadiusY is quasar vertical collision radius (3/2 cells)
	QuasarCollisionRadiusY = 1.5

	// SwarmCollisionRadiusX is swarm horizontal collision radius (4/2 cells)
	SwarmCollisionRadiusX = 2.0

	// SwarmCollisionRadiusY is swarm vertical collision radius (2/2 cells)
	SwarmCollisionRadiusY = 1.0
)

const LightningEnergyDrainReward = 100

// LightningArcRange is how far a capped rod's hit arcs to the next target, in cells
const LightningArcRange = OrbOrbitRadiusX

// Missile
const (
	// MissileImpactRadius is hit detection threshold (cells)
	MissileImpactRadius = 1.5
)

// Pulse
const (
	// PulseStunDuration is the duration of disruptor weapon stun effect
	PulseStunDuration = 2000 * time.Millisecond

	// PulseRadiusX is disruptor weapon horizontal radius; vertical is half at RefAspect
	PulseRadiusX = PlayerShieldRadius * 3.5

	// PulseDuration is how long a disruptor's pulse lasts; it strikes once, as it fires
	PulseDuration = 250 * time.Millisecond

	// PulseGrowStart is the share of its radius a growing pulse fires at
	PulseGrowStart = 0.5

	// A death wave runs from DeathWaveStart of its reach out to all of it, the map's
	// far corner over DeathWaveGrow unless its request says, and stands
	// DeathWaveLinger more for what a hit's window spared
	DeathWaveStart  = 0.02
	DeathWaveGrow   = 4 * time.Second
	DeathWaveLinger = 100 * time.Millisecond

	// A charged pulse leaves a burn: BurnDamage every BurnPeriod for BurnDuration
	BurnDamage   = 1
	BurnPeriod   = 1000 * time.Millisecond
	BurnDuration = 3000 * time.Millisecond

	// A confuse throws its body ConfuseKick cells a second a way drawn anew each
	// ConfusePeriod for ConfuseDuration, beside whatever steers it
	ConfuseDuration = 5 * time.Second
	ConfusePeriod   = 500 * time.Millisecond
	ConfuseKick     = 8.0
)

// Mounted weapons: a hit costs a cursor energy through an active shield, heat without one
const (
	HostedRodRange  = 20.0 // cells, horizontal; vertical is half
	HostedRodEnergy = 500
	HostedRodHeat   = 5

	HostedLauncherRange  = 40.0
	HostedLauncherEnergy = 1000
	HostedLauncherHeat   = 10

	HostedDisruptorEnergy = 500
	HostedDisruptorHeat   = 5

	HostedTurretRange  = 40.0
	HostedTurretEnergy = 100
	HostedTurretHeat   = 10

	HostedEmitterRange  = 40.0 // an aiming ray's reach to its cursor; a ray runs to the first wall
	HostedEmitterEnergy = 250  // per strike, every RayHitInterval inside a firing ray
	HostedEmitterHeat   = 5

	// MissileHostedMaxSpeed keeps a mounted launcher's missile outrunnable (cells/sec)
	MissileHostedMaxSpeed = 40.0
)

// Rays run to the first wall or the map edge. A cursor's runs from the cursor
// through its orb, one cell wide to the orb and RayWidth past it, for RayDuration
// and RayDurationPerCharge a charge past the first; a mount's warns, fires, rests.
const (
	RayWidth             = 5 // columns across on screen, whichever way the ray runs
	RayDuration          = 1500 * time.Millisecond
	RayDurationPerCharge = 750 * time.Millisecond
	RayWarning           = 750 * time.Millisecond
	RayFiring            = 1000 * time.Millisecond
	RayHitInterval       = 250 * time.Millisecond // a mount's; a cursor's strikes every tick
	RayHold              = 2 * WeaponCooldownMain // a fire request keeps a capped ray lit this long, outlasting a late repeat
)

// Turret bullets, a cursor's and a mount's alike
const (
	TurretBulletSpeed     = 50.0 // cells/sec
	TurretSpreadHalfAngle = 0.26 // radians (~15°)
	TurretBulletLifetime  = 4 * time.Second
	TurretStream          = 1 // bullets per stream shot between a capped turret's waves
)
