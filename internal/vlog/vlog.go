//go:build !wasm && !novlog

// Package vlog is the process's log facade: one session sink written through a
// handle per runtime, plus the ungated journal files and standalone snapshot and
// recorder files. A leaf: it imports only the standard library and lixenwraith/log.
// Records format asynchronously, up to a full queue after the call, so pass value
// copies only, never Store.GetPtr pointers, pooled payloads or scratch slices.
package vlog

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/log"
)

// Linked reports that this build carries the logger
const Linked = true

// Level constants mirrored from log for call-site brevity
const (
	LevelDebug = log.LevelDebug
	LevelInfo  = log.LevelInfo
	LevelWarn  = log.LevelWarn
	LevelError = log.LevelError
)

// File naming: one JSON object per line, not a JSON document
const (
	filePrefix    = "vif-log-"
	snapPrefix    = "vif-snap-"
	fileExtension = "jsonl"
)

// journalPrefix names the replay journal file
const journalPrefix = "vif-jrn-"

// journalDrainTimeout bounds the synchronous drain when the journal closes
const journalDrainTimeout = 3 * time.Second

// subScope binds a record's sub tag to its scope. A scope holds more than one sub
// only where one is a narrower view of another: a system toggle is an FSM effect,
// and admit is the session's records naming where a participant came from or is
// reached, kept apart for the fleet stream.
var subScope = map[string]Scope{
	"race":     ScopeApp,
	"crash":    ScopeApp,
	"app":      ScopeApp,
	"service":  ScopeApp,
	"fsm":      ScopeFSM,
	"system":   ScopeFSM,
	"event":    ScopeEvent,
	"dispatch": ScopeDispatch,
	"push":     ScopePush,
	"input":    ScopeInput,
	"stat":     ScopeStat,
	"rec":      ScopeRec,
	"lock":     ScopeLock,
	"net":      ScopeNet,
	"session":  ScopeSession,
	"admit":    ScopeSession,
	"converge": ScopeConverge,
	"journal":  ScopeJournal,
	"domain":   ScopeDomain,
}

var scopes atomic.Uint32

func init() { scopes.Store(uint32(ScopeAll)) }

// ScopeOf resolves a sub tag; unknown tags are taps
func ScopeOf(sub string) Scope {
	if s, ok := subScope[sub]; ok {
		return s
	}
	return ScopeTap
}

// Scopes returns the active mask
func Scopes() Scope { return Scope(scopes.Load()) }

// SetScopes replaces the active mask
func SetScopes(s Scope) { scopes.Store(uint32(s)) }

// scopeEnabled reports whether records with this sub are admitted
func scopeEnabled(sub string) bool { return Scope(scopes.Load())&ScopeOf(sub) != 0 }

// journalLevel is the threshold the journal instance is built with; records
// emit at LevelInfo, so the level field never collides with trace tooling
const journalLevel = LevelInfo

// Ordinary policy is measured; the commissioned cap stays provisional until a full
// fleet roster is measured (doc/kubernetes-fleet.md).
const (
	bufferSize            = 8192
	maxSizeMB             = 64
	commissionedMaxSizeMB = 8
	maxTotalSizeMB        = 512
	minDiskFreeMB         = 100
	flushIntervalMs       = 50 // one game tick; a crash loses at most one tick of records
	retentionHrs          = 24.0
	heartbeatS            = 60

	// A player's log is theirs alone; a commissioned session's is read by the node's
	// log stream through the files' group (deploy/guest/logwisp.service).
	fileMode             = 0o600
	commissionedFileMode = 0o640

	crashFlushTimeout = 200 * time.Millisecond
)

const (
	defaultLevel = "debug"
	stopTimeout  = 2 * time.Second
)

// LevelTrace is below debug; reserved for per-emission taps
const LevelTrace = log.LevelTrace

