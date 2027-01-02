package event

import (
	"encoding/json"
	"sync/atomic"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
)

// JournalSchema is the record layout version; bump on any field change, or on a
// change to what an unchanged field means. A join refuses a peer on another one,
// since the anchor it offers is the journal's. Each bump's reason is its commit.
const JournalSchema = 123

// Stamp locates a record in the run/tick/settle lattice. Run advances on game
// reset, tick on each simulation step, boundary on each settle group that closes:
// the tick's own body is group 0, and the between-tick groups after it count from 1,
// where a run and a written world open.
type Stamp struct {
	Run      uint64
	Tick     uint64
	Boundary uint64
}

// JournalRecord is one replayable event, produced synchronously at push time.
// Payload is the generated codec's bytes, decoding into the registry prototype
// for Type (DecodePayload).
type JournalRecord struct {
	Payload   []byte
	EncodeErr string // non-empty when Payload could not be produced
	JSeq      uint64 // dense record counter; a gap is exactly one lost record
	Seq       uint64 // queue slot, legitimately sparse in the journal
	Crossing  uint64 // own crossing sequence the barrier applied it under; 0 otherwise
	Run       uint64 // reset generation; the tick counter restarts in each
	Tick      uint64 // completed ticks in this run
	Boundary  uint64 // settle group: 0 the tick's body, then the between-tick groups from 1
	Type      EventType
	Origin    Origin
	Domain    core.Domain // producer domain; replication filters on it
}

// Replicated reports whether every instance of one seed must hold this record, in
// the same subsequence (D-10); OnWire is the narrower set that travels.
func (r JournalRecord) Replicated() bool { return Replicated(r.Type, r.Domain) }

// JournalAnchor is a self-describing header re-emitted periodically so a
// rotated log file can be replayed without its predecessors.
type JournalAnchor struct {
	Speed string // time scale ladder token; exact, unlike a float

	// ScenarioID is the scenario's name and ScenarioDigest the hex SHA-256 of its
	// canonical form. The name is what a config root resolves; the digest is what
	// a reproduction and a join are refused on.
	ScenarioID     string
	ScenarioDigest string

	ContentID  string
	ContentPin string // file the corpus is restricted to, empty when unpinned

	Schema  uint64 // uint64, not uint32: the log formatter stringifies narrow uints
	Seed    uint64
	Session uint64 // RNG session counter; streams derive from it, so replay must match
	JSeq    uint64

	// Position at emission, and the position the journal opened at. A journal
	// opened on a running world holds that world as its first capture (Opens).
	Run       uint64
	Tick      uint64
	StartRun  uint64
	StartTick uint64

	// Corpus fingerprint: a replay compares these against its own telemetry, since
	// a resolved path proves which corpus was asked for, not which one loaded
	ContentFiles  uint64
	ContentBlocks uint64
	ContentLines  uint64

	TickInterval int64 // nanoseconds
	Width        int   // terminal-equivalent dimensions the run started with
	Height       int
	Slot         uint64 // local cursor's roster slot; uint64 so the formatter does not stringify it

	// D-14 map latch: the shared simulation bounds, which a joining participant
	// adopts and which lock as soon as a second one is present. Distinct from
	// Width and Height, which are this instance's terminal.
	MapWidth     int
	MapHeight    int
	CropOnResize bool
	CellAspect   float64 // the cell's width over its height the geometry ran at

	// SessionShared reports that this run shared its world with another participant,
	// which is what closes the D-14 crop path. It is not derivable from anything else
	// in the anchor and is not shared simulation state, so it travels here: a replay
	// and a mid-run catch-up hold no transport and no second cursor of their own, yet
	// must reach the same bounds as the run they reproduce.
	SessionShared bool

	// MapFixed reports that the run's player fixed its map's size (-size), which
	// closes the crop path as SessionShared does with nothing of a session's: a
	// replay keeps the bounds across a resize and a new game as the run did.
	MapFixed bool
}

