package resource

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/manifest"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/service"
	"github.com/lixenwraith/vif/internal/system"
)

// Check validates every resolved external resource without starting the game.
func Check(o Options, w io.Writer) error {
	if err := o.Validate(); err != nil {
		return err
	}
	event.EnsureRegistry()

	sc, err := checkScenario(o, w)
	if err != nil {
		return err
	}
	if err := checkKeymap(o, w); err != nil {
		return err
	}
	if err := checkAudio(o, w); err != nil {
		return err
	}
	if err := checkContent(o, sc, w); err != nil {
		return err
	}
	return checkBots(o, sc, w)
}

func checkKeymap(o Options, w io.Writer) error {
	path, data, own, err := keymap(o)
	if err != nil {
		return err
	}
	switch {
	case path != "":
		if data, err = paths.ReadFile(path); err != nil {
			return fmt.Errorf("keymap %w", err)
		}
	case data == nil:
		_ = input.DefaultKeyTable() // parse and validate the embedded document
		fmt.Fprintln(w, "keymap ok: embedded default")
		return nil
	default:
		path = "embedded " + o.Keymap
	}
	_, notes, err := input.UpgradeKeymap(data)
	switch {
	case err != nil:
		return fmt.Errorf("keymap %s: %w", path, err)
	case len(notes) == 0:
		fmt.Fprintln(w, "keymap ok:", path)
	case own:
		fmt.Fprintf(w, "keymap %s: %s: %s\n", path, paths.WriteBack(path), strings.Join(notes, "; "))
	default:
		fmt.Fprintf(w, "keymap %s: a run reads it up to date: %s\n", path, strings.Join(notes, "; "))
	}
	return nil
}

// ValidateScenario reads a scenario, compiles its behavior programs, loads it into a
// throwaway machine, whose species names resolve against them, and checks every
// system it names against this build: each stage runs whatever the one before found,
// and every fault comes placed in its file. `-check` proves it before a run starts,
// and an operator changing scenario mid-run before the run it replaces is torn down.
func ValidateScenario(o Options) (Scenario, error) {
	sc, err := LoadScenario(o)
	if err != nil {
		return Scenario{}, err
	}
	programs, err := sc.Behaviors()
	if err != nil {
		return Scenario{}, err
	}
	loot, err := sc.Loot()
	if err != nil {
		return Scenario{}, err
	}
	set, err := system.CompileBehaviors(programs, loot)
	faults := dialect.At(nil, err)
	if set != nil {
		m, err := machineOf(sc, set.Declared())
		faults = append(faults, dialect.At(nil, err)...)
		faults = append(faults, checkSystems(m)...)
		faults = append(faults, dialect.At(nil, CheckLocalTriggers(sc, m.LocalTriggers()))...)
	}
	if len(faults) > 0 {
		return Scenario{}, fmt.Errorf("scenario %s: %w", sc.Name, sc.Place(faults))
	}
	return sc, nil
}

// Place puts each fault err holds in the file of s it sits in, at its path there
// (fsm.Locate); any other err is returned as it is
func (s Scenario) Place(err error) error {
	if _, ok := err.(dialect.Faults); !ok || !s.Loaded() {
		return err
	}
	return fsm.Locate(s.FS(), s.Entry(), err)
}

// CheckLocalTriggers refuses a scenario seating more than one player whose machine
// a local event moves, naming the first such transition: only the instance whose
// player made the event can judge it, and an authority that is another takes its
// word (D-20), which one player may give for a machine no other plays under. Such
// a scenario has max_players = 1.
func CheckLocalTriggers(sc Scenario, local []string) error {
	if sc.MaxPlayers <= 1 || len(local) == 0 {
		return nil
	}
	first := local[0]
	if len(local) > 1 {
		first += fmt.Sprintf(" and %d more", len(local)-1)
	}
	return dialect.Faults{{Path: dialect.Path{"max_players"}, Msg: fmt.Sprintf("a local event moves its machine (%s), "+
		"which a run of one player alone takes: max_players is %d, want 1", first, sc.MaxPlayers)}}
}

