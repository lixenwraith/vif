package fsm

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
)

// NewMachine creates a new FSM instance
func NewMachine[T any]() *Machine[T] {
	m := &Machine[T]{
		nodes:          make(map[StateID]*Node[T]),
		regionInitials: make(map[string]StateID),
		regionConfigs:  make(map[string]*RegionConfig),
		regions:        make(map[string]*RegionState),
		variables:      make(map[string]int64),
		delayedActions: make(map[string][]DelayedAction[T]),

		guardReg:        make(map[string]guardEntry[T]),
		actionReg:       make(map[string]actionEntry[T]),
		compiledActions: make(map[uint32]Action[T]),

		StateDurations: make(map[StateID]time.Duration),
		StateIndices:   make(map[StateID]int),
		StateCount:     0,
	}
	return m
}

// RegisterGuard registers name as a guard whose guard_args decode strictly into A,
// which build makes the guard of once at load; an A of no fields takes none
func (m *Machine[T]) RegisterGuard[A any](name string, build func(*A) (GuardFunc[T], error)) {
	m.RegisterPayloadGuard(name, func(a *A, _ Trigger) (GuardFunc[T], error) { return build(a) })
}

// RegisterPayloadGuard registers a guard that reads its trigger's payload, whose
// build resolves each field it names against the trigger at load
func (m *Machine[T]) RegisterPayloadGuard[A any](name string, build func(*A, Trigger) (GuardFunc[T], error)) {
	m.guardReg[name] = guardEntry[T]{
		args: dialect.Fields[A](),
		build: func(args map[string]any, t Trigger) (GuardFunc[T], error) {
			a, err := dialect.Decode[A](args)
			if err != nil {
				return nil, err
			}
			return build(a, t)
		},
	}
}

// RegisterAction registers name to run with what compile makes of its payload,
// decoded strictly into A once at load; an A of no fields takes no payload
func (m *Machine[T]) RegisterAction[A, R any](name string, compile func(*A) (R, error), run func(T, R)) {
	var keys []string
	args := dialect.Fields[A]()
	if args != nil {
		keys = []string{"payload"}
	}
	m.actionReg[name] = actionEntry[T]{
		keys: keys,
		args: args,
		compile: func(cfg ActionConfig, _ StateResolver) (any, error) {
			a, err := dialect.Decode[A](cfg.Payload)
			if err != nil {
				return nil, fmt.Errorf("payload: %w", err)
			}
			return compile(a)
		},
		run: func(ctx T, args any) { r, _ := args.(R); run(ctx, r) },
	}
}

// RegisterKeyedAction registers name to run with what compile makes of the keys of
// its own table it reads, keys, as the region actions and EmitEvent do
func (m *Machine[T]) RegisterKeyedAction[R any](name string, keys []string, compile func(ActionConfig, StateResolver) (R, error), run func(T, R)) {
	m.actionReg[name] = actionEntry[T]{
		keys: keys,
		compile: func(cfg ActionConfig, resolve StateResolver) (any, error) {
			return compile(cfg, resolve)
		},
		run: func(ctx T, args any) { r, _ := args.(R); run(ctx, r) },
	}
}

// RefuseAction makes a load naming name fail with reason, for an embedder whose
// scripts must not use it; the vocabulary leaves it out
func (m *Machine[T]) RefuseAction(name, reason string) {
	m.actionReg[name] = actionEntry[T]{refuse: reason}
}

// Payload is the compile of an action that runs with its payload as decoded
func Payload[A any](a *A) (*A, error) { return a, nil }

// Vocabulary lists the guards and actions a load resolves, And, Or and Not
// included and refused actions left out, in the order -schema prints them
func (m *Machine[T]) Vocabulary() []dialect.Entry {
	out := dialect.TreeEntries()
	for name, g := range m.guardReg {
		out = append(out, dialect.Entry{Name: name, Kind: dialect.KindGuard, Args: g.args})
	}
	for name, a := range m.actionReg {
		if a.refuse == "" {
			out = append(out, dialect.Entry{Name: name, Kind: dialect.KindAction, Keys: a.keys, Args: a.args})
		}
	}
	dialect.Sort(out)
	return out
}

