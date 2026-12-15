package input

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/parameter"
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

// UpgradeKeymap brings a keymap an earlier build left up to this build's, as
// config's Upgrade does vif.toml (paths.LoadSettings): a section it does not read, a
// key it cannot name and a binding it refuses go with their own comments, then, unless
// it says fill = false, each embedded binding of a key bound in no spelling comes with
// its comments. It names the changes, and refuses a document that is no keymap (errNotKeymap).
func UpgradeKeymap(data []byte) ([]byte, []string, error) {
	doc, err := toml.ParseDocument(data)
	if err != nil {
		return nil, nil, fmt.Errorf("keymap parse: %w", err)
	}
	shipped, err := toml.ParseDocument(asset.DefaultKeymap)
	if err != nil {
		return nil, nil, err
	}
	var gone, refused []toml.Key
	var dropped, why []string
	bound := make(map[string]map[any]string) // per section, the spelling each key is bound under
	tree := doc.Tree()
	fill, said := tree[fillKey].(bool) // a keymap of its player's own bindings alone says false
	fill = fill || !said
	keymap := len(tree) == 0 || said
	for name := range tree {
		_, known := sectionKind(name)
		keymap = keymap || known
	}
	if !keymap {
		return nil, nil, errNotKeymap
	}
	for _, name := range slices.Sorted(maps.Keys(tree)) {
		special, known := sectionKind(name)
		table, ok := tree[name].(map[string]any)
		switch {
		case name == fillKey && said:
			continue
		case !known:
			gone, dropped = append(gone, toml.Key{name}), append(dropped, binding(toml.Key{name}, ok))
			continue
		case !ok:
			refused, why = append(refused, toml.Key{name}), append(why, fmt.Sprintf("section [%s]: expected table, got %T", name, tree[name]))
			continue
		}
		bound[name] = make(map[any]string, len(table))
		for _, k := range slices.Sorted(maps.Keys(table)) {
			key, err := keyOf(special, k)
			if err != nil {
				gone, dropped = append(gone, toml.Key{name, k}), append(dropped, binding(toml.Key{name, k}, false))
				continue
			}
			if _, err := bindingOf(table[k]); err != nil {
				refused, why = append(refused, toml.Key{name, k}), append(why, fmt.Sprintf("[%s] key %q: %v", name, k, err))
				continue
			}
			bound[name][key] = k
		}
	}
	var notes []string
	if len(dropped) > 0 {
		notes = append(notes, "dropped "+strings.Join(dropped, ", "))
	}
	boundAs := func(k toml.Key) string { // the spelling the document binds k's key under
		key, err := keyOf(isSpecial(k[0]), k[1])
		if err != nil {
			return ""
		}
		return bound[k[0]][key]
	}
	var reset []toml.Key // the refused keys the embedded binding now stands for
	for i, k := range refused {
		if len(k) == 2 && boundAs(k) != "" {
			notes = append(notes, "dropped "+why[i]) // another spelling binds it
			continue
		}
		reset = append(reset, k)
		notes = append(notes, "reset to the default: "+why[i])
	}
	var spelled []toml.Key // the shipped bindings of keys the document binds in another spelling
	for name, v := range shipped.Tree() {
		table, _ := v.(map[string]any)
		for k := range table {
			if as := boundAs(toml.Key{name, k}); as != "" && as != k {
				spelled = append(spelled, toml.Key{name, k})
			}
		}
	}
	for _, k := range slices.Concat(gone, refused) {
		if _, err := doc.Delete(k); err != nil {
			return nil, nil, err
		}
	}
	var added []toml.Key
	if fill {
		for _, k := range spelled {
			if _, err := shipped.Delete(k); err != nil {
				return nil, nil, err
			}
		}
		if added, err = doc.Fill(shipped); err != nil {
			return nil, nil, err
		}
	}
	added = slices.DeleteFunc(added, func(k toml.Key) bool {
		return slices.ContainsFunc(reset, func(r toml.Key) bool { return sameKey(k, r) })
	})
	slices.SortFunc(added, slices.Compare) // named in order, as the dropped keys are
	switch {
	case len(added) > parameter.UpgradeNamed:
		notes = append(notes, fmt.Sprintf("added %d bindings", len(added)))
	case len(added) > 0:
		names := make([]string, len(added))
		for i, k := range added {
			names[i] = binding(k, len(k) == 1)
		}
		notes = append(notes, "added "+strings.Join(names, ", "))
	}
	if _, err := LoadKeyConfig(doc.Bytes()); err != nil {
		return nil, nil, err
	}
	return doc.Bytes(), notes, nil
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

// binding names a keymap key as a player reads it: [section] for a table, [section]
// "key" for a binding, "key" for a value outside any section
func binding(k toml.Key, table bool) string {
	switch {
	case len(k) > 1:
		return fmt.Sprintf("[%s] %q", k[0], k[1])
	case table:
		return "[" + k[0] + "]"
	}
	return fmt.Sprintf("%q", k[0])
}

// sameKey reports whether a, a key Fill added, stands for b, a refused one: a key
// in the section b names, or the key b binds in any spelling
func sameKey(a, b toml.Key) bool {
	switch {
	case a[0] != b[0]:
		return false
	case len(b) == 1:
		return true
	case len(a) == 1:
		return false
	}
	ka, errA := keyOf(isSpecial(a[0]), a[1])
	kb, errB := keyOf(isSpecial(b[0]), b[1])
	return a[1] == b[1] || errA == nil && errB == nil && ka == kb
}

// isSpecial reports whether section binds special keys rather than runes
func isSpecial(section string) bool {
	special, _ := sectionKind(section)
	return special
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
