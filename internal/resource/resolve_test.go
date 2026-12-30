package resource

import (
	"flag"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lixenwraith/config"
	configflags "github.com/lixenwraith/config/flags"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/paths"
)

func writeFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestResolutionPrecedence pins the ordering rule: an earlier root wins over a
// later one, for files and for directories alike, and a flag's name is first a file
// where the run started, which a scenario or keymap name vif.toml gives never is.
func TestResolutionPrecedence(t *testing.T) {
	base := t.TempDir()
	user, system := filepath.Join(base, "user"), filepath.Join(base, "system")

	systemScenario := filepath.Join(system, paths.ScenarioDirName, paths.FighterScenarioName, paths.ScenarioFile)
	writeFixture(t, systemScenario)
	r := resolver{roots: []string{user, system}}
	if got := r.scenario(paths.FighterScenarioName); got != systemScenario {
		t.Fatalf("scenario path = %q, want the system root's file %q", got, systemScenario)
	}

	userScenario := filepath.Join(user, paths.ScenarioDirName, paths.FighterScenarioName, paths.ScenarioFile)
	writeFixture(t, userScenario)
	if got := r.scenario(paths.FighterScenarioName); got != userScenario {
		t.Fatalf("scenario path = %q, want the user root's file %q", got, userScenario)
	}

	systemContent := filepath.Join(system, paths.ContentDirName)
	if err := os.MkdirAll(systemContent, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := r.dir(paths.ContentDirName); got != systemContent {
		t.Fatalf("content dir = %q, want the system root %q", got, systemContent)
	}
	userContent := filepath.Join(user, paths.ContentDirName)
	if err := os.MkdirAll(userContent, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := r.dir(paths.ContentDirName); got != userContent {
		t.Fatalf("content dir = %q, want the user root %q", got, userContent)
	}

	home, cwd := t.TempDir(), t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "HOME", "AppData", "home"} {
		t.Setenv(name, home)
	}
	t.Setenv(paths.SystemRootsEnv, "")
	t.Chdir(cwd)
	writeFixture(t, filepath.Join(cwd, "td", paths.ScenarioFile))
	writeFixture(t, filepath.Join(cwd, "vim"))
	rootScenario := filepath.Join(user, paths.ScenarioDirName, "td", paths.ScenarioFile)
	writeFixture(t, rootScenario)
	writeKeymap(t, filepath.Join(user, paths.SettingsFile), "[paths]\nscenario = \"td\"\nkeymap = \"vim\"\n")
	for _, c := range []struct {
		args             []string
		scenario, keymap string
	}{
		{nil, rootScenario, ""},
		{[]string{"-s", "td", "-k", "vim"}, filepath.Join("td", paths.ScenarioFile), "vim"},
	} {
		s, h, err := paths.LoadSettings(user, nil, flags(append([]string{"-config-dir", user}, c.args...)...))
		if err != nil {
			t.Fatal(err)
		}
		var o Options
		o.ApplySettings(s, h)
		scenario, err := ScenarioPath(o)
		file, _, _, kerr := keymap(o)
		if err != nil || kerr != nil || scenario != c.scenario || file != c.keymap {
			t.Errorf("%q: scenario %q, keymap %q, %v, %v; want %q and %q", c.args, scenario, file, err, kerr, c.scenario, c.keymap)
		}
	}
}

// TestARunWritesBackOnlyThePlayersOwnKeymap: a keymap an older build left is written
// back up to date, the status line naming the changes, when it is the player's own:
// in the user or -config-dir root, or named by -k. A system root's, one a foreign
// vif.toml names and a file that is no keymap stay as they are, the line naming what
// a run reads differently; a refusal names it.
func TestARunWritesBackOnlyThePlayersOwnKeymap(t *testing.T) {
	doc := "# mine\n[normal]\na = \"unknown_action\"\nh = \"motion_right\" # mine\n"
	dir, system, named, home := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "mine.toml"), t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "HOME", "AppData", "home"} {
		t.Setenv(name, home) // every variable a platform finds the user root by
	}
	t.Setenv(paths.SystemRootsEnv, system)
	if rel, err := filepath.Rel(home, paths.UserRoot()); err != nil || !filepath.IsLocal(rel) || !slices.Contains(paths.ConfigRoots(""), system) {
		t.Skip("the user root lies elsewhere, or system roots are not read here")
	}
	user := filepath.Join(paths.UserRoot(), paths.InputDirName, paths.KeymapConfigFile)
	site := filepath.Join(system, paths.InputDirName, paths.KeymapConfigFile)
	for _, c := range []struct {
		o         Options
		user, own bool
	}{
		{Options{Dir: dir}, false, true},
		{Options{Keymap: named}, false, true},
		{Options{}, true, true},
		{Options{}, false, false},
		{Options{Dir: dir, ForeignDir: true}, false, false},
		{Options{Keymap: named, ForeignKeymap: true}, false, false},
		{Options{Dir: system}, true, false},
		{Options{Keymap: site}, false, false},
	} {
		for _, root := range []string{dir, system} {
			writeKeymap(t, filepath.Join(root, paths.InputDirName, paths.KeymapConfigFile), doc)
		}
		writeKeymap(t, named, doc)
		if os.Remove(user); c.user {
			writeKeymap(t, user, doc)
		}
		path, _, own, err := keymap(c.o)
		if err != nil || own != c.own {
			t.Fatalf("%+v: %s is the player's own %v, %v", c.o, path, own, err)
		}
		before, _ := os.ReadFile(path)
		said := UpgradeKeymap(c.o)
		got, _ := os.ReadFile(path)
		switch {
		case !c.own && string(got) != string(before):
			t.Errorf("%+v, not the player's, written:\n%s", c.o, got)
		case !c.own && !strings.HasPrefix(said, "Keymap "+path+" read up to date: reset to the default: normal.a: "):
			t.Errorf("%+v, not the player's: %q", c.o, said)
		case c.own && (!strings.HasPrefix(said, "Keymap brought up to date: reset to the default: normal.a: ") ||
			!strings.Contains(string(got), "# mine\n[normal]\n") || !strings.Contains(string(got), `h = "motion_right" # mine`) ||
			strings.Contains(string(got), "unknown_action")):
			t.Errorf("%+v, the player's own: %q, written:\n%s", c.o, said, got)
		}
	}
	writeKeymap(t, site, "[normal]\nh = \"motion_right\"\n") // the rest filled from the default
	if said := UpgradeKeymap(Options{Keymap: site}); said != "" {
		t.Errorf("a system root's keymap a run reads as written: %q", said)
	}
	settings := "schema = 1\n[map]\nwidth = 80\n"
	writeKeymap(t, named, settings)
	if said, err := UpgradeKeymap(Options{Keymap: named}), checkKeymap(Options{Keymap: named}, io.Discard); said != "" || err == nil {
		t.Errorf("a file that is no keymap: %q, -check %v", said, err)
	}
	if got, _ := os.ReadFile(named); string(got) != settings {
		t.Errorf("a file that is no keymap was written:\n%s", got)
	}
	writeKeymap(t, named, doc)
	if err := os.Chmod(named, 0o444); err != nil {
		t.Fatal(err)
	}
	if said := UpgradeKeymap(Options{Keymap: named}); said != "Keymap "+named+" not brought up to date: the file is read-only" {
		t.Errorf("a read-only keymap of the player's: %q", said)
	}
}

