package network

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// feedConfig is a feed whose data records close every second mark and which sends
// no keepalive, so a test reads exactly what it wrote.
func feedConfig() FeedConfig {
	cfg := DefaultFeedConfig()
	cfg.Marks, cfg.Keepalive = 2, 0
	return cfg
}

// feedOrigin is a hub with its writer, ended with the test.
func feedOrigin(t testing.TB, cfg FeedConfig) (*FeedHub, *FeedWriter) {
	t.Helper()
	hub := NewFeedHub(cfg)
	t.Cleanup(func() { hub.End("the test is over", false) })
	return hub, NewFeedWriter(hub)
}

// feedViewer subscribes a port to hub over an in-process link, to its extra
// records too where extra says so.
func feedViewer(t *testing.T, hub *FeedHub, cfg FeedConfig, extra ...bool) *FeedPort {
	t.Helper()
	client, server := net.Pipe()
	if err := hub.Subscribe(server, slices.Contains(extra, true)); err != nil {
		t.Fatal(err)
	}
	port := NewFeedPort(client, testConfig().Kinds, cfg)
	t.Cleanup(func() { _ = port.Close() })
	return port
}

// feedWire is what a subscriber that takes extra records is sent of the feed play
// writes, to its end.
func feedWire(t testing.TB, cfg FeedConfig, play func(w *FeedWriter)) []byte {
	t.Helper()
	hub, w := feedOrigin(t, cfg)
	client, server := net.Pipe()
	if err := hub.Subscribe(server, true); err != nil {
		t.Fatal(err)
	}
	sent := make(chan []byte)
	go func() {
		wire, _ := io.ReadAll(client)
		sent <- wire
	}()
	play(w)
	hub.End("the host left", true)
	return <-sent
}

// feedForge deflates records of a test's own making, all in one stream.
type feedForge struct {
	seg bytes.Buffer
	z   *flate.Writer
}

// record is plain as one record of kind, a data one from tick first on, with past
// after its flush.
func (f *feedForge) record(kind byte, first uint64, plain []byte, past ...byte) []byte {
	if f.z == nil {
		f.z, _ = flate.NewWriter(&f.seg, flate.DefaultCompression)
	}
	_, _ = f.z.Write(plain)
	_ = f.z.Flush()
	defer f.seg.Reset()
	var head []byte
	if kind == FeedData {
		head = binary.AppendUvarint(head, first)
	}
	return feedRecord(kind, binary.AppendUvarint(head, uint64(len(plain))), f.seg.Bytes(), past)
}

func feedEventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
	}
}

// feedHead waits for the port's starting point and takes it.
func feedHead(t *testing.T, port *FeedPort) string {
	t.Helper()
	select {
	case <-port.Heads():
	case <-time.After(2 * time.Second):
		t.Fatalf("no starting point arrived: %v", port.Err())
	}
	return string(port.TakeHead())
}

// feedTickFrames waits for the port to release tick and lists its frames as
// kind:payload, a bundle's apart.
func feedTickFrames(t *testing.T, port *FeedPort, tick uint64) []string {
	t.Helper()
	feedEventually(t, fmt.Sprintf("the release of tick %d (port: %v)", tick, port.Err()), func() bool { return port.Ready(tick) })
	got := []string{}
	var buf [4]Inbound
	for n := port.Drain(buf[:]); n > 0; n = port.Drain(buf[:]) {
		for _, in := range buf[:n] {
			list := func(kind MessageType, body []byte) { got = append(got, fmt.Sprintf("%#x:%s", kind, body)) }
			if in.Msg.Type != MsgBundle {
				list(in.Msg.Type, in.Msg.Payload)
			} else if err := Unbundle(in.Msg.Payload, list); err != nil {
				t.Fatal(err)
			}
		}
	}
	return got
}

func feedWant(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("the port released %q, want %q", got, want)
	}
}

// TestAFeedPortReleasesATickOnlyOnItsMark: a tick's frames reach the run in the
// order written and only once that tick is asked for and its mark has arrived, so a
// run that follows a feed applies what its publisher applied, tick for tick. A run
// at another tick than the feed's next has lost step, which ends the port.
func TestAFeedPortReleasesATickOnlyOnItsMark(t *testing.T) {
	hub, w := feedOrigin(t, feedConfig())
	w.Sync(w.Cut(7), []byte("world@7"))
	port := feedViewer(t, hub, feedConfig())
	if head := feedHead(t, port); head != "world@7" {
		t.Fatalf("the starting point is %q, want world@7", head)
	}

	w.Frame(testEpoch, []byte("a"))
	w.Frame(testControl, []byte("b"))
	w.Frame(testSync, []byte("c"))
	w.Flush()
	time.Sleep(20 * time.Millisecond)
	var buf [4]Inbound
	if port.Ready(8) || port.Drain(buf[:]) != 0 {
		t.Fatal("tick 8 was released before its mark")
	}
	w.Mark(8)
	w.Frame(testEpoch, []byte("d"))
	w.Mark(9)
	feedWant(t, feedTickFrames(t, port, 8), "0x12:a", "0x18:b", "0x11:c")
	if !port.Ready(8) || port.Drain(buf[:]) != 0 {
		t.Fatal("asking again for the tick released refused it, or released the next")
	}
	if n := port.Backlog(); n != 1 {
		t.Fatalf("%d ticks wait, want tick 9", n)
	}
	if port.Ready(11) {
		t.Fatal("a run two ticks past its feed was let on")
	}
	feedEventually(t, "the port ending", func() bool {
		select {
		case <-port.Done():
			return port.Err() != nil
		default:
			return false
		}
	})
}

