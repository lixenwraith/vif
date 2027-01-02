# Services and Networking

Services own process/host resources whose lifecycle differs from ECS systems:
external file access, terminal raw mode, audio output, the immutable content
corpus, and an optional network transport. Networking is assembled for a
trusted-peer session of up to `parameter.MaxPlayers` participants; a solo run
contributes no active network capability. The session contract, the
correction path and what remains of both are in
[Multiplayer](multi-player.md).

## 1. Service lifecycle contract

```go
type Service interface {
    Name() string
    Dependencies() []string
    Init() error
    Start() error
    Stop() error
}
```

- Registration: Single-threaded composition; names must be unique.
- `Init`: Acquire/configure resources but do not start background goroutines.
- Resource binding: Optional `Contribute(*engine.Resource)` exposes a typed capability
  after every service initialized.
- `Start`: Begin goroutines/process work after the whole application is assembled.
- `Stop`: Idempotently stop work and release both Init- and Start-acquired resources.

The separation prevents a service goroutine from observing a half-constructed
world. `Hub.StartAll` runs before the scheduler, input, and render loops; reverse
shutdown completes before process exit.

## 2. Dependency ordering and rollback

```mermaid
flowchart TD
    Register["register named services"] --> Sort["deterministic topological sort"]
    Sort --> Init["Init in dependency order"]
    Init --> Bind["bind typed resources"]
    Bind --> Start["Start in dependency order"]
    Start --> Stop["Stop initialized services in reverse order"]
```

The hub delegates to `core.TopoSort`, the same Kahn implementation that checks the
system dependency graph. Names and dependent lists are sorted so
unrelated siblings have a deterministic order. Missing dependencies and cycles are
startup errors, and the resolver reports them as typed errors the hub renders
in service terms.

If `Init` fails, already initialized services are stopped in reverse order. If
`Start` fails, already started services are rolled back; the app's final close
then stops the initialized superset. Normal `StopAll` visits every initialized
service in reverse order and logs individual errors without preventing later
cleanup.

All current services declare no dependency, so the registered subset initializes
alphabetically. The dependency mechanism exists for future capabilities that
actually require another service; do not invent dependencies merely to choose
an arbitrary order.

## 3. Current service inventory

- `file`
  - `Init`: No-op; the service is built over the ordered configuration roots.
  - `Start`: No-op.
  - Contributes: `FileResource.Provider`, a generic categorized open capability.
- presentation
  - `Init`: The host's (`window`, `browser`, `android`), else `terminal`, which
    constructs the terminal, enters raw/alternate-screen state and detects or forces the
    color mode.
  - `Start`: The terminal starts its blocking poll loop.
  - Contributes: Exposed directly to app/render/input as `app.Presentation` rather than
    as an ECS resource.
- `content`
  - `Init`: Resolve, load, sanitize, and freeze corpus/cursor.
  - `Start`: No-op.
  - Contributes: `ContentResource.Provider`.
- `audio`
  - `Init`: Build engine/config and load optional documents.
  - `Start`: Freeze/register sounds, probe backend, start mixer/supervisor.
  - Contributes: `AudioResource.Engine` when available.
- `network`
  - `Init`: If enabled, build transport/handlers.
  - `Start`: Listen or connect.
  - Contributes: `NetworkResource.Port`; absent under `RoleNone`.

Assembly is mode-dependent:

- `ModePlay`: file, presentation, content, audio, and network; `RoleNone` unless `-join`
  makes it `RolePeer`. `-host` and `:host` open a port of their own once the clock runs
  (§6)
