# Package Map

This document is the medium-level map between the high-level containers in
[Architecture overview](architecture.md) and individual implementation files.
It focuses on production packages first, then reusable libraries and tools.

## Topics

Search this file for the word you came with (`grep -n -i netcode
doc/package-map.md`). Its topic below names the documents that explain it, in
reading order, and every package that carries the topic lists it under Packages at
a glance. A single term is looked up in `doc/term-index.md`.

- **startup**: a run from its flags to its exit: the kinds of run (play, host, join,
  serve, replay, script, bot, check), the loop and shutdown. `doc/architecture.md`,
  `doc/runtime.md`, `doc/development.md` §4.
- **ecs**: the engine the game runs on: entities, components, systems, events and
  the tick. `doc/ecs-and-events.md`, `doc/runtime.md` §5, `doc/architecture.md` §5,
  §6 below.
- **gameplay**: what a player does and meets: typing, energy and heat, weapons,
  collectibles, combat. `doc/gameplay.md`, `doc/combat.md`.
- **species**: the enemies, their AI, and how they move, choose and adapt.
  `doc/gameplay.md` §8, `doc/machine-design.md`, `doc/navigation-design.md`,
  `doc/ai-physics-and-evolution.md`.
- **maps**: walls, mazes, caves and the grid of cells everything stands on.
  `doc/gameplay.md` §9, `doc/position-package.md`, `doc/navigation-design.md`.
- **scenario**: the TOML a game mode or level is written in: regions, states,
  actions, guards, behavior programs, loot, maps and macros.
  `doc/fsm-and-configuration.md`, `doc/fsm-reference.md`, `doc/toml-macros.md`,
  `doc/machine-design.md` §6, `doc/tutorial.md`.
- **input**: the controls: keys, mouse and touch read as vi-style modes and
  commands, and keymaps. `doc/input-and-modes.md`.
- **ui**: the menu, help, console, status bar and overlays. `doc/config-menu.md`,
  `doc/native-menu.md`, `doc/rendering.md` §9, `doc/input-and-modes.md` §9.
- **rendering**: the graphics, from the world to cells on a screen: the compositor,
  renderers, color modes and effects. `doc/rendering.md`.
- **audio**: sound effects and the music that follows the player's pace.
  `doc/audio.md`, then the audio library's own `doc/audio.md`.
- **netcode**: one game shared over a network: what crosses the wire, how a guest
  is corrected, who holds authority and how it moves on. `doc/multi-player.md`
  first, `doc/netcode-design.md`, `doc/domain-design.md`,
  `doc/services-and-networking.md`, and `doc/netcode-package.md` for how it is to leave
  the game.
- **multiplayer**: online play as players meet it: host, join, relay, watch, leave,
  the lobby and games on the local network. `doc/multi-player.md` §5,
  `doc/services-and-networking.md`, `doc/auth-session-design.md`.
- **auth**: who may join: admission, passphrase doors, accounts and tickets.
  `doc/auth-session-design.md`.
- **fleet**: game servers on K3s, the router and the site's lobby.
  `doc/kubernetes-fleet.md`, `doc/kube-docker-deploy.md`, `deploy/runbook.md`,
  `tool/vif-router/README.md`.
- **replay**: deterministic runs: journals, replays and authored tick scripts.
  `doc/logging-and-diagnostics.md`, `doc/runtime.md`, `doc/development.md` §4.
- **diagnostics**: logs, telemetry, status snapshots, the profiler and the flight
  recorder. `doc/logging-and-diagnostics.md`, `doc/telemetry-reference.md`.
- **bots**: bots that play as players: graphs, networks and learning.
  `doc/bots.md`.
- **platforms**: the terminal, the desktop window, the browser, Android and Windows,
  and what each build holds. `doc/multi-platform.md`, `doc/packaging.md`,
  `android/README.md`.
- **config**: `vif.toml`, the configuration roots and where each file is found.
  `doc/filesystem-layout.md`, `doc/config-menu.md`.
- **content**: the text players type, the files built into the binary, and images.
  `doc/content-assets-and-tools.md`.
- **math**: vectors, geometry and physics. `doc/ai-physics-and-evolution.md`,
  `doc/position-package.md`, then the vmath module's own `README.md` and
  `doc/design.md`.
- **build**: generated code, the Makefile, tests, CI and the tools.
  `doc/development.md`, §6 below.

## Packages at a glance

A line a package: its path, its topics, and what it does in plain words. §4, §5
and §9 give each one's responsibility and boundaries in full.

- `cmd/vif` (startup, config, platforms): the `vif` command; reads the flags and
  `vif.toml`, then starts the run asked for.
- `internal/app` (startup, netcode, multiplayer, replay): builds a game and runs it:
  the world, its services and loop, with its session, journal and corrections in
  the three packages below it.
- `internal/app/internal/config` (startup, config): what a run is configured with,
  and the rules a configuration must pass.
- `internal/app/internal/corrector` (netcode): takes and installs copies of the
  shared world, which is how a guest is corrected.
- `internal/app/internal/membership` (multiplayer, netcode, auth): a run's place in
  a session: hosting, joining, relaying, watching, leaving, and the places players
  come back to.
- `internal/app/internal/scribe` (replay): a run's journal: starts and writes it,
  replays and rewinds it.
- `internal/converge` (netcode, multiplayer): who leads the shared game, how the
  lead passes on when its holder goes, and how often each guest is corrected.
- `internal/content` (content): the text players type: loads, cleans and hands it
  out.
