package vlog

import (
	"fmt"
	"strings"
)

// Scope is a record category, orthogonal to level. Resolved from the record's
// sub tag, so call sites stay unchanged. Unmapped subs fall into ScopeTap,
// keeping ad-hoc debugging taps visible by default. The names and the parser
// are shared with the build that carries no logger, so a spec fails the same way.
type Scope uint32

const (
	ScopeApp Scope = 1 << iota
	ScopeFSM
	ScopeEvent
	ScopeDispatch
	ScopePush
	ScopeInput
	ScopeStat
	ScopeRec
	ScopeLock
	ScopeNet
	ScopeSession
	ScopeConverge
	ScopeJournal
	ScopeDomain
	ScopeTap
)

const (
	ScopeNone Scope = 0
	ScopeAll        = ScopeApp | ScopeFSM | ScopeEvent | ScopeDispatch | ScopePush |
		ScopeInput | ScopeStat | ScopeRec | ScopeLock | ScopeNet | ScopeSession |
		ScopeConverge | ScopeJournal | ScopeDomain | ScopeTap
)

// scopeDef is the canonical name table; short letters are unique
var scopeDef = []struct {
	scope Scope
	long  string
	short byte
}{
	{ScopeApp, "app", 'a'},
	{ScopeFSM, "fsm", 'f'},
	{ScopeEvent, "event", 'e'},
	{ScopeDispatch, "dispatch", 'd'},
	{ScopePush, "push", 'p'},
	{ScopeInput, "input", 'i'},
	{ScopeStat, "stat", 's'},
	{ScopeRec, "rec", 'r'},
	{ScopeLock, "lock", 'l'},
	{ScopeNet, "net", 'n'},
	{ScopeSession, "session", 'm'},
	{ScopeConverge, "converge", 'c'},
	{ScopeJournal, "journal", 'j'},
	{ScopeDomain, "domain", 'o'},
	{ScopeTap, "tap", 't'},
}

// ScopeString renders a mask as a canonical '+'-joined spec
func ScopeString(s Scope) string {
	switch s {
	case ScopeAll:
		return "all"
	case ScopeNone:
		return "none"
	}
	names := make([]string, 0, len(scopeDef))
	for _, d := range scopeDef {
		if s&d.scope != 0 {
			names = append(names, d.long)
		}
	}
	return strings.Join(names, "+")
}

// ParseScopes resolves a spec against cur. A leading '+' or '-' adjusts cur,
// otherwise the spec replaces it. Tokens split on '+', ',' or space; each is
// a long name, "all"/"none", or a run of short letters ("afs").
func ParseScopes(spec string, cur Scope) (Scope, error) {
	spec = strings.ToLower(strings.TrimSpace(spec))
	if spec == "" {
		return cur, fmt.Errorf("empty scope spec")
	}

	mode := byte('=')
	if spec[0] == '+' || spec[0] == '-' {
		mode, spec = spec[0], spec[1:]
	}

	var set Scope
	fields := strings.FieldsFunc(spec, func(r rune) bool {
		return r == '+' || r == ',' || r == ' '
	})
	if len(fields) == 0 {
		return cur, fmt.Errorf("empty scope spec")
	}
	for _, tok := range fields {
		s, err := parseScopeToken(tok)
		if err != nil {
			return cur, err
		}
		set |= s
	}

	switch mode {
	case '+':
		return cur | set, nil
	case '-':
		return cur &^ set, nil
	}
	return set, nil
}

// parseScopeToken resolves one token to a mask
func parseScopeToken(tok string) (Scope, error) {
	switch tok {
	case "all":
		return ScopeAll, nil
	case "none", "off":
		return ScopeNone, nil
	}
	for _, d := range scopeDef {
		if tok == d.long {
			return d.scope, nil
		}
	}
	var s Scope
	for i := range len(tok) {
		found := false
		for _, d := range scopeDef {
			if tok[i] == d.short {
				s |= d.scope
				found = true
				break
			}
		}
		if !found {
			return 0, fmt.Errorf("unknown scope %q", tok)
		}
	}
	return s, nil
}

// ParseLevel reads a threshold by the name of a level a record carries, alike in
// every build as a scope is. The logger's heartbeat levels (proc, disk, sys) sit
// above error and name its own records alone: as a threshold, one silences the run's.
func ParseLevel(name string) (int64, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "trace":
		return LevelTrace, nil
	case "debug":
		return LevelDebug, nil
	case "info":
		return LevelInfo, nil
	case "warn":
		return LevelWarn, nil
	case "error":
		return LevelError, nil
	}
	return 0, fmt.Errorf("unknown log level %q: trace, debug, info, warn or error", name)
}
