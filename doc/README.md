# vif Engineering Documentation

This directory describes the architecture and design of the current vif
codebase. It was last audited on 2026-10-14, when every document but the
future designs, every README and the package doc comments were checked claim by
claim against the code; on 2026-11-11 every identifier, path and link in them was
checked again; on 2026-11-27 every document, the term index entry by entry, and
the comments of the code changed since were swept against the code, each change
confirmed by a second reader. The implementation, generated manifest and shipped
configuration are authoritative where prose disagrees with them.

vif is a terminal action game that combines vi-style text navigation,
typing, shooting, data-driven encounters, adaptive species navigation, procedural
audio, and a custom ECS. The documentation separates those concerns so that a
reader can start with the application shape and then descend into a subsystem.

## Reading guide

| Document | Level | Primary questions answered |
|---|---|---|
| [Architecture overview](architecture.md) | High | What are the major parts, boundaries, and design constraints? |
| [Development timeline](development-timeline.md) | High | What was built when, from the first prototype to the present? |
| [Package map](package-map.md) | Medium | Which Go packages own each responsibility and how may they depend on one another? |
| [Term index](term-index.md) | Reference | What does a term mean here, which senses does a shared word have, and where is each explained and implemented? |
| [Runtime and concurrency](runtime.md) | Medium/detail | How does the process start, tick, render, pause, reset, and shut down safely? How is a replay presented, stepped back, sought and logged? |
| [ECS and events](ecs-and-events.md) | Medium/detail | How are entities stored, systems ordered, spatial queries performed, and events settled? |
| [Logging and diagnostics](logging-and-diagnostics.md) | Medium/detail | How do scopes, telemetry, the replay journal, snapshots, the flight recorder, and the profiler work? |
| [Telemetry reference](telemetry-reference.md) | Detail | Which metric keys does each system, the session layer, the engine and the event queue register, where is each written and reset, and what reads them by name? |
| [Multi-instance domain model](domain-design.md) | Medium/detail | How are entities, events, RNG streams and systems split between shared and player domains, who holds authority over what, and what is still missing? |
| [Multiplayer](multi-player.md) | Medium/detail | What a session guarantees, how a correction is ordered and contained, how authorship moves, how a session test is written, what is still missing, and why this protocol rather than another. **Start here for multiplayer.** |
| [Netcode design](netcode-design.md) | Medium/detail | What the wire carries and how, how a correction is indexed, repaired and installed, what a session costs on the mesh and on sockets, and which approaches could cost less, in what order. |
| [Netcode packages](netcode-package.md) | Future design | How does the netcode move out of the game into packages other programs can build on: the layers, what a program gives each, the order, the decisions and the traps? |
| [Gameplay systems](gameplay.md) | Domain detail | What are the player mechanics, world mechanics, species, encounters, and system responsibilities? |
| [Combat and weapons](combat.md) | Domain detail | How are weapon kinds defined, fired by cursors and by mounts on Shared hosts, resolved against species and cursors, which statuses a hit leaves, and what crosses? |
| [Input and modes](input-and-modes.md) | Domain detail | How do terminal events become vi commands, gameplay intents, macros, mouse actions, and commands? |
| [HFSM and configuration](fsm-and-configuration.md) | Domain detail | How are parallel regions, hierarchical transitions, actions, guards, and shipped scenarios composed? |
| [Rendering](rendering.md) | Domain detail | How are ECS state, compositing, color modes, masks, post-processing, and terminal output connected? |
| [Audio](audio.md) | Domain detail | How does vif drive the audio library: which systems and profiles carry it, how APM maps to arrangements, where the bank lives and how documents on disk override it, and what stapes (formerly soundlab) is? |
| [Navigation](navigation-design.md) | Domain detail | How do flow fields, passability tiers, target groups, the snake lock, loot's pursuit and route graphs move species, and what does each cost? |
| [Position](position-package.md) | Domain detail | What does `pkg/position` hold and how does `engine.Position` bind it: the cells, the blocks and surfaces as bit planes, the block log, the searches and the volume, and what did each choice cost? |
| [AI, physics, and evolution](ai-physics-and-evolution.md) | Domain detail | How do route learning, genetics, float64 geometry, and collision/steering work together? |
| [Behavior machines](machine-design.md) | Domain detail | How does a species step its per-entity state machine, how does a behavior program define a species from data, and why this runtime rather than another? |
| [Generic kinetic analysis](generic-kinetic.md) | Future design | Which kinetic paths exist, why one universal motion system is unsafe today, and how could they be consolidated incrementally? A design for future implementation. |
| [Native menu](native-menu.md) | Domain detail | How do Android and the browser draw the configuration menu with their own widgets: the snapshot a host is sent, the ops it answers with, and how each host draws and checks it? |
| [Content, assets, and tools](content-assets-and-tools.md) | Domain detail | How are corpora and embedded assets resolved, parsed, validated, and authored? |
| [Services and networking](services-and-networking.md) | Domain detail | How are I/O resources managed, how does a session's transport start, frame, relay, poll, time out and disconnect, and what does a supervised run's endpoint answer? |
| [Authentication and session design](auth-session-design.md) | Design/detail | Who a player is, what admits a dial to a session, how a participant comes back after a dropped link, a crash or a reboot without authenticating again, and what it asks of the router, the identity service and the deployment? Its decisions, the mechanisms as built, the router's budget for ten thousand routed players and what remains. |
| [External filesystem layout](filesystem-layout.md) | Operational detail | Where do the `wad/` and embedded payloads live, and how are config, content, logs, and journals discovered and installed? |
| [Packaging](packaging.md) | Operational detail | What do nightly releases publish, what must hold for a distribution package, and what is still missing per repository? |
| [Build profiles and platforms](multi-platform.md) | Operational/design detail | What does each build include, how does a browser join a session over WebSocket, how could external assets be added, and how do the desktop window and the Android view host the game beside the terminal? |
| [Development and operations](development.md) | Operational detail | How is the project built, generated, tested and diagnosed on native and WASM targets, and what does every command-line flag do? How is a build made in a container, the game looked at without a device, and a change measured? |
| [Deploying the session fleet](kube-docker-deploy.md) | Operational detail | What must the public edge and the site's edge provide, and how are the node, Docker, K3s, the node's own filter, the log tmpfs, the image, the fleet objects, LogWisp and the router installed, in order? **Start here to deploy a node.** |
| [The session fleet](kubernetes-fleet.md) | Operational detail | What is deployed, what did it cost when measured, and what was decided? |
| [Node runbook](../deploy/runbook.md) | Operational detail | What do you run on a node that is already up — status, draining, the updaters, and what each refusal means? |
| [End-to-end checks](../script/README.md) | Operational detail | Which checks need a built binary, a terminal or the deploy scripts, and what does each assert or measure? |
| [Bots](bots.md) | User guide | How do you play beside, watch or host bots, remove them, write a graph, have its networks learn and tell whether they did? What does a network read and ask for? |
| [Configuration menu](config-menu.md) | User guide | What does each page of the Ctrl-G menu control? |

