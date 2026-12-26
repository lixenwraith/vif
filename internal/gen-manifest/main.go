// Code generation targets:
//   - engine component/domain/snapshot stores and player frames
//   - manifest system, audio, and renderer builders
//   - event registry and payload codecs
//   - input enum strings
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"
)

type ComponentDef struct {
	Field  string
	Type   string
	Domain string
	Bit    int // index of the component's bit in an entity's mask
}

// maskWord is the stores whose bits share one 64-bit word of the mask
type maskWord struct {
	Index      int
	Components []ComponentDef
}

// HoldsPlayer reports whether the store can hold a player-domain entity
func (c ComponentDef) HoldsPlayer() bool { return c.Domain != "shared" }

// HoldsShared reports whether the store can hold a shared entity
func (c ComponentDef) HoldsShared() bool { return c.Domain != "player" }

// DomainConst renders the core.Domain constant, empty when the bit attaches in either
func (c ComponentDef) DomainConst() string {
	switch c.Domain {
	case "shared":
		return "core.DomainShared"
	case "player":
		return "core.DomainPlayer"
	}
	return ""
}

type SystemDef struct {
	Name        string
	Constructor string
	Domain      string
	Requires    []string
	Optional    []string
	Snapshot    string
	Capability  string
}

// SnapshotConst renders the engine.SnapshotProfile constant for a declared
// snapshot obligation (D-19). Empty declares none, which is the common case.
func (s SystemDef) SnapshotConst() string {
	switch s.Snapshot {
	case "", "none":
		return "SnapshotNone"
	case "state":
		return "SnapshotState"
	}
	return ""
}

// DomainConst renders the engine.SystemDomain constant for a declared profile
func (s SystemDef) DomainConst() string {
	switch s.Domain {
	case "shared":
		return "SystemShared"
	case "player":
		return "SystemPlayer"
	case "dual":
		return "SystemDual"
	}
	return ""
}

// RequiresExpr renders the dependency set as the engine constructor call the
// generated table uses; branching lives here rather than in the template.
func (s SystemDef) RequiresExpr() string {
	switch {
	case len(s.Requires) == 0 && len(s.Optional) == 0:
		return "nil"
	case len(s.Optional) == 0:
		return "engine.Require(" + quoteList(s.Requires) + ")"
	case len(s.Requires) == 0:
		return "engine.Optional(" + quoteList(s.Optional) + ")"
	default:
		return "append(engine.Require(" + quoteList(s.Requires) + "), engine.Optional(" +
			quoteList(s.Optional) + ")...)"
	}
}

// quoteList renders a name list as Go string literal arguments
func quoteList(names []string) string {
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i] = `"` + n + `"`
	}
	return strings.Join(parts, ", ")
}

type RendererDef struct {
	Name        string
	Constructor string
	Priority    string
}

type Definitions struct {
	Components     []ComponentDef
	MaskWords      int // the mask's 64-bit words
	PositionBit    int
	Equal          []EqualFunc
	Columns        []ColumnFunc
	Ranges         []RangeFunc
	Leaves         []LeafFunc
	Systems        []SystemDef
	ContextSystems []SystemDef
	Renderers      []RendererDef
}

// Words groups the components by the mask word their bit sits in, a word that
// holds any
func (d Definitions) Words() []maskWord {
	var words []maskWord
	for _, c := range d.Components {
		if w := c.Bit / 64; w == len(words) {
			words = append(words, maskWord{Index: w})
		}
		words[c.Bit/64].Components = append(words[c.Bit/64].Components, c)
	}
	return words
}

// maskWords is the 64-bit words of an entity's mask: a bit a component and the
// position store's
const maskWords = 4

// placeBits gives every component and the position store its bit of the mask
func placeBits(d *Definitions) {
	if n := len(d.Components) + 1; n > maskWords*64 {
		panic(fmt.Sprintf("%d components and the position store need more than the mask's %d bits", n-1, maskWords*64))
	}
	for i := range d.Components {
		d.Components[i].Bit = i
	}
	d.MaskWords, d.PositionBit = maskWords, len(d.Components)
}

func (d Definitions) CoreSystems() []SystemDef {
	return systemsWithCapability(d.Systems, "")
}

func (d Definitions) AudioSystems() []SystemDef {
	return systemsWithCapability(d.Systems, "audio")
}

func systemsWithCapability(systems []SystemDef, capability string) []SystemDef {
	out := make([]SystemDef, 0, len(systems))
	for _, system := range systems {
		if system.Capability == capability {
			out = append(out, system)
		}
	}
	return out
}

// EnumDef represents a custom type and its list of constant names
type EnumDef struct {
	Type  string
	Names []string
}

// EventDef is one entry in the generated registry
type EventDef struct {
	Name    string // constant identifier, e.g. "EventMapSetup"
	Payload string // payload struct name; "" = registered as nil
	Class   string // replication class constant, e.g. "ClassBus"
}

// EventDefs is the template input for event/registry_gen.go
type EventDefs struct {
	Events []EventDef
	Count  int // total constants in the block, including EventNone
}

const (
	eventTypeName = "EventType"
	eventNoneName = "EventNone"
	eventPrefix   = "Event"
	payloadSuffix = "Payload"
	classPrefix   = "Class"
)

// eventClasses are the replication classes a doc comment may declare, lowercase
// in the annotation and title-cased into the event.EventClass constant.
var eventClasses = map[string]string{
	"local": "ClassLocal", "shared": "ClassShared",
	"bus": "ClassBus", "stamped": "ClassStamped",
}

func main() {
	defs := parseDefinitions("definition.go") // cwd is 'manifest/'
	placeBits(&defs)
	defs.Equal = equalFuncs(defs)
	defs.Columns = columnFuncs(defs)
	defs.Ranges = rangeFuncs(defs)
	defs.Leaves = leafFuncs(defs)

	generateFile("../engine/component_store_gen.go", componentStoreTemplate, defs)
	generateFile("../engine/component_domain_gen.go", componentDomainTemplate, defs)
	generateFile("../engine/snapshot_world_gen.go", snapshotWorldTemplate, defs)
	generateFile("../engine/snapshot_pages_gen.go", snapshotPagesTemplate, defs)
	generateFile("../engine/snapshot_columns_gen.go", snapshotColumnsTemplate, defs)
	generateFile("../engine/player_frame_gen.go", playerFrameTemplate, defs)
	generateFile("build_gen.go", buildTemplate, defs)
	generateFile("build_audio_gen.go", buildAudioTemplate, defs)
	generateFile("build_noaudio_gen.go", buildNoAudioTemplate, defs)
	generateFile("render_gen.go", renderTemplate, defs)

	events := parseEvents("../event")
	generateFile("../event/registry_gen.go", eventRegistryTemplate, events)
	payloads := payloadCodecs(events)
	generateFile("../event/payload_gen.go", payloadTemplate, payloads)

	inputEnums := parseInputTypes("../input")
	generateFile("../input/strings_gen.go", inputStringsTemplate, inputEnums)

	fmt.Printf("Generated: %d components, %d systems, %d renderers, %d events, %d payload codecs, %d input enums\n",
		len(defs.Components), len(defs.Systems), len(defs.Renderers), len(events.Events), len(payloads.Codecs), len(inputEnums))
}

