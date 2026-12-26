package network

import (
	"errors"
	"fmt"
	"io"
	"net"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// acceptRetryDelay paces the accept loop after a transient failure such as a
// descriptor limit, so the goroutine cannot busy-spin on a listener that keeps
// failing without being closed.
const acceptRetryDelay = 10 * time.Millisecond

// Transport handles network I/O for a specific role
type Transport struct {
	config         *Config
	listenMu       sync.Mutex // the listeners, which Addr reads from any goroutine
	listener       net.Listener
	extraListeners []net.Listener
	peers          *PeerManager

	// handshakes is the concurrency budget for the pre-admission handshake, which is
	// what a flood of silent dialers costs, prepared the dials that wait for a person's
	// press past it, and closing those that failed and wait for their far end's close.
	// pending is the connections in any: how Stop ends a read, or that wait, which would
	// otherwise hold it for as long as its deadline allows.
	handshakes *places
	prepared   *places
	closing    *places
	pendingMu  sync.Mutex
	pending    map[net.Conn]struct{}

	running atomic.Bool
	stopCh  chan struct{}
	wg      sync.WaitGroup
}

// NewTransport creates a transport with the given configuration
func NewTransport(cfg *Config) *Transport {
	def := DefaultConfig()
	return &Transport{
		config:     cfg,
		peers:      NewPeerManager(cfg),
		handshakes: newPlaces(orDefault(cfg.MaxHandshakes, def.MaxHandshakes), cfg.HandshakeShare),
		prepared:   newPlaces(orDefault(cfg.MaxPrepared, def.MaxPrepared), cfg.HandshakeShare),
		closing:    newPlaces(orDefault(cfg.MaxHandshakes, def.MaxHandshakes), cfg.HandshakeShare),
		pending:    make(map[net.Conn]struct{}),
		stopCh:     make(chan struct{}),
	}
}

// SetHandlers configures message and connection callbacks
func (t *Transport) SetHandlers(
	onConnect func(id PeerID, served bool),
	onDisconnect func(PeerID),
	onMessage func(PeerID, *Message),
) {
	t.peers.SetHandlers(onConnect, onDisconnect, onMessage)
}

// Start begins listening (server) or connecting (client)
func (t *Transport) Start() error {
	if !t.running.CompareAndSwap(false, true) {
		return nil // Already running
	}

	switch t.config.Role {
	case RoleHost:
		return t.startServer()
	case RolePeer, RoleRelay:
		// A successor can retain only its listener after losing the last upstream link.
		dialing := t.config.Preconnected != nil || t.config.Address != ""
		if !dialing && t.config.AcceptPeer == nil {
			t.running.Store(false)
			return errors.New("transport: peer has neither an address to dial nor a port to listen on")
		}
		if dialing {
			if err := t.startClient(); err != nil {
				return err
			}
		}
		// And then it listens, if it was asked to. A bind that fails is not fatal:
		// the participant plays as a leaf.
		if t.config.AcceptPeer != nil {
			if err := t.serveAsPeer(); err != nil {
				t.report(err)
			}
		}
		return nil
	default:
		return nil // RoleNone, no-op
	}
}

// serveAsPeer starts this participant's own listener, from a port the caller
// already bound or from an address to bind now.
func (t *Transport) serveAsPeer() error {
	if t.config.PreboundListener == nil && t.config.ListenAddress == "" {
		return nil
	}
	return t.listen(t.config.ListenAddress, t.config.AcceptPeer)
}

// startServer accepts joiners at every door Address names, on no listener when it
// was given neither a door nor a port: a session opened only for this process's own
// streams (ServeConn).
func (t *Transport) startServer() error {
	if ln := t.config.PreboundListener; ln != nil {
		return t.serve(ln, nil)
	}
	if t.config.Address == "" {
		return nil
	}
	doors, err := Doors(t.config.Address)
	var opened []net.Listener
	for i := 0; err == nil && i < len(doors); i++ {
		var ln net.Listener
		if ln, err = Listen(doors[i].Addr, t.config); err == nil {
			opened = append(opened, ln)
		}
	}
	if err != nil {
		for _, ln := range opened {
			_ = ln.Close()
		}
		t.running.Store(false)
		return err
	}
	for _, ln := range opened {
		_ = t.serve(ln, nil) // running: serve refuses only a stopped transport
	}
	return nil
}

// listen serves the port the caller bound, else binds addr.
func (t *Transport) listen(addr string, peer func(net.Conn) (PeerID, error)) error {
	ln := t.config.PreboundListener
	if ln == nil {
		var err error
		if ln, err = Listen(addr, t.config); err != nil {
			return err
		}
	}
	return t.serve(ln, peer)
}

// serve takes joins on ln, which this transport then owns: at Start, later on a host
// started with none, or beside a participant's own port as a second door, the first
// listener staying the one Addr names. It takes joins with the session's handshake
// and, given peer, links from the session's participants beside them.
func (t *Transport) serve(ln net.Listener, peer func(net.Conn) (PeerID, error)) error {
	t.listenMu.Lock()
	defer t.listenMu.Unlock()
	if !t.running.Load() {
		return errStopped
	}
	if t.listener == nil {
		t.listener = ln
	} else {
		t.extraListeners = append(t.extraListeners, ln)
	}
	t.wg.Add(1)
	go t.acceptLoop(ln, door{peer: peer, join: t.config.AcceptSession, watch: t.config.AcceptWatch, admitted: t.config.OnAdmit})
	return nil
}

// door is what a listener serves: links from participants already in the session
// (peer), joins (join), dials that only watch (watch), or several, and what runs
// once a join is a peer. Every dialer speaks first, with the kind Kinds names for
// what it opens, so a door taking more than one reads which this is off the first
// byte.
type door struct {
	peer, join func(net.Conn) (PeerID, error)
	watch      func(net.Conn) error
	admitted   func(PeerID)
}

// watching is the watch handshake as an accept that names no peer: on success the
// stream is its handler's and never joins the peer set.
func (d door) watching(conn net.Conn) (PeerID, error) {
	if err := d.watch(conn); err != nil {
		return 0, fmt.Errorf("%w: %w", errWatchFailed, err)
	}
	return 0, nil
}

// errWatchFailed is a watch handshake's failure, which its handler tells whom it should.
var errWatchFailed = errors.New("transport: a watch handshake failed")

// open picks the handshake conn runs, and the stream that handshake reads: one the
// first byte was read from gives it back. served is a join's. cfg says within what
// time the byte comes and which kind opens which handshake.
func (d door) open(conn net.Conn, cfg *Config) (accept func(net.Conn) (PeerID, error), served bool, link net.Conn, err error) {
	switch {
	case d.join == nil && d.watch == nil:
		return d.peer, false, conn, nil
	case d.peer == nil && d.watch == nil:
		return d.join, true, conn, nil
	}
	if cfg.ConnectTimeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(cfg.ConnectTimeout))
		defer conn.SetReadDeadline(time.Time{})
	}
	first := &firstByte{Conn: conn}
	if _, err := io.ReadFull(conn, first.b[:]); err != nil {
		return nil, false, nil, err
	}
	switch kind := MessageType(first.b[0]); {
	case kind == cfg.Kinds.PeerLink && d.peer != nil:
		return d.peer, false, first, nil
	case kind == cfg.Kinds.Join && d.join != nil:
		return d.join, true, first, nil
	case kind == cfg.Kinds.Watch && d.watch != nil:
		return d.watching, false, first, nil
	}
	return nil, false, nil, fmt.Errorf("transport: %s opened with message %#x, which this door takes no dial by",
		conn.RemoteAddr(), first.b[0])
}

