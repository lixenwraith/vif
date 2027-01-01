# Gameplay Design

vif combines vi-style text navigation with a real-time typing and
survival game. This document describes the current mechanics as implemented.
Key bindings and parser details are in [Input and modes](input-and-modes.md),
while campaign sequencing is authored through the state machine described in
[FSM and configuration](fsm-and-configuration.md).

## 1. Core gameplay loop

```mermaid
flowchart TD
    Navigate["navigate like vi"] --> Type["type or delete glyphs"]
    Type --> Resources["change heat, energy, and boost"]
    Resources --> Defend["shield and weapons affect hostile species"]
    Defend --> Rewards["collect nuggets, gold, and loot"]
    Rewards --> Escalate["FSM advances encounters"]
    Escalate --> Navigate
```

The local cursor is both the player's text-editing position and the player
combat entity. Movement is discrete on the character grid. Hostile species,
projectiles, and effects may keep higher-precision `float64` kinetic state but
are projected back into the same grid for collision and rendering.

The embedded campaign, `fighter`, is endless rather than a fixed sequence of
levels. Typing drives the resource economy, drains supply the first hostile
pressure, and kill counters let the FSM introduce composite encounters. The
author may replace that progression entirely with external TOML configuration.

## 2. Cursor and player state

The world starts with an empty, 16-slot cursor roster. Every shipped scenario's
boot state requests a cursor (the campaign, `blank` and `td` at the map center,
`recall` below its buttons, `armada` on the bottom row but one), and a joining
participant's lands where that request placed its own; `CursorSystem` places it on the
nearest free cell and attaches cursor, view, protection, ping, energy, heat,
shield, boost, weapon (holding the innate gun) and combat components, or under a
`[map]` with `cursors = false` the cursor and protection components alone: an
off-map cursor that only holds its player's slot. Under `cursors = "fixed"` a
cursor is equipped whole but stands where it spawned: no key, pointer or touch
moves it, and neither it nor its crosshair is drawn. Under `[map] step` it walks
that map's blocks alone, a block a press of a motion key. Each cursor owns an independent
copy of that state. A roster slot records whether this instance or a remote peer
drives the cursor and, for a bot, which participant holds it. One selected local
slot receives this instance's input and anchors the camera/UI.

Ordinary startup spawns one human-controlled local cursor. With `-host` and
`-join`, the startup gate assigns up to `parameter.MaxPlayers` slots and every
world creates the same roster in slot order, with one locally controlled cursor
and the rest remote. The boot script's initial heat and energy values are a
template applied to every admitted cursor, not only slot zero.

