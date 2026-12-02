package profile

import (
	"slices"

	"github.com/lixenwraith/vif/internal/component"
)

// Drops holds each code species' tiers in roll order; a species without a row drops
// nothing, and a scenario's table named for a species replaces its row. A species'
// last tier is its boost: rare off the species that crowd a map, likelier off a boss.
var Drops = [component.SpeciesCount][]component.DropTier{
	component.SpeciesDrain: {
		{Entries: []component.DropEntry{{Loot: component.LootHeat, BaseRate: 0.05, Count: 1}}},
	},
	component.SpeciesQuasar: {
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootRod, BaseRate: 1.0, Count: 1, FallbackCount: 2}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 1.0, Count: 1}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootQuad, BaseRate: 0.04, Count: 1}, {Loot: component.LootBlade, BaseRate: 0.03, Count: 1}}},
	},
	component.SpeciesSwarm: {
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootLauncher, BaseRate: 0.10, Count: 1}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 0.20, Count: 1}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootChain, BaseRate: 0.01, Count: 1}, {Loot: component.LootBlade, BaseRate: 0.01, Count: 1}}},
	},
	component.SpeciesStorm: {
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootDisruptor, BaseRate: 1.0, Count: 1, FallbackCount: 2}, {Loot: component.LootTurret, BaseRate: 1.0, Count: 1}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 1.0, Count: 3}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootGale, BaseRate: 0.25, Count: 1}, {Loot: component.LootSweep, BaseRate: 0.15, Count: 1}}},
	},
	component.SpeciesPylon: {
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootTurret, BaseRate: 1.0, Count: 1, FallbackCount: 2}, {Loot: component.LootEmitter, BaseRate: 1.0, Count: 1}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 1.0, Count: 3}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootQuad, BaseRate: 0.20, Count: 1}}},
	},
	component.SpeciesSnake: {
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootDisruptor, BaseRate: 1.0, Count: 1, FallbackCount: 2}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 1.0, Count: 3}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootBlade, BaseRate: 0.20, Count: 1}}},
	},
	component.SpeciesEye: {
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootRod, BaseRate: 0.05, Count: 1}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootLauncher, BaseRate: 0.05, Count: 1}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 0.10, Count: 1}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootChain, BaseRate: 0.01, Count: 1}}},
	},
	component.SpeciesKraken: {
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootEmitter, BaseRate: 1.0, Count: 1, FallbackCount: 1}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 1.0, Count: 2}}},
		{Entries: []component.DropEntry{{Loot: component.LootHeat, BaseRate: 1.0, Count: 2}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootSweep, BaseRate: 0.25, Count: 1}, {Loot: component.LootGale, BaseRate: 0.25, Count: 1}}},
	},
	// Heat rolls ahead of the emitter, so the emitter's fallback lands on energy alone
	component.SpeciesDevourer: {
		{Entries: []component.DropEntry{{Loot: component.LootHeat, BaseRate: 1.0, Count: 1}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootEmitter, BaseRate: 1.0, Count: 1, FallbackCount: 2}}},
		{Entries: []component.DropEntry{{Loot: component.LootEnergy, BaseRate: 1.0, Count: 4}}},
		{Unique: true, Entries: []component.DropEntry{{Loot: component.LootSweep, BaseRate: 0.30, Count: 1}, {Loot: component.LootQuad, BaseRate: 0.30, Count: 1}}},
	},
}

// DropTableNamed is the table name names where set is declared: the scenario's
// own, else a code species' row, which any kill rolls
func DropTableNamed(set *component.LootSet, name string) (component.DropTable, bool) {
	if t, ok := set.Tables[name]; ok {
		return t, true
	}
	if i := slices.Index(component.SpeciesNames[:], name); i > int(component.SpeciesNone) {
		return component.DropTable{Tiers: Drops[i]}, true
	}
	return component.DropTable{}, false
}