// run picks the handshake conn runs and runs it; a join's reads a stream that calls
// prepared once its dial waits for a person. Its failure is a line, since it may quote
// what the dialer sent. A panic there is that dial's failure too, its stack for the log:
// nothing a dialer sends ends the run it dials.
func (d door) run(conn net.Conn, cfg *Config, prepared func() bool) (id PeerID, served bool, link net.Conn, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("transport: a fault of this build ended the handshake of %s: %v\n%s",
				conn.RemoteAddr(), r, debug.Stack())
		}
	}()
	accept, served, link, err := d.open(conn, cfg)
	switch {
	case err != nil:
	case served:
		id, err = accept(joining{link, prepared})
	default:
		id, err = accept(link)
	}
	if err != nil {
		err = PlainFailure(err)
	}
	return id, served, link, err
}

// joining is a join's stream for the length of its handshake; the peer it becomes
// reads the one beneath.
type joining struct {
	net.Conn
	prepared func() bool
}

// Prepared gives the dial's handshake back as it begins to wait for its player's
// press, false where as many as may wait do already.
func (c joining) Prepared() bool { return c.prepared() }

// NetConn is the stream beneath, which a handshake reads a TLS binding from.
func (c joining) NetConn() net.Conn { return c.Conn }

// firstByte is a stream whose first byte door.open read, read again first.
type firstByte struct {
	net.Conn
	b    [1]byte
	read bool
}

func (c *firstByte) Read(p []byte) (int, error) {
	if c.read || len(p) == 0 {
		return c.Conn.Read(p)
	}
	c.read, p[0] = true, c.b[0]
	return 1, nil
}