// Init initializes all configured regions
func (m *Machine[T]) Init(ctx T) error {
	if len(m.regionInitials) == 0 {
		return fmt.Errorf("FSM has no defined regions to initialize")
	}

	// Clear variables on init
	m.variables = make(map[string]int64)
	m.delayedActions = make(map[string][]DelayedAction[T])

	// Multi-region initialization, sorted init order
	names := make([]string, 0, len(m.regionInitials))
	for name := range m.regionInitials {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, regionName := range names {
		if err := m.initRegion(ctx, regionName, m.regionInitials[regionName], "init"); err != nil {
			return fmt.Errorf("region '%s': %w", regionName, err)
		}
	}

	return nil
}

// initRegion initializes a single region; op labels the cause for observers.
func (m *Machine[T]) initRegion(ctx T, regionName string, initialID StateID, op string) error {
	node, ok := m.nodes[initialID]
	if !ok {
		return fmt.Errorf("initial state ID %d not found", initialID)
	}

	region := &RegionState{
		Name:          regionName,
		ActiveStateID: initialID,
		TimeInState:   0,
		ActivePath:    make([]StateID, len(node.Path)),
		Paused:        false,
	}
	copy(region.ActivePath, node.Path)
	m.refreshRegionMask(region)

	// Track insertion order; idempotent for re-init of an existing name
	if _, exists := m.regions[regionName]; !exists {
		m.regionOrder = append(m.regionOrder, regionName)
	}
	m.regions[regionName] = region
	m.delayedActions[regionName] = nil
	m.refreshActive()

	// Observed before OnEnter so the region record precedes what it emits
	m.notifyRegion(op, regionName, initialID)

	// Execute OnEnter for the entire chain from Root to Initial
	for i, id := range region.ActivePath {
		if n, exists := m.nodes[id]; exists {
			m.executeActions(ctx, region, id, n.OnEnter)
		}
		if m.ended(ctx, region, i) {
			break
		}
	}

	return nil
}

// Update advances the FSM by delta time for all active regions
func (m *Machine[T]) Update(ctx T, dt time.Duration) {
	// Snapshot into a reusable buffer in deterministic order
	m.updateOrder = append(m.updateOrder[:0], m.regionOrder...)

	for _, name := range m.updateOrder {
		region, ok := m.regions[name]
		if !ok {
			continue // Region terminated during this update
		}
		if region.Paused {
			continue
		}
		m.updateRegion(ctx, region, dt)
	}

}

// updateRegion advances a single region, handling automatic transitions (Event == 0) and per-tick actions
func (m *Machine[T]) updateRegion(ctx T, region *RegionState, dt time.Duration) {
	if region.ActiveStateID == StateNone {
		return
	}

	region.TimeInState += dt

	// Delayed actions due now, then on_update along the active path, root → leaf
	top := len(region.ActivePath) - 1
	m.processDelayedActions(ctx, region, dt)
	if m.ended(ctx, region, top) {
		return
	}
	for _, id := range region.ActivePath {
		if n, ok := m.nodes[id]; ok {
			m.executeActions(ctx, region, id, n.OnUpdate)
		}
		if m.ended(ctx, region, top) {
			return
		}
	}

	// An ask the authority never answered, lost or refused, is given up
	if region.asked && m.AskUpdates > 0 {
		if region.waited++; region.waited >= m.AskUpdates {
			m.land(ctx, region)
		}
	}
	if m.following || region.proposed || region.ticking {
		return
	}
	// Evaluate Tick Transitions (Event == 0), bubble up
	currID := region.ActiveStateID
	for currID != StateNone {
		node := m.nodes[currID]
		for i := range node.Transitions {
			trans := &node.Transitions[i]
			if trans.Event == 0 && (trans.Guard == nil || trans.Guard(ctx, region, nil)) {
				m.take(ctx, region, currID, i, event.EventNone, nil)
				return
			}
		}
		currID = node.ParentID
	}
}

// take moves a region by the transition its guard passed: in place, or through
// Propose to the authority's barrier, parking the region until Apply brings it
// back at the committed tick with the unguarded Tick hops after its target folded
// in (fold). An internal one parks nothing, so every event it counts is proposed;
// on Tick it holds the region's Ticks, as its guard would pass again until it lands.
func (m *Machine[T]) take(ctx T, region *RegionState, owner StateID, index int, trigger event.EventType, payload any) {
	m.takeWith(ctx, region, owner, index, trigger, payloadVars(payload, m.nodes[owner].Transitions[index].CaptureVars))
}

// takeWith is take with the variables already captured, as a granted ask brings them.
func (m *Machine[T]) takeWith(ctx T, region *RegionState, owner StateID, index int, trigger event.EventType, vars []event.FSMVar) {
	trans := &m.nodes[owner].Transitions[index]
	if m.proposing && m.Propose != nil {
		then, end := m.fold(trans)
		switch {
		case !trans.Internal:
			region.proposed = true
			m.await(region, end)
		case trans.Event == 0:
			region.ticking = true
		}
		m.Propose(region.Name, owner, index, trigger, vars, then)
		return
	}
	m.commit(ctx, region, trans, trigger, vars)
}

// await sets the state a region, proposed or asked, waits to enter, whose events
// its masks then let through to be parked; unawait ends a wait no transition
// landed to end, leaving the machine's mask to its caller.
func (m *Machine[T]) await(region *RegionState, end StateID) {
	region.target = end
	m.refreshRegionMask(region)
	m.refreshActive()
}

func (m *Machine[T]) unawait(region *RegionState) {
	region.proposed, region.asked, region.ticking, region.parked = false, false, false, nil
	m.refreshRegionMask(region)
}

// foldMax bounds the hops a crossing carries, as a cycle of unguarded hops would
// otherwise never end.
const foldMax = 32

// fold is the chain of unguarded Tick hops after trans's target and the state it
// ends in, which the authority carries in the crossing it proposes so every
// instance takes the chain at one tick rather than a lead a hop: from each state
// entered, up its path, the first Tick transition met decides, an unguarded
// external one a hop and any other the end, since a guest evaluates no Tick's guard.
func (m *Machine[T]) fold(trans *Transition[T]) ([]event.FSMHop, StateID) {
	at := trans.TargetID
	if trans.Internal {
		return nil, at
	}
	var then []event.FSMHop
	seen := map[StateID]bool{at: true}
	for len(then) < foldMax {
		owner, index, ok := m.unguardedTick(at)
		if !ok {
			break
		}
		next := m.nodes[owner].Transitions[index].TargetID
		if seen[next] {
			break
		}
		seen[next] = true
		then = append(then, event.FSMHop{Owner: int(owner), Index: index})
		at = next
	}
	return then, at
}

// unguardedTick is the Tick transition state takes at its next update with
// nothing to evaluate, if that is the first Tick transition on the way up its
// path; a guarded, internal or self-targeting one first is the chain's end.
func (m *Machine[T]) unguardedTick(state StateID) (StateID, int, bool) {
	for id := state; id != StateNone; {
		node, ok := m.nodes[id]
		if !ok {
			return 0, 0, false
		}
		for i := range node.Transitions {
			if t := &node.Transitions[i]; t.Event == 0 {
				return id, i, t.Guard == nil && !t.Internal && t.TargetID != id
			}
		}
		id = node.ParentID
	}
	return 0, 0, false
}

// hop takes one transition of a folded chain where the chain before it left the
// region: the state owning it still on the active path and the transition an
// unguarded Tick; a region the chain ended takes no more.
func (m *Machine[T]) hop(ctx T, region *RegionState, hop event.FSMHop) error {
	if r, ok := m.regions[region.Name]; !ok || r != region {
		return nil
	}
	owner := StateID(hop.Owner)
	node, ok := m.nodes[owner]
	if !ok || !slices.Contains(region.ActivePath, owner) || hop.Index < 0 || hop.Index >= len(node.Transitions) {
		return fmt.Errorf("region %q in %s has no hop %d of state %d", region.Name, m.StateName(region.ActiveStateID), hop.Index, hop.Owner)
	}
	trans := &node.Transitions[hop.Index]
	if trans.Event != 0 || trans.Guard != nil || trans.Internal {
		return fmt.Errorf("region %q: hop %d of state %d is not an unguarded Tick transition", region.Name, hop.Index, hop.Owner)
	}
	m.commit(ctx, region, trans, event.EventNone, nil)
	return nil
}

// parkedEventsMax bounds what a region holds for a transition that never lands.
const parkedEventsMax = 32

// reactsAlong reports whether the path to state reacts to an event type.
func (m *Machine[T]) reactsAlong(state StateID, et event.EventType) bool {
	node, ok := m.nodes[state]
	if !ok {
		return false
	}
	for _, id := range node.Path {
		if n, ok := m.nodes[id]; ok && n.triggers.has(et) {
			return true
		}
	}
	return false
}

// commit takes a transition now: its captured variables, then its actions alone
// for an internal one, else the exit, transition and enter phases.
func (m *Machine[T]) commit(ctx T, region *RegionState, trans *Transition[T], trigger event.EventType, vars []event.FSMVar) {
	for _, v := range vars {
		m.variables[v.Name] = v.Value
	}
	if trans.Internal {
		if m.OnTransition != nil {
			m.OnTransition(region.Name, region.ActiveStateID, region.ActiveStateID, trigger, true)
		}
		m.executeActions(ctx, region, region.ActiveStateID, trans.Actions)
		m.ended(ctx, region, len(region.ActivePath)-1)
		return
	}
	m.transitionRegion(ctx, region, trans.TargetID, trigger, trans.Actions)
}

// Apply takes the transition the authority committed, whatever this machine would
// have evaluated: a region that follows moves by these alone. A state change,
// taken or refused, is the one the region was parked for; an internal one leaves
// the park to it, and on Tick ends the hold its proposal set.
func (m *Machine[T]) Apply(ctx T, p *event.FSMTransitionPayload) error {
	region, ok := m.regions[p.Region]
	if !ok {
		return fmt.Errorf("region %q is not active", p.Region)
	}
	owner := StateID(p.Owner)
	node, ok := m.nodes[owner]
	if !ok || !slices.Contains(region.ActivePath, owner) || p.Index < 0 || p.Index >= len(node.Transitions) {
		m.unawait(region)
		m.refreshActive()
		return fmt.Errorf("region %q in %s has no transition %d of state %d", p.Region, m.StateName(region.ActiveStateID), p.Index, p.Owner)
	}
	trans := &node.Transitions[p.Index]
	if trans.Internal {
		if trans.Event == 0 {
			region.ticking = false
		}
		m.commit(ctx, region, trans, p.Trigger, p.Vars)
		return nil
	}
	region.proposed, region.asked = false, false
	parked := region.parked
	region.parked = nil
	m.commit(ctx, region, trans, p.Trigger, p.Vars)
	for _, h := range p.Then {
		if err := m.hop(ctx, region, h); err != nil {
			return err
		}
	}
	m.replay(ctx, region, parked)
	return nil
}

// replay hands a region the events it parked, in order, where it now stands; a
// transition one takes, or asks for, parks the rest again.
func (m *Machine[T]) replay(ctx T, region *RegionState, parked []event.GameEvent) {
	for _, ev := range parked {
		if r, ok := m.regions[region.Name]; ok && r == region {
			m.handleEventInRegion(ctx, region, ev)
		}
	}
}

// land ends a region's wait on a transition it asked for, with none landed.
func (m *Machine[T]) land(ctx T, region *RegionState) {
	parked := region.parked
	m.unawait(region)
	m.refreshActive()
	m.replay(ctx, region, parked)
}

// Steer sets who moves the machine: following, Apply alone, and asking beside it,
// Ask for what a local event triggers; proposing, Propose and then Apply; none, the
// machine itself, in place. A change drops what was proposed or asked and not
// applied, so nothing waits on an authority this is no longer, or no longer has.
func (m *Machine[T]) Steer(following, proposing, asking bool) {
	asking = asking && following
	if following == m.following && proposing == m.proposing && asking == m.asking {
		return
	}
	m.following, m.proposing, m.asking = following, proposing, asking
	for _, name := range m.regionOrder {
		m.unawait(m.regions[name])
	}
	m.refreshActive()
}

// ExecuteAction runs a registered action by name, for embedder hooks such as
// ReconcileSystems
func (m *Machine[T]) ExecuteAction(ctx T, actionName string, args any) bool {
	a, ok := m.actionReg[actionName]
	if !ok || a.run == nil {
		return false
	}
	a.run(ctx, args)
	return true
}

// executeActions runs a slice of actions, respecting guards and delays, with the
// region busy, so a TerminateRegion of it waits for the list's end
func (m *Machine[T]) executeActions(ctx T, region *RegionState, owner StateID, actions []Action[T]) {
	busy := region.busy
	region.busy = true
	for _, action := range actions {
		// Check guard (action guards have no payload context)
		if action.Guard != nil && !action.Guard(ctx, region, nil) {
			continue
		}

		// Handle delay
		if action.DelayMs > 0 {
			m.delayedActions[region.Name] = append(m.delayedActions[region.Name], DelayedAction[T]{
				Remaining: time.Duration(action.DelayMs) * time.Millisecond,
				Owner:     owner,
				Action:    Action[T]{ID: action.ID, Func: action.Func, Args: action.Args},
			})
			continue
		}

		// Execute immediately
		action.Func(ctx, action.Args)
	}
	region.busy = busy
}

// processDelayedActions executes actions whose delay has elapsed, dt-driven countdown
func (m *Machine[T]) processDelayedActions(ctx T, region *RegionState, dt time.Duration) {
	delayed := m.delayedActions[region.Name]
	if len(delayed) == 0 {
		return
	}

	// The actions due at one update are one list
	busy := region.busy
	region.busy = true
	remaining := delayed[:0]
	for i := range delayed {
		delayed[i].Remaining -= dt
		if delayed[i].Remaining <= 0 {
			delayed[i].Action.Func(ctx, delayed[i].Action.Args)
		} else {
			remaining = append(remaining, delayed[i])
		}
	}
	region.busy = busy
	m.delayedActions[region.Name] = remaining
}

// Reacts reports whether some state's transition triggers on et, whichever regions
// are active, for an embedder choosing what to deliver ahead of HandleEvent.
func (m *Machine[T]) Reacts(et event.EventType) bool { return m.reacts.has(et) }

// LocalTriggers names each transition a local event triggers, "State on Event" in
// name order. Only the instance whose player made such an event holds it and can
// judge the transition, which it takes where the machine is its own and asks the
// authority for where it follows (D-20): one player's to do, never one of several.
func (m *Machine[T]) LocalTriggers() []string {
	var out []string
	for _, node := range m.nodes {
		for i := range node.Transitions {
			if et := node.Transitions[i].Event; localTrigger(et) {
				out = append(out, node.Name+" on "+event.GetEventName(et))
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// localTrigger reports an event only the instance that made it holds: never Tick,
// the machine's own pulse on every instance, which carries no class.
func localTrigger(et event.EventType) bool {
	if et == event.EventNone {
		return false
	}
	c := event.ClassOf(et)
	return c == event.ClassLocal || c == event.ClassUnset
}

// HandleEvent routes an external event through all active regions.
// Returns true if some region took a transition on it, asked for one or parked it.
// The machine-wide mask rejects unmatched types before any graph walk.
func (m *Machine[T]) HandleEvent(ctx T, ev event.GameEvent) bool {
	if !m.active.has(ev.Type) {
		return false
	}

	// Reusable deterministic snapshot; excludes regions spawned by this event
	m.eventOrder = append(m.eventOrder[:0], m.regionOrder...)

	handled := false
	for _, name := range m.eventOrder {
		region, ok := m.regions[name]
		if !ok || region.Paused {
			continue // terminated during this event's handling, or suspended
		}
		if m.handleEventInRegion(ctx, region, ev) {
			handled = true
		}
	}

	return handled
}

// handleEventInRegion processes event in a single region: a machine that follows
// judges only a local event, and that only where it asks. A region with a
// transition in flight, proposed or asked, parks an event its target reacts to, so
// a lead-long wait loses nothing the state about to be entered would have seen.
func (m *Machine[T]) handleEventInRegion(ctx T, region *RegionState, ev event.GameEvent) bool {
	if region.ActiveStateID == StateNone {
		return false
	}
	if m.following && !(m.asking && m.Ask != nil && localTrigger(ev.Type)) {
		return false
	}
	if region.proposed || region.asked {
		if !m.reactsAlong(region.target, ev.Type) || len(region.parked) >= parkedEventsMax {
			return false
		}
		ev.Payload = event.ClonePayload(ev.Payload)
		region.parked = append(region.parked, ev)
		return true
	}
	if !region.triggers.has(ev.Type) {
		return false
	}

	// Bubble up: Leaf -> Parent -> Root
	currID := region.ActiveStateID
	for currID != StateNone {
		node := m.nodes[currID]
		for i := range node.Transitions {
			trans := &node.Transitions[i]
			if trans.Event == ev.Type && (trans.Guard == nil || trans.Guard(ctx, region, ev.Payload)) {
				if m.following {
					m.ask(region, currID, i, ev)
				} else {
					m.take(ctx, region, currID, i, ev.Type, ev.Payload)
				}
				return true
			}
		}
		currID = node.ParentID
	}
	return false
}

// ask hands the authority a transition a local event triggered here and whose
// guard passed here, where the event is. The region then waits as a proposing one
// does, parking what the state asked for reacts to; an internal one parks nothing.
func (m *Machine[T]) ask(region *RegionState, owner StateID, index int, ev event.GameEvent) {
	trans := &m.nodes[owner].Transitions[index]
	if !trans.Internal {
		_, end := m.fold(trans)
		region.asked, region.waited = true, 0
		m.await(region, end)
	}
	m.Ask(region.Name, owner, index, ev.Type, payloadVars(ev.Payload, trans.CaptureVars))
}

// Grant proposes a transition another instance asked for (ask): one a local event
// triggers, of a state its running region stands in with no transition in flight,
// setting only variables it captures. The asker judged its guard; anything else is
// refused and changes nothing, so the region still moves by this machine alone,
// and only one that proposes grants: what it takes must cross to the asker.
func (m *Machine[T]) Grant(ctx T, p *event.FSMTransitionRequestPayload) error {
	region, ok := m.regions[p.Region]
	switch {
	case !m.proposing || m.Propose == nil:
		return fmt.Errorf("a machine that proposes nothing grants nothing")
	case !ok || region.Paused || region.ActiveStateID == StateNone:
		return fmt.Errorf("region %q is not running", p.Region)
	case region.proposed:
		return fmt.Errorf("region %q has a transition in flight", p.Region)
	}
	owner := StateID(p.Owner)
	node, ok := m.nodes[owner]
	if !ok || !slices.Contains(region.ActivePath, owner) || p.Index < 0 || p.Index >= len(node.Transitions) {
		return fmt.Errorf("region %q in %s has no transition %d of state %d", p.Region, m.StateName(region.ActiveStateID), p.Index, p.Owner)
	}
	trans := &node.Transitions[p.Index]
	if trans.Event != p.Trigger || !localTrigger(trans.Event) {
		return fmt.Errorf("transition %d of %s is not one %s triggers as a local event", p.Index, node.Name, event.GetEventName(p.Trigger))
	}
	if len(p.Vars) > len(trans.CaptureVars) {
		return fmt.Errorf("transition %d of %s captures %d variable(s), not %d", p.Index, node.Name, len(trans.CaptureVars), len(p.Vars))
	}
	for _, v := range p.Vars {
		captured := false
		for _, name := range trans.CaptureVars {
			captured = captured || name == v.Name
		}
		if !captured {
			return fmt.Errorf("transition %d of %s captures no variable %q", p.Index, node.Name, v.Name)
		}
	}
	m.takeWith(ctx, region, owner, p.Index, p.Trigger, p.Vars)
	return nil
}

// payloadVars reads the payload fields a transition captures into variables, by
// toml tag then Go field name, in name order so the same capture encodes alike.
func payloadVars(payload any, captureVars map[string]string) []event.FSMVar {
	if payload == nil || len(captureVars) == 0 {
		return nil
	}
	v := StructValue(payload)
	if !v.IsValid() {
		return nil
	}
	vars := make([]event.FSMVar, 0, len(captureVars))
	for key, varName := range captureVars {
		if value, ok := captured(v, key); ok {
			vars = append(vars, event.FSMVar{Name: varName, Value: value})
		}
	}
	slices.SortFunc(vars, func(a, b event.FSMVar) int { return strings.Compare(a.Name, b.Name) })
	return vars
}

// captured is the value capture_vars takes from payload v's field key: a number,
// or a bool as 1 or 0
func captured(v reflect.Value, key string) (int64, bool) {
	field := FieldByTag(v, key)
	switch field.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return field.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int64(field.Uint()), true
	case reflect.Float32, reflect.Float64:
		return int64(field.Float()), true
	case reflect.Bool:
		if field.Bool() {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// transitionRegion performs state change within a specific region
// Order: notify → exit (leaf→LCA) → delayed cleanup → commit → transition
// actions → enter (LCA→leaf)
func (m *Machine[T]) transitionRegion(ctx T, region *RegionState, targetID StateID,
	trigger event.EventType, transActions []Action[T]) {

	if region.ActiveStateID == targetID {
		// Self-transition degrades to internal — actions only
		if m.OnTransition != nil {
			m.OnTransition(region.Name, targetID, targetID, trigger, true)
		}
		m.executeActions(ctx, region, targetID, transActions)
		m.ended(ctx, region, len(region.ActivePath)-1)
		return
	}

	targetNode, ok := m.nodes[targetID]
	if !ok {
		panic(fmt.Sprintf("FSM: Attempted transition to unknown state ID %d in region '%s'", targetID, region.Name))
	}

	// Observed before the exit phase so the record precedes what its actions emit
	if m.OnTransition != nil {
		m.OnTransition(region.Name, region.ActiveStateID, targetID, trigger, false)
	}

	// Find LCA
	lcaIndex := -1
	currentPath := region.ActivePath
	targetPath := targetNode.Path

	minLen := min(len(currentPath), len(targetPath))
	for i := range minLen {
		if currentPath[i] == targetPath[i] {
			lcaIndex = i
		} else {
			break
		}
	}

	// Exit Phase: walk UP from current leaf to LCA (exclusive)
	m.exitRegion(ctx, region, len(currentPath)-1, lcaIndex)
	if m.ended(ctx, region, lcaIndex) {
		return
	}

	// Clear only delayed actions owned by exited states
	// Must run before commit: currentPath aliases region.ActivePath's backing array
	if len(m.delayedActions[region.Name]) > 0 {
		exited := currentPath[lcaIndex+1:]
		remaining := m.delayedActions[region.Name][:0]
		for _, da := range m.delayedActions[region.Name] {
			owned := false
			for _, id := range exited {
				if da.Owner == id {
					owned = true
					break
				}
			}
			if !owned {
				remaining = append(remaining, da)
			}
		}
		m.delayedActions[region.Name] = remaining
	}

	// Commit the target before the transition and enter actions run
	region.ActiveStateID = targetID
	if cap(region.ActivePath) >= len(targetPath) {
		region.ActivePath = region.ActivePath[:len(targetPath)]
		copy(region.ActivePath, targetPath)
	} else {
		region.ActivePath = make([]StateID, len(targetPath))
		copy(region.ActivePath, targetPath)
	}
	region.TimeInState = 0
	m.refreshRegionMask(region)
	m.refreshActive()

	// Transition actions between exit and enter; delayed owner = target leaf
	m.executeActions(ctx, region, targetID, transActions)
	if m.ended(ctx, region, lcaIndex) {
		return
	}

	// Enter Phase: walk DOWN from LCA (exclusive) to target leaf
	for i := lcaIndex + 1; i < len(targetPath); i++ {
		nodeID := targetPath[i]
		if node, exists := m.nodes[nodeID]; exists {
			m.executeActions(ctx, region, nodeID, node.OnEnter)
		}
		if m.ended(ctx, region, i) {
			return
		}
	}
}

// Reset returns FSM to initial state for all regions
func (m *Machine[T]) Reset(ctx T) error {
	// Exit all regions; one an on_exit terminates leaves the order, so walk a copy
	for _, name := range slices.Clone(m.regionOrder) {
		region, ok := m.regions[name]
		if !ok || region.ActiveStateID == StateNone {
			continue
		}
		m.exitRegion(ctx, region, len(region.ActivePath)-1, -1)
	}

	// Clear regions and variables
	m.regions = make(map[string]*RegionState)
	m.regionOrder = m.regionOrder[:0]
	m.variables = make(map[string]int64)
	m.delayedActions = make(map[string][]DelayedAction[T])
	m.active.clear()

	// Clear telemetry cache
	m.lastTelemetryRegion = ""
	m.lastTelemetryStateID = StateNone
	m.lastTelemetryTime = 0

	// Re-initialize using loaded config
	return m.Init(ctx)
}

// GetActiveRegionTelemetry returns telemetry data for display purposes
// Skips background regions; caches last foreground state for transition periods
// Returns state name, state ID, and time spent in current state
func (m *Machine[T]) GetActiveRegionTelemetry() (stateName string, stateID StateID, timeInState time.Duration) {
	var activeRegion *RegionState

	// Find first unpaused foreground region
	for _, name := range m.regionOrder {
		region, ok := m.regions[name]
		if !ok || region.Paused {
			continue
		}
		if cfg := m.regionConfigs[name]; cfg != nil && cfg.Background {
			continue
		}
		activeRegion = region
		break
	}

	// Update cache if foreground region found
	if activeRegion != nil {
		m.lastTelemetryRegion = activeRegion.Name
		m.lastTelemetryStateID = activeRegion.ActiveStateID
		m.lastTelemetryTime = activeRegion.TimeInState

		if node, ok := m.nodes[activeRegion.ActiveStateID]; ok {
			return node.Name, activeRegion.ActiveStateID, activeRegion.TimeInState
		}
		return "", activeRegion.ActiveStateID, activeRegion.TimeInState
	}

	// No foreground region: return cached values
	if m.lastTelemetryStateID != StateNone {
		if node, ok := m.nodes[m.lastTelemetryStateID]; ok {
			return node.Name, m.lastTelemetryStateID, m.lastTelemetryTime
		}
	}

	return "", StateNone, 0
}

// === Variable Methods ===

// GetVar returns the value of a variable (0 if not set)
func (m *Machine[T]) GetVar(name string) int64 {
	return m.variables[name]
}

// SetVar sets a variable value
func (m *Machine[T]) SetVar(name string, value int64) {
	m.variables[name] = value
}

// IncrementVar adds delta to a variable and returns the new value
func (m *Machine[T]) IncrementVar(name string, delta int64) int64 {
	m.variables[name] += delta
	return m.variables[name]
}

// === Trigger Masks and Observation ===

// refreshRegionMask recomputes the union of trigger sets along the active path,
// and along the path of the state a waiting region is to enter, which it parks for.
func (m *Machine[T]) refreshRegionMask(r *RegionState) {
	r.triggers.clear()
	m.orPath(&r.triggers, r.ActivePath)
	if target, ok := m.nodes[r.target]; ok && (r.proposed || r.asked) {
		m.orPath(&r.triggers, target.Path)
	}
}

// orPath adds the trigger sets of the states along path to mask.
func (m *Machine[T]) orPath(mask *triggerMask, path []StateID) {
	for _, id := range path {
		if n, ok := m.nodes[id]; ok {
			mask.or(&n.triggers)
		}
	}
}

// refreshActive recomputes the machine-wide trigger set from unpaused regions.
// Called after every change to region composition, pause state or active path.
func (m *Machine[T]) refreshActive() {
	m.active.clear()
	for _, r := range m.regions {
		if !r.Paused {
			m.active.or(&r.triggers)
		}
	}
}

// notifyRegion reports a region lifecycle event to the observer.
func (m *Machine[T]) notifyRegion(op, region string, state StateID) {
	if m.OnRegion != nil {
		m.OnRegion(op, region, state)
	}
}

// === System Configuration ===

// GetSystemsConfig returns the loaded systems configuration
func (m *Machine[T]) GetSystemsConfig() *SystemsConfig {
	return m.systemsConfig
}

// GetRegionConfig returns the configuration for a region
func (m *Machine[T]) GetRegionConfig(regionName string) *RegionConfig {
	return m.regionConfigs[regionName]
}

// runningConfigs yields the configs of the regions that run: neither paused nor
// marked to end once the action list running over them ends
func (m *Machine[T]) runningConfigs(yield func(*RegionConfig) bool) {
	for _, name := range m.regionOrder {
		r := m.regions[name]
		if cfg := m.regionConfigs[name]; cfg != nil && !r.Paused && !r.terminated && !yield(cfg) {
			return
		}
	}
}

// SystemWanted reports whether the running regions want name on: the union of
// their only_systems lists, or the [systems] baseline when none has one, plus
// their enabled_systems, less their disabled_systems
func (m *Machine[T]) SystemWanted(name string) bool {
	narrowed, on := false, false
	for cfg := range m.runningConfigs {
		if cfg.OnlySystems != nil {
			narrowed = true
			on = on || slices.Contains(cfg.OnlySystems, name)
		}
	}
	if !narrowed {
		on = m.systemsConfig.Enabled(name)
	}
	for cfg := range m.runningConfigs {
		if slices.Contains(cfg.DisabledSystems, name) {
			return false
		}
		on = on || slices.Contains(cfg.EnabledSystems, name)
	}
	return on
}

// SystemDecided reports whether a running region decides name: one with
// only_systems decides every system, any other those its lists name
func (m *Machine[T]) SystemDecided(name string) bool {
	for cfg := range m.runningConfigs {
		if cfg.OnlySystems != nil || slices.Contains(cfg.EnabledSystems, name) || slices.Contains(cfg.DisabledSystems, name) {
			return true
		}
	}
	return false
}

// === Region Lifecycle Methods ===

// SpawnRegion creates a new parallel region
func (m *Machine[T]) SpawnRegion(ctx T, regionName string, initialID StateID) error {
	if _, exists := m.regions[regionName]; exists {
		return fmt.Errorf("region '%s' already exists", regionName)
	}
	return m.initRegion(ctx, regionName, initialID, "spawn")
}

// TerminateRegion exits a region, leaf to Root, and removes it. Issued while one of
// the region's action lists runs, it marks the region: the rest of that list runs,
// then the phase stops and exits the states the region entered (ended), so none
// exits twice or enters after its exit.
func (m *Machine[T]) TerminateRegion(ctx T, regionName string) error {
	region, ok := m.regions[regionName]
	if !ok {
		return fmt.Errorf("region '%s' not found", regionName)
	}
	if region.terminated {
		return nil
	}

	m.notifyRegion("terminate", regionName, region.ActiveStateID)
	region.terminated = true
	if !region.busy {
		m.ended(ctx, region, len(region.ActivePath)-1)
	}
	return nil
}

// ended ends a region marked terminated: it runs on_exit from the active path's
// index top up to Root, removes the region and reports whether it did.
func (m *Machine[T]) ended(ctx T, region *RegionState, top int) bool {
	if !region.terminated {
		return false
	}
	m.exitRegion(ctx, region, top, -1)
	m.removeRegion(region.Name)
	return true
}

// exitRegion runs on_exit from the path index top up to the one above floor.
func (m *Machine[T]) exitRegion(ctx T, region *RegionState, top, floor int) {
	for i := top; i > floor; i-- {
		nodeID := region.ActivePath[i]
		if node, ok := m.nodes[nodeID]; ok {
			m.executeActions(ctx, region, nodeID, node.OnExit)
		}
	}
}

// removeRegion forgets an exited region and its delayed actions.
func (m *Machine[T]) removeRegion(regionName string) {
	delete(m.regions, regionName)
	delete(m.delayedActions, regionName)
	for i, n := range m.regionOrder {
		if n == regionName {
			m.regionOrder = append(m.regionOrder[:i], m.regionOrder[i+1:]...)
			break
		}
	}
	m.refreshActive()
}

// PauseRegion suspends a region's evaluation; one already paused is not reported.
func (m *Machine[T]) PauseRegion(regionName string) {
	if region, ok := m.regions[regionName]; ok {
		changed := !region.Paused
		region.Paused = true
		m.refreshActive()
		if changed {
			m.notifyRegion("pause", regionName, region.ActiveStateID)
		}
	}
}

// ResumeRegion resumes a region's evaluation; one not paused is not reported.
func (m *Machine[T]) ResumeRegion(regionName string) {
	if region, ok := m.regions[regionName]; ok {
		changed := region.Paused
		region.Paused = false
		m.refreshActive()
		if changed {
			m.notifyRegion("resume", regionName, region.ActiveStateID)
		}
	}
}

// HasRegion checks if a region exists
func (m *Machine[T]) HasRegion(regionName string) bool {
	_, ok := m.regions[regionName]
	return ok
}

// GetRegionState returns current state name for a region
func (m *Machine[T]) GetRegionState(regionName string) string {
	if region, ok := m.regions[regionName]; ok {
		if node, ok := m.nodes[region.ActiveStateID]; ok {
			return node.Name
		}
	}
	return ""
}

// ActiveRegions returns the names of currently active regions in deterministic order
// Allocates; intended for init and teardown paths, not per-tick use
func (m *Machine[T]) ActiveRegions() []string {
	names := make([]string, len(m.regionOrder))
	copy(names, m.regionOrder)
	return names
}

// RegionTimeInState returns time spent in current state for a region
func (m *Machine[T]) RegionTimeInState(regionName string) time.Duration {
	if region, ok := m.regions[regionName]; ok {
		return region.TimeInState
	}
	return 0
}

// RegionStateID returns the active StateID for a named region
// Returns StateNone if region doesn't exist
func (m *Machine[T]) RegionStateID(regionName string) StateID {
	if region, ok := m.regions[regionName]; ok {
		return region.ActiveStateID
	}
	return StateNone
}
