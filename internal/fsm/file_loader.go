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
// in, else the entry, at its path as that file writes it. An err that holds no
// faults is returned as it is.
func Locate(fsys fs.FS, entry string, err error) error {
	faults, ok := err.(dialect.Faults)
	if !ok {
		return err
	}
	src := &sources{origin: map[string]*macro.Origin{}, from: map[[2]string]string{}}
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
			f.File, f.Path = file, written(src.origin[file], rest)
		}
		out[i] = f
	}
	return out
}

// sources is where a resolve read a scenario's parts: where each file wrote what
// it expanded to, and the file each state, program and map came from, by its
// table and name
type sources struct {
	origin map[string]*macro.Origin
	from   map[[2]string]string
}

// written is p as its file writes it, o saying where the file wrote what it
// expanded to. An index counts its array's elements as written, those one
// invocation wrote sharing its own. p ends at an invocation, whose macro wrote
// what lies under it: the deepest on the way, as one under an expand may write
// into a table another wrote, and for a key an expand gave, at that expand.
func written(o *macro.Origin, p dialect.Path) dialect.Path {
	p = slices.Clone(p)
	end, by := 0, (*macro.Origin)(nil)
	for i := 0; ; i++ {
		if o.Invoked() {
			end, by = i, o
		}
		if i == len(p) || o == nil {
			break
		}
		if n, element := dialect.Element(p[i]); element {
			n, o = o.Element(n)
			p[i] = fmt.Sprintf("[%d]", n)
		} else {
			o = o.Key(p[i])
		}
	}
	element, above, spread := by.Expand()
	switch {
	case by == nil:
		return p
	case !spread:
		return p[:end]
	case element < 0:
		return p[:end-1-above].Key("expand")
	}
	return p[:end-1-above].Key("expand").Index(element)
}

// expansion is the macros every file of a scenario expands against, the file
// that defined each, and the one budget they spend, so the bound on what a
// peer's scenario writes is the scenario's and not a file's
type expansion struct {
	set    *macro.Set
	from   map[string]string
	budget macro.Budget
}

// define reads doc's [macros] into the set as file's and returns doc without
// them. A fault in a definition is placed in file, and a name an earlier file
// defined, which is refused before its definition is read, names that file too.
func (x *expansion) define(file string, doc map[string]any) (map[string]any, error) {
	rest, err := x.set.Define(doc)
	if f, placed := x.placed(err).(dialect.Fault); placed {
		if first := f.File; first != "" {
			f.Msg += ", first in " + first
		}
		f.File = file
		return nil, f
	} else if err != nil {
		return nil, err
	}
	defined, _ := doc["macros"].(map[string]any)
	for name := range defined {
		x.from[name] = file
	}
	return rest, nil
}

// placed is a fault the set found in a macro's definition, put where it is
// written: in the file that defined the macro, at macros.<name> and its path
// there. Any other err is returned as it is.
func (x *expansion) placed(err error) error {
	var e *macro.Error
	if !errors.As(err, &e) {
		return err
	}
	p := dialect.Path{"macros", e.Macro}
	for _, step := range e.Path {
		switch step := step.(type) {
		case string:
			p = p.Key(step)
		case int:
			p = p.Index(step)
		}
	}
	return dialect.Fault{File: x.from[e.Macro], Path: p, Msg: e.Err.Error()}
}

// inFile is err as file's, unless it is a fault already placed in its file
func inFile(file string, err error) error {
	if _, placed := err.(dialect.Fault); placed {
		return err
	}
	return fmt.Errorf("%s: %w", file, err)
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
func loadAndResolve(fsys fs.FS, name string, stack map[string]bool, visited *[]string, macros *expansion, src *sources) (map[string]any, error) {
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
func readExpanded(fsys fs.FS, name string, visited *[]string, macros *expansion, src *sources) (map[string]any, *expansion, error) {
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
		macros = &expansion{set: macro.NewSet(), from: map[string]string{}}
		if parsed, err = defineMacros(fsys, parsed, name, macros, visited); err != nil {
			return nil, nil, inFile(name, err)
		}
		// The set is whole: what its macros invoke is checked, placed or not, and
		// a fault is the named macro's, in whichever file defines it
		if err := macros.placed(macros.set.Check()); err != nil {
			return nil, nil, err
		}
	}
	if src == nil {
		parsed, err = macros.set.ExpandIn(&macros.budget, parsed)
	} else {
		parsed, src.origin[name], err = macros.set.ExpandOrigin(&macros.budget, parsed)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name, err)
	}
	return parsed, macros, nil
}

// includeTables replaces each table of the entry's key, its behaviors or its maps,
// that names a file with that file, read as the entry's other files are; a table
// without file is the program or the map itself
func includeTables(fsys fs.FS, entry map[string]any, key, what, baseDir string, visited *[]string, macros *expansion, src *sources) error {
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

// defineMacros reads the macro_files of the entry, the file name, then its own
// [macros], into macros, and returns the entry without them.
func defineMacros(fsys fs.FS, entry map[string]any, name string, macros *expansion, visited *[]string) (map[string]any, error) {
	if raw, ok := entry["macro_files"]; ok {
		delete(entry, "macro_files")
		files, ok := raw.([]any)
		if !ok {
			return nil, errors.New("macro_files must be an array of file names")
		}
		for _, f := range files {
			file, ok := f.(string)
			if !ok {
				return nil, errors.New("macro_files must be an array of file names")
			}
			lib := path.Join(path.Dir(name), file)
			if visited != nil {
				*visited = append(*visited, lib)
			}
			data, err := fs.ReadFile(fsys, lib)
			if err != nil {
				return nil, fmt.Errorf("failed to read %s: %w", lib, err)
			}
			doc, err := toml.NewParser(data).Parse()
			if err != nil {
				return nil, fmt.Errorf("failed to parse %s: %w", lib, err)
			}
			rest, err := macros.define(lib, doc)
			if err != nil {
				return nil, inFile(lib, err)
			}
			if len(rest) > 0 {
				return nil, fmt.Errorf("macro file '%s' contains unexpected key '%s'; only [macros] allowed",
					file, slices.Sorted(maps.Keys(rest))[0])
			}
		}
	}
	return macros.define(path.Clean(name), entry)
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