// NetConn is the stream beneath, which a handshake reads a TLS binding from.
func (c *firstByte) NetConn() net.Conn { return c.Conn }

// Abort ends the stream beneath as that one can.
func (c *firstByte) Abort() error { return abort(c.Conn) }

// abort closes conn without waiting on its far end, where conn can: a WebSocket's
// Close runs a close handshake, its Abort none. Nothing is sought beneath a stream
// that cannot, since a tunnel's answers NetConn with the connection its siblings ride.
func abort(conn net.Conn) error {
	if c, ok := conn.(interface{ Abort() error }); ok {
		return c.Abort()
	}
	return conn.Close()
}

// Listen binds addr as a host serves it, so a caller learns it cannot have the port
// before anything depends on it; Config.PreboundListener then hands it to the port.
// A wss:// address serves cfg.TLS, and is refused without one.
func Listen(addr string, cfg *Config) (net.Listener, error) {
	e, err := ParseEndpoint(addr)
	if err == nil {
		err = e.Listenable()
	}
	if err != nil {
		return nil, err
	}
	var ln net.Listener
	switch {
	case e.Secure() && cfg.TLS == nil:
		return nil, errors.New("wss needs a certificate; start with -cert and -key")
	case e.Scheme == SchemeWebSocket:
		ln, err = listenWebSocket(e.Addr, cfg)
	default:
		ln, err = net.Listen("tcp", e.Addr)
	}
	return ln, plainNetError(err)
}

// BindPeer binds the port this participant is dialed on, falling back to an
// OS-assigned one when the requested port is taken.
func BindPeer(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		return nil, err
	}
	return net.Listen("tcp", net.JoinHostPort(host, "0"))
}

// DialPeer opens one outbound link to peer, a participant already in this session,
// running ConnectPeer on it and admitting the stream under that identity once the far
// end proved it: the coordinator is dialed by its guests, and a guest by whoever the
// chain says to.
func (t *Transport) DialPeer(addr string, local, peer PeerID) error {
	switch {
	case !t.running.Load():
		return errors.New("transport: not running")
	case t.config.ConnectPeer == nil:
		return errors.New("transport: no peer-link handshake to dial with")
	}
	conn, err := Dial(addr, t.config)
	if err != nil {
		return err
	}
	if err := t.config.ConnectPeer(conn, local, peer); err != nil {
		_ = conn.Close()
		return err
	}
	_, err = t.peers.AddConnectionAs(conn, peer, false)
	return err
}

// serveSession adds an admission listener without replacing surviving peer links.
func (t *Transport) serveSession(addr string, accept func(net.Conn) (PeerID, error), admitted func(PeerID)) (string, error) {
	t.listenMu.Lock()
	defer t.listenMu.Unlock()
	if !t.running.Load() {
		return "", errStopped
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	t.extraListeners = append(t.extraListeners, ln)
	t.wg.Add(1)
	go t.acceptLoop(ln, door{join: accept, watch: t.config.AcceptWatch, admitted: admitted})
	return ln.Addr().String(), nil
}

// closeSession shuts the admission listener serveSession bound at bound, the
// address it returned, and leaves every link standing. Reports whether one was.
func (t *Transport) closeSession(bound string) bool {
	t.listenMu.Lock()
	defer t.listenMu.Unlock()
	i := slices.IndexFunc(t.extraListeners, func(ln net.Listener) bool { return ln.Addr().String() == bound })
	if i < 0 {
		return false
	}
	_ = t.extraListeners[i].Close() // its accept loop ends on the close
	t.extraListeners = slices.Delete(t.extraListeners, i, i+1)
	return true
}

// serveConn runs d's handshake on a stream this port was handed, as the accept loop
// runs one on a stream a listener took. One this process opened to itself takes no
// handshake; one from a door a router publishes, which shows the router's address
// whoever dialed it, waits for one and is in no address's share.
func (t *Transport) serveConn(conn net.Conn, d door) error {
	held := &place{}
	if !InProcess(conn.RemoteAddr()) {
		if !t.handshakes.wait(t.stopCh) {
			_ = conn.Close()
			return errStopped
		}
		held.in = t.handshakes
	}
	t.listenMu.Lock()
	running := t.running.Load()
	if running {
		t.wg.Add(1)
	}
	t.listenMu.Unlock()
	if !running {
		held.leave()
		_ = conn.Close()
		return errStopped
	}
	go t.handshake(conn, d, held)
	return nil
}

// acceptLoop handles incoming connections
func (t *Transport) acceptLoop(ln net.Listener, d door) {
	defer t.wg.Done()

	for {
		select {
		case <-t.stopCh:
			return
		default:
		}

		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-t.stopCh:
				return
			default:
			}
			// A closed listener never recovers; anything else is reported and
			// paced, so a persistent accept failure cannot spin this goroutine.
			if errors.Is(err, net.ErrClosed) {
				return
			}
			t.report(err)
			select {
			case <-t.stopCh:
				return
			case <-time.After(acceptRetryDelay):
			}
			continue
		}

		// A participant is admitted only under the identity the session assigned it.
		// Accept order is not an identity: the barrier's per-source epoch window and
		// every roster lookup are keyed by canonical participant ID, so admitting a
		// stream under a connection-local number would corrupt both silently.
		if d.peer == nil && d.join == nil && d.watch == nil {
			_ = abort(conn)
			t.report(errors.New("transport: host accepted a connection with no session handshake"))
			continue
		}

		// Refused rather than queued when the budget, or its address's share of it, is
		// spent. Queueing would put the accept loop back behind a read the far end
		// controls, which is the whole of what moving the handshake off it was for; a
		// dialer turned away here can retry, and one that cannot is indistinguishable
		// from the flood that spent the budget.
		held := &place{in: t.handshakes, key: AddrKey(conn.RemoteAddr())}
		if err := t.handshakes.take(held.key); err != nil {
			_ = abort(conn)
			t.report(fmt.Errorf("transport: refused %s, too many handshakes in flight: %w", conn.RemoteAddr(), err))
			continue
		}
		t.wg.Add(1)
		go t.handshake(conn, d, held)
	}
}

