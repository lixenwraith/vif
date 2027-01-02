// Criteria for the relay role: what a participant may answer for, and what the
// authority does about a participant nobody can answer for.

package converge

import (
	"slices"
	"testing"

	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/snapshot"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// TestARelayWithNoRetentionLeavesTheSessionOnWholeBodies is the gate the role
// rests on: "can every participant be answered". A relay that holds nothing keeps
// the session on whole bodies — unchanged, and reported — and the same topology
// becomes answerable the moment it holds an authoritative record. A topology did
// not change, a role did.
func TestARelayWithNoRetentionLeavesTheSessionOnWholeBodies(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {2, 3}})
	host, relay, leaf := runs[0], runs[1], runs[2]

	if _, peers := relay.c.links(); relay.c.canRelay(peers) {
		t.Fatal("a participant that has held no authoritative capture claims it can relay")
	}
	if got := relay.c.relayedParticipants(); len(got) != 0 {
		t.Fatalf("a relay with no retention offered to answer for %v", got)
	}
	// The authority therefore cannot answer everyone and says so.
	if host.c.canAnswer([]uint32{2}) {
		t.Fatal("the authority believed a participant behind an empty relay could be answered")
	}
	if !host.c.Selective().WholeBodies {
		t.Fatal("the fallback to whole bodies was not reported")
	}

	// Once the relay holds retention the same session becomes answerable. It takes
	// one whole world for the relay to hold a record, and one index exchange for it
	// to say upstream who it holds one for.
	if err := host.c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	for _, r := range runs {
		r.world.advance(1) // an index is answered at the tick it describes
	}
	if err := host.c.Publish(); err != nil {
		t.Fatalf("index: %v", err)
	}
	deliver(runs, 3)
	if _, peers := relay.c.links(); !relay.c.canRelay(peers) {
		t.Fatal("a relay that has installed an authoritative capture still cannot answer")
	}
	if !host.c.canAnswer([]uint32{2}) {
		t.Fatal("the authority still believes the relayed participant cannot be answered")
	}
	if got := relay.c.role(); got != link.RoleRelay {
		t.Fatalf("the middle participant holds role %d, want the relay role", got)
	}
	if got := host.c.role(); got != link.RoleHost {
		t.Fatalf("the authority holds role %d, want the host role", got)
	}
	if got := leaf.c.role(); got != link.RolePeer {
		t.Fatalf("the leaf holds role %d, want the peer role", got)
	}
}

// TestAnAwayParticipantLeavesTheSelectiveStreamAlone: nothing reaches a participant
// whose cursor waits as a Wraith, so the authority owes it no answer, and a session
// it alone could not be answered for keeps the selective stream while it is away.
func TestAnAwayParticipantLeavesTheSelectiveStreamAlone(t *testing.T) {
	t.Parallel()
	host := session(t, 2, [][2]int{{1, 2}})[0]
	members := append(roster(2), network.RosterEntry{ID: 3, Slot: 2})
	setRoster := func() {
		host.world.mu.Lock()
		host.world.roster = slices.Clone(members)
		host.world.mu.Unlock()
	}
	setRoster()
	if host.c.canAnswer([]uint32{2}) {
		t.Fatal("the authority believed a participant it has no path to could be answered")
	}
	members[2].Away = true
	setRoster()
	if !host.c.canAnswer([]uint32{2}) {
		t.Fatal("an away participant kept the session on whole bodies")
	}
}

