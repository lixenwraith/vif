package snapshot

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/lixenwraith/color"
	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

func TestSnapshotWireEnvelopeRoundTripsAndIsBounded(t *testing.T) {
	type sample struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	want := sample{Name: "storm", Count: 492}
	body, err := EncodeJSON(want)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) < snapshotWireHeader || string(body[:4]) != string(snapshotWireMagic[:]) {
		t.Fatalf("wire envelope = %x", body)
	}
	var got sample
	if err := DecodeJSON(body, &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("decoded = %#v, want %#v", got, want)
	}

	for _, mutate := range []struct {
		name string
		fn   func([]byte)
	}{
		{"magic", func(b []byte) { b[0] ^= 0xff }},
		{"version", func(b []byte) { b[4]++ }},
		{"codec", func(b []byte) { b[5]++ }},
		{"plain size", func(b []byte) {
			binary.BigEndian.PutUint32(b[6:10], link.MaxSnapshotJSONBytes+1)
		}},
	} {
		t.Run(mutate.name, func(t *testing.T) {
			bad := append([]byte(nil), body...)
			mutate.fn(bad)
			if err := DecodeJSON(bad, &got); err == nil {
				t.Fatal("corrupt envelope decoded")
			}
		})
	}
	if err := DecodeJSON(body[:len(body)-1], &got); err == nil {
		t.Fatal("truncated envelope decoded")
	}
}

// TestEachArtifactTakesOneCodecUpToItsCeiling: a capture's columns, a repair's JSON and an
// artifact of one frame, which travels plain, are each read in the codec their encoder
// writes and no other, and expand to a ceiling of their own, a frame's being the frame.
func TestEachArtifactTakesOneCodecUpToItsCeiling(t *testing.T) {
	const frame = link.MaxPayloadSize - snapshotWireHeader
	h := runHeader()
	for _, tt := range []struct {
		name   string
		codec  byte
		most   int
		plain  []byte // the artifact's JSON, a capture's being its rest
		encode func() ([]byte, error)
		decode func([]byte) error
	}{
		{"capture", snapshotCodecSections, link.MaxSnapshotPlainBytes, mustJSON(map[string]any{partHeader: h}),
			func() ([]byte, error) { return EncodeCapture(SharedCapture{Header: h}) },
			func(b []byte) error { _, err := DecodeCapture(b); return err }},
		{"shard set", snapshotCodecFlate, link.MaxSnapshotJSONBytes, mustJSON(CorrectionShardSet{Header: h}),
			func() ([]byte, error) { return EncodeShardSet(CorrectionShardSet{Header: h}) },
			func(b []byte) error { _, err := DecodeShardSet(b); return err }},
		{"manifest", snapshotCodecPlain, frame, mustJSON(CorrectionManifest{Header: h}),
			func() ([]byte, error) { return EncodeManifest(CorrectionManifest{Header: h}) },
			func(b []byte) error { _, err := DecodeManifest(b); return err }},
		{"request", snapshotCodecPlain, frame, mustJSON(CorrectionRequest{}),
			func() ([]byte, error) { return EncodeCorrectionRequest(CorrectionRequest{}) },
			func(b []byte) error { _, err := DecodeCorrectionRequest(b); return err }},
		{"unserved notice", snapshotCodecPlain, frame, mustJSON(CorrectionUnserved{}),
			func() ([]byte, error) { return EncodeUnserved(CorrectionUnserved{}) },
			func(b []byte) error { _, err := DecodeUnserved(b); return err }},
	} {
		body, err := tt.encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := tt.decode(body); err != nil {
			t.Errorf("%s: what its encoder wrote was refused: %v", tt.name, err)
		}
		for codec := range byte(3) {
			if err := tt.decode(enveloped(t, codec, tt.plain, len(tt.plain))); (err == nil) != (codec == tt.codec) {
				t.Errorf("%s: in codec %d, want codec %d alone read: %v", tt.name, codec, tt.codec, err)
			}
		}
		if err := tt.decode(enveloped(t, tt.codec, tt.plain, tt.most)); err != nil {
			t.Errorf("%s: a body at its ceiling was refused: %v", tt.name, err)
		}
		if err := tt.decode(enveloped(t, tt.codec, tt.plain, tt.most+1)); err == nil {
			t.Errorf("%s: a body past its ceiling was read", tt.name)
		}
	}
}