- `ModeHeadless`: file and content for ordinary harnesses; a script or bot run
  (`app.RunScript`, `app.RunBot`, a holder's bot seat) additionally registers
  `RoleHost`/`RolePeer` network when given an address
- `ModeReplay`: file, presentation, content, and audio
- `ModeScript`: file, presentation, content, audio, and the same `RoleHost`/`RolePeer`
  network a headless script registers
- `ModeServer`: file, content, and `RoleHost` network; no presentation and no audio

The predicates in `internal/app/internal/config` are authoritative for presentation and
audio capabilities, then build capabilities constrain them further. A
`vif_headless` build has no terminal or audio adapter; `vif_noaudio` has no audio
adapter. Native networking is role-selected separately:
play constructs the no-op-capable socket adapter, while every other mode
constructs it only for a host or join address, which only a script or bot run and
`-serve` may be given. A browser registers the same adapter for a `-join` naming
its site's route `wss://<site>/vif/ws/<session-id>`, or a session's `vif://` or
`vifs://` link, which it joins by the route its site lists, and is refused `-host`,
`-serve` and a bare `host:port`, none of which it could bind or dial. The router
terminates the route and splices it to the session's game port; a native client
may dial it too, and otherwise keeps TCP, under TLS at a `vifs://` front door.
Replay input controls playback rather than the mode router, and its screen's resize
affects presentation rather than recorded geometry.

Content and audio details are covered in
[Content, assets, and tools](content-assets-and-tools.md) and
[Audio architecture](audio.md).

## 4. Terminal service

The external `lixenwraith/terminal` module owns OS terminal capabilities. The
adapter in this repository owns application lifecycle:

- `Init` creates the terminal and calls its initialization once; a run replacing
  another on a retained terminal finds it open;
- `Start` spawns one poll goroutine;
- terminal events enter a buffered 256-element channel, which outlives a run on
  a retained terminal, so nothing typed during a replacement is lost;
- `Stop` releases the terminal unless `Retain` said the process keeps it across
  its runs, as `app.Run` does; `Release` then closes the loop by posting a
  synthetic closed event, waits for the goroutine, and always finalizes the
  terminal, even when Init succeeded but Start did not;
- a panic in the poll loop performs an emergency terminal reset, flushes stdio,
  prints a stack, and exits to avoid leaving the shell unusable.

The polling channel applies backpressure rather than silently dropping normal
terminal events: if the app stops consuming, the poll loop waits until space or
shutdown. Terminal flush is performed by the render orchestrator outside the
world lock, and the module writes output on its own goroutine, so a terminal that
stops reading holds that goroutine and never the frame loop; `Blocked` reports how
long its write has waited, and `Fini` gives up on it after two seconds.

## 5. Capability injection

Services do not receive a `World` constructor argument. After `InitAll`, the hub
calls contributors in dependency order and fills only the capability fields
they own. `GameContext` then creates the remaining simulation resources.

```mermaid
flowchart LR
    Service["service-owned implementation"] --> Adapter["narrow engine resource interface"]
    Adapter --> Systems["systems consume capability"]
```

This direction prevents the I/O layer from directly mutating component stores.
Files expose a categorized `Open` capability; content exposes `NextBlock`; audio
exposes the audio engine; networking exposes a `network.Port` that drains
notifications and sends opaque framed messages.

## 6. Operator session surface

`ModePlay` registers `NetworkService` on every run (a browser only for a `-join`).
Unless the run joins, it uses `RoleNone`, so Init/Start are no-ops and no
`NetworkResource` is contributed: a play run's `-host` opens its own port once the
clock runs, the path `:host` takes. A script or bot run can register an active
service without a terminal; ordinary `NewHeadless` deliberately rejects address
flags so no caller can bypass the start/ready gate. The entry points:

- `-host <bind-address>`: Bind before the terminal starts, so a port the run cannot have
  ends it with the reason on stderr, as a `-join` that cannot dial does; then play at
  once and serve the listener when the clock starts, exactly as `:host` does. A rebuilt
  run that cannot reopen its door plays on solo.
- `-join <addr>`: Dial and receive the anchor before App construction, adopt host
  identity, then take the world and the roster from the start gate.
- `-spectate <addr> [slot]`, `:spectate <target> [slot]`: The targets `-join` takes,
  dialed to watch: the run takes no place in the session, and looks from the player on
  `slot`, else the first playing. The command dials while this run plays on and replaces
  the run, its bots and its journal once the session answers, so a refusal leaves the
  game as it was; while spectating, `:spectate <slot>` follows another player
  ([Multiplayer §5.8](multi-player.md#58-watching-a-session)).
- `-spectators <n>`: How many spectators a session this run hosts feeds at once, 0 to
  1024; 8 unless set, 0 takes none.
- `-spectate-domain shared|player`, `:domain [shared|player]`: What a session this run
  hosts shows its spectators: `shared`, the default, the world its players share;
  `player`, with it the player domain of each cursor this run's own process plays, the
  host's and its bots'. A guest's is never shown, and the door a router routes is fed
  the shared domain whatever the host's. The flag stands for its run; the command and
  the menu's row are saved in `[play] spectate_domain`
  ([Multiplayer §5.8](multi-player.md#58-watching-a-session)).
- `-name <name>`: With `-host` or `-serve`, the name this session answers to, so one
  address can serve several. A host that sets one refuses a dial that names nothing, so
  it is taken with a front door that routes on the name or not at all.
- `:host <doors> [host|migrate] [public|private]`: Open a run that is **already
  playing**, at one or more doors, under the authority policy named. The port is bound
  before anything is written, so one the run cannot have leaves it solo; then the
  session's port is created, attached and started, unless the run's bots already opened
  one; the world latches as shared (D-14) and the barrier takes ownership of this
  instance's crossings from that tick; last the port serves the listener, and a router
  it names publishes the game's door, listed as the word says
  ([Multiplayer §5.6](multi-player.md#56-relay-doors-and-the-router)). A successor
  serves it beside the port its session reaches it at, or takes that port when the
  address names it, and hosts from then on. A run that hosts already, or is in any other
  session it joined, refuses it by its
  [session role](multi-player.md#1-vocabulary-and-boundaries).
- `-place <slot|new>`: With `-join`, the place the join comes back to in its session:
  the slot of one this user left there, or `new`, a new identity's, which gives up each
  place kept there. Unnamed, the first that waits; the start gate asks where several do,
  or where one was kept at another host, which the door dialed here is shown only once
  its slot is named.
- `:join <target>`: The targets `-join` takes. Dials while this run plays on and
  replaces the run only once the host has admitted it, so a refusal leaves the game as
  it was. The next run is built from the live seats, play settings and journal; the dial
  carries only its handshake and resolved scenario. A run that hosts, or is in a joined
  session that still has others in it, refuses it by its session role.
- `:leave`: Takes a host or a guest out of its session into one of its own, as the same
  participant under the next term, the world as it stands
  ([Multiplayer §5.5](multi-player.md#55-leaving-a-session)). The command only asks: the
  run's loop serves it outside the world lock, since closing the port it leaves waits
  for handshakes that take that lock, and refuses a dial at the old door meanwhile. Its
  bots leave first, their places kept as Wraiths in the session left, and are seated
  again once that door is shut. A solo run, one whose session holds only its own bots,
  and a server refuse it by its session role.
- `:lan [on|off]`: Sets whether the run announces the session it hosts to its local
  network, and alone reports the sessions found there: a beacon and a probe on one UDP
  socket, open only while the run announces or looks
  ([Multiplayer §5.7](multi-player.md#57-games-on-the-local-network)).
- `:session`: One line: hosting or joined, by the role held now, and the address (a
  successor hosts at the one it declared until `:host` names one), participant identity,
  cursor slot, peer links, tick, map latch, authority policy, spectators fed and the
  player domain where the host shows it; then the authority summary, the reachable
  chain, every relay door the chain names and whether this instance listens; then, with
  a peer linked, the slowest link and the cadence's operating point. A spectator's names
  the session watched, its tick, its player count and the slot followed, and says when
  it looks in that player's domain.

Every address a flag or command takes is one grammar, `network.ParseEndpoint`:
`[tcp://|vif://|vifs://]host:port[/name]`, the name routing to one of several
sessions on an address and `vifs://` dialing it over TLS, or a `ws(s)://` route a browser joins by, whose last path segment is
the name. The host is an IP address, a name in any script or none (`namesHost`). Text
that does not print is no address, nor is a WebSocket link with userinfo or a
fragment, typed or answered by a site. An `http(s)://` URL names a site instead:
`siteapi.RequestSession` posts to its `/vif/api/sessions` and the returned link is
what `-join` or `:join` dials, pinned to the fingerprint that came with it
(`network.DoorPin`), so a restart or rejoin follows that session, to that door, rather
than creating another. A link
naming a session whose route does not answer, a `vif://` link in a browser or one
typed onto another route's port, is looked up by its name in `GET /vif/api/sessions`
of the site that issued it (the link's own origin, then its host's `https`:
`siteapi.ListedLinks`, which a dial asks as its `Config.Listed`), and the
routes listed for this build are dialed. A route's own refusal stands, and the
failure of the route dialed stands beside the word of a site that answers but does
not list the session, since a private routed game is on no list. The scheme picks the transport
and tcp is the default. A host's bound address (`-host`, `-serve`, `:host`) is one
or more **doors**, comma-separated (`network.Doors`), each tcp, plain `ws://host:port`
or `wss://host:port`, one protocol per listener and one session behind them all, so
`:7777,wss://:7778` takes terminals and pages at once; a `wss://` door serves the
certificate `-cert` and `-key` name, or one `-selfsign` makes for the run. `-listen`
and a bound `-relay` are tcp, which participants link to each other over;
`-relay vif://<router>`, `vifs://` under TLS, publishes its door at the router
instead ([Multiplayer §5.6](multi-player.md#56-relay-doors-and-the-router)), and
any other scheme is refused (§7.3).

`-host` and `:host` are one path: the host plays from its first tick and a joiner
takes the roster, then the world it names, as a chunked `MsgStateSnapshot` from
the mid-run gate. Only `-serve`, or a script or bot run's `-host`, holds tick zero
in a lobby until its guests are ready. After a
connected peer leaves, its cursor waits as a Wraith
([Multiplayer §5.4](multi-player.md#54-wraiths)) and the survivor continues; the
listener stays active and the same participant may dial again, which is the
reconnect path and is not a separate mechanism.

`:host` runs inside `App.handleIntent`'s critical section, because the whole
router path does — so `mode.Session`'s methods are the *locked* forms
and `App.BeginHosting` is the wrapper for a caller holding nothing. Getting that
backwards deadlocks the instance at the tick the command lands on.

**The join, in order.** The ordering is D-22 and it is not the obvious one:

1. The acceptor allocates an identity and exchanges offer/reply.
2. The stream becomes a **peer** — so this instance's crossings start reaching it.
3. *Then* the gate takes the correction cadence's keyframe at a tick one playout
   lead past the admission, and sends it in chunks behind the closed roster
   (`MsgStart`). Joins arriving together share one read and pass the gate one at a
   time.
4. The joiner holds the session traffic that arrives meanwhile, installs the
   capture into a staging world, swaps at a tick boundary and confirms with
   `MsgReady`; it then starts its services, hands the held frames to its port, and
   simulates the ticks the transfer cost.
5. The host measures the link from that transfer, refusing one that cannot carry
   the convergence floor (§9), and crosses `EventParticipantJoined` so every
   instance creates the cursor at one agreed tick.

Reading the world before admitting the peer would lose every artifact produced in
between — not in the capture, because the capture predates it; not on the wire,
because the participant was not yet a peer. Nothing would detect that.

The join anchor owns the seed, RNG session, tick rate, the scenario and its digest,
the speed and the D-14 map latch. An offer and a handoff record carry it as bytes the
session layer never reads: the run writes and reads them (`JoinAnchor.Encode`,
`event.ReadJoinAnchor`), and a preview whose anchor does not read is refused as one
misread (`DialJoin`). `configForJoin` runs before `newApp`, so
`initWorld` cannot draw a different seed. The coordinator assigns canonical
participant IDs and roster slots; every instance creates the roster in slot order
and marks only its own cursor human-controlled.

The status bar draws one network badge, chosen by severity: `Migrating`, then `Relay
lost`, then `Host lost`, then `Net: down` or `Net: wait`, otherwise `<players>P` with
this instance's slot when it has one and the round trip to its slowest link (§9); a
spectator's reads `Spectating <slot> of <players>P`, its feed having no round trip to
read. The D-14 latch is not on it: a session run holds the latch from before its first
joiner to after its last one leaves, and a solo run never does, so it is a fact about
the run that `:session` names and the `network.session` card exposes beside state, peer
count and connected state.

## 7. Transport roles and lifecycle

- `RoleNone`: Disabled/no-op.
- `RoleHost`: Listener with `HostAcceptor`: admits the dialing address against a
  per-host budget, asks the dialer to prove its keys and previews the session, then, at
  the dialer's seat, allocates a participant identity and slot, or the place a key takes
  back, and offers the anchor. Each handshake runs on a goroutine of its own, bounded by
  `Config.MaxHandshakes` and an address's share of them; `Config.OnAdmit` then runs the
  mid-run gate, which `Membership.midRunGate` serializes. A dial that only watches runs
  `WatchAcceptor` (`Config.AcceptWatch`) at the same doors and never becomes a peer.
- `RolePeer`: The dialed (or preconnected) stream to the coordinator, or to the holder a
  guest's bot joins through, admitted after the join and start gates. With `AcceptPeer`
  set it also listens, on a port the caller bound or `ListenAddress`, for the
  participants the succession chain sends to it, and runs `AcceptSession` there for a
  join, which the opening frame tells from a peer link and the app admits once this
  participant hosts; `DialPeer` opens a link to one of them. A bind that fails leaves it
  a leaf rather than failing the run.
- `RoleRelay`: A *session* role rather than a transport mode: a participant with others
  behind it — its bots, people who joined at its `-relay` address — which carries their
  raw artifacts up, the authority's artifacts down to them and retains what it forwards
  so it can answer their selective requests. The transport starts it exactly as
  `RolePeer`, because what makes it a relay is what it does with the artifacts, not how
  the stream was established. `network.SessionRole(authoring, behind)` is what the
  protocol reads.

```mermaid
flowchart TD
    Transport["Transport"] --> Listener["accept loop: HostAcceptor, WatchAcceptor, AcceptPeer"]
    Transport --> Dial["coordinator dial, preconnected stream or DialPeer"]
    Listener --> Manager["PeerManager"]
    Dial --> Manager
    Manager --> Peer["read, write and close goroutines"]
```

`network.Listen` binds a `ws://` or `wss://` address as a WebSocket listener and a
TCP one with `net.Listen`. It is exported so a run learns it cannot have the port
before anything depends on it; the run then hands the bound listener to the port as
`Config.PreboundListener`. The WebSocket listener answers upgrades on a TCP port
with `pkg/websocket` and yields each as a stream, so the handshake budget and
per-address admission see a WebSocket joiner as they see a TCP one. What waits at the
door before that, in TLS, in its request or upgraded, is counted from the connection
on: past four times `Config.MaxHandshakes` the door accepts no more until one leaves,
as each does within its request's time, and past `Config.HandshakeShare` it closes the
next from the same address. The request is bounded in time and size, its
body included, and Origin is not checked, since the join handshake is the admission. A
`wss://` listener wraps that port in TLS with
`Config.TLS`, the certificate `-cert` and `-key` name (`network.LoadTLS`: PEM, the
key in the certificate's file when `-key` is not given) or the one `-selfsign` makes
for the run (`network.SelfSignedTLS`: a P-256 key, no authority, the doors' hosts and
this machine's loopback as its names, whose fingerprint `:session` and the log
print), TLS 1.2 or later and HTTP/1.1 alone, and is refused without one. The same
field on a dial is what it trusts where `-ca` names it (`network.TrustTLS`): a PEM file
of the issuers to trust, or `sha256:<hex>` pinning the certificate itself
(`network.PinTLS`), the one form a site's `door_fingerprint` is read in. `-ca` replaces
the system's roots for the whole run: every door it dials over TLS goes by it, one it
joins or spectates, one it comes back to and the router it publishes its own at
(`DoorTunnel.Trust`), so its file holds every authority the run dials, and a fingerprint
serves a run whose doors show the one certificate; given empty, as an unset variable
leaves it, `-ca` is refused. A request of a site over https is no door's dial, and goes
by the system's roots (`pkg/fetch`). With no `-ca`, a dial trusts what the system's roots
vouch for and takes a self-signed door as it is (`dialTLS`): encrypted, naming nobody,
open to a man in the middle until a later handshake binds to the certificate. Such a
door is joined and shown no sign-in: `Config.DoorVerified` asks more, that `-ca` named
the certificate, that the door's own host did over https, or that the roots vouch for it
as the host of the address dialed, an address literal's among them, and it holds for no
stream that `Config.Dial` opened in that address's place. A site's pin is read at the
door it names and no other (`Config.trust`). A dial moved to a link its site lists takes
none in the clear in that door's place or under `-ca`, and carries no sign-in to another
host (`dialListed`). A browser's dial consults neither: its own trust decides, and its
build holds neither, so `TrustTLS` and `PinTLS` return no trust there and `LoadTLS` and
`SelfSignedTLS`, which only a door uses, are unavailable in a browser. A tcp and a `ws`
door stay plaintext whatever either holds. A bind or dial that fails is reported as
what the player can do (`plainNetError`): a port below 1024, a port in use, an
address not of this machine, a name not found, nothing listening, an unreachable
network, no answer, a certificate this machine does not trust; a dial that connects
to something that offers no session says so, and a host's refusal is prefixed as
one. Anything else keeps the system's words. What a far end says for itself reads as
one line of what prints, `PlainLineMax` (512) bytes at most (`PlainLine`): a site's, a
route's or a host's refusal, which its writer cuts the same way, the build a mismatch
quotes, a scenario's name and description, the doors `:session` names, why a feed
ended, and why a handshake failed (`PlainFailure`), since an error quotes a number a
frame holds whole: on a status line as in a run's log and the router's.

`network.Dial` is where a WebSocket route diverges and stops diverging: a `ws://` or
`wss://` target is opened as the page's own WebSocket in a browser, or with
`pkg/websocket` natively, wrapped in a `net.Conn`, and every layer above it —
handshake, admission, fences, snapshot assembly — is the code a TCP client runs. A
WebSocket message is not a frame boundary; `Decode` reassembles the stream exactly
as it does from a socket. A browser link holds at most 1,024 arrived-but-unread
messages and 36 MiB of them, a feed's largest starting point and its tail, and fails
past either, since a page has no backpressure to offer. It writes without a linger,
since each write is already one message. Every admitted stream is keyed by the
coordinator's participant ID rather than accept order. The peer manager enforces the
configured cap and duplicate-ID rejection.

Each peer owns a bounded send queue, exact-frame read loop, encode/flush loop and
close monitor. `Stop` closes its listeners, then ends the handshakes still in flight
and the connections closing after one that failed, then closes the peers, and waits
for all of them. A closing peer still writes what was
queued before the close, for at most a second, so a notice broadcast just before it
arrives; peer close removes it from the manager and emits one poll notification.

### 7.1 Admission

The handshake reads from a socket the far end controls, so it does not run on the
accept goroutine, where one dialer that connected and never wrote would hold every
other join for a whole `ConnectTimeout`. Each accepted connection gets a goroutine,
and `Config.MaxHandshakes` (8) bounds how many may be in flight at once,
`Config.HandshakeShare` (4) of them from one address, as the join budget keys it
(`AddrKey`), so that one address leaves handshakes for the others. Past either a dial
is refused rather than queued, because queueing would put the accept loop back behind
the same read. A refused stream is aborted (`websocket.Conn.Abort`), as is one that
`Stop` or a standing link ends: a WebSocket's own close waits on its far end. A dial
whose handshake failed gives that back and waits for that close, so its far end reads
why, in as many places again, by address alike, and past them is aborted too. A door
whose every dial shows one address, one a router publishes or one that takes a site's
tickets, holds no address to a share, and a stream inside the process takes no
handshake. The budget is released the moment the handshake returns, or its dial says
it is ready and waits for its player (§10): what it bounds is unauthenticated work,
and everything after that point concerns a peer the roster ceiling already bounds. A
handshake that panics ends alone (`door.run`): its connection is closed, the identity
it was assigned goes back, and its stack is logged.

The acceptance a joiner sends back (`network.JoinerReport`) carries its own
terminal-equivalent geometry, the address it listens on for the succession chain,
a bot's holder, whether a bot plays it, and what a participant taking its place
back brings of the game it left (`Record`). It travels with the reply rather than
the dial because only after construction does a joiner know the terminal it got.
The geometry is advisory: only a dedicated host given no `-size` reads it, sizing a
cropping map from the first person that reports one, never a bot seat (see
[Runtime](runtime.md) §1.2). The holder is the one the joiner's way in stands for, or
the join is refused.

### 7.2 Join identity, and who decides it

The same acceptance carries something that is not advisory at all:
`network.PeerIdentity`, what the joiner turned out to be.

The host is the authority over the session, so the host is what refuses: the
joiner reports, and the coordinator decides. A joiner that skipped its own
comparison — an older client, a modified one — is not admitted on its word.

The identity has two halves, because they become knowable at different moments:

- Build half
  - Fields: `protocol`, `simulation`, `capture_schema`, `journal_schema`
  - Checked: by the dialer against the preview, before it constructs a world, and
    against the offer at its seat; and again by the coordinator.
- Session half
  - Fields: `tick_ns`, `seed`, `session`, `scenario_digest`
  - Checked: by the coordinator only. A dialer has no world yet, so it has none of
    these; it adopts the host's tick from the offer as it adopts the seed.

`scenario_digest` is the SHA-256 of the scenario's canonical form and the only
scenario field compared: two roots may install the same scenario under different
names, and the same name may cover an edit. The anchor's `scenario_id` is a lookup
hint and what the log records say. The corpus is player domain and not compared.

`MsgSessionRestart` is the coordinator saying the session is rebuilding on another
scenario. Its payload is the doors the authority reopens, those it opened or the
address it declared for taking the session over, and the offer a participant is given
when it redials names what is being played. The first host's doors stay where each
guest joined, whatever they bind, so a guest redials the address it came in by. A
successor is nowhere its guests joined: a guest dials the host the chain names for it,
as a redial does, at the first door listed. It is
taken only from the participant the term names, because one that could make its peers
tear down and redial on demand could empty a session, and only where the list prints
within a line (`link.PlainLineMax`), since it is dialed and shown. See
[Runtime and concurrency](runtime.md) for the restart itself.

A joiner whose own roots and downloads hold no scenario with that digest asks
the coordinator for one while it prepares, on the preview and before its seat: `MsgScenarioRequest`
names the digest, `MsgScenarioBody` carries the deflated canonical form in
capture-sized chunks. It sits there so the participant is running the session's
scenario before it reports an identity that would otherwise be refused, and before
it holds a place it may never take. One request fits a handshake; a dial that seats
at once makes it between the offer and the reply instead. The coordinator serves
only the digest it is playing, refusing anything else rather than acting as a file
service, and deflates that scenario once for the run.

The received scenario is held in memory for the life of the run, the staging
world a correction resolves against included, and reaches disk only in the
player's downloads when `[session] save_downloads` asks, in a directory named for
its digest that the next join reads instead of asking
([Filesystem layout §2](filesystem-layout.md#2-installed-configuration-tree)). The whole
container is one deflate stream rather than one per file, because the files are
near-identical TOML and a shared window is most of the saving; the container is
length-prefixed rather than delimited, so a file that is truncated, malformed or
deliberately unterminated cannot run into the next one, and the inflate is bounded
at the same ceiling a scenario read from disk is held to. The digest is taken over
what deflate was given, so a receiver verifies exactly what the sender hashed.

`simulation` is `manifest.Fingerprint()`: a hash over the component list and the
system list — names, domains, snapshot obligations, dependencies and order — which
is what actually decides whether two participants converge. Renderers are excluded
deliberately: presentation decides nothing about the simulation, and refusing a
session over it would refuse one for something that could not have caused a
divergence.

The values a peer is measured against are the coordinator's own, derived from the
anchor it offered rather than read again at reply time, so a reset between the offer
and the acceptance cannot turn a valid join into a mismatch or the reverse. A
mismatch names both builds by release and commit (`Build`, never compared), then one
field and both values, each side reading its own build as the one here. It is a
refusal of kind `RefusalIdentity`, which no retry helps: nothing about the peer will
be different a second later.

A dialer configured with no build identity (`Config.Identity`) skips its check,
which is what leaves a harness free to dial a hand-built fixture.

`Coordinator.Admit` runs before `Preview` and `Assign`, and it is the one decision
made about a dialer before it costs the session anything. The expensive part of a
join is not the handshake but what follows it: on a running host the admission
sends a whole world, so a peer that joins and leaves in a loop costs one capture
per connect.
`network.AdmissionLimiter` gives each dialing host `network.AdmitBurst`
admissions per `AdmitWindow`, keyed by address rather than by identity — an
identity is what the attack consumes and is released the moment the connection drops.
A holder's bot seats join on in-process streams (`network.Pipe`), which have no
dialer and spend nothing. A refusal is written back as a `MsgJoinReply` carrying its
reason and what is left of the window (`Refusal.Wait`, read as "retry in 37s"), for
the same reason a mid-succession refusal is: a dialer that can read why it was turned
away backs off, where one that only sees the stream end retries immediately. A
participant's own port budgets peer links by the same rule in a table of its run's
own (`converge.Reach`, `PeerGate.Charge`): a dial is charged as its hello is read,
and a join at the same port spends the join budget alone, so a survivor's walk, a
dial a second, costs its address no join.

The mechanism is `pkg/network`'s `Limiter`, which knows no session: a table of
keys (`BudgetKey`: an address's host, an IPv6 host's /64, or a name), each row
lasting one window from its first admission, so rows end in the order they began
and nothing is swept. An IPv6 /48 fills a sixteenth of the table with rows of its
own and its /64s past that share one; all of IPv6 fills half by the same rule, so
IPv4 hosts and names have the other half. A session's doors bound the table by
`AdmitTracked` and refuse a new host past it: a completed TCP handshake
proves the source address, so a table that wide is many real hosts at once rather
than one forging them. A site's limiter (`NewSiteLimiter`, the router's) ends its
oldest row for the new host instead, since refusing there refuses the site.

### 7.3 Why a byte stream, and not UDP or ICMP

Everything above the dial assumes one reliable, ordered stream per link: deflate
spans messages, and handshakes, chunked captures and crossings rely on arrival
order. UDP would mean rebuilding that stream (acknowledgment, retransmission,
ordering, congestion control, compression per window) as a QUIC in miniature or a
non-stdlib QUIC, to buy loss recovery faster than TCP's retransmit timeout, which
corrections already absorb, and hole punching between NATed peers, which also needs
a rendezvous and, for a browser, WebRTC. For reach it is backwards: restrictive
networks block UDP before TCP, and what nearly all of them pass is TLS on 443, which
the site's WebSocket route serves; a native client needs only a `wss://` dialer.
The one thing UDP carries is finding a game on the local network, a beacon and a
probe that need no stream ([Multiplayer §5.7](multi-player.md#57-games-on-the-local-network)).

ICMP echo can carry bytes, as covert tunnels show, but it is a worse datagram: raw
sockets need root or `CAP_NET_RAW`, which the fleet pod drops and a browser never
has; with no ports, sessions ride echo identifiers that NATs rewrite and expire in
seconds; only a request can be answered, so a client must poll to receive; kernels
reply to echoes themselves, routers rate-limit ICMP, many firewalls drop it or its
payload, and none of it crosses an HTTP proxy. It keeps every UDP cost and adds
polling, for networks deliberately closed to everything else.

## 8. Wire frame and session messages

Every message begins with a fixed 12-byte big-endian header:

```
bytes      width     field
0          1         message type
1          1         flags
2–5        4         sender sequence
6–9        4         latest received sequence/ack
10–11      2         payload length
12+        0–65,535  payload
```

`Encode` completes short writes and `Decode` uses `io.ReadFull` for header and
payload, so a partial stream read never reaches the game. Per-peer send assigns
sequence and ack values at actual write time; broadcast clones a message per peer.
Ack is observational—there is no retransmission policy.

The handshake travels plain. From the join reply on, each direction of a link is a
sequence of segments, each opened by a kind byte: a **deflate run**, its wire length
and frame count as uvarints and then frames deflated at `streamLevel` against
every run before it, or one **raw frame**, whose body the snapshot codec deflated
already (`Traits.Precompressed`: capture, correction and scenario chunks, shard
sets) and which a run would only deflate again. A coordinator that refuses the reply
writes its refusal on that stream, where the joiner reads it. The writer takes the
frames queued within `writeLinger` of a burst's first and flushes the run once,
and before each raw frame; the run's count tells the reader how many frames the
inflater still owes it, so no raw frame is read as deflate. A run is never cut on the
inflater's 32 KiB window, where its last frame would be delivered before the flush
marker is read: a raw frame due there travels in the run. Go's levels 1-6 drop their
history on a flushed block under 128 bytes, which is most bursts; 7 keeps it.

Control messages carry join offer/reply, start/ready gates and disconnect notices
(`MsgDisconnect`, 0x03: the lost link of a participant behind the sender, passed
on by who carries it until the coordinator crosses the departure, [Multiplayer
§5](multi-player.md#5-membership-topology-and-authority-continuity)).
`MsgSessionRoute` (0x05) is the exception to the coordinator speaking first: every
join sends it as one frame before it reads, with the session name it was given or
none. A front door places the connection on it where one address serves several
sessions, the fleet's router among them ([fleet
§9](kubernetes-fleet.md#9-the-session-routes)); the session it reaches refuses a name
that is not its own; and a port that takes peer links too tells a join from one by
it, a peer link opening with `MsgConnect`. Once the dialer is admitted, the door
asks it to prove its keys (`MsgAuthResponse`, 0x31: a nonce, the methods the door
takes and the session's first authority key) and the dialer answers with its proofs
(`MsgAuthRequest`, 0x30), a fresh key for the place it may be given and then the
places it keeps, at most `PlacesKept`, with the pass it holds for that authority key
if any, before anything is assigned ([Multiplayer §5.4](multi-player.md#54-wraiths));
a proof or a pass that fails is refused `RefusalCredential`, a key the session keeps
out `RefusalDropped`, a door that takes no bare key `RefusalSignIn`. A fleet pod's
door names `ticket` in place of `key`: the router between runs this exchange through
itself and puts the ticket it mints in the dial's answer (`AuthRequest.Ticket`), which
the pod verifies under the router's key, spends and checks the proof against
(`TicketGate`); a dial that reaches the pod by another way carries none and is
refused. A door that knows which TLS leaves its dials are shown names them (`leaves`):
a dial shown one of them binds its proofs to it, one shown another stops there, and the
answer says how they were bound and to which (`bound`, `leaf`,
[Auth and session design §3.3](auth-session-design.md#33-the-admission-exchange)). A
door with a passphrase names `scram` in place of `key`: the dial's answer opens the
exchange, bound as its proofs are, a second 0x31 carries the challenge, a second 0x30
the proof and a third 0x31 the door's final, verified before the dial reads on, and
any other frame but a refusal in place of one ends the dial; a pass shown skips the
three ([§3.5](auth-session-design.md#35-passphrase-doors)). The question is asked
rather than sent with the route, so a front door that refuses the route has read all
the dialer sent and its refusal arrives whole, and so the nonce is the door's. 0x06,
which carried claims, is retired. The coordinator then previews the session
(`MsgJoinPreview`, 0x07): the offer a seat would carry, naming nobody, after the
checks a seat makes that allocate nothing (`Coordinator.Preview`); a full session
previews only for a dialer one of whose keys holds a place there, or while a player
who left holds one past a session's one place, which waits for its own player, and
whether that place is taken back or given up is the seat's to settle. On the preview
the dialer checks the build identity, asks for the scenario it lacks, builds and
checks its world, and says it is ready (`MsgJoinPrepared`, 0x08), which opens its
**ready period**, `JoinPressWindow`, and tells the coordinator's player who is
about to join (`Coordinator.Prepared`, a status notice naming the dialer's address),
since nothing stands for the dialer on the map before its seat. It asks for its place
(`MsgJoinSeat`, 0x09) at its player's press, or at once when nobody is to press,
naming which of the places its keys hold it takes, or a new one and what it gives up
(`SeatChoice`), and only then does the coordinator allocate; the handshake goes on as
an offer and a reply. A ready period that runs out ends the handshake with
`RefusalUnpressed`, with nothing to give back, so a dialer that never presses delays
nobody and keeps nobody from the place. The dialer measures the period from its own
readiness, and a press after it dials again and seats at once
([Multiplayer §5](multi-player.md#5-membership-topology-and-authority-continuity)). A
join refused before an identity is allocated — a name that is not this session's, a
dialing host past its admission budget, a session electing a new authority, closing
its lobby, ending, full, its one seat the host's own (`RefusalNoSeat`, for good),
full while a Wraith gives up its place for this dial, a kept place whose link went
quiet or already coming back, one another run of its player's plays under
(`RefusalInUse`, for good), one through a relay whose link has as many on their way
in as it may, or a seat asked for past its ready period — is answered with a
`MsgJoinReply` carrying its kind and reason (`network.Refusal`) rather than by
closing the stream. The dialer acts on the kind, never the wording: one table gives
each kind's retry (`RetryOf`: a seat and a first join retry only a `RetrySoon` kind,
a rejoin anything but `RetryNever`) and the advice its player reads after the reason,
and `cmd/vif` exits 76 (`EX_PROTOCOL`) on any refusal. Every loop that dials again
waits by one rule (`network.Redial`): `network.RedialBackoff`, a second,
twice as long after each refusal since, `redialMost` (16 s) at most, so one
run dials seven times in its first minute and leaves its address's budget to others.
A state that can last, as a lobby does for a dial that only watches, still takes a
refusal a person retries instead (`ErrUnstarted`,
[Multiplayer §5.8](multi-player.md#58-watching-a-session)). A
relayed join's answer (`RelayAdmit`) and a peer link's `MsgAck` carry the same two
fields. Gameplay uses `MsgEvent` for a closed crossing epoch and `MsgStateSync`
for one owner-authored cursor snapshot. Authority travels as
`MsgStateSnapshot`/`MsgStateCorrection` chunks and, in the steady state, as the
`MsgStateManifest`/`MsgStateRequest`/`MsgStateShard` exchange below, with
`MsgStateUnserved` (0x2B) as the answer a retention holder gives to a request it
cannot produce pages for. `MsgAuthorityReport` (0x2C) and `MsgAuthorityHandoff`
(0x2E) carry the succession, each signed by the participant it names as author and
checked against the roster's key for it; a record carries the authority key of every
term and the keep-out list whole, as the offer does (`TermKeys`, `KeepOut`), so a
successor's door verifies every pass the session issued; 0x2D is retired rather
than reused.
`MsgPeerList` (0x20) is the address map, which its term's holder signs under the
authority key of that term and each receiver takes on its way up, where its count is
higher than the last it took. `MsgConnect`/`MsgAck` (0x02/0x04) open a peer link
([Multiplayer](multi-player.md) §5.3) in two round trips: a hello with the dialer's nonce,
a welcome with the acceptor's, the dialer's proof, and the acceptor's verdict, its own
proof or a refusal. Either proof covers both nonces and
both identities under its role's domain, and is checked against the roster's key for its
signer. The port packs the epochs and syncs a link is sent (`Traits.Bundles`) into one
`MsgBundle` (0x19) while they fit a frame and releases each link's when a drain ends and
when the tick closes: raw epochs go up and committed copies down with the sender's own,
a frame or two a link a tick whatever the roster. A frame of any other kind releases the
link's bundle before it, so a link reads its frames in the order they were sent; a
correction chunk travels alone. A guest admitting a participant, its own bot or a dial
at its `-relay` door, asks the coordinator with `MsgRelayJoin` (0x21), on its own link
or up the relays it is behind, for the challenge that dial proves its keys over
(`RelayNonce`), to allocate it, cross its arrival or retire a failed join, and, once
its door is open, to name that door in the chain (`RelayDoor`); all but the
retirement and the door are answered with `MsgRelayAdmit` (0x2F), back down the
links the question's `Path` names. A run publishes its door through the router with
`MsgSessionPublish` (0x32) on the front door, answered with `MsgSessionPublished`
(0x33) on the stream it then holds as its control connection; the router opens a
stream on it for a dial with `MsgTunnelOpen` (0x34), naming the certificates that
dial's route shows, which the run takes with `MsgTunnelAccept` (0x35), the stream's
bytes ride `MsgTunnelData` (0x3A) within the credit `MsgTunnelWindow` (0x3B) grants and it ends with `MsgTunnelClose` (0x3C),
and either end keeps the control connection alive with `MsgTunnelKeep` (0x36);
`MsgTunnelSay` (0x3D) is the router's line for everyone in a host's game
([Multiplayer §5.6](multi-player.md#56-relay-doors-and-the-router)). A dial that only watches
opens with `MsgSessionWatch` (0x37) in the route frame's place, which a door tells
it from a join by; it is admitted and previewed as a join is, asks for no place,
and its seat request is answered by `MsgStart`, after which the stream carries a
feed's records one way and no frames
([Multiplayer §5.8](multi-player.md#58-watching-a-session)). An epoch or a sync is the binary envelope: a flag byte
(committed, leaf), then source, run, term, the authority that holds it, produced tick,
hops, age and frame count, and per frame its event as the registry's index, a flag byte
holding the producer's domain, its sequence as a delta from the frame before, its apply
tick as a delta from the frame before or, for the first, from the produced tick, and its
payload behind its length; counts and ticks are uvarints, the age and the deltas varints,
so an epoch's constants are a byte or two each. The payload is the table-driven
codec's (`event/codec.go` over the field tables of `payload_gen.go`, which the
journal writes too): a presence mask, a bit a field, then each set field in
declaration order, signed integers as zigzag
varints, unsigned as varints, a float64 as its bits, a string or slice behind its
length, a fixed array whole, a nested struct inline. A receiver refuses a body the
encoder could not have written: an event outside the registry, a domain or flag
outside the enum, a count or length past the bytes, a payload with bytes its codec
does not read. Representative complete-frame budgets are pinned by
`TestWireEncodingBudget`. Raw participant input has no code: 0x10 stays
reserved, since a peer sends the resolved D-3 artifact, which is the keystroke only
for a key a scenario captures (`EventInputPressed`).

`MsgLinkProbe` (0x14) and `MsgLinkEcho` (0x15) are the only round trip this
protocol times. Everything else says only what this instance sent and how far
behind the newest tick it has *heard about* it stands, so they are what lets the
correction cadence follow the link rather than a constant. A probe goes to every
link each `ProbeInterval`, which also keeps a live link inside its read
deadline (§10). They are unusual in one way that matters:
**neither ever reaches the game**. `SocketPort` answers a probe from the read
goroutine and swallows an echo there, `MeshPort` does the same inside `Drain`, so
what the measurement describes is the wire rather than how often an instance runs
a tick — and no timing value has to enter the world for the cadence to exist.

```
frame       bytes  layout
probe           4  [Seq:4]
echo           45  the probe's 4 bytes untouched, [InBytes:8][LinkReport:25][Answered:8]
LinkReport     25  [Tick:8][LagTicks:4][Magnitude:4][CursorX:4][CursorY:4][Flags:1]
```

The prober keeps when each of its last 64 probes left (`linkMeter`, `probesInFlight`),
by the sequence they carry, so the round trip is read on the clock that started it,
whatever an echo says, and neither end has to agree with the other about what time it
is. An echo of a sequence not in flight, never sent or answered already, is read for
nothing. `InBytes` is what the answering end has received on this link, which turns two
consecutive echoes into a delivery rate and a backlog — the difference between a fast
link and an idle sender — and `Answered` is the far end's own clock when it read the
probe, which times that rate where the bytes arrived. A backlog is saturation only
once it stands across two echoes: one can land just behind a keyframe larger than
the threshold, which a fast link has drained by the next. A sender pacing to the
link never shows one near the threshold, so the frames it holds waiting are the
other reading (`ObserveHold`), and so is a link standing past the bound it paces
to, where the session's other frames keep it while nothing is owed: held longer
than two probe intervals, one backlog reading's staleness and a lost probe's,
while the round trip stands inflated past its baseline by the queue they wait in,
the link rather than the sender has been deciding the rate. Neither half reads
alone: jitter and another stream's queue inflate a trip as readily, and a cadence
priced on that read its own thin stream as a slow link and thinned it further
([netcode §3.5](netcode-design.md#35-the-divergence-harness)); a sender's own
bound holds frames on a long link that carries them. The `LinkReport`
is the only game state that travels here, and it is opaque to the transport. A host may
publish to that participant sooner because of it, and a guest reads off its tick whether
its relay's loop stands still ([Multiplayer §5.4](multi-player.md#54-wraiths)); a wrong or
stale one costs a correction sent early or a link kept.

A probe arriving during a join handshake is answered by the gate rather than
refused. A host admits a participant before it reads the world for it (D-22), so
the stream is a peer — and therefore probed — while the gate is still reading;
ignoring the probe would score the whole transfer as loss on the link it is
measuring, which is exactly backwards, since the transfer is the busiest that link
will ever be. The gate counts what it reads and the port that takes over counts
from zero, so the joiner's `MsgReady` rebases the host's meter; otherwise the
capture stands as backlog for the whole session.

`MsgStateSnapshot` (0x26) carries one chunk of a shared-world capture. A capture's
size is a function of the world rather than of the format, so it is split, as a
correction (`MsgStateCorrection`) and a scenario body are. The schema JSON first
enters a 10-byte bounded compression envelope:
`[magic:4][version:1][codec:1][plain bytes:4]`, followed by deflate data; a
capture, as a keyframe or a join's, travels in it as sections, a count and then
each part's name, plain and deflated lengths and its own deflate, so a store that
held since the encoder's last capture is sent from the bytes made then and a
receiver bounds each part by the plain size it declares. A store's rows travel in
columns, the entities as deltas and then each field over every row, generated per
component ([netcode §4](netcode-design.md#a-columnar-keyframe-codec)); a delta
correction is one part, its JSON behind a length and its world delta in the same
columns; the manifest's rows and the shards that repair them stay JSON. The
reassembled wire size is capped at `MaxSnapshotBytes`, 4 MiB, and what it expands to at
`MaxSnapshotPlainBytes`, eight times it, or at its frame for a body of one, which
travels plain; each reader takes its own codec alone. The largest map, 500x250, walled
by one picture is a row a cell in four stores: 4.1 MiB plain, and 0.36 MiB on the wire,
or 1.3 MiB where no two of its cells look alike. Walls that block nothing stack in a
cell, so two such pictures take 8.2 MiB and 2.6. Walled a cell at a time in one style
the map is 2.5 MiB and 10 kB, and `wad/scenario/base/td` at its largest, the most a
shipped scenario makes, 1.2 MiB and 29 kB. As the JSON a repair and the world a journal
records carry, one picture's rows are 37 MiB and a map's walled a cell at a time 24; a
repair past the ceiling is answered with the whole world.

What a capture carries beside its rows is held, as it is read, to what one is taken
from: its header's map to one the grid holds, its tick to `SnapshotTickMax`, its
crossing fences to their normal form, one an identity, and its rate to one a run plays at; its streams to the Shared
domain; its status cells to the keys `SharedKey` admits, once each, with the machine's
state inside its count. An index's header, and what a repair carries, are held alike.
Its rows are held as it is staged, before one is written: each names an entity the
Shared allocator issued, once in its store, every float is a number, every field is
inside the range its component's tag gives ([Development
§3](development.md#3-generated-code)), and a data species stands at a program, a
state and a frame this scenario declares (`World.ValidateSharedWorld`). The systems
whose record steers a loop or an index, adaptation, navigation, the wall and the
environment, refuse one no run leaves before they take any of it, as the machine does
one that names a region or a state this scenario lacks.

The wire cap is a sanity bound rather than the defense. A declared length is a claim
by whoever sent the chunk, so reserving for the declared total would let one
37-byte header make a receiver hold the whole ceiling. The reservation is
bounded by `snapshotReserve` and the buffer grows with the bytes that actually
arrive, so what a peer can make a receiver hold is what that peer sends. Each chunk
carries a 37-byte header before its payload:

```
bytes  width  field
0–7        8  the run this capture describes, zero on a join's own stream
8–15       8  the tick this capture describes
16–19      4  chunk index
20–23      4  chunk count
24–27      4  total body length
28         1  1 for a whole world, 0 for a difference or a repair, which name a baseline
29–36      8  the authority term it was made under, zero on a join's own stream
```

`SnapshotAssembly` refuses a skipped predecessor, a frame that changes the
transfer's shape, a body that overruns its declared length and a frame shorter than
the header. Each of those would otherwise reassemble into a world that looks
installed and is not, which is worse than a refused join. The join's form (`Add`)
also refuses anything out of order, because its chunks arrive on one stream nothing
else owns. A correction arrives over a mesh, where the same tick reaches a node by
several paths, so `AddChunk` passes over a chunk it already took, any copy of a body it
already assembled, any older one's, and a transfer already in flight when it started
listening; a newer transfer supersedes a half-assembled one from its own first chunk,
and the whole world of a tick is newer than the difference of it, as either is under a later term. What `AddChunk` admitted is exactly what a relay forwards. A chunk is taken on
a run's way up alone ([Multiplayer
§3.5](multi-player.md#35-command-frames-the-commit-and-pacing)), so the authority
takes none, and only up to the next run and the horizon, `NetworkApplyWindowTicks`
past the newest tick the authority is known to have closed, or past this run's own
clock where that is later: one further on would order ahead of every real transfer
after it. An epoch refused for standing past the apply window is believed of the
authority's clock once another stands within a window of it (`NetworkSystem.Horizon`),
so a run that stopped takes the world that brings it back, whatever it missed, and no
single epoch past that window moves the horizon. With no way up a chunk is read off any link, as a later
host's comes beside its record, and its body is refused off all but the way up as it is
resolved. The gate's `SessionOffer`
names `snapshot_tick` and `snapshot_bytes` before the transfer starts, so a stream
that stops halfway is a failed join rather than a world installed from a prefix.

`MsgStateManifest` (0x28), `MsgStateRequest` (0x29) and `MsgStateShard` (0x2A) are
the selective exchange, and they are the only three messages in this
protocol that form a request/response pair carrying game state. A manifest is a
compact index over the same capture a correction would have carried: the root, the
capture header and the partition, each section's page count where it is more than
one, a power of two up to `SnapshotManifestMaxPages`, refused otherwise as it is
read. A request is a receiver's answer to one: an acknowledgment that the roots
agreed, or the page hashes of every section of its own index under that partition. A
shard set is the repair the second kind provokes, so a repair is one round trip from
its root.

A manifest and a request are one frame each. A shard set is chunked and paced as a
correction body is (`SnapshotCorrectionChunkBytes`), so on a slow link an epoch
behind it waits a few chunks, and it is bounded by the keyframe it stands in for, or
at a relay, which has no whole world to send instead, by the transfer ceiling alone. A
repair wider than that is not a repair: the host answers it with a keyframe, which is
self-sufficient. All use a capture's 10-byte envelope. A
shard set is deflated in it and passes the link raw; a manifest, a request and a
relay's unserved notice carry the plain codec, because they repeat their predecessors
and compress against them on the link's stream. A request names sections the build
indexes, each once and with a hash a page, and each participant behind its sender
once, in the order of their identities and `MaxPlayers` at most; any other is refused as
it is read.

A manifest travels outward one link at a time. A participant with more than one
link forwards the newest one it answered to the participants behind it — but only
once it can itself answer that tick, so a question is never passed to someone whose
neighbor would have to refuse it — and their requests come back to that neighbor,
which serves them from its retention. A relay behind a relay does the same, and
each answer upstream names who it answers for, nested. A manifest is answered on the
way up alone and inside the horizon a correction's chunk is held to, and a copy of one
already asked about, by a second way up, asks nothing; a repair and an unserved notice
are taken from the link a repair was asked of, and a request from a link behind its reader,
`SnapshotCorrectionQueue` waiting a link. A request and a repair are never forwarded:
a relay that does not hold the manifest a request names answers `MsgStateUnserved`
rather than routing the request onward, and the receiver degrades to the whole world
the keyframe cadence is flooding anyway.

Retention is what makes a relayed answer sound. Every instance keeps an index over
each authoritative capture it can *prove* it holds — a whole correction that
re-checked its own integrity hash, or a comparison that reproduced the authority's
root — bounded by `parameter.SnapshotManifestRetention`. A relay therefore never
holds a baseline of its own to serve from. The answer carries the authority's
header, root and section summaries and names the serving participant in `Served`;
a receiver refuses a set whose root is not the one its manifest declared, and then
re-derives that root from the repaired capture. Substitution, truncation and a
self-consistent set from another baseline each fail one of those two checks, by the
mechanism that already catches a corrupt wire.

The same ring is a successor's eligibility evidence, so relaying and succession
share one primitive.

### The authority term and the succession

Every authoritative artifact carries the term it was produced under: the session
offer, the capture header a correction and a keyframe travel in, the manifest, the
request and the shard set. A receiver ignores an artifact from a term it has left
(`network.term_stale`), acts on one from the term it holds, an index, a body or a repair
only where the authority it follows wrote it (`Authority.admitWritten`), and *refuses*
another's, or one from a term it was never handed (`network.term_refused`) — a term is
granted by a handoff record and never adopted from an artifact, so an unheralded higher term is
a split brain to report rather than a fast successor to follow. Where an index or a
request brings one, its link is no way up until a record moves the receiver, which asks
for that record there, once a second, with its own loss notice (`Authority.ask`), if it
would take it off that link; a run with no way up reads an index off any link for that
alone. A correction's body does the same on the link its last chunk came on, and a
repair, which answers a request made under the held term, names no link and moves
nothing.

- `MsgAuthorityReport` (0x2C)
  - Payload: an authority by its term and its host, sender, whether that lost it or
    joined it, the link it follows it through, and whether its arrival in a place it took
    back went with the host before
  - Sent by: every survivor, flooded once: a notice of the authority lost, a membership
    report of the one joined; to the link it hears its host on again, while it stands
    ([Multiplayer §5.1](multi-player.md#51-succession)) or as it goes on with a lost one
- `MsgAuthorityHandoff` (0x2E)
  - Payload: term, authority, predecessor, the roster, the anchor, the succession chain
    without the predecessor, and the newest tick the host retains
  - Sent by: the candidate whose turn came, before it publishes anything

Both are flooded and deduplicated by content rather than by a hop count: a report
says one thing once, kept only of the authority followed and the one lost before it, and
a handoff is adopted once; a survivor forwards a
record only to the links it carries. They wait to be read in a queue where each link
has a share of its own (`maxQueuedAuthorityFrames`). A notice carries no election
input, because the election has none — it carries the *news*, which is load-bearing
on its own: the departure crossing that would have said the authority is gone has
exactly one producer and that producer is what went, so a participant two links away
learns of the loss here or not at all. The host's first act under its term is to
cross that departure itself. A membership report is how the host counts its group: it
resumes once every survivor's has reached it
([Multiplayer](multi-player.md#51-succession) §5.1), and a survivor that follows it
through a relay names that relay, which passes on to it from then on if it is one the
relay carries at all, and on whose link each instance the report reaches takes the
survivor from then on ([Multiplayer
§5](multi-player.md#5-membership-topology-and-authority-continuity)).

There is no vote. `network.SuccessionCandidates` lists the chain's participants in
join order, less the one lost, one away and a bot, and candidate *k* takes the lost
term plus *k* once *k − 1* windows of `parameter.NetworkSuccessionWindow` (5 s on
the wall, since the session stands frozen) passed. Every survivor reads the list
from state it already holds, so no two that read one list claim one term, without a
round trip. A quorum could not supply that here anyway: in a session of two the one
survivor is half the closed roster, so a rule requiring a strict majority elects
nobody. A host's one self-check is retention, because an instance with nothing
retained has no baseline for a delta to name; a receiver's checks are that the record
holds its own players' places, that it names the candidate for that term on a list the
receiver reads for itself, one it does not hold away
([Multiplayer](multi-player.md#51-succession) §5.1), that it replaces the host this
receiver followed, and that it came on the receiver's way up unless its own walk is
open or it has none. A session pinned to its host takes no record at all.
A survivor whose turn passes and to which no record came
continues locally, and says so. A session pins its authority unless its host asked
for `migrate` (`-authority migrate`, `:host <addr> migrate`): the loss is still
flooded, and every survivor continues locally once its redial of the host ends.

The closed roster the succession counts against is read from the *world* rather
than from the offer that admitted this instance: a mid-run joiner is offered the
lobby as it stood when it dialed, so two participants admitted a minute apart hold
two different lists, while the cursor roster is barrier-bound and therefore the same
list everywhere.

The join gate holds the report, the handoff and `MsgPeerList` for replay after the
port takes the stream over, because who is allowed to author is exactly what a
joiner cannot re-derive.
It swallows the correction and selective kinds instead, for the reason it swallows
a correction chunk: they are questions about a world this stream's owner does not
hold yet.

## 9. Poll boundary and receive lead

Socket goroutines never touch `World`, the event queue or component stores.
`SocketPort` keeps a queue for each participant (`inbox`), of the `Inbound`
notifications its links bring in the order they came, and a drain takes one from each
in turn, so a link that floods delays nobody else's frames. A participant may leave
`Config.RecvQueueSize` (4,096) frames of its own waiting, of `inboxBytes` (8 MiB, two of
the largest transfers): one more is counted (`Dropped`) and closes its link, which the
port reports (`ErrPastShare`), since dropping it in silence would leave the two worlds
apart. Its links' connects and disconnects, and the frames a join's gate held and
replays (`Inject`), are in no share and never dropped. `NetworkService` contributes that
port through `NetworkResource`.

The share clears what a live link leaves waiting. A host sends a guest 2 to 4 frames a
tick, and a link may stand still for just under the 5 s that end it, so a run stopped
that long finds some 3,000 at eight times the default pace. On `td` with three guests, a
host or a guest stopped for 4.5 s, the deepest queue was 160 frames at the default pace,
597 at four times it, 751 at a tick of 10 ms and 846 (304 kB) at eight times. A guest
ahead of the host that stopped stands the gap out in one step of its pace, and a
headless bot's drains its link at each tick of it (`drive`); with that drain left out,
its queue reached 3,331 frames and its link was closed for its bytes.

`NetworkSystem` is manifest-registered with a `dual` profile. As a tick opens,
`WireSink.Receive` drains notifications and queues the scheduled local/peer
artifacts due into the tick's body, where they settle after the systems; at tick
close, `Flush` sends the closed production epoch. `Cross` stamps a crossing
with this instance's playout lead and schedules every copy, the producer's
included, for that one apply tick; there is no producer copy published sooner. The
artifacts that decide what the world *is* — roster, run, shared species, the
progression a region gates its spawns on, the defeat that rebuilds the map, the
hold and the rate every clock runs at — are `barrierBound` and also close the
capture fence at production. Each participant's lead follows its own path to the
authority: the worst recent age at which the authority committed its epochs,
stamped on the committed copies, plus a relay tick, held between `NetworkBarrierMinDelayTicks` and `NetworkBarrierMaxDelayTicks`,
with the default `NetworkBarrierDelayTicks` (three 50 ms ticks) until a copy comes
back; the authority's own is one tick. A change is a
journaled `EventPlayoutLead`. The authority commits: it applies a guest's raw
crossing at its stamped tick when on time, at its own next tick when late, at the
next with room past its source's share of a tick, and as void past
`NetworkCommitLateTicks`, and every other instance applies another's
crossings only from the authority's committed copy, taken from its way up
([Multiplayer](multi-player.md) §3.1, §3.5).

An arriving epoch is admitted only inside a forward window. The schedule keeps what
is not yet due, so an apply tick beyond anything this run reaches is not a schedule
but a reservation nothing retires — and `window.admit` takes any tick above a
source's high-water mark, so one frame naming a large one would carry that mark
there and make every ordinary epoch that followed look late, on this instance and
on everything it relays to. The window is therefore checked before the epoch window
rather than after it, and it is `NetworkApplyWindowTicks`: the join catch-up
ceiling, which is the largest gap two participants legitimately hold at once, plus
one convergence floor for a peer running ahead. `NetworkScheduledMax` and
`NetworkScheduledBytes` bound what is held inside that window — a count for many
small artifacts and a byte total for few large ones, the same pair the replay
suffix uses — and each participant has an equal share of both
(`NetworkScheduledPerSource`), so a flooding peer fills its own rather than
everyone's, here as in the port's queue. Those bound what is held, and
`NetworkIngressBytesPerSecond` how fast, read from each link's own count of the bytes
it decoded, whatever became of the frames (`LinkMeasuringPort.Ingress`); none bounds
how much lands on one tick, where sixteen shares aimed together were 4,096 crossings
into an event queue of 2,048, which drops its oldest unread. So a source lands
`NetworkScheduledPerTick` (32) crossings on a tick and the rest on the ticks after,
wherever a tick is chosen: an instance stamps its own so, the commit moves a guest's
past it on, and an instance behind its session applies its overdue copies a share a
tick, oldest first. Every share landing at once is a quarter of the queue
(`EventQueueSize / (4 * MaxPlayers)`), the rest left to the tick's own events and to
what the crossings' handlers push, and a fight's most from one source on one tick was
19 (netcode design §3.5's harness). A larger queue would hold such a tick and still
run it whole, and a schedule under the queue's size would bound what a source holds
across its lead instead of what it lands at once. Both refusals are counted
separately from a decode failure (`network.artifacts_refused_tick`,
`network.artifacts_schedule_full`), because a frame this instance read and refused is
a different diagnosis from one it could not read. What a source holds in the
schedule, and its load a tick, are counted only for an epoch not taken already: one
sent again against a full schedule costs 0.2 µs, and 6.3 µs where the counting comes
first.

The barrier is engaged for the life of a session run rather than while a peer is
attached: the tick an artifact applies at is what a replay or a mid-run catch-up
has to reach, and a reproduction holds no link. A journaled crossing is already
stamped past the lead, so a replay republishes it directly; the crossings the
simulation re-derives take the lead as the recorded run took it.
`ActivateSession` closes the lobby-to-first-tick input window before the main loop
reads terminal events. The game clock is frozen before FSM deadlines are created
and released only after the common start gate, so the host's lobby wait cannot age
shared timers before a later-created joiner reaches tick one.

An instance sends only to the peers it is linked to, and knows each link as up,
down or beside. A guest sends its own raw epochs and those of the participants
behind it up its one link — the authority, else the relay it joined through or
adopted (`NetworkResource.Relay`) — and a guest with no such link and the
authority alive offers each tick's on one of the links not behind it in turn, following
the one the newest of those epochs to come back committed went out on, which is where it
is heard, and leaving it where its own raw epochs come round to it, as between runs that
each follow the next; with the authority lost it holds them for the handoff to
resend. The authority sends a committed copy down every link, the producer's
included, which reads it for its age: a producer with nobody behind it (`Leaf`) gets
its epoch's copy without the frames it holds and its sync's not at all. Each node
passes a copy it has not seen down to the links behind it
(`InboundConnect.Served` marks a served join behind a node from its admission, raw
traffic marks the rest); the per-source epoch and sequence windows stop a copy
arriving twice (`NetworkRelayHopLimit` is only the backstop for a bug in it).
Because every frame names the absolute tick it applies at, a relayed artifact
still lands on the same tick everywhere. A roster change travels the same way,
produced only by the coordinator so it has one apply tick.

`MsgStateSync` periodically copies the D-13 owner-authored cursor set but its
presentation, is written at the tick the authority committed it to, and only when
the payload's entity and roster slot agree, its sequence is newer than that slot's
last and each value lies in the range its owner's systems produce (D-13). It waits for
that tick only where the slot's cursor is its source's or nobody's, or its source's
arrival there is scheduled, inside the apply window and `NetworkStatesPerSlot` a slot:
all read, at a relay as at the authority, before it counts as the slot's newest, so no
other's holds the owner's back.

Disconnect drains through the same poll boundary and raises a local alert on the
status bar. While the coordinator remains reachable, its roster crossing turns only
the cursors of that participant and the bots it held into Wraiths, or despawns them
for a dismissal ([Multiplayer §5.4](multi-player.md#54-wraiths)), releases those
slots' sync sequences, and leaves both the barrier and the map latch in place: the
barrier and the bounds are properties of the run, so a stretch with no peer attached
still stamps its crossings by the lead it last adopted, which the authority goes on
reading, and still keeps the bounds every participant adopted. A departure is itself
a crossing and lands at that lead rather than where the lost link was observed, and
only then is its identity settled, kept for its Wraith or returned to the pool for
good, so a dial in between is assigned another, not one the departure would
disconnect.

Parity is proved by the correction exchange alone: every manifest compares the
whole Shared surface section by section, and a repair names the sections it moved
in `snapshot.repair_sections` and, at debug, the rows. A guest is *expected* to
disagree between corrections under an authoritative host, so a disagreement is a
repair, not a verdict. A guest that loses the authority runs the succession (§8);
one that reaches no candidate goes on from the last authoritative state, a
person's run in a session of its own and any other as a local fork that keeps
`Host lost` visible, or `Relay lost`.

The host publishes its world as a whole capture and a delta against the last whole
one in between, chunked under `MsgStateCorrection` and reassembled once per node,
each chunk taken where §8 says. A node passes the chunks it admitted down
to the links behind it, as it does committed epochs, so the authority reaches a
participant the host is not linked to directly. A guest queues what arrives and
installs the newest that resolves between two ticks, into a staging world built once
and re-used; the `snapshot.correction` group carries what it cost and how far its
prediction had drifted. Measured at the storm high water
(`TestCostAtTheStormHighWater`), the schema's 25 KiB delta and 352 KiB keyframe
compress to about 3.0 KiB and 4.1 KiB. With one keyframe in ten that is about 15.6
KiB/s at the 5 Hz nominal cadence; full compressed keyframes would be about 20.4
KiB/s.

**The cadence is chosen, not fixed.** `SnapshotCorrectionTicks` and
`SnapshotKeyframeCorrections` are the *nominal* operating point; what a peer
actually receives comes from a bounded controller fed by that link's round trip,
its variation and the rate bytes are arriving at (D-24). Under pressure the
keyframe interval stretches before the cadence slows, because a keyframe costs
several times a delta and stretching it spends recovery time rather than
freshness. The session publishes on one timeline with one baseline — the base
cadence is the fastest peer's and the keyframe period the longest any peer
planned, capped by the floor — so a correction is still computed once and is still
exact; what is per peer is which corrections a peer is sent. A keyframe goes to
every peer whatever its cadence, since a guest that missed one refuses every delta
that follows it — unless its link could not deliver one within
`SnapshotKeyframeDrain`, which meets the floor with proofs and takes a whole world
on request instead. A link still delivering an earlier body is owed what comes
next rather than sent it, and takes it once it drains.

Both are bounded by `SnapshotFloorKeyframeTicks`, the convergence floor: the most
ticks a participant may go without a whole authoritative world. Adaptation may
never cross it. A link that cannot carry one whole world per floor window is
refused at admission — measured from the join's own transfer, which is the only
rate available before a probe has completed a round trip — and reported as an
unrecoverable operating condition mid-session, on the host from its estimate and
on the guest from `snapshot.cadence_keyframe_age_ticks`, which is how long since one
was installed or proved there.

Beside them the authority surface says who is publishing at all. `network.authority`
groups the term this instance holds, the participant it believes is authoring, how many
handoffs it has adopted and what their records cost, how many artifacts the term gate
ignored or refused, how many participants it evicted and how many it shed to keep its
own tick, and the run-level facts: `network.fork`, set when this instance is a local
continuation rather than part of a session; `network.host_lost`, raised when a guest
loses its link to the authority or a succession ends as a fork, which draws `Host lost`
unless `Migrating` stands over it; both clear once a handoff is adopted or the run
opens a session of its own, and the second as the lost authority's word ends a walk;
`network.relay_lost`, which draws `Relay lost` over it
while a run has no path to its authority, its relay gone, and has heard nothing of its
host; and `network.migrating`, which draws `Migrating` over it while a succession is
open in a session that migrates and for `NetworkMigrationBadgeTicks` after a handoff is
adopted — carrying `network.rejoin_attempts` beside it while a survivor with no link is
walking the succession list. `:session` prints the term, the authority when it is
somebody else, the handoff count once there has been one, the fork state, how many
succession candidates the chain holds, whether this one is listening, and, for a run
off its host, what it waits on or lost, as its status line says it.

Reachability has a surface of its own: `network.listening` says this instance bound
a port for the session to dial back, `network.chain` how many candidates it holds,
and `network.barrier_delay_ticks` the lead this instance stamps its own crossings
with. See [Multiplayer](multi-player.md) §3.5 and §5.3.

The relay's own surface is `snapshot.relay`: how many authoritative records this
instance is holding for a neighbor to ask about, how many repairs it answered from
them, how many requests it had to refuse, and the bytes it forwarded and served.
Those bytes are priced into *this* participant's link plan, never the authority's.

Four measurements reach the status bar, as one badge rather than four items.
`network.link_rtt_ms` is the round trip to the worst peer, which the badge always
draws and colors by `StatusNetLatencyWarn`/`Bad`: it is the number a player
already reads in every other networked game, and the one they can act on without
knowing what a cadence is. `network.stale` is pacing's own verdict (multi-player
§3.5), read off the window and band that pace this instance rather than a
threshold of the badge's: its last decision stepped, or the latest authority epoch
landed late beyond `NetworkPaceBandTicks`, so either committed crossings reach it
late or its lead is growing; the badge names it `desync` with
`network.pace_late_ticks`, since a gap measured in ticks is not the delay the round
trip already states. `network.lag_ticks`, how far behind the newest peer tick this
instance stands, is the margin pacing holds on a jittery link and qualifies
nothing. `network.link_loss_pct` is the share of probes sent
while no echo had come back for `ProbeLostAfter`, named past
`StatusNetLossWarnPct`. And the `snapshot.cadence` group is the operating point,
of which the bar draws only which of two conditions holds — `cadence_constrained`,
which is the design working, drawn as `slow`, or `cadence_floor_breached`, which
is not, drawn as `slow!`. The rest — jitter, the cadence itself, the keyframe
interval, the byte rates — is a diagnostic panel rather than a glance, and
`:session` and the status snapshot are where they can be read against each other.

Loss that happens outside the barrier is published rather than swallowed, because
either direction would otherwise desynchronize silently:
`network.transport_lost_in` counts the frames past a participant's share of the inbound
queue, each of which closed its link, and `network.transport_lost_out` the outbound
frames a peer's bounded send queue refused. A new loss is logged once as well as
counted.

## 10. Timeouts, limits and security

`network.Config` applies connection, read and write deadlines, read/write buffer
sizes, bounded send/receive queues, peer cap, handshake budget and optional TLS.
Every frame a stream carries after the offer, in a lobby, a join transfer or a
session, is read within `network.LinkDeadAfter` (5 s). The far end answers
each `ProbeInterval` (200 ms) probe on receipt, off its tick, so a live link,
paused or stalled, never comes near it, though a run that drains nothing closes a link
that leaves its share waiting (§9); a stream that silent (a dropped network, an
expired NAT mapping, a sleeping machine, a frozen tab) closes through the normal
disconnect path, which starts its departure or a succession. Clean EOF is observed
immediately. A person behind a relay that left, whose link nobody sees go, departs
once the authority has had no news of it for `NetworkSilenceWindow` (15 s, [Multiplayer
§5.4](multi-player.md#54-wraiths)).

The one wait in a handshake a person paces is a join's ready period,
`network.JoinPressWindow` (30 s, a person's reading of the gate, under
the minute an edge keeps an idle stream): the coordinator keeps a prepared dialer's
stream that long for its seat and holds nothing else for it but one of its
`Config.MaxPrepared` (16) places, shared by address as its handshakes are, and,
behind a router, a connection of `-route-max`. A dial with no place left to wait in is
refused `RefusalUnpressed`, as one its period ran out on is, and dials again at its
press. Every other handshake read is bounded by `ConnectTimeout`.

What the operator surface does not cover:

- `-join` dials one address, and beyond it a participant opens only a link to
  the first candidate (multi-player.md §5.3), so the links a shipped binary
  builds are a star and a successor chain even though the relay makes any graph
  work. Per-peer correction cadence follows the same shape: it is a property of a
  direct link, and a participant reached by relay rides its neighbor's schedule
  for *corrections* while being answered by that neighbor's retention for
  *repairs*. It is also what the succession rule is shaped around: a star's leaves
  reach nobody but the candidates once its center goes, so who hosts has to be a
  function of the chain rather than of a vote;
- live pause/speed/step are refused, because a suspended participant has no way
  back into the running session; a coordinator whose only links are its own bot
  seats may still pause;
- no lag compensation;
- plaintext peers over tcp and `ws`; a participant key proves a place, never a
  person, so an open door admits whoever dials it, and a `wss://` door's
  certificate names the host to a browser, not the player to the host. A
  self-signed door encrypts and names nobody: a native join takes it as it is, showing
  it no sign-in, open to a man in the middle unless `-ca` pins it or a passphrase
  bound to that certificate authenticates both ends
  ([Auth and session design §3.5](auth-session-design.md#35-passphrase-doors));
- host loss hands the term down the succession list (§8), and every survivor
  that reaches no candidate, or every survivor when the session pinned its
  authority, goes on apart: a person's run in a session of its own, keeping every
  place where the session migrates and where it does not its bots' and those of
  the people it relayed, who follow it there,
  a script or bot as an explicit independent local fork. Losing the host in
  turn runs the next succession among those still linked. Partition merging is
  not built, and refusing to merge is what happens instead: a fork that meets a
  higher term refuses it and reports it;
- the succession's reports and handoff records are signed and a peer link is
  proved both ways (§8), so a stranger takes no term, but a participant
  admitted to the session is trusted within it: a peer's artifact applies only as
  a type its producer sends, tagged as sent, from one who may author it
  and naming what that producer names (`crossingRules`, `event.Crosses`), and nothing
  bounds a hostile member who lies about what it saw within that;
- no cross-version compatibility negotiation: the coordinator refuses a joiner
  whose build or session identity (§7.2) is not an exact match;
- sequence/ack fields detect ordering but do not retransmit, and a frame refused
  by a full send queue is counted, not resent.

## 11. Verification and manual run

`TestTwoLiveParticipantsConvergeOnCorrections` proves two independent drivers over
the in-process mesh; `TestTwoLiveParticipantsConvergeOverTCP` repeats the paired
boundaries over `127.0.0.1` (longer under `VIF_SOAK=full`), uses the production
startup gates, and checks disconnect continuation while the listener stays up.
`TestChainRelayReachesANonAdjacentParticipant` and
`TestMeshPropagatesEveryParticipantToEveryOther` cover relayed propagation,
`TestDepartureReachesTheWholeMesh` its membership half, and
`TestThreeParticipantLobbyClosesOnOneRoster` the socket handshake for a lobby
larger than a pair. `TestActivatedSessionDefersCrossingBeforeFirstTick` covers
input immediately after the lobby gate.
`TestCorrectionMagnitudeIsMeasuredNotAsserted` pins that a correction's size is
published and is not a state a session is stuck in;
`TestTheComparedSurfaceDropsWhatOneInstanceAloneMoves` keeps per-instance counts
out of the compared surface. Framing has focused tests in `pkg/network`, timeout and
mismatch in `pkg/network/session`, and encoding budgets in `internal/event`.
`TestCoordinatorLossRaisesLocalStatus` pins the guest's own warning once its host
link is gone and no correction can arrive.

The adaptive cadence splits its verification in three, because the three questions
are different. `pkg/linkpace` holds the arithmetic and is tested on an explicit
clock the caller carries: the estimator's three claims, the controller's
degradation order and hysteresis, and — swept and then fuzzed — that no plan
leaves its declared bounds or the convergence floor. `pkg/network` covers the
round trip itself, including that a probe and its echo are answered inside the
transport and never reach a game-side drain, and `pkg/network/session` that probes keep
a quiet link alive. `internal/app` covers the
composition over a deterministically shaped in-process link:
`TestAHealthyLinkKeepsTheNominalPointAndHidesItsTiming` (no link measurement
reaches the compared surface), `TestTheRoundTripIsMeasuredEndToEnd`,
`TestAConstrainedLinkSlowsTheCadenceAndPublishesIt` (with bounded correction
magnitude), `TestASlowPeerDoesNotSlowAFastOne`,
`TestTheFloorBoundsEveryScheduleAShapedLinkProduces`,
`TestAGuestRecoversAtTheFloorAfterTheLinkComesBack` and
`TestAJoinIsRefusedWhenTheLinkCannotCarryTheFloor`.

The in-process shape models when a frame becomes visible, whether it arrives, and
how many bytes a tick will pass — deterministically, with no clock. It does not
model a kernel queue, a retransmit or a send buffer that fills, which is where a
cadence chosen from a delivery-rate estimate is most likely to be wrong. So the
same claims are taken once over a real socket the kernel is shaping:
`TestStagedLinkShapingKeepsCorrectionsBoundedAndRecovers` walks four `tc netem`
stages — latency, jitter, loss, bandwidth — and requires bounded magnitude through
all of them and recovery when the qdisc is removed. It is opt-in behind
`VIF_NETEM=1` and needs root, because a qdisc on `lo` shapes every loopback flow
on the machine.

The authority term and the succession have their own set, and it is split the same
way for the same reason. The list is a function of the roster, the participant lost
and the chain, so `TestSuccessionReadsTheChain`, `TestEachCandidateTakesItsOwnTerm`
and `TestAPinnedAuthorityDoesNotMove` take it apart directly, and the walk —
`TestTheWalkWaitsOnARedial`, `TestTheWalkDialsEachCandidateInTurn`,
`TestTheWalkGoesDownTheList`, `TestASurvivorCarriesOnlyWhomItRelaysFor` and
`TestACutOffParticipantGoesOnAlone` — runs on the converge fixture. The whole
handoff is driven over the in-process mesh, where a topology that is not a star can
be expressed — `TestTheFirstGuestSucceedsAHostThatLeaves`,
`TestSuccessionElectsOneParticipantOnEverySurvivor`,
`TestSuccessionSkipsALeaf`,
`TestSuccessionSurvivesLosingTheAuthorityAndThenTheSuccessor`,
`TestAGuestNoCandidateReachesForks`,
`TestMembershipIsByteIdenticalAcrossAHandoff`,
`TestTheFirstCorrectionAfterAHandoffIsHashOnly` and
`TestMeshParityAcrossAHandoff`. The wire gate and the refusals are
`TestTheTermGateRefusesWhatNobodyHandedThisInstance` and
`TestASurvivorFollowsOneRecordPerLoss`; the admission half is
`TestAJoinerDialingMidHandoffIsRefused`, and the redial
`TestAGuestWhoseLinkDroppedRedialsItsPlace`, over a real socket.

The relay role's are `TestARelayedParticipantKeepsTheSelectiveStream`,
`TestARelayedAnswerProvesTheAuthoritysRoot`, `TestARelayThatDroppedTheManifestSaysSo`
and `TestARelayWithNoRetentionLeavesTheSessionOnWholeBodies`.

The mid-run join has its own set. `TestSoloRunBecomesAHostAndAdmitsAParticipantMidRun`
runs the whole thing over a socket — a solo run opens a port hundreds of ticks in,
a joiner installs the world it is sent, closes the tick gap the transfer opened and
takes its cursor from the arrival crossing — with the host ticking throughout, so
the gap is real rather than arranged away. `TestAReconnectIsTheSameJoin` runs it
twice against one host with a disconnect between.
`TestHostCommandRunsUnderTheWorldLock` types `:host` through the intent pipeline,
which is the only path that runs it where the runtime does, and is the regression
for the deadlock a direct call cannot see. `TestSnapshotChunksRoundTrip` and
`TestSnapshotAssemblyRefusesAConfusedTransfer` cover the chunk framing in
`pkg/network`.

```bash
# terminal 1
./bin/vif -d -host 127.0.0.1:7777

# terminal 2
./bin/vif -join 127.0.0.1:7777
```

Both sides should show `2P` with their own slot and a green round trip, display two
cursors and agree on shared actors, scoring and progression while both participants
move/type/fire; a healthy run never qualifies the badge with `desync` or `loss`. Give
the two terminals different sizes and resize one mid-run: the map must not move and
neither side may fall behind. The host's `:new` resets both rosters and a guest's is
refused. Quit the guest; the host must show a participant-disconnected message and
continue at `Net: down`. Quit the host; under `-authority migrate` a guest that takes
over (`:takeover on` before it joined, or `-listen`) shows `Migrating`, takes the term
and keeps the host's cursor as a Wraith for its wait, and under the default `-authority
host` it says its host connection was lost and plays on in a session of its own —
`:session` reads `Session of its own, no door open` under the same participant and the
next term, the host's cursor is gone and no network badge shows. Restarting the host
and rejoining with `:join` is a *new* session, not a merge. `-players <n>` caps the
roster a host admits, `-host` or a later `:host` alike, and so does the scenario's
`max_players`; unset, both are `MaxPlayers`. Bind the host to `:7777` for a LAN, where
`:lan on` lets players find it with no address typed. Internet routing uses the same
TCP path: a tcp door is plaintext and admits any key, so it is for trusted peers, and a
`wss://` door with `-passphrase` authenticates both ends ([Auth and session design
§3.5](auth-session-design.md#35-passphrase-doors)).

Use an unmodified loadout when checking for duplicated presentation. `:god` is an
intentional stress mode: it sets the invoking cursor's energy to 100 billion,
grants every weapon kind, and the default auto-fire then drives the weapons'
tracers, specials and every ready weapon about four times per second. Those
entities and effects are the invoking peer's Player domain; they are deliberately
visible there and are not evidence that a correction copied another participant's
visual world.

To open a session on a run already in progress, type `:host :7777` instead of
passing the flag; the guest dials it the same way. `:session` on either side
reports what it is part of.

For a repeatable no-terminal run, combine the flags with the paired authored scripts
in `script/sparring-host.toml` and `script/sparring-guest.toml`, which also play
each other headless. Their manual clocks are wall-paced after the ready gate so
socket delivery observes the same tick cadence as play mode. A mid-run pair starts
the host half without `-host` and gives its script a `command` action
`:host <addr>`: it runs flat out until then, opens hosting, and is wall-paced from
that point — pacing is a property of the run rather than of the flags, so a script
that opens a session starts keeping step with its peer the moment it has one. See
[Development](development.md) for the exact commands and script schema.

## 12. The supervised run's endpoint

`-probe <address>` binds `internal/probe`, a stdlib HTTP server carrying two paths.
It exists because a dedicated host has no screen: what a person reads from a status
bar an orchestrator has to read over a socket, and the periodic session summary is
inside a process nothing can reach.

- `/health`
  - Code: 200 while the run is live; 503 when the scheduler is running, unpaused, and
    the tick has not moved in `parameter.ProbeStallInterval`
  - Body: plain text: `live`, `ready` and a `reason` when either is false on one line,
    then a `key=value` line each, in key order, for `address`, `bots` (how many of the
    guests are bots), `build` (this binary, as a refusal of another build names it),
    `capacity`, `clock`, `expires_in` when a countdown is running, `guests`, `map`
    (`WxH`, from the first tick on), `phase` and `tick`
- `/metrics`
  - Code: always 200
  - Body: the status registry in the Prometheus text format

There is one health path rather than a liveness one and a readiness one. An
allocated session is one pod behind one endpoint the router hands out directly,
so routing is the router's decision, and admission is the application's own — a
dial to a session that cannot take it is refused by the handshake, not by a load
balancer. So the code answers one question, "should this process still be
running", and readiness is a body field. It is a different question with a
different audience: a full or draining session is not broken, and answering it
with a failure code would say that it was. `ready` is the whole answer, liveness included, because it is read
rather than inferred from a code. The reasons are ordered by which outranks which —
not live, then ending, then closing, then at capacity — so a draining session never
reads as merely full.

Liveness is sampled across reads rather than measured inside one, because a probe
cannot wait for a tick. Each read compares against the last, and a pause resets the
window rather than accumulating under it: pause is an operator state, not a fault.
The `clock` field reports what it found — `running`, `paused`, `stopped` or
`stalled` — whatever the verdict, because a lobby that has not started is worth
seeing and is not a fault to explain.

The server binds before the lobby wait, so a run that is starting answers rather
than refusing connections for the whole window in which it is starting.

`/metrics` renames registry keys onto the Prometheus grammar — `vif_` plus the key
with every character outside `[A-Za-z0-9_]` replaced by an underscore — and reports
every value as a gauge, because the counters among them are monotone only within a
run and a reset re-bases them. String cells are omitted: they are states whose
natural exposition is a label set this does not model. Nothing is instrumented for
it; it is a rendering of `internal/status`, unchanged — and the same registry is
written into the log on a tick cadence, a group as it moves, which is what makes a
log stream a metric stream ([Logging](logging-and-diagnostics.md) §6). See [Runtime](runtime.md) §1.2 for the flags and the phases.

## 13. Adding a service

- Give it a stable unique name and declare only real dependencies.
- Keep `Init` goroutine-free and make `Stop` safe after partial initialization.
- Do not expose a concrete I/O implementation when a narrow resource interface
  suffices.
- Ensure service callbacks never mutate the ECS directly; drain at a controlled
  world-owned boundary.
- Bound all channels/queues and define overflow/backpressure policy.
- Roll back subprocesses, terminal modes, files, listeners, and goroutines on
  every error path.
- Add lifecycle tests for Init failure, Start failure, duplicate Stop, and
  shutdown with blocked I/O.

## 14. Source map

- Service contract/hub: `internal/service/interface.go`, `hub.go`
- Mode-to-service policy: `internal/app/internal/config`, `internal/app/app.go`
- File adapter: `internal/service/adapter_file.go`
- Terminal adapter: `internal/service/adapter_terminal.go`
- Content/audio adapters: `internal/service/adapter_content.go`, `adapter_audio.go`
- Network adapter: `internal/service/adapter_network.go`
- Link layer (framing, transport, port, probe, mesh, chunking, addresses): `pkg/network`
- Finding sessions on the local network: `pkg/network/discovery.go`;
  `internal/app/internal/membership/nearby.go`
- Session layer (handshakes, kinds, authority term and chain, identity, admission, its
  constants): `pkg/network/session`
- A site's client (a session requested, a link's other routes, accounts):
  `internal/siteapi`; `internal/app/internal/membership/site.go`
- WebSocket transport: `pkg/websocket`, `pkg/network/websocket_other.go`,
  `websocket_wasm.go`; the router's route in `tool/vif-router/ws_proxy.go`
- Tick-owned ECS wire bridge: `internal/system/network.go`, and by what each keeps
  `network_barrier.go` (the schedule, windows, fences and replay suffix),
  `network_relay.go` (the way to the authority, and who is behind), `network_sync.go`
  (owner syncs), `network_pace.go` (pacing and the lead), `network_run.go` (what passes
  between two runs), `network_roster.go` (arrivals, departures and Wraiths),
  `network_rules.go` (who may author a crossing) and `network_station.go` (what each
  reads of the world, and the status cells)
- Authority, succession, reach and corrections: `internal/converge`
- Startup session assembly: `internal/app/internal/membership/lobby.go`, `dial.go`;
  `internal/app/membership.go`, `app.go`, `loop.go`, `network_socket.go`,
  `network_wasm.go`
- Session commands, mid-run gate and a joiner's install:
  `internal/app/internal/membership/control.go`, `host.go`, `leave.go`, `midrun.go`,
  `join.go`
- An audience's feed, its hub and a viewer's port, the watch dial, a host's audience and
  a viewer's run, the router's: `pkg/network/feed.go`; `pkg/network/session/session.go`
  (`WatchAcceptor`, `ServeWatch`); `internal/app/internal/membership/watch.go`;
  `tool/vif-router/audience.go`
- Supervised run's endpoint: `internal/probe`, `internal/app/probe.go`
