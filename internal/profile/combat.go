package profile

import (
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath/physics"
)

// AttackProfile defines the outcome of one attacker -> defender interaction
type AttackProfile struct {
	AttackType component.CombatAttackType
	Attacker   component.CombatEntityType
	Defender   component.CombatEntityType

	DamageType  component.CombatDamageType
	DamageValue int
	EffectMask  component.CombatEffectMask

	// Chain fires as a follow-up direct attack after this one resolves; Charged
	// fires as another when the hit says its weapon was at its charge cap
	Chain   *AttackProfile
	Charged *AttackProfile

	// With CombatEffectStatus the hit leaves Status for Duration, the status's own
	// when zero (component.StatusSpecs); an over-time profile deals no damage of its
	// own, its status ticking DamageValue every Period
	Status           component.StatusKind
	Period, Duration time.Duration

	// Collision and KineticImmunity apply when EffectMask has CombatEffectKinetic. A
	// Wind's impulses are shares of the speed its hit carries, which falls off with reach.
	Collision       *physics.CollisionProfile
	KineticImmunity time.Duration
	Wind            bool
}

// attackMatrix is a dense [attack][attacker][defender] lookup; nil = undefined
var attackMatrix [component.CombatAttackTypeCount][component.CombatEntityCount][component.CombatEntityCount]*AttackProfile

// Attack returns the profile for an interaction, nil if undefined
func Attack(atk component.CombatAttackType, attacker, defender component.CombatEntityType) *AttackProfile {
	if uint(atk) >= uint(component.CombatAttackTypeCount) ||
		uint(attacker) >= uint(component.CombatEntityCount) ||
		uint(defender) >= uint(component.CombatEntityCount) {
		return nil
	}
	return attackMatrix[atk][attacker][defender]
}

func register(p *AttackProfile) {
	attackMatrix[p.AttackType][p.Attacker][p.Defender] = p
}

// Defending is the profile family atk lands on defender with, whichever attacker
// throws it; nil when none does
func Defending(atk component.CombatAttackType, defender component.CombatEntityType) *AttackProfile {
	for attacker := range component.CombatEntityCount {
		if p := Attack(atk, attacker, defender); p != nil {
			return p
		}
	}
	return nil
}

// Deals reports whether any profile of an attack family takes hit points, at once
// or by its status's ticks
func Deals(atk component.CombatAttackType) bool {
	for attacker := range component.CombatEntityCount {
		for defender := range component.CombatEntityCount {
			p := Attack(atk, attacker, defender)
			if p == nil || p.DamageValue <= 0 {
				continue
			}
			if p.DamageType != component.CombatDamageOverTime || component.StatusSpecs[p.Status].Tick == component.StatusTickDamage {
				return true
			}
		}
	}
	return false
}

// DataRow is a data species' own profiles by family and attacker: its combat row's,
// each family dealing the damage and leaving the effects its prototype's row names
func DataRow(p *component.BehaviorPrototype) (row [component.CombatAttackTypeCount][component.CombatEntityCount]*AttackProfile) {
	for atk := range component.CombatAttackTypeCount {
		for attacker := range component.CombatEntityCount {
			if base := Attack(atk, attacker, p.Combat); base != nil {
				own := *base
				own.DamageValue, own.EffectMask = p.Attacks[atk].Damage, p.Attacks[atk].Effects
				row[atk][attacker] = &own
			}
		}
	}
	return row
}

// cursorDefenders lists every entity the player can attack
var cursorDefenders = [...]component.CombatEntityType{
	component.CombatEntityDrain,
	component.CombatEntityQuasar,
	component.CombatEntitySwarm,
	component.CombatEntityStorm,
	component.CombatEntityPylon,
	component.CombatEntitySnakeHead,
	component.CombatEntitySnakeBody,
	component.CombatEntityEye,
	component.CombatEntityKraken,
	component.CombatEntityDevourerGut,
}

// eyeTargets lists everything an eye can self-destruct against
var eyeTargets = [...]component.CombatEntityType{
	component.CombatEntityQuasar,
	component.CombatEntitySwarm,
	component.CombatEntityStorm,
	component.CombatEntityPylon,
	component.CombatEntitySnakeHead,
	component.CombatEntitySnakeBody,
	component.CombatEntityCursor,
	component.CombatEntityTower,
	component.CombatEntityKraken,
	component.CombatEntityDevourerGut,
}