| State | Meaning |
|---|---|
| Position | Text cursor, player collision point, weapon origin, and camera subject. |
| Energy | Signed resource whose nonzero polarity activates the shield and colors attacks. |
| Heat | Bounded typing momentum; excess becomes overheat and can trigger a burst. |
| Boost | Seven timed kinds, any lit together: the surge typing and kills earn, the guard a cursor is placed in, and five its loot lights; see [Boost](#boost). |
| Shield | Elliptical defensive/collection area active whenever energy is nonzero. |
| Weapon | Charge counts, orbiting indicators, and independent cooldowns per weapon kind; see [Combat and weapons](combat.md). |
| Ping | Crosshair, and the bounds Visual mode moves within and edits while the shield is active. |
| Combat | Player ownership/type and hit-point metadata used by the combat matrix. |

Cursor entities cannot be destroyed through ordinary gameplay because their
protection mask is `ProtectAll`. `CursorSystem` owns explicit despawn. A game
reset (`:n` or defeat) clears the world but keeps the roster's membership, and
the boot state's spawn request rebuilds every slot from it; a map setup keeps
cursors and moves each into the new bounds.

## 3. Typing rules

Insert-mode character input emits a character event at the cursor cell.
`TypingSystem` selects the cell's top glyph, the one drawn over any scenery, and
validates the rune. `Position.TopGlyphAt` picks it, passing over scenery (§9): a
Shared glyph (a gold member) before a player glyph, then the nearer drift layer
(bright, normal, dark), then the lower entity ID. Motions, search, motion markers
and bots look through scenery by the same test, `Position.IsTypeable`. A check of
what a cell holds, a lesson's notes among it, reads `Occupants` instead.

```mermaid
flowchart TD
    Key["typed rune"] --> Cell["glyph at cursor?"]
    Cell -->|no or mismatch| Error["error flash, heat loss, boost reset"]
    Cell -->|standalone match| Reward["boost, heat, energy effect"]
    Cell -->|composite match| Order["is the member due next?"]
    Order -->|yes| Reward
    Order -->|no| Error
```

A correct character:

- lights the surge for 0.5 s, or adds 0.5 s to one that burns ([Boost](#boost));
- adds one heat, or two if the surge burned before the key;
- changes energy according to the glyph color and current heat;
- increments correct-input and streak metrics;
- blinks the energy meter in the glyph's color, removes the glyph, and moves the
  cursor one cell right when the map edge permits, or, from a composite's member,
  to the member due next.

A typing error, including a key on a cell with no glyph or only scenery, flashes the
cursor, removes 10 heat, puts the surge out, plays the error sound, increments the
error metric, and resets the streak.

For composite text, the member due next is the first in its header's member table
that still lives (`TypingSystem.nextMembers`), and the keystroke that takes it sends
the cursor on to the one after, past a member already gone. A gold sequence's
table runs along its line from the left end, or the top, so a row reads left to
right and a line laid along a maze's corridor is typed round its bends. Gold
members use the universal heat and surge reward but omit normal color energy
conversion; the FSM owns the completion reward.

Delete operators are spatial actions, not simulated keystrokes. Characterwise
ranges clamp X on their first and last rows, linewise ranges cover every glyph
on selected rows, and a block, Visual's bounds, the columns between its ends on
each (`DeleteRequestPayload.Covers`). Glyphs with `ProtectFromDelete` survive.
Deletion gathers targets before publishing a batched death request, avoiding
mutation during store iteration.

The other edits score nothing either: no reward, heat or streak, and no error
where they reach no glyph. Each reaches the glyph drawn in a cell when it is the
player's and unprotected (`Position.EditableGlyphAt`).

- **Retype.** `r` and `~` retype a row's glyphs as the text a request names
  (`EventGlyphReplaceRequest`), a space leaving its cell as it is.
- **Yank and put.** A yank reads each glyph's rune, color and level, and a put
  lays them as they were (`EventGlyphPutRequest`) in each cell that holds no
  typeable glyph, wall or rock. A put glyph is an ordinary one: typing it scores
  as its color and level do, so a put can copy text worth energy; no default
  key puts ([Input §3](input-and-modes.md#3-normal-mode-grammar)).
- **Undo.** A change taken back is the same requests the other way: a delete
  undone is a put of what it took, a put undone a delete of what it laid, a
  retype undone a retype.

## 4. Glyph production and decay

`GlyphSystem` pulls blocks from the immutable content corpus and places their
lines in free map space, each on its own, or, where the scenario's `[content]
blocks = true` asks, a block whole on consecutive rows from one column, rows no
other glyph holds with an empty one each side, so `%` finds a bracket's pair in
its block; a block no slot holds is passed over, and drifting glyphs enter line by
line. It spawns only blue and green: each block takes the
type and level (dark, normal, bright) least represented on the map, ties drawn at
random. Red comes from decay, and gold marks gold members. A glyph's energy
depends on its color and the typist's heat; its level sets its brightness, its
drift layer (§9) and its dust lifetime.

Spawn pacing adapts to screen occupancy: sparse maps receive text faster while dense
maps sharply reduce new placement. Occupancy and the type and level census count
only the kind being placed, scenery under a scenery drift (§9) or typeable text
otherwise, so each keeps its own fill where both stand, and of scenery only what
shows: text passing behind rock or a wall fills nothing. Placement needs at least one
cursor, excludes a region around every cursor, passes over a body that takes what it
covers, a Kraken's or a Devourer's (`Position.Devoured`), as gold, nuggets, still
drops and the bodies species stand do, and retries only a bounded number of
positions. While a glyph drift is active, a new line enters across an upwind edge,
each drawn in proportion to the drift crossing it: across a side a rune at a time as
its layer makes room, the last rune first from the left, and across an end a whole
row at once. It starts at free cells where no line of its level is still entering,
as far past the edge as its layer stepped last tick, so it first shows at the edge.
Each rune takes its cell as the drift carries a glyph there, past other glyphs and,
as scenery, behind rock and walls, where typeable text leaves a hole. What is still
to enter is dropped once the drift stops or turns or the spawner is switched off.
The spawner reads the drift from the environment's published status and each layer's
step from `Drift`. A drift faster than `DriftFillSpeed` (10 cells a second) shortens
the spawn interval in proportion, as it carries text off the map that much sooner.

`ParticleSystem` selects dust, decay or blossom rules from
`ParticleComponent.Behavior`, and everything that differs between them is one row of
its profile table. A wave (`EventParticleWave`, across the map or one button's
columns) drops decay from the top edge or raises blossom from the bottom. Decay
lowers the level of each Player-domain glyph it enters; a dark blue glyph becomes
bright green, a dark green one bright red, and a dark red one flashes away; it also
destroys nuggets. Blossom raises a glyph's level up to bright and is spent on a red
glyph, which flashes away. A decay and a blossom that meet annihilate. Both respect
`ProtectFromParticle`, die on walls that block particles and on bounds, and have no
lifetime. In truecolor each leaves a trail that touches nothing ([Rendering
§7](rendering.md#7-layer-inventory)). Every decay particle orbits the nearest Kraken
while it spins or charges, entering with a kick in its spin; with no anchor left it
drops straight down at fresh decay speed. Every blossom circles the viewed cursor
while its gale burns ([Boost](#boost)): 1.5 to 16 columns past the shield, the way the
wind turns and the inner the faster, following the cursor and bouncing off walls and
the map's edge where a free one dies; as the gale ends it rises again.

A behavior's profile holds an orbit for each anchor kind that pulls it: the cursor
for dust, that cursor while its gale burns for blossom, a Kraken for decay, and a
vortex's button for all three. A vortex (`EventParticleVortex`) turns every Player
glyph not hidden in rock or a wall (§9) into particles of the behavior it names, as a
Kraken turns what it covers into decay, and for its duration holds all of that
behavior in a ring just clear of one button, round at the button's proportions; then
decay falls, blossom rises and dust returns to the cursor. A vortex orbit is damped
hard, since it draws particles from across the map.

Dust is what glyphs become: a drain crossing a normal or bright glyph, a dust-all
request (`:dust`, each gold round of a quasar encounter, a gold sequence destroyed
in `main`, or two storm circles colliding) converting every loose glyph while dark
ones flash away, and special fire (§7), which converts dark ones too; a glyph hidden
in rock or a wall carries none, since dust born there would stay. It orbits the
local cursor while that cursor's energy is nonzero and it is not fixed where it
spawned (§2), drifting as thrown otherwise, bounces off walls and bounds,
nudges the drains it crosses, and lives 2, 4 or 8 s by its glyph's level through
`TimerComponent`, fading a level each time its remaining life drops below the lower
level's lifetime. All three behaviors share one deterministic Player-domain RNG
stream. Flash, fade, splash, marker, explosion, and motion-marker systems are
transient feedback rather than durable text state.

## 5. Energy, heat, boost, and shield

### Energy

Energy is signed. Positive and negative values are both useful: either polarity
activates the shield, while attack color/polarity derives from the sign.

| Delta class | Rule |
|---|---|
| Reward | Increases absolute magnitude without crossing through zero. |
| Penalty | Converges toward zero, stops there owing the rest (below), and is multiplied by the cycle damage multiplier (`energy.damage_multiplier`). Boost or ember can block it. |
| Passive | Converges toward zero and clamps, but bypasses boost/ember protection. |
| Spend | Converges toward zero and may cross it, taking nothing at zero; used by explicit player actions such as jumps. |

Energy loot and lightning energy drain are rewards, so both grow the current
magnitude: positive energy rises and negative energy becomes more negative.
At exactly zero no polarity remains, so the next reward establishes positive
polarity; a shield drain that first stops negative energy at zero can therefore
look like a reversal when a later reward arrives, but the reward did not cross zero.
Nugget and gold jumps spend 1% and 10% of the current magnitude, respectively;
from either polarity they converge toward zero, a share of no energy is none, and
only an oversized fixed spend crosses zero in one change.
Glyph changes remain signed by color and can move energy across zero.

No damage is dropped at zero. A drain's energy past zero is owed, and so is a bare
hit's heat past zero, as heat and as energy at the hit's drain to its heat
(`EnergyComponent.Owed`, `HeatComponent.Owed`, `player.<n>.{energy,heat}.owed`). A
gain, a glyph's included, pays what its own kind owes before it raises energy or
heat, so a tick's hits and gains settle as their sum whichever applies first, and a
defeat lifts only for a gain larger than what stands behind it. Owed is never
negative and stands only at zero; a set clears it, and a cursor its heat or energy
still stands for owes nothing at its next tick, so a shield's drain never reaches
heat. A defeated cursor keeps it for the gains its defeat waits on
([Multiplayer §3.1](multi-player.md#31-ordinary-and-barrier-bound-crossings)).

Blue, green, and red glyphs start with different signed base values. The energy
system adjusts the actual change with current heat, so the relationship is part
of the live resource economy rather than a fixed reward table. The cycle damage
multiplier rises by one, a penalty's whole base again, on each
`EventCycleDamageMultiplierIncrease` (every storm kill in the campaign: x2, x3 and
on) up to `parameter.DamageMultiplierMax` (`x1.0M`), where it holds, and survives
encounter changes; a game reset or `EventCycleDamageMultiplierReset` returns it to
one. Shield drains and what a bare hit owes in energy are the only penalties the
game produces, so an unshielded hit's heat loss is not multiplied.

### Heat and ember

Heat is clamped from `0` to `100`. Positive additions beyond the cap accumulate
overheat. Reaching the overheat threshold, `100` more, emits a heat burst, flashes
the meter, and activates the ember phase. A set (`:heat`, `EventHeatSetRequest`,
`EventCursorArmRequest`) takes up to `200`, the excess over `100` as overheat; it
never bursts, the gain that fills overheat does. Ember decays heat periodically and
protects ordinary energy penalties while active. A heat penalty also clears the
overheat accumulation. A scenario lights or puts out the ember with
`EventCursorArmRequest`, which sets heat and energy too, or alone with
`EventHeatEmberRequest`, as one that answers the burst its own way does, and an
ember that burns its heat out crosses `EventEmberSpent`, which a scenario can time
a turn by.

Special-attack heat spending consumes overheat before current heat without
resetting the remaining overheat or triggering the penalty sound.

A cursor's burst meter, apart from overheat and its burst, fills by one for each
heat the cursor gains and each hit its shield takes, up to 100
(`HeatComponent.Burst`, `player.<n>.heat.burst`); only a scenario spends it,
emptying it with `EventBurstSpendRequest`, as `magic` does for a death wave.

### Boost

A cursor carries seven boosts, each lit or out on its own time and any of them
together (`component.BoostSpecs`, `BoostSystem`). A grant lights a kind for the
kind's time, and one taken while it burns starts that time over; the surge alone
burns longer instead. A cursor's owner lights and ages its boosts, and they reach
every instance with the rest of its state.

- **surge**: the reward of typing and of kills. A correct character or a species
  kill credited to the cursor lights it for 0.5 s, or adds 0.5 s while it burns.
  Combat systems retain the last damaging cursor on the target, and fatal species
  lifecycle paths publish `EventSpeciesKilled` carrying that credit; the kill
  reward waits for the confirmed kill, never a predicted one, and lifecycle deaths
  or unowned attacks carry no cursor and grant none. A typing error puts the
  typing cursor's out. While it burns, the per-character heat gain doubles and
  ordinary energy penalties are blocked; passive drain and explicit spends remain.
  Under a stepped shield ([Shield](#shield)) a kill earns none.
- **guard**: 3 s of glass a cursor stands in as it is placed. No hit lands on the
  cursor, through its shield or bare, and it fires neither main nor special; the
  glass cracks toward its end and bursts in shards.
- **gale**: 10 s of a hurricane about the cursor, as wide as the largest circle the
  map holds (`component.WindReach`), its five spiral arms turning once in 6 s. A
  body an arm's edge passes is thrown out and along the wind, unhurt and by one arm
  no more than once in half a turn, at 110 cells a second by the shield, falling to
  40 at the reach, 15% either way, over the cube root of its mass, so a drain flies
  where a Kraken is shoved, and takes no throw within 250 ms of its last. As the
  gale lights, a front runs from the cursor to the map's farthest corner in 0.8 s
  and turns each loose red glyph it passes to blossom; an arm turns those that
  redden later, anywhere on the map. While the gale burns every blossom circles the
  cursor ([§4](#4-glyph-production-and-decay)).
- **blade**: 3 s of a star of four bent blades of dense air turning about the cursor
  once a second: one body out to 1.9 shield radii, then four blades bent back to
  their points four radii out. A blade takes every hit point of what it touches, a
  boss's too, and of an ablative body only the cells it touches; a warded body stands.
- **quad**: 10 s of the cursor's weapon damage four times over. Each hit of the
  families it scales (tracer, lightning, explosion, missile, pulse, bullet, ray)
  carries the scale it was fired under; its bands cross the shield in an X about a
  ring round the cursor, and burst in shards as it ends.
- **chain**: six throws 5 s apart, the first as it lights, burning 25.65 s until
  the last throw's chains fall. A throw is a chain at each drain and each unshielded
  quasar, swarm, snake head and eye within 160 columns, the nearest 32.
  Out in 200 ms, it bites its body once for 10 hit points, all a drain holds, and
  holds what lives and draws it over 450 ms to a ring two shield radii out, a nearer
  body out to it and a farther one in, then falls as dark dust, which special fire
  detonates as it does any dust. While it burns its cursor wears a ring of violet
  links, one for each throw left, six at most.
- **sweep**: 3 s of six rays turning once in that time from the cursor to the
  first wall, three columns across on screen past the shield whichever way they
  run. A ray kills as a blade does, what it passed over between two ticks too.

A kind lights from its loot ([Species loot](#species-loot)), from
`EventBoostActivate` naming its `kind`, for a `duration` of its own when one is
given, and from `:boost <kind> [seconds]`. `EventBoostTuneRequest` sets what a
kind's next grants light, its `duration_ms` and, for the quad, its `scale`, up to
64, and the `attacks` it multiplies, until a reset returns each kind to its own:
`:emit BoostTuneRequest { kind = "quad", scale = 2, attacks = ["tracer"] }` tries
a balance in play.

### Shield

The shield activates whenever energy is nonzero and deactivates at zero. A hit or
gain moving energy across zero raises or drops it in its tick's settle, so the next
tick's hits find it as the settle left energy. It is round on screen about the cursor, its radius in columns and the rows the cell
aspect makes of it (ten and five on a terminal), not a rectangular grid range. It:

- turns hostile hits and contacts into energy drain instead of heat loss;
- collects nuggets and picks up gold (loot is collected within two cells of its
  owner instead);
- supplies the bounds Visual mode shows, moves by and edits;
- drains 1% of current energy every second as passive drain.

A shield with a `Step`, which a magic square gives its cursor's, counts its energy
down in steps of that many: it takes the color of the steps it holds
(`visual.ShieldRamp`, red, its danger, up to light gray), drains none passively
and takes no reward, and its cursor's kills earn no boost. One `Raised`, as a
square's defense raises it while its boost holds, stands with no energy.

Because passive drain converges to zero, keeping a plain shield active is never free.
The drain interval starts when the shield does, and its age
(`ShieldComponent.DrainElapsed`) travels with the cursor, so an install keeps the
interval where it stood. `energy.passive_count` and `energy.passive_drained` tell a
drain that has stopped from one that is working and being outpaced. Collision
behavior still varies by attacker through combat/species profiles.

## 6. Collectibles

### Nuggets

Each participant has at most one personal nugget, which only its own cursor
collects or jumps to. When absent, `NuggetSystem` draws up to `NuggetMaxAttempts`
cells once the one-second spawn interval is over and stands one on the first that is
empty, out of reach of that cursor's shield and off its rows and columns, and clear
by `BodyExclusionX` columns and `BodyExclusionY` rows (4 and 2) of a body that would
take it, as a Devourer's walls would a second on. A field too tight for that takes
the best cell drawn past the cursor's exclusion, clear of the body before off the
cursor's lines, so a spawn waits only where nothing is free. A beacon periodically
converges materialize beams on it, in the nugget's color and shorter than a spawn's.

A nugget is collected by exact cursor overlap or by entering the active
shield/ember collection ellipse. Collection adds 10 heat. `Tab` jumps to the
nugget and spends one percent energy when a target exists.

### Gold sequences

A gold encounter creates a protected, bright, 10-character alphanumeric
composite. It lasts 10 seconds and is typed in its line's order (§3), or picked
up by a shield. Gold members resist deletion and particle effects and no weapon
reaches them, but any species body covering one destroys it, as a wall or rock
landing on one does, and the breach ends the sequence as destroyed. No body is
spared the rule, a drain drawn to the shield at work, a tower's eye on its way
and a runner included: reaching the gold first, and holding a body off it, is
the player's to do.

- **Where it lies.** A spawn request with no payload lays it on a free row. One
  naming a maze's cells, `EventGoldSpawnRequest { cell_width, cell_height }`,
  lays it along the middle row and column of the blocks the maze left open
  (`GoldSystem.findLane`): from a drawn block a walk steps to an open neighbor,
  one way across and one way up or down for the whole line, so it bends with
  its corridor and never doubles back. It turns where its way is closed, and
  one time in three round a corner that stands; with the block between its two
  ways open too it goes straight on. Of a block's four walks a line along one
  row is laid before one that turns or runs down, so where the maze is gone the
  sequence lies as a row. Ten cells are cut from the line at a drawn place, from
  a block's edge to another's, clear of every cursor's spawn exclusion, and read
  from the left end, or the top. With no lane that long the spawn fails, and
  the scenario asks again.
- **Pickup.** Each member carries 0.5 s of pickup time (`GoldPickupTime`,
  `GoldComponent.Left`). A cursor works on the members it covers as it collects
  a nugget, under its shield or its ember or on its own cell, so a bare cursor
  reaches one: each tick its owner splits the tick evenly among them and crosses
  the work (`PickupSystem`, `EventGoldPickup`), which every instance takes off
  their time left. A member with none left is picked up, as a typed one is taken.
  One shield over a whole row takes it in 5 s; every cursor's work adds up; a
  member keeps what it lost when the shield leaves, whitening as its time runs
  down, no dimmer at any step; and typing still takes a worn member whole.
  Pickup pays no heat or surge of its own.
- **Ends.** Completion, timeout and external damage emit `EventGoldCompleted`,
  `EventGoldTimeout` and `EventGoldDestroyed`; `EventGoldCancel` removes the
  sequence silently. A sequence whose header went with no member's loss to
  report it, a map cleared or shrunk under it, ends destroyed as well
  (`GoldSystem.Update`). A completion is raised once for each cursor that typed or
  picked up any of it, in slot order, naming that cursor, so a scenario that pays
  the cursor a completion names pays every one of them in full. The Gold system
  cleans up the composite, but the FSM decides what completion earns.
- **Cue.** While the cursor an instance looks from covers a member, the sequence
  sounds and its countdown flashes; another player's work on it does neither here.
  A hum sounds toward the nearest member, and over it the hum's root and octave
  again from a root 4 Hz sharp, so each beats with its own. Both climb a fourth as
  the least time left under the cursor runs out, back down once the members under
  it are gone; both are drones ([Audio](audio.md)) and fade within a few tenths of
  a second as it leaves. The countdown, white till then, turns from yellow to a
  darker yellow and back, 1.2 times a second at first and 7 as the time left on
  all the members together runs out, and is white again the tick the cursor
  leaves. A completion sounds a coin at the sequence on every instance.

`Shift-Tab` jumps to the first remaining gold member and spends ten percent
energy. A spawn request while a sequence runs is answered with that one
(`EventGoldSpawned`), so a region can adopt it. In the embedded campaign a
sequence outlives the handovers between `main`, quasar and storm, the monitor pays
every completion heat and energy wherever it ends, and the Kraken, Devourer and
tower setups cancel it; the Kraken's maze and the tower's then lay sequences of
their own along their corridors (§10). The quasar's and the storm's stand back to
back, the next asked for as one ends, however it ends. Only completion pays: a
sequence a species destroys dusts every glyph in `main`, as every end of a quasar
round does, which makes gold worth something to a player who never types it; the
storm breaks its own often, and the end of one dusts nothing.

### Species loot

Once a kill is confirmed, it rolls its species' drop table, ordered tiers each
dropping at most one of its entries, for each cursor this instance simulates. A
code species rolls its table in `internal/profile/loot.go` unless the scenario
declares one of its name, and a data species the table its program's `drops`
names; a table a scenario marks for players' kills rolls only when a cursor dealt
the fatal damage. A unique tier skips weapon loot the cursor holds at full charge,
a gun on an upgrade path at its last level, and any loot it already has on the
map; when it skips every entry, their fallback counts add to the drop of each later
non-unique tier, and a tier that rolls and misses adds none. Pity improves repeated
misses: an entry's chance grows by as much again for each roll in a row it misses,
on streaks a table keeps for each cursor, every species rolling it sharing them,
until the game starts over. Each instance rolls its own, so a test of a kill whose
drop is below certain shoots until the table's pity makes it certain (`cave`'s U
within two kills), and counts a kill's drops as the loot new since it, since
earlier drops may still be flying (`internal/app/cave_test.go`). Drops burst away
from the death point, then home using direct line of sight or a flow field and
collect near the player; a table marked `still` drops loot that stays where it
falls, or near it where a body would take it there, neither bursting nor homing.

A drop belongs to the cursor it was rolled for and only that cursor can collect
it, so both halves of the route are the owner's: the line of sight is tested
against the owner, and the fallback flow field is a private one seeded from the
owner's cell, not the shared field over every cursor. A drop that lands beside
another participant still goes home; one walled off from its owner comes to rest
where it is. A wall that lands on a drop pushes it to the nearest free cell, and a
drop with none left on the map is lost.

A boost's drop left still, as a runner's is, lies 10 s (`LootSpec.Life`), a scenario's
own kind that lights a boost as a code one; one flying home, and any other kind's drop,
never runs out of time. Over its last 4 s its glow turns faster and faster, to 3.5 times
its steady rate, its letter beating once a turn, and one still uncollected then blows up
where it lies: a fireball in the drop's own colors, and on every target within 13 columns
five times what a special-fire center deals (§7), a lit quad multiplying that, credited
to the drop's owner. It costs no heat and hurts no cursor. Collected on its last tick,
the drop still lights its boost. A Devourer takes a still drop its flesh covers, in a
flash; one flying home passes over it.

| Loot | Rune | Collection effect |
|---|---|---|
| Rod | `L` | Adds a rod charge/orb. |
| Launcher | `M` | Adds a launcher charge/orb. |
| Disruptor | `P` | Adds a disruptor charge/orb. |
| Turret | `B` | Adds a turret charge/orb. |
| Emitter | `R` | Adds an emitter charge/orb. |
| Gun | `T` | Adds a gun lane per direction, up to three, or on a scenario's path its next level. |
| Heat | `H` | Adds the configured heat reward (currently 10). |
| Energy | `E` | Adds the configured energy reward (currently 10,000). |
| Gale, blade, quad, chain, sweep | `G` `K` `Q` `C` `S` | Lights that [boost](#boost), over again while it burns. |

Weapon loot is lettered for its attack: lightning, missile, pulse, bullet, ray,
tracer; boost loot for its kind, the blade a knife's `K`. A scenario adds kinds of
its own, each a rune with its color and its shield's and a reward, one charge of a
weapon, an amount of heat or energy or a boost lit, and tables naming them
([FSM reference: Loot](fsm-reference.md#loot)). Each code species' table ends in a
tier of one or two boosts, rare from a swarm or an eye and likely from a boss; a
scenario's `withheld_loot` leaves kinds out of the code species' tables, so its own
tables alone drop them, as `fighter`'s runners alone drop the boosts (§10). The
exact tier rates are gameplay balance data in `internal/profile/loot.go`;
documentation does not duplicate every rate because those values are expected to
change during tuning.

A scenario rewards an encounter with an event drop instead: `EventLootSpawnRequest`
places one kind at a cell for every cursor the instance simulates, with no roll,
and each drop homes on its owner as above unless `still` keeps it at its cell;
`return_ms` brings one collected back to its cell that long after, a small
countdown in its color standing by the cell meanwhile, so a cursor still on it
collects it again; no life runs out on such a drop. No species drops the gun; the campaign's tower victory drops one at the
tower. Like any FSM entry action, the drop does not replay on an instance a
correction moves past the state raising it.

## 7. Weapons and attacks

Main fire has its own cooldown. It fires every owned, ready kind of the loadout,
the innate gun included, whose tracers take the cursor's energy polarity.
Automatic fire starts with both on: `a` turns weapon auto-fire, the main-fire
path, on or off and `s` special auto-fire (`:auto weapon|special [on|off]`).

Special fire needs 1 heat; below that it converts nothing and emits no blast.
It converts all loose, living Player-domain **dark** green glyphs plus dark blue
glyphs for nonnegative energy or dark red glyphs for negative energy. Conversion
commits synchronously, then all existing and newly created dust is consumed into
one explosion center per occupied cell, within the center budget. A repeat,
auto-fire's or a held button's, leaves dust still ripening, as a magic square sheds
it (§10), which a press takes. Glyphs the resulting blast covers are themselves
converted and become the next attack's dust; dark ones flash away instead, and
shared or composite-member glyphs are never taken. The blast spends its heat from
overheat first, so 156 becomes 155 and 1 becomes 0. With no eligible glyph and no
dust it may take it spends nothing. Each center deals 2 base damage and uses an
explosion mass of 1.0. Player targets resolve locally; only center/radius/attack
geometry crosses for shared combat.

| Weapon | Model |
|---|---|
| Gun | Innate. One tracer from the cursor per cardinal of its aim, all four unless the scenario's `EventGunAimRequest` narrows it; direct damage on contact; a positive tracer turns the red glyphs it crosses into blossom, a negative one turns blue ones green and releases decay from them. Each impact chains into the rod's lightning, so the energy drain and its zap span the firing cursor and the species rather than the impact cell. Two charges fire the two side lanes, three add the center back; a gun drop adds a charge. A scenario can set an upgrade path instead (`EventGunAimRequest`'s `path`): each level names the lanes, up to three, along each cardinal, a gun of n charges fires level n, and it holds a charge per level. |
| Rod | Direct lightning against unique nearest targets, rewarding energy in the attacker's current polarity, the bolts leaving its orb as trunks that fork to the targets lying close in direction; at the cap each hit arcs to the nearest other target in range. |
| Launcher | Homing/area missiles assigned from the nearest-target set; at the cap its cooldown halves. |
| Disruptor | Stun pulse centered on its orb; it fires only while a target is inside the ellipse; at two charges the pulse also burns. |
| Turret | One spread bullet per charge from its orb at the nearest targets; each hit is direct damage; at the cap it streams single bullets between waves. |
| Emitter | A sustained ray from the cursor through its orb to the first wall, one cell wide to the orb and three past it, sweeping as the orb orbits; more charges fire longer and hit harder, and at the cap the ray stays lit for as long as main fire is held. |

Weapon ownership is represented by charge count: zero means not owned. Each
owned kind but the gun has an orbiting orb entity and its own cooldown; the gun
fires under main fire's. Charges only rise, so a kind at its cap keeps its cap
effect until an energy zero crossing clears the loot; the gun survives that and
leaves only on a remove request. The combat system uses attack profiles to route
attacker/defender pairs, damage types, collision profiles, chained attacks, and
kinetic effects, so projectile systems embed no target-specific response.

The special-fire input path is separate from main fire; Backspace or Space uses
it under the default mapping. See source and keymap documentation when changing
this behavior because fire requests, auto-fire, macros, and mouse repeat all
share timing constraints.

A death wave is a cursor's attack no weapon holds: `EventDeathWaveRequest` runs one
out from the cursor it names to the map's far corner in 4 s, or to the reach, over
the time and in the color it asks for: a pulse of the `death_wave` family that takes
every hit point of each drain, swarm, eye, snake and data species on the swarm row as
its edge passes, credited to that cursor; a boss or a structure has no row and stands
through it, and a prototype's `attacks` can exempt a body. It draws as a flat band
behind its edge ([Rendering §7](rendering.md#7-layer-inventory)). A magic square's
spell raises one (§10), and a scenario may: `magic` spends a full burst meter (§5) on
one at Enter.

Tracer visuals are background-only moving trails. They preserve any glyph
foreground in a traversed cell, use max-background blending so overlapping
auto-fire does not accumulate into a flash, and shrink the visible tail while
a blocked tracer drains to its stop point.

## 8. Hostile and structural actors

| Actor | Role |
|---|---|
| Drain | Local population is `ceil(current heat × 10 / 100)`, capped at 10 and excluding overheat: heat 0 gives 0; 1–10 gives 1; 11–20 gives 2; 91–100 gives 10. Materializes, chases its own cursor, drains its shield energy, removes its heat on unshielded contact, meets no other player's cursor, turns the player glyphs it crosses into dust (§4) and breaks the gold sequence it crosses; one that crosses a swarm or quasar is absorbed into it, healing it. |
| Quasar | Large composite, 5 cells wide by 3 high. Tracks the cursor, emits lightning when the cursor leaves its effective range, and absorbs drains. It is created by fusing drains in the `fighter` campaign. |
| Swarm | Fast composite, 4 cells wide by 2 high, created from enraged drains. It tracks/charges, may teleport around blocked line of sight, absorbs drains, and has bounded charges/lifetime. A blinking cell marks where a charge or teleport lands, from the lock until it does. |
| Storm | Multi-part boss with independently moving circles and 3D orbital dynamics. The green circle pulses an area that swells over its first half second, the red circle carries a turret it fires in bursts at the nearest cursor, and the blue circle creates swarm pressure. |
| Pylon | Stationary ablative hostile structure/damage sponge that pushes nearby species. One spawned `inert` is a post no weapon aims at or wears, as a gateway's in `magic`. |
| Snake | Segmented composite species with separately modeled head and body members and formation lifecycle. It keeps one cursor target and its route until the target disappears, becomes unreachable, or another route is over one-third shorter. |
| Eye | Five-by-three composite navigation attacker. It belongs to a target group, homes along routes, and self-destructs on contact; evolution picks which of the seven types in `parameter.EyeTypeTable` a gateway spawns. |
| Tower | Stationary ablative structure the players defend (Shared domain). It blocks cursor placement and acts as a target in tower-defense scenarios. It owns itself: no player's weapon targets it, and its loss is the region's defeat rather than anyone's kill. |
| Magic square | Nine blocks laid three by three, each standing for a digit and one of three kinds (Shared domain, `SquareSystem`), under the shield of the cursor standing on it, which the square sizes to reach past its corners and steps by its `ShieldStep`; with that shield down a body on the blocks costs the cursor its touch in heat, is thrown off, and crosses `EventSquareHit`. A player selects a block by its digit and turns its row or column a place, by key or by dragging the block; a row or column holding three of a kind fires the kind's effect from `component.SquareKinds` as that cursor's each time its cooldown runs out, the middle row and column a tempest or a defense alone: a strike from the kind's orb on what nears the side of the map its edge faces (`SquareComponent.Strikes`), a wind turned round the square, or a boost that stands the shield with a gust of radial wind; one kind's blocks filling the places a spell lights cast it, whichever the kind (`EventSquareSpellCast`): a death wave in the kind's color (§7), and for a defense a 5 s boost as well. Its dust meter (`SquareComponent.Dust`) charges with time and its cursor's kills, a turn into a magic state (`IsMagic`) fills it, and its next gust throws it out as dust that ripens before special auto-fire takes it (§10), as its shield falling does (`EventSquareShieldFell`). `magic` (§10) is its scenario. |
| Kraken | Eight-tentacle boss whose footprint covers hundreds of cells. It waits, lashes with alternating tentacle sets, or spins and then charges at the farthest cursor, the charge's end marked from the spin's first tick; its footprint demolishes walls, clears nuggets and gold members, turns the glyphs it covers into decay, and strikes the cursors it touches. Its body stays inside the map; only in-map tentacle cells interact. It rises with `KrakenInitialHP` (10,000) hit points, or the `hp` its spawn request names, which its health bar spans. |
| Devourer | Boss that is the map's edges: it creeps in over three seconds to a bezel `DevourerBezel` of the shorter side thick, a row counting two columns, and leaves a rounded rectangle open whose walls swell, ripple round the loop and breathe, a frame every 100 ms (`DevourerFrame`), hitbox and shading together. Its footprint demolishes walls and takes what stands in it each tick, whichever of the two came to the other: a glyph, a gold member, a nugget and a still drop in a flash, and a data species whose header it covers, killed by nobody, so it drops nothing; a drop flying home passes. It strikes the cursors it touches, 10,000 energy a tick through a shield and its heat bare. While fewer than four guts stand, an omen lights a ray between two walls for two seconds, and a gut forms along it: a 1,000-hit-point intestine wall to wall that writhes, strikes as the body does, lights where a hit lands, and fades when shot through, no kill. The first omen lights as it rises and the next as each gut forms or one is cut, so four stand eight seconds in and a cut one is back two seconds later. It rises with `DevourerInitialHP` (10,000) hit points, or the `hp` its spawn request names; its body is no target, and loses what its guts lose, no more than each had, so ten guts cut kill it. Guts are too massive to knock back or stun, and its health bar stands on the view's top row. A kill drops a heat, an emitter or two more energy in its place, and four energy, from the open space's middle. One stands at a time. |
| Gateway | Timed anchored spawner. It emits eye, snake or swarm spawn requests with their target group and route/adaptation metadata, or lands a data species, each swarm and data species keeping the gateway that sent it. A second request on its anchor re-arms it with another species and pace, `EventGatewaySendRequest` has it send one of a species at once, it holds its spawns while an `EventGatewayHoldRequest` naming its anchor, or none, lasts, and it disappears when its anchor is gone. Armed with `wave = true` it marks the data species it sends, and `EventGatewayWaveDefeated` names its anchor and cell once it is armed otherwise and the last of them is dead. |
| Bullet | Straight projectile stopped by bounds and walls; a mounted turret's strikes cursors and shields, a cursor's strikes species. |
| Data species | Up to 32 composites (`parameter.BehaviorProgramsMax`) a scenario's behavior programs define, each a body, a combat row, contact damage and a state machine over shared verbs; `BehaviorSystem` runs them all ([FSM reference](fsm-reference.md#behavior-programs)). |

The component `SpeciesType` catalog includes drain, swarm, quasar, storm,
pylon, snake, eye, tower, kraken and devourer, then 32 IDs for data species. Gateway
and bullet are mechanics/entities but not species. Species systems own
formation-specific movement and spawning; common damage is delegated to
`CombatSystem`, common movement math to `lixenwraith/vmath/physics`, and path
selection to `pkg/navigation`.

A killed species leaves a visual of its body where it stood, on each player's own
screen. A swarm, a quasar, a snake's head and a data species scatter, the last unless
its prototype or the killing family names another `death`: their glyphs fly out
from the body's middle and fade, under whatever else stands there. An eye
and a drain flash. A body whose time ran out (a swarm's charges or lifetime, a
data species' lifetime) fades out, a canceled one leaves nothing, and a cell an
attack takes off a pylon, a tower, a storm circle or a snake's body fades out
where it stood. As the last cell of a pylon, a tower or a storm circle falls, its
shell bursts: shards fly out from the outline its glow stood on. A killed Kraken
burns away where it died, in a second: its legs thrash and draw in as they burn
from tip to root, then its core glows and closes. A killed Devourer draws back to
the edges over two seconds, fading, its walls still moving, and its guts fade where
they hung ([ECS §7](ecs-and-events.md#death-effects)).

A boss a scenario brings on through an omen, a materialize in the `omen` style,
gives warning: the cells its body takes as it lands light in the attack red, an
outline round each part over a glow that rises until it lands there, the Kraken's
legs at rest, the storm's three circles, any other species its footprint
(`component.Reaches`). A countdown stands by it, turning from yellow to bright red
and back: beside a lone part and outside it, and at the centroid of a group's
parts, between them, where it holds clear of all; no splash stands on what an omen
lights. A scenario names the omen's `color`, the attack red otherwise. The
campaign, `td` and `cave` bring theirs on three seconds after the omen lights, and
the boss's cancel ends an omen still bringing it, and its countdown with it.

## 9. Walls, maps, navigation, and environment

Walls are grid entities with a block mask (cursor, kinetic movers, particles,
spawning) and foreground, background or box-drawing visuals. A new wall displaces
what stands on its cell, and breaks a gold member, which its composite places
(§6). Map setup can size the logical map independently of
the terminal viewport, never below the scenario's `[map]` minimum, decide whether
resizing crops it, and clear or preserve entities. Camera offsets translate
between map, viewport, and screen coordinates.

`EventMazeSpawnRequest` divides the map into maze cells of `cell_width` by
`cell_height`, carves a maze with open borders, or a walled outer edge with
`walled`, optional braiding and random or placed rooms, and fills the remaining
cells with walls; a placed room is cleared with a margin of one maze cell, and a maze
with a room whose middle is off the map is not laid. With
`fade_in_ms` the walls block at once and fade in from the ground over that time,
as the Kraken's and the tower's do. The wall system answers each maze with
`EventMazeSpawned { cell_width, cell_height, room_x, room_y, far_x, far_y }`: the
middle cell of its first room's middle block, and of an open block drawn from those
in the last quarter of the way from that room by the maze's passages
(`maze.Distances`), where a scenario stands what must cross the maze. Pattern
assets can also become wall layouts. The maze generator is in [AI, physics, and
evolution](ai-physics-and-evolution.md#7-maze-generation) §7. Navigation then
uses either flow fields toward a target or precomputed multi-route graphs
([Navigation](navigation-design.md)).

`EventCaveStart` lays a cave across the map and scrolls it left. `pkg/cave` gives
each column its ceiling and floor rows from the seed in integer arithmetic, so every
instance and platform lays the same rock: walls of at least `min_wall` rows under
`detail` rows of rough rock, never fewer than `min_gap` open rows, closing in over
`ramp` columns from a centered mouth, or from `mouth` columns of open map, no rock at
all, when set. A snaking cave's gap wanders up to `max_gap`, its channel at most
`swing` rows off the middle with knots every `wavelength` columns.
A jagged cave, one with `octaves` set, snakes a band of `max_gap` rows, or all the
walls leave, as that channel, and its ceiling and floor each reach into the band by
fractal noise of their own: `octaves` of value noise from `wavelength` columns
halving down, stretched and squared, so a wall keeps near its side and now and then
reaches far in; walls reaching in together share what the min gap leaves. With
`reach` set a wall reaches at most that many rows in, so a map taller than the two
walls' reach and the min gap need opens every row it adds. Each
wall's edge is the median of the five columns around it, so no bump or notch two
columns wide or less stands. The rock is a field of ceiling and floor rows per
column, not wall entities, which every wall query reads. It draws in `visual`, or
in the stone art preset `art` names (`none` for bare stone, `strata`, `cracked`,
`moss`, `crystal`, `masonry`); the `cave` scenario picks one per cave by its seed,
with `EmitEvent`'s `pick`. A cell's glyph and colors follow from the preset, the
seed, its profile column and row, and how deep it lies from the nearest opening on
which side, so the stone moves with the rock and reads on a text console. The cave
scrolls at `speed` columns a second, at most the soft cap `CaveMaxSpeed`, as an
integer rate and phase, and each whole column the phase carries is a step, as many
a tick as it carries. Each step moves the rock and every shared wall a column left,
drops what leaves the map and lays the column entering it, and the wall system
leaves a tick's steps, its part-column and rate in `CaveResource`, and the columns
the next tick can bring in ahead of the field, so the rock is drawn where the scroll
stands between ticks ([Rendering §7](rendering.md#7-layer-inventory)), for what rides
the cave's frame: before it
moves its particles the particle system carries every one no anchor holds as far
left, the cell it last entered with it, so decay and blossom fall or rise down one
column of the cave and dust wanders in its frame, entering a cell only by its own
motion, and one carried off the map is gone. What the rock arrives on goes a column
left and a row toward its column's nearer opening, or straight left: a cursor by a
placement, so the rock only pushes. A flying composite the rock reaches at any
member moves whole the same way, else to the nearest place its footprint fits,
enraged or not, and one with room nowhere is destroyed with no reward. A cursor the
rock finds no room for, pressed against the left edge, is crushed where it stands
(`EventCursorCrushed`), which defeats it; a loose glyph is removed, unless it is
scenery, which the rock passes in front of. A particle meets rock by its particle
bit, so rock that lets particles pass arrives over them without a push, and rock and
walls hide a sigil in them as they hide scenery. A cursor's push is a queued move,
so a tick's steps carry each cursor from where the last left it and its move goes
out once, to the last cell.

The pace changes by event, each at once or easing linearly over `ease_ms`.
`EventCaveStop` brings the scroll to rest and leaves the rock where it stands, and
`EventCavePace` sets a new `speed`, resuming a halted cave. `EventCaveOpen` widens
the cave from the first column past the right edge, so no rock in view changes,
over `ramp` columns, the cave's own when 0, to `gap` open rows centered, at most all
the walls leave, or to no rock at all when 0, and holds it open from there; a cave
opens once.
`EventCaveOpened` announces the opening filling the map, the cue a boss encounter
waits on, and `EventCaveEntered` a cave's own rock filling it once its mouth and
ramp have scrolled past, the cue to settle into it.

`EnvironmentSystem` owns map-wide gameplay effects rather than rendering
post-process effects. Its first effect is wind: `EventWindStart` supplies force,
direction in terminal-plane radians, and duration; a later valid start replaces the
field of its form, the uniform one or the radial one about the same cell turned the
same way, and blows beside the others, and `EventWindCancel` ends them all. Each tick
varies each field's force by up to 10% and direction by about five degrees from a
deterministic Shared RNG stream, then applies `force / mass` to mobile species.
Drains, swarm, quasar, eye, snake head, storm circles (except while stunned) and a
data species whose prototype has a `mass` are affected. A `radial` start blows out
from its `x`, `y` instead, turned from straight out by its direction, a quarter turn
round the cell clockwise on screen, as far a row as a column on screen, fading to
nothing over `reach` columns when it has one: a magic square's defense blows one
straight out, and its tempest one turned a quarter. Cursor kinetics,
snake body-local deformation, pylons/towers, Kraken, weapons/projectiles/loot,
dust, and the decay/blossom particle behaviors are not wind targets. See
[Generic kinetic analysis](generic-kinetic.md) for the motion paths and the
future design that would extend wind to more of them.

Its second effect is glyph drift, a parallax background for side-scrolling
levels. `EventDriftStart` supplies a direction in the same radians, a speed in
cells per second (at most the soft cap `DriftMaxSpeed`), `duration_ms`, where zero
drifts until `EventDriftCancel`, and `ease_ms`, over which each layer's velocity
eases linearly from where it stands, from rest when no drift runs. An eased
`EventDriftCancel` brings every layer to rest and ends the drift there. Every loose
player glyph moves along that direction at its level's fraction of the speed,
`DriftLayerFactor`: bright at full speed,
normal at half, dark at a quarter, with rows scaled by the cell aspect so one
speed reads the same in every direction. Each level keeps an integer sub-cell
phase per axis that advances by simulated time, so drift follows game speed, draws
no RNG, and every instance steps a layer on the same tick. A layer moves its tick's
step as one rigid group, each glyph's way read a column and then a row at a time,
so no step crosses a wall's corner; moving each glyph once a tick rather than a
cell at a time took the `cave` scenario's tick at 200×60 from 458 to 304 µs
(`BenchmarkHeadlessTicks`). A glyph whose way leaves the map or meets rock or a
wall, or whose cell is full, is removed with no reward or effect; scenery passes
into rock and walls. Composite members (gold) and glyphs
already tagged to die stay put, and the cursor does not ride with the text under
it. A new start at once keeps each phase that still points the new way, so a
change of pace does not jolt the text and a reversal does not stall it, and an
eased one carries every phase through; disabling the
system pauses the drift as it pauses wind. Where layers share a cell the nearest
draws on top, and typeable text over scenery (§3). A layer steps whole cells a
tick, and the glyph renderer draws scenery where its layer stands between ticks,
and a line still entering (§4) where its layer brings it past the edge, from the
part-cell, velocity and step the environment leaves each tick
([Rendering §7](rendering.md#7-layer-inventory)).

A start with `scenery` set makes the text placed while it drifts scenery for life:
`GlyphSystem` stamps `ProtectScenery` on each glyph, a Protection mask of four bits
that each mechanic reads on glyphs alone.

- `ProtectFromWall`: arriving rock and a wall's push leave the glyph where it
  stands, and it drifts into rock and walls. The glyph renderer draws nothing in a
  cell that blocks spawns, since rock and walls draw first and a glyph prints over
  them, so the text passes behind them.
- `ProtectFromSpecies`: spawn, teleport, Kraken and Devourer sweeps, drains and gold pass it.
- `ProtectFromDelete` and `ProtectFromTyping`: deletes skip it, and typing, motions,
  search, markers and bots look through it.
- Particles act on it as on any glyph: decay and blossom change its level, and so
  its layer, and its type; the gun's tracers and special fire take it. Dust and a
  vortex pass over a glyph hidden in rock or a wall.

Scenery and other glyphs share the map with their own masks: text placed after the
drift, or under a drift without `scenery`, is typeable as before.

## 10. Embedded campaign progression

The campaign has one source, `internal/asset/scenario/`, compiled into native,
headless, and browser builds. `-s fighter` uses it unless a configuration root supplies
an explicit `scenario/fighter` override. Only the background monitor starts at boot;
it spawns and arms the cursor there and opens its `main` and `bonus` regions at the
first tick, the game's start ([FSM §5](fsm-and-configuration.md#5-tick-processing)).

1. `main` cycles gold sequences and decay waves. Ten drain kills elect the causal
   cursor, pause `main`, and begin a quasar encounter.
2. The quasar holds that owner's grayout and drains. Three quasar kills lead to a
   storm, landing round the center as its omen ends (§8); earlier kills return to
   `main`. From the omen until the storm's region ends a gold sequence stands: the
   background `storm_gold` region, which the storm's opens and ends, takes on the one
   it finds and asks for the next as one ends.
3. Each storm kill raises the cycle damage multiplier on shield drains by one (§5);
   the notice reads `Species Damage Up`. Every third storm kill opens the next
   boss in turn, which `next_boss` names: the Kraken, the Devourer, then the
   tower, and the turn starts over. A Kraken rises at the center as its omen ends
   (§8), and a full-map maze without rooms fades in over the omen's second second,
   so a cursor that leaves at once runs before any wall stands; the Kraken
   demolishes the maze as it moves.
4. While the Kraken is fought a gold sequence lies along the maze's corridors,
   the next five seconds after one ends (`Gold*` in `macros.toml`). A Kraken
   kill fades the maze out with its gold, and the field rests half a second past
   the fade before `main` resumes with the text the Kraken left in place. The
   Devourer (§8) rises a second into its region on a map held at the view's size,
   text and nuggets on; a runner and a storm's swarms leave that map as the region
   starts, dropping nothing. `main` resumes half a second past its recede; a map
   under `DevourerMinWidth` by `DevourerMinHeight` (40x16) skips it. Thus the
   escalation is **3 storms → Kraken → 3 storms → Devourer → 3 storms → tower**.
   Each threshold counts kills since the escalation before it; `kills.*` keeps
   the game's totals.
5. The tower's maze lays gold along its corridors the same way, the one typing
   income of a region with no text; an eye breaks a sequence lying on its way.
   Destroying the tower's pylons drops each participant a gun at the tower and
   clears the map; for four seconds text drifts down into it, easing to a rest,
   and `main` resumes with that text. Losing the tower fails the run.
   Encounter transitions preserve uncollected loot.
6. Beside all of these, the background `bonus` region sends in a runner within
   each minute with none on the map, at a moment drawn evenly over the minute as
   it starts, so the chance it has come grows with the minute and is certain at
   its end. The region holding the map says which: `bonus.toml` lists the runners
   each sends, one drawn evenly, `main` a chain or a gale, the storm and the Kraken
   a sweep, the quasar and the tower any of the five. The Devourer lets none in,
   and a minute run out under it starts over. A runner carries its boost, drawn: a
   craft of dark glass in that boost's colors, 5 by 3 as an eye is, its letter in
   the core burning at its middle, flying nose first over a glow, a wake of light
   behind it, long and bright in a dash and short as it coasts
   ([Rendering §7](rendering.md#7-layer-inventory)). A console draws a shell in
   ASCII instead, the letter in a window between sides of that boost's own, eyes on
   its lid and limbs at its corners. It has 100 hit points and drain's mass
   (`Runner` in `macros.toml`). It stands on a drawn edge, runs in toward the
   middle, then runs from the cursors along the way navigation finds
   ([Navigation §12](navigation-design.md#12-the-flee)), bursting at twice its pace
   when a cursor comes within 12 cells or at random and slowing to a third at
   random; as every species does, it breaks a gold sequence it runs into. A
   player's kill drops each player its boost where it fell, still, for the 10 s a
   boost's drop lies before it blows up (§6), which later encounters keep as they
   keep other loot; uncaught, the runner fades out 30 s after it came, dropping
   nothing. The minute starts over once none is left. The code species' tables drop
   no boosts here (`withheld_loot`), so the runners are where they come from.
7. Any person reaching zero heat **and** zero energy ends the run. A bot doing so,
   or crushed, ends it only where no person holds a place; beside a person, one
   who is away included, it is equipped again a second of game time later, at its
   starting cell with a new game's heat, energy and loadout. The shared monitor
   consumes owner-authored defeat state and starts a new game, as `:n` does: the
   world, the kill tallies and every other statistic start over and the roster is
   rearmed.
   Every shipped scenario uses this defeat rule; tower defense also retains its
   objective-failure and victory conditions.

`wad/scenario/base/td` is a standalone 500-by-250 tower defense, `blank` is an
authoring scaffold, `recall` is a memory game, `dummy` is a weapon range,
`tutorial` teaches the game's vi-style typing and editing a lesson at a time,
`cave` is a side-scroller whose raiders are species its own behavior programs
define, `armada` is a vertical scroller whose ranks, squadrons and flagship
are seven more, `magic` is a magic square held under its shield against the
gateways on its map's corners, and `shadows` is a dark maze walked by light and by
ear. Each entry has
a short `description` for scenario listings.

`shadows`, for one player, cuts the map to whole blocks of five by three and fills
it with a walled maze (`EventMazeSpawned`); the goal is the middle of a room of
three blocks by three drawn clear of the outer wall, and the cursor stands on an
open block among the farthest from it by the maze's way. The cursor walks a block
a press of `h`, `j`, `k`, `l` or an arrow and nothing else moves it (`[map]
step`); a wall is a bump, and it shows as a walker, a small figure that breathes
where it stands and strides as it walks. The map is dark (`EventSightRequest`), and the cursor
carries a light that fades with distance and that the walls stop: it shows the
ground about it, the walls as blocks lit on the side it falls on, their shadows
behind them, and the goal's `♦` when it falls there. A press of
special fire, space, a right click, a double click or a double tap, sends a sonar
from the goal: a hidden drop that flies the maze's way to the cursor three times
as fast as loot does. It shows in the dark as sparks, with its dot where it turns
and beside the cursor, on its row or column, as it arrives (`[loot]`'s `twinkle`),
and it is heard from the way to the goal (`sound`), left or right and muffled
below, an octave higher by the time it arrives; there is no cooldown, and what
auto-fire repeats sends none. Reaching the goal
lights the maze and draws the walk from where it began, and any key lays the next
level's maze in the same game, a new game starting over at level 1.

The light burns the cursor's energy. Two points a second come in, light on or off,
and as much goes out at level 1 while it is on, a tenth of that more each level
after: the first level's light holds at 100, and each later one runs down sooner.
Under 20 energy the light dims, 5% a point, and at none it goes out; Enter
switches it off, and on again with a point or more. From level 10 it draws in 5%
a level, to half at level 20, and as far flows into a wedge ahead of the walk
(`EventSightRequest`'s `shrink` and `focus`). The energy carries from one level to
the next. The scenario keeps it in variables, a hundred to a point, and steps
them every tick (`[states.Dark]`).

A beholder walks the later half of every ten levels, 6 to 10, 16 to 20 and so on:
a data species a block in size (`behavior/beholder.toml`), an eye that glances
about and blinks, raised on the goal as the level begins. It roams the maze for no
cursor (`Roam`), nine cells a second where a held key walks the cursor 33 along a
row and 20 along a column, and glows, so it shows wherever it is in the dark. The cursor's light must not find it: where a tenth of the
light, as dimmed, falls on a cell of its body (`EventSightReached`), the cursor is
gone, the dark flashes red about the beholder, and a key starts the game over at
level 1. A light switched off finds nothing, and neither does one a wall stops,
so a beholder is kept from by the way taken, round a corner, or in the dark.

It sees a cursor its body has a clear straight way to, along a corridor or across
the room, lit or not (`LineOfSight`). It stops where it first does, comes at the
cursor at its pace and hums (`Drone`, the `hum` gold holds), heard from where it
is: to its side, and louder the nearer, 18 dB between the view's corner and the
cursor. Touching a cursor in the dark does nothing. The cursor out of its sight,
the hum stops and it walks on to the goal its patrol had, drawing the next as
before once that one's time is up.

`tutorial` runs with combat off: no weapon or particle system runs, so Enter, Space
and auto-fire do nothing, and the glyph spawner is off until free practice. Each
lesson lays its heading in the small splash face, up to five lines that explain
and a practice line or block, stands the cursor on it, prompts on the status bar
and waits for the result, the cursor on a cell, an edit or a glyph typed; `s`
skips a lesson and `S` goes back one. Its twenty-two lessons run from `h j k l`
through the motions, counts, deletes, Insert and its entries, changes, retypes,
`.`, the register, change undo, searches and marks to Visual, whose lesson alone
raises the shield, and end on what a game makes of the keys its `[keymap]` gave
back to vi: `a`, `p`, `P`, `o`, `O`, `u`, Ctrl-R, `m` and `y`
([Input §10](input-and-modes.md#10-keymap-override-files)). `s` then opens free
practice on the scenario's own corpus: code laid in blocks, so `%` finds a
bracket's pair across rows ([Tutorial](tutorial.md)).

`recall` lays four buttons across the map on keys 1-4, each with its note, rising
in pitch from 1 to 4, and each key drawn large in black that turns white as its
button lights. The buttons run up once before the first game, and any press cuts
that short. A level plays the sequence, one note longer than the last; after a
short pause the player repeats it by key or by clicking the buttons. Every note
shown or pressed sounds, so the game can be played with eyes closed (`Ctrl-S`
cycles the sound channels). A correct press blooms over its button
and a cleared level flashes green. From the first turn an ember burns the heat
down as the turn's clock; each shown note and each cleared level refill it, and
special fire spends it too. A wrong note or a burnt-out ember loses the game: the
field grays and turns to decay circling the button at fault, the one pressed or
the one due, while the due note lights and sounds; the next game starts as the
decay falls away. The level stops rising at 100 and the energy cell reads it.
Glyphs drift behind the buttons as a moving backdrop, and music stays off.

`dummy`, the Target Dummy, is a range for trying weapons and boosts alone or
together, for one player on a map of at least 100 by 28. The cursor starts 2 columns
right of the center with no weapon, so nothing fires before a pickup, auto-fire or
not, and every loot kind lies still to its left on the three rows the targets rise
on, `H L M P` over `E B R T` over the boosts' `G Q C S K`, 10 columns and 9 rows
apart, the blade's `K` nearest the targets: reached by the cursor itself, never
its shield, each gives its charge, heat, energy or boost and lies back on its cell
three seconds later under a small countdown that ends above the row below, so the
cursor has time to step off, and one stood on gives again. Each is taken alone
from a lane, the four rows between two rows that are out of every drop's reach:
the cursor starts on the middle row, and its own column leads to both lanes. The `T` gives the gun a charge, and `:w` sets
any weapon's charges, the gun's 0 included. Twenty columns right of the cursor's
start three framed pads pulse, nine rows apart, each offering the target that rises
where it stands: `W` a swarm, `P` the dummy, a pylon of one hit point a member, and
`S` a snake, none of which drops anything. A touch takes the three away and lights
the spot, and the target rises once the cursor has walked back out of its shield's
reach of it, beyond 16 columns or 8 rows, since one risen around the cursor would
burn its heat or drain its shield; the pads return when the target is gone, shot
down or run out, the status bar saying each step. Behind them a green `+` and a red
`-` pad, each a framed sign, add or take a hit point of the dummy's, from 1 to 999,
while the cursor stands on one, and again every three seconds under a countdown
below the pad; the status bar reads the count, and a standing dummy takes it at
once, whole again. Whenever the cursor's energy is 0, an energy drop homes on it
from the dummy's spot. Text, drains, nuggets, gold, the fuse and music are off, and
`:n` lays the range again.

The `cave` scenario's cave (§9) scrolls left past the cursor at twenty columns a
second at first, a column every tick: only a whole-tick period steps evenly, and
eight a second stepped two and three ticks apart, which read as dropped frames. The
cave is jagged, four octaves from 64 columns: its gap runs from nine rows to all but
the walls' two rows each as the map allows, mostly two to three times the narrowest
on a 40-row map, and the scenario's smallest map, 18 rows, holds twice the
narrowest. A wall reaches at most 27 rows in, so a taller map, a phone held upright,
keeps as much rock as a 40-row map and opens every row it adds, narrowing the less
the taller it is: a 60-row map is a third rock and a 90-row map a fifth. Each new
game flies a new cave, its rock in strata, cracked, moss or crystal stone, opening
on open map as wide as the view, no rock at all, that closes into the cave over 96
columns. The rock blocks the ship, raiders and spawns but lets particles pass,
hidden, so the blossom and decay the gun raises from glyphs rise or fall along a
column of the cave and on into the rock. Glyphs drift left behind the rock at three
depths, at one, two and four times its pace, 20, 40 and 80 cells a second at first,
so each layer reads as moving and the depths come apart, and drains, nuggets, gold
and the fuse are off. Raiders materialize at the right edge every two seconds while
fewer than three fly or materialize, on a row drawn across the map, in the nearest
open rows when rock fills it. Each lands as its half-second materialize ends, too
soon for much scrolling rock to come over it, and is of a type drawn at random
between the two of the rank the raid has reached among the cave's own eight. Every
type is a program of the scenario's own (`behavior/<art>/<type>.toml`), the
template for a species of one's own ([FSM
reference](fsm-reference.md#behavior-programs)), running one cycle, a chase, a lock,
then a charge or a teleport (`RaiderStates` in `macros.toml`), its landing marked
from the lock until it lands, with its own look. Each stone art's eight are its
tier, two types in each of four ranks, the same ranks in every cave, so caves differ
in looks alone: a rank up has more hit points (8, 16, 28, 44) and a fifth more mass
(2.0 to 3.5), so a shot knocks it back less, a costlier touch, and chases slower on
a longer lock, the first rank darting as the snake does. The raid climbs the tier:
it spawns the first rank until players shoot three of it down, then the next, and
three of the fourth exhaust the tier (the `ramp` region) and hold the raid. Once no
raider is left, the tier ends in a boss stage: a green strobe, and the cave opens to
no rock from past the right edge (§9), the rock and the drift easing up to twice
their pace while it comes in, so on a 120-column map at the first pace it fills the
map in under six seconds; then the scroll and the drift ease to rest over a second
and the Kraken rises at the right edge as its omen ends (the `boss` region, §8),
with 120 hit points in the first cave, thirty seconds of the gun on it (a hit's
immunity window lets one tracer of a volley land, four a second whatever the lanes),
and twice the last Kraken's in each cave after. Its touch is `fighter`'s, so a ship
that stays in its reach is lost within seconds. A player's kill of it drops a
missile charge, heat and two energy for every player, raises species damage a step
as a storm kill does in `fighter`, every energy penalty with it ("Species Damage
Up"), and lays the next cave behind its open mouth, of a stone art drawn from the
three it is not, scrolling a fifth faster in whole columns a second (20, 24, 29, 35,
and on to the soft cap of 200), its drift four times that, so the slowest layer
keeps the rock's pace (80, 96, 116, and on to the drift's cap of 200). The rock and
the drift rush in from rest to twice that pace as they rushed to the Kraken, and as
the cave's own rock fills the map past its mouth, about five seconds on, they ease
to its pace over a second; the raid resumes there and the climb starts over at that
cave's first rank. Each cave's raiders wear one hue in four shades, picked against
its rock: violet vermin in the strata (by rank: scarab, crawler; crab, hornet;
spider, mantis; beetle, scorpion), white haunts in the cracked stone (gremlin,
chomper; imp, slime; ghost, skull; wraith, demon), orange animals in the moss
(hedgehog, mouse; frog, hopper; bat, puffer; owl, lynx) and orchid constructs among
the crystals (drone, shard; saucer, trooper; jelly, squid; djinn, robot), each one
color on a console. A raider lives until killed, and the rock pushes it as it pushes
the cursor. Every type rolls the scenario's raider drop table, so one a player
shoots down rolls it for every player where it fell, each tier on its own: heat at
1%, a `U`, its own loot kind, at 50%, and energy at 10%, each chance growing by as
much again for each kill in a row it misses, so a `U` drops within two kills. All 32
types share the table's streaks, which run on from cave to cave. No `U` drops while
one is flying to the ship or the gun holds its last level, and then each energy drop
is two. Each `U` raises the gun a level of the scenario's nine: one shot forward,
then two and three, one up and one down, one back, two up and down, two back, three
up and down, three back. Forward is right, the way the ship flies. A crush is a
defeat, as is heat and energy both run out: the rock and the drift halt under a red
strobe for 250 ms, then the game starts over, the gun back at one shot, species
damage at one and the cave at its first pace, and opens with "Crushed Against The
Edge!" or "You Died!". The drifting text is scenery (§9): rock and raiders pass it
by and no key types it, so the ship earns no heat by typing.

`armada` is a vertical scroller of an armada's ranks, squadrons and flagship, one
file with its seven programs and its ranks' maps inline, and a corpus of stars. The
ship starts at the bottom of the map (`origin = "bottom"`), as every ship that joins
does, and its gun fires up alone, a lane more for each `U`, up to three. The stars
fall past it as scenery (§9) at three depths, rushing between waves and settling to
a pace a step faster each wave. The odd waves stand the ranks at the top, each a map
of one row laid from the map's middle column (`EventMapLayRequest`): two of darts,
lancers over them from the third wave and wardens over those from the fifth. A ship
holds its slot until a roll sends it down, one in 28 seconds for a dart, whatever
the tick (`Chance { mean_ms }`), or a salvo does, one to three darts and from the
third wave a lancer signaled every four seconds; it marks the cell its target
stands on with the charge line and the landing marker, dives there and flies back to
its post (`FindLanding { to = "post" }`), so a slot shot empty stays empty. A rank
up has more hit points (4, 10, 24), a costlier touch and a slower dive on a longer
warning; lancers and wardens fire turrets (`[prototype.mount]`). Every eighth wave
brings the flagship, and the other even waves send two to five squadrons, one more
every other wave, and from the seventh two cross each formation too. A squadron is a
line of six wasps, four raptors or three bombers, the kinds the wave has reached,
entering on the top edge's right end or its left. It flies a route drawn among four,
legs homing on waypoints (`Waypoint`, mirrored from the left), into a circle it laps
(`Orbit`), firing there and on the strafe's run across (`Armed`), the wasps' and
raptors' turrets and the bombers' homing missiles. Leaving it, one ship in three
dives through where its target stood and off the bottom, the rest climb out where
they came in (`Leave`). The flagship circles a station over the top's middle, its
emitter laying a ray at the nearest cursor that fires after a warning, and launches
wasps from its bay; shot down, it drops every player a `U`, a heat and two energy. A
formation shot down raises species damage a step as a storm kill does in `fighter`
("Species Damage Up"), and a squadron wave none of whose ships got away drops every
player a heat. A kill rolls the armada drop table for
every player: heat at 2%, the `U` at 10% and energy at 10%. Defeat is as in `cave`:
heat and energy both run out, the stars stop under a red strobe, and the game starts
over on "You Died!". Drains, nuggets, gold, the fuse and particles are off: special
fire would blast the stars among the ranks, and they would fall with nobody aiming.

`magic` is for one player, whose cursor is fixed at the middle (`[map] cursors =
"fixed"`), on a map of at least 41 by 19, a 42 by 23 terminal's: the least that
holds the square on blocks a row tall with its cursor's orbs circling on it, and a
gateway's pylon in each corner a cell clear of their orbit.
`TestMagicShowsItsWholeLayoutOnEveryScreenDownToItsFloor` proves that floor both
ways: a change to the square's blocks, its shield's margin, the orbs' orbit or the
gateways' pylons moves it, and the test's failures name the size to take. The map
follows the screen down to that size, and a resize stands the gateways, the square
and the cursor on the new map as a new game would
([D-14](domain-design.md#d-14--map-bounds-are-shared-authority)): the blocks are
as tall as the map leaves the cursor's orbs room to circle, three rows down to one
(`SquareComponent.Fit`), and the outer orbit flattens to the map. A smaller screen
keeps the smallest map and looks at the square from its middle. The square stands
there: the Lo Shu square, 6 7 2 over 1 5 9 over 8 3 4, its digits in three kinds,
2 1 3 attack, 6 5 4 tempest and 8 7 9 defense, one of each along every row and
column. The scenario captures 1-9, h j k l, a s d f and Enter: a digit selects its
block, h and l turn the block's row a place left and right, the last block round to
the first (1 5 9 turned right is 9 1 5), and j and k its column down and up; a and
f, d and s do the same for the other hand (auto-fire, `a` and `s` elsewhere, is
`:auto` here), and the selection follows its block. A pointer or a finger does both: a
press on a block selects it, and dragging it a block's width along its row, or its
height along its column, turns that line a place, the first turn keeping the drag
to that line. The square's lines are its rows and columns: one holding three of a
kind fires the kind at once, and again each time its cooldown, 2 s from its last
fire and 8 s for the defense, runs out while the line holds. An attack strikes
the side an edge faces, so the middle row and column fire a tempest or a defense
and never the attack. Since a row turn keeps the row's kinds, and the square's
rows are turns of one another, aligning one column by row turns aligns all three:
a player chooses the kind in the middle, where an attack stands idle. Row and
column turns reach the even permutations of the places alone, 181,440 states: from
the square's mirror image, 2 7 6 over 9 5 1 over 4 3 8, neither 1 2 3 over 4 5 6
over 7 8 9 nor its reverse can be reached, so a layout a scenario must reach is
checked by a search over the turns.

The square lies under the cursor's own shield, which the square sizes to reach four
columns past its corners and steps ([Shield](#shield)): it starts with 1,400
energy, a touch costs it 1 at every rank and nothing gives any back, so its energy
counts the touches left and its color 200 to a step, red, yellow, green, blue,
purple, pink, light gray. With no energy the shield is down for good, the weapons
fall as in `fighter` and the square sheds its dust, and the blocks take the touches: a
body on them costs 10 heat, of the 100 the cursor starts with, and is thrown off
as the shield threw it. The game is lost to a touch on the blocks with neither
energy nor heat left, under a red strobe as long as `fighter`'s, and starts over on
"The square has fallen".

An edge faces its side of the map, past the edge of the middle block run on across
the map, which holds the gateways on that side's two corners. Attack strikes every
body with a member in its part within two shield reaches of the square's middle
(`SquareStrikeReach`), dead whatever its rank, and tints that ground red as it
lands: what the side's gateways send falls as it nears, not across the map.
Its orb, a white core between a red and a blue lobe, stands on an outer orbit ten
columns past the shield and clear of the cursor's own orbs, which circle the
shield's edge: at the middle of the side its edge faces, and dim, turning round
the orbit once each 8 s, while no edge holds the attack. Standing or turning, it
strikes every body within its corona, three columns, as the cursor's
(`SquareComponent.OrbOf`). The tempest turns a radial wind (§9) a
quarter round the square for 0.5 s of each 2 s, fading to nothing 40 columns past
the shield: a burst that carries a body walking in clockwise, the median one 87
degrees on an 80 by 24 screen and 122 on 130 by 30, into the part an attack faces,
and on 160 by 50 keeps most circling, 49 of 174 reaching the shield in two
minutes while it holds a line; streaks turn on the outer orbit while it blows. Defense boosts the shield for 1 s, standing it that long with no
energy left, and blows a gust: a radial wind (§9) out from the square for 0.5 s
that fades to nothing 30 columns past the shield and throws what stands by it some
25 columns back, with no knockback and no immunity; a body walks back in 6 to 9 s,
about the defense's cooldown. While the boost holds, the shield's rim carries a
band in the defense's glow, two lobes turning round it. A firing line's blocks
flash near white and fade over half a second, and under the square each kind's
name, lit while a line holds it, stands over a meter that fills as its cooldown
runs, in the glow while the effect holds; over it stand the dust meter, the
spell's and the cursor's burst meter, each lit when full.

A spell lights three blocks' places 10 s after the square stands and after each
spell goes out, or as long after as a body at 4.8 columns a second
(`SquareSpellPace`) takes to walk in from the map's corner where that is longer, 19
s at 200 by 60, so a wide map brings a crowd to end too. They are framed twice in
green, three no kind fills already and not the last three, drawn alike on every
instance (`SquareComponent.Spell`). Moving the three blocks of one kind into them
within 7 s puts it out and casts it: whichever the kind, a death wave (§7) in the
kind's color, red, gold or cyan, crosses the map in 0.7 s (`SquareSpellWave`) and
ends every body on it whatever its rank, and a defense's boosts and raises the
shield 5 s besides. The blocks it was cast from flash as a firing line's do, and a
vision opens over the square as the wave runs out ([FSM
reference](fsm-reference.md#visions)): one of ten images in `image/magic/`, by its
caster's overheat, which climbs as the waves pay and bursts at 100, 10 to each from
the coldest, abyss, frost, moon, aurora, grove, dawn, dunes, phoenix, volcano and
nova, its rim in the kind's color. It opens in 0.32 s, stands 0.5 s and burns away
in 0.42 s, times the scenario's `[macros.Vision]` holds beside the images. Unfilled,
the spell goes out after its 7 s; either way the wait begins again. The spell's
meter fills over the wait and, lit, drains over the 7 s it stands.

Four inert pylons flush in the corners each carry a gateway, and every one holds
while 300 bodies stand on the map. All trickle strays, bodies that home on the
cursor and nothing else, one a gateway every 4.5 s at first, and one sends a wave,
a body every 1.6 s at first. Each round sends a wave more, from the gateways
clockwise of the first, up to all four, and the waves move one to three gateways
on round the corners after 12 s, 9 s at a round's third level and 6 s at its
fourth. Bodies come in eight ranks, a stray to each and a wave's body marked in the
attack's red:

```
rank  stray     wave      hit points  cells a second
1     mote      spark          6          2.4
2     wisp      shade         12          2.6
3     imp       hex           20          2.8
4     golem     titan         30          3.0
5     fiend     flare         80          3.4
6     ogre      specter      160          3.8
7     drake     curse        320          4.2
8     colossus  behemoth     640          4.6
```

The cursor's weapons wear every body down, a pulse without its stun, and a full
loadout holds the first four ranks off alone and not the upper four, which the
strikes and the spells must. A kill by a strike, the rod or a death wave flashes the
body where it stood, and any other scatters it. Players' kills raise the level,
30 for the first, or 90 s do; four levels make a round, a level a rank on, and
each round starts a rank above the last, so the fifth round and every one after
it runs the fifth rank to the eighth. Within a round the trickle runs a fifth
quicker down to 2 s a gateway, a wave two fifths quicker down to a body every
600 ms, as fast as the largest leave a gateway without a jam, and a level asks
half as many kills again; the first level of the next round eases back to where
the last round's second ran. Every level up also sends a carrier, a
heavy stray in gold, out of the gateway opposite the first wave, and where a
player's kill ends it the next weapon in the turn of launcher, turret, emitter,
disruptor and rod drops, the sixth a launcher again; the cursor's own gun is taken
as the game starts, so its weapons are those drops, fired as in every scenario by
main fire or auto-fire.

A wave is defeated once its gateway sends strays again and the last of its bodies
is dead, and it pays a heat drop, 10, from that gateway. Each heat the cursor gains
and each touch on its shield fill its burst meter a hundredth (§5), and Enter, or a
press on that meter, spends a full one on a death wave (§7) out from the square
that ends every body on the map as its edge passes. Overheat bursts with no ember
here, which would spare the shield its touches. The square's dust meter
charges a second a second, full at 40, and a second more for each kill its cursor
makes; a turn that leaves every row and column summing 15, a magic state, which
lines up no kind and of which 36 can be reached, fills it at once, and so does
one that stands the digits in order, 1 2 3 over 4 5 6 over 7 8 9 or 9 8 7 over
6 5 4 over 3 2 1, each four turns from the start. The next defense sheds the share
it holds of 36 dust, in the blocks' digits evenly round the shield's rim, and
empties it, as the shield's fall does. The dust rides the gust straight out at 28
columns a second (`SquareDustThrow`), slows, turns back some 2 s on and is ripe at 3
(`SquareDustRipen`), by then among the bodies walking in: special auto-fire takes it
only once it is ripe, a press at any time, and the blast wears every body within 12
columns of a dust.

## 11. System inventory

The manifest registers these tick systems, grouped here by responsibility. The
grouping is editorial and is not the replication domain, which each system
declares for itself:

| Group | Systems |
|---|---|
| Transport | `network` |
| Frame/player | `cursor`, `transient`, `camera`, `energy`, `shield`, `heat`, `boost`, `weapon` |
| Typing/world | `typing`, `composite`, `wall`, `tower`, `square`, `gateway`, `loot`, `glyph`, `nugget`, `particle`, `pickup`, `gold` |
| Spawning/effects | `materialize`, `fuse`, `spirit`, `lightning`, `missile` |
| Motion/environment/combat | `navigation`, `soft_collision`, `environment`, `combat` |
| Species | `drain`, `quasar`, `swarm`, `storm`, `kraken`, `devourer`, `pylon`, `snake`, `eye`, `mount`, `pulse`, `bullet` |
| Particles/overlays | `flash`, `fadeout`, `marker`, `button`, `explosion`, `motion_marker`, `splash` |
| Lifecycle/learning | `death`, `timer`, `adaptation`, `genetic` |
| Sound | `audio`, `music` |

The table uses runtime `Name()` values, which match the manifest keys;
`TestActiveSystemsMatchRuntimeNames` keeps the two together, so configuration
validation, the `:system` command and the manifest all name a system the same
way. `meta` needs the `GameContext` and `behavior` the scenario's compiled
programs, so the app adds both directly and they declare their profiles in
`manifest.ContextSystems`; `meta` ticks with the rest, publishing map, camera and
cursor-position telemetry, and `behavior` runs the data species.

Each entry declares a domain profile and its dependencies in
`internal/manifest/definition.go`; see [the domain model](domain-design.md).

## 12. Balance and ownership map

| Concern | Source of truth |
|---|---|
| Player and collectible constants | `internal/parameter/gameplay.go`, `player.go`, `collectible.go` |
| Species tuning | `internal/parameter/{drain,quasar,swarm,storm,kraken,devourer,pylon,snake,eye,tower}.go` |
| Magic square kinds and their effects | `component.SquareKinds`, `internal/parameter/square.go` |
| A vision's edge, fronts and burning; its image, times and tint | `internal/parameter/visual/vision.go`; the scenario showing it, as `magic`'s `[macros.Vision]` |
| Boost kinds, their reach and their looks | `component.BoostSpecs`, `internal/parameter/boost.go`, `internal/parameter/visual/boost.go` |
| Weapons, combat matrix and profiles | `internal/component/weapon.go` (`WeaponSpecs`), `internal/profile/combat.go`, `internal/parameter/combat.go`, `player.go`, `tracer.go`, `internal/system/combat.go` |
| Drop tables and rewards | `internal/profile/loot.go`, `internal/component/loot.go`, `internal/parameter/loot.go`, a scenario's `[loot]` and `[drops]` (`internal/behavior/loot.go`) |
| Drop routing and homing | `internal/system/loot.go`, `internal/profile/homing.go` |
| Environment effects | `internal/system/environment.go`, `internal/parameter/environment.go`, `internal/profile/mass.go` |
| System behavior | Matching files in `internal/system` |
| Fighter campaign | `internal/asset/scenario/*.toml` |
| External scenarios | `wad/scenario/base/*` |

Changing a number in `parameter` changes a mechanic; changing a transition in
TOML changes when that mechanic is invoked. Keep that distinction intact when
adding a campaign or balancing a system.

Readings that bound a balance, taken on `magic`:

- A cursor's pulse, ray and blast land on every member they cover, so what they take
  off a body does not fall as a crowd grows: the emitter alone at three charges ends
  ten 30-point bodies a second. What presses a full loadout is a body's hit points
  and speed against its walk, never their number, and a strike that ends whatever it
  faces every 2 s outruns any rank, which is why `magic`'s strike ends every rank and
  reaches two shield reaches of the square's middle (`SquareStrikeReach`).
- Dust blown as it leaves the shield meets few bodies, which the gust has just thrown
  back: over four minutes with each kind on a line, the mean of eight seeds, `magic`'s
  blasts took 800 hit points at 120 by 40 and 410 at 200 by 60 so, and 6,850 and 5,880
  where the dust was thrown out after them and left 3 s to ripen.
- Species nothing kills gather without bound: with no weapon wearing them, `magic`'s
  wave bodies passed 700 in nine minutes. A cap is the scenario's, a
  `StatusIntCompare` on `behavior.count` that holds the gateways, and bodies that
  stand without dying spend it, so enough of them stop every gateway, and the game
  with them.
- Fighter's swarm is no body for a scenario with a small shield: it charges at its
  target enraged, which refuses the shield's knockback, and costs 1,000 energy a tick
  inside it (`profile.Contact`, at fighter's scale). `magic`'s carrier is a declared
  species for that, its touch the scenario's.
- What a wind does to a body is
  [Generic kinetic §6](generic-kinetic.md#6-wind-as-the-first-environment-effect)'s.