// enveloped is a JSON object spaced out to n plain bytes in one codec's envelope, which an
// encoder here refuses past the ceiling the test reads it at.
func enveloped(t *testing.T, codec byte, object []byte, n int) []byte {
	t.Helper()
	plain := append(slices.Clone(object), bytes.Repeat([]byte{' '}, n-len(object))...)
	out := append(slices.Clone(snapshotWireMagic[:]), snapshotWireVersion, codec)
	out = binary.BigEndian.AppendUint32(out, uint32(n))
	if codec == snapshotCodecPlain {
		return append(out, plain...)
	}
	blob, err := deflateBytes(plain)
	if err != nil {
		t.Fatal(err)
	}
	if codec == snapshotCodecSections {
		out = append(append(out, 1, byte(len(partRest))), partRest...)
		out = binary.AppendUvarint(binary.AppendUvarint(out, uint64(n)), uint64(len(blob)))
	}
	return append(out, blob...)
}

// TestTheLargestWorldTravels: a map of MaxMapCells walled by one picture, no two cells
// alike, is the most rows the grid holds and the least they deflate: its capture is sent
// inside both ceilings and read back equal, as is the repair, its rows JSON, that gives a
// map walled a cell at a time whole.
func TestTheLargestWorldTravels(t *testing.T) {
	const width, height = 500, parameter.MaxMapCells / 500
	h := CaptureHeader{MapWidth: width, MapHeight: height}
	r := rand.New(rand.NewPCG(1, 2))
	ink := func() color.RGB { return color.RGB{R: uint8(r.Uint32()), G: uint8(r.Uint32()), B: uint8(r.Uint32())} }
	var w engine.SharedWorldState
	members := make([]component.MemberEntry, parameter.MaxMapCells)
	for i := range members {
		e, x, y := core.Entity(i+2), i%width, i/width
		members[i] = component.MemberEntry{Entity: e, OffsetX: x, OffsetY: y}
		w.Positions = append(w.Positions, engine.StoreEntry[component.PositionComponent]{Entity: e, Value: component.PositionComponent{X: x, Y: y}})
		w.Wall = append(w.Wall, engine.StoreEntry[component.WallComponent]{Entity: e, Value: component.WallComponent{
			BlockMask: component.WallBlockAll, Rune: 0x2580 + r.Int32N(32), FgColor: ink(), RenderFg: true, BgColor: ink(), RenderBg: true}})
	}
	walls := SharedCapture{Header: h, World: w}
	w.Header = []engine.StoreEntry[component.HeaderComponent]{{Entity: 1, Value: component.HeaderComponent{MemberEntries: members}}}
	for _, m := range members {
		w.Member = append(w.Member, engine.StoreEntry[component.MemberComponent]{Entity: m.Entity, Value: component.MemberComponent{HeaderEntity: 1}})
		w.Protection = append(w.Protection, engine.StoreEntry[component.ProtectionComponent]{Entity: m.Entity, Value: component.ProtectionComponent{Mask: component.ProtectAll}})
	}
	picture := SharedCapture{Header: h, World: w}

	body, err := EncodeCapture(picture)
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeCapture(body)
	if err != nil || !reflect.DeepEqual(back.World, picture.World) {
		t.Fatalf("a capture of %d bytes was not read back equal: %v", len(body), err)
	}
	t.Logf("a map walled by one picture: %d bytes plain, %d on the wire", binary.BigEndian.Uint32(body[6:]), len(body))

	theirs, err := BuildManifest(walls, 1)
	if err != nil {
		t.Fatal(err)
	}
	mine, err := BuildManifest(SharedCapture{Header: h}, 1)
	if err != nil {
		t.Fatal(err)
	}
	req, _, _ := CompareRequest(mine, theirs.Summary())
	set, _, err := BuildShardSet(theirs, req)
	if err != nil {
		t.Fatal(err)
	}
	if body, err = EncodeShardSet(set); err != nil {
		t.Fatal(err)
	}
	if set, err = DecodeShardSet(body); err != nil {
		t.Fatal(err)
	}
	if err := ValidateShardSet(set, h.Tick, 1, theirs.Root(), h); err != nil {
		t.Fatal(err)
	}
	t.Logf("a map walled a cell at a time, repaired: %d bytes plain, %d on the wire", binary.BigEndian.Uint32(body[6:]), len(body))
}