// Config is the resolved file-output setup. Dir owns diagnostic artifacts;
// JournalDir may separate replay streams and defaults to Dir for embedders.
type Config struct {
	Spawn      func(func()) // goroutine launcher owning panic recovery
	Dir        string
	JournalDir string
	Level      string // a ParseLevel name; empty means debug
	Scope      string // scope spec; empty means all. Pre-validate with ParseScopes
	SessionID  string // optional deployment identity added to every application record

	// Console sends the session log to stdout as JSON instead of to a file, for a
	// run with no terminal whose supervisor never reads the user state tree. A run
	// that presents keeps it off: a line written into the alternate screen corrupts it.
	Console bool
}

var (
	sink  atomic.Pointer[log.Logger]
	path  atomic.Pointer[string]
	level atomic.Int64

	// Journal files: a logger instance each, deliberately outside the session's
	// level and scope so a replay capture cannot be silenced by a debug command.
	// journals is replaced whole under mu, so a crash flushes without taking it;
	// written is every journal this process opened, in order.
	journals atomic.Pointer[[]*JournalFile]
	written  atomic.Pointer[[]*JournalFile]

	// lastErr holds the most recent internal diagnostic; the terminal belongs to
	// the game, so the status line says it (Unsaid) and shutdown prints it
	lastErr, said atomic.Pointer[string]
	logFailed     atomic.Pointer[string] // the session log's own, which the next log clears

	// sessionID is immutable for one configured process. It is separate from cfg
	// so the hot emit path does not take the configuration mutex.
	sessionID atomic.Pointer[string]

	mu      sync.Mutex // serializes Start/Stop/Shutdown
	cfg     Config
	closing atomic.Bool
)

// Configure stores the session setup without touching the filesystem.
// Call once at startup so a session can be started later by command.
// Scope is applied best-effort; callers surface errors via ParseScopes first.
func Configure(c Config) {
	mu.Lock()
	defer mu.Unlock()

	if c.Level == "" {
		c.Level = defaultLevel
	}
	if c.JournalDir == "" {
		c.JournalDir = c.Dir
	}
	cfg = c
	if c.SessionID == "" {
		sessionID.Store(nil)
	} else {
		id := c.SessionID
		sessionID.Store(&id)
	}
	if lv, err := ParseLevel(c.Level); err == nil {
		level.Store(lv)
	}
	if c.Scope != "" {
		if s, err := ParseScopes(c.Scope, ScopeAll); err == nil {
			scopes.Store(uint32(s))
		}
	}
}

// buildLogger constructs a configured, unstarted logger and its resolved path.
// console selects stdout over a file; the two are exclusive, because a run that
// wants its log on stdout is one whose filesystem is not where anybody will look.
func buildLogger(dir, name string, level, minFree int64, console bool) (*log.Logger, string, error) {
	fileLimit, directoryLimit := int64(maxSizeMB), int64(maxTotalSizeMB)
	retention, mode := retentionHrs, int64(fileMode)
	id := sessionID.Load()
	if id != nil {
		fileLimit, directoryLimit = commissionedMaxSizeMB, 0
		minFree, retention, mode = 0, 0, commissionedFileMode
	}
	if !console && (id == nil || name != *id) { // a commissioned session's own file is its id's
		var err error
		if name, err = reserve(dir, name, os.FileMode(mode)); err != nil {
			return nil, "", err
		}
	}

	l, err := log.NewBuilder().
		Directory(dir).
		Name(name).
		Extension(fileExtension).
		Format("json").
		Sanitization(log.PolicyRaw). // json transport escaping is unconditional
		Level(level).
		EnableFile(!console).
		ConsoleTarget("stdout").
		EnableConsole(console). // a file run keeps it off: console writes corrupt the alternate screen
		InternalErrorsToStderr(false).
		ShowTimestamp(true). // the record envelope the feed reads, named so a log default cannot move it
		ShowLevel(true).
		TimestampFormat(time.RFC3339Nano).
		CleanupScope("prefix"). // per-run names: earlier runs are pruned, other programs' files kept
		CleanupPrefix("vif-").
		BufferSize(bufferSize).
		FileMode(mode).
		MaxSizeMB(fileLimit).
		MaxTotalSizeMB(directoryLimit).
		MinDiskFreeMB(minFree).
		FlushIntervalMs(flushIntervalMs).
		EnablePeriodicSync(true).
		RetentionPeriodHrs(retention).
		HeartbeatLevel(1). // processed and dropped counts, one-way into the log
		HeartbeatIntervalS(heartbeatS).
		ContextKeys("sub", "run", "tick").
		Build()
	if err != nil {
		return nil, "", err
	}

	p := filepath.Join(dir, name+"."+fileExtension)
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return l, p, nil
}

