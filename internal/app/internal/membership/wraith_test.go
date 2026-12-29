// The membership's reading of the Wraiths a world holds, over a world that holds
// nothing else.

package membership

import (
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	"github.com/lixenwraith/vif/internal/system"
	link "github.com/lixenwraith/vif/pkg/network"
)

// wraithWorld is a membership over a bare world whose cursors stand in the slots
// named, each the participant and key given, a Wraith that has waited as long as
// waited says, or no Wraith for a negative wait.
func wraithWorld(cursors ...component.CursorComponent) func(waited ...time.Duration) *Membership {
	return func(waited ...time.Duration) *Membership {
		w := engine.NewWorld()
		ctx := engine.NewGameContextWithClock(w, 80, 24, engine.NewManualClock()) // the resources a world's context gives it
		for i, c := range cursors {
			e := w.CreateEntity(core.DomainShared)
			w.Components.Cursor.SetComponent(e, c)
			if waited[i] >= 0 {
				w.Components.Wraith.SetComponent(e, component.WraithComponent{Waited: waited[i]})
			}
			w.Resources.Player.Bind(c.Slot, e)
		}
		return &Membership{world: w, ctx: ctx}
	}
}

// TestAWraithWaitsUnderTheKeyItsRosterNames: a Wraith keeps the participant and
// holder it left with and takes the key the roster names it under, as a session a
// run opens names its bots' afresh; an entry naming somebody else leaves it as it was.
func TestAWraithWaitsUnderTheKeyItsRosterNames(t *testing.T) {
	t.Parallel()
	const slot, id = 1, 2
	left := network.NewKey().ID()
	m := wraithWorld(component.CursorComponent{Slot: slot, PeerID: id, Key: left})(time.Second)
	cursor := func() component.CursorComponent {
		c, _ := m.world.Components.Cursor.GetComponent(m.world.Resources.Player.Slot(slot))
		return c
	}
	bind := func(p network.RosterEntry) {
		m.bindCursorOwnersLocked([]network.RosterEntry{p}, engine.CoordinatorParticipant)
	}

	bind(network.RosterEntry{ID: id + 1, Slot: slot, Key: network.NewKey().ID()})
	if c := cursor(); c.Key != left || c.PeerID != id {
		t.Fatalf("an entry naming somebody else left the Wraith as participant %d under %q; want %d under its own key", c.PeerID, c.Key, id)
	}
	carried := network.NewKey().ID()
	bind(network.RosterEntry{ID: id, Slot: slot, Holder: 9, Key: carried})
	waiting := m.world.Components.Wraith.HasEntity(m.world.Resources.Player.Slot(slot))
	if c := cursor(); c.Key != carried || c.PeerID != id || c.Holder != 0 || !waiting {
		t.Fatalf("the Wraith is participant %d held by %d under %q, a Wraith %t; want %d held by nobody under %q, still waiting",
			c.PeerID, c.Holder, c.Key, waiting, id, carried)
	}
}

// TestASuccessorOrdersWhoIsAwayByTheirWaits: a session taken over gives a newcomer
// the place of whoever has waited longest, read off the Wraiths, not the roster: an
// entry away whose cursor is no Wraith, or that has no slot, is nobody's to give, nor
// is one the roster does not count away or whose arrival back is still to apply. Who was
// on the way back, or in through a relay, was so to the host before.
func TestASuccessorOrdersWhoIsAwayByTheirWaits(t *testing.T) {
	t.Parallel()
	m := wraithWorld(
		component.CursorComponent{Slot: 0, PeerID: 1},
		component.CursorComponent{Slot: 1, PeerID: 2},
		component.CursorComponent{Slot: 2, PeerID: 3},
		component.CursorComponent{Slot: 3, PeerID: 4},
		component.CursorComponent{Slot: 4, PeerID: 6},
	)(30*time.Second, 4*time.Second, 9*time.Second, -1, 12*time.Second)
	m.world.AddSystem(arriving{{Participant: 6, Slot: 4}}, engine.SystemProfile{})
	roster := []network.RosterEntry{
		{ID: 1, Slot: 0}, // not away, whatever its cursor
		{ID: 2, Slot: 1, Away: true},
		{ID: 3, Slot: 2, Away: true},
		{ID: 4, Slot: 3, Away: true}, // back in its cursor, which no longer waits
		{ID: 5, Slot: parameter.NoPlayerSlot, Away: true},
		{ID: 6, Slot: 4, Away: true}, // its lost host crossed it back
	}
	m.returning = map[link.PeerID]returnPlace{3: {}}
	m.relayed = map[link.PeerID]*relayedJoin{3: {relay: 1}, 6: {relay: 1}}
	m.applyAuthorityChange(network.HandoffRecord{Authority: 1, Term: 2, Roster: roster}, false, 0)
	if want := []link.PeerID{3, 2}; !slices.Equal(m.awayOrder, want) || len(m.returning) != 0 || len(m.relayed) != 0 {
		t.Fatalf("away longest first reads %v, %d on the way back and %d in through a relay; want %v and nobody", m.awayOrder, len(m.returning), len(m.relayed), want)
	}
}

