package paths

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
)

// SettingsFile is the settings document at the top of a configuration root.
const SettingsFile = "vif.toml"

// Settings is vif.toml: the defaults of flags a player would otherwise repeat on
// every run, and the [play] table a run writes back. Paths arrive resolved, so
// each reads as its flag's value would.
type Settings struct {
	Paths struct {
		Root      string `toml:"root"`
		Log       string `toml:"log"`
		Journal   string `toml:"journal"`
		Music     string `toml:"music"`
		Scenario  string `toml:"scenario"`
		Content   string `toml:"content"`
		Keymap    string `toml:"keymap"`
		Downloads string `toml:"downloads"`
	} `toml:"paths"`
	Audio struct {
		BufferMs int `toml:"buffer_ms"`
	} `toml:"audio"`
	// Presentation.Window is where a run is drawn, a WindowWords word, and Maximized
	// or Fullscreen the state the window opens in, as the flags of those names say;
	// Cell is the zoom a run writes back, 0 for the screen's own; TmuxFrameCap draws
	// the terminal no faster than tmux or screen keep up with
	Presentation struct {
		Window       string  `toml:"window"`
		Maximized    bool    `toml:"maximized"`
		Fullscreen   bool    `toml:"fullscreen"`
		Cell         float64 `toml:"cell"`
		TmuxFrameCap bool    `toml:"tmux_frame_cap"`
	} `toml:"presentation"`
	Play    Play    `toml:"play"`
	Session Session `toml:"session"`
}

// The [presentation] window words: auto draws where the build does by default, the
// terminal or the desktop window -g opens, and window and terminal say which.
const (
	WindowAuto     = "auto"
	WindowDesktop  = "window"
	WindowTerminal = "terminal"
)

// WindowWords are the window words, the default first.
var WindowWords = [...]string{WindowAuto, WindowDesktop, WindowTerminal}

// Session is the [session] table: what a run keeps of its sessions past the
// process. ResumeAfterRestart keeps the keys its places are held under in the
// user's state directory (PlacesDir), so a restart, a crash or a reboot comes back
// to the place its Wraith kept; off, they last the run. SaveDownloads keeps a
// scenario a host sends in [paths] downloads; off, it lasts the run.
type Session struct {
	ResumeAfterRestart bool `toml:"resume_after_restart"`
	SaveDownloads      bool `toml:"save_downloads"`
}

// Play is the [play] table: how a run starts, and what the configuration menu
// changes in it; a run with a settings file writes it back as it is left.
type Play struct {
	Sfx         bool    `toml:"sfx"`
	Music       bool    `toml:"music"`
	SfxVolume   float64 `toml:"sfx_volume"`
	MusicVolume float64 `toml:"music_volume"`
	AutoWeapon  bool    `toml:"auto_weapon"`
	AutoSpecial bool    `toml:"auto_special"`
	Mouse       bool    `toml:"mouse"`
	FollowMouse bool    `toml:"follow_mouse"`
	HUD         bool    `toml:"hud"`
	Relay       bool    `toml:"relay"`
	Takeover    bool    `toml:"takeover"`
	Lan         bool    `toml:"lan"`
	Wait        bool    `toml:"wait"`
	// MaxFPS caps the frames drawn a second; 0 is the presentation's own rate
	MaxFPS int `toml:"max_fps"`
	// PauseMenu and PauseCommand pause a game that may pause while the menu or
	// another window, or the command line, is open
	PauseMenu    bool `toml:"pause_menu"`
	PauseCommand bool `toml:"pause_command"`
	// OcclusionDim darkens the background under a glyph or an effect; DimPause
	// and DimMenu dim the game while it is paused, or while a window is open over it
	OcclusionDim bool `toml:"occlusion_dim"`
	DimPause     bool `toml:"dim_pause"`
	DimMenu      bool `toml:"dim_menu"`
	// CameraEdge is the percent of the screen's size the view keeps the cursor from
	// each side (engine ConfigResource.EdgeCells)
	CameraEdge int `toml:"camera_edge"`
	// Binaural is the binaural bed under the music, a parameter.BinauralModeNames
	// word, BinauralPreset the parameter.BinauralPresets row a fixed one plays,
	// BinauralVolume its loudness, 1 being parameter.BinauralLevelMost, and
	// BinauralPitch the note it sits on, as parameter.NoteName spells it
	Binaural       string  `toml:"binaural"`
	BinauralPreset string  `toml:"binaural_preset"`
	BinauralVolume float64 `toml:"binaural_volume"`
	BinauralPitch  string  `toml:"binaural_pitch"`
	// BinauralSlowest and Fastest are the beats a dynamic bed spans, in Hz, from the
	// music at rest to its fastest
	BinauralSlowest int `toml:"binaural_slowest"`
	BinauralFastest int `toml:"binaural_fastest"`
	// SpectateDomain is what the spectators of a session this run hosts are shown,
	// a parameter.SpectateDomains word
	SpectateDomain string `toml:"spectate_domain"`
}

