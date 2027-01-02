package membership

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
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
	// network.KeepOutKept at most: the offer's or the record's, then each drop of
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

// at is where id's entry stands, -1 for none.
func (m *roster) at(id link.PeerID) int {
	return slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.ID == id })
}

// entryLocked is id's entry, and whether it has one.
func (m *roster) entryLocked(id link.PeerID) (p network.RosterEntry, in bool) {
	if i := m.at(id); i >= 0 {
		return m.sessionRoster[i], true
	}
	return p, false
}

// underLocked is the first entry under key, and whether there is one.
func (m *roster) underLocked(key string) (p network.RosterEntry, held bool) {
	if i := slices.IndexFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Key == key }); i >= 0 {
		return m.sessionRoster[i], true
	}
	return p, false
}

// entriesLocked is a copy of every entry, in the order they were given their places.
func (m *roster) entriesLocked() []network.RosterEntry { return slices.Clone(m.sessionRoster) }

// sizeLocked is how many entries there are, this run's own among them.
func (m *roster) sizeLocked() int { return len(m.sessionRoster) }

// guestsLocked is how many entries are guests', and how many of those a participant holds:
// its bots.
func (m *roster) guestsLocked() (guests, bots int) {
	for _, p := range m.sessionRoster {
		if p.Holder != 0 {
			bots++
		}
	}
	return max(len(m.sessionRoster)-1, 0), bots
}

// hereLocked reports a participant in its place, or on the way back to it.
func (m *roster) hereLocked(id link.PeerID) bool {
	p, in := m.entryLocked(id)
	return in && (!p.Away || m.returningLocked(id))
}

// presentLocked is how many guests are here, a bot only while its holder is.
func (m *roster) presentLocked() int {
	present := -1 // this run's own entry, which is no guest
	for _, p := range m.sessionRoster {
		if m.hereLocked(p.ID) && (p.Holder == 0 || m.hereLocked(p.Holder)) {
			present++
		}
	}
	return max(present, 0)
}

// playersLocked is how many entries have a cursor, those whose Wraiths wait among them where
// waiting says.
func (m *roster) playersLocked(waiting bool) (n int) {
	for _, p := range m.sessionRoster {
		if (!p.Away || waiting) && p.Slot != parameter.NoPlayerSlot {
			n++
		}
	}
	return n
}

// openLocked starts the roster over for a session this run opens: its entries, and who of
// them is away, longest first. Who was on the way back to the session it left, or in through
// a relay, stays with that session, as does a place it asked a Wraith there to give up and
// whom it kept out: an identity handed out again is somebody new.
func (m *roster) openLocked(entries []network.RosterEntry, away []link.PeerID) {
	m.handOverLocked(entries, away)
	m.dropping, m.keepOut = nil, nil
}

// handOverLocked takes the roster a new host holds, and who of it is away, longest first:
// whom the last one was bringing in or back, and the place it promised, were its to settle.
// A place given up at this run's own door (dropping) stays given up.
func (m *roster) handOverLocked(entries []network.RosterEntry, away []link.PeerID) {
	m.sessionRoster, m.awayOrder = entries, away
	m.yielding, m.returning, m.relayed = 0, nil, nil
}

// nextParticipantLocked takes the lowest free identity and the lowest free slot, so
// a lobby that loses a joiner reuses its place rather than exhausting the roster. One the
// chain alone names may be held by an arrival that a survivor heard and this successor did
// not, until its floor drops the entry (Authority.reconcile); with no other free it is 0.
func (m *roster) nextParticipantLocked(chain network.SuccessionChain) network.RosterEntry {
	taken := func(pick func(network.RosterEntry) int, want int) bool {
		return slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool {
			return pick(p) == want
		})
	}
	var out network.RosterEntry
	for id := 1; id <= parameter.MaxPlayers+1; id++ {
		if !taken(func(p network.RosterEntry) int { return int(p.ID) }, id) &&
			!slices.ContainsFunc(chain, func(e network.ChainEntry) bool { return int(e.ID) == id }) {
			out.ID = link.PeerID(id)
			break
		}
	}
	for slot := range parameter.MaxPlayers {
		if !taken(func(p network.RosterEntry) int { return int(p.Slot) }, slot) {
			out.Slot = uint8(slot)
			break
		}
	}
	return out
}

// seatLocked gives p a place, of an identity and a slot nobody holds (nextParticipantLocked).
func (m *roster) seatLocked(p network.RosterEntry) { m.sessionRoster = append(m.sessionRoster, p) }

