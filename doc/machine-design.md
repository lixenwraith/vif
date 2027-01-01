# Behavior machines

Per-entity state machines for species systems, and the species a scenario defines
from data on the same runtime. §1 is the overview. §2 and §3 are the runtime and
the contract a host follows, the reference for writing or reading a graph. §4 gives
each species' graph as it runs. §5 and §6 are the data path, from the dialect the
scenario machine shares to a data species' place in the engine. §7 says why it is
deterministic and how it is identified, §8 how it is verified, and §9 which
alternatives were weighed and where the design comes from. D-n is the
[domain model](domain-design.md); the keys and verbs a program uses are in the
[FSM reference](fsm-reference.md#behavior-programs).

## 1. Overview

One runtime, two front-ends:

- **Runtime.** `pkg/machine`, standard library only. A `machine.Instance[S]`, a
  state byte with a relative `Elapsed` and the entry's `Duration`, lives inside the
  species component as plain integers, so capture, compare, digest and install
  treat it as any field. A `machine.Graph[S, C]`, immutable and shared by every
  instance of a species, steps it in fixed phases (§2).
- **Code graphs.** A species system declares its graph once, in its constructor,
  from typed Go: per-state hooks, flags, a default duration and cues; ordered
  edges with candidate chains; global edges with source masks; one suspend
  predicate. `Build` validates it, and a graph that fails is a broken program.
- **Behavior programs.** TOML in the scenario's dialect, compiled at load against
  the game vocabulary into the same `Graph` type (§6). Names resolve to closures
  over pre-decoded arguments at load; nothing is interpreted per tick.

The swarm, the quasar and the storm circles run on code graphs (§4), every data
species on its program's. They adopt the runtime for correctness, not speed or
line count: every fallible entry names where it falls, every way out of a state
runs that state's exit, a stun is one global edge and one suspend predicate, and
one relative timer per instance replaces a countdown per state. The other species
keep their code (§4.5).

The scenario HFSM (`internal/fsm`) stays the world-level director. It is
event-triggered, map-backed and sized for a handful of regions, so it is not the
per-entity runtime; the two share their dialect (§5), not their runtime.

Placement:

- `pkg/machine`: the instance, the graph and its step (`machine.go`), the builder
  and its validation (`build.go`). `make arch-check` reports a `pkg/` package
  importing `internal/`.
- `internal/system/swarm.go`, `quasar.go`, `storm.go`: each code graph, beside
  its host.
- `internal/fsm/dialect`: the dialect kernel, beside the scenario machine.
- `internal/behavior`: a program's document, the vocabulary registry and the
  compiler.
- `internal/system/behavior.go`: the game vocabulary and the generic species
  system, one file, so the domain audit (`internal/system/domain_test.go`) sees
  every store the verbs touch.

## 2. Runtime

### 2.1 Instance

```go
type Instance[S ~uint8] struct {
	State    S             `json:"state"`
	Elapsed  time.Duration `json:"elapsed"`
	Duration time.Duration `json:"duration"` // 0 = untimed
}
func (in Instance[S]) Progress() float64 // Elapsed/Duration clamped to [0, 1]; 0 when untimed
func (in Instance[S]) Expired() bool     // timed and Elapsed >= Duration
```

`Duration` is stored because an entry may override its state's default: a storm
circle's first cooldown, a retry. `Elapsed` is relative, so a suspension freezes
it and no component holds an absolute instant (§7). There is no entry counter:
cues make one-shots structural, and random draws seed from the tick and the
entity. The reads take a value, so a renderer calls them on a component copy.

### 2.2 Graph

```go
type Mask uint64                       // a bit per state; MaskOf(states...)
type Cause uint8                       // Start, Timeout, PreTick, PostTick, Global, Retry, Hold, Stop
type Observer[S ~uint8, C any] func(c C, from, to S, cause Cause)

type State[C any] struct {
	Name     string
	Duration time.Duration // default for entries that set none; 0 = untimed
	Flags    uint64
	Probe    func(C) bool // fallible entry, may stash results in C; nil = infallible
	Enter, Exit, Tick func(C)
	Cues     []Cue[C]     // {AtPermille uint16, Do func(C)}; timed states only
}
type Target[S ~uint8, C any] struct { State S; Guard func(C) bool; Duration time.Duration }
type Edge[S ~uint8, C any] struct {
	From     Mask           // global edges only
	Guard    func(C) bool   // nil = always
	Do       func(C)        // runs between exit and enter
	To       []Target[S, C] // candidates in order; Duration 0 takes the state's default
	Fallback Fallback       // Retry(d) or Hold; required when every candidate can fail
}
```

`machine.New[S, C](observe)` returns a builder that takes `State(id, st)`, one
`Timeout(from, edge)` per timed state, ordered `PreTick(from, edge)` and
`PostTick(from, edge)` lists, ordered `Global(edge)` and one `Suspend(pred)`, each
returning the builder, so a graph declares as one chain. `Build` validates the
declarations (§2.4) and returns the `*Graph[S, C]`, which nothing changes
afterwards; `Flags`, `Name` and `States` are its reads. `Must` panics on `Build`'s
error: a code graph that fails to build is a broken program, as a broken manifest
is, while a program's failure is a load error. A graph holds at most `StatesMax`
(64) states, a bit of `Mask` each, and its observer may be nil.

### 2.3 Step

```go
func (g *Graph[S, C]) Step(in *Instance[S], c C, dt time.Duration) (flags uint64, suspended bool)
func (g *Graph[S, C]) Start(in *Instance[S], c C, s S, d time.Duration) // a spawn: enter, no exit or probe
func (g *Graph[S, C]) Stop(in *Instance[S], c C)                         // a death: exit, no enter
```

A step runs these phases in order:

1. **Global edges**, in declaration order: the first whose `From` holds the
   current state and whose guard passes takes its transition.
2. **Suspend.** If the predicate holds, the step returns the current flags with
   `suspended` set: no advance, cue, timeout or tick.
3. **Advance** `Elapsed` by dt, firing every cue whose point falls in (old, new],
   computed in integer nanoseconds, so a cue on a tick boundary fires once.
4. **Timeout**, if the state is timed and has expired.
5. **Pre-tick edges**, in declaration order.
6. **Tick** of the current state.
7. **Post-tick edges**, which read what the tick left in `C`.
8. **Return** the current state's flags.

Global edges run before suspension, so a stun can cancel an attack and then freeze
the result. Each phase takes at most one transition, so a step makes at most four,
and the state a phase enters is the one the next phase runs.

A transition tries its candidates in order, each by its guard, then its state's
probe. On the first that passes it runs the current state's `Exit`, then the
edge's `Do`, commits `{State, Elapsed: 0, Duration}`, runs the target's `Enter`
and reports `(from, to, cause)`. `Exit` and `Do` therefore read the entry being
left and `Enter` the entry being started, its `Duration` included: the quasar's
charge sizes its telegraph from it, the swarm's charge its velocity. Probes run
before `Exit`, so `Enter` cannot fail and nothing is half-committed: an exit runs
only when a transition commits, and fallible work stays out of the hooks that
cannot fail.

When no candidate commits, the fallback applies. `Retry(d)` re-arms the current
state in place for d, with no exit or enter, reports `CauseRetry` with from == to,
and runs the state's cues again in the new period. `Hold` changes nothing and
reports `CauseHold`, so an expired state tries its timeout again next step and
reports each try. In a phase, the first edge whose
source holds the state and whose guard passes owns the phase: when its chain
fails, its fallback applies and later edges wait for the next step.

A state a transition enters before the tick ticks in the same step: a global edge
acts at the start of the step, so the state it enters also advances by dt, while a
timeout or a pre-tick edge acts after the advance, so the state it enters ticks at
`Elapsed == 0`, which a tick that must skip its entry step tests. A state a
post-tick edge enters first ticks in the next step.

`Start` enters a state for d, or its default when d is not positive, with no exit
and no probe; it panics on a state the graph does not define, which `Build`
cannot see. `Stop` runs the current state's exit with no enter. Both report to
the observer with from == to, as a retry and a hold do.

### 2.4 Validation

`Build` reports every fault at once, each naming its state or edge
(`timeout edge 1 from state "Chase": every candidate can fail and no fallback is
declared`). It rejects:

- a state outside 0..63 or defined twice, and a negative duration;
- a cue on an untimed state, or at a point outside (0, 1000];
- a second suspend predicate;
- a global edge whose `From` is empty or holds an undefined state, and a `From`
  on any other edge;
- an edge from an undefined state, a timeout on an untimed state, and a second
  timeout on one state;
- a candidate naming an undefined state, or with a negative duration;
- a chain that can fail entirely, every candidate having a guard or a probe, with
  no fallback;
- a `Retry` of zero or less.

With the fallback required and a step that never skips a tick, a wedge is
impossible by construction: an entry that keeps failing leaves the instance in a
state that still ticks and tries again.

### 2.5 Types

- **Typed IDs.** `S ~uint8` IDs index per-state slices, so a graph rejects a
  foreign enum at compile time.
- **Context type.** `C` is a pointer type, and hooks are func fields rather than
  constraint methods, so instantiations sharing a GC shape pay no dictionary
  dispatch.
- **Generic methods.** A method with type parameters of its own, on a generic
  receiver too, carries the dialect's comparison (`Op.Holds`) and the typed
  registrations of §5 and §6.2. A generic method cannot satisfy an interface
  method, so those types stay concrete.

## 3. Hosting a machine

A host is the species system that steps a graph. Its contract:

- **Context.** One context struct per species, a system field refilled per
  entity: the entity, component pointers, observations sensed once before the
  step (stunned, in range, has a cursor), probe results and tick outcomes. A code
  graph's hooks are the system's methods and reach the world through it, so the
  context holds no world; a program's verbs, compiled before the system exists,
  reach it through the context's `sys`. Passing a pointer to a field of the
  long-lived system allocates nothing per call.
- **Mutation.** The runtime mutates only the `Instance`, the hooks the world. The
  host holds the component through `GetPtr`, so a step's commits land in the
  store with no copy to write back.
- **Lifecycle.** Hit points, limits, lifetime, cancel and breach are checked ahead
  of the step. A death calls `Stop`, which runs the state's exit as a transition
  does, so a telegraph or a lightning never outlives its instance; the storm
  circles, whose states have no exit and whose graphs no observer, skip it.
  `Start` runs once the composite is built, so an enter hook reads complete
  components.
- **Moore outputs.** The step returns the flags of the state it ends in, and the
  host writes the component fields derived from them on every step, suspended or
  not: an output never lags its state by a tick or goes stale while held. Combat
  reads them as fields (`QuasarComponent.IsShielded`,
  `StormCircleComponent.IsInvulnerable` and `BehaviorComponent.Shielded`, which
  `CombatSystem.unmovable` holds against a stun), so the components keep them.
- **Suspension.** A suspended step strikes nothing: contacts and gold breaking run
  only after a step that did not suspend. A held instance still counts in its
  species' count.
- **Timers.** A phase's timer is the instance's. A cycle that spans states is a
  carried accumulator, a `time.Duration` field advanced by dt and reduced by its
  period, carrying the remainder: the swarm's and a data species' pattern
  (`PatternElapsed`, held by a stun) and the quasar's speed (`SpeedElapsed`,
  advanced by movement ticks). Lifetimes and one-shot deadlines stay in
  `TimerComponent` slots ([ECS and events §7](ecs-and-events.md#timers)).
- **Observer.** Bound when the graph is built and handed each step's context,
  so a host feeds status counters without the runtime importing `status`: a code
  graph's is its system's method, and a program's, compiled before its system
  exists, reaches it through the context (§6.4). `Graph.States` and `Graph.Name`
  key a data species' per-state rows and name every host's states for the state
  overlay (`nameStates`, `Resources.Machines`), and `Graph.Flags` tells a program
  that arms its mount.
- **State overlay.** `:machine` labels each instance a machine steps with its
  state's name and, in a timed entry, its progress, centered on the row above the
  body (`MachineRenderer`), read from the component's `Machine` and the names its
  host published; it is this instance's view alone.
- **Footprint effects.** A host that clears the cells under a footprint names the
  effect each victim leaves, a `component.DeathEffect`
  ([ECS and events §7](ecs-and-events.md#death-effects)). A move or a landing
  leaves `DeathFlash`, each dead glyph's rune drawn for
  `DestructionFlashDuration` in the particle layer under the species, so the body
  covers it: the quasar's and the storm circles' moves, a program's `Teleport`,
  and the gold a body breaks as it moves (`breakGoldUnder`). A spawn clears its
  footprint with no effect, and the swarm and a data species move without
  sweeping.

## 4. Species graphs

Each graph lists its states with their default durations, flags and hooks, then
its edges, then what its host does around the step.

### 4.1 Swarm

`C = *swarmCtx`, built in `NewSwarmSystem`:

- States, every one but Chase flagged Enraged:
  - Chase, `SwarmChargeInterval` (5 s): tick homes and integrates; timeout →
    [Lock], else `Retry(SwarmTransitionRetryInterval)`, the chase moving
    meanwhile.
  - Lock, 2 s: probe a base target; enter stores it and zeroes the velocity;
    timeout → [Charge (guard: the body clears the way to the stored cell; probe:
    a kinetic) | Teleport (probe: a position and a landing) | Decel].
  - Charge, 0.8 s: enter stores start and target and aims to arrive as the
    entry's `Duration` ends; tick steers over what is left of it, integrates and
    notes a wall hit; timeout → Decel; post-tick, a wall hit → Decel in the step
    that meets it, so the bounce stands.
  - Teleport, 0.4 s: enter marks the landing and zeroes the velocity; the line
    leaves from wherever the header stands as it runs, so a wall pushing the
    swarm carries the line's source along; timeout → [Arrive | Decel].
  - Arrive, `SwarmArriveDuration` (0.1 s): probe the landing's footprint, else
    the nearest clear one (`FindFreeAreaInside`, `WallBlockSpawn`), so rock that
    came over the landing during the teleport never holds the swarm; enter counts
    `ChargesCompleted`, clears the footprint in both domains (D-12) and stands
    the swarm on it at rest; timeout → Chase. The move is the arrival's entry
    rather than the teleport's exit, so a stun that ends a teleport moves nothing.
  - Decel, 0.1 s: enter counts `ChargesCompleted`; tick scales the velocity by
    `SwarmDecelDrag`, a per-tick factor, and integrates; timeout → Chase.
- Global edge: stunned, from {Lock, Charge, Teleport, Arrive, Decel} → Chase
  with the full interval. Suspend: stunned. A stun in the chase therefore freezes what is
  left of the interval, and one anywhere else cancels the attack and restarts the
  whole interval.
- Around the step:
  - The pattern accumulator advances first unless the swarm is stunned, the
    suspend's own condition.
  - Hit points, the charge limit (`SwarmMaxCharges`) and the lifetime are
    checked ahead of the step; they, a cancel and a breach end the swarm through
    `despawnSwarm`, which calls `Stop`. No state has an exit, so `Stop` only
    reports.
  - After the step the host writes `Combat.IsEnraged` from the flags and, unless
    the step suspended, breaks the gold under the swarm and strikes what it
    touches.
  - The observer, `SwarmSystem.observe`, counts each `CauseRetry` and each Lock →
    Decel or Teleport → Decel commit in `swarm.transition_stalls`: a lock with
    no target, one that can neither charge nor teleport, and a teleport with no
    room anywhere to arrive.
- `swarmCtx` holds the entity, the component, combat and kinetic pointers, the
  sensed `stunned`, the capped dt in seconds, the lock probe's target cell, the
  landing a teleport or arrival probe found and the charge's wall hit. `Start` enters
  Chase with the full interval once the composite is built, before
  `EventSpeciesCreated`.
- The charge line reads `Machine.Elapsed`, the teleport line `Machine.Progress()`;
  both run from the body's center to the landing footprint's, ending on the landing
  marker. It blinks on the lock's cell through Lock and Charge and on the landing
  through Teleport, its color cycle restarting at each entry.

### 4.2 Quasar

`C = *quasarCtx`, built by `newQuasarGraph` in `NewQuasarSystem`:

- States:
  - Homing, untimed: tick homes; pre-tick, out of range → Charging.
  - Charging, `QuasarChargeDuration` (3 s), Enraged: enter requests the splash
    telegraph for the entry's `Duration`, exit cancels it; tick homes; timeout →
    [Zapping | Homing], so a charge whose zap cannot aim goes home in the step it
    expires.
  - Zapping, untimed, Enraged and Shielded: probe resolves the origin and the
    cursor; enter starts the lightning, exit despawns it; tick retargets and
    deals the zap's damage.
- Global edges, in priority order: stunned, from {Charging, Zapping} → Homing; in
  range, from {Charging, Zapping} → Homing. Suspend: stunned. Combat refuses to
  stun a shielded quasar, so the stun edge's Zapping half does not fire today,
  but the quasar's correctness does not rest on that refusal.
- Around the step:
  - The host writes `Combat.IsEnraged`, `IsShielded` and `Shield.Active` from the
    flags and refreshes the ward while shielded. The shield is a flag, so it drops
    in the step that leaves Zapping, and no exit writes it.
  - Unless the step suspended, it strikes the cursors the quasar touches.
  - Homing advances `SpeedElapsed` by movement time from spawn, so the first speed
    increase lands after `QuasarSpeedIncreaseTicks` of movement, and a stun pauses
    the count.
  - A header move sweeps the new footprint (`processCollisionsAtNewPositions`),
    and each glyph it kills dies in the tick's settle. A glyph can stand
    under a member only through the one-tick lag between the header's move and
    the composite sync, which the next move's sweep covers.
- `quasarCtx` holds the entity, the component, the sensed `stunned` and `inRange`
  (true with no cursor, so a missing cursor never charges), dt and its capped
  seconds, and the probe's origin and target. `Start` enters Homing at spawn once
  the composite is built, and `terminateQuasar` calls `Stop`, so a death ends the
  splash or the lightning through the exit a transition runs. Charging's exit
  cancels the splash on every path, a timeout's included, where the timer system
  has already removed the splash and the cancel finds nothing.
- The renderer reads `Machine.State`.

### 4.3 Storm circles

`C = *circleCtx`, one graph per color:

- `circleVariants`, indexed by `StormCircleType`, holds a row per color: the
  spawn's cooldown, the attack, the cooldown after one, Active's flags beside
  Attacking, its enter and tick hooks, its cue, and the mount `createCircleHeader`
  gives the circle. `NewStormSystem` builds the three graphs from the rows once
  (`newCircleGraph`); a color is a row, never a switch.
  - Green, 1 s, 1 s, 1 s, flagged Armed: tick `pulse` counts; the armed disruptor
    mount fires one pulse an attack, which swells over its first half and strikes
    every tick of it.
  - Red, 1 s, 2 s, 1 s, flagged Armed: tick `burst` counts; the armed turret
    mount fires after the storm system.
  - Blue, 5 s, 2.5 s, 5 s: enter `findLanding` draws the direction, then searches,
    and stores `LandingFound` (D-8); tick `glow` counts; the cue `materializeIn`
    at `StormBlueMaterializePermille`, the attack's 2 s mark, materializes the
    swarm onto the landing if one was found. A cue fires once per entry, so the blue's one
    swarm an attack needs no dedup.
- States:
  - Cooldown, the row's repeat by default: timeout → [Active (guard: convex)],
    else `Hold`, so an expired cooldown waits for the convex.
  - Active, the row's attack, flagged Attacking: timeout → Cooldown.
- `createCircleHeader` starts each circle in Cooldown with the row's initial
  cooldown.
- Suspend: no cursor, or stunned (the circle header's `StatusStun`, which its
  physics reads too). A stun lands only on a convex or attacking circle, so a
  stunned burst or pulse stops where it is and goes on when the stun ends, as the
  swarm and the quasar hold theirs.
- After every step, suspended or not, the host writes
  `IsInvulnerable = concave && !Attacking` and `Mount.Armed = Armed &&
  !suspended`, so a mount fires from the step that opens its attack and never
  while held, and the green's pulse holds with a disarmed mount. The physics Z
  clamp and the renderer read `Machine.State`, the blue glow `Machine.Progress()`
  and the red's muzzle flash the armed mount, and the green's pulse draws itself: a
  held burst shows no flash, while a held pulse or glow keeps its progress.
- `circleCtx` holds the entity, the component, the circle's cell and the sensed
  `hasCursor` and `stunned`; the hooks are `StormSystem` methods, bound per row.

### 4.4 Spawns that ride their materializes and spirits

A deferred spawn rides the entrance that shows it, so the spawn, the entrance's
timer and its visual end on one tick. A spawn out of nothing rides a
materialize, `MaterializeComponent.Species` naming the species it carries; a
drain pair's swarm rides the spirits its drains fly in, the first a flight of its
own whose `SpiritComponent.Species` names it. As the carrier ends, its system sends
`EventSpeciesLandRequest` with the species and its header cell, which the
species' own system answers as its spawn request: Shared for a Shared carrier,
which every instance ran and lands alike, as they do one a region's machine emits, and
stamped player for a personal one, which ran on one instance alone, so its landing is the
barrier-bound D-3 crossing and names the cursor whose drains fused.
The pending spawn is the materialize or spirit entity, which a capture carries with
the stores, not a list beside its system. A materialize covers its request's
`Footprint`, its species' (`Resource.Footprint`) when that is zero, its header on
the request's cell moved in until that footprint lies inside the map, as a landing
keeps its body, and lasts its request's `DurationMs`, its style's when that is 0:
the deadline slot keeps the duration it was armed with, which a capture carries
with the timer and the renderer spreads the style's fill, hold and recede over. The
species lands with the request's `HP`, which a spawn taking hit points reads, 0
its default.

- **Storm.** The blue's cue starts a Shared materialize naming the swarm, which
  lands with its header on the materialize's footprint. `terminateStorm` ends the
  storm's materializes in flight, and the storm's own capture (`stormSnapshot`)
  holds its root alone.
- **Bosses.** A scenario brings the Kraken or a storm on through an omen, a Shared
  materialize in the `omen` style naming it, which lights the reach it lands on
  (`component.Reaches`) instead of beams: the storm seeks each circle where its
  reach stands, so the three it lights are where they land beside no wall. The
  boss's cancel request ends its omens in flight (`cancelLanding`). Each asks for a
  `danger` countdown anchored to it, whose parts the splash places by and which
  leaves with it however it ends ([Rendering §7](rendering.md#7-layer-inventory)).
- **Fusions.** One `EventFuseRequest` names its sources, by entity (each once) or
  by sweep rows of species and count, and its target: any Shared species with a
  footprint, a program's among them. Its sources are drains, a participant's own,
  and unit composites at their root, which only a Shared request, one a region
  raises on every instance, takes: each instance consumes them alike, unrewarded,
  and places the target at their centroid. The sources fly in as spirits, a
  composite's from its header, the first carrying the target, which lands on the
  tick the flights end, their deadline running the half-second flight; a request
  asking for the materialize (`FuseEffectMaterialize`), or one
  with no source, plays a materialize carrying it instead, in its style. A fusion
  taking composites has a Shared carrier, so every instance lands its own copy; one
  of drains alone is the elected cursor's instance's, and its landing crosses. The
  elected cursor is the request's, or for none the first participant's, the lowest
  slot that plays, which every instance reads alike off the roster at the request's
  tick: the host's in a hosted session, the first guest's on a host that drives no
  cursor (`FuseSystem.elected`), and each notes on it the species it may land,
  until it lands or the election lapses (`FuseSystem.elect`). Two enraged
  drains ask by their entities for a swarm, and a scenario sweeps the elected cursor's drains into a quasar. The
  elected instance takes no drains while
  a spawn of the target flies (`inFlight`), the fuse keeps no state of its own
  (`FuseSystem.Update` is empty), and `killDrains` alone reports the consumed
  drains' deaths.
- **Data species.** A prototype naming `entrance = "materialize"` comes on as
  the storm's swarm does: `BehaviorSystem.enter` starts a Shared materialize naming
  the species, for the prototype's `entrance_ms`, over the nearest place its
  footprint fits, searched over the whole map (`findFootprint`: `FindFreeAreaInside`
  with a negative radius, the origin pulled in from the edges until the footprint
  fits), and `spawn` answers its land request, searching again from that footprint,
  since rock may have come over it meanwhile. The materialize counts as an instance
  from its request, so a cap read off `behavior.count` holds it, and a cancel of the
  program ends its materializes in flight.

The drain keeps its own queue (`pendingSpawns`): its materialize names no species, and
it stands on the `EventMaterializeComplete` of one it asked for (`takeCompletedSpawn`),
at that one's cell and its style's length after it began, not on a timer of its own. A
scenario's own in that style brings none, nor does one a pause let go of.

### 4.5 Species without a machine

Each keeps its code: none has the fallible entries, exit effects or preemption a
machine makes structural.

- Snake: its shield is body liveness, its spawning a counter.
- Drain: an enrage at a hit-point threshold, and the player-domain population
  queue above.
- Eye: a frame cycle and motion the genetics drive.
- Gateway: a periodic emitter, counting up with carry.
- Fuse: no state; its fusions ride their spirits or materializes (§4.4).
- Pylon and tower: stationary.
- Kraken: an animation that is all simulation state, its cycle of idle, attack,
  spin and move chosen by draws and timed by countdowns of its own.
- Materialize: a progress animation on a timer slot.
- Storm root: liveness aggregated over its circles.

## 5. Dialect kernel

`internal/fsm/dialect` is what the scenario machine, bot graphs and behavior
programs share of their TOML: one dialect, three vocabularies. Names resolve once,
at load; only `Op.Holds` runs per evaluation.

- **`Op`.** An args struct's `dialect.Op` field takes `eq`, `neq`, `gt`, `gte`,
  `lt` or `lte`, and an omitted op is `eq`; any other value fails the load naming
  its key. `Op.Holds[T cmp.Ordered](a, b T)` evaluates it, and `Ops()` lists the
  six for `-schema`.
- **`Decode[A](raw)`, `DecodeInto(raw, v)`.** A strict typed decode of an argument
  table: `toml.Unmapped` names every key no field takes by its path
  (`unknown keys "inner.y", "vr"`), `Op` fields take their names, and `toml.Decode`
  refuses a mistyped value by its path (`within: cannot convert string to int`).
  The caller prefixes the place (`guard 'HasTarget': `,
  `action 'Intent': payload: `). `Fields[A]` lists A's keys with their kinds:
  string, int, float, bool, op, array, table or any.
- **`Tree[G]`.** `And` and `Or` over `guards = [{ name, args }]` and `Not` over
  `guard = { name, args }`, nested freely, each node decoded strictly. It is
  generic over the guard type, so each runtime supplies its leaf builders and its
  own `All`, `Any` and `Not`: an `fsm.GuardFunc[T]` sees region and payload, a
  behavior guard only `C`. A fault names each compound it is in
  (`guard 'And': guards[1]: guard 'VarCompareVar': op: ...`).
- **`Entry`.** `{name, kind, keys, args}`, the row `-schema` prints; `Sort` orders
  a vocabulary by kind, then name, and `TreeEntries` are `And`, `Not` and `Or`.
- **`Names`.** Per Go type, the names a document spells its values by: `Enum[E]`
  names a dense enum, `Mask[E]` a bit set's bits and named unions (a field takes
  one name or a list, their union), and `Variant[E, K]` E's values where the K
  field beside it holds a key, as a gateway's `sub_type` takes its `species`'
  kinds. `Names.DecodeInto` swaps each name for its value in the raw table, at any
  depth, before `toml.Decode` reads it, so a reordered enum retargets nothing a
  document reads; a name the type lacks fails by its path with the names it takes
  (`rooms[1].kind: "attic" is not one of hall, vault`), and so does a number.
  `Decode` is the names that hold only `Op`. `event.PayloadNames(declared)` holds
  every enum a payload holds, and what a scenario declares among them: its programs
  as species and styles, each program's signals, its loot kinds and its maps;
  `event.AuthoredPayload` decodes through it for a scenario's and a program's
  `EmitEvent`, `:emit` and a script's event, and `List` is what `-schema` prints
  under `names`. A map's or a signal's enum takes `""` as its zero, naming none,
  and the decode is the whole check: no `EmitEvent`, `:emit` or script checks a
  name of its own. `:emit` builds its `component.Declared` from `Resources`
  (`parseEventPayload`), so what it should name has to be readable there.

`fsm.Machine` registers a name with the struct its arguments decode into, through
generic methods: `RegisterGuard[A]`; `RegisterAction[A, R]` for an action that
reads only `payload`, compiled to `R` at load (`fsm.Payload[A]` keeps the decoded
payload as it is); `RegisterKeyedAction[R]` for one that reads keys of its own
table (`EmitEvent`: `event`, `payload`, `payload_vars`, `pick`, `origin`; the region actions:
`region`, `initial_state`); and `RefuseAction`, a name whose use fails the load
and which the vocabulary leaves out. The loader refuses a key of an action's
table the action does not read (`action 'Text' takes no payload_vars`) and a key
no config struct takes under `[systems]`, a region or a state, its transitions and
actions included (`states.A: unknown key "on_entr"`). A top-level key is its
embedder's to check: `resource.entryKeys` for a scenario entry, `bot` for a graph.
`Machine.Vocabulary` lists a machine's entries, and `-schema` prints the
scenario's, a bot graph's and the behavior vocabulary under `vocabularies`. The
payload field a guard or `capture_vars` names resolves against its trigger's event,
and a `payload_vars` key against the decoded payload
([FSM §12](fsm-and-configuration.md#12-validation-rules-and-diagnostics)).

## 6. Data species

A behavior program defines a species: a `[prototype]` body and a state machine
over the game's verbs. A scenario lists up to `BehaviorProgramsMax` of them, each
compiled at load into a `machine.Graph` that `BehaviorSystem` steps for every
instance, over the scaffold every composite species shares. `wad/scenario/base/cave`
is the worked example: thirty-two raider types, eight to each stone art, each a
program over one macro of states.

### 6.1 Program shape

A program uses the fsm dialect's keys with the machine's additions: `duration_ms`,
`flags`, `probe`, `cues`, `suspend`, `signals`, `[[global]]`, a candidate list as
`target`, `fallback`, the `Timeout` and `AfterTick` triggers, and a `[prototype]`
table. The
scarab's lock, as the `cave` scenario's `RaiderStates` macro expands it with the
scarab's timings:

```toml
[states.Lock]
duration_ms = 1200
flags = ["Enraged", "ChargeLine", "Landing"]
probe = "ResolveTarget"
on_enter = [{ action = "StoreTarget" }, { action = "Telegraph", payload = { color = "cyan" } }]
on_update = [{ action = "Freeze" }]
on_exit = [{ action = "CancelTelegraph" }]
transitions = [{ trigger = "Timeout", target = [{ state = "Charge", guard = "LineOfSight", guard_args = { to = "stored" } }, "Teleport", "Brake"] }]
```

How the keys map onto the runtime:

- `trigger` is `Timeout`, `Tick` (a pre-tick edge) or `AfterTick` (a post-tick
  one). A `Timeout` takes no guard, as the runtime takes timeouts unguarded; its
  candidates carry the guards.
- `target` is a name or a candidate list, a candidate
  `{ state, guard, guard_args, duration_ms }`; `fallback` is `"hold"` or
  `{ retry_ms = n }`; an edge's `actions` are its `Do`.
- `flags` resolve against the vocabulary's flag table, `suspend` against its
  guards, and the `[[global]]` tables, each with its `from`, are the global edges
  in array order.
- State IDs follow sorted names, because a decoded table carries no order; edge
  order is array order.
- `on_update` is the state's tick: its sustained verbs, then the host's
  `Integrate`. `on_enter` is its effects, then the host's `Entered`, which drops
  the cell the probe resolved, so a probe serves the entry it guarded and no later
  one.
- A verb out of place (an effect in `on_update`, a sustained verb on an enter,
  exit, cue or edge) or an unknown name fails the compile naming program, place
  and key, every fault joined, and the builder's checks (§2.4) then apply.

### 6.2 Vocabulary

The registry is generic, `behavior.Vocabulary[C]`, and its generic methods
register a name with the struct its args decode into, strictly and once at load:
`Predicate[A]`, `Seeded[A]` (a guard whose build also takes its site, the
program's guards and probes numbered in load order), `Probe[A]`, `Effect[A]`,
`Named[A]` (an effect whose payload names a species or a style, which the
scenario's programs extend: the vocabulary is built before any program compiles,
so `Named`'s build gets the set's payload names, where `Effect` decodes without
them), `Sustained[A]`, `Emit` (an effect reading `event` and `origin` beside
`payload`), `Flag(name, bit)` and `Fitting(key, build)` (a `[prototype]` table of
the host's own, built once into what each spawn applies before its machine starts,
as the game's `mount` pushes its `EventMountRequest`), with the host's
`Integrate`, `Entered` and `Stalled` hooks. `Entries` lists them for `-schema`'s
`vocabularies.behavior`, and the bodies a prototype may name (kind `body`). The
game's verbs bind in `BehaviorVocabulary` (`internal/system/behavior.go`) to
`behaviorCtx`, refilled per instance:

- Predicates read the instance and the world: `TargetDistance`, `LineOfSight`,
  `HPFraction`, `Stunned`, `HasTarget`, `HitWall`, `AtEdge`, `Chance`, `Param` (the
  `Genotype` genes), with the kernel's `And`, `Or` and `Not`.
- Three read what the scenario decides, each Shared state every instance holds
  alike, since each steps its own copy of a program: `Status`, a row of the
  compared surface (`snapshot.SharedKey`, checked at load); `Var`, a variable of
  the scenario machine, which the scheduler lends through
  `Resources.Scenario` so no system reaches the machine; and `Signaled`, a bit of
  `BehaviorComponent.Signals`. The last is the compiler's own, added by
  `Vocabulary.Signals`: it numbers a program's declared `signals`, has the edge
  that reads one lower it as it commits, and keeps for each state the signals its
  edges take (`Set.Hears`).
- Probes read too, and leave their result in the context: `ResolveTarget`
  (`resolveBaseTarget`, the nearest cursor) and `FindLanding`
  (`FindFreeAreaInside` over the footprint). A verb's `to` (`aim`) reads the live
  target, or with `stored` the cell `StoreTarget` kept, so a lock's charge or
  teleport goes to the cell it stored, as the raiders in `cave` do, or with `post`
  the cell the header spawned on (`BehaviorComponent.PostX`, `PostY`), which
  armada's ships hold and fly back to.
- Effects run on an enter, an exit, a cue or an edge: `StoreTarget`, `Waypoint`
  (a cell at fractions of the map, `x` mirrored for a body posted left of the
  middle, `behaviorCtx.mirrored`), `ZeroVelocity`, `Teleport`, `Telegraph` and `CancelTelegraph` (the splash
  request pair), `Lightning` (the cursor it strikes takes the contact damage),
  `Materialize` (a `swarm`, `nugget`, `omen` or program's materialize that lands nothing),
  `SpawnSpecies` (any Shared species, a program's among them, by its land request),
  `Leave` (it marks the context, and the host ends the instance as the step
  returns, a hook being no place to stop the machine it runs in) and `EmitEvent`,
  whose `origin` counts its payload's cell from the map, as a region's, or from
  the body's own cell, the one it stored or its post (`emitFrom`), each by the
  move a region's origin makes (`std.MoveCell`).
- Sustained verbs run in a tick: `Home`, `ChargeToStored`, `Orbit` (the velocity
  round a cell, read off where the body stands each tick, so it keeps no phase),
  `Flee` (asks navigation for a way from the cursors each tick it runs and steers
  at the point navigation answered the tick before,
  [Navigation §12](navigation-design.md#12-the-flee)), `Roam` (asks alike for a way
  to a far cell, and with `keep` asks without steering, so a state that chases keeps
  the goal it walks on to after), `Drone` (asks each tick for its sound held from
  the body's cell, `EventDroneRequest`, which moves nothing),
  `Drag` (linear drag per second, so it holds at any tick rate) and `Freeze` (no
  move this tick), each
  over the in-place helpers of `lixenwraith/vmath/physics` the code species use
  ([generic kinetic §8](generic-kinetic.md#8-feasible-pseudo-system-design)).
- `Integrate` ends every tick unless `Freeze` ran: `IntegrateWithBounce` over
  the footprint with the prototype's restitution, recording `HitWall` and the
  bounce rows; the members follow, and moving sweeps nothing.

Each verb fixes its own event routing, so an author never names a domain:
presentation is local, a shared request shared, and cursor damage local behind
`SimulatesLocally`; `EmitEvent` takes only Shared or Local classes. Contacts
(`strikeContacts` with the prototype's damage), lifecycle and spawning stay in the
system's scaffold (§6.4), not in the vocabulary.

### 6.3 Delivery and compilation

- **Programs are scenario files.** The entry lists them
  (`[behaviors] scarab = { file = "behavior/strata/scarab.toml" }`) or holds one inline.
  `includeTables` (`internal/fsm/file_loader.go`) reads, parses and expands each
  file against the entry's macros through `readExpanded`, the step region files
  share, records it in `visited` and replaces the `{ file }` table; anything else
  under `behaviors` fails naming it. `ScenarioFiles` therefore lists programs, so
  `resource.ReadScenario` carries, digests and transfers them with no mechanism of
  their own. `validScenarioName` admits the subdirectory, `resource.entryKeys`
  admits `behaviors`, `loot`, `drops` and `maps`, `Scenario.Behaviors()` returns the
  programs by name and `Scenario.Loot()` the entry's loot kinds, drop tables and
  maps, a map's file read as a program's is ([FSM reference: Maps](fsm-reference.md#maps)).
  `Machine.LoadScenarioFromMap` takes no part: a top-level key is its embedder's.
- **Compiled once per run.** `App.readScenario` compiles the programs and the
  loot (`system.CompileBehaviors`, against `system.BehaviorVocabulary()`) right after
  `resource.LoadScenario`, so a bad program fails as a bad scenario does, before
  any service starts, and before the scenario machine loads, whose species names
  resolve against the prototypes and whose loot names against the kinds. `initWorld`
  puts the prototypes in `world.Resources.Behaviors` and the loot in
  `world.Resources.Loot` before the systems are built, so loot, soft collision and
  `NewMetaSystem` size their data rows and the renderers read glyphs. The compiled graphs go to
  `system.NewBehaviorSystem(world, set)`, which the app adds beside `MetaSystem`
  (`manifest.ContextSystems`), because the generator's constructors take only a
  world.
- **`-check` compiles every program.** `resource.ValidateScenario` runs the same
  compile, then the machine load, so an unknown name or a bad argument fails
  validation, not play, and a
  mid-run scenario change refuses a bad program before anything is torn down.
  `-check` prints `behaviors ok: <n> (<names>)`, and `loot ok`, `drops ok` and
  `maps ok` the same way.

### 6.4 Beyond the machine

A data species needs a body before its behavior matters, and the machine is the
smaller part of it.

- **Prototype** (`component.BehaviorPrototype`, plain data in
  `Resources.Behaviors`). Footprint (at most `BehaviorFootprintMax` cells each
  way) and header offset, hit points, the combat row its own starts from (`swarm`
  or `quasar`, the unit composites whose damage lands on their header) with each
  attack family's damage, status and knockback its `[prototype.attacks]` names, its
  materialize style (the swarm's, with the color and timings its
  `[prototype.materialize]` names, its entrance's and named by the program), its physics
  (a homing profile and a restitution, `profile.BehaviorHoming` and
  `parameter.BehaviorRestitution`, with each key of the program's
  `[prototype.physics]` replacing its value), its mass in soft collision,
  knockback and the wind, the drop table
  its kills roll (the scenario's or a code species',
  [FSM reference: Loot](fsm-reference.md#loot)), contact damage, lifetime, its
  entrance (§4.4), its look and the pattern period. A mount of its own
  (`[prototype.mount]`) is no part of the prototype's data: its spawn asks the mount
  system for it (§6.2).
  The look (`component.Look`) is the frames cell by cell, each cell a glyph and
  entries of the prototype's fg and bg palettes with its attributes, plus the
  color of a glyph without an entry, an optional console pair and the body, if any,
  truecolor renders in place of the frames (`Look.Body`);
  `visual.CompileLook` builds it from the authored rows, the eye's types' art
  included.
- **Species IDs.** `component.SpeciesType` keeps its code enum, ending at
  `SpeciesCount`; `SpeciesDataFirst = SpeciesCount` and
  `SpeciesMax = SpeciesCount + parameter.BehaviorProgramsMax` bound the data
  range. Programs take `SpeciesDataFirst + i` in sorted-name order, and their
  styles `SpawnTypeDataFirst + i` alike; a scenario with more fails to compile. A scenario's guard names a species
  (`PayloadSpeciesIn`): the FSM bridge resolves it at load against
  `SpeciesNames` and the compiled prototypes, so a new program moves no guard. A name is `[a-z][a-z0-9_]*` of at most
  `BehaviorNameMax` bytes, neither a code species' or a materialize style's name
  nor `total` or `uncredited`, because it keys `kills.<name>` and
  `behavior.<name>.*` and names its style.
- **Species tables.** Every table indexed by `SpeciesType` is `[SpeciesMax]`, so a
  data ID never indexes out of range: `profile.Contact`, `profile.SoftKraken`,
  the loot system's resolved drop tables, the soft-collision matrices and caches,
  and `MetaSystem`'s kill counters and capture. A data species' package-level rows
  stay zero, and its values come from its prototype at the reader: the behavior
  system passes the contact damage, loot rolls the table its `drops` names on that
  table's pity, the health bar measures the prototype, and soft collision
  builds data rows in `Init` for a prototype with mass (to and from swarm, quasar
  and every other data species; storm, pylon and kraken push it one way), so every
  code pair keeps its rule. The range checks in `meta.go`, `genetic.go` and
  `loot.go` read `>= SpeciesMax`.
- **Composite routing.** A data species' header carries `component.BehaviorData`;
  the behavior system handles `EventCompositeIntegrityBreach` for it, ending the
  instance silently, and the composite system destroys a head left with no members
  unless its hit points are spent (`CompositeSystem.destroyHead`), as for any
  composite.
- **Events.** A scenario emits `EventBehaviorSpawnRequest{program, x, y, edge,
  inset}` (bus, and barrier-bound, since a crossed one allocates shared identity),
  `EventBehaviorCancelRequest{program}` (shared, as every species' cancel; an empty
  program cancels every data species), `EventBehaviorSignalRequest{program, signal,
  count}` (shared: it raises the signal on `count` of the instances whose state
  takes it, ranked by a draw from the tick and each entity, so the choice is the
  same in any store order, D-8; a payload's `signal` resolves at load among its
  `program`'s, `event.PayloadNames`) and `EventMapLayRequest{map, x, y}` (shared:
  each instance the map's legend names stands as its own spawn request would stand
  it, in row order). A program or a map no entry defines fails the authored
  payload's load (`event.Programmed`, `event.PayloadNames`); one arriving otherwise
  is counted (`behavior.unknown_program_rejects`) and dropped. A spawn is immediate
  unless the prototype names an entrance (§4.4), its footprint searched over the
  whole map, since a scenario names a cell blind to the walls; an edge is resolved
  to its cell on each instance from the grid (`BehaviorSpawnRequestPayload.Cell`).
  A scenario registers a data species with genetics through
  `EventGeneticRegisterSpecies` and its ID; the genes land in the `Genotype`
  component, sampled once the spawn has its place, where `Param` reads them.
- **Telemetry.** `behavior.*`, and per program `behavior.<program>.count`, a
  `behavior.<program>.state.<State>` for each of its states, `.left` (its own
  `Leave`s), `.transition_stalls` and the lifecycle rows
  (`newLifecycleTelemetry`), bind in `NewBehaviorSystem`, `kills.<program>` in
  `NewMetaSystem`, all before `Freeze` ([telemetry](telemetry-reference.md)). A
  spawn or an entrance counts at once rather than at the next step, since an
  entrance lands its instance after the step and a region reads the count. A
  stall is a transition none of whose candidates commits, counted once as it
  retries and each step it holds: the compiler gives every program's graph an
  observer that calls the host's `Stalled` hook on `CauseRetry` and `CauseHold`.
- **Renderer.** `BehaviorRenderer` (`renderer/behavior.go`,
  `render.PriorityBehavior` after `PrioritySwarm`) draws each header's members
  from the look's frame at `PatternIndex`, each cell its background and its glyph
  in its palette entry, else the look's color; the hit flash, then enraged, tints
  every glyph. A look that names a body truecolor renders as that body instead
  (`bodyPainter`, `renderer/body.go`, [Rendering §7](rendering.md#7-layer-inventory)).
  A 256-color host draws a look with a console pair in that pair and
  shows a hit by reversing the glyph. `lookPainter` draws the eye's cells too, so
  the two cannot drift. The hit-flash pulse is `hitFlashColor`, one function for
  every species renderer.
- **Generic species system.** `BehaviorSystem` runs every data species: hit
  points, lifetime, the pattern cycle (held by a stun), `Step`, the flags written
  back (`Enraged` to `Combat.IsEnraged`; `Shielded` to a refreshed ward and
  `BehaviorComponent.Shielded`, which `CombatSystem.unmovable` reads as it reads
  the quasar's shield; `TeleportLine` to `BehaviorComponent.TeleportLine`, which
  `TeleportLineRenderer` reads to draw the teleport line to the stored cell;
  `ChargeLine` to `BehaviorComponent.ChargeLine`, which `ChargeLineRenderer` reads
  to pulse the charge line toward it; and `Landing` to
  `BehaviorComponent.Landing`, which `LandingRenderer` reads to blink the landing
  marker there; and `Armed`, for a program flagging any state with it, to the
  body's mount as `MountArmed` and `Mount.Armed`, false while suspended, so the
  mount the spawn asked for fires in those states alone), then, unless suspended,
  gold breaking and contacts. `terminate` runs the state's exit (`Stop`) before the
  composite goes. It owns one manifest component, `Behavior` {program index,
  instance, pattern frame and accumulator, stored target, post, raised signals, the
  gateway that sent it and its wave mark, `Shielded`, `TeleportLine`, `ChargeLine`,
  `Landing`}.
- **Engine split.** This is how the engine takes species it was not built with: a
  data species adds a program and a prototype, not a component, a system or a mask
  bit.

### 6.5 A program's look

A program draws itself from its prototype's look, plain data the renderers read, so
a new species needs no renderer of its own and no code. The keys are in the
[FSM reference](fsm-reference.md#behavior-programs); `cave`'s thirty-two raiders
(`wad/scenario/base/cave/behavior/<art>/*.toml`) are the shipped examples, each
its look under its tier's macro. To define one:

- **Frames.** `frames` holds a table per frame whose `glyphs` are `height` strings
  of `width` cells; a space draws nothing and the map shows through. Two frames or
  more cycle every `pattern_ms`, held while a stun holds. Draw the silhouette in
  glyphs, not in color: a host that has few colors still shows the shape.
- **Glyphs.** Each is ASCII or one every text console font carries (`consoleGlyphs`
  in `renderer/color256_test.go`): the single, double and mixed box drawing, `█░▒`,
  `■▲▶▼◀♦`, the arrows `←↑→↓` and `·×÷°±•‼≈≡≤≥`. A console draws any other as `#` or
  a replacement mark, so half and quadrant blocks (`▀▄▌▐▘`) are out. A frame's
  `glyphs256` rows are what a 256-color host draws in place of its `glyphs`, ASCII
  for a console with no UTF-8, as the runners'. The desktop window and Android draw
  from the terminal module's font atlas (`atlas.Hack()`), which must hold every
  glyph too. `TestConsoleGlyphsAreInEveryConsoleFont` and
  `TestTheFontAtlasCoversEveryGlyphTheCodeDraws` read every shipped scenario's TOML,
  so a glyph outside either set fails CI; `-check` does not test the glyph sets, so
  a scenario kept outside the repository is its author's to check.
- **Color.** `fg` and `bg` are palettes of up to 16 colors. A frame's `fg` and
  `bg` rows give each cell a palette entry as a hex digit, a space meaning the
  look's `color` or no background, and `attr` gives a cell bold or dim. Color the
  parts (shell, eyes, legs) rather than each cell, as the raiders do.
- **Console pair.** `fg256` and `bg256` are the pair a 256-color host draws the
  whole look in, every glyph in the one and every background in the other, a hit
  reversing the glyph; without them the host takes each palette entry's nearest
  color, which a text console's sixteen can merge into the background. Pick the
  pair from the console's own entries, the glyph bright (8-15) over a background
  of 0-7, which is all a Linux console's backgrounds take; such an entry passes
  through unchanged ([rendering §6](rendering.md#6-finalization-and-color-modes)).
- **Body.** `body` names a row of `visual.BodyLooks`, which truecolor renders in place
  of the frames, and a console never. `craft`, the runners', is a hull flying nose
  first over a glow with a wake behind it, sized by the footprint's shorter side. Its
  colors are the palettes' first entries, fg the light on its hull, its glyph, its core
  and the light it sheds, bg the hull in shade, and its glyph the one the frame shown
  holds at its middle. A kill still scatters the frame's `glyphs`, so the runners' are
  shards about the letter. Another body is a row of that table.
- **State.** The look does not follow the machine's state: the hit flash, then
  `Enraged`, tints every glyph, or a body's hull, `ChargeLine` pulses the charge line
  and `TeleportLine` draws the teleport line to the stored cell, `Landing` blinks the
  landing marker
  where the body lands on it, and `Telegraph` raises the splash
  countdown beside the body. A look per state
  would be a feature of its own.
- **Checking it.** `-check` compiles the look with its program
  (`visual.CompileLook`: palette sizes, rows and cells against the footprint,
  palette digits and attributes). Then play it: `bin/vif -s <scenario>` in tmux,
  captured with color (`capture-pane -e`) under a 256-color `TERM` and under
  `TERM=linux`, and in the desktop window with `-g`.

## 7. Determinism and identity

A machine adds no source of divergence and no identity of its own.

- **Plain integers.** `gen-manifest` lays a nested `machine.Instance[S]` out field
  by field through `go/types`, three columns of its component's capture, and
  snapshot equality compares it as any field. A component type must not implement
  a marshaler (`internal/gen-manifest` refuses `MarshalJSON` and `MarshalText`).
- **Relative timers.** No component holds an absolute instant (D-19). An
  instance's `Elapsed` is relative, which is also what lets a suspension freeze it.
- **Random draws.** A conditional per-entity draw seeds from (tick, entity)
  through `vmath.MixChain` (D-8), as mount spread and soft collision do, so a
  guard's short-circuit or a predicted death moves no stream. `Chance` mixes
  `BehaviorSystem.chanceRoot` (derived from the shared domain root at `Init`,
  carried by `SaveLocal`) with the tick, the entity and its site, and holds a rate
  against the step's share of its mean wait in integers; the blue circle
  draws its landing's direction before it searches.
- **Order.** Edges run in declaration or array order, no map is iterated at run
  time, and programs are sorted by name before IDs are assigned. Verbs are native
  code under the existing float discipline, so nothing is interpreted.
- **Event domains.** Authors never name a domain: `manifest/fsm_bridge.go` routes
  a scenario's emit by class (Local to `PushLocal`, every other to `PushEvent`), a
  species effect crosses by `PushCrossing` behind `SimulatesLocally`, and each
  behavior verb binds its own routing (§6.2).
- **Identity.** `manifest.Fingerprint` hashes `definition.go` (each component's
  fields, types and domain; each system's name, domain, snapshot, requires and
  optional), not code, so a code graph rides on nothing. A program is a scenario
  file: it enters `ScenarioDigest`, travels with the scenario to a joiner and
  keeps to its bounds (`ScenarioMaxFiles`, `ScenarioMaxBytes`), so programs need
  no identity field, and the digest covers the names that fix their IDs.
- **Versions.** A change to a machine's component changes the columnar capture and
  bumps `snapshot.Schema`; a change to an event's payload bumps
  `event.JournalSchema`; a change to what `-schema` prints bumps
  `manifest.SchemaVersion`; the fingerprint moves only with `definition.go`.
- **Component mask.** The entity mask is `engine.Mask`, 256 bits
  ([ECS §2](ecs-and-events.md#2-entities-and-typed-stores)), so the manifest holds
  at most 255 components, and one more stops the generator. Data species spend no
  bit: all of them share `Behavior`, the program index inside.

## 8. Verification

Each rule above has a test named for it, beside its code:

- `pkg/machine`: each validation fault by its message, a step running its phases
  in order, a cue on a tick boundary firing once. `FuzzStep` steps a graph with
  guards, probes, suspension, dt and respawns drawn from a PCG seeded by its input
  and checks the step's invariants from inside the hooks that see them;
  `go test ./pkg/machine -run '^$' -fuzz FuzzStep -fuzztime 60s` runs it.
- `internal/system`: `quasar_test.go`, `swarm_stall_test.go`,
  `storm_attack_test.go`, `fuse_test.go` and `behavior_test.go` hold §4's and
  §6.4's rules. `aboutToExpire`, generic over the state type, starts an entry one
  nanosecond before it expires. A test there stepping `BehaviorSystem.Update` by
  hand has no composite system and no scheduler: an instance a step ended stands
  until the test delivers its `EventCompositeDestroyRequest`, so further steps end
  it again, and `Chance` repeats one roll unless the test advances the tick
  (`GameState.IncrementGameTicks`).
- `internal/behavior`: IDs by sorted name, a compiled program stepping as its
  states say, a compile error naming program, place and key, the name rules, the
  vocabulary's entries. `internal/resource`: a program as a scenario file, and
  `-check`. `internal/render/renderer`: the muzzle flash, a data species' frame
  and the state overlay.

Cost: `BenchmarkQuasarUpdate` (`internal/system`) times `QuasarSystem.Update`
alone, and `BenchmarkQuasars` (`internal/app`) the whole tick, each over a range of
quasar counts with a cursor crossing between corners, so the far quasars charge,
zap and come home. Compare builds with `benchstat` over alternating rounds, and
read the runtime's share from a CPU profile of `Update` (`Step` and its callees).
A step allocates nothing of its own; a machine's allocations are its hooks'
events.

Sessions: a change to a machine's species changes a shared system's state, so it
runs the divergence harness, which fights over its four shapes, before and after
([netcode design §3.5](netcode-design.md#35-the-divergence-harness)) and reads the
late counts, which are robust, over pages repaired, which are chaotic:

```
VIF_DIVERGENCE=1 go test ./internal/app -run TestADivergenceOverAShapedLinkNamesItsRows -v
```

A timing change that moves the storm's three-body orbit plays a seed as another
seed would, so compare distributions over many seeds rather than one fight's
counts.

Manual checks: tests and the harness do not see what a player sees, so the
implementer of a change to a machine runs its check on the built binary, in a
terminal or as a headless probe, before the PR is marked ready, and the PR body
says what was seen. `make dev`, then `bin/vif` (the checkout's `wad/` resolves
beside `bin/`); `:god` to survive, `:n <scenario>` to switch scenario,
`:emit <EventName> { payload }` to raise an event, `:log on` and
`:log stat <ticks>` for the status registry in the log; headless,
`bin/vif -script <file.toml> -seed <n>`, with `-watch` to see it. In tmux, pane
captures, one a tick, read the frames. Per species:

- Quasar: `:emit EventQuasarSpawnRequest { x = 40, y = 15 }`. It homes while the
  cursor is inside its circle; leaving it starts the cyan splash, then the
  lightning and the shield; coming back drops both; a pulse stun during the splash
  cancels it.
- Swarm: `a` to stop weapon auto-fire, `:emit EventSwarmSpawnRequest { x = 40, y = 15 }`.
  It chases, stops, its charge line pulses twice, and it charges onto the
  cursor's cell; behind a column of walls the lock ends in the teleport through
  it. A stun as the line shows ends the attack: the swarm stands for the
  stun, then chases from rest.
- Storm: `:emit EventStormSpawnRequest` with `:log stat 1`. The per-tick status
  log counts each color's attack frames and `mount.fired`, and captures show the
  blue's materialize and the swarm on its footprint the tick the materialize goes. A disruptor
  alone (`:energy 100000000`, `EventWeaponRemoveRequest` for each weapon, `rod`
  to `gun`, `EventWeaponAddRequest { entity = 1, weapon = "disruptor" }`, `a`)
  stuns the circles in a series, and a stunned burst holds and resumes.
- Fusions: two enraged drains fly in as cyan spirits, and their swarm lands as
  the spirits arrive, with no materialize. `:emit EventFuseRequest { sources =
  [{ species = "drain" }], target = "quasar", effect = "materialize" }` lands its
  quasar the tick its materialize's last cells go.
- Data species: `:n cave`, with `:god` to outlast the raid. A raider
  materializes at the right edge every two seconds while fewer than three fly or
  materialize, lands as its half-second materialize ends, chases, locks red
  under the cyan countdown, and charges the cell it saw where its body clears the
  way, else teleports beside it; a disruptor stun drops it back to its chase;
  `:emit EventBehaviorCancelRequest { program = "scarab" }` removes the scarabs.
  `bin/vif -check -s wad/scenario/base/cave` prints
  `behaviors ok: 32 (bat, beetle, chomper, … wraith)`, `loot ok: 1 (upgrade)` and
  `drops ok: 2 (kraken, raider)`. A look shows best in tmux
  pane captures with color, on a 256-color `TERM` and on `TERM=linux`;
  `go run ./sandbox/raider -s wad/scenario/base/cave` lays every type out by cave over
  its rock.

## 9. Alternatives and prior art

The shapes adopted, with their precedents, then the alternatives weighed and why
each was not taken.

- **A state table with native actions**, adopted. Doom's `info.c` gives each mobj a
  state table whose rows hold a sprite, tics, a native action and the next state;
  DeHackEd and later DECORATE made the table data while the actions stayed native.
  A code graph is that table with typed hooks, and a behavior program its data form
  over a fixed native vocabulary.
- **A shared graph with per-entity instances**, adopted. Overwatch's Statescript
  shares graph data and replicates per-entity instance state, and Unreal's
  StateTree is an immutable asset with per-entity instance data whose priority
  enter conditions select states, as ordered global edges and candidate chains do
  here.
- **Data composing a fixed native vocabulary**, adopted for data species.
  RimWorld's ThinkTrees, the StarCraft II data editor and Factorio's prototypes
  compose native verbs from data and need identical data on every peer, which
  `ScenarioDigest` gives a session.
- **Conventions on hand-rolled code**: per-species enums, bools and countdowns,
  their rules in comments. The invariants stay non-local (a fallible entry made
  safe by another function's checks, a stun branch relying on combat), and there
  is no data path.
- **State as a function value**, Quake's `think` and `nextthink`. A func value is
  neither comparable nor encodable, so it breaks capture and digest, and
  persisting one needs a name table, Quake's tax.
- **A bytecode VM with a blackboard.** It needs a verifier and every interpreted
  float operation under the conversion discipline, and a blackboard copied in goes
  stale mid-step; compare guards, `And`, `Or`, `Not` and typed actions are enough,
  as the `td` scenario shows.
- **Behavior-tree or StateTree selection as the runtime.** Species attacks are
  timed cycles, and ordered global edges already give priority preemption; a
  selector would be a front-end over this runtime, not a runtime of its own.
- **A tag component per state.** Each state would cost a manifest edit, a store, a
  snapshot section, a mask bit and a fingerprint change, so states could not come
  from data.
- **A central `MachineSystem`.** It would break each species' order of lifecycle,
  step, physics and interactions, and need peer references to bind species
  vocabularies.
- **Per-entity `internal/fsm` instances.** That runtime is event-triggered and
  map-backed, with regions, variables and delayed actions; the dialect is shared,
  not the runtime.
- **Utility AI or GOAP.** Opaque tuning and tie-breaks whose determinism needs
  auditing, for attack cycles that need neither.
- **Machines injected through the manifest.** Construction is uniform and most
  systems have no machine; a graph is immutable per-species data, not a service.
- **Intent arrays as the step's output.** They allocate and go stale; hooks act
  through the context.
- **Programs in the build fingerprint.** The fingerprint is compile-time manifest
  identity, while programs are session data that `ScenarioDigest` covers.
- **Data species IDs above `SpeciesCount` without resizing the tables.** A data ID
  would index past every `[SpeciesCount]` table; the tables are `[SpeciesMax]`
  instead (§6.4).
- **Widening the component mask for data species.** They share one component, so
  they spend no bit (§7).
