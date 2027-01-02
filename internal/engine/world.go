package engine

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/prof"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	"github.com/lixenwraith/vif/pkg/position"
	"github.com/lixenwraith/vmath"
)

// World contains all entities and their components using typed stores
type World struct {
	// === Immutable after init ===
	// Pointers set once in NewWorld; the state they reference is
	// update-mutex guarded, the pointers themselves are not

	Resources  *Resource
	Components Component
	Positions  *Position

	// tick is the game time one tick advances, the run's for its life: session
	// identity a joiner adopts, set by SetTickInterval before anything runs. Outside
	// Resources, so a world copied in never writes it and any goroutine reads it.
	tick time.Duration

	// systems pairs each registered system with its declared profile. Appended only
	// by AddSystem during single-threaded
	// construction, then frozen by Seal. UpdateLocked ranges it every tick
	// without synchronization, so runtime registration is not permitted
	systems []systemEntry
	sealed  atomic.Bool

	// === Update-mutex guarded ===
	// Entity ids, component stores, positions and masks.
	// The tick, event, input and render paths all acquire it.
	// There is no inner locking.

	// nextEntityID counts per domain; index with core.Domain. Both start at 1
	// so ID 0 is never issued and stays the "no entity" value.
	nextEntityID [core.DomainCount]uint64
	masks        maskTable
	updateMutex  UpdateMutex

	// resetting marks a game between its reset's two halves, raised as the settle clears
	// the world and lowered as the next game stands: whole wakes who waits that out, of
	// halves counted. resetAsked and finish are the scheduler's, none without one.
	resetting  bool
	halves     uint64
	whole      sync.Cond
	resetAsked chan<- struct{}
	finish     func() (ran bool)

	audit auditScope // the system a domain violation is attributed to

	// systemsOff holds the toggled systems the last ApplySystems wanted off, a
	// function of the FSM position it ran at; every system starts on, at
	// construction and after InitSystems
	systemsOff map[string]bool

	// === Self-synchronized ===
	// Readable from any goroutine, including the post-tick telemetry tail
	// that runs after the update mutex is released

	// Entity counts per domain; index with core.Domain. A cross-instance
	// comparison reads the shared half, which must match exactly.
	createdCount   [core.DomainCount]atomic.Int64
	destroyedCount [core.DomainCount]atomic.Int64

	// origin tags events pushed while a non-simulation producer drives the world.
	// Written only under updateMutex via WithOrigin; atomic because a pusher off
	// that lock reads it. CI guard: WithOrigin must not appear outside a locked path.
	origin atomic.Int32

	// domain tags events pushed by a system serving both domains. Written only
	// under updateMutex via WithDomain; atomic because a pusher off that lock reads it.
	domain atomic.Int32

	// sessionShared records that this world is, or reproduces, one shared with
	// another participant. It is monotone — a session cannot be un-shared within a
	// run — and it is not derived from the live transport, because a replay and a
	// mid-run catch-up hold none and must still reach the bounds of the run they
	// reproduce. Set from the join anchor at construction and by AttachTransport.
	sessionShared atomic.Bool

	// mapFixed records that the run's player fixed its map's size, or that this
	// world reproduces one so fixed: no terminal sizes it, as none sizes a shared
	// one, while nothing of a session's applies. Set at construction.
	mapFixed atomic.Bool

	// cameraEdge is [play] camera_edge, the percent FollowCamera keeps the cursor
	// from the view's sides. Outside Resources, so a world copied in, as a replay's
	// seek installs, never takes back the viewer's setting
	cameraEdge atomic.Int32

	// degradedSystems remembers the disabled systems that already reported an
	// optional dependent, so a region re-applying its config reports once
	degradedSystems sync.Map

	// predicted holds the shared derivations this instance has made against a world
	// an authority may still correct; see prediction.go. Its own lock rather than
	// the update mutex, because a derivation is recorded from the push path, which
	// may run off it, and released from an install that already holds it.
	predictionMu            sync.Mutex
	predicted               []predictedDeath
	overdue                 []event.SpeciesKilledPayload // evicted past the bound, paid at tick close
	session                 atomic.Pointer[SessionState] // latched; see LatchSession
	followJournal           atomic.Bool                  // a replay: session state and settlements are records
	projects                atomic.Bool                  // a projection: it re-runs ticks another world reached
	watches                 atomic.Bool                  // a viewer: it runs the ticks its session's host closed
	botDriven               atomic.Bool                  // a bot's run: the latch carries it; see DriveByBot
	statPredictionPending   *atomic.Int64
	statPredictionConfirmed *atomic.Int64
	statPredictionDropped   *atomic.Int64
}

// NewWorld creates a new ECS world with dynamic component store support
func NewWorld() *World {
	w := &World{
		Resources:  &Resource{Rand: NewRandResource(0)}, // app overwrites with the run seed
		systems:    make([]systemEntry, 0),
		systemsOff: make(map[string]bool),
		tick:       parameter.GameUpdateInterval,
	}
	w.whole.L = &w.updateMutex
	w.masks.init(16384) // a small screen's entities, held without growing
	for d := range w.nextEntityID {
		w.nextEntityID[d] = 1
	}

	initComponents(w)

	return w
}

func (w *World) TickInterval() time.Duration { return w.tick }

// Log is the handle this world's producers write through; the process's until a
// context binds its registry.
func (w *World) Log() *vlog.Log {
	if r := w.Resources.Status; r != nil {
		return r.Log()
	}
	return vlog.Default()
}

// CreateEntity reserves a new entity ID in the given domain
// Caller holds updateMutex (all creation paths: systems, event handlers)
func (w *World) CreateEntity(d core.Domain) core.Entity {
	id := w.nextEntityID[d]
	w.nextEntityID[d]++
	// Mirror the count so telemetry never reads nextEntityID off-lock
	w.createdCount[d].Add(1)
	return core.MakeEntity(d, id)
}

// WithOrigin runs fn with PushEvent tagging its events as origin, restoring the
// previous tag. Caller MUST hold updateMutex: no system may run inside fn.
func (w *World) WithOrigin(o event.Origin, fn func()) {
	prev := w.origin.Swap(int32(o))
	defer w.origin.Store(prev)
	fn()
}

// WithDomain runs fn with PushEvent tagging its events as domain d, restoring the
// previous tag. Caller MUST hold updateMutex: no system may run inside fn.
func (w *World) WithDomain(d core.Domain, fn func()) {
	prev := w.domain.Swap(int32(d))
	defer w.domain.Store(prev)
	fn()
}

// Domain returns the ambient producer domain
func (w *World) Domain() core.Domain { return core.Domain(w.domain.Load()) }

// AddComponentMask marks a component bit as active for the specified entity
// Callers MUST hold updateMutex, matching removeEntity/wipeAll.
func (w *World) AddComponentMask(e core.Entity, bit ComponentBit) {
	if domainAudit.Load() {
		auditComponentDomain(w, e, bit)
		auditEntityDomain(w, e)
	}
	w.masks.add(e, bit)
	if bit == WallBit { // a wall joining or leaving its store changes the wall grids
		w.Positions.WallChanged(e)
	}
}

// GetComponentMask returns the entity signature and whether the entity is tracked
// Caller MUST hold updateMutex
func (w *World) GetComponentMask(e core.Entity) (Mask, bool) {
	return w.masks.get(e)
}

