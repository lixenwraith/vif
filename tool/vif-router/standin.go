package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// Stand-ins for what the router carries, in the shapes its cost is read in
// (doc/kubernetes-fleet.md §6): a routed game's host, its players and its
// spectators, the game left out. The kept reading and the live load play them.
const (
	// What a joiner is sent as it joins and what each end sends every beat after; a
	// feed's starting point and its record, one every standRecord beats.
	loadBurst, loadBeat   = 200 << 10, 125
	loadStart, loadRecord = 8 << 10, 880
	standBeat             = 50 * time.Millisecond
	standRecord           = parameter.FeedRecordTicks
	// standSources is how many addresses the stand-ins come from, 198.18.0.0/15, the
	// range kept for load tests, and standPorts the dials one loopback address makes.
	standSources, standPorts = 1 << 17, 1 << 14
	standTimeout             = 10 * time.Second
)

// standZeros is what a stand-in sends where a game sends a world or a record's
// frames: bytes of the size alone, shared by every stand-in and never written.
var standZeros = make([]byte, loadBurst)

// standAddr is the address stand-in n dials from, as the edge would name it.
func standAddr(n int) netip.Addr {
	n %= standSources
	return netip.AddrFrom4([4]byte{198, 18 + byte(n>>16), byte(n >> 8), byte(n)})
}

// standDialer opens a stand-in's connection on the front door, behind the PROXY
// header an edge writes where the router reads one, so each has a budget of its
// own; past standPorts dials it leaves from the next loopback address.
type standDialer struct {
	door  string
	proxy bool
	n     atomic.Uint64
}

