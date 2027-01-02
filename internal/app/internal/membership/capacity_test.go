// The membership's own decisions, read off a run that answers nothing but its mode
// and a lobby nobody types into.

package membership

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/terminal"
	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/lifecycle"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/resource"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// stubRun is a run as a membership decision that reads only its mode and its lobby
// sees it; asked anything else, it panics on the nil seam it embeds.
type stubRun struct {
	Run
	mode config.Mode
}

func (r stubRun) Mode() config.Mode { return r.mode }

// Scripted is false: no script drives the run.
func (stubRun) Scripted() bool { return false }

// Position is a run that has not ticked.
func (stubRun) Position() event.Stamp { return event.Stamp{} }

// BuildAnchor is a game that names nothing, the same one in every run.
func (stubRun) BuildAnchor() event.JournalAnchor { return event.JournalAnchor{} }

// LobbyEvents is a lobby nobody types into.
func (stubRun) LobbyEvents() <-chan terminal.Event { return nil }

// ShowJoinStatus is a screen nobody reads.
func (stubRun) ShowJoinStatus(string) {}

// TestPlayersAndTheScenarioRangeSetTheCeilingAndTheParty: -players and max_players
// are cursor ceilings, the lower holding, of which SessionCapacity is the guest half.
// An explicit -players on a scripted or bot-driven host is also the lobby's party,
// min_players raises any lobby's, and a -players under min_players is refused. A run
// that joined holds to the -players its session was opened with, should it host.
func TestPlayersAndTheScenarioRangeSetTheCeilingAndTheParty(t *testing.T) {
	t.Parallel()
	embedded, err := resource.LoadScenario(resource.Options{Embedded: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name         string
		serves       bool
		participants int
		joined       int // the -players the offer this run joined on carried
		low, high    int // the scenario's range: zero keeps its default, a negative low is 0
		capacity     int
		players      int
		quorum       int
		refused      bool
	}{
		{name: "host/unset", capacity: parameter.MaxPlayers - 1,
			players: parameter.MaxPlayers, quorum: 1},
		{name: "host/two", participants: 2, capacity: 1, players: 2, quorum: 1},
		{name: "host/four", participants: 4, capacity: 3, players: 4, quorum: 3},
		{name: "host/over", participants: parameter.MaxPlayers + 4,
			capacity: parameter.MaxPlayers - 1, players: parameter.MaxPlayers,
			quorum: parameter.MaxPlayers - 1},
		{name: "serve/unset", serves: true, capacity: parameter.MaxPlayers,
			players: parameter.MaxPlayers, quorum: 1},
		{name: "serve/three", serves: true, participants: 3, capacity: 3,
			players: 3, quorum: 1},
		{name: "serve/one", serves: true, participants: 1, capacity: 1,
			players: 1, quorum: 1},
		{name: "host/scenario max", participants: 4, high: 2, capacity: 1, players: 2, quorum: 1},
		{name: "host/scenario min", low: 3, capacity: parameter.MaxPlayers - 1,
			players: parameter.MaxPlayers, quorum: 2},
		{name: "host/under min", participants: 2, low: 3, capacity: 1, players: 2, quorum: 1, refused: true},
		{name: "joined/under min", joined: 2, low: 3, capacity: 1, players: 2, quorum: 2, refused: true},
		{name: "serve/scenario range", serves: true, participants: 4, low: 2, high: 3,
			capacity: 3, players: 3, quorum: 2},
		{name: "serve/no players", serves: true, low: -1, capacity: parameter.MaxPlayers,
			players: parameter.MaxPlayers, quorum: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mode, sc := config.ModeHeadless, embedded
			if tt.serves {
				mode = config.ModeServer
			}
			if tt.low != 0 {
				sc.MinPlayers = max(tt.low, 0)
			}
			if tt.high != 0 {
				sc.MaxPlayers = tt.high
			}
			m := Membership{run: stubRun{mode: mode}, scenario: &sc,
				cfg: &config.Membership{Participants: tt.participants}, wiring: &Wiring{SessionPlayers: tt.joined}}
			if err := m.PlayersFit(sc); (err != nil) != tt.refused {
				t.Fatalf("fit = %v, want refused %t", err, tt.refused)
			}
			if got := m.SessionCapacity(); got != tt.capacity {
				t.Fatalf("guest capacity = %d, want %d", got, tt.capacity)
			}
			if got := m.playerCapacity(); got != tt.players {
				t.Fatalf("cursor capacity = %d, want %d", got, tt.players)
			}
			if got := m.lobbyQuorum(); got != tt.quorum {
				t.Fatalf("quorum = %d, want %d", got, tt.quorum)
			}
		})
	}
}