// HasEntity reports whether the world still holds e. A correction install destroys
// the shared entities its capture omits, so this is how an effect keyed to one
// learns that it outlived its subject.
// Caller MUST hold updateMutex
func (w *World) HasEntity(e core.Entity) bool {
	return w.masks.has(e)
}

// Issued reports whether this world's allocator has reached e. Caller MUST hold
// updateMutex.
func (w *World) Issued(e core.Entity) bool {
	return e.Domain() < core.DomainCount && e.ID() < w.nextEntityID[e.Domain()]
}

// RemoveComponentMask clears a component bit for the specified entity
// Caller MUST hold updateMutex
func (w *World) RemoveComponentMask(e core.Entity, bit ComponentBit) {
	w.masks.remove(e, bit)
	if bit == WallBit {
		w.Positions.WallChanged(e)
	}
}

// DestroyEntity removes all components associated with an entity
// Caller guarantees entity doesn't have ProtectAll
func (w *World) DestroyEntity(e core.Entity) {
	w.removeEntity(e)
	w.destroyedCount[e.Domain()].Add(1)
}

// DestroyDomainEntities removes every entity of one domain. A projection world
// accumulates player-domain effects of the shared deaths it re-derives, and nothing
// else in it ever retires them.
// Caller MUST hold updateMutex.
func (w *World) DestroyDomainEntities(d core.Domain) {
	var doomed []core.Entity
	for e := range w.masks.each {
		if e.Domain() == d {
			doomed = append(doomed, e)
		}
	}
	slices.Sort(doomed)
	w.DestroyEntitiesBatch(doomed)
}

// DestroyEntitiesBatch removes entities without protection checks
// Caller guarantees no entity has ProtectAll - use for known-safe bulk operations
func (w *World) DestroyEntitiesBatch(entities []core.Entity) {
	if len(entities) == 0 {
		return
	}
	w.removeEntitiesBatch(entities)
	for _, e := range entities {
		w.destroyedCount[e.Domain()].Add(1)
	}
}

// Clear removes all entities and components from the world
// Caller MUST hold updateMutex: nextEntityID is update-mutex state
// Session counters and the cursor roster reset with the entities they describe
func (w *World) Clear() {
	for d := range w.nextEntityID {
		w.nextEntityID[d] = 1
		w.createdCount[d].Store(0)
		w.destroyedCount[d].Store(0)
	}
	w.Positions.ResetTelemetry()
	w.Resources.Player.Clear()
	w.wipeAll()
}

// systemEntry pairs a registered system with the profile it was registered under
type systemEntry struct {
	sys     System
	profile SystemProfile
	update  *prof.Timer // bound at Seal
}

// AddSystem registers a system under its declared profile and sorts by priority.
// Construction only; panics once Seal has frozen the set.
func (w *World) AddSystem(system System, profile SystemProfile) {
	if w.sealed.Load() {
		panic("engine: AddSystem after Seal")
	}

	w.systems = append(w.systems, systemEntry{sys: system, profile: profile})

	// Sort by priority (bubble sort, small N)
	for i := range len(w.systems) - 1 {
		for j := range len(w.systems) - i - 1 {
			if w.systems[j].sys.Priority() > w.systems[j+1].sys.Priority() {
				w.systems[j], w.systems[j+1] = w.systems[j+1], w.systems[j]
			}
		}
	}
}

// systemDomain is the domain profile h was registered under, when h is a system
func (w *World) systemDomain(h any) (SystemDomain, bool) {
	for i := range w.systems {
		if any(w.systems[i].sys) == h {
			return w.systems[i].profile.Domain, true
		}
	}
	return 0, false
}

// HasSystem reports whether a system with the given name is registered
func (w *World) HasSystem(name string) bool {
	for i := range w.systems {
		if w.systems[i].sys.Name() == name {
			return true
		}
	}
	return false
}

// InitSystems initializes every registered system in dependency order, a
// required system before the ones naming it, and reports a dependency on an
// unregistered system or a cycle. The app runs it once the set is complete and
// the scheduler on a game reset once the world is cleared; the graph orders only
// this pass, since AddSystem fixes the tick order from Priority().
func (w *World) InitSystems() error {
	order, err := core.TopoSort(w.systemGraph())
	if err != nil {
		return err
	}
	byName := make(map[string]System, len(w.systems))
	for i := range w.systems {
		byName[w.systems[i].sys.Name()] = w.systems[i].sys
	}
	for _, name := range order {
		byName[name].Init()
	}
	clear(w.systemsOff)
	return nil
}

// systemGraph is the declared dependency graph by system name
func (w *World) systemGraph() map[string][]string {
	deps := make(map[string][]string, len(w.systems))
	for i := range w.systems {
		required := w.systems[i].profile.Requires
		names := make([]string, 0, len(required))
		for _, d := range required {
			names = append(names, d.Name)
		}
		deps[w.systems[i].sys.Name()] = names
	}
	return deps
}

// SystemsRequiring returns the running systems that declare name at the given
// strength, sorted. Callers use it to refuse or report a disable request.
func (w *World) SystemsRequiring(name string, strength DependencyStrength) []string {
	var dependents []string
	for i := range w.systems {
		if t, ok := w.systems[i].sys.(Toggled); ok && !t.Enabled() {
			continue
		}
		for _, d := range w.systems[i].profile.Requires {
			if d.Name == name && d.Strength == strength {
				dependents = append(dependents, w.systems[i].sys.Name())
				break
			}
		}
	}
	slices.Sort(dependents)
	return dependents
}

// ApplySystems sets the systems that toggle: one the running regions decide, or
// whose wanted state changed since the last call, goes to what want reports, and
// any other keeps the state commands left it in. Every system left running keeps
// the systems it requires on. Enables go first, required systems before their
// dependents, and disables the other way, so none strands a dependency.
func (w *World) ApplySystems(want, decided func(name string) bool) {
	order, err := core.TopoSort(w.systemGraph())
	if err != nil {
		return // InitSystems refuses such a graph at startup
	}
	toggles := make(map[string]bool, len(w.systems))
	running := make(map[string]bool, len(w.systems))
	requires := make(map[string][]string, len(w.systems))
	for i := range w.systems {
		sys := w.systems[i].sys
		name := sys.Name()
		if h, ok := sys.(event.Handler); ok && slices.Contains(h.EventTypes(), event.EventMetaSystemCommandRequest) {
			toggles[name] = true
		}
		t, ok := sys.(Toggled)
		running[name] = !ok || t.Enabled()
		for _, d := range w.systems[i].profile.Requires {
			if d.Strength == DepRequired {
				requires[name] = append(requires[name], d.Name)
			}
		}
	}

	// Backward, a system's dependents settle before it does. The wanted set is
	// closed over what it requires, so a region's list cannot strand a dependency.
	wanted := make(map[string]bool, len(order))
	for _, name := range slices.Backward(order) {
		if wanted[name] = wanted[name] || !toggles[name] || want(name); wanted[name] {
			for _, dep := range requires[name] {
				wanted[dep] = true
			}
		}
	}
	// A touched system goes to its wanted state and any other stays as it runs; what
	// ends up on, either way, holds what it requires on
	touched := func(name string) bool { return decided(name) || wanted[name] == w.systemsOff[name] }
	on := make(map[string]bool, len(order))
	for _, name := range slices.Backward(order) {
		switch {
		case !toggles[name]:
			on[name] = true
		case touched(name):
			on[name] = on[name] || wanted[name]
		default:
			on[name] = on[name] || running[name]
		}
		if on[name] {
			for _, dep := range requires[name] {
				on[dep] = true
			}
		}
	}

	push := func(name string, enabled bool) {
		w.PushEvent(event.EventMetaSystemCommandRequest, &event.MetaSystemCommandPayload{
			SystemName: name,
			Enabled:    enabled,
		})
	}
	for _, name := range order {
		if toggles[name] && on[name] && (touched(name) || !running[name]) {
			push(name, true)
		}
	}
	for _, name := range slices.Backward(order) {
		if toggles[name] && !on[name] && touched(name) {
			push(name, false)
		}
	}
	for _, name := range order {
		if !toggles[name] || wanted[name] {
			delete(w.systemsOff, name)
		} else {
			w.systemsOff[name] = true
		}
	}
}