// arriving is a network system whose barrier holds the arrivals named.
type arriving []event.ParticipantJoinedPayload

func (arriving) Init()                                        {}
func (arriving) Priority() int                                { return 0 }
func (arriving) Name() string                                 { return "arriving" }
func (arriving) Update()                                      {}
func (a arriving) Arriving() []event.ParticipantJoinedPayload { return a }

// TestASessionARunOpensIsAwayOnlyFromWhomItKept: whom a run kept a place for is who
// is away from the session it opens, longest first; who was away from the one it
// left, on the way back to it or in through a relay, or asked to give a place up there
// stays with that session.
func TestASessionARunOpensIsAwayOnlyFromWhomItKept(t *testing.T) {
	t.Parallel()
	m := wraithWorld(
		component.CursorComponent{Slot: 1, PeerID: 2},
		component.CursorComponent{Slot: 2, PeerID: 3},
	)(4*time.Second, 9*time.Second)
	m.awayOrder, m.yielding = []link.PeerID{5}, 5
	m.returning = map[link.PeerID]returnPlace{6: {entry: network.RosterEntry{ID: 6, Slot: 4, Away: true}}}
	m.relayed = map[link.PeerID]*relayedJoin{6: {relay: 7}, 8: {relay: 7}}
	m.openAwayLocked([]network.RosterEntry{{ID: 2, Slot: 1, Away: true}, {ID: 3, Slot: 2, Away: true}})
	if want := []link.PeerID{3, 2}; !slices.Equal(m.awayOrder, want) || m.yielding != 0 || len(m.returning) != 0 || len(m.relayed) != 0 || m.nextDismissal() != 0 {
		t.Fatalf("the session opened with %v away, %d yielding, %d on the way back and %d in through a relay; want %v away and nobody else",
			m.awayOrder, m.yielding, len(m.returning), len(m.relayed), want)
	}
}

// The session layer finds the network system by asserting relayLinks at run time, so one
// method short it would find none and answer every question about paths as if alone.
var _ relayLinks = (*system.NetworkSystem)(nil)

// behind is a network system that passed on the raw artifacts of the participants named a
// moment ago, their links gone since.
type behind []uint32

func (behind) Init()                   {}
func (behind) Priority() int           { return 0 }
func (behind) Name() string            { return "behind" }
func (behind) Update()                 {}
func (behind) Reaches() bool           { return true }
func (behind) Up() uint32              { return 0 }
func (behind) Horizon() uint64         { return parameter.NetworkApplyWindowTicks }
func (behind) Carries(uint32) bool     { return false }
func (behind) Carry(uint32)            {}
func (behind) CarriedOn(_, _ uint32)   {}
func (behind) LetGo(uint32)            {}
func (behind) Gone(uint32) bool        { return false }
func (behind) Waits(uint32) bool       { return false }
func (behind) WayUp(uint32) bool       { return false }
func (behind) Carrier(uint32) uint32   { return 0 }
func (behind) RelayReturned(uint32)    {}
func (behind) LeftBehind(uint32) bool  { return false }
func (b behind) Relays(id uint32) bool { return slices.Contains(b, id) }
func (behind) HearAuthority(snapshot.CaptureHeader, *engine.TimeControl) (landed, parted bool) {
	return false, false
}

// carrying is one that carries the participants named too, each on a link that stands.
type carrying struct {
	behind
	linked []uint32
}

func (c carrying) Carrier(id uint32) uint32 {
	if slices.Contains(c.linked, id) {
		return id
	}
	return 0
}

// leaving is a network system whose barrier holds a departure of each participant named,
// one dropped's a dismissal, and none of anyone else's changes: a Wraith's place waits,
// and so will theirs.
type leaving struct {
	behind
	m       *Membership
	ids     []uint32
	dropped uint32
}

func (l *leaving) Gone(id uint32) bool {
	return id == l.dropped || slices.Contains(l.ids, id) || slices.ContainsFunc(l.m.worldRosterLocked(), func(p network.RosterEntry) bool {
		return p.Away && p.ID == link.PeerID(id)
	})
}
func (l *leaving) Waits(id uint32) bool { return id != l.dropped && l.Gone(id) }