func parseDefinitions(path string) Definitions {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		panic(fmt.Sprintf("parse %s: %v", path, err))
	}

	var defs Definitions

	for _, decl := range f.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}

		for _, spec := range genDecl.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) == 0 || len(vs.Values) == 0 {
				continue
			}

			name := vs.Names[0].Name
			comp, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				continue
			}

			switch name {
			case "Components":
				defs.Components = parseComponents(comp)
			case "Systems":
				defs.Systems = parseSystems(comp)
			case "ContextSystems":
				defs.ContextSystems = parseSystems(comp)
			case "Renderers":
				defs.Renderers = parseRenderers(comp)
			}
		}
	}

	return defs
}

func parseComponents(comp *ast.CompositeLit) []ComponentDef {
	var result []ComponentDef
	for _, elt := range comp.Elts {
		lit, ok := elt.(*ast.CompositeLit)
		if !ok || len(lit.Elts) < 2 {
			continue
		}
		def := ComponentDef{
			Field: extractString(lit.Elts[0]),
			Type:  extractString(lit.Elts[1]),
		}
		if len(lit.Elts) > 2 {
			def.Domain = extractString(lit.Elts[2])
		}
		if def.Domain != "" && def.DomainConst() == "" {
			panic(fmt.Sprintf("component %s: domain %q is not \"shared\", \"player\" or \"\"", def.Field, def.Domain))
		}
		result = append(result, def)
	}
	return result
}

func parseSystems(comp *ast.CompositeLit) []SystemDef {
	var result []SystemDef
	for _, elt := range comp.Elts {
		lit, ok := elt.(*ast.CompositeLit)
		if !ok {
			continue
		}
		def := parseSystemDef(lit)
		if def.Name == "" || def.Constructor == "" {
			panic(fmt.Sprintf("system definition requires name and constructor: %#v", def))
		}
		if def.DomainConst() == "" {
			panic(fmt.Sprintf("system %s: domain %q is not \"shared\", \"player\" or \"dual\"", def.Name, def.Domain))
		}
		if def.SnapshotConst() == "" {
			panic(fmt.Sprintf("system %s: snapshot %q is not \"\", \"none\" or \"state\"", def.Name, def.Snapshot))
		}
		if def.Capability != "" && def.Capability != "audio" {
			panic(fmt.Sprintf("system %s: capability %q is not \"\" or \"audio\"", def.Name, def.Capability))
		}
		result = append(result, def)
	}
	return result
}

// parseSystemDef reads one keyed SystemDef literal
func parseSystemDef(lit *ast.CompositeLit) SystemDef {
	var def SystemDef
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch key.Name {
		case "Name":
			def.Name = extractString(kv.Value)
		case "Constructor":
			def.Constructor = extractString(kv.Value)
		case "Domain":
			def.Domain = extractString(kv.Value)
		case "Requires":
			def.Requires = extractStringList(kv.Value)
		case "Optional":
			def.Optional = extractStringList(kv.Value)
		case "Snapshot":
			def.Snapshot = extractString(kv.Value)
		case "Capability":
			def.Capability = extractString(kv.Value)
		}
	}
	return def
}

// extractStringList reads a []string composite literal
func extractStringList(expr ast.Expr) []string {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(lit.Elts))
	for _, e := range lit.Elts {
		if s := extractString(e); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseRenderers(comp *ast.CompositeLit) []RendererDef {
	var result []RendererDef
	for _, elt := range comp.Elts {
		lit, ok := elt.(*ast.CompositeLit)
		if !ok || len(lit.Elts) < 3 {
			continue
		}
		result = append(result, RendererDef{
			Name:        extractString(lit.Elts[0]),
			Constructor: extractString(lit.Elts[1]),
			Priority:    extractString(lit.Elts[2]),
		})
	}
	return result
}

func extractString(expr ast.Expr) string {
	lit, ok := expr.(*ast.BasicLit)
	if !ok {
		return ""
	}
	return strings.Trim(lit.Value, `"`)
}

// parseInputTypes walks the input package and collects constants for specific enums.
// It leverages the fact that Go's 'iota' infers the type from the previous line.
func parseInputTypes(dir string) []EnumDef {
	files, _ := parsePackage(dir)

	targetTypes := map[string]bool{
		"IntentType": true, "MotionOp": true,
		"OperatorOp": true, "SpecialOp": true,
		"ModeTarget": true, "ScrollDir": true,
	}

	collected := make(map[string][]string)

	for _, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}

			var currentType string
			for _, s := range gd.Specs {
				vs, ok := s.(*ast.ValueSpec)
				if !ok {
					continue
				}

				// In an iota block, type is defined on the first line.
				// If Type is missing, it carries over from currentType.
				if vs.Type != nil {
					if id, ok := vs.Type.(*ast.Ident); ok {
						currentType = id.Name
					} else {
						currentType = "" // Reset if it's some other explicit type we don't care about
					}
				}

				if targetTypes[currentType] {
					for _, name := range vs.Names {
						if name.Name != "_" { // Skip sentinel holes if any exist
							collected[currentType] = append(collected[currentType], name.Name)
						}
					}
				}
			}
		}
	}

	// Sort map keys for deterministic generation
	var types []string
	for t := range collected {
		types = append(types, t)
	}
	sort.Strings(types)

	var defs []EnumDef
	for _, t := range types {
		defs = append(defs, EnumDef{
			Type:  t,
			Names: collected[t],
		})
	}

	return defs
}

func generateFile(path string, tmpl *template.Template, data any) {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		panic(fmt.Sprintf("template %s: %v", path, err))
	}

	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		// Write unformatted for debugging
		os.WriteFile(path+".err", buf.Bytes(), 0644)
		panic(fmt.Sprintf("gofmt %s: %v", path, err))
	}

	if err := os.WriteFile(path, formatted, 0644); err != nil {
		panic(fmt.Sprintf("write %s: %v", path, err))
	}
}

