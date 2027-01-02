package main

import (
	"cmp"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lixenwraith/config"
	"github.com/lixenwraith/config/flags"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/app"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/converge"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/journal"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/manifest"
	"github.com/lixenwraith/vif/internal/mode"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/siteapi"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// Exit codes
const (
	exitFailure  = 1  // a run that ended in an error, or an invocation a rule refused once parsed
	exitUsage    = 2  // a command line that did not parse: a flag unknown, its value refused, a stray word
	exitLogSetup = 73 // EX_CANTCREAT: logging requested but unavailable
	exitRefused  = 76 // EX_PROTOCOL: a session refused the join, saying whether a retry helps
)

// colorModes are the -color words. Auto is the default and means "ask the
// terminal", which is what every run that does not care wants.
const (
	colorAuto = "auto"
	color256  = "256"
	colorTrue = "true"
)

// CLI flags. helpSections describes every one and -h prints it, so no
// registration carries a usage string.
var (
	flagMute     = flag.Bool("mute", true, "")
	flagNoWait   = flag.Bool("nw", true, "")
	flagCheck    = flag.Bool("check", false, "")
	flagSchema   = flag.Bool("schema", false, "")
	flagSpeed    = flag.String("speed", "", "")
	flagTick     = flag.Duration("tick", parameter.GameUpdateInterval, "")
	flagSeed     = flag.Uint64("seed", 0, "")
	flagGUI      = flag.Bool("g", false, "")
	flagCLI      = flag.Bool("cli", false, "")
	flagReplay   = flag.String("replay", "", "")
	flagScript   = flag.String("script", "", "")
	flagHeadless = flag.Bool("headless", false, "")
	flagGames    = flag.Int("games", 0, "")
	flagField    = flag.Bool("field", false, "")
	flagWatch    = flag.Bool("watch", false, "")
	flagHelp     = flag.Bool("h", false, "")
	flagVer      = flag.Bool("version", false, "")

	flagAudioBackend string
	flagConfig       = newConfigFlags()
	flagLogs         = newLogFlags()
	flagSession      sessionFlags
	flagJournal      = newSetFlag(true, parseOutputDirFlag)
	flagMusicWAV     = newSetFlag(true, parseOutputDirFlag)
	flagDev          = newSetFlag(true, parseBoolFlag)
	flagColor        = newSetFlag(false, parseColorFlag)
	flagScale        = newSetFlag(false, parseScaleFlag)

	// settings is vif.toml as the roots of -config-dir resolved it, brought up to
	// this build's, and settingsStore the file it came from and where the run writes
	// it back as [play] changes; settingsNotice is what the start said of it and the
	// keymap, and noticeSaid whether stdout has said it.
	settings       paths.Settings
	settingsStore  *paths.SettingsStore
	settingsNotice string
	noticeSaid     bool
)

func init() {
	flagConfig.register(flag.CommandLine)
	flagLogs.register(flag.CommandLine)
	flagSession.register(flag.CommandLine)
	flag.StringVar(&flagAudioBackend, "ab", "", "")
	flag.StringVar(&flagAudioBackend, "audio-backend", "", "")
	flag.BoolVar(flagHelp, "help", false, "")
	flag.BoolVar(flagGUI, "gui", false, "")
	flag.BoolVar(flagNoWait, "no-wait", true, "")
	flag.StringVar(flagReplay, "r", "", "")
	flag.Var(&flagJournal, "j", "")
	flag.Var(&flagJournal, "journal", "")
	flag.Var(&flagMusicWAV, "mw", "")
	flag.Var(&flagMusicWAV, "music-wav", "")
	flag.Var(&flagDev, "dev", "")
	flag.Var(&flagColor, "color", "")
	flag.Var(&flagScale, "scale", "")
	flag.Bool("maximized", false, "") // read as the key settingsFlags binds each to
	flag.Bool("fullscreen", false, "")
}

func main() {
	// A flag the parser refuses is complain's to say, in its one line and no help after it
	flag.CommandLine.Init(os.Args[0], flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	if err := flag.CommandLine.Parse(botArgs(flag.CommandLine, os.Args[1:])); err != nil {
		complain(err.Error())
		os.Exit(exitUsage)
	}
	if flag.NArg() > 0 { // the parse stopped at it, leaving every later flag unread
		complain(fmt.Sprintf("stray argument %q: vif takes flags alone, and -l, -j, -mw or a true/false flag its value after =, as -l=DIR or -mute=false", flag.Arg(0)))
		os.Exit(exitUsage)
	}
	if *flagHelp {
		// Asked for, so it is output rather than a diagnostic: stdout, exit zero,
		// greppable without redirecting stderr.
		writeUsage(os.Stdout)
		return
	}
	if *flagVer {
		writeVersion(os.Stdout)
		return
	}

	// Every rule holds before anything is written, logged or asked of a site: the
	// flags' own first, which -schema needs alone, then the run's Config once
	// vif.toml has filled it in.
	sessionErr := unreadFlag()
	if sessionErr == nil {
		sessionErr = validateInvocation(*flagReplay, *flagScript, *flagWatch, flagSession)
	}
	var announce []string // told once the run is known to start
	bots := flagSession.botCount()
	if sessionErr == nil && *flagHeadless && (*flagWatch || bots == 0 && *flagReplay == "" || flagSession.serve != "") {
		sessionErr = errors.New("-headless requires -bot or -replay and cannot combine with -watch or -serve")
	}
	if sessionErr == nil && (*flagGames < 0 || *flagGames != 0 && !(*flagHeadless && bots > 0)) {
		sessionErr = errors.New("-games is how many games a -headless -bot run learns from at once, 1 or more")
	}
	if sessionErr == nil && *flagField && !((*flagWatch || *flagHeadless) && bots > 0) {
		sessionErr = errors.New("-field is how a -watch or -headless -bot run plays what its bot learned, teaching it nothing")
	}
	if sessionErr == nil && flagLogs.console && flagLogs.dir.value != "" {
		sessionErr = errors.New("-log-stdout writes the log to stdout, and -l=DIR to a file there; give one")
	}
	if sessionErr == nil && flagSession.cert != "" {
		sessionTLS, sessionErr = flagSession.certificate()
	}
	if sessionErr == nil && flagSession.selfsign {
		if sessionTLS, sessionErr = link.SelfSignedTLS(flagSession.doorHosts()); sessionErr == nil {
			announce = append(announce, fmt.Sprintf("-selfsign: a wss:// door encrypts with a certificate made for this run, %s; a terminal joins it as it is, or pins it with -ca",
				link.Fingerprint(sessionTLS)))
		}
	}
	if sessionErr == nil && flagSession.passphrase == "new" {
		if flagSession.join != "" || flagSession.spectate != "" {
			sessionErr = errors.New("-passphrase new makes a host's passphrase; a joiner gives the host's")
		} else {
			flagSession.passphrase = network.GeneratePassphrase()
			announce = append(announce, fmt.Sprintf("-passphrase: the doors take %s; :session shows it, and a joiner gives it with -passphrase or :join <target> <passphrase>", flagSession.passphrase))
		}
	}
	flag.Visit(func(f *flag.Flag) { // one given empty, as an unset variable leaves it, names no file
		switch {
		case sessionErr != nil:
		case f.Name == "ca" && flagSession.ca == "":
			sessionErr = errors.New("-ca names no file or fingerprint")
		case f.Name == "ca":
			sessionTrust, sessionErr = link.TrustTLS(flagSession.ca)
		case f.Name == "passphrase-file":
			flagSession.passphrase, sessionErr = readPassphrase(flagSession.passphraseFile)
		}
	})
	if sessionErr == nil && flagSession.passphrase != "" {
		sessionErr = network.CheckPassphrase(flagSession.passphrase)
	}
	if sessionErr == nil && flagSession.admit != "" && flagSession.admit != "open" {
		if spec, ok := strings.CutPrefix(flagSession.admit, "ticket:"); ok {
			sessionTickets, sessionErr = network.ParseTicketKeys(spec)
		} else {
			sessionErr = fmt.Errorf("-admit %q: open, or ticket:<key>", flagSession.admit)
		}
	}
	if sessionErr == nil && *flagSchema { // needs nothing of vif.toml
		sessionErr = manifest.Schema(os.Stdout)
	}
	exitOn(sessionErr)
	if *flagSchema {
		return
	}

	// A -bot verb that keeps files reads vif.toml for the scenario and roots it
	// names. Over one that does not read, a verb that keeps no file of vif's answers
	// on the flags alone and says so; one that keeps a file is refused.
	err := loadSettings(false)
	if verb, _ := flagSession.botVerb(); err != nil && (verb == "list" || verb == "export") {
		complain(fmt.Sprintf("%v; -bot %s answers without it", err, verb))
		err = loadSettings(true)
	}
	exitOn(err)
	requested := flagConfig.Scenario // what a -join site is asked for; vif.toml's is this machine's
	cfg := buildConfig()             // once: the page answers its ask of a reset identity once
	if !query() {
		run := cfg
		if *flagScript != "" { // the run plays the size its script names (app.RunScript)
			script, err := journal.LoadScript(*flagScript)
			exitOn(err)
			if script.Width != 0 {
				run.Width, run.Height = script.Width, script.Height
			}
		}
		run.Normalize() // a copy: a run's start tells a size it defaulted by normalizing
		exitOn(run.Validate())
	}
	if !query() && cfg.Mode.Presents() {
		window, asked := opensWindow(settings, settingsStore)
		switch {
		case window && openWindow == nil:
			exitOn(errors.New(asked + ": desktop window unavailable in this build"))
		case window:
			openWindow()
		case windowOnly:
			exitOn(errors.New(asked + ": terminal unavailable in this build"))
		}
	}

	closeLog := setupDiagnostics()

	if err = requestSiteSession(&cfg.Membership, requested); err == nil { // a refused invocation writes nothing
		for _, line := range announce {
			fmt.Fprintln(say(), line)
		}
		if settingsNotice = upgradeOwn(cfg.Resources); settingsNotice != "" {
			vlog.Info("app", "msg", "settings upgraded", "notice", settingsNotice)
		}
		cfg.Notice = settingsNotice
	}
	switch {
	case err != nil:
	case *flagCheck:
		fmt.Fprintln(say(), settingsStore.Checked())
		err = resource.Check(cfg.Resources, say())
	case flagSession.botFiles() != nil:
		err = botFiles(cfg.Resources, flagSession.botFiles())
	case *flagReplay != "" && *flagHeadless:
		sayNotice()
		err = verifyJournal(cfg, *flagReplay)
	case *flagReplay != "":
		err = app.PlayJournal(cfg, presenting(), *flagReplay)
	case *flagScript != "":
		host := platformHost
		if *flagWatch {
			host = presenting()
		} else {
			sayNotice()
		}
		_, err = app.RunScript(cfg, host, *flagScript)
	case (*flagWatch || *flagHeadless) && bots > 0:
		host := platformHost
		graph := cfg.Membership.Bots[0]
		cfg.Membership.Bots = cfg.Membership.Bots[1:]
		if *flagWatch {
			host = presenting()
		} else {
			sayNotice()
			botNotice(cfg, graph)
			if *flagField {
				cfg.Round = func(r bot.Round) { fmt.Fprintln(say(), r) }
			}
		}
		var st bot.Stats
		if st, err = app.RunBot(cfg, host, graph); err == nil && !*flagWatch {
			games := ""
			if st.Games > 1 {
				games = fmt.Sprintf("%d games, ", st.Games)
			}
			fmt.Fprintf(say(), "Bot stopped: %s%d ticks, %d actions, %d rounds, score %.0f\n", games, st.Ticks, st.Injected, st.Rounds, st.Score)
			for _, l := range st.Learn {
				switch {
				case l.Scored > 0:
					fmt.Fprintf(say(), "Bot learned %s: rounds %d of %d, recent %.0f, fielding %.0f over %d\n",
						l.Network, l.Scored, l.Rounds, l.Recent, l.Fielded, l.FieldedRounds)
				case l.Kept:
					fmt.Fprintf(say(), "Bot fielded %s: rounds %d, recent %.0f, fielding %.0f over %d\n",
						l.Network, l.Rounds, l.Recent, l.Fielded, l.FieldedRounds)
				}
			}
		}
	case flagSession.serve != "":
		sayNotice()
		err = app.RunServer(cfg)
	default:
		err = app.Run(cfg, presenting())
	}
	if speakersOff != nil {
		speakersOff()
	}

	shutdownDiagnostics(closeLog)

	if err != nil {
		msg := err.Error()
		if settingsNotice != "" && !noticeSaid {
			msg = settingsNotice + "\n" + msg // the run may have ended before showing it
		}
		complain(msg)
		os.Exit(exitCode(err))
	}
}

// botFiles runs a -bot verb that keeps bot files for the scenario asked, and
// prints what it says
func botFiles(o resource.Options, words []string) error {
	sc, err := resource.LoadScenario(o)
	if err != nil {
		return err
	}
	lines, err := resource.BotFiles(o, sc, words)
	for _, line := range lines {
		fmt.Fprintln(say(), line)
	}
	return err
}

// exitOn ends an invocation err refuses before it has started anything, a log or a
// window, that would need closing.
func exitOn(err error) {
	if err != nil {
		complain(err.Error())
		os.Exit(exitFailure)
	}
}

// query reports an invocation that answers and exits, running nothing: -check or a
// -bot verb that keeps files. -schema has answered and gone before anything asks.
func query() bool {
	return *flagCheck || flagSession.botFiles() != nil
}

// loadSettings reads the settings and their store, the flags over them: vif.toml
// from the roots, or a page's own store; with none, as -no-config asks, an empty
// one kept in memory, so no file or site storage is read or written.
func loadSettings(none bool) (err error) {
	kept := pageSettings
	if none || flagConfig.NoConfig {
		kept, pageNotice = new(config.Memory), ""
	}
	settings, settingsStore, err = paths.LoadSettings(flagConfig.Dir, kept, flagSettings)
	return err
}

// drawnFlags are the flags only a run that draws reads: where it draws, its
// window's state and scale, and its sound
var drawnFlags = []string{"g", "gui", "cli", "maximized", "fullscreen", "scale", "mute"}

// unreadFlag refuses a flag given that the invocation never reads: a query reads
// its own and, but -schema, the configuration flags, the log's and -dev; a replay
// plays its journal's session alone, so reads no session flag; a run that draws
// nothing, headless, a dedicated host's or a script's unwatched, no drawnFlags; one
// that joins nothing and takes no :host, a dedicated host's or a headless bot's, no -ca.
func unreadFlag() error {
	var group flag.FlagSet // what a query reads beside its own flag; of a replay, what it does not
	asked, own, undrawn, undialed := "", "", "", ""
	switch {
	case *flagSchema:
		asked, own = "-schema", "schema"
	case *flagCheck:
		asked, own = "-check", "check"
	case flagSession.botFiles() != nil:
		asked, own = "-bot "+flagSession.botFiles()[0], "bot"
	case *flagWatch: // draws, as a replay not headless does
	case *flagHeadless:
		if undrawn = "-headless"; flagSession.join == "" && *flagScript == "" { // a script may :host
			undialed = "-headless without -join"
		}
	case flagSession.serve != "":
		undrawn, undialed = "-serve", "-serve"
	case *flagScript != "":
		undrawn = "-script without -watch"
	}
	switch {
	case own == "schema":
	case own != "":
		newConfigFlags().register(&group)
		newLogFlags().register(&group)
		group.Bool("dev", false, "")
	case *flagReplay != "":
		new(sessionFlags).register(&group)
	}
	var err error
	flag.Visit(func(f *flag.Flag) {
		listed := group.Lookup(f.Name) != nil
		switch {
		case err != nil:
		case own != "" && f.Name != own && !listed:
			err = fmt.Errorf("%s answers and exits, reading no -%s", asked, f.Name)
		case own == "" && listed:
			err = fmt.Errorf("-replay plays its journal's session alone, reading no -%s", f.Name)
		case own == "" && undrawn != "" && slices.Contains(drawnFlags, f.Name):
			err = fmt.Errorf("%s draws nothing, reading no -%s", undrawn, f.Name)
		case own == "" && undialed != "" && f.Name == "ca":
			err = fmt.Errorf("%s dials no door over TLS, reading no -ca", undialed)
		}
	})
	return err
}

// exitCode is a returned error's code. A refused join has its own: its reason
// already says whether a retry helps, so a launcher shows it without offering one.
func exitCode(err error) int {
	var refused *network.Refusal
	if errors.As(err, &refused) {
		return exitRefused
	}
	return exitFailure
}

// verifyJournal reports what a headless replay reproduced; leaving the run is the error.
func verifyJournal(cfg app.Config, path string) error {
	st, err := app.VerifyJournal(cfg, path)
	if err != nil {
		return err
	}
	fmt.Fprintf(say(), "Replay verified to run %d tick %d: %d records, %d worlds written, %d digests reproduced\n",
		st.End.Run, st.End.Tick, st.Injected, st.Installed, st.Digests)
	return nil
}

// upgradeOwn brings the player's own vif.toml and their keymap in o up to this
// build's, once, unless the invocation is a query, and returns the status line
// saying what the start found of them (paths.SettingsStore.Upgrade).
func upgradeOwn(o resource.Options) string {
	if query() {
		return ""
	}
	return app.JoinNotice(app.JoinNotice(pageNotice, settingsStore.Upgrade()), resource.UpgradeKeymap(o))
}

// sayNotice prints what the start changed for a run that draws nothing, which has
// no status line to open with it
func sayNotice() {
	if settingsNotice != "" {
		fmt.Fprintln(say(), settingsNotice)
		noticeSaid = true
	}
}

// botNotice says what a headless bot run is doing, since it draws nothing: solo it
// plays until its graph quits, in as many games as it learns from at once, and
// hosting it waits in the lobby for players.
func botNotice(cfg app.Config, spec string) {
	name, games, err := app.BotRun(cfg, spec)
	// A joining run's bot is named by the session's scenario once it is in
	who := strings.TrimSpace("Bot " + cmp.Or(name, spec))
	switch {
	case err != nil: // RunBot refuses the graph or the count, and says so
	case cfg.Membership.HostAddress != "":
		fmt.Fprintf(say(), "%s hosting %s (headless); Ctrl-C stops it\n", who, cfg.Membership.HostAddress)
	case cfg.Membership.JoinAddress != "":
		fmt.Fprintf(say(), "%s joining %s (headless); Ctrl-C stops it\n", who, cfg.Membership.JoinAddress)
	case games > 1:
		fmt.Fprintf(say(), "%s running headless in %d games; Ctrl-C stops it\n", who, games)
	default:
		fmt.Fprintf(say(), "%s running headless; Ctrl-C stops it\n", who)
	}
}

// requestSiteSession has m join, in place of a -join naming a site, the link of a
// session that site creates for this player.
func requestSiteSession(m *app.Membership, scenario string) error {
	site, err := link.ParseEndpoint(flagSession.join)
	if err != nil || site.Scheme != link.SchemeSite {
		return nil
	}
	fmt.Fprintf(say(), "requesting a session from %s\n", site.Addr)
	var signIn string
	if paths.ExternalFiles() {
		signIn = app.SignInFor(paths.PrivateFile{Path: paths.SignInsFile()}, site.Addr) // the run's start says a file not read
	}
	// The session's own bots are the menu's to ask for: -bot here seats this player's
	target, pin, err := siteapi.RequestSession(site.Addr, flagSession.players, 0, scenario, signIn)
	if err != nil {
		return fmt.Errorf("-join %s: %w", site.Addr, err)
	}
	join := endpoint(target)
	m.JoinAddress, m.SessionName, m.DoorPin = join.Dialable(), join.Name, pin
	fmt.Fprintf(say(), "joining %s, the link others join by\n", target)
	return nil
}

// setupDiagnostics sets up the log as every host does, starts a log session if any
// log flag was given and runtime capture if enabled, before the terminal enters the
// alternate screen, and returns what closes the log. A log session asked for that
// cannot start is fatal here: reported at exit, a supervised process would have
// played a whole session unlogged.
func setupDiagnostics() (closeLog func()) {
	closeLog = app.SetupDiagnostics(settings, vlog.Config{Level: flagLogs.level.value,
		Scope: flagLogs.scope.value, SessionID: flagLogs.session.value, Console: flagLogs.console})

	if flagLogs.enabled() {
		path, err := vlog.Start()
		if err != nil {
			// Fatal rather than degraded: logging was asked for, and a run that
			// cannot write it has no way to say so afterwards.
			complain("-l: " + err.Error())
			os.Exit(exitLogSetup)
		}
		fmt.Fprintf(say(), "logging enabled: %s (level %s, scope %s)\n",
			path, vlog.LevelName(), vlog.ScopeString(vlog.Scopes()))
	}

	if flagDev.valueOr(core.RaceEnabled) {
		path, err := core.CaptureStderr(settings.LogDir())
		if err != nil {
			complain("runtime capture disabled: " + err.Error())
			return closeLog
		}
		reason := "-dev"
		if !flagDev.set {
			reason = "race build"
		}
		fmt.Fprintf(say(), "runtime capture: %s (%s)\n", path, reason)
		vlog.Info("app", "msg", "runtime capture started",
			"path", path, "reason", reason, "race", core.RaceEnabled)
		core.StartStderrDrain(parameter.DevDrainInterval, logRuntimeReport)
	}
	return closeLog
}

// shutdownDiagnostics drains what the runtime wrote, closes the logger, then
// hands fd 2 back so late runtime output reaches the restored terminal. Journal
// paths go where the launch notices do (say), never into the capture fd 2 still
// feeds here.
func shutdownDiagnostics(closeLog func()) {
	core.StopStderrDrain()
	core.DrainStderr(logRuntimeReport) // last blocks, while the sink lives

	closeLog()

	for _, j := range vlog.Journals() {
		path := j.Path()
		if n := j.Dropped(); n > 0 {
			path += fmt.Sprintf(" (records lost: %d)", n)
		}
		fmt.Fprintf(say(), "replay journal: %s\n", path)
	}
	if path := core.CloseCapture(); path != "" && core.CaptureCount() > 0 {
		complain(fmt.Sprintf("runtime output captured: %s (%d report(s))", path, core.CaptureCount()))
	}
}

// logRuntimeReport records a pointer to one captured block
// Error level so the scope mask never filters a race or fatal report
func logRuntimeReport(r core.RuntimeReport) {
	vlog.Error("race", "msg", "runtime report",
		"kind", r.Kind,
		"path", r.Path,
		"offset", r.Offset,
		"bytes", r.Bytes,
		"lines", r.Lines,
		"head", r.Head,
		"at", r.At)
	status.Trigger(status.TrigRace)
}

// platformHost is the build's platform host, empty on the terminal: openWindow makes
// it the desktop window (nil for none, where windowByDefault the window is auto's,
// windowOnly with no terminal). A browser keeps its settings, places and bots'
// learning in pageSettings, pagePlaces and pagePopulations; pageNotice, pageProgress
// and pageJoinsNew say what its start and its page show.
var (
	platformHost                app.Host
	openWindow                  func()
	windowByDefault, windowOnly bool
	pageSettings                config.Store
	pageNotice                  string
	pagePlaces                  app.PlaceStore
	pageJoinsNew                func() bool
	pagePopulations             resource.Populations
	pageProgress                resource.Progress
	sessionTLS, sessionTrust    *tls.Config // -cert and -key or -selfsign, and -ca, read once validated
	sessionTickets              [][]byte    // the router's public keys -admit ticket names
)

// complain says why the run ends before or after its screen: on stderr, or in a
// box where a build has no console to say it on
var complain = func(msg string) { fmt.Fprintln(os.Stderr, msg) }

// say is where the program's own lines go: stdout, but stderr where stdout carries
// the log (-log-stdout), so each stream holds one kind of thing
func say() io.Writer {
	if flagLogs.console {
		return core.Stderr()
	}
	return os.Stdout
}

// speakersOn gives a presenting run the build's own speakers; speakersOff closes them
var speakersOn, speakersOff func()

// presenting is the platform host of a run that presents: the build's own speakers
// open only here, so a run that draws nothing holds no stream
func presenting() app.Host {
	if speakersOn != nil {
		speakersOn()
	}
	return platformHost
}

// buildConfig translates parsed flags into the runtime configuration
func buildConfig() app.Config {
	cfg := app.Config{
		AudioBackend:  flagAudioBackend,
		Resources:     flagConfig.Options,
		StatTicks:     flagLogs.stat.value,
		RecTicks:      flagLogs.rec.value,
		TimeScaleSpec: *flagSpeed,
		TickInterval:  *flagTick,
		Seed:          *flagSeed,
		Games:         *flagGames,
		Field:         *flagField,
		Journal:       flagJournal.set,
		Membership: app.Membership{
			SessionName:  flagSession.name,
			Participants: flagSession.players,
		},
	}
	cfg.Resources.Populations = pagePopulations
	cfg.Resources.Progress = pageProgress
	// Each run is validated in the mode it runs.
	switch {
	case *flagWatch:
		cfg.Mode = app.ModeScript
	case *flagHeadless || *flagScript != "":
		cfg.Mode = app.ModeHeadless
	case *flagReplay != "":
		cfg.Mode = app.ModeReplay
	case flagSession.serve != "":
		cfg.Mode = app.ModeServer
	}

	// Validated in validateInvocation; a link's name overrides nothing, because a
	// joiner has no -name of its own. A spectator dials as a joiner does.
	watched, follow, _ := flagSession.spectated()
	if target := cmp.Or(flagSession.join, watched); target != "" {
		join := endpoint(target)
		cfg.Membership.JoinAddress = join.Dialable()
		cfg.Membership.SessionName = cmp.Or(join.Name, cfg.Membership.SessionName)
		cfg.Membership.Watch, cfg.Membership.Follow = watched != "", follow
		cfg.Membership.JoinPlace, _ = flagSession.joinPlace()
		if flagSession.place == "" && watched == "" && pageJoinsNew != nil && pageJoinsNew() {
			cfg.Membership.JoinPlace = app.JoinPlace{New: true}
		}
		if join.Scheme == link.SchemeSite {
			cfg.Membership.Participants = 0 // -players is what the site is asked to seat (requestSiteSession)
		}
	}
	cfg.Membership.Spectators, _ = flagSession.audience()
	cfg.Membership.HostAddress, cfg.Membership.Listing = doorList(flagSession.host), flagSession.listing
	cfg.Membership.ListenAddress = endpoint(flagSession.listen).Addr
	cfg.Membership.RelayAddress = relayTarget(flagSession.relay)
	cfg.Membership.TLS, cfg.Membership.Trust = sessionTLS, sessionTrust
	cfg.Membership.Passphrase = flagSession.passphrase
	cfg.Membership.PassphraseForJoin = flagSession.passphrase != "" && cfg.Membership.JoinAddress != ""
	cfg.Membership.TicketKeys = sessionTickets

	cfg.ProbeAddress, cfg.Lifetime = flagSession.probe, flagSession.lifetime() // a -serve run's; Validate refuses them elsewhere
	if flagSession.serve != "" {
		cfg.Membership.HostAddress = doorList(flagSession.serve)
	}
	// A session ends with its host unless the host asks for it to move: migrating
	// shares the address of each guest that may take it over, which nobody is
	// signed up for by a default.
	cfg.Membership.Migrate = flagSession.authority == authorityMigrate
	cfg.Membership.NoCheats = flagSession.noCheats
	cfg.Membership.SlowPolicy = &flagSession.slow
	cfg.Membership.ShedPolicy = &flagSession.shed
	if cfg.FitSize = flagSession.size == sizeFit; flagSession.size != "" && !cfg.FitSize {
		cfg.Width, cfg.Height, _ = parseSize(flagSession.size) // validated in validateInvocation
	}
	cfg.Membership.Bots, _ = app.BotSpecs(flagSession.botSpec())

	// A page keeps its places for its tab; a terminal or a window keeps them as
	// Android does (app.ApplySettings)
	cfg.Membership.PlaceStore = pagePlaces
	app.ApplySettings(&cfg, settings, settingsStore)
	cfg.MusicWAV = musicWAVDir()

	switch flagColor.value {
	case colorTrue:
		cfg.ColorMode, cfg.ColorModeSet = terminal.ColorModeTrueColor, true
	case color256:
		cfg.ColorMode, cfg.ColorModeSet = terminal.ColorMode256, true
	}
	// colorAuto leaves ColorModeSet false, which is the terminal deciding.

	return cfg
}

// musicWAVDir is where -mw records the music, "" when it was not asked for: the
// directory vif.toml names, -mw=DIR's over the file's.
func musicWAVDir() string {
	if !flagMusicWAV.set {
		return ""
	}
	return cmp.Or(settings.Paths.Music, paths.DefaultMusicDir())
}

// settingsFlags names the key of vif.toml each flag that defaults from it sets, as
// given; -mute, -nw, -g, -cli, -l, -j and -mw say theirs another way (flagSettings).
var settingsFlags = map[string]string{"config-dir": "paths.root",
	"s": "paths.scenario", "config-scenario": "paths.scenario",
	"f": "paths.content", "config-content": "paths.content",
	"k": "paths.keymap", "config-keymap": "paths.keymap",
	"maximized": "presentation.maximized", "fullscreen": "presentation.fullscreen",
	"spectate-domain": "play.spectate_domain"}

// flagSettings sets each key a flag given names over vif.toml's for this run, never
// to be written: settingsFlags' as given, then -mute both channels off, -nw no wait,
// -g the window or the terminal and -cli the terminal, and the directory -l, -j or
// -mw names. Binding goes first, as it replaces what the command line set.
func flagSettings(c *config.Config) error {
	if err := c.BindFlags(flags.Of(flag.CommandLine), settingsFlags); err != nil {
		return err
	}
	values := make(map[string]any)
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "mute":
			values["play.sfx"], values["play.music"] = !*flagMute, !*flagMute
		case "nw", "no-wait":
			values["play.wait"] = !*flagNoWait
		case "g", "gui":
			values["presentation.window"] = paths.WindowTerminal
			if *flagGUI {
				values["presentation.window"] = paths.WindowDesktop
			}
		}
	})
	if *flagCLI {
		values["presentation.window"] = paths.WindowTerminal
	}
	for key, dir := range map[string]string{"paths.log": flagLogs.dir.value, "paths.journal": flagJournal.value, "paths.music": flagMusicWAV.value} {
		if dir != "" {
			values[key] = dir
		}
	}
	return c.SetAll(config.SourceCLI, values)
}

