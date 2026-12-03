package app

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/journal"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/snapshot"
)

type scriptResult struct {
	stats journal.ScriptStats
	err   error
}

// TestAScriptCannotHoldItsOwnRun: a script's :pause would stand for good, since its
// driven loop takes no step while the run is held, so the request is refused and
// the timeline plays on.
func TestAScriptCannotHoldItsOwnRun(t *testing.T) {
	t.Parallel()
	script, err := journal.ParseScript([]byte(`
schema = 1
ticks = 4
[[action]]
tick = 1
event = "GameHoldRequest"
payload = "paused = true"
`))
	if err != nil {
		t.Fatalf("script: %v", err)
	}
	a, err := NewHeadless(Config{
		Mode: ModeHeadless, Resources: resource.Options{Embedded: true}, Seed: 0x5C72, Width: 80, Height: 24,
	})
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	defer a.Close()
	driver, err := journal.NewScriptDriver(scriptTarget{a: a}, script)
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	if err := driver.RunAll(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if a.Context().TimeCtl.Held() {
		t.Fatal("a script held its own run")
	}
}

func TestAuthoredScriptUsesTheHeadlessInjectionAndJournalPath(t *testing.T) {
	t.Parallel()
	script, err := journal.ParseScript([]byte(`
schema = 1
ticks = 1
[[action]]
tick = 0
event = "ScreenResize"
payload = "width = 100\nheight = 30"
`))
	if err != nil {
		t.Fatalf("script: %v", err)
	}

	capture := journal.NewCapture()
	a, err := NewHeadless(Config{
		Mode: ModeHeadless, Resources: resource.Options{Embedded: true}, Seed: 0x5C71,
		Width: 80, Height: 24, Journal: true, JournalSink: capture,
	})
	if err != nil {
		t.Fatalf("headless: %v", err)
	}
	defer a.Close()

	driver, err := journal.NewScriptDriver(scriptTarget{a: a}, script)
	if err != nil {
		t.Fatalf("driver: %v", err)
	}
	if err := driver.RunAll(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if a.Context().Width != 100 || a.Context().Height != 30 {
		t.Fatalf("context = %dx%d, want scripted 100x30", a.Context().Width, a.Context().Height)
	}

	records := capture.Records()
	if len(records) != 1 {
		t.Fatalf("journal records = %d, want the one scripted event", len(records))
	}
	if got := records[0]; got.Type != event.EventScreenResize || got.Origin != event.OriginDebug ||
		got.Domain != core.DomainPlayer || got.Tick != 0 {
		t.Fatalf("scripted record = %+v", got)
	}
}

// TestAScriptNamingNoSizePlaysABotsScreen: a script that names no width and height
// plays a bot's screen, which its journal's anchor records.
func TestAScriptNamingNoSizePlaysABotsScreen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "unsized.toml")
	if err := os.WriteFile(path, []byte("schema = 1\nticks = 1\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	capture := journal.NewCapture()
	if _, err := RunScript(Config{Resources: resource.Options{Embedded: true}, Seed: 0x5C71,
		Journal: true, JournalSink: capture}, Host{}, path); err != nil {
		t.Fatalf("script: %v", err)
	}
	anchors := capture.Anchors()
	if len(anchors) == 0 || anchors[0].Width != BotWidth || anchors[0].Height != BotHeight {
		t.Fatalf("anchors = %+v, want one of a bot's %dx%d", anchors, BotWidth, BotHeight)
	}
}

// TestScriptPacingSelectsTheWallRate covers the whole pacing policy: the default
// is a property of the run rather than of the flags, and -speed overrides it.
func TestScriptPacingSelectsTheWallRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		cfg     Config
		paced   bool
		wantErr bool
	}{
		{"solo runs flat out", Config{}, false, false},
		{"a session is paced from tick zero", Config{Membership: Membership{HostAddress: ":0"}}, true, false},
		{"a joining session is paced too", Config{Membership: Membership{JoinAddress: "h:1"}}, true, false},
		{"an explicit rate paces a solo run", Config{TimeScaleSpec: "2"}, true, false},
		{"max removes pacing", Config{TimeScaleSpec: ScriptPaceMax}, false, false},
		{"an unknown token is refused", Config{TimeScaleSpec: "3/7"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paced, err := scriptPacing(tc.cfg)
			if (err != nil) != tc.wantErr {
				t.Fatalf("scriptPacing error = %v, want error %t", err, tc.wantErr)
			}
			if err == nil && paced != tc.paced {
				t.Fatalf("scriptPacing paced = %t, want %t", paced, tc.paced)
			}
		})
	}

	// A script that outran its peers would produce epochs faster than the barrier
	// delivers them, so the one combination that cannot mean anything is refused.
	unpacedSession := runConfig{Config: Config{
		Mode: ModeHeadless, Width: BotWidth, Height: BotHeight,
		Membership: Membership{HostAddress: ":0"}, TimeScaleSpec: ScriptPaceMax,
	}, wiring: wiring{scriptedSession: true}}
	if err := unpacedSession.Validate(); err == nil {
		t.Fatal("-speed max was accepted for a session")
	}
	// The same rate on a driven run that is not a script is still meaningless.
	harness := runConfig{Config: Config{Mode: ModeHeadless, Width: BotWidth, Height: BotHeight, TimeScaleSpec: "2"}}
	if err := harness.Validate(); err == nil {
		t.Fatal("a manual-clock harness accepted a simulation rate")
	}
}

