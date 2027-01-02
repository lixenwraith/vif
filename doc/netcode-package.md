# Netcode packages

vif's netcode is meant for other programs too. What of it is not this game's moves
under `pkg/network`, a package a layer, and the whole becomes a module of its own once
it stands still. This document holds the layers, what stays, the steps with their play
and deployment tests, the decisions and the traps; a step brings it up to date as it
lands. What the netcode does is in [Netcode design](netcode-design.md) and
[Multiplayer](multi-player.md).

## 1. The layers

| Package | Answers | Comes from | Lines | When |
|---|---|---|---:|---|
| `pkg/network` | how bytes travel: streams, frames, doors, discovery, probes, the feed | there | 7,400 | there |
| `pkg/network/session` | who is in: identity, offers, admission, passes, tickets, tunnels, terms, the succession chain | there | 5,900 | there |
| `pkg/network/authority` | who is right: corrections, cadence, a relay's answers, succession, the links a survivor dials | `internal/converge` | 7,000 | first push |
| `pkg/network/epoch` | what happened: the epoch and its envelope, the schedule with its windows and fences, the replay suffix, the lead, the pacing, the relay tree | `internal/system` `network_barrier.go`, `_relay`, `_pace`, `_run`; `internal/event`'s wire batch | 3,200 | after it |
| `pkg/network/room` | who may come back: places, keys, doors | membership's `roster`, `PlaceKeeper`, `doorDesk` | 1,300 | if a program asks |

A package imports those above it alone, and neither it nor its tests import `internal/`.

The world stays in vif: `internal/snapshot` moves nothing. The capture and its header, the
stores' rows, their index and its pages, the codec, the digest and the compared surface are
the program's, and the corrections carry them unread. Of an index they need its root, what
it asks of another and its answer to what it is asked. The hash tree over the rows knows
nothing of the game either, and stays beside the rows it is built over. A second program
brings an index of its own, or one of a single page, with which two worlds that differ are
mended whole. The tree can become a package by itself the day one wants it, with no change
to this layer.

What else stays: which actor a crossing may name (`crossingRules`), a cursor's owner syncs
(D-13), what an arrival or a departure does to the world, the held defeat; the corrector's
staging and projection; the site's HTTP API (`internal/siteapi`); and the rest of
membership: commands, what a player is told, seats, the lobby, how a run joins, leaves
and watches.

## 2. What a program gives

- `session`: the anchor a joiner reproduces the session by, bytes the layer carries and
  never reads; the build and the four session values an identity is held to; if it has
  one, whom a dial asks for a session's other routes (`Config.Listed`); and, as it
  compiles, its own count wherever it counts by what the layer does (`MaxPlayers`,
  `NoSlot`, `AwayWindow`, `ScheduledMax`, `FeedRecordTicks`).
- `authority`: `converge.Instance`, 44 calls on the run. One of them is its worlds, thirteen
  calls more: a body written whole or as a delta, read, sealed, proved and applied, what moved
  near a cell, an index made, and an offer, a question and an answer written or read. And
  six on an index: its root, its offer, the header it adopts, what it asks, answers and
  repairs. Beside them a log, which `*vlog.Log` is as it stands, and the cells readings
  go in.
- `epoch`, later: fourteen calls and the kinds the layer acts on itself. It answers
  thirteen of the 44, which a program then no longer does: `Arriving`, `Downstream`,
  `DrainOffTick`, `Reaches`, `WayUp`, `LetGo`, `Horizon`, `Carries`, `Carry`, `CarriedOn`,
  `HearAuthority`, `CommitLate` and `Heard`.

## 3. The first push

### Step 1: the session protocol

Done: `pkg/network/session`. Its row below is still to be played and deployed.

### Step 2: corrections and succession

Its commits:

1. Captures, bodies and the index behind the calls of §2, in `internal/converge` where it
   stands; vif's side of them in `internal/snapshot`.
2. What is left of the game in it becomes small types of the layer's: the position, the
   rate, the kind of a notice, the log, the cells, how a goroutine starts.
3. Its constants, by three rules: one nobody else reads goes with it, unexported; one vif
   reads too goes with it and vif reads it there; one the game counts by is the layer's
   own, held equal where vif compiles (the `var` block of `membership.go`).
4. Its suite, which drives a stub run already, over a small world of its own. What it
   asserts of pages and rows is the index's, and goes to `internal/snapshot`.
5. The move.

### Play and deployment tests

Each step is played and deployed before the next begins; the push ends when both are, and
nothing of it is open.

