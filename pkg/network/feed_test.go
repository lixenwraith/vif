package network

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"
)

// feedConfig is a feed whose data records close every second mark and which sends
// no keepalive, so a test reads exactly what it wrote.
func feedConfig() FeedConfig {
	cfg := DefaultFeedConfig()
	cfg.Marks, cfg.Keepalive = 2, 0
	return cfg
}

// feedOrigin is a hub with its writer, ended with the test.
func feedOrigin(t *testing.T, cfg FeedConfig) (*FeedHub, *FeedWriter) {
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
	if r.z != nil {
		t.Fatal("a reader that inflated nothing made an inflater")
	}
	var frames []string
	err := r.data(data, func(kind MessageType, payload []byte) { frames = append(frames, string(payload)) }, func(uint64) {})
	if err != nil || !slices.Equal(frames, []string{"t1"}) || r.z == nil {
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
		w.Extra(testControl, func(cut uint64) []byte {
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
