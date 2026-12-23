package behavior

import (
	"fmt"
	"maps"
	"slices"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
	"github.com/lixenwraith/vif/internal/parameter/visual"
)

// Vocabulary is what a program compiles against: its host's verbs over the context
// C each step fills, the flags its states raise, the movement every tick ends with,
// and the names a payload takes. Built once, it serves every program; Compile only
// reads it.
type Vocabulary[C any] struct {
	verbs     map[string]verb[C]
	flags     map[string]uint64
	fittings  map[string]func(names *dialect.Names, raw any) (func(C), error)
	signals   func(C) *uint8
	integrate func(C)
	entered   func(C)
	stalled   func(C)
	names     func(component.Declared) *dialect.Names
}

// verb is one registered name: its kind, the keys of its table it reads beside
// action, the args -schema lists, and the build that decodes them once at load. A
// test's build takes its site, the compiler's count of its program's guards and
// probes in load order; an action's takes the names its set's payloads take.
type verb[C any] struct {
	kind  string
	keys  []string
	args  []dialect.Field
	test  func(args map[string]any, site int) (func(C) bool, error)
	apply func(names *dialect.Names, d actionDoc) (func(C), error)
}

func NewVocabulary[C any]() *Vocabulary[C] {
	return &Vocabulary[C]{
		verbs:    make(map[string]verb[C]),
		flags:    make(map[string]uint64),
		fittings: make(map[string]func(*dialect.Names, any) (func(C), error)),
	}
}

// Fitting registers a [prototype] table of the host's own, what a body carries
// beside what a program's file declares of it, as a mount: build reads the table
// once at load, as names spell its enums, into what each spawn applies
func (v *Vocabulary[C]) Fitting(key string, build func(names *dialect.Names, raw any) (func(C), error)) {
	v.fittings[key] = build
}

// Predicate registers a read-only guard whose guard_args decode strictly into A
func (v *Vocabulary[C]) Predicate[A any](name string, build func(*A) (func(C) bool, error)) {
	v.Seeded(name, func(a *A, _ int) (func(C) bool, error) { return build(a) })
}

// Seeded registers a guard whose build also takes its site, so two seeded draws
// of one program in one step stay apart while every peer draws alike
func (v *Vocabulary[C]) Seeded[A any](name string, build func(a *A, site int) (func(C) bool, error)) {
	v.add(name, verb[C]{kind: dialect.KindGuard, args: dialect.Fields[A](), test: decoded(build)})
}

// Probe registers a fallible entry: it may stash what it resolved in C, and a
// state it guards is not entered when it fails
func (v *Vocabulary[C]) Probe[A any](name string, build func(*A) (func(C) bool, error)) {
	test := decoded(func(a *A, _ int) (func(C) bool, error) { return build(a) })
	v.add(name, verb[C]{kind: dialect.KindProbe, args: dialect.Fields[A](), test: test})
}

// Effect registers a one-shot action for an enter, exit, cue or edge, its payload
// decoded strictly into A
func (v *Vocabulary[C]) Effect[A any](name string, build func(*A) (func(C), error)) {
	v.add(name, verb[C]{kind: dialect.KindAction, keys: payloadKey[A](), args: dialect.Fields[A](), apply: payload(build)})
}

// Named registers an effect whose payload names what a scenario's programs extend,
// a species or a style: build takes the names its set's payloads take beside A
func (v *Vocabulary[C]) Named[A any](name string, build func(names *dialect.Names, a *A) (func(C), error)) {
	apply := func(names *dialect.Names, d actionDoc) (func(C), error) {
		a, err := dialect.Decode[A](d.Payload)
		if err != nil {
			return nil, fmt.Errorf("payload: %w", err)
		}
		return build(names, a)
	}
	v.add(name, verb[C]{kind: dialect.KindAction, keys: payloadKey[A](), args: dialect.Fields[A](), apply: apply})
}

// Sustained registers an action a state's update runs on every tick it holds
func (v *Vocabulary[C]) Sustained[A any](name string, build func(*A) (func(C), error)) {
	v.add(name, verb[C]{kind: dialect.KindSustained, keys: payloadKey[A](), args: dialect.Fields[A](), apply: payload(build)})
}