var componentStoreTemplate = template.Must(template.New("store").Parse(`// Code generated by gen-manifest; DO NOT EDIT.

package engine

import (
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
)

// maskWords is the 64-bit words of an entity's mask, which holds a bit a store
const maskWords = {{ .MaskWords }}

// A store's bit in an entity's mask, by which destruction skips the stores an
// entity is not in
const (
{{- range .Components }}
	{{ .Field }}Bit ComponentBit = {{ .Bit }}
{{- end }}
	PositionBit ComponentBit = {{ .PositionBit }} // the position store's
)

// Component provides typed component store pointers
// Embedded in World, initialized once at world creation
type Component struct {
{{- range .Components }}
	{{ .Field }} *Store[component.{{ .Type }}]
{{- end }}
}

// initComponents creates all component stores
// Called once from NewWorld()
func initComponents(w *World) {
{{- range .Components }}
	w.Components.{{ .Field }} = NewStore[component.{{ .Type }}](w, {{ .Field }}Bit)
{{- end }}
	w.Positions = NewPosition(w, PositionBit)
}

// removeEntity removes entity from every component store
// Caller MUST hold updateMutex
func (w *World) removeEntity(e core.Entity) {
	mask, ok := w.masks.get(e)
	if !ok {
		return
	}
{{- range .Words }}
	if m := mask[{{ .Index }}]; m != 0 {
{{- range .Components }}
		if m&(1<<({{ .Field }}Bit&63)) != 0 {
			w.Components.{{ .Field }}.RemoveEntity(e, true)
		}
{{- end }}
	}
{{- end }}
	if mask.Has(PositionBit) {
		w.Positions.RemoveEntity(e, true)
	}
	w.masks.drop(e)
}

// removeEntitiesBatch removes entities from all stores using batch operations
// Caller MUST hold updateMutex
func (w *World) removeEntitiesBatch(entities []core.Entity) {
	// Union of the entities' masks: skip every store no entity touches
	var union Mask
	for _, e := range entities {
		m, _ := w.masks.get(e)
		union.or(m)
	}
{{- range .Words }}
	if u := union[{{ .Index }}]; u != 0 {
{{- range .Components }}
		if u&(1<<({{ .Field }}Bit&63)) != 0 {
			w.Components.{{ .Field }}.RemoveBatch(entities, true)
		}
{{- end }}
	}
{{- end }}
	if union.Has(PositionBit) {
		w.Positions.RemoveBatch(entities, true)
	}
	for _, e := range entities {
		w.masks.drop(e)
	}
}

// wipeAll clears all component stores
// Caller MUST hold updateMutex
func (w *World) wipeAll() {
{{- range .Components }}
	w.Components.{{ .Field }}.ClearAllComponents()
{{- end }}
	w.Positions.Clear()
	w.masks.clear()
}

// componentCopies is every component store detached from its world, in dense order
type componentCopies struct {
{{- range .Components }}
	{{ .Field }} storeCopy[component.{{ .Type }}]
{{- end }}
}

// copyComponentsOut detaches every component store into reuse's storage. Caller
// MUST hold updateMutex
func (w *World) copyComponentsOut(reuse *componentCopies) (c componentCopies) {
{{- range .Components }}
	c.{{ .Field }} = w.Components.{{ .Field }}.copyOut(reuse.{{ .Field }})
{{- end }}
	return c
}

// copyComponentsIn replaces every component store with a detached copy. Caller
// MUST hold updateMutex
func (w *World) copyComponentsIn(c componentCopies) {
{{- range .Components }}
	w.Components.{{ .Field }}.copyIn(c.{{ .Field }})
{{- end }}
}
`))

// playerFrameTemplate emits the leaf layout of the stores a player entity may sit in,
// over the capture's inventory, so a component added to the manifest reaches a
// spectator of the player domain without anyone remembering to add it.
var playerFrameTemplate = template.Must(template.New("playerFrame").Parse(`// Code generated by gen-manifest; DO NOT EDIT.

package engine

import (
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
)

// playerStoreCount is how many stores a player frame carries: the placements, then
// every store a player entity may sit in, in the manifest's order.
const playerStoreCount = {{ len .Leaves }}

// capturePlayerLeaves reads this world's player domain into f, each store's rows by
// entity. Caller MUST hold updateMutex.
func (w *World) capturePlayerLeaves(f *playerFrame, order *[]int32) {
{{- range $i, $l := .Leaves }}
{{- if eq $i 0 }}
	captureLeaves(&f[0], w.Positions.dense, w.Positions.entities, order, leavesPositions)
{{- else }}
	captureLeaves(&f[{{ $i }}], w.Components.{{ $l.Field }}.dense, w.Components.{{ $l.Field }}.entities, order, leaves{{ $l.Field }})
{{- end }}
{{- end }}
}

// restorePlayerRows reads f's rows into s over its storage, false where a row's
// leaves do not make its component.
func restorePlayerRows(s *PlayerWorldState, f *playerFrame) bool {
	ok := true
{{- range $i, $l := .Leaves }}
	s.{{ $l.Field }}, ok = restoreRows(s.{{ $l.Field }}[:0], &f[{{ $i }}], setLeaves{{ $l.Field }}, ok)
{{- end }}
	return ok
}

// reconcilePlayerWorld brings this world's player domain to s, the rows of f, a store at a
// time: the rows s lacks leave, then each of its rows f stamps past since, or that the store
// lacks, is written, but for one past its ranges. emptied names the entities a store let go
// or was left without. Caller MUST hold updateMutex.
func (w *World) reconcilePlayerWorld(s *PlayerWorldState, f *playerFrame, since uint32, emptied *[]core.Entity) {
	reconcilePlayerPositions(w.Positions, s.Positions, f[0].stamps, since, emptied)
{{- range $i, $l := .Leaves }}{{ if ne $i 0 }}
	reconcilePlayerStore(w.Components.{{ $l.Field }}, s.{{ $l.Field }}, f[{{ $i }}].stamps, since, {{ $l.Outside }}, emptied)
{{- end }}{{ end }}
}
{{ range .Leaves }}
func leaves{{ .Field }}(dst []int64, v *component.{{ .Type }}) []int64 {
{{- if .Flatten }}
{{ .Flatten }}
{{- end }}
	return dst
}

func setLeaves{{ .Field }}(v *component.{{ .Type }}, r *leafReader) {
{{- if .Restore }}
{{ .Restore }}
{{- end }}
}
{{ end }}`))

// parseEvents derives the registry from the event package's EventType const block.
// A doc comment annotation names the payload: "// EventFoo (FooPayload) ...". One
// containing '[' or '.' (BatchPayload[T], core.Entity, component.KrakenBurn) is a
// pooled payload or another package's type, not TOML-decodable, and registers as nil.
func parseEvents(dir string) EventDefs {
	files, names := parsePackage(dir)

	structs := collectStructs(files)

	var (
		block *ast.GenDecl
		src   string
	)
	for i, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST || !isEventTypeBlock(gd) {
				continue
			}
			if block != nil {
				panic(fmt.Sprintf("multiple EventType const blocks (%s, %s); generator expects one", src, names[i]))
			}
			block, src = gd, names[i]
		}
	}
	if block == nil {
		panic(fmt.Sprintf("EventType const block not found in %s", dir))
	}

	return collectEvents(block, structs)
}

// parsePackage parses every non-test, non-generated .go file in dir
func parsePackage(dir string) ([]*ast.File, []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		panic(fmt.Sprintf("read %s: %v", dir, err))
	}

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") ||
			strings.HasSuffix(n, "_test.go") || strings.HasSuffix(n, "_gen.go") {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names) // deterministic diagnostics

	fset := token.NewFileSet()
	files := make([]*ast.File, 0, len(names))
	for _, n := range names {
		f, err := parser.ParseFile(fset, filepath.Join(dir, n), nil, parser.ParseComments)
		if err != nil {
			panic(fmt.Sprintf("parse %s: %v", n, err))
		}
		files = append(files, f)
	}
	return files, names
}

