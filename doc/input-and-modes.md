# Input, Modes, and Commands

The interaction layer deliberately separates terminal key decoding from game
behavior. `internal/input` parses host events into engine-independent semantic
intents; `internal/mode` applies those intents to the world while holding its
update lock.

## 1. Input pipeline

```mermaid
flowchart LR
    Terminal["terminal event"] --> Machine["input.Machine"]
    Machine --> Intent["pure Intent value"]
    Intent --> Router["mode.Router"]
    Router --> World["cursor, mode, and events"]
```

The terminal service polls in its own goroutine and writes to a bounded event
channel. The application input loop passes events to `input.Machine`, which
maintains only parsing context and the last change `.` repeats, with the text
Insert typed after it (§3). The router owns engine-aware interaction state: the
last search and find target, command history, cursor undo, the register, the change
history and the marks (§3), macros, mouse and button holds, and the fire anchors
held buttons share with auto-fire. It drives only the roster's selected local
cursor; `CursorSystem` applies and announces placement so live input, replay, bots,
and remote producers share the same entity-owned path.

`Intent` is a data structure, not a callback. It includes intent type, motion,
operator, special action, target mode, scroll direction, count, optional character,
the pointer cell (terminal coordinates, or a map cell when `MapCell` is set),
captured command text, and a flag identifying macro playback. This boundary makes
the parser testable without constructing an ECS world.

A scenario can take printable ASCII keys, and Enter as `\r`, away from the play
grammar, for a game whose buttons are keys. An FSM state emits
`EventKeyCaptureRequest { keys = "12345" }`
(empty `keys` releases them; `entity` scopes the capture to one cursor's instance;
`modes` names the play modes it holds in, every one when unset; `idle = true`
leaves a key to an operator, prefix or label already pending; `releases = true`
asks a console keyboard for releases too) and `MetaSystem` stores the set in
`GameContext.KeyCapture`, which the parser reads without the world lock. In the
modes the capture holds in, a captured key cancels any pending count or operator,
an idle capture a count alone, and becomes `IntentKeyPress`, its release
`IntentKeyRelease` in any mode, and its repeat nothing while it is held. Search
and Command text, Escape and other special keys are untouched, and a reset
releases the capture.

A held key repeats. Where the keyboard reports releases (the Release item below),
a repeat redoes a motion, text, fire or scroll but no toggle: the mute cycle,
auto-fire, pause, the menu, help, the console, Escape, `q`, `v` and an overlay's
activate and close act once a press (`Machine.processKey`). Elsewhere a repeat is
a press, so a toggle held past the keyboard's repeat delay flips again at its rate.

A captured key is the scenario's one input hook, whatever produces it:

- **Sources.** A typed key, a press of the left or right button, a finger or a
  wheel notch on the button of that key (§7), a press on a magic square's block,
  which is its digit's, with the turn keys a drag of that block along its row or
  column presses (`Router.dragBlock`), or on its burst meter, which is Enter's,
  and a bot or script naming the
  `press` action with the key as its `char` all reach the router, which crosses
  `EventInputPressed { slot, key, source, tick }` so the shared FSM sees it on every
  instance: `slot` is the presser's roster slot, `source` 0 a key, 1 the left
  button, 2 the right, 3 and 4 the wheel up and down, 5 a finger, and `tick` the
  `engine.ticks` it was made at, which the barrier holds within the lead and late
  commit of its apply tick. On a map with `cursors = false` the slot has no cursor
  at all, and these are the player's only inputs; with `cursors = "fixed"` they,
  the fire keys and the commands are, the cursor taking no motion. With `step`
  the cursor walks blocks of that size (`Router.askWalk`): a motion's way a block
  a press, a count that many, each cell crossed on the input tick it falls due,
  and a wall or the map's edge a bump; every other placement, a jump's, a mark's or
  the pointer's, is refused where it is pushed (`World.PushCursorMove`,
  `PushPointerMove`), and the walk's goes by `PushCursorWalk`.
