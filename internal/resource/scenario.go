package resource

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/lixenwraith/vif/internal/parameter"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/pkg/fetch"
	link "github.com/lixenwraith/vif/pkg/network"
	"github.com/lixenwraith/vif/pkg/position"
)

// EmbeddedLabel is the name recorded for a built-in asset, scenario or corpus.
const EmbeddedLabel = "embedded"

// scenarioMagic identifies the canonical form. scenarioFormat versions the layout
// after it; a reader that does not know a version refuses rather than guesses.
const (
	scenarioMagic  = "VIFSCEN\x00"
	scenarioFormat = uint16(1)
)

// A scenario carries its files and content digest independently of its display name.
type Scenario struct {
	Name        string
	Description string
	// MinPlayers and MaxPlayers are min_players and max_players, how many players,
	// bots counted, the scenario runs with: one to a full roster when undeclared
	MinPlayers, MaxPlayers int
	// MapMinWidth and MapMinHeight are the [map] floor under the map's size, zero
	// when the scenario sets none
	MapMinWidth, MapMinHeight int
	// MapFixedWidth and MapFixedHeight are [map] fixed, the size the scenario says
	// its map holds throughout, for front-ends; its map setups are what hold it
	MapFixedWidth, MapFixedHeight int
	// CursorsOffMap is [map] cursors = false: a player holds a roster slot with no
	// cursor on the map, and plays through the keys and buttons the scenario takes.
	// CursorsFixed is cursors = "fixed": each stands where the scenario spawned it,
	// unmoved by its player and undrawn.
	CursorsOffMap, CursorsFixed bool
	// MapStepWidth and MapStepHeight are [map] step, the block a cursor walks a
	// press, zero when the scenario sets none
	MapStepWidth, MapStepHeight int
	// NavRefreshTicks and NavRebuildTicks are [navigation] field_refresh_ticks and
	// route_rebuild_ticks, zero when the scenario sets none
	NavRefreshTicks, NavRebuildTicks int
	// ContentBlocks is [content] blocks = true: the spawner lays a corpus block's
	// lines together, on consecutive rows from one column, where a slot holds them
	ContentBlocks bool
	// Keys is [keymap], the play keys the scenario binds for its run over the
	// player's keymap, as the tutorial binds a to vim's append; nil when it binds none
	Keys *input.KeyTable

	entry   string
	files   []scenarioFile
	content []string // the corpus files [content] names, each one of files
	bots    []string // the bot documents bots names, each one of files, in its order
	digest  string
	// resolve is the entry merged with its includes, read once for every copy of
	// the scenario; nil on the zero value
	resolve func() (map[string]any, error)
}

type scenarioFile struct {
	name string
	data []byte
}

// Shown is the name a player reads for the scenario: the built-in one is fighter,
// whatever label its record carries.
func (s Scenario) Shown() string {
	if s.Name == EmbeddedLabel {
		return paths.FighterScenarioName
	}
	return s.Name
}

// LoadScenario resolves this run's scenario and reads it whole.
func LoadScenario(o Options) (Scenario, error) {
	if o.Provided != nil {
		return *o.Provided, nil
	}
	entry, err := ScenarioPath(o)
	if err != nil {
		return Scenario{}, err
	}
	switch {
	case entry == "":
		return embedded()
	case paths.IsScenarioLink(entry):
		return readLinked(entry, o.Progress)
	}
	dir := filepath.Dir(entry)
	return ReadScenario(filepath.Base(dir), os.DirFS(dir), filepath.Base(entry))
}

// embedded is the built-in scenario, read once a process: its bytes are the build's
var embedded = sync.OnceValues(func() (Scenario, error) {
	return ReadScenario(EmbeddedLabel, asset.FighterScenario, asset.FighterScenarioEntry)
})

// linked holds each scenario read from a link, once a process, so the run a restart
// or a door this one opens builds plays the same bytes without the network.
var linked sync.Map