// LogDir is where the game writes its logs: [paths] log, else the platform's.
func (s *Settings) LogDir() string { return cmp.Or(s.Paths.Log, DefaultLogDir()) }

// Check refuses each value outside what its key takes, a config.KeyError at each
// key whose reason, a rule, names no path of its own, both keys of a pair refused
// together: the settings' one rule, which a load, a write and a Config built in code
// are held to.
func (s *Settings) Check() error {
	var errs []error
	refuse := func(path string, format string, v ...any) {
		errs = append(errs, &config.KeyError{Path: path, Err: rule{fmt.Errorf(format, v...)}})
	}
	paths := reflect.ValueOf(s.Paths) // a Windows path's \t in a basic string is a tab
	for i := range paths.NumField() {
		if v := paths.Field(i).String(); strings.ContainsFunc(v, unicode.IsControl) {
			refuse("paths."+paths.Type().Field(i).Tag.Get("toml"), "%q holds a control character: in vif.toml write \\ as \\\\ or /", v)
		}
	}
	if w := s.Presentation.Window; !slices.Contains(WindowWords[:], w) {
		refuse("presentation.window", "%q is not %s", w, oneOf(WindowWords[:]))
	}
	if c := s.Presentation.Cell; c != 0 && (c < parameter.CellLeast || c > parameter.CellMost) {
		refuse("presentation.cell", "%g is not 0 or between %g and %g", c, parameter.CellLeast, parameter.CellMost)
	}
	least, most, step := parameter.AudioBufferMsMin, parameter.AudioBufferMsMax, parameter.AudioBufferMsStep
	if b := s.Audio.BufferMs; b != 0 && (b < least || b > most || b%step != 0) {
		refuse("audio.buffer_ms", "%d is not 0 or a multiple of %d from %d to %d", b, step, least, most)
	}
	p := &s.Play
	if p.SfxVolume < 0 || p.SfxVolume > 1 {
		refuse("play.sfx_volume", "%g is not between 0 and 1", p.SfxVolume)
	}
	if p.MusicVolume < 0 || p.MusicVolume > 1 {
		refuse("play.music_volume", "%g is not between 0 and 1", p.MusicVolume)
	}
	if p.MaxFPS != 0 && (p.MaxFPS < parameter.FrameRateMin || p.MaxFPS > parameter.FrameRateMax) {
		refuse("play.max_fps", "%d is not 0 or between %d and %d", p.MaxFPS, parameter.FrameRateMin, parameter.FrameRateMax)
	}
	if p.CameraEdge < 0 || p.CameraEdge > parameter.CameraEdgeMost {
		refuse("play.camera_edge", "%d is not between 0 and %d", p.CameraEdge, parameter.CameraEdgeMost)
	}
	if !slices.Contains(parameter.BinauralModeNames[:], p.Binaural) {
		refuse("play.binaural", "%q is not %s", p.Binaural, oneOf(parameter.BinauralModeNames[:]))
	}
	if names := parameter.BinauralPresetNames(); !slices.Contains(names, p.BinauralPreset) {
		refuse("play.binaural_preset", "%q is not %s", p.BinauralPreset, oneOf(names))
	}
	if p.BinauralVolume < 0 || p.BinauralVolume > 1 {
		refuse("play.binaural_volume", "%g is not between 0 and 1", p.BinauralVolume)
	}
	if n, ok := parameter.ParseNote(p.BinauralPitch); !ok || n < parameter.BinauralPitchLowest || n > parameter.BinauralPitchHighest {
		refuse("play.binaural_pitch", "%q is not a note from %s to %s", p.BinauralPitch,
			parameter.NoteName(parameter.BinauralPitchLowest), parameter.NoteName(parameter.BinauralPitchHighest))
	}
	if p.BinauralSlowest < 1 || p.BinauralSlowest > p.BinauralFastest || p.BinauralFastest > parameter.BinauralBeatMost {
		why := rule{fmt.Errorf("slowest %d and fastest %d are not 1 or more, the slowest first, and at most %d",
			p.BinauralSlowest, p.BinauralFastest, parameter.BinauralBeatMost)}
		errs = append(errs, &config.KeyError{Path: "play.binaural_slowest", Err: why}, &config.KeyError{Path: "play.binaural_fastest", Err: why})
	}
	if !slices.Contains(parameter.SpectateDomains[:], p.SpectateDomain) {
		refuse("play.spectate_domain", "%q is not %s", p.SpectateDomain, oneOf(parameter.SpectateDomains[:]))
	}
	return errors.Join(errs...)
}

