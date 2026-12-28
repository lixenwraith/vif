package snapshot

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/component"
	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
)

// TestEncoderReuseMatchesAFreshEncoding: whatever moved in a capture, an encoder that
// reuses its encodings indexes, seals and renders it as a fresh one does, renders
// json.Marshal's bytes, and leaves the indexes it returned before as they were. Every
// exported leaf of every store moves once, a float to positive and negative zero.
func TestEncoderReuseMatchesAFreshEncoding(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	cap := SharedCapture{Header: runHeader()}
	world := reflect.ValueOf(&cap.World).Elem()
	for i := range world.NumField() {
		f := world.Field(i)
		if f.Kind() != reflect.Slice {
			continue
		}
		n := 3
		if world.Type().Field(i).Name == "Wall" {
			n = parameter.SnapshotManifestPageRows + 1 // one removal crosses a page boundary
		}
		f.Set(reflect.MakeSlice(f.Type(), n, n))
		for k := range n {
			f.Index(k).Field(0).SetUint(uint64(k + 1)) // one entity across stores, as a cursor's cells are
			fillLeaves(f.Index(k).Field(1), r)
		}
	}

	var enc Encoder
	var held []*Manifest
	var expected []*Manifest
	check := func(what string) {
		t.Helper()
		got, err := enc.Build(cap, 1)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		want, err := BuildManifest(cap, 1)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !reflect.DeepEqual(got.summary, want.summary) || !reflect.DeepEqual(got.sections, want.sections) {
			t.Fatalf("%s: the reused index differs from a fresh one", what)
		}
		sum, err := enc.Integrity(cap)
		if fresh, _ := Integrity(cap); err != nil || sum != fresh {
			t.Fatalf("%s: the reused seal differs from a fresh one", what)
		}
		body, err := enc.EncodeCapture(cap)
		if err != nil {
			t.Fatalf("%s: encode: %v", what, err)
		}
		back, err := DecodeCapture(body)
		if got, _ := json.Marshal(back); err != nil || string(got) != string(mustJSON(cap)) {
			t.Fatalf("%s: the capture decoded from its sections differs from the one encoded (%v)", what, err)
		}
		held, expected = append(held, got), append(expected, want)
	}
	check("first")
	check("unchanged")
	for i := range world.NumField() {
		f := world.Field(i)
		if f.Kind() != reflect.Slice {
			continue
		}
		name := world.Type().Field(i).Name
		moveLeaves(f.Index(0).Field(1), name, func(leaf string) { check(leaf) })
	}

	walls := cap.World.Wall
	cap.World.Wall = slices.Clone(walls[1:])
	check("wall removed")
	cap.World.Wall = append(cap.World.Wall, engine.StoreEntry[component.WallComponent]{Entity: 9999})
	check("wall added")
	slices.Reverse(cap.World.Wall)
	check("walls reordered")
	cap.World.Wall = nil
	check("walls gone")
	cap.World.Wall = []engine.StoreEntry[component.WallComponent]{}
	check("walls empty")
	for i := range held {
		if !reflect.DeepEqual(held[i].sections, expected[i].sections) {
			t.Fatalf("a later build changed retained index %d", i)
		}
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// fillLeaves sets every exported leaf of v from r.
func fillLeaves(v reflect.Value, r *rand.Rand) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(r.IntN(2) == 1)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(r.Int64N(100))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(r.Uint64N(100))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(r.Float64())
	case reflect.String:
		v.SetString(strconv.Itoa(r.IntN(100)))
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Unix(r.Int64N(1e9), 0).UTC()))
			return
		}
		for i := range v.NumField() {
			if v.Field(i).CanSet() {
				fillLeaves(v.Field(i), r)
			}
		}
	case reflect.Array:
		for i := range v.Len() {
			fillLeaves(v.Index(i), r)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := range v.Len() {
			fillLeaves(v.Index(i), r)
		}
	}
}

// moveLeaves changes every exported leaf of v in place, calling moved after each.
func moveLeaves(v reflect.Value, path string, moved func(string)) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(v.Int() + 1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(v.Uint() + 1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(0)
		moved(path + " to zero")
		v.SetFloat(math.Copysign(0, -1))
	case reflect.String:
		v.SetString(v.String() + "x")
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(v.Interface().(time.Time).Add(time.Second)))
			break
		}
		for i := range v.NumField() {
			if v.Field(i).CanSet() {
				moveLeaves(v.Field(i), path+"."+v.Type().Field(i).Name, moved)
			}
		}
		return
	case reflect.Array:
		for i := range v.Len() {
			moveLeaves(v.Index(i), path+"["+strconv.Itoa(i)+"]", moved)
		}
		return
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 0, 0))
		moved(path + " to empty")
		v.Set(reflect.Zero(v.Type()))
	default:
		return
	}
	moved(path)
}

