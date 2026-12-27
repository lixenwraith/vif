package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	link "github.com/lixenwraith/vif/pkg/network"
)

const (
	// gamePort is the session's own listener, the one its Service also targets.
	gamePort = "7777"
	// A dialer writes its route frame before it reads, so this bounds a connection
	// that opened and said nothing, the lookup behind it, and a refusal left unread.
	routeTimeout = 5 * time.Second
	// routePlacing bounds the pods being looked up and dialed at once, each lookup
	// costing the API server two lists and its pod a probe: past it a dial is refused
	// for a retry. A dial that has not spoken yet is the waiting room's.
	routePlacing = 32
	// Once one direction of a splice has ended the other gets this long, so a peer
	// that vanished without a FIN does not hold its session's ceiling for minutes.
	spliceLinger = 10 * time.Second
	// spliceStall bounds one write, so a peer that stopped reading ends its splice
	// rather than holding it, and its session's ceiling, while TCP retransmits.
	spliceStall = 10 * time.Second
	// spliceCrawl bounds what the writes toward one side wait past the time what they
	// carry takes at spliceRate, bytes a second, for a peer that reads a little at a time and
	// keeps every buffer full. That rate is the slowest a door sends a scenario at, a 64 KiB
	// chunk within its handshake's timeout, so a joiner on a slow link takes one of any size.
	spliceCrawl = 2 * spliceStall
	spliceRate  = 64 << 10 / int64(routeTimeout/time.Second)
	// podDialTimeout bounds the connect to a pod the lookup found ready.
	podDialTimeout = 2 * time.Second
	// spliceBuffer is what each direction of a splice copies through, held for the
	// connection's life: a session's frames are small, and a joiner's world is a few
	// dozen of these.
	spliceBuffer = 4 << 10
	// socketBuffer is the send buffer of each connection the router carries, which the
	// kernel would otherwise grow to tcp_wmem's most while the far end does not read: a
	// joiner's world crosses in a few round trips, and a game's frames never fill it.
	socketBuffer = 64 << 10
)

// boundWrites holds conn, one the router accepted or dialed, to socketBuffer.
func boundWrites(conn net.Conn) {
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetWriteBuffer(socketBuffer)
	}
}

// boundedListener holds each connection it accepts to socketBuffer.
type boundedListener struct{ net.Listener }

func (l boundedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	boundWrites(conn)
	return conn, err
}

// listen opens one of the router's two listeners, the front door's or the API's, whose
// connections the browser route takes over.
func listen(addr string) (net.Listener, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return boundedListener{listener}, nil
}

var errRouteBusy = &network.Refusal{Code: network.RefusalFull,
	Reason: "this session is carrying as many connections as it accepts"}

// errPlacing refuses a dial for a pod while routePlacing others are being placed.
var errPlacing = &network.Refusal{Code: network.RefusalStarting, Reason: "the site is placing as many players as it can at once"}

// errHostsUnrouted refuses a host's publication where -host-target is empty, and
// errHostBudget one past its address's create budget, as a create past it is refused.
var (
	errHostsUnrouted = &network.Refusal{Code: network.RefusalUnknown, Reason: "this site routes no games players host"}
	errHostBudget    = &network.Refusal{Code: network.RefusalBudget, Reason: "this address has started as many games as it may for now"}
)

// carryKind is what the router's ceiling charges: a player's connection, spliced to
// a pod or a door, or a spectator fed from its session's one subscription.
type carryKind uint8

const (
	carryPlayer carryKind = iota
	carrySpectator
)

// carryFull is the router's ceiling refusing, told from a session's own limits.
const carryFull = "this router carries all the players and spectators it can"

// carryKinds is what one of each holds of the router's memory, its buffers, stacks and
// the runtime's share, by the route it came in on, as read (doc/kubernetes-fleet.md §6),
// the window more its door's stream may hold unread, and how a dial past the ceiling is
// refused.
var carryKinds = [...]struct {
	frontDoor, browser, door int64
	full                     *network.Refusal
}{
	carryPlayer:    {28 << 10, 44 << 10, parameter.NetworkTunnelStreamWindow, &network.Refusal{Code: network.RefusalFull, Reason: carryFull}},
	carrySpectator: {16 << 10, 24 << 10, 0, &network.Refusal{Code: network.RefusalAudience, Reason: carryFull}},
}