func (d *standDialer) dial(from netip.Addr) (net.Conn, error) {
	n := d.n.Add(1)
	dialer := net.Dialer{Timeout: standTimeout}
	host, port, _ := net.SplitHostPort(d.door)
	if ip, err := netip.ParseAddr(host); err == nil && ip.Is4() && ip.IsLoopback() && n >= standPorts {
		k := n / standPorts
		dialer.LocalAddr = &net.TCPAddr{IP: net.IPv4(127, byte(k>>16), byte(k>>8), byte(k)+1)}
	}
	conn, err := dialer.Dial("tcp", d.door)
	if err != nil || !d.proxy {
		return conn, err
	}
	if _, err := fmt.Fprintf(conn, "PROXY TCP4 %s 127.0.0.1 %d %s\r\n", from, 1024+n%60000, port); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// standRefusal reads a frame that turns a dial away as a dialer does, nil for any other:
// a question and a reply carry a refusal alike, which stays one where its kind is none
// this build knows, since the load counts what the router said apart from what broke.
func standRefusal(msg *link.Message) error {
	var frame network.AuthResponse
	if (msg.Type != network.MsgJoinReply && msg.Type != network.MsgAuthResponse) ||
		json.Unmarshal(msg.Payload, &frame) != nil {
		return nil
	}
	err := frame.Refused()
	if err != nil && !errors.As(err, new(*network.Refusal)) {
		return &network.Refusal{Reason: err.Error()}
	}
	return err
}

// standJoin plays a joiner's dial on conn: the name, the door's question answered
// with a key's proof, to which the router adds its ticket, and the world read.
func standJoin(conn net.Conn, name string) error {
	_ = conn.SetDeadline(time.Now().Add(standTimeout))
	defer conn.SetDeadline(time.Time{})
	if err := link.NewMessage(network.MsgSessionRoute, []byte(name)).Encode(conn); err != nil {
		return err
	}
	question, err := link.DecodeWithin(conn, network.MaxAuthFrame)
	if err != nil {
		return err
	}
	if err := standRefusal(question); err != nil {
		return err
	}
	var ask network.AuthResponse
	if question.Type != network.MsgAuthResponse || json.Unmarshal(question.Payload, &ask) != nil {
		return fmt.Errorf("the door asked with message %#x", question.Type)
	}
	binding, _ := network.DoorBinding("", nil) // a stand-in dials in the clear, shown no leaf
	body, _ := json.Marshal(network.AuthRequest{Keys: []network.Proof{network.NewKey().Prove(ask.Nonce, binding)}})
	if err := link.NewMessage(network.MsgAuthRequest, body).Encode(conn); err != nil {
		return err
	}
	_, err = io.CopyN(io.Discard, conn, loadBurst)
	return err
}

// standBeats sends a beat every standBeat and reads it back, telling took how long
// each echo took, until stop closes or the connection fails, which it returns.
func standBeats(conn net.Conn, stop <-chan struct{}, took func(time.Duration)) error {
	// Out of step with the others, as players are.
	select {
	case <-time.After(rand.N(standBeat)):
	case <-stop:
		return nil
	}
	tick := time.NewTicker(standBeat)
	defer tick.Stop()
	beat, echo := make([]byte, loadBeat), make([]byte, loadBeat)
	for {
		sent := time.Now()
		_ = conn.SetDeadline(sent.Add(standTimeout))
		if _, err := conn.Write(beat); err != nil {
			return err
		}
		if _, err := io.ReadFull(conn, echo); err != nil {
			return err
		}
		took(time.Since(sent))
		select {
		case <-tick.C:
		case <-stop:
			return nil
		}
	}
}

// standServe is a stand-in door's answer to a player's stream past its name: the
// door's question, the answer's proofs checked as a door checks them, a joiner's
// world, and every beat echoed. It reports whether the router's ticket came.
func standServe(conn net.Conn, ticketed func()) error {
	nonce := network.NewNonce()
	ask, _ := json.Marshal(network.AuthResponse{Methods: []string{network.MethodTicket}, Nonce: nonce})
	_ = conn.SetDeadline(time.Now().Add(standTimeout))
	if err := link.NewMessage(network.MsgAuthResponse, ask).Encode(conn); err != nil {
		return err
	}
	answer, err := link.DecodeWithin(conn, network.MaxAuthFrame)
	if err != nil {
		return err
	}
	var ans network.AuthRequest
	if answer.Type != network.MsgAuthRequest || json.Unmarshal(answer.Payload, &ans) != nil {
		return fmt.Errorf("the dial answered with message %#x", answer.Type)
	}
	binding, err := network.DoorBinding(ans.Bound, ans.Leaf)
	if err == nil {
		_, err = network.VerifyProofs(ans.Keys, nonce, binding)
	}
	if err != nil {
		return err
	}
	if ans.Ticket != nil && ticketed != nil {
		ticketed()
	}
	if _, err := conn.Write(standZeros); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Time{})
	// A beat at a time: io.Copy would hold 32 KiB a stream for 125 bytes.
	for beat := make([]byte, 4*loadBeat); ; {
		n, err := conn.Read(beat)
		if err != nil {
			return err
		}
		if _, err := conn.Write(beat[:n]); err != nil {
			return err
		}
	}
}

// replayed is a stream whose first frame was read to tell what it is for, read
// again by the handshake that serves it.
type replayed struct {
	net.Conn
	first io.Reader
}

func (r *replayed) Read(p []byte) (int, error) {
	if n, err := r.first.Read(p); n > 0 || err == nil {
		return n, nil
	}
	return r.Conn.Read(p)
}

// standGame is a routed game's host stood in for: its door published through the
// router, each player's stream served by standServe, and the one feed the router
// subscribes to sent a record every standRecord beats while anyone watches.
type standGame struct {
	tunnel  *network.DoorTunnel
	hub     *link.FeedHub
	watch   func(net.Conn) error
	cancel  context.CancelFunc
	done    chan struct{}
	guests  atomic.Int32
	tickets atomic.Int64 // dials that came with the router's ticket
	lost    atomic.Int64 // control connections lost

	// sent is when each of the feed's last records left, by the tick its first mark
	// closed, which a stand-in spectator reads its delay against.
	sent [64]struct{ tick, at atomic.Int64 }
}

