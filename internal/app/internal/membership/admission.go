package membership

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
)

// errSessionHandoff refuses a join that arrived while the session was electing a
// new authority. A joiner retries against the authority that emerges: half-admitting
// it into a term that is about to end is the one outcome that would leave a
// participant in a session nobody owns.
var errSessionHandoff = &network.Refusal{Code: network.RefusalHandoff, Reason: "session authority is changing"}

// errNotHosting refuses a join at the port of a guest that does not author its
// session: only the participant holding the term admits anybody.
var errNotHosting = &network.Refusal{Code: network.RefusalUnknown, Reason: "this participant does not host its session"}

// errSessionStarting refuses a dial that lands in the window between the startup
// lobby closing and the mid-run gate opening, which a dialer retries for the same
// reason it retries errSessionHandoff.
var errSessionStarting = &network.Refusal{Code: network.RefusalStarting, Reason: "session is starting"}

// sessionEnding refuses a dial at a session that is ending: its host is leaving it,
// or an allocated host drains on a termination signal, as an update takes it down,
// or has expired. Unlike errSessionStarting it is never retried, and vif-router
// gives a join to a draining pod the same answer without reaching it.
func sessionEnding(why string) error {
	return &network.Refusal{Code: network.RefusalEnding, Reason: "session is ending: " + why}
}

// sessionAcceptor is the join handshake this run serves as its session's coordinator:
// at a door, which asks a dial the session's credential, and on its bots' in-process
// streams, which are the run's own and ask none, a pass included: its bots keep theirs
// between them, and a pass seats one. admit takes or refuses a dial before anything is
// allocated for it.
func (m *Membership) sessionAcceptor(admit func(net.Addr) error, door bool) func(net.Conn) (link.PeerID, error) {
	c := network.Coordinator{
		Preview: m.previewParticipant,
		Assign:  m.assignParticipant,
		Release: m.releaseParticipant,
		Admit:   admit,
		Report: func(id link.PeerID, r network.JoinerReport) error {
			return m.noteJoinerReport(id, r, m.wayHolder(door))
		},
		Prepared:    m.showJoinerPrepared,
		Name:        m.cfg.SessionName,
		Authority:   m.firstTermKey,
		Binding:     network.LeafBinding(m.cfg.TLS),
		Scenario:    m.scenarioBody,
		PressWindow: m.wiring.ReadyPeriod,
	}
	if door {
		c.Passphrase, c.Gated, c.Pass = m.passphraseDoor, m.gated, m.checkPass
		c.Ticket, c.Leaves = m.ticketHook(network.AdmitPlay), m.ticketLeaves()
	}
	return network.HostAcceptor(c, network.DefaultConfig().ConnectTimeout)
}

// wayHolder is the holder a joiner names on the way it came in by: none at a door, this
// run on a stream of its own bots'. It is read as the report arrives, since seatLink
// builds a stream's acceptor under the world lock.
func (m *Membership) wayHolder(door bool) link.PeerID {
	if door {
		return 0
	}
	return link.PeerID(m.localParticipant())
}

// showJoinerPrepared tells this run's player who is about to join: a dialer whose
// world is built and whose player has the ready period to press in. Nothing stands
// for it on the map, since its place is assigned at the press.
func (m *Membership) showJoinerPrepared(addr net.Addr) {
	m.ctx.SetStatusMessage("A player at "+addr.String()+" is ready to join; waiting for their press", parameter.StatusNotice)
}

// admitHosted is a guest's port admitting a dial: it does once this run holds the
// term, or while its player relays for others, when a dropped guest rejoins its host
// through this run as at a -relay door; both spend the budget a host's door does,
// and while the term moves it refuses as that door would.
func (m *Membership) admitHosted(addr net.Addr) error {
	switch st := m.authority.State(); {
	case st.Migrating:
		return errSessionHandoff
	case st.Authoring(), st.Term > 0 && !st.Fork && m.ctx.Relaying.Load():
		return m.admissions.Admit(addr)
	}
	return errNotHosting
}

// Serve only the immutable scenario this run holds; another scenario needs a new run.
// Deflating it is most of what a request costs, so its handshakes share one body.
func (m *Membership) scenarioBody(digest string) ([]byte, error) {
	if digest != m.scenario.Digest() {
		return nil, fmt.Errorf("this session plays %s (%s), not %s",
			m.scenario.Shown(), m.scenario.Short(), shortDigest(digest))
	}
	d := &m.deflated
	d.once.Do(func() { d.body, d.err = m.scenario.MarshalCompressed() })
	if d.err != nil {
		return nil, d.err
	}
	m.log.Info("app", "msg", "scenario served",
		"scenario", m.scenario.Name, "digest", m.scenario.Short(), "bytes", len(d.body))
	return d.body, nil
}

