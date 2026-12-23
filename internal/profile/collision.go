package profile

import (
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath/physics"
)

// The OffsetInfluence blends a knockback takes (physics.CollisionProfile)
const (
	OffsetNone float64 = 0
	OffsetBody float64 = 1.0 / 3.0
)

// kinetic builds a combat knockback profile
func kinetic(impactor, target Mass, mode physics.ImpulseMode, angleSpread, offset float64) physics.CollisionProfile {
	return physics.CollisionProfile{
		MassRatio:       massRatio(impactor, target),
		ImpulseMin:      parameter.CollisionKineticImpulseMin,
		ImpulseMax:      parameter.CollisionKineticImpulseMax,
		AngleSpread:     angleSpread,
		Mode:            mode,
		OffsetInfluence: offset,
	}
}

// redirect sends the target off as a unit (tracer, shield)
func redirect(impactor, target Mass, angleSpread, offset float64) physics.CollisionProfile {
	return kinetic(impactor, target, physics.ImpulseOverride, angleSpread, offset)
}

// accumulate adds to existing velocity (explosion, dust)
func accumulate(impactor, target Mass, angleSpread, offset float64) physics.CollisionProfile {
	return kinetic(impactor, target, physics.ImpulseAdditive, angleSpread, offset)
}

// throw sends the target off as a gale's arm throws it, at the wind's speed where it
// stands by its own mass alone
func throw(target Mass, angleSpread float64) physics.CollisionProfile {
	return physics.CollisionProfile{
		MassRatio:   throwRatio(target),
		ImpulseMin:  1 - parameter.BoostGaleGust,
		ImpulseMax:  1 + parameter.BoostGaleGust,
		AngleSpread: angleSpread,
		Mode:        physics.ImpulseOverride,
	}
}

// Soft builds an inter-species repulsion profile (scatter, not combat)
func Soft(impactor, target Mass) physics.CollisionProfile {
	return physics.CollisionProfile{
		MassRatio:       softRatio(impactor, target),
		ImpulseMin:      parameter.SoftCollisionImpulseMin,
		ImpulseMax:      parameter.SoftCollisionImpulseMax,
		AngleSpread:     parameter.SoftCollisionAngleSpread,
		Mode:            physics.ImpulseAdditive,
		OffsetInfluence: 0,
	}
}

// RowMass is the target mass each combat row's knockback profiles are built with
var RowMass = [component.CombatEntityCount]Mass{
	component.CombatEntityDrain:     MassDrain,
	component.CombatEntityQuasar:    MassQuasar,
	component.CombatEntitySwarm:     MassSwarm,
	component.CombatEntityStorm:     MassStorm,
	component.CombatEntitySnakeHead: MassSnakeHead,
	component.CombatEntitySnakeBody: MassSnakeBody,
	component.CombatEntityEye:       MassEye,
}

// --- Tracer ---
var (
	TracerToDrain     = accumulate(MassTracer, MassDrain, parameter.DrainDeflectAngleSpread, OffsetNone)
	TracerToSwarm     = redirect(MassTracer, MassSwarm, parameter.SwarmDeflectAngleSpread, OffsetBody)
	TracerToQuasar    = redirect(MassTracer, MassQuasar, parameter.DrainDeflectAngleSpread, OffsetBody)
	TracerToStorm     = redirect(MassTracer, MassStorm, parameter.DrainDeflectAngleSpread, OffsetBody)
	TracerToSnakeHead = redirect(MassTracer, MassSnakeHead, parameter.DrainDeflectAngleSpread, OffsetBody)
	TracerToSnakeBody = accumulate(MassTracer, MassSnakeBody, parameter.DrainDeflectAngleSpread, OffsetNone)
	TracerToEye       = redirect(MassTracer, MassEye, parameter.DrainDeflectAngleSpread, OffsetBody)
)

