package component

import (
	"math"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath"
)

// BoostKind names one boost; BoostSpecs holds what it does
type BoostKind uint8

const (
	BoostSurge BoostKind = iota // a correct character's and a credited kill's reward
	BoostGuard                  // the glass a cursor stands in as it is placed
	BoostGale                   // a hurricane round the cursor, its arms throwing what they pass
	BoostBlade                  // a bent-bladed star turning about it, killing what it touches
	BoostQuad                   // its weapons' damage multiplied
	BoostChain                  // chains biting every body in reach and hauling it to a ring
	BoostSweep                  // rays sweeping round it, killing what they cross
	BoostKindCount
)

// BoostEffect is what a lit boost does to its own cursor, a bit each
type BoostEffect uint8

const (
	BoostShelters BoostEffect = 1 << iota // its energy takes no penalty
	BoostWards                            // no hit lands on it, through its shield or bare
	BoostPacifies                         // it fires neither main nor special
	BoostShatters                         // its end bursts in shards round the cursor
)

// BoostSpec is one boost kind's static profile. A kind with Bodies turns them about
// its cursor once a Period, evenly spaced: on a circle Orbit shield radii out, each
// reaching Width radii either side of it and Span radii along it at any distance,
// or with no Orbit as rays from the cursor, or with a Wind as a wind's arms. Each
// lands Attack on what it covers. A kind with an Orbit and no Bodies hauls to that
// ring as it lights and again each Every it burns.
type BoostSpec struct {
	Name     string        // status key, command and loot name
	Duration time.Duration // what a grant lights it for
	Effects  BoostEffect

	Attack      CombatAttackType // CombatAttackNone lands nothing
	Bodies      int
	Orbit       float64
	Period      time.Duration
	Every       time.Duration
	Width, Span float64
	// A body trails Curl radians back for each radius out from its circle, a wind's arm
	// for each e-fold of its distance past the shield, which bends it, and loses Taper
	// of its span from its inner edge to its outer
	Curl, Taper float64
	// A wind blows Wind cells a second at the shield's edge, falling to Lull at its reach
	Wind, Lull float64

	// Scale multiplies the damage of its cursor's hits of the families in Scaled
	Scale  int
	Scaled CombatAttackMask
}

// BoostSpecs holds what each kind does
var BoostSpecs = [BoostKindCount]BoostSpec{
	BoostSurge: {Name: "surge", Duration: parameter.BoostBaseDuration, Effects: BoostShelters,
		Attack: CombatAttackNone},
	BoostGuard: {Name: "guard", Duration: parameter.BoostGuardDuration, Effects: BoostWards | BoostPacifies | BoostShatters,
		Attack: CombatAttackNone},
	BoostGale: {Name: "gale", Duration: parameter.BoostGaleDuration, Attack: CombatAttackGale,
		Bodies: parameter.BoostGaleArms, Period: parameter.BoostGalePeriod, Curl: parameter.BoostGaleCurl,
		Wind: parameter.BoostGaleWind, Lull: parameter.BoostGaleLull},
	BoostBlade: {Name: "blade", Duration: parameter.BoostBladeDuration, Attack: CombatAttackBlade,
		Bodies: parameter.BoostBladeCount, Orbit: parameter.BoostBladeOrbit, Period: parameter.BoostBladePeriod,
		Width: parameter.BoostBladeWidth, Span: parameter.BoostBladeSpan,
		Curl: parameter.BoostBladeCurl, Taper: parameter.BoostBladeTaper},
	BoostQuad: {Name: "quad", Duration: parameter.BoostQuadDuration, Effects: BoostShatters, Attack: CombatAttackNone,
		Scale: parameter.BoostQuadScale,
		Scaled: AttackMaskOf(CombatAttackTracer, CombatAttackLightning, CombatAttackExplosion, CombatAttackMissile,
			CombatAttackPulse, CombatAttackBullet, CombatAttackRay)},
	BoostChain: {Name: "chain", Duration: parameter.BoostChainDuration, Attack: CombatAttackChain,
		Orbit: parameter.BoostChainRing, Every: parameter.BoostChainEvery},
	BoostSweep: {Name: "sweep", Duration: parameter.BoostSweepDuration, Attack: CombatAttackSweep,
		Bodies: parameter.BoostSweepRays, Period: parameter.BoostSweepPeriod},
}

