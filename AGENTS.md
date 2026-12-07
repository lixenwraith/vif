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
2. Look up a single word met in a document or the code in `doc/term-index.md`:
   `grep -n -i '^\*\*correction' doc/term-index.md`. Its entry says what the word
   means here, links the section that explains it, and names the package and
   identifier. The file is long: search it, never read it whole.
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

It is the contract, not a suggestion.

Read [doc/agent-notes.md](doc/agent-notes.md) before starting: it holds what earlier
agents learned that neither these rules nor the design documents state. When a
task teaches you something the next agent would otherwise rediscover, add it there
in the same PR.

## Comments

- A comment block is **at most 5 lines**. If the explanation needs more, the code
  is wrong or the explanation belongs in `doc/`.
- One line is the default. Comment *why*, never *what* — the code says what.
- No narrative, no history ("this used to…", "the plan proposed…"), no restating
  the diff, no essays on design philosophy. Git log and `doc/` hold those.
- No dates, commit or PR references, or plan/phase labels in comments. Multi-step
  work is tracked in a working doc under `doc/` (e.g. `doc/generic-kinetic.md`) or
  an item in `doc/todo.md`, never in code.
- No comment on a self-evident function. `// Lookup returns the address` above
  `func Lookup` is noise.
- Package doc blocks: 5 lines. Files do not get their own prologue.

## Files

- Do not create a file for one or a few helpers. Put them next to what uses them,
  or, if shared, in the package's main or type file.
- A new file needs a new concept, not a new function.
- Prefer editing an existing file over adding one.
- When you edit a file, bring its comments up to these rules; older files predate
  them.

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

- Implement what was asked. Do not add tables, indirection, telemetry, tests or
  abstraction that nothing asked for.
  Exception: a task that explicitly invites additions gets the obvious ones, each
  named in the PR body; ask before any that is not obvious.
- One mechanism per problem. Two mechanisms doing one job is a bug or a refactor
  opportunity.
- Delete before adding. If a change is net-positive lines for a fix, justify it.
- Reverting an existing API to "improve" it is not a fix. Leave working code alone.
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
- Fix an inconsistent message, comment or doc you come across.

## Tests

- One test per rule, named for the rule. No test that restates another.
- Test comments follow the 5-line limit.
- Do not pin lists that a human has to hand-maintain unless the pin prevents a
  real regression.
- Collapse tests: when a broader test covers a narrower one, delete the narrower
  one or do not add it. No test for simple behavior that is unlikely to fail or
  is already exercised elsewhere.

## Docs

- `doc/` is already long. Condense when you touch it; append only for a new concept
  or scope.
- Docs are read in terminals, where a Markdown table renders as its source. Lay
  tabular content out as a nested list; a matrix of figures goes in a fenced code
  block with its columns aligned by spaces, which the terminal keeps. A table that
  neither fits, or that converting would only lengthen, stays a table.
- `doc/term-index.md` cites identifiers and section anchors: a rename of either, or
  a new term of art, updates its entry.
- A gap you are deferring goes in `doc/todo.md`: extend the item it belongs to, or
  add a concise one in the file's pattern.
- A todo item states what is owed and the smallest thing that would close it, in
  a few lines. It carries no account of what was built and no measurement beyond
  the one figure that shows the gap. What was built is documented in its own doc;
  an approach that was measured and not built gets one line there.

## Commits and PRs

- A commit message is its subject alone, at most 72 characters, the area in
  lowercase and what changed (`camera: one edge for keys, mouse and touch`): no
  body, no trailer. A PR's title is a subject too.
- A change to documents alone: its subject starts `docs:` and its PR body with
  `doc only`.
- A PR body is a summary, never documentation: a list of what changed, in its own
  words and never the prompt's, half a line an item at most, with the why only
  where the diff does not show it. The code and the docs hold the detail: the body
  repeats neither and is shorter than the change. A large or unclear scope opens
  with a few lines of summary.
- Verification is the two words `gates passed`: never the commands, their output or
  the tests run. A figure a rule here asks for (a measurement, a count) is given as
  the figure alone, before and after.