// ceiling bounds the router's whole: every player's connection and spectator over both
// routes, each charged its kind's cost, the doors, the log streams and each watched
// session's feed theirs, within the bytes the node's memory and -carry give them, and the
// descriptors those and the API's connections hold open within the process's. Both bounds
// move as the router runs (resources.follow).
type ceiling struct {
	max, used   atomic.Int64 // bytes
	files, open atomic.Int64 // descriptors
}

// newCeiling carries bytes at most, within files descriptors; files 0 bounds none.
func newCeiling(bytes, files int64) *ceiling {
	c := new(ceiling)
	c.bound(bytes, files)
	return c
}

// bound sets what the ceiling carries from here on; what it carries past a lower
// bound stays until it ends, and nothing new is taken meanwhile.
func (c *ceiling) bound(bytes, files int64) {
	if files <= 0 {
		files = math.MaxInt64
	}
	c.max.Store(bytes)
	c.files.Store(files)
}

// reserve adds n to used while that stays within max.
func reserve(used, max *atomic.Int64, n int64) bool {
	for {
		u := used.Load()
		if u+n > max.Load() {
			return false
		}
		if used.CompareAndSwap(u, u+n) {
			return true
		}
	}
}

// take charges one of kind, come in by the browser route or the front door, and
// returns what gives it back; past the ceiling, the kind's refusal. A player bound for
// a pod holds its pod's connection beside its own, one for a door a stream on the
// door's. Nil bounds nothing.
func (c *ceiling) take(kind carryKind, browser, door bool) (func(), error) {
	if c == nil {
		return func() {}, nil
	}
	cost, files := carryKinds[kind].frontDoor, int64(1)
	if browser {
		cost = carryKinds[kind].browser
	}
	if door {
		cost += carryKinds[kind].door
	} else if kind == carryPlayer {
		files = 2
	}
	release, ok := c.charge(cost, files)
	if !ok {
		return nil, carryKinds[kind].full
	}
	return release, nil
}

// charge takes bytes and descriptors of the ceiling together and returns what gives
// them back; false past either bound. Nil bounds nothing.
func (c *ceiling) charge(bytes, files int64) (func(), bool) {
	if c == nil {
		return func() {}, true
	}
	if !reserve(&c.open, &c.files, files) {
		return nil, false
	}
	if !reserve(&c.used, &c.max, bytes) {
		c.open.Add(-files)
		return nil, false
	}
	var once sync.Once
	return func() { once.Do(func() { c.used.Add(-bytes); c.open.Add(-files) }) }, true
}

// room is how many more of kind the router takes now, each counted alone at its
// dearest, the browser route's on a door, and two descriptors.
func (c *ceiling) room(kind carryKind) int {
	if c == nil {
		return math.MaxInt
	}
	bytes := max(c.max.Load()-c.used.Load(), 0) / (carryKinds[kind].browser + carryKinds[kind].door)
	return int(min(bytes, max(c.files.Load()-c.open.Load(), 0)/2))
}

// placement is what a connection was placed on: its session's pod, or a door a run
// published under the session's name; or, for a dial that only watches, the session
// whose feed it is to be copied (watch), shown to most at once, which holds no
// connection of its own to the session.
type placement struct {
	id    string
	name  string // the name sent upstream: the pod's, or the one a door answers to
	door  bool
	n     uint64 // the door's number (TunnelHub.Number), which records name it by
	watch bool
	most  int
}

// named is how a record names what a dial reached: a pod by its session id, which the
// lobby lists, and a door by its number n, never by its name, which joins a private
// game or reaches a player's run.
func named(id string, door bool, n uint64) []any {
	if door {
		return []any{"door", n}
	}
	return []any{"session", id}
}

// namedByHub is named for a name the hub may hold a door under, live, away or dropped.
func namedByHub(h *network.TunnelHub, id string) []any {
	n := h.Number(id)
	return named(id, n != 0, n)
}