// oneOf lists the words a key takes as a refusal names them: a, b or c
func oneOf(words []string) string {
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

// rule is Check's reason for refusing a value, which notes tells from config's
// refusal of a value's type
type rule struct{ error }

// takes words what a key of each kind holds, as notes names a value of another type
var takes = map[reflect.Kind]string{reflect.Struct: "a table", reflect.Bool: "true or false",
	reflect.String: "a word", reflect.Int: "a whole number", reflect.Float64: "a number"}

// reason words why the value at path was refused: Check's rule as it says it, a
// value of another type by what its key takes
func reason(path string, err error) string {
	if what, ok := takes[kindAt(path)]; ok && !errors.As(err, new(rule)) {
		return "takes " + what
	}
	return err.Error()
}

// refused words each value err refuses at its key, as reason does
func refused(err error) []string {
	switch e := err.(type) {
	case *config.KeyError:
		return []string{e.Path + ": " + reason(e.Path, e.Err)}
	case interface{ Unwrap() []error }:
		var each []string
		for _, err := range e.Unwrap() {
			each = append(each, refused(err)...)
		}
		return each
	case interface{ Unwrap() error }:
		return refused(e.Unwrap())
	}
	return nil
}

// kindAt is the kind of the Settings field at path, its key as the file spells it
func kindAt(path string) reflect.Kind {
	t := reflect.TypeFor[Settings]()
	for name := range strings.SplitSeq(path, ".") {
		if t.Kind() != reflect.Struct {
			return reflect.Invalid
		}
		fields := reflect.VisibleFields(t)
		i := slices.IndexFunc(fields, func(f reflect.StructField) bool { return f.Tag.Get("toml") == name })
		if i < 0 {
			return reflect.Invalid
		}
		t = fields[i].Type
	}
	return t.Kind()
}

// newSettings is a Config of vif.toml filling s: the embedded document is its
// template and defaults, Check its rule, and it reads no command line
func newSettings(s *Settings) (*config.Config, error) {
	c, err := config.NewBuilder().WithTarget(s).WithTemplate(asset.DefaultSettings).
		WithTypedValidator((*Settings).Check).WithArgs(nil).Build()
	if err != nil {
		return nil, fmt.Errorf("embedded %s: %w", SettingsFile, err)
	}
	return c, nil
}

// DefaultPlay is the embedded [play], what a Config naming none starts from.
var DefaultPlay = sync.OnceValue(func() Play {
	var s Settings
	if _, err := newSettings(&s); err != nil {
		panic(err.Error())
	}
	return s.Play
})

// SettingsStore is a process's settings: Config holds vif.toml as the start read
// it and each change a run sets on it, and Store is where those are written, nil
// to keep them to the process. File is the vif.toml read, "" for the embedded one
// or a host's own store, and Own says Store holds what was read.
type SettingsStore struct {
	Config *config.Config
	Store  config.Store
	File   string
	Own    bool

	notes  []string // what reading it up to date changed
	passed []string // what finding and reading it passed over (passedOver, resolve)
	stale  string   // what the start says of a file read as it stands, or not read, and why
	seed   string   // the file a Store not there yet starts as
	saver
}

// saver is the goroutine a handle's changes are written by, off the loops that set
// them: at most one runs, while a write is owed
type saver struct {
	mu      sync.Mutex
	running chan struct{} // closed as the goroutine ends, nil while none runs
	owed    bool          // a write it has not begun
	failed  error         // a failure Unsaved has not said
	said    string        // the failure last kept to say, "" since a write landed
	waited  chan struct{} // the run a Flush gave up on: a later Flush waits on it no more
}

// Held is a settings document held in memory, none until the first Store: what a
// page keeps, or a special file read once
type Held struct{ Doc []byte }

func (m *Held) Load() ([]byte, error) {
	if len(m.Doc) == 0 {
		return nil, config.ErrConfigNotFound
	}
	return m.Doc, nil
}

func (m *Held) Store(doc []byte) error {
	m.Doc = doc
	return nil
}

// held is the special file at path read whole, up to as much as config reads of a
// file, opened as config opens one: a pipe with no writer reads empty
func held(path string) (*Held, error) {
	f, err := openHeld(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	doc, err := io.ReadAll(io.LimitReader(f, config.DefaultMaxFileSize+1))
	if err == nil && len(doc) > config.DefaultMaxFileSize {
		err = fmt.Errorf("exceeds maximum size %d", config.DefaultMaxFileSize)
	}
	return &Held{Doc: doc}, err
}

// LoadSettings reads vif.toml up to this build's, leaving it as it is: kept, a host's
// own store, else the first file override's roots hold, else the embedded one, then
// bind's flags over it. It returns the settings, the file's paths resolved against it
// and a flag's as given, and where a change goes (SettingsFor). A special file, or one
// past what an upgrade may edit, reads as it stands, or refusing a value not at all.
func LoadSettings(override string, kept config.Store, bind ...func(*config.Config) error) (Settings, *SettingsStore, error) {
	var s Settings
	c, err := newSettings(&s)
	if err != nil {
		return Settings{}, nil, err
	}
	h, from := &SettingsStore{Store: kept, Own: kept != nil}, kept
	if kept == nil {
		h = SettingsFor(override, FindFile(ConfigRoots(override), "", SettingsFile))
		h.passed = passedOver(override)
		if h.File != "" {
			from = config.FileStore{Path: h.File, Mode: 0o644}
		}
	}
	h.Config = c
	var changes []config.Change
	switch {
	case kept == nil && Special(h.File): // such as a link to /dev/null: read once, as it stands
		if from, err = held(h.File); err == nil {
			err = c.LoadStore(from)
		}
	case from != nil:
		if changes, err = c.LoadUpgraded(from); errors.Is(err, config.ErrFileFormat) {
			h.stale, err = Refusal(from, err), c.LoadStore(from)
		}
	}
	if why := refused(err); len(why) > 0 {
		h.stale, err = "not read: "+strings.TrimPrefix(h.stale+"; "+strings.Join(why, "; "), "; "), nil
	} else if h.stale != "" {
		h.stale = "read as it stands: " + h.stale
	}
	if err != nil && !errors.Is(err, config.ErrConfigNotFound) {
		return Settings{}, nil, fmt.Errorf("Settings %s: %s", cmp.Or(h.File, "this browser kept"), Refusal(from, err))
	}
	h.notes = notes(changes)
	for _, flags := range bind {
		if err := flags(c); err != nil {
			return Settings{}, nil, err
		}
	}
	read, err := c.AsStruct()
	if err != nil {
		return Settings{}, nil, err
	}
	s = *read.(*Settings)
	if h.File != "" {
		h.passed = append(h.passed, s.resolve(filepath.Dir(h.File))...)
		p := reflect.ValueOf(&s.Paths).Elem()
		for i := range p.NumField() { // a flag's path names what it does where vif started
			if v, ok := c.GetSource("paths."+p.Type().Field(i).Tag.Get("toml"), config.SourceCLI); ok {
				p.Field(i).SetString(v.(string))
			}
		}
		// the key supplies the root only where no -config-dir does
		if override == "" && CheckRoot(s.Paths.Root) != nil {
			return Settings{}, nil, fmt.Errorf("Settings %s: paths.root %q is not a directory", h.File, s.Paths.Root)
		}
	}
	return s, h, nil
}

// Refusal is the reason config gives for refusing what s holds, on one line and
// less the file it names first: vif names a file by its path where it names one.
func Refusal(s config.Store, err error) string {
	text := strings.ReplaceAll(err.Error(), "\n", "; ")
	if f, ok := s.(config.FileStore); ok {
		if rest, ok := strings.CutPrefix(text, `config file "`+f.Path+`"`); ok {
			text = strings.TrimPrefix(strings.TrimPrefix(rest, ":"), " ")
		}
	}
	return text
}

// notes words what an upgrade did as the status line names it: the keys dropped,
// each value reset with its reason, a value of another type by what its key takes
// and a pair refused together once, and the keys added, counted past
// parameter.UpgradeNamed
func notes(changes []config.Change) []string {
	var said, dropped, added, why []string
	reset := make(map[string][]string)
	for _, c := range changes {
		switch c.Kind {
		case config.ChangeDropped:
			dropped = append(dropped, c.Path)
		case config.ChangeAdded:
			added = append(added, c.Path)
		case config.ChangeReset:
			text := reason(c.Path, c.Err)
			if reset[text] == nil {
				why = append(why, text)
			}
			reset[text] = append(reset[text], c.Path)
		}
	}
	if len(dropped) > 0 {
		said = append(said, "dropped "+(&config.UnknownKeysError{Keys: dropped}).Error())
	}
	for _, reason := range why {
		said = append(said, "reset to the default: "+strings.Join(reset[reason], " and ")+": "+reason)
	}
	switch {
	case len(added) > parameter.UpgradeNamed:
		said = append(said, fmt.Sprintf("added %d keys", len(added)))
	case len(added) > 0:
		said = append(said, "added "+strings.TrimPrefix((&config.UnknownKeysError{Keys: added}).Error(), "unknown "))
	}
	return said
}

// Upgrade is the one write a run that is no query makes as it starts, once: the
// settings brought up to this build's in the store holding what was read, and the
// places document older builds kept removed. It returns the status line saying what
// the start found, "" for nothing: the changes written, those a file not the player's
// own reads with, a file read as it stands or not at all, or that none is written.
func (h *SettingsStore) Upgrade() string {
	if base := stateBase(); base != "" && ExternalFiles() { // private keys nothing reads
		_ = os.Remove(filepath.Join(base, AppDirName, placesFileBefore))
	}
	var said string
	named := strings.TrimSuffix("Settings "+h.File, " ")
	switch {
	case h.stale != "":
		said = named + " " + h.stale
	case h.Own && len(h.notes) > 0:
		changes, err := h.Config.WriteUpgrade(h.Store)
		switch {
		case err != nil:
			said = named + " not brought up to date: " + Refusal(h.Store, err)
		case len(changes) > 0:
			said = "Settings brought up to date: " + strings.Join(notes(changes), "; ")
		}
	case len(h.notes) > 0:
		said = fmt.Sprintf("Settings %s read up to date: %s", h.File, strings.Join(h.notes, "; "))
	}
	if h.Store == nil && !Special(h.File) {
		never := "a run never writes " + h.File
		if h.File == "" {
			never = "this run has no user root"
		}
		said = strings.TrimPrefix(said+"; ", "; ") + "Settings changes last this run: " + never
	}
	if len(h.passed) > 0 {
		said = strings.TrimSuffix("Passed over: "+strings.Join(h.passed, "; ")+"; "+said, "; ")
	}
	return said
}

// UpgradeFile brings the vif.toml at path up to this build's in place, as an
// install does the one an earlier install left, and names the changes
func UpgradeFile(path string) ([]string, error) {
	c, err := newSettings(new(Settings))
	if err != nil {
		return nil, err
	}
	store := config.FileStore{Path: path, Mode: 0o644}
	changes, err := c.WriteUpgrade(store)
	if err != nil {
		return nil, errors.New(Refusal(store, err))
	}
	return notes(changes), nil
}

// Checked is what -check says of the settings read, after what finding them passed over
func (h *SettingsStore) Checked() string {
	said := fmt.Sprintf("settings %s: a run reads it up to date: %s", h.File, strings.Join(h.notes, "; "))
	switch {
	case h.stale != "":
		said = fmt.Sprintf("settings %s: %s", h.File, h.stale)
	case len(h.notes) == 0:
		said = "settings ok: " + cmp.Or(h.File, "embedded default")
	case h.Own:
		said = fmt.Sprintf("settings %s: %s: %s", h.File, WriteBack(h.File), strings.Join(h.notes, "; "))
	}
	if len(h.passed) > 0 {
		said = "passed over: " + strings.Join(h.passed, "; ") + "\n" + said
	}
	return said
}

// resolve makes each path what it names from a file in dir; a scenario name, bare or
// a path below scenario/, and a keymap name stay names the roots resolve, as -s and
// -k take them. A "~" path with no home to name is passed over, as unset.
func (s *Settings) resolve(dir string) (passed []string) {
	p := reflect.ValueOf(&s.Paths).Elem()
	for i := range p.NumField() {
		key, v := p.Type().Field(i).Tag.Get("toml"), p.Field(i).String()
		if key == "scenario" && (IsScenarioLink(v) || IsScenarioName(v) && !strings.HasPrefix(v, "~")) ||
			key == "keymap" && IsKeymapName(v) {
			continue
		}
		at, ok := settingsPath(dir, v)
		if !ok {
			passed = append(passed, fmt.Sprintf("paths.%s %q (no home directory)", key, v))
		}
		p.Field(i).SetString(at)
	}
	return passed
}

// rebase makes the relative paths of a settings document read in dir absolute,
// so a copy elsewhere names the same files; "~/" stays as written.
func rebase(data []byte, dir string) ([]byte, error) {
	doc, err := toml.ParseDocument(data)
	if err != nil {
		return nil, err
	}
	var s Settings
	if table, ok := doc.Tree()["paths"].(map[string]any); ok {
		if err := toml.Decode(table, &s.Paths); err != nil {
			return nil, err
		}
	}
	was := reflect.ValueOf(s.Paths)
	s.resolve(dir)
	now := reflect.ValueOf(s.Paths)
	for i := range now.NumField() {
		if w := was.Field(i).String(); w != now.Field(i).String() && !strings.HasPrefix(w, "~") {
			if err := doc.Set(toml.Key{"paths", now.Type().Field(i).Tag.Get("toml")}, now.Field(i).String()); err != nil {
				return nil, err
			}
		}
	}
	return doc.Bytes(), nil
}

// SettingsFor is where a run that read the vif.toml named read ("" for the embedded
// one) writes a change: that file when it is the player's own (OwnSettings), else
// the user root's, which its first change starts as the one read. Nowhere without a
// user root, nor for a file in the user root or a -config-dir not the player's own,
// which the next run reads again over any copy.
func SettingsFor(override, read string) *SettingsStore {
	h := &SettingsStore{File: read, Own: OwnSettings(override, read)}
	user, dir := UserRoot(), filepath.Dir(read)
	switch {
	case h.Own:
		h.Store = config.FileStore{Path: read, Mode: 0o644}
	case user == "" || read != "" && (dir == user || override != "" && dir == filepath.Clean(override)):
	default:
		h.Store, h.seed = config.FileStore{Path: filepath.Join(user, SettingsFile), Mode: 0o644}, read
	}
	return h
}

// OwnRoot reports whether root is one of the player's own, whose files a run writes
// back: the user root, or the override root unless that is a shared one.
func OwnRoot(override, root string) bool {
	return root == UserRoot() || override != "" && root == filepath.Clean(override) && !Shared(root)
}

// Shared reports whether path is or lies in the checkout's wad or a system root
// and not in the user root, links followed: a run reads such a file but never
// writes it, whatever named it, and only an install brings it up to date.
func Shared(path string) bool {
	path = resolved(path)
	if within(resolved(UserRoot()), path) {
		return false
	}
	system, _ := systemRoots()
	return slices.ContainsFunc(append(system, checkoutRoot()), func(root string) bool { return within(resolved(root), path) })
}

// resolved is path made absolute with every link in it followed, as far as it
// exists, so two names of one place compare equal; "" stays ""
func resolved(path string) string {
	abs, err := filepath.Abs(path)
	if path == "" || err != nil {
		return path
	}
	for rest := ""; ; {
		if at, err := filepath.EvalSymlinks(abs); err == nil {
			return filepath.Join(at, rest)
		}
		up := filepath.Dir(abs)
		if up == abs {
			return filepath.Join(abs, rest)
		}
		abs, rest = up, filepath.Join(filepath.Base(abs), rest)
	}
}

// within reports whether path is root or lies below it; "" holds nothing
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return root != "" && err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Special reports whether path names, through any link, something that is no regular
// file, such as /dev/null or a pipe: a run reads it as it stands, never writing it back
func Special(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.Mode().IsRegular()
}

// OwnSettings reports whether the vif.toml read ("" for the embedded one) is the
// player's own, at the top of one of their roots and neither a special file nor a
// link into a shared root, which a run writes back
func OwnSettings(override, read string) bool {
	return read != "" && OwnRoot(override, filepath.Dir(read)) && !Special(read) && !Shared(read)
}

// WriteBack is what -check says a run does with the player's own file at path when
// it is not up to date: writes it back, or reads it so where the store refuses it
func WriteBack(path string) string {
	store := config.FileStore{Path: path, Mode: 0o644}
	if err := store.Writable(); err != nil {
		return "a run reads it up to date, as " + Refusal(store, err)
	}
	return "a run writes it back up to date"
}

// SetPlay sets what changed from was to now in [play] as the run's, owed to the
// store until the save goroutine writes it: each such key's value where it stands,
// every other byte kept, so a value a flag set for one run and the player left
// alone is never written. A handle with no store keeps them to the process.
func (h *SettingsStore) SetPlay(was, now Play) error {
	changed := make(map[string]any)
	a, b := reflect.ValueOf(was), reflect.ValueOf(now)
	for i := range b.NumField() {
		if !a.Field(i).Equal(b.Field(i)) {
			changed["play."+b.Type().Field(i).Tag.Get("toml")] = b.Field(i).Interface()
		}
	}
	return h.set(changed)
}

// SetCell sets the zoom a host was left at in [presentation] as SetPlay sets a
// [play] value
func (h *SettingsStore) SetCell(cell float64) error {
	return h.set(map[string]any{"presentation.cell": cell})
}

// set gives values to the run and owes the store a write of them
func (h *SettingsStore) set(values map[string]any) error {
	if h == nil || h.Store == nil || len(values) == 0 {
		return nil
	}
	if err := h.Config.SetAll(config.SourceRuntime, values); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.owe()
	return nil
}

// owe starts the save goroutine where none runs, a write owed it; h.mu is held
func (h *SettingsStore) owe() {
	h.owed = true
	if h.running == nil {
		done := make(chan struct{})
		h.running = done
		core.Go(func() { h.write(done) })
	}
}

// write is the save goroutine: it writes what is owed until nothing is, the latest
// of each value. A held lock is waited out and another failure tried again at once,
// as a file replaced while it was checked passes; one that stays is kept for
// Unsaved to say once, and what it held is written with the next change.
func (h *SettingsStore) write(done chan struct{}) {
	defer close(done)
	again := false
	for {
		h.mu.Lock()
		if !h.owed {
			h.running = nil
			h.mu.Unlock()
			return
		}
		h.owed = false
		h.mu.Unlock()
		err := h.persist()
		h.mu.Lock()
		switch {
		case err == nil:
			h.failed, h.said, again = nil, "", false
		case errors.Is(err, config.ErrStoreBusy):
			h.owed = true
		case !again: // config marks no replaced file apart from a lasting failure
			h.owed, again = true, true
		default:
			if why := h.unsaved(err); why.Error() != h.said {
				h.failed, h.said = why, why.Error()
			}
			again = false
		}
		h.mu.Unlock()
	}
}

// persist writes what the run set and the store does not hold; a store not there
// yet starts as the file read, if another, by one update of the file itself
func (h *SettingsStore) persist() error {
	if h.seed != "" {
		if err := config.Update(h.Store, h.seeded); err != nil {
			return err
		}
		h.seed = "" // the store holds a document now, which no later change reseeds
	}
	return h.Config.Persist(h.Store)
}

// unsaved words a failure to write the store as the status line says it: the file
// written, which may not be the one read, then why
func (h *SettingsStore) unsaved(err error) error {
	why := Refusal(h.Store, err)
	if each := refused(err); len(each) > 0 {
		why = strings.Join(each, "; ")
	}
	if f, ok := h.Store.(config.FileStore); ok {
		if pe := new(fs.PathError); errors.As(err, &pe) && pe.Path == f.Path {
			why = pe.Err.Error()
		}
		why = f.Path + ": " + why
	}
	return errors.New(why)
}

// Flush waits for what the run set to be written, a write that failed tried once
// more, no longer than the store waits for a held lock: a writer holding it keeps a
// program from ending no longer than that
func (h *SettingsStore) Flush() {
	if h == nil || h.Store == nil {
		return
	}
	wait := time.Second // a FileStore's when its LockWait is zero
	if f, ok := h.Store.(config.FileStore); ok && f.LockWait > 0 {
		wait = f.LockWait
	}
	h.mu.Lock()
	if h.said != "" { // what a failure left owed
		h.owe()
	}
	done, waited := h.running, h.waited
	h.mu.Unlock()
	if done == nil || done == waited {
		return
	}
	select {
	case <-done:
	case <-time.After(wait):
		h.mu.Lock()
		h.waited = done
		h.mu.Unlock()
	}
}

// Unsaved is the failure to write what a run set that no later write mended, once:
// what it held stays owed
func (h *SettingsStore) Unsaved() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	err := h.failed
	h.failed = nil
	return err
}

// seeded is the document the store starts as where it holds none: the one read,
// its relative paths made absolute so they name what they named there, a system
// root or the checkout's wad being absolute
func (h *SettingsStore) seeded(old []byte) ([]byte, error) {
	doc := h.Config.Document()
	if old != nil || doc == nil {
		return old, nil
	}
	return rebase(doc, filepath.Dir(h.seed))
}

// settingsPath resolves one path value: "~/" is the home directory and a relative
// path is relative to the directory holding the file, never the working directory;
// false where "~/" names no absolute home.
func settingsPath(dir, v string) (string, bool) {
	switch {
	case v == "" || filepath.IsAbs(v):
		return v, true
	case v == "~" || strings.HasPrefix(v, "~/"):
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return "", false
		}
		return filepath.Join(home, v[1:]), true
	}
	return filepath.Join(dir, v), true
}
