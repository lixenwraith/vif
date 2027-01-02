package membership

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// doorDesk is the doors this run serves beside its port's own: its -relay door, bound or
// published through a router, and the routed game's. tunnelMu guards it, and nests with
// sessionMu in neither order.
type doorDesk struct {
	tunnelMu   sync.Mutex
	tunnelStop context.CancelFunc  // ends a -relay door published through a router (holdRelay)
	relayBound string              // where the run bound one itself (bindRelay)
	returnDoor *leftSession        // the session a fork left, whose people its -relay door alone takes back (keepRelayFor)
	game       *network.DoorTunnel // the host's own routed door (holdGame), which gameStop ends
	gameStop   context.CancelFunc
	doorKept   string         // the name of game's document (keepDoor)
	doors      sync.WaitGroup // the tunnels of either door still running (AwaitDoors)
}

// leftSession is the session a fork left as its -relay door still goes by it: the name its
// people dial, and the first authority key their places are kept for (place.Session).
type leftSession struct{ name, key string }

// bindRelay notes where the run bound its -relay door itself, and relayAt is where that was,
// empty for one a router publishes and for none.
func (m *doorDesk) bindRelay(at string) {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	m.relayBound = at
}

func (m *doorDesk) relayAt() string {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	return m.relayBound
}

// holdRelay keeps t as the -relay door a router publishes, in place of one before it, and is
// what it runs under. It ends for good, whatever ends it: a run built in this one's place
// publishes its own.
func (m *doorDesk) holdRelay(t *network.DoorTunnel) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.tunnelStop != nil {
		m.tunnelStop()
	}
	m.tunnelStop = func() { t.End(); cancel() }
	return ctx
}

// relayOpen reports a -relay door, bound or published.
func (m *doorDesk) relayOpen() bool {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	return m.relayBound != "" || m.tunnelStop != nil
}

// keepRelayFor has the -relay door take back the people of left alone, until closeRelay.
func (m *doorDesk) keepRelayFor(left leftSession) {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	m.returnDoor = &left
}

// relayKeptFor is the session whose people the -relay door takes back alone, nil where it
// takes anyone.
func (m *doorDesk) relayKeptFor() *leftSession {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	return m.returnDoor
}

// closeRelay ends the -relay door a router publishes, and forgets one the run bound, which
// closes with its port, and whom either took back.
func (m *doorDesk) closeRelay() {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.tunnelStop != nil {
		m.tunnelStop()
	}
	m.tunnelStop, m.relayBound, m.returnDoor = nil, "", nil
}

// newcomerDoors is every door port answers at that lets a newcomer in, which a fork's
// -relay door never does (keptLocked): those :host names and the LAN beacon offers.
func (m *doorDesk) newcomerDoors(port *link.SocketPort) []net.Addr {
	doors := port.Doors()
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	return slices.DeleteFunc(doors, func(d net.Addr) bool { return m.returnDoor != nil && d.String() == m.relayBound })
}

// holdGame keeps t as the routed game's door, and is what it runs under until endGame.
func (m *doorDesk) holdGame(t *network.DoorTunnel) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	m.game, m.gameStop = t, cancel
	return ctx
}

// endGame ends the routed game's door, if any, and given t only where that is t: for good,
// the router forgetting its name and listing it no longer and its document leaving store,
// unless reopened, the run rebuilt in this one's place resuming the name.
func (m *doorDesk) endGame(t *network.DoorTunnel, store config.PlaceStore, reopened bool) {
	m.tunnelMu.Lock()
	game, stop, kept := m.game, m.gameStop, m.doorKept
	if t != nil && game != t {
		m.tunnelMu.Unlock()
		return
	}
	m.game, m.gameStop = nil, nil
	if !reopened {
		m.doorKept = ""
	}
	m.tunnelMu.Unlock()
	if game == nil {
		return
	}
	if !reopened {
		game.End()
		if kept != "" {
			_ = store.Remove(kept)
		}
	}
	stop()
}

// gameName is the name the routed game's door holds and its token, empty until the router
// gave one, and whether the run routes a game.
func (m *doorDesk) gameName() (held network.DoorName, routed bool) {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.game == nil {
		return held, false
	}
	return m.game.Held(), true
}

// storedDoor is the door of a routed game this process hosted through router that no
// other run holds, newest first, taken and held: kept past a crash, so a host restarted
// within the router's window resumes its name. A garbled document is removed; zero
// where none is kept, a name the router no longer keeps being published anew.
func (m *doorDesk) storedDoor(store config.PlaceStore, router string) network.DoorName {
	if store == nil {
		return network.DoorName{}
	}
	names, _ := store.Names()
	for _, name := range slices.Backward(names) {
		doc, held, err := store.Hold(name)
		if !held || err != nil {
			continue
		}
		var door storedDoor
		switch {
		case json.Unmarshal(doc, &door) != nil || door.ID != name:
			_ = store.Remove(name)
		case door.Router != router:
			store.Release(name)
		default:
			m.tunnelMu.Lock()
			m.doorKept = name
			m.tunnelMu.Unlock()
			return network.DoorName{ID: door.ID, Resume: door.Resume}
		}
	}
	return network.DoorName{}
}

// storedDoor is a routed game's door as DoorStore keeps it, for the user alone.
type storedDoor struct {
	Router string `json:"router"`
	ID     string `json:"id"`
	Resume string `json:"resume"`
}

// keepDoor stores the name t, the routed game's door, holds, in place of one it held
// under another name, which the router no longer keeps. A door this run closed since
// stores none: endGame has removed its document by then.
func (m *doorDesk) keepDoor(store config.PlaceStore, router string, t *network.DoorTunnel) error {
	held := t.Held()
	if store == nil || held.ID == "" {
		return nil
	}
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.game != t {
		return nil
	}
	if m.doorKept != held.ID {
		if m.doorKept != "" {
			_ = store.Remove(m.doorKept)
		}
		_, _, _ = store.Hold(held.ID) // a door this process kept already, as a rebuilt run's
		m.doorKept = held.ID
	}
	doc, _ := json.Marshal(storedDoor{Router: router, ID: held.ID, Resume: held.Resume})
	return store.Store(held.ID, doc)
}

// GameDoor is the links the router named for the game this run routes there, the front
// door's and a page's (gameLinks), empty before one or with none.
func (m *doorDesk) GameDoor() (door, web string) {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.game == nil {
		return "", ""
	}
	return m.game.Door(), m.game.WebDoor()
}

// runDoor runs a published door's tunnel off this goroutine, which AwaitDoors waits for.
func (m *doorDesk) runDoor(run func()) {
	m.doors.Add(1)
	core.Go(func() {
		defer m.doors.Done()
		run()
	})
}

// AwaitDoors waits until each door this run published through a router is over, one
// that went with a session it left among them, NetworkTunnelEndWait at most: the process
// may end next, and what a door still had to say with it. Caller holds no lock.
func (m *doorDesk) AwaitDoors() {
	over := make(chan struct{})
	go func() { m.doors.Wait(); close(over) }()
	select {
	case <-over:
	case <-time.After(parameter.NetworkTunnelEndWait): // [wall] one still dialing its router sees no end
	}
}
