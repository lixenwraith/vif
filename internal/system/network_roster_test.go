package system

import (
	"cmp"
	"slices"
	"strings"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// rosterChange is one roster change of participant 7 in slot 2, as its authority
// crosses it: an arrival, or a departure that keeps its place or gives it up.
type rosterChange struct{ arrives, dismissed bool }

var (
	leaves  = rosterChange{}
	dropped = rosterChange{dismissed: true}
	arrives = rosterChange{arrives: true}
)

// crossRoster schedules each change on net's barrier, in order, from source.
func crossRoster(net *NetworkSystem, source uint32, changes ...rosterChange) {
	for _, c := range changes {
		ev := event.GameEvent{Type: event.EventParticipantDeparted, Origin: event.OriginSession, Domain: core.DomainPlayer,
			Payload: &event.ParticipantDepartedPayload{Participant: 7, Slot: 2, Dismissed: c.dismissed}}
		if c.arrives {
			ev.Type, ev.Payload = event.EventParticipantJoined, &event.ParticipantJoinedPayload{Participant: 7, Slot: 2}
		}
		net.schedule(ev)
		net.scheduled[len(net.scheduled)-1].source = source
	}
}

// applyRoster applies what the barrier holds due as a tick's dispatch does, every
// roster change in one pass and what they asked of the cursors in the next, and
// reports whether one was due.
func applyRoster(w *engine.World, net *NetworkSystem) (applied bool) {
	cursors := ready(NewCursorSystem(w)).(*CursorSystem)
	net.applyDue(net.lastApplyTick)
	for _, ev := range slices.Clone(w.Resources.Event.Queue.Consume()) { // the queue reuses the slice
		applied = true
		net.HandleEvent(ev)
	}
	for _, asked := range w.Resources.Event.Queue.Consume() {
		cursors.HandleEvent(asked)
	}
	return applied
}

// linkedHolderWorld is holderWorld on a port linked to participant 7, with the mesh
// that links them.
func linkedHolderWorld(t *testing.T) (*engine.World, *NetworkSystem, map[uint32]bool, *link.Mesh) {
	t.Helper()
	w, net, finals := holderWorld(t)
	mesh := network.NewMesh()
	mesh.Link(1, 7)
	w.Resources.Network.Port = mesh.Node(1)
	net.drainWith(mesh.Node(1), mesh.Node(1).Drain)
	w.Resources.Event.Queue.Consume()
	return w, net, finals, mesh
}

// returnedWorld is a guest's world, participant 7 with its cursor live in slot 2,
// which the run took back from the run that left it there.
func returnedWorld(t *testing.T) (*engine.World, *NetworkSystem) {
	t.Helper()
	w, _, _ := testCursorWorld(t)
	spawnRemoteCursor(t, w, 2, 25, 5, 7)
	port, far := network.NewLoopbackPair(7, 1)
	t.Cleanup(func() { _ = port.Close(); _ = far.Close() })
	w.Resources.Network = engine.NewNetworkResource(port)
	w.RunSafe(w.LatchSession)
	net := ready(NewNetworkSystem(w)).(*NetworkSystem)
	w.RunSafe(func() { w.Supersede(true) })
	net.barrierActive.Store(true)
	return w, net
}

// drives reports whether this run drives the cursor in slot 2.
func drives(w *engine.World) bool {
	c, _ := w.Components.Cursor.GetComponent(w.Resources.Player.Slot(2))
	return c.Control == component.ControlLocal && w.Resources.Player.LocalSlot() == 2
}

// TestTheDepartingAreThoseTheAuthorityCrossedOutAndNothingBroughtBack: a participant
// reads as departing while the last roster change the barrier holds for it is its
// authority's departure that keeps its place, with no dismissal scheduled for it.
func TestTheDepartingAreThoseTheAuthorityCrossedOutAndNothingBroughtBack(t *testing.T) {
	for name, tc := range map[string]struct {
		source  uint32
		changes []rosterChange
		void    bool
		want    []uint32
	}{
		"crossed out":                      {source: 1, changes: []rosterChange{leaves}, want: []uint32{7}},
		"dropped":                          {source: 1, changes: []rosterChange{dropped}},
		"brought back":                     {source: 1, changes: []rosterChange{leaves, arrives}},
		"crossed out again":                {source: 1, changes: []rosterChange{leaves, arrives, leaves}, want: []uint32{7}},
		"dropped, its link lost behind it": {source: 1, changes: []rosterChange{dropped, leaves}},
		"crossed out by a guest":           {source: 2, changes: []rosterChange{leaves}},
		"crossed out, the crossing void":   {source: 1, changes: []rosterChange{leaves}, void: true},
		"nothing scheduled":                {source: 1},
	} {
		_, net, _ := holderWorld(t)
		crossRoster(net, tc.source, tc.changes...)
		if tc.void {
			net.scheduled[0].void = true
		}
		if got := net.Departing(); !slices.Equal(got, tc.want) {
			t.Fatalf("%s: departing %v, want %v", name, got, tc.want)
		}
	}
}

// TestAPlaceIsGoneWhileItWaitsOrIsAboutTo: a participant that is away, or whose departure
// is still to apply, is gone until an arrival stands behind that; and its place waits for
// it, to be given back, unless a dismissal takes it.
func TestAPlaceIsGoneWhileItWaitsOrIsAboutTo(t *testing.T) {
	for name, tc := range map[string]struct {
		changes     []rosterChange
		away        bool
		reset       bool // which interrupted the changes, for the new game to cross again
		gone, waits bool
	}{
		"in":                                {},
		"crossed out":                       {changes: []rosterChange{leaves}, gone: true, waits: true},
		"dropped":                           {changes: []rosterChange{dropped}, gone: true},
		"brought back":                      {changes: []rosterChange{leaves, arrives}},
		"away":                              {away: true, gone: true, waits: true},
		"away and dropped":                  {away: true, changes: []rosterChange{dropped}, gone: true},
		"away, its arrival crossed":         {away: true, changes: []rosterChange{arrives}},
		"away, back and crossed out behind": {away: true, changes: []rosterChange{arrives, leaves}, gone: true, waits: true},
		"crossed out as a game ended":       {changes: []rosterChange{leaves}, reset: true, gone: true, waits: true},
		"dropped as a game ended":           {changes: []rosterChange{dropped}, reset: true, gone: true},
		"away, back as a game ended":        {away: true, changes: []rosterChange{arrives}, reset: true},
	} {
		w, net, _ := holderWorld(t)
		if tc.away {
			w.Components.Wraith.SetComponent(w.Resources.Player.Slot(2), component.WraithComponent{})
		}
		crossRoster(net, 1, tc.changes...)
		if tc.reset {
			net.Init()
		}
		if gone, waits := net.Gone(7), net.Waits(7); gone != tc.gone || waits != tc.waits {
			t.Errorf("a participant %s is gone %t, its place waiting %t; want %t and %t", name, gone, waits, tc.gone, tc.waits)
		}
	}
}

// TestADepartureItsArrivalStandsBehindLeavesItsPlaceLinked: a departure with its
// participant's arrival behind it, due at its tick or a later one, tells the session
// layer nothing and closes no link, and neither does one whose place a dial is
// taking back; one alone, or the last of its participant's changes, does both.
func TestADepartureItsArrivalStandsBehindLeavesItsPlaceLinked(t *testing.T) {
	for name, tc := range map[string]struct {
		changes      []rosterChange
		later, back  bool // the arrival applies a tick later; the session layer answers a dial has the place
		told, linked bool
	}{
		"alone":                        {changes: []rosterChange{leaves}, told: true},
		"its arrival behind it":        {changes: []rosterChange{leaves, arrives}, linked: true},
		"its arrival a tick behind it": {changes: []rosterChange{leaves, arrives}, later: true, linked: true},
		"its arrival and another departure behind it": {changes: []rosterChange{leaves, arrives, leaves}, told: true},
		"its place being taken back":                  {changes: []rosterChange{leaves}, back: true, told: true, linked: true},
	} {
		w, net, finals, mesh := linkedHolderWorld(t)
		told := 0
		w.Resources.Network.OnDeparture = func(id uint32, final bool) bool {
			if id == 7 {
				told++
			}
			finals[id] = final
			return tc.back
		}
		crossRoster(net, 1, tc.changes...)
		if tc.later {
			net.scheduled[1].applyTick++
		}
		applyRoster(w, net)
		if tc.later && (told != 0 || !mesh.Node(1).Connected(7)) {
			t.Fatalf("%s: before its arrival applied the session layer was told %d times, linked %v", name, told, mesh.Node(1).Connected(7))
		}
		for net.lastApplyTick++; applyRoster(w, net); net.lastApplyTick++ {
		}
		if got := mesh.Node(1).Connected(7); told != map[bool]int{true: 1}[tc.told] || got != tc.linked {
			t.Fatalf("%s: the session layer was told %d times and the link stands %v, want told %v, linked %v",
				name, told, got, tc.told, tc.linked)
		}
	}

	// An arrival pushed for a tick whose handlers never took it stands behind no later one
	w, net, _, mesh := linkedHolderWorld(t)
	crossRoster(net, 1, arrives)
	net.applyDue(net.lastApplyTick)
	w.Resources.Event.Queue.Consume()
	net.lastApplyTick++
	crossRoster(net, 1, leaves)
	if applyRoster(w, net); mesh.Node(1).Connected(7) {
		t.Fatal("a departure kept its link for an arrival of an earlier tick that no handler took")
	}
}

// TestADepartureIsAnnouncedOnceForEachTimeItsParticipantIsIn: a lost link crosses
// one departure however often it is noticed or joined again, and another only once
// an arrival is the last change scheduled for its participant; a guest, sent none
// by a held authority, floods one for each join through it. The link a departure
// closed as it applied is that departure's, whatever arrival is scheduled since.
func TestADepartureIsAnnouncedOnceForEachTimeItsParticipantIsIn(t *testing.T) {
	plain := event.ParticipantDepartedPayload{Participant: 7, Slot: 2}
	w, net, _, mesh := linkedHolderWorld(t)
	port := mesh.Node(1)
	lose := func() []event.ParticipantDepartedPayload {
		mesh.Node(7).Disconnect(1)
		net.drainWith(port, port.Drain)
		return departures(w)
	}
	if got := lose(); !slices.Equal(got, []event.ParticipantDepartedPayload{plain}) {
		t.Fatalf("a lost link crossed %+v, want %+v", got, plain)
	}
	if net.noticeDeparture(7, false); len(departures(w)) != 0 {
		t.Fatal("a departure noticed twice was crossed twice")
	}
	crossRoster(net, 1, leaves) // as the barrier takes the one crossed
	mesh.Link(1, 7)
	if got := lose(); len(got) != 0 {
		t.Fatalf("a link joined again and lost, no arrival crossed between, crossed %+v", got)
	}
	crossRoster(net, 1, arrives)
	mesh.Link(1, 7)
	if got := lose(); !slices.Equal(got, []event.ParticipantDepartedPayload{plain}) {
		t.Fatalf("the link lost behind a scheduled arrival crossed %+v, want %+v", got, plain)
	}
	crossRoster(net, 1, leaves)
	if net.noticeDeparture(7, false); len(departures(w)) != 0 {
		t.Fatal("a departure scheduled behind that arrival was crossed again on a second notice")
	}

	w, net, _, mesh = linkedHolderWorld(t)
	port = mesh.Node(1)
	crossRoster(net, 1, leaves)
	applyRoster(w, net)
	crossRoster(net, 1, arrives)
	if net.drainWith(port, port.Drain); len(departures(w)) != 0 || port.Connected(7) {
		t.Fatalf("the link a departure closed crossed another (still linked: %v)", port.Connected(7))
	}
	mesh.Link(1, 7)
	if got := lose(); !slices.Equal(got, []event.ParticipantDepartedPayload{plain}) {
		t.Fatalf("a link opened since, and lost, crossed %+v, want %+v", got, plain)
	}

	flood := &linkedPort{peers: []uint32{1}}
	guest := sessionSystem(t, 2, 100, flood)
	for joins := 1; joins <= 2; joins++ {
		for _, in := range []link.Inbound{{Kind: link.InboundConnect, Peer: 7, Served: true}, {Kind: link.InboundDisconnect, Peer: 7}} {
			guest.drainWith(flood, func(buf []link.Inbound) int { buf[0] = in; return 1 })
		}
		if len(flood.flooded) != joins {
			t.Fatalf("a guest its participant joined through %d time(s), lost each time, flooded %d notice(s)", joins, len(flood.flooded))
		}
	}
}

// TestASeatGoesWithItsHolderWheneverItArrives: a seat whose arrival applies in the tick its
// holder departs in, ahead of that or behind, or after it, waits with its holder, or goes
// for good where the holder was dismissed. One whose holder is back by then, or holds seats
// and no cursor as the first host may, plays.
func TestASeatGoesWithItsHolderWheneverItArrives(t *testing.T) {
	joins := func(id, holder uint32, slot uint8) event.GameEvent {
		return event.GameEvent{Type: event.EventParticipantJoined, Origin: event.OriginSession, Domain: core.DomainPlayer,
			Payload: &event.ParticipantJoinedPayload{Participant: id, Slot: slot, Holder: holder}}
	}
	parts := func(dismissed bool) event.GameEvent {
		return event.GameEvent{Type: event.EventParticipantDeparted, Origin: event.OriginSession, Domain: core.DomainPlayer,
			Payload: &event.ParticipantDepartedPayload{Participant: 7, Slot: 2, Dismissed: dismissed}}
	}
	const seat, slot = 9, 4
	const plays, waits, gone = "plays", "waits", "is gone for good"
	for name, tc := range map[string]struct {
		crossed []event.GameEvent
		apart   bool // each a tick behind the one before
		want    string
	}{
		"ahead of its holder's departure":            {crossed: []event.GameEvent{joins(seat, 7, slot), parts(false)}, want: waits},
		"ahead of its holder's dismissal":            {crossed: []event.GameEvent{joins(seat, 7, slot), parts(true)}, want: gone},
		"behind its holder's departure":              {crossed: []event.GameEvent{parts(false), joins(seat, 7, slot)}, want: waits},
		"behind its holder's dismissal":              {crossed: []event.GameEvent{parts(true), joins(seat, 7, slot)}, want: gone},
		"a tick after its holder's departure":        {crossed: []event.GameEvent{parts(false), joins(seat, 7, slot)}, apart: true, want: waits},
		"a tick after its holder's dismissal":        {crossed: []event.GameEvent{parts(true), joins(seat, 7, slot)}, apart: true, want: gone},
		"behind its holder's return":                 {crossed: []event.GameEvent{parts(false), joins(7, 0, 2), joins(seat, 7, slot)}, want: plays},
		"behind its holder's own arrival":            {crossed: []event.GameEvent{joins(10, 0, 5), joins(seat, 10, slot)}, want: plays},
		"beside its holder":                          {crossed: []event.GameEvent{joins(seat, 7, slot)}, want: plays},
		"held by an authority that drives no cursor": {crossed: []event.GameEvent{joins(seat, 1, slot)}, want: plays},
	} {
		w, net, finals := holderWorld(t)
		for i, ev := range tc.crossed {
			net.schedule(ev)
			if tc.apart {
				net.scheduled[i].applyTick += uint64(i)
			}
		}
		for range len(tc.crossed) {
			applyRoster(w, net)
			net.lastApplyTick++
		}
		e := w.Resources.Player.Slot(slot)
		got := gone
		if c, _ := w.Components.Cursor.GetComponent(e); c.PeerID == seat {
			got = plays
			if w.Components.Wraith.HasEntity(e) {
				got = waits
			}
		}
		if final, told := finals[seat]; got != tc.want || told != (tc.want != plays) || final != (tc.want == gone) {
			t.Errorf("a seat arriving %s %s, its session layer told %t, for good %t; want one that %s", name, got, told, final, tc.want)
		}
	}
}

// TestAHolderANewGameRebuildsIsHere: a seat arriving in a reset's own tick, its holder's
// cursor cleared and to be built again, neither waits nor goes.
func TestAHolderANewGameRebuildsIsHere(t *testing.T) {
	w, net, _ := holderWorld(t)
	w.Resources.Player.PrepareRestore([]engine.CursorRosterEntry{{Slot: 2, PeerID: 7, Control: component.ControlRemote}})
	w.DestroyEntity(w.Resources.Player.Slot(2))
	if gone, dismissed := net.holderGone(7); gone || dismissed {
		t.Fatalf("a holder a new game is rebuilding reads as gone %t, dismissed %t", gone, dismissed)
	}
}

// TestAPlaceTheMapHasNoCellForIsGivenUpAtOnce: a participant that leaves in the tick it
// arrives in, its cursor made nowhere for want of a free cell, has no Wraith to wait in, so
// the session layer hears in that tick that its place is free, unless it is on its way back.
func TestAPlaceTheMapHasNoCellForIsGivenUpAtOnce(t *testing.T) {
	for _, tc := range []struct{ walled, back, freed bool }{{walled: true, freed: true}, {walled: true, back: true}, {}} {
		walled := tc.walled
		w, net, finals := holderWorld(t)
		if walled {
			config := w.Resources.Config
			for y := range config.MapHeight {
				for x := range config.MapWidth {
					wall := w.CreateEntity(core.DomainShared)
					w.Components.Wall.SetComponent(wall, component.WallComponent{BlockMask: component.WallBlockAll})
					w.Positions.SetPosition(wall, component.PositionComponent{X: x, Y: y})
				}
			}
		}
		for _, ev := range []event.GameEvent{
			{Type: event.EventParticipantJoined, Payload: &event.ParticipantJoinedPayload{Participant: 9, Slot: 4}},
			{Type: event.EventParticipantDeparted, Payload: &event.ParticipantDepartedPayload{Participant: 9, Slot: 4}},
		} {
			ev.Origin, ev.Domain = event.OriginSession, core.DomainPlayer
			net.schedule(ev)
		}
		if tc.back {
			net.schedule(event.GameEvent{Type: event.EventParticipantJoined, Origin: event.OriginSession, Domain: core.DomainPlayer,
				Payload: &event.ParticipantJoinedPayload{Participant: 9, Slot: 4}})
			net.scheduled[2].applyTick++
			net.lastApplyTick = net.scheduled[0].applyTick
		}
		applyRoster(w, net)
		net.pushSessionRecords(nil)
		if placed := w.Resources.Player.Slot(4) != 0; placed == walled || finals[9] != tc.freed {
			t.Errorf("on a map walled over %t, on its way back %t, its cursor is made %t and its place given up %t; want them %t and %t",
				walled, tc.back, placed, finals[9], !walled, tc.freed)
		}
	}
}

// TestALinkBackIsHeard: a participant marked departed is heard on a link open again, and
// marked no more where no departure crossed for it, at a guest and at one that took the
// term since; one crossed out stays so until its arrival, and off that link is not heard,
// but in again at a guest's own door it is in the session its authority admits it to.
func TestALinkBackIsHeard(t *testing.T) {
	for name, tc := range map[string]struct {
		changes []rosterChange
		away    bool
		door    bool
		marked  bool
	}{
		"noticed, and nothing crossed": {},
		"crossed out":                  {changes: []rosterChange{leaves}, marked: true},
		"a Wraith":                     {away: true, marked: true},
		"a Wraith in at this door":     {away: true, door: true, marked: true},
		"on its way back":              {away: true, changes: []rosterChange{arrives}},
	} {
		for _, authority := range []uint32{1, 9} { // this run, or a host it is linked to no more
			w, net, _, mesh := linkedHolderWorld(t)
			heard := 0
			w.Resources.Network.OnAuthority = func(uint8, uint32, []byte) { heard++ }
			w.Resources.Network.Authority.Store(authority)
			if tc.away {
				w.Components.Wraith.SetComponent(w.Resources.Player.Slot(2), component.WraithComponent{})
			}
			net.departed[7] = true
			crossRoster(net, authority, tc.changes...)
			port := mesh.Node(1)
			mesh.Node(7).Disconnect(1)
			net.drainWith(port, port.Drain)
			if tc.door {
				mesh.Link(1, 7)
			} else {
				mesh.Peer(1, 7)
			}
			net.drainWith(port, port.Drain)
			marked := tc.marked && (!tc.door || authority == 1)
			if net.departed[7] != marked {
				t.Errorf("%s, under participant %d: marked departed %t with its link back, want %t", name, authority, net.departed[7], marked)
			}
			net.receiveAuthority(network.MsgAuthorityReport, 7, nil)
			mesh.Node(7).Disconnect(1)
			net.receiveAuthority(network.MsgAuthorityReport, 7, nil)
			if want := map[bool]int{true: 1, false: 2}[marked]; heard != want {
				t.Errorf("%s, under participant %d: heard %d time(s) on its link and off it, want %d", name, authority, heard, want)
			}
		}
	}
}

// readOut is a port whose closed link reads as connected until its end is drained, as a
// socket's does.
type readOut struct{ *link.MeshPort }

func (readOut) Connected(uint32) bool { return true }

// TestAnEpochOffTheLinkItsDepartureClosedGivesNoPlaceBack: what a participant sent ahead of
// the departure that closed its link is no word that its run plays on, read behind it; an
// epoch off a link opened since is, and has the place given back.
func TestAnEpochOffTheLinkItsDepartureClosedGivesNoPlaceBack(t *testing.T) {
	w, net, _, mesh := linkedHolderWorld(t)
	port, back := readOut{mesh.Node(1)}, 0
	w.Resources.Network.Port = port
	w.Resources.Network.OnReturn = func(id uint32) { back += int(id / 7) }
	crossRoster(net, 1, leaves)
	applyRoster(w, net)
	if !net.away(7) || !net.Waits(7) {
		t.Fatal("the departure left participant 7 no place that waits")
	}
	at := net.localTick() + 1
	if net.scheduleCrossings(7, rawBatch(t, 7, at)); back != 0 {
		t.Error("an epoch off the link its departure closed gave a participant its place back")
	}
	net.drainWith(port, port.Drain)
	mesh.Link(1, 7)
	net.drainWith(port, port.Drain)
	if net.scheduleCrossings(7, rawBatch(t, 7, at+1)); back != 1 {
		t.Errorf("an epoch off a link opened since gave its place back %d time(s), want once", back)
	}
}

// TestAJoinerLostBeforeItsArrivalAppliesIsCrossedOutBehindIt: a link lost while its
// participant's arrival is still to apply, or kept by a new game to cross again,
// frees no place: the authority crosses the departure behind the arrival, from the
// slot it arrives in, and the cursor made in the tick both apply waits, or goes, as
// any would. One never crossed in gives its place up where its link is lost.
func TestAJoinerLostBeforeItsArrivalAppliesIsCrossedOutBehindIt(t *testing.T) {
	for name, tc := range map[string]struct{ crossed, later, reset, dismissed bool }{
		"at its arrival's tick":          {crossed: true},
		"a tick behind its arrival":      {crossed: true, later: true},
		"a seat its run dropped":         {crossed: true, dismissed: true},
		"its arrival kept by a new game": {crossed: true, reset: true},
		"never crossed in":               {},
	} {
		w, net, finals := holderWorld(t)
		net.barrierActive.Store(true) // what this authority crosses, its barrier schedules
		slot, _ := w.Resources.Player.FreeSlot()
		if tc.crossed {
			w.PushEventFull(event.EventParticipantJoined, &event.ParticipantJoinedPayload{Participant: 9, Slot: slot},
				event.OriginSession, core.DomainPlayer)
		}
		if tc.reset {
			net.Init()
			net.barrierActive.Store(true)
		}
		net.noticeDeparture(9, tc.dismissed)
		if final, told := finals[9]; told == tc.crossed || told && !final {
			t.Fatalf("%s: as its link was lost the session layer was told %v (for good: %v)", name, told, final)
		}
		if tc.reset {
			net.pushSessionRecords(w.Resources.Network.Port)
		}
		if got, want := scheduledCount(net), map[bool]int{true: 2}[tc.crossed]; got != want {
			t.Fatalf("%s: the barrier holds %d roster changes, want %d", name, got, want)
		}
		if tc.later {
			net.scheduled[1].applyTick++
		}
		for applyRoster(w, net); applyRoster(w, net); {
			net.lastApplyTick++
		}
		e := w.Resources.Player.Slot(slot)
		c, _ := w.Components.Cursor.GetComponent(e)
		waits, final := w.Components.Wraith.HasEntity(e) && c.PeerID == 9, finals[9]
		if want := tc.crossed && !tc.dismissed; waits != want || final == want {
			t.Fatalf("%s: its cursor waits %v and the session layer holds it gone for good %v, want %v and %v",
				name, waits, final, want, !want)
		}
	}

	// A guest floods its notice whether or not the arrival has reached its barrier
	for _, reached := range []bool{true, false} {
		port := &linkedPort{peers: []uint32{1}}
		guest := sessionSystem(t, 2, 100, port)
		told := false
		guest.world.Resources.Network.OnDeparture = func(uint32, bool) bool { told = true; return false }
		if reached {
			guest.schedule(event.GameEvent{Type: event.EventParticipantJoined, Origin: event.OriginSession,
				Domain: core.DomainPlayer, Payload: &event.ParticipantJoinedPayload{Participant: 9, Slot: 4}})
			guest.scheduled[0].source = 1
		}
		if guest.noticeDeparture(9, false); len(port.flooded) != 1 || told == reached {
			t.Fatalf("a guest whose barrier holds the arrival %v flooded %d notices and told its session layer %v",
				reached, len(port.flooded), told)
		}
	}
}

// TestASupersedingRunLeavesItsPlaceToTheRunItReplaced: until its own arrival
// applies, a run that took back a place whose cursor is live drives nothing and
// crosses nothing, and what its identity crossed applies as a peer's. Its arrival
// with no departure of its identity behind it ends that, and no other.
func TestASupersedingRunLeavesItsPlaceToTheRunItReplaced(t *testing.T) {
	w, net := returnedWorld(t)
	if drives(w) || !w.Session().Superseding {
		t.Fatalf("a run superseding (%v) drives the cursor it took back: %v", w.Session().Superseding, drives(w))
	}
	move := event.GameEvent{Type: event.EventCursorMoveRequest, Domain: core.DomainPlayer,
		Payload: &event.CursorMoveRequestPayload{Entity: w.Resources.Player.Slot(2), X: 9, Y: 9}}
	if !net.Cross(move) || len(net.scheduled) != 0 || net.crossSeq != 0 {
		t.Fatalf("a superseding run crossed %d artifacts, its sequence at %d", len(net.scheduled), net.crossSeq)
	}
	// What the run it replaced crossed, committed and returned, is no echo of its own
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 7, ProducedTick: 1, Committed: true,
		Frames: []event.ScheduledWireFrame{{Frame: mustFrame(t, move, 1), ApplyTick: net.lastApplyTick}}})
	if err != nil {
		t.Fatal(err)
	}
	net.scheduleCrossings(1, body)
	if len(net.scheduled) != 1 {
		t.Fatalf("the crossing of the run it replaced was scheduled %d times, want once, as a peer's", len(net.scheduled))
	}
	local := net.statAppliedLocal.Load()
	net.applyDue(net.lastApplyTick)
	if w.Resources.Event.Queue.Consume(); net.statAppliedLocal.Load() != local {
		t.Fatal("the crossing of the run it replaced applied as this run's own")
	}
	// A raw one comes back round the mesh, and is nobody's to pass on
	net.Carry(9)
	net.scheduleCrossings(9, rawBatch(t, 7, 1))
	net.scheduleCursorState(9, stateBatch(t, 7, 1, 0, false))
	if raw, claims := net.rawEpochs[7].newest(), net.statForged.Load(); raw != 0 || net.rawStateSeen[1] != 0 || claims != 0 {
		t.Fatalf("a superseding run passed on raw epoch %d and sync %d of its own identity, %d claims counted", raw, net.rawStateSeen[1], claims)
	}

	crossRoster(net, 1, leaves, arrives, leaves)
	if applyRoster(w, net); drives(w) || !w.Session().Superseding {
		t.Fatalf("an arrival with its departure behind it ended the supersession (%v, drives %v)", !w.Session().Superseding, drives(w))
	}
	crossRoster(net, 1, arrives)
	if applyRoster(w, net); !drives(w) || w.Session().Superseding || w.Resources.Network.Superseding.Load() {
		t.Fatalf("after its own arrival the run drives its cursor %v, superseding %v", drives(w), w.Session().Superseding)
	}

	// A run going on alone forgets what the run it replaced crossed, as its departure would have
	_, net = returnedWorld(t)
	net.scheduleCrossings(1, body)
	if net.ForgetSuperseded(); len(net.scheduled) != 0 {
		t.Fatalf("a superseding run going on alone kept %d crossing(s) of the run it replaced", len(net.scheduled))
	}
}

