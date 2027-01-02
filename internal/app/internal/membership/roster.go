package membership

import (
	"github.com/lixenwraith/vif/internal/network"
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