// opensWindow is whether a run that presents opens the desktop window, as the
// settings s, read into h, say in [presentation] window, auto where the build draws
// by default, and what asked for the place, which a build without it names.
func opensWindow(s paths.Settings, h *paths.SettingsStore) (bool, string) {
	word, asked := s.Presentation.Window, cmp.Or(h.File, paths.SettingsFile)+": presentation.window"
	if from, _ := h.Config.SourceOf("presentation.window"); from == config.SourceCLI { // -g given, or -cli
		asked = "-g=false"
		if *flagCLI {
			asked = "-cli"
		} else if word == paths.WindowDesktop {
			asked = "-g"
		}
	}
	return word == paths.WindowDesktop || word == paths.WindowAuto && windowByDefault, asked
}

// configFlags groups every runtime file override. Short flags remain for
// compatibility; config-* aliases make the family discoverable in CLI help.
type configFlags struct{ resource.Options }

func newConfigFlags() *configFlags { return &configFlags{} }

func (f *configFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.Dir, "config-dir", "", "")
	fs.StringVar(&f.Music, "config-music", "", "")
	fs.StringVar(&f.Sounds, "config-sounds", "", "")

	for _, alias := range []struct {
		short, long string
		into        *string
	}{
		{"s", "config-scenario", &f.Scenario},
		{"f", "config-content", &f.Content},
		{"k", "config-keymap", &f.Keymap},
	} {
		fs.StringVar(alias.into, alias.short, "", "")
		fs.StringVar(alias.into, alias.long, "", "")
	}

	fs.BoolVar(&f.Embedded, "d", false, "")
	fs.BoolVar(&f.Embedded, "config-embedded", false, "")
	fs.BoolVar(&f.NoConfig, "no-config", false, "")
}

