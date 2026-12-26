package network

import (
	"encoding/binary"
	"errors"
	"math"
	"testing"
)

// anyTick is the horizon of a receiver that would take a transfer of any run and tick.
const anyTick = math.MaxUint64

// chunkHeaderFor builds a chunk header that declares a transfer of total bytes and
// carries payload of its own. It is written by hand rather than through
// EncodeSnapshotChunks because the point is a chunk whose declared length and
// delivered length disagree, which the encoder cannot produce.
func chunkHeaderFor(tick uint64, index, count, total uint32, payload []byte) []byte {
	frame := make([]byte, SnapshotChunkHeader+len(payload))
	binary.BigEndian.PutUint64(frame[8:16], tick)
	binary.BigEndian.PutUint32(frame[16:20], index)
	binary.BigEndian.PutUint32(frame[20:24], count)
	binary.BigEndian.PutUint32(frame[24:28], total)
	copy(frame[SnapshotChunkHeader:], payload)
	return frame
}

// TestAssemblyAllocatesForBytesThatArrived: a declared length is the sender's claim,
// so the receiver's buffer grows with the bytes that arrive rather than reserving for
// it, or one 28-byte header would make it hold the whole ceiling, per source.
func TestAssemblyAllocatesForBytesThatArrived(t *testing.T) {
	t.Parallel()
	var asm SnapshotAssembly

	// One first chunk of a transfer declaring the largest body the protocol allows.
	admitted, done, err := asm.AddChunk(chunkHeaderFor(9, 0, 4096, MaxSnapshotBytes, []byte("first")), anyTick, anyTick)
	if err != nil || !admitted || done {
		t.Fatalf("first chunk: admitted=%v done=%v err=%v", admitted, done, err)
	}
	if got := cap(asm.body); got > snapshotReserve {
		t.Fatalf("reserved %d bytes for %d bytes of payload; the reservation ceiling is %d",
			got, len("first"), snapshotReserve)
	}
}

// TestAssemblyRefusesABodyBeyondTheCeiling keeps the sanity bound honest. It is
// three orders of magnitude above a measured capture of this world, so reaching it
// is not a large world, it is a number.
func TestAssemblyRefusesABodyBeyondTheCeiling(t *testing.T) {
	t.Parallel()
	var asm SnapshotAssembly
	if _, _, err := asm.AddChunk(chunkHeaderFor(9, 0, 2, MaxSnapshotBytes+1, []byte("x")), anyTick, anyTick); err == nil {
		t.Fatal("a body past the ceiling was admitted")
	}
}

// TestAChunkPastTheHorizonLeavesItsAssemblyAsItWas: a transfer naming a tick, or a run,
// past the last its receiver may be sent would order ahead of every real one after it. It
// is refused with the one under way kept, and one at the horizon completes.
func TestAChunkPastTheHorizonLeavesItsAssemblyAsItWas(t *testing.T) {
	t.Parallel()
	const run, last = 0, 60
	var asm SnapshotAssembly
	if admitted, _, err := asm.AddChunk(chunkHeaderFor(9, 0, 2, 10, []byte("first")), run, last); err != nil || !admitted {
		t.Fatalf("the transfer under way: admitted=%v err=%v", admitted, err)
	}
	later := chunkHeaderFor(1, 0, 1, 5, []byte("later"))
	binary.BigEndian.PutUint64(later[0:8], run+1)
	for what, frame := range map[string][]byte{
		"tick": chunkHeaderFor(last+1, 0, 1, 5, []byte("later")), "run": later,
	} {
		if admitted, done, err := asm.AddChunk(frame, run, last); admitted || done || !errors.Is(err, ErrSnapshotAhead) {
			t.Fatalf("a %s past the horizon: admitted=%v done=%v err=%v, want it refused", what, admitted, done, err)
		}
	}
	if _, done, err := asm.AddChunk(chunkHeaderFor(9, 1, 2, 10, []byte("again")), run, last); err != nil || !done {
		t.Fatalf("the transfer under way did not complete past a refused one: done=%v err=%v", done, err)
	}
	if _, done, err := asm.AddChunk(chunkHeaderFor(last, 0, 1, 5, []byte("whole")), run, last); err != nil || !done {
		t.Fatalf("a transfer at the horizon did not complete: done=%v err=%v", done, err)
	}
	if tick, body := asm.Result(); tick != last || string(body) != "whole" {
		t.Fatalf("the assembly holds tick %d and %q, want the last transfer's", tick, body)
	}
}

// TestAssemblyStillReassemblesARealTransfer is the non-vacuous half: a bound that
// broke an ordinary capture would be worse than the thing it was defending against.
func TestAssemblyStillReassemblesARealTransfer(t *testing.T) {
	t.Parallel()
	body := make([]byte, 3*SnapshotChunkBody+17)
	for i := range body {
		body[i] = byte(i)
	}
	chunks, err := EncodeSnapshotChunks(1, 42, body)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	var asm SnapshotAssembly
	for i, c := range chunks {
		done, err := asm.Add(c)
		if err != nil {
			t.Fatalf("chunk %d: %v", i, err)
		}
		if done != (i == len(chunks)-1) {
			t.Fatalf("chunk %d reported done=%v", i, done)
		}
	}
	tick, got := asm.Result()
	if tick != 42 || string(got) != string(body) {
		t.Fatalf("reassembled tick %d and %d bytes, want 42 and %d", tick, len(got), len(body))
	}
}