// TestANewcomerBeginsAtTheNewestStartingPoint: a subscriber is sent the newest
// starting point and the records since its cut, never the feed before it. One
// already reading is sent each starting point too, to check itself against, and is
// held back by none. A starting point whose cut was replaced is not published, and
// a run that read two before taking either begins at the newer, past its cut.
func TestANewcomerBeginsAtTheNewestStartingPoint(t *testing.T) {
	hub, w := feedOrigin(t, feedConfig())
	w.Sync(w.Cut(0), []byte("world@0"))
	early := feedViewer(t, hub, feedConfig())
	if head := feedHead(t, early); head != "world@0" {
		t.Fatalf("the first subscriber began at %q", head)
	}
	tick := func(n uint64) {
		w.Frame(testEpoch, fmt.Appendf(nil, "t%d", n))
		w.Mark(n)
	}
	tick(1)
	tick(2)
	tick(3)
	stale := w.Cut(3)
	cut := w.Cut(3)
	tick(4)
	if w.Sync(stale, []byte("stale")) {
		t.Fatal("a starting point was published under a cut a later one replaced")
	}
	w.Sync(cut, []byte("world@3"))
	tick(5)
	w.Flush()

	late := feedViewer(t, hub, feedConfig())
	if head := feedHead(t, late); head != "world@3" {
		t.Fatalf("the newcomer began at %q, want world@3", head)
	}
	feedWant(t, feedTickFrames(t, late, 4), "0x12:t4")
	feedWant(t, feedTickFrames(t, late, 5), "0x12:t5")
	for n := uint64(1); n <= 5; n++ {
		feedWant(t, feedTickFrames(t, early, n), fmt.Sprintf("0x12:t%d", n))
	}
	if head := string(early.TakeHead()); head != "world@3" {
		t.Fatalf("a subscriber already reading was handed %q, want world@3", head)
	}

	hub, w = feedOrigin(t, feedConfig())
	w.Sync(w.Cut(0), []byte("world@0"))
	idle := feedViewer(t, hub, feedConfig())
	tick(1)
	tick(2)
	w.Sync(w.Cut(2), []byte("world@2"))
	tick(3)
	tick(4)
	tick(5)
	w.Flush()
	feedEventually(t, "the three ticks past the newer cut", func() bool { return idle.Backlog() == 3 })
	if head := string(idle.TakeHead()); head != "world@2" {
		t.Fatalf("a run that read two starting points began at %q, want world@2", head)
	}
	feedWant(t, feedTickFrames(t, idle, 3), "0x12:t3")
}

// TestANewGameRestartsAFeedsTicks: a mark that does not follow the last one cuts the
// stream at the tick before it, so a subscriber already reading and a newcomer that
// began before it both follow into the new count with no starting point between.
func TestANewGameRestartsAFeedsTicks(t *testing.T) {
	hub, w := feedOrigin(t, feedConfig())
	w.Sync(w.Cut(40), []byte("world@40"))
	early := feedViewer(t, hub, feedConfig())
	feedHead(t, early)
	w.Frame(testEpoch, []byte("last"))
	w.Mark(41)
	w.Frame(testEpoch, []byte("first"))
	w.Mark(1)
	w.Frame(testEpoch, []byte("second"))
	w.Mark(2)
	w.Flush()
	late := feedViewer(t, hub, feedConfig())
	feedHead(t, late)
	for _, port := range []*FeedPort{early, late} {
		feedWant(t, feedTickFrames(t, port, 41), "0x12:last")
		feedWant(t, feedTickFrames(t, port, 1), "0x12:first")
		feedWant(t, feedTickFrames(t, port, 2), "0x12:second")
	}
}

// TestASubscriberThatFallsBehindOrSendsIsDropped: the publisher never waits on a
// subscriber, and a feed runs one way. The others read on, written every copy their
// ports count, and the hub counts the one dropped a queue behind.
func TestASubscriberThatFallsBehindOrSendsIsDropped(t *testing.T) {
	cfg := feedConfig()
	cfg.Queue, cfg.Marks = 8, 1
	hub, w := feedOrigin(t, cfg)
	w.Sync(w.Cut(0), []byte("world@0"))
	port := feedViewer(t, hub, cfg)
	feedHead(t, port)

	stalled, server := net.Pipe()
	defer stalled.Close()
	if err := hub.Subscribe(server, false); err != nil {
		t.Fatal(err)
	}
	talker, server := net.Pipe()
	defer talker.Close()
	if err := hub.Subscribe(server, false); err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 1<<10)
		for {
			if _, err := talker.Read(buf); err != nil {
				return
			}
		}
	}()
	if _, err := talker.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	feedEventually(t, "the drop of a subscriber that sent", func() bool { return hub.Subscribers() == 2 })

	for n := uint64(1); n <= 20; n++ {
		w.Frame(testEpoch, fmt.Appendf(nil, "t%d", n))
		w.Mark(n)
		feedWant(t, feedTickFrames(t, port, n), fmt.Sprintf("0x12:t%d", n))
	}
	if n := hub.Subscribers(); n != 1 {
		t.Fatalf("%d subscribers remain, want only the one that reads", n)
	}
	feedEventually(t, "the hub's count of what the reader read", func() bool { return hub.Totals().Out >= port.Received() })
	if got := hub.Totals(); got.Dropped != 1 || port.Received() == 0 {
		t.Fatalf("the hub dropped %d a queue behind and the reader read %d bytes, want 1 and some", got.Dropped, port.Received())
	}
}

