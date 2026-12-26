package engine

import (
	"fmt"
	"go/constant"
	"go/importer"
	"go/token"
	"go/types"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vmath"
)

// checkingWorld is a world whose scenario declares one data species, of two states
// and two frames.
func checkingWorld() *World {
	w := NewWorld()
	w.Resources.Behaviors = []component.BehaviorPrototype{{Look: component.Look{Frames: make([][]component.LookCell, 2)}}}
	w.Resources.Machines[component.SpeciesDataFirst] = []string{"wait", "move"}
	return w
}

// heldLeaf is a leaf of a component's row: the way to it, the path a refusal names it
// by, and the ends its field's tag gives it, nil for one left out.
type heldLeaf struct {
	at        []int
	path      string
	kind      reflect.Kind
	low, high constant.Value
}

// tagReader reads `in` tags against the packages they name their constants from.
type tagReader struct {
	t     *testing.T
	scope *types.Package
}

func newTagReader(t *testing.T) tagReader {
	source := importer.ForCompiler(token.NewFileSet(), "source", nil).(types.ImporterFrom)
	pkg, err := source.ImportFrom("github.com/lixenwraith/vif/internal/component", ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	scope := types.NewPackage("tags", "tags")
	for _, name := range pkg.Scope().Names() {
		scope.Scope().Insert(pkg.Scope().Lookup(name))
	}
	for _, p := range pkg.Imports() {
		scope.Scope().Insert(types.NewPkgName(token.NoPos, scope, p.Name(), p))
	}
	return tagReader{t, scope}
}

// ends reads one tag into the ends of each leaf it names, "" the tagged field itself.
func (r tagReader) ends(tag string) map[string][2]constant.Value {
	held := map[string][2]constant.Value{}
	for part := range strings.SplitSeq(tag, ";") {
		names, text, named := strings.Cut(part, ":")
		if !named {
			names, text = "", part
		}
		var ends [2]constant.Value
		low, high, _ := strings.Cut(text, "..")
		for i, end := range []string{low, high} {
			if end = strings.TrimSpace(end); end != "" {
				value, err := types.Eval(token.NewFileSet(), r.scope, token.NoPos, end)
				if err != nil {
					r.t.Fatalf("%q: %v", tag, err)
				}
				ends[i] = value.Value
			}
		}
		for name := range strings.SplitSeq(names, ",") {
			held[strings.TrimSpace(name)] = ends
		}
	}
	return held
}

// leaves collects the leaves of a row of type v that a tag holds, and every float. A
// sequence's elements are read at its last, a slice given one.
func (r tagReader) leaves(v reflect.Value, at []int, path string, held map[string][2]constant.Value) (out []heldLeaf) {
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if !f.IsExported() || f.Tag.Get("json") == "-" {
				continue
			}
			under := map[string][2]constant.Value{}
			if tag, ok := f.Tag.Lookup("in"); ok {
				under = r.ends(tag)
			} else if ends, ok := held[f.Name]; ok {
				under[""] = ends
			}
			out = append(out, r.leaves(v.Field(i), append(at[:len(at):len(at)], i),
				strings.TrimPrefix(path+"."+f.Name, "."), under)...)
		}
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		}
		last := v.Len() - 1
		out = r.leaves(v.Index(last), append(at[:len(at):len(at)], last), path, held)
	default:
		ends, tagged := held[""]
		if tagged || v.CanFloat() {
			out = append(out, heldLeaf{at: at, path: path, kind: v.Kind(), low: ends[0], high: ends[1]})
		}
	}
	return out
}

// leafOf is the leaf at the end of a way from v
func leafOf(v reflect.Value, at []int) reflect.Value {
	for _, i := range at {
		if v.Kind() == reflect.Struct {
			v = v.Field(i)
		} else {
			v = v.Index(i)
		}
	}
	return v
}

// setTo writes a constant to a leaf, past an end by a step of its type where by is not
// 0, and reports whether the type holds it.
func setTo(v reflect.Value, c constant.Value, by int) bool {
	if v.CanFloat() {
		f, _ := constant.Float64Val(constant.ToFloat(c))
		if by != 0 {
			f = math.Nextafter(f, math.Inf(by))
		}
		v.SetFloat(f)
		return true
	}
	c = constant.BinaryOp(constant.ToInt(c), token.ADD, constant.MakeInt64(int64(by)))
	if v.CanUint() {
		n, ok := constant.Uint64Val(c)
		if ok = ok && constant.Sign(c) >= 0 && !v.OverflowUint(n); ok {
			v.SetUint(n)
		}
		return ok
	}
	n, ok := constant.Int64Val(c)
	if ok = ok && !v.OverflowInt(n); ok {
		v.SetInt(n)
	}
	return ok
}

