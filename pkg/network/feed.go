package network

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// A feed is one stream encoded once and copied to every subscriber, as records of
// [kind:1][length:uvarint][body]. It runs one way: a subscriber sends nothing, so
// what a subscriber costs is its copy of bytes the others are sent too.
const (
	FeedSync byte = 1 // a starting point: the publisher's state as of the cut before it
	FeedData byte = 2 // frames and tick marks, deflated against the data since the cut
	FeedCut  byte = 3 // the tick the stream stands at; the deflate history restarts
	FeedEnd  byte = 4 // the feed is over; the body says whether it comes back, and why
	FeedKeep byte = 5 // nothing to carry: the feed is alive
	// FeedExtra is frames beside the data, deflated in a stream of their own since
	// the cut, which a hub sends only to the subscribers that take them.
	FeedExtra byte = 6
)

// A data record's body is the tick its first mark closes and its plain length, as
// uvarints, then its deflate: a frame as [1][kind][length:uvarint][payload], and a
// mark as [0], which closes the tick after the one the mark before it closed. An
// extra record's is its plain length and its deflate: frames, and after those due
// by a tick that tick's mark, [0][tick:uvarint]; a tick with none has no mark.
const (
	feedMark  byte = 0
	feedFrame byte = 1

	feedChunkBytes = 64 << 10 // plain bytes that send a data record before its marks do
	feedDataMax    = 1 << 20  // the largest record but a starting point, plain or deflated
	feedGather     = 32 << 10 // bytes a subscriber's writer gathers into one write
	feedKeep       = 4 << 10  // of its gathering, what the writer keeps between writes

	// feedHeldMax is the most a port holds beside its starting point: each frame's
	// payload, and feedHeldItem for each frame and each tick, its entry in a slice
	// that grows ahead of what it holds.
	feedHeldMax  = 16 * feedDataMax
	feedHeldItem = 64

	// feedUnread is the most deflate a record leaves once its plain length is read: a
	// flush ends the last block, a code of 15 bits at most, and adds an empty one, 3
	// bits and then 4 bytes. A record that ends on the inflater's window is delivered
	// before those are read, and any other after them.
	feedUnread = 7
)

var (
	ErrFeedFull  = errors.New("the feed has every subscriber it takes")
	ErrFeedEnded = errors.New("the feed has ended")
	// ErrFeedNoRoom ends a repeated feed whose next record Charge refused.
	ErrFeedNoRoom = errors.New("there is no room to keep the feed")
)

// FeedEnded is how a feed its publisher ended reads: the reason it gave, and Again
// where the publisher is to serve it anew where a subscriber found it.
type FeedEnded struct {
	Reason string
	Again  bool
}

func (e FeedEnded) Error() string { return e.Reason }

// FeedConfig sizes a feed; DefaultFeedConfig fills it.
type FeedConfig struct {
	Level        int           // deflate level of the data records
	Marks        int           // tick marks a data record gathers before it is sent
	Subscribers  int           // how many may subscribe at once
	Queue        int           // records a subscriber may fall behind before it is dropped
	Tail         int           // bytes of records a starting point is kept under
	Head         int           // the largest starting point a reader takes
	Backlog      int           // whole ticks a port holds before its run is too far behind
	Keepalive    time.Duration // the longest a live feed stays silent
	Silence      time.Duration // how long a reader waits on a silent feed before it is lost
	WriteTimeout time.Duration // how long one write to a subscriber may take

	// Charge is asked for a record's bytes before a hub repeating a feed reads it, which
	// ends the feed where it says no, and given them back, negative, once neither the hub
	// nor a subscriber's queue holds it: once a record, however many do. It must not call
	// the hub. Nil charges nothing.
	Charge func(bytes int64) bool
}

func DefaultFeedConfig() FeedConfig {
	return FeedConfig{
		Level: flate.DefaultCompression, Marks: 10, Subscribers: 64, Queue: 256,
		Tail: 4 << 20, Head: 32 << 20, Backlog: 1200,
		Keepalive: 2 * time.Second, Silence: 10 * time.Second, WriteTimeout: 5 * time.Second,
	}
}

// owed is the most bytes a feed owes one subscriber, a newcomer: its starting point's
// whole record and the tail that is kept under.
func (c FeedConfig) owed() int64 { return int64(1 + binary.MaxVarintLen64 + c.Head + c.Tail) }

// FeedTotals are a feed's bytes, each counted once however many subscribers it has:
// its frames and marks before deflate, the records they became, its starting points,
// and its extra records, deflated and before. Out is every copy written to its
// subscribers, Dropped the subscribers let go too far behind, Refused those turned away.
type FeedTotals struct{ Plain, Stream, Heads, Extra, ExtraPlain, Out, Dropped, Refused uint64 }

// feedRecord frames one record.
func feedRecord(kind byte, body ...[]byte) []byte {
	n := 0
	for _, b := range body {
		n += len(b)
	}
	rec := binary.AppendUvarint(append(make([]byte, 0, 1+binary.MaxVarintLen64+n), kind), uint64(n))
	for _, b := range body {
		rec = append(rec, b...)
	}
	return rec
}

