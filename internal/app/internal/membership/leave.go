package membership

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/app/internal/scribe"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// leaveErrorLocked says why this run cannot leave its session now. Caller MUST hold
// updateMutex.
func (m *Membership) leaveErrorLocked() error {
	if mode := m.run.Mode(); mode != config.ModePlay {
		return fmt.Errorf("%s mode has no loop to leave from", mode)
	}
	if why := sessionRoles[m.sessionRoleLocked()].leave; why != "" {
		return errors.New(why)
	}
	switch {
	case m.dialing.Load():
		return errors.New("a join is already being dialed")
	case m.opening != nil:
		return errOpening
	case m.leaving.Load():
		return errors.New("this run is already leaving its session")
	case m.dismissed.Load() || m.run.Replacing():
		return scribe.ErrRunReplaced
	}
	return nil
}

// leaveLocked asks Loop to take this run out of its session, which it does off the
// world lock: closing a port waits for its handshakes, and they take that lock.
// Caller MUST hold updateMutex.
func (m *Membership) leaveLocked() error {
	if err := m.leaveErrorLocked(); err != nil {
		return err
	}
	// A viewer holds nothing of the session to play on with: its next run is its own.
	if m.world.Watches() {
		if !m.run.ReplaceWith(&RestartAsk{Notice: "Left the session; started a local game"}) {
			return scribe.ErrRunReplaced
		}
		m.log.Info("session", "msg", "viewer left", "tick", m.run.Position().Tick)
		return nil
	}
	m.leaving.Store(true)
	m.ctx.SetStatusMessage("Leaving the session...", parameter.StatusNotice)
	m.log.Info("session", "msg", "leave requested", "tick", m.run.Position().Tick)
	return nil
}

// LeaveSession takes this run out of its session, on :leave or once the session gave
// it up (forked), into one of its own with the world as it stands, ending a freeze the
// session set. Its bots leave first, as when it quits, waiting as Wraiths, and take
// their places back once its door is shut. Runs on Loop, which holds no lock: the port
// it closes waits for handshakes that take the world lock.
func (m *Membership) LeaveSession() {
	loss := m.forkedFor() // read before the reopen clears it
	lost := loss != ""
	bots := m.SeatGraphs()
	m.CloseSeats(true)
	m.closeAudience("The host left the session", false, nil)
	var old engine.NetworkPort
	var doorErr error
	behind := false
	err := m.corrections.Leave(func() error {
		var err error
		m.world.RunSafe(func() { old, behind, err = m.leaveSessionLocked(lost) })
		return err
	})
	// The door the people it kept came in by moves first: closing the port it stood on
	// drops their links, and each redials that door at once.
	if err == nil && behind {
		doorErr = m.reopenRelayDoor(old)
	}
	if port, ok := old.(interface{ Close() error }); ok {
		_ = port.Close()
	}
	m.leaving.Store(false)
	m.announce()
	m.world.RunSafe(func() {
		froze := err == nil && m.ctx.TimeCtl.Holds(engine.HoldFreeze)
		held := (lost || froze) && m.thawLocked()
		if err != nil {
			m.log.Warn("session", "msg", "session not left", "host_lost", lost, "error", err.Error())
		} else {
			m.log.Info("session", "msg", "session left", "tick", m.run.Position().Tick,
				"bots", len(bots), "host_lost", lost, "held", held)
		}
		said, kind := leftNotice(err, loss, held, len(bots) > 0, behind && doorErr == nil)
		if froze {
			kind = parameter.StatusAlert // over the loss it answers, which an alert said
		}
		m.ctx.SetStatusMessage(said, kind)
		if doorErr != nil {
			m.ctx.SetStatusMessage("Relay: "+doorErr.Error(), parameter.StatusAlert) // after, or the notice replaces it
		}
		// Into whichever session the run is in now: the one it could not leave, else its own.
		for _, spec := range bots {
			if err := m.addSeatLocked(spec); err != nil {
				m.log.Warn("app", "msg", "bot not seated", "graph", spec, "error", err.Error())
				m.ctx.SetStatusMessage("Bots: "+err.Error(), parameter.StatusAlert)
			}
		}
	})
}

// forkedFor is what this run's session gave it up for, as its status line says it, and
// empty for a run no session gave up.
func (m *Membership) forkedFor() string {
	switch {
	case !ForkCell(m.world).Load():
		return ""
	case m.placeGone.Load() == uint32(m.authority.Holder()):
		return "Your place in the session is gone"
	case m.world.Resources.Status.Bools.Get("network.relay_lost").Load():
		return "Relay connection lost"
	}
	return "Host connection lost"
}

// leftNotice is what a run says once it plays on in a session of its own: after
// :leave, or after its session gave it up for loss, which is an alert, with the people
// it relayed or without.
func leftNotice(err error, loss string, held, bots, relayed bool) (string, parameter.StatusKind) {
	switch {
	case err != nil && loss != "":
		return loss + ": " + err.Error(), parameter.StatusAlert
	case err != nil:
		return "Leave: " + err.Error(), parameter.StatusAlert
	case loss != "":
		goes, where := "playing on", "in a session of your own"
		if held {
			goes = "paused"
		}
		if relayed {
			where = "with the players you relay"
		}
		return loss + "; " + goes + " " + where, parameter.StatusAlert
	case bots:
		return "Left the session; playing on with your bots", parameter.StatusNotice
	}
	return "Left the session; playing on alone", parameter.StatusNotice
}