// TestASessionsOnePlaceWaitsForItsOwnPlayer: the place of a session's one player who
// left waits for that player's key, as a reloaded page dials back with: the probe
// reads ready for that dial, and a stranger's or a bot's is refused full, dismissing
// nobody, where a session of more places gives the place up (yieldLocked).
func TestASessionsOnePlaceWaitsForItsOwnPlayer(t *testing.T) {
	t.Parallel()
	sc, err := resource.LoadScenario(resource.Options{Embedded: true})
	if err != nil {
		t.Fatal(err)
	}
	key := network.NewKey().ID()
	m := &Membership{run: stubRun{mode: config.ModeServer}, scenario: &sc, cfg: &config.Membership{Participants: 1},
		wiring: &Wiring{}, life: lifecycle.New(lifecycle.Policy{}), awayOrder: []link.PeerID{2},
		sessionRoster: []network.RosterEntry{{ID: engine.CoordinatorParticipant, Slot: parameter.NoPlayerSlot},
			{ID: 2, Slot: 0, Away: true, Key: key}}}
	if !m.PlaceWaits() {
		t.Fatal("a one-place session whose player left reads as seating no dial; its door takes that player back")
	}
	for range 2 {
		_, err := m.assignFor(event.JoinAnchor{}, relayedJoin{}, nil, []string{network.NewKey().ID()}, network.SeatChoice{}, nil, nil, seatAnyone)
		if !errors.Is(err, &network.Refusal{Code: network.RefusalFull}) || m.yielding != 0 {
			t.Fatalf("a newcomer to a one-place session whose player left was answered %v, participant %d dismissed; want it full, nobody dismissed",
				err, m.yielding)
		}
	}
	if p, err := m.keyedLocked([]string{key}, 0, m.authorityID(), nil, false); err != nil || p.ID != 2 {
		t.Fatalf("the player's own key took back place %d (%v); want its own, 2", p.ID, err)
	}
}

// TestASeatInPlaceOfItsOwnAsksForNoOthers: in a full session a player asking for a new
// place, giving up the one that waits for it, is told a place is on its way, which is
// that one alone, whether it is the session's one or another player's has waited longer.
func TestASeatInPlaceOfItsOwnAsksForNoOthers(t *testing.T) {
	t.Parallel()
	sc, err := resource.LoadScenario(resource.Options{Embedded: true})
	if err != nil {
		t.Fatal(err)
	}
	own := network.NewKey().ID()
	for _, waiting := range [][]link.PeerID{{2}, {3, 2}} {
		m := &Membership{run: stubRun{mode: config.ModeServer}, scenario: &sc, cfg: &config.Membership{Participants: len(waiting)},
			wiring: &Wiring{}, life: lifecycle.New(lifecycle.Policy{}), awayOrder: waiting,
			sessionRoster: []network.RosterEntry{{ID: engine.CoordinatorParticipant, Slot: parameter.NoPlayerSlot},
				{ID: 2, Slot: 0, Away: true, Key: own}}}
		if len(waiting) > 1 {
			m.sessionRoster = append(m.sessionRoster, network.RosterEntry{ID: 3, Slot: 1, Away: true, Key: network.NewKey().ID()})
		}
		_, err := m.assignFor(event.JoinAnchor{}, relayedJoin{}, nil, []string{network.NewKey().ID(), own},
			network.SeatChoice{New: true, Drop: []string{own}}, nil, nil, seatAnyone)
		others := m.yielding
		if given := m.nextDismissal(); !errors.Is(err, &network.Refusal{Code: network.RefusalYielding}) || others != 0 || given != 2 {
			t.Errorf("in a session of %d, a seat in place of its own was answered %v, %d dismissed and %d asked for; want its own, 2, on its way",
				len(waiting), err, given, others)
		}
	}
}

// TestAPlaceIsPromisedOnlyWhileItMayBeGivenUp: the place of a bot asked for while its holder
// was on its way back is asked for no more once that return came to nothing, the holder away
// again and its bot's place going with its own: that one's is asked for instead.
func TestAPlaceIsPromisedOnlyWhileItMayBeGivenUp(t *testing.T) {
	t.Parallel()
	const holder, bot = 2, 3
	m := &Membership{awayOrder: []link.PeerID{bot, holder}, returning: map[link.PeerID]returnPlace{},
		sessionRoster: []network.RosterEntry{{ID: 1}, {ID: holder, Slot: 1, Away: true}, {ID: bot, Slot: 2, Holder: holder, Away: true}}}
	m.returning[holder] = returnPlace{entry: m.sessionRoster[1]}
	for _, want := range []link.PeerID{bot, holder} {
		if !m.yieldLocked() || m.yielding != want {
			t.Fatalf("with the holder on its way back %t, participant %d's place is asked for; want %d's", want == bot, m.yielding, want)
		}
		m.giveBack(holder)
	}
}

