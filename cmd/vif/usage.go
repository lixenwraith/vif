package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
)

// flagLine is one flag: every name it answers to, the argument it takes, and the
// single line that describes it.
type flagLine struct {
	names []string
	arg   string
	hint  string
}

// flagSection groups the lines under one heading.
type flagSection struct {
	title string
	lines []flagLine
}

// helpSections is the whole of the help, the manual and the flag reference, one line
// per flag with every form on it, in the order somebody looking for a flag would
// look. The log, journal and music defaults are parameters: the help prints resolved
// paths, the committed files XDG.
func helpSections(logDir, journalDir, musicDir string) []flagSection {
	return []flagSection{{
		title: "Session",
		lines: []flagLine{
			{names: []string{"host"}, arg: "<doors>", hint: "Play at once and open the game to participants at one or more doors, comma-separated: :7777 for tcp, ws://:7777 or wss://:7777 for WebSocket, or a site's router, vif(s)://<site>:7777, which routes them to this game wherever it runs and names the link they join at"},
			{names: []string{"listing"}, arg: "public|private", hint: "How the site lists a game -host routes through its router: public in its lobby; private, the default, reached by its link alone"},
			{names: []string{"serve"}, arg: "<doors>", hint: "Bind a headless session with no local cursor at one or more doors, e.g. :7777 or :7777,wss://:7778"},
			{names: []string{"cert"}, arg: "<file>", hint: "Certificate chain a wss:// door serves, PEM; for -host, -serve or :host"},
			{names: []string{"key"}, arg: "<file>", hint: "The certificate's private key, PEM; default the -cert file"},
			{names: []string{"selfsign"}, hint: "Serve wss:// with a certificate made for this run, in place of -cert: encrypted, and taken as it is by a terminal that joins"},
			{names: []string{"passphrase"}, arg: "<phrase|new>", hint: "Doors take this passphrase (Argon2-SCRAM), or one made now and printed; with -join or -spectate, the host's, which its door must prove it holds too"},
			{names: []string{"passphrase-file"}, arg: "<file>", hint: "Doors take the passphrase this file holds, its one line, kept off the command line: a file of yours that no other user may read; for -host or -serve"},
			{names: []string{"admit"}, arg: "<open|ticket:key>", hint: "What a -host or -serve door admits beside a pass: open, or the site's tickets under the router's public key(s), comma-separated, and no bare key"},
			{names: []string{"ca"}, arg: "<file|sha256:hex>", hint: "What the run trusts every door it dials over TLS by, a host's or a router's, in place of the system's roots and of a self-signed certificate taken as it is: a PEM file holding each one's issuer, or one certificate's own fingerprint"},
			{names: []string{"join"}, arg: "<addr>", hint: "Join a session at [tcp://|vif://|vifs://]host:port[/name] or a ws(s):// URL, or a new one an http(s):// site creates; tcp when no scheme is given"},
			{names: []string{"place"}, arg: "<slot|new>", hint: "With -join, the place to come back to in the session: the slot of one this user left there, or new to join under a new identity, giving up each place kept there"},
			{names: []string{"spectate"}, arg: "<addr>", hint: "Spectate a session at an address -join takes: watch it from one of its players, taking no place in it; a slot after the address names the player looked from first"},
			{names: []string{"spectators"}, arg: "<n>", hint: fmt.Sprintf(
				"How many spectators a session this run hosts feeds at once, 0..%d; 0 takes none (default %d)", parameter.FeedAudienceMax, parameter.FeedAudience)},
			{names: []string{"spectate-domain"}, arg: "shared|player", hint: "What a session this run hosts shows its spectators: shared, the world its players share; player, with it what each player this run itself plays sees alone, its bots among them, at several times the feed's bytes. Never a player who joined, nor through a site's router; unset, [play] spectate_domain, shared by default"},
			{names: []string{"name"}, arg: "<name>", hint: "Name this host answers to, so one address can serve several sessions"},
			{names: []string{"players"}, arg: "<n>", hint: fmt.Sprintf(
				"Roster ceiling including self, 2..%d (with -serve, guests only, 1..%d); unset holds the whole roster; with a -join site, the one requested",
				parameter.MaxPlayers, parameter.MaxPlayers)},
			{names: []string{"bot"}, arg: "[N[:graph]|graph|verb ...]", hint: "Add bots alongside you: one where no count is given, the scenario's own bot where no graph is, default where it carries none; -host/-join keep your player. Or a verb of :bot that keeps bot files, which acts and exits: list, create, import, export, clear"},
			{names: []string{"authority"}, arg: "host|migrate",
				hint: "What a session does when its host goes: host ends it, the default; migrate moves it to a guest that allowed taking over, whose address the session shares"},
			{names: []string{"no-cheats"}, hint: "Refuse :god, :demon, :energy, :heat, :boost and :w in this run and to every player of a session it hosts, a successor's included; the menu's Cheats read unavailable"},
			{names: []string{"slow-window"}, arg: "<dur>",
				hint: fmt.Sprintf("Window a participant's lateness is judged over; host only, 0 never evicts (default %s)", parameter.NetworkSlowWindow)},
			{names: []string{"slow-late"}, arg: "<n>",
				hint: fmt.Sprintf("Evict at this many late epochs per second of game time over the window; 0 ignores lateness (default %g)", parameter.NetworkSlowLatePerSecond)},
			{names: []string{"slow-bytes"}, arg: "<n>",
				hint: fmt.Sprintf("...and at least this many bytes per second of it on its link; 0 ignores throughput (default %d)", parameter.NetworkSlowBytesPerSecond)},
			{names: []string{"shed-window"}, arg: "<dur>",
				hint: fmt.Sprintf("Window the host's own tick keeping is judged over; past %.0f%% of its ticks dropped over two running, it drops its newest bot, then player; host only, 0 never sheds (default %s)",
					parameter.NetworkShedShare*100, parameter.NetworkShedWindow)},
			{names: []string{"listen"}, arg: "<addr>",
				hint: "Listen here so this run can take a migrate session over, whatever [play] takeover says; -join only, and the session shares the address"},
			{names: []string{"relay"}, arg: "<addr>",
				hint: "Admit participants that cannot reach the host here and carry their traffic, or at a door published through vif://<router> (vifs:// under TLS); -join only"},
			{names: []string{"size"}, arg: "<WxH|fit>",
				hint: "Size a run's map is fixed at, WxH or fit for its screen's as it starts: a player's keeps it however their screen is resized, and a desktop window opens at it. Without it a player's map follows their screen, a run no player sits at plays 120x40, and a -serve session its first player's"},
			{names: []string{"probe"}, arg: "<addr>", hint: "Health and metrics endpoint; -serve only"},
			{names: []string{"first-join"}, arg: "<dur>", hint: "Exit if no guest connects within this; -serve only, 0 waits forever"},
			{names: []string{"empty"}, arg: "<dur>", hint: "Exit this long after the last guest leaves; -serve only, 0 keeps the session"},
			{names: []string{"drain"}, arg: "<dur>", hint: "How long a termination signal waits for an empty roster; -serve only, 0 exits at once"},
		},
	}, {
		title: "Configuration",
		lines: []flagLine{
			{names: []string{"d", "config-embedded"}, hint: "Use the embedded scenario and content; refuses -s and -f and ignores vif.toml's scenario and content"},
			{names: []string{"no-config"}, hint: "Read no vif.toml and no keymap.toml from any root: the embedded settings and the built-in keys stand, a flag over them, and no setting is saved"},
			{names: []string{"config-dir"}, arg: "<dir>", hint: "Configuration root holding scenario/ input/ audio/ content/ image/ bot/"},
			{names: []string{"s", "config-scenario"}, arg: "<name|path|link>", hint: "Installed scenario name or path below scenario/, scenario.toml, a scenario directory, or a web link to either"},
			{names: []string{"f", "config-content"}, arg: "<path>", hint: "Content directory, or a single content file"},
			{names: []string{"k", "config-keymap"}, arg: "<name|path>", hint: "Keymap TOML, or the name of one in input/ or built in, as vim"},
			{names: []string{"config-music"}, arg: "<path>", hint: "Music pattern override TOML"},
			{names: []string{"config-sounds"}, arg: "<path>", hint: "Sound definition override TOML"},
		},
	}, {
		title: "Presentation and audio",
		lines: []flagLine{
			{names: []string{"color"}, arg: "auto|256|true", hint: "Color depth; auto detects the terminal"},
			{names: []string{"g", "gui"}, arg: "[=false]", hint: "Open the game in a desktop window (Linux, FreeBSD, Windows) instead of the terminal; vif.toml's [presentation] window = \"window\" asks for it, \"auto\" is the build's own (a vif-gui build's window), and -g=false turns it off. On Linux and FreeBSD it is a Wayland window where a Wayland desktop runs and an X11 one elsewhere, or the one the variable TERMINAL_WINDOW names, wayland or x11"},
			{names: []string{"cli"}, hint: "Play in the terminal whatever vif.toml's [presentation] or a vif-gui build says; wins over -g"},
			{names: []string{"maximized"}, arg: "[=false]", hint: "Open the desktop window maximized; vif.toml's [presentation] maximized is the default, and a terminal run ignores it"},
			{names: []string{"fullscreen"}, arg: "[=false]", hint: "Open the desktop window full screen; vif.toml's [presentation] fullscreen is the default, and a terminal run ignores it"},
			{names: []string{"scale"}, arg: "<n>", hint: "Draw the desktop window's font n times its size, for a HiDPI screen on X11; with -g (default 1). On Wayland and Windows the window has the screen's own scale and n multiplies it, so a HiDPI screen needs none there. Ctrl with = or -, or with the wheel, zooms the window from there, as a terminal's own keys zoom a terminal, and Ctrl-0 puts its font back"},
			{names: []string{"mute"}, arg: "[=false]", hint: "Start muted, or with sound as -mute=false; unset, vif.toml's [play] channels stand, sound on by default"},
			{names: []string{"ab", "audio-backend"}, arg: "<name>", hint: "Play through one output alone: pulse, alsa or wasapi, a player such as pw-cat, null, or wav:path"},
		},
	}, {
		title: "Run",
		lines: []flagLine{
			{names: []string{"nw", "no-wait"}, arg: "[=false]", hint: "Start each new game and seat each join at once, or at a key, click or tap as -nw=false; unset, vif.toml's [play] wait stands, waiting by default"},
			{names: []string{"seed"}, arg: "<n>", hint: "Root RNG seed; 0 draws one and logs it"},
			{names: []string{"speed"}, arg: "<rate>", hint: `Simulation rate 1/8 1/4 1/2 1 2 4 8; with -script or autonomous bots also "max" for no wall pacing`},
			{names: []string{"tick"}, arg: "<dur>", hint: fmt.Sprintf("Game time one tick advances, %s to %s; a host's is its session's, which joiners take (default %s)",
				parameter.TickIntervalMin, parameter.TickIntervalMax, parameter.GameUpdateInterval)},
			{names: []string{"script"}, arg: "<path>", hint: "Run an authored deterministic TOML tick script"},
			{names: []string{"headless"}, hint: "With -bot, run bots without a human player or terminal; solo runs are unpaced. With -replay, verify the journal's digests unattended"},
			{names: []string{"games"}, arg: "<n>", hint: "With -headless, how many games a bot alone whose graph learns plays at once, all teaching its learners, or with -field only fielding (default one more than the cores)"},
			{names: []string{"field"}, hint: "With -watch or -headless, a bot alone whose graph learns plays what its populations field and teaches them nothing: no round is scored and no population written, each round still ends at the graph's round_seconds, and a headless run prints each round's score, how it ended and what paid"},
			{names: []string{"watch"}, hint: "Watch the first bot or a script on screen, with no human player"},
			{names: []string{"r", "replay"}, arg: "<path>", hint: "Replay a recorded journal instead of playing"},
			{names: []string{"check"}, hint: "Validate the resolved settings, scenario, keymap, audio, content and bot graphs, then exit"},
			{names: []string{"schema"}, hint: "Print the FSM schema as JSON, then exit"},
		},
	}, {
		title: "Diagnostics",
		lines: []flagLine{
			{names: []string{"l", "log"}, arg: "[=DIR]", hint: "Enable logging, to DIR, else vif.toml's [paths] log, else " + logDir},
			{names: []string{"lv", "log-level"}, arg: "<level>", hint: "trace, debug, info, warn or error; implies -l"},
			{names: []string{"ls", "log-scope"}, arg: "<spec>", hint: "Which subsystems log; see Scopes below; implies -l"},
			{names: []string{"lt", "log-stat"}, arg: "<ticks>", hint: "Status snapshot period in game ticks, 0 disables; implies -l"},
			{names: []string{"lr", "log-recorder"}, arg: "<ticks>", hint: "Flight recorder depth in game ticks, 0 disables; implies -l"},
			{names: []string{"log-session-id"}, arg: "<id>", hint: "Tag every application log record with this ID and name the log file after it, as a deployment's: rotated at 8 MB, kept with no total or age limit, readable by the file's group; implies -l"},
			{names: []string{"log-stdout"}, hint: "Write the log to stdout as JSON instead of to a file; implies -l"},
			{names: []string{"j", "journal"}, arg: "[=DIR]", hint: "Record a replay journal, to DIR, else vif.toml's [paths] journal, else " + journalDir},
			{names: []string{"mw", "music-wav"}, arg: "[=DIR]", hint: "Record the music alone, as it plays, to a WAV file, in DIR, else vif.toml's [paths] music, else " + musicDir},
			{names: []string{"dev"}, arg: "[=false]", hint: "Capture runtime stderr to a file; on by default for -race builds"},
		},
	}, {
		title: "Help",
		lines: []flagLine{
			{names: []string{"h", "help"}, hint: "Print this and exit"},
			{names: []string{"version"}, hint: "Print the module version and commit a package should report"},
		},
	}}
}

