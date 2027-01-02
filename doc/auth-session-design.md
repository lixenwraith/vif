# Authentication and session design

Who a vif player is, what admits a dial to a session, how a participant comes back
after a dropped link, a crash or a reboot without authenticating again, and how a
host and its participants prove themselves to each other. §0 is the decisions, each
with the alternative it passed over; §1 the words; §2 what every surface checks; §3
the mechanisms, as built; §4 what they ask of the router and the deployment; §5 the
requirements and the threats each part meets; §6 and §7 what `lixenwraith/auth`,
`lixenwraith/logwisp` and `lixenwraith/chess` give and what vif takes; §8 the
router's budget for ten thousand routed players; §9 what remains, each item in
[the todo list](todo.md); §10 the files. The reference documents state the same
mechanisms where they are used ([Multiplayer](multi-player.md) §5.4,
[Services and networking](services-and-networking.md) §7,
[The session fleet](kubernetes-fleet.md) §4 and §9,
[Deploying the session fleet](kube-docker-deploy.md) §12); the identity service's
own design is in [its repository](https://github.com/lixenwraith/identity).

## 0. Decisions

- **D1. An identity made at start, a place kept past the run.** A run makes an
  Ed25519 key pair for each place it takes, as it takes it, the way a logwisp
  listener gets a certificate on a key made at start: ephemeral, and shown to the
  session alone. The key is the participant's identity on the wire, anonymous and
  identifiable at once: the roster carries its public half, every redial proves it,
  and nothing links it to another session or to a person. Its pass (D13) and its
  private half are kept past the process by default, a page's in the site's storage
  under a lock one tab holds, a terminal's or a desktop window's in a 0600 file a
  place under the user's state directory, locked by the process holding it,
  Android's in the app's private files, so a
  crash, a restart or a reboot brings the player back to its Wraith's place, at the
  same host or a successor's, with one signature and no prompt.
  `[session] resume_after_restart = false` keeps nothing past the process.
- **D2. Keys and passes replace claims.** One mechanism: the claim token, its
  digest, `MsgJoinClaims` and `ClaimKeeper`'s tokens went; the keeper holds keys and
  passes where it held tokens, and the per-address budgets stay for anonymous dials.
- **D3. No direct route.** Every fleet dial crosses the router, by the front door or
  the browser route, so one placement, one budget and one admission apply to all of
  them. The NodePort Service, its forward and `-port-first`/`-port-last` went; the
  fleet's size is `-sessions-max` beside the quota, and the pod's game port is
  reachable from the node alone. A fleet pod budgets by the ticket's subject, the
  player the router named, since every dial reaches it from the node's address.
- **D4. TLS on the front door.** The native fleet link is
  `vifs://<site>:7777/<session-id>` where TLS fronts the door, `vif://` where none does
  (§2). Where TLS ends at the site's edge, the edge hands the router each
  connection under PROXY protocol so the dialer's address still keys its budgets;
  the router ends it itself for a deployment with no such edge (`-route-cert` and
  `-route-key`, or `-route-selfsign` with the door's fingerprint in the sessions
  API, which a dial pins). Plaintext `vif://` stays for a player's own tcp doors,
  where a passphrase door (D14) authenticates them.
- **D5. The router admits in band.** After the route frame and the address budget
  the router dials the pod, or opens the door, relays the door's question to the
  dialer and reads one answer. A pass is forwarded unread. A sign-in token, or
  nothing, has the router ask the identity service which account the token names,
  mint a ticket naming that account or the dialer's address and the key the dialer
  proved, and forward the key, its proof and the ticket; the token never reaches the
  pod and crosses TLS alone. On the browser route the site's page's sign-in cookie
  on the upgrade is the token, same-origin, `SameSite=Strict` and
  `Origin`-checked; an origin the route answers beside the site's (§3.6) shows
  none. One connection and one exchange on every host, native and page alike.
- **D6. Pods verify.** A fleet pod runs `-admit ticket` with the router's public key
  in its Job's arguments and refuses a new admission that shows none; a pass is its
  own and needs no router. The router stays stateless, and a pod trusts no splice.
- **D7. vif's own tokens, no JWT.** A ticket and a pass are one form, a JSON body
  under an Ed25519 signature with a domain tag (`network.Signed`), two hundred bytes.
  The form is `lixenwraith/auth`'s `signed` package, which holds it for every
  program that signs one and is the standard library alone; vif's doors are its
  tokens' only verifiers, and nothing in vif reads a JWT.
- **D8. Accounts live in an identity service of their own**, `lixenwraith/identity`,
  a public repository: registration, sign-in by Argon2-SCRAM, sign-ins per device,
  their revocation, and one loopback question for the router, which account does
  this token name. Generic, so chess can adopt it as its account service in a
  session of its own, and the game binary never names a database driver. The router
  forwards `/vif/api/auth/` to it, path and body as sent, as it forwards the log stream.
- **D9. The store is a PostgreSQL database on a private network**, reached over TLS by
  a role limited to its own schema, and backed up. The client is the service's own, on the standard library
  (`crypto/pbkdf2`, `crypto/hmac`, `crypto/tls`): the simple and extended query
  protocol, SCRAM-SHA-256 and text results, for a schema of three tables; pgx's
  dozen modules are what chess carries and this service does not need. A deployment
  too small for a database, or a test node, keeps the same accounts in one JSON file
  (`-store-file`).
- **D10. The KDF runs on the player.** Argon2-SCRAM wherever a password is proven: a
  sign-in and a passphrase door. Registration sends the derived credential, so the
  service runs no Argon2 at any rate of sign-ins or registrations, and the deployment
  pins one KDF profile for every account: 64 MiB, 3 passes and 4 lanes; a passphrase
  door derives at 64 MiB, 3 passes and 1 lane, which a page and a phone run as a
  desktop does. The one server-side Argon2 is the operator's CLI, resetting a
  password.
- **D11. A sign-in is opaque**, 32 random bytes whose SHA-256 the service stores, one
  per device, named and revocable one by one, sliding over 30 days and renewed past
  half its life, on the service's database clock. It ends 90 days from its making
  however it slid, so a stolen one kept in use ends by itself, and an account holds
  16: one more ends the least recently seen, never refusing the owner. A sign-in is
  seen at each use, a signed-in request or the router's question, recorded once a day
  at most, so the one that ends is the one least recently used, to a day. A page
  holds it in an `HttpOnly`, `Secure`, `SameSite=Strict` cookie scoped to `/vif/`, kept
  for the 90 days, so the browser route's upgrade at `/vif/ws/` carries it; a terminal
  in a file its owner alone may read or write (made 0600 in a directory made 0700),
  refused otherwise, the refusal said once a game at its first run's start, a sign-in
  the file cannot keep lasting until the game is quit; Android in private storage.
- **D12. Anonymous play stays.** An account adds to what a player can do and its
  absence refuses nothing by default; an anonymous ticket names the dialer's address.
  An account is required only for what needs a lasting name: a roster name, keep-out
  by account, creating past the anonymous budget, and publishing a door once the
  publish ticket lands (§9).
- **D13. A pass lasts the session**, capped at a day, renewed past half its life in
  a redial's offer; a drop puts its key, and its account if any, on the keep-out list,
  and the session's end leaves no door to answer for it. Revoking a sign-in stops new
  tickets and leaves a pass to the session's rule.
- **D14. A passphrase door's secret is generated**, about 80 bits shown once, chosen
  when the host asks, never in the link.
- **D15. Names.** An account's name, copied onto the roster entry by the coordinator
  from a verified ticket, is attested; an anonymous player keeps the slot's label.
- **D16. Operator authority is loopback**: dropping a participant and draining take
  a loopback listener of the router's, reached over ssh; no operator accounts (§9).
- **D17. Recovery is an operator's reset**, no email.
- **D18. The game imports `lixenwraith/auth` as it is** for SCRAM. The sizes were
  read: `auth` adds 166 KiB to the native binary (21.73 to 21.89 MB, stripped) and
  220 KiB to the wasm (37.23 to 37.45 MB), under one percent, so the module stays
  whole.

## 1. Words

*Session* keeps its vif senses ([term index](term-index.md#s)), above all one world
timeline under one authority. The words of signing in are kept apart from it:

- An **account** is a lasting player identity the identity service holds: an id, a
  name and a SCRAM credential.
- A **sign-in** is an account's proof on one device, an opaque token the service
  can revoke. chess calls it a session.
- A **participant key** is the Ed25519 key pair a participant makes for its place
  (`network.Key`), whose public half the roster carries; a **proof** is its signature
  over a door's nonce and what binds the dial to its channel (§3.3), good for that
  one dial on that one stream; it signs no session name, which a front door rewrites
  on the way.
- An **admission ticket** is a short-lived capability for one session, signed by
  the router: the session, the door it was asked at where a run published it, the kind
  of admission (play, watch, create, publish), the subject it admits, an account or an
  address, and the key it admits.
- A **session pass** is a session authority's signed statement that a participant
  key was admitted, and as what. A redial shows it, with a fresh proof, in place of
  authenticating again.
- A **signed token** (`network.Signed`) is the form both share: a JSON body and an
  Ed25519 signature over it under a domain tag.
- A **passphrase door** admits a dial only after an Argon2-SCRAM exchange over a
  passphrase its host set.
- The **identity service** is the node service that holds accounts and sign-ins,
  answers `/vif/api/auth/` and tells the router which account a sign-in names.

## 2. What authenticates

What each surface checks, and what it trusts:

- **The site's API**, `GET` and `POST /vif/api/sessions` (`tool/vif-router`
  `handleSessions`): a create is budgeted per address (`-client-creates` a
  `-first-join` window, keyed on `-client-address-header`) or, when the request
  carries a sign-in, per account (`-account-creates`): a bearer a native run sends
  to an https site alone, or the page's cookie. `GET /vif/api/keys` is public, the
  key the router's tickets verify under. `/vif/api/auth/*` is the identity service's,
  forwarded as sent, with the headers it reads and the player's address.
  `siteapi.RequestSession` shows a refusal's message.
- **The browser route**, `wss://<site>/vif/ws/<session-id>` (`handleSessionSocket`):
  the method, the id's syntax, the upgrade and an `Origin` that `-web-origin`
  lists. TLS ends at the site's edge; the stream is then placed as the front door
  places one, the admission exchange run through the router, the site's page's
  `vif_sign_in` cookie on the upgrade naming its account.
- **The front door**, TCP 7777: plaintext `vif://`, `vifs://` where TLS fronts it,
  ended at the site's edge (`-route-secure`), which writes a PROXY header the router
  reads first (`-route-proxy-protocol`), as `vif-router.env` has it, or by the
  router itself (`-route-cert`, `-route-selfsign`). The first frame,
  `MsgSessionRoute`, places the connection by the session name; `-client-joins` a
  minute per address at the route frame, moved to the account the exchange names;
  `-route-max` connections a session. A pod admits its game port from the node
  alone, so every dial crosses this or the browser route.
- **A player's doors**, `-host` and `-serve` at tcp, ws and wss. A wss door serves
  `-cert`/`-key` or a `-selfsign` certificate; a dialer trusts the system's roots and a
  self-signed certificate as it is, or in place of both what `-ca` names: its issuers'
  PEM, or `sha256:<hex>` pinning the leaf, which the host prints and `:session` reads
  (`network.TrustTLS`). A ws door checks no `Origin`. A passphrase door (§3.5)
  authenticates both ends over TLS to a native dial, and the handshake alone on tcp
  and ws and to a page.
- **A relay door published through the router** (`-relay vif://<site>:7777`,
  `vifs://` where TLS fronts the door, its tunnel and its passphrase exchange then
  under that TLS, bound to its leaf):
  `PublishRequest` names the session, and its `Resume` token, a bearer secret, keeps
  the door's name for `tunnelResumeWindow` (the away window) after a lost control
  connection, the hub, past the names it keeps, aging out the losing address's own
  first (`TunnelHub.lose`); `-doors-per-address`, and the join budget per
  publication. The token is the last bearer secret on the wire (§9).
- **The join handshake** (`network.HostAcceptor`): route, budget
  (`Coordinator.Admit`), the admission exchange (§3.3: the door's nonce, the dial's
  proven keys, its pass, ticket or passphrase proof), preview and seat, `Assign`, the
  offer, then the joiner's `PeerIdentity`, a build and session match
  ([Services §7.2](services-and-networking.md#72-join-identity-and-who-decides-it)).
  It identifies a binary, a world, a key and, through a ticket, an account; never a
  person.
- **A participant key** (`network.Key`): the Ed25519 pair a run holds each place
  under, whose public half the roster, the cursor and every capture carry; a dial
  proves it over the door's nonce and the certificate the dial was shown, through its
  relay if it has one, which carries the proofs to the authority with the challenge
  it asked for them and what its door found them bound to. A page keeps its places in
  the site's `localStorage`, an entry each held by one tab at a time under a Web Lock
  of its name, a terminal or a desktop window a file each under the user's state
  directory, held by one process at a time under the file's lock, Android in the
  app's files, each as `[session] resume_after_restart` says. A key keeps a place
  from another player for `WraithTimeout` (2 min of game time), except where a full
  session of more than one place gives it to a newcomer
  ([Multiplayer §5.4](multi-player.md#54-wraiths)).
- **A peer link** (`network.PeerAcceptor`, `converge.PeerLinkGate`): the dialing
  address spends a budget of its own first, `AdmitBurst` an
  `AdmitWindow` as at a join door and apart from it, before its build, the
  roster or a signature is looked at. Then a challenge both ways, each end proving
  the roster's key for itself over both ends' nonces and both identities
  (`peerExchange`), in a domain of its role's own (`peer dial`, `peer answer`), the
  dialer first and the acceptor in its verdict, to a dialer that proved itself alone.
  The dial names whom the chain puts at the address, and proves itself to no other.
  A name alone opens nothing and records nobody, a proof made in one role or for one
  link is good in no other, and one over an empty nonce is none; the acceptor admits
  any roster member but itself. A session that does not migrate, a fleet pod's and
  the default, has one port; a migrate session one more for each guest that takes
  over.
- **Succession messages** (`MsgAuthorityReport`, `MsgAuthorityHandoff`) carry
  their author's signature, which a receiver checks against the roster's key for
  the participant they name before it acts. `MsgPeerList` carries its term's holder's,
  checked as a pass is, against the term's authority key, since a dedicated host drives
  no cursor for the roster to name; it lists an entry a participant at most, each at an
  address that reads as one, as the chain of an offer and of a handoff record does.
- `MsgAuthRequest` (0x30) and `MsgAuthResponse` (0x31) carry the exchange: the
  methods `key`, `pass`, `ticket` and `scram`.

Confidentiality exists on TLS: the browser route as far as the site's edge, the
front door and the tunnels a door is published over as far as the TLS that fronts
them, the deployment's at the site's edge, and a player's wss doors. On `vif://`
and ws doors, and on a front door or a tunnel no TLS fronts, a frame can be read
and replayed by anyone on the path: a pass read there is useless alone (§3.4), a
passphrase exchange authenticates the handshake and not the channel (§3.5), and a
sign-in never crosses there (D5).

## 3. The mechanisms

### 3.1 Primitives

`pkg/network/session/admission.go` holds them: `Key`, an Ed25519 key pair kept as its
32-byte seed in JSON, with `Prove`/`VerifyProof` over a door's nonce and what binds
the dial to its channel, `VerifyProofs` over a dial's list and
`EncodeKey`/`DecodeKey`, the roster form; `ChannelBinding`, the SHA-256 of a leaf
certificate, which a dial's proofs and its passphrase exchange bind to beside its
claim (`exchangeBinding`, `DoorBinding`, §3.3); `Signed` (`signed.Token`), the body
as signed and the signature under a domain tag (`signable`, a `signed.Message`:
`vif <domain>\0`, then each field behind its length), so a proof, a pass, a ticket,
either end's proof of a peer link and a succession message under one key never stand
in for each other; `PassBody`, `SignPass`, `VerifyPass` (the term's key looked up by
the term the body names, `passLifetime` the cap, `Renewable` past half-life) and
`TicketBody`, `SignTicket`, `VerifyTicket` (`ticketLifetime`, a fresh `jti`), each
opened by a `signed.Verifier` (`tokens`): the body bounded before the signature, read
strictly, so a field a build does not know refuses the token and a new one rides a
`ProtocolVersion` bump, `authClockLeeway` of skew either way and no life longer than
its kind is issued for; `SpentTickets`, a `signed.Spent` bounded by
`spentTicketsKept`, which holds an id until its ticket can no longer verify;
`AdmissionKind` (play, watch, create, publish), by name on the wire; `SubjectOf`, an
address as the budgets key it; `AuthResponse` and `AuthRequest`, the 0x31 and 0x30
bodies, `MaxAuthFrame` the answer's bound and each later step's; the refusal kinds
`RefusalSignIn` (retry after signing in), `RefusalCredential` and `RefusalDropped`
(no retry). Tests, one a rule, and fuzz targets over the token forms, the join
handshake at the host's end and at the dialer's, the peer link and a control
connection's streams. A binding shows in a refusal alone, since a stream that hides
its leaf leaves a dial unbound and admitted: the tests end the dial's TLS in a
stranger (`middleOf`, `strangerBefore`), who proves a key of its own where the
passphrase exchange is what is tested, or in an edge ahead of the router
(`edgeBefore`).

A public key travels as its base64 string (`network.EncodeKey`), not `[]byte`:
`RosterEntry` is compared with `slices.Equal` (`SameRoster`), a payload field is TOML
a scenario could name, and the generated capture codec has string and slice kinds and
no bytes kind; it is decoded at the boundary that verifies it. `encoding/json`
compacts a `json.RawMessage` it marshals, so a `Signed` body survives a round trip
only as the compact JSON `json.Marshal` emits: a token another writer re-encoded with
whitespace fails its signature, the refusal intended. A challenge-response handshake
cannot be fuzzed from a static script past its challenge, a proof over a random nonce
never being in the corpus: the join target pins the nonce through `Coordinator.Nonce`
and seeds proofs over it, and the peer link target asserts instead that no script
ever opens a link or is shown the acceptor's proof.

### 3.2 Participant keys

[Multiplayer §5.4](multi-player.md#54-wraiths) states it where it is used. A run makes
a `Key` for each place as it takes it (`PlaceKeeper`, `place.go`) and its dial proves a
fresh one first, then each place of its kind no run holds that it keeps for the session
the door's question names (`AuthResponse.Authority`, recorded with the place as its
pass's is, `place.Session`) at the host it dials (`keptAt`): the one the place's run
joined by (`place.Link`), or another that session was found at while the run was in it
(`place.Hosts`), where a site's listing led the dial or at an address or door its chain
named, one host whatever its case, port and scheme. So no door is shown a key another
session's roster carries, no host links a player across them, one that names a session
kept elsewhere is shown no key of it, and a door that names no session is shown the
fresh key alone. A place kept at another host is its player's to show, by `-place` or
at the start gate's ask, which dials again to prove it (`JoinPlace`,
`Membership.PlacesElsewhere`). A run's own redial proves the place it let go for it at
the same hosts, those its chain names by then among them, whatever session the door
names (`lend`), since a relay that went on without its host opens a session of another
name over the roster's keys, and a place given back there takes the process's other
places of the session it left with it, its bots' (`take`), and stays proved to a door
that names the session left, as that relay's does (`place.Left`). The coordinator
records the key on the roster entry (`RosterEntry.Key`), the arrival crosses it, so
every instance, cursor and capture holds it. A peer link is a challenge both ways, each
end signing both nonces and both identities in its role, the dialer first, its keys
read from the session's roster; a report and a handoff record carry their author's
signature (`Sign`, `Verify`), checked against the roster's key for the participant they
name. A returning dial proves its key and is seated in the place that key holds,
whatever gate the door keeps; a relay asks the authority for the challenge its door
asks (`RelayNonce`) and carries the proofs on, so it can take nobody's place; the
relays on one link have as many challenges outstanding between them as one door holds
dials (`relayNoncesKept`), and one more ends the asking relay's own oldest there, the
link's where it has none, never another link's, its dial told to retry in a moment
(`errChallengeGone`). The keeper's store is every host's: a page's `localStorage`, an
entry a place, each tab's own `sessionStorage` where Web Locks are not offered, a
terminal's or a desktop window's `places/` under the user's state directory, a file a
place for the user alone (`paths.PlaceDir`), Android's in the app's files, each behind
`[session] resume_after_restart`, on by default. A process, or a tab, holds each place
it made or took under its lock (`flock`, `LockFileEx`, a Web Lock of the place's name)
until it forgets the place or ends, a crash included, so the user's other processes
neither prove nor write over it, and none rewrites another's. A dial proves its
process's places first, so a redial comes back to its own, then those no process holds,
lowest slot first, each held for that dial (`proving`) until its seat is taken or it is
dropped, so a second run of the user dialing beside it proves none of them: of two runs
that dropped together, the first back takes the lower slot unless its seat names the
other, at the start gate's ask or by `-place`, or asks for a new place ([Multiplayer
§5.4](multi-player.md#54-wraiths)).

Cost: 32 bytes a roster entry, two round trips a peer link, and a signature of tens
of microseconds a link, a dial and a succession message, nothing a tick. No new
dependency. A merge or a split would carry a signed redirect under the same key (§9).
The door's fresh nonce keeps a proof to one dial and the certificate that dial was
shown to one channel (§3.3), but a page's, which cannot read the leaf it connected
to: its browser verified the door's certificate instead.

### 3.3 The admission exchange

The door asks after the route frame and the address budget, in place of the claims
step it replaced, so an open door pays no round trip it did not pay before:

```
dialer                                   door
MsgSessionRoute                          -->
                                         <--  MsgAuthResponse{methods, nonce, leaves}
MsgAuthRequest{keys, bound}              -->  an open door: done
MsgAuthRequest{keys, bound, pass}        -->  a returning participant: done
MsgAuthRequest{keys, bound, ticket}      -->  a fleet join: done
MsgAuthRequest{keys, bound, scram first} -->  a passphrase door:
                                         <--  MsgAuthResponse{scram challenge}
MsgAuthRequest{scram proof}              -->
                                         <--  MsgAuthResponse{scram final}, or a refusal
                                         <--  the preview, the seat and the offer
```

Every answer carries the keys the dial proves (`Proof`), the first its own for a new
place and the rest the places it may come back to in the session the question names
(`Config.Kept`), at most `PlacesKept` in all; a pass or a ticket says what admits one
of them. A key on the roster names its place, so nothing is left to claim, and the
dial takes no offer of a place under a key it did not prove (`PendingJoin.SeatAs`),
so its keeper gives its run no other. A refusal is `RefusalSignIn` when the door
takes no bare key, `RefusalCredential` for what was shown, `RefusalDropped` for a key
or account on the keep-out list; a page shows its reason as it shows every refusal.
The dial's answer is bounded (`MaxAuthFrame`), as is each step it takes after it
(`maxJoinStep`), and the question, in whose place a preview may come, by its frame; the
join handshake's two fuzz targets script them.

Over TLS both ends bind what a dial proves, its keys and its passphrase exchange
(§3.5), to the leaf certificate it was shown, wherever the door's question names one,
so what a stranger who ends the dial's TLS carries on is refused there. The question
names the leaves its dials are shown (`AuthResponse.Leaves`, `leavesOf`), one or, at an
edge that serves two kinds, on two routes or through a renewal, up to `MaxLeaves`:

- the one the door serves where it ends TLS itself (`LeafBinding`);
- at a door published through a router, those the router says the dial's own route shows,
  which come with the stream it opens for that dial (`MsgTunnelOpen`), and where it says
  none the one the door's tunnel was shown;
- at a pod, which the router dials in the clear, those the router writes into the
  question on its way (`RelayQuestion`) and signs into the dial's ticket
  (`TicketBody.Leaves`), by which the pod checks the proofs (`TicketGate.Leaves`).

The router knows a route's leaves by the certificate it ends TLS with there
(`-route-cert`, `-route-selfsign`), or by the file that names an edge's (`-route-leaves`,
§4), so two routes may show two certificates and a renewal leaves a standing tunnel as
it is. A dial shown a leaf the question does not name stops there, before it proves
anything, and says so and what to do: join by the link it was given, or tell the site,
whose file lacks the certificate, or the host, whose door bound to its tunnel's leaf
takes the new one as it reopens (`errOtherLeaf`). A dial that only watches through the
router proves nothing that admits it, and is asked over no leaf.

The dial says how it bound (`AuthRequest.Bound`), as SCRAM's channel-binding flag
does: `leaf`, to the leaf it was shown, which it names (`AuthRequest.Leaf`); `declined`,
shown one where the question names none; nothing, shown none, over tcp and ws and from a
page, which reads no leaf. Both ends take the digest of the claim and the leaf
(`exchangeBinding`): the door refuses `leaf` where it names not that one and `declined`
where it names any (`DoorBinding`), and a claim flipped or stripped on the way fails the
proof, so a machine in the middle cannot have both ends skip binding where the dial can
bind. A door that knows no leaf, as a pod whose router names none, takes a dial shown one
as declined, its proofs unbound: that dial goes by the certificate it takes, the one `-ca`
or the site's pin names, else one the system trusts or a self-signed one as it is
(`dialTLS`). A page's dial is unbound too, its browser's check of the
certificate standing in. The leaf is read from under a websocket (`tlsOf`), stopping
at the `*tls.Conn`, which has a `NetConn` of its own.

Through the router (D5) the same frames run end to end, the router placing itself
between the question and the answer for one frame each way (`tcpRouter.exchange`): it
names this route's leaves in a pod's question, reads the dialer's answer, checks its
proofs over the leaves the question named, its own stream showing it none behind an
edge, forwards a pass whole, with a ticket beside it only to say what the dial was shown,
and turns a sign-in
or nothing into a ticket (§3.6), every other field going on as the dial wrote it, one
its build does not know among them (`RelayAnswer`); a passphrase door's later steps
it splices. A stand-in pod in a test hands its connection to `HostAcceptor` whole,
which reads the route frame itself.

### 3.4 Session passes

[Multiplayer §5.4](multi-player.md#54-wraiths) states it where it is used. §3.2
brings a participant back to its own place with one signature while the roster
keeps the place, a Wraith's 2 minutes. A pass carries the admission past that, past
the door that made it, and past the process that held it (D1): a phone the system
suspended, a laptop that slept, a game that crashed, a machine rebooted or a page
reopened comes back without its gate, no passphrase prompt, no KDF, no ticket from
the site. A run whose player gave the passphrase for its join runs the exchange each
time all the same (§3.5).

- **Issued** at every seat: the offer carries it (`SessionOffer.Pass`), signed by the
  authority with its own participant key (a fleet pod's is the key it makes at start).
  It names the session, the first authority key its terms hold (`SessionKey`: a session
  a run opens after another counts its terms on from that one's, so its first terms
  hold none), so a later session under the same name refuses it, the participant's key,
  the kind, the account and name when a ticket named one, the term and an expiry
  (`PassBody`, `passLifetime`). A redial showing a pass of the current term for the
  place it takes, still under half its life, takes none in its offer (`Renewable`), nor
  does a relay's newcomer or bot whose dial showed none where a relay's word is not
  enough (§3.5, §3.6), since nobody vouched for it yet; any other seat takes a fresh
  one.
- **Shown** by the dial the door asks: the door's question names the session's
  first authority key (`AuthResponse.Authority`), not its name, which the router
  rewrites along a published route, and the dial shows the pass it keeps for that
  key over a key it proves (`ChoosePass`), or none.
- **Checked** at every door of the session (`Coordinator.Pass`): the authority, a
  successor and a relay, each holding the authority key of every term from the offer
  or the handoff record (`SessionOffer.TermKeys`, `HandoffRecord.TermKeys`,
  `network.TermKey`; either names one a term or none, and a record naming another key
  for a term the receiver lived through is refused). The door verifies the pass
  against that term's key and the clock (`VerifyPass`), then the first authority key,
  then its kind, to play as every door that takes one seats a player, then that the
  key it names is among those the dial proved, then the keep-out list: one round trip
  and two signature checks, about a hundred microseconds on a desktop core. A relay
  checks before it carries the dial on, and the authority checks again
  (`RelayJoin.Pass`).
- **Placed** by its key: back in the place the key holds, or, in a gated session, in
  a new one only while its holder is linked in none, neither in the place its key
  holds nor in the last new one it gave (`passTakenLocked`), so a pass seats its
  holder once at a time; one linked there refuses the dial as its own key's would
  (`settleStaleLink`), before the seat gives any place up. The last new one is the
  host's own note, so a successor goes by the place the pass's key holds alone. A
  keeper given a new place on a pass forgets the old one with it once the session
  holds it no more (`PlaceKeeper.spend`), so another run of the user comes in as a
  newcomer does. It is what spares a redial the gate: the passphrase exchange at a
  player's door (§3.5), the ticket at a pod's (§3.6). The stream of a run's own bots,
  gated by nothing, asks for none.
- **Revoked** by a drop (`:player drop`), which puts the key, and the account when
  the pass names one, on the keep-out list, and by the session's end. The list is
  session state as the roster and the chain are: the offer and the handoff record
  carry it whole (`KeepOut`, `KeepOutKept`), and the drop's departure crossing adds
  to it on every instance alike (`ParticipantDepartedPayload.Dropped`,
  `NetworkResource.OnDropped`), so a successor's and a relay's doors refuse what the
  authority's does, `RefusalDropped`. A dropped person plays on alone, as after
  `:leave`, told why; a dropped bot's run ends. A dropped anonymous player's fresh
  key is admitted still: the session name is a routing key, and what a drop holds
  past the keys is the account its ticket named.
- **Kept** beside its key (`place.Pass`), where the keys are kept, on every host.

A pass stolen alone is nothing: every use signs a fresh nonce with the key it
names. A pass and its key stolen together, from a page's storage or a device, are
the participant until the session drops it or ends. Cost: one signature a seat and
two checks a dial that shows one, about 400 bytes a pass in the offer and in the
keeper's file, and the term keys and the keep-out list in each offer and record, 44
bytes an entry.

### 3.5 Passphrase doors

[Multiplayer §5.4](multi-player.md#54-wraiths) states it where it is used.
`-passphrase` and `:host ... passphrase` take a passphrase or make one (D14:
`GeneratePassphrase`, 16 characters of `crypto/rand`'s text alphabet, 80 bits, printed
once and shown by `:session`), eight bytes at least (`CheckPassphrase`); `:host ...
passphrase off` forgets it, for the doors and the run's dials alike. The host derives
one SCRAM credential from it before its first door opens (`PassphraseDoor`,
`auth.NewCredential` under the fixed name `door`, Argon2id at `network.DoorArgon*`),
under no lock: `:host` binds its address and opens the session, derives, and takes the
world lock again to serve (`Membership.openGated`), so no tick waits for the KDF (the
lock held 1 ms where it was 109 to 149, on a 2.1 GHz core), a dial meanwhile waits at
the bound address, and what would change the session is refused; a session opened with
no `:host` under a phrase its run holds, a launch's lobby, its own bots' or a fork's,
derives for its first dial, under neither lock either (`Membership.passphraseDoor`). It
serves the credential's `ScramServer` at every door of its own until the run ends
(`Membership.ClosePassphraseDoor`), each reading the credential as a dial arrives
(`Coordinator.Passphrase`), so a phrase typed once the port stands gates the door it
was typed for; the question names `scram` alone, with `pass`. A dial that holds the
passphrase opens the exchange in its answer beside its proofs, the challenge comes back
in the door's second question, the proof in the dial's second answer and the door's
final in a third question, which the dial verifies before it reads the preview; the
dial's KDF runs once a salt, at the door's cost, no lower than its own and no higher
than twice it (`dialCost`: 6 passes and 128 MiB at most, as a site's sign-in takes),
and the memory is returned to the system as each derivation ends. The run keeps what it
derived beside the phrase (`Config.PhraseKeys`, `doorKeysKept` of them), so a redial,
one at a relay's door or a successor's included, proves with the keys its join derived,
the door still proving its half: a whole exchange in one process takes 0.3 ms against
170 to 290 ms natively, and 1.2 ms against 320 to 600 as js/wasm under Node. Kept keys
get in where they were kept whatever phrase is beside them, so they go where the phrase
goes: a new one, `:join`'s or `:host`'s, starts with none, a run built next under the
same phrase takes them on, and a run nobody replaces or a join that failed forgets
them. One with none is refused `RefusalSignIn`, whose advice names the passphrase: the
refusal is the prompt, a dial retries with the phrase. A wrong one is refused
`RefusalCredential`, saying no more. A pass spares the exchange on a redial, but for a
run given the phrase for its join.

A dial that opened the exchange takes its next step or a refusal (`MsgJoinReply`) and
nothing else (`readStep`), so the door it goes on with proved it holds the
passphrase. One its player gave for the join (`:join <target> <passphrase>`,
`-passphrase` with `-join` or `-spectate`; `Config.PassphraseForJoin`) says whose
door it dials: that dial, and each its run makes of that session after it, also
refuses a door that names no exchange, `RefusalCredential`, and shows no pass,
whatever it holds of that session, so the exchange runs and each door it joins has
proved the phrase; its place comes back by its key. A run's own doors' phrase, shown
to a door that asks, asks nothing of one that does not. The redial of a lost relay
asks for no exchange either, since the door a relay keeps once its own host is gone
takes keys alone ([Multiplayer §5.6](multi-player.md#56-relay-doors-and-the-router)),
nor does any dial of a run back in that relay's own session (`RestartAsk.Unasked`). A
session a site has yet to make takes the site's ticket (§3.6), so a phrase given with
one is refused before the site is asked.

Over TLS both ends bind the exchange as they bind the dial's proofs (§3.3), to the
leaf certificate the dial was shown, so a self-signed door, and one behind the
router, is authenticated both ways. The binding is `auth`'s channel binding
(`WithChannelBinding`), never empty, which `auth` refuses rather than reading as
unbound.

The offer carries the credential's verifier (`SessionOffer.Door`, `DoorVerifier`: the
salt, the cost and the two keys, never the phrase), which every participant proved, so
a relay's door and a successor's serve the exchange from it (`OpenDoor`) and a newcomer
joins there as at the host's; a session opened with none stays open there, whatever
phrase the run behind the door holds for sessions of its own (`Membership.keepsGate`).
A scenario change hands the gate to the run that reopens the door (`RestartAsk.Door`),
and a run's own bots, on a stream inside the process, are asked for no credential, nor
for a pass. A gated door with no verifier, a relay's in a session that takes the site's
ticket (§3.6), admits a pass alone (`Coordinator.Gated`). A relay vouches for the gate
its own offer named: a phrase a fork's `:host` sets, or sets again, once the people it
relayed are back is not what their `-relay` doors ask, so a newcomer one of them brings
in shows a pass, as where the ticket gates, until that relay takes its place back under
the new phrase (`Membership.offered`, `passAlone`). One with none is told so at that
door's seat, by the place it is given with no pass (`relayAcceptor`), which ends the
redial of a run whose own place is gone (`Membership.turnedAway`). Whom the verifier goes
to is [the todo's](todo.md#tighten-what-a-relay-and-a-successor-are-trusted-with) to
decide.

A machine in the middle that answers for the door receives a proof it can test
passphrases against offline, at Argon2's cost a guess: a generated code is past
guessing, a chosen phrase must be long. A door published through the router is
reached over the front door, and holds its tunnel open over it, under TLS to the
site's edge where TLS fronts it (`vifs://`) and plaintext where none does: it serves
no certificate of its own there, and binds to the one the dial was shown, the edge's or
the router's own, as §3.3 has it, or, where no TLS fronts it, to none (§4). The KDF's cost
on a page and a phone is a reading still to take (§9).

### 3.6 Admission tickets and accounts

The router mints tickets in band (D5), signed by a key it alone holds, with
`SignTicket`: the session, the door, the kind, the subject, the dialer's key, what a pod's
dial was shown (§3.3) and a minute. A pod verifies it with the public key its Job's arguments carry
(`-admit ticket:<key>`), holds its session to the pod's own name, spends its id
once (`SpentTickets`) and checks the dialer's proof over the key the ticket names. The
name a door's run publishes under is that run's own word, so a ticket for a dial placed
on a door names the router's id for it (`TicketBody.Door`): a pod's gate refuses one
that names any, and a routed host's one that names none or another than its tunnel
holds as the dial comes, or any at all while that tunnel holds none
(`TicketGate.Door`). A player's host may verify the site's tickets too, from
`GET /vif/api/keys`, for a session open to the site's players alone. A ticket admits
once; the pass it is exchanged for admits every redial after. A dial that only
watches is given none: the router answers it itself and dials the pod once for them
all, under a ticket of kind `watch` it signs for a key of its own (subject
`router:feed`), which a pod's watch door alone takes
([Fleet §9](kubernetes-fleet.md#9-the-session-routes)).

No relay checks a ticket. So in a session that takes them, or one taken over from a
host that did (`passAlone`), the authority seats a person a relay brings in on a pass
it verified itself or in the place its own key took back, and refuses another
`RefusalSignIn`; the relay's own bots are its to seat. The gate is the session's: a run
that joined it opens no door of it by a phrase of its own (`Membership.keepsGate`). A
passphrase session takes its relays' word while their doors ask the same exchange
(§3.5).

An anonymous ticket's subject is the dial's address (`SubjectOf`), so the router
names the player to the pod, and a pod run with `-admit ticket` refuses a new
admission that went around the router, which D3 leaves no route for. The router
intercepts one frame each way (`tcpRouter.exchange`): the door's question goes to
the dialer, the dialer's answer comes back, its proofs are checked over the door's
nonce, a dial showing no pass is given a ticket, and every frame after is spliced, a
passphrase door's steps among them. The front door reads the edge's PROXY header,
version 1 or 2, when `-route-proxy-protocol` says an edge fronts it, and ends TLS
itself under `-route-cert` or `-route-selfsign`; `-route-secure`, implied by either,
has every link read `vifs://`, which the game dials with the system's roots, `-ca`
or the fingerprint the sessions API carries (`door_fingerprint`). `-ca` is the run's
(`Membership.Trust`): it replaces the system's roots for every door the run dials over
TLS, a router it publishes a door of its own at among them (`DoorTunnel.Trust`), so its
file holds every authority the run dials. The fingerprint's pin is the session's
(`network.DoorPin`) and its front door's alone (`Config.trust`): where `-ca` named
nothing, every dial of that door goes by it, a redial, a restart's rejoin and a
`-relay` door's tunnel among them, and the next `:join` starts with none. With no
`-ca`, a route the site lists in that door's place is taken only where the system's
roots vouch for it; there, and in any door's place under `-ca`, none in the clear is
taken (`dialListed`). A sign-in is shown under the pin only where the door's own host
named it over https (`DoorPin.Vouched`) or the roots vouch for the door. A join address
keeps its scheme wherever it is kept or dialed (`Endpoint.Dialable`), a route its site
lists among them: a bare host:port kept for a `:join` (`membership.Joining`) or in the
flags dials a TLS door in the clear. `vif-router keygen` writes the seed `-ticket-key` names; `GET
/vif/api/keys` lists the public key.

Accounts are the identity service's (D8), whose routes and introspection are:

- `POST /vif/api/auth/register`: a name and a derived credential
  (`Credential.Export`), checked against the deployment's one KDF profile and a name
  policy (lowercase, `^[a-z][a-z0-9_-]{0,31}$`); the service runs no KDF. 201 with
  the account's id.
- `POST /vif/api/auth/login`, two steps: the client first, answered with the
  challenge; the client final, answered with the server final and the sign-in: a
  bearer token for a native client, a cookie for a page that asked for one
  (`session: cookie`). The device's name travels with the final.
- `POST /vif/api/auth/logout`, `GET /vif/api/auth/me` (id, name, the sign-ins by
  device), `DELETE /vif/api/auth/sign-ins/<id>`.
- On a second loopback listener the forward never reaches: `POST /introspect` with
  a token, answered with the account's id and name, or nothing; a renewal past the
  sign-in's half-life rides the same request, and short of one the day's first
  question records the use.
- An operator CLI over the store: add, disable, enable, reset a password (the one
  server-side Argon2; it holds from the next sign-in on, and the devices signed in
  stay so unless the operator ends them), list, delete; a backup and a restore.
- Limits per client address, believed from the router's loopback address alone:
  registration, sign-in and deletion as chess bounds them; a `-max-accounts` cap.

The router asks introspection which account a sign-in names (`identityClient`),
from a native dial's answer over TLS (`AuthRequest.SignIn`, `Config.SignIn`, shown to
a door whose certificate proved it the host dialed alone: `Config.DoorVerified`) or a
page's `vif_sign_in` cookie, and the ticket names the
account (`acct:<id>`) and its name; the token is stripped before the pod, by a router that
signs no ticket too, and an
unknown token or a silent service mints an anonymous ticket. A request's sign-in is
read by auth's `bearer.Token`, a Bearer credential never passed over for the cookie
and neither taken twice, and the service is asked only about a token of the shape it
issues (`token.Valid`), so a dial's arbitrary string costs it no question; nor does the
game take a site's answer of another shape for a sign-in. The game registers, signs in
and out (`siteapi.Register`, `SignIn`, `SignOut`; `:register`, `:login`, `:logout`, run
in goroutines that report on the status line, each taking an `https://` site or a
session link whose host's https site is meant: an `http://` site is refused, so a page
served over http has no account commands), keeps the sign-in per
site (`SignInKeeper`, `signins.json`, 0600, on every host whatever `[session]
resume_after_restart` says; a page's is its cookie). One keeper serves a game's
every run: a run that replaces another holds its sign-ins and reads no file again.
A site's account commands run one at a time in the order typed, each once the one
before has said how it went, so each acts on the sign-in that one left and the
lines land as typed; two sites' commands do not wait on each other. Each `:login`
and `:logout` edits its own site alone under the state directory's lock, and a save
that fails is said on the command's line. A `:logout` signs out the sign-in its run
holds, never one only the file holds (another run's), and takes it off the machine
even when the site cannot revoke it, which its line says. A `:login` has the site
revoke the run's own sign-in that it replaces; where the file could not take the
new one, the one it still holds stays good, as the next run reads it, until a later
`:login` or `:logout` takes its place there. Another game open on a replaced sign-in
dials without an account until its own `:login`. On a page the identity service ends
the sign-in whose cookie the new one overwrites. The game sends the sign-in as a
bearer with a session request to an https site. The coordinator copies the
account's id and name onto the roster entry, the cursor and the pass (D15), a drop
keeps the account out beside its keys, and a revoked sign-in stops new tickets.

A **listed origin** is one `-web-origin` names after the site's: another hostname
of the site, or a browser extension's `chrome-extension://<id>`. The browser route
answers its upgrade, places it under the budgets and ceilings the site's page is
placed under, and mints it the ticket of a dial that shows no sign-in, naming its
address; a watch dial is served as any is. Its cookie is not read, whatever its
browser sent, so it holds no account ticket, no attested name and no account
budget, and `ws_url` never names it. It gains nothing a native dial lacks: outside
a browser `Origin` is the dialer's to write, so the check only ever kept a foreign
page off a signed-in player's cookie, and that it still does. The sessions API and
the account routes check no `Origin` and never did: no CORS header and
`SameSite=Strict` guard them, and an extension reads them only once its user
grants it the site ([Platforms §5](multi-platform.md#the-chrome-extension)).

### 3.7 Budgets

Every budget is a fixed window per key (`AdmissionLimiter` over `pkg/network`'s
`Limiter`), the key an address's host (an IPv6 host's /64, since a key of the
whole host would let one prefix's addresses take a share each) or an account. A
table's rows end in the order they began, an IPv6 /48 holds a sixteenth of them
and shares one row past that, as all of IPv6 does past half of them, and a full table
refuses a new key at a session's doors (`AdmitTracked`) and ends its oldest row
at the router, whose tables hold eight keys for each player its ceiling carries
(`keysPerPlayer`), where refusing would refuse the site:

- **Joins at the router**: the route frame charges the dialer's address
  (`-client-joins` a minute), the front door's from the PROXY header or the socket
  and the browser route's from `-client-address-header`, before any lookup. Once the
  exchange names an account, the dial is charged to the account under the same rate
  and the address's charge is given back, so a player behind a shared address is
  held to its own budget.
- **Creates**: `-client-creates` per address and `-account-creates` per account, each
  a `-first-join` window; a refused or full-fleet request spends none. An address's
  attempts are budgeted apart and never given back, `AdmitBurst` an
  `AdmitWindow`, before the identity service is asked whose the sign-in is, and a
  full fleet is answered from the reading its list requests share.
- **At a pod**: every dial arrives from the node's address, so a pod run with
  `-admit ticket` spends no address budget and charges the ticket's subject, the
  player the router named; a pass, a participant's own redial, spends none.
- **At a run's own port**: an address's joins and, apart from them, its peer links
  (`PeerLinkGate.Charge`) are `AdmitBurst` an `AdmitWindow` each, charged
  before a key or a proof is read; a participant refused a peer link so dials that end
  again once its window is over.
- **Doors**: `-doors-per-address` publications an address holds, an IPv6 one's
  /64, and the join budget per publication; a routed game's new name spends the
  create budget instead; by account once the publish ticket lands (§9).
- **The identity service's**: 5 registrations, 10 sign-ins and 5 deletions a minute
  per address, believed from the router's forward alone. They are `lixenwraith/auth`'s
  `limit`, a bucket in place of a window and a full table that refuses a new address,
  where these end their oldest row: the site's doors stay open, its sign-ins close.

A refusal names what it budgeted, "this account" or "this address", with how long
to wait. Its record, at a run's doors, at its peer port and, for an account's, at the
router, is the first of a window an address and then a count as the window ends
(`link.Tally`); the router records no dial past its address's budget.

## 4. The router and the deployment

- The edge terminates TLS for 7777 in an nginx `stream` block and forwards to the
  node's 7777 with `proxy_protocol on`; the router reads one PROXY header before
  the route frame (`-route-proxy-protocol`, refusing a connection without one), the
  v1 text line nginx writes or the v2 binary header HAProxy does, and keys its
  budgets on the address it names. Whoever writes that header names the address, so the
  router starts only with its edge named (`-route-proxy-from`), and closes a dial from any
  other peer; `any` says that nothing but the edge reaches it. A deployment with no such
  edge gives the router `-route-cert` and `-route-key`, or `-route-selfsign`, and it ends
  TLS itself; the
  game's `vifs://` dials TLS with the system's roots or what `-ca` names, as a wss door
  is dialed, or pins the fingerprint the sessions API carries.
- A native dial binds what it proves to the certificate it was shown (§3.3), so the
  router is told what an edge that ends TLS serves: `-route-leaves` names a file of
  `sha256:<hex>` lines, one a certificate, read for each dial. Whatever renews the edge's
  certificate adds the next one's line before the edge serves it and drops the last one's
  after, each a new file moved into place. A line missing stops native dials; a file that
  is not whole, malformed or naming none, leaves the last whole reading standing, with a
  record; and with no file at all a pod's go unbound and a published door's bind to its
  tunnel's leaf. The route it ends TLS on itself needs none.
- The ticket key is a file in `/etc/vif-router`, `root:vif-router` 0640 as
  `router.env` is, made once on the node (`vif-router keygen`) by the first install
  ([Deploying §11](kube-docker-deploy.md#11-the-router)) and by
  `update-vif-router.sh` when absent, and named by `-ticket-key` in
  `vif-router.env`, so the repository holds the path and never the key. It needs no
  backup: a lost key is a new one, and only the tickets open at the time die with
  it. Rotation rides a router update, which waits for an empty fleet, so no pod
  holds the old public key.
- The verifier: the router writes its public key into each Job's arguments
  (`manifest.go`, with `30-session.yaml` and `render-session.sh` in step) beside
  `-admit ticket`. A public key is no secret: no Secret, ConfigMap or mount, no
  change to the Role, no egress. A session made by hand runs open unless given the
  key.
- The front door's placement is one frame each way (§3.3), bounded by
  `MaxAuthFrame` and `routeTimeout`, and the browser route shares it. The exchange
  runs once the dial is placed, under the session's `-route-max` hold, so the
  `routePlacing` ceiling of 32 bounds the pods' lookups and not the exchanges in
  flight, and a dial that has not spoken yet waits in the router's `waiting` room.
  A ticket costs the router one signature a join and the pod one check.
- The identity service runs on the node as a system user of its own with its own
  unit and state directory (the decoy key, 0600), bound to loopback twice: the
  `/vif/api/auth/` listener the router forwards to, and the introspection listener
  the forward never reaches. No new public port and no filter change; its own
  deploy steps (its `deploy/README.md`) install and update it without the
  empty-fleet gate, since its restart pauses only sign-ins and account tickets.
- Its store is a PostgreSQL database on a private network (D9): a database and schema
  of the service's own, a role limited to them whose password is read from a 0600 file,
  TLS with the server's certificate pinned or signed by an issuer the service is given,
  and `statement_timeout` and its siblings set on the role. The database is the
  operator's to provision and back up; the service ships the SQL, the schema migrations
  and the backup script. A deployment too small for a database gives it `-store-file`
  instead: one JSON file under its state directory, the same operator commands, the same
  routes to the router.
- The router forwards `/vif/api/auth/`, its path and body as sent and of its headers
  those the service reads, with the player's address in `-client-address-header`, and asks introspection once per
  account ticket. A page's sign-in is a cookie scoped to `/vif/`, which the
  `/vif/ws/` upgrade carries, and the router mints from a cookie only on an upgrade
  whose `Origin` is the site's, the first `-web-origin` lists.
- The public log stream carries the sessions' logs, which name a participant by
  slot, never by account; the service's logs stay off it and hold no credential.
- The site's edge, beside [Deploying §12](kube-docker-deploy.md#12-the-sites-edge):
  a `stream` server on 7777 ending TLS and forwarding with PROXY protocol to the
  node; `/vif/api/auth/` and `GET /vif/api/keys` published to 9080, with `Cookie`
  and `Authorization` passed through untouched and kept out of its access log,
  nothing cached under `/vif/api/auth/`; the router's variables
  `VIF_ROUTER_ROUTE_PROXY_PROTOCOL` and `VIF_ROUTER_ROUTE_SECURE` on while the
  stream block fronts 7777, as `vif-router.env` has them.

The posture this leaves, stated in [Deploying §0](kube-docker-deploy.md#0-decisions)
D6 and [The session fleet §4](kubernetes-fleet.md#4-security-posture): a fleet
admission takes a ticket over TLS, and only a player's own tcp and ws doors stay
unauthenticated on the wire, where a passphrase door authenticates the handshake.

## 5. Requirements and threats

- Anonymous play stays possible (D12).
- A dropped link, a crash, a restart or a reboot authenticates nothing again: a redial
  within the pass's life proves its key, with no prompt, no KDF and no request to the
  site (D1, D13), but that a run given its session's passphrase has the door prove it
  again, with the keys its join derived (§3.5). Starting the game again on a signed-in
  device asks for no password within 30 days of its last use and 90 of its sign-in
  (D11).
- Least privilege: a ticket admits one kind of admission to one session, once, for
  one key; a pass admits one key to one session, seating its holder once at a time
  where the session is gated. Pods and player hosts hold no key that mints a ticket;
  the router holds the ticket key and verifies no password; the identity service
  verifies SCRAM proofs and holds no plaintext.
- No credential in a URL, a command line, a log line, page history, a capture or a
  journal. The handshake is outside the journal, and the JSONL log records a
  refusal without its credential. A sign-in token crosses TLS alone (D4, D5).
- One flow and one vocabulary on every host: `:register`, `:login`, `:logout`,
  `:host ... passphrase`, `:join <target> <passphrase>` and a Multiplayer page
  section on a terminal, the window, Android and a page; a host's lack reads
  `unavailable in this build` (AGENTS.md, Platforms).
- One mechanism per problem (D2, D7).
- The standard library first (`crypto/ed25519`, `crypto/tls`, `crypto/rand`), and
  `lixenwraith/auth` for Argon2id and SCRAM. No cgo: FreeBSD, Linux, Android and
  js/wasm alike. The game binary names no database driver (D8).
- Hardening on every new surface: a bounded frame before decoding (`MaxAuthFrame`),
  a deadline on every step, a budget per address before any signature is checked,
  a spent set that is bounded (`SpentTickets`), tokens refused from the future as
  from the past, and a fuzz target on every frame a stranger's bytes reach.

The threats, and the part that meets each:

1. A stranger who reaches a participant's port and names a participant identity:
   keys on peer links, which record nobody before the proof, and a budget of dials an
   address (§2, §3.2).
2. A machine in the middle of a self-signed door or of the router's TLS: key proofs
   and a passphrase exchange bound to the leaf both ends were shown, the dial's claim
   of how it bound under each (§3.3), so nothing it carries on admits it at a door that
   sees its TLS, or at a pod whose router says what its route shows; where the router names
   none, `-ca` or the site's pin is what a native dial holds the certificate there to, a
   browser's check what a page's is held to. The
   door itself is authenticated by the exchange alone, which a dial given its
   session's passphrase requires (§3.5).
3. A stranger in a session whose link leaked, and a dropped player coming back:
   tickets (§3.6), and keep-out by key or account (§3.4). A host that names another's
   session is shown no key kept for it (§3.2).
4. Guessing and enumerating accounts, and exhausting a server's KDF memory: SCRAM
   with decoy salts, no server KDF, and the identity service's limits (§3.6, §8).
5. A compromised pod, which runs vif over a stranger's bytes: it holds the router's
   public key and its own session's signer, never the router's key or a sign-in.
6. A pass read off a plaintext link, or out of a page's storage without its key:
   useless alone, since every use signs a fresh nonce (§3.4).
7. A sign-in token read off the wire: it crosses TLS alone, a request that shows it
   follows no redirect, and the router strips it before the pod (D4, D5); a stolen one
   is revoked from the device list (D11).

## 6. `lixenwraith/auth`, and logwisp as its consumer

v0.10.0: SCRAM and Argon2id over `golang.org/x/crypto` in the root package, with
`signed` (tickets, D4), `token` and `bearer` (the router's sign-in cookie). Its
`limit` and `login` are the identity service's and logwisp's: the budgets here are
§3.7's, and a passphrase door's exchange lives and ends with one connection that they
admitted. What vif takes of the root package:

- **Argon2-SCRAM**: the package's own JSON challenge and response over Argon2id, not
  SASL's SCRAM-SHA-256. `NewCredential` provisions in one KDF pass on the client;
  `Export`/`ImportCredential` carry the result as a map, which the identity service
  stores and a passphrase door keeps in memory. `ScramServer` holds credentials of
  one shared KDF profile and at most 4096 single-use handshakes of 30 s, a full
  table dropping its oldest, and the server side only HMACs;
  `NewScramServerWithDecoyKey` keeps an unknown user's decoy salt stable across
  restarts, so a probe cannot tell an account from none.
  `ScramClient` refuses a cost below 64 MiB and 3 passes unless `WithMinArgonCost`
  says otherwise: the client's floor, never the challenge's. It follows a challenge
  up to twice its floor unless `WithMaxArgonCost` says otherwise, and vif's dials and
  sign-ins keep that ceiling (`dialCost`, `siteapi.SignIn`), since a door or a site
  names what a phone runs. An
  account's credential is made at the site's pinned cost (`auth.WithCost`), not
  auth's default, so a later default cannot move it. `WithChannelBinding`
  (1–64 bytes at both ends) commits the proof to the TLS channel, and a bound and an
  unbound peer never agree. Only a verified server final authenticates, and its
  `Username` is the identity. Every bound is per operation; the caller rate-limits by
  address, bounds frames before decoding and bounds concurrent KDF calls.
  `ScramServer.Abandon(fullNonce)` frees a handshake whose dialer dropped after the
  challenge, the call logwisp made through `ProcessClientFinalMessage(nonce, "")`
  until v0.39.2.
- **Argon2id PHC** (`HashPassword`, `VerifyPassword`): 64 MiB a verification.
  Nothing in vif stores a password hash (D10); the operator's CLI derives a SCRAM
  credential instead.

logwisp v0.39 is the consumer vif copied, not chess: `internal/authz/scram.go` runs
the whole exchange on TCP (a hello carrying the client first, one JSON line a step)
and on HTTP (`POST /auth`, a challenge then a token), bound to the listener's leaf
certificate (`sha256.Sum256(cert.Certificate[0])`) and unbound only behind a
trusted TLS-terminating proxy, where a browser's token becomes a cookie and logout
a revocation set; a per-address table of attempts (`netacl.Table`, auth's `limit`
since: a burst, a rate and the unfinished exchanges one address may hold), refunded on success and drained
on failure; a dialer that pins the certificate it bound to and renews its token
before expiry; an abandoned exchange released at once. `internal/tlsx/pki.go` is the
pattern D1 takes: a key made once per process (`processKey`), certificates reissued
on it, so a pin holds across reloads and the identity costs no file. vif's SCRAM
frames are `AuthRequest.Scram` and `AuthResponse.Scram` carrying the same four auth
structs.

## 7. What `lixenwraith/chess` gives

chess v0.16.3 requires auth for Argon2id hashing, an HS256 JWT bound to a stored
sign-in row and bearer parsing; it uses no SCRAM. What vif took from it is the
store and its operations:

- A PostgreSQL store (`deploy/postgresql/setup.sql`): a database and a schema of the
  service's name, a login role with `CONNECT` and `search_path` alone, `public`
  revoked, statement, lock and idle-in-transaction timeouts set on the role, an
  optional split between an owner role that migrates and a runtime role that reads and
  writes rows. The identity service reaches its own over the network, so its role takes
  a SCRAM-SHA-256 password and TLS.
- Migrations as an ordered list applied in one transaction under an advisory lock,
  the version in a one-row table; a scheduled `pg_dump --format=custom` with its own
  retention (`deploy/postgresql/chess-backup.sh`), and `pg_restore` into a fresh
  database.
- An operator CLI over the store (`db user add|delete|set-password|list`), the
  password prompted rather than passed; a dummy credential for an unknown name so a
  refusal costs what a wrong password does, which SCRAM's decoy salts give for free;
  a `-max-users` cap on public registration; limits per address on registration (5
  a minute), sign-in (10), reset (10) and deletion (5); `-trusted-proxies` parsed
  strictly before a forwarded address is believed.

What vif does otherwise, and why: several sign-ins an account, one a device (D11);
a page's sign-in in an `HttpOnly` cookie, where chess's web client keeps a JWT in
`localStorage`; no recovery token in a URL (D17); nothing read from a store on the
game path, since a pass is checked against the session's own keys; and SCRAM, so
no password crosses to the server and no server runs the KDF (D10). chess's own
authentication needs no fix for vif's sake; adopting the identity service (D8) is
its later choice, which the service's generic API keeps open.

## 8. Ten thousand routed players on one machine

The target: `vif-router` carries 10,000 concurrent routed players on one node
that also runs the fleet's pods, "routed" being spliced connections,
most of them to doors players publish, since a pod holds a few players and a few
hundred megabytes each. What each player costs the router, and what bounds it:

- **No KDF.** D10 moves Argon2 to the player: the router verifies signatures and the
  identity service HMACs. chess's shape, a password over HTTPS and Argon2id on the
  server behind four 64 MiB slots, serves about two sign-ins a second at 256 MiB
  and would take an hour over a launch day's registrations; SCRAM with
  client-derived credentials serves any rate at no memory. The one Argon2 on the
  node is the operator's reset.
- **Signatures.** Ed25519 signs in about 25 µs and verifies in about 60 µs on a
  desktop core; 10,000 admissions in a minute are 170 a second, a sign and a verify
  each, under 2% of one core. An introspection per account admission is one
  loopback request, 170 a second at that rate and nothing at steady state, since a
  sign-in lasts 30 days.
- **Splices.** Each placed connection costs three goroutines and two 4 KiB copy
  buffers (`spliceBuffer`), 25 KiB on the front door and 43 on the browser route as
  read ([Fleet §6](kubernetes-fleet.md#the-routers-own-cost)), 240 to 420 MiB at
  10,000; through 32 KiB buffers it held 81 and 97. The `stallBounded` wrapper keeps
  Go from its kernel `splice(2)` path between two TCP sockets: moving the stall
  deadline off the writer would run a pod's copies in the kernel with no user buffer,
  which waits on a reading of its own (§9). The pod side pays nothing new: the
  router terminates both routes.
- **TLS.** At the edge, the edge pays it (about 30 KiB a connection in nginx);
  terminated by the router, `crypto/tls` adds about 40 KiB a connection, 400 MiB at
  10,000, which is why D4 prefers the edge.
- **Tables.** `SpentTickets` holds 4096 ids a minute; the join and create budgets
  track eight keys for each player the ceiling carries, 4,096 at least, about 150
  bytes a key; the identity service's `ScramServer` holds 4096 handshakes of
  30 s and every credential (10,000 at about 150 bytes is 1.5 MiB); its PostgreSQL
  pool is ten connections. All in the tens of megabytes together.
- **The budget**: the router holds under 1 GiB at 10,000 quiet connections with the edge
  terminating TLS, and is charged more, since each on a door is charged the 64 KiB
  window its stream may hold: 898 MiB of ceiling on the front door and 1,055 on the
  browser route, which a unit limit of 1.6 to 1.9 GiB gives. The identity service takes
  under 256 MiB, its database runs apart from both, and the pods have what remains, each
  session its manifest's limit; past them the site offers a hosted session through a
  player's door.

A projection is not a result: the readings are [the todo's](todo.md#take-the-auth-readings).

## 9. What remains

Each in [the todo list](todo.md), with what it needs from here:

- [Publish a door under an account](todo.md#publish-a-door-under-an-account)
  (P3): the publish ticket (D12), the run's key in place of the bearer `Resume`
  token, doors budgeted by account.
- [Name a fleet session's creator to its pod](todo.md#name-a-fleet-sessions-creator-to-its-pod)
  (P3): the create ticket, an account as a session's owner.
- [Drop a participant and drain from the router](todo.md#drop-a-participant-and-drain-from-the-router)
  (P3): a participant's drop, the participants' listing and the drain; the
  operator's `/admin/` routes announce and end a door today (D16).
- [Take the auth readings](todo.md#take-the-auth-readings) (P2): the router at
  10,000 connections (§8), the passphrase KDF on a page and a phone (D10).
- [Tighten what a relay and a successor are trusted with](todo.md#tighten-what-a-relay-and-a-successor-are-trusted-with)
  (P2): whom an offer carries the passphrase door's verifier to.
- [A passphrase prompt in the TUI and the launcher](todo.md#a-passphrase-prompt-in-the-tui-and-the-launcher)
  (P3): the refusal is the prompt today; the same form takes a sign-in.
- [Watch a session as a spectator](todo.md#watch-a-session-as-a-spectator) (P2):
  consent, and a budget for spectators behind one address. The `watch` kind is the
  router's own ticket (§3.6); a spectator shows no sign-in and holds no pass.
- [Offer lixen.com games on the start screen](todo.md#offer-lixencom-games-on-the-start-screen)
  (P1): builds on the API as it stands, with `:register` and `:login` on Android.
- [Merge two sessions](todo.md#merge-two-sessions) and
  [Split a session under a second authority](todo.md#split-a-session-under-a-second-authority)
  (P3): the redirect is signed by the term's authority, and a pass is good at the
  door it names only once that door's authority admits it.

Adjacent, and out of scope: [Fetch a scenario by its digest](todo.md#fetch-a-scenario-by-its-digest)
(P2) and [Promote verified images to the node](todo.md#promote-verified-images-to-the-node)
(P2) sign content and builds, not people; a publisher's key can reuse the Ed25519
code here. The identity service's own open items are in its repository's todo.

## 10. File catalog

Where each mechanism lives, by area. Paths are from each repository's root.

The session layer, `pkg/network/session`:

- `admission.go`: the keys, proofs, tokens, frames, kinds and spent set (§3.1),
  `TicketGate`, `SubjectOf`, and the passphrase door: `PassphraseDoor`,
  `DoorVerifier`, `OpenDoor`, `LeafBinding`, `leavesOf`, `exchangeBinding`,
  `DoorBinding`, `GeneratePassphrase`, `CheckPassphrase`, `NewPhraseKeys`.
- `protocol.go`: the kinds, `MsgAuthRequest`, `MsgAuthResponse`, `MsgSessionRoute`,
  `MsgConnect`/`MsgAck`, the tunnel's kinds.
- `session.go`: `RosterEntry` (`Key`, `Account`, `Name`), `SessionOffer` (`Pass`,
  `TermKeys`, `KeepOut`, `Door`, `Gated`), `JoinerReport`, `Coordinator`,
  `Admission`, `HostAcceptor`, `readSessionName`, `askAdmission`, `answerAdmission`,
  `RefusalCode` and its table, `openJoinStream`, `RelayJoin` and its steps,
  `AdmissionLimiter`, `NewSiteLimiter` and their refusals.
- `reach.go`: `PeerKeys`, `PeerGate`, `PeerAcceptor`, `PeerDialer`, `peerExchange`,
  `peerHello`, `peerWelcome`, `peerBind`, `peerVerdict`, `SuccessionChain` with its
  `Valid`, `ChainAddr` and `ChainDoor`, and `PeerListRecord` with its `Sign` and
  `Verify`.
- `authority.go`: `AuthorityReport` and `HandoffRecord` with their `Sign` and
  `Verify`, the term keys and the keep-out list a record carries.
- `identity.go`: `ProtocolVersion`, `PeerIdentity`.
- `tunnel.go`: `PublishRequest`, `Published`, `TunnelHub`, `DoorTunnel`, the resume
  token.
- `config.go`: `Config.Keys`, `Config.Identity`, `Config.SignIn`, `Config.Listed`.
- `constants.go`: `PlacesKept`, `KeepOutKept`, `AdmitWindow`, `AdmitBurst`,
  `AdmitTracked`, `tunnelResumeWindow`, `authNonceBytes`, `ticketLifetime`,
  `spentTicketsKept`, `passLifetime`, `authClockLeeway`, `DoorArgonMemory`,
  `DoorArgonTime`, `DoorArgonThreads`, `doorKeysKept`.
- `fuzz_test.go`, `mux_test.go` and `admission_test.go`: the fuzz targets over both
  ends of the handshake, the peer link, a control connection's streams and the tokens.

The site's client, `internal/siteapi`:

- `account.go`: `Register`, `SignIn`, `SignOut`, the client of the identity
  service's routes, whose exchange `account_test.go` runs against a stand-in.
- `session.go`: `RequestSession`, `siteRequest`, `ListedLinks`, `linkSites`.

The link, `pkg/network`:

- `endpoint.go`: schemes (`vifs://` among them, `Dialable`), `LoadTLS`,
  `SelfSignedTLS`, `Fingerprint`, `dialTLS`, `TrustTLS`, `PinTLS`, `DoorPin`,
  `PinDoor`, `Config.trust`, `Config.DoorVerified`.
- `transport.go` and `config.go`: the accept loop, `MaxHandshakes`,
  `HandshakeShare`, `MaxPrepared`, `ConnectTimeout`.
- `connection.go`: `PeerManager.AddConnectionAs`, `ErrLinkStands`.
- `limiter.go`: `Limiter`, the budgets' table, and `BudgetKey`, `AddrKey` and
  `NameKey`, what it counts under.
- `websocket_wasm.go`: a page's socket, which can set no header and reads no leaf.

The protocol and the run:

- `internal/converge/reach.go`: `PeerLinkGate`, `Reach.admitPeerLink` and
  `Reach.openPeerLink`, the addresses a chain takes (`resolveDeclared`, `NoteDoor`,
  `othersReach`).
- `internal/converge/authority.go`: `onReport`, `takeBack`, where reports and
  handoffs are flooded and forwarded.
- `internal/system/network_rules.go`: `crossingRules`, `admissibleFromSource`;
  `network_sync.go`: `stateInRange`; `network_roster.go`: the participant's name on
  arrival.
- `internal/event/payload.go`: `ParticipantJoinedPayload` and
  `CursorSpawnRequestPayload`, which carry a participant's key and name;
  `component.Cursor.Key` and `Name`.
- `internal/snapshot/capture.go`: `Schema`.

Membership, `internal/app/internal/membership`:

- `place.go`: `PlaceKeeper`, which keeps keys, passes and slots, each place held by
  its process, and `proving`, a dial's hold on what it proves (`dial`, `proofs`,
  `take`, `spend`).
- `signin.go`: `SignInKeeper`, the sign-ins by site.
- `identity.go`: `buildIdentity`, `joinerReport`.
- `admission.go`: the coordinator's `HostAcceptor` wiring, `assignFor`, `accountOf`,
  `issuePassLocked`, `checkPass`, `settleStaleLink`, `wayHolder`.
- `dial.go`: what a dial proves and the seat it takes: `redialSeat`, `PlacesElsewhere`.
- `session.go`: the run's own key and the session's, `ownKey`, `LocalKey`, `firstTermKey`.
- `roster.go`: who holds a place, by which key, and whom the session keeps out:
  `keyedLocked`, `takenLocked`, `passTakenLocked`, `yieldLocked`, `dropLocked`.
- `relay.go`: a relay's acceptor, `relayNonce`, and the proofs it carries to the
  authority, which `issueRelayNonce` and `relayedKeys` check; the joins on their way in
  (`relayedJoin`, `assignRelayedLocked`, `retireRelayedLocked`) and `passAlone`.
- `converge.go`: `redial`, `redialDoor`, where a pass is shown.
- `credential.go`: what the run's doors ask of a dial: `passphraseDoor`, `ticketHook`,
  `gated`, `joinBudget`.
- `site.go`: a site's accounts, `Control.Register`, `Login` and `Logout`.
- `host.go`, `join.go` and `seat.go`: hosting, dialing, a seat's places.
- `internal/app/internal/config/membership.go`: `Membership`, its `DoorPin` among
  what it holds, `PlaceStore`, `SignInStore` and its `DocumentStore`, `Passphrase` and
  its `PhraseKeys`, `TicketKeys`.

Parameters, paths, settings and commands:

- `internal/parameter/network.go`: `PlaceStoreInterval`, `WraithTimeout`,
  `NetworkSessionRequestTimeout`, `SiteArgonMemory`, `SiteArgonTime`, `SiteArgonThreads`.
- `internal/paths/paths.go` (`Places`, `PlacesDir`, `PlaceDir`, `SignInsFile`,
  `PrivateFile`, `stateDir`) and `lock_*.go` (the place's lock)
  and `settings.go` (`Session`, `resume_after_restart`).
- `internal/mode/commands.go`, `config_menu.go` and `config_form.go`: `:host`,
  `:join`, `:session`, `:player`, `:register`, `:login`, `:logout`, the Multiplayer
  page and its request form.
- `cmd/vif/main.go` and `usage.go`: the `-host`, `-serve`, `-join`, `-name`,
  `-cert`, `-key`, `-selfsign`, `-ca`, `-relay`, `-authority`, `-passphrase` and
  `-admit` flags and the help table the manual is made from; `requestSiteSession`,
  which takes its session's link and pin and sends the sign-in; `cmd/vif/browser.go`: a
  page's `PlaceStore` (`tabPlaces`).

Hosts:

- `web/vif.js`: the places, an entry each in `localStorage` under a Web Lock of its
  name, which the Worker asks for (`onPlace`), and the launch arguments.
- `android/game/game.go`, and `StartScreen.java` and `MainActivity.java` under
  `android/app/src/main/java/com/lixen/vif`: the Android run, whose places and
  sign-ins are in the app's files.

The router, `tool/vif-router`:

- `server.go`: the mux, `/vif/api/sessions`, `creator` and `admitCreate`,
  `clientAddr`, `/vif/api/keys`.
- `ws_proxy.go`: the browser route, its `Origin` check, the cookie on the upgrade.
- `tcp_proxy.go`: the front door's `accept` (the PROXY header, TLS), `place`,
  `exchange`, `placeDoor`, `splice`, `stallBounded`, the publication of a door.
- `proxy_protocol.go`: the v1 and v2 headers.
- `audience.go`: a session's one feed subscription, under the router's own `watch`
  ticket (`feedSubject`, `tcpRouter.open`).
- `identity.go`: `identityClient`, the forward and `whose`, `signInOf`.
- `log_proxy.go`: the loopback forward the identity service's routes copy.
- `config.go`: the router's flags; `main.go`: `keygen`, the TLS and identity wiring.
- `allocator.go`: `sessionRecord`, `joinTarget`, `door_fingerprint`, `fleetLimits`.
- `manifest.go`: the Job a pod runs, whose arguments carry the ticket verifier.
- `kube.go`: the router's own credential, a ServiceAccount token file.
- `README.md`: the router's API and flags.

The deployment:

- `deploy/guest/vif-router.env`, `update-vif-router.sh` and `vif-router.service`:
  the router's settings, which hold no secret, its update behind the empty-fleet
  gate, and where the ticket key file is made.
- `deploy/update.sh`: the components, and which of them wait for an empty fleet.
- `deploy/k3s/30-session.yaml`, `render-session.sh` and `session.sh`: the
  session's Job as a template, and a session made by hand.
- `deploy/k3s/20-networkpolicy.yaml` and `40-router-rbac.yaml`: what reaches a
  pod, that it reaches nothing, and what the router may do.
- `deploy/guest/nftables.conf`: the node's filter.
- `deploy/website/vif.nginx.example`: the reference edge §4 describes.
- Deploying the session fleet §0 (D6), §2, §11 and §12.

Documents that state the posture: Multiplayer §1, §5.4, §5.6 and §8; Services and
networking §7.1, §7.2 and §10; The session fleet §1, §4, §8 and §9; Build profiles
and platforms, Where WebSocket is spoken, The public route and §6; Domain design §7.

`lixenwraith/auth`: `scram.go`, `argon2.go`, `error.go`, `limit/limit.go`,
`login/login.go`, `example_test.go` (a whole SCRAM exchange) and `README.md` (limits
and deployment).

`lixenwraith/identity`: `doc/design.md` (its decisions), `doc/api.md` (every
route), `schema/` (the SQL), `deploy/` (the unit, the updater, the backup).

`lixenwraith/logwisp`, the SCRAM consumer copied: `internal/authz/scram.go` and
`proxy.go`, `internal/tlsx/pki.go`, `doc/security.md`.

`lixenwraith/chess`, the store mirrored: `deploy/postgresql/setup.sql` and
`chess-backup.sh`, `internal/server/storage`
(`storage.go`, `schema.go`, `session.go`, `user.go`), `cmd/chess-server/cli/cli.go`,
`cmd/chess-server/secret.go` and `proxy.go`, `doc/database.md` and
`doc/deployment.md`.
