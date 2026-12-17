package fsm

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/toml/macro"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
)

// LoadScenarioFromPath loads a scenario from an OS entry path
// Region file includes resolve relative to the entry file's directory
func LoadScenarioFromPath[T any](m *Machine[T], entryPath string) error {
	info, err := os.Stat(entryPath)
	if err != nil || info.IsDir() {
		return fmt.Errorf("scenario entry not found: %s", entryPath)
	}
	// OS path handling via filepath; include resolution via fs.FS
	fsys := os.DirFS(filepath.Dir(entryPath))
	return LoadScenarioFromFS(m, fsys, filepath.Base(entryPath))
}

// LoadScenarioFromFS loads a scenario from any fs.FS (os.DirFS, embed.FS)
func LoadScenarioFromFS[T any](m *Machine[T], fsys fs.FS, entry string) error {
	// 'stack' tracks the in-progress include chain, not every file seen
	stack := make(map[string]bool)
	merged, err := loadAndResolve(fsys, entry, stack, nil, nil, nil)
	if err != nil {
		return fmt.Errorf("failed to load scenario '%s': %w", entry, err)
	}
	return m.LoadScenarioFromMap(merged)
}

// ResolveScenario merges an entry file and its region includes into the map
// LoadScenarioFromMap consumes, without building a machine. It is the seam a
// checker reads: a rule about what the shipped configuration may declare has to
// see the declarations, and decoding ScenarioDoc from this map is the only way to
// reach a transition's trigger without running the game.
func ResolveScenario(fsys fs.FS, entry string) (map[string]any, error) {
	merged, err := loadAndResolve(fsys, entry, make(map[string]bool), nil, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to load scenario '%s': %w", entry, err)
	}
	return merged, nil
}

// Locate places the faults err holds, each path counted from the scenario as
// ResolveScenario resolves it: in the file its state, program or map was written
// in, else the entry, at its path there. An index counts an array's elements as
// written, each expanded alone, and a path ends at an invocation, whose macro
// wrote what lies under it. An err that holds no faults is returned as it is.
func Locate(fsys fs.FS, entry string, err error) error {
	faults, ok := err.(dialect.Faults)
	if !ok {
		return err
	}
	src := &sources{written: map[string]map[string]any{}, from: map[[2]string]string{}}
	if _, rerr := loadAndResolve(fsys, entry, make(map[string]bool), nil, nil, src); rerr != nil {
		return err
	}
	entry = path.Clean(entry)
	out := make(dialect.Faults, len(faults))
	for i, f := range faults {
		file, rest := entry, f.Path
		if len(rest) > 1 {
			if from, ok := src.from[[2]string{rest[0], rest[1]}]; ok {
				file = from
				if rest[0] != "states" { // a program's or a map's file is its table
					rest = rest[2:]
				}
			}
		}
		if f.File == "" {
			f.File, f.Path = file, written(src.written[file], rest, src.macros)
		}
		out[i] = f
	}
	return out
}

// sources is where a resolve read a scenario's parts: each file's document as
// parsed, before its macros expand, the file each state, program and map came
// from, by its table and name, and the macros every file expands against
type sources struct {
	written map[string]map[string]any
	from    map[[2]string]string
	macros  *macro.Set
}

// written is p as doc writes it: each index counted over the elements doc's array
// holds, each expanded alone, and p ended at an invocation or a key doc lacks
func written(doc map[string]any, p dialect.Path, macros *macro.Set) dialect.Path {
	p = slices.Clone(p)
	var at any = doc
	for i, seg := range p {
		if t, ok := at.(map[string]any); ok && t["macro"] != nil {
			return p[:i]
		}
		n, element := dialect.Element(seg)
		if tables, ok := at.([]map[string]any); ok {
			at = toList(tables)
		}
		switch v := at.(type) {
		case []any:
			j, ok := writtenIndex(v, n, macros)
			if !element || !ok {
				return p[:i]
			}
			p[i], at = fmt.Sprintf("[%d]", j), v[j]
		case map[string]any:
			if element {
				return p[:i]
			}
			if at = v[seg]; at == nil {
				return p
			}
		default:
			return p[:i]
		}
	}
	return p
}

func toList(tables []map[string]any) []any {
	list := make([]any, len(tables))
	for i, t := range tables {
		list[i] = t
	}
	return list
}

