package network

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	link "github.com/lixenwraith/vif/pkg/network"

	"github.com/lixenwraith/vif/internal/parameter"
)

// AuthorityTerm is the authority generation. Term zero is "no session"; a session
// opens at FirstTerm and every successful handoff adds one.
type AuthorityTerm uint64

// FirstTerm is the term the instance that opens a session authors under.
const FirstTerm AuthorityTerm = 1

// maxTermUnkeyed is the last term an offer may name with no authority keys, as a
// hand-built fixture's does: who adopts one holds an entry for every term up to it, so
// this is near the most a frame could carry keys for.
const maxTermUnkeyed = 1 << 10

// AuthorityReport is a survivor's word of one authority, named by its term and its host,
// since two may hold one term: a notice says From lost it, which floods beyond that one's
// direct neighbors, and a membership report that From joined it, over Via, the neighbor it
// reaches it through, zero on a link of its own. Each is read once by its sender; the chain
// and the roster, not reports, name the candidates.
type AuthorityReport struct {
	Term AuthorityTerm `json:"term"`
	From link.PeerID   `json:"from"`
	Host link.PeerID   `json:"host"`
	Lost bool          `json:"lost,omitempty"`
	Via  link.PeerID   `json:"via,omitempty"`
	// Back is set by a run in a place it took back whose arrival the lost authority had
	// yet to flush, for its next host to cross another.
	Back bool `json:"back,omitempty"`
	// Sig is From's signature over the rest (Sign), so a forwarded report is still
	// its author's; a receiver checks it against the roster's key for From.
	Sig []byte `json:"sig,omitempty"`
}

// Sign makes r its author's, under key.
func (r AuthorityReport) Sign(key Key) AuthorityReport {
	r.Sig = nil
	if key.Valid() {
		r.Sig = ed25519.Sign(key.private, r.signable())
	}
	return r
}

// Verify reports that r's signature is From's, whose roster key is given.
func (r AuthorityReport) Verify(key string) bool {
	pub := DecodeKey(key)
	sig := r.Sig
	r.Sig = nil
	return pub != nil && ed25519.Verify(ed25519.PublicKey(pub), r.signable(), sig)
}

func (r AuthorityReport) signable() []byte {
	body, _ := json.Marshal(r) // plain data cannot fail to encode
	return signable("report", body)
}

// HandoffRecord is the evidence a receiver needs before it will adopt a term it
// has never seen. It carries the membership the successor is taking over, so
// adopting it is one decision rather than a term change followed by a roster
// negotiation.
type HandoffRecord struct {
	Term        AuthorityTerm `json:"term"`
	Authority   link.PeerID   `json:"authority"`
	Predecessor link.PeerID   `json:"predecessor"`

	// The membership, moved whole. Roster and slot assignments are the closed
	// roster (D-11); apart from the lost predecessor, the bots and who is away they
	// must agree across the handoff. The anchor is what a joiner admitted by the
	// successor adopts, carried unread as an offer's is (SessionOffer.Anchor).
	Roster []RosterEntry   `json:"roster"`
	Anchor json.RawMessage `json:"anchor"`

	// Chain is the candidate list the successor is taking over with, moved whole
	// for the same reason the roster is.
	Chain SuccessionChain `json:"chain,omitempty"`

	// TermKeys is the authority key of every term up to this one, the successor's
	// last, and KeepOut the keys and accounts the session keeps out; both moved
	// whole, as the chain is, so a successor's doors verify every pass issued so far.
	TermKeys []string `json:"term_keys,omitempty"`
	KeepOut  []string `json:"keep_out,omitempty"`

	// EvidenceTick is the newest retained authoritative tick the successor holds.
	// It is reported rather than enforced: a receiver reads how far back the world
	// it is about to adopt was last proved authoritative, which is the number that
	// says whether the handoff cost it anything.
	EvidenceTick uint64 `json:"evidence_tick"`

	// Sig is Authority's signature over the rest (Sign), so a forwarded record is
	// still the successor's; a receiver checks it against the roster's key for
	// Authority before it adopts the term.
	Sig []byte `json:"sig,omitempty"`
}