// shortDigest trims a digest for a message; one from a peer may be anything at all.
func shortDigest(d string) string { return cmp.Or(link.PlainLine(d, 12), "nothing") }

// errNotItsHolder refuses a joiner naming a holder its way in does not stand for.
var errNotItsHolder = errors.New("a bot joins through its own holder, and advertises no listener")

// noteJoinerReport records whose bot a joiner is before it can enter the lobby or the
// running roster. Its holder is one of holders, those its way in stands for (wayHolder)
// and not the joiner's to choose, since a bot leaves with the player it is held by.
func (m *Membership) noteJoinerReport(id link.PeerID, report network.JoinerReport, holders ...link.PeerID) error {
	if !slices.Contains(holders, report.Holder) {
		return errNotItsHolder
	}
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	// A bot's own run is refused here as a seat is where it is added, for good
	if err := botRefused(*m.scenario); err != nil && (report.Bot || report.Holder != 0) {
		return &network.Refusal{Code: network.RefusalNoSeat, Reason: err.Error()}
	}
	if err := m.reportLocked(id, report); err != nil {
		return err
	}
	m.reach.NoteDeclared(id, report)
	m.log.Info("admit", "msg", "peer admitted", "peer", uint64(id), "holder", uint64(report.Holder),
		"remote", link.PlainLine(report.Remote, link.PlainLineMax), "declared", link.PlainLine(report.Listen, link.PlainLineMax))
	return nil
}

// previewParticipant is what a dial is shown while it prepares: the offer its seat
// would carry, naming nobody. It refuses what the seat would refuse with nothing
// allocated, and a full session only when no key the dial proved holds a place in
// it and no player who left holds one: whether a place is taken back or given up is
// the seat's to settle, so a dial that never seats moves nobody.
func (m *Membership) previewParticipant(a network.Admission) (network.SessionOffer, error) {
	return m.previewSeat(a, seatAnyone)
}

// previewSeat is previewParticipant at a door that seats as seats says.
func (m *Membership) previewSeat(a network.Admission, seats seating) (network.SessionOffer, error) {
	anchor := m.JoinAnchor()
	m.passphraseDoor() // whose verifier the offer carries, derived off the lock it is written under
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if err := m.refusedLocked(seats == seatKept); err != nil {
		return network.SessionOffer{}, err
	}
	if k := m.keptOutLocked(a.Keys()); k != "" {
		return network.SessionOffer{}, m.droppedRefusalLocked(k)
	}
	if seats == seatKept && !m.holdsPersonLocked(a.Keys()) {
		return network.SessionOffer{}, errNotReturning
	}
	// Counted as the seat counts it, the coordinator's own entry among them, with no
	// roster opened for a dial that may never seat (openRosterLocked).
	if max(m.sizeLocked(), 1) > m.SessionCapacity() && !m.holdsPlaceLocked(a.Keys()) && !m.mayYieldLocked() {
		return network.SessionOffer{}, m.fullLocked()
	}
	return handshake(m.offerLocked(anchor, 0)), nil
}

// handshake is o as a dial reads it before it holds a place, in its preview and at
// its seat: with no chain, which is where its players listen. That comes with the
// start gate, to a run whose build this one checked and whose place is taken.
func handshake(o network.SessionOffer) network.SessionOffer {
	o.Chain = nil
	return o
}

// assignParticipant allocates the next identity, or the place a key the dialer
// proved waits under, and returns the offer carrying it. One call per accepted
// connection: the roster is the lobby so far, and the roster a participant actually
// builds from arrives later, at the start gate.
func (m *Membership) assignParticipant(a network.Admission) (network.SessionOffer, error) {
	return m.assignWith(a, seatAnyone)
}

// seating is whom a way in seats: anyone the session has room for, or a kept place alone,
// under its key: a person's at a fork's -relay door (returnAcceptor), and their bots' too
// through one of the players it kept (relaySeatingLocked).
type seating uint8

const (
	seatAnyone seating = iota
	seatKept
)