// sessionFlags expose startup hosting/joining and the cap a later :host inherits.
type sessionFlags struct {
	host       string
	join       string
	serve      string
	probe      string
	size       string
	players    int
	bot        string
	authority  string
	noCheats   bool
	listen     string
	relay      string
	listing    string // how the site lists a game a -host router routes: public, or private as none says
	cert, key  string
	selfsign   bool
	ca         string
	passphrase string
	admit      string

	// passphraseFile names the file holding a host's passphrase, kept off the
	// command line; main reads it into passphrase once the flags hold
	passphraseFile string

	// spectate is the session a run only watches and, after a space, the slot it
	// looks from first, as :spectate takes them; spectators is how many a hosted
	// session feeds at once, a count kept as given so that none given is the default,
	// and domain what it shows them over [play]'s (flagSettings).
	spectate   string
	place      string
	spectators string
	domain     spectateDomain

	// slow is the eviction policy a host applies to a participant that cannot keep
	// up, and shed what it drops when it cannot keep its own tick; see
	// converge.SlowPolicy and converge.ShedPolicy.
	slow converge.SlowPolicy
	shed converge.ShedPolicy

	// name is what a host answers to when one address serves several sessions. A
	// joiner carries it in the -join target rather than here, because a player is
	// given one link and not two things to type.
	name string

	// firstJoin, empty and drain bound an allocated session's life. They are zero
	// on an interactively started host, which is supervised by the person who
	// started it, and set by a deployment whose sessions are created on a player's
	// behalf and have nobody to notice that nobody came.
	firstJoin time.Duration
	empty     time.Duration
	drain     time.Duration
}