// TestAHubRepeatsAFeedForItsOwnSubscribers: a hub repeating the records another's
// subscriber reads, none inflated, begins its own newcomers at the newest starting
// point, hands each to those already reading, and returns why the feed ended, the
// publisher's word or its own link lost, for its subscribers to be told.
func TestAHubRepeatsAFeedForItsOwnSubscribers(t *testing.T) {
	origin, w := feedOrigin(t, feedConfig())
	repeated := func() (*FeedHub, net.Conn, chan int) {
		hub := NewFeedHub(feedConfig())
		client, server := net.Pipe()
		if err := origin.Subscribe(server, true); err != nil {
			t.Fatal(err)
		}
		heads := make(chan int, 8)
		go func() {
			ended := FeedEnded{Reason: "The feed was lost", Again: true}
			errors.As(hub.Repeat(client, func(rec []byte) {
				if rec[0] == FeedSync {
					heads <- len(FeedBody(rec))
				}
			}), &ended)
			hub.End(ended.Reason, ended.Again)
		}()
		return hub, client, heads
	}
	repeater, _, heads := repeated()
	cutOff, link, _ := repeated()

	w.Sync(w.Cut(0), []byte("world@0"))
	early := feedViewer(t, repeater, feedConfig())
	if head := feedHead(t, early); head != "world@0" {
		t.Fatalf("the repeating hub's first subscriber began at %q", head)
	}
	if n := <-heads; n != len("world@0") {
		t.Fatalf("the repeating hub was shown a starting point of %d bytes", n)
	}
	stranded := feedViewer(t, cutOff, feedConfig())
	feedHead(t, stranded)
	_ = link.Close()
	select {
	case <-stranded.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a hub that lost its feed kept its subscriber")
	}
	if ended := (FeedEnded{}); !errors.As(stranded.Err(), &ended) || !ended.Again {
		t.Fatalf("a hub that lost its feed ended as %v, want a feed to find again", stranded.Err())
	}
	w.Frame(testEpoch, []byte("t1"))
	w.Mark(1)
	cut := w.Cut(1)
	w.Frame(testEpoch, []byte("t2"))
	w.Mark(2)
	w.Sync(cut, []byte("world@1"))
	w.Flush()
	feedWant(t, feedTickFrames(t, early, 1), "0x12:t1")
	feedWant(t, feedTickFrames(t, early, 2), "0x12:t2")

	late := feedViewer(t, repeater, feedConfig())
	if head := feedHead(t, late); head != "world@1" {
		t.Fatalf("the repeating hub's newcomer began at %q, want world@1", head)
	}
	feedWant(t, feedTickFrames(t, late, 2), "0x12:t2")
	if head := string(early.TakeHead()); head != "world@1" {
		t.Fatalf("the repeating hub handed a subscriber already reading %q, want world@1", head)
	}

	origin.End("the host left", true)
	for _, port := range []*FeedPort{early, late} {
		select {
		case <-port.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("a repeating hub's subscriber never learned the feed ended")
		}
		if ended := (FeedEnded{}); !errors.As(port.Err(), &ended) || ended.Reason != "the host left" || !ended.Again {
			t.Fatalf("the feed ended as %v, want the publisher's reason", port.Err())
		}
	}
}