// plain is err as a record says it: one line of what prints (link.PlainLine), since an
// error quotes a far end's words, and without the two ends a connection error names, an
// address being a record's only where the router refuses a connection.
func plain(err error) string {
	text := err.Error()
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		text = strings.Replace(text, op.Error(), op.Op+": "+op.Err.Error(), 1)
	}
	return link.PlainLine(text, link.PlainLineMax)
}

// tcpRouter is the native front door: one port for every session, which places a
// connection by the name its dialer sends before reading, on a pod or on a door a
// run published through it (tunnels), relays the door's one question and the dial's
// answer (exchange) and copies bytes from there. The browser route places its streams
// with it too; see doc/kubernetes-fleet.md §9.
type tcpRouter struct {
	sessions  sessionAllocator
	holds     *holds
	admit     *network.AdmissionLimiter
	tunnels   *network.TunnelHub // nil publishes no doors
	audiences *audiences         // the sessions being watched; nil shows none
	ceiling   *ceiling           // the router's whole, both routes'; nil bounds nothing
	waiting   *waiting           // the connections yet to speak, both routes'; nil bounds none
	browser   bool               // places the browser route's streams, at its costs
	opens     time.Duration      // how long a door's run has to take a stream
	log       *slog.Logger
	turned    *link.Tally // the dials refused, by address, whose records it bounds
	game      string      // the pod port dialed; a test points it at a stand-in
	placing   chan struct{}

	// ticket signs the admission tickets the router mints in band; an empty key
	// mints none. proxyProtocol reads an edge's header before each dial, and tls
	// ends TLS here, both off unless configured.
	ticket        network.Key
	proxyProtocol bool
	proxyFrom     []netip.Prefix // the edge; none takes any peer's header
	tls           *tls.Config
	edge          *edgeLeaves // the certificates an edge shows this route's dials; nil names none
	// accounts asks which account a sign-in names, so a ticket names the account
	// in place of the address; nil mints anonymous tickets alone.
	accounts *identityClient
	// hostTarget routes a player's own host published here, and creates is the
	// budget its new game is charged to, a create's; empty routes none.
	hostTarget string
	creates    *network.AdmissionLimiter
}

func newTCPRouter(sessions sessionAllocator, held *holds, joins *network.AdmissionLimiter, logger *slog.Logger) *tcpRouter {
	return &tcpRouter{sessions: sessions, holds: held, admit: joins, opens: parameter.NetworkTunnelOpenTimeout,
		log: logger, turned: link.NewTally(parameter.NetworkAdmitWindow, parameter.NetworkAdmitTracked),
		game: gamePort, placing: make(chan struct{}, routePlacing)}
}

// refused records a dial from an address turned away before it was anybody's, the first
// of a window and, as it ends, how many more there were.
func (r *tcpRouter) refused(from net.Addr, why string, args ...any) {
	if r.turned.First(link.AddrKey(from), func(n int) { r.log.Info("dials turned away", "why", why, "more", n) }) {
		r.log.Info(why, args...)
	}
}

// caught ends by its panic one connection's work and not the router: deferred by each
// goroutine that reads a stranger's bytes, it records the panic and closes conns.
func caught(log *slog.Logger, conns ...io.Closer) {
	if v := recover(); v != nil {
		log.Error("a connection's work panicked", "panic", link.PlainLine(fmt.Sprint(v), link.PlainLineMax), "stack", string(debug.Stack()))
		for _, conn := range conns {
			_ = conn.Close()
		}
	}
}

// serve accepts until the listener is closed.
func (r *tcpRouter) serve(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// Descriptor exhaustion and its kin pass; spinning on them would not.
			r.log.Warn("session route accept failed", "error", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go func() {
			defer caught(r.log, conn)
			if conn, from, said, ok := r.accept(conn); ok {
				r.route(conn, from, "", said)
			}
		}()
	}
}

// route places client and stays with it to its end: spliced to the pod or the door
// it named, or served that session's feed when it dialed only to watch. said gives up
// its place in the waiting room, as its first frame is read.
func (r *tcpRouter) route(client net.Conn, from net.Addr, signIn string, said func()) {
	upstream, release, at := r.place(client, from, said)
	switch {
	case at.watch:
		r.watch(client, from, at, release)
	case upstream != nil:
		defer release()
		r.carry(client, upstream, at, from, signIn)
	}
}