// Contact is what touching a species costs a cursor: energy through an active shield
// the body reaches, heat to a bare cursor it covers. Applied through strikeCursor; a
// data species' row stays zero, its prototype carrying its contact.
var Contact = [component.SpeciesMax]component.CursorDamage{
	component.SpeciesDrain:    {EnergyDrain: parameter.DrainShieldEnergyDrainAmount, HeatDelta: -parameter.DrainHeatReductionAmount},
	component.SpeciesSwarm:    {EnergyDrain: parameter.QuasarShieldDrain, HeatDelta: -parameter.DrainHeatReductionAmount},
	component.SpeciesQuasar:   {EnergyDrain: parameter.QuasarShieldDrain, HeatDelta: -parameter.QuasarDamageHeat},
	component.SpeciesStorm:    {EnergyDrain: parameter.QuasarShieldDrain, HeatDelta: -parameter.HeatMax},
	component.SpeciesPylon:    {EnergyDrain: parameter.PylonShieldDrain, HeatDelta: -parameter.PylonDamageHeat},
	component.SpeciesSnake:    {EnergyDrain: parameter.SnakeShieldDrainPerTick, HeatDelta: -parameter.SnakeDamageHeat},
	component.SpeciesEye:      {EnergyDrain: parameter.EyeShieldDrain, HeatDelta: -parameter.EyeDamageHeat},
	component.SpeciesKraken:   {EnergyDrain: parameter.KrakenShieldDrain, HeatDelta: -parameter.KrakenDamageHeat},
	component.SpeciesDevourer: {EnergyDrain: parameter.DevourerShieldDrain, HeatDelta: -parameter.DevourerDamageHeat},
}

// collisionSet maps a defender to its knockback profile for one attack family;
// a nil entry means that defender takes no knockback (pylon is stationary)
type collisionSet [component.CombatEntityCount]*physics.CollisionProfile

var tracerCollision = collisionSet{
	component.CombatEntityDrain:     &TracerToDrain,
	component.CombatEntityQuasar:    &TracerToQuasar,
	component.CombatEntitySwarm:     &TracerToSwarm,
	component.CombatEntityStorm:     &TracerToStorm,
	component.CombatEntitySnakeHead: &TracerToSnakeHead,
	component.CombatEntitySnakeBody: &TracerToSnakeBody,
	component.CombatEntityEye:       &TracerToEye,
}

var shieldCollision = collisionSet{
	component.CombatEntityDrain:     &ShieldToDrain,
	component.CombatEntityQuasar:    &ShieldToQuasar,
	component.CombatEntitySwarm:     &ShieldToSwarm,
	component.CombatEntityStorm:     &ShieldToStorm,
	component.CombatEntitySnakeHead: &ShieldToSnakeHead,
	component.CombatEntitySnakeBody: &ShieldToSnakeBody,
	component.CombatEntityEye:       &ShieldToEye,
}

var explosionCollision = collisionSet{
	component.CombatEntityDrain:     &ExplosionToDrain,
	component.CombatEntityQuasar:    &ExplosionToQuasar,
	component.CombatEntitySwarm:     &ExplosionToSwarm,
	component.CombatEntityStorm:     &ExplosionToStorm,
	component.CombatEntitySnakeHead: &ExplosionToSnakeHead,
	component.CombatEntitySnakeBody: &ExplosionToSnakeBody,
	component.CombatEntityEye:       &ExplosionToEye,
}

var galeCollision = collisionSet{
	component.CombatEntityDrain:     &GaleToDrain,
	component.CombatEntityQuasar:    &GaleToQuasar,
	component.CombatEntitySwarm:     &GaleToSwarm,
	component.CombatEntityStorm:     &GaleToStorm,
	component.CombatEntitySnakeHead: &GaleToSnakeHead,
	component.CombatEntitySnakeBody: &GaleToSnakeBody,
	component.CombatEntityEye:       &GaleToEye,
	component.CombatEntityKraken:    &GaleToKraken,
}

