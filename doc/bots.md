# Bots

A bot is a participant driven by a graph instead of a terminal. It holds a roster
slot and a cursor, unless the map places none, and its intents (keys and mouse
alike) pass through the same mode router as a person's, under the same session
rules. Bots are cooperative: they play beside people against the environment.

## Quick start

```sh
vif -bot                              # you and one bot: the scenario's own, or default
vif -bot 2:default                    # you and two default bots
vif -host :7777 -bot 2                # host with two bots; others may join
vif -join 127.0.0.1:7777              #   joining it from another terminal
vif -join 127.0.0.1:7777 -bot 2       # join with two bots of your own
vif -bot -watch                       # watch one bot play; no player of yours
vif -bot -watch -size fit             #   on a map the size of this terminal
vif -bot default -headless -speed max -j   # record a solo bot flat out; Ctrl-C ends it
vif -s cave -bot -watch               # watch cave's own bot fly it, learning on as it goes
vif -s cave -bot -watch -field        #   or what it has learned, teaching it nothing
vif -s cave -bot -headless -speed max # the same flat out on every core, kept at each Ctrl-C
vif -s cave -bot seed -headless -speed max   # learn from its start written by hand instead
vif -replay <journal>                 # replay what it recorded
vif -serve :7777 -size 120x40 -bot 2  # dedicated host with two bots and room for people
vif -serve :7777 -s cave -bot 1:cave  # a host nobody plays: its one bot learns as it is watched
vif -spectate 127.0.0.1:7777          #   spectating it from another terminal, in no seat
```

## Flags

