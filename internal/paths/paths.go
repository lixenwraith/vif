// Package paths defines vif's external filesystem layout: the configuration roots
// in priority order, the categorized names under each, the user-state directories
// and vif.toml. It finds files, and reads and writes vif.toml and what a run keeps
// in the user's state; callers decide which resources are required and read them.
package paths

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lixenwraith/config"
)

const (
	AppDirName = "vif"

	ScenarioDirName     = "scenario"
	FighterScenarioName = "fighter"
	DownloadsDirName    = "downloads"
	InputDirName        = "input"
	AudioDirName        = "audio"
	BankDirName         = "bank"
	ContentDirName      = "content"
	ImageDirName        = "image"
	BotDirName          = "bot"
	LogDirName          = "log"
	JournalDirName      = "journal"
	MusicDirName        = "music"
	PlacesDirName       = "places"
	DoorsDirName        = "doors"
	SignInsFileName     = "signins.json"

	ScenarioFile     = "scenario.toml"
	KeymapConfigFile = "keymap.toml"
	MusicConfigFile  = "music.toml"
	SoundConfigFile  = "sounds.toml"
)

// ExternalFiles reports whether this target has a host filesystem available
// for discovery. Browser builds use only embedded assets unless an explicit
// virtual-filesystem path is supplied by an embedder.
func ExternalFiles() bool { return runtime.GOOS != "js" }

// SystemRootsEnv names the system roots in place of the default list, separated
// as PATH is; set but empty, there are none.
const SystemRootsEnv = "VIF_SYSTEM_ROOTS"

// ConfigRoots returns configuration roots in descending priority: an operator
// override, the per-user root, the checkout this binary was built in, then the
// system roots. Duplicate roots are removed without changing order.
func ConfigRoots(override string) []string {
	if !ExternalFiles() {
		return nil
	}

	var roots []string
	add := func(root string) {
		if root == "" {
			return
		}
		root = filepath.Clean(root)
		for _, existing := range roots {
			if existing == root {
				return
			}
		}
		roots = append(roots, root)
	}

	add(override)
	add(UserRoot())
	add(checkoutRoot())
	system, _ := systemRoots()
	for _, root := range system {
		add(root)
	}
	return roots
}

// passedOver words what finding override's roots passed over, each once: a relative
// VIF_SYSTEM_ROOTS entry or XDG_CONFIG_HOME, which would name the working directory's,
// and a root whose settings file cannot be looked for, by why.
func passedOver(override string) []string {
	var said []string
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" && !filepath.IsAbs(v) && isUnixLike() && ExternalFiles() {
		said = append(said, fmt.Sprintf("XDG_CONFIG_HOME %q (not absolute)", v))
	}
	_, relative := systemRoots()
	for _, root := range relative {
		said = append(said, fmt.Sprintf("%s entry %q (not absolute)", SystemRootsEnv, root))
	}
	for _, root := range ConfigRoots(override) {
		_, err := os.Stat(filepath.Join(root, SettingsFile))
		if pe, ok := errors.AsType[*fs.PathError](err); ok && !errors.Is(err, fs.ErrNotExist) {
			said = append(said, fmt.Sprintf("root %s (%v)", root, pe.Err))
		}
	}
	return said
}

// UserRoot is the player's own configuration root: os.UserConfigDir plus vif, or
// $HOME/.config's for a relative XDG_CONFIG_HOME, as XDG and config's discovery take
// one; "" where neither is absolute or a build has no host filesystem.
func UserRoot() string {
	if !ExternalFiles() {
		return ""
	}
	base, err := os.UserConfigDir()
	if err != nil && isUnixLike() {
		base = filepath.Join(os.Getenv("HOME"), ".config")
	}
	if !filepath.IsAbs(base) {
		return ""
	}
	return filepath.Join(base, AppDirName)
}

// DefaultDownloadsDir is where a run saves the scenarios its sessions' hosts send,
// and finds them again: the user root's scenario/downloads, "" without one.
func DefaultDownloadsDir() string {
	user := UserRoot()
	if user == "" {
		return ""
	}
	return filepath.Join(user, ScenarioDirName, DownloadsDirName)
}

