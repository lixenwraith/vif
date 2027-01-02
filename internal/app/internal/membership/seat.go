package membership

import (
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/bot"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	"github.com/lixenwraith/vif/internal/vlog"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// DefaultBotGraph is the generic graph shipped, which a seat that names none plays
// where its scenario carries no bot of its own.
const DefaultBotGraph = resource.DefaultBot

// BotSpecs is shared by CLI flags and :bot add; empty or a zero count means no
// request. A seat given no graph has the empty spec: its scenario's own bot.
func BotSpecs(spec string) ([]string, error) {
	if spec == "" {
		return nil, nil
	}
	count, graph, counted := strings.Cut(spec, ":")
	n, err := strconv.Atoi(count)
	if err != nil && !counted {
		return []string{spec}, nil
	}
	if err != nil || n < 0 || n > parameter.MaxPlayers {
		return nil, fmt.Errorf("bots %q: use a graph or N[:graph], with N at most %d", spec, parameter.MaxPlayers)
	}
	return slices.Repeat([]string{graph}, n), nil
}

// LoadBotGraph resolves and parses one graph spec for a run of sc: a name, a path,
// or nothing for the scenario's own bot.
func LoadBotGraph(o resource.Options, sc resource.Scenario, spec string) (*bot.Graph, error) {
	data, name, err := resource.BotGraph(o, sc, spec)
	if err != nil {
		return nil, err
	}
	return bot.ParseGraph(name, data)
}

// WaitScriptTick waits delay unless signals delivers first, and reports whether it
// waited it out: a driven run's paced tick, a seat's rejoin.
func WaitScriptTick(signals <-chan os.Signal, delay time.Duration) bool {
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-signals:
		return false
	case <-timer.C:
		return true
	}
}

// seatJoin is every seat's join address, which makes its run a joining one. It is
// never dialed: the seat's stream is one its holder opens in-process (seatLink).
const seatJoin = "holder:0"

// seat is one bot this run holds: a headless instance of its own that joins the
// run's session as any participant does, over an in-process stream, and plays a
// graph. The session carries holder identity; graph and lifecycle stay with this
// process.
type seat struct {
	number uint64
	spec   string
	graph  *bot.Graph
	stop   chan os.Signal // closed to halt it; drive reads a closed channel as a signal
	done   chan struct{}
	once   sync.Once
	id     atomic.Uint32 // the participant it was admitted as, zero until then
	slot   atomic.Uint32
}

// SeatPlay is a seat's run as its holder hands it to be played (Run.PlaySeat):
// the Config and wiring it joins with and its log, the graph it plays, the channel
// that halts it, the pause it stands still with, its holder's mode as it was seated
// and its number among its holder's seats.
type SeatPlay struct {
	Config config.Config
	Wiring Wiring
	Log    *vlog.Log
	Graph  *bot.Graph
	Stop   <-chan os.Signal
	Hold   func() bool
	Mode   config.Mode
	Number uint64
}

// seatDesk is the bots this run holds. seatsMu is taken under the world lock and never takes
// it.
type seatDesk struct {
	seatsMu    sync.Mutex
	seats      []*seat
	dropped    []uint32 // seats told to leave, until their links close
	seatSerial uint64
}

func (s *seat) halt() { s.once.Do(func() { close(s.stop) }) }

// halted reports whether the seat was told to leave
func (s *seat) halted() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

// seatHalted reports whether participant id is a seat this run told to leave, so
// its link closing is the drop that was asked for. A seat forgets itself before
// its link closes, so the drop is remembered by identity until then.
func (m *seatDesk) seatHalted(id uint32) bool {
	m.seatsMu.Lock()
	defer m.seatsMu.Unlock()
	i := slices.Index(m.dropped, id)
	if i >= 0 {
		m.dropped = slices.Delete(m.dropped, i, i+1)
	}
	return i >= 0
}