// writtenIndex is the element of list as written that expands to its element n
func writtenIndex(list []any, n int, macros *macro.Set) (int, bool) {
	for j, el := range list {
		width := 1
		if t, ok := el.(map[string]any); ok && t["macro"] != nil && macros != nil {
			out, err := macros.Expand(map[string]any{"_": []any{el}})
			if err != nil {
				return 0, false
			}
			width = len(out["_"].([]any))
		}
		if n < width {
			return j, true
		}
		n -= width
	}
	return 0, false
}

// ScenarioFiles names every file a scenario is made of — its entry, its macro
// files, the region files and behavior programs it includes, its corpus and its
// bots — sorted and deduplicated, beside the document reading them resolved. A
// portable copy is read through this, so it carries exactly the files the loader
// would have read and nothing beside them.
func ScenarioFiles(fsys fs.FS, entry string) ([]string, map[string]any, error) {
	var visited []string
	merged, err := loadAndResolve(fsys, entry, make(map[string]bool), &visited, nil, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load scenario '%s': %w", entry, err)
	}
	slices.Sort(visited)
	return slices.Compact(visited), merged, nil
}

// loadAndResolve loads a TOML file, expands its macros and resolves region file
// includes, and an entry's behavior programs and maps. stack holds the ancestors
// being resolved, popped on return; visited, when non-nil, collects every file
// read, an entry's corpus and bots among them, and src where each part was read.
// macros is nil for the entry, which defines the set every file expands against.
func loadAndResolve(fsys fs.FS, name string, stack map[string]bool, visited *[]string, macros *macro.Set, src *sources) (map[string]any, error) {
	cleanName := path.Clean(name)
	if stack[cleanName] {
		return nil, fmt.Errorf("circular include detected: %s", cleanName)
	}
	stack[cleanName] = true
	defer delete(stack, cleanName) // pop on return; siblings may re-include

	entry := macros == nil
	parsed, macros, err := readExpanded(fsys, cleanName, visited, macros, src)
	if err != nil {
		return nil, err
	}
	baseDir := path.Dir(cleanName)
	if entry {
		for _, t := range [...][2]string{{"behaviors", "behavior"}, {"maps", "map"}} {
			if err := includeTables(fsys, parsed, t[0], t[1], baseDir, visited, macros, src); err != nil {
				return nil, fmt.Errorf("%s: %w", cleanName, err)
			}
		}
		if err := includeContent(fsys, parsed, baseDir, visited); err != nil {
			return nil, fmt.Errorf("%s: %w", cleanName, err)
		}
		if bots, has := parsed["bots"]; has {
			if err := includeListed(fsys, bots, "bot", "bots", baseDir, visited); err != nil {
				return nil, fmt.Errorf("%s: %w", cleanName, err)
			}
		}
	}

	if parsed["states"] == nil {
		parsed["states"] = make(map[string]any)
	}

	regionsRaw, hasRegions := parsed["regions"]
	if !hasRegions {
		return parsed, nil
	}
	regions, ok := regionsRaw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: regions must be a table", cleanName)
	}

	for regionName, regionRaw := range regions {
		regionCfg, ok := regionRaw.(map[string]any)
		if !ok {
			continue
		}
		fileRef, hasFile := regionCfg["file"]
		if !hasFile {
			continue
		}
		fileStr, ok := fileRef.(string)
		if !ok {
			return nil, fmt.Errorf("%s: region '%s' file must be a string", cleanName, regionName)
		}

		regionMap, err := loadAndResolve(fsys, path.Join(baseDir, fileStr), stack, visited, macros, src)
		if err != nil {
			return nil, fmt.Errorf("region '%s': %w", regionName, err)
		}

		for key := range regionMap {
			if key != "states" {
				return nil, fmt.Errorf("region file '%s' contains unexpected key '%s'; only [states] allowed", fileStr, key)
			}
		}

		if regionStates, ok := regionMap["states"].(map[string]any); ok {
			if err := mergeStates(parsed["states"].(map[string]any), regionStates, fileStr); err != nil {
				return nil, err
			}
			for state := range regionStates {
				src.read("states", state, path.Join(baseDir, fileStr))
			}
		}

		delete(regionCfg, "file")
	}

	return parsed, nil
}

// readExpanded reads and parses one file of a scenario and expands it against
// macros; nil macros makes it the entry, whose macros every file expands against
func readExpanded(fsys fs.FS, name string, visited *[]string, macros *macro.Set, src *sources) (map[string]any, *macro.Set, error) {
	if visited != nil {
		*visited = append(*visited, name)
	}
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read %s: %w", name, err)
	}
	parsed, err := toml.NewParser(data).Parse()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse %s: %w", name, err)
	}
	if macros == nil {
		macros = macro.NewSet()
		if err := defineMacros(fsys, parsed, path.Dir(name), macros, visited); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	if src != nil {
		src.written[name], src.macros = parsed, macros
	}
	if parsed, err = macros.Expand(parsed); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name, err)
	}
	return parsed, macros, nil
}