// TestAWorldInstalledPastItsArrivalEndsASupersession: a world installed at or past the tick
// the run's own arrival applies at holds it, so the cursor is the run's to drive from there,
// or from the arrival's late frames, and what the run it replaced crossed applies no more. A
// world short of it leaves it, and so does an arrival its departure follows, another's, one
// no authority crossed, one off the way up, or one of the game before.
func TestAWorldInstalledPastItsArrivalEndsASupersession(t *testing.T) {
	for name, tc := range map[string]struct {
		changes   []rosterChange
		who, from uint32 // whose changes, and who crossed them: 7's and its authority's unless named
		on        uint32 // the link the changes come on: the authority's unless named
		installed uint64 // the tick of the world installed, the arrival applying at 5
		late      bool   // the arrival's frames reach the run after the install
		reset     bool   // a new game starts between the arrival's frames and the install
		want      bool
	}{
		"at its tick":                      {changes: []rosterChange{leaves, arrives}, installed: 5, want: true},
		"past its tick, its frames late":   {changes: []rosterChange{leaves, arrives}, installed: 8, late: true, want: true},
		"short of its tick":                {changes: []rosterChange{leaves, arrives}, installed: 4},
		"its departure behind the arrival": {changes: []rosterChange{leaves, arrives, leaves}, installed: 5},
		"another's arrival":                {changes: []rosterChange{arrives}, who: 9, installed: 5},
		"an arrival a guest crossed":       {changes: []rosterChange{leaves, arrives}, from: 9, installed: 5},
		"an arrival on another's link":     {changes: []rosterChange{leaves, arrives}, on: 9, installed: 5},
		"an arrival of the game before":    {changes: []rosterChange{leaves, arrives}, reset: true, installed: 5},
	} {
		who := cmp.Or(tc.who, 7)
		var frames []event.ScheduledWireFrame
		for i, c := range tc.changes {
			ev := event.GameEvent{Type: event.EventParticipantDeparted, Origin: event.OriginSession, Domain: core.DomainPlayer,
				Payload: &event.ParticipantDepartedPayload{Participant: who, Slot: uint8(who - 5)}}
			if c.arrives {
				ev.Type, ev.Payload = event.EventParticipantJoined, &event.ParticipantJoinedPayload{Participant: who, Slot: uint8(who - 5)}
			}
			frames = append(frames, event.ScheduledWireFrame{Frame: mustFrame(t, ev, uint64(i+1)), ApplyTick: 5})
		}
		body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: cmp.Or(tc.from, 1), ProducedTick: 1, Committed: true, Frames: frames})
		if err != nil {
			t.Fatal(err)
		}
		held, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 7, ProducedTick: 1, Committed: true,
			Frames: []event.ScheduledWireFrame{{Frame: mustFrame(t, event.GameEvent{Type: event.EventGoldJumpRequest}, 1), ApplyTick: 4}}})
		if err != nil {
			t.Fatal(err)
		}
		w, net := returnedWorld(t)
		net.scheduleCrossings(1, held)
		if !tc.late {
			net.scheduleCrossings(cmp.Or(tc.on, 1), body)
		}
		if tc.reset {
			net.Init()
		}
		net.AdoptSnapshot(tc.installed, 1, nil)
		if tc.late {
			net.scheduleCrossings(1, body)
		}
		if got := drives(w); got != tc.want || w.Session().Superseding == tc.want {
			t.Fatalf("%s: the run drives its cursor %v, superseding %v; want it driven %v", name, got, w.Session().Superseding, tc.want)
		}
		if tc.want && slices.ContainsFunc(net.scheduled, func(a barrierArtifact) bool { return a.source == 7 }) {
			t.Fatalf("%s: a crossing of the run it replaced is still to apply on the world that holds it", name)
		}
	}
}

