package fsm

import (
	"fmt"
	"time"

	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm/dialect"
)

// StateID is a unique identifier for a node
type StateID int

const (
	StateNone StateID = 0
	StateRoot StateID = 1
)

// RegionState holds runtime state for a single parallel region
type RegionState struct {
	Name          string
	ActiveStateID StateID
	TimeInState   time.Duration
	ActivePath    []StateID
	Paused        bool

	triggers triggerMask // union over ActivePath; rebuilt on every commit
	// busy marks an action list of the region running; terminated, a TerminateRegion
	// issued meanwhile; proposed, a transition handed to Propose and not yet applied;
	// asked, one handed to Ask and not yet landed; ticking, an internal Tick one,
	// which holds the region's Tick transitions and no event
	busy, terminated, proposed, asked, ticking bool
	// target is the proposed or asked transition's state, and parked the events that
	// reached the region meanwhile and that state's path reacts to, each with a copy
	// of its payload, replayed there once a transition lands; waited counts the
	// updates an ask has stood
	target StateID
	parked []event.GameEvent
	waited int
}

// Machine is the generic Hierarchical Finite State Machine runtime with parallel region support
// T is the context type passed to actions and guards (e.g., *engine.World)
type Machine[T any] struct {
	// Graph Data (Immutable after load)
	nodes map[StateID]*Node[T]

	// Region Configuration (from config)
	regionInitials map[string]StateID       // Region name -> initial state ID
	regionConfigs  map[string]*RegionConfig // Region name -> config (for system toggles)

	// Runtime State (per-region)
	regions map[string]*RegionState

	// Deterministic iteration order, mirrors regions map
	regionOrder []string
	// Reusable snapshots; separate buffers so a nested dispatch cannot alias
	updateOrder []string
	eventOrder  []string

	// FSM Variables (runtime state)
	variables map[string]int64

	// Delayed Actions Queue (per-region)
	delayedActions map[string][]DelayedAction[T]

	// Telemetry cache (preserves last foreground state during transitions)
	lastTelemetryRegion  string
	lastTelemetryStateID StateID
	lastTelemetryTime    time.Duration

	// System Configuration
	systemsConfig *SystemsConfig

	// The vocabulary a load resolves names against
	guardReg        map[string]guardEntry[T]
	actionReg       map[string]actionEntry[T]
	compiledActions map[uint32]Action[T]
	nextActionID    uint32

	// State metadata (populated by loader)
	StateDurations map[StateID]time.Duration // Max duration per state (0 = instant/event-driven)
	StateIndices   map[StateID]int           // Deterministic index for color mapping
	StateCount     int                       // Total non-Root states for normalization

	// active is the union of unpaused regions' trigger sets; HandleEvent
	// rejects an unmatched event with one probe and no graph walk
	active triggerMask

	// reacts is the union of every node's trigger set, active or not
	reacts triggerMask

	// OnTransition observes every transition; an internal one, or one to the
	// current state, reports internal=true with from == to. Fires before any of its
	// actions, so its record precedes theirs. trigger is EventNone for tick
	// transitions. nil disables.
	OnTransition func(region string, from, to StateID, trigger event.EventType, internal bool)

	// OnRegion observes region lifecycle: init, spawn, terminate, pause,
	// resume. nil disables.
	OnRegion func(op, region string, state StateID)

	// Propose takes a transition whose guard passed while the machine proposes
	// instead of taking it: the authority of a session crosses it, and Apply takes
	// it at the tick every instance agreed on.
	Propose func(region string, owner StateID, index int, trigger event.EventType, vars []event.FSMVar, then []event.FSMHop)

	// Ask takes a transition a local event triggered on a machine that follows and
	// asks: its guard passed here, where the event is, and the authority is asked to
	// take it (Grant). AskUpdates is how many updates a region waits on one before
	// it judges events again, zero for as long as it takes.
	Ask        func(region string, owner StateID, index int, trigger event.EventType, vars []event.FSMVar)
	AskUpdates int

	// following keeps the machine from evaluating any transition: it moves by
	// Apply alone, on what the authority committed (D-20); proposing hands each
	// transition it evaluates to Propose; asking, beside following, judges the
	// transitions a local event triggers and hands each to Ask.
	following, proposing, asking bool
}

