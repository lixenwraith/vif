package input

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/paths"
)

// Rune aliases for keys that can't be bare single-char TOML keys
var runeAliases = map[string]rune{
	"space":     ' ',
	"backslash": '\\',
	"zero":      '0', // TOML parser rejects quoted numeric keys
}

// TOML section names → KeyTable field mapping
var sectionDefs = []struct {
	name      string
	isSpecial bool // true = terminal.Key map, false = rune map
}{
	{"normal", false},
	{"normal_keys", true},
	{"operator", false},
	{"prefix_g", false},
	{"overlay", false},
	{"overlay_keys", true},
	{"text_keys", true},
}

// LoadKeyConfig parses TOML keymap data into a sparse override KeyTable
// Only sections/keys present in TOML are populated
// Returns error on unknown action names, invalid key names, or parse failure
func LoadKeyConfig(data []byte) (*KeyTable, error) {
	p := toml.NewParser(data)
	raw, err := p.Parse()
	if err != nil {
		return nil, fmt.Errorf("keymap parse: %w", err)
	}

	kt := &KeyTable{}

	for _, def := range sectionDefs {
		sectionData, ok := raw[def.name]
		if !ok {
			continue
		}

		sectionMap, ok := sectionData.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("section [%s]: expected table, got %T", def.name, sectionData)
		}

		if def.isSpecial {
			keyMap, err := parseSpecialKeySection(def.name, sectionMap)
			if err != nil {
				return nil, err
			}
			switch def.name {
			case "normal_keys":
				kt.SpecialKeys = keyMap
			case "overlay_keys":
				kt.OverlayKeys = keyMap
			case "text_keys":
				kt.TextNavKeys = keyMap
			}
		} else {
			runeMap, err := parseRuneSection(def.name, sectionMap)
			if err != nil {
				return nil, err
			}
			switch def.name {
			case "normal":
				kt.NormalRunes = runeMap
			case "operator":
				kt.OperatorMotions = runeMap
			case "prefix_g":
				kt.PrefixG = runeMap
			case "overlay":
				kt.OverlayRunes = runeMap
			}
		}
	}

	return kt, nil
}

// UpgradeKeymap brings a keymap an earlier build left up to this build's as config's
// Upgrade does vif.toml (paths.LoadSettings), each section an open table: a section
// it does not read, a key it cannot name and a binding it refuses go with their own
// comments, then, unless it says fill = false, each embedded binding of a key bound
// in no spelling comes. It refuses a document that is no keymap (errNotKeymap).
func UpgradeKeymap(data []byte) ([]byte, []string, error) {
	tree, err := toml.NewParser(data).Parse()
	if err != nil {
		return nil, nil, fmt.Errorf("keymap parse: %w", err)
	}
	fill, said := tree[fillKey].(bool) // a keymap of its player's own bindings alone says false
	keymap := len(tree) == 0 || said
	for name := range tree {
		_, known := sectionKind(name)
		keymap = keymap || known
	}
	if !keymap {
		return nil, nil, errNotKeymap
	}
	filled, own := keymaps()
	if said && !fill {
		filled = own
	}
	out, changes, err := filled.Upgrade(data)
	if err != nil {
		return nil, nil, err
	}
	return out, paths.Notes(changes), nil
}

// keymaps are the Configs a keymap is brought up to date by: one filling it from the
// embedded keymap, its template, and one for a keymap saying fill = false
var keymaps = sync.OnceValues(func() (filled, own *config.Config) {
	b := config.NewBuilder().WithArgs(nil).WithValidator(refuseBindings)
	for _, d := range sectionDefs {
		b.WithOpenTable(d.name, func(k string) (string, bool) {
			key, err := keyOf(d.isSpecial, k)
			return fmt.Sprint(key), err == nil
		})
	}
	filled, err := b.Build()
	if err == nil {
		errs := []error{filled.Register(fillKey, true)}
		for _, d := range sectionDefs {
			errs = append(errs, filled.Register(d.name, map[string]string{}))
		}
		own = filled.Clone() // before the template, so it fills nothing
		err = errors.Join(append(errs, filled.SetTemplate(asset.DefaultKeymap))...)
	}
	if err != nil {
		panic(fmt.Sprintf("input: embedded default keymap: %v", err))
	}
	return filled, own
})