// mustFrame is ev as the wire carries it, under sequence seq.
func mustFrame(t *testing.T, ev event.GameEvent, seq uint64) event.WireFrame {
	t.Helper()
	frame, encErr := event.NewWireFrame(ev)
	if encErr != "" {
		t.Fatalf("encode %v: %s", ev.Type, encErr)
	}
	frame.Seq = seq
	return frame
}

// TestAParticipantIsNamedOnALine: the name an arrival carries is shown on every screen,
// so its cursor takes what prints of it, ParticipantNameMax bytes at most and no part of
// a rune, the same on every instance.
func TestAParticipantIsNamedOnALine(t *testing.T) {
	most := strings.Repeat("n", parameter.ParticipantNameMax)
	for name, want := range map[string]string{"Ada": "Ada", "": "", most: most, most + "n": most,
		most[1:] + "é": most[1:], "A\x1b[31mda\n": "A[31mda", "\u202eadA": "adA"} {
		w, net, _ := holderWorld(t)
		slot, _ := w.Resources.Player.FreeSlot()
		crossed := event.GameEvent{Type: event.EventParticipantJoined, Payload: &event.ParticipantJoinedPayload{Participant: 9, Slot: slot, Name: name}}
		net.HandleEvent(crossed)
		cursors := ready(NewCursorSystem(w)).(*CursorSystem)
		for _, asked := range w.Resources.Event.Queue.Consume() {
			cursors.HandleEvent(asked)
		}
		if c, ok := w.Components.Cursor.GetComponent(w.Resources.Player.Slot(slot)); !ok || c.Name != want {
			t.Errorf("an arrival named %q has a cursor named %q, want %q", name, c.Name, want)
		}
	}
}

