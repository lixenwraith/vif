package system

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/lixenwraith/vif/internal/event"
)

// pushMethods are the World methods that put an event on the queue. PushEventFull
// and PushEventDomain name their domain explicitly, so a profile mismatch there is
// deliberate and the class check still applies to the type they push.
var pushMethods = map[string]bool{
	"PushEvent": true, "PushLocal": true, "PushCrossing": true,
	"PushEventDomain": true, "PushEventFull": true, "PushEventOrigin": true, "PushLocalOrigin": true,
}

// stampingPush names a domain at the call site, rather than inheriting the ambient
// one. A Stamped type is only meaningful if its producers use one of these, or push
// inside a WithDomain scope.
var stampingPush = map[string]bool{
	"PushLocal": true, "PushLocalOrigin": true, "PushEventDomain": true, "PushEventFull": true, "PushCrossing": true,
}

// crossingHelpers are World methods that wrap exactly one D-3 crossing, so their
// call sites name no event constant: one exists where the crossing must not leave
// without its local answer, a D-18 prediction or an input echo. Both walks resolve
// a helper to the type and method it stands for, which
// TestCrossingHelpersPushWhatTheyDeclare pins against its body or the helper under it.
var crossingHelpers = map[string]string{
	"PushCursorMove":   "EventCursorMoveRequest",
	"PushCursorWalk":   "EventCursorMoveRequest",
	"PushPointerMove":  "EventCursorMoveRequest",
	"PushInputPress":   "EventInputPressed",
	"PushInputRelease": "EventInputReleased",
}

// crossingPushes is the D-3 table as code: every owner-resolved push of a
// replicated event, keyed "system:EventName", with the artifact that crosses.
// Adding a player-domain push of a shared or bus event without an entry here fails
// TestEventClassMatchesSystemProfile; an entry that stops describing real code
// fails TestCrossingPushesAreLive.
var crossingPushes = map[string]string{
	// D-3 table, area effect: combat geometry crosses; visual centers stay local.
	"missile:EventExplosionRequest":       "missile impact; center, radius, attack family and owner cross",
	"particle:EventExplosionBatchRequest": "dust detonation; centers, radius, attack family and owner cross",
	"loot:EventExplosionRequest":          "a boost's drop blowing up; center, radius, attack family, scale and owner cross",
	"pulse:EventExplosionRequest":         "a cursor's pulse; center, the radius it has grown to, attack family, charge cap and owner cross",

	// A ray band's hit on a Shared target: its member set and owner cross, as a shield impact's do.
	"weapon:EventCombatAttackAreaCrossingRequest": "ray band; each Shared target's member set and the owner cross",
	"boost:EventCombatAttackAreaCrossingRequest":  "a blade's edge or a sweep's ray; each Shared target's member set and the owner cross",

	// D-3 table, fusion: a player carrier's landing names the species and header cell only.
	"materialize:EventSpeciesLandRequest": "a fusion's personal materialize ending; the species and its header cell cross",
	"spirit:EventSpeciesLandRequest":      "a fusion's personal spirit arriving; the species and its header cell cross",

	// D-3 table, gold: the typed member and its typist cross.
	"typing:EventCompositeMemberDestroyed": "gold member typed; header, member and typist cross",
	"pickup:EventGoldPickup":               "a cursor's shield at work on gold; header, cursor, member set and the work each takes cross",
	"nugget:EventCursorMoveRequest":        "a personal nugget jump moves the shared cursor",

	// D-3 table, drain donation and death, cursor advance and defeat state: each is
	// a player mechanic whose shared outcome is determined by the artifact it pushes.
	"drain:EventCombatHealRequest":  "a dying drain donating its hit points; target and amount cross",
	"drain:EventDrainDefeated":      "one personal drain death and its causal cursor advance shared progression",
	"fuse:EventDrainDefeated":       "each fused personal drain and its causal cursor advance shared progression",
	"typing:EventCursorMoveRequest": "the post-typing advance moves the shared cursor",
	"energy:EventCursorDefeatState": "the owner's combined energy/heat lifecycle state crosses",
	"heat:EventCursorDefeatState":   "the owner's combined energy/heat lifecycle state crosses",
	"heat:EventEmberSpent":          "the owner's ember burning its heat out, which a scenario times a turn by, crosses",

	// A species' owner-resolved shield impact crosses from strikeContacts, a helper no
	// system file owns; TestSpeciesContactStrikesOnlyOwnedCursors checks its stamp.
}