// Systems returns a copy of all registered systems
// Used by Scheduler for event handler auto-registration
func (w *World) Systems() []System {
	result := make([]System, len(w.systems))
	for i := range w.systems {
		result[i] = w.systems[i].sys
	}
	return result
}

// SystemOf is w's system that is a T, the zero T where it has none
func SystemOf[T any](w *World) (found T) {
	for i := range w.systems {
		if s, ok := w.systems[i].sys.(T); ok {
			return s
		}
	}
	return found
}

// UpdateLocked runs all systems assuming the caller already holds updateMutex
func (w *World) UpdateLocked() {
	p := w.Resources.Prof
	phase := p.BeginPhase(prof.PhaseSystems)
	audit := domainAudit.Load()
	var q *event.EventQueue
	if r := w.Resources.Event; r != nil {
		q = r.Queue
	}
	for i := range w.systems {
		e := &w.systems[i]
		// Attribution is a per-tick decision, matching the audit gate itself
		if audit {
			w.setAuditScope(e.sys.Name(), e.profile.Domain)
		}
		q.SetOwn(e.profile.Domain == SystemPlayer)
		span := p.Begin(e.update)
		e.sys.Update()
		span.End()
	}
	q.SetOwn(false)
	if audit {
		w.clearAuditScope()
	}
	phase.End()
}

// Seal freezes the system set and binds each system's profiler timer; called by
// Scheduler.Prepare before any tick or settle ranges it
func (w *World) Seal() {
	if w.sealed.Swap(true) {
		return
	}
	for i := range w.systems {
		w.systems[i].update = w.Resources.Prof.Timer(prof.KindSystem, w.systems[i].sys.Name())
	}
}

// AllowSystemDisable reports whether name may be disabled. A running system
// declaring it required refuses the request; an optional one is reported once.
// It judges the DisableSystem action and the :system command; ApplySystems
// needs no judging.
func (w *World) AllowSystemDisable(name string) bool {
	if required := w.SystemsRequiring(name, DepRequired); len(required) > 0 {
		w.Log().Warn("system", "msg", "disable refused", "system", name,
			"required_by", strings.Join(required, ","))
		return false
	}
	if optional := w.SystemsRequiring(name, DepOptional); len(optional) > 0 {
		if _, reported := w.degradedSystems.LoadOrStore(name, true); !reported {
			w.Log().Info("system", "msg", "dependents degraded", "system", name,
				"optional_for", strings.Join(optional, ","))
		}
	}
	return true
}

// RunSafe executes a function while holding the world's update lock, over one game whole
// (Lock)
func (w *World) RunSafe(fn func()) {
	w.Lock()
	defer w.Unlock()
	fn()
}

// Lock acquires the update mutex once no reset stands between its halves, where the clock
// and the run are the new game's and all else the last one's. It waits out the reset it
// meets, or runs its second half where no scheduler goroutine will, and none that one asks
// for: a scenario whose boot resets again would hold every reader for good.
func (w *World) Lock() {
	w.updateMutex.Lock()
	for met := w.halves; w.resetting && w.halves == met; {
		if !w.finish() {
			w.whole.Wait()
		}
	}
}

// TryLock is Lock without blocking: false where the mutex is held or a reset stands
// between its halves
func (w *World) TryLock() bool {
	if !w.updateMutex.TryLock() {
		return false
	}
	if w.resetting {
		w.updateMutex.Unlock()
		return false
	}
	return true
}

// BeginReset marks the first half of a reset done and asks the scheduler for the second,
// with none bound doing nothing. Caller MUST hold updateMutex.
func (w *World) BeginReset() {
	if w.resetting = w.finish != nil; !w.resetting {
		return
	}
	select {
	case w.resetAsked <- struct{}{}:
	default:
	}
}

// endReset wakes who waited the second half out; again keeps the mark for a reset that
// half asked for. Caller MUST hold updateMutex.
func (w *World) endReset(again bool) {
	w.halves++
	w.resetting = again
	w.whole.Broadcast()
}

// Unlock releases the update mutex
func (w *World) Unlock() {
	w.updateMutex.Unlock()
}

// SetLockSampling updates hold-time instrumentation for this world.
func (w *World) SetLockSampling(on bool) { w.updateMutex.SetSampling(on) }

// Update runs all systems sequentially
func (w *World) Update() {
	w.RunSafe(func() {
		w.UpdateLocked()
	})
}

// Rand returns the labeled RNG stream for a domain in the current session.
// Single seeding entry point for systems: never seed from a clock.
func (w *World) Rand(d core.Domain, label string) *vmath.FastRand {
	return w.Resources.Rand.Stream(d, label)
}

// PushEvent emits a game event carrying the ambient producer and domain tags. HOT-PATH for all systems communication
func (w *World) PushEvent(eventType event.EventType, payload any) {
	w.pushEvent(eventType, payload, event.Origin(w.origin.Load()), core.Domain(w.domain.Load()))
}

// PushEventFull emits with explicit origin and domain tags, for replay and
// transport, which restore both from a record rather than from the ambient tags
func (w *World) PushEventFull(eventType event.EventType, payload any, origin event.Origin, domain core.Domain) {
	w.pushEvent(eventType, payload, origin, domain)
}

// PushEventOrigin emits with an explicit origin tag, for producers outside any WithOrigin scope
func (w *World) PushEventOrigin(eventType event.EventType, payload any, origin event.Origin) {
	w.pushEvent(eventType, payload, origin, core.Domain(w.domain.Load()))
}

// PushLocalOrigin emits an explicitly attributed event that must never
// replicate. It is the out-of-band counterpart to PushLocal.
func (w *World) PushLocalOrigin(eventType event.EventType, payload any, origin event.Origin) {
	w.pushEvent(eventType, payload, origin, core.DomainPlayer)
}

// PushEventDomain emits with an explicit domain tag, for producers outside any WithDomain scope
func (w *World) PushEventDomain(eventType event.EventType, payload any, domain core.Domain) {
	w.pushEvent(eventType, payload, event.Origin(w.origin.Load()), domain)
}

// Map bounds may follow the local terminal only where the run's player fixed none
// and outside a shared session or replay (D-14).
func (w *World) MapSizeLocal() bool { return !w.mapFixed.Load() && !w.SessionShared() }

// FixMap latches the map as its run's player fixed it: no resize crops it, and a
// new game and a map setup of no size keep its bounds, as a shared map's are kept.
func (w *World) FixMap() { w.mapFixed.Store(true) }

// MapFixed reports the map as fixed by its run's player (FixMap).
func (w *World) MapFixed() bool { return w.mapFixed.Load() }

// SessionShared reports whether this world is, or reproduces, one shared with
// another participant: a second rostered cursor, a bound session transport, or the
// latch a reproduction adopted from its anchor.
func (w *World) SessionShared() bool {
	if w.sessionShared.Load() || w.Resources.Player.Count() > 1 {
		return true
	}
	net := w.Resources.Network
	return net != nil && net.Port != nil
}