// accept reads what an edge put before the dialer's bytes, the PROXY header naming
// the player's address, and ends the TLS the front door ends itself; false closed
// the connection, which said nothing a reply would reach. The connection waits from
// here (said): under an edge as nobody's until the header names its dialer.
func (r *tcpRouter) accept(conn net.Conn) (net.Conn, net.Addr, func(), bool) {
	from := conn.RemoteAddr()
	if r.proxyProtocol {
		if !fromEdge(from, r.proxyFrom) {
			r.refused(from, "front door connection from a peer that is not the edge", "peer", from.String())
			_ = conn.Close()
			return nil, nil, nil, false
		}
		said := r.waiting.enter("", conn)
		_ = conn.SetReadDeadline(time.Now().Add(routeTimeout))
		src, err := readProxyHeader(conn)
		said()
		if err != nil {
			r.refused(from, "front door connection without a PROXY header", "peer", from.String(), "error", plain(err))
			_ = conn.Close()
			return nil, nil, nil, false
		}
		from = src
	}
	said := r.waiting.enter(network.AdmissionKey(from), conn)
	if r.tls != nil {
		secure := tls.Server(conn, r.tls)
		ctx, cancel := context.WithTimeout(context.Background(), routeTimeout)
		err := secure.HandshakeContext(ctx)
		cancel()
		if err != nil {
			said()
			_ = conn.Close()
			return nil, nil, nil, false
		}
		conn = secure
	}
	return conn, from, said, true
}

// fromEdge reports whether peer may write the PROXY header, which names the address
// every budget is keyed on: one of edge's, or the node's own loopback, whose probes
// and load dial as the edge does. With no edge named any peer may.
func fromEdge(peer net.Addr, edge []netip.Prefix) bool {
	if len(edge) == 0 {
		return true
	}
	tcp, ok := peer.(*net.TCPAddr)
	if !ok {
		return false
	}
	addr, ok := netip.AddrFromSlice(tcp.IP)
	if addr = addr.Unmap(); !ok || addr.IsLoopback() {
		return ok
	}
	return slices.ContainsFunc(edge, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// edgeLeaves is the file naming the certificates an edge that ends TLS shows a dial, a
// sha256:<hex> line each: the one it serves and, ahead of a renewal, the next. It is read
// for each dial, so a renewal restarts nothing. An absent one names none, and a dial
// is then bound where its door alone knows its leaf, a tunnel's.
type edgeLeaves struct {
	path string
	log  *slog.Logger

	mu   sync.Mutex
	last [][]byte // the last whole reading, which stands while the file is no whole one
	said string   // the last fault recorded, once until it changes
}

func (e *edgeLeaves) read() [][]byte {
	if e == nil || e.path == "" {
		return nil
	}
	leaves, err := parseLeaves(e.path)
	e.mu.Lock()
	defer e.mu.Unlock()
	fault := ""
	if err != nil {
		fault = plain(err)
	}
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		e.last = leaves
	}
	switch {
	case fault == e.said:
	case fault == "":
		e.log.Info("the edge's certificates are read", "named", len(e.last))
	default:
		e.log.Warn("the edge's certificates are not read", "standing", len(e.last), "error", fault)
	}
	e.said = fault
	return e.last
}

// parseLeaves reads the digests a file of fingerprints names, blank lines, # ones and one
// named again passed over: all of them, or an error where one is malformed, there are too
// many or there is none.
func parseLeaves(path string) ([][]byte, error) {
	data, err := paths.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var leaves [][]byte
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		leaf, err := link.ParseFingerprint(line)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if !slices.ContainsFunc(leaves, func(l []byte) bool { return bytes.Equal(l, leaf) }) {
			leaves = append(leaves, leaf)
		}
	}
	if n := len(leaves); n == 0 || n > network.MaxLeaves {
		return nil, fmt.Errorf("%s names %d certificates, not 1 to %d", path, n, network.MaxLeaves)
	}
	return leaves, nil
}

