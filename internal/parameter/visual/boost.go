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
// the light falls and a glint crossing it every BoostGuardGlintPeriod.
const (
	BoostGuardMargin      = 1.0
	BoostGuardBody        = 0.40
	BoostGuardThick       = 0.30
	BoostGuardRim         = 0.95
	BoostGuardGlintPeriod = 1400 * time.Millisecond
)

// A guard cracks from BoostGuardCrackDelay after it lights, or BoostGuardCrackLatest
// of its time at the latest, to its end, when its cracks reach BoostGuardCrackRim of
// its radius. Each time it lights, BoostGuardCracksMin to Max cracks run out from its
// middle, BoostGuardCrackSpread of their even spacing off it; a peer's falling back
// BoostGuardRelit is no relight.
const (
	BoostGuardCrackDelay  = 500 * time.Millisecond
	BoostGuardCrackLatest = 0.8
	BoostGuardCrackRim    = 0.93
	BoostGuardCracksMin   = 8
	BoostGuardCracksMax   = 10
	BoostGuardCrackSpread = 0.35
	BoostGuardRelit       = 0.1
)

// A crack runs in BoostGuardCrackStep column steps, each turned off its heading by
// up to BoostGuardCrackTurn radians more, keeping BoostGuardCrackCalm of the last
// turn. Up to BoostGuardCrackBranches branches leave it between BoostGuardBranchFrom
// and To of its way, Narrow to Wide radians off it, running BoostGuardBranchShort to
// all of what it has left to run, and branch again, BoostGuardCrackDepth deep.
const (
	BoostGuardCrackStep     = 0.8
	BoostGuardCrackTurn     = 0.45
	BoostGuardCrackCalm     = 0.5
	BoostGuardCrackBranches = 2
	BoostGuardCrackDepth    = 2
	BoostGuardBranchFrom    = 0.3
	BoostGuardBranchTo      = 0.7
	BoostGuardBranchNarrow  = 0.45
	BoostGuardBranchWide    = 0.9
	BoostGuardBranchShort   = 0.5
)

// A gale's blades are pale air, white along the edge that leads BoostGaleEdge columns
// deep and in shade over the BoostGaleShade of their width that trails. They are
// clear within BoostGaleClear shield radii of the cursor and whole past
// BoostGaleWhole, in BoostGaleFades steps between, so its shield shows through them.
const (
	BoostGaleEdge  = 1.3
	BoostGaleShade = 0.3
	BoostGaleClear = 0.45
	BoostGaleWhole = 1.0
	BoostGaleFades = 5
)

// A blade is a crescent on its circle, BoostBladeThick of its width thick at its
// middle, shaking BoostBladeShake columns in and out BoostBladeShakeHz times a
// second. Its middle is white out to BoostBladeCore of its thickness and it is
// whole out to BoostBladeBody; its light trails BoostBladeTail radians back.
const (
	BoostBladeThick   = 1.7
	BoostBladeShake   = 0.35
	BoostBladeShakeHz = 31.0
	BoostBladeCore    = 0.4
	BoostBladeBody    = 0.72
	BoostBladeTail    = 0.6
)

// A quad's two bands lie across the front of a sphere BoostQuadMargin columns past
// the shield and cross where it is nearest the eye, each BoostQuadWidth of its
// radius either side of its line, a ring from BoostQuadRingIn to BoostQuadRingOut
// of the radius round the crossing. A cyan piece BoostQuadPiece radians long runs
// each band, BoostQuadTurnsFrom turns a second as the quad lights to BoostQuadTurnsTo.
const (
	BoostQuadMargin    = 0.5
	BoostQuadWidth     = 0.16
	BoostQuadRingIn    = 0.20
	BoostQuadRingOut   = 0.38
	BoostQuadPiece     = 0.42
	BoostQuadTurnsFrom = 0.35
	BoostQuadTurnsTo   = 2.4
	// BoostQuadSteps is the steps the bands' color takes from fresh to spent
	BoostQuadSteps = 32
)

// A lit chain rings its shield from BoostChainRingIn to BoostChainRingOut columns
// past it with a link for each throw it has left, each BoostChainLink of its sixth
// of the ring, the ring turning once each BoostChainRingTurn
const (
	BoostChainRingIn   = 1.0
	BoostChainRingOut  = 2.2
	BoostChainLink     = 0.5
	BoostChainRingTurn = 4 * time.Second
)

// A sweep's ray is its core at full light and its sides at BoostSweepSides of it.
// Dark beads run out along it from its cursor, BoostSweepPiece columns long at half
// their darkness, BoostSweepPieceGap columns apart, BoostSweepPieceSpeed a second.
const (
	BoostSweepSides      = 0.5
	BoostSweepPiece      = 4.0
	BoostSweepPieceGap   = 24.0
	BoostSweepPieceSpeed = 60.0
)

// BoostImbue is the share of a quad's cyan a tracer it scales takes, pulsing along
// its trail every BoostImbuePeriod
const (
	BoostImbue       = 0.55
	BoostImbuePeriod = 240 * time.Millisecond
)
