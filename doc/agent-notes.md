# Agent Notes

What agents working on this repository learned that no rule in
[AGENTS.md](../AGENTS.md) and no design document states: the traps any task meets,
and how to check them. Read it before starting. When a task teaches you one, add it
in the same PR, one bullet under its topic. A note here is a trap or a technique the
next task meets whatever its area; one that only a task in one area meets goes in
that area's design document, and a technique for one kind of work in
[Development](development.md). Keep it short: delete a note that proves wrong, whose
trap is gone, or that a document or a code comment now states, and link that
instead.

Where the rest lives:

- What the gates leave to `make verify`, the lints, and a test under Node:
  [Development §5](development.md#5-validation-and-tests).
- Builds in a container (the APK, the session image, another architecture, dead
  code): [Development §12](development.md#12-builds-in-a-container).
- Looking at the game without a device (tmux, sessions, the router without a
  cluster, headless probes, the window under Xvfb, real keys, the browser under
  Playwright, the emulator, Wine, sound):
  [Development §13](development.md#13-looking-at-the-game-without-a-device).
- Measuring (two builds compared, benches that mislead, the compiler's output,
  profiles, a terminal's bytes, threads and clocks, long runs):
  [Development §14](development.md#14-measuring).
- Writing a session test:
  [Multiplayer §9.1](multi-player.md#91-writing-a-session-test); a bot's reading:
  [Bots: Taking a reading](bots.md#taking-a-reading).
- A subsystem's own traps: its design document, as
  [Multiplayer](multi-player.md) for sessions,
  [Auth and session design](auth-session-design.md) for admission,
  [Build profiles](multi-platform.md), [Position](position-package.md),
  [Domains](domain-design.md),
  [Netcode §3.5](netcode-design.md#35-the-divergence-harness),
  [FSM](fsm-and-configuration.md) and [its reference](fsm-reference.md),
  [Behavior machines](machine-design.md), [Rendering](rendering.md),
  [Gameplay](gameplay.md), [AI and physics](ai-physics-and-evolution.md),
  [Input](input-and-modes.md),
  [Logging §9](logging-and-diagnostics.md#position-lattice) for what a journal
  records and when, and
  [Filesystem §3](filesystem-layout.md#3-resolution-policy) for settings.

Topics: Toolchain · Dependencies · Generated code and versions · Events and ticks ·
Tests · Locks · Docs · Git and branches.

## Toolchain

- A long session's Go build cache fills the disk allowance, 27 GB after some sixty
  scratch builds, and a link then fails with "no space left on device":
  `go clean -cache` frees it.
- Keep a long task's notes and working files in the checkout's `tmp/`, which
  `.gitignore` holds, not on a scratchpad a reboot can empty. A `.go` file there is
  a package to `go build ./...` and `go vet ./...` unless it carries a build tag of
  its own.
- A change to a package's API is compiled against every test file by
  `go test -count=1 -run '^$' ./...`, which builds each test binary and runs
  nothing; the gates miss a test in a package the change never touched. `android/`
  is a module of its own that no root command reaches: a method added to
  `game.Listener` stops `android/game`'s tests until its double (`menuListener`)
  has it, so run `go -C android test ./game`.
- A Go constant or a stored field can have its reader in `web/vif.js`, which no search
  of Go finds (`PlaceStoreInterval`, by which the page tells when a place was last
  played): search the page before dropping one.
- The gates compile no test under a profile's tag: a test file with no audio build
  tag that names an audio-only identifier (`engine.AudioResource`,
  `parameter.BinauralCarrier`) passes them and fails `make verify`, which tests
  `./internal/...` under `vif_noaudio`. Only `make verify`'s `go list -deps` reads
  what the headless build links
  ([Build profiles §3](multi-platform.md#3-reference-artifact-measurements)), and
  nothing reads the `vif_noaudio` one: a package both import takes an audio bound
  from `internal/parameter` (`AudioBufferMsMin`), and only an audio-tagged file
  calls `asset.AudioBank`, or the bank links into every build.
- Three agents building and testing at once exhaust a 16 GB machine, which
  restarts the session and every agent with it: give each `-p 2` and one go
  command at a time, and run no fuzz target beside them. Whatever builds or runs
  `internal/app`'s test binary goes under one lock file they share (`flock`), and a
  built binary under `timeout`: it has no limit of its own, and one that deadlocks
  holds the lock for good.
- On a mesh a round trip inside one virtual tick is no sample, so a test whose rule counts
  the probes a link answered shapes the far end (`link.LinkShape{LatencyTicks: 2}`); and
  `PublishDue` on a guest says an index in its authority's name, so only the coordinator
  publishes there, as in a live run.
- A mesh fight ticks faster than the wall, by which a host budgets what a link sends
  (`driveIngress`): one of minutes evicts its guest, who then hosts alone. Run it with
  `authority.SetSlowPolicy(converge.SlowPolicy{})`, and with no `LossEvery` where it reads
  what is refused: a stream loses no frame, and a world short of one numbers bodies apart.
- The walk's fuzz gives a run that stands, and one cut off, the way up any neighbor with a
  host has, a later term's included, and has every relay joined at carry whoever asks
  (`party.keep`, `newParty`): what a path is found by, an epoch come back committed, is
  tested over `internal/app`'s mesh.
- Random parties of the walk's fuzz (`newParty`) split thirty times as often where the
  script is weighted to a cut from the host, a pass and a host going as where its bytes are
  drawn: soak a succession change that way, and shrink what fails to its seed.
- Agents whose files share a Go package each take a worktree of their own (`git
  worktree add --detach`): one's half-written file stops every other's build and
  tests. Each commits an item there by path, which the parent takes with `git
  cherry-pick -n` and commits with the docs the item owes. One that moves onto a later
  commit carries its work there in a commit too, never a stash, whose one stack every
  worktree shares.
- A recipe that removes files is read with `make -n`
  (`make -n install-config purge VIF_CONFIG_DIR=<any path>`), but GNU make's `-n`
  still runs a line that holds `$(MAKE)`, as `WINDOW_PACKAGE`'s does (`steam-linux`,
  `steam-windows`, `windows-package`), which `bmake -n` only prints. Run a purge
  only on a root made for it.
- A cloud session's environment is too large for Node, which `go_js_wasm_exec`
  runs: a `js/wasm` test or binary stops before it starts ("total length of
  command line and environment variables exceeds limit"). Run it under `env -i`
  with `PATH` (holding `$(go env GOROOT)/lib/wasm`), `HOME` and `GOCACHE`.
- A cloud session's safeguards stop an agent whose brief asks for an attack's
  walkthrough or a proof of concept against the netcode, mid-task and with its
  notes half written. A review that asks for the check that is missing, its fix and
  its regression test, reading only, runs to its end.

## Dependencies

- The `go.work` the gates against a dependency's branch run under (AGENTS-COMMON,
  Commits and PRs) `use`s each checkout, a nested module's too (`terminal/window`),
  and `replace`s a version no tag serves yet, since a workspace still reads a
  required version's `go.mod` ("unknown revision").
  `make notices NOTICES_OF=android` lists `./game` from `android/`, which such a
  workspace leaves out: run it with `GOWORK=off`. A scratch copy of the tree under a
  directory that holds a `go.work` is in that workspace too.
- The `go.sum` lines for a dependency's untagged release come from a file
  `GOPROXY` serving the commit the tag will name (`golang.org/x/mod`'s
  `zip.CreateFromVCS` writes `<module>/@v/<v>.zip`; `<v>.mod`, `<v>.info` and `list`
  beside it), listed first with `GONOSUMDB` naming the module and a scratch
  `GOMODCACHE`: `go get`, then `go mod tidy` and `go -C android mod tidy`, write
  them, and they verify against the tag once a squash merge keeps that tree. The
  last tag's commit zipped the same way must hash (`dirhash.HashZip`) to the `h1`
  main's `go.sum` holds, which proves the zip before the new line is trusted.
  `GOFLAGS=-modcacherw` lets the scratch cache be removed, and the real cache's
  `cache/download` as a second `file://` entry of `GOPROXY` fills it with what the
  machine already holds. When the dependency's branch moves, zip the version again
  and remove its two copies from the scratch cache; the go command still reads its
  index of the old tree by the directory's path: `GODEBUG=goindex=0`.
- `zip.CreateFromVCS` refuses a git worktree, whose `.git` is a file: give it the
  main checkout and the commit's hash. Where the dependency's `go.mod` did not
  change, its two `go.sum` lines are all that change, in both modules:
  `dirhash.HashZip` of the zip and `dirhash.Hash1` of the `go.mod`.
- `gomobile bind` builds `./gobind` in a temporary module that no `go.work` lists,
  so `make android` against a dependency's untagged version takes a `replace`
  appended to `android/go.mod` and reverted before the commit.
- The module proxy lists terminal and `terminal/window` v0.40.0, v0.26.0's code under
  a tag since deleted, which `@latest` and `go get -u` take: a bump names its version.
- The module proxy's version list, and `go list -m -versions` with it, can lag a new tag
  by most of an hour while it serves the version by name: read the newest from the
  repository's tags (`git ls-remote --tags`) and `go get` it by its number.
- Since terminal v0.13 space comes only as `KeyRune` `' '`, and a tui widget draws
  from a `Theme` whose unset roles are `DefaultTheme`'s: a bump sets each role the
  old colors drew (`OverlayRenderer.theme`, `hierarchy-map`'s `Theme.tui`), and
  builds `./...`, as the tools and sandboxes break where `./internal/...` builds.
- A probe of a dependency's API runs from a module of its own outside the tree: its
  `go.mod` on this module's `go` line and requiring this module's versions of what
  the dependency needs (`golang.org/x/crypto` for `lixenwraith/auth`), its `go.sum`
  a copy of this one's, and `GOFLAGS=-mod=mod GOPROXY=off go run .` builds it from
  the module cache with no network.

## Generated code and versions

- `go generate ./internal/manifest` type-checks `internal/event` from source, its
  generated files included. Removing a payload struct, a field of one or an event
  stops it on the stale use ("has no field", "undefined"): delete those lines from
  `payload_gen.go` and `registry_gen.go` first. A new event moves the last constant
  past the count the run before wrote ("index N out of bounds"): raise
  `EventTypeCount` in `registry_gen.go` by hand first.
- A registered struct payload decodes from TOML, so every enum it holds at any depth
  takes names (`TestEveryEnumAPayloadHoldsTakesNames`). A payload that is a
  component is annotated with the qualified type (`(component.KrakenBurn)`), which
  registers nil: right only for a `[local]` event a system pushes, which is neither
  journaled nor sent.
- A new crossing type adds a row to `crossingRules` (`internal/system/network_rules.go`)
  naming its author, where its payload names its producer's cursor or slot, its
  reader, and where it names more of the world, what holds that (`holds`), off Shared state
  alone and taking a number nothing stands under, which died inside the lead or is yet to be issued here, and a handler that kills, hits or heals by such a number asks `holdsYet`: with no row every instance refuses it, its producer's own included
  (`TestEveryCrossingASystemPushesHasItsRule`). One only the authority may make is
  `byAuthority`, and joins `barrierBound` when it sets shared state from one tick
  on; one held to neither the authority nor a cursor is named in
  `TestEveryRuleRefusesWhoMayNotAuthorIt`. A type with a `holds` is given a sound payload
  in the tests' `sent`, or the fuzz's seeds never reach its handler. A frame a test builds by hand carries the
  tag its producer stamps, Player on a Bus type and Shared on a Stamped one.
- Take the next version past main's, and check again after merging main, where
  another PR may have taken it:
  - A new event type moves the number of every one declared after it:
    `network.ProtocolVersion` and `event.JournalSchema`.
  - A code row added ahead of a kind a scenario's programs continue
    (`MaterializeStyles` ahead of `SpawnTypeDataFirst`, `SpeciesNames` ahead of
    `SpeciesDataFirst`) renumbers every program's, which payloads, frames and
    captures carry: `ProtocolVersion`, `JournalSchema` and `snapshot.Schema`.
  - An audio version that adds an instrument before another renumbers
    `model.InstrumentType`, which a journal records (`MelodyNoteRequestPayload`):
    `JournalSchema`.
  - A field added to, dropped from or retyped in a component a player entity may sit
    in, or a new such store, changes a player frame's layout
    (`player_frame_gen.go`), which nothing at a door compares: `ProtocolVersion`. A
    field of a kind with no leaf (a map, a pointer, an interface, a type that
    marshals itself) stops the generator.
  - A change to `genetic.StreamingState`'s layout, or to how a state is continued:
    `snapshot.Schema` beside `genetic.StreamingStateVersion`, as the capture's
    `registry.SpeciesState` embeds the streaming engine's checkpoint.
  - A shipped scenario written in a form an older build's expander refuses:
    `ProtocolVersion`, since a joiner expands the files it is sent, so the older
    build is refused at the door instead.

## Events and ticks

- An event a system pushes in its `Update`, a crossing due at the tick and an FSM
  action's event all dispatch in the tick's one settle, after every system's
  `Update` ([Runtime §5](runtime.md#5-simulation-tick-steps)), pass by pass,
  breadth first. A consumer that must act on one inside the same tick, before its
  own motion, reads a derived resource the producer writes instead, as the particle
  system reads `CaveResource` and the glyph spawner `DriftResource`, or makes the
  thing itself. A derived resource is created in `engine.newGameContext`, rewritten
  by its owner every tick and never captured, so it bumps no schema; systems run in
  ascending `Priority`, so only a later system reads it the same tick.
- The entities a run makes turn on nothing two hosts may differ in: its terminal's
  colors, as a headless replay always runs in 256, or a file a root may lack. One made
  here and left out there moves every later id of its domain, and the journal's next
  digest parts on `entities`. Make it on every host and have it draw nothing, as
  `CompositeSystem.leaveBody` and `TransientSystem.showVision` do.
- An event the session layer authors from outside a tick, a probe's handler or a
  signal's, goes in under the world lock as
  `PushEventFull(..., event.OriginSession, core.DomainPlayer)`, as
  `crossArrivalLocked` does: `PushCrossing` stamps the ambient origin, which off the
  tick's goroutine is whatever the tick last set.
- Between a reset's settle and `Init`
  ([Multiplayer §5.4](multi-player.md#54-wraiths)) the tick counter and the run are the
  new game's, and what `Init` re-bases (the barrier, its epoch, who is behind) is the
  last one's. `World.Lock` and `RunSafe` wait that out; a path that settles and reads on
  under one hold of the lock does not, nor does a read with no lock, so take the lock
  again after the settle, or check `Scheduler.ResetPending`.
- A run's `Position` is a whole `event.Stamp`, whose `Boundary` moves with each settle
  between two ticks and stands at zero in `converge`'s stub: to ask whether a run ticked,
  compare its `Run` and `Tick`, or ask `Held`.
- From a new game's `Init` to the next drain, a tick's or the correction loop's between two
  (`DrainOffTick`), the barrier is down, and what is pushed to cross applies here alone: a
  test that crosses while a new game waits for its press calls `ApplyPendingCorrections`
  first, as the loop had.
- An authority knows its group by the reports it read and whom it seated itself
  (`Authority.joinedLocked`), and a participant's key by its cursor or its arrival scheduled
  here (`keyOf`): a rule read off the cursors alone misses whoever a crossing still brings.
- A hold brings no tick and no index after its one round: a need left to the next of
  either waits for the resume, so it is asked at once (`Corrections.askHeld`), or its host
  asked again (`Authority.askStanding`).
- A run's tick is `World.TickInterval`
  ([Runtime §3](runtime.md#3-runtime-clocks-and-cadence)), which code converting
  ticks to time reads; `parameter.GameUpdateInterval` is only its default. A
  comment or doc giving ticks in seconds says "at the default tick", 20 a second.

## Tests

- A start's settings write (`SettingsStore.Upgrade`) removes the state root's older
  `places.json`, and a saved setting lands from a goroutine: a test that starts a run
  sets `XDG_STATE_HOME` to a directory of its own, and one that reads `vif.toml`
  after a change calls `SettingsStore.Flush` first.
- A status line of a lower kind is dropped while a higher one holds its minimum:
  on `NewManualClock`, which never moves by itself, step the clock past the hold
  before the next command whose line a test reads.
- A test that evaluates part of `web/vif.js` in Node cannot see the order of the
  page's top-level declarations: after moving a `const` the page reads as it loads,
  load the page with a `?arg=` in a real browser (Playwright's Chromium).
- A cloud session's shell is root and CI's is not, and root opens a file its
  owner may not: a test that sets a file's mode can pass in one and fail in the
  other. Build such a package's test binary (`go test -c`) and run it as another
  user too (`setpriv --reuid 65534 --regid 65534 --clear-groups`), from a directory
  that user can reach.

- A run's wiring and the platform's `Host` reach it only in its `runConfig`
  (`wiring`, `host`), never in a `Config`: `NewHeadless` on a `Config` drops a
  session's `-players`, and a presenting entry point built on a `Config` alone draws
  on the terminal, not the window, page or Android view. A test that presents
  builds its run with `newApp` on a `runConfig`, and one that builds a joiner as a
  join does goes through `configForJoin` into `newDriven`. `RunBot` and `RunScript`
  return counters alone: a test reads a driven run's world through `drive`, whose
  `build` ends the run before it presents by returning an error
  (`TestABotAlonePlaysOneMapWatchedOrNot`).
- A bare `engine.NewWorld()` holds no resource its `GameContext` makes
  (`Resources.Player`, `Transient`, `Time` among them): engine code its tests run on
  one guards nil, as `PlayerCoder`'s does, and a test of such a resource builds the
  context. `engine.NewGameContextWithClock(w, 80, 40, ...)` takes the terminal's
  size, and the map is what the status bar and rulers leave of it (79x36), so a test
  of a cell at an edge reads `Positions.Width` and `Height`.
- A new non-ASCII rune in a drawing package, a string a player reads or a shipped
  scenario's TOML must be one the cell font holds (`atlas.Hack()`), which only
  `go test ./internal/asset` checks
  ([Content §7](content-assets-and-tools.md#7-embedded-assets)), a package the
  change never touches: run it. Its test reads a comment after code on its line as
  code, and passes a rune DejaVu alone has, which a browser draws in another face.
- A test that reads a shipped scenario skips, not fails, when it is missing, so
  moving one under `wad/scenario/` passes green while testing nothing: run those
  tests with `-v` and read the SKIP lines, and search the
  `filepath.Join(..., "scenario", ...)` form beside the slash one.
- CI tests every package as 32 bits too, and a vet at that width finds a constant that
  overflows, not a test that then stands elsewhere: one that puts something far off takes
  how far from `math.MaxInt` or `bits.UintSize`, holds where a float rounds the sum and
  where it is exact, and is run as `GOARCH=386 CGO_ENABLED=0 go test -tags vif_nogui`.
- A store test points `HOME` and `AppData` at its scratch root beside
  `XDG_CONFIG_HOME`, which `os.UserConfigDir` reads only on Linux and the BSDs, or
  writes a `-config-dir` root instead. It never names `/dev/null`, which a broken
  refusal renames over as root: use a FIFO.
- A test is proven to pin its rule by undoing the rule under
  `go test -overlay <json>`
  (`{"Replace":{"<a file's absolute path>":"<its scratch copy>", ...}}`), which
  compiles the mutation in place of the files it changes and leaves the working
  tree editable; it adds a file as it replaces one, so a scratch `_test.go` named
  into the package runs there too. A fix's own test is proven against the old rule
  written into the new files. A mutation that survives is run against main's tests
  in a `git worktree`: surviving there too makes it an old gap, not a lost pin. Two
  edits to one file go into one scratch copy, as an overlay maps a path once; a
  mutation that only stops the build proves nothing (keep a name read:
  `false && x`), and one that deadlocks runs under `timeout`, whose 124 is the test
  holding. An overlay refuses a file under `GOMODCACHE`: a probe in a dependency
  goes in a copy of its module, named by a `go.work` outside the tree. A lint reads the
  sources on disk, which no overlay changes: its breach goes in a copy of the package's
  directory, and the built test (`go test -c`) runs there.
- A test of what two goroutines do in some order passes one run in several while its
  rule is broken: run it `-count=200` before trusting it, and its mutations against
  the whole package. A check of an order among values a rule sets apart survives
  the rule undone one seed in several: assert the margin the rule gives, not the
  order.
- Goroutines that wait on a site or a file are ordered by a test, with no sleep, in
  a `testing/synctest` bubble against doubles in memory (`heldAccounts`), where a
  client's timeout passes on the bubble's clock. `synctest.Wait` returns once every
  goroutine is blocked on the bubble's channels or clock, which a socket read or a
  mutex is not: a request an `httptest` server holds for the test stalls it. A test
  that fails while a double holds something answers it first (`t.Errorf`, not
  `Fatalf`), or the bubble panics on the goroutines left.
- Ports, doors and a whole `TunnelHub` run in such a bubble on a network in memory: an
  overlay of `pkg/network` has its `net.Listen` calls and its one dial meet in a map of
  listeners, each stream a `Pipe` whose ends name TCP addresses, and nothing else changes.
- `internal/app`'s suite waits on sockets and clocks more than it computes: its binary
  built once (`go test -c`), its tests listed (`-test.list`) and dealt to six
  processes run from the package's directory (`-test.run`), an `XDG_STATE_HOME` each,
  take 40 seconds on four cores, where one takes near three minutes. Past eight
  processes, or beside anything else that opens ports, one can be handed the port
  another's `freeAddress` just let go.
- No test reads most of what the status line, the menu and the log say, and a scripted
  rename reaches a log key as easily as a name. A change meant to alter none of it is
  held to main: both trees' string literals listed by a `go/parser` pass, and one
  scratch test, run in each, that types every command (`mode.CommandNames`,
  `injectExCommand`) and prints its answer and `Router.MenuSnapshot`.
- A step a test takes a fixed count of ticks, or a sleep, after starting a run on
  another goroutine holds only while that run builds slower: a viewer's first tick
  came 9 host ticks after its join, 19 under `-race`, 45 to 60 under load. Wait on
  the state the step needs (`Session().SeatsOnly`, the run past the tick its world
  was installed at), and rerun the package under `-race` after any change to what
  an App costs.
- A test that holds one run's count of stepped time (`rewind`) to another's fails when
  the machine is slow under one of them alone: run it in a `testing/synctest` bubble. A
  delay in every step moves both counts and hides it; one under a random half of the runs
  shows it, by `syscall.Nanosleep`, as the bubble's `time.Sleep` takes no real time. A
  test that counts a run's log records needs one too, its sink started outside it: a lock
  a busy machine holds past `LockHoldWarn` has the flight recorder write over a hundred.
- A fuzz target's seeds pass whether or not they reach what they were written for, as
  a script that leaves out an opening frame ends at the first read: print how each
  one's run ends before trusting a corpus. A `-fuzz` run that shows `0/sec` past its
  first seconds is minimizing an input of a hundred KB and tries nothing meanwhile: set
  the state a long opening builds up before the script, so the seeds stay short, and
  pass `-fuzzminimizetime 1s`.
- A test that judges what it measured by the whole machine's readings (`/proc/stat`'s
  idle share) fails whenever other packages' tests keep the runner busy: it excuses
  that reason alone and leaves the rule to a test on a reading built by hand
  (`healthy` in `tool/vif-router`'s load test). Both trees' binaries run with every
  core spun (`sh -c 'while :; do :; done' &`, one a core) tell such a flake.
- A few `internal/app` tests over real sockets fail on main alone, rarely, more
  under `-race` or load, a 15 s socket wait running out
  (`TestAJoinerLandsInAGameWaitingForItsHostsStart`). Before calling one a
  regression, run it alone in fresh processes from each tree's binary (`go test -c`,
  with `-race` for a race only CI saw), alternating main's and the branch's under
  the same load, near twice the CPU count; at five times it a join's catch-up is
  refused, a refusal a production seat retries. A flake that appears after a merge
  can be older: count it in one quiet process at `-test.count=40` on the commit
  before and after.
- The race detector reports two accesses only with no lock between them, and keeps
  four accesses an 8-byte word, overwriting one at random when full, so the
  writer's own later read can evict its write. A race a run hides is forced in a
  worktree copy, by a sleep that lands the read while the writer holds its own lock
  or an overlay that reads what the writer touched once after. `internal/app` tests
  start no log sink: a socket test that times out is probed with
  `fmt.Fprintf(os.Stderr, ...)` in a worktree copy, after its wait has run out.
- A loopback socket that reads nothing can stall what it sends itself, once it shuts
  its window for want of memory: a test's peer that reads nothing is a `net.Pipe`
  (`TestAPeerThatReadsNothingDoesNotHoldTheReader`).
- Linux wakes a writer blocked on a full socket only once a third of its buffer is free,
  so one wait is followed by a run of writes that return at once however slowly the far
  end reads, and a door's stream grants credit back half a window at a time: what bounds a
  slow reader counts the time its writes waited (`stallBounded` in `tool/vif-router`),
  never whether the last one did, and its test reads a batch at a time, as they do.
- A closed listener's port is no refusing address: under `go test ./...` another
  package's listener can be given it. Dial the near end of a held connection, which
  stays bound with nothing listening (`TestEitherRouteRefusesBeforeDialing`).
- A test reading what a run logs starts the process's one sink in a temporary
  directory (`vlog.Configure`, `Start`), `Shutdown`s it before reading and
  configures it back empty, and checks only strings its own flows made: other
  tests' goroutines write to the same file.
- A stub that embeds the interface it stands for (`tickless` and `survivor` for
  `converge.Instance`) compiles without a method its code newly calls and panics as
  that runs: after `internal/converge` asks an `Instance` something more, run
  `./internal/app/internal/membership` too.
- A new or moved telemetry key is held by `internal/app`'s tests alone, which a
  system's own package never runs: a card's 15 keys
  (`TestTelemetryGroupsFitOverlayCards`), the bootstrap keys a fresh game sets
  (`TestTelemetrySessionCountersReset`), and the replay tests' `guestSurface`,
  which leaves out the `network` and `event` groups by prefix, so a group split off
  under another prefix is compared there.
- A system's `SaveLocal` is the whole of it, an edge it remembers included: a
  journal opened mid-run replays on a boot of its own, then loads the record over
  it, so an edge left out replays twice, and only where the journal opens past it
  (`TestARunAndItsBotsJournalMidSession`). A copy made from the record after its
  source's edge is the unit test of it.
- A scenario guard on `player.<n>.x` reads the cell a tick late, the status being
  written as the tick ends: tick on before asserting the state it guards.
- A cache is tested against the path it saves drawing directly, never a new
  instance of itself, which shares its bugs: `TestWallsDrawnAgainMatchAWalk` draws
  its reference with `walk`, and a write its key cannot see (through `GetPtr`)
  shows that a frame was drawn again and not walked. td's unattended run lays its
  maze at tick 4 and again at each restart, 800 ticks on, never fading one in: a
  test that wants a fade lays one itself (`tdMaze`).
- A presenting run (`ModeScript`, `ModePlay`, `ModeReplay`) builds an audio engine,
  and one whose services start opens the machine's player: `AudioBackend: "null"`
  runs the mixer on no device, and a test whose build may have no audio skips on
  `ModeScript.Audio()`.
- A test playing a shipped bot model to its round's end pays for what the model
  learned, the cave's half hour running 36,000 ticks: set the parsed graph's
  `Settings.RoundSeconds`.
- A package timed out names the test it stopped in, seldom the one that spent the
  time. Its serial tests run first, in file order, so the minutes a test parked in
  `t.Parallel` has waited in the dump date the serial run reaching it.

## Locks

- The order is the world lock (`engine.UpdateMutex`, taken by `RunSafe`, not
  reentrant), then the membership's `sessionMu`, then converge's `Authority.mu`. The
  membership's `deriving`, held over a door's KDF, comes before `sessionMu` and is
  taken by no holder of the others. Nothing floods the mesh under `sessionMu` or the
  world lock; a flood runs in the correction loop, between ticks. The session half of a
  run's config (`m.cfg`, `m.wiring`) changes on the run's driving goroutine, or for the
  address, listing and policy of a gated `:host` on the one that opens its doors
  (`Membership.openGated`), always under both, so a reader elsewhere holds either: a
  handshake reads an offer under `sessionMu` alone (`offerLocked`), and a redial copies
  the whole config under the world lock (`JoinBase`), where `persistPlay` writes too.
- config's `Update` runs one at a time in a process, Persist and WriteUpgrade
  among them, once it holds its store's own lock: a store another process holds
  delays no other store's write. Its `edit` runs again, up to three times, when
  the file was replaced under it. A test that reads a file a run saves calls
  `SettingsStore.Flush` first: the write is the goroutine's.
- A flag a goroutine reads as it starts is raised before the call that starts it,
  and lowered again if nothing started: `beginSuccession` and `redialRelay` raise
  `Authority.Redialing` before `Instance.Redial`, whose dial loop reads it.
- `World.CopyIn` overwrites `Config`, `Time`, `Player`, `Transient` and `View` whole,
  so a goroutine off the world lock (a bot seat, the drive loop, the correction
  loop) reads none of their fields, even one that never changes, but a copy of the
  config it started with.
- A player's setting the engine reads, as the camera edge, is a `World` atomic
  outside `Resources`, never a `Config` field a seek's copy would put back, and a
  replay's `player.adopt` must carry each such setting to the copy it presents, or
  a seek loses it. A
  setting only the speakers read sits on `engine.AudioResource` (`Pref`, `Bed`),
  which `system.HandOverAudio` moves to the copy.
- A process runs several Apps at once, a player's, each of their bots' and a test's, so a
  package-level variable a run's start writes races with what another's tick reads: what a
  start resolves sits on the run, or is resolved where it is used, as `AudioSystem`
  resolves the names Go asks for sounds by (`parameter.SoundCoin`).

## Docs

- Nothing checks a doc link's file or anchor, or a backticked name. After editing
  links or headings, run a short script that slugs each heading as GitHub does
  (lowercase, punctuation and `§` dropped, spaces to hyphens) over every `*.md`; its
  only false hits are `machine-design.md`'s `New[S, C](observe)` and
  `Decode[A](raw)`, and this note quoting them. A renamed or removed identifier
  outlives a sweep that reads prose: look each backticked name and path up in the
  sources (a `go/parser` pass over this module and those it requires, and the words
  of every file but Markdown for flags, keys and tags). A row added to a code table
  (`LootSpecs`, `StatusSpecs`) leaves stale the docs that spell its members or count
  them, the FSM and telemetry references and the term index above all.
- `codespell --builtin en-GB_to_en-US` finds a British spelling; the hits that stay
  are Actions' `cancelled()` and the tests proving a `colour` key and a `programme`
  field refused, as `Materialise` is.

## Git and branches

- A path holds none of `\ : * ? " < > |`: Git for Windows will not check the
  repository out, and Go's module zips refuse it on every system. A path a systemd
  unit mounts holds no dash, which the unit's name spells `\x2d`
  ([Fleet deploy §7](kube-docker-deploy.md#7-the-nodes-log-tmpfs)).
- A cloud checkout is shallow (`git rev-parse --is-shallow-repository`):
  `git log -S` names the boundary commit as a line's origin, and
  `git fetch --deepen=3000 origin main` reaches the rest.
- An agent's `git rm` stages its deletions in the checkout it shares, and the
  parent's next `git commit` takes them with another agent's work: an agent deletes
  with `rm`, and the parent commits by path (`git commit -- <paths>`).
- A sub-agent's worktree lies inside the checkout, under `.claude/worktrees`: keep
  it out of commits (`.git/info/exclude`) and out of a search
  (`--exclude-dir=.claude`), and name the checkout in every command, as a `cd` into
  the worktree moves the shell there.
- `.gitignore` holds every file named `build.sh`, and `git add` of its directory
  skips one without a word: read `git status` for each new file before
  committing, and name a script otherwise.
- Count a subject before committing it (`printf %s "$subject" | wc -c`): a session
  may be refused the force-push an amend needs, and a PR of one commit lands under
  that commit's subject. A second commit makes the PR land under its title.
- An agent's patch against the task's base meets the parent's own edits: apply it
  with `git apply --3way`, and have the agent's report name where the two meet and
  which side to take.
