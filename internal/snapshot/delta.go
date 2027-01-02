package snapshot

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/pkg/linkpace"
)

// SharedCaptureDelta is one capture expressed against a baseline capture. Only the
// component stores are differenced, which is where the bytes are; streams, system
// records, the FSM and status travel whole, a constant few kilobytes that rule out
// a part a delta wrongly judged unchanged.
type SharedCaptureDelta struct {
	// Header is the *next* capture's header, carried whole. Its Integrity field is
	// what the receiver checks the reconstruction against, so it is the one field
	// here that is load-bearing rather than descriptive.
	Header CaptureHeader `json:"header"`

	// BaselineTick names the keyframe this delta was computed against. A receiver
	// holding a different one cannot apply it and must not try.
	BaselineTick uint64 `json:"baseline_tick"`

	World   engine.SharedWorldDelta `json:"world"`
	Streams []engine.StreamState    `json:"streams"`
	Systems []SystemStateRecord     `json:"systems"`
	Status  StatusState             `json:"status"`
	FSM     fsm.MachineState        `json:"fsm"`
}

// DiffCapture expresses next as a difference against base.
//
// Nothing here reads the world: both captures are already taken, so this runs on
// whichever goroutine is publishing corrections rather than under the world lock.
func DiffCapture(base, next SharedCapture) SharedCaptureDelta {
	return SharedCaptureDelta{
		Header:       next.Header,
		BaselineTick: base.Header.Tick,
		World:        engine.DiffSharedWorld(base.World, next.World),
		Streams:      next.Streams,
		Systems:      next.Systems,
		Status:       next.Status,
		FSM:          next.FSM,
	}
}

// MovedNear counts, for each participant's cell, the shared entities within radius of it
// that a delta of next against base would touch, or that stand there at all where next
// travels whole.
func MovedNear(base, next SharedCapture, whole bool, cells map[uint32]linkpace.Cell, radius int) map[uint32]int {
	out := make(map[uint32]int, len(cells))
	moved := movedEntities(base, next, whole)
	for _, entry := range next.World.Positions {
		if _, ok := moved[entry.Entity]; !ok && !whole {
			continue
		}
		for id, cell := range cells {
			if near(entry.Value, cell, radius) {
				out[id]++
			}
		}
	}
	return out
}

// near is a square neighborhood rather than a circle, deliberately: the map is a
// grid of character cells, the radius is a scheduling threshold rather than a
// distance, and a square costs two comparisons where a circle costs a multiply
// per entity per peer on the publication path.
func near(p component.PositionComponent, c linkpace.Cell, radius int) bool {
	dx := p.X - int(c.X)
	dy := p.Y - int(c.Y)
	return dx >= -radius && dx <= radius && dy >= -radius && dy <= radius
}

// movedEntities is the set of shared entities a delta of next against base would
// touch; nil for a whole one, which carries them all. Only placement and motion are
// consulted: they are what a participant near an entity perceives. Two stores
// compared, not a whole-world delta through reflect.DeepEqual: at the storm high
// water that costs 837us and 2,368 allocations, these two 35us and six.
func movedEntities(base, next SharedCapture, whole bool) map[core.Entity]struct{} {
	if whole {
		return nil
	}
	out := make(map[core.Entity]struct{}, len(next.World.Positions))
	markChanged(out, base.World.Positions, next.World.Positions)
	markChanged(out, base.World.Kinetic, next.World.Kinetic)
	return out
}

// markChanged adds every entity whose row is new or no longer what the baseline
// held. A removed row is not one: an entity the next world does not carry is not
// standing anywhere for a participant to be near.
func markChanged[T comparable](out map[core.Entity]struct{}, base, next []engine.StoreEntry[T]) {
	was := make(map[core.Entity]T, len(base))
	for _, e := range base {
		was[e.Entity] = e.Value
	}
	for _, e := range next {
		if v, ok := was[e.Entity]; !ok || v != e.Value {
			out[e.Entity] = struct{}{}
		}
	}
}

// ApplyCaptureDelta reconstructs the capture a delta describes. The tick says the
// caller holds the keyframe the delta names, and the integrity hash that the
// reconstruction is byte for byte what the sender held; without both, a delta on
// the wrong baseline would install cleanly as a world nobody has.
func ApplyCaptureDelta(base SharedCapture, d SharedCaptureDelta) (SharedCapture, error) {
	return new(Encoder).ApplyCaptureDelta(base, d)
}