// machineOf compiles sc's machine as a run does, its regions and states declared,
// its programs' names declared; the machine comes with what its load refuses
func machineOf(sc Scenario, declared component.Declared) (*fsm.Machine[*engine.World], error) {
	m := fsm.NewMachine[*engine.World]()
	manifest.RegisterFSMComponents(m, declared)
	doc, err := sc.Document()
	if err != nil {
		return m, err
	}
	return m, m.LoadScenarioFromMap(doc)
}

// checkScenario reports what a peer would compare: the name, the digest, and
// where it came from, and the players it runs with.
func checkScenario(o Options, w io.Writer) (Scenario, error) {
	sc, err := ValidateScenario(o)
	if err != nil {
		return Scenario{}, err
	}
	source, err := ScenarioPath(o)
	if err != nil {
		return Scenario{}, err
	}
	if source == "" {
		source = "embedded fighter"
	}
	fmt.Fprintf(w, "scenario ok: %s (%s, %d files, sha256:%s, players %d..%d)\n",
		source, sc.Name, sc.Files(), sc.Short(), sc.MinPlayers, sc.MaxPlayers)
	fmt.Fprintln(w, "systems ok")
	programs, err := sc.Behaviors()
	if err != nil {
		return Scenario{}, err
	}
	loot, err := sc.Loot()
	if err != nil {
		return Scenario{}, err
	}
	kinds, _ := loot["loot"].(map[string]any)
	tables, _ := loot["drops"].(map[string]any)
	layouts, _ := loot["maps"].(map[string]any)
	for _, line := range []struct {
		key   string
		names []string
	}{
		{"behaviors", slices.Sorted(maps.Keys(programs))},
		{"loot", slices.Sorted(maps.Keys(kinds))},
		{"drops", slices.Sorted(maps.Keys(tables))},
		{"maps", slices.Sorted(maps.Keys(layouts))},
	} {
		fmt.Fprintf(w, "%s ok: %d", line.key, len(line.names))
		if len(line.names) > 0 {
			fmt.Fprintf(w, " (%s)", strings.Join(line.names, ", "))
		}
		fmt.Fprintln(w)
	}
	return sc, nil
}

// checkSystems validates every system name the config references, and every
// required dependency the resulting system set would leave unsatisfied
func checkSystems(m *fsm.Machine[*engine.World]) dialect.Faults {
	profiles := manifest.SystemProfiles()
	valid := make(map[string]bool, len(profiles))
	for _, p := range profiles {
		valid[p.Name] = true
	}
	// A context system toggles as any other, so a list that narrows names it
	for _, def := range manifest.ContextSystems {
		valid[def.Name] = true
	}

	var faults dialect.Faults
	check := func(at dialect.Path, names []string) {
		for i, n := range names {
			if !valid[n] {
				faults = append(faults, dialect.Fault{Path: at.Index(i), Msg: fmt.Sprintf("unknown system %q", n)})
			}
		}
	}

	global := m.GetSystemsConfig()
	if global != nil {
		check(dialect.Path{"systems", "disabled_systems"}, global.DisabledSystems)
		check(dialect.Path{"systems", "only_systems"}, global.OnlySystems)
	}
	for _, r := range m.DeclaredRegions() {
		cfg := m.GetRegionConfig(r)
		if cfg == nil {
			continue
		}
		check(dialect.Path{"regions", r, "enabled_systems"}, cfg.EnabledSystems)
		check(dialect.Path{"regions", r, "disabled_systems"}, cfg.DisabledSystems)
		check(dialect.Path{"regions", r, "only_systems"}, cfg.OnlySystems)
	}
	return append(faults, checkSystemDependencies(m, profiles, global)...)
}