// FeedBody is a record's body.
func FeedBody(rec []byte) []byte {
	if len(rec) < 2 {
		return nil
	}
	_, n := binary.Uvarint(rec[1:])
	return rec[1+max(n, 0):]
}

// feedKept is one record as a hub keeps it: charged is what it was charged (Charge), 0
// for nothing, and holds how many of the hub's lists and its subscribers' queues have it.
type feedKept struct {
	rec     []byte
	charged int64
	holds   atomic.Int32
}

// feedCharge is what a record held in size bytes is charged, its entries beside it.
func feedCharge(size int) int64 { return int64(size) + feedHeldItem }

// FeedWriter encodes one feed for its hub. Frames gather under the tick mark that
// follows them into data records, each deflated against those since the last cut.
type FeedWriter struct {
	hub   *FeedHub
	every int

	mu      sync.Mutex
	z       *flate.Writer
	seg     bytes.Buffer // the record in progress, deflated
	scratch []byte
	plain   int    // bytes deflated into it
	marks   int    // tick marks in it
	tick    uint64 // the last tick marked
	cuts    uint64

	xz     *flate.Writer // the extra records' deflate, made with the first frame
	xseg   bytes.Buffer
	xplain int  // bytes deflated into the extra record in progress
	xopen  bool // an extra frame waits for its tick's mark
}

func NewFeedWriter(hub *FeedHub) *FeedWriter {
	w := &FeedWriter{hub: hub, every: max(hub.cfg.Marks, 1)}
	z, err := flate.NewWriter(&w.seg, hub.cfg.Level)
	if err != nil {
		z, _ = flate.NewWriter(&w.seg, flate.DefaultCompression)
	}
	w.z = z
	return w
}

func (w *FeedWriter) Hub() *FeedHub { return w.hub }

// Frame adds one frame to the tick the next mark closes.
func (w *FeedWriter) Frame(kind MessageType, payload []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.scratch = binary.AppendUvarint(append(w.scratch[:0], feedFrame, byte(kind)), uint64(len(payload)))
	w.write(w.scratch)
	w.write(payload)
	if w.plain >= feedChunkBytes {
		w.flush()
	}
}

// Extra adds one frame beside the tick the next mark closes, the one frame makes
// under the cut and past the tick the stream stands at, nil for none, and reports a
// frame too large for a record. Nothing is made while no subscriber takes extra records.
func (w *FeedWriter) Extra(kind MessageType, frame func(cut, tick uint64) []byte) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hub.extras.Load() == 0 {
		return true
	}
	payload := frame(w.cuts, w.tick)
	switch {
	case payload == nil:
		return true
	case len(payload) > feedDataMax-feedChunkBytes:
		return false
	}
	if w.xz == nil {
		w.xz, _ = flate.NewWriter(&w.xseg, flate.DefaultCompression)
	}
	w.scratch = binary.AppendUvarint(append(w.scratch[:0], feedFrame, byte(kind)), uint64(len(payload)))
	w.xwrite(w.scratch)
	w.xwrite(payload)
	if w.xopen = true; w.xplain >= feedChunkBytes {
		w.flushExtra()
	}
	return true
}

// Mark closes tick: every frame added since the mark before it is due by it. A tick
// that does not follow the last one cuts the stream there, as a new game's first does.
func (w *FeedWriter) Mark(tick uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if tick != w.tick+1 {
		w.flush()
		w.cut(tick - 1)
	}
	w.write([]byte{feedMark})
	if w.xopen {
		w.scratch = binary.AppendUvarint(append(w.scratch[:0], feedMark), tick)
		w.xwrite(w.scratch)
		w.xopen = false
	}
	w.tick, w.marks = tick, w.marks+1
	if w.marks >= w.every {
		w.flush()
	}
}

// Flush sends what has gathered, for a publisher whose ticks have stopped.
func (w *FeedWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flush()
}

// Cut opens a starting point at tick, where the stream stands: what gathered before
// it is sent and the deflate history restarts. It returns the cut's number, which
// Sync publishes the starting point under.
func (w *FeedWriter) Cut(tick uint64) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flush()
	w.cut(tick)
	return w.cuts
}

// Sync publishes the starting point taken at cut, unless a later cut replaced it.
func (w *FeedWriter) Sync(cut uint64, body []byte) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if cut != w.cuts {
		return false
	}
	w.hub.Publish(feedRecord(FeedSync, body))
	return true
}

func (w *FeedWriter) write(p []byte) {
	n, _ := w.z.Write(p) // into a buffer: it cannot fail
	w.plain += n
	w.hub.plain.Add(uint64(n))
}

func (w *FeedWriter) xwrite(p []byte) {
	n, _ := w.xz.Write(p) // into a buffer: it cannot fail
	w.xplain += n
	w.hub.xplain.Add(uint64(n))
}

// flushExtra sends the extra record in progress, ahead of the data record that
// closes its ticks. Caller holds mu.
func (w *FeedWriter) flushExtra() {
	if w.xplain == 0 {
		return
	}
	_ = w.xz.Flush()
	w.hub.Publish(feedRecord(FeedExtra, binary.AppendUvarint(w.scratch[:0], uint64(w.xplain)), w.xseg.Bytes()))
	w.xseg.Reset()
	w.xplain = 0
}

