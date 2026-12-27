package engine

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/prof"
	"github.com/lixenwraith/vif/internal/status"
	"github.com/lixenwraith/vif/internal/vlog"
)

// Scheduler manages game logic on a fixed tick
// Provides infrastructure for phase transitions and state ownership
// Handles pause-aware scheduling without busy-wait
type Scheduler struct {
	world *World

	ctl *TimeControl // sole time surface; pause is read from the clock it schedules

	// Tick configuration
	tickInterval     time.Duration
	stepping         bool      // scheduler-goroutine only; opens the pause gate for one tick
	gameStartTime    time.Time // Game session start for elapsed calculation
	nextTickDeadline time.Time // Next tick deadline for drift correction
	standing         bool      // the deadline waits a pace step out, from tick stoodAt
	stoodAt          uint64

	// Control channels
	stopChan  chan struct{}
	stopOnce  sync.Once
	wg        sync.WaitGroup
	running   atomic.Bool
	resetChan <-chan struct{}

	// Frame synchronization channels
	frameReady <-chan struct{} // Receive signal that frame is ready
	updateDone chan<- struct{} // Send signal that update is complete

	// Event routing
	eventRouter *event.Router

	// tap observes every event before dispatch: a driven bot's or a harness's, set before Start
	tap func(event.GameEvent)

	// digest reads the world a journal's digest carries, under the world lock
	digest func() event.JournalDigest

	// handlerTimers attributes dispatch time to each handler; bound by Prepare
	handlerTimers map[event.Handler]*prof.Timer

	// Finite GameState Machine
	fsm *fsm.Machine[*World]
	// fsmHeld keeps the machine out of a dispatch: a reset's unpause must reach the
	// systems before the next game's machine boots, and never the last game's machine
	fsmHeld bool

	// Event loop configuration
	eventLoopInterval   time.Duration
	eventLoopBackoffMax int

	// Cached metric pointers
	statTicks           *atomic.Int64
	statInputHorizon    *atomic.Int64
	statAPM             *atomic.Int64
	statMusicAPM        *atomic.Int64
	statEvBackoffs      *atomic.Int64
	statEvDispatches    *atomic.Int64
	statEvDead          *atomic.Int64
	statEntityCount     *atomic.Int64
	statEntityCreated   *atomic.Int64
	statEntityDestroyed *atomic.Int64
	statQueueLen        *atomic.Int64
	statQueueMax        *atomic.Int64
	statGameElapsedMs   *atomic.Int64
	statEvDropped       *atomic.Int64
	statTickSlips       *atomic.Int64
	statTicksDropped    *atomic.Int64
	statEvInvalid       *atomic.Int64
	statSettleExhausted *atomic.Int64
	statEvDispatchTypes *status.AtomicString
	statEvDeadTypes     *status.AtomicString
	statSettlePass      [settleSourceCount]*atomic.Int64

	// Scheduler-owned accumulators are mutated and published under the world lock;
	// slipPending is the ticks the loop dropped since the last tick took them.
	evBackoffs   int64
	tickSlips    int64
	ticksDropped int64
	slipPending  int64

	// paceTrim and paceStep are the guest pacing read off NetworkResource under the
	// tick's lock; whoever paces the ticks takes them with TakePace.
	paceTrim int32
	paceStep int64

	// waiting marks a tick asked for that a viewer's feed had not closed: none ran.
	waiting bool

	eventDispatch [event.EventTypeCount]int64
	eventDead     [event.EventTypeCount]int64
	eventTypeBuf  []byte
	eventDeadBuf  []byte

	// Log state: overflow edge detection
	lastEvDropped uint64

	// FSM telemetry: foreground summary plus one metric set per declared region
	statFSMName    *status.AtomicString
	statFSMElapsed *atomic.Int64
	statFSMMaxDur  *atomic.Int64
	statFSMIndex   *atomic.Int64
	statFSMTotal   *atomic.Int64
	regionStats    []regionStat
}

// regionStat caches the status pointers for one declared FSM region.
// Keys are "fsm.<region>.<field>", so status.splitKey gives each region a stat
// record and a card of its own, "fsm.<region>".
type regionStat struct {
	name    string
	state   *status.AtomicString
	index   *atomic.Int64
	elapsed *atomic.Int64
	maxDur  *atomic.Int64
	paused  *atomic.Bool
}

const (
	settleSourcePre = iota
	settleSourceTick
	settleSourceLoop
	settleSourceReset
	settleSourceInput
	settleSourceManual
	settleSourceCount
)

var settleSourceNames = [settleSourceCount]string{"pre", "tick", "loop", "reset", "input", "settle"}

// NewScheduler creates a scheduler on the given tick interval
// Receives frameReady sync (receive) channel and returns the game's updateDone (send)
func NewScheduler(
	world *World,
	ctl *TimeControl,
	tickInterval time.Duration,
	frameReady <-chan struct{},
) (*Scheduler, <-chan struct{}) {
	updateDone := make(chan struct{}, 1)
	resetChan := make(chan struct{}, 1)

	statusReg := world.Resources.Status

	s := &Scheduler{
		world:        world,
		ctl:          ctl,
		tickInterval: tickInterval,

		// SimEpoch, not the pacing clock: elapsed game time is tick * interval on
		// every instance, which is what makes time.game_elapsed_ms comparable.
		gameStartTime: SimEpoch,

		eventRouter: event.NewRouter(world.Resources.Event.Queue),

		frameReady: frameReady,
		updateDone: updateDone,
		resetChan:  resetChan,
		stopChan:   make(chan struct{}),

		fsm:                 fsm.NewMachine[*World](),
		eventLoopInterval:   parameter.EventLoopInterval,
		eventLoopBackoffMax: parameter.EventLoopBackoffMax,

		statTicks:           statusReg.Ints.Get("engine.ticks"),
		statInputHorizon:    statusReg.Ints.Get("engine.input_horizon"),
		statAPM:             statusReg.Ints.Get("engine.apm"),
		statMusicAPM:        statusReg.Ints.Get("engine.music_apm"),
		statEvBackoffs:      statusReg.Ints.Get("event.backoffs"),
		statEvDispatches:    statusReg.Ints.Get("event.dispatches"),
		statEvDead:          statusReg.Ints.Get("event.dead"),
		statEntityCount:     statusReg.Ints.Get("entity.count"),
		statEntityCreated:   statusReg.Ints.Get("entity.created_total"),
		statEntityDestroyed: statusReg.Ints.Get("entity.destroyed_total"),
		statQueueLen:        statusReg.Ints.Get("event.queue_len"),
		statQueueMax:        statusReg.Ints.Get("event.queue_max"),
		statGameElapsedMs:   statusReg.Ints.Get("time.game_elapsed_ms"),
		statEvDropped:       statusReg.Ints.Get("event.dropped"),
		statTickSlips:       statusReg.Ints.Get("engine.tick_slips"),
		statTicksDropped:    statusReg.Ints.Get("engine.ticks_dropped"),
		statEvInvalid:       statusReg.Ints.Get("event.invalid"),
		statSettleExhausted: statusReg.Ints.Get("event.settle_exhausted"),
		statEvDispatchTypes: statusReg.Strings.Get("event.dispatch_by_type"),
		statEvDeadTypes:     statusReg.Strings.Get("event.dead_by_type"),

		statFSMName:    statusReg.Strings.Get("fsm.state"),
		statFSMElapsed: statusReg.Ints.Get("fsm.elapsed"),
		statFSMMaxDur:  statusReg.Ints.Get("fsm.max_duration"),
		statFSMIndex:   statusReg.Ints.Get("fsm.state_index"),
		statFSMTotal:   statusReg.Ints.Get("fsm.state_count"),
	}
	for i, name := range settleSourceNames {
		s.statSettlePass[i] = statusReg.Ints.Get("event.settle_" + name)
	}
	s.resetTelemetry()

	// The FSM is scheduler-owned, so region control arrives as an event rather
	// than as an API pair reaching through App, and a system reads its variables
	// through the world's resource
	s.eventRouter.Register(s)
	world.Resources.Scenario.Bind(s.fsm.GetVar)
	world.resetAsked, world.finish = resetChan, s.finishReset

	return s, updateDone
}