| After | Play | Deploy |
|---|---|---|
| step 1 | Join from the LAN list, by address, through a passphrase door and through a relay. Lose the link and come back; quit and come back. Watch as a spectator. Register, sign in and out; ask a site for a session | `make image image-check`; `update.sh --diff`, then `image router`. Through the site: a native join, a browser's, a spectator, and a player's own game listed and joined through its door |
| step 2 | With `-authority migrate`: kill the host and play on under the next, twice. Join mid-run, and under a pause. Kill a relay under its guests. A guest on a poor link for ten minutes of storm, then on one too slow, until it is evicted | The same, then `fleet-test.sh stress 10 td 1` for an hour, its `/metrics` beside the last image's; a pod stopped under its players |

No format changes, so a router, a pod and a client of either side of a step work together:
deploy in any order, and go back by deploying the revision before.

## 4. After it

- `epoch` is the layer that can desynchronize a session in silence: an artifact applied in
  another order, or a fence closed late, shows as nothing but a correction. It starts from
  the deployed push, with journals recorded on it to replay, and a driver that runs the
  old layer and the new side by side through random epochs, losses, relays, installs and
  handoffs and compares all they hold at every step.
- `room`, if a second program wants places and doors as vif has them.
- The module, when a second program runs on the packages and a stretch of netcode work has
  changed no exported name. Until then `vif` stays spelled where it is, in the signing
  domain, the schemes and the beacon.

## 5. How a step is done

A step is its cuts, then a move, each a commit. A cut frees the package of the game where
it stands and is judged as any change. The move changes import paths and package clauses
alone, which comparing the machine code of both sides shows: `go build -trimpath
-gcflags=-S` in both trees, a function at a time, the old path written as the new, with
line numbers, a closure's hash and static temporaries' numbers left out. A step is done
when:

- `go list -deps -test ./pkg/network/...` names nothing under `internal/`;
- every function of the moved package, and of those that use it, compiles to the same code
  across the move;
- vif's suites, the divergence harness, the lock order, the metric names and what players
  read are as before;
- a build from before it and one from after play one session together, each hosting once;
- it was played and deployed.

## 6. Decisions

- One module with packages, never a repository a layer: the layers change together.
- `pkg/` first: while the API moves, one PR changes the library and the game, and the
  game's suites run it.
- A small interface where a layer asks, no type parameters: they would spread to every
  method of the layer above for a body it never reads.
- A step changes no format. One changed on purpose is a commit of its own with its version
  raised.
- No constant of the netcode is set by a flag or a setting but the policies already passed
  in, so they stay constants.
- vif imports `pkg/network/session` under the name `network`, as it imports the link as
  `link`, so that a move changes no line that uses it.
- The library takes no lock of the program's: each call says whether the world stands
  still while it is made.

## 7. Traps

- A raw field can fail to encode, where plain data cannot: what signs or digests one says
  so (`HandoffRecord.signable`). One left nil is `null` on the wire, where the struct it
  took the place of wrote its zeros.
- Bytes that read in part are read as none (`event.ReadJoinAnchor`): the decoder fills
  what it can before it fails, and a caller that drops the error compares that.
- A constant the layer reads may be defined by one that stays, as the tunnel's resume
  window is by the away window: the layer holds that one too.
- Nobody reads a handoff record's anchor: a receiver keeps it and passes it on, and a
  successor's offers carry its own run's. It can leave the record with the next change of
  format.
- A capture is a struct copied as it is passed, and `ApplyShardSet` writes into the copy.
  Behind an opaque body the copy shares it: a repair returns another, or a world kept for a
  later answer is edited.
- The corrections change three fields of a header they hold: the term, the hold and the
  start. Those hold over what the program's own header says when it is written again.
- `make arch-check` does not see a test's imports.
- The barrier does four things that are no schedule's: it holds a defeat (`settles`),
  counts own placements as they are dropped, reads `crossingRules` (`ScheduleReplay`) and
  names the bound kinds (`barrierBound`).
- `NetworkResource` is the epoch layer's wiring (eleven fields) and the hooks membership
  hangs on the system: the first goes, the second stays.
- A replay copies each part's state as a plain value (`barrierState` and the rest), so the
  epoch layer hands it out and takes it back whole.
- `internal/system`'s suites credit a file to its system by name: one that leaves is read
  no more. The package then holds what `TestAPartIsReachedByItsMethodsAlone` does, and
  what the file crossed is declared where the system calls it.