// SeatBots seats cfg.Bots in the session this run is in, or in one it opens for them.
func (m *Membership) SeatBots() error {
	if len(m.cfg.Bots) == 0 {
		return nil
	}
	if m.SessionTransport() == nil {
		m.run.Settle() // Bind the boot cursor before opening the bots' session.
	}
	var err error
	m.world.RunSafe(func() {
		for _, spec := range m.cfg.Bots {
			err = m.addSeatLocked(spec)
			if err != nil && m.wiring.BotsCarried && spec != "" {
				// A seat held over into a scenario that does not carry its bot plays this one's
				m.log.Warn("session", "msg", "a bot's graph is not this scenario's", "graph", spec, "error", err.Error())
				err = m.addSeatLocked("")
			}
			if err != nil {
				return
			}
		}
	})
	return err
}

// botRefused is why sc takes no bot, seat or run of its own: one seating a single
// player has that place for the person, which a bot would take or wait on forever
func botRefused(sc resource.Scenario) error {
	if sc.MaxPlayers > 1 {
		return nil
	}
	return fmt.Errorf("scenario %s seats one player, so no bot joins it", sc.Shown())
}

// addSeatLocked seats one bot playing spec. The graph is parsed here, so a name that
// does not resolve is the caller's error; the join runs on the seat's goroutine.
// Caller MUST hold updateMutex.
func (m *Membership) addSeatLocked(spec string) error {
	if err := botRefused(*m.scenario); err != nil {
		return err
	}
	graph, err := LoadBotGraph(m.run.Resources(), *m.scenario, spec)
	if err != nil {
		return err
	}
	play, err := m.seatConfigLocked()
	if err != nil {
		return err
	}
	s := &seat{spec: spec, graph: graph, stop: make(chan os.Signal), done: make(chan struct{})}
	m.holdSeat(s)
	play.Log = vlog.NewLog("seat " + strconv.FormatUint(s.number, 10))
	play.Mode = m.run.Mode() // the seat's goroutine reads nothing of its holder's config
	play.Number = s.number
	core.Go(func() { m.playSeat(s, play) })
	return nil
}

// seatConfigLocked is a new seat's run, which joins this run's session in-process; a
// run in none first opens one with no listener. It sends the session's name, which
// the handshake its holder serves checks. Caller holds updateMutex.
func (m *Membership) seatConfigLocked() (SeatPlay, error) {
	if m.sessionTransportLocked() == nil {
		if err := m.openSessionLocked(nil); err != nil {
			return SeatPlay{}, err
		}
	}
	width, height := m.run.SeatScreenLocked()
	return SeatPlay{
		Config: config.Config{Mode: config.ModeHeadless, Resources: m.run.Resources(), Width: width, Height: height,
			StatTicks: -1, RecTicks: -1, Membership: config.Membership{JoinAddress: seatJoin,
				SessionName: m.cfg.SessionName}},
		Wiring: Wiring{Holder: link.PeerID(m.world.LocalParticipant()),
			Relay: m.seatLink, Places: m.places, fed: m.fedPlayers},
	}, nil
}

// seatLink opens a stream to this run for one of its bots and serves the join
// handshake on the near end: the coordinator's, or a still-guest's, which asks the
// authority on its own link for each answer.
func (m *Membership) seatLink() (net.Conn, error) {
	var (
		port     *link.SocketPort
		accept   func(net.Conn) (link.PeerID, error)
		admitted func(link.PeerID)
	)
	m.world.RunSafe(func() {
		port, _ = m.sessionTransportLocked().(*link.SocketPort)
		if m.world.IsSessionCoordinator() {
			accept, admitted = m.sessionAcceptor(m.admissions.Admit, false), m.admitLateJoiner
		} else {
			accept, admitted = m.relayAcceptor(m.admissions.Admit, false), m.releaseRelayedJoiner
		}
	})
	if port == nil {
		return nil, errors.New("the holder is in no session")
	}
	near, far := link.Pipe()
	if err := port.ServeConn(near, accept, nil, admitted); err != nil {
		_ = far.Close()
		return nil, err
	}
	return far, nil
}