// EventTypes returns the event types the scheduler handles directly
func (s *Scheduler) EventTypes() []event.EventType {
	return []event.EventType{event.EventFSMRegionRequest, event.EventFSMTransition, event.EventFSMTransitionRequest}
}

// HandleEvent applies a region operation, a transition the authority committed, or
// on the authority one a player's instance asked for, to the scheduler-owned FSM.
// Runs inside dispatchOnePass with the world lock held; anything it emits settles
// on a later pass.
func (s *Scheduler) HandleEvent(ev event.GameEvent) {
	switch t := ev.Payload.(type) {
	case *event.FSMTransitionPayload:
		if err := s.fsm.Apply(s.world, t); err != nil {
			s.world.Log().Warn("fsm", "msg", "committed transition refused",
				"region", t.Region, "owner", t.Owner, "index", t.Index, "error", err.Error())
		}
		return
	case *event.FSMTransitionRequestPayload:
		s.grantTransition(t)
		return
	}
	p, ok := ev.Payload.(*event.FSMRegionPayload)
	if !ok {
		s.report("region: missing payload")
		return
	}
	if err := s.applyRegionOp(p); err != nil {
		s.world.Log().Error("fsm", "msg", "region request failed",
			"op", p.Op, "region", p.Region, "state", p.State, "error", err.Error())
		s.report("region: " + err.Error())
		return
	}
	s.world.Log().Info("fsm", "msg", "region requested", "op", p.Op, "region", p.Region, "state", p.State)
}

// applyRegionOp dispatches one primitive region operation
func (s *Scheduler) applyRegionOp(p *event.FSMRegionPayload) error {
	if p.Op == event.RegionList {
		return s.reportRegions()
	}
	if p.Region == "" {
		return fmt.Errorf("%s requires a region name", p.Op)
	}
	if s.fsm.GetRegionConfig(p.Region) == nil {
		return fmt.Errorf("undeclared region %q", p.Region)
	}

	switch p.Op {
	case event.RegionSpawn:
		id, ok := s.fsm.GetStateID(p.State)
		if !ok {
			return fmt.Errorf("unknown state %q", p.State)
		}
		if err := s.fsm.SpawnRegion(s.world, p.Region, id); err != nil {
			return err
		}
	case event.RegionPause:
		if !s.fsm.HasRegion(p.Region) {
			return fmt.Errorf("region %q is not active", p.Region)
		}
		s.fsm.PauseRegion(p.Region)
	case event.RegionResume:
		if !s.fsm.HasRegion(p.Region) {
			return fmt.Errorf("region %q is not active", p.Region)
		}
		s.fsm.ResumeRegion(p.Region)
	case event.RegionTerminate:
		if err := s.fsm.TerminateRegion(s.world, p.Region); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown op %q", p.Op)
	}

	// Every op changes the active set, so every op reconciles
	return s.applySystemConfig()
}

// steerFSM sets who moves the shared machine at this tick (D-20): in a live
// session the authority proposes each transition as a crossing and applies it
// with everyone else at the committed tick, and a guest follows; alone, the
// machine takes its transitions in place.
func (s *Scheduler) steerFSM() {
	s.fsm.Steer(s.world.FollowsTransitions(), s.world.ProposesTransitions(), s.world.AsksTransitions())
}

// askTransition crosses a guest's ask for a transition a local event of its own
// triggered, as its player's input crosses: the event stays here, and the
// authority alone decides whether the machine moves (grantTransition).
func (s *Scheduler) askTransition(region string, owner fsm.StateID, index int, trigger event.EventType, vars []event.FSMVar) {
	s.world.PushEventFull(event.EventFSMTransitionRequest, &event.FSMTransitionRequestPayload{
		Region: region, Owner: int(owner), Index: index, Trigger: trigger, Vars: vars,
	}, event.OriginSystem, core.DomainPlayer)
}

// grantTransition is the authority's answer to an ask: it takes the transition as
// its own crossing where Machine.Grant allows, and every other instance, a
// reproduction of the authority among them, reads the ask and does nothing.
func (s *Scheduler) grantTransition(p *event.FSMTransitionRequestPayload) {
	if !s.world.ProposesTransitions() {
		return
	}
	if err := s.fsm.Grant(s.world, p); err != nil {
		if s.world.Log().On("fsm", vlog.LevelDebug) {
			s.world.Log().Debug("fsm", "msg", "asked transition refused",
				"region", p.Region, "owner", p.Owner, "index", p.Index, "error", err.Error())
		}
	}
}

// proposeTransition crosses one transition of the authority's FSM, in the player
// domain: the decision is the authority's alone, as an input is its player's, and
// its outcome is every instance's. The origin is the machine's own, whatever
// event's dispatch the transition fell in: a network one would not cross again.
func (s *Scheduler) proposeTransition(region string, owner fsm.StateID, index int, trigger event.EventType, vars []event.FSMVar, then []event.FSMHop) {
	s.world.PushEventFull(event.EventFSMTransition, &event.FSMTransitionPayload{
		Region: region, Owner: int(owner), Index: index, Trigger: trigger, Vars: vars, Then: then,
	}, event.OriginSystem, core.DomainPlayer)
}

// report surfaces a scheduler-side message in the status bar
func (s *Scheduler) report(msg string) {
	s.world.PushLocal(event.EventMetaStatusMessageRequest, &event.MetaStatusMessagePayload{Message: msg})
}

// reportRegions publishes declared regions for :region list.
// An inactive region shows its declared initial state, which is what spawn expects;
// an active one shows its current state, suffixed '~' while paused.
func (s *Scheduler) reportRegions() error {
	var b strings.Builder
	for i, r := range s.fsm.DeclaredRegions() {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(r)

		t := s.fsm.RegionTelemetry(r)
		if !t.Active {
			if cfg := s.fsm.GetRegionConfig(r); cfg != nil && cfg.Initial != "" {
				b.WriteString("[" + cfg.Initial + "]")
			}
			continue
		}
		b.WriteString("(" + t.State + ")")
		if t.Paused {
			b.WriteByte('~')
		}
	}
	s.report("regions: " + b.String())
	return nil
}

// RegisterEventHandler adds an event handler to router, must be called before Start()
func (s *Scheduler) RegisterEventHandler(handler event.Handler) {
	if d, ok := s.world.systemDomain(handler); ok && d == SystemPlayer {
		handler = ownHandler{Handler: handler, queue: s.world.Resources.Event.Queue}
	}
	s.eventRouter.Register(handler)
}

// ownHandler runs a player-profile system's handler in its producer scope, so
// what it pushes is its participant's own, as in the system's Update (D-3)
type ownHandler struct {
	event.Handler
	queue *event.EventQueue
}

func (h ownHandler) HandleEvent(ev event.GameEvent) {
	was := h.queue.SetOwn(true)
	h.Handler.HandleEvent(ev)
	h.queue.SetOwn(was)
}

