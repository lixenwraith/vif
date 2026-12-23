package visual

import (
	"github.com/lixenwraith/vif/internal/component"
)

// LootWindUpBeat is how much of its light a drop's rune loses once a turn of its glow
// as its life runs out, none till its last parameter.LootGlowWindUp
const LootWindUpBeat = 0.8

// A fireball starts FireballSeed columns in radius, a drop's halo, and swells fast and
// then slowly, by FireballSwell's exponential. Turbulence of FireballKnots knots a
// radius eats its edge FireballRagged of the radius deep, either way, and rises
// FireballRise knots through its time.
const (
	FireballSeed   = 2.5
	FireballSwell  = 4.5
	FireballKnots  = 3.0
	FireballRagged = 0.42
	FireballRise   = 1.0
)

// It is solid FireballRim of its radius in from its edge and has FireballMantle of its
// heat there, FireballHeart at its middle. The heat goes slowly and then fast, by
// FireballCool's power, and is gone by FireballBurn of its time.
const (
	FireballRim    = 0.5
	FireballMantle = 0.7
	FireballHeart  = 1.15
	FireballCool   = 1.6
	FireballBurn   = 0.75
)

// It draws in FireballTones flat tones, white the hottest: its color at FireballHot,
// its glow at FireballGlow and deepened at FireballDeep, then dark. Cooler than those
// is smoke, which breaks up from FireballThin of its time on, into fewer wisps the
// higher FireballWisp. A console's glyphs thin to FireballEmber of their density.
const (
	FireballTones = 10
	FireballHot   = 7
	FireballGlow  = 6
	FireballDeep  = 4
	FireballThin  = 0.62
	FireballWisp  = 1.3
	FireballEmber = 0.4
)

// LootVisuals is the code kinds' looks, indexed by LootType. Weapon loot is
// lettered for its attack (Lightning, Missile, Pulse, Bullet, Ray, Tracer), the
// name players use.
var LootVisuals = [component.LootCount]component.LootLook{
	component.LootRod: {
		Rune:  'L',
		Color: RgbOrbRod,
		Glow:  RgbLootRodGlow,
	},
	component.LootLauncher: {
		Rune:  'M',
		Color: RgbOrbLauncher,
		Glow:  RgbLootLauncherGlow,
	},
	component.LootDisruptor: {
		Rune:  'P',
		Color: RgbOrbDisruptor,
		Glow:  RgbLootDisruptorGlow,
	},
	component.LootTurret: {
		Rune:  'B',
		Color: RgbOrbTurret,
		Glow:  RgbLootTurretGlow,
	},
	component.LootEmitter: {
		Rune:  'R',
		Color: RgbOrbEmitter,
		Glow:  RgbLootEmitterGlow,
	},
	component.LootGun: {
		Rune:  'T',
		Color: RgbTracerPositive,
		Glow:  RgbLootGunGlow,
	},
	component.LootHeat: {
		Rune:  'H',
		Color: RgbLootHeatSigil,
		Glow:  RgbLootHeatGlow,
	},
	component.LootEnergy: {
		Rune:  'E',
		Color: RgbLootEnergySigil,
		Glow:  RgbLootEnergyGlow,
	},
	// Boost loot is lettered for its kind, but the blade: the turret's bullets hold
	// B, which leaves it a knife's K
	component.LootGale: {
		Rune:  'G',
		Color: RgbBoostGale,
		Glow:  RgbBoostGaleShade,
	},
	component.LootBlade: {
		Rune:  'K',
		Color: RgbBoostBladeEdge,
		Glow:  RgbBoostBladeSteel,
	},
	component.LootQuad: {
		Rune:  'Q',
		Color: RgbBoostQuadPiece,
		Glow:  RgbBoostQuadWarm,
	},
	component.LootChain: {
		Rune:  'C',
		Color: RgbBoostChainGlint,
		Glow:  RgbBoostChain,
	},
	component.LootSweep: {
		Rune:  'S',
		Color: RgbBoostSweepCore,
		Glow:  RgbBoostSweepCore,
	},
}