// playSeat runs one seat until its holder halts it, its graph quits, or the session
// ends for it, standing still while its holder's pause does. A join refused for a
// moment is retried, as the refusal asks, after a wait that grows (network.Redial),
// within the rejoin window, which starts over while its holder stands held: the
// moment is then the hold's. Any other failure ends it.
func (m *Membership) playSeat(s *seat, play SeatPlay) {
	defer close(s.done)
	defer m.forgetSeat(s)
	play.Graph, play.Stop = s.graph, s.stop
	// A holder whose clock stops when paused stops its seats with it; a driven one
	// steps through a pause, and so do they. A hold reaches them as the crossing it
	// is, at the tick every participant stops at.
	if !play.Mode.Driven() {
		play.Hold = m.ctx.TimeCtl.OwnPause
	}
	deadline := time.Now().Add(parameter.SessionRejoinWindow) // [wall] a link bound
	var pace network.Redial
	for {
		var driver *bot.Driver
		finished, err := m.run.PlaySeat(play, func(run *Membership, d *bot.Driver) int {
			driver = d
			// The offer rather than the world: the cursor binds a tick later.
			run.sessionMu.Lock()
			entry, _ := run.sessionOffer.Entry(run.sessionOffer.Assigned)
			run.sessionMu.Unlock()
			s.slot.Store(uint32(entry.Slot))
			s.id.Store(uint32(entry.ID))
			m.log.Info("app", "msg", "bot seated", "graph", s.graph.Name,
				"peer", s.id.Load(), "slot", s.slot.Load())
			return int(entry.Slot)
		})
		if m.ctx.TimeCtl.Held() {
			deadline = time.Now().Add(parameter.SessionRejoinWindow) // [wall] a hold's moment lasts as it does
		}
		if driver == nil && err != nil && network.RetryOf(err) == network.RetrySoon && time.Now().Before(deadline) &&
			WaitScriptTick(s.stop, pace.Next()) {
			continue
		}
		switch {
		case driver == nil && err != nil:
			m.log.Warn("app", "msg", "bot not seated", "graph", s.graph.Name, "error", err.Error())
			m.ctx.SetStatusMessage("Bot "+s.graph.Name+": "+err.Error(), parameter.StatusAlert)
		case driver != nil:
			st := driver.Stats()
			m.log.Info("app", "msg", "bot left", "graph", s.graph.Name, "peer", s.id.Load(),
				"finished", finished, "ticks", st.Ticks, "injected", st.Injected, "dropped", st.Dropped,
				"rounds", st.Rounds, "score", st.Score, "fielding", st.Fielding(), "state", st.State, "error", fmt.Sprint(err))
		}
		return
	}
}

// holdSeat numbers a seat and holds it, until its run ends (forgetSeat).
func (m *seatDesk) holdSeat(s *seat) {
	m.seatsMu.Lock()
	defer m.seatsMu.Unlock()
	m.seatSerial++
	s.number = m.seatSerial
	m.seats = append(m.seats, s)
}

func (m *seatDesk) forgetSeat(s *seat) {
	m.seatsMu.Lock()
	m.seats = slices.DeleteFunc(m.seats, func(o *seat) bool { return o == s })
	m.seatsMu.Unlock()
}

// forgetDrops forgets the seats told to leave whose links are yet to close.
func (m *seatDesk) forgetDrops() {
	m.seatsMu.Lock()
	defer m.seatsMu.Unlock()
	m.dropped = nil
}

// allSeats reports whether every participant of ids is a seat this run holds.
func (m *seatDesk) allSeats(ids []uint32) bool {
	m.seatsMu.Lock()
	defer m.seatsMu.Unlock()
	return !slices.ContainsFunc(ids, func(id uint32) bool {
		return !slices.ContainsFunc(m.seats, func(s *seat) bool { return s.id.Load() == id })
	})
}