// SessionBarrier reports whether this run's crossings pass through the playout
// barrier. It is the latch alone, not the roster: a local multi-cursor setup shares
// no artifacts with anyone, while a reproduction of a session has to defer its
// re-derived crossings by the same lead the run it reproduces did, or it applies
// them earlier than the run did and drifts by exactly that lead.
func (w *World) SessionBarrier() bool { return w.sessionShared.Load() }

// MarkSessionShared latches the world as shared. Called when a session transport is
// bound and when a run is constructed to reproduce one; never cleared, because the
// bounds a participant has already adopted outlive the link that delivered them.
func (w *World) MarkSessionShared() { w.sessionShared.Store(true) }

// Project marks this world a projection's: it re-runs ticks another world has
// already reached, so nothing in it may stop its clock short of them.
func (w *World) Project() { w.projects.Store(true) }

// Reproduces reports whether another world decides this one's ticks, as a replay's
// journal or a projection's live world does. A hold stops neither.
func (w *World) Reproduces() bool { return w.followJournal.Load() || w.projects.Load() }

// Watch makes this world a viewer's: it drives no cursor and runs each tick from
// all its session's host committed for it, so what it derives is the host's own.
// Call before the first world is installed.
func (w *World) Watch() { w.watches.Store(true) }

// Watches reports a viewer's world.
func (w *World) Watches() bool { return w.watches.Load() }

// DriveByBot makes this world a bot's run's: the next latch says so (SessionState.Bot),
// and its replay reads it there. Call before the session is first latched.
func (w *World) DriveByBot() { w.botDriven.Store(true) }

// DrivenByBot reports a bot's run as it stands, for an operator's path; simulation
// reads the latch's SessionState.Bot.
func (w *World) DrivenByBot() bool { return w.botDriven.Load() }

// TickGranted reports whether the next tick may run: any may, but a viewer's, which
// waits for its feed to close it. Caller MUST hold updateMutex.
func (w *World) TickGranted() bool {
	r := w.Resources.Network
	if r == nil {
		return true
	}
	f, ok := r.Port.(link.FollowingPort)
	return !ok || f.Ready(w.Resources.Game.State.GetGameTicks()+1)
}

// FollowsTransitions reports a world whose shared machine moves only by the
// transitions the authority committed (D-20): a live guest's, a replay's of a live
// session, or a projection's, which re-applies what its instance applied.
func (w *World) FollowsTransitions() bool {
	s := w.Session()
	return (s.Live && (!s.Coordinator() || w.followJournal.Load())) || w.projects.Load()
}

// ProposesTransitions reports the authority's live world, whose machine crosses
// each transition it takes; a reproduction of it takes them from its records.
func (w *World) ProposesTransitions() bool {
	s := w.Session()
	return s.Live && s.Coordinator() && !w.Reproduces()
}

// AsksTransitions reports a live guest that plays: its machine follows, and for a
// transition an event only this instance holds triggers, asks the authority (D-20).
// A viewer plays nothing, and a run taking its place back crosses nothing yet.
func (w *World) AsksTransitions() bool {
	s := w.Session()
	return s.Live && !s.Coordinator() && !s.Superseding && !w.Reproduces() && !w.Watches()
}

// LiveSession reports whether this world is currently sharing ticks with peers.
// A local multi-cursor setup has no transport and remains operator-controlled.
func (w *World) LiveSession() bool {
	net := w.Resources.Network
	return net != nil && net.Port != nil && net.Port.IsRunning() && net.Port.PeerCount() > 0
}

// LocalParticipant is this instance's session identity, zero when no transport is
// attached. It is the seam every owner-authored rule turns on.
func (w *World) LocalParticipant() uint32 {
	r := w.Resources.Network
	if r == nil || r.Port == nil {
		return 0
	}
	return r.ParticipantID
}

// CoordinatorParticipant is the identity the handshake always assigns to the host.
// It is the one participant every topology the session can build has a path to,
// which is what makes it the single producer of a departure crossing, and the
// authority every session starts under. Untyped: uint32 and network.PeerID carry it.
const CoordinatorParticipant = 1

// IsSessionCoordinator reports whether this instance is the one authoring the
// session now: the participant the current term names, which moves with a
// succession. Simulation reads the latched Session().Coordinator() instead.
func (w *World) IsSessionCoordinator() bool {
	r := w.Resources.Network
	if r == nil {
		return false
	}
	if held := r.Authority.Load(); held != 0 {
		return r.ParticipantID == held
	}
	return r.ParticipantID == CoordinatorParticipant
}

// SessionState is the session a world's simulation reads. The transport changes
// between ticks on its own goroutine, so a rule that turns on it reads this latch
// instead, which the journal carries and a replay adopts; operator paths keep the
// instantaneous LiveSession and IsSessionCoordinator. Peers is presentation only.
type SessionState struct {
	Live                   bool
	Participant, Authority uint32
	SeatsOnly              bool
	Peers                  uint32
	// Superseding: the cursor in this run's place is still the run's it took the
	// place back from, driven by nobody until this run's own arrival applies.
	Superseding bool
	// Bot: a bot plays this run, so the cursor it boots for itself is a bot's.
	Bot bool
	// Link is what the port's links read (LinkState), for a replay's badge alone.
	Link string
}

// Pausable reports whether this instance may pause: a solo run, or an authority
// whose every linked participant is a bot seat it holds.
func (s SessionState) Pausable() bool { return !s.Live || s.SeatsOnly }

// Coordinator reports whether this participant authors the session.
func (s SessionState) Coordinator() bool {
	return s.Participant != 0 && s.Participant == cmp.Or(s.Authority, CoordinatorParticipant)
}

// Predicting reports a world running the shared domain ahead of an authority that
// may correct it. The authority's world never is, nor a run with nobody to correct
// it: what either derives is settled at once.
func (s SessionState) Predicting() bool { return s.Live && !s.Coordinator() }

// Session is the latched session; zero before anything latched one.
func (w *World) Session() SessionState {
	if p := w.session.Load(); p != nil {
		return *p
	}
	return SessionState{}
}

// AdoptSession sets the latch without journaling it: a replay's record, or a
// written world's own identity.
func (w *World) AdoptSession(s SessionState) { w.session.Store(&s) }

// latch adopts s and, where it starts or ends a supersession, binds the roster
// again: the cursor in this run's place is its own to drive, or no longer. A run
// and its replay both come through here. Caller MUST hold updateMutex.
func (w *World) latch(s SessionState) {
	was := w.Session().Superseding
	if w.AdoptSession(s); was != s.Superseding {
		w.RebindCursorRoster(w.CaptureCursorControl())
	}
}

// Supersede sets whether the cursor in this run's place is still the run's it took
// the place back from, and latches it with the session, which journals the change.
// Caller MUST hold updateMutex.
func (w *World) Supersede(on bool) {
	if r := w.Resources.Network; r != nil {
		r.Superseding.Store(on)
		w.LatchSession()
	}
}

// TakePlace ends a supersession as this run's own arrival dispatches, which binds
// its cursor itself: latched unjournaled, since a replay's dispatch does the same.
// Caller MUST hold updateMutex.
func (w *World) TakePlace() {
	if r := w.Resources.Network; r != nil {
		r.Superseding.Store(false)
	}
	if s := w.Session(); s.Superseding {
		s.Superseding = false
		w.AdoptSession(s)
	}
}