// readLinked reads the scenario a link names: its directory, or its entry where the
// link ends in .toml. It goes by the directory's name, as one on disk does.
func readLinked(link string, progress Progress) (Scenario, error) {
	if sc, ok := linked.Load(link); ok {
		return sc.(Scenario), nil
	}
	at, err := url.Parse(link)
	if err != nil {
		return Scenario{}, fmt.Errorf("scenario link: %w", err)
	}
	dir, entry := path.Clean("/"+at.Path), paths.ScenarioFile
	if path.Ext(dir) == ".toml" {
		dir, entry = path.Dir(dir), path.Base(dir)
	}
	name := path.Base(dir)
	if name == "/" {
		name = "scenario"
	}
	at.Path, at.RawPath, at.Fragment = strings.TrimSuffix(dir, "/")+"/", "", ""
	sc, err := ReadScenario(name, &webScenario{dir: *at, name: name, files: map[string][]byte{}, progress: progress}, entry)
	if err != nil {
		return Scenario{}, err
	}
	linked.Store(link, sc)
	return sc, nil
}

// webScenario is a scenario's directory on the web, which the loader reads file by
// file as it reads one on disk: each file is fetched once and held to the bounds a
// scenario is, and one the server has not got is fs.ErrNotExist. progress, where
// set, is told of each file fetched.
type webScenario struct {
	dir      url.URL
	name     string
	files    map[string][]byte
	total    int
	progress Progress
}

func (w *webScenario) ReadFile(name string) ([]byte, error) {
	if data, ok := w.files[name]; ok {
		return bytes.Clone(data), nil
	}
	if !validScenarioName(name) {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	if len(w.files) == parameter.ScenarioMaxFiles {
		return nil, fmt.Errorf("more than %d files", parameter.ScenarioMaxFiles)
	}
	at := w.dir
	at.Path += name
	answer, err := fetch.Do(fetch.Request{URL: at.String()}, parameter.ScenarioMaxFileBytes+1, parameter.NetworkScenarioFileTimeout)
	if err != nil {
		return nil, link.PlainFailure(err)
	}
	switch answer.Code {
	case fetch.StatusOK:
	case fetch.StatusNotFound, fetch.StatusGone:
		return nil, &fs.PathError{Op: "fetch", Path: at.Redacted(), Err: fs.ErrNotExist}
	default:
		return nil, fmt.Errorf("fetch %s: %s", at.Redacted(), answer.Status)
	}
	data := answer.Body
	switch w.total += len(data); {
	case len(data) > parameter.ScenarioMaxFileBytes:
		return nil, fmt.Errorf("file %q is over the %d-byte ceiling", name, parameter.ScenarioMaxFileBytes)
	case w.total > parameter.ScenarioMaxBytes:
		return nil, fmt.Errorf("%d bytes exceeds the %d-byte ceiling", w.total, parameter.ScenarioMaxBytes)
	}
	w.files[name] = data
	if w.progress != nil {
		w.progress.Fetched(w.name, len(w.files), w.total)
	}
	return bytes.Clone(data), nil
}

func (w *webScenario) Open(name string) (fs.File, error) {
	data, err := w.ReadFile(name)
	if err != nil {
		return nil, err
	}
	return &scenarioOpenFile{name: name, Reader: bytes.NewReader(data)}, nil
}

// FindDownload returns the scenario saved in dir with this digest, the bytes a
// session's host would send again; false when dir holds none, or holds it edited,
// which is then the player's own and answers no join.
func FindDownload(dir, digest string) (Scenario, bool) {
	if dir == "" || len(digest) != 2*sha256.Size {
		return Scenario{}, false
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "-"+digest[:shortDigest]) {
			sc, err := readDownload(filepath.Join(dir, e.Name()))
			if err == nil && sc.Digest() == digest {
				return sc, true
			}
		}
	}
	return Scenario{}, false
}

