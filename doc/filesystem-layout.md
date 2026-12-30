# External Filesystem Layout

vif treats external files as user-owned overrides of an executable that
remains self-contained. Native builds discover one categorized configuration
tree and write runtime output to the platform user-state tree. Browser builds
skip host discovery and use embedded assets.

## 1. Two payloads in the repository

| Payload | Location | Reaches the user as |
|---|---|---|
| External | `wad/` | Files installed into a configuration root |
| Embedded | `internal/asset/` | Bytes compiled into the binary |

`wad/` mirrors the installed tree exactly, so installing it is a copy and
`vif -config-dir wad` plays the repository checkout without installing
anything. The embedded keymaps, the generic bot graph and `vif.toml` have no
`wad/` copy: they are installed from `internal/asset/input/`,
`internal/asset/bot/` and `internal/asset/vif.toml`, so the file the binary
falls back to and the file a user edits are one source. A scenario's own bots
are files of the scenario, as `cave`'s in `wad/scenario/base/cave/bot/`.

```text
wad/                            internal/asset/
├── scenario/                    ├── scenario/  fallback scenario
│   └── base/   the shipped      ├── content/   fallback corpus
│               scenarios        ├── input/     built-in and vim keymaps
├── content/    typing corpus    ├── bot/       the generic bot graph
└── image/      .aimg assets     ├── vif.toml   default settings
                                 ├── version.txt source-archive stamp
                                 └── splash_font.go
```

The `fighter` campaign lives only in `internal/asset/scenario/`. Native, headless,
and browser builds embed that same tree; `-s fighter` falls back to it when no
external override exists. To author a variant, copy that directory into a
configuration root's `scenario/` under a name of its own. A scenario named `fighter`
in any root takes precedence.

## 2. Installed configuration tree

The user root is Go's `os.UserConfigDir` plus `vif`:
`~/.config/vif` on Linux and FreeBSD (`$XDG_CONFIG_HOME/vif` when that is set),
`%AppData%\vif` on Windows, `~/Library/Application Support/vif` on macOS.
`make install-config` writes that same root. `make install` writes the system
root `$(SYSCONFDIR)/vif`: `/usr/local/etc/vif` for a source install, `/etc/vif`
for a distribution package. System roots exist on Linux, the BSDs and the other
Unix-like targets `internal/paths` lists, not on macOS or Windows.

```text
vif/
├── vif.toml     settings: flag defaults (§3)
├── scenario/    scenarios, each rooted at scenario.toml, in groups
│   ├── base/    the shipped ones; cave/behavior/ holds its programs, cave/bot/ its bots
│   ├── downloads/  what sessions' hosts sent, when the player saves it
│   ├── fighter/ optional default override
│   └── test/puzzle/tic-tac-toe/  a player's own, filed as they like
├── input/       keymap.toml, and keymaps -k names: vim.toml
├── audio/       music.toml, sounds.toml (optional overrides)
│   └── bank/    the bank as installed: sfx.toml, music.toml
├── content/     .txt and .toml typing corpus
├── image/       .aimg assets: walls and visions
└── bot/         a player's bot graphs, one <name>.toml each, and in the user root
                 what a learning one keeps, <graph>.<scenario>.<network>.json
```