// TestAReaderThatCopiesAFeedOnMakesNoInflater: reading a feed's records whole, as a
// hub repeating it does, makes no inflater, which every session copied on would
// hold unused; the first data record inflated makes it.
func TestAReaderThatCopiesAFeedOnMakesNoInflater(t *testing.T) {
	origin, w := feedOrigin(t, feedConfig())
	client, server := net.Pipe()
	if err := origin.Subscribe(server, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	w.Sync(w.Cut(0), []byte("world@0"))
	w.Frame(testEpoch, []byte("t1"))
	w.Mark(1)
	w.Flush()
	r := NewFeedReader(client, feedConfig())
	var data []byte
	for data == nil {
		rec, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		switch rec[0] {
		case FeedCut:
			if err := r.cut(rec); err != nil {
				t.Fatal(err)
			}
		case FeedData:
			data = rec
		}
	}
	if r.src.z != nil {
		t.Fatal("a reader that inflated nothing made an inflater")
	}
	var frames []string
	err := r.data(data, func(_ MessageType, payload []byte) error {
		frames = append(frames, string(payload))
		return nil
	}, func(uint64) error { return nil })
	if err != nil || !slices.Equal(frames, []string{"t1"}) || r.src.z == nil {
		t.Fatalf("the first record inflated: %q, %v", frames, err)
	}
}

// TestAFeedSendsItsExtraFramesOnlyToThoseThatTakeThem: a frame written beside the
// data is released with the tick the next mark closes, after that tick's own, to a
// subscriber that takes extra records, a newcomer and one of a hub repeating the
// feed among them. One that takes none reads the feed as it was, and no frame is
// made while nobody takes any.
func TestAFeedSendsItsExtraFramesOnlyToThoseThatTakeThem(t *testing.T) {
	origin, w := feedOrigin(t, feedConfig())
	made := 0
	extra := func(body string) {
		w.Extra(testControl, func(cut, _ uint64) []byte {
			made++
			return fmt.Appendf(nil, "%s@%d", body, cut)
		})
	}
	w.Sync(w.Cut(0), []byte("world@0"))
	plain := feedViewer(t, origin, feedConfig())
	feedHead(t, plain)
	if extra("unseen"); made != 0 {
		t.Fatal("an extra frame was made with nobody to take it")
	}
	wide := feedViewer(t, origin, feedConfig(), true)
	feedHead(t, wide)
	repeater := NewFeedHub(feedConfig())
	t.Cleanup(func() { repeater.End("the test is over", false) })
	client, server := net.Pipe()
	if err := origin.Subscribe(server, true); err != nil {
		t.Fatal(err)
	}
	go func() { _ = repeater.Repeat(client, nil) }()
	far, narrow := feedViewer(t, repeater, feedConfig(), true), feedViewer(t, repeater, feedConfig())
	feedHead(t, far)
	feedHead(t, narrow)

	w.Frame(testEpoch, []byte("t1"))
	extra("x1")
	w.Mark(1)
	w.Frame(testEpoch, []byte("t2"))
	w.Mark(2)
	extra("x3")
	w.Flush() // an extra record ahead of its tick's mark
	w.Frame(testEpoch, []byte("t3"))
	extra("y3")
	w.Mark(3)
	w.Mark(4)
	late := feedViewer(t, origin, feedConfig(), true)
	feedHead(t, late)
	for _, port := range []*FeedPort{wide, far, late} {
		feedWant(t, feedTickFrames(t, port, 1), "0x12:t1", "0x18:x1@1")
		feedWant(t, feedTickFrames(t, port, 2), "0x12:t2")
		feedWant(t, feedTickFrames(t, port, 3), "0x12:t3", "0x18:x3@1", "0x18:y3@1")
	}
	for _, port := range []*FeedPort{plain, narrow} {
		for n := uint64(1); n <= 3; n++ {
			feedWant(t, feedTickFrames(t, port, n), fmt.Sprintf("0x12:t%d", n))
		}
	}
	if totals := origin.Totals(); totals.Extra == 0 || totals.ExtraPlain == 0 {
		t.Fatalf("the feed counts %d bytes of extra records, %d before deflate", totals.Extra, totals.ExtraPlain)
	}
}

// TestAQuietFeedIsAliveAndASilentOneLost: a hub with nothing to carry still sends,
// so a reader can tell a paused publisher from a dead link, which it gives up on.
func TestAQuietFeedIsAliveAndASilentOneLost(t *testing.T) {
	cfg := feedConfig()
	cfg.Keepalive, cfg.Silence = 10*time.Millisecond, 150*time.Millisecond
	hub, w := feedOrigin(t, cfg)
	w.Sync(w.Cut(0), []byte("world@0"))
	quiet := feedViewer(t, hub, cfg)
	feedHead(t, quiet)

	mute := feedConfig()
	mute.Silence = 50 * time.Millisecond
	silentHub, sw := feedOrigin(t, mute)
	sw.Sync(sw.Cut(0), []byte("world@0"))
	silent := feedViewer(t, silentHub, mute)
	feedHead(t, silent)

	select {
	case <-silent.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a reader waited on a silent feed past its bound")
	}
	time.Sleep(2 * cfg.Silence)
	select {
	case <-quiet.Done():
		t.Fatalf("a quiet feed was given up on: %v", quiet.Err())
	default:
	}
}

// TestASubscriberOwedTooManyBytesIsDropped: a subscriber sent more bytes than a
// starting point and its tail with none written is let go, however few records they
// are, and counted as one a queue behind is. One that reads is owed what is not yet
// written alone, so the others read on past any sum.
func TestASubscriberOwedTooManyBytesIsDropped(t *testing.T) {
	cfg := feedConfig()
	cfg.Marks, cfg.Head, cfg.Tail = 1, 2<<10, 2<<10
	hub, w := feedOrigin(t, cfg)
	w.Sync(w.Cut(0), []byte("world@0"))
	port := feedViewer(t, hub, cfg)
	feedHead(t, port)
	stalled, server := net.Pipe()
	defer stalled.Close()
	if err := hub.Subscribe(server, false); err != nil {
		t.Fatal(err)
	}
	noise := rand.New(rand.NewSource(1))
	for n := uint64(1); n <= 16; n++ {
		body := make([]byte, 1<<10)
		_, _ = noise.Read(body)
		w.Frame(testEpoch, body)
		w.Mark(n)
		feedWant(t, feedTickFrames(t, port, n), fmt.Sprintf("0x12:%s", body))
		if owed := n * 1 << 10; (hub.Subscribers() == 2) != (owed < uint64(cfg.Head+cfg.Tail)) {
			t.Fatalf("with %d bytes sent that one does not read, %d subscribers stand; %d is the most one may be owed", owed, hub.Subscribers(), cfg.Head+cfg.Tail)
		}
	}
	if n, dropped := hub.Subscribers(), hub.Totals().Dropped; n != 1 || dropped != 1 {
		t.Fatalf("%d subscribers remain and %d were let go, want the one that reads and the one that does not", n, dropped)
	}
}

// TestANewcomerIsSentTheLargestStartingPointAndTail: what a hub keeps to begin a
// subscriber with, at its largest, is no more than one may be owed.
func TestANewcomerIsSentTheLargestStartingPointAndTail(t *testing.T) {
	cfg := feedConfig()
	cfg.Head, cfg.Tail = 2<<10, 2<<10
	hub, _ := feedOrigin(t, cfg)
	hub.head, hub.tail = &feedKept{rec: feedRecord(FeedSync, make([]byte, cfg.Head))}, []*feedKept{{rec: make([]byte, cfg.Tail)}}
	stalled, server := net.Pipe()
	defer stalled.Close()
	if err := hub.Subscribe(server, false); err != nil {
		t.Fatal(err)
	}
	if n, dropped := hub.Subscribers(), hub.Totals().Dropped; n != 1 || dropped != 0 {
		t.Fatalf("%d subscribers remain and %d were let go, want the newcomer to stand", n, dropped)
	}
}

// feedCharged is a hub's Charge over a room of most bytes, and what is charged now.
func feedCharged(most int64) (func(int64) bool, *atomic.Int64) {
	used := new(atomic.Int64)
	return func(n int64) bool {
		if n > 0 && used.Load()+n > most {
			return false
		}
		used.Add(n)
		return true
	}, used
}

// feedLink repeats what a test writes on the link returned through a hub of cfg, and
// gives how the feed ended.
func feedLink(t *testing.T, cfg FeedConfig) (*FeedHub, net.Conn, chan error) {
	t.Helper()
	hub := NewFeedHub(cfg)
	near, far := net.Pipe()
	ended := make(chan error, 1)
	go func() {
		ended <- hub.Repeat(near, nil)
		_ = near.Close()
	}()
	t.Cleanup(func() {
		_ = far.Close()
		hub.End("the test is over", false)
	})
	return hub, far, ended
}

// TestARepeatedFeedIsChargedForEachRecordWhileAnythingHoldsIt: a hub that charges for
// what it repeats is charged each record once, however many queues hold it, from
// before it is read to the last that lets go: the starting point, the records since and
// those past a cut, and what a subscriber that does not read is still owed. All of it is
// back once the feed is over, however it ended.
func TestARepeatedFeedIsChargedForEachRecordWhileAnythingHoldsIt(t *testing.T) {
	cfg := feedConfig()
	cfg.Tail, cfg.Queue = 8<<10, 16
	var used *atomic.Int64
	cfg.Charge, used = feedCharged(math.MaxInt64)
	hub, far, ended := feedLink(t, cfg)
	kept := func(what string, sizes ...int) {
		t.Helper()
		want := int64(0)
		for _, n := range sizes {
			want += feedCharge(1 + binary.MaxVarintLen64 + n)
		}
		feedEventually(t, fmt.Sprintf("a charge of %d bytes for %s", want, what), func() bool { return used.Load() == want })
	}
	put := func(kind byte, size int) {
		t.Helper()
		if _, err := far.Write(feedRecord(kind, make([]byte, size))); err != nil {
			t.Fatal(err)
		}
	}
	put(FeedCut, 1)
	put(FeedData, 700)
	kept("records whose starting point has not come", 1, 700)
	const start = 2 * feedGather // written by itself, so what follows it stays queued
	put(FeedSync, start)
	kept("a starting point and its records", 1, 700, start)

	stalled, reads := [3]net.Conn{}, make(chan int64, 1)
	for i := range stalled {
		near, server := net.Pipe()
		if err := hub.Subscribe(server, false); err != nil {
			t.Fatal(err)
		}
		stalled[i] = near
	}
	put(FeedData, 900)
	kept("records three subscribers are owed too", 1, 700, start, 900)
	put(FeedCut, 2)
	put(FeedSync, 6000)
	kept("what the subscribers alone hold beside the newer starting point", 1, 700, start, 900, 2, 6000)
	go func() {
		n, _ := io.Copy(io.Discard, stalled[0])
		reads <- n
	}()
	_ = stalled[1].Close()
	kept("what one slow subscriber still holds", 1, 700, start, 900, 2, 6000)
	_ = stalled[2].Close()
	kept("the newer starting point and its cut", 2, 6000)
	put(FeedCut, 3)
	put(FeedData, cfg.Tail)
	kept("no record, a tail outgrown behind the starting point and past the cut")

	const parted = feedGather/2 + 1 // two of which are not gathered together
	for _, gone := range []string{"past its queue", "as its writer holds a record it has yet to write"} {
		put(FeedCut, 2)
		put(FeedSync, 6000)
		near, server := net.Pipe()
		if err := hub.Subscribe(server, false); err != nil {
			t.Fatal(err)
		}
		switch gone {
		case "past its queue":
			for range 2 * cfg.Queue { // of which its writer gathers three at most
				put(FeedData, feedGather/4)
			}
		default:
			put(FeedData, parted)
			put(FeedData, parted)
			begun := int64(len(feedRecord(FeedSync, make([]byte, 6000))) + len(feedRecord(FeedCut, make([]byte, 2))))
			feedEventually(t, "all it is owed queued", func() bool {
				hub.mu.Lock()
				defer hub.mu.Unlock()
				for s := range hub.subs {
					if s.conn == server && s.owed.Load() > begun+2*parted {
						return true
					}
				}
				return false
			})
			// What it began from, and a byte of the write that left the last record waiting.
			_, _ = io.CopyN(io.Discard, near, begun+1)
			_ = near.Close()
		}
		kept("no record of a subscriber gone " + gone)
	}
	put(FeedCut, 2)
	put(FeedSync, 6000)

	if _, err := far.Write(feedRecord(FeedData, make([]byte, 4000))[:100]); err != nil {
		t.Fatal(err)
	}
	kept("a record on its way in", 2, 6000, 4000)
	_ = far.Close()
	if err := <-ended; !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("the link lost ended the feed as %v", err)
	}
	hub.End("The feed was lost", true)
	hub.Settled()
	if n := used.Load(); n != 0 || <-reads == 0 {
		t.Fatalf("%d bytes stay charged for a feed that is over", n)
	}
}

