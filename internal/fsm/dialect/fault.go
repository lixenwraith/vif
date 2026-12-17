package dialect

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/lixenwraith/toml"
)

// Path is where a value sits in a document, a segment a key and "[n]" an array's
// element n, spelled as a decode spells it: states.A.on_enter[2]
type Path []string

// Key is p with keys after it
func (p Path) Key(keys ...string) Path { return append(slices.Clip(p), keys...) }

// Index is p with an array's element i after it
func (p Path) Index(i int) Path { return append(slices.Clip(p), "["+strconv.Itoa(i)+"]") }

// Element reports whether segment s names an array's element, and which
func Element(s string) (int, bool) {
	if len(s) < 3 || s[0] != '[' || s[len(s)-1] != ']' {
		return 0, false
	}
	i, err := strconv.Atoi(s[1 : len(s)-1])
	return i, err == nil && i >= 0
}

func (p Path) String() string {
	var b strings.Builder
	for _, s := range p {
		if _, ok := Element(s); !ok {
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			s = toml.Key{s}.String()
		}
		b.WriteString(s)
	}
	return b.String()
}

// Fault is one thing a load refuses: the file it sits in, as the scenario names
// it, the path of the value there, and why. A stage counts the path from the
// document it read and leaves File empty, for the scenario's loader to place.
type Fault struct {
	File string
	Path Path
	Msg  string
}

// Error is the fault as -check prints it, its file and path before why
func (f Fault) Error() string {
	var b strings.Builder
	for _, s := range [...]string{f.File, f.Path.String()} {
		if s != "" {
			b.WriteString(s)
			b.WriteString(": ")
		}
	}
	b.WriteString(f.Msg)
	return b.String()
}

// Faults is what one load refuses, in the order found, an error a line a fault
type Faults []Fault

func (fs Faults) Error() string {
	lines := make([]string, len(fs))
	for i, f := range fs {
		lines[i] = f.Error()
	}
	return strings.Join(lines, "\n")
}

// At is err as faults under p: the faults it holds with p before their paths,
// each error a join holds as its own, and any other err one fault at p
func At(p Path, err error) Faults {
	switch e := err.(type) {
	case nil:
		return nil
	case Faults:
		out := make(Faults, len(e))
		for i, f := range e {
			f.Path = append(slices.Clip(p), f.Path...)
			out[i] = f
		}
		return out
	case Fault:
		return At(p, Faults{e})
	case toml.UnknownKeys:
		out := make(Faults, len(e))
		for i, k := range e {
			out[i] = Fault{Path: p.Key(k[:len(k)-1]...), Msg: toml.UnknownKeys{k[len(k)-1:]}.Error()}
		}
		return out
	case interface{ Unwrap() []error }:
		var out Faults
		for _, x := range e.Unwrap() {
			out = append(out, At(p, x)...)
		}
		return out
	}
	return Faults{{Path: p, Msg: err.Error()}}
}

// DecodeAt is DecodeInto that places what it refuses under p: an unknown key at
// the table it sits in, and a value its field cannot hold as Narrow does
func DecodeAt(p Path, raw, v any) Faults {
	err := DecodeInto(raw, v)
	if _, unknown := err.(toml.UnknownKeys); unknown || err == nil {
		return At(p, err)
	}
	return Narrow(p, raw, v, DecodeInto)
}

// Narrow places a decode of raw into v that failed: decode reads each field,
// element and entry under p alone, and a fault stands at each that fails where
// none under it does, its message decode's of it alone
func Narrow(p Path, raw, v any, decode func(raw, v any) error) Faults {
	return narrow(p, raw, reflect.TypeOf(v).Elem(), decode)
}

func narrow(p Path, raw any, t reflect.Type, decode func(raw, v any) error) Faults {
	fails := func(raw any, t reflect.Type) bool { return decode(raw, reflect.New(t).Interface()) != nil }
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var out Faults
	switch t.Kind() {
	case reflect.Struct:
		table, _ := raw.(map[string]any)
		for i := range t.NumField() {
			f := t.Field(i)
			v, has := table[keyOf(f)]
			if has && keyOf(f) != "" && fails(v, f.Type) {
				out = append(out, narrow(p.Key(keyOf(f)), v, f.Type, decode)...)
			}
		}
	case reflect.Map:
		table, _ := raw.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(table)) {
			if fails(table[k], t.Elem()) {
				out = append(out, narrow(p.Key(k), table[k], t.Elem(), decode)...)
			}
		}
	case reflect.Slice, reflect.Array:
		list, _ := raw.([]any)
		if tables, ok := raw.([]map[string]any); ok {
			for _, v := range tables {
				list = append(list, v)
			}
		}
		for i, v := range list {
			if fails(v, t.Elem()) {
				out = append(out, narrow(p.Index(i), v, t.Elem(), decode)...)
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	if err := decode(raw, reflect.New(t).Interface()); err != nil {
		return Faults{{Path: p, Msg: err.Error()}}
	}
	return nil
}