// ApplyCaptureDelta is the package function, proving the reconstruction with e's encodings.
func (e *Encoder) ApplyCaptureDelta(base SharedCapture, d SharedCaptureDelta) (SharedCapture, error) {
	if base.Header.Tick != d.BaselineTick {
		return SharedCapture{}, fmt.Errorf(
			"correction delta names baseline tick %d, this instance holds %d",
			d.BaselineTick, base.Header.Tick)
	}
	out := SharedCapture{
		Header:  d.Header,
		World:   engine.ApplySharedWorldDelta(base.World, d.World),
		Streams: d.Streams,
		Systems: d.Systems,
		Status:  d.Status,
		FSM:     d.FSM,
	}
	if !e.Verify(out) {
		return SharedCapture{}, errors.New(
			"correction delta reconstructed a body its header does not describe")
	}
	return out, nil
}

// CorrectionKind names which of the two shapes a correction body carries.
type CorrectionKind uint8

// The two shapes. Keyframe is self-sufficient; Delta needs the keyframe it names.
const (
	CorrectionKeyframe CorrectionKind = iota
	CorrectionDelta
)

// deltaRest is a delta's parts beside its world: one JSON object, since each is a
// few rows and starts deflate cold alone.
type deltaRest struct {
	Header       CaptureHeader        `json:"header"`
	BaselineTick uint64               `json:"baseline_tick"`
	Streams      []engine.StreamState `json:"streams"`
	Systems      []SystemStateRecord  `json:"systems"`
	Status       StatusState          `json:"status"`
	FSM          fsm.MachineState     `json:"fsm"`
}

// EncodeCorrectionDelta renders a delta for transport: one part of the sections
// codec, the rest's JSON behind its length and then the world delta in columns.
func EncodeCorrectionDelta(d SharedCaptureDelta) ([]byte, error) {
	rest, err := json.Marshal(deltaRest{
		Header: d.Header, BaselineTick: d.BaselineTick,
		Streams: d.Streams, Systems: d.Systems, Status: d.Status, FSM: d.FSM,
	})
	if err != nil {
		return nil, fmt.Errorf("correction encode: %w", err)
	}
	plain := append(binary.AppendUvarint(nil, uint64(len(rest))), rest...)
	plain = engine.SharedWorldEncodeDelta(plain, &d.World)
	blob, err := deflateBytes(plain)
	if err != nil {
		return nil, err
	}
	return encodeSections([]sectionPart{{name: partDelta, plain: len(plain), blob: blob}})
}

// DecodeCorrection parses a correction body and reports which shape it is: a delta
// is the one part named so, a keyframe the capture's parts.
func DecodeCorrection(b []byte) (CorrectionKind, SharedCapture, SharedCaptureDelta, error) {
	parts, err := decodeSections(b)
	if err != nil {
		return 0, SharedCapture{}, SharedCaptureDelta{}, fmt.Errorf("correction decode: %w", err)
	}
	if len(parts) == 1 && parts[0].name == partDelta {
		d, err := deltaFromPart(parts[0].blob)
		if err != nil {
			return 0, SharedCapture{}, SharedCaptureDelta{}, fmt.Errorf("correction decode: %w", err)
		}
		return CorrectionDelta, SharedCapture{}, d, nil
	}
	cap, err := captureFromParts(parts)
	return CorrectionKeyframe, cap, SharedCaptureDelta{}, err
}

// deltaFromPart parses what EncodeCorrectionDelta laid out in its part.
func deltaFromPart(plain []byte) (SharedCaptureDelta, error) {
	n, k := binary.Uvarint(plain)
	if k <= 0 || n > uint64(len(plain)-k) {
		return SharedCaptureDelta{}, errors.New("the delta's rest is cut short")
	}
	var rest deltaRest
	if err := json.Unmarshal(plain[k:k+int(n)], &rest); err != nil {
		return SharedCaptureDelta{}, err
	}
	if err := validParts(rest.Header, rest.Streams, rest.Status); err != nil {
		return SharedCaptureDelta{}, err
	}
	world, err := engine.SharedWorldDecodeDelta(plain[k+int(n):])
	if err != nil {
		return SharedCaptureDelta{}, err
	}
	return SharedCaptureDelta{
		Header: rest.Header, BaselineTick: rest.BaselineTick, World: world,
		Streams: rest.Streams, Systems: rest.Systems, Status: rest.Status, FSM: rest.FSM,
	}, nil
}

// WrittenDelta is a capture this instance wrote, against the capture it held just
// before the write: what a journal carries, since a replay holds that same world
// at that place. A part the write left as it was is not carried; Changed names
// which whole parts are, and Systems holds only the records that moved.
type WrittenDelta struct {
	Header  CaptureHeader           `json:"header"`
	World   engine.SharedWorldDelta `json:"world"`
	Changed WrittenParts            `json:"changed,omitempty"`
	Streams []engine.StreamState    `json:"streams,omitempty"`
	Systems []SystemStateRecord     `json:"systems,omitempty"`
	Status  StatusState             `json:"status,omitzero"`
	FSM     fsm.MachineState        `json:"fsm,omitzero"`
}