// shows is what this route's dials are shown: the certificate the front door ends TLS
// with, else those its edge does.
func (r *tcpRouter) shows() [][]byte {
	if leaf := network.LeafBinding(r.tls); leaf != nil {
		return [][]byte{leaf}
	}
	return r.edge.read()
}

// carry runs the admission through the router, then splices and accounts for the
// connection as it ends. signIn is the token a browser's upgrade carried, which the
// exchange reads where the dial itself sent none.
func (r *tcpRouter) carry(client, upstream net.Conn, at placement, from net.Addr, signIn string) {
	started := time.Now()
	defer upstream.Close()
	if err := r.exchange(client, upstream, at, from, signIn); err != nil {
		const why = "session route admission ended"
		if args := append(named(at.id, at.door, at.n), "error", plain(err)); errors.Is(err, &network.Refusal{Code: network.RefusalBudget}) {
			r.refused(from, why, args...)
		} else {
			r.log.Info(why, args...)
		}
		_ = client.Close()
		return
	}
	in, out := splice(client, upstream, r.log)
	r.closed(at, in, out, started)
}

// exchange runs the door's exchange through the router: the question goes to the dialer,
// a pod's naming what this route shows it, and its answer comes back, its proofs checked as
// the door will (DoorBinding). A router that signs tickets gives a dial showing no pass one
// naming the first key it proved and the account its sign-in names, else its address. The
// sign-in never reaches the door, the rest goes on as written (RelayAnswer).
func (r *tcpRouter) exchange(client, upstream net.Conn, at placement, from net.Addr, signIn string) error {
	deadline := time.Now().Add(routeTimeout)
	_ = client.SetDeadline(deadline)
	_ = upstream.SetDeadline(deadline)
	defer func() {
		_ = client.SetDeadline(time.Time{})
		_ = upstream.SetDeadline(time.Time{})
	}()
	question, err := link.DecodeWithin(upstream, network.MaxAuthFrame)
	if err != nil {
		return err
	}
	if question.Type != network.MsgAuthResponse {
		return question.Encode(client)
	}
	var ask network.AuthResponse
	if err := json.Unmarshal(question.Payload, &ask); err != nil {
		return err
	}
	// A pod sees no TLS of the dial's, so its question names no leaf and its ticket does.
	// A door's stream carried them, and one that takes no ticket would refuse a bound dial.
	var shown [][]byte
	if !at.door && len(ask.Leaves) == 0 && r.ticket.Valid() && slices.Contains(ask.Methods, network.MethodTicket) {
		if shown = r.shows(); len(shown) != 0 {
			ask.Leaves = shown
			if question.Payload, err = network.RelayQuestion(question.Payload, shown); err != nil {
				return err
			}
		}
	}
	if err := question.Encode(client); err != nil {
		return err
	}
	answer, err := link.DecodeWithin(client, network.MaxAuthFrame)
	if err != nil {
		return err
	}
	if answer.Type != network.MsgAuthRequest {
		return answer.Encode(upstream) // the door's to refuse
	}
	var ans network.AuthRequest
	if err := json.Unmarshal(answer.Payload, &ans); err != nil {
		return err
	}
	binding, err := network.DoorBinding(ans.Bound, ans.Leaf, ask.Leaves...)
	if err == nil {
		_, err = network.VerifyProofs(ans.Keys, ask.Nonce, binding)
	}
	if err != nil {
		network.RefuseJoin(client, err, routeTimeout)
		return err
	}
	// A pass admits its dial by itself, and comes with a ticket only to say what it was shown.
	var ticket *network.Signed
	if r.ticket.Valid() && (ans.Pass == nil || len(shown) != 0) {
		// The subject names the player as the budgets key it, or the connection's
		// peer where the edge named no player: the router can name no better.
		subject := network.SubjectOf(from)
		if subject == network.SubjectOf(nil) {
			subject = network.SubjectOf(client.RemoteAddr())
		}
		body := network.TicketBody{Session: at.name, Kind: network.AdmitPlay, Subject: subject, Key: ans.Keys[0].Key, Leaves: shown}
		if at.door {
			body.Door = at.id
		}
		var who *account
		if ans.Pass == nil {
			who = r.accounts.whose(context.Background(), cmp.Or(ans.SignIn, signIn))
		}
		if who != nil {
			// A signed-in player's dials count against the account, not the address
			// it shares, so the address's charge at the route frame is given back.
			if err := r.admit.AdmitKey(link.NameKey("acct:" + who.ID)); err != nil {
				network.RefuseJoin(client, err, routeTimeout)
				return err
			}
			r.admit.Refund(from)
			body.Subject, body.Name = "acct:"+who.ID, who.Name
		}
		if ticket, err = network.SignTicket(r.ticket, body, time.Now()); err != nil {
			return err
		}
	}
	payload, err := network.RelayAnswer(answer.Payload, ticket)
	if err != nil {
		return err
	}
	return link.NewMessage(network.MsgAuthRequest, payload).Encode(upstream)
}

