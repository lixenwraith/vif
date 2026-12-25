//go:build !js || !wasm

package network

import (
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
)

// TestADialLeavesNothingHeldHoweverItEnds: a dial's handshake, its place among those
// that wait for a press or a close, its place at a ws door and its entry among the pending
// go back once it is a peer, refused, panicked over, let go as it waited, or only watches.
func TestADialLeavesNothingHeldHoweverItEnds(t *testing.T) {
	t.Parallel()

	cert, err := SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	var admitted, ended atomic.Uint32
	cfg := testConfigFor(RoleHost, "127.0.0.1:0,ws://127.0.0.1:0,wss://127.0.0.1:0")
	cfg.TLS = cert
	cfg.AcceptSession = func(conn net.Conn) (PeerID, error) {
		defer ended.Add(1)
		var said [2]byte // the kind a join opens with, then how the dial is to end
		if _, err := io.ReadFull(conn, said[:]); err != nil {
			return 0, err
		}
		if how := string(said[1:]); how != "r" && how != "s" && !conn.(interface{ Prepared() bool }).Prepared() {
			t.Error("a dial was not let wait")
		}
		switch said[1] {
		case 'x':
			panic("over what a dial sent")
		case 'r', 'l':
			return 0, errors.New("refused")
		}
		return PeerID(admitted.Add(1) + 1), nil
	}
	cfg.AcceptWatch = func(conn net.Conn) error {
		defer ended.Add(1)
		_, err := io.ReadFull(conn, make([]byte, 2))
		return err
	}
	tr := startTransport(t, cfg)

	dials := uint32(0)
	for _, door := range tr.Addrs() {
		// Seated at once, seated after a wait, refused, let go as it waited, panicked over, a watch
		for _, how := range "sprlxw" {
			kind := cfg.Kinds.Join
			if how == 'w' {
				kind = cfg.Kinds.Watch
			}
			conn := dialDoor(t, door)
			if _, err := conn.Write([]byte{byte(kind), byte(how)}); err != nil {
				t.Fatal(err)
			}
			if strings.ContainsRune("rlx", how) {
				go func() { _, _ = io.Copy(io.Discard, conn) }() // answers the door's close
			}
			dials++
			until(t, "the dial's handshake is over", func() bool { return ended.Load() == dials })
		}
	}
	until(t, "nothing of any dial is held", func() bool {
		tr.pendingMu.Lock()
		defer tr.pendingMu.Unlock()
		held := len(tr.pending)
		for _, p := range []*places{tr.handshakes, tr.prepared, tr.closing} {
			held += len(p.all) + len(p.held)
		}
		for _, ln := range append([]net.Listener{tr.listener}, tr.extraListeners...) {
			if ws, ok := ln.(*wsListener); ok {
				held += len(ws.tcp.places.held) + len(ws.tcp.places.all) - 1 // the one it waits for the next dial with
			}
		}
		return held == 0
	})
}

// failing is a listener out of descriptors.
type failing struct{ net.Listener }

func (failing) Accept() (net.Conn, error) { return nil, errors.New("too many open files") }

// TestAFailedAcceptGivesItsPlaceBack: a ws port whose accept fails gives back the place
// it waited with, so it still accepts after as many failures as it has places.
func TestAFailedAcceptGivesItsPlaceBack(t *testing.T) {
	t.Parallel()

	port := &wsPort{Listener: failing{}, places: newPlaces(1, 0), closed: make(chan struct{})}
	var failed atomic.Uint32
	go func() {
		for range 3 {
			_, _ = port.Accept()
			failed.Add(1)
		}
	}()
	until(t, "the port's third accept has failed", func() bool { return failed.Load() == 3 })
}
