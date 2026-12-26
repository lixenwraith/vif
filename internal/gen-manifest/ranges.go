package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"reflect"
	"strings"
)

const parameterPkgPath = "github.com/lixenwraith/vif/internal/parameter"

// placementRange is the tag of the placements, whose row is another module's struct
// and no component's field.
const placementRange = "X, Y: CellMin..CellMax"

// RangeFunc is one store's generated check of a decoded row.
type RangeFunc struct {
	Field  string
	Type   string
	Shared bool   // a shared entity may sit in it; one of the player domain alone holds no row
	Body   string // the statements returning the first field outside its range, "" with none held to one
}

// rangeFuncs renders every store's check: each float finite, and each field in the
// range its `in` tag gives, "low..high" with both ends inclusive and either left out,
// constant expressions over the component package's names and parameter's. A field of
// another module's struct names the leaves held: "X, Y: low..high; Width: low..high".
func rangeFuncs(defs Definitions) []RangeFunc {
	pkg := componentPackage()
	body := func(name, tag string) string {
		obj := pkg.Scope().Lookup(name)
		if obj == nil {
			panic(fmt.Sprintf("component type %s not found", name))
		}
		var g rangeGen
		held := parseRanges(tag, name)
		g.walk(obj.Type(), "v", "", held, 0)
		held.spent(name)
		return strings.Join(g.out, "\n")
	}
	const placements = "PositionComponent"
	out := []RangeFunc{{Field: "Positions", Type: placements, Shared: true, Body: body(placements, placementRange)}}
	for _, c := range defs.Components {
		out = append(out, RangeFunc{Field: c.Field, Type: c.Type, Shared: c.HoldsShared(), Body: body(c.Type, "")})
	}
	return out
}

// leafRanges are the ranges one tag gives, by the leaf's path under the tagged field,
// "" the field itself, and whether a leaf has taken each.
type leafRanges map[string]*leafRange

type leafRange struct {
	low, high string // "" for an end left out
	taken     bool
}

func parseRanges(tag, where string) leafRanges {
	held := leafRanges{}
	if tag == "" {
		return held
	}
	for part := range strings.SplitSeq(tag, ";") {
		names, text, named := strings.Cut(part, ":")
		if !named {
			names, text = "", part
		}
		low, high, ok := strings.Cut(text, "..")
		low, high = strings.TrimSpace(low), strings.TrimSpace(high)
		if !ok || low == "" && high == "" {
			panic(fmt.Sprintf("%s: %q is no range", where, part))
		}
		for name := range strings.SplitSeq(names, ",") {
			held[strings.TrimSpace(name)] = &leafRange{low: low, high: high}
		}
	}
	return held
}

// spent fails generation on a range no leaf took, whose tag names none.
func (h leafRanges) spent(where string) {
	for name, r := range h {
		if !r.taken {
			panic(fmt.Sprintf("%s: a range names no field %q", where, name))
		}
	}
}

// rangeGen collects one component's checks in declaration order.
type rangeGen struct{ out []string }

// walk checks t, reached through expr and path from the component, a leaf by the
// range held names it.
func (g *rangeGen) walk(t types.Type, expr, path string, held leafRanges, depth int) {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		g.leaf(t, u, expr, path, held[""])
	case *types.Struct:
		for i := range u.NumFields() {
			f := u.Field(i)
			if !f.Exported() || reflect.StructTag(u.Tag(i)).Get("json") == "-" {
				continue // never encoded
			}
			name := strings.TrimPrefix(path+"."+f.Name(), ".")
			if tag, ok := reflect.StructTag(u.Tag(i)).Lookup("in"); ok {
				own := parseRanges(tag, name)
				g.walk(f.Type(), expr+"."+f.Name(), name, own, depth)
				own.spent(name)
				continue
			}
			under := leafRanges{}
			if r := held[f.Name()]; r != nil {
				under[""] = r
			}
			g.walk(f.Type(), expr+"."+f.Name(), name, under, depth)
		}
	case *types.Array:
		g.elements(u.Elem(), expr, path, held, depth)
	case *types.Slice:
		g.elements(u.Elem(), expr, path, held, depth)
	}
}

