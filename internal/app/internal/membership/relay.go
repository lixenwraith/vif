package membership

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// doorDesk is the doors this run serves beside its port's own: its -relay door, bound or
// published through a router, and the routed game's. tunnelMu guards it, and nests with
// sessionMu in neither order.
type doorDesk struct {
	tunnelMu   sync.Mutex
	tunnelStop context.CancelFunc  // ends a -relay door published through a router (publishDoor)
	relayBound string              // where the run bound one itself (serveRelay)
	returnDoor *leftSession        // the session a fork left, whose people its -relay door alone takes back (keptLocked)
	game       *network.DoorTunnel // the host's own routed door (publishGameLocked), which gameStop ends
	gameStop   context.CancelFunc
	doorKept   string         // the name of game's document (keepDoor)
	doors      sync.WaitGroup // the tunnels of either door still running (AwaitDoors)
}

// relayDesk is a guest's half of admitting participants through its own link: its
// bots, which share its fate, and people who cannot reach the host, who borrow its
// uplink. The guest serves a world it proved the authority's; the coordinator still
// allocates and crosses the arrival, asked up the guest's path to it one question
// at a time.
type relayDesk struct {
	turn sync.Mutex // held for one whole round trip

	mu      sync.Mutex
	nonce   uint32
	answer  chan network.RelayAdmit // the round trip in flight, nil when none
	offers  map[link.PeerID]network.SessionOffer
	reports map[link.PeerID]network.JoinerReport
}

// serveRelay opens the address -relay named, once this run is in a session: a
// person who cannot reach the host joins there and this run carries its traffic.
func (m *Membership) serveRelay() {
	if m.cfg.RelayAddress == "" || m.cfg.JoinAddress == "" {
		return
	}
	port, err := m.socketPort()
	if err != nil {
		return
	}
	if router, ok := config.RelayRouter(m.cfg.RelayAddress); ok {
		m.publishDoor(router)
		return
	}
	bound, err := port.ServeSession(m.cfg.RelayAddress, m.relayAcceptor(m.admissions.Admit, true), m.releaseRelayedJoiner)
	if err != nil {
		m.log.Warn("session", "msg", "relay address not bound", "address", m.cfg.RelayAddress, "error", err.Error())
		m.ctx.SetStatusMessage("Relay: "+err.Error(), parameter.StatusAlert)
		return
	}
	m.tunnelMu.Lock()
	m.relayBound = bound
	m.tunnelMu.Unlock()
	m.log.Info("session", "msg", "relaying joins", "address", bound)
	m.ctx.SetStatusMessage("Relaying joins at "+bound, parameter.StatusNotice)
	// The chain names the door, so a run with no path to its authority finds it.
	m.tellAuthority(network.RelayJoin{Step: network.RelayDoor, Door: bound})
}

// publishDoor publishes this run's door through a router (network.DoorTunnel): each
// stream the router opens on it runs the door's handshake as a connection the relay
// listener took would, on the port the run holds then (doorHandshake), and the link
// the router names is the door the chain carries.
func (m *Membership) publishDoor(router string) {
	t := &network.DoorTunnel{Router: router, Session: m.cfg.SessionName, Trust: m.cfg.Trust, DoorPin: m.cfg.DoorPin}
	ctx, cancel := context.WithCancel(context.Background())
	m.tunnelMu.Lock()
	if m.tunnelStop != nil {
		m.tunnelStop()
	}
	// For good whatever ends it: a run built in this one's place publishes its own.
	m.tunnelStop = func() { t.End(); cancel() }
	m.tunnelMu.Unlock()
	published, lost := m.routerDoor("Relaying", router, func(door string) {
		m.log.Info("session", "msg", "relaying joins through a router", "router", router, "door", door)
		m.ctx.SetStatusMessage("Relaying joins at "+door, parameter.StatusNotice)
		m.tellAuthority(network.RelayJoin{Step: network.RelayDoor, Door: door})
	})
	m.doors.Add(1)
	core.Go(func() {
		defer m.doors.Done()
		t.Run(ctx, published, func(conn net.Conn) {
			port, accept := m.doorHandshake()
			if port == nil || port.ServeConn(conn, accept, nil, m.releaseRelayedJoiner) != nil {
				_ = conn.Close()
			}
		}, lost)
	})
}

// routerDoor is what a door's tunnel to router tells of it (DoorTunnel.Run): published
// its link, and lost why it is not there, a certificate the run does not trust among the
// reasons. The log has each loss, and the player the first until the door is published
// again, since the tunnel tries on at its pace.
func (m *Membership) routerDoor(doing, router string, published func(door string)) (func(string), func(error)) {
	said := false
	return func(door string) { said = false; published(door) }, func(err error) {
		m.log.Warn("session", "msg", "router door lost", "router", router, "error", err.Error())
		if !said {
			said = true
			m.ctx.SetStatusMessage(doing+" through "+router+": "+err.Error(), parameter.StatusAlert)
		}
	}
}