// TestAKeymapThatIsNoRegularFileIsRefused: a pipe, or a link to /dev/null, named as
// the keymap is refused as a vif.toml that is none is, by a run, by -check and by the
// start's write; -no-config is how a run reads the built-in keys alone.
func TestAKeymapThatIsNoRegularFileIsRefused(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), paths.KeymapConfigFile)
	if err := exec.Command("mkfifo", pipe).Run(); err != nil {
		t.Fatal(err)
	}
	o := Options{Keymap: pipe}
	if _, _, err := Keymap(o); err == nil || err.Error() != pipe+": must be a regular file" || checkKeymap(o, io.Discard) == nil {
		t.Errorf("a run reads a pipe for the keymap: %v", err)
	}
	if said := UpgradeKeymap(o); said != "Keymap "+pipe+" not brought up to date: must be a regular file" {
		t.Errorf("the start's write: %q", said)
	}
}

// TestAKeymapIsNamedByItsFileOrItsName: -k and vif.toml take a file, or a name found
// as input/<name>.toml in a root before the embedded keymap of that name, which a
// run never writes and a directory so named where vif runs does not hide; a name
// nothing holds and a path naming no file are refused.
func TestAKeymapIsNamedByItsFileOrItsName(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "HOME", "AppData", "home"} {
		t.Setenv(name, home)
	}
	t.Setenv(paths.SystemRootsEnv, "")
	t.Chdir(home)
	writeKeymap(t, filepath.Join(home, "vim", "notes"), "")
	writeKeymap(t, filepath.Join(dir, paths.SettingsFile), "[paths]\nkeymap = \"vim\"\n")
	s, h, err := paths.LoadSettings(dir, nil, flags("-config-dir", dir))
	var o Options
	if o.ApplySettings(s, h); err != nil || o.Dir != dir || o.Keymap != "vim" {
		t.Fatalf("vif.toml's keymap = \"vim\" names %q, %v", o.Keymap, err)
	}
	shipped, _ := fs.ReadFile(asset.Keymaps, "vim.toml")
	if data, from, err := Keymap(o); err != nil || len(shipped) == 0 || string(data) != string(shipped) || from != "vim" || UpgradeKeymap(o) != "" {
		t.Fatalf("the embedded vim keymap: %q from %q, %v", data, from, err)
	}
	if err := checkKeymap(o, io.Discard); err != nil {
		t.Errorf("-check of the embedded vim keymap: %v", err)
	}
	mine := filepath.Join(dir, paths.InputDirName, "vim.toml")
	writeKeymap(t, mine, "[normal]\nh = \"undo\"\n")
	if data, from, err := Keymap(o); err != nil || string(data) != "[normal]\nh = \"undo\"\n" || from != mine {
		t.Errorf("a root's vim keymap: %q from %q, %v", data, from, err)
	}
	for _, name := range []string{"nosuch", "nosuch.toml", filepath.Join(dir, "nosuch")} {
		if data, _, err := Keymap(Options{Dir: dir, Keymap: name}); err == nil {
			t.Errorf("%s: read %q", name, data)
		}
	}
}

