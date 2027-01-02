package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"testing"
	"time"

	link "github.com/lixenwraith/vif/pkg/network"
)

// TestSuccessionReadsTheChain: in every session of four, the list survivors walk is the
// chain's own order with exactly those gone who can take no term: the one lost, one away,
// one another holds, one the roster does not know and one listed by its door alone. A
// chain and any prefix of it name the same first candidates, so survivors that hold
// either agree without asking each other.
func TestSuccessionReadsTheChain(t *testing.T) {
	const size = 4
	states := []struct {
		candidate bool
		entry     *RosterEntry // nil for one the roster does not know
		listed    ChainEntry   // zero for one on no chain
	}{
		{true, &RosterEntry{}, ChainEntry{Addr: "a"}},
		{true, &RosterEntry{Bot: true}, ChainEntry{Addr: "a", Door: "d"}}, // a run a graph plays
		{false, &RosterEntry{Away: true}, ChainEntry{Addr: "a"}},
		{false, &RosterEntry{Bot: true, Holder: 9}, ChainEntry{Addr: "a"}},
		{false, nil, ChainEntry{Addr: "a"}},
		{false, &RosterEntry{}, ChainEntry{Door: "d"}},
		{false, &RosterEntry{}, ChainEntry{}},
	}
	var orders [][]link.PeerID
	for n := range 1 << (2 * size) {
		order := []link.PeerID{1 + link.PeerID(n&3), 1 + link.PeerID(n>>2&3), 1 + link.PeerID(n>>4&3), 1 + link.PeerID(n>>6&3)}
		if len(slices.Compact(slices.Sorted(slices.Values(order)))) == size {
			orders = append(orders, order)
		}
	}
	for n := range len(states) * len(states) * len(states) * len(states) {
		var in [size + 1]int
		var roster []RosterEntry
		for id := 1; id <= size; id++ {
			in[id], n = n%len(states), n/len(states)
			if e := states[in[id]].entry; e != nil {
				roster = append(roster, RosterEntry{ID: link.PeerID(id), Slot: uint8(id), Holder: e.Holder, Bot: e.Bot, Away: e.Away})
			}
		}
		for _, order := range orders {
			for lost := range link.PeerID(size + 1) {
				var chain SuccessionChain
				var want []link.PeerID
				for _, id := range order {
					s := states[in[id]]
					if s.listed == (ChainEntry{}) {
						continue
					}
					chain = append(chain, ChainEntry{ID: id, Addr: s.listed.Addr, Door: s.listed.Door})
					if s.candidate && id != lost {
						want = append(want, id)
					}
					if got := SuccessionCandidates(roster, lost, chain); !slices.Equal(got, want) {
						t.Fatalf("candidates after %d's loss with chain %v and roster %+v = %v, want %v", lost, chain, roster, got, want)
					}
				}
			}
		}
	}
}

// TestEachCandidateTakesItsOwnTerm: the k-th candidate's record names the term k
// past the one its receiver holds, so the records of two hosts down one list never tie,
// and one for a term no candidate takes or naming another candidate is refused.
func TestEachCandidateTakesItsOwnTerm(t *testing.T) {
	roster := []RosterEntry{{ID: 1, Slot: 0}, {ID: 2, Slot: 1}, {ID: 3, Slot: 2}}
	chain := SuccessionChain{{ID: 3, Addr: "10.0.0.3:7777"}, {ID: 2, Addr: "10.0.0.2:7777"}}
	rec := func(term AuthorityTerm, authority link.PeerID) HandoffRecord {
		return HandoffRecord{Term: term, Authority: authority, Predecessor: 1, Roster: roster}
	}
	for _, ok := range []HandoffRecord{rec(FirstTerm+1, 3), rec(FirstTerm+2, 2)} {
		if err := ok.Validate(roster, chain, FirstTerm); err != nil {
			t.Fatalf("candidate %d's record for term %d was refused: %v", ok.Authority, ok.Term, err)
		}
	}
	for _, bad := range []HandoffRecord{rec(FirstTerm+1, 2), rec(FirstTerm+3, 2), rec(FirstTerm, 3)} {
		if bad.Validate(roster, chain, FirstTerm) == nil {
			t.Fatalf("a record naming %d for term %d was accepted", bad.Authority, bad.Term)
		}
	}
}

