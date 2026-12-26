package component

import "github.com/lixenwraith/vif/internal/core"

// Behavior routes composite events to behavior-specific systems
type Behavior uint8

const (
	BehaviorNone Behavior = iota
	BehaviorGold
	BehaviorQuasar
	BehaviorSwarm
	BehaviorStorm
	BehaviorPylon
	BehaviorSnake
	BehaviorEye
	BehaviorTower
	BehaviorKraken
	BehaviorDevourer // its body and each of its guts
	BehaviorData     // a species a scenario's behavior program defines
)

// BehaviorNames are what a document calls each Behavior
var BehaviorNames = [...]string{
	BehaviorNone:     "none",
	BehaviorGold:     "gold",
	BehaviorQuasar:   "quasar",
	BehaviorSwarm:    "swarm",
	BehaviorStorm:    "storm",
	BehaviorPylon:    "pylon",
	BehaviorSnake:    "snake",
	BehaviorEye:      "eye",
	BehaviorTower:    "tower",
	BehaviorKraken:   "kraken",
	BehaviorDevourer: "devourer",
	BehaviorData:     "data",
}

// BehaviorSpecies is the code species whose composites each Behavior routes; a data
// species' is its program's, which its BehaviorComponent names
var BehaviorSpecies = [...]SpeciesType{
	BehaviorNone:     SpeciesNone,
	BehaviorGold:     SpeciesNone,
	BehaviorQuasar:   SpeciesQuasar,
	BehaviorSwarm:    SpeciesSwarm,
	BehaviorStorm:    SpeciesStorm,
	BehaviorPylon:    SpeciesPylon,
	BehaviorSnake:    SpeciesSnake,
	BehaviorEye:      SpeciesEye,
	BehaviorTower:    SpeciesTower,
	BehaviorKraken:   SpeciesKraken,
	BehaviorDevourer: SpeciesDevourer,
	BehaviorData:     SpeciesNone,
}

// BehaviorDevours marks a body that clears what it covers, walls and text alike: a
// wall never displaces one of its cells, and a spawner passes them over
var BehaviorDevours = [len(BehaviorNames)]bool{BehaviorKraken: true, BehaviorDevourer: true}

// CompositeType defines how the composite handles damage and lifecycle
type CompositeType uint8

const (
	// CompositeTypeUnit: Damage applied to Header. Members are just hitboxes. (e.g. Swarm, Quasar)
	CompositeTypeUnit CompositeType = iota
	// CompositeTypeAblative: Damage applied to individual Members. Header is anchor. (e.g. Storm Circle)
	CompositeTypeAblative
	// CompositeTypeContainer: Logic grouper only. No direct combat interaction. (e.g. Storm Root, the Devourer's body)
	CompositeTypeContainer
)

// HeaderComponent is on Phantom Head entity, which is invisible, protected and manages composite lifecycle
type HeaderComponent struct {
	Behavior Behavior `in:"..BehaviorData"`

	// Explicit type to control combat/targeting logic
	Type CompositeType

	// Contiguous slice for cache-friendly iteration
	MemberEntries []MemberEntry

	// Hierarchy support (0 if root composite)
	ParentHeader core.Entity

	// Compaction flag - set when member dies
	Dirty bool

	// SkipPositionSync: owner system manages member positions directly.
	// CompositeSystem validates liveness but skips offset-based position propagation.
	SkipPositionSync bool
}

// MemberEntry represents a single member in a composite group, no further from its
// Phantom Head than a map is long, so one on a map keeps it on cells a component may hold
type MemberEntry struct {
	Entity  core.Entity
	OffsetX int `in:"CellMin..-CellMin"` // Relative to Phantom Head
	OffsetY int `in:"CellMin..-CellMin"` // Relative to Phantom Head
}

// DetachSnapshot returns a copy whose member table shares no storage with this
// one. CompositeSystem tombstones and compacts MemberEntries in place through
// GetPtr, so a capture that kept the live backing array would be rewritten under
// whoever retained it — a correction baseline, or a capture between its integrity
// hash and its verification.
func (h HeaderComponent) DetachSnapshot() HeaderComponent {
	h.MemberEntries = append([]MemberEntry(nil), h.MemberEntries...)
	return h
}
