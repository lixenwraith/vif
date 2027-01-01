package converge

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/linkpace"
	link "github.com/lixenwraith/vif/pkg/network"
)

// chainOf renders identities as chain entries, at an address nobody dials: an
// in-process session's links already exist.
func chainOf(ids ...link.PeerID) network.SuccessionChain {
	var out network.SuccessionChain
	for _, id := range ids {
		out = append(out, network.ChainEntry{ID: id, Addr: "mesh:7777"})
	}
	return out
}

// record is the handoff a criterion hands to an instance, carrying the membership
// that instance closed on — a record whose players are not those the receiver holds
// is refused before anything is read from it.
func record(u *Authority, term network.AuthorityTerm, authority, predecessor link.PeerID) network.HandoffRecord {
	held := u.State()
	return network.HandoffRecord{
		Term: term, Authority: authority, Predecessor: predecessor,
		Roster: held.Roster, Anchor: held.Anchor,
	}
}

// rewind moves what a run waits on back by d, its walk, its cut-off, its group, its stand and
// its next dials, and what it was last asked, as d of wall time passing would.
func rewind(r *run, d time.Duration) {
	r.c.publishMu.Lock()
	for _, p := range r.c.peers {
		p.saidAt = p.saidAt.Add(-d)
	}
	r.c.publishMu.Unlock()
	r.u.mu.Lock()
	defer r.u.mu.Unlock()
	r.r.mu.Lock()
	defer r.r.mu.Unlock()
	for _, at := range []*time.Time{&r.u.opened, &r.u.walkFrom, &r.u.cutSince, &r.u.resumeBy, &r.u.nextAsk, &r.u.listed, &r.u.stall.at, &r.r.nextPass, &r.r.nextSucc, &r.r.nextHost} {
		if !at.IsZero() {
			*at = at.Add(-d)
		}
	}
}

// TestASurvivorFollowsOneRecordPerLoss: a participant adopts one record per term,
// so a rival for a term adopted, or one carrying a roster this session never closed
// on, is refused; and having followed one host it ignores the other candidates'
// records for the same loss, whichever their term, as the group it did not join.
func TestASurvivorFollowsOneRecordPerLoss(t *testing.T) {
	t.Parallel()
	guest := session(t, 4, [][2]int{{1, 2}, {1, 3}, {1, 4}})[3]

	foreign := record(guest.u, network.FirstTerm+2, 3, 1)
	foreign.Roster = append(slices.Clone(foreign.Roster), network.RosterEntry{ID: 5, Slot: 4})
	if err := guest.u.adopt(foreign, 0); err == nil {
		t.Fatal("a record carrying a roster this session never closed on was adopted")
	}
	base := record(guest.u, network.FirstTerm+2, 3, 1)
	if err := guest.u.adopt(base, 0); err != nil {
		t.Fatalf("the second candidate's record for its own term must be adopted: %v", err)
	}
	rival := base
	rival.Authority = 2
	if err := guest.u.adopt(rival, 0); err == nil {
		t.Fatal("a second, different record for one term was adopted")
	}
	for _, other := range []network.HandoffRecord{
		record(guest.u, network.FirstTerm+1, 2, 1), record(guest.u, network.FirstTerm+3, 4, 1),
	} {
		if err := guest.u.adopt(other, 0); err != nil {
			t.Fatalf("another group's record was refused rather than ignored: %v", err)
		}
	}
	if got := guest.u.State(); got.Authority != 3 || got.Term != network.FirstTerm+2 {
		t.Fatalf("the survivor left the host it followed: %+v", got)
	}
}

// TestNewsCannotReplaceALinkedAuthority: a participant with a link to its host is moved
// off it by no loss notice and no handoff record, brought by the relay it joined through
// included, which it still hears that host on.
func TestNewsCannotReplaceALinkedAuthority(t *testing.T) {
	t.Parallel()
	guest, mesh := follower(t, false)
	mesh.Peer(1, 3)
	for kind, body := range news(guest) {
		if guest.u.Receive(uint8(kind), 2, body); moved(guest, mesh, body) {
			t.Errorf("message %#x on its relay's link displaced the authority it is linked to", kind)
		}
	}
}

// TestTheTermGateRefusesWhatNobodyHandedThisInstance is the wire rule a fork runs
// under: older is ignored, equal acted on, newer refused rather than adopted, and
// no handoff is a way back in.
func TestTheTermGateRefusesWhatNobodyHandedThisInstance(t *testing.T) {
	t.Parallel()
	fork := session(t, 3, [][2]int{{1, 2}, {2, 3}, {1, 3}})[2]

	// A walk nothing answers: the last turn passes with no record.
	fork.u.beginSuccession(1)
	fork.u.giveUp("criterion")
	if got := fork.u.State(); !got.Fork {
		t.Fatalf("the instance did not become a local fork: %+v", got)
	}

	if fork.u.admit(network.FirstTerm+2, 1) {
		t.Fatal("a fork adopted an artifact from a term it was never handed")
	}
	if fork.stat("network.term_refused") == 0 {
		t.Fatal("the refusal was not counted")
	}
	if fork.u.admit(network.FirstTerm-1, 1) {
		t.Fatal("an artifact from a term the session has left was acted on")
	}
	if !fork.u.admit(network.FirstTerm, 1) {
		t.Fatal("an artifact from the term this instance holds was refused")
	}
	if got := fork.u.State(); got.Term != network.FirstTerm || !got.Fork {
		t.Fatalf("the refused artifacts moved the fork's authority: %+v", got)
	}
	if err := fork.u.adopt(record(fork.u, network.FirstTerm+1, 2, 1), 1); err != nil || fork.u.Term() != network.FirstTerm {
		t.Fatalf("a fork took a handoff (%v)", err)
	}
}

// TestAChainIsTakenFromItsTermsHolderAlone: a succession chain is taken only of exactly the
// term held, under its authority's key, a dedicated host's with no cursor included, naming each
// participant once, where it could be dialed; any other counts as refused, or of a term left
// as stale. One of the count held or before is passed over uncounted, as one come back to its
// holder is and one off a link beside, whose newest a run cut off takes with its way up.
func TestAChainIsTakenFromItsTermsHolderAlone(t *testing.T) {
	t.Parallel()
	const held, count, routed = network.FirstTerm + 1, 5, "vifs://router.example:7777/0123456789abcdef"
	runs := session(t, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})
	for _, r := range runs[1:] {
		if err := r.u.adopt(record(r.u, held, 2, 1), 0); err != nil {
			t.Fatal(err)
		}
		r.world.roster = slices.DeleteFunc(r.world.roster, func(p network.RosterEntry) bool { return p.ID == 2 })
	}
	check := func(what string, r *run, from uint32, rec network.PeerListRecord, taken, refused bool) {
		t.Helper()
		body, err := network.EncodePeerList(rec)
		if err != nil {
			t.Fatal(err)
		}
		r.u.mu.Lock()
		r.u.chain, r.u.list.Count = nil, count
		r.u.mu.Unlock()
		before := r.stat("network.term_refused")
		r.u.Receive(uint8(network.MsgPeerList), from, body)
		if took, counted := len(r.u.Chain()) != 0, r.stat("network.term_refused") != before; took != taken || counted != refused {
			t.Errorf("a chain %s was taken: %t, and counted as refused: %t; want %t and %t", what, took, counted, taken, refused)
		}
	}
	by := func(key network.Key, term network.AuthorityTerm, authority link.PeerID, chain ...network.ChainEntry) network.PeerListRecord {
		return network.PeerListRecord{Term: term, Authority: authority, Count: count + 1, Chain: chain}.Sign(key)
	}
	counted := func(n uint64, chain ...network.ChainEntry) network.PeerListRecord {
		return network.PeerListRecord{Term: held, Authority: 2, Count: n, Chain: chain}.Sign(keyOf(2))
	}
	holder, unsigned := keyOf(2), network.Key{}
	whole := []network.ChainEntry{{ID: 1, Addr: "10.0.0.1:7777"}, {ID: 3, Addr: "10.0.0.3:7777", Door: routed}, {ID: 4, Door: "10.0.0.4:7001"}}
	crowd := make([]network.ChainEntry, parameter.MaxPlayers+2)
	for i := range crowd {
		crowd[i] = network.ChainEntry{ID: link.PeerID(i + 1), Addr: "10.0.0.1:7777"}
	}
	altered := by(holder, held, 2, whole...)
	altered.Chain = whole[:1]
	raised := counted(count, whole...)
	raised.Count++

	check("its holder's", runs[2], 2, by(holder, held, 2, whole...), true, false)
	check("its holder's, of everyone a session has a place for", runs[2], 2, by(holder, held, 2, crowd[1:]...), true, false)
	check("its holder's, off a link beside the way up", runs[2], 1, by(holder, held, 2, whole...), false, false)
	if runs[2].u.drive(); len(runs[2].u.Chain()) != 0 {
		t.Error("a chain off a link beside the way up was taken a pass later")
	}
	check("of a term ahead, off a link beside the way up", runs[2], 1, by(holder, held+1, 2, whole...), false, false)
	check("its holder's, come back to it", runs[1], 3, by(holder, held, 2, whole...), false, false)
	check("its holder's, of the count held", runs[2], 2, counted(count, whole...), false, false)
	check("its holder's, of the count before", runs[2], 2, counted(count-1, whole...), false, false)
	stale := runs[2].stat("network.term_stale")
	if check("of the term before", runs[2], 2, by(holder, held-1, 2, whole...), false, false); runs[2].stat("network.term_stale") != stale+1 {
		t.Error("a chain of the term before was not counted as stale")
	}
	for what, rec := range map[string]network.PeerListRecord{
		"of a term ahead":                       by(holder, held+1, 2, whole...),
		"in another participant's name":         by(holder, held, 1, whole...),
		"signed by the authority before":        by(keyOf(1), held, 2, whole...),
		"unsigned":                              by(unsigned, held, 2, whole...),
		"altered since it was signed":           altered,
		"of a count raised since":               raised,
		"of more than a session has places for": by(holder, held, 2, crowd...),
		"naming nobody":                         by(holder, held, 2, network.ChainEntry{Addr: "10.0.0.3:7777"}),
		"naming a participant twice":            by(holder, held, 2, whole[1], whole[1]),
		"naming one reached at nothing":         by(holder, held, 2, network.ChainEntry{ID: 3}),
		"with an address that is none":          by(holder, held, 2, network.ChainEntry{ID: 3, Addr: "mesh"}),
		"with an address of no host":            by(holder, held, 2, network.ChainEntry{ID: 3, Addr: ":7777"}),
		"with a link for an address":            by(holder, held, 2, network.ChainEntry{ID: 3, Addr: routed}),
		"with a WebSocket for an address":       by(holder, held, 2, network.ChainEntry{ID: 3, Addr: "ws://10.0.0.3:7777"}),
		"with a site for a door":                by(holder, held, 2, network.ChainEntry{ID: 3, Door: "https://site.example"}),
		"with a door at a port no dial takes":   by(holder, held, 2, network.ChainEntry{ID: 3, Door: "vifs://router.example:vif/0123456789abcdef"}),
		"with a door longer than a line":        by(holder, held, 2, network.ChainEntry{ID: 3, Door: routed + strings.Repeat("n", link.PlainLineMax)}),
	} {
		check(what, runs[2], 2, rec, false, true)
	}
	runs[2].world.cut = true
	check("its holder's, off a link beside, cut off", runs[2], 1, counted(count+2, whole...), false, false)
	check("its holder's, of a count before that one", runs[2], 1, counted(count+1, whole[1:]...), false, false)
	runs[2].world.cut = false
	if runs[2].u.drive(); !slices.Equal(runs[2].u.Chain(), whole) {
		t.Errorf("a run cut off that has a way up holds %v; want the newest list a link beside brought, %v", runs[2].u.Chain(), whole)
	}
	runs[2].world.cut = true
	check("its holder's, off a link beside, cut off again", runs[2], 1, counted(count+2, whole...), false, false)
	runs[2].world.cut = false
	check("its holder's next, on the way up it found", runs[2], 2, counted(count+3, whole[1:]...), true, false)
	if runs[2].u.drive(); !slices.Equal(runs[2].u.Chain(), whole[1:]) {
		t.Errorf("a list that waited was taken over a newer: %v; want %v", runs[2].u.Chain(), whole[1:])
	}
	check("its holder's, beside a way up that goes since", runs[2], 1, counted(count+4, whole[:1]...), false, false)
	for _, cut := range []bool{true, false} {
		runs[2].world.cut = cut
		runs[2].u.drive()
	}
	if !slices.Equal(runs[2].u.Chain(), whole[:1]) {
		t.Errorf("a run that found another way up goes by %v; want the list that waited since the last, %v", runs[2].u.Chain(), whole[:1])
	}
}

// TestAListKeptBesideGoesWithItsTerm: a list that came beside to a run cut off is of the term
// it came under, whose counts another's start over: a run that adopts the next, or opens
// another session, holds that one's list once it has a way up, however high the last counted.
func TestAListKeptBesideGoesWithItsTerm(t *testing.T) {
	t.Parallel()
	for what, moves := range map[string]func(*run) error{
		"adopted the next term": func(r *run) error {
			rec := record(r.u, network.FirstTerm+1, 2, 1)
			rec.Chain = chainOf(3)
			return r.u.adopt(rec, 0)
		},
		"opened another session": func(r *run) error {
			r.open(1, chainOf(3), false)
			return nil
		},
	} {
		s := session(t, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})[2]
		s.world.cut = true
		list, err := network.EncodePeerList(network.PeerListRecord{
			Term: network.FirstTerm, Authority: 1, Count: 5, Chain: chainOf(2, 3, 4)}.Sign(keyOf(1)))
		if err != nil {
			t.Fatal(err)
		}
		if s.u.Receive(uint8(network.MsgPeerList), 2, list); s.u.beside.Count != 5 {
			t.Fatal("a run cut off kept no list that came beside")
		}
		if err := moves(s); err != nil {
			t.Fatal(err)
		}
		s.world.cut = false
		if s.u.drive(); !slices.Equal(s.u.Chain(), chainOf(3)) {
			t.Errorf("a run that %s holds %v, the list kept beside before it", what, s.u.Chain())
		}
	}
}

// TestPublishedChainsEndOnTheNewestAndFallQuiet: of two chains a holder publishes, at once
// or while any one guest stands still, everyone ends on the second, one behind a relay or
// two as they passed it on, and neither goes round a ring of guests for good, whether the
// relays' links to the holder stand or the relay goes with the chains sent. So of two sent
// as their holder goes.
func TestPublishedChainsEndOnTheNewestAndFallQuiet(t *testing.T) {
	t.Parallel()
	for ring, c := range map[string]struct {
		links [][2]int
		up    map[int]uint32 // whom each follows the holder through, or once did
		cut   bool           // that one having gone
	}{
		"of a relay":    {[][2]int{{1, 2}, {1, 4}, {2, 3}, {2, 4}, {3, 4}, {3, 5}}, map[int]uint32{3: 2, 5: 3}, false},
		"of old relays": {[][2]int{{1, 3}, {1, 4}, {2, 3}, {2, 4}, {3, 4}, {2, 5}}, map[int]uint32{2: 4, 3: 2, 4: 3, 5: 2}, false},
		"with no relay": {[][2]int{{1, 2}, {2, 3}, {2, 4}, {2, 5}, {3, 4}, {3, 5}, {4, 5}}, map[int]uint32{3: 2, 4: 2, 5: 2}, true},
	} {
		for _, still := range []uint32{0, 2, 3, 4, 5} {
			runs := session(t, 5, c.links)
			for id, up := range c.up {
				runs[id-1].world.path, runs[id-1].world.cut = up, c.cut
			}
			for _, addr := range []string{"10.0.0.4:7777", "10.0.0.4:7778"} {
				runs[0].u.appendChain(4, addr)
				runs[0].u.PublishChain()
				if still != 0 {
					deliver(slices.DeleteFunc(slices.Clone(runs), func(r *run) bool { return r.world.local == still }), 3)
				}
			}
			want := runs[0].u.Chain()
			deliver(runs, 6)
			for i, r := range runs {
				left := chainsSent(r)
				if refused := r.stat("network.term_refused"); refused != 0 || left != 0 || !slices.Equal(r.u.Chain(), want) {
					t.Errorf("round a ring %s, participant %d still, participant %d holds %v, refused %d and is sent %d more; want the holder's %v and none",
						ring, still, i+1, r.u.Chain(), refused, left, want)
				}
			}
			for _, addr := range []string{"10.0.0.4:7779", "10.0.0.4:7780"} {
				runs[0].u.appendChain(4, addr)
				runs[0].u.PublishChain()
			}
			want = runs[0].u.Chain()
			_ = runs[0].world.port.(*link.MeshPort).Close()
			deliver(runs[1:], 6)
			for i, r := range runs[1:] {
				if left := chainsSent(r); left != 0 || !slices.Equal(r.u.Chain(), want) {
					t.Errorf("round a ring %s, its holder gone, participant %d holds %v and is sent %d more; want the last list %v and none",
						ring, i+2, r.u.Chain(), left, want)
				}
			}
		}
	}
}

// refusing is a mesh node whose queue to its neighbors is full.
type refusing struct {
	*link.MeshPort
	full bool
}

func (p *refusing) Send(id uint32, kind uint8, body []byte) bool {
	return !p.full && p.MeshPort.Send(id, kind, body)
}

// TestWhoeverComesLaterIsSentTheLastList: whoever links to a chain's holder, or comes behind
// a relay, after the last list went out is sent it, and holds what the others do: once each
// time it comes, however many passes find it there, and as soon as a queue that was full
// takes it. One that read it ahead of the record of its term is sent it again behind that.
func TestWhoeverComesLaterIsSentTheLastList(t *testing.T) {
	t.Parallel()
	runs := session(t, 4, [][2]int{{1, 2}})
	mesh := runs[0].world.port.(*link.MeshPort).Mesh()
	near, late, full := runs[:2], runs[2:], make([]*refusing, 2)
	for i, r := range near {
		full[i] = &refusing{MeshPort: mesh.Node(link.PeerID(r.world.local))}
		r.world.port = full[i]
	}
	if err := near[0].c.PublishDue(); err != nil {
		t.Fatal(err)
	}
	near[0].u.appendChain(2, "10.0.0.2:7778")
	deliver(near, 3)
	want, in := near[0].u.Chain(), make([]link.Inbound, 64)
	for range 2 {
		mesh.Link(1, 3)
		mesh.Link(2, 4)
		for pass := range 4 {
			full[0].full, full[1].full = pass == 0, pass == 0
			deliver(near, 1)
		}
		for i, r := range late {
			lists, node := 0, mesh.Node(link.PeerID(r.world.local))
			r.world.path, r.world.cut = 0, i == 1 // the one behind the relay offers it its epochs, none back yet
			for _, m := range in[:node.Drain(in)] {
				if m.Msg != nil && m.Msg.Type == network.MsgPeerList {
					lists++
					route(r, m)
				}
			}
			r.c.Apply()
			r.world.path, r.world.cut = uint32(i+1), false
			if r.c.Apply(); lists != 1 || !slices.Equal(r.u.Chain(), want) || r.stat("network.term_refused") != 0 {
				t.Errorf("participant %d, come after the last list, was sent %d and holds %v; want one and %v", r.world.local, lists, r.u.Chain(), want)
			}
			node.Disconnect(uint32(i + 1))
		}
		deliver(near, 1)
	}

	// The next host missed the last list of the term before, which the survivor has
	host, survivor := runs[1], runs[2]
	mesh.Link(1, 3)
	mesh.Node(2).SetShape(link.LinkShape{LossEvery: 1})
	near[0].u.appendChain(2, "10.0.0.2:7779")
	deliver(runs[:3], 2)
	mesh.Node(2).SetShape(link.LinkShape{})
	_ = mesh.Node(1).Close()
	host.c.QueuePeerLost(1)
	survivor.c.QueuePeerLost(1)
	deliver([]*run{host}, 1)
	host.u.appendChain(2, "10.0.0.2:7780")
	deliver([]*run{host}, 1)
	mesh.Peer(2, 3)
	for range 3 {
		rewind(survivor, parameter.NetworkRejoinPassInterval)
		deliver([]*run{host, survivor}, 1)
	}
	if want := host.u.Chain(); host.u.Term() != network.FirstTerm+1 || survivor.u.Holder() != 2 || !slices.Equal(survivor.u.Chain(), want) {
		t.Errorf("a survivor linked to the next host after its list follows %d and holds %v; want that host, of term %d, and %v",
			survivor.u.Holder(), survivor.u.Chain(), host.u.Term(), want)
	}
}

// TestAWalkGoesDownTheNewestListItsHostSigned: a survivor cut off before its host's last list
// takes it as it walks off whoever has it, linked before the loss, during the walk or once the
// next host has its term, and follows that host rather than refuse its record as another's turn.
// So does one whose relay went, with no walk open, which asks that host for the record.
func TestAWalkGoesDownTheNewestListItsHostSigned(t *testing.T) {
	t.Parallel()
	const next, far = 3, 4
	const last = "once the next host has its term"
	for _, linked := range []string{"before the loss", "during the walk", last, "then, its relay gone"} {
		up := 1
		if linked == "then, its relay gone" {
			up = 2
		}
		runs := session(t, 4, [][2]int{{1, 2}, {1, 3}, {up, 4}})
		mesh, group := runs[0].world.port.(*link.MeshPort).Mesh(), []*run{runs[next-1], runs[far-1]}
		if err := runs[0].c.PublishDue(); err != nil {
			t.Fatal(err)
		}
		deliver(runs, 3)
		mesh.Node(link.PeerID(up)).Disconnect(far)
		runs[far-1].world.cut, runs[far-1].world.path = true, 0
		runs[far-1].c.QueuePeerLost(uint32(up))
		meet := func(at string) {
			if linked == at || at == last && up == 2 {
				mesh.Peer(next, far)
			}
			deliver(runs[1:], 2)
		}
		meet("before the loss")
		runs[0].u.ForgetReachable(2) // back in its place, with no turn (RestoreReachable)
		deliver(runs, 3)
		_ = mesh.Node(1).Close()
		_ = mesh.Node(2).Close()
		runs[next-1].world.cut = true
		runs[next-1].c.QueuePeerLost(1)
		deliver(group, 1)
		meet("during the walk")
		for range 2 {
			rewind(group[0], parameter.NetworkSuccessionWindow)
			rewind(group[1], parameter.NetworkSuccessionWindow/2)
			deliver(group, 1)
		}
		meet(last)
		for range 3 {
			group[0].world.advance(parameter.SnapshotCadenceQuietTicks)
			if err := group[0].c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			rewind(group[1], parameter.NetworkRejoinPassInterval)
			deliver(group, 2)
		}
		host, survivor := group[0].u, group[1]
		refused := slices.ContainsFunc(survivor.world.said, func(m string) bool { return strings.HasPrefix(m, "Refused") })
		if host.Holder() != next || survivor.u.Holder() != next || survivor.u.Term() != host.Term() ||
			!slices.Equal(survivor.u.Chain(), host.Chain()) || refused {
			t.Errorf("linked to it %s, a survivor follows %d of term %d, holds %v and refused a record %t; want the next host %d, its term %d, its list %v and none",
				linked, survivor.u.Holder(), survivor.u.Term(), survivor.u.Chain(), refused, host.Holder(), host.Term(), host.Chain())
		}
	}
}

// TestOneTheNewestListLeavesOutTakesNoTurn: a survivor whose departure its host crossed, first
// on the list it held, takes no term beside the next host once that one's list reached it:
// ahead of its walk, on a link gone again since, or on the one opened as both walk.
func TestOneTheNewestListLeavesOutTakesNoTurn(t *testing.T) {
	t.Parallel()
	const far, relay, next = 2, 3, 4
	for _, relayed := range []bool{true, false} {
		links := [][2]int{{1, relay}, {1, next}, {1, far}}
		if relayed {
			links[2] = [2]int{relay, far}
		}
		runs := session(t, 4, links)
		mesh, group := runs[0].world.port.(*link.MeshPort).Mesh(), []*run{runs[far-1], runs[next-1]}
		for _, r := range group {
			r.world.redial = true
			r.c.SetBaseline(r.world.world, 0)
		}
		_ = mesh.Node(relay).Close()
		mesh.Node(1).Disconnect(far)
		if group[0].world.path, group[0].world.cut = 0, true; relayed {
			mesh.Peer(next, far)
		} else {
			group[0].c.QueuePeerLost(1)
		}
		for _, id := range []link.PeerID{relay, far} {
			runs[0].world.CrossDepartures([]network.RosterEntry{{ID: id}})
			runs[0].u.ForgetReachable(id)
		}
		group[1].world.roster = runs[0].world.WorldRoster()
		deliver([]*run{runs[0], group[0], group[1]}, 3)
		_ = mesh.Node(1).Close()
		group[1].world.cut = true
		group[1].c.QueuePeerLost(1)
		if relayed {
			mesh.Node(next).Disconnect(far)
			group[0].u.beginSuccession(1) // on another's notice
		}
		deliver(group, 1)
		mesh.Peer(next, far)
		for range 2 * parameter.NetworkSuccessionWindow / parameter.NetworkRejoinPassInterval {
			deliver(group, 2)
			for _, r := range group {
				rewind(r, parameter.NetworkRejoinPassInterval)
			}
		}
		if got := group[0].world.handoffs; group[1].u.Holder() != next || len(got) != 1 || got[0].mine || group[0].u.Holder() != next {
			t.Errorf("behind a relay that went %t, one its host's last list leaves out followed %d records to %d; want the next host's alone, which follows %d",
				relayed, len(got), group[0].u.Holder(), group[1].u.Holder())
		}
	}
}