// TestAnAddressIsNotRosterIdentity is why the chain is beside the roster and not
// in it: SameRoster compares RosterEntry by value, so a rebound port would
// fail every handoff for the rest of the session.
func TestAnAddressIsNotRosterIdentity(t *testing.T) {
	roster := []RosterEntry{{ID: 1, Slot: 0}, {ID: 2, Slot: 1}}
	rec := HandoffRecord{
		Term: FirstTerm + 1, Authority: 2, Predecessor: 1,
		Roster: roster,
		Chain:  SuccessionChain{{ID: 2, Addr: "10.0.0.2:7777"}},
	}
	if err := rec.Validate(roster, rec.Chain, FirstTerm); err != nil {
		t.Fatalf("a valid record was refused: %v", err)
	}
	rec.Chain = SuccessionChain{{ID: 2, Addr: "10.0.0.2:41235"}}
	if err := rec.Validate(roster, rec.Chain, FirstTerm); err != nil {
		t.Fatalf("a record whose peer rebound its port was refused: %v", err)
	}
	rec.Roster = []RosterEntry{{ID: 1, Slot: 1}, {ID: 2, Slot: 0}}
	if err := rec.Validate(roster, rec.Chain, FirstTerm); err == nil {
		t.Fatal("a record carrying different slot assignments was accepted")
	}
}

// TestWhoIsAwayIsTheRecordsWord: a record of one away at its author alone, or its receiver
// alone, is taken, once everyone the receiver's chain and the record's roster put ahead of
// its author has had a turn, or the author's chain alone does, and so is one of a place that
// waits at one of them and is gone for good at the other. One is refused by whom the receiver
// holds away, and with any player in another's place or under another key.
func TestWhoIsAwayIsTheRecordsWord(t *testing.T) {
	const crossed, author, last = 2, 3, 4
	chain := SuccessionChain{{ID: crossed, Addr: "10.0.0.2:7777"}, {ID: author, Addr: "10.0.0.3:7777"}, {ID: last, Addr: "10.0.0.4:7777"}}
	roster := func(change func(id link.PeerID, e *RosterEntry)) (out []RosterEntry) {
		for id := link.PeerID(1); id <= last; id++ {
			e := RosterEntry{ID: id, Slot: uint8(id), Key: fmt.Sprint("key ", id), Name: fmt.Sprint("name ", id)}
			change(id, &e)
			out = append(out, e)
		}
		return out
	}
	here := roster(func(link.PeerID, *RosterEntry) {})
	without := func(gone link.PeerID) []RosterEntry {
		return roster(func(id link.PeerID, e *RosterEntry) { e.Away = id == gone })
	}
	with := func(change func(e *RosterEntry)) []RosterEntry {
		return roster(func(id link.PeerID, e *RosterEntry) {
			if id == last {
				change(e)
			}
		})
	}
	for what, c := range map[string]struct {
		record, held []RosterEntry
		term         AuthorityTerm
		taken        bool
	}{
		"of one gone at its author alone":                   {without(crossed), here, FirstTerm + 1, true},
		"of one gone at its author alone, for a turn later": {without(crossed), here, FirstTerm + 2, false},
		"of one gone at its receiver alone":                 {here, without(crossed), FirstTerm + 2, true},
		"of one gone at its receiver alone, a turn early":   {here, without(crossed), FirstTerm + 1, false},
		"of one gone at its receiver alone, a turn after":   {here, without(last), FirstTerm + 2, true},
		"by one gone at its receiver":                       {here, without(author), FirstTerm + 2, false},
		"by one gone at itself":                             {without(author), here, FirstTerm + 2, false},
		"of a player in another slot":                       {with(func(e *RosterEntry) { e.Slot = 9 }), here, FirstTerm + 2, false},
		"of a player under another key":                     {with(func(e *RosterEntry) { e.Key = "key 9" }), here, FirstTerm + 2, false},
		"of a player under another name":                    {with(func(e *RosterEntry) { e.Name = "name 9" }), here, FirstTerm + 2, false},
		"of a player it holds for a bot":                    {with(func(e *RosterEntry) { e.Holder = author }), here, FirstTerm + 2, false},
		"of a player it holds for another's run":            {with(func(e *RosterEntry) { e.Bot = true }), here, FirstTerm + 2, false},
		"of a player fewer":                                 {here[:last-1], here, FirstTerm + 2, false},
		"of one away at its receiver, dismissed since":      {here[:last-1], without(last), FirstTerm + 2, true},
		"of one away at its author, dismissed since":        {without(last), here[:last-1], FirstTerm + 2, true},
	} {
		of := func(roster []RosterEntry) (out SuccessionChain) { // as each departure leaves it
			out = chain
			for _, e := range roster {
				if e.Away {
					out = out.Without(e.ID)
				}
			}
			return out
		}
		rec := HandoffRecord{Term: c.term, Authority: author, Predecessor: 1, Roster: c.record, Chain: of(c.record)}
		if err := rec.Validate(c.held, of(c.held), FirstTerm); (err == nil) != c.taken {
			t.Errorf("a record %s ended in %v; want it taken %t", what, err, c.taken)
		}
	}
	rec := HandoffRecord{Term: FirstTerm + 2, Authority: author, Predecessor: 1, Roster: here, Chain: chain}
	if err := rec.Validate(here, chain.Without(crossed), FirstTerm); err != nil {
		t.Errorf("a record was refused by one whose list names nobody gone since its author's: %v", err)
	}
	if rec.Validate(here, chain.Without(crossed).Without(last), FirstTerm+1) == nil {
		t.Error("a record was taken a turn early")
	}
	if rec.Validate(without(author), chain, FirstTerm) == nil {
		t.Error("a record was taken from one its receiver holds away, whom its chain names yet")
	}
}