// TestApplySettingsFillsWhatNoFlagNamed: vif.toml's [paths] gives each of the root,
// scenario, content and keymap no flag named its value, a flag's standing as given,
// even empty, scenario and content not under -d; a root or keymap that a vif.toml
// not the player's own names is foreign, and the scenario and keymap any names its.
// Its downloads directory, or the default one, and switch are taken.
func TestApplySettingsFillsWhatNoFlagNamed(t *testing.T) {
	dir := t.TempDir()
	writeKeymap(t, filepath.Join(dir, paths.SettingsFile), "[paths]\nroot = \"/r\"\nscenario = \"td\"\ncontent = \"/c\"\n"+
		"keymap = \"/k.toml\"\ndownloads = \"/dl\"\n[session]\nsave_downloads = true\n")
	named := Options{Dir: "/r", Scenario: "td", Content: "/c", Keymap: "/k.toml", Downloads: "/dl", SaveDownloads: true,
		settingsScenario: "td", settingsKeymap: "/k.toml"}
	foreign, unnamed := named, named
	foreign.ForeignDir, foreign.ForeignKeymap = true, true
	unnamed.Scenario, unnamed.settingsScenario = "", ""
	for _, c := range []struct {
		name    string
		args    []string
		o, want Options
		own     bool
	}{
		{"own", nil, Options{}, named, true},
		{"foreign", nil, Options{}, foreign, false},
		{"flags", []string{"-config-dir", "/f", "-k", "f.toml", "-s", "s"}, Options{},
			Options{Dir: "/f", Keymap: "f.toml", Scenario: "s", Content: "/c", Downloads: "/dl", SaveDownloads: true}, false},
		{"-s= given empty", []string{"-s="}, Options{}, unnamed, true},
		{"embedded", nil, Options{Embedded: true},
			Options{Embedded: true, Dir: "/r", Keymap: "/k.toml", Downloads: "/dl", SaveDownloads: true, settingsKeymap: "/k.toml"}, true},
	} {
		s, h, err := paths.LoadSettings(dir, nil, flags(c.args...))
		if err != nil {
			t.Fatal(err)
		}
		o := c.o
		h.Own = c.own
		if o.ApplySettings(s, h); o != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, o, c.want)
		}
	}
	var kept config.Memory
	kept.Store([]byte("[paths]\nroot = \"\"\nkeymap = \"\"\n"))
	s, h, err := paths.LoadSettings("", &kept)
	if err != nil {
		t.Fatal(err)
	}
	var o Options
	h.Own = false
	if o.ApplySettings(s, h); o != (Options{Downloads: paths.DefaultDownloadsDir()}) {
		t.Errorf("an empty [paths], not the player's: %+v", o)
	}
}