// HaltSeats halts every seat without waiting and returns them. Each link closing is
// then the drop that was asked for, as it is for a seat dropped alone, unless the
// seats keep their places: then it is a lost link, whose cursor the session keeps
// as a Wraith.
func (m *seatDesk) HaltSeats(keep bool) []*seat {
	m.seatsMu.Lock()
	defer m.seatsMu.Unlock()
	seats := slices.Clone(m.seats)
	for _, s := range seats {
		if id := s.id.Load(); id != 0 && !s.halted() && !keep {
			m.dropped = append(m.dropped, id)
		}
		s.halt()
	}
	return seats
}

// CloseSeats halts every seat, keeping their places or not, and waits for each to
// leave, so a holder's bots depart the session before it does.
func (m *Membership) CloseSeats(keep bool) {
	for _, s := range m.HaltSeats(keep) {
		<-s.done
	}
}

// dropSeat halts the seat on slot; it leaves as any participant does.
func (m *Membership) dropSeat(slot int) error {
	if m.stopSeat(func(s *seat) bool { return s.id.Load() != 0 && int(s.slot.Load()) == slot }) {
		return nil
	}
	return fmt.Errorf("no bot of this run's is on slot %X", slot)
}

func (m *Membership) removeSeat(id uint64) error {
	if m.stopSeat(func(s *seat) bool { return s.number == id }) {
		return nil
	}
	return fmt.Errorf("this bot has already left")
}

func (m *seatDesk) stopSeat(match func(*seat) bool) bool {
	m.seatsMu.Lock()
	defer m.seatsMu.Unlock()
	for _, s := range m.seats {
		if match(s) {
			if id := s.id.Load(); id != 0 {
				m.dropped = append(m.dropped, id)
			}
			s.halt()
			return true
		}
	}
	return false
}

// SeatGraphs are the graphs of the seats this run holds, in the order they came; a
// seat told to leave is not held, even while it is still leaving.
func (m *seatDesk) SeatGraphs() []string {
	m.seatsMu.Lock()
	defer m.seatsMu.Unlock()
	specs := make([]string, 0, len(m.seats))
	for _, s := range m.seats {
		if !s.halted() {
			specs = append(specs, s.spec)
		}
	}
	return specs
}

func (m *seatDesk) botSeats() []parameter.BotSeat {
	m.seatsMu.Lock()
	defer m.seatsMu.Unlock()
	bots := make([]parameter.BotSeat, 0, len(m.seats))
	for _, s := range m.seats {
		bots = append(bots, parameter.BotSeat{ID: s.number, Joining: s.id.Load() == 0, Slot: uint8(s.slot.Load()),
			Graph: s.graph.Name, Stopping: s.halted()})
	}
	return bots
}

func (m *Membership) seatsSummary() string {
	bots := m.botSeats()
	if len(bots) == 0 {
		if err := botRefused(*m.scenario); err != nil {
			return "No bots: " + err.Error()
		}
		return "No bots; :bot [N[:graph]|graph] seats bots"
	}
	parts := make([]string, 0, len(bots))
	for _, b := range bots {
		if b.Joining {
			parts = append(parts, b.Graph+" joining")
			continue
		}
		label := fmt.Sprintf("slot %X %s", b.Slot, b.Graph)
		if b.Stopping {
			label += " leaving"
		}
		parts = append(parts, label)
	}
	return "Bots: " + strings.Join(parts, ", ") + "; :bot drop <slot> drops one"
}

// seatsOnly reports whether every participant linked to this run is a seat it
// holds, which is what lets an authority pause: its seats stand still with it.
// Called under the world lock.
func (m *Membership) seatsOnly() bool {
	port, ok := m.sessionTransportLocked().(interface{ Peers() []uint32 })
	if !ok {
		return false
	}
	return m.allSeats(port.Peers())
}