// JournalCapture is a world this instance wrote rather than simulated: the one a
// join installed and each correction after it. A replay installs it at the same
// place, which is what lets a participant's journal replay from where it joined.
// JSeq is the record count before it; the stamp is where the live world stood.
type JournalCapture struct {
	JSeq     uint64
	CSeq     uint64 // dense write counter; writes with no record between share a JSeq and can match otherwise
	Run      uint64
	Tick     uint64
	Boundary uint64

	// Participant and Authority are this instance's session identity at the write,
	// which a replay adopts before installing: the install binds cursors by it.
	Participant uint32
	Authority   uint32

	// Barrier is the crossing barrier the write left on: a host's write engages it
	// in the same hold, before anything still queued dispatches, and a replay of any
	// write does the same rather than at its next tick.
	Barrier bool

	// Settled is how many of this run's own placements in flight went with the world, held
	// by it or dropped by a roster change it is past, which the run settled with it
	// (PlayerResource.SettleHeld) and a replay does by this. With no Body the run held that
	// world already, or took none, and this is all it wrote.
	Settled uint64

	Body []byte // snapshot.WrittenDelta: the world written, against the one before it

	// Opens marks the world a journal opened on mid-run, its first capture, written
	// on a replay's own settled boot; Mode, Held, Off, Slot and Own are what that boot
	// would otherwise decide. Mode is the play mode: the operator's command line,
	// overlay and pause are no part of the run. Held and Start also mark the hold a
	// join's install lands in, a start's or a pause, so a replay holds there too.
	Opens bool
	Mode  core.GameMode
	Held  bool
	Start bool
	Off   []string
	Slot  uint8  // parameter.NoPlayerSlot for none
	Own   []byte // app.ownState
}

// JournalDigest is the world a run held after a tick's body, before anything
// settled between it and the next, one hash per class of state. A replay compares
// it after the same tick to name where it left the run.
type JournalDigest struct {
	Run       uint64
	Tick      uint64
	Positions uint64
	Kinetics  uint64
	Combat    uint64
	Entities  uint64
}

// JoinAnchor is what one participant offers another so both reproduce the same
// session. It wraps JournalAnchor rather than restating it: replay and join verify
// the same identity, and a field added for one is available to the other.
type JoinAnchor struct {
	Anchor JournalAnchor
}

// Encode is j as an offer and a handoff record carry it, which the session layer does
// without reading it.
func (j JoinAnchor) Encode() json.RawMessage {
	body, _ := json.Marshal(j) // plain data cannot fail to encode
	return body
}

// ReadJoinAnchor is the anchor Encode wrote: the empty one where raw holds none, and
// beside the error where it does not read, never what was read of it.
func ReadJoinAnchor(raw json.RawMessage) (JoinAnchor, error) {
	var j JoinAnchor
	if len(raw) == 0 {
		return j, nil
	}
	if err := json.Unmarshal(raw, &j); err != nil {
		return JoinAnchor{}, err
	}
	return j, nil
}

// AnchorLive is the part of an anchor only the engine can supply, re-read at every
// emission: a file rotated after a resize, a reset or a local rebind must describe
// what its records were produced under.
type AnchorLive struct {
	Speed         string
	Session       uint64
	Width, Height int
	MapWidth      int
	MapHeight     int
	CropOnResize  bool
	CellAspect    float64
	SessionShared bool
	MapFixed      bool
	Slot          uint8
}

// JournalSink consumes journal output. Record is called on the producing
// goroutine between the queue slot claim and its publish: it must not block,
// must not retain the record, and must not push events. Anchor is called on the
// tick goroutine, so the two can overlap and an implementation must be safe for
// concurrent use.
type JournalSink interface {
	Record(JournalRecord)
	Anchor(JournalAnchor)
	Capture(JournalCapture)
	Digest(JournalDigest)
	Finish(Stamp)
}

// Finish records the last simulated boundary, including ticks with no input.
func (j *Journal) Finish(st Stamp) { j.sink.Finish(st) }

// AnchorDue reports whether a tick falls on the anchor cadence
func AnchorDue(tick uint64) bool { return tick%parameter.AnchorIntervalTicks == 0 }

// DigestDue reports whether a completed tick falls on the digest cadence
func DigestDue(tick uint64) bool { return tick%parameter.DigestIntervalTicks == 0 }

// Journal captures events of journaled origins, and this instance's own crossings,
// for replay. One per queue, so concurrent harness runs in a single process cannot
// share a counter.
type Journal struct {
	sink    JournalSink // immutable after NewJournal
	seq     atomic.Uint64
	written atomic.Uint64
	encFail atomic.Uint64
	anchor  atomic.Pointer[JournalAnchor] // run-invariant template
}