// TestACaptureTravelsAsSectionsFromCachedBlobs: a capture round-trips through the
// sections codec, a store from the blob size up travels as its own deflate and goes
// as the bytes made before while its rows hold, a store below it rides the grouped
// part, a store that moved is deflated again alone, and a damaged body is refused.
func TestACaptureTravelsAsSectionsFromCachedBlobs(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	cap := SharedCapture{Header: runHeader()}
	cap.Header.Tick = 7
	world := reflect.ValueOf(&cap.World).Elem()
	for i := range world.NumField() {
		f := world.Field(i)
		if f.Kind() != reflect.Slice {
			continue
		}
		n := 2
		if name := world.Type().Field(i).Name; name == "Positions" || name == "Wall" {
			n = parameter.SnapshotSectionBlobBytes // a row's columns are three bytes at least
		}
		f.Set(reflect.MakeSlice(f.Type(), n, n))
		for k := range n {
			f.Index(k).Field(0).SetUint(uint64(k + 1))
			fillLeaves(f.Index(k).Field(1), r)
		}
	}
	var enc Encoder
	first, err := enc.EncodeCapture(cap)
	if err != nil {
		t.Fatal(err)
	}
	if first[5] != snapshotCodecSections {
		t.Fatalf("a capture left in codec %d, want the sections codec", first[5])
	}
	back, err := DecodeCapture(first)
	if got, want := mustJSON(back), mustJSON(cap); err != nil || string(got) != string(want) {
		t.Fatalf("the decoded capture differs from the one encoded (%v)", err)
	}
	wall, glyph := slices.Index(engine.SharedWorldStoreNames, "wall"), slices.Index(engine.SharedWorldStoreNames, "glyph")
	if enc.blobs[glyph].blob != nil {
		t.Fatal("a store below the blob size was deflated on its own")
	}
	walls, positions := &enc.blobs[wall].blob[0], &enc.blobs[0].blob[0]
	cap.Header.Tick = 8
	cap.World.Wall[0].Value.BlockMask ^= 1
	second, err := enc.EncodeCapture(cap)
	if err != nil {
		t.Fatal(err)
	}
	if &enc.blobs[wall].blob[0] == walls {
		t.Fatal("a moved store was sent from its old blob")
	}
	if &enc.blobs[0].blob[0] != positions {
		t.Fatal("an unchanged store was deflated again")
	}
	back, err = DecodeCapture(second)
	if got, want := mustJSON(back), mustJSON(cap); err != nil || string(got) != string(want) {
		t.Fatalf("the moved capture did not travel (%v)", err)
	}
	if third, _ := enc.EncodeCapture(cap); !bytes.Equal(second, third) {
		t.Fatal("an unchanged capture encoded to other bytes")
	}
	for _, mutate := range []struct {
		name string
		fn   func([]byte) []byte
	}{
		{"codec", func(b []byte) []byte { b[5] = snapshotCodecFlate; return b }},
		{"truncated", func(b []byte) []byte { return b[:len(b)-3] }},
		{"a part's plain size", func(b []byte) []byte { b[snapshotWireHeader+1+1+len(partRest)] += 1; return b }},
	} {
		bad := mutate.fn(append([]byte(nil), second...))
		if _, err := DecodeCapture(bad); err == nil {
			t.Fatalf("%s: a damaged body decoded", mutate.name)
		}
	}
}