// PredictsShared reports whether a derivation now is provisional; see Predicting.
// A viewer's is not: it derives a tick from everything the authority did.
func (w *World) PredictsShared() bool { return w.Session().Predicting() && !w.watches.Load() }

// LatchSession reads the transport into the latch and journals a change. It runs
// when a tick opens and wherever the session's transport, links or authority move,
// so nothing between ticks reads a session the journal never named; a replay takes
// it from the journal instead. Caller MUST hold updateMutex.
func (w *World) LatchSession() {
	if w.followJournal.Load() {
		return
	}
	s := SessionState{Bot: w.botDriven.Load()}
	if r := w.Resources.Network; r != nil && r.Port != nil {
		s.Participant, s.Authority = r.ParticipantID, r.Authority.Load()
		s.Live = r.Port.IsRunning() && r.Port.PeerCount() > 0
		s.SeatsOnly = s.Live && s.Coordinator() && r.SeatsOnly != nil && r.SeatsOnly()
		s.Peers, s.Link = uint32(r.Port.PeerCount()), LinkState(r.Port, s.SeatsOnly)
		s.Superseding = r.Superseding.Load()
	}
	if s == w.Session() {
		return
	}
	w.latch(s)
	if w.Resources.Event != nil && w.Resources.Event.Queue != nil {
		w.Resources.Event.Queue.Note(event.GameEvent{
			Type: event.EventSessionState, Payload: &event.SessionStatePayload{Live: s.Live, Participant: s.Participant,
				Authority: s.Authority, SeatsOnly: s.SeatsOnly, Peers: s.Peers, Superseding: s.Superseding, Bot: s.Bot, Link: s.Link},
			Origin: event.OriginSession, Domain: core.DomainPlayer,
		})
	}
}

// PushLocal emits an event that must never replicate: an owner-authored grant, or an
// effect belonging to this instance alone. Replication classifies on the domain tag,
// so tagging here is what makes the classification mechanical rather than by inspection.
func (w *World) PushLocal(eventType event.EventType, payload any) {
	w.pushEvent(eventType, payload, event.Origin(w.origin.Load()), core.DomainPlayer)
}

// PushCrossing emits a D-3 crossing: the smallest artifact by which a player
// mechanic determines a shared outcome. Stamped player, which is what separates it
// from the same type pushed by a shared system re-deriving its own copy — every
// Bus type has producers of both kinds. The journal replicates both; the wire
// carries only this one (event.OnWire).
func (w *World) PushCrossing(eventType event.EventType, payload any) {
	w.pushEvent(eventType, payload, event.Origin(w.origin.Load()), core.DomainPlayer)
}

// pushEvent is the shared emit body; trace depth is measured from here
func (w *World) pushEvent(eventType event.EventType, payload any, origin event.Origin, domain core.Domain) {
	if w.Resources.Event.Queue == nil {
		return // Not yet initialized
	}

	if l := w.Log(); l.On("push", vlog.LevelTrace) {
		l.Trace("push", vlog.LevelTrace, 4, "msg", "push", "ev", event.GetEventName(eventType))
	}
	if origin.Journaled() {
		w.FlushPointerMove()
	}

	ev := event.GameEvent{
		Type:    eventType,
		Payload: payload,
		Origin:  origin,
		Domain:  domain,
	}
	// A shared derivation raised on a predicting instance is provisional: a
	// correction can restore what it announced dead and make this instance
	// announce it again. The ledger holds the reward; the stamp is what tells the
	// consumers that would pay it to wait.
	if domain == core.DomainShared && event.Derivation(eventType) && w.PredictsShared() {
		ev.Phase = event.PhasePredicted
		w.recordPrediction(eventType, payload)
	}
	w.Resources.Event.Queue.Push(ev)
}

// PushRecord republishes one journaled record without offering it to the wire,
// reporting whether it was queued. A record is stamped where it applied, so the
// barrier deferring it again would add a second playout lead. Every crossing the
// recorded barrier applied is a record, so a replay's barrier drops its own
// re-derivations; an own one keeps its identity, as the D-18 queue settles by it.
func (w *World) PushRecord(rec event.JournalRecord, payload any) bool {
	ev, ok := w.recordEvent(rec, payload)
	if ok {
		w.Resources.Event.Queue.PushReady(ev)
	}
	return ok
}

// PushBody is PushRecord for a record the recorded run's tick body applied, a
// crossing: it waits for the next tick's body, which publishes it where the barrier
// did (EventQueue.Defer). Caller MUST hold updateMutex or drive the run.
func (w *World) PushBody(rec event.JournalRecord, payload any) {
	if ev, ok := w.recordEvent(rec, payload); ok {
		w.Resources.Event.Queue.Defer(ev)
	}
}

// recordEvent is the event a record is, or false for a note, applied here and
// never dispatched: a noted placement is a record of its own, stamped where the
// barrier released it a lead later.
func (w *World) recordEvent(rec event.JournalRecord, payload any) (event.GameEvent, bool) {
	if w.Resources.Event.Queue == nil {
		return event.GameEvent{}, false
	}
	switch p := payload.(type) {
	case *event.CursorMoveRequestPayload:
		if rec.Type == event.EventCursorPredicted {
			w.predictCursorMove(p.Entity, p.X, p.Y, p.Pointer)
			return event.GameEvent{}, false
		}
	case *event.SessionStatePayload:
		w.latch(SessionState{Live: p.Live, Participant: p.Participant, Authority: p.Authority,
			SeatsOnly: p.SeatsOnly, Peers: p.Peers, Superseding: p.Superseding, Bot: p.Bot, Link: p.Link})
		return event.GameEvent{}, false
	}
	return event.GameEvent{
		Type: rec.Type, Payload: payload, Origin: rec.Origin, Domain: rec.Domain, CrossingSeq: rec.Crossing,
	}, true
}

// notePrediction journals the D-18 prediction a placement just made, at the
// keystroke; the view and every shot from the local cursor read it before the
// placement applies. Caller MUST hold updateMutex.
func (w *World) notePrediction(e core.Entity, x, y int, pointer bool) {
	w.Resources.Event.Queue.Note(event.GameEvent{
		Type:    event.EventCursorPredicted,
		Payload: &event.CursorMoveRequestPayload{Entity: e, X: x, Y: y, Pointer: pointer},
		Origin:  event.Origin(w.origin.Load()), Domain: core.DomainPlayer,
	})
}

// CreatedCount returns total entities created this session across both domains
// Lock-free: safe from any goroutine, including the post-tick telemetry tail
func (w *World) CreatedCount() int64 {
	var n int64
	for d := range w.createdCount {
		n += w.createdCount[d].Load()
	}
	return n
}

// DestroyedCount returns total entities destroyed across both domains
func (w *World) DestroyedCount() int64 {
	var n int64
	for d := range w.destroyedCount {
		n += w.destroyedCount[d].Load()
	}
	return n
}

// CreatedCountDomain returns entities created in one domain
func (w *World) CreatedCountDomain(d core.Domain) int64 { return w.createdCount[d].Load() }

// DestroyedCountDomain returns entities destroyed in one domain
func (w *World) DestroyedCountDomain(d core.Domain) int64 { return w.destroyedCount[d].Load() }

// === Base Entities ===