// Sign makes h its successor's, under key; one that does not encode stays unsigned.
func (h HandoffRecord) Sign(key Key) HandoffRecord {
	h.Sig = nil
	if !key.Valid() {
		return h
	}
	if body, err := h.signable(); err == nil {
		h.Sig = ed25519.Sign(key.private, body)
	}
	return h
}

// Verify reports that h's signature is Authority's, whose roster key is given; one that
// does not encode is nobody's.
func (h HandoffRecord) Verify(key string) bool {
	pub := DecodeKey(key)
	sig := h.Sig
	h.Sig = nil
	if pub == nil {
		return false
	}
	body, err := h.signable()
	return err == nil && ed25519.Verify(ed25519.PublicKey(pub), body, sig)
}

// signable fails where Anchor is no JSON, which its program alone can have written.
func (h HandoffRecord) signable() ([]byte, error) {
	body, err := json.Marshal(h)
	return signable("handoff", body), err
}

// Validate refuses a handoff record the succession rule could not have produced from
// held, the term the receiver holds. chain is the receiver's own, for the same reason
// the roster is: the check a receiver makes for itself is the half of the split-brain
// rule it can make.
func (h HandoffRecord) Validate(roster []RosterEntry, chain SuccessionChain, held AuthorityTerm) error {
	if h.Term < FirstTerm {
		return errors.New("handoff carries no authority term")
	}
	if h.Authority == 0 || h.Predecessor == 0 || h.Authority == h.Predecessor {
		return errors.New("handoff names invalid predecessor or authority")
	}
	if err := listsFit(h.Term, h.TermKeys, h.KeepOut, h.Chain); err != nil {
		return fmt.Errorf("handoff %w", err)
	}
	// Only players may author, so only they must agree, and on their places alone: a seat
	// crosses at its holder's word, and who is away, or gone for good since, is what each end
	// applied of the lost authority's crossings, where one cut off, or a playout behind, lacks
	// the last.
	players := func(in, other []RosterEntry) []RosterEntry {
		out := slices.DeleteFunc(slices.Clone(in), func(p RosterEntry) bool {
			return p.ID == h.Predecessor || p.Holder != 0 ||
				p.Away && !slices.ContainsFunc(other, func(o RosterEntry) bool { return o.ID == p.ID })
		})
		for i := range out {
			out[i].Away = false
		}
		return out
	}
	if !SameRoster(players(h.Roster, roster), players(roster, h.Roster)) {
		return errors.New("handoff carries different surviving players")
	}
	// The lost authority's own word that this one was gone ahead of it: what it plays split
	// off before the loss.
	if slices.ContainsFunc(roster, func(p RosterEntry) bool { return p.ID == h.Authority && p.Away }) {
		return errors.New("handoff names an authority this session went on without")
	}
	// The whole of the split-brain check, which the receiver makes for itself: every
	// candidate its own chain puts ahead of the author, of the players above and here by the
	// record's word, has had its turn. One the author's chain alone puts there had one too: a
	// departure the author lacks took that entry from this chain, or the list that says so.
	var ahead SuccessionChain
	for _, e := range h.Chain[:max(0, slices.IndexFunc(h.Chain, func(e ChainEntry) bool { return e.ID == h.Authority }))] {
		if _, held := chain.Lookup(e.ID); !held {
			ahead = append(ahead, e)
		}
	}
	candidates := SuccessionCandidates(h.Roster, h.Predecessor, append(ahead, chain...))
	if h.Term <= held || uint64(h.Term-held) > uint64(len(candidates)) {
		return fmt.Errorf("handoff enters term %d from term %d, which none of %d candidates takes",
			h.Term, held, len(candidates))
	}
	if want := candidates[h.Term-held-1]; h.Authority != want {
		return fmt.Errorf("handoff names participant %d for term %d; this roster's candidate for it is %d",
			h.Authority, h.Term, want)
	}
	// Its author's key is the last, since that is the key its passes bear.
	if i := slices.IndexFunc(h.Roster, func(p RosterEntry) bool { return p.ID == h.Authority }); i >= 0 &&
		len(h.TermKeys) != 0 && h.Roster[i].Key != "" && h.TermKeys[len(h.TermKeys)-1] != h.Roster[i].Key {
		return errors.New("handoff names an authority key for its term that is not its author's")
	}
	return nil
}

