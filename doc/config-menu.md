# Menu

Press **Ctrl-G**, **F10** or, in Normal mode, **Escape**, hold a left press (a
finger) on the status bar, tap the menu button on a browser's key strip, or enter
**`:menu`** (`:g`, `:config`) during play. A **scenario** is the set of
regions that defines a game; a **game** is a scenario running in the engine. The
Settings page, Spectate domain, Relay for others, Take over as host and Visible
on this network are `vif.toml`'s `[play]`: a run writes them
back as they change, and the next run starts as this one was left; the rest
changes this run alone, and the menu never changes the keymap. The terminal and the
desktop window draw the menu as the overlay below; Android and the browser draw
the same menu with their own widgets ([Android and the browser](#android-and-the-browser)).

## Navigation

| Where | Keys | Action |
|---|---|---|
| Menu | Up/Down or `j/k` | Select a page or row; section titles and the hairlines between a section's groups are skipped. |
| Menu | Left/Right or `h/l` | Change a setting or mark a scenario; Right also enters a page. Text, form and action rows need Enter or Space. |
| Menu | Enter or Space | Enter a page, advance a setting, mark a scenario, type in a text box, or run an action. |
| Menu | `/` | Search every page: the rows matching all the words typed (in the page, section, label or description) list as `Page / Row` and act in place. Up/Down select while typing; Enter keeps the search for `j/k`, `/` edits it again, Escape clears it. |
| Menu | Home/End, PageUp/PageDown | Navigate longer lists. |
| Menu | A press (a click, a tap) | Select the row; on the selected row, or any row of the scenario list, act as Enter, or as Left on a setting's left half. |
| Menu | The wheel | Scroll the list `OverlayWheelRows` rows a notch, wherever the pointer is; the selection stays. |
| Menu | A press on the scrollbar, then a drag | Move the thumb's middle to the press, or take hold where it lands on the thumb, and carry it until the release; the selection stays. |
| Text box | Printable keys, Left/Right, Home/End, Backspace/Delete | Edit the row's text in place. Enter submits; an error stays beside the text. Up/Down or a press on another row leaves it, as Escape does. |
| Form | Up/Down | Move between fields; the focused field's help appears below. |
| Form | Left/Right, Home/End, Backspace/Delete | Edit the field. Printable characters, including `q`, enter text. |
| Form | Enter | Submit all fields. Invalid input keeps the form and its values. A field that offers a list takes a name it lists in any case, as the list spells it; Enter on one holding a name the list lacks puts the list up instead. |
| Form | Space on a field that offers a list | Put its list up in the form's place, filtered by what the field holds. |
| List | Printable keys, Up/Down, Enter, Escape | Filter the names (in any case), choose one, take it into the field, or go back to the form unchanged. A press on a name takes it. |
| Form | A press on a field | Focus it. |
| Anywhere | Escape | Cancel a text box or form, clear a search, return to the pages, then close. `q` also goes back in menus. A press outside the window does the same. |
| Anywhere | Ctrl-G or F10 | Close the menu and discard an unsubmitted form. |

A form of one field is a text box on its row; a longer one opens its own window.
A text box runs to the selection's right edge, as a section's rule does. While it
is typed in, its row's fill gives way to the label in the same orange, and its cursor
blinks orange in step with the command line's, as a form's and the `/` filter's do.
Submitting a session action closes the menu and resumes play. Joining, router
requests and bot admission complete asynchronously; the status bar reports
progress or failure. Canceling before submission starts no action. Replay
viewers retain their inspection-only command restrictions. A bracketed value marks
a row that is unavailable or read only; for an unavailable row the description
below the list starts with the reason, the sentence its command gives (`Logging
unavailable in a browser`, `Audio unavailable in this run`).

## Android and the browser

The Android app and the page draw the menu with their own widgets, in the site's
dark theme, from a snapshot of the same pages and rows the run holds, and the run
applies each tap as it applies a key ([Native menu](native-menu.md)); a page's
content, its commands, its refusals and what `[play]` keeps are the same. The
differences are the host's:

- The six pages are headings, each ruled off from the one above, that expand in
  place under a chevron: an open page's rows sit under it in a tinted panel behind a
  stripe, its sections small capitals over a rule, a section's groups of rows
  parted by a hairline; which pages are open is kept for
  the run. A row that opens something ends in a chevron. A search field under the
  title lists the rows of every page matching the words typed, each with its page, in
  place of the tree, and they act in place.
- A setting is a switch, a value that opens a list, or − and + around a value;
  a scenario is a radio row, and Start names the one marked; an action is a row that
  acts when tapped, after a confirming dialog where it restarts, starts or leaves a
  game, drops a player or a bot, or resets the identity a waiting join takes; a one-field form is a field on its row, whose
  keyboard key submits, and a longer one opens a sheet with the focused field's help
  under it and Submit and Cancel; a read-only row is a label over its description.
  A field raises the keyboard its input takes: numbers for Count, Players, Bots,
  Energy, Heat, Charges and Seconds, Android's with a minus sign, addresses for
  Address, Target and Site. A cheat's sheet closes, or its field clears, once it
  has set what it names.
- A row that cannot act is dimmed and starts its description with the reason. The
  status bar's line, a refusal included, shows at the menu's foot while it is up.
- Back closes the innermost of a confirm, a list and a sheet, then clears a search,
  then closes the menu; so does a tap outside the window, and Escape in a browser.
  × closes it. Outside the menu Back is the game's Escape, so from Normal mode it
  opens the menu; a browser's second Back shows the page's start screen, closing
  the menu on the way.
- A hardware keyboard works as in the overlay, except in a field being typed in:
  `j`/`k` move, `h`/`l` change the focused row, `/` finds the search field, `q` and
  Escape go back, and Ctrl-G, F10 and F1 close the menu or open help over it.

## Pages

- **Game**: the game running now. Pause, Restart game, Console, Game speed; a
  replay adds Restart replay; then Cheats: God, Demon, Energy, Heat, Weapon, Boost.
- **Scenarios**: what to play. The installed scenarios, Start, Other scenario.
- **Multiplayer**: playing with others. Session, Nearby games, Players, Bots.
- **Settings**: your preferences, each saved to `[play]`. Audio, Controls,
  Display, Pause, Start.
- **Developer**: logging, the flight recorder, profiling, telemetry, the
  navigation and species overlays and the replay journal.
- **Launch options**: what a running game cannot change and the file or flag
  that sets it, on a platform without a command line where its launch arguments or
  `vif.toml` go.

### Game

**Pause** stops the game until **Resume**, as `:pause` or `p` does, and closes the
menu, which leaves it stopped; the status bar shows `PAUSED`. In a session only the
host can, the row reads Pause everyone, every participant stops at the same tick,
anyone joining lands paused, and the host's Resume resumes everyone. A game waiting
for its first press, or a session frozen while its host changes, refuses it with
the reason. **Restart game** starts the game over from its scenario's first tick, as
`:n` does. **Console** opens the console in the menu's place, as backtick and
`:console` do ([Input §9](input-and-modes.md#9-command-mode)): on a touch screen,
whose keyboard shows no backtick on its first page, it is the way there. **Game
speed** runs from 1/8x through 8x, in a session the host's.

**Cheats** set this run's player's own state, each row as its command does:

- **God** and **Demon** act as `:god` and `:demon` do and close the menu.
- **Energy** and **Heat** are text boxes taking a whole number, as `:energy` and
  `:heat` do, heat from 0 to its overheat; a blank box leaves the value as it is.
- **Weapon** gives a weapon, named from its list, with its charges, as `:w` does:
  blank charges fill it, 0 takes it away, and a negative count flips the energy's
  side first.
- **Boost** lights a boost named from its list for its own time or the seconds
  given, as `:boost` does; a blank name lights the surge at full heat.
- A submit that sets something echoes its command line on the status bar and leaves
  the menu open on its row, the box or form blank again, for the next cheat.
- A run started with `-no-cheats`, or a session whose host was, reads every cheat
  unavailable, as the commands refuse.

### Scenarios

One row per scenario `:n <name>` would start: `fighter` and every scenario the
configuration roots' `scenario/` trees hold, the saved downloads among them, each
by its name, or by its path below `scenario/` where its name reaches another
first, the running one marked `current`. Enter or a press marks one `(*)`; **Start &lt;name&gt;** below
starts a game of it, or starts the current one over, so a phone needs no name to
type. **Other scenario** is a text box for what `-s` takes, a name or a path, for
one the list does not hold. In a session only the host can start either, and its
participants rejoin.

### Multiplayer

**Current session** heads the page with the session's summary. **Host this
game** takes a listening address such as `:4242`, `127.0.0.1:4242` or
`ws://:4242`, or a site's router, `vifs://lixen.com:7777`, which routes guests to
this game wherever it runs; an Authority: blank keeps this run's policy, `host`
unless it asked for `migrate`; `host` ends the session when its authority leaves,
`migrate` moves it to a guest that turned Take over as host on; and, for a router,
a Listing: `public` lists the game in the site's lobby, `private`, as blank has it
unless the run asked for `public`, leaves its link the only way in. The status bar
reports the bound address or the link the router named; share one your guests can
reach, since the menu does not change network reachability. A browser can join a
session but not host one, since a page cannot accept connections; the row says so.

**Join a session** is a text box for `host:port[/name]`, `vif://`, `vifs://` and
`tcp://` links or `ws(s)://` URLs; an `http(s)://` site requests a new session
with server defaults. Joining replaces the current solo game only after admission
succeeds. An active session, a pending join, or a driven run without a restart
loop disables it.

**Spectate a session** takes what Join takes and only watches: the run takes no
place in the session, plays nothing and is not named to its players, and its own
game, bots and journal end once the session answers; a failed dial keeps this
game. While spectating, the rows under **Players** read **Follow &lt;slot&gt;:
player|bot** and look from that player's cursor, as `:spectate <slot>`, the left
and right keys and a press on a cursor do; Leave the session starts a local game.
A host feeds `-spectators` of them at once (8 unless set) and `:session` counts
them. See [Multiplayer §5.8](multi-player.md#58-watching-a-session).

**Request a session** asks a vif-router site for a session and joins it: **Site**
(default `https://lixen.com`), **Players** (total slots including you; `0` the
server default), **Bots** (the session's own, which the server runs and counts
among its players; `0` none, and a server may offer none, while your own bots join
with you either way) and **Scenario** (one the site offers, picked from its list,
each with its description, or typed in any case; blank its default, local files
are not uploaded). Opening the form asks the site what it offers (`GET
/vif/api/sessions`, its listing's limits), the list kept a minute. It sends `POST /vif/api/sessions`; the server controls
capacity, scenarios, quotas and availability, and refusals appear in the status
bar with the current game kept. It asks for no bots of the session's own: add
yours under Bots once joined.

**Leave the session** runs `:leave`: the run plays on in a session of its own from
where this one stands, its bots seated again beside it, and the others play on
without it. A solo game, a session holding only your own bots, a pending join, or
a driven run without the play loop disables it. See
[Multiplayer §5.5](multi-player.md#55-leaving-a-session).

**Relay for others** runs `:relay on|off` and is saved in `[play]`: on, this run
carries the game for a player who reaches it and not the host, as after a host
loss; off, the default, it carries only those that joined through it, its bots and
its `-relay` door. A browser cannot relay, and the row says so. See
[Multiplayer §5.1](multi-player.md#51-succession).

**Take over as host** runs `:takeover on|off` and is saved in `[play]`: on, a
session whose host chose `migrate` may move to this run when that host leaves, so
the run listens on a port in each session it joins from then, except one it joins
through a relay without `-listen`, and the session shares its address with the
other players; off, the default, it also passes its turn in the session it is in.
A browser cannot, and the row says so. See
[Multiplayer §5.3](multi-player.md#53-reachability-under--authority-migrate).

**Visible on this network** runs `:lan on|off` and is saved in `[play]`: on, the
games this run hosts are announced to its local network; off, the default, they
are reached by an address typed. It applies whenever the run hosts. Under
**Nearby games** the page lists each visible game found on the network as **Join
&lt;name or address&gt; (scenario, players/places)**; its row joins it as Join a
session joins its address, and a game of another build is listed with why its row
joins nothing. The run looks for games while the page shows the list, on Android
while the menu is open, and for five seconds after. A browser cannot look, and
its list says so. See
[Multiplayer §5.7](multi-player.md#57-games-on-the-local-network).

**Spectate domain** runs `:domain shared|player` and is saved in `[play]`: `shared`,
the default, shows the spectators of a game this run hosts the world its players
share; `player` shows them with it what each player this run's own process plays
sees alone, the host and its bots, at several times the feed's bytes. A player
who joined is never shown so, nor a game spectators reach through a site's
router. A native menu draws the row as a switch, on for `player`. A browser hosts
nothing, and the row says so. See
[Multiplayer §5.8](multi-player.md#58-watching-a-session).

Under **Players**, every other participant has a **Drop &lt;slot&gt;: player|bot**
row that only the host can activate. Dropping a player removes its bots; dropping a
bot leaves its holder and siblings. Commands are `:player` and
`:player drop <slot>`; `:bot drop <slot>` also lets the host remove any player's
bot.
Decimal `10`, hexadecimal `A` and `0xA` all refer to the cursor marked `A`. A
player who left reads `player, away` while its Wraith waits; dropping it ends the
wait. Slots may be reused once a departed player is dropped.

### Bots

**Add bots** takes a count and a graph, by its name or a path. A blank graph is
the scenario's own bot, or the shipped `default` where the scenario carries none,
and a name resolves as `-bot` resolves one ([Bots](bots.md#writing-a-graph)).
Below it **Add &lt;graph&gt;** is a row for each graph a seat can play, yours,
the installed, the scenario's and the shipped, which seats one bot playing it and
says what the graph has learned in this scenario, a population a network. Each
bot occupies a player slot and leaves when its holder leaves. Both hosts and
guests can bring bots. The rows below list this run's bots, including joining and
leaving states: **Remove &lt;slot&gt;: &lt;graph&gt;** drops one, its hexadecimal
slot matching its cursor label, and **Cancel joining** stops a pending one, marked
leaving until its admission unwinds. Bots held by another player are outside this
list.

Adding bots to a solo game opens a session only they can join, in a browser too.
To invite remote players, **host at the intended listening address before adding
bots**. An existing session cannot be rebound through the menu. The same
operations are `:bot [N[:graph]|graph]` and `:bot drop <slot>`. **Bot files**
takes a verb of `:bot` that keeps bot files and what follows it, `list` as it
opens, typed on its row; see [Bots](bots.md#a-players-bot-files).

### Settings

- **Audio**: Sound effects and Music, each with its volume in 5% steps (`[play]
  sfx_volume`, 50% by default, and `music_volume`, 100%); a switch shows the
  player's choice at once, which sounds where the scenario lets it. Then the
  Binaural beat under the music (`[play] binaural`, `:binaural`): `off`, `fixed` or `dynamic`,
  with the Beat preset a fixed one plays (`binaural_preset`), a row live under
  `fixed` alone, and the Beat volume (`binaural_volume`, 50% by default, 5% a
  step) and Beat pitch (`binaural_pitch`, E3 by default, a semitone a step),
  live while the beat sounds, and the Slowest and Fastest beat a dynamic one
  spans (`binaural_slowest`, `binaural_fastest`, 7 and 27 Hz by default, 1 Hz a
  step, either moving the other past it), live under `dynamic` alone. The beat
  needs headphones, as its row says
  on every host ([Audio §1](audio.md#1-layered-design)).
- **Controls**: Weapon auto-fire, every weapon held, and Special auto-fire (`[play]
  auto_weapon`, `auto_special`, `:auto weapon|special`, the keys `a` and `s`), both
  on by default; mouse input, pointer following.
- **Display**: Max FPS, the telemetry HUD, Occlusion dimming (`[play]
  occlusion_dim`, unavailable in 256 colors), Dim on pause (`dim_pause`) and Dim in
  menus (`dim_menu`, which alone decides while a window is open, paused or not),
  each on by default ([Rendering §5](rendering.md#5-semantic-masks-and-post-processing)),
  and Camera edge (`[play] camera_edge`, `:edge`; 15% by default, 5% a step;
  [Rendering §2](rendering.md#2-render-context-and-coordinates)).
- **Pause**: Pause in menu (`[play] pause_menu`, `:pause menu`) and Pause in
  command line (`pause_command`, `:pause command`), both on by default; see
  Pausing below.
- **Start**: Wait to start (`:wait`) holds each game a person plays, started or
  restarted, at its first tick until a key, click or tap the held game would
  ignore, the host's in a session, and a join for the press that takes its place
  there; a scenario's own restart never waits.

## Pausing

A game that can pause, solo or a host whose only other participants are its own
bots, pauses while the menu, help, telemetry or the console is open unless Pause in
menu is off, and while the command line is open unless Pause in command line is off; a
new arrival resumes such a host. A session with other people keeps running. The
menu's title ends with what the game does meanwhile: `game paused`, `game running`
or `game waiting to start`; turning Pause in menu on or off with the menu open
shows at once. Game → Pause, `:pause` and `p` are another kind of pause, which
stands until resumed, whatever opens or closes, and takes the place of a step's, so
their resume runs the game; with the command line's pause off, they are how a game
is paused from the keyboard.

## Key binding and persistence

The `config_menu` action is bound to `ctrl_g` and `f10` in `normal_keys`,
`text_keys` and `overlay_keys`, `pause` to `p` in `normal`, and `console` to the
backtick in `normal` and `overlay`, in `input/keymap.toml`; the `escape` action opens the menu from Normal mode with no
key pending. Override those sections (or use `-k`) to add or change keys;
`:menu` remains available. Forms and text boxes use the text-key bindings, while
menu navigation uses overlay bindings.

Action rows (`Enter`) run the command they name and close the menu: `:pause`,
`:n`, `:god`, `:demon`, `:leave`, `:t unpin`, `:t save`, `:log rec flush`,
`:d cpu|heap|mutex|trace` and `:replay restart`; Start and Other scenario submit
`:n <scenario>` the same way, and Console opens the console in the menu's place.
Views (`:t`, `:d`, help), the other developer state commands (`:energy`, `:heat`
and the like), `:step`, `:d break`, `:emit`, `:system`, `:region` and
`:replay tick|time` stay on the command line.

Use CLI arguments and `vif.toml` for launch defaults. `[play]` is written back as
it changes, from the menu or the command line, and a scenario change carries it
into the next run. A flag (`-mute`, `-nw`, `-spectate-domain`) sets its value for its
run alone and is never written. Every platform writes it the same way: the `vif.toml` the run read
when it is the player's own, else the user root's, created at the first change; a
browser keeps it in the site's storage
([Filesystem layout §3](filesystem-layout.md#3-resolution-policy)). Only a run
with no user root, or whose `vif.toml` in the player's own root or `-config-dir` is
a special file such as a link to `/dev/null`, a link into a shared root, or a shared
root's own (a `-config-dir` naming the checkout's `wad/` or a system root), or a
browser refused its storage, keeps it to itself; its start says so once
(`Settings changes last this run: a run never writes <file>`, or `this run has no
user root`), but for a special file, which a player links on purpose. A save the
file refuses names it on the status line once (`Settings not saved: <file>: ...`),
and what it held is written with the next change or at the run's end. Saves run off
the frame loop, the last change written as a run quits, restarts or is left. A HUD
pin and `:new!`'s return of the HUD, the free mouse and auto-fire change the run
alone; `:hud`, `:free`, `:auto` or their rows after them write even an unchanged
value. The game speed, HUD pins and standing
breakpoints stay this run's. Exact values outside menu presets remain available
through commands such as `:log stat N`.