// UpdateBoundsRadius recomputes ping bounds for the local cursor from mode and shield
// state. Ping is pure local view (D-13) and this instance looks through one cursor, so
// a rostered remote keeps whatever ClearBoundsRadius left it.
// Caller MUST hold updateMutex
func (w *World) UpdateBoundsRadius() {
	e := w.Resources.Player.Entity
	ping, ok := w.Components.Ping.GetPtr(e)
	if !ok {
		return
	}

	visual := w.Resources.Game.State.GetMode() == core.ModeVisual
	shield, hasShield := w.Components.Shield.GetComponent(e)
	if !visual || !hasShield || !shield.Active {
		ping.BoundsActive = false
		return
	}
	rx, ry := w.ShieldReach(&shield)
	ping.BoundsRadiusX, ping.BoundsRadiusY = rx/parameter.PingBoundFactor, ry/parameter.PingBoundFactor
	ping.BoundsActive = true
}

// ShieldReach is a shield's box half extents in whole cells: its radius in columns
// and the rows the cell aspect makes of it, none without a reach. Each stops at the
// map's size, which no cell's distance from a center on the map passes, so any
// radius a game or a peer writes converts to a bounded box.
func (w *World) ShieldReach(shield *component.ShieldComponent) (int, int) {
	if !(shield.Radius > 0) {
		return 0, 0
	}
	cfg := w.Resources.Config
	return int(min(shield.Radius, float64(cfg.MapWidth))), int(min(cfg.CellAspect.FromCircular(shield.Radius), float64(cfg.MapHeight)))
}

// ClearBoundsRadius drops one cursor's ping bounds. Paired with a local rebind:
// the departing slot stops being recomputed, so it must not keep stale bounds.
// Caller MUST hold updateMutex
func (w *World) ClearBoundsRadius(e core.Entity) {
	if ping, ok := w.Components.Ping.GetPtr(e); ok {
		ping.BoundsActive = false
	}
}

// GetPingAbsoluteBounds returns the local cursor's absolute bounds; zero when no cursor exists
func (w *World) GetPingAbsoluteBounds() PingAbsoluteBounds {
	return w.PingAbsoluteBoundsOf(w.Resources.Player.Entity)
}

// PingAbsoluteBoundsOf derives absolute bounds for one cursor from its position and
// stored radius. Keyed to the cell the cursor is on, which for this instance's own
// is the D-18 prediction: every consumer is view or input, and a motion whose step
// is measured from the bounds would accelerate away from the player's own cursor if
// the two disagreed by a playout lead.
func (w *World) PingAbsoluteBoundsOf(e core.Entity) PingAbsoluteBounds {
	pos, ok := w.CursorCell(e)
	if !ok {
		return PingAbsoluteBounds{}
	}

	ping, ok := w.Components.Ping.GetComponent(e)
	if !ok || !ping.BoundsActive {
		return PingAbsoluteBounds{Rect: position.Rect{MinX: pos.X, MaxX: pos.X, MinY: pos.Y, MaxY: pos.Y}}
	}

	config := w.Resources.Config
	return PingAbsoluteBounds{Rect: position.Rect{
		MinX: max(0, pos.X-ping.BoundsRadiusX),
		MaxX: min(config.MapWidth-1, pos.X+ping.BoundsRadiusX),
		MinY: max(0, pos.Y-ping.BoundsRadiusY),
		MaxY: min(config.MapHeight-1, pos.Y+ping.BoundsRadiusY),
	}, Active: true}
}

// === Validation ===

// ResolveFreeCell returns the nearest cell to (x, y) that the mask does not block
// Reports false when no escape route exists within half the map
func (w *World) ResolveFreeCell(x, y int, mask component.WallBlockMask) (int, int, bool) {
	cell := vmath.Point{X: x, Y: y}
	if !w.Positions.IsBlocked(cell, mask) {
		return x, y, true
	}

	config := w.Resources.Config
	maxRadius := max(config.MapWidth, config.MapHeight) / 2

	free, found := w.Positions.FindFreeFromPattern(cell, 1, 1, position.PatternCardinalFirst, 1, maxRadius, true, mask, nil)
	if !found {
		return x, y, false
	}
	return free.X, free.Y, true
}

// PushEntityFromBlocked relocates a non-cursor entity to the nearest valid position
// Cursor placement is CursorSystem-owned: resolve the cell, then emit a move request
func (w *World) PushEntityFromBlocked(entity core.Entity, mask component.WallBlockMask) (int, int, bool) {
	pos, ok := w.Positions.GetPosition(entity)
	if !ok {
		return 0, 0, false
	}

	newX, newY, found := w.ResolveFreeCell(pos.X, pos.Y, mask)
	if !found || (newX == pos.X && newY == pos.Y) {
		return pos.X, pos.Y, false
	}
	w.PlaceEntity(entity, newX, newY)
	return newX, newY, true
}

// ShiftComposite moves a composite's header and living members by (dx, dy) as one
// body, each kinetic one's sub-cell position with it, so the composite sync and the
// owner's integration carry on from where it was sent. It returns the body it moved,
// in buf's storage; a member a full cell refuses is placed again by the sync.
func (w *World) ShiftComposite(header core.Entity, dx, dy int, buf []core.Entity) []core.Entity {
	buf = append(buf[:0], header)
	if h, ok := w.Components.Header.GetComponent(header); ok {
		for _, m := range h.MemberEntries {
			if m.Entity != 0 && w.Positions.HasPosition(m.Entity) {
				buf = append(buf, m.Entity)
			}
		}
	}
	w.Positions.Shift(buf, dx, dy, nil)
	for _, e := range buf {
		if k, ok := w.Components.Kinetic.GetPtr(e); ok {
			k.PreciseX += float64(dx)
			k.PreciseY += float64(dy)
		}
	}
	return buf
}

// PlaceEntity moves a non-cursor entity to a cell with its sub-cell position: physics
// integrates from that, and left behind it would write the entity straight back.
func (w *World) PlaceEntity(entity core.Entity, x, y int) {
	w.Positions.SetPosition(entity, component.PositionComponent{X: x, Y: y})
	if k, ok := w.Components.Kinetic.GetPtr(entity); ok {
		k.PreciseX, k.PreciseY = vmath.Point{X: x, Y: y}.Center()
	}
}

// ResolveCursor validates that e names a live cursor. Commands must carry an
// explicit entity; zero is never rewritten to the local cursor.
// Caller MUST hold updateMutex
func (w *World) ResolveCursor(e core.Entity) core.Entity {
	if e == 0 || !w.Components.Cursor.HasEntity(e) {
		return 0
	}
	return e
}

// SimulatesLocally reports whether this instance owns a cursor's simulation (D-2).
// A remote cursor's owner-authored state arrives as transported values, so a local
// system that also wrote it would be a second authority for one cell.
// Caller MUST hold updateMutex
func (w *World) SimulatesLocally(e core.Entity) bool {
	c, ok := w.Components.Cursor.GetComponent(e)
	return ok && c.Control != component.ControlRemote
}

// ResolveOwnedCursor is ResolveCursor narrowed to the cursors this instance
// simulates. It is the single admission check for the D-13 owner-authored set:
// a grant naming a remote cursor resolves to zero and its writer does nothing.
// Caller MUST hold updateMutex
func (w *World) ResolveOwnedCursor(e core.Entity) core.Entity {
	if e == 0 || !w.SimulatesLocally(e) {
		return 0
	}
	return e
}

