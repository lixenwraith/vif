//go:build !wasm && !novlog

package vlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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
	first, firstPath, err := buildLogger(dir, "alpha", LevelInfo, minDiskFreeMB, false)
	if err != nil {
		t.Fatal(err)
	}
	Configure(Config{Dir: dir, Level: "info", SessionID: "beta"})
	second, secondPath, err := buildLogger(dir, "beta", LevelInfo, minDiskFreeMB, false)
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
	logger, _, err := buildLogger(dir, "vif-log-000102-000000", LevelInfo, minDiskFreeMB, false)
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

// TestALogOrJournalNeverAppendsToAnotherRunsFile: a log or a journal opened within the
// second another was, by this process, closed or still open, or by another process
// at once, writes a file of its own; a commissioned session's log reopens its own.
func TestALogOrJournalNeverAppendsToAnotherRunsFile(t *testing.T) {
	t.Run("journals of one process", func(t *testing.T) {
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
	})
	t.Run("a log started again", func(t *testing.T) { // as a host's next run does
		Configure(Config{Dir: t.TempDir()})
		first, err := Start()
		Shutdown(time.Second)
		if err != nil {
			t.Fatal(err)
		}
		second, err := Start()
		Shutdown(time.Second)
		if err != nil || second == first {
			t.Fatalf("the log started again writes %q (%v), the one before %q", second, err, first)
		}
	})
	t.Run("a commissioned session's own, reopened", func(t *testing.T) {
		Configure(Config{Dir: t.TempDir(), SessionID: "sess1"})
		t.Cleanup(func() { Configure(Config{}) })
		first, err := Start()
		Shutdown(time.Second)
		if err != nil {
			t.Fatal(err)
		}
		second, err := Start()
		Shutdown(time.Second)
		if err != nil || second != first {
			t.Fatalf("the session's log started again writes %q (%v), not its own %q", second, err, first)
		}
	})
	t.Run("two processes at once", func(t *testing.T) {
		dir, at := t.TempDir(), time.Now().Truncate(time.Second).Add(1500*time.Millisecond)
		var outs [2]bytes.Buffer
		var children [2]*exec.Cmd
		for i := range children {
			children[i] = exec.Command(os.Args[0], "-test.run=^TestLogAndJournalTwinChild$")
			children[i].Env = append(os.Environ(), fmt.Sprintf("%s=%d:%s", twinEnv, at.UnixNano(), dir))
			children[i].Stdout = &outs[i]
			if err := children[i].Start(); err != nil {
				t.Fatal(err)
			}
		}
		var paths []string
		for i, child := range children {
			if err := child.Wait(); err != nil {
				t.Fatalf("%v: %s", err, outs[i].String())
			}
			paths = append(paths, strings.Fields(outs[i].String())[:2]...)
		}
		if n := len(filePrefix + fileTimeFormat); filepath.Base(paths[0])[:n] != filepath.Base(paths[2])[:n] {
			t.Skipf("the processes opened in two seconds: %q", paths)
		}
		if distinct := slices.Compact(slices.Sorted(slices.Values(paths))); len(distinct) != len(paths) {
			t.Fatalf("two processes share a file: %q", paths)
		}
	})
}

// twinEnv names when and where TestLogAndJournalTwinChild opens its log and journal.
const twinEnv = "VIF_TEST_LOG_TWIN"

func TestLogAndJournalTwinChild(t *testing.T) {
	at, dir, ok := strings.Cut(os.Getenv(twinEnv), ":")
	if !ok {
		t.Skip("not a child process")
	}
	nanos, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(time.Unix(0, nanos)))
	Configure(Config{Dir: dir})
	logged, err := Start()
	if err != nil {
		t.Fatal(err)
	}
	defer Shutdown(time.Second)
	journal, err := OpenJournal()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(logged, journal.Path())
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