// handshake runs d's on conn and gives back what an unauthenticated dial held before
// the bounded participant gate runs.
func (t *Transport) handshake(conn net.Conn, d door, held *place) {
	defer t.wg.Done()
	t.holdPending(conn)

	id, served, link, err := d.run(conn, t.config, func() bool { return held.move(t.prepared) })
	switch {
	case err == nil:
	case held.move(t.closing):
		// With its far end, which so reads the refusal it was written; pending until
		// that is over, for Stop to end.
		_ = conn.Close()
	default:
		_ = abort(conn) // as many wait for theirs already
	}
	held.leave()
	t.releasePending(conn)
	switch {
	case err != nil:
	case id == 0:
		return // a dial that only watches: its handshake took the stream
	default:
		// AddConnectionAs closes the connection on every failure of its own.
		_, err = t.peers.AddConnectionAs(link, id, served)
	}
	if err != nil {
		if !errors.Is(err, ErrLinkStands) && !errors.Is(err, errWatchFailed) {
			t.report(err)
		}
		return
	}
	if served && d.admitted != nil {
		d.admitted(id)
	}
}

// holdPending and releasePending track a connection for the length of its
// handshake, and of its close where that failed, so Stop can end either rather than
// wait it out. A transport already stopping ends the connection itself, which keeps a
// handshake started in that instant from outliving the listener.
func (t *Transport) holdPending(conn net.Conn) {
	t.pendingMu.Lock()
	t.pending[conn] = struct{}{}
	t.pendingMu.Unlock()
	select {
	case <-t.stopCh:
		go abort(conn)
	default:
	}
}

func (t *Transport) releasePending(conn net.Conn) {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	delete(t.pending, conn)
}

// closePending ends every handshake still reading from its stream or closing it, each
// on a goroutine of its own: a close may wait on a writer other streams share.
func (t *Transport) closePending() {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	for conn := range t.pending {
		go abort(conn)
	}
}

// places bounds what a door holds for the dials it has not admitted: so many in all
// and, given a share, so many of them an address, so that one address leaves places
// for the others. The zero key is no address's and is in no share.
type places struct {
	all   chan struct{}
	share int
	mu    sync.Mutex
	held  map[BudgetKey]int
}

func newPlaces(all, share int) *places {
	return &places{all: make(chan struct{}, all), share: share, held: make(map[BudgetKey]int)}
}

// take takes a place for key, or says which bound leaves it none.
func (p *places) take(key BudgetKey) error {
	if !p.charge(key) {
		return fmt.Errorf("%d already from its address", p.share)
	}
	select {
	case p.all <- struct{}{}:
		return nil
	default:
		p.credit(key)
		return fmt.Errorf("%d already", cap(p.all))
	}
}

// wait takes a place in no share once one is free, false where stop closes first.
func (p *places) wait(stop <-chan struct{}) bool {
	select {
	case p.all <- struct{}{}:
		return true
	case <-stop:
		return false
	}
}

// leave gives back a place charged to key.
func (p *places) leave(key BudgetKey) {
	p.credit(key)
	<-p.all
}

