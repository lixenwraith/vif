package membership

import (
	"cmp"
	"errors"
	"net"

	"github.com/lixenwraith/auth"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// SetPassphrase sets what this run's doors take, which its dials show a door that
// asks: the phrase given, one made for "new" or none, which BeginHosting shows, or
// nothing for "off", which forgets the phrase and any gate the run carried on. A run in
// a session others hold keeps the one every door of that session takes.
func (c Control) SetPassphrase(phrase string) error {
	switch phrase {
	case "", "new":
		phrase = network.GeneratePassphrase()
	case "off": // too short to be a phrase
		phrase = ""
	default:
		if err := network.CheckPassphrase(phrase); err != nil {
			return err
		}
	}
	if role := c.m.sessionRoleLocked(); role != roleSolo && role != roleSeats && role != roleLeft && role != roleKept {
		return errors.New("this session keeps the passphrase it was opened with")
	}
	if c.m.opening != nil {
		return errOpening
	}
	c.m.sessionMu.Lock()
	defer c.m.sessionMu.Unlock()
	c.m.phraseUntold = phrase != ""
	c.m.cfg.ForgetKeys()
	c.m.cfg.GivePhrase(phrase)
	c.m.door.Close()
	c.m.door = nil
	c.m.wiring.Door, c.m.wiring.KeepsGate = nil, false
	if c.m.midRunPort != nil { // a session this run opened, not one it joined
		c.m.sessionOffer.Door, c.m.sessionOffer.Gated, c.m.keepsGate = nil, false, false
	}
	return nil
}

// Passphrase is the phrase this run's doors take and its dials show as it stands,
// the launch's or one its player typed since, and the keys kept of it, which the run
// built next takes up.
func (m *Membership) Passphrase() (string, *auth.KeyCache) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.cfg.Passphrase, m.cfg.PhraseKeys
}

// passphraseDoor is the credential this run's doors take, derived once: its own
// passphrase's in a session it opened or keeps as a fork, the session's verifier in one it
// joined, or reopened holding no phrase (SessionOffer.Door), nil in one gated without a
// phrase, or by nothing. One that cannot be had leaves the doors gated rather than open,
// since what gates them stands.
func (m *Membership) passphraseDoor() *network.PassphraseDoor {
	m.deriving.Lock()
	defer m.deriving.Unlock()
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if phrase := m.underivedLocked(); phrase != "" {
		m.sessionMu.Unlock()
		d, err := network.NewPassphraseDoor(phrase)
		m.sessionMu.Lock()
		if err == nil && m.underivedLocked() == phrase { // else :host set another meanwhile
			m.door, d = d, nil
		}
		d.Close()
	}
	return m.passphraseDoorLocked()
}

// underivedLocked is the phrase this run's door is still to be derived from, "" for
// none: its own before what it last offered, but in a session that keeps the gate it was
// opened with (keepsGate). Caller holds sessionMu.
func (m *Membership) underivedLocked() string {
	if m.door == nil && !m.keepsGate {
		return m.cfg.Passphrase
	}
	return ""
}

// passphraseDoorLocked is passphraseDoor for a caller holding sessionMu, under which the
// KDF runs unless passphraseDoor was called first.
func (m *Membership) passphraseDoorLocked() *network.PassphraseDoor {
	if m.door != nil {
		return m.door
	}
	var d *network.PassphraseDoor
	var err error
	switch phrase := m.underivedLocked(); {
	case phrase != "":
		d, err = network.NewPassphraseDoor(phrase)
	case m.sessionOffer.Door != nil:
		d, err = network.OpenDoor(m.sessionOffer.Door)
	default:
		return nil
	}
	if err != nil {
		m.log.Error("session", "msg", "passphrase door not opened", "error", err.Error())
		return nil
	}
	m.door = d
	return d
}

// ClosePassphraseDoor stops the credential this run's doors took a passphrase
// against, as the run ends, and forgets the keys its dials derived of it, unless the run
// built next takes the phrase up. The credential stays the run's, so a dial still in its
// exchange is refused by it, not served by one derived anew.
func (m *Membership) ClosePassphraseDoor(taken bool) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	m.door.Close()
	if !taken {
		m.cfg.ForgetKeys()
	}
}

// gated reports a session whose doors take no bare key: by this run's passphrase or
// tickets where it opened the session, by what the offer said where it joined it
// (Coordinator.Gated).
func (m *Membership) gated() bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.gatedLocked()
}

// gatedLocked is gated for a caller holding sessionMu.
func (m *Membership) gatedLocked() bool {
	return m.cfg.Passphrase != "" && !m.keepsGate || len(m.cfg.TicketKeys) != 0 || m.sessionOffer.Gated
}

// ticketGate is the one gate this run takes its router's tickets and orders at while its
// session keeps its name, so an id is spent once. A ticket names the door it was signed
// for, and this run's is the game it routes, by the name its tunnel holds as the dial
// comes: "" in a run that routes none, and what no ticket names until that game has one.
func (m *Membership) ticketGate() *network.TicketGate {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if m.tickets == nil || m.tickets.Session != m.cfg.SessionName {
		m.tickets = &network.TicketGate{Keys: m.cfg.TicketKeys, Session: m.cfg.SessionName, Door: func() string {
			held, routed := m.gameName() // a handshake's goroutine asks, which holds no lock of the run's
			if !routed {
				return ""
			}
			return cmp.Or(held.ID, "unnamed")
		}}
	}
	return m.tickets
}

// ticketHook is the door's check of the site's ticket to play or to watch, for a
// host whose doors take them (-admit ticket); nil for doors that take none. Every
// dial reaches such a host from the router's address, so the join budget is charged
// to whom the ticket names, the address or account the router budgeted, not to it.
func (m *Membership) ticketHook(kind network.AdmissionKind) func(*network.Signed, []string) (*network.TicketBody, error) {
	if len(m.cfg.TicketKeys) == 0 {
		return nil
	}
	gate := m.ticketGate()
	return func(shown *network.Signed, keys []string) (*network.TicketBody, error) {
		body, err := gate.Admit(shown, keys, kind)
		if err != nil {
			return nil, err
		}
		if err := m.admissions.AdmitKey(link.NameKey(body.Subject)); err != nil {
			return nil, err
		}
		return body, nil
	}
}

// ticketLeaves reads off a ticket what the router's route showed its dial, since a pod
// sees no TLS of its own; nil for doors that take none.
func (m *Membership) ticketLeaves() func(*network.Signed) ([][]byte, error) {
	if len(m.cfg.TicketKeys) == 0 {
		return nil
	}
	return m.ticketGate().Leaves
}

// joinBudget is what a dial spends before anything is allocated for it: the
// dialer's address, or nothing at a door that takes tickets, which charges the
// ticket's subject instead once the dial shows one.
func (m *Membership) joinBudget() func(net.Addr) error {
	if len(m.cfg.TicketKeys) != 0 {
		return nil
	}
	return m.admissions.Admit
}

// doorVerifierLocked is the verifier an offer of this run's carries, the session's
// or its own door's; nil where its doors are open. Caller holds sessionMu.
func (m *Membership) doorVerifierLocked() *network.DoorVerifier {
	return m.passphraseDoorLocked().Verifier()
}