// TestALogThatCannotWriteSaysSo: a log the first check of its disk stops does not
// start and leaves no file, where a journal has no floor, and one it gets past starts;
// a failure mid-run is said once in the player's words and kept for :log until the
// next log; and a log that lost records names how many as it closes.
func TestALogThatCannotWriteSaysSo(t *testing.T) {
	t.Run("under the floor", func(t *testing.T) {
		dir := t.TempDir()
		l, _, err := buildLogger(dir, "vif-log-floor", LevelInfo, minDiskFreeMB, false)
		if err != nil {
			t.Fatal(err)
		}
		c := l.GetConfig()
		c.MinDiskFreeKB = 1 << 40 // more than any disk holds
		if err := l.ApplyConfig(c); err != nil {
			t.Fatal(err)
		}
		if err := start(l, nil); err == nil || !strings.Contains(err.Error(), "disk space low") {
			t.Fatalf("a log under the floor started: %v", err)
		}
		if left, _ := os.ReadDir(dir); len(left) > 0 {
			t.Errorf("a log refused left %s", left[0].Name())
		}
		Configure(Config{Dir: t.TempDir()})
		f, err := OpenJournal()
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if floor := f.l.GetConfig().MinDiskFreeKB; floor != 0 {
			t.Errorf("a journal keeps a floor of %d KB", floor)
		}
	})
	t.Run("its directory gone as it starts", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "logs")
		l, _, err := buildLogger(dir, "vif-log-gone", LevelInfo, minDiskFreeMB, false)
		if err != nil {
			t.Fatal(err)
		}
		gone := func(run func()) { _ = os.RemoveAll(dir); go run() } // before the first check
		if err := start(l, gone); err == nil || !strings.HasPrefix(err.Error(), "failed to check free disk space for ") {
			t.Fatalf("a log whose directory went as it started: %v", err)
		}
	})
	t.Run("an old log it cannot remove", func(t *testing.T) {
		dir := t.TempDir()
		stuck, freed := filepath.Join(dir, "vif-log-000101-000000.jsonl"), filepath.Join(dir, "vif-log-000101-000001.jsonl")
		for _, p := range []string{stuck, freed} {
			if err := os.WriteFile(p, make([]byte, 3<<10), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if out, err := exec.Command("chattr", "+i", stuck).CombinedOutput(); err != nil {
			t.Skipf("no file here can be made immutable: %v %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("chattr", "-i", stuck).Run() })
		l, _, err := buildLogger(dir, "vif-log-past", LevelInfo, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		c := l.GetConfig()
		c.MaxTotalSizeKB, c.MaxSizeKB = 4, 1 // the two old logs over it, freed alone under it
		if err := l.ApplyConfig(c); err != nil {
			t.Fatal(err)
		}
		lastErr.Store(nil)
		defer func() { lastErr.Store(nil); _ = l.Shutdown(time.Second) }()
		if err := start(l, nil); err != nil || !strings.HasPrefix(LastError(), "failed to remove old log file") {
			t.Fatalf("a log whose check freed its space: %v, :log shows %q", err, LastError())
		}
	})
	t.Run("mid-run", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "logs")
		Configure(Config{Dir: dir})
		if _, err := Start(); err != nil {
			t.Fatal(err)
		}
		lastErr.Store(nil)
		defer func() { lastErr.Store(nil); Shutdown(time.Second) }() // said here, not at exit
		if err := errors.Join(os.RemoveAll(dir), os.WriteFile(dir, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		_ = sink.Load().Flush(time.Second) // a check of the path, as the next record's
		first, again := Unsaid(), Unsaid()
		if !strings.Contains(first, "not a directory") || strings.HasPrefix(first, "log: ") || again != "" || LastError() != first {
			t.Fatalf("said %q, then %q; :log shows %q", first, again, LastError())
		}
		Stop()
		for end := time.Now().Add(time.Second); closing.Load() && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
		Configure(Config{Dir: t.TempDir()})
		if _, err := Start(); err != nil || LastError() != "" {
			t.Fatalf("the next log: %v; :log shows %q", err, LastError())
		}
	})
	t.Run("a journal's, across the next log", func(t *testing.T) { // the next log clears its own alone
		jdir := filepath.Join(t.TempDir(), "j")
		Configure(Config{Dir: t.TempDir(), JournalDir: jdir})
		defer Configure(Config{})
		f, err := OpenJournal()
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		lastErr.Store(nil)
		defer func() { lastErr.Store(nil); Shutdown(time.Second) }()
		if err := errors.Join(os.RemoveAll(jdir), os.WriteFile(jdir, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		_ = f.l.Flush(time.Second)
		failed := LastError()
		if _, err := Start(); err != nil || failed == "" || LastError() != failed {
			t.Fatalf("the journal's failure %q; after :log on (%v) :log shows %q", failed, err, LastError())
		}
	})
	t.Run("the closing count", func(t *testing.T) {
		Configure(Config{Dir: t.TempDir(), Level: "info"})
		path, err := Start()
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; sink.Load().Dropped() == 0 && i < 1<<20; i++ {
			Info("app", "msg", "burst", "i", i)
		}
		dropped := sink.Load().Dropped()
		Shutdown(time.Second)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
		var last struct{ Fields map[string]any }
		if err := json.Unmarshal(lines[len(lines)-1], &last); err != nil || dropped == 0 ||
			last.Fields["msg"] != "records dropped" || last.Fields["dropped"] != float64(dropped) {
			t.Fatalf("%d dropped; the last record: %s", dropped, lines[len(lines)-1])
		}
	})
}