// TestABotIsNotRosterIdentityAcrossAHandoff: a seat crosses at its holder's word,
// which a receiver behind its relay may hold unapplied when the record reaches it,
// so a record is validated against the players alone.
func TestABotIsNotRosterIdentityAcrossAHandoff(t *testing.T) {
	players := []RosterEntry{{ID: 1, Slot: 0}, {ID: 2, Slot: 1}}
	rec := HandoffRecord{
		Term: FirstTerm + 1, Authority: 2, Predecessor: 1,
		Roster: append(slices.Clone(players), RosterEntry{ID: 3, Slot: 2, Holder: 2}),
		Chain:  SuccessionChain{{ID: 2, Addr: "10.0.0.2:7777"}},
	}
	if err := rec.Validate(players, rec.Chain, FirstTerm); err != nil {
		t.Fatalf("a record carrying a seat the receiver has not spawned was refused: %v", err)
	}
	rec.Roster = append(slices.Clone(players), RosterEntry{ID: 4, Slot: 2})
	if err := rec.Validate(players, rec.Chain, FirstTerm); err == nil {
		t.Fatal("a record carrying a player the receiver does not hold was accepted")
	}
}

func TestChainAppendKeepsPosition(t *testing.T) {
	c := SuccessionChain(nil).Append(3, "c").Append(2, "b").Append(3, "c2")
	if len(c) != 2 || c[0].ID != 3 || c[0].Addr != "c2" || c[1].ID != 2 {
		t.Fatalf("chain = %+v, want 3 first with its new address", c)
	}
	if c = c.Without(3); len(c) != 1 || c[0].ID != 2 {
		t.Fatalf("chain after a departure = %+v", c)
	}
	if _, ok := c.Lookup(3); ok {
		t.Fatal("a departed participant survived Without")
	}
}

// TestADoorRidesItsParticipantsEntry: a door joins a participant's entry, or an entry of
// its own with no address, which the chain lists and nobody looks an address up from until
// one comes.
func TestADoorRidesItsParticipantsEntry(t *testing.T) {
	c := SuccessionChain(nil).Append(3, "c").WithDoor(3, "c:7778").WithDoor(4, "d:7778")
	if door, ok := c.Door(3); !ok || door != "c:7778" || c[0].Addr != "c" {
		t.Fatalf("chain = %+v, want participant 3's door beside its address", c)
	}
	if _, ok := c.Lookup(4); ok || len(c) != 2 || !slices.Equal(c.Doors(), []string{"c:7778", "d:7778"}) {
		t.Fatalf("chain = %+v, want participant 4 listed by its door alone", c)
	}
	if c = c.Append(4, "d"); len(c) != 2 || c[1].Addr != "d" || c[1].Door != "d:7778" {
		t.Fatalf("chain = %+v, want participant 4's address on the entry its door made", c)
	}
}