// reserve creates name's file in dir, or name-2's, name-3's where a run of this
// process or another took it, before the logger opens it: two runs in one second
// never append to one file, where a journal's reader keeps one record per jseq.
func reserve(dir, name string, mode os.FileMode) (string, error) {
	if err := os.MkdirAll(dir, mode|(mode&0o444)>>2); err != nil { // as log makes it
		return "", err
	}
	for n, base := 2, name; ; n++ {
		f, err := os.OpenFile(filepath.Join(dir, name+"."+fileExtension), os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err == nil {
			return name, f.Close()
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		name = fmt.Sprintf("%s-%d", base, n)
	}
}

// Start opens a log file and begins processing, returning its path. Ordinary
// runs use a timestamped name; a commissioned session uses its validated ID so
// concurrent fleet processes never select the same file. Performs disk I/O:
// acceptable for startup or an operator command, not for a hot path.
func Start() (string, error) {
	mu.Lock()
	defer mu.Unlock()

	if sink.Load() != nil {
		return currentPath(), errors.New("already logging")
	}
	if closing.Load() {
		return "", errors.New("the previous log is still being written; try again")
	}
	if cfg.Dir == "" && !cfg.Console {
		return "", errNoLogDir
	}

	name := filePrefix + time.Now().Format(fileTimeFormat)
	if id := sessionID.Load(); id != nil {
		name = *id
	}
	l, p, err := buildLogger(cfg.Dir, name, level.Load(), minDiskFreeMB, cfg.Console)
	if err != nil {
		return "", err
	}
	if p := logFailed.Swap(nil); p != nil && lastErr.CompareAndSwap(p, nil) { // a stopped log's, not a journal's
		said.Store(nil)
	}
	if err := start(l, cfg.Spawn); err != nil {
		return "", err
	}
	l.SetErrorHandler(func(msg string) { logFailed.Store(recordInternalError(msg)) })

	if cfg.Console {
		p = "stdout"
	}
	path.Store(&p)
	sink.Store(l)
	return p, nil
}

// Stop detaches the sink and drains it off the caller's goroutine, so a
// command handler holding the world lock never waits on disk
func Stop() {
	mu.Lock()
	defer mu.Unlock()

	l := sink.Swap(nil)
	if l == nil {
		return
	}
	path.Store(nil)
	closing.Store(true)

	drain := func() {
		if err := closeSink(l, stopTimeout); err != nil {
			recordInternalError("shutdown: " + err.Error())
		}
		closing.Store(false)
	}
	if cfg.Spawn != nil {
		cfg.Spawn(drain)
		return
	}
	go drain()
}

// Enabled reports whether a session is running
func Enabled() bool { return sink.Load() != nil }

// Dir returns the configured log directory, empty when unconfigured
func Dir() string {
	mu.Lock()
	defer mu.Unlock()
	return cfg.Dir
}

// Path returns the active log file, empty when stopped
func Path() string { return currentPath() }

func currentPath() string {
	if p := path.Load(); p != nil {
		return *p
	}
	return ""
}

// LevelName returns the current threshold as a display name
func LevelName() string { return log.LevelToString(level.Load()) }

// SetLevel retargets the emit threshold; safe under the world lock
func SetLevel(lv int64) {
	level.Store(lv)
	if l := sink.Load(); l != nil {
		l.SetLevel(lv)
	}
}

// SetLevelName parses and applies a threshold by name
func SetLevelName(name string) error {
	lv, err := ParseLevel(name)
	if err != nil {
		return err
	}
	SetLevel(lv)
	return nil
}

// Shutdown drains and closes the log and journals synchronously, once a host's runs
// have ended
func Shutdown(timeout time.Duration) {
	mu.Lock()
	l := sink.Swap(nil)
	path.Store(nil)
	var open []*JournalFile
	if p := journals.Swap(nil); p != nil {
		open = *p
	}
	mu.Unlock()

	for _, j := range open {
		if err := j.l.Shutdown(timeout); err != nil {
			fmt.Fprintf(os.Stderr, "journal shutdown: %v\n", err)
		}
	}
	if l != nil {
		if err := closeSink(l, timeout); err != nil {
			fmt.Fprintf(os.Stderr, "log shutdown: %v\n", err)
		}
	}

	// Wait out an in-flight command-initiated drain so its tail reaches disk
	deadline := time.Now().Add(timeout)
	for closing.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if p := lastErr.Swap(nil); p != nil {
		fmt.Fprintf(os.Stderr, "log: last internal error: %s\n", *p)
	}
	said.Store(nil)
}

// start runs l, failing as the first check of its disk does: under the free-space
// floor a log would name its file and write nothing to it
func start(l *log.Logger, spawn func(func())) error {
	var failed atomic.Pointer[string]
	l.SetErrorHandler(func(msg string) { failed.CompareAndSwap(nil, &msg) })
	if spawn != nil {
		l.SetSpawn(spawn)
	}
	err := l.Start()
	if err == nil {
		err = l.Flush(stopTimeout) // the processor takes it after that check
	}
	p := failed.Load()
	if err == nil && p != nil && l.Dropped() > 0 { // the first heartbeat, which that check stopped
		err = errors.New(plain(*p))
	}
	if err != nil {
		_ = l.Shutdown(time.Second)
		c := l.GetConfig()
		file := filepath.Join(c.Directory, c.Name+"."+c.Extension)
		if info, serr := os.Stat(file); c.EnableFile && serr == nil && info.Size() == 0 { // a refused log leaves no file
			_ = os.Remove(file)
		}
		return err
	}
	l.SetErrorHandler(func(msg string) { recordInternalError(msg) })
	if p != nil { // a warning the check got past, as an old log it could not remove
		recordInternalError(*p)
	}
	return nil
}

// closeSink closes the session log, its last record the count of records it lost,
// which the heartbeat would otherwise say up to a minute later or never
func closeSink(l *log.Logger, timeout time.Duration) error {
	if l.Dropped() > 0 {
		end := time.Now().Add(timeout) // one wait for both: a stuck disk holds an exit once
		_ = l.Flush(timeout)           // room in the queue for the count
		n := l.Dropped()
		l.LogContext(defaultLog.context("app"), l.Flags()|log.FlagKV, LevelError, 0,
			sessionArgs([]any{"msg", "records dropped", "dropped", n})...)
		timeout = time.Until(end)
	}
	return l.Shutdown(timeout)
}

// LastError is the logger's last internal error, "" with none
func LastError() string {
	if p := lastErr.Load(); p != nil {
		return *p
	}
	return ""
}

// Unsaid is LastError once: "" until another error
func Unsaid() string {
	p := lastErr.Load()
	if p == nil {
		return ""
	}
	if q := said.Swap(p); q != nil && *q == *p {
		return ""
	}
	return *p
}

// The process's own records; a runtime writes through its own handle.
func Info(sub string, args ...any)  { defaultLog.emit(sub, LevelInfo, 0, args) }
func Warn(sub string, args ...any)  { defaultLog.emit(sub, LevelWarn, 0, args) }
func Error(sub string, args ...any) { defaultLog.emit(sub, LevelError, 0, args) }

// On reports whether a record with this sub and level would be written.
// Guard hot call sites with it: the variadic slice is built before the call
// and escapes to the heap.
func (l *Log) On(sub string, level int64) bool {
	s := sink.Load()
	return s != nil && s.Enabled(level) && scopeEnabled(sub) && l.audible(level)
}

func (l *Log) Debug(sub string, args ...any) { l.emit(sub, LevelDebug, 0, args) }
func (l *Log) Info(sub string, args ...any)  { l.emit(sub, LevelInfo, 0, args) }
func (l *Log) Warn(sub string, args ...any)  { l.emit(sub, LevelWarn, 0, args) }
func (l *Log) Error(sub string, args ...any) { l.emit(sub, LevelError, 0, args) }

// Detail emits at the trace level without a stack trace, for per-item taps
// gated by scope rather than by call site. Trace is for call chains.
func (l *Log) Detail(sub string, args ...any) { l.emit(sub, LevelTrace, 0, args) }

// Trace emits a record carrying a stack trace of depth frames, raised by two to
// cover this method and emit, which appear as the innermost trace entries.
func (l *Log) Trace(sub string, level int64, depth int, args ...any) {
	l.emit(sub, level, int64(depth)+2, args)
}

// emit stamps the record with this handle's run and tick and queues it. Scopes
// filter noise, not failures: error and above always emit.
func (l *Log) emit(sub string, level, depth int64, args []any) {
	s := sink.Load()
	if s == nil || !s.Enabled(level) || !l.audible(level) {
		return
	}
	if level < LevelError && !scopeEnabled(sub) {
		return
	}
	s.LogContext(l.context(sub), s.Flags()|log.FlagKV, level, depth, l.args(args)...)
}

// args tags a record with this handle's instance and the process's session.
func (l *Log) args(args []any) []any {
	if l.instance == "" {
		return sessionArgs(args)
	}
	return sessionArgs(append(append(make([]any, 0, len(args)+4), args...), "instance", l.instance))
}

// sessionArgs returns args unchanged for ordinary runs. A commissioned fleet
// session appends its identity to the payload while retaining fields.msg as the
// first key and the logger's existing top-level correlation envelope unchanged.
func sessionArgs(args []any) []any {
	id := sessionID.Load()
	if id == nil {
		return args
	}
	tagged := make([]any, len(args)+2)
	copy(tagged, args)
	tagged[len(args)] = "session_id"
	tagged[len(args)+1] = *id
	return tagged
}

func (l *Log) context(sub string) log.Context {
	run, tick := l.Stamp()
	return log.Context{
		Tag:  sub,
		Vals: [log.ContextSlots]uint64{run, tick},
	}
}

// CrashHook records a panic and flushes before the host restores the terminal.
// Registered with core.SetCrashHook.
func CrashHook(r any, stack []byte) {
	if p := crashFlush.Load(); p != nil {
		(*p)()
	}
	if p := journals.Load(); p != nil {
		for _, j := range *p {
			_ = j.l.Flush(crashFlushTimeout)
		}
	}
	l := sink.Load()
	if l == nil {
		return
	}
	l.LogContext(defaultLog.context("crash"), l.Flags()|log.FlagKV, LevelError, 0, sessionArgs([]any{
		"msg", "panic",
		"panic", fmt.Sprint(r),
		"stack", string(stack),
	})...)
	_ = l.Flush(crashFlushTimeout)
}

// crashFlush runs inside CrashHook before the panic record
var crashFlush atomic.Pointer[func()]

// SetCrashFlush registers a drain callback invoked while the sink is still
// live, so a flight recorder reaches disk ahead of the panic record.
func SetCrashFlush(fn func()) { crashFlush.Store(&fn) }

// recordInternalError holds the logger's last diagnostic, returned as held: the
// session log marks its own by it
func recordInternalError(msg string) *string {
	msg = plain(msg)
	lastErr.Store(&msg)
	return &msg
}

// plain is a diagnostic of log's without the prefixes it writes for its stderr
func plain(msg string) string {
	return strings.TrimPrefix(strings.TrimPrefix(msg, "log: "), "warning - ")
}

// === Journal ===

// JournalFile is one open replay journal. A process holds one per run it journals:
// its own, and each bot seat's it was asked to.
type JournalFile struct {
	l    *log.Logger
	path string
}

// JournalUnavailable says why OpenJournal cannot open a file before one is tried:
// nil once a journal directory is configured.
func JournalUnavailable() error {
	mu.Lock()
	defer mu.Unlock()
	if cfg.JournalDir == "" {
		return errNoJournalDir
	}
	return nil
}

var (
	errNoLogDir     = errors.New("no log directory configured")
	errNoJournalDir = errors.New("no journal directory configured")
)

// OpenJournal opens a dedicated journal file and begins processing.
// Performs disk I/O; startup or operator command only.
func OpenJournal() (*JournalFile, error) {
	mu.Lock()
	defer mu.Unlock()

	if cfg.JournalDir == "" {
		return nil, errNoJournalDir
	}

	// No free-space floor: a replay capture is written while the disk takes it
	name := journalPrefix + time.Now().Format(fileTimeFormat)
	l, p, err := buildLogger(cfg.JournalDir, name, journalLevel, 0, false)
	if err != nil {
		return nil, err
	}
	if err := start(l, cfg.Spawn); err != nil {
		return nil, err
	}

	f := &JournalFile{l: l, path: p}
	var open []*JournalFile
	if cur := journals.Load(); cur != nil {
		open = slices.Clone(*cur)
	}
	open = append(open, f)
	journals.Store(&open)
	var all []*JournalFile
	if cur := written.Load(); cur != nil {
		all = slices.Clone(*cur)
	}
	all = append(all, f)
	written.Store(&all)
	return f, nil
}

// Path is the file this journal writes.
func (f *JournalFile) Path() string { return f.path }

// Dropped is how many records this journal lost, to a full queue or a failed write
func (f *JournalFile) Dropped() uint64 {
	if f == nil {
		return 0
	}
	return f.l.Dropped()
}

// Close drains and closes the file; a second Close does nothing.
func (f *JournalFile) Close() error {
	mu.Lock()
	cur := journals.Load()
	open := false
	if cur != nil {
		left := slices.DeleteFunc(slices.Clone(*cur), func(j *JournalFile) bool { return j == f })
		open = len(left) < len(*cur)
		journals.Store(&left)
	}
	mu.Unlock()

	if !open {
		return nil
	}
	return f.l.Shutdown(journalDrainTimeout)
}

// Write writes one record stamped with l's run and tick: a driven run ticks a
// handle of its own. No level or scope gate: a replay capture is not debug output.
func (f *JournalFile) Write(l *Log, sub string, args ...any) {
	f.l.LogContext(l.context(sub), f.l.Flags()|log.FlagKV, LevelInfo, 0, sessionArgs(args)...)
}

// JournalPaths names every journal file this process opened, open or closed, in the
// order it opened them.
func JournalPaths() []string {
	var paths []string
	if cur := written.Load(); cur != nil {
		for _, f := range *cur {
			paths = append(paths, f.path)
		}
	}
	return paths
}

// JournalLost is how many records the journal at path lost, 0 for one kept whole
func JournalLost(path string) uint64 {
	if cur := written.Load(); cur != nil {
		for _, f := range *cur {
			if f.path == path {
				return f.Dropped()
			}
		}
	}
	return 0
}