// TestAPlaceGivenBackTakesTheSeatsThatLeftWithIt: a participant given its place back brings
// the seats its departure takes, or took, one that arrived since included, and not one that
// left before it, whose run ended, or that it dropped. Its run back in another's stead
// brings none. A place a dial has taken back, or one promised to a newcomer, is not given.
func TestAPlaceGivenBackTakesTheSeatsThatLeftWithIt(t *testing.T) {
	t.Parallel()
	const live = -1
	for name, tc := range map[string]struct {
		person, seat, late, before time.Duration
		departs                    bool
		dropped                    uint32
		superseding                bool
		held                       func(*Membership)
		want                       []uint32
	}{
		"away":                                   {person: 4 * time.Second, seat: 4 * time.Second, late: time.Second, before: 9 * time.Second, want: []uint32{2, 3, 4}},
		"its departure to apply":                 {person: live, seat: live, late: live, before: time.Second, departs: true, want: []uint32{2, 3, 4}},
		"its departure to apply, a seat dropped": {person: live, seat: live, late: live, before: time.Second, departs: true, dropped: 3, want: []uint32{2, 4}},
		"in play":                                {person: live, seat: live, late: live, before: time.Second},
		"away, for a run in its stead":           {person: 4 * time.Second, seat: 4 * time.Second, late: time.Second, before: 9 * time.Second, superseding: true, want: []uint32{2}},
		"taken back by a dial":                   {person: 4 * time.Second, held: func(m *Membership) { m.returning = map[link.PeerID]returnPlace{2: {}} }},
		"promised to a newcomer":                 {person: 4 * time.Second, held: func(m *Membership) { m.yielding = 2 }},
	} {
		m := wraithWorld(
			component.CursorComponent{Slot: 1, PeerID: 2},
			component.CursorComponent{Slot: 2, PeerID: 3, Holder: 2},
			component.CursorComponent{Slot: 3, PeerID: 4, Holder: 2},
			component.CursorComponent{Slot: 4, PeerID: 5, Holder: 2},
		)(tc.person, tc.seat, tc.late, tc.before)
		m.sessionRoster = m.worldRosterLocked()
		barrier := &leaving{m: m, dropped: tc.dropped}
		if tc.departs {
			barrier.ids = []uint32{2}
		}
		m.world.AddSystem(barrier, engine.SystemProfile{})
		if tc.held != nil {
			tc.held(m)
		}
		back := m.CrossReturn(2, tc.superseding)
		var got []uint32
		for _, ev := range m.world.Resources.Event.Queue.Consume() {
			if p, ok := ev.Payload.(*event.ParticipantJoinedPayload); ok {
				got = append(got, p.Participant)
			}
		}
		if !slices.Equal(got, tc.want) || back != (len(tc.want) != 0) {
			t.Errorf("a place %s: given back %t, arrivals crossed for %v; want %v", name, back, got, tc.want)
		}
	}
}

// TestARunGoesOnWithThePlacesOfThoseBehindIt: whose places a run leaving its session keeps.
// On :leave its own bots' alone; as a fork, those of each person behind it at a door it
// serves too, carried on a link here or heard a moment ago, with their bots, and not the
// host it lost, the relay it came in through, anyone else or a bot it never seated; and
// every player's where the session migrates, for its :host to give back.
func TestARunGoesOnWithThePlacesOfThoseBehindIt(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		door    string
		migrate bool
		lost    bool
		want    []link.PeerID
		behind  bool
	}{
		":leave":                         {door: "127.0.0.1:1", want: []link.PeerID{5}},
		"a fork":                         {door: "127.0.0.1:1", lost: true, want: []link.PeerID{4, 5, 6, 7, 8}, behind: true},
		"a fork serving no door":         {lost: true, want: []link.PeerID{5}},
		"a fork of one that migrates":    {door: "127.0.0.1:1", lost: true, migrate: true, want: []link.PeerID{1, 3, 4, 5, 6, 7, 8, 9}},
		":leave of a session that moves": {door: "127.0.0.1:1", migrate: true, want: []link.PeerID{5}},
	} {
		m := wraithWorld()()
		m.cfg, m.places = &config.Membership{Migrate: tt.migrate}, NewPlaceKeeper(nil)
		m.joinedThrough, m.relayBound = 3, tt.door
		m.world.AddSystem(carrying{behind{7}, []uint32{engine.CoordinatorParticipant, 3, 4, 5, 8}}, engine.SystemProfile{})
		bot := m.places.issue(true, network.NewKey(), nil, 4, "left")
		m.places.release(bot)
		kept, carried, behind := m.keptLocked([]network.RosterEntry{{ID: engine.CoordinatorParticipant}, {ID: 2}, {ID: 3}, {ID: 4},
			{ID: 5, Holder: 2, Key: bot.id()}, {ID: 6, Holder: 4}, {ID: 7}, {ID: 8}, {ID: 9}, {ID: 10, Holder: 2, Key: network.NewKey().ID()}}, 2, tt.lost)
		var got []link.PeerID
		for _, p := range kept {
			got = append(got, p.ID)
			if !p.Away || p.ID == 5 && (len(carried) != 1 || p.Key != carried[0].id() || p.Key == bot.id()) {
				t.Errorf("%s keeps %+v; want each place away, its bot's under a key of its own", name, p)
			}
		}
		if !slices.Equal(got, tt.want) || behind != tt.behind {
			t.Errorf("%s keeps the places of participants %v, somebody behind it %t; want %v, %t", name, got, behind, tt.want, tt.behind)
		}
	}
}

