# Combat and weapons

How weapons are defined, who fires them, how their hits resolve, what a hit can
leave behind, and what crosses between instances. The domain rules cited as D-n
are in [the domain model](domain-design.md); per-weapon tuning is in
`internal/parameter`.

## 1. The boundary

A weapon belongs to its host's domain, and nothing about a weapon leaks into
another one.

| | Weapon on a cursor | Weapon mounted on a Shared host |
|---|---|---|
| Simulated by | the cursor's owner only (D-2) | every instance, identically |
| State | `WeaponComponent`, owner-authored (D-13) | `MountComponent` on the host, in the capture |
| Positions read | the predicted cursor cell (D-18) | Shared positions only, roster order on ties |
| Shots and visuals | Player-domain, on the owner alone | Player-domain, re-derived on every instance (D-6); a pulse is Shared |
| What crosses | impacts only: damage, knockback, stun, burn (D-3) | nothing |
| Hits on cursors | none (no PvP) | applied by each cursor's owner alone |

A peer never sees a remote cursor's orbs, tracers, projectiles, bolts, pulses or
rays, and never receives its loadout's behavior; it receives what that loadout
did to the Shared world, as the artifacts in §5. A mount raises only local
events: its cursor hits go through `strikeCursor`, which acts only on a cursor
this instance simulates, and its pulse is a Shared entity every instance advances.

## 2. Layers

```mermaid
flowchart LR
    Spec["WeaponSpecs by WeaponType"] --> Weapon["weapon (player): cursor loadout"]
    Spec --> Mount["mount (shared): hosted weapons"]
    Weapon --> Delivery["tracer · lightning · missile · pulse · bullet · ray"]
    Mount --> Delivery
    Delivery --> Combat["combat profiles: species targets, statuses"]
    Delivery --> Strike["strikeCursor: cursor targets"]
    Delivery --> Presented["pulse, tracer, ray, missile, bullet and lightning components"]
```

`component.WeaponSpecs` is the one table of weapon kinds: status name, delivery,
combat attack family, cursor cooldown and charge cap, whether the kind is innate
and fires from the cursor, the cardinals a tracer volley covers (`Directions`),
the hosted range and the `CursorDamage` a hosted hit costs (`HostedDamage`), and
what the kind gains at its cap (§4). A new kind adds a row; drivers and renderers
index by kind.

| Kind | Delivery | On a cursor | Mounted |
|---|---|---|---|
| Gun | tracer | innate; one streak per cardinal from the cursor, direct damage on contact, the polarity's glyph effect along the way | none |
| Rod | lightning | direct hit per unique nearest target, bolt from the orb | zaps the aimed cursor |
| Launcher | missile | one homing missile per charge; the blast is explosion geometry | one hostile missile that homes on cursors |
| Disruptor | pulse | a pulse on the orb's cell when a target is inside it, striking once: area damage and stun | a Shared pulse riding its host, striking every cursor inside it; storm's green circle is one |
| Turret | bullet | one spread bullet per charge, direct damage | hostile bullets; storm's red circle is one |
| Emitter | ray | timed ray from the cursor through its orb, fired while a target is assigned, sweeping as the orb orbits; at the cap it is sustained (§4) | warns, fires, rests along a locked ray |

## 3. Drivers

**`weapon`** (player) owns cursor loadouts: charges and cooldowns, one orb per
held kind that has one, and firing on main fire. A cursor is built holding one
charge of each innate kind, the gun; loot grants the other kinds, and the
campaign's tower victory a gun lane; a zero crossing of the cursor's energy clears
the loot kinds and keeps the gun; `EventWeaponRemoveRequest` takes any kind, the
gun included, for a region fought without it, and `EventWeaponSetRequest` (`:w`)
sets a kind's charges, capped at its maximum, 0 taking it. Aimed deliveries
share one nearest-target query from the cursor, sized to the largest ready
loadout; every shot leaves from its kind's orb, or the cursor while the orb is
unplaced or the kind has none. The orbs circle two columns past their cursor's
shield, whatever its radius (`WeaponSystem.orbit`). Spread draws from the Player
stream.