// includeTables replaces each table of the entry's key, its behaviors or its maps,
// that names a file with that file, read as the entry's other files are; a table
// without file is the program or the map itself
func includeTables(fsys fs.FS, entry map[string]any, key, what, baseDir string, visited *[]string, macros *macro.Set, src *sources) error {
	raw, ok := entry[key]
	if !ok {
		return nil
	}
	tables, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("%s must be a table of tables", key)
	}
	for _, name := range slices.Sorted(maps.Keys(tables)) {
		table, ok := tables[name].(map[string]any)
		if !ok {
			return fmt.Errorf("%s '%s' must be a table", what, name)
		}
		ref, hasFile := table["file"]
		if !hasFile {
			continue
		}
		file, ok := ref.(string)
		switch {
		case !ok:
			return fmt.Errorf("%s '%s': file must be a string", what, name)
		case len(table) > 1:
			return fmt.Errorf("%s '%s': file must be the table's only key", what, name)
		}
		doc, _, err := readExpanded(fsys, path.Join(baseDir, file), visited, macros, src)
		if err != nil {
			return fmt.Errorf("%s '%s': %w", what, name, err)
		}
		tables[name] = doc
		src.read(key, name, path.Join(baseDir, file))
	}
	return nil
}

// includeContent reads the entry's [content] files, the corpus a scenario carries,
// into the file set a copy holds; the entry's embedder reads them as a corpus
func includeContent(fsys fs.FS, entry map[string]any, baseDir string, visited *[]string) error {
	raw, ok := entry["content"]
	if !ok {
		return nil
	}
	table, ok := raw.(map[string]any)
	if !ok {
		return errors.New("content must be a table")
	}
	files, has := table["files"]
	if !has {
		return nil
	}
	return includeListed(fsys, files, "content", "content files", baseDir, visited)
}

// includeListed reads the files an entry lists under key beside its machine, a
// corpus or the bots made for its map, into the file set a copy holds; the entry's
// embedder reads what they are. Nothing where no file set is collected.
func includeListed(fsys fs.FS, raw any, what, key, baseDir string, visited *[]string) error {
	if visited == nil {
		return nil
	}
	names, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("%s must be an array of file names", key)
	}
	for _, item := range names {
		name, ok := item.(string)
		if !ok {
			return fmt.Errorf("%s must be an array of file names", key)
		}
		full := path.Join(baseDir, name)
		if _, err := fs.ReadFile(fsys, full); err != nil {
			return fmt.Errorf("%s %s: %w", what, name, err)
		}
		*visited = append(*visited, full)
	}
	return nil
}

// defineMacros reads the entry's macro_files, then its own [macros], into set.
func defineMacros(fsys fs.FS, entry map[string]any, baseDir string, set *macro.Set, visited *[]string) error {
	if raw, ok := entry["macro_files"]; ok {
		delete(entry, "macro_files")
		files, ok := raw.([]any)
		if !ok {
			return errors.New("macro_files must be an array of file names")
		}
		for _, f := range files {
			file, ok := f.(string)
			if !ok {
				return errors.New("macro_files must be an array of file names")
			}
			name := path.Join(baseDir, file)
			if visited != nil {
				*visited = append(*visited, name)
			}
			data, err := fs.ReadFile(fsys, name)
			if err != nil {
				return fmt.Errorf("failed to read %s: %w", name, err)
			}
			doc, err := toml.NewParser(data).Parse()
			if err != nil {
				return fmt.Errorf("failed to parse %s: %w", name, err)
			}
			if err := set.Define(doc); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if len(doc) > 0 {
				return fmt.Errorf("macro file '%s' contains unexpected key '%s'; only [macros] allowed",
					file, slices.Sorted(maps.Keys(doc))[0])
			}
		}
	}
	return set.Define(entry)
}

// read records that the part of table key named name was read from file
func (s *sources) read(key, name, file string) {
	if s != nil {
		s.from[[2]string{key, name}] = path.Clean(file)
	}
}

// mergeStates merges addition states into base; a name in both is an error
func mergeStates(base, addition map[string]any, sourceFile string) error {
	for stateName, stateConfig := range addition {
		if _, exists := base[stateName]; exists {
			return fmt.Errorf("duplicate state '%s' from file '%s'", stateName, sourceFile)
		}
		base[stateName] = stateConfig
	}
	return nil
}