// peerKeys is a session's keys as a test holds them: every participant's own, read
// as the roster's by both ends, and the one it dials or answers as.
type peerKeys struct {
	local link.PeerID
	keys  map[link.PeerID]Key
}

func testPeerKeys(ids ...link.PeerID) peerKeys {
	k := peerKeys{local: ids[0], keys: make(map[link.PeerID]Key)}
	for _, id := range ids {
		k.keys[id] = NewKey()
	}
	return k
}

func (k peerKeys) as(id link.PeerID) peerKeys  { k.local = id; return k }
func (k peerKeys) LocalKey() Key               { return k.keys[k.local] }
func (k peerKeys) KeyOf(id link.PeerID) string { return k.keys[id].ID() }

// TestPeerLinkAdmitsOnlyAParticipant covers the handshake two participants use on
// each other: each end proves the roster's key for itself, and refuses anyone the gate
// does not know, that holds another key than the roster's or that is not the one dialed,
// who is shown no proof.
func TestPeerLinkAdmitsOnlyAParticipant(t *testing.T) {
	// The dial's session half is another than the gate's, as that of two participants
	// who joined in different games is: the build half alone is compared.
	keys := testPeerKeys(2, 3, 4)
	accept := PeerAcceptor(PeerGate{
		Local:    func() link.PeerID { return 2 },
		Identity: PeerIdentity{Protocol: ProtocolVersion, Seed: 42, Session: 7},
		Keys:     keys,
		Admit: func(from link.PeerID) error {
			if from != 3 && from != 4 {
				return errors.New("not in this session")
			}
			return nil
		},
	}, time.Second)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	results := make(chan error, 2)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_, err = accept(conn)
			_ = conn.Close()
			results <- err
		}
	}()

	dial := func(local, peer link.PeerID, with PeerKeys) error {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		return PeerDialer(PeerIdentity{Protocol: ProtocolVersion, Session: 7}, with, time.Second)(conn, local, peer)
	}
	if err := dial(3, 2, keys.as(3)); err != nil {
		t.Fatalf("a dial of participant 2, which answers: %v", err)
	}
	if err := <-results; err != nil {
		t.Fatalf("the acceptor refused a participant it knows: %v", err)
	}

	if err := dial(9, 2, keys.as(9)); err == nil {
		t.Fatal("a participant the gate does not know opened a link")
	}
	<-results
	// Participant 2 answers a dial of participant 4, and would prove its own key.
	if err := dial(3, 4, keys.as(3)); err == nil {
		t.Fatal("a dial of participant 4 opened a link to participant 2")
	}
	if err := <-results; err == nil || errors.Is(err, ErrPeerUnproven) {
		t.Fatalf("a dialer went on to prove itself to a participant it did not dial (%v)", err)
	}
	// Participant 4 is in the session, but this dialer holds another key for itself
	// than the roster's: the acceptor's verdict refuses it, and reaches it.
	forged := peerKeys{local: 4, keys: maps.Clone(keys.keys)}
	forged.keys[4] = NewKey()
	if err := dial(4, 2, forged); !errors.Is(err, ErrPeerUnproven) {
		t.Fatalf("a dialer holding another key than the roster's was answered %v", err)
	}
	if err := <-results; !errors.Is(err, ErrPeerUnproven) {
		t.Fatalf("the acceptor refused an unproven dialer with %v", err)
	}
	// Whose roster names another key for the acceptor, which takes its proof: the
	// refusal is the dialer's own.
	doubting := peerKeys{local: 3, keys: maps.Clone(keys.keys)}
	doubting.keys[2] = NewKey()
	if err := dial(3, 2, doubting); !errors.Is(err, ErrPeerUnproven) {
		t.Fatalf("a dialer took an acceptor that proved another key: %v", err)
	}
	if err := <-results; err != nil {
		t.Fatalf("the acceptor refused a dialer that proved the roster's key: %v", err)
	}
}