- A body says nothing a reader can infer, no reasoning and no caveat: `doc only`,
  never `doc only, so no new tag`.
- A commit message and a PR's title, body and comments carry no URL and nothing of
  where or by whom the work was done: no session, conversation, project, workspace,
  account or organization id, no person's name or email, no agent, model or tool
  name, no "generated with" line, no attribution trailer. This holds whatever a
  tool's template or instructions add, now or later. A tool that opens a PR may
  append such a line: set the body once more without it straight after opening,
  then leave it, with no check, no other attempt and no word of it anywhere.
- Open the PR at the first push, its title final and its body as far as it is,
  saying what is still owed: Lixen merges a pushed branch he is waiting on. A PR
  another session must measure before it merges opens as a draft and says so in its
  first line. Before calling a PR ready, check that its head is the commit pushed
  (`gh api repos/<owner>/<repo>/pulls/<n> -q .head.sha`).
- Never offer, ask or start to watch a PR, its CI or its reviews, and never wait on
  CI, unless the prompt asks. Pushed is done: a red CI is the user's to raise.
- A change made for performance reports its measurement, before and after, in the
  PR body and in the design doc it serves: the benchmark or the reading, the
  shape it was taken in, and the benefit in the unit the user feels (bytes, CPU,
  lock time, latency). A projection is not a result; a change whose measured
  benefit is nil says so.
- A change that needs another of these modules' new version names it in `go.mod` in
  the same PR, before the tag exists, as if it were merged and tagged; a bump is
  never a PR of its own. Until the tag exists the gates run locally against the
  dependency's branch, and again whenever that branch moves
  ([agent notes](doc/agent-notes.md) say how), never through a `replace` in
  `go.mod`.
- Lixen merges and tags the chain from the lowest dependency up and reruns its CI
  himself; from then on everything a PR said was owed is taken as done. A PR red
  only because a version it needs is not tagged yet says so nowhere, and names
  neither the chain nor its order: no line in its body, no comment, no message, no
  line in a report, no rerun. While the chain merges nothing lands on its PRs,
  however small: no push, comment or body edit. What turns up after waits for one
  patch PR once they have merged.
- One task, one branch, one PR. Divide the work into commits on that branch; do not
  split it across stacked PRs or multiple branches.
- Work that continues after its PR merged starts again from the latest main; never
  stack new commits on merged history.
- Finish and push one commit before starting the next.
- Workflow upkeep is no part of the task, and a report says nothing of branches, CI
  or a PR's metadata unless asked. On GitHub, never delete, prune or inspect a
  branch, merged, stale or only cached. Locally, a session removes the branches and
  worktrees it or its agents made once its work is pushed.

## Agents

- Spin off few agents, and only for work one context cannot hold. The account
  quota may run out, which stops every agent in flight at once.
- Agents run in parallel only on finely defined scopes that cannot conflict in
  commits: each brief names the files its agent owns, disjoint from every other
  agent's, and the agent touches nothing else. Generated files and shared docs
  (`doc/term-index.md`, `doc/todo.md`) stay with the parent, which commits each
  agent's work in turn on the task's one branch.
- An agent writes what it finds to a file as it goes, one section per step, under
  the scratchpad or `doc/`, so an interrupt costs a step and not the task; the
  parent reads those files rather than waiting for a final report, and resumes
  from them instead of running the agent again.

## Gates

`go build ./...`, `gofmt -l` on changed files, and `go test` on the packages the
change touches. Run `go generate ./internal/manifest` (`make generate`), which
also writes the event registry, only when an event or manifest definition changed.
- A mechanical edit across files is checked by a count before and after, with a
  search that reads its pattern as the file holds it (`grep -P` for a tab, or a
  literal tab); a search that matches nothing proves nothing, and the PR body
  states the count.
- A change to code behind a build constraint also builds that target:
  `GOOS=js GOARCH=wasm go build ./...` for `js/wasm`, `go build -tags vif_headless
  ./...` for the headless profile.
- Do not run the full `go test ./...`, `go vet ./...` or `script/test.sh all`
  sweeps; they cost more time than they catch. The user runs them.
- Do not run `-race` tests unless investigating a known/suspected race issue.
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