// SaveDownload writes sc into dir as a scenario, named for it and its digest so no
// name a host sends leaves dir or takes another scenario's, and returns where. The
// files land whole or not at all, and whatever holds that name already stays.
func SaveDownload(dir string, sc Scenario) (string, error) {
	at := filepath.Join(dir, downloadName(sc.Shown(), sc.Short()))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return at, err
	}
	if _, err := os.Lstat(at); err == nil {
		if held, err := readDownload(at); err == nil && held.Digest() == sc.Digest() {
			return at, nil
		}
		return at, errors.New(at + " holds another scenario")
	}
	// Hidden while it fills, so neither a join nor a scenario list reads it half written.
	tmp, err := os.MkdirTemp(dir, "."+filepath.Base(at)+".")
	if err != nil {
		return at, err
	}
	root, err := os.OpenRoot(tmp)
	if err == nil {
		for _, f := range sc.files {
			name := filepath.FromSlash(f.name)
			if err = root.MkdirAll(filepath.Dir(name), 0o755); err == nil {
				err = root.WriteFile(name, f.data, 0o644)
			}
			if err != nil {
				break
			}
		}
		root.Close()
	}
	if err == nil {
		err = os.Rename(tmp, at)
	}
	if err != nil {
		os.RemoveAll(tmp)
		if held, rerr := readDownload(at); rerr == nil && held.Digest() == sc.Digest() {
			return at, nil // another run saved the same bytes first
		}
	}
	return at, err
}

// downloadName is name kept to letters, digits, '-' and '_' and at most 48 of them
// ("scenario" when none are left), then a dash and the digest prefix, which a name
// already ending in it is not given twice
func downloadName(name, short string) string {
	safe := strings.Map(func(r rune) rune {
		if 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSuffix(name, "-"+short))
	if safe = strings.TrimLeft(safe[:min(len(safe), 48)], "-_"); safe == "" {
		safe = "scenario"
	}
	return safe + "-" + short
}

func readDownload(dir string) (Scenario, error) {
	return ReadScenario(filepath.Base(dir), os.DirFS(dir), paths.ScenarioFile)
}

// ReadScenario reads a scenario from any filesystem. The file set is the loader's
// own, so a copy holds what the loader would read and nothing that sits beside it.
func ReadScenario(name string, fsys fs.FS, entry string) (Scenario, error) {
	names, doc, err := fsm.ScenarioFiles(fsys, entry)
	if err != nil {
		return Scenario{}, err
	}
	s := Scenario{Name: name, entry: path.Clean(entry), files: make([]scenarioFile, 0, len(names)),
		resolve: func() (map[string]any, error) { return doc, nil }}
	for _, n := range names {
		data, err := fs.ReadFile(fsys, n)
		if err != nil {
			return Scenario{}, fmt.Errorf("scenario %s: %w", name, err)
		}
		s.files = append(s.files, scenarioFile{name: n, data: data})
	}
	if err := s.validate(); err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: %w", name, err)
	}
	s.digest = digestOf(s.Marshal())
	return s, nil
}

// Entry is the file the FSM loader starts from, relative to FS.
func (s Scenario) Entry() string { return s.entry }

// Digest is the hex SHA-256 of the canonical form. Empty on the zero value.
func (s Scenario) Digest() string { return s.digest }

// shortDigest is how much of a digest a status line, a log record or a download's
// directory name carries.
const shortDigest = 12

// Short is the digest prefix a status line or a log record carries.
func (s Scenario) Short() string {
	if len(s.digest) < shortDigest {
		return s.digest
	}
	return s.digest[:shortDigest]
}

// resolved is the entry merged with its region includes, behavior programs and
// maps, as the loader reads it. Every reader shares it, so each takes a copy of
// what it keeps (copyTree).
func (s Scenario) resolved() (map[string]any, error) {
	if s.resolve == nil {
		return fsm.ResolveScenario(s.FS(), s.entry)
	}
	return s.resolve()
}

// Document is the scenario as the machine loads it (fsm.LoadScenarioFromMap)
func (s Scenario) Document() (map[string]any, error) {
	doc, err := s.resolved()
	if err != nil {
		return nil, err
	}
	return copyTree(doc).(map[string]any), nil
}

// Behaviors returns the entry's behavior programs by name, each file a program
// names read in place of its table
func (s Scenario) Behaviors() (map[string]map[string]any, error) {
	doc, err := s.resolved()
	if err != nil {
		return nil, err
	}
	programs, _ := doc["behaviors"].(map[string]any) // the resolve holds it to a table of tables
	out := make(map[string]map[string]any, len(programs))
	for name, program := range programs {
		out[name] = copyTree(program).(map[string]any)
	}
	return out, nil
}