// standHead is the starting point every stand-in's feed carries: a session as a
// viewer is shown it and a world of loadStart bytes.
var standHead = sync.OnceValue(func() []byte {
	head, _ := network.WatchHead{Offer: network.SessionOffer{Host: 1, Term: network.FirstTerm},
		World: standZeros[:loadStart]}.Encode()
	return head
})

// standRecordOf frames a feed's record as its writer does (pkg/network, feed.go):
// the kind, the body's length, the body.
func standRecordOf(kind byte, body ...[]byte) []byte {
	n := 0
	for _, b := range body {
		n += len(b)
	}
	rec := binary.AppendUvarint([]byte{kind}, uint64(n))
	for _, b := range body {
		rec = append(rec, b...)
	}
	return rec
}

// hostStandIn publishes a game of places seats and spectators viewers from address
// from and returns once the router named it, or with why it did not.
func hostStandIn(dial *standDialer, from netip.Addr, public bool, places, spectators int) (*standGame, error) {
	ctx, cancel := context.WithCancel(context.Background())
	hub := link.NewFeedHub(network.FeedConfig(1))
	g := &standGame{hub: hub, cancel: cancel, done: make(chan struct{})}
	name := fmt.Sprintf("stand-in-%s", from)
	g.watch = network.WatchAcceptor(network.Coordinator{
		Name: name,
		Watch: func(network.Admission) (network.SessionOffer, error) {
			return network.SessionOffer{Host: 1, Term: network.FirstTerm}, nil
		},
		Feed: func(conn net.Conn, _ network.Admission) error { return hub.Subscribe(conn, false) },
	}, standTimeout)
	g.tunnel = &network.DoorTunnel{Router: dial.door, Session: name, Public: public,
		Dial: func(string) (net.Conn, error) { return dial.dial(from) },
		Game: func() network.GameState {
			return network.GameState{Phase: "occupied", Guests: int(g.guests.Load()), Capacity: places,
				Scenario: "stand-in", Admits: true, Spectators: spectators}
		}}
	published, failed := make(chan struct{}, 1), make(chan error, 1)
	go func() {
		defer close(g.done)
		err := g.tunnel.Run(ctx, func(string) {
			select {
			case published <- struct{}{}:
			default:
			}
		}, g.serve, func(err error) {
			g.lost.Add(1)
			select {
			case failed <- err:
			default:
			}
		})
		if err != nil {
			select {
			case failed <- err:
			default:
			}
		}
	}()
	select {
	case <-published:
		g.lost.Store(0)
		go g.feed(ctx)
		return g, nil
	case err := <-failed:
		g.end()
		return nil, err
	case <-time.After(standTimeout):
		g.end()
		return nil, errors.New("the router named no door in time")
	}
}

// name is the name the router gave the game's door.
func (g *standGame) name() string { return g.tunnel.Held().ID }

// end tells the router the door is over, so its name is forgotten at once, and
// stops the stand-in.
func (g *standGame) end() {
	g.tunnel.End()
	g.cancel()
	<-g.done
	g.hub.End("the stand-in is over", false)
}

// serve answers one stream the router opened on the door by its first frame: a
// player's, or the router's own subscription to the feed, which the hub then owns.
func (g *standGame) serve(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(standTimeout))
	first, err := link.DecodeWithin(conn, network.MaxSessionName)
	if err == nil && first.Type == network.MsgSessionWatch {
		var again bytes.Buffer
		if first.Encode(&again) == nil && g.watch(&replayed{Conn: conn, first: &again}) == nil {
			return
		}
	}
	defer conn.Close()
	if err == nil && first.Type == network.MsgSessionRoute {
		g.guests.Add(1)
		defer g.guests.Add(-1)
		_ = standServe(conn, func() { g.tickets.Add(1) })
	}
}