// CloseDoor ends the doors this run publishes through a router, if any, and whatever
// the -relay door took back for a fork: the session it served is being left. Each ends
// for good, but a routed game's reopened by the run rebuilt in its place, and in the
// background, which AwaitDoors waits for.
func (m *Membership) CloseDoor(reopened bool) {
	m.tunnelMu.Lock()
	if m.tunnelStop != nil {
		m.tunnelStop()
		m.tunnelStop = nil
	}
	m.relayBound, m.returnDoor = "", nil
	m.tunnelMu.Unlock()
	m.closeGame(reopened)
}

// closeGame ends the door of the routed game this run hosts, if any: for good, the
// router forgetting its name and listing it no longer and its kept document removed,
// unless reopened, the run rebuilt in its place resuming the name.
func (m *Membership) closeGame(reopened bool) {
	m.tunnelMu.Lock()
	game, stop, kept := m.game, m.gameStop, m.doorKept
	m.game, m.gameStop = nil, nil
	if !reopened {
		m.doorKept = ""
	}
	m.tunnelMu.Unlock()
	if game == nil {
		return
	}
	if !reopened {
		game.End()
		if kept != "" {
			_ = m.cfg.DoorStore.Remove(kept)
		}
	}
	stop()
}

// AwaitDoors waits until each door this run published through a router is over, one
// that went with a session it left among them, NetworkTunnelEndWait at most: the process
// may end next, and what a door still had to say with it. Caller holds no lock.
func (m *doorDesk) AwaitDoors() {
	over := make(chan struct{})
	go func() { m.doors.Wait(); close(over) }()
	select {
	case <-over:
	case <-time.After(parameter.NetworkTunnelEndWait): // [wall] one still dialing its router sees no end
	}
}

// doorHandshake is the port a connection at the -relay door a router publishes
// joins and the handshake it runs there: the relay's, or a fork's (returnAcceptor).
// Neither spends a budget, the router having charged each dialer, as a routed game's
// door spends none at its host. Nil with no port.
func (m *Membership) doorHandshake() (*link.SocketPort, func(net.Conn) (link.PeerID, error)) {
	port := m.joinPort()
	if port == nil {
		return nil, nil
	}
	m.tunnelMu.Lock()
	left := m.returnDoor
	m.tunnelMu.Unlock()
	if left != nil {
		return port, m.returnAcceptor(*left, nil)
	}
	return port, m.relayAcceptor(nil, true)
}

// reopenRelayDoor moves the -relay door to the session a fork goes on in, for the people
// behind it to take their places back at (returnAcceptor). It runs before the port it
// stood on closes, which drops their links, so it is open at their first dial; one a
// router publishes stays published, and takes them on whichever port the run holds.
func (m *Membership) reopenRelayDoor(old engine.NetworkPort) error {
	m.tunnelMu.Lock()
	bound, left, tunnel := m.relayBound, m.returnDoor, m.tunnelStop != nil
	m.relayBound = ""
	m.tunnelMu.Unlock()
	if tunnel || bound == "" || left == nil {
		return nil
	}
	if p, ok := old.(interface{ CloseSession(string) bool }); ok {
		p.CloseSession(bound)
	}
	err := errors.New("the session it goes on in has no socket port")
	if port := m.joinPort(); port != nil {
		bound, err = port.ServeSession(bound, m.returnAcceptor(*left, m.admissions.Admit), m.releaseRelayedJoiner)
	}
	if err != nil {
		m.log.Warn("session", "msg", "relay door not kept for the players it relayed", "error", err.Error())
		m.CloseDoor(false) // nobody comes back through it, so the session keeps it for nobody
		return err
	}
	m.tunnelMu.Lock()
	m.relayBound = bound
	m.tunnelMu.Unlock()
	m.log.Info("session", "msg", "relay door kept for the players this run relayed", "address", bound)
	return nil
}

// leftSession is the session a fork left as its -relay door still goes by it: the name its
// people dial, and the first authority key their places are kept for (place.Session).
type leftSession struct{ name, key string }

// returnAcceptor is the -relay door of the session a fork goes on in: the host's
// handshake, admit's budget first, as the door of the session left, for a dial whose key
// holds the place of a person kept (keptLocked). It asks no passphrase and reads no pass:
// the key it proves is the place's.
func (m *Membership) returnAcceptor(left leftSession, admit func(net.Addr) error) func(net.Conn) (link.PeerID, error) {
	c := network.Coordinator{
		Preview: func(a network.Admission) (network.SessionOffer, error) {
			return m.previewSeat(a, seatKept)
		},
		Assign: func(a network.Admission) (network.SessionOffer, error) {
			return m.assignWith(a, seatKept)
		},
		Release: m.releaseParticipant,
		Admit:   admit,
		Report: func(id link.PeerID, r network.JoinerReport) error {
			return m.noteJoinerReport(id, r, m.wayHolder(true))
		},
		Prepared:    m.showJoinerPrepared,
		Name:        left.name,
		Authority:   func() string { return left.key },
		Scenario:    m.scenarioBody,
		Binding:     network.LeafBinding(m.cfg.TLS),
		PressWindow: m.wiring.ReadyPeriod,
	}
	return network.HostAcceptor(c, network.DefaultConfig().ConnectTimeout)
}

// errNotReturning turns away a dial whose key holds no place kept, or that only watches,
// where a kept place alone is seated (seatKept).
var errNotReturning = &network.Refusal{Code: network.RefusalUnknown,
	Reason: "this session takes back only the players its host relayed before its own host left"}