// collectStructs returns non-generic struct type names declared in the package
func collectStructs(files []*ast.File) map[string]bool {
	structs := make(map[string]bool, 256)
	for _, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, s := range gd.Specs {
				ts, ok := s.(*ast.TypeSpec)
				if !ok || ts.TypeParams != nil {
					continue // skip BatchPayload[T] and friends
				}
				if _, isStruct := ts.Type.(*ast.StructType); isStruct {
					structs[ts.Name.Name] = true
				}
			}
		}
	}
	return structs
}

func isEventTypeBlock(gd *ast.GenDecl) bool {
	for _, s := range gd.Specs {
		vs, ok := s.(*ast.ValueSpec)
		if !ok {
			continue
		}
		if id, ok := vs.Type.(*ast.Ident); ok && id.Name == eventTypeName {
			return true
		}
	}
	return false
}

// collectEvents walks the const block, resolves payloads, and enforces the
// annotation contract. Any violation aborts generation.
func collectEvents(block *ast.GenDecl, structs map[string]bool) EventDefs {
	var (
		defs       []EventDef
		count      int
		errs       []string
		warns      []string
		referenced = make(map[string]bool)
	)

	for _, s := range block.Specs {
		vs, ok := s.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, ident := range vs.Names {
			count++
			name := ident.Name

			if name == "_" || name == eventNoneName {
				continue // sentinel and holes are never registered
			}
			if !strings.HasPrefix(name, eventPrefix) {
				errs = append(errs, fmt.Sprintf("%s: EventType constants must be prefixed %q", name, eventPrefix))
				continue
			}

			annot := docAnnot(vs.Doc, name)
			payload, annotated := annot.payload, annot.hasPayload

			class, ok := eventClasses[annot.class]
			switch {
			case annot.class == "":
				errs = append(errs, fmt.Sprintf(
					"%s: no replication class; write \"// %s [local|shared|bus|stamped] ...\" (D-10)", name, name))
				continue
			case !ok:
				errs = append(errs, fmt.Sprintf("%s: unknown replication class %q", name, annot.class))
				continue
			}

			if !annotated {
				// Safety net: catches "added FooPayload, forgot the annotation"
				if c := strings.TrimPrefix(name, eventPrefix) + payloadSuffix; structs[c] {
					errs = append(errs, fmt.Sprintf(
						"%s: struct %s exists but the doc comment carries no payload annotation; write \"// %s (%s) ...\"",
						name, c, name, c))
					continue
				}
				if vs.Doc == nil {
					warns = append(warns, name+": no doc comment")
				}
				defs = append(defs, EventDef{Name: name, Class: class})
				continue
			}

			switch {
			case payload == "":
				defs = append(defs, EventDef{Name: name, Class: class})
			case strings.ContainsAny(payload, "[."):
				// Pooled generic or another package's type: opaque to TOML, registers as nil
				defs = append(defs, EventDef{Name: name, Class: class})
			case !structs[payload]:
				errs = append(errs, fmt.Sprintf("%s: annotated payload %s is not a struct in package event", name, payload))
			default:
				referenced[payload] = true
				defs = append(defs, EventDef{Name: name, Payload: payload, Class: class})
			}
		}
	}

	for s := range structs {
		if strings.HasSuffix(s, payloadSuffix) && !referenced[s] {
			warns = append(warns, s+": declared but referenced by no event")
		}
	}
	sort.Strings(warns)

	for _, w := range warns {
		fmt.Fprintln(os.Stderr, "warning: event:", w)
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, "error: event:", e)
		}
		panic(fmt.Sprintf("event registry: %d annotation error(s)", len(errs)))
	}

	return EventDefs{Events: defs, Count: count}
}

// eventAnnot is what one constant's doc comment declares: an optional payload
// type in parentheses and an optional replication class in brackets.
type eventAnnot struct {
	payload    string // payload type name; "" when the group is absent or empty
	class      string // replication class, lowercase; "" when absent
	hasPayload bool   // a "(...)" group was present
}

// docAnnot parses the doc line that opens with the constant name. Both groups
// are optional and may appear in either order:
//
//	// EventFoo (FooPayload) [bus] description
//	// EventFoo [local] description
func docAnnot(doc *ast.CommentGroup, name string) eventAnnot {
	var a eventAnnot
	if doc == nil {
		return a
	}
	for _, line := range strings.Split(doc.Text(), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), name)
		if !ok {
			continue
		}
		// Consume leading groups until the prose starts; order is not significant.
		for {
			rest = strings.TrimSpace(rest)
			switch {
			case strings.HasPrefix(rest, "(") && !a.hasPayload:
				end := strings.Index(rest, ")")
				if end < 0 {
					return a
				}
				a.payload, a.hasPayload = strings.TrimSpace(rest[1:end]), true
				rest = rest[end+1:]
			case strings.HasPrefix(rest, "[") && a.class == "":
				end := strings.Index(rest, "]")
				if end < 0 {
					return a
				}
				a.class = strings.ToLower(strings.TrimSpace(rest[1:end]))
				rest = rest[end+1:]
			default:
				return a
			}
		}
	}
	return a
}

var eventRegistryTemplate = template.Must(template.New("events").Parse(`// Code generated by gen-manifest; DO NOT EDIT.

package event

// EventTypeCount is the number of declared EventType constants, including EventNone
// Values are contiguous in [0, EventTypeCount)
const EventTypeCount = {{ .Count }}

// InitRegistry populates the registry from the EventType const block in type.go
// Must be called once at startup
func InitRegistry() {
	if registryInit {
		return
	}
	registryInit = true

{{- range .Events }}
	RegisterType("{{ .Name }}", {{ .Name }})
{{- end }}

}

// eventClasses is every type's replication class, declared by the "[class]"
// annotation in type.go. Index is the EventType; an unlisted slot is ClassUnset,
// which replicates nothing.
var eventClasses = [EventTypeCount]EventClass{
{{- range .Events }}
	{{ .Name }}: {{ .Class }},
{{- end }}
}
`))