// TestAPlaceTakenBackThroughARelayKeepsItsHolder: a person's place a relay's door
// takes back stays a person's while its dial is in flight, so the bot waiting under
// it keeps a holder that is no bot, and the relay's steps find it by that dial as
// they find a new place by the holder it was held under.
func TestAPlaceTakenBackThroughARelayKeepsItsHolder(t *testing.T) {
	t.Parallel()
	const relay, person, bot, newcomer = 2, 3, 4, 5
	key := network.NewKey().ID()
	m := &Membership{sessionRoster: []network.RosterEntry{{ID: engine.CoordinatorParticipant}, {ID: relay, Slot: 1},
		{ID: person, Slot: 2, Away: true, Key: key}, {ID: bot, Slot: 3, Away: true, Holder: person},
		{ID: newcomer, Slot: 4, Holder: relay}}, relayed: map[link.PeerID]*relayedJoin{person: {relay: relay}, newcomer: {relay: relay}}}
	if p, err := m.keyedLocked([]string{key}, relay, nil, false); err != nil || p.ID != person || p.Holder != 0 {
		t.Fatalf("the relay's door took back place %d held by %d (%v); want the person's own, %d, held by nobody", p.ID, p.Holder, err, person)
	}
	offer := network.SessionOffer{Host: engine.CoordinatorParticipant, Assigned: person, Term: network.FirstTerm, Roster: m.sessionRoster}
	if err := offer.Validate(); err != nil {
		t.Fatalf("the roster a returning person is offered: %v", err)
	}
	for leaf, slot := range map[link.PeerID]uint8{person: 2, newcomer: 4} {
		if got, _, ok := m.relayedSlot(relay, leaf); !ok || got != slot {
			t.Fatalf("participant %d joins through relay %d on slot %d (%t); want slot %d", leaf, relay, got, ok, slot)
		}
		if _, _, ok := m.relayedSlot(person, leaf); ok {
			t.Fatalf("participant %d reads as joining through %d, which never asked for it", leaf, person)
		}
	}
}

// TestARelaysPreviewShowsWhoWaitsNow: what a dial at a relay's door is shown is the roster
// as the relay follows it, whoever left since its own join and waits among them, which a
// player reads its kept places off, and a host with no cursor beside it.
func TestARelaysPreviewShowsWhoWaitsNow(t *testing.T) {
	t.Parallel()
	_, relay, _ := relayedSession(t)
	relay.sessionOffer = network.SessionOffer{Host: 1, Term: network.FirstTerm, Roster: []network.RosterEntry{{ID: 1, Slot: parameter.NoPlayerSlot}, {ID: 7, Slot: 6}}}
	key := network.NewKey().ID()
	w := relay.world
	e := w.CreateEntity(core.DomainShared)
	w.Components.Cursor.SetComponent(e, component.CursorComponent{Slot: 5, PeerID: 9, Key: key})
	w.Components.Wraith.SetComponent(e, component.WraithComponent{})
	w.Resources.Player.Bind(5, e)
	preview, err := relay.relayPreview(2)
	if want := []network.RosterEntry{{ID: 1, Slot: parameter.NoPlayerSlot}, {ID: 9, Slot: 5, Away: true, Key: key}}; err != nil || !slices.Equal(preview.Roster, want) {
		t.Fatalf("a relay's door previews %+v, %v; want %+v", preview.Roster, err, want)
	}
}

// TestARelayedPlaceNotTakenGoesBack: a place given to a join a relay carries is that
// joiner's for as long as its handshake, its world and its install may each take, and
// with no arrival by relayedLife goes back as if its relay had abandoned it, on the tick
// or, in a held session, between two: a new one's identity to the pool, one taken back to
// its Wraith. Given next at the host's own door, it is that dial's, whatever its relay says.
func TestARelayedPlaceNotTakenGoesBack(t *testing.T) {
	back := network.NewKey()
	for name, tt := range map[string]struct {
		key  network.Key
		held bool
	}{"a new place": {key: network.NewKey()}, "a place taken back": {key: back},
		"a new place, held": {network.NewKey(), true}, "a place taken back, held": {back, true}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				host, relay, _ := relayedSession(t)
				host.world.AddSystem(arrivals{}, engine.SystemProfile{})
				host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Away: true, Key: back.ID()})
				before, sweep := slices.Clone(host.sessionRoster), func() { host.nextDismissal() }
				if tt.held {
					host.ctx.TimeCtl.SetHeld(true)
					sweep = host.DrainOffTick
				}
				leaf, err := relayedPlace(relay, nil, tt.key)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(3 * parameter.NetworkJoinReadyTimeout)
				if sweep(); !host.wraithKept(uint32(leaf)) {
					t.Fatal("it went back with its joiner still inside its time")
				}
				time.Sleep(relayedLife)
				if sweep(); host.wraithKept(uint32(leaf)) || !slices.Equal(host.sessionRoster, before) {
					t.Fatalf("with no arrival by its time the roster is %+v, want %+v", host.sessionRoster, before)
				}
				if err := joinAt(host.sessionAcceptor(nil, true), network.JoinerReport{}, nil, tt.key); err != nil {
					t.Fatal(err)
				}
				time.Sleep(relayedLife)
				sweep()
				if late := host.admitRelayedLocked(2, leaf, network.JoinerReport{}); late == nil || !host.wraithKept(uint32(leaf)) {
					t.Fatalf("given at the host's door, the relay's word was answered %v, the place its dial's %t; want it refused, its dial's",
						late, host.wraithKept(uint32(leaf)))
				}
			})
		})
	}
}

