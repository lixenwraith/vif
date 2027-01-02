package membership

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	link "github.com/lixenwraith/vif/pkg/network"
)

// SessionCapacity is how many guests this host will ever hold, excluding itself:
// `-players` and the scenario's max_players are ceilings only, the lower holding, and
// unset `-players` means the whole roster; what the lobby waits for is lobbyQuorum.
// The subtraction is the one difference between the shapes: an interactive host holds
// a cursor itself, a dedicated one a roster entry and no slot on the map.
func (m *Membership) SessionCapacity() int {
	n := m.playersSet()
	if n <= 0 {
		n = parameter.MaxPlayers
	}
	n = min(n, m.scenario.MaxPlayers)
	if m.run.Mode().Serves() {
		return n
	}
	return n - 1
}

// playersSet is the `-players` this run's session was opened with, zero for none:
// its own as that session's host, else the one the offer it joined on carried.
func (m *Membership) playersSet() int { return cmp.Or(m.cfg.Participants, m.wiring.SessionPlayers) }

// playerCapacity is the cursor ceiling `-players` names. SessionCapacity is its
// guest half; an interactive host drives the one that is left, a dedicated one
// drives none.
func (m *Membership) playerCapacity() int {
	if m.run.Mode().Serves() {
		return m.SessionCapacity()
	}
	return m.SessionCapacity() + 1
}

// GuestCount is how many guests the roster currently holds. The coordinator of a
// dedicated host holds a roster entry and no cursor, so it is subtracted: a session
// consisting only of its coordinator is an empty one, which is the reading both the
// readiness probe and the lifetime policy need.
func (m *Membership) GuestCount() int {
	guests, _ := m.RosterGuests()
	return guests
}

// RosterGuests is GuestCount and, from the same read, how many of those guests are
// bots: entries a participant holds.
func (m *Membership) RosterGuests() (guests, bots int) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.guestsLocked()
}

// GuestsPresent is how many of the guests are here: not one whose place waits for
// it, unless a dial is taking it back, nor a bot whose holder's does. What the
// lifetime policy counts, so an emptied session's grace runs beside its last place's
// wait and not after it.
func (m *Membership) GuestsPresent() int {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.presentLocked()
}

// rosterPlayers is how many players, bots counted, this run's session holds: its
// guests, and its own cursor unless it is a dedicated host.
func (m *Membership) rosterPlayers() int {
	if m.run.Mode().Serves() {
		return m.GuestCount()
	}
	return m.GuestCount() + 1
}

// PlayersFit refuses a scenario this run cannot play: a `-players` ceiling under
// its min_players, or a session already holding more than its max_players.
func (m *Membership) PlayersFit(sc resource.Scenario) error {
	if n := m.playersSet(); n > 0 && n < sc.MinPlayers {
		return fmt.Errorf("-players %d is below scenario %s's min_players %d", n, sc.Shown(), sc.MinPlayers)
	}
	if n := m.rosterPlayers(); n > sc.MaxPlayers {
		return fmt.Errorf("scenario %s seats at most %d player(s), bots counted; this session has %d", sc.Shown(), sc.MaxPlayers, n)
	}
	return nil
}

// hostSlot is the roster slot this instance takes for itself: the first one on an
// ordinary host, and none at all on a dedicated one.
func (m *Membership) hostSlot() uint8 {
	if m.run.Mode().Serves() {
		return parameter.NoPlayerSlot
	}
	return 0
}

// termKeysLocked is the authority key of each term since the first, as the session
// carries them; before its first offer, the one this run opens it under. Caller
// holds sessionMu.
func (m *Membership) termKeysLocked() []string {
	if m.authority != nil {
		if keys := m.authority.TermKeys(); len(keys) != 0 {
			return keys
		}
	}
	if p, in := m.entryLocked(m.authorityID()); in && p.Key != "" {
		return []string{p.Key}
	}
	return nil
}

// firstTermKey is the session's identity a pass names, its first authority key as
// the roster carries it (Coordinator.Authority, network.SessionKey); empty before a
// session has one, which is a door that takes no pass.
func (m *Membership) firstTermKey() string {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return network.SessionKey(m.termKeysLocked())
}

// openRosterLocked starts the roster with this run's own entry, which carries the
// key it signs under and comes back under should a successor take its session.
// Caller holds sessionMu.
func (m *Membership) openRosterLocked() {
	if m.sizeLocked() == 0 {
		m.seatLocked(network.RosterEntry{ID: engine.CoordinatorParticipant, Slot: m.hostSlot(), Bot: m.wiring.Bot, Key: m.ownKey()})
	}
}

// ownKey is the key this run holds its place under, as the roster carries it, made
// when a session it opens first names it; a dedicated host's lives with its process,
// since it has no place to come back to.
func (m *Membership) ownKey() string {
	p := m.place.Load()
	if p == nil {
		k := network.NewKey() // the session's first authority key, which names it
		p = m.places.issue(m.wiring.Holder != 0, k, nil, m.hostSlot(), k.ID())
		m.place.Store(p)
	}
	return p.id()
}