// Signals sets where an instance keeps the signals raised on it, which adds the
// guard Signaled { name }: it passes while the program's signal of that name is
// raised, and the edge that commits on it lowers the signal
func (v *Vocabulary[C]) Signals(word func(C) *uint8) { v.signals = word }

// signalArgs names the signal a Signaled guard reads
type signalArgs struct {
	Name string `toml:"name"`
}

// signaled is the guard a vocabulary with signals adds
const signaled = "Signaled"

// Emit registers an effect that reads its table's event and origin beside its
// payload, as the scenario dialect's EmitEvent does; build checks them, decoding
// the payload as names, its set's, spell its enum fields
func (v *Vocabulary[C]) Emit(name string, build func(names *dialect.Names, event string, payload, origin any) (func(C), error)) {
	apply := func(names *dialect.Names, d actionDoc) (func(C), error) {
		return build(names, d.Event, d.Payload, d.Origin)
	}
	v.add(name, verb[C]{kind: dialect.KindAction, keys: []string{"event", "payload", "origin"}, apply: apply})
}

// Names sets the names a set's payloads take, given what its scenario declares: its
// programs, which name data species beside the code's, with their signals, its loot
// kinds and its maps; unset, a payload takes none
func (v *Vocabulary[C]) Names(f func(component.Declared) *dialect.Names) { v.names = f }

func (v *Vocabulary[C]) Flag(name string, bit uint64) {
	if _, ok := v.flags[name]; ok {
		panic(fmt.Sprintf("behavior: flag %q registered twice", name))
	}
	v.flags[name] = bit
}

// Integrate sets the movement every state's tick ends with, after its sustained
// verbs, so a post-tick edge reads what this step's move did
func (v *Vocabulary[C]) Integrate(f func(C)) { v.integrate = f }

// Entered sets what every state's entry ends with, after its on_enter, so what the
// entry's probe resolved serves that entry and no later one
func (v *Vocabulary[C]) Entered(f func(C)) { v.entered = f }

// Stalled sets what a transition runs as it retries or holds, none of its
// candidates having committed, so a host counts the entries that keep failing
func (v *Vocabulary[C]) Stalled(f func(C)) { v.stalled = f }

// Entries lists the vocabulary for -schema: And, Or and Not, every verb and flag,
// Signaled where an instance keeps signals, and what a prototype's body may name
func (v *Vocabulary[C]) Entries() []dialect.Entry {
	out := dialect.TreeEntries()
	for _, name := range visual.BodyNames() {
		out = append(out, dialect.Entry{Name: name, Kind: dialect.KindBody})
	}
	for name, vb := range v.verbs {
		out = append(out, dialect.Entry{Name: name, Kind: vb.kind, Keys: vb.keys, Args: vb.args})
	}
	for name := range v.flags {
		out = append(out, dialect.Entry{Name: name, Kind: dialect.KindFlag})
	}
	if v.signals != nil {
		out = append(out, dialect.Entry{Name: signaled, Kind: dialect.KindGuard, Args: dialect.Fields[signalArgs]()})
	}
	dialect.Sort(out)
	return out
}

func (v *Vocabulary[C]) add(name string, vb verb[C]) {
	if _, ok := v.verbs[name]; ok {
		panic(fmt.Sprintf("behavior: verb %q registered twice", name))
	}
	v.verbs[name] = vb
}

// flagNames lists the registered flags for an error naming what a program may use
func (v *Vocabulary[C]) flagNames() []string { return slices.Sorted(maps.Keys(v.flags)) }

func decoded[A, R any](build func(*A, int) (R, error)) func(map[string]any, int) (R, error) {
	return func(args map[string]any, site int) (R, error) {
		a, err := dialect.Decode[A](args)
		if err != nil {
			var zero R
			return zero, err
		}
		return build(a, site)
	}
}

// payload adapts a build over A to an action table, of which it reads the payload
func payload[A, R any](build func(*A) (R, error)) func(*dialect.Names, actionDoc) (R, error) {
	return func(_ *dialect.Names, d actionDoc) (R, error) {
		a, err := dialect.Decode[A](d.Payload)
		if err != nil {
			var zero R
			return zero, fmt.Errorf("payload: %w", err)
		}
		return build(a)
	}
}

// payloadKey is the table key an action over A reads: payload, or none when A
// takes no args
func payloadKey[A any]() []string {
	if dialect.Fields[A]() == nil {
		return nil
	}
	return []string{"payload"}
}