- `internal/asset` (content, scenario, config): every file built into the binary:
  the fallback campaign, keymaps, the default `vif.toml`, bot graphs, the audio
  bank, splash faces.
- `internal/component` (ecs): the data an entity carries, such as its position,
  health or weapon, with no logic.
- `internal/core` (ecs): small types every package shares: entity ids, modes, code
  blocks, crash support.
- `internal/engine` (ecs, maps): the game world: entity storage, resources, clocks,
  the tick scheduler and the world lock.
- `internal/event` (ecs, scenario, netcode, replay): the events systems and
  scenarios send each other, their payloads, and the queue that delivers them.
- `internal/fsm` (scenario): the state machine a scenario's TOML becomes, and its
  loader.
- `internal/fsm/std` (scenario, bots): the standard actions and guards a scenario or
  a bot graph uses, over a small host interface.
- `internal/fsm/dialect` (scenario, bots): the TOML rules scenarios, bot graphs and
  behavior programs share: comparisons, typed arguments, guard trees.
- `internal/gen-manifest` (build, ecs): the code generator that writes the
  manifest's `*_gen.go` files.
- `internal/help` (ui, input): the help overlay's topics, built from the live key
  bindings.
- `internal/input` (input): turns key, mouse and touch events into commands; reads
  keymaps.
- `internal/bot` (bots): bots: their graphs, what they sense, what they press, and
  how they learn.
- `internal/behavior` (scenario, species): behavior programs, the species a
  scenario defines in TOML, compiled to state machines.
- `internal/journal` (replay): records and replays a run's input; fuzz input and
  authored tick scripts.
- `internal/lifecycle` (fleet, multiplayer): when a dedicated server's session
  starts, waits, empties and ends.
- `internal/manifest` (ecs, scenario, build): the list of every component, system
  and renderer; the FSM bridge (`fsm_bridge.go`) that ties a scenario's actions and
  guards to the game; and what `-schema` prints.
- `internal/mode` (input, ui): carries out the player's commands: motions,
  operators, search, macros, undo, the command line, the console and the menu.
- `internal/parameter` (gameplay, species, audio): the game's tuning numbers.
- `internal/parameter/visual` (rendering): the characters, colors and shapes the
  renderers draw with.
- `internal/paths` (config): where configuration and state files live; reads and
  writes `vif.toml`.
- `internal/resource` (config, scenario): finds scenarios, keymaps, corpora, audio
  documents and bot graphs in the configuration roots, and checks them (`-check`).
- `internal/pattern` (content, rendering, maps): turns `.aimg` images into wall
  cells or a vision's picture, and draws rock.
- `internal/prof` (diagnostics): the built-in profiler.
- `internal/probe` (fleet, diagnostics): a dedicated server's `/health` and
  `/metrics` endpoint.
- `internal/profile` (gameplay, species): per-kind tables: combat, contact damage,
  collision, homing, mass, and the code species' drops.
- `internal/render` (rendering): the compositor: cell buffers, blending, color modes
  and the renderer interface.
- `internal/render/renderer` (rendering, ui): every thing drawn on screen, a
  renderer each: entities, effects, the status bar and overlays.
- `internal/service` (startup, platforms): starts and stops the I/O a run uses:
  files, the terminal, content, audio and the network.
- `internal/siteapi` (fleet, auth, multiplayer): asks a site's router for a session and
  what it offers, and registers an account and signs in and out there.
- `internal/snapshot` (netcode, replay): the format of a copy of the shared world,
  and how two copies are compared.
- `internal/status` (diagnostics): the metric registry, per-player numbers and the
  flight recorder.
- `internal/system` (gameplay, species, ecs): the gameplay systems, a file a
  mechanic, run in order each tick.
- `internal/vlog` (diagnostics): the logger.
- `pkg/position` (maps, math): the map's spatial index: what stands in each cell,
  line of sight and searches for free space.
- `pkg/network` (netcode, multiplayer): messages over TCP or WebSocket, connections,
  the spectators' feed and finding games on the local network.
- `pkg/network/session` (netcode, multiplayer, auth): the session protocol: handshakes,
  admission, rosters and the messages a session sends.
- `pkg/fetch` (platforms, fleet): one request to a website, through the page's own
  `fetch` in a browser and Go's HTTP client elsewhere.
- `pkg/linkpace` (netcode): measures each link, and sets how often its guest is
  corrected.
- `pkg/machine` (species): the state machine each entity of a species runs.
- `pkg/maze` (maps): maze generation.
- `pkg/cave` (maps): the side-scroller's cave walls.
- `pkg/navigation` (species, maps): how species find their way: flow fields,
  route graphs and a runaway's search out from itself.
- `pkg/websocket` (netcode, platforms): the WebSocket protocol, as client and
  server.
- `android/` (platforms): the Android app, a module of its own.
- `script/` (build): end-to-end checks that need a built binary, and scripted
  sparring partners.
- `tool/blend-tester` (rendering, build): tries blend modes and palettes.
- `tool/font-editor` (rendering, build): edits the splash screen's bitmap faces.
- `tool/go-findfunctab` (platforms, build): a patch and its build, for a Go
  toolchain whose Wasm builds leave out the function lookup table.
- `tool/go-wasmthreads` (platforms, build): a patch and its build, for a Go
  toolchain whose `js/wasm` builds run goroutines on several threads.
- `tool/hierarchy-map` (build): picks Go source to hand a language model as context.
- `tool/http-server` (platforms, build): serves the browser build on this
  machine's loopback alone (`make serve`).
- `tool/vif-router` (fleet, multiplayer, auth): the site's session router: creates
  games on request and routes players to them.
