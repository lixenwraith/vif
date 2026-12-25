// Package resource applies one precedence rule to every runtime resource: its flag,
// -config-dir, the user root, the checkout's wad/, the system roots, then the
// embedded copy. It reads a scenario whole into the digested form a session serves
// a joiner, and validates what the paths resolve to without starting a runtime.
package resource

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/service"
)

// Options names the resource overrides a run was started with. An empty field
// selects config-root discovery; Embedded selects the built-in scenario and
// corpus and rejects Scenario and Content.
type Options struct {
	// Dir is an optional root searched before the user and system roots, in the
	// categorized scenario/, input/, audio/, content/, image/, bot/ layout. Empty
	// selects platform discovery.
	Dir string

	// Scenario is a scenario name, a scenario.toml path, or a scenario directory.
	Scenario string

	// Content is a corpus directory or a single content file.
	Content string

	// Keymap is a keymap file, or the name of one in a root's input/ or embedded;
	// Music and Sounds are explicit TOML overrides.
	Keymap string
	Music  string
	Sounds string

	// ForeignDir and ForeignKeymap mark Dir and Keymap as named by a vif.toml that is
	// not the player's own, a checkout's or a system root's: a keymap found through
	// one is read up to date, never written back.
	ForeignDir, ForeignKeymap bool

	// settingsScenario and settingsKeymap are what a vif.toml, or a session's offer
	// (NameScenario), named Scenario and Keymap: while they stand, a name is found in the
	// roots alone, never where the run started.
	settingsScenario, settingsKeymap string

	// Embedded forces the built-in scenario and corpus.
	Embedded bool

	// NoConfig reads no root's input/keymap.toml, as -no-config asks: the built-in
	// keys stand unless Keymap names one, which is read and never written back.
	NoConfig bool

	// Provided is a scenario already in hand rather than one to find: the bytes a
	// session coordinator sent because no root here held them. It wins over every
	// other selector, since a run holding one has already agreed to simulate
	// exactly those bytes.
	Provided *Scenario

	// Downloads is where scenarios sessions' hosts sent are found by digest, empty
	// for nowhere; SaveDownloads saves there one this run is sent.
	Downloads     string
	SaveDownloads bool

	// Populations is where a host with no user root keeps what its bots learn, as
	// a browser's page does; nil keeps them in the user root's bot/
	Populations Populations

	// Progress, where set, hears each file a scenario link fetches, so a page shows
	// them while the run waits on them.
	Progress Progress
}

// Progress hears a scenario link's files and bytes fetched so far (Options.Progress).
type Progress interface {
	Fetched(scenario string, files, bytes int)
}

// FilesWords is a scenario's files and their bytes as a line shows them, "3 files,
// 2.0 kB": kilobytes to a tenth below a megabyte, megabytes from one
func FilesWords(files, bytes int) string {
	unit, size := "files", fmt.Sprintf("%.1f kB", float64(bytes)/1024)
	if files == 1 {
		unit = "file"
	}
	if bytes >= 1<<20 {
		size = fmt.Sprintf("%.1f MB", float64(bytes)/(1<<20))
	}
	return fmt.Sprintf("%d %s, %s", files, unit, size)
}

// Validate reports conflicts between the overrides themselves.
func (o Options) Validate() error {
	if err := paths.CheckRoot(o.Dir); err != nil {
		return err
	}
	if o.Embedded && (o.Scenario != "" || o.Content != "") {
		return errors.New("-d is mutually exclusive with -s and -f")
	}
	return nil
}

// resolver holds the roots one Options resolves against.
type resolver struct {
	roots []string
}

func newResolver(o Options) resolver {
	return resolver{roots: paths.ConfigRoots(o.Dir)}
}