var buildTemplate = template.Must(template.New("build").Parse(`// Code generated by gen-manifest; DO NOT EDIT.

package manifest

import (
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/system"
)

// BuildSystems constructs every active system in manifest order
// World.AddSystem sorts by Priority(); the sort is stable, so manifest order
// breaks ties between systems sharing a priority constant
func BuildSystems(w *engine.World) []engine.System {
	systems := []engine.System{
{{- range .CoreSystems }}
		system.{{ .Constructor }}(w),
{{- end }}
	}
	return append(systems, buildAudioSystems(w)...)
}

// ActiveSystems returns the names of the systems this build constructs.
func ActiveSystems() []string {
	systems := []string{
{{- range .CoreSystems }}
		"{{ .Name }}",
{{- end }}
	}
	return append(systems, activeAudioSystems...)
}

// systemProfiles is every system's declared profile: the domain it resolves and the
// systems it depends on. AddSystem takes it as a registration argument.
var systemProfiles = map[string]engine.SystemProfile{
{{- range .Systems }}
	"{{ .Name }}": {Domain: engine.{{ .DomainConst }}, Requires: {{ .RequiresExpr }}},
{{- end }}
{{- range .ContextSystems }}
	"{{ .Name }}": {Domain: engine.{{ .DomainConst }}, Requires: {{ .RequiresExpr }}},
{{- end }}
}

// systemSnapshots is every system's declared D-19 obligation: whether it holds
// future-affecting state outside the component stores, and therefore whether it
// must implement engine.SharedStateSaver. The boundary suite asserts the
// declaration against the code.
var systemSnapshots = map[string]engine.SnapshotProfile{
{{- range .Systems }}
	"{{ .Name }}": engine.{{ .SnapshotConst }},
{{- end }}
{{- range .ContextSystems }}
	"{{ .Name }}": engine.{{ .SnapshotConst }},
{{- end }}
}
`))

var buildAudioTemplate = template.Must(template.New("buildAudio").Parse(`// Code generated by gen-manifest; DO NOT EDIT.

//go:build !vif_headless && !vif_noaudio

package manifest

import (
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/system"
)

func buildAudioSystems(w *engine.World) []engine.System {
	return []engine.System{
{{- range .AudioSystems }}
		system.{{ .Constructor }}(w),
{{- end }}
	}
}

var activeAudioSystems = []string{
{{- range .AudioSystems }}
	"{{ .Name }}",
{{- end }}
}
`))

var buildNoAudioTemplate = template.Must(template.New("buildNoAudio").Parse(`// Code generated by gen-manifest; DO NOT EDIT.

//go:build vif_headless || vif_noaudio

package manifest

import (
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/system"
)

func buildAudioSystems(w *engine.World) []engine.System {
	return []engine.System{
{{- range .AudioSystems }}
		system.{{ .Constructor }}(w),
{{- end }}
	}
}

var activeAudioSystems = []string{
{{- range .AudioSystems }}
	"{{ .Name }}",
{{- end }}
}
`))

var renderTemplate = template.Must(template.New("render").Parse(`// Code generated by gen-manifest; DO NOT EDIT.

//go:build !vif_headless

package manifest

import (
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/render"
	"github.com/lixenwraith/vif/internal/render/renderer"
)

// BuildRenderers constructs every active renderer paired with its name and priority.
func BuildRenderers(ctx *engine.GameContext) []render.Registration {
	return []render.Registration{
{{- range .Renderers }}
		{Name: "{{ .Name }}", Renderer: renderer.{{ .Constructor }}(ctx), Priority: render.{{ .Priority }}},
{{- end }}
	}
}
`))

var inputStringsTemplate = template.Must(template.New("inputStrings").Parse(`// Code generated by gen-manifest; DO NOT EDIT.

package input

import "fmt"

{{- range . }}

func (i {{ .Type }}) String() string {
	switch i {
	{{- range .Names }}
	case {{ . }}:
		return "{{ . }}"
	{{- end }}
	default:
		return fmt.Sprintf("{{ .Type }}(%d)", i)
	}
}
{{- end }}
`))

var componentDomainTemplate = template.Must(template.New("domain").Parse(`// Code generated by gen-manifest; DO NOT EDIT.

package engine

import "github.com/lixenwraith/vif/internal/core"

// componentRule names the entity domain a component bit may attach to
type componentRule struct {
	field  string
	domain core.Domain
}

// componentDomains is the audit table for AddComponentMask, derived from
// manifest.Components. A bit absent here attaches in either domain.
var componentDomains = map[ComponentBit]componentRule{
{{- range .Components }}{{ if .DomainConst }}
	{{ .Field }}Bit: {"{{ .Field }}", {{ .DomainConst }}},
{{- end }}{{ end }}
}
`))