// relaySeatingLocked is whom this run's session seats through one of its players, and
// shows itself to: anyone, but in a fork's a kept place alone until its player's :host
// (keptLocked). Caller MUST hold updateMutex.
func (m *Membership) relaySeatingLocked() seating {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.returnDoor == nil || m.cfg.HostAddress != "" {
		return seatAnyone
	}
	return seatKept
}

// newcomerDoors is every door port answers at that lets a newcomer in, which a fork's
// -relay door never does (keptLocked): those :host names and the LAN beacon offers.
func (m *doorDesk) newcomerDoors(port *link.SocketPort) []net.Addr {
	doors := port.Doors()
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	return slices.DeleteFunc(doors, func(d net.Addr) bool { return m.returnDoor != nil && d.String() == m.relayBound })
}

// relayAcceptor is the join handshake this run serves for its bots, whose streams
// ask no credential, and at a door for the people it relays: its -relay door and,
// when its player relays for others, its own port (admitHosted). The authority is
// asked for each answer; once this run holds the term the door admits as the
// host's does (relayDoorHosts), read at each step since the term moves.
func (m *Membership) relayAcceptor(admit func(net.Addr) error, door bool) func(net.Conn) (link.PeerID, error) {
	local := func() link.PeerID { return link.PeerID(m.localParticipant()) }
	// A router's door builds one for each connection, on that connection's goroutine
	m.sessionMu.Lock()
	name, served := m.cfg.SessionName, m.cfg.TLS
	m.sessionMu.Unlock()
	c := network.Coordinator{
		Preview: func(a network.Admission) (network.SessionOffer, error) {
			if m.relayDoorHosts() {
				return m.previewParticipant(a)
			}
			return m.relayPreview(local())
		},
		Assign: func(a network.Admission) (network.SessionOffer, error) {
			if m.relayDoorHosts() {
				return m.assignParticipant(a)
			}
			offer, err := m.relayAssign(local(), a)
			// A person given no pass is one the authority takes on no relay's word
			// (issuePassLocked), told so at its seat, where its dial still reads why.
			if err == nil && door && offer.Gated && offer.Pass == nil && a.Shown == nil {
				m.relayRelease(offer.Assigned)
				return network.SessionOffer{}, errUnvouched
			}
			return offer, err
		},
		Nonce: func() (string, error) {
			if m.relayDoorHosts() {
				return network.NewNonce(), nil
			}
			return m.relayNonce()
		},
		Release: func(id link.PeerID) {
			if m.relayDoorHosts() {
				m.releaseParticipant(id)
				return
			}
			m.relayRelease(id)
		},
		Admit: admit,
		Report: func(id link.PeerID, r network.JoinerReport) error {
			if m.relayDoorHosts() {
				return m.noteJoinerReport(id, r, m.wayHolder(door))
			}
			return m.relayReport(m.wayHolder(door), id, r)
		},
		Prepared:    m.showJoinerPrepared,
		Name:        name,
		Authority:   m.firstTermKey,
		Scenario:    m.scenarioBody,
		Binding:     network.LeafBinding(served),
		PressWindow: m.wiring.ReadyPeriod,
	}
	if door {
		c.Passphrase, c.Gated, c.Pass = m.passphraseDoor, m.gated, m.checkPass
	}
	return network.HostAcceptor(c, network.DefaultConfig().ConnectTimeout)
}

// relayDoorHosts reports that the run behind the -relay door authors its session, so
// the door is the host's: a guest that took the session over has no authority to
// ask, and its own port already takes joins as the host's did.
func (m *Membership) relayDoorHosts() bool {
	return m.authority != nil && m.authority.State().Authoring()
}

// relayPreview is what a dial through this run is shown while it prepares: the
// session as this run follows it, naming nobody, with this run as the far end. The
// authority is asked nothing until the seat, which is where it allocates and refuses.
func (m *Membership) relayPreview(local link.PeerID) (network.SessionOffer, error) {
	if m.authority != nil && m.authority.Migrating() {
		return network.SessionOffer{}, errSessionHandoff
	}
	anchor, roster := m.JoinAnchor(), m.WorldRoster()
	m.passphraseDoor() // as previewSeat has it derived
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	o := handshake(m.offerLocked(anchor, 0))
	// This run keeps no roster past its own join's but the cursors', which name no host
	// that drives none, and sets no ceiling: its own offer said both.
	if host, ok := m.sessionOffer.Entry(m.sessionOffer.Host); ok && host.Slot == parameter.NoPlayerSlot {
		roster = append([]network.RosterEntry{host}, roster...)
	}
	o.Roster, o.Players, o.Relay = roster, m.sessionOffer.Players, local
	return o, nil
}

// relayNonce asks the authority for the challenge the door's dial proves its keys
// over, so the proofs this run carries on are checked there and not here alone.
func (m *Membership) relayNonce() (string, error) {
	ans, err := m.askAuthority(network.RelayJoin{Step: network.RelayNonce})
	if err != nil {
		return "", err
	}
	if ans.Challenge == "" {
		return "", errors.New("the session's authority issued no challenge for a relayed join")
	}
	return ans.Challenge, nil
}