// Node represents a state in the hierarchy
type Node[T any] struct {
	ID       StateID
	Name     string
	ParentID StateID

	// Optimization: Pre-calculated path from Root to this node
	// Used for zero-allocation LCA (Lowest Common Ancestor) lookup
	Path []StateID

	// Lifecycle Actions
	OnEnter  []Action[T]
	OnUpdate []Action[T]
	OnExit   []Action[T]

	// Transitions sorted by evaluation priority
	Transitions []Transition[T]

	triggers triggerMask // event types this node's transitions react to
}

// Transition defines a link between states
type Transition[T any] struct {
	TargetID    StateID
	Event       event.EventType   // 0 = Tick (auto-transition)
	Guard       GuardFunc[T]      // nil = Always true
	CaptureVars map[string]string // Payload field → FSM variable name
	Actions     []Action[T]       // Executed between exit and enter phases
	Internal    bool
}

// Action represents a side-effect
type Action[T any] struct {
	ID            uint32 // Deterministic compiled-config identity; zero only for programmatic actions
	Func          ActionFunc[T]
	Args          any          // Pre-compiled struct/payload
	Guard         GuardFunc[T] // Conditional execution (nil = always)
	DelayMs       int          // Delay before execution (0 = immediate)
	Reconcile     bool         // Replay when an imported position crosses this lifecycle boundary
	ReconcileVars []string     // Payload variables whose changed value also crosses the boundary
}

type DelayedAction[T any] struct {
	Remaining time.Duration // Countdown decremented by dt while its region is unpaused
	Owner     StateID       // Cleared when owner state exits
	Action    Action[T]     // Carries the compiled ID used by capture restore
}

// GuardFunc returns true if the transition should occur
// payload is the event payload (nil for Tick transitions and action guards)
type GuardFunc[T any] func(ctx T, region *RegionState, payload any) bool

// ActionFunc executes a side effect
type ActionFunc[T any] func(ctx T, args any)

// StateResolver maps a state name to its ID during load
// Valid only for the duration of the compile call
type StateResolver func(name string) (StateID, bool)

// guardEntry is a registered guard: its args for -schema, and build, which
// decodes its guard_args and makes the guard once at load for its trigger
type guardEntry[T any] struct {
	args  []dialect.Field
	build func(args map[string]any, t Trigger) (GuardFunc[T], error)
}

// Trigger is what a guard or a capture reads a payload field of at load: its
// transition's event and that event's zero payload, nil where none reaches it, as
// on Tick and for an action guard, whose Event is ""
type Trigger struct {
	Event   string
	Payload any
}

// Reads refuses a payload field that read finds no value of in what t carries;
// kind names what read takes
func (t Trigger) Reads[V any](field, kind string, read func(payload any, field string) (V, bool)) error {
	if _, ok := read(t.Payload, field); ok {
		return nil
	}
	switch {
	case t.Payload != nil:
		return fmt.Errorf("event '%s' carries no %s field '%s'", t.Event, kind, field)
	case t.Event == "":
		return fmt.Errorf("field '%s': an action guard sees no payload", field)
	}
	return fmt.Errorf("field '%s': %s carries no payload", field, t.Event)
}

// actionEntry is a registered action: the keys of its table it reads and its
// payload's fields for -schema, compile, which makes its Args once at load, and
// run; refuse, when set, is why a load naming it fails
type actionEntry[T any] struct {
	keys    []string
	args    []dialect.Field
	compile func(cfg ActionConfig, resolve StateResolver) (any, error)
	run     ActionFunc[T]
	refuse  string
}

// triggerMask is the set of event types a node, region, or machine reacts to.
// EventNone is never recorded: tick transitions are evaluated by Update, not
// by HandleEvent, so bit 0 stays clear and rejects the sentinel for free.
type triggerMask [(event.EventTypeCount + 63) / 64]uint64

func (t *triggerMask) set(e event.EventType) {
	if e > 0 && int(e) < event.EventTypeCount {
		t[e>>6] |= 1 << uint(e&63)
	}
}

func (t *triggerMask) or(o *triggerMask) {
	for i := range t {
		t[i] |= o[i]
	}
}

func (t *triggerMask) clear() {
	for i := range t {
		t[i] = 0
	}
}

// has reports whether e can match a transition in this set.
func (t *triggerMask) has(e event.EventType) bool {
	if e <= 0 || int(e) >= event.EventTypeCount {
		return false
	}
	return t[e>>6]&(1<<uint(e&63)) != 0
}

// RegionTelemetry is a per-region runtime snapshot for status publication.
// Active is false when the region is not currently instantiated.
type RegionTelemetry struct {
	State       string
	StateID     StateID
	TimeInState time.Duration
	MaxDuration time.Duration
	Index       int
	Paused      bool
	Active      bool
}
