package system

import (
	"cmp"
	"encoding/binary"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lixenwraith/toml"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/parameter"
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
	body, err := event.EncodeWireBatch(event.WireBatch{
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
// the sounds', which no crossing steers: what a crossing derives reaches them all.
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
	c.sched, _, c.ctx.ResetChan = engine.NewScheduler(w, c.ctx.TimeCtl, parameter.GameUpdateInterval, nil)
	handlers := []event.Handler{c.sched}
	for _, s := range systems {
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

// cross has source's crossing heard and run into the tick it applies at, and fails the test
// unless it was dispatched there or refused and counted, once.
func (c *crossedWorld) cross(t *testing.T, et event.EventType, source uint32, payload []byte) {
	t.Helper()
	tag, local, at := core.DomainPlayer, c.participantID(), c.localTick()+1
	if event.ClassOf(et) == event.ClassStamped {
		tag = core.DomainShared
	}
	c.seq++
	body, err := event.EncodeWireBatch(event.WireBatch{Source: source, Run: c.localRun(), ProducedTick: at, Committed: local != 1 && source != 1,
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
		case entity && (name == "Entity" || name == "OwnerEntity" || name == "OriginEntity"):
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

// FuzzAPeersCrossingAppliesOrIsRefused: whatever crossings a peer sends the authority's
// world, or a guest's, each is applied at its tick or refused and counted, and the world
// ticks on after it. A script is a run of them, each its place among the types that cross
// and its payload behind a length; every type has something here that takes it.
func FuzzAPeersCrossingAppliesOrIsRefused(f *testing.F) {
	types := slices.Sorted(maps.Keys(crossingRules))
	line := func(et event.EventType, payload any) []byte {
		sent, encErr := event.NewWireFrame(event.GameEvent{Type: et, Payload: payload})
		if encErr != "" {
			f.Fatalf("encode %s: %s", event.GetEventName(et), encErr)
		}
		out := append([]byte{byte(slices.Index(types, et))}, binary.AppendUvarint(nil, uint64(len(sent.Payload)))...)
		return append(out, sent.Payload...)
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
	warden := w.world.Components.Behavior.Entities()[0]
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