// --- Shield ---
var (
	ShieldToDrain     = accumulate(MassCursor, MassDrain, parameter.DrainDeflectAngleSpread, OffsetNone)
	ShieldToSwarm     = redirect(MassCursor, MassSwarm, parameter.SwarmDeflectAngleSpread, OffsetBody)
	ShieldToQuasar    = redirect(MassCursor, MassQuasar, parameter.DrainDeflectAngleSpread, OffsetBody)
	ShieldToStorm     = redirect(MassCursor, MassStorm, parameter.DrainDeflectAngleSpread, OffsetBody)
	ShieldToSnakeHead = redirect(MassCursor, MassSnakeHead, parameter.DrainDeflectAngleSpread, OffsetBody)
	ShieldToSnakeBody = accumulate(MassCursor, MassSnakeBody, parameter.DrainDeflectAngleSpread, OffsetNone)
	ShieldToEye       = redirect(MassCursor, MassEye, parameter.DrainDeflectAngleSpread, OffsetBody)
)

// --- Explosion (also used by missile impact) ---
var (
	ExplosionToDrain     = accumulate(MassExplosion, MassDrain, parameter.DrainDeflectAngleSpread, OffsetNone)
	ExplosionToSwarm     = accumulate(MassExplosion, MassSwarm, parameter.SwarmDeflectAngleSpread, OffsetBody)
	ExplosionToQuasar    = accumulate(MassExplosion, MassQuasar, parameter.DrainDeflectAngleSpread, OffsetBody)
	ExplosionToStorm     = accumulate(MassExplosion, MassStorm, parameter.DrainDeflectAngleSpread, OffsetBody)
	ExplosionToSnakeHead = accumulate(MassExplosion, MassSnakeHead, parameter.DrainDeflectAngleSpread, OffsetBody)
	ExplosionToSnakeBody = accumulate(MassExplosion, MassSnakeBody, parameter.DrainDeflectAngleSpread, OffsetNone)
	ExplosionToEye       = accumulate(MassExplosion, MassEye, parameter.DrainDeflectAngleSpread, OffsetBody)
)

// --- Gale ---
var (
	GaleToDrain     = throw(MassDrain, parameter.DrainDeflectAngleSpread)
	GaleToSwarm     = throw(MassSwarm, parameter.SwarmDeflectAngleSpread)
	GaleToQuasar    = throw(MassQuasar, parameter.DrainDeflectAngleSpread)
	GaleToStorm     = throw(MassStorm, parameter.DrainDeflectAngleSpread)
	GaleToSnakeHead = throw(MassSnakeHead, parameter.DrainDeflectAngleSpread)
	GaleToSnakeBody = throw(MassSnakeBody, parameter.DrainDeflectAngleSpread)
	GaleToEye       = throw(MassEye, parameter.DrainDeflectAngleSpread)
	GaleToKraken    = throw(MassKraken, parameter.DrainDeflectAngleSpread)
)

// --- Dust ---
var (
	DustToDrain = accumulate(MassDust, MassDrain, parameter.DrainDeflectAngleSpread, OffsetNone)
)

// --- Soft collision (inter-species scatter) ---
var (
	SoftSwarmToSwarm   = Soft(MassSwarm, MassSwarm)
	SoftSwarmToQuasar  = Soft(MassSwarm, MassQuasar)
	SoftQuasarToSwarm  = Soft(MassQuasar, MassSwarm)
	SoftQuasarToQuasar = Soft(MassQuasar, MassQuasar)
	SoftStormToSwarm   = Soft(MassStorm, MassSwarm)
	SoftStormToQuasar  = Soft(MassStorm, MassQuasar)
	SoftPylonToSwarm   = Soft(MassPylon, MassSwarm)
	SoftPylonToQuasar  = Soft(MassPylon, MassQuasar)
)

// Kraken pushes movable species but never receives a reciprocal impulse; a data
// species' push is built from its prototype's mass
var SoftKraken = [component.SpeciesMax]physics.CollisionProfile{
	component.SpeciesDrain:  Soft(MassKraken, MassDrain),
	component.SpeciesSwarm:  Soft(MassKraken, MassSwarm),
	component.SpeciesQuasar: Soft(MassKraken, MassQuasar),
	component.SpeciesStorm:  Soft(MassKraken, MassStorm),
	component.SpeciesSnake:  Soft(MassKraken, MassSnakeHead),
	component.SpeciesEye:    Soft(MassKraken, MassEye),
}