// TestARepeatedFeedEndsWhereItsChargeHasNoRoom: a record there is no room for is not
// read, and ends the feed; its subscribers are told so, and what was charged is back.
func TestARepeatedFeedEndsWhereItsChargeHasNoRoom(t *testing.T) {
	cfg := feedConfig()
	var used *atomic.Int64
	cfg.Charge, used = feedCharged(4 << 10)
	hub, far, ended := feedLink(t, cfg)
	port := feedViewer(t, hub, cfg)
	_, _ = far.Write(append(feedRecord(FeedCut, []byte{0}), feedRecord(FeedSync, []byte("world@0"))...))
	feedHead(t, port)
	_, _ = far.Write(feedRecord(FeedSync, make([]byte, 4<<10))[:3])
	if err := <-ended; !errors.Is(err, ErrFeedNoRoom) {
		t.Fatalf("a record past the room left ended the feed as %v", err)
	}
	hub.End("no room", true)
	hub.Settled()
	if n := used.Load(); n != 0 {
		t.Fatalf("%d bytes stay charged for a feed that is over", n)
	}
}

// TestARepeatedFeedsChargeIsBackAfterAPanic: a record being shown as the hub's caller
// panics is given back with the rest.
func TestARepeatedFeedsChargeIsBackAfterAPanic(t *testing.T) {
	cfg := feedConfig()
	var used *atomic.Int64
	cfg.Charge, used = feedCharged(math.MaxInt64)
	hub := NewFeedHub(cfg)
	near, far := net.Pipe()
	defer far.Close()
	go func() { _, _ = far.Write(feedRecord(FeedData, make([]byte, 900))) }()
	held := int64(0)
	func() {
		defer func() { _ = recover() }()
		_ = hub.Repeat(near, func([]byte) { held = used.Load(); panic("a record it cannot show") })
	}()
	hub.End("the feed was lost", true)
	hub.Settled()
	if n := used.Load(); n != 0 || held == 0 {
		t.Fatalf("%d of %d bytes stay charged after a panic", n, held)
	}
}