// flush sends the records in progress. Caller holds mu.
func (w *FeedWriter) flush() {
	w.flushExtra()
	if w.plain == 0 {
		return
	}
	_ = w.z.Flush()
	head := binary.AppendUvarint(w.scratch[:0], w.tick-uint64(w.marks)+1)
	head = binary.AppendUvarint(head, uint64(w.plain))
	w.hub.Publish(feedRecord(FeedData, head, w.seg.Bytes()))
	w.scratch = head
	w.seg.Reset()
	w.plain, w.marks = 0, 0
}

// cut publishes the cut record and restarts the deflate. Caller holds mu.
func (w *FeedWriter) cut(tick uint64) {
	w.hub.Publish(feedRecord(FeedCut, binary.AppendUvarint(nil, tick)))
	w.z.Reset(&w.seg)
	if w.xz != nil {
		w.xz.Reset(&w.xseg)
	}
	w.tick = tick
	w.cuts++
}

// FeedHub copies one feed to its subscribers, starting points included. It keeps the
// newest of those and the records since its cut, which is where a newcomer begins; a
// subscriber that falls too far behind is dropped rather than waited for.
type FeedHub struct {
	cfg FeedConfig

	mu    sync.Mutex
	subs  map[*feedSub]bool // true once sent its starting point
	head  *feedKept         // the newest starting point, nil until one and once its tail outgrew
	tail  []*feedKept       // the records since head's cut, the cut first
	pend  []*feedKept       // the records since a cut whose starting point has not come
	size  int               // bytes in tail
	ahead int               // bytes in pend
	open  bool              // pend is being kept
	fresh bool              // no cut or starting point has passed: a copy's first comes before its cut
	ended bool
	last  time.Time // the last record's wall time

	want chan struct{}
	stop chan struct{}
	// writers is the subscribers' writers still running, which Settled waits out.
	writers sync.WaitGroup

	plain, stream, heads, extra, xplain, out, dropped, refused atomic.Uint64
	// extras is how many subscribers take extra records, which none makes them for.
	extras atomic.Int32
}

func NewFeedHub(cfg FeedConfig) *FeedHub {
	h := &FeedHub{
		cfg: cfg, subs: make(map[*feedSub]bool), fresh: true,
		last: time.Now(), // [wall] the link, not the game
		want: make(chan struct{}, 1), stop: make(chan struct{}),
	}
	if cfg.Keepalive > 0 {
		go h.keepalive()
	}
	return h
}

// hold counts one more list or queue that has k, where it was charged for.
func (h *FeedHub) hold(k *feedKept) {
	if k.charged > 0 {
		k.holds.Add(1)
	}
}

// release lets go of each of ks, giving back what the last to hold one was charged.
func (h *FeedHub) release(ks ...*feedKept) {
	if h.cfg.Charge == nil {
		return
	}
	for _, k := range ks {
		if k != nil && k.charged > 0 && k.holds.Add(-1) == 0 {
			h.cfg.Charge(-k.charged)
		}
	}
}

// Publish copies one whole record to the subscribers it is for, and keeps it where a
// newcomer needs it. The hub holds rec from here on.
func (h *FeedHub) Publish(rec []byte) {
	if len(rec) != 0 {
		h.publish(&feedKept{rec: rec})
	}
}

func (h *FeedHub) publish(k *feedKept) {
	rec := k.rec
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ended {
		return
	}
	h.last = time.Now() // [wall]
	switch rec[0] {
	case FeedSync:
		h.heads.Add(uint64(len(rec)))
		h.start(k)
		for s, started := range h.subs {
			switch {
			case started:
				h.send(s, k)
			case h.head != nil:
				h.begin(s)
			}
		}
		return
	case FeedEnd:
		h.ended = true
		close(h.stop)
		h.forget()
		for s := range h.subs {
			if h.send(s, k) {
				close(s.ch)
			}
		}
		return
	case FeedCut:
		h.release(h.pend...)
		h.pend, h.ahead, h.open, h.fresh = nil, 0, true, false
	}
	if rec[0] == FeedExtra {
		h.extra.Add(uint64(len(rec)))
	} else {
		h.stream.Add(uint64(len(rec)))
	}
	if rec[0] != FeedKeep {
		h.keep(k)
	}
	for s, started := range h.subs {
		if started && s.takes(rec) {
			h.send(s, k)
		}
	}
}

// start makes k the starting point if the records since its cut are held: a cut
// whose records outgrew the tail has none a newcomer could begin from.
func (h *FeedHub) start(k *feedKept) {
	begins, tail, size := h.open || h.fresh, h.pend, h.ahead
	h.pend = nil // the tail's from here
	h.forget()
	if begins {
		h.hold(k)
		h.head, h.tail, h.size = k, tail, size
	}
	h.fresh = false
}