// reportLocked takes whose bot a joiner says it is, if one's, and of the first person to
// join the screen it says it has.
func (m *roster) reportLocked(id link.PeerID, report network.JoinerReport) error {
	if report.Holder != 0 {
		if p, in := m.entryLocked(report.Holder); !in || report.Holder == id || p.Holder != 0 || report.Listen != "" {
			return errors.New("bot holder is absent, is itself a bot, or the bot advertised a listener")
		}
	}
	i := m.at(id)
	if i < 0 {
		return errors.New("participant left during admission")
	}
	// A participant taking its place back comes back as what it left as.
	if r, back := m.returning[id]; back && report.Holder != r.entry.Holder {
		return errors.New("a participant comes back with the holder it left with")
	}
	// A held participant is a bot whatever it reports; any other is one if it says so.
	m.sessionRoster[i].Holder, m.sessionRoster[i].Bot = report.Holder, report.Holder != 0 || report.Bot
	if !m.sessionRoster[i].Bot {
		m.personJoined = true
		if !m.firstPerson.Sized() && report.Sized() {
			m.firstPerson = report
		}
	}
	return nil
}

// firstPersonLocked is what the first person with a screen reported, and whether a person
// has joined at all.
func (m *roster) firstPersonLocked() (network.JoinerReport, bool) {
	return m.firstPerson, m.personJoined
}

// attestLocked notes the account and name a dial attests for the place it took back.
func (m *roster) attestLocked(id link.PeerID, account, name string) network.RosterEntry {
	p := &m.sessionRoster[m.at(id)]
	p.Account, p.Name = account, name
	return *p
}

// arriveLocked is id's entry as its arrival crosses, in its place from here on, and whether
// a dial had taken that back; the join a relay carried it by is spent.
func (m *roster) arriveLocked(id link.PeerID) (p network.RosterEntry, back, in bool) {
	i := m.at(id)
	if i < 0 {
		return p, false, false
	}
	back = m.returningLocked(id)
	delete(m.returning, id)
	delete(m.relayed, id)
	m.sessionRoster[i].Away = false
	m.awayOrder = slices.DeleteFunc(m.awayOrder, func(away link.PeerID) bool { return away == id })
	return m.sessionRoster[i], back, true
}

// waitLocked marks a participant that left away, its place its Wraith's.
func (m *roster) waitLocked(id link.PeerID) {
	if i := m.at(id); i >= 0 {
		m.sessionRoster[i].Away = true
	}
	if !slices.Contains(m.awayOrder, id) {
		m.awayOrder = append(m.awayOrder, id)
	}
}

// freeLocked returns the identity and slot of a participant that left for good to the pool,
// with its bots'.
func (m *roster) freeLocked(id link.PeerID) {
	gone := func(p network.RosterEntry) bool { return p.ID == id || p.Holder == id }
	for _, p := range m.sessionRoster {
		if gone(p) {
			m.awayOrder = slices.DeleteFunc(m.awayOrder, func(away link.PeerID) bool { return away == p.ID })
			delete(m.returning, p.ID)
			delete(m.relayed, p.ID)
			if m.yielding == p.ID {
				m.yielding = 0
			}
		}
	}
	m.sessionRoster = slices.DeleteFunc(m.sessionRoster, gone)
}

// returnPlace is a place a dial took back with its key, until its arrival crosses: the
// entry as it waited.
type returnPlace struct {
	entry network.RosterEntry
}

// holdsPlaceLocked reports whether one of the keys a dial proved holds a place in
// this session, which its seat may take back.
func (m *roster) holdsPlaceLocked(keys []string) bool {
	return slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool {
		return p.Key != "" && slices.Contains(keys, p.Key)
	})
}

// holdsPersonLocked is holdsPlaceLocked for a person's place, which a bot's is not:
// what a fork's -relay door takes back (returnAcceptor).
func (m *roster) holdsPersonLocked(keys []string) bool {
	return slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool {
		return p.Holder == 0 && p.Key != "" && slices.Contains(keys, p.Key)
	})
}

// keyedLocked is the place one of the keys a dial proved takes back: an away entry
// its Wraith keeps, or one of the departing, away from here on, held for the dial
// until its arrival crosses. A bot comes back through its own holder, and never where
// people alone come back. A place still linked refuses this one as settleStaleLink
// says, and one coming back on another dial for a retry.
func (m *roster) keyedLocked(keys []string, holder, authority link.PeerID, departing []uint32, people bool) (network.RosterEntry, error) {
	var refused error
	for _, k := range keys {
		p, held := m.underLocked(k)
		if k == "" || !held {
			continue
		}
		taken := m.takenLocked(p, departing)
		switch {
		case p.ID == authority || p.ID == m.yielding || p.Holder != 0 && p.Holder != cmp.Or(holder, authority),
			people && p.Holder != 0:
			continue
		case taken != nil:
			refused = taken
		default:
			if m.returning == nil {
				m.returning = make(map[link.PeerID]returnPlace)
			}
			p.Away = true
			m.sessionRoster[m.at(p.ID)] = p
			m.returning[p.ID] = returnPlace{entry: p}
			return p, nil
		}
	}
	return network.RosterEntry{}, refused
}