// Loot returns the entry's [loot] kinds, [drops] tables, withheld_loot and [maps],
// which its programs' compile reads beside them
func (s Scenario) Loot() (map[string]any, error) {
	doc, err := s.resolved()
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, key := range []string{"loot", "drops", "withheld_loot", "maps"} {
		if v, ok := doc[key]; ok {
			out[key] = copyTree(v)
		}
	}
	return out, nil
}

// copyTree copies a parsed document's tables and arrays, down to its values
func copyTree(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, value := range v {
			out[key] = copyTree(value)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, value := range v {
			out[i] = copyTree(value)
		}
		return out
	}
	return v
}

// Loaded reports whether this is a scenario rather than the zero value.
func (s Scenario) Loaded() bool { return s.digest != "" }

// Files is how many files the scenario is made of.
func (s Scenario) Files() int { return len(s.files) }

// FS serves the scenario's files to the loader without touching a host path.
func (s Scenario) FS() fs.FS { return scenarioFS{files: s.files} }

// Content is the corpus [content] files names, served as a content root by file
// name, and false when it names none: a run types it in place of its roots'
func (s Scenario) Content() (fs.FS, bool) {
	if len(s.content) == 0 {
		return nil, false
	}
	files := make([]scenarioFile, 0, len(s.content))
	for _, name := range s.content {
		i := slices.IndexFunc(s.files, func(f scenarioFile) bool { return f.name == name })
		files = append(files, scenarioFile{name: path.Base(name), data: s.files[i].data})
	}
	return scenarioFS{files: files}, true
}

// Bots names the bots the scenario carries for its map, in the order its entry
// lists them: the first is the scenario's own, which a seat that names none plays
func (s Scenario) Bots() []string {
	names := make([]string, len(s.bots))
	for i, file := range s.bots {
		names[i] = botName(file)
	}
	return names
}

// Bot is the document of the scenario's bot name, false when it carries none so named
func (s Scenario) Bot(name string) ([]byte, bool) {
	for _, file := range s.bots {
		if botName(file) == name {
			i := slices.IndexFunc(s.files, func(f scenarioFile) bool { return f.name == file })
			return s.files[i].data, true
		}
	}
	return nil, false
}

// botName is the name a bot document's file gives it, as a root's bot/<name>.toml does
func botName(file string) string { return strings.TrimSuffix(path.Base(file), ".toml") }

// Marshal writes the canonical form: the one the digest is taken over and the one
// a transfer carries. One format rather than two, so a copy that verifies is by
// construction the copy that was hashed. Compression belongs to the transport.
func (s Scenario) Marshal() []byte {
	size := len(scenarioMagic) + 2 + 2 + len(s.entry) + 2
	for _, f := range s.files {
		size += 2 + len(f.name) + 4 + len(f.data)
	}
	out := make([]byte, 0, size)
	out = append(out, scenarioMagic...)
	out = binary.BigEndian.AppendUint16(out, scenarioFormat)
	out = binary.BigEndian.AppendUint16(out, uint16(len(s.entry)))
	out = append(out, s.entry...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(s.files)))
	for _, f := range s.files {
		out = binary.BigEndian.AppendUint16(out, uint16(len(f.name)))
		out = append(out, f.name...)
		out = binary.BigEndian.AppendUint32(out, uint32(len(f.data)))
		out = append(out, f.data...)
	}
	return out
}