// lifetime is the policy these flags describe.
func (f sessionFlags) lifetime() lifecycle.Policy {
	return lifecycle.Policy{FirstJoin: f.firstJoin, Empty: f.empty, Drain: f.drain}
}

func (f *sessionFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.host, "host", "", "")
	fs.StringVar(&f.join, "join", "", "")
	fs.StringVar(&f.spectate, "spectate", "", "")
	fs.StringVar(&f.place, "place", "", "")
	fs.StringVar(&f.spectators, "spectators", "", "")
	fs.Var(&f.domain, "spectate-domain", "")
	fs.StringVar(&f.name, "name", "", "")
	fs.StringVar(&f.serve, "serve", "", "")
	fs.StringVar(&f.cert, "cert", "", "")
	fs.StringVar(&f.key, "key", "", "")
	fs.BoolVar(&f.selfsign, "selfsign", false, "")
	fs.StringVar(&f.ca, "ca", "", "")
	fs.StringVar(&f.passphrase, "passphrase", "", "")
	fs.StringVar(&f.passphraseFile, "passphrase-file", "", "")
	fs.StringVar(&f.admit, "admit", "", "")
	fs.StringVar(&f.probe, "probe", "", "")
	fs.StringVar(&f.size, "size", "", "")
	fs.DurationVar(&f.firstJoin, "first-join", 0, "")
	fs.DurationVar(&f.empty, "empty", 0, "")
	fs.DurationVar(&f.drain, "drain", 0, "")
	fs.IntVar(&f.players, "players", 0, "")
	fs.StringVar(&f.bot, "bot", "", "")
	fs.StringVar(&f.listen, "listen", "", "")
	fs.StringVar(&f.relay, "relay", "", "")
	fs.StringVar(&f.listing, "listing", "", "")
	fs.DurationVar(&f.slow.Window, "slow-window", parameter.NetworkSlowWindow, "")
	fs.Float64Var(&f.slow.LatePerSecond, "slow-late", parameter.NetworkSlowLatePerSecond, "")
	fs.Float64Var(&f.slow.BytesPerSecond, "slow-bytes", parameter.NetworkSlowBytesPerSecond, "")
	f.shed.Share = parameter.NetworkShedShare
	fs.DurationVar(&f.shed.Window, "shed-window", parameter.NetworkShedWindow, "")
	fs.StringVar(&f.authority, "authority", "", "")
	fs.BoolVar(&f.noCheats, "no-cheats", false, "")
}