// PopulationDir is where a run keeps what its bots learn, a file for each network of
// a graph in a scenario beside the user root's graphs; "" without a user root.
func PopulationDir() string {
	user := UserRoot()
	if user == "" {
		return ""
	}
	return filepath.Join(user, BotDirName)
}

// executable names the running binary, which places the checkout's wad
var executable = os.Executable

// checkoutRoot is the wad/ beside the bin/ holding this binary: a checkout's, so a
// build plays its scenarios uninstalled, or a package's laid out the same, as the
// Steam depot is; "" for a binary anywhere else.
func checkoutRoot() string {
	exe, err := executable()
	if err != nil {
		return ""
	}
	root := filepath.Join(filepath.Dir(filepath.Dir(exe)), "wad")
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return ""
	}
	return root
}

// CheckRoot rejects a -config-dir that is not an existing directory; empty is none.
func CheckRoot(dir string) error {
	if dir == "" {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("-config-dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("-config-dir %q is not a directory", dir)
	}
	return nil
}

// FindFile returns category/name under the first root holding it, or "".
func FindFile(roots []string, category, name string) string {
	for _, root := range roots {
		candidate := filepath.Join(root, category, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

// IsScenarioName reports whether name is one the roots resolve below scenario/
// rather than a path on its own: clean, relative and staying below, with no element
// hidden. A bare name is found at any depth, a longer one is that path exactly.
func IsScenarioName(name string) bool {
	slash := filepath.ToSlash(name)
	return filepath.IsLocal(name) && slash == path.Clean(slash) &&
		!strings.HasPrefix(slash, ".") && !strings.Contains(slash, "/.")
}

// IsScenarioLink reports whether name is an http or https link to a scenario, which
// -s reads from the web rather than resolving it against a root.
func IsScenarioLink(name string) bool {
	scheme, rest, ok := strings.Cut(name, "://")
	return ok && (strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "http")) &&
		rest != "" && rest[0] != '/'
}

// IsKeymapName reports whether name is a keymap the roots resolve below input/ and
// the binary embeds, rather than a file's path: one element with no extension.
func IsKeymapName(name string) bool {
	return IsScenarioName(name) && filepath.Base(name) == name && filepath.Ext(name) == ""
}

// WalkScenarios visits each scenario below root's scenario/, by its slash-separated
// path there and its directory, shallowest first and in path order among equals,
// until visit returns false. A directory holding scenario.toml is a scenario and
// what is below it its own; any other is a group, read at any depth unless it is a
// link. Names beginning with a dot are passed over.
func WalkScenarios(root string, visit func(rel, dir string) bool) {
	level := []string{""}
	for len(level) > 0 {
		var next []string
		for _, group := range level {
			entries, err := os.ReadDir(filepath.Join(root, ScenarioDirName, filepath.FromSlash(group)))
			if err != nil {
				continue
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".") {
					continue
				}
				rel := path.Join(group, e.Name())
				dir := filepath.Join(root, ScenarioDirName, filepath.FromSlash(rel))
				if info, err := os.Stat(filepath.Join(dir, ScenarioFile)); err == nil && !info.IsDir() {
					if !visit(rel, dir) {
						return
					}
				} else if e.IsDir() {
					next = append(next, rel)
				}
			}
		}
		level = next
	}
}

// ConfigFile resolves one optional document: an explicit path wins and must be a
// file; otherwise the first root holding category/name, or "" for the embedded one.
func ConfigFile(roots []string, explicit, category, name string) (string, error) {
	if explicit == "" {
		return FindFile(roots, category, name), nil
	}
	info, err := os.Stat(explicit)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a directory", explicit)
	}
	return explicit, nil
}

// DefaultLogDir returns the writable session-log directory. The XDG state
// hierarchy is preferred; ./vif/log is the final fallback when no platform user
// directory can be established.
func DefaultLogDir() string { return stateDir(LogDirName) }

// DefaultJournalDir returns the writable replay-journal directory. Journals
// are kept apart from diagnostic logs when a platform state root is available.
func DefaultJournalDir() string { return stateDir(JournalDirName) }

// DefaultMusicDir returns where a recorded run's music is written, beside its logs.
func DefaultMusicDir() string { return stateDir(MusicDirName) }

// PlacesDir is where a run keeps the places it comes back to its sessions with, the
// key each is held under (private); a file each, for the user alone.
func PlacesDir() string { return private(PlacesDirName) }

// DoorsDir is where a run keeps the name and token of each routed game it hosts, beside
// its places and as they are, a file each for the user alone, so a host restarted
// within its router's window resumes the game's name and the link it was shared by.
func DoorsDir() string { return private(DoorsDirName) }

// placesFileBefore is the one document builds before PlaceDir kept every place's key
// in, in the state root's vif.
const placesFileBefore = "places.json"

// SignInsFile is where a run keeps the sign-ins it holds, one a site, beside its
// places; a file for the user alone, since each is the account until it is revoked.
func SignInsFile() string { return private(SignInsFileName) }

// private names a file in what a run keeps for the user alone: the state root's vif,
// or on macOS, whose state root is a cache the system clears, the user root; "" with
// neither, so no such file is kept where the run was started.
func private(name string) string {
	var dir string
	switch base := stateBase(); {
	case runtime.GOOS == "darwin":
		dir = UserRoot()
	case base != "" && ExternalFiles():
		dir = filepath.Join(base, AppDirName)
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

// PrivateFile is a document at Path for the user alone, the sign-ins or what a bot
// learned, read and written as config's FileStore: one not there yet reads as none,
// one others than its owner may use is refused, and a new one is 0600 in a directory
// made 0700. An error names the file.
type PrivateFile struct{ Path string }

func (f PrivateFile) Load() ([]byte, error) {
	data, err := f.store().Load()
	if errors.Is(err, config.ErrConfigNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, named(f.Path, err)
	}
	return data, nil
}

// Store replaces the document whole.
func (f PrivateFile) Store(data []byte) error {
	return f.Update(func([]byte) ([]byte, error) { return data, nil })
}

// Update replaces the document with what edit makes of it as it stands under the
// store's lock, nil for none, so two runs editing it keep each other's change.
func (f PrivateFile) Update(edit func(old []byte) ([]byte, error)) error {
	if f.Path == "" {
		return ErrNoHome
	}
	if err := config.Update(f.store(), edit); err != nil {
		return named(f.Path, err)
	}
	return nil
}

// ErrNoHome is a private file's refusal where no home directory names one
var ErrNoHome = errors.New("no home directory to keep it in")

func (f PrivateFile) store() config.FileStore {
	return config.FileStore{Path: f.Path, Mode: 0o600, DirMode: 0o700, Security: closedTo(0o077, 0)}
}

// closedTo is the checks of a file none of whose group's or others' bits in perm
// is set, read within max bytes: none of its modes where they say nothing of other
// users, as Windows' do not
func closedTo(perm fs.FileMode, max int64) config.SecurityOptions {
	if runtime.GOOS == "windows" {
		perm = 0
	}
	return config.SecurityOptions{RefusePerm: perm, MaxFileSize: max}
}

// ReadSecret reads the file at path, one holding a passphrase or a key: a regular
// file within max bytes that no other user may read and, where a host tells owners,
// root's or this user's that no group or other may write. Its error names the file.
func ReadSecret(path string, max int64) ([]byte, error) {
	security := closedTo(0o004, max)
	security.EnforceFileOwnership = security.RefusePerm != 0
	data, err := config.FileStore{Path: path, Security: security}.Load()
	if err != nil {
		return nil, named(path, err)
	}
	return data, nil
}

// ReadFile reads the file at path as a store does, a regular file within config's
// size limit: a keymap, which a pipe or /dev/null is not. Its error names the file.
func ReadFile(path string) ([]byte, error) {
	data, err := config.FileStore{Path: path}.Load()
	if err != nil {
		return nil, named(path, err)
	}
	return data, nil
}

// named is err naming the file at path once: an os error on the file by its reason
// alone, one on another path as the system words it
func named(path string, err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok && pe.Path == path {
		err = pe.Err
	}
	return fmt.Errorf("%s: %w", path, err)
}

// PlaceDir keeps a process's places in the directory at Path, a file a place named
// for it, each held under its file's lock by the one process holding the place: no
// other reads, writes or removes it, and the system lets the lock go as that process
// ends. Every PlaceDir of one directory in a process shares the process's holds.
type PlaceDir struct{ Path string }

// placeHolds are the place files this process holds open under their locks, by path,
// with how many holds each has.
var placeHolds = struct {
	sync.Mutex
	files map[string]*placeHold
}{files: make(map[string]*placeHold)}

type placeHold struct {
	f     *os.File
	holds int
}

const placeExt = ".json"

// placeMost bounds a place's file, which holds a few kilobytes at most.
const placeMost = 64 << 10

// Names are the places the directory keeps, the longest unwritten first.
func (d PlaceDir) Names() ([]string, error) {
	entries, err := os.ReadDir(d.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	type kept struct {
		name string
		at   time.Time
	}
	var places []kept
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), placeExt)
		if info, ierr := e.Info(); ok && placeName(name) && ierr == nil && info.Mode().IsRegular() {
			places = append(places, kept{name, info.ModTime()})
		}
	}
	slices.SortStableFunc(places, func(a, b kept) int { return a.at.Compare(b.at) })
	names := make([]string, len(places))
	for i, p := range places {
		names[i] = p.name
	}
	return names, err
}

// Hold takes the place name for this process and reads it, until it is let go or
// removed; false where another process holds it or no place is there.
func (d PlaceDir) Hold(name string) ([]byte, bool, error) {
	at := d.path(name)
	if at == "" {
		return nil, false, nil
	}
	placeHolds.Lock()
	defer placeHolds.Unlock()
	h := placeHolds.files[at]
	if h == nil {
		f, err := os.OpenFile(at, os.O_RDWR, 0)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if ok, err := lockPlace(f, at); !ok {
			_ = f.Close()
			return nil, false, err
		}
		h = &placeHold{f: f}
		placeHolds.files[at] = h
	}
	doc, err := readPlace(h.f)
	broken := err == nil && !json.Valid(doc) // a write a stop cut short: no place
	if (err != nil || broken) && h.holds == 0 {
		delete(placeHolds.files, at)
		_ = h.end(at, broken)
	}
	if err != nil || broken {
		return nil, false, err
	}
	h.holds++
	return doc, true, nil
}

// Store writes the place name whole, in place under its lock: one this process holds,
// or a new one, held from then on. Refused for its file's mode or size, it says so.
func (d PlaceDir) Store(name string, doc []byte) error {
	at := d.path(name)
	if at == "" {
		return fmt.Errorf("%q names no place", name)
	}
	placeHolds.Lock()
	defer placeHolds.Unlock()
	h := placeHolds.files[at]
	if h == nil {
		if err := os.MkdirAll(d.Path, 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(at, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			return cmp.Or(noPlace(at), err)
		}
		if err != nil {
			return err
		}
		if ok, err := lockPlace(f, at); !ok {
			_ = f.Close()
			err = cmp.Or(err, noPlace(at), fmt.Errorf("place %s is held already", name))
			_ = os.Remove(at) // made here, on a file system that keeps no modes among others
			return err
		}
		h = &placeHold{f: f, holds: 1}
		placeHolds.files[at] = h
	}
	return writePlace(h.f, doc)
}

// Remove deletes the place name this process holds, with every hold on it.
func (d PlaceDir) Remove(name string) error {
	at := d.path(name)
	placeHolds.Lock()
	defer placeHolds.Unlock()
	h := placeHolds.files[at]
	if h == nil {
		return fmt.Errorf("place %s is not held", name)
	}
	delete(placeHolds.files, at)
	return h.end(at, true)
}

// end closes the hold's file at path, removing it first where gone, and again once
// closed where no file held open is removed
func (h *placeHold) end(path string, gone bool) error {
	var err error
	if gone {
		err = os.Remove(path)
	}
	closed := h.f.Close()
	if gone && err != nil {
		err = os.Remove(path)
	}
	return errors.Join(err, closed)
}

// Release lets one hold on the place name go, and its lock with the last.
func (d PlaceDir) Release(name string) {
	at := d.path(name)
	placeHolds.Lock()
	defer placeHolds.Unlock()
	if h := placeHolds.files[at]; h != nil {
		if h.holds--; h.holds <= 0 {
			delete(placeHolds.files, at)
			_ = h.f.Close()
		}
	}
}

// path is where the place name is kept, "" for a name no place takes.
func (d PlaceDir) path(name string) string {
	if !placeName(name) {
		return ""
	}
	return filepath.Join(d.Path, name+placeExt)
}

// placeName reports a name a place's file takes: its key in a URL's base64 alphabet,
// which leaves the directory nowhere.
func placeName(name string) bool {
	return name != "" && len(name) <= 64 && !strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
	})
}