// Transfers deflate the length-prefixed canonical form; the digest stays over its bytes.
func (s Scenario) MarshalCompressed() ([]byte, error) {
	var out bytes.Buffer
	w, err := flate.NewWriter(&out, flate.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(s.Marshal()); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// UnmarshalScenarioCompressed inflates a transferred body and reads it as the scenario
// digest names. The inflate is bounded at the same ceiling the uncompressed form is
// held to, so a few kilobytes on the wire allocate no more here than a scenario may be,
// and a stream that inflates past it or to another scenario is refused unparsed.
func UnmarshalScenarioCompressed(name, digest string, body []byte) (Scenario, error) {
	r := flate.NewReader(bytes.NewReader(body))
	defer r.Close()
	plain, err := io.ReadAll(io.LimitReader(r, parameter.ScenarioMaxBytes+1))
	if err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: %w", name, err)
	}
	if len(plain) > parameter.ScenarioMaxBytes {
		return Scenario{}, fmt.Errorf("scenario %s: inflates past the %d-byte ceiling",
			name, parameter.ScenarioMaxBytes)
	}
	if got := digestOf(plain); got != digest {
		return Scenario{}, fmt.Errorf("scenario %s: arrived as %s", name, got[:shortDigest])
	}
	return UnmarshalScenario(name, plain)
}

// UnmarshalScenario reads a canonical form back, under the same bounds a read from
// disk is held to. The name travels beside the body rather than inside it, because
// it is what a root calls this scenario and not part of what the digest answers.
func UnmarshalScenario(name string, body []byte) (Scenario, error) {
	if len(body) > parameter.ScenarioMaxBytes {
		return Scenario{}, fmt.Errorf("scenario %s: %d bytes exceeds the %d-byte ceiling",
			name, len(body), parameter.ScenarioMaxBytes)
	}
	r := reader{buf: body}
	if got := r.take(len(scenarioMagic)); string(got) != scenarioMagic {
		return Scenario{}, fmt.Errorf("scenario %s: not a scenario", name)
	}
	if v := r.u16(); v != scenarioFormat {
		return Scenario{}, fmt.Errorf("scenario %s: format %d, this build reads %d", name, v, scenarioFormat)
	}
	s := Scenario{Name: name}
	s.entry = string(r.take(int(r.u16())))
	count := int(r.u16())
	if count > parameter.ScenarioMaxFiles {
		return Scenario{}, fmt.Errorf("scenario %s: %d files exceeds the %d-file ceiling",
			name, count, parameter.ScenarioMaxFiles)
	}
	s.files = make([]scenarioFile, 0, count)
	for range count {
		f := scenarioFile{}
		f.name = string(r.take(int(r.u16())))
		f.data = r.take(int(r.u32()))
		s.files = append(s.files, f)
	}
	if r.err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: %w", name, r.err)
	}
	if r.left() != 0 {
		return Scenario{}, fmt.Errorf("scenario %s: %d trailing bytes", name, r.left())
	}
	if err := s.validate(); err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: %w", name, err)
	}
	s.digest = digestOf(s.Marshal())
	fsys, entry := s.FS(), s.entry
	s.resolve = sync.OnceValues(func() (map[string]any, error) { return fsm.ResolveScenario(fsys, entry) })
	return s, nil
}

// entryKeys are the top-level keys a scenario entry may hold
var entryKeys = []string{"behaviors", "bots", "content", "description", "drops", "keymap", "loot", "macro_files",
	"macros", "map", "maps", "max_players", "min_players", "navigation", "regions", "states", "systems", "withheld_loot"}