// Name keeps the system's name on its profiler timer
func (h ownHandler) Name() string {
	if n, ok := h.Handler.(interface{ Name() string }); ok {
		return n.Name()
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", h.Handler), "*")
}

// SetDispatchTap installs an observer called for every event before the FSM and
// system handlers see it, so a pooled payload is still the producer's. Its one slot
// belongs to a driven App's bot, or to a harness on an App no bot drives: set before
// Start, or any time on a driven App, never on a running scheduler.
func (s *Scheduler) SetDispatchTap(fn func(event.GameEvent)) { s.tap = fn }

// SetJournalDigest installs the world reading a journal carries every
// parameter.DigestIntervalTicks ticks; set before Start.
func (s *Scheduler) SetJournalDigest(fn func() event.JournalDigest) { s.digest = fn }

// ExportFSM reads the FSM runtime's position for a D-19 capture: each region's state
// and dwell, the variables guards read, and pending delayed actions; the graph
// travels with the build. Caller MUST hold updateMutex: the machine is tick-owned.
func (s *Scheduler) ExportFSM() fsm.MachineState { return s.fsm.Export() }

// LocalTriggers names the loaded machine's transitions a local event triggers.
func (s *Scheduler) LocalTriggers() []string { return s.fsm.LocalTriggers() }

// SchedulerCopy is the FSM position and the scheduler's own accumulators, for a
// replay copy restored where another stood.
type SchedulerCopy struct {
	fsm                                              fsm.MachineState
	evBackoffs, tickSlips, ticksDropped, slipPending int64
	eventDispatch, eventDead                         [event.EventTypeCount]int64
	lastEvDropped                                    uint64
}

// FSM is the FSM position the copy was read at, for a run taking on the copy's
// world while keeping its own scheduler's counters.
func (c SchedulerCopy) FSM() fsm.MachineState { return c.fsm }

// CopyOut reads the scheduler. Caller MUST hold updateMutex.
func (s *Scheduler) CopyOut() SchedulerCopy {
	return SchedulerCopy{fsm: s.fsm.Export(), evBackoffs: s.evBackoffs, tickSlips: s.tickSlips,
		ticksDropped: s.ticksDropped, slipPending: s.slipPending, eventDispatch: s.eventDispatch, eventDead: s.eventDead,
		lastEvDropped: s.lastEvDropped}
}

// CopyIn places the scheduler where a copy was read. Caller MUST hold updateMutex.
func (s *Scheduler) CopyIn(c SchedulerCopy) error {
	s.evBackoffs, s.tickSlips, s.ticksDropped, s.slipPending = c.evBackoffs, c.tickSlips, c.ticksDropped, c.slipPending
	s.eventDispatch, s.eventDead, s.lastEvDropped = c.eventDispatch, c.eventDead, c.lastEvDropped
	return s.ImportFSM(c.fsm, false)
}

// ImportFSM places the FSM runtime where a capture found it. A staging import
// resolves the graph without side effects; a live one also replays the marked,
// idempotent ClassLocal lifecycle actions for state boundaries the position crossed,
// never ordinary entry actions. Caller MUST hold updateMutex.
func (s *Scheduler) ImportFSM(state fsm.MachineState, reconcileLocal bool) error {
	var err error
	if reconcileLocal {
		var actions int
		actions, err = s.fsm.ImportReconciled(s.world, state)
		if err == nil && actions > 0 {
			if s.world.Log().On("fsm", vlog.LevelDebug) {
				s.world.Log().Debug("fsm", "msg", "import reconciled local lifecycle", "actions", actions)
			}
		}
	} else {
		err = s.fsm.Import(s.world, state)
	}
	if err != nil {
		return err
	}
	// An import changes the active set, so it reconciles like every other op that
	// does. The toggles a region declares are a per-instance effect of a Shared
	// position (D-20) and are re-derived from it; a participant that arrives at the
	// position by installing a world runs no region's entry actions.
	if err := s.applySystemConfig(); err != nil {
		return err
	}
	// Region telemetry is derived from the position that just changed, and it is
	// part of the compared shared surface. Republish it here rather than waiting
	// for the next tick, so an installed world reports where it stands.
	s.publishRegionStats()
	stateName, stateID, timeInState := s.fsm.GetActiveRegionTelemetry()
	s.statFSMName.StoreIfChanged(stateName)
	s.statFSMElapsed.Store(int64(timeInState))
	s.statFSMMaxDur.Store(int64(s.fsm.StateDurations[stateID]))
	s.statFSMIndex.Store(int64(s.fsm.StateIndices[stateID]))
	s.statFSMTotal.Store(int64(s.fsm.StateCount))
	return nil
}

// LoadScenario initializes the HFSM from a scenario's resolved document, or
// returns what its load refuses as the loader does
func (s *Scheduler) LoadScenario(doc map[string]any, registerComponents func(*fsm.Machine[*World])) error {
	registerComponents(s.fsm)
	if err := s.fsm.LoadScenarioFromMap(doc); err != nil {
		return err
	}
	return s.initLoadedScenario()
}

// initLoadedScenario is common post-load initialization
func (s *Scheduler) initLoadedScenario() error {
	// Before Init: the initial region entries must reach the observer
	s.bindFSMTelemetry()
	s.fsm.Propose = s.proposeTransition
	s.fsm.Ask, s.fsm.AskUpdates = s.askTransition, 2*parameter.NetworkApplyHorizonTicks
	s.publishInputHorizon()

	if err := s.fsm.Init(s.world); err != nil {
		return fmt.Errorf("failed to init FSM: %w", err)
	}
	return s.applySystemConfig()
}

// publishInputHorizon stores how many ticks after the one it was made at an input can
// still reach the machine: none solo, the barrier's lead and late commit once shared.
// Before each tick and machine entry, as the latch can change between them.
func (s *Scheduler) publishInputHorizon() {
	horizon := int64(0)
	if s.world.SessionBarrier() {
		horizon = parameter.NetworkApplyHorizonTicks
	}
	s.statInputHorizon.Store(horizon)
}

// applySystemConfig sets the systems to what the running regions want. A missing
// action is a wiring regression, not a runtime condition.
func (s *Scheduler) applySystemConfig() error {
	if !s.fsm.ExecuteAction(s.world, "ReconcileSystems", nil) {
		return fmt.Errorf("fsm: action ReconcileSystems is not registered")
	}
	return nil
}

// bindFSMTelemetry installs the transition taps and pre-registers one metric
// set per declared region, so no status key appears after the first tick.
func (s *Scheduler) bindFSMTelemetry() {
	reg := s.world.Resources.Status
	names := s.fsm.DeclaredRegions()
	s.regionStats = make([]regionStat, 0, len(names))
	for _, n := range names {
		k := "fsm." + n + "."
		s.regionStats = append(s.regionStats, regionStat{
			name:    n,
			state:   reg.Strings.Get(k + "state"),
			index:   reg.Ints.Get(k + "index"),
			elapsed: reg.Ints.Get(k + "elapsed"),
			maxDur:  reg.Ints.Get(k + "max_duration"),
			paused:  reg.Bools.Get(k + "paused"),
		})
	}

	// region is the first string field on every record, so vif-log's follow
	// key (f/F) walks one region's path
	s.fsm.OnTransition = func(region string, from, to fsm.StateID, trigger event.EventType, internal bool) {
		log := s.world.Log()
		if internal {
			if !log.On("fsm", vlog.LevelDebug) {
				return
			}
			log.Debug("fsm", "msg", "internal",
				"region", region,
				"state", s.fsm.StateName(from),
				"via", event.GetEventName(trigger))
			return
		}
		s.world.Resources.Status.TriggerFSM(region)
		if log.On("fsm", vlog.LevelDebug) {
			log.Debug("fsm", "msg", "transition",
				"region", region,
				"from", s.fsm.StateName(from),
				"to", s.fsm.StateName(to),
				"via", event.GetEventName(trigger),
				"index", s.fsm.StateIndices[to],
				"max_ms", s.fsm.StateDurations[to].Milliseconds())
		}
		// After the transition record, so the breakpoint reads as its consequence
		cause := region + " " + s.fsm.StateName(from) + " -> " + s.fsm.StateName(to)
		if bs := s.ctl.Trip(StepFSM, region, event.EventNone); bs != nil {
			s.breakHit(bs, cause)
		}
		if bp := s.ctl.Breaks().Named(BreakOnState, s.fsm.StateName(to)); bp != nil {
			s.breakpointHit(bp, cause)
		}
	}

	s.fsm.OnRegion = func(op, region string, state fsm.StateID) {
		if log := s.world.Log(); log.On("fsm", vlog.LevelInfo) {
			log.Info("fsm", "msg", "region",
				"region", region,
				"op", op,
				"state", s.fsm.StateName(state))
		}
		if op != "init" && op != "spawn" {
			return
		}
		breaks := s.ctl.Breaks()
		if bp := breaks.Named(BreakOnRegion, region); bp != nil {
			s.breakpointHit(bp, region+" "+op)
		}
		if bp := breaks.Named(BreakOnState, s.fsm.StateName(state)); bp != nil {
			s.breakpointHit(bp, region+" "+op+" in "+s.fsm.StateName(state))
		}
	}
}

// publishRegionStats mirrors every declared region into the status registry.
// Caller MUST hold updateMutex: reads live FSM state.
func (s *Scheduler) publishRegionStats() {
	for i := range s.regionStats {
		rs := &s.regionStats[i]
		t := s.fsm.RegionTelemetry(rs.name)
		if !t.Active {
			rs.state.StoreIfChanged("-")
			rs.index.Store(-1)
			rs.elapsed.Store(0)
			rs.maxDur.Store(0)
			rs.paused.Store(false)
			continue
		}
		rs.state.StoreIfChanged(t.State)
		rs.index.Store(int64(t.Index))
		rs.elapsed.Store(int64(t.TimeInState))
		rs.maxDur.Store(int64(t.MaxDuration))
		rs.paused.Store(t.Paused)
	}
}

// Start begins the scheduler loop
func (s *Scheduler) Start() {
	if s.running.CompareAndSwap(false, true) {
		s.Prepare()
		s.wg.Add(2) // 2 Goroutines
		// Use core.Go for safe execution with centralized crash handling
		core.Go(s.schedulerLoop)
		core.Go(s.eventLoop)
	}
}

// Running reports whether the scheduler goroutines are live. A liveness probe
// reads it to tell a stalled tick loop from one that has not started: only the
// first is a fault.
func (s *Scheduler) Running() bool { return s.running.Load() }

// Prepare closes the system and metric sets from a harness that drives ticks
// or settles events before the first RunTicks call. Idempotent.
func (s *Scheduler) Prepare() {
	if s.world.Resources.Status.Frozen() {
		return
	}
	s.bindHandlerTimers()
	s.world.Seal() // no system registration once the goroutines are live
	s.world.Resources.Status.Freeze()
}

// bindHandlerTimers gives every registered handler a profiler timer
func (s *Scheduler) bindHandlerTimers() {
	p := s.world.Resources.Prof
	s.handlerTimers = make(map[event.Handler]*prof.Timer)
	for t := range event.EventTypeCount {
		handlers, _ := s.eventRouter.GetHandlers(event.EventType(t))
		for _, h := range handlers {
			if _, ok := s.handlerTimers[h]; ok {
				continue
			}
			name := strings.TrimPrefix(fmt.Sprintf("%T", h), "*")
			if n, ok := h.(interface{ Name() string }); ok {
				name = n.Name()
			}
			s.handlerTimers[h] = p.Timer(prof.KindEvents, name)
		}
	}
}

// RunTicks advances the simulation by n ticks as fast as the caller's goroutine
// allows, on a manual clock with Start not running: a concurrent scheduler or event
// goroutine reintroduces the nondeterminism this exists to avoid. A reset requested
// during a tick is serviced before the next one, matching the scheduler loop.
func (s *Scheduler) RunTicks(n int) {
	s.Prepare()
	for range n {
		s.drainReset()
		s.stepTick()
	}
	s.drainReset()
}

// ResetPending reports a reset between its halves, from the settle that dispatched it
// until the new game stands. One a tick's settle dispatches ends that tick, as one
// between ticks does, so a run's first tick is 1 however its reset was asked for.
// Caller MUST hold updateMutex.
func (s *Scheduler) ResetPending() bool { return s.world.resetting }

// drainReset services a pending reset request without blocking
func (s *Scheduler) drainReset() {
	select {
	case <-s.resetChan:
		s.executeReset()
	default:
	}
}

// Settle dispatches queued events without advancing time. Use after injecting
// input so its effects land before the next tick. Must not be called from a
// path already holding the world lock.
func (s *Scheduler) Settle() {
	s.world.RunSafe(func() { s.settleLocked("settle") })
	s.resetUndriven()
}

// finishReset runs the second half of the reset a reader met where no scheduler goroutine
// will, or reports that another runs it. Caller MUST hold updateMutex.
func (s *Scheduler) finishReset() (ran bool) {
	if s.running.Load() {
		return false
	}
	select {
	case <-s.resetChan:
		s.resetLocked()
		return true
	default: // taken by whoever drives the ticks, who waits for the lock
		return false
	}
}

// resetUndriven starts the new game a settle asked for when no scheduler goroutine
// will. A running one starts it the moment the lock frees, before any later input,
// so a driven run, and the replay of any run, orders what follows a reset as it did.
func (s *Scheduler) resetUndriven() {
	if !s.running.Load() {
		s.drainReset()
	}
}

// SettleLocked is Settle for a caller already holding the world lock, which reads
// or writes a world that must have nothing pending around it.
func (s *Scheduler) SettleLocked() { s.settleLocked("settle") }

// settleLocked dispatches pending events and closes the settle group when it
// consumed any. Caller MUST hold the world lock.
func (s *Scheduler) settleLocked(src string) {
	if s.dispatchAndProcessEvents(src) > 0 {
		s.world.Resources.Event.Queue.NextBoundary()
	}
}

// Stop halts the scheduler loop
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() {
		if s.running.CompareAndSwap(true, false) {
			close(s.stopChan)
			s.wg.Wait()
		}
	})
}