// closed accounts for one placed connection as it ends: what passed through it and
// for how long, by what it reached (named) and never the dialer's address.
func (r *tcpRouter) closed(at placement, in, out int64, started time.Time) {
	r.log.Info("session route closed", append(named(at.id, at.door, at.n),
		"bytes_in", in, "bytes_out", out, "seconds", int64(time.Since(started)/time.Second))...)
}

// place answers the route frame with the session's pod or door, the frame replayed to it,
// or with a refusal the dialer reads as its reason. Every refusal precedes a dial; the join
// budget is charged to from and the ceiling to what was placed, which the release gives
// back. A run's publication (tunnels) is taken here, holding no placement, and a dial that
// only watches dials nothing. said gives up the client's place in the waiting room.
func (r *tcpRouter) place(client net.Conn, from net.Addr, said func()) (net.Conn, func(), placement) {
	_ = client.SetDeadline(time.Now().Add(routeTimeout))
	first, err := link.DecodeWithin(client, network.MaxTunnelFrame)
	said()
	if err != nil || (first.Type != network.MsgSessionRoute && first.Type != network.MsgSessionWatch) {
		// Not a vif dialer, or one that said nothing: no reply would be read.
		if err == nil && r.tunnels != nil {
			r.tunnel(client, from, first)
			return nil, nil, placement{}
		}
		_ = client.Close()
		return nil, nil, placement{}
	}
	id := string(first.Payload)
	charged, kept := func() {}, false
	defer func() { // given back by a panic too, unless the placement holds it
		if !kept {
			charged()
		}
	}()
	refuse := func(reason error) (net.Conn, func(), placement) {
		charged()
		network.RefuseJoin(client, reason, routeTimeout)
		_ = client.Close()
		return nil, nil, placement{}
	}
	if !sessionIDPattern.MatchString(id) {
		return refuse(errSessionUnknown)
	}
	// Refused before it is charged, an answer that costs no lookup: a routed game's
	// spectators and guests ask until its host is back or its name is no longer kept.
	if r.tunnels != nil && r.tunnels.Away(id) {
		return refuse(network.ErrHostAway)
	}
	// Keyed on the dialer, whose address the host forwards unchanged or the edge
	// names, and charged before the lookup: that costs the API server two lists and
	// the pod a probe.
	if err := r.admit.Admit(from); err != nil {
		return refuse(err)
	}
	kind, game, door, routed, most, number := carryPlayer, network.GameState{}, false, false, 0, uint64(0)
	if r.tunnels != nil {
		if game, door, routed = r.tunnels.Game(id); door {
			number = r.tunnels.Number(id)
		}
	}
	if first.Type == network.MsgSessionWatch {
		if most = r.audiences.most(game, door); most == 0 {
			return refuse(network.ErrUnwatched)
		}
		kind = carrySpectator
	}
	// Charged before the lookup as the budget is: a dial past the router's whole costs
	// the API server, a pod and a door's run nothing.
	release, err := r.ceiling.take(kind, r.browser, door)
	if err != nil {
		return refuse(err)
	}
	charged = release
	if kind == carrySpectator {
		kept = true
		return nil, charged, placement{id: id, name: id, door: door, n: number, watch: true, most: most}
	}
	if door {
		upstream, held, at := r.placeDoor(client, id, number, r.holds.most(routed, game.Capacity), refuse)
		if upstream == nil {
			return nil, nil, at
		}
		kept = true
		return upstream, func() { held(); release() }, at
	}
	select {
	case r.placing <- struct{}{}:
		defer func() { <-r.placing }()
	default:
		return refuse(errPlacing)
	}
	podIP, err := r.lookup(id, network.AdmitPlay)
	if err != nil {
		return refuse(err)
	}
	held, ok := r.holds.hold(id, r.holds.max)
	if !ok {
		return refuse(errRouteBusy)
	}
	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(podIP, r.game), podDialTimeout)
	if err == nil {
		boundWrites(upstream)
		// Re-encoded rather than copied: the pod reads the name, and nothing else a
		// stranger put in that header reaches it.
		_ = upstream.SetWriteDeadline(time.Now().Add(routeTimeout))
		if err = link.NewMessage(network.MsgSessionRoute, []byte(id)).Encode(upstream); err != nil {
			_ = upstream.Close()
		}
		_ = upstream.SetWriteDeadline(time.Time{})
	}
	if err != nil {
		held()
		r.log.Warn("session route dial failed", "session", id, "error", plain(err))
		return refuse(errSessionUnroutable)
	}
	_ = client.SetDeadline(time.Time{})
	r.log.Info("session route opened", "session", id)
	kept = true
	return upstream, func() { held(); release() }, placement{id: id, name: id}
}