// assignWith is assignParticipant at a door that seats as seats says.
func (m *Membership) assignWith(a network.Admission, seats seating) (network.SessionOffer, error) {
	var anchor event.JoinAnchor
	var departing []uint32
	m.world.RunSafe(func() { anchor, departing = m.joinAnchorLocked(), m.departingLocked() })
	assign := func() (network.SessionOffer, error) {
		return m.assignFor(anchor, relayedJoin{}, departing, a.Keys(), a.Seat, a.Pass, a.Ticket, seats)
	}
	o, err := assign()
	var left uint32
	if err != nil {
		m.world.RunSafe(func() { left = m.leftBehindLocked(err) })
	}
	if left != 0 {
		departing = append(departing, left)
		o, err = assign()
	}
	return o, m.settleStaleLink(err, m.SessionTransport())
}

// leftBehindLocked is whose place, refused a dial as linked still (err), a relay carried and
// no link here leads to, that one gone or back on another run, zero for none: the key asking is
// its player's, so its departure crosses now, with no silence window to pass first, and the
// dial takes the place as a departing one's. Caller MUST hold updateMutex.
func (m *Membership) leftBehindLocked(err error) (id uint32) {
	var s *staleLink
	if !errors.As(err, &s) {
		return 0
	}
	m.onNetworkLocked(func(n networkSystem) {
		if n.LeftBehind(uint32(s.id)) {
			id = uint32(s.id)
			m.log.Info("session", "msg", "place nobody carries given up for its returning player", "peer", uint64(s.id))
		}
	})
	return id
}

// seatKeys is the keys a seat's place is found among, of those its dial proved, in its
// order: all of them; the one it chose, behind its first, which a new place goes under;
// or its first alone, for a new place.
func seatKeys(keys []string, seat network.SeatChoice) []string {
	switch {
	case len(keys) == 0:
	case seat.New:
		return keys[:1]
	case seat.Take != "" && slices.Contains(keys, seat.Take):
		return []string{keys[0], seat.Take}
	}
	return keys
}

// departingLocked is each participant whose departure a held session has crossed and
// reaches no tick to apply: away to the door already, so its key takes its place
// back held (NetworkSystem.Departing). Caller MUST hold updateMutex.
func (m *Membership) departingLocked() (departing []uint32) {
	if !m.ctx.TimeCtl.Held() {
		return nil
	}
	m.onNetworkLocked(func(n networkSystem) { departing = n.Departing() })
	return departing
}

// staleLink refuses a dial whose key holds a place still linked: whoever proves the
// key is its player, and the link either one it left that the host has not yet seen
// go, or another run of that player's playing there (settleStaleLink).
type staleLink struct {
	id link.PeerID
	*network.Refusal
}

func (s *staleLink) Unwrap() error { return s.Refusal }

// errPlaceInUse refuses a dial whose key holds a place whose link answers: another
// run of the player's plays there, which no retry of this dial moves; a run redialing
// its own place dials again all the same (redialEnds).
var errPlaceInUse = &network.Refusal{Code: network.RefusalInUse, Reason: "this player's place is in use by another of their runs"}

// settleStaleLink is the refusal a dial a place still linked refused is given. A link
// that stopped (NetworkProbeLostAfter, so jitter closes none) is one its player left,
// closed so its departure crosses and the retry takes the place back; one that answers
// refuses the dial as in use; a place held through a relay waits for that relay, while it
// stands, to see its link go (leftBehindLocked).
func (m *Membership) settleStaleLink(err error, port engine.NetworkPort) error {
	var s *staleLink
	p, ok := port.(engine.PeerDroppingPort)
	if !ok || !errors.As(err, &s) {
		return err
	}
	if heard, linked := p.Heard(uint32(s.id)); linked && time.Since(heard) <= parameter.NetworkProbeLostAfter { // [wall] a link's
		return errPlaceInUse
	}
	if p.Disconnect(uint32(s.id)) {
		m.log.Info("session", "msg", "stale link closed for a returning player", "peer", uint64(s.id))
	}
	return err
}

