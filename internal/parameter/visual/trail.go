package visual

import (
	"fmt"
	"math"
	"os"
	"sync/atomic"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
)

// TrailSteps is how many flat steps a trail cell fades in, a write to the terminal each
const TrailSteps = 6

// TrailStep is one step of a cell's fade. A cell in AltShare of them draws Alt's runes
// and color instead.
type TrailStep struct {
	Fg, AltFg  color.RGB
	Runes, Alt []rune
}

// TrailLook is how a falling particle and the cells it passed draw in truecolor
type TrailLook struct {
	Name     string
	HeadFg   color.RGB
	Head     []rune  // nil draws the particle's own rune
	Life     float64 // seconds a passed cell glows
	Length   float64 // cells a trail runs at most, which shortens Life for a fast head
	Ragged   float64 // the share of its life a particle's trail may fall short by
	Mutates  bool    // each step draws its rune anew
	ByRow    bool    // the row picks the rune, not chance, each column from its own
	Hush     bool    // no trail beside a typeable glyph, so words keep their margins
	Keep     uint8   // of 256 passed cells, how many light; 0 is all
	AltShare uint8   // of 256 lit cells, how many draw Alt
	Bare     uint8   // of 256 particles, how many light those cells alone
	Sway     float64 // columns a lit cell strays, growing with its age
	SwayRate float64 // radians a second
	Sink     float64 // rows a second a lit cell falls
	Along    []rune  // on a cell crossed sideways, in Runes' place
	Steps    [TrailSteps]TrailStep
}

// Lights reports whether the particle hashed as id lights the cell seeded seed
func (l *TrailLook) Lights(seed, id uint32) bool {
	return (l.Keep == 0 || uint8(seed>>12) < l.Keep) && (l.Bare == 0 || uint8(id>>8) >= l.Bare || uint8(seed>>20) < l.AltShare)
}

// Cell is what a lit cell draws at a step of its fade
func (l *TrailLook) Cell(step int, seed uint32, upright bool) (rune, color.RGB) {
	s := &l.Steps[step]
	runes, fg, pick := s.Runes, s.Fg, seed
	switch {
	case l.AltShare != 0 && uint8(seed>>20) < l.AltShare:
		runes, fg = s.Alt, s.AltFg
	case !upright && l.Along != nil:
		runes = l.Along
	case l.Mutates:
		pick = TrailHash(seed + uint32(step)*0x9E3779B9)
	}
	return runes[pick%uint32(len(runes))], fg
}

// TrailHash scatters x, so what a trail draws by chance is the same every frame
func TrailHash(x uint32) uint32 {
	x = (x ^ x>>16) * 0x45d9f3b
	x = (x ^ x>>16) * 0x45d9f3b
	return x ^ x>>16
}

func runes(s string) []rune {
	if s == "" {
		return nil
	}
	return []rune(s)
}

// ramp is colors laid over a trail's steps, the last step short of the background;
// bend below 1 leaves the first colors sooner
func ramp(bend float64, colors ...color.RGB) (out [TrailSteps]color.RGB) {
	colors = append(colors, RgbBackground)
	for i := range out {
		at := math.Pow(float64(i)/TrailSteps, bend) * float64(len(colors)-1)
		j := int(at)
		out[i] = color.Lerp(colors[j], colors[j+1], at-float64(j))
	}
	return out
}

const rainRunes = "0123456789ABCDEFXZ:=*+<>|#$%&@"

func c(r, g, b uint8) color.RGB { return color.RGB{R: r, G: g, B: b} }

func (l *TrailLook) fg(cs [TrailSteps]color.RGB) *TrailLook {
	for i := range l.Steps {
		l.Steps[i].Fg = cs[i]
	}
	return l
}

func (l *TrailLook) altFg(cs [TrailSteps]color.RGB) *TrailLook {
	for i := range l.Steps {
		l.Steps[i].AltFg = cs[i]
	}
	return l
}

func (l *TrailLook) runes(s ...string) *TrailLook {
	for i := range l.Steps {
		l.Steps[i].Runes = runes(s[i*len(s)/TrailSteps])
	}
	return l
}

func (l *TrailLook) alt(s ...string) *TrailLook {
	for i := range l.Steps {
		l.Steps[i].Alt = runes(s[i*len(s)/TrailSteps])
	}
	return l
}