// spectateDomain is -spectate-domain, a parameter.SpectateDomains word, refused at
// parse where it is none, so the refusal names the flag
type spectateDomain string

func (d *spectateDomain) String() string { return string(*d) }

func (d *spectateDomain) Set(word string) error {
	if !slices.Contains(parameter.SpectateDomains[:], word) {
		return fmt.Errorf("not %q or %q", parameter.SpectateDomainShared, parameter.SpectateDomainPlayer)
	}
	*d = spectateDomain(word)
	return nil
}

// authorityMigrate and authorityHost are the two -authority words, the ones
// :host takes.
const (
	authorityMigrate = app.AuthorityMigrate
	authorityHost    = app.AuthorityHost
)

// certificate is what a wss:// door serves, -cert's chain and -key's key.
func (f sessionFlags) certificate() (*tls.Config, error) {
	var key []byte
	cert, err := os.ReadFile(f.cert)
	if err == nil && f.key != "" {
		key, err = os.ReadFile(f.key)
	}
	var served *tls.Config
	if err == nil || errors.Is(err, errors.ErrUnsupported) { // a browser has no files, and LoadTLS says so
		served, err = link.LoadTLS(cert, key)
	}
	if err != nil {
		return nil, fmt.Errorf("certificate %s: %w", f.cert, err)
	}
	return served, nil
}

