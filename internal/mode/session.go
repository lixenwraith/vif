package mode

import (
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/siteapi"
	link "github.com/lixenwraith/vif/pkg/network"
)

// Session is the run's session as its operator acts on it. The Router alone is given
// one, so what holds only the context, a renderer or a bot, reaches none of it. Its
// methods run under the world lock; taking it again deadlocks.
type Session interface {
	hosting
	joining
	accounts
	scenarios
	seats
	players
	journals
	neighbors
	SessionSummary() string
}

// hosting opens this run's game to others.
type hosting interface {
	// Empty authority keeps the run's policy, empty listing its listing. Doors a
	// passphrase gates open after it returns, and the status line says how it went.
	BeginHosting(addr, authority, listing string) error
	// SetPassphrase sets what this run's doors take, the phrase given, one made for
	// "new", which BeginHosting shows as they open, or none for "off"; a run in a
	// session others hold is refused, since that session's doors keep theirs.
	SetPassphrase(phrase string) error
	HostError() error
}

// joining takes the run into a session, and out of one.
type joining interface {
	// Join shows target's door phrase, "" for none, which that door must prove it
	// holds too; without one a door that asks is shown the run's own.
	Join(target, phrase string) error
	// Spectate replaces the run with one that only watches target's session, from
	// the slot named first: it takes no place there.
	Spectate(target string, slot uint8) error
	RequestSession(site string, players, bots int, scenario string) error
	// SiteScenarios is what site offers a requested session to play, as it last
	// listed it, with what to say while there is no list: still asked, or why
	// none came. AskSiteScenarios has it asked off the lock unless an answer stands.
	SiteScenarios(site string) ([]siteapi.SiteScenario, string)
	AskSiteScenarios(site string)
	JoinError() error
	// Leave takes the run out of its session into one of its own, the world as it
	// stands; the run's loop serves it and the status line says how it went.
	Leave() error
	LeaveError() error
	// ResetIdentity has the join this run waits at its gate with give up the place
	// its game kept for the run, so its press joins under a new identity.
	ResetIdentity() error
	ResetIdentityError() error
}

// accounts run against a site's account service in the background and report on the
// status line; a native run keeps the sign-in for the site's front door, a page's
// browser keeps the cookie the site set.
type accounts interface {
	Register(site, name, password string) error
	Login(site, name, password string) error
	Logout(site string) error
}

// scenarios starts a game of another scenario.
type scenarios interface {
	// False means the current scenario can reset without replacing the run.
	ChangeScenario(name string) (bool, error)
	// Scenarios names what ChangeScenario starts by name, and the one running.
	Scenarios() (names []string, current string)
}

// seats is the bots this run holds, and the files it keeps them in.
type seats interface {
	// A solo run opens a session with no listener for its bots. BotError is why
	// AddBot would refuse whatever it is asked, nil when it would try.
	AddBot(graph string) error
	BotError() error
	DropBot(slot int) error
	RemoveBot(id uint64) error
	Bots() []parameter.BotSeat
	// BotFiles runs one of parameter.BotVerbs that keeps bot files, its word first,
	// and returns what it tells the operator, a line each.
	BotFiles(words []string) ([]string, error)
	// BotGraphs names the graphs a seat of this run can play and whose each is
	BotGraphs() []parameter.BotGraph
}

// players is the host's drop of one; who takes part is the world's to say (participants).
type players interface {
	DropPlayer(slot int) error
	RemovePlayer(entity core.Entity) error
}

// journals opens a journal from where the run stands, this instance's with slot -1 or
// else the bot seat's this run holds on slot, and closes one; the run's loop serves
// either once the command has settled and the status line says how it went.
type journals interface {
	StartJournal(slot int) error
	StopJournal(slot int) error
	JournalError() error
	// Journaling is whether this instance records once its asks are served, and
	// JournalSummary names its journal and seats'.
	Journaling() bool
	JournalSummary() string
}

// neighbors is the sessions found on the local network.
type neighbors interface {
	// Nearby keeps the run looking for them a while longer, NearbyError is why this
	// build cannot join one, and ReportNearby says them on the status line once the
	// hosts there had a moment to answer.
	Nearby() []link.Found
	NearbyError(link.Found) error
	ReportNearby()
	// Announce has the run read GameContext.Lan again, which its player just changed.
	Announce()
}