// schedulerLoop runs the main scheduling loop with pause awareness.
// Deadlines live in game time; sleeps live in wall time, so every wait
// converts through the clock's current rate.
func (s *Scheduler) schedulerLoop() {
	defer s.wg.Done()
	defer s.drainReset() // a stop between a reset's halves leaves nobody waiting it out

	s.nextTickDeadline = s.ctl.Now().Add(s.tickInterval)

	timer := stoppedTimer()
	defer timer.Stop()
	frameTimer := stoppedTimer()
	defer frameTimer.Stop()

	wasPaused := false

	for {
		select {
		case <-s.stopChan:
			return

		case <-s.resetChan:
			// Execute reset regardless of current pause state to prevent channel clogging
			s.executeReset()
			continue

		default:
		}

		var sleepDuration time.Duration // wall clock

		if s.ctl.IsPaused() {
			if s.ctl.TakeStep() {
				s.stepTick()
				continue // drain the allowance without sleeping
			}
			wasPaused = true
			s.world.Resources.Prof.Hold()
			// Game time is frozen, so no game duration converts; poll on wall time
			sleepDuration = parameter.PausedPollInterval
		} else {
			if wasPaused {
				// Game time stood still or was stepped; re-anchor so the first
				// live tick is not owed a burst
				s.nextTickDeadline = s.ctl.Now().Add(s.tickInterval)
				wasPaused = false
			}
			gameNow := s.ctl.Now()
			if s.standing && s.world.Resources.Game.State.GetGameTicks() != s.stoodAt {
				// A correction put the clock on the authority's: nothing is left to wait out
				s.nextTickDeadline, s.standing = gameNow, false
			}
			deadline := s.nextTickDeadline

			if !gameNow.Before(deadline) {
				waited, ok := s.awaitFrame(frameTimer)
				if !ok {
					return
				}
				if s.ctl.Now().Before(s.nextTickDeadline) {
					continue // a new game began meanwhile, its first tick an interval on
				}
				// A frame that let this tick start late paces the next from the start,
				// or it would come early by the wait and be drawn for fewer frames
				anchor := s.nextTickDeadline
				if waited {
					anchor = s.ctl.Now()
				}

				s.processTick()

				trim, step := s.TakePace()
				s.nextTickDeadline = anchor.Add(PacedInterval(s.tickInterval, trim, step))
				s.standing, s.stoodAt = step > 0, s.world.Resources.Game.State.GetGameTicks()
				if s.waiting {
					// Looked for again soon, and owed nothing for the wait
					s.nextTickDeadline = s.ctl.Now().Add(s.tickInterval / parameter.FollowPollDivisor)
				}

				// Re-read after the tick: the debt is what the tick consumed,
				// not what was owed when it started
				gameNow = s.ctl.Now()
				if owed := gameNow.Sub(s.nextTickDeadline); owed > s.tickInterval*2 {
					// Systems cannot sustain this rate; drop the debt and count it
					s.nextTickDeadline = gameNow.Add(s.tickInterval)
					s.slipPending += int64(owed / s.tickInterval)
				}
				deadline = s.nextTickDeadline

				select {
				case s.updateDone <- struct{}{}:
				default:
				}

			}
			sleepDuration = max(s.ctl.ToReal(deadline.Sub(gameNow)), 0)
			if s.standing {
				sleepDuration = min(sleepDuration, s.ctl.ToReal(s.tickInterval))
			}
		}

		if sleepDuration > 0 {
			timer.Reset(sleepDuration)
			select {
			case <-timer.C:
			case <-s.ctl.Wake():
				drainTimer(timer) // rate changed; recompute against the new one
			case <-s.resetChan:
				drainTimer(timer)
				s.executeReset()
			case <-s.stopChan:
				return
			}
		}
	}
}