func (f sessionFlags) validateInvocation() error {
	if f.authority != "" && f.authority != authorityMigrate && f.authority != authorityHost {
		return fmt.Errorf("-authority %q is not %q or %q", f.authority, authorityMigrate, authorityHost)
	}
	if f.authority != "" && f.host == "" && f.serve == "" {
		return fmt.Errorf("-authority is the policy a host sets for its session; a guest adopts the one it is offered")
	}
	if f.spectate != "" && (f.host != "" || f.join != "" || f.serve != "") {
		return fmt.Errorf("-spectate only watches a session; it does not combine with -host, -join or -serve")
	}
	if _, err := f.joinPlace(); err != nil {
		return err
	}
	if _, _, err := f.spectated(); err != nil {
		return err
	}
	if _, err := f.audience(); err != nil {
		return err
	}
	if f.key != "" && f.cert == "" {
		return fmt.Errorf("-key is the key of a -cert certificate")
	}
	if f.selfsign && f.cert != "" {
		return fmt.Errorf("-selfsign makes a certificate for this run; -cert names one")
	}
	switch verb, rest := f.botVerb(); {
	case verb == "drop":
		return errors.New("-bot drop takes a bot out of a run: :bot drop <slot> there")
	case verb == "add" && len(rest) > 1:
		return errors.New("usage: -bot " + parameter.BotUsage(verb))
	}
	if _, err := app.BotSpecs(f.botSpec()); err != nil {
		return err
	}
	if f.name != "" && (f.join != "" || (f.host == "" && f.serve == "")) {
		return fmt.Errorf("-name is what a host answers to; a joiner names the session in its -join target")
	}
	if err := validSessionName(f.name); err != nil {
		return fmt.Errorf("-name: %w", err)
	}
	if f.passphrase != "" && f.passphraseFile != "" {
		return errors.New("-passphrase and -passphrase-file each give the passphrase; give one")
	}
	if f.passphraseFile != "" && f.host == "" && f.serve == "" {
		return errors.New("-passphrase-file gives the passphrase a -host or -serve door takes; a joiner gives the host's with -passphrase")
	}
	if (f.passphrase != "" || f.passphraseFile != "") && strings.HasPrefix(f.admit, "ticket:") {
		return errors.New("-passphrase and -admit ticket: are two ways in, either admitting alone; a door takes one")
	}
	for _, n := range []struct {
		flag  string
		value float64
	}{{"-slow-window", f.slow.Window.Seconds()}, {"-slow-late", f.slow.LatePerSecond}, {"-slow-bytes", f.slow.BytesPerSecond}, {"-shed-window", f.shed.Window.Seconds()}} {
		if !(n.value >= 0 && n.value <= math.MaxFloat64) {
			return fmt.Errorf("%s takes a finite number, 0 or more", n.flag)
		}
	}
	router := ""
	for _, a := range []struct{ flag, target string }{{"-host", f.host}, {"-serve", f.serve}} {
		if a.target == "" {
			continue
		}
		doors, routes, err := app.HostDoors(a.target)
		for _, d := range doors {
			if d.Secure() && f.cert == "" && !f.selfsign {
				err = errors.New("a wss:// door serves a certificate; give one with -cert or make one with -selfsign")
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", a.flag, err)
		}
		router = cmp.Or(router, routes)
	}
	if f.listing != "" && router == "" {
		return errors.New("-listing lists the game a router routes, and -host names no router, vif:// or vifs://")
	}
	watched, _, _ := f.spectated()
	for _, a := range []struct {
		flag, target string
		binds        bool
	}{{"-join", f.join, false}, {"-spectate", watched, false}, {"-listen", f.listen, true}, {"-relay", f.relay, true}} {
		if a.target == "" {
			continue
		}
		e, err := link.ParseEndpoint(a.target)
		// -relay naming a router, vif:// or vifs://, publishes the door through it
		// rather than binding one, so it is a dial's shape.
		_, router := app.RelayRouter(a.target)
		router = router && a.flag == "-relay"
		switch {
		case err != nil:
		case a.flag == "-spectate" && e.Scheme == link.SchemeSite:
			err = errors.New("a site makes sessions to join; spectate one by its own link")
		case a.flag == "-join" && e.Scheme == link.SchemeSite && f.passphrase != "":
			err = errors.New("a session a site makes takes no passphrase; join with none")
		case a.binds && e.Name != "":
			err = errors.New("a bound address names no session; a host answers to -name")
		case a.binds && e.Scheme == link.SchemeWebSocket:
			err = errors.New("participants link to each other over tcp")
		case router:
		case a.binds:
			err = e.Listenable()
		case e.Name != "":
			err = validSessionName(e.Name)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", a.flag, err)
		}
	}
	if (f.listen != "" || f.relay != "") && f.join == "" {
		return fmt.Errorf("-listen and -relay describe a participant that joined a session; a host already binds one")
	}
	if f.serve != "" && (f.host != "" || f.join != "") {
		return fmt.Errorf("-serve is a host of its own; it does not combine with -host or -join")
	}
	if f.size != "" && f.size != sizeFit {
		if _, _, err := parseSize(f.size); err != nil {
			return err
		}
	}
	if f.size != "" && f.spectate != "" {
		return errors.New("-size sizes the map a run plays; a spectator watches its session's")
	}
	return nil
}

// passphraseFileMax bounds a -passphrase-file, which holds one line.
const passphraseFileMax = 4 << 10

// readPassphrase is the passphrase the file at path holds, its one line, read as
// the router reads a key file (paths.ReadSecret)
func readPassphrase(path string) (string, error) {
	if path == "" {
		return "", errors.New("-passphrase-file names no file")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("-passphrase-file: %w", err)
	}
	data, err := paths.ReadSecret(path, passphraseFileMax)
	if err != nil {
		return "", fmt.Errorf("-passphrase-file %w", err)
	}
	phrase, ended := strings.CutSuffix(string(data), "\n")
	if ended {
		phrase = strings.TrimSuffix(phrase, "\r")
	}
	switch {
	case phrase == "":
		return "", fmt.Errorf("-passphrase-file %s: holds no passphrase", path)
	case strings.ContainsAny(phrase, "\r\n"):
		return "", fmt.Errorf("-passphrase-file %s: a passphrase is one line", path)
	}
	return phrase, nil
}

// joinPlace is the place -place has a -join ask its session for: new, a new
// player's, or the slot of a place this user kept there.
func (f sessionFlags) joinPlace() (app.JoinPlace, error) {
	switch {
	case f.place == "":
		return app.JoinPlace{}, nil
	case f.join == "":
		return app.JoinPlace{}, errors.New("-place names the place a -join comes back to")
	case strings.EqualFold(f.place, "new"):
		return app.JoinPlace{New: true}, nil
	}
	slot, err := mode.ParsePlayerSlot(f.place)
	if err != nil {
		return app.JoinPlace{}, fmt.Errorf("-place: new, or %w", err)
	}
	return app.JoinPlace{Named: true, Slot: uint8(slot)}, nil
}

// spectated is -spectate's session and the slot looked from first, the first when
// it names none.
func (f sessionFlags) spectated() (target string, slot uint8, err error) {
	switch parts := strings.Fields(f.spectate); len(parts) {
	case 0:
	case 1, 2:
		target = parts[0]
		if len(parts) == 2 {
			n, err := mode.ParsePlayerSlot(parts[1])
			if err != nil {
				return "", 0, fmt.Errorf("-spectate: %w", err)
			}
			slot = uint8(n)
		}
	default:
		err = errors.New("-spectate takes a session's address and, after it, one slot")
	}
	return target, slot, err
}

// audience is -spectators as the configuration keeps it: zero for the default when
// the flag is not given, and a negative count for a 0 that takes none.
func (f sessionFlags) audience() (int, error) {
	if f.spectators == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(f.spectators)
	if err != nil || n < 0 || n > parameter.FeedAudienceMax {
		return 0, fmt.Errorf("-spectators %q is not a count from 0 to %d", f.spectators, parameter.FeedAudienceMax)
	}
	return cmp.Or(n, -1), nil
}

// endpoint is a target validateInvocation has already parsed; "" is the zero value.
func endpoint(target string) link.Endpoint {
	e, _ := link.ParseEndpoint(target)
	return e
}

// relayTarget keeps -relay's router as given, vif:// or vifs://, a router to publish
// the door through rather than an address to bind (doc/multi-player.md §5.6).
func relayTarget(target string) string {
	if _, ok := app.RelayRouter(target); ok {
		return target
	}
	return endpoint(target).Addr
}

// doorList is a host's doors and router as validateInvocation read them; "" binds none.
func doorList(target string) string {
	if target == "" {
		return ""
	}
	doors, router, _ := app.HostDoors(target)
	return app.HostList(doors, router)
}

// doorHosts are the hosts the wss:// doors of -host and -serve name, which a
// certificate made for the run is issued to.
func (f sessionFlags) doorHosts() []string {
	var hosts []string
	for _, target := range []string{f.host, f.serve} {
		doors, _, _ := app.HostDoors(target)
		for _, d := range doors {
			if u, err := url.Parse(d.Addr); err == nil && d.Secure() && u.Hostname() != "" {
				hosts = append(hosts, u.Hostname())
			}
		}
	}
	return hosts
}

// validSessionName holds a name to what a URL path, a Kubernetes object name and a
// routing table all accept, which is the same set the fleet's session IDs use.
func validSessionName(name string) error {
	if len(name) > network.MaxSessionName {
		return fmt.Errorf("session name %q is longer than %d characters", name, network.MaxSessionName)
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return fmt.Errorf("session name %q is not lowercase alphanumeric or '-'", name)
		}
	}
	return nil
}

