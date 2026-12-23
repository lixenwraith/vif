package visual

import (
	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/parameter"
)

// The sixteen colors of a text console, which 256-color mode draws for; a 256-color table names
// these to get exactly the console color it means. On a console with eight backgrounds, a bright
// entry drawn as a background shows as its normal counterpart.
const (
	ConBlack uint8 = iota
	ConRed
	ConGreen
	ConYellow
	ConBlue
	ConMagenta
	ConCyan
	ConWhite
	ConGray
	ConBrightRed
	ConBrightGreen
	ConBrightYellow
	ConBrightBlue
	ConBrightMagenta
	ConBrightCyan
	ConBrightWhite
)

// Heat256LUT holds the heat bar's ten segments, red through purple; eight backgrounds leave
// six hues in the same order
var Heat256LUT = [10]uint8{
	ConRed, ConBrightRed, ConYellow, ConBrightYellow, ConGreen,
	ConBrightGreen, ConCyan, ConBlue, ConBrightBlue, ConMagenta,
}

// Energy-based shield rims
const (
	Shield256Positive = ConBrightYellow
	Shield256Negative = ConMagenta
)

// Lightning256ColorLUT is the background per lightning color type: cyan, red, gold, green, violet
var Lightning256ColorLUT = [5]uint8{ConBrightCyan, ConBrightRed, ConBrightYellow, ConBrightGreen, ConBrightMagenta}

// Lightning256Core is the middle of a trunk, whatever color its forks are
const Lightning256Core = ConBrightWhite

// SpiritBaseOffsets color determines starting point in gradient (0-255) for spirit animation coloring
// Uses existing HeatGradientLUT, progress maps to LUT range based on base color offset
var SpiritBaseOffsets = [8]int{
	0,   // Red
	32,  // Orange
	64,  // Yellow
	96,  // Green
	128, // Cyan
	160, // Blue
	192, // Magenta
	224, // White (wrap to red)
}

// 256-color entity colors
const (
	Missile256Trail           = ConYellow
	Missile256Base            = ConBrightYellow
	Missile256HostileTrail    = ConRed
	Missile256HostileBase     = ConBrightRed
	SwarmChargeLine256Palette = ConMagenta
	// Loot256Rim is the magenta the Linux console showed its rose rim as, which reads well
	Loot256Rim        = ConBrightMagenta
	Quasar256Rim      = ConWhite
	Wraith256Rim      = ConGreen
	Bullet256StormRed = ConBrightRed
	Bullet256Player   = ConBrightBlue
)

// Landing256Blink is the landing marker's cycle, drawn as LandingMark256
var Landing256Blink = [...]uint8{ConBrightWhite, ConBrightRed, ConBrightMagenta}

// Effects the console cannot blend, drawn solid where TrueColor's blend is strong enough to show
const (
	Pulse256Positive  = ConBrightYellow
	Pulse256Negative  = ConBrightMagenta
	Pulse256Hostile   = ConRed
	Ray256Core        = ConBrightWhite
	Ray256Positive    = ConBrightYellow
	Ray256Negative    = ConBrightMagenta
	Ray256Hostile     = ConBrightRed
	Ray256Warning     = ConRed // every palette's warning line: a warning reads as one color
	QuasarZap256Idle  = ConCyan
	QuasarZap256Armed = ConRed
	// Storm256Ring marks the near storm sphere, the one that can be hit
	Storm256Ring       = ConWhite
	Storm256GreenPulse = ConBrightGreen
	Storm256Muzzle     = ConBrightYellow
	Storm256BlueGlow   = ConYellow
	Fireball256Smoke   = ConGray
	// The boosts on a console: a guard's rim, a gale's streaks, a blade's leading edge,
	// a quad's bands from fresh to spent with the piece running round them, a chain's
	// links and the ring round its shield, and a sweep's rays
	Boost256Glass     = ConBrightWhite
	Boost256Gale      = ConBrightBlue
	Boost256Blade     = ConBrightCyan
	Boost256Quad      = ConWhite
	Boost256QuadWarm  = ConBrightYellow
	Boost256QuadSpent = ConRed
	Boost256QuadPiece = ConBrightCyan
	Boost256Chain     = ConWhite
	Boost256ChainRing = ConBrightMagenta
	Boost256Sweep     = ConBrightRed
	// Effect256Threshold is the least blend alpha a solid 256-color effect cell stands for
	Effect256Threshold = 0.25
)

