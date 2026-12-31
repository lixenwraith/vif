package behavior

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
	"github.com/lixenwraith/vif/internal/parameter"
)

// lootDoc is the loot a scenario's entry declares: kinds a drop may be, the drop
// tables kills roll, and the code kinds the code species' tables leave out
type lootDoc struct {
	Loot     map[string]*kindDoc  `toml:"loot"`
	Drops    map[string]*tableDoc `toml:"drops"`
	Withheld []string             `toml:"withheld_loot"`
}

// kindDoc is one kind: its look and sound, and its reward, none, a weapon's charge,
// delta heat or energy, or a boost lit, whose drop lives as a code boost's does
type kindDoc struct {
	Rune    string     `toml:"rune"`
	Color   *color.RGB `toml:"color"`
	Glow    *color.RGB `toml:"glow"`
	Reward  string     `toml:"reward"`
	Weapon  string     `toml:"weapon"`
	Boost   string     `toml:"boost"`
	Delta   int        `toml:"delta"`
	Sound   string     `toml:"sound"`
	Hidden  bool       `toml:"hidden"`
	Twinkle bool       `toml:"twinkle"`
	Speed   float64    `toml:"speed"`
}

// tableDoc is one table: whose kill rolls it, its tiers in roll order, and whether
// its drops stay where they fall
type tableDoc struct {
	Killer string    `toml:"killer"`
	Tiers  []tierDoc `toml:"tiers"`
	Still  bool      `toml:"still"`
}

type tierDoc struct {
	Unique  bool       `toml:"unique"`
	Entries []entryDoc `toml:"entries"`
}

// entryDoc is one kind a tier rolls; count defaults to one drop
type entryDoc struct {
	Loot     string  `toml:"loot"`
	Rate     float64 `toml:"rate"`
	Count    *int    `toml:"count"`
	Fallback int     `toml:"fallback"`
}

// compileLoot builds the loot an entry's [loot], [drops] and withheld_loot
// declare, each fault at its path: the kinds LootCount onward in sorted-name
// order, the tables by name, none taking the name of one of programs, which name
// their tables by drops, and the code kinds withheld. No other key of entry is read.
func compileLoot(entry map[string]any, programs []string) (component.LootSet, dialect.Faults) {
	var set component.LootSet
	raw := map[string]any{}
	for _, key := range []string{"loot", "drops", "withheld_loot"} {
		if v, ok := entry[key]; ok {
			raw[key] = v
		}
	}
	if len(raw) == 0 {
		return set, nil
	}
	doc := new(lootDoc)
	if faults := dialect.DecodeAt(nil, raw, doc); faults != nil {
		return set, faults
	}
	var faults dialect.Faults
	fail := func(p dialect.Path, err error) { faults = append(faults, dialect.At(p, err)...) }

	names := slices.Sorted(maps.Keys(doc.Loot))
	if len(names) > parameter.LootKindsMax {
		fail(dialect.Path{"loot"}, fmt.Errorf("%d loot kinds, at most %d", len(names), parameter.LootKindsMax))
		names = names[:parameter.LootKindsMax]
	}
	kinds := make(map[string]component.LootType, len(component.LootSpecs)+len(names))
	for i, s := range component.LootSpecs {
		kinds[s.Name] = component.LootType(i)
	}
	for i, name := range doc.Withheld {
		if t, code := kinds[name]; code {
			set.Withheld[t] = true
		} else {
			fail(dialect.Path{"withheld_loot"}.Index(i), fmt.Errorf("%.32q is not a code kind", name))
		}
	}
	for _, name := range names {
		at := dialect.Path{"loot", name}
		if err := checkLootName("loot", name); err != nil {
			fail(at, err)
			continue
		}
		if _, code := kinds[name]; code {
			fail(at, fmt.Errorf("loot name %q is a code kind", name))
			continue
		}
		kinds[name] = component.LootCount + component.LootType(len(set.Kinds))
		k, err := doc.Loot[name].kind(name)
		fail(at, err)
		set.Kinds = append(set.Kinds, k)
	}

	set.Tables = make(map[string]component.DropTable, len(doc.Drops))
	for _, name := range slices.Sorted(maps.Keys(doc.Drops)) {
		at := dialect.Path{"drops", name}
		switch err := checkLootName("drop table", name); {
		case err != nil:
			fail(at, err)
		case name == component.SpeciesNames[component.SpeciesNone]:
			fail(at, fmt.Errorf("drop table name %q names no species", name))
		case slices.Contains(programs, name):
			fail(at, fmt.Errorf("drop table name %q is a program's, which names its table by drops", name))
		}
		t, tableFaults := doc.Drops[name].table(at, kinds)
		faults = append(faults, tableFaults...)
		set.Tables[name] = t
	}
	return set, faults
}

// checkLootName holds a kind's or table's name, what names it, to what a payload
// and a program's drops spell it by
func checkLootName(what, name string) error {
	ok := len(name) > 0 && len(name) <= parameter.LootNameMax && name[0] >= 'a' && name[0] <= 'z'
	for i := 1; ok && i < len(name); i++ {
		c := name[i]
		ok = c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_'
	}
	if !ok {
		return fmt.Errorf("%s name %.32q is not [a-z][a-z0-9_]* of at most %d bytes", what, name, parameter.LootNameMax)
	}
	return nil
}