// sizeFit is the -size that takes a run's size from its screen (app.Config.FitSize)
const sizeFit = "fit"

// parseSize reads a WxH geometry for a run that derives none from a terminal.
func parseSize(spec string) (width, height int, err error) {
	w, h, ok := strings.Cut(spec, "x")
	if !ok {
		return 0, 0, fmt.Errorf("-size %q is not WxH, for example 120x40, or %s", spec, sizeFit)
	}
	if width, err = strconv.Atoi(w); err != nil || width <= 0 {
		return 0, 0, fmt.Errorf("-size %q has no usable width", spec)
	}
	if height, err = strconv.Atoi(h); err != nil || height <= 0 {
		return 0, 0, fmt.Errorf("-size %q has no usable height", spec)
	}
	return width, height, nil
}

func validateInvocation(replay, script string, watch bool, session sessionFlags) error {
	if replay != "" && script != "" { // a query has refused either by now (unreadFlag)
		return errors.New("-replay and -script are mutually exclusive")
	}
	if err := session.validateInvocation(); err != nil {
		return err
	}
	if watch && script == "" && session.botCount() == 0 {
		return fmt.Errorf("-watch presents a -script or -bot run and has no other subject")
	}
	if watch && session.serve != "" {
		return errors.New("-serve has no terminal; use -host with -watch to watch bots")
	}
	return nil
}

// botCount is how many bots -bot asks for, once it is valid.
func (f sessionFlags) botCount() int {
	bots, _ := app.BotSpecs(f.botSpec())
	return len(bots)
}

