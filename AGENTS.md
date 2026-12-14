This is a contract, not a suggestion.

This file holds what agents need to know of vif alone. The rules every
lixenwraith repository shares are in [AGENTS-COMMON.md](AGENTS-COMMON.md), and
they bind every repository in the task: read them before this file. Line 1 of each
copy is its version; `head -n1 ../*/AGENTS-COMMON.md` lists the copies in the
task's checkouts, and where another lixenwraith repository's copy is higher than
this one's, read that copy first. Where this file and AGENTS-COMMON.md disagree,
this file holds for vif.

# vif

A real-time roguelike typing shooter played with vi-style motions, offline solo
or online multi-player: in a terminal, a desktop window, on Android or in the
browser.

# Start here

Find the task below, read what its section names in the order given, and run what
it says to run. The Working rules further down are the contract for any change
made to this repository; explaining the code, or writing a scenario kept in a
player's own configuration, needs none of them.

## Explaining the code

1. Find the subject's topic in `doc/package-map.md`:
   `grep -n -i netcode doc/package-map.md`. The topic names the documents that
   explain it, in reading order, and Packages at a glance lists each package that
   carries it with what the package does.
2. Look up a word met in a document or the code in `doc/term-index.md`. The file
   is long: search it, never read it whole. This prints, whole, each entry whose
   term or a name its `also:` lists holds the word:

   ```bash
   awk -v RS= -v w=correction 'index(tolower(substr($0, 1, index($0, " — "))), w)' doc/term-index.md
   ```

   The entry says what the word means here, links the section that explains it,
   and names the package and identifier. An entry's line runs to 3,000
   characters, so a name cited inside entries is found with
   `grep -n -o -i '.\{0,60\}keepexact.\{0,60\}' doc/term-index.md`.
3. `doc/architecture.md` shows how the parts fit together, and `doc/README.md`
   names every document and the question it answers.
4. Documents are long too: list one's sections (`grep -n '^## ' doc/<name>.md`)
   and read the section needed. Then read the code: the package's doc comment, then
   the file the document or the entry names.

The code, the generated manifest and the shipped configuration decide wherever a
document disagrees with them.

## Building a scenario

A scenario is a game mode or a level written in TOML, with no Go and no build: a
directory rooted at `scenario.toml`, holding the regions and states the game runs
through, the actions and guards they use, and any species, loot and maps of its
own.

1. Copy the shipped scenario closest to the idea from `wad/scenario/base/` into the
   player's own root, `~/.config/vif/scenario/<name>/` on Linux and FreeBSD
   (`doc/filesystem-layout.md` §2 names the others), and change it there. `blank`
   is an empty arena; `dummy`, `recall` and `shadows` are small games in one file;
   `cave` brings its own species in `behavior/` and bots in `bot/`; `td` is split
   into regions, a file each.
2. Read, in this order:
   - `doc/fsm-and-configuration.md` §3, §11 and §12: the entry's keys, how a
     scenario is laid out, and what a load checks;
   - `doc/fsm-reference.md`: every key, action, guard and lifecycle hook, behavior
     programs, loot and maps, each with its arguments;
   - as the scenario needs them: `doc/machine-design.md` §6 for species of its own
     (data species, written as behavior programs like those in
     `wad/scenario/base/cave/behavior/`), `doc/toml-macros.md` for macros,
     `doc/bots.md` (Writing a graph) for bots, `doc/content-assets-and-tools.md`
     for its typing text and wall images, and `doc/tutorial.md`, a scenario built
     a lesson at a time.
3. A scenario's hooks into the game are the events it waits on and sends, and the
   actions, guards and config fields it uses. `vif -schema` prints every one as
   JSON with its fields and arguments; the FSM bridge,
   `internal/manifest/fsm_bridge.go`, binds them to the game. A name the schema
   does not print does not exist.
4. Check it with `vif -check -s <name>`, which loads every file and names each
   fault by where it sits, then play it with `vif -s <name>`. A transition on a
   local event seats one player, so its scenario sets `max_players = 1`.

### A custom build: components, systems and renderers

What no action, guard or event can say is a change to the game's Go code, a layer
deeper, built from a checkout (`doc/development.md` §2, and §3 for the code it
generates). `doc/ecs-and-events.md` §10 says how to add a component, system or
event, `doc/package-map.md` §6 describes the manifest that lists them,
`doc/rendering.md` §11 says how to add a renderer and `doc/combat.md` §8 a weapon,
and `doc/gameplay.md` describes the systems there are. The Working rules below say
how the code is kept, and a change sent back follows them.

## Contributing

`CONTRIBUTING.md` says what is welcome and how a change is sent. The work open to
anyone is the `doc/todo.md` items whose status is `open to contribution`; the
file's header defines each status. List them with
`grep -n -B3 'Status: open to contribution' doc/todo.md`, then read the item whole
and the documents it names. Another item, or a change no item names, is asked
about in an issue first. The Working rules below bind the change.