// TestARelayEndsItsBotsPlaceWhileItIsIn: a relay's word that a join failed dismisses a
// bot of its that is in, and nobody once that bot is away, its place its Wraith's.
func TestARelayEndsItsBotsPlaceWhileItIsIn(t *testing.T) {
	t.Parallel()
	for _, away := range []bool{false, true} {
		host, _, _ := relayedSession(t)
		host.world.AddSystem(arrivals{4}, engine.SystemProfile{})
		host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Holder: 2, Away: away, Key: network.NewKey().ID()})
		host.abandonRelayedLocked(2, 4)
		dismissed := slices.ContainsFunc(host.world.Resources.Event.Queue.Consume(), func(ev event.GameEvent) bool {
			return ev.Type == event.EventParticipantDeparted
		})
		if dismissed == away {
			t.Errorf("a relay's bot, away %t, was dismissed %t by its relay's word that its join failed", away, dismissed)
		}
	}
}

// arrivals is a network system that has applied the arrival of the participants named.
type arrivals []uint32

func (arrivals) Init()                      {}
func (arrivals) Priority() int              { return 0 }
func (arrivals) Name() string               { return "arrivals" }
func (arrivals) Update()                    {}
func (a arrivals) CrossedIn(id uint32) bool { return slices.Contains(a, id) }

// TestARelayedArrivalCrossesOnce: a relay's word that a joiner is in crosses its arrival
// where the place was given through that relay, and once: no other relay's word does,
// nor a second of its own.
func TestARelayedArrivalCrossesOnce(t *testing.T) {
	t.Parallel()
	host, relay, deep := relayedSession(t)
	leaf, err := relayedPlace(relay, nil, network.NewKey())
	if err != nil {
		t.Fatal(err)
	}
	ready := func(r *Membership) error {
		_, err := r.askAuthority(network.RelayJoin{Step: network.RelayReady, Leaf: leaf, Report: network.JoinerReport{Holder: 2}})
		return err
	}
	if other, first, second := ready(deep), ready(relay), ready(relay); other == nil || first != nil || second == nil {
		t.Errorf("the arrival of a place given through relay 2 was answered %v to relay 3, then %v and %v to relay 2; want the second taken alone",
			other, first, second)
	}
	crossed := 0
	for _, ev := range host.world.Resources.Event.Queue.Consume() {
		if ev.Type == event.EventParticipantJoined {
			crossed++
		}
	}
	if crossed != 1 {
		t.Errorf("the arrival crossed %d times, want once", crossed)
	}
}

// TestARunsRelayIsNamedAsItsSessionOpens: the relay a run joined through is named to the
// network system as its session opens and not as its authority changes, since that system
// forgets one that departed or went over to another host. It is still the door this run
// redials while its place is its own, away included, and not once it left for good.
func TestARunsRelayIsNamedAsItsSessionOpens(t *testing.T) {
	t.Parallel()
	const relay = 2
	_, _, deep := relayedSession(t)
	deep.world.Resources.Network = engine.NewNetworkResource(network.NewMesh().Node(3))
	_, deep.authority, _ = converge.New(tickless{}, snapshot.Telemetry{}, deep.world.Resources.Status)
	deep.openAuthorityLocked(network.SessionOffer{Host: 1, Relay: relay, Term: network.FirstTerm, Roster: deep.sessionRoster}, 3)
	r := deep.world.Resources.Network
	if r.Relay != relay {
		t.Fatalf("a run that joined through participant %d names %d", relay, r.Relay)
	}
	r.Relay = 0
	if deep.publishAuthorityResourceLocked(); r.Relay != 0 {
		t.Errorf("a relay forgotten since is named again, participant %d, as the authority changes", r.Relay)
	}
	for _, tt := range []struct {
		final bool
		want  link.PeerID
	}{{false, relay}, {true, 0}} {
		if deep.participantDeparted(relay, tt.final); deep.joinedThrough != tt.want {
			t.Errorf("its relay departed, for good %t, a run redials the door of participant %d, want %d", tt.final, deep.joinedThrough, tt.want)
		}
	}
}

