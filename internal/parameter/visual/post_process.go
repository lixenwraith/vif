package visual

import (
	"time"

	"github.com/lixenwraith/color"
)

// Strobe envelope configuration
const (
	// StrobeRiseRatio is the fraction of duration spent rising to peak intensity
	StrobeRiseRatio = 0.2
	// StrobeDecayRatio is the fraction of duration spent decaying from peak
	StrobeDecayRatio = 0.8
	// StrobeDefaultDuration is the default value used if no duration supplied in payload (not 0)
	StrobeDefaultDuration = 500 * time.Millisecond
)

// Grayout configuration
const (
	GrayoutDuration = 1 * time.Second // Unused, logic commented out in transient system to be wired in if needed
	GrayoutMask     = MaskGlyph
)

// Sight: the light a cursor carries is gone SightReach cells out, and SightLit is
// the light a map lit whole lies under. A move of up to SightStepReach cells along
// one axis between frames is the walk going on. A trail draws its cells as
// SightTrailRune and its first, where the walk began, as SightStartRune. A cell
// the light leaves fades from full light over SightFade.
const (
	SightReach     = 44
	SightLit       = 0.8
	SightStepReach = 8
	SightTrailRune = '·'
	SightStartRune = '■'
	SightFade      = 600 * time.Millisecond
)

// A focused light flows into the way its cursor walks: it keeps SightLeanPool of
// its reach round the cursor and gains SightLeanAhead times it ahead, which holds
// its area, whole within SightLeanFull of that way, a cosine, and eased back to the
// pool by SightLeanSoft. The cursor walks for SightWalkHold after a step, and the
// light follows its way, and settles back round it, by SightLeanEase.
const (
	SightLeanPool  = 0.35
	SightLeanAhead = 1.68
	SightLeanFull  = 0.707 // 45 degrees either side
	SightLeanSoft  = 0.259 // 75 degrees
	SightWalkHold  = 700 * time.Millisecond
	SightLeanEase  = 250 * time.Millisecond
	SightLeanStill = 0.01 // a lean this slight is none
)

// The ground under the light is RgbSightFloor, SightAmbient of it in the dark, leaning
// SightDusk of the way to RgbSightDark there, in tiles of SightTileW by SightTileH
// cells, every other one SightTileDim as bright
const (
	SightAmbient = 0.13
	SightDusk    = 0.5
	SightTileW   = 4
	SightTileH   = 2
	SightTileDim = 0.88
)

// A wall under the light shows SightWallBase of its color and SightWallTop more at
// the light's whole, SightWallRim more again on the side the light falls on, which
// carries SightWallDepth of itself a cell further into the block
const (
	SightWallBase  = 0.3
	SightWallTop   = 0.75
	SightWallRim   = 0.5
	SightWallDepth = 0.75
)

var (
	RgbSightFloor = color.RGB{R: 150, G: 140, B: 120}
	RgbSightDark  = color.RGB{R: 14, G: 20, B: 44}
	RgbSightTrail = color.RGB{R: 255, G: 226, B: 168}
	RgbSightStart = color.RGB{R: 255, G: 190, B: 60}
)

// Dim configuration
const (
	DimFactor = 0.5
	DimMask   = MaskAll ^ MaskUI
)

// Background dimming under a foreground rune, while the player keeps it on
const (
	OcclusionDimFactor = 0.8 // Bg intensity multiplier under foreground chars
	OcclusionDimMask   = MaskTransient | MaskGlyph
)

// A coarse effect background (RenderBuffer.SetCoarseBg) in a true color frame takes
// the xterm color within CoarseBgPaletteDE of it (CIELAB), else its level of
// CoarseBgStep a channel: a glow then goes out in runs of one short SGR
const (
	CoarseBgPaletteDE = 8
	CoarseBgStep      = 16
)