// elements checks a sequence's elements under one loop, none where nothing holds one.
func (g *rangeGen) elements(elem types.Type, expr, path string, held leafRanges, depth int) {
	v := string(rune('i' + depth))
	var inner rangeGen
	inner.walk(elem, expr+"["+v+"]", path, held, depth+1)
	if len(inner.out) > 0 {
		g.out = append(append(append(g.out, "for "+v+" := range "+expr+" {"), inner.out...), "}")
	}
}

// leaf holds one basic value to r, and a float to being finite with r or without.
func (g *rangeGen) leaf(t types.Type, u *types.Basic, expr, path string, r *leafRange) {
	var low, high rangeConst
	if r != nil {
		r.taken = true
		if u.Info()&types.IsNumeric == 0 {
			panic(fmt.Sprintf("%s: a range on %s, which is no number", path, t))
		}
		low, high = rangeEnd(r.low, t, path), rangeEnd(r.high, t, path)
		if low.value != nil && high.value != nil && constant.Compare(low.value, token.GTR, high.value) {
			panic(fmt.Sprintf("%s: %s..%s is empty", path, r.low, r.high))
		}
	}
	var outside []string
	if u.Info()&types.IsFloat != 0 {
		outside = append(outside, "!Finite("+expr+")")
	}
	if low.value != nil && (u.Info()&types.IsUnsigned == 0 || constant.Sign(low.value) > 0) {
		outside = append(outside, expr+" < "+low.text)
	}
	if high.value != nil {
		outside = append(outside, expr+" > "+high.text)
	}
	if len(outside) > 0 {
		g.refuse(strings.Join(outside, " || "), path)
	}
}

func (g *rangeGen) refuse(when, path string) {
	g.out = append(g.out, "if "+when+" {\nreturn "+fmt.Sprintf("%q", path)+"\n}")
}

// rangeConst is one end of a range as engine writes it, and what it comes to.
type rangeConst struct {
	text  string
	value constant.Value
}

// rangeEnd resolves an end against the type-checked packages, as a value of t.
func rangeEnd(text string, t types.Type, where string) rangeConst {
	if text == "" {
		return rangeConst{}
	}
	expr, err := parser.ParseExpr(text)
	if err != nil {
		panic(fmt.Sprintf("%s: %q: %v", where, text, err))
	}
	component := componentPackage()
	ast.Inspect(expr, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && component.Scope().Lookup(id.Name) != nil {
			id.Name = component.Name() + "." + id.Name
		}
		_, qualified := n.(*ast.SelectorExpr)
		return !qualified
	})
	text = types.ExprString(expr)
	tv, err := types.Eval(token.NewFileSet(), rangeScope(), token.NoPos, text)
	if err != nil || tv.Value == nil {
		panic(fmt.Sprintf("%s: %q is no constant: %v", where, text, err))
	}
	if b, ok := tv.Type.(*types.Basic); !types.Identical(tv.Type, t) && !(ok && b.Info()&types.IsUntyped != 0) {
		text = types.TypeString(t, (*types.Package).Name) + "(" + text + ")"
	}
	return rangeConst{text: text, value: tv.Value}
}

// rangeScope is a package holding what a range may name: the component package and the
// parameters.
func rangeScope() *types.Package {
	if rangePkg == nil {
		rangePkg = types.NewPackage("range", "range")
		for _, p := range append(componentPackage().Imports(), componentPackage()) {
			if p == componentPackage() || p.Path() == parameterPkgPath {
				rangePkg.Scope().Insert(types.NewPkgName(token.NoPos, rangePkg, p.Name(), p))
			}
		}
	}
	return rangePkg
}

var rangePkg *types.Package
