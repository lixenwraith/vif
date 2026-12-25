package network

import (
	"bytes"
	"errors"
	"io"
	"net"
	"slices"
	"testing"
	"time"
)

// The kinds the tests send, as a session names them to a link, and a configuration
// carrying them with the timing a session would fill.
const (
	testSync       MessageType = 0x11
	testEpoch      MessageType = 0x12
	testControl    MessageType = 0x18
	testReady      MessageType = 0x25
	testCorrection MessageType = 0x27
	testShard      MessageType = 0x2A
)

func testConfig() *Config {
	cfg := DefaultConfig()
	cfg.ReadTimeout, cfg.ProbeInterval, cfg.ProbeLostAfter = 5*time.Second, 200*time.Millisecond, time.Second
	cfg.WriteLinger, cfg.StreamLevel, cfg.TickInterval = 2*time.Millisecond, 7, 50*time.Millisecond
	cfg.Kinds = NewKinds(map[MessageType]Traits{
		testEpoch:      {Kind: KindEpoch, Bundles: true},
		testSync:       {Kind: KindSync, Bundles: true},
		MsgBundle:      {Kind: KindEpoch},
		testCorrection: {Kind: KindCorrection, Precompressed: true},
		testShard:      {Kind: KindRepair, Precompressed: true},
	}, testReady, 0x02, 0x05, 0x37)
	return cfg
}

// testConfigFor is testConfig for one role at one address.
func testConfigFor(role Role, addr string) *Config {
	cfg := testConfig()
	cfg.Role, cfg.Address = role, addr
	return cfg
}

type shortWriter struct {
	bytes.Buffer
	limit int
}

func (w *shortWriter) Write(p []byte) (int, error) {
	if len(p) > w.limit {
		p = p[:w.limit]
	}
	return w.Buffer.Write(p)
}

type shortReader struct {
	r     io.Reader
	limit int
}

func (r shortReader) Read(p []byte) (int, error) {
	if len(p) > r.limit {
		p = p[:r.limit]
	}
	return r.r.Read(p)
}

func TestFrameRoundTripSurvivesShortStreamIO(t *testing.T) {
	w := &shortWriter{limit: 2}
	want := &Message{Type: testEpoch, Flags: FlagNeedAck, Seq: 41, Ack: 17, Payload: []byte("one complete frame")}
	if err := want.Encode(w); err != nil {
		t.Fatalf("encode: %v", err)
	}
	got, err := Decode(shortReader{r: bytes.NewReader(w.Bytes()), limit: 1})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Type != want.Type || got.Flags != want.Flags || got.Seq != want.Seq || got.Ack != want.Ack || !bytes.Equal(got.Payload, want.Payload) {
		t.Fatalf("round trip = %#v, want %#v", got, want)
	}
}

func TestDecodeRejectsPartialPayload(t *testing.T) {
	var frame bytes.Buffer
	if err := (&Message{Type: testEpoch, Payload: []byte("whole")}).Encode(&frame); err != nil {
		t.Fatal(err)
	}
	b := frame.Bytes()
	got, err := Decode(bytes.NewReader(b[:len(b)-1]))
	if got != nil || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Decode(partial) = (%#v, %v), want nil, unexpected EOF", got, err)
	}
}

// teeConn records what its reader side took off the wire.
type teeConn struct {
	net.Conn
	rec *bytes.Buffer
}

func (c teeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.rec.Write(p[:n])
	return n, err
}

// streamPair is an opened link: frames written on w and flushed are read on r, the
// wire bytes r saw recorded in rec.
func streamPair(t *testing.T) (w, r *Stream, rec *bytes.Buffer) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	rec = &bytes.Buffer{}
	cfg := testConfig()
	return OpenStream(a, cfg), OpenStream(teeConn{b, rec}, cfg), rec
}

// readFrames reads n frames off r, in order.
func readFrames(t *testing.T, r *Stream, n int) []*Message {
	t.Helper()
	var header [HeaderSize]byte
	out := make([]*Message, 0, n)
	for range n {
		msg, err := r.ReadFrame(MaxPayloadSize, header[:])
		if err != nil {
			t.Fatalf("frame %d: %v", len(out), err)
		}
		out = append(out, msg)
	}
	return out
}

// TestADeflatedBodyPassesTheStreamRaw: a frame whose body the snapshot codec
// deflated is not deflated again by the link, and keeps its place among the frames
// the link does deflate, which a run delivers whole as soon as it is flushed.
func TestADeflatedBodyPassesTheStreamRaw(t *testing.T) {
	w, r, rec := streamPair(t)
	body := bytes.Repeat([]byte("VIFS a body the codec already deflated "), 100)
	bursts := [][]*Message{
		{
			{Type: testEpoch, Payload: []byte("an epoch")},
			{Type: testSync, Payload: []byte("a sync behind it")},
			{Type: testControl, Payload: []byte("a departure behind that")},
		},
		{
			{Type: testEpoch, Payload: []byte("the next epoch")},
			{Type: testSync, Payload: []byte("its sync")},
			{Type: testCorrection, Payload: body},
			{Type: testShard, Payload: body[:50]},
			{Type: testEpoch, Payload: []byte("the epoch after the body")},
		},
	}
	read := make(chan struct{})
	go func() {
		var header [HeaderSize]byte
		for _, burst := range bursts {
			for _, f := range burst {
				if err := w.writeFrame(f, header[:]); err != nil {
					return
				}
			}
			if err := w.Flush(); err != nil {
				return
			}
			<-read // the next burst is written only once this one was read whole
		}
	}()
	for _, burst := range bursts {
		for i, got := range readFrames(t, r, len(burst)) {
			if got.Type != burst[i].Type || !bytes.Equal(got.Payload, burst[i].Payload) {
				t.Fatalf("frame %d read as %#x %q, want %#x", i, got.Type, got.Payload, burst[i].Type)
			}
		}
		read <- struct{}{}
	}
	if !bytes.Contains(rec.Bytes(), body) {
		t.Fatal("the body was deflated by the link")
	}
	if bytes.Contains(rec.Bytes(), bursts[0][0].Payload) {
		t.Fatal("the epoch traveled plain")
	}
}

