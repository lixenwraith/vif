package behavior

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/parameter/visual"
	"github.com/lixenwraith/vif/internal/profile"
	"github.com/lixenwraith/vif/pkg/machine"
)

const warden = `
initial = "Roam"
suspend = { guard = "Stunned" }

[prototype]
width = 4
height = 2
header = { x = 1, y = 0 }
hp = 40
combat = "swarm"
mass = 2.0
drops = "swarm"
contact = { energy = 1000, heat = 10 }
lifetime_ms = 35000
frames = [{ glyphs = ["▄▀▀▄", "▀▄▄▀"] }, { glyphs = ["▀▄▄▀", "▄▀▀▄"] }]
pattern_ms = 500
color = { r = 200, g = 120, b = 40 }
fg = [{ r = 240, g = 160, b = 60 }]

[states.Roam]
on_update = [{ action = "Home" }]
transitions = [{ trigger = "Tick", guard = "TargetDistance", guard_args = { op = "gt", cells = 12 }, target = "Wind" }]

[states.Wind]
duration_ms = 1500
flags = ["Enraged"]
on_enter = [{ action = "Telegraph", payload = { color = "cyan" } }]
on_update = [{ action = "Freeze" }]
on_exit = [{ action = "CancelTelegraph" }]
cues = [{ at = 800, action = "Materialize", payload = { spawn = "swarm" } }]
transitions = [{ trigger = "Timeout", target = ["Strike", "Roam"] }]

[states.Strike]
duration_ms = 800
flags = ["Shielded"]
probe = "ResolveTarget"
on_enter = [{ action = "StoreTarget" }]
on_update = [{ action = "ChargeToStored" }]
transitions = [{ trigger = "Timeout", target = "Roam" }, { trigger = "AfterTick", guard = "HitWall", target = "Roam" }]

[[global]]
from = ["Wind", "Strike"]
guard = "Stunned"
target = "Roam"
`

const (
	flagEnraged = 1 << iota
	flagShielded
)

// testCtx is what the test verbs read and the log of what they ran
type testCtx struct {
	calls    []string
	distance int
	target   bool
	stunned  bool
	hitWall  bool
	signals  uint8
}

func testVocabulary() *Vocabulary[*testCtx] {
	v := NewVocabulary[*testCtx]()
	type distance struct {
		Op    dialect.Op `toml:"op"`
		Cells int        `toml:"cells"`
	}
	v.Predicate("TargetDistance", func(a *distance) (func(*testCtx) bool, error) {
		return func(c *testCtx) bool { return a.Op.Holds(c.distance, a.Cells) }, nil
	})
	reads := func(f func(*testCtx) bool) func(*struct{}) (func(*testCtx) bool, error) {
		return func(*struct{}) (func(*testCtx) bool, error) { return f, nil }
	}
	v.Predicate("Stunned", reads(func(c *testCtx) bool { return c.stunned }))
	v.Predicate("HitWall", reads(func(c *testCtx) bool { return c.hitWall }))
	v.Probe("ResolveTarget", reads(func(c *testCtx) bool { return c.target }))

	record := func(name string) func(*struct{}) (func(*testCtx), error) {
		return func(*struct{}) (func(*testCtx), error) {
			return func(c *testCtx) { c.calls = append(c.calls, name) }, nil
		}
	}
	type telegraph struct {
		Color string `toml:"color"`
	}
	v.Effect("Telegraph", func(a *telegraph) (func(*testCtx), error) {
		return func(c *testCtx) { c.calls = append(c.calls, "Telegraph "+a.Color) }, nil
	})
	type materialize struct {
		Spawn string `toml:"spawn"`
	}
	v.Effect("Materialize", func(a *materialize) (func(*testCtx), error) {
		return func(c *testCtx) { c.calls = append(c.calls, "Materialize "+a.Spawn) }, nil
	})
	v.Effect("CancelTelegraph", record("CancelTelegraph"))
	v.Effect("StoreTarget", record("StoreTarget"))
	v.Sustained("Home", record("Home"))
	v.Sustained("ChargeToStored", record("ChargeToStored"))
	v.Sustained("Freeze", record("Freeze"))
	v.Flag("Enraged", flagEnraged)
	v.Flag("Shielded", flagShielded)
	v.Integrate(func(c *testCtx) { c.calls = append(c.calls, "integrate") })
	v.Entered(func(c *testCtx) { c.calls = append(c.calls, "entered") })
	return v
}