// CursorStats is what e's cells hold of its owner's last committed sync (D-13), false
// where it has none, off the map or turned Wraith. Caller MUST hold updateMutex.
func (w *World) CursorStats(e core.Entity) (component.WraithStatsComponent, bool) {
	energy, ok := w.Components.Energy.GetComponent(e)
	if !ok {
		return component.WraithStatsComponent{}, false
	}
	heat, _ := w.Components.Heat.GetComponent(e)
	combat, _ := w.Components.Combat.GetComponent(e)
	weapon, _ := w.Components.Weapon.GetComponent(e)
	return component.WraithStatsComponent{Run: w.Resources.Event.Queue.Stamp().Run, Energy: energy.Current,
		Heat: heat.Current, HitPoints: combat.HitPoints, Charges: weapon.Charges}, true
}

// CursorRecord is what the session holds of participant's cursor on slot, for its
// arrival to bring back: what its Wraith kept, else its cells, where its departure is
// still to apply or a repair brought the Wraith alone. Nil for a newcomer and for a
// cursor that held nothing. Caller MUST hold updateMutex.
func (w *World) CursorRecord(participant uint32, slot uint8) *event.CursorRecord {
	e := w.Resources.Player.Slot(slot)
	if c, ok := w.Components.Cursor.GetComponent(e); !ok || c.PeerID != participant {
		return nil
	}
	held, ok := w.Components.WraithStats.GetComponent(e)
	if !ok {
		if held, ok = w.CursorStats(e); !ok {
			return nil
		}
	}
	return &event.CursorRecord{Charges: held.Charges[:], Run: held.Run, Energy: held.Energy, Heat: held.Heat, HitPoints: held.HitPoints}
}

// LocalCursor includes this owner's predicted cell; Shared systems use stored positions.
// Caller MUST hold updateMutex.
func (w *World) LocalCursor() (component.PositionComponent, bool) {
	return w.CursorCell(w.Resources.Player.Entity)
}

// CursorCell returns the cell a producer must resolve one cursor's next placement
// from: the D-18 prediction for the cursor this instance drives, the store for any
// other. A remote cursor is never predicted — its cells arrive as transported
// values and this instance authors none of them (D-2).
// Caller MUST hold updateMutex
func (w *World) CursorCell(e core.Entity) (component.PositionComponent, bool) {
	if w.Resources.Player.IsLocal(e) {
		if pos, ok := w.Resources.Player.PredictedCell(); ok {
			return pos, true
		}
	}
	return w.Positions.GetPosition(e)
}

// AnchorCell is the cell a splash stands beside for its anchor: a body's own, or a
// materialize's header cell, as it holds no position
func (w *World) AnchorCell(e core.Entity) (component.PositionComponent, bool) {
	if pos, ok := w.Positions.GetPosition(e); ok {
		return pos, true
	}
	if m, ok := w.Components.Materialize.GetPtr(e); ok {
		return component.PositionComponent{X: m.X, Y: m.Y}, true
	}
	return component.PositionComponent{}, false
}

// Placement and its local prediction must be emitted together (D-18).
// Caller MUST hold updateMutex.
func (w *World) PushCursorMove(e core.Entity, x, y int) {
	if w.Resources.Config.Stepped() {
		return // a stepped cursor goes where its walk takes it alone
	}
	w.PushCursorWalk(e, x, y)
}

// PushCursorWalk is PushCursorMove for a stepped cursor's walk, a cell at a time.
// Caller MUST hold updateMutex.
func (w *World) PushCursorWalk(e core.Entity, x, y int) {
	if w.Resources.Config.CursorsOffMap || w.Resources.Config.CursorsFixed {
		return // no cursor has a cell to move to, or none leaves its own
	}
	if w.predictCursorMove(e, x, y, false) {
		w.notePrediction(e, x, y, false)
	}
	w.PushCrossing(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{Entity: e, X: x, Y: y})
}

// PushInputPress crosses a press of a captured input with its echo, which lights and
// sounds it on this instance at once; the crossing does so on every other instance a
// playout lead later (D-18). Caller MUST hold updateMutex.
func (w *World) PushInputPress(p *event.InputPayload) {
	w.PushLocal(event.EventInputPressEcho, p)
	w.PushCrossing(event.EventInputPressed, p)
}

// PushInputRelease is PushInputPress for the release of a held press
func (w *World) PushInputRelease(p *event.InputPayload) {
	w.PushLocal(event.EventInputReleaseEcho, p)
	w.PushCrossing(event.EventInputReleased, p)
}

// PushPointerMove is PushCursorMove for a cell the pointer named. The view moves at
// once; the placement waits for the next tick, retargeted by every later report,
// so a sweep crosses its newest cell once a tick rather than every cell it passed.
// Caller MUST hold updateMutex
func (w *World) PushPointerMove(e core.Entity, x, y int) {
	if config := w.Resources.Config; config.CursorsOffMap || config.CursorsFixed || config.Stepped() {
		return
	}
	if !w.predictCursorMove(e, x, y, true) {
		w.PushCrossing(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{Entity: e, X: x, Y: y, Pointer: true})
		return
	}
	w.notePrediction(e, x, y, true)
	w.Resources.Player.prediction.pointer = pendingPointer{x: x, y: y, origin: event.Origin(w.origin.Load()), set: true}
}

// FlushPointerMove crosses the pending pointer placement, reporting whether there
// was one. The scheduler calls it before each tick and every journaled push before
// itself, so placements keep the order they were made in and the placement is
// pushed on the input path, where a replay puts it, never from inside a dispatch.
// Caller MUST hold updateMutex
func (w *World) FlushPointerMove() bool {
	roster := w.Resources.Player
	p := roster.prediction.pointer
	if !p.set {
		return false
	}
	roster.prediction.pointer = pendingPointer{}
	w.pushEvent(event.EventCursorMoveRequest,
		&event.CursorMoveRequestPayload{Entity: roster.Entity, X: p.x, Y: p.y, Pointer: true}, p.origin, core.DomainPlayer)
	return true
}

// predictCursorMove records the cell CursorSystem.move will announce for this
// request, reporting whether it did. It clamps exactly as that handler does: a
// prediction of the requested cell rather than the applied one would never match
// its own announcement, and every request would snap.
func (w *World) predictCursorMove(e core.Entity, x, y int, pointer bool) bool {
	if !w.Resources.Player.IsLocal(e) || !w.SimulatesLocally(e) {
		return false
	}
	if _, ok := w.Positions.GetPosition(e); !ok {
		return false // move announces nothing for a cursor with no cell, so nothing reconciles
	}
	config := w.Resources.Config
	cell := component.PositionComponent{
		X: max(0, min(x, config.MapWidth-1)),
		Y: max(0, min(y, config.MapHeight-1)),
	}
	if roster := w.Resources.Player; pointer && roster.prediction.pointer.set {
		roster.Retarget(cell)
	} else {
		roster.Predict(cell)
	}
	w.FollowLocalCursor()
	return true
}

// FollowLocalCursor re-anchors the view on the cell the cursor this instance looks
// from occupies: its own, at the D-18 prediction while one is outstanding, or the one
// a viewer follows. The camera is local view state (D-14), so it follows the cell
// the renderer draws rather than the announced one a playout lead behind it.
// Caller MUST hold updateMutex
func (w *World) FollowLocalCursor() {
	if pos, ok := w.CursorCell(w.Resources.Player.Viewed()); ok {
		// A cursor that never moves is looked at from the middle of the view
		edge := w.CameraEdge()
		if w.Resources.Config.CursorsFixed {
			edge = parameter.CameraEdgeMost
		}
		w.Resources.Config.FollowCamera(pos.X, pos.Y, edge)
	}
}