// assignFor is the allocation itself. A key among those proved takes back the place its
// Wraith keeps, a full session's too, or one of the departing its held session has yet to
// turn; the first is the one a new place is held under, at a door that seats anyone. Only
// a new place is refused for its pass (passTakenLocked) or its relay's share (via, zero
// at a door of this run's own). Caller must not hold sessionMu.
func (m *Membership) assignFor(anchor event.JoinAnchor, via relayedJoin, departing []uint32, proved []string, seat network.SeatChoice, shown *network.PassBody, ticket *network.TicketBody, seats seating) (network.SessionOffer, error) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	returning := seats == seatKept && via.relay == 0 // at the door itself
	if err := m.refusedLocked(returning); err != nil {
		return network.SessionOffer{}, err
	}
	if k := m.keptOutLocked(proved); k != "" {
		return network.SessionOffer{}, m.droppedRefusalLocked(k)
	}
	account, name := accountOf(shown, ticket)
	if m.accountOutLocked(account) {
		return network.SessionOffer{}, &network.Refusal{Code: network.RefusalDropped, Reason: "this account was dropped from the session"}
	}
	keys := seatKeys(proved, seat)

	limit := m.SessionCapacity() + 1
	m.openRosterLocked()
	// A bot's holder is recorded now, because the bot never reports to this instance.
	holder := via.relay
	if holder != 0 {
		if p, in := m.entryLocked(holder); !in || p.Holder != 0 {
			return network.SessionOffer{}, errors.New("a bot's holder must be a participant that is not itself a bot")
		}
	}
	if entry, err := m.keyedLocked(keys, holder, m.authorityID(), departing, returning); err != nil || entry.ID != 0 {
		if err != nil {
			return network.SessionOffer{}, err
		}
		if account != "" {
			entry = m.attestLocked(entry.ID, account, name)
		}
		m.sessionOffer = m.offerLocked(anchor, entry.ID)
		offer := handshake(m.sessionOffer)
		offer.Pass = m.issuePassLocked(entry, shown)
		return offer, offer.Validate()
	}
	if seats != seatAnyone {
		return network.SessionOffer{}, errNotReturning
	}
	pass := "" // an open session asks for none
	if shown != nil && m.gatedLocked() {
		pass = network.EncodeKey(shown.Key)
	}
	if err := m.passTakenLocked(pass, departing); err != nil {
		return network.SessionOffer{}, err
	}
	if holder != 0 && m.relayedOnLocked(via.on) >= relayedKept {
		return network.SessionOffer{}, errRelayBusy
	}
	freed := seat.New && m.giveUpLocked(proved, seat.Drop)
	if m.sizeLocked() >= limit {
		// The room its own place leaves is its retry's, before any other player's is asked for
		if freed || m.mayYieldLocked() && m.yieldLocked() {
			return network.SessionOffer{}, &network.Refusal{Code: network.RefusalYielding,
				Reason: "session is full, and a player who left is giving up a place"}
		}
		return network.SessionOffer{}, m.fullLocked()
	}
	assigned := m.nextParticipantLocked(m.sessionChain())
	if assigned.ID == 0 {
		return network.SessionOffer{}, errSessionHandoff
	}
	assigned.Holder, assigned.Bot, assigned.Account, assigned.Name = holder, holder != 0, account, name
	if len(keys) > 0 {
		assigned.Key = keys[0]
	}
	m.seatLocked(assigned)
	m.notePassLocked(pass, assigned.Key)

	m.sessionOffer = m.offerLocked(anchor, assigned.ID)
	offer := handshake(m.sessionOffer)
	offer.Pass = m.issuePassLocked(assigned, shown)
	return offer, offer.Validate()
}

// accountOf is the account and name an admission attests: the ticket's, the site's
// word, else the pass's, which carried a ticket's on; none for an anonymous dial.
func accountOf(shown *network.PassBody, ticket *network.TicketBody) (account, name string) {
	switch {
	case ticket != nil && strings.HasPrefix(ticket.Subject, "acct:"):
		return strings.TrimPrefix(ticket.Subject, "acct:"), ticket.Name
	case shown != nil && shown.Account != "":
		return shown.Account, shown.Name
	}
	return "", ""
}

