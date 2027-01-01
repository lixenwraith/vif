# FSM Configuration Reference

## Configuration Resolution

Entry config search order:

1. `-s <path-or-name>`, or `[paths] scenario` in `vif.toml` — file, directory
   containing `scenario.toml`, or a name, at any depth below `scenario/`, or a
   path below it, resolved under the configured roots;
2. a scenario named `fighter` under `-config-dir <root>`;
3. the same under the user root, normally `~/.config/vif`;
4. the same under the checkout's `wad/` for a binary in its `bin/`, then under
   `/usr/local/etc/vif` and `/etc/vif`;
5. the embedded `fighter` scenario (`internal/asset/scenario/`; forced with `-d`).

`-d` is mutually exclusive with both `-s` and `-f`; by itself it selects the
embedded scenario and content corpus. For the runtime design behind this reference, see
[`doc/fsm-and-configuration.md`](fsm-and-configuration.md). The complete
cross-resource order is in [`doc/filesystem-layout.md`](filesystem-layout.md). A bot
graph is written in this dialect with its own actions and guards
([Bots](bots.md#writing-a-graph)).

The embedded campaign is the only shipped source of `fighter`; `-s fighter` falls
back to it. A scenario named `fighter` in a root is an optional user override.

Region `file`, `macro_files`, behavior program and map `file` references resolve
relative to the entry config's directory and cannot climb out of it. A region file
holds only `[states]`, and a state defined twice across files fails the load. A
scenario is at most 64 `.toml` files, 256 KiB each and 1 MiB in all. A joiner
plays the coordinator's exact bytes: its own copy when the digests match, else the
coordinator's, sent under the same bounds, held in memory and saved in its
`downloads/` when `[session] save_downloads` asks. Installed layout:

```text
~/.config/vif/
├── scenario/
│   ├── fighter/               # optional override: a copy of internal/asset/scenario/
│   ├── downloads/             # what sessions' hosts sent, as td-3f2a9c1b0e7d/
│   └── base/                  # the shipped scenarios
│       ├── armada/            # scenario.toml and stars.toml, its corpus
│       ├── blank/, dummy/, magic/, recall/  # scenario.toml alone
│       ├── shadows/           # scenario.toml and behavior/beholder.toml
│       ├── cave/
│       │   ├── scenario.toml
│       │   ├── macros.toml
│       │   ├── behavior/strata/scarab.toml  # a behavior program, one per raider type
│       │   └── bot/cave.toml  # a bot made for its map
│       ├── td/
│       │   ├── scenario.toml
│       │   ├── td_macros.toml # macro library
│       │   └── td_*.toml      # region files
│       └── tutorial/
│           ├── scenario.toml
│           └── lessons.toml   # the corpus the scenario carries
└── input/
    └── keymap.toml
```

`vif -check [-s <name-or-path>]` validates the resolved settings, scenario (FSM, the
system names it toggles, the required dependencies a disable strands, a local
event's transition beside a `max_players` above 1, and its behavior programs, loot
and maps), keymap, audio overrides, content and every bot graph, then exits; every
fault of the scenario is reported in one pass, a line each naming its file and key
path ([FSM §12](fsm-and-configuration.md#12-validation-rules-and-diagnostics)). `vif -schema` prints the machine
schema (events with payload fields and the names an enum field takes; the guards
and actions of a scenario, a bot graph and a behavior program with their
arguments; a bot network's inputs and outputs; operators and config fields) as
JSON.

---

## Root Config (`scenario.toml`)

```toml
description = "A short description for scenario selection."
min_players = 1                     # Players it runs with, bots counted (optional; 1)
max_players = 4                     # A ceiling, the lower of it and -players holding (optional; a full roster)
macro_files = ["macros.toml"]       # Macro libraries, relative to this file
bots = ["bot/pilot.toml"]           # The bots made for this map, relative to this file; a seat naming no graph plays the first

[content]                           # The scenario's own corpus, carried in its container: the run types it, not its content root
files = ["lessons.toml"]            # Corpus files, relative to this file
blocks = true                       # Lay each block whole on rows of its own, or pass it over; line by line when unset

[systems]
disabled_systems = ["system_name", ...] # Disabled at FSM init
only_systems = ["system_name", ...]     # Or (not both): every other toggled system disabled

[map]
min_width = 50                      # Floor under the map's size (optional)
min_height = 20
fixed = "500x250"                   # Size the map holds throughout, for front-ends (optional)
cursors = false                     # Players hold slots, no cursor on the map; "fixed" stands each where it spawned (optional)
step = "5x3"                        # A cursor walks blocks this size, a press a block, nothing else moving it, and shows as a walker (optional)

[navigation]
field_refresh_ticks = 4             # Out of sight, read the field every 4 ticks (optional; 1)
route_rebuild_ticks = 20            # Fewest ticks between stale route graph rebuilds (optional)

[behaviors]
scarab = { file = "behavior/strata/scarab.toml" }  # A species of the scenario's own (Behavior Programs)

withheld_loot = ["gale"]            # Code kinds the code species' tables leave out (Loot; optional)

[loot.upgrade]                      # A loot kind of the scenario's own, its keys in Loot
[drops.raider]                      # A drop table kills roll, its keys in Loot

[maps]
rank = { file = "rank.toml" }       # A map the scenario lays by name, inline or its own file (Maps)

[keymap.normal]                     # Play keys over the player's keymap for the run; also
a = "mode_append"                   # [keymap.operator], [keymap.prefix_g]; no system action
[keymap.normal_keys]                # A special key the default gives no system action
ctrl_r = "redo_change"

[regions.region_name]
initial = "StateName"               # Initial state (omit for dynamic regions)
file = "file.toml"                  # External state definitions
background = true                   # Left out of the status bar's fsm.state summary
enabled_systems = ["system_name"]   # On while the region runs
disabled_systems = ["system_name"]  # Off while it runs, unless a running system requires it
only_systems = ["system_name"]      # Or (not both with disabled_systems): every toggled
                                    # system no running region names is off while it runs
```

---

## Macros

A repeated shape is written once and invoked by name; the loader expands it before
anything below sees the document. The entry and its `macro_files` define macros,
and every scenario file, the entry included, invokes them:

```toml
# macros.toml
[macros.Gateway]
params = { group = "int", count = "string", next = "string" }
body = { parent = "Root", on_enter = [
    { action = "EmitEvent", event = "EventGatewaySpawnRequest", payload = { anchor_entity = 0, species = "eye", group_id = "${group}" }, payload_vars = { anchor_entity = "gw_anchor" } },
    { action = "IncrementVar", payload = { name = "${count}" } },
], transitions = [{ trigger = "Tick", target = "${next}" }] }

# a region file
[states]
TdGwTL = { macro = "Gateway", group = 3, count = "l_p1n", next = "TdP1TR" }
```

A body may compute a value from its parameters (`delay_ms = "${100 + button *
200}"`, as `recall` does), and a table's `expand` gives it the keys its
invocations expand to, so one block writes several states. Types, defaults,
splicing into arrays, `each`, expressions, `expand` and the rules are in
[TOML macros](toml-macros.md); `wad/scenario/base/td/td_macros.toml` is a full library.

---

## State Definition

```toml
[states.StateName]
parent = "ParentState"              # Default: "Root"
on_enter = [...]                    # Actions on state entry
on_update = [...]                   # Actions every tick while active
on_exit = [...]                     # Actions on state exit
transitions = [...]                 # Transition rules
```

---

## Transitions

```toml
{ trigger = "EventName", target = "TargetState" }
{ trigger = "EventName", target = "TargetState", guard = "GuardName", guard_args = { ... } }
{ trigger = "Tick", target = "TargetState", guard = "StateTimeExceeds", guard_args = { ms = 1000 } }
```

`Tick` — evaluated every game tick; use with guard to control timing. The first
`Tick` is the game's start: a region's initial state settles before the clock
starts, so an unguarded `Tick` out of it opens play at the player's press
([FSM and configuration §5](fsm-and-configuration.md#5-tick-processing)).

A region is shared state: in a live session the authority's machine takes its
transitions and every instance applies each at one tick, a playout lead after the
authority took it; the unguarded `Tick` hops after a transition's target ride the
same crossing, so a chain of them costs one lead. A `[local]` event (its
class in `internal/event/type.go`) reaches no other instance, so a scenario one
triggers a transition on seats one player: validation (`-check`, a start, `:n`)
refuses it a `max_players` above 1, naming the transition
(`resource.CheckLocalTriggers`). That player's instance judges the transition's
guard, which reads that instance's state, and where it is a guest asks the
authority to take it (D-20): the transition then lands a lead after the ask
applies, as one the authority judged does, and an ask that lands nothing is given
up after twice the apply horizon.

### Variable Capture from Payloads

Extract event payload fields into FSM variables when a transition matches:

```toml
{ trigger = "EventSpeciesCreated", target = "NextState",
  guard = "PayloadSpeciesIn", guard_args = { field = "species", names = ["pylon"] },
  capture_vars = { entity = "pylon_entity" } }
```

`capture_vars` maps payload field names to FSM variable names. Fields resolve by `toml` struct tag first, then Go field name, at load against the trigger's payload, which a `Tick` transition has none of; a payload guard's `field` resolves alike. Captured values are set **before** the target state's `on_enter` executes.

Supported field kinds: all signed and unsigned integer widths (including
`core.Entity`), `float32`, `float64`, and `bool` (`true` = 1, `false` = 0).

Combine with guards and payload injection:

```toml
# Capture a pylon from the shared species response, then inject it into a follow-up request
{ trigger = "EventSpeciesCreated", target = "AttachGateway",
  guard = "PayloadSpeciesIn", guard_args = { field = "species", names = ["pylon"] },
  capture_vars = { entity = "anchor_id" } }
# In AttachGateway on_enter:
{ action = "EmitEvent", event = "EventGatewaySpawnRequest", payload = { anchor_entity = 0 }, payload_vars = { anchor_entity = "anchor_id" } }
```

### Transition Actions

Actions attached to a transition execute between the exit and enter phases:

```toml
{ trigger = "EventGoldCompleted", target = "NextWave", actions = [
    { action = "IncrementVar", payload = { name = "wave" } },
] }
```

Execution order on a matching transition:
`capture_vars` → `on_exit` (leaf → LCA) → transition `actions` → `on_enter` (LCA → target leaf).

A transition targeting the currently active state executes its actions only
(no exit/enter, no time reset).

### Internal Transitions

`internal = true` consumes the trigger without changing state. No `target`,
no `on_exit`/`on_enter`, `TimeInState` unaffected. Declared on a composite
state, it fires while **any** descendant is active — the pattern for counting
events without leaving the current state:

```toml
[states.TowerCycle]
transitions = [
    { trigger = "EventSpeciesKilled", internal = true,
      guard = "PayloadSpeciesIn", guard_args = { field = "species", names = ["pylon"] }, actions = [
        { action = "IncrementVar", payload = { name = "pylons_dead" } },
    ] },
]
```

An internal transition consumes the event/tick and stops bubbling; place it
below higher-priority transitions of the same trigger. An internal `Tick`
transition with a passing guard executes every tick and shadows all outer
`Tick` transitions — equivalent to a guarded `on_update`. In a live session it
crosses as any transition does, and its region takes no `Tick` transition until
it lands, a lead later: a guard its own actions turn false fires once, as solo,
and one that stays true fires once a lead.

---

## Lifecycle Hooks

`on_enter` — root → leaf on entry. `on_exit` — leaf → root on exit.
`on_update` — every tick for **every state on the active path**, root → leaf.

### Delayed Actions

`delay_ms` counts down in region time and survives transitions while the
owning state remains on the active path. Delayed actions are cleared when
their owning state exits. An action's guard is checked when it is scheduled, not
when its delay runs out. Transition actions with `delay_ms` are owned by the
target state; internal-transition actions by the active leaf. Captures store a
deterministic compiled action identity, so delayed entry, update, and transition
actions resume the same work after join or correction.

### Reconciled Local Lifecycle

A live snapshot install moves the Shared FSM directly to the authority's state.
It does not replay normal entry/exit work because the captured Shared world
already contains those results. For a persistent instance-local hold, mark the
immediate `ClassLocal` event actions on the common parent that owns its lifetime:

```toml
[states.EncounterHold]
parent = "Root"
on_enter = [
  { action = "EmitEvent", event = "EventDrainPause", reconcile = true },
]
on_exit = [
  { action = "EmitEvent", event = "EventDrainResume", reconcile = true },
]

[states.EncounterSetup]
parent = "EncounterHold"
```

Marked exits run leaf-to-root with old variables, then marked entries run
root-to-leaf with imported variables. A changed `payload_vars` value, or a
changed variable a `pick` reads, also moves the scope by releasing the old hold
before acquiring the new one. The staging
world emits no reconciliation events.

`reconcile = true` is valid only on an unguarded, non-delayed `EmitEvent` in
`on_enter`/`on_exit`, and its event must be `ClassLocal`. Never mark rewards,
spawns, sounds, strobes, or other one-shot work. Acquisition and release belong
on one common parent so normal transitions and whole-region retirement use the
same boundary.

---

## Actions

### Event Emission

```toml
{ action = "EmitEvent", event = "EventName" }
{ action = "EmitEvent", event = "EventName", payload = { field = value, ... } }
{ action = "EmitEvent", event = "EventHeatAddRequest", payload = { entity = 0, delta = 0 }, payload_vars = { entity = "player_entity", delta = "bonus" } }
{ action = "EmitEvent", event = "EventBehaviorSpawnRequest", payload = { edge = "right", inset = 2 }, payload_vars = { y = "raid_y" }, pick = { field = "program", var = "raid_type", from = ["scarab", "crawler", "crab", "hornet", "spider", "mantis", "beetle", "scorpion"] } }
{ action = "EmitEvent", event = "EventLootSpawnRequest", origin = "center", payload = { type = "energy", x = -12, y = 3 } }
```

The event name and payload are compiled at load: an unknown event, a payload key
its type lacks, a value of the wrong type, or a payload on an event that carries
none fails it. Without `payload` the event carries its payload type zero-valued.
`payload_vars` injects an FSM variable's value into a payload field at runtime;
each key resolves at load against the decoded payload, or the load fails.
Supported field kinds: all signed and unsigned integer widths, `float32`,
`float64`, `bool`, and `string`; a negative value is ignored for an unsigned field.
A string takes the value's decimal form in place of each `{}`, so
`payload = { message = "Level {}" }, payload_vars = { message = "level" }` reads
"Level 3".

A field of an enum type takes one of its type's names, which `vif -schema` lists
under `names` by type: `payload = { type = "gun" }` places a gun. A
mask, as a wall's `block_mask`, takes a name or a list of them standing for their
union (`["cursor", "kinetic"]`). A gateway's `sub_type` takes its `species`' own
kinds (`species = "eye", sub_type = "flame"`), and a species without kinds takes
none. A species field takes a code species or one of the scenario's behavior
programs, as `PayloadSpeciesIn` does, a materialize style field a code style or a
program's own, and a loot field a code kind or one of the scenario's own
([Loot](#loot)). A name its type lacks, or a number, fails
the load, naming the field's path and the names it takes. `:emit` and an
authored script's event decode a payload the same way.

A field with no `toml` tag decodes by its Go name: a wall batch's cells take
`OffsetX`, `OffsetY` and `WallVisualConfig = { ... }`, and a rune field such as
`char` takes the character's code, `43` for `+` (`wad/scenario/base/dummy`'s pads).
A `time.Duration` field (`duration`, `transition_time`, `max_lifetime`) is
nanoseconds (`3000000000` for three seconds), where a `duration_ms` field is
milliseconds; `vif -schema` prints each field's type.

`pick` sets one payload field to an entry of `from`: the one its `var`'s value
names, modulo the list's length, a negative value counting back from the last entry.
The draw behind it need not know the list: `cave`'s rock wears the stone art its
seed picks, and the raid draws `raid_type` from 20 bits, takes it modulo two and
adds eight times the art's index and twice the rank it has climbed to, so it spawns
one of that rank's two raider programs in that cave from a list of all thirty-two.
`field` is a dot path, as a `payload_vars` key is, and each entry is checked at
load as that field's value in its payload, names included: a pick of `species`
from `["eye", "snake"]` beside `sub_type = "flame"` fails on the snake, which takes
no sub-types. An entry is any value the field takes, a table or a list among them.
`payload_vars` sets the other fields after the pick, never the picked one.

`origin` names the point of the map the payload's cell counts from, so a layout
follows the map with no arithmetic on `map_width` and `map_height`: a corner
(`top_left`, which a bare cell counts from, `top_right`, `bottom_left`,
`bottom_right`), the middle of an edge (`top`, `bottom`, `left`, `right`) or
`center`, the middle being the map's size halved. It is added to `x` and `y` as
the event is emitted, after `payload_vars`, on the map every instance holds alike
(D-14), before an `EventMapSetup` emitted beside it resizes that map: a cell
counting from the map a setup sizes is emitted a tick on, as the campaign's
`KrakenSetup` leaves for `KrakenOmen`. A payload whose cell has other names takes
`origin = { at = "center", x = "origin_x", y = "origin_y" }`, each a dot path as a
`payload_vars` key is. A payload with no such number fields fails the load.
`EventCursorSpawnRequest` keeps its anchor for the cursor system instead
([Cursor Lifecycle](#cursor-lifecycle)).

### Region Control

```toml
{ action = "SpawnRegion", region = "region_name", initial_state = "StateName" }
{ action = "TerminateRegion", region = "region_name" }
{ action = "PauseRegion", region = "region_name" }
{ action = "ResumeRegion", region = "region_name" }
```

`region` must be declared under `[regions]` and `initial_state` must name a state,
or the load fails. Spawning an active region does nothing. A region an initial
state's entry spawns runs its own entry in the boot settle, before the clock
starts; spawn a gameplay region from the state the first `Tick` enters. Each of the four
reconciles the systems with the regions that now run, so a region's
`enabled_systems`, `disabled_systems` and `only_systems` hold while it runs and
hand back when it pauses or ends ([System Control](#system-control)). A paused
region keeps its state, time and pending delays, runs nothing and drops its events.

### Variables

```toml
{ action = "SetVar", payload = { name = "var_name", value = 0 } }
{ action = "IncrementVar", payload = { name = "var_name", delta = 1 } }
{ action = "DecrementVar", payload = { name = "var_name", delta = 1 } }
```

`IncrementVar`, `DecrementVar`, `MultiplyVar` and `DivideVar` step by 1 when
neither `delta` nor `source_var` is given; a `delta` of 0 is 0.

### Arithmetic Actions

```toml
{ action = "MultiplyVar", payload = { name = "var_name", delta = 2 } }
{ action = "DivideVar", payload = { name = "var_name", delta = 2 } }
{ action = "ModuloVar", payload = { name = "var_name", delta = 10 } }
{ action = "ClampVar", payload = { name = "var_name", min = 0, max = 100 } }
{ action = "CopyVar", payload = { name = "dest_var", source_var = "src_var" } }
```

Division or modulo by zero is a no-op; `ModuloVar` has no default `delta`, so
omitting it is one too.

### Variable-to-Variable Operations

Use `source_var` to reference another variable's value instead of a literal:

```toml
# Add wave_bonus to score
{ action = "IncrementVar", payload = { name = "score", source_var = "wave_bonus" } }

# Set damage to base_damage * multiplier (two steps)
{ action = "CopyVar", payload = { name = "damage", source_var = "base_damage" } }
{ action = "MultiplyVar", payload = { name = "damage", source_var = "multiplier" } }
```

### Clamped Operations

Apply bounds with `min`/`max` (optional, independent):

```toml
{ action = "IncrementVar", payload = { name = "heat", delta = 10, max = 100 } }
{ action = "DecrementVar", payload = { name = "energy", delta = 5, min = 0 } }
{ action = "SetVar", payload = { name = "level", source_var = "raw_level", min = 1, max = 99 } }
```

### Random Draw

```toml
{ action = "RandomVar", payload = { name = "color", min = 1, max = 4, seed_var = "seed", index_var = "step" } }
```

Sets `name` to a value in `[min, max]` that is a pure function of the run's seed,
`seed_var` and `index_var`. The same index gives the same value, so a sequence is
recomputed element by element instead of stored. The run's seed is shared session
identity and moves on every reset, so every instance draws the same values (D-8).
`name` and `index_var` are required; `seed_var` is optional and reseeds a sequence
within a run. A `max` below `min` fails the load.

### Config to Variable

```toml
{ action = "ConfigToVar", payload = { field = "viewport_width", name = "vw" } }
```

Reads a `ConfigResource` field value into an FSM variable at execution time. Enables
dynamic position arithmetic based on runtime dimensions. Under a shared map the
viewport fields read the map bounds, so a map laid out around them is the same on
every participant (D-14).

Available fields (same set as `ConfigIntCompare`):
`map_width`, `map_height`, `viewport_width`, `viewport_height`, `camera_x`, `camera_y`, `color_mode`

A region sizes the map with `EventMapSetup { width, height, clear_entities,
preserve_loot, crop_on_resize }`, often to the viewport a `ConfigToVar` read, never
below the `[map]` floor and alike on every instance (D-14): `clear_entities` removes
what is not protected, `preserve_loot` keeps the drops not yet collected, and
`crop_on_resize` lets a resize crop the map to the terminal in a run played alone
([Gameplay §9](gameplay.md#9-walls-maps-navigation-and-environment)).

### Nested payload_vars (Dot-Path Injection)

`payload_vars` supports dot-separated paths for injecting FSM variables into
nested struct fields and slice elements. Each path segment resolves by `toml`
struct tag first, then Go field name. Numeric segments index into slices.

**Syntax:** Keys containing dots must be quoted in TOML.

```toml
# Inject variable "cx" into Rooms[0].CenterX
{ action = "EmitEvent", event = "EventMazeSpawnRequest",
  payload = { rooms = [{ width = 15, height = 11 }] },
  payload_vars = { "rooms.0.center_x" = "cx", "rooms.0.center_y" = "cy" }
}
```

**Path resolution per segment:**

- Struct field: matches `toml:"tag_name"`, falls back to Go field name
- Slice index: numeric literal (0-based), must be within pre-defined slice bounds
- Pointer: auto-dereferenced

The payload slice must be pre-populated in `payload` with the correct number of
elements. `payload_vars` overwrites individual fields; it does not append
elements. A key without dots names a top-level field.

### System Control

```toml
{ action = "EnableSystem", payload = { system_name = "name" } }
{ action = "DisableSystem", payload = { system_name = "name" } }
```

A disable is dropped while a running system requires it. `ReconcileSystems` sets
the systems to what the running regions want: the union of their `only_systems`
lists, or the `[systems]` baseline when none has one, plus their `enabled_systems`,
less their `disabled_systems`, with every system left running keeping what it
requires on. A system the running regions decide, or whose wanted state changed,
goes to it; any other keeps what `EnableSystem`, `DisableSystem` or `:system` left
it at. The runtime runs it after init, reset, an installed capture and each
`:region` command, and the region actions run it, so a scenario has no need to.

A system the manifest drops leaves every `only_systems` that names it, which
`-check` and `internal/resource`'s systems test refuse as unknown, so its removal
searches `wad/scenario/` for its name (`tutorial` lists its systems one by one). A
list that narrows turns `behavior` off too: a scenario of data species names it.

### Status Registry Actions

```toml
{ action = "StatusToVar", payload = { key = "kills.storm", name = "storm_mark" } }
```

Scripts read the status registry and never write it. `StatusToVar` marks where a
count starts, and `StatusIntCompare` with `since = "storm_mark"` compares the value
minus that mark, so a scenario counts kills since its own escalation while
`kills.*` keeps the game's totals. The mark can be any variable: the solo
`wad/scenario/base/dummy` finds its cursor inside a box by comparing `player.0.x` and
`player.0.y` with the box's edges, variables its layout sets from the map's size
(its `CursorIn` macro).

### Action Modifiers

```toml
{ action = "...", delay_ms = 500 }                    # Delay execution
{ action = "...", guard = "GuardName" }               # Conditional execution
{ action = "...", guard = "GuardName", guard_args = { ... } }
{ action = "EmitEvent", event = "EventDrainPause", reconcile = true } # Persistent local lifecycle only
```

An action guard sees no event payload: a payload guard there fails the load, and
`PayloadExists` reads false.

## Cursor Lifecycle

The world spawns with no cursor. A configuration must spawn one explicitly:

```toml
{ action = "EmitEvent", event = "EventCursorSpawnRequest", origin = "center", payload = { heat = 10, energy = 100 } }
{ action = "EmitEvent", event = "EventCursorSpawnRequest", origin = "bottom", payload = { y = -1, slot = 1, heat = 10, energy = 100 } }
{ action = "EmitEvent", event = "EventCursorDespawnRequest", payload = { all = true } }
```

`x` and `y` count from the request's `origin`, the top left when it names none;
`auto` overrides `slot` with the lowest free index; `heat` and `energy` are the
cursor's starting values, zero when omitted. The first request is the template:
every joining participant's cursor starts with its pair and lands on its cell,
counted from its anchor on the map standing as that cursor arrives. A despawn
names `all`, an `entity` or a `slot`. `EventCursorSpawned` carries `entity`, `slot`,
`x`, `y`; `EventCursorSpawnFailed` signals a full roster, a taken slot or a blocked
map. A cursor-less configuration is legal.

With `[map] cursors = false` a spawn, a joiner's arrival included, rosters its slot
with no cursor on the map: only its slot, owner and control, so nothing draws,
moves, targets or drains it, and `EventCursorSpawned` carries `x = -1`, `y = -1`.
Its player plays through the keys the scenario captures and their buttons, each
press from that slot, and counts in `player.count`. With `cursors = "fixed"` the
spawn equips a whole cursor that stands where it landed: its player's keys, pointer
and touch move it nowhere, and it and its crosshair are not drawn, while its
shield, weapons and loot are a free cursor's. With `step = "5x3"` a cursor walks a
block of that size a press of `h`, `j`, `k`, `l` or an arrow, a cell at a time, and
nothing else places it, so a scenario spawns it in a block's middle; it draws no
crosshair, as it aims at nothing.

Capture the entity to address that cursor in later actions:

```toml
{ trigger = "EventCursorSpawned", target = "Arm", capture_vars = { entity = "player_entity" } }
# In Arm on_enter:
{ action = "EmitEvent", event = "EventHeatSetRequest", payload = { entity = 0, value = 10 }, payload_vars = { entity = "player_entity" } }
```

A player-scoped command names its cursor in `entity`; zero names none. The
owner-authored ones (energy, heat, boost, shield, weapon; D-13) act only on a cursor
this instance owns, the rest (move, typing, gold jump, tower) on any live one.
A captured entity names the first cursor on every instance, so to set each
participant's own heat, energy and ember emit `EventCursorArmRequest { heat, energy,
ember }`, which acts on the cursor this instance drives, as `wad/scenario/base/recall` does.

Heat past the meter fills overheat, and filling that bursts: `EventHeatBurst`, a
`[local]` event, with the ember lit. A scenario that wants no ember puts it out with
`EventHeatEmberRequest { entity, lit = false }`, heat as it stands. A cursor's burst
meter, which heat gained and shield hits fill, is the scenario's to spend: guarded
on `player.<n>.heat.burst`, `EventDeathWaveRequest { entity }` runs a death wave out
from that cursor ([Gameplay §7](gameplay.md#7-weapons-and-attacks)) and
`EventBurstSpendRequest { entity }` empties the meter, as
`wad/scenario/base/magic` wires it. The wave takes three fields more, each optional:
`reach`, how many columns from the cursor it runs out to, the map's far corner at most
and by default, `duration_ms`, the time that takes, 4,000 by default, and `color`, its
band's, by default its cursor's polarity's.

A boost ([Gameplay §5](gameplay.md#boost)) lights with `EventBoostActivate { entity,
kind = "gale" }`, for the kind's own time or a `duration` in nanoseconds; with no
`kind` it is the `surge`. `EventBoostDeactivate { entity, kind }` puts one out,
`EventBoostExtend { entity, kind, duration }` lengthens one that burns, and
`EventBoostReward { entity }` is a surge earned, lit or lengthened.
`EventBoostTuneRequest { kind, duration_ms, scale, attacks }`, a `[local]` event,
sets what a kind's next grants light, until a reset: its time, and for `quad` the
damage `scale`, up to 64, and the attack families it multiplies, by name
(`attacks = ["tracer", "lightning"]`); a field left out keeps what the kind holds.

---

## Player Metrics

Per-cursor state is published under `player.<slot>.<metric>`:

| Key                              | Description                |
|----------------------------------|----------------------------|
| `player.<n>.entity`              | Entity id, 0 when empty    |
| `player.<n>.control`             | 0=this instance drives it (a person or a bot), 2=remote, -1=empty |
| `player.<n>.peer`, `player.<n>.holder` | Owner participant; for a held bot, the participant running it (0 for a person and for a bot's own run) |
| `player.<n>.wraith`              | Owner away, cursor held as a Wraith |
| `player.<n>.x`, `player.<n>.y`   | Position, -1 when empty or off the map |
| `player.<n>.energy.current`      | Energy                     |
| `player.<n>.heat.current`        | Heat                       |
| `player.<n>.heat.overheat`       | Overheat accumulator       |
| `player.<n>.heat.burst`          | Burst meter, full at 100   |
| `player.<n>.heat.at_max`         | Heat at cap                |
| `player.<n>.heat.ember`          | Ember decay active         |
| `player.<n>.shield.active`       | Shield up                  |
| `player.<n>.boost.active`, `player.<n>.boost.remaining` | The surge up, its time left in ns |
| `player.<n>.boost.lit`           | A bit each lit boost: surge 1, guard 2, gale 4, blade 8, quad 16, chain 32, sweep 64 |
| `player.<n>.weapon.<kind>`       | Holds `rod`, `launcher`, `disruptor`, `turret`, `emitter` or `gun` |
| `player.<n>.weapon.orbs`         | Orbs                       |
| `player.<n>.typing.max_streak`   | Longest correct run        |

`player.count` and `player.slot` describe the roster.
`session.any_defeated` becomes true when a cursor whose defeat decides the game
reports zero heat and zero energy, or is crushed; all shipped scenarios use it for
game over. Those cursors are the persons' in play, a Wraith being out of it, or
every bot's in play where no person holds a place: a bot's defeat ends no game
beside a person, in play or away. `session.all_defeated`, every one of them
defeated, serves a scenario that needs unanimous defeat. Both derive from
replicated owner reports and shared cursor state and are safe shared-region
guards. Reports carry their production tick; a reset rejects reports from the
previous attempt. A transition on the defeat's own event runs before the keys
move: guard it with `PayloadCursorDecides`.

The bare keys `energy.current`, `heat.current`, `heat.overheat`, `heat.burst`,
`heat.at_max`, `heat.ember`, `shield.active`, `boost.active`, `boost.remaining`, `boost.lit`,
`weapon.rod`, `weapon.launcher`, `weapon.disruptor`, `weapon.turret`,
`weapon.emitter`, `weapon.gun`, `weapon.orbs`, `typing.max_streak`, `player.x`,
`player.y`, `player.entity`, `player.peer` mirror **the slot this instance
drives**. That is what "the player" means on a status bar or in an operator
command. The mirror follows the roster rather than slot 0 because slot 0 is the
coordinator's cursor, which no guest authors.

They are therefore **instance-local by construction and must not be a guard key
in a shared region** — a shared region has to take the same transition on every
instance (D-20), and a guard that names a cursor names its slot:
`player.0.energy.current`. A participant that drives no cursor — a dedicated
host — mirrors nothing and the bare keys read as reset. A bot graph reads its own
instance, where the bare keys are the bot's slot; see
[Bots](bots.md#writing-a-graph).

Occurrence counters stay roster-wide totals: `typing.correct`, `typing.errors`,
`shield.shield_hit`, `energy.spend_count`, `energy.crossed_zero_count`;
`energy.damage_multiplier` is one value for the session.

---

## Guards

### Factory Guards (parameterized)

| Guard               | Args                   | Description                          |
|---------------------|------------------------|--------------------------------------|
| `StateTimeExceeds`  | `ms` or `ms_var`       | Time in current state ≥ ms; `ms` must be positive. `ms_var` names a variable read as the guard is, so a moment drawn on entry is waited out with one transition; 0 or less passes at once |
| `StatusBoolEquals`  | `key`, `value`         | Status registry bool equals value (default `true`) |
| `StatusIntCompare`  | `key`, `op`, `value`, `since` | Status registry int comparison; `since` subtracts a variable |
| `RegionExists`      | `region`               | Region is spawned, paused or not     |
| `VarEquals`         | `var`, `value`         | FSM variable equals value            |
| `VarCompare`        | `var`, `op`, `value`   | FSM variable comparison              |
| `ConfigIntCompare`  | `field`, `op`, `value` | ConfigResource int field comparison  |
| `ConfigBoolCompare` | `field`, `value`       | ConfigResource bool field equals value (default `true`) |
| `VarCompareVar`     | `var_a`, `op`, `var_b` | Compare two FSM variables            |

**Operators (`op`):** `eq`, `neq`, `gt`, `gte`, `lt`, `lte`. An omitted `op`
compares `eq`; any other value fails the load. A status key the registry does not
hold makes a status guard false.

```toml
{ trigger = "Tick", target = "Victory", guard = "VarCompareVar", guard_args = { var_a = "kills", op = "gte", var_b = "target_kills" } }
```

### Static Guards

| Guard                 | Description         |
|-----------------------|---------------------|
| `AlwaysTrue`          | Always passes       |
| `StateTimeExceeds2s`  | Time in state > 2s  |
| `StateTimeExceeds10s` | Time in state > 10s |

---

## Compound Guards

Combine multiple guards with logical operators.

### And (all must pass)

```toml
{ trigger = "Tick", target = "TargetState", guard = "And", guard_args = { guards = [
    { name = "StatusIntCompare", args = { key = "player.0.heat.current", op = "eq", value = 0 } },
    { name = "StatusIntCompare", args = { key = "player.0.energy.current", op = "eq", value = 0 } }
]}}
```

### Or (at least one must pass)

```toml
{ trigger = "Tick", target = "Critical", guard = "Or", guard_args = { guards = [
    { name = "StatusIntCompare", args = { key = "player.0.energy.current", op = "lte", value = 10 } },
    { name = "VarEquals", args = { var = "shield_broken", value = 1 } }
]}}
```

### Not (negates one guard)

```toml
{ trigger = "Tick", target = "Seek", guard = "Not", guard_args = { guard = {
    name = "StatusBoolEquals", args = { key = "player.0.boost.active", value = true } } } }
```

Compound guards support nesting:

```toml
{ trigger = "Tick", target = "Special", guard = "And", guard_args = { guards = [
    { name = "StateTimeExceeds", args = { ms = 1000 } },
    { name = "Or", args = { guards = [
        { name = "VarEquals", args = { var = "mode", value = 1 } },
        { name = "VarEquals", args = { var = "mode", value = 2 } }
    ]}}
]}}
```

An empty or omitted `guards` array evaluates to `true`, for `Or` as for `And`.

---

## Payload Guards

Inspect event payload fields directly in guards. Fields resolve by `toml`
struct tag first, then Go field name — identical to `capture_vars` and
`payload_vars`.

### PayloadIntCompare

```toml
{ trigger = "EventSpeciesKilled", target = "Shot", guard = "PayloadIntCompare", guard_args = { field = "killer_entity", op = "neq", value = 0 } }
```

### PayloadIntCompareVar

```toml
{ trigger = "EventInputPressed", target = "Hit", guard = "PayloadIntCompareVar", guard_args = { field = "tick", op = "lte", var = "close" } }
```

Compares a payload field with an FSM variable, as a press's `tick`, the
`engine.ticks` it was made at, with a window's marks, so a press counts however late
it arrives. A window takes `engine.ticks` into `open` with `StatusToVar` and sets
`close` to `open` plus its length; a press with `open < tick <= close` hits (two of
these in an `And`). A press made at the close can arrive up to
`engine.input_horizon` ticks later (none solo, 40 in a session), so the miss waits:
take that key into `deadline`, `IncrementVar` it with `source_var = "close"`, and
miss on `StatusIntCompare` of `engine.ticks` with `since = "deadline"`,
`op = "gte"`, `value = 0`.

### PayloadBoolEquals

```toml
{ trigger = "EventCursorDefeatState", target = "Down", guard = "PayloadBoolEquals", guard_args = { field = "defeated", value = true } }
```

`value` defaults to `true`.

A transition on `EventFireSpecialRequest` meaning a press guards
`{ field = "repeat", value = false }`, as `shadows` does: the shipped
`[play] auto_special = true` repeats special fire every cooldown, each repeat marked
`repeat`.

### PayloadCovers

```toml
{ trigger = "EventDeleteRequest", target = "Gone", guard = "PayloadCovers", guard_args = { x = 10, y = 15 } }
```

Passes when the event's range takes the cell, read as the typing system reads a
delete's: a span, line or block, its ends in either order. A trigger whose payload
names no range fails the load.

### PayloadStringEquals

```toml
{ trigger = "EventInputPressed", target = "Pressed", guard = "PayloadStringEquals", guard_args = { field = "key", value = "1" } }
```

A state that turns keys into buttons captures them for its lifetime and reads each
press by its key, typed or clicked on the key's button ([Input and modes](input-and-modes.md) §1):

```toml
[states.Buttons]
on_enter = [
  { action = "EmitEvent", event = "EventKeyCaptureRequest", payload = { keys = "12345" }, reconcile = true },
  { action = "EmitEvent", event = "EventButtonSpawnRequest", payload = { key = "1", color = { r = 0, g = 200, b = 0 }, sound = "tone_a4" } },
]
on_exit = [{ action = "EmitEvent", event = "EventKeyCaptureRequest", reconcile = true }]
transitions = [
  { trigger = "EventInputPressed", internal = true, guard = "PayloadStringEquals",
    guard_args = { field = "key", value = "1" }, actions = [{ action = "IncrementVar", payload = { name = "ones" } }] },
]
```

A press and its release carry `slot`, `key`, `source` and `tick`, a release also
`lost`. Each press is followed by one `EventInputReleased`: the key's own release
where the slot's keyboard reports one, as a bot's does, at once with `lost = true`
where it taps. `releases = true` on the capture asks a console keyboard for
releases too, and `EventInputReport { slot, releases }` says which a slot does
while keys are captured. `modes` names the play modes the capture holds in, every
one when unset, and `idle = true` leaves a key to an operator, prefix or label
already pending, so `fs` and `qs` still take an `s` the scenario captures, and drops
a count before it, so `2s` is `s`; the tutorial's lessons do both, for the `s` and
`S` that skip one and go back.

`EventModeRequest { mode }` asks this instance's router for a play mode, `normal`,
`visual` or `insert`, which it enters as that mode's key would, before its next
intent or on its input tick; an ask made under the command line, an overlay or a
search waits for it to close. The change is journaled under the macro origin, a
move no key made and no action, and a replay takes no ask, playing the change from
its journal. The ask takes no
`reconcile`: a correction would replay it and pull a player out of the mode they
are in. The tutorial's lessons ask for Normal as they stand the cursor, so each
opens there whatever mode the key that ended the last left, and a transition on a
captured key can answer it with a mode the same way.

A button lights and sounds on every press of its key by itself, held lit until the
release, so a machine judges a press and never plays its tone.
`EventButtonLightRequest { button, duration_ms }` lights the button at that place
in the row, counted from 1, with its sound; a spawn on a key that already has a
button is refused. A button shows its key in the splash font once it is about ten
cells square, so a scenario sets a `[map]` floor that leaves room for its row.
`wad/scenario/base/recall` is the worked example.

A magic square takes the presses of the keys a state captures for it: a digit
selects the block it names for the pressing slot, h and l or a and f turn that
block's row a place, and j and k or d and s its column; a press on a block is its
digit's, a drag of it the turn keys', and a press on the burst meter over the
square Enter's, which a scenario captures as `\r` to spend its cursor's burst
meter as it likes. `EventSquareSpawnRequest { x, y, layout,
groups, block_width, block_height, shield_step }` lays it centered on the cell,
`layout` the nine digits row by row and `groups` the digits of each kind in order,
attack, tempest and defense, its blocks `block_height` rows or as many fewer as a small
map needs to hold its cursor's orbs; one square stands at a time, and it fights through the
cursor standing on it, whose shield it sizes to cover it and, with a `shield_step`,
steps by that much energy ([Gameplay: Shield](gameplay.md#shield)).
`EventSquareAligned { kind, line }` says a line, 0 the top row, 1 the bottom, 2 the
left column, 3 the right, 4 the middle row and 5 the middle column, fired its kind
(0 attack, 1 tempest, 2 defense), once a cooldown while it holds, the middle ones no
attack,
`EventSquareSpellCast { kind }` that a kind's blocks filled a lit spell, whose death
wave is on its way,
`EventSquareShieldFell { entity }` that the cursor's shield fell with its energy,
and `EventSquareHit { entity }` that a body struck the blocks with that shield down.

A gateway stands on an anchor, as a pylon's header; `EventPylonSpawnRequest {
inert = true }` stands a pylon no weapon aims at or wears. A second
`EventGatewaySpawnRequest` on an anchor re-arms its gateway with the species and
pace it names, a data species by its program's name, keeping what it had
accumulated. `EventGatewaySendRequest { anchor_entity, species }` has it send one of
a species at once, and `EventGatewayHoldRequest { duration_ms, anchor_entity }`
holds its spawns, every gateway's when it names none. A gateway's swarm or data
species keeps it, which is how a line finds the bodies it faces. A request with
`wave = true` marks the data species the gateway sends from then on, and once a
request without it has re-armed the gateway and the last marked body is dead,
`EventGatewayWaveDefeated { anchor_entity, x, y }` names the gateway's anchor and
cell. `wad/scenario/base/magic` is the worked example.

`EventWindStart { force, direction, duration }` starts the map's wind, at a force of
`WindForceMax` (10,000) at most
([Gameplay §9](gameplay.md#9-walls-maps-navigation-and-environment)); with `radial =
true` it blows about `x`, `y`, straight out at direction 0 and round the cell
clockwise at a quarter turn, beside the map's wind and any radial one turned
another way, and with a `reach` fades to nothing that many columns out.

`EventSightRequest { dark, lit, trail, dim, shrink, focus }` sets how this instance
shows the map, whole each time: `dark` hides every cell the light the cursor it
drives carries does not fall on, a hold a state takes with `reconcile`, `lit` lays
that light over the whole map, and `trail` draws the cells that cursor walked. The
carried light takes three percents, 0 to 100, a variable's by `payload_vars`: `dim`
of its brightness is gone, and at 100 it is out; `shrink` of its reach; and by
`focus` it flows into a wedge ahead of a walking cursor, a quarter turn wide, that
far from round to whole. Walls a light is to show as blocks are filled
(`render_bg`). `EventSightReached { entity, species, x, y }` answers as that light
comes to fall on a data species, `SightCatch` of it, a tenth, as dimmed, on a cell of
its body: once as it does, and again when it has left and come back. It is local,
so a machine it moves seats one player ([Transitions](#transitions)). A maze
request is answered by `EventMazeSpawned { cell_width, cell_height, room_x, room_y,
far_x, far_y }`: its block, and the middle of its first room and of an open block
among the farthest from it by the maze's way, which a state captures to stand a
goal and a cursor apart. `wad/scenario/base/shadows` is the worked example
([Gameplay §9](gameplay.md#9-walls-maps-navigation-and-environment)).

### Visions

```toml
{ action = "EmitEvent", event = "EventVisionRequest", origin = "center", payload = { path = "magic/nova.aimgz", in_ms = 300, hold_ms = 500, out_ms = 400, tint = { r = 227, g = 66, b = 82 } } }
{ action = "EmitEvent", event = "EventDeathWaveRequest", payload = { reach = 40, duration_ms = 300, color = { r = 227, g = 66, b = 82 } }, payload_vars = { entity = "cursor" } }
```

`EventVisionRequest` shows an image in a circle about its cell, over the ground and
under all that stands on it ([Rendering §7](rendering.md#7-layer-inventory)). `path`
names an `.aimg` or `.aimgz` below a root's `image/`, as a wall pattern's does
([Content §8](content-assets-and-tools.md#8-image-and-pattern-pipeline)), and its
shorter side spans the circle. It opens from the middle out over `in_ms`, stands
`hold_ms` and burns away from the middle over `out_ms`, a time left out skipped.
`radius` is the circle's, in columns; left out, it is the largest about the cell that
keeps clear of the view's edge, worked out as it is drawn, so it follows a resize, as
the cell keeps its place by the map's edge or middle.
`tint` is the light of its rim and of both its fronts, the image's own colors when left
out. Four stand at once at most, the oldest giving way. It is player-domain
presentation, as a status message is: it changes no simulation, and an image that
cannot be shown is told once a game on the status line while the scenario plays on.

A wave that kills is the scenario's to send beside it, as above: `reach` the circle's
radius and `duration_ms` the vision's `in_ms` run the two fronts out together.
`wad/scenario/base/magic`'s `[macros.Vision]` is the worked example, a `pick` of ten
images by the heat of the cursor whose spell `EventSquareSpellCast` tells of.

### Splash text and glyph lines

```toml
{ action = "EmitEvent", event = "EventSplashTextRequest", payload = { text = "press a", font = "small", origin_x = 4, origin_y = 2 } }
{ action = "EmitEvent", event = "EventSplashTextRequest", payload = { text = "", origin_x = 4, origin_y = 2 } }
{ action = "EmitEvent", event = "EventGlyphLineRequest", payload = { text = "move with h j k l", x = 4, y = 12, type = "blue", level = "normal" } }
{ action = "EmitEvent", event = "EventSplashTimerRequest", payload = { font = "small", color = { r = 255, g = 255, b = 255 }, duration = 3000000000 }, payload_vars = { origin_x = "x", origin_y = "y" } }
```

`EventSplashTextRequest` writes a line of splash text from a cell, its top left,
in `font` `large` (the default, twelve cells square a glyph) or `small` (six by
six, drawn a cell a pixel on a text console); a text written at a cell replaces
the one standing there, an empty one clears it, and `duration`, in nanoseconds,
ends it on its own. A zero `color` is the splash white, and a text is cropped at
`parameter.SplashMaxLength` glyphs. `font` on `EventSplashTimerRequest` chooses a
countdown's face the same way; a large countdown that finds no clear slot takes
the small face as it spawns, and `effect = "danger"` turns it from yellow to bright
red and back each half second, as an omen's countdown turns. `effect = "pickup"` is
a gold sequence's: its own color until `EventSplashTimerFlash { anchor_entity, done }`
asks, then yellow to a darker yellow and back, 1.2 times a second at `done = 0`
climbing to 7 at 1. One request flashes the countdown of that anchor for one tick, so
it goes on only while it is asked again each tick.
`EventGlyphLineRequest` lays a line of typeable glyphs from a cell, left to right,
as the corpus's lines are laid: cropped at the map's right edge, dropped whole where
it meets a wall, rock or glyph, laid under a cursor or an effect, in `type` and
`level` (dark green when unset; a line laid in type `gold` shows nothing, since a
gold glyph is drawn only as a gold composite's member), and `scenery = true` makes
it part of the map that nothing types or deletes. `accent` names a mark the text
brackets the runes it calls out with, as `"|dw| a word"` with `accent = "|"`: they
are laid bright white and the mark takes no cell. A laid line is text to read, which
the magnifier keeps off where it has room.
`EventGlyphClearRequest { x, y, width, height }` removes the player glyphs in a
rectangle at once and without an effect, every one for an empty rectangle, so a
lesson leaves no dust behind: dust-all turns text into dust that orbits the cursor
and hides what is laid next. The glyph system lays and clears whether or not it is
enabled, so a scenario that wants no corpus text disables the system and lays its
own. All three are player-domain presentation each instance makes for itself, as a
status message is. `wad/scenario/base/tutorial` is the worked example.

A player's edits are requests a state can wait on, each made on the pressing
instance alone: `EventDeleteRequest { range_type, start_x, start_y, end_x, end_y }`,
its start the range's first cell whichever way the motion went and `range_type`
0 a span, 1 whole rows, 2 Visual's block (a line delete carries rows alone,
`start_x` staying 0, so a guard on `dd` compares `range_type` and `start_y`, and
`x` fills every field); `EventGlyphReplaceRequest { x, y, text }` for `r`, `~` and
a retype undone; `EventGlyphPutRequest { cells }` for a put and a delete undone,
each cell an `x`, `y`, `rune`, `type` and `level`;
`EventCharacterTyped { char, x, y }` for a key typed in Insert, a miss included;
and `EventModeChanged { mode }`, 0 Normal, 1 Visual, 2 Insert, 3 Search. A state
that moves on one runs its entry before the system that handles the request, so
what that system then pushes, as typing's step right, lands after the entry's own
events: the tutorial's `Stand` is delayed a tick for it.

### PayloadSpeciesIn

```toml
{ trigger = "EventSpeciesKilled", target = "RaiderDown", guard = "PayloadSpeciesIn", guard_args = { field = "species", names = ["scarab", "crawler"] } }
```

Passes when the payload's species is one of `names`: a code species (`drain`,
`swarm`, `quasar`, `storm`, `pylon`, `snake`, `eye`, `tower`, `kraken`, `devourer`) or one of
the scenario's behavior programs, each resolved at load. A program's number moves
with every name that sorts before it, so a guard names it; a name no species holds
fails the load.

### PayloadCursorDecides

```toml
{ trigger = "EventCursorCrushed", target = "PlayerCrushed", guard = "PayloadCursorDecides", guard_args = { field = "entity" } }
```

Passes when the cursor `field` names is one whose defeat decides the game, as the
`session.*_defeated` keys fold it: a person's in play, or a bot's in play where no
person holds a place. The machine takes an event ahead of the systems, so on a
defeat's own event those keys still read as before it, and this guard reads the
roster instead.

### PayloadExists

```toml
{ trigger = "EventGoldCompleted", target = "HasData", guard = "PayloadExists" }
```

`PayloadIntCompare` reads integer and float fields, truncating a float. A payload
guard's `field` resolves at load against its trigger's payload, so a field the
event lacks or holds of another kind, or any field on `Tick`, fails the load; an
event that arrives with no payload fails the guard.

Combine with compound guards:

```toml
{ trigger = "EventMetaSystemCommandRequest", target = "DrainOn", guard = "And", guard_args = { guards = [
    { name = "PayloadStringEquals", args = { field = "system_name", value = "drain" } },
    { name = "PayloadBoolEquals", args = { field = "enabled", value = true } }
]}}
```

---

## Variables

Variables are **machine-global**: shared across all regions and states.
They persist across transitions and region spawn/terminate; they are cleared on
FSM init/reset and replaced by an installed capture. Regions that respawn must
explicitly re-zero their counters in the setup state.

---

## Timing Caveat

`StateTimeExceeds` reads `TimeInState`, which is **region-scoped** and resets
on every transition in the region. On a transition declared on an ancestor
state, it measures time since the region's last transition — not time within
the ancestor's subtree. Rapid child-state cycling (e.g. spawn-retry loops)
starves ancestor-level timeouts.

---

## Config Fields

Available fields for `ConfigIntCompare`:

| Field             | Description                            |
|-------------------|----------------------------------------|
| `color_mode`      | Render mode (0=256-color, 1=TrueColor) |
| `map_width`       | Simulation bounds width                |
| `map_height`      | Simulation bounds height               |
| `viewport_width`  | Drawable width, map bounds if shared   |
| `viewport_height` | Drawable height, map bounds if shared  |
| `camera_x`        | Camera X offset                        |
| `camera_y`        | Camera Y offset                        |

Available fields for `ConfigBoolCompare`:

| Field            | Description          |
|------------------|----------------------|
| `crop_on_resize` | Resize behavior flag |

`color_mode`, `camera_x` and `camera_y` describe this terminal, so they differ
between instances; the first read of one in a shared session logs a D-14 warning.

---

## Game Time

`time.game_elapsed_ms` available via `StatusIntCompare` (zero again after each reset):

```toml
{ trigger = "Tick", target = "LateGame", guard = "StatusIntCompare", guard_args = { key = "time.game_elapsed_ms", op = "gte", value = 60000 } }
```

---

## Execution Order

1. **FSM Init** — enter each region with an `initial` state (in name order), then
   reconcile the systems with the running regions; a reset first runs every region's
   `on_exit` (leaf → root)
2. **Region Spawn** — enter the region, then reconcile the systems; a pause, resume
   or terminate reconciles too
3. **Tick** — process delayed actions, execute `on_update` (root → leaf), evaluate transitions (leaf → root, first match wins)
4. **Event** — each queued event, including one an action emitted, reaches the FSM
   before any system handler; each unpaused region takes at most one matching
   transition (leaf → root, first match wins)
5. **Transition** — `capture_vars`, `on_exit` (leaf → LCA), transition `actions`, `on_enter` (LCA → leaf)

---

## Notes

- One transition per region per tick or per event; a matching leaf transition
  shadows ancestors
- `Root` lifecycle actions are rejected during loading because `Root` is shared
  by every region; put one-shot setup in a dedicated region's initial state
- Event payloads are shared compiled templates: handlers must treat them as
  immutable; `payload_vars` produces an isolated copy
- A `TerminateRegion` issued while one of the region's own lists runs (an
  `on_enter`, `on_update` or `on_exit`, a transition's `actions`, or the delayed
  actions due at one update) takes effect once that list ends: the rest of the list
  runs, then the phase stops, each state the region entered runs its `on_exit` once,
  leaf to root, and none enters, updates or transitions after
- A state whose parent chain never reaches `Root` is refused at load, as is a
  region whose initial state the document does not define
- A key the loader does not read fails the load, its fault naming the file and the
  key path where it sits: at the top level of the entry, a region file or a macro
  file, in `[systems]`, `[map]`, a region, a state, a transition, an action
  (`action 'TerminateRegion' takes no payload`), a payload or `guard_args`, and in
  macro definitions and invocations; so does a value of the wrong type, and a
  payload field a payload guard, `capture_vars` or `payload_vars` names that the
  event lacks. `-check` catches unknown event, action, guard, state and config
  field names, undeclared regions in region actions, and unknown systems in
  `[systems]` and region lists

---

## Behavior Programs

A behavior program defines a species the scenario brings: its body in
`[prototype]` and its conduct as a state machine over the game's verbs. The entry's
`[behaviors]` table lists at most 32, each in its own file, which is read,
expanded against the entry's macros and carried, digested and sent to a joiner as
the entry's other files are, or inline as the table itself. Programs take species
IDs 11 to 42 in sorted-name order, so a guard on `EventSpeciesCreated` or
`EventSpeciesKilled` names its program (`PayloadSpeciesIn`). A name is
`[a-z][a-z0-9_]*` of at most 24 bytes, neither a code species' nor a materialize
style's name nor `total` or `uncredited`, because it keys `kills.<name>` and
`behavior.<name>.*` and names its style ([Telemetry](telemetry-reference.md)).

A scenario raises an instance with `EventBehaviorSpawnRequest { program, x, y }`,
its header at that cell or the nearest place its footprint fits, clear of walls and
of a Kraken's or a Devourer's body, searched over the whole map. A cell on an edge or
past it searches from the footprint flush against that edge, on the row or column it
names, so a request names an edge blind to the body's size and header offset. With `edge` (`left`, `right`, `top`, `bottom`) the
request names the map's edge instead of a cell on it: the other coordinate counts
from `inset` and wraps over the cells the insets at both ends leave, so a
`RandomVar` draw over any range lands on one, with no arithmetic on `map_width`
or `map_height`. The instance stands at once, or, its prototype
naming `entrance = "materialize"`, a materialize in its own style plays over that
footprint for the prototype's `entrance_ms`, the style's whole when that is 0 or
absent, and the instance
lands as it ends, beside any rock that came over the footprint meanwhile; `behavior.count` counts it from the request. A request naming
no program of the scenario fails the load where it is authored, and one arriving
otherwise raises nothing (`behavior.unknown_program_rejects`), nor one finding no
room (`behavior.<name>.spawn_failures`). `EventBehaviorCancelRequest { program }`
removes instances and the materializes still bringing them, every program's when
it names none. `EventBehaviorSignalRequest { program, signal, count }` raises one
of the program's `signals` on `count` of its instances, or with no count on all:
those whose state has an edge guarded by `Signaled` on it and that do not hold it
yet, drawn alike on every instance, so a region sends a salvo of the size it
chose where each instance would roll for itself; a request naming no program, or
a signal that program does not declare, fails the load. `wad/scenario/base/cave` is the worked example: its raider types,
materializing in, fly one attack cycle, a chase, a lock, then a charge or a
teleport, as thirty-two programs over one macro (`RaiderStates` in its
`macros.toml`). Each program file is one invocation of its rank's macro
(`RaiderRank1`..`RaiderRank4`) naming its cave and its look, and the rank's
expansion is the whole program: the look, the rank's stats and physics, the cave's
palette, and `[states]` invoking `RaiderStates` with the rank's timings. `-check` compiles every program and prints `behaviors ok: <n> (<names>)`;
each fault names the program's file and its place there (`behavior/scarab.toml:
states.Lock.on_update[0]: unknown sustained action 'Freez'`).

```toml
initial = "Roam"                    # State a spawn starts in
signals = ["dive"]                  # What EventBehaviorSignalRequest may raise on an instance, at most 8 (optional)
suspend = { guard = "Stunned" }     # While it holds: no clock, tick, move or strike (optional)

[prototype]
width = 4                           # Footprint, 1..8 cells each way
height = 2
header = { x = 1, y = 0 }           # Header cell inside the footprint
hp = 40
combat = "swarm"                    # Attack-matrix row its own starts from: swarm or quasar
mass = 2.0                          # Soft collision, flocking, knockback, wind; 0: the row's knockback only (optional)
drops = "raider"                    # Drop table its kills roll, the scenario's or a code species' (optional)
contact = { energy = 1000, heat = 10 }  # A touched shield's energy, a bare cursor's heat
lifetime_ms = 35000                 # 0 lives until killed or canceled (optional)
entrance = "materialize"            # Lands as a materialize over its footprint ends; none stands at once (optional)
entrance_ms = 250                   # How long that materialize plays; 0 plays its style's whole (optional)
death = "scatter"                   # What a kill leaves of its body: none, flash, fadeout or scatter, the default (optional)
frames = [                          # Each frame a string per row, height rows of width cells
    { glyphs = ["╔oo╗", "╚══╝"], glyphs256 = ["+oo+", "+--+"], fg = ["0110", "1001"], attr = [" BB ", "    "] },
    { glyphs = ["┌--┐", "└──┘"] },  # glyphs256, fg, bg and attr are each optional
]
pattern_ms = 500                    # Frame period; required with two frames or more
color = { r = 200, g = 120, b = 40 }  # A glyph's without an fg entry
fg = [{ r = 240, g = 160, b = 60 }, { r = 160, g = 80, b = 20 }]  # Palettes, at most 16 each (optional)
bg = []
fg256 = 214                         # The console pair, together or not at all (optional)
bg256 = 52
body = "craft"                      # What truecolor renders in place of the frames (optional)
glow = true                         # Its frames are light of their own: they show in a dark sight (optional)
bar = false                         # No health bar stands by it (optional)

[prototype.physics]                 # How it flies; each key replaces its default (optional)
speed = 12.0                        # Cruise, cells/s: Home brakes above it
accel = 42.0                        # Toward the target, cells/s²
drag = 0.94                         # Braking above the cruise, per second
arrival_radius = 2.0                # Cells from the target where arrival steering starts
arrival_drag = 2.0                  # Drag's added multiple at the target; needs arrival_radius
dead_zone = 0.5                     # Snap radius at the target once slow
restitution = 0.5                   # Speed kept off a wall or the map's edge, 0 to 1

[prototype.attacks]                 # Its own attack row: each family named replaces its combat row's keys (optional)
pulse = { damage = 0, status = false }  # damage, status (where the family leaves one) and knockback (where the row takes it)
missile = { damage = 9, death = "flash" }  # death: what a kill by the family leaves, in place of the prototype's own
                                    # Families: tracer, shield, lightning, explosion, missile, pulse, self_destruct, bullet, ray, burn, strike, death_wave, confuse,
                                    # and a boost's gale, blade, sweep and chain

[prototype.materialize]             # Its own style, named by the program: the swarm's, each key replacing one (optional)
color = { r = 255, g = 120, b = 0 }  # The beams' color
fill_ms = 300                       # Each beam's head running in; hold_ms and recede_ms likewise

[prototype.mount]                   # A weapon each instance carries: EventMountRequest's keys but host (optional)
weapon = "turret"                   # Required: rod, launcher, disruptor, turret, emitter or gun
interval_ms = 3000                  # Between discharges; its weapon's cooldown when left out
spread_ms = 600                     # Each instance's own interval is drawn this far either side
energy = 300                        # What a hit costs a shield, heat a bare cursor

[states.Strike]
duration_ms = 800                   # Timed: its Timeout fires when the entry has run this
flags = ["Enraged"]                 # Held while the state runs
probe = "ResolveTarget"             # Must pass for an entry to commit; probe_args its args
on_enter = [{ action = "StoreTarget" }]      # Effects
on_update = [{ action = "ChargeToStored" }]  # Sustained verbs, every tick the state holds
on_exit = [...]                     # Effects, also when the instance dies or is canceled
cues = [{ at = 400, action = "...", payload = { ... } }]  # An effect at 400‰ of the entry
transitions = [
    { trigger = "Timeout", target = "Roam" },
    { trigger = "AfterTick", guard = "HitWall", target = "Roam" },
]

[[global]]                          # Tried first in every step of the states from names
from = ["Wind", "Strike"]
guard = "Stunned"
target = "Roam"
```

- The look ([Behavior machines §6.5](machine-design.md#65-a-programs-look)): a
  frame's `glyphs` row draws a cell's glyph, a space drawing none, each glyph ASCII
  or one every text console font carries (box drawing, `░▒█`, arrows and a few
  symbols; not half blocks such as `▀▄`), which the console font test checks in
  every shipped scenario; a `glyphs256` row is what a 256-color host draws in its
  place, ASCII for a console with no UTF-8; `fg` and `bg` rows give each cell an
  entry of the prototype's palette as a hex digit (`0`-`f`), a space for the
  prototype's `color` and for no background; an `attr` row gives `B` (bold), `D`
  (dim) or a space. A 256-color host draws a look with `fg256` and `bg256` in that
  pair alone, every glyph in the one and every background in the other, which reads
  on every console palette, and shows a hit by reversing the glyph; without the pair
  it draws the palettes' nearest colors. The hit flash, then `Enraged`, tints every
  glyph. The eye's types are drawn from the same look. With `body` truecolor renders a
  body in place of the frames, which a console still draws and a kill still scatters:
  `craft`, the campaign's runners', a hull flying nose first round the glyph at the
  frame's middle, with a wake behind it, its light, that glyph, its core and the light
  it sheds in the first four colors of `fg` and its shade in the first of `bg`.
  `-schema` lists the bodies (`vocabularies.behavior`, kind `body`).
- The death: a kill leaves `death` of the body where it stood, a scatter of its
  glyphs unless the prototype names `none`, `flash` or `fadeout`; a lifetime's end
  fades the body out and a cancel leaves nothing
  ([ECS §7](ecs-and-events.md#death-effects)).
- The mount: each spawn asks the mount system for it on its own header
  ([Combat §3](combat.md#3-drivers)), so a program copied into another scenario
  comes armed, and with `spread_ms` no two instances fire in step. An empty table
  mounts nothing, which is how a macro's default leaves a body unarmed. A program
  that flags a state `Armed` fires it only while such a state runs, unsuspended.
- The physics: a key `[prototype.physics]` leaves out keeps its default, the
  `Behavior*` values in `internal/parameter`: speed 8, accel 6, drag 2, no arrival
  steering, the homing's half-cell snap and restitution 0.5.
  `Home` steers by all but the restitution, which every move bounces by. Each value is
  finite and 0 to 100,000 (`component.SpeedMax`), accel above 0, and restitution at
  most 1; a body moves at half that at most, whatever its verbs or its pushes ask. `cave`'s
  first raider rank gives the snake's values and each later rank its own, slower.
- `trigger`: `Timeout` (a timed entry ran out; it takes no guard, so guard its
  candidates), `Tick` (before the state's tick) or `AfterTick` (after it, so
  `HitWall` reads this step's move). A global edge has none. Instances spawned on
  one tick time out together: a roll on a `Timeout` sends a salvo, a `Chance` on a
  `Tick` edge one at a time.
- `target`: a state, or candidates tried in order, each a name or
  `{ state, guard, guard_args, duration_ms }`, the duration overriding the state's.
- `actions`: effects run between the exit and the entry.
- `fallback`, required when every candidate can fail: `"hold"` keeps the state,
  and `{ retry_ms = n }` restarts its entry for n ms without exit or entry;
  `behavior.<name>.transition_stalls` counts each retry and each step held.
- An action table holds `action` and `payload` (`EmitEvent` adds `event` and
  `origin`). An effect runs on entry, exit, a cue or an edge; a sustained verb only
  in `on_update`.

A step runs the global edges, the suspend check, the clock and its cues, the
timeout, the `Tick` edges, the state's `on_update` and its move, then the
`AfterTick` edges, each phase taking at most one transition
([Behavior machines §2.3](machine-design.md#23-step)). The vocabulary, which
`-schema` lists as `vocabularies.behavior`:

- A verb's `to` names the cell it reads: the target when left out, `stored` the
  cell `StoreTarget` kept, or `post` the cell the header spawned on.
- Guards: `TargetDistance { to, op, cells }` (header to that cell, rows scaled by
  the cell aspect, so `to = "post"` tells a body it is off its post),
  `LineOfSight { to }` (the body clears the way from where it stands),
  `HasTarget`, `Stunned`, `HPFraction { op, value }`, `HitWall` (this step's move
  met a wall or the map edge), `AtEdge { edge }` (the body touches the map's
  `left`, `right`, `top` or `bottom` edge), `Chance` (mixed from tick, entity and
  site, so no random stream moves: `{ percent }` is one roll, for a `Timeout`'s
  candidate, and `{ mean_ms }` a rate, each step rolling its share of that mean
  wait, so a `Tick` edge fires as often at any tick and finer than a percent),
  `Param { index, op, value }` (the species' genes), and `And`, `Or` and `Not`.
- Guards on what the scenario decides: `Status { key, op, value }` (a status row,
  as a region's `StatusIntCompare` reads one, a bool row as 1 or 0: on
  `behavior.count` the last ships dive hardest; every instance steps a program for
  itself, so a row one instance alone holds, a `player.` or `kills.` one, fails
  the load), `Var { name, op, value }` (a variable of the scenario's machine, so a
  candidate guarded on `wave` picks a faster dive) and `Signaled { name }` (one
  of the program's `signals` is raised on the instance; the edge that commits on
  it lowers it, and until one does it stays raised).
- Probes: `ResolveTarget` (a target exists; its cell serves the entry) and
  `FindLanding { to }` (the nearest place the footprint fits around that cell;
  probed at its post ahead of `StoreTarget`, it sends a charge or a teleport back
  to the spawn cell, as armada's ships fly back).
- Effects: `StoreTarget` (the probe's cell, else the target's), `Waypoint { x, y,
  mirror }` (stores the cell at fractions `x`, `y` of the places the footprint can
  stand, 0 flush against the left or top edge and 1 the right or bottom; with
  `mirror` a body posted left of the middle reflects `x`, so a route written for an
  entry on the right flies mirrored from the left), `ZeroVelocity`,
  `Teleport` (to the stored cell, clearing the landing with a flash),
  `Telegraph { color }` (a `cyan` or `white` countdown over the rest of the entry)
  and `CancelTelegraph`, `Lightning { color }` (a `cyan`, `red`, `gold`, `green` or
  `purple` bolt to the nearest cursor, which takes the contact damage),
  `Materialize { spawn, duration_ms }` (a `swarm`, `nugget`, `omen` or program's style
  over the footprint at the target for `duration_ms`, its style's own when that is 0
  or absent, which marks and spawns nothing), `SpawnSpecies { species, x, y }` (any
  Shared species, a program's among them, landing at the header plus x, y),
  `Leave { effect }` (ends its own instance as the step returns, through its
  state's exit, leaving `none`, the default, `flash`, `fadeout` or `scatter` of
  the body: no kill, so nothing drops, and `behavior.<name>.left` counts it) and
  `EmitEvent` (shared and local events; its `origin` is a region's
  ([Event Emission](#event-emission)), a point of the map, or a cell of the body's
  own, `self` where its header stands, `stored` or `post`, added to the payload's
  `x` and `y` or the fields `{ at, x, y }` names, so
  `{ action = "EmitEvent", event = "EventLootSpawnRequest", origin = "self", payload = { type = "energy" } }`
  drops loot where the body is).
- Sustained: `Home { to }` (steer by the prototype's physics, to the target along
  its route, or straight at the stored cell or its post, so a body a wall pushed
  off its post flies back where `Freeze` would leave it), `ChargeToStored`
  (the velocity that reaches the stored cell as the timed entry ends),
  `Orbit { to, radius, lap_ms, clockwise, mirror }` (circles the cell `to` reads,
  `radius` cells out, 2,000 at most, with rows scaled by the cell aspect, a lap each
  `lap_ms`, clockwise on screen when set, closing on the circle from off it; `mirror`
  turns it the other way for a body posted left of the middle), `Flee { pace }` (runs
  from the cursors along the way navigation reads it,
  [Navigation §12](navigation-design.md#12-the-flee): a search out from the body
  scores each cell it reaches by the cursors' way to it, and the body heads for a
  cell drawn among the best, drawing again on arrival, when the cursors close on
  it or after a second or two; `pace`, 1 when left out and 100,000 at most,
  multiplies the prototype's speed and acceleration; until navigation has read it a way, it runs
  straight from the nearest cursor), `Roam { pace, keep }` (walks the map for no cursor: the
  same search scores each cell by its way alone, and the body heads for a cell drawn
  among the far half of what it reaches, keeping it until it is there; `pace` as
  `Flee`'s; with `keep` the state only keeps the roam, asking while its other verbs
  steer, so the `Roam` that takes over again walks on to the same goal),
  `Drone { sound, slot, level, pitch }` (holds a looped sound in one of a scenario's
  drone slots, 2 to 7, at `level` up to 1, every tick the state holds: heard from
  where the body stands as a placed sound is, louder the nearer, and of the bodies
  holding one slot the one heard loudest sounds, [Audio §1](audio.md#1-layered-design)),
  `Drag { rate }` (linear drag per second) and
  `Freeze` (no move this tick).
- Flags: `Enraged` (combat's enrage: no knockback, the enraged color),
  `Shielded` (no damage, no stun), `ChargeLine` (the charge line: two pulses from
  the body's center to the center of the footprint on the stored cell, the landing
  marker's cell, over the end of the entry, each two fifths of it
  (`BehaviorChargeLinePulseShare`), so a lock flagged with it shows where a charge
  goes), `TeleportLine` (the teleport line from the body where it stands to the
  same center, over the entry, for a state that ends in `Teleport` on its
  timeout's `actions`),
  `Landing` (the landing marker: the center of the footprint the body takes on the
  stored cell blinks white, red and pink, so flagging the lock, the charge and the
  teleport marks where an attack lands until it does) and `Armed` (the body's mount
  fires: a program that flags any state so fires it in those alone).

The target is the cursor nearest the header, read from the Shared positions with
the lower roster slot taking a tie, so every instance of a session aims alike. Hit
points, lifetime, contact strikes, gold breaking and the composite's integrity
work as for every composite species; a program does not script them. An instance
ends by a kill, its `lifetime_ms`, a cancel or its own `Leave`. A region reads how
many stand in each state from `behavior.<name>.state.<State>`, as it reads
`behavior.<name>.count`, and `:machine` labels each instance on the map with the
state it is in.

## Loot

A confirmed kill rolls its species' drop table for each cursor the instance
simulates ([Gameplay: Species loot](gameplay.md#species-loot)). The code's kinds
(`rod`, `launcher`, `disruptor`, `heat`, `energy`, `turret`, `emitter`, `gun` and
the boosts' `gale`, `blade`, `quad`, `chain`, `sweep`) and a table for each code
species, in `internal/profile/loot.go`, are the fallback. The entry's `[loot]`
declares at most 32 kinds of its own, taking the loot types past the code's in
sorted-name order, so a payload names one as it names a code kind
(`EventLootSpawnRequest { type = "upgrade", x, y }`), and its `[drops]` declares
tables: one named for a code species replaces that species' table, `tiers = []`
leaving it dropping nothing, and any other is a table a program's `drops` names
([Behavior Programs](#behavior-programs)). The entry's `withheld_loot` lists code
kinds the code species' own tables leave out, with any tier that leaves empty, so
only the scenario's tables and its event drops give them. A program naming none
drops nothing, and one naming a table without tiers fails. A name is
`[a-z][a-z0-9_]*` of at most 24 bytes, a kind's not a code kind's and a table's not
a program's. A drop draws its kind's look and, collected, grants its kind's reward;
a still one whose reward is a boost blows up after 10 s uncollected, unless
`return_ms` brings it back to its cell. `-check` prints `loot ok: <n> (<names>)` and
`drops ok: <n> (<names>)`; each fault names its file and place (`scenario.toml:
drops.raider.tiers[1].entries[0]: loot "upgrde" names no kind`).

A drop belongs to a cursor ([Gameplay: Species loot](gameplay.md#species-loot)), so
one a scenario lays before `EventCursorSpawned` goes to nobody: lay it on that event.

```toml
[loot.beacon]
rune = "*"                          # The glyph it draws: one rune, not a space
color = { r = 255, g = 255, b = 255 }  # The rune's
glow = { r = 60, g = 60, b = 200 }  # Its shield's
reward = "energy"                   # weapon, heat, energy or boost; left out, collecting grants nothing
delta = 500                         # Heat or energy it adds, above 0; a weapon reward
                                    # names its weapon instead (weapon = "gun"), one charge,
                                    # and a boost reward its kind (boost = "gale")
sound = "tone_a4"                   # Sounded from the way to where a drop set out, a period apart (optional)
hidden = true                       # Wears no shield, seen only in its flashes (optional)
twinkle = true                      # Flashes along its flight and where it turns (optional)
speed = 3.0                         # Times as fast as the usual its drops fly, at most 4 (optional)

[drops.raider]
killer = "player"                   # Rolls only for a kill a cursor dealt; "any", the default, for every kill
still = true                        # Its drops stay where they fall, neither bursting nor homing (optional)
tiers = [                           # Rolled in order, at most 8, each dropping at most one entry
    { unique = true, entries = [    # Passes over loot its cursor has on the map or, a weapon, holds full
        { loot = "rod", rate = 0.5, fallback = 1 },
        { loot = "beacon", rate = 0.25 },
    ] },
    { entries = [{ loot = "gun", rate = 1.0, count = 2 }] },
]
```

- `sound`: sounded every `parameter.LootSoundPeriod` of a drop's flight, the first
  as it sets out, from the way to where the drop set out (`EventSoundRequest`'s
  `bearing`), so it tells where the drop came from wherever it has got to, pitched
  up by the share of its owner's route it has covered, up to `LootSoundRise`
  semitones, the top of which it sounds as it is collected; a mistyped name is
  silent, as a button's is.
- `twinkle`: a spark (`parameter.LootTwinkleRune`) flashes at the cell each tick of
  a drop's flight brings it to, the kind's rune where its way turned, and its last
  flash, as it is collected, stands beside its cursor on the cursor's row or
  column. A flash shows in the dark
  ([Rendering §5](rendering.md#5-semantic-masks-and-post-processing)).
- `speed`: a drop cruises that many times as fast and accelerates by its square,
  since the acceleration its turns take paces a route of them: at 3 a drop flew
  three mazes' routes of 200 to 240 cells in 4.1 to 5.0 s for the usual's 11.8 to
  15.6.
- `rate`: an entry's chance, above 0 and at most 1, which grows by as much again
  for each roll in a row it misses, on streaks the table keeps for each cursor
  until the game starts over, every species naming it sharing them; a tier's
  chances summing past 1 are scaled to share one.
- `count`: how many the entry drops, 1 to 8, one when left out.
- `fallback`: in a unique tier, how many the entry adds, 0 to 8, to the drop of each
  later tier that is not unique when this tier skips all its loot; a roll that
  misses adds none.

## Maps

A map is a layout drawn in characters that the scenario lays by name. The entry's
`[maps]` table lists at most 32, each inline or in a file of its own, which is
read, expanded, carried, digested and sent to a joiner as a program's is. A name
is `[a-z][a-z0-9_]*` of at most 24 bytes.

```toml
[maps.wave]
legend = { W = { program = "warden" }, d = { program = "dart" } }
rows = [
    "  W     W  ",                  # One width, a character a cell; a space is open map
    "d  d   d  d",
]
```

- `legend`: what each character lays. `{ program = "dart" }` is an instance of that
  behavior program with its header on the cell, at most 256 a map; a character no
  entry names, or an entry naming no program of the scenario, fails the load.
- `EventMapLayRequest { map, x, y }` lays it with its top left at the cell, which
  an `origin` counts from an edge or the center: each instance stands as its own
  `EventBehaviorSpawnRequest` would stand it, at once or through its entrance, in
  row order. A request naming no map of the scenario fails the load where it is
  written.

`-check` prints `maps ok: <n> (<names>)`, each fault naming its file and place
(`scenario.toml: maps.wave.rows[1]: 10 cells wide, and the first 11`). A legend lays programs
alone for now: wall tiles, loot and named cells are
[to come](todo.md#lay-a-painted-map-a-scenario-carries).
