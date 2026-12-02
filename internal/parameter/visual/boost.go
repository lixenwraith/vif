package visual

import (
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
)

// BoostLook is what a boost kind leaves as it ends: shards in Shard (Shard256 on a
// console) bursting from the outline Outline columns past its cursor's shield; a
// zero Outline leaves none
type BoostLook struct {
	Outline  float64
	Shard    color.RGB
	Shard256 uint8
}

// BoostLooks is indexed by component.BoostKind
var BoostLooks = [component.BoostKindCount]BoostLook{
	component.BoostGuard: {Outline: BoostGuardMargin, Shard: RgbBoostGlassRim, Shard256: Boost256Glass},
	component.BoostQuad:  {Outline: BoostQuadMargin, Shard: RgbBoostQuadShard, Shard256: Boost256Quad},
}

// BoostChainLinks are a chain's links in turn from its cursor out, which the dust
// it leaves keeps
var BoostChainLinks = [...]rune{'O', '='}

// BoostHalfMin is the opacity under which a half-cell sample leaves the glyph its
// cell shows standing, its cell taking the two samples' mean, as a cell does whose
// samples lie within BoostHalfStep a channel of each other
const (
	BoostHalfMin  = 0.45
	BoostHalfStep = 12
)

// A guard is a glass dome BoostGuardMargin columns past the shield it stands over:
// a body thin at its middle and thick at its rim, a bright rim, a highlight where
// the light falls and a glint crossing it every BoostGuardGlintPeriod. Over the
// last share of its time past BoostGuardCrackFrom, BoostGuardCracks cracks run out
// from where it will give.
const (
	BoostGuardMargin      = 1.0
	BoostGuardBody        = 0.40
	BoostGuardThick       = 0.30
	BoostGuardRim         = 0.95
	BoostGuardGlintPeriod = 1400 * time.Millisecond
	BoostGuardCrackFrom   = 0.72
	BoostGuardCracks      = 7
)

// A gale's vanes are sand, pale along the edge that leads; between them a light
// pulses every BoostGalePulse, from BoostGaleGlowMin to BoostGaleGlowMax of its
// color, nearly clear
const (
	BoostGalePulse   = 1300 * time.Millisecond
	BoostGaleGlowMin = 0.05
	BoostGaleGlowMax = 0.15
)

// A blade is a crescent on its circle, shaking BoostBladeShake columns in and out
// BoostBladeShakeHz times a second, its light trailing BoostBladeTail radians back
const (
	BoostBladeShake   = 0.35
	BoostBladeShakeHz = 31.0
	BoostBladeTail    = 0.8
)

// A quad's two bands ride a sphere BoostQuadMargin columns past the shield, each
// BoostQuadWidth of its radius either side of a great circle, tilted
// BoostQuadTilt toward the eye so the pair cross above the middle in front and
// below it behind. A cyan piece BoostQuadPiece radians long runs round each, from
// BoostQuadTurnsFrom turns a second as the quad lights to BoostQuadTurnsTo as it ends.
const (
	BoostQuadMargin    = 0.5
	BoostQuadWidth     = 0.24
	BoostQuadTilt      = 0.30
	BoostQuadPiece     = 0.42
	BoostQuadTurnsFrom = 0.35
	BoostQuadTurnsTo   = 2.4
	// BoostQuadBack is the light the bands' far halves keep, seen through the sphere
	BoostQuadBack = 0.42
)

// A sweep's ray is its core at full light and its sides at BoostSweepSides of it.
// Cyan pulses BoostSweepPiece cells long run out along it from its cursor,
// BoostSweepPieceGap cells apart, BoostSweepPieceSpeed cells a second.
const (
	BoostSweepSides      = 0.5
	BoostSweepPiece      = 3.0
	BoostSweepPieceGap   = 26.0
	BoostSweepPieceSpeed = 170.0
)

// BoostImbue is the share of a quad's cyan a tracer it scales takes, pulsing along
// its trail every BoostImbuePeriod
const (
	BoostImbue       = 0.55
	BoostImbuePeriod = 240 * time.Millisecond
)