// relayAssign asks the authority for an identity this run holds, or the place one of
// the keys the joiner proved takes back, and names this run as the far end of its
// stream. The proofs and the challenge they answer travel whole.
func (m *Membership) relayAssign(local link.PeerID, a network.Admission) (network.SessionOffer, error) {
	ans, err := m.askAuthority(network.RelayJoin{Step: network.RelayAssign, Keys: a.Proofs, Pass: a.Shown, Challenge: a.Nonce, Binding: a.Binding, Seat: a.Seat})
	if err != nil {
		return network.SessionOffer{}, err
	}
	offer := ans.Offer
	offer.Relay = local
	d := &m.relay
	d.mu.Lock()
	if d.offers == nil {
		d.offers = make(map[link.PeerID]network.SessionOffer)
	}
	d.offers[offer.Assigned] = offer
	d.mu.Unlock()
	return offer, nil
}

// relayReport takes what a joiner said of itself, kept for the authority to admit it
// on: this run's own bot, advertising nothing, on a stream whose holder is this run, or
// a person at a door, which has none (wayHolder).
func (m *Membership) relayReport(holder, id link.PeerID, r network.JoinerReport) error {
	if r.Holder != holder || holder != 0 && r.Listen != "" {
		return errNotItsHolder
	}
	d := &m.relay
	d.mu.Lock()
	if d.reports == nil {
		d.reports = make(map[link.PeerID]network.JoinerReport)
	}
	d.reports[id] = r
	d.mu.Unlock()
	return nil
}

// relaying reports a join this run carries to the authority for id, whose link is
// that join's whatever departure of the run it replaces applies meanwhile.
func (m *Membership) relaying(id link.PeerID) bool {
	m.relay.mu.Lock()
	defer m.relay.mu.Unlock()
	_, ok := m.relay.offers[id]
	return ok
}

// relayRelease returns an identity whose handshake failed.
func (m *Membership) relayRelease(id link.PeerID) {
	m.relay.mu.Lock()
	delete(m.relay.offers, id)
	delete(m.relay.reports, id)
	m.relay.mu.Unlock()
	m.tellAuthority(network.RelayJoin{Step: network.RelayAbandon, Leaf: id})
}

// releaseRelayedJoiner completes the gate for a participant the relay acceptor
// admitted, the host's own gate once this run hosts. It runs on the handshake's
// goroutine, as the coordinator's gate does.
func (m *Membership) releaseRelayedJoiner(id link.PeerID) {
	if m.relayDoorHosts() {
		m.admitLateJoiner(id)
		return
	}
	m.relay.mu.Lock()
	offer, report := m.relay.offers[id], m.relay.reports[id]
	delete(m.relay.reports, id)
	m.relay.mu.Unlock()
	// The authority's answer was a handshake's, naming no address: the gate carries
	// the chain as this run holds it, which is the authority's as last published.
	offer.Chain = m.sessionChain()
	port, err := m.socketPort()
	if err == nil {
		err = m.sendRelayedGate(port, offer, report)
	}
	m.relay.mu.Lock()
	delete(m.relay.offers, id) // kept through the gate, for a departure applying inside it (relaying)
	m.relay.mu.Unlock()
	if err != nil {
		m.log.Warn("session", "msg", "relayed join failed", "peer", id, "error", err.Error())
		if port != nil {
			port.Disconnect(uint32(id))
		}
		m.tellAuthority(network.RelayJoin{Step: network.RelayAbandon, Leaf: id})
	}
}

// sendRelayedGate sends a joiner the world this run has proved the authority's, the
// held tick's while the session stands held, and has the authority cross its arrival
// once it has installed it.
func (m *Membership) sendRelayedGate(port *link.SocketPort, offer network.SessionOffer, report network.JoinerReport) error {
	id := offer.Assigned
	tick, bytes, _, err := m.gateJoiner(port, offer, m.ctx.TimeCtl.Held(), m.corrections.ProvedWorld)
	if err != nil {
		return err
	}
	if _, err := m.askAuthority(network.RelayJoin{Step: network.RelayReady, Leaf: id, Report: report}); err != nil {
		return err
	}
	m.log.Info("session", "msg", "relayed participant admitted",
		"peer", id, "snapshot_tick", tick, "bytes", bytes)
	return nil
}

// askAuthority makes one round trip to the authority up this run's path to it. A run
// with no path is mid-succession, which the joiner retries past, but for a fork with no
// loop, which has none again and hosts nobody (forked).
func (m *Membership) askAuthority(req network.RelayJoin) (network.RelayAdmit, error) {
	d := &m.relay
	d.turn.Lock()
	defer d.turn.Unlock()
	answer := make(chan network.RelayAdmit, 1)
	d.mu.Lock()
	d.nonce++
	req.Nonce, d.answer = d.nonce, answer
	d.mu.Unlock()
	stop := func() {
		d.mu.Lock()
		d.answer = nil
		d.mu.Unlock()
	}
	if !m.tellAuthority(req) {
		stop()
		if m.run.Mode() != config.ModePlay && ForkCell(m.world).Load() {
			return network.RelayAdmit{}, errNotHosting
		}
		return network.RelayAdmit{}, errSessionHandoff
	}
	timer := time.NewTimer(parameter.NetworkJoinReadyTimeout) // [wall] a link bound
	defer timer.Stop()
	var ans network.RelayAdmit
	select {
	case ans = <-answer:
	case <-timer.C:
		stop()
		select {
		case ans = <-answer: // answered as the wait ran out
		default:
			return ans, errors.New("the session's authority did not answer a relayed join in time")
		}
	}
	if err := ans.Refused(); err != nil {
		return ans, err
	}
	return ans, nil
}