// takenLocked is why a dial is not given p's place, nor another beside it on p's pass:
// p is coming back to it on another dial, or is linked, which settleStaleLink settles.
// Nil for one away or departing.
func (m *roster) takenLocked(p network.RosterEntry, departing []uint32) error {
	if m.returningLocked(p.ID) {
		return &network.Refusal{Code: network.RefusalReturning, Reason: "this player's place is being taken back by another join"}
	}
	if p.Away || slices.Contains(departing, uint32(p.ID)) {
		return nil
	}
	return &staleLink{id: p.ID, Refusal: &network.Refusal{Code: network.RefusalReturning,
		Reason: "this player's place is still linked to the run it left"}}
}

// returningLocked reports a place a dial is taking back.
func (m *roster) returningLocked(id link.PeerID) bool {
	_, back := m.returning[id]
	return back
}

// giveBackLocked returns a place a dial took back to its Wraith, as it waited, and reports
// whether id was one.
func (m *roster) giveBackLocked(id link.PeerID) bool {
	r, ok := m.returning[id]
	if !ok {
		return false
	}
	delete(m.returning, id)
	delete(m.relayed, id)
	if i := m.at(id); i >= 0 {
		m.sessionRoster[i] = r.entry
	}
	return true
}

// passTakenLocked is why a pass seats nobody new, as it seats one at a time: in the place the
// key it names holds, or in the last new one it gave. No pass, "", is taken by nobody.
func (m *roster) passTakenLocked(pass string, departing []uint32) error {
	for _, k := range []string{pass, m.passSeats[pass]} {
		if p, held := m.underLocked(k); held && k != "" {
			if err := m.takenLocked(p, departing); err != nil {
				return err
			}
		}
	}
	return nil
}

// notePassLocked notes the key a new place went under on a pass, by the key that names, and
// forgets each whose place has gone, so there are never more notes than places.
func (m *roster) notePassLocked(pass, key string) {
	if pass == "" {
		return
	}
	maps.DeleteFunc(m.passSeats, func(_, k string) bool { return k == key || !m.holdsPlaceLocked([]string{k}) })
	if m.passSeats == nil {
		m.passSeats = make(map[string]string)
	}
	m.passSeats[pass] = key
}

// anyAwayLocked reports anybody away.
func (m *roster) anyAwayLocked() bool {
	return slices.ContainsFunc(m.sessionRoster, func(p network.RosterEntry) bool { return p.Away })
}

// awayLocked is id's roster entry while it is away and not coming back.
func (m *roster) awayLocked(id link.PeerID) (network.RosterEntry, bool) {
	p, in := m.entryLocked(id)
	if !in || !p.Away || m.returningLocked(id) {
		return network.RosterEntry{}, false
	}
	return p, true
}

// yieldLocked asks the authority to dismiss the participant away longest, for a dial
// a full session cannot otherwise admit, and reports whether a place is on its way.
// It asks for one until that dismissal applies; a bot whose holder is away, or is again,
// waits for its holder's, and a place coming back is not away.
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
// place, or one is on its way.
func (m *roster) awayPlaceLocked() bool {
	_, ok := m.awayLocked(m.yielding)
	return ok || m.yieldableLocked() != 0
}

// yieldableLocked is the participant away longest whose place a full session may ask for:
// not one coming back, nor a bot whose holder is away too. Zero when nobody's is.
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
// one is on its way.
func (m *roster) giveUpLocked(keys, drop []string) (freed bool) {
	for _, k := range drop {
		p, held := m.underLocked(k)
		if !held || slices.Index(keys, k) < 1 {
			continue
		}
		if _, away := m.awayLocked(p.ID); !away || p.Holder != 0 {
			continue
		}
		if freed = true; !slices.Contains(m.dropping, p.ID) {
			m.dropping = append(m.dropping, p.ID)
		}
	}
	return freed
}

// nextToGoLocked is whose place the authority dismisses next: one whose player gave it up,
// else the one a newcomer was promised, until that has gone. Zero for nobody's.
func (m *roster) nextToGoLocked() link.PeerID {
	if len(m.dropping) == 0 {
		return m.yielding
	}
	id := m.dropping[0]
	m.dropping = m.dropping[1:]
	return id
}

// spokenForLocked reports a place a dial is taking back, or one promised to a newcomer, its
// dismissal on the way.
func (m *roster) spokenForLocked(id link.PeerID) bool {
	return m.returningLocked(id) || m.yielding == id
}

