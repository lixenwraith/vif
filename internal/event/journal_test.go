package event

import (
	"math"
	"reflect"
	"strconv"
	"testing"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
)

// TestJournalPayloadRoundTrip populates every registered prototype, encodes it
// in its generated codec and decodes it back; the zero value too, since an
// absent field has to read as zero, and a negative zero keeps its sign.
func TestJournalPayloadRoundTrip(t *testing.T) {
	InitRegistry()
	RangeEvents(func(name string, et EventType, proto any) {
		if proto == nil {
			return
		}
		t.Run(name, func(t *testing.T) {
			for _, fill := range []bool{true, false} {
				if fill {
					n := 0
					fillValue(reflect.ValueOf(proto).Elem(), &n)
				} else {
					proto = NewPayloadStruct(et)
				}
				b, encErr := encodePayload(et, proto)
				if encErr != "" {
					t.Fatalf("encode: %s", encErr)
				}
				back, err := DecodePayload(et, b)
				if err != nil {
					t.Fatalf("decode: %v", err)
				}
				if !sameBits(reflect.ValueOf(proto), reflect.ValueOf(back)) {
					t.Fatalf("round trip mismatch\nwant %#v\ngot  %#v", proto, back)
				}
			}
		})
	})
}

// TestAJoinAnchorReadsWholeOrEmpty: the anchor an offer carries reads back as it was
// written, none reads as the empty one, and one of which a part does not read is the
// empty one beside why, so a caller that compares it holds none of the rest.
func TestAJoinAnchorReadsWholeOrEmpty(t *testing.T) {
	an := JoinAnchor{Anchor: JournalAnchor{ScenarioID: "a <b> & \u2028", Seed: 1<<63 + 5, Tick: 40, CellAspect: 0.5, MapWidth: 80}}
	if got, err := ReadJoinAnchor(an.Encode()); err != nil || got != an {
		t.Errorf("an anchor reads back as %+v, %v; want %+v", got, err, an)
	}
	if got, err := ReadJoinAnchor(nil); err != nil || got != (JoinAnchor{}) {
		t.Errorf("no anchor reads as %+v, %v; want the empty one", got, err)
	}
	if got, err := ReadJoinAnchor([]byte(`{"Anchor":{"Seed":7,"Tick":"forty","MapWidth":80}}`)); err == nil || got != (JoinAnchor{}) {
		t.Errorf("an anchor with a tick of words reads as %+v, %v; want the empty one and why", got, err)
	}
}

func TestRecycledExplosionRetainsStorageButNoArtifactState(t *testing.T) {
	p := AcquireExplosionBatchRequest()
	p.StampCrossing(2, 17)
	p.Centers = append(p.Centers, ExplosionCenterEntry{X: 7, Y: 5})
	p.Entity, p.Radius, p.Attack = 11, 4, component.CombatAttackExplosion
	backing := p.Centers[:cap(p.Centers)]
	ReleaseDeferredPayload(p)

	// This serial test inspects the reset before any other consumer can acquire it.
	want := ExplosionBatchRequestPayload{Centers: backing[:0]}
	if !reflect.DeepEqual(*p, want) {
		t.Fatalf("recycled explosion retains artifact state: %+v", *p)
	}
	if cap(p.Centers) != len(backing) || &p.Centers[:cap(p.Centers)][0] != &backing[0] {
		t.Fatal("recycling discarded the centers' backing storage")
	}
}

// fillValue sets every settable field to a distinctive non-zero value, so a
// dropped field shows as a mismatch rather than a zero-equals-zero match
func fillValue(v reflect.Value, n *int) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		*n++
		v.SetInt(int64(*n%100 + 1))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		*n++
		v.SetUint(uint64(*n%100 + 1))
	case reflect.Float32, reflect.Float64:
		*n++
		if *n%7 == 0 {
			v.SetFloat(math.Copysign(0, -1))
			return
		}
		v.SetFloat(float64(*n%100) + 0.5)
	case reflect.String:
		*n++
		v.SetString("s" + strconv.Itoa(*n))
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 2, 2)
		for i := range 2 {
			fillValue(s.Index(i), n)
		}
		v.Set(s)
	case reflect.Array:
		for i := range v.Len() {
			fillValue(v.Index(i), n)
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillValue(v.Elem(), n)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).PkgPath == "" {
				fillValue(v.Field(i), n)
			}
		}
	}
}