// TestAPacedScriptSpendsItsWallBudget asserts the pacing is real: a solo script
// asked for real time takes at least the wall time its ticks describe, and the
// same script left at the default finishes far inside it.
func TestAPacedScriptSpendsItsWallBudget(t *testing.T) {
	t.Parallel()
	// Long enough that the budget dominates. Both runs pay the same construction —
	// a world, a corpus, a system set — and under a loaded machine that cost varies
	// by more than a handful of ticks are worth, so a shorter script compares
	// scheduling noise rather than pacing.
	const ticks = 40
	path := filepath.Join(t.TempDir(), "paced.toml")
	body := fmt.Sprintf("schema = 1\nticks = %d\nwidth = 80\nheight = 24\n", ticks)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	base := Config{Resources: resource.Options{Embedded: true}, Seed: 0x5C71}

	paced := base
	paced.TimeScaleSpec = "1"
	start := time.Now() // [wall] the property under test
	if _, err := RunScript(paced, Host{}, path); err != nil {
		t.Fatalf("paced script: %v", err)
	}
	elapsed := time.Since(start)
	// One tick short of the budget: the last tick of a run is not waited out.
	if want := (ticks - 1) * parameter.GameUpdateInterval; elapsed < want {
		t.Fatalf("a real-time script of %d ticks took %s, want at least %s", ticks, elapsed, want)
	}

	start = time.Now()
	if _, err := RunScript(base, Host{}, path); err != nil {
		t.Fatalf("unpaced script: %v", err)
	}
	if unpaced := time.Since(start); unpaced >= elapsed {
		t.Fatalf("an unpaced script took %s against a real-time %s", unpaced, elapsed)
	}
}

// TestPresentedScriptModeIsWiredForATerminal pins the mode's shape rather than its
// output: a presented script simulates exactly what the headless one does, so it
// must take its geometry from the script and its clock from the driver, and only
// the terminal and the renderer may differ. Without a usable terminal it must refuse
// cleanly rather than panic; TERM=dumb is refused before /dev/tty is ever opened.
func TestPresentedScriptModeIsWiredForATerminal(t *testing.T) {
	t.Setenv("TERM", "dumb")
	if !ModeScript.Presents() {
		t.Fatal("a presented script builds no renderer")
	}
	if !ModeScript.Driven() {
		t.Fatal("a presented script runs a scheduler goroutine beside its driver")
	}
	if ModeScript.OwnsGeometry() || ModeScript.OwnsInput() {
		t.Fatal("a presented script takes geometry or input from the terminal")
	}

	path := filepath.Join(t.TempDir(), "watch.toml")
	if err := os.WriteFile(path, []byte("schema = 1\nticks = 1\nwidth = 80\nheight = 24\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	_, err := RunScript(Config{
		Mode: ModeScript, Resources: resource.Options{Embedded: true}, Seed: 0x5C71,
	}, Host{}, path)
	if err == nil {
		t.Fatal("a presented script ran without a usable terminal")
	}
}

