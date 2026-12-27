# The session fleet

vif dedicated servers run one session per container on K3s. A website asks
for a game, one container appears, and it ends itself when nobody is in it.

This is what the design is, what it cost when it was measured, and what was
decided; its open work is in [todo](todo.md#fleet). The procedure for installing it
is [Deploying the session fleet](kube-docker-deploy.md); the objects are in
[`deploy/`](../deploy/README.md); the checks that verify the process by hand are
in [`script/`](../script/README.md).

## 1. What is deployed

| Property | Value |
|---|---|
| Session unit | One `vif -serve` process, one pod, one Job, one ClusterIP Service nothing dials, whose EndpointSlice is the router's readiness signal. |
| Concurrency ceiling | 12, the router's two standing sessions among them (§9), enforced by namespace `ResourceQuota`; the router's `-sessions-max` refuses before attempting a thirteenth. |
| First-guest window | 2 min, the away window (`parameter.SessionAwayWindow`). A session nobody reaches exits 0 and is removed. |
| Empty grace | 2 min, the away window, counted from the last player's departure, beside the wait of the place it left: a session ends two minutes after its last player went, and a return inside them takes the place back. |
| Drain | 20 s on `SIGTERM`, inside a termination grace period of the drain and 10 s, 30 s at the default. A second signal exits at once. |
| Trigger | `tool/vif-router`, a hardened node service, is the website-facing control-plane boundary. A caller selects roster size, the session's own bots, log level and scenario from what it advertises in `limits`, and the screen size; everything else in the workload is the deployment's. `deploy/k3s/session.sh` drives it from a shell and can also render the template directly. No session pod runs between requests but the router's standing ones (§9). |
| Image | `scratch` plus the static `vif_headless` binary (about 14 MiB), non-root, read-only root filesystem, no shell. Its one scenario is the embedded `fighter` fallback; the rest come off a node volume, so what else the fleet serves changes without a rebuild. |
| Scenario | Chosen per session from the router's advertised list, served from a read-only node directory (`/var/db/vif/wad`) mounted `scenario/` and `image/` only. The corpus and keymap are the image's embedded ones, player domain that is never compared with a guest's; a guest is served the session's scenario at the join, so it needs none of the node's files. |
| Transport | Framed TCP, not HTTP, for every participant, the front door's under TLS to the site's edge (`vifs://`). A WebSocket route carries the same bytes for a browser, or for a terminal whose network blocks 7777: the router terminates it with the repository's standard-library `pkg/websocket` and splices it to the pod (§9). Admitted by the router's ticket (§4). |
| Reached by | Its name, through the router alone, on two routes (§9): `vif://<site>:7777/<session-id>` at the front door, `vifs://` where the edge ends TLS for it, and `wss://<site>/vif/ws/<session-id>` through the site's edge; both reach the pod from the node, the only source its game port admits. |
| Logs and metrics | Each Job writes `<session-id>.jsonl` through a Bound local PVC onto a 256 MiB node tmpfs, which holds it in memory until the cleanup removes it 15 minutes past the session lifetime after its last record (30 minutes at the shipped `-lifetime` of 15m), or a reboot. One standalone LogWisp node service, built from upstream LogWisp `main`, has a read-only view and a loopback-only listener; the router reverse-proxies its SSE bytes at `/vif/api/logs` without parsing a record. A record names players by peer and slot; where a dial came from and the doors players declare are the `admit` sub's, which the stream leaves out with `TRACE` ([Logging §2](logging-and-diagnostics.md#naming-a-peer-counting-participants)). The router's own records, in the node's journal for at most two weeks (`deploy/guest/journald-retention.conf`), name a pod's session, a door by its number and a dialer's address only where a connection is refused. |
| Public API | Exactly `/vif/api/sessions`, `/vif/api/logs`, `/vif/api/keys`, `/vif/api/auth/*` (the identity service's, forwarded) and `/vif/ws/<session-id>`, over TLS through the site's edge. `/healthz`, `/readyz` and every node port but the front door's stay unreachable from outside. |

```mermaid
flowchart LR
    Player["Player"] --> Site["Website"]
    Site -->|"API + WSS"| Alloc["Router"]
    Alloc -->|"create Job + Service"| API["K3s API"]
    API --> Pod["vif -serve -name id"]
    Site -->|"vifs:// and wss:// links"| Player
    Player -->|"vif -join, 7777 under the edge's TLS"| Alloc
    Alloc -->|"route frame, then bytes"| Pod
    Alloc -->|"WSS payload, TCP 7777"| Pod
    Pod -->|"JSONL through PVC"| Logs["capped node tmpfs"]
    Logs -->|"read-only files"| Wisp["LogWisp, loopback"]
    Wisp -->|"SSE bytes"| Alloc
```

## 2. Runtime contract

| Property | Required behavior |
|---|---|
| Session unit | One process owns one match timeline. The world is in memory; no replacement pod inherits it. |
| Authority | The dedicated host's Shared world is canonical; guests predict and accept corrections. |
| Capacity | `-players` is a ceiling on guests, and so is the scenario's `max_players`. At capacity the health body reports `ready=false`, unless a guest away holds a place: a page reload takes it back, and past a session's one place a newcomer is given it; the process stays healthy. |
| Allocated lifetime | `-first-join`, `-empty` and `-drain` are enforced by `internal/lifecycle` over roster observations, and published on `/health`. The session's own bots count as occupancy, so a session only they occupy runs until a drain, which sends them away at once, or its lifetime, the Job's `activeDeadlineSeconds` (the router's `-lifetime`, 15 min), which the router tells its players five minutes and one minute ahead of and a standing session has none of (§9). |
| Join identity | The coordinator refuses a peer whose protocol, simulation fingerprint, capture schema, journal schema, tick interval, seed, RNG session or scenario digest differs from the offer it made. The corpus is not among them: glyphs are player domain, so each participant reads its own and a peer with different text still joins. |
| Session name | Optional. `-name` makes one address able to serve several sessions: the dialer sends it before the handshake, so a front door can route on it, and the session refuses a name that is not its own. A routing key, not a credential. Every fleet pod answers to its session ID, on every route (§9). |
| Crossing ordering | Ordinary crossings are judged by the capture's per-source sequence fence, not by their apply tick, so a link that misses the playout lead costs freshness rather than the player's action (§5). |
| Shutdown | `SIGTERM` drains: readiness false, dials refused as ending (`RefusalEnding`), exit when the roster empties or `-drain` elapses. The router lists the session `draining`, unroutable, with what its pod's deletion leaves it, until that pod is gone: one past its lifetime, and one deleted from the node, which `session.sh delete` does in the foreground so its Job outlives the drain (`allocator.listSessions`). A dial to a session whose pods are all being deleted or exited, or whose Job is finished, being deleted or gone, is refused as ended, for good (`errSessionEnded`, `this game has ended`), so a guest of it stops redialing; a pod still starting is out of reach, for a retry. |
| Health | One `/health` path. Its code is liveness; the body carries `ready`, `phase`, `expires_in`, roster, map, tick and build. |
| Storage | Match state is never persisted. A 256 MiB node tmpfs backs one Retain local PV/PVC for ephemeral public game logs, and an 8 MiB node directory backs a second, read-only one for scenarios. A session Job mounts those two claims and nothing else. Replacing the scenario tree is an atomic rename: a running match keeps the inode its pod mounted, and the next pod gets the new one. |

Kubernetes restart and replication do not create game-level high availability.
Authority succession helps already-connected participants after a host disappears;
it does not move an in-memory session into an unrelated pod.

## 3. Open work

What stands between this deployment and one a stranger can install is in
[todo](todo.md#fleet): rehearsing the install on bare Arch Linux and Ubuntu, a
full-roster measurement for the resource values, the failures a cluster has not
yet been put through, and promoting verified images to the node. A session takes
the bots its players bring, which run on their machines
([Bots](bots.md#pause-speed-and-session-lifetime)); its own, which the node runs,
stay closed on this deployment (`VIF_ROUTER_BOTS_MAX=0`) until their cost is read
there ([Measure a full roster](todo.md#measure-a-full-roster)). The standing learner
loses what it learned with its pod
([todo](todo.md#keep-the-standing-learners-population-across-pods)). Each address
creates one session per first-join window and joins or spectates 20 times a minute,
a household's dials beside one run's redials; one NAT is one address.

## 4. Security posture

A fleet pod's doors take **the router's ticket and no bare key** (`-admit ticket`,
the router's public key in the Job's arguments): the router runs each dial's
admission exchange through itself, on the front door and the browser route alike,
checks the dialer's proofs and mints a ticket naming the dialer's address and key,
which the pod verifies, spends once and checks the proof against
([auth design §3.6](auth-session-design.md#36-admission-tickets-and-accounts)). Anyone
who reaches the router can still join a session and influence its Shared world, by
name, within the budgets below; a signed-in player's ticket names the account the
identity service vouches for, so a drop keeps the account out, the roster shows its
name, and its joins and creates are budgeted by account rather than by the address
it shares. What is not accepted is a stranger being able to do anything *worse*
than play.

What bounds a stranger:

- at most `NetworkAdmitBurst` (20) admissions per address in each
  `NetworkAdmitWindow` (1 minute), tracked for at most `NetworkAdmitTracked` (1024)
  addresses at a session's own doors, past which a new one is refused, and at the
  router for eight a player its ceiling carries, whose oldest row then goes to the
  next, so the defense
  cannot become the exhaustion. It is keyed on the player's own address at the
  router, before its lookup on both routes, as one budget per address
  (`-client-joins`), the front door's from the dialer and the browser route's from
  `-client-address-header`; a
  dial whose sign-in names an account is moved to that account's budget once the
  exchange names it. At the pod every player arrives from the node's address, so a
  pod run with `-admit ticket` spends no address budget and charges the player the
  ticket names, as the router did;
- at most `MaxHandshakes` (8) handshakes in flight, each on its own goroutine within
  `ConnectTimeout` (5 s), as many dials closing after one that failed, and
  `MaxPrepared` (16) waiting for their player's press, `HandshakeShare` (4) of each from
  one address but at a pod run with `-admit ticket`; and every admitted stream closed
  after `NetworkLinkDeadAfter` (5 s) without a frame;
- a 16-bit frame length, bounded receive queues, and a bounded repair size, so no
  peer can make the host reserve memory by asking;
- `admissibleFromSource`, which applies a peer's artifact only if its type is one
  a producer sends, tagged as it sends it (`crossingRules`, `event.Crosses`),
  never a Shared or Local event made to look applied. It refuses a roster change,
  a reset, a hold, a rate, a machine transition or a spawn from anyone but the
  coordinator, a crossing or cursor sync that acts as another participant's
  cursor, a combat hit whose owner and emitter are not its sender's cursor, and a
  machine transition asked for by one that holds no cursor, which `Machine.Grant`
  then takes only as D-20 allows, never a `Tick` one;
- the join identity check, which refuses a peer that is not running this session
  before it is given a roster slot;
- a person a player's `-relay` door brings in needs a pass the pod verified or the
  place its own key holds, and the relays on one link hold four new places at most on
  their way in, twenty seconds each;
- fuzz targets on what a stranger's bytes reach, the join, the peer link and a
  published door's streams (`internal/network`, framed by `pkg/network`): whatever a
  dialer sends, malformed, oversized, replayed or cut short, is answered with an offer
  or a reason, and holds an identity or a link only once admitted, and whatever a door
  answers, the dial ends or holds a seat it checked; and on what the router reads ahead of
  them, the edge's PROXY header and the route frame, each taken whole or refused;
- the start gate, which waits on whoever is still on the link for one world install.
  A participant that goes silent is dropped at that bound and one that drops is
  excused rather than fatal, so neither holding a fresh session open nor ending
  somebody's match is reachable from that window, and a confirmation is keyed to the
  link it arrived on so no peer passes the gate on another's behalf;
- the session name, which every fleet pod sets: a stranger that cannot produce it
  never reaches Assign. It is a routing key rather than a credential — it is in
  every player's link and travels in clear — so what it bounds is a session being
  walked into, not one whose link leaked;
- the network policy: the game port reachable from the node alone, where the router
  places every player, the probe port from the node and the `monitoring` namespace,
  everything else denied, no egress;
- the router's published surface: exactly the create/list, log-stream, key,
  account and session-socket routes and the front door, bounded by the ten-session
  quota, the two-minute first-join expiry, `-client-creates` sessions per address
  (an IPv6 one's /64) in that window, one reading of the fleet per 2 s however many
  lobby pages list it, the advertised `limits` on what a caller may select, and the
  edge's rate limits on the browser route; without `-client-address-header` the API
  and the browser route charge no per-address budget. Its probe endpoints and every
  other path stay behind the node's own filter
  ([Deployment §6](kube-docker-deploy.md#6-the-nodes-own-filter));
- on both proxied routes: a 16-hex identifier looked up in Kubernetes state rather
  than supplied, a refusal for a session that is not live and ready, and
  `-route-max` connections per session over the two together, a routed game its
  roster's places, each released when
  its splice ends: a write stalled ten seconds ends a direction, and the other then
  has ten seconds. The browser route adds the `Origin`s it lists and the edge's rate limits,
  refused before the upgrade. The front door, the router's one Internet-facing
  socket, holds the connections yet to speak in a waiting room that closes its
  longest silent for the next, reads one frame of at most 512 payload bytes from
  each within five seconds, and refuses before it dials a pod (§9);
- a spectator being nobody in the session: the router answers a dial that only
  watches itself, from its copy of the session's feed, charged to the dialer's
  join budget and bounded by `-spectators` a session and `-spectators-per-address`
  of them an address (an IPv6 one's /64), a dial still being answered included.
  The pod is dialed once, under a ticket of kind `watch` the router signs for
  itself, sees no spectator's address or count, and sends nothing that takes a
  place or says where anyone listens (§9,
  [Multiplayer §5.8](multi-player.md#58-watching-a-session));
- `-authority host`, which is every run's default and what keeps that one port the
  only one. A migrate session gives each guest that takes over a listening port and
  publishes the addresses inside the session; a fleet session is its address, so it
  has no reason to want the other shape;
- `-no-cheats`, so every build of this game refuses the grants (`:god` and the
  rest) in a public match and reads God and Demon unavailable; a client changed to
  ignore the offer still writes its own cursor's state, which no host bounds
  ([Multiplayer §5](multi-player.md#5-membership-topology-and-authority-continuity)).

The firewall requirements in [Deployment §2](kube-docker-deploy.md#2-the-public-edge)
are what stand in front of the rest: the forwarded surface is the front door's 7777
alone, and the probe, log-stream and cluster API ports never leave the node.

## 5. Late-crossing ordering

A guest whose link misses its playout lead produces a crossing for T+3 that the
authority has not received when it reads its world at T+9: the capture cannot
contain it, though its apply tick is six ticks past. Judged by tick, the guest would
take the correction to hold the action and drop it, and the player would see their
cursor move, jump back a fifth of a second later, then move again once the next
capture carried it — the ordinary case for every action a correction straddles on an
Internet link. So `CaptureHeader.Crossings` carries one `{source, seq}` fence per
participant, the authority included, naming the sequence through which that world
contains that participant's ordinary crossings, and every ordinary frame is judged
by its source's fence rather than its apply tick wherever the question is asked: the
replay suffix, the scheduled queue, and frames arriving after the install
([Multiplayer §3.2](multi-player.md#32-the-capture-boundary)).

**Trade-offs, for review after live testing:**

| Decision | Alternative | Why |
|---|---|---|
| Remote entries are the **highest applied** sequence, not a contiguous prefix. | A contiguous prefix, exact in every topology. | Within one link a source's frames arrive in order, so the two are the same number in every topology the CLI builds. Where they differ — a frame overtaking a lower one across a relay — the maximum costs one cadence of a frame looking contained when it is not. A contiguous prefix would instead stall on a frame the receiver refused for a full queue and will never see, making that producer replay a growing suffix at every correction for the rest of the session. Bounded and self-healing beats exact and unbounded. |
| The **local** entry stays a contiguous prefix. | The same maximum. | Local dispatch can complete out of order, so a capture racing an input that was encoded but not yet dispatched must not claim it. |
| A source the header does not name is **claimed for nothing**. | Fall back to the tick. | The fallback is the misjudgment the fence exists to prevent. Keeping an artifact costs a duplicate the next correction repairs; discarding one costs the player their action. |
| The replay suffix is **cleared on reset**. | Leave it, as before. | A reset restarts the sequence counter, so a record retained across one carries a number a post-reset fence would compare against and get wrong in both directions. The old tick boundary pruned these by age; a sequence boundary has no such accident to rely on. |
| One vector in a **capture-schema bump**, not a compatible addition. | Keep the authority's own fence beside the vector. | Two fences answering one question is how they drift apart. Mixed builds are refused at the join by the capture-schema field in the identity check, so a bump costs nothing a mixed fleet was allowed to do anyway. |

**What the fence does not change.** Each participant stamps its crossings with the
lead its own link asks for, and the authority commits one that arrives late at its
own next tick ([Multiplayer §3.5](multi-player.md#35-command-frames-the-commit-and-pacing)).
A link that misses its lead still produces late frames, which the producer and the
authority apply at different ticks and the next correction reconciles; the fence
makes them harmless rather than rare, since the producer keeps its own action until
a capture contains it. `TestALateGuestActionIsNotUndoneByTheCorrectionThatMissedIt` in
`internal/app` shapes the host's receive side with twice the playout lead and fails
if the cursor moves back.

## 6. Resources

What the manifest asks for:

| Resource | Value | Rationale |
|---|---:|---|
| memory request / limit | 96 / 480 MiB | td's 500×250 map peaks at about 200–215 MiB with one guest (`vif -serve`, measured locally), plus headroom for a staging world after an authority change; `fighter` at 120×40 holds about 33 MiB. |
| `GOMEMLIMIT` | 448 MiB | 32 MiB under the limit, an earlier collection target, so the runtime collects instead of the kernel killing. |
| CPU request / limit | 100m / 500m | One guest was about 0.05 core in early measurement; the ceiling is wide until a storm is measured. |
| per bot | +32 MiB memory request, limit and `GOMEMLIMIT`; +64m CPU request and limit | A seat at 120×40 measured about 28 MB resident and 60 ms of CPU a second (`vif_headless`, a sandbox, not the node). `-bots-max` stops at 6, where the limit meets the `LimitRange`'s 672 MiB, under its one core. A seat is a world of its own, so a request for bots is refused on a map past that screen's 4,800 cells, a scenario's fixed one or the screen asked for (`botMapCells`). |
| termination grace | `-drain` and 10 s, 30 s at the default | Above the drain, so the process decides when the match ends. |

What one session actually cost, measured on the node with one guest on `wad`
defaults:

| Reading | One session |
|---|---|
| CPU | 144m |
| Memory | 59 MiB against a 96 MiB request |
| tmpfs | 12 MiB of 256 MiB |
| Log rate | 89 KiB in 30 s, about 3 KiB/s |

Ten of these is roughly 30 KiB/s into the 256 MiB tmpfs, which the 8 MB rotation and
the cleanup timer carry: a file untouched for 15 minutes past the session lifetime,
the router's `-lifetime` (30 minutes at the shipped 15m), is past its Job's deadline,
an ended session's, and goes; a lifetime of 0 sets no deadline, so no file goes by
age. A fleet kept full so holds its last 30 minutes and up to a rotation more for
each of its ten, 52 to 132 MiB, where with no cleanup it
would fill the tmpfs in two and a half hours. A standing session's file is never
that quiet: its live file and the two newest rotations the timer keeps bound it, at
24 MB, which its pod's memory carries too, since a session's log pages on the tmpfs
are charged to the pod that wrote them. The two of them and a full fleet at its
most take 176 MiB of the 256. The two standing sessions, read on the node by
`kubectl top` with nobody watching:

```
fighter, 2 bots   133m CPU of a 228m request   140 MiB of a 160 MiB request
cave, 1 bot        62m CPU of a 164m request    77 MiB of a 128 MiB request
```

Their logs, read over an hour on the node (2026-11-28), run at 9.4 and 4.0 KiB/s,
so the two newest rotations, not the 30 minutes, bound both, fighter rotating every
14 minutes; a debug session of one player on `fighter` logs 4.9. LogWisp lets go
of each file the timer removes: the tmpfs's used bytes were exactly its files'.

Do not scale the CPU and memory figures from here;
[Measure a full roster](todo.md#measure-a-full-roster) measures a four-player world,
which is the shape the manifest's values are for. The quota totals in
`10-quota.yaml` are ten game containers without bots and the two standing
sessions' with theirs, rounded up; the config-check init container counts only
against its own peak. A session with bots takes more than a bot-free one's share,
three sessions of three bots filling the CPU requests the standing ones leave, so
the router reads what the quota counts used and refuses the create it has no room
for as `fleet_full` (`allocator.fits`), where the API server would take the Job and
never run its pod.

Historical baseline worth keeping: server in lobby 12.0 MB RSS; embedded game with
one guest 61.75 MB peak; server after a guest left 40.1 MB; headless joiner with a
staging world 95.5 MB peak; two staggered guests 63.5 MB plateau; spatial grid about
30.5 MiB per world on a ceiling-sized map, 2 MiB since its cells went to 16 bytes
([Position §5](position-package.md#5-costs)). Repeated
resets plateaued rather than growing, so the RSS lag was runtime scavenging, not a
per-match leak.

### The router's own cost

What `vif-router` holds for what it carries, read on 2026-12-17 and a spectator again
on 2026-12-27 (Go 1.27.5, loopback, four cores) by the reading kept beside it
(`TestWhatTheRouterHoldsOfWhatItCarries`,
[Development §14](development.md#profiles-and-allocations)): the router's code in one
process, the pods' stand-ins and 1,000 clients of each kind in others. Each connection
opens with a joiner's 200 kB burst, then sends 125 bytes every 50 ms; each spectator
comes 40 records of 880 bytes past its feed's 8 kB starting point, which its catch-up
carries. Go's memory after a collection, heap, stacks and runtime, per one:

```
                                  Front door   Browser route
A player's connection to a pod    21 KiB       42 KiB       splice's two 4 KiB copy buffers, three stacks
A player's connection to a door   25 KiB       45 KiB       its stream beside them
A spectator                       10 KiB       19 KiB       its queue of 256 pointers, two stacks
A door's control connection       12 KiB
A log stream                                   84 KiB
A connection waiting to speak     5 KiB        22 KiB
```

A budget's key holds 147 bytes for an IPv4 host and 230 for an IPv6 /64. A splice
copying through 32 KiB buffers, as `io.Copy` gives it, held 81 and 97 KiB a player's
connection to a pod and 89 and 104 to a door, read 2026-12-13: the 4 KiB ones
(`spliceBuffer`) carry a session's frames, a joiner's world in a few dozen of them.
A door's stream holds its window, `NetworkTunnelStreamWindow`, only while a joiner's
world passes or its player does not read: a quiet one drops the buffer, and is charged
the window whole all the same, since its far end says how long it is held.

The browser route's extra is what net/http's handshake leaves its socket, the reader
among it. A message costs the router within the reading's noise, ±2 µs on TCP and
WebSocket alike, against 8-10 µs for the two ends (read 2026-11-27). A feed's writer and
a socket drop, past 4 KiB, what a burst grew their buffers to (`feedKeep`,
`writeKeep`); keeping it, a spectator held 39 and 78 KiB, a browser connection 135, and
a browser spectator of a feed with 256 KiB starting points a copy of one, 314 KiB,
where it now holds 26.

The kernel holds 3 to 8 KiB a quiet socket, and what a far end does not read. The router
asks for a send buffer of 64 KiB on each connection (`socketBuffer`), where the kernel
grows one to `tcp_wmem`'s most. Read on 2026-12-27 (Linux 6.18.44, loopback, `tcp_wmem`
to 4 MiB, `SO_MEMINFO` of the router's sockets), KiB a player's socket and its pod's,
their players reading nothing while the pod sends:

```
                      As the kernel grows it   32 KiB asked   64 KiB      128 KiB
100 that do not read  3,876 and 896            68 and 132     136 and 133  268 and 149
1,000                 not read                 68 and 132     136 and 138  268 and 173
```

What is left is the receive buffer of the pod's side, which goes with the splice, twenty
seconds after its player stopped reading, and within a minute of one reading at half
the rate a splice allows (`spliceRate`, 12.8 KiB/s). 1,000 joins of a 200 kB world
opened in the same 0.35 s; on a real link 64 KiB should cost that world no round trip,
which no reading here shows.

A watched session costs the router its copy of the feed beside its spectators: a
reader, a hub and their stacks, the session's scenario, the newest starting point, the
records since, 128 at most, and what only a slow spectator's queue still holds. The
copy inflates nothing. Read on 2026-12-27, one spectator on a feed with an 8 kB
starting point, 40 records of 880 bytes past it:

```
                                       Held      Charged
A fleet session                        96 KiB    110 KiB
A routed game                          124 KiB   174 KiB   its stream's window whole
```

A routed game's feed is held to what a game's needs, not to what a host's own door
allows (`doorHead`, `doorTail`): 2 MiB for a starting point, the largest a shipped
scenario was read to write being `td`'s 144 kB and a world of rock end to end 1.3 MiB;
and 1 MiB for the records after one, 16 players on `fighter` writing 204 kB. A larger
one ends the router's subscription and no spectator's at the host's own doors. The most
one game's audience makes the router keep, one slow spectator among them, beside what a
host's own door may:

```
                                              A host's door     The router
Its starting point and the records since      36.7 MiB          3.1 MiB   read by heap
A starting point on its way in beside them    32 MiB            2 MiB     read
Its scenario                                  4 MiB             1.1 MiB   worked out
What only the slow one's queue holds          36 MiB            3 MiB     worked out
The slow one's own copy of a record           1 to 32 MiB       32 KiB    worked out
```

The ceiling charges each kind that, rounded up (`carryKinds`, the router's
[Ceiling](../tool/vif-router/README.md#ceiling)): a player's connection 24 and 44
KiB and 64 more on a door, its stream's window, a spectator 16 and 24, a door 16 and a
log stream 88, the streams a sixteenth of the ceiling at most; a connection waiting to
speak is charged nothing, the waiting room bounding them, and the reading fails where
one holds a sixteenth more than its charge. A watched session is charged 48 KiB as it
opens (`audienceCost`), 64 more on a door, then its scenario and each record while
anything holds it, once however many queues do (`FeedConfig.Charge`).

The game sets the bytes ([Netcode §3](netcode-design.md#3-readings)): a host sends a
guest 1.8 to 2.5 kB/s on `fighter` at two to four players and a feed is 0.9 to 1.9 kB/s;
a pod's players cross the uplink once, a routed game's twice, in from its host and out
to each guest. Each GiB the ceiling carries is, of one kind alone:

```
23,831 browser players on pods  60 MB/s out
 9,709 browser players on doors 24 MB/s out, and as much in again
43,690 browser spectators       83 MB/s out
65,536 front-door spectators   125 MB/s out, 1 Gbit/s
```

The fleet's own most, 60 players (ten sessions at `-route-max` 6) and 3,072
spectators (twelve sessions at 256), is 77 MiB and 6.0 MB/s, in the shared domain; a
standing session's spectators under the player domain are sent 10 to 15 kB/s each
(§9). The rest is the routed games'. Memory bounds the router first up to a GiB on a
gigabit uplink; past it the uplink bounds an audience before the ceiling does, and
what the node's processors carry at that size is unread
([todo](todo.md#take-the-auth-readings)): `vif-router load` reads it on the node
([Router: Load](../tool/vif-router/README.md#load)).

Its unit holds it to half the machine (`MemoryMax=50%`) and sets no `GOMEMLIMIT`.
The router reads the limit itself (`resources`, the router's
[Ceiling](../tool/vif-router/README.md#ceiling)) and has its runtime collect toward
four fifths of it; the kernel's socket memory, charged to the unit too, takes the
rest. It plans on the least of that and half of what the machine has free, the pods
yet to start keeping the other half. The ceiling carries two thirds of the plan; the
router's own, 12 MiB at rest, and its budgets' tables hold the rest. It carries nothing new while less than an
eighth of the unit's limit or a sixteenth of the machine is free.

## 7. Verification

Automated, in the repository:

```sh
go test ./...        # includes lifecycle, drain, bots, identity refusal, probe and fingerprint
make verify          # plus vet and the build-tag matrix
```

By hand, on a dev machine — see [`script/README.md`](../script/README.md):

```sh
./script/test.sh all          # includes fleet and deploy
./script/test.sh load 2 3 60  # hosts with their own bots and a bot joiner: cost, slips, evictions

# the flag set the containers run; from another terminal, its probe and a join
./bin/vif -serve 127.0.0.1:7777 -probe 127.0.0.1:7778 -name 0123456789abcdef \
    -authority host -no-cheats -d -size 120x40 -players 4 -first-join 2m -empty 2m -drain 20s
curl -s http://127.0.0.1:7778/health          # and /metrics
./bin/vif -join vif://127.0.0.1:7777/0123456789abcdef
```

Against a cluster, [§13 of the procedure](kube-docker-deploy.md#13-first-session) is
the standing check: it proves the router's transaction, off-box joins over the
front door, the direct port and the browser route, the front door's and browser
route's refusals, the enforced network policy, the self-tagged file, deletion and
the empty steady state in one pass. Run it after every change to a live workload,
router binary, Role, mount or logging service, and after
[its reboot gate](kube-docker-deploy.md#14-the-reboot-gate).

What a cluster has not yet been put through is
[in todo](todo.md#put-a-cluster-through-its-failures).

## 8. Decisions

- **Allocated session, not a long-lived one.** A website creates the container, so
  the container ends itself. The long-lived shape remains available and is what the
  lifetime flags select when omitted.
- **`-empty` owns a bounded vacancy.** It preserves the world until expiry; the
  fresh-world reset is only for an unbounded hand-started server.
- **One away window.** The first-guest window and the empty grace are the router's
  defaults, both `parameter.SessionAwayWindow`. The grace counts the guests here
  (`Membership.GuestsPresent`), so it runs beside the last place's wait and not
  after it: a place that waits is nobody here, and its world runs on for its Wraith.
- **Twelve sessions, two of them standing, enforced by quota as well as by the
  router.** A ceiling only the router believes is one a router bug removes. The
  quota's compute totals are the API server's to count: the router reads them and
  adds no sum of its own.
- **A Job per session.** The process is meant to exit; a Deployment would restart it
  into a session nobody is in.
- **One address for every session, and no route around the router.** The front
  door places a join by its name, so every link has one shape and a stale one is
  refused. The direct NodePort each session once had beside it is gone: a pod admits
  its game port from the node alone, so every budget is keyed where the player's
  address is known, the host forwards one port, and `-sessions-max` bounds the fleet
  beside the quota in the pool's place.
- **The front door is the router's, and reads two frames.** Placing a join needs the
  lookup the browser route already makes, and admitting it one question and one answer
  ([auth design §3.3](auth-session-design.md#33-the-admission-exchange)); past them it
  copies bytes.
- **Admission is the router's.** Per-player budgets and rate limits for every
  proxied route live where the player's address is still known, never at the pod.
- **A thin router, not a second scheduler.** It exposes only the fixed session
  transaction on `/vif/api/`; K3s still schedules, admits, limits, terminates and
  garbage-collects every workload.
- **The router routes doors as it routes pods.** A run's `-relay` door published
  through a reverse tunnel is placed by name with the front door's checks, so a
  door behind a NAT is reached at the site and the router dials nothing a caller
  named. Allocation stays Kubernetes'; a player's own session published the same
  way is later work (Multiplayer §5.6).
- **Standing sessions are the router's.** The process that makes every session
  keeps these under their names and removes them as it stops, so an update's
  empty-fleet gate holds with them; a script on a timer would be a keeper beside it.
- **A standing session plays whether watched or not.** `cave`'s learner wants the
  rounds nobody watches. `fighter`'s two bots learn nothing, so holding it unwatched
  would save its CPU alone, 133m on the node (§6), at the cost of a hold policy
  at the pod, and a game held at a new run's tick 0 reads to the router as a lobby,
  which refuses the watch that would resume it.
- **Spectators are fed by the router, from one subscription.** A spectator spliced
  to its pod as a player is would cost the pod a stream each and the session its
  `-route-max`; the router holds the session's feed once and copies it, so a pod's
  cost does not grow with its audience and nothing of a spectator reaches it (§9).
- **No public delete endpoint.** The API is anonymous behind the site, so one player
  must not be able to end another's match.
- **Docker builds; K3s runs.** Docker and its system containerd stay disabled except
  during an on-demand build. The image is imported into K3s's embedded containerd.
- **One health path.** The code answers "should this process still be running";
  everything else is in the body, where the router reads it.
- **The vif JSON line is the log contract.** The workload writes it to the
  node-local PVC, and LogWisp and the router carry those same bytes without
  parsing or reshaping them.
- **The public stream is session output only, and names nobody.** K3s, kernel, the
  node's journal and the `admit` sub, which names where a dial came from and the
  doors players declare, remain operator-only; a record names a player by peer and
  slot, and an address by `admit` alone.
- **The host is the authority over identity.** A joiner reports; the coordinator
  decides.
- **Anonymous play, and hardening first.** A pod takes the router's ticket, and an
  account is optional ([auth design D12](auth-session-design.md#0-decisions)); see §4.
- **WebSocket on the standard library, terminated in the router.** `pkg/websocket`
  is one minimal RFC 6455 byte stream for `vif`'s native client and the router,
  which splices the browser route to the pod as the front door does (§9).
- **Drain waits for the roster with a deadline.** No participant migration: there is
  nowhere to migrate a match that lives in one process's memory.
- **`SIGHUP` terminates like any other signal.** No reload contract is planned.
- **A session ends on emptiness.** There is no gameplay terminal state; if one ever
  exists it attaches to `lifecycle.Controller.Expire` and nothing else changes.
- **Dedicated lobby:** quorum is one, or the scenario's `min_players`; `-players` is capacity.
- **Map bounds:** a scenario that sets up its own map (td) keeps it; otherwise an
  explicit `-size` wins, and without one the first person sets the shared map, or
  the session's own bots at 120x40 when it seats any.
- **Correction:** Shared capture is authoritative; Player-domain state is excluded
  and only explicit persistent local FSM lifecycle is re-derived.

## 9. The session routes

A session is reached by its name through the router alone, on two routes, and a
published door on a third; its pod answers to that name on each, so no route can
seat a player in a match their link did not name, and its game port admits the node
alone, so no dial goes around the router's checks.

| Route | Link | Path | Refuses a bad dial |
|---|---|---|---|
| Front door | `vif://<site>:7777/<session-id>`, `vifs://` where the edge ends TLS | host forward, or the edge's stream server under a PROXY header, the router on the node, the pod's 7777 | the router, before any dial: a first frame that is not a route, an identifier that is not 16 hex, a dialer past its budget (§4), the router at its ceiling (§6), a session unknown, over (§2), unready or full, one carrying all it is routed (`-route-max`, a routed game its roster's places); then, in the exchange it runs through itself, a proof that fails |
| Browser | `wss://<site>/vif/ws/<session-id>` | the site's edge, the router, the pod's 7777 | the router: another origin before the upgrade, the rest as the front door does (below) |
| Tunnel | `vif://<site>:7777/<session-id>`, a door's, `vifs://` as the front door's | as the front door, then the control connection the door's run holds open to the router, the run's door | the router: as the front door, then a run that takes no stream within the route timeout |

Any of these links joins from either client, a native one at a published door where
the routes serve one certificate or the router is told what each shows (`-route-leaves`,
[Auth and session design §3.3](auth-session-design.md#33-the-admission-exchange)). A
browser cannot dial a `vif://` link, and a link can be typed onto another route's
port, so a client that no route answers looks the name up in the site's
`GET /vif/api/sessions` and dials the routes listed for it, or, for a name the list
holds not, a private routed game's or a relay's door, the name at each route's prefix
its `limits` name (`join_prefix`, `ws_prefix`); a route's own refusal stands, and so
does its failure where the site names neither
([Services §6](services-and-networking.md#6-operator-session-surface)). A private
game stays on no list, its name the only way in.

**A tunnel** is a door a run publishes through the router rather than a pod: the
run holds a control connection open to the front door, is named from the pods'
identifier space and handed the link, and for each dial placed on that name the
router opens a stream on that connection, spliced as a pod's connection
is ([Multiplayer §5.6](multi-player.md#56-relay-doors-and-the-router)). The front
door's checks run first, so a tunnel costs what a pod costs; what it adds is the open
the run owes within the route timeout, and a publication costs its address a join.
As many doors are carried at once as the ceiling could carry one guest of each,
under `-tunnels` where it is set, `-doors-per-address` bounds those one address,
an IPv6 one's /64, holds, a publication waits while the router's ceiling (§6) has
no room for its first guest, and a name is resumed only by the run it was issued to,
within `NetworkTunnelResumeWindow` of losing its control connection, so no run takes
a pod's name or another's, and no resume turns a relay's door into a game. A relay's
door is no session; a host's own is a **routed
game**, published where `-host-target` names where, its new name spending its
address's create budget, and a public one is listed beside the pods
([Router: Doors](../tool/vif-router/README.md#doors)). The node's operator ends a
door for good, its name refused for the away window (`POST /admin/drop`,
`deploy/game.sh drop`;
[Router: Announcements](../tool/vif-router/README.md#announcements)). Every connection placed, on
a pod or a door, is accounted for as it closes, by the session's name and never the
dialer's address.

**Spectators.** A dial that only watches (`MsgSessionWatch`,
[Multiplayer §5.8](multi-player.md#58-watching-a-session)) is answered by the
router and not spliced. On either route it is placed as a join is, by the frame,
the identifier and the dialer's budget, and then served the watch handshake by
the router itself (`network.ServeWatch`), holding no connection to the pod and
none of `-route-max`. The first to watch a session opens the router's one
subscription to it (`audiences`, `tcpRouter.subscribe`): a watch dial of the
router's own at its pod, or on a stream of a routed game's door, under
a ticket of kind `watch` it signs for itself (subject `router:feed`), which takes
the session as shown, its scenario and its feed. A hub repeats that feed to every
spectator, each record as it came (`FeedHub.Repeat`), and shows a new dial the
session of the feed's newest starting point, so the world a dial builds is the one
its feed begins from.

- **Cost.** A session serves one subscriber however many watch, and with nobody
  watching copies nothing. A spectator costs the router a copy: the feed's 0.9 to
  1.9 kB/s, about 10 µs of CPU a record, two records a second
  ([Netcode design §3.8](netcode-design.md#38-the-feed)), and 10 to 19 KiB (§6).
- **Domain.** `-spectate-domain player` (`VIF_ROUTER_SPECTATE_DOMAIN`; `shared`
  unless set) starts each pod in the player domain
  ([Multiplayer §5.8](multi-player.md#58-watching-a-session)): its feed carries what
  each bot it seats sees alone, as extra records, which the router's hub repeats to
  a pod's spectators and leaves out for a routed game's (`audience.door`), whatever
  that host's feed carries. A player who joined is at no pod, so a launched
  session shows its bots' alone. Each bot adds 6.4 kB/s to a spectator's copy on
  `fighter` and 9.1 on `cave`
  ([Netcode design §3.8](netcode-design.md#38-the-feed)): a standing `fighter:2`
  is 15 kB/s a spectator against 1.8 shared, a `cave:1` about 10 against 0.9, and
  the two at 256 spectators each 6.3 MB/s of egress, 50 Mbit/s, where shared they
  are 0.7. `-spectators` is what bounds it.
- **Ceilings.** `-spectators` (256; 1024 at most; 0 shows no session) bounds a
  session's audience, a routed game's to the most its host reports with its game
  (`GameState.Spectators`), and `-spectators-per-address` (4; 0 leaves it to the
  first) one address's share of it, counted as the join budget counts an address,
  and so not at all on the browser route without `-client-address-header`; the
  router's own ceiling (§6) bounds them, and each session's copy of its feed, with every
  player's connection. A dial past any of them is refused as `RefusalAudience`, which a
  client retries when a spectator leaves. A session with no seat free is still shown, a
  spectator taking none; one that is not live is refused as a join is, and a pod still
  in its lobby as not started (`ErrUnstarted`), read off its health before it is dialed.
- **Lifetime.** The subscription is opened or refused within `audienceOpens` (15 s) in
  all, which its dials wait, and dropped `audienceLinger` (15 s) after its last
  spectator left, so a page that reloads finds it. A feed the pod ends reaches each
  spectator with the pod's reason; one whose link is lost tells each to find it
  again, and the redial opens a new subscription, as does a routed game's whose host
  is away. A feed whose next record the ceiling has no room for ends in the router's own
  words, to be watched again once there is. A dial on a game whose name the router
  keeps for its host meanwhile, or whose door opens nothing for the subscription, is
  refused as its host away (`ErrHostAway`), charged nothing, for a viewer to dial again
  until the game is back or its name is no longer kept. A standing session's tells its
  spectators to watch again either way (below).
- **Listing.** `GET /vif/api/sessions` carries `spectators` and `spectators_max`,
  the most it is shown to (a routed game's at most its host's), in each session,
  `watchable` in a routed game's while its door carries its feed, and the router's
  `spectators_max` and `spectators_room`, how many more its ceiling takes, in
  `limits`, for a lobby to offer what would be granted.
- **Not fed.** A relay's door is a guest's and writes no feed, so a dial that only
  watches one is refused (`ErrUnwatched`), as it is with `-spectators 0` and at a
  routed game its host shows to nobody.

**Standing sessions.** The lobby always has the games `-standing` names to show
(`VIF_ROUTER_STANDING`, `fighter:2,cave:1`): each a scenario its own bots play,
filling every seat, so its pod seats no dial but a watch. The router's keeper
(`standing.go`) makes each at start and whenever it is gone, looking every 5 s and
making one at most once a minute, so one whose pod never stands costs a create a
minute. It is charged to no address and counted as any session is, by
`-sessions-max` and the quota; one gone while the fleet is full comes back as a
session ends. The same pass removes every session whose pod has exited, standing or
not, so a Launch is checked against the sessions the listing shows, not finished
Jobs waiting out their TTL, which stays the backstop while the router is down; the
listing's `sessions_room` names the room a create would find.

- **Name.** A standing session answers to its scenario's name in every pod it is
  made in (`standingID`, a digest cut to 16 hex), so its links outlive each pod.
  Its objects carry the label `vif.lixenwraith.dev/watch-only`, which the listing
  reports as `watch_only` and the keeper selects by, removing one of a name it does
  not keep.
- **Shape.** No `activeDeadlineSeconds`, as the learner keeps what it learned in
  memory and loses it with its pod, and `-shed-window 0`, so a host that cannot
  keep its tick plays slower rather than open a seat by shedding a bot.
- **Continuity.** When its feed ends, by its pod's end or its link's loss, the
  router tells the spectators to watch again whatever the pod said, and holds a
  watch dial that finds no pod while the keeper makes the next, looking each second
  for 10 s (`standingWait`), inside the 15 s a spectator waits for an answer, then
  refusing it as starting again, which a spectator retries for the away window. So a page keeps
  watching across pods at a dial of its budget each.
- **Lifetime.** The router removes them as it stops and waits for their pods to go,
  so an update that stops it meets an empty fleet, and they come back on the new
  revision as it starts; a crash leaves them, for the restarted router to keep.
  While it runs, `session.sh blockers` and `drain` pass over them and their logs,
  and `delete` refuses one.

**The front door.** `vif-router` listens on `-route-listen` beside its API. A
connection waits to speak in a room both routes share, a place for every eight
players the ceiling carries and four of them one address's; a full room, or a full
share, closes its longest silent connection for the next, so those that say nothing
hold nobody out, and at most 32 pods are looked up and dialed at once on each route, a
dial past them refused for a retry, to play or to open a session's feed; a standing
session's wait holds no place while it sleeps. It reads exactly
one `MsgSessionRoute` frame, under a five-second deadline and `MaxTunnelFrame`'s
1024 bytes, since a door's publication opens on the same port, and refuses a name
that is not 16 hex; resolves the pod with the lookup the browser route uses; dials
`podIP:7777`, re-encodes the name to it and splices the two sockets with
half-close, Go setting `TCP_NODELAY` on both. A direction ends when its peer closes
or a write stalls ten seconds, and the other then has ten seconds. A stream that
does not open with a route frame is closed unanswered; every other refusal is a
`MsgJoinReply` whose reason `vif -join` prints. The cost is the browser route's:
native play depends on the router process, and the pod sees every player at the
node's address, so its `admit` record names the node and the per-address budget is
the router's (§4).

**Where the browser route's layers stop.** Nginx terminates TLS and forwards the
`Upgrade`; it never looks at a frame. `vif-router` checks method, identifier
syntax, that the request is an upgrade, `Origin` (403) and the handshake (426 for
another version, 400 for a bad key), each a status before any 101. It then answers
the 101 and places the stream with the front door's own placement and waiting room: the
route frame, the player's join budget, the session's liveness and readiness and the
shared ceiling, then `podIP:7777`, each refused as the join reply both clients read,
since a page is never shown a status. It splices with the front door's `splice`,
`TCP_NODELAY` on every socket, and never dials an upstream a caller named. The page
wraps its own `WebSocket` as a `net.Conn`, and `vif -join wss://…` dials with
`pkg/websocket` and sends the URL's origin; both send the route's last path segment
as the name inside the stream, which the router places and the pod checks, so
the protocol, bounds and handshake are a native client's.

**What it costs.** The pod sees browsers at the node's address, as it sees
front-door players, so its budget is one per session and the router keys the
per-player one in its place (§4). The router unmasks
and frames the bytes. Measured on loopback against a pod pushing every 50 ms and a
client pinging every 20 ms, an echo took 78 µs through the router's end and 72 µs
through the front door, and nginx with TLS added about 0.3 ms; in the field a native
`wss://` join matches the front door. The nginx block is in
[`deploy/website/vif.nginx.example`](../deploy/website/vif.nginx.example), and
[Multi-platform §5](multi-platform.md#5-browser-networking) holds the decision record.

## 10. Acceptance and rollback boundary

The deployment is complete when all of these hold, and the open work of §3 is what
stands between here and there:

- ten concurrent files have distinct names and matching self-tags;
- the browser route refuses another origin before the upgrade, and both routes
  refuse an unknown session, a session that is not ready and the connection past
  what it is routed (`-route-max`, a routed game its roster's places) before any dial,
  with a reason the player reads; both refuse a player
  past its join budget, and the API one past its creation budget;
- session pods remain Restricted, tokenless, and free of direct `hostPath`;
- router RBAC cannot read `pods/log`;
- tmpfs is hard-capped, K3s fails closed without it, and reboot clears it;
- a full tmpfs causes bounded log loss without ending a game;
- standalone LogWisp holds no Kubernetes credential and binds only loopback;
- stopping LogWisp does not stop allocation, state, or gameplay;
- SSE preserves source bytes and stays bounded under slow and reconnecting clients;
- public logs exclude host, K3s, credential, and exact client-address data;
- every resource value in `30-session.yaml` cites a full-roster measurement; and
- [§13 of the procedure](kube-docker-deploy.md#13-first-session) passes after reboot.

These constraints hold for every change until then:

- keep the `vif` namespace at Pod Security `restricted`;
- session pods mount only the `vif-fleet-logs` claim and the read-only
  `vif-fleet-wad` claim — never a direct `hostPath`;
- the game writes complete JSONL records, and no component tails Kubernetes pod
  logs, splices router JSON, or inserts a field after serialization;
- LogWisp stays one independent node service with no Kubernetes credential, never an
  router child or a per-session container, and the router may proxy its bytes
  but must not parse, normalize, buffer, or own the stream processor;
- stop allocation and prove the fleet empty before changing a live workload,
  router binary, Role, mount, or logging service;
- build LogWisp from upstream `main`, never a pull-request head, and judge its
  journal only by the invocation running the installed binary;
- announce restarts, simultaneous clients, and deadline-sensitive joins first;
- put placeholders in repository commands; never commit a real machine address;
- remove rendered files, probe pods and verification JSONL after each change, and
  preserve the mounted tmpfs and the Bound PV/PVC;
- keep the previous router binary and configuration until the next live
  [§13](kube-docker-deploy.md#13-first-session) passes.

Rollback restores the preceding router or LogWisp from its updater's `.previous`
set; every other component comes back by running `./deploy/update.sh` for it at the
earlier revision, which rebuilds the session image the image update removed. It
may also disable the site's routes or stop LogWisp. It never lowers Pod Security,
mounts a direct `hostPath`, deletes a Bound PV/PVC in use, or unmounts the tmpfs
while K3s is running. The per-component commands are in
[`deploy/guest/README.md`](../deploy/guest/README.md).
