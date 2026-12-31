# FSM and Gameplay Configuration

vif's encounter progression is a generic hierarchical state machine
bound to the game through a small host adapter. TOML defines regions, state
hierarchies, transitions, guards, and actions; Go systems implement the actual
mechanics those actions request.

## 1. Boundary and data flow

```mermaid
flowchart TD
    TOML["game and region TOML"] --> Loader["generic FSM loader"]
    Loader --> Graph["validated immutable graph"]
    Scheduler["game tick and events"] --> Machine["Machine[*World]"]
    Graph --> Machine
    Machine --> Host["std.Host adapter"]
    Host --> Game["events, status, config, systems"]
```

`internal/fsm` is generic over its context type and imports no gameplay
systems. `internal/fsm/std` defines reusable actions/guards against a capability
`Host[T]`. `internal/manifest/fsm_bridge.go` supplies those capabilities for
`*engine.World`. A nil `Host` field leaves its actions inert and its guards false,
so a config still loads, and a nil `Seed` roots every `RandomVar` draw at zero;
with `Host.Refuse` set, `EmitEvent` and the system actions fail the load instead
when their hook is nil, and `-schema` leaves them out of that vocabulary. Bot
graphs run the same machine and library over a bot's own context with such a host
([Bots](bots.md#shared-vocabulary)).

The result is a strict policy/mechanism split:

- TOML decides when encounters start, end, repeat, pause, or escalate;
- the FSM decides deterministic transition semantics;
- events request mechanics without knowing which state caused them;
- systems implement mechanics without knowing the campaign graph.

## 2. Scenario resolution

The scenario entry is resolved in this order:

1. `-s <path-or-name>`, defaulting to `[paths] scenario` in `vif.toml`, where a
   path is an entry file or a directory holding `scenario.toml`, and a name, at
   any depth below `scenario/`, or a path below it resolves in the configured
   roots ([Filesystem layout §3](filesystem-layout.md#3-resolution-policy));
2. a scenario named `fighter` under a root passed with `-config-dir` (or
   `[paths] root`);
3. the same under the user config root, normally `~/.config/vif`;
4. the same under the checkout's `wad/` for a binary in its `bin/`, then under
   each system root, `/usr/local/etc/vif` and `/etc/vif`;
5. the embedded `fighter` campaign in `internal/asset/scenario/`.

`-s fighter` also falls back to that campaign when no root holds an override; there
is no duplicate `fighter` scenario under `wad/`.

All external resources share this root hierarchy; see
[External filesystem layout](filesystem-layout.md) for the categorized tree and
resolution policy.

The resolved entry and every file it names, its macro, region, program, map, corpus
and bot files (`fsm.ScenarioFiles`), are read whole into a `resource.Scenario`
before the FSM loads, and the loader reads that rather than the host filesystem.
The read resolves the document once: the behavior compile and the machine each
take a copy (`Scenario.Document`), and the built-in scenario is read once a
process. Resolved four times a run, the 1,800 Apps `internal/app`'s tests build
took 15.4 s of CPU, and take 7.7 s. A scenario holds at most 64 `.toml` files,
256 KiB each and 1 MiB in all, whether read from disk or received from a peer.
It is identified by its name and by the SHA-256 of its canonical form, which is
what a replay and a join are refused on; `-check` prints both.

A scenario need not be on this host at all. A joining participant whose own
resolved scenario does not match the session's digest asks the coordinator for
those bytes during the handshake and holds them in memory;
`resource.Options.Provided` is that scenario, and it wins
over every other selector because the run holding one has already agreed to
simulate exactly those bytes. See
[Services and networking](services-and-networking.md#72-join-identity-and-who-decides-it).

A run plays one scenario. The regions a scenario declares register one metric set
each, and `Scheduler.Prepare` freezes the registry before the first tick, so
loading a second scenario into a running machine would need keys the frozen set
does not hold. `:n <scenario>` therefore ends the run and starts another on the
same command line with a different `-s`; `resource.ValidateScenario` proves the
new one loads before the old one is torn down, and a name that resolves to the
running scenario's digest resets the game instead. In a live session only the
host may change scenario.

`-d` selects the embedded scenario and content. It is mutually exclusive with
`-s` and `-f`; combining them fails validation.

Region files are resolved through the same filesystem as the entry file and
relative to its directory. They may contain only `[states]`; nested region
declarations or other top-level keys are rejected. The entry's `macro_files` resolve
the same way and are scenario files too, so the digest covers them; every file
expands against the entry's macros before regions merge ([TOML macros](toml-macros.md)).
Circular includes and duplicate state names are errors, and a path outside the
entry's directory is rejected. The entry's `[behaviors]` files are scenario files
in the same way, each a behavior program compiled once per run
([FSM reference](fsm-reference.md#behavior-programs)), and its `[loot]`, `[drops]`
and `[maps]` compile with them ([FSM reference: Loot](fsm-reference.md#loot),
[Maps](fsm-reference.md#maps)).

Use `vif -check [-s <name-or-path>]` to resolve, load and validate the scenario
plus its behavior programs, loot and maps, keymap, audio overrides, content and
every bot graph without starting the terminal game. `vif -schema` prints generated
JSON describing known events and their payload fields, the names an enum field
takes, the vocabularies of a scenario, a bot graph and a behavior program with
their arguments, what a bot graph's network reads and asks for, comparison
operators and script-visible config fields.

## 3. Root schema

```toml
description = "A short description for scenario selection."
min_players = 1
max_players = 4
macro_files = ["macros.toml"]

[systems]
disabled_systems = ["system_runtime_name"] # or only_systems = [...], not both

[map]
min_width = 50
min_height = 20

[navigation]
field_refresh_ticks = 4

[regions.main]
initial = "MainBoot"
file = "main.toml"
background = false
enabled_systems = ["glyph"]
disabled_systems = ["particle"]

[regions.boss]
file = "boss.toml" # no initial: dynamic region

[regions.puzzle]
file = "puzzle.toml"
only_systems = ["typing", "button"] # or disabled_systems, not both
```

| Field | Meaning |
|---|---|
| `description` | Optional short scenario summary, carried with the scenario during transfers. |
| `min_players`, `max_players` | How many players, bots counted, the scenario runs with: `0..parameter.MaxPlayers`, max at least 1 and min. Undeclared, 1 and a full roster. `max_players` is a ceiling beside `-players`, the lower one holding, and a startup lobby waits for `min_players` ([Runtime §1.2](runtime.md#12-the-dedicated-host)); a min of 0 waits for one until a game with nobody in it can run. A scenario a local event moves seats one, and a max of 1 takes no bot beside its player, though a bot may play it alone ([FSM reference](fsm-reference.md#transitions)). |
| `macro_files`, `macros` | Macro libraries and definitions every scenario file may invoke ([TOML macros](toml-macros.md)). |
| `bots` | The bot documents made for the scenario's map, files of its own listed in order and named by their files; the first is the bot a seat that names no graph plays ([Bots: Writing a graph](bots.md#writing-a-graph)). |
| `systems.disabled_systems` | Systems the baseline leaves off. Names are validated against runtime `System.Name()` values. |
| `systems.only_systems` | Every toggled system not named is off in the baseline; the inverse of `disabled_systems`, for a scenario that needs few mechanics. `behavior` toggles too, so a list that narrows names it to run data species. |
| `map.min_width`, `map.min_height` | Floor under the map's size, positive integers a map can hold, applied before the FSM boots and by every resize, reset and map setup; a smaller terminal crops the view and the camera follows the cursor. |
| `map.fixed` | `"WxH"`, the size a scenario's map holds throughout, for front-ends such as the fleet lobby; the scenario's map setups are what hold it. A scenario whose regions size the map differently leaves it out. |
| `map.cursors` | `false` rosters each player's slot with no cursor on the map, `"fixed"` stands a whole cursor where it spawned, unmoved by its player and undrawn; `true`, a free cursor, when unset ([FSM reference: Cursor Lifecycle](fsm-reference.md#cursor-lifecycle)). |
| `map.step` | `"WxH"`, the block a cursor walks: `h`, `j`, `k`, `l` and the arrows take it a block a press, a count that many, a cell at a time over `parameter.StepWalkDuration`, and a block a wall or the map's edge stands in is a bump; no other motion, jump or pointer moves it ([Input and modes §1](input-and-modes.md#1-input-pipeline)). The cursor shows as a walker, a figure three cells each way ([Rendering: Local and peer cursors](rendering.md#local-and-peer-cursors)). Not with `cursors = false` or `"fixed"`. |
| `navigation.field_refresh_ticks` | How often, in ticks, a navigator or drop out of sight reads its flow field, holding the way it read between ([Navigation §4](navigation-design.md#4-throttle-phase-and-laziness)); 1, every tick, when unset. |
| `navigation.route_rebuild_ticks` | The fewest ticks between two rebuilds of a stale gateway route graph; 20 when unset. |
| `content`, `keymap`, `behaviors`, `loot`, `drops`, `maps` | The scenario's own corpus, play keys over the player's keymap, behavior programs, loot kinds, drop tables and maps ([FSM reference](fsm-reference.md#root-config-scenariotoml)). |
| `regions.<name>.initial` | Initial state for a region started during machine initialization: its boot, settled before the clock starts (§5). Omit for a region spawned later. |
| `file` | File supplying additional `[states.*]` tables. |
| `background` | Keeps the region out of the foreground summary the status bar shows; it still updates, handles events and publishes its own `fsm.<region>.*` metrics. |
| `enabled_systems` | Systems on while the region runs. |
| `disabled_systems` | Systems off while the region runs, unless a running system requires one. |
| `only_systems` | While the region runs, every toggled system that neither this list nor another running region names is off; the region's narrowed phase, exclusive with its `disabled_systems`. |

Initial regions are sorted by name before startup. That sorted insertion order
becomes their deterministic update/event order. Dynamically spawned regions are
appended in spawn order. A capture carries the machine's order and an import
adopts it, so an installed machine runs its regions as the sender does.

## 4. States and hierarchy

```toml
[states.Wave]
parent = "Root"
on_enter = [
    { action = "SetVar", payload = { name = "remaining", value = 5 } },
]
on_update = []
on_exit = []
transitions = []

[states.WaveActive]
parent = "Wave"
```

Every state defaults to parent `Root`. The loader assigns deterministic state
IDs by sorted state name, verifies parent references, and compiles root-to-leaf
paths for least-common-ancestor transitions. User actions are forbidden on the
shared `Root` node because they would execute once per active region; put
one-shot work in a dedicated initial state.

Each live region owns:

- its name and active leaf state;
- the root-to-leaf active path;
- time in the active leaf;
- a pause flag;
- delayed actions associated with state owners.

Variables are signed 64-bit integers shared across all regions of one machine;
region spawn and terminate leave them alone. A game reset runs every region's
`on_exit` leaf to root, clears regions, variables and delayed actions, and
re-initializes the initial regions
([Runtime](runtime.md#10-reset-and-operator-state)).

## 5. Tick processing

For each unpaused active region, a game tick performs:

```mermaid
flowchart TD
    Time["advance TimeInState"] --> Delayed["run elapsed delayed actions"]
    Delayed --> Update["on_update root to leaf"]
    Update --> Search["search Tick transitions leaf to root"]
    Search --> First["execute first passing transition"]
```

Only one tick transition can be taken per region per FSM update. Within a
state, declaration order is priority. If none passes, lookup bubbles to the
parent. A passing internal `Tick` transition consumes that tick and can shadow
outer tick transitions, so use it deliberately.

The scheduler updates the machine once per game tick by the fixed tick interval,
after the tick's opening settle and before the systems run, and its actions'
events settle with the systems' after them
([Runtime](runtime.md#5-simulation-tick-steps)); a paused game ticks only when
stepped, so region time and delayed countdowns stop with it. A paused region
neither updates nor handles events; other regions continue.

The first `Tick` is the game's start. Every initial state's entry, and every
transition an event of that settle triggers, runs before the clock starts: when the
scenario loads and at each reset, under the start hold a game waits in for its
player's press, where a host's lobby stands and where a joiner lands. That world
is drawn behind the start prompt, so the boot spawns the cursor and sets the map
up, and what belongs to the started game waits for a `Tick` transition out of it: a
region the boot spawns runs its own entry in the same settle, and a timer armed
there would stand frozen on the held map until the press. Every shipped scenario
opens so, its boot state marked: the campaign's `MonitorArm` spawns `main` from the
state its first `Tick` enters, td's `TdSetup` lays the maze and raises its towers
after a `Tick`, and `cave`'s `RaidWait`, recall's `Intro`, dummy's `PlayerStart` and
blank's `MainBoot` each leave on one. A `delay_ms` counts from that `Tick` too.

## 6. Event processing

The event queue offers each event to the FSM before system handlers. For every
unpaused region in its deterministic snapshot, the machine looks for matching
transitions from leaf to root and executes the first whose guard passes.

So a transition reads the world as the event found it (`Scheduler.dispatchOnePass`):
a transition on an event guards on the world (`PayloadCursorDecides`), not on a
status key the event is about to move. A transition on a request runs its entry
before the system that handles the request, so what that system pushes lands after
the entry's events ([FSM reference](fsm-reference.md#splash-text-and-glyph-lines)).
A mode is the router's alone: the tutorial's `Stand` asks for Normal, which the
router takes on its input tick, so a headless test runs `InputTick` too. What must
follow a resize is an engine hook (`engine.Reflower`), not a transition on
`EventScreenResize`, which acts on the map as it stood.

Each region keeps a trigger mask of the event types its active path names, and
the machine their union over unpaused regions, so an event no active state reacts
to is rejected with one bit test. `Reacts` answers for every state, active or not,
which is how a bot driver picks the events its graph sees.

Regions spawned while handling an event do not receive that same event because
iteration uses a snapshot. A region terminated during handling is skipped when
its turn arrives.

```mermaid
sequenceDiagram
    participant Queue
    participant Region
    participant Guard
    participant Actions
    Queue->>Region: event and payload
    Region->>Guard: leaf-to-root candidates
    Guard-->>Region: first passing rule
    Region->>Actions: capture, exit, transition, enter
```

One event may cause one transition in each parallel region. Handling in one
region does not prevent another region from observing it.

In a live session a region moves by the authority's transitions alone
([D-20](domain-design.md#d-20--shared-fsm-regions-move-on-the-authoritys-transitions)):
the authority's machine proposes each it takes, on a tick or an event, as a crossing
every instance applies at one tick, and a guest's evaluates none but those a local
event triggers, which it judges where the event is and asks the authority for,
giving the ask up after twice the apply horizon. A region waiting on a transition
parks the events the state it is to enter reacts to, and handles them there once
the transition lands.

## 7. Transition semantics

```toml
{ trigger = "EventGoldCompleted", target = "Reward" }
{ trigger = "Tick", target = "Timeout",
  guard = "StateTimeExceeds", guard_args = { ms = 5000 } }
{ trigger = "EventSpeciesCreated", internal = true,
  guard = "PayloadSpeciesIn", guard_args = { field = "species", names = ["drain"] },
  actions = [{ action = "IncrementVar", payload = { name = "seen" } }] }
```

Normal transition order is:

1. capture requested payload fields into variables;
2. execute `on_exit` from active leaf up to, but not including, the LCA;
3. remove delayed actions owned by exited states;
4. commit the target path and reset leaf time;
5. execute transition actions;
6. execute `on_enter` from below the LCA to the new leaf.

A transition targeting the current leaf is action-only: it does not exit,
re-enter, or reset `TimeInState`. An `internal = true` transition has no target,
consumes the trigger, runs its actions, and preserves state/time. Internal
transitions declared on ancestors remain active for every descendant.

### Payload capture

`capture_vars` maps an event payload field to an FSM variable:

```toml
{ trigger = "EventSpeciesCreated", target = "Attach",
  guard = "PayloadSpeciesIn", guard_args = { field = "species", names = ["pylon"] },
  capture_vars = { entity = "anchor_id" } }
```

Fields resolve by TOML tag and then Go field name, at load against the trigger's
payload: a field it lacks or cannot convert, or any on `Tick`, fails the load.
Signed/unsigned integers, entity IDs, floats, and booleans are converted to
`int64` (boolean true is 1).
Capture precedes exit/transition/enter actions, so the target state's
`on_enter` can use the value.

## 8. Actions and delayed work

Actions can appear in `on_enter`, `on_update`, `on_exit`, or a transition. Every
action supports an optional guard and `delay_ms`. An action guard sees no event
payload, so a payload guard there fails the load, and is checked when the action
is reached; a delayed action runs unguarded when its delay elapses.

| Group | Actions |
|---|---|
| Variables | `SetVar`, `IncrementVar`, `DecrementVar`, `MultiplyVar`, `DivideVar`, `ModuloVar`, `ClampVar`, `CopyVar`, `RandomVar` |
| Regions | `SpawnRegion`, `TerminateRegion`, `PauseRegion`, `ResumeRegion` |
| Systems | `EnableSystem`, `DisableSystem`, `ReconcileSystems` |
| Game bridge | `EmitEvent` |
| Status/config | `StatusToVar`, `ConfigToVar` |

Variable arithmetic can use literal `value`/`delta` or `source_var`, and can
apply optional `min`/`max` clamps. Division and modulo by zero are no-ops.

`EmitEvent` compiles its event name and payload type at config load time, an enum
field taking its type's names ([FSM reference](fsm-reference.md#event-emission)):

```toml
{ action = "EmitEvent", event = "EventGatewaySpawnRequest",
  payload = { anchor_entity = 0, species = "eye" },
  payload_vars = { anchor_entity = "anchor_id" } }
```

`payload_vars` can replace nested fields using quoted dot paths such as
`"rooms.0.center_x"`. Struct segments use TOML tags first; numeric segments
index an already populated slice. Injection does not append elements. A
string field takes the value in place of each `{}`, so a status message can
carry a count. `pick = { field, var, from }` sets one field to the entry of
`from` its variable names, modulo the list's length, each entry checked at load
as that field's value, so a value chosen from a list is data rather than an
edge per entry, and `origin` names the corner, edge or center of the map the
payload's cell counts from ([FSM reference](fsm-reference.md#event-emission)).

`RandomVar` sets `name` to a draw in `[min, max]` from the run's shared seed, an
optional `seed_var` and the required `index_var`, so a sequence replays from its
index on every instance instead of being stored.

An action with no `payload` table still emits the registered payload type,
zero-valued, which is what makes an effect's *scope* configurable without
touching the regions that do not care about it. A region is session-wide: every
instance runs the same machine and enters the same state, so an effect it raises
reaches every participant, each raising its own; the host pushes a `ClassLocal`
event with `PushLocal`, which never replicates. Where that is wrong — the
quasar's grayout and drain pause belong to the one cursor the quasar was fused
from — the event carries `CursorScopePayload`, entity zero means session-wide,
and the region injects the owner it already elected by:

```toml
{ action = "EmitEvent", event = "EventDrainPause",
  payload = { entity = 0 }, payload_vars = { entity = "fuse_owner" } }
```

Only the instance simulating that cursor acts on it; an `EmitEvent` of the same
event with entity zero stays session-wide.

A delayed action is scheduled against its owning state and counts down in
region time. It survives child-to-child transitions while its owner remains on
the active path and is discarded when that owner exits. Transition-delayed
actions are owned by the target state; internal-transition-delayed actions by
the current leaf.

## 9. Guards

Comparison operators are `eq`, `neq`, `gt`, `gte`, `lt`, and `lte`; an omitted
`op` compares for equality, and any other fails the load.

| Guard | Arguments | Meaning |
|---|---|---|
| `StateTimeExceeds` | `ms` or `ms_var` | Active leaf time has reached the duration, or the milliseconds a variable holds as it is read. |
| `RegionExists` | `region` | Named region is spawned, paused or not. |
| `VarEquals` | `var`, `value` | FSM variable equality. |
| `VarCompare` | `var`, `op`, `value` | Variable/literal comparison. |
| `VarCompareVar` | `var_a`, `op`, `var_b` | Variable/variable comparison. |
| `StatusBoolEquals` | `key`, `value` | Live boolean status metric comparison. |
| `StatusIntCompare` | `key`, `op`, `value`, `since` | Live integer status metric comparison; `since` counts from a variable `StatusToVar` set. |
| `ConfigIntCompare` | `field`, `op`, `value` | Supported integer config field comparison. |
| `ConfigBoolCompare` | `field`, `value` | Supported boolean config field comparison. |
| `PayloadIntCompare` | `field`, `op`, `value` | Event payload numeric field comparison. |
| `PayloadIntCompareVar` | `field`, `op`, `var` | Event payload numeric field against an FSM variable. |
| `PayloadBoolEquals` | `field`, `value` | Event payload boolean field comparison. |
| `PayloadStringEquals` | `field`, `value` | Event payload string field comparison. |
| `PayloadSpeciesIn` | `field`, `names` | Event payload species is one of the named code species or behavior programs, resolved at load. |
| `PayloadCursorDecides` | `field` | The cursor the payload field names is one whose defeat decides the game: a person's in play, or a bot's in play where no person holds a place. |
| `PayloadCovers` | `x`, `y` | The event's range of cells, a delete's span, rows or block, takes the cell. |
| `PayloadExists` | none | Event payload is non-nil. |
| `And`, `Or` | `guards`: array of `{ name, args }` | Recursively combine parameterized/static guards; an empty list passes. |
| `Not` | `guard`: one `{ name, args }` | Negates one guard. |
| `AlwaysTrue` | none | Always passes. |
| `StateTimeExceeds2s`, `StateTimeExceeds10s` | none | Convenience static duration guards. |

`ConfigToVar` and the config guards expose only the fields in
`internal/engine/config_access.go`, bound at load, not arbitrary
reflection over the resource. Consult `-schema` and
[the authoring reference](fsm-reference.md#config-fields) when authoring.

## 10. Region lifecycle and system policy

`SpawnRegion` validates the declared region and initial state at load, creates a
fresh runtime region, then performs root-to-leaf entry. `TerminateRegion` runs the
active path's `on_exit` leaf to root, then removes the runtime region and its
delayed actions; issued from one of the region's own lists, it waits for that
list's end, and the phase stops there
([reference notes](fsm-reference.md#notes)). Pause/resume preserves active state
and time.

The root `[systems]` table sets the baseline: every system but `disabled_systems`,
or only `only_systems`. The running regions, those neither paused nor ending,
adjust it: when any has `only_systems`, the union of those lists replaces the
baseline, so regions beside a narrowed phase keep what they name; every running
region's `enabled_systems` add to that and its `disabled_systems` take away. A
region with `only_systems` decides every toggled system, any other the systems its
lists name. `ReconcileSystems` sets the systems to that wanted set after
initialization, a reset and a capture import, and the four region actions and every
`:region` operation run it whenever the running set changes, so a phase's toggles
end with the phase. A system a running region decides, or whose wanted state
changed, goes to it; any other keeps what an action or the `:system` command left
it at. Toggles travel as `EventMetaSystemCommandRequest` events. This keeps
mechanics constructed but dormant until needed.

System lists use runtime names, which equal their manifest keys. A system toggles
only if it subscribes to and honors `EventMetaSystemCommandRequest`; `cursor`,
`camera`, `meta` and `network` do not, so no list can strand the roster, the view,
pause and reset, or a session's peers.

A disable is checked against the declared dependency graph. `-check` rejects a
config that leaves an enabled system without a required dependency, naming the
region, or `[systems]` when the root list itself does; it judges each region alone,
on its `only_systems` or the baseline, since a union of closed sets stays closed.
At run time every system left running keeps what it requires on, whoever turned it
on: `ReconcileSystems` keeps a dependency on against `disabled_systems` and turns one
back on for a system it starts, and `World.AllowSystemDisable` refuses a
`DisableSystem` action or the `:system` command while a running system requires the
target. A dependent that is off holds nothing on, so disabling both ends stays
legal; an optional dependency is reported once, not per resume.

### Installing a captured machine

A capture carries each active region's state name, dwell and pause flag, the
variables, and pending delayed actions by compiled action ID; the graph travels
with the build. Import has a staging form (`Machine.Import`) and a live one
(`ImportReconciled`). Both resolve the whole capture before mutating the machine,
so a name or action ID this build lacks refuses it; the staging form then places
the state without side effects. Regions the capture omits stop.
`Scheduler.ImportFSM` then reconciles system toggles, since an installed position
runs no entry actions, and republishes region telemetry.

The live form also reconciles persistent local lifecycle. Ordinary entry and exit
actions do not replay: their Shared results are already in the capture, and
one-shot local rewards or presentation bursts must not happen twice. A config
author explicitly marks only durable `ClassLocal` `EmitEvent` actions:

```toml
[states.QuasarHold]
parent = "Root"
on_enter = [
  { action = "EmitEvent", event = "EventGrayoutStart",
    payload = { entity = 0 }, payload_vars = { entity = "fuse_owner" }, reconcile = true },
  { action = "EmitEvent", event = "EventDrainPause",
    payload = { entity = 0 }, payload_vars = { entity = "fuse_owner" }, reconcile = true },
]
on_exit = [
  { action = "EmitEvent", event = "EventGrayoutEnd",
    payload = { entity = 0 }, payload_vars = { entity = "fuse_owner" }, reconcile = true },
  { action = "EmitEvent", event = "EventDrainResume",
    payload = { entity = 0 }, payload_vars = { entity = "fuse_owner" }, reconcile = true },
]
```

On import, marked actions on paths no longer held run leaf-to-root against the old
variables. After placement, marked entries run root-to-leaf against imported
variables. All releases precede all acquisitions, so a quasar-to-storm handoff
cannot clear the storm's new drain pause. If a referenced `payload_vars` value
changes while the path stays active, the owning path is exited and re-entered to
move the scope. Deleting a region is an exit, so a correction that retires a
quasar also lifts the guest's grayout and drain pause.

Load validation restricts `reconcile = true` to immediate, unguarded
`ClassLocal` `EmitEvent` actions in `on_enter`/`on_exit`. Persistent effects should
be acquired/released on a common parent state; one-shot fuse, spawn, reward,
message, sound, and strobe actions remain on child states and unmarked.

### Operator region primitives

`:region` exposes the scheduler-owned region lifecycle without reaching
through `App` to the machine:

| Command | Primitive |
|---|---|
| `:region list` | Report every declared region and whether it is active, paused, and in which state. |
| `:region spawn <name> <state>` | Spawn one declared inactive region at a named state. |
| `:region pause <name>` | Pause one active region without changing its state/time. |
| `:region resume <name>` | Resume one active region. |
| `:region terminate <name>` | Exit and remove one active region and its delayed work. |

Each command publishes exactly one `EventFSMRegionRequest` primitive. Compound
policy remains explicit: for example, entering a region that an escalation
chain would normally reach is issued as `pause` and then `spawn`, not hidden in
one command. Every successful mutating operation reapplies region system policy.
`:region` is unavailable in a live session and in a replay, where `:r` is `:replay`.

### Telemetry and transition taps

Before registry freeze, the scheduler registers five metrics for every
declared region:

`fsm.<region>.state`, `.index`, `.elapsed`, `.max_duration`, and `.paused`.

`.index` is the state's position in name order and `.max_duration` the `ms` of the
state's own `StateTimeExceeds` transition guard, zero when it has none or reads
its bound from a variable (`ms_var`). Inactive
regions publish `-`, `-1`, zero durations, and `false`. The foreground summary the
status bar shows (`fsm.state`, `fsm.elapsed`, `fsm.max_duration`,
`fsm.state_index`, `fsm.state_count`) follows the first unpaused region that is
not `background` and keeps its last value while there is none; the per-region
sets show simultaneous background activity.

`Machine.OnTransition` observes every transition before any of its actions run,
internal and self transitions flagged as internal, and `Machine.OnRegion` every
region `init`, `spawn`, `pause`, `resume` and `terminate`. The scheduler logs transitions
at debug and region operations at info under `sub="fsm"`
([Logging](logging-and-diagnostics.md#subfsm)). These are observation taps, not
policy callbacks.

`:log rec fsm on` asks the flight recorder to flush on each external
transition with reason `fsm:<region>`; it is off by default because a busy FSM
would otherwise write continuously. `:step ... fsm` uses the same transition
tap to trip a run-until breakpoint after the transition record is emitted.
Standing breakpoints use the same taps: `:d break state <name>` pauses on a
transition into that state or a region starting in it, `:d break region <name>`
on that region's init or spawn.

## 11. Authoring pattern

A maintainable scenario usually separates concerns into regions:

```mermaid
flowchart TD
    Monitor["background monitor"] --> Reset["global failure/reset policy"]
    Main["main encounter loop"] --> Boss["dynamic boss region"]
    Boss --> Main
    Side["optional side objective"] --> Main
```

- Put perpetual failure or resource monitoring in a background region.
- Spawn the required cursor roster from an initial/background region and wait
  for `EventCursorSpawned` (or retry `EventCursorSpawnFailed`) before emitting
  player-state events. A new world intentionally contains no cursor.
- Open play on the first `Tick`: the initial state is the boot, settled before the
  clock starts (§5), where the cursor is spawned and the map set up; a `Tick`
  transition out of it starts what the game counts, as every shipped scenario's does.
- Put one encounter family in one external state file.
- Spawn boss/side regions dynamically and pause the loop they supersede.
- Treat system status metrics as observations and events as domain facts.
- Use defensive tick transitions when an expected destruction event could be
  absent because an entity went out of bounds or a scenario was modified.
- Leave a spawn's setup state on the spawn's own event (`EventSpeciesCreated`,
  `EventGoldSpawned`) rather than on a clock, and send a refused spawn to a retry
  state, as `StormSetupRetry`, td's `StSpawnRetry` and gold's retry on
  `EventGoldSpawnFailed` do. After a flat delay, the active state's defensive
  timeout would retire a region whose spawn was refused as if it had been fought.
  What an entry action establishes for a later guard has to be carried state, such
  as an FSM variable set through `StatusToVar`: a receiver installed into a state
  never ran its `on_enter`.
- Run a cycle beside a phase as children of the state that holds it, as the
  Kraken's and the tower's gold cycles stand under `KrakenActive` and
  `TowerActive` (`Gold*` in `macros.toml`): the parent's transitions end any
  child, and a transition into the phase targets the cycle's first state. A state
  given children is a leaf no longer, so `fsm.<region>.state` never reads its
  name again, and a test or a script that waited on it waits on a child's. A phase
  that goes through states of its own has its cycle in a background region instead,
  spawned as the state holding them all is entered and terminated as it is left, as
  `StormHold` does `storm_gold`, so it ends whichever way the phase does.
- Keep actions small; complex mechanics should remain Go systems triggered by a
  typed event.

The embedded campaign uses `main`, `quasar`, `storm`, `kraken`, `devourer`,
`tower`, the `handover` from a defended tower back to `main`, a background
`monitor` that owns cursor boot/retry, pays gold completions wherever the
sequence ends, and resets on `session.any_defeated`, a background `storm_gold`,
which keeps a gold sequence standing through the storm's region, and a background
`bonus`, which the monitor opens with `main`, sending in a runner that carries a
boost within each minute, drawn from the list of the region holding the map, which
`RegionExists` tells it as the minute runs out. The monitor's guard aggregates
replicated owner defeat reports; it does not read instance-local energy or heat
mirrors. It counts the persons' cursors in play, or every bot's in play where no
person holds a place, so a bot's defeat resets nothing beside a person. Encounter
`EventMapSetup` actions that clear pair `clear_entities = true` with
`preserve_loot = true`, so a map change keeps uncollected rewards; a Kraken's
return to `main` clears only its maze, keeping the text, and the Devourer's
region clears nothing but a runner and swarms. A defeat emits
`EventGameResetRequest`, the same new game `:n` starts, which clears the world,
rewards included. The full current flow is summarized in
[Gameplay design](gameplay.md), and [the authoring reference](fsm-reference.md)
shows cursor spawn payloads and capture.

## 12. Validation rules and diagnostics

Reading and loading a scenario validates at least:

- scenario file count, sizes and names, and the entry's `description` and `[map]`;
- presence of regions and valid initial states;
- unique state names and valid parent/target references;
- known event, guard, and action names;
- every key and value, guard and action arguments and event payloads included, an
  enum field's name among its type's;
- an event payload whose system can run what it says (`event.Faulted`): a missile request
  with targets names hit entities and no more missiles than its stagger leaves flying, a
  maze's rooms and their number fit some map, a route graph's footprint is one a body
  steers by, its header on it, and a particle's cell is one some map has;
- legal internal transitions, no actions on `Root`, and `reconcile` placement;
- external-file cycles, illegal top-level content, and duplicate states;
- macro definitions and what they invoke, placed by a file or not, argument
  names and types, recursion and expansion bounds;
- state hierarchy/path validity;
- `only_systems` beside `disabled_systems`, at the root or in one region, and, in
  `resource.ValidateScenario`, unknown system names, required dependencies left
  disabled, and a transition a local event triggers in a scenario whose
  `max_players` is above 1 (`resource.CheckLocalTriggers`).

A key the loader does not read fails the load
(`states.A: unknown key "on_entr"`, `guard 'HasTarget': unknown key "whithin"`,
`action 'Text' takes no payload_vars`), as does a value its field cannot hold, at
the deepest field, element or entry that fails alone. The entry's top-level keys
are checked against those it reads, `[systems]`, regions, states, transitions and
actions against their config structs, and arguments and payloads through
`internal/fsm/dialect`. The payload field a payload guard or `Own`
reads, or a `capture_vars` key, resolves against its trigger's event and a
`payload_vars` key against the decoded payload, each of a kind it reads or writes
(`event 'EventSpeciesKilled' carries no number field 'specie'`), and a behavior
spawn or cancel request's `program` names one of the scenario's programs. Every
load checks, at startup, on a mid-run scenario change and for a scenario received
on joining; nothing is checked per event, but for what a payload's system can run: a
variable or an origin sets a field after the load, so that system asks again of the map it
runs on, and does nothing for a payload it cannot.

A fault is one line (`dialect.Fault`): the file it sits in, the key path there
and why (`main.toml: states.Boot.on_enter[1]: unknown action function
'Frobnicate'`). A stage counts the path in the document it read, the scenario
resolved, and `fsm.Locate` places it: in the region file a state came from, the
file a program or a map was read from, else the entry. An index counts an
array's elements as written, an invocation as the one element it is whatever it
expands to, read off the expansion's `macro.Origin`, and a path that runs into an
invocation ends at it, at `expand[n]` for a key an `expand` gave its table. A
fault in a macro's definition is placed as the scenario is read, in the file
that defines the macro (`macros.toml: macros.Wait.body.transitions[0]: unknown
macro "Edge"`). `resource.ValidateScenario` runs every stage, the programs
with the loot and maps, the machine, the systems and the local triggers, whatever
the one before found: the programs' names are declared to the machine even where
a program fails, and only a scenario that cannot be read stops it. A run's start
places what its own load refuses the same way; a caller places the faults before
it wraps them, as a wrapped error is no longer one `Locate` reads. It does not
execute a full playthrough; runtime conditions and balance still require
tests/manual exercise.

## 13. Example

```toml
[regions.wave]
initial = "WaveStart"

[states.WaveStart]
on_enter = [
    { action = "SetVar", payload = { name = "kills", value = 0 } },
    { action = "EmitEvent", event = "EventDrainResume" },
]
transitions = [
    { trigger = "EventSpeciesKilled", internal = true,
      guard = "PayloadSpeciesIn", guard_args = { field = "species", names = ["drain"] },
      actions = [{ action = "IncrementVar", payload = { name = "kills" } }] },
    { trigger = "Tick", target = "WaveDone", guard = "VarCompare",
      guard_args = { var = "kills", op = "gte", value = 10 } },
]

[states.WaveDone]
on_enter = [
    { action = "EmitEvent", event = "EventDrainPause" },
]
```

In a real scenario, use the existing kill status metrics unless a local counter
has a distinct semantic purpose. The example mainly demonstrates an internal
event counter plus an outer tick transition.

## 14. Source map

| Concern | Primary source |
|---|---|
| Runtime semantics | `internal/fsm/machine.go`, `types.go` |
| Capture export/import and reconcile | `internal/fsm/export.go` |
| Region commands and scheduler adapter | `internal/mode/commands.go`, `internal/engine/scheduler.go` |
| TOML schema/compiler | `internal/fsm/config.go`, `loader.go`, `builder.go` |
| External and macro files, placing a fault in its file | `internal/fsm/file_loader.go` |
| Macro expansion | `lixenwraith/toml/macro` |
| Scenario resolution, canonical form, `-check` | `internal/resource/resolve.go`, `scenario.go`, `check.go` |
| Standard actions/guards | `internal/fsm/std/*.go` |
| Ops, strict argument decode, guard trees, vocabulary entries, load faults | `internal/fsm/dialect` |
| Game host adapter, config fields, `-schema` | `internal/manifest/fsm_bridge.go`, `internal/engine/config_access.go`, `internal/manifest/schema.go` |
| Current embedded campaign | `internal/asset/scenario/*.toml` |
| External examples | `wad/scenario/base/*` |
| Extended syntax examples | `doc/fsm-reference.md` |