| Flag | Effect |
|---|---|
| `-bot [N[:graph]\|graph]` | Add N bots playing graph. N is 0..16 and 0 adds none; no count is one, and no graph the scenario's own bot, `default` where it carries none ([Writing a graph](#writing-a-graph)). |
| `-bot <verb> …` | Keep bot files and exit: `list`, `create`, `import`, `export` or `clear` with what follows it ([A player's bot files](#a-players-bot-files)). |
| `-watch` | Show the first bot on screen in place of a player; any further bots are seated beside it. Not with `-serve`. A session another run hosts is watched with `-spectate` ([Multiplayer §5.8](multi-player.md#58-watching-a-session)). |
| `-headless` | Run the first bot with no terminal, then print `Bot stopped: N ticks, M actions, R rounds, score S`, the rounds closed and all the run was paid ([Score](#score-and-comparing-graphs)), summed and led by `G games,` where it played several, and for each network of a graph that learned `Bot learned <network>: rounds R of T, recent M, fielding S over C`: the rounds its learner scored this run and in all, their recent mean, and the score of the member it fields with the rounds behind it; for one it only fielded, `Bot fielded <network>: rounds T, recent M, fielding S over C` ([Networks and learning](#networks-and-learning)). Not with `-watch` or `-serve`. |
| `-games <n>` | With `-headless`, how many games a bot alone whose graph learns plays at once, all teaching its learners, or with `-field` only fielding: one more than the cores unless given ([Learning](#learning)). Any other run plays one, and refuses a higher count. |
| `-field` | With `-watch` or `-headless`, a bot alone whose graph learns plays what its populations field and teaches them nothing. No round is scored and no file written. Each round still ends at the graph's `round_seconds`, and headless the run prints a line as each closes, from every game: `Round N scored S in T ticks`, how it ended and what paid ([Telling whether it got better](#learning)). |
| `-speed <rate>` | A watched or headless bot's pace: `1/8`..`8`, or `max` for no pacing. A watched bot defaults to `1`; a solo headless bot runs flat out unless set. |
| `-size <WxH\|fit>` | A bot's own view, watched or headless, default 120x40: the terminal only shows it. `fit` takes the screen's as the run starts, the terminal, window or page that shows it or, headless, the terminal it was started in, and 120x40 with none. A seat takes its holder's screen: a person's terminal as it resizes, or the holder's `-size`, else 120x40. With `-serve` it sizes the map, which otherwise, as with `fit`, the first person sets, or a server's own bots at 120x40. |
| `-seed <n>` | Root seed. A solo bot run depends only on it and the configuration. |
| `-serve <addr>` | A dedicated host with no player of its own; `-bot` seats its bots. |
| `-host`, `-join` | Keep your player; bots join beside you. |
| `-config-dir <dir>` | The first root searched for `bot/<name>.toml`. |
| `-j` | Journal this process's front instance: your player, or the watched or headless bot. |
| `-check` | Validate every bot graph in the configuration roots, the scenario's own and the embedded ones, with the rest of the configuration. |

## Compositions

| | On the host | On a guest |
|---|---|---|
| A person | `vif`, or `vif -host <addr>` | `vif -join <addr>` |
| A person with bots | `vif -bot N`, `vif -host <addr> -bot N`, or `:bot add` | `vif -join <addr> -bot N`, or `:bot add` |
| Bots alone | `vif -serve <addr> -bot N`, or `-bot N -watch` / `-headless`, with `-host <addr>` to let others in | `vif -join <addr> -bot N -watch` / `-headless` |

## Ownership and leaving

A bot belongs to the run that started it, its holder, and joins on an in-process
stream the holder serves, which spends no join budget. A run in no session first
opens one with no listener, which only its bots can join, so a browser seats bots
solo too. `:host` opens that session to others, `:join` takes the bots along
into the session it joins, and `:leave` takes them out of one with the run.

| Bot of | Admitted | Leaves when |
|---|---|---|
| the host | by the host, as any joiner | the host ends, it is dropped, or a `-serve` host begins its drain |
| a guest | through the guest's own way to the host, the authority deciding | the guest leaves or loses its session, or it is dropped |

- After a hand-off, a holder that inherited authority admits new bots itself; a
  guest keeps seating bots through whoever holds authority.
- A person who joins at a guest's `-relay` address plays through the guest the
  same way but is not its bot: it holds no holder, is dropped on its own, and
  keeps its slot when the guest leaves. It seats bots of its own and relays for
  others as any run does, however many relays stand between it and the host.
- When its holder leaves, a bot's cursor waits as a Wraith with the holder's and
  goes when the holder's does: after two minutes, or when it is dropped. A holder
  that comes back seats its bots again, and each takes back its own place.
- A seated bot belongs to its holder, so it is never a candidate: the
  succession list holds only independent participants. A watched or headless bot is one and
  takes over as any other does, where its run says so (`-listen`, `[play] takeover`).
- A bot's defeat or crush ends the game only where no person holds a place.
  Every cursor there is a bot's: a seat, or a run `-bot` plays itself. Beside a
  person, one who is away included, the bot comes back a second of game time
  later. It comes back as a new game makes it, at the cell and with the heat,
  energy and loadout a cursor starts on. The game then ends at a person's
  defeat, at `:n`, or when the last person's place is given up while a bot is
  down ([Multiplayer §5.4](multi-player.md#54-wraiths)).
- `:bot drop <slot>` drops one of your bots; the host may drop any player's.
  `:player drop <slot>` (host only) drops a player with all its bots, one bot,
  or a run a bot plays itself, which `:bot drop` does not reach.
- `:leave` takes your bots out of the session with you: they leave it first and
  are seated again in the session your run goes on in, each taking back the place
  it had. A run that loses its host and finds nobody to take over goes on the same
  way, keeping every other player's place too where its session migrates.
- A dropped person starts a new local game without its bots; a dropped watched or
  headless run stops. A dropped player is kept out of that session: its key, and
  its account where the roster holds one, is refused there.
- A headless bot ends once its host leaves and no participant, itself included,
  takes over; one that takes over plays on with its own bots, as any session only
  bots occupy does. A watched bot plays on alone, as the fork.

## Commands and the menu

| Command | Effect |
|---|---|
| `:bot [N[:graph]\|graph]`, `:bot add …` | Seat more bots, one where no count is given; a solo run first opens a session only they can join. A count of 0 is refused. |
| `:bot drop <slot>` | Drop one of your bots, or as host any player's. |
| `:bot list` | Every graph a seat can play with what it has learned here, then this run's bots: slot, graph, joining or leaving. |
| `:bot create`, `import`, `export`, `clear` | Keep a player's bot files ([below](#a-players-bot-files)). |
| `:player` | List the slots: `3 player`, `3 alice` for a signed-in player, `4 bot of 3` for a seat, `6 bot` for a run a bot plays itself, or `5 player (away)` for one who left. |
| `:player drop <slot>` | Host only: drop a player and its bots, or one bot. |

Slots accept `10`, `A` or `0xA` for the cursor marked `A`. The
[configuration menu](config-menu.md#bots) offers the same operations.

Which bot a seat plays is its player's to choose, and each plays what the
player's runs have taught it in the scenario, or what its graph writes where
they taught it nothing. After `-bot`, after `:bot` and in the menu alike:

- no graph: the scenario's own, the model it carries, or `default` where it
  carries none;
- `seed`, or any other the scenario carries: as `cave`'s start written by hand;
- `default`: the shipped generic bot;
- `mine`, a copy of yours to train on: `create mine import cave` or `import
  seed` first, a run of it alone learns, and `clear mine` starts it over;
- a fresh one: `create mine`, the scenario's own with no weight;
- a graph you wrote: its path, or its name once it is in the user root's `bot/`.

A graph of the scenario's or `default` that your runs taught plays as taught;
`clear` it to have what is shipped again, or train a copy and leave it be.

The words after `-bot` are the words after `:bot`, one grammar
(`parameter.BotVerbs`): `-bot`, `-bot 2:cave` and `-bot add 2:cave` seat bots as the
run starts, `-bot drop` is refused, a run's alone, and `-bot` with a verb that
keeps bot files acts, prints and exits, for the scenario `-s` names.

A watched bot takes `:`, the menu keys, the help key and the backtick. While you
hold its command line, the menu, help or the console, its graph supplies no input:
a run in a session keeps ticking, a solo run waits.
`:n`, `:pause`, `:speed`, `:step`, `:journal`, `:bot`, `:bot drop` and `:player`
work there, and what
its viewer changes of `[play]` or the zoom is saved as a player's is: a preference
is the operator's, whatever the run presents. What the bot plays under is its own
and reads `Unavailable while a bot plays`: `:auto`, `:mouse`, `:free`, `:wait` and
`:edge`, the grants such as `:god` and `:energy`, and `:emit`, `:system` and
`:region` ([Input §9](input-and-modes.md#9-command-mode)).

### A player's bot files

The user root's `bot/` holds a player's own graphs, `<name>.toml`, beside what
every graph learned ([The population file](#the-population-file)). The verbs
that keep them take a fixed count of words and print a line each, in a run as
status messages the console lists. What stands between double quotes is one
word, so a path may hold a space: `:bot export cave "my model.toml"`. A browser
has no files and reads `Bot files unavailable in a browser`; it lists, and
clears what its page keeps of what a bot learned.

- `list [<scenario>]`: each graph a seat can play and whose it is, in the order
  the roots are searched, then the scenario's and the shipped `default`, with
  each population it keeps in the run's scenario, or the one named: `raid 814
  rounds, recent 51440, fields 140138 over 12`.
- `create <name>`: a new graph of yours, the scenario's own with no weight,
  which learns from nothing. A name is one word that is no count and no verb.
  - `create <name> import <graph>` copies that graph's document whole.
  - `create <name> import <graph>.<networks>` copies it with the weights of
    those networks alone, so one population starts from a scenario's and
    another fresh: `-s cave -bot create mine import cave.kraken`.
- `import <graph>[.<networks>] <name>`: writes a graph's weights, every
  network's or those of the ones named, into a graph of yours that exists
  (`bot.Graph.Fit`).
  - A weight goes by its input's name, its output's and its hidden unit's place;
    one yours has and the other lacks is zero.
  - A network, an input, an output or a hidden unit yours lacks lands nothing:
    a network is taken whole or not at all.
  - What a population of yours already kept still plays, and learns on, the
    new weights a candidate among its members; `clear` it to start from them.
- `export <graph>[@<scenario>][.<networks>] <file>`: the graph's document with
  the member each of its populations fields, or those of the networks named,
  and what it wrote where none is proved: a file a scenario carries as its bot,
  or another player imports. It reads back the same genome bit for bit
  (`bot.Graph.Document`), each weight not zero written under its network's own
  table, beside its inputs: a hidden unit a `[[network.<n>.units]]` table and
  an output a `[network.<n>.<unit>]` one.
- `clear <graph>[@<scenario>][.<networks>]`: removes what the graph of that
  name learned, every network's population or those of the ones named, which
  start over. A run learning one starts it over too, as it next saves.

`<graph>` is a graph as `-bot` names one, by its name or a file's path, or
failing that a scenario's name, for that scenario's own bot; `clear` takes a
name alone. `<networks>` after its dot are those of its `[network.<name>]`
named, one or several joined by commas (`cave.raid,kraken`), and `<name>` a
graph of yours by its name. The scenario is the run's, `-s` on the command
line, unless `@<scenario>` names another: the graph is then found in that
scenario and its populations are that scenario's (`clear default@td`).
A population is read by one rule, by a run, `list`, `export` and `import`'s
note alike: its `layout` is the network's, its `scored_by` the document's
`score` and its `version` this build's. Any other is none.

## Telling cursors apart

Every other cursor is marked with its slot, `0` to `F`; yours, or the one you
spectate from, is unmarked. A player who left is drawn as its mark alone, in its
color, where it stood, until it is dropped two minutes later. The status bar's
`4P:1` means four cursors, yours in slot 1. `:player` tells players from bots and
names each bot's holder. Slots identify cursors for this session only, and a
dropped player's slot may be reused.

## Pause, speed and session lifetime

- A session stops only by its host: its `:pause`, or `p`, stops every participant
  and spectator at the same tick, bots included, until the next one. A watched bot
  whose run hosts gives it from its own terminal, by `p` as by `:pause`; a guest's
  is refused, a bot's run included, and a `-serve` host has nobody to give one.
- A menu or the command line pauses a person's host only while every other
  participant is its own bot; its bots stand still with it, and anyone joining ends
  that pause. A watched bot in a session plays on under them.
- A session runs at its host's `:speed`, which no guest changes. `-speed max` is
  for one solo watched or headless bot.
- Bots count as occupancy. A `-serve` session only its own bots occupy plays on
  until a termination signal, which sends them away at once; in the fleet, also
  until the session Job's one-hour deadline, which a standing session has none of
  ([The session fleet §9](kubernetes-fleet.md#9-the-session-routes)). A guest's bots count only while the
  guest is in the session.
- A site's session takes the bots its players bring, as any session does:
  `-join <link> -bot N`, `:bot add`. Its own, which the site runs, are the Bots
  field of the menu's Request a session; a site offers as many as it chooses, and
  lixen.com none yet ([The session fleet](kubernetes-fleet.md)). `-join <site>`
  asks for none: `-bot` there seats yours.

## Writing a graph

A graph resolves as a path, then as `bot/<name>.toml` under `-config-dir`, the user
root, the checkout's `wad/` beside a `bin/` binary, `/usr/local/etc/vif` and
`/etc/vif`, a player's own; then as the bot of that name the run's scenario
carries; then as the embedded `default`, the generic bot, bound to no scenario.
`make install-config` installs `default` into the user root. `-d` does not pin
bot graphs.

A scenario carries the graphs made for its map among its own files, its bots,
which its entry lists, as `cave`'s does:

```toml
bots = ["bot/cave.toml", "bot/seed.toml"]
```

- Each is a graph, named by its file as a root's `bot/<name>.toml` is, one word
  with no dot. They are part of the scenario: digested with it, sent with it to
  a session's guests, parsed by `-check`.
- The first is the scenario's own bot: what a seat that names no graph plays, from
  `-bot`, `-bot 2`, `:bot` and `:bot 2` alike. A scenario that lists none has
  `default` play.
- The embedded scenario lists none: `default` is what `-bot` seats there.
- A player's graph of the same name plays in the scenario's place, so a copy is
  how one is changed, which `create <name> import <graph>` writes
  ([A player's bot files](#a-players-bot-files)); what any of them learns is
  kept in the user root ([The population file](#the-population-file)).
- A run that joins a session resolves its graphs once it has joined, against the
  session's scenario. A seat held over a change of scenario whose graph the new
  one does not carry plays the new one's own.

### Document

One self-contained TOML file in the [FSM dialect](fsm-reference.md):

| Table | Holds |
|---|---|
| `[bot]` | `actions_per_second`: intents sent per second of game time, default 12. `auto_weapon`, `auto_special`: the auto-fire its run starts each game on, as `[play]` spells them, each the embedded `[play]`'s where unset. `learn = true`: a solo run evolves the networks' weights; without it the graph learns no more and still plays what was kept for it. `round_seconds`: the game time after which a solo run of a graph that learns ends a round the game has not, default 0 for never. `score`: what pays the bot, each name a [source](#score-sources) and its number what one of it pays, or an event's with the payload field that names its owner (`EventGoldCompleted.entity = 25`); `learn` needs one ([Score](#score-and-comparing-graphs)). `inputs`: the sensors every network reads ahead of its own ([Networks and learning](#networks-and-learning)). |
| `[network.<name>]` | A policy `Steer` runs: `inputs`, `hidden`, `outputs` and, if any, weights written by hand. |
| `[regions.<name>]` | `initial` only. Regions update in name order, so what one queues in a step goes ahead of a later one's. |
| `[states.<name>]` | States as in a scenario: hooks, transitions, `parent`. |
| `[macros]` | Inline macros, expanded at load. |

Anything else is refused at load: `description`, `[systems]`, `macro_files`, a
region's `file`, `enabled_systems`, `disabled_systems`, `only_systems` or
`background`, and, as in a scenario ([FSM reference](fsm-reference.md#notes)), a
key no table, action or guard reads or a value of the wrong type. Queued intents
wait in a queue of 256; an intent that finds it full is dropped and counted.
Allowance left idle builds up to one second's worth.

### Actions

| Action | Payload | Queues |
|---|---|---|
| `Intent` | `name`: a canonical action name (`internal/input/actionnames.go`), `mode_append` among them though no default key binds it, or a list drawn from, or `press` or `release`; `count`: a number or a `[min, max]` range drawn from; `char` for a char-wait action, or the key `press` presses and `release` lets go; `hold` for `press`: ticks, or `true` until its `release` | one key press or release |
| `Text` | `text` | one character per rune |
| `TypeGlyph` | none | the glyph under the cursor, switching to Insert first; nothing when there is none |
| `PointAt` | `target`; `key` picks the `button` on that key; `fire = true` clicks instead of moving; `away = true` aims away | a pointer move or click |
| `Steer` | `network`: the `[network.<name>]` to run, which a graph with one may leave out. `outputs`: those of the network's this `Steer` acts on, every one when none is named | a pointer move to the cell that network names, after the special attack and main fire where it asks for them |

`Intent` refuses an action that only opens a key sequence (`operator_delete`,
`prefix_g`, `prefix_macro_play`, `marker_glyph_*`), `repeat_change`, whose change
a graph names instead, one that opens or works the command line, the menu, help or
the console, and a pause; `quit` ends the run, and `escape` leaves a mode, opening no
menu from Normal. `press` presses a key a scenario captured, as a
typed key or a click on its button would, and does nothing while the key is not
captured. The bot lets go of every key it presses, at once, after `hold` ticks,
or with `hold = true` at a `release` of the key, so each press crosses its own
release and the bot's slot reports releases ([Input and modes](input-and-modes.md)
§1). A press of a key it holds lets go first, a `release` of one it does not hold
sends nothing, and play stopping ends its hold as it ends a person's. A press and
its release are one action; a `release` is one of its own.

`PointAt` aims at the nearest target of its class, clamped to the cells the view
shows, and for `glyph` at the left edge of that text run. If the cursor may not
enter the cell, it lands on the nearest shown cell it may enter, and does nothing
when none is shown. A `button` is aimed at its shown cell nearest the cursor, and
a click presses its key wherever the cursor stands; one the view does not show
draws a move toward it and no click, which would fire where it landed. `away`
aims at the target's mirror through the cursor, or, when the view's edge pins the
cursor in line with it, at the shown open cell farthest from it; it refuses
`fire`, `button` and `random`, and does nothing while the target is on the cursor
or no cell gains ground.

### Guards

| Guard | Args | Passes when |
|---|---|---|
| `HasTarget` | `target`, `key`, `within` | a target of the class exists, within `within` cells when non-zero |
| `OnTarget` | `target`, `key` | the cursor's cell holds one |
| `InMode` | `mode`: `normal`, `visual`, `insert`, `search`, `command`, `overlay` | the router is in that mode |
| `Chance` | `percent`, 1..100 | a draw from the bot's own stream |
| `Idle` | none | the intent queue is empty |
| `Own` | `field` | that event payload field names the bot's own cursor |
| `ScenarioVar` | `name`, `op`, `value` | that variable of the scenario's machine compares to `value` as `op` says, 0 where it set none |
| `ScenarioState` | `region`, `state` | that region of the scenario runs in that state |

### Targets

A target is one of the kinds the [catalog](#kinds) marks as
one, the nearest of it to the cursor.

Distance counts rows twice, as the terminal draws them. `HasTarget` and `OnTarget`
see the whole local world; `PointAt` reaches only what the view shows. On a map
without cursors only buttons are sighted: `PointAt` clicks the leftmost, or the
one on `key`, at its middle and moves nowhere, `HasTarget` passes only without
`within`, and `OnTarget` never does.

### Events

A transition may name an event as its trigger. A bot sees the events its own
instance dispatched during its previous step, in dispatch order, before this
update's `Tick` transitions. Payload guards, `Own` and `capture_vars` read them:

```toml
{ trigger = "EventCursorDefeatState", target = "Down", guard = "And", guard_args = { guards = [
    { name = "Own", args = { field = "entity" } },
    { name = "PayloadBoolEquals", args = { field = "defeated" } },
] } },
```

It does not see the event queue, crossings the session has not yet released, or
ticks run while you hold a watched bot's command line.

### Shared vocabulary

The [FSM reference](fsm-reference.md)'s generic actions and guards work too:
variables, `StateTimeExceeds`, `And`, `Or`, `Not`, payload guards, region control
over the bot's own machine, status guards over the bot's own registry (bare keys
such as `heat.current` are its own slot, `player.<n>.*` any slot), and config
guards over its own view. Actions that write the world are refused at load:
`EmitEvent`, `EnableSystem`, `DisableSystem`, `ReconcileSystems`. `vif -schema`
lists the bot's vocabulary, these left out, beside the scenario's, and what a
network reads and asks for.

### Timing and randomness

- A graph updates once a tick, every 50 ms of game time.
- `PointAt`, `Steer` and `TypeGlyph` read the world, so each acts only when all it
  queues is sent before the next tick. `Intent` and `Text` queue regardless; wait for
  them with `Idle`.
- Draws come from the bot's own stream, seeded from the session seed and its
  participant. A payload with no choice draws nothing, so a fixed sequence leaves
  the stream alone.

### Examples

A fixed sequence:

```toml
[bot]
actions_per_second = 8

[regions.play]
initial = "Out"

[states.Out]
on_enter = [
    { action = "Intent", payload = { name = "motion_right", count = 12 } },
    { action = "Intent", payload = { name = "fire_main" }, delay_ms = 500 },
]
transitions = [{ trigger = "Tick", target = "Back", guard = "StateTimeExceeds", guard_args = { ms = 1500 } }]

[states.Back]
on_enter = [{ action = "Intent", payload = { name = "motion_left", count = 12 } }]
transitions = [{ trigger = "Tick", target = "Out", guard = "StateTimeExceeds", guard_args = { ms = 1500 } }]
```

The shipped [`default`](../internal/asset/bot/default.toml) types text left to
right, backs off a threat on it and collects nuggets between walks:

| State | Does | Moves on |
|---|---|---|
| `Seek` | points at the nearest glyph | to `Flee` if a threat is within 3, `Gold` if gold exists, `Nugget` if one is within 12, `Type` on a glyph, `Walk` with no glyph |
| `Type` | types the glyph under the cursor | to `Flee` as `Seek` does, else to `Seek` once off text |
| `Gold` | jumps to gold and types it | to `Seek` when off gold, 1.5 s after entering |
| `Walk` | now and then moves 2 to 10 cells, and points where its network `walk` asks | to `Seek`, `Gold` or `Nugget` once one exists; at 1% an update to `Leap` |
| `Flee` | points away from the nearest threat | to `Seek` once none is within 5 |
| `Leap` | clicks a random shown cell | to `Walk` after 0.4 s |
| `Nugget` | jumps to the nugget | to `Seek` after 0.3 s |
| `Fire`, in the region `special` | has `walk` ask for the special attack, whatever the states above do | never |

The other shipped bots, and what each scores, are under
[The shipped bots](#the-shipped-bots). Run `vif -check` after editing a graph:
it prints `bot ok: <path>` for each graph that loads and fails naming each that
does not. A graph outside every root is checked by putting it under `<dir>/bot/`
and running `vif -check -config-dir <dir>`.

## Score and comparing graphs

A bot has one measure: what its document's `[bot] score` pays for what its own
steps did. Players have no score.

    score = { travel = 1, kill = 5, hit_points = 12, kraken = 1 }

- A name is a [source](#score-sources). Its number is what one of it pays. A
  source left out pays nothing. A document with no `score` scores 0 and may
  not learn.
- A name may be an event's instead, with the payload field that names its
  owner: `EventGoldCompleted.entity = 25` pays 25 for each such event whose
  `entity` is the bot's own cursor. So a scenario's bot is paid for an event no
  source names, with no Go. The load refuses an event or a field there is none of.
- A kill is paid by one source: `hit_points`, `kraken` or `kill`, whichever
  measures it.
- No source pays for time. A run may close a round by the clock
  (`round_seconds`), and pay for time would pay a ship for outlasting it.
- No source pays for a defeat. A defeat ends every round, so it tells no round
  from another.
- A kill a session's guest only predicted is paid once it is proved.
- `default` pays every source. `cave` and `seed` pay the four of the line
  above.

**A round's score** is what was paid in it, and is what learning reads. A round
is one game, from its start to the new game its own play brought on. In `cave`
the scroll halts while a Kraken is up. Shooting it down is what pays there, and
the sooner it is down the further the round travels.

The score is in the `-headless` summary, the `bot stopped` log record and a
seat's `bot left` record, each beside the rounds closed and, in the records,
what each population behind the bot fields (`fielding`). It is all the run was
paid, the round in play included. From a checkout with `bin/vif` built,
`./script/test.sh botscore [graph-file] [seeds] [secs]` plays `default` as
written, its learning left off and under a user root of its own, where nothing
is kept for it, headless and flat out at 120x40 for `secs` (60) over seeds
1..`seeds` (4) on the embedded scenario and `td`, and prints each scenario's
sum. Given a graph file, it fails unless that graph beats `default` on every
scenario. Each graph is read by the score its own document declares. It appends
a `stop` region (states `StopWait` and `StopQuit`), so a graph cannot use those
names.

A graph with no network is compared in seconds: a 60 s round at 120x40 under
`-headless -speed max` takes 0.1 to 0.2 s. At `-lv debug -log-stdout` each FSM
transition carries a tick that restarts with the game, so `cave`'s
`"to":"PlayerCrushed"` and `"to":"PlayerDied"` lines are round lengths, as
`magic`'s `"to":"Fallen"` are under a `-script` of `press` intents and `-ls fsm`.

## Networks and learning

A graph may declare networks: policies whose weights are numbers a search can
tune, where a graph's states are not. `Steer` reads a network's inputs, runs
them through it and acts on its outputs: it asks for the special attack where
they ask, then points the cursor at the cell they name.

A network needs the pointer free, so a bot's run starts each game on the
embedded `[play]`'s pointer and camera edge, which bounds where it points,
whatever the player's own says, and on the auto-fire its `[bot]` names; its
viewer changes none of them. Every shipped bot takes `auto_weapon = true` and
`auto_special = false`, its weapons firing by themselves, and gives its networks
the output `special`: the special attack is a network's to ask for, and each ask
costs one action of the bot's rate. A graph whose `auto_weapon` is false gives a
network the output `fire` too, and the weapons fire where it asks. Left to
auto-fire in `cave` it spends, in a game's first seconds, the heat a ship lives
on once its energy is gone.

```toml
[bot]
inputs = ["ceiling", "floor", "column"]

[network.kraken]
inputs = ["kraken_near_x", "kraken_near_y"]
outputs = ["move"]
x = { kraken_near_x = -1.0, column = -0.1 }

[network.raid]
hidden = 6
inputs = ["species_x", "species_y", "species_near_x"]
y = { species_y = 0.9, hidden = [0.5] }
units = [{ species_near_x = 1.0, bias = -0.2 }]

[states.Fly]
on_update = [
    { action = "Steer", payload = { network = "kraken" }, guard = "HasTarget", guard_args = { target = "kraken" } },
    { action = "Steer", payload = { network = "raid" }, guard = "Not", guard_args = { guard = { name = "HasTarget", args = { target = "kraken" } } } },
]
```

- A network's name is lowercase letters, digits and underscores, as it is part
  of a file's name.
- `inputs`: what it reads, in the order its weights take them, after those
  `[bot] inputs` lists for every network of the graph. Each is a name of the
  [catalog](#inputs): the nearest of a kind by rank and field (`species_x`,
  `species2_near_y`, `landing3_soon`), the rock's edges, the first cell that
  blocks the cursor each way, and the bot's own readings.
  - Each reading covers the cells the view shows and keeps to its scale. What
    is not sighted reads 0.
  - An offset grows with distance. Only a nearness lets one weight back off
    what is close and leave alone what is far.
  - List every one of a kind the scenario can field. `cave` flies three
    raiders at most, so its `raid` reads all three and their three landings:
    reading two would drop one for no reason the network can know.
  - From nothing a lean set starts faster. `raid` on 14 inputs, the nearest
    raider and landing with the rock at the ship and just ahead, fielded 13,484
    and 12,563 held out after nine million ticks where its 39 fielded 7,361
    and 7,674, as `default`'s `walk` learns faster on 17 than on 161. From
    `seed`'s weights the 14 showed no gain over three seeds: 60,245, 59,295
    and 133,884 against 91,237, 133,803 and 73,308. `import` fits a lean
    model into a graph that reads its inputs and more.
  - The rock's edges are the view's own where no rock stands, as at `cave`'s
    Kraken. Loot has no input: a drop homes on its owner.
- `hidden`: the tanh units between the inputs and the outputs, 0 to 32.
- `outputs`: those it has of the [catalog's](#outputs), `special` and `move`
  when it lists none. One left out is never asked for and has no weights. Each
  unit of an output (`special`, `fire`, `x`, `y`) is the sum of its weights
  over the inputs, plus its weights over the hidden units, plus its bias. A
  weight lies within 4 either side of zero.
  - `fire` is had only by listing it, and only in a graph whose `auto_weapon` is
    false: elsewhere the weapons fire by themselves, and the load refuses it.
- Which network steers is the graph's to say, in the dialect's own words: a
  guard on each `Steer`, as the example steers by `kraken` while `HasTarget`
  sights a Kraken and by `raid` otherwise, or a state for each, as `default`
  steers by `walk` only in `Walk`. A network carries no condition of its own,
  so guards that overlap have two networks steer in one update.
  - A stage whose readings mean something else is another network's. `cave`'s
    `raid` once steered until a Kraken was sighted, over the open map before
    it too, where the rock's edges read as the map's own and low is the safer
    place: its rock weights learned to push down, and the ship hugged the floor
    of every cave. Held out, that model centered lost 18 rounds of 64, 16 to
    the Kraken. `cave` now steers by `kraken` from a cave's opening until its
    Kraken is down (`ScenarioState`), and centered loses 8 of 192.
  - A `Steer` may act on part of a network (`outputs`). `kraken` flies that
    map by its `move` alone and asks for the special attack only once a Kraken
    is sighted: asked from the cave's opening it spends the heat the fight
    needs. `seed` with a `special` that always asks shoots down 3.4 Krakens a
    round that way, and 1.5 asking from the opening.
- Weights: a unit's table (`x`, `y`, `special`, `fire`) gives its weight from
  each input by name, its `bias` and, as `hidden`, a weight for each hidden
  unit in their order. `units` lists a table for each hidden unit: its weight
  from each input and its `bias`. What is not written is zero.
  - A network with no weight written neither reads nor asks, and the ship
    holds still.
  - A move is an offset from the ship in view widths and heights, taken each
    update. A positive weight on a thing's offset closes that share of the gap
    an update: in `cave`, 0.6 to 1.2 on `species_y` holds a raider's row.
  - A negative weight on an offset runs the ship to the rock. Back off
    through a nearness, and pair it with a centering term: `column` across,
    `ceiling` and `floor` down.
  - A small bias is a steady drift: a move is a cell once it reaches half of
    one, 0.0042 in `x` and 0.014 in `y` on the 119 columns and 36 rows a
    headless bot's screen shows.
- Cost: a network is read and passed once an update, however many guards and
  `Steer`s ask. A `Steer` scans the world only for the kinds its inputs name
  and allocates nothing. In `cave` reading and passing take 1.2 µs while
  raiders fly and 3.8 µs with a Kraken up, of a tick's 180 µs.

### Learning

**What is learned.** The weights of each network of a graph whose `[bot]` says
`learn = true`. Each network has a learner and a population of its own. The
graph's states and rates are not learned. A graph plays what its populations
field whether or not it still learns: take `learn` out to hold a model where it
stands, and `clear` it to play what the document writes.

**When.** Only while the bot plays alone, round by round: a round teaches its
learners when no cursor but the bot's own held a place from its start to its
end. Each such round plays one candidate for each network and scores it. Any
other round is not its own, as another's defeat ends it, and plays what its
population *fields*: the member its rounds have proved best, or the weights
its graph writes where none is proved.

- A `-watch` or `-headless` run of the graph with no session is alone.
- So is a bot in a session only its cursor holds: its own run hosting with
  nobody joined, and the one seat of a host nobody plays (`-serve -bot
  1:cave`), whoever spectates. A seat beside its player never is.
- A cursor that joins, a Wraith's while it waits included, ends that: the
  round in play scores nothing, and the bot learns again from the next round
  it begins alone.
- Alone is read off the cursors, never the transport, which a world keeps once
  it is attached (`Membership.attachResourceLocked`; `:leave` opens a session
  of the run's own), so it turns true again when the others' cursors go; a
  joining seat holds no cursor of its own for its first ticks, so a run beside
  it reads as alone there (`Membership.Alone`).
- `-field` has a run alone field instead: it reads the model and teaches it
  nothing.

**From what signal.** [A round's score](#score-and-comparing-graphs), split
between the networks by who steered.

- The ticks of a round belong to the network that steered last, until another
  steers. A network's part of the round is what the score paid in its ticks.
- In `cave`, `kraken`'s part runs from the cave's opening for its Kraken to
  that Kraken's death or the round's end, and `raid`'s is all the rest.
- A candidate whose network never steered in a round stays in play until a
  round reaches it, so no round scores a network that did not play it.
- A round ends when the game starts over by its own play, as at a defeat. One
  that lasts `round_seconds` of game time is closed by a new game the run asks
  for, and scored as far as it came. A round the operator ends (`:n`) scores
  nothing.
  - In a session only its host starts a game. A bot that hosts closes its own
    rounds, and a host nobody plays closes its seat's. A guest's bot alone in
    another's session plays each round to the game's own end.
- Every shipped bot closes a round at half an hour. The limit must span what
  pays: the embedded scenario pays by its Krakens, about five in half an hour,
  and a run closing rounds every five minutes learned nothing there.

**How the search goes.** Each learner drives the `StreamingEngine` of
`lixenwraith/genetic` ([AI §3](ai-physics-and-evolution.md#3-genetic-library)):
an archive of 32 members, each a genome with the mean score of the rounds it
has played and their count.

- A run first plays the weights its graph writes, where it writes any, in each
  of its games until a round has scored them. While they are the archive's only
  member, the next candidates are those weights with three in a hundred, one at
  least, stepped by a normal draw of 0.12.
- Where the graph writes none, a new population's first candidates are drawn at
  random, each weight about zero with a spread of 0.12: 32 as they are taken,
  then two its engine had queued.
- After those a candidate is bred from two members, each the best by its plain
  mean of three drawn at random. It is mostly one parent's, mixed a hidden unit
  or an output at a time, with three weights in a hundred stepped by a normal
  draw of 0.24, which is 0.03 of a weight's range. A child that comes out a
  member's copy is that member played again.
- Every third candidate is a member played again, which the learner names to
  its engine. By turns it is the unproved member the archive trusts most, and
  whichever of the fielded member and its rival has played fewer rounds. A turn
  with none of its kind takes the other's.
- A round is mostly luck, so the archive ranks a member by a *trusted* mean:
  its mean weighed as if eight more rounds had scored the population's recent
  mean. Eight lucky rounds then do not outrank thirty good ones.
- A member with eight rounds is *proved*. The proved rank above the rest, eight
  of them at most. The other 24 places are probation.
- A candidate whose first round is trusted above the last member of a full
  archive plays a second round, and enters or not on that one alone, since the
  first was picked for its luck. It takes the place of the last on probation.
- When a ninth member is proved, the least trusted of the proved leaves at the
  next newcomer's round, and that newcomer enters whatever the round scored.
- A member that left the archive with a round of it in play comes back, if that
  round ranks it in, on the mean of all its rounds, counted as one.
- The member fielded is the most trusted of the proved. Its *rival* is the
  next.

**Several games at once.** A headless run alone and flat out plays its graph in
`-games` games at once, each on a seed drawn from the run's. All of them teach
the one learner of each network and keep its one file.

- The count is one more than the cores unless `-games` names it. A game whose
  round closes ahead of the others' ticks waits for them, and the extra game
  uses the core it frees.
- Rounds close into the learners in the order of the tick they closed at, then
  of their game. One seed and one count of games therefore search alike however
  the cores run them, and `-games 1` learns as a watched run does.
- A run its graph quits ends every game at the tick its own reached. A game
  ahead of it has played past that tick all the same, so the ticks and actions
  a run sums over its games are not reproducible as its populations are.
- A core plays 4,700 to 7,000 ticks of `cave` a second. Five games on four
  cores play 27,000 a second where one game plays 6,900.

**Start, stop, reset, export.** A bot alone plays `-size`, else 120x40, watched
or not, so a watched run and a headless one teach the same population:

```sh
vif -s cave -bot -headless -speed max      # learn flat out, a game on every core
vif -s cave -bot -watch                    # the same population, watched at speed 1
vif -s cave -bot seed -headless -speed max # learn from the start written by hand
vif -s cave -bot -headless -field -seed 101   # what is fielded over fresh rounds, a line each
vif -s cave -bot list                      # what each population holds
vif -s cave -bot clear cave                # start cave's populations over
vif -s cave -bot clear cave.raid           #   or one network's
vif -s cave -bot export cave model.toml    # what is fielded, as a bot document
vif -s cave -bot create mine import cave   # a copy of yours to train, cave's left be
```

Ctrl-C stops a run, which saves as it stops. A run stopped inside a round
scores nothing for it: flat out a round closes every second or two, and watched
at speed 1 a round the ship survives is half an hour.

**Telling whether it got better.** A model is read three ways, and only two
can be trusted:

- `recent` is the mean score of the learner's last 200 or so rounds, candidates
  and all. No luck picked those rounds, so it is the figure to compare two runs
  or two settings by.
- `fielding S over C` is the archive's own mean S for the member it fields,
  over the C rounds it has played. It overstates: the members still in an
  archive are those whose luck held. In runs from nothing it was 1.7 to 3 times
  what the same member scored held out.
- *Held out* is what the fielded members score over fresh rounds, on seeds the
  run never played, with no learner. It is what a seat will play. `-headless
  -field` reads it, on a `-seed` no learning run played. With an empty user
  root it reads the document's own weights. Its games tell their rounds in the
  order a learning run's close into its learners, and a round a game closes
  past the run's end is not told. So a run its graph quits prints the same
  lines for one seed and one count of games.

A held-out round is a line: `Round 3 scored 132000 in 30122 ticks, ended by its
game under kraken: kraken 119700, raid 12300; hit_points 8200 over 14, kraken
119700 over 7, travel 4100 over 4100`.

- How it ended: `ended by its game`, as at a defeat, `closed at its limit`, or
  `cut short` by an operator's new game or a session's.
- `under` names the network that steered last: a round lost under `kraken`
  with seven shot down met eight.
- Each network's part follows, where the graph has several, then each source
  that paid: what it paid over how many of it.

A member's own mean does not say what it is worth: its rounds were flown beside
whichever candidates the other learner had in flight, and few of them. Thirteen
of a `raid` archive's members were each held out over 100 rounds beside the
`kraken` its run fielded:

- Beside that one `kraken`, a member's own part ordered the thirteen as the
  pair's score did, at a rank correlation of 0.98. The part is no wrong
  measure of a network.
- The plain mean ordered them at -0.15. Four stood above their title's, on one
  to eight rounds, and held out from level with it to 133,837 under.
- The trusted mean ordered the eight proved at 0.83, the plain mean at 0.40,
  and the member fielded held out best of them, with one other.
- That other had 83 rounds at a mean a quarter under the title's: old rounds,
  flown beside a `kraken` population that has since improved, and never flown
  again, as a proved member that is neither fielded nor its rival is not.

Luck is wide in `cave`: a round scores from a few hundred, lost in the first
cave, to 375,000 for nine Krakens down in its half hour. Read a median and
what ended the rounds beside a mean, on several seeds. Between two samples of
100 held-out rounds the mean of `cave`'s model moves by 13,000. What a run
fields when it stops moves by more: two runs on one seed, whose learners
differed only in a population's first fifteen rounds, fielded 28,511 apart.

A watched run's bar says what each round came to as it closes and how far each
learner is: `Round 12 scored 5480 | kraken recent 2210, fielding 2790 over 9 |
raid recent 4100, fielding 5300 over 31`. A headless run prints `Bot learned
raid: rounds R of T, recent M, fielding S over C` for each learner as it stops,
and each save writes a `bot population kept` log record. A run that only fields
says the same of each population it read, and the figures do not move; headless
it prints `Bot fielded raid: rounds T, recent M, fielding S over C`.

#### The population file

A network's population is kept in the user root as
`bot/<graph>.<scenario>.<network>.json`, written each half minute of play and
as the run stops. A browser keeps it as a document of its page, in the
browser's storage for the site, as it keeps the settings
([Platforms](multi-platform.md)). The learner lives beside the driver, outside
the world and its captures. The file is JSON because one cut short never
parses, where a TOML one could read as fewer members. It is for the user alone,
as the sign-ins are (made 0600, refused when others than its owner may read or
write it), written under `bot/`'s lock, and at most 10 MiB, which even 32 hidden
units in each of 32 members stay far below.

An install asked to purge (`make install-config purge`) removes
the user root's `bot/` whole, a player's graphs and populations with it: copy
them out first ([Filesystem §4](filesystem-layout.md#4-installation)).

A population starts over in four cases, and a run, `list`, `export` and
`import`'s note all read the file by the same rule.

- Its file is removed (`clear`). A run learning it finds it gone as it next
  saves, drops its archive and its rounds and starts over, saying so once, in
  the log (`bot population cleared`) and on a watched run's bar.
- The network's layout changes: the inputs read, `hidden`, or the outputs it
  has. The file's `layout` digest names the layout.
- The document's `score` line changes, which starts every population of that
  graph over. The file's `scored_by` spells the score, for `cave`
  `hit_points=12 kill=5 kraken=1 travel=1`.
- The code's own rules of scoring or search change, a source's worth among
  them. The file's `version` counts those.

What else the file holds:

- `rounds`: every round scored since the population began, over all its runs.
- `recent`: their mean lately.
- `members`: the archive in its order, the proved first and the most trusted
  at their head, then those on probation. It is no generation: members of
  every age stand side by side.
  - `score` is the mean of the rounds the member has played and `rounds` how
    many: 1 or 2 is a guess, dozens a measure.
  - `born` is the population's round the member entered at.
  - `genes` are the weights: each hidden unit's input weights and bias, then
    each output unit's input weights, hidden weights and bias.
- `fielded`: the place in `members` of the member a run fields, -1 while none
  is proved.

The candidate in play, the engine's queue and its random stream are not kept:
a run resumes the archive, not the exact search. A run reads a population
once, as it starts or as its seat is taken. An `import` reaches the next run or
seat, not one in play.

A run whose disk fails learns on in memory and says so once, in the log (`bot
population not kept`) and on a watched run's bar:

- a file that cannot be read is left as it is, and the run keeps nothing;
- a file that cannot be parsed starts that population over, and the next save
  replaces it;
- a file another run has taken further, by its `rounds`, is left as it is. Two
  runs may learn one population, as a watched run opened beside a headless
  one, and the one further on keeps the file. What the other learned is lost;
- a save that fails is tried again each half minute, and only the first is
  said.

A run that ends without keeping what it learned ends with that error. A run
that only fields and cannot read or parse a population plays what its graph
writes and says so once, in the log (`bot population not read`) and on a
watched run's bar. A run told to field (`-field`) ends with that error instead,
before it plays: it was asked for the model.

### The shipped bots

- [`default`](../internal/asset/bot/default.toml), embedded, the generic bot
  bound to no scenario ([Examples](#examples)). Its one network, `walk`, reads
  seventeen inputs: where the two nearest species and the Kraken are, the
  Kraken's hit points, and the bot's own column, row, energy and heat.
  - `walk` steers only in the state `Walk`, where `default` is while no text
    is left: text comes first.
  - It writes one weight, the bias that has `walk` ask for the special attack
    always. A walk learned in one scenario loses in another, so it writes no
    other.
  - A run of `default` alone learns `walk`, in a population for each scenario.
    What that population fields is what `default` plays in that scenario from
    then on, as a seat too. In the embedded scenario, which carries no bot, it
    is `default.fighter.walk.json`.
  - It sends sixteen actions a second, twelve for the keys and four for the
    special attack. The region `special` updates after `play`, so a key goes
    out ahead of a special attack asked for in the same step: the other way
    round, the blast took the glyph the key was for.
  - Its score pays every source, as it plays any scenario: `typed` 1,
    `mistyped` -1, `gold` 25, `kill` 5, `hit_points` 12, `kraken` 1, `travel` 1.
- [`seed`](../wad/scenario/base/cave/bot/seed.toml), `cave`'s start written by
  hand. It has two networks, `raid` and `kraken`, each its inputs through six
  hidden units. Twelve direct weights hold the nearest raider's row, back off
  what is near and keep to the middle. It sends twenty actions a second, and its
  score pays `travel` 1, `kill` 5, `hit_points` 12 and `kraken` 1.
- [`cave`](../wad/scenario/base/cave/bot/cave.toml), the `cave` scenario's
  own: `seed`'s two networks, rate and score, with a model learned from
  `seed`'s weights, 192 of its 540 weights not zero. A run of five games
  learned it, and a trainer then ran on from it in cycles of fifty minutes. The
  pair it fielded after the fourth cycle ships, and fifteen more cycles fielded
  no better. The trainer is stopped. `raid`'s rock weights on `y` are `seed`'s
  two again: the four it learned pushed the ship down
  ([Networks and learning](#networks-and-learning)).

What each scores held out, with no learner. In `cave`: 100 rounds of seeds 101
to 104, each closed at half an hour, 36,000 ticks.

```
bot                    mean     median   rounds that reach the Kraken
cave, no weight         155        145                              0
seed                 27,839     33,061                             74
cave                355,746    374,234                             96
```

`cave` closes 95 of the 100 rounds at the limit and shoots down 8.6 Krakens a
round. A half-hour round pays by its Krakens, 374,000 for nine, 217,000 for
eight and 130,000 for seven, and none has shot down ten: the model is near what
the limit allows, and a bot document's `round_seconds` is its own to raise.

In the embedded scenario, when each storm escalation raised a Kraken: 100 rounds
of half an hour, seeds 201 to 204.

```
bot                            mean     median   Krakens met in most rounds
default, as shipped         626,701    620,235   twelve, in 87 rounds
default, a walk learned     718,430    721,430   fourteen, in 92 rounds
```

No model ships for this scenario. The second row is a `walk` a run learned
there from nothing in six minutes, 29 weights; a player's runs learn their own.

Nearly all of that is Kraken bounty, 50,000 each: 97 in 100 of what `default`
earns. A `default` that never fires the special attack scores 402,940. With the
Devourer and the tower taking two escalations in three, `default` as shipped meets
five Krakens a round, kills four Devourers, defends four towers and loses no round,
at about 274,000 a round (seeds 201 and 202, 90 fielded rounds each).

`default` in the other scenarios: the mean score of a held-out round, unlearned
and with a `walk` learned from nothing on three seeds. `walking` is the share
of ticks spent in `Walk`:

```
scenario   walking   unlearned   learned, three seeds         learning run       held out
embedded      18%      620,489   683,519  708,624  694,133    4,800,000 ticks     24 rounds
armada        92%           85     7,437    5,729    9,091    2,400,000 ticks    100 rounds
cave          90%          220    15,049    8,341      668      600,000 ticks    100 rounds
td           0.1%       17,088   not read                                         12 rounds
```

- The embedded row was measured when each storm escalation raised a Kraken;
  unlearned, `default` now scores about 274,000 there (above).
- A few long rounds carry `cave`'s means: the three medians are 832, 910 and
  610. A round of `td` runs from 83 to 48,360, and the median of its twelve is
  8,504.
- Backing off a threat is a state of the graph, `Flee`, and no weight. Without
  it the median round of `td` scores 3,936, and with it 6,494.
- `td` is all text, so `walk` decides nothing there: 142 rounds of learning
  scored 3,767 where the unlearned scored 3,923, both read before `Flee`
  existed.

### Tried and not built

Each line is a change that was measured and left out. Do not try one again
without a new reason. Unless a line says otherwise, *fielded* is the mean score
of 100 held-out `cave` rounds, as above, of what a learning run fielded when it
stopped, with the change against the learner as built. Luck alone moves that
figure by tens of thousands on a learned model.

The learner's rules:

- A lighter trust weight, two or four rounds at the recent mean in place of
  eight. `raid`'s title changed hands 38 and 23 times in fifteen million ticks
  where it changes 9, and no run fielded more.
- A rival picked by plain mean: the title tested against the proved member
  with the highest plain mean, in place of the next most trusted. It played
  every proved member left waiting, and fielded 281,099 against 321,544 on the
  one start that told them apart.
- A title held only on 24 rounds, the proof for rank and breeding left at
  eight. On six seeds from each of three starts it moved neither the
  candidates' recent mean nor the proved members' held-out score by two
  standard errors. Never pushed.
- Ranking by the plain mean, the rule before the trusted mean. A newcomer's one
  lucky round displaced tested members: `raid` lost 11, 8 and 7 members of
  eight rounds or more in three million ticks from `seed`'s weights.
- Entry on a candidate's first round, with no second: fielded 48,109 against
  64,839 from `seed`'s weights.
- A child's parents picked by trusted mean, as the archive ranks, in place of
  the plain mean: on three seeds of nine million ticks from `seed`'s weights
  fielded 113,788, 95,047 and 95,212 against 91,237, 133,803 and 73,308, and
  the candidates' recent means moved both ways.
- Eight places of probation in place of 24: fielded the same pair of members
  on four starts of five.
- A step schedule, `AdaptiveStrength` between 0.03 and 0.2. It stood at 0.03
  for 98 rounds in 100, and a step fixed there fielded 307,705 against its
  310,936 over six seeds.
- A step of 0.06: `raid`'s recent mean fell to 22,864 from 28,760.
- A share of weights stepped of 0.1 or 0.01, in place of 0.03: fielded 0.6 and
  0.67 times as much, over twelve seeds from weights written by hand.
- Rank by the mean of log scores, a repeat every second or every fifth
  candidate, a step floor of 0.06 or 0.015: each within one standard error of
  the learner as built, over twelve seeds.
- A new population drawn about a written start, every weight of it stepped. The
  start itself was lost: fielded 4,863 against 40,865 for starting from it
  alone.
- A first draw three times as wide, 0.1 of a weight's bound: from nothing
  fielded 974 and 1,339 against 2,906 and 3,654 over 40 rounds.
- Learners exploring in turn, one network's candidate a round and scored on
  the whole round: from nothing fielded 3,029 and 2,614 against 6,115 and
  6,640 for both at once.
- The same games for a candidate and its parent. Two members on one game part
  as soon as they differ, so pairing would take a tenth off a comparison's
  variance at most.
- A separable CMA-ES in place of the archive, on `lixenwraith/genetic`'s
  stand-in game: 3,290 against 3,545.
- A strategy in place of the archive, from nothing in `cave`: a mean stepped
  toward the better half of each 32 rounds, every weight of a candidate drawn
  0.12 about it. On two seeds of nine million ticks it fielded 6,809 and 7,168
  against the archive's 7,361 and 7,674.

What a round scores, and when it ends:

- No column paid while a block stands within two rows of the ship. The ship was
  crushed less, and fielded 313,827 and 287,986 against 300,260 for the model
  it began from.
- Rounds closed at 150 seconds in place of half an hour: `kraken` is scored on
  fights cut before the kill pays. Fielded 20,441 and 107,101 against 300,260.
- A scenario that opens on the Kraken, to score `kraken` every round: fielded
  20,666 to 50,244 where `kraken` learned in `cave` fielded 23,074 to 51,120,
  on four seeds.
- A raider's kill paid a flat 100, a probe: one run of four learned to shoot
  in the first cave. `cave`'s document pays 12 times a species' hit points.

What a network reads and asks for:

- A move that names a place in the view, in place of an offset from the ship:
  a five-minute probe from nothing scored no better.
- Every input in both of `cave`'s networks, 369 for `raid`'s 39 and `kraken`'s
  15: from nothing six seeds fielded a mean of 3,631 against 4,824.
- All 161 inputs that read anything, for `walk`'s seventeen. Its candidates'
  recent mean in the embedded scenario was 624,000 against 662,000.
- The rock, the blocks and a landing added to `walk`'s seventeen: fielded
  656,410 against 692,286 in the embedded scenario.
- The embedded scenario's learned walk written into `default`: it scored
  -8,304 over 60,000 ticks of `armada` where no walk scored 7,868.
- Backing off a threat written as `walk`'s weights, in place of the state
  `Flee`: in `td` it gained seven tenths of what the state gains at most.
- An output `wheel` that `Steer` did nothing with and a guard `Asks` read, so
  `default` left its text to walk while `walk` asked past a mark of 1. No run
  learned a use for it: under the mark it does nothing, so no step toward it
  is selected for. Built, and removed.
- A code species' kill paid by the hit points its body was made with, as a
  declared one's is: at `default`'s 12 a point a half-hour round of the
  embedded scenario pays 3,038,076 for its 1,310 kills where its twelve
  Krakens pay 600,000, and scored 3,651,869.
- A network's own `while`, a `Steer` over a list of networks that played the
  first whose `while` held, and a guard `InState` over the scenario's states:
  `cave` written so kept its populations' bytes, and a guard on each `Steer`
  does the same with nothing added.

### Taking a reading

What the figures mean, and which of them luck moves, is in [Learning](#learning);
what was measured and left out is in [Tried and not built](#tried-and-not-built).
This is how a reading is taken.

**Comparing graphs.**

- Compare graphs at one round length: the embedded game pays about twice as much
  late as early. Weights learned in one scenario are tried in every scenario their
  graph plays before they are written into it, and a reflex is tried by hand, as a
  state, before a learner is asked for it; `armada` is the quick map to try a graph
  on. A bar a model must clear is set in standard errors read from its rows, not in
  points.
- A network graph and its learners are compared in rounds by a scratch test in
  `internal/app`, kept out of the commit: `bot.NewDriver` on a `NewHeadless` run,
  its `Play` from `botPlay`, learning as `RunBot` does: `App.playBeside` builds the
  further games, `App.learn` the learners over every driver, `sideGames.start` steps
  them while the test steps the run's own, then `Driver.End` at its tick and
  `sideGames.close`. The binary learns as the harness does, a seed's rounds the same
  in both; a graph parsed under another name (`bot.ParseGraph`) keeps its
  populations apart.

**Holding out.**

- `-field` plays until it is stopped: read N rounds through a FIFO and kill the run
  at the Nth line. Several games tell their rounds by the tick each closed at, so the
  first N lines of `-games 5` hold the short rounds and miss the long ones in
  flight: read `-games 1`, a process a seed, four seeds at once. A half-hour `cave`
  round costs a core 6 s, so 100 rounds read in 3 minutes, and a learning run of 15
  million ticks takes 10.
- `-field` over rounds too short to reach a Kraken reads `raid` alone: at
  `round_seconds = 15`, `cave`'s shipped weights and a trainer's populations print
  the same lines. Read a `kraken` member at the graph's half-hour limit.
- Held-out rows are a function of the genomes played: two runs fielding one pair
  give the same rows, so a queue keeps them by the genomes. The i-th round of a seed
  draws one game's streams for every member (`RandResource.NextSession`), but two
  members part as soon as they differ, so rounds are not paired. Cap a held-out round
  at the graph's limit, as a run would, and give a learning run ticks, not rounds: a
  learner that masters a phase makes its rounds long.
- One member is held alone from a population of it only, its rounds raised to
  eight, which `Graph.Kept` then fields: a file in the run's user root, or a
  `bot.Store` in memory for a scratch test. A member is held beside another
  network's by populations of a member each. Hold a member this way before calling it
  promising: its own mean over a few rounds does not say.
- A seat fields what its player's population holds, read once as the seat is taken
  (`PlaySeat`, `App.field`): read what a seated bot plays on a run of two bots with
  and without the population in the user root, at `-speed 8`, as a session cannot
  run flat out.
- What `-field`'s line does not say takes a scratch test: an `Instance` wrapping the
  App, whose `SetDispatchTap` calls the test's tap ahead of the driver's, counts
  `EventFireSpecialRequest` for a special asked for and `EventHeatSpendRequest` for
  one spent.
- What a watched run's bar says for a moment, as `Round N scored S`, is read from the
  terminal's bytes: `script -qfec '<vif ... -watch>' <file>` under `timeout`, the CSI
  sequences stripped. A watched run stays up after its graph quits.
- A learning run's game lengths are not repeatable from its seed alone, which
  leaves out its count of games and the population it started with
  ([Limits](#limits)): one binary and seed played 5 `cave` games averaging
  34,000 ticks, then 14 averaging 16,000. A change to physics is read over
  several `-field` runs a build, by their game lengths.

**Arms and the search.**

- A learner's rule or setting is read as an arm: a `tar` copy of the tree whose
  constant or rule reads the environment, so one frozen test binary serves every
  row, an arm and its control from one binary. With no knob set it must keep main's
  population bytes. Read it by the candidates' recent mean and by every proved member
  held out, on six seeds a start or more, from nothing, from `seed`'s weights and on
  a population already good: what a run fields at its stop is a lottery.
- From `seed`'s weights a run of five games is mid-climb at nine million ticks, its
  seeds fielding 73,000 to 134,000 held out, and near the limit by fifteen: read an
  arm at nine, where it can still part from its control. The bytes check of a
  knob-free arm needs 300,000 ticks a game, a minute.
- A rule of who is fielded is read inside one archive: the pair the rule fields and
  the pair main's rule would field of the same population differ by the rule alone,
  where two runs differ by their search. Try it on a trainer's kept populations too,
  a run begun on a copy of them in a fresh user root: a rule at work in young
  populations can do nothing there.
- A scoring rule that reads as a corner is one only once population bytes say so: a
  Kraken shot down in the tick it rose was 27 of 670 kills in a run of 1.5 million
  ticks from `seed`'s weights, and paying it as a timed one moved every population
  from its first.
- A learner's archive is read by its events, not its file: a scratch `learner.go`
  logging each scored round with its genome's key, what drew it, its member's mean
  and rounds, and who holds the title.
- A learning run's ticks at a save are in nothing the binary prints: run it with
  `-lv info -ls fsm -lt 0 -lr 0`, which logs a `session reset` a game whose `tick` is
  the length of the run it ended, and sum those by the log's time to each save. Copy
  the population files as their mtime moves to keep what the run fielded along the
  way.
- Games that learn together are read by ticks a second, and only against a run
  whose rounds are alike: a tick costs by where its game stands.

**Bytes.**

- Whether a change leaves the search alone is read by bytes: one seed and one count
  of ticks leave the same population files (`sha256sum`), between two runs and
  between main's test binary, built in a `git worktree`, and the branch's. Two
  binaries read it with no harness: each plays `-headless -speed max -seed N -games
  G` on `-config-dir <checkout>/wad` under its own `XDG_CONFIG_HOME`, the graph a
  file named as the shipped one with a `stop` region that quits at a game time, as
  `botscore` appends one. The line's `actions` and ticks of several games move by one
  between runs: compare the files, and across a change of `version` or `scored_by`
  with those keys cut (`jq -S 'del(.version, .scored_by)'`).
- A merge under a measurement is checked before a baseline is kept: main's binary
  after it and before it play one seed from nothing, and the same population bytes
  say the runs read so far are main's still. A gameplay change is held the same way
  against `cave`'s own bot learning alone, and a form a bot document takes is proven
  on `cave` by a copy of its graph written in the new form leaving main's population
  bytes.
- A population kept under an older `version` or another `scored_by` is fielded by a
  newer binary from a copy with its `version` raised and its `scored_by` the
  document's, by a JSON round trip that keeps every key and not by `sed`, whose
  spacing is its writer's. A model is landed in a bot document by `-bot export`, and
  moves to a graph that reads its inputs and more by `-bot import`
  ([A player's bot files](#a-players-bot-files)); `toml.Document.Delete` takes a
  table with the comment block above it.
- An output is held off in a copy of a population: its weights zeroed and its bias
  negative in every member. `Inject` merges members whose genes then match, so check
  that the member fielded keeps its score and rounds.

**Tests.**

- What a population fields is played with no learner: `App.field` reads each
  network's file (`Graph.Kept`) and `Driver.Field` has the driver play its
  member. `internal/app`'s TestMain points `XDG_CONFIG_HOME` at an empty
  directory; a relative one is no root, and a run under it reads and keeps no
  population and says nothing.
- Only a learner's save writes a population this build reads: a test outside
  `internal/bot` gets one by playing a round, as
  `TestASoloBotKeepsWhatItsRoundsScoredInTheUserRoot` does. `genetic`'s `Inject`
  keeps the gene slices it is handed, so a test builds each learner its own
  population.
- A learner's search is read without a game by a scratch test in `internal/bot`: it
  deals and settles scripted rounds into a learner on a store in memory, over 1, 5, 9
  and 17 games, and hashes what the store keeps. A changed repeat order moves every
  hash.
- A test changes a shipped graph's rate or round limit on `Graph.Settings` after
  `ParseGraph`, which `NewDriver` reads; one that hands `RunBot` a path replaces the
  key whatever its figure. No test pins a shipped layout's digest: a changed layout
  fails nothing and starts its populations over. An output added to the catalog is
  listed (`outputRow.listed`): given to every network that lists none, `cave`'s two
  would grow a unit, their layouts change and every population of theirs start over.
- A scenario's bots are files of the scenario, and only `default` is embedded: a
  test reads one through `resource.LoadScenario` and `Scenario.Bot`, and a copy of
  the name in a root's `bot/` plays in its place.
- Whether a bot plays a run reaches its replay only by the session latch's note
  (`SessionState.Bot`). `drive` with kind "bot" marks its run a bot's; `playBot` and
  a bare `NewHeadless` with a driver do not, and a harness built so holds a person's
  cursor, whose defeat ends its game, and takes every command its viewer types
  (`World.DrivenByBot`): a test of what a watched bot's viewer may do builds its run
  with `drive`, as `play_test.go`'s `mustHeadless` ones do not.
- What a bot's inputs read in play is counted, not guessed: a scratch `Driver` method
  running `network.read` under `World.RunSafe` on a probe network of every input,
  tallied by `Driver.Stats().State`. `Driver.Stats` takes the world lock: called
  inside `RunSafe` it hangs with nothing printed.

**Reading a round.**

- A bot that falls where it typed well has `typing.errors` to read, beside its
  heat and energy every few hundred ticks and what it sent each tick before an
  error, which its regions queue in their name order ([Document](#document)).
- Where a ship flies is read by a scratch test that steps a `Driver` fielding the
  document (`Config.Field`, `App.learn`) and samples under `World.RunSafe` each
  step: the cursor's row against `Positions.Rock().Column`, the nearest raider's
  header and its members' rows, and the kills by a tap ahead of the driver's. A
  lost round is read by how long before its end the Kraken rose.
- In `cave` a ship that does not steer falls at tick 144 and one that only fires at
  about 158: rounds that all end there steer nothing. A defeat is energy and heat
  both at nothing, so a lost round ends at heat 0: read what its blasts left by what
  the round had, 10 and its loot, less its blasts. `explosion.triggered` counts the
  cells blasted, reset each game. A Kraken's `Kinetic` holds no velocity in play: its
  motion is its `State` and target, and a Kraken policy is read by fights won of
  those met.

<!-- catalog: generated, see its first lines -->
## Catalog

What a graph's guards and `PointAt` take as a target, what a network reads
and asks for, and what a score pays for. This section is generated from the
tables of `internal/bot/catalog.go`: change a row there, then run
`VIF_WRITE_GENERATED=1 go test ./internal/bot -run Reference`. `vif -schema`
lists the same inputs, outputs, scales and sources under `bot_catalog`.

### Kinds

A kind is a class of thing the world holds. A guard or `PointAt` names one as
its `target`, nearest the cursor over the whole world; a network reads the
nearest ones the view shows, each by its fields.

- `glyph`: typeable text: a glyph neither gold nor part of a composite. A
  target. A network reads the 8 nearest, each by `x`, `y`, `near_x`, `near_y`.
- `gold`: a gold sequence member. A target. A network reads the 8 nearest, each
  by `x`, `y`, `near_x`, `near_y`.
- `nugget`: a nugget. A target. A network reads the 8 nearest, each by `x`, `y`,
  `near_x`, `near_y`.
- `species`: a combat entity other than a cursor or a tower. A target. A network
  reads the 8 nearest, each by `x`, `y`, `near_x`, `near_y`, `enraged`, `hp`,
  `size`, `vx`, `vy`.
- `kraken`: a Kraken, by its body, which may stand past a view that shows a leg;
  its nearness is that of the nearest cell it covers, legs and all. A target. A
  network reads the nearest, by `x`, `y`, `near_x`, `near_y`, `reach`, `hp`,
  `health`.
- `cursor`: another participant's cursor. A target. A network reads the 8
  nearest, each by `x`, `y`, `near_x`, `near_y`.
- `threat`: a species, a hostile bullet or a hostile missile, all weighted
  alike. A target.
- `button`: a scenario's button, or with key the one on that key, at its cell
  nearest the cursor. A target.
- `random`: a cell the view shows; PointAt only. A target.
- `landing`: a cell something is about to land on: a raider's landing marker,
  where its charge or teleport ends, or the cell a Kraken's charge ends on while
  it spins up and charges. A network reads the 8 nearest, each by `x`, `y`,
  `near_x`, `near_y`, `soon`.
- `bullet`: a hostile bullet. A network reads the 8 nearest, each by `x`, `y`,
  `near_x`, `near_y`, `vx`, `vy`.
- `missile`: a hostile missile. A network reads the 8 nearest, each by `x`, `y`,
  `near_x`, `near_y`, `vx`, `vy`.

### Inputs

A network's `inputs` name what it reads, in the order its weights take them.
`<kind>_<field>` is the nearest of a kind, `<kind>2_<field>` the second nearest
and so on. Every reading keeps to its scale, and what is not sighted reads 0.

#### Fields

- `x`, across: its offset across.
- `y`, down: its offset down.
- `near_x`, near: its nearness across.
- `near_y`, near: its nearness down.
- `enraged`, flag: 1 while it is enraged.
- `soon`, share: how soon it lands, from 0 as its warning starts to 1 as the
  body leaves for it.
- `reach`, share: how far out its striking legs are.
- `hp`, half at 32: the hit points it has left.
- `health`, share: the hit points it has left, of those it rose with.
- `size`, half at 16: the cells its body covers.
- `vx`, rate at 20: the cells a second it moves across.
- `vy`, rate at 20: the cells a second it moves down.

#### The rock

- `ceiling`, down: the rock's edge above a column, the view's own row where no
  rock stands.
- `floor`, down: the rock's edge below a column, the view's own row where no
  rock stands.

Each is read at a column, by what its name ends in:

- `ceiling`, `floor`: the cursor's column.
- `ceiling_near`, `floor_near`: the column an eighth of the view ahead.
- `ceiling_far`, `floor_far`: the column a quarter of the view ahead.

#### Blocks

A block is a cell the cursor may not enter: a wall, the rock or the map's edge.
Each is an offset from the cursor, to the cell past the view's edge where none
it shows blocks:

- `block_up`, down: the first cell above the cursor that blocks it.
- `block_down`, down: the first cell below the cursor that blocks it.
- `block_left`, across: the first cell left of the cursor that blocks it.
- `block_right`, across: the first cell right of the cursor that blocks it.

#### The bot's own

- `column`, place: the cursor's place across the view, -1 at its left edge and 1
  at its right.
- `row`, place: the cursor's place down the view, -1 at its top edge and 1 at
  its bottom.
- `energy`, half at 1000: its energy, whichever its polarity.
- `heat`, half at 10: its heat.
- `overheat`, share: its overheat, of what lights its ember.
- `ember`, flag: 1 while its ember burns.
- `shield`, flag: 1 while its shield is up.
- `boost`, share: its surge, by the time it has left of what it was lit for.
- `weapon_rod`, share: its rod, by the charges it holds of those it may.
- `weapon_launcher`, share: its launcher, by the charges it holds of those it
  may.
- `weapon_disruptor`, share: its disruptor, by the charges it holds of those it
  may.
- `weapon_turret`, share: its turret, by the charges it holds of those it may.
- `weapon_emitter`, share: its emitter, by the charges it holds of those it may.
- `weapon_gun`, share: its gun, by the charges it holds of those it may.

#### Scales

- across, -1 to 1: an offset from the cursor's cell in view widths, within 1 of
  zero for a thing the view shows.
- down, -1 to 1: an offset from the cursor's cell in view heights, within 1 of
  zero for a thing the view shows.
- near, -1 to 1: one part of a nearness: a vector toward the thing, 1 long
  beside the cursor and falling to nothing a quarter of the view's width away,
  rows counted twice.
- place, -1 to 1: a place in the view, -1 at one edge and 1 at the other.
- flag, 0 to 1: 0 or 1.
- share, 0 to 1: how much of its full it stands at.
- half, 0 to 1: a count c read as c/(c+half): 0 with none and toward 1, a half
  at the count its row names.
- rate, -1 to 1: a rate v read as v/(|v|+half): 0 at rest and toward 1 either
  way, a half at the rate its row names.

### Outputs

What a network asks for, in the order `Steer` acts on it. A graph writes an
output's weights in a table named for each of its units.

- `special`, units `special`: asks for the special attack while it is positive,
  ahead of the move and as often as auto-fire would.
- `fire`, units `fire`: asks for main fire while it is positive, ahead of the
  move and as often as auto-fire would. A network has it only by listing it, in
  a graph whose weapon auto-fire is off.
- `move`, units `x`, `y`: points at a cell: x and y are its offset from the
  cursor in view widths and heights, kept to the cells the view shows.

### Score sources

What a document's `[bot] score` may pay for. The document gives each source it
names what one of it pays. A source it leaves out pays nothing.

- `typed`: a character typed right.
- `mistyped`: a typing error.
- `gold`: a gold sequence completed.
- `kill`: a kill neither hit_points nor kraken measures: of a species the game's
  own code flies, or of a Kraken already gone as it is weighed.
- `hit_points`: a kill of a species a scenario declares, by the hit points its
  program gives it.
- `kraken`: a Kraken shot down, by the ticks its hit points take at four a
  second: all of them at that pace or faster, the share that pace is of a slower
  one, a quarter at least.
- `travel`: a column the cave scrolled.
<!-- /catalog -->

## Recording and replaying

`-j` journals the front instance from its start and `:journal start` from where
it stands; `:journal start <slot>` journals a seat of this process's the same way,
`:journal stop [slot]` closes either, and `:journal` names every file open
([Logging and diagnostics §9](logging-and-diagnostics.md#opening-mid-run)). A
journal records what the router produced, so `vif -replay <journal>` needs no graph
and never restarts one. Playback runs to the recorded end, quiet trailing ticks
included, and shows `END`. `vif -replay <journal> -headless` verifies its digests
unattended.

## Limits

- A bot perceives its own instance's present state and its last step's events,
  never the event queue, crossings the session still holds, RNG positions,
  pending delayed actions, the prediction ledger or network state. A keystroke can
  miss, as a person's can.
- It issues no commands.
- A scenario seating one player (`max_players = 1`, as the tutorial) takes none
  beside its player: a seat (`-bot`, `:bot`, the menu's bot rows, which say why)
  is refused before a session opens, a bot's own run dialing in at the door, and
  a fleet offers none. A bot may still play it alone, as `-watch -bot 1` does.
- It reaches only what its view shows. A seat's view is the size of its holder's
  screen, about the bot's own cursor: on a map no larger than that screen it
  shows the cells its holder sees, and on a larger one a window of that size
  around the bot. So a person's bots play differently across terminals.
- It plays cooperatively: cursor weapons do not strike cursors.
- It plays the game a person plays. The game differs for a bot in two decided
  ways only: its defeat ends a game only where no person holds a place, and
  beside a person, one who is away included, it comes back a second of game
  time later ([Ownership and leaving](#ownership-and-leaving)). No other
  mechanic, event or engine path is made for a bot, and none is to be added.
- A solo bot run is reproducible from its seed, and a learning one from its
  seed, its count of games and the population it started with. In a session only
  a journal reproduces a run: the front instance's, or a seat's this process
  journals; of a learning run's games, the run's own.
- Graph state is in no capture: a correction or a reset reaches a graph only
  through the world it reads next.
- A guest's bot has no link of its own, so it shows no throughput and is not
  evicted as slow; what it sends counts against its holder's ingress budget.

## Troubleshooting

| Symptom | Fix |
|---|---|
| `bot graph "x" not found as a path, in a configuration root, in scenario <name> or embedded` | Check the name and `-config-dir`, or give a path; a scenario's bot is found only in a run of that scenario. |
| `cave` flies as if it had learned nothing | A `bot/cave.toml` in a root is a player's own and plays in the scenario's place: remove or rename it. |
| `bot <name>: …` at start or on `:bot add` | The load error names the graph and its fault; fix it and run `vif -check`. |
| `bot <name>: learn needs a [bot] score: …` | The graph learns and declares no `score`, as one written before the key existed. Give it the `score` line of its scenario's own bot ([Score](#score-and-comparing-graphs)). |
| `dropped` above 0 in `bot stopped` or `bot left` | The graph queues faster than its rate; guard its actions with `Idle` or raise `actions_per_second`. |
| `-speed max cannot pace a session` | Run one bot alone, without `-host`, `-join` or further bots. |
| `-headless requires -bot or -replay …` | Give it a bot; `-watch` and `-serve` do not combine with it. |
| `-games N: only a -headless bot alone and flat out whose graph learns plays more than one game` | Run the graph alone, with no session, further bots or `-speed` but `max`, and with `learn = true` in its `[bot]`; or leave the count out. |
| `-games is how many games a -headless -bot run learns from at once, 1 or more` | Give `-games` only with `-headless -bot`. |
| `-field is how a -watch or -headless -bot run plays what its bot learned, teaching it nothing` | Give `-field` only with `-bot` and `-watch` or `-headless`. |
| `<network> population could not be read: …` or `could not be parsed: …` ends a `-field` run | That network's file in the user root's `bot/` is unreadable or broken: put a good one back, or `clear` it to read the weights the document writes. |
| `Bot <graph>: …` on the status bar | The seat failed to join; the log has `bot not seated` with the error. |

The holder logs `bot seated`, `bot left` and `bot not seated` for each seat, whose
own instance logs under `instance` `seat N`; a watched or headless bot logs
`bot stopped`, and each further game a learning run plays logs under `game N`.

## Not built yet

- [Settle what the learner leaves open](todo.md#settle-what-the-learner-leaves-open)
- [Close what learning leaves open outside a solo run](todo.md#close-what-learning-leaves-open-outside-a-solo-run)
- [Let a scenario expose values of its own to a bot](todo.md#let-a-scenario-expose-values-of-its-own-to-a-bot)
- [Train bot graphs offline](todo.md#train-bot-graphs-offline)
- [Teach a bot its player's style, for an auto-pilot](todo.md#teach-a-bot-its-players-style-for-an-auto-pilot)