// tellAuthority sends one step toward the authority without waiting for an answer:
// on this run's link to it, else on the relay's it follows, which passes it on.
func (m *Membership) tellAuthority(req network.RelayJoin) (sent bool) {
	m.world.RunSafe(func() { sent = m.tellAuthorityLocked(req) })
	return sent
}

// tellAuthorityLocked is tellAuthority for a caller that holds the world lock.
// Caller MUST hold updateMutex.
func (m *Membership) tellAuthorityLocked(req network.RelayJoin) bool {
	return m.sendDeskLocked(m.upLinkLocked(), network.MsgRelayJoin, req)
}

// upLinkLocked is the link this run reaches its authority on, zero for no path.
// Caller MUST hold updateMutex.
func (m *Membership) upLinkLocked() (up link.PeerID) {
	m.onNetworkLocked(func(n networkSystem) { up = link.PeerID(n.Up()) })
	return up
}

// sendDeskLocked sends one relayed-admission frame on the link to a participant.
// Caller MUST hold updateMutex.
func (m *Membership) sendDeskLocked(to link.PeerID, kind link.MessageType, frame any) bool {
	port := m.sessionTransportLocked()
	if port == nil || to == 0 {
		return false
	}
	body, err := json.Marshal(frame)
	return err == nil && port.Send(uint32(to), uint8(kind), body)
}

// onRelayJoin takes one relayed-admission frame off the tick: a holder's question
// when this run is the coordinator, the coordinator's answer when it holds bots,
// and either on its way past a relay between the two.
// Caller MUST hold updateMutex.
func (m *Membership) onRelayJoin(kind uint8, from uint32, body []byte) {
	switch link.MessageType(kind) {
	case network.MsgRelayAdmit:
		m.receiveRelayAdmit(link.PeerID(from), body)
	case network.MsgRelayJoin:
		m.decideRelayJoinLocked(link.PeerID(from), body)
	}
}

// receiveRelayAdmit wakes the round trip an answer belongs to, or sends one for a
// relay behind this run down the link its question came up on. An identity
// assigned to a join that stopped waiting, or that no link leads to any more, goes
// back to the authority. Caller MUST hold updateMutex.
func (m *Membership) receiveRelayAdmit(from link.PeerID, body []byte) {
	var ans network.RelayAdmit
	up := false
	m.onNetworkLocked(func(n networkSystem) { up = n.WayUp(uint32(from)) })
	if !up || json.Unmarshal(body, &ans) != nil {
		return
	}
	if e, ok := ans.Offer.Entry(ans.Offer.Assigned); ok && !e.Away && m.linkedLocked(e.ID) {
		// A host that took the session over knows no join on its way in, and gave out
		// again the identity of one whose link still stands here
		m.tellAuthorityLocked(network.RelayJoin{Step: network.RelayAbandon, Leaf: e.ID, Path: ans.Path})
		ans.Offer = network.SessionOffer{}
		ans.Refuse(errSessionHandoff)
	}
	if n := len(ans.Path); n > 0 {
		down, on := ans, ans.Path[n-1]
		down.Path = ans.Path[:n-1]
		m.carriedOnLocked(ans.Offer.Assigned, on)
		m.carriedOnLocked(ans.Offer.Assigned, ans.Path[0]) // the relay it joins at, wherever that moves
		if !m.sendDeskLocked(on, network.MsgRelayAdmit, down) && ans.Offer.Assigned != 0 {
			m.carriedOnLocked(ans.Offer.Assigned, 0)
			m.tellAuthorityLocked(network.RelayJoin{Step: network.RelayAbandon, Leaf: ans.Offer.Assigned, Path: ans.Path})
		}
		return
	}
	d := &m.relay
	d.mu.Lock()
	waiting := d.answer != nil && ans.Nonce == d.nonce
	if waiting {
		d.answer <- ans
		d.answer = nil
	}
	d.mu.Unlock()
	if !waiting && ans.Offer.Assigned != 0 {
		m.tellAuthorityLocked(network.RelayJoin{Step: network.RelayAbandon, Leaf: ans.Offer.Assigned})
	}
}