// forget lets go of what a newcomer would begin from. Caller holds mu.
func (h *FeedHub) forget() {
	h.release(h.head)
	h.release(h.tail...)
	h.release(h.pend...)
	h.head, h.tail, h.size = nil, nil, 0
	h.pend, h.ahead, h.open = nil, 0, false
}

// keep holds k for the newcomers that begin before it, under the tail's bounds.
func (h *FeedHub) keep(k *feedKept) {
	over := func(n, records int) bool { return n > h.cfg.Tail || records >= h.cfg.Queue/2 }
	if h.head != nil {
		h.hold(k)
		h.tail, h.size = append(h.tail, k), h.size+len(k.rec)
		if over(h.size, len(h.tail)) {
			h.release(h.head)
			h.release(h.tail...)
			h.head, h.tail, h.size = nil, nil, 0
		}
	}
	if h.open {
		h.hold(k)
		h.pend, h.ahead = append(h.pend, k), h.ahead+len(k.rec)
		if over(h.ahead, len(h.pend)) {
			h.release(h.pend...)
			h.pend, h.ahead, h.open = nil, 0, false
		}
	}
}

// begin sends a subscriber the starting point and what followed it.
func (h *FeedHub) begin(s *feedSub) {
	h.subs[s] = true
	if !h.send(s, h.head) {
		return
	}
	for _, k := range h.tail {
		if s.takes(k.rec) && !h.send(s, k) {
			return
		}
	}
}

// send queues k for one subscriber, dropping one whose queue is full, or who would
// wait for more bytes than a feed owes.
func (h *FeedHub) send(s *feedSub, k *feedKept) bool {
	if s.owed.Add(int64(len(k.rec))) <= h.cfg.owed() {
		h.hold(k)
		select {
		case s.ch <- k:
			return true
		default:
			h.release(k)
		}
	}
	h.dropped.Add(1)
	h.dropLocked(s)
	return false
}

// Subscribe copies the feed to conn from its newest starting point, or from the
// next one when it has none, its extra records too where extra says the subscriber
// takes them. The hub owns conn from here on.
func (h *FeedHub) Subscribe(conn net.Conn, extra bool) error {
	s := &feedSub{conn: conn, ch: make(chan *feedKept, h.cfg.Queue), gone: make(chan struct{}), extra: extra}
	h.mu.Lock()
	switch {
	case h.ended:
		h.mu.Unlock()
		return ErrFeedEnded
	case len(h.subs) >= h.cfg.Subscribers:
		h.mu.Unlock()
		h.refused.Add(1)
		return ErrFeedFull
	}
	h.subs[s] = false
	if extra {
		h.extras.Add(1)
	}
	if h.head != nil {
		h.begin(s)
	} else {
		select {
		case h.want <- struct{}{}:
		default:
		}
	}
	h.writers.Add(1) // under mu, so none is added once the feed ended
	h.mu.Unlock()
	go s.write(h)
	go s.watch(h)
	return nil
}

// Wanted signals a subscriber waiting on a starting point the hub does not have.
func (h *FeedHub) Wanted() <-chan struct{} { return h.want }

// Waiting reports whether a subscriber has no starting point yet.
func (h *FeedHub) Waiting() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, started := range h.subs {
		if !started {
			return true
		}
	}
	return false
}

func (h *FeedHub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Idle reports a feed with no subscriber, and drops its starting point: its writer
// may stop then, and a feed that stopped cannot be begun from where it was.
func (h *FeedHub) Idle() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.subs) != 0 {
		return false
	}
	h.forget()
	return true
}

// End tells every subscriber why the feed is over, and whether its publisher is to
// serve it anew where they found it, and closes it.
func (h *FeedHub) End(reason string, again bool) {
	flag := []byte{0}
	if again {
		flag[0] = 1
	}
	h.Publish(feedRecord(FeedEnd, flag, []byte(reason)))
}

// Settled waits, after End, until every subscriber was written what it was owed,
// the feed's end last, and let go: each write is held to WriteTimeout, so it
// returns. What a run closing the link its subscribers ride waits for.
func (h *FeedHub) Settled() { h.writers.Wait() }

// Extras is how many subscribers take extra records.
func (h *FeedHub) Extras() int { return int(h.extras.Load()) }

func (h *FeedHub) Totals() FeedTotals {
	return FeedTotals{Plain: h.plain.Load(), Stream: h.stream.Load(), Heads: h.heads.Load(),
		Extra: h.extra.Load(), ExtraPlain: h.xplain.Load(),
		Out: h.out.Load(), Dropped: h.dropped.Load(), Refused: h.refused.Load()}
}