var DecayLooks = []*TrailLook{nil,
	(&TrailLook{Name: "teal rain", HeadFg: c(176, 255, 244), Life: 1.15, Length: 16, Ragged: 0.6, Bare: 112, Mutates: true}).
		fg(ramp(1, c(44, 218, 206), c(0, 168, 162), c(0, 116, 119), c(8, 78, 87), c(18, 48, 60))).
		runes(rainRunes),
	(&TrailLook{Name: "corrosion", HeadFg: c(176, 255, 244), Life: 1.25, Length: 16, Ragged: 0.6, Bare: 112, Mutates: true}).
		fg([TrailSteps]color.RGB{c(44, 218, 206), c(4, 156, 150), c(18, 108, 104), c(134, 78, 36), c(92, 55, 35), c(52, 39, 38)}).
		runes(rainRunes, rainRunes, "XZ%#*+=<>", "%#*+=;", ":;.", ".,"),
	(&TrailLook{Name: "green rain", HeadFg: c(214, 255, 220), Life: 1.15, Length: 16, Ragged: 0.6, Bare: 112, Mutates: true}).
		fg(ramp(1, c(40, 255, 90), c(28, 190, 72), c(26, 122, 58), c(24, 74, 48), c(24, 46, 44))).
		runes(rainRunes),
}

var BlossomLooks = []*TrailLook{nil,
	(&TrailLook{Name: "vine", HeadFg: c(255, 214, 228), Head: runes("❖"), Life: 2, Length: 22, Ragged: 0.4, AltShare: 56, Bare: 128, Along: runes("─")}).
		fg(ramp(0.9, c(196, 226, 160), c(132, 172, 116), c(88, 122, 88), c(56, 82, 68), c(36, 52, 50))).
		runes("│", "│", "│", "┆", "┆", "┊").
		altFg([TrailSteps]color.RGB{c(214, 226, 178), c(255, 206, 218), c(255, 226, 236), c(255, 166, 200), c(198, 98, 148), c(96, 54, 88)}).
		alt("∘", "⋄", "❖", "❖", "◇", "⋄"),
	(&TrailLook{Name: "petals", HeadFg: c(255, 236, 242), Head: runes("❖"), Life: 2.2, Length: 28, Ragged: 0.5, Keep: 72,
		Sway: 1.2, SwayRate: 3, Sink: 1.6}).
		fg(ramp(0.8, c(255, 206, 220), c(255, 160, 194), c(214, 108, 156), c(128, 66, 108), c(66, 42, 66))).
		runes("❖", "◆", "◆⋄", "⋄", "∘", "·"),
	(&TrailLook{Name: "bloom", HeadFg: c(224, 250, 200), Head: runes("∘"), Life: 1.9, Length: 22, Ragged: 0.4, AltShare: 80, Bare: 96}).
		fg([TrailSteps]color.RGB{c(176, 224, 150), c(130, 170, 114), c(96, 126, 92), c(72, 94, 77), c(52, 68, 62), c(36, 45, 49)}).
		runes("·").
		altFg([TrailSteps]color.RGB{c(200, 230, 165), c(255, 206, 218), c(255, 230, 239), c(255, 168, 201), c(192, 95, 145), c(92, 52, 86)}).
		alt("∘", "⋄", "❖", "❖", "◇", "⋄"),
	(&TrailLook{Name: "pink rain", HeadFg: c(255, 224, 236), Life: 1.15, Length: 16, Ragged: 0.6, Bare: 112, Mutates: true}).
		fg(ramp(1, c(250, 160, 196), c(222, 108, 160), c(152, 72, 122), c(92, 50, 86), c(52, 38, 58))).
		runes(rainRunes),
}

// The look each behavior draws with, 0 the plain sigil: an experiment's switch, set by
// `:trail <decay> <blossom>` and VIF_TRAIL=<decay>:<blossom>
var decayLook, blossomLook atomic.Int32

func init() {
	d, b := 1, 1
	fmt.Sscanf(os.Getenv("VIF_TRAIL"), "%d:%d", &d, &b)
	SetTrailLooks(d, b)
}

func SetTrailLooks(d, b int) bool {
	if d < 0 || d >= len(DecayLooks) || b < 0 || b >= len(BlossomLooks) {
		return false
	}
	decayLook.Store(int32(d))
	blossomLook.Store(int32(b))
	return true
}

func TrailLookOf(b component.ParticleBehavior) *TrailLook {
	switch b {
	case component.ParticleDecay:
		return DecayLooks[decayLook.Load()]
	case component.ParticleBlossom:
		return BlossomLooks[blossomLook.Load()]
	}
	return nil
}
