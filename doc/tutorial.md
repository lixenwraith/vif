# Tutorial scenario

A working doc: what the tutorial is, what its foundation already holds, what is
still to lay, and the decisions it waits on. The todo item points here.

## 1. What it is

A scenario, `wad/scenario/base/tutorial`, that teaches the game and its vi-style
moving, typing and editing the way Vim's `:Tutor` does: one lesson at a time on a
responsive map, combat off. Each lesson is laid out the same way, top to bottom:

- a heading in the small splash face (`EventSplashTextRequest`, `font = "small"`):
  the keys it teaches, as `w b e`;
- an explanation of up to five lines of 62 columns, laid as scenery glyph lines
  (`EventGlyphLineRequest`, `scenery = true`), which nothing types or deletes,
  each key it names called out bright (`accent`);
- a practice line, laid as typeable glyphs with the ones its goal names bright
  white, and the cursor moved onto it (`EventCursorMoveRequest`);
- a status-bar prompt (`EventMetaStatusMessageRequest`, `kind = "goal"`) for what
  the lesson waits on, held under every other message until the next.

A lesson ends when its state's guard sees the result: the cursor at a cell
(`EventCursorMoved` with `PayloadIntCompare` on `x` and `y`), an edit asked for
(`EventDeleteRequest` by its range, `EventGlyphReplaceRequest` by its text,
`EventGlyphPutRequest`), a glyph typed (`EventCharacterTyped` by its `char` and
cell: a line's last, never a count of glyphs, and a delete of any shape taking
it, `PayloadCovers`, moves on too), a mode entered (`EventModeChanged`), or a
captured key pressed (`EventInputPressed`)
([FSM reference](fsm-reference.md#splash-text-and-glyph-lines)). The map's bottom
row is read from `map_height` each tick (`on_update`: `ConfigToVar`, then the
arithmetic actions), so a resize mid-lesson moves the goal with the map; a
heading stands at the top left, and a lesson is laid again when its state is
entered again.

## 2. What it holds

`wad/scenario/base/tutorial` runs twenty-two lessons and a free practice; `vif -s
tutorial` plays it, `vif -s tutorial -check` validates it with its corpus. In order:
`h j k l`, `w b e`, `0 ^ $`, `f t ; ,`, counts, `x dd`, `dw D`, `i` and typing,
`A I a`, `o O`, `c cc C`, `r ~`, `.`, `y p P`, `u` and Ctrl-R, `% { }`, `/ n N`,
`* #`, `m '`, `gg G M`, `v` and its `d`, then what a game makes of the keys the
tutorial gave back to vi. What it stands on:

- Two splash faces (`asset.SplashFaces`): the large one as before, and a small one
  six by twelve pixels, drawn two pixel rows a cell with half blocks and a cell a
  pixel on a text console ([Rendering §7](rendering.md#7-layer-inventory)).
- `EventSplashTextRequest` writes a heading at a cell; `EventGlyphLineRequest` lays
  a typeable or scenery line, under the cursor too; `EventGlyphClearRequest`
  removes the glyphs in a rectangle at once, which a lesson's exit uses: dust-all
  would turn the text into dust that orbits the cursor and hides the next lesson.
  The glyph system lays and clears while it is disabled, so no corpus line lands
  on a lesson, and a clear ends the change history, so `u` takes back nothing of
  the lesson before.
- A scenario carries its corpus: the entry's `[content] files` names TOML corpus
  files, in its container under its digest, which the run types in place of its
  roots'. The tutorial's is code in blocks of two to five lines.
- `[content] blocks = true` lays a corpus block whole, its lines on consecutive
  rows from one column, rows nothing else holds with an empty one each side, so
  `%` finds a bracket's pair in its block and `{` `}` hop between blocks; a block
  no slot holds is passed over, and every scenario that leaves the key unset
  spreads lines as before. A block is five lines at most, the corpus's limit, so
  no longer one is split.
- `EventKeyCaptureRequest` takes `modes` and `idle`: the tutorial captures `s` and
  `S` in Normal and Visual with no operator, prefix or label pending, so `fs` and
  `qs` still take their letter, Insert types it and `2s` skips once.
- `EventModeRequest` asks the router for a play mode, which it enters as the
  mode's key would: each lesson asks for Normal as it stands the cursor.
- `EventMetaStatusMessageRequest` takes a `kind`, a notice unless it names
  another (`announce` posts an alert: a server's alone): the prompts are goals, which the bar holds under every message and the
  start prompt rather than showing for a notice's five seconds, so after `:n` it
  says a key starts lesson 1, and a command's answer gives the goal back as it ends.
  Each fits the line's 62 columns of an 80 column screen: a longer one would hold
  the items' row for its whole lesson.
- The entry's `[keymap.normal]` and `[keymap.normal_keys]` bind, over the
  player's keymap, `a` to `mode_append`, `p` and `P` to the puts, `o` and `O` to
  `mode_open_below` and `mode_open_above`, `u` and Ctrl-R to `undo_change` and
  `redo_change`, `m` to `mark_set` and `y` to `operator_yank`
  ([Input §10](input-and-modes.md#10-keymap-override-files)). The vim keymap
  binds each the same, so `-k vim` plays any game on the keys taught here, and
  the last lesson says so.
- A glyph line takes an `accent`, a mark its text brackets the runes it calls out
  with: they are laid bright white and the mark takes no cell
  (`GlyphLinePayload.Accent`). A note calls out its keys with it, a practice line
  the glyphs its goal names, and a `Label` lies beside a line to say what a step
  does there.
- Every glyph of a line a scenario lays is text to read (`ProtectFromSplash`): the
  magnifier takes the nearest place clear of it, from the cursor or from the row
  nearest it that a place beside it fits the map on, and covers it only where
  there is none (`SplashSystem.calculateProximityAnchor`). The notes keep to 62
  columns, which leaves it the map's right on an 80 by 24 terminal. The
  magnifier's box is twelve cells square and stands 25 cells or more from the
  cursor, so beside it the box needs six rows above the cursor's and five below:
  on the tutorial's 20 rows it clears a lesson's text only at the map's right, and
  only where that text ends by column 65 and the heading's box by column 63
  (`TestTutorialsMagnifierStandsClearOfItsText`).
- A lesson on a key that enters Insert is a step a key (`Append`, `Open`): each
  lays its own line, stands the cursor and waits for the bright glyph the key
  lands on, then for esc, so no step is done before its turn and none waits on
  another's keys. The `.` lesson repeats a delete, and its notes say what else
  `.` repeats.

A lesson is a state under `Lesson` whose own exit clears it (`Clear`: every
glyph and the heading, under a white flash; the parent's exit runs only when the
last lesson leaves) and whose entry lays its text; `s` goes to the next and `S`
to the one before, and a lesson in steps nests each further step as a child,
which keeps the text laid. A lesson that ends on a typed glyph ends in a step
that waits for esc, which drills it; `.`, which ends its replay in Normal,
passes it at once, and a delete that takes the glyph goes on past it, since an
`x` in Normal leaves no esc to wait for. One that ends on a delete waits for no
esc, which a `d` in place of a `c` never needs. `Stand` asks for Normal
(`EventModeRequest`), so every lesson opens there whatever mode the key that
ended the last left, `cc`'s Insert or the Visual an `s` skipped from, and places
the cursor a tick after the entry, behind the step right that typing a lesson's
last glyph still owes. The map floor is 79 by 20, the view an 80 by 24 terminal
shows, so no lesson there scrolls and `G` leaves the next heading in sight: the
heading at row 1, the notes at rows 8 to 12 and the practice lines at rows 13 to
17, Open's note between its two, all from column 4 and ending by column 78. The
Visual lesson practices on five rows and turns the shield system on for itself
alone, so the ping bounds have a reach to show, and Free turns the glyph spawner
on: each through a region it spawns (`reach`, `practice`), whose systems a
join's or a reload's install re-derives, as it would not an action's toggle.

The lesson's text is each instance's own, laid by `reconcile = true` actions, so a
join or a reload that installs a later lesson lays that lesson's text in place of
the first one its own boot laid. Lesson 1's x is a typeable glyph, which `$`, `w`
and `e` reach as they reach a word.

The tutorial seats one player (`max_players = 1`) and takes no bot beside that
player: a seat is refused before a session opens and a bot's own run at the
door, for good, though a bot may play it alone (`-watch -bot 1`). Its lessons
end on a player's edits, typed glyphs and mode changes, local events only that
player's instance holds and can judge (D-20). A guest of a server holding it,
as a browser's page is, asks the server for each transition such an event
triggers (`EventFSMTransitionRequest`), so a lesson ends there as it does
alone, two leads after the edit. A server's probe reads ready
while its one place waits for a player away, so a reloaded page takes that
place back, which no other dial is given; a second person is refused as the
session full, a host of it lets others spectate only, and a scripted host
refuses a lobby that would wait for a guest forever.

## 3. The next round

- **More lessons**: `[ ]`, `gl` and the color markers, `q` and `@` macros, and
  `N`, `M`, `C`, `X`, `P` and `s S` practiced rather than told (`s` and `S` skip
  and go back here).
- **Re-layout on resize**: a lesson laid for one map stays where it was laid; a
  transition on `EventScreenResize` through a relay state would lay it again,
  since a state re-entering itself runs no entry actions. Below 80 columns the
  camera cuts the notes, which reach column 65; a lesson laid from the viewport's
  width would show them whole.
- **Centering from the map's edge**: a text or line placed from the right or the
  bottom edge, or the center (an `origin` on the request,
  [FSM reference](fsm-reference.md#event-emission)), would spare the scenario
  its arithmetic.
- **Sound**: a chime on a lesson cleared, as recall cues.

## 4. Decisions taken

- A vim key whose letter a game reads its own way has an action no default key
  binds, and the tutorial binds it through its keymap, over the player's, rather
  than through a capture answering the key.
- A put glyph is the glyph yanked, rune, color and level, and scores as any.
- Visual's selection is the ping bounds, and `d`, `y`, `r` and `~` stay in
  Visual; vim's block insert has no counterpart, since Insert lays no text, so
  `I` and `A` leave Visual for Insert as elsewhere.
- The practice text is the scenario's own corpus, not the run's, and block
  placement is the tutorial's choice: `fighter` and `td` spread lines as
  before.
- The tutorial's cursor has no shield outside the Visual lesson, so Visual there
  moves and edits as Normal does.
- The tutorial runs no particle system: Space, a game's special fire, which auto
  fire presses too, would turn the practice code's dark glyphs to dust.
- A click or tap on a lesson's goal ends it as the motion would:
  `CursorMovedPayload` carries no pointer bit, and a tap is how a phone moves the
  cursor.
- `y` yanks only where a keymap binds it, as the tutorial's and the vim keymap
  do: a game binds no put, so its yank would fill a register nothing reads.
- The backtick stays the console's: the Marks lesson teaches `'` and says that
  vim's backtick returns to the marked cell itself, which the vim keymap alone
  binds (`mark_jump`).