// TestAListReadAheadOfALossIsKeptForItsWalk: of two that share a host and a link, the one that
// sees it go first sends the other its last list once, which that one, its own link to that
// host standing yet, goes by as it walks: the one that list names hosts, whichever saw it go
// first, and whether that host quit or fell silent.
func TestAListReadAheadOfALossIsKeptForItsWalk(t *testing.T) {
	t.Parallel()
	const dropped, next = 2, 3
	for _, first := range []uint32{next, dropped} {
		for _, silent := range []bool{true, false} {
			runs := session(t, 3, [][2]int{{1, dropped}, {1, next}})
			mesh, saw, late := runs[0].world.port.(*link.MeshPort).Mesh(), runs[first-1], runs[4-first]
			mesh.Peer(dropped, next)
			for _, r := range runs[1:] {
				r.world.redial = silent
				r.c.SetBaseline(r.world.world, 0)
			}
			runs[0].u.ForgetReachable(dropped) // back in its place, with no turn (RestoreReachable)
			runs[0].c.Apply()
			if chainsSent(late) != 1 {
				t.Fatal("the host sent no list")
			}
			deliver([]*run{saw}, 1)
			_ = mesh.Node(1).Close()
			for _, r := range []*run{saw, late} {
				r.world.cut = true
				r.c.QueuePeerLost(1)
				deliver([]*run{saw}, 1)
				deliver([]*run{late}, 1)
				rewind(saw, parameter.NetworkRejoinPassInterval/2)
			}
			for range 2 * parameter.NetworkSuccessionWindow / parameter.NetworkRejoinPassInterval {
				rewind(saw, parameter.NetworkRejoinPassInterval)
				rewind(late, parameter.NetworkRejoinPassInterval)
				deliver([]*run{saw, late}, 2)
			}
			for _, r := range runs[1:] {
				if got := r.world.handoffs; r.u.Holder() != next || len(got) != 1 || got[0].rec.Term != network.FirstTerm+1 {
					t.Errorf("participant %d having seen its host go first, silent %t, participant %d follows %d of term %d after %d records; want the one on that host's last list, at its first turn",
						first, silent, r.world.local, r.u.Holder(), r.u.Term(), len(got))
				}
			}
		}
	}
}

// TestAShorterListEndsNoWalkAheadOfTheNextHost: a survivor with no turn, whose walk is older
// than the next host's and takes that one's shorter list, waits for the term that one takes a
// window of its own after the loss, rather than give up as past the last turn on it.
func TestAShorterListEndsNoWalkAheadOfTheNextHost(t *testing.T) {
	t.Parallel()
	const gone, next, far, step = 2, 3, 4, parameter.NetworkRejoinPassInterval / 4
	const late = 2*parameter.NetworkSuccessionWindow - parameter.NetworkRejoinPassInterval
	runs := session(t, 4, [][2]int{{1, gone}, {1, next}, {1, far}})
	mesh, group := runs[0].world.port.(*link.MeshPort).Mesh(), runs[next-1:]
	for _, r := range runs {
		r.openThrough(0, 1, chainOf(gone, next), false)
		r.world.redial = true
		r.c.SetBaseline(r.world.world, 0)
	}
	mesh.Node(1).Disconnect(far)
	_ = mesh.Node(gone).Close()
	group[1].world.cut = true
	group[1].c.QueuePeerLost(1)
	runs[0].world.CrossDepartures([]network.RosterEntry{{ID: gone}, {ID: far}})
	runs[0].u.ForgetReachable(gone)
	group[0].world.roster = runs[0].world.WorldRoster()
	deliver([]*run{runs[0], group[0], group[1]}, 3)
	for in := time.Duration(0); in < 4*parameter.NetworkSuccessionWindow; in += step {
		switch in {
		case late:
			_ = mesh.Node(1).Close()
			group[0].world.cut = true
			group[0].c.QueuePeerLost(1)
		case 2 * parameter.NetworkSuccessionWindow:
			mesh.Peer(next, far) // as its turn on the older list has it dialed
		}
		deliver(group, 2)
		for _, r := range group {
			rewind(r, step)
		}
	}
	if got := group[1].u.State(); group[0].u.Holder() != next || got.Authority != next || got.Fork {
		t.Errorf("a survivor that took a shorter list off participant %d follows %d, a fork %t; want that one, which follows %d",
			next, got.Authority, got.Fork, group[0].u.Holder())
	}
}

// chainsSent counts the chains on their way to r, and arriving the frames of one kind, taking
// whatever else is.
func chainsSent(r *run) int { return arriving(r, network.MsgPeerList) }

func arriving(r *run, kind link.MessageType) (n int) {
	in := make([]link.Inbound, 64)
	for _, m := range in[:r.world.port.(*link.MeshPort).Drain(in)] {
		if m.Msg != nil && m.Msg.Type == kind {
			n++
		}
	}
	return n
}

// TestTheChainsHolderPublishesAnEntryGoneOrBack: the holder of the term publishes its chain
// as it drops an entry, the last one too, with no departure to drop it elsewhere, and as a
// participant away is back, whose departure a guest may have applied after the list that has
// its entry, and one behind a relay that kept it too. A guest that drops one as a departure
// applies tells nobody, and publishes none.
func TestTheChainsHolderPublishesAnEntryGoneOrBack(t *testing.T) {
	t.Parallel()
	runs := session(t, 4, [][2]int{{1, 2}, {1, 3}, {2, 3}, {2, 4}})
	holds := func(when string, want network.SuccessionChain) {
		t.Helper()
		deliver(runs, 3)
		for _, r := range runs {
			if got := r.u.Chain(); !slices.Equal(got, want) {
				t.Errorf("%s, participant %d holds the chain %v; want %v", when, r.world.local, got, want)
			}
		}
	}
	away := func(is bool) {
		for _, r := range runs {
			r.world.roster[2].Away = is
		}
		deliver(runs, 1)
	}
	host := runs[0]
	runs[3].world.path = 2
	whole := host.u.Chain()

	away(true)
	for _, guest := range runs[1:] {
		guest.u.ForgetReachable(3)
		guest.u.drive()
		guest.u.PublishChain()
	}
	if chainsSent(host) != 0 {
		t.Error("a guest that dropped an entry published its chain")
	}
	away(false)
	holds("a participant back whose entry its host kept", whole)
	away(true)
	runs[3].u.ForgetReachable(3) // the relay's playout is behind, its departure to apply still
	away(false)
	holds("a participant back whose entry the relay kept too", whole)
	host.u.ForgetReachable(3)
	holds("one gone with no departure", whole.Without(3))
	host.u.ForgetReachable(2)
	host.u.ForgetReachable(4)
	holds("the last one gone", nil)
}

// TestASurvivorStandsFrozenThroughTheWalk: a survivor stops its run when its
// authority goes, reading as a migration, and with no record it stands until the last
// candidate's turn has passed on the wall clock, since no tick passes to count it;
// the fork it ends in is told to the run. One whose list names nobody stands for nothing.
func TestASurvivorStandsFrozenThroughTheWalk(t *testing.T) {
	t.Parallel()
	run := session(t, 3, [][2]int{{1, 2}, {2, 3}, {1, 3}})[2]
	turns := time.Duration(len(run.u.Chain())+1) * parameter.NetworkSuccessionWindow
	run.world.port.(*link.MeshPort).Disconnect(1)
	run.u.beginSuccession(1)
	// Half a window either side of the end: the wall clock runs on between a rewind
	// and the drive that reads it.
	rewind(run, turns-parameter.NetworkSuccessionWindow/2)
	run.u.drive()
	if migrating := run.reg.Bools.Get("network.migrating").Load(); !run.world.frozen || run.u.State().Fork || !migrating {
		t.Fatalf("inside the walk: frozen %v, fork %v, migrating %v", run.world.frozen, run.u.State().Fork, migrating)
	}
	rewind(run, parameter.NetworkSuccessionWindow)
	run.u.drive()
	if !run.u.State().Fork || run.world.forked != 1 || run.world.frozen {
		t.Fatalf("past the last turn: fork %v, told %d times, frozen %v",
			run.u.State().Fork, run.world.forked, run.world.frozen)
	}

	lone := session(t, 2, [][2]int{{1, 2}})[1]
	lone.open(1, nil, false)
	lone.world.port.(*link.MeshPort).Disconnect(1)
	if lone.u.beginSuccession(1); !lone.u.State().Fork || lone.world.frozen {
		t.Fatalf("as a walk down an empty list opens: fork %v, frozen %v; want the fork at once", lone.u.State().Fork, lone.world.frozen)
	}
}

// TestARunWaitingForItsArrivalAsksItsNextHostForOne: a run that took its place back and
// waits for its own arrival, which went with the authority that scheduled it, follows the
// next host and is crossed in by it, live as that host still holds the run before it, once
// however often it says its membership. It takes no term at its own turn.
func TestARunWaitingForItsArrivalAsksItsNextHostForOne(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {2, 3}, {1, 3}})
	host, back := runs[1], runs[2]
	back.world.waits = true
	if err := runs[0].c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	if back.u.membership().Back {
		t.Error("a run asks the host that took it back, its arrival with it, for another")
	}
	runs[0].world.port.(*link.MeshPort).Close()
	for _, r := range runs[1:] {
		r.c.QueuePeerLost(1)
	}
	deliver(runs[1:], 3)
	if got := back.u.State(); got.Fork || got.Authority != 2 {
		t.Fatalf("the run waiting for its arrival holds %+v; want it following participant 2", got)
	}
	back.u.sayMember(2) // as it does each pass while its host resumes
	deliver(runs[1:], 1)
	if got := host.world.returned; len(got) != 1 || len(got[0]) != 1 || got[0][0].ID != 3 {
		t.Fatalf("its next host crossed %v in; want the run that waits, once", got)
	}

	runs = session(t, 3, [][2]int{{1, 2}, {2, 3}, {1, 3}})
	if err := runs[0].c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	candidate := runs[1]
	candidate.world.waits = true
	candidate.u.beginSuccession(1)
	if got := candidate.u.State(); got.Term != network.FirstTerm || got.Fork {
		t.Fatalf("at its own turn the run holds %+v; want no term taken, its walk open", got)
	}
}

// follower is participant 3 of five: it follows host 1 through participant 2, is linked
// beside to participant 4, the first candidate, and carries participant 5.
func follower(t *testing.T, fixed bool) (*run, *link.Mesh) {
	t.Helper()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(2, 3)
	mesh.Link(3, 5)
	mesh.Peer(3, 4)
	r := newRun(t, 3, mesh.Node(3), roster(5))
	r.openThrough(2, 1, chainOf(4, 2, 3), fixed)
	return r, mesh
}

// news is each kind of succession frame by which participant 4 says that host 1 is gone:
// its notice of the loss, and the record it takes the next term with.
func news(r *run) map[link.MessageType][]byte {
	return map[link.MessageType][]byte{
		network.MsgAuthorityReport:  signed(network.AuthorityReport{Term: network.FirstTerm, From: 4, Host: 1, Lost: true}),
		network.MsgAuthorityHandoff: handoff(record(r.u, network.FirstTerm+1, 4, 1)),
	}
}

// moved reports whether a succession frame changed anything on a follower: its walk or
// its host, its clock, the reports and records it notes as read, or what it passed on.
func moved(r *run, mesh *link.Mesh, body []byte) bool {
	r.u.mu.Lock()
	kept := len(r.u.reports) + len(r.u.accepted)
	r.u.mu.Unlock()
	return passed(mesh, body) != 0 || kept != 0 || r.world.frozen || r.u.Migrating() || r.u.Holder() != 1
}

// passed counts the neighbors of a follower that were sent body, as its author signed it.
func passed(mesh *link.Mesh, body []byte) (n int) {
	for _, id := range []link.PeerID{2, 4, 5} {
		in := make([]link.Inbound, 32)
		for _, m := range in[:mesh.Node(id).Drain(in)] {
			if m.Msg != nil && bytes.Equal(m.Msg.Payload, body) {
				n++
			}
		}
	}
	return n
}

// TestNewsOfTheAuthorityIsTakenFromTheWayUp: with no walk open, a loss notice and a
// handoff record are taken off the link this instance hears its authority on, the relay it
// joined through or the one a path was found through since, or off any once it has none.
// Off any other neither moves it, is noted as read, passed on or refused, so it acts once
// it comes on the way up. The host itself is moved by neither.
func TestNewsOfTheAuthorityIsTakenFromTheWayUp(t *testing.T) {
	t.Parallel()
	const relay, beside = 2, 4
	for _, c := range []struct {
		where string
		from  uint32
		path  uint32 // the relay it follows its host through now
		cut   bool
		taken bool
	}{
		{"on the relay it joined through", relay, relay, false, true},
		{"on a link beside", beside, relay, false, false},
		{"on the link a path was found through since", beside, beside, false, true},
		{"on the relay it joined through, its path another since", relay, beside, false, false},
		{"on a link beside, with no way up left", beside, relay, true, true},
	} {
		for _, kind := range []link.MessageType{network.MsgAuthorityReport, network.MsgAuthorityHandoff} {
			r, mesh := follower(t, false)
			r.world.path, r.world.cut = c.path, c.cut
			body, from := news(r)[kind], c.from
			if !c.taken {
				if r.u.Receive(uint8(kind), from, body); moved(r, mesh, body) || r.stat("network.term_refused") != 0 {
					t.Errorf("message %#x %s moved a follower, was noted, passed on or refused", kind, c.where)
				}
				from = c.path
			}
			r.u.Receive(uint8(kind), from, body)
			walks, follows, onward := r.u.Migrating(), r.u.Holder() == 4, passed(mesh, body) != 0
			if notice := kind == network.MsgAuthorityReport; walks != notice || follows == notice || !onward || !r.world.frozen {
				t.Errorf("message %#x on participant %d's link, first sent %s: walking %t, following its sender %t, passed on %t, frozen %t",
					kind, from, c.where, walks, follows, onward, r.world.frozen)
			}
		}
	}

	// The host has no way up to be told on, and is gone in nobody's word but its own.
	_, mesh := follower(t, false)
	mesh.Link(1, 4)
	host := newRun(t, 1, mesh.Node(1), roster(5))
	host.open(1, chainOf(4, 2, 3), false)
	for kind, body := range news(host) {
		if host.u.Receive(uint8(kind), beside, body); moved(host, mesh, body) {
			t.Errorf("message %#x, its first candidate's, moved the host it says is gone", kind)
		}
	}
}

// TestASurvivorGoesOnWithAnAuthorityFoundAlive: a walk ends, no turn taken and no hold
// lifted, once the epochs of the authority it lost come again, on a link here again or through
// the relay whose word opened the walk. A second loss under the term opens another. One that
// lost a link of its own waits on its redial, which takes its place back, and hears nothing.
func TestASurvivorGoesOnWithAnAuthorityFoundAlive(t *testing.T) {
	t.Parallel()
	const relay, lost = 2, 1
	for _, linked := range []bool{true, false} {
		r, mesh := follower(t, false)
		r.world.heard = map[uint32]uint64{lost: 7}
		notice := news(r)[network.MsgAuthorityReport]
		for range 2 {
			r.u.Receive(uint8(network.MsgAuthorityReport), relay, notice)
			if r.u.drive(); !r.u.Migrating() || passed(mesh, notice) == 0 {
				t.Fatalf("its relay's word of the loss left a survivor walking %t; want a walk, and the word passed on", r.u.Migrating())
			}
			if linked {
				mesh.Peer(lost, 3)
			}
			r.world.hears(lost, r.world.Position().Tick+1)
			rewind(r, 5*parameter.NetworkSuccessionWindow) // past its turn, and the last
			r.u.drive()
			migrating, hostLost := r.reg.Bools.Get("network.migrating").Load(), r.reg.Bools.Get("network.host_lost").Load()
			if got := r.u.State(); r.u.Migrating() || migrating || hostLost || got.Fork || got.Authority != lost || got.Term != network.FirstTerm || r.world.thawed != 0 {
				t.Errorf("its authority linked %t or heard again, a survivor holds %+v, walking %t, lifted %d holds; want it on that one still",
					linked, got, r.u.Migrating(), r.world.thawed)
			}
			if _, through := r.u.followed(); through == linked {
				t.Errorf("its authority linked again %t, a survivor follows it through a relay %t", linked, through)
			}
			mesh.Node(3).Disconnect(lost)
		}
	}

	mesh := network.NewMesh()
	mesh.Link(lost, 3)
	r := newRun(t, 3, mesh.Node(3), roster(3))
	r.world.redial, r.world.heard = true, map[uint32]uint64{}
	r.open(lost, chainOf(3, 2), false)
	hostLost := r.reg.Bools.Get("network.host_lost")
	for _, linked := range []bool{true, false} {
		mesh.Node(3).Disconnect(lost)
		hostLost.Store(true) // as the network system reads that link's end
		r.c.QueuePeerLost(lost)
		r.c.Apply()
		if linked {
			mesh.Peer(lost, 3)
		}
		r.world.hears(lost, r.world.Position().Tick+1)
		if r.u.drive(); !r.u.Redialing(lost) {
			t.Error("a link its host opened before its departure crossed ended a survivor's redial of that host")
		}
		r.u.RedialRefused(lost)
		if r.u.drive(); r.u.Migrating() == linked || hostLost.Load() == linked || r.u.State().Authority != lost {
			t.Errorf("its redial over and its host linked %t, a survivor walks %t, its host lost %t, and follows %d",
				linked, r.u.Migrating(), hostLost.Load(), r.u.State().Authority)
		}
	}
}

// TestAWalkEndsOnTheWordOfTheAuthorityItLostAlone: a host whose ticks stopped dials back the
// guest that let its link go, before that one reads the loss or while it redials. That link
// has the guest's turn wait past a window, as an epoch short of the tick it stands at does
// again, and ends no walk: with no other word the guest takes it. One that played on since
// ends its walk, under its host's hold too.
func TestAWalkEndsOnTheWordOfTheAuthorityItLostAlone(t *testing.T) {
	t.Parallel()
	const lost, window = 1, parameter.NetworkSuccessionWindow
	for _, c := range []struct {
		word    string
		redials bool
		epochs  int
		on      uint64 // the ticks past the guest's own each of them stands
	}{
		{"nothing", true, 0, 0},
		{"nothing, to one that redials nobody", false, 0, 0},
		{"epochs short of its guest's tick", true, 3, 0},
		{"an epoch its guest plays on by", true, 1, 1},
		{"an epoch its guest plays on by, to one that redials nobody", false, 1, 1},
	} {
		mesh := network.NewMesh()
		mesh.Link(lost, 2)
		dials := &dialingNode{MeshPort: mesh.Node(lost), mesh: mesh}
		host, guest := newRun(t, lost, dials, roster(2)), newRun(t, 2, mesh.Node(2), roster(2))
		guest.world.redial, guest.world.heard = c.redials, make(map[uint32]uint64)
		for _, r := range []*run{host, guest} {
			r.open(lost, chainOf(2), false)
		}
		guest.c.SetBaseline(guest.world.world, 0)
		mesh.Node(2).Disconnect(lost)
		guest.c.QueuePeerLost(lost)
		if c.redials {
			guest.c.Apply()
		}
		host.c.Apply() // its loop's pass, no tick of its
		waitDials(t, host, dials, 1)
		if guest.c.Apply(); !guest.u.linked(lost) || !guest.world.frozen {
			t.Fatalf("the guest is linked to its host again %t and stands %t; want both", guest.u.linked(lost), guest.world.frozen)
		}
		rewind(guest, window) // as long as a host that just took its term stands, saying nothing
		if guest.c.Apply(); !guest.u.Migrating() {
			t.Errorf("%s: a window in, a guest linked to its host again holds term %d", c.word, guest.u.Term())
		}
		ends := c.on != 0
		for i := range c.epochs {
			guest.world.hears(lost, guest.world.Position().Tick+c.on)
			if ends {
				guest.world.advance(1)
				guest.world.setHeld(true)
			}
			rewind(guest, window)
			if guest.c.Apply(); guest.u.Migrating() == ends || guest.u.Term() != network.FirstTerm {
				t.Errorf("%s: after %d a guest walks %t, of term %d; want it to walk %t, of the first",
					c.word, i+1, guest.u.Migrating(), guest.u.Term(), !ends)
			}
		}
		for range 2 {
			rewind(guest, window)
			guest.c.Apply()
		}
		if got := guest.u.State(); got.Migrating || got.Fork || (got.Authority == lost) != ends {
			t.Errorf("its host linked again and saying %s, a guest follows %d of term %d, walking %t, a fork %t; want it on that host still %t",
				c.word, got.Authority, got.Term, got.Migrating, got.Fork, ends)
		}
	}
}

// TestAWalkEndsOnAHoldOfTheAuthorityItLost: a host that holds the session, linked again, says
// so to the notice of a run that lost it, and through that one to who is behind it: each stands
// on under it, no turn taken and the place that loss cost given back, and walks again on a
// second loss. An index of the hold from before the loss is no such word, nor one off a link
// that is no way up, nor one that holds nothing.
func TestAWalkEndsOnAHoldOfTheAuthorityItLost(t *testing.T) {
	t.Parallel()
	const lost, relay, behind = 1, 2, 3
	for _, holds := range []bool{true, false} {
		mesh := network.NewMesh()
		mesh.Link(lost, relay)
		mesh.Link(relay, behind)
		dials := &dialingNode{MeshPort: mesh.Node(lost), mesh: mesh, far: func(id uint32) bool { return id == behind }}
		runs := []*run{newRun(t, lost, dials, roster(3)), newRun(t, relay, mesh.Node(relay), roster(3)), newRun(t, behind, mesh.Node(behind), roster(3))}
		host, guests := runs[0], runs[1:]
		for i, r := range runs {
			r.world.heard = make(map[uint32]uint64)
			r.openThrough([]link.PeerID{0, 0, relay}[i], lost, chainOf(relay, behind), false)
		}
		host.world.setHeld(true)
		in := make([]link.Inbound, 64)
		pass := func() {
			if err := host.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			deliver(runs, 2)
		}
		pass()
		pass()
		for loss := range 2 {
			deliver(runs, 3) // what was on its way comes ahead of the loss, and is read with it
			guests[0].world.advance(1)
			queueIndex(t, guests[0], lost, heldBy(guests[0], true))
			mesh.Node(relay).Disconnect(lost)
			host.c.QueuePeerLost(relay)
			host.world.setHeld(holds)
			host.c.Apply()
			waitDials(t, host, dials, loss+1)
			host.world.CrossDepartures([]network.RosterEntry{{ID: relay}})
			guests[0].c.QueuePeerLost(lost)
			guests[0].c.Apply()
			for _, m := range in[:mesh.Node(behind).Drain(in)] { // its relay's notice, and whatever went behind it
				if m.Msg != nil {
					route(guests[1], m)
					guests[1].c.Apply()
				}
			}
			for _, r := range guests {
				bringIndex(t, r, 4, heldBy(r, true))
				r.c.Apply()
				if !r.u.Migrating() {
					t.Fatalf("its host linked again and asked nothing, participant %d walks no more", r.world.local)
				}
			}
			for range 4 {
				for _, r := range runs {
					rewind(r, parameter.NetworkRejoinPassInterval)
				}
				pass()
			}
			for _, r := range guests {
				if got := r.u.State(); got.Migrating == holds || got.Authority != lost || got.Term != network.FirstTerm {
					t.Errorf("its host holding the session %t, participant %d walks %t after loss %d, following %d of term %d",
						holds, r.world.local, got.Migrating, loss+1, got.Authority, got.Term)
				}
			}
			if back := len(host.world.returned); holds && back != loss+1 || !holds && back != 0 {
				t.Errorf("holding the session %t, a host gave the one it dialed back its place %d times after loss %d", holds, back, loss+1)
			}
			if !holds {
				break
			}
		}
	}
}