// stepTick advances frozen game time by one interval and runs the tick past the
// pause gate. Render backpressure is skipped: the render loop grants no frame
// while paused, and a step is an inspection request, not a paced one. A hold stops
// a driven run too, since its session's other participants stand at that tick, but
// not a reproduction: the run it follows took no tick while held.
func (s *Scheduler) stepTick() {
	if s.ctl.Held() && !s.world.Reproduces() {
		return
	}
	s.ctl.Step(s.tickInterval)
	s.stepping = true
	s.processTick()
	s.stepping = false

	select {
	case s.updateDone <- struct{}{}:
	default:
	}
}

// Reset rebuilds world state on the caller's goroutine, for harnesses that drive
// ticks directly rather than through the reset channel
func (s *Scheduler) Reset() { s.executeReset() }

// breakHit applies a tripped request: flush the recorder window, report the
// cause, and pause when asked
func (s *Scheduler) breakHit(bs *BreakState, cause string) {
	s.world.Resources.Status.Trigger(status.TrigBreak)
	s.world.Log().Info("app", "msg", "breakpoint hit",
		"on", bs.Label, "cause", cause, "scale", bs.Restore.String(), "pause", bs.Pause)

	if bs.Pause {
		s.world.PushLocalOrigin(event.EventGamePauseRequest, &event.GamePausePayload{Paused: true}, event.OriginDevice)
	}
	s.world.PushLocal(event.EventMetaStatusMessageRequest, &event.MetaStatusMessagePayload{Message: "Break: " + cause})
}

// breakpointHit pauses the run where a standing breakpoint matched and asks for
// the command line, so leaving it resumes. A live session cannot pause one copy
// of itself, so there the hit is only reported.
func (s *Scheduler) breakpointHit(bp *Breakpoint, cause string) {
	pause := !s.world.Session().Live
	s.world.Resources.Status.Trigger(status.TrigBreak)
	s.world.Log().Info("app", "msg", "breakpoint hit", "on", bp.Label, "cause", cause, "pause", pause)
	msg := "Break on " + bp.Label + ": " + cause
	if pause {
		s.world.PushLocalOrigin(event.EventGamePauseRequest, &event.GamePausePayload{Paused: true}, event.OriginDevice)
		s.ctl.MarkHit()
	} else {
		msg += " (a live session does not pause)"
	}
	s.world.PushLocal(event.EventMetaStatusMessageRequest, &event.MetaStatusMessagePayload{Message: msg})
}

// awaitFrame applies render backpressure: at real time and slower a tick waits
// for the render loop, bounded by a timeout so a stalled terminal cannot freeze
// the simulation. Above real time the operator has asked the world to outrun the
// display, so the handshake is skipped and the tick deadline is the only pacing.
// waited reports a frame that came only after the deadline; ok is false on shutdown.
func (s *Scheduler) awaitFrame(t *time.Timer) (waited, ok bool) {
	if s.ctl.Scale().Faster() {
		return false, true
	}
	select {
	case <-s.frameReady:
		return false, true
	default:
	}
	timeout := s.ctl.ToReal(s.tickInterval * 2)
	if timeout <= 0 {
		timeout = s.tickInterval * 2
	}
	t.Reset(timeout)
	defer drainTimer(t)

	select {
	case <-s.frameReady:
		return true, true
	case <-t.C: // a stalled display: the tick runs on its deadline, owing the wait
	case <-s.ctl.Wake(): // rate or pause changed; recompute rather than wait it out
	case <-s.resetChan: // the render loop may be waiting for the new game itself
		s.executeReset()
	case <-s.stopChan:
		return false, false
	}
	return false, true
}

// TakePace returns the trim and the owed step the last tick read, clearing the step.
// Called by whichever goroutine paces the ticks, after a tick.
func (s *Scheduler) TakePace() (trimPermille int32, stepTicks int64) {
	step := s.paceStep
	s.paceStep = 0
	return s.paceTrim, step
}

// PacedInterval is the wall gap before the next tick: the interval trimmed by the
// guest pace, plus whole ticks owed by a step. Negative only for a step back.
func PacedInterval(interval time.Duration, trimPermille int32, stepTicks int64) time.Duration {
	return interval + interval*time.Duration(trimPermille)/1000 + interval*time.Duration(stepTicks)
}

// stoppedTimer returns an armed-but-drained timer ready for Reset
func stoppedTimer() *time.Timer {
	t := time.NewTimer(0)
	drainTimer(t)
	return t
}

// drainTimer stops a timer and clears a fire that may already be queued
func drainTimer(t *time.Timer) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

// eventLoop settles queued events between ticks, pause or not, a whole settle at a
// time so a journal's groups never interleave by wall time, sleeping on the queue's
// wake while it is empty. Consume is single-consumer, so it runs under the world lock:
// tried first, as short holds are cheaper to skip, retried an interval on and blocking
// after EventLoopBackoffMax misses, so a long hold keeps back no push outside a tick.
func (s *Scheduler) eventLoop() {
	defer s.wg.Done()

	queue := s.world.Resources.Event.Queue
	retry := stoppedTimer() // armed only while a miss or a pass cap defers a settle
	defer retry.Stop()

	backoffCount := 0
	var pendingBackoffs int64
	var pendingRun uint64

	for {
		if queue.Len() == 0 {
			backoffCount = 0
			select {
			case <-s.stopChan:
				return
			case <-queue.Wake():
			}
			continue
		}

		// Attempt non-blocking lock
		if s.world.TryLock() {
			if pendingBackoffs != 0 && pendingRun == queue.Stamp().Run {
				s.evBackoffs += pendingBackoffs
			}
			pendingBackoffs = 0
			s.settleLocked("loop")
			s.world.Unlock()
			backoffCount = 0
		} else {
			// Backoff tracking
			backoffCount++
			run := queue.Stamp().Run
			if pendingBackoffs == 0 || pendingRun == run {
				pendingBackoffs++
			} else {
				pendingBackoffs = 1
			}
			pendingRun = run

			// Force progress after threshold
			if backoffCount >= s.eventLoopBackoffMax {
				// Check shutdown before blocking lock to prevent Stop() hang
				if !s.running.Load() {
					return
				}
				s.world.Lock()
				if pendingRun == queue.Stamp().Run {
					s.evBackoffs += pendingBackoffs
				}
				pendingBackoffs = 0
				s.settleLocked("loop")
				s.world.Unlock()
				backoffCount = 0
			}
		}
		if queue.Len() == 0 {
			continue
		}
		// A miss, or a settle its pass cap stopped: the next attempt waits an interval
		retry.Reset(s.eventLoopInterval)
		select {
		case <-s.stopChan:
			return
		case <-retry.C:
		}
	}
}

