package visual

import (
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
)

// The shape every trail shares
const (
	// TrailSteps is how many flat steps a passed cell fades in, a write to the terminal each
	TrailSteps = 6
	// TrailLength is the cells a trail runs at most, which a fast head cuts its Life to
	TrailLength = 16.0
	// TrailRagged is the share of its length a particle's trail may fall short by
	TrailRagged = 0.6
	// TrailBare is how many particles of 256 leave no trail, so a wave falls in streaks
	TrailBare = 112
)

// TrailLook is how a falling particle draws in truecolor: its head, then the cells it
// passed, a color and the runes to draw from at each step of their fade
type TrailLook struct {
	Head  color.RGB
	Life  float64 // seconds a passed cell glows
	Fg    [TrailSteps]color.RGB
	Runes [TrailSteps]string // ASCII
}

const trailRunes = "0123456789ABCDEFXZ:=*+<>|#$%&@"

// TrailLooks is each behavior's trail; one with no Life leaves none and draws as a sigil.
// Decay rusts, its letters breaking into symbols and then specks; blossom rains upward.
var TrailLooks = [component.ParticleBehaviorCount]TrailLook{
	component.ParticleDecay: {
		Head:  color.RGB{R: 176, G: 255, B: 244},
		Life:  1.25,
		Fg:    [TrailSteps]color.RGB{{R: 44, G: 218, B: 206}, {R: 4, G: 156, B: 150}, {R: 18, G: 108, B: 104}, {R: 134, G: 78, B: 36}, {R: 92, G: 55, B: 35}, {R: 52, G: 39, B: 38}},
		Runes: [TrailSteps]string{trailRunes, trailRunes, "XZ%#*+=<>", "%#*+=;", ":;.", ".,"},
	},
	component.ParticleBlossom: {
		Head:  color.RGB{R: 255, G: 224, B: 236},
		Life:  1.15,
		Fg:    [TrailSteps]color.RGB{{R: 250, G: 160, B: 196}, {R: 227, G: 117, B: 166}, {R: 175, G: 84, B: 135}, {R: 122, G: 61, B: 104}, {R: 79, G: 46, B: 77}, {R: 48, G: 36, B: 55}},
		Runes: [TrailSteps]string{trailRunes, trailRunes, trailRunes, trailRunes, trailRunes, trailRunes},
	},
}