// TestASurvivorOfAHostThatSaysNothingFollowsTheNext: a survivor linked again to the host it
// lost reads another's notice and follows the next host's record while that one says nothing,
// or an epoch short of its tick and nothing since, and may rejoin through a candidate as soon
// as its redial is over. While its redial goes on, a host that plays on has it read neither.
func TestASurvivorOfAHostThatSaysNothingFollowsTheNext(t *testing.T) {
	t.Parallel()
	const lost, next, window = 1, 3, parameter.NetworkSuccessionWindow
	for _, c := range []struct {
		word    string
		after   time.Duration // its word comes this long after the loss
		holds   bool          // and is an index of its hold, no epoch
		follows link.PeerID
	}{
		{"nothing", 0, false, next}, {"an epoch short of its tick", window, false, next},
		{"an epoch while the redial goes on", window / 2, false, lost}, {"its hold while the redial goes on", window / 2, true, lost},
	} {
		mesh := network.NewMesh()
		mesh.Link(lost, 2)
		mesh.Peer(2, next)
		r := newRun(t, 2, mesh.Node(2), roster(3))
		r.world.redial, r.world.heard = true, make(map[uint32]uint64)
		r.open(lost, chainOf(next, 2), false)
		r.c.SetBaseline(r.world.world, 0)
		mesh.Node(2).Disconnect(lost)
		r.c.QueuePeerLost(lost)
		r.c.Apply()
		mesh.Peer(lost, 2)
		if c.after != 0 {
			rewind(r, c.after)
			if c.holds {
				bringIndex(t, r, lost, heldBy(r, true))
			} else {
				r.world.hears(lost, r.world.Position().Tick)
				r.c.Apply()
			}
		}
		if _, open := r.u.Rejoins(lost); open != (c.after == window) || open == r.u.Redialing(lost) {
			t.Errorf("its host saying %s, a survivor redials it %t and may rejoin through a candidate %t", c.word, r.u.Redialing(lost), open)
		}
		r.u.Receive(uint8(network.MsgAuthorityReport), next, signed(network.AuthorityReport{Term: network.FirstTerm, From: next, Host: lost, Lost: true}))
		r.u.mu.Lock()
		_, read := r.u.reports[reportKey{next, network.FirstTerm, lost, true}]
		r.u.mu.Unlock()
		if read != (c.follows == next) {
			t.Errorf("its host saying %s, a survivor read another's notice of the loss %t", c.word, read)
		}
		r.u.Receive(uint8(network.MsgAuthorityHandoff), next, handoff(record(r.u, network.FirstTerm+1, next, lost)))
		if got := r.u.State(); got.Authority != c.follows || got.Migrating != (c.follows == lost) {
			t.Errorf("its host linked again and saying %s, a survivor handed the next host's record follows %d, walking %t; want %d",
				c.word, got.Authority, got.Migrating, c.follows)
		}
	}
}

// TestTheNextHostCountsItsGroupWithTheLostOneLinked: with the lost host's link here again, its
// ticks stopped, the one that took its term reads what its group reports of joining it, and a
// relay that follows that one passes on what comes from behind it: the group resumes, and
// nobody is sent away at the floor.
func TestTheNextHostCountsItsGroupWithTheLostOneLinked(t *testing.T) {
	t.Parallel()
	const lost, next, relay, behind = 1, 2, 3, 4
	for _, back := range []link.PeerID{0, next, relay} {
		mesh := network.NewMesh()
		mesh.Link(lost, next)
		mesh.Link(lost, relay)
		mesh.Link(relay, behind)
		mesh.Peer(next, relay)
		runs := make([]*run, 4)
		for i := range runs {
			runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(4))
			runs[i].world.heard = make(map[uint32]uint64)
			runs[i].openThrough([]link.PeerID{0, 0, 0, relay}[i], lost, chainOf(next, relay), false)
			runs[i].c.SetBaseline(runs[i].world.world, 0)
		}
		runs[relay-1].world.redial = back == relay // which its own turn waits on
		group, host := runs[1:], runs[next-1]
		for _, id := range []uint32{next, relay} {
			mesh.Node(link.PeerID(id)).Disconnect(lost)
			runs[id-1].c.QueuePeerLost(lost)
		}
		if back == relay {
			mesh.Peer(lost, relay)
		}
		if deliver(group[1:], 2); back == next {
			host.c.Apply() // takes the term, then finds that link
			mesh.Peer(lost, next)
		}
		deliver(group, 4)
		for range 7 {
			for _, r := range group {
				rewind(r, parameter.NetworkRejoinPassInterval)
			}
			deliver(group, 2)
		}
		host.world.advance(parameter.NetworkSuccessionTicks)
		deliver(group, 1)
		for _, r := range group {
			if r.u.Holder() != next {
				t.Errorf("the lost host linked to %d, participant %d follows %d; want %d", back, r.world.local, r.u.Holder(), next)
			}
		}
		if host.world.thawed != 1 || len(host.world.departed) != 0 {
			t.Errorf("the lost host linked to %d, the next one resumed %d time(s) and sent away %v; want once and nobody", back, host.world.thawed, host.world.departed)
		}
	}
}

// TestARecordPassedOverIsTakenOnceItsWayUpSaysOrGoes: the next host's record reaches a
// survivor beside its way up before any word of the loss, and is passed over. It follows
// that host once its relay's notice opens its walk, its own answered with the record, or
// once that relay goes too with nothing said and the next host publishes, which it asks
// for that record.
func TestARecordPassedOverIsTakenOnceItsWayUpSaysOrGoes(t *testing.T) {
	t.Parallel()
	const relay, survivor, next = 1, 2, 3
	for _, c := range []struct {
		then    string
		happens func(mesh *link.Mesh, runs []*run)
		follows link.PeerID
	}{
		{"its relay says so", func(_ *link.Mesh, runs []*run) { runs[relay].c.QueuePeerLost(1) }, 4},
		{"its relay goes", func(*link.Mesh, []*run) {}, 4},
		{"its relay goes, and the next host with it", func(mesh *link.Mesh, _ []*run) { _ = mesh.Node(4).Close() }, 1},
	} {
		mesh := network.NewMesh()
		mesh.Link(1, 2)
		mesh.Link(2, 3)
		mesh.Link(1, 4)
		mesh.Peer(3, 4)
		runs := make([]*run, 4)
		for i := range runs {
			runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(4))
			runs[i].openThrough([]link.PeerID{0, 0, 2, 0}[i], 1, chainOf(4, 2, 3), false)
		}
		if err := runs[0].c.PublishDue(); err != nil {
			t.Fatalf("keyframe: %v", err)
		}
		deliver(runs, 3)
		_ = mesh.Node(1).Close()
		runs[next].c.QueuePeerLost(1)
		deliver([]*run{runs[next], runs[survivor]}, 3)
		far := runs[survivor]
		if runs[next].u.Holder() != 4 || far.u.Holder() != 1 || far.u.Migrating() {
			t.Fatalf("the first candidate follows %d; the survivor %d, walking %t; want the one hosting and the other told nothing by its relay yet",
				runs[next].u.Holder(), far.u.Holder(), far.u.Migrating())
		}
		if c.happens(mesh, runs); c.then != "its relay says so" {
			_ = mesh.Node(2).Close()
			far.world.cut = true
			far.c.QueuePeerLost(2)
		}
		if err := runs[next].c.PublishDue(); err != nil {
			t.Fatal(err)
		}
		deliver(runs[1:], 4)
		if got := far.u.Holder(); got != c.follows || len(far.world.handoffs) != int(c.follows/4) {
			t.Errorf("%s: the survivor follows %d after %d handoffs; want it following participant %d", c.then, got, len(far.world.handoffs), c.follows)
		}
	}
}

// TestALaterTermIsAskedForWhereItsNewsIsTaken: an instance that meets an artifact of a
// later term asks the link it came on, that one alone, with its own notice, where it would
// take the record there: on its way up, or anywhere with none. Once a pass, and not in a
// walk, which asks everyone, nor where no record moves it: its host linked, a session
// pinned, a fork, a viewer, the host. Asked or not, that link is no way up from then on.
func TestALaterTermIsAskedForWhereItsNewsIsTaken(t *testing.T) {
	t.Parallel()
	const relay, beside = 2, 4
	notice := signed(network.AuthorityReport{Term: network.FirstTerm, From: 3, Host: 1, Lost: true})
	for _, c := range []struct {
		when string
		from uint32
		set  func(r *run, mesh *link.Mesh)
		asks int
	}{
		{"on its way up", relay, func(*run, *link.Mesh) {}, 1},
		{"on a link beside", beside, func(*run, *link.Mesh) {}, 0},
		{"on a link beside, with no way up", beside, func(r *run, _ *link.Mesh) { r.world.cut = true }, 1},
		{"in a walk", relay, func(r *run, _ *link.Mesh) { r.u.mu.Lock(); r.u.contested, r.u.lost = r.u.term, 1; r.u.mu.Unlock() }, 0},
		{"with its host linked", relay, func(_ *run, mesh *link.Mesh) { mesh.Peer(1, 3) }, 0},
		{"in a session pinned to its host", relay, func(r *run, _ *link.Mesh) { r.u.Pin(true) }, 0},
		{"as a fork", relay, func(r *run, _ *link.Mesh) { r.u.giveUp("criterion") }, 0},
		{"as a viewer", relay, func(r *run, _ *link.Mesh) { r.world.local = 0; r.openThrough(2, 1, nil, false) }, 0},
		{"as the host", relay, func(r *run, _ *link.Mesh) { r.open(3, chainOf(4, 2, 3), false) }, 0},
	} {
		r, mesh := follower(t, false)
		c.set(r, mesh)
		for _, pass := range []int{1, 1, 2} { // twice in a pass, then in the next
			if pass == 2 {
				rewind(r, parameter.NetworkRejoinPassInterval)
			}
			// A repair names no link, and nobody is asked for it.
			if r.u.admit(network.FirstTerm+1, 0) || r.u.admit(network.FirstTerm+1, c.from) {
				t.Fatalf("%s, an artifact of a later term was acted on", c.when)
			}
		}
		asked, others := 0, 0
		for _, id := range []link.PeerID{2, 4, 5} {
			in := make([]link.Inbound, 32)
			for _, m := range in[:mesh.Node(id).Drain(in)] {
				switch {
				case m.Msg == nil || m.Msg.Type != network.MsgAuthorityReport:
				case uint32(id) == c.from && bytes.Equal(m.Msg.Payload, notice):
					asked++
				default:
					others++
				}
			}
		}
		if asked != 2*c.asks || others != 0 || len(r.u.reports) != 0 {
			t.Errorf("met %s, a later term was asked for %d times in two passes, with %d notices beside and %d noted here; want %d and none",
				c.when, asked, others, len(r.u.reports), 2*c.asks)
		}
		if up := r.world.WayUp(relay); up != (c.from != relay) || !slices.Contains(r.world.letGo, c.from) {
			t.Errorf("a later term met %s leaves its relay its way up: %t, and let go of %v, want %d", c.when, up, r.world.letGo, c.from)
		}
	}
}

// TestARelayThatBringsALaterTermIsLetGo: a relay that brings a later term than the person
// it carries holds is no way up until a record names it again. Where what it sent of that
// term was lost, the answer to the asker's notice does so a round trip later, with nothing
// redialed and nobody dialed for the walk meanwhile. A record its roster refuses never
// does: it says so once, walks its list, and redials the relay's door as its link closes.
func TestARelayThatBringsALaterTermIsLetGo(t *testing.T) {
	t.Parallel()
	for _, refuses := range []bool{false, true} {
		mesh := network.NewMesh()
		for _, l := range [][2]link.PeerID{{1, 2}, {2, 3}, {3, 4}, {1, 5}, {1, 6}} {
			mesh.Link(l[0], l[1])
		}
		node := &dialingNode{MeshPort: mesh.Node(4), mesh: mesh, down: true}
		runs := make([]*run, 4)
		for i, up := range []link.PeerID{0, 0, 2, 3} {
			var port engine.NetworkPort = mesh.Node(link.PeerID(i + 1))
			if i == 3 {
				port = node
			}
			runs[i] = newRun(t, uint32(i+1), port, roster(6))
			runs[i].openThrough(up, 1, chainOf(2, 3, 6, 4), false)
		}
		host, next, r := runs[0], runs[1], runs[3]
		r.world.redial = true
		play := func(by *run, rounds int) {
			for _, r := range runs {
				r.world.advance(parameter.SnapshotCorrectionTicks)
			}
			if err := by.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			deliver(runs, rounds)
			waitDials(t, r, node, 0)
		}
		play(host, 4)
		runs = runs[1:]
		_ = mesh.Node(1).Close()
		node.SetShape(link.LinkShape{LossEvery: 1})
		next.c.QueuePeerLost(1)
		deliver(runs, 3)
		node.SetShape(link.LinkShape{})
		if refuses {
			r.world.roster[4].Slot = 9 // a place nobody else holds it in
		}

		play(next, 0)
		for rounds := 0; r.world.WayUp(3); rounds++ {
			if deliver(runs, 1); rounds == 10 {
				t.Fatal("the relay is its way up still, ten rounds after its host published a later term")
			}
		}
		if r.world.Reaches() || r.u.Holder() != 1 {
			t.Fatalf("its relay let go, participant 4 follows %d and has a way up %t", r.u.Holder(), r.world.Reaches())
		}
		deliver(runs, 2)
		if followed := r.u.Holder() == 2 && r.world.WayUp(3); followed == refuses {
			t.Errorf("a round trip after its relay was let go, participant 4 follows %d, through it %t; it refuses the record %t",
				r.u.Holder(), r.world.WayUp(3), refuses)
		}
		if waitDials(t, r, node, 0); len(r.world.redials) != 0 || slices.Contains(node.dials(), "6 at mesh:7777") {
			t.Errorf("within a round trip of its relay let go, participant 4 redialed %v and dialed %v", r.world.redials, node.dials())
		}
		if !refuses {
			if r.u.admit(network.FirstTerm, 3) || !r.world.WayUp(3) {
				t.Error("an artifact of the term it left was acted on, or let its relay go")
			}
			continue
		}

		for range 2 * parameter.NetworkSuccessionWindow / parameter.NetworkRejoinPassInterval {
			rewind(r, parameter.NetworkRejoinPassInterval)
			play(next, 2)
		}
		said := len(slices.DeleteFunc(slices.Clone(r.world.said), func(s string) bool { return !strings.HasPrefix(s, "Refused a conflicting") }))
		if said != 1 || len(r.world.redials) != 0 || !slices.Contains(node.dials(), "6 at mesh:7777") {
			t.Errorf("walking beside the relay it let go, participant 4 said %d times it refused the record, redialed %v and dialed %v; want once, nobody and its list",
				said, r.world.redials, node.dials())
		}
		node.Disconnect(3)
		r.u.drive()
		if !slices.Equal(r.world.redials, []link.PeerID{3}) || !r.u.Redialing(3) || r.u.State().Fork {
			t.Errorf("as that relay's link closed, participant 4 redialed %v, for a window %t, and went on alone %t; want its door",
				r.world.redials, r.u.Redialing(3), r.u.State().Fork)
		}
		rewind(r, time.Duration(len(r.u.Chain())+1)*parameter.NetworkSuccessionWindow)
		if r.u.drive(); !r.u.State().Fork {
			t.Error("its door not taking it back, participant 4 did not go on alone past its list")
		}
	}
}

// TestASuccessionFrameItsAuthorDidNotSignMovesNothing: a loss notice and a handoff record
// brought on the way up are refused and counted where they are unsigned, signed by the
// relay that brought them, altered since, or in the name of nobody the roster holds.
func TestASuccessionFrameItsAuthorDidNotSignMovesNothing(t *testing.T) {
	t.Parallel()
	const relay = 2
	for what, key := range map[string]network.Key{"unsigned": {}, "signed by its relay": keyOf(relay), "altered since": keyOf(4), "in a stranger's name": keyOf(9)} {
		for _, kind := range []link.MessageType{network.MsgAuthorityReport, network.MsgAuthorityHandoff} {
			r, mesh := follower(t, false)
			author := link.PeerID(4)
			if what == "in a stranger's name" {
				author = 9
			}
			rep := network.AuthorityReport{Term: network.FirstTerm, From: author, Host: 1, Lost: true}.Sign(key)
			rec := record(r.u, network.FirstTerm+1, author, 1).Sign(key)
			if what == "altered since" {
				rep.Via, rec.EvidenceTick = 5, rec.EvidenceTick+1
			}
			body, err := network.EncodeAuthorityReport(rep)
			if kind == network.MsgAuthorityHandoff {
				body, err = network.EncodeHandoff(rec)
			}
			if err != nil {
				t.Fatal(err)
			}
			r.u.Receive(uint8(kind), relay, body)
			if refused := r.stat("network.term_refused"); refused != 1 || moved(r, mesh, body) {
				t.Errorf("message %#x %s was refused %d times; want once, and a follower left as it was", kind, what, refused)
			}
		}
	}
}

// TestALinkFillsItsOwnShareOfTheSuccessionQueue: a link that floods succession messages
// leaves room for another's, whose notice is then read as it would have been alone.
func TestALinkFillsItsOwnShareOfTheSuccessionQueue(t *testing.T) {
	t.Parallel()
	r, mesh := follower(t, false)
	for range 20 * maxQueuedAuthorityFrames {
		r.c.ReceiveAuthorityFrame(uint8(network.MsgAuthorityReport), 4, []byte("a flood"))
	}
	_ = mesh.Node(1).Close()
	r.c.ReceiveAuthorityFrame(uint8(network.MsgAuthorityReport), 2, signed(network.AuthorityReport{Term: network.FirstTerm, From: 2, Host: 1, Lost: true}))
	if r.c.Apply(); !r.u.Migrating() {
		t.Fatal("its relay's notice of the loss went unread behind another link's flood")
	}
}

// TestTheHostResumesOnceItsGroupIsIn: the new host holds its group still until
// every survivor's membership has reached it, the lost authority's own bots and the
// Wraiths aside, or until the window runs out on whoever is missing.
func TestTheHostResumesOnceItsGroupIsIn(t *testing.T) {
	t.Parallel()
	took := func(resumeBy time.Time) *run {
		r := newRun(t, 2, nil, append(roster(3),
			network.RosterEntry{ID: 4, Slot: 3, Holder: 1}, network.RosterEntry{ID: 5, Slot: 4, Away: true}))
		r.open(1, chainOf(2, 3), false)
		r.u.beginSuccession(1)
		if err := r.u.adopt(record(r.u, network.FirstTerm+1, 2, 1), 0); err != nil {
			t.Fatalf("the host's own record: %v", err)
		}
		r.u.mu.Lock()
		r.u.resumeBy = resumeBy
		r.u.mu.Unlock()
		r.u.driveResume()
		return r
	}
	waiting := took(time.Now().Add(time.Hour))
	if waiting.world.thawed != 0 {
		t.Fatal("the host resumed before participant 3's membership reached it")
	}
	waiting.u.Receive(uint8(network.MsgAuthorityReport), 3, signed(network.AuthorityReport{Term: network.FirstTerm + 1, From: 3, Host: 2}))
	waiting.u.driveResume()
	if waiting.world.thawed != 1 {
		t.Fatalf("with its group in the host resumed %d times, want once", waiting.world.thawed)
	}
	if late := took(time.Now().Add(-time.Millisecond)); late.world.thawed != 1 {
		t.Fatalf("past the window the host resumed %d times, want once", late.world.thawed)
	}
}

// TestANextHostOnItsWayBackIsFollowed: a survivor that holds its next host away gives it its
// turn, dials it and follows its record where the arrival that brought it back, the lost
// authority's last word, is still to apply here, and none of it where nothing says so.
func TestANextHostOnItsWayBackIsFollowed(t *testing.T) {
	t.Parallel()
	const next = 4
	for _, back := range []bool{true, false} {
		r, _ := follower(t, false)
		rec := record(r.u, network.FirstTerm+1, next, 1)
		rec.Chain = chainOf(next, 2, 3)
		rec.Roster = roster(5)
		r.world.CrossDepartures([]network.RosterEntry{{ID: next}})
		if back {
			r.world.arriving = roster(5)[next-1:]
		}
		r.u.beginSuccession(1)
		if first := r.u.walkTargets(time.Now()); slices.Contains(first, next) != back {
			t.Errorf("its return scheduled here %t, a survivor walks to %v; want its next host dialed %t", back, first, back)
		}
		r.u.Receive(uint8(network.MsgAuthorityHandoff), next, handoff(rec))
		if got := r.u.Holder() == next; got != back {
			t.Errorf("its return scheduled here %t, a next host held away is followed %t", back, got)
		}
	}
}

// TestEachHostOfATermCountsItsOwnGroup: where the lost authority's last departure reached one
// of two candidates alone, each takes the same term. Neither counts the other or whoever
// joined that one, linked to its own group as they are: each resumes with its window, and at
// its floor keeps the places of the other group as Wraiths, and of nobody else.
func TestEachHostOfATermCountsItsOwnGroup(t *testing.T) {
	t.Parallel()
	const first, second = 2, 3 // whom 4 and 5 follow
	mesh := network.NewMesh()
	runs := make([]*run, 4)
	for i := range runs {
		id := link.PeerID(i + first)
		runs[i] = newRun(t, uint32(id), mesh.Node(id), roster(5))
		runs[i].open(1, chainOf(first, second), false)
		runs[i].c.SetBaseline(runs[i].world.world, 0)
		if id == second || id == 5 {
			runs[i].world.CrossDepartures([]network.RosterEntry{{ID: first}})
			runs[i].world.departed = nil
		}
	}
	for _, l := range [][2]link.PeerID{{first, 4}, {second, 5}, {first, second}, {4, 5}} {
		mesh.Peer(l[0], l[1])
	}
	for _, r := range runs {
		r.c.QueuePeerLost(1)
	}
	deliver(runs, 6)
	for i, host := range []link.PeerID{first, second, first, second} {
		if got := runs[i].u.State(); got.Authority != host || got.Term != network.FirstTerm+1 {
			t.Fatalf("participant %d follows %d of term %d; want %d of the next", runs[i].world.local, got.Authority, got.Term, host)
		}
	}
	for _, c := range []struct {
		host   *run
		others []link.PeerID
	}{{runs[0], []link.PeerID{second, 5}}, {runs[1], []link.PeerID{4}}} {
		if c.host.world.thawed != 0 {
			t.Errorf("host %d resumed ahead of its window on what the other's group joined", c.host.world.local)
		}
		rewind(c.host, parameter.NetworkSuccessionWindow)
		c.host.c.Apply()
		c.host.world.advance(parameter.NetworkSuccessionTicks)
		c.host.c.Apply()
		var away []link.PeerID
		for _, gone := range c.host.world.departed {
			for _, p := range gone {
				away = append(away, p.ID)
			}
		}
		if c.host.world.thawed != 1 || !slices.Equal(away, c.others) {
			t.Errorf("host %d resumed %d times and kept the places of %v; want once, and those of %v", c.host.world.local, c.host.world.thawed, away, c.others)
		}
	}
}