// TestARawFrameDueOnTheWindowBoundaryStaysInTheRun: the inflater delivers a run that
// ends exactly on its window before it reads the run's flush marker, so a raw frame
// sent next would be read as deflate; the writer deflates that frame instead.
func TestARawFrameDueOnTheWindowBoundaryStaysInTheRun(t *testing.T) {
	w, r, _ := streamPair(t)
	frames := []*Message{
		{Type: testEpoch, Payload: bytes.Repeat([]byte("v"), flateWindow-HeaderSize)},
		{Type: testCorrection, Payload: []byte("a body due exactly on the boundary")},
		{Type: testEpoch, Payload: []byte("the epoch after")},
	}
	go func() {
		var header [HeaderSize]byte
		for _, f := range frames {
			if w.writeFrame(f, header[:]) != nil || w.Flush() != nil {
				return
			}
		}
	}()
	for i, got := range readFrames(t, r, len(frames)) {
		if got.Type != frames[i].Type || !bytes.Equal(got.Payload, frames[i].Payload) {
			t.Fatalf("frame %d read as %#x, want %#x", i, got.Type, frames[i].Type)
		}
	}
}

// wire is a connection that reads what was put in it and keeps what is written.
type wire struct {
	net.Conn
	bytes.Buffer
}

func (w *wire) Read(p []byte) (int, error)  { return w.Buffer.Read(p) }
func (w *wire) Write(p []byte) (int, error) { return w.Buffer.Write(p) }

// framed is what a link's writer puts on the wire for frames, flushed after every
// third.
func framed(t testing.TB, frames []*Message) []byte {
	t.Helper()
	var out wire
	var header [HeaderSize]byte
	w := OpenStream(&out, testConfig())
	for i, f := range frames {
		err := w.writeFrame(f, header[:])
		if err == nil && (i%3 == 2 || i == len(frames)-1) {
			err = w.Flush()
		}
		if err != nil {
			t.Fatalf("frame %d of %d: %v", i, len(frames), err)
		}
	}
	return out.Bytes()
}

// unframed is the frames a link's reader takes off p and what ended them, nil once it
// took a megabyte: a few deflated bytes may be any number.
func unframed(p []byte) (frames []*Message, err error) {
	var in wire
	in.Buffer.Write(p)
	r := OpenStream(&in, testConfig())
	var header [HeaderSize]byte
	for took := 0; took < 1<<20; {
		msg, err := r.ReadFrame(MaxPayloadSize, header[:])
		if err != nil {
			return frames, err
		}
		frames, took = append(frames, msg), took+HeaderSize+len(msg.Payload)
	}
	return frames, nil
}

// FuzzStreamSegments: whatever bytes an opened stream carries, its reader takes whole
// frames within MaxPayloadSize and ends in an error. What it took, written again, is
// read as the same frames, as what a writer wrote is read as what it was given.
func FuzzStreamSegments(f *testing.F) {
	same := func(t testing.TB, frames []*Message) []byte {
		t.Helper()
		p := framed(t, frames)
		read, err := unframed(p)
		ended := err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) // in the last run's marker, past a window
		if !ended || !slices.EqualFunc(read, frames, func(a, b *Message) bool {
			return a.Type == b.Type && a.Flags == b.Flags && a.Seq == b.Seq && a.Ack == b.Ack && bytes.Equal(a.Payload, b.Payload)
		}) {
			t.Fatalf("%d frames written are read as %d, ending in %v", len(frames), len(read), err)
		}
		return p
	}
	body := bytes.Repeat([]byte("VIFS a body the codec already deflated "), 8)
	for _, frames := range [][]*Message{
		{{Type: testEpoch, Flags: FlagNeedAck, Seq: 0x01020304, Ack: 0x05060708, Payload: []byte("an epoch")}, {Type: testReady}},
		{{Type: testSync, Payload: []byte("a sync")}, {Type: testCorrection, Payload: body}, {Type: testShard, Payload: body[:50]}, {Type: testControl}},
		{{Type: testEpoch, Payload: bytes.Repeat([]byte("v"), flateWindow-3*HeaderSize)}, {Type: testReady}, {Type: testReady},
			{Type: testCorrection, Payload: []byte("a body due as a window ends")}},
	} {
		p := same(f, frames)
		f.Add(p)
		f.Add(p[:len(p)-1])
	}
	f.Add([]byte{segmentDeflate, 1, 1, segmentRaw})
	f.Add([]byte{segmentRaw, byte(testEpoch), 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, p []byte) {
		frames, _ := unframed(p)
		for i, m := range frames {
			if len(m.Payload) > MaxPayloadSize {
				t.Fatalf("frame %d carries %d bytes", i, len(m.Payload))
			}
		}
		same(t, frames)
	})
}