// TestAnArrivalLandsWhereTheBootPlacedItsCursor: the boot's request is the template,
// so an arrival takes its anchor and cell, counted on the map standing as it applies
func TestAnArrivalLandsWhereTheBootPlacedItsCursor(t *testing.T) {
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	cursors := ready(NewCursorSystem(w)).(*CursorSystem)
	cursors.HandleEvent(event.GameEvent{Type: event.EventCursorSpawnRequest, Payload: &event.CursorSpawnRequestPayload{
		Origin: event.MapAnchorBottom, X: 3, Y: -1, Heat: 10, Energy: 100, Control: uint8(component.ControlLocal)}})
	host, guest := network.NewLoopbackPair(1, 2)
	t.Cleanup(func() { _ = host.Close(); _ = guest.Close() })
	w.Resources.Network = engine.NewNetworkResource(host)
	w.RunSafe(w.LatchSession)
	net := ready(NewNetworkSystem(w)).(*NetworkSystem)
	w.Resources.Event.Queue.Consume()

	arrive := func(participant uint32, slot uint8) component.PositionComponent {
		net.addParticipant(&event.ParticipantJoinedPayload{Participant: participant, Slot: slot})
		for _, ev := range slices.Clone(w.Resources.Event.Queue.Consume()) {
			cursors.HandleEvent(ev)
		}
		w.Resources.Event.Queue.Consume()
		pos, _ := w.Positions.GetPosition(w.Resources.Player.Slot(slot))
		return pos
	}
	width, height := w.Positions.Width, w.Positions.Height
	if got, want := arrive(7, 1), (component.PositionComponent{X: width/2 + 3, Y: height - 2}); got != want {
		t.Fatalf("an arrival stands at %+v on a %dx%d map, want the boot's cell %+v", got, width, height, want)
	}
	w.Resources.Config.MapHeight = height - 4
	if got, want := arrive(8, 2), (component.PositionComponent{X: width/2 + 3, Y: height - 6}); got != want {
		t.Fatalf("an arrival on a map four rows shorter stands at %+v, want %+v", got, want)
	}
}