// TestAWatchedRunRecordsTheMusicItWasAskedFor: a watched bot's run starts the
// recording -mw asks for as a played run does, its engine running on no device, and
// a run with no audio service refuses the asking where it would record nothing.
func TestAWatchedRunRecordsTheMusicItWasAskedFor(t *testing.T) {
	// Not parallel: a presented run is built on a presentation of its own.
	if !ModeScript.Audio() {
		t.Skip("this build has no audio")
	}
	dir, built := t.TempDir(), errors.New("built")
	run := runConfig{Config: Config{Mode: ModeScript, AudioBackend: "null", MusicWAV: dir, Seed: fixtureSeed,
		Resources: resource.Options{Embedded: true}}, host: Host{Presentation: &framePresentation{w: 120, h: 40}}}
	if _, err := drive(run, "bot", "watched", nil, nil, func(*App) (pacedSource, error) { return nil, built }); !errors.Is(err, built) {
		t.Fatal(err)
	}
	if kept, _ := filepath.Glob(filepath.Join(dir, "vif-mus-*.wav")); len(kept) != 1 {
		t.Fatalf("a watched run asked to record its music kept %v, want one recording", kept)
	}
	run.Mode, run.AudioBackend = ModeHeadless, ""
	if err := run.Validate(); err == nil || !strings.Contains(err.Error(), "music recording") {
		t.Fatalf("a headless run asked to record its music was answered %v, want the recording refused", err)
	}
}

func TestRunScriptPairsHeadlessNetworkInstances(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	writeScript := func(name, motion string) string {
		path := filepath.Join(t.TempDir(), name)
		body := fmt.Sprintf("schema = 1\nticks = 3\nwidth = 80\nheight = 24\n[[action]]\ntick = 0\nintent = %q\n", motion)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return path
	}
	host, guest := runScriptPair(t,
		Config{Resources: resource.Options{Embedded: true}, Seed: 0x5C71}, writeScript("host.toml", "motion_right"),
		Config{Resources: resource.Options{Embedded: true}}, writeScript("guest.toml", "motion_left"))
	if guest.Executed != 1 || guest.Ticks != 3 {
		t.Fatalf("guest stats = %+v", guest)
	}
	if host.Executed != 1 || host.Ticks != 3 {
		t.Fatalf("host stats = %+v", host)
	}
}

// runScriptPair runs host as a two-participant session on a loopback socket and
// guest joined to it, as -script with -host and -join do, and returns their stats.
func runScriptPair(t *testing.T, host Config, hostPath string, guest Config, guestPath string) (h, g journal.ScriptStats) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve address: %v", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("release address: %v", err)
	}

	hostResult := make(chan scriptResult, 1)
	host.Membership.HostAddress, host.Membership.Participants = address, 2
	go func() {
		stats, err := RunScript(host, Host{}, hostPath)
		hostResult <- scriptResult{stats: stats, err: err}
	}()

	guest.Membership.JoinAddress = address
	for deadline := time.Now().Add(socketWait); ; time.Sleep(10 * time.Millisecond) {
		g, err = RunScript(guest, Host{}, guestPath)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.ECONNREFUSED) || time.Now().After(deadline) {
			t.Fatalf("guest script: %v", err)
		}
	}

	select {
	case result := <-hostResult:
		if result.err != nil {
			t.Fatalf("host script: %v", result.err)
		}
		return result.stats, g
	case <-time.After(socketWait):
		t.Fatal("host script did not finish")
	}
	return h, g
}

