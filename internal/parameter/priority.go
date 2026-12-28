package parameter

// System execution priorities are a contiguous, deterministic order; lower runs
// first. Inline comments call out the non-obvious producer/consumer constraints.
const (
	PriorityNetwork int = iota // Before every consumer: a peer's crossing must be queued for this tick's settle
	PriorityTimer              // Before every owner reads a countdown it armed
	PriorityCursor
	PriorityCamera
	PriorityShield
	PriorityHeat
	PriorityEnergy
	PriorityBoost
	PriorityWeapon
	PriorityTyping    // After boost, before composite
	PriorityComposite // After boost, before spawning systems (position sync)
	PriorityWall      // After composite
	PriorityGlyph
	PriorityNugget
	PriorityPickup
	PriorityGold
	PriorityExplosion
	PriorityFuse       // After Explosion, before Drain and every system that stands a landing, which this may refuse
	PrioritySpirit     // After Fuse, before Drain
	PriorityNavigation // Before systems that move entities
	PrioritySoftCollision
	PriorityEnvironment // Applies external forces before every species integrator
	PriorityDrain
	PriorityMaterialize // After Drain
	PriorityQuasar      // After Drain
	PrioritySnake       // After Quasar
	PrioritySwarm       // After Drain
	PriorityStorm       // After Swarm
	PriorityKraken      // After Storm
	PriorityDevourer    // After Kraken
	PriorityBehavior    // After Kraken
	PriorityPylon       // After Kraken
	PriorityTower       // Before Eye
	PrioritySquare      // After Swarm, whose bodies its blocks meet where they stand

	PriorityGateway // After Tower, before Eye — spawns eyes for the tick
	PriorityEye     // After Gateway
	PriorityMount   // After every host species: a host arms its mount before the mount fires
	PriorityPulse   // After Mount, so a pulse strikes from the tick it is fired
	PriorityCombat
	PriorityLoot      // After species entities and combat
	PriorityParticle  // After Kraken, whose spin and charge pull decay particles
	PriorityLightning // After Quasar
	PriorityMissile   // After Weapon
	PriorityBullet    // After Mount and Storm, which request bullets
	PriorityFlash
	PriorityFadeout
	PriorityUI
	PriorityEffect
	PriorityMarker // Before splash, after game logic
	PriorityButton
	PrioritySplash       // After game logic, before rendering
	PriorityMotionMarker // After game logic and splash, before rendering
	PriorityDeath        // After game logic
	PriorityAdaptation   // Before genetic
	PriorityGenetic      // After death, observes entity lifecycle
	PriorityDiagnostics  // After all others, telemetry collection
)
