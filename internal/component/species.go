package component

import (
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/vmath"
)

// SpeciesType identifies a gameplay species across lifecycle, navigation,
// genetics, loot, and telemetry systems.
type SpeciesType uint8

const (
	SpeciesNone SpeciesType = iota
	SpeciesDrain
	SpeciesSwarm
	SpeciesQuasar
	SpeciesStorm
	SpeciesPylon
	SpeciesSnake
	SpeciesEye
	SpeciesTower
	SpeciesKraken
	SpeciesDevourer
	SpeciesCount
)

// The data species: programs a scenario declares take SpeciesDataFirst onward in
// sorted-name order, so every table indexed by SpeciesType holds SpeciesMax rows
const (
	SpeciesDataFirst = SpeciesCount
	SpeciesMax       = SpeciesCount + parameter.BehaviorProgramsMax
)

// SubType is a species' own kind, which its events carry beside it: an eye's
// EyeType, a tower's TowerType; zero for a species without kinds
type SubType uint8

// SpeciesNames indexes SpeciesType for telemetry keys and display.
var SpeciesNames = [SpeciesCount]string{
	SpeciesNone:     "none",
	SpeciesDrain:    "drain",
	SpeciesSwarm:    "swarm",
	SpeciesQuasar:   "quasar",
	SpeciesStorm:    "storm",
	SpeciesPylon:    "pylon",
	SpeciesSnake:    "snake",
	SpeciesEye:      "eye",
	SpeciesTower:    "tower",
	SpeciesKraken:   "kraken",
	SpeciesDevourer: "devourer",
}

// SpeciesDomains are the domain each code species' bodies live in: a drain is its
// participant's own, every other species Shared, as every data species is
var SpeciesDomains = [SpeciesCount]core.Domain{
	SpeciesNone:     core.DomainShared,
	SpeciesDrain:    core.DomainPlayer,
	SpeciesSwarm:    core.DomainShared,
	SpeciesQuasar:   core.DomainShared,
	SpeciesStorm:    core.DomainShared,
	SpeciesPylon:    core.DomainShared,
	SpeciesSnake:    core.DomainShared,
	SpeciesEye:      core.DomainShared,
	SpeciesTower:    core.DomainShared,
	SpeciesKraken:   core.DomainShared,
	SpeciesDevourer: core.DomainShared,
}

// KillEffects are the visual each code species' kill leaves; an expiry fades the
// body out, and a cancel leaves nothing. A storm's is each circle's, whose scatter
// bursts its shell as a pylon's and a tower's do, and a snake's its head's, the
// body fading behind it. A data species names its own in its prototype.
var KillEffects = [SpeciesCount]DeathEffect{
	SpeciesNone:     DeathSilent,
	SpeciesDrain:    DeathFlash,
	SpeciesSwarm:    DeathScatter,
	SpeciesQuasar:   DeathScatter,
	SpeciesStorm:    DeathScatter,
	SpeciesPylon:    DeathScatter,
	SpeciesSnake:    DeathScatter,
	SpeciesEye:      DeathFlash,
	SpeciesTower:    DeathScatter,
	SpeciesKraken:   DeathSilent, // its renderer burns it away
	SpeciesDevourer: DeathSilent, // its renderer draws it back to the edges
}

// Footprints are each code species' body around its header, from its parameters: a
// pylon's and a tower's at their default radii, which a request may change, a
// snake's its head, a storm's one circle and a kraken's its body without its legs.
// A devourer has none, its body the map's edges. A data species declares its own.
var Footprints = [SpeciesCount]vmath.Footprint{
	SpeciesNone:  {},
	SpeciesDrain: {Width: 1, Height: 1},
	SpeciesSwarm: {Width: parameter.SwarmWidth, Height: parameter.SwarmHeight,
		HeaderX: parameter.SwarmHeaderOffsetX, HeaderY: parameter.SwarmHeaderOffsetY},
	SpeciesQuasar: {Width: parameter.QuasarWidth, Height: parameter.QuasarHeight,
		HeaderX: parameter.QuasarHeaderOffsetX, HeaderY: parameter.QuasarHeaderOffsetY},
	SpeciesStorm: {Width: 2*parameter.StormCircleRadiusX + 1, Height: 2*parameter.StormCircleRadiusY + 1,
		HeaderX: parameter.StormCircleRadiusX, HeaderY: parameter.StormCircleRadiusY},
	SpeciesPylon: {Width: 2*parameter.PylonDefaultRadiusX + 1, Height: 2*parameter.PylonDefaultRadiusY + 1,
		HeaderX: parameter.PylonDefaultRadiusX, HeaderY: parameter.PylonDefaultRadiusY},
	SpeciesSnake: {Width: parameter.SnakeHeadWidth, Height: parameter.SnakeHeadHeight,
		HeaderX: parameter.SnakeHeadHeaderOffsetX, HeaderY: parameter.SnakeHeadHeaderOffsetY},
	SpeciesEye: {Width: parameter.EyeWidth, Height: parameter.EyeHeight,
		HeaderX: parameter.EyeHeaderOffsetX, HeaderY: parameter.EyeHeaderOffsetY},
	SpeciesTower: {Width: 2*parameter.TowerDefaultRadiusX + 1, Height: 2*parameter.TowerDefaultRadiusY + 1,
		HeaderX: parameter.TowerDefaultRadiusX, HeaderY: parameter.TowerDefaultRadiusY},
	SpeciesKraken: {Width: 4*parameter.KrakenBodyRadius + 1, Height: 2*parameter.KrakenBodyRadius + 1,
		HeaderX: 2 * parameter.KrakenBodyRadius, HeaderY: parameter.KrakenBodyRadius},
}

// Reach is a footprint a body covers as it lands, its header X, Y from the
// lander's header cell
type Reach struct {
	X, Y      int
	Footprint vmath.Footprint
}

// Reaches are what each code species covers as it lands, which an omen lights: a
// Kraken's legs at rest and a storm's three circles, where its spawn seeks them.
// A species with none covers its footprint.
var Reaches = [SpeciesCount][]Reach{
	SpeciesStorm: stormReach(),
	SpeciesKraken: {{Footprint: vmath.Footprint{
		Width: 2*parameter.KrakenLegLength + 1, Height: 2*parameter.KrakenLegLength/parameter.KrakenRowSquash + 1,
		HeaderX: parameter.KrakenLegLength, HeaderY: parameter.KrakenLegLength / parameter.KrakenRowSquash,
	}}},
}

// ReachAreas hands fn each area a body of the species covers as it lands with its
// header on x, y: its reach's parts, or its footprint where it has none
func ReachAreas(species SpeciesType, foot vmath.Footprint, x, y int, fn func(vmath.Area)) {
	if species >= SpeciesCount || len(Reaches[species]) == 0 {
		fn(foot.At(x, y))
		return
	}
	for _, r := range Reaches[species] {
		fn(r.Footprint.At(x+r.X, y+r.Y))
	}
}

// stormReach stands each circle StormInitialRadius from the center at its angle,
// rows at half the columns' scale
func stormReach() []Reach {
	reach := make([]Reach, StormCircleCount)
	for i, angle := range StormCircleAngles {
		p := vmath.PointAt(vmath.CellCenter+parameter.StormInitialRadius*vmath.Cos(angle),
			vmath.CellCenter+parameter.StormInitialRadius*vmath.Sin(angle)*0.5)
		reach[i] = Reach{X: p.X, Y: p.Y, Footprint: Footprints[SpeciesStorm]}
	}
	return reach
}