// checkSystemDependencies reports every enabled system whose required
// dependency the config disables. Each region is evaluated alone, on its
// only_systems or the global baseline: running beside others, the union stays
// closed and ApplySystems keeps a disabled requirement on.
func checkSystemDependencies(m *fsm.Machine[*engine.World], profiles []manifest.SystemProfile,
	global *fsm.SystemsConfig) dialect.Faults {

	base := make(map[string]bool, len(profiles))
	for _, p := range profiles {
		base[p.Name] = global.Enabled(p.Name)
	}

	var faults dialect.Faults
	collect := func(at dialect.Path, enabled map[string]bool) {
		for _, p := range profiles {
			if !enabled[p.Name] {
				continue
			}
			for _, dep := range p.Requires {
				if dep.Strength == engine.DepRequired && !enabled[dep.Name] {
					faults = append(faults, dialect.Fault{Path: at, Msg: fmt.Sprintf(
						"%s requires %s, which is off: enable %s, or disable %s", p.Name, dep.Name, dep.Name, p.Name)})
				}
			}
		}
	}

	collect(dialect.Path{"systems"}, base)
	for _, r := range m.DeclaredRegions() {
		cfg := m.GetRegionConfig(r)
		if cfg == nil {
			continue
		}
		enabled := maps.Clone(base)
		if cfg.OnlySystems != nil {
			for _, p := range profiles {
				enabled[p.Name] = slices.Contains(cfg.OnlySystems, p.Name)
			}
		}
		for _, n := range cfg.DisabledSystems {
			enabled[n] = false
		}
		for _, n := range cfg.EnabledSystems {
			enabled[n] = true
		}
		collect(dialect.Path{"regions", r}, enabled)
	}
	return faults
}

// checkContent loads the corpus and reports accepted and rejected files
func checkContent(o Options, sc Scenario, w io.Writer) error {
	src, err := Corpus(o, sc)
	if err != nil {
		return fmt.Errorf("content path: %w", err)
	}

	svc := service.NewContentService(src, 0) // validation only; block order is irrelevant
	if err := svc.Init(); err != nil {
		return err
	}

	c := svc.Corpus()
	fmt.Fprintf(w, "content ok: %s (%d files, %d blocks, %d lines)\n",
		svc.Label(), len(c.Sources), c.BlockCount(), c.LineCount())

	for _, s := range c.Sources {
		fmt.Fprintf(w, "  ok    %-32s %4d blocks %6d lines\n", s.Name, len(s.Blocks), s.Lines)
	}
	for _, r := range c.Rejected {
		fmt.Fprintf(w, "  skip  %-32s %s\n", r.Name, r.Reason)
	}
	return nil
}

// checkBots parses every graph a name can resolve to, in each root, in the
// scenario and embedded, so a broken one fails here rather than when -bot or
// :bot add first loads it.
func checkBots(o Options, sc Scenario, w io.Writer) error {
	var faults []error
	// Globbed inside the directory, so a root's own path is never read as a pattern
	parse := func(fsys fs.FS, where func(file string) string) {
		files, _ := fs.Glob(fsys, "*.toml")
		for _, file := range files {
			data, err := fs.ReadFile(fsys, file)
			if err == nil {
				_, err = bot.ParseGraph(where(file), data)
			}
			if err != nil {
				faults = append(faults, err)
				continue
			}
			fmt.Fprintln(w, "bot ok:", where(file))
		}
	}
	for _, root := range newResolver(o).roots {
		dir := filepath.Join(root, paths.BotDirName)
		parse(os.DirFS(dir), func(file string) string { return filepath.Join(dir, file) })
	}
	for _, name := range sc.Bots() {
		data, _ := sc.Bot(name)
		if _, err := bot.ParseGraph(name, data); err != nil {
			faults = append(faults, fmt.Errorf("scenario %s: %w", sc.Shown(), err))
			continue
		}
		fmt.Fprintf(w, "bot ok: scenario %s %s\n", sc.Shown(), name)
	}
	parse(asset.DefaultBots, func(file string) string { return "embedded " + strings.TrimSuffix(file, ".toml") })
	return errors.Join(faults...)
}