// ScenarioPath returns the scenario entry path, or the web link -s named, which
// LoadScenario reads. An empty path selects the embedded fighter scenario.
func ScenarioPath(o Options) (string, error) {
	if o.Embedded {
		return "", nil
	}
	if paths.IsScenarioLink(o.Scenario) {
		return o.Scenario, nil
	}
	if o.Scenario != "" {
		var info fs.FileInfo
		err := fs.ErrNotExist
		if o.Scenario != o.settingsScenario || !paths.IsScenarioName(o.Scenario) {
			info, err = os.Stat(o.Scenario)
		}
		if err == nil {
			if info.IsDir() {
				p := filepath.Join(o.Scenario, paths.ScenarioFile)
				if !fileExists(p) {
					return "", fmt.Errorf("%s not found in %s", paths.ScenarioFile, o.Scenario)
				}
				return p, nil
			}
			return o.Scenario, nil // explicit file: entry filename override
		}
		if !paths.ExternalFiles() {
			if o.Scenario == paths.FighterScenarioName {
				return "", nil
			}
			return "", fmt.Errorf("scenario %q not found: a browser holds only the embedded %s, and plays another from its link", o.Scenario, paths.FighterScenarioName)
		}
		switch {
		case !errors.Is(err, os.ErrNotExist):
			return "", fmt.Errorf("scenario %q: %w", o.Scenario, err)
		case !paths.IsScenarioName(o.Scenario):
			return "", fmt.Errorf("scenario %q not found", o.Scenario)
		}
		if p := newResolver(o).scenario(o.Scenario); p != "" {
			return p, nil
		}
		if o.Scenario == paths.FighterScenarioName {
			return "", nil
		}
		return "", fmt.Errorf("scenario %q not found as a path or in any configuration root", o.Scenario)
	}

	r := newResolver(o)
	return r.scenario(paths.FighterScenarioName), nil
}

// Scenarios names every scenario a run with these options starts by name: fighter,
// which the embedded copy answers for when no root holds it, then every one the
// roots' scenario/ trees hold, sorted. Each goes by its directory's name, or by its
// path below scenario/ where that name reaches another first; one a higher root
// holds at the same path is not named, since no name reaches it.
func Scenarios(o Options) []string {
	names := []string{paths.FighterScenarioName}
	if o.Embedded {
		return names
	}
	seen := map[string]bool{}
	for _, root := range newResolver(o).roots {
		paths.WalkScenarios(root, func(rel, _ string) bool {
			switch name := path.Base(rel); {
			case !seen[name] && name != paths.FighterScenarioName:
				names = append(names, name)
			case seen[name] && !seen[rel]:
				names = append(names, rel)
			}
			seen[path.Base(rel)], seen[rel] = true, true
			return true
		})
	}
	slices.Sort(names[1:])
	return names
}

// Keymap returns the keymap a run reads over the built-in table, nil for none, and
// what an error names it by: its file, or the name of an embedded one.
func Keymap(o Options) ([]byte, string, error) {
	path, embedded, _, err := keymap(o)
	if err != nil || path == "" {
		return embedded, o.Keymap, err
	}
	data, err := paths.ReadFile(path)
	return data, path, err
}

// keymap finds the keymap Options names: a file, or a name as input/<name>.toml in
// the roots and then embedded, else the roots' input/keymap.toml unless NoConfig;
// none is the built-in table alone. own says a run writes the file back up to date:
// one the player names or has in the -config-dir or user root, unless a vif.toml not
// theirs named it; never under NoConfig, nor a shared one (paths.Shared).
func keymap(o Options) (path string, embedded []byte, own bool, err error) {
	roots, file := newResolver(o).roots, paths.KeymapConfigFile
	var info fs.FileInfo
	err = fs.ErrNotExist
	if o.Keymap != o.settingsKeymap || !paths.IsKeymapName(o.Keymap) {
		info, err = os.Stat(o.Keymap)
	}
	switch {
	case o.Keymap == "":
	case err == nil && !info.IsDir():
		path = o.Keymap
	case paths.IsKeymapName(o.Keymap):
		file = o.Keymap + ".toml"
	case err == nil:
		return "", nil, false, fmt.Errorf("%s is a directory", o.Keymap)
	default:
		return "", nil, false, err // a path, which names no file
	}
	if path == "" && (o.Keymap != "" || !o.NoConfig) {
		path = paths.FindFile(roots, paths.InputDirName, file)
	}
	switch {
	case path != "":
	case o.Keymap == "":
		return "", nil, false, nil
	default:
		if embedded, err = fs.ReadFile(asset.Keymaps, file); err == nil {
			return "", embedded, false, nil
		}
		if !paths.ExternalFiles() {
			return "", nil, false, fmt.Errorf("keymap %q not found: a browser holds only the embedded keymaps", o.Keymap)
		}
		return "", nil, false, fmt.Errorf("keymap %q not found as a file, in a configuration root or embedded", o.Keymap)
	}
	dir := o.Dir
	if o.ForeignDir {
		dir = ""
	}
	own = paths.OwnRoot(dir, filepath.Dir(filepath.Dir(path)))
	if o.Keymap != "" {
		own = !o.ForeignKeymap
	}
	return path, nil, own && !o.NoConfig && !paths.Shared(path), nil
}

