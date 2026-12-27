# vif-router

`vif-router` is the narrow boundary between the vif website and the `vif`
namespace, and the router every session is reached through. Kubernetes still
schedules, isolates, limits, terminates and garbage-collects every session. The
allocator only performs the fixed transaction that Kubernetes has no anonymous
endpoint for:

1. count the fleet's Jobs as the quota does and refuse past `-sessions-max`, or
   where the namespace's quota has no room left for a Job, a Service and a pod and
   for the session's requests and limits, which a session's own bots grow;
2. create one non-retryable Job, whose pod answers to the session's identifier;
3. read its UID and create the owner-referenced ClusterIP Service, which nothing
   dials: its EndpointSlice is how the pod's readiness is read;
4. wait for a ready EndpointSlice and `live=true ready=true` from `/health`;
5. return the session's join targets and health-derived state.

Each Job mounts the read-only `vif-fleet-wad` claim at `/wad/scenario` and
`/wad/image` in its config-check init container and its session container, and the
node-affine `vif-fleet-logs` PVC only in the session container. The game writes
`/var/log/vif-fleet/<session-id>.jsonl` and tags every application record with
`fields.session_id`; the router neither reads nor rewrites those bytes. One
standalone LogWisp service reads those files and binds its SSE endpoint to
loopback. The router's `/vif/api/logs` handler is a byte proxy: it does not
parse, retain, or reserialize stream events.

It has no database. Jobs and Services are the durable state, and startup
reconciliation deletes a Job left without its Service or a Service left without a
valid Job owner. Completed Jobs are never resurrected: a session whose pod has
exited, which is how a pod says its session is over, loses its Job and Service at
the keeper's next pass, every 5 s, so neither the count nor the quota holds it; the
Job's `ttlSecondsAfterFinished` is the backstop while the router is down.