// Repeat publishes the feed conn carries as this hub's own, each record as it came
// and none inflated, until that feed ends, returning the FeedEnded its end says, or
// is lost, returning the read's error, or Charge has no room for a record of it,
// ErrFeedNoRoom. each is shown every record before the subscribers are sent it. The
// caller tells them the end (End) and closes conn.
func (h *FeedHub) Repeat(conn net.Conn, each func(rec []byte)) error {
	r := NewFeedReader(conn, h.cfg)
	r.charge = h.cfg.Charge
	var k *feedKept // the record read, until it is published
	defer func() { h.release(k) }()
	for {
		if h.cfg.Silence > 0 {
			_ = conn.SetReadDeadline(time.Now().Add(h.cfg.Silence)) // [wall] the link, not the game
		}
		rec, err := r.Next()
		if err != nil {
			return err
		}
		k = &feedKept{rec: rec}
		if r.charge != nil {
			k.charged = feedCharge(cap(rec))
			k.holds.Store(1)
		}
		if each != nil {
			each(rec)
		}
		if rec[0] == FeedEnd {
			return feedEnded(rec)
		}
		h.publish(k)
		h.release(k)
		k = nil
	}
}

// feedEnded reads an end record: whether the feed comes back, and why it ended.
func feedEnded(rec []byte) FeedEnded {
	body := FeedBody(rec)
	if len(body) == 0 {
		return FeedEnded{}
	}
	return FeedEnded{Reason: PlainLine(string(body[1:]), PlainLineMax), Again: body[0] != 0}
}

func (h *FeedHub) drop(s *feedSub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(s)
}

// dropLocked lets a subscriber go. Its writer closes the link, off this lock: a
// close can wait on the far end, and a publisher must not.
func (h *FeedHub) dropLocked(s *feedSub) {
	if _, held := h.subs[s]; held && s.extra {
		h.extras.Add(-1)
	}
	delete(h.subs, s)
	s.once.Do(func() {
		close(s.gone)
		_ = s.conn.SetDeadline(time.Now())
	})
}

// keepalive sends a record when nothing else has, so a subscriber can tell a quiet
// feed from a dead link.
func (h *FeedHub) keepalive() {
	t := time.NewTicker(h.cfg.Keepalive / 2) // [wall]
	defer t.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-t.C:
		}
		h.mu.Lock()
		quiet := time.Since(h.last) >= h.cfg.Keepalive // [wall]
		h.mu.Unlock()
		if quiet {
			h.Publish(feedRecord(FeedKeep))
		}
	}
}

// feedSub is one subscriber: its link and the records it is owed, the extra ones
// among them where it takes those.
type feedSub struct {
	conn  net.Conn
	ch    chan *feedKept
	gone  chan struct{}
	once  sync.Once
	extra bool
	owed  atomic.Int64 // bytes sent to it and not yet written
}

func (s *feedSub) takes(rec []byte) bool { return s.extra || rec[0] != FeedExtra }

// write sends a subscriber its records, small ones gathered into one write and none
// written in more than feedGather at once, which a link that frames each write copies.
func (s *feedSub) write(h *FeedHub) {
	var next *feedKept // taken from the queue, to be written next
	defer func() {
		h.drop(s) // nothing is queued from here on
		_ = s.conn.Close()
		h.release(next)
		for k := s.queued(); k != nil; k = s.queued() {
			h.release(k)
		}
		h.writers.Done()
	}()
	var buf []byte
	for {
		if next == nil {
			select {
			case next = <-s.ch:
			case <-s.gone:
			}
			if next == nil {
				return
			}
		}
		k := next
		next = nil
		out := k.rec
		if len(out) < feedGather {
			buf = append(buf[:0], out...)
			for next = s.queued(); next != nil && len(buf)+len(next.rec) <= feedGather; next = s.queued() {
				buf = append(buf, next.rec...)
				h.release(next)
			}
			out = buf
		}
		_ = s.conn.SetWriteDeadline(time.Now().Add(h.cfg.WriteTimeout))
		var err error
		select {
		case <-s.gone: // that deadline may have put off the one its drop cut it short by
			err = net.ErrClosed
		default:
		}
		for part := range slices.Chunk(out, feedGather) {
			if err != nil {
				break
			}
			err = writeFull(s.conn, part)
		}
		h.release(k)
		if err != nil {
			return
		}
		h.out.Add(uint64(len(out)))
		s.owed.Add(-int64(len(out)))
		if cap(buf) > feedKeep {
			buf = nil // a catch-up or a starting point grew it
		}
	}
}

// queued is the next record in s's queue, nil for none.
func (s *feedSub) queued() *feedKept {
	select {
	case k := <-s.ch:
		return k
	default:
		return nil
	}
}

// watch drops a subscriber that closes its end, or that sends: a feed runs one way.
func (s *feedSub) watch(h *FeedHub) {
	_ = s.conn.SetReadDeadline(time.Time{})
	var b [1]byte
	_, _ = s.conn.Read(b[:])
	h.drop(s)
}

// FeedReader reads a feed's records. A hub copying the feed on publishes each as it
// came; only a subscriber's own port has data records inflated.
type FeedReader struct {
	br     *bufio.Reader
	head   int
	charge func(bytes int64) bool // Repeat's, for each record before it is made

	src, xsrc feedSource // the data records' deflate, and the extra records'
	plain     []byte
	tick      uint64 // the last tick marked
}

// NewFeedReader reads the feed r carries. It makes no inflater until a record is
// inflated: a hub repeating the feed inflates none, and a window each is 40 KiB.
func NewFeedReader(r io.Reader, cfg FeedConfig) *FeedReader {
	return &FeedReader{br: bufio.NewReaderSize(r, 16<<10), head: cfg.Head}
}

