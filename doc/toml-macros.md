# TOML Macros

Decision record and authoring reference for macros in vif's TOML documents.
`lixenwraith/toml/macro` is the one expander; scenarios with their behavior
programs and maps, bot graphs, and the audio bank with a player's `sounds.toml`
and `music.toml` use it today, and the map editor is meant to.

## 1. Decision

**Context.** Scenario regions repeat whole shapes with a few values changed. Before
this change `wad/scenario/base/td` spent 716 region lines on about a dozen shapes: a
spawn request awaited with a capture and a timeout fallback (fifteen states), a
gateway attach (nine), guarded retargets on a tower's loss (fourteen actions), and
flank escalation mirrored per side. Copies drift, and a reviewer cannot tell a deliberate
difference from a stale one. Behavior programs
([Behavior machines §6](machine-design.md#6-data-species)) share the need, and so
will the map editor, whose placeable blocks are the same idea.

**Decision.** Macros are data in the document, expanded on the parsed tree
between parsing and `toml.Decode`:

- a macro is a `[macros.<Name>]` table with typed parameters, defaults, a doc
  string and a body, or in the body's place the macro it is written over and
  the arguments it fixes;
- an invocation is any table carrying a `macro` key, replaced by the body with
  the arguments substituted, and a body may compute a value from its parameters
  (§3);
- expansion is a pure function of the documents read, bounded, and deterministic.

**Consequences.**

- Nothing downstream of decode changes. The FSM, its validation, the schema and
  the runtime see plain tables, so a macro cannot express anything the dialect
  cannot.
- A scenario's macro files are scenario files: they enter `ScenarioFiles`, the
  digest, the size bounds and the transfer to a joiner. Equal bytes expand to
  equal graphs on every peer, and no identity field is added.
- Errors name the invocation path through every macro involved, for example
  `td_main.toml: states.TdSpawnQ1: macro "QuadrantTower": with.fallback_actions[0]:
  macro "Retarget": unknown argument "x"`; a macro over a base says `with` where
  one with a body says `body`. A key no bare key spells is quoted, and what an
  error repeats of a file is cut to 32 bytes and its path to 64 steps. A fault
  in a definition stands in the file that defines its macro, at its path there
  (§2).
- An editor reads and writes macros and invocations as ordinary tables with the
  same parser and encoder, and needs to understand expansion only to preview it.
- The expander lives in the TOML module (`lixenwraith/toml/macro`): it needs only
  parsed trees, and the audio engine's own module needs it outside vif. The bounds
  and the reserved keys went with it; this document stays the authoring reference.

## 2. Definitions

td's `SpawnAwait`, less its fallback actions, and `Pylon` written over it:

```toml
[macros.SpawnAwait]
doc = "Emit `request`; once `species` exists go to `next`, its entity in `capture`, else to `fallback`."
params = { request = "table", species = "string", capture = "string", next = "string",
           refused = "string", fallback = "string", timeout_ms = "int" }
defaults = { timeout_ms = 500 }
body = { parent = "Root", on_enter = ["${request}"], transitions = [
    { trigger = "EventSpeciesCreated", target = "${next}", guard = "PayloadSpeciesIn",
      guard_args = { field = "species", names = ["${species}"] }, capture_vars = { entity = "${capture}" } },
    { trigger = "${refused}", target = "${fallback}" },
    { trigger = "Tick", target = "${fallback}", guard = "StateTimeExceeds", guard_args = { ms = "${timeout_ms}" } },
] }

[macros.Pylon]
doc = "Spawn a pylon at (x, y) into gw_anchor and go to `attach`, or skip to `next`."
base = "SpawnAwait"
params = { x = "int", y = "int", attach = "string", next = "string" }

[macros.Pylon.with]
species = "pylon"
capture = "gw_anchor"
next = "${attach}"
refused = "EventPylonSpawnFailed"
fallback = "${next}"
request = { action = "EmitEvent", event = "EventPylonSpawnRequest", payload = { x = "${x}", y = "${y}" } }
```

- `params`: parameter name to type: `int`, `float` (an integer is accepted),
  `bool`, `string`, `table`, `array`, `any`, or `index`, an `int` whose default
  is its invocation's place in its `each`, counted from zero, and zero where the
  invocation stands alone. `macro`, `each` and `expand` are reserved.
- `defaults`: values for optional parameters; every other parameter is required.
- `doc`: one line for authors and for the editor's palette.
- `docs`: a line for each parameter it names, and `order`: the parameters in the
  order a form lists them, those it leaves out following by name. Neither
  changes what the macro expands to.
- `body`: any value: a table, an array, a string or a number.
- `base` and `with`, in place of `body` and never beside it: the macro is `base`
  with the arguments in `with` fixed.

A macro that is one invocation of another is written over it:

- `base` is a macro's name as written, never a template: a macro of the same
  file, in any order, or of a file read before it. `macro_files` are read in the
  order listed and the entry's own macros last. A macro that is its own base
  through any chain is an error.
- `with` holds arguments of the base and nothing else, so neither `macro` nor
  `each`, and is a template over the macro's parameters as a body is (§3).
- The base's parameters that `with` does not set stay open: the macro takes them
  with the base's type and default, as `Pylon` takes `timeout_ms`.
- `params` declares the macro's own: a new name (`x`, `y`, `attach`), or a name
  `with` sets, where the base's parameter is fixed and the macro's own stands
  under the name: `Pylon`'s `next` is where it skips to, and `SpawnAwait`'s is
  given `attach`. Declaring a name the base leaves open is an error.
- `defaults` gives or replaces the default of any of them, and `docs` its line,
  an open parameter keeping the base's until then. `order` is the macro's own.
- It expands exactly as the body `{ macro = <base>, <with>, p = "${p}" }` would,
  with a `p` for each open parameter: the same tree for the same budget (§4), one
  invocation deeper than its base.

Definitions are checked when read: a name that is not letters, digits and `_`
with no digit first, an unknown key, an unknown type, a default of the wrong
type, a reference or an expression naming no parameter, an expression that
cannot be read, a parameter nothing in its definition names and a `base` or
`with` breaking a rule above are errors before any use. A value in `with` written
without `$` that invokes nothing is checked against the base's type then, any
other at expansion.

Once the last of a scenario's macros is read, what each body, `with` and default
invokes by a name written out is checked too (`Set.Check`), whether a file places
the block or not: a macro no file defines, an argument the macro does not take,
one written out of the wrong type, a required one left out and a macro that
always reaches itself fail the load. A one-document scenario, a bot graph and a
bank's document are checked so when read (`ExpandDocument`). A name spelled from
arguments (`"${theme}Fg"`) is checked when it expands.

A fault in a definition, found when it is read or by that check, is placed where
it is written: in the file that defines the macro, at `macros.<Name>` and its
path there (`macros.toml: macros.Wait.body.transitions[0]: unknown macro
"Edge"`). The library's error carries the macro and the path (`macro.Error`), and
the loader keeps the file each macro came from. A name two files define names
both: `scenario.toml: macros.Wait: defined twice, first in macros.toml`.

## 3. References and expressions

Inside a body or a `with`, `${name}` names a parameter, in a string or in a key.
`$name` is the same reference, the longest name after the `$`, so the braces stay
where a letter, a digit or `_` follows (`"${id}_anchor"`).

- A string that is exactly one reference becomes the argument itself, of any type:
  `ms = "${timeout_ms}"` is the integer 500, `payload = "${payload}"` a table.
- Elsewhere the argument is spliced into the text, and must be a string, an
  integer or a boolean: `capture = "${id}_anchor"`.
- `$$` is a literal `$`; any other `$` there is an error.
- Only a body and a `with` are templates. An argument's own text is never
  scanned, so a `$` or `${x}` an author passes arrives as written.

Any other `${...}` is an expression over the macro's parameters, computed as the
document loads. It stands where a reference may: a whole string gives its value,
of any type, and in a text or a key it is spliced.

```toml
delay_ms = "${100 + button * 200}"          # recall: 300 for button 1
value = "${str(k)}"                         # recall: the key "1" for button 1
source_var = "anchor${(at + 1) % 4 + 1}"    # magic: the next gateway clockwise
```

- Values are integers, floats, booleans, strings, and the tables and arrays
  arguments hold. A number is written as a file writes one, unsigned (`7`,
  `0x1F`, `1.5`); a string between single quotes with no escapes (`'boss'`);
  `true` and `false`.
- A parameter reads as its type: a `float` parameter is a float however its
  argument was written.
- `+ - * / %` and a leading `-`. Integers are 64-bit and checked: an overflow
  and a division by zero are errors, and `/` and `%` truncate toward zero. A
  float on either side makes a float, and a result that is not finite is an
  error.
- `== != < <= > >=` compare two numbers or two strings, the first two also two
  booleans; `&&`, `||`, `!` and `c ? a : b` compute no more than they need.
- `t.name` is a table's field, `a[i]` an array's element from zero, and
  `t[key]` a field under a computed key. A missing field and an index outside
  the array are errors.
- `abs(x)`, `min` and `max` of two to eight, `len(array)`, `str(x)` of an
  integer or a boolean, `ord(s)` of a one-character string, `pi()`, and
  `range(n)`, `range(from, to)` and `range(from, to, step)`, an array of
  integers that leaves `to` out: `each = { delay_ms = "${range(0, 900, 300)}" }`.

An expression reads its macro's parameters and nothing else, so it is the same
on every peer and for every run: no operation is fused with another, a float is
never written into text, and a function whose result differs between machines
is not offered. It costs the budget (§4) a value for each term it computes.

## 4. Invocations

A table with a `macro` key is an invocation; its other keys are arguments, checked
against the parameters' types. Where it stands decides what it becomes:

- a value (a state, a payload, a guard argument): replaced by the expansion;
- an array element: an array expansion is spliced into the array, any other is
  one element;
- an array element with `each`: expanded once per element of the arrays `each`
  zips, each result spliced or appended as above.

```toml
[states]
TdP1TL = { macro = "Pylon", x = 20, y = 15, attach = "TdGwTL", next = "TdP1TR" }

[states.TdSetup]
on_enter = [
    { macro = "Zero", each = { name = ["setup_done", "setup_failed", "l_p1n"] } },
    { macro = "Announce", color = { r = 255, g = 255, b = 255 }, message = "GO" },
]
```

A state written as an invocation keeps its name in the key, so a chain reads as a
table of one line per state. `each` is a table of arguments, read once they are
expanded, and outside an array it is an error:

- an array is zipped, an element to an expansion; the arrays are all of one
  length, and with none `each` expands once;
- any other value is shared: every expansion takes it, as it takes an argument
  written beside `each`. Dummy's `each = { name = ["pad_x", "pad_left",
  "pad_right"], from = "cx", delta = [44, 42, 46] }` is three offsets from `cx`;
- an array in `each` is always zipped, whatever its parameter's type, so one
  every expansion takes whole is written beside `each`;
- a parameter named in `each` and also beside it is an error.

Bodies may invoke other macros, and arguments may be invocations: arguments are
expanded where they are written, then bound, then the body is instantiated. A
default that invokes is written as a `table` or `any` parameter's: it expands
when its parameter is used and is one value there, as the same invocation given
as an argument is, and one holding `each` is an error.

A table may hold `expand`: an invocation, or an array of them, where `each` may
stand as in any array. Each expands to a table, and the table holding `expand`
takes that table's keys beside its own, so one block writes several states:

```toml
[macros.Leg]
params = { name = "string", i = "index", to = "string" }
body = { "$name$i" = { parent = "Root", transitions = [{ trigger = "Tick", target = "$to" }] } }