// scopeRows copies vlog's table rather than widening its surface for help text;
// TestScopeNoteMatchesTheParser feeds every entry back through vlog.ParseScopes.
var scopeRows = []struct{ name, letter string }{
	{"app", "a"}, {"fsm", "f"}, {"event", "e"}, {"dispatch", "d"}, {"push", "p"},
	{"input", "i"}, {"stat", "s"}, {"rec", "r"}, {"lock", "l"}, {"net", "n"},
	{"session", "m"}, {"converge", "c"}, {"journal", "j"}, {"domain", "o"}, {"tap", "t"},
}

// scopeNote is the one piece of grammar a hint cannot carry, so it is printed once
// rather than crammed into -ls.
func scopeNote() string {
	const indent, width = "            ", 80
	var names strings.Builder
	col := len(indent)
	for i, row := range scopeRows {
		cell := row.name + " (" + row.letter + ")"
		switch {
		case i == 0:
		case col+2+len(cell) > width:
			names.WriteString("\n" + indent)
			col = len(indent)
		default:
			names.WriteString("  ")
			col += 2
		}
		names.WriteString(cell)
		col += len(cell)
	}
	return "Scopes (-ls)\n" +
		"  Names     " + names.String() + "\n" +
		"  Sets      all is every scope, none is nothing\n" +
		`  Combine   join names or letters with +, a comma or a space — "app+fsm+stat" and "afs" are one set` + "\n" +
		"  Adjust    lead with + or - to add to or remove from the set already selected"
}

