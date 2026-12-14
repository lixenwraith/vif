//go:build !wasm && !novlog

package vlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/log"
)

func TestConfigureKeepsJournalDirectoryIndependent(t *testing.T) {
	Configure(Config{Dir: "logs", JournalDir: "journals"})
	mu.Lock()
	got := cfg
	mu.Unlock()
	if got.Dir != "logs" || got.JournalDir != "journals" {
		t.Fatalf("configured directories = %q, %q", got.Dir, got.JournalDir)
	}

	Configure(Config{Dir: "shared"})
	mu.Lock()
	got = cfg
	mu.Unlock()
	if got.JournalDir != "shared" {
		t.Fatalf("default journal directory = %q, want shared", got.JournalDir)
	}
}

func TestSessionIDTagsEveryApplicationRecord(t *testing.T) {
	dir := t.TempDir()
	Configure(Config{Dir: dir, Level: "info", Scope: "all", SessionID: "abc123"})
	path, err := Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Shutdown(time.Second) })
	if got := filepath.Base(path); got != "abc123.jsonl" {
		t.Fatalf("log filename = %q, want abc123.jsonl", got)
	}
	Info("app", "msg", "session test", "answer", 42)
	if _, err := Default().EmitSet("stat", LevelInfo, 7, 8, func(emit func(args ...any)) {
		emit("msg", "status test", "value", true)
	}); err != nil {
		t.Fatal(err)
	}
	Shutdown(time.Second)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	applicationRecords := 0
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var record struct {
			Sub    string         `json:"sub"`
			Fields map[string]any `json:"fields"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		if record.Sub == "" {
			continue
		}
		applicationRecords++
		if !bytes.Contains(line, []byte(`"fields":{"msg":`)) {
			t.Errorf("fields.msg is not the first payload key: %s", line)
		}
		if got := record.Fields["session_id"]; got != "abc123" {
			t.Errorf("fields.session_id = %#v, want abc123 in %s", got, line)
		}
	}
	if applicationRecords != 2 {
		t.Fatalf("application records = %d, want 2", applicationRecords)
	}
}

func TestSessionIDOmittedWhenUnset(t *testing.T) {
	dir := t.TempDir()
	Configure(Config{Dir: dir, Level: "info", Scope: "all"})
	path, err := Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Shutdown(time.Second) })
	if _, err := time.Parse("vif-log-060102-150405.jsonl", filepath.Base(path)); err != nil {
		t.Fatalf("ordinary log filename = %q: %v", filepath.Base(path), err)
	}
	loggerConfig := sink.Load().GetConfig()
	if loggerConfig.MaxSizeKB != maxSizeMB*1000 ||
		loggerConfig.MaxTotalSizeKB != maxTotalSizeMB*1000 ||
		loggerConfig.MinDiskFreeKB != minDiskFreeMB*1000 ||
		loggerConfig.RetentionPeriodHrs != retentionHrs {
		t.Fatalf("ordinary logger policy changed: %+v", loggerConfig)
	}

	Info("app", "msg", "plain", "answer", 42)
	Shutdown(time.Second)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		var sub string
		if raw := record["sub"]; raw != nil {
			if err := json.Unmarshal(raw, &sub); err != nil {
				t.Fatal(err)
			}
		}
		if sub != "app" {
			continue
		}
		for _, key := range []string{"time", "level", "sub", "run", "tick", "fields"} {
			if _, ok := record[key]; !ok {
				t.Errorf("ordinary record omitted %q: %s", key, line)
			}
		}
		if len(record) != 6 {
			t.Errorf("ordinary record has %d top-level keys, want 6: %s", len(record), line)
		}
		var fields map[string]any
		if err := json.Unmarshal(record["fields"], &fields); err != nil {
			t.Fatal(err)
		}
		if _, ok := fields["session_id"]; ok {
			t.Errorf("ordinary record has fields.session_id: %s", line)
		}
		return
	}
	t.Fatal("ordinary application record not found")
}

func TestCommissionedLoggersRotateOnlyTheirOwnFiles(t *testing.T) {
	dir := t.TempDir()
	Configure(Config{Dir: dir, Level: "info", SessionID: "alpha"})
	first, firstPath, err := buildLogger(dir, "alpha", "info", false)
	if err != nil {
		t.Fatal(err)
	}
	Configure(Config{Dir: dir, Level: "info", SessionID: "beta"})
	second, secondPath, err := buildLogger(dir, "beta", "info", false)
	if err != nil {
		t.Fatal(err)
	}

	for _, logger := range []*log.Logger{first, second} {
		loggerConfig := logger.GetConfig()
		if loggerConfig.MaxSizeKB != commissionedMaxSizeMB*1000 ||
			loggerConfig.MaxTotalSizeKB != 0 || loggerConfig.MinDiskFreeKB != 0 ||
			loggerConfig.RetentionPeriodHrs != 0 {
			t.Fatalf("commissioned logger policy = %+v", loggerConfig)
		}
		loggerConfig.MaxSizeKB = 1
		loggerConfig.HeartbeatLevel = 0
		if err := logger.ApplyConfig(loggerConfig); err != nil {
			t.Fatal(err)
		}
		if err := logger.Start(); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = second.Shutdown(time.Second)
		_ = first.Shutdown(time.Second)
	})

	first.Info("alpha baseline")
	second.Info("beta baseline")
	if err := first.Flush(time.Second); err != nil {
		t.Fatal(err)
	}
	if err := second.Flush(time.Second); err != nil {
		t.Fatal(err)
	}
	betaBefore, err := os.ReadFile(secondPath)
	if err != nil {
		t.Fatal(err)
	}

	first.Info(strings.Repeat("a", 2000))
	if err := first.Flush(time.Second); err != nil {
		t.Fatal(err)
	}
	betaAfter, err := os.ReadFile(secondPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(betaAfter, betaBefore) {
		t.Fatal("alpha rotation changed beta's active file")
	}
	alphaBefore, err := os.ReadFile(firstPath)
	if err != nil {
		t.Fatal(err)
	}

	second.Info(strings.Repeat("b", 2000))
	if err := second.Flush(time.Second); err != nil {
		t.Fatal(err)
	}
	alphaAfter, err := os.ReadFile(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(alphaAfter, alphaBefore) {
		t.Fatal("beta rotation changed alpha's active file")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	archives := map[string]bool{"alpha": false, "beta": false}
	for _, entry := range entries {
		for id := range archives {
			if strings.HasPrefix(entry.Name(), id+"_") && strings.HasSuffix(entry.Name(), ".jsonl") {
				archives[id] = true
			}
		}
	}
	for id, found := range archives {
		if !found {
			t.Errorf("%s did not rotate its own file", id)
		}
	}
}

// TestPruningTakesOnlyVifsOwnFiles: a run's cleanup removes earlier runs' files and
// leaves what other programs keep in the directory a player named
func TestPruningTakesOnlyVifsOwnFiles(t *testing.T) {
	dir := t.TempDir()
	Configure(Config{Dir: dir, Level: "info"})
	earlier, theirs := filepath.Join(dir, "vif-log-000101-000000.jsonl"), filepath.Join(dir, "notes.jsonl")
	old := time.Now().Add(-time.Hour)
	for _, path := range []string{earlier, theirs} {
		if err := os.WriteFile(path, bytes.Repeat([]byte("x"), 8000), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	logger, _, err := buildLogger(dir, "vif-log-000102-000000", "info", false)
	if err != nil {
		t.Fatal(err)
	}
	loggerConfig := logger.GetConfig()
	loggerConfig.MaxSizeKB, loggerConfig.MaxTotalSizeKB, loggerConfig.HeartbeatLevel = 1, 4, 0
	if err := logger.ApplyConfig(loggerConfig); err != nil {
		t.Fatal(err)
	}
	if err := logger.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logger.Shutdown(time.Second) })
	logger.Info("run")
	if err := logger.Flush(time.Second); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(earlier); errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	if _, err := os.Stat(earlier); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an earlier run's log past the total stayed: %v", err)
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Errorf("another program's file in the directory: %v", err)
	}
}

// TestAHandleWritesItsOwnStampAndTagAndMutedOnlyItsFailures: runtimes sharing a
// process are told apart by their records, and a muted one, a replay copy restating
// ticks already logged, still reports what failed.
func TestAHandleWritesItsOwnStampAndTagAndMutedOnlyItsFailures(t *testing.T) {
	Configure(Config{Dir: t.TempDir(), Level: "info", Scope: "all"})
	path, err := Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Shutdown(time.Second) })
	seat, copied := NewLog("seat 1"), NewLog("")
	seat.SetRun(2)
	seat.SetTick(30)
	copied.Mute(true)
	seat.Info("app", "msg", "seated")
	copied.Info("app", "msg", "restated")
	copied.Error("app", "msg", "failed")
	Shutdown(time.Second)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var r struct {
			Run, Tick uint64
			Fields    map[string]any
		}
		if len(line) == 0 || json.Unmarshal(line, &r) != nil || r.Fields["msg"] == nil {
			continue
		}
		got = append(got, fmt.Sprintf("%v %d/%d %v", r.Fields["msg"], r.Run, r.Tick, r.Fields["instance"]))
	}
	if want := []string{"seated 2/30 seat 1", "failed 0/0 <nil>"}; !slices.Equal(got, want) {
		t.Fatalf("records = %q, want %q", got, want)
	}
}

// TestAJournalNeverAppendsToTheOneBeforeIt: a journal opened within the second
// another was, closed or still open, writes a file of its own.
func TestAJournalNeverAppendsToTheOneBeforeIt(t *testing.T) {
	Configure(Config{Dir: t.TempDir(), JournalDir: t.TempDir()})
	first, err := OpenJournal()
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := OpenJournal()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	third, err := OpenJournal()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = third.Close() })
	paths := []string{first.Path(), second.Path(), third.Path()}
	if distinct := slices.Compact(slices.Sorted(slices.Values(paths))); len(distinct) != len(paths) {
		t.Fatalf("journals share a file: %q", paths)
	}
	if got := JournalPaths(); len(got) < len(paths) || !slices.Equal(got[len(got)-len(paths):], paths) {
		t.Fatalf("JournalPaths = %q, want it to end with %q", got, paths)
	}
}

// TestJournalRecordsCarryTheHandlesStamp: a driven run ticks a handle of its own,
// so a journal record's envelope names that handle's run and tick, not the process
// default's, which such a run never advances.
func TestJournalRecordsCarryTheHandlesStamp(t *testing.T) {
	dir := t.TempDir()
	Configure(Config{Dir: dir, JournalDir: dir, Level: "info", Scope: "all"})
	f, err := OpenJournal()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	l := NewLog("")
	l.SetRun(3)
	l.SetTick(7)
	f.Write(l, "journal", "jseq", 1)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	path := f.Path()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if !bytes.Contains(line, []byte(`"sub":"journal"`)) {
			continue
		}
		var record struct {
			Run  uint64 `json:"run"`
			Tick uint64 `json:"tick"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		if record.Run != 3 || record.Tick != 7 {
			t.Fatalf("journal envelope stamped run %d tick %d, want 3 and 7: %s", record.Run, record.Tick, line)
		}
		return
	}
	t.Fatal("journal record not found")
}

// TestAThresholdIsALevelARecordCarries: SetLevelName, which :log level calls, takes the
// five record levels in any case and refuses the logger's heartbeat levels and an
// unknown word, keeping the threshold it had.
func TestAThresholdIsALevelARecordCarries(t *testing.T) {
	was := level.Load()
	t.Cleanup(func() { SetLevel(was) })
	for _, tt := range []struct {
		word    string
		want    int64
		refused bool
	}{{"trace", LevelTrace, false}, {"Debug", LevelDebug, false}, {"INFO", LevelInfo, false},
		{"warn", LevelWarn, false}, {"error", LevelError, false}, {"sys", LevelWarn, true},
		{"proc", LevelWarn, true}, {"bogus", LevelWarn, true}} {
		SetLevel(LevelWarn)
		if err := SetLevelName(tt.word); (err != nil) != tt.refused || level.Load() != tt.want {
			t.Errorf("SetLevelName(%q) = %v, threshold %s", tt.word, err, LevelName())
		}
	}
}