// Next reads one whole record, its kind byte first.
func (r *FeedReader) Next() ([]byte, error) {
	kind, err := r.br.ReadByte()
	if err != nil {
		return nil, err
	}
	n, err := binary.ReadUvarint(r.br)
	if err != nil {
		return nil, err
	}
	limit := feedDataMax + 2*binary.MaxVarintLen64
	switch kind {
	case FeedSync:
		limit = r.head
	case FeedData, FeedCut, FeedEnd, FeedKeep, FeedExtra:
	default:
		return nil, fmt.Errorf("feed record of kind %d", kind)
	}
	if n > uint64(limit) {
		return nil, fmt.Errorf("feed record of kind %d and %d bytes exceeds %d", kind, n, limit)
	}
	size := 1 + binary.MaxVarintLen64 + int(n)
	if r.charge != nil && !r.charge(feedCharge(size)) {
		return nil, ErrFeedNoRoom
	}
	rec := binary.AppendUvarint(append(make([]byte, 0, size), kind), n)
	body := len(rec)
	rec = rec[:body+int(n)]
	if _, err := io.ReadFull(r.br, rec[body:]); err != nil {
		if r.charge != nil {
			r.charge(-feedCharge(size))
		}
		return nil, err
	}
	return rec, nil
}

// cut restarts the inflater and takes the tick the stream stands at, which only a
// newcomer's first cut and a new game's move.
func (r *FeedReader) cut(rec []byte) error {
	tick, n := binary.Uvarint(FeedBody(rec))
	if n <= 0 {
		return errors.New("feed cut names no tick")
	}
	r.tick = tick
	return cmp.Or(r.src.restart(), r.xsrc.restart())
}

// data inflates one data record and calls frame and mark in the writer's order until
// one refuses; a frame's payload is the reader's until the call returns.
func (r *FeedReader) data(rec []byte, frame func(MessageType, []byte) error, mark func(uint64) error) error {
	body := FeedBody(rec)
	first, n := binary.Uvarint(body)
	plain, m := binary.Uvarint(body[max(n, 0):])
	if n <= 0 || m <= 0 || plain == 0 || plain > feedDataMax {
		return errors.New("feed data record malformed")
	}
	if first != r.tick+1 {
		return fmt.Errorf("feed skipped from tick %d to %d", r.tick, first)
	}
	r.plain = slices.Grow(r.plain[:0], int(plain))[:plain]
	if err := r.src.inflate(body[n+m:], r.plain); err != nil {
		return fmt.Errorf("feed data record: %w", err)
	}
	return feedItems(r.plain, frame, func([]byte) (int, error) {
		r.tick++
		return 0, mark(r.tick)
	})
}

// extra inflates one extra record and calls frame and mark as data does, each mark
// with the tick the frames before it are due by.
func (r *FeedReader) extra(rec []byte, frame func(MessageType, []byte) error, mark func(uint64) error) error {
	body := FeedBody(rec)
	plain, n := binary.Uvarint(body)
	if n <= 0 || plain == 0 || plain > feedDataMax {
		return errors.New("feed extra record malformed")
	}
	r.plain = slices.Grow(r.plain[:0], int(plain))[:plain]
	if err := r.xsrc.inflate(body[n:], r.plain); err != nil {
		return fmt.Errorf("feed extra record: %w", err)
	}
	return feedItems(r.plain, frame, func(rest []byte) (int, error) {
		tick, k := binary.Uvarint(rest)
		if k <= 0 {
			return 0, errors.New("feed extra mark names no tick")
		}
		return k, mark(tick)
	})
}

// feedItems walks a record's plain bytes until frame or mark refuses one: each frame
// to frame, and each mark to mark with what follows its byte, of which mark says how
// much is its own.
func feedItems(items []byte, frame func(MessageType, []byte) error, mark func(rest []byte) (int, error)) error {
	for len(items) > 0 {
		switch items[0] {
		case feedMark:
			n, err := mark(items[1:])
			if err != nil {
				return err
			}
			items = items[1+n:]
		case feedFrame:
			if len(items) < 3 {
				return errors.New("feed frame truncated")
			}
			size, k := binary.Uvarint(items[2:])
			if k <= 0 || size > uint64(len(items)-2-k) {
				return errors.New("feed frame truncated")
			}
			end := 2 + k + int(size)
			if err := frame(MessageType(items[1]), items[2+k:end]); err != nil {
				return err
			}
			items = items[end:]
		default:
			return fmt.Errorf("feed item of kind %d", items[0])
		}
	}
	return nil
}

// feedSource is one of a feed's deflate streams, each record's bytes after the last's,
// and its inflater, made with the first record inflated. It is a byte reader, so
// flate adds no buffer that would hold a record back.
type feedSource struct {
	buf []byte
	off int
	z   io.Reader
}