// ApplySettings gives Dir, Scenario, Content and Keymap what the settings s, read
// into store, hold in [paths], a flag's over vif.toml's, Scenario and Content not
// under Embedded, and its downloads; a Dir or Keymap a vif.toml not the player's own
// names is foreign, read and never written back, and a scenario or keymap name any
// vif.toml gives is the roots'. Every host builds its Options so.
func (o *Options) ApplySettings(s paths.Settings, store *paths.SettingsStore) {
	named := func(key, v string) string { // v where a file named it: settings no Config holds are a file's
		if store != nil && store.Config != nil {
			if from, _ := store.Config.SourceOf(key); from != config.SourceFile {
				return ""
			}
		}
		return v
	}
	mine, p := store != nil && store.Own, s.Paths
	o.Dir, o.ForeignDir = p.Root, named("paths.root", p.Root) != "" && !mine
	o.Keymap, o.settingsKeymap = p.Keymap, named("paths.keymap", p.Keymap)
	o.ForeignKeymap = o.settingsKeymap != "" && !mine
	if !o.Embedded {
		o.Scenario, o.Content, o.settingsScenario = p.Scenario, p.Content, named("paths.scenario", p.Scenario)
	}
	o.Downloads, o.SaveDownloads = cmp.Or(p.Downloads, paths.DefaultDownloadsDir()), s.Session.SaveDownloads
}

// NameScenario has the scenario a far end names looked for below the roots alone, and
// none where that is a path or a web link, which are this machine's own to give.
func (o *Options) NameScenario(name string) {
	if !paths.IsScenarioName(name) {
		name = ""
	}
	o.Scenario, o.settingsScenario = name, name
}

// UpgradeKeymap brings the player's own keymap up to this build's in place
// (input.UpgradeKeymapFile), as paths.SettingsStore.Upgrade does vif.toml, and returns
// the status line naming the changes, "" when there were none; another's is left as
// it is, the line naming what the run reads differently, and one that is no keymap
// is for the run to refuse.
func UpgradeKeymap(o Options) string {
	path, _, own, err := keymap(o)
	switch {
	case err != nil || path == "":
		return ""
	case !own: // a binding filled from the default reads the same, so goes unsaid
		data, err := paths.ReadFile(path)
		_, notes, uerr := input.UpgradeKeymap(data)
		notes = slices.DeleteFunc(notes, func(n string) bool { return strings.HasPrefix(n, "added ") })
		if err == nil && uerr == nil && len(notes) > 0 {
			return fmt.Sprintf("Keymap %s read up to date: %s", path, strings.Join(notes, "; "))
		}
		return ""
	}
	notes, _, err := input.UpgradeKeymapFile(path)
	switch {
	case err != nil:
		return fmt.Sprintf("Keymap %s not brought up to date: %s", path, err)
	case len(notes) == 0:
		return ""
	}
	return "Keymap brought up to date: " + strings.Join(notes, "; ")
}

// DefaultBot is the generic bot shipped, bound to no scenario
const DefaultBot = "default"

