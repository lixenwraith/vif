package network

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"slices"
	"testing"
)

// TestSnapshotChunksRoundTrip covers the split and the reassembly over the sizes
// that actually occur: one that fits in a frame, one that lands exactly on a
// boundary, and one the size of a storm's world.
func TestSnapshotChunksRoundTrip(t *testing.T) {
	sizes := []int{
		1,
		SnapshotChunkBody - 1,
		SnapshotChunkBody,
		SnapshotChunkBody + 1,
		3 * SnapshotChunkBody,
		// This synthetic body exceeds one frame even though the measured storm high
		// water now compresses below it; larger worlds still require chunking.
		180 << 10,
	}
	for _, size := range sizes {
		body := make([]byte, size)
		r := rand.New(rand.NewPCG(uint64(size), 0x5EED))
		for i := range body {
			body[i] = byte(r.UintN(256))
		}

		chunks, err := EncodeSnapshotChunks(1, 4242, body)
		if err != nil {
			t.Fatalf("%d bytes: encode: %v", size, err)
		}
		want := (size + SnapshotChunkBody - 1) / SnapshotChunkBody
		if len(chunks) != want {
			t.Fatalf("%d bytes: %d chunks, want %d", size, len(chunks), want)
		}
		for i, c := range chunks {
			if len(c) > MaxPayloadSize {
				t.Fatalf("%d bytes: chunk %d is %d bytes, the frame carries at most %d",
					size, i, len(c), MaxPayloadSize)
			}
		}

		var asm SnapshotAssembly
		for i, c := range chunks {
			done, err := asm.Add(c)
			if err != nil {
				t.Fatalf("%d bytes: chunk %d: %v", size, i, err)
			}
			if done != (i == len(chunks)-1) {
				t.Fatalf("%d bytes: chunk %d reported done=%t", size, i, done)
			}
		}
		tick, got := asm.Result()
		if tick != 4242 {
			t.Fatalf("%d bytes: reassembled for tick %d", size, tick)
		}
		if !bytes.Equal(got, body) {
			t.Fatalf("%d bytes: reassembled body differs", size)
		}
	}
}

// TestSnapshotAssemblyOrdersTransfers: by run, since a reset restarts the tick count, then
// by tick, then by the term of who made it, since a held tick outlasts its host, then a whole
// world after a difference, which its receiver may hold no baseline for. Each supersedes what
// came before it, taken whole or not; what comes behind it, a copy or an earlier transfer, is
// passed over with nothing said.
func TestSnapshotAssemblyOrdersTransfers(t *testing.T) {
	type transfer struct {
		run, tick, term uint64
		whole           bool
	}
	encode := func(at transfer) [][]byte {
		body := bytes.Repeat([]byte{byte(at.tick)}, 2*SnapshotChunkBody)
		if at.whole {
			body = body[1:] // no longer than the difference it follows
		}
		chunks, err := EncodeSnapshotChunksOf(at.run, at.tick, at.term, at.whole, body, SnapshotChunkBody)
		if err != nil || len(chunks) != 2 {
			t.Fatalf("%d chunks: %v", len(chunks), err)
		}
		return chunks
	}
	order := []transfer{{0, 175, 1, false}, {0, 175, 1, true}, {0, 175, 2, false}, {0, 175, 3, true},
		{0, 200, 1, false}, {1, 1, 1, false}, {1, 1, 1, true}}
	for _, half := range []bool{true, false} { // superseded half taken, and whole
		var asm SnapshotAssembly
		for i, at := range order {
			chunks := encode(at)
			if admitted, done, err := asm.AddChunk(chunks[0], anyTick, anyTick); err != nil || !admitted || done {
				t.Fatalf("%+v did not supersede what came before it: admitted=%t done=%t err=%v", at, admitted, done, err)
			}
			for _, late := range order[:i] {
				if admitted, _, err := asm.AddChunk(encode(late)[0], anyTick, anyTick); err != nil || admitted {
					t.Fatalf("%+v was taken behind %+v: admitted=%t err=%v", late, at, admitted, err)
				}
			}
			if half && i < len(order)-1 {
				continue
			}
			if _, done, err := asm.AddChunk(chunks[1], anyTick, anyTick); err != nil || !done {
				t.Fatalf("%+v did not complete: done=%t err=%v", at, done, err)
			}
			if tick, got := asm.Result(); tick != at.tick || len(got) != 2*SnapshotChunkBody && !at.whole {
				t.Fatalf("%+v completed as %d bytes of tick %d", at, len(got), tick)
			}
			if admitted, _, err := asm.AddChunk(chunks[0], anyTick, anyTick); err != nil || admitted {
				t.Fatalf("a copy of %+v was taken again: admitted=%t err=%v", at, admitted, err)
			}
		}
	}
}

