package fsm

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/toml/macro"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
)

// LoadScenario parses a one-document scenario, expands the macros it defines and
// populates the Machine, replacing any graph it held
func (m *Machine[T]) LoadScenario(data []byte) error {
	p := toml.NewParser(data)
	parsed, err := p.Parse()
	if err != nil {
		return fmt.Errorf("failed to parse scenario: %w", err)
	}
	if parsed, err = macro.ExpandDocument(parsed); err != nil {
		return fmt.Errorf("failed to expand scenario: %w", err)
	}
	return m.LoadScenarioFromMap(parsed)
}

// LoadScenarioFromMap builds the Machine from a pre-parsed scenario document, or
// returns the dialect.Faults it found, each at its path in doc. Used by the file
// loader after merging external includes.
func (m *Machine[T]) LoadScenarioFromMap(doc map[string]any) error {
	// 1. Decode the document into the intermediate config structs
	faults := unknownKeys(doc)
	var config ScenarioDoc
	if err := toml.Decode(doc, &config); err != nil {
		return append(faults, dialect.Narrow(nil, doc, &config, toml.Decode)...)
	}

	// Enforce regions existence
	if len(config.Regions) == 0 {
		faults = append(faults, dialect.Fault{Path: dialect.Path{"regions"}, Msg: "at least one region must be defined"})
	}
	const narrowed = "only_systems already disables every system it does not name; drop disabled_systems"
	if c := config.Systems; c != nil && c.OnlySystems != nil && len(c.DisabledSystems) > 0 {
		faults = append(faults, dialect.Fault{Path: dialect.Path{"systems", "disabled_systems"}, Msg: narrowed})
	}
	for _, name := range slices.Sorted(maps.Keys(config.Regions)) {
		if r := config.Regions[name]; r.OnlySystems != nil && len(r.DisabledSystems) > 0 {
			faults = append(faults, dialect.Fault{Path: dialect.Path{"regions", name, "disabled_systems"}, Msg: narrowed})
		}
	}

	// 2. Clear existing graph
	m.nodes = make(map[StateID]*Node[T])
	m.regions = make(map[string]*RegionState)
	m.regionOrder = m.regionOrder[:0]
	m.regionInitials = make(map[string]StateID)
	m.regionConfigs = make(map[string]*RegionConfig)
	m.variables = make(map[string]int64)
	m.delayedActions = make(map[string][]DelayedAction[T])
	m.compiledActions = make(map[uint32]Action[T])
	m.nextActionID = 0
	m.active.clear()

	// 3. Store systems config
	m.systemsConfig = config.Systems

	// 4. First Pass: Create State IDs and Nodes/Root node
	m.nodes[StateRoot] = m.AddState(StateRoot, "Root", StateNone)
	nameToID := make(map[string]StateID)
	nameToID["Root"] = StateRoot

	if config.States == nil {
		config.States = make(map[string]*StateConfig)
	}
	if _, ok := config.States["Root"]; !ok {
		config.States["Root"] = &StateConfig{}
	}

	// Generate IDs, Root = 1
	nextID := 2

	// Sort keys for deterministic ID generation
	stateNames := make([]string, 0, len(config.States))
	for name := range config.States {
		if name != "Root" {
			stateNames = append(stateNames, name)
		}
	}
	sort.Strings(stateNames)

	for _, name := range stateNames {
		nameToID[name] = StateID(nextID)
		nextID++
	}

	// Store region configs before action compilation (reference validation)
	for regionName, regionCfg := range config.Regions {
		cfgCopy := regionCfg
		m.regionConfigs[regionName] = &cfgCopy
	}

	// 5. Second Pass: build nodes, each fault at its state's path
	stated := len(faults)
	orderedNames := append([]string{"Root"}, stateNames...) // deterministic diagnostics
	for _, name := range orderedNames {
		cfg := config.States[name]
		id := nameToID[name]
		at := dialect.Path{"states", name}

		var node *Node[T]
		if id == StateRoot {
			node = m.nodes[StateRoot]
			if len(cfg.OnEnter) > 0 || len(cfg.OnUpdate) > 0 || len(cfg.OnExit) > 0 {
				faults = append(faults, dialect.Fault{Path: at, Msg: "on_enter/on_update/on_exit are not permitted; " +
					"Root is shared by every region and its actions run once per region. " +
					"Put one-shot setup in a dedicated region's initial state"})
			}
		} else {
			pName := cfg.Parent
			if pName == "" {
				pName = "Root"
			}
			parentID, ok := nameToID[pName]
			if !ok {
				faults = append(faults, dialect.Fault{Path: at.Key("parent"), Msg: fmt.Sprintf("unknown parent '%s'", pName)})
				continue
			}
			node = m.AddState(id, name, parentID)
		}

		var f dialect.Faults
		node.OnEnter, f = m.compileActions(at.Key("on_enter"), cfg.OnEnter, nameToID, true)
		faults = append(faults, f...)
		node.OnUpdate, f = m.compileActions(at.Key("on_update"), cfg.OnUpdate, nameToID, false)
		faults = append(faults, f...)
		node.OnExit, f = m.compileActions(at.Key("on_exit"), cfg.OnExit, nameToID, true)
		faults = append(faults, f...)
		faults = append(faults, m.compileTransitions(at.Key("transitions"), node, cfg.Transitions, nameToID)...)
	}

	// 6. Finalize: Compile Paths for LCA, over a graph whose every state built
	if len(faults) == stated {
		faults = append(faults, dialect.At(nil, m.CompilePaths())...)
	}

	// 7. Build state metadata for telemetry
	m.StateDurations = make(map[StateID]time.Duration)
	m.StateIndices = make(map[StateID]int)
	m.StateCount = len(stateNames) // Excludes Root

	for idx, name := range stateNames {
		id := nameToID[name]
		m.StateIndices[id] = idx

		// Extract duration from StateTimeExceeds guards
		if cfg, ok := config.States[name]; ok {
			for _, trans := range cfg.Transitions {
				if trans.Guard == "StateTimeExceeds" && trans.GuardArgs != nil {
					if ms, ok := trans.GuardArgs["ms"]; ok {
						switch v := ms.(type) {
						case float64:
							m.StateDurations[id] = time.Duration(v) * time.Millisecond
						case int64:
							m.StateDurations[id] = time.Duration(v) * time.Millisecond
						case int:
							m.StateDurations[id] = time.Duration(v) * time.Millisecond
						}
					}
				}
			}
		}
	}

	// 8. Resolve each region's initial state, in name order
	for _, regionName := range slices.Sorted(maps.Keys(config.Regions)) {
		regionCfg := config.Regions[regionName]
		// Skip regions without initial (states-only, spawned dynamically)
		if regionCfg.Initial == "" {
			continue
		}
		initialID, ok := nameToID[regionCfg.Initial]
		if !ok {
			faults = append(faults, dialect.Fault{Path: dialect.Path{"regions", regionName, "initial"},
				Msg: fmt.Sprintf("unknown initial state '%s'", regionCfg.Initial)})
			continue
		}
		m.regionInitials[regionName] = initialID
	}

	if len(faults) > 0 {
		return faults
	}
	return nil
}