// listsFit refuses the lists a session moves whole, in an offer as in a handoff record,
// where no session wrote them: term keys that name one a term up to term, or none, as a
// hand-built fixture's do, no more kept out than a session keeps, and a chain held to what
// a published one is. Terms are compared unsigned, since one past an int would read as fewer.
func listsFit(term AuthorityTerm, termKeys, keepOut []string, chain SuccessionChain) error {
	switch n := uint64(term-FirstTerm) + 1; {
	case len(termKeys) != 0 && uint64(len(termKeys)) != n:
		return fmt.Errorf("names the authority keys of %d terms; term %d is the %dth", len(termKeys), term, n)
	case len(termKeys) == 0 && term > maxTermUnkeyed:
		return fmt.Errorf("names no authority key of its %d terms", n)
	case len(keepOut) > parameter.KeepOutKept:
		return fmt.Errorf("keeps out %d keys; a session keeps %d at most", len(keepOut), parameter.KeepOutKept)
	case !chain.Valid():
		return errors.New("lists more participants than a session holds, one twice, or one at no address a dial takes")
	}
	return nil
}

// SameRoster reports whether two rosters carry the same identities in the same
// slots. It is order-independent: what has to survive a handoff is the assignment,
// not the order the coordinator happened to store it in.
func SameRoster(a, b []RosterEntry) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	byID := func(p, q RosterEntry) int { return int(p.ID) - int(q.ID) }
	slices.SortFunc(x, byID)
	slices.SortFunc(y, byID)
	return slices.Equal(x, y)
}

// SuccessionCandidates is the list a lost authority's survivors walk: every
// surviving independent chain member, in chain order. The k-th takes the term k past
// the lost one's, so the records of two hosts down one list never tie. One away is no
// survivor, and a participant with no port is no candidate, since nobody could dial it.
// Local reach is never an input.
func SuccessionCandidates(roster []RosterEntry, lost link.PeerID, chain SuccessionChain) []link.PeerID {
	var out []link.PeerID
	for _, e := range chain {
		if e.ID != 0 && e.ID != lost && e.Addr != "" &&
			slices.ContainsFunc(roster, func(p RosterEntry) bool { return p.ID == e.ID && p.Holder == 0 && !p.Away }) {
			out = append(out, e.ID)
		}
	}
	return out
}

// EncodeAuthorityReport and its sibling are the wire forms. They are separate
// message kinds rather than shapes of one because a receiver acts on each at a
// different moment: a report is news, and a handoff is a membership change.
func EncodeAuthorityReport(r AuthorityReport) ([]byte, error) { return json.Marshal(r) }

// DecodeAuthorityReport parses one survivor's succession input.
func DecodeAuthorityReport(b []byte) (AuthorityReport, error) {
	var r AuthorityReport
	err := json.Unmarshal(b, &r)
	return r, err
}

// EncodeHandoff renders the record a successor publishes before it authors.
func EncodeHandoff(h HandoffRecord) ([]byte, error) { return json.Marshal(h) }

// DecodeHandoff parses one handoff record.
func DecodeHandoff(b []byte) (HandoffRecord, error) {
	var h HandoffRecord
	err := json.Unmarshal(b, &h)
	return h, err
}
