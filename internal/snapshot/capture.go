// Package snapshot is the shared-capture wire model — the capture and its header,
// the compressed keyframe and delta, the correction manifest with its section and
// page hashes, the selective shard set — and the cross-instance comparison
// surface: its key filters, line format and digest. Its readers take a world the
// caller has locked; nothing here acquires the world lock.
package snapshot

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/event"
	"github.com/lixenwraith/vif/internal/fsm"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
	"github.com/lixenwraith/vif/pkg/position"
)

// Capture and journal schemas are separate so compatibility errors identify
// which layout prevents an install.
const Schema = 93

// SharedCapture is the shared world at one tick (D-19): the shared component
// stores, the allocator's next ID, the Shared RNG stream positions, and the private
// state each system declares. Everything an install recomputes (flow fields,
// spatial index, passability grid) and everything player-domain is absent.
type SharedCapture struct {
	Header  CaptureHeader           `json:"header"`
	World   engine.SharedWorldState `json:"world"`
	Streams []engine.StreamState    `json:"streams"`
	Systems []SystemStateRecord     `json:"systems"`

	// Status is the compared surface's registry half: every key SharedKey admits.
	// Cumulative species counters live here. They affect no future outcome, so no
	// system declares them under D-19, but D-11 requires two instances to agree on
	// them: a joiner holding its own totals would read as divergent from its first
	// tick and never converge.
	Status StatusState `json:"status"`

	// FSM is the shared machine's runtime position. Which state each region stands
	// in and how long it has stood there decides when the next timed transition
	// fires, so an installed world that entered its states at other ticks reaches
	// its next escalation on a different tick.
	FSM fsm.MachineState `json:"fsm"`
}

// StatusState is the shared half of the status registry, by metric type. Keys are
// sorted within each list so a capture is byte-comparable.
type StatusState struct {
	Ints    []IntCell    `json:"ints,omitempty"`
	Bools   []BoolCell   `json:"bools,omitempty"`
	Floats  []FloatCell  `json:"floats,omitempty"`
	Strings []StringCell `json:"strings,omitempty"`
}

// IntCell is one integer metric.
type IntCell struct {
	Key   string `json:"k"`
	Value int64  `json:"v"`
}

// BoolCell is one boolean metric.
type BoolCell struct {
	Key   string `json:"k"`
	Value bool   `json:"v"`
}

// FloatCell is one float metric.
type FloatCell struct {
	Key   string  `json:"k"`
	Value float64 `json:"v"`
}

// StringCell is one string metric.
type StringCell struct {
	Key   string `json:"k"`
	Value string `json:"v"`
}

// CaptureHeader names the tick a capture describes and the build, configuration
// and corpus it assumes. Identity is checked before an install writes anything: a
// capture installed under a different one diverges for reasons no digest
// attributes.
type CaptureHeader struct {
	Schema         int           `json:"schema"`
	JournalSchema  uint64        `json:"journal_schema"`
	Run            uint64        `json:"run"`
	Tick           uint64        `json:"tick"`
	TickInterval   time.Duration `json:"tick_interval"`
	Seed           uint64        `json:"seed"`
	Session        uint64        `json:"session"`
	ScenarioID     string        `json:"scenario_id"`
	ScenarioDigest string        `json:"scenario_digest"`
	ContentID      string        `json:"content_id"`
	ContentPin     string        `json:"content_pin"`
	ContentFiles   uint64        `json:"content_files"`
	ContentBlocks  uint64        `json:"content_blocks"`
	ContentLines   uint64        `json:"content_lines"`

	// MapWidth and MapHeight are the D-14 shared bounds: simulation state rather
	// than this instance's terminal, and a joiner adopts them.
	MapWidth  int `json:"map_width"`
	MapHeight int `json:"map_height"`

	// Term is the authority generation this capture was produced under and
	// Authority the participant that produced it. A receiver ignores an artifact
	// from a term older than the one it holds and refuses one from a term it has
	// never been handed. Zero on a solo run.
	Term      network.AuthorityTerm `json:"term,omitempty"`
	Authority uint32                `json:"authority,omitempty"`

	// Crossings fences applied ordinary artifacts per participant, including late
	// arrivals. Barrier-bound artifacts use the capture tick instead.
	Crossings link.CrossingFences `json:"crossings,omitempty"`

	// Held is a hold of the session standing as the world was read, Start one that waits for
	// its host to start a new game, and Rate what the session runs at: the clock, which no
	// body carries, said here to whoever lost the crossing that set it. No root, difference
	// or compared surface reads them.
	Held  bool             `json:"held,omitempty"`
	Start bool             `json:"start,omitempty"`
	Rate  engine.TimeScale `json:"rate"`

	// Integrity hashes the capture body with this field zeroed. "Did this arrive
	// intact" and "does this describe my build" are separate questions and an
	// install answers both.
	Integrity uint64 `json:"integrity"`
}