- `tool/vif-log` (diagnostics, replay): views session logs and replay journals.
- `tool/vif-settings` (config): brings an older `vif.toml` or `keymap.toml` up to
  date.
- `wad/` (scenario, content): the files installed beside the binary: scenarios, a
  corpus, wall and vision images.
- `web/` (platforms): the page the browser build runs in.
- `deploy/` (fleet, platforms): the session image, K3s objects, node scripts and
  packaging files.
- `sandbox/` (build): prototypes, experiments and benchmarks, none of them part of
  the game.

## 1. Application package topology

```mermaid
flowchart TD
    Vif["cmd/vif"] --> App["internal/app"]
    Vif --> Resource["internal/resource"]
    App --> Resource
    App --> Converge["internal/converge"]
    App --> Corrector["internal/app/internal/corrector"]
    App --> Scribe["internal/app/internal/scribe"]
    App --> Config["internal/app/internal/config"]
    App --> Membership["internal/app/internal/membership"]
    Scribe --> Corrector
    Membership --> Corrector
    Membership --> Scribe
    Membership --> Config
    Membership --> Converge
    Converge --> Snapshot["internal/snapshot"]
    Corrector --> Snapshot
    App --> Snapshot
    App --> Services["internal/service"]
    App --> Runtime["engine, input, mode, bot, FSM"]
    App --> Assembly["manifest, systems, renderers"]
    App --> Journal["internal/journal"]
    Scribe --> Journal
    App --> Supervised["internal/lifecycle, internal/probe"]
    Journal --> Streams["record, replay, fuzz, authored scripts"]
    Services --> External["terminal and I/O capabilities"]
```

`internal/app` is the composition root. Other packages should not construct an
entire game runtime or depend back upward on it; the run types nested under it read
the run through a seam it implements, and its tests drive them through whole runs.

## 2. Simulation package topology

```mermaid
flowchart TD
    Scheduler["internal/engine scheduler"] --> FSM["internal/fsm"]
    Scheduler --> Events["internal/event"]
    Scheduler --> Systems["internal/system"]
    Systems --> ECS["engine, component, core"]
    Systems --> Algorithms["pkg navigation; lixenwraith/vmath, audio, genetic"]
    ECS --> Position["pkg/position"]
```

The system package is intentionally broad: each file is a gameplay system, and
the generated manifest supplies construction order. A system's file serves only
its own system: no other system calls its functions or reads its fields, the
timer slot's `armTimer` and `timerRunning` aside. Shared mechanics move downward
into focused packages, or into a file that declares no system and takes the world
it works on: `blast.go`, `interaction.go`, `speakers.go`, `sweep.go`, `targeting.go`
and `telemetry.go`, the list `helperFiles` in `internal/system/domain_test.go`
pins. A system that takes more than one file names the others after the one that
declares it (`<file>_<part>.go`), by which the suite there credits them
(`systemFiles`). Systems otherwise communicate through ECS data and events: a
species that must refuse hits sets a ward status combat reads, rather than calling
combat.

## 3. Presentation and interaction topology

```mermaid
flowchart TD
    Presentation["app.Presentation: terminal, window, page or Android view"] --> Input["internal/input"]
    Input --> Mode["internal/mode"]
    Mode --> World["internal/engine World"]
    World --> Renderers["internal/render/renderer"]
    Renderers --> Buffer["internal/render"]
    Buffer --> Presentation
```

Input parsing is engine-independent; mode routing is engine-aware. Rendering
reverses that direction: renderers read engine state and write only to the
render abstraction, while the orchestrator owns the presentation's surface.

## 4. Production package responsibilities