// TestAHostsOwnOneSeatRefusesADialForGood: a host playing a scenario of one player
// holds its one seat itself, so a dial is refused for good, the door a spectator's.
func TestAHostsOwnOneSeatRefusesADialForGood(t *testing.T) {
	t.Parallel()
	sc, err := resource.LoadScenario(resource.Options{Embedded: true})
	if err != nil {
		t.Fatal(err)
	}
	sc.MaxPlayers = 1
	m := &Membership{run: stubRun{mode: config.ModeHeadless}, scenario: &sc, cfg: &config.Membership{}, wiring: &Wiring{}}
	if err := m.fullLocked(); !errors.Is(err, &network.Refusal{Code: network.RefusalNoSeat}) || network.RetryOf(err) != network.RetryNever ||
		!strings.Contains(err.Error(), "seats one player, so others can only spectate") {
		t.Fatalf("a dial at a host whose one seat is its own was refused %v; want no seat, for good, others spectating", err)
	}
}

// TestAViewerLetsGoOfADomainItsFeedShowsNoMore: a slot a viewer's feed has sent no frame
// of for parameter.FeedPlayerStaleTicks is let go with what its coder held, the one shown
// emptied from the viewer's world, and the slot's next whole frame starts it again.
func TestAViewerLetsGoOfADomainItsFeedShowsNoMore(t *testing.T) {
	t.Parallel()
	const slot = 1
	played := engine.NewWorld()
	glyph := played.CreateEntity(core.DomainPlayer)
	played.Components.Glyph.SetComponent(glyph, component.GlyphComponent{Rune: 'a'})
	var enc engine.PlayerCoder
	frame := func(whole bool) []byte { return enc.Encode([]byte{slot}, played, whole, 0) }

	m := wraithWorld(component.CursorComponent{Slot: slot, PeerID: 2})(-1)
	m.world.Watch()
	m.world.Follow(slot, 0)
	holds := func() bool { return m.world.Components.Glyph.HasEntity(glyph) }
	m.receivePlayerFrame(frame(true))
	for range parameter.FeedPlayerStaleTicks {
		if m.takeShown(); !holds() {
			t.Fatal("a viewer let go of the domain it looks at before it was stale")
		}
	}
	if m.takeShown(); m.showings[slot] != nil || holds() {
		t.Fatalf("past the stale ticks the slot is kept %t and its domain shown %t, want neither", m.showings[slot] != nil, holds())
	}
	m.receivePlayerFrame(frame(false))
	if m.takeShown(); holds() {
		t.Fatal("differences from a domain let go of were shown")
	}
	m.receivePlayerFrame(frame(true))
	if m.takeShown(); !holds() {
		t.Fatal("a whole frame did not show the slot again")
	}
}

// TestAPlayerDomainItsViewersLackGoesWhole: a run makes no frame while no subscriber takes
// its feed's extra records, and the first it makes past the ticks a viewer keeps the last
// is whole, as is the first for another slot, so a viewer that began at the feed's
// starting point holds the domain again.
func TestAPlayerDomainItsViewersLackGoesWhole(t *testing.T) {
	t.Parallel()
	const slot, other = 1, 2
	world := wraithWorld(component.CursorComponent{Slot: slot, PeerID: 2}, component.CursorComponent{Slot: other, PeerID: 3})
	for _, untaken := range []int{parameter.FeedPlayerStaleTicks - 1, parameter.FeedPlayerStaleTicks} {
		hub := link.NewFeedHub(network.FeedConfig(1))
		a := &audience{hub: hub, writer: link.NewFeedWriter(hub)}
		host, viewer := world(-1, -1), world(-1, -1)
		host.wiring = &Wiring{fed: func() *audience { return a }}
		viewer.world.Watch()

		tick := uint64(0)
		var laid []core.Entity
		play := func(from uint8, ticks int) {
			host.world.Resources.Player.SetLocal(from)
			viewer.world.Follow(from, 0)
			for range ticks {
				tick++
				glyph := host.world.CreateEntity(core.DomainPlayer)
				host.world.Components.Glyph.SetComponent(glyph, component.GlyphComponent{Rune: 'a'})
				laid = append(laid, glyph)
				a.writer.Mark(tick)
				if host.showPlayer(); host.shown.tick == tick {
					viewer.receivePlayerFrame(host.shown.frame)
				}
				viewer.takeShown()
			}
		}
		take := func() (leave func() error) {
			near, far := net.Pipe()
			if err := hub.Subscribe(near, true); err != nil {
				t.Fatal(err)
			}
			go func() { _, _ = io.Copy(io.Discard, far) }()
			return far.Close
		}
		holds := func(when string) {
			t.Helper()
			for _, glyph := range laid {
				if !viewer.world.Components.Glyph.HasEntity(glyph) {
					t.Fatalf("%s, a viewer lacks a glyph of the %d laid", when, len(laid))
				}
			}
		}
		leave := take()
		play(slot, 3)
		_ = leave()
		for end := time.Now().Add(5 * time.Second); hub.Extras() != 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the subscriber never left")
			}
		}
		play(slot, untaken)
		leave = take()
		play(slot, 1)
		holds(fmt.Sprintf("after %d ticks nobody took", untaken))
		play(other, 1)
		holds("from another slot")
		_ = leave()
		hub.End("over", false)
	}
}