// flags binds args, flags that default from vif.toml's [paths], as vif binds its own
func flags(args ...string) func(*config.Config) error {
	return func(c *config.Config) error {
		set, names := flag.NewFlagSet("vif", flag.ContinueOnError), map[string]string{
			"config-dir": "paths.root", "s": "paths.scenario", "f": "paths.content", "k": "paths.keymap"}
		for name := range names {
			set.String(name, "", "")
		}
		if err := set.Parse(args); err != nil {
			return err
		}
		return c.BindFlags(configflags.Of(set), names)
	}
}

// TestCheckSaysWhatARunDoesWithAKeymap: -check names what bringing a keymap up to
// date changes and whether a run writes it back, reads it so as another's, or reads
// it so as its file may not be written, leaving it as it is.
func TestCheckSaysWhatARunDoesWithAKeymap(t *testing.T) {
	doc := "[normal]\na = \"unknown_action\"\n"
	dir := t.TempDir()
	path := filepath.Join(dir, paths.InputDirName, paths.KeymapConfigFile)
	writeKeymap(t, path, doc)
	for _, c := range []struct {
		foreign bool
		mode    os.FileMode
		want    string
	}{
		{false, 0o644, "a run writes it back up to date"},
		{true, 0o644, "a run reads it up to date"},
		{false, 0o444, "a run reads it up to date, as the file is read-only"},
	} {
		if err := os.Chmod(path, c.mode); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := checkKeymap(Options{Dir: dir, ForeignDir: c.foreign}, &out); err != nil {
			t.Fatal(err)
		}
		if line := "keymap " + path + ": " + c.want + ": reset to the default: normal.a: "; !strings.HasPrefix(out.String(), line) {
			t.Errorf("-check said %q, want %q", out.String(), line)
		}
		if got, _ := os.ReadFile(path); string(got) != doc {
			t.Errorf("-check wrote:\n%s", got)
		}
	}
}