// botVerb is -bot's verb and what follows it, as :bot reads them (parameter.BotVerb,
// parameter.BotWords): no verb where the flag is absent, and a graph given with no
// verb whole, since its path may hold a space.
func (f sessionFlags) botVerb() (string, []string) {
	words := parameter.BotWords(f.bot)
	if len(words) == 0 {
		return "", nil
	}
	verb, rest := parameter.BotVerb(words)
	if verb == "add" && words[0] != verb && len(rest) > 1 {
		rest = []string{f.bot}
	}
	return verb, rest
}

// botSpec is what -bot seats bots by: nothing unless it adds, and one bot of
// the scenario's own where add names none.
func (f sessionFlags) botSpec() string {
	verb, rest := f.botVerb()
	if verb != "add" {
		return ""
	}
	return cmp.Or(strings.Join(rest, " "), "1")
}

// botFiles is the words of a -bot verb that keeps bot files, nil for any other
func (f sessionFlags) botFiles() []string {
	if verb, rest := f.botVerb(); verb != "" && verb != "add" && verb != "drop" {
		return append([]string{verb}, rest...)
	}
	return nil
}

// Go's flag parser has no optional operand: -bot's words, a graph or a verb with
// all that follows it, and the slot after -spectate's address are folded into
// their flag's value, and the next option kept.
func botArgs(fs *flag.FlagSet, args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "-") {
			return append(out, args[i:]...)
		}
		name := strings.TrimPrefix(arg[1:], "-") // one dash or two, as the parser reads them
		if flag, value, given := strings.Cut(name, "="); flag == "spectate" {
			if !given {
				if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
					return append(out, arg) // no address, which the parser refuses
				}
				i++
				value = args[i]
			}
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				value += " " + args[i]
			}
			out = append(out, "-spectate="+value)
			continue
		}
		if strings.Contains(name, "=") {
			out = append(out, arg)
			continue
		}
		if name == "bot" {
			spec := "1"
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				spec = args[i]
				// A verb's words stay apart, one that holds a space between quotes (parameter.BotWords)
				for parameter.BotUsage(spec[:strings.IndexAny(spec+" ", " ")]) != "" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					if word := args[i]; word == "" || strings.ContainsAny(word, " \t") {
						spec += ` "` + word + `"`
					} else {
						spec += " " + word
					}
				}
			}
			out = append(out, "-"+name+"="+spec)
			continue
		}
		out = append(out, arg)
		if f := fs.Lookup(name); f != nil {
			b, ok := f.Value.(interface{ IsBoolFlag() bool })
			if (!ok || !b.IsBoolFlag()) && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}
		}
	}
	return out
}

// --- Flag types ---

type flagParser[T any] func(string, T) (value T, set bool, err error)

// setFlag records whether a parsed value was explicitly supplied.
type setFlag[T any] struct {
	value   T
	set     bool
	boolean bool
	parse   flagParser[T]
}

func newSetFlag[T any](boolean bool, parse flagParser[T]) setFlag[T] {
	return setFlag[T]{boolean: boolean, parse: parse}
}

func (f *setFlag[T]) String() string   { return fmt.Sprint(f.value) }
func (f *setFlag[T]) IsBoolFlag() bool { return f.boolean }

func (f *setFlag[T]) Set(s string) error {
	value, set, err := f.parse(s, f.value)
	if err != nil {
		return err
	}
	f.value, f.set = value, set
	return nil
}

// valueOr returns an explicit value or the supplied default.
func (f *setFlag[T]) valueOr(fallback T) T {
	if f.set {
		return f.value
	}
	return fallback
}

type logFlags struct {
	dir     setFlag[string]
	level   setFlag[string]
	scope   setFlag[string]
	stat    setFlag[int]
	rec     setFlag[int]
	session setFlag[string]
	console bool
}

func newLogFlags() *logFlags {
	return &logFlags{
		dir:     newSetFlag(true, parseOutputDirFlag),
		level:   newSetFlag(false, parseLevelFlag),
		scope:   newSetFlag(false, parseScopeFlag),
		stat:    newSetFlag(false, parseTicksFlag),
		rec:     newSetFlag(false, parseTicksFlag),
		session: newSetFlag(false, parseLogSessionIDFlag),
	}
}

// register installs the logging flags and their aliases.
func (f *logFlags) register(fs *flag.FlagSet) {
	for _, alias := range []struct {
		short, long string
		value       flag.Value
	}{
		{"l", "log", &f.dir},
		{"lv", "log-level", &f.level},
		{"ls", "log-scope", &f.scope},
		{"lt", "log-stat", &f.stat},
		{"lr", "log-recorder", &f.rec},
	} {
		fs.Var(alias.value, alias.short, "")
		fs.Var(alias.value, alias.long, "")
	}
	fs.Var(&f.session, "log-session-id", "")
	fs.BoolVar(&f.console, "log-stdout", false, "")
}

// enabled reports whether any logging flag was supplied.
func (f *logFlags) enabled() bool {
	return f.dir.set || f.level.set || f.scope.set || f.stat.set || f.rec.set ||
		f.session.set || f.console
}

// parseOutputDirFlag keeps -l, -j and -mw boolean while accepting =DIR.
func parseOutputDirFlag(s, current string) (string, bool, error) {
	switch s {
	case "false":
		return "", false, nil
	case "", "true":
		return current, true, nil
	default:
		return s, true, nil
	}
}

func parseLevelFlag(s, _ string) (string, bool, error) {
	if _, err := vlog.ParseLevel(s); err != nil {
		return "", false, err
	}
	return s, true, nil
}

func parseLogSessionIDFlag(s, _ string) (string, bool, error) {
	if s == "" {
		return "", false, fmt.Errorf("log session ID cannot be empty")
	}
	if err := validSessionName(s); err != nil {
		return "", false, fmt.Errorf("log session ID: %w", err)
	}
	if s[0] == '-' || s[len(s)-1] == '-' {
		return "", false, fmt.Errorf("log session ID must start and end with a letter or digit")
	}
	return s, true, nil
}

func parseScopeFlag(s, _ string) (string, bool, error) {
	if _, err := vlog.ParseScopes(s, vlog.ScopeAll); err != nil {
		return "", false, err
	}
	return s, true, nil
}

// parseTicksFlag maps an explicit zero to the runtime disable sentinel.
func parseTicksFlag(s string, _ int) (int, bool, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false, fmt.Errorf("must be a non-negative tick count")
	}
	if n == 0 {
		n = -1
	}
	return n, true, nil
}

func parseColorFlag(s, _ string) (string, bool, error) {
	if s != colorAuto && s != color256 && s != colorTrue {
		return "", false, fmt.Errorf("must be %s, %s or %s", colorAuto, color256, colorTrue)
	}
	return s, true, nil
}

func parseScaleFlag(s string, _ int) (int, bool, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, false, errors.New("must be a whole number, 1 or more")
	}
	return n, true, nil
}

func parseBoolFlag(s string, _ bool) (bool, bool, error) {
	b, err := strconv.ParseBool(s)
	return b, err == nil, err
}