// inflate fills plain from a record's deflate, refused unless that ends where its
// flush does.
func (s *feedSource) inflate(deflate, plain []byte) error {
	s.buf, s.off = append(s.buf[:copy(s.buf, s.buf[s.off:])], deflate...), 0
	if s.z == nil {
		s.z = flate.NewReader(s)
	}
	if _, err := io.ReadFull(s.z, plain); err != nil {
		return err
	}
	if left := len(s.buf) - s.off; left > feedUnread {
		return fmt.Errorf("%d bytes past its flush", left)
	}
	return nil
}

// restart begins the stream anew, as a cut does.
func (s *feedSource) restart() error {
	s.buf, s.off = nil, 0
	if s.z == nil {
		return nil
	}
	return s.z.(flate.Resetter).Reset(s, nil)
}

func (s *feedSource) ReadByte() (byte, error) {
	if s.off == len(s.buf) {
		return 0, io.EOF
	}
	s.off++
	return s.buf[s.off-1], nil
}

func (s *feedSource) Read(p []byte) (int, error) {
	if s.off == len(s.buf) {
		return 0, io.EOF
	}
	n := copy(p, s.buf[s.off:])
	s.off += n
	return n, nil
}

// FeedPort is a feed's receiving end as a session port, for a run that begins at a
// starting point and follows the feed tick for tick. It sends nothing, and releases a
// tick's frames to Drain once Ready was asked for that tick and its mark has arrived.
type FeedPort struct {
	conn    net.Conn
	kinds   Kinds
	backlog int

	mu      sync.Mutex
	peer    PeerID     // whom the frames are from, to the run
	head    []byte     // the newest starting point not yet taken
	begun   bool       // a starting point has come
	taken   bool       // the run took one: ticks are released
	ticks   []feedTick // whole ticks not yet released, the oldest first
	cut     int        // how many of them the newest cut found queued
	open    Bundle     // the frames of the tick whose mark has not come
	xopen   []Message  // the extra frames whose mark has not come
	extra   []feedTick // extra frames by the tick they are due, ahead of its mark
	out     []Message  // released, awaiting Drain
	held    int        // what open, xopen, extra, ticks and out cost, within feedHeldMax
	granted uint64     // the tick Ready last released
	err     error

	heads    chan struct{}
	done     chan struct{}
	closed   atomic.Bool
	received atomic.Uint64 // the records' bytes, as the wire carried them
}

type feedTick struct {
	tick   uint64
	frames []Message
}

// nextTick takes the oldest of ticks, whose slice lets go of it.
func nextTick(ticks *[]feedTick) feedTick {
	next := (*ticks)[0]
	(*ticks)[0] = feedTick{}
	*ticks = (*ticks)[1:]
	return next
}

// feedHeld is what frames cost a port that holds them.
func feedHeld(frames []Message) int {
	n := feedHeldItem * len(frames)
	for _, m := range frames {
		n += len(m.Payload)
	}
	return n
}

// NewFeedPort reads the feed conn carries, which it owns; kinds says which frames
// reach the run bundled.
func NewFeedPort(conn net.Conn, kinds Kinds, cfg FeedConfig) *FeedPort {
	p := &FeedPort{
		conn: conn, kinds: kinds, backlog: cfg.Backlog,
		heads: make(chan struct{}, 1), done: make(chan struct{}),
	}
	go p.read(NewFeedReader(conn, cfg), cfg.Silence)
	return p
}

func (p *FeedPort) read(r *FeedReader, silence time.Duration) {
	defer close(p.done)
	for {
		if silence > 0 {
			_ = p.conn.SetReadDeadline(time.Now().Add(silence))
		}
		rec, err := r.Next()
		if err == nil {
			p.received.Add(uint64(len(rec)))
			err = p.take(r, rec)
		}
		if err != nil {
			// The first failure stands: a run that lost step reads as that, not as
			// the read it interrupted.
			p.mu.Lock()
			p.err = cmp.Or(p.err, err)
			p.mu.Unlock()
			return
		}
	}
}

func (p *FeedPort) take(r *FeedReader, rec []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	switch rec[0] {
	case FeedSync:
		// Its world holds the ticks queued before its cut: a run that begins from it
		// takes none of them
		for ; !p.taken && p.cut > 0; p.cut-- {
			p.held -= feedHeldItem + feedHeld(nextTick(&p.ticks).frames)
		}
		p.begun, p.head = true, FeedBody(rec)
		select {
		case p.heads <- struct{}{}:
		default:
		}
	case FeedCut:
		p.cut = len(p.ticks)
		return r.cut(rec)
	case FeedData:
		if !p.begun {
			return errors.New("feed data before a starting point")
		}
		return r.data(rec, p.frame, p.mark)
	case FeedExtra:
		if !p.begun {
			return errors.New("feed frames before a starting point")
		}
		return r.extra(rec, func(kind MessageType, payload []byte) error {
			return p.keep(&p.xopen, kind, payload)
		}, func(tick uint64) error {
			if err := p.hold(feedHeldItem); err != nil {
				return err
			}
			p.extra, p.xopen = append(p.extra, feedTick{tick, p.xopen}), nil
			return nil
		})
	case FeedEnd:
		return feedEnded(rec)
	}
	return nil
}

