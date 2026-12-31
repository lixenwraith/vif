# Rendering Architecture

vif renders a layered simulation into a terminal-cell compositor. The
renderer reads the ECS; it never owns gameplay state. The external terminal and
color modules provide host I/O and color primitives, while this repository owns
camera transforms, layer ordering, masks, visual policy, and every game-specific
renderer.

## 1. Frame pipeline

```mermaid
flowchart TD
    Context["immutable RenderContext"] --> Clear["clear compositor"]
    Clear --> Clip["declare playfield clip and void margin"]
    Clip --> Lock["lock World"]
    Lock --> Layers["render stable priority layers, clipped per layer"]
    Layers --> Unlock["unlock World"]
    Unlock --> Finalize["background, occlusion, coarse, void, and console finalize"]
    Finalize --> Flush["Surface Flush"]
```

The app draws a frame every third of a tick, 60 per second, so each tick shows for
three frames. Inside tmux or screen the terminal presentation floors that at
`parameter.MultiplexerFrameInterval`, 24 a second, but never below a frame a tick,
which a tick at real time waits for. tmux discards a client's output when more than
eight bytes a cell are still queued after a write to it, freezes that client some
200 ms and repaints it whole, so 60 frames a second showed as about 10. The terminal
reads `TMUX` and `TERM` when it opens, and skips the floor when `vif.toml`'s
`[presentation] tmux_frame_cap` is false (true by default); other
presentations draw at the run's rate. The player's `[play] max_fps` (`:fps`, Display → Max FPS)
takes the floor's place on any presentation, above it or below, within the same
bounds: never faster than the run's rate, never slower than a frame a tick. The
frame loop reads it after each frame and resets its ticker when it moves. Nothing
the renderers draw counts frames except the HUD's width hysteresis
(`HudWidthShrinkFrames`): motion, blinks and fades read game time, so a lower rate
samples the same picture less often.

tmux 3.8 stutters in heavy scenes at any frame rate: it resends in full every row a
synchronized frame touched, so a frame that changes most rows passes the discard
limit on its own. The Devourer's frames leave it at 93 KB, 19 bytes a cell and four
times what vif sends, and the fight shows 8 frames a second. Use a tmux newer than
3.8, from tmux commit `a796765` on, which sends only the changed cells: the fight
then shows every frame, with tmux at half the CPU.

`RenderOrchestrator` owns one reusable `RenderBuffer`, clears it,
acquires the world lock, invokes visible renderers in ascending priority, and
releases the lock. Finalization and the flush to the surface
happen outside the world lock, and the terminal writes on a goroutine of its own:
`Flush` never waits, holding only the newest frame while a write is out. A terminal
that stops reading (a hidden tab, a multiplexer client that went away) therefore
cannot block game ticks, event delivery, or input routing. Once it has held a write
for `TerminalBlockedAfter` (100 ms) the frame loop stops drawing, logs `terminal
stopped taking output; drawing paused`, and resumes with a matching record when the
write returns; the tick handshake runs throughout.

