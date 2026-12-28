package network

import (
	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// Config is a session endpoint's configuration: the link's, and what a dial brings
// to the door beside it.
type Config struct {
	link.Config

	// SessionName is what a dialer was told it is joining, sent as the first frame
	// of every join so a front door can place the connection on an address that
	// serves several sessions. Empty dials an address that serves one.
	SessionName string

	// Keys are the participant keys a dial proves when the door asks: the first its
	// own for a new place, the rest the places it may come back to, and one a Wraith
	// keeps a place under is offered that place. A dial with none makes one.
	Keys []Key

	// Passes are the session passes the dial holds for its Keys, one a place at most;
	// it shows the one for the session the door names (ChoosePass), or none.
	Passes []*Signed

	// shown is the one the dial showed its door, nil until it answered or where it
	// showed none (PendingJoin.Shown).
	shown *Signed

	// Kept is the places the dial keeps for the session a door names by its first
	// authority key (AuthResponse.Authority), at the host of door, the address dialed:
	// their keys, proved after Keys, and their passes, so neither another session's door
	// nor another host's is shown them. Nil keeps none.
	Kept func(door, session string) ([]Key, []*Signed)

	// Passphrase is what the dial shows a door that takes one and no bare key, in the
	// SCRAM exchange whose KDF runs here; empty shows none, and such a door refuses it.
	Passphrase string

	// PhraseKeys keeps what Passphrase derived at each door that proved it holds it too,
	// so a dial there again derives nothing; nil keeps none. It is one phrase's
	// (NewPhraseKeys): kept keys get in where they were kept whatever Passphrase says.
	PhraseKeys *auth.KeyCache

	// PassphraseForJoin says Passphrase was given for the session this dial joins, whose
	// door must then prove it holds it: one that names no exchange is refused, and none is
	// shown a pass in its place. A run's own doors' phrase, shown to a door that asks, asks
	// nothing of one that does not.
	PassphraseForJoin bool

	// Ticket is the admission ticket the dial shows a door that takes one, over the
	// first of Keys: a router's own dial. A player's dial carries none; the router
	// between adds it.
	Ticket *Signed

	// SignIn is the site's sign-in the dial shows a front door whose certificate proved
	// it the host dialed (DoorVerified), which the router between reads and strips
	// (AuthRequest.SignIn); it is kept back from any other. Empty dials anonymously.
	SignIn string

	// Identity is the build half of what this peer is (wire contract, manifest and
	// layout schemas), compared against the offer before a world is built from it.
	// A zero Protocol disables the check, so a harness can dial a hand-built fixture.
	Identity PeerIdentity
}

// SessionRole is a participant's protocol role from what it is, not how it
// connected: the author hosts, one with participants behind it relays, others are
// peers.
func SessionRole(authoring bool, behind int) link.Role {
	switch {
	case authoring:
		return link.RoleHost
	case behind > 0:
		return link.RoleRelay
	default:
		return link.RolePeer
	}
}

// DefaultConfig is the session's defaults: the link's, the conventional port, the
// timing parameter sets and the kinds a session exchanges.
func DefaultConfig() *Config {
	cfg := &Config{Config: *link.DefaultConfig()}
	cfg.Address = ":7777"
	cfg.ReadTimeout = parameter.NetworkLinkDeadAfter
	cfg.ProbeInterval = parameter.NetworkProbeInterval
	cfg.ProbeLostAfter = parameter.NetworkProbeLostAfter
	cfg.WriteLinger = parameter.NetworkWriteLinger
	cfg.StreamLevel = parameter.NetworkStreamLevel
	cfg.TickInterval = parameter.GameUpdateInterval
	cfg.Kinds = kinds
	return cfg
}

// DebugConfig returns the defaults for one role at one address.
func DebugConfig(role link.Role, addr string) *Config {
	cfg := DefaultConfig()
	cfg.Role = role
	cfg.Address = addr
	return cfg
}

// DiscoveryConfig is finding games on the local network on the session's port,
// timing and budget; the run adds what it announces and its host's hooks.
func DiscoveryConfig() link.DiscoveryConfig {
	return link.DiscoveryConfig{
		Port:            parameter.NetworkLanPort,
		Interval:        parameter.NetworkLanInterval,
		Expiry:          parameter.NetworkLanExpiry,
		Rows:            parameter.NetworkLanRows,
		RowsPerSource:   parameter.NetworkLanRowsPerSource,
		ProbeWindow:     parameter.NetworkLanProbeWindow,
		ProbesPerSource: parameter.NetworkLanProbesPerSource,
		Probes:          parameter.NetworkLanProbes,
	}
}

// NewMesh returns an empty in-process link graph on the session's timing.
func NewMesh() *link.Mesh { return link.NewMesh(&DefaultConfig().Config) }

// NewLoopbackPair links two participants on a mesh of their own and returns their
// endpoints: the two-participant case is a mesh with one link.
func NewLoopbackPair(a, b link.PeerID) (*link.MeshPort, *link.MeshPort) {
	m := NewMesh()
	m.Link(a, b)
	return m.Node(a), m.Node(b)
}

// RequestSession asks site's router for a new session and returns the link this
// build joins it by, with the pin of its front door where the site named one. players,
// bots (the session's own) and scenario choose from what the site advertises, zero for
// its defaults; signIn, the process's sign-in for the site, is shown over TLS alone; a
// refusal, an unauthorized one included, is its message.
func RequestSession(site string, players, bots int, scenario, signIn string) (target string, pin link.DoorPin, err error) {
	return link.RequestSession(site, players, bots, scenario, signIn, parameter.NetworkSessionRequestTimeout)
}

// SiteScenarios is what site's router offers a requested session to play, its
// default first
func SiteScenarios(site string) ([]link.SiteScenario, error) {
	return link.SiteScenarios(site, parameter.NetworkSiteListTimeout)
}