// summary names the program in the help and in the manual's NAME section.
const summary = "a modal-motion arcade game"

// writeUsage prints the whole help, which only -h asks for: a flag refused gets its
// one line, never this after it.
func writeUsage(w io.Writer) {
	fmt.Fprint(w, "vif — "+summary+"\n\nUsage:\n  vif [flags]\n")

	sections := helpSections(paths.DefaultLogDir(), paths.DefaultJournalDir(), paths.DefaultMusicDir())
	width := 0
	for _, section := range sections {
		for _, line := range section.lines {
			if n := len(line.render()); n > width {
				width = n
			}
		}
	}
	for _, section := range sections {
		fmt.Fprintf(w, "\n%s\n", section.title)
		for _, line := range section.lines {
			fmt.Fprintf(w, "  %-*s  %s\n", width, line.render(), line.hint)
		}
	}
	fmt.Fprintf(w, "\n%s\n", scopeNote())
}

// render is the left column: every form of the flag, then its argument.
func (l flagLine) render() string {
	forms := make([]string, len(l.names))
	for i, name := range l.names {
		forms[i] = "-" + name
	}
	out := strings.Join(forms, ", ")
	if l.arg == "" {
		return out
	}
	if strings.HasPrefix(l.arg, "[=") {
		return out + l.arg
	}
	return out + " " + l.arg
}