// NewJournal binds a sink; a nil sink yields a nil Journal, which disables capture
func NewJournal(sink JournalSink) *Journal {
	if sink == nil {
		return nil
	}
	return &Journal{sink: sink}
}

// Stats returns the emitted record count and the encode failure count
func (j *Journal) Stats() (emitted, encodeFailed uint64) {
	if j == nil {
		return 0, 0
	}
	return j.seq.Load(), j.encFail.Load()
}

// SetAnchor installs the run-invariant anchor fields and emits one immediately.
// start is the stamp the journal opened at; a non-zero one marks a mid-run capture.
func (j *Journal) SetAnchor(a JournalAnchor, start Stamp) {
	if j == nil {
		return
	}
	a.Schema = JournalSchema
	a.StartRun, a.StartTick = start.Run, start.Tick
	j.anchor.Store(&a)
	j.Anchor(start, AnchorLive{
		Speed: a.Speed, Session: a.Session, Width: a.Width, Height: a.Height,
		MapWidth: a.MapWidth, MapHeight: a.MapHeight, CropOnResize: a.CropOnResize, CellAspect: a.CellAspect,
		SessionShared: a.SessionShared, MapFixed: a.MapFixed, Slot: uint8(a.Slot),
	})
}

// Anchor re-emits the template with the fields only the engine can supply
func (j *Journal) Anchor(st Stamp, live AnchorLive) {
	if j == nil {
		return
	}
	p := j.anchor.Load()
	if p == nil {
		return
	}
	a := *p
	a.Run, a.Tick = st.Run, st.Tick
	a.Session = live.Session
	a.Speed = live.Speed
	a.Slot = uint64(live.Slot)
	a.Width, a.Height = live.Width, live.Height
	a.MapWidth, a.MapHeight = live.MapWidth, live.MapHeight
	a.CropOnResize = live.CropOnResize
	a.CellAspect = live.CellAspect
	a.SessionShared = live.SessionShared
	a.MapFixed = live.MapFixed
	a.JSeq = j.seq.Load()
	j.sink.Anchor(a)
}

// Mark is the record count, which a capture read under the world lock places
// itself after.
func (j *Journal) Mark() uint64 {
	if j == nil {
		return 0
	}
	return j.seq.Load()
}

// Capture emits one written world; c.JSeq comes from Mark at the write.
func (j *Journal) Capture(c JournalCapture) {
	if j != nil {
		c.CSeq = j.written.Add(1)
		j.sink.Capture(c)
	}
}

// Settled emits the own placements the run settled at a stamp with no world written.
func (j *Journal) Settled(at Stamp, n uint64) {
	j.Capture(JournalCapture{JSeq: j.Mark(), Run: at.Run, Tick: at.Tick, Boundary: at.Boundary, Settled: n})
}

// record emits one event against the producer's own copy, before the queue slot
// is published; after that a handler may recycle a pooled payload.
func (j *Journal) record(ev *GameEvent, st Stamp) {
	payload, encErr := encodePayload(ev.Type, ev.Payload)
	if encErr != "" {
		j.encFail.Add(1)
	}
	j.sink.Record(JournalRecord{
		Payload:   payload,
		EncodeErr: encErr,
		JSeq:      j.seq.Add(1),
		Seq:       ev.Seq,
		Crossing:  ev.CrossingSeq,
		Run:       st.Run,
		Tick:      st.Tick,
		Boundary:  st.Boundary,
		Type:      ev.Type,
		Origin:    ev.Origin,
		Domain:    ev.Domain,
	})
}

// encodePayload writes a payload through its table. Only the registry
// prototype's own type, by pointer, round-trips, so anything else is reported
// rather than silently encoded.
func encodePayload(et EventType, p any) (b []byte, encErr string) {
	if p == nil {
		return nil, ""
	}
	if et < 0 || et >= EventTypeCount || payloadCodecs[et] == nil {
		return nil, "no registry prototype"
	}
	pc, ok := p.(payloadCodec)
	if !ok {
		return nil, "payload has no codec"
	}
	c, ptr := pc.codec()
	if c != payloadCodecs[et] {
		return nil, "payload type is not the registered prototype"
	}
	return appendStruct(make([]byte, 0, 64), ptr, c), ""
}