// TestARelayedAnswerProvesTheAuthoritysRoot is what the relay role rests on: an
// adopted record may be served only because its root is provably the authority's,
// so a substituted or truncated page fails the same check that catches a corrupt
// wire, and a set declaring another root fails it too. The honest answer installs.
func TestARelayedAnswerProvesTheAuthoritysRoot(t *testing.T) {
	t.Parallel()
	runs := session(t, 3, [][2]int{{1, 2}, {2, 3}})
	host, far := runs[0], runs[2]

	authoritative, err := host.world.CaptureShared()
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	index, err := snapshot.BuildManifest(authoritative, 1)
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	want := index.Summary()

	// A request the relay would answer, and the honest answer to it.
	req := snapshot.CorrectionRequest{
		Version: snapshot.ManifestVersion, Schema: snapshot.Schema,
		Tick: want.Header.Tick, Run: want.Header.Run, Session: want.Header.Session,
		Term: want.Header.Term,
		Sections: []snapshot.SectionRequest{{
			ID: snapshot.StoreSectionPrefix + "positions", Pages: index.Summaries()[1].Pages,
			Hash: make([]uint64, index.Summaries()[1].Pages),
		}},
	}
	set, pages, err := snapshot.BuildShardSet(index, req)
	if err != nil || pages == 0 {
		t.Fatalf("build a relayed answer: %v (%d pages)", err, pages)
	}
	set.Served = 2
	if err := snapshot.ValidateShardSet(set, want.Header.Tick, 1, want.Root, want.Header); err != nil {
		t.Fatalf("an honest relayed answer was refused: %v", err)
	}

	// Substituted at the relay: one row's value replaced, everything else intact.
	forged := set
	forged.Shards = append([]snapshot.CorrectionShard(nil), set.Shards...)
	rows := append([]snapshot.ManifestRow(nil), forged.Shards[0].Rows...)
	rows[0].Value = []byte(`{"X":1,"Y":1}`)
	forged.Shards[0].Rows = rows
	if err := snapshot.ValidateShardSet(forged, want.Header.Tick, 1, want.Root, want.Header); err == nil {
		t.Fatal("a substituted page passed the per-page proof")
	}

	// Truncated at the relay: the rows the page declares, minus one.
	truncated := set
	truncated.Shards = append([]snapshot.CorrectionShard(nil), set.Shards...)
	truncated.Shards[0].Rows = truncated.Shards[0].Rows[:len(truncated.Shards[0].Rows)-1]
	if err := snapshot.ValidateShardSet(truncated, want.Header.Tick, 1, want.Root, want.Header); err == nil {
		t.Fatal("a truncated page passed the per-page proof")
	}

	// And a set that is internally consistent but describes a root the manifest
	// does not: a relay answering from a baseline of its own. The per-page hashes
	// all reproduce, so the root is the only thing that catches it.
	if err := snapshot.ValidateShardSet(set, want.Header.Tick, 1, want.Root^0x5EED, want.Header); err == nil {
		t.Fatal("a set declaring another root than the manifest it answers was admitted")
	}

	// The honest one reaches the receiver through the apply path rather than the
	// validator, so the refusal and the fallback are the real ones.
	far.world.setWorld(capture(want.Header.Tick, 9))
	if err := far.c.expect(want, 2); err != nil {
		t.Fatalf("await a relayed answer: %v", err)
	}
	body, err := snapshot.EncodeShardSet(set)
	if err != nil {
		t.Fatalf("encode a relayed answer: %v", err)
	}
	far.c.applyRepair(body)
	if far.world.installs() == 0 {
		t.Fatal("the honest relayed repair never reached the receiver")
	}
}

// role is what this instance is doing in the protocol right now, which nothing in
// the protocol asks and these criteria do.
func (c *Corrections) role() link.Role {
	_, peers := c.links()
	return network.SessionRole(c.authority.isAuthority(), len(peers))
}

// canAnswer reports whether every participant can be repaired selectively right
// now, for a caller outside the publication schedule.
func (c *Corrections) canAnswer(ids []uint32) bool {
	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	return c.canAnswerEveryParticipantLocked(ids)
}