A directory under `scenario/` holding `scenario.toml` is a scenario, and what lies
below it is its own: its region, macro and behavior program files sit beside the
entry or below it, as the shipped `cave` keeps its raiders' programs in
`behavior/` ([FSM reference](fsm-reference.md#behavior-programs)) and the bots made
for it in `bot/` ([Bots](bots.md#writing-a-graph)). Any other
directory is a group of scenarios and groups, to any depth, so a player can file
their own as `test/puzzle/tic-tac-toe/`. A name beginning with a dot is passed
over, and a link counts as a scenario but is not read as a group. A scenario is
selected by name (`-s td`), by its path below `scenario/` or by an explicit path
(§3); an optional one named `fighter` is the automatically discovered scenario.

`downloads/` (`[paths] downloads`) holds a scenario a session's host sent when
`[session] save_downloads` asks for it, named for it and its digest
(`td-3f2a9c1b0e7d`): no name a host sends climbs out, hides, or takes one a
player's own could have. A later join reads it there by digest instead of
downloading it again, and `-s` and the menu play it by that name; a copy the
player edits answers no join and is never written over. Saving is off by default,
since the host, not the player, chose what it holds, and a run that cannot write
there plays on and says why on its status line. `make install-config` creates the
directory empty and `purge` (§4) leaves it.
`audio/bank/` holds the bank an install copied, which a run reads over the
binary's by name ([Audio §3](audio.md#3-the-bank-and-authored-music-and-sound-overrides)) and stapes
(formerly soundlab), the audio authoring tool, reads from the user root as its
bank. Beside it `audio/` is empty until a user or stapes writes an override:
stapes reads and writes the user root's `audio/` documents and keeps its own files
in a root of its own ([Audio §4](audio.md#4-stapes)).
`image/` is the discovery category for `.aimg` and `.aimgz` assets named by a
`WallPatternSpawnRequest` or a `VisionRequest`, as `magic`'s in `image/magic/`.

## 3. Resolution policy

An individual resource flag (`-s`, `-f`, `-k`, `-config-music`, or
`-config-sounds`) is strict and always wins. `-s` first accepts a web link
(`http://`, `https://`) to a scenario directory or its entry, read file by file
from there once a run and named for the directory, then an existing
`scenario.toml` path or scenario directory; a name such as `td` then resolves
through the roots below to the shallowest directory of that name under
`scenario/`, the first in path order among equals, and a path below `scenario/`,
such as `test/td`, to that one alone. Without an override, every resource walks
the same roots in order:

1. `-config-dir <root>`;
2. the user configuration root;
3. the `wad/` beside the `bin/` the binary sits in: a checkout's, so
   `bin/vif -s td` plays the repository uninstalled, and a package's that unpacks
   as `bin/` and `wad/` in one folder, as the Steam depots and the Windows zip do
   ([Packaging §9](packaging.md#9-steam));
4. the system roots `/usr/local/etc/vif` then `/etc/vif`; `VIF_SYSTEM_ROOTS`
   names others in their place, separated as `PATH` is, and set empty names none.

The first root holding the categorized path wins, so an older user layout still
overrides a newer system installation, a copy in the user root shadows the
checkout's, and the checkout's shadows a system install; `-config-dir wad` puts
the checkout first. A resource absent from every root uses the embedded fallback.
A relative `XDG_CONFIG_HOME` is passed over for `$HOME/.config/vif`; it, a relative
`VIF_SYSTEM_ROOTS` entry (each once), a root that cannot be examined and a `[paths]`
`~/` value with no home are each said once: the start's status line opens `Passed
over: ...`, and `-check` prints `passed over: ...` before its `settings` line. A
scenario or keymap name `vif.toml` gives, or the scenario's a joined session gives, is
looked up in the roots, then embedded, never in the working directory, and a session's
that is a path or a link nowhere; a flag's (`-s`, `-k`) is a file there first, and so
is a restart's (`:n td`), unless `vif.toml` named the same.

| Resource | Path in each root | Final fallback |
|---|---|---|
| Scenario | `scenario/**/fighter/scenario.toml`, as `-s fighter` finds it | embedded scenario |
| Keymap | `input/keymap.toml`, or `input/<name>.toml` for a name `-k` gives | the built-in keymap alone, or the embedded keymap of that name over it |
| Bank | `audio/bank/sfx.toml`, `music.toml`, each alone | the embedded document, which one found is read over by name |
| Music | `audio/music.toml` | the bank's patterns |
| Sounds | `audio/sounds.toml` | the bank's sounds and the instruments |
| Content | `content/` | embedded tutorial corpus |
| Wall or vision image | `image/<name>.aimg`, or `.aimgz` | none; failure is reported in the game status, a vision's once a game |
| Bot graph | `bot/<name>.toml`, or the path `-bot` names | the run's scenario's bot of that name, then the embedded `default` ([Bots](bots.md#writing-a-graph)) |

An explicit scenario directory means one whose entry is directly at
`<directory>/scenario.toml`. A named scenario is searched root by root, each
root's whole tree before the next, so a user root's `test/td` shadows a system
root's `td`; the menu's list names a scenario its name does not reach by its path
instead, and one a higher root holds at the same path not at all. An explicit content file pins delivery to that file. For a wall
or a vision image, the event's path is a logical name below each root's `image/`
directory, opened only as a regular file there; it may include nested directories but not
`..`, and a host path, absolute or relative, is never opened, since the scenario
naming it may have come from a peer. Missing explicit paths or names other than
the built-in `fighter` are errors; absent discovered overrides are normal.

`-d` bypasses scenario and content discovery only, and refuses `-s` and `-f`.
Keymap, audio and bot-graph overrides remain local participant preferences and
retain their ordinary resolution.

A joiner that does not resolve the session's scenario to the same digest, from its
roots or its downloads, is served the coordinator's during the join and holds it in
memory, writing it nowhere but its downloads, and there only when asked
([Services §7.2](services-and-networking.md#72-join-identity-and-who-decides-it)).

A fleet node carries a partial root. `/var/db/vif/wad` holds `scenario/` and
`image/` and nothing else, mounted read-only at `/wad` in every session pod, so a
session resolves its scenario and wall images from the node and everything else
from the binary.
Content is not a category there: a dedicated host spawns no glyphs, each guest
reads its own corpus, and a guest without the session's scenario is served it at
the join.

`vif.toml` at the top of a root holds what a flag would otherwise say on every run:
`[paths]` names another root (`root`, read as `-config-dir` is), the log,
journal and music directories, the scenario, content and keymap `-s`, `-f` and `-k`
take, and the downloads (`downloads`, default the user root's
`scenario/downloads`); `[session]` what a run keeps of its sessions past the
process, its places (§5) and with `save_downloads` the scenarios hosts send;
`[audio] buffer_ms` sets the mixer period; `[presentation] window` is `"auto"`, the
build's own (a `vif_gui` build's window), `"window"`, the desktop window as `-g`
opens it, or `"terminal"`, as `-cli` keeps it, and `maximized` or `fullscreen` the
state it opens in, `cell` is the zoom it, Android and a browser open at, and
`tmux_frame_cap` (true) draws the terminal at most 24 frames a second inside tmux
or screen ([Rendering §1](rendering.md#1-frame-pipeline)); `[play]` is
how a run starts and what the configuration menu changes in it: the audio channels
(`sfx`, `music`), their volumes (`sfx_volume`, `music_volume`), weapon and special
auto-fire (`auto_weapon`, `auto_special`), mouse input, pointer
following, the telemetry HUD, relaying for others, taking over as host
(`takeover`), announcing its games on the
local network (`lan`), what the spectators of a game it hosts are shown
(`spectate_domain`), each game started or restarted
waiting for its player's press, the most frames drawn a second (`max_fps`), and
whether the menu or the command line pauses a game that can pause (`pause_menu`,
`pause_command`), the dimming of glyphs' backgrounds and of the game paused or
under a window (`occlusion_dim`, `dim_pause`, `dim_menu`), how near the view's
sides the cursor comes before the view follows it (`camera_edge`), and the
binaural beat under the music (`binaural`,
`binaural_preset`, `binaural_volume`, `binaural_pitch`, `binaural_slowest`,
`binaural_fastest`). It is found like any resource, from `-config-dir` down to the
system roots; the first file wins whole, a key it omits keeps the embedded
default, and the `vif.toml` inside its own `root` is not read. Every key is a default: a flag given on the command line wins, and `-d`
still takes the embedded scenario and content. A relative path is relative to the
file (a scenario name, or a path below `scenario/` such as `base/td`, and a keymap
name such as `vim` stay names the roots resolve, as `-s` and `-k` take them; `./`
makes one a path), `~/` is the home directory. A value holding a control character
is reset to its default with a note naming the key (`in vif.toml write \ as \\ or
/`): a Windows path takes `\\` or `/`, and single quotes refuse the file. A byte
order mark that opens it is read past, and a write leaves it out and ends every
line LF. Music and sound overrides stay out of it, because a run that creates no
audio refuses them and a default must not break `-serve`.

Every run, on every host, reads `vif.toml` as this build brings it up to date
(`paths.LoadSettings`: config's `LoadUpgraded`, the shipped file its template and
`Settings.Check` its rule). A key this build does not take, or whose value it
refuses (a `buffer_ms` the mixer cannot run at among them), goes with the comments
that are its own (a comment group belongs to the side fewer blank lines part it
from, below on a tie), so a build older than the file drops the newer keys and a
refused value starts at its default, its note naming the key and why
(`reset to the default: play.max_fps: ...`; a value of another TOML type by what
its key takes, `hud = "true"` as `play.hud: takes true or false`). A pair refused only together
(`binaural_slowest` above `binaural_fastest`) starts both at their defaults with one
note; it is judged on the file's own values, so a pair the menu saved stays. Each key the shipped file sets that it lacks
then comes with its own comments after the key the shipped file puts before it, a
table it lacks where the shipped file heads it (toml `Document.Fill`). Every other
line, comment and value stays, one equal to its default included, so a default a
later build changes reaches only a file that lacks the key: a default every player
must get takes a new key name, dropping the old. A table written inline
(`play = { mouse = false }`) is edited where it stands: a key dropped goes from
it, the rest of its line as written, and a key it lacks joins it, without the
shipped file's comments, which a line has no room for. A file that does not
parse stops the start (`Settings <file>: failed to parse TOML: ...`), as does one
that is no regular file, a link to `/dev/null` or a pipe among them (`must be a
regular file`), and one past what config's edit budget lets an upgrade edit.
Starting, vif writes the result back to the player's own file (below), once, and
names the changes on its status line, a watched replay's, script's or bot's too, or
on standard output for a run that draws nothing (a headless bot or replay,
`-script` without `-watch`, `-serve`), counting the added keys past five
(`parameter.UpgradeNamed`). A file not the player's own is named once, as read
(`Settings <file> read up to date: ...`), and left as it is. It writes once it has taken the command line: a run its
flags refuse writes nothing, and one that fails after writing names the changes on
standard error beside its error. `-check` names them, writes
nothing, and says of the file it read whether a run writes it back, or reads it up
to date as another's or as one a write refuses (below). The keymap is brought up to
date the same way ([Input §10](input-and-modes.md#10-keymap-override-files)).

So a key added to the shipped `vif.toml` or keymap reaches a player's copy only with
the comment lines directly above it: a new key takes a comment of its own, since a
mention in the block above its table never reaches a copy that has the table. A
renamed key or section is a drop and an add, and the player's value starts at the
default. An upgrade is compared by what it reads or binds, never by the embedded
file's text: `Document.Fill` puts a key it adds above the comments that close its
table, and copies the comments above a table's header but not those that open the
file.

One rule holds on every host: a flag sets its value for its run alone, `vif.toml`
holds the value every run starts from, and the menu writes back what the player
changes. A run writes each `[play]` value, and the zoom as `[presentation] cell`,
back as the player changes it, through a menu row or the command behind it, so the
next starts the same: into the `vif.toml` it read when that is the player's own, in
the user root or the `-config-dir` root, else into the user root's, created at the
first change as a copy of the one it read, brought up to date with its relative
paths made absolute, which every later run reads in its place. A file in
the `wad/` beside the binary's `bin/` or in a system root is never written, whatever names it,
and only an install brings a system root's up to date (§4). A run whose file is
not its own yet lies in the user root or the `-config-dir` (a link into a system
root, or a `-config-dir` that is the checkout's `wad/` or a system root), and a
run with no user root, writes no change anywhere, since the next run reads the
same file again over any copy: its start says so once (`Settings changes last this
run: a run never writes <file>`, or `this run has no user root`). `-no-config`
reads no `vif.toml` and no `input/keymap.toml` from any root: the embedded
settings and the built-in keys stand, a flag over them, and no setting is saved,
the start saying nothing of it; `-k` still names a keymap, read and never written
back, and a page takes the flag as `?arg=-no-config`, keeping nothing in the
site's storage for that run. A write replaces the file whole by rename (config's
`FileStore`), through a link to the file it names, keeping its mode, its owner and,
as far as the writer may, its group; a new file is made 0644 in directories made
0755. A run holds the file's lock across each write where the host locks files
(Linux, macOS, the BSDs). One no one may write, a link to nothing, or anything but
a regular file is refused, and the status line names the file (`Settings not
saved: <file>: the file is read-only`). A rename
leaves a hard link's other names on the old file
([TODO](todo.md#write-a-hard-linked-settings-file-in-place)). Only what the player sets in the run is written,
so one a flag set (`-mute`'s channels, `-nw`'s wait) stays out unless the player
then sets it, and a HUD pin's or `:new!`'s return of the HUD, the free mouse and
auto-fire changes the run alone; a command or row setting one of those after them
writes it, even to the value it holds. One save goroutine writes off the frame
loop: a store another writer holds is waited out, and a file replaced as it was
written is read and written again (config's `Update`); a failure is said once,
naming the line of a value the file was given meanwhile that this build refuses
(`play.max_fps, line 12: ...`), what it held written with the next change or at the
run's end. A quit, a signal, a restart or the player
leaving (Android hidden) sets the last change, written within the lock wait (1 s),
a restart's failure said on the next run's status line. A replay's viewer keeps its
settings as a player does, its `[play]` changes and zoom written back, and `-k`,
`-config-sounds` and `-config-music` apply to the replay; `-replay -headless` reads
none of them. No flag saves the others: a flag is what an alias, a script or a
link repeats, and writing it back would let the last command line decide every
later run. A browser keeps them in the site's storage
([Multi-platform §7](multi-platform.md#7-external-maps-and-assets)).

Which file is the player's own is one answer on every host (`paths.OwnRoot`,
`paths.Shared`, and `paths.SettingsFor` for where a change goes),
and every host copies `vif.toml` into its run with `app.ApplySettings`, whose
`Options.ApplySettings` marks a root or keymap another's `vif.toml` names foreign:
a host never decides it alone. `Config.Validate` holds a run built in code to the
file's rule (`Settings.Check` over its `[play]`, a zero one being the embedded, and
its audio buffer).

## 4. Installation

```bash
make release install                                 # build, then /usr/local, else ~/.local and the user root
make install-config                                  # the user root only
make install-config VIF_CONFIG_DIR=/path/to/stage    # into a staging root
make install DESTDIR=/pkg PREFIX=/usr                # distribution package, root /etc/vif
make uninstall                                       # what install put under PREFIX
make install-config purge                            # either install, its root purged first
```

Both copy `wad/`, the bot graphs, the audio bank, the keymaps and `vif.toml`. A reinstall replaces
every shipped file, `input/vim.toml` among them, and keeps files a player added.
`input/keymap.toml` and `vif.toml` are the player's settings: one already there is
brought up to this build's as a run brings it and written as §3 writes
(`tool/vif-settings`), and the install names the changes. Without Go on `PATH` it keeps the file as it is, which a run reads
brought up to date and writes back only when it is the player's own (§3); one that
does not parse, or is no regular file, it keeps for the player to fix, as a run
refuses it too, and one no one may write it leaves as a run does.

An install removes nothing, so a file a later build renames or stops shipping
stays where an earlier install put it, and no install looks for one. The goal
`purge` is for that: beside either install, in either order, the install first
removes from its root, naming each as it goes:

- `content/`, `image/` and `scenario/base/`, whole: what was shipped, with any
  file a player put among it;
- `bot/`, whole: the shipped `default`, and in the user root a player's own
  graphs and every population their bots learned
  ([Bots](bots.md#the-population-file)), to copy out first;
- `audio/bank/`, whole: the bank as shipped, with any edit a player made to it;
- `input/keymap.toml` and `vif.toml`: the player's bindings and settings, which
  the install then writes as shipped.

It keeps the rest of `audio/`, a player's other keymaps, their own scenarios,
`scenario/downloads/` and anything else in the root.

`install` adds the binary, licenses, manual, desktop entry
and icons, completion and documentation under `PREFIX` with the wad at
`$(SYSCONFDIR)/vif`. A user who cannot write `/usr/local/bin` gets, unstaged,
`PREFIX=~/.local` and the user root as the defaults; `sudo make install` installs
system-wide, and `make help` prints the values in effect. `install` writes nothing
until it can write all of `PREFIX` and the root, and leaves the mode of existing
directories alone. `uninstall` keeps the root, which in a user install holds the
player's settings. See [Packaging](packaging.md).

## 5. Logs, journals, and runtime output

Linux, the BSDs and the other Unix-like targets use `$XDG_STATE_HOME` when it is
an absolute path, else `~/.local/state`, for every install, and keep the streams
separate:

| Output | Default | Override |
|---|---|---|
| Session logs, snapshots, recorder files, runtime stderr capture, profiles and traces | `$XDG_STATE_HOME/vif/log/` | `-l=DIR`, `paths.log` |
| Replay journals | `$XDG_STATE_HOME/vif/journal/` | `-j=DIR`, `paths.journal` |
| Music recordings | `$XDG_STATE_HOME/vif/music/` | `-mw=DIR`, `paths.music` |
| The places a run comes back to its sessions with, the key each is held under, a file each for the user alone (mode 0600), locked by the process holding it; one others may use, as any file is where the file system keeps no modes, a link in its place and one past 64 KiB hold none | `$XDG_STATE_HOME/vif/places/` | `[session] resume_after_restart = false` keeps none. A place file left empty or broken reads as no place and is removed. A `places.json` beside it is an older build's, every key in one file: a run removes it with its start's one write, once its invocation is validated (`SettingsStore.Upgrade`), whatever the setting; `-check`, a query and a refused invocation leave it |
| The doors of the routed games a run hosts, each game's name at its router and the token that resumes it, a file each for the user alone (mode 0600), locked by the process holding it and held to what a place's file is, one refused logged with the file and the reason (`routed game's door not kept`) | `$XDG_STATE_HOME/vif/doors/` | `[session] resume_after_restart = false` keeps none; a game its host ends leaves none |
| The sign-ins a run holds, one a site, for the user alone (mode 0600 in a directory made 0700; refused when others than its owner may read or write it, `Sign-ins not read: <file>: <reason>` at the game's first start) | `$XDG_STATE_HOME/vif/signins.json` | `:logout <site>` forgets one |

On macOS and Windows the platform user-cache directory is the base. On macOS, whose
cache the system clears, places, doors and sign-ins are kept beside the settings in
the user root instead, nothing carried over from an earlier build's cache (sign in
again). A relative `HOME` or `XDG_STATE_HOME` is no base. Only when no user
location can be resolved does a stream fall back to `./vif/<stream>/` in the
working directory; places, doors and sign-ins then last the run, nothing kept or
removed where it started, and `:login` says so (`... for this run alone: no home
directory to keep it in`). `/var/log` is never assumed.

Bare `-l`, `-j` and `-mw` enable their streams at the defaults. Because they are
Go boolean-style flags, a directory must use the equals form.

## 6. Package ownership and WASM

`internal/paths` owns platform directory discovery, names and `vif.toml`. `internal/resource`
owns composition-time resource selection. Loaders in `internal/fsm`,
`internal/input`, `internal/content`, and `internal/service` receive
already-resolved files or filesystem capabilities; they do not invent search
orders. Runtime categorized opens cross the generic `FileService` capability
contributed to the world, which serves regular files under a category in the
roots and nothing else; systems do not open host paths directly.

`internal/asset` owns every embedded group of this module and is its only
package with an `embed` directive for shipped data, the audio bank among them.
The instruments it plays are the audio module's `bank` package, whose root
package carries no specs or patterns of its own: in an audio-capable build the
audio service parses the bank (`asset.AudioBank`) and the instruments
(`bank.Sounds`) and hands them to the engine as `AudioConfig.BaseSounds`,
`BaseVoices` and `BasePatterns`. Audio-free builds omit those loaders, the bank
and the audio engine. The cell font a graphical host draws with is
the terminal module's `atlas`
([Content §7](content-assets-and-tools.md#7-embedded-assets)).

A `js/wasm` build performs no host-directory discovery, so it remains playable
from the embedded scenario, content, and keymap, and as a guest it is served the
session's scenario like any joiner. Page launch arguments do not make external URLs
into files; downloadable `wad/` content needs an HTTP-backed resource provider. See
[Build profiles and platform boundaries](multi-platform.md).