// TestAPinnedAuthorityDoesNotMove is the option a deployment needs and a person
// hosting a game does not. The policy is the coordinator's and travels in the
// offer, because a disagreement about it is one instance electing and one refusing.
// What a pinned survivor keeps of the others is the run's rule, not the authority's:
// its fork is handed the roster it held.
func TestAPinnedAuthorityDoesNotMove(t *testing.T) {
	t.Parallel()
	guest := newRun(t, 2, nil, roster(2))
	guest.u.Open(network.SessionOffer{
		Host: 1, Assigned: 2, Term: network.FirstTerm,
		Roster: roster(2), Chain: chainOf(1, 2), FixedAuthority: true,
	}, 2)

	// The succession still opens — opening it is what floods the loss to survivors
	// a relay away — and ends one window earlier than a fruitless one, because no
	// record is coming.
	guest.u.peerLost(1)

	got := guest.u.State()
	if !got.Fork {
		t.Fatalf("a pinned session did not fork on losing its authority: %+v", got)
	}
	if got.Authority == 2 || got.Term != network.FirstTerm {
		t.Fatalf("a pinned session moved its authority: %+v", got)
	}
	if !guest.reg.Bools.Get("network.host_lost").Load() {
		t.Fatal("the survivor did not report the loss")
	}
	if guest.world.forked != 1 || len(guest.world.forkedAs) != 2 {
		t.Fatalf("the fork was told %d times with %d roster entries; want once with the 2 it held",
			guest.world.forked, len(guest.world.forkedAs))
	}

	// A pinned guest walks to nobody; the one wait it has is its redial of the host,
	// which reads as the host lost rather than as a migration.
	redialing := newRun(t, 2, nil, roster(2))
	redialing.world.redial = true
	redialing.u.Open(network.SessionOffer{
		Host: 1, Assigned: 2, Term: network.FirstTerm, Roster: roster(2), FixedAuthority: true,
	}, 2)
	redialing.u.peerLost(1)
	if redialing.u.State().Fork || !redialing.world.frozen {
		t.Fatal("a pinned guest forked, or played on, before its redial ended")
	}
	if redialing.reg.Bools.Get("network.migrating").Load() {
		t.Fatal("a pinned guest's redial reads as a migration")
	}
	redialing.u.RedialRefused(1)
	redialing.u.drive()
	if !redialing.u.State().Fork {
		t.Fatal("a pinned guest whose redial was refused did not fork")
	}

	// No record moves it either, one a candidate signed and its way up brought included,
	// before the loss or while it waits on its relay.
	for _, lost := range []bool{false, true} {
		following, _ := follower(t, true)
		body := news(following)
		if lost {
			following.u.Receive(uint8(network.MsgAuthorityReport), 2, body[network.MsgAuthorityReport])
		}
		for i, from := range []uint32{2, 4} {
			following.u.Receive(uint8(network.MsgAuthorityHandoff), from, body[network.MsgAuthorityHandoff])
			if refused, said := following.stat("network.term_refused"), len(following.world.said); following.u.Holder() != 1 || refused != int64(i+1) || said != 1 {
				t.Errorf("its host lost %t, a pinned follower handed one record %d time(s) follows %d, refused %d and said %d; want its host, each refused and that said once",
					lost, i+1, following.u.Holder(), refused, said)
			}
		}
	}
}

// TestARefusedRecordIsSaidOnceATerm: a record asked for each pass and refused each time is
// said once, another term's anew, and so is a rival's for a term whose own record was
// refused first and followed since, or any in another session.
func TestARefusedRecordIsSaidOnceATerm(t *testing.T) {
	t.Parallel()
	r, _ := follower(t, false)
	hand := func(body []byte, times, refused, said int) {
		t.Helper()
		for range times {
			r.u.Receive(uint8(network.MsgAuthorityHandoff), 2, body)
		}
		says := slices.DeleteFunc(slices.Clone(r.world.said), func(s string) bool { return !strings.HasPrefix(s, "Refused a conflicting") })
		if got := int(r.stat("network.term_refused")); got != refused || len(says) != said {
			t.Errorf("%d records refused and %d said, want %d and %d: %q", got, len(says), refused, said, says)
		}
	}
	first := handoff(record(r.u, network.FirstTerm+1, 4, 1))
	rival, another := handoff(record(r.u, network.FirstTerm+1, 2, 1)), handoff(record(r.u, network.FirstTerm+2, 2, 1))
	r.world.roster[4].Slot = 9 // no place the record has it in
	hand(another, 2, 2, 1)
	hand(first, 2, 4, 2)
	r.world.roster[4].Slot = 4
	hand(first, 1, 4, 2)
	hand(rival, 2, 6, 3)
	r.openThrough(2, 1, chainOf(4, 2, 3), true)
	hand(rival, 1, 7, 4)
}

// TestAPinnedRelayedPersonFollowsItsRelay: a person a relay carries in a pinned
// session holds on through that relay's notice while it stays linked, for
// NetworkFollowWindow, and once that link goes redials the relay at its door,
// whichever came first and however often the notice comes again. A bot and a run with
// no loop wait on no relay.
func TestAPinnedRelayedPersonFollowsItsRelay(t *testing.T) {
	t.Parallel()
	notice := signed(network.AuthorityReport{Term: network.FirstTerm, From: 2, Host: 1, Lost: true})
	relayed := func(linked, fixed bool, shape func(*stub)) (*run, *link.Mesh) {
		mesh := network.NewMesh()
		mesh.Link(1, 2)
		if linked {
			mesh.Link(2, 3)
		}
		r := newRun(t, 3, mesh.Node(3), roster(3))
		if shape != nil {
			shape(r.world)
		}
		r.openThrough(2, 1, chainOf(2, 3), fixed)
		return r, mesh
	}
	lostHost := func(r *run) bool {
		return r.reg.Bools.Get("network.host_lost").Load() && !r.reg.Bools.Get("network.migrating").Load() &&
			!r.reg.Bools.Get("network.relay_lost").Load()
	}

	held, _ := relayed(true, true, nil)
	held.u.onReport(2, notice)
	if held.u.State().Fork || !held.world.frozen {
		t.Fatal("a person its relay carries forked, or played on, on that relay's notice")
	}
	if !lostHost(held) || !held.u.State().Migrating {
		t.Fatal("following its relay, the person does not read as having lost a pinned host, or waits on nobody")
	}
	rewind(held, parameter.NetworkSuccessionWindow)
	held.u.drive()
	if held.u.State().Fork {
		t.Fatal("the person forked within the window its relay redials the host in")
	}
	rewind(held, parameter.NetworkFollowWindow-parameter.NetworkSuccessionWindow)
	held.u.drive()
	if !held.u.State().Fork || held.world.forked != 1 {
		t.Fatalf("its relay still linked past the follow window: fork %v, told %d times; want it forked once",
			held.u.State().Fork, held.world.forked)
	}

	gone, mesh := relayed(true, true, nil)
	gone.u.onReport(2, notice)
	mesh.Node(3).Disconnect(2)
	gone.world.cut, gone.world.redial = true, true
	gone.u.drive() // ends the follow, the relay unlinked
	gone.u.drive() // cut off, so it redials the relay
	if !lostHost(gone) {
		t.Fatal("redialing its relay, the person does not read as having lost a pinned host")
	}
	mesh.Peer(2, 3)
	gone.u.onReport(2, notice) // the notice again, on a link to that relay since: read once, it opens no second wait
	if gone.u.State().Fork || !slices.Equal(gone.world.redials, []link.PeerID{2}) || !gone.u.Redialing(2) {
		t.Fatalf("its relay unlinked: fork %v, redials %v, redialing %v; want the relay redialed and no fork",
			gone.u.State().Fork, gone.world.redials, gone.u.Redialing(2))
	}
	if !gone.u.RedialAdmitted(2) || !gone.u.State().Fork {
		t.Fatal("admitted back through its relay's door, the run was not left to the one admitted")
	}

	// Its relay's link went first: read with the notice in one drain, or seen by a
	// pass of its own before the notice came.
	for _, cutFirst := range []bool{false, true} {
		early, _ := relayed(false, true, func(s *stub) { s.cut, s.redial = true, true })
		if cutFirst {
			early.u.drive()
		}
		early.u.onReport(2, notice)
		early.u.onReport(2, notice)
		early.u.drive()
		if early.u.State().Fork || !slices.Equal(early.world.redials, []link.PeerID{2}) || !early.u.Redialing(2) {
			t.Fatalf("its relay gone before the notice (cut off first %v): fork %v, redials %v; want the relay redialed once and no fork",
				cutFirst, early.u.State().Fork, early.world.redials)
		}
		if !early.world.frozen || !lostHost(early) {
			t.Fatalf("redialing the relay it lost first (cut off first %v), the person played on or did not read the host lost", cutFirst)
		}
		if !early.u.RedialAdmitted(2) {
			t.Fatalf("admitted back through its relay's door (cut off first %v), the run was not left to the one admitted", cutFirst)
		}
	}

	for name, shape := range map[string]func(*stub){
		"a bot, which shares its holder's fate": func(s *stub) { s.seated = true },
		"a run with no loop to redial on":       func(s *stub) { s.loopless = true },
	} {
		r, _ := relayed(true, true, shape)
		r.u.onReport(2, notice)
		if !r.u.State().Fork || len(r.world.redials) != 0 {
			t.Fatalf("%s waited on its relay rather than forking with it: fork %v, redials %v",
				name, r.u.State().Fork, r.world.redials)
		}
	}
}

// TestAMovingSessionsPersonRedialsItsRelayFirst: where the session migrates, a person whose
// relay's word opened its walk waits a window on that relay, and once its link goes redials
// its door, once, before it takes the turn it has or gives up. It dials that relay no peer
// link meanwhile, and a record it follows ends the redial with the walk.
func TestAMovingSessionsPersonRedialsItsRelayFirst(t *testing.T) {
	t.Parallel()
	const window = parameter.NetworkSuccessionWindow
	notice := signed(network.AuthorityReport{Term: network.FirstTerm, From: 2, Host: 1, Lost: true})
	walking := func(chain network.SuccessionChain, gone, redial bool) (*run, *link.Mesh) {
		mesh := network.NewMesh()
		mesh.Link(1, 2)
		mesh.Link(2, 3)
		r := newRun(t, 3, mesh.Node(3), roster(3))
		r.openThrough(2, 1, chain, false)
		r.c.SetBaseline(r.world.world, 0)
		r.world.redial = redial
		r.u.onReport(2, notice)
		if gone {
			mesh.Node(3).Disconnect(2)
			r.u.drive()
		}
		return r, mesh
	}
	first, nobody := chainOf(3, 2), chainOf()
	ends := func(chain network.SuccessionChain) string {
		return map[bool]string{true: "it hosts", false: "it goes on alone"}[len(chain) != 0]
	}
	reads := func(r *run) string {
		switch at := r.u.State(); {
		case at.Fork:
			return "it goes on alone"
		case at.Authority == 3:
			return "it hosts"
		}
		return "it waits"
	}
	for name, chain := range map[string]network.SuccessionChain{"the first candidate": first, "behind no candidate": nobody} {
		waits := window
		if len(chain) == 0 {
			waits = parameter.NetworkFollowWindow // nobody's turn follows
		}
		linked, _ := walking(chain, false, true)
		rewind(linked, waits-window/10)
		linked.u.drive()
		before := reads(linked)
		rewind(linked, window/10)
		if linked.u.drive(); before != "it waits" || reads(linked) != ends(chain) || len(linked.world.redials) != 0 {
			t.Errorf("%s, its relay linked: %s, and past its wait %s, redialing %v; want it waiting, then %s", name, before, reads(linked), linked.world.redials, ends(chain))
		}
		if none, _ := walking(chain, true, false); reads(none) != ends(chain) {
			t.Errorf("%s, its relay gone and no door of that one's to dial: %s; want that %s", name, reads(none), ends(chain))
		}

		for _, c := range []struct {
			door string
			then func(*run, *link.Mesh)
			want string
		}{
			{"answering nobody yet", func(r *run, _ *link.Mesh) { rewind(r, window-window/10) }, "it waits"},
			{"answering nobody", func(r *run, _ *link.Mesh) { rewind(r, window) }, ends(chain)},
			{"turning it away", func(r *run, _ *link.Mesh) { r.u.RedialRefused(2) }, ends(chain)},
			{"answering nobody, a link to its relay come and gone", func(r *run, mesh *link.Mesh) {
				mesh.Peer(2, 3)
				r.u.drive()
				mesh.Node(3).Disconnect(2)
				r.u.drive()
				rewind(r, window)
			}, ends(chain)},
			{"admitting it", func(r *run, _ *link.Mesh) {
				if !r.u.RedialAdmitted(2) {
					t.Errorf("%s, its relay's door admitting it, the run was not left to the one admitted", name)
				}
			}, "it goes on alone"}, // the run admitted in its place
		} {
			r, mesh := walking(chain, true, true)
			if !slices.Equal(r.world.redials, []link.PeerID{2}) || !r.u.Redialing(2) || reads(r) != "it waits" {
				t.Fatalf("%s, its relay gone: %s, redials %v; want that relay's door redialed first", name, reads(r), r.world.redials)
			}
			c.then(r, mesh)
			r.u.drive()
			if reads(r) != c.want || len(r.world.redials) != 1 {
				t.Errorf("%s, its relay's door %s: %s, after redials %v; want one, and that %s", name, c.door, reads(r), r.world.redials, c.want)
			}
		}
	}

	// Its relay's link going as its wait ends, it takes its turn ahead of the next one's
	late, mesh := walking(chainOf(3, 2), false, true)
	const left = window / 10 // of its wait
	rewind(late, window-left)
	mesh.Node(3).Disconnect(2)
	late.u.drive()
	rewind(late, window+left-parameter.NetworkRejoinPassInterval)
	before := reads(late)
	if late.u.drive(); before != "it waits" || reads(late) != "it hosts" {
		t.Errorf("its relay gone late in its turn, the first candidate a pass ahead of the next one's: %s, then %s; want it waiting, then hosting", before, reads(late))
	}

	slow, _ := walking(chainOf(2, 3), true, true)
	rewind(slow, window)
	if slow.u.drive(); reads(slow) != "it waits" || !slow.u.RedialAdmitted(2) {
		t.Errorf("its relay's door admitting it past the redial's window, its turn yet to come: %s, and the admission was turned down", reads(slow))
	}

	followed, _ := walking(chainOf(2, 3), true, true)
	if dials := followed.u.walkTargets(time.Now()); len(dials) != 0 {
		t.Fatalf("redialing its relay's door, the next candidate itself, the person dials %v; want no link to that one beside", dials)
	}
	if err := followed.u.adopt(record(followed.u, network.FirstTerm+1, 2, 1), 2); err != nil || followed.u.Redialing(2) || followed.u.RedialAdmitted(2) {
		t.Fatalf("following its relay as the next host (%v), the person redials it still %t, or takes its admission", err, followed.u.Redialing(2))
	}
}

// TestALeavingInstanceAuthorsOnlyTheSessionItReopens: whatever the session it left
// still had going here — a fork, a lost host, a queued correction or succession
// message — ends with that session, and the instance authors the one it goes on in.
func TestALeavingInstanceAuthorsOnlyTheSessionItReopens(t *testing.T) {
	t.Parallel()
	guest := newRun(t, 2, nil, roster(2))
	guest.u.Open(network.SessionOffer{
		Host: 1, Assigned: 2, Term: network.FirstTerm, Roster: roster(2), FixedAuthority: true,
	}, 2)
	guest.u.peerLost(1)
	if !guest.u.State().Fork {
		t.Fatal("a pinned guest did not fork on losing its host; the case below proves nothing")
	}
	guest.reg.Bools.Get("network.relay_lost").Store(true) // as one cut off leaves it
	guest.c.Receive(1, []byte("a correction the left session sent"))
	guest.c.ReceiveAuthorityFrame(uint8(network.MsgAuthorityReport), 1, []byte("a report it sent"))

	err := guest.c.Leave(func() error {
		guest.u.Open(network.SessionOffer{
			Host: 2, Assigned: 2, Term: guest.u.Term() + 1, Roster: roster(2)[1:],
		}, 2)
		return nil
	})
	got := guest.u.State()
	if err != nil || got.Fork || got.Authority != 2 || got.Term != network.FirstTerm+1 || !guest.u.isAuthority() {
		t.Fatalf("after leaving (%v) the instance holds %+v; want it authoring the next term", err, got)
	}
	if guest.reg.Bools.Get("network.host_lost").Load() || guest.reg.Bools.Get("network.relay_lost").Load() || guest.reg.Bools.Get("network.fork").Load() {
		t.Fatal("the session it reopened still reports the host or the relay it lost")
	}
	guest.c.inboxMu.Lock()
	inbox := len(guest.c.inbox)
	guest.c.inboxMu.Unlock()
	guest.c.authorityMu.Lock()
	frames := len(guest.c.authorityIn)
	guest.c.authorityMu.Unlock()
	if inbox != 0 || frames != 0 {
		t.Fatalf("the left session still has %d corrections and %d succession messages queued", inbox, frames)
	}
}

// TestOnlyAReceiverSaysItsAuthorityArrivesAgain: a guest whose authority's world
// stays away past the convergence floor says so, and says the link recovered once a
// world comes; a run that takes the term, as a successor or in a fork, says no such
// thing, since nothing arrives at the world's own source.
func TestOnlyAReceiverSaysItsAuthorityArrivesAgain(t *testing.T) {
	t.Parallel()
	const recovered = "Link recovered; the authority is arriving again"
	for _, authors := range []bool{false, true} {
		guest := newRun(t, 2, nil, roster(2))
		guest.open(1, chainOf(1, 2), false)
		guest.c.installedMu.Lock()
		guest.c.haveBase = true
		guest.c.installedMu.Unlock()
		guest.world.stamp.Tick = parameter.SnapshotFloorKeyframeTicks + parameter.SnapshotFloorGraceTicks + 1
		guest.c.observeFloor()
		if !guest.reg.Bools.Get("snapshot.cadence_floor_breached").Load() {
			t.Fatalf("a guest past its floor reads no breach; it said %q", guest.world.said)
		}
		if authors {
			guest.open(2, chainOf(2), false)
		} else {
			guest.c.installedMu.Lock()
			guest.c.keyTick = guest.world.stamp.Tick
			guest.c.installedMu.Unlock()
		}
		guest.c.observeFloor()
		if said := slices.Contains(guest.world.said, recovered); said == authors {
			t.Fatalf("authoring %v, the run said %q", authors, guest.world.said)
		}
	}
}

// TestARunWhoseAuthorityIsLostSaysNothingOfItsFloor: a guest that lost its authority
// reads no floor breach and says nothing of one, the loss being said already and
// nothing able to arrive until it ends; one that had said its floor was breached says
// no recovery as the loss opens.
func TestARunWhoseAuthorityIsLostSaysNothingOfItsFloor(t *testing.T) {
	t.Parallel()
	const breach, recovered = "No authoritative world within the convergence floor; this instance is predicting alone",
		"Link recovered; the authority is arriving again"
	past := uint64(parameter.SnapshotFloorKeyframeTicks + parameter.SnapshotFloorGraceTicks + 1)
	for _, saidFirst := range []bool{false, true} {
		guest := newRun(t, 2, nil, roster(2))
		guest.open(1, chainOf(1, 2), false)
		guest.c.installedMu.Lock()
		guest.c.haveBase = true
		guest.c.installedMu.Unlock()
		if saidFirst {
			guest.world.stamp.Tick = past
			guest.c.observeFloor()
			if !slices.Contains(guest.world.said, breach) {
				t.Fatalf("a guest past its floor said %q", guest.world.said)
			}
		}
		guest.u.beginSuccession(1)
		if !guest.u.Migrating() {
			t.Fatal("the loss of its authority opened no succession")
		}
		said := len(guest.world.said)
		quiet := func(when string) {
			t.Helper()
			guest.world.stamp.Tick += past
			guest.c.observeFloor()
			if guest.reg.Bools.Get("snapshot.cadence_floor_breached").Load() ||
				slices.Contains(guest.world.said[said:], breach) || slices.Contains(guest.world.said[said:], recovered) {
				t.Fatalf("having said its floor first %t, a guest %s reads a breach or said %q", saidFirst, when, guest.world.said[said:])
			}
		}
		quiet("whose authority is lost")
		guest.u.giveUp("the test's")
		if guest.u.Migrating() || !guest.u.State().Fork {
			t.Fatalf("giving up left the succession open %t, a fork %t", guest.u.Migrating(), guest.u.State().Fork)
		}
		quiet("that forked, before a session of its own is opened")
	}
}

// TestTheWalkDialsEachCandidateInTurn: a survivor dials the first candidate from the loss
// on, the second two windows after it and one more each window, however soon its redial of
// the host ended, passing over a participant away, which has no link to serve a term from;
// one cut off dials them all.
func TestTheWalkDialsEachCandidateInTurn(t *testing.T) {
	t.Parallel()
	members := roster(5)
	members[2].Away = true
	r := newRun(t, 5, nil, members)
	r.world.redial = true
	r.u.Open(network.SessionOffer{
		Host: 1, Assigned: 5, Term: network.FirstTerm, Roster: members, Chain: chainOf(3, 2, 4, 5),
	}, 5)
	now := time.Now()
	if got, want := r.u.walkTargets(now), []link.PeerID{2, 4}; !slices.Equal(got, want) {
		t.Fatalf("cut off, dials %v; want every candidate %v", got, want)
	}
	if got, ok := r.u.successor(); !ok || got != 2 {
		t.Fatalf("successor = %d (ok=%t), want 2, first on the chain after the away participant", got, ok)
	}
	r.u.beginSuccession(1)
	if got, want := r.u.walkTargets(now.Add(time.Hour)), []link.PeerID{2}; !slices.Equal(got, want) {
		t.Fatalf("redialing, dials %v; want the first candidate %v", got, want)
	}
	r.u.RedialRefused(1)
	now = time.Now()
	for _, c := range []struct {
		at   time.Duration
		want []link.PeerID
	}{
		{0, []link.PeerID{2}},
		{parameter.NetworkSuccessionWindow, []link.PeerID{2}},
		{2 * parameter.NetworkSuccessionWindow, []link.PeerID{2, 4}},
		{5 * parameter.NetworkSuccessionWindow, []link.PeerID{2, 4}},
	} {
		if got := r.u.walkTargets(now.Add(c.at)); !slices.Equal(got, c.want) {
			t.Fatalf("%v into the walk, dials %v; want %v", c.at, got, c.want)
		}
	}
}

// TestTheWalkWaitsOnARedial: a survivor redialing its lost host begins its walk when
// the redial is refused or a window after the loss, and not when another survivor's
// notice says the host went for it too. The redial waits from its first look, which
// its dial loop may take before the survivor hears that it started.
func TestTheWalkWaitsOnARedial(t *testing.T) {
	t.Parallel()
	walking := func(r *run) bool {
		r.u.mu.Lock()
		defer r.u.mu.Unlock()
		return !r.u.walkFrom.IsZero()
	}
	lose := func() *run {
		r := session(t, 3, nil)[1]
		r.world.redial = true
		waits := false
		r.world.dialing = func(lost link.PeerID) { waits = r.u.Redialing(lost) }
		r.u.beginSuccession(1)
		if walking(r) || len(r.world.redials) != 1 || !waits {
			t.Fatalf("redials %v, walking %v, the redial waiting at its first look %v; want one redial, waited on from its start",
				r.world.redials, walking(r), waits)
		}
		return r
	}
	refused := lose()
	refused.u.RedialRefused(1)
	told := lose()
	told.u.Receive(uint8(network.MsgAuthorityReport), 3, signed(network.AuthorityReport{Term: network.FirstTerm, From: 3, Host: 1, Lost: true}))
	timed := lose()
	rewind(timed, parameter.NetworkSuccessionWindow)
	timed.u.drive()
	if !walking(refused) || walking(told) || !walking(timed) {
		t.Fatalf("walking: refused %v, told by another survivor %v, timed out %v",
			walking(refused), walking(told), walking(timed))
	}
}

// TestAPinnedSurvivorRedialsItsHostForTheAwayWindow: a session pinned to its host has
// nobody to walk to, so a survivor with a link of its own redials that host for as
// long as its place waits there, the away window, and forks only then, or as soon as
// the redial is refused.
func TestAPinnedSurvivorRedialsItsHostForTheAwayWindow(t *testing.T) {
	t.Parallel()
	lose := func() *run {
		r := session(t, 3, nil)[1]
		r.u.Pin(true)
		r.world.redial = true
		r.u.beginSuccession(1)
		return r
	}
	waiting := lose()
	rewind(waiting, parameter.NetworkSuccessionWindow)
	waiting.u.drive()
	if !waiting.u.Redialing(1) || waiting.u.State().Fork {
		t.Fatalf("a succession window after the loss: redialing %v, forked %v; want it still redialing its host",
			waiting.u.Redialing(1), waiting.u.State().Fork)
	}
	rewind(waiting, parameter.SessionAwayWindow)
	waiting.u.drive()
	if waiting.u.Redialing(1) || !waiting.u.State().Fork {
		t.Fatalf("past the away window: redialing %v, forked %v; want the fork", waiting.u.Redialing(1), waiting.u.State().Fork)
	}
	refused := lose()
	refused.u.RedialRefused(1)
	refused.u.drive()
	if !refused.u.State().Fork {
		t.Fatal("a pinned survivor whose redial was refused did not fork at once")
	}
}

