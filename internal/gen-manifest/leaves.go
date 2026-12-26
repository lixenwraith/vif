package main

import (
	"fmt"
	"go/types"
	"reflect"
	"strings"
)

// LeafFunc is one store's generated leaf layout: the statements that lay a
// component out as integers, field by field, and those that read it back.
type LeafFunc struct {
	Field   string
	Type    string
	Flatten string
	Restore string
	Outside string // its generated range check, nil with none (rangeFuncs)
}

// leafFuncs renders, for the placements and every store a player entity may sit
// in, its component as leaves in declaration order: what a player frame carries
// (engine/player_frame.go). A field without a leaf layout fails generation.
func leafFuncs(defs Definitions) []LeafFunc {
	pkg := componentPackage()
	out := []LeafFunc{leafFunc(pkg, "Positions", "PositionComponent")}
	for _, c := range defs.Components {
		if c.HoldsPlayer() {
			out = append(out, leafFunc(pkg, c.Field, c.Type))
		}
	}
	if len(out) > 64 {
		panic(fmt.Sprintf("%d player stores: a frame names the stores it carries in 64 bits", len(out)))
	}
	for i := range out {
		out[i].Outside = "nil"
		for _, r := range defs.Ranges {
			if r.Field == out[i].Field && r.Body != "" {
				out[i].Outside = "outside" + r.Field
			}
		}
	}
	return out
}

func leafFunc(pkg *types.Package, field, name string) LeafFunc {
	obj := pkg.Scope().Lookup(name)
	if obj == nil {
		panic(fmt.Sprintf("component type %s not found", name))
	}
	var g leafGen
	g.walk(obj.Type(), "v", name, 0)
	return LeafFunc{Field: field, Type: name, Flatten: strings.Join(g.put, "\n"), Restore: strings.Join(g.take, "\n")}
}

// leafGen collects one component's leaves in the order a row lays them out.
type leafGen struct{ put, take []string }

// walk lays t out, reached through expr: a basic kind is a leaf, a struct its
// fields in order, an array its elements, a slice its length and then its elements.
func (g *leafGen) walk(t types.Type, expr, where string, depth int) {
	if n, ok := t.(*types.Named); ok && marshals(n) {
		panic(fmt.Sprintf("%s: %s marshals itself and has no leaf layout", where, n))
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		kind := leafKind(u, where)
		g.put = append(g.put, "dst = put"+kind+"(dst, "+expr+")")
		g.take = append(g.take, "take"+kind+"(&"+expr+", r)")
	case *types.Struct:
		for i := range u.NumFields() {
			f := u.Field(i)
			if reflect.StructTag(u.Tag(i)).Get("json") == "-" {
				continue
			}
			if !f.Exported() {
				if f.Embedded() {
					panic(fmt.Sprintf("%s: unexported embedded %s has no leaf layout", where, f.Name()))
				}
				continue // never encoded
			}
			g.walk(f.Type(), expr+"."+f.Name(), where+"."+f.Name(), depth)
		}
	case *types.Array:
		g.elements(u.Elem(), expr, where, depth)
	case *types.Slice:
		// What an element takes at the least bounds what a length may claim.
		n := least(u.Elem(), false)
		if n == 0 {
			panic(fmt.Sprintf("%s: a slice of %s, which has no leaf, cannot be bounded", where, u.Elem()))
		}
		g.put = append(g.put, "dst = putLen(dst, "+expr+")")
		g.take = append(g.take, fmt.Sprintf("takeSlice(&%s, r, %d)", expr, n))
		g.elements(u.Elem(), expr, where, depth)
	default:
		panic(fmt.Sprintf("%s: %s has no leaf layout", where, t))
	}
}

// elements lays a sequence's elements out under one loop.
func (g *leafGen) elements(elem types.Type, expr, where string, depth int) {
	v := string(rune('i' + depth))
	open := "for " + v + " := range " + expr + " {"
	g.put, g.take = append(g.put, open), append(g.take, open)
	g.walk(elem, expr+"["+v+"]", where+"[]", depth+1)
	g.put, g.take = append(g.put, "}"), append(g.take, "}")
}

// leafKind names the helper pair a basic kind travels by.
func leafKind(u *types.Basic, where string) string {
	switch u.Kind() {
	case types.Bool:
		return "Bool"
	case types.Int, types.Int8, types.Int16, types.Int32, types.Int64:
		return "Int"
	case types.Uint, types.Uint8, types.Uint16, types.Uint32, types.Uint64, types.Uintptr:
		return "Uint"
	case types.Float32, types.Float64:
		return "Float"
	case types.String:
		return "String"
	}
	panic(fmt.Sprintf("%s: %s has no leaf layout", where, u))
}
