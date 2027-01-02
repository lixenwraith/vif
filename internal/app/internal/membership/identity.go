package membership

import (
	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/manifest"
	"github.com/lixenwraith/vif/internal/snapshot"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// buildIdentity is what this binary is, with no world required: four compile-time
// constants and the name a refusal gives them. It is what a dialer compares against
// an offer before it constructs anything, and it is the half of the identity no
// configuration changes.
func buildIdentity() network.PeerIdentity {
	return network.PeerIdentity{
		Protocol:      network.ProtocolVersion,
		Simulation:    manifest.FingerprintString(),
		CaptureSchema: snapshot.Schema,
		JournalSchema: event.JournalSchema,
		Build:         asset.Build(),
	}
}

// sessionIdentity is the whole of it: this build, and the session this instance has
// actually built. It reads the live anchor rather than the configuration, because
// what matters is the corpus that loaded and the seed the world is running, not the
// ones that were asked for.
func (m *Membership) sessionIdentity() network.PeerIdentity {
	return IdentityFromAnchor(m.JoinAnchor())
}

// IdentityFromAnchor is the same for an anchor already in hand — the offer a
// coordinator sent, which is what it later compares a joiner's report against.
func IdentityFromAnchor(j event.JoinAnchor) network.PeerIdentity {
	an := j.Anchor
	return buildIdentity().SessionFrom(an.TickInterval, an.Seed, an.Session, an.ScenarioDigest)
}

// joinerReport is what this instance tells a coordinator about itself when it
// accepts an offer: whose bot it is and whether a bot plays it, the geometry a
// dedicated host may size its map from, its screen's or the size its player named,
// and the identity that host refuses the join on.
func (m *Membership) joinerReport() network.JoinerReport {
	r := network.JoinerReport{
		Holder:   m.wiring.Holder,
		Bot:      m.wiring.Bot,
		Width:    m.ctx.Width,
		Height:   m.ctx.Height,
		Identity: m.sessionIdentity(),
		Listen:   m.reach.DeclaredAddr(),
	}
	if w, h := m.run.NamedSize(); w > 0 && h > 0 {
		r.Width, r.Height = w, h
	}
	return r
}