[states]
Idle = { parent = "Root" }
expand = [{ macro = "Leg", name = "Hook", each = { to = ["Aim", "Fire"] } }]
```

`states` then holds `Idle`, `Hook0` and `Hook1`. Where two of them hold a table
under one key, the table's own or an expansion's, the two merge key by key at
any depth; any other two values under one key are an error that names the key.
A fault in a key an `expand` gave is placed on the invocation that wrote it
(`main.toml: states.expand[0]`), and `expand` is reserved as `macro` and `each`
are. An entry's root takes none, its top-level keys being read as written: a
block of states and a region is invoked under `[states]` and under `[regions]`.

A scenario can arrive from a peer, so expansion is bounded and passing a bound is
an error:

- a macro reached again through its own expansion, and invocations nested deeper
  than 32, a base counting as one;
- more than 2^18 values written by a scenario's files together: each value a
  body writes, a copied argument's or default's among them; each term an
  expression computes, each time, and a table or an array it gives, copied as
  a placed argument is; and a value more for each 256 bytes a text or a spelled
  key writes or a comparison of two strings reads. The loader passes every
  file's expansion one `macro.Budget` (td spends 1830, `cave` 6281); a
  one-document scenario, a bot graph and a bank's document each have their own;
- a file or a result nested deeper than 1000 levels, a file's invocations among
  them, one the argument of the next;
- a macro of more than 64 parameters, those its base leaves open among them;
- an expression of more than 256 terms or nested deeper than 32, a text or a
  key of more than 64 references, and a `range` of more than 2^16 elements;
- more than 2^16 parameters left open by bases through one set: each costs its
  macro what a declared one does, though no file writes it (td's four macros
  over a base take 14, `cave`'s four ranks 24).

A body is compiled when its macro is defined and instantiated in one pass, and an
error's path is built only when one is shown, so an expansion costs what it reads
and writes. Parsed and expanded, td (28 KB in 8 files) takes 1.09 ms where it took
2.73 ms, and `cave` (55 KB in 34 files) 2.17 ms where it took 7.7 ms; what the
bounds are for is the file that took seconds: a 196 KB file of one long key over
a long array took 6.1 s with no macro in it, and takes 1.5 ms.

## 5. Where macros live

- Scenario entry: defines its own `[macros]`, plus every file named by
  `macro_files = ["x.toml"]`, and invokes.
- Macro file: only `[macros]`.
- Region file, behavior program file, map file: define nothing, `[macros]` there
  being an error, and invoke.
- One-document scenario (`Machine.LoadScenario`), bot graph: define their own
  `[macros]` and invoke.

Every file of a scenario expands against the entry's one set, so a name defined
twice is an error rather than a shadow (§2). Macro file paths resolve like region
files, relative to the entry and never outside it. There is no built-in library:
a macro the binary supplied would expand differently on two builds holding the
same scenario bytes, which the digest could not see. A scenario that wants a
shared block library carries a copy. The language itself is the binary's, its
reserved keys and an expression's functions: a build that lacks what a scenario
uses is refused at the door by the protocol version, before it expands a file.

## 6. Shipped scenarios

`wad/scenario/base/td` keeps its blocks in `td_macros.toml`: spawn-and-await states for
towers and pylons, corner and flank gateways, flank escalation and its closing
state, tower-loss retargeting, kill-or-left-the-map exits, announcements and
resets. `Tower` and `Pylon` are written over `SpawnAwait`, `QuadrantTower` over
`Tower` and `FlankGateway` over `Gateway`. A flank's counters share a prefix
(`l_dead`, `r_p2_done`), so one `side` parameter names them. The embedded
campaign's `macros.toml` holds the tower region's corner pylon and gateway pair,
the quasar and storm regions' left-the-map exit, the gold cycle those two, the
Kraken's maze and the tower's run (`GoldSpawn`, `GoldWait`, `GoldActive`), and the
runners' body, their drop table and the state that sends one of a region's list
(`RunnerSend`).
`wad/scenario/base/cave`'s `macros.toml` holds the raiders' one attack cycle
(`RaiderStates`) and the stun edge (`RaiderStun`), `Raider`, which makes a whole
program of a look, stats and timings, the four ranks written over it, each fixing
its stats and timings, and each cave's palette and console color, which `Raider`
invokes by name (`{ macro = "${theme}Fg" }`); its scenario's states invoke three
more, `RaidRank` for each rank of the raid's climb, `Cave` to lay a stage's cave
and `Rush` for the boss stage's. A raider type's program file is one invocation at
its root: its rank's macro with its cave and its look, frames given as
`[[frames]]`. `dummy`, `magic` and `recall` are each one document that defines
its own; `armada` and `tutorial` define theirs in the entry, beside a corpus file.

`recall` and `magic` compute what their invocations zipped by hand. `recall`'s
`Show` takes a button and computes its delay (`"${100 + button * 200}"`), and
`Correct` and `Miss` the key the button answers to (`"${str(k)}"`), so each
`each` keeps its one column. `magic`'s `FloodTo` takes the gateway the flood
counts and spells the four clockwise from it (`"anchor${(at + 1) % 4 + 1}"`),
where it was given five columns. Both resolve to the trees they resolved to,
`recall` spending 771 values where it spent 735 and `magic` 2369 where it spent
2273.

A rewrite of scenario files that must leave what a scenario does alone is proven on
the resolved tree: a program under `tmp/` writes `fsm.ResolveScenario`'s result for
every folder holding a `scenario.toml`, keys sorted, each value with its kind and a
float by its bits, and the runs before and after compare by bytes. A change to how
a fault is placed is proven the same way on `fsm.Locate`: every path of each
resolved document, and one with a key each table lacks, placed before and after.
What a scenario spends (§4) is its `macro.Budget`'s `Spent`, and the parameters its
bases leave open are those `Set.Macros` marks `Open`: a scratch test in
`internal/fsm` reads both off the expansion `readExpanded` returns, the entry's
behaviors and regions loaded through it as `loadAndResolve` loads them.

## 7. Rejected alternatives

- **Text preprocessing** (m4, Go templates, includes with substitution). It breaks
  TOML structure, reports errors against generated text, and an editor cannot
  round-trip a file it would have to render first.
- **New engine actions per pattern** (`SetVars`, `SpawnAwait` as Go). Each widens
  every runtime's vocabulary to save authoring lines. A shape that is a mechanic
  still belongs in a system; a shape that is only repetition belongs here.
- **A built-in library.** Expansion would depend on the binary rather than the
  scenario's bytes (§5).
- **Loops beyond `each` and functions of an author's own.** A macro is the
  function and `each` the loop. With either of an author's own the format is a
  program: no bound on what it writes bounds what it runs, and a block's output
  no longer follows from its fields alone, which an editor needs. An expression
  (§3) has neither, reads its parameters only and is charged as it computes.
- **Decisions on live state.** An expression is computed as the document loads
  and reads nothing of a run. What depends on play belongs to the FSM's guards
  and variables, which every peer steps alike.

## 8. Next consumer

- **Map and scenario editor.** Blocks are macros and placed blocks are
  invocations, a block of several states one under an `expand` (§4); what a
  block's form needs is in [TODO](todo.md#read-a-blocks-form-from-its-macro).