// readBack sends a capture as each artifact that carries one or its header: a keyframe, a
// delta, an index, and the repair that gives the whole of it to a world holding none, and
// returns what reading each came to.
func readBack(t *testing.T, cap SharedCapture) map[string]error {
	t.Helper()
	written := func(body []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	index := func(cap SharedCapture) *Manifest {
		t.Helper()
		m, err := BuildManifest(cap, 1)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	out := map[string]error{}
	_, out["keyframe"] = DecodeCapture(written(EncodeCapture(cap)))
	_, _, _, out["delta"] = DecodeCorrection(written(EncodeCorrectionDelta(DiffCapture(SharedCapture{}, cap))))
	mine := SharedCapture{Header: cap.Header}
	have, theirs := index(mine), index(cap)
	_, out["index"] = DecodeManifest(written(EncodeManifest(theirs.Summary())))
	req, _, _ := CompareRequest(have, theirs.Summary())
	set, _, err := BuildShardSet(theirs, req)
	if err != nil {
		t.Fatal(err)
	}
	if set, err = DecodeShardSet(written(EncodeShardSet(set))); err == nil {
		if err = ValidateShardSet(set, cap.Header.Tick, 1, theirs.Root(), cap.Header); err == nil {
			_, err = ApplyShardSet(&mine, have, set)
		}
	}
	out["repair"] = err
	return out
}

// runHeader is a header a run could write, at every bound a reader holds one to.
func runHeader() CaptureHeader {
	h := CaptureHeader{Tick: parameter.SnapshotTickMax, MapWidth: parameter.MaxMapCells / 250, MapHeight: 250}
	for id := range link.PeerID(parameter.MaxPlayers + 1) {
		h.Crossings = append(h.Crossings, link.CrossingFence{Source: id + 1, Seq: 9})
	}
	return h
}

// TestADecodedHeaderIsOneARunWrites: whatever carries a header, a map the grid does not
// hold, a tick past the last the clock counts, or fences out of their normal form or of
// more participants than a session names is refused as it is read.
func TestADecodedHeaderIsOneARunWrites(t *testing.T) {
	for what, err := range readBack(t, SharedCapture{Header: runHeader()}) {
		if err != nil {
			t.Errorf("%s: a header at every bound was refused: %v", what, err)
		}
	}
	for fault, change := range map[string]func(*CaptureHeader){
		"no map":                       func(h *CaptureHeader) { h.MapWidth, h.MapHeight = 0, 0 },
		"a map below zero":             func(h *CaptureHeader) { h.MapHeight = -1 },
		"a map too wide":               func(h *CaptureHeader) { h.MapWidth, h.MapHeight = parameter.MaxMapWidth+1, 1 },
		"a map too tall":               func(h *CaptureHeader) { h.MapWidth, h.MapHeight = 1, parameter.MaxMapHeight+1 },
		"a map of too many cells":      func(h *CaptureHeader) { h.MapWidth++ },
		"a tick past the clock's":      func(h *CaptureHeader) { h.Tick++ },
		"a source twice":               func(h *CaptureHeader) { h.Crossings[1].Source = 1 },
		"sources out of order":         func(h *CaptureHeader) { slices.Reverse(h.Crossings) },
		"more sources than identities": func(h *CaptureHeader) { h.Crossings = append(h.Crossings, link.CrossingFence{Source: 99, Seq: 1}) },
	} {
		h := runHeader()
		change(&h)
		for what, err := range readBack(t, SharedCapture{Header: h}) {
			if err == nil {
				t.Errorf("%s: a header with %s was read", what, fault)
			}
		}
	}
}

// TestADecodedStreamIsTheSharedDomains: a capture resumes the shared domain's streams
// alone, and a row is named by its domain, so a stream of another is refused in a
// keyframe, in a delta and in a repair.
func TestADecodedStreamIsTheSharedDomains(t *testing.T) {
	cap := SharedCapture{Header: runHeader(), Streams: []engine.StreamState{{Label: "a"}, {Label: "b"}}}
	for what, err := range readBack(t, cap) {
		if err != nil {
			t.Errorf("%s: the shared domain's streams were refused: %v", what, err)
		}
	}
	cap.Streams[1].Domain = core.DomainPlayer
	for what, err := range readBack(t, cap) {
		if err == nil && what != "index" {
			t.Errorf("%s: a player stream was read", what)
		}
	}
}

// TestADecodedStatusIsTheComparedSurface: the cells an install writes are the ones a
// capture is read from, those SharedKey admits, once each, and the state the machine
// stands in is one it counts; a keyframe, a delta and a repair with others are refused.
func TestADecodedStatusIsTheComparedSurface(t *testing.T) {
	surface := func() StatusState {
		return StatusState{
			Ints:    []IntCell{{Key: "fsm.state_count", Value: 3}, {Key: "fsm.state_index", Value: 2}, {Key: "nav.recomputes"}},
			Bools:   []BoolCell{{Key: "storm.active"}, {Key: "swarm.active"}},
			Floats:  []FloatCell{{Key: "storm.a"}, {Key: "storm.b"}},
			Strings: []StringCell{{Key: "fsm.state"}, {Key: "fsm.state_b"}},
		}
	}
	read := func(change func(*StatusState)) map[string]error {
		t.Helper()
		cap := SharedCapture{Header: runHeader(), Status: surface()}
		change(&cap.Status)
		out := readBack(t, cap)
		delete(out, "index")
		return out
	}
	for name, change := range map[string]func(*StatusState){
		"as a run writes them":       func(*StatusState) {},
		"of a machine with no state": func(s *StatusState) { s.Ints[0].Value, s.Ints[1].Value = 0, 0 },
		"of no kind":                 func(s *StatusState) { *s = StatusState{} },
	} {
		for what, err := range read(change) {
			if err != nil {
				t.Errorf("%s: cells %s were refused: %v", what, name, err)
			}
		}
	}
	for fault, change := range map[string]func(*StatusState){
		"an integer the surface leaves out": func(s *StatusState) { s.Ints[2].Key = "nav.entities" },
		"a boolean the surface leaves out":  func(s *StatusState) { s.Bools[0].Key = "energy.full" },
		"a float the surface leaves out":    func(s *StatusState) { s.Floats[0].Key = "energy.damage_multiplier" },
		"a string the surface leaves out":   func(s *StatusState) { s.Strings[0].Key = "content.source" },
		"a cell twice":                      func(s *StatusState) { s.Bools[1] = s.Bools[0] },
		"a state past its count":            func(s *StatusState) { s.Ints[1].Value = 3 },
		"a state below zero":                func(s *StatusState) { s.Ints[1].Value = -1 },
		"a state of a machine with none":    func(s *StatusState) { s.Ints[0].Value = 0 },
	} {
		for what, err := range read(change) {
			if err == nil {
				t.Errorf("%s: status cells with %s were read", what, fault)
			}
		}
	}
}