// charge counts a place in key's share, false where that is spent; credit takes one
// back out of it.
func (p *places) charge(key BudgetKey) bool {
	if p.share <= 0 || key.IsZero() {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held[key] >= p.share {
		return false
	}
	p.held[key]++
	return true
}

func (p *places) credit(key BudgetKey) {
	if p.share <= 0 || key.IsZero() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held[key]--; p.held[key] == 0 {
		delete(p.held, key)
	}
}

// place is the one a dial holds among places, charged to key. The zero place is an
// in-process stream's, which holds none: its dialer is this process.
type place struct {
	in  *places
	key BudgetKey
}

// move takes the dial to a place among to's, false with none for it there.
func (p *place) move(to *places) bool {
	if p.in == nil {
		return true
	}
	if to.take(p.key) != nil {
		return false
	}
	p.leave()
	p.in = to
	return true
}

func (p *place) leave() {
	if p.in != nil {
		p.in.leave(p.key)
	}
}

// startClient connects to server
func (t *Transport) startClient() error {
	conn, id := t.config.Preconnected, t.config.PreconnectedPeer
	if conn == nil {
		var err error
		if conn, err = Dial(t.config.Address, t.config); err != nil {
			t.running.Store(false)
			return err
		}
	}
	// The coordinator's identity comes from the offer this stream already accepted;
	// a client that reached here without one has no session to join.
	if id == 0 {
		_ = conn.Close()
		t.running.Store(false)
		return errors.New("transport: peer has no coordinator identity from the join handshake")
	}
	if _, err := t.peers.AddConnectionAs(conn, id, false); err != nil {
		_ = conn.Close()
		t.running.Store(false)
		return err
	}
	return nil
}

// Peers returns the connected participants in a stable order.
func (t *Transport) Peers() []PeerID { return t.peers.Peers() }

// Bytes reports one link's cumulative decoded and queued frame bytes.
func (t *Transport) Bytes(id PeerID) (in, out uint64, ok bool) { return t.peers.Bytes(id) }

// Totals are the bytes every link carried, by kind before deflate and on the wire.
func (t *Transport) Totals() LinkTotals { return t.peers.Totals() }

// Connected reports whether one peer is still attached.
func (t *Transport) Connected(id PeerID) bool { return t.peers.Connected(id) }

// Disconnect drops one peer, reporting whether it was connected.
func (t *Transport) Disconnect(id PeerID) bool { return t.peers.Disconnect(id) }

// Heard is when one peer's last frame arrived, false with no such peer.
func (t *Transport) Heard(id PeerID) (time.Time, bool) { return t.peers.Heard(id) }

// Addr returns the bound listener address, nil for a client or before Start.
func (t *Transport) Addr() net.Addr {
	t.listenMu.Lock()
	defer t.listenMu.Unlock()
	if t.listener == nil {
		return nil
	}
	return t.listener.Addr()
}

// Addrs are every door's bound address, the one Addr names first.
func (t *Transport) Addrs() []net.Addr {
	t.listenMu.Lock()
	defer t.listenMu.Unlock()
	if t.listener == nil {
		return nil
	}
	addrs := []net.Addr{t.listener.Addr()}
	for _, ln := range t.extraListeners {
		addrs = append(addrs, ln.Addr())
	}
	return addrs
}

// report publishes an asynchronous accept or handshake failure.
func (t *Transport) report(err error) {
	if t.config.OnError != nil {
		t.config.OnError(err)
	}
}

// Stop halts the transport
func (t *Transport) Stop() error {
	if !t.running.CompareAndSwap(true, false) {
		return nil
	}

	t.listenMu.Lock()
	close(t.stopCh)
	for _, ln := range t.extraListeners {
		_ = ln.Close()
	}
	if t.listener != nil {
		t.listener.Close()
	}
	t.listenMu.Unlock()

	// Before the peers, because a handshake in flight is not a peer yet and would
	// otherwise hold the wait below for its own read deadline.
	t.closePending()
	t.peers.Close()
	t.wg.Wait()

	return nil
}

// Send transmits to a specific peer
func (t *Transport) Send(id PeerID, msg *Message) bool {
	return t.peers.Send(id, msg)
}

// BroadcastExcept sends to all peers but one and returns the number that refused.
func (t *Transport) BroadcastExcept(exclude PeerID, msg *Message) int {
	return t.peers.BroadcastExcept(exclude, msg)
}

// PeerCount returns connected peer count
func (t *Transport) PeerCount() int {
	return t.peers.PeerCount()
}

// IsRunning returns transport state
func (t *Transport) IsRunning() bool {
	return t.running.Load()
}