// refuseBindings names each binding of a section whose action this build refuses
func refuseBindings(c *config.Config) error {
	var refused []error
	for _, d := range sectionDefs {
		bindings, _ := config.GetTyped[map[string]string](c, d.name)
		for _, k := range slices.Sorted(maps.Keys(bindings)) {
			if _, err := resolveAction(bindings[k]); err != nil {
				refused = append(refused, &config.KeyError{Path: toml.Key{d.name, k}.String(), Err: err})
			}
		}
	}
	return errors.Join(refused...)
}

// UpgradeKeymapFile brings the keymap at path up to this build's in place, under its
// file's lock, as a run does its player's own and an install the one it finds, and
// names the changes. invalid is why the file is no keymap this build reads, which
// leaves it as it is; err is the store's refusal, less the file's name.
func UpgradeKeymapFile(path string) (notes []string, invalid, err error) {
	store := config.FileStore{Path: path, Mode: 0o644}
	err = config.Update(store, func(old []byte) ([]byte, error) {
		if old == nil {
			return nil, nil
		}
		out, said, refused := UpgradeKeymap(old)
		if notes, invalid = said, refused; refused != nil {
			return old, nil
		}
		return out, nil
	})
	if err != nil {
		err = errors.New(paths.Refusal(store, err))
	}
	return notes, invalid, err
}

// fillKey is the key a keymap sets false at its top to gain no embedded binding
const fillKey = "fill"

// errNotKeymap refuses a document no section of which is a keymap's
var errNotKeymap = fmt.Errorf("not a keymap: it has none of the sections %s", sectionNames())

// sectionNames lists the sections a keymap binds keys in, as a player reads them
func sectionNames() string {
	names := make([]string, len(sectionDefs))
	for i, d := range sectionDefs {
		names[i] = "[" + d.name + "]"
	}
	return strings.Join(names, ", ")
}

// sectionKind reports whether this build reads the section name, and whether it
// binds special keys there rather than runes
func sectionKind(name string) (special, known bool) {
	for _, d := range sectionDefs {
		if d.name == name {
			return d.isSpecial, true
		}
	}
	return false, false
}

// keyOf is the key a section binds under the name k: a terminal.Key where it binds
// special keys, else a rune
func keyOf(special bool, k string) (any, error) {
	if !special {
		r, err := resolveRune(k)
		return r, err
	}
	key, ok := terminal.KeyByName(strings.ToLower(k))
	if !ok {
		return nil, fmt.Errorf("unknown key name: %q", k)
	}
	return key, nil
}

// bindingOf is the action a key's value names
func bindingOf(v any) (KeyEntry, error) {
	name, ok := v.(string)
	if !ok {
		return KeyEntry{}, fmt.Errorf("value must be string, got %T", v)
	}
	return resolveAction(name)
}

// ScenarioKeyTable reads a scenario's [keymap], which its run layers over the
// player's keymap: the normal, operator and prefix_g sections, and normal_keys for
// a special key the default keymap gives no system action. Each key names an action
// that is no system one, or none, so the keys that quit, leave a mode and open the
// menu and help stay the player's.
func ScenarioKeyTable(raw map[string]any) (*KeyTable, error) {
	kt := &KeyTable{}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		var into *map[rune]KeyEntry
		switch name {
		case "normal":
			into = &kt.NormalRunes
		case "operator":
			into = &kt.OperatorMotions
		case "prefix_g":
			into = &kt.PrefixG
		case "normal_keys":
		default:
			return nil, fmt.Errorf("[%s] is not a section a scenario binds: normal, normal_keys, operator or prefix_g", name)
		}
		table, ok := raw[name].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("[%s] must be a table", name)
		}
		if into == nil {
			keys, err := parseSpecialKeySection(name, table)
			if err != nil {
				return nil, err
			}
			for _, k := range slices.Sorted(maps.Keys(keys)) {
				if keys[k].Behavior == BehaviorSystem || defaultKeyTable().SpecialKeys[k].Behavior == BehaviorSystem {
					return nil, fmt.Errorf("[%s] key %q: a scenario binds no system action or key", name, SpecialKeyName(k))
				}
			}
			kt.SpecialKeys = keys
			continue
		}
		runes, err := parseRuneSection(name, table)
		if err != nil {
			return nil, err
		}
		for _, r := range slices.Sorted(maps.Keys(runes)) {
			if runes[r].Behavior == BehaviorSystem {
				return nil, fmt.Errorf("[%s] key %q: a scenario binds no system action", name, string(r))
			}
		}
		*into = runes
	}
	return kt, nil
}

