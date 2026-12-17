package std_test

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/fsm/std"
)

// TestAnEscalationCountsKillsSinceItsMark: a script marks where its window opens and
// gates on the kills since, so the status key keeps the game's total.
func TestAnEscalationCountsKillsSinceItsMark(t *testing.T) {
	const doc = `
[regions.storm]
initial = "Count"

[states.Count]
parent = "Root"
transitions = [
    { trigger = "Tick", target = "Escalate", guard = "StatusIntCompare", guard_args = { key = "kills.storm", since = "mark", op = "gte", value = 3 } },
]

[states.Escalate]
parent = "Root"
on_enter = [
    { action = "StatusToVar", payload = { key = "kills.storm", name = "mark" } },
    { action = "IncrementVar", payload = { name = "escalations", delta = 1 } },
]
transitions = [{ trigger = "Tick", target = "Count" }]
`
	event.EnsureRegistry()
	status := map[string]int64{}
	m := fsm.NewMachine[map[string]int64]()
	std.Register(m, std.Host[map[string]int64]{
		StatusInt: func(s map[string]int64, key string) (int64, bool) {
			v, ok := s[key]
			return v, ok
		},
	})
	if err := m.LoadScenario([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := m.Init(status); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ kills, escalations int64 }{{2, 0}, {3, 1}, {5, 1}, {6, 2}} {
		status["kills.storm"] = step.kills
		m.Update(status, time.Millisecond)
		m.Update(status, time.Millisecond)
		if got := m.GetVar("escalations"); got != step.escalations {
			t.Fatalf("at %d kills: %d escalations, want %d", step.kills, got, step.escalations)
		}
	}
}

// TestAnInputIsJudgedByTheTickItWasMadeAt: a window marks its open and close ticks,
// a press counts by the tick it carries, however late it arrives, and the miss waits
// out the horizon a press made at the close could still arrive within.
func TestAnInputIsJudgedByTheTickItWasMadeAt(t *testing.T) {
	const doc = `
[regions.round]
initial = "Open"

[states.Open]
parent = "Root"
on_enter = [
    { action = "StatusToVar", payload = { key = "engine.ticks", name = "open" } },
    { action = "CopyVar", payload = { name = "close", source_var = "open" } },
    { action = "IncrementVar", payload = { name = "close", delta = 5 } },
    { action = "StatusToVar", payload = { key = "engine.input_horizon", name = "deadline" } },
    { action = "IncrementVar", payload = { name = "deadline", source_var = "close" } },
]
transitions = [
    { trigger = "EventInputPressed", target = "Hit", guard = "And", guard_args = { guards = [
        { name = "PayloadIntCompareVar", args = { field = "tick", op = "gt", var = "open" } },
        { name = "PayloadIntCompareVar", args = { field = "tick", op = "lte", var = "close" } },
    ] } },
    { trigger = "Tick", target = "Miss", guard = "StatusIntCompare", guard_args = { key = "engine.ticks", since = "deadline", op = "gte", value = 0 } },
]

[states.Hit]
parent = "Root"

[states.Miss]
parent = "Root"
`
	event.EnsureRegistry()
	for _, c := range []struct {
		name    string
		horizon int64
		at      int64  // engine.ticks the press arrives at, none for zero
		tick    uint64 // the tick the press was made at
		want    string
	}{
		{"made at the close", 0, 15, 15, "Hit"},
		{"made at the open", 0, 12, 10, "Miss"},
		{"made past the close", 0, 15, 16, "Miss"},
		{"none", 0, 0, 0, "Miss"},
		{"made at the close, arriving late", 40, 55, 15, "Hit"},
		{"made past the close, arriving late", 40, 30, 16, "Miss"},
	} {
		t.Run(c.name, func(t *testing.T) {
			status := map[string]int64{"engine.ticks": 10, "engine.input_horizon": c.horizon}
			m := fsm.NewMachine[map[string]int64]()
			std.Register(m, std.Host[map[string]int64]{
				StatusInt: func(s map[string]int64, key string) (int64, bool) {
					v, ok := s[key]
					return v, ok
				},
			})
			if err := m.LoadScenario([]byte(doc)); err != nil {
				t.Fatal(err)
			}
			if err := m.Init(status); err != nil {
				t.Fatal(err)
			}
			state := func() string { name, _, _ := m.GetActiveRegionTelemetry(); return name }
			for ; status["engine.ticks"] <= 15+c.horizon && state() == "Open"; status["engine.ticks"]++ {
				if status["engine.ticks"] == c.at {
					m.HandleEvent(status, event.GameEvent{Type: event.EventInputPressed, Payload: &event.InputPayload{Tick: c.tick}})
				}
				m.Update(status, time.Millisecond)
				if state() == "Miss" && status["engine.ticks"] != 15+c.horizon {
					t.Fatalf("missed at %d, before the horizon closed at %d", status["engine.ticks"], 15+c.horizon)
				}
			}
			if got := state(); got != c.want {
				t.Fatalf("judged %s, want %s", got, c.want)
			}
		})
	}
}

// TestARandomDrawIsAFunctionOfItsSeedAndIndex: a sequence drawn by index replays from
// its seed alone, stays in range, and moves with the host's seed.
func TestARandomDrawIsAFunctionOfItsSeedAndIndex(t *testing.T) {
	const doc = `
[regions.r]
initial = "Draw"

[states.Draw]
parent = "Root"
on_enter = [
    { action = "SetVar", payload = { name = "s", value = 41 } },
    { action = "IncrementVar", payload = { name = "i" } },
    { action = "RandomVar", payload = { name = "x", min = -2, max = 3, seed_var = "s", index_var = "i" } },
]
transitions = [{ trigger = "Tick", target = "Again" }]

[states.Again]
parent = "Root"
transitions = [{ trigger = "Tick", target = "Draw" }]
`
	draws := func(root uint64) []int64 {
		m := fsm.NewMachine[struct{}]()
		std.Register(m, std.Host[struct{}]{Seed: func(struct{}) uint64 { return root }})
		if err := m.LoadScenario([]byte(doc)); err != nil {
			t.Fatal(err)
		}
		if err := m.Init(struct{}{}); err != nil {
			t.Fatal(err)
		}
		var out []int64
		for range 64 {
			if x := m.GetVar("x"); x < -2 || x > 3 {
				t.Fatalf("draw %d is outside [-2, 3]", x)
			}
			out = append(out, m.GetVar("x"))
			m.Update(struct{}{}, time.Millisecond)
			m.Update(struct{}{}, time.Millisecond)
		}
		return out
	}
	a, b, c := draws(1), draws(1), draws(2)
	if !slices.Equal(a, b) {
		t.Fatalf("one seed drew two sequences:\n%v\n%v", a, b)
	}
	if slices.Equal(a, c) {
		t.Fatal("two host seeds drew one sequence")
	}
	seen := map[int64]bool{}
	for _, x := range a {
		seen[x] = true
	}
	if len(seen) != 6 {
		t.Fatalf("64 draws covered %d of 6 values", len(seen))
	}
}

// TestATimeoutReadsItsVariableAsItWaits: StateTimeExceeds with ms_var waits what its
// variable holds when read, one an entry set among them; a value of 0 or less passes
// at once, one past the longest duration never wraps to pass, and ms beside it fails
// the load.
func TestATimeoutReadsItsVariableAsItWaits(t *testing.T) {
	const doc = `
[regions.r]
initial = "Wait"

[states.Wait]
parent = "Root"
on_enter = [{ action = "IncrementVar", payload = { name = "due", delta = 30 } }]
transitions = [{ trigger = "Tick", target = "Done", guard = "StateTimeExceeds", guard_args = { ms_var = "due" } }]

[states.Done]
parent = "Root"
on_enter = [{ action = "IncrementVar", payload = { name = "done" } }]
transitions = [{ trigger = "Tick", target = "Wait" }]
`
	m := fsm.NewMachine[struct{}]()
	std.Register(m, std.Host[struct{}]{})
	if err := m.LoadScenario([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := m.Init(struct{}{}); err != nil {
		t.Fatal(err)
	}
	// steps n milliseconds and wants done passes in all
	step := func(n int, done int64) {
		t.Helper()
		for range n {
			m.Update(struct{}{}, time.Millisecond)
		}
		if got := m.GetVar("done"); got != done {
			t.Fatalf("due %d ms: %d passes, want %d", m.GetVar("due"), got, done)
		}
	}
	step(29, 0)
	step(1, 1) // 30 ms
	step(1, 1) // back in Wait, now due 60
	step(59, 1)
	step(1, 2)

	step(1, 2) // due 90, read as it waits
	step(10, 2)
	m.SetVar("due", 10)
	step(1, 3)
	step(1, 3) // due 40
	m.SetVar("due", -5)
	step(1, 4)
	step(1, 4) // due 25
	m.SetVar("due", math.MaxInt64)
	step(1000, 4)

	both := fsm.NewMachine[struct{}]()
	std.Register(both, std.Host[struct{}]{})
	err := both.LoadScenario([]byte(strings.Replace(doc, `{ ms_var = "due" }`, `{ ms = 5, ms_var = "due" }`, 1)))
	if err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("a timeout naming ms and ms_var loaded: %v", err)
	}
}

// TestOnlyAnAbsentDeltaMeansOne: a delta of 0 adds, takes, multiplies by and divides
// by 0, and an action that names none steps by 1.
func TestOnlyAnAbsentDeltaMeansOne(t *testing.T) {
	const doc = `
[regions.r]
initial = "Boot"

[states.Boot]
parent = "Root"
on_enter = [
    { action = "SetVar", payload = { name = "mul", value = 7 } },
    { action = "SetVar", payload = { name = "div", value = 7 } },
    { action = "SetVar", payload = { name = "one", value = 7 } },
    { action = "IncrementVar", payload = { name = "inc", delta = 0 } },
    { action = "DecrementVar", payload = { name = "dec", delta = 0 } },
    { action = "MultiplyVar", payload = { name = "mul", delta = 0 } },
    { action = "DivideVar", payload = { name = "div", delta = 0 } },
    { action = "IncrementVar", payload = { name = "up" } },
    { action = "DecrementVar", payload = { name = "down" } },
    { action = "MultiplyVar", payload = { name = "one" } },
    { action = "DivideVar", payload = { name = "one" } },
]
`
	m := fsm.NewMachine[struct{}]()
	std.Register(m, std.Host[struct{}]{})
	if err := m.LoadScenario([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := m.Init(struct{}{}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int64{"inc": 0, "dec": 0, "mul": 0, "div": 7, "up": 1, "down": -1, "one": 7} {
		if got := m.GetVar(name); got != want {
			t.Errorf("%s = %d, want %d", name, got, want)
		}
	}
}

// TestAStringPayloadVarFillsItsBraces: a message carries a variable's value where it
// says {}, and the compiled message stays a template for the next emit.
func TestAStringPayloadVarFillsItsBraces(t *testing.T) {
	const doc = `
[regions.r]
initial = "Boot"

[states.Boot]
parent = "Root"
on_enter = [{ action = "SetVar", payload = { name = "level", value = 7 } }]
transitions = [{ trigger = "Tick", target = "Say" }]

[states.Say]
parent = "Root"
on_enter = [
    { action = "EmitEvent", event = "EventMetaStatusMessageRequest", payload = { message = "Level {} of {}" }, payload_vars = { message = "level" } },
]
transitions = [{ trigger = "Tick", target = "Next", actions = [{ action = "IncrementVar", payload = { name = "level" } }] }]

[states.Next]
parent = "Root"
transitions = [{ trigger = "Tick", target = "Say" }]
`
	event.EnsureRegistry()
	var said []string
	m := fsm.NewMachine[struct{}]()
	std.Register(m, std.Host[struct{}]{Emit: func(_ struct{}, _ event.EventType, p any) {
		said = append(said, p.(*event.MetaStatusMessagePayload).Message)
	}})
	if err := m.LoadScenario([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := m.Init(struct{}{}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		m.Update(struct{}{}, time.Millisecond)
	}
	if want := []string{"Level 7 of 7", "Level 8 of 8"}; !slices.Equal(said, want) {
		t.Fatalf("said %q, want %q", said, want)
	}
}

// TestAPayloadFieldIsOneItsEventCarries: a payload guard's field, a capture_vars
// key and a payload_vars key resolve at load against what their event carries, of
// a kind they read or write, or the load fails naming it; a Tick transition and an
// action guard see no payload.
func TestAPayloadFieldIsOneItsEventCarries(t *testing.T) {
	event.EnsureRegistry()
	for _, c := range []struct{ state, want string }{
		{`transitions = [{ trigger = "EventInputPressed", target = "B", guard = "PayloadIntCompare", guard_args = { field = "tik", value = 1 } }]`,
			"guard 'PayloadIntCompare': event 'EventInputPressed' carries no number field 'tik'"},
		{`transitions = [{ trigger = "EventInputPressed", target = "B", guard = "PayloadBoolEquals", guard_args = { field = "tick" } }]`,
			"event 'EventInputPressed' carries no bool field 'tick'"},
		{`transitions = [{ trigger = "Tick", target = "B", guard = "Not", guard_args = { guard = { name = "PayloadStringEquals", args = { field = "message" } } } }]`,
			"guard 'Not': guard 'PayloadStringEquals': field 'message': Tick carries no payload"},
		{`transitions = [{ trigger = "EventCharacterTyped", target = "B", guard = "PayloadCovers", guard_args = { x = 1, y = 2 } }]`,
			"guard 'PayloadCovers': event 'EventCharacterTyped' carries no range of cells"},
		{`on_enter = [{ action = "SetVar", payload = { name = "v" }, guard = "PayloadIntCompare", guard_args = { field = "tick" } }]`,
			"field 'tick': an action guard sees no payload"},
		{`transitions = [{ trigger = "EventSpeciesKilled", target = "B", capture_vars = { xx = "v" } }]`,
			"capture_vars: event 'EventSpeciesKilled' carries no number or bool field 'xx'"},
		{`transitions = [{ trigger = "EventStormCancelRequest", target = "B", capture_vars = { x = "v" } }]`,
			"capture_vars: field 'x': EventStormCancelRequest carries no payload"},
		{`on_enter = [{ action = "EmitEvent", event = "EventMetaStatusMessageRequest", payload_vars = { mesage = "v" } }]`,
			"payload_vars: event 'EventMetaStatusMessageRequest' carries no field 'mesage' a variable can set"},
		{`on_enter = [{ action = "EmitEvent", event = "EventMazeSpawnRequest", payload = { rooms = [{ width = 3 }] }, payload_vars = { "rooms.1.width" = "v" } }]`,
			"carries no field 'rooms.1.width' a variable can set"},
		{`on_enter = [{ action = "EmitEvent", event = "EventBehaviorSpawnRequest", payload_vars = { xx = "v" }, pick = { field = "program", var = "v", from = ["invader"] } }]`,
			"pick: from[0]: payload_vars: event 'EventBehaviorSpawnRequest' carries no field 'xx'"},
		{`on_enter = [{ action = "EmitEvent", event = "EventStormCancelRequest", payload_vars = { x = "v" } }]`,
			"payload_vars: event 'EventStormCancelRequest' carries no payload"},
	} {
		m := fsm.NewMachine[struct{}]()
		std.Register(m, std.Host[struct{}]{
			Emit:  func(struct{}, event.EventType, any) {},
			Names: event.PayloadNames(component.Declared{Programs: []string{"invader"}}),
		})
		err := m.LoadScenario([]byte(`
[regions.r]
initial = "A"

[states.A]
parent = "Root"
` + c.state + `

[states.B]
parent = "Root"
`))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s:\nerror %v, want it to hold %q", c.state, err, c.want)
		}
	}
}

// TestAnEmittedPayloadSpellsItsEnumsByName: EmitEvent decodes a payload as the
// host's names spell its enums, a sub-type by its species and a program as its data
// species, and a name its type lacks fails the load.
func TestAnEmittedPayloadSpellsItsEnumsByName(t *testing.T) {
	load := func(payloads string) (*fsm.Machine[struct{}], *[]any, error) {
		var sent []any
		m := fsm.NewMachine[struct{}]()
		std.Register(m, std.Host[struct{}]{
			Emit:  func(_ struct{}, _ event.EventType, p any) { sent = append(sent, p) },
			Names: event.PayloadNames(component.Declared{Programs: []string{"invader"}}),
		})
		return m, &sent, m.LoadScenario([]byte(`
[regions.r]
initial = "Boot"

[states.Boot]
parent = "Root"
on_enter = [` + payloads + `]
`))
	}
	event.EnsureRegistry()
	m, sent, err := load(`
    { action = "EmitEvent", event = "EventGatewaySpawnRequest", payload = { species = "eye", sub_type = "flame" } },
    { action = "EmitEvent", event = "EventGeneticRegisterSpecies", payload = { species = "invader" } },`)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Init(struct{}{}); err != nil {
		t.Fatal(err)
	}
	gw, _ := (*sent)[0].(*event.GatewaySpawnRequestPayload)
	ga, _ := (*sent)[1].(*event.GeneticRegisterSpeciesPayload)
	if gw == nil || gw.Species != component.SpeciesEye || gw.SubType != component.SubType(component.EyeTypeFlame) ||
		ga == nil || ga.Species != component.SpeciesDataFirst {
		t.Fatalf("sent %+v, %+v", gw, ga)
	}
	_, _, err = load(`{ action = "EmitEvent", event = "EventGatewaySpawnRequest", payload = { species = "tower", sub_type = "flame" } },`)
	if err == nil || !strings.Contains(err.Error(), `sub_type: "flame" is not one of cyan, gold, violet, emerald`) {
		t.Fatalf("error %v", err)
	}
}

// TestAnOriginCountsAPayloadsCellFromItsAnchor: an origin adds its anchor's cell on
// the host's map to the payload's x and y, or to the fields it names, after the
// variables; a payload that keeps its anchor is handed it, and the rest fail the load.
func TestAnOriginCountsAPayloadsCellFromItsAnchor(t *testing.T) {
	event.EnsureRegistry()
	width, height := int64(80), int64(40)
	load := func(actions string, mapped bool) (*[]any, error) {
		var sent []any
		m := fsm.NewMachine[struct{}]()
		h := std.Host[struct{}]{Emit: func(_ struct{}, _ event.EventType, p any) { sent = append(sent, p) }}
		if mapped {
			h.ConfigInt = func(field string) (func(struct{}) int64, bool) {
				return func(struct{}) int64 { return map[string]int64{"map_width": width, "map_height": height}[field] }, true
			}
		}
		std.Register(m, h)
		err := m.LoadScenario([]byte("[regions.r]\ninitial = \"Boot\"\n[states.Boot]\nparent = \"Root\"\non_enter = [" + actions + "]\n"))
		if err == nil {
			err = m.Init(struct{}{})
		}
		return &sent, err
	}
	sent, err := load(`
    { action = "SetVar", payload = { name = "row", value = 3 } },
    { action = "EmitEvent", event = "EventSwarmSpawnRequest", origin = "bottom", payload = { x = -2, y = -1 } },
    { action = "EmitEvent", event = "EventSwarmSpawnRequest", origin = "top_right", payload = { x = -1 }, payload_vars = { y = "row" } },
    { action = "EmitEvent", event = "EventSplashTextRequest", origin = { at = "center", x = "origin_x", y = "origin_y" }, payload = { text = "go", origin_y = 4 } },
    { action = "EmitEvent", event = "EventCursorSpawnRequest", origin = "bottom", payload = { y = -1 } },`, true)
	if err != nil {
		t.Fatal(err)
	}
	low, _ := (*sent)[0].(*event.SwarmSpawnRequestPayload)
	corner, _ := (*sent)[1].(*event.SwarmSpawnRequestPayload)
	splash, _ := (*sent)[2].(*event.SplashTextPayload)
	cursor, _ := (*sent)[3].(*event.CursorSpawnRequestPayload)
	if low == nil || low.X != 38 || low.Y != 38 || corner == nil || corner.X != 78 || corner.Y != 3 {
		t.Fatalf("from the bottom %+v, from the top right %+v on an 80x40 map", low, corner)
	}
	if splash == nil || splash.OriginX != 40 || splash.OriginY != 24 {
		t.Fatalf("a splash named by its own fields sits at %+v, want (40, 24)", splash)
	}
	if cursor == nil || cursor.Origin != event.MapAnchorBottom || cursor.X != 0 || cursor.Y != -1 {
		t.Fatalf("the cursor request %+v, want its anchor kept and its cell unmoved", cursor)
	}

	for actions, want := range map[string]string{
		`{ action = "EmitEvent", event = "EventSwarmSpawnRequest", origin = "middle" }`:                         `at: "middle" is not one of top_left, top`,
		`{ action = "EmitEvent", event = "EventSplashTextRequest", origin = "top", payload = { text = "go" } }`: `carries no number field 'x', 'y'`,
		`{ action = "EmitEvent", event = "EventCycleDamageMultiplierIncrease", origin = "top" }`:                `carries no payload`,
		`{ action = "EmitEvent", event = "EventCursorSpawnRequest", origin = { at = "top", x = "heat" } }`:      `keeps its origin for its own x and y`,
	} {
		if _, err := load(actions, true); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s loaded: %v, want %q", actions, err, want)
		}
	}
	if _, err := load(`{ action = "EmitEvent", event = "EventSwarmSpawnRequest", origin = "top" }`, false); err == nil ||
		!strings.Contains(err.Error(), "no map to count from") {
		t.Errorf("an origin loaded on a machine with no map: %v", err)
	}
}

// TestAPickEmitsTheEntryItsVariableNames: a pick writes the entry its variable
// names into its field, the value modulo the list's length and a negative one
// counting back from the end, beside the payload's other fields and payload_vars;
// an enum entry takes its name, a program among the species, and a nested field
// its dot path.
func TestAPickEmitsTheEntryItsVariableNames(t *testing.T) {
	const doc = `
[regions.r]
initial = "Say"

[states.Say]
parent = "Root"
on_enter = [
    { action = "EmitEvent", event = "EventBehaviorSpawnRequest", payload = { y = 3 }, payload_vars = { x = "v" }, pick = { field = "program", var = "v", from = ["invader", "scarab", "wraith"] } },
    { action = "EmitEvent", event = "EventGeneticRegisterSpecies", pick = { field = "species", var = "v", from = ["eye", "invader"] } },
    { action = "EmitEvent", event = "EventMazeSpawnRequest", payload = { cell_width = 5 }, pick = { field = "visual.box_style", var = "v", from = ["single", "double"] } },
]
transitions = [{ trigger = "Tick", target = "Wait" }]

[states.Wait]
parent = "Root"
transitions = [{ trigger = "Tick", target = "Say" }]
`
	event.EnsureRegistry()
	var sent []any
	m := fsm.NewMachine[struct{}]()
	std.Register(m, std.Host[struct{}]{
		Emit:  func(_ struct{}, _ event.EventType, p any) { sent = append(sent, p) },
		Names: event.PayloadNames(component.Declared{Programs: []string{"invader", "scarab", "wraith"}}),
	})
	if err := m.LoadScenario([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := m.Init(struct{}{}); err != nil {
		t.Fatal(err)
	}
	vs := []int64{0, 1, 2, 3, 7, -1, -4}
	for _, v := range vs[1:] {
		m.Update(struct{}{}, time.Millisecond)
		m.SetVar("v", v)
		m.Update(struct{}{}, time.Millisecond)
	}
	eye, invader := component.SpeciesEye, component.SpeciesDataFirst
	single, double := component.BoxDrawSingle, component.BoxDrawDouble
	want := []struct {
		program string
		species component.SpeciesType
		style   component.BoxDrawStyle
	}{
		{"invader", eye, single},
		{"scarab", invader, double},
		{"wraith", eye, single},
		{"invader", invader, double},
		{"scarab", invader, double},
		{"wraith", invader, double},
		{"wraith", eye, single},
	}
	if len(sent) != 3*len(want) {
		t.Fatalf("sent %d payloads, want %d", len(sent), 3*len(want))
	}
	for i, w := range want {
		spawn, _ := sent[3*i].(*event.BehaviorSpawnRequestPayload)
		ga, _ := sent[3*i+1].(*event.GeneticRegisterSpeciesPayload)
		maze, _ := sent[3*i+2].(*event.MazeSpawnRequestPayload)
		if spawn == nil || ga == nil || maze == nil {
			t.Fatalf("v %d sent %T, %T, %T", vs[i], sent[3*i], sent[3*i+1], sent[3*i+2])
		}
		if spawn.Program != w.program || spawn.X != int(vs[i]) || spawn.Y != 3 || ga.Species != w.species ||
			maze.Visual.BoxStyle != w.style || maze.CellWidth != 5 {
			t.Errorf("v %d sent %+v, %+v, %+v; want %s, %v, %v", vs[i], *spawn, *ga, maze.Visual, w.program, w.species, w.style)
		}
	}
}

// TestAPickIsCheckedAtLoad: a pick names its field, its variable and at least one
// entry, leaves its field to itself, and each entry decodes as its field's value in
// its payload, or the load fails naming the entry.
func TestAPickIsCheckedAtLoad(t *testing.T) {
	event.EnsureRegistry()
	for _, c := range []struct{ action, want string }{
		{`{ action = "EmitEvent", event = "EventBehaviorSpawnRequest", pick = { field = "program", from = ["invader"] } }`,
			"pick: requires 'field' and 'var'"},
		{`{ action = "EmitEvent", event = "EventBehaviorSpawnRequest", pick = { field = "program", var = "v", from = [] } }`,
			"pick: requires 'from'"},
		{`{ action = "EmitEvent", event = "EventBehaviorSpawnRequest", payload_vars = { program = "v" }, pick = { field = "program", var = "v", from = ["invader"] } }`,
			"pick: payload_vars sets 'program' as well"},
		{`{ action = "EmitEvent", event = "EventBehaviorSpawnRequest", pick = { field = "program", var = "v", from = ["invader", 3] } }`,
			"pick: from[1]: payload for event 'EventBehaviorSpawnRequest': program: cannot convert int64 to string"},
		{`{ action = "EmitEvent", event = "EventGeneticRegisterSpecies", pick = { field = "species", var = "v", from = ["eye", "wyvern"] } }`,
			`pick: from[1]: payload for event 'EventGeneticRegisterSpecies': species: "wyvern" is not one of`},
		{`{ action = "EmitEvent", event = "EventGatewaySpawnRequest", payload = { sub_type = "flame" }, pick = { field = "species", var = "v", from = ["eye", "snake"] } }`,
			"pick: from[1]: payload for event 'EventGatewaySpawnRequest': sub_type: snake takes no names"},
		{`{ action = "EmitEvent", event = "EventBehaviorSpawnRequest", pick = { field = "programme", var = "v", from = ["invader"] } }`,
			`pick: from[0]: payload for event 'EventBehaviorSpawnRequest': unknown key "programme"`},
		{`{ action = "EmitEvent", event = "EventBehaviorSpawnRequest", payload = { x = 1 }, pick = { field = "x.y", var = "v", from = [1] } }`,
			"pick: field 'x.y': 'y' is under int64, not a table"},
		{`{ action = "EmitEvent", event = "EventMazeSpawnRequest", payload = { rooms = [{ width = 3 }] }, pick = { field = "rooms.1.width", var = "v", from = [5] } }`,
			"pick: field 'rooms.1.width': '1' is not an entry of a list of 1"},
		{`{ action = "SetVar", payload = { name = "v", value = 1 }, pick = { field = "value", var = "v", from = [1] } }`,
			"action 'SetVar' takes no pick"},
		{`{ action = "EmitEvent", event = "EventBehaviorSpawnRequest", pick = { field = "program", var = "v", from = ["invader"], by = "w" } }`,
			`states.Boot.on_enter.pick: unknown key "by"`},
	} {
		m := fsm.NewMachine[struct{}]()
		std.Register(m, std.Host[struct{}]{
			Emit:  func(struct{}, event.EventType, any) {},
			Names: event.PayloadNames(component.Declared{Programs: []string{"invader"}}),
		})
		err := m.LoadScenario([]byte(`
[regions.r]
initial = "Boot"

[states.Boot]
parent = "Root"
on_enter = [` + c.action + `]
`))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s:\nerror %v, want it to hold %q", c.action, err, c.want)
		}
	}
}