// dispatchOnePass consumes and dispatches pending events exactly once.
// src labels the caller so a pass record identifies what produced the batch.
// Returns number of events processed.
func (s *Scheduler) dispatchOnePass(src string) int {
	eventsList := s.world.Resources.Event.Queue.Consume()
	if len(eventsList) == 0 {
		return 0
	}
	p := s.world.Resources.Prof
	timed := p.On()
	defer p.BeginPhase(prof.PhaseDispatch).End()

	// Gates hoisted out of the loop: one atomic load each per pass.
	// Payloads are pooled and released by their handlers, so only the type
	// is logged — retaining ev.Payload would race the next Acquire.
	log := s.world.Log()
	perEvent := log.On("dispatch", vlog.LevelTrace)
	summary := log.On("event", vlog.LevelDebug)

	// Breakpoint probe: one pointer load per pass, one compare per event, and a
	// lookup per event only while a standing event breakpoint exists
	var brkEv event.EventType
	if bs := s.ctl.Armed(); bs != nil && bs.Mode == StepEvent {
		brkEv = bs.Event
	}
	breaks := s.ctl.Breaks()

	// APM admission; input under a hold is not gameplay. The operator's pause, which
	// no journal holds, gates nothing a replay must reproduce.
	apmOpen := !s.ctl.Held()
	var apmKey uint64
	var apmPointer bool

	// Harness observer, hoisted with the other gates
	tap := s.tap

	// A device event is this machine's own, which no replay holds: it dispatches
	// outside the tallies a replay reproduces
	var nFSM, nSys, nDead, nRun int
	for _, ev := range eventsList {
		run := ev.Origin != event.OriginDevice
		if run {
			nRun++
		}
		// Before any handler runs: a pooled payload is still the producer's
		if tap != nil {
			tap(ev)
		}
		if apmOpen && ev.Origin == event.OriginInput {
			key, pointer := s.apmAction(ev)
			if pointer != nil {
				s.world.Resources.Game.State.MovePointer(pointer.X, pointer.Y)
				apmPointer = true
			} else if apmKey == 0 {
				apmKey = key // the pass's first input names its gesture
			}
		}

		handlers, _ := s.eventRouter.GetHandlers(ev.Type)

		// FSM first, and its result is what makes sys=0 meaningful
		took := !s.fsmHeld && s.fsm.HandleEvent(s.world, ev)

		if took {
			nFSM++
		}
		if len(handlers) > 0 {
			nSys++
		}
		dead := !took && len(handlers) == 0
		if dead && run {
			nDead++
		}
		if ev.Type <= event.EventNone || int(ev.Type) >= event.EventTypeCount {
			s.statEvInvalid.Add(1)
		} else if run {
			s.world.Resources.Event.Queue.RecordDispatch(ev.Type, dead)
		}

		// Emitted after HandleEvent so the fsm verdict is known; any transition
		// record it produced carries via=<this event> and reads as the cause
		if perEvent {
			log.Detail("dispatch", "msg", "ev",
				"ev", event.GetEventName(ev.Type),
				"sys", len(handlers),
				"fsm", took)
		}

		for _, h := range handlers {
			var timer *prof.Timer
			if timed {
				timer = s.handlerTimers[h]
			}
			span := p.Begin(timer)
			h.HandleEvent(ev)
			span.End()
		}
		s.world.Resources.Event.Queue.RecordCrossingApplied(ev.CrossingSeq)

		if brkEv != 0 && ev.Type == brkEv {
			if bs := s.ctl.Trip(StepEvent, "", ev.Type); bs != nil {
				s.breakHit(bs, event.GetEventName(ev.Type))
			}
			brkEv = 0
		}
		if bp := breaks.OnEvent(ev.Type); bp != nil {
			s.breakpointHit(bp, event.GetEventName(ev.Type))
		}
	}

	// A pass carries one intent's events, so it is one gesture: `i` changes mode, a
	// click fires and places the cursor
	if apmKey != 0 || apmPointer {
		s.world.Resources.Game.State.AdmitAction(apmKey)
	}

	if summary {
		log.Debug("event", "msg", "pass",
			"src", src,
			"n", len(eventsList),
			"fsm", nFSM,
			"sys", nSys,
			"dead", nDead)
	}

	s.statEvDispatches.Add(int64(nRun))
	s.statEvDead.Add(int64(nDead))
	if nRun > 0 {
		s.recordSettlePass(src)
	}
	return len(eventsList)
}

// apmAction names the key an input-origin event was (zero for no effort), or the
// placement for pointer travel. A key is the event type, with a motion's direction and
// a typed character, so h then l are two keys and ll one. Read before the handlers,
// which may release a pooled payload and move the cursor. A resize or an input's echo
// carries OriginInput for its replay, not as an action: the input's crossing is that.
func (s *Scheduler) apmAction(ev event.GameEvent) (key uint64, pointer *event.CursorMoveRequestPayload) {
	switch ev.Type {
	case event.EventScreenResize, event.EventInputPressEcho, event.EventInputReleaseEcho:
		return 0, nil
	}
	key = uint64(ev.Type) << 32
	switch p := ev.Payload.(type) {
	case *event.CursorMoveRequestPayload:
		if p.Pointer {
			return 0, p
		}
		if at, ok := s.world.Positions.GetPosition(p.Entity); ok {
			key |= uint64(cmp.Compare(p.X, at.X)+1)<<2 | uint64(cmp.Compare(p.Y, at.Y)+1)
		}
	case *event.CharacterTypedPayload:
		key |= uint64(uint32(p.Char))
	}
	return key, nil
}

// dispatchAndProcessEvents settles pending events with an iteration cap and
// returns how many were dispatched
func (s *Scheduler) dispatchAndProcessEvents(src string) int {
	total := 0
	last := 0
	for range parameter.EventLoopIterations {
		last = s.dispatchOnePass(src)
		total += last
		if last == 0 {
			break
		}
	}
	if last != 0 && s.world.Resources.Event.Queue.Len() != 0 {
		s.statSettleExhausted.Add(1)
	}
	return total
}

// recordSettlePass increments the fixed source bucket for one non-empty pass.
func (s *Scheduler) recordSettlePass(src string) {
	var index int
	switch src {
	case "pre":
		index = settleSourcePre
	case "tick":
		index = settleSourceTick
	case "loop":
		index = settleSourceLoop
	case "reset":
		index = settleSourceReset
	case "input":
		index = settleSourceInput
	case "settle":
		index = settleSourceManual
	default:
		return
	}
	s.statSettlePass[index].Add(1)
}

// resetTelemetry clears scheduler and queue-facing session diagnostics.
// Construction and executeReset are the only callers.
func (s *Scheduler) resetTelemetry() {
	s.evBackoffs = 0
	s.tickSlips, s.ticksDropped, s.slipPending = 0, 0, 0
	s.lastEvDropped = 0

	for _, stat := range []*atomic.Int64{
		s.statTicks,
		s.statAPM,
		s.statMusicAPM,
		s.statEvBackoffs,
		s.statEvDispatches,
		s.statEvDead,
		s.statEntityCount,
		s.statEntityCreated,
		s.statEntityDestroyed,
		s.statQueueLen,
		s.statQueueMax,
		s.statGameElapsedMs,
		s.statEvDropped,
		s.statTickSlips,
		s.statTicksDropped,
		s.statEvInvalid,
		s.statSettleExhausted,
	} {
		stat.Store(0)
	}
	for _, stat := range s.statSettlePass {
		stat.Store(0)
	}
	s.statEvDispatchTypes.StoreIfChanged("-")
	s.statEvDeadTypes.StoreIfChanged("-")
	s.statFSMName.StoreIfChanged("-")
	s.statFSMElapsed.Store(0)
	s.statFSMMaxDur.Store(0)
	s.statFSMIndex.Store(0)
	s.statFSMTotal.Store(0)
	for i := range s.regionStats {
		rs := &s.regionStats[i]
		rs.state.StoreIfChanged("-")
		rs.index.Store(0)
		rs.elapsed.Store(0)
		rs.maxDur.Store(0)
		rs.paused.Store(false)
	}
}