// passRelayJoinLocked sends a step asked on a link behind this run on toward the
// authority, that link added to its path so the answer finds its way back. With no path
// up, or from a link this run does not carry, or does not hear the asking relay on, a
// step that waits is refused as mid-handoff, which its joiner retries past. Caller MUST
// hold updateMutex.
func (m *Membership) passRelayJoinLocked(from link.PeerID, req network.RelayJoin) {
	if req.Step == network.RelayAbandon && m.askedOnLocked(from, []link.PeerID{req.Leaf}) {
		m.carriedOnLocked(req.Leaf, 0) // given up on the link its joiner is heard on
	}
	carried := false
	m.onNetworkLocked(func(n networkSystem) { carried = n.Carries(uint32(from)) })
	if up := m.upLinkLocked(); carried && up != from && m.askedOnLocked(from, req.Path) &&
		len(req.Path) < parameter.NetworkRelayHopLimit {
		pass := req
		pass.Path = append(slices.Clone(req.Path), from)
		if m.sendDeskLocked(up, network.MsgRelayJoin, pass) {
			return
		}
	}
	if req.Step == network.RelayAbandon || req.Step == network.RelayDoor {
		return
	}
	ans := network.RelayAdmit{Nonce: req.Nonce, Path: req.Path}
	ans.Refuse(errSessionHandoff)
	m.sendDeskLocked(from, network.MsgRelayAdmit, ans)
}

// askedOnLocked reports whether the relay that asked a step, the first its path names, is
// heard here on the link the step came on; one with no path is that link's own.
// Caller MUST hold updateMutex.
func (m *Membership) askedOnLocked(from link.PeerID, path []link.PeerID) (heard bool) {
	if len(path) == 0 {
		return true
	}
	m.onNetworkLocked(func(n networkSystem) { heard = n.Carrier(uint32(path[0])) == uint32(from) })
	return heard
}

// errRelayElsewhere refuses a step in the name of a relay this run hears on another link
// than the one it came on, or on none: a relay whose path moved is heard on the new one
// in a moment, and its joiner's next dial is asked there.
var errRelayElsewhere = &network.Refusal{Code: network.RefusalHandoff, Reason: "the relay's way to the session is changing"}

// decideRelayJoinLocked answers one step a holder asks: on its own link, or up the
// relays its path names, the first of them the holder, which this run must hear on the
// link the step came on. A path no relays wrote is dropped, there being nobody to answer.
// A run that does not coordinate passes it on. Caller MUST hold updateMutex.
func (m *Membership) decideRelayJoinLocked(from link.PeerID, body []byte) {
	var req network.RelayJoin
	if err := json.Unmarshal(body, &req); err != nil {
		m.log.Warn("session", "msg", "relayed join step unreadable", "relay", from, "error", link.PlainFailure(err).Error())
		return
	}
	if !m.world.IsSessionCoordinator() {
		m.passRelayJoinLocked(from, req)
		return
	}
	if !relaysWrote(req.Path, from) {
		m.log.Warn("session", "msg", "relayed join step names no path", "relay", from, "links", len(req.Path))
		return
	}
	// One with a link here is heard on it, and this run, which seats its own bots, on none
	relay, heard := from, m.askedOnLocked(from, req.Path)
	if len(req.Path) > 0 {
		relay = req.Path[0]
	}
	switch req.Step {
	case network.RelayAbandon:
		if heard {
			m.abandonRelayedLocked(relay, req.Leaf)
		}
		return
	case network.RelayDoor:
		if heard {
			m.reach.NoteDoor(relay, req.Door)
		}
		return
	}
	ans := network.RelayAdmit{Nonce: req.Nonce, Path: req.Path}
	var err error
	switch {
	case !heard:
		err = errRelayElsewhere
	case req.Step == network.RelayNonce:
		ans.Challenge = m.issueRelayNonce(from, relay)
	case req.Step == network.RelayAssign && !m.lateJoins.Load():
		err = errSessionStarting
	case req.Step == network.RelayAssign:
		ans.Offer, err = m.assignRelayedLocked(from, relay, req)
	case req.Step == network.RelayReady:
		err = m.admitRelayedLocked(relay, req.Leaf, req.Report)
	default:
		err = fmt.Errorf("relayed join step %d is not one this build takes", req.Step)
	}
	if err != nil {
		ans.Refuse(err)
	}
	m.sendDeskLocked(from, network.MsgRelayAdmit, ans)
}

// relaysWrote reports a path the relays between a question and the link it came on could
// have written: no longer than an artifact travels, each on it once and none nobody.
func relaysWrote(path []link.PeerID, from link.PeerID) bool {
	for i, id := range path {
		if id == 0 || id == from || slices.Contains(path[:i], id) {
			return false
		}
	}
	return len(path) <= parameter.NetworkRelayHopLimit
}

// linkedLocked reports a participant on a link of this run's own.
// Caller MUST hold updateMutex.
func (m *Membership) linkedLocked(id link.PeerID) bool {
	p, ok := m.sessionTransportLocked().(interface{ Peers() []uint32 })
	return ok && slices.Contains(p.Peers(), uint32(id))
}

// relayNonce is one challenge issued to a relay's door, good for one dial's proofs
// for relayNonceLife, so a relay that carries a dial proves nothing itself: the relay
// that asked, and the link it was asked on, whose share it is in (relayedJoin).
type relayNonce struct {
	relay, on link.PeerID
	issued    time.Time // [wall] a handshake's bound
}

// relayNonceLife is how long a challenge waits for its proofs: a dial's connect and
// its ready period.
const relayNonceLife = parameter.NetworkJoinConnectTimeout + parameter.NetworkJoinPressWindow

// relayNoncesKept is a link's share of the challenges outstanding, each held from a
// door's question to its dial's seat: what one door holds at once, in a handshake or
// waiting for a press.
var relayNoncesKept = link.DefaultConfig().MaxHandshakes + link.DefaultConfig().MaxPrepared