// TestAWalkingSurvivorIsTakenBackThroughACandidate: a survivor whose redial ended
// rejoins through the candidates whose turn has come, and is taken back while its
// walk is open, by its host or by a candidate relaying for it; one that followed a
// record takes no such admission.
func TestAWalkingSurvivorIsTakenBackThroughACandidate(t *testing.T) {
	t.Parallel()
	r := session(t, 3, nil)[2]
	r.world.redial = true
	r.u.beginSuccession(1)
	if targets, open := r.u.Rejoins(1); open || targets != nil {
		t.Fatalf("redialing, rejoins through %v (open %t); want nobody until the walk", targets, open)
	}
	r.u.RedialRefused(1)
	if targets, open := r.u.Rejoins(1); !open || !slices.Equal(targets, []link.PeerID{2}) {
		t.Fatalf("walking, rejoins through %v (open %t); want the candidate whose turn came, 2", targets, open)
	}
	if r.u.RedialAdmitted(2) {
		t.Fatal("taken back by a host it did not lose")
	}
	if !r.u.RedialAdmitted(1) || !r.u.State().Fork {
		t.Fatal("walking, the run taken back was not left to the one in its place")
	}
	if _, open := r.u.Rejoins(1); open {
		t.Fatal("left to the run in its place, it still rejoins")
	}
	followed := session(t, 3, nil)[2]
	followed.u.beginSuccession(1)
	if err := followed.u.adopt(record(followed.u, network.FirstTerm+2, 3, 1), 0); err != nil {
		t.Fatal(err)
	}
	if followed.u.RedialAdmitted(1) {
		t.Fatal("having taken the term, the run was taken back by the host it lost")
	}
}

// TestAClosedRunWaitsOnNoRedialAndNoWalk: nothing drives a run whose correction
// loop closed, so its redial of the host it lost and its walk both end there, and
// the run's dials on either with them.
func TestAClosedRunWaitsOnNoRedialAndNoWalk(t *testing.T) {
	t.Parallel()
	lose := func() *run {
		r := session(t, 3, nil)[2]
		r.world.redial = true
		r.u.beginSuccession(1)
		return r
	}
	redialing, walking := lose(), lose()
	walking.u.RedialRefused(1)
	if _, open := walking.u.Rejoins(1); !redialing.u.Redialing(1) || !open {
		t.Fatal("neither a redial nor a walk is open to close")
	}
	redialing.c.Close()
	walking.c.Close()
	if _, open := walking.u.Rejoins(1); redialing.u.Redialing(1) || open || walking.u.RedialAdmitted(1) {
		t.Fatalf("closed, a run redials %t, walks %t; want neither, and no admission taken", redialing.u.Redialing(1), open)
	}
}

// TestTheWalkGoesDownTheList: when the first candidate went with the host, the
// second takes the term two past the lost one's once two windows have passed, the
// survivors follow it, and at the floor it keeps the first candidate's place as a
// Wraith, since nothing reported it into the group.
func TestTheWalkGoesDownTheList(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(1, 3)
	mesh.Link(1, 4)
	mesh.Peer(3, 4)
	runs := make([]*run, 4)
	for i := range runs {
		runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(4))
		runs[i].open(1, chainOf(2, 3), false)
	}
	// Every guest holds the host's keyframe, which is what a candidate authors from.
	if err := runs[0].c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	_ = mesh.Node(1).Close()
	_ = mesh.Node(2).Close()
	host, guest := runs[2], runs[3]
	survivors := runs[2:]
	for _, r := range survivors {
		r.c.QueuePeerLost(1)
	}
	deliver(survivors, 2)
	if host.u.Term() != network.FirstTerm || guest.u.Term() != network.FirstTerm {
		t.Fatal("a term was taken before the first candidate's turn had passed")
	}
	for _, r := range survivors {
		rewind(r, 2*parameter.NetworkSuccessionWindow)
	}
	deliver(survivors, 3)
	for _, r := range survivors {
		if got := r.u.State(); got.Authority != 3 || got.Term != network.FirstTerm+2 {
			t.Fatalf("participant %d holds %+v; want the second candidate's term", r.world.local, got)
		}
	}
	host.world.advance(parameter.NetworkSuccessionTicks)
	deliver(survivors, 1)
	if len(host.world.departed) != 1 || len(host.world.departed[0]) != 1 || host.world.departed[0][0].ID != 2 {
		t.Fatalf("at the floor the host kept %v as Wraiths; want the first candidate alone", host.world.departed)
	}
}

// TestASecondLossOpensAWalkBehindARelay: a relay's notice that its second host went is news
// after its report of joining that one: the one candidate left, behind that relay and told by
// it alone, takes its turn once its wait on that relay is over, and the relay follows it.
func TestASecondLossOpensAWalkBehindARelay(t *testing.T) {
	t.Parallel()
	const second, relay, last = 2, 3, 4
	mesh := network.NewMesh()
	mesh.Link(1, second)
	mesh.Link(1, relay)
	mesh.Link(relay, last)
	mesh.Peer(second, relay)
	runs := make([]*run, 4)
	for i := range runs {
		runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(4))
		runs[i].openThrough([]link.PeerID{0, 0, 0, relay}[i], 1, chainOf(second, last), false)
		runs[i].c.SetBaseline(runs[i].world.world, 0)
	}
	for i, next := range []link.PeerID{second, last} {
		_ = mesh.Node(link.PeerID(i + 1)).Close()
		survivors := runs[i+1:]
		for _, r := range survivors[:len(survivors)-1] {
			r.c.QueuePeerLost(uint32(i + 1))
		}
		deliver(survivors, 4)
		rewind(runs[last-1], parameter.NetworkSuccessionWindow)
		deliver(survivors, 4)
		for _, r := range survivors {
			if got := r.u.State(); got.Authority != next || got.Term != network.FirstTerm+network.AuthorityTerm(i+1) || got.Migrating {
				t.Fatalf("host %d gone, participant %d follows %d of term %d, walking %t; want %d",
					i+1, r.world.local, got.Authority, got.Term, got.Migrating, next)
			}
		}
	}
}

// FuzzAWalkEndsWithOneHostAGroup: however a session is linked, whichever links drop, whoever
// leaves, stands still or is out of a dial's reach, everyone still there comes to a living
// host (settled), and to none too many (check).
func FuzzAWalkEndsWithOneHostAGroup(f *testing.F) {
	const all = 0xff
	seed := func(size uint8, joined, peers []byte, listed, relays, far, refused uint8, script ...byte) {
		f.Add(size, joined, peers, listed, relays, far, refused, script)
	}
	// A relay hosts next, and the one behind it follows
	seed(3, []byte{1, 2}, nil, all, 0, 0, 0, stepGo|1)
	// The first candidate goes with the host
	seed(4, nil, nil, all, 0, 0, 0, stepGo|1, stepGo|2)
	// The next host goes too, once followed
	seed(4, nil, []byte{0o23, 0o24}, all, 0, 0, 0, stepGo|1, stepRead, stepWait|2, stepRead, stepGo|2)
	// The next host goes too, and the one candidate left is behind a relay
	seed(4, []byte{1, 1, 3}, []byte{0o23}, 1<<2|1<<4, 0, 1<<2|1<<4, 0, stepGo|1, stepRead, stepWait|2, stepRead, stepGo|2)
	// A candidate links to the next host only after that one's record went out
	seed(4, nil, nil, all, 0, 1<<2|1<<4, 0, stepGo|1)
	// Nobody reaches anybody, and one of them has no turn
	seed(3, nil, nil, 1<<2, 0, all, 0, stepGo|1)
	// A relay goes, its host living, and nobody else carries, or one does
	seed(4, []byte{1, 1, 2}, nil, all, 0, 0, 0, stepGo|2, stepWait|3)
	seed(4, []byte{1, 1, 2}, nil, all, 1<<3, 0, 0, stepGo|2)
	// A relay hosts by the time its link is back
	seed(3, []byte{1, 2}, nil, all, 0, 0, 0, stepGo|1, stepCut|0o23)
	// Cut off as its relay went, one never applied that departure, which its next host did
	seed(5, []byte{1, 1, 1, 2}, nil, all, 0, 0, 0, stepGo|2, stepRead, stepGo|1, stepRead)
	// The first candidate never applied the departure that one linked to it did
	seed(4, nil, []byte{0o24}, all, 0, 0, 1<<2|1<<3|1<<4, stepGo|1, stepRead, stepCut|0o23, stepRead, stepCut|0o24)
	// The first candidate, cut off, never applied the departure of the one ahead of it
	seed(6, []byte{1, 2}, nil, all, 0, 0b11111, 0b111100, stepGo|2, stepRead, stepGo|1, stepRead)
	// Cut off beside one that lost its host's link, the host's next candidate is dialed in its
	// walk, and so is one that carries another
	seed(5, []byte{1, 2, 1, 1}, []byte{0o35}, all, 0, 0, 0, stepCut|0o15, stepRead|5, stepGo|2, stepRead|3)
	seed(5, []byte{1, 2, 3, 1}, []byte{0o35}, all, 0, 0, 0, stepCut|0o15, stepRead|5, stepGo|2, stepRead|3, stepRead|4)
	// The first candidate waits out its redial, and the second, behind another, makes none
	seed(4, []byte{1, 1, 2}, nil, 1<<3|1<<4, 0, 0, 0, stepGo|1)
	// The first waits out its redial, and the second's is refused at once
	seed(3, nil, nil, all, 0, 0, 1<<3, stepGo|1)
	// The first is behind another, and the second's redial is refused at once
	seed(4, []byte{1, 2, 1}, nil, 1<<3|1<<4, 0, 0, 1<<4, stepGo|1)
	// The one candidate waits out its redial, and one behind it has no turn
	seed(3, []byte{1, 2}, nil, 1<<2, 0, 0, 0, stepGo|1)
	// One stands still past the floor of the host it then finds
	seed(5, nil, nil, all, 0, 1<<2|1<<3, 0, stepGo|1, stepRead|4, stepGo|2, stepWait|4)
	// The host's list without the first candidate goes round to one walking down the list
	// that has it, whom another cut off then follows
	seed(6, []byte{1, 2, 2}, nil, 1<<2|1<<4|1<<6, 0, 1<<1, 1<<6, stepCut|0o61, stepRead, stepRead, stepGo|2)
	// And to a candidate cut off, whose record one that lost the host before that list reads
	seed(6, []byte{1, 2, 3, 1}, []byte{0o54}, 1<<2|1<<4|1<<6, 0, 1<<2|1<<4|1<<5, 1<<1|1<<3|1<<4, stepCut|0o15, stepRead|5, stepGo|2, stepRead|3, stepRead|4)
	// A relay follows its host's next into a later term than the one behind it
	seed(6, []byte{1, 1, 2, 1, 2}, nil, 1<<2|1<<3|1<<6, 1<<3|1<<6, 0, 1<<2|1<<3|1<<5, stepGo|1, stepCut|0o24, stepWait|2, stepWait|5, stepRead, stepGo|2)
	// A host links its next candidate again as that one's link drops: it plays on, or its redial
	// is refused at once, and it loses that host again before any word of it
	seed(3, nil, nil, all, 0, 0, 0, stepCut|0o12)
	seed(3, nil, nil, all, 0, 0, 1<<2, stepCut|0o12, stepRead|2, stepRead|1, stepGo|1)
	// The next host does, and that one, its redial refused at once, has its word yet to come
	seed(4, []byte{1, 2, 2}, nil, all, 0, 0, 1<<2|1<<3|1<<4, stepGo|1, stepRead, stepCut|0o23, stepRead, stepCut|0o24)
	// Two cut off before the host's last list, one of them back with no turn; and one whose
	// relay went ahead of that list, the first on it
	seed(6, nil, nil, all, 0, 0, 0, stepCut|0o15, stepCut|0o12, stepRead, stepRead, stepGo|1)
	seed(5, []byte{1, 1, 2, 1}, []byte{0o45}, all, 0, 1<<4, 0, stepGo|2, stepCut|0o13, stepRead, stepRead, stepGo|1)
	// One whose turn is due by a list it takes in its walk reads the record behind that first
	seed(4, []byte{1, 1, 2}, nil, all, 0, 1<<4, 0, stepCut|0o12, stepRead, stepRead, stepGo|2, stepGo|1)
	// Its relay goes on alone as the first candidate's wait on it ends, the second's turn next
	seed(4, []byte{1, 2, 3}, nil, 1<<3|1<<4, 0, 1<<2|1<<3, 1<<2, stepCut|0o12, stepRead, stepWait|3, stepWait|1)
	// The lost host dials back one that follows its next, which hears its group still
	seed(0, []byte{6, 6, 3}, []byte{0}, 0o157, 0o220, 0o20, 0o44, 0o41, 0o67, 0o42, 0o100, 0o307, 0o15, 0o145, 0o207)
	f.Fuzz(func(t *testing.T, size uint8, joined, peers []byte, listed, relays, far, refused uint8, script []byte) {
		newParty(t, 2+(int(size)+3)%5, joined, peers[:min(len(peers), 15)], listed, relays, far, refused).play(script[:min(len(script), 24)])
	})
}

// The steps of a party's script, a byte each: a kind over two octal digits.
const (
	stepCut  = iota << 6 // 0o23: the link of participants 2 and 3 drops
	stepGo               // 0o3: participant 3 leaves
	stepWait             // 0o3: three half windows pass, nobody reading what comes
	stepRead             // 0o3: participant 3 reads it and acts on it; 0o0, everyone does
)

// party is a session a walk is run on, its participants in identity order.
type party struct {
	t     *testing.T
	runs  []*walker
	taken map[string]link.PeerID // who took each term, by the loss and the list it was taken down
	far   uint8                  // whom no dial reaches, a bit an identity
	clock time.Duration          // the session's, as everyone's waits move it
}

// walker is one participant of a party and what it has come to.
type walker struct {
	*run
	node    *dialingNode
	gone    bool
	away    [8]bool // whose departure it has applied, by identity
	lost    [8]bool // whose link a step dropped while it hosted them, their place not back, by identity
	read    int     // how many of its records were checked
	in      [256]link.Inbound
	hosted  time.Time     // when it last had a host, on the clocks its walk reads
	walking bool          // as its last round ended
	after   string        // the loss it last hosted after, and the list it walked down
	acted   time.Duration // the session's clock at its last round
	heard   time.Duration // and as it heard of the last loss
	stood   bool          // over half a window passed between two rounds of its walk
	up      *walker       // whom it sent its raw artifacts to as it last acted
	beside  int           // passes it has stood linked to a host in its own's place, or walked with a way to its own
}

// newParty opens a session of size under host 1. An octal digit names a participant: a byte
// of joined whom the next guest joined at, the host past its end, and one of peers two
// linked besides. The rest are a bit an identity: who declared a port, who carries whoever
// asks, as one joined at does, whom no dial reaches, and whose redial is refused at once,
// where another's nobody answers.
func newParty(t *testing.T, size int, joined, peers []byte, listed, relays, far, refused uint8) *party {
	t.Helper()
	p := &party{t: t, taken: make(map[string]link.PeerID), far: far}
	world, mesh := firstWorld(), network.NewMesh()
	world.World.Positions = world.World.Positions[:1] // nobody's differ
	world = seal(world)
	var ids []link.PeerID
	for id := link.PeerID(1); int(id) <= size; id++ {
		w := &walker{node: &dialingNode{MeshPort: mesh.Node(id), mesh: mesh}, hosted: time.Now()}
		w.node.far = func(to uint32) bool {
			return p.runs[to-1].gone || far>>to&1 != 0
		}
		w.run = newRun(t, uint32(id), w.node, roster(size))
		w.world.world, w.world.redial, w.world.relaying = world, true, relays>>id&1 != 0
		w.world.heard = make(map[uint32]uint64)
		w.world.behind = func() []uint32 { return p.behind(w) }
		if refused>>id&1 != 0 {
			w.world.dialing = func(lost link.PeerID) { w.u.RedialRefused(lost) }
		}
		if id > 1 {
			at := p.runs[0]
			if len(joined) != 0 {
				at, joined = p.who(joined[0]), joined[1:]
			}
			if mesh.Link(link.PeerID(at.world.local), id); at != p.runs[0] {
				w.world.path, at.world.relaying = at.world.local, true
			}
			if listed>>id&1 != 0 {
				ids = append(ids, id)
			}
		}
		p.runs = append(p.runs, w)
	}
	for _, b := range peers {
		mesh.Peer(link.PeerID(p.who(b>>3).world.local), link.PeerID(p.who(b).world.local))
	}
	for _, w := range p.runs {
		w.openThrough(link.PeerID(w.world.path), 1, chainOf(ids...), false)
		w.c.SetBaseline(world, 0) // as the world it joined by
	}
	return p
}

// who is the participant the last octal digit of b names.
func (p *party) who(b byte) *walker { return p.runs[(int(b&7)+len(p.runs)-1)%len(p.runs)] }

// play runs a script and then has time alone pass, a walk's pass at once and rounds enough
// in each for a notice, its answer and what that moves, until everyone is settled.
func (p *party) play(script []byte) {
	p.round(p.runs...)
	for _, step := range script {
		switch a, b := p.who(step>>3), p.who(step); {
		case step < stepGo:
			if linked := a.node.Connected(b.world.local); linked && p.host(b) == a {
				a.lost[b.world.local] = true
			} else if linked && p.host(a) == b {
				b.lost[a.world.local] = true
			}
			a.node.Disconnect(b.world.local)
		case step < stepWait:
			p.leave(b)
		case step < stepRead:
			p.wait(time.Duration(step&7)*parameter.NetworkSuccessionWindow/2, p.runs...)
		case step&7 != 0:
			p.round(b)
		default:
			p.round(p.runs...)
		}
	}
	n := time.Duration(len(p.runs))
	walks := n * (n + 2) // as many windows as a line takes, each cut off as the one ahead gives up
	for passes := time.Duration(0); passes == 0 || !p.settled(); passes++ {
		if passes*parameter.NetworkRejoinPassInterval > walks*parameter.NetworkSuccessionWindow {
			p.t.Fatalf("a survivor has not settled after %d passes:%s", passes, p)
		}
		p.wait(parameter.NetworkRejoinPassInterval, p.runs...)
		for range 3 {
			p.round(p.runs...)
		}
		for _, w := range p.runs {
			if w.beside++; !slices.ContainsFunc(w.node.Peers(), func(id uint32) bool { return p.runs[id-1].replaces(w) }) &&
				!(w.walking && p.reaches(w)) {
				w.beside = 0
			}
		}
	}
}

// wait has d pass for each of who: every clock a walk reads, and its play where it plays.
func (p *party) wait(d time.Duration, who ...*walker) {
	if len(who) == len(p.runs) {
		p.clock += d
	}
	for _, w := range who {
		w.hosted = w.hosted.Add(-d)
		if rewind(w.run, d); !w.gone && !w.world.frozen {
			w.world.advance(uint64(d / parameter.GameUpdateInterval))
		}
		for _, by := range p.runs { // whom a host retires for silence is another test's
			if w.u.isAuthority() {
				w.world.heard[by.world.local]++
			} else if by.id() == w.u.Holder() && !by.world.frozen && p.hears(w) {
				w.world.hears(by.world.local, by.world.Position().Tick)
			}
		}
	}
}

// round has each of who play a tick and act on what came for it before any of them did, a
// frame at a time, and then everyone do what a run does beside its succession (keep).
func (p *party) round(who ...*walker) {
	p.wait(parameter.GameUpdateInterval, who...)
	came := make(map[*walker]int, len(who))
	for _, w := range who {
		came[w] = w.node.Drain(w.in[:])
	}
	for _, w := range who {
		if w.gone {
			continue
		}
		w.stood = w.stood || w.walking && p.clock-w.acted > parameter.NetworkSuccessionWindow/2
		w.acted = p.clock
		if w.u.isAuthority() && !w.world.frozen {
			if err := w.c.PublishDue(); err != nil {
				p.t.Fatal(err)
			}
		}
		for _, m := range w.in[:came[w]] {
			if m.Kind == link.InboundDisconnect {
				w.c.QueuePeerLost(uint32(m.Peer))
				w.beside = 0 // maybe with what it was told on that link
			} else if m.Msg != nil {
				route(w.run, m)
			}
			w.c.Apply()
		}
		w.c.Apply()
		waitDials(p.t, w.run, w.node, 0)
		p.crossLost(w)
		p.check(w)
		w.up = p.up(w)
	}
	for _, w := range p.runs {
		if !w.gone {
			p.keep(w)
		}
	}
}

// crossLost has w cross the departure of each guest whose link it saw go, once its loop has
// dialed its next candidate back, whose link lands past that departure, which would close it.
func (p *party) crossLost(w *walker) {
	for _, by := range p.runs {
		if id := by.world.local; w.lost[id] && !w.away[id] && !w.world.frozen {
			w.world.CrossDepartures([]network.RosterEntry{{ID: by.id()}})
			w.u.ForgetReachable(by.id())
			w.away[id] = true
		}
	}
}

// keep is what a run does beside its succession: it lets go of a way up whose epochs name a
// later term than its own (NetworkSystem.otherAuthority); cut off, it takes a neighbor that
// carries it to a host which commits its epochs, but none it let go; its epochs on a link of
// its own give back the place that one's loss cost; and on a way up it plays in step with its
// host and applies the departures that one crossed, each closing a link.
func (p *party) keep(w *walker) {
	if by := p.up(w); by != nil && by.u.Term() > w.u.Term() {
		if h := p.host(by); h != nil && !h.world.frozen {
			w.world.LetGo(by.world.local)
		}
	}
	for _, id := range w.node.Peers() {
		by := p.runs[id-1]
		if w.u.Migrating() || w.world.Reaches() || slices.Contains(w.world.letGo, id) {
			continue
		}
		if h := p.host(by); h != nil && !h.away[w.world.local] && (h == by || by.world.Carries(w.world.local)) {
			w.world.path = id
		}
	}
	if h := p.runs[w.u.Holder()-1]; h.lost[w.world.local] && h.away[w.world.local] && p.up(w) == h && !w.world.frozen {
		h.world.CrossReturn(w.id(), false)
		h.u.RestoreReachable(w.id())
		h.lost[w.world.local], h.away[w.world.local] = false, false
	}
	if h := p.host(w); h != nil && h != w {
		w.world.setWorld(h.world.world)
		w.world.roster, w.world.frozen = h.world.WorldRoster(), h.world.frozen
	}
	for _, e := range w.world.roster {
		if e.Away && !w.away[e.ID] && uint32(e.ID) != w.world.local {
			w.u.ForgetReachable(e.ID)
			w.node.Disconnect(uint32(e.ID))
		}
		w.away[e.ID] = e.Away
	}
}

// check holds what w's last round came to against what a walk promises: down one list a
// term has one host, which left each above it a window past the first's redial, and a loss
// one host (rivals); whoever gives a walk up is not on its list, whose turns have all passed,
// nor has anyone behind it with none open; and nobody hosts, or goes on alone, with a way to
// its own host or beside one in its place.
func (p *party) check(w *walker) {
	hosts, news, walked := false, w.world.handoffs[w.read:], time.Since(w.hosted)
	if !w.walking && (w.u.Migrating() || len(news) != 0) {
		w.heard, w.stood = p.clock, false
	}
	alone := w.world.forked != 0
	for _, h := range news {
		list := network.SuccessionCandidates(h.rec.Roster, h.rec.Predecessor, h.rec.Chain)
		at := slices.Index(list, h.rec.Authority)
		loss := fmt.Sprintf("participant %d of term %d, down %v", h.rec.Predecessor, h.rec.Term-network.AuthorityTerm(at+1), list)
		took := fmt.Sprintf("term %d after %s", h.rec.Term, loss)
		if by, ok := p.taken[took]; ok && by != h.rec.Authority {
			p.t.Fatalf("participants %d and %d both took %s:%s", by, h.rec.Authority, took, p)
		}
		p.taken[took], hosts = h.rec.Authority, h.mine
		if hosts && at > 0 && walked < time.Duration(at+1)*parameter.NetworkSuccessionWindow {
			p.t.Fatalf("participant %d took %s, having walked %v:%s", w.world.local, took, walked, p)
		} else if hosts {
			w.after = loss
			for _, by := range p.runs {
				if p.rivals(w, by, list) {
					p.t.Fatalf("participants %d and %d both host after %s:%s", by.world.local, w.world.local, loss, p)
				}
			}
			w.world.CrossDepartures([]network.RosterEntry{{ID: h.rec.Predecessor}})
		}
	}
	if (hosts || alone) && w.beside > 2 {
		p.t.Fatalf("participant %d hosts %t, or went on alone %t, beside its own host or one in its place:%s", w.world.local, hosts, alone, p)
	}
	if list := w.list(); alone && w.walking {
		for _, by := range p.runs {
			if !by.gone && !by.u.isAuthority() && by.up == w && p.up(by) == w && !by.u.Migrating() && by.u.Term() == w.u.Term() && by.acted > w.heard {
				p.t.Fatalf("participant %d gave up its walk with none open at %d, behind it:%s", w.world.local, by.world.local, p)
			}
		}
		if turns := time.Duration(len(list) + 1); slices.Contains(list, link.PeerID(w.world.local)) ||
			len(list) != 0 && walked < turns*parameter.NetworkSuccessionWindow {
			p.t.Fatalf("participant %d gave up its walk down %v after %v:%s", w.world.local, list, walked, p)
		}
	}
	if w.read += len(news); len(news) != 0 {
		w.beside = 0
	}
	if alone {
		p.leave(w) // for a session of its own
	}
	if w.walking = w.u.Migrating(); !w.walking {
		w.hosted = time.Now()
	}
}