// playerChecks are the checks of the stores a shared world holds no row of, which a
// viewer's player rows are held to
var playerChecks = map[string]any{
	"Loot": outsideLoot, "Orb": outsideOrb, "Particle": outsideParticle, "Tracer": outsideTracer,
	"Lightning": outsideLightning, "Missile": outsideMissile, "Chain": outsideChain, "Drain": outsideDrain,
	"Splash": outsideSplash, "Vision": outsideVision,
}

// TestADecodedRowIsHeldToItsFieldsRanges: over every store and every field a tag
// holds, a row at either end of the range is taken and one a step past it refused,
// with the store, the entity and the field named; and a float, held or not, is a
// number whose square is one.
func TestADecodedRowIsHeldToItsFieldsRanges(t *testing.T) {
	const entity = core.Entity(7)
	w, tags := checkingWorld(), newTagReader(t)
	ranged := 0
	for i := range reflect.TypeFor[SharedWorldState]().NumField() {
		var s SharedWorldState
		s.NextEntity = uint64(entity) + 1
		rows, name := reflect.ValueOf(&s).Elem().Field(i), reflect.TypeFor[SharedWorldState]().Field(i).Name
		if rows.Kind() != reflect.Slice {
			continue
		}
		rows.Set(reflect.MakeSlice(rows.Type(), 1, 1))
		rows.Index(0).Field(0).SetUint(uint64(entity))
		row, placed := rows.Index(0).Field(1), map[string][2]constant.Value{}
		check := func() error { return w.ValidateSharedWorld(&s) }
		if err := check(); err != nil && strings.Contains(err.Error(), "holds none") {
			outside, checked := playerChecks[name]
			check = func() (err error) {
				if checked {
					if field := reflect.ValueOf(outside).Call([]reflect.Value{row.Addr()})[0].String(); field != "" {
						err = fmt.Errorf("%s of entity %#x: %s is out of range", strings.ToLower(name), uint64(entity), field)
					}
				}
				return err
			}
		}
		if name == "Positions" {
			placed = tags.ends("X, Y: CellMin..CellMax")
		}
		held := tags.leaves(row, nil, "", placed)
		for _, leaf := range held {
			if leaf.low != nil {
				setTo(leafOf(row, leaf.at), leaf.low, 0)
			}
		}
		want := func(what string, leaf heldLeaf, taken bool) {
			t.Helper()
			err := check()
			if taken && err != nil {
				t.Errorf("%s: %s %s: %v", name, leaf.path, what, err)
			}
			if fault := fmt.Sprintf("%s of entity %#x: %s is out of range", strings.ToLower(name), uint64(entity), leaf.path); !taken &&
				(err == nil || !strings.Contains(err.Error(), fault)) {
				t.Errorf("%s: %s %s: %v, want %q", name, leaf.path, what, err, fault)
			}
		}
		for _, leaf := range held {
			v := leafOf(row, leaf.at)
			before := reflect.New(v.Type()).Elem()
			before.Set(v)
			for k, end := range []constant.Value{leaf.low, leaf.high} {
				if end == nil {
					continue
				}
				ranged++
				if setTo(v, end, 0) {
					want("at an end", leaf, true)
				} else {
					t.Errorf("%s: %s cannot hold its range's end %v", name, leaf.path, end)
				}
				if setTo(v, end, 2*k-1) {
					want("past an end", leaf, false)
				}
			}
			if v.CanFloat() {
				for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), math.MaxFloat64, -math.MaxFloat64} {
					v.SetFloat(f)
					want("no number, or one whose square is none", leaf, false)
				}
			}
			v.Set(before)
		}
		want("as they were", heldLeaf{}, true)
	}
	if ranged == 0 {
		t.Fatal("no field is held to a range")
	}
}

// sharedRow is one row of a store for a test's world
func sharedRow[T any](e core.Entity, v T) StoreEntry[T] { return StoreEntry[T]{Entity: e, Value: v} }