Over a slow link the terminal holds frames for its answers once the link is full,
and a frame drawn meanwhile would go when the hold ends, as old as the hold, or be
replaced unseen. So the frame loop draws none while a frame flushed would wait (the
terminal's `Waits`, which its presentation reports as its own). A frame
that must show is drawn regardless and held by the terminal: a resize's, a start's
status, the notice before a restart and the one a sleep leaves. Behind 2 Mb with
two bots in the cave (240x66, truecolor, seed 7) it draws the 2 to 6 frames a
second that go of its 60, and its CPU over a 60 s run's last 29 s fell 2.32 → 1.83
s, the mean of two rounds; where the link keeps up it draws every frame, as
before. Drawing none while the frame drawn last was held, as the terminal's frame
counts tell, drew as few but showed each frame as old as its hold: about a frame's
time on the link, +120 ms at the median on the terminal's cave capture behind 2 Mb.

The frame leaves through `render.Surface`, the terminal module's `Surface`: color
mode, `Flush` of the cell grid and `Sync`. The terminal, the desktop window, the
browser page and the Android view satisfy it, and it is all a host has to provide
to draw the same cells
([Multi-platform §8](multi-platform.md#8-adding-another-renderer-or-android-host)).

Before the lock the orchestrator derives the frame's playfield rectangle and
declares the void around it; each simulation layer then draws clipped to the
playfield and each screen-space layer to the whole buffer. See section 2.1.
`RenderStatus` draws the status bar, the start screen while it is up and the overlay
the operator opened over a void screen, for a world not yet the one to show: a
joiner's, until the start gate installs its session's.

Renderers are registered during application assembly. Insertion sort preserves
priority order, and registration index is the stable tie-breaker. A renderer
that implements `VisibilityToggle` can be registered permanently and skipped
without rebuilding the pipeline, as the cursors, overlay, and pinned state are.

## 2. Render context and coordinates

`RenderContext` is passed by value and snapshots the frame data needed by all
renderers:

| Group | Fields |
|---|---|
| Timing | pause-aware game time, frame delta, paused flag |
| Player | local-cursor map coordinates and validity |
| Layout | game-area screen offsets |
| View | viewport width/height and camera top-left |
| Map | logical map width/height and centering offsets |
| Host | complete terminal screen width/height |

The frame's `GameTime` is the pacing clock, which a live run starts at its launch and
a new game does not rewind; a driven run's manual clock starts at `SimEpoch`, as the
simulation does. A phase a renderer takes off it therefore agrees with the simulation
in every test and headless run and parts from it only live, where the square's orb
was drawn 142° from where it struck: simulated motion is drawn from
`TimeResource.GameElapsed` plus the time since the tick (`sinceTick`,
`TestAnOrbIsDrawnWhereItStrikes`).

There are three coordinate spaces:

```mermaid
flowchart LR
    Map["map: simulation cells"] -->|"subtract camera, add centering"| Viewport["viewport: visible map area"]
    Viewport -->|"add game margins"| Screen["screen: terminal cells"]
```

- Map coordinates are authoritative for positions, walls, collisions, and
  cursor motion.
- Viewport coordinates crop a map larger than the terminal or center a smaller
  map.
- Screen coordinates include UI/game margins and address the render buffer.

`MapToViewport`, `ViewportToScreen`, `MapToScreen`, `IsInViewport`, and
`VisibleMapBounds` centralize conversion. New renderers should use these helpers
instead of duplicating camera arithmetic. `MapToViewport` and `MapToScreen`
report a coordinate visible only when it is both a map cell and inside the
viewport, so an out-of-map coordinate that projects into a centered map's margin
answers false. `MapToViewport` still returns the projection (`MapToScreen`
returns zero), so a renderer anchoring a shape on an off-map center projects it
there and lets the clip trim the result, as the explosion field does. Area
renderers should still intersect their iteration bounds with `VisibleMapBounds`
to avoid the wasted work; the quasar zap ellipse does, and walks only the row's
band of cells its test admits rather than the box, since its radius spans the map.

The camera follows the local cursor (`ConfigResource.FollowCamera`) by the least
shift that keeps it the camera edge inside every side, one edge whether keys, a
mouse or a finger moved it, so handing the cursor between them never moves the view.
`[play] camera_edge` (`:edge`, Display → Camera edge) is a percent of the screen's
size, the side of a square of the viewport's area in cell widths (`EdgeCells`): the
edge is as far in from every side and keeps its share as a pinch or a browser's zoom
changes how many cells show. Once the short side's edges meet, the long side's close
in, so 50 follows every move (a view of even size leaves its near edge a cell short,
or the camera would flip between the middle cells); 0 is the edge row or column,
which a pointer can reach. A pointer report inside the edge shifts the view by its
depth, so pushing a mouse or finger deeper scrolls faster.

### 2.1 The playfield clip

A map smaller than the viewport is centered inside it, and the margin that
leaves belongs to no cell any entity, effect, or field can occupy. It appears
whenever the render area outgrows the simulation: a `crop_on_resize = false`
scenario such as `wad/scenario/base/td`, a multi-participant session whose bounds were
latched by the first person to join, or a tmux pane zoomed after the map was fixed.

Four rectangles describe it, all derived from `RenderContext`:

| Helper | Space | Meaning |
|---|---|---|
| `PlayfieldViewportRect` | viewport | the map's extent inside the viewport |
| `PlayfieldRect` | screen | the cells a simulation coordinate can reach |
| `GameAreaRect` | screen | the whole viewport; the part outside the playfield is the margin |
| `FrameRect` | screen | the game area with its row and column gutters; the part outside the playfield is the void |

Confinement is enforced in two independent places, because the two failure
modes are different:

- **Coordinate layer.** `MapToScreen` and friends reject off-map coordinates, so
  every renderer that projects map cells is bounded by construction. This covers
  shapes drawn per-cell from a possibly off-map anchor: splash bitmaps, health
  bars, tracer trails, marker areas.
- **Compositor layer.** `RenderBuffer.SetClip` bounds every write path, and the
  orchestrator sets it per layer from `RenderPriority.ClipsToPlayfield`. This
  covers renderers that never convert a map coordinate at all because they
  iterate the viewport directly — ping lines, materialize beams, the explosion
  accumulation buffer — and it holds for effects nobody has written yet.

`ClipsToPlayfield` is the single classification of layers into simulation and
screen space. Grayout, strobe and dim, the heat bar, indicators, status bar, start
screen and debug layers address the whole screen and stay unclipped; sight and the
two cursors mark map cells and clip. `TestEveryLayerDeclaresItsClip` fails when a
priority is added without a declared side.

Where a renderer's own geometry depends on the bound rather than merely being
trimmed by it, it reads `PlayfieldViewportRect` directly: ping spans the map
rather than the viewport, materialize beams run from the map edge so their
length and intensity gradient stay correct, and the indicator gutters number
only reachable rows and columns, leaving the rest of the frame to the void.

When the map fills the game area — every `crop_on_resize` run, and every
camera-cropped map — the playfield equals the game area and the clip is a no-op.

The centering offset itself has one definition, `ConfigResource.MapOffset`, with
`ConfigResource.ViewportToMap` as its inverse. Mouse routing uses the inverse, so
the cell under the pointer is the cell the renderer drew there.

Replay separates simulation geometry from presentation geometry. The journal
anchor fixes the former; each frame's context is re-laid for the viewer's
terminal, with its own viewport, centering and camera derived from the recorded
camera plus the viewer's `h/j/k/l` scroll, clamped to the map. The recorded camera
and viewport are never written.

### 2.2 The cell aspect

A terminal cell is about twice as tall as it is wide, and every vertical extent
the game authors (radii, orbit heights, navigation costs) is written at that
reference. `vmath.Aspect` (width over height, `RefAspect` 0.5) is the one
definition: `Y` scales an authored vertical extent, `YInt` a cell count,
`Circular` and `FromCircular` convert a vertical distance to and from horizontal
units. The presentation reports its aspect with its grid
(`Presentation.CellAspect`), `ConfigResource.CellAspect` holds it beside the
color mode and `RenderContext.CellAspect` carries it to the renderers;
`navigation.CostsFor` builds a field's costs from it (10, 20 and 22 at the
reference, 10, 10 and 14 for a square cell), a shield's rows are `FromCircular` of
its radius wherever the shield is used, and ascimage takes it as `-aspect`.
Footprint radii (the quasar's and the snake head's collision) are cells whatever the
aspect. It is simulation identity: the anchor carries it
(`JournalAnchor.CellAspect`) and a guest adopts the host's as it adopts the map
bounds (D-14), since two participants at different aspects would steer differently.
Projection stays `PointAt` (floor): a graphical surface shows the same cell snapping
a terminal does.

## 3. Compositor data model

The buffer allocates parallel arrays sized to `width * height`:

| Array/state | Purpose |
|---|---|
| terminal cells | Rune, foreground, background, attributes. |
| `touched` | Whether a background channel has been explicitly drawn. |
| `coarse` | Whether the background was last written by a layer that let it round (§6). |
| masks | Semantic layer bits accumulated for post-processing. |
| current write mask | Mask applied by subsequent drawing calls. |
| coarse switch | `SetCoarseBg`; the orchestrator turns it off before each layer. |
| clip rectangle | Writable area; set per layer by the orchestrator, reopened by `Clear`. |
| background overlay | Deferred color/intensity for otherwise untouched cells. |
| void region | Frame and playfield rectangles plus the color the void is filled with. |
| finalizer function | Selected once from color mode. |

Resize reuses capacity when possible and synchronizes the terminal, and the frame
loop draws the new size at once rather than at its next frame, the terminal
clearing the screen inside that frame's synchronized update. Clear zeroes cells
and metadata, reopens the clip to the whole buffer, and keeps
allocations. Out-of-bounds draw calls are safe no-ops, and so are draws outside
the clip: `inBounds` tests the clip, which `SetClip` keeps intersected with the
buffer so the check stays a single range test. `CellAt` deliberately reads
through buffer bounds rather than the clip, so a test can read back the cells a
layer was prevented from reaching. `MutateDim` and `MutateGrayscale` iterate the
clip, so a clipped layer cannot post-process outside it either.

### Drawing operations

`Set` optionally writes a rune and composites foreground/background channels.
Focused helpers preserve the other channel:

| Operation | Semantics |
|---|---|
| `SetFgOnly` | Replace rune/foreground/foreground attributes and retain background. |
| `SetFgAlpha` | Draw a glyph at alpha over the glyph its cell shows, or else over the cell's background: a fade that ends in neither black nor its own color. |
| `SetBgOnly` | Replace only background and mark it touched. |
| `SetBgScreen` | Screen-blend a background over the cell's, or over a caller base if none was drawn yet. |
| `SetBgAlphaOwned` | Alpha-blend a background, blank the glyph, and let the current mask replace the cell's tags: a translucent panel. |
| `SetWithBg` | Opaque cell replacement; the current mask replaces the cell's earlier tags. |
| `SetRunWithBg` | `SetWithBg` for a run of cells along a row in one call, clipped once. |
| `SetBg256` | Store a palette index in the background channel and set the palette attribute. |

`BackgroundAt` supplies a caller-selected canvas color for an untouched staging
cell, allowing a renderer to compose several layers locally and commit once.
`MaskAt` reads a cell's masks (§5), what has drawn it, for a layer that gives way to
some of it, as a vision's second pass and a magic square's lights do (§7).

Terminal attributes identify whether RGB channel bytes represent truecolor or
an xterm-256 palette index. Any effect that mutates colors must preserve those
attributes and avoid treating an index as an RGB component.

## 4. Blend modes

Blend mode is encoded as an operation plus foreground/background flags.

| Operation | Typical visual use |
|---|---|
| Replace | Opaque glyphs, UI, and hard field cells. |
| Alpha | Fades and translucent overlays. A background blended onto a cell nothing painted starts from the one that cell would leave with, so a fade ends in it and not in black. |
| Add | Energy glows, explosions, storm/pylon fields. |
| Max | Retain the brightest participant when fields overlap. |
| Soft light | Subtle shield glow. |
| Screen | Light-emitting fields, lightning, pulses. |
| Overlay | Ember ring/color shaping. |

Add and Screen have no such base: written through `Set` over a cell nothing
painted they blend onto black, a band darker than the theme's background. A glow
there blends with `SetBgScreen` on `visual.RgbBackground`, as the shield's glow
and the square's boost glow, wind streaks and strike flash do, and a field mixes
over `BackgroundAt`'s color and writes with `SetBgOnly`, as the explosion field, a
gale's cloud and a sweep's rays do.

Predefined modes include both-channel variants plus foreground-only screen,
replace, and add, and background-only max and alpha. A renderer should choose
the narrowest channel set it needs so later layers can preserve existing content.

The actual color math comes from `lixenwraith/color`; the selection and
composition policy lives in `internal/render` and the concrete renderers.

## 5. Semantic masks and post-processing

Renderers call `SetWriteMask` before drawing. Current mask categories are:

| Mask | Content |
|---|---|
| `MaskPing` | Cursor crosshair guidance. |
| `MaskGlyph` | Normal typeable text. |
| `MaskField` | Shield/ember and related fields. |
| `MaskTransient` | Projectiles, particles, materialization, lines, sigils. |
| `MaskComposite` | Species, structures, gold, composite members; a drop and a fireball too, which stand on a vision where a field's glow gives way to it (§7). |
| `MaskUI` | Meters, status, cursor, overlays, debug UI. |
| `MaskHealthBar` | Dedicated high bit used by health bars. |
| `MaskWall` | Wall cells and a vision's, both of them ground, so pause dim reaches them whatever drew before. |

Masks allow late renderers to transform selected prior layers without knowing
which concrete renderer produced them:

- grayout desaturates glyphs while excluding guidance, fields, transients,
  composites, health bars, walls, and UI;
- dim scales every category except UI while a window is open over the game, as
  `[play] dim_menu` says, and with none open while the game is paused, as
  `dim_pause` says; on a text console, where a halved color is mostly black, it
  grays them instead;
- the truecolor finalizer dims selected occupied backgrounds under glyphs while
  `[play] occlusion_dim` holds (`RenderBuffer.SetOcclusionDim`), but for a block glyph
  the ground drew, a vision's or rock's, which is half its picture and no letter;
- strobe supplies a deferred background overlay for otherwise untouched cells, so
  a boost's air, which touches cells across the map, lies on the strobe's light while
  one runs (`BoostRenderer.ground`); a console shows it in one step, in its nearest
  background, while the envelope is past half its peak;
- sight, before them all, shows a dark map by the light the local cursor carries
  (`EventSightRequest { dark }`): round on the screen whatever the cell's aspect,
  gone `SightReach` cells out, and stopped by walls, which throw their shadows
  (`vmath.ShadowCast`, symmetric shadowcasting, a quarter each way). The ground
  under it is stone in two tiles, the brighter the nearer and near black past the
  light; a wall it falls on stands as a block, brightest along the lit side and
  dimmer a cell at a time into its top, and what any layer drew fades into the
  ground as the light goes (`RenderBuffer.Light`). An effect's glyph
  (`MaskTransient`), a flash among them, is light of its own and stands as drawn,
  in the dark too, and so does the body of a data species that glows (`glow`), its
  cells with a background whole (`MaskTransient` with `MaskComposite`). A cell the light leaves, as it moves on, dims or goes out, fades
  from full light over `SightFade`, 0.6 s. A request can dim the light (`dim`), draw
  its reach in (`shrink`) and focus it (`focus`): focused, it flows ahead of a
  walking cursor, keeping `SightLeanPool` of its reach round the cursor and
  reaching `SightLeanAhead` times it within 45 degrees of the walk's way, which
  holds its area, and follows a turn and settles back round a cursor that stands
  by `SightLeanEase`. The light is the game's, not the renderer's: `TransientSystem`
  carries it each tick to the viewed cursor's cell and casts it
  (`ViewResource.Light`, `SightLight.Carry`), its cells kept while the cursor, the
  walls and its shape stand, so a replay and a spectator see it as its player did,
  and the renderer shows what it reads there. `lit` lays one even light over the
  whole map, and with `trail` the cells the cursor walked since it last jumped are
  drawn, the first marked as where the walk began. A console, which
  blends nothing, shows what the light reaches as it was drawn and nothing else
  (`RenderBuffer.Shade`), and a map lit whole as any other. Its backgrounds stay
  exact: rounded (`SetCoarseBg`) a step of the walk sent 18 KB for 38 at 120x40
  under tmux, and the stone went gray. The fade sends 50 KB a step there for 37
  without it, and a focused light drawn in by half 40.

An RGB write, blend or mutation over a 256-color index first resolves the index
to its color, so no arithmetic ever runs on an index.

## 6. Finalization and color modes

The buffer chooses one of two finalizers at construction:

| Mode | Finalization |
|---|---|
| Truecolor | Fill untouched backgrounds, dim touched backgrounds under runes whose masks match the occlusion set (while `[play] occlusion_dim` holds), then round coarse backgrounds. |
| 256-color | Fill untouched backgrounds only. |

Both use the normal background unless a renderer set a deferred background
overlay, in which case its precomputed color/intensity fills untouched cells.

Most of a truecolor frame's bytes are SGR that change a background alone, for the
glows that step a background a few levels a cell. The explosion and ember renderers,
fast enough that the eye does not hold their steps, call `SetCoarseBg(true)` (a
fireball, flat tones already, turns it off), and the finalizer rounds each
background they were last to write: to the xterm color (16-255) within
`visual.CoarseBgPaletteDE` of it in CIELAB, sent as `48;5;N`, else to the middle of
its level of `visual.CoarseBgStep` a channel. A run of cells then shares one SGR,
and every other background stays exact. Bot play at 240x66 under tmux (24 frames a
second), `terminal/termbench` on a capture of each build: 27.8 KB a frame before,
20.6 KB after. Slow fields (storm, pulse, shield) and materialize's lingering trail
showed the rounding as bands and stay exact; a plain nearest xterm color, which has
only a gray near most dim glows, turned the ember's rings gray too. The Devourer's
hold (§7) would send the explosion 23 KB/s to rounding's 12.5 and exact's 29, one
every quarter second at 200x60: its glow moves most cells further each tick than a
hold keeps.

A third pass then repaints the void region: the part of the frame outside the
playfield (the centering margin, and the gutter cells beside it) is filled with
`visual.RgbVoid` so it reads as out of play rather than as empty map. Only
untouched cells are repainted, so a UI or debug layer that legitimately reaches
into the margin keeps the colors it composed, and the pass walks the four margin
bands rather than the whole area. Setting `RgbVoid` to `RgbBackground` makes the
void indistinguishable from the map.

Every cell also leaves finalization with a glyph, a space where none was drawn.
After a resize the terminal module records its screen as zero cells over a
screen cleared to the terminal's own background, so a glyphless black cell (the
void, the heat bar's unlit track) would match that record and never be sent.

In 256-color mode the game draws for a text console, and a last pass settles
every cell on one of the console's sixteen colors. The palette is the Linux
console's live one (`/sys/module/vt/parameters/default_*`, which `setvtrgb`
writes), FreeBSD vt's default, or VGA; it is in `Config.ConsolePalette` for
renderers that pick colors from it. An entry (0-15) passes through, an xterm
index keeps its hue family by the rules FreeBSD's teken documents, and RGB takes
the nearest entry in CIELAB, except that the theme background is the console's
black. Stone art sends every color but a moss or crystal glyph's as the gray of
its luma (`pattern.Art256`), since those rules put a muted brown in the red
family. Text that would vanish into its background, or UI text under a contrast
ratio of 3, takes the nearest entry that shows: gray on black is under it, which
VGA's text mode draws as black with a font of 512 glyphs. Styles are resolved rather
than sent, because the Linux console recolors dim, italic and underlined text
and FreeBSD brightens bold.

An emulator gets 256-color mode too, when nothing announces truecolor (ssh drops
`COLORTERM`). It draws entries 0-15 in its theme, which can make a pair the console
reads, such as bright white on blue or gray on black, unreadable, but it shows
xterm's cube exactly. `Config.TextConsole` tells the two apart (the terminal reports
a console as 16 colors), and a renderer that wants the cube keeps a rectangle out of
the last pass with `RenderBuffer.KeepExact`, which lasts the frame. In an emulator
the overlay window and the status bar draw as in truecolor and keep their whole
rectangles, the start screen keeps its mark and its button, and a vision the box
round its circle. The game keeps the theme's
sixteen but for black: the console's black is the background every color was
chosen against, and a theme's is most often a lighter neighbor of its own
background, so on an emulator entry 0, kept rectangles included, leaves as the
theme background's RGB. The pinned telemetry panel blends into the game and stays
on the theme with it. A text console's frame is untouched by any of this.

