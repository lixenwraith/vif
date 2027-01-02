package membership

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/network"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// doorDesk is the doors this run serves beside its port's own: its -relay door, bound or
// published through a router, and the routed game's. tunnelMu guards it, and nests with
// sessionMu in neither order.
type doorDesk struct {
	tunnelMu   sync.Mutex
	tunnelStop context.CancelFunc  // ends a -relay door published through a router (publishDoor)
	relayBound string              // where the run bound one itself (serveRelay)
	returnDoor *leftSession        // the session a fork left, whose people its -relay door alone takes back (keptLocked)
	game       *network.DoorTunnel // the host's own routed door (publishGameLocked), which gameStop ends
	gameStop   context.CancelFunc
	doorKept   string         // the name of game's document (keepDoor)
	doors      sync.WaitGroup // the tunnels of either door still running (AwaitDoors)
}

// leftSession is the session a fork left as its -relay door still goes by it: the name its
// people dial, and the first authority key their places are kept for (place.Session).
type leftSession struct{ name, key string }

// newcomerDoors is every door port answers at that lets a newcomer in, which a fork's
// -relay door never does (keptLocked): those :host names and the LAN beacon offers.
func (m *doorDesk) newcomerDoors(port *link.SocketPort) []net.Addr {
	doors := port.Doors()
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	return slices.DeleteFunc(doors, func(d net.Addr) bool { return m.returnDoor != nil && d.String() == m.relayBound })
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

// GameDoor is the link the router named for the game this run routes there, empty
// before one or with none.
func (m *doorDesk) GameDoor() string {
	m.tunnelMu.Lock()
	defer m.tunnelMu.Unlock()
	if m.game == nil {
		return ""
	}
	return m.game.Door()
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
