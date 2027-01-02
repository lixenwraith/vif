package config

import (
	"crypto/tls"
	"errors"
	"strings"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/vif/internal/converge"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// Membership is the session half of Config: the session this run hosts or joins and
// the rules it opens one with, how the run is reached and relays for others, the bots
// it seats and the keys it comes back with. It is all of Config the membership holds.
type Membership struct {
	// HostAddress is the address this run hosts a session on: the doors it binds and
	// a router it publishes its own door through (HostDoors). An interactive run opens
	// it once its clock runs, as :host does; a scripted, bot-driven or dedicated host
	// binds its doors and holds tick zero in a lobby until lobbyQuorum guests pass the
	// start gate.
	HostAddress string

	// Listing is how a game this run hosts through a router is listed at its site:
	// ListingPublic in its lobby, ListingPrivate or empty reached by its link alone
	// (-listing, :host's word).
	Listing string

	// TLS is the certificate a wss:// door serves, -cert and -key or the one -selfsign
	// made for the run; nil opens none. It is the run's, so a door :host opens later
	// serves it too. Trust is what every TLS dial of the run trusts its door by, a
	// router's among them, -ca; nil is the system's roots.
	TLS, Trust *tls.Config

	// DoorPin is the certificate the site that made the session this run joins named
	// for its front door. It is the session's, as Trust is the run's: every dial of that
	// door reads it, where Trust names nothing, and the next :join starts with none.
	DoorPin link.DoorPin

	// JoinAddress is the session this run joins, at startup or through :join, at
	// whatever tick the host has reached. The host's offer supplies simulation
	// identity before the App is constructed.
	JoinAddress string

	// JoinPlace is the place the join asks its session for, of those it kept there
	// (-place): the zero value the first that waits, else a new one.
	JoinPlace JoinPlace

	// Watch makes the run a viewer of the session JoinAddress names: it holds no
	// place there, drives no cursor and sends nothing, and runs from the feed that
	// session's host copies to everyone watching it (doc/multi-player.md §5.8).
	// Follow is the slot it looks from first, the next one played while that is empty.
	Watch  bool
	Follow uint8

	// SessionName is what one address calls this session, so a deployment can put
	// several behind one. A host answers to it and refuses a dial that named
	// another; a joiner sends it before the handshake, where a front door can read
	// it. Empty on both is an address with one session on it.
	SessionName string

	// ListenAddress pins the port this participant is dialed back on in a migrate
	// session, and has it listen there whatever [play] takeover says. Without it a
	// run that may take over binds the coordinator's own port, one firewall rule for
	// a session, else an OS-assigned one; a bind that fails leaves it a leaf.
	ListenAddress string

	// RelayAddress is where a joined run admits participants that cannot reach the
	// host, carrying their artifacts on its own link: an address to bind, or, with the
	// vif:// or vifs:// scheme kept, a router to publish the door through
	// (RelayRouter). Empty relays only its bots; a run in no session keeps it for its next.
	RelayAddress string

	// Migrate lets a session this run opens move to a guest that allowed it when
	// the run goes, rather than end there: -authority migrate, or :host's word. Off
	// unless asked for, since a migrating session shares such a guest's address. It
	// is a session property: the offer carries it (SessionOffer.FixedAuthority, its
	// negation). See doc/multi-player.md §5.
	Migrate bool

	// NoCheats refuses :god, :demon, :energy, :heat, :boost and :w in this run and
	// in every session it hosts, whose offer carries it to each player and successor
	// (SessionOffer.NoCheats): -no-cheats.
	NoCheats bool

	// SlowPolicy is when this run, while authoring, evicts a participant that cannot
	// keep up, and ShedPolicy what it drops when it cannot keep its own tick; nil
	// keeps the default. See converge.SlowPolicy and converge.ShedPolicy.
	SlowPolicy *converge.SlowPolicy
	ShedPolicy *converge.ShedPolicy

	// Participants is a ceiling on the roster's cursors, a playing host's own
	// included; zero means the whole roster. On a scripted or bot-driven host an
	// explicit value is also what the startup lobby waits for. Unset, and always on
	// a dedicated host, it waits for the guests min_players needs, at least one, and
	// the rest arrive through the mid-run gate; an interactive host has no lobby.
	Participants int

	// Spectators is how many viewers a session this run hosts feeds at once: zero is
	// parameter.FeedAudience and a negative count none.
	Spectators int

	// Bots names the graph of each bot seat this run holds, one entry a bot. Seats
	// join the session the run is in, and a run in none opens one with no listener.
	Bots []string

	// Passphrase is what the doors of a session this run opens take, -passphrase or
	// :host's, derived once into the credential every door serves, and what its dials show
	// a door that asks for one; empty opens them and shows none. PassphraseForJoin says it was
	// given for the session JoinAddress names, with -join or :join, whose door must
	// prove it holds it (network.Config.PassphraseForJoin).
	Passphrase        string
	PassphraseForJoin bool

	// PhraseKeys keeps what Passphrase derived for the dials that showed it, and goes
	// where it goes: a phrase is given with GivePhrase, which starts its own
	// (network.Config.PhraseKeys), or taken on by a run built next with both.
	PhraseKeys *auth.KeyCache

	// TicketKeys are the router's public keys a dedicated host's doors take the site's
	// tickets under (-admit ticket), in place of a bare key; none admits keys as any
	// door does.
	TicketKeys [][]byte

	// SignInStore keeps the sign-ins this process holds, one a site, past its life, a
	// file for the user alone; nil for a page, whose browser keeps the cookie, and
	// for a run that keeps none.
	SignInStore DocumentStore

	// PlaceStore keeps the places this process comes back to its sessions with past
	// its own life: a page's across a reload, a terminal's or a phone's across a
	// restart or a crash; nil keeps them while it runs.
	PlaceStore PlaceStore

	// DoorStore keeps the name and token of each routed game this process hosts past
	// its life, a document a door under its name, as PlaceStore keeps places, so a host
	// restarted within its router's window resumes the game's link; nil keeps none.
	DoorStore PlaceStore
}

// GivePhrase has s's doors take phrase and its dials show it, no key derived of it yet;
// "" opens the doors and has the dials show none.
func (s *Membership) GivePhrase(phrase string) {
	s.Passphrase, s.PhraseKeys = phrase, network.NewPhraseKeys()
}

// ForgetKeys clears what s's phrase derived: nobody dials under it again, or one who
// does derives anew.
func (s *Membership) ForgetKeys() {
	if s.PhraseKeys != nil {
		s.PhraseKeys.Clear()
	}
}

// PlaceStore keeps a process's places past the process, a document a place under its
// name: a page's in the tab's own storage, a terminal's, a window's or a phone's a
// file each in the user's state directory. A place one process holds is held from
// every other until that one lets it go or ends. Without a store, places last as
// long as the process does.
type PlaceStore interface {
	Names() ([]string, error)               // the places kept, the longest unwritten first
	Hold(name string) ([]byte, bool, error) // a place held and read, false where another holds it or it is gone
	Store(name string, doc []byte) error    // a place held written whole, a new one held from then
	Remove(name string) error               // a place held removed
	Release(name string)                    // a place held let go
}

// DocumentStore keeps one document past the process, the sign-ins: Update edits it
// as it stands under a lock every process takes, so two keep each other's change.
type DocumentStore interface {
	Load() ([]byte, error)
	Update(edit func(old []byte) ([]byte, error)) error
}

// The words -listing and :host take: a game routed through a router is listed in its
// site's lobby, or reached by its link alone, as no word has it.
const (
	ListingPublic  = "public"
	ListingPrivate = "private"
)

// HostDoors reads the doors -host or :host names, comma-separated: those this run
// binds, as link.Doors reads them, and at most one router to publish its own door
// through instead, named as -relay names one (RelayRouter): a routed game, reached at
// the link the router names wherever this run is (doc/multi-player.md §5.6).
func HostDoors(list string) (bound []link.Endpoint, router string, err error) {
	var binds []string
	for _, target := range strings.Split(list, ",") {
		target = strings.TrimSpace(target)
		if _, ok := RelayRouter(target); !ok {
			binds = append(binds, target)
			continue
		}
		e, _ := link.ParseEndpoint(target)
		switch {
		case e.Name != "":
			return nil, "", errors.New("a router names the game it routes; name the router by its address alone")
		case router != "":
			return nil, "", errors.New("a game is routed through one router")
		}
		router = "vif://" + e.Addr
		if e.TLS {
			router = "vifs://" + e.Addr
		}
	}
	if len(binds) > 0 {
		bound, err = link.Doors(strings.Join(binds, ","))
	}
	return bound, router, err
}

// HostList is the list HostDoors read: each door as it is bound, then the router.
func HostList(bound []link.Endpoint, router string) string {
	list := link.DoorList(bound)
	if router != "" && list != "" {
		return list + "," + router
	}
	return list + router
}

// RelayRouter is the router -relay names with the vif:// scheme, or vifs:// where its
// front door is under TLS, to publish this run's door through rather than an address
// to bind: a door behind a NAT, reached at the router's address (doc/multi-player.md
// §5.6), as a -host door names one too. It returns what the door's tunnel dials,
// vifs:// kept.
func RelayRouter(relay string) (string, bool) {
	if !strings.HasPrefix(relay, "vif://") && !strings.HasPrefix(relay, "vifs://") {
		return "", false
	}
	e, err := link.ParseEndpoint(relay)
	if err != nil || e.Addr == "" {
		return "", false
	}
	if e.TLS {
		return "vifs://" + e.Addr, true
	}
	return e.Addr, true
}

// JoinPlace is which of the places a run kept in a session its join comes back to:
// the zero value the first that waits there, else a new place; New none of them, a
// new identity whose one kept place is given up; Named the one on Slot.
type JoinPlace struct {
	New   bool
	Named bool
	Slot  uint8
}
