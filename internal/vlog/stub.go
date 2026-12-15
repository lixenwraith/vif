//go:build wasm || novlog

// Package vlog is the process's log facade. This build carries no logger: every
// entry point is a no-op but Configure, which keeps the log directory a capture
// lands in; a start, file write or level change reports ErrDisabled, a level or scope
// spec parses as in the logging build but selects nothing, and lixenwraith/log is
// not linked.
package vlog

import (
	"errors"
	"runtime"
	"sync/atomic"
	"time"
)

// Linked reports whether this build carries the logger; this one does not
const Linked = false

// Level constants mirrored from log for call-site brevity
const (
	LevelTrace int64 = -8
	LevelDebug int64 = -4
	LevelInfo  int64 = 0
	LevelWarn  int64 = 4
	LevelError int64 = 8
)

// ErrDisabled reports that this build carries no logger, as a player reads it: a
// browser has no files to write, and a novlog build leaves the logger out
var ErrDisabled = func() error {
	if runtime.GOOS == "js" {
		return errors.New("logging unavailable in a browser")
	}
	return errors.New("logging unavailable in this build")
}()

// Config mirrors the real build's setup struct
type Config struct {
	Spawn      func(func())
	Dir        string
	JournalDir string
	Level      string
	Scope      string
	SessionID  string
	Console    bool
}

func Start() (string, error)    { return "", ErrDisabled }
func Stop()                     {}
func Enabled() bool             { return false }
func Path() string              { return "" }
func LevelName() string         { return "OFF" }
func SetLevelName(string) error { return ErrDisabled }
func LastError() string         { return "" }
func Unsaid() string            { return "" }
func Info(string, ...any)       {}
func Warn(string, ...any)       {}
func Error(string, ...any)      {}
func SetLevel(int64)            {}
func CrashHook(any, []byte)     {}
func Shutdown(time.Duration)    {}

// dir is the log directory Configure was given
var dir atomic.Pointer[string]

func Configure(c Config) { dir.Store(&c.Dir) }

func Dir() string {
	if p := dir.Load(); p != nil {
		return *p
	}
	return ""
}

// JournalFile mirrors the real build's open journal; none is ever opened.
type JournalFile struct{}

func OpenJournal() (*JournalFile, error)        { return nil, ErrDisabled }
func JournalUnavailable() error                 { return ErrDisabled }
func (*JournalFile) Path() string               { return "" }
func (*JournalFile) Dropped() uint64            { return 0 }
func (*JournalFile) Close() error               { return nil }
func (*JournalFile) Write(*Log, string, ...any) {}
func JournalPaths() []string                    { return nil }
func JournalLost(string) uint64                 { return 0 }

func ScopeOf(string) Scope { return ScopeTap }
func Scopes() Scope        { return ScopeNone }
func SetScopes(Scope)      {}
func SetCrashFlush(func()) {}

func Dump(uint64, uint64, func(func(string, ...any))) (string, error) {
	return "", ErrDisabled
}

func (*Log) On(string, int64) bool            { return false }
func (*Log) Debug(string, ...any)             {}
func (*Log) Info(string, ...any)              {}
func (*Log) Warn(string, ...any)              {}
func (*Log) Error(string, ...any)             {}
func (*Log) Detail(string, ...any)            {}
func (*Log) Trace(string, int64, int, ...any) {}
func (*Log) EmitSet(string, int64, uint64, uint64, func(func(...any))) (string, error) {
	return "", ErrDisabled
}