// registeredFlagNames is every name this binary answers to, for the test that keeps
// the table honest; `-test.` flags belong to the test harness, not the program.
func registeredFlagNames() []string {
	var out []string
	flag.VisitAll(func(f *flag.Flag) {
		if strings.HasPrefix(f.Name, "test.") {
			return
		}
		out = append(out, f.Name)
	})
	return out
}

// generatedBy heads every file rendered from the help table and committed:
// TestGeneratedFilesAreTheHelpTable keeps each equal to its renderer.
const generatedBy = "Generated from cmd/vif/usage.go by TestGeneratedFilesAreTheHelpTable; do not edit."

// portableSections is the table as committed files print it: the XDG form of the
// state directories rather than the generating user's home.
func portableSections() []flagSection {
	dir := "$XDG_STATE_HOME/" + paths.AppDirName + "/"
	return helpSections(dir+paths.LogDirName, dir+paths.JournalDirName, dir+paths.MusicDirName)
}

// writeManual renders doc/vif.6.
func writeManual(w io.Writer) {
	fmt.Fprintf(w, `.\" %s
.TH VIF 6 "" vif
.SH NAME
vif \- %s
.SH SYNOPSIS
.B vif
.RI [ flags ]
.SH DESCRIPTION
Without flags,
.B vif
starts a solo game in the terminal, or in a desktop window when a vif-gui build
or the window key of vif.toml's [presentation] asks for one, unless the key
says "terminal".
The flags below also host, join or serve a networked session,
replay or script a run, play a bot, and validate the installed configuration.
.PP
Each resource resolves from its own flag, then
.BR \-config\-dir ,
then the user configuration root, then the
.I wad
of the checkout whose
.I bin
holds the binary, then each system root,
and finally the copy compiled into the binary.
The first root holding a
.I vif.toml
supplies the defaults of the path flags, the audio buffer, the desktop window and
the [play] settings; a flag given on the command line wins.
.SH OPTIONS
`, generatedBy, roff(summary))
	for _, section := range portableSections() {
		fmt.Fprintf(w, ".SS %s\n", roff(section.title))
		for _, line := range section.lines {
			fmt.Fprintf(w, ".TP\n.B %s\n%s\n", roff(line.render()), roff(line.hint))
		}
	}
	note := strings.Split(scopeNote(), "\n")
	fmt.Fprintf(w, ".SS %s\n.nf\n", roff(note[0]))
	for _, line := range note[1:] {
		fmt.Fprintln(w, roff(line))
	}
	fmt.Fprint(w, `.fi
.SH IN-GAME MENU
Ctrl-G or F10, Escape in normal mode, :menu (:g, :config) or a press held on the
status bar opens the menu, F1 or :help the help, and the backtick key (\(ga) or
:console the console: this run's messages and commands, newest at its foot, each
with its time. There j/k, PageUp/PageDown, g/G and the wheel scroll, : opens the
command line under it, whose Enter and Escape come back to it, and the backtick or
Escape closes it; :console clear empties it. Select a page or row with
Up/Down or j/k; section titles are skipped. Left/Right or h/l changes values;
Enter/Space chooses. A press
selects a row, and on the selected row acts as Enter. / searches every page: the
rows matching all the words typed list with their page and act in place; Enter
keeps the search and Escape clears it. Escape or q returns to the pages, then
closes; Ctrl-G or F10 closes from any page. Home/End and PageUp/PageDown navigate
longer pages. A scenario is the set of regions that defines a game; a game is a
scenario running. On Android the app draws the same menu with its own widgets:
pages expand in place, settings are switches, radio lists and \- and + steppers,
a destructive action confirms first, Back goes back a level, and the keys above
work from a keyboard.
.PP
Game pauses the game until Resume, as :pause (:p) or p does, restarts it from its
scenario's first tick, as :n does, and sets its speed; in a session only the host
can, and every participant follows at the same tick. Its Console row opens the
console, and a replay adds its restart. Its Cheats act as their commands do: God
and Demon as :god and :demon, Energy and Heat a number typed in, blank leaving it,
Weapon one from its list with its charges, as :w, and Boost one from its list for
its time or the seconds given, as :boost; each but God and Demon leaves the menu
open for the next.
.PP
Scenarios lists the scenarios the configuration roots hold, each by its name,
or by its path below scenario/ where the name reaches another, the running one
marked current: Enter or a press marks one, and Start starts a game of it. Other
scenario is a text box on its row for a name or path the list does not hold. In
a session only the host can, and its participants rejoin.
.PP
Multiplayer hosts this game, joins or spectates an address or link typed in its
row's text box, requests a session from an HTTP(S) vif-router site with a player
count and scenario, leaves the session, relays for others, and makes the games
this run hosts visible on its local network, as :lan on does; Nearby games lists
the visible games found there, each joined from its row. Player count 0 and a blank
scenario use server defaults. Current session status heads the page. A session
ends when its host leaves, each player going on alone, unless the host chose
migrate: \-authority migrate, the Authority field, or :host <address> migrate.
A migrate session moves to a guest that turned Take over as host on, as
:takeover on does; such a guest listens on a port in each session it joins,
except one it joins through a relay without \-listen, and the session shares its
address with the other players. Hosts drop
a player with its bots, or one bot, under Players; :player lists slots and
:player drop <slot> removes one and keeps it out. Bots adds local bots by count and graph,
and removes this run's bots by cursor slot or cancels a joining bot; :bot drop
<slot> removes your bot, or any player's when hosting. Its Bot files row takes a verb
of :bot that keeps bot files. Slots accept decimal 10,
hexadecimal A or 0xA for the cursor marked A. Host before adding bots to solo
play if remote players should join; otherwise bots open a session only they can
join. Forms use Up/Down between fields, Left/Right and Home/End to move the text
cursor, Backspace/Delete to edit, Enter to submit, and Escape to cancel.
Successful submissions resume play; asynchronous progress and failures appear in
the status bar. A failed join preserves the current game.
.PP
A spectator watches a session and takes no place in it: \-spectate, :spectate
<address> [slot] or the Spectate a session row replaces this run, its bots and
its journal with one that only watches. It looks from one player's cursor, whose
slot the status bar names: the keys that move left or up follow the player
before, right or down the one after, a press on a player's cursor follows that
one, and :spectate <slot> or its row under Players names one. When that player
leaves, the view moves to the next one playing. It sees what the players share,
their cursors, the gold and what they fight, and nothing that is one player's
own: glyphs, nuggets, shots and loot show on that player's screen alone. Nothing
else it types plays; :leave starts a local game. Players are not told who
watches. A host feeds \-spectators spectators at once, and :session counts them.
.PP
A host chooses what its spectators are shown, its spectate domain:
\-spectate\-domain, :domain [shared|player] or Spectate domain on the Multiplayer
page. Under player, a spectator looking from a player the host's own run plays,
the host or one of its bots, also sees what that player sees alone, the text of
the host's own content among it, and :session says so on both runs. It costs
each spectator's copy of the feed 6 to 9 kB/s for a player shown, where the
shared domain's is 1 to 2. A player who joined is never shown
so, and neither is a game its spectators reach through a site's router; a
server shows its own bots.
.PP
Settings holds audio: sound effects and music, the volume of each, and the
binaural beat under the music; weapon and special auto-fire, mouse input and
pointer following; the frame cap, the telemetry HUD, the dimming of glyphs'
backgrounds and of a paused game or one under a window, and the camera edge, how near
the view's sides the cursor comes before the view follows it; whether the menu and
other windows, or the command line, pause the game; and whether a game waits for
its first press. Developer controls logging, the flight recorder and the runtime
profiler, captures profiles, an execution trace and a telemetry snapshot, clears
HUD pins, shows the navigation overlays and each species' machine state and
records a replay journal. Values in
brackets are unavailable or read only; the selected row explains why. Launch
options explains the file or flag that sets what a running game cannot change.
.PP
The binaural beat is a sound: a soft tone under the music, a little apart in each
ear, which headphones give as one tone beating. Off by default, it is fixed at a
preset's beat (relax 10 Hz, focus 15 Hz, hyper 25 Hz) or dynamic, its beat rising
with the music's tempo from Slowest beat, 7 Hz by default, to Fastest beat, 27 Hz,
at Beat volume: 50%, the default, is heard clearly under the music and 100% about
as loud as it. Its tone sits on Beat pitch, a note from B1 to B5 that moves with
the music's key: E3, the default, blends in, and a higher note stands out.
Binaural beat, Beat preset, Beat volume, Beat pitch, Slowest beat and Fastest beat
under Audio set it, as :binaural [off|fixed|dynamic] [preset] [volume%] [note]
[slowest-fastest] does, and it sounds and falls silent with the music. It needs
headphones: through speakers both ears hear both tones and the beat is fainter,
and a phone's one speaker loses it.
.PP
Settings, Relay for others, Take over as host, Visible on this network and
Spectate domain are vif.toml's [play]: a run writes each back as it changes, so
the next run starts as this one was left:
to the vif.toml it read when that is in the user root or the \-config-dir root,
else to the user root's, created at the first change from the one read. Every
other change lasts the run.
A game that can pause, solo or a host whose only other participants are its own
bots, pauses while the menu or the console is open unless Pause in menu is off,
and while the command line is open unless Pause in command line is off; the menu's
title says whether the game is paused or running. Any other session keeps running. The menu
shares the command line's replay and session restrictions. The keymap binds
config_menu and help in normal_keys, text_keys and overlay_keys, pause in normal,
and console in normal and overlay; a key names one action, and an action can have
several keys.
.SH FILES
.TP
.I $XDG_CONFIG_HOME/vif
User configuration root, normally
.IR ~/.config/vif .
.TP
.I vif.toml
Settings at the top of a configuration root: another root, the log, journal,
music, scenario, content, keymap and downloads paths, the audio mixer buffer,
whether the desktop window opens and how, the zoom it, Android and a browser keep,
the [play] settings the menu writes back, and what a run keeps of its sessions. A run
brings the player's own, and their input/keymap.toml, up to this build's: what the
build does not take goes, what it ships and the file lacks comes with its
comments, and every other line stays.
.TP
.I scenario/
Scenarios, each a directory holding scenario.toml, in groups to any depth:
base/ holds the shipped ones, downloads/ the scenarios sessions' hosts sent
when [session] save_downloads saves them, and a player files their own as they
like.
.TP
.I input/<name>.toml
Keymaps, each read over the built-in bindings: keymap.toml unless \-k or [paths]
keymap names another, by its name or a path. The vim keymap, which gives back to
vim the keys vif reads its own way, is compiled in and resolves last. A keymap
saying fill = false at its top gains none of the built-in bindings when a run
brings it up to date.
.TP
.I audio/
music.toml and sounds.toml, a player's own patterns and sounds, read over the
built-in bank by name. bank/ holds that bank as an install copies it: each
document there is read over the built-in one the same way, so an edit to it
plays the next run, and a reinstall writes it as shipped.
.TP
.I bot/<name>.toml
A player's own bot graphs, which \-bot and :bot add name; a path also works.
A scenario carries the bots made for its map among its own files, found by
name after the player's, and a seat that names no graph plays the first of
them. The default graph is compiled in and resolves last, for a scenario that
carries none. A graph that learns keeps a population for each of its networks
beside the player's graphs in the user root, as
<graph>.<scenario>.<network>.json. The words after \-bot are those after :bot:
a count or a graph, with add or without, seats bots, and \-bot with a verb that
keeps these files acts and exits. list [<scenario>] names every graph a seat can
play with what each has learned in the scenario; create <name> writes a graph of
the player's, the scenario's own with no weight, or after import <graph> that
graph whole, or after import <graph>.<network> with that network's weights
alone; import <graph>[.<network>] <name> gives a graph of the player's those
weights; export <graph>[@<scenario>][.<network>] <file> writes a graph with what
its populations field; clear <graph>[@<scenario>][.<network>] removes
populations, which then start over. A graph is named as \-bot names one, or by a
scenario's name for that scenario's own bot, a <network> may be several joined
by commas, and the scenario is the run's unless one is named.
.TP
.IR /usr/local/etc/vif ", " /etc/vif
System configuration roots, in that order;
.B VIF_SYSTEM_ROOTS
names others in their place, separated by colons.
.TP
.I $XDG_STATE_HOME/vif
Logs, journals, music recordings, the places a run comes back to its sessions
with, the doors of the games it hosts through a site and the sign-ins it holds,
normally
.IR ~/.local/state/vif .
.SH SEE ALSO
https://lixen.com/vif/, https://github.com/lixenwraith/vif
`)
}