// TestARelayedPlaceNamesTheLinkItsJoinerIsCarriedOn: a place given to a relayed join
// names whom its joiner is behind, the relay it joins at, so its artifacts come on that
// relay's link wherever it moves: at the host, and at each relay between them. That relay
// holds a link to it and names none, a join refused names nobody, and one given up, or
// whose answer finds nobody to pass it to, leaves nobody to speak for its joiner at either.
func TestARelayedPlaceNamesTheLinkItsJoinerIsCarriedOn(t *testing.T) {
	t.Parallel()
	host, relay, deep := relayedSession(t)
	for _, tt := range []struct {
		at   *Membership
		want [3]uint32 // whom the host, the relay and the one behind it name
	}{{deep, [3]uint32{3, 3, 0}}, {relay, [3]uint32{2, 0, 0}}} {
		leaf, err := relayedPlace(tt.at, nil, network.NewKey())
		if err != nil {
			t.Fatal(err)
		}
		var got [3]uint32
		for i, m := range []*Membership{host, relay, deep} {
			got[i] = linksOf(m).carried[uint32(leaf)]
		}
		if got != tt.want {
			t.Errorf("a join at relay %d names its joiner behind %v, want %v", tt.at.localParticipant(), got, tt.want)
		}
		relay.passRelayJoinLocked(9, network.RelayJoin{Step: network.RelayAbandon, Leaf: leaf})
		if on := linksOf(relay).carried[uint32(leaf)]; on != tt.want[1] {
			t.Errorf("a join given up on another link than its joiner's leaves that one behind %d at the relay, want %d", on, tt.want[1])
		}
		tt.at.relayRelease(leaf)
		if h, r := linksOf(host).carried[uint32(leaf)], linksOf(relay).carried[uint32(leaf)]; h != 0 || r != 0 {
			t.Errorf("a join relay %d gave up leaves its joiner behind %d at the host and %d at the relay", tt.at.localParticipant(), h, r)
		}
	}
	_, err := deep.relayAssign(3, network.Admission{Nonce: "not issued"})
	if on, named := linksOf(relay).carried[0]; err == nil || named {
		t.Errorf("a join answered %v named nobody as behind %d at the relay it passed", err, on)
	}
	delete(relay.SessionTransport().(wire).runs, 3)
	lost, _ := json.Marshal(network.RelayAdmit{Path: []link.PeerID{3}, Offer: network.SessionOffer{Assigned: 7}}) // plain data cannot fail to encode
	relay.onRelayJoin(uint8(network.MsgRelayAdmit), 1, lost)
	if on := linksOf(relay).carried[7]; on != 0 {
		t.Errorf("a place that could not be passed down leaves its joiner behind %d", on)
	}
}

// TestNobodySpeaksForAPlaceGivenUp: a place a dial at this run's own door gives up, a new
// one or one taken back, and each that a handoff's roster has away or lacks, is left
// behind nobody, whoever spoke for it before; one that is in is heard where it was. The
// word of its last run names nobody for a place that waits, as one's that is in does.
func TestNobodySpeaksForAPlaceGivenUp(t *testing.T) {
	t.Parallel()
	host, _, _ := relayedSession(t) // where 2 speaks for 3
	carried := linksOf(host).carried
	carried[4], carried[5], carried[6], carried[7] = 2, 2, 2, 2
	host.returning = map[link.PeerID]returnPlace{4: {entry: network.RosterEntry{ID: 4, Slot: 3, Away: true}}}
	host.releaseParticipant(4)
	host.releaseParticipant(5)
	if got := [4]uint32{carried[4], carried[5], carried[6], carried[7]}; got != [4]uint32{0, 0, 2, 2} {
		t.Errorf("with participants 4 and 5 given up, 4 to 7 are behind %v, want nobody for those two alone", got)
	}
	linksOf(host).gone = 4
	for _, id := range []uint32{4, 5} {
		host.CarriedOn(id, 2)
	}
	if carried[4] != 0 || carried[5] != 2 {
		t.Errorf("by their own reports 4, whose place waits, and 5, which is in, are behind %d and %d, want 0 and 2", carried[4], carried[5])
	}
	roster := append(slices.Clone(host.sessionRoster), network.RosterEntry{ID: 6, Slot: 5, Away: true})
	host.applyAuthorityChange(network.HandoffRecord{Authority: 1, Term: 2, Roster: roster}, false, 0)
	if got := [3]uint32{carried[3], carried[6], carried[7]}; got != [3]uint32{2, 0, 0} {
		t.Errorf("a handoff that has participant 6 away and lacks 7 leaves 3, 6 and 7 behind %v, want 3 alone behind 2", got)
	}
}

// peered is a wire whose run holds a link to each of peers too.
type peered struct {
	wire
	peers []uint32
}

func (p peered) Peers() []uint32 { return p.peers }

// TestAnIdentityOnALinkHereIsNobodyElsesYet: a host that took the session over knows no
// join on its way in, and gives its identity out again. The relay that joiner is still on
// a link of gives it back and has the next dial retry, its own or that of a relay behind
// it, until that link goes; a place taken back is given whatever link stands under it.
func TestAnIdentityOnALinkHereIsNobodyElsesYet(t *testing.T) {
	t.Parallel()
	host, relay, deep := relayedSession(t)
	host.world.AddSystem(arrivals{}, engine.SystemProfile{})
	before, own := slices.Clone(host.sessionRoster), relay.SessionTransport().(wire)
	linked := func(peers ...uint32) {
		relay.world.Resources.Network = engine.NewNetworkResource(peered{own, peers})
	}
	first, err := relayedPlace(relay, nil, network.NewKey())
	if err != nil {
		t.Fatal(err)
	}
	host.sessionRoster, host.relayed = slices.Clone(before), nil // the cursors', as a new host's is
	linked(uint32(first))
	for _, at := range []*Membership{relay, deep} {
		if leaf, err := relayedPlace(at, nil, network.NewKey()); network.RetryOf(err) != network.RetrySoon || !slices.Equal(host.sessionRoster, before) {
			t.Fatalf("the next dial, at relay %d, was given %d, %v, with %d on the roster; want a retry and the place gone back",
				at.localParticipant(), leaf, err, len(host.sessionRoster))
		}
	}
	if err := host.admitRelayedLocked(2, first, network.JoinerReport{Holder: 2}); err == nil {
		t.Fatal("the joiner the lost host seated was let in as the next one")
	}
	linked()
	if leaf, err := relayedPlace(relay, nil, network.NewKey()); err != nil || leaf != first {
		t.Fatalf("its link gone, the next dial was given %d, %v; want %d", leaf, err, first)
	}
	back := network.NewKey()
	host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 9, Slot: 8, Away: true, Key: back.ID()})
	linked(9)
	if leaf, err := relayedPlace(relay, nil, back); err != nil || leaf != 9 {
		t.Fatalf("a player back for its place over a link that stands was given %d, %v; want 9", leaf, err)
	}
}

