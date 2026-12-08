# Native menu

The configuration menu as a host draws it with its own widgets: Android and the
browser do, from one JSON snapshot of the menu's tree, answering with ops on a
node's id. The terminal and the desktop window keep the `tui` menu.

## 1. Problem and scope

- A `tui` menu row is one cell, 12 dp tall at Android's default zoom, against its
  48 dp touch target: the text is hard to read and a tap lands on a neighbor.
- In scope: the [menu](config-menu.md) alone, however it is summoned (Ctrl-G, F10,
  Escape in Normal, `:menu`/`:g`/`:config`, a press held on the status bar). Help, telemetry, about,
  the profiler report and the command line stay `tui` overlays.
- Not in scope: new rows, editing launch options or the keymap.

## 2. Decisions

- **Runtime model, no generator.** Go sends the whole menu as one JSON snapshot
  whenever it changes, and the host draws it with one renderer per node kind and
  answers with hooks naming a node by its id. The Go library and the Java app ship
  in one APK built from one commit, and the page's files go out with the wasm they
  were built beside, so neither can drift at runtime; a generated template would
  miss the rows built at run time (scenarios, players, bots) and duplicate every
  label. The contract is the node kinds, the hook ops and the field input types
  (`mode.MenuKinds`, `MenuOps`, `MenuInputs`); a test reads them from the Java
  source and from `web/vif.js` and fails on a mismatch. If `android/` ever
  leaves this repository, the snapshot gains a schema version then.
- **General tree.** Pages, sections and rows are one tree of nodes of any depth,
  which both menus draw: the `tui` menu enters a top-level group as a page and draws
  a deeper one as a section title over its rows; the native menu expands a page in
  place and titles its sections.
- **Destructive rows confirm on native hosts.** A node marked `confirm` asks in a
  native dialog before its hook is sent: Restart game, Start &lt;scenario&gt;, Leave
  the session, Drop &lt;slot&gt;, and Remove or Cancel joining for a bot. The `tui`
  menu keeps its select-then-act press, which already asks twice.
- **Built on the frame.** The snapshot is built every frame the menu is open, under
  the world lock after the `tui` refresh, and pushed when its bytes changed. Measured
  on the build container (4 vCPU, five runs of `go test -bench`): the full tree with
  three bots, three other players and the scenario list marshals in 104–132 µs
  (median 113 µs), 14.5 KB of JSON, 46.6 KB and 228 allocations; the `tui` refresh of
  the Multiplayer page it replaces costs 15.5–17.3 µs (median 16.4 µs), 12.5 KB and
  92 allocations. At 60 frames a second that is 0.7% of a core while the menu is
  open, so it stays on the frame rather than moving to the input tick.
- **A search's rows act in place**, as the `tui` search's do; the host shows them
  flat in place of the tree. **`sfx_volume` stays a step**: one op, no number crossing.

## 3. The tree

- `internal/mode/config_menu.go`: `configPages` is six `configNode` groups (Game,
  Scenarios, Multiplayer, Settings, Developer, Launch options), each holding
  `section(label, nodes)` groups and rows, and an `extra` func for rows built at run
  time (`replayConfigOptions`, `scenarioConfigOptions`, `multiplayerConfigOptions`).
- Every node has an explicit `kind`: `group`, `toggle` (two choices, a `change`, or a
  bare command that turns it over), `choice` (more than two), `step` (`steps` or a
  `change`), `pick`, `action` (a command or its own `activate`), `form` (a spec in
  `configForms`), `info` or `separator`, a hairline between a section's groups of
  rows (`rule`), which no key selects, no search finds and no op acts on.
  `TestEveryNodeHasTheKindItsFieldsServeAndAnIdOfItsOwn`
  holds each kind to its fields.