// lookup is the pod a dial of kind is routed to, or what its dialer is told: a
// refusal as it stands, and otherwise no more than that the pod is out of reach.
func (r *tcpRouter) lookup(id string, kind network.AdmissionKind) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), routeTimeout)
	defer cancel()
	podIP, err := r.sessions.routeSession(ctx, id, kind)
	var refused *network.Refusal
	switch {
	case err == nil || errors.As(err, &refused):
	case errors.Is(err, errSessionUnroutable):
		// Which check found the pod out of reach is for the log.
		r.log.Warn("session unroutable", append(namedByHub(r.tunnels, id), "error", plain(err))...)
		err = errSessionUnroutable
	default:
		r.log.Error("route session", append(namedByHub(r.tunnels, id), "error", plain(err))...)
		err = errors.New("could not resolve the session")
	}
	return podIP, err
}

// placeDoor places a dial on door number, a door a run published under id: a stream on
// its control connection, which takes the dialer's bytes after the name the run's door
// answers to, as a pod takes them after its own; the door carries most at once (holds).
func (r *tcpRouter) placeDoor(client net.Conn, id string, number uint64, most int,
	refuse func(error) (net.Conn, func(), placement)) (net.Conn, func(), placement) {
	release, ok := r.holds.hold(id, most)
	if !ok {
		return refuse(errRouteBusy)
	}
	upstream, session, err := r.tunnels.Open(id, r.opens, r.shows()...)
	if err == nil {
		_ = upstream.SetWriteDeadline(time.Now().Add(routeTimeout))
		if err = link.NewMessage(network.MsgSessionRoute, []byte(session)).Encode(upstream); err != nil {
			_ = upstream.Close()
		}
		_ = upstream.SetWriteDeadline(time.Time{})
	}
	if err != nil {
		release()
		r.log.Warn("door route failed", "door", number, "error", plain(err))
		return refuse(network.ErrDoorUnanswered)
	}
	_ = client.SetDeadline(time.Time{})
	r.log.Info("door route opened", "door", number)
	return upstream, release, placement{id: id, name: session, door: true, n: number}
}

