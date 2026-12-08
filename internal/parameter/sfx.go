package parameter

import "github.com/lixenwraith/audio/model"

// SfxSet is the game's sfx table: the sound each effect Go emits plays. The zero
// value is model.SoundNone, which Play counts as a bad-ID rejection, so
// AudioService.Start treats an unresolved table as fatal. Written once there before
// the tick and render goroutines exist, read-only afterward: no lock on the emit path.
type SfxSet struct {
	Error     model.SoundID
	Bell      model.SoundID
	Whoosh    model.SoundID
	Coin      model.SoundID
	Shield    model.SoundID
	Zap       model.SoundID
	Crackle   model.SoundID
	MetalHit  model.SoundID
	Explosion model.SoundID
	Bullet    model.SoundID
	Ring      model.SoundID
}

// The drone slots Go holds sounds in, of the engine's eight; a scenario's own
// start at DroneScenario. A slot nobody asks for again is let go after
// DroneLeaseTicks, so a drone ends with whatever held it.
const (
	DroneGoldHum uint8 = iota
	DroneGoldResonance
	DroneScenario

	DroneLeaseTicks = 4
)

// The sounds those slots hold. A drone is asked for by name: its request comes
// every tick, and Sfx is written again by each App that starts in a process.
const (
	SoundHum       = "hum"
	SoundResonance = "resonance"
)

// Sfx is the resolved table. Emit sites read it at emit time, never cache a field
// at construction: manifest.BuildSystems runs before Hub.StartAll resolves it.
var Sfx SfxSet