// Turn is the angle the kind's first body stands at a game time into the run, 0 the
// right and a quarter turn the bottom; body i stands i of Bodies of a turn on
func (s *BoostSpec) Turn(elapsed time.Duration) float64 {
	if s.Period <= 0 {
		return 0
	}
	return float64(elapsed%s.Period) / float64(s.Period) * vmath.TwoPi
}

// Half is the angle a body reaches either side of its middle, off columns out from
// its circle, about a shield of radius columns: its span there, as its taper has
// narrowed it, the wider an angle the nearer the cursor, where bodies meet as one
func (s *BoostSpec) Half(off, radius float64) float64 {
	out := off / radius
	return s.Span / (s.Orbit + out) * (1 - s.Taper*(out+s.Width)/(2*s.Width))
}

// Lag is the angle a body trails back off columns out from its circle
func (s *BoostSpec) Lag(off, radius float64) float64 { return s.Curl * off / radius }

// WindReach is how far in columns a wind blows on a map: the largest circle about the
// map's middle that stays on it, a row being two columns
func WindReach(mapWidth, mapHeight int) float64 { return float64(min(mapWidth/2, mapHeight)) }

// Passed is how many of a wind's arms have passed a point at an angle on screen and
// dist columns from the cursor by a game time into the run, about a shield of radius
// columns: whole as an arm's edge meets the point, its fraction how far that has gone
// on toward the next arm's
func (s *BoostSpec) Passed(elapsed time.Duration, angle, dist, radius float64) float64 {
	lag := s.Curl * math.Log(max(dist/radius, 1))
	return float64(s.Bodies) * (float64(elapsed)/float64(s.Period) - (angle+lag)/vmath.TwoPi)
}

// Blows is a wind's speed in cells a second dist columns from the cursor
func (s *BoostSpec) Blows(dist, radius, reach float64) float64 {
	return vmath.Lerp(s.Wind, s.Lull, vmath.Clamp((dist-radius)/max(reach-radius, 1), 0, 1))
}

// Ray is the ray a kind with no Orbit throws from cell (x, y) at an angle on screen:
// thin through the stem columns about the cell, then parameter.BoostSweepWidth
// columns across, its length the caller's to set
func (s *BoostSpec) Ray(x, y int, angle, stem float64, aspect vmath.Aspect) vmath.Ray {
	dx, dy := vmath.Cos(angle), aspect.FromCircular(vmath.Sin(angle))
	ray := vmath.Ray{X: x, Y: y, DX: dx, DY: dy, Knee: int(stem * max(math.Abs(dx), math.Abs(dy)))}
	ray.Widen(1, parameter.BoostSweepWidth, aspect)
	return ray
}

// BoostComponent is a cursor's boosts by kind: what is left of each, a kind with
// none being out, and what it was lit for. Scale and Scaled are what a lit kind
// that scales damage multiplies, as that kind was tuned when it lit.
type BoostComponent struct {
	Remaining [BoostKindCount]time.Duration
	Total     [BoostKindCount]time.Duration

	Scale  uint8
	Scaled CombatAttackMask
}

// Lit reports whether a kind burns
func (b *BoostComponent) Lit(kind BoostKind) bool { return b.Remaining[kind] > 0 }

// Effects is what the lit kinds do to their cursor
func (b *BoostComponent) Effects() (e BoostEffect) {
	for kind := range b.Remaining {
		if b.Remaining[kind] > 0 {
			e |= BoostSpecs[kind].Effects
		}
	}
	return e
}

// DamageScale is what the cursor's hits of an attack family are multiplied by
func (b *BoostComponent) DamageScale(attack CombatAttackType) uint8 {
	if b.Scale > 1 && b.Scaled.Has(attack) {
		return b.Scale
	}
	return 1
}

// Run is how long a kind has burned as the tick that last aged it left it
func (b *BoostComponent) Run(kind BoostKind) time.Duration { return b.Total[kind] - b.Remaining[kind] }

// ChainComponent is one chain a cursor's chain boost threw, a player entity of its
// own: from the cursor to the body it hauls with Attack once it is out, or to where
// that stood once it is gone, drawn while its deadline runs and dust as that ends
type ChainComponent struct {
	Owner  core.Entity // the cursor that threw it
	Target core.Entity // the hauled body, a composite's header
	Attack CombatAttackType
	ToX    int
	ToY    int
	Hauled bool
}