// roff escapes one line of man(7) text: backslashes, hyphens as minus, a leading
// control character, and non-ASCII as an escape both mandoc and groff read.
func roff(s string) string {
	var b strings.Builder
	if strings.HasPrefix(s, ".") || strings.HasPrefix(s, "'") {
		b.WriteString(`\&`)
	}
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\e`)
		case r == '-':
			b.WriteString(`\-`)
		case r > '~':
			fmt.Fprintf(&b, `\[u%04X]`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// completion is what a flag's argument completes to, read from its arg column: a
// file or a path a file, a dir a directory, bare words a choice, and a free <word>
// such as <addr> nothing; -bot's words are no one argument.
type completion int

const (
	completeNone completion = iota
	completeWord
	completeFile
	completeDir
	completeChoice // the |-separated words of value
)

func (l flagLine) completion() completion {
	switch {
	case l.arg == "" || strings.HasPrefix(l.arg, "[") && !l.attached():
		return completeNone
	case strings.EqualFold(l.value(), "dir"):
		return completeDir
	case strings.Contains(l.arg, "file") || strings.Contains(l.arg, "path"):
		return completeFile
	case !strings.HasPrefix(l.arg, "<"):
		return completeChoice
	}
	return completeWord
}

// attached reports an argument given only after =, as -l=DIR, never as a word apart
func (l flagLine) attached() bool { return strings.HasPrefix(l.arg, "[=") }

// value is the argument without its brackets
func (l flagLine) value() string { return strings.Trim(l.arg, "[=]<>") }

// forms is every name of the flag with its dash.
func (l flagLine) forms() []string {
	out := make([]string, len(l.names))
	for i, name := range l.names {
		out[i] = "-" + name
	}
	return out
}

func portableLines() []flagLine {
	var out []flagLine
	for _, section := range portableSections() {
		out = append(out, section.lines...)
	}
	return out
}

// writeBashCompletion renders deploy/package/vif.bash. Bash breaks a word at =, so
// -l=DIR reaches it as -l, = and DIR, and -l= as -l and =, which the case reads as -l=.
func writeBashCompletion(w io.Writer) {
	fmt.Fprintf(w, "# %s\n_vif() {\n\tlocal cur=${COMP_WORDS[COMP_CWORD]} prev=${COMP_WORDS[COMP_CWORD-1]}\n\tCOMPREPLY=()\n", generatedBy)
	fmt.Fprint(w, "\tif [[ $cur == = ]]; then prev+==; cur=; elif [[ $prev == = ]]; then prev=${COMP_WORDS[COMP_CWORD-2]}=; fi\n\tcase $prev in\n")
	var all []string
	for _, line := range portableLines() {
		all = append(all, line.forms()...)
		action := ""
		switch line.completion() {
		case completeNone:
			continue
		case completeFile:
			action = " compopt -o default"
		case completeDir:
			action = " compopt -o dirnames"
		case completeChoice:
			action = ` mapfile -t COMPREPLY < <(compgen -W '` + strings.ReplaceAll(line.value(), "|", " ") + `' -- "$cur")`
		}
		var forms []string
		for _, form := range line.forms() {
			if !line.attached() {
				forms = append(forms, form)
			}
			forms = append(forms, form+"=")
		}
		fmt.Fprintf(w, "\t%s)%s ;;\n", strings.Join(forms, "|"), action)
	}
	fmt.Fprintf(w, "\t*) mapfile -t COMPREPLY < <(compgen -W '%s' -- \"$cur\") ;;\n", strings.Join(all, " "))
	fmt.Fprint(w, "\tesac\n}\ncomplete -F _vif vif\n")
}

// writeZshCompletion renders deploy/package/_vif; aliases exclude one another. A
// value follows its flag as the next word or after =, an [=value] after = alone and
// optionally; a colon in the message is escaped, as _arguments splits at one.
func writeZshCompletion(w io.Writer) {
	fmt.Fprintf(w, "#compdef vif\n# %s\n_arguments", generatedBy)
	quote := strings.NewReplacer(`'`, `'\''`, `[`, `\[`, `]`, `\]`)
	for _, line := range portableLines() {
		forms, names, takes := line.forms(), line.forms(), ":"
		for i := range names {
			switch {
			case line.attached():
				names[i], takes = forms[i]+"=-", "::"
			case line.completion() != completeNone:
				names[i] = forms[i] + "="
			}
		}
		spec := "'" + names[0]
		if len(forms) > 1 {
			spec = "'(" + strings.Join(forms, " ") + ")'{" + strings.Join(names, ",") + "}'"
		}
		spec += "[" + quote.Replace(line.hint) + "]"
		message := takes + strings.ReplaceAll(line.value(), ":", `\:`) + ":"
		switch line.completion() {
		case completeWord:
			spec += message + " "
		case completeFile:
			spec += message + "_files"
		case completeDir:
			spec += message + "_files -/"
		case completeChoice:
			spec += message + "(" + strings.ReplaceAll(line.value(), "|", " ") + ")"
		}
		fmt.Fprintf(w, " \\\n  %s'", spec)
	}
	fmt.Fprintln(w)
}

// writeFishCompletion renders deploy/package/vif.fish.
func writeFishCompletion(w io.Writer) {
	fmt.Fprintf(w, "# %s\ncomplete -c vif -f\n", generatedBy)
	quote := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	for _, line := range portableLines() {
		out := "complete -c vif -o " + strings.Join(line.names, " -o ")
		switch kind := line.completion(); {
		case line.attached(): // fish offers a value as the next word, which this one never is
		case kind == completeWord:
			out += " -x"
		case kind == completeFile:
			out += " -r -F"
		case kind == completeDir:
			out += " -x -a '(__fish_complete_directories)'"
		case kind == completeChoice:
			out += " -x -a '" + strings.ReplaceAll(line.value(), "|", " ") + "'"
		}
		fmt.Fprintf(w, "%s -d '%s'\n", out, quote.Replace(line.hint))
	}
}

// referenceStart and referenceEnd bound the flag lists of doc/development.md section 4,
// which writeReference renders.
const (
	referenceStart = "<!-- " + generatedBy + " -->\n"
	referenceEnd   = "<!-- End of the generated flag lists. -->\n"
)

// writeReference renders doc/development.md section 4's flag lists, a Markdown list
// for each section, between their markers.
func writeReference(w io.Writer) {
	fmt.Fprint(w, referenceStart)
	for _, section := range portableSections() {
		fmt.Fprintf(w, "\n### %s\n\n", section.title)
		for _, line := range section.lines {
			fmt.Fprintf(w, "- `%s`: %s\n", line.render(), strings.ReplaceAll(line.hint, "<", `\<`))
		}
	}
	fmt.Fprint(w, "\n"+referenceEnd)
}

// writeVersion prints what a downstream package and a bug report need; see
// asset.Version for where each comes from.
func writeVersion(w io.Writer) {
	version, revision := asset.Version()
	if revision != "" {
		fmt.Fprintf(w, "vif %s (%s)\n", version, revision)
		return
	}
	fmt.Fprintf(w, "vif %s\n", version)
}