// TestADecodedRowNamesAnIssuedEntityOnce: a row's entity is a shared one below the
// allocator's next, once in its store in whatever order; a store of the player
// domain's alone holds none; and the allocator has ids left to issue.
func TestADecodedRowNamesAnIssuedEntityOnce(t *testing.T) {
	const next = 40
	w, at := checkingWorld(), component.PositionComponent{X: 1, Y: 1}
	placed := func(entities ...core.Entity) SharedWorldState {
		s := SharedWorldState{NextEntity: next}
		for _, e := range entities {
			s.Positions = append(s.Positions, sharedRow(e, at))
		}
		return s
	}
	personal := NewWorld().CreateEntity(core.DomainPlayer)
	nuggets, none, last, spent := placed(1), placed(), placed(), placed()
	nuggets.Nugget = append(nuggets.Nugget, sharedRow(1, component.NuggetComponent{}))
	none.NextEntity, last.NextEntity, spent.NextEntity = 0, core.EntityIDMax/2, core.EntityIDMax/2+1
	for _, c := range []struct {
		name  string
		world SharedWorldState
		fault string // "" where the world is taken
	}{
		{"rows in order, the last id issued among them", placed(1, 2, next-1), ""},
		{"rows out of order", placed(next-1, 1, 2), ""},
		{"no entity", placed(1, 0), "positions of entity 0x0: no shared entity was issued it"},
		{"a player's entity", placed(personal), "no shared entity was issued it"},
		{"an entity not yet issued", placed(1, next), "positions of entity 0x28: no shared entity was issued it"},
		{"a row twice running", placed(1, 2, 2), "positions of entity 0x2: held twice"},
		{"a row twice apart", placed(2, 1, 3, 2), "positions of entity 0x2: held twice"},
		{"a row of the player domain's store", nuggets, "nugget of entity 0x1: a shared entity holds none"},
		{"an allocator at none", none, "next entity 0"},
		{"an allocator with half its ids left", last, ""},
		{"an allocator past half its ids", spent, "is none an allocator reaches"},
	} {
		err := w.ValidateSharedWorld(&c.world)
		if c.fault == "" && err != nil || c.fault != "" && (err == nil || !strings.Contains(err.Error(), c.fault)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.fault)
		}
	}
}

// TestADecodedWorldIsOneItsScenarioRuns: a data species' row stands at a program,
// state and frame its scenario declares, and no more footprints steer than there are
// species.
func TestADecodedWorldIsOneItsScenarioRuns(t *testing.T) {
	w := checkingWorld()
	species := func(program uint8, state component.BehaviorState, frame int) SharedWorldState {
		b := component.BehaviorComponent{Program: program, PatternIndex: frame}
		b.Machine.State = state
		return SharedWorldState{NextEntity: 9, Behavior: []StoreEntry[component.BehaviorComponent]{sharedRow(1, b)}}
	}
	bodies := func(kinds int) SharedWorldState {
		s := SharedWorldState{NextEntity: 999}
		for i := range 2 * kinds {
			foot := vmath.Footprint{Width: i%kinds%parameter.BehaviorFootprintMax + 1, Height: i%kinds/parameter.BehaviorFootprintMax + 1}
			s.Navigation = append(s.Navigation, sharedRow(core.Entity(i+1), component.NavigationComponent{Footprint: foot}))
		}
		return s
	}
	for _, c := range []struct {
		name  string
		world SharedWorldState
		fault string // "" where the world is taken
	}{
		{"the last state and frame", species(0, 1, 1), ""},
		{"a program past the scenario's", species(1, 0, 0), "behavior of entity 0x1: Program is none"},
		{"a state past the program's", species(0, 2, 0), "behavior of entity 0x1: Machine.State is none"},
		{"a frame past the look's", species(0, 0, 2), "behavior of entity 0x1: PatternIndex is no frame"},
		{"a frame below none", species(0, 0, -1), "behavior of entity 0x1: PatternIndex is no frame"},
		{"a footprint a species", bodies(int(component.SpeciesMax)), ""},
		{"a footprint past the species", bodies(int(component.SpeciesMax) + 1), "navigation of entity 0x2c: Footprint is one more"},
	} {
		err := w.ValidateSharedWorld(&c.world)
		if c.fault == "" && err != nil || c.fault != "" && (err == nil || !strings.Contains(err.Error(), c.fault)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.fault)
		}
	}
}