// putOff is a link whose write deadline is set after before has run.
type putOff struct {
	net.Conn
	before func()
}

func (c putOff) SetWriteDeadline(t time.Time) error {
	c.before()
	return c.Conn.SetWriteDeadline(t)
}

// TestASubscriberLetGoAsItIsWrittenToEndsAtOnce: one dropped as its writer sets a
// write's deadline, which the drop's own came before, is not written to, so what it
// holds is given back there and not a WriteTimeout later.
func TestASubscriberLetGoAsItIsWrittenToEndsAtOnce(t *testing.T) {
	hub := NewFeedHub(feedConfig())
	hub.Publish(feedRecord(FeedSync, []byte("world@0")))
	near, server := net.Pipe()
	defer near.Close()
	drop := func() {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		for s := range hub.subs {
			hub.dropLocked(s)
		}
	}
	if err := hub.Subscribe(putOff{server, drop}, false); err != nil {
		t.Fatal(err)
	}
	settled := make(chan struct{})
	go func() { hub.writers.Wait(); close(settled) }()
	select {
	case <-settled:
	case <-time.After(2 * time.Second):
		t.Fatal("a subscriber let go is written to until its write's deadline")
	}
	hub.End("the test is over", false)
}

// writeSizes is a link that keeps the size of each write to it.
type writeSizes struct {
	net.Conn
	sizes chan int
}

func (c writeSizes) Write(p []byte) (int, error) {
	c.sizes <- len(p)
	return c.Conn.Write(p)
}