// validate refuses a header no run writes: a map the grid does not hold, a tick past
// parameter.SnapshotTickMax, fences out of their normal form or of more sources than the
// identities a coordinator hands out, one more than the players it seats, a game waiting
// for its start with no hold, or a rate no run plays at.
func (h CaptureHeader) validate() error {
	width, height := position.Clamp(h.MapWidth, h.MapHeight)
	switch {
	case min(width, height) < 1 || width != h.MapWidth || height != h.MapHeight:
		return fmt.Errorf("the header names a map of %dx%d", h.MapWidth, h.MapHeight)
	case h.Tick > parameter.SnapshotTickMax:
		return fmt.Errorf("the header names tick %d", h.Tick)
	case len(h.Crossings) > parameter.MaxPlayers+1 || !h.Crossings.Equal(h.Crossings.Normalize()):
		return fmt.Errorf("the header's %d crossing fences are not one a participant in order", len(h.Crossings))
	case h.Start && !h.Held:
		return errors.New("the header names a game waiting for its start and no hold")
	case !slices.Contains(engine.ScaleLadder, h.Rate):
		return fmt.Errorf("the header names a rate of %s", h.Rate)
	}
	return nil
}

// ErrOutrun refuses a capture its receiver's clock has outrun; see Outrun.
var ErrOutrun = errors.New("the capture is further behind this instance than a projection of it is fed")

// Outrun refuses a capture a clock at tick has run further past than what its instance kept
// could feed a projection over, as a guest's has whose host stood still, or keeps under
// about 45% of its rate. Pacing stands the gap out, a slow host's each time it opens, and
// nothing sent until then could be installed.
func (h CaptureHeader) Outrun(tick uint64) error {
	if tick > h.Tick+parameter.SnapshotProjectTicks {
		return ErrOutrun
	}
	return nil
}

// validStream refuses a stream of any domain but the shared one, whose streams are all a
// capture is read from: a row is named by its domain, and an install resumes no other.
func validStream(st engine.StreamState) error {
	if st.Domain != core.DomainShared {
		return fmt.Errorf("stream %q is of domain %d", st.Label, st.Domain)
	}
	return nil
}

// validate refuses cells a capture is not read from: a key the compared surface leaves
// out, one twice, which the key order shows, or a machine's state past the ones it counts.
func (s StatusState) validate() error {
	index, count := int64(0), int64(0)
	for _, c := range s.Ints {
		switch c.Key {
		case "fsm.state_index":
			index = c.Value
		case "fsm.state_count":
			count = c.Value
		}
	}
	if index < 0 || index >= max(count, 1) {
		return fmt.Errorf("the status cells stand in state %d of %d", index, count)
	}
	return cmp.Or(
		validKeys(s.Ints, func(c IntCell) string { return c.Key }),
		validKeys(s.Bools, func(c BoolCell) string { return c.Key }),
		validKeys(s.Floats, func(c FloatCell) string { return c.Key }),
		validKeys(s.Strings, func(c StringCell) string { return c.Key }))
}

func validKeys[C any](cells []C, key func(C) string) error {
	last := ""
	for _, c := range cells {
		k := key(c)
		if !SharedKey(k) || k <= last {
			return fmt.Errorf("status cell %q is not shared, or is out of the key order", k)
		}
		last = k
	}
	return nil
}

// validParts holds what a keyframe or a delta carries beside its rows to what a capture is
// read from; the world itself is the install's to check.
func validParts(h CaptureHeader, streams []engine.StreamState, status StatusState) error {
	if err := h.validate(); err != nil {
		return err
	}
	for _, st := range streams {
		if err := validStream(st); err != nil {
			return err
		}
	}
	return status.validate()
}

// SystemStateRecord is one system's declared private state (D-19), named by the
// system so a capture survives systems being added, removed or reordered between
// builds. Data is opaque bytes: SaveShared promises bytes and the wall system
// hands over the maze generator's binary form, which is not JSON.
type SystemStateRecord struct {
	System string `json:"system"`
	Data   []byte `json:"data"`
}

// Anchor is the identity half of a header, in the shape the journal anchor
// comparison takes. A header reaches that comparison both from a whole capture,
// verified with its body, and from a correction manifest, which carries the
// header alone.
func Anchor(h CaptureHeader) event.JournalAnchor {
	return event.JournalAnchor{
		Schema:         h.JournalSchema,
		Seed:           h.Seed,
		Session:        h.Session,
		ScenarioID:     h.ScenarioID,
		ScenarioDigest: h.ScenarioDigest,
		ContentID:      h.ContentID,
		ContentPin:     h.ContentPin,
		ContentFiles:   h.ContentFiles,
		ContentBlocks:  h.ContentBlocks,
		ContentLines:   h.ContentLines,
		TickInterval:   int64(h.TickInterval),
	}
}

// Integrity hashes a capture with the header's integrity field zeroed, so the value
// covers everything except itself. An Encoder's own method reuses its encodings.
func Integrity(cap SharedCapture) (uint64, error) { return new(Encoder).Integrity(cap) }

// EncodeCapture renders a capture as sections, encoding afresh.
func EncodeCapture(cap SharedCapture) ([]byte, error) { return new(Encoder).EncodeCapture(cap) }