// TestAPeerLinkNamesItsBuildAlone: before either end proved itself, a dial's hello and
// the welcome that answers it, admitting or refusing, say which build sent them, which
// the other end compares, and nothing of the session their participants are in.
func TestAPeerLinkNamesItsBuildAlone(t *testing.T) {
	keys, whole := testPeerKeys(2, 3), sampleIdentity()
	build := whole
	build.TickIntervalNS, build.Seed, build.Session, build.ScenarioDigest = 0, 0, 0, ""
	said := func(end func(net.Conn) (link.PeerID, error), hello any) (shown struct {
		Identity PeerIdentity `json:"identity"`
	}) {
		near, far := net.Pipe()
		defer far.Close()
		go func() { _, _ = end(near) }()
		if hello != nil {
			if err := writePeer(far, MsgConnect, hello); err != nil {
				t.Fatal(err)
			}
		}
		msg, err := link.DecodeWithin(far, maxPeerFrame)
		if err != nil || json.Unmarshal(msg.Payload, &shown) != nil {
			t.Fatalf("a peer link's first frame: %v", err)
		}
		return shown
	}
	dial := PeerDialer(whole, keys.as(3), time.Second)
	if got := said(func(c net.Conn) (link.PeerID, error) { return 0, dial(c, 3, 2) }, nil); got.Identity != build {
		t.Errorf("a hello says %+v; want its build alone", got.Identity)
	}
	accept := PeerAcceptor(PeerGate{Local: func() link.PeerID { return 2 }, Identity: whole, Keys: keys, Admit: func(from link.PeerID) error {
		if from != 3 {
			return errors.New("not in this session")
		}
		return nil
	}}, time.Second)
	for _, from := range []link.PeerID{3, 9} {
		if got := said(accept, peerHello{From: from, Identity: build, Nonce: NewNonce()}); got.Identity != build {
			t.Errorf("the welcome of a dial that names participant %d says %+v; want its build alone", from, got.Identity)
		}
	}
}

// TestAPeerProofIsGoodInItsRoleOnItsOwnLink: either end of a peer link takes the
// other's proof in the role that end has, over both nonces and both identities as
// they stand, and refuses one signed in its own role, over another nonce of either
// end, for another pair, or on a link its far end chose no nonce for.
func TestAPeerProofIsGoodInItsRoleOnItsOwnLink(t *testing.T) {
	keys := testPeerKeys(2, 3, 4)
	accept := PeerAcceptor(PeerGate{Local: func() link.PeerID { return 2 }, Keys: keys}, time.Second)
	dial := PeerDialer(PeerIdentity{}, keys.as(3), time.Second)
	// against runs one end while the test plays the far one, reading what that end sent.
	against := func(end func(net.Conn) (link.PeerID, error), play func(far net.Conn, read func(any))) error {
		near, far := net.Pipe()
		defer far.Close()
		done := make(chan error, 1)
		go func() {
			_, err := end(near)
			_ = near.Close()
			done <- err
		}()
		play(far, func(into any) {
			if msg, err := link.Decode(far); err != nil || json.Unmarshal(msg.Payload, into) != nil {
				t.Fatalf("the end under test sent no frame to read: %v", err)
			}
		})
		return <-done
	}
	turned := map[string]string{peerDials: peerAnswers, peerAnswers: peerDials}
	for what, c := range map[string]struct {
		nonce string // the played end's
		edit  func(role *string, x *peerExchange)
		want  error
	}{
		"as it stands":             {"n", func(*string, *peerExchange) {}, nil},
		"in the other end's role":  {"n", func(role *string, _ *peerExchange) { *role = turned[*role] }, ErrPeerUnproven},
		"over another hello":       {"n", func(_ *string, x *peerExchange) { x.hello += "n" }, ErrPeerUnproven},
		"over another welcome":     {"n", func(_ *string, x *peerExchange) { x.welcome += "n" }, ErrPeerUnproven},
		"for another dialer":       {"n", func(_ *string, x *peerExchange) { x.dialer = 4 }, ErrPeerUnproven},
		"for another acceptor":     {"n", func(_ *string, x *peerExchange) { x.acceptor = 4 }, ErrPeerUnproven},
		"over no nonce of its own": {"", func(*string, *peerExchange) {}, ErrPeerUnproven},
	} {
		var verdict peerVerdict
		err := against(accept, func(far net.Conn, read func(any)) {
			var welcome peerWelcome
			_ = writePeer(far, MsgConnect, peerHello{From: 3, Nonce: c.nonce})
			read(&welcome)
			role, x := peerDials, peerExchange{hello: c.nonce, welcome: welcome.Nonce, dialer: 3, acceptor: 2}
			c.edit(&role, &x)
			_ = writePeer(far, MsgConnect, peerBind{Proof: peerProof(keys.keys[3], role, x)})
			read(&verdict)
		})
		if !errors.Is(err, c.want) || !errors.Is(verdict.Refused(), c.want) {
			t.Errorf("a dialer's proof %s: the acceptor answered %v and returned %v", what, verdict.Refused(), err)
		}
		err = against(func(conn net.Conn) (link.PeerID, error) { return 0, dial(conn, 3, 2) }, func(far net.Conn, read func(any)) {
			var hello peerHello
			read(&hello)
			_ = writePeer(far, MsgAck, peerWelcome{From: 2, Nonce: c.nonce})
			read(new(peerBind))
			role, x := peerAnswers, peerExchange{hello: hello.Nonce, welcome: c.nonce, dialer: 3, acceptor: 2}
			c.edit(&role, &x)
			_ = writePeer(far, MsgAck, peerVerdict{Proof: peerProof(keys.keys[2], role, x)})
		})
		if !errors.Is(err, c.want) {
			t.Errorf("an acceptor's proof %s: the dialer returned %v", what, err)
		}
	}
}