// TestASubscribersWriterCopiesNoMoreThanItGathers: a subscriber's writer gathers the
// records that fit feedGather together, leaving one that does not for the next write,
// and writes a larger record in parts of that, so a slow one holds no copy of its own of
// a large record.
func TestASubscribersWriterCopiesNoMoreThanItGathers(t *testing.T) {
	hub, _ := feedOrigin(t, feedConfig())
	near, server := net.Pipe()
	sizes := make(chan int, 256)
	if err := hub.Subscribe(writeSizes{server, sizes}, false); err != nil {
		t.Fatal(err)
	}
	sent := 0
	publish := func(kind byte, bodies ...int) (whole int) {
		for _, n := range bodies {
			rec := feedRecord(kind, make([]byte, n))
			whole += len(rec)
			hub.Publish(rec)
		}
		sent += whole
		return whole
	}
	// The first is written part by part as it is read, the others queued meanwhile.
	writes := []int{publish(FeedSync, 5*feedGather), publish(FeedData, 10, 20<<10, 200), publish(FeedData, feedDataMax), publish(FeedData, 10)}
	if n, err := io.CopyN(io.Discard, near, int64(sent)); err != nil {
		t.Fatalf("the subscriber read %d of %d bytes: %v", n, sent, err)
	}
	for i, whole := range writes {
		for ; whole > 0; whole -= feedGather {
			if n := <-sizes; n != min(whole, feedGather) {
				t.Fatalf("write %d put %d bytes on the link, want %d", i, n, min(whole, feedGather))
			}
		}
	}
}

// TestAFeedRecordWithDeflatePastItsFlushIsRefused: a record's deflate ends where its
// flush does, and one that carries more is refused, a data record and an extra one alike.
func TestAFeedRecordWithDeflatePastItsFlushIsRefused(t *testing.T) {
	frame := []byte{feedFrame, byte(testControl), 1, 'a'}
	for _, kind := range []byte{FeedData, FeedExtra} {
		for past, refused := range map[int]bool{0: false, feedUnread + 1: true, 1 << 10: true} {
			r := NewFeedReader(bytes.NewReader(new(feedForge).record(kind, 1, frame, make([]byte, past)...)), feedConfig())
			rec, err := r.Next()
			if err != nil {
				t.Fatal(err)
			}
			read := map[byte]func([]byte, func(MessageType, []byte) error, func(uint64) error) error{FeedData: r.data, FeedExtra: r.extra}[kind]
			err = read(rec, func(MessageType, []byte) error { return nil }, func(uint64) error { return nil })
			if (err != nil) != refused {
				t.Errorf("a record of kind %d with %d bytes past its flush: %v; want it refused %v", kind, past, err, refused)
			}
		}
	}
}

// TestAFeedRecordThatEndsOnTheInflatersWindowIsRead: such a record is delivered
// before the end of its last block and its flush are read. What that leaves, feedUnread
// at its most, is read with the next record, and neither is refused.
func TestAFeedRecordThatEndsOnTheInflatersWindowIsRead(t *testing.T) {
	cfg := feedConfig()
	cfg.Marks = 1
	noise, most := rand.New(rand.NewSource(1)), 0
	for n := range 128 {
		body := make([]byte, flateWindow-6) // a frame's head is 5 bytes here, its mark 1
		for i := range body {
			// Never the mark's byte, whose code is then as long as a code may be
			body[i] = 1 + byte(min(noise.ExpFloat64()*float64(n%16), 254))
		}
		r := NewFeedReader(bytes.NewReader(feedWire(t, cfg, func(w *FeedWriter) {
			w.Sync(w.Cut(0), []byte("world@0"))
			w.Frame(testEpoch, body)
			w.Mark(1)
			w.Frame(testEpoch, []byte("next"))
			w.Mark(2)
		})), cfg)
		var frames [][]byte
		for rec, err := r.Next(); !errors.Is(err, io.EOF); rec, err = r.Next() {
			if err == nil && rec[0] == FeedData {
				err = r.data(rec, func(_ MessageType, payload []byte) error {
					frames = append(frames, bytes.Clone(payload))
					return nil
				}, func(uint64) error { return nil })
				most = max(most, len(r.src.buf)-r.src.off)
			}
			if err != nil {
				t.Fatalf("record %d: %v", n, err)
			}
		}
		if !slices.EqualFunc(frames, [][]byte{body, []byte("next")}, bytes.Equal) {
			t.Fatalf("record %d: %d frames read, want the two written", n, len(frames))
		}
	}
	if most != feedUnread {
		t.Fatalf("a flush left %d bytes unread at most, want records that leave %d", most, feedUnread)
	}
}