Focused references:

- [FSM authoring reference](fsm-reference.md) documents the TOML surface in
  detail.
- [Bots: Catalog](bots.md#catalog) lists what a bot graph targets and what
  its networks read and ask for, rendered from the code's tables.
- [TOML macros](toml-macros.md) records the macro decision and its syntax.
- [TODO](todo.md) is the prioritized running work list for every area.
- [Agent notes](agent-notes.md) holds the traps every task meets that no rule or
  design document states, and where each kind of work's techniques live.
- [Keymap example](../internal/input/README.md) shows key overrides.
- [Genetic library](https://github.com/lixenwraith/genetic) documents the
  reusable optimization library, a module of its own.
- [vmath](https://github.com/lixenwraith/vmath) documents the numeric, geometry
  and physics library, a module of its own, and
  [its design](https://github.com/lixenwraith/vmath/blob/main/doc/design.md): the
  numeric model, determinism, the tables, the volume twins and the physics' rules.
- [Audio library](https://github.com/lixenwraith/audio) documents the synthesis, mixing,
  sequencing and rip engine with its instruments, a module of its own, and
  [its design](https://github.com/lixenwraith/audio/blob/main/doc/audio.md): the stream contract, backends,
  sounds, the mixer, the sequencer, MIDI and the rip.
- [Stapes](https://github.com/lixenwraith/stapes), the audio authoring tool, a module of its
  own, covers its commands and keys; [its
  design](https://github.com/lixenwraith/stapes/blob/main/doc/stapes.md) covers its verbs and files, and [Rip
  design](https://github.com/lixenwraith/stapes/blob/main/doc/rip-design.md) where the rip is going.
- [Ascimage](https://github.com/lixenwraith/ascimage), in a repository of its own, covers terminal-image
  conversion, [the .aimg format](https://github.com/lixenwraith/ascimage/blob/main/doc/format.md) and its
  browser and viewer.
- [vif-router](../tool/vif-router/README.md) covers the website-to-K3s
  session router and its routes.
- [vif-log](../tool/vif-log/README.md) covers the session log and journal viewer.
- [go-findfunctab](../tool/go-findfunctab/README.md) covers a Go toolchain whose
  browser build leaves out Go's function lookup table.
- [go-wasmthreads](../tool/go-wasmthreads/README.md) covers a Go toolchain whose
  browser build runs goroutines on several threads.
- [Go Wasm patches](../tool/go-wasm-patches.md) covers building a Go toolchain
  with both patches above from a clean slate.

## Source-of-truth map

The repository uses generated registries and data-driven configuration. When
changing a subsystem, update the source that actually owns its shape.

| Concern | Authoritative source | Generated or runtime consumer |
|---|---|---|
| Components, systems, renderers | `internal/manifest/definition.go` | `internal/manifest/build_gen.go`, `build_audio_gen.go`, `build_noaudio_gen.go`, `render_gen.go`, `internal/engine/component_store_gen.go`, `component_domain_gen.go` |
| Build capabilities | `vif_headless`, `vif_noaudio`, `vif_gui`, `vif_nogui`, `novlog` and `wasm` build constraints, on files such as `internal/app/presentation_*`, `audio*` and `network_*`, `cmd/vif/gui.go` and `gui_default.go`, `internal/system/audio*`, `internal/service/adapter_audio.go` and `adapter_terminal.go`, `pkg/network/websocket_*` and `internal/vlog/stub.go` | Makefile profiles and generated capability-specific builders |
| System domain profiles and dependencies | `SystemDef.Domain`/`Requires` in `internal/manifest/definition.go` | `manifest.ProfileFor`/`SystemProfiles`, `World.InitSystems`, `World.AllowSystemDisable`, `resource.checkSystems` |
| Event names, payload association, replication class | `internal/event/type.go` comments and constants | `internal/event/registry_gen.go` |
| Runtime shape and deterministic harness | `internal/app/internal/config`, `internal/app/config.go`, `headless.go`, `script.go`, `serve.go` | `App`, `Scheduler`, services |
| Replay journal format, recording/replay drivers, and authored scripts | `internal/event/journal.go`, `origin.go`, `internal/journal` | `internal/app/replay.go`, `play.go`, `script.go`, `internal/app/internal/scribe` |
| Correction cadence, selective repair, authority term and succession | `internal/converge` | `App.corrections`/`authority`/`reach` through `converge.Instance`; its criteria run against a stub world |
| Cursor lifecycle, roster, and local selection | `internal/system/cursor.go`, `internal/engine/resource.go` | FSM cursor events, mode routing, per-slot metrics |
| Shared-world capture layout and its declared carriers | `internal/snapshot/capture.go`, `internal/app/internal/corrector/capture.go`, `SystemDef.Snapshot` in `internal/manifest/definition.go` | `internal/engine/snapshot_world_gen.go`, `snapshot_pages_gen.go`, `internal/app/internal/corrector/snapshot_stage.go`, `pkg/network/snapshot.go` |
| Input enum string forms | input enum definitions | `internal/input/strings_gen.go` |
| Fighter encounter progression | `internal/asset/scenario/*.toml`, embedded; a scenario named `fighter` in a configuration root overrides it | `internal/fsm`, `internal/engine.Scheduler` |
| Alternate scenarios | `wad/scenario/base/*` | selected by name or path with `-s` |
| Gameplay tuning | `internal/parameter` and `internal/parameter/visual` | systems and renderers |
| Embedded fallback corpus | `internal/asset/content/*.toml` | content service |
| The audio bank: sound effects and music | `internal/asset/audio/bank/*.toml` | `asset.AudioBank`, `AudioConfig.BaseSounds`/`BasePatterns` |
| The instruments: drum kit and tonal voices | the audio module's `bank/*.toml` ([`lixenwraith/audio/bank`](https://github.com/lixenwraith/audio/tree/main/bank)) | `bank.Sounds`, `AudioConfig.BaseSounds`/`BaseVoices` |
| Bot targets, a network's inputs and outputs, a score's sources | the tables in `internal/bot/catalog.go` | `bot.Catalog` for `-schema`, the Catalog section of `doc/bots.md` |
| CLI flags, manual page, shell completions | `helpSections` in `cmd/vif/usage.go`, and the manual's prose in its `writeManual` | `-help`, `doc/vif.6`, `deploy/package/vif.bash`, `_vif`, `vif.fish` |
| Release archive READMEs | `deploy/package/release-readme.md` | `make release-readme`, the `README.md` in each release archive |
| External package versions | `go.mod` | Go module resolver |

Run `make generate` after changing a manifest or generator input,
`VIF_WRITE_GENERATED=1 go test ./cmd/vif -run Generated` after changing a flag or
the manual's prose, and `VIF_WRITE_GENERATED=1 go test ./internal/bot -run
Reference` after changing a row of the bot catalog.
Do not edit a generated file, or that section, by hand.

## Accuracy conventions

This documentation distinguishes three states:

- **Active** means constructed and used by the normal `cmd/vif` runtime.
- **Optional** means supported by an explicit flag, config, build tag, or tool.
- **Experimental/incomplete** means code exists but the normal application does
  not expose a complete end-to-end feature. Authenticated multiplayer is an
  example: the message kinds are reserved and nothing populates them. Startup
  networking, mid-run hosting, joining and leaving (`:host`, `:join`, `:leave`),
  reconnect, host authority with link-paced correction, and authority migration
  are optional and active.

Performance and determinism statements are intentionally scoped. Several hot
paths reuse buffers and avoid routine allocation, but the application is not
globally allocation-free. A caller-driven App is a pure function of its seed,
config, and injected events for one implementation build. Simulation motion,
geometry, and physics use `float64`, so that is not a cross-platform lockstep
guarantee; live play adds concurrent scheduling and is not the source class for
which bit-exact replay is claimed.
