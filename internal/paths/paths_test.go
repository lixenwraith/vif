package paths

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/parameter"
)

func TestConfigRootsPutOverrideAndUserBeforeSystem(t *testing.T) {
	if !isUnixLike() || runtime.GOOS == "android" {
		t.Skip("system roots are Unix-specific")
	}

	base := t.TempDir()
	override := filepath.Join(base, "override")
	user := filepath.Join(base, "user")
	systemA := filepath.Join(base, "system-a")
	systemB := filepath.Join(base, "system-b")
	t.Setenv("XDG_CONFIG_HOME", user)
	t.Setenv(SystemRootsEnv, systemA+string(filepath.ListSeparator)+systemB)

	got := ConfigRoots(override)
	want := []string{override, filepath.Join(user, AppDirName), systemA, systemB}
	if len(got) != len(want) {
		t.Fatalf("roots = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("root[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	// vif.toml's root is checked only where it supplies one: beside -config-dir, a
	// root no longer there is read and passed over; a file refused names itself
	for _, dir := range []string{override, filepath.Join(user, AppDirName)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, SettingsFile), []byte("[paths]\nroot = \"gone\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := LoadSettings(override, nil); err != nil {
		t.Errorf("a vanished [paths] root beside -config-dir: %v", err)
	}
	mine := filepath.Join(user, AppDirName, SettingsFile)
	if _, _, err := LoadSettings("", nil); err == nil || !strings.HasPrefix(err.Error(), "Settings "+mine+": paths.root ") {
		t.Errorf("a vanished [paths] root supplying the root: %v", err)
	}
	if err := os.WriteFile(mine, []byte("[play\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadSettings("", nil); err == nil || !strings.HasPrefix(err.Error(), "Settings "+mine+": failed to parse TOML: ") ||
		strings.Contains(err.Error(), "config file") {
		t.Errorf("a file that does not parse: %v", err)
	}
}

// TestStateDirectoriesAreCategorized: what a run keeps is below the state root's vif,
// a directory or file a kind; with no home, or a relative one, nothing kept for the
// user alone has one, and nothing is removed where the run was started.
func TestStateDirectoriesAreCategorized(t *testing.T) {
	if !isUnixLike() || runtime.GOOS == "android" {
		t.Skip("XDG state layout is Unix-specific")
	}

	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)
	state := filepath.Join(base, AppDirName)
	for _, c := range []struct{ name, got, want string }{
		{"log dir", DefaultLogDir(), filepath.Join(state, LogDirName)},
		{"journal dir", DefaultJournalDir(), filepath.Join(state, JournalDirName)},
		{"places", PlacesDir(), filepath.Join(state, PlacesDirName)},
		{"sign-ins", SignInsFile(), filepath.Join(state, SignInsFileName)},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}

	for _, name := range []string{"XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, "")
	}
	t.Chdir(t.TempDir())
	olds := []string{filepath.Join(AppDirName, placesFileBefore), filepath.Join("rel", ".local", "state", AppDirName, placesFileBefore)}
	for _, old := range olds {
		if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(old, []byte(`[{"key":"private"}]`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, home := range []string{"", "rel"} {
		t.Setenv("HOME", home)
		if PlacesDir() != "" || DoorsDir() != "" || SignInsFile() != "" {
			t.Errorf("with HOME %q a run keeps places in %q, doors in %q, sign-ins in %q; want none",
				home, PlacesDir(), DoorsDir(), SignInsFile())
		}
		new(SettingsStore).Upgrade()
		for _, old := range olds {
			if _, err := os.Stat(old); err != nil {
				t.Errorf("with HOME %q a run removed %s where it was started: %v", home, old, err)
			}
		}
	}
}

// TestSettingsFileSetsOnlyWhatItNames: the first root's vif.toml wins, a key it
// omits keeps the embedded default, and paths resolve against the file.
func TestSettingsFileSetsOnlyWhatItNames(t *testing.T) {
	if !isUnixLike() || runtime.GOOS == "android" {
		t.Skip("system roots are Unix-specific")
	}
	base, home := t.TempDir(), t.TempDir()
	user, system := filepath.Join(base, "user"), filepath.Join(base, "system")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", user)
	t.Setenv(SystemRootsEnv, filepath.Join(system, AppDirName))
	write := func(root, body string) {
		dir := filepath.Join(root, AppDirName)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, SettingsFile), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(system, "[audio]\nbuffer_ms = 100\n")
	write(user, "[paths]\nlog = \"logs\"\nscenario = \"base/td\"\nkeymap = \"~/k.toml\"\n")

	s, h, err := LoadSettings("", nil)
	if err != nil {
		t.Fatal(err)
	}
	userRoot := filepath.Join(user, AppDirName)
	for _, c := range []struct{ name, got, want string }{
		{"file", h.File, filepath.Join(userRoot, SettingsFile)},
		{"log", s.Paths.Log, filepath.Join(userRoot, "logs")},
		{"scenario", s.Paths.Scenario, "base/td"},
		{"keymap", s.Paths.Keymap, filepath.Join(home, "k.toml")},
		{"journal", s.Paths.Journal, ""},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if s.Audio.BufferMs != 50 {
		t.Errorf("buffer_ms = %d, want the embedded 50: the system file is shadowed", s.Audio.BufferMs)
	}
}

// isolate points every variable a platform finds the user root by at a new
// directory and returns the root there, skipping where it lies elsewhere, so a
// test never reads or writes the player's own files
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "HOME", "AppData", "home"} {
		t.Setenv(name, dir)
	}
	root := UserRoot()
	if !within(dir, root) {
		t.Skipf("the user root %q is not in %s", root, dir)
	}
	return root
}

// TestSettingsReadAsThisBuildBringsThemUpToDate: a file naming keys this build does
// not know, or a value it refuses, reads every other key, the refused one at its
// default, naming the changes, so a run goes on with an older or newer vif.toml; a pair
// is judged on its values and reset whole with one note; one past what an upgrade may
// edit reads as it stands, or refusing a value not at all, saying why. None is written.
func TestSettingsReadAsThisBuildBringsThemUpToDate(t *testing.T) {
	root := t.TempDir()
	isolate(t)
	t.Setenv(SystemRootsEnv, t.TempDir())
	shipped := DefaultPlay()
	var strays strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&strays, "old%d = 1\n", i)
	}
	for _, c := range []struct {
		name, doc string
		read      func(Settings) bool
		notes     func([]string) bool
		stale     string // how what the start says of the file opens
	}{
		{"older and newer keys", "[paths]\nlogs = \"x\"\n[audio]\nbuffer_ms = 20\n[play]\nauto_weapon = \"yes\"\nmouse = false\nmax_fps = 5000\n[later]\nkey = 1\n",
			func(s Settings) bool {
				return s.Audio.BufferMs == 20 && !s.Play.Mouse && s.Play.AutoWeapon == shipped.AutoWeapon && s.Play.MaxFPS == shipped.MaxFPS
			},
			func(n []string) bool {
				return len(n) == 4 && n[0] == `dropped unknown keys "later", "paths.logs"` && strings.Contains(n[1], "play.auto_weapon") &&
					n[2] == fmt.Sprintf("reset to the default: play.max_fps: 5000 is not 0 or between %d and %d", parameter.FrameRateMin, parameter.FrameRateMax)
			}, ""},
		{"a pair the menu saved", "[play]\nbinaural_slowest = 30\nbinaural_fastest = 35\n",
			func(s Settings) bool { return s.Play.BinauralSlowest == 30 && s.Play.BinauralFastest == 35 },
			func(n []string) bool {
				return !slices.ContainsFunc(n, func(n string) bool { return strings.HasPrefix(n, "reset") })
			}, ""},
		{"a pair refused together", "[play]\nbinaural_slowest = 20\nbinaural_fastest = 10\n",
			func(s Settings) bool {
				return s.Play.BinauralSlowest == shipped.BinauralSlowest && s.Play.BinauralFastest == shipped.BinauralFastest
			},
			func(n []string) bool {
				return len(n) == 2 && n[0] == "reset to the default: play.binaural_fastest and play.binaural_slowest: slowest 20 and fastest 10 are "+
					"not 1 or more, the slowest first, and at most "+strconv.Itoa(parameter.BinauralBeatMost)
			}, ""},
		{"past what an upgrade may edit", "[play]\nmouse = false\n" + strays.String(),
			func(s Settings) bool { return !s.Play.Mouse && s.Play.HUD == shipped.HUD },
			func(n []string) bool { return len(n) == 0 }, "read as it stands: the document needs more edits than its size allows"},
		{"past it, refusing values", "[play]\nmouse = false\n" + strays.String() + "max_fps = 5000\ncamera_edge = -1\n",
			func(s Settings) bool { return s.Play == shipped },
			func(n []string) bool { return len(n) == 0 },
			fmt.Sprintf("not read: the document needs more edits than its size allows; play.max_fps: 5000 is not 0 or between %d and %d; "+
				"play.camera_edge: -1 is not between 0 and %d", parameter.FrameRateMin, parameter.FrameRateMax, parameter.CameraEdgeMost)},
		{"past it, a value of another type", "[play]\nhud = 3\n" + strays.String(),
			func(s Settings) bool { return s.Play == shipped },
			func(n []string) bool { return len(n) == 0 },
			"not read: the document needs more edits than its size allows; play.hud: takes true or false"},
	} {
		file := filepath.Join(root, SettingsFile)
		if err := os.WriteFile(file, []byte(c.doc), 0o644); err != nil {
			t.Fatal(err)
		}
		s, h, err := LoadSettings(root, nil)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if h.File != file || !c.read(s) {
			t.Fatalf("%s: read %+v from %q", c.name, s, h.File)
		}
		if !c.notes(h.notes) || !strings.HasPrefix(h.stale, c.stale) || (h.stale == "") != (c.stale == "") || !strings.Contains(h.Checked(), h.stale) ||
			strings.Contains(h.stale, "\n") {
			t.Errorf("%s: notes %q, as it stands %q", c.name, h.notes, h.stale)
		}
		if got, _ := os.ReadFile(file); string(got) != c.doc {
			t.Errorf("%s: reading the file wrote it:\n%s", c.name, got)
		}
	}
}

// read is the settings doc holds over the embedded ones as a load judges them, the
// first value refused failing it
func read(doc string) (Settings, error) {
	var s Settings
	c, err := newSettings(&s)
	if err == nil {
		err = c.LoadStore(&Held{Doc: []byte(doc)})
	}
	if err != nil {
		return Settings{}, err
	}
	got, err := c.AsStruct()
	return *got.(*Settings), err
}

// TestSettingsTakeNumbersInRange: [play] max_fps is 0 or within parameter.FrameRateMin
// to Max, camera_edge a percent to parameter.CameraEdgeMost, binaural_slowest and
// binaural_fastest beats from 1 to parameter.BinauralBeatMost, the slowest first, and
// [audio] buffer_ms 0 or a period the mixer takes (parameter.AudioBufferMsMin to Max in
// Step); any other fails, so an upgrade resets it rather than a run failing to start.
func TestSettingsTakeNumbersInRange(t *testing.T) {
	n := strconv.Itoa
	least, most, step := parameter.AudioBufferMsMin, parameter.AudioBufferMsMax, parameter.AudioBufferMsStep
	for _, c := range []struct {
		key  string
		read func(Settings) int
		ok   map[string]bool
	}{
		{"play.max_fps", func(s Settings) int { return s.Play.MaxFPS }, map[string]bool{
			"0": true, n(parameter.FrameRateMin): true, "24": true, n(parameter.FrameRateMax): true,
			n(parameter.FrameRateMin - 1): false, n(parameter.FrameRateMax + 1): false, "-24": false,
		}},
		{"play.camera_edge", func(s Settings) int { return s.Play.CameraEdge }, map[string]bool{
			"0": true, "15": true, n(parameter.CameraEdgeMost): true, "-1": false, n(parameter.CameraEdgeMost + 1): false,
		}},
		// each end of the dynamic beat's range read over the other's as shipped, 7 to 27
		{"play.binaural_slowest", func(s Settings) int { return s.Play.BinauralSlowest }, map[string]bool{
			"1": true, "7": true, "27": true, "0": false, "28": false, "-7": false,
		}},
		{"play.binaural_fastest", func(s Settings) int { return s.Play.BinauralFastest }, map[string]bool{
			"7": true, "27": true, n(parameter.BinauralBeatMost): true, "6": false, n(parameter.BinauralBeatMost + 1): false,
		}},
		{"audio.buffer_ms", func(s Settings) int { return s.Audio.BufferMs }, map[string]bool{
			"0": true, n(least): true, n(least + step): true, n(most): true,
			n(least - 1): false, n(most + step): false, n(least + step/2): false, n(-step): false,
			strconv.FormatInt(1<<58+int64(least), 10): false, // a count that wraps to least as a Duration
		}},
	} {
		table, key, _ := strings.Cut(c.key, ".")
		for v, ok := range c.ok {
			s, err := read(fmt.Sprintf("[%s]\n%s = %s\n", table, key, v))
			if want, _ := strconv.Atoi(v); (err == nil) != ok || ok && c.read(s) != want {
				t.Errorf("%s = %s: read %d, error %v", c.key, v, c.read(s), err)
			}
		}
	}
}

// TestAPathsValueHoldsNoControlCharacter: a [paths] value holding a control character,
// as a Windows path in a basic string reads "\temp" with a tab, fails at its key saying
// how vif.toml writes a \, so an upgrade resets it rather than a run naming what no one
// wrote; \\ and / are read.
func TestAPathsValueHoldsNoControlCharacter(t *testing.T) {
	for doc, ok := range map[string]bool{
		`log = "C:\temp"`:  false,
		`keymap = "a\nb"`:  false,
		`log = "C:\\temp"`: true,
		`log = "C:/temp"`:  true,
	} {
		key, _, _ := strings.Cut(doc, " ")
		_, err := read("[paths]\n" + doc + "\n")
		if (err == nil) != ok || err != nil && !strings.Contains(err.Error(), "paths."+key+": ") ||
			err != nil && !strings.HasSuffix(err.Error(), `in vif.toml write \ as \\ or /`) {
			t.Errorf("%s: %v", doc, err)
		}
	}
}

// TestSettingsTakeABinauralBed: [play] binaural is one of the bed's modes,
// binaural_preset a row of parameter.BinauralPresets by name and binaural_pitch a
// note the bed plays, as shipped off on the first row at E3, a dynamic bed spanning
// 7 to 27 Hz; any other word fails, so an upgrade resets it.
func TestSettingsTakeABinauralBed(t *testing.T) {
	if p := DefaultPlay(); p.Binaural != parameter.BinauralModeNames[parameter.BinauralOff] || p.BinauralPreset != parameter.BinauralPresets[0].Name ||
		p.BinauralPitch != "E3" || p.BinauralSlowest != 7 || p.BinauralFastest != 27 {
		t.Fatalf("the shipped [play] starts a bed %q on %q at %q spanning %d to %d Hz, want off on the first preset at E3 spanning 7 to 27",
			p.Binaural, p.BinauralPreset, p.BinauralPitch, p.BinauralSlowest, p.BinauralFastest)
	}
	low, high := parameter.BinauralPitchLowest, parameter.BinauralPitchHighest
	words := map[string][]string{"binaural": parameter.BinauralModeNames[:], "binaural_preset": parameter.BinauralPresetNames(),
		"binaural_pitch": {parameter.NoteName(low), "c#4", "Bb2", parameter.NoteName(high)}}
	for key, ok := range words {
		for _, v := range append([]string{"", "on", "alpha", "h3", parameter.NoteName(low - 1), parameter.NoteName(high + 1)}, ok...) {
			s, err := read(fmt.Sprintf("[play]\n%s = %q\n", key, v))
			got := map[string]string{"binaural": s.Play.Binaural, "binaural_preset": s.Play.BinauralPreset, "binaural_pitch": s.Play.BinauralPitch}[key]
			if (err == nil) != slices.Contains(ok, v) || err == nil && got != v {
				t.Errorf("play.%s = %q: read %q, error %v", key, v, got, err)
			}
		}
	}
}

// TestSettingsTakeASpectateDomain: [play] spectate_domain is one of
// parameter.SpectateDomains, shared as shipped; any other word fails, so an upgrade
// resets it.
func TestSettingsTakeASpectateDomain(t *testing.T) {
	if got := DefaultPlay().SpectateDomain; got != parameter.SpectateDomainShared {
		t.Fatalf("the shipped [play] shows spectators the %q domain, want shared", got)
	}
	for _, v := range append([]string{"", "on", "all"}, parameter.SpectateDomains[:]...) {
		s, err := read(fmt.Sprintf("[play]\nspectate_domain = %q\n", v))
		if ok := slices.Contains(parameter.SpectateDomains[:], v); (err == nil) != ok || ok && s.Play.SpectateDomain != v {
			t.Errorf("play.spectate_domain = %q: read %q, error %v", v, s.Play.SpectateDomain, err)
		}
	}
}

// upgrade is doc brought up to this build's as a run reads it, and the changes named
func upgrade(t *testing.T, doc []byte) ([]byte, []string) {
	t.Helper()
	c, err := newSettings(new(Settings))
	if err != nil {
		t.Fatal(err)
	}
	out, changes, err := c.Upgrade(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out, notes(changes)
}

// TestARunWritesBackOnlyThePlayersOwnSettings: the vif.toml a run read is written
// back brought up to date when it is the player's own, and is up to date then; a
// system root's is left as it is with no copy made, and the copy its first change
// makes in the user root starts up to date.
func TestARunWritesBackOnlyThePlayersOwnSettings(t *testing.T) {
	doc := "# mine\n[play]\nmouse = false # mine\n# the old name\neffects = false\n"
	want, _ := upgrade(t, []byte(doc))
	user, system := isolate(t), t.TempDir()
	t.Setenv(SystemRootsEnv, system)
	mine := filepath.Join(user, SettingsFile)
	roots := []string{user}
	if sys, _ := systemRoots(); slices.Contains(sys, system) {
		roots = append(roots, system) // where a platform has system roots
	}
	for _, root := range roots {
		os.RemoveAll(user)
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, SettingsFile), []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		_, h, err := LoadSettings("", nil)
		if err != nil || len(h.notes) == 0 {
			t.Fatalf("%s read, %v", root, err)
		}
		said := h.Upgrade()
		got, _ := os.ReadFile(h.File)
		if root == system {
			if _, err := os.Stat(mine); !strings.Contains(said, `dropped unknown key "play.effects"`) || string(got) != doc || err == nil {
				t.Fatalf("a system root's file: %q, wrote %v:\n%s", said, err == nil, got)
			}
			continue
		}
		if !strings.HasPrefix(said, `Settings brought up to date: dropped unknown key "play.effects"`) || string(got) != string(want) {
			t.Fatalf("the player's own: %q:\n%s", said, got)
		}
		if _, h, err := LoadSettings("", nil); err != nil || h.Upgrade() != "" {
			t.Fatalf("an up-to-date file upgraded again: %v", err)
		}
	}
	s, h, err := LoadSettings("", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := s.Play
	now.HUD = !now.HUD
	if err := saved(h, s.Play, now); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(mine); strings.Contains(string(got), "effects") {
		t.Fatalf("the copy the first change made is not up to date:\n%s", got)
	}
	if err := errors.Join(os.WriteFile(mine, []byte(doc), 0o644), os.Chmod(mine, 0o444)); err != nil {
		t.Fatal(err)
	}
	if _, h, err = LoadSettings("", nil); err != nil {
		t.Fatal(err)
	}
	if said := h.Upgrade(); said != "Settings "+mine+" not brought up to date: the file is read-only" {
		t.Fatalf("a read-only file: %q", said)
	}
}

// TestAnUpgradePutsBackEachShippedKeyAsShipped: the embedded document lacking any
// one key or table it sets upgrades to itself byte for byte, so what a build adds
// reaches an older file where and as the embedded one has it, each key named up to
// parameter.UpgradeNamed of them and counted past that.
func TestAnUpgradePutsBackEachShippedKeyAsShipped(t *testing.T) {
	shipped, err := toml.ParseDocument(asset.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range slices.Sorted(maps.Keys(shipped.Tree())) {
		keys := []toml.Key{{table}}
		for _, k := range slices.Sorted(maps.Keys(shipped.Tree()[table].(map[string]any))) {
			keys = append(keys, toml.Key{table, k})
		}
		for _, key := range keys {
			doc, _ := toml.ParseDocument(asset.DefaultSettings)
			if _, err := doc.Delete(key); err != nil {
				t.Fatal(err)
			}
			out, notes := upgrade(t, doc.Bytes())
			if string(out) != string(asset.DefaultSettings) {
				t.Errorf("without %s, %q:\n%s", key, notes, out)
			}
			if len(key) == 2 && !slices.Equal(notes, []string{fmt.Sprintf("added key %q", key.String())}) {
				t.Errorf("without %s: notes %q", key, notes)
			}
		}
	}
	var keys []toml.Key
	leaves(shipped.Tree(), nil, func(k toml.Key, _ any) { keys = append(keys, k) })
	slices.SortFunc(keys, slices.Compare)
	for n, want := range map[int]string{
		parameter.UpgradeNamed:     "added " + strings.TrimPrefix(toml.UnknownKeys(keys[:parameter.UpgradeNamed]).Error(), "unknown "),
		parameter.UpgradeNamed + 1: fmt.Sprintf("added %d keys", parameter.UpgradeNamed+1),
	} {
		doc, _ := toml.ParseDocument(asset.DefaultSettings)
		for _, k := range keys[:n] {
			if _, err := doc.Delete(k); err != nil {
				t.Fatal(err)
			}
		}
		if _, notes := upgrade(t, doc.Bytes()); !slices.Equal(notes, []string{want}) {
			t.Errorf("without %d keys: notes %q, want %q", n, notes, want)
		}
	}
}

// leaves calls f with each value tree holds that is no table, under its key
func leaves(tree map[string]any, at toml.Key, f func(toml.Key, any)) {
	for k, v := range tree {
		key := append(slices.Clip(at), k)
		if sub, ok := v.(map[string]any); ok {
			leaves(sub, key, f)
		} else {
			f(key, v)
		}
	}
}

// FuzzUpgradingSettingsKeepsEachValueItTakes: a document whose every value this
// build takes, Check its rule, reads the same brought up to date: whatever an
// upgrade drops or adds, it resets none of them.
func FuzzUpgradingSettingsKeepsEachValueItTakes(f *testing.F) {
	f.Add(string(asset.DefaultSettings))
	f.Add("# mine\n[play]\nmouse = false # mine\neffects = 1\nmax_fps = \"30\"\n\n[later.sub]\nx = 1\n")
	f.Add("play = { mouse = false, binaural_slowest = 30, binaural_fastest = 35 }\npresentation.cell = 9.5\n")
	f.Add("play.hud = true\n[audio]\nbuffer_ms = 20\n[paths]\nroot = \"r\"\n")
	f.Fuzz(func(t *testing.T, doc string) {
		was, err := read(doc)
		if err != nil {
			return // a value this build refuses, which an upgrade resets
		}
		c, err := newSettings(new(Settings))
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := c.Upgrade([]byte(doc))
		if errors.Is(err, config.ErrFileFormat) {
			return // past what an upgrade may edit, read as it stands
		}
		if now, again := read(string(out)); err != nil || again != nil || now != was {
			t.Fatalf("read %+v, upgraded to %+v: %v, %v\n%s", was, now, err, again, out)
		}
	})
}

// TestSettingsUpgradeNotesNameEachChangeOnce: a table written as a value, or a value
// written as a table, is reset once, its keys not named again as the shipped table
// put back brings them; a value of another type is named by what its key takes.
func TestSettingsUpgradeNotesNameEachChangeOnce(t *testing.T) {
	for _, c := range []struct {
		key        toml.Key
		set        any // the key's value in place, else the key goes and with comes
		with, want string
	}{
		{toml.Key{"session"}, nil, "session = true\n", "reset to the default: session: takes a table"},
		{toml.Key{"play", "sfx"}, nil, "\n[play.sfx]\na = 1\n", "reset to the default: play.sfx: takes true or false"},
		{toml.Key{"play", "max_fps"}, "fast", "", "reset to the default: play.max_fps: takes a whole number"},
	} {
		doc, _ := toml.ParseDocument(asset.DefaultSettings)
		_, err := doc.Delete(c.key)
		if c.set != nil {
			err = doc.Set(c.key, c.set)
		}
		if err != nil {
			t.Fatal(err)
		}
		text := string(doc.Bytes()) + c.with
		if c.key[0] == "session" {
			text = c.with + string(doc.Bytes())
		}
		if _, notes := upgrade(t, []byte(text)); !slices.Equal(notes, []string{c.want}) {
			t.Errorf("notes %q, want %q:\n%s", notes, c.want, text)
		}
	}
}

// saved is what a run's change of [play] from was to now meets as its settings
// write it
func saved(h *SettingsStore, was, now Play) error {
	if err := h.SetPlay(was, now); err != nil {
		return err
	}
	h.Flush()
	return h.Unsaved()
}

// TestSettingsForWritesThePlayersOwnFile: the file read is written in the override
// or the user root; one read further down, or none, makes the user root's, read next,
// starting once as the file read with its relative paths made absolute. Without a user
// root, a shared -config-dir or a link into a shared root, none is written, the start
// saying so once; a special file reads silently as it stands, a pipe as written so far.
func TestSettingsForWritesThePlayersOwnFile(t *testing.T) {
	if !isUnixLike() || runtime.GOOS == "android" {
		t.Skip("system roots are Unix-specific")
	}
	base, home := t.TempDir(), t.TempDir()
	user, system, override := filepath.Join(base, "user"), filepath.Join(base, "system"), filepath.Join(base, "override")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", user)
	t.Setenv("XDG_STATE_HOME", home)
	t.Setenv(SystemRootsEnv, system)
	mine := filepath.Join(user, AppDirName, SettingsFile)
	site := filepath.Join(system, SettingsFile)
	at := func(path string) config.Store { return config.FileStore{Path: path, Mode: 0o644} }
	for _, c := range []struct {
		name, override, read string
		want                 config.Store
		seed                 string
	}{
		{"user root", "", mine, at(mine), ""},
		{"override", override, filepath.Join(override, SettingsFile), at(filepath.Join(override, SettingsFile)), ""},
		{"system root", override, site, at(mine), site},
		{"override naming a system root", system, site, nil, ""},
		{"embedded", override, "", at(mine), ""},
	} {
		if got := SettingsFor(c.override, c.read); got.Store != c.want || got.seed != c.seed {
			t.Errorf("%s: %+v, want %+v from %q", c.name, got, c.want, c.seed)
		}
	}

	if err := os.MkdirAll(system, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "[paths]\ncontent = \"words\" # site\nscenario = \"td\"\nkeymap = \"~/k.toml\"\n\n[audio]\nbuffer_ms = 100\n"
	if err := os.WriteFile(site, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	if err := errors.Join(os.MkdirAll(user, 0o755), os.WriteFile(filepath.Dir(mine), nil, 0o644)); err != nil {
		t.Fatal(err)
	}
	{ // the copy a first change makes cannot be: the save names it once
		s, h, err := LoadSettings("", nil)
		if now := s.Play; err == nil {
			now.HUD = !now.HUD
			err = saved(h, s.Play, now)
		}
		if err == nil || err.Error() != mine+": not a directory" {
			t.Fatalf("a user root that cannot be made: %v", err)
		}
	}
	if err := os.Remove(filepath.Dir(mine)); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Base(system) + "/", ""} { // a shared -config-dir, named as the player would
		s, h, err := LoadSettings(dir, nil)
		if err != nil || h.File != filepath.Join(dir, SettingsFile) && h.File != site {
			t.Fatalf("read %q, %v", h.File, err)
		}
		now := s.Play
		now.HUD = true
		if err := saved(h, s.Play, now); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(mine); dir != "" {
			if said := h.Upgrade(); err == nil || !strings.HasSuffix(said, "Settings changes last this run: a run never writes "+h.File) {
				t.Fatalf("a shared -config-dir: a copy made %v, the start says %q", err == nil, said)
			}
			continue
		}
		// the run's next change finds the copy its first made, whatever the site holds now
		if err := os.WriteFile(site, []byte("[audio]\nbuffer_ms = 150\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		was := now
		now.Mouse = !now.Mouse
		if err := saved(h, was, now); err != nil {
			t.Fatal(err)
		}
	}
	s, h, err := LoadSettings("", nil)
	if err != nil || h.File != mine || !s.Play.HUD || s.Play.Mouse == DefaultPlay().Mouse || s.Audio.BufferMs != 100 ||
		s.Paths.Content != filepath.Join(system, "words") || s.Paths.Scenario != "td" || s.Paths.Keymap != filepath.Join(home, "k.toml") {
		t.Fatalf("the user root's copy: %+v from %q, %v", s, h.File, err)
	}
	if err := os.Remove(mine); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(os.DevNull, mine); err != nil {
		t.Fatal(err)
	}
	s, h, err = LoadSettings("", nil)
	if err != nil {
		t.Fatalf("a link to %s: %v", os.DevNull, err)
	}
	if said := h.Upgrade(); h.Store != nil || s.Play != DefaultPlay() || said != "" {
		t.Fatalf("a link to %s: %+v, the start says %q", os.DevNull, s.Play, said)
	}
	for _, c := range []struct { // a pipe written before the run, refusing a value, or never written
		doc, says string
		mouse     bool
	}{
		{"[play]\neffects = 1\nmouse = false\n", "", false},
		{"[play]\nmouse = false\nhud = 3\n", "Settings " + mine + " not read: play.hud: takes true or false", true},
		{"", "", true},
	} {
		if err := errors.Join(os.Remove(mine), exec.Command("mkfifo", mine).Run()); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			kept, err := openHeld(mine) // holds what the writer leaves
			if err == nil {
				if c.doc != "" {
					err = os.WriteFile(mine, []byte(c.doc), 0o644)
				}
				if err == nil {
					s, h, err = LoadSettings("", nil)
				}
				err = errors.Join(err, kept.Close())
			}
			done <- err
		}()
		select {
		case err = <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("a pipe written %q: the start still waits for a writer", c.doc)
		}
		if said := h.Upgrade(); err != nil || h.Store != nil || s.Play.Mouse != c.mouse || said != c.says {
			t.Fatalf("a pipe written %q: %+v, %v, the start says %q", c.doc, s.Play, err, said)
		}
	}
	// past what config reads of a file, a special one is refused as a file as large is
	if err := errors.Join(os.Remove(mine), os.WriteFile(mine, nil, 0o644), os.Truncate(mine, config.DefaultMaxFileSize+1)); err != nil {
		t.Fatal(err)
	}
	_, _, large := LoadSettings("", nil)
	if err := errors.Join(os.Remove(mine), os.Symlink("/dev/zero", mine)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadSettings("", nil); err == nil || large == nil || err.Error() != large.Error() {
		t.Fatalf("a link to /dev/zero: %v, a file as large: %v", err, large)
	}
	if err := errors.Join(os.Remove(mine), os.MkdirAll(override, 0o755)); err != nil {
		t.Fatal(err)
	}
	for dir, link := range map[string]string{"": mine, override: filepath.Join(override, SettingsFile)} { // into a system root
		if err := os.Symlink(site, link); err != nil {
			t.Fatal(err)
		}
		if _, h, err := LoadSettings(dir, nil); err != nil || h.Store != nil || strings.Count(h.Upgrade(), "a run never writes "+link) != 1 {
			t.Fatalf("a link into a system root: %+v, %v", h, err)
		}
	}

	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "")
	for _, dir := range []string{system, ""} { // a shared -config-dir, and none
		if _, h, err := LoadSettings(dir, nil); err != nil || h.Store != nil || strings.Count(h.Upgrade(), "a run never writes "+site) != 1 {
			t.Fatalf("no user root, -config-dir %q: %+v, %v", dir, h, err)
		}
	}
	if err := os.Remove(site); err != nil {
		t.Fatal(err)
	}
	if _, h, err := LoadSettings("", nil); err != nil || h.Upgrade() != "Settings changes last this run: this run has no user root" {
		t.Fatalf("no user root and no file: %+v, %v", h, err)
	}
}

// TestSharedFollowsLinks: a file in the checkout's wad or a system root is shared
// by its own path and through a link to its root, which the binary may be run by;
// one in the user root is not, whatever names it, even where a system root holds it.
func TestSharedFollowsLinks(t *testing.T) {
	if !isUnixLike() || runtime.GOOS == "android" {
		t.Skip("system roots are Unix-specific")
	}
	user, base := isolate(t), t.TempDir()
	checkout, system := filepath.Join(base, "checkout"), filepath.Join(base, "system")
	for _, dir := range []string{filepath.Join(checkout, "bin"), filepath.Join(checkout, "wad"), system} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := func(to string) string {
		at := filepath.Join(base, "to-"+filepath.Base(to))
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	toCheckout, toSystem, toUser := link(checkout), link(system), link(user)
	was := executable
	t.Cleanup(func() { executable = was })
	executable = func() (string, error) { return filepath.Join(toCheckout, "bin", "vif"), nil }
	t.Setenv(SystemRootsEnv, system+string(filepath.ListSeparator)+filepath.Dir(user))
	for path, want := range map[string]bool{
		filepath.Join(checkout, "wad", SettingsFile):   true,
		filepath.Join(toCheckout, "wad", SettingsFile): true,
		filepath.Join(toSystem, SettingsFile):          true,
		filepath.Join(user, SettingsFile):              false,
		filepath.Join(toUser, SettingsFile):            false,
		filepath.Join(base, SettingsFile):              false,
	} {
		if got := Shared(path); got != want {
			t.Errorf("%s: shared %v, want %v", path, got, want)
		}
	}
}

// TestRootsSayWhatTheyDrop: what finding the roots passes over is said once by the
// start and by -check: a relative VIF_SYSTEM_ROOTS entry or XDG_CONFIG_HOME, a "~" path
// with no home, read as unset, and a root whose settings cannot be looked for. A
// relative XDG_CONFIG_HOME leaves $HOME/.config's user root, as XDG does.
func TestRootsSayWhatTheyDrop(t *testing.T) {
	if !isUnixLike() || runtime.GOOS == "android" {
		t.Skip("system roots are Unix-specific")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, env, value, doc, want string
	}{
		{"a relative system root", SystemRootsEnv, "etc/vif" + string(os.PathListSeparator) + "etc/vif", "", `VIF_SYSTEM_ROOTS entry "etc/vif" (not absolute)`},
		{"a relative XDG_CONFIG_HOME", "XDG_CONFIG_HOME", "cfg", "", `XDG_CONFIG_HOME "cfg" (not absolute)`},
		{"~ with no home", "HOME", "", "[paths]\nlog = \"~/logs\"\n", `paths.log "~/logs" (no home directory)`},
		{"a root that cannot be examined", SystemRootsEnv, file, "", "root " + file + " (not a directory)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
			t.Setenv("XDG_STATE_HOME", home)
			t.Setenv(SystemRootsEnv, "")
			t.Setenv(row.env, row.value)
			override := ""
			if row.doc != "" {
				override = t.TempDir()
				if err := os.WriteFile(filepath.Join(override, SettingsFile), []byte(row.doc), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			s, h, err := LoadSettings(override, nil)
			if err != nil {
				t.Fatal(err)
			}
			if said := h.Upgrade(); strings.Count(said, row.want) != 1 {
				t.Errorf("the start says %q; want %s once", said, row.want)
			}
			if said := h.Checked(); strings.Count(said, row.want) != 1 {
				t.Errorf("-check says %q; want %s once", said, row.want)
			}
			if s.Paths.Log != "" {
				t.Errorf("log = %q, want unset", s.Paths.Log)
			}
			if row.env == "XDG_CONFIG_HOME" && UserRoot() != filepath.Join(home, ".config", AppDirName) {
				t.Errorf("the user root is %q, want $HOME/.config's", UserRoot())
			}
		})
	}
}

// placeHolderEnv names the directory TestPlaceHolderChild holds its place in.
const placeHolderEnv = "VIF_TEST_PLACE_HOLDER"

// TestAPlaceIsHeldByOneProcessUntilItEnds: a place one process holds is held from
// another, which can neither read nor remove it, until that process ends, killed
// as by a crash; then the other holds it and reads what the first wrote last.
func TestAPlaceIsHeldByOneProcessUntilItEnds(t *testing.T) {
	dir := t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=^TestPlaceHolderChild$")
	child.Env = append(os.Environ(), placeHolderEnv+"="+dir)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "held\n" {
		_ = child.Process.Kill()
		t.Fatalf("the holding process said %q, %v", line, err)
	}
	d := PlaceDir{Path: dir}
	if doc, ok, err := d.Hold("place"); ok || err != nil {
		t.Fatalf("another process's place was held here: %q, %v", doc, err)
	}
	if err := d.Remove("place"); err == nil {
		t.Fatal("another process's place was removed")
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	doc, ok, err := d.Hold("place")
	if !ok || err != nil || string(doc) != `{"last":2}` {
		t.Fatalf("once its process ended the place reads %q, %t, %v; want its last write, held", doc, ok, err)
	}
	if err := d.Remove("place"); err != nil {
		t.Fatal(err)
	}
	if names, err := d.Names(); len(names) != 0 || err != nil {
		t.Fatalf("a removed place is still kept: %q, %v", names, err)
	}
}

// TestPlaceHolderChild holds a place for TestAPlaceIsHeldByOneProcessUntilItEnds,
// rewritten shorter, until it is killed. It does nothing unless that test runs it.
func TestPlaceHolderChild(t *testing.T) {
	dir := os.Getenv(placeHolderEnv)
	if dir == "" {
		t.Skip("not a child process")
	}
	d := PlaceDir{Path: dir}
	for _, doc := range []string{`{"first":1,"longer":"than the last"}`, `{"last":2}`} {
		if err := d.Store("place", []byte(doc)); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Println("held")
	_, _ = io.Copy(io.Discard, os.Stdin) // until killed
}

// TestThePlaceStoreRemovesWhatHoldsNoPlace: the one file older builds kept every
// place's key in, beside the directory, is gone once a run makes its start's write,
// and a place a stop left empty or cut short reads as none and is gone once held.
func TestThePlaceStoreRemovesWhatHoldsNoPlace(t *testing.T) {
	if !isUnixLike() || runtime.GOOS == "android" {
		t.Skip("XDG state layout is Unix-specific")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	old := filepath.Join(stateDir(""), placesFileBefore)
	if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte(`[{"key":"private"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	new(SettingsStore).Upgrade()
	if _, err := os.Stat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the older document is still there: %v", err)
	}
	d := PlaceDir{Path: PlacesDir()}
	if err := os.MkdirAll(d.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{"empty": "", "broken": `{"key":"priv`} {
		at := filepath.Join(d.Path, name+placeExt)
		if err := os.WriteFile(at, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, ok, err := d.Hold(name); ok || err != nil {
			t.Errorf("the %s place was held: %q, %v", name, got, err)
		}
		if _, err := os.Stat(at); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the %s place is still there: %v", name, err)
		}
	}
}

// TestPlaceDirsOfOneProcessShareItsHolds: every PlaceDir of a directory holds its
// places as the one process it is in, a hold counted for each, so one that lets its
// hold go leaves the place locked for another still holding it.
func TestPlaceDirsOfOneProcessShareItsHolds(t *testing.T) {
	dir := t.TempDir()
	first, second := PlaceDir{Path: dir}, PlaceDir{Path: dir}
	if err := first.Store("place", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := second.Hold("place"); !ok || err != nil {
		t.Fatalf("a second PlaceDir of the process was refused its place: %v", err)
	}
	second.Release("place")
	placeHolds.Lock()
	h := placeHolds.files[first.path("place")]
	placeHolds.Unlock()
	if h == nil || h.holds != 1 {
		t.Fatalf("after one hold of two went the place holds %+v; want it still held once", h)
	}
	first.Release("place")
}

// TestAPlaceDirListsItsPlacesLongestUnwrittenFirst: the directory names its places
// by when each was last written, oldest first, and no file of another name; a name
// that would leave the directory is no place's.
func TestAPlaceDirListsItsPlacesLongestUnwrittenFirst(t *testing.T) {
	dir := t.TempDir()
	d := PlaceDir{Path: dir}
	for _, name := range []string{"a", "b"} {
		if err := d.Store(name, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		d.Release(name)
	}
	at := time.Now()
	for name, ago := range map[string]time.Duration{"a": time.Minute, "b": time.Hour} {
		if err := os.Chtimes(filepath.Join(dir, name+placeExt), at.Add(-ago), at.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a.json.tmp"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if names, err := d.Names(); err != nil || !slices.Equal(names, []string{"b", "a"}) {
		t.Fatalf("the directory names %q, %v; want b, written longest ago, then a", names, err)
	}
	if err := d.Store("../escape", []byte(`{}`)); err == nil {
		t.Fatal("a name leaving the directory was written")
	}
	if _, ok, _ := d.Hold("../a"); ok {
		t.Fatal("a name leaving the directory was held")
	}
}