Tracers are the weapon system's own, as rays are: the gun's volley spawns one
per direction and lane, and every tick each sweeps its row or column cell by
cell, striking the first wall or combatant it meets and draining its trail
there. A tracer takes the cursor's polarity when fired: a positive one turns the
red glyphs it crosses into blossom, a negative one turns blue ones green and
releases decay from them.

**`mount`** (shared) fires the one weapon a Shared host carries. A scenario attaches
it with `EventMountRequest` (host, weapon, interval, range, muzzle, lane, width, the
`energy` and `heat` a hit costs, and a `pulse` table), capturing the host from
`EventSpeciesCreated` as a gateway is attached; a species may set the component
itself, and a behavior program's `[prototype.mount]` is that request for each of
its instances ([FSM reference](fsm-reference.md#behavior-programs)). `spread_ms`
draws each host's interval that far either side of the one asked, seeded from the
tick and the host as a shot's spread is, so hosts mounted alike fire apart on
every instance alike. A width or a muzzle past the widest map mounts nothing. Each
tick it:

- aims at the nearest cursor within range, aspect-corrected, from Shared positions;
- fires when ready and, under `MountArmed`, only while the host holds `Armed`;
- leaves a shot from the host pushed `Muzzle` cells toward the aim;
- seeds a shot's spread from the tick and the host, never a stream, so store order
  and a correction's replay cannot reorder draws (D-8).

A ray is a `vmath.Ray` in a `RayComponent`: any angle, run to the first wall or
the map edge, one width up to its knee and another past it, each a count of columns
across on screen that `Widen` turns into cells for the way the ray runs, three rows
along the columns for five columns along the rows. A cursor's ray sits on its orb:
laid every tick from the cursor through the orb, one cell wide to the orb and
`RayWidth` past it, so it sweeps as the orb orbits. It strikes every tick, and
combat's per-player, per-weapon immunity rates each target, because a sweep crosses
a far target in about one tick. More charges fire longer and multiply its area hits'
damage through `Scale`; its cooldown runs from firing, so they also fire more of it.

A ray mount cycles on its host's `RayComponent`: at rest until ready, then a
warning with the ray laid and locked (its lane, or straight at the aim), then firing,
striking the cursors inside every `RayHitInterval`, then rest for its interval. A
laned ray needs no cursor in range; that is the map's obstacle. Width is the
mount's to set; a cursor's is fixed.

Storm's red and green circles carry mounts, their rows in `circleVariants`, which
the storm arms from its machine's flags after each step, so an attack fires from
the step that opens it and a stunned or cursorless circle's mount is disarmed. The
red's turret fires a bullet a tick of its burst, the storm renderer drawing the
muzzle at its aim while armed; the green's disruptor fires one pulse an attack. A
behavior program flagging a state `Armed` arms its body's mount the same way.

**`pulse`** (dual) advances every pulse, an entity of its own in its firer's
domain: a cursor's disruptor makes a Player-domain one that stays on its orb's
cell, a mount a Shared one riding its host, which the mount names `Live` and fires
no other while it lasts. Each tick a pulse ages, swells from `PulseGrowStart` of its
radius to all of it over `Grow`, and strikes inside the size it has reached every
`HitInterval`, or once as it fires; it ends after `Duration` unless `Sustained`. A
ridden pulse ends with its host or once its mount names another, and holds, neither
aging nor striking, while a `MountArmed` mount is disarmed, so a stun holds the
green's attack and its pulse alike. A cursor's strike resolves its drains locally
and crosses its geometry (§5); a mount's strikes each cursor inside it through
`strikeCursor`. `WeaponSpecs` holds the kind's `PulseSpec` and a mount overrides it
field by field, as it overrides `Damage`: a scenario writes `pulse = { radius,
duration_ms, sustained, grow_ms, hit_interval_ms, style, attack, charged }`, style
`ring`, `glow`, `hidden` or `wave`. A death wave is a cursor's pulse no weapon
holds, `component.DeathWave`: fired on `EventDeathWaveRequest` from the cursor's
cell, it grows from nearly nothing (`PulseSpec.Start`) to the map's far corner, or to
the reach its request names short of it, over `DeathWaveGrow` or the time its request
names, and strikes every tick under the `death_wave` family, whose rows take every
hit point of a drain, a swarm, an eye and a snake, and so of a data species on the
swarm row. A mount's pulse carries its attack family and charge,
but the cursors it strikes take only its `CursorDamage` until cursors take a
family's effects (todo: PvP).

## 4. At the charge cap

Charges only rise, so a kind at `MaxCharges` keeps its cap effect until the
loadout is lost. The row names the effect; a zero field leaves the kind as it
is below the cap.

| Kind | At the cap | Row |
|---|---|---|
| Gun | three lanes per direction, one row or column apart; two charges give two. On a scenario's upgrade path it holds a charge per level and its last level is the cap | `MaxCharges`, or `GunLevels` on a path |
| Rod | each unique hit arcs once to the nearest other target within `ArcRange`, in the rod's own priority: a request of the same family from the struck cell, so the zap runs target to target; a target the volley struck or arced to is skipped, and nothing random decides a hit | `ArcRange` |
| Launcher | fires on `MaxedCooldown`, half its cooldown | `MaxedCooldown` |
| Disruptor | the pulse artifact carries `Charged`, and the pulse profile's `Charged` chain burns every hit entity (§5) | the profile |
| Turret | streams between waves: a wave arms a per-kind timer the weapon system ticks only while that wave's cooldown runs, firing `Stream` bullets at the nearest target every `WeaponStreamInterval` without resetting the cooldown or flashing the orb; the timer is its author's alone, so a new author's starts over at most one interval late | `Stream` |
| Emitter | the ray is sustained while main fire is held: every fire request, taken by the main cooldown or not, lights a ray on the orb where none burns, needing no target, and renews its `RayHold`; a held ray stays at full strength, a timed ray still burning converting in place; main fire resets no cooldown and flashes no orb; when the hold lapses the ray burns out as a timed one | `Sustained` |

## 5. Resolution, statuses, and what crosses

Hits on species resolve through the profile matrix in `internal/profile/combat.go`,
`[attack][attacker][defender]`: damage type and value, knockback, the status it
leaves, chains. The damage type picks the resolver: direct, area, or over-time,
which leaves its status instead of taking hit points. Damage allowances are per player and attack
family within the target's immunity window (D-3); chained effects keep their
originating weapon's allowance. Knockback and status immunity each cover all players
and weapons; a knockback stronger than the one that opened the kinetic window
resets it and lands. A data species is hit by a row of its own
(`profile.DataRow`, built in `NewCombatSystem`): its combat row's profiles, each
family dealing the damage and leaving the status and knockback its prototype's
`attacks` name. One with a mass of its own is pushed as its row's profile pushes
that mass (`AttackProfile.Reweigh`), so a heavier one is knocked back less.
Species-authored invulnerability is the ward status and blocks every
weapon's damage. A container header is no target at all: no finder, blast or
request names it, so the Devourer's body, one, loses only what `DevourerSystem`
feels its guts lose. No target finder or blast reads the profile matrix: they take
any header with a `Combat` that is no `CompositeTypeContainer` and not on the
player's side, so a kind dropped from `cursorDefenders` takes no damage but still
draws every aimed shot, and a body nothing may hit is a container, as an `inert`
pylon is. A damaging hit on a unit leaves what it landed on beside the hit flash
(`CombatComponent.HitEntity`: the unit, or the member struck, the middle one of an
area's), which a renderer of a large body reads to light where the hit landed, as
a gut's does; the digest compares neither.

A status is one slot per kind on `CombatComponent`, no stacking: remaining time, a
period and its timer, a magnitude, the crediting cursor and the family it records
under. Combat ages every slot each tick, and what each kind does is its row of
`component.StatusSpecs`: whether it holds its body still, which every species reads
as `CombatComponent.Held`, whether a body shielded from being moved refuses it,
whether a hit while it runs lengthens it or leaves it to run out, whether it lands
on the member an ablative hit struck, and what its tick does. A profile with
`CombatEffectStatus` leaves its `Status` through one path, `CombatSystem.applyStatus`,
for its `Duration`, the status's own when it names none. The ward is the one slot a
hit never writes: quasar shields, storm phase, the shielded snake head and a data
species' `Shielded` state refresh it from their own systems, and combat refuses every
hit's damage and every tick while it runs; each of the four also shields its body
from being moved (`unmovable`). Stun holds its body still and is never refreshed
while it runs, so a target under fire from two players still leaves it. Burn is the
charged pulse's chained over-time attack, `CombatAttackBurn`: `BurnDamage` every
`BurnPeriod` for `BurnDuration`, the last refresher credited, each tick recorded
under the burn family, flashing the target and setting `LastDamagedBy` on it and its
header. Nothing spends the burn family's immunity, so only a ward refuses a burn or
its tick; a tick spends no window, so a player's own burn never blocks their direct
hits. Confuse, the area family `CombatAttackConfuse`, which nothing in play lands,
kicks its body `ConfuseKick` cells a second a way its tick and entity draw each
`ConfusePeriod` for `ConfuseDuration`, beside whatever steers it. Haul, a chain
boost's, holds its body and steps it each tick toward the ring its magnitude in
columns round the cursor that left it, arriving as it runs out, kept on the map and
off walls; a body shielded from being moved refuses it. The digest names every slot
field, so a status is compared state.

A boost's hits are its cursor's ([Gameplay §5](gameplay.md#boost)), landed by
`BoostSystem` on the cursors its instance simulates. `gale` is a direct family of
no damage whose knockback is a throw at the speed its hit carries, the wind's where
the target stands (`AttackProfile.Wind`), by the target's mass alone
(`profile.throw`), a Kraken's too, which `KrakenSystem` lets carry the body while
the window the throw opened runs. `blade` and `sweep` are area families of
`CombatDamageBlade`, more than any body holds, on each target a blade's arc or a
ray covers, naming the members covered. `chain` is a direct family of
`CombatDamageChain`, all a drain holds, that leaves haul on what lives of the drains
and the composites that move by a header of their own. A quad multiplies
damage in the hit, since only its owner holds the boost (D-13): every direct, area
and explosion request carries a `Scale`, 1 unless its owner's quad scales its
family as it fires, which the resolver multiplies the profile's damage by and a
chain's follow-ups inherit. A boost's drop blowing up (`blastLoot`) is a special-fire
center at a `Scale` of `LootBlastScale` (5), times its owner's quad's as far as the
byte holds. A receiver takes a crossed hit's no higher than `BoostScaleMax`, times a full
ray's charges for an area's.

A magic square's attack is that of the cursor standing on it, which owns and
originates it, so a kill is that cursor's: `strike` takes whatever hit points a
body on the swarm row holds (`CombatDamageSquareStrike`), or what a data species'
row gives it a member struck, on every target with a member where it lands
(`SquareSystem.land`, the weapons' own `FindTargetsIn`): the firing edge's side of
the map within reach (`SquareComponent.Strikes`) or the attack orb's corona. A spell,
whichever kind fills it, is that cursor's death wave (§3) in the kind's color, out to
the map's far corner in `SquareSpellWave`. A family lands alike from every attacker,
which a data species' row takes as given, so the strike is a family of its own. A hit
that takes hit points records its family
(`CombatComponent.LastAttack`, read only on a kill a hit brought:
`CombatAttackType`'s zero is `tracer` and `CombatAttackNone` is -1, so the field
reads tracer until a hit writes it), and a data species killed dies by that row's
`death`, its prototype's unless the row names one, so a scenario tells its kinds of
kill apart. The square's defense boosts that cursor, and the shield's push and drain
are the cursor's own; with the shield down the square lands each body on its blocks
itself, once a touch (`SquareSystem.breach`): the body's contact through
`strikeCursor`, which is heat, and the shield family's knockback.

Hits on cursors are `CursorDamage`: energy through an active shield, heat without
one, and what neither pays is owed ([Gameplay: Energy](gameplay.md#energy)).
Projectiles find the cursor they touch with `CursorContactAt`, shields
first. Species contact costs `profile.Contact` through `strikeCursor`, a data
species' its prototype's contact: `strikeContacts` for composites, with the
shield's impact crossing, and a footprint test (`footprint.touches`) for the
hundreds of cells of a Kraken and the thousands of a Devourer, which strikes a
cursor once a tick however much of its body and guts touch it.

| Cursor weapon hit | Artifact |
|---|---|
| Tracer, rod, turret bullet on a Shared target | one direct request stamped Shared (stamped class) |
| Missile blast, disruptor pulse | explosion geometry: center, radius, attack, owner, and whether the weapon was at its cap |
| Special-fire detonation | one batch of explosion centers sharing radius, attack and owner |
| A boost's drop blowing up | explosion geometry: center, radius, attack, owner, scale |
| Ray on a Shared target, each tick it covers it | area crossing: target, member set, owner, scale |
| Blade or sweep on a Shared target, each tick it covers it | area crossing: target, member set, owner |
| Gale throw, chain on a Shared target | one direct request stamped Shared |
| Any hit on a drain | local; drains are Player-domain |

Follow-ups are derived, never transported (D-5). A chain starts at the cell its hit
landed on, read as the hit resolves, so whatever a follow-up does from its origin
starts at the impact. The tracer's impact chains into a lightning direct attack
whose energy-drain effect draws the zap from the cursor as it lands; a charged
pulse's area hit chains one burn request per hit entity, the same on every instance. A rod draws its bolt from its orb as it fires, and an
arc's from the struck target, since on a guest the hit lands a playout lead later
(D-18); the hit's drain then pays and draws nothing.

## 6. Presentation

Renderers draw only what exists on their instance. Orbs take their kind's color
from `orbPalette` and show the bullseye at the cap. A discharge's `WeaponPalette`
is positive or negative by the cursor's energy, or hostile for a mount; a tracer
keeps the palette it was fired with and draws as a background-only trail that
contracts as it drains. A pulse draws from its component in its `PulseStyle`: a
ring of ripples over what it strikes, a glow under the species that carries it,
whose hostile color is the storm's green, nothing when hidden, or a wave, a flat
band behind its edge, in its own `Color` where a death wave's request named one. Rays
are drawn straight from their `RayComponent`: a white core, sides in the palette where
the ray widens, a mount's warning as its core line alone, and from the orb out where
the cursor's shield hides the stem (`ShieldComponent.Stemless`, a magic square's).
Missiles and bullets draw hostile colors from their `Hostile` flag; lightning uses its color table. A bolt's ends name
entities, each drawn this frame where its entity is, the local cursor at its D-18
prediction, and a spawn's cells only once the entity is gone. The bolts one end
sends in a tick, or one target takes, share a trunk where their ways lie close, and
it forks to each ([Rendering §7](rendering.md#7-layer-inventory)); each is still a
bolt and a hit of its own. Each has a 256-color path.

## 7. Tick order

`weapon` runs early with the player state and advances tracers last in its tick.
Host species run next, then `mount` after every host so a host arms before its
mount fires, then `pulse`, so a pulse strikes from the tick it is fired, then
`combat`, which also ages statuses and lands burn ticks and haul steps. Lightning, missile and
bullet integrate after combat; `transient` ages explosion centers late.

## 8. Adding a weapon

1. Add the kind to `WeaponType` and its row to `WeaponSpecs`, with parameters; an
   innate kind sets `Innate` and `FromCursor`, a cap effect fills its field.
2. Reuse a delivery, or add one with a case in `WeaponSystem.fireLoadout` and
   `MountSystem.fire`.
3. Give its attack family a profile against every cursor defender; an over-time
   family sets `Status`, `Period` and `Duration`.
4. Add its orb colors, loot type with its `LootSpecs` and `LootVisuals` rows, and
   a tier in `profile.Drops`, unless it is innate; a scenario's kinds charge it by
   name (`weapon = "<name>"`) once `WeaponSpecs` holds it.
5. A player-domain push of a replicated event must be named in `crossingPushes`
   with the artifact it crosses; `TestEventClassMatchesSystemProfile` enforces it.

Telemetry: the `weapon` card holds the loadout, orbs and tracers in flight,
the `weapon.fired` and `weapon.rejects` groups the counters, `weapon.tracer_*` the
sweep; the `combat.damage.family` group is the damage each attack family deals,
which is how a weapon's effect reads; `combat.effect_<status>`,
`combat.refused_<status>` and `combat.ticks_<status>` count each status left, refused
and ticked; `mount`, `pulse`, `missile` and `bullet` hold their own.