// The start screen in 256 colors: its page, the prompt's label and, on a console, its frame,
// and the help button's frame and label, bright since a blue line does not read on black
const (
	Start256Bg           = ConBlack
	Start256Button       = ConBrightBlue
	Start256ButtonText   = ConBrightWhite
	Start256Ghost        = ConBrightBlue
	Start256GhostText    = ConBrightBlue
	Start256Identity     = ConBrightRed
	Start256IdentityRing = ConBrightYellow
)

// Storm256Bodies is each storm sphere's flat body, by StormCircleType
var Storm256Bodies = [3]uint8{ConGreen, ConRed, ConBlue}

// Explosion256 is each explosion type's edge, mid and core color: dust, missile, eye
var Explosion256 = [3][3]uint8{
	{ConBlue, ConCyan, ConBrightCyan},
	{ConRed, ConYellow, ConBrightWhite},
	{ConMagenta, ConBrightMagenta, ConBrightWhite},
}

// WallRGB is a wall's colors as RGB for a fade to blend: a 256-color pattern wall
// holds palette indices in its colors' R bytes
func WallRGB(wall *component.WallComponent) (fg, bg color.RGB) {
	fg, bg = wall.FgColor, wall.BgColor
	if wall.Attrs&terminal.AttrFg256 != 0 {
		fg = Palette256RGB(fg.R)
	}
	if wall.Attrs&terminal.AttrBg256 != 0 {
		bg = Palette256RGB(bg.R)
	}
	return fg, bg
}

// Palette256RGB returns the xterm RGB of a 256-color index, so an RGB blend can compose
// over a palette cell; indices 0-15 take the VGA system colors
func Palette256RGB(idx uint8) color.RGB {
	switch {
	case idx >= 232:
		v := 8 + 10*(idx-232)
		return color.RGB{R: v, G: v, B: v}
	case idx >= 16:
		r, g, b := color.CubeRGB256(idx)
		return color.RGB{R: cubeLevel(r), G: cubeLevel(g), B: cubeLevel(b)}
	}
	lo, hi := uint8(0), uint8(0xaa)
	if idx >= 8 {
		lo, hi = 0x55, 0xff
	}
	channel := func(bit uint8) uint8 {
		if idx&bit != 0 {
			return hi
		}
		return lo
	}
	return color.RGB{R: channel(1), G: channel(2), B: channel(4)}
}

// cubeLevel maps an xterm color cube coordinate (0-5) to its channel value
func cubeLevel(l uint8) uint8 {
	if l == 0 {
		return 0
	}
	return 55 + 40*l
}

// ConsoleKind256 is RgbConsoleKind on a text console, each kind its own entry, and
// ConsoleStamp256 its stamps
var ConsoleKind256 = [parameter.StatusKindCount]uint8{
	parameter.StatusNotice:   ConWhite,
	parameter.StatusProgress: ConWhite,
	parameter.StatusInput:    ConBrightCyan,
	parameter.StatusError:    ConBrightRed,
	parameter.StatusAlert:    ConBrightYellow,
	parameter.StatusAnnounce: StatusAnnounce256,
	parameter.StatusGoal:     ConWhite,
}

const ConsoleStamp256 = ConGray

// An announcement on a text console, as RgbStatusAnnounce and its band are: sixteen
// entries blend nothing, so its band steps from one to the next
const (
	StatusAnnounce256      = ConYellow
	StatusAnnounceMid256   = ConBrightYellow
	StatusAnnounceCrest256 = ConBrightGreen
)