// TestARelayedJoinEndsWithItsRelay: a place given to a relayed joiner, a new one or one
// taken back, goes back on the host's next tick once the relay it joins at is away or has
// left for good, though the link it was asked on stands, or the participant on that link
// though the relay is in: that relay's word is taken no more, nor another's for it.
func TestARelayedJoinEndsWithItsRelay(t *testing.T) {
	t.Parallel()
	for _, gone := range []uint32{2, 3} { // the link's, and the relay
		for _, how := range [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
			final, back := how[0], how[1]
			host, _, deep := relayedSession(t)
			host.world.AddSystem(arrivals{}, engine.SystemProfile{})
			key, kept := network.NewKey(), network.NewKey()
			host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Away: true, Key: kept.ID()})
			if back {
				key = kept
			}
			leaf, err := relayedPlace(deep, nil, key)
			if err != nil {
				t.Fatal(err)
			}
			if host.nextDismissal(); !host.wraithKept(uint32(leaf)) {
				t.Fatal("it went back with its relay there")
			}
			host.participantDeparted(gone, final)
			if host.nextDismissal(); host.relayed[leaf] != nil || host.wraithKept(uint32(leaf)) {
				t.Errorf("participant %d gone, for good %t, a place taken back %t is still held", gone, final, back)
			}
		}
	}
}

// TestARelaysLinkHasFewJoinsOnTheirWayIn: the relays on one of the host's links have
// relayedKept new places given and not yet taken between them, whichever of them asks, and
// the next is refused as passing in a moment, which a seat and a person's dial retry. A
// joiner that is in, a place given back or the link's own participant gone makes room for
// it, and a player back for its own place takes none.
func TestARelaysLinkHasFewJoinsOnTheirWayIn(t *testing.T) {
	t.Parallel()
	host, relay, deep := relayedSession(t)
	host.world.AddSystem(arrivals{}, engine.SystemProfile{})
	back := network.NewKey()
	host.sessionRoster = append(host.sessionRoster, network.RosterEntry{ID: 4, Slot: 3, Away: true, Key: back.ID()})
	var given []link.PeerID
	for i := range relayedKept {
		leaf, err := relayedPlace([]*Membership{relay, deep}[i%2], nil, network.NewKey())
		if err != nil {
			t.Fatalf("join %d of the %d a link has on their way in: %v", i+1, relayedKept, err)
		}
		given = append(given, leaf)
	}
	next := func(room string) {
		t.Helper()
		if _, err := relayedPlace(relay, nil, network.NewKey()); err == nil || network.RetryOf(err) != network.RetrySoon {
			t.Fatalf("%s, one more was answered %v; want it told to retry in a moment", room, err)
		}
	}
	next("with as many on their way in as a link has")
	challenge, err := relay.relayNonce()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := relay.relayAssign(2, network.Admission{Nonce: challenge, Seat: network.SeatChoice{New: true, Drop: []string{back.ID()}},
		Proofs: []network.Proof{network.NewKey().Prove(challenge, nil), back.Prove(challenge, nil)}}); err == nil || len(host.dropping) != 0 {
		t.Fatalf("a seat past the link's share was answered %v, and gives up %v; want it refused, and nothing", err, host.dropping)
	}
	if leaf, err := relayedPlace(relay, nil, network.NewKey(), back); err != nil || leaf != 4 {
		t.Fatalf("with as many on their way in as a link has, a player back for its place was given %d, %v; want it", leaf, err)
	}
	if err := host.admitRelayedLocked(2, given[0], network.JoinerReport{Holder: 2}); err != nil {
		t.Fatal(err)
	}
	host.abandonRelayedLocked(3, given[1])
	for range 2 {
		if _, err := relayedPlace(deep, nil, network.NewKey()); err != nil {
			t.Fatalf("with one in and one given back, one more was refused: %v", err)
		}
	}
	next("with their room taken")
	if err := joinAt(host.sessionAcceptor(nil, true), network.JoinerReport{}, nil); err != nil {
		t.Fatalf("a dial at the host's own door was refused for a relay's joins: %v", err)
	}
	host.participantDeparted(2, false)
	host.nextDismissal()
	if _, err := relayedPlace(relay, nil, network.NewKey()); err != nil {
		t.Fatalf("back from a link it lost, a relay was refused for the joins that link carried: %v", err)
	}
}