// lockPlace takes f's lock and reports it held where f is still the regular file at
// path, for its user alone and within placeMost: one removed or replaced while its lock
// was taken, a link in its place and one others may use hold no place.
func lockPlace(f *os.File, path string) (bool, error) {
	if ok, err := tryLock(f); !ok {
		return false, err
	}
	held, err := f.Stat()
	if err != nil {
		return false, err
	}
	there, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && held.Mode().IsRegular() && held.Mode().Perm()&closedTo(0o077, 0).RefusePerm == 0 &&
		held.Size() <= placeMost && os.SameFile(held, there), err
}

// noPlace is why the file at path may hold no place, others' use of it or its size, as
// any private file's refusal words it; nil for one that may.
func noPlace(path string) error {
	if _, err := (config.FileStore{Path: path, Security: closedTo(0o077, placeMost)}).Load(); err != nil {
		return named(path, err)
	}
	return nil
}

// readPlace reads a held place's file whole.
func readPlace(f *os.File) ([]byte, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	doc := make([]byte, info.Size())
	if _, err := f.ReadAt(doc, 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return doc, nil
}

// writePlace replaces a held place's document in place, since the file is its lock:
// a longer one is blanked past the new end before the cut, so a process that ends
// between the two leaves a document that still reads.
func writePlace(f *os.File, doc []byte) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	out := doc
	if pad := int(info.Size()) - len(doc); pad > 0 {
		out = append(slices.Clip(doc), bytes.Repeat([]byte{' '}, pad)...)
	}
	if _, err := f.WriteAt(out, 0); err != nil {
		return err
	}
	return errors.Join(f.Truncate(int64(len(doc))), f.Sync())
}