// validate holds every form of a scenario to one rule set: bounded, sorted,
// .toml-only, naming nothing outside itself, its entry holding only entryKeys.
func (s *Scenario) validate() error {
	switch {
	case len(s.files) == 0:
		return errors.New("no files")
	case len(s.files) > parameter.ScenarioMaxFiles:
		return fmt.Errorf("%d files exceeds the %d-file ceiling", len(s.files), parameter.ScenarioMaxFiles)
	}
	total := 0
	for i, f := range s.files {
		if !validScenarioName(f.name) {
			return fmt.Errorf("file %q is not a scenario file name", f.name)
		}
		if i > 0 && s.files[i-1].name >= f.name {
			return fmt.Errorf("file %q is out of order or duplicated", f.name)
		}
		if len(f.data) > parameter.ScenarioMaxFileBytes {
			return fmt.Errorf("file %q is %d bytes, over the %d-byte ceiling",
				f.name, len(f.data), parameter.ScenarioMaxFileBytes)
		}
		total += len(f.data)
	}
	if total > parameter.ScenarioMaxBytes {
		return fmt.Errorf("%d bytes exceeds the %d-byte ceiling", total, parameter.ScenarioMaxBytes)
	}
	if !slices.ContainsFunc(s.files, func(f scenarioFile) bool { return f.name == s.entry }) {
		return fmt.Errorf("entry %q is not one of the files", s.entry)
	}
	data, _ := fs.ReadFile(s.FS(), s.entry)
	doc, err := toml.NewParser(data).Parse()
	if err != nil {
		return fmt.Errorf("entry %q: %w", s.entry, err)
	}
	var unknown toml.UnknownKeys
	for _, key := range slices.Sorted(maps.Keys(doc)) {
		if !slices.Contains(entryKeys, key) {
			unknown = append(unknown, toml.Key{key})
		}
	}
	if unknown != nil {
		return fmt.Errorf("entry %q: %w", s.entry, unknown)
	}
	if description, exists := doc["description"]; exists {
		var ok bool
		s.Description, ok = description.(string)
		if !ok {
			return errors.New("description must be a string")
		}
	}
	if err := s.readPlayers(doc); err != nil {
		return err
	}
	if table, exists := doc["content"]; exists {
		if err := s.readContent(table); err != nil {
			return err
		}
	}
	if list, exists := doc["bots"]; exists {
		if err := s.readBots(list); err != nil {
			return err
		}
	}
	if table, exists := doc["map"]; exists {
		if err := s.readMap(table); err != nil {
			return err
		}
	}
	if table, exists := doc["keymap"]; exists {
		raw, ok := table.(map[string]any)
		if !ok {
			return errors.New("keymap must be a table")
		}
		if s.Keys, err = input.ScenarioKeyTable(raw); err != nil {
			return fmt.Errorf("keymap: %w", err)
		}
	}
	if table, exists := doc["navigation"]; exists {
		return s.readNavigation(table)
	}
	return nil
}

// readContent reads [content]: files, the corpus files the entry names relative to
// itself, each one of the scenario's files and unique by the name a content root
// serves it as, and blocks, whether the spawner lays a corpus block's lines together
func (s *Scenario) readContent(v any) error {
	table, ok := v.(map[string]any)
	if !ok {
		return errors.New("content must be a table")
	}
	if raw, has := table["blocks"]; has {
		if s.ContentBlocks, ok = raw.(bool); !ok {
			return errors.New("content blocks must be true or false")
		}
	}
	list, ok := table["files"].([]any)
	if _, has := table["files"]; has && !ok {
		return errors.New("content files must be an array of file names")
	}
	s.content = nil
	for _, item := range list {
		name, ok := item.(string)
		if !ok {
			return errors.New("content files must be an array of file names")
		}
		full := path.Join(path.Dir(s.entry), name)
		if !slices.ContainsFunc(s.files, func(f scenarioFile) bool { return f.name == full }) {
			return fmt.Errorf("content %q is not one of the files", name)
		}
		if slices.ContainsFunc(s.content, func(c string) bool { return path.Base(c) == path.Base(full) }) {
			return fmt.Errorf("content %q repeats a file name", name)
		}
		s.content = append(s.content, full)
	}
	return nil
}

// readBots reads bots: the bot documents the entry names relative to itself, each
// one of the scenario's files and unique by the name its file gives it. A document
// is parsed where a seat takes it and by -check, so a scenario plays without one.
func (s *Scenario) readBots(v any) error {
	list, ok := v.([]any)
	if !ok {
		return errors.New("bots must be an array of file names")
	}
	s.bots = nil
	for _, item := range list {
		file, ok := item.(string)
		if !ok {
			return errors.New("bots must be an array of file names")
		}
		full := path.Join(path.Dir(s.entry), file)
		switch name := botName(full); {
		case !slices.ContainsFunc(s.files, func(f scenarioFile) bool { return f.name == full }):
			return fmt.Errorf("bot %q is not one of the files", file)
		case !paths.IsKeymapName(name):
			return fmt.Errorf("bot %q: its file's name is the bot's, one word with no dot", file)
		case slices.ContainsFunc(s.bots, func(b string) bool { return botName(b) == name }):
			return fmt.Errorf("bot %q repeats a bot's name", file)
		}
		s.bots = append(s.bots, full)
	}
	return nil
}