// rivals reports a and b both hosting after one loss, walked down one list, that they heard of
// at one moment and stood still through none of, the lower with a way to reach the upper.
func (p *party) rivals(a, b *walker, list []link.PeerID) bool {
	if a == b || b.gone || !b.u.isAuthority() || a.after != b.after || a.stood || b.stood ||
		(a.heard-b.heard).Abs() > parameter.NetworkSuccessionWindow/2 {
		return false
	}
	upper := list[slices.IndexFunc(list, func(id link.PeerID) bool { return id == a.id() || id == b.id() })]
	return p.far>>upper&1 == 0 || a.node.Connected(b.world.local)
}

// id is w's identity.
func (w *walker) id() link.PeerID { return link.PeerID(w.world.local) }

// list is the one w walks down, or would, were its host to go.
func (w *walker) list() []link.PeerID {
	return network.SuccessionCandidates(w.world.WorldRoster(), w.u.Holder(), w.u.Chain())
}

// settled reports that everyone still there has a living host that plays, itself or one its
// way up ends at, and reads that one's list.
func (p *party) settled() bool {
	return !slices.ContainsFunc(p.runs, func(w *walker) bool {
		h := p.host(w)
		return !w.gone && (h == nil || h.world.frozen || !slices.Equal(h.list(), w.list()))
	})
}

// host is the one w's way up ends at, each on it following that one under one term, or nil.
func (p *party) host(w *walker) *walker {
	by := w
	for range p.runs {
		if by == nil || by.gone || by.u.Migrating() || by.u.Holder() != w.u.Holder() || by.u.Term() != w.u.Term() {
			return nil
		}
		if by.u.isAuthority() {
			return by
		}
		by = p.up(by)
	}
	return nil // relays in a ring
}

// hears reports a link of w's that leads to its host, living: its own, or its relay's.
func (p *party) hears(w *walker) bool {
	by := p.up(w)
	return by != nil && p.host(by) == p.runs[w.u.Holder()-1]
}

// reaches reports a host w hears that holds its place, as one that saw its link go does not.
func (p *party) reaches(w *walker) bool {
	return p.hears(w) && !p.runs[w.u.Holder()-1].lost[w.world.local]
}

// up is whom w sends its raw artifacts to: its host where linked, else the relay it follows.
func (p *party) up(w *walker) *walker {
	for _, id := range []uint32{uint32(w.u.Holder()), w.world.path} {
		if w.node.Connected(id) {
			return p.runs[id-1]
		}
	}
	return nil
}

// behind lists who sends w its raw artifacts, which nobody walking does, and at a host every
// link (NetworkSystem.Downstream).
func (p *party) behind(w *walker) []uint32 {
	if w.u.isAuthority() {
		return w.node.Peers()
	}
	return slices.DeleteFunc(w.node.Peers(), func(id uint32) bool { return p.up(p.runs[id-1]) != w || p.runs[id-1].u.Migrating() })
}

// replaces reports w hosting in the place of the host that of follows, or lost, where the list
// of holds names w: one crossed out there, or back with no turn, is refused.
func (w *walker) replaces(of *walker) bool {
	host, term, list := of.u.Holder(), of.u.Term(), of.list()
	w.u.mu.Lock()
	defer w.u.mu.Unlock()
	return w.u.holder == w.u.local && w.u.record.Predecessor == host && w.u.reportsFor == term && slices.Contains(list, w.u.local)
}

// leave takes w out, its departure crossed by a host it leaves behind. A link that drops
// alone costs nobody its place: that, and a key's return to it, is the membership's.
func (p *party) leave(w *walker) {
	if h := p.host(w); h != nil && h != w {
		h.world.CrossDepartures([]network.RosterEntry{{ID: link.PeerID(w.world.local)}})
	}
	w.gone = true
	_ = w.node.Close()
}

// String is where everyone stands, a line each.
func (p *party) String() (out string) {
	for _, w := range p.runs {
		out += fmt.Sprintf("\n\tparticipant %d: gone %t, %s, linked to %v, a way up %t, frozen %t, chain %v",
			w.world.local, w.gone, w.u.Summary(), w.node.Peers(), w.world.Reaches(), w.world.frozen, w.u.Chain())
	}
	return out
}

// TestACandidateWhosePlayerTurnedTakingOverOffPassesItsTurn: a candidate whose
// player no longer lets the session move to it takes no term at its turn, and
// follows the next one down the list once that one's turn comes.
func TestACandidateWhosePlayerTurnedTakingOverOffPassesItsTurn(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(1, 3)
	mesh.Peer(2, 3)
	runs := make([]*run, 3)
	for i := range runs {
		runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(3))
		runs[i].open(1, chainOf(2, 3), false)
	}
	if err := runs[0].c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	_ = mesh.Node(1).Close()
	first, second := runs[1], runs[2]
	first.world.declines = true
	survivors := runs[1:]
	for _, r := range survivors {
		r.c.QueuePeerLost(1)
	}
	deliver(survivors, 3)
	if first.u.Term() != network.FirstTerm || second.u.Term() != network.FirstTerm {
		t.Fatal("a term was taken in the turn of a candidate that passes it")
	}
	for _, r := range survivors {
		rewind(r, 2*parameter.NetworkSuccessionWindow)
	}
	deliver(survivors, 3)
	for _, r := range survivors {
		if got := r.u.State(); got.Authority != 3 || got.Term != network.FirstTerm+2 {
			t.Fatalf("participant %d holds %+v; want the second candidate's term", r.world.local, got)
		}
	}
}

// TestALateSurvivorIsTakenBack: a survivor whose membership report reaches the host after
// the floor, on the link of another it follows it through, is given its place back as a
// key's return gives one, and with it its entry in the chain, which went at everyone as
// its departure applied: at the next loss the group reads one list. The same report
// again, or one from a participant the floor kept, changes nothing.
func TestALateSurvivorIsTakenBack(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(1, 3)
	mesh.Link(1, 4)
	mesh.Peer(2, 3)
	chain := chainOf(2, 4, 3).WithDoor(4, "10.0.0.4:7001")
	runs := make([]*run, 4)
	for i := range runs {
		runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(4))
		runs[i].open(1, chain, false)
	}
	if err := runs[0].c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	_ = mesh.Node(1).Close()
	host, near := runs[1], runs[2]
	group := []*run{host, near} // the far survivor reaches nobody until its report does
	for _, r := range group {
		r.c.QueuePeerLost(1)
	}
	deliver(group, 3)
	if got := host.u.State(); got.Authority != 2 || got.Term != network.FirstTerm+1 {
		t.Fatalf("the first candidate holds %+v; want its own term", got)
	}
	host.world.advance(parameter.NetworkSuccessionTicks)
	deliver(group, 1)
	if len(host.world.departed) != 1 || len(host.world.departed[0]) != 1 || host.world.departed[0][0].ID != 4 {
		t.Fatalf("at the floor the host kept %v as Wraiths; want the far survivor alone", host.world.departed)
	}
	for _, r := range group {
		r.u.ForgetReachable(4) // as its departure applies
	}

	host.u.onReport(3, signed(network.AuthorityReport{Term: network.FirstTerm, From: 4, Host: 1, Lost: true, Via: 3}))
	if len(host.world.returned) != 0 {
		t.Fatalf("a notice of the loss, its sender in no term yet, gave back %v", host.world.returned)
	}
	late := signed(network.AuthorityReport{Term: network.FirstTerm + 1, From: 4, Host: 2, Via: 3})
	host.u.onReport(3, late)
	if len(host.world.returned) != 1 || len(host.world.returned[0]) != 1 || host.world.returned[0][0].ID != 4 {
		t.Fatalf("the late report gave back %v; want the far survivor's place", host.world.returned)
	}
	near.world.roster = host.world.WorldRoster() // as its return applies
	deliver(group, 1)
	for _, r := range group {
		list := network.SuccessionCandidates(r.world.WorldRoster(), r.u.Holder(), r.u.Chain())
		if door, _ := r.u.Chain().Door(4); !slices.Equal(list, []link.PeerID{3, 4}) || door != "10.0.0.4:7001" {
			t.Errorf("the far survivor back, participant %d would walk down %v with its door at %q; want 3, then 4 with the door it had",
				r.world.local, list, door)
		}
	}
	clear(host.u.reports) // each read as new
	host.u.onReport(3, late)
	host.u.onReport(3, signed(network.AuthorityReport{Term: network.FirstTerm + 1, From: 3, Host: 2}))
	if len(host.world.returned) != 1 {
		t.Fatalf("reports that give nothing back gave back %v", host.world.returned[1:])
	}

	// Its relay's link gone while the report was queued, nobody would drive the place
	host.world.CrossDepartures([]network.RosterEntry{{ID: 4}})
	clear(host.u.reports)
	mesh.Node(3).Disconnect(2)
	if host.u.onReport(3, late); len(host.world.returned) != 1 {
		t.Fatalf("a report off a link gone since gave back %v", host.world.returned[1:])
	}
}

// TestASurvivorRepeatsItsNoticeWhileItWalks: a survivor whose notice was lost on
// the wire, and that missed its host's record the same way, is answered on the
// notice it sends again each pass of its walk, rather than walking on to a fork
// beside a host it is linked to.
func TestASurvivorRepeatsItsNoticeWhileItWalks(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(1, 3)
	mesh.Peer(2, 3)
	runs := make([]*run, 3)
	for i := range runs {
		runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(3))
		runs[i].open(1, chainOf(2, 3), false)
	}
	if err := runs[0].c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	_ = mesh.Node(1).Close()
	host, guest := runs[1], runs[2]
	survivors := runs[1:]
	// Every frame the survivors exchange as the loss lands is lost: the guest's
	// notice and the host's record alike.
	for _, r := range survivors {
		r.world.port.(*link.MeshPort).SetShape(link.LinkShape{LossEvery: 1})
		r.c.QueuePeerLost(1)
	}
	deliver(survivors, 3)
	if host.u.Holder() != 2 || guest.u.Holder() != 1 {
		t.Fatalf("after the loss the host follows %d and the guest %d; want the host authoring alone",
			host.u.Holder(), guest.u.Holder())
	}
	for _, r := range survivors {
		r.world.port.(*link.MeshPort).SetShape(link.LinkShape{})
	}
	guest.r.mu.Lock()
	guest.r.nextPass = time.Now().Add(time.Hour)
	guest.r.mu.Unlock()
	deliver(survivors, 2)
	if guest.u.Holder() != 1 {
		t.Fatal("the guest followed with no pass of its walk, so something besides the notice carried the record")
	}
	guest.r.mu.Lock()
	guest.r.nextPass = time.Time{}
	guest.r.mu.Unlock()
	deliver(survivors, 3)
	if got := guest.u.State(); got.Authority != 2 || got.Term != network.FirstTerm+1 {
		t.Fatalf("the guest holds %+v; want the host's term, answered on the notice sent again", got)
	}
}

// TestASurvivorCarriesOnlyWhomItRelaysFor: one that follows the new host answers a
// walking survivor's notice with the host's record only once it carries that
// survivor, which then follows the host through it and is counted in.
func TestASurvivorCarriesOnlyWhomItRelaysFor(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(1, 3)
	mesh.Link(1, 4)
	mesh.Peer(2, 3)
	mesh.Peer(3, 4)
	runs := make([]*run, 4)
	for i := range runs {
		runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(4))
		runs[i].open(1, chainOf(2, 3), false)
	}
	if err := runs[0].c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	_ = mesh.Node(1).Close()
	host, relay, far := runs[1], runs[2], runs[3]
	survivors := runs[1:]
	for _, r := range survivors {
		r.c.QueuePeerLost(1)
	}
	deliver(survivors, 4)
	if got := relay.u.State(); got.Authority != 2 || got.Term != network.FirstTerm+1 {
		t.Fatalf("the relay holds %+v; want the first candidate's term", got)
	}
	if !far.u.Migrating() {
		t.Fatal("a survivor followed the host through a participant that does not relay")
	}

	relay.world.relaying = true
	far.u.sendReport() // as on a link it opens
	deliver(survivors, 4)
	got := far.u.State()
	if got.Authority != 2 || len(far.world.handoffs) != 1 || far.world.handoffs[0].via != 3 {
		t.Fatalf("the far survivor holds %+v after %v; want the host, followed through participant 3", got, far.world.handoffs)
	}
	if !slices.Equal(relay.world.carried, []uint32{4}) {
		t.Fatalf("the relay marked %v behind it; want participant 4", relay.world.carried)
	}
	host.u.mu.Lock()
	in := host.u.joinedLocked(4)
	host.u.mu.Unlock()
	if !in {
		t.Fatal("the host did not count the carried survivor in its group")
	}
}

// TestAReportNamesWhoCarriesItsSender: a survivor's word that it follows its host through
// a relay names the link its artifacts come on, at the host and at each relay it passes,
// whichever link brought it: that relay's own, or two relays deep the one that relay said
// it is carried on.
func TestAReportNamesWhoCarriesItsSender(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	runs := make([]*run, 6)
	for i := range runs {
		if i > 0 {
			mesh.Link(1, link.PeerID(i+1))
		}
		if i > 1 {
			mesh.Peer(link.PeerID(i), link.PeerID(i+1))
		}
		runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(6))
		runs[i].open(1, chainOf(2, 3), false)
		runs[i].world.relaying = i == 2 || i == 3
	}
	mesh.Peer(2, 6) // which relays for nobody, and brings participant 5's report first
	if err := runs[0].c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	_ = mesh.Node(1).Close()
	for _, r := range runs[1:] {
		r.c.QueuePeerLost(1)
	}
	deliver(runs[1:], 8)
	for i, want := range []map[uint32]uint32{1: {4: 3, 5: 3}, 2: {5: 4}} {
		if got := runs[i].world.carriedOn; want != nil && !maps.Equal(got, want) {
			t.Errorf("participant %d has survivors carried on %v, want %v", i+1, got, want)
		}
	}
}

// TestAReportMarksItsSenderBehindOnlyWhoCarriesIt: a survivor's word that it follows its
// host through this instance puts it behind this one, for the host's artifacts to flow on
// down to it, only where this one follows that host and carries it, as it does one that
// joined through it.
func TestAReportMarksItsSenderBehindOnlyWhoCarriesIt(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}}) // 3 joined through 2 as well
	for _, c := range []struct {
		via, from, host link.PeerID
		want            []uint32
	}{{2, 3, 4, nil}, {2, 3, 1, []uint32{3}}, {3, 2, 1, nil}} {
		r := runs[c.via-1]
		r.u.Receive(uint8(network.MsgAuthorityReport), uint32(c.from),
			signed(network.AuthorityReport{Term: network.FirstTerm, From: c.from, Host: c.host, Via: c.via}))
		if !slices.Equal(r.world.carried, c.want) {
			t.Errorf("on participant %d's word that it goes through it, participant %d marked %v behind it; want %v", c.from, c.via, r.world.carried, c.want)
		}
	}
}

// TestAReportIsKeptOnlyOfTheAuthorityFollowedOrLost: a participant keeps another's notice of
// the authority it walks for, or of the one lost before the one it follows, and its report of
// joining that one, each once; one that names any other term or host leaves nothing.
func TestAReportIsKeptOnlyOfTheAuthorityFollowedOrLost(t *testing.T) {
	t.Parallel()
	const sender, next, term = 4, 3, network.FirstTerm + 2
	walking, following := session(t, sender, nil)[1], session(t, sender, nil)[1]
	walking.u.beginSuccession(1)
	if err := following.u.adopt(record(following.u, term, next, 1), 0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		when string
		r    *run
		want []reportKey
	}{
		{"walking", walking, []reportKey{{sender, network.FirstTerm, 1, true}}},
		{"following the next host", following, []reportKey{{sender, network.FirstTerm, 1, true}, {sender, term, next, false}}},
	} {
		for i := range 2 * 12 * 6 {
			rep := network.AuthorityReport{From: sender, Lost: i%2 == 0, Term: network.AuthorityTerm(i / 2 % 12), Host: link.PeerID(i / 24)}
			c.r.u.Receive(uint8(network.MsgAuthorityReport), sender, signed(rep))
		}
		var kept []reportKey
		c.r.u.mu.Lock()
		for k := range c.r.u.reports {
			if k.from == sender {
				kept = append(kept, k)
			}
		}
		c.r.u.mu.Unlock()
		slices.SortFunc(kept, func(a, b reportKey) int { return cmp.Compare(a.term, b.term) })
		if !slices.Equal(kept, c.want) {
			t.Errorf("%s, a participant keeps another's reports %v; want %v", c.when, kept, c.want)
		}
	}
}

// TestALateSurvivorIsAnsweredWhileTheNextHostIsFollowed: a survivor tells one it carries,
// walking still for the host before, of the host it follows, and so after a loss of that one
// its own word ended; one that goes on alone hands out no record.
func TestALateSurvivorIsAnsweredWhileTheNextHostIsFollowed(t *testing.T) {
	t.Parallel()
	const next, late = 4, 5
	r, mesh := follower(t, false)
	r.world.heard = make(map[uint32]uint64)
	rec := record(r.u, network.FirstTerm+1, next, 1)
	rec.Chain = chainOf(next, 2) // whose turn it waits for, its host lost
	if err := r.u.adopt(rec, 0); err != nil {
		t.Fatal(err)
	}
	notice := signed(network.AuthorityReport{Term: network.FirstTerm, From: late, Host: 1, Lost: true})
	for _, c := range []struct {
		when  string
		after func()
		want  bool
	}{
		{"following it", func() {}, true},
		{"having lost it and heard it again", func() {
			mesh.Node(3).Disconnect(next)
			r.u.beginSuccession(next)
			mesh.Peer(next, 3)
			r.world.hears(next, r.world.Position().Tick+1)
			if r.u.drive(); r.u.awaitsNone() || r.u.Holder() != next {
				t.Fatalf("a survivor whose host is back walks or forked %t and follows %d; want it on that one", r.u.awaitsNone(), r.u.Holder())
			}
		}, true},
		{"gone on alone", func() { r.u.giveUp("") }, false},
	} {
		c.after()
		in := make([]link.Inbound, 32)
		mesh.Node(late).Drain(in)
		r.u.Receive(uint8(network.MsgAuthorityReport), late, notice)
		in = in[:mesh.Node(late).Drain(in)]
		if told := slices.ContainsFunc(in, func(m link.Inbound) bool { return m.Msg != nil && m.Msg.Type == network.MsgAuthorityHandoff }); told != c.want {
			t.Errorf("%s, a survivor answers one late with its record %t, want %t", c.when, told, c.want)
		}
	}
}

// dialingNode is a mesh node that opens links as a socket port does: a dial names
// a participant, which the node links to, or refuses while down, as a connect that
// does not go through, or with the refusal its far end answers. Each is recorded as
// whom it named and where, "2 at mesh:2" of participant 2 at the address mesh:2.
type dialingNode struct {
	*link.MeshPort
	mesh *link.Mesh

	mu      sync.Mutex
	down    bool
	far     func(peerID uint32) bool // whom no connect reaches, nil for nobody
	refusal error
	dialed  []string
}

func (d *dialingNode) DialPeer(peerID uint32, addr string) error {
	d.mu.Lock()
	d.dialed = append(d.dialed, fmt.Sprintf("%d at %s", peerID, addr))
	down, refusal := d.down || d.far != nil && d.far(peerID), d.refusal
	d.mu.Unlock()
	if refusal != nil {
		return refusal
	}
	if down {
		return errors.New("no route")
	}
	d.mesh.Peer(link.PeerID(d.ParticipantID()), link.PeerID(peerID))
	return nil
}

func (d *dialingNode) dials() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.dialed)
}

func (d *dialingNode) setDown(down bool) {
	d.mu.Lock()
	d.down = down
	d.mu.Unlock()
}

func (d *dialingNode) refuse(err error) {
	d.mu.Lock()
	d.refusal = err
	d.mu.Unlock()
}

// waitDials waits for the n-th dial, which runs off the loop that decided on it, and
// for every dial in flight to end, so the next decision is not held back by one. It
// returns the dials made: the log is read only once no dial is writing it.
func waitDials(t *testing.T, r *run, d *dialingNode, n int) []string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Microsecond) {
		r.r.mu.Lock()
		inFlight := len(r.r.dialing)
		r.r.mu.Unlock()
		dialed := d.dials()
		if len(dialed) >= n && inFlight == 0 {
			return dialed
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d dials and %d in flight, want %d and none", len(dialed), inFlight, n)
		}
	}
}

// dueAfter reports a next dial due want after one decided between from and to: the
// drives bound the decision, where a wait read from now shrinks by any stall since.
func dueAfter(next, from, to time.Time, want time.Duration) bool {
	return !next.Before(from.Add(want)) && !next.After(to.Add(want))
}

// followThroughRelay builds the four-participant session of
// TestASurvivorCarriesOnlyWhomItRelaysFor with a far survivor that can dial but
// whose walk's dial of the first candidate does not go through, and runs the
// succession until it follows that candidate, now hosting, through participant 3.
func followThroughRelay(t *testing.T) (*run, *dialingNode) {
	t.Helper()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(1, 3)
	mesh.Link(1, 4)
	mesh.Peer(2, 3)
	mesh.Peer(3, 4)
	far := &dialingNode{MeshPort: mesh.Node(4), mesh: mesh, down: true}
	chain := network.SuccessionChain{{ID: 2, Addr: "mesh:2"}, {ID: 3, Addr: "mesh:3"}}
	runs := make([]*run, 4)
	for i := range runs {
		var port engine.NetworkPort = mesh.Node(link.PeerID(i + 1))
		if i == 3 {
			port = far
		}
		runs[i] = newRun(t, uint32(i+1), port, roster(4))
		runs[i].open(1, chain, false)
	}
	if err := runs[0].c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	_ = mesh.Node(1).Close()
	survivors := runs[1:]
	for _, r := range survivors {
		r.c.QueuePeerLost(1)
	}
	deliver(survivors, 4)
	if dialed := waitDials(t, runs[3], far, 0); !runs[3].u.Migrating() || slices.ContainsFunc(dialed, func(d string) bool { return d != "2 at mesh:2" }) {
		t.Fatalf("the far survivor dialed %v and migrating is %t; want the first candidate alone, refused, and a walk", dialed, runs[3].u.Migrating())
	}
	runs[2].world.relaying = true
	runs[3].u.sendReport()
	deliver(survivors, 4)
	if got := runs[3].u.State(); got.Authority != 2 || len(runs[3].world.handoffs) != 1 || runs[3].world.handoffs[0].via != 3 {
		t.Fatalf("the far survivor holds %+v after %v; want the host, followed through participant 3", got, runs[3].world.handoffs)
	}
	// The dials so far went to the successor, kept linked before the loss, and to
	// the host as it was adopted; the criteria count from here.
	waitDials(t, runs[3], far, 0)
	runs[3].r.mu.Lock()
	runs[3].r.hostFor = 0
	runs[3].r.mu.Unlock()
	return runs[3], far
}

// TestAFollowerThroughARelayDialsItsHost: a survivor that follows the host through
// a participant relaying for it dials the host at its chain address and, linked,
// holds that link as its own; a host it cannot reach is dialed a bounded number
// of times, each after a longer wait, and followed as it was.
func TestAFollowerThroughARelayDialsItsHost(t *testing.T) {
	t.Parallel()
	t.Run("reaches it", func(t *testing.T) {
		t.Parallel()
		far, node := followThroughRelay(t)
		base := len(node.dials())
		node.setDown(false)
		far.u.drive()
		if dialed := waitDials(t, far, node, base+1); !node.Connected(2) || dialed[base] != "2 at mesh:2" {
			t.Fatalf("dialed %v and linked to the host is %t; want the host's chain address, linked", dialed[base:], node.Connected(2))
		}
		far.u.drive()
		far.u.mu.Lock()
		direct := far.u.direct
		far.u.mu.Unlock()
		if _, following := far.u.followed(); !direct || following {
			t.Fatalf("linked to its host, direct is %t and following %t; want its own link", direct, following)
		}
		far.u.drive()
		if n := len(waitDials(t, far, node, base+1)); n != base+1 {
			t.Fatalf("%d dials once linked, want the one that linked it", n-base)
		}
	})
	t.Run("gives up on one it cannot reach", func(t *testing.T) {
		t.Parallel()
		far, node := followThroughRelay(t)
		base := len(node.dials())
		for i := 1; i <= parameter.NetworkHostDialAttempts; i++ {
			from := time.Now()
			far.u.drive()
			far.u.drive() // paced: the second drive inside the wait dials nothing
			to := time.Now()
			waitDials(t, far, node, base+i)
			far.r.mu.Lock()
			next := far.r.nextHost
			far.r.nextHost = time.Time{} // as the wait passing
			far.r.mu.Unlock()
			if want := parameter.NetworkRejoinPassInterval << (i - 1); !dueAfter(next, from, to, want) {
				t.Fatalf("dial %d waits %v to %v before the next, want %v", i, next.Sub(to), next.Sub(from), want)
			}
		}
		far.u.drive()
		if n := len(waitDials(t, far, node, base+parameter.NetworkHostDialAttempts)) - base; n != parameter.NetworkHostDialAttempts {
			t.Fatalf("%d dials of the host, want %d and then none", n, parameter.NetworkHostDialAttempts)
		}
		if _, following := far.u.followed(); !following {
			t.Fatal("past the bound the survivor stopped following the host it has")
		}
	})
}

