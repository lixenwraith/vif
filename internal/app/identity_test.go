package app

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/corrector"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/manifest"
	"github.com/lixenwraith/vif/internal/snapshot"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// TestTheHostRefusesAPeerThatSkippedItsOwnCheck is the whole point of moving the
// verdict to the authority. A joiner comparing the anchor it was offered is enough
// exactly while every peer runs code that does it; the host owns the session, so it
// has to be able to refuse one that did not.
func TestTheHostRefusesAPeerThatSkippedItsOwnCheck(t *testing.T) {
	// Not parallel: a real socket against wall-clock deadlines.
	host := mustHeadless(t, 0x1DEA, 120, 40)
	defer host.Close()
	tickUntilCursor(t, host)
	if err := host.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatalf("begin hosting: %v", err)
	}
	port := portOf(t, host)
	addr := port.Addr().String()

	// A guest that reports a different simulation, having done its own checks and
	// passed them: the anchor it was sent is the anchor it holds.
	pending, offered, err := network.DialSession(addr, network.DebugConfig(link.RolePeer, ""))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer pending.Close()

	report := network.JoinerReport{Width: 120, Height: 40, Identity: membership.IdentityFromAnchor(anchorOf(t, offered))}
	report.Identity.Simulation = "0000000000000000"

	// Complete reports the acceptance; the host's refusal reaches its error channel.
	_ = pending.Complete(nil, report)

	select {
	case err := <-port.Errors():
		if !errors.Is(err, &network.Refusal{Code: network.RefusalIdentity}) {
			t.Fatalf("the host refused for %v, want an identity refusal", err)
		}
		if !strings.Contains(err.Error(), "simulation") {
			t.Fatalf("refusal %q does not name the simulation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the host never refused a peer running a different simulation")
	}

	if host.membership.GuestCount() != 0 || port.PeerCount() != 0 {
		t.Fatalf("the refused peer is still in the session: roster %d peers %d",
			host.membership.GuestCount(), port.PeerCount())
	}
}

// TestTheOfferCarriesWhatTheJoinIsCheckedAgainst pins the two halves against each
// other: what a coordinator offers is what it later measures a reply against, so a
// reset between the two cannot turn a valid join into a mismatch or the reverse.
func TestTheOfferCarriesWhatTheJoinIsCheckedAgainst(t *testing.T) {
	// Not parallel: a real socket against wall-clock deadlines.
	a := offering(t, 0x0FFE)
	pending, offer := dialSession(t, a.HostAddr())
	defer pending.Close()
	if offer.Identity.Protocol != network.ProtocolVersion {
		t.Fatalf("the offer names protocol %d", offer.Identity.Protocol)
	}
	if offer.Identity.Simulation != manifest.FingerprintString() {
		t.Fatalf("the offer names simulation %q, this build is %q",
			offer.Identity.Simulation, manifest.FingerprintString())
	}
	if offer.Identity.CaptureSchema != snapshot.Schema {
		t.Fatalf("the offer names capture schema %d, this build reads %d",
			offer.Identity.CaptureSchema, snapshot.Schema)
	}
	if offer.Identity.Build == "" || offer.Identity.Build != asset.Build() {
		t.Fatalf("the offer names build %q, this one is %q", offer.Identity.Build, asset.Build())
	}
	// The offer's identity and this instance's own describe the same session,
	// because one is derived from the anchor the other was read from.
	if err := offer.Identity.Verify(membership.IdentityFromAnchor(a.JoinAnchor())); err != nil {
		t.Fatalf("a host would refuse itself: %v", err)
	}
}

// offering is a solo run on seed that opened a session with :host on a loopback port,
// for a dial to read the offer it makes.
func offering(t *testing.T, seed uint64) *App {
	t.Helper()
	a := mustHeadless(t, seed, 120, 40)
	t.Cleanup(a.Close)
	tickUntilCursor(t, a)
	if err := a.BeginHosting("127.0.0.1:0"); err != nil {
		t.Fatalf("begin hosting: %v", err)
	}
	return a
}

// TestADifferentCorpusStillJoins is the rule content follows: the corpus is the
// player's, resolved from this machine's roots or -d and never reconciled, so two
// machines with different content installed are still running the same session.
// The scenario is the opposite and stays refused, which is what keeps them apart.
func TestADifferentCorpusStillJoins(t *testing.T) {
	// Not parallel: a real socket against wall-clock deadlines.
	a := offering(t, 0x0C0C)
	pending, offer := dialSession(t, a.HostAddr())
	defer pending.Close()
	if err := offer.Identity.Verify(membership.IdentityFromAnchor(a.JoinAnchor())); err != nil {
		t.Fatalf("a peer with the same session was refused: %v", err)
	}

	elsewhere := membership.IdentityFromAnchor(a.JoinAnchor())
	elsewhere.ScenarioDigest = "sha256:0000000000000000"
	err := offer.Identity.Verify(elsewhere)
	if err == nil {
		t.Fatal("a peer simulating a different scenario was accepted")
	}
	if !strings.Contains(err.Error(), "scenario_digest") {
		t.Fatalf("refusal %q does not name the scenario", err)
	}
	if !errors.Is(err, &network.Refusal{Code: network.RefusalIdentity}) {
		t.Fatalf("refusal %q is not an identity refusal", err)
	}
}

// TestAnAnchorsMismatchIsOnePrintableLine: what a mismatch quotes of the anchor a host
// sent, in an offer, a gate or a capture, is what prints of it within link.PlainLineMax.
func TestAnAnchorsMismatchIsOnePrintableLine(t *testing.T) {
	t.Parallel()
	const said, want = "ab\x1b[2J\r\ncd", "ab[2Jcd"
	err := corrector.FirstAnchorMismatch("join", []corrector.AnchorField{
		{Name: "scenario_digest", Want: said + strings.Repeat("0", 2*link.PlainLineMax), Got: "ef"}})
	if err == nil || !strings.Contains(err.Error(), want) || link.PlainLine(err.Error(), link.PlainLineMax) != err.Error() {
		t.Fatalf("a mismatch reads %.200q; want what prints of %q within %d bytes", err, said, link.PlainLineMax)
	}
}

// TestAJoinIgnoresTheCorpusAReplayRequires is the split between the two checks
// that read one anchor. Glyphs are player domain, so a peer reading its own corpus
// is still in this session. A replay is the opposite: it retypes recorded input,
// which only reproduces the run if the blocks it typed are the same ones.
func TestAJoinIgnoresTheCorpusAReplayRequires(t *testing.T) {
	t.Parallel()
	a := mustHeadless(t, 0x0C0C, 120, 40)
	defer a.Close()
	tickUntilCursor(t, a)

	an := a.JoinAnchor().Anchor
	an.ContentID = "elsewhere/content"
	an.ContentFiles += 2

	if err := corrector.FirstAnchorMismatch("join", a.sessionAnchorFields(an)); err != nil {
		t.Fatalf("a peer reading its own corpus was refused: %v", err)
	}
	err := corrector.FirstAnchorMismatch("replay", a.scribe.AnchorIdentity(an))
	if err == nil || !strings.Contains(err.Error(), "content_id") {
		t.Fatalf("a replay accepted a corpus it did not record: %v", err)
	}
}