// TestTheRelaysOnOneLinkShareTheirChallenges: the relays on one of the host's links have
// as many challenges outstanding between them as one door holds dials from its question
// to their seat, each good until then. One more ends the asking relay's own oldest there,
// the link's where it has none, whenever they were asked for, and never another link's.
func TestTheRelaysOnOneLinkShareTheirChallenges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host, relay, deep := relayedSession(t)
		door := link.DefaultConfig()
		share := door.MaxHandshakes + door.MaxPrepared
		ask := func(n int, apart time.Duration) (challenges []string) {
			for i := range n {
				c, err := []*Membership{relay, deep}[i%2].relayNonce()
				if err != nil {
					t.Fatal(err)
				}
				challenges = append(challenges, c)
				time.Sleep(apart)
			}
			return challenges
		}
		good := func(by link.PeerID, challenge string) bool {
			_, err := host.relayedKeys(by, network.RelayJoin{Challenge: challenge, Keys: []network.Proof{network.NewKey().Prove(challenge, nil)}})
			return err == nil
		}
		other := host.issueRelayNonce(4, 4)
		time.Sleep(time.Second)
		if asked := ask(share, time.Millisecond); !good(2, asked[0]) || !good(3, asked[1]) {
			t.Error("a dial of a door as full as it gets was told its challenge is none of the session's")
		}
		if asked := ask(share+2, time.Millisecond); good(2, asked[0]) || good(3, asked[1]) || !good(2, asked[2]) {
			t.Error("with a link two challenges past its share, its two oldest did not give way alone")
		}
		asked := ask(share, time.Millisecond)
		if _, err := deep.relayNonce(); err != nil || !good(2, asked[0]) || good(3, asked[1]) {
			t.Errorf("one more asked by a relay (%v) ended another's challenge on its link, not its own oldest", err)
		}
		if _, err := host.relayedKeys(3, network.RelayJoin{Challenge: asked[1]}); network.RetryOf(err) != network.RetrySoon {
			t.Errorf("a dial whose challenge gave way was answered %v; want it told to retry in a moment", err)
		}
		if ask(2*share, 0); len(host.relayNonces) != share+1 {
			t.Errorf("asked in one instant, a link has %d challenges outstanding, want its share of %d", len(host.relayNonces)-1, share)
		}
		if !good(4, other) {
			t.Error("another link's challenge, the oldest of all, gave way to a link past its share")
		}
	})
}

// TestTheDoorAForkKeptTakesBackPeopleAlone: the -relay door a fork keeps gives
// a key the place of a person it holds and never a bot's, which comes back through
// its holder, whoever the roster names that holder.
func TestTheDoorAForkKeptTakesBackPeopleAlone(t *testing.T) {
	t.Parallel()
	person, bot := network.NewKey().ID(), network.NewKey().ID()
	m := &Membership{sessionRoster: []network.RosterEntry{{ID: engine.CoordinatorParticipant},
		{ID: 2, Slot: 1, Away: true, Key: person},
		{ID: 3, Slot: 2, Away: true, Key: bot, Holder: engine.CoordinatorParticipant}}}
	if p, err := m.keyedLocked([]string{bot}, 0, nil, true); err != nil || p.ID != 0 {
		t.Fatalf("the kept door gave a bot's key place %d (%v); want none", p.ID, err)
	}
	if p, err := m.keyedLocked([]string{person}, 0, nil, true); err != nil || p.ID != 2 {
		t.Fatalf("the kept door gave the person's key place %d (%v); want its own, 2", p.ID, err)
	}
	if p, err := m.keyedLocked([]string{bot}, 0, nil, false); err != nil || p.ID != 3 {
		t.Fatalf("another door gave the authority's bot place %d (%v); want its own, 3", p.ID, err)
	}
}

// restarts is a system that counts the restarts of every wait it is asked for.
type restarts struct{ asked int }

func (*restarts) Init()                 {}
func (*restarts) Priority() int         { return 0 }
func (*restarts) Name() string          { return "restarts" }
func (*restarts) Update()               {}
func (r *restarts) RestartWraithWaits() { r.asked++ }

// TestADoorOpenedStartsWaitsOverOnlyForSomebodyAway: the door a run opens on a
// session that had none has the authority start every wait over where the roster
// counts somebody away, and asks nothing of a session nobody is away from.
func TestADoorOpenedStartsWaitsOverOnlyForSomebodyAway(t *testing.T) {
	t.Parallel()
	for _, away := range []bool{false, true} {
		m := wraithWorld()()
		asked := &restarts{}
		m.world.AddSystem(asked, engine.SystemProfile{})
		m.sessionRoster = []network.RosterEntry{{ID: 1}, {ID: 2, Slot: 1, Away: away}}
		m.restartWaitsLocked()
		if want := map[bool]int{true: 1}[away]; asked.asked != want {
			t.Fatalf("with somebody away %t the opening asked for %d restarts, want %d", away, asked.asked, want)
		}
	}
}