# Working rules

## Data

- Embedded files live in `internal/asset/`, except the instruments the audio
  bank plays, which live in the audio module's `bank` package
  (`lixenwraith/audio/bank`), and the cell font a graphical host draws with,
  which the terminal module's `atlas` package embeds
  (`lixenwraith/terminal/atlas`). External files live in `wad/`, laid out exactly
  as they install. Distribution files installed outside a config root (desktop
  entry, icons, shell completion) live in `deploy/package/`; the manual is
  `doc/vif.6`. Nowhere else, and never beside the code that reads them.
- The audio bank (`internal/asset/audio/bank`), the sound effects and the music,
  is vif's own content, shaped by hand: nothing trained or fitted is written into
  it, by a tool or a change, and no other module embeds or imports it. stapes
  reads the copy an install puts in the user root.
- `pkg/` never imports `internal/`. A leaf package that needs game data takes it
  from its caller.
- Resolution is flag, `-config-dir`, user root, the checkout `wad/` beside a
  `bin/` binary, system roots (`/usr/local/etc/vif`, `/etc/vif`), embedded.
  Never add a working-directory probe.

## Scope

- Per-kind data lives in one table indexed by its kind (`component.WeaponSpecs`, the
  combat profile matrix); a new kind adds a row, never a switch or a parallel field.
- The game is in development: a change may break the wire protocol, the journal,
  the log, captures or settings. Bump the version the artifact carries and move on;
  never hold or narrow a fix for backward compatibility.

## Platforms

- One game on every host: terminal, desktop window, Android and the browser.
  A command, key, gesture, layout or setting works the same on each wherever the
  host allows; a difference the host forces is documented in
  `doc/multi-platform.md`, and a touch gesture one touch host has the other gets.
- What a player reads (status bar, menu, errors, manual) uses one vocabulary on
  every host. Name the platform as the player knows it ("a browser", "Android",
  "this build", "this run"), never a package, build tag, GOOS or system call.
- A feature a host lacks reads `<Thing> unavailable in a browser`, `in this build`
  or `in this run` (`internal/mode` `unavailable`); a menu row's reason and its
  command's refusal are the same sentence. An error shown starts with a capital.
- A setting the player changes is saved by one rule on every host
  (`paths.SettingsFor`, `paths.SettingsStore`).

## Docs

- A todo item states what is owed and the smallest thing that would close it, in
  a few lines. It carries no account of what was built and no measurement beyond
  the one figure that shows the gap. What was built is documented in its own doc;
  an approach that was measured and not built gets one line there.

## Commits and PRs

- A commit message is its subject alone, at most 72 characters, the area in
  lowercase and what changed (`camera: one edge for keys, mouse and touch`): no
  body, no trailer. A PR's title is a subject too.

## Gates

`go build ./...`, `gofmt -l` on changed files, and `go test` on the packages the
change touches. Run `go generate ./internal/manifest` (`make generate`), which
also writes the event registry, only when an event or manifest definition changed.
- A change to code behind a build constraint also builds that target:
  `GOOS=js GOARCH=wasm go build ./...` for `js/wasm`, `go build -tags vif_headless
  ./...` for the headless profile.
- Do not run the full `go test ./...`, `go vet ./...` or `script/test.sh all`
  sweeps; they cost more time than they catch. The user runs them.
- A change to pacing, the lead, the compared surface or a shared system's state
  runs the divergence harness over its four shapes before and after (netcode
  design §3.5) and reads the late counts, which are robust, over pages repaired,
  which are chaotic.

## Deployment facts

Settled. Do not check, flag, or ask about any of these again.
- The node is Arch Linux running K3s, at the release the deployment procedure pins.
  Every Kubernetes feature this repo uses, restartable init containers included, is
  available. Never add, suggest or ask for a version check.
- The browser route's WebSocket is `pkg/websocket`, terminated in the router and
  spliced to the pod's game port. There is no WebSocket sidecar or bridge image.
- The site is `https://lixen.com`. The router's settings are
  `deploy/guest/vif-router.env`; the node's copy is never edited by hand.
- A deploy is `git pull && ./deploy/update.sh` on the node (`--diff` previews).
  Route every node change through it and its helpers, not through new manual steps.
- Host, node networking and the site's nginx are configured outside this public
  repository. Do not propose or document their configuration. When a task depends
  on them, ask the user for the specific output or content instead of guessing. The
  site's nginx takes PROXY protocol throughout, so a client address there is
  `$proxy_protocol_addr`.
- The repository describes the architecture, never a machine: docs and commands
  use placeholders for addresses, node names and credentials; only the public
  site's URL is named.