// The cross-process gate: the 500-tick continuation proof with the two halves in
// different processes, which is what a join actually is. The capture becomes bytes on
// a disk, so nothing survives by sharing a pointer; the two processes start at
// different wall times, so a simulation reading the pacing clock would diverge (D-21).
// The child is a second copy of this test binary, which is the whole point.
const (
	crossProcessRoleEnv = "VIF_CROSS_ROLE"
	crossProcessDirEnv  = "VIF_CROSS_DIR"
	crossProcessSeedEnv = "VIF_CROSS_SEED"

	// crossProcessSeed is one seed, because each run costs two processes. The
	// in-process gate covers the seed sweep.
	crossProcessSeed = 0x5A4E

	// crossProcessWarmTicks puts species, a gold sequence and the escalation FSM in
	// the world before anything is captured, so the continuation draws the shared
	// streams rather than idling.
	crossProcessWarmTicks = 400

	// crossProcessContinueTicks is the gate itself.
	crossProcessContinueTicks = 500

	// crossProcessWidth is the 117-column viewport the gate has always measured, which
	// fixes the world the one seed builds.
	crossProcessWidth = 117 + parameter.LeftMargin

	// crossProcessEpochShift moves one receiver's simulation epoch by a span that is no
	// whole number of ticks, so neither an instant nor its phase could read alike.
	crossProcessEpochShift = 37*time.Hour + 17*time.Millisecond

	captureFile   = "capture.json"
	originSurface = "origin.surface"
	joinerSurface = "joiner.surface"
	epochSurface  = "epoch.surface"
)

// TestCaptureContinuesInAnotherProcess is the gate.
func TestCaptureContinuesInAnotherProcess(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	if os.Getenv(crossProcessRoleEnv) != "" {
		t.Skip("child process")
	}
	dir := t.TempDir()

	// The origin runs first and writes both the capture and its own continuation.
	runCrossProcessChild(t, "origin", dir)
	// The receiver starts later, by a wall interval the origin never saw, and paces
	// its own ticks in bursts. Neither can reach the simulation, which is the claim.
	runCrossProcessChild(t, "joiner", dir)

	origin := readSurface(t, filepath.Join(dir, originSurface))
	joiner := readSurface(t, filepath.Join(dir, joinerSurface))
	if len(origin) == 0 {
		t.Fatal("the origin process wrote an empty surface")
	}
	if idx, lx, ly, differs := snapshot.FirstDiff(origin, joiner); differs {
		t.Fatalf("the two processes disagree %d ticks after the install, at line %d\n"+
			"  origin: %s\n  joiner: %s\n%s",
			crossProcessContinueTicks, idx, lx, ly,
			strings.Join(snapshot.Diff(origin, joiner, 8), "\n"))
	}

	info, err := os.Stat(filepath.Join(dir, captureFile))
	if err != nil {
		t.Fatalf("capture file: %v", err)
	}
	t.Logf("capture %d bytes carried %d ticks of identical evolution across two processes",
		info.Size(), crossProcessContinueTicks)
}

// TestSimulationEpochIsNotSessionIdentity: a receiver whose simulation epoch is
// shifted installs the gate's capture and reproduces the sender's continuation
// exactly. No shared state stores an instant: the cursor clocks a capture carries
// are ages, and the origin's world runs all three across the install.
func TestSimulationEpochIsNotSessionIdentity(t *testing.T) {
	// Not parallel: this drives a real socket against wall-clock deadlines.
	if os.Getenv(crossProcessRoleEnv) != "" {
		t.Skip("child process")
	}
	dir := t.TempDir()
	runCrossProcessChild(t, "origin", dir)
	runCrossProcessChild(t, "epoch", dir)

	origin := readSurface(t, filepath.Join(dir, originSurface))
	shifted := readSurface(t, filepath.Join(dir, epochSurface))
	if idx, lx, ly, differs := snapshot.FirstDiff(origin, shifted); differs {
		t.Fatalf("a receiver on an epoch shifted %v diverged %d ticks after the install, at line %d\n"+
			"  origin:  %s\n  shifted: %s\n%s\n"+
			"the shield's drain, the ember's decay and the Wraith's wait travel as ages "+
			"(Shield.DrainElapsed, Heat.EmberElapsed, Wraith.Waited), so another reader of "+
			"the epoch has entered the shared world",
			crossProcessEpochShift, crossProcessContinueTicks, idx, lx, ly,
			strings.Join(snapshot.Diff(origin, shifted, 8), "\n"))
	}
}