// hauled lists the bodies a chain hauls: drains, and the composites that move by a
// header of their own and are not too massive to
var hauled = [...]component.CombatEntityType{
	component.CombatEntityDrain,
	component.CombatEntityQuasar,
	component.CombatEntitySwarm,
	component.CombatEntityStorm,
	component.CombatEntitySnakeHead,
	component.CombatEntityEye,
}

// Backing storage: fixed arrays keep profile addresses stable for Chain
// pointers and for the matrix
var (
	tracerProfiles       [component.CombatEntityCount]AttackProfile
	lightningProfiles    [component.CombatEntityCount]AttackProfile
	shieldProfiles       [component.CombatEntityCount]AttackProfile
	explosionProfiles    [component.CombatEntityCount]AttackProfile
	missileProfiles      [component.CombatEntityCount]AttackProfile
	pulseProfiles        [component.CombatEntityCount]AttackProfile
	bulletProfiles       [component.CombatEntityCount]AttackProfile
	rayProfiles          [component.CombatEntityCount]AttackProfile
	burnProfiles         [component.CombatEntityCount]AttackProfile
	confuseProfiles      [component.CombatEntityCount]AttackProfile
	selfDestructProfiles [component.CombatEntityCount]AttackProfile
	galeProfiles         [component.CombatEntityCount]AttackProfile
)

// withKinetic attaches knockback when the family defines one for this defender
func withKinetic(p *AttackProfile, set *collisionSet) {
	c := set[p.Defender]
	if c == nil {
		return
	}
	p.EffectMask |= component.CombatEffectKinetic
	p.Collision = c
	p.KineticImmunity = parameter.CombatKineticImmunityDuration
}