// issueRelayNonce makes the challenge a relay's door asks its next dial, sweeping the
// ones that ran out; past the share of the link it is asked on, that relay's own oldest
// there gives way, the link's where it has none, and no other link's.
func (m *Membership) issueRelayNonce(on, relay link.PeerID) string {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	now := time.Now() // [wall]
	if m.relayNonces == nil {
		m.relayNonces = make(map[string]relayNonce)
	}
	held, oldest := 0, ""
	for n, r := range m.relayNonces {
		switch {
		case now.Sub(r.issued) > relayNonceLife:
			delete(m.relayNonces, n)
		case r.on == on:
			held++
			was := m.relayNonces[oldest]
			if own := r.relay == relay; oldest == "" || own && was.relay != relay ||
				own == (was.relay == relay) && r.issued.Before(was.issued) {
				oldest = n
			}
		}
	}
	if held >= relayNoncesKept {
		delete(m.relayNonces, oldest)
	}
	nonce := network.NewNonce()
	m.relayNonces[nonce] = relayNonce{relay: relay, on: on, issued: now}
	return nonce
}

// errChallengeGone refuses a relayed dial whose challenge this run holds no more, or never
// issued: it gave way to a newer (issueRelayNonce), ran out, or was the host's before.
var errChallengeGone = &network.Refusal{Code: network.RefusalStarting,
	Reason: "the challenge the relayed dial answered is held no more"}

// relayedKeys checks the proofs a relay carried on against the challenge this
// coordinator issued its door, spent here, and returns the keys they prove.
func (m *Membership) relayedKeys(relay link.PeerID, req network.RelayJoin) ([]string, error) {
	m.sessionMu.Lock()
	r, ok := m.relayNonces[req.Challenge]
	delete(m.relayNonces, req.Challenge)
	m.sessionMu.Unlock()
	switch {
	case !ok || time.Since(r.issued) > relayNonceLife: // [wall]
		return nil, errChallengeGone
	case r.relay != relay:
		return nil, &network.Refusal{Code: network.RefusalCredential, Reason: "the relayed dial answered another relay's challenge"}
	}
	return network.VerifyProofs(req.Keys, req.Challenge, req.Binding)
}

// relayedJoin is a join a relay carries, from the place it is given until its arrival
// crosses or the place goes back: the relay it came in by, and the link it was asked
// on, which its joins are counted against since a path is its relays' own word. vouched
// says its dial showed a pass of this session's, or took its own place back.
type relayedJoin struct {
	relay, on link.PeerID
	given     time.Time // [wall] a handshake's bound
	vouched   bool
}

// relayedKept is how many joins the relays on one link have on their way in at once: a
// quarter of a full roster, so a link whose joins stall leaves places for the others, and
// a holder that seats a whole session of bots has them all in within playSeat's retries.
const relayedKept = parameter.MaxPlayers / 4

// relayedLife is how long a place given through a relay waits for its arrival. The
// handshake past the offer, the gate's world and its install each take
// NetworkJoinReadyTimeout at most, and the relay's two questions around them one more.
const relayedLife = 4 * parameter.NetworkJoinReadyTimeout

// errRelayBusy refuses a join through a link with relayedKept on their way in already.
var errRelayBusy = &network.Refusal{Code: network.RefusalStarting,
	Reason: "the relay is bringing in as many players as it may at once"}

// assignRelayedLocked gives a join a relay carries its place, by the keys its dial
// proved over the relay's challenge, and keeps the join until its arrival crosses.
// Caller MUST hold updateMutex.
func (m *Membership) assignRelayedLocked(on, relay link.PeerID, req network.RelayJoin) (network.SessionOffer, error) {
	keys, err := m.relayedKeys(relay, req)
	var pass *network.PassBody
	if err == nil && req.Pass != nil {
		pass, err = m.checkPass(req.Pass, keys)
	}
	if err != nil {
		return network.SessionOffer{}, err
	}
	join := relayedJoin{relay: relay, on: on, given: time.Now(), vouched: pass != nil}
	departing := m.departingLocked()
	assign := func() (network.SessionOffer, error) {
		return m.assignFor(m.joinAnchorLocked(), join, departing, keys, req.Seat, pass, nil, m.relaySeatingLocked())
	}
	offer, err := assign()
	if left := m.leftBehindLocked(err); left != 0 {
		departing = append(departing, left)
		offer, err = assign()
	}
	if offer.Assigned != 0 {
		m.sessionMu.Lock()
		if m.relayed == nil {
			m.relayed = make(map[link.PeerID]*relayedJoin)
		}
		_, back := m.returning[offer.Assigned]
		join.vouched = join.vouched || back
		m.relayed[offer.Assigned] = &join
		m.sessionMu.Unlock()
		m.carriedOnLocked(offer.Assigned, relay)
	}
	return offer, m.settleStaleLink(err, m.sessionTransportLocked())
}

