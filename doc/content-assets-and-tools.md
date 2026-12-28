# Content, Assets, and Authoring Tools

vif loads typeable content once at startup, embeds a playable fallback,
and converts authored terminal-image assets into ordinary wall entities. This
document distinguishes the text corpus, embedded assets, visual patterns, and
the supported authoring tools.

## 1. Content service lifecycle

```mermaid
flowchart TD
    Resolve["resolve directory or pinned file"] --> Load["scan and validate root files"]
    Load --> Corpus["immutable in-memory Corpus"]
    Corpus --> Cursor["mutex-protected block cursor"]
    Cursor --> Glyph["GlyphSystem requests next block"]
```

`ContentService.Init` reads and parses the entire source. No content disk I/O
occurs after startup. The immutable corpus is safe to inspect concurrently;
only the sequential/random cursor needs a mutex. `Start` and `Stop` have no
runtime work.

The service publishes source, file, block, line, rejection, current-file, and
served-block telemetry. `:content` presents a compact view during a run.

## 2. Content resolution

Source resolution is:

0. the scenario's own corpus, the files its entry's `[content] files` names,
   carried in its container under its digest, so every participant types the same
   ([FSM reference](fsm-reference.md#root-config-scenariotoml));
1. `-f <path>`, or `[paths] content` in `vif.toml`: an explicit directory, or a
   single file pinned within its parent directory;
2. `content/` under `-config-dir`;
3. the same under the user root, the checkout's `wad/` beside a `bin/` binary,
   then each system root;
4. embedded tutorial content.

`make install-config` copies `wad/content` into the categorized user directory.
The complete common precedence is documented in
[External filesystem layout](filesystem-layout.md).

`-d` skips discovery and forces the embedded scenario and corpus. It is mutually
exclusive with `-s` and `-f`.

An explicit path that cannot yield usable content is fatal. A discovered
directory that cannot be read or produces an empty corpus falls back to the
embedded corpus. This difference prevents a mistyped explicit source from being
silently ignored while keeping default startup resilient.

Only eligible files immediately at the directory root are loaded. Subfolders,
hidden names, and unrelated extensions are skipped.

**Resolution above is per instance, and a session does not change it.** Glyphs are
[player domain](domain-design.md#1-domains-and-identity), so each participant
spawns them from the corpus its own command line resolved — external when a root
holds one, embedded otherwise, and embedded outright under `-d`. Nothing is
reconciled: the join compares the seed, session and scenario digest and not the
corpus, and no corpus travels between peers.

Two consequences. A guest needs no corpus from anyone, and two players reading
different text are still in the same session. And a dedicated host serves none: the
fleet's node volume carries `scenario/` and `image/` only, because what a pod would
do with a corpus is nothing.

A replay is the opposite and does compare it. `Scribe.AnchorIdentity` adds the corpus
fields `Scribe.SessionAnchorFields` leaves out, because replaying recorded input only
reproduces the run if the blocks it typed are the same ones.

## 3. Corpus model and limits

```go
type Corpus struct {
    Sources  []Source
    Rejected []Rejection
    Bytes    int64
}
```

Every accepted source contains at least one `core.CodeBlock`. A rejected eligible
file keeps its name and reason, which `-check` lists and `content.rejected`
counts, instead of aborting the whole corpus. Only failure to read the directory
itself is a hard loader error.

The default ingest policy is:

| Limit | Value |
|---|---|
| Accepted extensions | `.txt`, `.toml` |
| Encoding | Valid UTF-8 input |
| Stored character set | Printable ASCII `0x20` through `0x7e` |
| Maximum stored line | 256 runes |
| Maximum file size | 4 MiB |
| Corpus byte budget | 32 MiB |
| Maximum accepted files | 256 |
| Plain-text block size | 2–5 lines |
| Plain-text line minimum | 5 characters |
| Plain-text indent split | 2 columns at brace depth zero |
| Tab width for leading-indent measurement | 4 columns |

Printable ASCII is intentional: content must be typeable by the supported
input/keymap path. Non-ASCII/control characters are removed from lines even
though the file itself must be valid UTF-8.

## 4. Plain-text parsing

Plain `.txt` files are converted with source-code-oriented heuristics:

1. split into physical lines and remove carriage returns;
2. strip ANSI CSI/OSC escape sequences and control/non-ASCII runes;
3. measure leading spaces/tabs for structural splitting, then omit that leading
   indentation from the stored text;
4. collapse an interior tab to one space;
5. drop blank lines, lines beginning `//`, `#`, or `/*`, and lines under five
   characters, such as a lone `}`, whose braces still count toward depth;
6. collect consecutive usable lines into blocks.

A block closes at five lines, or when at least two lines have accumulated and a
top-level indentation shift of two or more columns occurs. Brace depth is
tracked across the whole file so an indent shift inside `{...}` does not split a
declaration prematurely. A trailing fragment shorter than two lines is
dropped.

The parser is heuristic, not a language parser. Braces in strings/comments may
affect depth, and only full-line comment prefixes are removed. This is acceptable
for varied source-like typing content but should not be used as a code-analysis
API.

## 5. Authored TOML content

TOML is the precise format for tutorials or intentionally grouped text:

```toml
schema = 1

[[blocks]]
id = "movement"
lines = [
  "move with h j k l",
  "type matching glyphs",
]
```

Rules differ from plain text:

- `schema` must be exactly `1`;
- each `[[blocks]]` supplies an optional author-facing `id` and `lines`;
- lines are literal with respect to comment/block grouping—`#` and `//` are not
  discarded;
- safety sanitization still strips ANSI, unsupported runes, trailing spaces and
  empty results, but a line keeps its indentation, a leading tab as four columns,
  which a block laid whole leaves as a gap before the line;
- there is no two-line minimum;
- blocks longer than five usable lines are split into consecutive blocks rather
  than rejected.

The current runtime does not expose the authored block ID on `core.CodeBlock`;
it is parsed as document metadata. A scenario whose `[content] blocks = true`
lays a block whole, its lines on consecutive rows from one column, on rows of its
own, and passes over a block no slot holds; others lay line by line. An authored
block longer than five lines is split, so one written for `blocks` stays within
five.

## 6. Block selection

A new cursor starts at a random accepted source, reads its blocks in authored
order, then hops to a different random source at EOF. With only one source it
cycles that source.

Passing `-f` a single eligible file pins the cursor to that filename and cycles
it forever. The loader still scans the containing directory, but delivery is
restricted to the named accepted source. Pinning fails if the file was rejected
or produced no usable blocks.

Random selection uses a named `vmath` stream derived from the App's root seed.
For the same accepted corpus, seed, config, and request order, source hopping is
therefore reproducible and part of the driven-App/replay contract. A journal
anchor records the resolved source/pin plus accepted file, block, and line
counts so replay rejects a corpus that changed behind the same path. A replay
checkpoint carries the cursor's `CursorState` (source, block and stream position),
so a copy restored from it serves the blocks the original run would have.

## 7. Embedded assets

`internal/asset` is this module's only package that embeds shipped data, and it
embeds everything a build must be able to play without a filesystem, the
instruments and the cell font aside, which the audio module's `bank` package and
the terminal module's `atlas` embed:

- **FSM bundle** (`internal/asset/scenario/*.toml`): fallback campaign and region
  files.
- **Content bundle** (`internal/asset/content/*.toml`): always-available tutorial
  corpus.
- **Keymaps** (`internal/asset/input/*.toml`): `keymap.toml`, the default bindings,
  and those `-k` reads over it by name, as `vim.toml`; also what `make
  install-config` installs.
- **Settings** (`internal/asset/vif.toml`): the defaults a root's `vif.toml`
  overrides; also installed.
- **Bot graphs** (`internal/asset/bot/*.toml`): `default`, the generic graph, bound
  to no scenario; also installed. A scenario's own bots are its files
  (`wad/scenario/base/cave/bot/`).
- **Audio bank** (`internal/asset/audio/bank/*.toml`): `sfx.toml`, the sound
  effects the engine renders, and `music.toml`, the patterns the conductor
  arranges, played on the audio module's instruments (its `bank`: the drum kit
  and the tonal voices); also installed, and linked by no build without audio
  ([Audio §3](audio.md#3-the-bank-and-authored-music-and-sound-overrides)).
- **Version stamp** (`internal/asset/version.txt`): tag and commit `git archive`
  writes for `-version`.
- **Splash faces** (`internal/asset/splash_font.go`): two bitmap faces of 95
  printable ASCII glyphs plus a fallback each, a 12-row bitmap a glyph: the large
  face 12 pixels wide, the small 6; Go source, not embedded.
- **Cell font** (the terminal module's `atlas/hack.bin`, `hack.woff2`): Hack 3.003,
  and DejaVu Sans Mono 2.37 for what it lacks (MIT, Bitstream Vera and Arev
  licenses), as outlines since terminal v0.43.0, which the window, Android and a
  browser's page draw cells with at any size (`atlas.Hack()`), and Hack alone as a
  web font for what a page draws beside them (`atlas.HackWeb()`); linked only by
  the builds with a graphical host, so
  by no `vif_headless` build and no Linux, FreeBSD or Windows `vif_nogui` one.
  `internal/asset`'s test holds every rune the code and the shipped scenarios
  draw to it.

The embedded filesystems are narrowed with `fs.Sub`, so their runtime root is
the category directory rather than `internal/asset/...`. Missing embedded
bundles panic during package initialization because they represent a broken
build artifact, not a recoverable user configuration error.

The audio module's root package holds no specs or patterns: the audio service
parses the bank (`asset.AudioBank`), appends the module's instruments
(`bank.Sounds`) and passes them as `AudioConfig.BaseSounds`, `BaseVoices` and
`BasePatterns`. A root's bank document, then a user `sounds.toml` or `music.toml`,
overrides those by name.

The splash and button renderers draw with the built-in bitmap faces
(`asset.SplashFaces`, by `component.SplashFont`), reading a glyph's bits through
`Face.Ink`. A face carries its metrics: the glyph's pixel box and how many pixel
rows a cell packs, one for the large face and two for the small one where the host
draws half blocks ([Rendering §7](rendering.md#7-layer-inventory)). A countdown is
placed by the box its digits ink, `Face.InkBounds` over 0-9, not by its cells,
whose blank rows would keep it off rows it fits in; a large countdown with no clear
slot takes the small face as it spawns. A scenario asks for a face with `font` on
`EventSplashTimerRequest`, writes a line of splash text with
`EventSplashTextRequest` and lays a line of glyphs with `EventGlyphLineRequest`
([FSM reference](fsm-reference.md#splash-text-and-glyph-lines)). The font editor
(`-face small` for the small one) exports edited glyphs as Go source for
`splash_font.go`. The cell font, for hosts that draw the grid themselves, is
generated in the terminal module (its `tool/font-atlas`).

## 8. Image and pattern pipeline

```mermaid
flowchart TD
    Raster["PNG, JPEG, or GIF"] --> Asc["ascimage convert"]
    Asc --> Dual[".aimg, or .aimgz gzipped"]
    Request["WallPatternSpawnRequest"] --> Wall["WallSystem opens it through FileService"]
    Dual --> Wall
    Wall --> Pattern["internal/pattern PatternResult"]
    Pattern --> ECS["one composite wall: wall entities and normal renderer"]
    Ask["VisionRequest"] --> Read["Resource.Picture opens it through FileService, once a game"]
    Dual --> Read
    Read --> Picture["internal/pattern Picture"]
    Picture --> Circle["a vision's circle: the vision renderer"]
```

Ascimage ([its repository](https://github.com/lixenwraith/ascimage)) converts raster images into terminal cells
using either:

- quadrant mode: a Unicode quadrant represents a 2-by-2 pixel group;
- background mode: one terminal background cell per sampled pixel.

An `.aimg` stores truecolor and xterm-256 foreground/background data,
transparency, rune, dimensions, render mode, and authored anchor-offset metadata,
uncompressed; an `.aimgz` is the same file gzipped, and the reader tells the two
apart by their bytes, whatever their names ([the format](https://github.com/lixenwraith/ascimage/blob/main/doc/format.md)).
The pattern loader selects the active color representation, preserves
palette attributes and anchor offsets, skips transparent cells, and creates
`PatternCell` offsets.

`WallSystem` converts a `PatternResult` to `WallCellDef` values and spawns them
as one composite wall with the request's block mask and collision mode, so images
participate in wall collision, ECS lifecycle, camera cropping, and the normal
wall renderer rather than drawing directly to the terminal.

A pattern can be blocking (`WallBlockAll` or directional mask) or a nonblocking
visual backdrop (`WallBlockNone`). The spawn event supplies the map coordinate.
The `.aimg` anchor offset is available in `PatternResult` as authored image
metadata, but `WallSystem` does not consume it. A file that fails to open or decode
is reported on the status line and spawns nothing.

A vision (`EventVisionRequest`, [FSM reference](fsm-reference.md#visions)) shows an
image in a circle about a cell and changes no simulation.
`pattern.ReadPicture` decodes its truecolor cells into samples, two by two a cell, and
refuses more than 262,144 cells (`PictureMaxCells`). `Resource.Picture` reads a name
the first time it is asked for and keeps the samples, or why it was refused, until the
next game, so no other tick or frame reads the file. An image that cannot be shown is
told once a game on the status line, its vision standing undrawn, so a replay makes the
same entities whether it finds the file or not.

The extensions are `.aimg` and `.aimgz`, and the shipped sample,
`wad/image/test.aimg`, is an original night landscape (a full moon over hills, a
lake and pines) in 140 by 39 quadrant cells. `wad/image/magic/` holds the ten scenes
`magic` opens as its spells are cast, original too, in 96 by 48 quadrant cells.
`WallPatternSpawnRequest.path`, and `VisionRequest.path` alike, is a
logical name below `image/`, resolved through `-config-dir`, the user
configuration root, the checkout's `wad/` and the system roots in that order, and
only a regular file there opens: never a host path, absolute or relative to the
working directory, since a scenario is served to joiners
([Packaging §1](packaging.md#1-shared-guidelines)). Thus `path="test.aimg"`
works both with `-config-dir wad` and from an installed tree, independent of the
process working directory.
Runtime image opens cross the generic `FileService` capability contributed to
the world, so neither `WallSystem` nor `Resource.Picture` discovers roots or opens
host paths itself.

## 9. Ascimage tool

Ascimage converts, prints and previews assets, and
[its README](https://github.com/lixenwraith/ascimage) is the full reference.
Installed from a checkout at the version vif's `go.mod` requires, it writes the
`.aimg` this vif reads:

```bash
go install github.com/lixenwraith/ascimage/cmd/ascimage@$(go list -m -f '{{.Version}}' github.com/lixenwraith/ascimage)

# One asset holding both color modes, plain or gzipped
ascimage convert -w 140 -m quadrant source.png backdrop.aimg
ascimage convert -w 140 source.png backdrop.aimgz

# One color mode as ANSI
ascimage convert -c true backdrop.aimg backdrop.ans

# Browse the shipped images, or view one
ascimage wad/image
ascimage wad/image/test.aimg
```

A cell whose sampled pixels are all transparent is stored transparent, so it
creates no wall entity. `:emit WallPatternSpawnRequest {path="test.aimg",x=0,y=0,block_mask="none"}`
drops the shipped sample into a running game as a backdrop.

## 10. Other repository tools

| Tool | Purpose |
|---|---|
| `lixenwraith/stapes` | Stapes (formerly soundlab), in a repository of its own: edit, validate, audition, sequence, script, and export audio definitions, and rip recordings into them. See [Audio §4](audio.md#4-stapes). |
| `tool/font-editor` | Edit either compiled splash face, `-face large` or `small`. |
| `tool/blend-tester` | Inspect compositing operations, masks, effects, truecolor, and palette interactions. |
| `tool/hierarchy-map` | Select Go file subsets as LLM context by annotation, local import dependency and symbol-level coupling. |
| `tool/http-server` | Minimal static file server used by the WASM development target, on this machine's loopback alone; `-dir` is required. |
| `tool/vif-log` | Terminal viewer for the JSONL session log and replay journal, separately or merged. See its README. |
| `tool/vif-settings` | Bring a `vif.toml` or `keymap.toml` an earlier build left up to this build's in place, as a run, `make install` and `install-config` do ([Filesystem §4](filesystem-layout.md#4-installation)). |
| `tool/vif-router` | Host service that turns website session requests into fixed K3s Jobs and Services, and routes the front-door TCP and browser WebSocket connections to their pods. |
| `sandbox/*` | Standalone visual/interaction prototypes and random/render benchmarks, intentionally outside application assembly. |

Commands under `cmd` are the user and developer programs, and `tool/vif-router`
is the fleet's deployed service. The other `tool` and `sandbox` code may have
narrower validation or experimental dependencies.

## 11. Content author checklist

- Prefer TOML when exact block boundaries or one-line tutorial messages matter.
- Keep every output rune printable ASCII and every line within 256 runes.
- Run `vif -check -f <path>` to exercise the real loader without opening
  the game.
- Read the `skip` lines `-check` prints, or the `content.rejected` count, rather
  than assuming every directory file was accepted.
- Treat third-party source as redistributed content and verify its license.
- Do not depend on directory recursion, hidden files, or live reload. Cross-file
  order is reproducible only for the same accepted corpus, seed, and request
  sequence; changing the corpus changes that input.
- `vif -d -check` parses the embedded corpus and prints its block and line counts,
  the quick test of an edit to `internal/asset/content/tutorial.toml`. A line wider
  than the map is cropped (`GlyphSystem.placeLine`), so the tutorial's stay under 40
  columns.
- An edit to the embedded corpus moves every line a seeded test sees: lines land at
  random rows, and `w` without a ping keeps to the cursor's row, which a third of
  seeds leave empty for 160 ticks. A test that needs a glyph under the cursor steps
  rows until one is reached, never counts on its seed.

## 12. Source map

| Concern | Primary source |
|---|---|
| Corpus/policy | `internal/content/corpus.go`, `policy.go`, `load.go` |
| Plain text | `internal/content/text.go` |
| Authored TOML | `internal/content/toml.go` |
| Selection cursor | `internal/content/cursor.go` |
| Service/resolution | `internal/service/adapter_content.go`, `internal/resource/resolve.go`, `internal/paths` |
| Embedded assets | `internal/asset/asset.go`, its `scenario`, `content`, `input` and `bot` directories, `vif.toml`, `version.txt`, `splash_font.go` |
| Pattern conversion | `internal/pattern/pattern.go` |
| Image open and spawn | `internal/system/wall.go` through `internal/service/adapter_file.go` |
| A vision's image, kept a game | `internal/engine/resource.go` (`Resource.Picture`) through the same service |
| Image codec | `lixenwraith/ascimage` |
| Image tool and viewer | `lixenwraith/ascimage` `cmd/ascimage` |