// readNavigation reads [navigation] field_refresh_ticks and route_rebuild_ticks,
// each a tick count from one to parameter.NavTicksMax
func (s *Scenario) readNavigation(v any) error {
	table, ok := v.(map[string]any)
	if !ok {
		return errors.New("navigation must be a table")
	}
	for key, value := range table {
		var to *int
		switch key {
		case "field_refresh_ticks":
			to = &s.NavRefreshTicks
		case "route_rebuild_ticks":
			to = &s.NavRebuildTicks
		default:
			return fmt.Errorf("navigation.%s is not a navigation setting", key)
		}
		n, ok := value.(int64)
		if !ok || n < 1 || n > parameter.NavTicksMax {
			return fmt.Errorf("navigation.%s must be an integer from 1 to %d", key, parameter.NavTicksMax)
		}
		*to = int(n)
	}
	return nil
}

// readPlayers reads min_players and max_players. A min of 0 declares a game that
// runs with nobody in it; a max of 0 would be one nobody could join.
func (s *Scenario) readPlayers(doc map[string]any) error {
	s.MinPlayers, s.MaxPlayers = 1, parameter.MaxPlayers
	for _, f := range []struct {
		key string
		to  *int
	}{{"min_players", &s.MinPlayers}, {"max_players", &s.MaxPlayers}} {
		value, exists := doc[f.key]
		if !exists {
			continue
		}
		n, ok := value.(int64)
		if !ok || n < 0 || n > parameter.MaxPlayers {
			return fmt.Errorf("%s must be an integer from 0 to %d", f.key, parameter.MaxPlayers)
		}
		*f.to = int(n)
	}
	switch {
	case s.MaxPlayers < 1:
		return errors.New("max_players must be at least 1")
	case s.MaxPlayers < s.MinPlayers:
		return fmt.Errorf("max_players %d is below min_players %d", s.MaxPlayers, s.MinPlayers)
	}
	return nil
}

// readMap reads [map] min_width, min_height, fixed, step and cursors. A size the
// grid cannot hold is refused rather than clamped: it names what the scenario's
// layout needs, and it arrives from a peer as readily as from disk.
func (s *Scenario) readMap(v any) error {
	table, ok := v.(map[string]any)
	if !ok {
		return errors.New("map must be a table")
	}
	for key, value := range table {
		if key == "cursors" {
			cursors, ok := value.(bool)
			if s.CursorsFixed = value == "fixed"; !ok && !s.CursorsFixed {
				return errors.New(`map.cursors must be true, false or "fixed"`)
			}
			s.CursorsOffMap = ok && !cursors
			continue
		}
		if key == "fixed" || key == "step" {
			w, h := &s.MapFixedWidth, &s.MapFixedHeight
			if key == "step" {
				w, h = &s.MapStepWidth, &s.MapStepHeight
			}
			text, _ := value.(string)
			if _, err := fmt.Sscanf(text, "%dx%d", w, h); err != nil ||
				fmt.Sprintf("%dx%d", *w, *h) != text || *w < 1 || *h < 1 {
				return fmt.Errorf(`map.%s must be "WxH", positive integers`, key)
			}
			continue
		}
		n, ok := value.(int64)
		switch {
		case key != "min_width" && key != "min_height":
			return fmt.Errorf("map.%s is not a map setting", key)
		case !ok || n < 1 || n > math.MaxInt32:
			return fmt.Errorf("map.%s must be a positive integer", key)
		case key == "min_width":
			s.MapMinWidth = int(n)
		default:
			s.MapMinHeight = int(n)
		}
	}
	if w, h := position.Clamp(max(s.MapMinWidth, 1), max(s.MapMinHeight, 1)); w < s.MapMinWidth || h < s.MapMinHeight {
		return fmt.Errorf("map floor %dx%d is larger than a map can be", s.MapMinWidth, s.MapMinHeight)
	}
	if s.MapStepWidth > 0 && (s.CursorsOffMap || s.CursorsFixed) {
		return errors.New("map.step walks a cursor the map's cursors setting leaves unmoved")
	}
	if s.MapFixedWidth > 0 {
		if w, h := position.Clamp(s.MapFixedWidth, s.MapFixedHeight); w != s.MapFixedWidth || h != s.MapFixedHeight ||
			w < s.MapMinWidth || h < s.MapMinHeight {
			return fmt.Errorf("map.fixed %dx%d is not a map this scenario can have",
				s.MapFixedWidth, s.MapFixedHeight)
		}
	}
	return nil
}