// parseRuneSection parses a TOML section of rune key → action name bindings
func parseRuneSection(section string, data map[string]any) (map[rune]KeyEntry, error) {
	result := make(map[rune]KeyEntry, len(data))

	for _, keyStr := range slices.Sorted(maps.Keys(data)) { // the spelling of a key that sorts last binds it
		val := data[keyStr]
		r, err := resolveRune(keyStr)
		if err != nil {
			return nil, fmt.Errorf("[%s] key %q: %w", section, keyStr, err)
		}

		entry, err := bindingOf(val)
		if err != nil {
			return nil, fmt.Errorf("[%s] key %q: %w", section, keyStr, err)
		}

		result[r] = entry
	}

	return result, nil
}

// parseSpecialKeySection parses a TOML section of terminal.Key name → action name bindings
func parseSpecialKeySection(section string, data map[string]any) (map[terminal.Key]KeyEntry, error) {
	result := make(map[terminal.Key]KeyEntry, len(data))

	for _, keyStr := range slices.Sorted(maps.Keys(data)) { // the spelling of a key that sorts last binds it
		val := data[keyStr]
		k, ok := terminal.KeyByName(strings.ToLower(keyStr))
		if !ok {
			return nil, fmt.Errorf("[%s] unknown key name: %q", section, keyStr)
		}

		entry, err := bindingOf(val)
		if err != nil {
			return nil, fmt.Errorf("[%s] key %q: %w", section, keyStr, err)
		}

		result[k] = entry
	}

	return result, nil
}

// resolveRune converts a TOML key string to a rune
// Accepts single characters and named aliases
func resolveRune(s string) (rune, error) {
	// Named alias
	if r, ok := runeAliases[strings.ToLower(s)]; ok {
		return r, nil
	}

	// Single character
	runes := []rune(s)
	if len(runes) == 1 {
		return runes[0], nil
	}

	return 0, fmt.Errorf("invalid rune key: %q (expected single character or alias)", s)
}

// resolveAction converts an action name string to a KeyEntry
func resolveAction(name string) (KeyEntry, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	// Installed keymaps retain retired names; normalize them before strict validation.
	if name == "append" || name == "toggle_auto_fire" {
		name = "toggle_weapon_auto_fire"
	}
	entry, ok := ActionEntry(name)
	if !ok {
		return KeyEntry{}, fmt.Errorf("unknown action: %q", name)
	}
	return entry, nil
}

// MergeKeyTable returns a new KeyTable with base values overridden by non-nil override maps
// Override entries with BehaviorNone ("none" action) delete the key from the result
func MergeKeyTable(base, override *KeyTable) *KeyTable {
	result := base.Clone()

	mergeRuneMap(result.NormalRunes, override.NormalRunes)
	mergeRuneMap(result.OperatorMotions, override.OperatorMotions)
	mergeRuneMap(result.PrefixG, override.PrefixG)
	mergeRuneMap(result.OverlayRunes, override.OverlayRunes)

	mergeKeyMap(result.SpecialKeys, override.SpecialKeys)
	mergeKeyMap(result.OverlayKeys, override.OverlayKeys)
	mergeKeyMap(result.TextNavKeys, override.TextNavKeys)

	return result
}

func mergeRuneMap(base, override map[rune]KeyEntry) {
	if override == nil {
		return
	}
	for k, v := range override {
		if v.Behavior == BehaviorNone {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
}

func mergeKeyMap(base, override map[terminal.Key]KeyEntry) {
	if override == nil {
		return
	}
	for k, v := range override {
		if v.Behavior == BehaviorNone {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
}