// kind validates d and makes it the kind's plain data
func (d *kindDoc) kind(name string) (component.LootKind, error) {
	k := component.LootKind{LootSpec: component.LootSpec{Name: name, Delta: d.Delta},
		Sound: d.Sound, Hidden: d.Hidden, Twinkle: d.Twinkle, Speed: d.Speed}
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if d.Speed < 0 || d.Speed > parameter.LootSpeedMax {
		fail("speed %v is not above 0 and at most %v times the usual", d.Speed, float64(parameter.LootSpeedMax))
	}

	r, size := utf8.DecodeRuneInString(d.Rune)
	if size != len(d.Rune) || r == utf8.RuneError || !unicode.IsGraphic(r) || unicode.IsSpace(r) {
		fail("rune %q is not one glyph", d.Rune)
	}
	k.Look.Rune = r
	if d.Color == nil || d.Glow == nil {
		fail("color and glow are required, the rune's and its shield's")
	} else {
		k.Look.Color, k.Look.Glow = *d.Color, *d.Glow
	}

	i := slices.Index(component.RewardNames[:], d.Reward)
	if i < int(component.RewardNone) {
		fail("reward %q is not one of %s, or none", d.Reward, strings.Join(component.RewardNames[1:], ", "))
		return k, errors.Join(errs...)
	}
	k.Reward = component.RewardType(i)
	switch {
	case k.Reward != component.RewardBoost && d.Boost != "":
		fail("boost %q: only a boost reward lights one", d.Boost)
	case k.Reward == component.RewardBoost:
		b := slices.IndexFunc(component.BoostSpecs[:], func(s component.BoostSpec) bool { return s.Name == d.Boost })
		switch {
		case b < 0:
			names := make([]string, len(component.BoostSpecs))
			for i, s := range component.BoostSpecs {
				names[i] = s.Name
			}
			fail("boost %q is not one of %s", d.Boost, strings.Join(names, ", "))
		case d.Weapon != "" || d.Delta != 0:
			fail("weapon %q and delta %d: a boost reward lights its boost alone", d.Weapon, d.Delta)
		default:
			k.Boost, k.Life = component.BoostKind(b), parameter.LootBoostLife
		}
	case k.Reward == component.RewardNone && (d.Weapon != "" || d.Delta != 0):
		fail("weapon %q and delta %d: a kind with no reward grants nothing", d.Weapon, d.Delta)
	case k.Reward == component.RewardNone:
	case k.Reward == component.RewardWeapon:
		w := slices.IndexFunc(component.WeaponSpecs[:], func(s component.WeaponSpec) bool { return s.Name == d.Weapon })
		switch {
		case w < 0:
			names := make([]string, len(component.WeaponSpecs))
			for i, s := range component.WeaponSpecs {
				names[i] = s.Name
			}
			fail("weapon %q is not one of %s", d.Weapon, strings.Join(names, ", "))
		case d.Delta != 0:
			fail("delta %d: a weapon reward is one charge", d.Delta)
		default:
			k.Weapon = component.WeaponType(w)
		}
	default:
		switch {
		case d.Weapon != "":
			fail("weapon %q: %s charges no weapon", d.Weapon, d.Reward)
		case d.Delta <= 0:
			fail("delta %d: %s adds a positive amount", d.Delta, d.Reward)
		}
	}
	return k, errors.Join(errs...)
}

// table validates d against the kinds by name and makes it the table's plain data,
// each fault at its path under at
func (d *tableDoc) table(at dialect.Path, kinds map[string]component.LootType) (component.DropTable, dialect.Faults) {
	t := component.DropTable{Still: d.Still}
	var faults dialect.Faults
	fail := func(p dialect.Path, format string, a ...any) {
		faults = append(faults, dialect.Fault{Path: p, Msg: fmt.Sprintf(format, a...)})
	}

	if d.Killer != "" {
		if i := slices.Index(component.DropKillerNames[:], d.Killer); i >= 0 {
			t.Killer = component.DropKiller(i)
		} else {
			fail(at.Key("killer"), "%q is not one of %s", d.Killer, strings.Join(component.DropKillerNames[:], ", "))
		}
	}
	if len(d.Tiers) > parameter.LootTiersMax {
		fail(at.Key("tiers"), "%d tiers, at most %d", len(d.Tiers), parameter.LootTiersMax)
	}
	for i, tier := range d.Tiers {
		where := at.Key("tiers").Index(i)
		if len(tier.Entries) == 0 {
			fail(where, "no entry")
		}
		out := component.DropTier{Unique: tier.Unique}
		for j, e := range tier.Entries {
			at := where.Key("entries").Index(j)
			loot, ok := kinds[e.Loot]
			if !ok {
				fail(at, "loot %q names no kind", e.Loot)
			} else if slices.ContainsFunc(out.Entries, func(o component.DropEntry) bool { return o.Loot == loot }) {
				fail(at, "loot %q is in the tier already", e.Loot)
			}
			if !(e.Rate > 0 && e.Rate <= 1) {
				fail(at, "rate %v is outside (0, 1]", e.Rate)
			}
			count := 1
			if e.Count != nil {
				count = *e.Count
			}
			if count < 1 || count > parameter.LootDropCountMax {
				fail(at, "count %d is outside 1..%d", count, parameter.LootDropCountMax)
			}
			switch {
			case e.Fallback < 0 || e.Fallback > parameter.LootDropCountMax:
				fail(at, "fallback %d is outside 0..%d", e.Fallback, parameter.LootDropCountMax)
			case e.Fallback > 0 && !tier.Unique:
				fail(at, "fallback %d adds only when a unique tier skips it", e.Fallback)
			}
			out.Entries = append(out.Entries, component.DropEntry{Loot: loot, BaseRate: e.Rate, Count: count, FallbackCount: e.Fallback})
		}
		t.Tiers = append(t.Tiers, out)
	}
	return t, faults
}
