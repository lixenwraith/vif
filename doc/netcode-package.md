# Netcode packages

vif's netcode is meant for other programs too. What of it is not this game's moves
under `pkg/network`, a package a layer, and the whole becomes a module of its own once
it stands still. This document holds the layers, what a program gives each, the order,
the decisions and the traps; a step brings it up to date as it lands. What the netcode
does is in [Netcode design](netcode-design.md) and [Multiplayer](multi-player.md).

## 1. The layers

| Package | Answers | Comes from | Lines | State |
|---|---|---|---:|---|
| `pkg/network` | how bytes travel: streams, frames, doors, discovery, probes, the feed | | 7,600 | there |
| `pkg/network/session` | who is in: identity, offers, admission, passes, tickets, tunnels, terms, the succession chain | `internal/network` | 5,900 | tried |
| `pkg/network/world` | what stands: a world as sections of keyed rows, its index, the question a world apart asks and the pages that answer | `internal/snapshot`: manifest, shards, sections, codec | 1,400 | tried |
| `pkg/network/epoch` | what happened: the epoch and its envelope, the schedule with its windows and fences, the replay suffix, the lead, the pacing, the relay tree | `internal/system` `network_barrier.go`, `_relay`, `_pace`, `_run`; `internal/event`'s wire batch | 3,200 | tried |
| `pkg/network/authority` | who is right: corrections, cadence, repairs, a relay's answers, succession | `internal/converge` | 6,900 | tried |
| `pkg/network/room` | who may come back: places, keys, doors | membership's `roster`, `PlaceKeeper`, `doorDesk` | 1,300 | read only |

A package imports those above it alone. *Tried* is compiled in a trial with no import of
`internal/`; `world` also gave vif's own captures the roots, questions and repairs that
`internal/snapshot` gives them.

## 2. What a program gives

- `session`: the anchor a joiner reproduces the session by, which the layer carries and
  never reads; the four session values an identity is held to; and a name, for what it
  and the link spell `vif` in (refusals, the site's routes, the beacon, the schemes).
- `world`: eleven calls over a capture whose body only the program reads: its sections
  and what a header may say, a whole body and a delta written and read, sealed and
  proved, an index, a repair, and what moved, near a cell or for the log.
- `epoch`: fourteen calls: where the run stands, who this instance is, the places its
  world holds; an artifact named, encoded, decoded, released and held to its sender; and
  what is told back, placements settled, a new lead, a run to end and the log. Beside
  them the kinds the layer acts on itself (arrival, departure, hold, rate, restart,
  placement) and which others are barrier-bound.
- `authority`: `converge.Instance`, 44 calls. The epoch layer answers thirteen, which a
  program no longer does once both are in: `Arriving`, `Downstream`, `DrainOffTick`,
  `Reaches`, `WayUp`, `LetGo`, `Horizon`, `Carries`, `Carry`, `CarriedOn`,
  `HearAuthority`, `CommitLate` and `Heard`.
- All of them: a log, which `*vlog.Log` is as it stands, and the cells readings go in.

What stays is the game's: which actor a crossing may name (`crossingRules`), a cursor's
owner syncs (D-13), what an arrival or a departure does to the world, the held defeat;
a capture's stores, streams, systems, status and FSM, with the digest and the compared
surface; the corrector's staging and projection; and the rest of membership: commands,
what a player is told, seats, the lobby, how a run joins, leaves and watches.

## 3. The steps

1. `session`, the nearest: it settles how constants, the name and the log are handled.
2. `world`, with an example program beside it: a world of a few hundred lines that three
   instances share over `MeshPort`. Each later step has it do one thing more.
3. `authority`, its suite over the example's world.
4. `epoch`, the one that can desynchronize a session.
5. `room`, if a program wants it by then.
6. The module, when a second program runs on the packages and a stretch of netcode work
   has changed no exported name.

A step is a cut and then a move, each its own commit or PR. The cut frees the package of
the game where it stands and is judged as any change. The move renames and changes
nothing else, which comparing the declarations and the machine code of both sides shows.
A step is done when vif's suites, the divergence harness, the lock order and the metric
names read as before, a build from before it and one from after play one session
together, and it was played over real links.

## 4. Decisions

- One module with packages, never a repository a layer: the layers change together.
- `pkg/` first: while the API moves, one PR changes the library and the game, and the
  game's suites run it.
- A small interface where a layer asks, no type parameters: they would spread to every
  method of the layer above for a body it never reads.
- A step changes no format. One changed on purpose, as a header that carries its game's
  identity (seed, scenario, corpus, map) unread would be, is a commit of its own with its
  version raised.
- A constant goes with its layer; one a flag or a setting changes becomes a field of the
  layer's configuration; the sizes of arrays stay constants.
- The library takes no lock of the program's: each call says whether the world stands
  still while it is made.

## 5. Traps

- A capture is a struct copied as it is passed, and `ApplyShardSet` writes into the copy.
  Behind an opaque body the copy shares it: a repair returns another, or a world held for
  a later answer is edited.
- `engine.StoreRow` has to be the index's own row. Converting a store's rows copies each
  at every index, which `RowEncoder` exists to avoid.
- The page and section hashes absorb `snapshot.Schema`, a constant: a parameter then.
- The barrier does four things that are no schedule's: it holds a defeat (`settles`),
  counts own placements as they are dropped, reads `crossingRules` (`ScheduleReplay`)
  and names the bound kinds (`barrierBound`).
- `NetworkResource` is the epoch layer's wiring (eleven fields) and the hooks membership
  hangs on the system: the first goes, the second stays.
- A replay copies each part's state as a plain value (`barrierState` and the rest), so
  the package hands it out and takes it back whole.
- `internal/system`'s suites credit a file to its system by name: one that leaves is read
  no more. The package then holds what `TestAPartIsReachedByItsMethodsAlone` does, and
  what the file crossed is declared where the system calls it.
- `internal/converge`'s fixtures build the ECS's captures, which the example's world
  replaces. The network system's tests drive a whole `World`: they stay, as tests of the
  binding, and the epoch layer needs its own.
- `tool/vif-router` stands on the link and the session layer: it is built and deployed
  with the first step.