// TestABotDialsNobody: a bot shares its holder's fate, so it opens no link of its
// own to the host it follows through its holder, nor while its world holds no entry
// for it yet, which the host's roster may already hold.
func TestABotDialsNobody(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(2, 3)
	mesh.Link(3, 4)
	node := &dialingNode{MeshPort: mesh.Node(4), mesh: mesh}
	bot := newRun(t, 4, node, roster(3))
	bot.world.seated = true
	bot.u.Open(network.SessionOffer{Host: 2, Assigned: 4, Relay: 3, Term: network.FirstTerm,
		Chain: network.SuccessionChain{{ID: 2, Addr: "mesh:2"}, {ID: 3, Addr: "mesh:3"}}}, 4)
	bot.u.drive()
	if dialed := waitDials(t, bot, node, 0); len(dialed) != 0 {
		t.Fatalf("the bot dialed %v; want nobody", dialed)
	}
}

// TestAPinnedSessionDialsNobodyItsChainNames: nobody takes a session pinned to its host
// over, so whatever its chain names is dialed by nobody: the host followed through a
// relay, the first candidate, the walk's and a cut-off participant's, and those a run
// rejoins its host through, each dialed where the session migrates. The notice of a lost
// host goes again all the same.
func TestAPinnedSessionDialsNobodyItsChainNames(t *testing.T) {
	t.Parallel()
	for _, pinned := range []bool{false, true} {
		mesh := network.NewMesh()
		mesh.Link(1, 2)
		mesh.Link(2, 4)
		node := &dialingNode{MeshPort: mesh.Node(4), mesh: mesh, down: true}
		r := newRun(t, 4, node, roster(4))
		r.u.Open(network.SessionOffer{Host: 1, Assigned: 4, Relay: 2, Term: network.FirstTerm, Roster: roster(4),
			Chain: network.SuccessionChain{{ID: 1, Addr: "mesh:1"}, {ID: 3, Addr: "mesh:3"}}, FixedAuthority: pinned}, 4)
		for _, pass := range []struct {
			when string
			set  func()
			want []string
		}{
			{"following its host through a relay", func() {}, []string{"1 at mesh:1", "3 at mesh:3"}},
			{"cut off", func() { r.world.cut = true }, []string{"3 at mesh:3"}},
			{"its host lost", func() { r.world.cut = false; r.u.beginSuccession(1) }, []string{"3 at mesh:3"}},
		} {
			from := len(node.dials())
			pass.set()
			r.r.mu.Lock()
			r.r.nextPass = time.Time{}
			r.r.mu.Unlock()
			r.u.drive()
			if pinned {
				pass.want = nil
			}
			dialed := slices.Sorted(slices.Values(waitDials(t, r, node, from+len(pass.want))[from:]))
			if !slices.Equal(slices.Compact(dialed), pass.want) {
				t.Errorf("pinned %t, a participant %s dialed %v; want %v", pinned, pass.when, dialed, pass.want)
			}
		}
		notices, in := 0, make([]link.Inbound, 16)
		for _, m := range in[:mesh.Node(2).Drain(in)] {
			if m.Msg != nil && m.Msg.Type == network.MsgAuthorityReport {
				notices++
			}
		}
		if notices < 2 {
			t.Errorf("pinned %t, a survivor said %d time(s) that its host went; want it said again on a later pass", pinned, notices)
		}

		refused := session(t, 3, nil)[2]
		refused.u.Pin(pinned)
		refused.world.redial = true
		refused.u.beginSuccession(1)
		refused.u.RedialRefused(1)
		if through, open := refused.u.Rejoins(1); open == pinned || slices.Contains(through, 2) == pinned {
			t.Errorf("pinned %t, a run its host's door refused rejoins through %v (open %t)", pinned, through, open)
		}
	}
}

// successorOutOfReach is a session of four whose last participant can dial, but does
// not reach the first candidate, participant 2.
func successorOutOfReach(t *testing.T) (*run, *dialingNode) {
	t.Helper()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(1, 3)
	mesh.Link(1, 4)
	node := &dialingNode{MeshPort: mesh.Node(4), mesh: mesh, down: true}
	chain := network.SuccessionChain{{ID: 2, Addr: "mesh:2"}, {ID: 3, Addr: "mesh:3"}, {ID: 4, Addr: "mesh:4"}}
	runs := make([]*run, 4)
	for i := range runs {
		var port engine.NetworkPort = mesh.Node(link.PeerID(i + 1))
		if i == 3 {
			port = node
		}
		runs[i] = newRun(t, uint32(i+1), port, roster(4))
		runs[i].open(1, chain, false)
	}
	return runs[3], node
}

// TestADialRefusedForATimeWaitsItOut: a peer port that turns this address away says for
// how long, and the dials kept to a successor and to a followed host, as a walk's, go to
// it no sooner and spend no attempt, its word held to a budget's window.
func TestADialRefusedForATimeWaitsItOut(t *testing.T) {
	t.Parallel()
	for name, out := range map[string]func(*testing.T) (*run, *dialingNode){"a successor": successorOutOfReach, "a followed host": followThroughRelay} {
		far, node := out(t)
		drive := func(passed bool) { // as every pace's wait passing, and the port's own where passed
			far.r.mu.Lock()
			far.r.nextSucc, far.r.nextHost, far.r.nextPass = time.Time{}, time.Time{}, time.Time{}
			if passed {
				delete(far.r.told, 2)
			}
			far.r.mu.Unlock()
			far.u.drive()
			far.r.dial(node, 2, "2")
		}
		node.refuse(fmt.Errorf("peer dial: %w", &network.Refusal{Code: network.RefusalBudget, Reason: "too often", Wait: time.Hour}))
		base := len(node.dials())
		from := time.Now()
		drive(false)
		waitDials(t, far, node, base+1)
		far.r.mu.Lock()
		until, tries := far.r.told[2], far.r.succTries+far.r.hostTries
		far.r.mu.Unlock()
		if until.Before(from.Add(parameter.NetworkAdmitWindow)) || until.After(time.Now().Add(parameter.NetworkAdmitWindow)) {
			t.Fatalf("%s: told to wait an hour, the next dial is due in %v; want a window, %v", name, time.Until(until), parameter.NetworkAdmitWindow)
		}
		drive(false)
		dialed := waitDials(t, far, node, base+1)
		far.r.mu.Lock()
		spent := far.r.succTries + far.r.hostTries - tries
		far.r.mu.Unlock()
		if len(dialed) != base+1 || spent != 0 {
			t.Fatalf("%s: inside the wait it was told it dialed %d more and spent %d attempt(s)", name, len(dialed)-base-1, spent)
		}
		node.refuse(nil)
		node.setDown(false)
		drive(true)
		if waitDials(t, far, node, base+2); !node.Connected(2) {
			t.Fatalf("%s: past the wait it did not dial again", name)
		}
	}
}

// TestTheSuccessorDialIsPaced: a participant keeps a link to the first candidate
// warm; one its connect does not reach is dialed after a growing wait and then left,
// as a followed host is, and another successor, or a link to it that stood and
// dropped, starts the attempts over.
func TestTheSuccessorDialIsPaced(t *testing.T) {
	t.Parallel()
	far, node := successorOutOfReach(t)
	passWait := func() {
		far.r.mu.Lock()
		far.r.nextSucc = time.Time{}
		far.r.mu.Unlock()
	}
	for i := 1; i <= parameter.NetworkHostDialAttempts; i++ {
		from := time.Now()
		far.u.drive()
		far.u.drive() // paced: the second drive inside the wait dials nothing
		to := time.Now()
		dialed := waitDials(t, far, node, i)
		far.r.mu.Lock()
		next := far.r.nextSucc
		far.r.mu.Unlock()
		if want := parameter.NetworkRejoinPassInterval << (i - 1); !dueAfter(next, from, to, want) || dialed[i-1] != "2 at mesh:2" {
			t.Fatalf("dial %d went to %q and waits %v to %v before the next; want the first candidate and %v",
				i, dialed[i-1], next.Sub(to), next.Sub(from), want)
		}
		passWait()
	}
	far.u.drive()
	if n := len(waitDials(t, far, node, parameter.NetworkHostDialAttempts)); n != parameter.NetworkHostDialAttempts {
		t.Fatalf("%d dials of the successor, want %d and then none", n, parameter.NetworkHostDialAttempts)
	}

	far.u.mu.Lock()
	far.u.chain = network.SuccessionChain{{ID: 3, Addr: "mesh:3"}, {ID: 2, Addr: "mesh:2"}, {ID: 4, Addr: "mesh:4"}}
	far.u.mu.Unlock()
	far.u.drive()
	dialed := waitDials(t, far, node, parameter.NetworkHostDialAttempts+1)
	if last := dialed[len(dialed)-1]; last != "3 at mesh:3" {
		t.Fatalf("another successor was dialed at %q, want its own address", last)
	}

	node.setDown(false)
	passWait()
	far.u.drive()
	waitDials(t, far, node, parameter.NetworkHostDialAttempts+2)
	if !node.Connected(3) {
		t.Fatal("the successor's connect went through and left no link")
	}
	far.u.drive() // linked: the attempts start over on a drop
	node.setDown(true)
	_ = node.mesh.Node(3).Close()
	for deadline := time.Now().Add(time.Second); node.Connected(3); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the successor's link did not drop with its node")
		}
	}
	far.u.drive()
	waitDials(t, far, node, parameter.NetworkHostDialAttempts+3)
	far.r.mu.Lock()
	tries := far.r.succTries
	far.r.mu.Unlock()
	if tries != 1 {
		t.Fatalf("after the link dropped the successor is on attempt %d, want the first again", tries)
	}
}

// TestACutOffParticipantGoesOnAlone: one with no path to its authority, through a
// relay that left or carries it no more, plays on alone once a walk down the whole
// list has passed with nobody carrying it.
func TestACutOffParticipantGoesOnAlone(t *testing.T) {
	t.Parallel()
	r := session(t, 3, nil)[2]
	r.world.cut = true
	r.u.drive()
	if r.u.State().Fork {
		t.Fatal("a participant went on alone the moment it lost its path")
	}
	rewind(r, time.Duration(len(r.u.Chain())+1)*parameter.NetworkSuccessionWindow)
	r.u.drive()
	if !r.u.State().Fork || r.world.forked != 1 {
		t.Fatalf("past a whole walk: fork %v, told %d times", r.u.State().Fork, r.world.forked)
	}
}

// TestARelayThatStaysAForkLetsThoseBehindItGo: a relay keeps the links of whoever is behind
// it while it looks for a path, and closes them as it goes on alone, cut off from its relay
// or its pinned host lost, where no loop takes it out of the session, since they wait on it
// while it ticks, and says which it lost. A person's run leaves both to its loop, which reads
// who is linked.
func TestARelayThatStaysAForkLetsThoseBehindItGo(t *testing.T) {
	t.Parallel()
	for name, loopless := range map[string]bool{"a run with no loop": true, "a person's run": false} {
		for _, pinned := range []bool{false, true} {
			mesh := network.NewMesh()
			mesh.Link(2, 3)
			mesh.Link(3, 4)
			r := newRun(t, 3, mesh.Node(3), roster(4))
			r.world.loopless, r.world.cut = loopless, !pinned
			if pinned {
				r.open(2, nil, true)
				mesh.Node(3).Disconnect(2)
				r.u.peerLost(2)
			} else {
				r.openThrough(2, 1, nil, true)
				r.u.drive()
				if len(r.world.dropped) != 0 {
					t.Fatalf("%s still looking for a path closed the links to %v", name, r.world.dropped)
				}
				rewind(r, parameter.NetworkSuccessionWindow)
				r.u.drive()
			}
			var want []uint32
			var says []string
			if loopless {
				want, says = []uint32{4}, []string{"Relay connection lost; continuing locally from the last authoritative state"}
			}
			if loopless && pinned {
				says = []string{"Host connection lost; continuing locally from the last authoritative state"}
			}
			r.u.drive() // a fork's next pass
			if cell := r.reg.Bools.Get("network.relay_lost").Load(); !slices.Equal(r.world.said, says) || cell == pinned {
				t.Errorf("%s, its pinned host lost %v: said %q, its relay lost %v; want %q", name, pinned, r.world.said, cell, says)
			}
			if got := r.world.dropped; !r.u.State().Fork || !slices.Equal(got, want) {
				t.Errorf("%s, its pinned host lost %v: fork %v, the links to %v closed; want a fork that closed those to %v", name, pinned, r.u.State().Fork, got, want)
			}
		}
	}
}

// TestACutOffPersonRedialsItsRelayFirst: a participant that lost its path at the
// relay it joined through redials that relay for one window before it walks, as a
// survivor redials its lost host; refused, or past the window, it walks every
// candidate, and admitted back it takes no turn, the run admitted being in its place.
func TestACutOffPersonRedialsItsRelayFirst(t *testing.T) {
	t.Parallel()
	cut := func() *run {
		r := session(t, 3, nil)[2]
		r.u.Open(network.SessionOffer{
			Host: 1, Assigned: 3, Term: network.FirstTerm, Roster: r.world.WorldRoster(), Chain: chainOf(2, 3), Relay: 2,
		}, 3)
		r.world.cut, r.world.redial = true, true
		r.u.drive()
		if targets := r.u.walkTargets(time.Now()); !slices.Equal(r.world.redials, []link.PeerID{2}) || targets != nil {
			t.Fatalf("cut off, redials %v and dials %v; want the relay redialed and the walk waiting", r.world.redials, targets)
		}
		return r
	}
	refused := cut()
	refused.u.RedialRefused(2)
	timed := cut()
	rewind(timed, parameter.NetworkSuccessionWindow)
	timed.u.drive()
	admitted := cut()
	if !admitted.u.RedialAdmitted(2) || !admitted.u.State().Fork {
		t.Fatal("admitted back, the run was not left to the one in its place")
	}
	now := time.Now()
	for name, r := range map[string]*run{"refused": refused, "timed out": timed} {
		if got, want := r.u.walkTargets(now), []link.PeerID{2}; !slices.Equal(got, want) {
			t.Fatalf("%s, dials %v; want every candidate %v", name, got, want)
		}
		if r.u.State().Fork || len(r.world.redials) != 1 {
			t.Fatalf("%s: fork %v, redials %v; want the walk, after the one redial", name, r.u.State().Fork, r.world.redials)
		}
	}
	rewind(timed, time.Duration(len(timed.u.Chain()))*parameter.NetworkSuccessionWindow)
	timed.u.drive()
	if !timed.u.State().Fork || timed.world.forked != 1 {
		t.Fatalf("past the redial and a whole walk: fork %v, told %d times", timed.u.State().Fork, timed.world.forked)
	}
	kept := session(t, 3, nil)[2]
	kept.world.cut, kept.world.redial = true, true
	kept.u.drive()
	if len(kept.world.redials) != 0 || kept.u.walkTargets(now) == nil {
		t.Fatalf("one that joined at the host redials %v and dials %v when cut off; want no redial and the walk", kept.world.redials, kept.u.walkTargets(now))
	}
}

// TestAGuestAdmitsAPeerLink is the failure a live session hit: admission read the
// coordinator's roster, which a guest never fills, so a survivor's link to the
// successor was refused and both forked. Admission is roster membership, and
// deliberately not the term — a survivor still electing is exactly who needs to
// open one.
func TestAGuestAdmitsAPeerLink(t *testing.T) {
	t.Parallel()
	guest := session(t, 3, [][2]int{{1, 2}, {1, 3}})[2]

	if err := guest.r.admitPeerLink(2); err != nil {
		t.Fatalf("a guest refused a participant of its own session: %v", err)
	}
	if err := guest.r.admitPeerLink(9); err == nil {
		t.Fatal("a guest admitted a participant that is not in the session")
	}
	if err := guest.r.admitPeerLink(3); err == nil {
		t.Fatal("a guest admitted a link from itself")
	}
}

// TestCrossedPeerDialsKeepTheLowerIdentitysLink: two participants dialing each
// other at once keep one link, the lower identity's, which a new host and a survivor
// walking to it do: the lower refuses the other's while its own dial is out, and
// neither dials one whose link it admitted until that link had a pass to land.
func TestCrossedPeerDialsKeepTheLowerIdentitysLink(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {1, 3}})
	low, high := runs[1], runs[2]
	low.r.dialing[3], high.r.dialing[2] = true, true
	if err := low.r.admitPeerLink(3); !errors.Is(err, link.ErrLinkStands) {
		t.Fatalf("dialing participant 3, participant 2 admitted its crossed dial (%v)", err)
	}
	if err := errors.Join(high.r.admitPeerLink(2), high.r.openPeerLink(2)); err != nil {
		t.Fatalf("dialing participant 2, participant 3 refused its crossed dial: %v", err)
	}
	delete(high.r.dialing, 2)
	mesh := network.NewMesh()
	d := &dialingNode{MeshPort: mesh.Node(3), mesh: mesh}
	high.r.dial(d, 2, "mesh:2")
	if dialed := waitDials(t, high, d, 0); len(dialed) != 0 {
		t.Fatalf("participant 3 dialed %v just after admitting participant 2's link", dialed)
	}
	high.r.mu.Lock()
	high.r.admitted[2] = high.r.admitted[2].Add(-parameter.NetworkRejoinPassInterval)
	high.r.mu.Unlock()
	high.r.dial(d, 2, "mesh:2")
	if dialed := waitDials(t, high, d, 1); !slices.Equal(dialed, []string{"2 at mesh:2"}) {
		t.Fatalf("a pass after admitting participant 2's link, participant 3 dialed %v", dialed)
	}
}

// metered is a mesh node whose links' byte counts a test sets.
type metered struct {
	*link.MeshPort
	ingress map[uint32]uint64
}

func (p metered) Ingress(id uint32) uint64 { return p.ingress[id] }

// TestALinkIsBudgetedPerParticipantItCarries: over a window a link may send the
// ingress budget for itself, each bot it holds and each person the authority has no
// link to; past that it is evicted.
func TestALinkIsBudgetedPerParticipantItCarries(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(1, 4)
	mesh.Link(2, 5)
	port := metered{mesh.Node(1), map[uint32]uint64{}}
	host := newRun(t, 1, port, []network.RosterEntry{
		{ID: 1}, {ID: 2, Slot: 1}, {ID: 3, Slot: 2, Holder: 2}, {ID: 4, Slot: 3}, {ID: 5, Slot: 4},
	})
	host.open(1, nil, true)
	host.u.SetSlowPolicy(SlowPolicy{Window: time.Second})
	host.u.ingress = 100
	start := time.Unix(1_000_000, 0)

	host.u.driveIngress(start)
	port.ingress[2], port.ingress[4] = 250, 250
	host.u.driveIngress(start.Add(time.Second))
	if len(host.world.dropped) != 1 || host.world.dropped[0] != 4 {
		t.Fatalf("evicted %v, want only participant 4, which holds no bot", host.world.dropped)
	}
}

// TestABudgetHoldsPerSecondOfPlay: a session played faster sends as much faster,
// so the budget counts a second of game time, and a window the rate changed in
// starts over rather than judging one rate by another.
func TestABudgetHoldsPerSecondOfPlay(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	port := metered{mesh.Node(1), map[uint32]uint64{}}
	host := newRun(t, 1, port, []network.RosterEntry{{ID: 1}, {ID: 2, Slot: 1}})
	host.open(1, nil, true)
	host.u.SetSlowPolicy(SlowPolicy{Window: time.Second})
	host.u.ingress = 100
	host.world.rate = engine.TimeScale{Num: 4, Den: 1}
	start := time.Unix(1_000_000, 0)

	host.u.driveIngress(start)
	port.ingress[2] = 350
	host.u.driveIngress(start.Add(time.Second))
	host.world.rate = engine.ScaleNormal
	port.ingress[2] = 700
	host.u.driveIngress(start.Add(2 * time.Second))
	if len(host.world.dropped) != 0 {
		t.Fatalf("evicted %v for 350 a second at 4x, or across the change to 1x", host.world.dropped)
	}
	port.ingress[2] = 1050
	host.u.driveIngress(start.Add(3 * time.Second))
	if len(host.world.dropped) != 1 || host.world.dropped[0] != 2 {
		t.Fatalf("evicted %v for 350 a second at 1x, want participant 2", host.world.dropped)
	}
}

// TestAnAuthorityThatCannotKeepItsTickShedsItsNewestBotThenPlayer: past its share of
// dropped ticks over two windows running the authority dismisses its newest bot, then
// with none left its newest player, never itself or a Wraith; the roster's change
// starts the count over, and a window that kept its tick sheds nobody.
func TestAnAuthorityThatCannotKeepItsTickShedsItsNewestBotThenPlayer(t *testing.T) {
	t.Parallel()
	host := newRun(t, 1, nil, []network.RosterEntry{
		{ID: 1}, {ID: 2, Slot: 1}, {ID: 3, Slot: 2}, {ID: 4, Slot: 3, Holder: 2},
		{ID: 5, Slot: 4, Holder: 3}, {ID: 6, Slot: 5, Away: true},
	})
	host.open(1, nil, true)
	host.u.SetShedPolicy(ShedPolicy{Window: time.Second, Share: 0.1})
	dropped := host.reg.Ints.Get("engine.ticks_dropped")
	start := time.Unix(1_000_000, 0)
	windows := []struct{ played, lost int64 }{{0, 0}, {19, 1}, {15, 5}, {15, 5}, {15, 5}, {15, 5}, {15, 5}, {15, 5},
		{15, 5}, {15, 5}}
	for i, w := range windows {
		host.world.advance(uint64(w.played))
		dropped.Add(w.lost)
		host.u.driveShedding(start.Add(time.Duration(i) * time.Second))
		if i == 1 && len(host.world.shed) != 0 {
			t.Fatalf("shed %v over a window that dropped 1 of 20 ticks", host.world.shed)
		}
	}
	if want := []uint32{5, 4, 3}; !slices.Equal(host.world.shed, want) {
		t.Fatalf("shed %v, want the newest bot, the next, then the newest player: %v", host.world.shed, want)
	}
}

// TestAFreezeThroughAJoinShedsNobody: a host frozen 1.5 to 4 s, as a joiner's capture
// freezes a slow one, drops the debt at once in a window that closes before the join's
// roster starts the count over; at the default policy and tick that one window, past
// the share as it is, sheds nobody.
func TestAFreezeThroughAJoinShedsNobody(t *testing.T) {
	t.Parallel()
	const step = 500 * time.Millisecond
	perStep := uint64(step / parameter.GameUpdateInterval)
	window := parameter.NetworkShedWindow
	for _, freeze := range []time.Duration{1500 * time.Millisecond, 4 * time.Second} {
		host := newRun(t, 1, nil, []network.RosterEntry{{ID: 1}, {ID: 2, Slot: 1}})
		host.open(1, nil, true)
		dropped := host.reg.Ints.Get("engine.ticks_dropped")
		start := time.Unix(1_000_000, 0)
		froze, joined := window-freeze-time.Second, window+time.Second
		host.u.driveShedding(start)
		for at := step; at <= 3*window; at += step {
			switch {
			case at == froze+freeze:
				dropped.Add(int64(freeze / parameter.GameUpdateInterval))
			case at > froze && at < froze+freeze:
				continue
			case at == joined:
				host.world.mu.Lock()
				host.world.roster = append(host.world.roster, network.RosterEntry{ID: 3, Slot: 2})
				host.world.mu.Unlock()
			}
			host.world.advance(perStep)
			host.u.driveShedding(start.Add(at))
		}
		if len(host.world.shed) != 0 {
			t.Fatalf("a %s freeze through a join shed %v", freeze, host.world.shed)
		}
	}
}

