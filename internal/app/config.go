package app

import (
	"cmp"
	"errors"
	"fmt"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/app/internal/membership"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/input"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// The screen of a run no player sits at where nothing names another (config.BotWidth)
const (
	BotWidth  = config.BotWidth
	BotHeight = config.BotHeight
)

// Mode is config's runtime shape, aliased with its constants for the callers that
// build a Config.
type Mode = config.Mode

const (
	ModePlay     = config.ModePlay
	ModeHeadless = config.ModeHeadless
	ModeReplay   = config.ModeReplay
	ModeScript   = config.ModeScript
	ModeServer   = config.ModeServer
)

// Config, its session half Membership and the PlaceStore that keeps a process's
// places are config's, aliased for the callers that build a Config: cmd/vif from its
// flags, and the Android host and the headless harness with no flag set.
type (
	Config     = config.Config
	Membership = config.Membership
	JoinPlace  = config.JoinPlace
	PlaceStore = config.PlaceStore
)

// The doors -host names, the router -relay names and the words -listing takes, as
// config reads them, for the command line that checks them (config.HostDoors).
var (
	HostDoors   = config.HostDoors
	HostList    = config.HostList
	RelayRouter = config.RelayRouter
)

const (
	ListingPublic  = config.ListingPublic
	ListingPrivate = config.ListingPrivate
)

// runConfig is a run's Config with what the run is built with beside it: host, the
// platform's adapters its caller hands over, and the wiring, which this package
// sets and no caller can. The App keeps it as cfg; its Validate adds the wiring's
// rules to Config's, and its Normalize what the wiring settles.
type runConfig struct {
	Config
	host   Host
	wiring wiring
}

// wiring is what a run is built with beside its Config, none of it a caller's to
// set: what one run hands the next, what a script's, a bot's or a seat's run, a
// replay's copy or a staging world is made with, and what construction settles.
type wiring struct {
	// resumeHost is Run's own: the address this run opens once its clock runs, the
	// -host a player gave or the door a rebuilt coordinator reopens. It is not
	// HostAddress because nothing waits in a startup lobby: guests use the mid-run gate.
	resumeHost string

	// networkConfig is the transport the host or join negotiation prepared.
	networkConfig *link.Config

	// dialed is a :join its session already answered, dialed while the run it
	// replaces played on.
	dialed *membership.JoinDial

	// startScreen says this run is the launch on a host without a start screen of its
	// own, which waits behind the game's (App.startScreen)
	startScreen bool

	// journalCarried says Journal came from the run this one replaces, which was
	// journaling or asked to start: one that fails to open leaves this run
	// unjournaled, not unstarted.
	journalCarried bool

	// left says the run this one replaces ended with its player away (App.left)
	left bool

	// console is the console's lines the run this one replaces listed, and keys the
	// keymap it read (App.keys)
	console []engine.ConsoleLine
	keys    *input.KeyTable

	// log is a secondary runtime's handle: a seat's or a staging world's is tagged,
	// a replay copy's muted until presented. Nil takes the process's or, driven, its own.
	log *vlog.Log

	// borrow is another replay's presentation, whose terminal a replay rebuilt
	// behind its viewer draws on; it has no speakers, since two mixers would open
	// one device.
	borrow *presentationState

	// scriptedSession admits headless network I/O only to a driven run, a script's,
	// a bot's or a seat's (drive), which performs the startup gate and owns wall pacing.
	scriptedSession bool

	// geometryDefaulted records that Normalize supplied Width or Height, which is
	// how a dedicated host tells "size me from the session" apart from "serve
	// exactly this", and a run asked to fit a size its screen may give (fit).
	// Normalize runs more than once, so only the pass that fills a zero sets it.
	geometryDefaulted bool

	// membership is the wiring's session half, which the membership holds.
	membership membership.Wiring
}

// configForJoin applies the host-authored simulation identity to local operator
// options, and the session's -players and -no-cheats to the run's wiring.
func configForJoin(local runConfig, o network.SessionOffer) (runConfig, error) {
	an, err := event.ReadJoinAnchor(o.Anchor)
	if err != nil {
		return runConfig{}, err
	}
	fromAnchor, err := ConfigFromAnchor(an.Anchor)
	if err != nil {
		return runConfig{}, err
	}
	local.Seed = fromAnchor.Seed
	local.Session = fromAnchor.Session
	// The scenario's name is only a hint for the root lookup, which -d skips:
	// ResolveJoinScenario compares digests and fetches the bytes no root here holds.
	// The corpus is not taken at all: what a player types is resolved here, from
	// this machine's roots or -d, and never reconciled with the coordinator.
	if !local.Resources.Embedded {
		local.Resources.NameScenario(fromAnchor.Resources.Scenario)
	}
	// The map latch travels with identity rather than being adopted afterwards: the
	// FSM boots inside New and spawns cursor slot zero at the center of whatever map
	// it finds, so a latch applied later leaves that shared cursor on this
	// terminal's center instead of the session's (D-14, D-11).
	local.MapWidth = fromAnchor.MapWidth
	local.MapHeight = fromAnchor.MapHeight
	local.CropOnResize = fromAnchor.CropOnResize
	local.CellAspect = fromAnchor.CellAspect
	local.LockMap = true
	local.TickInterval = fromAnchor.TickInterval
	local.wiring.membership.SessionPlayers, local.wiring.membership.SessionNoCheats = o.Players, o.NoCheats
	// The session's rate is its host's, a script's or bot's pace included; a
	// harness's manual clock is driven by Tick and takes none.
	if !local.Mode.Driven() || local.wiring.scriptedSession {
		local.TimeScaleSpec = an.Anchor.Speed
	}
	return local, local.Validate()
}

// ValidateWith checks this configuration with s as its session half: a join's,
// before anything is dialed.
func (c runConfig) ValidateWith(s Membership) error {
	c.Membership, c.Journal = s, c.Journal && !s.Watch // the journal ends with the run a viewer's replaces
	return c.Validate()
}

// dialLog is the handle a dial for the run this configures writes through before
// that run exists: its wiring's, a seat's among them, else the process's.
func (c runConfig) dialLog() *vlog.Log {
	if c.wiring.log != nil {
		return c.wiring.log
	}
	return vlog.Default()
}

// Prepare is the resources a dial of s's session builds its world on, settled on
// its preview: this configuration as the session makes it, checked, with the
// session's scenario resolved, and what resolving it said.
func (c runConfig) Prepare(s Membership, pending *network.PendingJoin, preview network.SessionOffer, log *vlog.Log) (resource.Options, membership.JoinScenario, error) {
	c.Membership = s
	var (
		err      error
		scenario membership.JoinScenario
	)
	if c, err = configForJoin(c, preview); err == nil {
		scenario, err = membership.ResolveJoinScenario(log, &c.Config, pending, preview)
	}
	return c.Resources, scenario, err
}

// ApplySettings gives cfg what the settings s, read into store, set of a run, as
// every host starts one: [play] and where a change to it goes, the mixer's period,
// the frame cap in tmux, the files [paths] names, a flag's over vif.toml's, and where a
// process with files keeps its sign-ins and, while [session] says, its places and
// the doors it hosts by, which a dedicated host has none to come back to.
func ApplySettings(cfg *Config, s paths.Settings, store *paths.SettingsStore) {
	cfg.Play, cfg.Settings = s.Play, store
	cfg.AudioBuffer = time.Duration(s.Audio.BufferMs) * time.Millisecond
	cfg.NoTmuxFrameCap = !s.Presentation.TmuxFrameCap
	cfg.Resources.ApplySettings(s, store)
	if !paths.ExternalFiles() {
		return
	}
	cfg.Membership.SignInStore = paths.PrivateFile{Path: paths.SignInsFile()}
	if places := paths.PlacesDir(); s.Session.ResumeAfterRestart && !cfg.Mode.Serves() && places != "" {
		cfg.Membership.PlaceStore, cfg.Membership.DoorStore = paths.PlaceDir{Path: places}, paths.PlaceDir{Path: paths.DoorsDir()}
	}
}

const logShutdownTimeout = 2 * time.Second

// SetupDiagnostics configures the process's log as c says, in the directories the
// settings s name or the state root's, and has a panic write the flight recorder and
// the log before the process ends. Every host calls it, and the shutdown it returns
// once its runs have ended, after App.Close logged what their settings' write met.
func SetupDiagnostics(s paths.Settings, c vlog.Config) (shutdown func()) {
	core.SetCrashHook(vlog.CrashHook)
	vlog.SetCrashFlush(status.CrashFlush) // drains while the sink is still live
	c.Dir, c.JournalDir = s.LogDir(), cmp.Or(s.Paths.Journal, paths.DefaultJournalDir())
	c.Spawn = core.Go // the logger's own panics reach HandleCrash
	vlog.Configure(c)
	return func() { vlog.Shutdown(logShutdownTimeout) }
}

// JoinNotice adds one line, "" for none, to what a run's status line opens with.
func JoinNotice(notice, line string) string {
	switch {
	case notice == "":
		return line
	case line == "":
		return notice
	}
	return notice + "; " + line
}

// restarted is the run next asks for, built on this one's command line, and the
// solo run it plays on as when the session it asks for is not entered: a :join that
// fails after its dial, or a viewer's session that does not come back. Hosting
// resumes after the clock rather than before it: the next run is not waiting for a
// lobby, it is reopening a door its guests are already at.
func (c runConfig) restarted(next *restartRequest) (runConfig, *runConfig) {
	c.Notice, c.wiring.dialed, c.Membership.Bots, c.Play = next.Notice, nil, next.Bots, next.Play
	c.wiring.membership.BotsCarried = c.wiring.membership.BotsCarried || next.Seated
	c.Membership.JoinPlace = next.Place
	c.Membership.Passphrase, c.Membership.PhraseKeys = next.Passphrase, next.PhraseKeys
	c.wiring.membership.Door, c.wiring.membership.KeepsGate = next.Door, next.KeepsGate
	c.Journal, c.wiring.journalCarried = next.Journal, next.Journal
	c.wiring.console, c.wiring.keys, c.wiring.left = next.Console, next.keys, next.left
	if next.Fitted != (screen{}) { // a map fixed to fit keeps its size, whatever the screen is by now
		c.Width, c.Height, c.FitSize = next.Fitted.w, next.Fitted.h, false
	}
	c.wiring.membership.JoinPress, c.Resources.Provided = next.Press, next.provided
	if next.Scenario != "" {
		c.Resources.Scenario, c.Resources.Embedded = next.Scenario, false
	}
	c.Membership.HostAddress, c.wiring.resumeHost = "", next.Host
	if next.Host != "" {
		// The session's, whoever set them: :host's word, or the host it came from
		c.Membership.Migrate, c.wiring.membership.SessionNoCheats = next.Migrate, next.NoCheats
		c.Membership.Listing, c.wiring.membership.Routed = next.Listing, next.Routed
	}
	switch {
	case next.Rejoin:
		if next.Join != "" {
			c.Membership.JoinAddress = next.Join
		}
		if c.Membership.Watch {
			c.Membership.Follow, c.wiring.dialed = next.Follow, next.Dialed
			return c, c.alone() // no place waits for a viewer whose session stays away
		}
	case next.Join == "" && next.Dialed != nil:
		solo := c.alone()
		c.wiring.dialed = next.Dialed
		c.Membership.PassphraseForJoin = c.Membership.PassphraseForJoin && !next.Unasked
		return c, solo
	case next.Join != "":
		solo := c.alone()
		joined, err := membership.Joining(c.Membership, next.Join, next.JoinPhrase)
		if err != nil { // parsed when latched, so a solo run is what is left
			next.Dialed.Abandon(err)
			solo.Notice = "Join failed: " + err.Error()
			return *solo, nil
		}
		if joined.DoorPin = next.DoorPin; next.JoinPhrase != "" {
			joined.PhraseKeys = next.JoinKeys
		}
		if next.Watch {
			// A viewer's run holds nothing of its own: the bots and the journal of the
			// run it replaces end with that run
			joined, c.Journal = membership.Watching(joined, next.Follow), false
		}
		c.Membership, c.wiring.dialed = joined, next.Dialed
		return c, solo
	default:
		// Not following anyone: a run that led its session, one that inherited it
		// and has nobody left, and one that watched it all start over on their own.
		c.Membership.JoinAddress, c.Membership.Watch, c.Membership.DoorPin = "", false, link.DoorPin{}
	}
	return c, nil
}

// alone is c as a run in no session.
func (c runConfig) alone() *runConfig {
	c.Membership.JoinAddress, c.Membership.SessionName, c.Membership.Watch, c.Membership.DoorPin = "", "", false, link.DoorPin{}
	c.wiring.membership.SessionPlayers, c.wiring.membership.SessionNoCheats = 0, false
	return &c
}

// SignInFor is the sign-in the process keeps for target's site, read from store as a
// run's keeper reads it, for a request made before any run is built
func SignInFor(store config.DocumentStore, target string) string {
	return membership.NewSignInKeeper(store).Token(target)
}

// keepSignIns gives the run a sign-in keeper, its start saying sign-ins it could not read.
func (c *runConfig) keepSignIns() {
	c.wiring.membership.SignIns = membership.NewSignInKeeper(c.Membership.SignInStore)
	if err := c.wiring.membership.SignIns.Unread(); err != nil {
		c.Notice = JoinNotice(c.Notice, "Sign-ins not read: "+err.Error())
	}
}

// Normalize is Config's, noting a size it supplied (geometryDefaulted), and gives a
// run with none a place keeper and a sign-in keeper of its own, a peer-link gate its
// reach binds once built, and a phrase it was launched with somewhere to keep its keys.
func (c *runConfig) Normalize() {
	if c.wiring.membership.Places == nil {
		c.wiring.membership.Places = membership.NewPlaceKeeper(c.Membership.PlaceStore)
	}
	if c.wiring.membership.Links == nil {
		c.wiring.membership.Links = &converge.PeerLinkGate{}
	}
	if c.wiring.membership.SignIns == nil {
		c.keepSignIns()
	}
	if c.Membership.Passphrase != "" && c.Membership.PhraseKeys == nil {
		c.Membership.GivePhrase(c.Membership.Passphrase)
	}
	width, height := c.Width, c.Height
	if c.Config.Normalize(); c.Width != width || c.Height != height {
		c.wiring.geometryDefaulted = true
	}
}

// fit reports whether this run takes the size nothing named from its own screen
// (Config.FitSize); a dedicated host takes its first person's (adoptLobbyGeometry)
func (c runConfig) fit() bool {
	return c.FitSize && c.wiring.geometryDefaulted && !c.Mode.Serves()
}

// Validate is Config's with the wiring's rules: what a script's or bot's run may do
// (scriptedSession), and how a browser's bot joins (relay).
func (c runConfig) Validate() error {
	if err := c.Config.Validate(); err != nil {
		return err
	}
	return c.validateWiring()
}

// validateWiring holds the run to the rules its wiring relaxes or adds.
func (c runConfig) validateWiring() error {
	scripted := c.wiring.scriptedSession
	// A browser joins over a session's WebSocket route and nothing else: it has no
	// socket to dial a host:port with, so a link naming a session there is looked up
	// on its site. Its bots dial nothing, joining it in-process.
	if !config.SocketNetwork && c.Membership.JoinAddress != "" && c.wiring.membership.Relay == nil &&
		c.Membership.SessionName == "" {
		if join, _ := link.ParseEndpoint(c.Membership.JoinAddress); join.Scheme != link.SchemeWebSocket {
			return errors.New("a browser cannot dial host:port; join with a session's link")
		}
	}
	if (c.Membership.HostAddress != "" || c.Membership.JoinAddress != "") &&
		c.Mode != ModePlay && !c.Mode.Serves() && !scripted {
		return fmt.Errorf("%s: network sessions require app.RunScript or app.RunBot", c.Mode)
	}
	if c.TimeScaleSpec == "" {
		return nil
	}
	if !scripted {
		if _, ok := engine.ParseScale(c.TimeScaleSpec); !ok {
			return fmt.Errorf("-speed %q is not a ladder rate (1/8 1/4 1/2 1 2 4 8)", c.TimeScaleSpec)
		}
	}
	if scripted && c.TimeScaleSpec == ScriptPaceMax &&
		(c.Membership.HostAddress != "" || c.Membership.JoinAddress != "" || len(c.Membership.Bots) > 0) {
		return errors.New("-speed max cannot pace a session: a script that outruns its peer " +
			"is not simulating the session it is in")
	}
	// A manual clock records a simulation rate and never applies it. An authored
	// script reads the same field as its wall pace, which is a property of the run
	// rather than of the clock; every other driven mode has nothing to do with it.
	switch {
	case c.Mode.OwnsGeometry():
		return nil
	case scripted:
		_, err := scriptPacing(c.Config)
		return err
	case c.Mode.Serves():
		return fmt.Errorf("%s: a dedicated host runs at the session's rate", c.Mode)
	default:
		return fmt.Errorf("%s: the manual clock is driven by Tick, not by a rate", c.Mode)
	}
}