// snapshotWorldTemplate emits the shared-world half of a D-19 capture. Generated
// rather than hand-written for the same reason the stores themselves are: a
// component added to the manifest must appear in the snapshot without anyone
// remembering to add it, or the capture silently omits state D-19 requires it to
// carry.
var snapshotWorldTemplate = template.Must(template.New("snapshotWorld").Funcs(template.FuncMap{"lower": strings.ToLower}).Parse(`// Code generated by gen-manifest; DO NOT EDIT.

package engine

import (
	"fmt"
	"math"
	"slices"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/pkg/position"
)

// StoreEntry is one entity's component in a capture. The reference is a
// core.Entity, never a dense index: dense positions are an artifact of insertion
// order on the instance that produced them and mean nothing on any other.
type StoreEntry[T any] struct {
	Entity core.Entity ` + "`json:\"e\"`" + `
	Value  T           ` + "`json:\"v\"`" + `
}

// SharedWorldState is every shared-domain component in the world, by store, plus
// the placements and the allocator counters. Player-domain entities are excluded
// at capture: a snapshot describes the shared world and nothing else (D-1, D-6),
// and a participant's own simulation does not exist on any other instance (D-2).
type SharedWorldState struct {
	// NextEntity is the shared allocator's next ID. It travels because entity
	// identity is shared state: an installed world that allocated from a different
	// counter would give the next spawned entity an ID the sender used for
	// something else.
	NextEntity uint64 ` + "`json:\"next_entity\"`" + `

	// Created and Destroyed are the shared domain's lifetime counters. They are in
	// the compared surface, because two participants creating and destroying the
	// same shared entities must agree on how many there have been; an installed
	// world reporting its own totals disagrees from the tick it arrives.
	Created   int64 ` + "`json:\"created\"`" + `
	Destroyed int64 ` + "`json:\"destroyed\"`" + `

	Positions []StoreEntry[component.PositionComponent] ` + "`json:\"positions,omitempty\"`" + `
{{- range .Components }}
	{{ .Field }} []StoreEntry[component.{{ .Type }}] ` + "`json:\"{{ .Field | lower }},omitempty\"`" + `
{{- end }}
}

// CaptureSharedWorld reads every shared entity's components into a transferable
// value. Entities are emitted in store order, the order the receiving instance
// re-inserts them in, so a capture of an installed world equals the capture it was
// installed from. Caller MUST hold updateMutex: this reads every store.
func (w *World) CaptureSharedWorld() SharedWorldState {
	var s SharedWorldState
	s.NextEntity = w.nextEntityID[core.DomainShared]
	s.Created = w.createdCount[core.DomainShared].Load()
	s.Destroyed = w.destroyedCount[core.DomainShared].Load()

	s.Positions = captureRows(w.Positions.dense, w.Positions.entities, core.DomainShared)
{{- range .Components }}
	s.{{ .Field }} = captureRows(w.Components.{{ .Field }}.dense, w.Components.{{ .Field }}.entities, core.DomainShared)
{{- end }}
	return s
}

// InstallSharedWorld replaces this world's shared half with a capture. Player
// entities are left untouched: they are this instance's own and no capture
// describes them.
//
// Caller MUST hold updateMutex.
func (w *World) InstallSharedWorld(s SharedWorldState) {
	w.clearSharedEntities()

	for _, en := range s.Positions {
		w.Positions.SetPosition(en.Entity, en.Value)
	}
{{- range .Components }}
	installRows(w.Components.{{ .Field }}, s.{{ .Field }})
{{- end }}
	if s.NextEntity > 0 {
		w.nextEntityID[core.DomainShared] = s.NextEntity
	}
	w.createdCount[core.DomainShared].Store(s.Created)
	w.destroyedCount[core.DomainShared].Store(s.Destroyed)

	// The spatial index is derived, not shipped: SetPosition above rebuilt it.
	// Its gauges are published on the status cadence, so republish them here —
	// they describe what was just installed, and they are in the compared surface.
	w.Positions.PublishTelemetry()
}

// PlayerWorldState is this instance's player domain, by store, beside its placements
// and allocator counters: what a journal's opening carries so its replay plays on as
// the run's own participant.
type PlayerWorldState struct {
	NextEntity uint64 ` + "`json:\"next_entity\"`" + `
	Created    int64  ` + "`json:\"created\"`" + `
	Destroyed  int64  ` + "`json:\"destroyed\"`" + `

	Positions []StoreEntry[component.PositionComponent] ` + "`json:\"positions,omitempty\"`" + `
{{- range .Components }}{{ if .HoldsPlayer }}
	{{ .Field }} []StoreEntry[component.{{ .Type }}] ` + "`json:\"{{ .Field | lower }},omitempty\"`" + `
{{- end }}{{ end }}
}

// CapturePlayerWorld reads every player entity's components in store order.
//
// Caller MUST hold updateMutex.
func (w *World) CapturePlayerWorld() PlayerWorldState {
	s := PlayerWorldState{
		NextEntity: w.nextEntityID[core.DomainPlayer],
		Created:    w.createdCount[core.DomainPlayer].Load(),
		Destroyed:  w.destroyedCount[core.DomainPlayer].Load(),
	}
	s.Positions = captureRows(w.Positions.dense, w.Positions.entities, core.DomainPlayer)
{{- range .Components }}{{ if .HoldsPlayer }}
	s.{{ .Field }} = captureRows(w.Components.{{ .Field }}.dense, w.Components.{{ .Field }}.entities, core.DomainPlayer)
{{- end }}{{ end }}
	return s
}

// InstallPlayerWorld replaces this world's player domain with a capture under the
// IDs it was read with, which a system's own state names. Written after the shared
// world, so each cell's player run follows its final shared one.
//
// Caller MUST hold updateMutex.
func (w *World) InstallPlayerWorld(s PlayerWorldState) {
	w.DestroyDomainEntities(core.DomainPlayer)
	w.Positions.installPlayer(s.Positions)
{{- range .Components }}{{ if .HoldsPlayer }}
	installPlayerRows(w.Components.{{ .Field }}, s.{{ .Field }})
{{- end }}{{ end }}
	w.nextEntityID[core.DomainPlayer] = max(s.NextEntity, 1)
	w.createdCount[core.DomainPlayer].Store(s.Created)
	w.destroyedCount[core.DomainPlayer].Store(s.Destroyed)
	w.Positions.PublishTelemetry()
}

// WorldOrder is the order a world holds its entities in, by store and by cell, where
// two or more give it one, and the placements no cell holds. Systems visit them in
// it, and a world rebuilt by insertion holds another, so a journal's opening carries
// it: the run it opens on, and every replay of it, then play on in the run's own.
type WorldOrder struct {
	Positions []core.Entity ` + "`json:\"positions,omitempty\"`" + `
	Cells     []position.CellOrder[core.Entity] ` + "`json:\"cells,omitempty\"`" + `
	Unindexed []core.Entity ` + "`json:\"unindexed,omitempty\"`" + `
{{- range .Components }}
	{{ .Field }} []core.Entity ` + "`json:\"{{ .Field | lower }},omitempty\"`" + `
{{- end }}
}

// CaptureOrder reads the order this world holds its entities in.
//
// Caller MUST hold updateMutex.
func (w *World) CaptureOrder() WorldOrder {
	o := WorldOrder{Positions: orderOf(w.Positions.entities), Cells: w.Positions.cellOrder(), Unindexed: w.Positions.unindexed()}
{{- range .Components }}
	o.{{ .Field }} = orderOf(w.Components.{{ .Field }}.entities)
{{- end }}
	return o
}

// InstallOrder puts this world's entities in o's order. It refuses an order naming
// other entities than a store or cell holds, leaving the world part-ordered for the
// caller to abandon.
//
// Caller MUST hold updateMutex.
func (w *World) InstallOrder(o WorldOrder) error {
	if err := w.Positions.reorder(o.Positions, o.Cells, o.Unindexed); err != nil {
		return fmt.Errorf("positions: %w", err)
	}
{{- range .Components }}
	if err := reorderStore(w.Components.{{ .Field }}, o.{{ .Field }}); err != nil {
		return fmt.Errorf("{{ .Field | lower }}: %w", err)
	}
{{- end }}
	return nil
}

// SharedWorldDelta is one shared world expressed against another, store by store.
// Generated as the capture is: a component added to the manifest has to reach a
// correction with nobody remembering to add it, or the delta omits state the
// baseline then keeps for good. The scalars are carried whole: a delta that left
// an unchanged one out would need a way to say so that costs more than the number.
type SharedWorldDelta struct {
	NextEntity uint64 ` + "`json:\"next_entity\"`" + `
	Created    int64  ` + "`json:\"created\"`" + `
	Destroyed  int64  ` + "`json:\"destroyed\"`" + `

	Positions StoreDelta[component.PositionComponent] ` + "`json:\"positions,omitzero\"`" + `
{{- range .Components }}
	{{ .Field }} StoreDelta[component.{{ .Type }}] ` + "`json:\"{{ .Field | lower }},omitzero\"`" + `
{{- end }}
}

// DiffSharedWorld expresses next as a difference against base. Applying the result
// to base reproduces next exactly, same entries in the same order, which the
// receiver's integrity check depends on. It reads no world, so it runs on whatever
// goroutine took the two captures and not under the world lock.
func DiffSharedWorld(base, next SharedWorldState) SharedWorldDelta {
	var d SharedWorldDelta
	d.NextEntity, d.Created, d.Destroyed = next.NextEntity, next.Created, next.Destroyed
	d.Positions = diffStore(base.Positions, next.Positions, equalPositions)
{{- range .Components }}
	d.{{ .Field }} = diffStore(base.{{ .Field }}, next.{{ .Field }}, equal{{ .Field }})
{{- end }}
	return d
}

// ApplySharedWorldDelta reconstructs the world a delta was computed for.
func ApplySharedWorldDelta(base SharedWorldState, d SharedWorldDelta) SharedWorldState {
	var s SharedWorldState
	s.NextEntity, s.Created, s.Destroyed = d.NextEntity, d.Created, d.Destroyed
	s.Positions = applyStore(base.Positions, d.Positions)
{{- range .Components }}
	s.{{ .Field }} = applyStore(base.{{ .Field }}, d.{{ .Field }})
{{- end }}
	return s
}

// DeltaEntries counts the component cells a delta moves, which is what a
// correction's size is reported in.
func (d SharedWorldDelta) DeltaEntries() int {
	n := d.Positions.Entries()
{{- range .Components }}
	n += d.{{ .Field }}.Entries()
{{- end }}
	return n
}

// SharedWorldDifference measures how far apart two readings of the shared world
// are. On a guest that is the correction magnitude: the distance between what it
// predicted and what the host is telling it.
func SharedWorldDifference(a, b SharedWorldState) WorldDifference {
	touched := make(map[core.Entity]struct{}, 64)
	var w WorldDifference
	w.Entries = countStoreDifference(a.Positions, b.Positions, touched, equalPositions)
{{- range .Components }}
	w.Entries += countStoreDifference(a.{{ .Field }}, b.{{ .Field }}, touched, equal{{ .Field }})
{{- end }}
	w.Entities = len(touched)
	w.CellShift = positionShift(a.Positions, b.Positions)
	return w
}

// ReconcileSharedWorld brings this world's shared half to s by writing what differs,
// where InstallSharedWorld clears every store and re-inserts: a correction costs its
// magnitude, not the world's size, though finding what left still scans the world.
// The result is InstallSharedWorld's but for dense store order, kept as it was, which
// nothing compares (TestReconcileMatchesAFullInstall). Caller MUST hold updateMutex.
func (w *World) ReconcileSharedWorld(s SharedWorldState) {
	target := make(map[core.Entity]struct{}, len(s.Positions))
	for _, en := range s.Positions {
		target[en.Entity] = struct{}{}
	}
{{- range .Components }}
	for _, en := range s.{{ .Field }} {
		target[en.Entity] = struct{}{}
	}
{{- end }}

	// Entities the authority no longer holds leave whole, so no zero-component
	// mask entry is left behind for clearSharedEntities to find later.
	gone := make([]core.Entity, 0, 8)
	for e := range w.masks.each {
		if e.Domain() != core.DomainShared {
			continue
		}
		if _, ok := target[e]; !ok {
			gone = append(gone, e)
		}
	}
	slices.Sort(gone)
	for _, e := range gone {
		w.removeEntity(e)
	}

	reconcilePositions(w.Positions, s.Positions)
{{- range .Components }}
	reconcileStore(w.Components.{{ .Field }}, s.{{ .Field }})
{{- end }}

	if s.NextEntity > 0 {
		w.nextEntityID[core.DomainShared] = s.NextEntity
	}
	w.createdCount[core.DomainShared].Store(s.Created)
	w.destroyedCount[core.DomainShared].Store(s.Destroyed)
	w.Positions.PublishTelemetry()
}

// ReconcileSharedFrom compares this world's shared half against src's in place, with
// no capture of either, and reports what ReconcileSharedWorld would write; the
// result's Finish writes it. Caller MUST hold both worlds' updateMutex.
func (w *World) ReconcileSharedFrom(src *World, record bool) *WorldReconcile {
	r := newWorldReconcile(w, src, record)
	var d SharedWorldDelta
	d.Positions = comparePositionsFrom(r)
{{- range .Components }}
	d.{{ .Field }} = compareStoreFrom(r, w.Components.{{ .Field }}, src.Components.{{ .Field }}, equal{{ .Field }})
{{- end }}
	return r.compared(d)
}

// clearSharedEntities removes every shared entity from every store, so an install
// replaces the shared world rather than merging into it: merging would leave
// entities this instance derived on its own beside the capture's, the divergence an
// install exists to end. Caller MUST hold updateMutex.
func (w *World) clearSharedEntities() {
	shared := make([]core.Entity, 0, w.masks.len())
	for e := range w.masks.each {
		if e.Domain() == core.DomainShared {
			shared = append(shared, e)
		}
	}
	// Sorted before removal: the stores are dense with swap-back removal, so the
	// order entities leave in decides where the player entities that stay end up.
	// That layout is not compared, but an install must not be one of the places a
	// map's iteration order reaches the world.
	slices.Sort(shared)
	for _, e := range shared {
		w.removeEntity(e)
	}
}

// The equal functions report whether two values of one store encode to the same
// JSON: what a delta may omit and an encoding may be reused for. They compare floats
// by bits, so a zero that changed sign is a change, and slices by nil-ness.
{{- range .Equal }}

func {{ .Name }}(a, b *component.{{ .Type }}) bool {
	return {{ .Body }}
}
{{- end }}
`))