It keeps the standing sessions `-standing` names (`fighter:2,cave:1`) by the same
transaction, charged to no address: each at start and whenever it is gone, under
the name its scenario gives it, watch-only, its bots in every seat, with no
`activeDeadlineSeconds`, and all of them removed as the router stops; see
[the session fleet §9](../../doc/kubernetes-fleet.md#9-the-session-routes).

Build it from the repository root:

```sh
make router
```

The production service reads a short-lived ServiceAccount token from a file on
every Kubernetes request, so the root-owned token timer can replace that file
atomically without restarting the router. It reaches the addresses it is given and no
other: its clients of the Kubernetes API, the pods' probes and the identity service
follow no redirect, and the API server is verified by `-kube-ca` alone. See
[`doc/kube-docker-deploy.md`](../../doc/kube-docker-deploy.md#11-the-router).

## HTTP API

| Request | Result |
|---|---|
| `POST /vif/api/sessions` with an empty body, `{}`, or `{"players":N,"bots":K,"log_level":"info","scenario":"td","size":"160x48"}` | `201` and one created session. Those five fields are the whole of what a caller may choose; an omitted one takes the deployment default (no bots), an unknown one, or anything past the object, is a `400`, on the operator's routes too. `429 create_budget` once the caller's address has created `-client-creates` sessions in one `-first-join` window, or its signed-in account `-account-creates` (Admission, below), its `Retry-After` the seconds left; a refused request or a full fleet spends none. An address's attempts are counted apart, 20 a minute whatever came of them, before its sign-in is asked about, and a full fleet is answered from the reading a list is. |
| `GET /vif/api/sessions` | `200` and `{ "sessions": [...], "limits": {...} }` for every session whose pod has not exited and, after them, the public routed games (Doors, below), the oldest first, 100 of them: `next`, where more follow, is what `?after=<next>` asks the following page by, which holds routed games alone, and `?limit=N` asks for 1 to 200 a page. One reading answers every request for 2 s, encoded once for each second of its age, its `expires_in` counted down to each by whole seconds, and a create discards it. `create_wait_s`, beside them, is the seconds until the caller's address may create again, `0` while it may now; an account's own budget is said by the create it refuses. The response is `private, no-store`. |
| `GET /healthz` | Process liveness. |
| `GET /readyz` | Verifies that the current token can reach the Kubernetes API. |
| `GET /vif/api/logs` | Proxies the loopback LogWisp SSE response byte-for-byte, asking for it with the caller's `Accept` and `Last-Event-ID` alone. An unavailable upstream returns `503 log_stream_unavailable`. One address, an IPv6 one's /64, holds four streams at once, `429 log_streams` past them, one the edge named nobody on being no address's share, and each is charged to the router's ceiling (below), 88 KiB and LogWisp's descriptor beside its connection's, `503 router_full` where it has no room or the streams hold a sixteenth of its bytes or its descriptors between them. A stream ends once a write to it stalls ten seconds. |
| `HEAD /vif/api/logs` | `200` and the stream's headers, answered here: upstream refuses a HEAD on the stream path, and a probe should not open a stream. Only the `GET` reports upstream availability. |
| `GET /vif/ws/<session-id>` | `101` and one browser participant, whose socket this router terminates and splices to the resolved pod's game port or a published door (Doors, below), or one spectator, which it feeds itself (Spectators, below). Published only where `-web-origin` is set; elsewhere `501 web_route_not_configured`. |

An error is `{"error":{"code":"…","message":"…"}}`. A create can also answer
`413 request_too_large` for a body over 1 KiB, `415 content_type` for one not sent
as `application/json`, `503 fleet_full` with `Retry-After: 10` when the fleet holds
`-sessions-max` sessions or its quota has no room for this one, `504
session_not_ready` or `408 request_canceled` (the
session was removed either way), and `502 kubernetes_error`.

One session row has this shape:

```json
{
  "id": "3c3a8eec0cbb6f17",
  "join_target": "vif://play.example.com:7777/3c3a8eec0cbb6f17",
  "ws_url": "wss://play.example.com/vif/ws/3c3a8eec0cbb6f17",
  "scenario": "td",
  "size": "first",
  "created_at": "2026-09-11T12:00:00Z",
  "routable": true,
  "spectators": 0,
  "spectators_max": 256,
  "state": {
    "live": true,
    "ready": true,
    "capacity": 4,
    "clock": "stopped",
    "expires_in": "1m27s",
    "guests": 0,
    "bots": 0,
    "map": "500x250",
    "build": "v0.1.0 (1154b8a6)",
    "phase": "waiting",
    "tick": 0
  }
}
```

`state` is the pod's `/health` body without its `address`, `reason` included when
there is one, except that `expires_in` is the sooner of the game's countdown and the
Job's `activeDeadlineSeconds`. An occupied game runs no countdown, so the Job's
deadline is what it reports. `guests` counts the session's own bots too, since each
holds a seat; `bots` is how many of them are bots. `ready` says the door takes a
dial for a place: a seat is free, or a guest away holds one, which their reload
takes back and, past a session's one place, a newcomer is given; `guests` below
`capacity` tells which. A session carrying all the connections it is routed (Front
door, below) lists `ready` false with the reason its next dial is refused by,
whatever its seats. A pod that is not ready, or whose probe fails, reports
`live=false` with its pod phase or `starting`, and `routable` is false until its
address is a ready endpoint. A pod being deleted is read all the same and listed
`draining` until it exits, `ready` and `routable` false, its `expires_in` the sooner
of its own and the deadline its deletion set; so is the session of a Job being
deleted in the foreground, as `deploy/k3s/session.sh delete` deletes one, its
Service gone ahead of it, until no pod of it is left. `scenario` and `size` are what the
session was created with, kept as annotations on its Job; `map` is the map it has,
from the first tick on. `watch_only`, present and true alone, marks a standing
session, its seats all its own bots': its pod seats no dial, being full, and a page
offers it to spectators. `build` is the binary the session runs, named as a refusal
of another build names it, so a page can be told before it dials one. `spectators`
is how many watch the session through this router now, a dial still being answered
included, and `spectators_max` the most it is shown to at once, the router's
`-spectators`.

A routed game's row is a pod's in shape, with `kind` `routed` and what its host
reports: `id`, `join_target`, `ws_url`, `scenario`, `created_at` (its first
publication), `routable`, `spectators`, `spectators_max`, the fewer of the router's
and its host's, `watchable`, present and true while its door carries its feed
(Spectators, below), and `state` with `live`, `ready`, `phase` in the lifetime's
words, `guests`, `bots`, `capacity` (the seats guests take, the host's own apart),
`map` and `tick`. Each field of a row, a pod's too, is bounded before it is listed: a
build and a reason are one printable line, a phase not the
lifetime's, a scenario outside the scenario pattern and a map not `WxH` are dropped,
counts are held to a roster's and the tick to 2^53 - 1, the most a page reads
exactly. While its host is away the row is unroutable and not watchable, `live` and
`ready` false, `reason` `host away` and `expires_in` what is left of the away window
its name is kept for (`parameter.SessionAwayWindow`, two minutes).

`limits` names what this deployment will accept — `players_max`, `bots_max`, the
allowed `log_levels`, most verbose first, and the installed `scenarios`, default
first — and what an omitted choice gets, so a caller offers only choices that would
be granted, and can name the defaults, rather than discovering either by refusal;
and the room the site has: `sessions_max`, the fleet's size, `sessions_room`, how
many more sessions a create is given now, counted as a create is checked, so a page
offers a Launch only where it would be granted, `doors` and
`doors_max`, the doors runs publish through the router and the most it carries now,
`spectators_max`, the most one session is shown to at once, 0 where none is,
`spectators_per_address`, how many of them one address may be, and `client_joins`, the
joins it may make a minute, neither of which a page can count,
`host_target`, where a player's own host publishes a routed game (Doors, below),
absent where the router routes none, `join_prefix` and `ws_prefix`, the link to any
name on the front door and the browser route with the name appended, by which a
client reaches a name the list holds not, a private routed game's, on the route its
link does not name, and the router's own ceiling (Ceiling, below):

```json
{
  "players_max": 4,
  "players_default": 4,
  "bots_max": 0,
  "log_levels": ["debug", "info", "warn", "error"],
  "log_level_default": "info",
  "size_default": "first",
  "sessions_max": 10,
  "sessions_room": 8,
  "doors": 0,
  "doors_max": 16,
  "spectators_max": 256,
  "spectators_per_address": 4,
  "client_joins": 20,
  "carried": 3440640,
  "carried_max": 134217728,
  "players_room": 2280,
  "spectators_room": 5321,
  "host_target": "vifs://play.example.com:7777",
  "join_prefix": "vifs://play.example.com:7777/",
  "ws_prefix": "wss://play.example.com/vif/ws/",
  "scenarios": ["fighter", "blank", "recall", "td"],
  "scenario_descriptions": {
    "fighter": "Survive escalating storms, lure Krakens through mazes, cut the Devourer's guts, and defend the tower.",
    "blank": "An empty arena for experimenting with commands and building scenarios.",
    "recall": "Recall: repeat the sequence with keys 1-4 or by clicking the buttons; each level adds a step.",
    "td": "Defend two central towers in a sprawling maze against escalating enemy waves."
  },
  "scenario_fixed_maps": {"td": "500x250"},
  "scenario_min_players": {"fighter": 1, "blank": 1, "recall": 1, "td": 1},
  "scenario_max_players": {"fighter": 16, "blank": 16, "recall": 16, "td": 16}
}
```

`scenario_descriptions` is each scenario's top-level `description`,
`scenario_min_players` and `scenario_max_players` its `min_players` and
`max_players`, and `scenario_fixed_maps` its `[map] fixed`, the size it says its map
holds throughout, so the screen a request names does not size it. All are read from
its `scenario.toml` on every request as the names are; `fighter` off the volume is the
game's embedded fallback, described by that. A scenario that states one past the
file's first 4 KiB, or a top-level one after any table, is absent from that object
and still offered; with none at all the key is omitted. `players` must also fall in
the scenario's range, which an omitted one is moved into from the default, and a
scenario needing more than `-players-max` is refused. `-players-max`
defaults to `-players`, `-bots-max` to `0` and `-log-level-min` to `debug`:
publishing the API must not hand an anonymous caller a sixteen-player world, the
fleet's CPU or its shared log rate, so each opens only as far as an operator sets
it. A value outside them is refused with `400 invalid_request` naming the bound,
never clamped. `size` is `first`, or a `WxH` screen whose game area (the screen less
the game's gutters and status rows) is a map the grid can hold.

`bots` seats that many of the session's own bots, each a roster guest playing the
scenario's own bot, or the embedded `default` graph where it carries none. A new
session is ready only while a seat is free, since nobody is away from it yet, so a
request is also refused bots that leave no seat for a person: at most
`players - 1`. The bots occupy the session as people do, so one nobody else joins
plays on until a drain or its `-lifetime`, the Job's `activeDeadlineSeconds`, ends it. A
standing session's bots are the deployment's, which `-bots-max` does not bound.
`-bots-max` is at most 6, the most whose pod envelope fits the namespace's
`LimitRange`. Each bot is a world of its own, measured on a 120x40 screen, so bots
are refused on a larger map: a scenario's fixed one, or a `size` past 4,800 cells.

`id` is the session's stable public identifier and the name its pod answers to.
`join_target` and `ws_url` are opaque strings this router produces: `join_target`
is the front door below, the one address every session is dialed at, since a pod
is reached from the node alone. `ws_url` is absent where the deployment publishes
no browser route, which is what a page keyed on it reads as "this fleet is for
native clients".

`-web-origin` lists the origins the browser route answers, comma-separated. The
first is the site's: `ws_url` is built from it, and only its page signs in by its
cookie (Admission, below). One after it, another hostname of the site or an
extension's `chrome-extension://<id>` (32 letters a to p), is placed as the site's
page is, under the same budgets and refusals, and is given the ticket a dial with
no sign-in is, whatever cookie its upgrade carries. A page on a listed hostname is
still handed a `ws_url` on the site's, which its `connect-src` must allow, and one
that checks the URL it was given against its own location hides the link.

The browser route validates what HTTP must before it upgrades — method, identifier
syntax, that the request is an upgrade, `Origin` against the origins `-web-origin`
lists (`403`) and the handshake itself (`426` for another version, `400` for a bad
key) — then answers the `101` with `pkg/websocket` and places the stream as the
front door places a dial, waiting to speak in the same room (Front door, below): the
route frame, the player's join budget (the
front door's, below), the router's ceiling, the session's liveness and readiness in
reconciled Kubernetes state, the connections that session is routed counted with
the front door's, and the pod's game port. Each of those is refused as the join reply a page reads, since a
browser is never shown a status, and the stream is then spliced to the pod. It never
accepts an upstream a caller named: the identifier is a routing key looked up in
Kubernetes, not an address supplied. The decision record is in
[`doc/multi-platform.md`](../../doc/multi-platform.md#5-browser-networking).

The router deliberately exposes no public delete endpoint: this API is
anonymous behind the site, and one player must not be able to terminate another
player's match. Sessions expire themselves; operators retain `kubectl` and
`deploy/k3s/session.sh delete` for exceptional cleanup, and the node alone drops a
routed game (`/admin/drop`, Announcements below).

`-log-stream-url` is required and accepts only an absolute `http` URL with a
loopback IP, explicit port, exact `/stream` path, and no credentials, query, or
fragment. The production unit orders after and wants LogWisp for normal startup,
but it does not require or execute it. Allocation, state, health, and readiness
therefore remain independent while a missing stream produces only the stable 503.

## Front door

`-route-listen` (`:7777`) is one TCP port for every session. A connection that has
not yet said what it dialed for waits in a room both routes share (`waiting`): a
place for every eight players the ceiling carries, 64 at least, four of them one
address's, an IPv6 one's /64, and under an edge nobody's until its PROXY header
names the dialer. Where the room or an address's share is full, the connection
silent longest, the address's own first, is closed for the next, so a dial that
speaks at once is never held out by those that say nothing. A dialer's first frame
names the session; the router
resolves it as the browser route does, dials the pod's game port, replays the name
and copies bytes both ways until each side has closed, or until a write has stalled
ten seconds or the other direction ended ten seconds before. A stream that does not
open with a route frame within five seconds is closed unanswered. Every other
refusal precedes the dial,
in a join reply the dialer prints: an identifier that is not 16 hex, a dialing
address past `-client-joins` (the game's own budget of 20 joins a minute, shared
with the browser route), the router at its ceiling (below), 32 pods being looked up
and dialed at once on its route already (`routePlacing`), a feed's opened for spectators
among them, for a retry, a session unknown,
one that is over (`this game has ended`, for good: every pod of it being deleted or
exited, or its Job finished, being deleted or gone, where a pod still starting is
out of reach, for a retry, and a standing session's spectators wait for the next),
unready or full, in its pod's own kind (ending, starting while its lobby closes on
its roster, else full), and one carrying all the connections it is routed over both
routes: `-route-max` for a pod's session or a relay's door, and for a routed game as
many as its roster has places, its guests' seats and its host's own, which no guest
takes, so a guest's redial is placed while its last connection still closes. Each
connection placed, on a pod or a door, is accounted for as it closes (`session route
closed`: what it reached, the bytes each way, the seconds), and its record names
neither the dialer nor a door's name ([Logs](#logs)).

## Admission

With `-ticket-key` the router admits in band ([auth design D5, D6](../../doc/auth-session-design.md#0-decisions)):
after placing a connection it reads the door's question, sends it to the dialer,
reads the dialer's answer, checks the proofs over the door's nonce and the
certificate the dial was shown, where the question names any (`-route-leaves`), and,
where the answer shows no pass, adds a ticket under its key naming the dialer's address,
the first key it proved and, at a published door, that door's id; every frame after is
spliced. With none it runs the same exchange, keeps a sign-in back from the door as ever
and adds nothing. Each session's Job carries the router's public key (`-admit ticket:<key>`), so its doors take that ticket and no
bare key, and `GET /vif/api/keys` lists the key for a host that admits the site's
players by it. Behind an edge that ends TLS for 7777, as this deployment's front
door is, `-route-proxy-protocol` reads the edge's PROXY header first, from the
peers `-route-proxy-from` names, every one where it says `any`, and
`-route-secure` has the links read `vifs://`; a deployment with no such edge gives
`-route-cert`, or `-route-selfsign` for a certificate made at each start, and the
router ends TLS itself; with `-route-selfsign` each session's `door_fingerprint` is
what a dial pins, so a machine with no root certificates still joins privately.

With `-identity-url` and `-introspect-url`, which need a ticket key, the router publishes the identity
service's routes (`/vif/api/auth/*`: the path and body as sent, 4 KiB at most, a path
spelled in escapes none of them; of the headers those the service reads, `Content-Type`,
`Authorization` and `Cookie`, and the player's address in `-client-address-header`) and, in the exchange above, asks the service which account
a sign-in names: the token a native dial sent over TLS (`sign_in` in its answer) or
the `vif_sign_in` cookie the upgrade of the site's own page carried, the page of
`-web-origin`'s first entry; an origin listed after it signs in by no cookie. The
ticket then names the account (`acct:<id>`) and its name, which
the pod copies onto the roster; the token is stripped before the pod, and a token the
service does not know, or a service that does not answer, mints an anonymous ticket.
A sign-in also moves the budgets: a signed-in dial's join is charged to the account
and the address's charge at the route frame given back, and a create carrying the
sign-in (`Authorization: Bearer`, which a native run sends to an https site alone, or
the page's cookie) is charged to the account under `-account-creates`, so a player
behind a shared address is held to its own budget, not its neighbors'. Each budget
tracks eight addresses and accounts for every player the ceiling carries, 4,096 at
least (`keysPerPlayer`), an IPv6 /48 a sixteenth of them with its /64s past that
sharing one row, all of IPv6 half by the same rule, and past them the row begun
longest ago goes to the next, so a crowd of addresses refuses nobody else.

## Doors

A run that joined a session and relays for people who cannot reach the host can
publish its `-relay` door through the router instead of binding one (`vif -join …
-relay vif://<site>:7777`, `vifs://` under the edge's TLS): it sends
`MsgSessionPublish` on the front door and holds the stream as its control
connection, and the router names the door from the pods' identifier space and
answers with the link (`vif://<site>:7777/<session-id>`, or `vifs://` as `join_target`
reads) and a token the run resumes the same name with after a lost connection. A
dial on that name is placed as a dial on a pod is — the route frame, the join
budget, the router's ceiling, the session's — and then the router opens a stream
on the control connection (`MsgTunnelOpen`), which the run takes
(`MsgTunnelAccept`); the dial is spliced to it, the name the run's door answers to
re-encoded to it as a pod is sent its own, and the run charges the dial no budget
of its own. The streams share the one connection, 32 at once, so a run costs its
address one connection whatever its roster, and every stream ends with it. A run
that takes none within the open timeout refuses the dial for a retry, as a pod out
of reach does. Both ends keep the control
connection alive (`MsgTunnelKeep`); a silent run is dropped. A publication costs the
publisher's address a join, and waits while the router's ceiling has no room for its
first guest; the ceiling, and `-tunnels` under it, bound the doors carried at once
(Ceiling, below) and `-doors-per-address`
those one address, an IPv6 one's /64, holds; a name is resumed only by the run it
was issued to, live or within the away window of losing its control connection, a host
restarted within them by the token it kept, so no run takes a pod's name or
another's, a relay's door is resumed by a relay alone, a game naming one publishing
anew for a create, and a run that ends its door (`MsgTunnelEnd`) leaves no name to resume,
which the log's `door closed` says (`ended`). The listing's `limits` count doors
(`doors`, `doors_max`).

A host's own door is a **routed game** (`vif -host vifs://<site>:7777`, `-listing
public`): its publication carries its game (`network.GameState`), the spectators it
may be shown to included, which it reports again on the control connection as it
changes (`MsgTunnelState`). It is taken only where `-host-target` names where hosts
publish, which the listing names as `limits.host_target`; with none it is refused
for good, relay doors unchanged. A new one spends its address's create budget, the
API's `-client-creates` per `-first-join` window, and is refused past it to retry,
given back when the door is refused; its resume spends a join. A public one is
listed beside the pods (HTTP API, above) for its control connection's life and, its
host away, the away window after; a private one is routed all the same and listed nowhere,
its name the only way in. Its publication is answered with the link a page joins it
by (`ws_url`) beside the front door's, which its host shows. The design is
[Multiplayer §5.6](../../doc/multi-player.md#56-relay-doors-and-the-router).

## Spectators

A dial that only watches a session (`vif -spectate <link>`, a page's
`?arg=-spectate=<ws_url>`) opens with `MsgSessionWatch` in the route frame's place
and is answered here, on the front door and the browser route alike: placed as a
join is, by the frame, the identifier and the dialer's join budget, then served the
watch handshake by the router, holding no connection to the session and none of
`-route-max`. The first spectator of a session opens the router's one subscription
to its feed, at its pod or on a stream of a routed game's door, under a
ticket of kind `watch` the router signs for itself where it signs tickets, and every
spectator is sent a copy, so the session serves one subscriber however many watch.
Under `-spectate-domain player` each pod shows its player domains: its feed
carries what each bot it seats sees alone, as extra records the router repeats to
its spectators beside the rest. A routed game's spectators are sent none, whatever
its host's feed carries: a host shows its player domains at its own doors alone.
`-spectators` bounds a session's audience, a routed game's to the most its host
reports (its `-spectators`, 8 unless set; none behind a passphrase), and
`-spectators-per-address` one address's share, a dial past either, or past the
router's ceiling, refused as a full audience for a retry; a session with no seat
free is still shown, and a pod still in its lobby is refused as not started before
it is dialed. The subscription is dropped 15 s after its last spectator left. A
routed game's is held to a 5 MiB starting point and 1 MiB of records after one, and a
feed the router's ceiling has no more room for ends, its spectators told so and shown
the session again once it has.

A routed game whose host is away has no feed: its spectators are told the feed was
lost, as a pod's are when its link is, and a host that ends its game tells them in
its own words. A dial on it meanwhile, to watch or to play, is refused as its host
away for a retry, charged nothing, until a run takes its name up again, a scenario
change's rebuilt run included, or the window ends and it is no such session; a door
that opens nothing for the router's subscription is its host away too. A relay's door
carries no feed, nor a routed game whose host shows it to nobody, and a dial that only
watches one is told so. The design is
[Fleet §9](../../doc/kubernetes-fleet.md#9-the-session-routes) and
[Multiplayer §5.8](../../doc/multi-player.md#58-watching-a-session).

## Ceiling

The ceiling bounds all the router carries at once, every session's and door's players'
connections and spectators over both routes and the feed of each session watched, each
charged what one was measured to hold of the router's memory, and one on a door the
window its stream may hold beside
([Fleet §6](../../doc/kubernetes-fleet.md#the-routers-own-cost)):

```
                        front door   browser route
a player's connection   28 KiB       44 KiB         and 64 KiB more on a door
a spectator             16 KiB       24 KiB
a session watched       48 KiB                      and 64 KiB more on a door, its scenario
                                                    and each record of its feed while kept
a door                  16 KiB
a log stream                         88 KiB
```

Its bound is what the node gives, read as the router starts and every 5 s after
(`resources.follow`), since its pods' memory and an operator's limits change under it.
The memory the Go runtime may hold is the unit's `GOMEMLIMIT`, else four fifths of the
tightest memory limit over the router's cgroup (cgroup v2), which the router then has
its runtime collect toward. The router plans on the least of that and half of what the
machine could still give it, the pods yet to start keeping the other half; the ceiling
carries two thirds of the plan, the router's tables and collector the rest.
`-carry` caps it and never raises it, and where the node tells nothing is the ceiling
itself, 128 MiB with none. Short of an eighth of its limit free, or of a sixteenth of
the machine, the router carries nothing new until memory is given back. The
descriptors the process may hold open, less 256 of the router's own and the waiting
room's places, bound it beside the bytes: a player on a pod holds two, and one on a
door, a spectator, a watched pod's feed, a door's control connection and a connection
of the API's one each; past them the API closes the next. A connection is held to its
charge: the kernel keeps 64 KiB unsent for each (`socketBuffer`), and a splice ends once
a write to one end stalls ten seconds, or once the writes to it have waited twenty more
than an end reading 12.8 KiB/s would have them, the slowest a door sends a scenario at.
The charges but a door's window and a session watched are readings taken again with
`VIF_SCRIPT_ROUTER_LOAD=1000 go test ./tool/vif-router -run
TestWhatTheRouterHoldsOfWhatItCarries -v`, which fails where one holds a sixteenth
more than it is charged. A change of an eighth of the ceiling is recorded (`router
limits`), and one of what bounds it once a minute at most.

A dial is charged after its join budget and before its session is looked up, and
given back as its connection or its watching ends. One past the ceiling is refused
as the router's own, `this router carries all the players and spectators it can`, a
player's as a full session is and a spectator's as a full audience, and costs the
API server, a pod and a door's run nothing. A door is charged its control
connection, and as many are published as the ceiling could carry with one guest
each, `-tunnels` capping that; one is published only while the ceiling has room for
its first guest,
so a run's relay doors and routed games share the ceiling through their guests. The
listing's `carried` and `carried_max` are the bytes charged and the ceiling, and
`players_room` and `spectators_room` how many more of each it takes now, each
counted alone at its dearest charge, the browser route's on a door; `doors_max` is `doors`
while `players_room` is 0. A page tells the router's ceiling from a session's own
limits by them.

## Announcements

The router tells a session a line, which everyone in it reads on the status line,
each player, one behind a relay and each spectator: the session's authority crosses
it as `EventSessionAnnounce`. It reads in orange, a band of yellow and green
crossing it twice a second for its first three, and holds the line for twelve
whatever the game posts meanwhile, the console keeping each
([Rendering §9](../../doc/rendering.md#9-ui-and-debug-projections)). The line goes
to the session's pod as an order, `network.OrderBody` signed with the key the
tickets are, POSTed to `/order` on the pod's probe port; the pod takes it at the
gate its tickets pass (`TicketGate.Order`), for itself and once. A router with no
`-ticket-key` sends none.
A routed game's host is told on its door's control connection (`MsgTunnelSay`,
`TunnelHub.Say`) and says it to its game the same way.

- **A session's end.** `-lifetime` is the Job's `activeDeadlineSeconds`, 15 minutes,
  played or not; the router says `This server closes in 5 minutes` and `in 1
  minute` ahead of it (`announcer.pass`), again at the next pass to one that did not hear,
and the pod, signaled, says `This server
  is closing in 20s` as its drain begins. A standing session has no end.
- **An operator's word.** `POST /admin/announce` with `{"text": ..., "session":
  ...}` says the line to every session and routed game, or to the one named, and
  answers how many heard it: `./deploy/k3s/session.sh announce '<text>'`. `deploy/update.sh` says
  `Servers are restarting for an update` ahead of a drain.

`/admin/` answers the node alone: a request from loopback that names no player
(`-client-address-header`), which every request the edge passes does; any other is
answered as a path nobody serves. `POST /admin/sessions` is a create charged to
nobody, taking a create's body and `hold`, which has the session wait its whole
life for a first guest, so it holds one of the fleet's places with nobody in it
(`HOLD=true ./deploy/k3s/session.sh allocate`).

`POST /admin/drop` with `{"session": ..., "text": ...}` ends a routed game, or a
relay's door, for good (`TunnelHub.Drop`; `./deploy/game.sh drop <session-id> ['<text>']`),
a private one by its name. The game's host is told the text, `This game was closed
by the site` when none is given and nothing when it is empty, and says it to
everyone in its game as it says an announcement, the door kept `NetworkTunnelDropGrace`
(1 s) for that; the control connection then closes, every stream with it, and its
guests play on alone. The row leaves the list at once, with no host away, and the name is kept for the away window only to
refuse its run's return for good (`ErrDoorDropped`, a `RefusalDropped`), where a
name lost is resumed and one unknown published anew: the run stops publishing and
posts `Hosting through <router> refused: the site closed this game`, which its
console keeps while the text holds the status line. It answers
`{"dropped":true,"kind":"routed"}`, `404 unknown_session` where no door is
published under the name, and `409 hosted_session` for a fleet session, whose Job
the router deletes for nobody (`./deploy/k3s/session.sh delete`, which `game.sh
drop` runs for one, after announcing it the text).

## Logs

The router writes JSON records to standard output, which its unit hands to the
node's journal, kept two weeks at most (`deploy/guest/journald-retention.conf`). A
record names a pod's session by its id, which the lobby lists, and a door by the
number the router gave it as it was published (`TunnelHub.Number`), never by its
name, which joins a private game or reaches a player's run. It names no account,
sign-in, origin or user agent, and a dialer's address only for a front-door
connection refused for lacking the edge's PROXY header or not coming from it. An
address turned away again within a minute, there or with its account past its budget,
writes one record, and the minute's end says how many more there were (`dials turned
away`); a dial past its address's own budget writes none. `/vif/api/logs`
is the
games' stream, which the router carries byte for byte and never writes to.

## Load

`vif-router load` reads a running router under routed games that are not games. Each
is a stand-in host publishing its door as `vif -host` does, with stand-in players,
joined through the door's admission and echoing 125 bytes every 50 ms, and
spectators, sent an 880-byte record every half second: the shapes the ceiling's
charges were read in ([Fleet §6](../../doc/kubernetes-fleet.md#the-routers-own-cost)).
It runs on the router's own machine, past the edge: each stand-in dials the front
door behind a PROXY header naming an address of its own (198.18.0.0/15), so each
has its own budgets. The games are private unless `-public`, every door is ended as
the run stops, and nothing but a stand-in can play or watch one.

It raises the load a level at a time, holds each and prints what it read, then asks:
Enter raises, `h` holds and reads again, `s` stops. A reading is what the stand-ins
saw (joins, echoes, records, connections lost), the listing's `limits`, the router's
unit (its cgroup's memory, socket memory and processor time), the node (available
memory, idle processors, TCP sockets, tracked connections) and the stand-ins' own
cost. Its verdict is one of:

| Verdict | Meaning | Then |
|---|---|---|
| `healthy` | the level held | the next level is offered |
| `strained` | it held, with something near its end: an echo's or a record's 99th percentile past half of `-latency`, the unit past nine tenths of its limit, processors under a tenth idle, the stand-ins using half the processors themselves, connection tracking past four fifths | the next level is offered, the reasons listed |
| `full` | the router turned dials away by its ceiling, its doors or a budget: its own bound, not a failure | what it took is held; no level is raised |
| `broken` | what a player would feel or the node not survive: a connection or a door lost, a dial that broke, a 99th percentile past `-latency`, the listing failing or slower than 2 s, the unit killed or restarted, the node under a tenth of its memory | the level is given back: its games are ended, and the level before it is held |

A hold ends early once a connection is lost or the node runs short. `-auto` raises
unasked while a level is healthy or strained and stops at the first that is not.

Load measures the router its `VIF_ROUTER_` variables set: `-door`, `-api` and
`-proxy` default to its `-route-listen`, `-listen` (on loopback where it listens on
every interface) and `-route-proxy-protocol`, so it runs with router.env's variables,
`sudo sh -c 'set -a; . /etc/vif-router/router.env; exec vif-router load'`. Without
them it runs only where all three are given. A refusal is one sentence on stderr,
exit 78.

| Flag | Default | Meaning |
|---|---|---|
| `-door` | the router's `-route-listen` | the router's front door |
| `-api` | `http://` and the router's `-listen` | the router's API, whose listing is read |
| `-proxy` | the router's `-route-proxy-protocol` | write the PROXY header an edge writes; `false` where the router reads none, and one address's budgets then bound the run |
| `-games` | `10,30,100,300,1000,2000,3000,5000` | games held at each level |
| `-players`, `-spectators` | `2`, `2` | joined to each game |
| `-hold` | `30s` | how long a level is held and read |
| `-rate` | `200` | dials a second while a level fills |
| `-latency` | `250ms` | the 99th percentile that breaks a level |
| `-unit` | `vif-router.service` | the unit whose cgroup is read, refused where it has none; empty reads none |
| `-out` | empty | a file each reading is appended to, a JSON line each |
| `-auto`, `-public` | `false` | raise unasked; list the games |

## Settings

Every flag reads a variable, `VIF_ROUTER_` and its name in capitals, a hyphen as
`_` (`-join-host` is `VIF_ROUTER_JOIN_HOST`); a flag given beats it, and a variable
left empty keeps the default. The production unit passes the installed copy of
`deploy/guest/vif-router.env`, which `update-vif-image.sh` gives the
`VIF_ROUTER_IMAGE` line. A `VIF_ROUTER_` variable no flag reads stops the router,
named, so the file holds nothing the router ignores; the scripts' own knobs are
`VIF_SCRIPT_ROUTER_`.

- `vif-router -h` prints every flag to stdout and exits 0.
- `vif-router settings` prints every setting as the router would run with it, a
  `VIF_ROUTER_NAME=value` line each, defaults included, refusing what the router
  refuses; the deploy scripts read it, not router.env.
- A refused flag or variable, or a ticket key or route certificate file it cannot take,
  stops the router with one record and exit 78, which its unit does not restart on
  (`RestartPreventExitStatus=78`) and `./deploy/update.sh router` mends.
- `-ticket-key`, `-route-cert`, `-route-key`, `-route-leaves`, `-kube-ca` and
  `-kube-token` are absolute paths. A key file, the ticket seed, the route key and the Kubernetes token,
  is read only when it is a regular file of at most 64 KiB, owned by root or the
  router's user, that no group or other may write and no other may read.

| Flag | Default | What it sets |
|---|---|---|
| `-listen`, `-route-listen` | `:9080`, `:7777` | the HTTP API and probes; the front door |
| `-route-proxy-protocol` | off | the front door is reached through an edge that writes a PROXY header, version 1 or 2, before each dial, whose address then keys the budgets and the tickets; a dial without one is closed |
| `-route-proxy-from` | empty | the addresses or prefixes the node sees the edge connect from, the edge's own only where nothing on the way rewrites them, comma-separated, an IPv4 one in `::ffff:` form read as IPv4, without which `-route-proxy-protocol` stops the router: a dial from any other peer but the node's own loopback is closed unread, since whoever writes the header names the address every budget is keyed on; `-client-address-header` is believed from them alone too, and may name them with no PROXY header read; `any`, given alone, takes every peer's header, safe only while nothing but the edge reaches the router. The node's own value is given once, `./deploy/update.sh --proxy-from <address> router`, and carried by each update |
| `-route-cert`, `-route-key` | empty | end TLS on the front door here, for a deployment with no edge to; the key defaults to the certificate's file |
| `-route-secure` | off, on with `-route-cert` or `-route-selfsign` | the front door is reached over TLS, so `join_target` and door links read `vifs://` |
| `-ticket-key` | empty | the file holding the Ed25519 seed admission tickets are signed with, which `vif-router keygen` writes; empty mints none and sessions run open |
| `-route-selfsign` | off | end TLS on the front door with a certificate made for this run, in place of `-route-cert`; the sessions API carries its fingerprint (`door_fingerprint`), which a dial pins |
| `-route-leaves` | empty | a file naming the certificates an edge that ends TLS shows this router's dials, `sha256:<hex>` a line, a `#` line passed over, eight at most, which a native dial binds what it proves to: one it is shown that the file does not name stops the dial. It is read again for each dial, so a renewal adds the next one's line before the edge serves it (`openssl x509 -in <certificate> -outform der \| sha256sum`) and restarts nothing: write the file anew and move it into place, since one malformed or naming none leaves the last whole reading standing, with a record. With no such file a pod's dials go unbound and a door's bind to its tunnel's certificate; a route the router ends TLS on itself needs no line |
| `-identity-url`, `-introspect-url` | empty | the identity service's two loopback listeners: `/vif/api/auth/` is forwarded to the first, the second is asked which account a sign-in names, for the ticket `-ticket-key` signs, without which both are refused; empty publishes no accounts |
| `-join-host` | required | the host every `join_target` and door link names, a host name or an address, with no scheme or port |
| `-web-origin` | empty | the origins the browser route answers, comma-separated: the site's first, which `ws_url` is built from and whose page alone signs in by its cookie, then any other site's or an extension's `chrome-extension://<id>`; empty publishes no browser route |
| `-image` | required | the session image; `update-vif-image.sh` writes it on the node |
| `-log-stream-url` | required | the loopback LogWisp stream `/vif/api/logs` proxies |
| `-players`, `-players-max` | `4`, `-players` | the default guest ceiling and the highest a request may select (at most 16) |
| `-bots-max` | `0` | the most bots a request may seat (at most 6) |
| `-log-level`, `-log-level-min` | `info`, `debug` | the default session level and the most verbose a request may select |
| `-scenario`, `-wad` | `fighter`, `/var/db/vif/wad` | the scenario a request runs when it names none, and the volume scanned for the others |
| `-size` | `first` | the default session screen, the host's `-size`: `WxH`, or `first` for the first person's terminal, which a session seating bots plays at 120x40 instead; a scenario may or may not make it its map |
| `-first-join`, `-empty`, `-drain` | `2m0s`, `2m0s`, `20s` | the session's lifetime bounds, passed to its pod, each a second or more, `-first-join` inside `-lifetime`; the first two default to the away window (`parameter.SessionAwayWindow`); the pod's termination grace is `-drain` and 10 s |
| `-lifetime` | `15m0s` | how long a session runs at most, its Job's deadline, which its players are told ahead of (Announcements, above); 0 sets none |
| `-route-max` | `8` | connections a pod's session or a relay's door may hold over both proxied routes (1–16); a routed game holds its roster's places, under `-carry` and `-tunnels` |
| `-tunnels` | `-1` | doors runs may publish through this router at once at most; 0 publishes none, and `-1` as many as the ceiling could carry one guest of each (Ceiling, above) |
| `-doors-per-address` | `4` | doors one address, an IPv6 one's /64, may publish at once (0–64); 0 leaves it to `-tunnels` |
| `-host-target` | empty | where a player's own host publishes a routed game, listed as `limits.host_target`: the front door, `vif://` and `-join-host` and `-route-listen`'s port, or `vifs://` under `-route-secure`; empty refuses a host's publication |
| `-spectators` | `256` | spectators one session is shown to at once through this router, a routed game at most its host's, each sent a copy of the one feed the session writes (0–1024); 0 shows no session |
| `-spectators-per-address` | `4` | spectators one address, an IPv6 one's /64, may be in one session at once (0–1024); 0 leaves it to `-spectators` |
| `-spectate-domain` | `shared` | what the sessions this router makes show their spectators, each pod's `-spectate-domain`: `shared`, the world its players share, or `player`, with it what each bot the pod seats sees alone; a routed game's spectators are sent the shared domain whatever its host shows |
| `-carry` | `0` | MiB the router's players' connections and spectators hold at once at most, over both routes and every session and door; 0 takes what the node's memory gives (Ceiling, above) |
| `-client-address-header` | empty | the header the site's edge overwrites with the player's address, believed from the peers `-route-proxy-from` names where it names any; a request from another peer, the first recorded, or with no single address in it, is charged to its peer, the node's own to nobody; empty charges no budget on the API or the browser route |
| `-client-joins`, `-client-creates` | `20`, `1` | joins per address per minute over both proxied routes; sessions per address per `-first-join` window |
| `-account-creates` | `4` | sessions per signed-in account per `-first-join` window, charged in place of the address's budget; an account's joins count under the account at `-client-joins`; 0 budgets every create by address |
| `-sessions-max` | `12` | the sessions the fleet holds at once, counted as its quota counts them, an ended one until the router removes it, the standing ones among them (1–64) |
| `-standing` | empty | the sessions kept for the lobby, `scenario:bots` comma-separated, each scenario once and 1–6 bots; empty keeps none |
| `-ready-timeout`, `-poll-interval` | `75s`, `1s` | how long a create waits for readiness, and how often it looks, each a second or more |
| `-kube-api`, `-kube-ca`, `-kube-token` | `https://127.0.0.1:6443`, `/etc/vif-router/server-ca.crt`, `/etc/vif-router/token` | the Kubernetes API, an absolute https URL; its CA certificate, the one authority it is verified by; the ServiceAccount token, read again for each request |
| `-kube-timeout`, `-namespace` | `10s`, `vif` | the timeout of one Kubernetes request, a second or more; the namespace the sessions are made in |