// checkPass is the door's answer to a pass a dial showed (Coordinator.Pass): good
// under the key of the term it names, this session's, to play, as every door that
// takes one seats a player, over a key the dial proved and not kept out; or the
// refusal, which says no more than the dial showed.
func (m *Membership) checkPass(shown *network.Signed, keys []string) (*network.PassBody, error) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	termKeys := m.termKeysLocked()
	termKey := func(t network.AuthorityTerm) []byte { return network.TermKey(termKeys, t) }
	body, err := network.VerifyPass(shown, termKey, time.Now()) // [wall] the pass's window
	if err != nil {
		return nil, &network.Refusal{Code: network.RefusalCredential, Reason: "the pass shown was refused: " + err.Error()}
	}
	key := network.EncodeKey(body.Key)
	switch {
	case len(termKeys) == 0 || network.EncodeKey(body.Authority) != network.SessionKey(termKeys):
		return nil, &network.Refusal{Code: network.RefusalCredential, Reason: "the pass shown is another session's"}
	case body.Kind != network.AdmitPlay:
		return nil, &network.Refusal{Code: network.RefusalCredential, Reason: fmt.Sprintf("the pass shown is to %s, and this door is to %s", body.Kind, network.AdmitPlay)}
	case !slices.Contains(keys, key):
		return nil, &network.Refusal{Code: network.RefusalCredential, Reason: "the pass shown names a key the dial did not prove"}
	case m.keptOutLocked([]string{key}) != "" || m.accountOutLocked(body.Account):
		return nil, m.droppedRefusalLocked(key)
	}
	return &body, nil
}

// issuePassLocked is the pass the seat gives the dial for entry's place, signed under
// this term by the key this run holds; none when the dial showed one for it still fresh
// (Renewable), when this run has nothing to sign with, or for a place a relay holds whose
// dial showed none where passes alone are taken: nobody vouched for it yet
// (admitRelayedLocked). Caller holds sessionMu.
func (m *Membership) issuePassLocked(entry network.RosterEntry, shown *network.PassBody) *network.Signed {
	termKeys := m.termKeysLocked()
	term := max(m.authorityTerm(), network.FirstTerm)
	now := time.Now() // [wall] the pass's window
	switch {
	case entry.Key == "" || len(termKeys) == 0:
		return nil
	case shown != nil && shown.Term == term && network.EncodeKey(shown.Key) == entry.Key && !shown.Renewable(now),
		shown == nil && entry.Holder != 0 && m.passAloneLocked(entry.Holder):
		return nil
	}
	body := network.PassBody{Session: m.cfg.SessionName, Authority: network.DecodeKey(network.SessionKey(termKeys)),
		Key: network.DecodeKey(entry.Key), Kind: network.AdmitPlay, Term: term, Account: entry.Account, Name: entry.Name}
	s, err := network.SignPass(m.LocalKey(), body, now, 0)
	if err != nil {
		m.log.Warn("session", "msg", "pass not issued", "peer", uint64(entry.ID), "error", err.Error())
		return nil
	}
	return s
}

// refusedLocked is why this session takes no dial now, whoever dials: what a preview
// and a seat both refuse before anything is allocated; returning is a dial at a fork's
// -relay door (returnAcceptor). Caller holds sessionMu.
func (m *Membership) refusedLocked(returning bool) error {
	// A dial mid-succession is refused: the offer would name a term that is about to
	// end, so the participant would hold a roster slot the successor's record does
	// not carry. The refusal is distinguishable, so the joiner retries against
	// whatever authority emerges.
	if m.authority != nil && m.authority.Migrating() {
		return errSessionHandoff
	}
	// The same refusal for the same reason, one window earlier. Between the lobby
	// closing on its roster and the mid-run gate being armed there is no gate that
	// can serve a dial: the lobby's has already sent its offers, and the mid-run
	// one waits for a capture a clock that has not started never reaches. A dialer
	// admitted there would hold an identity and wait for a start it is not in.
	if m.lobbyClosing.Load() {
		return errSessionStarting
	}
	// An offer carries the credential :host is deriving, and waits for it here rather than
	// deriving one more under this lock.
	if m.opening != nil && m.door == nil {
		return errSessionStarting
	}
	// A dial while this run leaves its session would be offered a term that ends with
	// it, on a door about to shut; its bots go back in once the run has left. A fork's
	// -relay door opens before the session it left has closed, which is what drops the
	// links of the players it takes back, so each retries until that is done.
	if m.leaving.Load() && returning {
		return errSessionStarting
	}
	if m.leaving.Load() {
		return sessionEnding("its host is leaving it")
	}
	// A draining or expired session refuses before it allocates anything. The
	// roster slot, the identity and the capture that would follow are all work
	// spent on a participant this process is about to stop authoring for, and the
	// refusal is what makes a drain a drain rather than a slower shutdown.
	if st := m.life.State(time.Now()); !st.Admit {
		return sessionEnding(st.Reason)
	}
	return nil
}