// feedHolds fails unless what p holds beside its starting point, summed from the
// fields themselves, is under the ceiling and as p counts it, its ticks within the
// backlog, and r keeps no more deflate than a flush unread.
func feedHolds(t testing.TB, p *FeedPort, r *FeedReader) {
	t.Helper()
	payload, items, entries := 0, 0, 0
	sum := func(frames []Message) {
		for _, m := range frames {
			payload, items, entries = payload+len(m.Payload), items+1, entries+int(unsafe.Sizeof(m))
		}
	}
	for _, loose := range [][]Message{p.open.out, p.xopen, p.out} {
		sum(loose)
	}
	for _, ticks := range [][]feedTick{p.ticks, p.extra} {
		for _, tick := range ticks {
			items, entries = items+1, entries+int(unsafe.Sizeof(tick))
			sum(tick.frames)
		}
	}
	if payload+entries > feedHeldMax || len(p.ticks) > p.backlog {
		t.Fatalf("the port holds %d bytes and %d ticks, past %d or %d", payload+entries, len(p.ticks), feedHeldMax, p.backlog)
	}
	if want := payload + items*feedHeldItem; p.held != want {
		t.Fatalf("the port counts %d bytes held and holds %d", p.held, want)
	}
	if left := max(len(r.src.buf)-r.src.off, len(r.xsrc.buf)-r.xsrc.off); left > feedUnread && p.err == nil {
		t.Fatalf("the reader keeps %d bytes of deflate unread", left)
	}
}

// feedFollow has a port read wire, its run taking every tick or none, and returns
// what ended it: the port is held to feedHolds after each record and each tick, and
// lets go of what its run took.
func feedFollow(t testing.TB, wire []byte, followed bool) error {
	t.Helper()
	cfg := DefaultFeedConfig()
	cfg.Head = 1 << 16
	near, far := net.Pipe()
	defer near.Close()
	defer far.Close()
	p := &FeedPort{conn: near, kinds: testConfig().Kinds, backlog: cfg.Backlog, heads: make(chan struct{}, 1)}
	r := NewFeedReader(bytes.NewReader(wire), cfg)
	for {
		rec, err := r.Next()
		if err == nil {
			err = p.take(r, rec)
		}
		p.err = err
		if feedHolds(t, p, r); err != nil {
			return err
		}
		if followed && !p.taken && p.TakeHead() != nil {
			p.Inject(testEpoch, []byte("what the starting point carried beside its state"))
		}
		var some [3]Inbound
		for followed && p.taken && len(p.ticks) > 0 {
			ticks := p.ticks
			if !p.Ready(ticks[0].tick) || ticks[0].frames != nil {
				t.Fatal("a tick whose mark came was not released, or the port keeps it still")
			}
			out := p.out
			for _, drained := range out[:p.Drain(some[:])] {
				if drained.Payload != nil {
					t.Fatal("the port keeps a frame its run drained")
				}
			}
			feedHolds(t, p, r)
		}
	}
}

// FuzzFeedRecords: whatever bytes a feed carries, its port ends in an error or
// stands, and holds a bounded amount after each record, whether a run follows it or
// not. A feed a host wrote is read to its end, and one that passes a bound ends there.
func FuzzFeedRecords(f *testing.F) {
	whole := feedWire(f, feedConfig(), func(w *FeedWriter) {
		w.Sync(w.Cut(40), []byte("world@40"))
		for tick := uint64(41); tick < 60; tick++ {
			w.Frame(testEpoch, fmt.Appendf(nil, "epoch %d", tick))
			w.Frame(testControl, bytes.Repeat([]byte("control"), int(tick)))
			w.Extra(testControl, func(cut, _ uint64) []byte { return fmt.Appendf(nil, "extra %d@%d", tick, cut) })
			w.Mark(tick)
			if tick == 50 {
				w.Sync(w.Cut(tick), []byte("world@50"))
			}
		}
		w.Mark(1) // a new game
	})
	for _, followed := range []bool{true, false} {
		if err := feedFollow(f, whole, followed); !errors.As(err, new(FeedEnded)) {
			f.Fatalf("a whole feed, followed %v, ended as %v", followed, err)
		}
		f.Add(whole, followed)
	}
	var (
		alone = []byte{feedFrame, byte(testControl), 0}
		large = bytes.Repeat(append([]byte{feedFrame, byte(testControl), 0x80, 0x80, 3}, make([]byte, 3<<14)...), 21)
		small = bytes.Repeat(append([]byte{feedFrame, byte(testEpoch), 100}, make([]byte, 100)...), 10_000)
	)
	for _, past := range []struct { // a kind of record, and how many of it pass a bound
		kind  byte
		plain []byte
		times int
	}{
		{FeedData, make([]byte, feedDataMax), 1}, // a million marks
		{FeedData, bytes.Repeat(alone, feedDataMax/len(alone)), 1},
		{FeedData, large, 17},
		{FeedData, small, 17},
		{FeedExtra, bytes.Repeat([]byte{feedMark, 9}, feedDataMax/2), 1},
		{FeedExtra, bytes.Repeat(alone, feedDataMax/len(alone)), 1},
		{FeedExtra, large, 17},
	} {
		var forge feedForge
		wire := append(feedRecord(FeedSync, []byte("world@0")), feedRecord(FeedCut, []byte{0})...)
		for range past.times {
			wire = append(wire, forge.record(past.kind, 1, past.plain)...)
		}
		if err := feedFollow(f, wire, false); err == nil || errors.Is(err, io.EOF) {
			f.Fatalf("%d records of kind %d and %d bytes ended as %v, want the port ended at its bound", past.times, past.kind, len(past.plain), err)
		}
		f.Add(wire, false)
	}
	f.Fuzz(func(t *testing.T, wire []byte, followed bool) { _ = feedFollow(t, wire, followed) })
}