// snapshotPagesTemplate emits the page-level view of a capture's stores from the
// same manifest.Components inventory the capture uses, so no captured component
// goes unhashed. Pages read the (entity, canonical JSON value) rows in ascending
// entity order, not store order: a live world's dense order is its insertion
// history, so equal state hashes equal only in an order neither instance chose.
var snapshotPagesTemplate = template.Must(template.New("snapshotPages").Funcs(template.FuncMap{
	"lower": strings.ToLower,
	"add1":  func(i int) int { return i + 1 },
}).Parse(`// Code generated by gen-manifest; DO NOT EDIT.

package engine

import (
	"encoding/json"
	"fmt"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
)

// StoreRow is one component cell in the manifest's canonical form: the entity it
// belongs to and the exact bytes its value marshals to. The bytes are the hashed
// content and the repaired content both, so a row that hashes equal decodes equal.
// Hash is the row hash a RowEncoder computed, zero on a row it did not encode.
type StoreRow struct {
	Entity core.Entity     ` + "`json:\"e\"`" + `
	Value  json.RawMessage ` + "`json:\"v\"`" + `
	Hash   uint64          ` + "`json:\"-\"`" + `
}

// SharedWorldStoreNames are the wire-stable section ids of the capture's component
// stores, in a fixed order. The name is what a shard names, so it may not change
// without a manifest version change.
var SharedWorldStoreNames = []string{
	"positions",
{{- range .Components }}
	"{{ .Field | lower }}",
{{- end }}
}

// SharedWorldStoreCount is how many component stores a capture carries.
var SharedWorldStoreCount = len(SharedWorldStoreNames)

// newStoreEncoders builds one row encoder per store, in SharedWorldStoreNames order.
func newStoreEncoders() []storeEncoder {
	return []storeEncoder{
		&rowEncoder[component.PositionComponent]{
			read:  func(s *SharedWorldState) []StoreEntry[component.PositionComponent] { return s.Positions },
			live:  func(w *World) ([]component.PositionComponent, []core.Entity) { return w.Positions.dense, w.Positions.entities },
			equal: equalPositions,
		},
{{- range .Components }}
		&rowEncoder[component.{{ .Type }}]{
			read:  func(s *SharedWorldState) []StoreEntry[component.{{ .Type }}] { return s.{{ .Field }} },
			live:  func(w *World) ([]component.{{ .Type }}, []core.Entity) { return w.Components.{{ .Field }}.dense, w.Components.{{ .Field }}.entities },
			equal: equal{{ .Field }},
		},
{{- end }}
	}
}

// SharedWorldApplyStoreRows replaces every cell of store i the page owns with rows.
//
// owns names the page's entities rather than the rows': a page whose content the
// authority no longer holds is repaired by an empty row set, and a receiver that
// only overwrote what arrived would keep a cell the authority had dropped.
func SharedWorldApplyStoreRows(s *SharedWorldState, i int, owns func(core.Entity) bool, rows []StoreRow) error {
	switch i {
	case 0:
		out, err := applyStoreRows(s.Positions, owns, rows)
		if err != nil {
			return err
		}
		s.Positions = out
		return nil
{{- range $i, $c := .Components }}
	case {{ add1 $i }}:
		out, err := applyStoreRows(s.{{ $c.Field }}, owns, rows)
		if err != nil {
			return err
		}
		s.{{ $c.Field }} = out
		return nil
{{- end }}
	}
	return fmt.Errorf("capture holds no store %d", i)
}

// applyStoreRows rebuilds one store with the page's cells replaced: the entries the
// page does not own stay in their order and the page's are appended in canonical
// order. Store order is not compared and is outside the manifest's hashed surface,
// so only the set and the values need be the authority's.
func applyStoreRows[T any](entries []StoreEntry[T], owns func(core.Entity) bool, rows []StoreRow) ([]StoreEntry[T], error) {
	out := make([]StoreEntry[T], 0, len(entries)+len(rows))
	for _, en := range entries {
		if owns(en.Entity) {
			continue
		}
		out = append(out, en)
	}
	for _, row := range rows {
		if !owns(row.Entity) {
			return nil, fmt.Errorf("shard carries entity %d, which its page does not own", uint64(row.Entity))
		}
		var v T
		if err := json.Unmarshal(row.Value, &v); err != nil {
			return nil, err
		}
		out = append(out, StoreEntry[T]{Entity: row.Entity, Value: v})
	}
	return out, nil
}
`))