// validScenarioName admits a relative, clean, non-escaping TOML path. Clean
// removes every interior "..", so a cleaned name that still escapes begins with one.
func validScenarioName(name string) bool {
	return name != "" && name == path.Clean(name) && !path.IsAbs(name) &&
		name != ".." && !strings.HasPrefix(name, "../") && path.Ext(name) == ".toml"
}

func digestOf(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// reader consumes the canonical form, latching the first overrun so each read
// does not have to be checked.
type reader struct {
	buf []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.buf) {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	out := r.buf[:n:n]
	r.buf = r.buf[n:]
	return out
}

func (r *reader) u16() uint16 {
	b := r.take(2)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint16(b)
}

func (r *reader) u32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}

func (r *reader) left() int { return len(r.buf) }

// scenarioFS serves a held scenario. ReadFile is the path the loader takes, ReadDir
// the one a corpus load takes over a content root, and Open exists so this is an
// fs.FS and behaves if something else reaches for one.
type scenarioFS struct{ files []scenarioFile }

// ReadDir lists the files directly in name and, as directories, the first path
// element of those below it
func (f scenarioFS) ReadDir(name string) ([]fs.DirEntry, error) {
	var entries []fs.DirEntry
	dirs := map[string]bool{}
	for _, file := range f.files {
		rel := file.name
		if name != "." {
			if !strings.HasPrefix(rel, name+"/") {
				continue
			}
			rel = rel[len(name)+1:]
		}
		if dir, _, nested := strings.Cut(rel, "/"); nested {
			if !dirs[dir] {
				dirs[dir] = true
				entries = append(entries, fs.FileInfoToDirEntry(scenarioDirInfo(dir)))
			}
			continue
		}
		entries = append(entries, fs.FileInfoToDirEntry(&scenarioOpenFile{name: file.name, Reader: bytes.NewReader(file.data)}))
	}
	if entries == nil && name != "." {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	return entries, nil
}

// scenarioDirInfo is a directory a held scenario's files lie under
type scenarioDirInfo string

func (d scenarioDirInfo) Name() string       { return string(d) }
func (d scenarioDirInfo) Size() int64        { return 0 }
func (d scenarioDirInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o555 }
func (d scenarioDirInfo) ModTime() time.Time { return time.Time{} }
func (d scenarioDirInfo) IsDir() bool        { return true }
func (d scenarioDirInfo) Sys() any           { return nil }

func (f scenarioFS) ReadFile(name string) ([]byte, error) {
	for _, file := range f.files {
		if file.name == name {
			return bytes.Clone(file.data), nil
		}
	}
	return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
}

func (f scenarioFS) Open(name string) (fs.File, error) {
	data, err := f.ReadFile(name)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &scenarioOpenFile{name: name, Reader: bytes.NewReader(data)}, nil
}

type scenarioOpenFile struct {
	*bytes.Reader
	name string
}

func (f *scenarioOpenFile) Stat() (fs.FileInfo, error) { return f, nil }
func (f *scenarioOpenFile) Close() error               { return nil }
func (f *scenarioOpenFile) Name() string               { return path.Base(f.name) }
func (f *scenarioOpenFile) Size() int64                { return f.Reader.Size() }
func (f *scenarioOpenFile) Mode() fs.FileMode          { return 0o444 }
func (f *scenarioOpenFile) ModTime() time.Time         { return time.Time{} }
func (f *scenarioOpenFile) IsDir() bool                { return false }
func (f *scenarioOpenFile) Sys() any                   { return nil }
