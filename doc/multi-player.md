# Multiplayer

This document is the whole of multiplayer except the domain rules, which live in
[Multi-instance domain model](domain-design.md). §1–§9 are the runtime as it
exists: the contract, the correction and ordering boundaries, authority
continuity, the operating point, the diagnostics, and what remains. §10 is where
the protocol came from — the incident that prompted it and the options it was
chosen against — and is history rather than a description of the runtime.
For hosting, joining and router requests during play, see the
[configuration menu](config-menu.md#multiplayer).

## 1. Vocabulary and boundaries

Use these terms consistently:

- A **network peer** is an endpoint exchanging session frames. "Peer" is
  relational, not a second namespace: a link is addressed by the identity of the
  participant on its far end, so `network.PeerID` is both who and which link, and
  no instance is ever its own peer.
- The **game host** owns the canonical Shared-domain world, session identity,
  roster, and correction stream. It is the peer currently authoring, which is
  peer 1 until a handoff moves authorship.
- A **game guest** runs the same Shared simulation as a predictor and adopts host
  corrections. It is not a thin renderer.
- A **relay** carries the raw artifacts of the participants behind it up toward
  the authority and the authority's committed copies and corrections down to
  them, retains authoritative captures so it can answer their selective repair
  requests, and reports their proofs upstream. It authors nothing. A guest is the
  relay of its own bots, and with `-relay <addr>` of the people who join there.
- A **viewer** watches a session and is nobody in it: it holds no identity, roster
  slot or link of the host's, sends nothing, and runs the Shared simulation from
  the one **feed** the authority writes for everyone watching, a little behind
  (§5.8). A person reads it as a spectator (`-spectate`); `-watch` and a watched
  bot are a bot looked at on its own run's screen, which is another thing.
- A run's **session role** is what it is to its session, read from what the
  session wrote: solo, seats (a session of its own with no door: one it opened for
  its bots, or the one `:leave` or a fork goes on in), kept (the one a relay's fork
  goes on in while it holds a place of a person it relayed, §5.5), host, server,
  guest, left (a guest whose session has nobody left but its own bots), successor
  (a guest that took the term over, hosting at its own port until `:host` opens a
  door), or viewer (a run that only watches one, §5.8).
  `:join`, `:host`, `:leave` and `:session` answer by it from one table.
- The **authority term** is a monotonically increasing session generation.
  Authoritative artifacts carry it; a term advances once per successful handoff
  and never moves backwards on an instance.
- The **Shared domain** contains state every participant can observe: cursors,
  shared species, gold, walls, towers, gateways, map state, shared FSM state, and
  simulation time.
- The **Player domain** belongs to one local participant: corpus glyphs, weapon
  shots, drains, nuggets, loot, and visual effects. It is never reconstructed on
  another instance.

Network role, simulation domain, roster ownership, topology, and authority term
are orthogonal. Do not infer authorship from participant ID, infer topology from a
roster slot, or encode host/guest roles in entity domains.

Two numbering spaces, each with its own reserved zero. A **participant identity**,
which every peer holds despite the name, runs `1..MaxPlayers+1`; zero means *no
participant*, which is what makes an absent crossing fence, an unused epoch
window and every `id == 0` guard answer the same way. A **roster slot** runs `0..MaxPlayers-1` and names a cursor, with
`NoPlayerSlot` for a peer that drives none. Slot zero is the first cursor
rather than the local one — an instance identifies itself by its participant
identity, and giving it a second name would cost the identity space its sentinel.

## 2. Current contract

| Area | Current behavior |
|---|---|
| Local input | The producer stamps every crossing with its own lead and applies its own copy at that tick; the authority commits it there, or at its own next tick when it arrives late, and every other instance applies the committed copy (§3.5, §8 item 4). The D-18 prediction answers the keystroke and the weapons fire from the predicted cell; the shared store moves when the crossing applies. A typed gold member leaves at its tick like everything else; the typist validates its next keystroke against the run without the members it has already typed. |
| Shared authority | The host's Shared world is canonical. A guest's predicted result is provisional until the next correction. |
| Player state | Each instance simulates only its Player domain. Owner-authored cursor values have one writer and travel as values; a receiver keeps the values it authors across an install. |
| Predicted derivations | A shared death a predicting instance derives is stamped `PhasePredicted` and held in a ledger. Presentation follows it; the player-domain rewards behind it are paid once, when an authoritative world proves the entity gone. |
| Global environment | Shared wind events are re-derived rather than sent. Every instance consumes two draws from the same Shared environment stream, applies the gust to its own drains and predicted Shared species, and restores active wind state through corrections. Glyph drift is re-derived the same way and draws nothing: each instance steps its own glyphs from the same per-level phases, which corrections restore without moving a glyph. |
| Corrections | A correction starts with a versioned hash index. Equal roots send no state. Mismatches descend to independently proved pages. Compressed whole keyframes remain the bounded fallback. |
| Correction playout | The clock never moves backwards. A correction behind this instance's tick is projected: simulated forward in the staging world, over what this instance applied since, and written at the present. One ahead of the clock within `NetworkHoldTicks` waits for its tick; the newest waiting one wins, and one further ahead is taken as the jump it is. |
| Replay | A guest retains a bounded suffix of its own crossings and of what it applied from others; a projection re-applies each past the installed capture's fence for its source, at its own tick. |
| Crossing ordering | The capture header carries one applied-sequence fence per participant. A receiver removes ordinary frames the installed world already holds — including ones whose nominal receive tick is still ahead — and keeps the ones it does not, including ones whose receive tick is long past. |
| Local FSM lifecycle | A live install replays only config-marked persistent `ClassLocal` exit/entry events for crossed state paths; staging and all ordinary actions remain side-effect free. |
| Join and reconnect | A running game can begin hosting; join and reconnect install a current capture through the same staging path. Every host arms the same mid-run gate once its own lobby is done, so a reconnect takes one path whether the session started with `-host`, `-serve`, a script, or `:host`. A person's join prepares on a preview that holds no place and is seated at their press (§5). |
| Roster | Every admitted peer holds an identity; a roster slot binds it to a cursor and makes it a participant. The coordinator of a dedicated host holds no slot, so it is a peer and not a participant, and a session of one guest has one participant in a roster of two. |
| Cadence | Each direct link gets a bounded correction plan derived from round-trip time, variation, delivered bytes, saturation, and correction demand. The whole-world convergence floor is fixed: a join whose link cannot carry one whole world per floor window is refused (`Corrections.AdmitLink`). Past admission it is reported as `snapshot.cadence_floor_breached` (D-24): by the authority for a link whose plan cannot hold it, and by a guest that installed or proved no whole world within the floor plus its grace. |
| Playout lead | Per participant (§3.5): the worst recent age at which the authority committed its epochs, read off the committed copies, plus a relay tick; a participant behind a relay reads it off the same copies. The authority's is one tick. Nobody defers by anyone else's. Changes are local, journaled events. |
| Commit and pacing | The authority commits every guest crossing — as stamped, late at its next tick, or void past `NetworkCommitLateTicks` — and relays only the committed copy. Every guest paces its tick interval so the authority's epochs land inside its band. A participant whose own crossings stay late is evicted by policy (§3.5). |
| Mesh and relay | The session is a tree rooted at the authority. Raw epochs and syncs go up a participant's one link toward it — the authority, else the relay it joined through or adopted — bundled with those of the participants behind it; committed epochs, owner state, correction chunks and the producer's own committed copy go down, to the links that send raw artifacts or were served a join, a leaf's own copy as its age alone; succession records and departure notices flood every link. Each has its own duplicate suppression (epoch and sequence windows, sync sequence, chunk assembly, record content). A relay serves selective repair to the participants behind it from retained authority content, bounded by the transfer ceiling since it has no whole world to send instead, asks the authority for a whole world it cannot author, which reaches them through it, forwards its own committed copies to them, and names each with the tick it last proved in its own answer, which the authority's floor and flood count as a direct answer. The authority, and each relay on the way, takes a participant's raw artifacts on its own link where that is down, else its holder's, else — a person behind a relay — on the one that carries it (§5), and the authority retires one it holds no link to once it has had no news of it for the silence window (§5.4). |
| Reachability | In a migrate session a guest whose player lets it take over (`[play] takeover`, or a pinned `-listen`) binds a port of its own and declares it, and the coordinator publishes the whole succession chain on `MsgPeerList` and with the start gate. Every participant but a seat or a browser holds a link to the first candidate. A guest that did not ask, one that joined through a relay without `-listen`, a failed bind, or a host-policy session leaves a participant a leaf: it plays normally and is never a candidate (§5.1, §5.3). |
| Host loss | The session's policy, its host's to choose and `host` unless it asked for `migrate`. `host`: nobody takes the session, and every survivor continues alone once its redial ends. `migrate` (`-authority migrate`, `:host <doors> migrate`): every survivor walks **the succession list**, each candidate taking a term of its own in its turn, with no vote, because every survivor reads the list from state it already holds identically; a guest whose own link dropped redials its host first. |
| Hold | Only the host stops a session: its `:pause` crosses, every participant stops after the same tick, a joiner lands held, and the host's next epoch resumes everyone (§3.6). |
| Audience | A session is watched by viewers that are no part of it. While anyone watches, the authority copies what it commits into one feed, encoded once, and a hub sends every viewer the same bytes: the host's own hub, or the router's for a fleet session, whose pod then serves one subscriber. A viewer runs each tick from all the authority committed for it, about 0.7 s behind at the default tick, and predicts nothing; it takes each later starting point as a correction (§5.8). |
| Trust | A player's own tcp and ws doors are plaintext, TLS carrying wss doors and a `vifs://` front door, and a door without a passphrase or a ticket gate admits any key by decision; what a participant proves is the key its place waits under (§5.4), and the passphrase where the host set one, and peer links, reports and handoff records are proved and signed under it. What the coordinator *does* check beside that is identity: a joiner reports its protocol, simulation fingerprint, capture and journal schemas, and the tick interval, seed, session and scenario digest its built world carries, and a peer that does not match the offer is refused before it takes a roster slot. The tick interval, seed, session and scenario are adopted from the offer first, so that half catches a world that came out different; a scenario no local root holds arrives over the wire, as does any but the built-in one under `-d`. The corpus is neither adopted nor compared: glyphs are player domain, so each participant reads its own and a peer with different text still joins. Every instance refuses, where it applies, a crossing or cursor sync that acts as another participant's cursor, and applies a peer's artifact only if its type is one a producer sends, tagged as it sends it, from one who may author it (`crossingRules`, `event.Crosses`): the authority, a participant that plays or any, a combat hit naming its sender's cursor as owner and, if any, emitter, and an input a slot of the roster. A participant's name goes on its cursor as what prints of it, `ParticipantNameMax` bytes at most. That a batch is committed, or the authority's own, is believed of the way up alone, and whose a raw one is of the link that carries that participant (§3.5, §5). What it names inside that is held, at its tick and by Shared state alone, to what a producer sends (`crossingRule.holds`): a death to one gold member a drain ends (`endsGold`), a heal to a drain's hit points and a swarm or quasar (`feeds`), a landing, which names its sender's cursor, to a species a Shared sweep elected that cursor to land (`CursorComponent.Fusions`) or to a pair's swarm, no more of them than its drains can fuse (`landsFusion`, the cursor's `TimerCooldown`), a hit to a Shared body its owner may strike and members of it (`strikesBody`, `strikesArea`), an explosion to the map, its family's widest blast and `ExplosionCenterCap` centers (`blasts`, `blastsBatch`), and a scale to what a boost, a full ray or a drop gives. A crossing names its producer's entities, which an instance that applied an arrival late holds under other numbers until a correction: such a number may be another body's, which these checks and a typed member's (`CompositeSystem.destroyMember`) refuse, and one nothing stands under is what died inside the lead, or what an instance behind its producer's has yet to make: it reaches nothing, and a death, a hit or a heal no body its own tick makes there either (`holdsYet`). |
| Allocated lifetime | A dedicated host may bound its own life: a first-guest window, an empty-roster grace, and a drain a termination signal opens. Draining and expired sessions refuse a dial as ending (`RefusalEnding`), distinct from the retryable `errSessionStarting`. See [Runtime](runtime.md) §1.2. |

The central choice is that guests keep simulating. Determinism fills time between
corrections, makes a converged exchange hash-only, and preserves responsive local
terminal input. Correction magnitude measures prediction distance; it is not a
request to turn the guest into a renderer. What a correction may never do is show
the player a state the world has already left: it neither rewinds the clock nor
undoes an artifact every instance applies at the same tick, so a transition —
a kill, a knockback, a region's species changing — happens once on every screen.

Directional Storm fire uses a Shared aim and Player-domain results. On every active
tick, the red circle selects the nearest Shared cursor in deterministic roster
order and refreshes one aim point used by both bullets and muzzle presentation.
The existing coordinates travel in the ordinary Shared component correction, so
direction converges without adding target identity to the wire; bullets remain
local effects.

## 3. Event timing and correction containment

### 3.1 Ordinary and barrier-bound crossings

Every wire frame carries four ordering values:

- `Source`: the participant that produced it;
- `ProducedTick`: the source epoch that batched it;
- `ApplyTick`: the absolute receive-side simulation tick;
- `Seq`: the source-local order within the crossing stream.