func parse(t *testing.T, src string) map[string]any {
	t.Helper()
	doc, err := toml.NewParser([]byte(src)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestProgramsTakeIDsInSortedNameOrder(t *testing.T) {
	set, err := Compile(testVocabulary(), map[string]map[string]any{"b": parse(t, warden), "a": parse(t, warden)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := set.Names(); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("names %v, want [a b]", got)
	}
	for i, p := range set.Prototypes() {
		if want := component.SpeciesDataFirst + component.SpeciesType(i); p.Species != want {
			t.Errorf("program %s is species %d, want %d", p.Name, p.Species, want)
		}
	}
	g := set.Graph(0)
	for want, name := range []string{"Roam", "Strike", "Wind"} {
		if got := g.Name(component.BehaviorState(want)); got != name {
			t.Errorf("state %d is %q, want %q", want, got, name)
		}
	}
	if set.Initial(0) != 0 {
		t.Errorf("initial %d, want Roam (0)", set.Initial(0))
	}
}

// A prototype's frames compile to cells: a glyph per cell, none for a space, and a
// console's where the frame gives them, else the same, with the palette entries and
// attributes its other grids give, and the console pair
func TestAPrototypeLooksAsItsFramesSay(t *testing.T) {
	src := strings.Replace(warden, `{ glyphs = ["▀▄▄▀", "▄▀▀▄"] }`,
		`{ glyphs = ["▀ ▄▀", "▄▀▀▄"], glyphs256 = ["# -#", "-## "], fg = ["0  0", "    "], bg = ["    ", "0  0"], attr = ["B  D", "    "] }`, 1)
	src = strings.Replace(src, "pattern_ms = 500", "pattern_ms = 500\nbg = [{ r = 20, g = 10, b = 0 }]\nfg256 = 214\nbg256 = 52", 1)
	set, err := Compile(testVocabulary(), map[string]map[string]any{
		"glowing": parse(t, strings.Replace(src, "pattern_ms = 500", "pattern_ms = 500\nglow = true\nbar = false", 1)), "warden": parse(t, src)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if asked, plain := set.Prototypes()[0], set.Prototypes()[1]; !asked.Glow || !asked.Barless || plain.Glow || plain.Barless {
		t.Fatalf("a prototype asking to glow with no bar glows %t barless %t, one asking neither %t and %t", asked.Glow, asked.Barless, plain.Glow, plain.Barless)
	}
	look := set.Prototypes()[1].Look
	if len(look.Frames) != 2 || len(look.Frames[1]) != 8 {
		t.Fatalf("%d frames, want two of eight cells", len(look.Frames))
	}
	if !look.Console || look.Fg256 != 214 || look.Bg256 != 52 || look.Color != (color.RGB{R: 200, G: 120, B: 40}) {
		t.Fatalf("look %+v, want the console pair 214/52 and the prototype's color", look)
	}
	want := []component.LookCell{
		{Rune: '▀', Rune256: '#', Fg: 0, Bg: -1, Attr: terminal.AttrBold}, {Rune: 0, Fg: -1, Bg: -1},
		{Rune: '▄', Rune256: '-', Fg: -1, Bg: -1}, {Rune: '▀', Rune256: '#', Fg: 0, Bg: -1, Attr: terminal.AttrDim},
		{Rune: '▄', Rune256: '-', Fg: -1, Bg: 0}, {Rune: '▀', Rune256: '#', Fg: -1, Bg: -1},
		{Rune: '▀', Rune256: '#', Fg: -1, Bg: -1}, {Rune: '▄', Fg: -1, Bg: 0},
	}
	if !slices.Equal(look.Frames[1], want) {
		t.Fatalf("frame 1 %+v\nwant %+v", look.Frames[1], want)
	}
	if first := look.Frames[0][0]; first.Fg != -1 || first.Bg != -1 || first.Rune != '▄' || first.Rune256 != '▄' {
		t.Fatalf("a frame without grids compiled %+v, want its glyph alone, a console's too", first)
	}
}

// A kill leaves the effect a prototype's death names of its body, a scatter where
// it names none
func TestAPrototypesDeathNamesWhatAKillLeaves(t *testing.T) {
	for death, want := range map[string]component.DeathEffect{
		"": component.DeathScatter, `death = "none"`: component.DeathSilent, `death = "flash"`: component.DeathFlash,
		`death = "fadeout"`: component.DeathFadeout, `death = "scatter"`: component.DeathScatter,
	} {
		src := strings.Replace(warden, "mass = 2.0", "mass = 2.0\n"+death, 1)
		set, err := Compile(testVocabulary(), map[string]map[string]any{"warden": parse(t, src)}, nil)
		if err != nil {
			t.Fatalf("%q: %v", death, err)
		}
		if got := set.Prototypes()[0].Death; got != want {
			t.Errorf("%q: a kill leaves effect %d, want %d", death, got, want)
		}
	}
}

// A program's physics keys replace the default one by one: a program naming none
// flies the default, and one naming a few keeps the rest of it
func TestAProgramsPhysicsKeysReplaceTheDefaultOneByOne(t *testing.T) {
	src := strings.Replace(warden, "mass = 2.0", "mass = 2.0\nphysics = { speed = 12, dead_zone = 0.25, restitution = 0.3 }", 1)
	set, err := Compile(testVocabulary(), map[string]map[string]any{"plain": parse(t, warden), "tuned": parse(t, src)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, tuned := set.Prototypes()[0], set.Prototypes()[1]
	if plain.Homing != profile.BehaviorHoming || plain.Restitution != parameter.BehaviorRestitution {
		t.Errorf("no physics keys fly %+v at restitution %v, want the default %+v at %v",
			plain.Homing, plain.Restitution, profile.BehaviorHoming, parameter.BehaviorRestitution)
	}
	want := profile.BehaviorHoming
	want.BaseSpeed, want.DeadZone = 12, 0.25
	if tuned.Homing != want || tuned.Restitution != 0.3 {
		t.Errorf("speed 12, dead_zone 0.25 and restitution 0.3 fly %+v at restitution %v, want %+v at 0.3",
			tuned.Homing, tuned.Restitution, want)
	}
}

// A prototype's own rows take its keys over the rows they start from one by one:
// each attack family it names over its combat row's and its own death, and its
// materialize style, which the program names, over the swarm's
func TestAPrototypesOwnRowsTakeItsKeysOverTheRowsTheyStartFrom(t *testing.T) {
	src := strings.Replace(warden, "mass = 2.0", "mass = 2.0\n"+
		"attacks = { pulse = { damage = 0, status = false }, missile = { damage = 9, death = \"flash\" } }\n"+
		"materialize = { color = { r = 1, g = 2, b = 3 }, fill_ms = 100 }", 1)
	set, err := Compile(testVocabulary(), map[string]map[string]any{"plain": parse(t, warden), "tuned": parse(t, src)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, tuned := set.Prototypes()[0], set.Prototypes()[1]
	for atk := range component.CombatAttackTypeCount {
		// A family no swarm takes leaves its row empty but for the death
		want := component.AttackRow{Death: component.DeathScatter}
		base := profile.Defending(atk, component.CombatEntitySwarm)
		if base != nil {
			want.Damage, want.Effects = base.DamageValue, base.EffectMask
		}
		if plain.Attacks[atk] != want {
			t.Errorf("%s: no attacks key takes %+v, want the swarm row's %+v", component.CombatAttackNames[atk], plain.Attacks[atk], want)
		}
		switch atk {
		case component.CombatAttackPulse:
			want.Damage, want.Effects = 0, base.EffectMask&^component.CombatEffectStatus
		case component.CombatAttackMissile:
			want.Damage, want.Death = 9, component.DeathFlash
		}
		if tuned.Attacks[atk] != want {
			t.Errorf("%s: the tuned row takes %+v, want %+v", component.CombatAttackNames[atk], tuned.Attacks[atk], want)
		}
	}
	swarm := component.MaterializeStyles[component.SpawnTypeSwarm]
	want := swarm
	want.Name, want.Color = "plain", visual.RgbMaterialize
	if plain.Materialize != want {
		t.Errorf("no materialize key plays %+v, want the swarm's %+v", plain.Materialize, want)
	}
	want.Name, want.Color, want.Fill = "tuned", color.RGB{R: 1, G: 2, B: 3}, 100*time.Millisecond
	if tuned.Materialize != want {
		t.Errorf("the tuned style plays %+v, want %+v", tuned.Materialize, want)
	}
}

// A step runs the program's edges in the machine's phases with the test verbs:
// each line is what one step ran and the state it ended in. Every entry, the
// start's included, ends with the host's entered hook.
func TestACompiledProgramStepsAsItsStatesSay(t *testing.T) {
	set, err := Compile(testVocabulary(), map[string]map[string]any{"warden": parse(t, warden)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := set.Graph(0)
	var in machine.Instance[component.BehaviorState]
	c := &testCtx{}
	g.Start(&in, c, set.Initial(0), 0)
	if !slices.Equal(c.calls, []string{"entered"}) {
		t.Errorf("start ran %v, want the entered hook", c.calls)
	}
	step := func(dt time.Duration, setup func(), want string) {
		t.Helper()
		setup()
		c.calls = c.calls[:0]
		flags, suspended := g.Step(&in, c, dt)
		got := fmt.Sprintf("%s -> %s flags=%d suspended=%v", strings.Join(c.calls, ", "), g.Name(in.State), flags, suspended)
		if got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	ms := time.Millisecond
	step(100*ms, func() {}, "Home, integrate -> Roam flags=0 suspended=false")
	step(100*ms, func() { c.distance = 13 }, "Telegraph cyan, entered, Freeze, integrate -> Wind flags=1 suspended=false")
	step(1100*ms, func() {}, "Freeze, integrate -> Wind flags=1 suspended=false")
	step(100*ms, func() {}, "Materialize swarm, Freeze, integrate -> Wind flags=1 suspended=false")
	step(200*ms, func() {}, "Freeze, integrate -> Wind flags=1 suspended=false")
	step(100*ms, func() { c.distance = 0 }, "CancelTelegraph, entered, Home, integrate -> Roam flags=0 suspended=false")
	step(100*ms, func() { c.distance = 13 }, "Telegraph cyan, entered, Freeze, integrate -> Wind flags=1 suspended=false")
	step(1500*ms, func() { c.target = true },
		"Materialize swarm, CancelTelegraph, StoreTarget, entered, ChargeToStored, integrate -> Strike flags=2 suspended=false")
	step(100*ms, func() { c.hitWall = true }, "ChargeToStored, integrate, entered -> Roam flags=0 suspended=false")
	step(100*ms, func() { c.hitWall = false }, "Telegraph cyan, entered, Freeze, integrate -> Wind flags=1 suspended=false")
	step(100*ms, func() { c.stunned = true }, "CancelTelegraph, entered -> Roam flags=0 suspended=true")
	step(100*ms, func() {}, " -> Roam flags=0 suspended=true")
}

// TestAnEdgeLowersTheSignalItCommitsOn: Signaled passes while its program's signal
// is raised, the edge that commits on it lowers that one alone, and a state knows
// the signals its edges take
func TestAnEdgeLowersTheSignalItCommitsOn(t *testing.T) {
	head, _, _ := strings.Cut(warden, "[states.Roam]")
	program := func(top, states string) map[string]any {
		return parse(t, strings.Replace(head, `initial = "Roam"`, "initial = \"Hold\"\n"+top, 1)+states)
	}
	const states = `
[states.Hold]
on_update = [{ action = "Freeze" }]
transitions = [{ trigger = "Tick", guard = "Signaled", guard_args = { name = "dive" }, target = "Dive" }]

[states.Dive]
on_update = [{ action = "Freeze" }]

[[global]]
from = ["Dive"]
guard = "Signaled"
guard_args = { name = "retreat" }
target = "Hold"
`
	v := testVocabulary()
	v.Signals(func(c *testCtx) *uint8 { return &c.signals })
	set, err := Compile(v, map[string]map[string]any{"warden": program(`signals = ["dive", "retreat"]`, states)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const dive, hold component.BehaviorState = 0, 1
	if got := set.Declared().Signals["warden"]; !slices.Equal(got, []string{"dive", "retreat"}) ||
		set.Hears(0, hold) != 1 || set.Hears(0, dive) != 2 {
		t.Fatalf("signals %v, Hold hears %b and Dive %b, want dive then retreat, 1 and 10", got, set.Hears(0, hold), set.Hears(0, dive))
	}
	g := set.Graph(0)
	var in machine.Instance[component.BehaviorState]
	c := &testCtx{}
	g.Start(&in, c, set.Initial(0), 0)
	for _, s := range []struct {
		raise uint8
		state component.BehaviorState
		left  uint8
	}{{0, hold, 0}, {3, dive, 2}, {0, hold, 0}, {2, hold, 2}} {
		c.signals |= s.raise
		g.Step(&in, c, 50*time.Millisecond)
		if in.State != s.state || c.signals != s.left {
			t.Fatalf("raising %b: state %s holding %b, want %s holding %b", s.raise, g.Name(in.State), c.signals, g.Name(s.state), s.left)
		}
	}

	for name, c := range map[string]struct{ top, states, want string }{
		"undeclared": {`signals = ["dive"]`, states, `signal "retreat" is not one of dive`},
		"none":       {``, states, `signal "dive": the program declares no signals`},
		"suspend":    {`signals = ["dive", "retreat"]`, states, "only an edge takes a signal"},
		"twice":      {`signals = ["dive", "retreat", "dive"]`, states, `"dive" is declared twice`},
		"too many":   {`signals = ["a", "b", "c", "d", "e", "f", "g", "h", "i"]`, states, "9 signals, at most 8"},
	} {
		doc := program(c.top, c.states)
		if name == "suspend" {
			doc["suspend"] = map[string]any{"guard": "Signaled", "guard_args": map[string]any{"name": "dive"}}
		}
		if _, err := Compile(v, map[string]map[string]any{"warden": doc}, nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: compiled: %v, want %q", name, err, c.want)
		}
	}
}

// Every fault is an error that names its program, where it sits and the name or
// key at fault; a program with several faults reports each on its own line
func TestACompileErrorNamesProgramPlaceAndKey(t *testing.T) {
	cases := []struct {
		name      string
		old, new  string
		want      string
		wantLines int
	}{
		{"sustained", `action = "Home"`, `action = "Hover"`, "behaviors.warden.states.Roam.on_update[0]: unknown sustained action 'Hover'", 1},
		{"effect", `action = "Materialize"`, `action = "Materialise"`, "behaviors.warden.states.Wind.cues[0]: unknown effect 'Materialise'", 1},
		{"flag", `flags = ["Enraged"]`, `flags = ["Angry"]`, "behaviors.warden.states.Wind.flags[0]: unknown flag 'Angry', not one of Enraged, Shielded", 1},
		{"state", `from = ["Wind", "Strike"]`, `from = ["Wind", "Strik"]`, "behaviors.warden.global[0].from[1]: unknown state 'Strik'", 1},
		{"target", `target = ["Strike", "Roam"]`, `target = ["Strike", "Rome"]`, "behaviors.warden.states.Wind.transitions[0].target[1]: unknown state 'Rome'", 1},
		{"key", `on_update = [{ action = "Home" }]`, `on_update = [{ action = "Home", delay_ms = 5 }]`, `behaviors.warden.states.Roam.on_update: unknown key "delay_ms"`, 1},
		{"payload key", `payload = { color = "cyan" }`, `payload = { colour = "cyan" }`, `behaviors.warden.states.Wind.on_enter[0]: action 'Telegraph': payload: unknown key "colour"`, 1},
		{"no payload", `action = "CancelTelegraph"`, `action = "CancelTelegraph", payload = { now = true }`, "behaviors.warden.states.Wind.on_exit[0]: action 'CancelTelegraph' takes no payload", 1},
		{"guard arg", `op = "gt"`, `op = "far"`, `behaviors.warden.states.Roam.transitions[0]: guard 'TargetDistance': op: "far" is not one of`, 1},
		{"probe as guard", `guard = "HitWall"`, `guard = "ResolveTarget"`, "behaviors.warden.states.Strike.transitions[1]: guard 'ResolveTarget': probe verb, not a guard", 1},
		{"effect on update", `on_update = [{ action = "Home" }]`, `on_update = [{ action = "StoreTarget" }]`, "behaviors.warden.states.Roam.on_update[0]: action 'StoreTarget' is an effect", 1},
		{"sustained on enter", `on_enter = [{ action = "StoreTarget" }]`, `on_enter = [{ action = "Home" }]`, "behaviors.warden.states.Strike.on_enter[0]: action 'Home' is sustained", 1},
		{"guarded timeout", `{ trigger = "Timeout", target = "Roam" }`, `{ trigger = "Timeout", guard = "HitWall", target = "Roam" }`, "behaviors.warden.states.Strike.transitions[0]: a Timeout takes no guard", 1},
		{"trigger", `trigger = "AfterTick"`, `trigger = "OnTick"`, "behaviors.warden.states.Strike.transitions[1]: trigger 'OnTick' is not Timeout, Tick or AfterTick", 1},
		{"fallback", `target = ["Strike", "Roam"]`, `target = ["Strike"]`, `behaviors.warden: machine: timeout edge 1 from state "Wind": every candidate can fail and no fallback is declared`, 1},
		{"combat row", `combat = "swarm"`, `combat = "drain"`, `behaviors.warden.prototype: combat "drain" is not one of swarm, quasar`, 1},
		{"homing name", `mass = 2.0`, "mass = 2.0\nhoming = \"swarm\"", `behaviors.warden.prototype: unknown key "homing"`, 1},
		{"physics key", `mass = 2.0`, "mass = 2.0\nphysics = { sped = 9.0 }", `behaviors.warden.prototype.physics: unknown key "sped"`, 1},
		{"negative physics", `mass = 2.0`, "mass = 2.0\nphysics = { drag = -1.0 }", `behaviors.warden.prototype: physics: drag -1 is negative`, 1},
		{"physics past any body's", `mass = 2.0`, "mass = 2.0\nphysics = { speed = 100001.0 }", `behaviors.warden.prototype: physics: speed 100001 is past 100000`, 1},
		{"no accel", `mass = 2.0`, "mass = 2.0\nphysics = { accel = 0.0 }", `behaviors.warden.prototype: physics: accel 0 never homes`, 1},
		{"restitution", `mass = 2.0`, "mass = 2.0\nphysics = { restitution = 1.5 }", `behaviors.warden.prototype: physics: restitution 1.5 keeps more speed than a bounce met`, 1},
		{"arrival drag alone", `mass = 2.0`, "mass = 2.0\nphysics = { arrival_drag = 2.0 }", `behaviors.warden.prototype: physics: arrival_drag 2 ramps in over an arrival_radius, and that is 0`, 1},
		{"drops", `drops = "swarm"`, `drops = "tower"`, `behaviors.warden.prototype: drops "tower": that table drops nothing`, 1},
		{"entrance", `mass = 2.0`, "mass = 2.0\nentrance = \"fly\"", `behaviors.warden.prototype: entrance "fly" is not one of materialize`, 1},
		{"negative entrance", `mass = 2.0`, "mass = 2.0\nentrance = \"materialize\"\nentrance_ms = -5", `behaviors.warden.prototype: entrance_ms -5 is negative`, 1},
		{"entrance duration alone", `mass = 2.0`, "mass = 2.0\nentrance_ms = 250", `behaviors.warden.prototype: entrance_ms 250 times no entrance: the species stands at once`, 1},
		{"death", `mass = 2.0`, "mass = 2.0\ndeath = \"particle\"", `behaviors.warden.prototype: death "particle" is not one of none, flash, fadeout, scatter`, 1},
		{"glyph width", `{ glyphs = ["▄▀▀▄", "▀▄▄▀"] }, {`, `{ glyphs = ["▄▀▀", "▀▄▄▀"] }, {`, `behaviors.warden.prototype: frames[0]: glyphs[0] "▄▀▀" has 3 cells, want width 4`, 1},
		{"frame height", `{ glyphs = ["▄▀▀▄", "▀▄▄▀"] }, {`, `{ glyphs = ["▄▀▀▄"] }, {`, `behaviors.warden.prototype: frames[0]: glyphs has 1 rows, want height 2`, 1},
		{"no frame", `frames = [{ glyphs = ["▄▀▀▄", "▀▄▄▀"] }, { glyphs = ["▀▄▄▀", "▄▀▀▄"] }]`, `frames = []`, `behaviors.warden.prototype: no frame`, 1},
		{"palette entry", `{ glyphs = ["▄▀▀▄", "▀▄▄▀"] }, {`, `{ glyphs = ["▄▀▀▄", "▀▄▄▀"], fg = ["0   ", "  1 "] }, {`, `behaviors.warden.prototype: frames[0]: fg[1] "  1 ": '1' is not a space or an entry of fg's 1`, 1},
		{"attribute", `{ glyphs = ["▄▀▀▄", "▀▄▄▀"] }, {`, `{ glyphs = ["▄▀▀▄", "▀▄▄▀"], attr = ["B  U", "    "] }, {`, `behaviors.warden.prototype: frames[0]: attr[0] "B  U": 'U' is not B, D or a space`, 1},
		{"body", `mass = 2.0`, "mass = 2.0\nbody = \"blimp\"", `behaviors.warden.prototype: body "blimp" is not one of craft`, 1},
		{"body palettes", `mass = 2.0`, "mass = 2.0\nbody = \"craft\"", `behaviors.warden.prototype: body "craft" takes the first 4 colors of fg and 1 of bg, which hold 1 and 0`, 1},
		{"console pair", `pattern_ms = 500`, `pattern_ms = 500` + "\nfg256 = 14", `behaviors.warden.prototype: fg256 and bg256 come together`, 1},
		{"one frame a period", `pattern_ms = 500`, `pattern_ms = 0`, `behaviors.warden.prototype: pattern_ms 0: 2 frames need a positive period`, 1},
		{"header", `header = { x = 1, y = 0 }`, `header = { x = 4, y = 0 }`, "behaviors.warden.prototype: header {4, 0} outside the 4×2 footprint", 1},
		{"attack family", `mass = 2.0`, "mass = 2.0\nattacks = { punch = { damage = 1 } }", `behaviors.warden.prototype: attacks: "punch" is not one of tracer, shield`, 1},
		{"no status", `mass = 2.0`, "mass = 2.0\nattacks = { tracer = { status = true } }", `behaviors.warden.prototype: attacks: tracer: the swarm row takes no status from it`, 1},
		{"knockback", `mass = 2.0`, "mass = 2.0\nattacks = { pulse = { knockback = true } }", `behaviors.warden.prototype: attacks: pulse: the swarm row takes no knockback from it`, 1},
		{"negative damage", `mass = 2.0`, "mass = 2.0\nattacks = { ray = { damage = -1 } }", `behaviors.warden.prototype: attacks: ray: damage -1 is negative`, 1},
		{"attack death", `mass = 2.0`, "mass = 2.0\nattacks = { ray = { death = \"particle\" } }", `behaviors.warden.prototype: attacks: ray: death "particle" is not one of none, flash, fadeout, scatter`, 1},
		{"style timing", `mass = 2.0`, "mass = 2.0\nmaterialize = { fill_ms = -1 }", `behaviors.warden.prototype: materialize: fill_ms -1 is negative`, 1},
		{"silent style", `mass = 2.0`, "mass = 2.0\nmaterialize = { fill_ms = 0, hold_ms = 0, recede_ms = 0 }", `behaviors.warden.prototype: materialize: fill_ms, hold_ms and recede_ms play nothing`, 1},
		{"two faults", "hp = 40\ncombat = \"swarm\"", "hp = 0\ncombat = \"drain\"", "behaviors.warden.prototype: hp 0 is not positive", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(warden, tc.old, tc.new, 1)
			if src == warden {
				t.Fatalf("%q is not in the program", tc.old)
			}
			_, err := Compile(testVocabulary(), map[string]map[string]any{"warden": parse(t, src)}, nil)
			if err == nil {
				t.Fatal("compiled")
			}
			lines := strings.Split(err.Error(), "\n")
			if !strings.Contains(err.Error(), tc.want) || len(lines) != tc.wantLines {
				t.Fatalf("error %q\nwant %d line(s) holding %q", err, tc.wantLines, tc.want)
			}
			for _, l := range lines {
				if !strings.HasPrefix(l, "behaviors.warden") {
					t.Errorf("line %q does not name its program", l)
				}
			}
		})
	}
}

func TestAProgramNameKeepsToTheRules(t *testing.T) {
	doc := parse(t, warden)
	over := map[string]map[string]any{}
	for i := range parameter.BehaviorProgramsMax + 1 {
		over[fmt.Sprintf("w%d", i)] = doc
	}
	for _, tc := range []struct {
		programs map[string]map[string]any
		want     string
	}{
		{over, fmt.Sprintf("%d behavior programs, at most %d", parameter.BehaviorProgramsMax+1, parameter.BehaviorProgramsMax)},
		{map[string]map[string]any{"Warden": doc}, `program name "Warden" is not [a-z][a-z0-9_]*`},
		{map[string]map[string]any{"swarm": doc}, `program name "swarm" is a code species`},
		{map[string]map[string]any{"nugget": doc}, `program name "nugget" is a materialize style`},
		{map[string]map[string]any{"total": doc}, `program name "total" is reserved`},
	} {
		if _, err := Compile(testVocabulary(), tc.programs, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("error %v, want %q", err, tc.want)
		}
	}
}