// TestCrossProcessChild is the child. It does nothing unless the parent asks.
func TestCrossProcessChild(t *testing.T) {
	role := os.Getenv(crossProcessRoleEnv)
	if role == "" {
		t.Skip("not a child process")
	}
	dir := os.Getenv(crossProcessDirEnv)
	seed, err := strconv.ParseUint(os.Getenv(crossProcessSeedEnv), 0, 64)
	if err != nil {
		t.Fatalf("child seed: %v", err)
	}

	switch role {
	case "origin":
		crossProcessOrigin(t, dir, seed)
	case "joiner":
		crossProcessReceiver(t, dir, seed, joinerSurface)
	case "epoch":
		engine.SimEpoch = engine.SimEpoch.Add(crossProcessEpochShift)
		engine.ManualEpoch = engine.SimEpoch
		crossProcessReceiver(t, dir, seed, epochSurface)
	default:
		t.Fatalf("unknown child role %q", role)
	}
}

// crossProcessOrigin warms a world, writes the capture, and writes what its own
// continuation of that world comes to.
func crossProcessOrigin(t *testing.T, dir string, seed uint64) {
	a := mustHeadless(t, seed, crossProcessWidth, 40)
	defer a.Close()
	tickUntilCursor(t, a)
	a.Tick(crossProcessWarmTicks)

	// A capture carries no player state by design (D-2, D-6), so a crossing produced
	// by one instance's own drains would move the shared FSM there and nowhere else.
	// Both sides stop the same producers; what is being compared is the shared
	// simulation's own evolution.
	quiescePlayerDomain(t, a)
	spawnSharedSpecies(t, a)
	spawnCrossProcessQuasar(t, a)
	armCrossProcessClocks(t, a)

	cap, err := a.CaptureShared()
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	body, err := snapshot.EncodeCapture(cap)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, captureFile), body, 0o600); err != nil {
		t.Fatalf("write capture: %v", err)
	}

	var swarms, quasars int
	a.World().RunSafe(func() {
		swarms = a.World().Components.Swarm.CountEntities()
		quasars = a.World().Components.Quasar.CountEntities()
	})
	if swarms == 0 || quasars == 0 {
		t.Fatalf("captured world holds %d swarms and %d quasars; the continuation would "+
			"not carry the shared species this gate puts in it", swarms, quasars)
	}
	t.Logf("captured at tick %d with %d swarms and %d quasars, %d bytes",
		cap.Header.Tick, swarms, quasars, len(body))

	a.Tick(crossProcessContinueTicks)
	writeSurface(t, filepath.Join(dir, originSurface), crossProcessSurface(a))
}

// crossProcessReceiver builds its own world, drives it to a different tick, then
// installs the capture and continues.
func crossProcessReceiver(t *testing.T, dir string, seed uint64, out string) {
	a := mustHeadless(t, seed, crossProcessWidth, 40)
	defer a.Close()
	tickUntilCursor(t, a)

	// A different tick, so an install that wrote nothing could not pass, and a
	// different wall pacing, so a simulation that read the pacing clock could not.
	a.Tick(90)
	quiescePlayerDomain(t, a)

	body, err := os.ReadFile(filepath.Join(dir, captureFile))
	if err != nil {
		t.Fatalf("read capture: %v", err)
	}
	cap, err := snapshot.DecodeCapture(body)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	// The join's own path: staged into a second world, then swapped in.
	staged, err := a.StageShared(cap)
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if err := staged.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Bursts with real pauses between them. The origin ran its five hundred ticks
	// in one go, in another process, at another wall instant; if any of that could
	// reach the simulation the two surfaces would not match.
	const burst = 50
	for range crossProcessContinueTicks / burst {
		a.Tick(burst)
		time.Sleep(2 * time.Millisecond) // [wall] deliberate pacing noise
	}
	writeSurface(t, filepath.Join(dir, out), crossProcessSurface(a))
}