// publishEventTelemetry formats the sparse per-type arrays on snapshot cadence.
func (s *Scheduler) publishEventTelemetry() {
	s.world.Resources.Event.Queue.SnapshotTelemetry(&s.eventDispatch, &s.eventDead)
	s.eventTypeBuf = appendEventTypeCounts(s.eventTypeBuf[:0], &s.eventDispatch)
	s.eventDeadBuf = appendEventTypeCounts(s.eventDeadBuf[:0], &s.eventDead)
	s.statEvDispatchTypes.Store(string(s.eventTypeBuf))
	s.statEvDeadTypes.Store(string(s.eventDeadBuf))
}

func appendEventTypeCounts(dst []byte, counts *[event.EventTypeCount]int64) []byte {
	for i := 1; i < event.EventTypeCount; i++ {
		if counts[i] == 0 {
			continue
		}
		if len(dst) != 0 {
			dst = append(dst, ' ')
		}
		name := event.GetEventName(event.EventType(i))
		if name == "" {
			dst = append(dst, '#')
			dst = strconv.AppendInt(dst, int64(i), 10)
		} else {
			dst = append(dst, name...)
		}
		dst = append(dst, '=')
		dst = strconv.AppendInt(dst, counts[i], 10)
	}
	if len(dst) == 0 {
		return append(dst, '-')
	}
	return dst
}

// executeReset runs a reset's second half once MetaSystem's cleanup released the lock, and
// paces the new game from here: the deadline is the ticking goroutine's own, on the wall
// clock.
func (s *Scheduler) executeReset() {
	s.world.updateMutex.Lock()
	defer s.world.updateMutex.Unlock()
	s.nextTickDeadline, s.standing = s.ctl.Now().Add(s.tickInterval), false
	s.resetLocked()
}

// resetLocked builds the new game over the world its reset cleared, and lets in who waited
// for it. Caller MUST hold updateMutex.
func (s *Scheduler) resetLocked() {
	// 1. The mark goes last, once the systems, the machine and the session are all this
	//    game's
	s.world.Log().Info("fsm", "msg", "session reset")
	defer func() { s.world.endReset(len(s.resetChan) > 0) }()

	// 2. Drain and discard stale events from the previous game session
	_ = s.world.Resources.Event.Queue.Consume()
	s.world.Resources.Event.Queue.ResetTelemetry()
	s.resetTelemetry()

	// 3. The game-time origin is SimEpoch, because the tick counter the elapsed figure
	// is derived from restarts with the run.
	s.gameStartTime = SimEpoch
	// Reset settles FSM entry actions before another tick can stamp TimeResource.
	// Rebase it first so those actions create deadlines in the new run's timeline.
	s.world.Resources.Time.Update(
		SimEpoch,
		s.ctl.RealTime(),
		s.tickInterval,
	)

	// 4. Every system starts over in dependency order: after the dispatch that
	//    cleared the world, before the FSM re-enters, and before the session
	//    advances, so the streams drawn here are this game's
	if err := s.world.InitSystems(); err != nil {
		s.world.Log().Error("app", "msg", "systems not re-initialized", "error", err.Error())
	}

	// 5. Unpause via the single owner so clock, context, and audio move together,
	//    settled before the FSM re-enters: an entry action's sound reaching
	//    AudioSystem under the reset's own pause would be dropped. The last game's
	//    machine is held out, so a transition on the unpause cannot act in this one.
	s.world.PushLocalOrigin(event.EventGamePauseRequest, &event.GamePausePayload{Paused: false}, event.OriginDevice)
	s.fsmHeld = true
	s.dispatchAndProcessEvents("reset")
	s.fsmHeld = false

	// 6. Reset FSM state - This will trigger OnEnter actions. The reset is one
	//    artifact every instance applies at one tick, so what its settle makes the
	//    machine take is agreed already: in place, with no crossing to wait for.
	s.publishInputHorizon()
	s.fsm.Steer(false, false, false)
	if err := s.fsm.Reset(s.world); err != nil {
		panic(fmt.Errorf("FSM reset failed: %v", err))
	}

	// 7. Re-apply global system configuration (mirrors the scenario load)
	if err := s.applySystemConfig(); err != nil {
		s.world.Log().Error("fsm", "msg", "system config not applied", "error", err.Error())
	}

	// 8. Settle FSM-reset events before releasing the lock. No boundary bump: this
	//    is a phase of the reset, reached identically by a run and its replay.
	s.dispatchAndProcessEvents("reset")
	s.steerFSM()

	// 9. This game's streams are drawn, so the next game's differ while staying a
	//    function of the root seed
	session := s.world.Resources.Rand.NextSession()
	s.world.Log().Info("app", "msg", "rng session advanced", "session", session)
	s.world.Resources.Event.Queue.AnchorJournal(s.anchorLive(session))
}

// anchorLive reads the per-emission anchor fields: this instance's terminal, the
// D-14 map latch, the followed slot and the time scale.
// Caller MUST hold updateMutex — reads Config and the roster.
func (s *Scheduler) anchorLive(session uint64) event.AnchorLive {
	cfg := s.world.Resources.Config
	w, h := ScreenSize(cfg)
	return event.AnchorLive{
		Speed:         s.ctl.Scale().String(),
		Session:       session,
		Width:         w,
		Height:        h,
		MapWidth:      cfg.MapWidth,
		MapHeight:     cfg.MapHeight,
		CropOnResize:  cfg.CropOnResize,
		CellAspect:    float64(cfg.CellAspect),
		SessionShared: s.world.SessionShared(),
		MapFixed:      s.world.MapFixed(),
		Slot:          s.world.Resources.Player.LocalSlot(),
	}
}

// DispatchEventsImmediately processes all pending events synchronously
func (s *Scheduler) DispatchEventsImmediately() {
	s.world.RunSafe(func() { s.settleLocked("input") })
	s.resetUndriven()
}