Finalization is immediately followed by the surface's full-buffer `Flush`.

The CLI can force 256-color (`-color 256`) or truecolor (`-color true`);
`-color auto`, the default, lets the terminal capability select the mode, and a
text console, which the terminal reports as 16 colors and draws in SGR 30-37 and
90-97, takes 256-color. Visual parameter files provide truecolor and
palette-specific values. Renderer logic should not assume every color channel
contains RGB.

## 7. Layer inventory

The manifest is the authoritative renderer list. The conceptual order below is
also the visual stacking order; exact integer priorities are in
`internal/render/priority.go`.

| Layer group | Renderers |
|---|---|
| Background/guidance | `ping` |
| Environment/guidance | `wall`, `chargeline`, then `vision`, an image over the ground and under all that stands on it |
| Base entities | `sigil`, `glyph`, `gold` |
| Particles | `flash`, `fadeout`, `explosion`, `spirit`: what a species left, under the species that leaves it; then `pulse_glow`, a glowing pulse under the species that carries it |
| Species/structures | `devourer` under every body that crosses it, then `pylon`, `tower`, `storm`, `kraken`, `eye`, `snake`, `drain`, `quasar`, `swarm`, `behavior` (every data species), then `healthbar` over them |
| Tracer/materialize | `tracer`, `materialize`, `teleportline` |
| Fields/projectiles | `shield`, `ember`, `boost`, then `vision_lift`, a vision's cells over the fields alone, then `orb`, `lightning`, `missile`, `pulse`, `ray`, `bullet` |
| Overlay effects | `square`, opaque over the shield and every field, then `landing`, `button`, `splash`, `marker` |
| Post-process | `sight`, `grayout`, `strobe`, `dim` |
| UI | `heat`, `indicator`, `statusbar`, `peer_cursor`, `cursor`, `start_screen` |
| Debug and telemetry | `flowfield`, `machine`, `pinned_state`, `overlay` |

Some rendered concepts do not have a same-named component or system. For
example, charge/teleport lines and the landing marker are projections of species
state, ember is a heat phase, and status/overlay renderers read resources/adapters. Conversely,
a game component needs no renderer if another renderer deliberately projects
it (nuggets use their visual/sigil representation rather than a registered
`nugget` renderer). The `gold` renderer draws each member of a sequence gold,
whitening to `visual.RgbGoldWorn` as its pickup time goes, so a shield at work
shows on the glyphs it covers and none grows harder to read; 256 colors, which
hold no shade between the two, turn it at half its time.