// fullLocked is the refusal of a dial a full session has no place for, for good where
// its one seat is the host's. Caller holds sessionMu.
func (m *Membership) fullLocked() error {
	if m.SessionCapacity() == 0 {
		return &network.Refusal{Code: network.RefusalNoSeat, Reason: m.oneSeat() + ", so others can only spectate"}
	}
	reason := fmt.Sprintf("session is full at %d participant(s)", m.playerCapacity())
	if m.scenario.MaxPlayers <= 1 {
		reason = m.oneSeat()
	}
	return &network.Refusal{Code: network.RefusalFull, Reason: reason}
}

// oneSeat names what seats a single player: the scenario, or this session's -players
func (m *Membership) oneSeat() string {
	if m.scenario.MaxPlayers <= 1 {
		return "scenario " + m.scenario.Shown() + " seats one player"
	}
	return "this session seats one player"
}

// PlaceWaits reports whether a place waits for a participant away and not coming
// back, which a full session's door still seats a dial on: its player's, as a
// reloaded page dials back with, and past a session's one place a newcomer's. What
// the readiness probe reads beside the room left.
func (m *Membership) PlaceWaits() bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.awayPlaceLocked()
}

// Admits reports whether a dial would be given a place now in a session holding
// guests of capacity, life being the run's lifetime as last read: the lobby is not
// closing, a seat is free or a place waits for a participant away, and the lifetime
// admits. The probe's readiness is this and a live clock.
func (m *Membership) Admits(life lifecycle.State, guests, capacity int) bool {
	return life.Admit && !m.LobbyClosing() && (guests < capacity || m.PlaceWaits())
}

// yieldsPlaces reports whether a full session gives a newcomer the place of a
// participant away: never a session's one place, which waits for its own player's
// key, so no stranger or bot takes a solo game from a player reloading.
func (m *Membership) yieldsPlaces() bool { return m.playerCapacity() > 1 }

// mayYieldLocked reports whether yieldLocked would find a place on its way, asking
// nothing (yieldsPlaces). Caller holds sessionMu.
func (m *Membership) mayYieldLocked() bool {
	return m.yieldsPlaces() && m.awayPlaceLocked()
}

// DoorErrors is where the port this run takes joins at reports a dial it refused or
// lost, nil for a run with none; the loop shows each, as a lobby does, since only
// the log heard a playing host's.
func (m *Membership) DoorErrors() <-chan error {
	port := m.joinPort()
	if port == nil {
		return nil
	}
	return port.Errors()
}

// PortReport is what a run's player is told of a port's report: a dial its door refused,
// a link it closed for what that sent, or a dial it lost.
func PortReport(err error) string {
	var refused *network.Refusal
	switch {
	case errors.As(err, &refused):
		return "Refused a join: " + refused.Reason
	case errors.Is(err, link.ErrPastShare):
		return "Link closed: " + err.Error()
	}
	return "A join failed: " + err.Error()
}

// logSessionError is where a port reports a dial its run's doors refused or lost, a door
// that failed or a link it closed for what it sent: that run's record, under admit, since
// the error names an address or a participant. An address past its budget has a line and a
// count a window. The port hands each error to Errors too, which only shows it.
func logSessionError(log *vlog.Log) func(error) {
	counted := budgetTally(log)
	return func(err error) {
		switch {
		case err == nil || counted(err):
		case errors.Is(err, link.ErrPastShare):
			log.Warn("admit", "msg", "link closed", "error", err.Error())
		default:
			log.Warn("admit", "msg", "dial not admitted", "error", err.Error())
		}
	}
}

// budgetTally reports a dial past its address's budget whose refusal this window has
// written already, and counts it: the window's end logs how many it turned away.
func budgetTally(log *vlog.Log) func(error) bool {
	spent := link.NewTally(parameter.NetworkAdmitWindow, parameter.NetworkAdmitTracked)
	return func(err error) bool {
		var refused *network.Refusal
		if !errors.As(err, &refused) || refused.Code != network.RefusalBudget {
			return false
		}
		// A ticketed door charges whom the ticket names, which the error does not: its
		// refusals are told apart by what was charged.
		from := link.NameKey(refused.Reason)
		if dial, ok := errors.AsType[*network.DialError](err); ok {
			from = link.AddrKey(dial.Addr)
		}
		return !spent.First(from, func(n int) {
			log.Warn("admit", "msg", "dials not admitted", "reason", refused.Reason, "more", n)
		})
	}
}