// crossProcessSurface is the shared surface and each cursor's clocks. Outside a
// session one owner holds a cursor on both sides of the install, so the clocks the
// shared surface leaves to their owners compare as well.
func crossProcessSurface(a *App) []string {
	lines := a.SnapshotShared()
	a.World().RunSafe(func() {
		w := a.World()
		for slot := range parameter.MaxPlayers {
			e := w.Resources.Player.Slot(uint8(slot))
			if e == 0 {
				continue
			}
			args := []any{"slot", slot}
			if en, ok := w.Components.Energy.GetComponent(e); ok {
				args = append(args, "energy", en.Current)
			}
			if sh, ok := w.Components.Shield.GetComponent(e); ok {
				args = append(args, "shield", sh.Active, "drain", sh.DrainElapsed)
			}
			if h, ok := w.Components.Heat.GetComponent(e); ok {
				args = append(args, "heat", h.Current, "ember", h.EmberActive, "decay", h.EmberElapsed)
			}
			if wr, ok := w.Components.Wraith.GetComponent(e); ok {
				args = append(args, "waited", wr.Waited)
			}
			lines = append(lines, snapshot.Line("cursor", "clock", args))
		}
	})
	return lines
}

// spawnCrossProcessQuasar puts a quasar into the captured world beside the cursor, so
// a species that moves, strikes and steps a behavior machine is part of the
// continuation.
func spawnCrossProcessQuasar(t *testing.T, a *App) {
	t.Helper()
	a.World().RunSafe(func() {
		a.World().PushEventDomain(event.EventQuasarSpawnRequest,
			&event.QuasarSpawnRequestPayload{X: 60, Y: 20}, core.DomainShared)
	})
	a.Settle()
	a.Tick(1)
	var n int
	a.World().RunSafe(func() { n = a.World().Components.Quasar.CountEntities() })
	if n == 0 {
		t.Fatal("no quasar was created")
	}
}

// armCrossProcessClocks starts each clock a capture carries: the cursor's shield
// draining its energy, its ember burning its heat, and a departed participant's
// cursor waiting as a Wraith. The capture comes ticks later, with each partway
// through its period, so the continuation reads them on from where they stood.
func armCrossProcessClocks(t *testing.T, a *App) {
	t.Helper()
	a.World().RunSafe(func() {
		w := a.World()
		w.PushLocal(event.EventCursorArmRequest, &event.CursorArmRequestPayload{Heat: 60, Energy: 1000, Ember: true})
		w.PushEventDomain(event.EventCursorSpawnRequest, &event.CursorSpawnRequestPayload{
			Slot: 1, Control: uint8(component.ControlRemote), PeerID: 2, X: 10, Y: 10}, core.DomainShared)
		w.PushEventDomain(event.EventCursorWraithRequest, &event.CursorWraithRequestPayload{Slot: 1}, core.DomainShared)
	})
	a.Settle()
	a.Tick(7)
	var shield, ember, wraith bool
	a.World().RunSafe(func() {
		w := a.World()
		e := w.Resources.Player.Slot(0)
		sh, _ := w.Components.Shield.GetComponent(e)
		h, _ := w.Components.Heat.GetComponent(e)
		shield, ember = sh.Active, h.EmberActive
		wraith = w.Components.Wraith.HasEntity(w.Resources.Player.Slot(1))
	})
	if !shield || !ember || !wraith {
		t.Fatalf("the captured world runs a shield %t, an ember %t and a Wraith %t; want all three", shield, ember, wraith)
	}
}

// runCrossProcessChild runs this test binary again in the named role.
func runCrossProcessChild(t *testing.T, role, dir string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrossProcessChild$", "-test.timeout=5m")
	cmd.Env = append(os.Environ(),
		crossProcessRoleEnv+"="+role,
		crossProcessDirEnv+"="+dir,
		crossProcessSeedEnv+"="+fmt.Sprintf("%#x", uint64(crossProcessSeed)),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child %q failed: %v\n%s", role, err, out)
	}
	if !strings.Contains(string(out), "PASS") {
		t.Fatalf("child %q did not pass:\n%s", role, out)
	}
}

func writeSurface(t *testing.T, path string, lines []string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	for _, line := range lines {
		if _, err := w.WriteString(line + "\n"); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("flush %s: %v", path, err)
	}
}

func readSurface(t *testing.T, path string) []string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	return lines
}