The splash renderer draws its two faces (`asset.SplashFaces`) as cell
backgrounds, so the glyph under an inked cell stays. The large face is a cell a
pixel everywhere. The small face, six by twelve pixels, packs two pixel rows a cell
where the host draws half blocks, a cell inked in one row as `▀` or `▄` in the
splash's color over the background it had; a text console, whose fonts lack them,
draws it a cell a pixel, six cells wide and twelve tall ([Multi-platform
§4](multi-platform.md#4-platform-matrix)). The splash system places by the same
packing (`Config.TextConsole`), so a countdown's box is the cells it draws. A
`danger` countdown (`SplashDanger`) takes the color `visual.SplashTurns` turns it
to on its own clock, easing from yellow to bright red and back each half second. A
`pickup` countdown (`SplashPickup`), a gold sequence's, turns so from yellow to a
darker yellow on each tick `EventSplashTimerFlash` asks for it, and holds its own
color on any other. Its rate climbs as it runs, and a turn worked out from the time
run would jump at every change, so `SplashSystem` adds the turns up
(`SplashComponent.Turned`) and the renderer carries them on past the tick at the
rate asked. 256 colors step it between bright yellow, a foreground block where no
glyph stands, and white, since their darker yellow is the rim of the shield about it.

The pulse renderer draws a `wave` pulse, a death wave's, as a flat band behind its
edge: `waveRim` columns of rim and `waveWake` of wake, each one tone screened over
the backgrounds under it, row by row over the band's columns alone. A cell
changes only as a tone reaches or leaves it, so the terminal is sent little: over
one death wave at 130 by 44 it took 0.34 MB, against 0.12 MB idle, where the lit
swell the wave replaced, a band 26 columns wide redrawn whole each frame, sent
3.61 MB, 141 cells changed a frame for 1,533, and a frame's draw of it took 4 µs
for 450. The wave is carried on from its tick to the frame's moment (`sinceTick`),
since a spell's runs out five columns a tick at 120 by 40; over a full burst's 4.1 s
that sends 434 KB for 423 there and 752 for 573 at 200 by 60. A pulse whose request
named a color draws in it, a console's in the entry nearest, and any other in its
palette's.

The square renderer draws all a magic square shows, over the shield and every
field so no blend reaches its blocks: a boost's glow on the rim, a turning wind's
streaks on the outer orbit, a strike's flash over the part it landed in and its
orb, then the blocks, lit near white as their line fires or a spell is cast from
them, a lit spell's places framed, the selection and the legend. Where a vision hides
the shield, the glow, the streaks and the flash give way to it (`lights`), and under
the legend's names and meters its image goes `SquareLegendPlate` of the way to the
background, on a console to its black (`plate`).

The vision renderer draws each `component.VisionComponent`, an image in a circle about
its cell, as part of the ground: after the walls and the charge lines and before all
that stands or is written there, so bodies, digits and text read over it. A circle
whose request named no radius takes the most about its cell that keeps `VisionMargin`
columns clear of the playfield in view, a row counted by the cell's aspect, worked out
each frame, so it follows a resize. A cell is two samples each way, each the mean of
what it covers of the image (`pattern.Picture.Over`), bilinear where the image grows,
fitted as the Devourer's are; where the rim or the burning lets the ground through,
the cell is one tone over the background drawn there, never black. The image fades out
over the last `VisionFade` of the radius, taking the tint as it goes.

A vision opens at a front running out from its middle over its `In`, stands its `Hold`
and burns away from the middle over its `Out`, a cell's turn to burn set by how far it
lies and `VisionRagged` of noise. The light behind either front falls in flat steps
(`visual.VisionOpening`, `VisionBurning`), so a cell changes a few times as a front
passes it and a standing vision sends the terminal nothing. A cell is worked out as
the front first reaches it and kept: at 200 by 60, 4,663 cells, that takes 7.4 ms over
the opening's frames, a standing frame 73 µs and a burning one 172, allocating
nothing.

A field's glow lights a cell's background and not its glyph, which would stripe a
fitted cell under a shield. So a second instance after the fields, `vision_lift`,
draws again each cell the image hides that a field alone has drawn on, which its
mask tells (`MaskAt`); whatever else drew there stays over it, a ray's cell going to
one tone first (`GroundBlock`). A console has no quadrants: a cell takes the console
cell nearest its color, an entry bare or under the dots of another
(`visual.VisionInk256`), looked up once a color (`consoleShades`). An emulator in
256 colors shows the truecolor drawing in xterm's cube, the circle's box kept out of
the last pass (§6). A spell cast in `magic`, its wave, its image and the bodies it
ends, sends a terminal 660 KB over 1.3 s at 120 by 40, where the game sends 138
idle, and 1,219 KB at 200 by 60.

The tracer renderer is intentionally background-only: every sampled trail
cell writes no rune/foreground, so typeable text remains readable as a tracer
crosses it. `BlendMaxBg` bounds overlapping auto-fire at the brighter input
instead of accumulating color, and the visible ring-buffer prefix contracts as
a blocked tracer drains to its stop point.

The lightning renderer draws a bolt as a jagged path one quadrant wide in its color
type's own color, which keeps a single quadrant of the cell it leaves and of the one
it strikes, on the sides that face each other. The bolts of one color that leave one
end in one tick, or, each having left its own, strike one, are a run, and those of a
run whose ways on the screen lie within `visual.LightningFan` share a trunk. It runs
out between them for a share of the way to the nearest, from `LightningForkNear` to
`LightningForkFar` the closer they lie, and forks at their widest gap, each part
growing on from there by the same rule; so a wide fan leaves in several trunks, a
volley draws as a tree, and a target too near for `LightningTrunkMin` keeps a bolt
of its own. A tracked bolt, a quasar's, dances alone. A trunk is as wide as the root
of the bolts it carries, a core in the type's hot color in a sheath of its own
color, thinning to its fork, and a dead twig leaves it now and then. It fades by
quarters of its life (`LightningFade`), its twigs going first and its forks before
it, where a bolt alone holds one strength. Who shares a trunk is read from the cells
the bolts spawned at, so a volley keeps its shape while its ends move, and the shape
comes of the bolts' seeds and ends alone. A sheath lights the background under a
glyph, which stays; 256 colors draw a trunk's core in `Lightning256Core` and its
forks in the bolt's entry. Ten bolts across a 200 by 58 view take 110 to 150 µs a
frame, 27 to 34 as ten bolts apart, for the 100 ms a zap lives.

The explosion renderer sums a type's centers into one field of light over the
viewport and draws it by the type's row of `explosionLooks`: dust adds, a missile's
screens with a harder edge, an eye's breaks into blocks. A fireball, a boost's drop
blowing up, draws each center apart, so two kinds at once keep their colors
(`ExplosionCenter.Color`, `Glow`). It swells from the drop's halo, fast and then
slowly, its edge eaten by turbulence read from one tile (`ballTurbulence`), and
cools from white through the drop's color and glow to dark and a smoke that breaks
into wisps. It draws in `FireballTones` flat tones, a sample a half cell, screened
over the backgrounds under it, and a cell of one tone keeps its glyph; a console
draws density glyphs in the entry nearest each tone's color, leaving a letter its
cell but not a vision's picture. One of 13 columns' radius takes 13.5 µs a frame at
200x60, 6 in 256 colors, and sends 78 KB over its 0.9 s at 60 frames a second, 1.4
KB a frame and 3.1 at its peak.

The landing marker is one cell, the center of the footprint a charge or a teleport
lands on, cycling white, red and pink every `visual.LandingBlinkStep` from the
lock until the landing. The charge and teleport lines run between the footprints'
centers, so both end on it: a charge pulse's head arrives on the pulse's last tick,
since `Machine.Elapsed` moves a tick at a time. It draws over the player's fields,
so a shield's rim never hides it. Truecolor lights its background alone, so a glyph under it still reads;
256-color draws a foreground block, since eight backgrounds cannot show its bright
entries.

A Kraken's charge has no line. The same renderer marks where its body ends, from
the spin's first tick until it arrives, with an outline
`visual.KrakenLandingReach` body radii round: wider than a shield, so it shows
round the cursor it locked on while that cursor still stands there. Inside it a
glow fades toward the center and rises through the spin, from
`KrakenLandingGlowMin` to `KrakenLandingGlowMax`, which tells how soon the body
leaves. Both blend `RgbKrakenAttack` into backgrounds alone; 256-color draws the
outline in `Kraken256Landing`, as a shield's.

An omen, a materialize in the `omen` style (`MaterializeStyle.Reach`), draws no
beams. The same renderer lights the reach of the species it lands, each footprint
of `component.Reaches` (a Kraken's legs at rest, a storm's three circles, another
species' own footprint) an ellipse inside it, its outline as many columns wide as
a charge's and its glow rising through the omen from `KrakenLandingGlowMin` to
`KrakenLandingGlowMax`, in the color its request names, else the attack red of the
omen's palette row; a console takes its nearest of sixteen (`color.RGBTo16`) for a
color named, `Kraken256Landing` for the red. Each row runs
across the span the ellipse holds on the visible map alone, and a cell takes a root
only inside the outline's band: at 160 by 50 a Kraken's omen, 61 cells by 31, lights
some 1,500 cells in 33 µs a frame and a storm's in 14, allocating nothing, and a
charge's mark takes 5 µs where a square of cells, each its root, took 9.

A Devourer's omen lights the ray its gut forms along, whole from its first tick,
between where its walls stand at the frame: a core `DevourerOmenCore` column units
either side of the ray, rising from `DevourerOmenCoreMin` to `DevourerOmenCoreMax`
of the attack color and beating faster as the gut nears, its ends aglow, in a halo
out to `DevourerOmenHalo` that rises as a charge's glow does. Each cell takes its
distance from the ray once, over the open space alone, so no halo doubles where
two of the ray's cells meet; 256-color draws the core in `Devourer256Omen`.

A quasar is a disk across its middle row and jets up and down its middle column,
crossing at its core (`visual.QuasarChars`) over a plasma ground. Beats run out
from the core along the disk and the jets, alike either side, and the core
breathes; a charge heats the plasma from the core out (`RgbQuasarCool` to
`RgbQuasarHot`), its front reaching the corners as the charge ends, and runs the
motion up to `QuasarArmedRate` times as fast, which a zap holds hot through.
Truecolor screens the disk's and the jets' glow past the body to
`QuasarGlowReach` column units each way, so the jets' rows follow the cell aspect
(§2.2), with a halo round it; 256-color draws the body alone in its `Quasar256`
pairs, a hit reversing every cell alike. The glow, as a composite's health bar,
stands on the cells the members do, which trail the header a tick while it moves.

A data species whose look names a body (`body`, a row of `visual.BodyLooks`) is
rendered in truecolor in place of its frames, which a console draws. The runners'
`craft` is a hull of dark glass flying nose first (`bodyPainter`): an ellipse ahead
of its core and a taper behind, shaded as a body of revolution under a light from the
upper left, the core burning behind the glyph at its frame's middle, over a glow. A
cell is shaded on two by four samples, each half a column square, and shown as the
block glyph and two colors nearest them: the quadrants, as `ascimage.FitQuadrant`
tries, and a quarter of the cell off its top or bottom, which rounds a hull lying
level. Where no split takes away half the error the cell shows its samples' mean, or a
light too thin for any would hop between half rows as it moves.

- A frame draws a body between its last two ticks, so it glides, its glyph in the cell
  its core is over: within a cell of the header's at any speed it flies by itself, up to
  a tick's way behind it when a gale throws it or a chain hauls it. Its place is its own
  less how far off its cell's middle it has been flying (`BodySettle`), so one at rest or
  in level flight stands on its cells and its glyph in its middle.
- Its wake lies along the way it flew: full under the hull, a flare as the hull's end
  passes, then out over the look's `Wake`, brighter the faster the body went, so a dash
  leaves a long one and a coasting runner next to none. The glow and the wake screen
  over the background there, and a glyph under them stays, at `BodyOverText` of the
  light.
- The painter keeps each body's way itself, a place every `BodyStep` columns, as nothing
  in the simulation reads it. It forgets a body it no longer draws, and starts a wake
  over where the clock went back, as a seek takes it, or the body moved faster than any
  flies (`BodyJump`).
- A hit's flash, or rage, takes the hull `BodyTint` of the way to its color. A body goes
  out over the last `BodyFade` of its lifetime, so the end leaves nothing of it.

A runner flying round a 120 by 40 map, from a coast to a dash, takes 25 to 40 µs a
frame and nothing from the heap, and changes 27 to 63 cells a frame, 0.9 to 1.8 KB
to the terminal.

Health bars stand above a body's footprint, a composite's as its members stand,
below it where that leaves the view, centered on a Kraken's header, or pinned to the
view's top row for a Devourer, across `HealthBarPinnedShare` of its width on a
darkened backing with the hit points lost dotted. A bar its body leaves neither side
for, a body as tall as the view or wider, slides into the view, cut to its width,
while the body shows. A body truecolor renders loses its bar as it begins to go out.

The kraken renderer shades a pose once. A tick moves the Kraken and the frames
until the next show the same pose, so it keeps the shaded cells while the pose,
position and visible bounds match, and draws them again as they are. It takes the
tentacle samples the Kraken system built that tick from `KrakenShape` and samples
the shape itself only when something moved the Kraken after its system ran. Each
disk stamps its box with squared distances, and only a cell within
`vmath.RoundingMargin` of a disk or rim edge takes the square root the definition
compares, so the cells are exactly those of the per-cell distance test. The rim is
one shade, `KrakenRimRune`, in the color of the first disk reaching a cell: that
disk reaches it near its outer edge, so a rim graded by distance from it showed its
outer shade alone. In 256 colors, where the console showed the legs' dark half and
the body's void as black, the Kraken draws in console entries: legs, rim and body in
`Kraken256Leg`, the body solid where its void passes `Effect256Threshold`, and a leg
heated past that threshold in `Kraken256Heat`.

A dead Kraken's last pose (`Transient`'s `component.KrakenBurn`) is shaded the same
way under the living, from the shape at how far it has burnt, which no system
samples. Its legs burn from tip to root over the first `KrakenBurnLegs` of the
burn: samples past the cut are left out, and a leg glows toward the attack color
within `KrakenBurnEmber` of its length behind the cut, from the tick it dies.
The void glows as the cut reaches the roots and closes over the rest, its blend
scaled down to nothing, which in 256 colors draws the solid body in toward its
middle. The burnt samples leave before the cells are stamped, and the stamping
(`stamp`) reads nothing of the burn: with the cut read inside its loop the living
Kraken's frames slowed by 4%. `BenchmarkKrakenRegion`'s frames in the cloud
container, medians of nine alternating runs: 51.4 µs a tick before the burn,
49.0 µs with it. A burn's three frames cost 22 µs a tick averaged over the burn,
where the same pose alive costs 53 µs, the renderer sampling both.

The disks sit `KrakenSampleStep` apart toward the tip and every third, then every
second, within 10 and 20 cells of the body (`KrakenSampleStrides`), where they are
widest. Over 4,000 poses of the campaign's kraken region that is 518 disks instead
of 790 and 49% fewer stamped cells, against the even spacing: 0.06% of drawn cells
vanish at the edges, 0.15% turn between solid and rim, 0.2% shift color by more
than two levels and 0.25% of footprint cells change. `BenchmarkKrakenRegion` in the
browser build, medians of five alternating runs: a tick's three frames 0.24 to
0.15 ms, the region's tick 0.58 to 0.49 ms; native, 112 to 64 µs and 174 to 152 µs.

The devourer renderer paints the flesh and the guts as an image of two samples a
cell each way and fits each cell with `ascimage.FitQuadrant`, a quadrant glyph and
two colors, so the walls' edge and the texture show at half a cell; a cell its
image leaves partly open gives way to a glyph drawn under it. A frame of the
body, the 100 ms tick ascimage's viewer animates on, is one picture, drawn until
the next. Its painting is a run of steps, a row of flesh, the guts, a row of cells
fitted, and each render frame takes a third of the next frame's on
(`devourerShade.after`), so a frame's picture stands ready as its tick comes and
no render frame paints one whole; a frame nothing foresaw, a gut formed or cut, a
recede, a moved view, is painted whole as it shows. A row's depths are read in
one pass (`DevourerShape.Depths`), past the run the open space surely holds
(`DevourerShape.Span`). Every input is the plane's or the depth from the wall,
never an angle, so the folds close on themselves: folds along the wall drifting
outward, a wet lip, grain, veins and a beat, a sample's texture worked out once as
the flesh first covers it and the lip and the gloss read from tables. A gut is
stamped in chords within `devourerGutSlack` of its centerline and shaded from a
table over its tube. The fitted cells are kept as runs along a row, a run of whole
cells written in one call (`SetRunWithBg`). The folds' drift and the beat move
nearly every cell a little each frame, half of them by a CIELAB distance under 2,
which no one sees and the terminal is sent all the same. So in truecolor a fitted
cell keeps the cell the picture before drew there while each of its quadrants
stays within `DevourerHold` of the new fit (`devourerNear`): the error stays under
it, and only a cell that visibly moved is sent. Rounding its colors as §6 rounds
the explosion's sent about as many bytes and showed distances up to 11, blotches
whose edges crawled with the folds. The console has no quadrants: a cell half
covered or more takes the `Devourer256Tiers` entry nearest its mean.

A hit lights a gut where it landed. Combat names what it struck
(`CombatComponent.HitEntity`), and while the hit flash runs the gut's cells within
`DevourerGutHitReach` column units of it blend toward the flash's color, most
within `DevourerGutHitCore`, whichever gut is drawn over them there; the console
lights the core in `Devourer256Hit`. It tints the fitted cells as they are drawn,
so a hit paints nothing anew.

`BenchmarkDevourer` at 200x60 with two guts, medians of seven alternating runs on
one core: a tick's three frames 1.74 ms with ascimage v0.1.3's fit and each frame
painted whole as it showed, 0.61 ms with v0.1.4's; the tick 197 to 174 µs, the
simulation the same tick for tick. With four guts a render frame's mean went from
0.59 to 0.19 ms and its 99th percentile, the frame that paints, from 3.2 to 0.57
ms. The hold, over 200 ticks of the embedded region with the Devourer layer alone,
each frame encoded by the terminal module: 7,205 cells and 235 KB a Devourer frame,
2.38 MB/s, to 3,476 cells, 118 KB and 1.20 MB/s; every layer together 2.39 to 1.23
MB/s. Its CIELAB costs the renderer: a tick's three frames 0.81 to 1.15 ms and a
frame's 99th percentile 0.99 to 1.38 ms, where encoding takes 1.4 ms a second less.
Laying the swell field's lattice planes once for the frames they serve would take
some 40 µs of the shape's 74 µs build; not built.

A cell can hold several glyphs while drift carries layers past one another. The
glyph renderer draws typeable text in its cell, only the cell's top glyph, the one
typing acts on (`Position.TopGlyphIs` settles a cell holding one entity by its
length and ranks a stacked one). Scenery is drawn where its layer stands at the
frame's moment. A tick steps a layer whole cells, so the renderer carries each
layer on from its cells by the part-cell and velocity the environment leaves in
`Drift` each tick, over the time since the tick (`TimeResource.PaceTime`, the
pacing clock's instant it ran at) and a tick at most: a fast layer moves every
frame and lands where the next tick puts it, and a frame before the tick draws it
in its cells. A line the spawner is still feeding in across an upwind edge
(`Entry`) draws its waiting runes on from where the spawner left them, by the step
its layer took that tick (`Drift.Step`) and, as scenery, its carry, under the
glyphs already there, so text comes on at the edge as it leaves the other. The
layers draw far to near and typeable text last, each over the ones behind it, so
the nearest glyph shows where several are drawn in one cell, and lines of two
depths interleave where they cross. A frame copies every glyph into its layer, so
the copy is a packed 16 bytes and a glyph's kind is its protection alone
(`Position.IsScenery`): 1,460 scenery glyphs over a 200×60 cave draw in 54 µs a
frame where a 40-byte copy and `IsTypeable` took 63 (`BenchmarkGlyphRender`).
A cave's rock and the shared walls riding its scroll are drawn the same way, where
the scroll stands at the frame's moment: the wall renderer carries them on by the
part-column and rate the wall system leaves in `Cave`, at most as far as the field's
columns ahead (`RockField.Ahead`), which come in at the right edge. A rock drawn at
its tick moves 20 times a second at any pace, so 24 columns a second is four steps
of one column and one of two; carried, it moves 24 times a column at a time, and
any pace up to 60 moves a column at a time. Scenery standing in rock or a wall that
blocks spawns, as drawn (`Index.BlocksCarried`), is not drawn: rock and
walls draw first and a glyph prints over them foreground-only, so the text passes
behind them; the sigil renderer leaves out a sigil there the same way, so a particle
passing through rock goes behind it, and a ray stops at it. In truecolor each scenery layer mixes its
type's bright color into the background by `visual.SceneryDepthMix`, so far text
fades as haze, while typeable text keeps its level's color. In 256-color mode a
glyph hue has two console entries, one for dark and one shared by normal and
bright, so only the dark layer stands apart there.

In truecolor the sigil renderer draws decay and blossom as rain (`trailPainter`, a row
of `visual.TrailLooks` each): a bright head, and the cells it passed fading behind it
in `TrailSteps` flat steps. Decay's letters rust into symbols and then specks;
blossom's rise in pink. A step draws its rune anew, which costs the terminal nothing
beside the color it sends. `TrailBare` of 256 particles leave no trail and the rest end
ragged, so a wave, a particle a column, comes in streaks. 256 colors draw the sigil
alone.

- The lit cells live on the renderer in the cave's frame, and outlast the head that lit
  them. Another map or game, a clock that jumped, or a rock field laid or lifted starts
  them over.
- No trail draws beside typeable text, where its rune would read as a letter of the
  word, or in a glyph's own cell, which it would tag `MaskTransient` and so keep out of
  a grayout.
- A falling head is carried on from its tick, as the rock is. One round an orbit is
  drawn along the tick just run: its velocity turns before the next, and carried on it
  ran through walls and off its path.

Live in the kraken region at 240x66 and 60 frames a second, a decay wave every four
seconds, a frame went from 0.62 to 0.73 ms, the sigil layer some 68 µs of it, and the
terminal from 283 to 324 KB/s. A decay wave over text alone sends 222 KB/s for 56, a
blossom wave 137 for 46; eight steps in place of six sent a third more for the trail.

A maze laid with `fade_in_ms` blocks from its tick, and its walls rise from the
ground: `Transient`'s `component.WallFadeIn` names them, and the wall renderer takes
each one's colors as far from the background already drawn there as the fade has
run at the frame's moment, then draws it as any wall, so 256 colors step through
the palette as a fadeout does.

The wall renderer walks the wall store only when what a wall's cell follows has
changed: the store's `Version`, the walls' moves (`Position.WallMoves`), the
scroll's carry and where the view puts the map. Once that has held a frame, the
walk keeps the cells it drew, and the frames after draw them again in its order,
opaque cells a row's run at a time; a view moving every frame costs the walk alone,
and a maze fading in is walked. In play with two bots at 240x66, td's 50,490 walls
took 750 µs of a 1.28 ms frame and take 29 µs of 0.53 ms. `BenchmarkTDWalls` draws
them again in 2.1 µs at 80x24 and 43 at 400x120 where a walk took 330 and 479; in
256 colors a cell is drawn again through the calls that drew it, 599 µs → 244 at
400x120.

### Local and peer cursors

Two renderers rather than one loop, and they answer different questions. The local
cursor answers "where am I, and what am I about to act on", so it takes the color
of whatever it is standing on and follows the local input mode. A peer answers
"where is that player", so it keeps one color per roster slot whatever it stands
on — drawing them the same way would make the two indistinguishable exactly when it
matters, which is when they overlap. `PriorityPeerCursor` sits directly under
`PriorityCursor` so an overlap resolves in favor of the one the player is steering.

`peer_cursor` keeps a participant visible even when it projects no shield or
ember. A Wraith wears the Wraith field round the cell it holds
(`visual.WraithField`): the player shield's radius, pale and cool, its glow
turning every `WraithGlowPeriod`, at the peer blend, its rim green in 256 colors.
The local cursor and the inverted marker read the cell underneath through one
`cellContent`, which picks the cell's top glyph as typing does, so what they show
is what a keystroke would hit.

On a map that steps its cursor (`[map] step`) the local cursor is a walker
instead, a figure three cells each way about its cell: a head, a body in the color
the cell would have taken and legs, six rows of six quadrant pixels in truecolor
(`visual.WalkerRest`, `WalkerStride`) and three rows of glyphs on a console. It
keeps no state but the renderer's: a move within `WalkerHold` keeps it striding, a
stride a `WalkerStrideTime`, its two steps trading places to the left; stopped, it
takes the stride it is in to its end, which is its standing frame. Standing, it
shows a breath in for the first half of every `WalkerBreath`, only one that began
at rest, and its chest's color swells and falls by `WalkerSwell` throughout, the
walk included, so no frame jumps to the next; the swell moves in `WalkerSwellSteps`
steps each way, under 2% apiece, so a standing figure adds 0.5 KB a second to what
the game sends, where a change every frame added 2 (120x40 under tmux).

Peer shield and ember fields keep their owner's color and geometry. In truecolor
they compose at `visual.PeerFieldBlend` (30%) of local intensity over the
existing background, or where nothing drew the lens's black (below) or the theme;
in 256-color they are drawn undimmed, since the console would show a dimmed rim
as black. Ember walks the fixed roster instead of every shield, keeps one heat
cache per slot, and commits its layers in one background write. Its per-cell
work is lookups: the angle of every cell offset
it can visit is tabled once per painter, each radial step of the glow is composed
over the theme background when heat or blend changes, so only a cell something
else painted blends live, and a ring skips the cells its Gaussian cannot light.
The box is clipped to the visible map before any per-frame table is built, and
every cell in it reaches the screen by one offset. The edge is displaced at
`visual.EmberJaggedBuckets` angles (64) and a ring stops at
`visual.EmberRingThreshold` (0.03): against 256 angles and 0.001, the edge
flickers in a coarser pattern, half the lit cells take another color from heat
15 up, and a ring's faint tail, at most 3 levels, is gone. One ember burning from
heat 100 to 0, a third of its cells on a painted background, paints in about
12.6 µs native (16.3 at 256 angles and 0.001) and 35 µs in wasm (45); in a live
frame `:d prof` reads about 23 µs (27), half of it the frame's first paint on
cold caches. A coarser ring Gaussian table measured no gain. Both
field renderers compose peers first and the local cursor last, without sorting
or changing store/slot order. The distinction remains render-only; no
transported state changes.

A shield draws at its own `Radius`, in columns with the aspect's rows, and in its
own `Color` when one is set, its kind's look otherwise (`visual.ShieldLooks`, a
cursor's by polarity). The painter works a radius out once into a quadrant table,
each cell's alpha, glow edge and direction and each row's drawn span and rim run,
keeps the last `visual.ShieldGeometryCacheMax` (8) radii it used, and stops a box
at the map's size, so any radius draws a bounded box; a radius changing every frame
builds a table every frame. In truecolor the local cursor's field is a lens: every
cell it lights starts from black, so a lone shield keeps its full contrast, and any
other field crossing it, a peer's, a drop's or a Wraith's, adds its light there. In
256 colors the rim fits the grid at any radius: it spans from the outermost drawn
cell on each axis inward, takes in each cell whose outward neighbor leaves it, so
the ring closes, and lowers a top that is the axis cell alone onto the row beneath.
`BenchmarkShieldRender`, medians of three alternating runs net of the buffer clear,
native, against the per-kind tables this replaced: one cursor 3.8 to 2.4 µs,
boosting 5.5 to 4.0, in 256 colors 2.3 to 0.6, sixteen cursors 60 to 38, and 32
drops 22 to 14, each round drop drawing 16 cells against the 14 of the old
ellipse; a radius changing every frame paints in 3.1. At the cursor's radius a
peer's field, a Wraith's and a cursor's in 256 colors draw what the tables drew, cell
for cell.

A drop's glow turns once each `LootGlowRotationPeriod` off the game clock. Over the last
`LootGlowWindUp` of its life the rate eases up to `LootGlowWindUpRate` times that:
`ShieldStyle.GlowLead` is the turns the glow stands ahead of its steady one, the rate's
integral over the life its timer has left (`lootWindUp`), so the angle never jumps, and
a console's rim turns by the same angle. The drop's rune beats with it, losing up to
`LootWindUpBeat` of its light once a turn.

### Boosts

The boost renderer draws every rostered cursor's lit kinds from its
`BoostComponent`, a peer's at the peer blend, then the chains this instance holds;
the surge is the shield's own turning glow. A guard, a blade, a quad and a chain's
ring are painted into a field about their cursor, each over the one before, over a
gale's wind and under a sweep's rays, which both run past it: the half-cell samples
out to the farthest any reaches or the map's size, built once for a shield radius, an
aspect and a map (`boostField`) with each sample's distance and its angle in 1/65536 of a turn, and
beside it the shape each kind reads (`guardShape`, `bladeShape`, `quadShape`,
`chainShape`). A frame is then integer arithmetic on those tables, in a few flat
tones a kind (`boostTone`): a shape in flat tones changes a cell only as a tone's
edge crosses it, which is what a terminal is sent. In truecolor the samples land
as `▀` cells over the backgrounds already drawn; a cell whose samples are alike
(`BoostHalfStep`) or faint (`BoostHalfMin`) keeps the glyph it shows on their
mean, and the local cursor's cell is left alone. A letter that stays keeps its own
mask too, so a grayout still grays it (§5). A console draws a tone's own entry as a
whole cell.

A kind's look comes and goes on the game clock, at the pace `visual.BoostLooks` gives
it whatever it was lit for: in on the time since it lit, out on the time it has left,
steady between, so a burn of 100 s opens and closes as one of 3 s does. A burn shorter
than the two shares itself between them.

- **guard**: a glass dome a column past the shield, thin at its middle and thick
  at a bright rim, a glint crossing it. Over its last two and a half seconds cracks
  run out from the cursor evenly all round, branching and branching again, and
  reach the rim as it ends, in a new pattern each time it lights. Nine to thirteen
  cracks straight out clot into a dark disc round the cursor half way, so eight to
  ten run out and their branches double the lines.
- **gale**: a sparse hurricane out to its reach. Each arm is a hint of cloud between
  the letters, over which streaks of pale air wind in along a log spiral, brightest
  just behind an arm's edge, half of them showing faintly between arms, none by the
  shield. A streak is a closed form of the game clock, its number and a hash of the
  life it is in (`drawStreak`), so the renderer keeps nothing of it. The wind moves
  thirty times a second (`BoostGaleStep`): moving with each of sixty frames sent
  half as much again. It opens outward as it lights and thins out as it ends. A
  console draws the brighter streaks alone.
- **blade**: a star of four blades of dense air bent back to points four radii out,
  brightest, at under half opacity, along the edge that leads and thinning toward the
  one that trails, so text reads through it. It fades toward the cursor in
  `BoostBladeFades` steps and is clear at the middle, where the shield shows. The
  leading edge is as deep as a blade turns in a sixtieth of a second, so the edges of
  two frames meet and it turns without strobing. A console draws the leading edges
  alone.
- **quad**: two metal bands across the face of a sphere just past the shield, an
  X whose arms run from a ring round the cursor to the rim, lit from up and to the
  left so they darken as the sphere turns away, near white as it lights, warm five
  seconds on and deep red over its last five, in `BoostQuadSteps` steps. A cyan piece
  runs each band, its pace climbing over the last ten seconds: the two reach the ring
  together, light it as one, run on, and pass behind the sphere unseen. Its cursor's
  tracers take the cyan (`BoostImbue`).
- **sweep**: the ray renderer's `drawRay` with a look of its own, dark beads
  blended in soft-edged running out along every ray, their length and pace in
  columns on screen (`vmath.Ray.Pace`) so they read alike whichever way a ray
  runs; a console draws none, where a bead read as a hole in the ray. A bead's
  place steps a pace on from the last step's rather than by a modulo each step: a
  sweep's frame on a 240 by 70 map, its rays reaching the edges, went from 49.3 to
  45.8 µs in true color and 39.7 to 35.5 in 256 colors (least of 12), the beads
  about 1 µs. In truecolor it comes and goes by tinting each cell a share of the way
  from what it shows to the ray's color screened on it (`sweepCell`), where an
  emitter's ray, screened onto black, darkens as it fades.
- **chain**: links from the cursor as far as the chain is thrown, bright under a
  glint running out, darkening to dust's color as its body comes to rest. While it
  burns a violet ring of links stands just past the shield, a link for each throw
  left, six at most, turning once each `BoostChainRingTurn`, in a background no dust
  glyph has; a console draws the links' middles in `Boost256ChainRing`.

A kind's field takes the frame's moment (`sinceTick`), so it turns between ticks.
The guard's and the quad's shards are `BoostSystem`'s, a spirit scatter in the
kind's `visual.BoostLooks` color. A ray is as many columns across on screen
whichever way it runs (`vmath.Ray.Widen`): a cursor's emitter's and a mount's
stand `RayWidth` or their own, three rows along the columns for five columns along
the rows.

What a frame of one lit kind costs, a frame every 40 ms through its burn on a
cleared 200 by 60 truecolor buffer: the time to paint it, the least of thirty
passes, and the bytes a diffing encoder sends for it (a move a run, an SGR a color
change, the cell). Before are the painters this replaced, which worked each
sample's geometry out every frame, shaded it smoothly and took two allocations;
after take none (`BenchmarkBoostRender`, `TestABoostFramePaintsWithoutAllocating`),
with the sweep turning a third as fast.

```
kind    before           after
guard    39 us   0.9 KB   13 us  0.4 KB
quad     64 us   3.7 KB    7 us  0.3 KB
sweep    85 us  16.3 KB   38 us  9.6 KB
```

The hurricane and the star of air are larger than the star two radii out and the
three crescents they took the place of, and cost more. Beside those on one machine,
a frame of the gale takes 52 µs and 9.4 KB for 16 and 4.0, one of the blade 50 and
8.6 for 12 and 2.7. At sixty frames a second a gale's 10 s send 2.6 MB for 1.8, and
a blade's 3 s 1.35 for 0.45.

## 8. Renderer responsibilities

Concrete renderers should:

1. read the component/resource stores they own while the orchestrator holds the
   world lock;
2. cull by visible map bounds before expensive work, and derive any geometry
   that depends on the map's extent from `PlayfieldViewportRect` rather than the
   viewport dimensions;
3. convert map coordinates through `RenderContext`;
4. select a semantic write mask and explicit blend/channel behavior;
5. derive animation from game time/delta without mutating simulation data;
6. keep reusable scratch buffers/caches on the renderer instance;
7. leave surface flushing and buffer lifetime to the orchestrator.

Rendering must not publish gameplay events or alter components. If a visual
requires durable simulation state, a system should compute/store that state and
the renderer should project it.

## 9. UI and debug projections

The heat bar, indicators, status bar, and cursor are late layers marked as UI
so normal dimming does not make control information unreadable. A heat level
lights `width*level/100` cells over a black track, and the ten segments and
their notches derive from the same division, so a level of 10k ends exactly on
the k-th notch at any width. The status bar
is two rows (`StatusRows`) on every host. The upper one holds the status items in
a fixed priority: session badge, time control, FSM phase, energy, damage
multiplier, each lit boost by name with the time it has left, the surge as `Boost`,
and the metrics, dropped first when space is tight. Energy and
the multiplier take a thousandfold suffix (`status.FormatCount`); the tick and the
whole seconds of the phase timer and a boost, which move as they are read, group their
thousands, and from a billion show three figures of their magnitude beside their
last three digits, `1.23B…890` (`status.FormatTicker`).
Those that fit span the row edge to edge, each in a slot at least its width and
the slots as equal as those widths allow, so an item's edges move when the items
shown change, not when a value grows a digit. The bottom row holds the audio
letter, the mode label, a fixed key cell (`StatusKeyWidth`) with a pending key
sequence or the last one completed, then typed input or the message shown; no
item narrows it, and the keys never share their cells or their time with a
message. A message longer than its room rises onto the items' row while it shows,
as vim's rises over the window, broken after a space or a slash where the rest
then fits the bottom row, so a log path reads whole on a portrait phone. While a
keyboard covers a touch host (`StatusCovered`), the row keeps its input and
messages to the left half the host repeats above the keyboard. A
message has a kind (`parameter.StatusKinds`): a notice, a wait's progress, a command
typed, a refusal, an alert, a server's announcement or a scenario's goal; a
scenario names its own (`MetaStatusMessagePayload.Kind`), a notice unless it says,
and an alert where it names an announcement, which is its server's alone.
The newest replaces the one shown, except that a lower kind does not displace an
alert younger than its minimum or an announcement while it shows, and each leaves
after its kind's wall time. An announcement, its server's word, reads in orange
(`visual.RgbStatusAnnounce`), and for its first `StatusFlashDuration` a band
crosses it start to end in each `StatusAnnounceSweepDuration`, through yellow to
green at its middle and back to the text's color `StatusAnnounceSweepReach` cells
either side (`announceBand`): blended in truecolor, which an emulator in 256
colors shows as the steps of xterm's cube, and on a text console the three entries
in turn. Typed input takes the line, so the announcement then rides the items' row,
and a new game's clear leaves it. A goal is
held apart (`Held`): the bar shows the message, else
the prompt a game waiting for its start stands with (`RenderContext.Prompt`),
else the goal, until the next goal or a new game; under the start screen, whose
button asks, neither. Its
colors come from one palette per color mode: the theme's in truecolor, and in an
emulator in 256 colors through xterm's cube, labeled 256; on a text console fixed
entries, each apart from the items beside it and with the text that reads best on it. The audio state is a letter: X muted, S sfx, M music,
O both; it is absent without an audio engine.

The start screen (`StartScreenRenderer`) is the terminal's and the desktop
window's: while `RenderContext.StartScreen` holds it covers every row above the
status bar, the logo at the center two fifths of the shorter side and the prompt
under it on a button, the site's colors in truecolor and console entries in 256
colors. An emulator's mark and button keep the site's colors through xterm's cube;
a console's fonts lack the half blocks that round it, so there it is the label in
bright white framed in bright blue double lines, which fonts without them draw single. The status bar keeps its line under it and leaves its items' row clear;
`RenderStatus` draws it too, on every host, for a joining run until its session's
world is installed (`App.joinScreen`): its button while the join waits for its
press, none once pressed (`StartBoot`), and the join's lines under it
(`StartSteps`). Where that join's
game keeps a place for the run (`StartIdentity`), a small round button stands
under the prompt's, a red `!` in a yellow ring as the page's is, and its window
over the middle while it asks (`StartAsk`): the title, what a reset does and its
two buttons. One function lays every part out, `render.LayStart`, which the
renderer draws by and a click is read by.

The launch's steps still running (`StartSteps`) stand a row each under the
buttons after a gap, a join's lines in their place: a scenario link's files as its
text, what a join's session plays and where its scenario came from, and the sounds' render
as a bar of `StartStepBar` cells beside its percent, the text and percent alone
where the bar does not fit. Before the run is built the launch draws the same
screen as its boot page (`StartBoot`, `app.boot`), on its own buffer. It lays the
screen out with a button but draws none, so the mark stands where the run's start
screen draws it.

The relative row and column gutters number only the rows and columns the
playfield covers and mark the rest with the void color, so the chrome agrees
with the margin it borders rather than numbering cells no motion can reach.

The overlay renderer adapts help/about/telemetry/console content into buffer cells. Help
and telemetry draw with the game live and allocate nothing a frame: `tui` draws a
box's edges as runs of cells, not a string per edge, which took fourteen telemetry
cards in a 160×50 window from 30 allocations (3.9 KB) a frame to none and from
149 to 122 µs; a card's title, under 32 bytes and not escaping, never allocated.
`tui.TextFieldOpts.Border`'s zero value is `LineSingle`, a box three rows high, so
a one-row text field, as the menu's, passes `tui.LineNone` or draws nothing. The
about window draws the lixen mark from its shape (`logoCells`): in truecolor as
quadrant glyphs fitted to anti-aliased samples (`ascimage.FitQuadrant`), as an
emulator in 256 colors does too, on a text console as whole blocks in the entry
each cell mostly shows. The console is a band across the screen right above the
status bar, `ConsoleShare` of the rows above it with `ConsoleMinRows` at least,
under a rule with its title and the widest key hint that fits. A row starts with
its message's local time (`ConsoleStamp`) and wraps under its text, colored by
kind (`visual.RgbConsoleKind`, `visual.ConsoleKind256` on a text console): input
teal, refusals salmon, alerts yellow, announcements the orange the bar showed
them in, the rest as the bar.
`GameContext` keeps the last `ConsoleHistory` messages, a repeat of the newest
counted on it (`(x3)`), and the renderer wraps them, and splits a count from its
text, only when one comes or the width changes: a frame of 24 rows allocated
9,072 bytes in 49 allocations while it split each row, and 80 in one since. Flow
debug can show a target group's flow field or route graph and is controlled via
`:flow [group]` and `:graph [group]`, and `:machine` labels each body a behavior
machine steps with its state and progress
([Behavior machines §3](machine-design.md#3-hosting-a-machine)). Debug layers are
part of the normal pipeline but are visibility-gated.

## 10. Patterns and image-derived assets

`internal/pattern` is the one path from a terminal image asset into the game. It
converts a dual-mode `.aimg` into wall cells, which `WallSystem` spawns as one
composite wall: simulation spawn data, not drawn by bypassing the ECS/render
pipeline. Or it decodes one into a `Picture`, its samples two by two a cell, which the
vision renderer scales to a vision's circle (§7).

Ascimage (`lixenwraith/ascimage`) converts, prints and views images and owns
the `.aimg` format. The external terminal/color
modules own general terminal and RGB primitives; vif retains only
game-specific asset interpretation and layering.

## 11. Adding a renderer

1. Implement `render.SystemRenderer` under `internal/render/renderer` and keep
   its world dependency read-only.
2. Add an explicit priority or reuse a deliberate shared priority, and declare
   the new priority's side in `RenderPriority.ClipsToPlayfield`.
3. Register the constructor in `internal/manifest/definition.go`.
4. Run manifest generation.
5. Select/test truecolor and 256-color paths, including foreground/background
   palette attributes. A 256 path names console entries (`visual.Con*`), draws
   what the console cannot blend as solid cells past
   `visual.Effect256Threshold`, and keeps to glyphs every console font has
   (`TestConsoleGlyphsAreInEveryConsoleFont`). A truecolor glow that steps its
   background a few levels a cell calls `SetCoarseBg(true)` (§6).
6. Verify behavior under camera cropping, centered small maps, terminal resize,
   pause, grayout/dim/strobe, and overlapping fields.
7. Check that the surface flush remains outside the world lock and that no
   renderer retains store pointers across frames. One that keeps cells lit from frame
   to frame starts over at a new game, which the pacing clock does not rewind for, and
   moves them with the cave (`trailPainter.draw`).

A bench that reuses one `RenderBuffer` calls its `Clear` each iteration, as a frame
does, or `KeepExact`'s rects pile up as bytes with no allocation behind them. A
painter reached through a table of funcs takes the frame it is handed to the heap
every call: call it by name, and hold the count with `testing.AllocsPerRun`. A bare
`engine.NewWorld` draws in 256 colors, as an emulator, `ColorMode`'s zero value.
Measuring a renderer is [Development §14](development.md#14-measuring).

## 12. Source map

| Concern | Primary source |
|---|---|
| Orchestration and the frame sink (`Surface`) | `internal/render/orchestrator.go`, `interface.go` |
| Context/transforms | `internal/render/context.go` |
| Replay presentation and pan | `internal/app/play.go` |
| Buffer/finalization | `internal/render/buffer.go`; coarse backgrounds in `color.go` |
| Text-console palette and quantizer | `internal/render/console.go` |
| Color mode selection | `internal/app/presentation_terminal.go` |
| Blending | `internal/render/blender.go`, `color.go` |
| Layer priorities and clip classification | `internal/render/priority.go` |
| Rectangles and clipping geometry | `internal/render/rect.go`, `context.go` |
| Visual constants/masks | `internal/parameter/visual/*.go` |
| Concrete projections | `internal/render/renderer/*.go` |
| Registry | `internal/manifest/definition.go` |
| Image conversion/patterns | `lixenwraith/ascimage`, `internal/pattern` |