func init() {
	// Lightning first: the tracer chains into it
	for _, d := range cursorDefenders {
		lightningProfiles[d] = AttackProfile{
			AttackType:  component.CombatAttackLightning,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageDirect,
			DamageValue: parameter.CombatDamageRod,
			EffectMask:  component.CombatEffectEnergyDrain,
		}
		register(&lightningProfiles[d])
	}

	// Tracer: direct damage, knockback, chains into lightning
	for _, d := range cursorDefenders {
		p := &tracerProfiles[d]
		*p = AttackProfile{
			AttackType:  component.CombatAttackTracer,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageDirect,
			DamageValue: parameter.CombatDamageTracer,
			Chain:       &lightningProfiles[d],
		}
		withKinetic(p, &tracerCollision)
		register(p)
	}

	// Shield: no damage, knockback only
	for _, d := range cursorDefenders {
		p := &shieldProfiles[d]
		*p = AttackProfile{
			AttackType: component.CombatAttackShield,
			Attacker:   component.CombatEntityCursor,
			Defender:   d,
			DamageType: component.CombatDamageArea,
		}
		withKinetic(p, &shieldCollision)
		register(p)
	}

	// Explosion
	for _, d := range cursorDefenders {
		p := &explosionProfiles[d]
		*p = AttackProfile{
			AttackType:  component.CombatAttackExplosion,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageArea,
			DamageValue: parameter.CombatDamageExplosion,
		}
		withKinetic(p, &explosionCollision)
		register(p)
	}

	// Missile: damage only, no knockback. The explosion its impact requests carries
	// CombatAttackMissile and routes back to this same family, so nothing
	// downstream adds an impulse either.
	for _, d := range cursorDefenders {
		missileProfiles[d] = AttackProfile{
			AttackType:  component.CombatAttackMissile,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageArea,
			DamageValue: parameter.CombatDamageMissile,
		}
		register(&missileProfiles[d])
	}

	// Pulse: stun, no knockback; a confuse lands where a stun does
	for _, d := range cursorDefenders {
		pulseProfiles[d] = AttackProfile{
			AttackType:  component.CombatAttackPulse,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageArea,
			DamageValue: parameter.CombatDamagePulse,
			EffectMask:  component.CombatEffectStatus,
			Status:      component.StatusStun,
		}
		register(&pulseProfiles[d])
		confuseProfiles[d] = AttackProfile{
			AttackType: component.CombatAttackConfuse,
			Attacker:   component.CombatEntityCursor,
			Defender:   d,
			DamageType: component.CombatDamageArea,
			EffectMask: component.CombatEffectStatus,
			Status:     component.StatusConfuse,
		}
		register(&confuseProfiles[d])
	}
	// Too massive to stun or confuse, as no collision set knocks them back
	for _, d := range [...]component.CombatEntityType{component.CombatEntityKraken, component.CombatEntityDevourerGut} {
		pulseProfiles[d].EffectMask, confuseProfiles[d].EffectMask = 0, 0
	}

	// Burn: the charged pulse's follow-up
	for _, d := range cursorDefenders {
		burnProfiles[d] = AttackProfile{
			AttackType:  component.CombatAttackBurn,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageOverTime,
			DamageValue: parameter.BurnDamage,
			EffectMask:  component.CombatEffectStatus,
			Status:      component.StatusBurn,
			Period:      parameter.BurnPeriod,
			Duration:    parameter.BurnDuration,
		}
		register(&burnProfiles[d])
		pulseProfiles[d].Charged = &burnProfiles[d]
	}

	// Bullet: damage only, one per turret shot
	for _, d := range cursorDefenders {
		bulletProfiles[d] = AttackProfile{
			AttackType:  component.CombatAttackBullet,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageDirect,
			DamageValue: parameter.CombatDamageBullet,
		}
		register(&bulletProfiles[d])
	}

	// Ray: area damage per member the band covers
	for _, d := range cursorDefenders {
		rayProfiles[d] = AttackProfile{
			AttackType:  component.CombatAttackRay,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageArea,
			DamageValue: parameter.CombatDamageRay,
		}
		register(&rayProfiles[d])
	}

	// A magic square's strike, landed as the cursor's it stands under: it kills
	register(&AttackProfile{
		AttackType:  component.CombatAttackStrike,
		Attacker:    component.CombatEntityCursor,
		Defender:    component.CombatEntitySwarm,
		DamageType:  component.CombatDamageArea,
		DamageValue: parameter.CombatDamageSquareStrike,
	})

	// A death wave ends the species that crowd a map; a boss or a structure, with no
	// row, stands through it
	for _, d := range [...]component.CombatEntityType{
		component.CombatEntityDrain, component.CombatEntitySwarm, component.CombatEntityEye,
		component.CombatEntitySnakeHead, component.CombatEntitySnakeBody,
	} {
		register(&AttackProfile{
			AttackType:  component.CombatAttackDeathWave,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageArea,
			DamageValue: parameter.CombatDamageDeathWave,
		})
	}

	// A gale boost's arm: no damage, a throw by the target's mass
	for _, d := range cursorDefenders {
		p := &galeProfiles[d]
		*p = AttackProfile{
			AttackType: component.CombatAttackGale,
			Attacker:   component.CombatEntityCursor,
			Defender:   d,
			DamageType: component.CombatDamageDirect,
			Wind:       true,
		}
		if withKinetic(p, &galeCollision); p.Collision != nil {
			p.KineticImmunity = parameter.BoostGaleImmunity
		}
		register(p)
	}

	// A blade boost's edge and a sweep boost's ray take every hit point of what
	// they cover, a boss's too; only a ward stands through them
	for _, atk := range [...]component.CombatAttackType{component.CombatAttackBlade, component.CombatAttackSweep} {
		for _, d := range cursorDefenders {
			register(&AttackProfile{
				AttackType:  atk,
				Attacker:    component.CombatEntityCursor,
				Defender:    d,
				DamageType:  component.CombatDamageArea,
				DamageValue: parameter.CombatDamageBlade,
			})
		}
	}

	// A chain boost's chain: it bites, and what lives is held and drawn to the ring
	// round its cursor
	for _, d := range hauled {
		register(&AttackProfile{
			AttackType:  component.CombatAttackChain,
			Attacker:    component.CombatEntityCursor,
			Defender:    d,
			DamageType:  component.CombatDamageDirect,
			DamageValue: parameter.CombatDamageChain,
			EffectMask:  component.CombatEffectStatus,
			Status:      component.StatusHaul,
		})
	}

	// Eye self-destruct: uniform across every target
	for _, d := range eyeTargets {
		selfDestructProfiles[d] = AttackProfile{
			AttackType:  component.CombatAttackSelfDestruct,
			Attacker:    component.CombatEntityEye,
			Defender:    d,
			DamageType:  component.CombatDamageArea,
			DamageValue: parameter.CombatDamageEyeSelfDestruct,
		}
		register(&selfDestructProfiles[d])
	}
}