// systemPushes records, per event constant one system's file pushes, the World
// methods it pushes it with. The method matters: a D-3 crossing must stamp.
type systemPushes struct {
	name   string
	file   string
	domain string
	events map[string]map[string]bool
}

// TestEventClassMatchesSystemProfile checks every statically resolvable push
// against the D-10 class of the event and the D-15 profile of the pusher: a
// player-profile system pushing a replicated event is a D-3 crossing and must be
// named in crossingPushes. A shared system pushing a local-class event (a D-6
// effect, D-13 owner-authored state) is correct and not checked.
func TestEventClassMatchesSystemProfile(t *testing.T) {
	event.EnsureRegistry()

	pushes := parseSystemPushes(t, ".")
	if len(pushes) < 30 {
		t.Fatalf("collected pushes for %d systems; the parser has drifted", len(pushes))
	}

	var bad []string
	checked := 0
	for _, p := range pushes {
		for _, name := range sortedPushed(p.events) {
			et, ok := event.GetEventType(name)
			if !ok {
				t.Errorf("%s: pushes %s, which the registry does not know", p.file, name)
				continue
			}
			checked++

			class := event.ClassOf(et)
			switch {
			case class == event.ClassUnset:
				bad = append(bad, p.file+": "+name+" carries no replication class")
			case p.domain == "player" && (class == event.ClassShared || class == event.ClassBus):
				if crossingPushes[p.name+":"+name] == "" {
					bad = append(bad, p.file+": player-profile "+p.name+" pushes replicated "+
						name+" and is not in crossingPushes; name the artifact it crosses (D-3)")
				}
			}
		}
	}

	if len(bad) > 0 {
		sort.Strings(bad)
		t.Fatalf("event class disagrees with the pushing system's profile:\n  %s",
			strings.Join(bad, "\n  "))
	}
	t.Logf("checked %d system/event pushes against the class table", checked)
}

// TestEveryCrossingASystemPushesHasItsRule: a peer's artifact of a type with no
// row in crossingRules is refused wherever it applies, so a crossing added to the
// D-3 table without one would cross and apply nowhere.
func TestEveryCrossingASystemPushesHasItsRule(t *testing.T) {
	event.EnsureRegistry()
	names := slices.Collect(maps.Values(crossingHelpers))
	for key := range crossingPushes {
		_, name, _ := strings.Cut(key, ":")
		names = append(names, name)
	}
	for _, name := range names {
		if et, ok := event.GetEventType(name); !ok {
			t.Errorf("%s is no event the registry knows", name)
		} else if _, ruled := crossingRules[et]; !ruled {
			t.Errorf("%s crosses and has no row in crossingRules: every instance would refuse it", name)
		}
	}
}

// TestCrossingPushesAreLive fails on an entry no longer describing real code, and
// on a crossing a system outside the player profile does not stamp: its producer
// scope crosses nothing, so a crossing left in the ambient domain would be its
// re-derived copy (event.OnWire).
func TestCrossingPushesAreLive(t *testing.T) {
	pushes := parseSystemPushes(t, ".")
	methods := make(map[string]map[string]bool)
	player := make(map[string]bool)
	for _, p := range pushes {
		for name, m := range p.events {
			methods[p.name+":"+name] = m
			player[p.name+":"+name] = p.domain == "player"
		}
	}
	for key := range crossingPushes {
		m, ok := methods[key]
		if !ok {
			t.Errorf("crossingPushes[%q] describes a push that no longer exists", key)
			continue
		}
		if !m["PushCrossing"] && !player[key] {
			t.Errorf("crossingPushes[%q] does not stamp: push it with World.PushCrossing (D-3)", key)
		}
	}
}

// TestCrossingHelpersPushWhatTheyDeclare pins each crossing helper against its body.
// Two D-3 tests read a call site that names no event, so the name they trust has to
// be checked against the World method it stands for: a helper that stopped stamping,
// or started wrapping a different type, would otherwise take its callers out of the
// D-3 table without a single test noticing.
func TestCrossingHelpersPushWhatTheyDeclare(t *testing.T) {
	const path = "../engine/world.go"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	found := make(map[string]string, len(crossingHelpers))
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if _, wrapped := crossingHelpers[fn.Name.Name]; !wrapped {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if ev, helper := crossingHelpers[sel.Sel.Name]; helper && sel.Sel.Name != fn.Name.Name {
				found[fn.Name.Name] = ev
			} else if ev := eventConstName(call.Args[0]); sel.Sel.Name == "PushCrossing" && ev != "" {
				found[fn.Name.Name] = ev
			}
			return true
		})
	}

	for name, want := range crossingHelpers {
		switch got := found[name]; got {
		case want:
		case "":
			t.Errorf("crossingHelpers[%q]: %s declares no World.%s pushing a crossing", name, path, name)
		default:
			t.Errorf("crossingHelpers[%q] wraps %s, but World.%s crosses %s", name, want, name, got)
		}
	}
}