func writeKeymap(t *testing.T, path, doc string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCategorizedRootResolvesEveryResource covers the operator-root path end to
// end, and the strictness the explicit overrides apply.
func TestCategorizedRootResolvesEveryResource(t *testing.T) {
	root := t.TempDir()
	scenario := filepath.Join(root, paths.ScenarioDirName, paths.FighterScenarioName, paths.ScenarioFile)
	keymap := filepath.Join(root, paths.InputDirName, paths.KeymapConfigFile)
	music := filepath.Join(root, paths.AudioDirName, paths.MusicConfigFile)
	sounds := filepath.Join(root, paths.AudioDirName, paths.SoundConfigFile)
	bank := filepath.Join(root, paths.AudioDirName, paths.BankDirName)
	bankMusic, bankSounds := filepath.Join(bank, asset.BankMusic), filepath.Join(bank, asset.BankSounds)
	content := filepath.Join(root, paths.ContentDirName)
	graph := filepath.Join(root, paths.BotDirName, "mine.toml")
	for _, path := range []string{scenario, keymap, music, sounds, bankMusic, bankSounds, graph} {
		writeFixture(t, path)
	}
	if err := os.MkdirAll(content, 0o755); err != nil {
		t.Fatal(err)
	}

	o := Options{Dir: root}
	if got, err := ScenarioPath(o); err != nil || got != scenario {
		t.Fatalf("scenario = %q, %v; want %q", got, err, scenario)
	}
	if _, got, err := Keymap(o); err != nil || got != keymap {
		t.Fatalf("keymap = %q, %v; want %q", got, err, keymap)
	}
	if got, err := Corpus(o, Scenario{}); err != nil || got.Dir != content {
		t.Fatalf("content = %+v, %v; want %q", got, err, content)
	}
	got, err := Audio(o)
	if err != nil || got.MusicPath != music || got.SoundPath != sounds {
		t.Fatalf("audio = %+v, %v; want %q and %q", got, err, music, sounds)
	}
	if got.BankSounds != bankSounds || got.BankMusic != bankMusic {
		t.Fatalf("bank = %q and %q, want the root's %q and %q", got.BankSounds, got.BankMusic, bankSounds, bankMusic)
	}
	if roots := Files(o).Roots; len(roots) == 0 || roots[0] != root {
		t.Fatalf("file roots = %v, want operator root %q first", roots, root)
	}
	if data, name, err := BotGraph(o, Scenario{}, "mine"); err != nil || string(data) != "fixture" || name != "mine" {
		t.Fatalf("bot graph = %q named %q, %v; want the root's fixture", data, name, err)
	}
	if _, _, err := BotGraph(o, Scenario{}, "missing"); err == nil {
		t.Fatal("a bot graph no root or binary holds was resolved")
	}
}

// TestCheckRefusesABrokenBotGraph: -check parses every graph a name could resolve
// to, so an installed one that would fail only when seated fails the check, whatever
// characters its root's path holds.
func TestCheckRefusesABrokenBotGraph(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(paths.SystemRootsEnv, "")
	root := filepath.Join(t.TempDir(), "games[old]")
	bad := filepath.Join(root, paths.BotDirName, "bad.toml")
	if err := os.MkdirAll(filepath.Dir(bad), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("[nope]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := Check(Options{Dir: root}, &out); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("check = %v, want a fault naming %s", err, bad)
	}
	if !strings.Contains(out.String(), "bot ok: embedded default") {
		t.Fatalf("the shipped graph was not reported ok beside the broken one:\n%s", out.String())
	}
}

// TestAScenarioNameResolvesAtAnyDepthAndAPathExactly: a bare name finds the
// shallowest directory of that name below scenario/, the first in path order among
// equals, never one inside another scenario or a hidden group; a path below
// scenario/ names its scenario whatever shadows its name.
func TestAScenarioNameResolvesAtAnyDepthAndAPathExactly(t *testing.T) {
	root := t.TempDir()
	entry := func(rel string) string {
		p := filepath.Join(root, paths.ScenarioDirName, filepath.FromSlash(rel), paths.ScenarioFile)
		writeFixture(t, p)
		return p
	}
	td, puzzle := entry("base/td"), entry("a/puzzle/td")
	entry("zz/td")
	entry("base/cave")
	entry("base/cave/behavior/inner")
	entry(".trash/old")

	for name, want := range map[string]string{"td": td, "a/puzzle/td": puzzle} {
		if got, err := ScenarioPath(Options{Dir: root, Scenario: name}); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	for _, name := range []string{"missing", "inner", "old", ".trash/old", "base/../zz/td"} {
		if got, err := ScenarioPath(Options{Dir: root, Scenario: name}); err == nil {
			t.Errorf("%s resolved to %q", name, got)
		}
	}
}

// TestOptionsRejectUnusableOverrides covers every refusal Validate and the
// explicit-file path make.
func TestOptionsRejectUnusableOverrides(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "file")
	writeFixture(t, file)

	if _, _, err := Keymap(Options{Keymap: base}); err == nil {
		t.Fatal("directory accepted as an explicit config file")
	}
	if _, _, err := Keymap(Options{Keymap: filepath.Join(base, "missing.toml")}); err == nil {
		t.Fatal("missing explicit config file accepted")
	}
	for _, tc := range []struct {
		name string
		o    Options
	}{
		{"missing root", Options{Dir: filepath.Join(base, "missing")}},
		{"root is a file", Options{Dir: file}},
		{"embedded with an override", Options{Embedded: true, Scenario: file}},
	} {
		if err := tc.o.Validate(); err == nil {
			t.Errorf("%s accepted", tc.name)
		}
	}
	if err := (Options{Dir: base}).Validate(); err != nil {
		t.Fatalf("valid config root rejected: %v", err)
	}
}

// TestScenariosListsFighterThenEveryRootsScenario: fighter leads whether or not a
// root holds it, then every scenario of every group, sorted, each by the name -s
// reaches it by: its own, or its path where that name reaches another. A directory
// without an entry file, one a higher root holds at the same path, or -d lists nothing.
func TestScenariosListsFighterThenEveryRootsScenario(t *testing.T) {
	user := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", user)
	t.Setenv(paths.SystemRootsEnv, "")
	dir := t.TempDir()
	for _, rel := range []string{"base/td", "base/blank", paths.FighterScenarioName, "test/td"} {
		writeFixture(t, filepath.Join(dir, paths.ScenarioDirName, filepath.FromSlash(rel), paths.ScenarioFile))
	}
	writeFixture(t, filepath.Join(user, paths.AppDirName, paths.ScenarioDirName, "base", "td", paths.ScenarioFile))
	if err := os.MkdirAll(filepath.Join(dir, paths.ScenarioDirName, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := Scenarios(Options{Dir: dir})
	if want := []string{paths.FighterScenarioName, "blank", "td", "test/td"}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("scenarios = %v, want %v", got, want)
	}
	if got := Scenarios(Options{Dir: dir, Embedded: true}); len(got) != 1 || got[0] != paths.FighterScenarioName {
		t.Fatalf("-d lists %v, want fighter alone", got)
	}
}