// tunnel takes a run's frame on the front door: a publication, whose stream the run
// then holds as its control connection, carrying each dial placed on its door.
// Anything else is closed unanswered.
func (r *tcpRouter) tunnel(client net.Conn, from net.Addr, first *link.Message) {
	switch first.Type {
	case network.MsgSessionPublish:
		var req network.PublishRequest
		if json.Unmarshal(first.Payload, &req) != nil {
			_ = client.Close()
			return
		}
		if err := req.PublishedBy(); err != nil {
			network.RefusePublish(client, err)
			_ = client.Close()
			return
		}
		refund, err := r.chargePublication(req, from)
		// Its control connection is charged to the ceiling, and a door the router has
		// no room for a guest of would refuse every dial on it.
		release := func() {}
		if err == nil {
			if held, ok := r.ceiling.charge(doorCost, 1); !ok {
				err = carryKinds[carryPlayer].full
			} else if release = held; r.ceiling.room(carryPlayer) == 0 {
				err = carryKinds[carryPlayer].full
			}
		}
		if err != nil {
			release()
			refund()
			network.RefusePublish(client, err)
			_ = client.Close()
			return
		}
		_ = client.SetDeadline(time.Time{})
		door, err := r.tunnels.Publish(client, network.AdmissionKey(from), req)
		if err != nil {
			release()
			refund()
			r.log.Info("door refused", "game", req.Game != nil, "error", plain(err))
			return
		}
		r.log.Info("door published", "door", door.Number(), "doors", r.tunnels.Count(),
			"game", req.Game != nil, "public", req.Public)
		go func() {
			defer release()
			defer caught(r.log, client)
			// ended tells a run that ended its door, and leaves no name to resume,
			// from one lost, which is kept within the resume window.
			ended := r.tunnels.Serve(door)
			r.log.Info("door closed", "door", door.Number(), "doors", r.tunnels.Count(), "ended", ended)
			// A host away has no feed; one that ended its door ends the feed in its own words.
			if !ended && !r.tunnels.Has(door.ID()) {
				r.audiences.lose(door.ID())
			}
		}()
	default:
		_ = client.Close()
	}
}

// chargePublication is what a publication costs its address: a host's new game a
// create, as a pod's is, under the create budget; any other, its resume or a relay's
// door, a join, so one address cannot fill the doors the router carries. It returns
// what gives a create back should the door be refused after all.
func (r *tcpRouter) chargePublication(req network.PublishRequest, from net.Addr) (func(), error) {
	none := func() {}
	switch {
	case req.Game != nil && r.hostTarget == "":
		return none, errHostsUnrouted
	case req.Game != nil && req.ID == "" && req.Resume == "":
		key := link.AddrKey(from)
		if r.creates.AdmitKey(key) != nil {
			return none, &network.Refusal{Code: errHostBudget.Code, Reason: errHostBudget.Reason, Wait: r.creates.WaitKey(key)}
		}
		return func() { r.creates.RefundKey(key) }, nil
	}
	return none, r.admit.Admit(from)
}

// splice copies both ways, passing each side's end on as a half-close, and closes
// both once both directions are done; it reports the bytes the client sent and the
// bytes it was sent.
func splice(client, upstream net.Conn, log *slog.Logger) (in, out int64) {
	var sent, received atomic.Int64
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn, n *atomic.Int64) {
		defer func() { done <- struct{}{} }()
		defer caught(log, dst, src)
		// A bare reader and stallBounded's writer: either end's own copy would take
		// a buffer of its own, eight times this one.
		copied, _ := io.CopyBuffer(&stallBounded{Conn: dst}, struct{ io.Reader }{src}, make([]byte, spliceBuffer))
		n.Store(copied)
		if half, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
	}
	go pipe(upstream, client, &sent)
	go pipe(client, upstream, &received)
	<-done
	linger := time.Now().Add(spliceLinger)
	_ = client.SetReadDeadline(linger)
	_ = upstream.SetReadDeadline(linger)
	<-done
	_ = client.Close()
	_ = upstream.Close()
	return sent.Load(), received.Load()
}

// stallBounded bounds how long its writes wait for room: each by spliceStall, and all by
// spliceCrawl. A wait lets the next few writes through at once however slowly the far
// end reads, so what counts back from the waits is what they carried, at spliceRate, and
// the time between writes, when the splice had nothing to send.
type stallBounded struct {
	net.Conn
	waited time.Duration // what the writes waited, less what counts back
	last   time.Time     // when the last write returned
}

func (s *stallBounded) Write(p []byte) (int, error) {
	began := time.Now()
	s.waited = max(s.waited-began.Sub(s.last), 0)
	_ = s.SetWriteDeadline(began.Add(min(spliceStall, spliceCrawl-s.waited)))
	n, err := s.Conn.Write(p)
	s.last = time.Now()
	s.waited = max(s.waited+s.last.Sub(began)-time.Duration(int64(n)*int64(time.Second)/spliceRate), 0)
	return n, err
}