// LocalKey is the key this run holds its place under, or lent its redial to prove,
// which signs its peer links and succession messages; empty before it is in a session.
func (m *Membership) LocalKey() network.Key {
	if p := cmp.Or(m.place.Load(), m.lent.Load()); p != nil {
		return p.Key
	}
	return network.Key{}
}

// offerLocked builds the offer addressed to one participant. Caller holds sessionMu,
// which is why the anchor is passed in rather than read here: JoinAnchor takes the
// world lock, and a departure released from under that lock takes sessionMu.
func (m *Membership) offerLocked(anchor event.JoinAnchor, assigned link.PeerID) network.SessionOffer {
	term := m.authorityTerm()
	if term == 0 {
		term = network.FirstTerm
	}
	verifier := m.doorVerifierLocked()
	if assigned != 0 { // a preview is nobody's
		if m.offered == nil {
			m.offered = make(map[link.PeerID]*network.PassphraseDoor)
		}
		m.offered[assigned] = m.door
	}
	return network.SessionOffer{
		Anchor:   anchor,
		Host:     m.authorityID(),
		Assigned: assigned,
		Term:     term,
		Roster:   m.entriesLocked(),
		// A joiner adopts the chain whole: candidate list and address book in one,
		// and the term keys and keep-out list with it, as a successor's doors need.
		Chain:          m.sessionChain(),
		TermKeys:       m.termKeysLocked(),
		KeepOut:        m.keepOutLocked(),
		Gated:          m.gatedLocked(),
		Door:           verifier,
		FixedAuthority: m.fixedAuthority(),
		Players:        m.playersSet(),
		NoCheats:       m.cfg.NoCheats || m.wiring.SessionNoCheats,
		// Derived from the anchor this offer carries rather than read again, so
		// what the coordinator later compares a joiner's report against is exactly
		// what it offered — a reset between the two cannot turn a valid join into a
		// mismatch or the reverse.
		Identity: IdentityFromAnchor(anchor),
	}
}

// fixedAuthority is whether the session this run offers pins its authority: the
// session's own word once it is in one, which a guest that took it over holds from
// the offer it joined on, and this run's policy for the one a lobby is opening.
func (m *Membership) fixedAuthority() bool {
	if m.authorityTerm() != 0 {
		return m.authority.Fixed()
	}
	return !m.cfg.Migrate
}

// SessionTransport returns the attached endpoint, nil when this run has none. The
// question is whether a transport exists, not whether a peer is on it: a host
// waiting alone is in a session and a second :host would open a second one.
func (m *Membership) SessionTransport() engine.NetworkPort {
	var port engine.NetworkPort
	m.world.RunSafe(func() { port = m.sessionTransportLocked() })
	return port
}

// sessionTransportLocked is the same read for a caller that holds the world lock.
// Caller MUST hold updateMutex.
func (m *Membership) sessionTransportLocked() engine.NetworkPort {
	if r := m.world.Resources.Network; r != nil {
		return r.Port
	}
	return nil
}

// socketPort returns the concrete startup endpoint contributed by NetworkService.
func (m *Membership) socketPort() (*link.SocketPort, error) {
	if m.networkSvc == nil || m.networkSvc.Port() == nil {
		return nil, errors.New("network session has no socket port")
	}
	return m.networkSvc.Port(), nil
}

// joinPort is the port this run takes joins at now: the one it opened a session on,
// after :host or a fork, else its service's, which it joined with or serves from;
// nil with neither.
func (m *Membership) joinPort() *link.SocketPort {
	m.sessionMu.Lock()
	port := m.midRunPort
	m.sessionMu.Unlock()
	if port == nil {
		port, _ = m.socketPort()
	}
	return port
}

// ActivateNetworkSession closes the crossing window before terminal input is read,
// and opens the relay address once the session it serves exists.
func (m *Membership) ActivateNetworkSession() {
	m.world.RunSafe(m.ActivateNetworkSessionLocked)
	m.serveRelay()
}

// ActivateNetworkSessionLocked is the same for a caller that already holds the
// world lock. Caller MUST hold updateMutex.
func (m *Membership) ActivateNetworkSessionLocked() {
	m.onNetworkLocked(networkSystem.ActivateSession)
}

// AssignedParticipant is the identity the offer assigned this run, which a world it
// writes before its transport attaches is recorded as.
func (m *Membership) AssignedParticipant() uint32 { return uint32(m.currentOffer().Assigned) }

// currentOffer is the one this run joined or opened its session on, as it stands now.
func (m *Membership) currentOffer() network.SessionOffer {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.sessionOffer
}

// BarrierLocked reports whether this run's crossing barrier owns its crossings.
// Caller MUST hold updateMutex.
func (m *Membership) BarrierLocked() (active bool) {
	m.onNetworkLocked(func(n networkSystem) { active = n.BarrierActive() })
	return active
}