- A node's id is its keys from the root joined by `/`: `settings/#Audio/sfx`,
  `scenarios/#Installed/pick/fighter`, `multiplayer/#Bots/drop/10`. Run-time keys hold
  `/` themselves, which `configNodeFor`'s walk down the groups on the id's path
  allows; the same test holds the tree to unique ids. The `tui` menu keys its rows,
  a search's included, by the same id, so `changeConfigMenu` is the selection lookup
  over `applyConfigNode`, the one function a key and a host's op reach.
- `OverlayMenu.Page` is the id of the group shown as a page, empty for the pages;
  `OverlayMenu.Scenarios` is the scenario list, scanned once when the menu opens
  rather than every frame.
- `config_form.go`: `configForms` gives each form its fields (label, default, help,
  and `input`: `text`, `number` or `uri`, which picks a host's keyboard) and a
  `submit`; `formRow(key)` is the row it opens from, a one-field form typed in on
  its row in the `tui` menu. `submitConfigForm` is the one submit, for the `tui`
  form and a host's values alike; its errors are sentences (`sentence`).

## 4. Snapshot

Built by `Router.MenuSnapshot` only while the menu is open on a host that draws its
own, nil otherwise; the app pushes it when its bytes differ from the last pushed.

The rows are built again each frame the menu shows them, and such a host takes the
whole tree each frame, as a `tui` search does, so a row builder with a side effect,
as Nearby games' `Look` has, runs on every page there.

```json
{
  "title": "Menu · game paused",
  "status": {"text": "Only the host can restart the game in a session", "kind": "error"},
  "form": {"id": "multiplayer/#Session/host", "error": "Address in use"},
  "done": "game/#Cheats/weapon",
  "query": "pause",
  "found": [{"id": "game/pause", "label": "Game / Resume"}],
  "nodes": [
    {"id": "game", "kind": "group", "label": "Game", "description": "...", "nodes": [
      {"id": "game/pause", "kind": "action", "label": "Resume", "description": "..."},
      {"id": "game/restart", "kind": "action", "label": "Restart game", "confirm": true},
      {"id": "game/speed", "kind": "step", "label": "Game speed", "value": "1x"}]},
    {"id": "scenarios", "kind": "group", "label": "Scenarios", "nodes": [
      {"id": "scenarios/#Installed", "kind": "group", "label": "Installed", "nodes": [
        {"id": "scenarios/#Installed/pick/fighter", "kind": "pick", "label": "fighter", "value": "current", "marked": true}]},
      {"id": "scenarios/start", "kind": "action", "label": "Start fighter", "confirm": true},
      {"id": "scenarios/#Other", "kind": "group", "label": "Other", "nodes": [
        {"id": "scenarios/#Other/scenario", "kind": "form", "label": "Other scenario",
         "fields": [{"label": "Scenario", "value": "", "input": "text"}]}]}]},
    {"id": "settings", "kind": "group", "label": "Settings", "nodes": [
      {"id": "settings/#Audio", "kind": "group", "label": "Audio", "nodes": [
        {"id": "settings/#Audio/sfx", "kind": "toggle", "label": "Sound effects", "value": "on", "choices": ["off", "on"]},
        {"id": "settings/#Audio/sfx_volume", "kind": "step", "label": "Sound effect volume", "value": "80%",
         "disabled": "Audio unavailable in this run"}]},
      {"id": "settings/#Controls", "kind": "group", "label": "Controls", "nodes": [
        {"id": "settings/#Controls/auto_weapon", "kind": "toggle", "label": "Weapon auto-fire", "value": "on",
         "choices": ["off", "on"]}]}]}
  ]
}
```

- Node kinds: `group` holds nodes; `toggle` has two `choices`, `off`/`on` unless the
  row has its own (`disable`/`enable`), and reads the second when on; `choice` one
  of its `choices`; `step` a value moved by a direction; `pick` one of a list, the
  one `marked`; `action` runs when activated, after a confirm when `confirm`; `form`
  has `fields`, each with `label`, default `value`, `input`, `help` and the `options`
  a list field offers, each a `name` with its `hint`, which a later snapshot fills
  as a fetch arrives; `info` is
  read only; `separator` carries nothing but its id. An action, a form and an info
  row carry no `value`.
- `id` is opaque to the host, which only echoes it back. `label` follows the state
  where the row's action does (Pause, Resume); `description` is the row's help.
- `disabled` is the reason, the sentence the command refuses with
  ([unavailable](term-index.md)). A disabled node is drawn dimmed, its reason first,
  and sends no hook; an info row carries none.
- `status` is the status bar's line and its kind, as `parameter.StatusKindNames`
  names it (`notice`, `progress`, `error` for a refusal, `alert`...): the native
  menu covers the bar, so a refusal shows here instead.
- `form` is the error of the last submit that failed, by id, until the next op. The
  host shows it on that form.
- `done` names a form whose submit succeeded and left the menu open, a cheat's, in
  the one snapshot after it: the host dismisses that form's sheet, or puts its
  field back to its default, as that snapshot arrives, and not when it draws the
  same snapshot again, as a page opening does.
- `query` and `found`: a search is Go's, as in the `tui` menu. `found` lists the
  matching ids with their `Page / Row` labels; the host shows those nodes flat in
  place of the tree, and "Nothing matches" for none.

## 5. Hooks

The host makes one call, which never blocks its UI thread: `Game.menu(op, id, arg)`
on Android, a `menu` message to the Worker in the browser. The host queues the op on
a channel, the loop selects on it as it does on `Away`, applies it with
`Router.MenuOp` under `RunSafe` and dispatches what it pushed.

- `set id value`: a `toggle` or a `choice` to one of its choices; a value the node
  lacks or already shows changes nothing.
- `step id ±1`: moves a `step`, as Left and Right do.
- `activate id`: runs an `action` or marks a `pick`; for a `confirm` node the host
  sends it after its dialog. A form is the host's to open, which sends it as the form
  opens, so a field that lists what a site offers fetches it.
- `submit id fields`: a form's values as a JSON array of strings, fields left out
  taking their defaults. Success closes the menu, except a cheat's, which leaves it
  open and sets `done`; failure sets `form`.
- `search text`: sets the overlay filter, as typing after `/` does; empty clears it.
- `close`: Back or × at the menu's top level. Runs `Router.closeOverlay`.

An op resolves through `applyConfigNode`, which the key path calls once it has the
selection, under the same origin, so a replay matches. An op on an id that no longer
exists, a bot that left, is dropped; one on a disabled id answers with its reason on
`status`; any op drops the form error standing from the last submit.

The host never closes the menu by itself. It sends `close` and dismisses the menu
when a snapshot says it is hidden. A hidden snapshot (an action ran, Ctrl-G, the run
restarted) dismisses whatever is up, picker, confirm and form included.

## 6. Host seam

`internal/app/presentation.go`: `menuPresentation`, an optional interface with
`Menu(snapshot []byte)` (nil hides) and `MenuOps() <-chan mode.MenuOp`. When the
presentation has it, `renderContext` builds the snapshot after `RefreshConfigMenu`
and `pushMenu` hands it over when its bytes changed, the first frame included, so a
run replacing another dismisses what that one left up; `RenderContext.NativeMenu`
leaves the `tui` menu layout undrawn; the loop applies each op with `App.menuOp`.
The router still holds the overlay content, so modes, `pause_menu` and the summons
stay one mechanism. The `vif_headless` profile builds without it.

## 7. Android

- `android/game`: `Listener.Menu(json)`, empty for a closed menu; `Game.Menu(op, id,
  arg)` queues an op; the view implements `menuPresentation`.
- `MenuDialog.java`: a `Dialog` nearly the screen's size, like the start screen's
  touch controls window, in the site's dark theme and font from `StartScreen`'s
  constants and `font`. It has its own window, so `SOFT_INPUT_ADJUST_RESIZE` lifts
  a field above the keyboard while the activity stays `adjustNothing` and the grid
  is never cropped; `MainActivity` ignores the keyboard's insets while it is up.
- Layout: the title (what the game does meanwhile) and ×, then a search field; below,
  a `ScrollView` of rows at least 48 dp tall, their text in sp so the system's font
  scale applies, and drawn at 90% as the page draws the site's font; a page expands
  in place under a chevron and its sections show as titles over their rows; a
  disabled row is dimmed and shows its reason first; the status line sits at the foot
  and keeps a line's room while empty, so no message moves the rows.
- Widgets by kind: `toggle` a `Switch`; `choice` a row showing its value, which
  opens a radio list; `step` −, the value, +, each a 40 dp ring in a 48 dp target;
  `pick` a radio row, the Start action
  under the list naming the marked one; `action` a row that acts when tapped, after
  a confirm dialog when `confirm`; `form` one field as an `EditText` on the row,
  whose keyboard action submits, with the error under it, and more fields in a
  sheet with the focused field's help under it and the error above Submit and
  Cancel, the keyboard following `input`, each field an `AutoCompleteTextView`
  that drops down its `options`, all at a tap and those whose name begins as typed;
  `info` a label over its description;
  `separator` a hairline in the panel, a row of 13 dp that takes no tap.
- Controlled widgets: a tap sends its hook while the widget keeps showing the
  snapshot's value, so a refused change never flickers; the next snapshot says what
  happened. Updates land in place: views are keyed by id, labels, values, enabled
  states and choices rewritten where they changed, rows removed first where the
  tree's shape changed and new ones inserted, so a row that stands is never detached
  and a tap landing on it as a snapshot arrives still acts, and expansion, scroll
  position and focus are kept. Text typed into a field
  belongs to the host until submit, and a snapshot never overwrites it. Which pages
  are expanded is remembered for the run but not saved.
- Back closes the innermost of confirm, picker and form, then clears a search, then
  sends `close`: `configMenuBack`'s order, with expansion in place of the page level.
  A tap outside the window does the same.
- Hardware keys, in the dialog's `onKeyDown` and never in a field being typed in:
  arrows, Tab, Enter and Space move focus and act, as Android's focus does; `j`/`k`
  move focus and `h`/`l` step or cycle the focused row; `/` focuses the search
  field; `q` and Escape go back; Ctrl-G, F10 and F1 go to the run as keys, which
  close the menu or open help over it, as in the `tui` menu.
- TalkBack reads the platform widgets, and each row describes its label, value and
  reason. Platform widgets only: no androidx or Material dependency and no
  `RecyclerView`; the menu has fewer than a hundred rows.

## 8. Browser

- `cmd/vif/browser.go`: `menuHost`, the `menuPresentation`, posts each snapshot
  as the page's `menu` message (`terminal.PagePost`) and takes the page's `menu`
  ops through `Page.Handle`. It is the presentation only where
  `terminal.PageHas("menu")`, which `web/vif.js` says in the `features` it opens
  the page with, so a page whose script draws no menu keeps the `tui` one.
- `web/index.html` holds the `<dialog id="config">`, `web/terminal.css` its rules
  in the site's tokens, shared with the controls window, and `web/vif.js` its
  section, the layout and kinds of §7 in the page's controls: a page is a heading
  ruled off from the one above whose rows open under it in the tinted panel behind
  the stripe; a toggle is a switch, a choice a `<select>`, a step − and +, a pick a
  radio row, an action a row ending in a chevron with a confirm sheet where the run
  says so, a one-field form a field on its row whose Enter submits, a field's
  `options` its `<datalist>`, a longer one a
  sheet, a separator a hairline; the sheets are nested `<dialog>`s. Every browser draws it, touch or not,
  so each host has one look. Rows are keyed by id and rewritten in place, as on
  Android, and the search field under the title lists the rows found.
- Back and Escape take the innermost sheet, then a search, then send `close`, and
  a held Escape acts once; a browser that closes the window on Escape regardless has
  the run told, so no menu stands unseen. `j`/`k`, `h`/`l`, `/`, `q`, Ctrl-G, F10
  and F1 work as in §7. The browser's Back button is the game's Escape, as it was,
  which the run answers by clearing the search or closing the menu, and from Normal
  mode by opening it. The Back that brings the start screen back closes the menu
  first, its `close` sent ahead of the away, which the run takes after it.

## 9. Verification

- Go gates: `go build ./...`, `GOOS=js GOARCH=wasm go build ./...`,
  `go build -tags vif_headless ./...`, `gofmt -l` on changed files,
  `go test ./internal/mode ./internal/render/renderer` and the menu and
  presentation tests of `./internal/app`, `go -C android test ./...`, and
  `GOOS=js GOARCH=wasm go test -exec="$(go env GOROOT)/lib/wasm/go_js_wasm_exec"
  -run Browser ./cmd/vif`.
- Tests, one per rule: every node's kind matches its fields and ids are unique; a
  host's op and the key path reach the same state, for each kind; an op on a
  vanished id is dropped; an op on a disabled id answers with its reason; a failed
  submit keeps its error and a successful one closes the menu; `search` finds what
  `/` finds; `close` resumes a game the menu paused; the snapshot changes only with
  the menu, and a host is handed it only then, the first frame included; the overlay
  leaves the menu undrawn under a host's; the Java and page contracts match Go's;
  the binding and the bridge carry snapshots out and ops in.
- A method the menu comes to call on `engine.SessionController` panics in
  `internal/mode`'s tests, whose double (`menuSession`) embeds the interface as nil,
  and one added to `game.Listener` stops `android/game`'s tests building
  (`menuListener`), which no root `go test ./...` compiles: give both doubles the
  method; the gates above run the Android module's tests.
- A row added to a Settings section moves two tests that hold the page by its rows:
  `TestTheSnapshotCarriesEachKindWithWhatItsWidgetNeeds` counts the Audio section's,
  and `TestAPressDrivesTheMenu` presses rows by number down to Controls' weapon auto-fire.
  A row whose command asks by an event, as the mute and the binaural beat do, reads
  its new value only once the event settles: `internal/mode`'s tests are tag-free
  on a world with no audio resource, so they read what was pushed off the queue
  (`TestTheBinauralBeatIsAskedAsTheMuteIs`), and what the setting then does is held
  in `internal/system`'s audio-tagged tests, on a real engine.
- Java: type-check with `javac` against Robolectric's `android-all`
  ([Development §12](development.md#android)), build the APK with `make android`,
  and on a device or emulator: open the menu by each summon; try every kind, a
  search and a one-field form; fill the request form with the keyboard up; rotate
  the device with the menu open; press Back at each layer; join a session as a
  guest, where the host-only rows are disabled; use it with TalkBack.
- Browser: `make wasm` into a copy of `web/`, served and driven with Playwright
  ([Development §13](development.md#the-browser-under-playwright)): Ctrl-G
  and a finger held on the status bar open it, a switch turns through the run, a
  select and a stepper apply, a confirm sheet opens and Escape closes it alone,
  a search finds the rows `/` finds, and × closes.

## 10. Notes

- **Live values:** values, labels, disabled reasons and run-time rows change while
  the menu is open: a bot joins then leaves, the host pauses, the session summary
  changes. Controlled widgets and keyed in-place updates handle this; a confirm,
  picker or form open on a row that disappears is dismissed.
- **Ordering:** snapshots come from the loop's goroutine and reach the UI thread in
  order through `runOnUiThread`. Ops go the other way through one channel, also in
  order. A tap made on a stale snapshot is resolved by id against the current tree.
- **Parity:** the `tui` menu drills into a page while the native one expands it in
  place. The ops, the Back order and the keys of §7 keep everything else alike;
  `multi-platform.md` records the difference as one the host forces.
- **Form errors** belong to the form, not to a field, so a message names its field
  ("Bot count must be 1..16").