- **Timing.** A scenario judges a press by its `tick`, not by when it arrives: a
  press made at a window's close can arrive up to `engine.input_horizon` ticks
  later, none solo and `NetworkApplyHorizonTicks` (2 s) in a session, so a miss
  waits that long ([FSM reference](fsm-reference.md#payloadintcomparevar)).
- **Release.** Every press crosses one `EventInputReleased` from its slot. A key's
  own comes where the keyboard reports releases, asked for at startup and kept for
  the run: a terminal with the key event protocol (Alacritty 0.13 and later, local
  or over ssh, and any terminal answering alike), and the hardware keys of the
  desktop window, the page and Android; and a Linux or FreeBSD console while a
  capture with `releases` holds, which keeps its layout, dead keys, compose and
  Alt+F*n* but not Ctrl+Alt+Del, Scroll Lock or its mouse, with a `terminal-guard`
  copy of vif standing by to restore it
  ([Development §10](development.md#10-crash-and-runtime-capture)). A bot lets go
  of each key it presses itself, at once or after the hold its graph names
  ([Bots](bots.md#actions)); a script's presses tap. Elsewhere a key press is a
  tap, released at once, and a held key repeats taps, as is a soft keyboard's text
  everywhere; a pointer press lets go with the pointer. The router ends a hold as
  `lost` when its key leaves the capture, play leaves Normal, Visual and Insert or
  is suspended, focus or the report's source goes, or its key presses again; a
  tap's release is `lost` too.
- **Report.** `EventInputReport { slot, releases }` crosses as keys come to be
  captured and with each answer about releases while they are, so a scenario can
  play a slot that taps differently; that player sees a notice when the capture
  asked for releases.
- **Gate.** The router presses only a captured key, only in Normal, Visual and
  Insert, never while input is suspended, and never from macro playback: a
  recorded round of a memory game is the wrong answer to the next one.
- **Echo.** `World.PushInputPress` sends each crossing with a local echo
  (`EventInputPressEcho`, `EventInputReleaseEcho`), which lights and sounds the
  button on the pressing instance at once and holds it lit until the release. The crossing applies a playout lead
  later; it lights the shared button for everyone else and sounds only presses
  from peers, so a session can be played with eyes closed (D-18).

## 2. Modes

```mermaid
stateDiagram-v2
    [*] --> Normal
    Normal --> Insert: i, I, A, c, C, s, S
    Normal --> Visual: v
    Normal --> Search: slash
    Normal --> Command: colon
    Normal --> Overlay: Ctrl-G, F10, F1, Escape, backtick
    Insert --> Normal: Escape
    Visual --> Normal: Escape or v
    Search --> Normal: confirm or Escape
    Command --> Normal: execute or Escape
    Command --> Overlay: help, about, t, d, g, console, or leaving it over the console
    Overlay --> Command: colon in the console
    Overlay --> Normal: close
```

| Mode | Purpose | Simulation behavior |
|---|---|---|
| Normal | Motions, counts, operators, find/search repeat, actions, macros. | Continues unless the game was separately paused. |
| Visual | Normal's grammar over the shield's ping bounds: while the shield is active, `h j k l` step by the bounds radius and word, find and line motions scan every row the bounds cover, and `d`, `c`, `y`, `r`, `~` and `*` take the bounds as their range (§3). | Continues. |
| Insert | Type glyphs at the cursor; arrows move; Delete/Space/Backspace support edit-like deletion. | Continues in real time. |
| Search | Type a pattern; Enter jumps to the next match, wrapping round the map; `n`/`N` repeat later. | Continues. |
| Command | Edit and execute a colon command with history. | Pauses a single-instance game unless `[play] pause_command` is off; a live network session continues. |
| Overlay | Navigate help, about, telemetry, the profiler report, the console (§9) or the [menu](config-menu.md); `/` filters telemetry cards and searches the menu. | Pauses a single-instance game unless `[play] pause_menu` is off; a live network session continues. |

Escape in Normal cancels a pending key sequence, or with none pending opens the
configuration menu as Ctrl-G does, where a macro's and a bot's do nothing, and a held
Escape acts once; from any other
mode it returns to Normal, on the command line opened over the console to the
console, and in the configuration menu it goes back one level, as Android's Back
does in the menu the app draws. The router unpauses before it runs a command: an overlay
command (`:help`, `:t`, `:g`) requests the pause again, and a reset pauses until the
scheduler has rebuilt the run. `MetaSystem` refuses a pause in a live session unless
every other participant is one of this run's bots (§9), which leaves Command and
Overlay as non-blocking inspection there. `:pause` (and `p`) is a hold, which no
mode change ends: under it Normal takes no play, only `:`, the menu, help, the
console, `p`, quit, the audio toggle and a key's release.

Normal, Visual, Insert and Search are play modes: the run's world holds the
current one (`GameState`), each change is an event the journal records, and a
replay plays through them. Command and Overlay are the operator's
(`GameMode.Operator`): they open over the play mode and leave it in place, and the
world, the journal and a reset never see them, nor the pause a solo game takes for
them, nor what an overlay shows. Leaving one returns to Normal, recorded when that
changes the play mode, but for the command line the console opens, which returns
to the console.

A live run's mode changes only through the router (`transitionMode`), which keeps the
input machine in step: a path that sets the play mode elsewhere leaves every key but
Ctrl+Q dead.

A scenario asks for Normal, Visual or Insert with `EventModeRequest { mode }`:
`MetaSystem` leaves the ask on the context (`GameContext.AskMode`), and the router
enters it as the mode's key would, before its next intent or on its input tick,
journaled as a macro's change, which counts as no action; an ask under the command
line, an overlay or a search waits for it to close, and a replay takes none, playing
the change from its journal.

A new game a person plays waits at its first tick in a start hold, the `:pause`
hold marked `engine.HoldStart`: at launch, on `:n`, the menu's Restart game and Start and a
map change, unless `[play] wait` is off (`:wait`, `-nw`). The first press the held
game would not take starts it and does nothing else: a key without Ctrl or Alt,
one the keymap binds to nothing included, or a left or right press off the status
bar. What a hold admits keeps its meaning and leaves it waiting. In a live session
only the host's press starts it ([Multi-player §3.6](multi-player.md#36-holding-a-session)).
At launch the wait stands behind the host's start screen, which asks for that
press on a button; a click on a terminal's "F1 help" opens help as F1 does
([Multi-platform §8](multi-platform.md#8-adding-another-renderer-or-android-host)).
A press made before the run's sounds are in is kept (`App.startKept`): the
button says "Starting…", and the game starts at the first frame after they are
in, as the press would have started it (`Router.Starts`). Android's tap is kept
the same way.

A join the player started waits the same way, before any game is shown, for the
press that seats it in the session: a key that types or moves (a character, Enter,
Space, Backspace, Delete, an arrow, Home, End, Page Up, Page Down, Insert) without
Ctrl or Alt, or a left or right click with the mouse on, off the status bar. Its
keys go down the same pipe as a held game's, so the operator's work over the wait
as over the hold and seat nobody: `:` opens the command line on the status bar,
Ctrl+G the configuration menu, F1 help, backtick the console, Ctrl+S cycles the audio, Escape closes what
is open or, with nothing open, opens the menu, and Ctrl-C, Ctrl-Q or `:q` leaves;
Tab and the other function keys do nothing there (`Router.Operates`, `App.joinPressed`;
[Multi-player §5](multi-player.md#5-membership-topology-and-authority-continuity)).

## 3. Normal-mode grammar

The parser implements a focused Vim-like grammar rather than forwarding raw
key sequences:

```text
[count] motion
[count] d|c|y [count] motion
[count] d d | c c | y y
[count] f|F|t|T character
[count] d|c|y f|F|t|T character
[count] r character
' letter, alone or after d, c or y
[count] .
g command
g direction color
q register / @ register
```

The internal parser states are idle, numeric count, character wait, operator
wait, operator-character wait, `g` prefix, operator-`g` prefix, marker color
wait, macro-record register wait, macro-play register wait, and infinite macro
wait. Invalid continuations cancel the pending grammar rather than leaking a
partial action into the game.

Counts begin with `1` through `9`; `0` continues an existing count but is a line
motion when idle. Each count caps at 9999, and operator and motion counts multiply.
Motions are clamped by map bounds and apply game-specific definitions of words,
paragraphs, columns, and map positions over the glyph grid. The status bar's key
cell shows the keys of a pending sequence, else the last one completed.

An action naming a mode enters it once it acts (`KeyEntry.ModeTarget`):

- **Change.** `c` is `d`'s grammar, then Insert, entered only on a range the
  motion found, so `cfz` with no `z` on the row stays in Normal; `C` is `D`, then
  Insert. An operator's own key doubled acts on the row: `dd`, `cc`, `yy`. `cw`
  ends at its word's last glyph, as vim's does, where `dw` takes the gap after it
  and on a row's last word nothing. `h` and `l` end short of the cell they reach,
  so `dl` is `x`, `dh` is `X` and `s` is `cl`; `S` is `cc`. `D`, `C` and an
  operator's `$` take from the cursor to the row's end, and past its last glyph
  nothing.
- **Append, insert and open.** `A` moves to the row's last glyph, staying put on a
  row with none, and `I` to its first, as `^` does, the first column there; each
  enters Insert. vim's
  `a`, a step right then Insert, is `mode_append`, and its `o` and `O` are
  `mode_open_below` and `mode_open_above`: the row below or above at its first
  glyph, the cursor's column on a row with none, then Insert, which types what
  stands there, since vif opens no line. No default key binds the three (§10).
- **Replace.** `r` and a printable character other than space retype the glyph
  under the cursor, a count that many rightward, and the cursor stays; `~` flips
  the case of as many and moves past them. Both reach what `x` would and score
  nothing ([Gameplay §3](gameplay.md#3-typing-rules)).
- **Delete.** `x` takes the glyph under the cursor and `X` the one left of it,
  stepping there, a count that many.
- **Yank and put.** `operator_yank` with a motion, or doubled for its row, fills
  the register with the glyphs
  the range covers, each with its rune, color and level, and deletes nothing;
  every delete fills it too, as vim's unnamed register. `put_after` lays a span
  from the cell right of the cursor and `put_before` one ending at the cell left
  of it, yanked rows on the rows below and above, a count that many copies on. A
  cell a glyph, a wall or rock holds is passed over, and the cursor goes to the
  far end of what was put, where a repeat continues. `p` pauses, so no default key
  binds a put, nor then a yank, which nothing there would put: a router test binds
  `y` with `vimKeys`, an input test on its machine's own table.
- **Change undo.** `undo_change` takes back the last delete, retype or put and
  `redo_change` makes it again, one a press, from the last `changeHistorySize`
  (64); a new change ends what could be redone. A change whose cells changed
  under it (typing, decay, a species) is dropped for the one before, and a glyph
  clear or a new game ends the history. `u` undoes a cursor move, so no default
  key binds either.
- **Marks.** `mark_set` and a letter `a` to `z` name the cursor's cell. `'` and
  the letter (`mark_jump_line`) return to its row at the row's first glyph, whole
  rows to an operator (`d'a`); `mark_jump` returns to the cell, which an operator
  stops short of. `m` is the middle column and the backtick the console, so no
  default key binds `mark_set` or `mark_jump`.
- **Repeat.** `.` completes the parser's last change again: `d` or `c` with its
  motion or find, `dd`, `cc`, `x`, `X`, `D`, `C`, `s`, `S`, `r` with its
  character, `~` or a put. A count typed before `.` replaces the change's own, for
  that repeat and the later ones. What Insert typed after a change that entered
  it, or after `i`, `I`, `A`, `a`, `o` or `O`, up to `insertTextMax` (64)
  characters, is part of the change: `.` types it again over whatever glyphs stand
  there, so a repeat scores as typing does, then returns to Normal
  (`Machine.Next`). `Next` types nothing until the router has entered Insert, so
  whatever routes `Process`'s intent drains `Next` after it, settling each, as
  `App.takeEventWith` and the test helpers `press` and `tutorialKeys` do. A yank
  is no change.
- **Visual.** The ping bounds are the selection, the cursor's cell with no shield
  up: `d`, `c` and `y` take every glyph the bounds cover at once, with no motion,
  as one block range, `r` and `~` retype each, and `*` and `#` search for the run
  of glyphs adjoining the cursor's on its row within the bounds, matched anywhere.
  `d`, `y`, `r` and `~` stay in Visual; `c`, `C`, `s`, `S`, `A`, `I` and `a` leave
  it for Insert. Every other key acts as in Normal.

## 4. Default bindings

### Global and action keys

| Key | Action |
|---|---|
| `Ctrl-Q`, `Ctrl-C` | Quit, from any mode; `[overlay_keys]` binds them too. |
| `Ctrl-S` | Cycle audio mute state, from any mode. |
| `Ctrl-G`, `F10` | Open or close the [configuration menu](config-menu.md), from any mode; Escape in Normal and a left press held on the status bar open it too (§7). |
| `F1` | Open or close help, from any mode; over another overlay it takes that one's place. |
| `` ` `` | Open or close the console (§9) in Normal and Visual, and over another overlay in its place; Insert, Search and Command type it. |
| `a` in Normal | Turn weapon auto-fire on or off. |
| `s` in Normal | Turn special auto-fire on or off. |
| `p` in Normal | Start or end a pause, the hold `:pause` is (§2). |
| `Esc` | Cancel pending input; in Normal with none, open the [configuration menu](config-menu.md); elsewhere return to Normal (§2). |
| Arrow keys, `Home`, `End` | Move in the applicable mode. |
| `Tab` | Jump to the active nugget. |
| `Shift-Tab` | Jump to the first remaining gold character. |
| `Enter` in Normal | Fire every weapon held. |
| `Backspace` in Normal | Fire the special weapon path. |
| `Space` in Normal | Fire the special weapon path. |
| `PageUp`, `PageDown` | Half-page vertical motion; page overlays when an overlay owns input. |

### Normal motions

| Keys | Motion |
|---|---|
| `h j k l` | Left, down, up, right. |
| `H J K L` | Half-page left, down, up, right. |
| `w W` | Next word / next whitespace-delimited WORD. |
| `b B` | Previous word / WORD. |
| `e E` | End of word / WORD. |
| `0 ^ $` | Line start, first non-whitespace, line end. |
| `[ O` / `] o` | Nearest glyph above / below in the same column. |
| `M m G` | Map middle row, middle column, bottom row. |
| `{ }` | Previous / next paragraph: the empty row past the next block, across a run of empty rows. |
| `%` | Matching bracket. |
| `f F t T` + character | Find/till forward or backward. |
| `; ,` | Repeat the last find in the same or opposite direction. |
| `'` + letter | The row of the mark the letter names, at its first glyph. |

### Prefixes, editing, and modes

- **`g`.** `gg` the map's top row; `go`, `g$`, `gm` its origin, end and center.
  `gh`, `gj`, `gk`, `gl` then `r`, `g` or `b` show and jump to a red, green or blue
  glyph that way; the direction key again (`gll`) jumps to the nearest of any color.
- **Editing.**
  - `d` + motion, `dd`: delete the motion's range, the current row; `c` + motion,
    `cc`: the same, then Insert; `y` + motion, `yy`, where a keymap binds `y`:
    yank it.
  - `x`, `X`, `D`, `C`: delete the current glyph, the one left of it, through the
    row's end, through the row's end then Insert; `s`, `S`: the current glyph, the
    row, then Insert.
  - `r` + character: retype the current glyph as it; `~`: flip its case. `.`:
    repeat the last change.
  - `u`: cursor-motion undo.
- **Modes.** `i`, `I`, `A` Insert at the cursor, at the row's first glyph and at
  its last; `v` Visual, `/` Search, `:` Command.
- **Search.** `n`, `N` the last search again, the way it went and the other way;
  `*`, `#` search forward and back for the word under the cursor.
- **No default key.** vim keys whose letter vif reads its own way have an action
  a keymap or a scenario binds, as the vim keymap does (§10): `mode_append` (`a`), `mode_open_below` and
  `mode_open_above` (`o`, `O`), `put_after` and `put_before` (`p`, `P`),
  `undo_change` and `redo_change` (`u`, Ctrl-R), `mark_set` (`m`) and `mark_jump`
  (the backtick); and `operator_yank` (`y`), which a game leaves unbound.

The implementation is Vim-inspired, not an attempt to reproduce every Vim
edge case. Commands operate on the two-dimensional game grid and delete glyph
entities, so behavior around empty cells, camera edges, and composites is
defined by vif's motion/operator code.

## 5. Insert, search, and command text editing

Printable Insert input becomes `EventCharacterTyped`. Arrow/Home/End/Page keys
remain navigation, and Tab, Shift-Tab and Enter keep their Normal actions. Delete
removes the current glyph. Insert-mode Space and Backspace use forward/back
deletion semantics in addition to moving the cursor.

Search and command type the status bar's one line, never both at once
(`engine.Line`), edited as a menu's text box is: Left/Right and Home/End move its
cursor, a character types at it, Backspace and Delete remove the one before it and
the one under it, and in command Up/Down browse command history. The cursor's
block shows the character it stands on. Delete erases a glyph only outside the
line, and in an overlay's query, typed at its end, it removes nothing. That query
types through search's keys while the game's mode stays the overlay's, so a text
intent's handler decides by the game's mode, never the parser's. Search remembers
its last matched pattern and find commands their last target and direction, for
`n`, `N`, `;` and `,`. `*` and `#` search forward and back for the word under the
cursor, or else the first after it on its row, whole, so no word glyph adjoins a
match; on a row with no word from the cursor on, the first run of punctuation from
it, matched anywhere. Each becomes the search `n` and `N` repeat. A count on `n`,
`N`, `*` or `#` goes that many matches on, round the map as often as it takes. A
count on `;` or `,` repeats the find that many times, and a till repeated once
from against its target goes on to the next, as Vim's does, so `;` after `t` never
sticks. A step searches the one way it goes: a forward step with its match ahead
on a 499 by 246 map read 2.4 ms while it also ran the backward search round the
map, and 1.5 µs since.

The router retains up to 256 cursor undo positions, 256 command-history entries,
64 changes, one register and 26 marks. These are session interaction structures,
not persisted editor files; a new game ends the change history alone.

## 6. Macros

Macros record semantic intents after parsing, so they replay the same actions
even when they contain multi-key motions. Command and Overlay mode stay out of a
recording, the `:`, menu, help or console key that enters them included (Escape
in Normal among them), and so does an overlay's pointer, which Search mode hands
the overlay too: playback waits in both, so a macro replays Normal, Insert, Visual
and Search actions only.

| Sequence | Behavior |
|---|---|
| `qa` ... `q` | Record into register `a`; an empty recording clears it. |
| `@a` | Play register `a` once. |
| `3@a` | Play it three times. |
| `@@a` | Play it indefinitely. |
| `@@@` | Play every non-empty register indefinitely. |
| `q` + playing register | Stop that register's playback and record over it. |
| `q@` or `Ctrl-@` (`Ctrl-Space`) | Stop all playback; `Ctrl-@` works in every mode, overlays included. |

Registers are lowercase `a` through `z`. Different registers can play
concurrently. The 16 ms input ticker polls playback; each active register emits
at most one intent when its 250 ms playback interval has elapsed, and playback
waits while input is suspended (paused, Command or Overlay). Simultaneous work is
ordered by playback start time. Intents from playback are marked, so they are never
re-recorded, press no captured key, and dispatch with the macro origin, which
admits no APM.

Macro state resets on the instance that issues `:new` or `:new!`, and when a
scenario change or a join replaces the run; a reset the scenario
raises, or one crossed from the host, clears none, and nothing is saved across
process runs. Other operator preferences have a different reset contract (§9).

## 7. Mouse and automatic fire

When terminal mouse reporting is enabled:

| Input | Behavior |
|---|---|
| Left press | Move the cursor to the translated map cell and fire main. |
| Left or right press, or a finger, on a button | Press the button's key (§1), held until that button or finger lets go; never moves or fires. |
| Wheel over a button | Press the button's key for one notch, released at once (§1); never moves. |
| Left press held on the status bar | Open the [configuration menu](config-menu.md) after `MenuHoldDuration`, as Ctrl-G does; never moves or fires. A release or a drift past `MenuHoldSlack` cells first is nothing. A finger is this press on Android and in the browser, where it may land within 48 dp of the screen's foot, and the menu it opens there is the host's own ([Menu: Android and the browser](config-menu.md#android-and-the-browser)), whose taps never reach the run as presses. The hold, and every overlay, take the pointer with mouse input disabled too, so a phone can enable it again. |
| Left release | End held fire; release a held button or scrollbar thumb. Passed on from every mode. |
| Left press in an overlay | Outside its window, act as Escape: the configuration menu goes back a level, the telemetry filter's edit ends, any other overlay closes; the command line over the console keeps its text. On the scrollbar, move the thumb's middle to the press, or take hold where it lands on the thumb. In the configuration menu, select and act on its rows or focus a form field ([Config menu](config-menu.md#navigation)); in telemetry, select a card, or pin the one selected as Enter does. |
| Left drag in an overlay | Carry the scrollbar thumb a press holds, keeping the row it holds under the pointer. |
| Wheel in an overlay | Scroll its view `OverlayWheelRows` rows a notch, wherever the pointer is; a selected row or card stays selected. |
| Left drag | Continue moving the cursor. A finger moving while down is this drag on a phone, one per cell. |
| Held left | Repeat main fire at the shared repeat interval. |
| Right press/hold | Fire/repeat special without moving first, off a button. |
| Left press twice within `MouseDoubleClickWindow`, `MouseDoubleClickSlackPercent` of the screen apart at most | The second fires special as well, for a finger with no right button; both fire main, and a third press starts over. |
| Wheel | Move the cursor using the event coordinates, off a button. |
| Bare motion | Move only when free-mouse mode is enabled. |

A pointer takes no collectible by a click: a nugget is collected and a gold
sequence picked up by resting the cursor, its shield round it, on them
([Gameplay §6](gameplay.md#6-collectibles)), so a player with no keyboard earns
both.

Translation runs terminal to viewport by the game-area offsets, then viewport to
map through `ConfigResource.ViewportToMap`, which is the inverse of the centering
the renderer applies. A pointer in the margin around a map smaller than the
viewport resolves to no cell and is rejected rather than clamped, so a click can
only ever land on the cell drawn under it. The cursor is drawn on every cell the
pointer names at once; the simulation is placed on the newest of them once a tick,
so a fast sweep costs one placement a tick and cells it only passed are never
visited (D-18).

A bot's pointer names a map cell instead (`Intent.MapCell`), and the router takes
it only where `ConfigResource.MapToViewport` says the viewport shows it: a bot
reaches no further than a mouse on the same screen would.

`:mouse enable|disable|free` controls reporting and free motion. `:free` is a
short toggle for free mouse motion, on by default. The parser passes pointer input
on only in Normal, Visual and Insert, and the router drops it while the mouse is
disabled or input is suspended (paused, Command or Overlay); a release still ends
the held fire of a press made before, and a held button ends as play stops (§1).
An overlay's own left press, left drag and wheel are separate intents
(`IntentOverlayPoint`, `IntentOverlayDrag`, `IntentOverlayWheel`) that the router
resolves against the window it draws, through the same `OverlayGeometry` and
`tui.ScrollThumb` the renderer draws with, so a press lands on the row, card or
thumb under it; Search and Command pass them on for the telemetry filter's edit
and the command line under the console. A wheel tilted left or right, and the side buttons, report as
their own buttons and do nothing in a run.

Automatic fire is two switches, both on at the start (`[play] auto_weapon`,
`auto_special`): weapon auto-fire repeats the main-fire path, every ready weapon
held, and special auto-fire the special attack. `a` in Normal mode turns the one
over and `s` the other, as `:auto weapon` and `:auto special` do; `:auto <weapon|
special> on|off` sets one. Manual and held-button attacks remain available in
every state. Held-button and
auto-fire deadlines share de-duplication within each cooldown slot, and a special
fire request either makes says so (`FireSpecialRequestPayload.Repeat`), so a
scenario that answers special fire, as `shadows`' sonar does, answers presses
alone, and dust still ripening waits for one
([Gameplay §7](gameplay.md#7-weapons-and-attacks)). `a` remains ordinary text in
Insert, Search, and Command modes.

## 8. APM signal

APM exists to drive adaptive music, not to score macros or raw device event
rate. The scheduler admits dispatched input-origin events as gestures, so a
replay reproduces the count from the journal:

- macro playback, auto-fire, every other origin, and input under a hold admit
  nothing; the operator's pause, which no journal holds, gates nothing;
- one dispatch pass is one gesture: `i` changes mode, a click fires; the command
  line and the overlays are the operator's and no gesture;
- one key mashed diminishes: a key (the event, with a motion's direction or a typed
  character) repeated within 500 ms counts only on its 1st, 2nd, 4th, 8th... press,
  so `h` and `l` in turn count in full while a held or hammered `l` counts by its log;
- a pointer placement (`pointer` on the move record) counts one gesture when the
  pointer reverses after six columns of travel (a row is two) or has traveled forty
  one way since it last counted, at most one per placement and four a second, so a
  dodging pointer reads like mashed keys, a sweep or a slow round of the screen like
  a few presses, and jitter around one spot like nothing; the pointer alone reaches
  intense, not peak;
- a one-second bucket holds at most eight actions, a music APM of 480.

`GameState` publishes a 60-second APM and a five-second music APM. The status bar
shows the short window, which is the one the music system maps to tempo and
intensity; see [Audio](audio.md).

## 9. Command mode

The command dispatcher recognizes aliases shown in the first column.

| Command | Purpose |
|---|---|
| `:quit`, `:q` | Exit. |
| `:pause [on\|off]`, `:p`; `:pause menu\|command [on\|off]` | Hold the game until the next `:pause`; in a live session only the host may, every participant stops at the same tick, and a joiner lands held. A hold takes the place of a step's pause; `:step` ends a solo hold, `:new` any. `menu` and `command` set whether an overlay or the command line pauses a game that can pause (§2), kept as `[play] pause_menu` and `pause_command`. |
| `:new`, `:n` | Reset simulation state; in a live session only the host may request it, and every participant resets. |
| `:new!`, `:n!` | Reset, clear the initiating operator's telemetry HUD, pins and breakpoints, and return free mouse, auto-fire and speed to their startup values, for the run alone (`vif.toml` keeps the player's choices); a live session keeps its host's speed. |
| `:n <scenario>` | Rebuild the run on another scenario, by installed name or path. A scenario declares its own regions, so a different one needs a run of its own; naming the one already loaded resets in place instead. In a live session only the host may ask, and every guest rebuilds and rejoins with it. |
| `:wait [on\|off]` | Toggle or set whether a new game, and a join, waits for its player's press (§2): on by default, `-nw` off for a run. Saved in `[play]`. |
| `:help`, `:h`, `:?`; `:about` | Open overlays. |
| `:console [clear]` | Open the console; `clear` empties it. |
| `:menu`, `:g`, `:config` | Open the [configuration menu](config-menu.md). |
| `:content` | Show corpus telemetry. |
| `:free [on\|off]`, `:f` | Toggle or set free mouse. |
| `:auto <weapon\|special> [on\|off]`, `:a` | Turn weapon or special auto-fire over, or set it. |
| `:mouse enable\|disable\|free`, `:m` | Control terminal mouse input. |
| `:host <doors> [host\|migrate] [public\|private] [passphrase [<phrase>\|off]]` | Open this running game to participants at one or more doors, comma-separated (`:host :7777`, `:host :7777,wss://:7778`), or through a site's router (`:host vifs://lixen.com:7777`), which names the link guests join at wherever this run is and lists the game in the site's lobby where `public` asks ([Multiplayer §5.6](multi-player.md#56-relay-doors-and-the-router)), under the authority policy named: `host` ends the session with this participant, `migrate` hands it to a survivor. On a run whose session holds only its bots, opens that session. On a successor, opens a door at the address beside the port its session reaches it at, or names that port, and keeps `migrate`, which its players hold; it hosts from then on. A fork that keeps the players it relayed keeps the policy they hold alike. With `passphrase` the doors take the phrase given, or one made, shown as they open; with `passphrase off` none, a phrase `:host` or `:join` set forgotten; with neither the one the run holds. Refused while hosting or in any other session, which `:leave` leaves first. |
| `:join <target> [passphrase]` | Replace this solo game with the session at target, in any form `-join` takes, showing its door the passphrase, which that door must prove it holds; a browser looks a `vif://` link up on its site. Refused while in a session other than one holding only this run's bots, which come along, so `:leave` any other first. The game plays on while the dial runs and is replaced once the host answers, by the session waiting for the press that takes your place there (`-nw` takes it at once); a refusal leaves it as it was, and a join that fails after that starts a solo game. |
| `:spectate <target> [slot]`; `:spectate <slot>` | Replace this game with a run that only watches the session at target, in any form `-join` takes, looking from the player on `slot`: it takes no place there, plays nothing and is not named to its players. The game plays on while the dial runs, and its bots and journal end once the session answers; a refusal leaves it as it was. While spectating, `:spectate <slot>` follows another player and `:spectate` alone names the session; `:leave` starts a local game ([Multiplayer §5.8](multi-player.md#58-watching-a-session)). |
| `:register <site> <name> <password>`, `:login <site> <name> <password>`, `:logout <site>` | Run a site's account exchange in the background and report on the status line, one site's commands one at a time in the order typed: a registration derives the credential here and sends it; a sign-in is the site's two-step SCRAM, whose sign-in a native run keeps for the site's front door and a page's browser keeps as a cookie, the one it replaces revoked; a logout signs the run out and asks the site to revoke it ([Auth and session design §3.6](auth-session-design.md#36-admission-tickets-and-accounts)). |
| `:leave` | Leave the session and play on in one of your own from where the world stands, as the same participant: your bots leave with you and are seated again, each taking back its place, and the run is then in a session like the one `:bot add` opens on a solo run, which `:host` opens to others and `:join` replaces. Those left behind see you go as a lost link. Refused on a solo run, on one whose session holds only its own bots, and on a server. |
| `:identity reset` | While a join waits for its press: clear the identity saved for its game, each place kept there with its cursor's progress, so the press joins under a new one. The start screen's `!` button and the menu's Multiplayer row ask the same; refused where no join waits or its game keeps no place. |
| `:relay [on\|off]` | Toggle or set relaying for others: on, this run carries the game for a player who reaches it and not the host, as after a host loss; off, the default, only those that joined through it. Saved in `[play]`; refused in a browser. |
| `:takeover [on\|off]` | Toggle or set taking over as host: on, a session whose host chose `migrate` may move to this run when that host leaves, so the run listens on a port in each session it joins from then, except one it joins through a relay without `-listen`, and the session shares its address with the other players; off, the default, it also passes its turn in the session it is in. Saved in `[play]`; refused in a browser. |
| `:lan [on\|off]` | Set whether the games this run hosts are announced to its local network: off by default, saved in `[play]`, and in force whenever the run hosts. Alone, report the games found there, which the menu's Multiplayer page lists under Nearby games and joins from a row ([Multiplayer §5.7](multi-player.md#57-games-on-the-local-network)). Refused in a browser. |
| `:domain [shared\|player]` | Set what a session this run hosts shows its spectators, or alone turn to the other: `shared`, the default, the world its players share; `player`, with it the player domain of each cursor this run's own process plays, the host's and its bots', never a guest's and never through a router's door. Saved in `[play]`; refused in a browser ([Multiplayer §5.8](multi-player.md#58-watching-a-session)). |
| `:session` | Report the session role, address, participant, cursor slot, peer links, tick and map latch, then the authority, reachability, slowest link and snapshot cadence. |
| `:bot [[add] [N[:graph]\|graph]\|drop <slot>\|list\|create\|import\|export\|clear …]` | Add one bot or N, the scenario's own where no graph is named; drop your bot by slot, or any player's when hosting; `list` the bots and what they learned; keep your bot files ([Bots](bots.md#a-players-bot-files)). `-bot` takes the same words. Decimal `10`, hex `A` and `0xA` name the same slot. |
| `:player [drop <slot>]` | List all players and bots. Host-only removal drops the player and its bots, or one bot alone; uses the same slot grammar. |
| `:system <runtime-name> enable\|disable`, `:s` | Toggle a system that honors meta-system commands. |
| `:flow [group]`, `:graph [group]` | Toggle navigation flow-field or route-graph debug views. |
| `:machine [on\|off]` | Label each swarm, quasar, storm circle and scenario species with the state its behavior machine is in, and how far through a timed one. |
| `:speed [rate\|+\|-\|reset]`, `:sp` | Report or set the rational simulation rate; in a live session only the host sets it, and every participant changes at the same tick. |
| `:step [n]`, `:st` | Pause and advance complete ticks. |
| `:step [rate] fsm [region] [pause]` | Run until an FSM transition, optionally pausing there. |
| `:step [rate] ev <Event> [pause]` | Run until the named event is dispatched. |
| `:step off` | Disarm run-until and restore 1x. |
| `:region list\|spawn\|pause\|resume\|terminate ...`, `:r` | Issue one scheduler-owned region primitive. |
| `:replay restart\|tick <n>\|time <[[h:]m:]s>`, `:r` | In a replay only, where `:r` means it rather than `:region`: play again from the start, or go to a tick or 1x game time of the run shown. |
| `:log ...`, `:l` | Start/stop logging; set level/scope and snapshot period. |
| `:log rec [ticks\|flush\|fsm [on\|off]]` | Configure, request, or transition-trigger the flight recorder. |
| `:journal [start\|stop] [slot]` | Name the replay journals, open one from here, or close it; the run plays on as it was. With a slot, a bot seat of this run's. |
| `:telemetry [save\|hud\|unpin]`, `:t` | Open the telemetry overlay; `save` writes a point-in-time status snapshot, `unpin` clears pins. |
| `:hud [on\|off]` | Toggle or set the pinned-card HUD; `:t hud` is the same. |
| `:fps [auto\|<n>]` | Draw at most n frames a second, 10 to 120, never under one a tick; `auto` is three a tick, or 24 inside tmux or screen ([Rendering](rendering.md) §1). Bare, it names the setting. Kept as `[play] max_fps`. |
| `:edge [0-50]` | How near the view's sides the cursor comes before the view follows it, whatever moved it: a percent of the screen's size, 15 by default; 0 follows once the cursor is on the edge row or column, 50 on every move ([Rendering](rendering.md) §2). Bare, it names the setting. Kept as `[play] camera_edge`. |
| `:binaural [off\|fixed\|dynamic] [<preset>] [<volume>%] [<note>] [<slowest>-<fastest>]` | The binaural beat under the music: off, a preset's beat (`relax`, `focus`, `hyper`) or the tempo's ([Audio](audio.md) §1), at a volume from 0 to 100%, on a note from B1 to B5 (`e3`, `C#4`, `Bb3`), a dynamic one spanning beats from 1 to 40 Hz (`7-27`, `7-27hz`). Any of the five, each once; bare, it names the setting. This machine's own, as the mute is, so a replay's viewer and a spectator keep it. Kept as `[play] binaural`, `binaural_preset`, `binaural_volume`, `binaural_pitch`, `binaural_slowest` and `binaural_fastest`. |
| `:debug`, `:d [prof [on\|off]\|cpu [s]\|heap\|mutex [s]\|trace [s]]` | Open the profiler report, toggle the profiler, or write a CPU, heap or mutex profile or an execution trace; see [Logging and diagnostics](logging-and-diagnostics.md) §11. |
| `:d break event <Event>\|region <name>\|state <name>\|stat <key> [op] [value]` | Set a standing breakpoint: each time the event is dispatched, the region is entered (spawned, or started by a new game), any region enters the state, or the status cell starts to meet the comparison, the run pauses on the command line and leaving it resumes. Ops are `eq` (default), `ne`, `gt`, `ge`, `lt`, `le`; with no value a stat breaks once it is set — non-zero, true, or a string other than empty or `-`. Names match without case. Breakpoints persist across `:new`; `:new!` clears them. Refused in a live session. `:d break` lists them. |
| `:d break clear [<kind> <name> [op] [value]]` | Clear every breakpoint, or the ones matching; a stat named without a comparison clears every one on that key. |
| `:emit <EventName> [{ TOML payload }]`, `:e`, `:event` | Construct and publish a registered event for testing; the `Event` prefix is optional. |
| `:energy <value>`, `:heat <0-200>`, `:boost [<kind> [seconds]]` | Directly manipulate player state for development; heat past 100 is overheat. `:boost` alone fills heat and lights the surge; a kind (`surge`, `guard`, `gale`, `blade`, `quad`, `chain`, `sweep`) lights that boost for its own time or the seconds given. |
| `:god`, `:demon` | Set max heat, high positive/negative energy and every weapon. |
| `:w <weapon> <n>`, `:weapon` | Set one weapon's charges, named by the weapon or its attack (`rod` or `lightning`, `launcher` or `missile`, `disruptor` or `pulse`, `turret` or `bullet`, `emitter` or `ray`, `gun` or `tracer`): past its maximum it maxes out, and 0 takes it, the gun included. A negative `n` first flips the energy's sign, keeping its size, so the crossing drops every weapon but the gun, then sets the weapon to `-n`. |
| `:blossom`, `:decay`, `:dust` | Trigger effect/gameplay events directly. |

The event registry validates `:emit` names and uses generated payload type
metadata to decode optional inline TOML. Rows from `:system` down are mainly
developer and authoring controls.

In a live session, pause, step, breakpoints, system mutation, raw `:emit` and FSM
region operations are refused because applying them to only one scheduler would
desynchronize shared state. Pause alone is allowed to the authority while every
other participant is its own bot, which stands still with it; an arrival ends the
pause. The host's `:pause` crosses instead, so it stops everyone, and its `:speed`
crosses so everyone changes rate; a guest's is refused. Help, telemetry
and about overlays stay local and do not pause, logging and view controls are local
inspection, and resizes retain D-14's locked map bounds. Player grants and effect
commands remain available because they author the invoking cursor or use the
ordinary player-to-shared crossing path, unless the host started with `-no-cheats`:
then every participant refuses the grants, `:god`, `:demon`, `:energy`, `:heat`,
`:boost` and `:w`, with "Cheats unavailable in this session", as a run started so
refuses them "in this run", and the menu's Cheats rows read the same
([Configuration menu](config-menu.md#game)). The host's reset crosses at an agreed tick,
so every participant resets; a guest reset is refused. `:host`, `:leave` and `:bot`
are outside the guard: `:host` creates the session the guard protects, or opens a
door on one a successor took over, and refuses a run already in any other; `:leave`
takes the run out of it; and a bot joins through the session's own gate as any
participant does.

A spectator's run plays nothing. Its keys that move left or up follow the player
before the one it looks from and right or down the one after, a press on a
player's cursor follows that player, and every other play key is dropped
(`Router.spectate`); the operator's keys work as over a held game. Its commands
are those that inspect the run, change its own settings or what it looks from, or
leave: the rest answer "Unavailable while spectating".

A watched bot's run is the bot's to play (`World.DrivenByBot`). Its operator's
commands inspect the run, change the operator's own settings, or run the run's
clock, game and session: `:pause`, `:speed`, `:step`, `:n`, `:bot`, `:player`,
`:journal` and the session's. What the bot plays under answers "Unavailable while
a bot plays", on the command line and in the menu: its auto-fire, mouse, follow
mouse and wait, its camera edge, which bounds where it points, its cursor's grants,
and the world's events, systems and regions. While its operator types a command,
graph input waits and a live session keeps ticking. A recorded replay keeps less.

`:host` and `:bot add` can bind a listener, and they and `:join` start goroutines,
**inside the router's critical section**: the whole intent path runs under the world
lock and `mode/` must never acquire it itself. Such a command reaches
`mode.Session`, whose methods are therefore the lock-held forms; an
implementation that took the lock again wedges the instance at the tick the command
lands on, with neither a tick nor a signal able to recover it. The `Router` alone is
given it: a renderer or a bot, holding the context, reaches none. `:leave` only asks:
the run's loop serves it outside the lock, because closing the port it leaves waits
for handshakes that take the world lock.

Free-mouse and auto-fire preferences, time scale, telemetry HUD visibility, pinned
overlay cards, breakpoints, and the mode with its open command line, search or
overlay are operator-owned and survive plain `:new`. Both reset forms clear the
issuing instance's macros, and every instance's captured keys and status text.
`:new!` additionally clears the issuing instance's HUD, pins and breakpoints and
returns its two preferences and the time scale to their startup values (`[play]`'s
free mouse and both auto-fire switches, on by default, and the `-speed` rate);
peers retain their own operator state when the shared reset arrives. That return,
like a pin's HUD, is not saved: a later `:hud`, `:free` or `:auto` is, even when it
sets the value already held. Logging state
is process diagnostic configuration and survives both forms.

Telemetry cards contain at most 15 metrics. Empty player slots are omitted until
they become active. A clipped selected card consumes `j`/`k` scroll steps before
selection moves beyond it; page motions still move by viewport rows. `/` edits a
card filter in the overlay's hint row while the overlay keeps its mode: every
space-separated term must occur in the group or one of its metric names, Enter
keeps the filter for navigation, Escape clears it, and closing the overlay drops
it. Pinning a card turns the HUD on. The live HUD starts at the viewport's
top-left and wraps pinned cards into columns. If the viewport cannot fit every
whole card, a `hidden` line names the omitted groups; the HUD intentionally has
no focus or navigation mode of its own.

The console, which backtick, `:console` and the menu's Console row open, lists the
messages the status bar posted and the commands typed, newest at its foot, each under
the local time it came ([Rendering §9](rendering.md#9-ui-and-debug-projections)). It
follows its foot as lines come in until it is scrolled off, and again once scrolled
back: `j`/`k` and the arrows move a row, Page Up and Page Down a page, `g`/`G` and
Home/End to the oldest and newest, and the wheel and the scrollbar as in any overlay.
`:` opens the command line under it, which keeps those pages, the wheel and the bar:
Enter runs the command and Escape drops it, each back to the console at its foot, where
the command and its answer are. A secret typed (`:join`'s and `:host`'s passphrase but
the words `new` and `off`, `:register`'s and `:login`'s password) echoes as `***` there
and on the status bar; Up still recalls it whole. The console keeps the last
`ConsoleHistory` lines in memory: a restart, a scenario change, `:join` and `:leave`
carry them to the next run, and nothing writes them to disk.

Viewer keys are not entries in this command table or the keymap. A replay, and a
watched script or bot, reserve `p . , + - h j k l 0 q` for viewer pause, step,
step back, speed, pan/reset, and quit; those keys never reach the game as play. In
a live session only pan and quit are left, and a watched bot's `p`, which asks as
`:pause` does: its run hosting, every participant stops. `:`, the menu keys, the
help key and the backtick open the command line, the menu, help and the console
over it.
[Runtime and concurrency](runtime.md) describes playback.

System control uses `System.Name()`, which the manifest keys match. `:system`
refuses a disable that a system declares required, naming the dependents.

## 10. Keymap override files

One keymap is read over the built-in table, the embedded
`internal/asset/input/keymap.toml`, which stands alone when there is none. It is
the first of:

1. what `-k` (`-config-keymap`) or `vif.toml`'s `[paths] keymap` names: a file, or
   a keymap by name, one word with no extension, found as `input/<name>.toml` in
   the roots of 2 and 3 and then embedded (`vim`, below);
2. `input/keymap.toml` under `-config-dir`;
3. the same under the user root, the checkout `wad/` beside a `bin/` binary, then
   each system root.

`make install-config` installs the built-in table as `input/keymap.toml`, or brings
one already there up to date, and the embedded keymaps beside it. The retired
action names `append` and `toggle_auto_fire` are aliases of
`toggle_weapon_auto_fire` (`resolveAction`), the one way a renamed action keeps a
player's bindings; vim's append and substitute are `mode_append` and
`special_substitute_char`, which no default key binds, `a` and `s` turning
auto-fire. See [External filesystem
layout](filesystem-layout.md) for the shared root policy.

A keymap edited into an error mid-game is refused at the next restart in the
process (`:n`, a join, a host's restart), which keeps the run before's table and says
why; every world the run builds (a journal's twin, a correction's staging world, a
seat's run, a replay copy) takes the run's table too. A first start still refuses
it. A keymap the run does not own is named once at the start, `Keymap <file> read up
to date: ...`, only when this build reads it differently (a reset or a dropped
entry; bindings filled from the built-in table go unsaid), and is never written.

A file is merged over the built-in table, and a run fills the player's own with
each built-in binding it lacks unless it says `fill = false` (below), so every
binding in a filled one is then the player's. Each key names one action, and an
action can have any number of keys: the built-in table gives `quit` both `ctrl_q`
and `ctrl_c`, and `config_menu` both `ctrl_g` and `f10`. TOML refuses a key named
twice in a section; one key in two spellings (`space` and `SPACE`) binds as the
spelling that sorts last. Naming a key adds it to an action; moving an action also
sets its old key to `"none"`. Help reads its key column from the merged table, so
it shows a player's own bindings: every key of an action where an entry documents
that action alone, the first key of each where it documents several (`h/j/k/l`).
The accepted TOML sections, a rune section's keys one rune, `space`, `backslash` or
`zero`, a special one's a terminal key name (`ctrl_g`, `f10`, `page_up`...):

- Rune: `[normal]`, Normal and Visual; `[operator]`, the motions after `d`, `c` and `y`;
  `[prefix_g]`, the key after `g`; `[overlay]`, an overlay's.
- Special: `[normal_keys]`, Normal and Visual; `[overlay_keys]`, an overlay's;
  `[text_keys]`, Insert, Search and Command navigation and editing, and the
  configuration menu's forms.

Values are canonical action names from `internal/input/actionnames.go`, except
`press`, which a scenario's capture chooses the keys of. Use `"none"` to unbind a
default. A run reads the file as this build brings it up to date
(`input.UpgradeKeymap`), by config as it does `vif.toml`
([Filesystem §3](filesystem-layout.md#3-resolution-policy)), each section an open
table that config judges and fills key by key:

- **What goes.** A section it does not read, a key it cannot name and a binding it
  refuses, each with its own comments, so the built-in binding stands unless
  another spelling of the key binds it. Every other binding stays, unbindings
  included.
- **What comes.** Each built-in binding of a key the file binds in no spelling,
  with its comments. A file saying `fill = false` at its top, above its first
  section, gains none: it stays its player's own bindings alone, the built-in
  binding of each key it leaves out standing as it would written out.
- **Inline.** A section written inline (`normal = { h = "undo" }`) is edited where
  it stands, as a `vif.toml` table written inline is: what goes is taken from it
  and each binding it gains joins it.
- **No keymap.** A file setting something yet neither `fill` nor a section above
  is refused by a run, as one that does not parse is, and nothing writes it; an
  empty one, or one of comments alone, binds nothing of its own and is filled.

Starting, vif writes the player's own file back so, once, and names the changes as
it names `vif.toml`'s, counting the added keys past five. The player's own is the
file `-k` names, or the one in the `-config-dir` root or the user root; a `[paths]
keymap` or `root` counts as `-k` or `-config-dir` only from the player's own
`vif.toml`, and a file in the checkout's `wad/` or a system root, however named, is
never the player's. Any other is read up to date and left as it is, an embedded one
among them, and `-check` names the changes and writes nothing. A keymap that is no
regular file, a pipe or a link to `/dev/null`, is refused as such a `vif.toml` is
(`must be a regular file`). Under `-no-config` no root's `input/keymap.toml` is read
and none is written: the built-in keys stand unless `-k` names a keymap.

```toml
fill = false

[normal]
space = "fire_main"
v = "none"

[normal_keys]
backspace = "undo"
f1 = "none"
f2 = "help"

[prefix_g]
m = "motion_origin"
```

`-k vim`, or `keymap = "vim"` under `[paths]`, reads the embedded vim keymap
(`internal/asset/input/vim.toml`), which every build holds: each key vif reads its
own way goes back to vim wherever vif has vim's action for it, so any game plays
on the keys the tutorial taught. It names only what differs from the built-in
table and says `fill = false`:

- **Normal.** `a`, `o`, `O`, `p`, `P`, `u`, `m`, `y` and the backtick take the actions
  of §4's last item. `H` and `L` are the map's top and bottom rows, as `M` is its
  middle; `J` and `K`, by which vim joins lines and looks a word up, are unbound.
- **Control keys.** `Ctrl-R` redoes a change, `Ctrl-D` and `Ctrl-U` move half a
  page, `Ctrl-O` undoes a cursor move and `Ctrl-Z` pauses.
- **After an operator or `g`.** `H`, `L` and the backtick are those motions, `J`
  and `K` none, and `gm` is the middle column.
- **The game's.** What only a game does keeps its key: Enter, Space and Backspace
  fire, Tab and Shift-Tab jump to the nugget and the gold, `[` and `]` find a glyph
  in the column and `gh`, `gj`, `gk`, `gl` show the glyphs to jump to. Auto-fire
  and the console, their keys taken (`a`, `s`, the backtick), are `:auto` and
  `:console`.

A keymap `-k` names is read in place of a root's `input/keymap.toml`, never over
it, so a player's own changes to the vim keymap go in a copy under another name.

The built-in table is what a fill draws from, so another embedded keymap says
`fill = false`, without which a copy's first upgrade gains the whole table, and needs
its `put` line in the Makefile, as `vim.toml` has (`$(VIM_KEYMAP_SRC)`). Whether a
name is a keymap's or a file's is `paths.IsKeymapName`'s test, in the resolver and
in `Settings.resolve` alike, since a `[paths]` keymap name joined to the file's
directory is lost.

A scenario binds play keys for its run in its entry's `[keymap.normal]`,
`[keymap.operator]`, `[keymap.prefix_g]` and `[keymap.normal_keys]`, merged over
the default and the player's keymap, after the player's: an installed keymap is a
full copy of the defaults, which would otherwise undo it
(`input.ScenarioKeyTable`, `resource.Scenario.Keys`). It is read as written:
nothing fills it or writes it back. It binds no system action, no special key the
default keymap gives one and no other section, so the keys that quit, leave a mode
and open the menu and help stay the player's; a scenario breaking a rule fails to
load. The tutorial, with no gun to cycle, no clock to stop and no fight to find a
column in, binds the keys of §4's last item to vim's actions, but for the
backtick, each as the vim keymap binds it.
`TestTheVimKeymapPlaysTheKeysTheTutorialTaught` holds the two alike; a scenario
cannot bind `pause`, which the vim keymap moves to `Ctrl-Z`.

## 11. Change checklist

When adding interaction behavior:

1. Add or reuse a semantic intent; do not embed an engine callback in the key
   table.
2. Extend parser state only when the action requires a multi-key grammar.
3. Route the intent under the world lock and emit a domain event where another
   system owns the effect.
4. Add the canonical action to the action registry if it is remappable.
5. Update default mappings, help overlay content (`internal/help/topics.go`),
   keymap examples, and tests together. A new command also joins `commandNames`
   in `commands.go`; a test fails on any command the help names that it lacks. One
   that acts on the session takes the group of `mode.Session` it calls, not the whole.
6. Decide explicitly whether the action counts toward APM, can be recorded, can
   run from playback, and is allowed while paused.

A router test that chains keys, a motion then what acts from its cell, applies each
move and edit from the queue itself, a key at a time (`lineWorld` in
`internal/mode/router_test.go`, read back with `screen`): in a bare world whose cursor
entity carries no `CursorComponent`, `PushCursorMove` predicts nothing and only
crosses `EventCursorMoveRequest`, which no `CursorSystem` applies, so `LocalCursor`
stays put.

## 12. Source map

| Concern | Primary source |
|---|---|
| Intent/parser types | `internal/input/intent.go`, `state.go`, `machine.go`; enum strings in `strings_gen.go` (`go generate ./internal/manifest`) |
| Bindings and overrides | `internal/input/keytable.go`, `actionnames.go`, `keyconfig.go`, `binding.go` |
| Mode routing | `internal/mode/router.go`, `motions*.go`, `operators.go` |
| Search | `internal/mode/search.go` |
| Commands | `internal/mode/commands.go`, and what they ask of the session, `session.go` |
| Overlays and configuration menu | `internal/mode/overlay.go`, `console.go`, `config_menu.go`, `config_form.go`, `config_snapshot.go` |
| Help content | `internal/help` |
| Macros | `internal/mode/macro.go` |
| APM | `internal/parameter/apm.go`, `internal/engine/game_state.go`, admission in `internal/engine/scheduler.go` |
