package membership

import (
	"fmt"
	"slices"

	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// roster is who holds a place in this run's session: each entry, who of them is away, whose
// place is on its way to a newcomer or back to its player, and whom the session keeps out.
// Membership.sessionMu guards it, and whoever calls a method of its holds that.
type roster struct {
	// sessionRoster is the lobby the coordinator has admitted so far. It grows one
	// entry per accepted connection and closes into the offer the start gate sends.
	sessionRoster []network.RosterEntry

	// awayOrder is who of the roster is away, in the order they left: a full session
	// of more than one place gives a newcomer the place of the first (yieldsPlaces).
	// yielding is that one until its dismissal has applied, which each tick of the
	// authority's is asked for (nextDismissal).
	awayOrder []link.PeerID
	yielding  link.PeerID
	// dropping is each place its player gave up to come in as a new one
	// (network.SeatChoice.Drop), handed to the authority's ticks one at a time.
	dropping []link.PeerID

	// returning is each place a dial took back with its key until its arrival
	// crosses, the entry as it waited, for a join that fails to give back; no wait
	// runs out on its Wraith meanwhile.
	returning map[link.PeerID]returnPlace

	// relayed is the joins a relay carries, each from the place it is given until its
	// arrival crosses, by participant.
	relayed map[link.PeerID]*relayedJoin

	// passSeats is the key the last new place a pass gave went under, by the key that
	// pass names, for the places the roster still holds. It is this run's alone: a
	// successor knows a pass's holder by the place its own key holds.
	passSeats map[string]string

	// keepOut is the keys and accounts the session keeps out, oldest first and
	// parameter.KeepOutKept at most: the offer's or the record's, then each drop of
	// the host's as its departure applies here, so every door holds the same list.
	// keptOutSlots is the slot each key this run saw dropped held, for the refusal.
	keepOut      []string
	keptOutSlots map[string]uint8

	// firstPerson is the geometry the first person to join reported, and personJoined
	// whether one has. A dedicated host with no -size takes its map from that report, the
	// only real terminal the session ever sees: a seat and a bot's own run report a
	// holder's screen or a bot's default, and size nothing.
	firstPerson  network.JoinerReport
	personJoined bool
}

// holdsPlaceLocked reports whether one of the keys a dial proved holds a place in
// this session, which its seat may take back. Caller holds sessionMu.
func (m *roster) holdsPlaceLocked(keys []string) bool {
	return slices.ContainsFunc(keys, func(k string) bool {
		return k != "" && slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == k })
	})
}

// holdsPersonLocked is holdsPlaceLocked for a person's place, which a bot's is not:
// what a fork's -relay door takes back (returnAcceptor). Caller holds sessionMu.
func (m *roster) holdsPersonLocked(keys []string) bool {
	return slices.ContainsFunc(keys, func(k string) bool {
		return k != "" && slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == k && p.Holder == 0 })
	})
}

// returnPlace is a place a dial took back with its key, until its arrival
// crosses: the entry as it waited.
type returnPlace struct {
	entry network.RosterEntry
}

// takenLocked is why a dial is not given p's place, nor another beside it on p's pass:
// p is coming back to it on another dial, or is linked, which settleStaleLink settles.
// Nil for one away or departing. Caller holds sessionMu.
func (m *roster) takenLocked(p network.RosterEntry, departing []uint32) error {
	if _, back := m.returning[p.ID]; back {
		return &network.Refusal{Code: network.RefusalReturning, Reason: "this player's place is being taken back by another join"}
	}
	if p.Away || slices.Contains(departing, uint32(p.ID)) {
		return nil
	}
	return &staleLink{id: p.ID, Refusal: &network.Refusal{Code: network.RefusalReturning,
		Reason: "this player's place is still linked to the run it left"}}
}

// awayLocked is id's roster entry while it is away and not coming back. Caller holds
// sessionMu.
func (m *roster) awayLocked(id link.PeerID) (network.RosterEntry, bool) {
	i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == id })
	if _, back := m.returning[id]; i < 0 || !m.sessionRoster[i].Away || back {
		return network.RosterEntry{}, false
	}
	return m.sessionRoster[i], true
}

// yieldLocked asks the authority to dismiss the participant away longest, for a dial
// a full session cannot otherwise admit, and reports whether a place is on its way.
// It asks for one until that dismissal applies; a bot whose holder is away, or is again,
// waits for its holder's, and a place coming back is not away. Caller holds sessionMu.
func (m *roster) yieldLocked() bool {
	if p, ok := m.awayLocked(m.yielding); ok {
		if _, waits := m.awayLocked(p.Holder); !waits {
			return true
		}
	}
	m.yielding = m.yieldableLocked()
	return m.yielding != 0
}

// awayPlaceLocked reports whether a participant away and not coming back holds a
// place, or one is on its way. Caller holds sessionMu.
func (m *roster) awayPlaceLocked() bool {
	_, ok := m.awayLocked(m.yielding)
	return ok || m.yieldableLocked() != 0
}

// yieldableLocked is the participant away longest whose place a full session may ask
// for: not one coming back, nor a bot whose holder is away too. Zero when nobody's
// is. Caller holds sessionMu.
func (m *roster) yieldableLocked() link.PeerID {
	for _, id := range m.awayOrder {
		p, ok := m.awayLocked(id)
		if _, holderAway := m.awayLocked(p.Holder); ok && (p.Holder == 0 || !holderAway) {
			return id
		}
	}
	return 0
}

// giveUpLocked hands the authority to dismiss each place a new one's seat drops, of those
// the keys its dial proved name, but for the first, the new one's, and reports whether
// one is on its way. Caller holds sessionMu.
func (m *roster) giveUpLocked(keys, drop []string) (freed bool) {
	for _, k := range drop {
		i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == k })
		if i < 0 || slices.Index(keys, k) < 1 {
			continue
		}
		p, away := m.awayLocked(m.sessionRoster[i].ID)
		if !away || p.Holder != 0 {
			continue
		}
		if freed = true; !slices.Contains(m.dropping, p.ID) {
			m.dropping = append(m.dropping, p.ID)
		}
	}
	return freed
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

// keptOutLocked is the first key the session keeps out among those a dial proved,
// empty for none. Caller holds sessionMu.
func (m *roster) keptOutLocked(keys []string) string {
	for _, k := range keys {
		if k != "" && slices.Contains(m.keepOut, k) {
			return k
		}
	}
	return ""
}

// droppedRefusalLocked refuses a dial over a key the host dropped, naming the slot
// it was dropped from where this run saw the drop. Caller holds sessionMu.
func (m *roster) droppedRefusalLocked(key string) error {
	if slot, ok := m.keptOutSlots[key]; ok {
		return &network.Refusal{Code: network.RefusalDropped, Reason: fmt.Sprintf("this player was dropped from slot %X", slot)}
	}
	return &network.Refusal{Code: network.RefusalDropped, Reason: "this player was dropped from the session"}
}

// adoptKeepOutLocked takes the list an offer or a record carries, keeping what this
// run saw dropped that the list lacks. Caller holds sessionMu.
func (m *roster) adoptKeepOutLocked(list []string) {
	kept := slices.Clone(list)
	for _, k := range m.keepOut {
		kept = addKeepOut(kept, k)
	}
	m.keepOut = kept
}

// addKeepOut is list with key once, the oldest giving way past parameter.KeepOutKept.
func addKeepOut(list []string, key string) []string {
	if key == "" || slices.Contains(list, key) {
		return list
	}
	list = append(list, key)
	if n := len(list) - parameter.KeepOutKept; n > 0 {
		list = slices.Delete(list, 0, n)
	}
	return list
}
