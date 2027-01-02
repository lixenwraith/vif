package system

import (
	"cmp"
	"encoding/binary"
	"maps"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/parameter"
	network "github.com/lixenwraith/vif/pkg/network/session"
	"github.com/lixenwraith/vmath"
)

// boundsBatch is one peer's committed epoch carrying n artifacts that all apply at
// applyTick, as a guest receives it from the authority.
// The payload is real: every frame these tests schedule must be one applyDue would
// try to decode, or a cap that only ever held malformed frames would prove nothing.
func boundsBatch(t *testing.T, source uint32, produced, applyTick uint64, n, pad int) []byte {
	t.Helper()
	frames := make([]event.ScheduledWireFrame, 0, n)
	for i := range n {
		frames = append(frames, event.ScheduledWireFrame{
			Frame: event.WireFrame{
				Event:   event.EventGoldJumpRequest,
				Domain:  core.DomainPlayer,
				Payload: []byte(strings.Repeat("x", pad)),
				Seq:     produced*uint64(n) + uint64(i+1), // one producer's sequences never repeat
			},
			ApplyTick: applyTick,
		})
	}
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1,
		Frames: frames, Source: source, ProducedTick: produced, Committed: true,
	})
	if err != nil {
		t.Fatalf("encode batch: %v", err)
	}
	return body
}

func boundsSystem(t *testing.T) *NetworkSystem {
	t.Helper()
	event.EnsureRegistry() // payload frames need prototypes whichever test runs first
	w := engine.NewWorld()
	engine.NewGameContextWithClock(w, 40, 24, engine.NewManualClock())
	s := ready(NewNetworkSystem(w)).(*NetworkSystem)
	return s
}

func scheduledCount(s *NetworkSystem) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.scheduled)
}

// TestTheScheduleRefusesATickItWillNotReach: the schedule keeps what is not yet due,
// so an apply tick beyond anything this run reaches is a reservation nothing retires.
// The window admits a fresh join, the largest gap two participants hold, and refuses
// the tick that is only a number.
func TestTheScheduleRefusesATickItWillNotReach(t *testing.T) {
	t.Parallel()
	s := boundsSystem(t)

	inside := uint64(parameter.NetworkApplyWindowTicks)
	s.scheduleCrossings(1, boundsBatch(t, 2, 1, inside, 3, 0))
	if got := scheduledCount(s); got != 3 {
		t.Fatalf("artifacts inside the window scheduled = %d, want 3", got)
	}

	// A frame past the horizon inside a batch that is not: the apply tick is per
	// frame and is not derived from the epoch's.
	s.scheduleCrossings(1, boundsBatch(t, 2, 2, inside+1, 4, 0))
	if got := scheduledCount(s); got != 3 {
		t.Fatalf("a frame past the horizon was scheduled: held %d, want 3", got)
	}
	if s.statRefusedTick.Load() == 0 {
		t.Fatal("a refused apply tick was not counted")
	}
}

// TestTheTopParticipantIdentityIsAdmitted: the coordinator hands out 1..MaxPlayers+1,
// so every array indexed by identity has room for the top of that range, a full
// roster's last guest on a dedicated host: where its copies apply, and where its raw
// epochs are committed and passed on by the link it is named behind.
func TestTheTopParticipantIdentityIsAdmitted(t *testing.T) {
	t.Parallel()
	s := boundsSystem(t)
	top := uint32(parameter.MaxPlayers + 1)

	s.scheduleCrossings(1, boundsBatch(t, top, 1, 2, 3, 0))
	if got := scheduledCount(s); got != 3 {
		t.Fatalf("participant %d had %d of its 3 artifacts scheduled", top, got)
	}
	for _, local := range []uint32{1, 2} {
		port := &linkedPort{peers: []uint32{1, 3}[2-local:]}
		s := sessionSystem(t, local, 100, port)
		s.Carry(3)
		s.CarriedOn(top, 3)
		s.scheduleCrossings(3, rawBatch(t, top, 100))
		if on := s.Carrier(top); on != 3 || !slices.Equal(sourcesOf(port), []uint32{top}) {
			t.Fatalf("at %d participant %d is carried on link %d and epochs of %v went on, want link 3 and one of its", local, top, on, sourcesOf(port))
		}
	}
}