// WrittenParts flags the whole parts a WrittenDelta carries.
type WrittenParts uint8

const (
	writtenStreams WrittenParts = 1 << iota
	writtenStatus
	writtenFSM
	writtenSystemSet // the record list itself changed, so Systems is all of it
)

// DiffWritten expresses written against before, sealing written's integrity with
// e's encodings so a rebuild can be proved rather than trusted.
func (e *Encoder) DiffWritten(before, written SharedCapture) (WrittenDelta, error) {
	sum, err := e.Integrity(written)
	if err != nil {
		return WrittenDelta{}, err
	}
	d := diffParts(before, written)
	d.Header, d.World = written.Header, engine.DiffSharedWorld(before.World, written.World)
	d.Header.Integrity = sum
	return d, nil
}

// DiffWrittenLight is DiffWritten for a world written in place: before and written
// carry everything but their rows, world is the rows' delta the write recorded and
// integrity the written world's, read where it stands (Encoder.IntegrityLive).
func (e *Encoder) DiffWrittenLight(before, written SharedCapture, world engine.SharedWorldDelta, integrity uint64) WrittenDelta {
	d := diffParts(before, written)
	d.Header, d.World = written.Header, world
	d.Header.Integrity = integrity
	return d
}

// HoldsBesideWorld reports whether before already holds all written carries outside
// its component stores: the clock, the allocator, the streams, every carrier's
// record, the FSM and the status surface.
func HoldsBesideWorld(before, written SharedCapture) bool {
	d := diffParts(before, written)
	b, w := before.World, written.World
	return d.Changed == 0 && len(d.Systems) == 0 &&
		before.Header.Run == written.Header.Run && before.Header.Tick == written.Header.Tick &&
		b.NextEntity == w.NextEntity && b.Created == w.Created && b.Destroyed == w.Destroyed
}

// diffParts is a WrittenDelta's parts beside the world: the whole ones that changed,
// and the system records that moved.
func diffParts(before, written SharedCapture) WrittenDelta {
	var d WrittenDelta
	if !reflect.DeepEqual(before.Streams, written.Streams) {
		d.Changed |= writtenStreams
		d.Streams = written.Streams
	}
	if !reflect.DeepEqual(before.Status, written.Status) {
		d.Changed |= writtenStatus
		d.Status = written.Status
	}
	if !reflect.DeepEqual(before.FSM, written.FSM) {
		d.Changed |= writtenFSM
		d.FSM = written.FSM
	}
	if !sameSystemSet(before.Systems, written.Systems) {
		d.Changed |= writtenSystemSet
		d.Systems = written.Systems
		return d
	}
	for i, r := range written.Systems {
		if !bytes.Equal(r.Data, before.Systems[i].Data) {
			d.Systems = append(d.Systems, r)
		}
	}
	return d
}

// ApplyWritten rebuilds what a WrittenDelta describes from the capture held before
// the write, proving the rebuild with e's encodings. A rebuild whose integrity does
// not match means the world it started from was not the one the recorded run held:
// the replay diverged before here.
func (e *Encoder) ApplyWritten(before SharedCapture, d WrittenDelta) (SharedCapture, error) {
	out := SharedCapture{
		Header:  d.Header,
		World:   engine.ApplySharedWorldDelta(before.World, d.World),
		Streams: before.Streams,
		Systems: before.Systems,
		Status:  before.Status,
		FSM:     before.FSM,
	}
	if d.Changed&writtenStreams != 0 {
		out.Streams = d.Streams
	}
	if d.Changed&writtenStatus != 0 {
		out.Status = d.Status
	}
	if d.Changed&writtenFSM != 0 {
		out.FSM = d.FSM
	}
	if d.Changed&writtenSystemSet != 0 {
		out.Systems = d.Systems
	} else if len(d.Systems) > 0 {
		out.Systems = slices.Clone(before.Systems)
		for _, r := range d.Systems {
			i := slices.IndexFunc(out.Systems, func(s SystemStateRecord) bool { return s.System == r.System })
			if i < 0 {
				return SharedCapture{}, fmt.Errorf("written world names system %q the world before it lacks", r.System)
			}
			out.Systems[i] = r
		}
	}
	if !e.Verify(out) {
		return SharedCapture{}, errors.New("the rebuilt world is not the one written: the world before it differed")
	}
	return out, nil
}

func sameSystemSet(a, b []SystemStateRecord) bool {
	return slices.EqualFunc(a, b, func(x, y SystemStateRecord) bool { return x.System == y.System })
}