// parseSystemPushes walks every non-test file and records the event constants it
// pushes by name. A push whose type is a variable cannot be resolved here and is
// left to the runtime tap in internal/app.
func parseSystemPushes(t *testing.T, dir string) []systemPushes {
	t.Helper()

	domains := parseSystemDomains(t, "../manifest/definition.go")
	var out []systemPushes
	fset := token.NewFileSet()
	for _, n := range packageFiles(t, dir) {
		f, err := parser.ParseFile(fset, dir+"/"+n, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", n, err)
		}
		name := declaredName(f)
		if name == "" {
			continue // a helper file declares no system
		}
		domain, ok := domains[name]
		if !ok {
			continue // unregistered; TestSystemDomainProfiles already reports it
		}

		p := systemPushes{name: name, file: n, domain: domain, events: map[string]map[string]bool{}}
		record := func(ev, method string) {
			if p.events[ev] == nil {
				p.events[ev] = map[string]bool{}
			}
			p.events[ev][method] = true
		}
		ast.Inspect(f, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if ev, wrapped := crossingHelpers[sel.Sel.Name]; wrapped {
				record(ev, "PushCrossing")
				return true
			}
			if !pushMethods[sel.Sel.Name] {
				return true
			}
			if ev := eventConstName(call.Args[0]); ev != "" {
				record(ev, sel.Sel.Name)
			}
			return true
		})
		out = append(out, p)
	}
	return out
}

// eventConstName resolves "event.EventFoo" to "EventFoo"; anything else is a
// variable or expression this walk cannot resolve.
func eventConstName(arg ast.Expr) string {
	sel, ok := arg.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "event" || !strings.HasPrefix(sel.Sel.Name, "Event") {
		return ""
	}
	return sel.Sel.Name
}

// TestStampedEventsAreExplicitlyStamped asserts a Stamped declaration is earned: the
// class defers replication to GameEvent.Domain, whose zero value and ambient default
// is core.DomainShared, so a type nothing stamps is misdeclared. The scan covers
// internal/system and internal/mode; app and fsm push through the same World
// methods and are covered by the runtime audit instead.
func TestStampedEventsAreExplicitlyStamped(t *testing.T) {
	event.EnsureRegistry()

	stamped := make(map[string]bool) // event name -> some producer resolves a domain
	pushed := make(map[string]bool)
	for _, dir := range []string{".", "../mode"} {
		collectStampingEvidence(t, dir, pushed, stamped)
	}

	var bad []string
	for name := range pushed {
		et, ok := event.GetEventType(name)
		if !ok || event.ClassOf(et) != event.ClassStamped {
			continue
		}
		if !stamped[name] {
			bad = append(bad, name+": declared stamped, but every producer pushes it in the ambient domain")
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		t.Fatalf("stamped types no producer resolves:\n  %s", strings.Join(bad, "\n  "))
	}
}

// collectStampingEvidence records which events a package pushes and which of them
// some call site stamps, either through a domain-naming method or inside WithDomain.
func collectStampingEvidence(t *testing.T, dir string, pushed, stamped map[string]bool) {
	t.Helper()

	fset := token.NewFileSet()
	for _, n := range packageFiles(t, dir) {
		f, err := parser.ParseFile(fset, dir+"/"+n, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", n, err)
		}
		// A file that opens a WithDomain scope stamps everything pushed inside it,
		// which this walk cannot delimit, so the whole file counts as stamping.
		scoped := false
		ast.Inspect(f, func(node ast.Node) bool {
			if sel, ok := node.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithDomain" {
				scoped = true
			}
			return true
		})
		ast.Inspect(f, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if ev, wrapped := crossingHelpers[sel.Sel.Name]; wrapped {
				pushed[ev], stamped[ev] = true, true
				return true
			}
			if !pushMethods[sel.Sel.Name] {
				return true
			}
			ev := eventConstName(call.Args[0])
			if ev == "" {
				return true
			}
			pushed[ev] = true
			if scoped || stampingPush[sel.Sel.Name] {
				stamped[ev] = true
			}
			return true
		})
	}
}

// sortedPushed orders one system's pushed event names for deterministic diagnostics
func sortedPushed(m map[string]map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
