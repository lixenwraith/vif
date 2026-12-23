package visual

import (
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
)

// BoostLook is how a boost kind's look comes and goes on the game clock, however long
// it burns: in over In from its lighting, out over Out to its end, steady between. One
// with an Outline ends in shards in Shard (Shard256 on a console), bursting from that
// many columns past its cursor's shield.
type BoostLook struct {
	In, Out  time.Duration
	Outline  float64
	Shard    color.RGB
	Shard256 uint8
}

// BoostLooks is indexed by component.BoostKind. A guard stands whole over its In and
// cracks over its Out; a quad warms over the one and is spent over the other.
var BoostLooks = [component.BoostKindCount]BoostLook{
	component.BoostGuard: {In: 500 * time.Millisecond, Out: 2500 * time.Millisecond,
		Outline: BoostGuardMargin, Shard: RgbBoostGlassRim, Shard256: Boost256Glass},
	component.BoostGale:  {In: 500 * time.Millisecond, Out: 500 * time.Millisecond},
	component.BoostBlade: {In: 150 * time.Millisecond, Out: 300 * time.Millisecond},
	component.BoostQuad: {In: 5 * time.Second, Out: 5 * time.Second,
		Outline: BoostQuadMargin, Shard: RgbBoostQuadShard, Shard256: Boost256Quad},
	component.BoostSweep: {In: 250 * time.Millisecond, Out: 500 * time.Millisecond},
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

// A guard's cracks reach BoostGuardCrackRim of its radius as it ends. Each time it
// lights, BoostGuardCracksMin to Max cracks run out from its middle,
// BoostGuardCrackSpread of their even spacing off it; a peer's falling back
// BoostGuardRelit is no relight.
const (
	BoostGuardCrackRim    = 0.93
	BoostGuardCracksMin   = 8
	BoostGuardCracksMax   = 10
	BoostGuardCrackSpread = 0.35
	BoostGuardRelit       = 300 * time.Millisecond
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

// A gale's arms are a hint of cloud, BoostGaleBand of the way from one to the next at
// BoostGaleCloud opacity, over which streaks of pale air wind: BoostGaleStreaks for
// each column of its reach, up to BoostGaleAlpha at an arm's edge and BoostGaleCalm of
// that between arms, in BoostGaleTones steps, none within BoostGaleEye columns of the
// shield
const (
	BoostGaleEye     = 1.5
	BoostGaleBand    = 0.42
	BoostGaleCloud   = 0.07
	BoostGaleStreaks = 1.7
	BoostGaleAlpha   = 0.45
	BoostGaleCalm    = 0.34
	BoostGaleTones   = 3
	// BoostGaleStep is how often the wind moves: at sixty frames a second, moving with
	// each sent a terminal half as much again
	BoostGaleStep = time.Second / 30
)

// A gale's streak winds in for BoostGaleLifeMin to Max seconds, BoostGalePitch radians
// off the circle, at BoostGaleSpeed columns a second by the shield and slower as it is
// farther out; it shows the way it came in the last BoostGaleTail seconds, no less than
// BoostGaleShort columns of it and no more than BoostGaleLong
const (
	BoostGaleLifeMin = 1.6
	BoostGaleLifeMax = 3.0
	BoostGalePitch   = 0.25
	BoostGaleSpeed   = 60.0
	BoostGaleTail    = 0.4
	BoostGaleShort   = 8.0
	BoostGaleLong    = 20.0
)

// A blade is dense air: its leading edge, BoostBladeEdge radians deep, what it turns in
// a sixtieth of a second, so the edges of two frames meet, its body and the
// BoostBladeShade of its width that trails, each under BoostHalfMin, so text shows. It
// is clear within BoostBladeClear shield radii and whole past BoostBladeWhole, in
// BoostBladeFades steps between, and comes and goes in BoostBladeSteps.
const (
	BoostBladeEdge       = 0.105
	BoostBladeShade      = 0.35
	BoostBladeClear      = 0.9
	BoostBladeWhole      = 2.0
	BoostBladeFades      = 5
	BoostBladeSteps      = 3
	BoostBladeEdgeAlpha  = 0.44
	BoostBladeBodyAlpha  = 0.24
	BoostBladeShadeAlpha = 0.12
)

// A quad's two bands lie across the front of a sphere BoostQuadMargin columns past
// the shield and cross where it is nearest the eye, each BoostQuadWidth of its
// radius either side of its line, a ring from BoostQuadRingIn to BoostQuadRingOut
// of the radius round the crossing. A cyan piece BoostQuadPiece radians long runs
// each band, BoostQuadTurnsFrom turns a second, climbing over the quad's last
// BoostQuadRush to BoostQuadTurnsTo.
const (
	BoostQuadMargin    = 0.5
	BoostQuadWidth     = 0.16
	BoostQuadRingIn    = 0.20
	BoostQuadRingOut   = 0.38
	BoostQuadPiece     = 0.42
	BoostQuadTurnsFrom = 0.35
	BoostQuadTurnsTo   = 2.4
	BoostQuadRush      = 10 * time.Second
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