// TestAnAuthorityJoinedInEveryWindowStillSheds: an arrival keeps the count, so a
// host past its share over two windows running sheds its newest player though one
// joined in each; a roster that shrank starts the count over, as a shed's own does.
func TestAnAuthorityJoinedInEveryWindowStillSheds(t *testing.T) {
	t.Parallel()
	host := newRun(t, 1, nil, []network.RosterEntry{{ID: 1}, {ID: 2, Slot: 1}})
	host.open(1, nil, true)
	host.u.SetShedPolicy(ShedPolicy{Window: time.Second, Share: 0.1})
	dropped := host.reg.Ints.Get("engine.ticks_dropped")
	start := time.Unix(1_000_000, 0)
	host.u.driveShedding(start)
	for i, joiner := range []network.RosterEntry{{ID: 3, Slot: 2}, {ID: 4, Slot: 3}} {
		host.world.mu.Lock()
		host.world.roster = append(host.world.roster, joiner)
		host.world.mu.Unlock()
		host.world.advance(15)
		dropped.Add(5)
		host.u.driveShedding(start.Add(time.Duration(i+1) * time.Second))
	}
	if want := []uint32{4}; !slices.Equal(host.world.shed, want) {
		t.Fatalf("shed %v over two windows past the share with a join in each, want %v", host.world.shed, want)
	}
}

// TestOnlyTheParticipantThatStaysLateIsEvicted: the first window after arrival is
// grace, a participant whose own crossings keep landing late is dropped at the end
// of a window, and one that is never late is kept whatever the session costs it.
func TestOnlyTheParticipantThatStaysLateIsEvicted(t *testing.T) {
	t.Parallel()
	host := newRun(t, 1, nil, roster(3))
	host.open(1, nil, true)
	host.u.SetSlowPolicy(SlowPolicy{Window: time.Second, LatePerSecond: 1})
	host.world.late = map[uint32]uint64{}
	start := time.Unix(1_000_000, 0)

	host.u.driveEviction(start)
	host.world.late[2] = 50
	host.u.driveEviction(start.Add(2 * time.Second))
	if len(host.world.dropped) != 0 {
		t.Fatalf("evicted %v inside the grace window", host.world.dropped)
	}
	host.world.late[2] = 100
	host.u.driveEviction(start.Add(4 * time.Second))
	if len(host.world.dropped) != 1 || host.world.dropped[0] != 2 {
		t.Fatalf("evicted %v, want only the late participant 2", host.world.dropped)
	}
}

// TestAnAuthorityRetiresAPersonItNeitherLinksNorHears: a person the authority holds
// no link to departs once it has had no news of it for the silence window, wall time
// counted in its own ticks at the rate played, so news, a new rate or a new run
// starts the window over; a linked person, a bot and one away are never judged, and
// a floor still to judge, a guest and a run with no running transport judge nobody.
func TestAnAuthorityRetiresAPersonItNeitherLinksNorHears(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	members := []network.RosterEntry{
		{ID: 1}, {ID: 2, Slot: 1}, {ID: 3, Slot: 2}, {ID: 4, Slot: 3, Holder: 3}, {ID: 5, Slot: 4, Away: true},
	}
	stopped := network.NewMesh().Node(1)
	stopped.Close()
	hosting := func(local uint32, port engine.NetworkPort) *run {
		r := newRun(t, local, port, slices.Clone(members))
		r.open(1, nil, true)
		r.world.heard = map[uint32]uint64{}
		return r
	}
	window := uint64(parameter.NetworkSilenceWindow / parameter.GameUpdateInterval)
	look := func(r *run, ticks uint64, want int, when string) {
		t.Helper()
		r.world.advance(ticks)
		r.u.driveSilence()
		if got := len(r.world.departed); got != want {
			t.Fatalf("%s: %d departure(s) crossed, want %d: %v", when, got, want, r.world.departed)
		}
	}
	host := hosting(1, mesh.Node(1))
	// The stub's roster shows a departure as it crosses, a run's once it applies
	pending := func() { host.world.CrossReturn(3, false) }

	look(host, 0, 0, "first seen")
	look(host, window-1, 0, "a tick short of the window")
	host.world.heard[3]++
	look(host, 1, 0, "heard as the window ended")
	look(host, window-1, 0, "a tick short of the window since it was heard")
	look(host, 1, 1, "silent for the window")
	if got := host.world.departed[0]; len(got) != 1 || got[0].ID != 3 {
		t.Fatalf("retired %v, want person 3 alone, whose bot its crossing takes", got)
	}
	pending()
	look(host, 1, 1, "a tick after its departure crossed")

	host.world.rate = engine.TimeScale{Num: 8, Den: 1}
	look(host, window-2, 1, "the rate changed a tick short of the window")
	look(host, 8*window-1, 1, "a tick short of the window at 8x")
	look(host, 1, 2, "silent for the window at 8x")
	pending()

	look(host, 8*window-1, 2, "a tick short of the window since its departure crossed")
	host.world.mu.Lock()
	host.world.stamp.Run++
	host.world.mu.Unlock()
	look(host, 1, 2, "a new run as the window ended")
	look(host, 8*window-1, 2, "a tick short of the window in the new run")
	host.u.mu.Lock()
	host.u.reconcileAt = 1
	host.u.mu.Unlock()
	look(host, 1, 2, "a floor still to judge as the window ended")
	host.u.mu.Lock()
	host.u.reconcileAt = 0
	host.u.mu.Unlock()
	look(host, 0, 2, "the floor judged")

	for name, idle := range map[string]*run{
		"a guest": hosting(2, mesh.Node(2)), "a run with no transport": hosting(1, nil),
		"a run whose transport stopped": hosting(1, stopped),
	} {
		look(idle, 0, 0, name)
		look(idle, window, 0, name)
	}
}

// answering is a port whose links each read as far does.
type answering struct {
	*link.MeshPort
	far *linkpace.Metrics
}

func (p answering) LinkMetric(uint32) linkpace.Metrics { return *p.far }

// TestAGuestLeavesALinkItsAuthoritysEpochsStoppedOn: a guest whose floor stands breached
// closes the link to its authority, one still answering probes, once none of that one's
// epochs came for as long as a silent link is given, wall time over its own ticks. An epoch,
// a new run, rate, authority or link to hear it on starts the wait over, and a bot seat, a
// viewer and an authority judge nobody.
func TestAGuestLeavesALinkItsAuthoritysEpochsStoppedOn(t *testing.T) {
	t.Parallel()
	const probeTicks = uint64(parameter.NetworkProbeInterval / parameter.GameUpdateInterval)
	wait := uint64(parameter.NetworkLinkDeadAfter / parameter.GameUpdateInterval)
	look := func(r *run, ticks uint64, when string, want ...uint32) {
		t.Helper()
		r.world.advance(ticks)
		r.c.observeFloor()
		if got := r.world.dropped; !slices.Equal(got, want) {
			t.Fatalf("%s: closed the links to %v, want %v", when, got, want)
		}
	}

	guest, _, far := hearing(t, 0)
	look(guest, 0, "first seen")
	far.Samples += int(wait / probeTicks)
	look(guest, wait, "a tick short of a breach")
	guest.world.heard[1]++
	look(guest, 1, "breached, an epoch having come")
	for _, c := range []struct {
		when   string
		change func()
	}{
		{"an epoch having come", func() { guest.world.heard[1]++ }},
		{"a new run having begun", func() {
			guest.world.mu.Lock()
			guest.world.stamp.Run++
			guest.world.mu.Unlock()
		}},
		{"the rate having changed", func() { guest.world.rate, wait = engine.TimeScale{Num: 8, Den: 1}, 8*wait }},
		{"the link having opened again", func() { far.Samples = 0 }},
	} {
		far.Samples += int(wait / probeTicks)
		look(guest, wait-1, "a tick short of the bound")
		c.change()
		look(guest, 1, c.when+" as the bound ran out")
	}
	look(guest, wait, "past the bound over a link that answers nothing")
	far.Samples += int(parameter.NetworkProbeLostAfter / parameter.NetworkProbeInterval)
	look(guest, 0, "that link answering again, and no epoch", 1)
	look(guest, 1, "that link still to close", 1)

	for when, change := range map[string]func(*run, *link.Mesh){
		"its relay having taken the term": func(r *run, _ *link.Mesh) {
			r.u.mu.Lock()
			r.u.holder = 2
			r.u.mu.Unlock()
		},
		"a link of its own to its host having opened": func(_ *run, mesh *link.Mesh) { mesh.Link(1, 3) },
	} {
		r, mesh, far := hearing(t, 2)
		look(r, 0, "behind a relay")
		far.Samples += int(wait / probeTicks)
		look(r, uint64(parameter.NetworkLinkDeadAfter/parameter.GameUpdateInterval), "behind a relay, a tick short of a breach")
		change(r, mesh)
		look(r, 1, when)
	}

	seat, _, seatFar := hearing(t, 0)
	viewer, _, viewerFar := hearing(t, 0)
	host, _, hostFar := hearing(t, 0)
	seat.world.seated = true
	viewer.u.Open(network.SessionOffer{Host: 1, Term: network.FirstTerm, Roster: roster(3)}, 0)
	host.u.Open(network.SessionOffer{Host: 3, Assigned: 3, Term: network.FirstTerm, Roster: roster(3)}, 3)
	for _, c := range []struct {
		what string
		r    *run
		far  *linkpace.Metrics
	}{{"a bot seat", seat, seatFar}, {"a viewer", viewer, viewerFar}, {"an authority", host, hostFar}} {
		look(c.r, 0, c.what)
		c.far.Samples += int(wait)
		look(c.r, wait, c.what)
	}
}

// TestAGuestJudgesItsRelayByThatOnesOwnTick: with its authority's epochs stopped, a guest
// closes the link of a relay whose own tick stands still as soon as it would close the
// authority's, whatever that one's tick, the speed or the interval, and keeps one that ticks
// past any wait, since a sound relay judges its way up itself. One that stands still and
// still brings the epochs is kept too.
func TestAGuestJudgesItsRelayByThatOnesOwnTick(t *testing.T) {
	t.Parallel()
	nothing := func(*run, *linkpace.Metrics) {}
	ticks := func(_ *run, far *linkpace.Metrics) { far.Tick++ }
	epochs := func(r *run, _ *linkpace.Metrics) { r.world.heard[1]++ }
	for _, rate := range append(slices.Clone(engine.ScaleLadder), engine.TimeScale{}) {
		interval := parameter.GameUpdateInterval
		if rate.Num == 0 {
			rate, interval = engine.ScaleNormal, 8*interval
		}
		closes := func(relay link.PeerID, each func(*run, *linkpace.Metrics)) time.Duration {
			r, _, far := hearing(t, relay)
			r.world.rate, r.world.interval = rate, interval
			tick := rate.Wall(interval)
			step := parameter.NetworkProbeLostAfter / tick
			for in := time.Duration(0); in < parameter.SessionAwayWindow; in += step * tick {
				if r.c.observeFloor(); len(r.world.dropped) != 0 {
					return in
				}
				r.world.advance(uint64(step))
				far.Samples += int(step * tick / parameter.NetworkProbeInterval)
				each(r, far)
			}
			return 0
		}
		host, still := closes(0, ticks), closes(2, nothing)
		if host < parameter.NetworkLinkDeadAfter || still != host {
			t.Errorf("at %s, a tick %v, a guest closes its host's link %v after the last epoch and a still relay's %v after; want both at once, a silent link's wait on at least",
				rate, interval, host, still)
		}
		if ticking, bringing := closes(2, ticks), closes(2, epochs); ticking != 0 || bringing != 0 {
			t.Errorf("at %s, a tick %v, a guest closes the link of a relay that ticks %v in and of one that brings epochs %v in; want both kept",
				rate, interval, ticking, bringing)
		}
	}
}

// TestAStandAfterARecordEnds: a guest that stands since its next host's record, or since a hold
// is over, closes the link it hears that host on, one still answering probes, past its time
// to resume and a pass, a relay's later, since a sound one closes its own first. An epoch
// starts the count over; play, a header of a hold or a walk ends it. One that joined and was
// told nothing yet stands on, since nobody answers it until its arrival applies.
func TestAStandAfterARecordEnds(t *testing.T) {
	t.Parallel()
	// On the wall, a slow stretch under one of the runs compared would end it a step early
	synctest.Test(t, aStandAfterARecordEnds)
}

func aStandAfterARecordEnds(t *testing.T) {
	const next, relay, step = 2, 4, parameter.NetworkRejoinPassInterval / 2
	joined := false
	closes := func(relay link.PeerID, each func(r *run, far *linkpace.Metrics, in time.Duration)) time.Duration {
		mesh, far := network.NewMesh(), new(linkpace.Metrics)
		from := cmp.Or(relay, next)
		mesh.Link(from, 3)
		r := newRun(t, 3, answering{mesh.Node(3), far}, roster(4))
		r.world.heard = make(map[uint32]uint64)
		if joined {
			r.openThrough(relay, next, chainOf(4, 3), false)
			r.world.setHeld(true)
		} else {
			r.openThrough(relay, 1, chainOf(next, 4, 3), false)
			r.u.hears(heldBy(r, true).Header) // of the one lost, which is no word of the next
			r.u.beginSuccession(1)
			r.u.Receive(uint8(network.MsgAuthorityHandoff), uint32(from), handoff(record(r.u, network.FirstTerm+1, next, 1)))
		}
		if r.u.Holder() != next {
			t.Fatalf("the survivor follows %d; want the next host", r.u.Holder())
		}
		for in := time.Duration(0); in < 2*parameter.NetworkSilenceWindow; in += step {
			if r.c.Apply(); len(r.world.dropped) != 0 {
				if !slices.Equal(r.world.dropped, []uint32{uint32(from)}) {
					t.Errorf("behind relay %d a survivor closed the links to %v; want %d's", relay, r.world.dropped, from)
				}
				return in
			}
			rewind(r, step)
			far.Samples += int(step / parameter.NetworkProbeInterval)
			each(r, far, in)
		}
		return 0
	}
	says := func(held bool) func(*run, *linkpace.Metrics, time.Duration) {
		return func(r *run, _ *linkpace.Metrics, in time.Duration) {
			if in == parameter.NetworkSuccessionWindow {
				bringIndex(t, r, cmp.Or(r.world.path, next), heldBy(r, held))
			}
		}
	}
	nothing := func(*run, *linkpace.Metrics, time.Duration) {}
	direct, behind := closes(0, nothing), closes(relay, nothing)
	if least := parameter.NetworkSuccessionWindow + parameter.NetworkRejoinPassInterval; direct < least || direct > 2*least || behind < direct+parameter.NetworkRejoinPassInterval || behind > 2*least {
		t.Errorf("a survivor closes its silent host's link %v after the record and a still relay's %v after; want a host's resume and a pass, then a pass more", direct, behind)
	}
	for _, c := range []struct {
		when string
		each func(r *run, far *linkpace.Metrics, in time.Duration)
		more time.Duration // than with nothing; none closes it
	}{
		{"an epoch short of its tick having come a window in", func(r *run, _ *linkpace.Metrics, in time.Duration) {
			if in == parameter.NetworkSuccessionWindow {
				r.world.hears(next, r.world.Position().Tick)
			}
		}, parameter.NetworkSuccessionWindow + step},
		{"an index of its host's stand having come", says(false), 0},
		{"an index of its host's hold having come", says(true), -1},
		{"a world past its tick installed as it stands", func(r *run, _ *linkpace.Metrics, in time.Duration) {
			if in == 0 {
				r.world.advance(1)
			}
		}, 0},
		{"having played since", func(r *run, _ *linkpace.Metrics, in time.Duration) {
			if in == 0 {
				r.world.Thaw()
				r.world.advance(1)
			}
		}, -1},
		{"walking since on another's word of its loss", func(r *run, _ *linkpace.Metrics, in time.Duration) {
			if in == 0 {
				r.u.beginSuccession(next)
			}
		}, -1},
		{"over a link that answers nothing", func(_ *run, far *linkpace.Metrics, _ time.Duration) { far.Samples = 0 }, -1},
	} {
		for relay, bare := range map[link.PeerID]time.Duration{0: direct, relay: behind} {
			want := bare + c.more
			if c.more < 0 {
				want = 0
			}
			if got := closes(relay, c.each); got != want {
				t.Errorf("behind relay %d, %s, a survivor closes that link %v after the record; want %v, none being never", relay, c.when, got, want)
			}
		}
	}
	over := func(r *run, _ *linkpace.Metrics, in time.Duration) {
		if in == parameter.NetworkSuccessionWindow || in == 2*parameter.NetworkSuccessionWindow {
			bringIndex(t, r, cmp.Or(r.world.path, next), heldBy(r, in == parameter.NetworkSuccessionWindow))
		}
	}
	for relay, bare := range map[link.PeerID]time.Duration{0: direct, relay: behind} {
		for _, joined = range []bool{false, true} {
			if got, want := closes(relay, over), bare+2*parameter.NetworkSuccessionWindow+step; got != want {
				t.Errorf("behind relay %d, joined %t, a guest told its host's hold and that it is over closes that link after %v; want %v", relay, joined, got, want)
			}
		}
		if got := closes(relay, nothing); got != 0 {
			t.Errorf("behind relay %d, a guest that joined and was told nothing closed that link after %v", relay, got)
		}
	}
}

// TestAStandingSurvivorAsksALinkThatIsUp: a survivor that stands says its membership to its
// relay each pass, that one's ticks going on, in case its first was lost there. With that
// link gone it asks nobody, so its notice goes at once to a host of a later term.
func TestAStandingSurvivorAsksALinkThatIsUp(t *testing.T) {
	t.Parallel()
	const next, relay, later, passes = 2, 4, 5, 20
	mesh, far := network.NewMesh(), new(linkpace.Metrics)
	mesh.Link(relay, 3)
	mesh.Peer(3, later)
	r := newRun(t, 3, answering{mesh.Node(3), far}, roster(5))
	r.openThrough(relay, 1, chainOf(next, relay, 3), false)
	r.u.beginSuccession(1)
	r.u.Receive(uint8(network.MsgAuthorityHandoff), relay, handoff(record(r.u, network.FirstTerm+1, next, 1)))
	said := func(to link.PeerID) int {
		return arriving(&run{world: &stub{port: mesh.Node(to)}}, network.MsgAuthorityReport)
	}
	said(relay) // its notice, and the report it follows with
	stand := func(passes int, then func()) {
		for range 2 * passes {
			r.c.Apply()
			rewind(r, parameter.NetworkRejoinPassInterval/2)
			then()
		}
	}
	stand(passes, func() {
		far.Samples += int(parameter.NetworkRejoinPassInterval / 2 / parameter.NetworkProbeInterval)
		far.Tick++
	})
	if got := said(relay); got < passes-2 || got > passes || len(r.world.dropped) != 0 {
		t.Errorf("a survivor stood %d passes behind a relay that ticks, said its membership %d times and closed the links to %v; want a pass each, and none",
			passes, got, r.world.dropped)
	}
	mesh.Node(relay).Disconnect(3)
	r.world.cut = true
	said(later)
	stand(2, func() {}) // short of where it walks for itself
	r.c.Apply()
	if r.u.admit(r.u.Term()+1, later) || said(later) != 1 {
		t.Error("its relay gone, a survivor that stands sent a host of a later term no notice")
	}
}

// TestAStandingSurvivorLeavesNoHostThatHolds: a survivor whose next host holds the session
// asks for the one round that brought it, lost here, and keeps its link for as long as the hold
// lasts, one behind a relay asking that relay. With that host's ticks stopped instead, the
// survivor linked to it leaves it, and the one behind follows that one's notice, its own link
// kept.
func TestAStandingSurvivorLeavesNoHostThatHolds(t *testing.T) {
	t.Parallel()
	const next, relay, behind, step = 2, 3, 4, parameter.NetworkRejoinPassInterval / 2
	for _, holds := range []bool{true, false} {
		mesh, far := network.NewMesh(), new(linkpace.Metrics)
		mesh.Link(1, next)
		mesh.Link(1, relay)
		mesh.Link(relay, behind)
		mesh.Peer(next, relay)
		runs := make([]*run, 4)
		for i := range runs {
			runs[i] = newRun(t, uint32(i+1), answering{mesh.Node(link.PeerID(i + 1)), far}, roster(4))
			runs[i].world.heard = make(map[uint32]uint64)
			runs[i].openThrough([]link.PeerID{0, 0, 0, relay}[i], 1, chainOf(next, behind), false)
			runs[i].c.SetBaseline(runs[i].world.world, 0)
		}
		_ = mesh.Node(1).Close()
		group, host, near, last := runs[1:], runs[next-1], runs[relay-1], runs[behind-1]
		host.c.QueuePeerLost(1)
		near.c.QueuePeerLost(1)
		deliver(group, 8)
		host.world.setHeld(holds)
		for in := make([]link.Inbound, 64); ; {
			if err := host.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			if mesh.Node(relay).Drain(in) == 0 {
				break // the round is out, and nobody read it
			}
		}
		for in := time.Duration(0); in < 2*parameter.NetworkFollowWindow && near.u.Holder() != behind; in += step {
			for _, r := range group {
				rewind(r, step)
			}
			far.Samples += int(step / parameter.NetworkProbeInterval)
			if err := host.c.PublishDue(); err != nil {
				t.Fatal(err)
			}
			if deliver(group, 3); len(near.world.dropped) != 0 && near.u.linked(next) {
				mesh.Node(relay).Disconnect(next)
				near.c.QueuePeerLost(next)
			}
		}
		if left := slices.Equal(near.world.dropped, []uint32{next}); left == holds || len(last.world.dropped) != 0 {
			t.Errorf("its host holding the session %t, a survivor closed the links to %v and the one behind it %v; want that host's unless it holds, and none",
				holds, near.world.dropped, last.world.dropped)
		}
		if got := last.u.State(); (got.Authority == next) != holds || got.Migrating {
			t.Errorf("its host holding the session %t, the survivor behind a relay follows %d, walking %t", holds, got.Authority, got.Migrating)
		}
	}
}

// hearing is participant 3 of three with a world of host 1's, one it is linked to or hears
// through relay, both with one count of epochs here, over links that each read as far does.
func hearing(t *testing.T, relay link.PeerID) (r *run, mesh *link.Mesh, far *linkpace.Metrics) {
	mesh, far = network.NewMesh(), new(linkpace.Metrics)
	if relay != 0 {
		mesh.Link(1, relay)
	}
	mesh.Link(max(relay, 1), 3)
	r = newRun(t, 3, answering{mesh.Node(3), far}, roster(3))
	r.openThrough(relay, 1, nil, true)
	r.world.heard = map[uint32]uint64{1: 7, 2: 7}
	r.c.SetBaseline(r.world.world, 0)
	return r, mesh, far
}

// TestASuccessorCarriesEveryTermsKey: an instance holds the authority key of each
// term, the offer's then each record's; a record naming another key for a term it
// lived through is refused, and one naming none for its own fills its author's in.
func TestASuccessorCarriesEveryTermsKey(t *testing.T) {
	t.Parallel()
	guest := session(t, 3, [][2]int{{1, 2}, {1, 3}, {2, 3}})[2]
	first := guest.u.TermKeys()
	if len(first) != 1 || first[0] == "" {
		t.Fatalf("an opened session holds its first term's key alone: %q", first)
	}
	rec := record(guest.u, network.FirstTerm+1, 2, 1)
	rec.Chain = guest.u.Chain()
	rec.TermKeys = []string{first[0] + "x", rosterKey(rec.Roster, 2)}
	if err := guest.u.adopt(rec, 0); err == nil {
		t.Fatal("a record naming another key for the first term was adopted")
	}
	rec.TermKeys = nil
	if err := guest.u.adopt(rec, 0); err != nil {
		t.Fatal(err)
	}
	if got := guest.u.TermKeys(); !slices.Equal(got, []string{first[0], rosterKey(rec.Roster, 2)}) {
		t.Fatalf("the second term's key is its author's: %q", got)
	}
	next := record(guest.u, network.FirstTerm+2, 3, 2)
	next.TermKeys = []string{first[0], rosterKey(rec.Roster, 2), rosterKey(rec.Roster, 3)}
	if err := guest.u.adopt(next, 0); err != nil {
		t.Fatal(err)
	}
	if got := guest.u.TermKeys(); !slices.Equal(got, next.TermKeys) {
		t.Fatalf("the record's keys were not taken whole: %q", got)
	}
	if got := extendTermKeys([]string{"a"}, network.FirstTerm+2, "c"); !slices.Equal(got, []string{"a", "", "c"}) {
		t.Fatalf("a skipped term is left empty: %q", got)
	}
}