// TestADepartureFromPastTheRosterLeavesNoCursor: the slot a departure names is a byte off
// the wire, so one past the roster's, of a participant whose arrival the same tick applies,
// has no cursor to wait in: its participant is gone for good, and the instance goes on.
func TestADepartureFromPastTheRosterLeavesNoCursor(t *testing.T) {
	t.Parallel()
	const id = 5
	s := sessionSystem(t, 2, 100, &linkedPort{peers: []uint32{1}})
	var final bool
	s.world.Resources.Network.OnDeparture = func(_ uint32, gone bool) bool { final = gone; return false }
	change := func(seq uint64, et event.EventType, payload any) event.ScheduledWireFrame {
		return event.ScheduledWireFrame{Frame: mustFrame(t, event.GameEvent{Type: et, Payload: payload, Domain: core.DomainPlayer}, seq), ApplyTick: 102}
	}
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: 1, ProducedTick: 100, Committed: true, Frames: []event.ScheduledWireFrame{
		change(1, event.EventParticipantJoined, &event.ParticipantJoinedPayload{Participant: id, Slot: id - 1}),
		change(2, event.EventParticipantDeparted, &event.ParticipantDepartedPayload{Participant: id, Slot: parameter.MaxPlayers}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	s.scheduleCrossings(1, body)
	s.applyDue(102)
	for _, ev := range slices.Clone(s.world.Resources.Event.Queue.Consume()) { // the queue reuses the slice
		s.HandleEvent(ev)
	}
	if !s.departed[id] || !final {
		t.Fatalf("the participant departed %t, for good %t; want both", s.departed[id], final)
	}
}

// TestAnEpochFromBeyondTheHorizonDoesNotPoisonItsSource: the forward window comes
// before the epoch window, which takes any tick above a source's newest, so an epoch
// near the end of the range leaves that where it was: a committed copy where it applies
// and a raw one at a relay.
func TestAnEpochFromBeyondTheHorizonDoesNotPoisonItsSource(t *testing.T) {
	t.Parallel()
	s := boundsSystem(t)

	s.scheduleCrossings(1, boundsBatch(t, 2, 1<<62, 1<<62, 1, 0))
	if got := scheduledCount(s); got != 0 {
		t.Fatalf("an epoch from beyond the horizon scheduled %d artifacts", got)
	}

	// The source is still usable, which is the whole point.
	s.scheduleCrossings(1, boundsBatch(t, 2, 1, 2, 2, 0))
	if got := scheduledCount(s); got != 2 {
		t.Fatalf("ordinary artifacts after a refused epoch scheduled = %d, want 2", got)
	}

	port := &linkedPort{peers: []uint32{1, 3}}
	relay := sessionSystem(t, 2, 100, port)
	relay.Carry(3)
	relay.scheduleCrossings(3, rawBatch(t, 3, 1<<62))
	if got := relay.statRefusedTick.Load(); len(port.sent) != 0 || got != 1 {
		t.Fatalf("a relay passed on %d raw epochs from beyond the horizon and counted %d, want none and one", len(port.sent), got)
	}
	relay.scheduleCrossings(3, rawBatch(t, 3, 100))
	if len(port.sent) != 1 {
		t.Fatalf("a relay passed on %d of its source's ordinary epochs after a refused one, want 1", len(port.sent))
	}
}

// TestTheScheduleIsBoundedByCountAndByBytes: a peer can spend the schedule either way, by
// many small artifacts or by few large ones. Each source fills a share of its own and no
// other's, and the shares of the players a session seats are the whole: with those full one
// more identity finds no room.
func TestTheScheduleIsBoundedByCountAndByBytes(t *testing.T) {
	t.Parallel()
	const epochs = 8
	for _, tc := range []struct {
		by             string
		artifacts, pad int
		share          int
	}{
		{"count", 128, 0, parameter.NetworkScheduledPerSource},
		{"bytes", 8, 8 << 10, parameter.NetworkScheduledBytes / parameter.MaxPlayers >> 13},
	} {
		s := boundsSystem(t)
		for n := range parameter.MaxPlayers + 1 {
			held, room := scheduledCount(s), tc.share
			if n == parameter.MaxPlayers {
				room = 0
			}
			for epoch := range uint64(epochs) {
				s.scheduleCrossings(1, boundsBatch(t, uint32(n+1), epoch+1, 10, tc.artifacts, tc.pad))
			}
			if got := scheduledCount(s) - held; got != room {
				t.Fatalf("by %s, source %d has %d of its %d artifacts scheduled beside %d of the others', want %d",
					tc.by, n+1, got, epochs*tc.artifacts, held, room)
			}
		}
		if got, want := s.statScheduleFull.Load(), int64(epochs*tc.artifacts*(parameter.MaxPlayers+1)-scheduledCount(s)); got != want {
			t.Fatalf("by %s, %d artifacts were counted turned away, want %d", tc.by, got, want)
		}
	}
}

// TestDrainingTheScheduleReturnsItsBudget pins the accounting. A ceiling that only
// ever rose would stop a session that had done nothing wrong.
func TestDrainingTheScheduleReturnsItsBudget(t *testing.T) {
	t.Parallel()
	s := boundsSystem(t)

	s.scheduleCrossings(1, boundsBatch(t, 2, 1, 4, 6, 1<<10))
	s.mu.Lock()
	before := s.scheduledBytes
	s.mu.Unlock()
	if before == 0 {
		t.Fatal("scheduling recorded no bytes")
	}

	s.applyDue(4)
	s.mu.Lock()
	after, held := s.scheduledBytes, len(s.scheduled)
	s.mu.Unlock()
	if held != 0 || after != 0 {
		t.Fatalf("after draining every due artifact: %d held, %d bytes; want 0 and 0", held, after)
	}
}

// TestAnInstanceBehindAppliesASourcesShareATick: overdue copies of one source apply
// a tick's share at a time, oldest first, and those that wait stay in the order
// their source made them, ahead of what is not yet due, and in the schedule's budget.
func TestAnInstanceBehindAppliesASourcesShareATick(t *testing.T) {
	t.Parallel()
	const share, pad = parameter.NetworkScheduledPerTick, 8
	s := boundsSystem(t)
	for _, tick := range []uint64{4, 5, 6, 20} {
		s.scheduleCrossings(1, boundsBatch(t, 2, tick, tick, share, pad))
	}
	for i, c := range []struct{ tick, oldest uint64 }{{6, 5}, {7, 6}, {8, 20}} {
		s.applyDue(c.tick)
		s.mu.Lock()
		held, bytes := slices.Clone(s.scheduled), s.scheduledBytes
		s.mu.Unlock()
		if want := (3 - i) * share; len(held) != want || bytes != want*pad {
			t.Fatalf("after tick %d the schedule holds %d of the source's crossings in %d bytes, want %d in %d",
				c.tick, len(held), bytes, want, want*pad)
		}
		ordered := slices.IsSortedFunc(held, func(a, b barrierArtifact) int { return cmp.Compare(a.frame.Seq, b.frame.Seq) })
		if oldest := held[0].applyTick; !ordered || oldest != c.oldest {
			t.Fatalf("after tick %d the oldest crossing waiting is tick %d's (in order %t), want tick %d's",
				c.tick, oldest, ordered, c.oldest)
		}
	}
}

// TestWhatIsDueAtOneTickAppliesInOneOrder: whatever order epochs come in, what a tick
// finds due applies by its apply tick, then its source, then its source's sequence, which
// is what has every instance apply it alike.
func TestWhatIsDueAtOneTickAppliesInOneOrder(t *testing.T) {
	t.Parallel()
	type due struct {
		tick, seq uint64
		source    uint32
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 20 {
		s := boundsSystem(t)
		var bodies [][]byte
		var want []due
		for source := uint32(2); source <= 5; source++ {
			for produced := uint64(1); produced <= 3; produced++ {
				at := 4 + rng.Uint64N(3) // a source's later epoch may be due before its earlier one
				bodies = append(bodies, boundsBatch(t, source, produced, at, 2, 0))
				want = append(want, due{at, 2*produced + 1, source}, due{at, 2*produced + 2, source})
			}
		}
		slices.SortFunc(want, func(a, b due) int {
			return cmp.Or(cmp.Compare(a.tick, b.tick), cmp.Compare(a.source, b.source), cmp.Compare(a.seq, b.seq))
		})
		rng.Shuffle(len(bodies), func(i, j int) { bodies[i], bodies[j] = bodies[j], bodies[i] })
		for _, body := range bodies {
			s.scheduleCrossings(1, body)
		}
		s.applyDue(6)
		var got []due
		for _, a := range s.applied {
			got = append(got, due{a.applyTick, a.frame.Seq, a.source})
		}
		if pushed := len(s.world.Resources.Event.Queue.Consume()); !slices.Equal(got, want) || pushed != len(want) {
			t.Fatalf("%d of %d crossings due were applied, in the order %v, want %v", pushed, len(want), got, want)
		}
	}
}

// TestAWindowAdmitsEachNumberOnceWithinItsWidth: a number is taken once however
// far it lags the newest within the width, across the words of the backlog and
// whatever came between, and one further behind is refused as unknowable rather than
// taken again: as a set of every number taken answers, at both widths a caller names.
func TestAWindowAdmitsEachNumberOnceWithinItsWidth(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(3, 4))
	for _, width := range []uint64{parameter.NetworkEpochWindow, parameter.NetworkSequenceWindow} {
		var w window
		var newest uint64
		took := map[uint64]bool{}
		knows := func(n uint64) bool { return n != 0 && n+width >= newest }
		for step := range 60000 {
			var n uint64
			switch draw := rng.Uint64N(128); {
			case draw == 0: // a jump, past the whole backlog at times
				n = newest + rng.Uint64N(3*width)
			case draw < 48: // the next few
				n = newest + rng.Uint64N(4)
			case draw < 64: // either side of the width's edge
				n = newest - min(newest, width-1+rng.Uint64N(3))
			default: // some way behind
				n = newest - min(newest, rng.Uint64N(width))
			}
			if got, want := w.has(n, width), took[n] && knows(n); got != want {
				t.Fatalf("width %d, step %d: has(%d) = %t with %d the newest, want %t", width, step, n, got, newest, want)
			}
			want := knows(n) && !took[n]
			if got := w.admit(n, width); got != want {
				t.Fatalf("width %d, step %d: admit(%d) = %t with %d the newest, want %t", width, step, n, got, newest, want)
			}
			if want {
				took[n], newest = true, max(newest, n)
			}
			if w.newest() != newest {
				t.Fatalf("width %d, step %d: the newest reads %d, want %d", width, step, w.newest(), newest)
			}
		}
	}
}

// crossedScenario moves its machine by the two crossings no system takes, and by a local
// event, which a peer's player may ask a transition for.
const crossedScenario = `
[regions.main]
initial = "Quiet"
[states.Quiet]
transitions = [
	{ trigger = "EventEmberSpent", target = "Stirred" },
	{ trigger = "EventSquareHit", target = "Stirred" },
	{ trigger = "EventMusicStart", target = "Stirred" },
]
[states.Stirred]
transitions = [{ trigger = "Tick", target = "Quiet" }]
`

// crossedWorld is a participant's world in a session participant 1 authors: participants
// 1 to 3 hold a cursor each, in slot order, and bodies stand for a crossing to act on.
type crossedWorld struct {
	*NetworkSystem
	ctx   *engine.GameContext
	sched *engine.Scheduler
	takes map[event.EventType]bool // what a system here, or the scheduler, handles
	seq   uint64
}

// newCrossedWorld runs local's world by a scheduler over every system of the package but
// the sounds', which no crossing steers: what a crossing derives reaches them all, in the
// order the game's own systems hear it in.
func newCrossedWorld(t testing.TB, local uint32) *crossedWorld {
	t.Helper()
	event.EnsureRegistry()
	w := engine.NewWorld()
	c := &crossedWorld{ctx: engine.NewGameContextWithClock(w, 82, 43, engine.NewManualClock()), takes: map[event.EventType]bool{}}
	parse := func(doc string) map[string]any {
		out, err := toml.NewParser([]byte(doc)).Parse()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	set, err := CompileBehaviors(map[string]map[string]any{"warden": parse(wardenProgram)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Resources.Behaviors = set.Prototypes()
	w.Resources.Network = engine.NewNetworkResource(&linkedPort{peers: []uint32{3 - local}})
	w.Resources.Network.ParticipantID = local
	c.NetworkSystem = NewNetworkSystem(w).(*NetworkSystem)
	systems := []engine.System{c.NetworkSystem, NewMetaSystem(c.ctx), NewBehaviorSystem(w, set)}
	for _, construct := range []func(*engine.World) engine.System{
		NewAdaptationSystem, NewBoostSystem, NewBulletSystem, NewButtonSystem, NewCameraSystem, NewCombatSystem,
		NewCompositeSystem, NewCursorSystem, NewDeathSystem, NewDevourerSystem, NewDrainSystem, NewEnergySystem,
		NewEnvironmentSystem, NewExplosionSystem, NewEyeSystem, NewFadeoutSystem, NewFlashSystem, NewFuseSystem,
		NewGatewaySystem, NewGeneticSystem, NewGlyphSystem, NewGoldSystem, NewHeatSystem, NewKrakenSystem,
		NewLightningSystem, NewLootSystem, NewMarkerSystem, NewMaterializeSystem, NewMissileSystem,
		NewMotionMarkerSystem, NewMountSystem, NewNavigationSystem, NewNuggetSystem, NewParticleSystem,
		NewPickupSystem, NewPulseSystem, NewPylonSystem, NewQuasarSystem, NewShieldSystem, NewSnakeSystem,
		NewSoftCollisionSystem, NewSpiritSystem, NewSplashSystem, NewSquareSystem, NewStormSystem, NewSwarmSystem,
		NewTimerSystem, NewTowerSystem, NewTransientSystem, NewTypingSystem, NewWallSystem, NewWeaponSystem,
	} {
		systems = append(systems, construct(w))
	}
	for _, s := range systems {
		w.AddSystem(s, engine.SystemProfile{})
	}
	if err := w.InitSystems(); err != nil {
		t.Fatal(err)
	}
	c.sched, _ = engine.NewScheduler(w, c.ctx.TimeCtl, parameter.GameUpdateInterval, nil)
	handlers := []event.Handler{c.sched}
	for _, s := range w.Systems() {
		if h, ok := s.(event.Handler); ok {
			c.sched.RegisterEventHandler(h)
			handlers = append(handlers, h)
		}
	}
	for _, h := range handlers {
		for _, et := range h.EventTypes() {
			c.takes[et] = true
		}
	}
	if err := c.sched.LoadScenario(parse(crossedScenario), func(m *fsm.Machine[*engine.World]) {
		m.RegisterAction("ReconcileSystems", fsm.Payload[struct{}], func(*engine.World, *struct{}) {})
	}); err != nil {
		t.Fatal(err)
	}
	for id := uint32(1); id <= 3; id++ {
		at := &event.CursorSpawnRequestPayload{X: 10 * int(id), Y: 10, Slot: uint8(id - 1), Control: uint8(component.ControlRemote), PeerID: id}
		if id == local {
			at.Control = uint8(component.ControlLocal)
		}
		c.ctx.PushEventOrigin(event.EventCursorSpawnRequest, at, event.OriginSystem)
	}
	c.ctx.PushEventOrigin(event.EventGoldSpawnRequest, nil, event.OriginSystem)
	c.ctx.PushEventOrigin(event.EventBehaviorSpawnRequest, &event.BehaviorSpawnRequestPayload{Program: "warden", X: 40, Y: 20}, event.OriginSystem)
	c.ctx.PushEventOrigin(event.EventSwarmSpawnRequest, &event.SwarmSpawnRequestPayload{X: 60, Y: 30}, event.OriginSystem)
	c.sched.Settle()
	c.sched.RunTicks(2)
	return c
}

// tick runs n ticks, a hold a crossing left let go ahead of each, and fails the test where
// the run neither completes one nor starts over.
func (c *crossedWorld) tick(t *testing.T, n int) {
	t.Helper()
	for range n {
		c.world.RunSafe(func() { c.ctx.Hold(false) })
		run, at := c.localRun(), c.localTick()
		if c.sched.RunTicks(1); c.localRun() == run && c.localTick() == at {
			t.Fatalf("the world stands at tick %d", at)
		}
	}
}

// tagOf is the tag a type's producer stamps on what it crosses
func tagOf(et event.EventType) core.Domain {
	if event.ClassOf(et) == event.ClassStamped {
		return core.DomainShared
	}
	return core.DomainPlayer
}

// admits reports whether source's crossing would apply to the world as it stands.
func (c *crossedWorld) admits(et event.EventType, source uint32, payload any) (taken bool) {
	c.world.RunSafe(func() { taken = c.admissibleFromSource(et, tagOf(et), payload, source, source == 1) })
	return taken
}

// member is a body of the store's kind and its first member.
func (c *crossedWorld) member(body core.Entity) core.Entity {
	h, _ := c.world.Components.Header.GetComponent(body)
	return h.MemberEntries[0].Entity
}

// goldHeader is the header of the gold sequence standing.
func (c *crossedWorld) goldHeader() core.Entity {
	m, _ := c.world.Components.Member.GetComponent(c.world.Components.Gold.Entities()[0])
	return m.HeaderEntity
}

// passed is a Shared entity no longer standing, as one that died inside a crossing's lead.
func (c *crossedWorld) passed() core.Entity {
	e := c.world.CreateEntity(core.DomainShared)
	c.world.DestroyEntity(e)
	return e
}

// cross has source's crossing heard and run into the tick it applies at, and fails the test
// unless it was dispatched there or refused and counted, once.
func (c *crossedWorld) cross(t *testing.T, et event.EventType, source uint32, payload []byte) {
	t.Helper()
	tag, local, at := tagOf(et), c.participantID(), c.localTick()+1
	c.seq++
	body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: source, Run: c.localRun(), ProducedTick: at, Committed: local != 1 && source != 1,
		Frames: []event.ScheduledWireFrame{{Frame: event.WireFrame{Event: et, Domain: tag, Payload: payload, Seq: c.seq}, ApplyTick: at}}})
	if err != nil {
		t.Fatal(err)
	}
	applied, before := 0, c.statForged.Load()+c.statDrop.Load()
	c.sched.SetDispatchTap(func(ev event.GameEvent) {
		if ev.Type == et && ev.Origin == event.OriginNetwork {
			applied++
		}
	})
	c.world.RunSafe(func() { c.scheduleCrossings(3-local, body) })
	c.tick(t, 1)
	c.sched.SetDispatchTap(nil)
	refused := max(0, c.statForged.Load()+c.statDrop.Load()-before) // a new game counts from zero
	if applied+int(refused) != 1 {
		t.Fatalf("%s from %d was applied %d times and refused %d, want one of them once", event.GetEventName(et), source, applied, refused)
	}
}

// TestACrossedDeathEndsOneGoldMember: a participant's death batch is a drain's, one gold
// member with a flash, or one gone since; whatever else it names, or how, is refused.
func TestACrossedDeathEndsOneGoldMember(t *testing.T) {
	t.Parallel()
	c := newCrossedWorld(t, 1)
	gold := c.world.Components.Gold.Entities()[:2]
	swarm := c.world.Components.Swarm.Entities()[0]
	batch := func(effect component.DeathEffect, entities ...core.Entity) *event.DeathRequestPayload {
		return &event.DeathRequestPayload{Entities: entities, Effect: effect}
	}
	for name, p := range map[string]*event.DeathRequestPayload{
		"a gold member": batch(component.DeathFlash, gold[0]), "one gone since": batch(component.DeathFlash, c.passed()),
	} {
		if !c.admits(event.EventDeathBatch, 2, p) {
			t.Errorf("%s was refused", name)
		}
	}
	dusted := batch(component.DeathFlash, gold[0])
	dusted.Behavior = component.ParticleDust
	for name, p := range map[string]*event.DeathRequestPayload{
		"a swarm": batch(component.DeathFlash, swarm), "a swarm's member": batch(component.DeathFlash, c.member(swarm)),
		"a cursor": batch(component.DeathFlash, c.world.Resources.Player.Slot(0)), "the sequence's header": batch(component.DeathFlash, c.goldHeader()),
		"a number of the player domain": batch(component.DeathFlash, core.MakeEntity(core.DomainPlayer, 1<<40)),
		"two members":                   batch(component.DeathFlash, gold...), "none": batch(component.DeathFlash),
		"a member silently": batch(component.DeathSilent, gold[0]), "a member into dust": dusted,
	} {
		if c.admits(event.EventDeathBatch, 2, p) {
			t.Errorf("a batch of %s was taken", name)
		}
	}
	if c.admits(event.EventDeathBatch, 4, batch(component.DeathFlash, gold[0])) {
		t.Error("a batch was taken from a participant that plays no cursor, which has no drain")
	}
}

// TestACrossedHealIsADrainsWorth: a participant's heal feeds a swarm or a quasar, or one
// gone since, no more than a drain holds.
func TestACrossedHealIsADrainsWorth(t *testing.T) {
	t.Parallel()
	c := newCrossedWorld(t, 1)
	c.ctx.PushEventOrigin(event.EventQuasarSpawnRequest, &event.QuasarSpawnRequestPayload{X: 20, Y: 30}, event.OriginSystem)
	c.sched.Settle()
	swarm, quasar := c.world.Components.Swarm.Entities()[0], c.world.Components.Quasar.Entities()[0]
	const most = parameter.CombatInitialHPDrain
	for _, tc := range []struct {
		name   string
		target core.Entity
		amount int
		taken  bool
	}{
		{"a swarm", swarm, most, true}, {"a quasar", quasar, 1, true}, {"one gone since", c.passed(), most, true},
		{"more than a drain holds", swarm, most + 1, false}, {"nothing", swarm, 0, false}, {"harm", swarm, -1, false},
		{"another species", c.world.Components.Behavior.Entities()[0], most, false}, {"a swarm's member", c.member(swarm), most, false},
		{"a cursor", c.world.Resources.Player.Slot(1), most, false},
		{"a number of the player domain", core.MakeEntity(core.DomainPlayer, 1<<40), most, false},
	} {
		if got := c.admits(event.EventCombatHealRequest, 2, &event.CombatHealRequestPayload{TargetEntity: tc.target, Amount: tc.amount}); got != tc.taken {
			t.Errorf("a heal of %s was taken %t, want %t", tc.name, got, tc.taken)
		}
	}
}

// TestACrossedHitLandsOnABodyThroughItsOwnMembers: a participant's hit, over an area or
// not, strikes a body its weapons may through that body or members of it, each once, or
// what died since; one naming a cursor, the tower or another body's member is refused.
func TestACrossedHitLandsOnABodyThroughItsOwnMembers(t *testing.T) {
	t.Parallel()
	c := newCrossedWorld(t, 1)
	c.ctx.PushEventOrigin(event.EventTowerSpawnRequest, &event.TowerSpawnRequestPayload{X: 20, Y: 30}, event.OriginSystem)
	c.sched.Settle()
	own, swarm, warden := c.world.Resources.Player.Slot(1), c.world.Components.Swarm.Entities()[0], c.world.Components.Behavior.Entities()[0]
	tower, passed := c.world.Components.Tower.Entities()[0], c.passed()
	of := c.member(swarm)
	for _, tc := range []struct {
		name        string
		target, hit core.Entity
		taken       bool
	}{
		{"a swarm by its member", swarm, of, true}, {"a swarm by itself", swarm, swarm, true},
		{"a member gone since", swarm, passed, true}, {"a body gone since", passed, passed, true},
		{"a swarm by another body's member", swarm, c.member(warden), false}, {"a swarm by a cursor", swarm, own, false},
		{"its own cursor", own, own, false}, {"another's cursor", c.world.Resources.Player.Slot(2), swarm, false},
		{"the tower", tower, c.member(tower), false},
		{"a number of the player domain", core.MakeEntity(core.DomainPlayer, 1<<40), core.MakeEntity(core.DomainPlayer, 1<<40), false},
		{"a swarm by a number of the player domain", swarm, core.MakeEntity(core.DomainPlayer, 1<<40), false},
	} {
		direct := &event.CombatAttackDirectRequestPayload{OwnerEntity: own, OriginEntity: own, TargetEntity: tc.target, HitEntity: tc.hit}
		if got := c.admits(event.EventCombatAttackDirectRequest, 2, direct); got != tc.taken {
			t.Errorf("a hit on %s was taken %t, want %t", tc.name, got, tc.taken)
		}
		area := &event.CombatAttackAreaRequestPayload{AttackType: component.CombatAttackShield, OwnerEntity: own, OriginEntity: own,
			TargetEntity: tc.target, HitEntities: []core.Entity{tc.hit}}
		if got := c.admits(event.EventCombatAttackAreaCrossingRequest, 2, area); got != tc.taken {
			t.Errorf("a hit over %s was taken %t, want %t", tc.name, got, tc.taken)
		}
	}
	over := func(family component.CombatAttackType, hits ...core.Entity) bool {
		return c.admits(event.EventCombatAttackAreaCrossingRequest, 2, &event.CombatAttackAreaRequestPayload{
			AttackType: family, OwnerEntity: own, OriginEntity: own, TargetEntity: swarm, HitEntities: hits})
	}
	if over(component.CombatAttackShield, of, of) {
		t.Error("a hit counting one member twice was taken")
	}
	crowd := make([]core.Entity, c.world.Resources.Config.MapWidth*c.world.Resources.Config.MapHeight+1)
	for i := range crowd {
		crowd[i] = core.MakeEntity(core.DomainShared, 1<<40+uint64(i))
	}
	if over(component.CombatAttackShield, crowd...) || !over(component.CombatAttackShield, crowd[1:]...) {
		t.Error("the members of a hit are not held to the cells of the map")
	}
	for family := range component.CombatAttackTypeCount {
		lands := family == component.CombatAttackShield || family == component.CombatAttackRay ||
			family == component.CombatAttackBlade || family == component.CombatAttackSweep
		if got := over(family, of); got != lands {
			t.Errorf("a hit of the %s family over an area was taken %t, want %t", component.CombatAttackNames[family], got, lands)
		}
	}
}

// TestAnOwnCrossingRefusedLeavesNoHoleInItsFence: a crossing of this instance's own that
// its rule refuses where it applies, as a hit on a number a correction gave a cursor, is
// one its fence passes, as every later one waits behind it. A peer's refused is none of its.
func TestAnOwnCrossingRefusedLeavesNoHoleInItsFence(t *testing.T) {
	t.Parallel()
	c := newCrossedWorld(t, 2)
	own, cursor := c.world.Resources.Player.Slot(1), c.world.Resources.Player.Slot(2)
	peers, _ := event.NewWireFrame(event.GameEvent{Type: event.EventCombatAttackDirectRequest,
		Payload: &event.CombatAttackDirectRequestPayload{OwnerEntity: cursor, OriginEntity: cursor, TargetEntity: own, HitEntity: own}})
	c.cross(t, event.EventCombatAttackDirectRequest, 3, peers.Payload)
	if fence, refused := c.AppliedCrossingFences().Seq(2), c.statForged.Load(); fence != 0 || refused != 1 {
		t.Fatalf("a peer's crossing, refused %d time(s), moved the local fence to %d, want one and none", refused, fence)
	}
	for _, ev := range []event.GameEvent{
		{Type: event.EventCombatAttackDirectRequest, Payload: &event.CombatAttackDirectRequestPayload{OwnerEntity: own, OriginEntity: own, TargetEntity: cursor, HitEntity: cursor}},
		{Type: event.EventCursorMoveRequest, Payload: &event.CursorMoveRequestPayload{Entity: own, X: 12, Y: 12}},
	} {
		ev.Domain = tagOf(ev.Type)
		c.world.RunSafe(func() { c.schedule(ev) })
	}
	c.tick(t, 2*parameter.NetworkBarrierDelayTicks)
	if fence := c.AppliedCrossingFences().Seq(2); fence != c.crossSeq || c.statForged.Load() != 2 {
		t.Errorf("with %d own crossings refused the fence stands at %d of %d, want it past the one", c.statForged.Load()-1, fence, c.crossSeq)
	}
}

// TestACrossingReachesNoBodyItsTickMakes: a crossing naming a number nothing stands under
// is one its producer may send, and reaches nothing where one ahead of it in its tick makes
// a body there, on its producer's own instance as on every other.
func TestACrossingReachesNoBodyItsTickMakes(t *testing.T) {
	t.Parallel()
	for name, naming := range map[string]func(core.Entity) (event.EventType, any){
		"a death": func(e core.Entity) (event.EventType, any) {
			return event.EventDeathBatch, &event.DeathRequestPayload{Entities: []core.Entity{e}, Effect: component.DeathFlash}
		},
		"a heal": func(e core.Entity) (event.EventType, any) {
			return event.EventCombatHealRequest, &event.CombatHealRequestPayload{TargetEntity: e, Amount: 1}
		},
		"an own death":                    nil,
		"an own death, in its projection": nil,
	} {
		c := newCrossedWorld(t, 2)
		produced, next := c.localTick()+1, c.passed().ID()+1
		at := produced
		hear := func(source uint32, frames ...event.ScheduledWireFrame) {
			body, err := event.EncodeWireBatch(event.WireBatch{Term: 1, Authority: 1, Source: source, Run: c.localRun(), ProducedTick: produced, Committed: source != 1, Frames: frames})
			if err != nil {
				t.Fatal(err)
			}
			c.world.RunSafe(func() { c.scheduleCrossings(1, body) })
		}
		made := func(et event.EventType, payload any, seq uint64) event.ScheduledWireFrame {
			frame, _ := event.NewWireFrame(event.GameEvent{Type: et, Payload: payload})
			frame.Domain, frame.Seq = tagOf(et), seq
			return event.ScheduledWireFrame{Frame: frame, ApplyTick: at}
		}
		const named = 24
		var frames []event.ScheduledWireFrame
		for i := range uint64(named) {
			e := core.MakeEntity(core.DomainShared, next+i)
			if naming == nil {
				c.world.RunSafe(func() {
					c.schedule(event.GameEvent{Type: event.EventDeathBatch, Domain: tagOf(event.EventDeathBatch),
						Payload: &event.DeathRequestPayload{Entities: []core.Entity{e}, Effect: component.DeathFlash}})
				})
				at = c.lastApplyTick
				continue
			}
			et, payload := naming(e)
			frames = append(frames, made(et, payload, i+1))
		}
		spawns := made(event.EventBehaviorSpawnRequest, &event.BehaviorSpawnRequestPayload{Program: "warden", X: 20, Y: 25}, 1)
		if strings.HasSuffix(name, "projection") {
			c.tick(t, int(at-c.localTick())) // where the run applied them
			own, origins, _ := c.LocalReplaySuffix(0)
			if len(own) != named {
				t.Fatalf("%s: %d crossings are fed, want %d", name, len(own), named)
			}
			c = projectionOf(newCrossedWorld(t, 2))
			c.ScheduleReplay(true, []event.ScheduledWireFrame{spawns}, []uint32{1}, []event.Origin{event.OriginNetwork})
			c.ScheduleReplay(false, own, slices.Repeat([]uint32{2}, len(own)), origins)
		} else {
			hear(1, spawns)
			hear(3, frames...)
		}
		c.tick(t, int(at-c.localTick()))
		bodies := c.world.Components.Behavior.Entities()
		if len(bodies) != 2 || bodies[1].ID() >= next+named || c.statForged.Load() != 0 {
			t.Fatalf("%s by a number yet to be issued: %d bodies stand and %d crossings refused, want the one made there and none", name, len(bodies), c.statForged.Load())
		}
		first, _ := c.world.Components.Combat.GetComponent(bodies[0])
		second, _ := c.world.Components.Combat.GetComponent(bodies[1])
		header, _ := c.world.Components.Header.GetComponent(bodies[1])
		for _, m := range header.MemberEntries {
			if !c.world.HasEntity(m.Entity) {
				t.Errorf("%s ended a member of the body its tick made", name)
			}
		}
		if second.HitPoints != first.HitPoints {
			t.Errorf("%s left the body its tick made %d hit points, want %d", name, second.HitPoints, first.HitPoints)
		}
	}
}

// TestACrossedHitScalesNoHigherThanItsProducer: a hit's damage multiplies by no more than
// a boost's tune may ask, and an area's by that on a ray of full charges.
func TestACrossedHitScalesNoHigherThanItsProducer(t *testing.T) {
	t.Parallel()
	c := newCrossedWorld(t, 1)
	own, swarm := c.world.Resources.Player.Slot(1), c.world.Components.Swarm.Entities()[0]
	for et, most := range map[event.EventType]int{
		event.EventCombatAttackDirectRequest:       parameter.BoostScaleMax,
		event.EventCombatAttackAreaCrossingRequest: component.WeaponSpecs[component.WeaponEmitter].MaxCharges * parameter.BoostScaleMax,
	} {
		for scale := range math.MaxUint8 + 1 {
			var p any = &event.CombatAttackDirectRequestPayload{OwnerEntity: own, OriginEntity: own, TargetEntity: swarm, HitEntity: swarm, Scale: uint8(scale)}
			if et == event.EventCombatAttackAreaCrossingRequest {
				p = &event.CombatAttackAreaRequestPayload{AttackType: component.CombatAttackRay, OwnerEntity: own, OriginEntity: own, TargetEntity: swarm, Scale: uint8(scale)}
			}
			if got := c.admits(et, 2, p); got != (scale <= most) {
				t.Fatalf("%s scaled %d times was taken %t, want at most %d", event.GetEventName(et), scale, got, most)
			}
		}
	}
}

// TestACrossedExplosionIsOneItsProducerMakes: a participant's explosion stands on the
// map, of a family a weapon, a wave or a drop lands under, no wider and no stronger than
// that family's widest and strongest, and a detonation's centers are as many as it asks.
func TestACrossedExplosionIsOneItsProducerMakes(t *testing.T) {
	t.Parallel()
	c := newCrossedWorld(t, 1)
	own, config := c.world.Resources.Player.Slot(1), c.world.Resources.Config
	corner := math.Hypot(float64(config.MapWidth), config.CellAspect.Circular(float64(config.MapHeight)))
	type limits struct {
		widest float64
		scale  int
	}
	families := map[component.CombatAttackType]limits{
		component.CombatAttackMissile:   {parameter.MissileExplosionRadius, parameter.BoostScaleMax},
		component.CombatAttackPulse:     {parameter.PulseRadiusX, parameter.BoostScaleMax},
		component.CombatAttackDeathWave: {corner, parameter.BoostScaleMax},
		component.CombatAttackExplosion: {parameter.LootBlastRadius, math.MaxUint8},
	}
	one := func(family component.CombatAttackType, x, y int, radius float64, scale int) bool {
		return c.admits(event.EventExplosionRequest, 2, &event.ExplosionRequestPayload{Entity: own, X: x, Y: y, Radius: radius, Attack: family, Scale: uint8(scale)})
	}
	for family := component.CombatAttackNone; family < component.CombatAttackTypeCount; family++ {
		most, lands := families[family]
		if got := one(family, 5, 5, 1, 1); got != lands {
			t.Errorf("an explosion of family %d was taken %t, want %t", family, got, lands)
		}
		if !lands {
			continue
		}
		if !one(family, 0, config.MapHeight-1, most.widest, most.scale) {
			t.Errorf("family %d's widest and strongest was refused", family)
		}
		for _, radius := range []float64{math.Nextafter(most.widest, math.Inf(1)), -1, math.NaN(), math.Inf(1)} {
			if one(family, 5, 5, radius, 1) {
				t.Errorf("family %d was taken %g wide, want at most %g", family, radius, most.widest)
			}
		}
		if got, asks := one(family, 5, 5, 0, 1), most.widest >= parameter.ExplosionFieldRadius; got != asks {
			t.Errorf("family %d with no radius named, which lands the field's own, was taken %t, want %t", family, got, asks)
		}
		if most.scale < math.MaxUint8 && one(family, 5, 5, 1, most.scale+1) {
			t.Errorf("family %d was taken scaled past %d times", family, most.scale)
		}
	}
	off := []event.ExplosionCenterEntry{{X: -1, Y: 5}, {X: config.MapWidth, Y: 5}, {X: 5, Y: -1}, {X: 5, Y: config.MapHeight}, {X: math.MaxInt, Y: math.MinInt}}
	for _, at := range off {
		if one(component.CombatAttackExplosion, at.X, at.Y, 1, 1) {
			t.Errorf("an explosion at %d,%d, off the map, was taken", at.X, at.Y)
		}
	}

	batch := func(set func(*event.ExplosionBatchRequestPayload)) bool {
		p := &event.ExplosionBatchRequestPayload{Entity: own, Radius: parameter.ExplosionFieldRadius, Attack: component.CombatAttackExplosion,
			Scale: parameter.BoostScaleMax, Centers: make([]event.ExplosionCenterEntry, parameter.ExplosionCenterCap)}
		set(p)
		return c.admits(event.EventExplosionBatchRequest, 2, p)
	}
	for name, set := range map[string]func(*event.ExplosionBatchRequestPayload){
		"one center more": func(p *event.ExplosionBatchRequestPayload) {
			p.Centers = append(p.Centers, event.ExplosionCenterEntry{})
		},
		"a center off it":  func(p *event.ExplosionBatchRequestPayload) { p.Centers[len(p.Centers)-1] = off[1] },
		"a drop's radius":  func(p *event.ExplosionBatchRequestPayload) { p.Radius = parameter.LootBlastRadius },
		"no number wide":   func(p *event.ExplosionBatchRequestPayload) { p.Radius = math.NaN() },
		"a drop's scale":   func(p *event.ExplosionBatchRequestPayload) { p.Scale = parameter.BoostScaleMax + 1 },
		"another's family": func(p *event.ExplosionBatchRequestPayload) { p.Attack = component.CombatAttackDeathWave },
	} {
		if batch(set) {
			t.Errorf("a detonation with %s was taken", name)
		}
	}
	if !batch(func(*event.ExplosionBatchRequestPayload) {}) {
		t.Error("a detonation of all its centers was refused")
	}
}

// TestACrossedLandingIsAFusionOfItsSendersDrains: a participant lands a swarm, as a pair
// of its own drains does, and a species a Shared sweep elected its cursor to, once a
// sweep, its body whole on the map and nothing else named.
func TestACrossedLandingIsAFusionOfItsSendersDrains(t *testing.T) {
	t.Parallel()
	c := newCrossedWorld(t, 1)
	config := c.world.Resources.Config
	cursorOf := func(source uint32) core.Entity { return c.world.Resources.Player.Slot(uint8(source - 1)) }
	land := func(source uint32, species component.SpeciesType) bool {
		return c.admits(event.EventSpeciesLandRequest, source, &event.SpeciesLandRequestPayload{Species: species, X: 20, Y: 12, Cursor: cursorOf(source)})
	}
	sweepIn := func(domain core.Domain, cursor core.Entity, rows ...event.FuseSource) {
		c.world.PushEventFull(event.EventFuseRequest, &event.FuseRequestPayload{Sources: rows, Cursor: cursor,
			Target: component.SpeciesQuasar, Effect: event.FuseEffectMaterialize}, event.OriginSystem, domain)
		c.sched.Settle()
	}
	sweep := func(cursor core.Entity, rows ...event.FuseSource) { sweepIn(core.DomainShared, cursor, rows...) }
	crossed := func(source uint32) {
		t.Helper()
		frame, _ := event.NewWireFrame(event.GameEvent{Type: event.EventSpeciesLandRequest,
			Payload: &event.SpeciesLandRequestPayload{Species: component.SpeciesQuasar, X: 20, Y: 12, Cursor: cursorOf(source)}})
		c.cross(t, event.EventSpeciesLandRequest, source, frame.Payload)
	}
	drains := event.FuseSource{Species: component.SpeciesDrain}

	if !land(2, component.SpeciesSwarm) {
		t.Error("the swarm of a participant's own drains was refused")
	}
	for species := range component.SpeciesDataFirst + 2 { // the warden's own, and one no program declares
		if species != component.SpeciesSwarm && land(2, species) {
			t.Errorf("species %d was landed with no sweep electing its sender", species)
		}
	}
	if sweepIn(core.DomainPlayer, c.world.Resources.Player.Slot(1), drains); land(2, component.SpeciesQuasar) {
		t.Fatal("a participant's own sweep, which no other instance runs, elected it")
	}
	sweep(c.world.Resources.Player.Slot(1), drains)
	if !land(2, component.SpeciesQuasar) || land(3, component.SpeciesQuasar) || land(2, component.SpeciesStorm) {
		t.Fatal("a sweep does not elect its cursor's participant alone, to its target alone")
	}
	c.world.PushEventFull(event.EventSpeciesLandRequest, &event.SpeciesLandRequestPayload{Species: component.SpeciesQuasar, X: 20, Y: 12}, event.OriginSystem, core.DomainShared)
	if c.sched.Settle(); !land(2, component.SpeciesQuasar) {
		t.Fatal("a Shared carrier's landing spent a participant's election")
	}
	sweep(c.world.Resources.Player.Slot(1), drains) // its second fuses while the first's landing crosses
	for left := 1; left >= 0; left-- {
		crossed(2)
		if got := land(2, component.SpeciesQuasar); got != (left > 0) {
			t.Fatalf("with %d of its two fusions left to land, a landing is taken %t", left, got)
		}
	}
	sweep(c.world.Resources.Player.Slot(1), drains)
	sweep(c.world.Resources.Player.Slot(2), drains)
	crossed(2)
	if land(2, component.SpeciesQuasar) || !land(3, component.SpeciesQuasar) {
		t.Fatal("with two elected to one species, a landing did not spend the election of the cursor it names alone")
	}
	c.world.RunSafe(func() {
		for _, e := range c.world.Components.Cursor.Entities() {
			p, _ := c.world.Components.Cursor.GetPtr(e)
			p.Fusions = [2]uint64{}
		}
	})
	sweep(0, event.FuseSource{Species: component.SpeciesSwarm}) // the swarm standing: a Shared carrier lands it
	if land(1, component.SpeciesQuasar) {
		t.Fatal("a sweep that took a composite elected a landing, which every instance derives")
	}

	foot := component.Footprints[component.SpeciesSwarm]
	left, top := foot.HeaderX, foot.HeaderY
	right, bottom := config.MapWidth-foot.Width+left, config.MapHeight-foot.Height+top
	for _, tc := range []struct {
		name  string
		p     event.SpeciesLandRequestPayload
		taken bool
	}{
		{"the first corner", event.SpeciesLandRequestPayload{X: left, Y: top}, true},
		{"the last", event.SpeciesLandRequestPayload{X: right, Y: bottom}, true},
		{"past the left edge", event.SpeciesLandRequestPayload{X: left - 1, Y: top}, false},
		{"past the top", event.SpeciesLandRequestPayload{X: left, Y: top - 1}, false},
		{"past the right edge", event.SpeciesLandRequestPayload{X: right + 1, Y: top}, false},
		{"past the bottom", event.SpeciesLandRequestPayload{X: left, Y: bottom + 1}, false},
		{"far off it", event.SpeciesLandRequestPayload{X: math.MaxInt, Y: math.MinInt}, false},
		{"hit points", event.SpeciesLandRequestPayload{X: left, Y: top, HP: 1}, false},
		{"a gateway", event.SpeciesLandRequestPayload{X: left, Y: top, Gateway: 1}, false},
		{"a wave", event.SpeciesLandRequestPayload{X: left, Y: top, Wave: true}, false},
		{"another's cursor", event.SpeciesLandRequestPayload{X: left, Y: top, Cursor: cursorOf(3)}, false},
		{"what is no cursor", event.SpeciesLandRequestPayload{X: left, Y: top, Cursor: c.world.Components.Behavior.Entities()[0]}, false},
	} {
		if tc.p.Species = component.SpeciesSwarm; tc.p.Cursor == 0 {
			tc.p.Cursor = cursorOf(2)
		}
		if got := c.admits(event.EventSpeciesLandRequest, 2, &tc.p); got != tc.taken {
			t.Errorf("a landing of %s was taken %t, want %t", tc.name, got, tc.taken)
		}
	}
}

// TestAParticipantLandsNoMorePairsThanItsDrainsFuse: a pair's swarms land as fast as one
// participant's drains can fuse, each again a materialize on, the landings gathered as late
// as a crossing applies, and no faster: one more is refused, and of a tick's, all judged ahead
// of the first, as many stand as there is room for. A refused one, an elected swarm and a
// Shared one cost nothing, and every instance charges any other alike.
func TestAParticipantLandsNoMorePairsThanItsDrainsFuse(t *testing.T) {
	t.Parallel()
	const pairs, horizon = parameter.DrainMaxCount / 2, parameter.NetworkApplyHorizonTicks
	materialize := component.MaterializeStyles[component.SpawnTypeDrain].Duration()
	share := materialize / pairs
	cursorOf := func(c *crossedWorld, source uint32) core.Entity {
		return c.world.Resources.Player.Slot(uint8(source - 1))
	}
	swarm := func(cursor core.Entity) *event.SpeciesLandRequestPayload {
		return &event.SpeciesLandRequestPayload{Species: component.SpeciesSwarm, X: 20, Y: 12, Cursor: cursor}
	}
	left := func(c *crossedWorld, source uint32) time.Duration {
		timer, _ := c.world.Components.Timer.GetComponent(cursorOf(c, source))
		return timer.Slots[component.TimerCooldown].Remaining
	}
	stood := func(c *crossedWorld) int64 { return c.world.Resources.Status.Ints.Get("swarm.spawned").Load() }
	// lands has n of source's landings apply in the next tick, and reports those its rule
	// refused and those that stood
	lands := func(c *crossedWorld, source uint32, n int) [2]int64 {
		t.Helper()
		local, at := c.participantID(), c.localTick()+1
		batch := event.WireBatch{Term: 1, Authority: 1, Source: source, Run: c.localRun(), ProducedTick: at, Committed: local != 1}
		for range n {
			c.seq++
			batch.Frames = append(batch.Frames, event.ScheduledWireFrame{ApplyTick: at,
				Frame: mustFrame(t, event.GameEvent{Type: event.EventSpeciesLandRequest, Domain: core.DomainPlayer, Payload: swarm(cursorOf(c, source))}, c.seq)})
		}
		body, err := event.EncodeWireBatch(batch)
		if err != nil {
			t.Fatal(err)
		}
		claims, stands := c.statForged.Load(), stood(c)
		c.world.RunSafe(func() { c.scheduleCrossings(3-local, body) })
		c.tick(t, 1)
		return [2]int64{c.statForged.Load() - claims, stood(c) - stands}
	}

	c := newCrossedWorld(t, 1)
	for _, first := range c.world.Systems() { // which hears a landing ahead of whatever stands its body
		if h, ok := first.(event.Handler); ok && slices.Contains(h.EventTypes(), event.EventSpeciesLandRequest) {
			if first.Name() != "fuse" {
				t.Errorf("the %s system hears a landing ahead of the one that may refuse it", first.Name())
			}
			break
		}
	}
	cycle, start := int(materialize/c.world.TickInterval()), c.localTick()
	due := map[uint64]int{}
	for made := 0; made <= horizon+4*cycle; made += cycle {
		due[start+uint64(max(horizon, made+1))] += pairs
	}
	for _, at := range slices.Sorted(maps.Keys(due)) {
		c.tick(t, int(at-c.localTick()-1))
		if got := lands(c, 2, due[at]); got != [2]int64{0, int64(due[at])} {
			t.Fatalf("of %d landings its drains can fuse by tick %d, %d were refused and %d stood", due[at], at-start, got[0], got[1])
		}
	}
	if got := lands(c, 2, 1); got != [2]int64{1, 0} {
		t.Errorf("a landing past what its drains can fuse was refused %d time(s) and stood %d, want once and none", got[0], got[1])
	}
	c.world.PushEventFull(event.EventFuseRequest, &event.FuseRequestPayload{Sources: []event.FuseSource{{Species: component.SpeciesDrain}},
		Cursor: cursorOf(c, 2), Target: component.SpeciesSwarm, Effect: event.FuseEffectMaterialize}, event.OriginSystem, core.DomainShared)
	c.sched.Settle()
	was := left(c, 2) - c.world.TickInterval()
	if got := lands(c, 2, 2); got != [2]int64{0, 1} || left(c, 2) != was {
		t.Errorf("of two landings on one election %d were refused, %d stood and %v is left on the cooldown, want none, one and %v", got[0], got[1], left(c, 2), was)
	}

	room := int64((materialize + horizon*c.world.TickInterval()) / share)
	full := time.Duration(room) * share
	if got := lands(c, 3, parameter.NetworkScheduledPerTick); got != [2]int64{0, room} || left(c, 3) != full {
		t.Errorf("of a tick's %d landings %d were refused, %d stood and %v is left, want none, the %d there is room for and %v",
			parameter.NetworkScheduledPerTick, got[0], got[1], left(c, 3), room, full)
	}
	stands := stood(c)
	c.world.PushEventFull(event.EventSpeciesLandRequest, swarm(cursorOf(c, 3)), event.OriginSystem, core.DomainShared)
	if c.sched.Settle(); stood(c) != stands+1 || left(c, 3) != full {
		t.Error("a Shared landing was refused or charged")
	}

	guest := newCrossedWorld(t, 2)
	guest.world.PushEventFull(event.EventMetaSystemCommandRequest, &event.MetaSystemCommandPayload{SystemName: "fuse"}, event.OriginSystem, core.DomainShared) // off
	if got := lands(guest, 3, 1); got != [2]int64{0, 1} || left(guest, 3) != share {
		t.Errorf("a guest refused another's landing %d time(s), stood %d and has %v left, want none, one and %v", got[0], got[1], left(guest, 3), share)
	}
	guest.world.PushCrossing(event.EventSpeciesLandRequest, swarm(cursorOf(guest, 2)))
	if guest.tick(t, parameter.NetworkBarrierDelayTicks+1); left(guest, 2) != share {
		t.Errorf("a landing's own producer has %v left of it, want %v", left(guest, 2), share)
	}
	guest.barrierActive.Store(false) // a run alone, where nothing crosses
	guest.world.PushCrossing(event.EventSpeciesLandRequest, swarm(cursorOf(guest, 2)))
	if guest.sched.Settle(); left(guest, 2) != 2*share {
		t.Errorf("a run alone has %v left of a second landing, want %v", left(guest, 2), 2*share)
	}
}

// projectionOf readies c as the corrector readies the world it projects a capture on.
func projectionOf(c *crossedWorld) *crossedWorld {
	c.world.RunSafe(func() {
		c.world.DisownCursors()
		c.world.Resources.Network = &engine.NetworkResource{BarrierDelayTicks: 1}
		c.world.Resources.Network.Authority.Store(1)
	})
	return c
}

// TestAProjectionLandsWhatItsRunDid: of one tick's own landings past the room for them, the
// projection a correction runs, which drives nobody, stands as many as the run it is fed by.
func TestAProjectionLandsWhatItsRunDid(t *testing.T) {
	t.Parallel()
	const n = parameter.NetworkScheduledPerTick
	stood := func(c *crossedWorld) int64 { return c.world.Resources.Status.Ints.Get("swarm.spawned").Load() }
	live, projected := newCrossedWorld(t, 2), newCrossedWorld(t, 2)
	at, was := live.localTick(), stood(live)
	for range n {
		live.world.PushCrossing(event.EventSpeciesLandRequest, &event.SpeciesLandRequestPayload{Species: component.SpeciesSwarm, X: 20, Y: 12, Cursor: live.world.Resources.Player.Slot(1)})
	}
	live.tick(t, parameter.NetworkBarrierDelayTicks+1)
	frames, sources, origins, _ := live.RetainedAfter(at, nil, 0)
	projectionOf(projected)
	projected.ScheduleReplay(true, frames, sources, origins)
	projected.tick(t, parameter.NetworkBarrierDelayTicks+1)
	if on, in := stood(live)-was, stood(projected)-was; len(frames) != n || on == 0 || on == n || in != on {
		t.Errorf("of a tick's %d landings, %d retained, %d stood on the run and %d in its projection, want some of them and as many", n, len(frames), on, in)
	}
}

// TestAnElectionNobodySpendsLapses: an elected landing is taken however long its carrier's
// instance stood still on a live link, at the fastest rate, a later election's shorter
// flight beside it. One that never came, its own participant's or one's away, leaves a later
// election its one landing.
func TestAnElectionNobodySpendsLapses(t *testing.T) {
	t.Parallel()
	c := newCrossedWorld(t, 1)
	quasar := func(source uint32) *event.SpeciesLandRequestPayload {
		return &event.SpeciesLandRequestPayload{Species: component.SpeciesQuasar, X: 20, Y: 12, Cursor: c.world.Resources.Player.Slot(uint8(source - 1))}
	}
	slow := &event.SpeciesLandRequestPayload{Species: component.SpeciesDataFirst, X: 20, Y: 12, Cursor: quasar(3).Cursor}
	const slowest = 20 * time.Second
	c.world.Resources.Behaviors[0].Materialize.Fill = slowest
	sweepFor := func(slot uint8, species component.SpeciesType) {
		c.world.PushEventFull(event.EventFuseRequest, &event.FuseRequestPayload{Sources: []event.FuseSource{{Species: component.SpeciesDrain}},
			Cursor: c.world.Resources.Player.Slot(slot), Target: species}, event.OriginSystem, core.DomainShared)
		c.sched.Settle()
	}
	sweep := func(slot uint8) { sweepFor(slot, component.SpeciesQuasar) }
	ticks := func(d time.Duration) int { return int(d / c.world.TickInterval()) }
	flight := ticks(component.MaterializeStyles[component.SpawnTypeSwarm].Duration())
	fastest := engine.ScaleLadder[len(engine.ScaleLadder)-1]
	stood := ticks(network.LinkDeadAfter) * int(fastest.Num/fastest.Den)
	sweep(1)
	sweepFor(2, component.SpeciesDataFirst)
	sweep(2)
	c.world.RunSafe(func() {
		c.schedule(event.GameEvent{Type: event.EventParticipantDeparted, Payload: &event.ParticipantDepartedPayload{Participant: 2, Slot: 1},
			Origin: event.OriginSession, Domain: core.DomainPlayer})
	})
	if c.tick(t, flight+stood+parameter.NetworkApplyHorizonTicks+1); !c.admits(event.EventSpeciesLandRequest, 2, quasar(2)) {
		t.Fatal("the landing of an instance that stood still was refused")
	}
	if c.tick(t, ticks(parameter.WraithTimeout)-stood); !c.admits(event.EventSpeciesLandRequest, 3, slow) {
		t.Fatal("a second election's shorter flight cut the first one's short")
	}
	if c.tick(t, ticks(slowest)); c.admits(event.EventSpeciesLandRequest, 2, quasar(2)) || c.admits(event.EventSpeciesLandRequest, 3, slow) {
		t.Error("an election stands past the last its landing could cross")
	}
	sweep(2)
	frame, _ := event.NewWireFrame(event.GameEvent{Type: event.EventSpeciesLandRequest, Payload: quasar(3)})
	if c.cross(t, event.EventSpeciesLandRequest, 3, frame.Payload); c.admits(event.EventSpeciesLandRequest, 3, quasar(3)) {
		t.Error("an election beside two that lapsed was not spent as it landed")
	}
}

// played sets a payload's fields to what a peer's play might hold: own, the sender's cursor
// in slot, as who acts, foe as whom it acts on, a program's name or a region's, a number a
// cell of the map may have and the third of an enum, a swarm among the species.
func played(v reflect.Value, name string, own, foe core.Entity, slot uint8) {
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				played(v.Field(i), f.Name, own, foe, slot)
			}
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		played(v.Elem(), name, own, foe, slot)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		played(v.Index(0), name, own, foe, slot)
	case reflect.Array:
		for i := range v.Len() {
			played(v.Index(i), name, own, foe, slot)
		}
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Float64:
		v.SetFloat(1)
	case reflect.String:
		if v.SetString("main"); name == "Program" {
			v.SetString("warden")
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(12)
	default:
		entity := v.Type() == reflect.TypeFor[core.Entity]()
		switch {
		case entity && (name == "Entity" || name == "OwnerEntity" || name == "OriginEntity" || name == "Cursor"):
			v.SetUint(uint64(own))
		case entity:
			v.SetUint(uint64(foe))
		case name == "Slot":
			v.SetUint(uint64(slot))
		case name != "ChainDepth": // zero names a root hit, which alone crosses
			v.SetUint(2)
		}
	}
}

// sent makes what a rule holds in a payload its producer's: a swarm by one member, and a
// gold member or a number gone since.
func sent(payload any, swarm, member, gold core.Entity) {
	switch p := payload.(type) {
	case *event.DeathRequestPayload:
		*p = event.DeathRequestPayload{Entities: []core.Entity{gold}, Effect: component.DeathFlash}
	case *event.CombatHealRequestPayload:
		p.TargetEntity, p.Amount = swarm, 1
	case *event.CombatAttackDirectRequestPayload:
		p.TargetEntity, p.HitEntity = swarm, member
	case *event.CombatAttackAreaRequestPayload:
		p.TargetEntity, p.HitEntities, p.AttackType = swarm, []core.Entity{member}, component.CombatAttackShield
	case *event.SpeciesLandRequestPayload:
		*p = event.SpeciesLandRequestPayload{Species: component.SpeciesSwarm, X: 12, Y: 12, Cursor: p.Cursor}
	case *event.ExplosionRequestPayload:
		p.Attack = component.CombatAttackExplosion
	case *event.ExplosionBatchRequestPayload:
		p.Attack = component.CombatAttackExplosion
	}
}

// FuzzAPeersCrossingAppliesOrIsRefused: whatever crossings a peer sends the authority's
// world, or a guest's, each is applied at its tick or refused and counted, and the world
// ticks on after it. A script is a run of them, each its place among the types that cross
// and its payload behind a length; every type has something here that takes it, and a
// payload made to reach it.
func FuzzAPeersCrossingAppliesOrIsRefused(f *testing.F) {
	types := slices.Sorted(maps.Keys(crossingRules))
	line := func(et event.EventType, payload any) []byte {
		frame, encErr := event.NewWireFrame(event.GameEvent{Type: et, Payload: payload})
		if encErr != "" {
			f.Fatalf("encode %s: %s", event.GetEventName(et), encErr)
		}
		out := append([]byte{byte(slices.Index(types, et))}, binary.AppendUvarint(nil, uint64(len(frame.Payload)))...)
		return append(out, frame.Payload...)
	}
	from := func(host bool, et event.EventType) uint32 {
		switch {
		case host:
			return 2
		case crossingRules[et].by == byAuthority:
			return 1
		}
		return 3
	}
	w := newCrossedWorld(f, 2)
	warden, swarm := w.world.Components.Behavior.Entities()[0], w.world.Components.Swarm.Entities()[0]
	member, gold := w.member(swarm), w.world.Components.Gold.Entities()[0]
	const most = 8 // the crossings a script runs
	for run := range slices.Chunk(types, most) {
		for _, host := range []bool{false, true} {
			var made, bare []byte
			for _, et := range run {
				if !w.takes[et] && !strings.Contains(crossedScenario, event.GetEventName(et)) {
					f.Errorf("nothing here takes %s", event.GetEventName(et))
				}
				payload, slot := event.NewPayloadStruct(et), uint8(from(host, et)-1)
				if payload != nil {
					played(reflect.ValueOf(payload).Elem(), "", w.world.Resources.Player.Slot(slot), warden, slot)
					sent(payload, swarm, member, gold)
				}
				if !host && !w.admits(et, from(host, et), payload) {
					f.Errorf("the payload made for %s reaches no handler", event.GetEventName(et))
				}
				made, bare = append(made, line(et, payload)...), append(bare, line(et, nil)...)
			}
			f.Add(host, made)
			f.Add(host, bare)
		}
	}
	// A payload cut short; an ask, by a local event, and a transition of the first state past
	// the root; a holder that leaves with its bot.
	const quiet, asked = 2, 2
	f.Add(false, []byte{byte(slices.Index(types, event.EventCursorMoveRequest)), 1, 0xff})
	f.Add(true, line(event.EventFSMTransitionRequest, &event.FSMTransitionRequestPayload{Region: "main", Owner: quiet, Index: asked, Trigger: event.EventMusicStart}))
	f.Add(false, line(event.EventFSMTransition, &event.FSMTransitionPayload{Region: "main", Owner: quiet, Trigger: event.EventEmberSpent}))
	f.Add(false, append(line(event.EventParticipantJoined, &event.ParticipantJoinedPayload{Participant: 4, Slot: 3, Holder: 3, Bot: true}),
		line(event.EventParticipantDeparted, &event.ParticipantDepartedPayload{Participant: 3, Slot: 2, Dismissed: true})...))

	f.Fuzz(func(t *testing.T, host bool, script []byte) {
		local := uint32(2)
		if host {
			local = 1
		}
		c := newCrossedWorld(t, local)
		for range most {
			if len(script) == 0 {
				break
			}
			et := types[int(script[0])%len(types)]
			n, k := binary.Uvarint(script[1:])
			if k <= 0 {
				return
			}
			script = script[1+k:]
			payload := script[:min(n, uint64(len(script)))]
			script = script[len(payload):]
			c.cross(t, et, from(host, et), payload)
			c.tick(t, 2)
		}
		c.tick(t, 8)
	})
}

// TestASystemRefusesTheAuthoredPayloadItCannotRun: a volley with targets and no hit
// entities, or more missiles than its stagger leaves flying, a maze with a room off its
// map or larger than any, a route graph for no body that steers and a particle off the map
// each make nothing, where what stands at the bound is made.
func TestASystemRefusesTheAuthoredPayloadItCannotRun(t *testing.T) {
	t.Parallel()
	config := newCrossedWorld(t, 1).world.Resources.Config
	w, h := config.MapWidth, config.MapHeight
	const volley = int(1 / parameter.MissileStaggerFactor)
	room := func(r event.MazeRoomSpec) *event.MazeSpawnRequestPayload {
		return &event.MazeSpawnRequestPayload{CellWidth: 5, CellHeight: 3, RoomCount: 1, Rooms: []event.MazeRoomSpec{r}}
	}
	graph := func(foot vmath.Footprint) *event.RouteGraphRequestPayload {
		return &event.RouteGraphRequestPayload{SourceX: 5, SourceY: 5, RouteGraphID: 9, Footprint: foot}
	}
	aimed := []core.Entity{1}
	for name, tc := range map[string]struct {
		et      event.EventType
		payload any
		made    int
	}{
		"a volley at its target":         {event.EventMissileSpawnRequest, &event.MissileSpawnRequestPayload{Targets: aimed, HitEntities: aimed, OriginX: 5, OriginY: 5, Count: volley}, volley},
		"a volley with no hit entity":    {event.EventMissileSpawnRequest, &event.MissileSpawnRequestPayload{Targets: aimed, Count: 1}, 0},
		"a volley past its stagger":      {event.EventMissileSpawnRequest, &event.MissileSpawnRequestPayload{Targets: aimed, HitEntities: aimed, Count: volley + 1}, 0},
		"a maze with a room at its edge": {event.EventMazeSpawnRequest, room(event.MazeRoomSpec{CenterX: w - 1, CenterY: h - 1, Width: parameter.MaxMapWidth, Height: parameter.MaxMapHeight}), 1},
		"a maze with a room past it":     {event.EventMazeSpawnRequest, room(event.MazeRoomSpec{CenterX: w, CenterY: 5}), 0},
		"a maze with a room above it":    {event.EventMazeSpawnRequest, room(event.MazeRoomSpec{CenterX: 5, CenterY: -1}), 0},
		"a maze with a room too wide":    {event.EventMazeSpawnRequest, room(event.MazeRoomSpec{CenterX: 5, CenterY: 5, Width: parameter.MaxMapWidth + 1}), 0},
		"a maze of a default too tall":   {event.EventMazeSpawnRequest, &event.MazeSpawnRequestPayload{CellWidth: 5, CellHeight: 3, DefaultRoomHeight: parameter.MaxMapHeight + 1}, 0},
		"a maze of rooms past counting":  {event.EventMazeSpawnRequest, &event.MazeSpawnRequestPayload{CellWidth: 5, CellHeight: 3, RoomCount: math.MaxInt}, 0},
		"a graph for a body":             {event.EventRouteGraphRequest, graph(vmath.Footprint{Width: 3, Height: 2, HeaderX: 2, HeaderY: 1}), 1},
		"a graph with its header off it": {event.EventRouteGraphRequest, graph(vmath.Footprint{Width: 3, Height: 2, HeaderX: 3, HeaderY: 1}), 0},
		"a graph for a body too wide":    {event.EventRouteGraphRequest, graph(vmath.Footprint{Width: parameter.BehaviorFootprintMax + 1, Height: 1}), 0},
		"a particle in the last cell":    {event.EventParticleSpawnOne, &event.ParticleSpawnPayload{Behavior: component.ParticleBlossom, X: w - 1, Y: h - 1}, 1},
		"a particle past the right edge": {event.EventParticleSpawnOne, &event.ParticleSpawnPayload{Behavior: component.ParticleBlossom, X: w, Y: h - 1}, 0},
		"a particle above the map":       {event.EventParticleSpawnOne, &event.ParticleSpawnPayload{Behavior: component.ParticleBlossom, X: 5, Y: -1}, 0},
	} {
		c := newCrossedWorld(t, 1)
		mazes := 0
		c.sched.SetDispatchTap(func(ev event.GameEvent) {
			if ev.Type == event.EventMazeSpawned {
				mazes++
			}
		})
		c.world.PushEventFull(tc.et, tc.payload, event.OriginSystem, core.DomainPlayer)
		c.sched.Settle()
		graphs := 0
		if c.world.Resources.RouteGraph.Get(9) != nil {
			graphs = 1
		}
		if made := c.world.Components.Missile.CountEntities() + mazes + graphs + c.world.Components.Particle.CountEntities(); made != tc.made {
			t.Errorf("%s made %d, want %d", name, made, tc.made)
		}
	}
}

// TestAMazeLaysTheRoomsItsMapHasRoomFor: a maze asked for more rooms than its map has room
// for, though a larger one has it, is the maze of as many as it has.
func TestAMazeLaysTheRoomsItsMapHasRoomFor(t *testing.T) {
	t.Parallel()
	maze := event.MazeSpawnRequestPayload{CellWidth: 5, CellHeight: 3}
	laid := func(rooms int) map[component.PositionComponent]bool {
		c, p := newCrossedWorld(t, 1), maze
		p.RoomCount = rooms
		c.world.PushEventFull(event.EventMazeSpawnRequest, &p, event.OriginSystem, core.DomainShared)
		c.sched.Settle()
		walls := map[component.PositionComponent]bool{}
		for _, e := range c.world.Components.Wall.Entities() {
			at, _ := c.world.Positions.GetPosition(e)
			walls[at] = true
		}
		return walls
	}
	config := newCrossedWorld(t, 1).world.Resources.Config
	here, most := maze.RoomsOn(config.MapWidth, config.MapHeight), maze.RoomsOn(parameter.MaxMapWidth, parameter.MaxMapHeight)
	if want, got := laid(here), laid(most); len(want) == 0 || !maps.Equal(got, want) {
		t.Errorf("asked for %d rooms, a maze lays %d cells of wall, and for the %d its map has room for %d, not the same", most, len(got), here, len(want))
	}
}

// FuzzAnAuthoredPayloadRunsOrIsRefused: whatever a scenario writes in a payload its
// types take, the system that answers it runs or refuses it, and the world ticks on: a
// volley, a maze, a route graph and a particle, each its place among them and its bytes.
func FuzzAnAuthoredPayloadRunsOrIsRefused(f *testing.F) {
	types := []event.EventType{event.EventMissileSpawnRequest, event.EventMazeSpawnRequest, event.EventRouteGraphRequest, event.EventParticleSpawnOne}
	event.EnsureRegistry()
	for _, seed := range []struct {
		et      event.EventType
		payload any
	}{
		{event.EventMissileSpawnRequest, &event.MissileSpawnRequestPayload{Targets: []core.Entity{1}, HitEntities: []core.Entity{1}, OwnerEntity: 1, OriginX: 5, OriginY: 5, Count: 3}},
		{event.EventMissileSpawnRequest, &event.MissileSpawnRequestPayload{Targets: []core.Entity{1}, Count: 1}},
		{event.EventMissileSpawnRequest, &event.MissileSpawnRequestPayload{Count: math.MaxInt}},
		{event.EventMazeSpawnRequest, &event.MazeSpawnRequestPayload{CellWidth: 5, CellHeight: 3, RoomCount: 2, Rooms: []event.MazeRoomSpec{{CenterX: 40, CenterY: 18, Width: 15, Height: 9}}}},
		{event.EventMazeSpawnRequest, &event.MazeSpawnRequestPayload{CellWidth: 1, CellHeight: 1, RoomCount: 1, Rooms: []event.MazeRoomSpec{{CenterX: 1 << 20, CenterY: 5}}}},
		{event.EventMazeSpawnRequest, &event.MazeSpawnRequestPayload{CellWidth: 5, CellHeight: 3, RoomCount: 1, Rooms: []event.MazeRoomSpec{{CenterX: 79, CenterY: 18}}}},
		{event.EventMazeSpawnRequest, &event.MazeSpawnRequestPayload{CellWidth: 25, CellHeight: 3, RoomCount: 1, Rooms: []event.MazeRoomSpec{{CenterX: 40, CenterY: 18}}}},
		{event.EventMazeSpawnRequest, &event.MazeSpawnRequestPayload{CellWidth: 1, CellHeight: 1, RoomCount: math.MaxInt, DefaultRoomWidth: math.MaxInt}},
		{event.EventRouteGraphRequest, &event.RouteGraphRequestPayload{SourceX: 5, SourceY: 5, RouteGraphID: 9, Footprint: vmath.Footprint{Width: 3, Height: 2, HeaderX: 1}}},
		{event.EventRouteGraphRequest, &event.RouteGraphRequestPayload{SourceX: 5, SourceY: 5, RouteGraphID: 9, Footprint: vmath.Footprint{Width: 3, Height: 2, HeaderX: 1 << 30, HeaderY: -1}}},
		{event.EventParticleSpawnOne, &event.ParticleSpawnPayload{Behavior: component.ParticleDecay, X: 5, Y: 5, Char: 'a'}},
		{event.EventParticleSpawnOne, &event.ParticleSpawnPayload{Behavior: component.ParticleDust, X: 1 << 30, Y: 5, Level: component.GlyphBright}},
	} {
		frame, encErr := event.NewWireFrame(event.GameEvent{Type: seed.et, Payload: seed.payload})
		if encErr != "" {
			f.Fatalf("encode %s: %s", event.GetEventName(seed.et), encErr)
		}
		f.Add(uint8(slices.Index(types, seed.et)), frame.Payload)
	}
	f.Fuzz(func(t *testing.T, which uint8, data []byte) {
		et := types[int(which)%len(types)]
		payload, err := event.DecodePayload(et, data)
		if err != nil || payload == nil {
			return
		}
		c, domain := newCrossedWorld(t, 1), core.DomainShared
		if event.ClassOf(et) == event.ClassLocal {
			domain = core.DomainPlayer
		}
		c.world.PushEventFull(et, payload, event.OriginSystem, domain)
		c.tick(t, 8)
	})
}