// feed sends the game's feed while anyone is subscribed: a starting point as the
// first subscribes and each parameter.FeedSyncTicks after, and between them a record
// every standRecord beats. A record's body is a game's in size alone: only a
// stand-in reads it, which inflates nothing, as the router between does not.
func (g *standGame) feed(ctx context.Context) {
	const every = standRecord * standBeat
	wake := time.NewTimer(parameter.FeedPollInterval)
	defer wake.Stop()
	var tick, synced uint64
	fed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.hub.Wanted():
		case <-wake.C:
		}
		if g.hub.Idle() {
			fed = false
			wake.Reset(parameter.FeedPollInterval)
			continue
		}
		wake.Reset(every)
		if !fed || g.hub.Waiting() || tick >= synced+parameter.FeedSyncTicks {
			g.hub.Publish(standRecordOf(link.FeedCut, binary.AppendUvarint(nil, tick)))
			g.hub.Publish(standRecordOf(link.FeedSync, standHead()))
			fed, synced = true, tick
			continue
		}
		slot := &g.sent[tick/standRecord%uint64(len(g.sent))]
		slot.at.Store(time.Now().UnixNano())
		slot.tick.Store(int64(tick + 1))
		head := binary.AppendUvarint(binary.AppendUvarint(nil, tick+1), loadRecord)
		g.hub.Publish(standRecordOf(link.FeedData, head, standZeros[:loadRecord]))
		tick += standRecord
	}
}

// delay is how long ago the record whose first mark closed tick left the host, and
// whether the host still knows.
func (g *standGame) delay(tick uint64, now time.Time) (time.Duration, bool) {
	slot := &g.sent[(tick-1)/standRecord%uint64(len(g.sent))]
	if tick == 0 || slot.tick.Load() != int64(tick) {
		return 0, false
	}
	return now.Sub(time.Unix(0, slot.at.Load())), true
}

// standWatch dials name as a spectator does and returns its feed once the router
// has shown it the session.
func standWatch(dial *standDialer, from netip.Addr, name string) (net.Conn, error) {
	conn, err := dial.dial(from)
	if err != nil {
		return nil, err
	}
	cfg := network.DefaultConfig()
	cfg.SessionName, cfg.ConnectTimeout, cfg.Keys = name, standTimeout, []network.Key{network.NewKey()}
	pending, _, err := network.WatchOver(conn, cfg)
	if err != nil {
		return nil, err
	}
	feed, err := pending.Watch()
	if err != nil {
		_ = pending.Close()
	}
	return feed, err
}

// standFeed reads a spectator's feed to its end, telling took how long each record
// g sent after since was on its way; the records a newcomer catches up by are
// older. It reads a record's frame alone and inflates nothing, a few KiB a
// spectator where a viewer's port holds its inflater's window.
func standFeed(feed net.Conn, g *standGame, since time.Time, took func(time.Duration)) error {
	silence := network.FeedConfig(0).Silence
	r := bufio.NewReaderSize(feed, 2<<10)
	for {
		_ = feed.SetReadDeadline(time.Now().Add(silence))
		kind, err := r.ReadByte()
		if err != nil {
			return err
		}
		n, err := binary.ReadUvarint(r)
		if err != nil || n > 64<<20 {
			return fmt.Errorf("a feed record of kind %d: %d bytes, %v", kind, n, err)
		}
		switch kind {
		case link.FeedEnd:
			return link.ErrFeedEnded
		case link.FeedData:
			// Its body opens with the tick its first mark closed, a uvarint.
			tick, err := binary.ReadUvarint(r)
			if size := uint64(bits.Len64(tick|1)+6) / 7; err != nil || size > n {
				return fmt.Errorf("a feed record names no tick: %v", err)
			} else {
				n -= size
			}
			now := time.Now()
			if d, ok := g.delay(tick, now); ok && now.Add(-d).After(since) {
				took(d)
			}
		}
		if _, err := io.CopyN(io.Discard, r, int64(n)); err != nil {
			return err
		}
	}
}

// each runs do for every i under n, most at a time, and returns once all have.
func each(n, most int, do func(i int)) {
	var wg sync.WaitGroup
	gate := make(chan struct{}, most)
	for i := range n {
		wg.Add(1)
		gate <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-gate }()
			do(i)
		}()
	}
	wg.Wait()
}