// hold counts n more bytes held, refused past the ceiling, where the run is as far
// behind its feed as one a backlog of ticks behind.
func (p *FeedPort) hold(n int) error {
	if p.held+n > feedHeldMax {
		return fmt.Errorf("the run fell %d bytes behind its feed", p.held+n)
	}
	p.held += n
	return nil
}

// keep adds a frame to those in frames, its payload copied.
func (p *FeedPort) keep(frames *[]Message, kind MessageType, payload []byte) error {
	if err := p.hold(feedHeldItem + len(payload)); err != nil {
		return err
	}
	*frames = append(*frames, Message{Type: kind, Payload: bytes.Clone(payload)})
	return nil
}

func (p *FeedPort) frame(kind MessageType, payload []byte) error {
	if !p.kinds.Traits(kind).Bundles || 3+len(payload) > MaxPayloadSize {
		return p.keep(&p.open.out, kind, payload)
	}
	if err := p.hold(feedHeldItem + 3 + len(payload)); err != nil {
		return err
	}
	bundles := len(p.open.out)
	if p.open.Add(kind, payload); len(p.open.out) == bundles {
		p.held -= feedHeldItem // it joined the one before it
	}
	return nil
}

// mark closes tick with its frames, the extra ones due by it after the rest.
func (p *FeedPort) mark(tick uint64) error {
	if len(p.ticks) >= p.backlog {
		return fmt.Errorf("the run fell %d ticks behind its feed", len(p.ticks)+1)
	}
	if err := p.hold(feedHeldItem); err != nil {
		return err
	}
	frames := p.open.Take()
	if len(p.extra) > 0 && p.extra[0].tick == tick {
		frames = append(frames, nextTick(&p.extra).frames...)
		p.held -= feedHeldItem
	}
	p.ticks = append(p.ticks, feedTick{tick, frames})
	return nil
}

// Heads signals a starting point waiting to be taken.
func (p *FeedPort) Heads() <-chan struct{} { return p.heads }

// TakeHead is the newest starting point not yet taken, nil with none. No tick is
// released before the first was taken, which a run begins from; a later one, which
// may stand ahead of the run, is what it checks itself against.
func (p *FeedPort) TakeHead() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	head := p.head
	p.head, p.taken = nil, p.taken || head != nil
	return head
}

// Attribute names the peer the feed's frames reach the run from.
func (p *FeedPort) Attribute(peer uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.peer = PeerID(peer)
}

// Inject hands the run a frame ahead of the feed's own: what a starting point
// carried beside its state, which the run takes before its first tick.
func (p *FeedPort) Inject(kind MessageType, payload []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.out = append(p.out, Message{Type: kind, Payload: payload})
	p.held += feedHeldItem + len(payload) // never refused: the starting point was bounded
}

// Ready reports whether tick may run: its mark has arrived, and what the feed
// carried for it is released to Drain. A run at another tick than the feed's next
// has lost step, which ends the port.
func (p *FeedPort) Ready(tick uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	waits := p.taken && p.err == nil && len(p.ticks) != 0
	switch {
	case waits && p.ticks[0].tick == tick: // first: a new game's may bear the number last released
		p.out, p.granted = append(p.out, nextTick(&p.ticks).frames...), tick
		p.held -= feedHeldItem
		return true
	case tick == p.granted:
		return true
	case waits:
		p.err = fmt.Errorf("the run is at tick %d and its feed at %d", tick, p.ticks[0].tick)
		_ = p.conn.SetReadDeadline(time.Now()) // wakes the reader, which ends the port
	}
	return false
}

// Received is the bytes of every record the feed carried, as they came.
func (p *FeedPort) Received() uint64 { return p.received.Load() }

// Backlog is how many whole ticks wait past the last one released.
func (p *FeedPort) Backlog() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.ticks)
}

// Drain hands the run the frames released to it.
func (p *FeedPort) Drain(dst []Inbound) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := min(len(dst), len(p.out))
	for i := range n {
		msg := p.out[i]
		dst[i] = Inbound{Kind: InboundMessage, Peer: p.peer, Msg: &msg}
	}
	p.held -= feedHeld(p.out[:n])
	clear(p.out[:n]) // the run's from here
	if p.out = p.out[n:]; len(p.out) == 0 {
		p.out = nil
	}
	return n
}

// A feed carries nothing back, so every send is refused.
func (p *FeedPort) Send(uint32, uint8, []byte) bool       { return false }
func (p *FeedPort) Broadcast(uint8, []byte)               {}
func (p *FeedPort) BroadcastExcept(uint32, uint8, []byte) {}

// PeerCount is the feed's origin until the port is closed: a feed that was lost is
// the run's to act on, not a peer that left.
func (p *FeedPort) PeerCount() int {
	if p.closed.Load() {
		return 0
	}
	return 1
}

func (p *FeedPort) IsRunning() bool { return !p.closed.Load() }

// Done is closed when the feed ended or was lost; Err says which.
func (p *FeedPort) Done() <-chan struct{} { return p.done }

func (p *FeedPort) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

func (p *FeedPort) Close() error {
	p.closed.Store(true)
	return p.conn.Close()
}