// sameBits reports two payloads alike field by field, a float by its bits, which the codec
// carries: reflect.DeepEqual finds a NaN unlike itself.
func sameBits(a, b reflect.Value) bool {
	switch a.Kind() {
	case reflect.Float32, reflect.Float64:
		return math.Float64bits(a.Float()) == math.Float64bits(b.Float())
	case reflect.Pointer:
		return a.IsNil() == b.IsNil() && (a.IsNil() || sameBits(a.Elem(), b.Elem()))
	case reflect.Struct:
		for i := range a.NumField() {
			if !sameBits(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !sameBits(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	}
	return a.Equal(b)
}

// FuzzAPayloadIsReadWholeOrRefused: whatever bytes come as a peer's epoch, the batch and
// each payload it frames are read whole or refused, and one read is written back and read
// again the same. A seed frames each event's payload, every field of it set.
func FuzzAPayloadIsReadWholeOrRefused(f *testing.F) {
	InitRegistry()
	for et := EventNone + 1; et < EventTypeCount; et++ {
		payload := NewPayloadStruct(et)
		if payload != nil {
			n := 0
			fillValue(reflect.ValueOf(payload).Elem(), &n)
		}
		frame, encErr := NewWireFrame(GameEvent{Type: et, Domain: core.DomainPlayer, Seq: 7, Payload: payload})
		if encErr != "" {
			f.Fatalf("encode %s: %s", GetEventName(et), encErr)
		}
		body, err := EncodeWireBatch(WireBatch{Source: 2, Run: 1, Term: 2, Authority: 3, ProducedTick: 100, Age: -3, Committed: true, Frames: []ScheduledWireFrame{
			{Frame: frame, ApplyTick: 103},
			{Frame: WireFrame{Event: et, Domain: core.DomainShared, Seq: 5}, ApplyTick: 101}, // bare, and a step back
		}})
		if err != nil {
			f.Fatal(err)
		}
		f.Add(body)
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		batch, err := DecodeWireBatch(body)
		if err != nil {
			return
		}
		wrote, err := EncodeWireBatch(batch)
		if err != nil {
			t.Fatalf("a batch was read and is not written: %v", err)
		}
		if back, err := DecodeWireBatch(wrote); err != nil || !reflect.DeepEqual(back, batch) {
			t.Fatalf("a batch written back reads %+v (%v), want %+v", back, err, batch)
		}
		if _, err := DecodeWireBatch(append(body[:len(body):len(body)], 0)); err == nil {
			t.Fatalf("a batch of %d bytes was read with one more behind it", len(body))
		}
		for _, sent := range batch.Frames {
			et, b := sent.Frame.Event, sent.Frame.Payload
			p, err := DecodePayload(et, b)
			if err != nil || p == nil {
				continue
			}
			wrote, encErr := encodePayload(et, p)
			if encErr != "" {
				t.Fatalf("%s's payload was read and is not written: %s", GetEventName(et), encErr)
			}
			if back, err := DecodePayload(et, wrote); err != nil || !sameBits(reflect.ValueOf(back), reflect.ValueOf(p)) {
				t.Fatalf("%s's payload written back reads %+v (%v), want %+v", GetEventName(et), back, err, p)
			}
			_, more := DecodePayload(et, append(b[:len(b):len(b)], 0))
			if _, less := DecodePayload(et, b[:len(b)-1]); more == nil || less == nil && len(b) > 1 {
				t.Fatalf("%s's payload was read in part: of %d bytes, one more %v, one fewer %v", GetEventName(et), len(b), more, less)
			}
		}
	})
}