// SetCameraEdge sets the percent FollowCamera keeps the cursor from the view's sides;
// the view takes it at its next follow
func (w *World) SetCameraEdge(pct int) { w.cameraEdge.Store(int32(pct)) }

func (w *World) CameraEdge() int { return int(w.cameraEdge.Load()) }

// Follow points a viewer at the cursor step slots on from the one it follows, among
// those somebody plays, or at slot itself with step zero; it reports the slot now
// followed and whether a cursor is there. Caller MUST hold updateMutex.
func (w *World) Follow(slot uint8, step int) (uint8, bool) {
	roster := w.Resources.Player
	if step != 0 {
		slot = w.nextView(slot, step)
	}
	if roster.Slot(slot) == 0 {
		return slot, false
	}
	roster.Follow(slot)
	w.FollowLocalCursor()
	return slot, true
}

// KeepView keeps a viewer looking from a cursor somebody plays: the one it follows,
// or the next slot on once that one left or its player went away. A Wraith is left
// only for one played, or with nobody playing each tick would leave it for the next.
// Caller MUST hold updateMutex.
func (w *World) KeepView() {
	slot := w.Resources.Player.ViewSlot()
	if !w.watches.Load() || w.played(slot) {
		return
	}
	if next := w.nextView(slot, 1); next != slot && (w.played(next) || w.Resources.Player.Slot(slot) == 0) {
		w.Follow(next, 0)
	}
}

// played reports a slot whose cursor somebody drives now, not a Wraith's
func (w *World) played(slot uint8) bool {
	e := w.Resources.Player.Slot(slot)
	return e != 0 && !w.Components.Wraith.HasEntity(e)
}

// DefeatDecides reports whether the defeat of cursor e decides the game: a played
// one of the roster that is a person's, or a bot's while no person holds a place,
// away or not. The session's defeat keys and a scenario's guard both ask it, so a
// bot's defeat ends no game beside a person. Caller MUST hold updateMutex.
func (w *World) DefeatDecides(e core.Entity) bool {
	c, ok := w.Components.Cursor.GetComponent(e)
	if !ok || w.Resources.Player.Slot(c.Slot) != e || !w.played(c.Slot) {
		return false
	}
	if !c.Bot {
		return true
	}
	for slot := range uint8(parameter.MaxPlayers) {
		if o, ok := w.Components.Cursor.GetComponent(w.Resources.Player.Slot(slot)); ok && !o.Bot {
			return false
		}
	}
	return true
}

// nextView is the first slot step by step from slot, around the roster, that
// somebody plays; failing one, that a Wraith holds; failing that, slot.
func (w *World) nextView(slot uint8, step int) uint8 {
	from := int(slot)
	if from >= parameter.MaxPlayers {
		from = -1 // nobody followed yet: the roster's first slot is the next one on
		if step < 0 {
			from = parameter.MaxPlayers
		}
	}
	held := slot
	for i := 1; i <= parameter.MaxPlayers; i++ {
		at := uint8(((from+step*i)%parameter.MaxPlayers + parameter.MaxPlayers) % parameter.MaxPlayers)
		switch {
		case w.played(at):
			return at
		case held == slot && w.Resources.Player.Slot(at) != 0:
			held = at
		}
	}
	return held
}

// ReconcileLocalCursor settles an announced placement against the D-18 prediction
// queue; own marks one applied from this instance's own crossing. CursorSystem calls
// it for every cursor it moves; only the local one holds predictions, and the caller
// learns nothing about them — they are read by player-domain producers and the view.
// Caller MUST hold updateMutex
func (w *World) ReconcileLocalCursor(e core.Entity, x, y int, own bool) {
	if !w.Resources.Player.IsLocal(e) {
		return
	}
	w.Resources.Player.Reconcile(component.PositionComponent{X: x, Y: y}, own)
}

// CursorSlot returns the roster slot a cursor entity occupies
func (w *World) CursorSlot(e core.Entity) (uint8, bool) {
	c, ok := w.Components.Cursor.GetComponent(e)
	if !ok || int(c.Slot) >= parameter.MaxPlayers {
		return 0, false
	}
	return c.Slot, true
}

// === Map ===

// SetupMap reconfigures map dimensions and optionally clears entities
// Respects Protection component - entities with ProtectAll survive
// Repositions cursor if outside new bounds
func (w *World) SetupMap(width, height int, clearEntities, cropOnResize, preserveLoot bool) {
	config := w.Resources.Config

	// Floored and clamped before it is recorded, not just before it is allocated. An
	// EventMapSetup payload is replicated, so these dimensions can arrive from any
	// participant; clamping here keeps Config and the grid describing one map, where
	// clamping only inside the grid would leave logic reading bounds no cell exists for.
	width, height = config.FloorMapSize(width, height)

	// Update map dimensions
	config.MapWidth = width
	config.MapHeight = height

	// Apply explicit crop behavior
	config.CropOnResize = cropOnResize

	// Grid tracks map dimensions; grow-only backing makes this cheap
	w.Positions.Resize(width, height)

	// Reset camera to origin
	config.CameraX = 0
	config.CameraY = 0

	if clearEntities {
		w.clearNonProtectedEntities(preserveLoot)
	}
	// What a shrink left past the new bounds, kept loot included, is off the map
	w.killOutOfBounds(width, height)

	// Clamp every cursor into the new bounds; CursorSystem applies and announces
	w.Components.Cursor.Each(func(e core.Entity, _ *component.CursorComponent) bool {
		pos, ok := w.Positions.GetPosition(e)
		if !ok {
			return true
		}
		x, y, _ := w.ResolveFreeCell(
			max(0, min(pos.X, width-1)), max(0, min(pos.Y, height-1)), component.WallBlockCursor)
		w.PushEvent(event.EventCursorMoveRequest, &event.CursorMoveRequestPayload{Entity: e, X: x, Y: y})
		return true
	})
}

// killOutOfBounds tags every entity outside [0, width) × [0, height) for death;
// one protected from death, the cursor among them, stays and is clamped by its owner
func (w *World) killOutOfBounds(width, height int) {
	for _, e := range w.Positions.AllEntities() {
		if prot, ok := w.Components.Protection.GetComponent(e); ok && prot.Mask&component.ProtectFromDeath != 0 {
			continue
		}
		pos, _ := w.Positions.GetPosition(e)
		if pos.X >= width || pos.Y >= height || pos.X < 0 || pos.Y < 0 {
			w.Components.Death.SetComponent(e, component.DeathComponent{})
		}
	}
}

// clearNonProtectedEntities destroys all entities except those with ProtectAll
func (w *World) clearNonProtectedEntities(preserveLoot bool) {
	// Collect entities to destroy (avoid mutation during iteration)
	var toDestroy []core.Entity

	allEntities := w.Positions.AllEntities()
	for _, e := range allEntities {
		if preserveLoot && w.Components.Loot.HasEntity(e) {
			continue
		}
		// Check protection
		if prot, ok := w.Components.Protection.GetComponent(e); ok {
			if prot.Mask == component.ProtectAll {
				continue
			}
		}
		toDestroy = append(toDestroy, e)
	}

	w.removeEntitiesBatch(toDestroy)

	for _, e := range toDestroy {
		w.destroyedCount[e.Domain()].Add(1)
	}
}

// === Debug ===

// DebugPrint prints a message in status bar via meta system
func (w *World) DebugPrint(msg string) {
	w.PushLocal(event.EventMetaStatusMessageRequest, &event.MetaStatusMessagePayload{Message: msg})
}