// leaveSessionLocked reopens the world in a session of this run's own, lost where the one
// it was in gave it up, and forgets that one, whose transport it returns for the caller to
// close off the lock, and whether a person behind this run goes on with it (keptLocked).
// Caller MUST hold updateMutex.
func (m *Membership) leaveSessionLocked(lost bool) (engine.NetworkPort, bool, error) {
	// A run being replaced is not left: what replaces it decides where it goes.
	if m.dismissed.Load() || m.run.Replacing() {
		return nil, false, scribe.ErrRunReplaced
	}
	m.takeOwnPlaceLocked()
	old, roster := m.sessionTransportLocked(), m.worldRosterLocked()
	local := link.PeerID(m.world.LocalParticipant())
	session := leftSession{m.cfg.SessionName, m.firstTermKey()}
	kept, carried, behind := m.keptLocked(roster, local, lost)
	// Nothing names the session left: not the address a restart would go back to,
	// nor the name the next one would answer to, nor the ceiling it was opened with,
	// nor its refusal of cheats. The -relay door alone answers to that name, for the
	// people it kept. A gate in flight reads its offer under the session lock alone,
	// so they change under it.
	left := struct {
		join, host, name string
		players          int
		noCheats         bool
	}{m.cfg.JoinAddress, m.cfg.HostAddress, m.cfg.SessionName, m.wiring.SessionPlayers, m.wiring.SessionNoCheats}
	m.sessionMu.Lock()
	m.cfg.JoinAddress, m.cfg.HostAddress, m.cfg.SessionName, m.wiring.SessionPlayers = "", "", "", 0
	m.wiring.SessionNoCheats = false
	m.sessionMu.Unlock()
	m.ctx.SessionNoCheats.Store(false)
	// The place the run left stays that session's, for a return to it; the one it
	// opens issues its own.
	prior := m.place.Swap(nil)
	if err := m.openSessionLocked(kept); err != nil {
		m.place.Store(prior)
		m.sessionMu.Lock()
		m.cfg.JoinAddress, m.cfg.HostAddress, m.cfg.SessionName, m.wiring.SessionPlayers = left.join, left.host, left.name, left.players
		m.wiring.SessionNoCheats = left.noCheats
		m.sessionMu.Unlock()
		m.ctx.SessionNoCheats.Store(left.noCheats)
		for _, c := range carried {
			m.places.forget(c)
		}
		return nil, false, err
	}
	m.letGo(prior)
	m.places.keepFor(carried, m.firstTermKey())
	m.onNetworkLocked(networkSystem.LeaveSession)
	m.reach.Close()
	if behind {
		// Before the session is anyone's to dial. A game it routed is over.
		m.keepRelayFor(session)
		m.endGame(nil, m.cfg.DoorStore, false)
	} else {
		m.CloseDoor(false)
	}
	// Every link the drops were for closes unread with the port.
	m.forgetDrops()
	// Gone from this world, or waiting in it, before an identity is handed out again:
	// one of theirs given to a bot would be the participant a departure still
	// pending removes.
	m.dropAbandonedLocked(roster, kept, local)
	m.scheduler.SettleLocked()
	return old, behind, nil
}

// keptLocked is whose places a run that leaves its session goes on with: it is the authority
// of those behind it, and follows who is ahead. On :leave it keeps its bots' alone. A fork,
// lost, is that authority once its way up is gone: it keeps theirs too, with their bots', its
// -relay door takes back them alone by their keys (keepRelayFor), and nobody else is let in or
// shown the session until its player's :host. Caller MUST hold updateMutex.
func (m *Membership) keptLocked(roster []network.RosterEntry, local link.PeerID, lost bool) (kept []network.RosterEntry, carried []*place, behind bool) {
	// Authoring for those not behind it is a take-over, which shares an address and waits for
	// a player's word: where the session migrates, every place is kept for that :host. A run
	// with no loop opens no session to keep a place in, and takes nobody back (forked).
	all := lost && !m.fixedAuthority()
	for _, p := range roster {
		whose := cmp.Or(p.Holder, p.ID) // a bot goes with its holder
		switch {
		case p.ID == local:
			continue
		case whose == local:
			// Under a key of its own: the one it left under stays the left session's
			c := m.places.carry(p.Key)
			if c == nil {
				continue // no bot of this run's, whatever its holder told the host
			}
			p.Key, carried = c.id(), append(carried, c)
		case all:
		case lost && m.behindLocked(whose):
			behind = true
		default:
			continue
		}
		p.Away = true
		kept = append(kept, p)
	}
	return kept, carried, behind
}

// behindLocked reports a person behind this run at a -relay door it serves: carried here on
// their own link or on that of one whose own door takes them back, however long they have
// waited in silence, or passed on until a moment ago. The authority it lost and the relay
// it joined through are ahead of it. Caller MUST hold updateMutex.
func (m *Membership) behindLocked(id link.PeerID) (behind bool) {
	if !m.relayOpen() || id == m.authorityID() || id == m.joinedThrough {
		return false
	}
	m.onNetworkLocked(func(n networkSystem) { behind = n.Carrier(uint32(id)) != 0 || n.Relays(uint32(id)) })
	return behind
}