// processTick executes one clock cycle
func (s *Scheduler) processTick() {
	s.waiting = false
	if s.ctl.IsPaused() && !s.stepping {
		return
	}

	// Lock sampling is a per-tick decision, not a per-acquire probe
	log := s.world.Log()
	s.world.SetLockSampling(log.On("lock", vlog.LevelDebug) || s.world.Resources.Status.RecorderActive())
	SetDomainAudit(log.On("domain", vlog.LevelDebug))

	var (
		tickTime         time.Time // this tick's game instant, read once under the lock
		screenW, screenH int       // terminal dims for the anchor, derived under the lock
		mapW, mapH       int       // D-14 map latch for the anchor, read under the lock
		cropOnResize     bool
		aspect           float64
		sessionShared    bool  // D-14 crop admissibility, which a reproduction adopts
		slot             uint8 // local roster slot for the anchor, read under the lock
		ticks            uint64
		dropped          uint64
		droppedDelta     uint64
		ended            bool // a reset one of the tick's settles dispatched ended it
	)

	p := s.world.Resources.Prof
	wait := p.BeginPhase(prof.PhaseTickWait)
	// The mutex itself, no reset waited out: this goroutine is the one that ends it
	s.world.updateMutex.Lock()
	func() {
		defer s.world.updateMutex.Unlock()
		wait.End()
		defer p.BeginPhase(prof.PhaseTick).End()
		if ended = s.ResetPending(); ended {
			return
		}

		s.world.LatchSession()
		s.publishInputHorizon()
		s.steerFSM()
		// The cave's step count is a tick's own: one that runs no system leaves none
		s.world.Resources.Cave.Steps = 0
		// Pointer reports since the last tick cross as one placement, an input. It and
		// anything else pushed since the last tick settle before the tick opens, as the
		// event loop would have settled them, so a replay settles them where the run did
		src := "pre"
		if s.world.FlushPointerMove() {
			src = "input"
		}
		s.settleLocked(src)
		if ended = s.ResetPending(); ended {
			return
		}
		// A viewer's tick waits for its feed to close it: every artifact the tick
		// applies is in hand by then, so none lands late
		if s.waiting = !s.world.TickGranted(); s.waiting {
			return
		}
		if r := s.world.Resources.Network; r != nil {
			s.paceTrim = r.Pace.Load()
			s.paceStep += r.PaceStep.Swap(0)
		} else {
			s.paceTrim = 0
		}
		if s.slipPending > 0 {
			s.tickSlips++
			s.ticksDropped += s.slipPending
			s.slipPending = 0
		}
		tick := s.world.Resources.Game.State.GetGameTicks() + 1

		// The simulation instant is derived from the tick, never from the pacing
		// clock: it is shared state, and every participant must read the same value
		// at the same tick (SimEpoch). The pacing clock still decides *when* this
		// tick runs, and RealTime below still reports the wall.
		tickTime = SimTime(tick, s.tickInterval)

		// Stamp under the lock: a producer must not observe the new tick before
		// the tick body it belongs to has started.
		s.world.Log().SetTick(tick)
		s.world.Resources.Event.Queue.BeginTick(tick)

		// 1. Sync Time
		s.world.Resources.Time.Update(
			tickTime,
			s.ctl.RealTime(),
			s.tickInterval,
		)
		s.world.Resources.Time.PaceTime = s.ctl.Now()

		// 2. Update game elapsed time status
		s.statGameElapsedMs.Store(tickTime.Sub(s.gameStartTime).Milliseconds())

		// 3. The barrier's artifacts due at this tick join the queue, stamped in its
		// body, and dispatch with the tick's own after the systems. Received on every
		// tick of a session, not only one that delivered something: arrivals are this
		// instance's own traffic, and reading them only then gave each instance its
		// own phase.
		s.world.Resources.Event.Queue.ReceiveWire(tick)

		// 4. FSM Update: Advance state machine (may emit new events via Actions)
		fsmSpan := p.BeginPhase(prof.PhaseFSM)
		s.fsm.Update(s.world, s.tickInterval)
		fsmSpan.End()

		// 5. FSM telemetry (after update, before the settle)
		// Transitions are reported by the OnTransition tap, not sampled here:
		// sampling collapses intra-tick chains and cannot see background regions
		stateName, stateID, timeInState := s.fsm.GetActiveRegionTelemetry()
		s.statFSMName.StoreIfChanged(stateName)
		s.statFSMElapsed.Store(int64(timeInState))
		s.statFSMMaxDur.Store(int64(s.fsm.StateDurations[stateID]))
		s.statFSMIndex.Store(int64(s.fsm.StateIndices[stateID]))
		s.statFSMTotal.Store(int64(s.fsm.StateCount))
		s.publishRegionStats()

		// 6. System Execution: every clock a system advances here was started by an
		// earlier tick or between ticks, so each runs for the span it was set to
		s.world.UpdateLocked()

		// 7. One settle takes what the tick applies: the crossings due at it, the FSM's
		// and the systems' events. Every capture, crossing and digest that reads this
		// tick reads its outcomes, not their pending events, and a clock started here
		// first counts on the next tick. The settle closes the body's group, 0; what
		// follows is between ticks.
		s.dispatchAndProcessEvents("tick")
		s.world.Resources.Event.Queue.NextBoundary()
		if ended = s.ResetPending(); ended {
			return
		}

		// 8. Commit the tick and every registry write while the world is stable.
		gs := s.world.Resources.Game.State
		ticks = gs.IncrementGameTicks()
		gs.UpdateAPM(tickTime)

		s.statTicks.Store(int64(ticks))
		s.statAPM.Store(int64(gs.GetAPM()))
		s.statMusicAPM.Store(int64(gs.GetMusicAPM()))
		s.statEntityCount.Store(int64(s.world.Positions.CountEntities()))
		s.statEntityCreated.Store(s.world.CreatedCount())
		s.statEntityDestroyed.Store(s.world.DestroyedCount())
		s.statEvBackoffs.Store(s.evBackoffs)
		s.statTickSlips.Store(s.tickSlips)
		s.statTicksDropped.Store(s.ticksDropped)

		qlen := int64(s.world.Resources.Event.Queue.Len())
		s.statQueueLen.Store(qlen)
		if qlen > s.statQueueMax.Load() {
			s.statQueueMax.Store(qlen)
		}

		dropped = s.world.Resources.Event.Queue.Dropped()
		s.statEvDropped.Store(int64(dropped))
		if dropped > s.lastEvDropped {
			droppedDelta = dropped - s.lastEvDropped
			s.lastEvDropped = dropped
		}

		if parameter.StatSnapshotTicks != 0 && ticks%parameter.StatSnapshotTicks == 0 {
			s.world.Positions.PublishTelemetry()
			s.publishEventTelemetry()
		}
		// Outbound transport closes the tick: everything this tick produced has
		// settled, so a peer receives one tick's artifacts as one tick's worth
		s.world.Resources.Event.Queue.FlushWire(ticks)
		// Last in the body, where a replay compares it before injecting this tick's groups
		if s.digest != nil && event.DigestDue(ticks) {
			s.world.Resources.Event.Queue.DigestJournal(s.digest)
		}

		cfg := s.world.Resources.Config
		screenW, screenH = ScreenSize(cfg)
		mapW, mapH, cropOnResize = cfg.MapWidth, cfg.MapHeight, cfg.CropOnResize
		aspect = float64(cfg.CellAspect)
		sessionShared = s.world.SessionShared()
		slot = s.world.Resources.Player.LocalSlot()
	}()
	// The new run is at tick 0 with nothing to flush, digest or sample; executeReset
	// anchors it before its first tick. A tick still waited for took none either.
	if ended || s.waiting {
		return
	}

	if bs := s.ctl.Expire(ticks); bs != nil {
		s.breakHit(bs, "expired")
	}

	// Queue overflow is silent state loss; report every increase.
	if droppedDelta != 0 {
		s.world.Log().Warn("event", "msg", "queue overflow",
			"dropped", dropped,
			"delta", droppedDelta)
		s.world.Resources.Status.Trigger(status.TrigDrop)
	}

	// Status snapshot: world lock released and every stat above committed,
	// so the reading belongs to exactly this tick. Lock-free by construction.
	statusSpan := p.BeginPhase(prof.PhaseStatus)
	s.world.Resources.Status.Tick(ticks)
	statusSpan.End()
	for _, bp := range s.ctl.Breaks().RisenStats() {
		s.breakpointHit(bp, fmt.Sprintf("tick %d", ticks))
	}

	// Anchor cadence: a rotated journal file must be interpretable on its own
	if event.AnchorDue(ticks) {
		s.world.Resources.Event.Queue.AnchorJournal(event.AnchorLive{
			Speed:         s.ctl.Scale().String(),
			Session:       s.world.Resources.Rand.Session(),
			Width:         screenW,
			Height:        screenH,
			MapWidth:      mapW,
			MapHeight:     mapH,
			CropOnResize:  cropOnResize,
			CellAspect:    aspect,
			SessionShared: sessionShared,
			MapFixed:      s.world.MapFixed(),
			Slot:          slot,
		})
	}

	p.Publish()
}