// carriedOnLocked names whom a relayed joiner is behind, and so the link its artifacts
// come on, from the moment it is given its place, at the authority and at each relay its
// offer passes on the way down, so nobody else speaks for it first; an answer with no
// place in it names none. Behind 0, as its join is abandoned, nobody does. Caller MUST
// hold updateMutex.
func (m *Membership) carriedOnLocked(leaf, behind link.PeerID) {
	if leaf != 0 {
		m.onNetworkLocked(func(n networkSystem) { n.CarriedOn(uint32(leaf), uint32(behind)) })
	}
}

// relayedOnLocked counts the joins on their way in to a new place on one link; one that
// takes its own back takes none. Caller holds sessionMu.
func (m *roster) relayedOnLocked(on link.PeerID) (n int) {
	for leaf, j := range m.relayed {
		if _, back := m.returning[leaf]; j.on == on && !back {
			n++
		}
	}
	return n
}

// retireRelayedLocked abandons each relayed join out of time, or whose relay, or the
// participant on the link it was asked on, has gone, as that relay would, which may never
// say. Caller MUST hold updateMutex.
func (m *Membership) retireRelayedLocked() {
	late := make(map[link.PeerID]link.PeerID)
	m.sessionMu.Lock()
	gone := func(id link.PeerID) bool {
		_, away := m.awayLocked(id)
		return away || !slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == id })
	}
	for leaf, j := range m.relayed {
		if gone(j.on) || gone(j.relay) || time.Since(j.given) > relayedLife { // [wall]
			late[leaf] = j.relay
		}
	}
	m.sessionMu.Unlock()
	for leaf, relay := range late {
		m.log.Warn("session", "msg", "relayed join out of time", "peer", leaf, "relay", relay)
		m.abandonRelayedLocked(relay, leaf)
	}
}

// relayedSlot is the slot of a participant relay brought in or is bringing, if it is
// one, and its join while its arrival is still to cross. That join says whose it is,
// since a place taken back keeps the holder it left with; a bot in is its holder's, and
// one away is its Wraith's.
func (m *Membership) relayedSlot(relay, leaf link.PeerID) (slot uint8, join *relayedJoin, ok bool) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == leaf })
	if i < 0 {
		return 0, nil, false
	}
	p := m.sessionRoster[i]
	if join = m.relayed[leaf]; join != nil {
		return p.Slot, join, join.relay == relay
	}
	return p.Slot, nil, p.Holder == relay && !p.Away
}

// errUnvouched refuses a person a relay brings in past a gate its door does not ask, whose
// dial showed no pass: at that door's seat, and at the authority, whatever the relay says.
var errUnvouched = &network.Refusal{Code: network.RefusalSignIn,
	Reason: "the relay's door takes a pass alone in this session, and the dial showed none; join at the host's door"}

// passAlone reports a gate relay's door does not ask for, so that a newcomer it brings in
// shows a pass: the site's ticket, which no relay checks, at this run's doors or those of
// the one it took the session over from, or a passphrase set since that relay's offer.
func (m *Membership) passAlone(relay link.PeerID) bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.passAloneLocked(relay)
}

// passAloneLocked is passAlone for a caller holding sessionMu.
func (m *Membership) passAloneLocked(relay link.PeerID) bool {
	door, offered := m.offered[relay]
	return m.gatedLocked() && (m.doorVerifierLocked() == nil || offered && door != m.door)
}

// admitRelayedLocked crosses the arrival of a participant that installed its relay's
// world, which spends its join. Its report settles what the assignment only guessed: a
// bot keeps the relay as its holder, a person holds nothing and may declare an address,
// and is not the relay's to vouch for (passAlone). Caller MUST hold updateMutex.
func (m *Membership) admitRelayedLocked(relay, leaf link.PeerID, report network.JoinerReport) error {
	slot, join, ok := m.relayedSlot(relay, leaf)
	if !ok || join == nil {
		return fmt.Errorf("participant %d is not joining through participant %d", leaf, relay)
	}
	if report.Holder == 0 && !join.vouched && m.passAlone(relay) {
		return errUnvouched
	}
	if err := m.noteJoinerReport(leaf, report, 0, relay); err != nil {
		return err
	}
	m.crossArrivalLocked(leaf, slot)
	m.log.Info("session", "msg", "relayed participant admitted", "peer", leaf, "relay", relay, "slot", slot)
	return nil
}

// abandonRelayedLocked retires a failed relayed join as the barrier holds it, not as
// the holder guessed: a place taken back and not yet crossed in goes back to its
// Wraith, an identity never crossed in to the pool at once, as a direct joiner's does,
// since a new game drops a dismissal with no cursor to remove and the place would
// stay taken, and one that crossed in is dismissed. Caller MUST hold updateMutex.
func (m *Membership) abandonRelayedLocked(relay, leaf link.PeerID) {
	slot, _, ok := m.relayedSlot(relay, leaf)
	if !ok {
		return
	}
	m.carriedOnLocked(leaf, 0)
	if m.giveBack(leaf) {
		return
	}
	crossed := true
	m.onNetworkLocked(func(n networkSystem) { crossed = n.CrossedIn(uint32(leaf)) })
	if !crossed {
		m.leaveRoster(leaf, true)
		return
	}
	m.pushDepartureLocked(event.ParticipantDepartedPayload{Participant: uint32(leaf), Slot: slot, Dismissed: true},
		core.DomainPlayer)
}