func stateDir(kind string) string {
	base := "."
	if ExternalFiles() {
		base = cmp.Or(stateBase(), base)
	}
	return filepath.Join(base, AppDirName, kind)
}

func stateBase() string {
	if isUnixLike() {
		if base := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(base) {
			return base
		}
		if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
			return filepath.Join(home, ".local", "state")
		}
	}
	if base, err := os.UserCacheDir(); err == nil && filepath.IsAbs(base) {
		return base
	}
	return ""
}

// systemRoots are the system roots, and the relative entries VIF_SYSTEM_ROOTS names,
// which none is
func systemRoots() (roots, relative []string) {
	if !isUnixLike() {
		return nil, nil
	}
	spec, ok := os.LookupEnv(SystemRootsEnv)
	if !ok {
		// A source install's /usr/local shadows a distribution package's /etc.
		spec = "/usr/local/etc/vif:/etc/vif"
	}
	for _, root := range filepath.SplitList(spec) {
		switch root = strings.TrimSpace(root); {
		case filepath.IsAbs(root):
			roots = append(roots, filepath.Clean(root))
		case root != "" && !slices.Contains(relative, root):
			relative = append(relative, root)
		}
	}
	return roots, relative
}

func isUnixLike() bool {
	switch runtime.GOOS {
	case "aix", "android", "dragonfly", "freebsd", "linux", "netbsd", "openbsd":
		return true
	default:
		return false
	}
}