// snapshotColumnsTemplate emits the column layout of a capture's stores, over the
// same inventory the capture uses, so a component added to the manifest travels in
// a keyframe and a delta without anyone remembering to add it.
var snapshotColumnsTemplate = template.Must(template.New("snapshotColumns").Funcs(template.FuncMap{
	"add1":  func(i int) int { return i + 1 },
	"lower": strings.ToLower,
}).Parse(`// Code generated by gen-manifest; DO NOT EDIT.

package engine

import (
	"fmt"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/parameter"
)

// SharedWorldEncodeStoreColumns appends store i's rows laid out in columns: the
// entities as deltas, then each field of the component over every row, so the
// bytes repeat by field and deflate as a column does (snapshot_columns.go).
func SharedWorldEncodeStoreColumns(dst []byte, s *SharedWorldState, i int) []byte {
	switch i {
	case 0:
		return encodeColumnsPositions(dst, s.Positions)
{{- range $i, $c := .Components }}
	case {{ add1 $i }}:
		return encodeColumns{{ $c.Field }}(dst, s.{{ $c.Field }})
{{- end }}
	}
	return dst
}

// SharedWorldDecodeStoreColumns parses store i's columns into s, refusing a body cut
// short, running past its columns, or naming more rows than its bytes hold or a store may.
func SharedWorldDecodeStoreColumns(s *SharedWorldState, i int, data []byte) error {
	r := newColumnReader(data)
	switch i {
	case 0:
		s.Positions = decodeColumnsPositions(r)
{{- range $i, $c := .Components }}
	case {{ add1 $i }}:
		s.{{ $c.Field }} = decodeColumns{{ $c.Field }}(r)
{{- end }}
	default:
		return fmt.Errorf("store %d is not a shared store", i)
	}
	return r.done()
}

// SharedWorldEncodeDelta lays a world delta out: its scalars, then for every store
// the changed rows in columns, the entities removed and the order it carries.
func SharedWorldEncodeDelta(dst []byte, d *SharedWorldDelta) []byte {
	dst = appendUint(dst, d.NextEntity)
	dst = appendInt(dst, d.Created)
	dst = appendInt(dst, d.Destroyed)
	dst = encodeColumnsPositions(dst, d.Positions.Changed)
	dst = appendEntities(dst, d.Positions.Removed)
	dst = appendEntities(dst, d.Positions.Order)
{{- range .Components }}
	dst = encodeColumns{{ .Field }}(dst, d.{{ .Field }}.Changed)
	dst = appendEntities(dst, d.{{ .Field }}.Removed)
	dst = appendEntities(dst, d.{{ .Field }}.Order)
{{- end }}
	return dst
}

// SharedWorldDecodeDelta parses what SharedWorldEncodeDelta laid out.
func SharedWorldDecodeDelta(data []byte) (SharedWorldDelta, error) {
	r := newColumnReader(data)
	var d SharedWorldDelta
	readUint(&d.NextEntity, r)
	readInt(&d.Created, r)
	readInt(&d.Destroyed, r)
	d.Positions.Changed = decodeColumnsPositions(r)
	d.Positions.Removed = readEntities(r)
	d.Positions.Order = readEntities(r)
{{- range .Components }}
	d.{{ .Field }}.Changed = decodeColumns{{ .Field }}(r)
	d.{{ .Field }}.Removed = readEntities(r)
	d.{{ .Field }}.Order = readEntities(r)
{{- end }}
	return d, r.done()
}
{{ range .Columns }}
func encodeColumns{{ .Field }}(dst []byte, rows []StoreEntry[component.{{ .Type }}]) []byte {
	dst = appendEntityColumn(dst, rows)
{{ .Encode }}
	return dst
}

func decodeColumns{{ .Field }}(r *columnReader) []StoreEntry[component.{{ .Type }}] {
	n := r.rowsOf({{ .Least }})
	if n == 0 {
		return nil
	}
	rows := make([]StoreEntry[component.{{ .Type }}], n)
	readEntityColumn(rows, r)
{{ .Decode }}
	return rows
}
{{ end }}
// ValidateSharedWorld refuses a world this one could not run, naming the store, the
// entity and the field at fault: a row whose entity no shared allocator issued or
// that its store holds twice, a field outside the range its component's tag gives,
// and what no field says alone (worldCheck.scenario). It writes nothing.
func (w *World) ValidateSharedWorld(s *SharedWorldState) error {
	c := &worldCheck{next: s.NextEntity}
	c.allocator()
{{- range .Ranges }}
{{- if .Shared }}
	checkRows(c, "{{ .Field | lower }}", s.{{ .Field }}, {{ if .Body }}outside{{ .Field }}{{ else }}nil{{ end }})
{{- else }}
	checkNone(c, "{{ .Field | lower }}", s.{{ .Field }})
{{- end }}
{{- end }}
	c.scenario(w, s)
	return c.err
}

// The outside functions name a component's first field outside its range, "" for none.
{{- range .Ranges }}{{ if .Body }}

func outside{{ .Field }}(v *component.{{ .Type }}) string {
{{ .Body }}
	return ""
}
{{- end }}{{ end }}
`))
