# TODO

Scratch notes that travel with the repository. Each item states what remains and
the smallest thing that would close it. Delete an item when it lands; this file
is not a changelog. Source files do not carry parallel TODO comments, so a
code-originated item names its source here.

Priorities: P0 blocks a release or leads the feature development push, P1 is
wanted next, P2 is convenient follow-up, and P3 is an idea.

## Bots

### Open fleet sessions to bots

- Priority: P2
- Affected files: the Hugo site's `vif-lobby.js`, `internal/network/endpoint.go`,
  `internal/mode/config_form.go`, `tool/vif-allocator`, `deploy/guest/vif-allocator.env`,
  `deploy/k3s/10-quota.yaml`
- Guide: [Session fleet](kubernetes-fleet.md) §6

The allocator takes `bots`, but `bots_max` stays 0 until these hold:
- The site's `vif-lobby.js` sends `bots` and reads `bots_max`; the native client
  (`network.RequestSession`, the menu's request form) sends `bots`.
- The quota's 1000m of CPU fills at three sessions of three bots: raise it, or
  accept fewer sessions. A create the quota cannot hold waits 75 s for a pod that
  never schedules and answers 504 `session_not_ready`; sum the live sessions'
  requests against the quota and refuse it as `fleet_full` instead.
- The CPU limit stays 500m while each bot adds 64m of request, and six bots with
  one person use about 0.5 core: grow the limit with bots (the `LimitRange` allows
  1 CPU), or bound `bots_max` by CPU as well as memory.
- td: refuse bots on ceiling-sized maps by map cells, or leave td off the offered
  scenarios, until the map-limit trim below lands.
- K=3 measured on the node with `./script/test.sh load` or the deploy guide,
  replacing the sandbox figures (2 sessions of 2 bots for 30 s: about 190–200 ms
  of CPU a second and 90–95 MiB peak per host, no evictions).
- Digest mismatches watched as networked bot load grows; that run counted 0–5 per
  host.

### Beat the default graph

- Priority: P2
- Affected files: `internal/bot`, `internal/asset/bot/default.toml`,
  `internal/system/nugget.go`, `script/test.sh`
- Guide: [Bots](bots.md#fitness-and-comparing-graphs)

Exit: a graph beats `default` under `./script/test.sh botfitness` over seeds 1–8
on the embedded scenario, td and kraken. Baseline, `default` over 4 seeds of 60 s:
embedded 3493, td 1479, kraken −4800 (kraken has no text, gold or nuggets, so
`default` is weighed only on its defeats there). Candidates:
- a `Best` utility guard, added once a graph uses it: a weight per target class,
  utility `weight*1024/(1+isqrt(dist²))` in integers, ties to the lower class;
- threat evasion in `default` (`HasTarget threat`, `PointAt away`);
- kill engagement on kraken;
- a motor layer: a goal the view does not show reached by clicks along a
  `pkg/navigation` route rather than the clamp.

Decide whether an improved graph replaces `default`, keeping a pinned copy as the
baseline, or ships beside it. A collected nugget weighs nothing: nothing pushes
`EventNuggetCollected`; push it in `NuggetSystem.collectNugget` and drop the
duplicate `statCollected` increment there. Threats are unweighted; weighting them
by `profile.Contact` needs a `CombatEntityType`-to-`SpeciesType` table.

### Let a bot graph use operators and marks

- Priority: P3
- Affected files: `internal/input/actionnames.go`, `internal/bot/mind.go`

`input.IntentFor` refuses the actions that only open a key sequence
(`operator_delete`, `prefix_g`, `prefix_macro_play`, `marker_glyph_*`), so a graph
cannot delete a word or jump to a coloured glyph. Options: a `motion` operand
on `Intent` that applies an operator to a named motion, which keeps graphs
semantic; or a `Keys` action parsed through the keymap, which reaches everything a
keymap binds but depends on the bindings. A right press carries no position, so
special fire stays `Intent fire_special` where the cursor stands.

### Limit the commands a bot graph may issue

- Priority: P3
- Affected files: `internal/bot/mind.go`

`Command` accepts any ex-command, `:bot add`, `:host`, `:q` and `:d cpu` included,
so a graph from elsewhere can seat bots, open a listener or profile its holder's
process. Decide an allowlist (the commands play needs, such as `:n`) or a refusal
set (session, bot, journal and diagnostic commands), checked at load as the
world-writing actions are.

### Expose a bot difficulty knob

- Priority: P3
- Affected files: `internal/app/seat.go`, `cmd/vif`, `internal/mode/config_form.go`,
  `tool/vif-allocator`

`actions_per_second` is the only knob, and nothing caps it. Options: a rate suffix
such as `-bot 2:default@6` that `BotSpecs` parses, so `-bots`, `:bot add` and the
menu share it; graph variants per level; or a ceiling the driver clamps every
graph to. The fleet request carries it once the site exposes one.

### Judge a relayed bot's lateness

- Priority: P3
- Affected files: `internal/converge/authority.go`, `internal/app/converge.go`

A guest's bot is never evicted as slow on its own: it has no link to the
authority, so `LinkMetric` reads zero throughput for it, and `DropParticipant` is
a disconnect, which would take its holder. Options: charge its lateness to the
holder's link; evict the bot alone through a dismissal crossing; or keep this
and document it.

### Seat a host's bots without a listener

- Priority: P3
- Affected files: `internal/app/seat.go`, `internal/app/relay.go`, `internal/network`

A host's bots dial a loopback listener, which a run in no session opens first.
Serving them on the in-process stream a guest's bots use would remove that
listener and the loopback exemption from the join budget (which also exempts local
people), let `:host` add a listener to a session opened only for bots instead of
refusing, and let a browser seat bots solo.

### Let a watched holder pause with only its own bots

- Priority: P3
- Affected files: `internal/app/play.go`, `internal/app/seat.go`

A watched bot with seats is in a session, so the viewer forces it unpaused and
ignores pause keys, and a driven holder's seats get no hold. A person's run pauses
with only its own bots; let the viewer pause while `SessionState.SeatsOnly` holds,
and give a driven holder's seats the same hold.

### Name participants beyond their slot

- Priority: P3
- Affected files: `internal/network/session.go`, `internal/snapshot`,
  `internal/render/renderer`

A hexadecimal slot identifies a cursor for one session, and participants have no
names. A label needs a roster and join-reply field, a capture schema change to
reach late joiners, and a trust decision, since each peer would choose its own.

### Train bot graphs offline

- Priority: P3
- Affected files: `internal/bot`, `pkg/genetic`
- Prerequisite: [Beat the default graph](#beat-the-default-graph)'s harness

First decide how a graph declares bounded tunable numbers: a `[bot.params]` table,
or bounded macro parameters shared with the editor's macro metadata. A genome is
those numbers as a bounded vector; `pkg/genetic`'s `Engine` evaluates whole
headless runs over a matrix of scenarios and seeds, and `pkg/genetic/fitness`
scalarises the result. A solo run depends only on its seed, so evaluation needs no
mesh. Decide where trained values ship. Bot genomes never enter the in-game
genetic registry, which captures carry.

### Adapt bots to the session's players

- Priority: P3
- Prerequisite: [Train bot graphs offline](#train-bot-graphs-offline)

A small model of each other participant from Shared state, keyed by participant
for the session and dropped at its end, and a bandit over trained genomes. Decide
what is modelled and whether players see it; nothing is persisted.

## Authoring

### Refuse unknown keys and `op` values at load

- Priority: P1
- Affected files: `internal/fsm/loader.go`, `internal/fsm/std/guard.go`,
  `internal/fsm/std/payload.go`, `internal/resource/check.go`, `doc/fsm-reference.md`

The scenario and bot-graph decode drops keys outside `ScenarioDoc`'s tags, so a
misspelt `on_entr` loads as absent and `-check` is silent, and `CompareInt` reads
an omitted or unknown `op` as `eq` (`guard.go`), unchecked by the guard factories,
so `op = "ge"` tests equality (verified by reading; `:d break stat` spells `ne`,
`ge`, `le`). The fix is the strict `Op` and `Args` of
[Behavior machines](machine-design.md) §7's dialect kernel, which the editor also
needs; until it lands, the guard factories could refuse an unknown `op` alone.
Shipped scenarios and the default bot graph use only known keys and ops.

### Author the tonal instruments as data

- Priority: P3
- Affected files: `pkg/audio/voice.go`, `pkg/audio/sound_spec.go`, `cmd/soundlab`

The tonal voices (bass, piano, pad, lead, pluck) are a table in code, so a new
timbre or a retuned bass is a Go change and soundlab cannot audition one. A
`[[voice]]` table in `sounds.toml` with the same fields, loaded like a sound and
hot-swapped like one, would put them under the author's hand; the bass voicing
alternatives rendered for the music-smoothing review would then be a file edit.
The offline conductor render that produced those comparisons (an APM timeline
through the sequencer, no device) is a test-only harness in the review branch's
scratch repository, and would be a `soundlab` or `vif-log` verb.

### Widen the input hook past order-only play

- Priority: P2
- Affected files: `internal/event/payload.go`, `internal/mode/router.go`,
  `internal/input/machine.go`, `internal/bot`, `internal/system/button.go`

Presses of captured keys and clicks on buttons cross as `EventInputPressed` and
`EventInputReleased` ([Input and modes](input-and-modes.md) §1). Recall judges
order only, so what an order-only game never needed is open:

- Timing: a press applies a playout lead after it was pressed (D-3). A rhythm or
  reaction game judges by the press's production tick: carry the tick in
  `InputPayload`, or widen each window by the lead?
- Sources: right button, wheel, touch, and key release (kitty keyboard protocol)
  have room in `InputSource`. Does a held key mean anything before terminals
  report releases?
- Cursorless play: a press names its cursor. Should a scenario without one still
  take presses, and whose would they be?
- Bots press by key; a `button` `PointAt` target matters only if a bot should
  click.

`only_systems` is root-only, so a puzzle that is one phase of a larger scenario
cannot narrow the set for that phase alone. A region-level form needs an answer for
the regions active beside it, and a system a region enables outside the baseline
does not yet hold its required dependencies on against a later disable.

### Build the map and scenario editor

- Priority: P2
- Affected files: `pkg/tomlmacro`, `internal/fsm`, `internal/manifest/schema.go`,
  `internal/mode`, `internal/render/renderer`, `internal/resource`
- Prerequisite: the argument catalog of the dialect kernel
  ([Behavior machines](machine-design.md) §7)
- Design: [TOML macros](toml-macros.md)

The editor writes ordinary scenarios: a directory under the user root's `scenario/`
that loads, digests, transfers and lists like a hand-written one, so nothing at run
time knows an editor made it.

- **Documents, not a format.** It edits the parsed trees of the entry, region and
  macro files and saves them with `toml.Marshal`, which drops comments, so it writes
  only files it owns (a blocks file, a region file per edited region) and opens
  hand-written ones read-only.
- **Blocks are macros.** The palette is the scenario's macro set and a block's form
  its parameters, defaults and `doc`. A placed block is an invocation, and one
  placed as a state (`Name = { macro = ... }`) is a node the graph view draws. A
  block from a shared library is copied into the scenario's macro files on first
  use, since expansion reads nothing outside the scenario.
- **Macro metadata still needed**, each additive to `pkg/tomlmacro`: reference kinds
  (`state`, `region`, `var`, `event`, `status`) the expander checks as strings, so
  the editor offers pickers and draws an edge per `state` argument; a `point` kind
  the map canvas shows as a draggable marker for pylons, towers and spawns;
  parameter order and per-parameter docs, since a TOML table has no order; root
  `[[expand]]` for blocks spanning several states or a whole region; and provenance,
  so a load error such as an unknown target lands on the block that produced it.
- **Vocabulary.** Action, guard and event pickers read `-schema`, which lists actions
  and guards by name only, without arguments, until the argument catalog lands.
- **Map layer.** Geometry is generated at run time (`EventLevelSetup`, maze rooms,
  `.vifimg` walls). A painted map needs a static form the digest covers, and
  `.vifimg` assets come from the `image/` category, which it does not and a joiner
  is not sent. Decide between a TOML wall encoding (rectangles or run-length rows)
  and admitting `.vifimg` to the scenario container under its bounds.
- **In the game.** An editor mode beside command and visual in `internal/mode` acts on
  a paused world and draws through an overlay like `:graph`. Applying an edit
  validates with `resource.ValidateScenario` and restarts on it as `:n` does, since
  a run plays one scenario. Editing inside a multiplayer session is out of scope.

In order: the argument catalog; reference kinds, order and provenance; a read-only
graph of a scenario's regions, states and blocks; placing and editing blocks into
editor-owned files; the map layer and point markers; root `[[expand]]` blocks and
library copies.

## Browser sessions

### Bound navigation's worst tick on busy maps

- Priority: P2
- Affected files: `pkg/navigation/flowfield.go`, `internal/system/navigation.go`,
  `internal/system/loot.go`
- Guide: [Navigation §10](navigation-design.md#10-costs)

On td with eight walking cursors and seven snake heads a storm tick peaks at 30 ms
against 6.4 ms on average, and no wall change computes more than two fields in a
tick. What is left, for a need rather than a measurement: a per-tick field budget
in canonical group order, if a browser frame still stalls, and a footprint tier
registry deriving the grids to keep from the live navigators, so a data-driven
species' footprint costs one row. A 2×2 coarse field is not planned: it changes
the answer, and the shared grid already took the cost it would have saved.

### Serve wss from vif's own listener

- Priority: P3
- Affected files: `cmd/vif`, `internal/network/websocket_other.go`

`-host`/`-serve ws://` is plain: a page served over `https` cannot open it. Taking a
certificate and key would wrap the listener's TCP port in `tls.NewListener` and let
`wss://host:port` bind; decide where the key lives before adding the flags.

### Tighten the per-address budgets

- Priority: P2
- Affected files: `deploy/guest/vif-allocator.env`, `tool/vif-allocator`

The allocator budgets each player address 6 joins a minute over both proxied
routes and 4 creations per `-first-join` window, loose while one address carries
several test clients; the target is one of each. One NAT is one address, so loosen
joins before creations if households report refusals, and key IPv6 on its /64
first.

### Add browser admission authentication

- Priority: P2
- Affected files: allocator/session adapter, website, future authentication
  dependency
- Prerequisite: every route carries real play without transport faults, the
  built-in WebSocket included; no auth layer goes in while that is being settled

Issue a short-lived, session-scoped admission credential after authentication and
consume it during the WebSocket handshake without putting it in page history or
logs. Creation takes one too: `network.RequestSession` is the terminal's side of
`POST /vif/api/sessions`, and already shows a 401 or 403 as the allocator's
message. Decide whether the expanded allocator remains the credential boundary or
is renamed/split before adding the planned `github.com/lixenwraith/auth`
Argon2-SCRAM dependency.

### Fetch a content-addressed bundle over HTTP

- Priority: P1
- Affected files: `internal/resource`, browser resource provider
- Prerequisite: decide publisher trust, allowed origins, and cache policy; the
  format and the limits are `resource.Scenario`'s and are already decided

Two of the three routes to content exist. A native player downloads the release
wad and extracts it as a config root; a guest joining a session is served the
coordinator's scenario and verifies its digest before constructing its `App`. The
corpus needs neither: it is player domain, resolved per instance and never
reconciled, so a peer holding a different one is not a disagreement to settle.

The third route is a client with no config root and no peer — a WASM build before
it has joined anything, which has no roots at all. An HTTP-backed provider reading
the same content-addressed container is what [Multi-platform](multi-platform.md)
anticipates, and it is one provider for both the browser case and a native player
who would rather fetch a scenario than unpack one. What it needs before it is
written is whose signature makes bytes trustworthy, which origins may serve them,
and how long a fetched container is kept.

### Let a browser tab leave and come back

- Priority: P2
- Affected files: `web/terminal.js`, `web/worker.js`, `internal/app/loop.go`,
  `internal/lifecycle`
- Guide: [Build profiles](multi-platform.md#a-hidden-tab)

A hidden tab draws nothing and repaints once on return. What remains is a tab that
leaves: one hidden or suspended for five minutes must cost the other players
nothing and resume or rejoin on return, and a session whose last guest was a
browser must end on its own grace.

## Packaging

Distribution-specific detail lives in [Packaging](packaging.md).

### Promote a nightly build to the first stable release

- Priority: P0
- Affected files: `doc/packaging.md`, `README.md`
- Prerequisite: choose a nightly commit after the complete verification gate
  passes

Tag the selected commit `v0.1.0` and publish the draft release the tag creates,
which already carries the source archive and its checksum; then drop the "no final
release" lines in `README.md` and [Packaging](packaging.md) §2.

### Sign the Android build with a release key

- Priority: P2
- Affected files: `.github/workflows/release.yml`, `android/app/build.gradle.kts`,
  `android/README.md`

The nightly and a tagged build are signed with `android/debug.keystore`, which
anyone can sign with, so a build from elsewhere installs over them. Before a
release a device should trust: generate a release keystore (`keytool -genkeypair
-keyalg RSA -keysize 4096 -validity 10000`), add it base64-encoded as
`ANDROID_KEYSTORE_BASE64` with its passwords and alias as the three other secrets
the workflow reads, and keep the keystore out of the repository; a key once
published cannot be rotated for installed apps. The first signed build will not
install over a debug-signed one: uninstall first, which drops the app's settings.
A store listing (Play wants an AAB and a `targetSdk` within a year of the newest
release) is a separate decision.

### Publish a development AUR package

- Priority: P3
- Affected files: AUR packaging metadata and `doc/packaging.md`
- Prerequisite: establish the release-package metadata first

Publish `vif-git` alongside the release-based AUR package.

### Move the Android toolchain from sdkmanager to the Android CLI

- Priority: P3
- Affected files: `android/toolchain.sh`, `android/README.md`

The command-line tools `toolchain.sh` pins (22.0) warn that `sdkmanager` is
deprecated for `android sdk`, which ships in the same package. Switch `setup` to it
once its install, licence and SDK-root flags are settled, bumping the pinned build
and its three SHA-256s together.

### Fix the Windows zip's mouse, sound and status bar flicker

- Priority: P3
- Affected files: `Makefile`, `.github/workflows/release.yml`, the terminal
  module's Windows backend
- Guide: [Build profiles](multi-platform.md) §4

Played in Alacritty, the zip ignores the mouse, has no sound and flickers status
bar cells on redraw. Try the mouse in Windows Terminal, whose console host is newer
than the system's, to tell a console-host gap from a backend one; try a build
without `vif_noaudio` with ffplay on `PATH`; and try the flicker with the frame
wrapped in synchronized output.

### Build for 32-bit targets

- Priority: P3
- Affected files: `internal/parameter/gameplay.go`, `internal/mode/commands.go`

`parameter.GodEnergyAmount` (10^11) overflows a 32-bit `int` in `:god`, so no
32-bit target compiles, 32-bit Termux included. Keep it within 2^31 or carry the
energy as `int64`, then add a 32-bit cross-build to `make verify` if it should stay
that way.

### Cache a received scenario to the user root

- Priority: P3
- Affected files: `internal/resource`, `internal/app/session.go`

A scenario received from a coordinator lives in memory and is dropped at exit, so
rejoining the same session downloads it again. Writing it under the user root
behind an explicit opt-in would keep it, and needs a trust decision first: the
bytes came from a peer, and nothing about a plaintext link says they are the
operator's.

## Fleet

The design and what it cost are in [The session fleet](kubernetes-fleet.md), and
the procedure in [Fleet deploy](kube-docker-deploy.md).

### Hand off a deployment a stranger can install

- Priority: P1
- Affected files: `doc/kube-docker-deploy.md`, `deploy/`
- Guide: [Fleet deploy](kube-docker-deploy.md#13-first-session) §13

Rehearse the procedure from bare Arch Linux and from bare Ubuntu, record their
package and service differences, and fix every command that assumes the
production node. Done when both reach a first session with no step their operator
had to invent, and every resource value in `deploy/k3s/30-session.yaml` cites a
number from [Measure a full roster](#measure-a-full-roster).

### Measure a full roster

- Priority: P1
- Affected files: `deploy/k3s/30-session.yaml`, `deploy/k3s/10-quota.yaml`,
  `tool/vif-allocator/manifest.go`
- Guide: [Session fleet](kubernetes-fleet.md#6-resources) §6

Drive nine sessions with headless joiners for the fleet-level readings (CPU,
memory, tmpfs, log rate, rotations), plus one real four-player session over real
links, through a tower and a storm and on `wad/scenario/td`, for the hour the
Job's deadline allows, which tick slips and correction magnitude need. Requests,
limits and the quota totals then come from that measurement rather than from
single-guest history and estimates. It passes with no OOM, liveness restart,
sustained tick slip or growing correction magnitude, the deadline ending each
session.

### Apply the fleet log retention on the node

- Priority: P1
- Affected files: `deploy/guest/vif-fleet-log-cleanup.py`, `doc/kube-docker-deploy.md`

Decided: the cleanup's stale age is 75 minutes, just past the session Job's
`activeDeadlineSeconds`, so the tmpfs holds live sessions and the ones that just
ended instead of five hours of finished ones; a byte budget or a larger tmpfs
were the alternatives. Apply on the node: reinstall the cleanup script as
[Fleet deploy](kube-docker-deploy.md) §7 does, then watch `findmnt` after a full
hour of play.

### Promote verified images to the node

- Priority: P2
- Affected files: `deploy/guest/update-vif-image.sh`, `.github/workflows/release.yml`,
  `deploy/k3s/30-session.yaml`, `tool/vif-allocator`
- Guide: [Fleet deploy](kube-docker-deploy.md#8-the-session-image) §8

Nightly CI publishes the headless image to GHCR under moving and commit-addressed
tags, and the node builds and imports its own. What remains is choosing the
node's registry and promotion policy, authenticating pulls without a long-lived
off-node deployment credential, and moving new sessions to a verified digest while
existing ones finish on theirs.

### Put a cluster through its failures

- Priority: P2
- Affected files: `doc/kube-docker-deploy.md`
- Guide: [Session fleet](kubernetes-fleet.md#7-verification) §7

Not yet tried on a cluster: `tc netem` latency, loss and reordering, which should
recover at the next bounded correction or keyframe; a pod delete or a node
failure, whose connected-client behaviour should be recorded, with no replacement
advertised as the same match; and a full log tmpfs, which should lose a bounded
amount of log without ending a game.

### Provision audio to the fleet when a host needs it

- Priority: P3
- Affected files: `deploy/guest/update-vif-wad.sh`, `tool/vif-allocator/manifest.go`,
  `deploy/k3s/30-session.yaml`

What a fleet session reads from the node volume is one list in three places —
`categories` in the installer, `wadCategories` in the allocator, and the mounts in
the template. `scenario` and `image` are on it. `audio` goes on it the day a
dedicated host renders anything, and `content` never does. Nothing else changes;
the volume already carries whatever the installer puts there.

### Shrink the spatial grid on ceiling-sized maps

- Priority: P3
- Affected files: `internal/engine/spatial_grid.go`
- Guide: [Session fleet](kubernetes-fleet.md#6-resources) §6

The grid is sized to the map, so only a ceiling-sized one such as `td` (500×250)
reserves about 30.5 MiB per world, and a guest's staging world a second. Deferred
until density matters: on `td` the grid is a minority of what a session was
measured to cost.

## Multiplayer

### Trim what remains of a tick and a checkpoint at the map limit

- Priority: P2
- Affected files: `pkg/navigation/flowfield.go`, `internal/system/interaction.go`,
  `internal/engine/world_copy.go`

Measure a td tick with 16 players at `GOMAXPROCS=1` and trim the larger of field
derivation and `checkCursorOverlap`'s position lookups; with eager, heap-searched
fields on a 3-tick cooldown they were about 45% and a quarter of a 2.6 ms tick.
Field derivation has since halved (lazy fields on one shared grid per tier, the
snake lock by one search); what it still costs is in
[Bound navigation's worst tick](#bound-navigations-worst-tick-on-busy-maps). A
checkpoint scans the whole grid for its occupied cells, most of its 10 ms. Each must
stay exact; per-store write counters stay rejected, since a cache compares values it
owns.

A td participant costs about 300 MB, of which the 32 MB spatial grid is a minority;
whole-world captures and the staging world dominate. In a sandbox a `-serve` host
with one seat held 672 MB resident and 1255 MB with two more, its ticks slipped from
two seats on, and networked joiners stalled ("no authoritative world inside the
convergence floor") or lost their links within seconds.

### Reach a relay without an address in hand

- Priority: P3
- Affected files: `internal/app/relay.go`, `internal/converge/reach.go`, `internal/network`

A person who cannot reach the host joins at a guest's `-relay` address and plays
through it; the session is a tree, raw artifacts go up and the authority's down,
and a relayed person whose relay leaves walks the chain to another participant
(multi-player.md §5). What is left is finding that address: a relay's address is
handed out of band like the host's, nothing publishes which participants relay,
and a NAT between a person and every relay is not crossed. A browser relays only
its own bots. Verify a relayed topology under `LinkShape`s, asserting hash-only
convergence and the authority's per-link fan-out.

### Decide the authority's fan-out and publication cadence

- Priority: P2
- Affected files: `internal/system/network.go`, `internal/converge/correction.go`

A star's authority sends every participant's epochs and owner syncs down to every
other, the producer's own copy included: at 16 players 4,444 epochs and 736 syncs a
second, 1.4 MB/s framed on the tower map and 2.8 MB/s on td before deflate. Rounds
follow the union of peer deadlines, 7.2 a second at td, and whole bodies add 2.2 MB/s
there. On one guest with two seats over a 110 ms link (a fleet run on 2026-10-15) the
command stream was nine tenths of about 64 kB/s both ways before deflate: owner
syncs, a 595-byte TOML of 27 fields of which 17 were zero, every six ticks per cursor
and twice over, a fifth; the explosion batch crossings a quarter; the producer's own
committed echo, which a guest with nothing behind it reads only the marker of, a
quarter of the downlink. Candidates, each a message-set or cadence change that cuts
constants where relays (`-relay`) move the quadratic term off the host: one bundle
per link per tick carrying every source's committed frames with their epoch markers,
which pacing and fences read, as `MsgBundle` already does upstream; owner syncs as
deltas, or first `omitempty` on `CursorStatePayload` as other payloads carry; a
frames-less committed copy to a producer with nothing behind it; shard sets without
the section summary the receiver already holds; and rounds aligned across peers.

### Project a correction outside the live lock

- Priority: P2
- Affected files: `internal/app/snapshot_stage.go`

At td an install that projects nothing already holds the live lock 40–70 ms for the
capture pair, comparison and write, and each projected tick adds up to a simulation
tick, so a repair 16 ticks behind holds it past 100 ms. Reduce the O(E) part first.
Any out-of-lock or incremental design must keep [Multi-player](multi-player.md) §3.3:
fence membership, pending barrier crossings not fed, the ledger settled before
projection, the journal's place and mark, and no live tick between the final
projection and the write. WASM gains scheduling time, not parallel CPU.

### Tell both ends why a join failed

- Priority: P3
- Affected files: `internal/app/session.go`, `internal/network/session.go`,
  `internal/network/endpoint.go`, `internal/app/loop.go`

A bind or dial names the player's next step; these gaps remain:
- A playing host never learns why a joiner was refused: accept and handshake
  failures only reach the log, and `port.Errors()` is drained only by a lobby.
- A refusal written after the joiner's reply goes out raw while the joiner reads
  deflate, so it reads a stream error instead of the reason (from reading; unrun).
- A site request can run 2 minutes, past the 5 s its "Joining" notice lasts.
- A rejoin shows nothing for up to `SessionRejoinWindow`.
- Windows' WSAE codes miss `plainNetError` and keep the system's words.

### Pace repairs as bodies are paced

- Priority: P3
- Affected files: `internal/converge/selective.go`, `internal/converge/correction.go`,
  `internal/snapshot/shard.go`

A repair set waits for a busy link in the per-peer queue a body uses, but leaves as
one frame of up to `SnapshotShardBytesMax` (48 kB), so on a link at the tower's floor
it can hold the epochs behind it for two seconds, where an epoch waits behind at most
one 4 KiB body chunk ([Multi-player](multi-player.md#4-correction-pipeline) §4).
Sending it in `SnapshotCorrectionChunkBytes` chunks, as a body is, bounds that too.
Repairs at 20 kB/s have so far been a few kilobytes.

### Find why a storm spawn diverges on a guest

- Priority: P1
- Affected files: `internal/system/storm.go`, `internal/converge/correction.go`

In a fleet run over a 160 ms link (2026-10-15), each of a guest's three storm spawns
was followed within 19-66 ticks by one of the run's only large corrections (321
entities, a 678-cell repair, 208 entities), while every other install wrote nothing.
In a second run over 110 ms none did: both storms spawned at one tick on the guest
and its two seats. The blue attack never fired in either run, and the first run's
corrections came before one could have, so the divergent input is at the spawn
itself: the FSM tick on a predicted quasar kill (`machine.go` dispatches a
`PhasePredicted` `EventSpeciesKilled` like any other), the sweep's victims, or the
three z-jitter draws. The repair logs now name the sections a repair carries; the
next recording of that shape says which. The seats' recurring one-page, eight-cell
repairs are a section of exactly eight rows, `streams` or `systems`, and not the
storm. If it is inherent, a forced keyframe at the spawn tick lands the snap once and
early instead of as a repair.

### Split combat telemetry by domain

- Priority: P3
- Affected files: `internal/system/combat.go`, `internal/status/key.go`
- Guide: [Domain model §7](domain-design.md#7-current-limits)

Combat's counters mix Shared results with per-instance ones, so two instances'
Shared combat outcomes do not compare directly. Splitting them is a telemetry
redesign rather than a domain-boundary fix.

## Session membership

A suggestion for the words, not a decision: a *session* is one world timeline under
one authority — a fleet pod, a terminal host, any instance — and its participants,
and solo play is a session of one. Commands then move participants between sessions:
`:open`/`:close` in place of `:host`, since every instance already is its own
session's authority; `:join`/`:leave` for a participant; `:drop` for an authority
removing one; `:merge`/`:split` for whole sessions.

### Leave a session and play on alone

- Priority: P2
- Affected files: `internal/mode/commands.go`, `internal/app/loop.go`,
  `internal/help/topics.go`

`:leave` ends this instance's part in a session on purpose and keeps its world: it
closes its link, so the authority crosses the departure now rather than on a
timeout, and continues as its own authority. A guest takes the local-fork path it
takes on losing its host ([Multi-player](multi-player.md) §5.1) without the
`Host lost` badge; an authority closes its listener first, and its guests succeed
or fork as its `-authority` policy says.

### Let an authority drop a participant

- Priority: P2
- Affected files: `internal/network`, `internal/app`, `internal/mode/commands.go`,
  `tool/vif-allocator`

`:player drop <slot>` lets a host drop a player with its bots, or one bot, and the
dropped person starts a new local game. What remains: a reason the dropped client
prints, playing on alone as after `:leave` instead of starting over, and an
operator route on the allocator, since a dedicated host has no console. Keeping a
dropped player out is a separate decision: the session name is a routing key, not
an identity.

### Drop the cursors a linked instance cannot reach

- Priority: P3
- Affected files: `internal/app/session.go`, `internal/converge/authority.go`

`dropAbandonedCursors` acts only on an instance left with no link, so a successor
some survivors could not reach, or a fork still linked to its own bots, keeps every
roster entry, and a participant it has no path to stays a cursor nothing moves
([Multi-player](multi-player.md#52-the-roster-after-a-loss) §5.2). Decide who
produces those departures, and at which tick, on an instance that still has peers
to agree one with.

### Merge two sessions

- Priority: P3
- Prerequisite: a redirect message, "rejoin at this link", which the split shares

Two sessions, each under its own authority, become one by keeping one world: B's
authority redirects its participants to A's link, they rejoin A as fresh players, and
B's world ends — `:leave` and the drop above are the same move for one participant.
Merging two worlds is not planned: two timelines share no state to reconcile, which
is why a higher term from a fork is refused today.

### Split a session under a second authority

- Priority: P3
- Prerequisite: the redirect message, and an authority seeded from a live world

For a session that outgrows its authority — a large roster or a heavy scenario
lagging — twelve participants under A become seven under A and five under B. B is a
participant at first, ideally a fresh fleet pod. A hands B its current world under a
new session identity rather than a new term, redirects the five, and the two worlds
diverge from there. Late joiners already install a mid-run world; what is missing is
the redirect and an authority, for a pod an allocator request, that starts from a
transferred world instead of a scenario.

## Combat

### Let mounted weapons strike more than cursors

- Priority: P3
- Affected files: `internal/system/mount.go`, `internal/profile/combat.go`

A mounted ray destroying walls and glyphs, mounted weapons striking other species, and each instance's own drains; Shared outcomes must resolve from Shared geometry, not a Player-domain shot.

### Let cursor weapons strike other cursors

- Priority: P3
- Affected files: `internal/system/weapon.go`, `internal/system/bullet.go`, `internal/profile/combat.go`

PvP: a hit on a remote cursor crosses as its impact and the victim's owner applies it, as `strikeCursor` does for mounts.

### Tune the charge-cap effects after play tests

- Priority: P1
- Affected files: `internal/parameter/{combat,player,effect}.go`,
  `internal/system/weapon.go`

Arc reward (an arc pays the lightning's full energy reward; halve it if the cap doubles the rod's income too far), the sustained ray's scale (three damage per covered member per immunity window, continuously), the burn figures and whether the charged pulse's stun should shorten to offset them, `LightningArcRange`, `WeaponStreamInterval` and `TurretStream`, the gun's lane offsets at two charges, `LightningZapDuration` for an arc, and a burn tint on species renderers, which show only the hit flash per tick now.

### Direct the gun by scenario

- Priority: P3
- Affected files: `internal/component/weapon.go`, `internal/system/weapon.go`, `internal/fsm`

`WeaponSpec.Directions` is a cardinal mask the spawn already reads; a side-scroller needs a level to set one direction, which waits on scenario authoring.

### Settle the snake's cornering brake against fast prey

- Priority: P1
- Affected files: `internal/system/snake.go`, `internal/parameter/snake.go`

The shared cornering brake and `SnakeHomingAccel` 34 cure the corner wiggle (a 5×3
maze T junction entered in 1.2 s, was never in 120 s) but cut the direct-path peak
from about 20 to 16.3 cells/s. A headless sweep, interrupted, found a cursor fleeing
at 14 cells/s caught at 12.85 s against 9.05, a small fast circle (4 s period) never
touched against eight times, a fast zigzag first touched at 22.8 s against 4.1, and
knockback carried 4-6× less. Still open: raise the accel or exempt knockback (eye
skips homing during `RemainingKineticImmunity`) and re-measure wide corridors, body
stretch, determinism, stun and wind.

### Move storm's green circle onto a disruptor mount

- Priority: P3
- Affected files: `internal/system/storm.go`

Its area pulse is the hosted disruptor's shape; the red circle's turret mount is the pattern.

## Environment

### Carry the cursor with the text it is on

- Priority: P2
- Affected files: `internal/system/environment.go`, `internal/system/cursor.go`

Glyph drift moves the line under a cursor but not the cursor, so a player chases
moving text. Carrying it would move each local cursor with the glyph it stands on,
as a Player-domain cursor write per layer step; a peer's cursor would follow
through its owner's move, never through the drift.

### Decide what a delete removes under a drift stack

- Priority: P2
- Affected files: `internal/system/typing.go`

`handleDeleteRequest` removes every player glyph in its range, including farther
layers hidden under a cell's top glyph, while typing, rendering and motions act
on the top glyph only. Deleting only each cell's `TopGlyphAt` would make a
delete remove exactly what is shown.

### Refresh motion markers as glyphs drift

- Priority: P2
- Affected files: `internal/system/motion_marker.go`

Markers are recomputed on cursor movement and mode changes, so under a drift they
sit on cells the glyphs have left. Recomputing after a drift step, which the
environment could announce as a local event, would keep them on the text.

### Widen what drifts

- Priority: P3
- Affected files: `internal/system/environment.go`, `internal/parameter/environment.go`

Composite members (gold), particles, nuggets and species stay put; a side-scroller
may want some of them carried with the nearest layer. Decay and blossom change a
glyph's level, so a glyph they touch changes layer and speed mid-flight. In 256
colours normal and bright glyphs share one console entry, so only the dark layer
reads as farther; a distinct attribute for bright would separate the three.

## Rendering

### Give the configuration menu a touch target on Android

- Priority: P1
- Affected files: `internal/engine/overlay_geometry.go`, `internal/render/renderer/overlay.go`,
  `internal/mode/config_menu.go`, `internal/app/presentation.go`, `android/game/view.go`,
  `android/app/src/main/java/com/lixen/vif/GameView.java`

A menu row is one cell, 12 dp on a phone against Android's 48 dp touch target, so
a tap lands on a neighbour. Three ways, in rising cost:

1. A row pitch on a touch host. `OverlayGeometry` gains a pitch the renderer and
   `pointConfigMenu` share: 1 on a terminal, 3 or 4 where the presentation
   reports touch (one method on `Presentation`, true for Android and the browser's
   touch strip), so a row is 36 to 48 dp and the list shows a third of its rows a
   page. The menu stays the `tui` one; every host behaves the same; smallest change.
2. A menu the host draws. The overlay content (`core.OverlayMenu`: rows with key,
   label, value, description and disabled reason; the form) crosses the binding as
   it changes, through an optional `menuPresentation` on `Presentation`
   (`ShowMenu`, `HideMenu`), and the host answers with the keys the router already
   takes plus a select-by-key the terminal vocabulary has no event for, so a new
   event or a call into the router under the world lock. Java draws a radial menu
   (the console style) or a list with 48 dp targets; the browser could do the same
   in HTML. A second renderer for one screen and a protocol for its state.
3. A separate Activity or bottom sheet: 2 with Android's own widgets, and the
   game's Surface left behind while it shows.

Recommended: 1 now, since it serves the browser's touch strip too; 2 only if a
radial menu is wanted for its own sake, after 1 shows what a bigger row is worth.
The typing strip above the keyboard already repeats the status row from the same
picture (`CellDrawer.drawStrip`), the pattern 2 would extend.

### Configuration menu follow-up

- Priority: P2
- Affected files: `internal/mode/config_menu.go`, `internal/paths/settings.go`
- `[play]` persists the sound channels, effects volume, auto-fire, mouse, pointer
  following and the HUD, and a scenario change carries them over. What `:new`
  keeps beyond those (rate, pins, standing breakpoints) a restart or scenario
  change still drops. Music gain needs an authoritative readback before joining
  effects volume in the menu. Keymap, backend, paths and colour depth remain
  startup settings; `:d break` stays on the command line, since a row cannot take
  its arguments.

### Use sixteen console backgrounds on Linux

- Priority: P3
- Affected files: `internal/render/console.go`

The framebuffer console shows a bright background under SGR 5, which vgacon blinks instead; telling them apart would give Linux FreeBSD's sixteen backgrounds.

### Spare the overlay cards their per-frame titles

- Priority: P3
- Affected files: `internal/render/renderer/overlay.go`

The help and telemetry overlays run with the game live, and `renderCard` builds
each visible card's padded title string every frame, a dozen small allocations
a frame. Keeping the titles beside the masonry items at relayout, where the
layout is already cached, removes them. The menu and form overlays allocate
likewise but show while `PauseForInput` holds the simulation, so they cost play
nothing.

### Take the ember further only with a visual trade-off

- Priority: P3
- Affected files: `internal/render/renderer/ember.go`

The painter's remaining cost is the ring pass, about two fifths of a low-heat
paint, and the per-frame 256-bucket jagged table; both are exact today. What is
left needs a compromise: a coarser table for the ring Gaussian keyed by the
squared plane distance, fewer jagged buckets, or ring evaluation only inside the
band the pulse can light. None is visible in principle, none is bit-identical.
Revisit only if `:d prof` ranks `draw ember` high again.

## Genetic library

### Spin off `pkg/genetic` as its own module

- Priority: P2
- Affected files: `pkg/genetic`, `pkg/genetic/registry`, `pkg/genetic/fitness`,
  `pkg/genetic/tracking`, `pkg/genetic/persistence`, `sandbox/genetic`

The audit before the spin-off left these for the new module, none of which the
game needs. The pending table is direct-mapped, so a long evaluation is evicted
by issue distance even when the table is nearly empty; bounded linear probing
that evicts the oldest id in its window would make `PendingCapacity` a live-count
bound, at the cost of a checkpoint-format version. The streaming engine breeds as
soon as two outcomes exist; breeding only once the archive is full was measured
on the lander example and changed nothing, so it stays unimplemented. The batch
`Engine` spawns one goroutine per candidate under a semaphore and reallocates
offspring every generation; a fixed worker set over an atomic index and a free
list would remove both. `RouletteSelector` rebuilds its cumulative table on every
`Select`; cache it by archive version. `registry.Stats` restates
`genetic.PoolStats` field for field and `SpeciesConfig.PerturbationStdDev`
restates `EngineConfig.PerturbationStrength`; collapse each pair. The `fitness`
context keys and most `tracking` metric keys are conventions of this game, and
the `persistence` default codec is the one external dependency: make JSON the
default and move the TOML codec to the caller, or drop the subpackage.

## Engine

### Initialize systems from the engine at startup too

- Priority: P3
- Affected files: `internal/app/app.go` (`initWorld`, `initScheduler`), each
  system's constructor in `internal/system`, the system tests

A reset re-initializes every system through `World.InitSystems` in dependency
order; at startup each constructor still calls its own `Init`. Moving that call
into the engine has to keep three things: the journal anchor reads the RNG session
the construction-time draws advance, before the scheduler exists; `MetaSystem` is
added once the context exists; and the system tests construct systems standalone
and expect them usable.

### Give the composite lifecycle methods a user

- Priority: P3
- Affected files: `internal/system/composite.go`

`CompositeSystem` carries `handleEmptyComposite`, `CreateHeader`, `AddMember`,
`DestroyComposite` and `GetAnchorForMember`, designed for building and tearing
down composites at run time, but no system or scenario uses them. A species or
scenario that assembles composites would; it reaches them through events, since
another system may not call them directly.

## Tests

### Fuzz the join handshake

- Priority: P1
- Affected files: `internal/network` (join and peer-link handshakes, admission)
- Guide: [Session fleet](kubernetes-fleet.md#4-security-posture) §4

The game port is unauthenticated by decision and reachable from the Internet, and
§4 lists what bounds a stranger on it. What it lacks is a fuzz target in
`internal/network` for malformed, oversized, replayed and half-open handshakes,
beside the frame and upgrade targets `pkg/websocket` already has.