// TestAnEncoderOutlivesAPanic: what reads a correction takes a panic for that correction's
// refusal, so the encoder it went through goes on as a new one would: its lock is free, and
// no cell whose copy had moved by then passes for the one its last row was encoded from.
func TestAnEncoderOutlivesAPanic(t *testing.T) {
	panics := func(what string, call func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatalf("%s did not panic", what)
			}
		}()
		call()
	}
	var enc Encoder
	cap := SharedCapture{Header: runHeader(), World: filledWorld(t, 3, 5)}
	if _, err := enc.Build(cap, 1); err != nil {
		t.Fatal(err)
	}
	for i := range cap.World.Positions {
		cap.World.Positions[i].Value.X++
	}
	hashed := 0
	panics("the second cell that moved", func() {
		_, _ = enc.rows.Encode(&cap.World, func(e core.Entity, v []byte) uint64 {
			if hashed++; hashed == 2 {
				panic("criterion")
			}
			return storeRowHash(e, v)
		})
	})
	panics("a store past the last", func() {
		_, _ = enc.sectionsOver(cap, nil, make([][]engine.StoreRow, engine.SharedWorldStoreCount+1), nil)
	})
	if !enc.mu.TryLock() {
		t.Fatal("a panic as a store was indexed left the encoder locked")
	}
	enc.mu.Unlock()
	got, err := enc.Build(cap, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want, err := BuildManifest(cap, 1); err != nil || got.Root() != want.Root() {
		t.Fatalf("the encoder indexes the world after a panic at root %x, want a fresh one's %x (%v)", got.Root(), want.Root(), err)
	}
}

// TestHashesAreDomainSeparated pins the construction the proofs rest on: the same
// bytes hashed as a page, as a section and as a root are three different values,
// and a page's content under another page's identity is a fourth.
func TestHashesAreDomainSeparated(t *testing.T) {
	rows := []ManifestRow{{Name: "a", Value: json.RawMessage(`1`)}}
	page := pageHash("w.glyph", 0, rows)
	otherPage := pageHash("w.glyph", 1, rows)
	otherSection := pageHash("w.wall", 0, rows)
	section := sectionHash("w.glyph", []uint64{page})
	root := manifestRoot(CaptureHeader{Schema: Schema}, 1,
		[]SectionSummary{{ID: "w.glyph", Hash: section, Pages: 1, Rows: 1}})

	seen := map[uint64]string{}
	for name, v := range map[string]uint64{
		"page": page, "page 1": otherPage, "other section's page": otherSection,
		"section": section, "root": root,
	} {
		if prev, dup := seen[v]; dup {
			t.Fatalf("%s and %s hash to the same value", prev, name)
		}
		seen[v] = name
	}

	// A section's hash covers its pages in order, so swapping two page hashes
	// changes it.
	if sectionHash("s", []uint64{1, 2}) == sectionHash("s", []uint64{2, 1}) {
		t.Fatal("a section hash does not commit to its page order")
	}
}