// expect records the baseline a repair will be validated against, as answering an
// index does. It stands in for the leg a criterion drove by hand.
func (c *Corrections) expect(want snapshot.CorrectionManifest, from uint32) error {
	mine, err := c.inst.CaptureShared()
	if err != nil {
		return err
	}
	mine.Header.Term = want.Header.Term
	index, err := snapshot.BuildManifest(mine, want.Authority)
	if err != nil {
		return err
	}
	c.selectiveMu.Lock()
	c.selective.awaiting = append(c.selective.awaiting, &awaitingRepair{
		tick: want.Header.Tick, capture: mine, index: index, manifest: want, from: from,
	})
	c.selectiveMu.Unlock()
	return nil
}

// TestARelayAnswersOnlyForThoseBehindIt: the successor link a guest holds is a peer
// link, not a participant behind it, so a guest holding only one is a peer, and a
// relay neither forwards an index across one nor claims to answer for its far end.
func TestARelayAnswersOnlyForThoseBehindIt(t *testing.T) {
	t.Parallel()
	mesh := network.NewMesh()
	mesh.Link(1, 2)
	mesh.Link(2, 3)
	mesh.Peer(2, 4)
	mesh.Link(1, 4)
	runs := make([]*run, 4)
	for i := range runs {
		runs[i] = newRun(t, uint32(i+1), mesh.Node(link.PeerID(i+1)), roster(4))
		runs[i].open(1, nil, false)
	}
	host, relay, far := runs[0], runs[1], runs[3]
	if err := host.c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	for _, r := range runs {
		r.world.advance(1)
	}
	if err := host.c.Publish(); err != nil {
		t.Fatalf("index: %v", err)
	}
	deliver(runs, 3)
	if got := relay.c.role(); got != link.RoleRelay {
		t.Fatalf("the participant serving a leaf holds role %d, want the relay role", got)
	}
	if got := far.c.role(); got != link.RolePeer {
		t.Fatalf("the participant on the peer link holds role %d, want the peer role", got)
	}
	leaves := relay.c.relayedParticipants()
	if len(leaves) != 1 || leaves[0].ID != 3 {
		t.Fatalf("the relay answers for %v, want the leaf behind it alone", leaves)
	}
	if got := far.stat("snapshot.manifests_received"); got != 1 {
		t.Fatalf("the far end of the peer link received %d indexes, want the authority's alone", got)
	}
}

// TestARelayNamesEachOneBehindItOnce: somebody who went over from one relay to another
// stands in both their answers for a while, and the answer that carries them on names it
// once, at the newest proof either holds, and names no more than a request may.
func TestARelayNamesEachOneBehindItOnce(t *testing.T) {
	t.Parallel()
	runs := session(t, 4, [][2]int{{1, 2}, {2, 3}, {2, 4}})
	host, relay := runs[0], runs[1]
	if err := host.c.PublishDue(); err != nil {
		t.Fatalf("keyframe: %v", err)
	}
	deliver(runs, 2)
	report := func(id uint32, leaves ...snapshot.RelayedLeaf) {
		relay.c.publishMu.Lock()
		defer relay.c.publishMu.Unlock()
		relay.c.peerLocked(id).relayed = leaves
	}
	report(3, snapshot.RelayedLeaf{ID: 5, Proved: 4}, snapshot.RelayedLeaf{ID: 6})
	report(4, snapshot.RelayedLeaf{ID: 5, Proved: 9})
	want := []snapshot.RelayedLeaf{{ID: 3}, {ID: 4}, {ID: 5, Proved: 9}, {ID: 6}}
	if got := relay.c.relayedParticipants(); !slices.Equal(got, want) {
		t.Fatalf("the relay answers for %v, want %v", got, want)
	}
	full := make([]snapshot.RelayedLeaf, parameter.MaxPlayers)
	for i := range full {
		full[i].ID = uint32(10 + i)
	}
	report(3, full...)
	if got := len(relay.c.relayedParticipants()); got != parameter.MaxPlayers {
		t.Fatalf("the relay answers for %d, want the %d a request may name", got, parameter.MaxPlayers)
	}
}
