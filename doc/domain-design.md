# Multi-instance domain model — vif

This document describes the multiplayer domain model as implemented. Rules D-1
through D-24 define simulation ownership, transport, correction, admission, and
authority continuity. The operational overview is in [Multiplayer](multi-player.md);
planned work is in [todo](todo.md#multiplayer).

Terminology is deliberately orthogonal:

- a **network peer** is a transport endpoint;
- the **game host** is the current Shared-domain authority and coordinator;
- a **game guest** predicts the Shared world and adopts corrections;
- a **relay** forwards and retains authoritative content without authoring it;
- **Shared** and **Player** describe simulation ownership, not network role;
- the **authority term** identifies the generation under which authoritative
  content was produced.

Peer 1 opened the session; it is not permanently synonymous with the authority.
A successful handoff increments the term and moves authorship without changing
participant IDs, roster slots, or entity domains. In this document, `epoch` means
one source's closed tick of crossing production.

## 1. Domains and identity

Every `World` has two domains:

- **Shared** is authoritative on the host and predicted on guests. It contains
  shared species, cursors, gold, walls, towers, gateways, map state, simulation
  time, and the shared FSM.
- **Player** belongs to the local participant. It contains corpus glyphs, drains,
  nuggets, weapon shots, loot, and presentation effects. It is never
  reconstructed on another instance.

`core.Entity` is `[domain:8][id:56]`. Each domain has its own allocator counter;
zero is invalid in both. A cursor's roster slot lives in `CursorComponent` and is
not encoded in the domain tag.

A peer and a cursor are separate things. Every admitted peer holds a participant
identity ([Multi-player](multi-player.md) §1), a roster entry and the authority
term it follows; a roster slot binds it to a cursor. The coordinator of a dedicated
host holds `parameter.NoPlayerSlot`: it authors the Shared world and puts nobody on
the map. It is the only roster entry allowed no cursor, and anything that counts
participants, `parameter.MaxPlayers` included, counts cursors, not roster entries.
A run that only watches a session
([Multi-player §5.8](multi-player.md#58-watching-a-session)) is no peer. It holds
no identity, roster entry or cursor and lays no glyph or nugget of its own, so its
screen is the Shared domain with the session-wide effects every instance raises
for it (D-6); no player's domain is rebuilt there (D-2). A host may show it a copy
of one its own process simulates, the spectate domain: rows for the eye, written
whole each tick, which no Shared outcome reads.

## 2. Domain rules

### D-1 — Reads follow ownership

A player-domain system may read Shared state. A shared-domain system reads Shared
state only, except for the narrow geometry and owner-authored seams named by D-12
and D-13. Cross-domain access is declared and checked rather than inferred from a
filename or call stack.

### D-2 — One instance simulates each player

Only the instance that owns a cursor simulates that cursor's weapons, projectiles,
drains, nuggets, and player effects. `World.SimulatesLocally` and
`World.ResolveOwnedCursor` are the admission gates. Remote Player-domain state
does not exist locally.

Bots use the same owner boundary: watching or replaying a bot presents that
instance's private effects. A short lightning zap survives its first driven tick
so the next frame can display it. A spectator of the player domain is shown them as
a copy its feed carries from that instance
([Multi-player §5.8](multi-player.md#58-watching-a-session)); it simulates none.

The same rule admits owner-authored cursor writes: grants and per-tick aging do
not update a cursor this instance does not simulate.

A Player-domain mechanic that reads the whole roster (`ClosestCursor`,
`CheckCursorOverlaps`, navigation's group 0) meets other participants' cursors, which
never see it: `strikeCursor`'s owner gate stops the damage but not a knockback, a
death or the crossing either pays. A drain locks on its own cursor and meets no other
(`DrainSystem.handleDrainInteractions`).

### D-3 — Cross the smallest shared outcome

When a player mechanic affects Shared state, it emits the smallest artifact that
fully determines the shared outcome. A crossing applies at one agreed tick, a
playout lead after its production, on its producer as everywhere else; the D-18
prediction answers the keystroke in the meantime. The host applies requests in its
own order; its next correction is canonical. An artifact that instead decides what
the world *is* is barrier-bound: it also closes the capture fence at production and
never enters the replay suffix (D-9).

| Effect | Crossing artifact |
|---|---|
| Direct player hit on a shared target | one combat request per target |
| Missile, dust, disruptor or loot-blast area effect | immutable center/radius/attack geometry |
| Fusion of a participant's drains | the species and header cell its materialize or spirit lands and the cursor whose drains fused, from the causal participant |
| Shared gold member typed | header, member, and typist cursor |
| Gold members under a cursor's shield, ember or cell, each tick | header, cursor, member set and the work each takes |
| Drain breaking a gold member | the member's death |
| Jump to the live gold sequence | cursor |
| Dying drain donation | target and heal amount |
| Personal drain death affecting shared progression | owner cursor |
| Motion, typing or nugget cursor advance | cursor and absolute destination cell |
| Pointer placement | cursor and the newest cell the pointer named before the next tick or input |
| Owned shield, ray or boost blade or sweep striking shared species | target/member set and owner cursor |
| Cursor entering or leaving combined defeat state | cursor and state |
| Ember burning its cursor's heat out | cursor |
| Scenario-captured key pressed or its button released | cursor, key, and key or pointer source |
| A transition a local event triggers, asked of the authority (D-20) | region, owning state, transition index, trigger and captured variables |

Effects on Player targets do not cross. Shared follow-up events derived from a
crossing do not cross again (D-5). An instance applies from a peer only a type a
producer sends, tagged as its producer tags it, from one who may author it and naming
what that producer names (`crossingRules`, `event.Crosses`): an event every instance derives, as a
species' end, is refused when it comes over the wire.

"Fully determines" includes the values a receiver cannot re-derive. A crossing
that misses the lead is applied late by the authority, and a projection re-applies
one at its own tick over a world the capture describes, so anything drawn from a
shared RNG stream at apply time would be assigned to a different artifact on each
instance — a combat knockback in another direction, not a rounding difference. A
crossing therefore carries its own identity, `event.CrossingID`: the producing
participant and that source's wire sequence, stamped by the crossing path before
the frame is encoded, so the producer's own copy and every peer's hold one. A value
of this kind is seeded from that identity and the stream is left alone.

Identity descends with the derivation. A re-derived event uses the stream only when
every instance produces it at the same tick, and an event derived from a crossing is
not that, for the same two reasons: it inherits the root's identity. A combat chain
and an explosion's per-composite hits are both that shape. An event with no
crossing above it has no identity and uses the stream, correctly.

The same lateness decides the *effect*, not only the value. Two crossings on one
target can apply in opposite orders on two instances when one of them was late, so
an effect that latches or overwrites keeps a different one on each. A shared
outcome several crossings may reach must therefore compose the same way whichever
order it saw them in: a budget per producer rather than one window per target, and
an accumulation rather than a replacement for the ones that join it. Combat's
damage window is of that shape. Its knockback window is not: it covers every
attacker, so the knockback an instance applies first holds it and the next
correction repairs a difference.

`barrierBound` names the set: arrival, departure and full reset, which create or
destroy shared identity; the swarm, quasar and behavior spawn requests and the
species land request, which allocate it; a drain's defeat and a cursor's defeat
state, which advance the progression a region gates its spawns on or rebuild the
map; and the hold, the rate and the restart of every Wraith's wait, which take
effect from one tick on every participant (multi-player.md §3.6, §5.4).

### D-4 — Wire payloads name Shared entities only

A replicated payload may name Shared entities. Player emitters are reduced to
values such as cell, velocity, radius, amount, and owner cursor. Local payloads may
name Player entities.

The same restriction applies inside a capture: a component on a Shared entity may
not hold a Player-domain entity handle. Store-derived local indexes are used where
runtime effects need such handles.

### D-5 — Derived events are not transported

An event produced deterministically from a replicated event is re-derived on every
instance and must not be sent. For example, explosion geometry crosses;
per-target combat requests derived from that geometry do not.

### D-6 — Presentation and personal effects are Player-domain

Lightning, flash, fadeout, splash, motion markers, explosion smoke, a Kraken's
burn, a Devourer's recede, a maze's fade-in, visions, a cursor's pulses, particles (dust, decay and blossom),
orbs, bullets, missiles, and loot are Player-domain; a materialize takes its
requester's domain (§3). Encounter map setups that clear explicitly preserve loot; run resets clear it. Shared
corrections retain each receiver's drops and ownership, and loot revalidates its
bounds and walls after an install. Collected weapon charges travel through the
existing owner-state sync (D-13). These effects may depend on local view state and
must not decide a Shared outcome.

An effect keyed to a Shared entity retires with it. An install writes the world
rather than replaying the lifecycle that ends such effects, so the owner's absence
is the signal its own system acts on; an effect with no lifetime of its own and no
owner left would otherwise draw for the rest of the session. The converse holds
for an effect the entity's spawn raises: an install brings the entity without the
spawn, so the system carrying it raises the effect again. A gold sequence an
install brings gets its countdown splash for the time it has left, and an install
that replaces a sequence's header cancels the old header's countdown, since the
install may have given that id to another composite. An effect a death raises
ends the other way: a dead Kraken's burn ends when its Kraken stands again, and a
dead Devourer's recede when its Devourer does.

Player-domain does not mean that only one participant sees an effect. A shared FSM
may raise a local effect on every instance. Effects intended for one participant
carry a cursor scope; entity zero means session-wide, while a non-zero cursor is
admitted only by the instance that simulates it.

A weapon mounted on a Shared host follows the same boundary; storm's red circle is
one, a turret the storm arms for each burst. The mount's aim is Shared state
refreshed every tick from Shared positions, and every instance derives its own
Player-domain shots and muzzle from that common aim, so a correction repairs
direction without putting Player-domain identity on the wire. A mount's pulse is
Shared instead, an entity riding its host that every instance advances alike, since
it lasts and holds with its host: a stun holds the storm's green attack and its
pulse together, and a joiner sees one mid-strike. A hit on a cursor is applied by
that cursor's owner alone; equal-distance aims use roster order.

### D-7 — Domain is explicit ambient context

`World.WithDomain`, `PushEventDomain`, `PushLocal`, and `PushCrossing` stamp the
producer or target domain, and generic systems resolve the request or target domain
at runtime. The declared profile names the producer: a player-profile system's
Update and handlers push as this participant's own (`GameEvent.Own`), a Bus request
there taking the player tag `PushCrossing` gives; a shared or dual profile adds none.

That producer scope opens only around a player-profile system's code, in the world's
update loop and the scheduler: a test calling that system's `Update` or `HandleEvent`
directly pushes nothing as its own, so a crossing it expects needs
`EventQueue.SetOwn(true)` around the call, or the real loop
(`TestAPushCrossesByItsProducersDomain`).

### D-8 — RNG streams are domain-separated and restorable

`RandResource.Stream(domain, label)` derives from `(session root, domain, label)`.
A dual system chooses the stream from the target domain; a Player-only system uses
its Player stream. Simulation never seeds from wall time.

Every issued stream is inventoried by `RandResource`. A capture stores the Shared
streams' generator positions, not merely their seeds: restoring a seed restarts a
sequence, restoring a position continues it. Player streams stay out of it. They
are drawn by mechanics only their own participant simulates (D-2), so a capture
carrying one installs the sender's position over every receiver's — an authority
that spawns no nuggets of its own pins each guest's nugget glyph and cell to
wherever its own stream last sat. `SaveStreams`/`LoadStreams` take the domain and
refuse a state naming another.

The environment is a deliberate dual-domain exception with one Shared stream.
An active wind draws force and direction exactly once per tick before iterating
entities, so different local drain populations cannot move the Shared RNG. Glyph
drift draws nothing: its per-level phases advance by tick delta alone, so every
instance steps its own Player glyphs on the same ticks, and each instance's glyph
system stamps its own text as scenery from the drift's published flag.

A Shared stream orders draws by tick, so only work every instance performs at the
same tick, in the same number, may take one. The count matters as much as the tick:
a stream that advanced a different number of steps on two instances hands every
later draw to the wrong work, permanently, because nothing between corrections
rewinds a sequence. Three shapes fail that test, and each has its own remedy:

- A **crossing**, and anything derived from one, is seeded from the artifact (D-3)
  rather than from a position the two reach a lead apart.
- A **conditional** draw whose count depends on the entities it concerns is seeded
  from the tick and that pair. Soft collision is the case: one swarm member the
  producer had already killed cost the two instances a different number of draws,
  and from that tick every shared impulse read a different point in one sequence.
  A mount's shot spread is seeded from the tick and its host for the same reason.
- A draw a **filter** stands in front of is moved ahead of the filter instead, so
  the count is the budget rather than the outcome. Spawn placement retries are that
  shape: they test live cursor cells and a wall set a correction repairs, and both
  differ across the lead.

### D-9 — Entity identity is domain-local and deterministic

`CreateEntity(domain)` uses one counter per domain. Shared entity creation order
must be identical wherever the same Shared world is represented. Creation and
destruction telemetry is tracked per domain; aggregate values are sums.

A crossing that allocates Shared identity, or advances the progression a region
gates its spawns on, is therefore barrier-bound (D-3): a producer applying it a
playout lead early would number the world differently from everyone else, and a
correction would be repairing identity rather than state.

### D-10 — Event class and event domain answer different questions

Each event type declares one class:

| Class | Meaning |
|---|---|
| `Shared` | emitted and consumed in Shared simulation; re-derived, not sent |
| `Bus` | may be a Player-originated request affecting Shared state |
| `Local` | never replicated |
| `Stamped` | class depends on the event's explicit domain tag |

`event.Replicated` answers whether two instances should hold the record.
`event.OnWire` answers whether another peer must receive it. The wire set is
narrower: sending a re-derived Shared event would apply it twice. A Bus or Stamped
push is on the wire when this participant's own simulation made it (D-7) at Shared
state, a Stamped one's tag naming the Shared target, whatever API or helper pushed
it: a drain's `EmitDeath` of a gold member crosses as a weapon's hit on a swarm
does. A Bus request a session layer tags player crosses as its producer said, a
shared or dual system's copy is re-derived, and a payload that reports itself
`Derived`, a combat chain follow-up, never crosses (D-5).

`World.PushLocal` stamps player in any scope, and the FSM bridge pushes every class
but local in the ambient domain, Shared during a region's actions. So a request a
region raises on every instance that changes Shared state is `[stamped]`, as
`EventFuseRequest` is: Shared from the region, player from a participant's own
producer's `PushLocal`; a `[local]` one may not reach Shared state.

`EventWindStart` and `EventWindCancel` are Shared events: a Shared FSM can
re-derive them on every instance, so sending them would apply the same wind
twice. Each instance applies the sampled wind to its own Player drains as well as
the predicted Shared species. A future player-originated wind trigger needs a
separate Bus artifact rather than changing these derived events into wire data.
`EventDriftStart` and `EventDriftCancel` follow the same rule, as do `EventCaveStart`,
`EventCaveStop`, `EventCavePace` and `EventCaveOpen`; every instance's walls emit
`EventCaveOpened` and `EventCaveEntered` on the same step.

### D-11 — The host is exact; guests converge

The host owns the canonical Shared event order, entity creation order, RNG
progress, and component values. A guest equals the most recently installed host
world plus its bounded local prediction suffix; it may differ between corrections
by design.

Shared entity identity and creation order stay exact. Component values are either
re-derived deterministically or owner-authored and transported, never both.

Correction containment judges an ordinary frame by its own source's fence in the
capture and a barrier-bound frame by the capture tick (§4.1).

### D-12 — Shared geometry may inspect both domains

A Shared system that claims cells—spawn footprint clearing, composite sweep, or
wall push-out—may enumerate both domains. Its Shared outcome depends only on the
cell set and protection masks; Player victims remain local effects. Emission is
split by domain so a Shared record never names a Player entity.

### D-13 — Owner-authored Shared values have one writer

A Shared cursor carries values written by exactly one instance rather than
re-derived: its energy, heat, shield, boost, weapon and combat stores, and the
`CursorViewComponent` and `PingComponent` presentation. For every cursor a
participant owns, the authority's included, those cells stay out of the manifest
hash, the correction magnitude and selective repair, and every one but the
presentation travels on the owner-state sync. The presentation is the exception
because nothing reads a remote cursor's copy — the renderers read the local
cursor's — so a mirror frozen at its creation value costs nothing. The two lists
are otherwise the same and have to stay so: a value on one and not the other is
either hashed and unrepairable, or repairable and silently overwritten. The sync is
committed like a crossing: the authority writes a guest's at its own next tick and
relays it with that tick, so every instance writes it at one tick. A receiver writes
only values in the range its owner's systems produce (`NetworkSystem.stateInRange`),
a shield's radius at most the map's diagonal: a sync holding one outside is dropped
whole and counted in `network.frames_dropped`, never clamped, so a bug or a hostile
peer shows in the stats.

`CursorComponent.PeerID` is set when the cursor is created, by the arrival
crossing or from the roster on a reset or a join, and is compared like any Shared
value. `Control` is re-derived on every instance from `PeerID` and the local
participant, and the hash reads it as zero.

Position is different: it is Shared and changes through
`EventCursorMoveRequest`. Protection is a deterministic creation constant.

A capture carries owner-authored values so a joiner can materialize remote
cursors. During an in-session correction, the receiver preserves the values for
cursors it authors and rebuilds control/roster binding from participant identity.
No shared-profile system computes a remote owner's values. A cursor that turns Wraith
leaves the last of them in a component of its own (`WraithStats`), which every instance
writes off its own mirror and a correction leaves alone as it does them.

A correction leaves those cells alone four ways: `applyShard`'s owner check, the
encoder's exclusion, the owner-authored cursor sets (`ownerAuthoredCursors`,
`liveOwnerAuthoredCursors`) and `RebindCursorRoster`'s restore. Each masks a mutation
of the others, so a test proving the rule turns them all off.

The sync runs every `NetworkSyncTicks`, so the authority's mirror of a guest's
cursor is that stale at worst and a correction can carry the stale copy to a third
participant. What bounds it is that an install leaves the sync sequence and its
cadence counter alone, so the owner's next sync still lands over whatever the
correction wrote.

### D-14 — Map bounds are Shared authority

`MapWidth` and `MapHeight` are Shared simulation state, carried in every capture
header. `CropOnResize` is not in the capture: it rides the join anchor with the
bounds, and only `EventMapSetup` and a reset write it, each applied alike on
every instance, so scripts may read it as agreed. The cell aspect rides the anchor
the same way, and a guest plays at the host's. Session admission installs all
four before the FSM boots. While `World.SessionShared()` is true, a terminal
resize changes only local viewport/camera state; it cannot crop the map or announce
a Shared cursor move. A scenario's `[map]` floor bounds every one of these writes
from below; it travels with the scenario, so every instance holds the same one.
A crop first moves what stands still on the map, then tags what the new bounds
leave outside: each `engine.Reflower` (an inert pylon's system, a magic square's, a
vision's) and a fixed cursor take the cell `ConfigResource.Standing` gives theirs, as
far from the edge whose third of the map it stood in, or from the middle, so a
layout laid from the map's anchors stands as a new game would lay it.

The session-shared latch survives lobby wait, disconnect, and journal replay. A
map script asking for `viewport_width`/`viewport_height` is asking for the extent it
draws on, so under the latch it reads the map instead of the terminal; `camera_*`
and `color_mode` have no shared counterpart and a script reading one is warned,
because it can choose a different FSM branch on different terminals.

A person's run that fixes its map with `-size` closes the same paths, the crop, the
reset and the map setup to the viewport, through a latch of its own
(`World.FixMap`), since the session's also engages the barrier:
`World.MapSizeLocal` answers for both ([Runtime §1](runtime.md#1-process-modes)),
so a new path that sizes a map from a screen asks it.

### D-15 — Classification is declared once

System domain profiles, required/optional dependencies, and snapshot participation
are declared in `internal/manifest/definition.go` and generated into runtime
tables. Initialization dependency order is distinct from per-tick system priority.
A `dual` profile means the system resolves domain per request or target; it does
not grant unrestricted cross-domain writes.

### D-16 — Shared triggers elect one causal player

A Shared trigger must not fan out into every participant's Player mechanic when
those mechanics would each cross one logical Shared result. The trigger selects a
causal cursor deterministically before any Player state is read, and only that
cursor's owner may emit the crossing. The elected cursor holds what it was elected to
land (`CursorComponent.Fusions`, set by every instance as the request applies, spent as
the landing does and lapsed a place's wait past its flight, `WraithTimeout`, longer than
any instance stands still on a live link). A landing names the cursor whose drains fused
and spends that one's election alone; one no sweep elected is refused, but a pair's swarm.

Personal causes remain distinct. Separate participant-owned drain collisions may
each produce their own swarm request, as fast as the cursor's drains can fuse and no
faster, a drain taken to stand again no sooner than its style's materialize
(`SpawnTypeDrain`), whose system takes in the ones it asked for alone: a pair's swarm that
lands puts its share of that on the cursor's `TimerCooldown`, a whole population's coming
to the whole of it, and one that would leave more there than that and a crossing's horizon
(`NetworkApplyHorizonTicks`, whose landings may apply in one tick) is refused
(`landsFusion`). `FuseSystem` settles each landing once, ahead of the species' own
systems (`settleLanding`).

What a Shared request does to Shared state may turn only on what every instance
holds alike: an election or a guard that one instance alone sees decides nothing
there, so a fusion that consumes composites on every instance lands its target by a
Shared carrier on each, not by the elected instance's own (`FuseSystem.fuse`).

### D-17 — Throttle phase is state

A cached Shared derivation with a recompute throttle carries both its inputs and
its phase. Dirty history changes the age of the value consumers read. Navigation
therefore snapshots recompute counters, last targets, and gateway route rebuild
budget, then re-derives fields and graphs during install from the captured inputs,
keeping any it holds from the same inputs on a wall grid that has not moved since.

Local view changes do not mark Shared navigation dirty. Whether a field is
computed when due or at its first reader is local too: the phase is the throttle's
decision, which is the same either way.

### D-18 — Local prediction is private

A value selected by this participant's input is reflected locally at once. The
local cursor prediction is a bounded FIFO of requested absolute cells not yet
announced by Shared simulation. Input, camera, rendering and the weapons read it
through `World.CursorCell` — shots and orbs leave the cell the player sees, and
what they hit crosses as Shared events like any other; Shared systems do not. A
shot is drawn as it fires, never by the hit that lands a lead later.

`World.PushCursorMove` advances prediction and emits the crossing atomically from
the producer's perspective. A pointer places the cursor on every cell it names, but
crosses only the newest once a tick, before the tick opens or before this
instance's next journaled push, so placements keep the order they were made in;
cells it passed between ticks are never placed.

This instance's own placements land in production order, so each consumes the
oldest outstanding prediction by its crossing identity, whatever cell a clamp made
of it; one without identity (solo play, replay) pops on a matching cell. An
authoritative move the prediction did not produce clears the queue and snaps, and
the own placements already in flight are then consumed without touching a newer
prediction. A sweep that outruns the ring sheds its oldest cells the same way, and
an own placement an install discards, as already applied or as dropped by a roster change
it is past, is consumed there, and one such a change dropped apart from any by the next,
by a session's opening write or as this run takes the term. Replay
reconstructs prediction from the `EventCursorPredicted` note each placement journals,
and consumes what an install did by the count its record carries
(`JournalCapture.Settled`).

`World.PushInputPress` is the same pairing for a scenario's input hook: a journaled
local echo lights and sounds the pressed button on this instance at once, and the
crossing lights the Shared button a lead later. The echo presents the gesture, not
the verdict, so nothing rolls back when the machine ignores the press. The
renderer shows this instance's own presses from the echo and every other from the
Shared button, and the button sounds an applied press only when it came from a peer.

### D-19 — Every future-affecting Shared value is restorable

A value that can change a future Shared outcome is one of:

1. a component on a Shared entity;
2. declared system state carried through `engine.SharedStateSaver`; or
3. state re-derived by the install itself from captured inputs.

Declared system carriers are:

| System | Private Shared state |
|---|---|
| `wall` | maze and cave seed generator position; the cave's profile, period, carried phase and columns |
| `adaptation` | route weights, sample pool, consumer head, fallback rotation, the route each live eye took and the deaths not yet scored |
| `genetic` | streaming checkpoints, archives, pending evaluations, IDs, scout state, fitness accumulators |
| `navigation` | group and cursor-pursuit cache phases, targets, route rebuild budget, route endpoints |
| `gold` | sequence liveness, header, per-slot work; the deadline rides the header's timer and each member's pickup time its `GoldComponent`, in the stores |
| `storm` | live root entity; a blue attack's pending swarm is its materialize, in the stores |
| `meta` | kill tallies, defeat latches and the tick each was set, reset tick, cycle damage multiplier |
| `environment` | every wind field blowing, its force, direction, remaining duration and a radial one's cell and reach, with the enable/applied phase; drift speed, direction, remaining duration, scenery flag and per-level sub-cell phases |

A carrier is also where a status cell the compared surface excludes has to live.
`SharedKey` answers what two instances must agree on, and a capture reads through
it, so an excluded cell is carried by nobody: `kills.*` is a mixed-domain
aggregate and `energy.damage_multiplier` sits under a player-profile prefix, yet
both steer shared FSM regions. `meta` carries them, and a capture that names an
excluded cell is refused as it is read.

A capture also carries every Shared RNG stream position (D-8), FSM runtime state,
Shared component stores, allocator counters, the compared status surface, and one
applied crossing fence per participant (`CaptureHeader.Crossings`). Durations are
relative to capture tick, and no component carries an instant: a clock is an age its
owner advances by dt and resets when its period starts (a cursor's shield drain,
ember decay and Wraith wait), so the tick interval is session identity and
`engine.SimEpoch` is not. Delayed FSM work names its deterministic compiled action
identity, so transition-delayed actions restore independently of their queue
position. An install preserves receiver-owned cursor values, rebuilds roster/control
binding, derives spatial/navigation caches, and restores status only after carriers
have loaded.

Persistent Player-domain effects controlled by Shared FSM state are re-derived by
the install itself. Only immediate, unguarded `ClassLocal` lifecycle events marked
`reconcile = true` participate: old paths release with old variables, new paths
acquire with imported variables, and a changed scope variable is treated as a
boundary crossing. Staging imports remain side-effect free. The gun's aim
(`EventGunAimRequest`) is held by `WeaponSystem` rather than written once to the
cursors present: an install replays it before the cursor a joiner or a bot seat
flies arrives, and that cursor takes it as it arrives.

That covers the *level-triggered* half: a hold that follows a Shared region is
re-derived from the imported state. The *edge-triggered* half is a ledger, because
a one-shot reward cannot be re-derived from state that no longer says it happened.
A Shared-domain `EventSpeciesKilled` raised while the instance predicts is stamped
`event.PhasePredicted` and held by dying entity; an install proves it by the
entity's absence from the world it wrote and raises `EventSpeciesKillConfirmed`
once, which is what `LootSystem` and `BoostSystem` consume. Recording is idempotent,
so the re-derivation a rollback forces costs nothing. See
[Multiplayer](multi-player.md) §3.4.

### D-20 — Shared FSM regions move on the authority's transitions

Every FSM region is Shared state, and in a live session the authority's machine
alone evaluates its guards: a transition it takes is a crossing
(`EventFSMTransition`) applied at one tick on every instance, the authority's
included, where its actions and the target's on_enter run; a guest's machine
follows, evaluating nothing but what a local event triggers (below), so any other
guard may read what the authority alone holds (`kills.*`, `TimeInState`), which is
the authority's by construction. The unguarded `Tick` hops after a transition's
target are the authority's too, folded into the same crossing
(`FSMTransitionPayload.Then`), so a chain of them costs one lead and lasts no tick
in a session; alone, a run takes them one an update. Per-instance effects are
emitted by the local owning system or by a cursor-scoped action without moving
the region differently.

A `Local` event is never replicated (D-10), so only the instance that made it can
judge a transition it triggers. A scenario that triggers one seats one player
(`max_players = 1`), which validation holds it to, and that player's instance
judges the transition's guard, where the event is. Alone or as the authority it
takes the transition as any other. As a guest it asks for it
(`EventFSMTransitionRequest`, a Bus request naming the region, the state that owns
the transition, its index, its trigger and the variables it captured): the event
itself never crosses, and the region still moves by the authority's transitions
alone. The authority grants an ask only where all of these hold, and a refused one
changes nothing:

- its sender plays, holding a cursor (`NetworkSystem.plays`), which every instance
  checks alike at the tick the ask applies;
- it names a transition a local event triggers, by that trigger, never `Tick`, the
  machine's own pulse: any other is the authority's own to judge;
- the state owning it is one its region stands in, the region running with no
  transition in flight;
- it sets no variable but those the transition captures (`Machine.Grant`).
The grant is judged where the handler runs (`Scheduler.grantTransition`): a Bus
request applies on every instance, its sender's included, so what only the authority
does with one is gated there, never by who receives it.

A granted ask is the authority's own transition crossing, with what follows from
one. The asking region waits as the authority's does on a crossing of its own: it
parks the local events the state asked for reacts to and judges them there once a
transition lands, and gives an unanswered ask up after twice the apply horizon
(`Machine.AskUpdates`).

### D-21 — Simulation time is tick-derived

`engine.SimTime(tick, interval)` measured from `engine.SimEpoch` is the only
simulation instant. Wall time paces ticks and presentation but cannot select a
Shared transition or kinetics threshold. `DeltaTime` and
`time.game_elapsed_ms` are functions of tick interval and completed tick.

The epoch's value selects nothing either: a capture carries ages, not instants
(D-19), and a shared reader that needs a phase takes it from game time since the
epoch (`TimeResource.GameElapsed`), so a receiver on another epoch continues a
capture exactly (`TestSimulationEpochIsNotSessionIdentity`).

### D-22 — Admit before capturing

A running join becomes a transport peer before the authority capture is read. It
buffers traffic until the world it applies to exists, closing the interval in
which an event could otherwise be in neither the capture nor the wire stream.

The join uses a sufficiently recent cadence keyframe, waits through the receive
lead so pre-admission epochs are represented, then simulates only a bounded
transfer gap. Admission refuses a gap beyond the lead or a link that cannot carry
one keyframe inside the convergence floor.

After install, the barrier remembers the capture tick and each source's fence.
Already-contained queued artifacts are discarded, and later arrivals are tested
against the same boundary.

### D-23 — The host world is the correction

The host publishes an authoritative `SharedCapture` on a cadence. JSON remains the
schema and integrity surface; a bounded versioned deflate envelope precedes
chunking. A guest resolves into a reusable staging world and commits between
ticks; a body is proved by its integrity hash as it is resolved and a repair by the
root, so neither is hashed again to stage.

A correction exchange is selective:

1. the authority sends the root of a deterministic manifest, and the page count of
   each section paged more than once;
2. an equal root produces a hash-only acknowledgment and no state body;
3. a receiver whose root differs answers with the page hashes of its every section,
   and is returned the pages that differ;
4. returned pages prove their own hash and must reconstruct the authority root;
5. the world they make is held to what this one could run before a row of it is
   staged;
6. any refusal leaves the live world untouched: a proof that fails falls back to a
   keyframe, an install that fails to one a convergence floor, and a repair the clock has
   outrun waits for the next index.

The manifest root excludes tick-local header values so worlds at different
prediction ticks can compare. A repair must match the manifest's authority term,
participant, and per-source crossing fences. Capture integrity may differ when an
equal canonical world has another dense-store order.

Correction magnitude is measured during commit. It is telemetry, not a verdict.
Runtime shared digests identify drift surfaces between corrections but do not
escalate to a terminal desynchronization state.

An install never moves the clock backwards. A capture behind it is projected: the
staging world takes the capture, this instance's owner-authored values, its own
encoded ordinary crossings past the capture's fence for its source, the peer
crossings it applied past their source's fence, and the applied barrier-bound
artifacts due after the capture's tick, simulates to the live tick, and the
projection is what the live world is reconciled to — clock and barrier alone when
the two are already equal. A hole in the retained suffix makes it unavailable and
selects authority-only recovery. A capture ahead of the clock waits for its tick
within `parameter.NetworkHoldTicks`, newest wins, and one further ahead is adopted
at its own tick as the jump it is (multi-player.md §3.3, §4.1).

### D-24 — Cadence adapts; the convergence floor does not

Each direct peer receives a cadence and keyframe interval selected from measured
round-trip time, jitter, delivered bytes, saturation, and relative correction
demand. A peer sits at `SnapshotCorrectionTicks` (4); at `SnapshotCadenceMinTicks`
(2) while its correction magnitude rises `SnapshotUrgentDriftPercent` above its
recent level or its count of moved entities within `SnapshotRelevanceRadius` of its
cursor stands `SnapshotUrgentRelevancePercent` above the peers' mean; at
`SnapshotCadenceQuietTicks` (8) while nothing moves near it and its last installed
correction changed no entity. A saturated link's plan fits `SnapshotLinkUtilization`
of its measured throughput, and every cadence is raised to a power of two, at most
`SnapshotCadenceMaxTicks` (60). Degradation is immediate; recovery is stepped.
Keyframes stretch before cadence slows because whole worlds are more expensive than
manifests and ordinary repairs.

Every participant receives a whole world, or proves with a hash-only answer that
it holds the authority's, within every `SnapshotFloorKeyframeTicks`; a keyframe is
skipped while every participant has proved it within half the floor. A link that
cannot meet the floor is refused at admission or reported as an unrecoverable
operating condition. Relevance changes when a peer receives a correction, not
which version of Shared state is authoritative.

## 3. Spatial and entity classification

A cell holds up to 31 entities: one inline in its 16 bytes, two or more in a
256-byte crowd. Shared occupants are the prefix; Player occupants follow.
`ReservedPlayerPerCell` preserves Shared capacity, and insertion rejects rather
than evicts when full.

Spatial queries take a `position.Scope`: `ScopeShared`, `ScopePrivate` (the Player
half) or `ScopeAll`. Shared species target Shared entities; local weapons may
target both. `PositionBatch.CommitShared`
is the Shared placement gate.

| Domain | Entities |
|---|---|
| **Shared** | cursor, quasar, swarm, storm, snake, eye, pylon, kraken, devourer, data species, tower, gateway, wall, gold, marker, button, FSM, time |
| **Player** | glyph, nugget, drain, particle (dust/decay/blossom), tracer, bullet, missile, orb, lightning, flash, fadeout, splash, vision, motion marker, explosion presentation, loot |
| **Stamped** | materialize, spirit; domain is resolved per request |

Gold is contested Shared state. A member's pickup time is a Shared component
every cursor's work comes off: the owner alone reads its cursor's shield and
ember (D-13), at the cell its player sees (D-18), and crosses a tick's work with
the members it split it among, which each instance holds to a tick's and sums in
whatever order two cursors' arrive (D-3). The work is tallied per roster slot, a
typed member as a whole glyph's, and a completion names every slot that did any.
Nuggets and loot are personal and cannot be claimed by a remote cursor. Loot and drains steer by their owner's private group,
the field navigation keeps toward each cursor; the roster's field answers
nearest-target questions and cannot answer "mine". A drain meets no cursor but its
owner's, whose participant alone sees it.

## 4. Transport and ordering

### 4.1 Receive lead

A local crossing is scheduled on this instance's own barrier at the `ApplyTick` it
stamps, a tick on once it has stamped its share for one, and encoded into the
source's next epoch for peers. Every other copy applies at the tick the authority
commits: the stamp when on time, the authority's next tick when late, the next with
room past its source's share of a tick, nowhere once more than
`NetworkCommitLateTicks` past the stamp (multi-player.md §3.5). As a tick opens,
due frames sort by `(ApplyTick, Source, Seq)` into its body, a source's share of
them when an instance is behind, where they settle after the systems, stamped as
the tick's own ([Runtime §5](runtime.md#5-simulation-tick-steps)).
There is no exception: a
typed gold member leaves at its tick too, and the typist's next keystroke validates
against the run without the members it has already typed.

A correction never rewinds the world tick or the source's production epoch. Peers
use `ProducedTick` as a replay key, and an install moves the epoch forward only
past empty ones: an epoch holding a pending crossing keeps its key.

Snapshot containment is not a tick comparison. Every ordinary frame uses its
source's entry in `Header.Crossings`; barrier-bound frames use the capture tick,
because those apply at one agreed tick on every instance including their producer.
A source the header does not name is claimed for nothing and its frames are kept.
Both the already-scheduled queue and later arrivals apply the same classification.

### 4.2 Mesh relay

The session is a tree rooted at the authority, and every link is up, down or beside. A
raw epoch travels only up: a participant sends its own and those of the participants
behind it as one `MsgBundle` a tick on its link to the authority, else to the relay it
joined through or adopted, and each instance on the way takes a participant's raw
artifacts on its own link where that is down, else on its holder's for a bot, else — a
person behind a relay — on the one that carries it ([Multiplayer
§5](multi-player.md#5-membership-topology-and-authority-continuity)). When the authority
commits one it is the copy's origin: the hop count restarts and the copy goes down every
link, the producer's included, so the producer knows what was committed; each relay
passes a copy it admitted down to the links behind it. A per-source 64-epoch window
admits out-of-order paths once, a 512-sequence window takes each crossing once whatever
epoch carries it, and the hop limit bounds forwarding. Owner-state syncs take the same
paths; a peer link carries only succession records and departure notices.

Owner-state sync uses a per-slot sequence. Correction chunks carry the authority
term and capture tick unchanged. A relay serves selective pages only from retained
authority captures whose root it can prove; an unavailable retained tick is
reported rather than answered from another baseline. Its own manifest answer names
each participant behind it with the tick that one last proved, so the authority's
flood gate and keyframe floor count subtrees.

### 4.3 Runtime parity

Parity is the correction exchange's: every manifest compares the `SnapshotShared`
surface section by section at the cadence, and a repair names the sections it
moved in `snapshot.repair_sections` and, at debug, the rows. Guests are expected to
differ provisionally, so a repair is the ordinary course rather than a failure
state. The wire digest that once sampled the same surface every six ticks is
retired: it cost an O(E) hash per instance and named a category the repair names
exactly.

The player-visible distinction is one badge. A connected link shows
`nP:s <round trip>` — n players and this instance's hexadecimal slot s, omitted for
a cursorless coordinator (remote cursors show their slots as `0`–`F`) — colored
green, amber or red by the worst of the round trip and its qualifier. At most one
qualifier shows, worst first:

- `slow!`: no feasible cadence satisfies the keyframe floor, or none of the
  authority's worlds came here inside it;
- `desync t`: this instance is t ticks out of step with the authority's epochs,
  beyond what its pacing trims quietly;
- `loss p%`: probes went unanswered often enough for the link to be the cause;
- `slow`: the cadence backed off and prediction is carrying more.

Four states replace the badge, in this order: `Migrating [k]` (a succession is open in
a session that migrates or a handoff was just adopted, k passes down the succession
list so far), `Relay lost` (this run's relay went and it has no other path, its host as
far as it knows alive), `Host lost` (this guest lost its link to the authority or
continues as a local fork, until a handoff is adopted or that host's word ends the
walk), and `Net: down` or `Net: wait`
while the link is down or still connecting. The measurements behind each are in the
status snapshot and in `:session`.

### 4.4 Membership and session control

Arrival and departure are coordinator-authored barrier crossings. A roster
artifact is refused unless its source held the authority when it arrived or holds
it when it applies: a dropped guest sees the link close before its dismissal's
tick and takes the term itself. Full reset is likewise serialized by the coordinator;
it preserves the closed roster and rebuilds cursors in slot order.

A bot's holder identity travels in admission, the roster and the Shared cursor.
One departure crossing turns the holder and its bots Wraith, and one dismissal
removes them ([Multi-player §5.4](multi-player.md#54-wraiths)). A host may remove
one bot without removing its holder; a guest may remove its own bots.

When the authority goes, every survivor walks the same succession list: the
chain's independent participants still playing, in join order, a bot never among
them. Candidate *k* takes term *T + k* only in its turn, a succession window after
the one above it, and a receiver refuses a record whose authority is not the candidate
for that term on a list it reads for itself
([Multi-player §5.1](multi-player.md#51-succession)). A guest whose own link dropped
redials its host first. A survivor follows the first host it reaches, which keeps the
places its group lost as Wraiths; one that reaches none continues as an explicit local
fork.

The one instance that departs a participant without a crossing is a fork with no
link left. Nothing there can produce or receive one, so it departs every cursor it
does not simulate as local roster state: a person's fork keeps each as a Wraith in
the session it goes on in, only its own bots' where the session does not migrate;
a script's or a bot's drops them. Agreeing on a tick
needs a second instance, and there is none; a fork that still holds links leaves its
roster alone, which is part of the unimplemented partition case below.

A departure also clears what the instance had applied from that participant. The
identity returns to the pool once its participant is dismissed, and a crossing
sequence starts at one, so a fence kept from the previous holder would claim a
capture already contains crossings the next holder has yet to produce.

Step, breakpoints and raw Shared mutation (`:system`, `:emit`, `:region`) are
instance-local operator actions and are refused while peers are live; so is an own
pause, unless every linked participant is a bot seat this instance holds
(`SeatsOnly`). Only the coordinator may hold, set the rate of or reset a live
session, and each crosses: a hold stops every participant after the same tick, a
rate changes on every one from the same tick. The programmatic surface
takes the same rule through one guard: `App.SetupMap`, `App.Region` and
`App.Reset` read the event's declared class, so the coordinator crosses a `Bus`
request, a guest's is refused, and any other class is refused outright. Inspection
modes and the telemetry save remain available without stopping simulation.

### 4.5 Join and stream framing

Before state is accepted the handshake compares the build — protocol, simulation
fingerprint, capture and journal schemas — and then the session: tick interval,
seed, session and scenario digest, which a joiner adopts from the anchor. The
corpus is the player's and is not compared. The handshake also carries the map
latch, authority term, participant ID, and roster slot. A slot of
`parameter.NoPlayerSlot` is the coordinator declaring it drives nothing. A mid-run
join installs a current keyframe and catches up the bounded transfer gap. Reconnect
uses the same path.

`network.SocketPort` uses a fixed 12-byte frame header and complete short-read and
short-write handling. Read deadlines close silent streams, and link probes keep
live ones out of them. Bounded input and output queue refusal is counted;
application events are not retransmitted. Newer corrections and keyframes recover
state.

At 20 ticks/s the event stream is small relative to authoritative state: with the
message header, an empty epoch is 19 bytes, four cursor moves are 55 bytes, and
one owner-state sync of the cells that are set about 58 bytes
(`TestWireEncodingBudget`). At the storm high-water fixture
(`TestCostAtTheStormHighWater` logs these), a plain capture is about 352 KiB, a
compressed keyframe about 4.1 KiB, a compressed delta about 3.0 KiB, and a
converged manifest exchange 634 bytes.

## 5. Telemetry and snapshot views

Three views share one status reading:

| View | Excludes | Purpose |
|---|---|---|
| `Snapshot` | nothing | local diagnostics |
| `SnapshotSimulation` | operator/session surface | replay versus source run |
| `SnapshotShared` | Player, owner-authored, view, network, and local scheduler state | cross-instance comparison |

The Shared filter is driven by system profiles and explicit key/field exclusions.
It keeps tick-derived elapsed time, Shared FSM state, Shared navigation phase, map
bounds, and canonical Shared entity digests. It drops terminal, camera, network,
pacing, Player aggregate, corpus, owner-authored cursor, and local effect state.
Combat's counters sum both domains and are dropped; its Shared outcomes compare in
the combat digest: the hit points, enrage, immunities and statuses of every Shared
combatant but a cursor (D-13).

Correction/order diagnostics include:

- `snapshot.correction_entries`, `snapshot.correction_entities`,
  `snapshot.correction_cells`, `snapshot.corrections_held`;
- `snapshot.replay_records`, `snapshot.replay_skipped`,
  `snapshot.replay_suffix_unavailable`;
- `network.artifacts_pre_install` and
  `network.artifacts_authority_superseded`;
- `network.barrier_late`, `network.lag_ticks`, `network.stale`;
- `network.transport_lost_in`, `network.transport_lost_out`;
- `snapshot.cadence_*`, `network.link_*`, and authority-term counters.

## 6. Verification model

The boundaries are enforced mechanically:

- generated manifests classify systems, dependencies, snapshot carriers, and
  event types;
- static boundary checks compare declared profiles with component/RNG/event use;
- deterministic capture/install criteria continue a world after transfer;
- two-participant, TCP, and mesh criteria drive local prediction and convergence;
- selective repair criteria cover equal roots, sparse disagreement, corrupt
  proofs, supersession, relay retention, and keyframe fallback;
- correction ordering criteria cover local replay, queued authority frames, late
  authority frames, and captures racing undispatched input;
- link criteria cover cadence bounds, saturation, recovery, and floor refusal;
- succession criteria cover the list and its per-candidate terms, the redial and the
  walk, retention eligibility, term gates, roster continuity, and explicit fork
  fallback.

The criteria live where what they assert lives. `internal/app` drives real
instances over a mesh or a socket, so it owns anything whose subject is a world:
convergence, parity, the compared surface, the roster a crossing creates.
`internal/converge` owns the protocol itself — page proofs, supersession, the
relay role, the term gate, the succession rule — against a stub world that answers
with the capture it was handed. That split is why the protocol exports no knob for
fabricating its own state: a criterion that needs one is in the package that holds
it.

A choice every instance must make alike is tested over two worlds holding one roster,
each latched as its own participant (`World.AdoptSession`), driving its own slot and
fed the same events (`TestASweepNamingNoCursorTakesTheFirstParticipantsDrains`); a
mesh session adds only the order crossings reach them in.

Regenerating the tables and the repository gates are in
[Development](development.md) §3 and §5.

Manual host/guest acceptance should use different terminal sizes and rapid input
from both participants. After a correction, a remote cursor must not walk backward
through older absolute positions. Resize must not move the map, host reset must
preserve the roster, guest reset must be refused, disconnect must turn only the
departing cursor Wraith, and reconnect must take a current world.

## 7. Current limits

| Area | Current limit |
|---|---|
| Trust | Transport is plaintext but at a TLS door, and a door without a passphrase or a ticket gate admits any key. A participant proves its key at admission, peer links are proved both ways and reports and handoff records are signed, so a stranger takes no member's place or term; a member is trusted within its session. |
| Guest replay | Suffix membership uses the capture's per-source fence, so a frame that missed the playout lead is replayed rather than discarded. Remote entries are a maximum rather than a contiguous prefix: on a relay a frame that overtakes a lower one can leave the lower one looking contained for one cadence. |
| Playout | Each participant stamps the lead its own link to the authority asks for, capped at `NetworkBarrierMaxDelayTicks` (multi-player.md §3.5). A crossing that misses it still lands later on the authority than on its producer, and one past `NetworkCommitLateTicks` is void everywhere but its producer until a correction repairs it. |
| Topology | The protocol relays over a graph. `-join` dials one address, and in a migrate session every participant but a seat or a browser then dials the first candidate on the published succession chain, so the shape is a star with a successor chain over it. |
| Partition | Survivors walk the **succession list** without a vote: each candidate takes a term of its own in its turn, so losing the first candidate with the authority passes the session to the next, and survivors that reach different candidates play on as different games, each host keeping the others' places as Wraiths. A survivor that reaches no candidate forks. Merging an explicit local fork or a divided game does not work. A fork with no link left departs the participants it can no longer reach; one that still holds links keeps them, because it has peers to agree a tick with and no authority to name one. |
| Relay scheduling | A relayed participant inherits its neighbor's cadence and repair pricing. |
| Progression | `kills.drain` is a session total, so quasar progression is session-wide rather than per cursor. |
| Presentation | A presentation smaller than the map is a viewport the camera scrolls; remote cursor presentation has no interpolation beyond receive scheduling. |
| Portability | `float64` determinism is a same-build guarantee, not arbitrary cross-platform bit-exact lockstep. |

Domain-boundary debt is named rather than merely present:

- a shared system pushing a Local-class event is a per-instance effect (D-6) and is
  not checked; the reverse, a player-domain push of a replicated event, must name its
  crossing in `crossingPushes` or `TestEventClassMatchesSystemProfile` fails.

Confidentiality is deferred by decision
([Multiplayer](multi-player.md#deferred-by-decision) §8). Adaptive playout and
presentation interpolation must remain outside Shared simulation decisions.
