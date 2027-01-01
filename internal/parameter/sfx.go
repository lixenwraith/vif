package parameter

// The sounds Go asks for, by the names the bank gives them; sfxTable has each one's level
// and shape. A name is resolved by the audio system that plays it and kept nowhere, since a
// process holds several runs, a player's and each bot's, and one's start would write what
// another's tick reads.
const (
	SoundError     = "error"
	SoundBell      = "bell"
	SoundWhoosh    = "whoosh"
	SoundCoin      = "coin"
	SoundShield    = "shield"
	SoundZap       = "zap"
	SoundCrackle   = "crackle"
	SoundMetalHit  = "metalhit"
	SoundExplosion = "explosion"
	SoundBullet    = "bullet"
	SoundRing      = "ring"
	SoundHum       = "hum"       // held in a drone slot
	SoundResonance = "resonance" // held in a drone slot
)

// The drone slots Go holds sounds in, of the engine's DroneSlots; a scenario's own
// start at DroneScenario. A slot nobody asks for again is let go after
// DroneLeaseTicks, so a drone ends with whatever held it.
const (
	DroneGoldHum uint8 = iota
	DroneGoldResonance
	DroneScenario

	DroneSlots      = 8
	DroneLeaseTicks = 4
)