| Package | Responsibility and boundary |
|---|---|
| `cmd/vif` | Flags and the one help table that also renders `doc/vif.6` and the shell completions in `deploy/package/`; `vif.toml` defaults; logging/journal/runtime-capture setup; play/serve/replay/script/bot/check/schema selection; the session request a `-join` site answers; process exit policy. |
| `internal/content` | Immutable corpus model; root-directory load; plain-text sanitization and authored TOML blocks; corpus cursor. Internal because it depends on game `core.CodeBlock`. |
| `internal/app` | Negotiate startup sessions, compose play/headless/replay/script/server Apps, seat bots and relay their links, drive frame/input/playback/script loops and replay checkpoints, capture and install the shared world, open a journal where a run stands, verify anchor/config identity, and run a dedicated host's lifetime and probe. A presenting run presents through the host's `Presentation` and speakers (`app.Host`), the terminal when the host supplies none. It owns the world and the lock over it; the authority protocol that reads and writes that world lives in `internal/converge` and reaches it only through the `converge.Instance` seam this package implements: the correction glue, `corrector.Corrector`, over the world and the capture encoder, and the run's place in its session, `membership.Membership`, beside it. The journal and its replay are `scribe.Scribe`'s. Each of the three reads the run through one interface, and `App` is what is left: construct the world, wire the services, run the loop, and play the runs its seats are, whose journals it serves. |
| `internal/app/internal/config` | What a run is configured with that needs nothing of the run: the runtime shape, `Mode`, and its predicates (`Presents`, `Driven`, `Serves`, `OwnsGeometry`, `OwnsInput`, `Audio`, which reads the build's audio capability); `Config`, its session half `Membership` and the `PlaceStore` its places outlive the process in; and `Config.Validate`, the rules a `Config` is held to in this build whichever run it is, to which `internal/app`'s `runConfig.Validate` adds those a run's wiring relaxes or adds (a script's or bot's run, a seat). `internal/app` aliases the types and their constants. It imports the option types its fields hold and what its rules parse with (`engine`'s viewport floor, `vlog`'s scopes, `pkg/network`'s endpoints), and nothing that builds a run. |
| `internal/app/internal/corrector` | The correction glue over one run's world: capture, verify, stage, project and install the shared world over the world and the capture encoder, write a world in place and journal what it moved, and the status cells and carriers a checkpoint and a journal's opening read the same way. It reads the run through `corrector.Run` alone (`correctionRun` in `internal/app`) and resolves a capture into a `Staging` world only the run can build, a headless App of its seed, scenario and corpus. |
| `internal/app/internal/membership` | A run's place in its session: hosting (`host.go`), the lobby and the start gates (`lobby.go`), who a door gives a place (`admission.go`) and how it is left (`departure.go`), a joiner brought into a world that runs (`midrun.go`), the session a run dials (`dial.go`) and joins (`join.go`), its capacity, keys, offer and ports (`session.go`), what the run's doors ask of a dial (`credential.go`), the relay desk, the doors a run serves beside its port's own (`door.go`), the roster (`roster.go`), the keys a player comes back under (`place.go`) and the Wraiths of whoever is away, the bots a run seats, the audience a host's feed is copied to and the run of a viewer that only watches one (`watch.go`), the run's part in finding games on the local network (`nearby.go`), what its player asks of a site (`site.go`), leaving and forking (`leave.go`), the operator's commands (`control.go`), and the half of `converge.Instance` the protocol moves. It holds the run's session half (`Membership` and its wiring's, `membership.Wiring`) and reads the rest of the run through `membership.Run` alone (`membershipRun` in `internal/app`), which also plays a seat's run and builds the run that replaces this one from a `RestartAsk`; a join it dials (`JoinDial`) prepares against a copy of the run's configuration (`JoinBase`). It refuses with the scribe's `ErrRunReplaced` as a journal start does. |
| `internal/app/internal/scribe` | A run's journal: start, stop and serve a journal asked for mid-run, write the opening (the shared world against a twin's boot and the run's own side) and adopt what its replay leaves, build and verify the anchor, write an opening over a replay, and read and restore a rewind's checkpoints. It reads the run through `scribe.Run` alone (`scribeRun` in `internal/app`) and opens a journal against a `Twin`, the settled headless replay of the anchor only the run can build. |
| `internal/converge` | The authority protocol: which generation of the session this instance is part of and who is authoring it, the succession that moves authorship when the author goes, the adaptive per-link correction cadence a host publishes, the selective manifest/page exchange that makes a converged link cost hashes, the install a guest commits between two ticks, slow-participant eviction, the answers a relay serves the participants behind it, and the listening port and succession chain a survivor dials down. It holds no world: `converge.Instance` is the whole of what it asks the run for, and every method on it takes the world lock itself except `CaptureSharedLocked` and `IndexSharedLocked`, which `TickClosed` calls from inside a tick — which is also what lets its own criteria drive it against a stub world instead of a composition root. |
| `internal/asset` | Every embedded shipped file — the fighter campaign a run falls back to, tutorial corpus, the default and vim keymaps and `vif.toml`, shipped bot graphs, the audio bank (`audio/bank`: sound effects and music), the source-archive version stamp — plus the splash bitmap faces. The module's only package with an `embed` directive; the instruments the bank plays are the audio module's `bank`, and the cell font the terminal module's `atlas`. |
| `internal/component` | Pure ECS component data, enums/masks and per-kind tables; logic over them lives in the owning system (exceptions in [ECS](ecs-and-events.md#4-component-catalog)). `PositionComponent` is `position.Point`, vmath's flat cell coordinate, and `engine` stores it in the rows beside the spatial index. |
| `internal/core` | Small shared value types, entity ID and replication domain, modes, code blocks, the deterministic dependency resolver `service` orders its lifecycle with and `engine` checks the system graph with, crash and stderr-capture support. |
| `internal/engine` | World, typed stores, the position binding (the rows, and `pkg/position`'s index with the wall entities as its blocks and the rock as its surfaces), resources, game context/state, pausable/manual clocks, time control, scheduler, locking, world copies, the shared-world state and paged delta a capture is built from, the shared-death prediction ledger, the roster/control re-derivation an install performs over the cursor store, the player frame a spectator of the player domain is sent (`PlayerCoder`), and the check a peer's decoded world and that frame's rows pass before they are written. |
| `internal/event` | Event catalog/payload registry, the names an authored payload's enum fields take, replication classes and the wire predicate, producer origins, replay record/anchor schema, the MPSC queue and its wire-sink hooks, crossing frame encoding, handler router, pooled/batched payload support. |
| `internal/fsm` | Generic hierarchical, parallel-region machine; TOML graph loader with macro expansion; transitions, delayed actions, variables, per-region trigger masks, system policy, capture import/export, and optional transition/region observation hooks. |
| `internal/fsm/std` | Reusable HFSM actions/guards and the `Host` capability set. It does not import the game engine. |
| `internal/fsm/dialect` | What the scenario machine, bot graphs and behavior programs share of their TOML: the comparison `Op`, the strict typed decode of an argument table, the `Names` an enum field takes, the `And`/`Or`/`Not` guard tree, the vocabulary entries `-schema` lists, and the `Fault` a load refuses, by file and key path. A leaf over `lixenwraith/toml`. |
| `internal/gen-manifest` | The `go generate` program behind `internal/manifest`: reads `definition.go`, the event catalog and the input enums, the component fields and their `in` ranges, and writes every `*_gen.go` file (§6). |
| `internal/help` | Projects the live key bindings into the help overlay's topics. A leaf over `internal/input`. |
| `internal/input` | Terminal-event parser, semantic intents, the keys a scenario captures, keymap override decoding, upgrading and merging; the default document comes from `internal/asset`. It does not import the ECS. |
| `internal/bot` | Bot graphs: parse and validate a bot document, the vocabulary of actions and guards over the bot's own world, the driver that feeds a graph the events its instance dispatched during the last step, releases its intents through the router at the graph's rate and keeps its score, a graph's network policies with their sensors, and the learners that evolve their weights over `lixenwraith/genetic` a round at a time. Engine-aware like `mode`; it imports neither `app` nor `converge`, and writes the world only through intents. |
| `internal/behavior` | Behavior programs: the strict decode of a program and its `[prototype]`, the `Vocabulary[C]` registry a host fills with its verbs, flags, movement and entry hook, and `Compile`, one `pkg/machine` graph a program and species IDs from `SpeciesDataFirst` in sorted-name order, with the loot kinds and drop tables the entry's `[loot]` and `[drops]` declare. It reaches no world: `internal/system/behavior.go` binds the game's verbs ([Behavior machines §6](machine-design.md#6-data-species)). |
| `internal/journal` | Runtime-agnostic deterministic-run machinery: recording lifecycle, in-memory capture, rotated JSONL loading, replay ordering/payload decoding, seeded fuzz input, and versioned authored tick scripts. Drivers depend on narrow target interfaces and never import `internal/app`. |
| `internal/lifecycle` | The allocated session's lifetime policy: a pure state machine over an injected clock turning roster observations into a phase (unstarted, waiting, occupied, vacant, draining, expired), a deadline, and whether a dial may still be admitted. It opens nothing, reads no roster, and terminates nothing — the run supplies the observations and acts on the phase. |
| `internal/manifest` | Authoritative component/system/renderer lists, the simulation fingerprint two participants must share, capability-split generated builders, the declared system dependency graph, game binding for the generic FSM, and the JSON schema `-schema` prints for authoring tools. |
| `internal/mode` | Mode ownership, intent execution, motions/operators/search, mouse handling, macros, command mode, the console and the configuration menu, undo/history. It reaches the run's session through `mode.Session` alone, which `internal/app` implements and hands its `Router`. |
| `internal/parameter` | Gameplay tunables, timing, priorities, effect/audio tuning, and navigation/genetics settings; the words commands and flags share, as `:bot` and `-bot` do. |
| `internal/parameter/visual` | Renderer-facing characters, masks, palettes, gradients, shapes, the bodies truecolor renders species as, and post-process settings. |
| `internal/paths` | Platform config-root and user-state discovery, categorized resource names, and the `vif.toml` settings, the one file it reads. |
| `internal/resource` | Resolve the scenario, keymap, corpus, a root's bank documents and audio overrides, and bot graphs against the config-root precedence rule; read a scenario whole into the digested canonical form a session serves a joiner; validate what those paths resolve to, every bot graph in the roots and embedded included, for `-check`; and write the player's own keymap back up to date as the process starts. |
| `internal/pattern` | Convert a dual-mode `.aimg` asset into wall spawn cells or the samples a vision scales, and stone art: a rock cell's glyph and colors as a pure integer function of a preset, a seed and the cell. It reads no world and draws into no buffer. |
| `internal/prof` | Profiler: per-module wall time on the tick, event and render paths, process CPU/memory/GC/I/O sampling, and pprof CPU, heap and mutex profiles and execution-trace captures. Publishes into the status registry; three atomic loads per timed call while off. |
| `internal/probe` | The supervised run's HTTP endpoint: `/health` and `/metrics`. Standard library and `internal/status` only, and stateless — a snapshot function supplies the run's answer and a status registry supplies the metrics, so the run decides what its words mean and this decides only how to say them. |
| `internal/profile` | Per-kind tables indexed by kind: the combat attack matrix and species contact damage, collision, homing and mass profiles, and the code species' drop tables a scenario's tables fall back to. |
| `internal/render` | Render context, coordinate transforms, compositor buffer, blend modes, finalizers, text-console palette detection and the quantizer that maps a 256-color frame to its sixteen colors, renderer interface/orchestrator. |
| `internal/render/renderer` | Concrete visual projections of components/resources, UI, post-process passes, and flow/graph debug overlay. |
| `internal/service` | Dependency-ordered lifecycle hub and mode-selected adapters for categorized files, terminal, content, audio, and network transport. |
| `internal/siteapi` | The client of a site's HTTP API at `/vif/api`: the session request a `-join` site or the menu makes, the scenarios a site offers one, the other routes to a link's session that a dial whose own does not answer asks for (`Config.Listed`), and an account's registration, sign-in and sign-out, the credential derived here. It opens no session: a caller dials the link it returns. |
| `internal/snapshot` | Shared-capture wire model: the capture and its header, the compressed JSON envelope, the correction manifest with its pages and section hashes, the selective shard set, and what moved near a participant — none of which reads a world. Also the comparison surface: the key filters, the line format and diff, the per-store digest, the assembled shared and whole-instance line sets, and the capture/correction telemetry cells. The surface readers take the caller's world lock and never acquire one. |
| `internal/status` | Registered atomic metrics closed by `Freeze`, per-slot player metrics and the bare key that mirrors this instance's own slot, sorted/grouped snapshots, duration formatting, and the tick-sampled flight recorder. |
| `internal/system` | Gameplay mechanics and event handlers. Systems are constructed from the manifest and run in priority order; `behavior.go` runs every species a scenario's behavior programs define. |
| `internal/vlog` | Build-tagged logger facade: levels, scopes, correlation stamps, correlated sets, standalone files, crash flush, and the ungated journal files, one per journal; no-op on WASM/`novlog`. |

## 5. Reusable `pkg` libraries

```mermaid
flowchart TD
    Game["internal systems and tools"] --> Nav["pkg/navigation, maze and cave"]
    Game --> Position["pkg/position"]
    Game --> Link["pkg/linkpace"]
    Game --> Machine["pkg/machine"]
    Game --> Session["pkg/network/session"]
    Game --> Network["pkg/network"]
    Session --> Network
    Game --> Socket["pkg/websocket"]
    Game --> Fetch["pkg/fetch"]
```

| Package | Public purpose | Important coupling |
|---|---|---|
| `pkg/position` | A map's spatial index and the geometry over it: the dense grid of cells, two classes to a cell, the blocks (cells an occupant blocks for a mask, a plane of bits a mask) and the surfaces (a height a column with a solid side) a query answers from, the log of the cells whose answer changed, and the free-area, line-of-sight and ray searches ([Position package](position-package.md)). | `lixenwraith/vmath` only; the entity is a type parameter, and the cell aspect and which occupant is a block come from the caller (`engine.Position`, whose walls and rock they are). |
| `pkg/network` | Framed messages over TCP or WebSocket (the browser's own socket on `js/wasm`), deflated per link once a handshake opens the stream; the accept and dial transport with its handshake budget and the hooks a session's handshakes plug into; the port a simulation drives and what else one may do (`Port` and the interfaces beside it); its tick-drained inbound queue, bundled sends and the link probe it answers itself; an in-process mesh with shaped links; chunked bodies; crossing fences; session addresses and TLS; the feed, one stream of records written once, with the hub that copies it to every subscriber from its newest starting point, the repeat of a feed read from elsewhere and the port a viewer drains it through; the local network's `Discovery`, the beacon a host announces its session with and the probe that finds one; and `Limiter`, the keyed table a budget is counted in. | Standard library, `pkg/linkpace` and `pkg/websocket`, and `golang.org/x/sys` for Windows' error codes. It knows no kinds and no game: `Kinds` is the session layer's table over the kind byte, and the handshakes, the timing and the kinds come from its caller's `Config`. |
| `pkg/network/session` | The session layer over `pkg/network`: the join and peer-link handshakes with their previews, offers, rosters, proofs and refusals, the relayed join a guest serves, the watch dial a spectator makes and the starting point its feed begins from, the kinds a session exchanges and the table a link reads them by, the authority term, succession rule and chain, the build identity, the per-address admission budget, the constants a session counts and waits by, and the configuration filled from them: the link's defaults, timing and kinds, and the mesh it tests on. | Standard library, `pkg/network` and `lixenwraith/auth`. An offer carries its program's anchor as bytes, a dial asks its caller for a session's other routes (`Config.Listed`), and the five constants a program counts by too are held equal where it compiles; vif imports it as `network`, as it imports `pkg/network` as `link`. |
| `pkg/linkpace` | Per-peer link estimation (round trip, jitter, delivery rate, saturation) and the bounded controller that turns it into a correction cadence and keyframe interval inside a convergence floor. | Standard library only, deliberately: the package cannot see a world, an event or a component, which is what makes "network timing may not enter the simulation" (D-24) structural rather than remembered. |
| `pkg/machine` | Per-entity state machines: an `Instance` a component carries (a state, its elapsed time, its entry's duration), and an immutable `Graph` built and validated once from typed hooks and stepped in fixed phases. | Standard library only: hooks reach the world through their host, by the context it passes or as its methods, and the host writes the state's flags to its components; `SwarmSystem`, `QuasarSystem`, `StormSystem` and `BehaviorSystem` are its hosts ([Behavior machines §2](machine-design.md#2-runtime)). |
| `pkg/maze` | Recursive-backtracker maze generation, rooms, braiding, and solution data. | Standard library only, with its own `Point` and a default seed restating `vmath.Golden64`; surfaced through wall/maze events. |
| `pkg/cave` | Side-scrolling cave profiles: each column's ceiling and floor rows as a pure integer function of its index and seed, from smoothed value noise, a snaking channel or jagged fractal walls, rough-rock detail, a ramp from a centered mouth or open map and an opening that widens it from a column on. | Standard library and `lixenwraith/vmath`'s seed mix; surfaced through `EventCaveStart` and `EventCaveOpen`, which `WallSystem` lays and scrolls. |
| `pkg/navigation` | Flow fields, recompute caches, flow steering, composite passability, multi-route graphs, the flee search. | Owns its route-graph tuning; wall access is callback-based. |
| `pkg/websocket` | RFC 6455 as a byte stream: the version-13 upgrade as client and server, binary frames, ping, pong and close. | Standard library only. `pkg/network` dials and serves sessions with it and `tool/vif-router` terminates the browser route with it. |
| `pkg/fetch` | One HTTP exchange with a site, `Do`, bounded in bytes and time and sent on by a redirect only where it is a GET with no body and no sign-in: the page's `fetch` through `syscall/js` on `js/wasm`, so the browser build links no `net/http`, and `net/http`'s client natively; the status codes its callers check. | Standard library only. `internal/siteapi` makes every call on a site's API with it, and `internal/resource` fetches a scenario named by URL. |

No package under `pkg` imports anything under `internal`; `make arch-check`
enforces it. That is what lets a leaf take game data — wall callbacks, a
machine's hooks — from its caller instead of reaching for it. `pkg/linkpace`,
`pkg/machine` and `pkg/network` have the clearest game-independent boundaries.

## 6. Generated assembly

`internal/manifest/definition.go` is the human-edited declaration for three
registries:

- component field/type pairs and the entity domain each may attach to;
- system registry keys, constructors, domain profile, required and optional
  dependencies, snapshot obligation, and optional local build capability;
- renderer registry keys, constructors, and layer priorities.

`go generate ./internal/manifest/...` (`make generate`) invokes
`internal/gen-manifest` and updates the core, audio and audio-free system
builders, the terminal renderer builder, typed component stores/removal masks and
the component domain table, the shared-world capture, install, delta and store
rows, the leaf layout a player frame carries a row by, the event reflection
registry, and input enum strings.
Stable tie-breaking comes from manifest order when two systems or renderers share
a priority. Audio is the current local-only implementation capability; audio-free
builds select null event sinks without changing the simulation fingerprint.

Important exceptions:

- `MetaSystem` takes a `GameContext` and `BehaviorSystem` the scenario's
  compiled programs, so `internal/app` registers both once those exist. Their
  profiles are declared in `manifest.ContextSystems` for the same validation and
  fingerprint, and the generated builders construct neither.
- `NetworkSystem` is a manifest-registered dual-domain system. It is inert while
  the world holds no network resource and becomes the tick-owned wire bridge once
  a session attaches one.
- runtime system control matches each system's `Name()`;
  `TestActiveSystemsMatchRuntimeNames` keeps it equal to the manifest key.

## 7. Dependency direction rules

The practical dependency rules are:

1. `cmd/vif` translates flags into `app.Config` and the option types inside it (`converge.SlowPolicy`, `lifecycle.Policy`, `resource.Options`), and calls the `app` entry points and the few operations beside them (`manifest.Schema`, `resource.Check`, `siteapi.RequestSession` for a `-join` site); nothing imports a `cmd` package.
2. `app` may compose all runtime layers; domain packages should not import it.
3. `converge` sits between `app` and `snapshot`/`network`: it decides what a session publishes and installs, and asks the run for the world through `converge.Instance` rather than importing `app`. It exports the protocol's own operations and reports and nothing else: a criterion that has to fabricate protocol state belongs in that package, where it can reach the state directly, rather than behind an exported knob.
4. `snapshot` and `resource` sit below both: the first owns the capture wire model and the comparison surface, the second the config-root precedence rule. Neither imports `app`, and neither acquires the world lock — the surface readers walk a world the caller has already locked, and the wire model reads none at all.
5. `journal` owns deterministic input-stream mechanics and may depend on event and input values, while App-specific construction, presentation, and session startup stay above it.
6. `engine` owns data/lifecycle infrastructure but should not import concrete
   gameplay systems or renderers.
7. `input` produces pure intents and must remain free of engine dependencies.
8. `mode`, `bot`, systems, and renderers may depend on engine data, but communicate
   laterally through resources/events rather than concrete peer references.
9. Generic FSM core/std share the event catalog but not the engine: `std.Host` is
   the capability seam and the manifest bridge is the adapter.
10. Blocking I/O stays behind services, render flush, audio backends, tools, or
   diagnostics—not inside a simulation update.
11. Reusable algorithms accept callbacks/data structures instead of reaching
   into global world state where practical.

## 8. External module boundary

| External module | Used by | What remains in vif |
|---|---|---|
| `lixenwraith/terminal` | app, service, input, mode (`tui` forms), render and renderers, cmds and tools; core's crash reset and a few attribute and color-mode types in component, engine, event, the visual parameters, pattern and system. The graphical hosts (`cmd/vif/gui.go`, `browser.go`, `android/game`) take their screens from it: the root's `Surface` (which `render.Surface` aliases), `Host`, `Frames`, `HostKeys` and, on `js/wasm`, the page host (`Page`, `OpenPage`); `glyph`, a bitmap font with its strikes, raster and texture; `atlas`, Hack embedded, with its web font; `android`, the view's mapping; the nested module `window`, the desktop window; and the page's scripts, `web/page.js` and `web/worker.js`, which `make wasm` assembles | Game-specific input semantics, compositor, renderers, and layout; each host's `Presentation`, `web/vif.js` and the Android app. |
| `lixenwraith/toml` | content, FSM and its dialect kernel, bot graphs, keymaps, commands, journal scripts, `vif.toml` settings, resource checks, event payload text, audio specs, the router; its `macro` package expands the macros scenarios, bot graphs and audio documents define ([TOML macros](toml-macros.md)) | Schemas, validation policy, semantic models, and application resolution. |
| `lixenwraith/color` | components, engine, events, behavior programs, render and renderers, visual parameters, pattern, systems, tools and the sandboxes | Layering, masks, game palettes, effects, and render scheduling. |
| `lixenwraith/genetic` | `GeneticSystem` and `engine.GeneticResource`, which evolve eye types through the registry, and the genetic tunables in `parameter` ([AI and evolution §3](ai-physics-and-evolution.md#3-genetic-library)); `internal/bot`'s learner, a `StreamingEngine` of its own ([Bots](bots.md#learning)) | The game adapter: species declarations, probe bins, eye fitness, and the capture's genetic carrier (D-19); a bot's network, its sensors, its round score and where its population is kept. |
| `lixenwraith/audio` | `internal/service`'s audio adapter, which runs the engine over vif's bank (`internal/asset`), the module's instruments (`bank`), a root's bank documents and the overrides; the engine's audio resource, the audio systems' requests, the events' audio values (`model`) and the audio tuning in `parameter`; `-check`'s audio documents in `resource`; and the stream format of `cmd/vif`'s own speakers (`pulse.go`, `alsa.go`, `wasapi.go`) ([its design](https://github.com/lixenwraith/audio/blob/main/doc/audio.md)) | Game policy: the adaptive conductor, sfx levels and sound shapes, the overrides' resolution, the speakers' host and telemetry ([Audio](audio.md)). |
| `lixenwraith/log` | `internal/vlog` only in normal builds | Scopes, game correlation fields, crash/runtime capture integration, status snapshots. |
| `ebitengine/purego` | `cmd/vif` (`pulse.go`, the build's own stream) and `lixenwraith/terminal/window`, which loads Xlib, EGL and GLES 2 or desktop OpenGL through it | The FreeBSD build's `fakecgo` flag (`GUI_GCFLAGS`) and the libc it links a client binary to ([Platforms §8](multi-platform.md#8-adding-another-renderer-or-android-host)). |
| `lixenwraith/qr` | No Go package: `make page` puts its `web/qr.js` in the page's `terminal.js`, and the page's `NOTICES` carries its license | The share button's popover, which draws the code `qr.encode` returns (`web/vif.js` `drawCode`). |
| `lixenwraith/ascimage` | `internal/pattern`, which reads `.aimg` walls and visions through `ReadDualMode`, and the logo, Devourer and vision renderers' `FitQuadrant` | The game's readings of an image's cells: a wall's, transparency skipped, a color mode chosen, offsets laid, and a vision's, samples scaled to its circle. |
| `lixenwraith/vmath` | Cells, vectors, table trigonometry, shapes, walks, rays, seeded streams and hashing across components, engine, events, systems, renderers, parameters, bots, content, the FSM's actions, captures and the manifest's hashes, the hosts' cell aspect, and `pkg/position`, `pkg/navigation` and `pkg/cave`; its `physics`, the kinetic state `KineticComponent` embeds, in the species, weapon, particle and soft-collision systems and the profiles ([AI and physics §5](ai-physics-and-evolution.md#5-physics-primitives)) | The tuning (`internal/profile`, `internal/parameter`), the soft-collision and flocking matrices, the RNG streams' inventory (`RandResource`), and the cell aspect each host reports. |

Stapes (formerly soundlab), the audio authoring tool, is a sibling module,
[`lixenwraith/stapes`](https://github.com/lixenwraith/stapes). It stands on
`lixenwraith/audio` and `lixenwraith/genetic` as vif does, and it alone loads
the rip's learned front end, the audio module's `ripmodels` over
`lixenwraith/transformer`, so vif's `go.mod` names no transformer. vif imports
none of it, and it imports nothing of vif ([Audio §4](audio.md#4-stapes)).

The pinned revisions are in `go.mod`; this document intentionally avoids
duplicating version strings that would become stale.

## 9. Commands, tools, and sandboxes

| Area | Contents |
|---|---|
| `android/` | The Android host, a module of its own: `game`, the Go library `gomobile bind` wraps around `app.Run` (`terminal/android`'s view as a `Presentation`, the speakers), and the Java app that presents it ([android/README.md](../android/README.md)). |
| `script/*` | `test.sh`, the end-to-end checks no Go test makes ([script/README.md](../script/README.md)), and the sparring pair: authored `vif -script` schedules that play a fixed host or guest against a person. |
| `tool/blend-tester` | Inspect blend behavior and palette/effect combinations. |
| `tool/font-editor` | Edit either bitmap splash face. |
| `tool/hierarchy-map` | Terminal UI that selects Go source subsets as LLM context, indexed by `@lixen:` annotations, local imports and symbol-level coupling. |
| `tool/http-server` | Minimal static server used by `make serve` for the WASM bundle, on loopback alone. |
| `tool/vif-router` | Website-to-K3s session router; a host service, not part of the game binary. It places a dial at its session's pod, and copies a watched session's feed to its spectators from one subscription (`audience.go`). |
| `tool/vif-log` | Terminal viewer for the JSONL session log and replay journal, separately or merged; its packages are internal to the tool. |
| `tool/vif-settings` | Bring a `vif.toml` or `keymap.toml` an earlier build left up to this build's in place (`paths.UpgradeFile`, `input.UpgradeKeymapFile`), as a run does; a path that does not exist, a link to nothing or one that is no regular file is refused; `make install` and `install-config` run it. |
| `wad/` | The external payload, laid out as it installs into a `vif/` configuration root: alternate scenarios, a plain-text corpus and wall and vision images ([filesystem layout](filesystem-layout.md)). |
| `web/` | The page the WASM build runs in: `index.html` (the canvas, a hidden text field for keys, the key strip for touch screens), its stylesheet and fonts, the AudioWorklet, and `vif.js`, vif's part of the page's script. `make wasm` writes `vif.wasm` and `wasm_exec.js` there and, tracked by no commit, `terminal.js` (the terminal module's `page.js`, qr's `qr.js`, then `vif.js`) and the terminal module's `worker.js`; `modules.go`, which no build compiles, keeps `go.mod` pinning qr. |
| `deploy/` | The session image, K3s objects, node units, updaters and runbook, the LogWisp pipeline, the site's log-viewer page, and the packaging files in `deploy/package/` ([deploy/README.md](../deploy/README.md)). |
| `sandbox/*` | Isolated prototypes, visual/interaction experiments, and the random and render benchmarks; not part of application assembly. |