// TestNoComparisonReadsTheClock: a guest may stand under another hold or rate than its
// authority's while their worlds are equal, so neither the root its world is proved by nor
// what an install finds in place reads what the header says of them.
func TestNoComparisonReadsTheClock(t *testing.T) {
	theirs := SharedCapture{Header: runHeader(), World: filledWorld(t, 3, 5)}
	mine := theirs
	mine.Header.Held, mine.Header.Start, mine.Header.Rate = false, false, engine.ScaleNormal
	a, err := BuildManifest(theirs, 1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildManifest(mine, 1)
	if err != nil {
		t.Fatal(err)
	}
	if a.Root() != b.Root() || !HoldsBesideWorld(mine, theirs) {
		t.Fatalf("one world under two clocks has the roots %x and %x, and is held in place %t", a.Root(), b.Root(), HoldsBesideWorld(mine, theirs))
	}
}

// TestPagesStayBounded pins the partition: a section's page count is a function of
// its row count, capped by the protocol rather than by the world.
func TestPagesStayBounded(t *testing.T) {
	for _, rows := range []int{0, 1, parameter.SnapshotManifestPageRows,
		parameter.SnapshotManifestPageRows*parameter.SnapshotManifestMaxPages*4 + 1} {
		if n := pageCount(rows); n < 1 || n > parameter.SnapshotManifestMaxPages {
			t.Fatalf("%d rows partition into %d pages", rows, n)
		}
	}
	if pageCount(parameter.SnapshotManifestPageRows*4) <= pageCount(parameter.SnapshotManifestPageRows) {
		t.Fatal("the partition does not grow with the row count")
	}
}

// TestAManifestsPartitionIsHeldToItsBound: a page count sizes what its reader makes and
// rowPage masks by it, so one that is zero, no power of two or past the protocol's bound is
// refused where it is read and by whatever repartitions, answers or takes pages under it,
// as is a section this build does not index; one at the bound is answered in full.
func TestAManifestsPartitionIsHeldToItsBound(t *testing.T) {
	const id, most = StoreSectionPrefix + "wall", parameter.SnapshotManifestMaxPages
	m, err := BuildManifest(SharedCapture{Header: runHeader(), World: filledWorld(t, 3, 31)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	read := func(pages uint32, ids ...string) (CorrectionManifest, error) {
		t.Helper()
		sum := m.Summary()
		sum.Root, sum.Partition = sum.Root+1, map[string]uint32{}
		for _, id := range ids {
			sum.Partition[id] = pages
		}
		body, err := EncodeManifest(sum)
		if err != nil {
			t.Fatal(err)
		}
		return DecodeManifest(body)
	}
	for _, pages := range []uint32{0, 3, 2 * most} {
		if _, err := read(pages, id); err == nil {
			t.Errorf("a manifest of %d pages was read", pages)
		}
		if _, ok := m.repartition(id, pages); ok {
			t.Errorf("an index was repartitioned into %d pages", pages)
		}
		if _, _, err := BuildShardSet(m, CorrectionRequest{Sections: []SectionRequest{{ID: id, Pages: pages}}}); err == nil {
			t.Errorf("a request of %d pages was answered", pages)
		}
		set := CorrectionShardSet{Version: ManifestVersion, Schema: Schema, Sections: []SectionSummary{{ID: id, Pages: pages}}}
		set.Root = manifestRoot(set.Header, set.Authority, set.Sections)
		if err := ValidateShardSet(set, 0, 0, set.Root, set.Header); err == nil {
			t.Errorf("a shard set of %d pages passed", pages)
		}
	}
	for _, unknown := range []string{StoreSectionPrefix + "none", "wall"} {
		if _, err := read(1, unknown); err == nil {
			t.Errorf("a manifest paging %q, a section this build lacks, was read", unknown)
		}
	}
	want, err := read(most, m.Sections()...)
	if err != nil {
		t.Fatalf("a manifest paging every section at the bound: %v", err)
	}
	req, _, _ := CompareRequest(m, want)
	if len(req.Sections) != len(m.list) {
		t.Errorf("%d of %d sections were answered", len(req.Sections), len(m.list))
	}
	for _, s := range req.Sections {
		if s.Pages != most || len(s.Hash) != most {
			t.Errorf("%s was answered with %d hashes of %d pages, want %d", s.ID, len(s.Hash), s.Pages, most)
		}
	}
}

// TestARequestIsHeldToTheIndexItAnswers: a request names sections of the build's index,
// each once and with a hash a page, and participants behind its sender, each once and no
// more than a session holds; anything else is refused where it is read.
func TestARequestIsHeldToTheIndexItAnswers(t *testing.T) {
	m, err := BuildManifest(SharedCapture{World: filledWorld(t, 3, 32)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := m.Summary()
	want.Root++
	read := func(change func(*CorrectionRequest)) error {
		t.Helper()
		req, _, _ := CompareRequest(m, want)
		for id := range uint32(parameter.MaxPlayers) {
			req.Relayed = append(req.Relayed, RelayedLeaf{ID: id + 1})
		}
		change(&req)
		body, err := EncodeCorrectionRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = DecodeCorrectionRequest(body)
		return err
	}
	if err := read(func(r *CorrectionRequest) {}); err != nil {
		t.Fatalf("a request naming the whole index was refused: %v", err)
	}
	for what, change := range map[string]func(*CorrectionRequest){
		"a section this build lacks": func(r *CorrectionRequest) { r.Sections[1].ID = StoreSectionPrefix + "none" },
		"a section twice":            func(r *CorrectionRequest) { r.Sections[1] = r.Sections[0] },
		"more hashes than pages":     func(r *CorrectionRequest) { r.Sections[1].Hash = append(r.Sections[1].Hash, 1) },
		"fewer hashes than pages":    func(r *CorrectionRequest) { r.Sections[1].Hash = nil },
		"more participants than a session holds": func(r *CorrectionRequest) {
			r.Relayed = append(r.Relayed, RelayedLeaf{ID: parameter.MaxPlayers + 1})
		},
		"a participant twice": func(r *CorrectionRequest) { r.Relayed[1] = r.Relayed[0] },
		"nobody":              func(r *CorrectionRequest) { r.Relayed[0].ID = 0 },
	} {
		if err := read(change); err == nil {
			t.Errorf("a request naming %s was read", what)
		}
	}
}