// TestSnapshotAssemblyRefusesAConfusedTransfer pins what the chunk header is for.
// A world installed from a prefix, from two interleaved captures, or from frames
// that arrived out of order is a world that looks installed and is not, which is
// the failure mode the whole capture path exists to avoid.
func TestSnapshotAssemblyRefusesAConfusedTransfer(t *testing.T) {
	body := bytes.Repeat([]byte{0xAB}, 3*SnapshotChunkBody)
	chunks, err := EncodeSnapshotChunks(1, 7, body)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	t.Run("out of order", func(t *testing.T) {
		var asm SnapshotAssembly
		if _, err := asm.Add(chunks[0]); err != nil {
			t.Fatalf("first chunk: %v", err)
		}
		if _, err := asm.Add(chunks[2]); err == nil {
			t.Fatal("a chunk that skipped its predecessor was admitted")
		}
	})

	t.Run("second transfer", func(t *testing.T) {
		other, err := EncodeSnapshotChunks(1, 9, body)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		var asm SnapshotAssembly
		if _, err := asm.Add(chunks[0]); err != nil {
			t.Fatalf("first chunk: %v", err)
		}
		if _, err := asm.Add(other[1]); err == nil {
			t.Fatal("a chunk from another capture was admitted into this one")
		}
	})

	t.Run("truncated frame", func(t *testing.T) {
		var asm SnapshotAssembly
		if _, err := asm.Add(chunks[0][:SnapshotChunkHeader-1]); err == nil {
			t.Fatal("a frame shorter than the chunk header was admitted")
		}
	})

	t.Run("empty body", func(t *testing.T) {
		if _, err := EncodeSnapshotChunks(1, 1, nil); err == nil {
			t.Fatal("an empty capture was encoded")
		}
	})
}

// cutChunks lays frames out as FuzzSnapshotAssembly reads them, each behind its length.
func cutChunks(frames ...[]byte) (out []byte) {
	for _, frame := range frames {
		out = append(binary.BigEndian.AppendUint16(out, uint16(len(frame))), frame...)
	}
	return out
}

// FuzzSnapshotAssembly: whatever frames come in whatever order, an assembly completes
// with the bytes declared alone, those of the chunks it admitted, admits no chunk
// twice, and holds no more than arrived beside what it reserves.
func FuzzSnapshotAssembly(f *testing.F) {
	chunks := func(run, tick uint64, whole bool, body string, size int) [][]byte {
		out, err := EncodeSnapshotChunksOf(run, tick, 1, whole, []byte(body), size)
		if err != nil {
			f.Fatal(err)
		}
		return out
	}
	one, two := chunks(1, 7, false, "a world in three chunks", 8), chunks(1, 8, true, "the world after it", 8)
	f.Add(cutChunks(one...))
	f.Add(cutChunks(one[0], one[0], one[1], two[0], one[2], two[1], two[1], two[2], one[2], two[2]))
	f.Add(cutChunks(chunks(2, 1, true, "a new run's first", 40)[0], one[0], one[1]))
	f.Add(cutChunks(append(append(slices.Clone(one), chunks(1, 7, true, "whole, of that tick", 40)...), one...)...))
	later := chunks(1, 7, false, "the next host's of it", 8)
	for _, frame := range later {
		frame[SnapshotChunkHeader-1]++ // its term
	}
	f.Add(cutChunks(append(append(slices.Clone(one), later...), one...)...))
	f.Add(cutChunks(one[0], one[2]))
	f.Add(cutChunks(append(one[0], "more than the body"...), one[1]))
	f.Add(cutChunks(chunkHeaderFor(9, 0, 1<<20, MaxSnapshotBytes, []byte("first"))))
	f.Add(cutChunks(chunkHeaderFor(0, 0, 1, 9, []byte("short")), chunkHeaderFor(0, 0, 1, 5, []byte("whole")), nil))
	f.Add(cutChunks(chunkHeaderFor(3, 0, 2, 5, []byte("more than five")), chunkHeaderFor(3, 1, 2, 5, []byte("and more"))))
	f.Fuzz(func(t *testing.T, p []byte) {
		type chunk struct {
			run, tick, term uint64
			whole           byte
			index           uint32
		}
		var asm, join SnapshotAssembly
		var joined error
		admitted, body, arrived := map[chunk]bool{}, []byte(nil), 0
		for len(p) >= 2 {
			n := min(int(binary.BigEndian.Uint16(p)), len(p)-2)
			frame := p[2 : 2+n]
			p = p[2+n:]
			took, done, err := asm.AddChunk(frame, anyTick, anyTick)
			if took {
				c := chunk{binary.BigEndian.Uint64(frame), binary.BigEndian.Uint64(frame[8:]), binary.BigEndian.Uint64(frame[29:]), frame[28], binary.BigEndian.Uint32(frame[16:])}
				if admitted[c] {
					t.Fatalf("chunk %+v was admitted twice", c)
				}
				if admitted[c] = true; c.index == 0 {
					body = nil
				}
				body = append(body, frame[SnapshotChunkHeader:]...)
			}
			tick, got := asm.Result()
			if done && (err != nil || !took || !bytes.Equal(got, body) || len(body) != int(binary.BigEndian.Uint32(frame[24:])) || tick != binary.BigEndian.Uint64(frame[8:])) {
				t.Fatalf("a transfer completed at tick %d with %d bytes (%v), of %d admitted; want the %d declared", tick, len(got), err, len(body), binary.BigEndian.Uint32(frame[24:]))
			}
			if took && len(got) > int(binary.BigEndian.Uint32(frame[24:])) {
				t.Fatalf("an assembly holds %d bytes of a transfer that declared %d", len(got), binary.BigEndian.Uint32(frame[24:]))
			}
			if arrived += n; cap(got) > max(snapshotReserve, 2*arrived) {
				t.Fatalf("an assembly holds %d bytes for the %d that arrived", cap(got), arrived)
			}
			if joined != nil {
				continue
			}
			whole := false
			if whole, joined = join.Add(frame); whole && !done {
				t.Fatal("a join's stream completed a transfer the same frames do not complete elsewhere")
			}
		}
	})
}
