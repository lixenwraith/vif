# ECS and Event Model

This document describes the data model used by the live game. It is the
medium-level companion to [Architecture overview](architecture.md) and
[Runtime model](runtime.md). The important design constraint is that component
storage, resources, systems, and event handlers all share one serialized world
mutation boundary.

## 1. World ownership

`internal/engine.World` owns the mutable simulation but the scenario HFSM, which
`Scheduler` owns and advances under the world's update mutex:

```mermaid
flowchart TD
    World["World"] --> Resources["singleton resources"]
    World --> Stores["generated component stores"]
    World --> Positions["position store and spatial grid"]
    World --> Systems["sealed priority-ordered systems"]
    World --> Identity["entity IDs and component masks"]
```

An entity is `[domain:8][id:56]`: a replication domain tag over a domain-local
identifier. The world keeps one counter per domain, both starting at `1`, so
`0` is the conventional no-entity value in either. `CreateEntity` names its
domain at every call site, `Clear` resets both sequences and their session
counters, and created and destroyed counts are tracked per domain. Component
masks let generated destruction code remove only the stores present on an
entity. Which domain an entity, event or RNG stream belongs to is the subject
of [the domain model](domain-design.md).

All component stores, positions, resources that participate in a tick, entity
IDs, and system execution are protected by the world's update mutex. The game
tick, event consumer, input router, and renderer acquire that same mutex. They
therefore observe whole state transitions rather than partially applied ones.
Atomic counters and explicitly self-synchronized resources are the exceptions
and are safe for post-tick telemetry. The WASM build is single-threaded, and its
mutex is a no-op.

Systems may be added only during construction. `Scheduler.Prepare`, run by
`Start`, `RunTicks` or a harness, seals the world; registering another system
after that point panics. Systems run sequentially in ascending priority (the
`parameter.Priority*` constants), with registration order breaking equal
priorities. `engine.SystemOf` finds one by its type, or by an interface it answers,
without the copy `World.Systems` makes of the list: the session layer's four looks a
tick made four, 4.1 of the 5.6 kB and four of the nine allocations a headless
`fighter` tick took (`BenchmarkHeadlessTicks`).