// BotGraph resolves a bot graph by path or by name: an existing file wins, and a
// name finds bot/<name>.toml under the configured roots, the player's own, then the
// bot sc carries of that name, then the embedded copy. No name is the scenario's
// own bot, the first it lists, or DefaultBot where it lists none. A graph is a
// participant's, so -d does not pin it. Returns the document and the graph's name.
func BotGraph(o Options, sc Scenario, spec string) ([]byte, string, error) {
	if spec == "" {
		spec = DefaultBot
		if own := sc.Bots(); len(own) > 0 {
			spec = own[0]
		}
	} else if info, err := os.Stat(spec); err == nil && !info.IsDir() {
		data, err := os.ReadFile(spec)
		return data, strings.TrimSuffix(filepath.Base(spec), ".toml"), err
	}
	if (!paths.IsScenarioName(spec) || filepath.Base(spec) != spec) && paths.ExternalFiles() {
		return nil, "", fmt.Errorf("bot graph %q not found", spec)
	}
	file := spec + ".toml"
	if p := paths.FindFile(newResolver(o).roots, paths.BotDirName, file); p != "" {
		data, err := os.ReadFile(p)
		return data, spec, err
	}
	if data, ok := sc.Bot(spec); ok {
		return data, spec, nil
	}
	data, err := fs.ReadFile(asset.DefaultBots, file)
	switch {
	case err == nil:
		return data, spec, nil
	case !paths.ExternalFiles():
		return nil, "", fmt.Errorf("bot graph %q not found: a browser holds only the embedded graphs and its scenario's", spec)
	}
	return nil, "", fmt.Errorf("bot graph %q not found as a path, in a configuration root, in scenario %s or embedded", spec, sc.Shown())
}

// Files supplies the ordered configuration roots to FileService. Resolution
// and host I/O stay in that service; this package remains the composition-time
// owner of root selection.
func Files(o Options) service.FileSource {
	return service.FileSource{Roots: paths.ConfigRoots(o.Dir)}
}

// Corpus locates the content corpus: the scenario's own when its entry names one,
// else the roots'. An empty source selects embedded content.
func Corpus(o Options, sc Scenario) (service.ContentSource, error) {
	if fsys, ok := sc.Content(); ok {
		return service.ContentSource{FS: fsys, Label: "scenario " + sc.Name, Explicit: true}, nil
	}
	if o.Embedded {
		return service.ContentSource{}, nil
	}
	if p := o.Content; p != "" {
		info, err := os.Stat(p)
		if err != nil {
			return service.ContentSource{}, err
		}
		if info.IsDir() {
			return service.ContentSource{Dir: p, Explicit: true}, nil
		}
		return service.ContentSource{
			Dir:      filepath.Dir(p),
			Pin:      filepath.Base(p),
			Explicit: true,
		}, nil
	}

	r := newResolver(o)
	if p := r.dir(paths.ContentDirName); p != "" {
		return service.ContentSource{Dir: p}, nil
	}
	return service.ContentSource{}, nil
}

// Audio resolves the audio documents on disk: the bank's own below audio/bank, each
// in the first root holding it, and the optional music and sound overrides. An empty
// path leaves what the binary embeds.
func Audio(o Options) (service.AudioSource, error) {
	roots := newResolver(o).roots
	music, err := paths.ConfigFile(roots, o.Music, paths.AudioDirName, paths.MusicConfigFile)
	if err != nil {
		return service.AudioSource{}, fmt.Errorf("music config: %w", err)
	}
	sounds, err := paths.ConfigFile(roots, o.Sounds, paths.AudioDirName, paths.SoundConfigFile)
	if err != nil {
		return service.AudioSource{}, fmt.Errorf("sound config: %w", err)
	}
	src := service.AudioSource{MusicPath: music, SoundPath: sounds}
	bank := filepath.Join(paths.AudioDirName, paths.BankDirName)
	src.BankSounds = paths.FindFile(roots, bank, asset.BankSounds)
	src.BankMusic = paths.FindFile(roots, bank, asset.BankMusic)
	return src, nil
}

// scenario finds name below each root's scenario/ in turn: a path exactly, a bare
// name as the first directory of that name WalkScenarios reaches.
func (r resolver) scenario(name string) string {
	bare := filepath.Base(name) == name
	for _, root := range r.roots {
		found := filepath.Join(root, paths.ScenarioDirName, name, paths.ScenarioFile)
		if fileExists(found) {
			return found
		}
		found = ""
		if bare {
			paths.WalkScenarios(root, func(rel, dir string) bool {
				if path.Base(rel) == name {
					found = filepath.Join(dir, paths.ScenarioFile)
				}
				return found == ""
			})
		}
		if found != "" {
			return found
		}
	}
	return ""
}

func (r resolver) dir(category string) string {
	for _, root := range r.roots {
		if candidate := filepath.Join(root, category); dirExists(candidate) {
			return candidate
		}
	}
	return ""
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