// GetStateID resolves a state name to ID
func (m *Machine[T]) GetStateID(name string) (StateID, bool) {
	for id, node := range m.nodes {
		if node.Name == name {
			return id, true
		}
	}
	return StateNone, false
}

// StateName resolves a state id to its configured name; "" when unknown.
func (m *Machine[T]) StateName(id StateID) string {
	if n, ok := m.nodes[id]; ok {
		return n.Name
	}
	return ""
}

// DeclaredRegions returns the configured region names in sorted order.
// Regions without an initial state are included: they are spawn targets.
func (m *Machine[T]) DeclaredRegions() []string {
	names := make([]string, 0, len(m.regionConfigs))
	for n := range m.regionConfigs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// RegionTelemetry reports one region's runtime state for status publication.
func (m *Machine[T]) RegionTelemetry(name string) RegionTelemetry {
	r, ok := m.regions[name]
	if !ok {
		return RegionTelemetry{}
	}
	return RegionTelemetry{
		State:       m.StateName(r.ActiveStateID),
		StateID:     r.ActiveStateID,
		TimeInState: r.TimeInState,
		MaxDuration: m.StateDurations[r.ActiveStateID],
		Index:       m.StateIndices[r.ActiveStateID],
		Paused:      r.Paused,
		Active:      true,
	}
}

// compileActions compiles the action list at path at, each fault at its element
func (m *Machine[T]) compileActions(at dialect.Path, configs []ActionConfig, nameToID map[string]StateID, lifecycle bool) ([]Action[T], dialect.Faults) {
	actions := make([]Action[T], 0, len(configs))
	var faults dialect.Faults
	for i, cfg := range configs {
		action, err := m.compileAction(cfg, nameToID, lifecycle)
		if err != nil {
			faults = append(faults, dialect.At(at.Index(i), err)...)
			continue
		}
		actions = append(actions, action)
	}
	return actions, faults
}

func (m *Machine[T]) compileAction(cfg ActionConfig, nameToID map[string]StateID, lifecycle bool) (Action[T], error) {
	resolve := func(name string) (StateID, bool) {
		id, ok := nameToID[name]
		return id, ok
	}
	if cfg.Reconcile {
		if !lifecycle {
			return Action[T]{}, fmt.Errorf("reconcile is valid only on state on_enter/on_exit actions")
		}
		if cfg.Action != "EmitEvent" {
			return Action[T]{}, fmt.Errorf("reconcile requires action 'EmitEvent', got %q", cfg.Action)
		}
		et, ok := event.GetEventType(cfg.Event)
		if !ok {
			return Action[T]{}, fmt.Errorf("reconcile names unknown event type %q", cfg.Event)
		}
		if class := event.ClassOf(et); class != event.ClassLocal {
			return Action[T]{}, fmt.Errorf("reconcile event %q is %s, want local", cfg.Event, class)
		}
		if cfg.DelayMs != 0 {
			return Action[T]{}, fmt.Errorf("reconcile event %q cannot be delayed", cfg.Event)
		}
		if cfg.Guard != "" {
			return Action[T]{}, fmt.Errorf("reconcile event %q cannot have an action guard", cfg.Event)
		}
	}

	entry, ok := m.actionReg[cfg.Action]
	if !ok {
		return Action[T]{}, fmt.Errorf("unknown action function '%s'", cfg.Action)
	}
	if entry.refuse != "" {
		return Action[T]{}, fmt.Errorf("action '%s': %s", cfg.Action, entry.refuse)
	}
	if key := unreadKey(cfg, entry.keys); key != "" {
		return Action[T]{}, fmt.Errorf("action '%s' takes no %s", cfg.Action, key)
	}
	args, err := entry.compile(cfg, resolve)
	if err != nil {
		return Action[T]{}, fmt.Errorf("action '%s': %w", cfg.Action, err)
	}

	var guard GuardFunc[T]
	if cfg.Guard != "" {
		if guard, err = m.guard(cfg.Guard, cfg.GuardArgs, Trigger{}); err != nil {
			return Action[T]{}, fmt.Errorf("action '%s': %w", cfg.Action, err)
		}
	}

	// The variables a reconciled payload reads, a pick's among them, in name order
	var reconcileVars []string
	if cfg.Reconcile {
		for _, name := range cfg.PayloadVars {
			if name != "" {
				reconcileVars = append(reconcileVars, name)
			}
		}
		if cfg.Pick != nil {
			reconcileVars = append(reconcileVars, cfg.Pick.Var)
		}
		slices.Sort(reconcileVars)
		reconcileVars = slices.Compact(reconcileVars)
	}

	m.nextActionID++
	action := Action[T]{
		ID:            m.nextActionID,
		Func:          entry.run,
		Args:          args,
		Guard:         guard,
		DelayMs:       cfg.DelayMs,
		Reconcile:     cfg.Reconcile,
		ReconcileVars: reconcileVars,
	}
	m.compiledActions[action.ID] = action
	return action, nil
}

// compileTransitions compiles the transitions at path at onto node, each fault
// at its element, and its actions' at theirs
func (m *Machine[T]) compileTransitions(at dialect.Path, node *Node[T], configs []TransitionConfig, nameToID map[string]StateID) dialect.Faults {
	var faults dialect.Faults
	for i, cfg := range configs {
		t, err := m.compileTransition(cfg, nameToID)
		actions, f := m.compileActions(at.Index(i).Key("actions"), cfg.Actions, nameToID, false)
		faults = append(append(faults, dialect.At(at.Index(i), err)...), f...)
		t.Actions = actions
		node.Transitions = append(node.Transitions, t)
	}
	return faults
}

func (m *Machine[T]) compileTransition(cfg TransitionConfig, nameToID map[string]StateID) (Transition[T], error) {
	var targetID StateID
	if cfg.Internal {
		// Internal transitions have no target
		if cfg.Target != "" {
			return Transition[T]{}, fmt.Errorf("internal transition cannot have target '%s'", cfg.Target)
		}
	} else {
		id, ok := nameToID[cfg.Target]
		if !ok {
			return Transition[T]{}, fmt.Errorf("transition references unknown target '%s'", cfg.Target)
		}
		targetID = id
	}

	var eventType event.EventType
	if cfg.Trigger != "Tick" {
		et, ok := event.GetEventType(cfg.Trigger)
		if !ok {
			return Transition[T]{}, fmt.Errorf("unknown event type '%s'", cfg.Trigger)
		}
		eventType = et
	}
	trigger := Trigger{Event: event.GetEventName(eventType), Payload: event.NewPayloadStruct(eventType)}
	for _, key := range slices.Sorted(maps.Keys(cfg.CaptureVars)) {
		if err := trigger.Reads(key, "number or bool", capturedField); err != nil {
			return Transition[T]{}, fmt.Errorf("capture_vars: %w", err)
		}
	}

	var guard GuardFunc[T]
	if cfg.Guard != "" {
		var err error
		if guard, err = m.guard(cfg.Guard, cfg.GuardArgs, trigger); err != nil {
			return Transition[T]{}, err
		}
	}
	return Transition[T]{
		TargetID:    targetID,
		Event:       eventType,
		Guard:       guard,
		CaptureVars: cfg.CaptureVars,
		Internal:    cfg.Internal,
	}, nil
}

// capturedField is captured over a payload, as Trigger.Reads takes it
func capturedField(payload any, key string) (int64, bool) { return captured(StructValue(payload), key) }

// guard makes the guard name and args spell from the registered guards and the
// dialect tree's And, Or and Not over them, each leaf built for t
func (m *Machine[T]) guard(name string, args map[string]any, t Trigger) (GuardFunc[T], error) {
	return dialect.Tree[GuardFunc[T]]{
		Leaf: func(name string) (func(map[string]any) (GuardFunc[T], error), bool) {
			g, ok := m.guardReg[name]
			return func(args map[string]any) (GuardFunc[T], error) { return g.build(args, t) }, ok
		},
		All: allOf[T],
		Any: anyOf[T],
		Not: negate[T],
	}.Build(name, args)
}

// allOf, anyOf and negate are And, Or and Not over guards; And and Or of no guards
// both pass
func allOf[T any](gs []GuardFunc[T]) GuardFunc[T] {
	return func(ctx T, region *RegionState, payload any) bool {
		for _, g := range gs {
			if !g(ctx, region, payload) {
				return false
			}
		}
		return true
	}
}

func anyOf[T any](gs []GuardFunc[T]) GuardFunc[T] {
	return func(ctx T, region *RegionState, payload any) bool {
		for _, g := range gs {
			if g(ctx, region, payload) {
				return true
			}
		}
		return len(gs) == 0
	}
}

func negate[T any](g GuardFunc[T]) GuardFunc[T] {
	return func(ctx T, region *RegionState, payload any) bool { return !g(ctx, region, payload) }
}

// unreadKey names a key of its own table cfg sets that an action reading only keys
// would ignore
func unreadKey(cfg ActionConfig, keys []string) string {
	for _, k := range [...]struct {
		key string
		set bool
	}{
		{"event", cfg.Event != ""},
		{"payload", cfg.Payload != nil},
		{"payload_vars", cfg.PayloadVars != nil},
		{"pick", cfg.Pick != nil},
		{"origin", cfg.Origin != nil},
		{"region", cfg.Region != ""},
		{"initial_state", cfg.InitialState != ""},
	} {
		if k.set && !slices.Contains(keys, k.key) {
			return k.key
		}
	}
	return ""
}

// unknownKeys refuses a key no config field takes under [systems], a region or a
// state, each a fault at the table it sits in; a top-level key is its embedder's
// to check, as a scenario's [map] is and a bot graph's [bot]
func unknownKeys(doc map[string]any) dialect.Faults {
	var unknown toml.UnknownKeys
	for _, k := range toml.Unmapped(doc, (*ScenarioDoc)(nil)) {
		if len(k) > 1 {
			unknown = append(unknown, k)
		}
	}
	return dialect.At(nil, unknown)
}