`internal/manifest/definition.go` declares what priority does not express.
`SystemDef.Domain` classifies a system shared, player or dual and is checked
against its code by `internal/system/domain_test.go`; see [the domain
model](domain-design.md). `SystemDef.Requires` and `Optional` name the systems
it needs, graded required or optional; the grades gate disabling a system
([FSM and configuration](fsm-and-configuration.md#10-region-lifecycle-and-system-policy)).
`SystemDef.Snapshot` declares the D-19 obligation to save private
future-affecting state. The system type carries none of these: `World.AddSystem`
takes the domain and dependencies from `manifest.ProfileFor`, also for
`MetaSystem` and `BehaviorSystem`, which `manifest.ContextSystems` declares and
the app adds beside them. A constructor binds telemetry and allocates; it does
not initialize. Once the set is complete the app runs `World.InitSystems`, which
orders the graph (`core.TopoSort`), so an unknown name or a cycle fails startup,
and calls each system's `Init` with a required system before those naming it; a
game reset runs the same pass in place of each system answering
`EventGameResetRequest`. A test constructing a system standalone calls `Init`
itself. The tick order comes from `Priority()`.

## 2. Entities and typed stores

Most components use `engine.Store[T]`, a sparse-set-style typed store:

| Structure | Purpose |
|---|---|
| entity-to-slot index | Finds a component's dense slot by the entity's ID, two array reads. |
| dense entity slice | Enumerates entities that have the component. |
| dense component slice | Stores values without interface conversion. |
| swap removal | Removes a component in expected constant time by moving the final slot. |

Operational rules:

- `GetComponent` returns a value copy; update it with `SetComponent`.
- `GetPtr` exposes an in-store pointer for a hot path, but any append or removal
  from that store can invalidate it. A per-tick loop reads a large component
  (`SnakeHead` 2,104 bytes, `Combat` 336) through it; one of 120 bytes or under
  is as well copied.
- Entity slices returned for live iteration must not be used while structurally
  changing the same store. Collect work first or use a snapshot/copy helper.
- Entity destruction is generated from the component manifest and removes all
  bits/stores represented by the entity's mask.
- An entity's mask is a row of a sparse set of the world's own (`maskTable`), found
  by the entity's ID as a store finds a slot, so a component's first write hashes
  nothing. `engine.Mask` is 256 bits, four words: a bit a component and the position
  store's, so the manifest holds 255 components and one more stops the generator.
  A store's `Bit` constant is its bit's index (`ComponentBit`). A world of 16,384
  entities in three stores on one core of a shared cloud machine, an entity, the
  medians of seven alternating rounds in ns (`go test -bench`), the masks 64 bits
  in a Go map before:

  ```
                         before   after
  made, three stores        130      75
  destroyed alone           109      75
  destroyed in a batch       89      59
  asked of the world         11       6
  ```

  td's maze laid and taken down on its 500×254 map read 30 ms before and 20 after
  (`BenchmarkMazeSpawn`), a td world's copy out 4.7 ms and 3.2, and an entity holds
  16 bytes more. Two words in the Go map read a quarter slower than one, and the
  set alike at one, two and four words.
- Store access assumes the caller already owns the world lock; stores do not add
  nested locks.
- A store counts what a reader would otherwise scan it for, as entities enter and
  leave: `SharedCount`, its Shared entities, and `Removals`, each removal and a
  clear or an install as one. While `Removals` stands, every entity a shared row
  named as held there still is. An install counts whatever it wrote, since a
  capture's rows may name an entity its writer's store lost and this one dropped
  passes ago or never held: a reader that skips on the count would keep the name.
  `Version` counts every write the store sees, an entity added, overwritten or
  removed, a clear and an order installed; a write through `GetPtr`'s pointer goes
  uncounted, so a wall's box character, which the wall renderer keys on, is
  written through `SetComponent`.

The index is a page table per domain indexed by the entity's ID. IDs are
per-domain counters, so a page of `1<<parameter.StoreIndexPageBits` slots covers
a burst of entities, and a page is freed when its last entity leaves: the index
follows the live IDs, not the highest one issued (0.6 MB on td, where a map per
store held 2.7 MB, and td's tick is 23 % shorter). A capture installs entities under
IDs a peer chose, so table and pages stay within `StoreIndexFloorBytes` plus
`StoreIndexEntityBytes` per entity; an entity the bound refuses a page is kept in
a map, at about a map's memory, which no simulated run reaches.

Position is the deliberate exception. `engine.Position` mirrors the typed-store
operations while also maintaining the spatial index, so movement cannot update
one without updating the other.

## 3. Position and spatial queries

`pkg/position` is the spatial index and the geometry over a map, free of the game
([Position](position-package.md)); `engine.Position` binds it to the world.
`position.Grid` maps every map coordinate to a cell of up to `CellCapacity` (31)
entity IDs, which spares the collision, typing and targeting hot paths a per-query
allocation. Shared occupants precede private ones,
`PrivateBudget` (12) caps the private half, and a query takes a `position.Scope`
(`ScopeShared`, `ScopePrivate`, `ScopeAll`); an entity's class is its domain
(`engine.EntityClass`, [the domain
model](domain-design.md#3-spatial-and-entity-classification)).

The grid is dense, so a map costs cells: a cell is 16 bytes, its occupant inline
while it holds one, and a cell of two or more keeps them in a 256-byte crowd from
a slab; the grid is sized to its map with grow-only backing, so a shrink never
reallocates. It
is a volume of layers, one on today's maps: a `Point3`'s Z is its layer, and
each query takes either point, a `Point` naming its cell on the first layer
([Position §3](position-package.md#3-the-volume)).
Beside the cells it keeps a bit a cell for each class that holds something
(`Grid.Present`), so a probe of an empty cell costs a word in cache rather than a
cell out of it, and a scan passes empty cells a word at a time.
`position.Clamp` is the single gate in front of that allocation, bounding a map by
`MaxWidth`, `MaxHeight` and `MaxCells` (2 MB of cells per world at the ceiling),
which `parameter` names as the game reads them. It clamps rather than rejects
because an `EventMapSetup` payload is replicated: every participant applies the same
one, so a clamp reaches the same bounds everywhere where a payload dropped on one
instance and applied on another is a divergence. `World.SetupMap` and the resize
and reset paths write the map size through `ConfigResource.FloorMapSize`, which
raises it to the scenario's `[map]` floor and then clamps, and `Grid.Resize`
clamps again before it allocates. Config and the grid therefore describe one map,
and a width and height whose product overflows `int` never reaches the allocator.

```mermaid
flowchart LR
    Move["SetPosition"] --> Store["position rows"]
    Move --> Old["remove from old cell"]
    Move --> New["add to new cell"]
    Query["point or area query"] --> New
```

`engine.Position` keeps the rows, an entity's cell, with the sparse index `Store`
shares, and embeds the `position.Index` that keeps the cells: a write moves both,
and a reader asks the index by the package's names (`Blocks`, `BlocksArea`,
`EntitiesAt`, the searches), the binding keeping what the rows, the components or
the rock need. The index answers point and area queries, out-of-bounds checks, line-of-sight traversal and
free-space searches by pattern or spiral, which a negative radius sends over the
whole map, within its grid's bounds and at the cell aspect it reads live from the
config (`position.Frame`). The package's words are *block*, a cell an occupant
blocks for a mask, and *surface*, a height a column with a solid side; the game's
are wall and rock ([Position §1](position-package.md#1-the-boundary)). A
wall query answers for a `Mask` (0 is any) from the surfaces first: the cave's
rock is two (`engine.RockField`, `Position.SetRock`), the ceiling solid above its
height and the floor below, so a cave's rock costs a height per column, not an
entity per cell, and `ShiftRock` moves both a column left with the column
entering; then from a plane of bits the index keeps for the mask, a bit a cell,
built from the cells on the mask's first query and brought to a cell's shared
occupants whenever a wall is placed, moved, removed or remasked there
(`Position.wallOf` names a wall, what it stops and the box style it draws in,
which the box characters' neighbor test reads), so a point is a bit and an
area a few words a row. `BlockBits` hands a reader deriving whole the plane's
words with the surfaces' solid cells (`position.Bits`, which navigation derives
its passability from). The rock's look (`RockLook`) is the wall system's to lay in
`CaveResource` with the field, where the rock renderer reads it. A wall's placement and its store membership bring the plane to the cell,
and a `BlockMask` written in place calls `Position.WallChanged` for its wall. The
same changes log the cells they can have turned, both cells of a wall's move and
each cell a rock shift crossed, and `BlockChanges` hands a reader that keeps its
own copy of the answers those cells since the sequence it last read, so a moving
map costs it the cells that moved. A change that names no cells (an install's
`BlocksChanged`, a resize, a rock field laid) loses the log, and the reader
re-reads every cell. `Shift` moves a rigid group without contending
with itself for a cell, and `TopGlyphAt` names the one glyph per cell that is
typed, passing over scenery (`IsTypeable`), and `TopGlyphIs` the one drawn.
Reapplying an entity's existing cell is idempotent when the grid already contains
it, avoiding remove/reinsert churn for composite members; a soft-clipped entity
still retries insertion. Where a mechanic needs a line through cells, line of
sight, a ray, a bolt or a charge or teleport line, it walks `vmath.Line`, one
integer Bresenham stepper.

Cell capacity is a performance contract, not a hard entity limit. If more than
the configured maximum occupy one cell, the position store still contains the
extra entities but the fixed cell index cannot represent all of them. Collision
or lookup code that relies only on that cell may therefore soft-clip excess
occupants. Spawn and movement designs should avoid pathological stacking.

## 4. Component catalog

`internal/manifest/definition.go` is the authoritative component registration
list; every registered component gets a generated typed store, mask bit and
place in the shared-world capture.

| Group | Components |
|---|---|
| Identity and presentation | `Glyph`, `Sigil`, `Nugget`, `Cursor`, `Wraith`, `WraithStats`, `Protection`, `Kinetic`, `Wall`, `Loot`, `Gateway` |
| Player state | `Energy`, `Heat`, `Shield`, `Boost`, `Chain` (a chain boost's, an entity of its own), `Weapon`, `Orb`, `Ping`, `CursorView` |
| General behavior | `Particle`, `Tracer`, `Navigation`, `Combat`, `Genotype`, `Lightning`, `Missile`, `Mount`, `Ray`, `Pulse`, `Spirit`, `Materialize` |
| Species and structures | `Target`, `TargetAnchor`, `Drain`, `Quasar`, `Swarm`, `Storm`, `StormCircle`, `Bullet`, `Pylon`, `Snake`, `SnakeHead`, `SnakeBody`, `SnakeMember`, `Eye`, `Tower`, `Square`, `Kraken`, `Devourer`, `DevourerGut`, `Behavior` (every data species) |
| Composite entities | `Header`, `Member`, `Gold` (a gold member's pickup time left) |
| Transient effects and overlays | `Flash`, `Fadeout`, `Splash`, `Vision`, `Marker`, `Button` |
| Lifecycle | `Death`, `Timer` |
| Special storage | `Position` |

The grouping above is conceptual and unrelated to the replication domain. That
is a property of the entity a component attaches to, and
`engine.componentDomains` is the audit table naming the components legal in one
domain only, generated into `component_domain_gen.go` from `ComponentDef.Domain`
in `internal/manifest/definition.go`.

Components are data. Behavior, rules over one component's own fields included,
belongs in the owning system, and cross-system requests belong in events. Enums
and static per-kind tables live alongside a component when they define the
meaning of its data, such as weapon specs, materialize styles or glyph levels.
The only functions in `internal/component` are reads a renderer or mode shares
with a system, since neither imports `internal/system` (timer progress, the
Kraken's tentacle shape, button layout), and the snapshot detach of components
holding slices.

`ParticleComponent` is the unified data shape for the Player-domain decay,
blossom and dust behaviors. `ParticleBehavior` is the discriminator used by the
component, spawn/wave payloads, and pooled death effects. `ParticleSystem` uses
one Player-domain RNG stream and one integration path (anchor pull or fall, then
a swept path through the cells entered); a per-behavior profile table holds what
differs, and each behavior's contact rule and collision bookkeeping are its own.

## 5. Singleton resources

Resources carry state that has exactly one instance per world or coordinates
services shared by many systems. `GameContext` creates the world resources, the
app seeds `Rand` with the run seed and sets `Behaviors`, `Loot` and `Maps` from the
scenario before the systems are built, the systems that write `RouteGraph`,
`Pursuit`, `Adaptation` and `Genetics` create them, services contribute `Files`,
`Content` and `Audio`, and `Network` comes from the network service or a
transport the app attaches.

| Resource | Role |
|---|---|
| `Time` | Tick-derived game time, the clock's real time, and the tick delta. |
| `Config` | Map, viewport and camera geometry, crop policy, cell aspect, the scenario's map floor, cursor rules and step, its content and navigation settings, and color mode. |
| `Game` | Mode, game tick counter and APM. |
| `Player` | Bounded cursor roster, occupied slots, the slot selected for local input/camera and the one a spectator views from, and the D-18 placement prediction. |
| `Event` | The event queue. |
| `Rand` | Root seed and the labeled per-domain RNG streams systems draw in `Init` (D-8). |
| `Target` | Resolved navigation target groups, written by `NavigationSystem`. |
| `RouteGraph` | Navigation graph instances and route distributions. |
| `Pursuit` | Navigation's field toward each cursor, published every tick and read for what one cursor owns (loot); a field is computed at its first read, which leaves the shared throttle phase alone (D-17). |
| `Adaptation` | Per-gateway route-selection learner weights and pre-sampled route pools. |
| `Genetics` | Population registry spawners sample genotypes from. |
| `Behaviors`, `Loot`, `Maps` | The prototypes of the scenario's behavior programs and its loot kinds and drop tables, which the systems bind and size by, and its maps, which `:emit` resolves a payload's map name against. |
| `Scenario` | The scenario machine's variables as the scheduler reads them out, for a behavior program's guards; a view, never copied with a world. |
| `Machines` | Each machine species' state names, as its system built its graph, for the overlay that labels its instances. |
| `Drift`, `Cave`, `Entry` | The drift's layers, the cave's scroll and rock look, and the lines the glyph spawner is feeding in, as the tick left them; derived, never copied with a world. |
| `Transient` | Player-domain explosion presentation, the Krakens burning away, the Devourers drawing back and the walls a maze laid fading in. |
| `View` | Player-domain screen effects: grayout, strobe, sight (a dark map, the light its cursor carries through it, a trail) and this instance's button echo. |
| `KrakenShape` | The tentacle samples the Kraken system built this tick, each with the pose it came from, which the kraken renderer reuses for the same pose; derived, so a snapshot never carries it. |
| `DevourerShape` | The Devourer's body as its system last built it, which its renderers read for that frame instead of building it again; derived, so a snapshot never carries it. |
| `NavigationDebug` | Per-runtime operator view of navigation internals. |
| `Status`, `Prof` | Registered atomic metrics, closed by `Freeze` before the first tick, and the profiler. |
| `Files` | Categorized external file capability; `Resource.Picture` reads a vision's image through it and keeps it for the game. |
| `Content` | Loaded immutable content corpus capability. |
| `Audio` | Audio engine; absent from headless and `vif_noaudio` builds. |
| `Network` | Poll-model transport endpoint, session identity and the session layer's seams; nil in ordinary play (network role `RoleNone`), bound for `-host`/`-join` or a session opened mid-run. |

Target group `0` is reserved for live cursors and contains up to the navigation
target cap of eight, even though the player roster itself has 16 slots. A field
seeded from that group routes an actor toward the nearest reachable cursor.
Other groups can likewise retain up to eight entity or position targets, which
is relevant to eye/tower scenarios.

`CursorSystem` is the sole owner of cursor lifecycle and placement. FSM,
terminal input, replay, bots, and remote participant input all request spawn,
despawn, local-slot selection, or movement through typed events. The system
updates the ordinary cursor component/entity and then announces the applied
result, keeping one path for every producer. A local placement is also predicted
at once (D-18): `World.PushCursorMove` queues the cell in the roster, which
`World.CursorCell` and the view read until the announcement reconciles it.

## 6. Composite entities

Large actors and formations are modeled as one header plus member entities.
`HeaderComponent` owns member entries containing entity IDs and relative
offsets; each `MemberComponent` points back to its header.

```mermaid
flowchart TD
    Header["header: identity and lifecycle"] --> A["member A: glyph or hitbox"]
    Header --> B["member B: glyph or hitbox"]
    Header --> C["member C: glyph or hitbox"]
    Composite["CompositeSystem"] --> Header
    Composite --> A
    Composite --> B
    Composite --> C
```

Composite types define where damage and ownership live:

| Type | Damage/lifecycle meaning | Examples |
|---|---|---|
| `CompositeTypeUnit` | Header is the actor; members provide visual or collision hitboxes. | Quasar, swarm, eye, Kraken, the Devourer's guts, snake head, data species. |
| `CompositeTypeAblative` | Members take damage and can be destroyed independently. | Storm circles, player towers, pylons, snake body. |
| `CompositeTypeContainer` | Header groups members and takes no combat damage. | Storm and snake roots, gold sequences, the Devourer's body. |

`CompositeSystem` moves each member to its header offset unless the header sets
`SkipPositionSync` (its owner places members itself), destroys a member the
offset puts off the map, tombstones members whose `Member` component is gone,
and compacts the list. An entry outlives its member only past a removal from the
member store, so it asks the store of its members on a pass after one
(`Store.Removals`, §2), or once a header that pass met with no position has
one, and of none otherwise: with a Devourer's 8,150 members standing at 200×60
the mean tick read 192 µs before and 163 after over eight alternating rounds,
and td's storm, where a twelfth of its headers' passes ask, a median 0.86 ms
and 0.83 ([Navigation §10](navigation-design.md#10-costs)). It emits
integrity-breach events instead of silently
leaving broken backlinks, and destroys an emptied header unless it carries
`Combat` at zero hit points, the ablative case its owner retires. It does so the
tick after the header is made, so a body that grows in from nothing stands its
first members as it spawns, as the Devourer's first frame covers the edge cells
(`DevourerEdge`), and a gut laid wholly under the body is reaped so. A destroy
request sends the living members through one death batch and destroys the
header; where the kind draws a body, the system first reads what the members
showed and sends it to the effect the request names
([Death effects](#death-effects)). Species systems own formation motion and
lifecycle.

A breach reports a loss, not a death: an ablative owner retires the composite
only on `RemainingCount == 0`, because a partial loss is what ablative damage is.
Retiring means destroying the header, not clearing an alive flag — the survivors
of a header nobody destroyed stay in the Combat store and in the spatial grid,
targetable by systems that no longer render them.

Typing and combat deliberately work at either layer: a typed member can report
to its header for ordered word mechanics, while a combat hitbox can route damage
according to the composite type.

## 7. Destruction and protection

Destruction is event-oriented when effects or protection checks matter.
`DeathSystem` destroys each requested batch as it is dispatched, and in its
`Update` silently destroys entities tagged with `DeathComponent` (the crop
cleanup's path), using reusable buffers.

```mermaid
sequenceDiagram
    participant Producer
    participant Queue
    participant DeathSystem
    participant World
    Producer->>Queue: death batch and optional effect
    Queue->>DeathSystem: dispatch under world lock
    DeathSystem->>DeathSystem: protection checks, effect data extracted
    DeathSystem->>World: remove registered components
    DeathSystem->>Queue: one pooled batch effect event
```

`ProtectionComponent` masks operations such as deletion or blanket destruction;
each cursor is created with full protection. The wall and typing bits are read on
glyphs alone, since that full mask holds them too: `ProtectScenery` sets them on
text placed as scenery ([Gameplay §9](gameplay.md#9-walls-maps-navigation-and-environment)).
`CursorSystem` deliberately owns the direct destruction path for an explicit cursor
despawn. Other direct `World.DestroyEntity` and batch-destruction callers assume
they have already established that removal is safe, so gameplay code should prefer
the appropriate death request unless it owns that invariant.

Splash text is one such owner: a text cleared and written at one cell in one pass is
one entity, so the clear destroys it at once rather than through a death batch, which
would take the entity the write reuses.

Every death request is an `EventDeathBatch` carrying a pooled
`DeathRequestPayload`, emitted through `event.EmitDeath`, which names the effect
the dead leave, or `EmitParticleDeath`, which names the particle each becomes.
Mixed-domain input is split into one domain-pure batch per domain, so a shared
death record never names a player entity. The effect is read from each entity
before the batch is destroyed and published as one pooled batch event. Code must
not retain a pooled payload after its handler returns.

### Death effects

The effect is a `component.DeathEffect`, which a death batch, a composite destroy
request and a footprint sweep all name the same way, and a document by its name:

- `DeathSilent` (`none`): nothing is drawn.
- `DeathFlash` (`flash`): each glyph lit at its cell in the removal flash's color.
- `DeathFadeout` (`fadeout`): each cell fading out in its own colors, glyph and
  background.
- `DeathScatter` (`scatter`): each glyph thrown out from the middle of the cells
  that died together, fading in its own color, drawn under whatever stands there.
- `DeathParticle` (`particle`): each glyph a decay, blossom or dust particle, as
  `EmitParticleDeath` names it.

An effect draws the cells a death leaves, never the entities that died: each cell
is read as a `component.EffectCell` (its cell, glyph, colors and whether it has a
background) before the dead are destroyed, and the cells go to the effect's system
as one pooled batch, on this instance alone. It outlives what raised it, so a body
a correction brings back stands over its own effect for the half second left of
it. Two systems do the reading:

- `DeathSystem` reads an entity that draws itself (`shown`): a glyph's, a sigil's
  or a drop's rune in its own color, a wall's glyph and background. Every effect but
  the particle takes any of them; a particle is a glyph or a sigil.
- `CompositeSystem` reads a composite whose members draw one body (`bodyOf`): a
  swarm's, a quasar's and a snake head's glyph tables, an eye's and a data
  species' look at the frame it shows, in the color its renderer draws at rest
  (enraged or not, never the hit flash), and an ablative kind's cells as one
  ground. A flash or a scatter takes the glyphs while the grounds under them fade
  out; a fadeout takes each cell whole. The members then die silently. A wall's
  and a gold's members are glyphs of their own, which go to `DeathSystem` with
  the effect, and a Kraken's body and a Devourer's are their renderers', which
  burn the one away and draw the other back; a Devourer's gut is one ground.

A species' end names the effect by why it ends:

- A kill leaves the species' own, `component.KillEffects`: a scatter for the
  swarm, the quasar and the snake's head, a flash for the drain and the eye. A
  data species names its own with its prototype's `death` key, a scatter where it
  names none.
- A pylon, a tower and a storm circle are killed as their last cell falls, so
  their scatter has no glyph to throw: it bursts the shell instead
  (`burstShell`), shards of shade glyphs standing `ShellShardSpacing` apart on
  the outline the glow stood on, in the glow's color (a console's in the color
  of the cells), 18 for a body of the default radii and 31 for a storm circle,
  one mechanism for the three where a circle collapsing to a bright core was
  weighed. Nothing strobes: a strobe is a scenario's signal.
- A Kraken's body is hundreds of cells its renderer shades from a pose, so a
  killed one leaves that pose instead of cells. `KrakenSystem` sends it on this
  instance alone (`EventKrakenBurnRequest`), and `TransientSystem` holds it
  beside the explosion centers (`component.KrakenBurn`, `KrakenBurnCap` at once)
  and burns it through in `KrakenBurnDuration`, its legs waving
  `KrakenBurnThrash` times faster. The shape function the hitboxes share takes
  how far it has burnt, and draws the legs in, crinkles them and swings them
  wider. The kraken renderer shades that pose under the living: the legs gone
  past a cut running from tip to root and glowing in the attack color behind
  it, the void glowing as they reach it and closing over the last quarter. A
  Kraken an install brings back ends its own burn.
- A Devourer's body is the map's edges, so a killed one leaves its frame the same
  way (`EventDevourerRecedeRequest`, `component.DevourerRecede`), which
  `TransientSystem` draws back over `DevourerRecede`, its walls moving on: the
  devourer renderer shades the bezel grown in a frame less each frame and fades
  it, and a Devourer an install brings back ends its own recede. Its guts fade
  out where they hung, as a cut gut does.
- An expiry (a swarm's charges or lifetime, a data species' lifetime) fades the
  body out, and a cancel or an integrity breach leaves nothing. A body truecolor
  renders in place of its frames (`Look.Body`) has gone out by then, so the cells its
  expiry leaves there are blank, as many as a console's, since a journal counts a run's
  entities whatever its terminal's colors.
- A member an ablative owner finds dead (a pylon's, a tower's, a storm circle's,
  a snake body's) fades out where it stood, in the color its kind goes critical
  in and not the shade it showed, which only its renderer works out, one pooled
  cell a member; its renderer draws it until then. A killed snake's body fades
  the same way behind its head.

- `FlashSystem` and `FadeoutSystem` hold the cells a tick sends as one Player
  entity, whose component carries them in a slice under one deadline. A batch
  arriving later in the tick joins it. The system ends the entity on the tick its
  deadline runs out and keeps the slice for a later batch, so a steady stream of
  deaths allocates nothing.
- The cells are in no position index and carry no timer or protection of their
  own: an effect loads no cell's occupant budget, however many cells it draws,
  and holds no cell. A glyph line or a nugget, whose placement refuses a cell any
  entity holds (`PositionBatch.Commit`, `NuggetSystem.findCell`), lands on one still
  flashing or fading, where a flash's glyph is drawn over it until the flash ends,
  as over text drifting through.
- Their renderers draw a batch as far through its fade as the deadline stands at
  the frame's moment, the time since the tick included (`deadlineProgress`), so a
  fade steps on every frame. A fade ends in what its cell shows without it, never
  in black: a ground blends by its opacity over the background its cell would
  show, the theme's where nothing painted it (`RenderBuffer.Set`), and a glyph, a
  flash's, a fadeout's or a scattered part, over the glyph standing in its cell
  or else that background (`RenderBuffer.SetFgAlpha`). A ground lies under the
  glyph a flash lights there.
- Measured by `BenchmarkDeathEffects` on a bare world, medians of five alternating
  runs against an entity a cell: a 5x3 body dying every tick costs the tick 0.5 µs
  where it cost 3.8 µs as a flash and 3.6 µs as a fadeout, and 600 cells every ten
  ticks cost 0.4 µs a tick where they cost 13.2 and 14.8 µs. A tick's three
  frames of the bodies fall from 8.7 to 5.8 µs for the flash and from 10.6 to
  8.4 µs for the fadeout, the frames of the 600 cells from 32 to 19 µs and from 44
  to 30 µs. Neither form allocates. Holding the cells outside any entity could
  save no more than the 0.5 µs a tick that is left, and would need a capture,
  reset and staging path of its own.
- `SpiritSystem` holds its flights the same way: the parts a tick sends that
  travel alike are one entity, whose component carries them in a slice under one
  deadline; the system ends it and keeps the slice. A flight naming a species
  stays an entity of its own, the pending spawn a capture carries
  ([behavior machines §4.4](machine-design.md#44-spawns-that-ride-their-materializes-and-spirits)).
  A scatter request is a body's cells as one pooled batch: each glyph's way out
  from the body's middle is worked out once as it joins the tick's flight, and a
  part is one foreground write a frame, left out where a glyph is already drawn;
  the blank a crosshair or a grid line leaves is none.
- Measured the same way against a spirit entity a part: 15 converging spirits
  every tick cost the tick 2.9 µs where they cost 5.1 µs and a tick's three frames
  76 µs where they cost 120 µs, 600 every ten ticks 4.8 µs from 18.7 µs and 284 µs
  from 485 µs; the frames' cost is the ten trail segments a part draws, whose
  turn and light are now worked out once a flight. A scattered 5x3 body every
  tick costs the tick 0.7 µs and its three frames 3.4 µs, 600 cells every ten
  ticks 1.2 µs and 10.2 µs, and a scatter allocates nothing.
- A whole body's end, standing it left out, measured the same way: a swarm ending
  every tick costs the tick 2.9 µs with its scatter where its silent end cost
  2.4 µs, and an eye 4.0 µs with its flash and fading grounds where it cost
  2.9 µs; most of either is destroying the body's entities. Their three frames
  cost 2.2 µs and 10.7 µs. 75 swarms ending at once every ten ticks cost a tick
  10.8 µs where they cost 8.8 µs and three frames 10.4 µs, 40 eyes 9.4 µs from
  7.2 µs and 39.1 µs. The read allocates nothing, where a composite's end
  allocated its member list (64 B a swarm, 192 B an eye).

### Timers

`TimerComponent` gives an entity three countdowns, indexed by `TimerSlot`: a
lifetime, a deadline and a cooldown. `TimerSystem` runs right after
`NetworkSystem`, before any owner, and ages every armed slot by the tick. An
expired lifetime ends its entity through a silent death batch that settles as
the tick closes. The timer collects expired lifetimes by state on every pass, so
a batch that never settled is retried; a death-protected entity's lifetime just
stops. A deadline or cooldown stays expired until its owner acts and re-arms or
stops it. Owners arm a slot through the timer system's `armTimer`, which attaches
the component on first use, and stop one by writing the idle zero `Countdown`.
The component has only reads (`Running`, `Expired`, `Progress`, `Elapsed`), which
owners and renderers use instead of keeping their own clock.

A slot armed in an owner's `Update`, or by a handler the tick's settle runs after
the systems, starts counting on the next tick, as every relative clock does, so it
runs for its whole span ([Runtime §5](runtime.md#5-simulation-tick-steps)); one
armed between ticks counts the next tick as well. Systems whose entities end or
act on a slot declare `Requires: timer`.
Cursor countdowns stay in their owner-authored stores (D-13), but for the deadline
one's elected fusions lapse by and the cooldown the pairs' swarms it lands leave (D-16),
which every instance arms alike, and species phase
timers stay in the species component beside the phase they time: the swarm's,
the quasar's and a storm circle's as their behavior machines' elapsed time and
entry duration (`SwarmComponent.Machine`, `QuasarComponent.Machine`,
`StormCircleComponent.Machine`), and a data species' as its program's
(`BehaviorComponent.Machine`) ([Behavior machines §3](machine-design.md#3-hosting-a-machine)).

## 8. Event transport

Systems do not call peer systems. They publish `event.GameEvent` values:

```go
type GameEvent struct {
    Payload     any
    Type        EventType
    Seq         uint64
    CrossingSeq uint64
    Origin      Origin
    Domain      core.Domain
    Phase       EventPhase
    Own         bool
}
```

`Seq` is the queue slot assigned at push and orders concurrent producers.
`Origin` names the producer (`system`, `input`, `macro`, `command`, `network`,
`debug`, `session` or `device`), ambient from `World.WithOrigin` or explicit.
`Domain` is the domain the replication filter reads: the producer's, ambient
from `World.WithDomain` or explicit through `PushLocal`, `PushCrossing` and
`PushEventDomain`, or for a Stamped type the one its producer resolved, such as
the dying entities' domain on a death batch (D-7, D-10). `CrossingSeq` marks this
instance's own crossing as the barrier published it, and `Phase` marks a shared
derivation a predicting guest may have to make again (`PhasePredicted`); a
reward that follows one waits for `EventSpeciesKillConfirmed`. `EventQueue.Push`
stamps `Own` on a push this participant's own simulation made, which
`event.OnWire` reads (§9). The dispatcher routes on none of them.

`EventNone` is zero: the FSM's tick-transition sentinel (`Tick` in graphs) and
the no-effect value of an effect field such as a death batch's. It is never
dispatched.

The queue is a bounded multi-producer/single-consumer ring under one mutex:

- a push takes its slot under the mutex, so any goroutine may push, on the world
  lock or off it;
- scheduler-owned dispatch paths form one logical consumer; the event loop,
  tick, immediate-input, and reset paths serialize consumption with the world
  lock;
- consumption and handler execution happen while the world lock is held;
- a push into a full ring evicts the oldest pending item and the dropped-event
  metric increments;
- an event `event.OnWire` selects is first offered to the installed wire sink,
  which defers it into the playout barrier and publishes the local copy at its
  agreed tick (D-3);
- before a journaled event is published, and under the same hold, an installed
  replay journal encodes its typed payload and queue/stamp metadata while the
  producer still owns it, so the journal's order is the slots';
- the capacity is `parameter.EventQueueSize`, 2,048 events.

Each event is offered to the HFSM, then to the registered system handlers in
tick order; the dispatch tap a driven bot or harness installs sees it first.
This makes state transitions and captures part of the same deterministic
event-settling phase as gameplay reactions. A settle drains the queue in passes,
up to `parameter.EventLoopIterations` (16), so reactions can publish follow-up
work without unbounded recursion. A tick opens by settling what was pushed since
the last tick, a pending pointer placement among it (`pre`, or `input`), and
after its FSM and systems have run settles what it applies in one pass sequence
(`tick`): the wire artifacts due at it, the FSM's events and the systems'. Input,
reset and harness settles use the same loop; a reset holds the last game's
machine out of the settle that unpauses it. The tick's settle makes an outcome
any of them applies through a queued event part of the tick that decided it on
every reader, and a reset either settle dispatches ends the tick there.
The independent event loop, woken by each push, settles what was pushed outside a tick, such as
the session layer's records, between 50 ms game ticks.

### Replay capture

The queue also owns the replay position `(run, tick, boundary)`: run advances
when a reset rebases tick, tick opens at the top of a simulation body, at group
0, and boundary when a settle group closes: the body's own settle first, then
each non-empty between-tick group (a reset's settles are not groups). The counters
advance even without a journal, so one attached mid-run stamps its first event
honestly. Every origin but `system` (derived simulation work) and `device` (this
machine's speakers and its operator's pause and overlays) is captured, as is this
instance's own crossing whatever its origin, and replay reinjects records in
queue-slot order. `EventQueue.Note`
journals a record that is never dispatched, such as `EventCursorPredicted` or
`EventSessionState`, at the slot the next publish takes.

`JournalRecord` stores the generated codec's bytes for the registered prototype
(`payload_gen.go`), with its journal, queue and own crossing sequences and the
producer domain; `JournalRecord.Replicated` selects the records every instance
of one seed must agree on. Anchors every 600 ticks, digests every 20 and the
worlds this instance installed rather than simulated complete the schema; their
shapes and the replay constraints are in [Logging and
diagnostics](logging-and-diagnostics.md) §9.

## 9. Event catalog and payload contracts

`internal/event/type.go` is the authoritative event list. Its declaration
comments are consumed by generation to produce event names, payload reflection,
the replication class table, the journal's payload codecs, schema output, and
command-mode `:emit` support.
The comment carries an optional payload type and a required replication class:

	// EventFoo (FooPayload) [bus] short description
	// EventFoo [local] short description

The class is `local`, `shared`, `bus` or `stamped`, and generation fails on a
constant that carries none; see [the domain model](domain-design.md) D-10. When
adding or changing an event, update the declaration and payload together, then
regenerate. The class decides the records every instance's journal must agree on
(`event.Replicated`); `event.OnWire` selects the narrower set a peer must
receive: a Bus or Stamped push at Shared state that this participant's own
simulation made (`GameEvent.Own`, D-7), never a re-derived Shared event, a
`Derived` follow-up or an event a peer produced.

The catalog covers these domains:

| Domain | Representative responsibilities |
|---|---|
| Session and map | map setup, terminal resize, reset, pause, time scale and stepping |
| Audio and music | sound requests, held sounds (drones), mute state, music start/stop, beat and melody patterns, tempo, intensity, seed, swing and the binaural bed |
| FSM and meta | region control, the authority's transitions and a guest's asks for one, system commands, cycle damage multiplier, overlays, status messages, debug views |
| Player and input | cursor lifecycle/placement and a bot's respawn, character input, deletion and retyping (`r`, `~`, undo), key capture and captured-input presses, mode, per-cursor energy, heat, ember, burst meter, boosts and their tuning, shield and weapons, death waves, nugget and gold jumps, gold pickup |
| World structure | walls, maze, the scrolling cave, laid maps, glyph placement, composites, gateways and their holds, sends and waves, towers, the magic square, buttons, navigation targets and route graphs, wind and glyph drift |
| Species and combat | spawn and cancel requests, creation, death, behavior signals, fusion and spirits, attacks and heals, explosions, projectiles, loot, genetics |
| Visual effects | flash, fadeout, splash, particles, lightning, materialize, markers, motion markers, grayout, strobe and sight, visions, a maze's walls fading in, a Kraken's burn, a Devourer's recede |
| Multiplayer network | connect/disconnect, participant join/departure, playout lead, cursor state sync, session state |

Payload ownership depends on the event. Death requests, explosion batches, typed
characters and the flash, fadeout, scatter and particle batch payloads are pooled and
returned by their consumer; handlers must treat payloads as borrowed for the
duration of `HandleEvent`. A handler that needs data later should copy the
fields it owns into a component, resource, or new value.

## 10. Adding ECS behavior safely

1. Add data to `internal/component` and register a new component in the
   manifest, with the entity domain it may attach to, only if per-entity storage
   is required.
2. Add event types and typed payloads for cross-system requests or domain facts,
   each annotated with its replication class.
3. Implement behavior as a system with a stable `Name`, priority, `Update`, and
   explicit `EventTypes` subscription. Do not call into another system's file:
   shared mechanics take the world from a file that declares no system
   (`helperFiles` in `internal/system/domain_test.go` pins that set), and a
   countdown is armed through `armTimer` ([Package map](package-map.md) §2).
4. Register the system in the manifest with its domain profile, dependencies and
   snapshot obligation; keep construction keys and `Name()` equal so
   configuration and `:system` commands are unsurprising.
5. Do not retain live store pointers/slices across structural mutation or event
   boundaries.
6. Make protection, composite routing, and pooled-payload ownership explicit.
7. Run generation and the verification workflow described in
   [Development guide](development.md).

## 11. Source map

| Concern | Primary source |
|---|---|
| World and lock | `internal/engine/world.go`, `internal/engine/sync_*.go` |
| Scheduler, settles and tick order | `internal/engine/scheduler.go`, `internal/parameter/priority.go` |
| System declarations | `internal/manifest/definition.go`, `graph.go`, `internal/engine/ecs.go` |
| Generic store | `internal/engine/store.go` |
| Generated stores/masks/domains | `internal/engine/component_store_gen.go`, `component_domain_gen.go` |
| Positions and grid | `internal/engine/position.go`, `internal/engine/rock.go`, `pkg/position` |
| Resources | `internal/engine/resource.go`, `resource_transient.go`, `resource_kraken.go`, `resource_audio.go` |
| Components | `internal/component/*.go`, `internal/manifest/definition.go` |
| Composites | `internal/component/header.go`, `member.go`, `internal/system/composite.go` |
| Events and producer origins | `internal/event/type.go`, `payload.go`, `origin.go`, `class.go`, `queue.go`, `router.go`, `pool.go`, `batch_pool.go` |
| Wire predicate and frames | `internal/event/wire.go` |
| Replay record and anchor schema | `internal/event/journal.go`, `journal_sink.go` |
| Destruction | `internal/event/api.go`, `internal/system/death.go` |
| Timers | `internal/component/timer.go`, `internal/system/timer.go` |