// participantPort is the port a participant bound for itself, serving: it takes peer
// links by gate and dials others, both under keys, and offers a join offer.
func participantPort(t *testing.T, bind string, keys peerKeys, gate PeerGate, offer SessionOffer, admitted func(link.PeerID)) *link.SocketPort {
	t.Helper()
	ln, err := link.BindPeer(bind)
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	gate.Local, gate.Keys = func() link.PeerID { return keys.local }, keys
	cfg := DebugConfig(link.RolePeer, "")
	cfg.ParticipantID = keys.local
	cfg.PreboundListener = ln
	cfg.AcceptPeer = PeerAcceptor(gate, time.Second)
	cfg.ConnectPeer = PeerDialer(cfg.Identity, keys, time.Second)
	cfg.AcceptSession = HostAcceptor(Coordinator{
		Assign: func(Admission) (SessionOffer, error) { return offer, nil },
	}, time.Second)
	cfg.OnAdmit = admitted
	p := link.NewSocketPort(&cfg.Config)
	if err := p.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// TestAParticipantsPortTakesPeerLinksAndJoins: a participant that bound a port of
// its own is dialed by another and the stream becomes an ordinary peer, and a join
// at that port runs the session's handshake, each told by the frame it opens with.
// Only the join is served and reaches the join gate, and one that named another
// session is refused as such. The port names the addresses it answers at.
func TestAParticipantsPortTakesPeerLinksAndJoins(t *testing.T) {
	offer := testOffer()
	offer.Host, offer.Assigned = 2, 4
	offer.Roster = []RosterEntry{{ID: 2, Slot: 0}, {ID: 3, Slot: 1}, {ID: 4, Slot: 2}}
	keys := testPeerKeys(2, 3, 4)
	admitted := make(chan link.PeerID, 4)
	port := func(bind string, local link.PeerID, gate func(link.PeerID) error) *link.SocketPort {
		return participantPort(t, bind, keys.as(local), PeerGate{Admit: gate}, offer, func(id link.PeerID) { admitted <- id })
	}
	listener := port("127.0.0.1:0", 2, func(from link.PeerID) error {
		if from != 3 {
			return errors.New("not in this session")
		}
		return nil
	})
	dialer := port("127.0.0.1:0", 3, nil)

	if err := dialer.DialPeer(2, listener.ListenAddr()); err != nil {
		t.Fatalf("peer dial: %v", err)
	}
	if !dialer.Connected(2) {
		t.Fatal("the dialer does not hold the participant that answered")
	}
	waitForPeer(t, func() bool { return listener.Connected(3) },
		"the listener never admitted the participant that dialed it")
	if !dialer.Send(2, uint8(MsgEvent), nil) {
		t.Fatal("the new link refused a frame")
	}

	pending, got, err := DialSession(listener.ListenAddr(), DebugConfig(link.RolePeer, ""))
	if err != nil || got.Assigned != 4 {
		t.Fatalf("a join at the port = (%+v, %v), want the offer to participant 4", got, err)
	}
	defer pending.Close()
	if err := pending.Complete(nil, JoinerReport{}); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-admitted:
		if id != 4 {
			t.Fatalf("the join gate ran for participant %d, want the joiner", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the join never reached the join gate")
	}
	in := make([]link.Inbound, 8)
	served := map[link.PeerID]bool{}
	for _, e := range in[:listener.Drain(in)] {
		if e.Kind == link.InboundConnect {
			served[e.Peer] = e.Served
		}
	}
	if s, ok := served[3]; !ok || s {
		t.Fatalf("the peer link connected as %v (present %v), want unserved", s, ok)
	}
	if !served[4] {
		t.Fatal("the join did not connect as served")
	}

	named := DebugConfig(link.RolePeer, "")
	named.SessionName = "7f3c1a"
	if _, _, err := DialSession(listener.ListenAddr(), named); !errors.Is(err, &Refusal{Code: RefusalUnknown}) {
		t.Fatalf("a join naming a session this port does not serve: %v", err)
	}
	select {
	case id := <-admitted:
		t.Fatalf("the join gate ran for participant %d past the one join", id)
	default:
	}

	_, own, _ := net.SplitHostPort(listener.ListenAddr())
	wild := port(":0", 5, nil)
	_, every, _ := net.SplitHostPort(wild.ListenAddr())
	for _, c := range []struct {
		port *link.SocketPort
		addr string
		want bool
	}{
		{listener, ":" + own, true},
		{listener, "tcp://127.0.0.1:" + own, true},
		{listener, "0.0.0.0:" + own, true},
		{listener, "127.0.0.2:" + own, false},
		{listener, "ws://127.0.0.1:" + own, false},
		{listener, "127.0.0.1:" + every, false},
		{wild, "127.0.0.2:" + every, true},
	} {
		if got := c.port.ListensOn(c.addr); got != c.want {
			t.Errorf("a port bound at %s answers at %s: %v; want %v", c.port.ListenAddr(), c.addr, got, c.want)
		}
	}
}

// TestAnAddressPastItsBudgetOpensNoPeerLink: a peer link's dial spends its address's
// budget before its build is compared or the gate is asked whose it is, and one past
// that budget reads how long to wait; a join at the same port is not charged for it.
func TestAnAddressPastItsBudgetOpensNoPeerLink(t *testing.T) {
	ours, keys := sampleIdentity(), testPeerKeys(2, 3, 4)
	other := ours
	other.Simulation = "deadbeef"
	asked := make(chan link.PeerID, 3)
	port := participantPort(t, "127.0.0.1:0", keys.as(2), PeerGate{
		Identity: ours,
		Charge:   NewAdmissionLimiterOf(time.Minute, 2).Admit,
		Admit:    func(from link.PeerID) error { asked <- from; return nil },
	}, testOffer(), nil)
	dial := func(local link.PeerID, build PeerIdentity) error {
		conn, err := net.Dial("tcp", port.ListenAddr())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		return PeerDialer(build, keys.as(local), time.Second)(conn, local, 2)
	}
	if err := dial(3, ours); err != nil {
		t.Fatalf("a dial within the budget was refused: %v", err)
	}
	if err := dial(4, other); !errors.Is(err, &Refusal{Code: RefusalIdentity}) {
		t.Fatalf("a dial of another build was answered %v", err)
	}
	var refused *Refusal
	if err := dial(4, ours); !errors.As(err, &refused) || refused.Code != RefusalBudget || refused.Wait <= 0 {
		t.Fatalf("a dial past the two its address may make was answered %v", err)
	}
	if n := len(asked); n != 1 {
		t.Fatalf("the gate was asked about %d dials, want the one in the budget of this build", n)
	}
	pending, _, err := DialSession(port.ListenAddr(), DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatalf("a join was charged for its address's peer links: %v", err)
	}
	_ = pending.Close()
}

func waitForPeer(t *testing.T, done func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if done() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal(msg)
}
