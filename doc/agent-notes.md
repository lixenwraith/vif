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
  [Input](input-and-modes.md) and
  [Filesystem §3](filesystem-layout.md#3-resolution-policy) for settings.

Topics: Toolchain · Dependencies · Generated code and versions · Events and ticks ·
Tests · Locks · Docs · Git and branches.

## Toolchain

- The `gofmt` on a container's `PATH` can be older than the module's Go and reject
  generic methods ("method must have no type parameters"); run
  `"$(go env GOROOT)/bin/gofmt" -l`.
- A long session's Go build cache fills the disk allowance, 27 GB after some sixty
  scratch builds, and a link then fails with "no space left on device":
  `go clean -cache` frees it and the next build takes 40 s.
- `GOOS=js GOARCH=wasm go test` runs under Node through `go_js_wasm_exec` (put
  `"$(go env GOROOT)/lib/wasm"` on `PATH`), which refuses a cloud container's
  environment as too long: run it under `env -i` with `HOME`, `PATH`, `GOCACHE`,
  `GOMODCACHE`, `GOPATH` and `GOTOOLCHAIN=local` alone.
- `git ls-files <path>` before creating a file: `internal/app` names its test files
  for concepts (`door_test.go`), and a write to a path that exists replaces it.
- A session's scratchpad can sit on a `/tmp` that a reboot empties: keep a long
  task's notes and working files in the checkout's `tmp/`, which `.gitignore` holds.
  A `.go` file there is a package to `go build ./...` and `go vet ./...` all the
  same, so a scratch program or a copy of a source kept there stops both unless it
  carries a build tag of its own.
- `internal/app`'s tests do not build with `-tags vif_headless`: `config_test.go`,
  `geometry_test.go`, `join_press_test.go` and `watch_test.go` drive the presentation
  that profile leaves out, so its gate is `go build -tags vif_headless ./...` alone.
- `make verify` tests `./internal/...` under `-tags vif_noaudio`, so a test file
  with no audio build tag cannot name an audio-only identifier
  (`engine.AudioResource`, `parameter.BinauralCarrier`): it drives what both builds have,
  a menu row's `change` or a command, or sits in an audio-tagged file.
- A `vif_headless` or `vif_noaudio` build links no `lixenwraith/audio` but its
  `model` package: `make verify` checks the headless one with `go list -deps`
  ([Build profiles §3](multi-platform.md#3-reference-artifact-measurements));
  nothing checks the `vif_noaudio` one, CI checks neither, and a build passes either
  way. A package those builds import takes an audio bound from `internal/parameter`
  (`AudioBufferMsMin`), which an audio-tagged test holds equal to the library's.
  The bank's documents are an embedded set of their own that only a call to
  `asset.AudioBank` links: one from an untagged file puts them in every build,
  which no check reads (search the binary for a pattern's name).
- A change to a package's API is compiled against every test file by
  `go test -count=1 -run '^$' ./...`, which builds each test binary and runs
  nothing; `go build ./...` and `go vet` on the touched packages miss a test in a
  package the change never touched. `android/` is a module of its own that no root
  `go test` compiles: a method added to `game.Listener` stops `android/game`'s tests
  building until its double (`menuListener`) has it, so run
  `go -C android test ./game`.
- Go 1.27 takes a promoted field as a struct literal's key, though not through an
  embedded pointer, so fields moved into an embedded struct keep every literal,
  selector and method call compiling.
- Claude Code's Bash safety check refuses any command whose text holds `rm -rf` on
  a variable, a heredoc that only edits such a Makefile recipe included: edit the
  recipe with the Edit tool, and read what a recipe would remove with `make -n`
  (`make -n install-config purge VIF_CONFIG_DIR=<any path>` prints the recipe and
  runs nothing); run a purge only on a root made for it. GNU make's `-n` still
  runs a line that holds `$(MAKE)`, as `WINDOW_PACKAGE`'s does (`steam-linux`,
  `steam-windows`, `windows-package`), which `bmake -n` only prints.
- `make android-toolchain update` takes about 15 minutes, most of it downloading the
  NDK, the emulator and Gradle. The build after it binds cold: on two cores
  `bindGo` takes about five minutes and `gomobileTools` over a minute, where a
  rebind on Go's warm build cache takes about 23 s. Any edit to
  `android/app/build.gradle.kts` rebinds, as `bindGo`'s `doFirst` is that script's.
- `javac`'s note that input files use a deprecated API is `MainActivity`'s
  `setDecorFitsSystemWindows` and `MenuDialog`'s `SOFT_INPUT_ADJUST_RESIZE` and
  `onBackPressed`, deprecated and not removed at API 37.2: each sets how the window
  takes the keyboard or Back, so replacing one wants a device.

## Dependencies

- The gates against a dependency's branch (AGENTS.md, Commits and PRs) run under a
  `go.work` kept outside both trees and named by `GOWORK=`: `use` each checkout, a
  nested module's too (`terminal/window`). Once a `go.mod` there requires a version
  no tag serves, as the window's does of terminal, every build stops ("reading
  .../go.mod at revision vX: unknown revision"), since a workspace still reads the
  required version's `go.mod`: the `go.work` takes `replace <module> vX => <its
  checkout>` as well. `make notices NOTICES_OF=android` lists `./game` from
  `android/`, so under a `GOWORK` that leaves `android/` out it stops ("main module
  ... does not contain package .../android/game"): run it with `GOWORK=off`. A
  scratch copy of the tree under a directory that holds a `go.work` is in that
  workspace too.
- The `go.sum` lines for a dependency's untagged release come from a file
  `GOPROXY` serving the commit the tag will name (`golang.org/x/mod`'s
  `zip.CreateFromVCS` writes `<module>/@v/<v>.zip`; `<v>.mod`, `<v>.info` and `list`
  beside it), listed first with `GONOSUMDB` naming the module and a scratch
  `GOMODCACHE`: `go get`, then `go mod tidy` and `go -C android mod tidy`, write
  them, and they verify against the tag once a squash merge keeps that tree. The
  last tag's commit zipped the same way must hash (`dirhash.HashZip`) to the `h1`
  main's `go.sum` holds, which proves the zip before the new line is trusted, and
  `GOFLAGS=-modcacherw` lets the scratch cache be removed. The real cache's
  `cache/download` as a second `file://` entry of `GOPROXY` fills the scratch one
  with what is already on the machine. When the dependency's branch moves, zip
  the version again and remove its two copies from the scratch cache; the go
  command still reads its index of the old tree, by the directory's path, and
  says a package the new one adds has no module: `GODEBUG=goindex=0`.
- `gomobile bind` builds `./gobind` in a temporary module of its own, which no
  `go.work` lists ("directory gobind is contained in a module that is not one of the
  workspace modules listed in go.work"), so a workspace cannot stand in for a
  dependency's untagged version in `make android`: a `replace` appended to
  `android/go.mod` and reverted before the commit can. The file `GOPROXY` above is
  environment, which should reach gomobile's module; no build has tried it.
- A bump in the root `go.mod` also runs `go -C android mod tidy` in the same commit
  ([android/README.md](../android/README.md#build)), which `android/toolchain.sh`
  checks before Gradle.
- `cmd/vif/gui.go` alone imports `terminal/window`: while that module does not
  verify against `go.sum` ("checksum mismatch"), `-tags vif_nogui` still builds and
  gates everything else.
- A probe of a dependency's API against the checkout's files runs from a module of
  its own outside the tree: its `go.mod` takes this module's `go` line (a lower one
  asks for a toolchain nothing serves) and its `go.sum` a copy of this one's, and
  `GOFLAGS=-mod=mod GOPROXY=off go run .` builds it from the module cache with no
  network. A dependency of that dependency stops it on the older version it names
  unless the scratch `go.mod` requires this module's too, as `golang.org/x/crypto`
  for `lixenwraith/auth`.
- audio, genetic, ascimage, vmath, transformer and stapes are modules of their own
  ([package map §8](package-map.md#8-external-module-boundary)): a change to one
  lands in its repository, under its own `AGENTS.md` and agent notes, and vif takes
  its tag.

## Generated code and versions

- `go generate ./internal/manifest` type-checks `internal/event` from source, its
  generated files included, so removing a payload struct, a field of one or an
  event stops the generator on the stale use of it ("type-check ...: has no field",
  "undefined"): delete those lines from `payload_gen.go` and `registry_gen.go`
  first, and the run writes them anew. A new event stops it too, moving the last
  constant past the count the run before wrote ("index N out of bounds"): raise
  `EventTypeCount` in `registry_gen.go` by hand first.
- A registered struct payload decodes from TOML, so every enum it holds at any depth
  must take names (`TestEveryEnumAPayloadHoldsTakesNames`), and a payload that is a
  component fails on that component's enums. Annotate the event with the qualified
  type (`(component.KrakenBurn)`), which registers nil: right only for a `[local]`
  event a system pushes, which is neither journaled nor sent.
- A new crossing type adds a row to `crossingRules` (`internal/system/network.go`)
  naming its author and, where its payload names its producer's cursor or slot, the
  reader of it: with no row every instance refuses it, its producer's own included
  (`TestEveryCrossingASystemPushesHasItsRule`). One only the authority may make is
  `byAuthority` there, and joins `barrierBound` when it sets shared state from one
  tick on; with no payload it needs no codec (`crossSession(et, nil)`). A peer's
  frame is held to the tag its producer stamps, Player on a Bus type and Shared on a
  Stamped one, so a frame a test builds by hand carries it; a player-domain push of
  a replicated event is named in `crossingPushes` too
  ([Combat §8](combat.md#8-adding-a-weapon)).
- A new event type moves the number of every one declared after it, so it takes the
  next `network.ProtocolVersion` and `event.JournalSchema`. A shipped scenario
  written in a form an older build's expander refuses takes the next
  `ProtocolVersion` too: a joiner is sent the scenario's files and expands them
  itself, so the older build is refused at the door instead. The capture carries
  `registry.SpeciesState`, which embeds the streaming engine's checkpoint, so a
  change to `genetic.StreamingState`'s layout, or to how a state is continued, bumps
  `snapshot.Schema` beside `StreamingStateVersion`. Take the next `snapshot.Schema`,
  `event.JournalSchema` or `manifest.SchemaVersion` past main's, and check again
  after merging main, where another PR may have taken it.
- An audio version that adds an instrument before another renumbers
  `model.InstrumentType`, which a journal records as a number
  (`MelodyNoteRequestPayload`): the bump takes the next `event.JournalSchema`.
- A code row added to a kind a scenario's programs continue (`MaterializeStyles`
  ahead of `SpawnTypeDataFirst`, `SpeciesNames` ahead of `SpeciesDataFirst`)
  renumbers every program's, which payloads, frames and captures carry as numbers:
  it takes the next `ProtocolVersion`, `JournalSchema` and `snapshot.Schema`, and a
  test iterating a table's rows meets the new one (the beam test skips a reach).
- A field added to, dropped from or retyped in a component a player entity may sit
  in changes a player frame's layout (`player_frame_gen.go`), which nothing at a
  door compares: it takes the next `network.ProtocolVersion`, as a new such store
  does, moving each later store's bit. A field of a kind with no leaf (a map, a
  pointer, an interface, a type that marshals itself) stops the generator.

## Events and ticks

- An event a system pushes in its `Update`, a crossing due at the tick and an FSM
  action's event all dispatch in the tick's one settle, after every system's
  `Update` ([Runtime §5](runtime.md#5-simulation-tick-steps)), pass by pass, breadth
  first: what a handler pushes runs after every event of the pass it ran in. A
  consumer that must act on one inside the same tick, before its own motion, reads a
  derived resource the producer writes instead, as the particle system reads
  `CaveResource` and the glyph spawner `DriftResource`, or makes the thing itself,
  as a mount creates the pulse it fires in its own `Update`. A derived resource is
  created in `engine.newGameContext`, rewritten by its owner every tick and never
  captured, so it bumps no schema; systems run in ascending `Priority`, so only a
  later system reads it the same tick.
- A journaled event, of any origin but a system or a device, is never pushed inside
  the tick body ([Logging §9](logging-and-diagnostics.md#position-lattice)): the
  tick's settle would dispatch it live while a replay injects it after the tick. The
  barrier's are the exception, stamped as the body's (settle group 0), which a replay
  queues for its own tick (`ReplayTarget.PushBody`, `EventQueue.Defer`). What only
  the operator does or sees, a pause, an overlay request, the speakers, is pushed
  `OriginDevice`, never journaled and outside the event tallies, so a replay, which
  has an operator of its own, still matches: one left on the ambient origin diverges
  every replay whose recording made it.
- An event the session layer authors from outside a tick, a probe's handler or a
  signal's, goes in under the world lock as `PushEventFull(..., event.OriginSession,
  core.DomainPlayer)`, as `crossArrivalLocked` and `Membership.Announce` do:
  `PushCrossing` stamps the ambient origin, which off the tick's goroutine is
  whatever the tick last set. A type with no row in `crossingRules` is refused from
  its own producer too, so the authority's copy never applies either.
- A run's tick is `World.TickInterval`, which its host may choose (`-tick`,
  [Runtime §3](runtime.md#3-runtime-clocks-and-cadence));
  `parameter.GameUpdateInterval` is only the default. Code converting ticks to time
  reads the run's, as tests may keep the constant. A comment or doc giving ticks in
  seconds says "at the default tick", 20 a second: 300 ticks once read five seconds.

## Tests

- A run's wiring and the platform's `Host` reach it only in its `runConfig`
  (`wiring`, `host`), never in a `Config`: `NewHeadless` on a `Config` drops a
  session's `-players`, so a test of what a join holds to passes on nothing, and a
  presenting entry point built on a `Config` alone draws on the terminal, not the
  window, page or Android view, which no test catches for a watched script or bot
  (`Run`, `RunScript` and `RunBot` fill `host` from the `Host` handed beside the
  `Config`). A test that presents builds its run with `newApp` on a `runConfig`, and
  one that builds a joiner as a join does goes through `configForJoin` into
  `newDriven`. `RunBot` and `RunScript` return counters alone: a test reads the
  world a driven run is built on through `drive`, whose `build` is handed the App
  and ends the run before it presents by returning an error
  (`TestABotAlonePlaysOneMapWatchedOrNot`), and a run's size from its journal's
  anchor (`journal.NewCapture().Anchors()`). A run that shows nothing reads its
  terminal off any standard stream still on it (`startedIn`): under `go test` there
  is none, and a test names one by swapping it.
- A bare `engine.NewWorld()` holds no resource its `GameContext` makes
  (`Resources.Player`, `Transient`, `Time` among them): engine code its tests run on
  one, as `PlayerCoder`'s do, guards nil, and a test of what such a resource holds
  builds the context.
- `engine.NewGameContextWithClock(w, 80, 40, ...)` takes the terminal's size; the
  map is what the status bar and rulers leave of it (79x36 there), so a test of a
  cell at an edge reads `Positions.Width` and `Height`.
- The two lints in `internal/system`
  ([Development §5](development.md#5-validation-and-tests)) read files and names,
  not behavior. `TestSystemDomainProfiles` reads a system's file, not its guards: a
  shared system that touches `Boost`, `Energy` or another D-13 store fails it even
  behind `ResolveOwnedCursor`, so what it wants of one stays where the store's owner
  reads it, as the square's boost cap and energy step ride `ShieldComponent`; it
  narrows a dual system by what its file creates (`PulseSystem` creating a cursor's
  pulse reads as player alone, so `WeaponSystem` fires the death wave); and a Shared
  system touching a Player-only store needs an allowlist entry with its reason
  (`"wall:Particle"`). `TestNoOrderDependentMapRange` matches a ranged identifier by
  name against every map-typed name in `internal/system`, so a local slice named
  `drains` trips on `ParticleSystem`'s map field: rename the local, or allowlist it
  with its reason. It lints `internal/fsm`, `fsm/std`, `engine`, `event` and others
  too (`lintDirs`), keyed by function name, so renaming an allowlisted function
  fails it.
- A new non-ASCII rune in a drawing package or a shipped scenario's TOML must be one
  the terminal module's atlas holds (`atlas.Hack()`), and only
  `go test ./internal/asset`, a package the change never touches, catches it
  ([Content §7](content-assets-and-tools.md#7-embedded-assets)). A rune it lacks is
  one Hack lacks: pick another, since nothing is regenerated in vif and only
  terminal's `tool/font-atlas` could draw it. The test reads every string in
  `internal/mode`, `app`, `help` and `prof` too, and a comment after code on its
  line as code, so a key nobody sees and that comment stay ASCII.
- A test that reads a shipped scenario skips, not fails, when it is missing (an
  `os.Stat` or `ScenarioPath` guard), so moving one under `wad/scenario/` passes
  green while testing nothing: run those tests with `-v` and read the SKIP lines,
  and search the `filepath.Join(..., "scenario", ...)` form beside the slash one.
- `os.UserConfigDir` reads `XDG_CONFIG_HOME` only on Linux and the BSDs, so a test
  setting it alone writes the developer's own files on macOS and Windows: point
  `HOME` and `AppData` there too and skip where `paths.UserRoot` still lies
  elsewhere, or write a `-config-dir` root instead. A store test never names
  `/dev/null`, which a broken refusal renames over as root: use a FIFO.
- A test is proven to pin its rule by undoing the rule. A mutation compiles in place
  of the files it changes under `go test -overlay <json>`
  (`{"Replace":{"<a file's absolute path>":"<its scratch copy>", ...}}`), in any
  package the test builds, so the working tree stays editable. A fix's own test,
  which names what the fix adds, is proven against the old rule written into the new
  files, since the old ones do not build under it. A mutation that survives is run
  against main's own tests in a `git worktree`, where surviving too makes it an old
  gap rather than a lost pin. One that only fails to build, a name left unused,
  proves nothing: keep the name read (`false && x`). One that deadlocks hangs where
  it should fail: run it under `timeout`, whose 124 is the test holding, and give a
  run past ten minutes `-test.timeout 0`. Two edits to one file go into one scratch
  copy: an overlay maps a path once, so a copy an edit keeps the last alone and the
  mutation survives for want of its other half. A check of an order among values a
  rule sets apart, as a throw by mass, survives its rule undone one seed in several:
  assert the margin the rule gives, not the order.
- A test of what two goroutines do in some order passes one run in several while its
  rule is broken: run it `-count=200` before trusting it, and its mutations against
  the whole package, where a neighbor's timing shows what one run hid. An overlay
  adds a file as it replaces one, so a scratch `_test.go` named into the package
  runs there and leaves the tree alone.
- The cadence tests (`internal/app/cadence_test.go`) run a shaped mesh on its
  virtual clock and are deterministic: one fails every run alone or never, so it is
  not load. A capture a few bytes larger or smaller reshapes every publication over
  a thin link: bisect, then print the host's `LinkMetric` and `Cadence()` each tick.
- A few `internal/app` tests over real sockets fail on main alone, rarely and more
  under `-race` or load (`TestAJoinerLandsInAGameWaitingForItsHostsStart`: `shared
  snapshot diverged` at its last parity, the two a tick apart); a failure there
  takes about 16.5 s, a 15 s socket wait running out. Before calling one a
  regression, build each tree's binary once (`go test -c`, with `-race` for a race
  only CI saw) and run the test alone in fresh processes, alternating main's and the
  branch's under the same load, near twice the CPU count: eight processes of one
  test on four CPUs failed a quarter of them where a quiet run never did. At five
  times the CPU count a socket join's catch-up is refused ("behind the session ...
  retry in a moment"), the harness's host ticking every 10 ms faster than the loaded
  joiner closes the gap, a refusal a production seat retries. Eight race processes
  starve a host to 11 to 18 ticks a second, under the game's 20, so a gate's 5 s and
  a test's 15 s end before a convergence floor of 60 ticks does: a join three relays
  deep then fails by load alone
  (`TestARunBehindARelaySeatsItsBotsAndRelaysForOthers`). A flake that appears
  after a merge can be older: count it in one quiet process at `-test.count=40` on
  the commit before and after. Run a new socket test once under `-race`: a second
  goroutine ticking one run passes `go test` and fails CI's race run.
- The race run reports two accesses only with no lock between them, and a lock
  both goroutines take in between hides the pair: a race load does not show is
  forced in a worktree copy, by a sleep that lands the read while the writer holds
  its own lock, ahead of its write. `internal/app` tests start no log sink, so a
  socket test that times out says nothing of why: put
  `fmt.Fprintf(os.Stderr, ...)` probes in a `git worktree` copy, build its race
  binary there and run it under the same load, keeping the branch clean, and probe
  after the wait has run out, since a dump ahead of the racing step moves it. A
  probe in `World.removeEntity` printing the stack when the entity is a cursor
  names whatever ended one without a despawn.
- A race CI's package run reports most runs can pass its test alone every run: the
  detector keeps four accesses an 8-byte word, overwriting one at random when full,
  so the writer's own later read can evict its write. An overlay that reads what the
  writer touches once after (`framePresentation.Flush`'s frames), or cuts its later
  reads, reports the pair every run. A goroutine parked in its select orders nothing
  for one reading its state, however long the wait.
- A viewer's player domain is compared with its host's a tick before, and only
  where no frame left changes waiting: after a calm, or on a cut's first frame,
  which is whole. A fight leaves some waiting in nine frames of ten, and by tick
  610 the fixture's game is in its storm, which turns every glyph to dust each time
  two of its circles collide, whoever stands still: one loaded run in sixty found
  no calm in 1,200 ticks. `TestASpectatorOfThePlayerDomainHoldsWhatItsPlayerHeld`
  awaits a calm in the game's opening alone, 63 to 110 ticks after its players
  stop, and reads a later starting point's first frame by standing its host on the
  tick that point is due, the first's plus `FeedSyncTicks`. An install into a
  viewer's world publishes no telemetry (`InstallPlayerWorld` does, out of cadence,
  which breaks its parity on `spatial|indexed_shared`).
- Tune a player frame's budget from its rows, not its bytes: count each store's
  rows set, gone and changed a tick, and a viewer's rows off its host's by store,
  before and after (netcode design §3.8). The bytes move ±15% between runs of one
  seed, as real sockets order a brawl, and
  `TestAFeedOverAFightReadsItsCost`'s host-to-guest figure from 2.4 to 20 kB/s.
- A bot run that hosts with no seat waits in its lobby, so `driveBot` returns only
  once `Membership.Bots` seats one or a guest joins.
- A loopback socket that reads nothing can stall what it sends itself: once it drops
  an in-window segment for want of memory and shuts its window, it takes each later
  segment of the other end as beyond that window, unread, window updates included,
  so its own writes stop for good once the other end's reader falls behind
  (`BeyondWindow` and `TCPWinProbe` in `/proc/net/netstat`, `snd_wnd` 0 in its
  `TCP_INFO`). A test's peer that reads nothing is a `net.Pipe`, which holds nothing
  (`TestAPeerThatReadsNothingDoesNotHoldTheReader`).
- A test reading what a run logs starts the process's one sink in a temporary
  directory (`vlog.Configure`, `Start`), `Shutdown`s it before reading and configures
  it back empty, and checks only strings its own flows made, a dial's own local port
  above all: another test's goroutines write to the same file. What the fleet
  publishes of it is `streamed` (`internal/app/serve_test.go`), by the aggregator's
  filters as `deploy/logwisp/aggregator.toml` sets them.
- A metric moved to another status group (`splitKey`) moves on every surface that
  reads groups by name, which `internal/status`'s own tests do not show: a session's
  replay tests compare `guestSurface` (`internal/app/replay_test.go`), which leaves
  out the groups the link wrote by their prefix, `network` and `event`, so a group
  split off under another prefix is compared there, and diverges. A new key is held
  by `internal/app`'s telemetry tests alone, which a system's own package never
  runs: a card takes 15 keys (`TestTelemetryGroupsFitOverlayCards`), so a key a kind
  a slot overflows `player.<slot>` and goes into one bitmask key or a card of its
  own, and one a fresh game sets at once, as `boost.lit` by a spawn's guard, is named
  among the bootstrap keys of `TestTelemetrySessionCountersReset`.
- A system's `SaveLocal` is the whole of it, an edge it remembers included: a
  journal opened mid-run replays on a boot of its own, which had the system see its
  own edges, then loads the record over that. One left out, as the kinds a boost
  system had seen lit, replays an end twice, and only where the journal opens past
  it: `TestARunAndItsBotsJournalMidSession` passed every plain run and failed CI's
  race run, whose slower clock opened the journal after a spawn's guard had ended.
  A copy made from the record after its source's edge is the unit test of it.
- A scenario guard on `player.<n>.x` reads the cell a tick late, the status being
  written as the tick ends: a test that moves a cursor and asserts the state the
  same tick proves nothing, so tick on before reading it.
- A run of `internal/app` builds some 1,800 Apps, 1,200 of them on the built-in
  scenario, so a millisecond in `newApp` is 1.8 s of its CPU. Most of its time is
  waits on clocks and sockets: App construction halved, 15.4 s of CPU to 7.7 s,
  took 2 s off its 166 s and 23 s off its 353 s under `-race`. Time a cost in the
  run by its cause before cutting it; a profile's share of the CPU is not it.
- A step a test takes a fixed count of ticks after starting a run on another
  goroutine holds only while that run builds slower than the ticks. A faster
  `newApp` linked a bot's seat inside `a.Tick(60)` under `-race`, and the menu then
  met a stranger's link and paused nothing: wait on the state the step needs
  (`Session().SeatsOnly`), and rerun the package under `-race` after any change to
  what an App costs.
- A presenting run (`ModeScript`, `ModePlay`, `ModeReplay`) builds an audio
  engine, and one whose services start opens the player the machine has.
  `AudioBackend: "null"` runs the mixer on no device, which a test of a recording
  needs; a test whose build may have no audio skips on `ModeScript.Audio()`.
- An overlay refuses a file under `GOMODCACHE`: a probe in a dependency goes in a
  copy of its module, named by a `go.work` outside the tree (`use` the checkout,
  `replace <module> vX => <the copy>`, `GOWORK=`). A probe names the test behind a
  call from its stack, the first function holding `.Test`, and a passing package's
  prints show only under `-v` or from its built binary.
- A closed listener's port is no refusing address: under `go test ./...` another
  package's listener can be given it and answer. Dial the near end of a held
  connection instead, which stays bound with nothing listening (vif-router's
  `TestEitherRouteRefusesBeforeDialing`).
- `startDoorFrontDoor`'s router holds one connection a session, released after
  its closing record is written: a test dialing one session again as its last dial
  closes is refused "carrying as many connections" under load, 7 runs of 96, and
  silently where its helper drops the dial's error. Give the router a place a dial
  (`TestTheRoutersRecordsNameNobody`).
- A link a host drops (`Disconnect`) leaves its port's `Connected` once its monitor
  takes the close in, after the refusal that dropped it is read: a test reading it
  gone at once failed 2 loaded runs of 128. A wait of `socketWait` proves nothing,
  the host giving a quiet link up itself seconds later: bound it under that
  (`TestAKeyOnAPlaceStillLinkedClosesOnlyALinkGoneQuiet`, a second).
- A package timed out names the test it stopped in, seldom the one that spent the
  time. Its serial tests run first, in file order, so the minutes a test parked in
  `t.Parallel` has waited in the dump date the serial run reaching it, and a jump
  between two of them is what ran between. `go test ./...` prints in package order:
  nothing after the slow package shows until it ends.
- A test playing a shipped bot model to its round's end pays for what the model
  learned: one outliving the cave's half hour ran 36,000 ticks, 99 s of
  `internal/app`'s 439 s under `-race` and twice that under load. Set the parsed
  graph's `Settings.RoundSeconds`. The package's other serial tests are a tail of
  240 at a median 0.4 s, their waits wall-clock; an App builds in 40 ms.
- A sleep for a run's loop to start holds only idle: a viewer's first tick came 9
  host ticks after its join, 19 under `-race`, 45 to 60 under load. Wait for the
  run to pass the tick its world was installed at, its tick being 0 until then,
  and prove the span read after it by mutation: over 40 ticks a pace held at its
  slowest passed, over 60 it fails (`TestAViewersClockKeepsStepWithItsFeed`).
- What a test leaves running is named by an overlaid `TestMain` that runs it,
  sleeps past its timers and writes `pprof.Lookup("goroutine")` at debug 1, which
  counts by stack. A redial's dials back off to 16 s, so its loop outlives the run
  that closed by that long and no more.

- A drone that takes another's place cancels it wherever the two hold a partial
  at one frequency, by how their takes happen to stand: the gold hum's swap for
  its resonance dipped 4 to 11 dB over 50 ms, one alignment in three badly. Read
  a swap at eight alignments, a tick apart, in windows of two of its root's
  periods: a scratch test overlaid into the audio module's package renders the
  bank's takes through its mixer (`go test -overlay`). Twins that beat against a
  held sound keep their beats in step only on one harmonic series (86.5 and 173
  Hz over 82.5 and 165); each 8 Hz off its own swung 3 to 12 dB by alignment.
- `journalRun` drives a replay script on a drawn seed, so what a script reads
  some ticks on holds only while the game went the same way: the pickup script
  read gold's wear twenty ticks after its jump, and on one seed in a thousand
  the first drain had landed on the sequence and ended it. Read what a script
  needs in the tick that brings it, and count such a flake over fixed seeds
  (`scriptConfig(seed)` in a scratch test): 600 runs of the test showed none.

## Locks

- The order is the world lock (`engine.UpdateMutex`, taken by `RunSafe`, not
  reentrant), then the membership's `sessionMu`, then converge's `Authority.mu`.
  Nothing floods the mesh under `sessionMu` or the world lock; a flood runs in the
  correction loop, between ticks. The session half of a run's config (`m.cfg`,
  `m.wiring`: addresses, name, policy, ceiling) changes on the run's driving
  goroutine alone, under both, so a reader elsewhere holds either: a handshake reads
  an offer's fields under `sessionMu` alone (`offerLocked`), a router's door builds
  its acceptor on each connection's goroutine (`relayAcceptor`), and a redial copies
  the whole config under the world lock (`JoinBase`), where `persistPlay` writes too.
- A flag a goroutine reads as it starts is raised before the call that starts it,
  and lowered again if nothing started: `Instance.Redial`'s dial loop may read
  `Authority.Redialing` before `Redial` returns, so `beginSuccession` and
  `redialRelay` raise their wait first.
- `World.CopyIn` overwrites `Config`, `Time`, `Player`, `Transient` and `View` whole,
  so a goroutine off the world lock (a bot seat, the drive loop, the correction loop)
  reads none of their fields, even one that never changes: the race detector flags
  the copy's write. Tests reach a play run's paths by switching a running App's
  `cfg.Mode` under `RunSafe`, so such a goroutine reads the copy of the config it
  started with instead.
- A player's setting the engine reads, as the camera edge, is a `World` atomic
  outside `Resources`, not a `Config` field: a copy a seek installs would put back
  the value it was captured with, and `livePlay` reads it off the lock. A replay's
  `player.adopt` must carry each such setting to the copy it presents (HUD, frame
  rate, camera edge), and the console's lines, or the viewer's are lost at the next
  seek. A setting only the speakers read sits on `engine.AudioResource` instead
  (`Pref`, `Bed`), which `system.HandOverAudio` moves whole to the copy; what its
  system last sent the engine goes over in that system's `takeOver`.
- `parameter.Sfx` is written by every App's `AudioService.Start`, and tests run
  several Apps in one process, a viewer's `Loop` starting beside a host that
  ticks. Code that runs every tick reads none of it, or CI's race run halts on
  the pair: a drone names its sound instead (`parameter.SoundHum`).

## Docs

- Nothing checks a doc link's file or anchor, or a backticked name, so a broken one
  outlives sweeps. After editing links or headings, run a short script that slugs
  each heading as GitHub does (lowercase, punctuation and `§` dropped, spaces to
  hyphens) over every `*.md`; its only false hits are `machine-design.md`'s
  `New[S, C](observe)` and `Decode[A](raw)`, and this note quoting them. A renamed
  or removed identifier outlives a sweep that reads prose: list every backticked
  name and path in the docs and look each up in the sources (a `go/parser` pass
  over this module and those it requires, and the words of every file but Markdown
  for flags, keys and tags); a name found nowhere is stale. A row added to a code
  table (`LootSpecs`, `StatusSpecs`, `CombatAttackNames`) leaves the docs that spell
  its members or their count stale, the FSM and telemetry references and the term
  index above all: search them for two old members side by side.
- Code, docs and scenarios spell American; `codespell --builtin en-GB_to_en-US`
  finds what slips in. Its hits that stay are Actions' `cancelled()` and the tests
  proving a `colour` key and a `programme` field refused, as `Materialise` is; it
  passes over ARIA's `aria-labelledby` and `sandbox/3d`'s `disc`, a discriminant.

## Git and branches

- A path holds none of `\ : * ? " < > |`: Git for Windows will not check the
  repository out, and Go's module zips refuse it on every system (`go install`,
  `go get`, pkg.go.dev). A systemd unit named for a path spells a dash `\x2d`, so
  a path a unit mounts has none
  ([Fleet deploy §7](kube-docker-deploy.md#7-the-nodes-log-tmpfs)).
- A cloud checkout is shallow (`git rev-parse --is-shallow-repository`): `git log
  -S` names the boundary commit as a line's origin, and
  `git fetch --deepen=3000 origin main` reaches the rest.
- `git checkout <file>` to take back one line takes the file's whole uncommitted
  work with it: undo a line with an edit, and commit a checkpoint before a long
  tuning run.
- A session pushes only its own branch. A rebase its owner asked for, or a merged
  PR's branch started again from main, goes up with
  `git push --force-with-lease=<branch>:<its remote head>`; a force push with no
  lease was refused. A merged branch gone from the remote takes a plain push, so
  that is tried first.
- An agent's `git rm` stages its deletions in the checkout it shares, and the
  parent's next `git commit` takes them with another agent's work: a commit that
  does not build alone. An agent deletes with `rm`; the parent commits by path
  (`git commit -- <paths>`).
- A sub-agent's worktree lies inside the checkout, under `.claude/worktrees`: keep
  it out of commits (`.git/info/exclude`) and out of a search
  (`--exclude-dir=.claude`), and name the checkout in every command, as a `cd` into
  the worktree moves the shell there.
- A rebase replays each commit on main as it stands, so what the branch's merges of
  main settled comes back as conflicts, and what a merge commit changed beyond them
  is lost. Merge main on a scratch branch first: the rebase is done when `git diff
  <rebased> <scratch>` is empty and `git rebase -x 'go build ./...' origin/main`
  passes each commit.
- A lixenwraith repository is SHA-256, as vif is, but an empty one clones as SHA-1:
  `GIT_TRACE_PACKET=1 git ls-remote origin` shows the remote's `object-format`, and
  `git init --object-format=sha256` remakes the clone before its first commit. Its
  first push becomes its default branch, so no PR has a base until `main` exists.