// relayLocked keeps a join a relay carries until its arrival crosses, vouched for where its
// dial took its own place back.
func (m *roster) relayLocked(id link.PeerID, join *relayedJoin) {
	if m.relayed == nil {
		m.relayed = make(map[link.PeerID]*relayedJoin)
	}
	join.vouched = join.vouched || m.returningLocked(id)
	m.relayed[id] = join
}

// relayedOnLocked counts the joins on their way in to a new place on one link; one that
// takes its own back takes none.
func (m *roster) relayedOnLocked(on link.PeerID) (n int) {
	for leaf, j := range m.relayed {
		if j.on == on && !m.returningLocked(leaf) {
			n++
		}
	}
	return n
}

// lateRelayedLocked is the relay of each relayed join out of time, or whose relay, or the
// participant on the link it was asked on, has gone.
func (m *roster) lateRelayedLocked() (late map[link.PeerID]link.PeerID) {
	for leaf, j := range m.relayed {
		if !m.hereLocked(j.on) || !m.hereLocked(j.relay) || time.Since(j.given) > relayedLife { // [wall]
			if late == nil {
				late = make(map[link.PeerID]link.PeerID)
			}
			late[leaf] = j.relay
		}
	}
	return late
}

// relayedSlotLocked is the slot of a participant relay brought in or is bringing, if it is
// one, and its join while its arrival is still to cross. That join says whose it is, since a
// place taken back keeps the holder it left with; a bot in is its holder's, and one away is
// its Wraith's.
func (m *roster) relayedSlotLocked(relay, leaf link.PeerID) (slot uint8, join *relayedJoin, ok bool) {
	p, in := m.entryLocked(leaf)
	if !in {
		return 0, nil, false
	}
	if join = m.relayed[leaf]; join != nil {
		return p.Slot, join, join.relay == relay
	}
	return p.Slot, nil, p.Holder == relay && !p.Away
}

// keepOutLocked is a copy of all the session keeps out.
func (m *roster) keepOutLocked() []string { return slices.Clone(m.keepOut) }

// keptOutLocked is the first key the session keeps out among those a dial proved,
// empty for none.
func (m *roster) keptOutLocked(keys []string) string {
	for _, k := range keys {
		if k != "" && slices.Contains(m.keepOut, k) {
			return k
		}
	}
	return ""
}

// accountOutLocked reports an account the session keeps out; none is no account.
func (m *roster) accountOutLocked(account string) bool {
	return account != "" && slices.Contains(m.keepOut, accountKey(account))
}

// accountKey is an account as the list of whom the session keeps out carries it.
func accountKey(account string) string { return "acct:" + account }

// droppedRefusalLocked refuses a dial over a key the host dropped, naming the slot
// it was dropped from where this run saw the drop.
func (m *roster) droppedRefusalLocked(key string) error {
	if slot, ok := m.keptOutSlots[key]; ok {
		return &network.Refusal{Code: network.RefusalDropped, Reason: fmt.Sprintf("this player was dropped from slot %X", slot)}
	}
	return &network.Refusal{Code: network.RefusalDropped, Reason: "this player was dropped from the session"}
}

// dropLocked keeps out the key of a player the host dropped from slot, and the account the
// roster holds for it, so a fresh key under the same account is kept out too; past the bound
// the oldest gives way.
func (m *roster) dropLocked(key string, slot uint8) {
	m.keepOut = addKeepOut(m.keepOut, key)
	if m.keptOutSlots == nil {
		m.keptOutSlots = make(map[string]uint8)
	}
	m.keptOutSlots[key] = slot
	if p, held := m.underLocked(key); held && p.Account != "" {
		m.keepOut = addKeepOut(m.keepOut, accountKey(p.Account))
	}
}

// setKeepOutLocked takes list as all the session keeps out.
func (m *roster) setKeepOutLocked(list []string) { m.keepOut = slices.Clone(list) }

// adoptKeepOutLocked takes the list an offer or a record carries, keeping what this
// run saw dropped that the list lacks.
func (m *roster) adoptKeepOutLocked(list []string) {
	kept := slices.Clone(list)
	for _, k := range m.keepOut {
		kept = addKeepOut(kept, k)
	}
	m.keepOut = kept
}

// addKeepOut is list with key once, the oldest giving way past network.KeepOutKept.
func addKeepOut(list []string, key string) []string {
	if key == "" || slices.Contains(list, key) {
		return list
	}
	list = append(list, key)
	if n := len(list) - network.KeepOutKept; n > 0 {
		list = slices.Delete(list, 0, n)
	}
	return list
}