A crossing has one application time. Every copy, the producer's included, waits
until `ApplyTick` and is ordered by `(ApplyTick, Source, Seq)`, so the lead is a
receive buffer for reordered traffic and never a difference between two worlds: a
producer that applied its own copy at once would have every correction read inside
the lead undo the kill, rewind the knockback and tear down the region's species,
then derive them again. The exception is a crossing that reaches the authority past
its `ApplyTick`: the authority commits it at its own next tick, or voids it past
`NetworkCommitLateTicks`, and its producer alone keeps the stamped tick (§3.5, §8
item 4). Input feel is the D-18 prediction's job, not the store's
([D-18](domain-design.md#d-18--local-prediction-is-private)), and for a typed gold
member it is the typist's own record of what it has typed, which the next keystroke
validates against.

An artifact that decides what the world *is*, rather than what happens to a world
both instances already have, is `barrierBound`: it also closes the capture fence at
production rather than at application, because it never enters the replay suffix.
A correction must not be repairing entity allocation or run numbering.

| Barrier-bound crossing | What it decides |
|---|---|
| `EventParticipantJoined` / `EventParticipantDeparted` | creates or destroys a shared cursor |
| `EventGameResetRequest` | replaces the run |
| `EventGameHold` | stops every participant's clock after the same tick (§3.6) |
| `EventGameSpeed` | sets every participant's rate from the same tick (§3.6) |
| `EventWraithWaitRestart` | starts every Wraith's wait over from the same tick (§5.4) |
| `EventSpeciesLandRequest` | allocates the species a fusion's personal materialize or spirit carried |
| `EventSwarmSpawnRequest` / `EventQuasarSpawnRequest` / `EventBehaviorSpawnRequest` | allocates a species; only the authority's script crosses one, a bus event defaulting to the player domain there, and another participant's is refused |
| `EventDrainDefeated` | advances the shared progression a region gates its spawns on |
| `EventCursorDefeatState` | folds into `session.any_defeated`, which `MonitorGlobalReset` answers with a new game |

The last two are the least obvious. Applied a lead early on its producer, a ninth
drain would enter the escalation and build that region's world before anyone else
had it, and a downed cursor would run `MonitorGlobalReset` alone — canceling every
region and clearing the map — until the next correction, published while the
authority was still in `MonitorActive`, put the pre-reset world back.

Nobody's input waits on any of these. What the player did is the drain dying or the
cursor going down, both Player-domain and immediate; the shared consequence waits
the same lead everywhere instead of on all but one instance.

A latch the barrier feeds needs a second rule: whatever the agreed artifact sets
must be cleared by the world it rebuilds, not by a later artifact. `MetaSystem`
clears the defeat latch on the `EventMapSetup` that carries `clear_entities`
without `preserve_loot`, and ignores reports produced before it, because the
un-defeat crossing arrives a lead after `MonitorArm` has already re-armed the
roster — long enough for the guard to fire a second reset.

A defeat settles before it crosses (`NetworkSystem.settles`): its owner's barrier
holds it until every crossing the owner made by the close of the defeat's tick has
applied there, and drops it if its undoing comes first. A cursor standing on a pylon
can reach zero heat and energy in the tick its own hits pay energy back: solo both
land in that tick, hosted the hits land up to a lead later, so a defeat they undo
never crosses, and one that stands crosses once they have landed, at once when none
was on its way. A gain undoes it only by paying more than it owes, the hits it took
past zero at its tick and while it waits ([Gameplay: Energy](gameplay.md#energy)),
so a volley worth less than the storm's strikes leaves it to cross.

Wind start/cancel are the opposite case: they are `ClassShared` outputs suitable
for a Shared FSM transition. They appear identically in every journal but never
on the wire, because a transported copy would duplicate the transition's local
output. Wind variation is sampled once per tick, before entity iteration, so a
participant's private drain count cannot perturb Shared RNG order. If a future
Player mechanic starts wind, it must cross a separate Bus request whose Shared
resolution installs the wind at the agreed tick. Drift start/cancel are the same
kind of output and take the same path.

### 3.2 The capture boundary

`ApplyTick` does not say whether a capture contains a given ordinary frame: a guest
whose link misses the lead produces a frame for T+3 that has not reached the
authority when it reads its world at T+9, so the capture is missing one whose
`ApplyTick` is already six ticks old — and the authority applies it late when it
arrives, in the order it arrives.

The capture header therefore records `CaptureHeader.Crossings`: one fence per
participant, `{source, seq}`, naming the source-local sequence through which this
world contains that participant's ordinary crossings. The local entry is the
contiguous prefix its own dispatchers have completed — the event queue returns each
sequence to `NetworkSystem` only after every local handler has run — and each remote
entry is the highest this instance has applied from that source. The capture body,
tick, map bounds and the whole fence vector are read under one world lock.

An install classifies queued and later-arriving frames as follows:

| Frame | Already represented by the capture when |
|---|---|
| Ordinary frame, any source | `frame.Seq <= Header.Crossings.Seq(source)` |
| Ordinary frame whose source the header does not name | never — nothing is claimed about it |
| Barrier-bound frame, any source | `frame.ApplyTick <= Header.Tick` |
| A hold, a rate or a reset | never — no capture's body holds one; a hold with `frame.ApplyTick <= Header.Tick` that its host has produced past has ended, and goes (§3.6) |

The sequence rule is the whole rule for ordinary frames — the tick never decides
one — and the tick rule is the rule for barrier-bound ones: they apply at one
agreed tick on every instance including their producer, so the tick is exact for
them. `Header.Tick` is the tick the capture was read at, which the barrier judges
by even once a projection has written that capture's world at the receiver's own
tick (§3.3; `NetworkSystem.AdoptSnapshot`, `capturedBy`): a frame that reached a
guest past its apply tick, with the capture read before it, stays on the barrier
and applies at the guest's next tick, and what the guest applied after the
capture's tick stays retained for every older capture still to come. What no
capture's body holds is never judged held (`snapshotContainsLocked`): the hold and the
rate, which are the clock's (§3.6), and the reset, which ends the run every capture
of it was read in. A new crossing whose effect no capture carries joins those
cases, or a guest a correction carries to its tick loses it for good.

This closes the guest-action pattern — a correction undoes the player's own
keystroke, and the next one puts it back a cadence later — because a frame the
capture never saw is kept even when its receive deadline is long past. The
host-cursor pattern — a correction installs a new host position and queued older
absolute positions then walk the guest backward — is closed by construction: the
authority applies its own frame at the tick every copy applies at.
The same fences are retained after installation, so a stale batch arriving later
is classified the same way.

Two deliberate asymmetries in how the fences are computed:

- The **local** entry is a contiguous prefix rather than the highest assigned
  sequence, because local dispatch can complete out of order: a capture racing an
  input that has been encoded but not yet dispatched must not claim it. Completions
  that arrive ahead of a gap are held until the gap closes. An own crossing an
  install discards as already held closes its place too: the written world holds
  its effect, and nothing else would ever dispatch it.
- Each **remote** entry is a maximum rather than a contiguous prefix. Within one
  link a source's frames arrive in order, so the two are the same number in every
  topology the CLI builds; where they could differ — a frame overtaking a lower one
  across a relay — the maximum costs one cadence of a frame looking contained when
  it is not, and the contiguous prefix would instead stall on a frame the receiver
  refused for a full queue and will never see, making that producer replay a growing
  suffix at every correction for the rest of the session. The bounded, self-healing
  failure is the one worth having.

A batch names its run and one naming another is refused, so a run has to end on
every instance. The reset applies at one agreed tick, and a guest it reaches late
is still in the old run as its host's first epochs of the next arrive: they and
their syncs are kept for the guest's own reset, `NetworkCommitLateTicks` at most and
each source's within its share of the schedule (`NetworkScheduledPerSource`, and as
much of `NetworkScheduledBytes`), and taken as it lands (`otherRun`, `takeAhead`), as
the host keeps those of a guest that ran a tick ahead. Only the authority ends a run,
by its reset or a transition its machine took into one, and all it sent of a run
precedes its first epoch of the next. A guest still in the old run a tick after that
epoch, its clock past the authority's last epoch of it, has lost what would have
ended it (a refused epoch, a relay that left, a transition its own machine refused),
which nothing sends again: it ends the run itself (`leaveRun`), applying nothing more
of it, and the new game's first correction brings what its roster missed. An epoch of any
later run says the same, so a guest cut off for several games ends each in turn. Two resets
settled in one tick would advance the run twice, so the tick that leaves a run
applies nothing else, and a new path to a reset is checked against that. A held guest
takes that epoch as its resume: a new game its host starts from a hold sends a guest
standing a tick past that hold no later epoch of the old one.

A hold, a rate and a run's end each cross once, so every capture's header says them again
for whoever lost that frame: whether a hold stands, whether it waits for its host's start,
and the rate (`CaptureHeader.Held`, `Start`, `Rate`). A guest hears its authority's, off its
way up and under the term held, whatever becomes of the index or the body behind it
(`Corrections.hear`), and only where it is news (`NetworkSystem.HearAuthority`): a hold where
none stands or is scheduled and that authority has produced nothing past the header's tick;
a rate other than the one played, with none crossed since. It goes back on the barrier as
the authority's own crossing at the header's tick, so it applies, lands late and is
journaled as one does. A viewer's clock comes on its feed, and it hears nothing here.

A header of a later run says this one has ended as the first epoch of that one does, which a
game waiting for its host's press never sends: the guest ends its run as above, and waits in
the next where the header says it waits (`GameResetPayload.Wait`). One of an earlier run,
more than `NetworkCommitLateTicks` past the tick this instance saw that run end at, is a
successor's that took the term before the reset reached it. A run only counts up, so the
guest closes its link to that authority, as it does a stalled one's (§3.5), and its run
redials into its place there.

### 3.3 Projection

A correction may describe a host tick behind the guest's present, and a world is
never written at a tick the receiver has run. The capture is resolved into the
staging world, which is then made this instance's predictor — it drives no cursor,
holds this instance's owner-authored cursor values, and stamps by this instance's
own lead under the session's authority — and simulated forward to the live tick. The
live world is moved onto that projection at the tick it is on, so a transition the
guest has already made is neither torn down nor rebuilt, and the clock never moves
backwards. A projection the live world already equals on the compared surface and
in every other part is taken as a hash-only answer is: only the clock and the
barrier are written. `snapshot.projected_ticks` is the distance; a capture level
with the clock projects zero ticks and still takes the open epoch, which is where a
late-arriving record lives.

The projection is fed what the capture does not contain and this instance applied
after it: its own ordinary crossings past the capture's fence for its source, the
other participants' ordinary crossings past theirs, and the barrier-bound
artifacts due after the capture's tick, each at its own apply tick. Fences, not
ticks, choose membership; the tick a crossing was due at only bounds its age. The
live barrier is the one source: it retains each artifact until a capture read at
or past it is installed, and the staging world's barrier, which outlives an
install, schedules nothing of its own and drops what a refused projection left there as
the next begins, so each projection applies an artifact once, and a pair's
landing of this run's own meets there the bound it met live. A crossing still pending on
the live barrier is not fed — the barrier applies it at its tick, or its next once that
has passed, and an install leaves the barrier and the D-18 queue alone, but for what a
world ahead of the clock holds already or a roster change it is past dropped (§5.4),
whose own placements it settles and records for a replay (`PlayerResource.SettleHeld`);
a change that applies here, or whose frames come behind that world, leaves its own for the
next install to settle, a session's opening write, or the handoff that makes this run the
host. Retention is bounded by ticks, and each source's by records and bytes, so one
that crosses far faster than the rest drops its own; if the local suffix has a hole,
none of this instance's own crossings are fed and the replay is reported skipped, rather
than guessing at a partial history; the others' and the barrier-bound ones still are.

A commit simulates off the live world lock (`StagedInstall.Commit`). One hold of it makes
the staging world the predictor and feeds it; the ticks it is behind run with the lock
free, live ticks beside them; and a second hold takes the owner-authored values and the
lead anew, feeds what applied since the first, simulates the ticks the live world ran
meanwhile, lands what is still past due and writes. So no live tick can land between the
tick the projection reached and the write. A projection of no ticks takes one hold.

The second feed leaves out what the first took: a retained artifact by the place it was
retained at, an own crossing by its sequence. A hole met by the first keeps this instance's
own crossings out of both. An arrival that applies between the two lets go of what is
retained of its identity, so what that one crossed since the first feed waits for the next
capture, which holds it.

The write compares the staging world's stores against the live ones where they stand and
moves the cells that differ; neither world is captured for it. A projection that panics
refuses its capture with nothing of the live world moved, and the staging world goes.

The staging world's `Config` is written out field by field (`App.newStagingApp`),
and a field left out takes its default, so it names what decides the simulation and
an install does not write, as the run's tick: `World.tick` stays as built, and the
header's `TickInterval` moves only the clock. Without it a projection plays ticks
the live world does not (`TestAStagingWorldPlaysItsRunsTick`).

A projection goes no further than `SnapshotProjectTicks` (80), and retention keeps
all that one as long may lack, `SnapshotReplayTicks` (100) of crossings, the first of
which may have been committed `NetworkCommitLateTicks` past the tick it was due at. A
capture further behind the clock is refused ahead of its staging, and again in each hold
of the live lock, since the clock goes on between them; so is one whose game a reset
ended by then. Nothing of the live world has moved by then. A guest whose host stood still is
that far past everything it is sent: it installs nothing and answers no index while
its pacing stands the gap out (§3.5), since nothing it asked for could be installed,
and the first index inside the span it answers with the need of a whole world. Its
host reads the silence as it does a lost answer's, and sends it bodies with the index
beside each, so the first it answers ends that.

A capture ahead of the clock is a join or a jump and is adopted at its own tick, a
jump's no further than the horizon its chunks were taken inside ([Services
§8](services-and-networking.md#8-wire-frame-and-session-messages)), which its header
is held to as it is resolved; within `NetworkHoldTicks` it waits ([Netcode design
§2.1](netcode-design.md#21-the-playout-buffer)).

Consecutive simulation events are not coalesced on the wire. Two cursor placements
may consume different glyphs or cause different collision and progression effects;
discarding the intermediate event would change gameplay. Batching, selective
state repair, and presentation work are the safe optimization layers.

### 3.4 Predicted derivations

A guest's Shared state is not monotonic across a correction that disagrees with
it: a correction can restore a species the guest killed with a crossing the
authority had not yet applied, and the projection kills it a second time. For
Shared state that is right: the FSM, the kill tallies, the adaptation and the
genetic registry are all in the capture, so they are repaired and re-derived
together, and a projection re-derives them at the tick the guest had them.

Player-domain state is not: loot, the boost grant and every presentation burst are
in no capture and nothing rolls them back, so a second derivation would announce
and reward one kill twice.

The bridge is therefore phased. A Shared-domain `EventSpeciesKilled` raised while
`World.PredictsShared` — a live session in which somebody else authors — is stamped
`event.PhasePredicted` and its payload entered in a ledger keyed by the dying
entity. Recording is idempotent, so a re-derivation after a rollback adds nothing.
An install reads the ledger's answers off the authority's world as installed, before
the projection re-derives over it, settles the ledger by them once the projection
stands, and leaves alone a death the capture predates.
An entity the authority does not have is proved dead and raised once as
`EventSpeciesKillConfirmed`, and one the authority still holds a convergence floor
later is dropped as the misprediction it was. So is one past the authority's shared
allocator: it existed only here, and the install re-issues its id to whatever the
authority spawns next.
`LootSystem` and `BoostSystem` consume the confirmed form and ignore the predicted
one; everything else consumes `EventSpeciesKilled` as a solo run does, because the
capture already reconciles what it holds.

Three cases close the edges. An instance that stops predicting — it took the term,
or the last peer went — releases everything it holds, because the world it predicted
is the only one there is. The session it reads is a latch (`World.LatchSession`)
that moves only between ticks — as one opens, and where the transport, a link or
the authority changes — so no derivation's phase shifts inside a tick, and each
change is journaled ([replay journal](logging-and-diagnostics.md#9-replay-journal)).
A reset drops the ledger, for the reason it drops the replay suffix. Past
`parameter.PredictionLedgerMax` the oldest entry is released unproved rather than
discarded: losing a player's progression to a bound is worse than paying it a
cadence early.

This is the edge-triggered half of what the FSM's `reconcile = true` lifecycle
replay does for the level-triggered half (D-19). Neither covers the other: a hold
that follows a Shared region is re-derived from the imported state, and a one-shot
reward is held until the state that caused it is proved.

### 3.5 Command frames, the commit and pacing

Each participant stamps its own crossings with the lead its own path asks for, and
nobody defers by anyone else's. The authority stamps every committed copy with the
epoch's age at commit (`WireBatch.Age`): how many of its own ticks after production
it applied the epoch, which is the up path and the clock offset the producer's lead
has to cover, measured where they are paid. A guest reads its lead every tick
(`ownLead`): the worst age at which its epochs came back committed since the last
reading, the newest epoch's standing in between, since a spike on a stream holds
a burst that returns in one tick and the newest alone would hide it, plus
`NetworkRelaySlackTicks` for the authority to relay it, held between
`NetworkBarrierMinDelayTicks` and `NetworkBarrierMaxDelayTicks`; the authority's
own is the minimum, one tick, from its first reading, with a peer or alone, since
nothing commits its crossings late and it holds no window; and a guest no copy has
reached uses the default `NetworkBarrierDelayTicks`. A participant behind a relay
reads the same copy, which reaches it down its path, so no link has to measure a
trip for it. A guest's lead in
force is the worst reading of the last `NetworkBarrierRenegotiateTicks` (`leadOf`):
it rises at once and falls only as the higher readings age out of the window, to
the highest still in it, so a momentary trough is not climbed back a tick at a time
and a passed spike does not step down one tick a window; the window is 300 ticks,
15 s at the default tick, longer than the gap between the spikes a slow link
repeats, so a spike's lead holds until the next
([netcode design §3.5](netcode-design.md#35-the-divergence-harness)). The age rather than a
probed round trip: a probe measures both directions and a stall on the way down
raised a lead the way up never needed. Each change is a local, journaled
`EventPlayoutLead`, so a reproduction switches on the same tick.

The authority commits. A guest sends its epoch raw; the authority applies an on-time
crossing at its stamped tick, a late one at its own next tick, and one more than
`NetworkCommitLateTicks` late as void — applied nowhere but on its producer, which
already applied it, it only closes its source's fence, so the next correction takes
it back and its producer's projection stops replaying it. A source lands
`NetworkScheduledPerTick` (32) crossings on one tick: the authority commits the
rest at the next ticks with room, in the order made, as it commits a late one, so a
burst aimed at one tick, or what a host takes in at once after a freeze, spreads
over the ticks after it, and one its schedule refuses it commits to nobody
([Services §9](services-and-networking.md#9-poll-boundary-and-receive-lead)). A
producer stamps its own to that share, so the commit moves only a late or an
overfull epoch, and an instance behind applies its overdue copies a share a tick. It
relays the committed copy with the ticks it chose. Every other participant applies
another's crossings only from that copy or the authority's own epochs, and passes a
raw one on toward the authority. It takes both from its **way up** alone, the
authority's link or the relay's it follows (`NetworkSystem.WayUp`), whatever an
envelope says of itself, and the authority takes neither from anyone; one with no way
up takes nothing but an epoch of its own back, and follows the link that one went out
on (§5), and, off a link it offered one on, the host's of the next game, which ends its
own (§3.2). A producer with a link of its own is heard only on it, where that is no peer
link that brings nothing, a bot behind its holder only on the holder's, and a person
behind a relay on the link that carries it (§5); its identity on another is refused, at
the authority and at each relay on the way, and one nobody holds has no link. A slow or
stalling participant therefore delays only its own actions and pays for the corrections
that repair its own early copies.

A guest paces its clock against the authority (`observeAuthorityEpoch`): it trims its
tick interval, by up to `NetworkPacePermilleMax`, until the latest authority epoch of
`NetworkPaceWindow` lands between `NetworkPaceBandTicks` early and
`NetworkAheadTicks` late, and steps whole ticks past `NetworkPaceStepTicks` of error
when the earliest epoch of the window shows it too, so one jittered arrival trims
rather than freezing the world. Where the window's readings rose, its authority keeps
under its rate and makes good only that share of each tick stood out, so the step is the
lateness the window closes at times the ticks the guest took over an epoch (`standOut`),
read off the earliest arrivals at either end, which no spike moves. Epochs read in the
`NetworkPaceServedTicks` before a step is served are not sampled, since they measure the
lateness it answers, and a correction that puts the clock on ends what is left of the
stand. A driven guest takes both as a played one does, headless (`drive`) or watched
(`player.advance`), draining its link at each tick it stands out. Wall pacing only: the
simulation step is fixed, so a trim shows as the world running a few percent fast or
slow while it settles. In the band every committed crossing reaches the guest before its
tick. `NetworkAheadTicks` lets a guest run ahead: each tick
shortens its own lead by one and lands everyone else's crossings on it up to a tick
late, repaired by its own corrections alone. It is zero: measured at 150 ms, a tick
ahead saved at most one tick of lead and tripled the corrections that moved a
placement on the guest that ran it.

A join catches up as its host's newest tick closes, and a headless guest opens its next
half an interval on (`drive`). At once, it would stand a tick ahead of its host at the
late edge of the band, where its pace rests, an authority's crossing reaching it with
what the join took as its whole margin; a whole interval on, its own epochs would race
its host's tick and cost it a tick of lead ([readings](netcode-design.md#35-the-divergence-harness)).

While authoring, the authority evicts a participant whose epochs, over
`-slow-window`, reached it late at least `-slow-late` times a second of game time
while its link carried at least `-slow-bytes` a second of it (`driveEviction`).
Epochs rather than crossings: a player sweeping the pointer is not a slower link
than one standing still. The first window after arrival or a change of rate is
grace, and only a participant's own raw epochs count, so its actions relayed to the
others never mark them. A link is evicted with the bots it holds once what it sends
over the window passes `NetworkIngressBytesPerSecond` for itself, each bot it holds
and each person the authority has no link to (`driveIngress`). `-slow-window 0`
turns off both. An eviction only closes the link (`DropParticipant`): the
participant departs as a lost link does, a Wraith with the bots it holds (§5.4),
and a person's run redials into its place. The authority sends every committed
copy down each of its links, the producer's included, so a producer knows which of
its epochs were committed; one with nobody behind it reads the copy's age alone,
its frames left off (netcode §1).
On a handoff a guest resends to the successor, in its next epoch, the retained
crossings of the epochs that never came back (`ResendUncommitted`); the successor
commits them late and refuses by sequence any it already holds from the
predecessor's copies, so a lost authority costs a player only what the commit bound
voids. Every receiver takes each source's crossing sequence once
(`NetworkSequenceWindow`), whatever epoch carries it.

An authority that cannot keep its own tick sheds what it carries
(`Authority.driveShedding`): when over two `-shed-window`s running its scheduler
dropped more than `NetworkShedShare` of the ticks it owed in each
(`engine.ticks_dropped`, the debt it drops past two ticks), it dismisses its newest
bot by identity, or with none left its newest player, never itself or a Wraith.
Played or headless, nobody is asked. A pause or a hold drops no tick, and a new run
or a departure starts the count over, so one shed waits two windows for the next;
an arrival does not, so a host joined in every window still sheds. A freeze the
links survive, a joiner's capture on a slow host, drops its debt at once in one
window, past the share as that window may be, and sheds nobody. The
dismissal carries `Shed`: every participant reads which bot or player went and why,
and the dropped one starts a local game saying so. `-shed-window 0` turns it off.

A session needs of its host some 45% of its rate: beside one that keeps it a guest stays
within what a correction reaches (`SnapshotProjectTicks`, §3.3), standing out the share
its host lacks. Under it a guest leaves the reach once in each window its pacing reads, at
40% for 80 ticks at a stretch and a seventh of the time, at 30% for 350 and half of it, and
is corrected in between. Shedding is what ends that: the host dropped its `NetworkShedShare`
long before, so it dismisses a participant every two `NetworkShedWindow`s until it keeps
its tick, a lone guest within 30 s; with `-shed-window 0` the guest plays on so
([readings](netcode-design.md#35-the-divergence-harness)).

A host whose loop stalls sends nothing while its port still answers probes. A guest whose
floor stands breached, and that took none of its authority's epochs for
`NetworkLinkDeadAfter`, wall time over its own ticks at the rate played, while the link
answered, closes that link (`Authority.watchStall`), and what follows is a silent link's
loss (§5.1). Behind a relay it closes the relay's link by the same wait, and only where the
relay's own tick, which its echoes carry, stood still as long: one that ticks judges its
way up itself (§5.4). A host only slow is kept, since its epochs still come, however long
the floor stands breached. One that stands still has no ticks to count, and counts on the
wall wherever its host's last word is not that it holds the session: since its next host's
record (§5.1), or as a hold is over (§3.6).

A session policy on the wall clock lives in `Authority.drive`, which the correction
loop reaches between ticks and a driven run once per `App.Tick` call, however many
ticks that advances, and at each tick its pace has it stand out. One that crosses needs
a running transport, which a replay has none of, and restarts its own watch as it
crosses, since the roster it reads (`WorldRoster`) shows the crossing only as it
applies, a lead later.

### 3.6 Holding a session

A session stops only as a whole, and only its host stops it. The host's `:pause`
(Game → Pause) crosses `EventGameHold`, admissible from the authority alone, so
every participant applies it at one agreed tick, completes that tick and takes no
other (`TimeControl.SetHeld`). A guest's `:pause` is refused, and a second one
before the first lands asks nothing more. A held participant still drains its
links and answers the link probe off the tick, so a hold times nobody out, and the
host sends the held tick's round once, whatever its schedule said
(`Corrections.publishRound`), so every link proves the held world, and again to a
survivor that reports to it under the hold, one that joined its term or that lost its
link, once half a pass at most (`Corrections.sayAgain`), a relay passing it on to one
behind it. That round's
header says the hold, to a guest that lost the crossing (§3.2); no body carries the
clock, so an install leaves a hold or a rate scheduled at or before its tick to apply.
A hold whose tick a guest has reached lands between two ticks, settled at once
(`landLateHold`): one whose crossing came late, or was lost, where it found the guest,
one the held round carried the guest to at the held tick, each before that round's proof
is kept. A guest that ran
further stands that far past its host and resumes on the host's first epoch past
its own tick. A hold its host has produced past has ended, and goes.

The host's next `:pause` ends its own hold at once, uncrossed: a held host sends no epoch,
so the first one its next tick produces, admitted past a guest's own tick
(`NetworkResource.OnAuthorityAhead`), resumes that guest once the drain that carried it is
done. Ahead of that tick, in the pass that ends the hold, the host says so on every link,
with the held round's index and no hold in its header (`Corrections.HoldEnded`), and a
relay passes that on: should the tick never close, its guests ask it once a pass and leave
it a window and two passes on, as they do a next host that stops (§5.1,
`Authority.standing`), and the hold is the next host's to end. A guest stands on its
host's word that it holds for as long as that is the newest it heard, by the tick it
describes and not by when it came (`Authority.hears`); one that joined under the hold and
heard nothing yet waits on, and a relay past the held tick, which can serve nothing of it,
passes the word on all the same (`Corrections.sayNewest`). A `:pause off` asked while the
hold still crosses ends it as it lands (`MetaSystem.handleHold`): the host takes the tick
after, and its guests resume on the epoch that follows. A script's own `:pause` is refused
(`scriptTarget.Emit`): its driven loop takes no step while the run is held, so nothing of
its timeline could end it. `:new` ends a hold before its reset crosses, which would
otherwise wait for a tick nobody reaches. A hold outlives a lost host: its successor keeps
it for its own `:pause`, as a person's fork does in the session it goes on in (§5.5),
unless a script or bot drives that run and nobody there can give one. An end no command
made goes through the request a command makes, settled at once: the hold ends in the pass
that dispatches it, on the run as on its replay, which has no link to hear it.

A new game's start is this hold, marked a start (`engine.HoldStart`). A reset whose
`GameResetPayload.Wait` is set holds every participant as it applies, which the
scheduler's unpause of the new game leaves standing, and the host's first press
ends it as its `:pause` would, each guest resuming on the host's next epoch. A
guest's press does nothing, and its status line reads "Waiting for the host to
start". A host nobody plays (`-serve`, a fleet session) never waits, and a
scenario's own reset carries no `Wait`.

A joiner admitted to a held session lands held. Its gate captures the held tick
itself, since a held session never reaches the playout lead past it, and sends
after the world what crossed to apply past that tick
(`NetworkSystem.PendingAfter`), which a capture there does not contain, each epoch with
its age, by which the joiner holds it to a departure as its host does; the offer's `Held`
holds the joiner at the world it installed. A relay's gate does the same with the world it
proved at the held tick (`Corrections.ProvedWorld`), kept while the hold stands for a join
that arrives after the proof. A hold that reached the relay late found it past that tick,
and the proof serves all the same, since its header says the world stood held
(`Corrections.serves`), with what the relay has applied since. A hold that lands while a
gate waits for its lead ends the wait at the held tick (`KeyframeAt`, `ProvedWorld`), and
one that ends while the held world is read starts the gate over, running, until its join's
deadline (`Membership.gateJoiner`): a relay past the held tick reads as held until its
host is past it too. A journal records the hold with the world the join installed
(`JournalCapture.Held`, `Start`), so a replay holds there as the run did, and the resume
the run recorded ends it there. A joiner admitted while its host's new game waits for the
host's press is held as a start (`SessionOffer.Start`): it waits as every guest there
does, and the host's first epoch starts it with nothing said. The world it waits in is the
boot's: the scenario's initial states settled and drawn, nothing a tick counts
([FSM §5](fsm-and-configuration.md#5-tick-processing)).

A roster change crossed under a hold stays scheduled until the hold ends, since a
held session reaches no tick to apply it at, and applies then in the order it
crossed. A player whose link drops under one is crossed out and no Wraith yet; the
door reads it as away from the crossing on, and its key takes the place back held
(§5.4). Since a held host flushes nothing, what it crosses under a hold reaches no
guest, relay or successor until the resume: a guest's barrier holds no roster
change meanwhile, so a guest's rule reading `arrivalScheduled`, or a mark an
arrival clears, needs another source.

A session runs at its host's rate as it stops at its host's hold. The host's
`:speed` (Simulation → Game speed) crosses `EventGameSpeed`, admissible from the
authority alone, so every participant changes rate at one agreed tick, and a
guest's is refused (`speedRefused`). A joiner adopts the rate its offer's anchor
names (`configForJoin`), a script's or bot's pace included, and every driven run
paces at its own clock's rate, which the crossing moves on a seat as on its holder.
The authority's per-second budgets (`driveEviction`, `driveIngress`) count a second
of game time, and a window the rate changed in starts over, grace for lateness alone;
its silence window (§5.4) is wall time over its ticks at the rate, 15 s at any, and
starts over the same way. A replay presents the run at the rate its clock held,
which the journal's opening anchor names and its records move. Nothing caps the
rate: the host chooses it, every status bar shows it, and an authority that cannot
keep it sheds load (§3.5). A guest on its host's machine at 8x held a lead of 3 to
4 ticks, 19 to 25 ms.

A session's server tells everyone in it a line the same way: the authority crosses
`EventSessionAnnounce` (`Membership.Announce`), not bound to the barrier since it
changes no world, and each instance shows it as an announcement, one printable line
of `SessionAnnounceMax` bytes (`MetaSystem.handleAnnounce`); a relayed player and a
spectator read it as they read every committed crossing. A fleet session says what
its router orders ([router: Announcements](../tool/vif-router/README.md#announcements)),
and any dedicated host that it is closing as its drain begins.

## 4. Correction pipeline

The pipeline, the descent and the playout buffer are [Netcode design §2](netcode-design.md#2-the-correction-pipeline).

## 5. Membership, topology, and authority continuity

Roster changes are shared artifacts produced by the coordinator. The instance a
participant is behind reports its lost link: the authority any link it holds, a
guest one that joined through it or was behind it (`NetworkSystem.down`), since the
loss of a link beside leaves the participant carried and its departure would close
every link it has. A guest's report is a notice it floods, taken only on the link that
carries the participant it names (below), at each relay it passes and at the authority;
anyone else it reaches drops it. The authority turns the report into one departure at
one apply tick, which leaves the participant's cursor waiting as a **Wraith** (§5.4). A
person nobody is left to report, its relay gone, the authority retires on its own
word once it has had no news of it for the silence window (§5.4).
A mid-run join is admitted to transport before its capture is read, so
traffic produced during transfer is buffered rather than lost. The join waits for
a capture far enough past admission to include pre-admission epochs and refuses a
catch-up gap past `NetworkJoinCatchUpTicks`, or one still wider than
`NetworkJoinLagTicks` (the default lead) once it has caught up. A gate with no world
to send by `NetworkJoinReadyTimeout`, as a relay's is while its proof has not come,
refuses its joiner the same way (`joinBehind`); a bot seat retries each, since a
fresh attempt brings a fresher world. A joiner drives no cursor until its own
exists: the arrival binds it, or a correction that already holds the arrival, whose
fence drops the crossing, binds it by identity (`RebindCursorRoster`). State a
joiner takes on arriving is therefore derived there too, never only in the
arrival's handler. Its world holds no roster entry for it until its arrival
crosses there, while the authority's may already, so what the run itself is, a bot
seat, is its own word (`Instance.Seated`), never read off its entry.

A gate's lead counts the ticks of the game its offer names. A new game that starts
under it ends the wait (`KeyframeAt`, `ProvedWorld`), and the host refuses the
joiner at once as `ErrSessionMoved`, as a relay does one whose seat the authority
gave in the game before (`Membership.gateJoiner`). A gate that begins after the new
game hands that game over, and the joiner's run, built on the one before, reads the
world's session counter as the same refusal (`StartJoinSession`); no other mismatch
reads so. The run then joins the new game anew, as at the seat (`App.joinAnew`): a
player's run and a bot seat dial again, and a driven run ends on the refusal.

A join its player started (`-join` at launch, `:join`, the Multiplayer page) holds
nothing in the session until their press. Its handshake previews the session
([Services §8](services-and-networking.md#8-wire-frame-and-session-messages)); the
run fetches the scenario it lacks, builds and checks its world on the preview, says
it is ready, and asks on the start screen's button, on every host and every run,
the launch's or a later one: "Click or press a key to join *host*", "Press a key"
with the mouse off, "Tap" after a touch. Under the button stand what the session
plays and how many play it, of the ceiling its host set where it set one ("duel · 2
playing"), and where its scenario came from when no root here held it ("Scenario
duel came from the host: 3 files, 1.0 kB", or "found in your downloads"), from the
offer the dial was shown (`Membership.JoinSteps`). Once pressed the button goes and
the screen stands, its status line saying what the join is at, until the session's
world is installed; a join that seats without a press shows it the same. A key that types or moves, or
a click off the status bar, seats it; the operator's keys work over the wait as over
a held game, the command line, the menu, help, mute and quit, and seat nobody, Tab
and the other function keys do nothing, and Ctrl-C leaves (`App.joinPressed`,
`Router.Operates`). With places of its user's waiting in the session the ask names
them, as its preview's roster holds them (`Membership.KeptPlaces`): one, "…to rejoin
*host* on slot S", which any press comes back to, or several, "Press S, T or U to
rejoin *host* on that slot", where a slot's digit takes that place and any other
press, a touch's too, the first (`joinPlace`); a run that seats without a press
waits for one where it keeps several, or one kept at another host. That one is named
after them, "; S takes back your place from *link*", and this host is shown its key by
the dial its digit asks for, any other press leaving it unproved
(`Membership.PlacesElsewhere`). `-place <slot|new>` names the place at the
launch. A join that waits with a place kept may reset its identity instead: its
start screen shows a round `!` under the prompt, on every host alike, which a
click, a tap or the `!` key opens as a question (Reset Identity:
"This clears your saved identity for this game and joins you under a new one. Your
progress in this session will be lost."), Enter resetting and Escape or a click
outside closing it (`App.askIdentity`, `render.LayStart`). The run's start screen
offers it once the dial showed a place waiting under a key it proved. The
page asks before its program runs, so it offers it where a place it keeps names the
game joined (the place's `link`, the session id a link ends with: `keptHere`), was
written inside the time a game keeps a place and is held by no open tab, dialing
nothing to know, and its program asks it for the answer as it reads its join
(`pageJoinsNew`, the page's `identity` feature); a cached older program, which
does not ask, has the page load again with `-place=new`, taken off the address
once read (`forgetReset`).
`:identity reset` does the same from the command line, and the menu's Multiplayer
page has it as a row (`mode.Session.ResetIdentity`). The press then joins
under a new identity.
The seat binds the identity the run's port and world were
built without (`PendingJoin.Hand`), and the run replies and meets the gate as
any joiner does. The host keeps the dial for a ready period of 30 s, and tells
its player who is ready to join and waiting for their press; a press
after it dials again and seats the world already built while the session plays the
game it was built for, and a session that started another game meanwhile is joined
anew, already pressed (`Membership.TakeSeat`). A press refused for a moment dials
again after a wait that grows, as every redial does (`network.Redial`), while the
rejoin window lasts, so it stays inside its address's join budget; any other refusal
ends the dials at once. A press that seats nobody leaves the gate
standing with why ("Join failed: ..."), for the next press or a quit, rather than
ending the run. A run no player is pressing for seats at
once: a bot seat, a redial after a lost host, a run following its session to a new
game, a page or Android host that took its own start press, and any run with the
wait off (`-nw`, `[play] wait = false`). Nothing stands in for the waiting player on
the map; its cursor appears with its arrival.

The session is a tree rooted at the authority: the shipped CLI builds a star, a
guest seating bots or relaying people (`-relay`) adds a level, as a run behind it
does again, to `NetworkRelayHopLimit` levels, and in a migrate session every
participant but a seat or a browser also holds a peer link to the first candidate
(§5.3). So the authority sees links, each a run with a cursor and any mix of bots and
people behind it, and seats each cursor alike, whatever drives it and however far it
is. Every link is up, down or beside. A participant's **up** link is the authority if
it holds one, else the relay it joined through (`NetworkResource.Relay`) or adopted;
its **down** links are those that send it raw artifacts or were served a join within
the epoch window, which a reset starts over for one still in it, every link at the
authority. Raw artifacts go up; committed epochs and owner syncs go down with the
sender's own; a link bundles them, released when a drain ends, when the tick closes
and before any other frame, and correction chunks travel beside them, each admitted
once within a bounded window; a peer link carries succession records and departure
notices, which still flood. Corrections retain the authority's term, tick, hashes, and
chunks across relays.

Every instance takes a participant's raw artifacts on one link
(`NetworkSystem.ingress`): its own, or for a bot its holder's, where that link is down,
one it joined by however quiet, since one beside brings none; else the link that
**carries** it, whichever leads here from whom it is behind. A person is behind the
relay it joined at, named as it is given its place, at the authority and at each relay
between, or as its membership report names one (`CarriedOn`), so nobody else speaks for
it before its first epoch, and a relay whose own path moves takes those behind it along.
Another link carries it only once that one has gone, another relay is named, or
`NetworkEpochWindow` ticks passed with no epoch of its taken there, as when its run
found another path (§5.1); a link of its own takes over as soon as it brings one, a peer
link too. A departure, or a join given up, clears the record, but one named while that
departure was still to apply is its next holder's and stays; none is made for a place
away until its return names one. A run forgets a relay that departed as its way up too,
since the identity may be another's next, and one that turns out to follow it (Services
§9). An epoch and an owner sync name the authority they were made or committed under and
its term beside their run (`WireBatch.Authority`, `WireBatch.Term`), and one of another is
refused (`NetworkSystem.otherAuthority`): a host that split off is no producer here, under
one term with this one's or not, and what a survivor had on its way it sends its next host
again (§3.5). A link that brings a later term than the run was handed, or another
authority of the term held, by the way up's epoch or a correction's artifact, is no way up
any more (`NetworkSystem.LetGo`), until a record moves the run or that participant's place
ends: a relay passes on only what it took itself, and follows one host a term.

A relayed join — a guest's own bot on an in-process stream (`seatLink`), or a person
at the guest's `-relay` address — is served by the guest as a coordinator would: it
asks the authority to allocate the identity and, once the joiner installed the world
the guest last proved, to cross its arrival with what the joiner reported
(`MsgRelayJoin`). It asks on its link to the authority, or, holding none, on its up
link: each relay on the way passes the question on, adding the link it came up on,
and the answer comes back down those links (`RelayJoin.Path`,
`Membership.passRelayJoinLocked`); the first of them is the relay that asked, which the
authority, and each relay on the way, must hear on the link the step came on. One heard
on another, as for a moment a relay whose own path moved is, is refused as mid-handoff,
which its joiner's dial retries past; a path that names nobody, a link twice, or more
links than an artifact travels is dropped. A guest that took the session over asks
nobody, its door admitting as the host's does into the term it holds. A bot declares its
holder and dials no peer links, since it shares its holder's fate; its holder's
departure takes its bot group at the same crossing, to wait with it or to go with it. A
bot whose arrival applies in that tick, ahead of the departure or behind it, or after it,
goes the same way (`NetworkSystem.holderGone`), but for one whose holder is back by then,
whose arrival is crossed ahead of its seats', a new game's again included. A person declares no holder: it keeps its slot when its relay leaves, and, having no link
then, redials the relay's door for a window, then where the session migrates walks the
chain like a survivor does and plays on through whichever participant relays for others
(§5.1), forking when none does
(`Reach.cutOff`, `NetworkSystem.sendUp`). It is a leaf unless `-listen` names an
address, since it could not reach the host itself. The holder identity is retained in
the roster and Shared cursor across captures, resets and succession, and beside it
whether a bot drives the cursor (`CursorComponent.Bot`): every held one, whatever it
reports, and a run a graph plays itself (`-bot`), which holds nothing and says so at
its seat (`JoinerReport.Bot`) and of the cursor it boots (`SessionState.Bot`, a note
its replay reads). Hosts may remove any remote slot with `:player drop`; removing a
bot alone leaves its holder and siblings. `:bot drop` also lets a guest remove its
own bot. Both accept decimal or hex slots. A joiner names the holder its way in
stands for and no other (`Membership.wayHolder`): nobody at a door, this run on a
stream of its own bots', and through a relay nobody or that relay, so a bot joins
through its holder alone. The player's view of these rules is
[Bots](bots.md#ownership-and-leaving).

The authority keeps each relayed join from the place it gives until the arrival
crosses (`relayedJoin`). A relay's word that its joiner is in is taken for one of
them alone, from the relay it was given through, and once. One with no arrival by
`relayedLife` (20 s: the handshake past the offer, the gate's world, its install, and
the relay's questions around them), or whose relay, or the participant on the link it
was asked on, has gone, is retired as an abandoned one is, a place taken back to its
Wraith and a new one's identity to the pool, on the authority's next tick or, while the
session stands held, between two (`DrainOffTick`). The relays on one of its links have
`relayedKept` (4) new places on their way in between them, counted on the link since a
path is its relays' word, and the next is refused `RefusalStarting`, which a seat and a
person's dial retry in a moment; a player back for the place its key holds takes none of
them. A session opened, left or taken over starts with none, so its new host may give
out again the identity of a join still on its way in: the relay whose link that joiner
stands on gives it back, and has the dial it was for retry (`receiveRelayAdmit`).

A relayed join's frames are taken under the world lock (`onRelayJoin`), and its steps
are asked from the handshake's goroutine, which takes that lock to send
(`tellAuthority`), so a step the frame handler sends goes by `tellAuthorityLocked`. A
place taken back through a relay keeps its own holder meanwhile, the join saying which
relay carries it, or a person with bots waiting reads as a bot holding bots.

### 5.0 Who listens, who authors, who can be reached

Three questions the rest of this section depends on, and they have different
answers:

| Question | Answer |
|---|---|
| Who binds a port? | The coordinator: the instance started with `-host` or `-serve`, or a solo run that opened itself with `:host`; a session a solo run opens for its bots, or goes on in after `:leave` or a fork, binds none until `:host` opens it, but for a relay's fork from a host-policy session, whose `-relay` door goes on for the people it relayed (§5.5). In a **migrate** session a participant whose player turned Take over as host on binds one too, for peer links and joins, which it takes once it hosts, and while its player relays for others as its `-relay` door would (§5.3): `-listen` pins it, and asks for it by itself, the default is the coordinator's own port, and a machine already using that port falls back to an OS-assigned one; a successor's `:host` can open a second beside it. A player who did not ask, a bind that fails, a bot, a browser build, a person who joined through a relay without `-listen`, and every host-policy session leave a participant with no port of its own. A joined participant may also bind a `-relay` address, which admits people who cannot reach the host, and as the host's door once its run hosts. |
| Who authors? | The participant holding the current term. It is the coordinator until a handoff moves it, and a handoff moves *authorship only*. |
| How is a participant reached? | The coordinator is reached by `-join <address>`, or by the `vif://address/name` link a deployment issues when one address serves several sessions, `vifs://` where TLS fronts it, or through a guest's `-relay` door when the coordinator's cannot be, which the chain names and `vif-router` reaches through a reverse tunnel (§5.6); on one local network a visible host is also found with no address typed (§5.7). A participant that took the session over is joined the same way, at the address its `:session` names. Everyone else is reached through the **succession chain**: every participant that declared a port, in join order, with the address it declared and the door it admits people at, if one. The coordinator publishes it whole on `MsgPeerList`, signed, and carries it in the start gate's offer and the handoff record, beside the roster; a preview and a seat's offer carry none of it (`handshake`, which clears the chain alone: a new offer field only a seated participant should hold is cleared there too), so a dial learns where a session's players listen only once it holds a place and its build was checked. |

**A relay authors nothing and still answers for what is behind it.** The term holder is
the session's one authority, named to every participant, and it moves only where both
ends asked. A relay holds a narrower reach nobody is told of, since nobody else is
under it: it runs the join of whoever comes in behind it, passes their artifacts up,
serves their repairs from what it proved, and, cut off from its own way up in a session
pinned to its host, goes on as the host of that subtree alone, each run in it coming
back through the door it joined at (§5.5). Running `-relay` is its player's word for
that, where taking a whole session over is asked apart; whom a fork still loses is [the
todo's](todo.md#carry-over-a-relays-fork-whom-it-still-loses).

A successor is usually on another machine and cannot bind its predecessor's
address, so a successor that authors must already be reachable at an address of its
own (§5.3). Nothing is rebound: the predecessor's address is not reused, so there is
no `TIME_WAIT` race to back off from and no window in which an address is
half-released. What moves is which address the survivors dial, not which address
answers, and new players dial the same one: the successor's port takes joins as the
first host's did.

**Migrating is asked for at both ends.** A session ends with its host unless the
host chose `migrate` (`config.Membership.Migrate`: `-authority migrate`, `:host
<doors> migrate`, the menu's Authority field; a `:host` with no word keeps what
the run holds, `host` unless it was asked, on every shape), and a migrate session
moves only to a guest
whose player turned **Take over as host** on (`[play] takeover`, `:takeover on`,
saved and off by default) or pinned `-listen`. Both are off unless asked because a
migrating session shares the address of each guest that may take it over with the
other players, and a session whose host drops would otherwise expose a guest's
address on the open internet for a game its player never offered to host; nobody in a
session under `host` dials whom its chain names. With no guest willing, nobody takes a
migrate session over: each survivor redials, finds no candidate and forks, as under
`host`, but it reads `Migrating` meanwhile and its fork keeps every other player's
place (§5.5). The policy is the session's from its first offer
(`SessionOffer.FixedAuthority`, `Authority.Fixed`): a successor keeps offering it, a
scenario change reopens the door under it (`RestartAsk.Migrate`), and `:session` names
it. Under `host` the address *is* the session: an orchestrator replacing a pod at the
same address is the reconnect its guests want, and a guest's own port would be for
nothing.

A host started with `-no-cheats` refuses the grants (`:god`, `:demon`, `:energy`,
`:heat`, `:boost`, `:w`) to the whole session the same way: every offer carries it
(`SessionOffer.NoCheats`), a successor keeps it and a scenario change reopens under
it (`RestartAsk.NoCheats`), and each participant refuses them itself, since what
they set reaches the others through its owner's sync, which no host bounds. A run
that leaves the session takes them back, unless its own `-no-cheats` refuses them.

A session property a host sets travels four ways, and a new one checks each: the
offer (`offerLocked`), a joiner's wiring (`configForJoin`, which `alone` clears), a
leave that forgets it (`leaveSessionLocked`'s `left`) and the host's scenario change
(`RestartAsk`); `-no-cheats` takes all four.

### 5.1 Succession

If the authority disappears, the survivors walk the **succession list**: the chain's
participants in join order (§5.3), less the one that went, one away and a bot, whose seat
has a holder. It is a function of the chain, the roster and who went, all of which every
survivor holds; a local dial result is never an input. The chain is the last its host
published, whichever survivor that one reached: each sends it, as its host signed it, on
every link while it walks, takes a newer off any, and has it sent ahead of the record that
answers it (§5.3). A session whose chain names nobody still present has no list, and every
survivor forks.

Candidate *k* takes the term *T + k*, *T* being the lost authority's, and only when
its turn comes: the first's as its walk begins, the *k*-th's *k* windows
(`parameter.NetworkSuccessionWindow`, 5 s on the wall clock, since the session stands
frozen) after the loss, whoever counts, since the first may wait out a redial of the lost
host, or of its relay's door, that a run that redials nothing never makes
(`Authority.turnsLocked`). A receiver refuses a
record whose authority is not the candidate for that term on a list it reads for itself,
so two hosts that walked one list never share a term: its own chain, and what
the author's chain alone puts ahead of the author, a departure having dropped it here,
over the players the record says are here (§5.2). One from an author the receiver holds
away, which split off before the loss, is refused too (`HandoffRecord.Validate`). A term
names two hosts only where the lost authority's last departure reached one of two
candidates alone: each survivor then follows the first record it reads, and takes a
correction, an epoch and an owner sync from the authority it follows, not from its term's
(`Authority.admitWritten`, `NetworkSystem.otherAuthority`), as each of the two counts its
own group's reports alone (`Authority.onReport`). That is the split-brain rule,
and it needs no quorum, which could not serve the smallest session anyway: one survivor of
a roster of two is not a majority of two. A survivor follows the first record that reaches
it for the host it followed, and only that host from then on, so survivors that reach
different candidates play on as different games, each keeping the others' places (§5.2).

The procedure on each survivor is:

1. **Stop, and flood a loss notice.** Nobody plays on in a world the next host is
   about to replace, so a survivor freezes its clock when it sees its authority go,
   by its own link, which a host that stalls loses as one gone silent does (§3.5), a
   notice or a record reaching it first (`engine.HoldFreeze`);
   a session pinned to its host has no next host, and its survivor plays on (step 2).
   The freeze is the hold the session itself asks for, settled at once as the end
   of one is (§3.6), so a replay stands still in the pass the run did. Only a direct
   neighbor of the authority sees the link drop, and the departure crossing that
   would have carried that news is produced by the participant that is gone, so a
   survivor two links away opens the same walk from the notice, which names the
   lost authority by its term and its host, as lost, where a report of joining one
   (step 4) names it as joined: each is read once, apart from the other. With no walk
   open it takes that news, and a record, from its way up alone (§3.5), or from any link while it
   has none (`Authority.heeds`). Off it, a notice is dropped and a record passed over: the
   answer to the survivor's own notice brings the record again (step 3). One with no walk
   open that meets a later term where it would take the record, cut off before any notice
   came or its relay's record lost, asks that link with its own notice (`Authority.ask`).
   A host still running takes neither.
2. **Redial the host.** A person's run with a link of its own to its host redials it
   under the key its place waits under (§5.4), the first host at the door the run came
   in by and a host that took the session over where the chain says: a link that
   dropped on its side alone leaves a place the host's Wraith gives back, and the run
   admitted back replaces this one, as `:join` does. It waits up to a window, however
   many other survivors lost the host too, so a host that went silent costs that
   window; in a session pinned to its host, where no candidate's turn follows, it waits
   the away window, as long as its place does (`Authority.redialWindowLocked`), each
   dial after a wait that grows (`network.Redial`), saying "Host lost; playing on while
   reconnecting; :leave gives the session up", and `:leave` forks it sooner
   (`Membership.LeaveSession`). A host that is gone ends the redial at once: nothing
   listening, a refusal no retry helps, or no place for this run, which one its host
   dropped meanwhile finds, or one on a machine that slept past its Wraith's wait, and
   its fork says in place of a lost host; so does this run's own end
   (`Corrections.Close`). A run pinned to its host does not stand still for its redial:
   it plays on, predicting alone, and says so (`Membership.freeze`), so a game whose
   server ended goes on without a hitch and one whose link is gone a while is not
   stopped for it; the run admitted back takes its place, the host's world with it, and
   what it played alone meanwhile is the fork's or nobody's. A person in play a relay
   carries waits on that relay, frozen (`Authority.following`): it redials the host, and
   taken back plays on as another run, which closes the links of the one before it and
   serves the same door. Once its link to the relay goes the person redials the relay at
   the door it joined it at, for a window, as a person cut off from its relay does
   (below), and the host gives its place up on its key (§5.4). Where the session
   migrates the walk stays open meanwhile: it follows a record that comes, and takes a turn
   of its own or gives up only once the wait, a window while the relay stays linked, and
   that redial are over (`Authority.driveFollow`), or for a turn a pass short of the next
   candidate's, for its record to reach that one first. Where nobody's turn follows, no guest
   taking over or the session pinned, the wait is `NetworkFollowWindow` (two windows), and
   in a pinned one that relay's fork keeps the person's place (§5.5), who goes on in the
   session it opened (`Authority.endFollow`). The link's going and the notice may reach it
   in either order, and the notice again later; a bot and a script's run wait on no relay.
   The place is the dial's to prove while the redial and the walk last, and the run is its
   participant throughout: its key signs its notices, its links and, its turn come, the
   record it takes the term with (`Membership.LocalKey`, which answers through the
   loan, `Membership.lent`, while the run's own place is nil: what signs for the run
   reads it, never the place).
3. **Walk the list.** A survivor dials each candidate whose turn has begun, once a
   second, and announces itself on each link it opens and again on every link each
   pass, since the notice sent as the loss was seen is dropped by a peer still
   linked to the lost host, or by a full queue; a host that took the term before
   that link existed, or before that notice was read, answers with its record. A
   candidate whose turn comes takes the term if the session lets it move, with one
   self-check, retention: a host with no retained authoritative record has no
   baseline for a delta to name and would answer the first manifest with a whole
   world for every survivor at once. A join capture counts, so a guest admitted
   seconds before the loss is eligible. A record carries the roster with its slots
   and holders, the anchor, the chain and the evidence tick, so adopting it is one
   decision. The host starts its correction pump, a live script's or bot's included;
   only a harness publishes by hand.

   A walk ends with no turn taken on the word of the authority it lost (`Authority.regain`):
   an epoch of its since, or, as one that holds the session closes none, an index that
   says so, on a link here again or through the relay whose word opened the walk. The
   notice the walk repeats asks for that index, which a hold sends but once
   (`Corrections.sayAgain`), so a run that redials nobody takes no turn beside a host that
   is only paused. The survivor goes on with that one, and a second loss under the term
   opens another walk. A link alone ends none, since a host whose ticks stopped dials back
   too: while it stands a turn waits a window and a pass (`NetworkRejoinPassInterval`) for
   that word, and again after an epoch short of the tick the survivor stands at, which
   would leave it standing should that host stop again. Meanwhile another's notice is read
   and the next host's record followed as if the link were gone, and what that one's group
   reports once it is followed (`Authority.livesOn`). A redial of its own runs its course
   first and takes the place back, as the survivor's next epoch on a link its host opened
   does (§5.4), or the report by which it says it goes on, under a hold too, whose end
   would apply the departure its host crossed as the link went (`Authority.takeBack`).
4. **The host resumes its group.** Every survivor that adopts a record reports the
   authority it joined, by its term and its host, since two may hold one term and each
   counts its own group alone. The host resumes once every survivor's report is in, or a
   window after it took the term for whoever is missing; the lost authority's bots
   went with it, and nothing reports for a Wraith. Each survivor resumes on the
   host's first epoch past its own tick, as from a hold (§3.6). Its own ticks stand
   meanwhile, so the wait is counted on the wall (`Authority.standing`): each pass it asks
   its host, or its relay, for a word with that report again (`Authority.askStanding`), and
   an index that says the session is held has it stand for as long as that does. With no
   epoch of the host's for a window and two passes it closes the link it hears that host
   on, as beside any whose ticks stopped (§3.5), and the loss opens the next walk. Behind a
   relay it gives `NetworkFollowWindow`, since a relay that stands too closes its own link
   first and says so.
5. **Past the last candidate's turn, give up.** No record arrived a window past it, *n + 1*
   windows after the loss with *n* on the list, or at once with nobody on it, so this
   instance continues as an explicit local fork. In a session that does not migrate nothing
   walks: a survivor forks once its redial ends, at once without one, and a person
   its relay carries once `NetworkFollowWindow` passes with that relay linked, or as a
   person cut off from its relay does once that relay has gone (step 2); only that
   wait on a relay freezes it, a redial of its host being played through. A migrate
   session none of whose guests takes over has no candidate, and each survivor forks as
   its walk opens, or as the wait and the redial of step 2 end.

Retention *ordering* is deliberately not an eligibility test: the list decides who
is next, and a host a cadence behind a peer costs that peer one correction.

**Relaying is opt-in.** A run carries another participant's raw artifacts toward the
authority only for one that joined through it — its bots, a person at its `-relay`
address — unless its player turned on **Relay for others** (`:relay on`, the
Multiplayer page, `[play] relay`), which a browser cannot; others reach such a run
at the port taking over binds (§5.3), so with neither that nor a `-relay` door it
has nobody to carry. Anything else is dropped
and counted (`network.relay_refused`), so nobody's traffic lands on a run that did
not offer to carry it; a link already carried stays carried when relaying is turned
off. A candidate that is not hosting answers a survivor's notice with the record it
follows only when it carries that survivor, which then follows the host through it
and dials the host at its chain address for a link of its own (`Reach.dialHost`):
its artifacts go there once it opens, the relay lets it go as its epoch window
closes, and it redials that host on a loss as one that had a link does. A host
unreachable from it is tried `NetworkHostDialAttempts` times, each after a longer
wait, then followed through the relay for good, as is the coordinator a relayed
person joined behind, which has no chain address.
A participant with no path to its authority, a person whose relay's link went,
first redials the door it joined that relay at for one window, as step 2 redials a
host, and a relay still running admits it back into its place; a door nothing answers at
it dials again, since the relay's run may be on its way back. Refused, its place gone, or
past the window, it walks every candidate for one that carries it and
forks after a walk down the whole list (`Reach.cutOff`, `Authority.redialRelay`). One
that let its relay go with the link standing (§5) walks at once, and redials that door
as the link closes, its walk's time started over.
A guest whose own link to a host still running dropped, and whose redial cannot
reach that host, rejoins under its key through the candidates it walks to
(`Membership.rejoinThrough`): the port of one relaying for others takes the join as
its `-relay` door would and asks the host, which gives the place its Wraith keeps
back, and the guest plays on behind that candidate; a port not relaying refuses, as
it refuses every join while another participant hosts.

A person's run that forks goes on in a session of its own, as `:leave` takes it (§5.5):
the same identity, the next term, and `:host` at once, `:join` too but while it holds
the people it relayed, with every other player's place kept as a Wraith where the
session migrates, and where it does not none but theirs, who come back to it. A run
with no loop to take it there, a script's or a bot's, stays the fork, with
`network.fork` and a persistent `Host lost` badge, `Relay lost` where that was its
loss, and closes the links of those behind it (`Authority.giveUp`), who would wait on
it while it ticks: it opens no session to keep their places in, so its `-relay` door
turns whoever dials away for good (`errNotHosting`) and their redial ends there. It
refuses a higher term met later, because partition merging is not implemented.

### 5.2 The roster after a loss

A handoff preserves every surviving player's place exactly: identity, slot, key and
name. Who of them is away is the record's word, since each end holds what it applied of
the lost authority's crossings, and one cut off or a playout behind lacks the last: a
place that waits at one end and is dismissed at the other is no surviving player, and
one held away whose return is still to apply is here. The lost predecessor may differ
when its departure straddles the handoff, and any bot may: a seat crosses at its
holder's word, and a receiver a playout behind its relay may hold that crossing
unapplied when the record reaches it. The host produces the predecessor's departure as
the ordinary crossing, because it may, and the place waits as a Wraith (§5.4); a
dedicated host, which has no place to wait in, leaves for good with its bots. A
convergence floor (`NetworkSuccessionTicks`) after its group resumes, every independent
participant that reported no membership in its group departs the same way, its bots with
it: a survivor that followed another host, or forked. Whoever the host itself seated or
gave a place back since is of its group and reports nothing (`Authority.NoteJoined`).
The floor comes after play resumes rather than at once, so a survivor still arriving
through a relay hop is not sent away. One whose report reaches the host once its
departure crossed, the floor's or the one its lost link crossed, is given its place back
over a link that stands, with the bots that departure took, as a key's return gives one,
and its entry in the chain, which goes at everyone with that departure
(`Authority.takeBack`, `Instance.CrossReturn`): the floor is the deadline for the
report, not for the survivor. Its arrival stands behind a departure still to apply,
which then closes no link of its (§5.4), and its cursor stands everywhere, on its own
run too, as the session last committed it.

A place the lost host was giving holds at its successor. An arrival it crossed that is
still scheduled there applies behind the handoff, so the successor's roster has it
beside the record's as it takes the term (`Membership.withArrivingLocked`), under its own
key: nobody else is given its identity or slot, and unless its run reports, it waits as a
Wraith a floor later. An identity the chain alone names may be an arrival's that another
survivor heard, so it is given to nobody (`nextParticipantLocked`) until that floor, when
the successor drops each entry of the chain it took over that no cursor holds
(`Authority.reconcile`). A dial that finds every identity held meanwhile is refused
`RefusalHandoff`, which it retries.

A link that drops and comes back is heard again. An instance marks a participant
departed as it announces its lost link, and takes neither notices nor records from it
off a link that is gone. A link open again ends that mark where no departure crossed
for it, as at a guest whose notice a host still linked to the participant ignored; one
crossed out keeps the mark, so a second loss of its link crosses no second departure,
and is heard on the link that stands (`NetworkSystem.receiveAuthority`): a survivor
whose link to the next host blipped is answered there with the record, and its report
gives it its place back.

A fork with no loop to take it into a session of its own (§5.1), left with **no link
at all**, drops every cursor it does not simulate. Having no link is what makes the
drop exact rather than convenient: a departure is produced once at one agreed tick
because two instances must destroy the same shared entity together, and here there is
no second instance. A person's fork goes on in a session of its own with the places
§5.5 keeps. A fork still linked keeps its roster while a link
stands: a run with no loop sees its seats end on its fork (§5.5), and the last of
them going leaves it with none, when it drops as one left with none at the fork
does (`Membership.reportPeerLost`).

A departure, however it is produced, also clears what the instance had applied from
that participant. An identity returns to the pool once its participant is dismissed
(§5.4), and a crossing sequence starts at one, so a fence kept from the previous
holder would claim a capture already contains crossings the next holder of that
identity has not produced — and §3.2's install rule would then discard exactly those.

### 5.3 Reachability under `-authority migrate`

In a session that does not migrate none of this applies: the address is the
session, one instance binds it, and authorship never leaves the machine that
started the world.

1. A guest whose player lets it take over (`Membership.TakesOver`: `[play]
   takeover`, or a pinned `-listen`) binds a listening port before it answers the
   offer, so it declares the port it *actually* bound. `-listen <addr>` pins one;
   the default is the coordinator's own port, so a session is one firewall rule and
   the port a guest opens is one somebody already chose to open. A machine already
   using it — two guests on one machine — takes an OS-assigned port instead. A
   guest that does not take over, one that joined through a relay without
   `-listen`, a failed bind, or a session that does not migrate leaves a
   participant a **leaf**: it plays normally, declares nothing and is
   never a candidate. The switch is read as the run joins: turned on later it is
   the next session's, and turned off it passes this run's turn on the list
   (`Authority.trySucceed`).
2. The coordinator puts every declared address, and every door a relay tells it of
   (§5.6), in the chain and publishes the whole chain, signed, on `MsgPeerList` between
   two ticks, never under the lock it took the address under, and again as the session
   opens so a participant admitted early is not left holding a prefix. It completes a
   declared `:7777` from the join connection's remote address, because a participant
   knows which port it bound and not which address the world reaches it at. What reads
   as no address, gives its port as no number or is longer than a line joins no chain,
   since everyone dials the chain and is shown it, nor does a multicast address, or a
   loopback or link-local one but from a joiner whose own is one (`resolveDeclared`).
3. Every participant but a seat and a browser, which dials no `host:port`, dials
   the first candidate and keeps that link warm, so the instance that will have to
   author already has one when it does. A **successor chain** rather than a full
   mesh: N links instead of N², and the chain is the same
   either way, so the shape is one dial policy and can be widened later without
   changing an artifact. A candidate the connect does not reach is dialed as a
   followed host is (`Reach.dialSuccessor`): each attempt after a longer wait, then
   left (`NetworkHostDialAttempts`), since the walk dials it again should the
   authority go; another first candidate, or a link that stood and dropped, starts
   the attempts over.
4. Two participants that dial each other exchange `MsgConnect`/`MsgAck` — who is
   calling, running which build, and each end's proof of its key, the dialer's first
   and to no other than the participant the chain puts at that address
   — and nothing else: they already hold identities the coordinator assigned, so a
   peer link allocates nothing, offers nothing and captures nothing. Each signs with
   its own key, a run built on a dial the run before it made included, a `:join`'s or
   a redial's (`openDial`). Admission is roster membership, read from the world
   rather than from the coordinator's own list, and deliberately *not* the term: a
   survivor still electing is exactly who needs to open one. A dial spends its
   address's budget of peer links as its hello is read, as many as a join door's and
   apart from them, since a walk dials once a second; one past it reads how long to
   wait (`RefusalBudget`), which the dialer does, spending no attempt. Two that dial
   each other at once, as a new host dials its successor while that survivor walks to
   it, keep the lower identity's link: it refuses the other's while its own dial is
   out, at the hello and again at the proof, since that dial may start between the
   two, or have landed, and neither dials one that proved its link here until that
   link has had a pass to land. A hello alone marks nobody and holds back no dial.
5. The same port takes joins, which open with the session's name
   (`MsgSessionRoute`, empty for none) where a peer link opens with `MsgConnect`, so
   its first byte says which handshake runs. A join is turned away until this
   participant holds the term, as `RefusalUnknown`, or `RefusalHandoff` while a term
   moves; from then on it is admitted as at the first host's door, under the
   `-players` the session was opened with, which every offer carries
   (`SessionOffer.Players`).

#### Why the chain is beside the roster and not in it

**An address is not roster identity.** `RosterEntry` is compared by value:
`SameRoster` sorts two rosters and calls `slices.Equal`, and
`HandoffRecord.Validate` refuses a record whose surviving players — everyone but the
predecessor and the bots — are not the receiver's, place for place, whoever is away. An
`Addr` field on that struct would make a guest that rebound its port look like a different
roster and fail every handoff.

**The last list published is what makes it a legal succession input.** The list
(`SuccessionCandidates`) must be a function of state every survivor holds identically,
and a broadcast is identical only eventually. Its holder alone publishes the chain,
whole and under a higher count each time: a joiner goes at its end, and so does one back
in its place after its departure dropped its entry, where it dials in and declares its
port again or its holder's own record has it. A survivor walks down the last list
published, which each passes on (below), less whom the roster holds gone, or away with
no return still to apply (`Authority.walkRoster`). That is the whole of the agreement,
and it needs no barrier crossing.

**A stale chain must not resurrect a departed peer.** `MsgPeerList` is signed by the
holder of the term it names and taken only for the term the receiver holds
(`Authority.onPeerList`), each entry held to one participant, named once, at an address a
dial can use (`SuccessionChain.Valid`), as the chain an offer or a handoff record carries
is (`listsFit`). Its holder raises a count at each it publishes under its term
(`PeerListRecord.Count`), and a guest takes only a higher one than it holds, passing over
the rest. What it takes it passes on once a link, whoever brought it, so of two published
close together, or as their holder goes, everyone ends on the newer and neither goes round
a ring of guests. The last list goes, as its holder signed it, to whoever comes later too:
each pass sends it to everyone behind an instance, at the holder every link, that has not
had it since it came there, and again behind a record it is answered with
(`Authority.passChain`). It is taken on the way up alone, as the crossings its roster
follows are; one off another link waits until that run walks, or has a way up where it had
none (`Authority.takeBeside`). So whoever missed the last list goes down the same one as
the rest, off whichever survivor has it, and one that list leaves out takes no turn. After
a newer list a walk waits a pass (`NetworkRejoinPassInterval`) before a turn that list has
come, since the record of whoever took one ahead follows it (`Authority.answer`), and a
window more before it gives up as past the last turn on it, since whoever sent it may have
lost the host only then (`Authority.driveWalk`). A departure drops the entry locally on
every instance, because the departure crossing already reaches every instance at one
agreed tick. The holder publishes its chain besides whenever it drops an entry, down to an
empty one, since a join that ends before its arrival crosses drops it nowhere else
(`Authority.ForgetReachable`), and as a participant on it is back from away, whose entry a
guest may have dropped as the departure applied (`Authority.driveReturns`).

**Binding is eager, not lazy.** Binding at the moment of succession would fail at
the worst possible time. The port is held for the session and used only after a
handoff.

#### The decisions this was built on

| Question | Decision |
|---|---|
| Mesh shape | Successor chain. Full mesh is N² links for redundancy nothing yet asks for; the chain is the same either way, so widening it later is one dial policy. Moving authorship down the list for latency or loss is deliberately *not* here. |
| Taking over | Off unless the player turns it on (`[play] takeover`, `:takeover`) or pins `-listen`, and a guest without it plays as a leaf. A candidate's address is published to the other players, so it is the player's to offer; refusing a leaf would turn a privacy preference into a lockout. |
| Default listen port | The coordinator's own port, falling back to ephemeral, declaring what was bound. A port that is harmless on the machine that chose it is not necessarily harmless on somebody else's. |
| Rejoin after a handoff | Every participant holds the whole chain, so every survivor walks it from the top, each candidate a window's turn, a guest whose own link dropped redialing its host first. |
| Redial wait | A guest redials its own host for a whole window before it walks, however many others lost the host too: a host that went silent costs that window, and one that quit or crashed refuses at once. The second candidate's turn waits two windows either way. |
| Relaying | Opt-in and off by default (`:relay`, the Multiplayer page). A run carries only those that joined through it unless its player offers more, so nobody's traffic lands on a run that did not offer to carry it. |
| Joins after a handoff | The successor's own port takes them, the one its survivors already dial, rather than a second door; a join and a peer link each open with a frame of their own. `:host` opens one at the address it names, or names that port, and the successor hosts as the first host did, under the `migrate` policy its players hold. The `-players` ceiling travels in the offer, so it holds whoever hosts. |
| Relay reach | Two halves that compose (§5.6): the chain carries each participant's door beside its port, so a door is learned in-band as an address is, and `vif-router` routes a door published through a reverse tunnel by name as it routes a pod, so a door behind a NAT is reached at the site. Relay trees the authority chooses stay dropped; a relay is what a person chooses. |

### 5.4 Wraiths

A departure leaves the participant's cursor a **Wraith** rather than removing it. It
keeps its entity, slot, owner and holder, and `CursorSystem.wraith` strips everything
the world reaches a cursor through, keeping `Cursor`, `Protection`, what the session
last committed of its stats (`WraithStats`, Coming back) and a `Wraith` component that
holds the cell it stood on and how long it has waited, which `CursorSystem.Update` ages
on every instance. Nothing hits, aims at, collides with or drains it, it touches
nothing, and it is drawn at that cell as its slot label in a pale field whose glow
turns, the boost's look slowed. Its roster entry reads `Away`, which succession
(`SuccessionCandidates`) and the corrections owed (`owedLocked`) pass over: nothing
reaches a participant that is not there. A holder's bots wait with it, and its identity
and slot stay taken.

A **dismissal** (`ParticipantDepartedPayload.Dismissed`) removes the cursor and its
bots for good and returns the identity and slot to the pool: the host's `:player
drop`, a holder dropping its seat, an abandoned relayed join that crossed in, an
instance with no link (§5.2), and the authority's own two, which it crosses once
(`NetworkSystem.expireWraiths`):

- **Timeout.** A Wraith is dismissed `WraithTimeout` of game time after it turned,
  two minutes, the **away window** every wait for somebody away takes
  (`parameter.SessionAwayWindow`): the run redialing its session, an emptied or
  unclaimed fleet game, a hidden page, a routed game for its host. A bot whose
  holder waits too goes in its holder's dismissal. A reset
  rebuilds a Wraith as a Wraith, its wait going on from the last game's, so no run
  of resets keeps one, and as the new game's cursor, which takes nothing of the last
  (Coming back). The wait is the same in every session, one with no door (§5.0)
  included, where no person comes back before `:host` opens one.
- **Yield.** A dial a full session cannot otherwise admit has the participant away
  longest dismissed for it (`Membership.yieldLocked`) and is refused `RefusalYielding`,
  which seats and first joins retry in a moment; the retry takes the freed place.
  A held session yields nothing, the pause being its host's: it takes no tick to
  cross the dismissal at, and the dial is refused until the hold ends.
  A successor orders who is away by their Wraiths' waits. A session with no door
  yields all the same: its bots dial through no door. A session of one place yields
  nothing (`Membership.yieldsPlaces`): its place waits for its own player's key, as
  a reloaded page dials back with, any other dial is refused full, and the local
  network's beacon counts the place taken.

The door `:host` opens on a session with none starts every wait over where somebody
is away (`Membership.restartWaitsLocked`): the authority crosses
`EventWraithWaitRestart` as it closes its next tick, authority-only and
barrier-bound as a roster change is, `CursorSystem` zeroes every Wraith's wait at
its tick, those a pending reset is rebuilding too, and no person is dismissed for a
wait between the opening and that tick, nor a bot waiting with one; a bot whose
holder is here goes at its time, since no door brings it back, and a newcomer is
given a person's place all the same. A reset that clears the restart has the new
game cross it again (`NetworkSystem.Init`). Who was away before the door has then
waited the same, so a successor orders them by roster; the run that opened the
session keeps the order they left in.

A reset clears the barrier, so the new game announces again each roster change it
interrupted: an arrival or a departure still scheduled, a departure applied at the
reset's own tick to a cursor already cleared, and a link whose loss was noticed while
the cursors were cleared or its arrival waited to be crossed again
(`NetworkSystem.rebuilds`). Every instance keeps those its barrier would have
applied, nothing a guest forged among them, and an arrival stands for a departure
ahead of it (`NetworkSystem.keepLost`). The place of a participant the reset is
rebuilding stays taken, and the session layer hears of its leaving when the new
game's announcement applies, so it takes nobody back ahead of the Wraith
(`PlayerResource.Restores`). At the new game's first flush the authority crosses each
again as it was, an arrival first and a dismissal with its flags, bar a departure
with no arrival ahead of it whose Wraith already waits or that has no cursor to
remove (`announceLost`). So a relayed join abandoned, or out of its time, before its
arrival crossed gives its identity back at once, never by a dismissal a new game
would drop with its place still taken (`NetworkSystem.CrossedIn`). An arrival
applying at the reset's own tick joins the roster the reset rebuilds, in its slot or
over its own cursor's entry, a Wraith or not, and the boot's spawn builds it with the
rest from the template (`PlayerResource.JoinRestore`). A flush that finds nothing lost,
nearly every one, copies nothing: a headless `fighter` tick allocates 5.6 kB in nine
where it took 7.0 in ten (`BenchmarkHeadlessTicks`).

Between the reset's settle and that spawn no cursor stands: the reset's tick settles
on after `MetaSystem.handleGameReset` clears the world and closes with no flush,
`Scheduler.executeReset` takes the world lock again, and `NetworkSystem.Init`
empties the barrier bar what `keepLost` keeps. What a crossing applied at that tick
raised meets only the roster waiting in `PlayerResource.Restores`, so an event that
writes every cursor or Wraith writes that roster too (`JoinRestore`, `RestartWaits`); a
queue event pushed in between goes with the queue. No other goroutine reads that world:
a mark stands on it from the settle until the new game does (`World.BeginReset`), and
`World.Lock` waits it out, for a correction's off-tick drain, the host's round, a join's
keyframe, an audience's starting point and a staged commit as for a frame drawn. Code
that settles under a lock it goes on holding still meets it, and asks
`Scheduler.ResetPending`; what is read with no lock, as the run and tick of
`App.Position`, is the new game's from the settle.

A notice dismisses only a seat, which its holder dropped, its arrival applied or not; a player whose link
closed is only ever away. A Wraith holds its seat and a dedicated host's clock runs
while one waits, which is what lets its wait run out; the lifetime policy counts
it as nobody here, so the empty grace runs beside the last one's wait (§5.4).
A defeat is the persons left in play: a Wraith neither loses nor holds a person's
defeat up. While a person holds a place, in play or away, a bot's defeat or crush
ends no game. `MetaSystem` keeps the tick each latch was set at and asks for that
bot's cursor to be equipped again `BotRespawn` later, a second of game time
counted in the run's ticks (`EventCursorRespawnRequest`): the boot request's heat
and energy, the innate loadout, and the free cell nearest the one a cursor starts
on, announced as spawned, which lifts its defeat. Every instance holds the latch
from one tick and plays one tick interval, so each asks at the same one, and the
tick travels with the meta system's record. Where no person holds a place the
bots decide as persons would and none comes back (`World.DefeatDecides`, which
the session's defeat keys and the scenario guard `PayloadCursorDecides` read).

**Unheard.** A person whose relay left, with no other path found, is behind nobody
who would see its link go. The authority keeps its own news of each participant,
every epoch of its it commits and every roster change of its it crosses
(`NetworkResource.Heard`), and crosses the plain departure of a person it holds no
link to once that news is `NetworkSilenceWindow` old (15 s, `Authority.driveSilence`).
The window is wall time counted in the authority's own ticks at the rate played,
300 of the default tick at 1x and 2400 at 8x, so a hold or a stalled host costs
none and no guest's wait under one reads as silence, and a person lost under a hold
is retired a window after it ends
([todo](todo.md#close-what-a-relayed-players-departure-still-leaves-open)); a new
game or a new rate starts it over, a succession's floor judges first (§5.2), a bot
waits or goes with its holder, and a run with no transport, a replay, judges
nobody. It is three succession windows:
one cut off redials its relay for one and dials every candidate through two more
(§5.1), and the dial of a key coming back, retried for `SessionRejoinWindow`,
outlasts it. A run that sends nothing that long with its links up, a frozen loop,
waits as a Wraith as well: its relay closes its link as the departure applies, and
a player's run redials the relay's door and takes the place back by its key. Nobody
speaks for a place that waits, so one that finds another path only after the window is
not heard through it: it goes on alone as its walk ends, and its key takes the place
back. Over a link of its own to the authority it has its place back at once: a departure
closes its participant's link as it applies, so an epoch off one opened since, and none
that one had brought, is of a run that plays on, and the authority crosses its return
(`NetworkResource.OnReturn`).
The person watches its relay as a guest watches its host (§3.5): with its floor breached,
one whose authority's epochs stopped closes that relay's link once the relay's own tick
stood still for `NetworkLinkDeadAfter` too, and looks for another path
(`Authority.watchStall`). A relay that ticks is sound, so only the guest next to a stalled
one leaves it, and those further behind wait on their own relay: for its notice, for the
path it finds, or for its link to close.

**Coming back.** Each place is held under a **participant key**: an Ed25519 pair the
participant's process makes for it (`PlaceKeeper`, `network.Key`) and whose public
half the roster entry and the cursor carry, so a successor's roster carries it too.
The host's own entry carries one, and signs its succession messages with it. The
keeper keeps its places past the process (`PlaceStore`): a page's in the site's
`localStorage`, an entry a place under a Web Lock of its name, which the tab playing
under it holds and lets go as it closes, so a reload or any tab after a closed one
comes back to them, while a tab beside it is another player with places of its own;
a terminal's or a desktop window's in a file each under the user's state directory,
held by one process at a time, and Android's in the app's files, so a restart, a
crash or a reboot comes back to them, unless `[session] resume_after_restart` is
off. When the door asks (`MsgAuthResponse`, a nonce), before it assigns a place, a
dial proves its keys over the nonce and the certificate the door's stream shows it, if
any (`MsgAuthRequest`,
[Auth and session design §3.3](auth-session-design.md#33-the-admission-exchange)): a
fresh one first for the place it may be given, then those it keeps of its kind for
the session the door names at the host it dials, the one it was kept under or another
that session's chain named, a seat its bots' and a player its own, its process's first
and then those no process of the user's holds, lowest slot first, held for the dial
until it is seated or dropped
([Auth and session design §3.2](auth-session-design.md#32-participant-keys)). A key
an away entry carries takes that place back, a full session's too: the same identity,
slot and cursor, held for that dial until its arrival crosses, so no newcomer is
given it and no wait runs out on it (`NetworkResource.WraithKept`). A join that does
not complete gives it back to the Wraith. The seat says which (`SeatChoice`, the
`MsgJoinSeat` frame's body, carried on by a relay): nothing, the first place that
waits under a key the dial proved; `Take`, the one under that key; or `New`, a new
place under its first key, each place `Drop` names given up, its Wraith dismissed at
the authority's next tick (`giveUpLocked`, `nextDismissal`). A new identity gives up
each of its user's places that waits there, which its dial proved and no running
process holds, and the user's store forgets them (`PlaceKeeper.giveUp`), so what the
user kept in the game is cleared whole; in a full session the room is theirs to leave,
and no other player's place is asked for. A holder's bots come back the same way once
it seats them again.

**The pass.** The seat's offer carries a **session pass** (`SessionOffer.Pass`): the
authority's signed word, under its own key for its term, that this key was admitted
to this session, naming the session's first authority key so no other session takes
it, good for `PassLifetime` and renewed by a redial past half of it. The keeper keeps
it beside the key (`place.Pass`); a dial shows the one for the first authority key
the door's question names (`network.ChoosePass`), and every door checks it under the
key of the term it names, which the offer and the handoff record carry for every term
(`TermKeys`), then the proof over the key it names, then the keep-out list
(`Membership.checkPass`); a relay checks before it carries the dial on, and the
authority again. At an open door it buys nothing: it is what a gate, a passphrase or
the site's ticket, lets a returning player skip. In a gated session it seats its holder
once at a time, giving a new place only while the place its key holds and the last new
one it gave are away or gone (`passSeatedLocked`). `:player drop` keeps the dropped
participant's key out (`KeepOut`, carried by the offer and the record and fed by the
departure crossing on every instance, `KeepOutKept` at most), so its redial is
refused `RefusalDropped` at the authority's door, a successor's and a relay's; the
dropped person plays on alone, as after `:leave`, and a dropped bot's run ends. A
fresh key is admitted: the session name is a routing key, not an identity, and what a
drop holds past the keys is the account its ticket named
([Auth and session design §3.4](auth-session-design.md#34-session-passes)).

**The passphrase.** A host that sets one (`-passphrase <phrase|new>`, or
`-passphrase-file <file>`, read from a file of its own no other user may read and kept
off the command line, refused when given empty or holding none; `:host <doors>
[host|migrate] passphrase [<phrase>|off]`; `new` or none makes one of 16 characters,
printed once and shown by `:session`, and `off` opens the doors with none and forgets
the phrase the run held, whichever command set it) derives a SCRAM credential from it
and serves the exchange at every door of its own: the question names it in place of a
bare key, the dial that shows the phrase runs Argon2id once, 64 MiB over three passes,
a redial going on with the keys kept of it (`Config.PhraseKeys`), proves the phrase and
verifies that the door holds it too, and only then reads the preview. A dial given the
phrase for its join (`-passphrase` with `-join`, `:join <target> <passphrase>`) refuses
a door that asks for none, and shows no pass, so the door proves the phrase at each.
One without a phrase is refused with the advice to join with it; a wrong one is
refused, saying no more. Over TLS both ends bind the exchange to the certificate the
dial was shown, the door's own or, behind the router, the front door's, the dial's word
on how it bound under its proof, so a self-signed door and one behind the router are
proved both ways; a page, which reads no certificate, runs it unbound. A pass spares
any other run the phrase on every redial. The offer carries the credential's verifier,
never the phrase, so a relay's door and a successor's serve the same exchange, and a
newcomer joins there as at the host's. A door reads its credential as each dial arrives
(`Coordinator.Passphrase`), so a phrase typed after the run's port was made, behind its
bots or a session it left, gates the door it was typed for. A door `:host` gates opens
a moment after the command, once its credential stands (`Membership.openGated`). From
there the phrase is the session's, which keeps the gate it was opened with: a run in a
session others hold sets none (`Control.SetPassphrase`), nor does a `:host` the run
refuses, and one that holds a phrase of its own gates by it only the sessions it opens
or keeps as a fork. In one it joined, its `-relay` door, and its doors once the session
is its to host, serve what its offer named, the verifier or nothing
(`Membership.keepsGate`). A `:join`'s phrase is its session's
(`RestartAsk.JoinPhrase`), the joined run's from there, and one refused leaves the run
its own; a restart keeps the phrase and its keys (`restartRequest.Passphrase`), so a
scenario change reopens the door under the phrase, or, in a host that took the session
over, under that session's gate (`RestartAsk.Door`, `RestartAsk.KeepsGate`). A run's
own bots join on a stream inside the process and are asked no credential, a pass
included (`sessionAcceptor`, `relayAcceptor`).

A player comes back with what its session last committed of its cursor
(`event.CursorRecord`: energy, heat, health and loadout), never with its own word.
Every instance holds another's cursor as its owner's last committed sync wrote it
([D-13](domain-design.md#d-13--owner-authored-shared-values-have-one-writer)), so
`CursorSystem.wraith` keeps those values as it strips them, with the game they are of
(`Stamp.Run`), in a Shared component beside the Wraith's (`WraithStatsComponent`). A
whole capture carries it, so a guest that joined since the departure has it too; the
index, the repair and the correction's magnitude leave it out as they do the cells it
was read off, so a successor's copy may be a sync older than its host's was. The
authority fills each arrival it crosses from its own copy (`World.CursorRecord`), or
from the live cells where the departure is still to apply, as under a hold; a newcomer
has none. A run that plays on and is given its place back takes that copy too, on its
own instance as on every other, but one that stood still past its arrival and installs
a whole world behind it, which goes on with the cells it drives. The arrival crossing
carries it, and `CursorSystem.reclaim` equips the Wraith at the free cell nearest the
one it held, on every instance, and writes the record over the template only where it
names the game being played, holds what a sync may and reads no defeat, zero heat and
zero energy: a cursor comes back as new, never down (`CursorSystem.restore`,
`heldInRange`). It is judged there, on every instance, never at the door: a field added
to the record that play bounds joins `heldInRange`. A reset starts another game, at
`:n` or a defeat, so a player back after one, or whose arrival the reset crossed again,
plays the cursor the new game built: leaving ahead of a loss brings nothing back.
Inside one game going away costs nothing: a player whose link drops as its cursor is
about to die waits untouched and returns whole, which a session's own players are left
to police. A Wraith is driven by nobody, its own participant included, until that
arrival.

A key whose place is still linked closes that link only once it has stopped, carrying
nothing for `NetworkProbeLostAfter`, five probes, so a gap jitter or a stalled edge
leaves closes none (`Membership.settleStaleLink`, `PeerDroppingPort.Heard`); a live
link never goes that long, its far end answering each probe on receipt: the link is one
its player left that the host has not seen go, its departure crosses as any lost
link's does, and the dial is refused `RefusalReturning`, which it retries in a moment
into the place, so a run restarted on a machine that slept is back at once. A link
that answers is another run of the player's playing there, one that proves a place
another run holds, as a build without place locks does: the dial is refused
`RefusalInUse`, for good, and the link kept, so two such runs never take the place
from each other in turn; a run redialing its own place, whose host has yet to see
the link it lost stop, dials on through that answer (`redialEnds`). A place held through a
relay waits for that relay, while it stands, to see its link go. Where no link leads to
that person any more, as the relay left or came back by its own key, on another run, which
carries nobody the last one did (`NetworkSystem.RelayReturned`), nobody is left to report
them, and their key says it: the departure crosses as the dial asks, and the same answer
gives the place back, under a hold too (`Membership.leftBehindLocked`,
`NetworkSystem.LeftBehind`). One who dials nothing waits out the silence window, heard
meanwhile through whoever else carries them. A place another dial is taking back is
refused `RefusalReturning`. The roster carries public keys alone
and a proof is good for one nonce on the channel it was made on, so no other peer can
take a place from what it reads; a relay carries a dial's proofs to the authority
over a challenge it asked the authority for (`RelayNonce`), so it can take none
either. A proof whose signature fails is refused `RefusalCredential`. A link outside
TLS stays plaintext by decision ([Auth and session design](auth-session-design.md)),
so what the key does not stop there is whoever is on the path taking the stream after
the proof.

**Under a hold.** A held session reaches no tick to apply a departure at (§3.6), so
its door reads as away each participant whose last roster change scheduled is the
authority's plain departure (`NetworkSystem.Departing`, read under the world lock
ahead of the roster's). A dismissal scheduled for it takes it out, and a running
session reads nobody so, its departure a lead from applying. The key takes the
place back held and its arrival crosses behind the departure, both waiting for the
hold's end, a new game's included (`keepLost`); a relay carries the dial to its
authority's reading, and a successor's door reads its own. A link lost again behind
that arrival is another departure: one is announced for each time its participant
is in (`announceDeparture`), which to a relay, sent no arrival by a held authority,
is each join through it (`drainWith`), and the loss a departure reports by closing
its link as it applies is no other's (`NetworkSystem.closed`). A newcomer's link
lost before its arrival applies, under a hold or inside its lead, is one as well:
the place stays taken, the authority crosses the departure behind the arrival from
the slot it names, a guest flooding its notice with no cursor to name, and the
departure finds the cursor the arrival is making in the tick both apply
(`rosterDue.spawning`: a settle runs breadth first, so both handlers run before
that cursor is made, and what the departure asks of it is queued behind the
spawn), so the newcomer waits as a Wraith for its key. One whose arrival found no free cell on the map has no Wraith to wait
in, and its place is given up in that tick (`releaseUnplaced`). A departure whose arrival
stands behind it, or whose place a dial is taking back, tells the session layer
nothing and closes no link, that dial's among them (`rosterBehind`,
`NetworkResource.OnDeparture`). The arrival then finds its participant's own cursor
in the slot, a Wraith or one no departure turned, and is that participant back
(`addParticipant`, `CursorSystem.spawnOne`).

The run that comes back lands on a world whose cursor in its place is the last run's,
live, and **supersedes** that run (`SessionState.Superseding`): until its own arrival
applies it drives nothing, crosses nothing (`NetworkSystem.Cross`) and applies what its
identity crossed as a peer's, since every instance forgets that sequence only as the
departure applies. Its own crossings number on from that run's, so a capture read before
its arrival counts none of them. The wait ends as its arrival dispatches
(`World.TakePlace`), at a world installed at or past the tick the arrival applies at
(`NetworkSystem.settleArrival`), which drops what that run crossed as its departure
would, or as the run leaves or forks, which takes the cursor in its place
(`takeOwnPlaceLocked`). A run whose authority goes first follows the next host as any
survivor does, taking no term itself: a held host flushed nothing, so no successor's
group holds its arrival, and the membership report it makes says so
(`AuthorityReport.Back`), as a run's does whose place waited as a Wraith, of an arrival
no other holds. Its host answers that with the departure of the run before it where that
has yet to be crossed, which has everyone forget that run's sequence and its seats wait,
and the arrival behind it, and its seats come back by their own keys
(`Membership.CrossReturn`). The session note carries the wait
(`SessionStatePayload.Superseding`), so a replay binds the cursor where the run did.
Session state a replay must follow changes only through that note (`World.LatchSession`,
`Supersede`): a flag an install or a link event flips with no note binds the replay's
cursor at another tick, while a change a dispatch makes needs none, since the replay
dispatches too (`World.TakePlace`). Its bots are seated once the hold ends, their
retries lasting it (`playSeat`): a relay that joined under a hold has proved no world to
gate them with.

A crossing made around a return, that of a run that plays on or of one that supersedes
another, applies on the run as often as at its authority, and once from the return on. The
run sends none until its authority has closed the tick its place last changes at
(`flushCrossings`), whose departure would have it forgotten there, and its own departure
drops only what that one had committed by its tick. As the arrival applies,
every instance starts that identity's windows and fence over (`startOverLocked`), so each
takes the new run's crossings, which number from one, and lets go of what it retains of
the identity (`unretainLocked`), or a projection of a later capture would apply it again.
What waits there committed past the arrival's own tick, however late that applies, is
admitted again as the new run's.

A world installed past a roster change does what the change does where it applies
(`passLocked`), whether its frames come ahead of that world or behind it, one that has
given a seat's identity to another by then included. A departure drops the crossings its
participant, and each seat it held, had committed by its tick, waiting or retained,
however late it applies, and starts their sequences and fence over (`departLocked`); what
a run heard again had committed since stays, as do an own crossing yet to be committed
and, for a projection until its arrival, what this run retains of its own that applied. An
arrival starts over this run's own identity, or one that was gone (`placeRecord`), and
drops what was due by its tick, which applied ahead of it. A copy that comes behind such a
world, or behind a departure that applied, is held to the same ticks (`passedLocked`)
until a handoff, whose host may stand behind them.

### 5.5 Leaving a session

`:leave` takes a run out of its session into one of its own, the world as it
stands: the session a solo run opens for its bots (§5.0), so `:host` opens it to
others, `:join` replaces it and `:bot add` seats more. A host and a guest leave
alike. A solo run and a run whose session holds only its own bots have nothing to
leave, and a server stays in the session it serves, so each refuses it by its
session role. Those left behind see an ordinary loss: the host keeps a guest that
left and its bots as Wraiths, as it keeps one whose link closed (§5.4), the people
a guest relayed keep their slots as when any relay leaves (§5), and the guests of a
host that left run §5.1, which in a session that does not migrate is the fork.

A person's fork leaves the same way. `converge.Instance.Forked` hands the run the
roster it held, and its loop serves the fork as it serves `:leave` (`Membership.forked`,
`Membership.LeaveSession`).

**Whose place a run keeps.** Every run is the authority of those behind it and follows who
is ahead of it (`Membership.keptLocked`):

- **`:leave`** keeps its own bots' places alone.
- **A fork** is that authority taking effect once the way up is lost: it keeps the places
  of everyone behind it too, with their bots', its `-relay` door takes back them alone by
  their keys, and nobody else is let in or shown the session until its player's `:host`.
  Running `-relay` is its player's word for hosting them, so nothing more is asked.
- **A take-over** is a run authoring for those who are not behind it, which shares an
  address and waits for a player's word. So a fork of a session that migrates keeps every
  place, each player's cursor waiting as a Wraith for its player to take back once `:host`
  opens the door, within its wait, which starts over at the door (§5.4).

Behind a run is each person it carries at a door it serves, on their own link or on
that of one whose own door takes them back, however long they wait in silence
(`NetworkSystem.Carrier`), or passed on until a moment ago (`NetworkSystem.Relays`):
not the relay it came in through, nor a place the host's roster named its bot that it
never seated. They lose their path with the run, and its notice that the host went
holds them (§5.1, step 2): the fork moves the door, at its address, onto the session it
opens before the old port closes (`Membership.reopenRelayDoor`; a door published
through the router stays published). Each redials the door it came in at as its link
drops, retried while the session left still closes or the run behind that door is
itself on its way back (`Membership.redialDoor`), and takes its own place back, one
behind another's door through that one's run, and the status bar says "Host connection
lost; playing on in your relay's session", the relay's "playing on with the players you
relay", or why the door could not be bound again, when it keeps nobody. The door takes
back a person's place alone, a bot coming back through its holder, and refuses any
other dial (`returnAcceptor`); no newcomer is seated through those players, their bots
or a door of their own, and no spectator is shown the session (§5.8,
`Membership.relaySeatingLocked`). While the run holds a place of theirs, linked or on
the way back, its role, kept, refuses `:join`, which would drop them, and a scenario
change, and takes `:leave` and `:host`, which keeps the authority policy those players
hold and refuses the other word, and under a phrase takes a newcomer through a door of
theirs on a pass alone ([Auth and session design
§3.5](auth-session-design.md#35-passphrase-doors)).

A hold the lost host set stands there for this run's own `:pause`, and a freeze
ends; the status bar says which. A seat under such a run ends only when the run
halts it (`seatEnds`), never on its own fork or the run's, so the leave finds every
bot to seat again. A run with no loop to serve the fork stays the fork (§5.1).

The run keeps its identity and authors the term after the one it held. Its cursor,
its crossings still scheduled and its journal all name that identity, and nobody it
leaves behind holds it, so the departures it produces for them cannot remove its
own cursor, as they would if it took the coordinator's usual first identity. The
new term puts anything still carrying the old one behind the term it holds, where
every authoritative artifact is ignored. The place it was in stays the left session's,
so it can still take its Wraith back there (§5.4), and the session it opens issues its
own key.

Its bots leave first, as they do when it quits, though as lost links rather than
dropped seats, so the session left keeps their places too. The session it opens keeps
them as well, each under a key of its own (`PlaceKeeper.carry`), the one it left under
staying the left session's for a return there, and once the old door is shut each bot
is seated again and takes its place back; a bot's journal closes with its seat. In
between, the run's loop serves the leave, so no other command interleaves:

1. **Open the new session**, under the correction pipeline's apply lock, so nothing
   of the left session is applied across the swap and what it still had queued is
   dropped. Opening is the step that can fail — a journal records the write as it
   records a join's, which captures the world first — so it runs before anything is
   dropped, and a failure leaves the run in the session it could not leave, with its
   bots seated back there.
2. **Drop what the left session sent.** `NetworkSystem.LeaveSession` drops every
   artifact another participant sent, scheduled or applied, with its fences, owner
   syncs and digests, and every roster change still waiting, the run's own included,
   since the session it opens writes its roster afresh; its own ordinary crossings
   carry on. The relay it joined through is forgotten and its peer-link listener
   closes, so nothing the left session was told still answers.
3. **Turn the places kept into Wraiths and remove the rest**, locally as a fork
   with no loop removes them (§5.2), and settle the departures before any identity
   is handed out again: one of theirs given to a bot would be the participant a
   departure still pending removes. A place already a Wraith waits on as one.
4. **Close the old port** outside the world lock, because closing it waits for
   handshakes that take that lock. A dial reaching the old door meanwhile is refused
   as the session ending (`RefusalEnding`), so nobody is admitted into a term that
   ends with it.

Nothing names the left session afterwards: the join and host addresses, the session
name and the `-players` a joined session carried are cleared, so a restart neither
dials back into it nor listens on its address, and `:session` reads `Session of its
own, no door open`, where the platform hosts with the `:host` that opens it. A run
already being replaced is not left: what replaces it decides where it goes.

### 5.6 Relay doors and the router

A `-relay` door admits people who cannot reach the host, and until here its address was
handed out of band like the host's: nothing published which participants relayed, and a
NAT between a person and every relay was not crossed. Two decisions close that, and
they compose. A run built again with no session to join, by a scenario change once it
leads one or left it, or by a `:join` that failed, serves no such door and keeps its
address for the next session its player joins (`Membership.serveRelay`).

**The chain names doors.** A chain entry carries, beside the port a participant
declared, its **door**: the address it admits people at, as the world reaches it
(`ChainEntry.Door`). A run tells the authority its door once it has one, on its own
link (`MsgRelayJoin`, step `RelayDoor`); the authority completes a bare `:port` from
the run's join connection and holds it to the rule of a declared port, a router's link
naming its session, and the chain goes out
as it always has, on `MsgPeerList`, in the offer and in the handoff record, so every
participant holds every door, `:session` names them, and where the session migrates a
run with no path to its authority rejoins at one (`Membership.rejoinThrough` dials a
candidate's door before its port, one a router publishes by the name its link carries).
A door is an attribute of an entry and not a candidacy: a participant with a door and no
port is still a leaf. A relayed person tells the authority through its relay, which
passes the step on with the link it came up on (`passRelayJoinLocked`).

**The router routes doors.** `vif-router` places a dial by the name in its first frame
on the pod that answers to it; a **tunnel** is a door it places the same way. A run
publishes its door through the router (`-relay vif://<site>:7777`, `vifs://` where TLS
fronts it, the router's address and no name) by holding a control connection open to
the front door: the router names the door, from the pods' identifier space, and answers
with the link (`vif://<site>:7777/<session-id>`, `vifs://` under TLS) and a token the
run resumes the same name with after a blip, within `NetworkTunnelResumeWindow` of
losing its control connection, a name the router never issued being nobody's to take;
the run declares that link as its door. For each dial the front door places on it,
after the route frame, the budget and the ceiling it applies to a pod, the router opens
a stream on the control connection, which the run takes, and splices the dial to it,
re-encoding to the door the name the run answers to; a run that takes none within the
route timeout refuses the dial as a pod out of reach does. The streams are multiplexed
on that one connection (`mux`: a frame names its stream, each end grants the other
credit as its reader reads, a window of `NetworkTunnelStreamWindow`, and a chunk of
`NetworkTunnelChunk` is the most a frame holds), `NetworkTunnelStreams` at once, so a
publishing run costs its address one connection whatever its roster, a stalled stream
blocks its own writer alone, and every stream ends with the control connection: a run
ends its feed and its links before its door (`App.Close`, `FeedHub.Settled`). A door
its run ends for good, a relay's or a routed game's, takes no further dial, lets each
stream end with what its holder still sends, and says so (`MsgTunnelEnd`): the router
gives the name up and closes the connection, which the run waits for, reading on, since
a close over unread bytes would reset it (`DoorTunnel.release`), `NetworkTunnelEndWait`
at most. A run that quits waits so for each of its doors, one `:leave` ended in the
background among them (`Membership.AwaitDoors`). One lost with no word keeps its name
for the resume window. So a door behind a NAT is reached at the site's address, with
the budget, the ceiling and the refusals the pods have, its run charging no budget of
its own (`doorHandshake`), the router never dialing an address a caller named, and the
run never binding a port the world can reach. A browser relays nothing and publishes
nothing, as before.

**A fork keeps its door for its people.** A relay that forks from a session pinned to
its host is the authority of those behind it from there (§5.5), and its door, at the
address they joined at or as the router publishes it, goes on into the session it opens
and takes back them alone: a dial whose key holds a person's place there, under the
left session's name and first authority key, which its people's places are kept for, so
a process started again meanwhile proves its own (`leftSession`), with no passphrase
and no pass read, its key being the proof, and no newcomer (`returnAcceptor`, refused
with `RefusalUnknown`). `:host` opens a door that takes newcomers; the `-relay` door
stays the people's, and is not among the doors `:host` names or the local network
beacon offers (`Membership.newcomerDoors`).

**A host's own door is a routed game.** A player's session reached through the
site, the router neither allocating nor authoring: `-host vif://<site>:7777`
(`vifs://` under TLS), alone or beside doors the run binds (`-host :7777,vifs://…`),
and `:host` or the menu's Host row naming a router, publish the host's door the same
way (`config.HostDoors`), once the clock of a run its player plays runs. The host
shows the link it was given and the one a page joins it by (status line,
`:session`), which share a private game, each client reaching it by either
([Fleet §9](kubernetes-fleet.md#9-the-session-routes));
`-listing public`, `:host`'s word or the menu's Listing has the site list it too. The
publication carries the game, the lifetime's phase over its guests, its seats,
scenario, map and tick, whether it admits and the spectators the router may show it
to (`network.GameState`), reported again on the control connection as it changes
(`MsgTunnelState`), so the router lists it with no `/health` read through the
tunnel. A stream runs the session's handshake, or the watch handshake of
the router's one subscription to its feed (§5.8), with no address budget, the router
having budgeted the dial. A game lives as long as its control connection; its host
away, its row is listed unroutable and its name kept for the away window
(`NetworkTunnelResumeWindow`), for the host's token, which the run keeps beside its
places (a file a door for the user alone, `DoorStore`, while `resume_after_restart`
says), so a host restarted within the window resumes the name and the link. A host that quits or
leaves ends it at once (`MsgTunnelEnd`), its kept door with it, and a scenario change
hands the name to the run rebuilt in its place (`RestartAsk.Routed`), so its guests
redial the link they joined at. The router takes it only where `-host-target` names where
([Router: Doors](../tool/vif-router/README.md#doors)); a successor's `:host` names
no router, and a dedicated, bot or scripted host binds its doors. Owed: the publish
ticket ([todo](todo.md#publish-a-door-under-an-account)) and a page hosting
([todo](todo.md#host-a-routed-game-from-a-page)).

**What was not chosen.** Hole punching needs a rendezvous and UDP or WebRTC, which
the networks that need a relay most block first (services §7.3); a rendezvous in
every host would be a second front door where one already places by name; relay
trees the authority chooses stay dropped (netcode design §4). Counting a host away
against `-tunnels` and `-doors-per-address` would refuse a host that crashed its next
game for the away window, where its row already holds the list to the doors the
router carries and those lost within it. A relayed topology is
verified under `LinkShape`s by `TestARelayedTopologyConvergesUnderShape`, asserting
hash-only convergence and the authority's per-link fan-out.

### 5.7 Games on the local network

Players on one home network find a host with no address typed. A run announces
the session it hosts while its player has **Visible on this network** on
(`:lan on`, the Multiplayer page, `[play] lan`; off by default) and it hosts at a
door others reach: a host with a player, a dedicated host from its lobby on, and
a run that took its session over, at its own door and by its own switch, since
the offer and the handoff record carry nothing of it. A bot's run announces
nothing, and neither does a door bound to this machine alone. The join, the
session stream and the simulation are unchanged.

- **Datagrams** (`pkg/network` `Discovery`). UDP on port 7777 (`NetworkLanPort`),
  the default game port's twin; each opens with the magic `vif?`, a version and a
  kind. A **beacon** is that header and a JSON object, 512 bytes at most: the
  session's nonce, name, scenario, players and ceiling, whether its game waits to
  start, its protocol and build, and its doors as scheme and port. A **probe** is
  the header padded to 512 bytes, so no answer outweighs its question.
  `DecodeBeacon` takes only the bytes `EncodeBeacon` writes, text held to
  printable ASCII a JSON string carries unescaped; `FuzzDiscoveryDatagram` holds it.
- **A visible host** broadcasts its beacon every `NetworkLanInterval` (2 s) to
  the directed broadcast of each network it is on, those of its interfaces that
  are up, have a carrier and broadcast, and to 255.255.255.255; it answers a probe
  with the same beacon, unicast to its source. It answers only the probe itself,
  from a private, link-local, loopback or on-link source, at most
  `NetworkLanProbesPerSource` (8) a source and `NetworkLanProbes` (64) in all each
  `NetworkLanProbeWindow` (2 s). What it announces is read once a period under
  the world lock (`Membership.Announced`), and a probe is answered from the bytes
  that read left, so a datagram takes no lock of the run's.
- **A looking run** probes at once and every 2 s while the Multiplayer page shows
  its list, on a host that draws its own menu while the menu is open, or after
  `:lan` asked, and for `NetworkLanExpiry` (5 s) more. It lists each session once,
  at the address it was first heard from, until 5 s after its last beacon there,
  whatever another address says under its nonce: `NetworkLanRows` (64) at most, and
  `NetworkLanRowsPerSource` (8) from one address. A row joins as `:join` joins, at
  the datagram's source and the session's tcp door, else its first WebSocket one; a
  session of another protocol is listed with why its row joins nothing. A beacon
  proves nothing of who sent it: what authenticates the host a row joins is its door,
  a passphrase's as for an address typed
  ([Auth and session design §3.5](auth-session-design.md#35-passphrase-doors)),
  and such a door refuses the row's join as it refuses a `:join` showing none.
- **One socket** serves both, open only while the run announces or looks: bound
  to 7777, or to an OS-assigned port while another run on the machine holds that
  one. Such a run still probes, is answered and announces, and hears no broadcast.
  A firewall has to pass UDP 7777 in for a host to hear a probe and a looking run
  an answer or a beacon: the rule that opens a host's door covers it where it
  names the port and no protocol.
- **Two runs on one machine** find each other: a datagram to an interface's directed
  broadcast reaches local sockets too, from that interface's address. `ss -lnup`
  names who holds UDP 7777, and a probe written by hand, `vif?`, version 1, kind 2
  and zeros to 512 bytes, reads a visible host's beacon back.
- **Android** lists the device's networks for the run, which its system keeps
  from the Go runtime (golang/go#40569), and holds a Wi-Fi multicast lock while
  the run listens and the player is at the game, since its Wi-Fi drops
  broadcasts without one
  ([Multi-platform §8](multi-platform.md#8-adding-another-renderer-or-android-host)).
  **A browser** has no UDP: its list and `:lan` read "Nearby games unavailable in
  a browser", and it plays a LAN game through a relay at a node it knows or a
  `ws://` door. Broadcast is IPv4's, so a network with IPv6 alone finds nothing.
- **Not chosen**: a beacon alone (no list at once, no host on its own hotspot),
  mDNS/DNS-SD (a DNS codec, port 5353 shared with the system's daemon), a
  multicast group, a subnet scan, listing by the site.

### 5.8 Watching a session

A **viewer** watches a session without being in it: no identity, slot or place, no
link of the host's, nothing sent. The roster does not count it, players are not
told who watches, and it never takes a session over. A person reads spectate
(`-spectate <link> [slot]`, `:spectate`, the Multiplayer page); identifiers say
watch, viewer and audience.

**One feed, encoded once** (`pkg/network/feed.go`, no game types). While anyone
watches, the authority copies what it commits to a `FeedWriter`
(`NetworkResource.Feed`): its own epochs and owner syncs as sent, each committed
copy it relays down, and a mark as each tick's intake closes
(`NetworkSystem.sendOwn`, `forwardDown`, `follow`). The writer gathers `FeedRecordTicks`
(10) ticks into a record, deflated against the records since the last cut, and a
`FeedHub` sends each record once to every subscriber. So a viewer costs its feeder
a copy of bytes the others are sent too and no encoding of its own, and with
nobody watching the authority copies nothing. A record is `[kind][length][body]`:

- `FeedSync`, a **starting point** (`WatchHead`): the session as a viewer is shown
  it, the host's world at the cut before it, and the epochs and owner syncs the
  host had committed past that tick. One whose offer is longer than a frame, or that
  lists more of either than a session schedules (`NetworkScheduledMax`), is refused.
- `FeedData`, frames and tick marks; `FeedCut`, the tick the stream stands at,
  where the deflate history restarts; `FeedEnd`, why the feed is over and whether
  it is served again; `FeedKeep`, a quiet feed that is alive.

The hub keeps the newest starting point and the records since its cut, which is
where a newcomer begins, so a second viewer costs the host no capture; a port that
read a second before its run took the first begins at that one, past the ticks
queued before its cut (`FeedPort.take`). A subscriber a queue (256 records) behind,
one owed more bytes than a starting point and a tail at their largest
(`FeedConfig.Head`, `Tail`), one whose write stalls 5 s and one that sends anything
is dropped, never waited for. A port is bounded as its hub is: what it holds beside
its starting point ends it past `feedHeldMax` (16 MiB), as falling a backlog of ticks
behind does, and so does a record whose deflate runs past its flush.

**Why a viewer is exact.** A record for tick T holds everything the authority
committed that applies at or before T, so a viewer's world (`World.Watch`) runs a
tick only once its feed closed it (`TickGranted`, `FeedPort.Ready`), from all that
tick's inputs. It drives no cursor, issues no crossing and predicts nothing, so it
derives the host's Shared world tick for tick and needs no correction exchange,
which is why one stream fits every viewer; a starting point repairs one on a target
that computes differently (below). It owns no cursor, so it simulates no player
(D-2) and lays no glyph or nugget of its own (`GlyphSystem`, `NuggetSystem`): its
screen is the Shared domain, with the session-wide effects every instance raises
for it (D-6), and a player's glyphs, weapon shots and loot stay on that player's
run, as they do between players, unless its host shows them (the spectate domain,
below). A system that lays Player-domain entities returns
early on a viewer's world (`World.Watches`,
`TestAViewersWorldLaysNoFieldOfItsOwn`), or it draws them on a spectator's screen,
where nobody plays them: no viewer test compares the Player domain, so only a
spectating page shows one that does not. It stands a record and its slack behind,
13 to 14 ticks beside a host at the game's rate, pacing its tick interval by the
closed ticks it has in hand (`paceViewer`, `FeedSlackTicks`); a hold stops it on
the tick that stops the players.

**Starting points** (`Membership.syncAudience`) are written when a viewer waits for
one (`FeedHub.Wanted`), when the game changed, and every `FeedSyncTicks` (600,
30 s) while anyone watches. The feed is cut, the world captured and what is
committed past it read under one lock; the rest is encoded off it. A viewer already
reading checks its world against each as a correction, which moved nothing in
every reading (netcode design §3.8). A new game cuts the stream and restarts its
ticks, so a viewer follows it in place; one whose built world is another game's is
`ErrSessionMoved` and dials again.

**The watch dial** is told from a join by its first frame (`MsgSessionWatch` in the
route frame's place) and served at the door a join uses (`WatchAcceptor`,
`ServeWatch`): the door's budget and admission, the passphrase where the host set
one and a ticket of kind `watch` at a fleet pod, then the session as shown, the
scenario if the dial lacks it, and a seat request answered by `MsgStart`, after
which the stream is the feed's. It proves a key made for the dial and none of its
process's, takes no pass and shows no sign-in: a viewer comes back to no place,
and each would tell who watches. It is refused at a door that does not author the
session, at a session a fork keeps for the players it relayed until `:host` opens
it (§5.5), as `RefusalAudience` past the ceiling, `-spectators` (8, `FeedAudience`;
1024 at most; 0 takes none), and as `ErrUnstarted` while the session is in its
lobby, which holds players alone: a refusal a person retries and a dial does not,
since a lobby can outlast the budget a dial retrying in moments would spend. A
port a run opens serves the watch dial at every door it answers at, a second one's
included (`link.Config.AcceptWatch`), a routed game's on each stream of its door too
(`SocketPort.ServeConn`), and `Membership.watchParticipant` decides
whether the session is shown, so a door that must show it to nobody, as the one a
fork keeps for the players it relayed, is refused there, and a test of such
a door dials it with `network.WatchSession` as well as a join.

**What a viewer is shown** is `SessionOffer.Watched()`: the game, and the roster's
slots and names. Nothing in it takes, keeps or comes back to a place or says where
anyone listens: no assignment, relay, succession chain, term keys, keep-out list,
pass or door, and no roster key or account. `DecodeWatchHead` cuts whatever a feed
says to the same view. The world it builds is the players' Shared world, whose
cursors carry what every participant reads there (`CursorComponent`): a name, and
the public half of a key made for that place, which takes no place without the
private half. When its feed ends a viewer watches again where the host serves the
session anew or only its link went, dialing from its last frame until a dial is
taken (`Membership.watchAgain`), and otherwise starts a local game
(`Membership.feedEnded`); a driven run ends.

**The run** looks from one player's cursor (`PlayerResource.Follow`, `World.Follow`),
which it draws as that player's run draws its own (`PlayerResource.Viewed`): the
slot `-spectate` named, else the first played. Left or up follows the player
before, right or down the one after, a press on a cursor that player, and
`:spectate <slot>` or a Players row names one; when that player leaves or goes
away the view moves to the next one playing, and with nobody playing stays on the
Wraith it had (`World.KeepView`). A run that spectates again after its feed ended
looks from the slot it had come to (`RestartAsk.Follow`). Its other play keys do
nothing, its commands are those that inspect the run or change its own settings
(`inspects`), and `:leave` starts a local game. A page spectates with
`?arg=-spectate=<link>` and leaves after the away window hidden, as a playing page
does, since a feed nobody looks at is its session's bandwidth for nothing.

**The spectate domain** (`-spectate-domain shared|player`, `:domain`, the
Multiplayer page's row, `[play] spectate_domain`; `GameContext.SpectatePlayer`) is
what a host shows its session's spectators. `shared`, the default, is all of the
above. Under `player` its feed also carries the player domain of each cursor the
host's own process plays: its own, and each of its bots', a run of its own in that
process (`Membership.showPlayer`, `Wiring.fed`). A participant that joined holds
its domain on its own machine and none of it reaches the host (D-2), so a viewer
looking from one reads the shared domain, and a dedicated host shows its bots'
alone. What it shows is all a player sees alone, the text of that player's own
content among it.

- **A player frame** (`MsgPlayerDomain`, `engine.PlayerCoder`) is what such a run
  writes as it closes each tick: its slot, then every store a player entity may sit
  in as integers, a row a component's leaves in declaration order
  (`player_frame_gen.go`), a float as its count of `FeedPlayerQuantum` (1/256), an
  entity as its step from the one before, a leaf a column. A coder's first frame, the
  first under each cut of the feed, so that a viewer that begins at any starting
  point holds it, and one more than `FeedPlayerStaleTicks` after the last are whole;
  any other carries each store's rows gone, rows set and, of a row that changed,
  every leaf's difference. After the stores comes what its player sees that no store
  holds: the explosion centers, whole, as they change and never as they age
  (`TransientResource.ExplosionSeq`), so a blast only its player's instance drew, a
  special fire's, is drawn too, and the view of the cursor it drives
  (`CursorViewComponent`: error flash, burst, energy blink) as that changes; a whole
  frame carries both.
- **A frame's budget** is `FeedPlayerFrameBytes` (512) of changed rows: the stores
  that fit go smallest first, so a shot's or a drain's few rows never wait, then of
  those left the one whose turn it is, whatever its size, and the rest wait for a
  later frame (`PlayerCoder.choose`). Rows gone and set never wait, so an entity a
  viewer holds is whole but for a row past its ranges, and a frame that left changes
  waiting says it is partial.
  A storm of particles is what meets it: hundreds of rows a tick in three or four
  stores, each then sent one frame in that many.
- **Extra records** (`link.FeedExtra`, `FeedWriter.Extra`) carry the frames: beside
  the data, deflated in a stream of their own since the cut, each published ahead
  of the data record that closes its ticks and marking only the ticks that have
  frames. A hub sends them to the subscribers that take them
  (`FeedHub.Subscribe`), a hub repeating a feed passes them on, and none is made
  while nobody takes any. A dial at a door its host binds takes them; one through
  the door a router routes does not, whatever the domain (`watchAcceptor`): no
  player domain leaves through a router. A fleet pod's feed the router subscribes
  to at the pod's own door, so its spectators read the pod's bots'.
- **A viewer** keeps each slot's frames decoded (`receivePlayerFrame`) and, as it
  closes a tick, brings its own player domain to that of the player it looks from
  (`takeShown`, `PlayerCoder.Install`): the rows the frame lacks leave, its own
  session-wide effects among them, which that player's instance raised too, and
  the rest are written, the centers as a frame brings them, or whole as it turns to
  that player, aged by the frames since, and the view on the cursor it looks from.
  Between ticks it holds what its player held a tick before, a float to its
  quantum. While frames are partial only the rows changed since its last install
  are written, and its own systems move what waits. Nothing Shared reads the
  player domain (D-1, D-12) and a viewer crosses nothing, so its shared world stays
  its host's. A domain its feed sent no frame of for `FeedPlayerStaleTicks` (20) is
  emptied with the views (`engine.Uninstall`) and its frames let go, its run gone,
  its host's domain changed or nobody taking it, so a run whose last frame is older,
  or was another slot's, sends its domain whole again; and looking from another
  player it takes that one's whole, or none. It holds `FeedPlayerHeld` (1,048,576)
  rows and leaves of a domain at most, what one record could carry whole, so a frame
  that would pass that is refused and the next whole one awaited; and it writes a row
  inside the ranges a decoded shared one is held to, one past them left out until it is
  back inside.

Its cost is [Netcode design §3.8](netcode-design.md#38-the-feed).

**Through the router** a session is watched from one subscription to its feed,
which the router repeats to every spectator (`FeedHub.Repeat`), so the session serves
one subscriber however many watch: a fleet pod, whose standing session's spectators
watch on across its pods, and a routed game (§5.6) on a connection its host opens
back, shown to no more than the router's `-spectators` and the ceiling its host
reports with its game, none where its door takes a passphrase the subscription
cannot show. With its host away it has no feed, and its spectators are told so as
when a pod's link is lost
([Session fleet §9](kubernetes-fleet.md#9-the-session-routes)); their redial is
refused as its host away (`ErrHostAway`) while the router keeps its name, across a
scenario change until the rebuilt run takes it up, which a viewer dials again at
every redial's pace for as long as it is told so, so it follows the game back, and
as no such session once the window ends. A relay's door carries
no feed: it is a guest's, or one a fork keeps for its own players.

**Not chosen**, each kept in the todo with what would reopen it:
[the feed as segments a cache serves](todo.md#serve-a-sessions-feed-as-cacheable-segments),
flat at the node only where a cache fronts the site, and 3 to 6 s behind; and
[spectators as guest links](todo.md#seat-a-spectator-as-a-guest-with-no-cursor),
live to the tick at a guest's cost each. What spectating still lacks, the player
domain's part with it, is [its own item](todo.md#watch-a-session-as-a-spectator).

## 6. Current operating point

The operating point and the readings behind it are [Netcode design §3](netcode-design.md#3-readings).

## 7. Diagnostics and operations

The useful runtime signals are:

- `snapshot.correction_entries`, `snapshot.correction_entities`, and
  `snapshot.correction_cells`: how far prediction moved when authority arrived;
- `snapshot.corrections_held` and `snapshot.corrections_jumped`: how often the
  playout buffer deferred one because this instance had not reached the tick it
  describes, and how often one was too far ahead to wait for (netcode design §2.1);
- `snapshot.projected_ticks`: how far behind the clock the last correction was,
  which is the distance the projection simulated (§3.3);
- `snapshot.replay_records`, `snapshot.replay_skipped`, and
  `snapshot.replay_suffix_unavailable`: whether local predicted work survived;
- `snapshot.predictions_pending`, `snapshot.predictions_confirmed` and
  `snapshot.predictions_dropped`: the §3.4 ledger's depth, the rewards an
  authoritative world proved, and the derivations it refused. A guest that is
  converging confirms nearly everything it predicts; a rising drop count is a guest
  whose crossings are not reaching the authority;
- `network.artifacts_pre_install`: frames discarded because an installed capture
  already represented them, or a roster change it is past had dropped them (§5.4);
- `network.artifacts_authority_superseded`: the subset discarded by the authority
  sequence fence rather than by tick;
- `network.lag_ticks`, `network.stale`, and `network.barrier_late`: how far behind
  the newest peer tick this instance stands (a paced guest's margin), whether its
  pacing reads it out of step, and whether it applies crossings late, and
  `network.barrier_delay_ticks` its own lead (§3.5); `playout lead adopted` logs each
  change;
- `network.pace_late_ticks`, `network.pace_trim_permille` and `network.pace_steps`:
  how late the authority's epochs land on this guest, and what its pacing does about
  it; `network.commit_late` and `network.commit_void` on the authority count the
  crossings it committed late and voided, `network.commit_refused_raw` on a guest the
  raw epochs it passed on without applying, and `network.evicted` the participants
  the slow policy dropped;
- `network.listening`, `network.chain`, and `network.rejoin_attempts`: whether this
  instance bound a port of its own, how many succession candidates it holds, and how
  far a survivor with no link has walked the succession list;
- `energy.passive_count` and `energy.passive_drained`: the one energy delta class
  no player action produces, which is what separates a stopped shield drain from a
  working one;
- `network.transport_lost_in` and `network.transport_lost_out`: the frames past a
  link's share of the inbound queue, which closed it, and a send queue's refusals;
- `snapshot.cadence_*` and `network.link_*`: the selected operating point and the
  measurements behind it; a holder's `snapshot.relay_*`, `shard_bytes_sent` and
  `manifest_bytes_sent` include the in-process links of its own seats;
- `network.feed_*`: the feed (§5.8), no link: the viewers a host serves, its
  records once and every copy written, and the subscribers it dropped or refused;
  on a viewer, what it read and the ticks it holds in hand;
- `network.term_stale`, `network.term_refused`, `network.fork`, and
  `network.migrations`: authority continuity.

At debug level, `snapshot pruned crossings` records the capture tick, authority,
local fence, fence count, scheduled drops, sequence-fence drops, and pending local
drops. `snapshot refused crossings the installed world holds` records a batch that
arrived after installation already covered by its source's fence.
`import reconciled local lifecycle` reports the number of persistent local
exit/entry actions emitted by an FSM install. It should appear only when a
correction crosses such a boundary or changes a marked action's scope variable.

A healthy run may show a small non-zero correction magnitude; it should not show a
growing correction, persistent lag, repeated suffix unavailability, transport
loss on a healthy local link, or shared actors changing backward after a
correction.

An own pause, step, breakpoints and raw shared mutation (`:system`, `:emit`,
`:region`) are refused in a live session. They are instance-local operations and
cannot stop or mutate only one copy of it; a host whose only links are its own bot
seats may still pause (`SessionState.SeatsOnly`), and the host's hold and rate move
every participant (§3.6). The programmatic surface refuses by the event's declared class
(`App.shareOperator`): `App.SetupMap` and `App.Region` carry `ClassShared`
payloads, which `event.OnWire` never transports, so no participant may originate one
in a live session — the authority included. `App.Reset` is `ClassBus`, so it crosses
on the authority and is refused on a guest, as `:new` is.

The status bar renders the whole of this as **one badge**, chosen by severity, so a
worse fact hides a lesser one rather than sitting beside it: `Migrating [n]`, `Relay
lost`, `Host lost`, `Net: down`, `Net: wait`, or `<players>P:<local hex slot> <round
trip>` with at most one qualifier — `slow!`, `desync <ticks>`, `loss <pct>%` or `slow`
— and a background that is green, amber or red by the worst of the round trip and that
qualifier. A run in no session shows none, nor does one hosting at no door with nobody
linked, which nobody can reach (`link.StateIdle`), its own bots' links, inside the
process, being no network's, on the badge as in `:session`; a door `:host` opens there
reads `Net: wait` as a fresh host's does, whoever the session held before. `Relay
lost`, `Host lost` and `Net: down` flash red and amber for `StatusFlashDuration` (3 s)
as the loss lands, a lost host's even where the run plays on alone at once; then `Net:
down` leaves, and the others and `Migrating` stay while the loss lasts. A run cut off
from the relay it came in through has lost no host it knows of, so its badge, its
status line and `:session` name the relay, on the fork that may come of it too
(`network.relay_lost`). The rest of the measurements — jitter, cadence, keyframe
interval, byte rate, the D-14 latch — are read in the status snapshot and in
`:session`, where they can be compared.

## 8. Remaining gaps

Each entry says what is actually absent rather than what is imperfect, and how to see
it. Planned multiplayer work is in [the todo list](todo.md#multiplayer), and what
could make the netcode cheaper in [Netcode design](netcode-design.md).

### Deferred by decision

1. **Confidentiality.** TLS carries a `vifs://` front door and a door a run
   publishes through it, the deployed ones as far as the site's edge, the browser
   route as far as that edge, and a player's wss doors; `vif://` and ws doors stay
   plaintext
   ([Auth and session design §2](auth-session-design.md#2-what-authenticates)).
   A participant proves its key at admission, peer links are proved both ways and
   reports and handoff records are signed (§5.4); a departure notice is taken only on
   the link that carries the participant it names (§5).
   What bounds a stranger at the deployed fleet, and what does not,
   is the [session fleet](kubernetes-fleet.md#4-security-posture)'s.

   §5.3 enlarges the surface and is stated as such rather than partly mitigated. A
   migrate session has one listening port per participant rather than one per
   session, and the addresses of all of them are published inside it. Everything on
   those ports is refused unless it proves the key of a participant the receiver's
   own roster holds and names a term not behind the one it holds, so a stranger
   who learns the addresses still holds no participant's key and opens no link.
   Both halves are opt-in for that reason: a session has one port unless its host
   asked for `migrate`, and a participant is a leaf unless its player lets it take
   over.

### Open

2. **Remote cursors step rather than glide.** Remote cursor motion is drawn at
   simulation arrival ticks, and nothing interpolates between them. A terminal
   smaller than the session's map is a viewport the camera scrolls after the local
   cursor, not a different world or a misplaced cursor: `applyMapLatch` installs
   the session bounds before the FSM boot script spawns cursor slot zero, and
   `LockMap` latches the world shared for the whole run.

   *To see the remainder:* `-serve :7777 -size 200x60`, then join from an 80x24
   terminal. The view is an 80x24 viewport the camera scrolls over the 200x60
   world, and every cursor is where the authority says it is. What is missing is
   optional presentation interpolation, which is presentation work independent of
   simulation ordering. If a *wrong* cursor position is ever observed across
   terminal sizes, that is a regression in the map latch and not this item.

3. **Cross-platform float drift is repaired live but not in replay.** A correction
   carries every shared component whole, float fields included, and a delta is
   proved lossless by re-hashing the reconstruction against the capture's own
   integrity hash — so a `float64` that drifted on another platform is repaired
   exactly like any integer that drifted. Two things remain:

   - A manifest hashes float bits, so a one-ULP difference on a mixed-platform
     session is a page repair each cadence: diagnostic noise, not a simulation
     fault.
   - A journal replayed on a different platform has no authority to repair
     against, so a float difference there accumulates. Replay determinism is
     guaranteed within one implementation build.

4. **A crossing that misses its lead lands later on the authority than on its
   producer.** The producer applies it as stamped and the authority commits it at
   its own next tick (§3.5). The knockback window covers every attacker, so the
   knockback an instance applies first holds it and the next correction repairs a
   difference. A kill is credited to the cursor whose hit killed it, so two cursors
   finishing one target inside that lateness can each be credited on their own
   instance.

5. **A browser guest once kept the previous region's glyphs.** Entering the tower
   region, it kept the region before's glyphs, or kept the glyph system running
   although the tower disables it. It was seen once, on 2026-09-24, and has not
   recurred. *To see the remainder:* a second sighting should record whether that
   guest installed a capture across the region change.

## 9. Verification

The automated suite covers domain boundaries, deterministic continuation,
two-participant and mesh convergence, selective repair and fallback, replay
retention, correction ordering, join/reconnect, link shaping, relay retention,
authority succession, the commit, pacing and own lead of §3.5, the correction
playout buffer, the knockback an artifact rather than a stream position determines,
the identity an explosion's re-derived hits inherit from it, the knockback window
every attacker shares, the one reward a shared death pays however many times a
rollback makes a guest derive it, the eviction that drops only the participant that
stays late, the silence window that retires a person its relay left behind, the
domain a capture's RNG streams may carry, the placement budget and the storm burst
a shared stream draws before it reads a live position, the owner-state sync an
install must not stall, the agreed tick a shared-identity crossing waits for on its
own producer, the peer link and succession chain rules that make a successor
reachable, the link each artifact, notice, list and record is taken on, and the
feed a viewer runs its host's world from, tick for tick, with the audience a router
repeats it to. It also forces a capture to enter and retire a quasar while the
receiver skips the release transition, and round-trips a delayed transition action
by compiled identity. The list survivors walk is checked over every session of four
(`TestSuccessionReadsTheChain`), and the walk is fuzzed over links cut, participants
gone and redials refused or unanswered, for one host a group, one for a loss its
survivors heard of at once, and nobody hosting or alone with a way to its own living host
(`FuzzAWalkEndsWithOneHostAGroup`). Run the generation and
repository gates after focused network tests:

```sh
go generate ./internal/manifest
go test ./...
go vet ./...
```

For a manual two-terminal check:

```sh
# terminal 1
./bin/vif -d -host 127.0.0.1:7777

# terminal 2
./bin/vif -join 127.0.0.1:7777
```

One side can be scripted instead, which holds it constant across runs while the
other is played by hand:

```sh
# terminal 1
./bin/vif -script script/sparring-host.toml -host 127.0.0.1:7777 -players 2

# terminal 2
./bin/vif -join 127.0.0.1:7777
```

A scripted participant is an ordinary one: it takes a roster slot, produces
crossings at the agreed apply ticks, and is corrected like any other guest. It is
wall-paced at the game interval so it cannot outrun its peers; `-speed` selects
another rate and `-watch` presents the scripted side on its own terminal. See
[Runtime](runtime.md) §1.1.

Neither side has to be a person. `-serve` runs a dedicated host: the shared world,
the authority, the correction cadence and the roster, with no terminal and no
cursor of its own, so a session can consist entirely of the guests that join it. It
starts on its first guest and admits the rest as they arrive, so `-players` there
is a ceiling and omitting it holds the whole roster.

```sh
./bin/vif -serve :7777 -size 120x40 -l -lv info
```

See [Runtime](runtime.md) §1.2.

Exercise rapid `h`/`l` sequences on both participants across several correction
cadences. A corrected cursor must not subsequently visit an older cell because of
a delayed copy. Also verify typing, gold destruction, combat, reset, disconnect,
and reconnect while watching the diagnostics in §7.

Three membership checks are worth running by hand on every host shape, because they
exercise the paths a two-terminal session reaches and nothing else does:

- The guest leaves with `:q` and dials again. It should install a current capture.
  Its old cursor waits as a Wraith, its slot label alone where it stood, until it
  is dismissed two minutes later, or at once when a full session needs its place;
  a browser guest that reloads instead comes back to that place, the cursor its
  Wraith kept, with the energy and health it left with. While it waits at the start
  gate it is not yet in a session and has no world, but the wait is still leavable:
  Ctrl-Q, Ctrl-C and a terminal resize are answered there.
- The host leaves instead. The guest says its host connection was lost and plays on in
  a session of its own, which is the fork: `:session` reads `Session of its own, no
  door open` under the same participant, the host's cursor is gone and no network badge
  shows. A host stopped rather than closed (`kill -STOP`) has the guest play on under
  `Host lost` while it redials, for as long as its place would wait. On `-authority
  migrate` a guest with `[play] takeover` takes the term instead: `:session` names it
  as the authority, `network.migrations` reads 1, the `Migrating` badge clears, and the
  host's cursor must wait where it was left as a Wraith rather than play on.
- Either leaves with `:leave` instead and plays on. Its world goes on from where it
  stood, `:session` reads `Session of its own, no door open` under the same
  participant, and its bots come back to the places they had. The others see the
  loss above: a guest that left waits on its host's map as a Wraith, and a host that
  left is lost to its guests. `:host` then opens the run's own session to others.

Reachability is worth a fourth, on a session of three or more, because it is the one
path a two-terminal session never exercises:

```sh
./bin/vif -serve 127.0.0.1:7777 -authority migrate -d -size 120x40 -l -lv info
./bin/vif -join 127.0.0.1:7777 -listen :0   # and again, from a second terminal
```

Each guest logs `peer listener bound` with the port it got, an ephemeral one as
`:0` asks (`:takeover on` in a run before does the same with no flag), and the host logs
`succession chain published` as each is added. On each guest `:session` names how
many candidates the chain holds and whether this one is listening. Kill the host:
each guest's redial is refused, the survivors walk to the list's first candidate and
continue in one session, rather than each continuing alone. The one hosting now
reads `Session hosting` and its port in `:session`, and a third terminal's `-join`
at that port is admitted into the session; `:host :7778` there opens another door,
which `:session` then names. Repeat without `-listen` on the first guest and the
second hosts instead; without `-authority migrate` on the host, each guest
continues alone.

### 9.1 Writing a session test

`internal/app` builds sessions two ways: a mesh (`meshSession`, `meshOf`), instances
linked in memory and ticked by the test, and sockets (`mustHosting`,
`mustSocketJoiner`, `arrival`), real doors.

- **Fixtures.**
  - In `meshSession`, `apps[0].router.Execute("n")` then
    `apps[0].Settle()` crosses the host's new game in the epoch at hand, and closing a
    participant's `link.MeshPort` under its world lock drops it. A mesh opens no door
    (`Membership.GuestCount` reads 0): what the door's roster keeps is tested over
    sockets. A pair led by 1 is a join through the host, and one whose ends are both
    in already is a link beside (`meshOf`): a second link to the host is `{3, 1}`,
    after the pair that brings 3 in. `MeshPort.Disconnect` cuts one and
    `transportOf(t, a).Mesh().Peer` links it again, frames already sent still read:
    what the cut should have lost is lost by a `LossEvery` of 1 round it. A link with no
    latency reads no round trip, so its probes count for nothing: shape one with
    `LatencyTicks: 1` where a test turns on them.
  - The first host of a mesh keeps no roster at a door, so it gives no place back
    (`Membership.CrossReturn`): a test of one reads a host that took the term over, whose
    record brought the roster, or a socket's.
  - A fixture's session takes the default policy, `host`, and its guests join as
    leaves: a test of the succession opens with `hostMigrating` and joins with
    `takingOver()` or a `ListenAddress`, or nothing walks and each guest forks as its
    host goes.
  - A solo run takes a transition a local event triggers in place, so only a session
    shows its ask (D-20): `tutorialSession` is a cursorless host and its guest on a
    mesh, the guest's keys typed with `tutorialPress` and both ticked a lead or two.
  - Runs given one `keptPlaces` are one process of a user's: `process()` is another
    of the same user's, and `end()` lets its places go as a process that ends does,
    which a run's `Close` does not.
  - A run that only watches is `mustWatching` (`internal/app/watch_test.go`), its dial
    one more in its host's budget. `followTo` steps it to its host's tick, which shows
    what a player crossed only a lead later: play the lead out on the players first. A
    fight (`brawl`) whose players are not `:god`'s ends in a defeat and a new game,
    which starts the tick count over.
  - A unit `NetworkSystem` reads its identity at `Init` from the latched session, so
    latch before building it, and `Cross` takes nothing until `barrierActive` is set.
    A spawn request naming a participant joins a reset's roster while one waits
    (`PlayerResource.JoinRestore`) and spawns nothing, so a unit test that leaves a
    restore pending rebuilds through the boot's request, one with no `PeerID`. Its
    production epoch opens at 1 whatever tick it was built at, so flush the tick before
    first where a test names the epoch a crossing went out in.
- **Ticks and waits.**
  - An authority's lead is 1 once its first tick closes: a test of what lands inside a
    lead reads `network.barrier_delay_ticks`, and a guest in step with its host over a
    link with latency takes the host's crossings late, so stand it the latency behind
    (`shapedFightOf`).
  - `meshSession`'s idle cursors hold no energy and run out of heat near tick 29, so
    the game resets near tick 35, and an idle headless host's near tick 406: a test that
    waits a fixed count of ticks past that, or on the wall under load, reads the reset,
    and one that compares entities across its waits has its host in `:god`. A new game
    starts the tick count over (`Stamp.Run` moves), so a tick read before one bounds
    nothing after it: wait for the condition, bounded, and end a wait for a tick when the
    run moves (`KeyframeAt`, `ProvedWorld`, `gateJoiner`).
  - The harness's host ticks every 10 ms, five times the game's rate, so a wait that
    outlasts a 5 s deadline in play is over in a test unless the test ticks its host
    by hand. A headless run ticks `WraithTimeout` of game time in a fraction of a
    second, its resets included (`a.Tick(int(d / DeltaTime))`), so a test of a wait
    waits it out. `replayMatches` wants fifty compared ticks.
  - A joiner's `LocalSlot` stays `NoPlayerSlot` until its arrival crosses on its own
    world, which takes the joiner's own ticks: a test waiting on it ticks the joiner
    (`arrival` in `host_test.go`).
  - Two barriers a unit test hands each other's epochs before the next tick have no
    link between them: what a departure, an arrival or a handoff drops in flight shows
    only over latencies, each side opening the tick first (`comesBack`).
  - A guest reads its world for an index as the tick that index, or the one before it,
    named closes (`Corrections.TickClosed`). So a cell a test moves to be repaired moves
    before that tick, and one it moves for a correction to leave alone, after.
  - A host a test does not tick parks a mid-run gate in its lead, and gates run
    one at a time (`midRunGate`): a raw dial's reply holds the gate
    (`dialSession`, `Complete`), a second joiner's waits behind it, and what the
    test crosses meanwhile lands before that gate reads its offer.
- **Holds, resets and replays.**
  - A mesh link's clock is its drains', which a held run makes none of, so nothing
    shaped arrives under a hold: a test drains each port into nothing (`Drain(nil)`) for
    a tick of the wall, and only the authority publishes. What a guest proved is asked of
    `ProvedWorld`: `snapshot.cadence_keyframe_age_ticks` reads 0 at a game's first tick
    whatever was proved.
  - A held run takes no tick, so an event pushed at it dispatches only on `Settle`:
    end a test's hold with the request and `Settle`, as `Router.Execute` callers
    do. A driven run that takes the session over ends the pause its host left by itself. A test-driven guest (`mustSocketJoiner`) runs no corrector: it applies a
    correction only as a `Tick` call begins (`ApplyPendingCorrections`), so one can
    re-base it mid-comparison. Run `settleCorrections`, which stops the host's
    publication and drains what it sent, before `alignTicks` and `assertSharedParity`,
    and close no host publication while a hold's end or a new game is still to land.
  - A seat opens each tick half an interval before its holder does (§3.5), so it reads a
    tick past it two samples in five, and its holder's crossings can still reach it late
    under load. A hold lands where the seat stands (§3.6), its
    holder's tick unless it ran a whole tick further: a socket test asserts each
    stands still, the guest at or past its host's tick. A mesh test makes a crossing
    late by ticking the guest before the host flushes it
    (`TestAHoldComeLateLandsWhereItsGuestStands`), and loses exactly the frames that
    arrive while a link's `LossEvery` is 1 (`MeshPort.SetShape`), so one set round the
    host tick that flushes an epoch loses that epoch
    (`TestAGuestFollowsItsHostIntoTheNextGame`).
  - A journal's digests stand too far apart to catch a transition taken a lead early (a
    replay made to grant a recorded ask in place reproduced every one): compare the
    surface tick for tick (`replayMatches`, whose `edit` names the root of a scenario
    that is not embedded).
  - A socket test's dump whose status reads "" where the test set one saw a new game
    come in between: `MetaSystem.handleGameReset` is the only clear, and `Run` counts
    the resets since the run began. Which of two runs applies a new game first races
    their tickers; a test puts the guest first by sleeping once in a ticker of its own
    on the authority, after the tick that crosses the reset and before the one that
    applies it.
- **Dials and succession.**
  - A `:host` behind a passphrase returns before its door opens: a test waits on
    `HostAddr` (`exGated`), where `App.BeginHosting` returns once the door answers.
  - A host admits `NetworkAdmitBurst` (20) dials from one address per
    `NetworkAdmitWindow` (a minute), a fixed window, and loopback is one address: a
    test lobby past a burst of dials fills a window more per burst (`lobbySession`
    sizes its wait so); a dial refused after admission counts and a budget refusal
    does not. A participant's own port takes as many peer links from one address,
    counted the same way and apart from joins. A dial reaching a host with
    `MaxHandshakes` (8) handshakes in flight, or `HandshakeShare` (4) from its own
    address, is closed unanswered, which the dialer reads as `io.EOF` ("connected,
    but no vif session answered there"), and is retried as a refusal is
    (`scriptedRun`).
  - A guest joined through `quietable` (`host_test.go`) is a run whose machine slept
    once `quiet` stops the link carrying: its host's transport still holds the link,
    which a `Close` would end at once.
  - `:join`, the menu's join and a redial dial on the run they replace and hand the
    dial to the next (`wiring.dialed`): a test of that path calls
    `membership.DialJoin` on a wiring of its own and builds its run with `driveRun` on
    a `runConfig` carrying the dial.
  - Only a play run redials the host it lost (`Membership.redial`), so the mesh and
    headless succession tests never do: a rule about a person's run losing its host
    sets the guest's `cfg.Mode` to `ModePlay` under `RunSafe` before the host goes
    (`TestAGuestThatRedialsItsLostHostTakesItsTurn`).
  - A guest whose host closed its link plays on as a fork or a successor, on its own
    clock, and still applies what that host crossed before the close: a departure
    crossed for the guest itself turns its bots Wraith there a lead later, and a
    successor's freeze only delays it. A test reading that guest's world reads a race;
    read the instance the rule belongs to.
- **Goroutines and locks.**
  - One goroutine ticks a run. `waitForRosterPair` ticks both of its runs, so a run
    already under `tickInBackground`, which `gatedHost` returns, is waited on with
    `waitForCursors` or `waitUntil`, which only read. A second ticker passes `go test`
    and fails CI's race run, so a new socket test runs once under `-race`.
  - A router's hub (`routerStandIn`) reads each door's control connection on a
    goroutine of its own, and a door's tunnel names its link before it keeps its
    document. A door ended for good is gone from the hub once the run's `Close`
    returned; one lost (`CloseDoor(true)`) shows in `TunnelHub.Has`, `Number` and `Games`
    after the call returned, and `routedLink` returns before `DoorStore` holds the door:
    wait for each (`waitUntil`).
  - Code that traces a refusal inside `admissibleFromSource` takes no lock of the
    network system's: `eachRosterScheduled` calls it with `mu` held, and a tracer that
    read `participantID` there hung a test for its whole timeout.

## 10. Where this came from

This section records why the protocol has its shape: the incident that prompted
it, the options it was chosen against, and the patterns it draws on. It describes
no runtime; §1–§9 do.

### 10.1 The incident

One instance's log of a session on 2026-08-30, over 2,186 ticks:

| First reported tick | First category | Outcome in the trace |
|---:|---|---|
| 792 | kinetics | escalated at 810; agreement restored at 822 |
| 1,146 | kinetics | escalated at 1,164; agreement restored at 1,200 |
| 1,704 | positions | escalated at 1,722; persistent through exit |

`late=0`, no transport loss, no dropped queue records: nothing in the transport
explained it. The permanent mismatch began at 1,704 and `StormSetup` at 1,773, so
the storm amplified a difference rather than causing one.

The cause was found in the local view. Binding the local participant emitted
`EventCursorMoved`, which dirtied the throttled navigation cache on that instance
only, shifted its recomputation phase, and produced kinetic differences a few
hundred ticks later — the progression from kinetics to positions, and the apparent
recovery when affected movers died. That is D-17, and
`TestLocalViewChangesLeaveTheFlowFieldPhaseAlone` pins it.

The run also dimensioned the problem: at tick 2,000 (100 s) about 256 entity
creations and 247 destructions per second, 10.4 local and 20.6 received crossings
per second, and a shared positioned high-water of 500. Those numbers are why the
correction path is a capture with a selective exchange over it rather than a
per-frame input stream: the artifact stream is small and the world is not.

### 10.2 Why determinism alone was not enough

Deterministic re-simulation reduces bandwidth and makes defects observable, but it
is not a continuity protocol. A deterministic program still diverges when an
artifact is lost, arrives after its apply tick, or is applied twice; when local
input, a timer, iteration order, floating-point behavior or a cache phase leaks
into shared state; when a participant is gone beyond retained history; or when
partitioned groups continue separately. Journaling reproduces a run; it does not
recover one. Recovery needs an authority, a checkpoint identity, a complete state
format, a retained ordered suffix, and rules for the local state deliberately left
out of it.

### 10.3 The options, and why this one

Scored 1–5 for this codebase, weighted: domain fit 25%, recovery correctness 25%,
delivery tractability 15%, bandwidth 15%, latency 10%, continuity 10%.

| Option | Fit | Recovery | Tract. | Bandwidth | Latency | Continuity | Weighted |
|---|---:|---:|---:|---:|---:|---:|---:|
| End the session and restart | 5 | 1 | 5 | 5 | 3 | 1 | 3.40 |
| Replay the whole log from tick zero | 5 | 3 | 4 | 4 | 1 | 2 | 3.50 |
| Strict delayed lockstep | 4 | 3 | 3 | 5 | 1 | 2 | 3.25 |
| **Host keyframe + canonical suffix** | **5** | **5** | **3** | **4** | **3** | **4** | **4.25** |
| Periodic full-state stream | 3 | 5 | 3 | 2 | 4 | 4 | 3.55 |
| Authoritative delta stream | 3 | 5 | 1 | 5 | 4 | 4 | 3.70 |
| Input prediction and rollback | 2 | 4 | 1 | 4 | 5 | 3 | 3.05 |
| Dedicated authoritative server | 2 | 5 | 1 | 3 | 4 | 4 | 3.15 |
| CRDT / eventual merge | 1 | 1 | 1 | 4 | 5 | 2 | 1.95 |

Lockstep turns network variance into a global stall and still needs reconnect
state. Full state streaming makes host uplink scale with clients. Rollback wants
cheap frequent saves, bounded side effects and many-tick re-simulation, which a
high-churn ECS with an FSM over it does not offer; vif sends resolved
crossings rather than a compact per-frame input stream, so it buys less here than
it costs. CRDT merging cannot order collision, death and contested progression.

What was built is the winning row plus the two things the table does not score:
guests keep simulating between corrections, and the correction itself is selective,
so a converged link costs hashes.

### 10.4 Primary references for the patterns

- Ensemble's [Age of Empires lockstep account](https://www.gamedeveloper.com/programming/1500-archers-on-a-28-8-network-programming-in-age-of-empires-and-beyond):
  small commands over a deterministic simulation, determinism as a strict contract.
- Valve's [Source multiplayer networking](https://developer.valvesoftware.com/wiki/Source_Multiplayer_Networking):
  authoritative snapshots, deltas from acknowledged baselines, full fallback,
  interpolation, prediction, lag compensation.
- The [GGPO developer guide](https://github.com/pond3r/ggpo/blob/master/doc/DeveloperGuide.md):
  rollback's prerequisites — deterministic simulation, fully serializable state,
  load/save, and frame advance without rendering.
- Unity Netcode's [client prediction](https://docs.unity3d.com/Packages/com.unity.netcode%401.4/manual/intro-to-prediction.html):
  applying an authoritative snapshot and rolling predicted entities back.
- Unity's [host migration](https://docs.unity.com/en-us/mps-sdk/session-host-migration)
  and [host election](https://docs.unity.com/en-us/mps-sdk/session-op-host): capturing
  and applying synchronized data is a separate problem from choosing a new host.
