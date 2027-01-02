package network

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lixenwraith/auth/signed"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// TestAProofIsGoodAtOneDoorForOneNonce: a key's proof verifies under the nonce and
// the binding it was made for and under no other, and only as that key's. So a door
// ending its own TLS, open to any key, takes a dial straight at it and refuses the proof
// a stranger between carried on, whatever that did to how the two bind; a dial that reads
// another leaf in the door's question than it was shown proves nothing there.
func TestAProofIsGoodAtOneDoorForOneNonce(t *testing.T) {
	k, other := NewKey(), NewKey()
	nonce, binding := NewNonce(), ChannelBinding([]byte("a leaf certificate"))
	proof := k.SignProof(nonce, binding)
	if !VerifyProof(k.Public(), proof, nonce, binding) {
		t.Fatal("a proof is refused at the door it was made for")
	}
	for name, ok := range map[string]bool{
		"another nonce":     VerifyProof(k.Public(), proof, NewNonce(), binding),
		"an unbound door":   VerifyProof(k.Public(), proof, nonce, nil),
		"another key":       VerifyProof(other.Public(), proof, nonce, binding),
		"no key":            VerifyProof(nil, proof, nonce, binding),
		"a truncated proof": VerifyProof(k.Public(), proof[:len(proof)-1], nonce, binding),
	} {
		if ok {
			t.Errorf("%s verifies", name)
		}
	}
	if len(nonce) < 20 || nonce == NewNonce() {
		t.Errorf("a nonce is %q", nonce)
	}
	door, served, ws := tlsDoors(t, nil)
	middleTLS, err := link.SelfSignedTLS(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"vifs://" + tlsListen(t, served, door), ws} {
		scheme := strings.SplitN(at, ":", 2)[0]
		if err := dialPhrase(at, nil)(""); err != nil {
			t.Errorf("a dial straight at a %s door: %v", scheme, err)
		}
		if err := dialPhrase(at, hideTLS)(""); err != nil {
			t.Errorf("a page's dial at a %s door: %v", scheme, err)
		}
		for name, tt := range unbindings(middleTLS) {
			var answered atomic.Bool
			middle := middleOf(t, at, middleTLS, tt.ask, func(_ AuthResponse, a *AuthRequest) {
				answered.Store(true)
				if tt.ans != nil {
					tt.ans(a)
				}
			})
			if err := dialPhrase(middle, nil)(""); !unbound(err, answered.Load(), tt.stops) {
				t.Errorf("%s at a %s door: %v, the dial's answer sent %t", name, scheme, err, answered.Load())
			}
		}
	}
}

// TestAKeyIsKeptAsItsSeed: a key stored and read back signs as the same key, and
// bytes of another length or an empty key are refused rather than read as one.
func TestAKeyIsKeptAsItsSeed(t *testing.T) {
	k := NewKey()
	doc, err := json.Marshal(k)
	if err != nil {
		t.Fatal(err)
	}
	var back Key
	if err := json.Unmarshal(doc, &back); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back.Public(), k.Public()) || !back.Valid() {
		t.Fatal("a kept key reads back as another")
	}
	if err := json.Unmarshal([]byte(`"AAAA"`), &back); err == nil {
		t.Error("a short seed reads as a key")
	}
	if _, err := json.Marshal(Key{}); err == nil {
		t.Error("an empty key marshals")
	}
	if (Key{}).Public() != nil || (Key{}).Valid() {
		t.Error("an empty key has a public half")
	}
}

// TestAPassAdmitsItsKeyUntilItExpires: a pass verifies under the term key it names
// within its life, through a frame's JSON, and is refused expired, from the future,
// under an unknown term or another authority, tampered with, or shown as a ticket.
func TestAPassAdmitsItsKeyUntilItExpires(t *testing.T) {
	authority, participant, other := NewKey(), NewKey(), NewKey()
	now := time.Unix(1_800_000_000, 0)
	body := PassBody{Session: "0123456789abcdef", Authority: authority.Public(), Key: participant.Public(),
		Kind: AdmitPlay, Account: "acct:7", Name: "lixen", Term: FirstTerm + 1}
	terms := func(term AuthorityTerm) []byte {
		if term == FirstTerm+1 {
			return authority.Public()
		}
		return nil
	}
	pass, err := SignPass(authority, body, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pass.Body), `"kind":"play"`) {
		t.Errorf("a kind travels by name: %s", pass.Body)
	}
	// Through the frame it travels in, and back.
	doc, _ := json.Marshal(AuthRequest{Keys: []Proof{participant.Prove(NewNonce(), nil)}, Pass: pass})
	var req AuthRequest
	if err := json.Unmarshal(doc, &req); err != nil {
		t.Fatal(err)
	}
	got, err := VerifyPass(req.Pass, terms, now.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if got.Account != "acct:7" || got.Name != "lixen" || !bytes.Equal(got.Key, participant.Public()) ||
		got.Term != FirstTerm+1 || got.Expires-got.Issued != 3600 || got.Kind != AdmitPlay {
		t.Errorf("the pass read back is %+v", got)
	}
	if got.Renewable(now.Add(29*time.Minute)) || !got.Renewable(now.Add(31*time.Minute)) {
		t.Error("a pass renews past half its life")
	}
	capped, _ := SignPass(authority, body, now, 0)
	if c, err := VerifyPass(capped, terms, now); err != nil || time.Duration(c.Expires-c.Issued)*time.Second != parameter.PassLifetime {
		t.Errorf("a life of zero is the cap: %v %v", c.Expires-c.Issued, err)
	}
	tampered := *pass
	tampered.Body = []byte(strings.Replace(string(pass.Body), `"acct:7"`, `"acct:8"`, 1))
	asTicket := *pass
	for name, err := range map[string]error{
		"expired":            second(VerifyPass(pass, terms, now.Add(time.Hour+parameter.AuthClockLeeway+time.Second))),
		"from the future":    second(VerifyPass(pass, terms, now.Add(-parameter.AuthClockLeeway-time.Second))),
		"an unknown term":    second(VerifyPass(pass, func(AuthorityTerm) []byte { return nil }, now)),
		"another authority":  second(VerifyPass(pass, func(AuthorityTerm) []byte { return other.Public() }, now)),
		"a tampered body":    second(VerifyPass(&tampered, terms, now)),
		"shown as a ticket":  second(VerifyTicket(&asTicket, now, authority.Public())),
		"no pass":            second(VerifyPass(nil, terms, now)),
		"an empty signature": second(VerifyPass(&Signed{Body: pass.Body}, terms, now)),
	} {
		if err == nil {
			t.Errorf("%s verifies", name)
		}
	}
	if _, err := SignPass(authority, PassBody{Authority: authority.Public(), Key: participant.Public(), Kind: AdmitPlay}, now, 0); err == nil {
		t.Error("a pass with no term is signed")
	}
	if _, err := SignPass(Key{}, body, now, 0); err == nil {
		t.Error("an empty key signs")
	}
}

// TestATicketAdmitsItsSubjectOnceWithinItsMinute: a ticket verifies under the
// router's key for TicketLifetime and its id is spent once; a door remembers at
// most its bound of spent ids and refuses a fresh one past it.
func TestATicketAdmitsItsSubjectOnceWithinItsMinute(t *testing.T) {
	router, participant := NewKey(), NewKey()
	now := time.Unix(1_800_000_000, 0)
	body := TicketBody{Session: "0123456789abcdef", Kind: AdmitPlay, Subject: SubjectOf(scriptedAddr), Key: participant.Public()}
	ticket, err := SignTicket(router, body, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyTicket(ticket, now.Add(parameter.TicketLifetime), router.Public())
	if err != nil {
		t.Fatal(err)
	}
	if got.Subject != "addr:192.0.2.1" || got.ID == "" || !bytes.Equal(got.Key, participant.Public()) ||
		time.Duration(got.Expires-got.Issued)*time.Second != parameter.TicketLifetime {
		t.Errorf("the ticket read back is %+v", got)
	}
	again, _ := SignTicket(router, body, now)
	if a, _ := VerifyTicket(again, now, router.Public()); a.ID == got.ID {
		t.Error("two tickets share an id")
	}
	var spent SpentTickets
	if !spent.Spend(got, now) || spent.Spend(got, now) {
		t.Error("a ticket is spent once")
	}
	spent = SpentTickets{Max: 2}
	spent.Spend(got, now)
	third, _ := SignTicket(router, body, now)
	tb, _ := VerifyTicket(third, now, router.Public())
	if !spent.Spend(tb, now) {
		t.Error("the second of two is refused")
	}
	fourth, _ := SignTicket(router, body, now)
	fb, _ := VerifyTicket(fourth, now, router.Public())
	if spent.Spend(fb, now) {
		t.Error("a door past its bound spends more")
	}
	last, late := now.Add(parameter.TicketLifetime+parameter.AuthClockLeeway), SpentTickets{}
	if a, err := VerifyTicket(again, last, router.Public()); err != nil || !late.Spend(a, last) || late.Spend(a, last) || spent.Spend(got, last) {
		t.Errorf("in the last second a ticket verifies (%v) it is not spent once", err)
	}
	later := last.Add(time.Second)
	fifth, _ := SignTicket(router, body, later)
	if lb, _ := VerifyTicket(fifth, later, router.Public()); !spent.Spend(lb, later) || spent.Spend(fb, later) {
		t.Error("expired ids are not swept, or a ticket that ended was spent")
	}
	for name, err := range map[string]error{
		"expired":         second(VerifyTicket(ticket, now.Add(parameter.TicketLifetime+parameter.AuthClockLeeway+time.Second), router.Public())),
		"another key":     second(VerifyTicket(ticket, now, participant.Public())),
		"shown as a pass": second(VerifyPass(ticket, func(AuthorityTerm) []byte { return router.Public() }, now)),
	} {
		if err == nil {
			t.Errorf("%s verifies", name)
		}
	}
	if _, err := SignTicket(router, TicketBody{Session: "x", Kind: AdmitPlay}, now); err == nil {
		t.Error("a ticket with no subject is signed")
	}
	if _, err := SignTicket(router, TicketBody{Session: strings.Repeat("n", MaxSessionName+1), Kind: AdmitPlay, Subject: "s"}, now); err == nil {
		t.Error("a ticket for an overlong name is signed")
	}
	if _, err := SignTicket(router, TicketBody{Session: "x", Door: "a name no router gives", Kind: AdmitPlay, Subject: "s"}, now); err == nil {
		t.Error("a ticket for a door no router names is signed")
	}
}

// TestATicketGateAdmitsAProvedKeyToItsSessionOnce: the gate admits a ticket under
// either of the router's keys, for its session, the door its run holds as the dial
// comes, none at a pod, and its door's kind, over a key the dial proved, once; each of
// those missing refuses it, and a refusal spends nothing. One expired under the key a
// rotation left is refused as expired.
func TestATicketGateAdmitsAProvedKeyToItsSessionOnce(t *testing.T) {
	router, participant, stranger, previous := NewKey(), NewKey(), NewKey(), NewKey()
	const door, another = "0011223344556677", "8899aabbccddeeff"
	held := door
	gate := &TicketGate{Keys: [][]byte{previous.Public(), router.Public()}, Session: "0123456789abcdef"}
	routed := &TicketGate{Keys: gate.Keys, Session: gate.Session, Door: func() string { return held }}
	own := TicketBody{Session: gate.Session, Kind: AdmitPlay, Subject: "addr:192.0.2.1", Key: participant.Public()}
	ticket := func(signer Key, edit func(*TicketBody)) *Signed {
		body := own
		if edit != nil {
			edit(&body)
		}
		s, err := SignTicket(signer, body, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	at := func(door string) *Signed { return ticket(router, func(b *TicketBody) { b.Door = door }) }
	good, atDoor, proved := ticket(router, nil), at(door), []string{participant.ID()}
	for why, refused := range map[string]struct {
		gate  *TicketGate
		shown *Signed
		keys  []string
		kind  AdmissionKind
	}{
		"another session's":                  {gate, ticket(router, func(b *TicketBody) { b.Session = "fedcba9876543210" }), proved, AdmitPlay},
		"for a door, at a pod":               {gate, atDoor, proved, AdmitPlay},
		"for a pod, at a door":               {routed, good, proved, AdmitPlay},
		"for another door":                   {routed, at(another), proved, AdmitPlay},
		"to play, at a door to watch":        {gate, good, proved, AdmitWatch},
		"over a key the dial did not prove":  {gate, good, []string{stranger.ID()}, AdmitPlay},
		"naming no key":                      {gate, ticket(router, func(b *TicketBody) { b.Key = nil }), proved, AdmitPlay},
		"under a key the gate does not hold": {gate, ticket(stranger, nil), proved, AdmitPlay},
	} {
		var refusal *Refusal
		if body, err := refused.gate.Admit(refused.shown, refused.keys, refused.kind); !errors.As(err, &refusal) || refusal.Code != RefusalCredential {
			t.Errorf("a ticket %s was answered %+v, %v", why, body, err)
		}
	}
	if body, err := gate.Admit(good, proved, AdmitPlay); err != nil || body.Subject != own.Subject {
		t.Fatalf("the ticket two refusals read was answered %+v, %v", body, err)
	}
	if body, err := gate.Admit(good, proved, AdmitPlay); err == nil {
		t.Fatalf("a spent ticket admitted again: %+v", body)
	}
	// The door's tunnel comes back under another name, and then under its own.
	held = another
	if body, err := routed.Admit(atDoor, proved, AdmitPlay); err == nil {
		t.Fatalf("a ticket for the name a door held before admitted: %+v", body)
	}
	held = door
	if body, err := routed.Admit(atDoor, proved, AdmitPlay); err != nil || body.Door != door {
		t.Fatalf("a ticket for the name a door holds was answered %+v, %v", body, err)
	}
	stale, err := SignTicket(previous, own, time.Now().Add(-parameter.TicketLifetime-parameter.AuthClockLeeway-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Admit(stale, proved, AdmitPlay); err == nil || !strings.Contains(err.Error(), "has expired") {
		t.Fatalf("a ticket expired under the previous key was answered %v", err)
	}
}

// TestATicketsLeavesAreTheRoutersWord: a pod reads what its router showed a dial off a
// ticket good at its gate and off no other, before it admits by it and spending nothing;
// a router signs digests alone, as many as a route may show.
func TestATicketsLeavesAreTheRoutersWord(t *testing.T) {
	router, stranger, participant := NewKey(), NewKey(), NewKey()
	gate := &TicketGate{Keys: [][]byte{router.Public()}, Session: "0123456789abcdef"}
	leaf := ChannelBinding([]byte("a leaf certificate"))
	body := TicketBody{Session: gate.Session, Kind: AdmitPlay, Subject: "addr:192.0.2.1", Key: participant.Public(), Leaves: [][]byte{leaf}}
	good, err := SignTicket(router, body, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if leaves, err := gate.Leaves(good); err != nil || len(leaves) != 1 || !bytes.Equal(leaves[0], leaf) {
		t.Fatalf("the gate read %x, %v", leaves, err)
	}
	if _, err := gate.Admit(good, []string{participant.ID()}, AdmitPlay); err != nil {
		t.Fatalf("a ticket its leaves were read off was answered %v", err)
	}
	forged, _ := SignTicket(stranger, body, time.Now())
	elsewhere := body
	elsewhere.Session = "fedcba9876543210"
	others, _ := SignTicket(router, elsewhere, time.Now())
	for name, shown := range map[string]*Signed{"another key's": forged, "another session's": others} {
		if leaves, err := gate.Leaves(shown); !errors.Is(err, &Refusal{Code: RefusalCredential}) || leaves != nil {
			t.Errorf("%s ticket read as leaves %x, %v", name, leaves, err)
		}
	}
	longest := TicketBody{Session: strings.Repeat("n", MaxSessionName), Kind: AdmitCreate, Subject: strings.Repeat("s", maxSubject),
		Name: strings.Repeat("n", parameter.ParticipantNameMax), Key: participant.Public(), Leaves: slices.Repeat([][]byte{leaf}, MaxLeaves)}
	if err := second(SignTicket(router, longest, time.Now())); err != nil {
		t.Errorf("a ticket of every field at its longest is not signed: %v", err)
	}
	for name, leaves := range map[string][][]byte{"no digest": {leaf[1:]}, "more than a route shows": slices.Repeat([][]byte{leaf}, MaxLeaves+1)} {
		if body.Leaves = leaves; second(SignTicket(router, body, time.Now())) == nil {
			t.Errorf("a ticket naming %s is signed", name)
		}
	}
}

// TestADoorTakesFourTicketKeysAtMost: -admit ticket names the router's current key
// and what a rotation leaves; more than a door checks a token against are refused
// at the flag, where a gate that held them would refuse every order.
func TestADoorTakesFourTicketKeysAtMost(t *testing.T) {
	var ids []string
	for range signed.MaxKeys + 1 {
		ids = append(ids, NewKey().ID())
	}
	if keys, err := ParseTicketKeys(strings.Join(ids[:signed.MaxKeys], ", ")); err != nil || len(keys) != signed.MaxKeys {
		t.Fatalf("%d keys read as %d, %v", signed.MaxKeys, len(keys), err)
	}
	if _, err := ParseTicketKeys(strings.Join(ids, ",")); err == nil {
		t.Fatalf("%d keys were taken", len(ids))
	}
	if _, err := ParseTicketKeys(ids[0] + ",not-a-key"); err == nil {
		t.Fatal("a key of another form was taken")
	}
}

// TestATokenOpensWithinItsBoundAndItsKindsLifeAlone: a body past signed.MaxBody, one
// with no life, one that outlives what its kind is issued for and one with a field
// this build does not know are refused under the signer's own key, which no issuer
// of vif's writes and a stolen key or a later build could.
func TestATokenOpensWithinItsBoundAndItsKindsLifeAlone(t *testing.T) {
	key, participant := NewKey(), NewKey()
	now := time.Unix(1_800_000_000, 0)
	terms := func(AuthorityTerm) []byte { return key.Public() }
	// seal signs a body as vif's signer would with the checks of sign set aside.
	seal := func(domain string, body any) *Signed {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return &Signed{Body: raw, Sig: ed25519.Sign(key.private, signable(domain, raw))}
	}
	body := func(life time.Duration, name string) TicketBody {
		return TicketBody{Session: "0123456789abcdef", Kind: AdmitPlay, Subject: "addr:192.0.2.1", Name: name,
			Key: participant.Public(), ID: NewNonce(), Issued: now.Unix(), Expires: now.Add(life).Unix()}
	}
	ticket := func(life time.Duration, name string) *Signed { return seal("ticket", body(life, name)) }
	later := seal("ticket", struct {
		TicketBody
		Admin bool `json:"admin"`
	}{body(parameter.TicketLifetime, ""), true})
	pass := func(life time.Duration) *Signed {
		return seal("pass", PassBody{Authority: key.Public(), Key: participant.Public(), Kind: AdmitPlay, Term: FirstTerm,
			Issued: now.Unix(), Expires: now.Add(life).Unix()})
	}
	if _, err := VerifyTicket(ticket(parameter.TicketLifetime, ""), now, key.Public()); err != nil {
		t.Fatalf("a ticket sealed as the router seals one: %v", err)
	}
	if _, err := VerifyPass(pass(parameter.PassLifetime), terms, now); err != nil {
		t.Fatalf("a pass sealed as an authority seals one: %v", err)
	}
	for why, err := range map[string]error{
		"a ticket past its bound":        second(VerifyTicket(ticket(parameter.TicketLifetime, strings.Repeat("n", signed.MaxBody)), now, key.Public())),
		"a ticket with no life":          second(VerifyTicket(ticket(0, ""), now, key.Public())),
		"a ticket of two minutes":        second(VerifyTicket(ticket(2*parameter.TicketLifetime, ""), now, key.Public())),
		"a ticket with a field unknown":  second(VerifyTicket(later, now, key.Public())),
		"a pass with no life":            second(VerifyPass(pass(0), terms, now)),
		"a pass past the longest issued": second(VerifyPass(pass(parameter.PassLifetime+time.Second), terms, now)),
	} {
		if err == nil {
			t.Errorf("%s verifies", why)
		}
	}
}

// TestAPassOfNoTermOrPastItsBoundIsRefusedUnread: a pass naming no term, or one past
// signed.MaxBody, is refused before the key of its term is looked up, and neither
// peeks as a pass, though its authority signed it.
func TestAPassOfNoTermOrPastItsBoundIsRefusedUnread(t *testing.T) {
	authority, participant := NewKey(), NewKey()
	now := time.Unix(1_800_000_000, 0)
	seal := func(body PassBody) *Signed {
		body.Authority, body.Key, body.Kind = authority.Public(), participant.Public(), AdmitPlay
		body.Issued, body.Expires = now.Unix(), now.Add(time.Hour).Unix()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return &Signed{Body: raw, Sig: ed25519.Sign(authority.private, signable("pass", raw))}
	}
	for why, shown := range map[string]*Signed{
		"naming no term": seal(PassBody{}),
		"past its bound": seal(PassBody{Term: FirstTerm, Name: strings.Repeat("n", signed.MaxBody)}),
	} {
		looked := false
		_, err := VerifyPass(shown, func(AuthorityTerm) []byte { looked = true; return authority.Public() }, now)
		if _, peeks := PeekPass(shown); err == nil || looked || peeks {
			t.Errorf("a pass %s: refused %v, its term looked up %v, peeks as a pass %v", why, err, looked, peeks)
		}
	}
}

// TestASignedStatementKeepsItsBytes: what vif signs is its wire, so a proof, a pass
// and a ticket made on fixed keys and a fixed clock are byte for byte what they
// were before lixenwraith/auth held the form, and a pass a device keeps still opens.
func TestASignedStatementKeepsItsBytes(t *testing.T) {
	fixed := func(first byte) Key {
		seed := make([]byte, ed25519.SeedSize)
		for i := range seed {
			seed[i] = first + byte(i)
		}
		return Key{private: ed25519.NewKeyFromSeed(seed)}
	}
	authority, holder := fixed(0), fixed(0x80)
	now := time.Unix(1_800_000_000, 0)
	pass, err := SignPass(authority, PassBody{Session: "0123456789abcdef", Authority: authority.Public(), Key: holder.Public(),
		Kind: AdmitPlay, Account: "acct:1", Name: "ada", Term: FirstTerm}, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := sign("ticket", authority, TicketBody{Session: "0123456789abcdef", Kind: AdmitPlay, Subject: "addr:192.0.2.1",
		Key: holder.Public(), ID: "AAAAAAAAAAAAAAAAAAAAAA", Issued: now.Unix(), Expires: now.Add(time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	for what, got := range map[string][2]string{
		"what a proof covers": {hex.EncodeToString(signable("proof", []byte("n"), nil, []byte{9, 9})), "7669662070726f6f6600016e00020909"},
		"a proof": {hex.EncodeToString(holder.SignProof("bm9uY2Utbm9uY2Utbm9uY2U", nil)),
			"319aafccd1bfcc7530d3ddc8d3d832a15ca846eeb919188ac5f935bd60469975aaf91fca7bb0a2b8fc8e3320c2ac204eac0d4565f4f1c6edf288c1cb75151b08"},
		"a pass's body": {string(pass.Body), `{"session":"0123456789abcdef","authority":"A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg=",` +
			`"key":"zRSzf5VulTGU/3+3Oz2B3MVh1hp1OAlLfD4aZD7l86o=","kind":"play","account":"acct:1","name":"ada","term":1,"iat":1800000000,"exp":1800003600}`},
		"a pass's signature": {hex.EncodeToString(pass.Sig),
			"778aba66d3621fc21c30beb9e764780d26f686e41ddec2d4a53c8ff14186e0fba183f310d9f48caf78f7103c39978151a13eed91f0fa379e61466908c4bef301"},
		"a ticket's signature": {hex.EncodeToString(ticket.Sig),
			"19de3ac35888197ceabab02b7909bfe77b86f13b8f75334cc9685089fcb8b229b04ee8824d25f5fc56f26b1b581ab7683e28c4c9294559fafd4bcb15b5610d0f"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s is now %s, was %s", what, got[0], got[1])
		}
	}
}

// TestAnAdmissionFrameFitsItsBound: a dialer's answer carrying every key it may
// prove, a pass and a ticket at their largest, and a door's question or refusal,
// encode under MaxAuthFrame; a refusal crosses as its kind.
func TestAnAdmissionFrameFitsItsBound(t *testing.T) {
	authority, participant := NewKey(), NewKey()
	now := time.Now()
	long := strings.Repeat("n", MaxSessionName)
	pass, err := SignPass(authority, PassBody{Session: long, Authority: authority.Public(), Key: participant.Public(),
		Kind: AdmitWatch, Account: strings.Repeat("a", maxSubject), Name: strings.Repeat("ß", 64), Term: 1 << 40}, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := SignTicket(authority, TicketBody{Session: long, Door: "0011223344556677", Kind: AdmitPublish, Subject: strings.Repeat("s", maxSubject),
		Name: strings.Repeat("ß", 64), Key: participant.Public()}, now)
	if err != nil {
		t.Fatal(err)
	}
	nonce := NewNonce()
	proofs := make([]Proof, parameter.PlacesKept)
	for i := range proofs {
		proofs[i] = NewKey().Prove(nonce, ChannelBinding([]byte{1}))
	}
	req, _ := json.Marshal(AuthRequest{Keys: proofs, Pass: pass, Ticket: ticket, SignIn: strings.Repeat("t", 64),
		Scram: json.RawMessage(`{"full_nonce":"` + strings.Repeat("n", 512) + `"}`)})
	var refused AuthResponse
	refused.Refuse(&Refusal{Code: RefusalSignIn, Reason: "this door admits a pass, a ticket or a passphrase"})
	ans, _ := json.Marshal(refused)
	question, _ := json.Marshal(AuthResponse{Methods: []string{MethodKey, MethodPass, MethodTicket, MethodScram}, Nonce: NewNonce(),
		Scram: json.RawMessage(`{"salt":"` + strings.Repeat("s", 88) + `"}`)})
	for name, frame := range map[string][]byte{"an answer": req, "a refusal": ans, "a question": question} {
		if len(frame) > MaxAuthFrame {
			t.Errorf("%s is %d bytes, past %d", name, len(frame), MaxAuthFrame)
		}
	}
	var back AuthResponse
	if err := json.Unmarshal(ans, &back); err != nil || !errors.Is(back.Refused(), &Refusal{Code: RefusalSignIn}) {
		t.Errorf("a refusal crosses as %v", back.Refused())
	}
	if RetryOf(&Refusal{Code: RefusalCredential}) != RetryNever || RetryOf(&Refusal{Code: RefusalDropped}) != RetryNever ||
		RetryOf(&Refusal{Code: RefusalSignIn}) != RetryLater {
		t.Error("a refused credential or a dropped participant is retried")
	}
	var kind AdmissionKind
	if err := kind.UnmarshalText([]byte("owner")); err == nil || AdmissionKind(0).Valid() || AdmissionKind(9).String() != "kind(9)" {
		t.Error("an unknown kind reads as one")
	}
}

// FuzzASignedTokenIsOpenedWholeOrRefused: whatever bytes stand where a pass or a
// ticket does, verifying them under a key either yields the body that was signed or
// a refusal, never a panic, and a token that was signed still verifies.
func FuzzASignedTokenIsOpenedWholeOrRefused(f *testing.F) {
	seed := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	key := Key{private: ed25519.NewKeyFromSeed(seed)}
	now := time.Unix(1_800_000_000, 0)
	pass, _ := SignPass(key, PassBody{Session: "0123456789abcdef", Authority: key.Public(), Key: key.Public(), Kind: AdmitPlay, Term: FirstTerm}, now, time.Hour)
	ticket, _ := SignTicket(key, TicketBody{Session: "0123456789abcdef", Kind: AdmitPlay, Subject: "addr:192.0.2.1", Key: key.Public()}, now)
	for _, s := range []*Signed{pass, ticket} {
		doc, _ := json.Marshal(s)
		f.Add(doc)
		doc, _ = json.Marshal(AuthRequest{Pass: s, Ticket: s})
		f.Add(doc)
	}
	f.Add([]byte(`{"body":{"term":1},"sig":""}`))
	f.Add([]byte(`{"body":"not an object","sig":"AAAA"}`))
	f.Add([]byte(`{"body":{"term":-1}}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, doc []byte) {
		var s Signed
		if json.Unmarshal(doc, &s) != nil {
			var req AuthRequest
			if json.Unmarshal(doc, &req) != nil || req.Pass == nil {
				return
			}
			s = *req.Pass
		}
		terms := func(AuthorityTerm) []byte { return key.Public() }
		if body, err := VerifyPass(&s, terms, now); err == nil && !bytes.Equal(body.Key, key.Public()) {
			t.Fatalf("a pass verified for another key: %+v", body)
		}
		if body, err := VerifyTicket(&s, now, key.Public()); err == nil && body.Subject != "addr:192.0.2.1" {
			t.Fatalf("a ticket verified for another subject: %+v", body)
		}
	})
}

// second is the error of a verification whose body a refusal test does not read.
func second[T any](_ T, err error) error { return err }

// TestADialProvesEveryKeyItNamesOrNone: the keys a dial proves over the door's nonce
// come back in its order as the roster carries them; one it cannot prove, none, or
// more than it may keep refuses the dial as a bad credential.
func TestADialProvesEveryKeyItNamesOrNone(t *testing.T) {
	a, b := NewKey(), NewKey()
	nonce := NewNonce()
	proofs := []Proof{a.Prove(nonce, nil), b.Prove(nonce, nil)}
	keys, err := VerifyProofs(proofs, nonce, nil)
	if err != nil || len(keys) != 2 || keys[0] != a.ID() || keys[1] != b.ID() || DecodeKey(keys[0]) == nil {
		t.Fatalf("proved %v, %v", keys, err)
	}
	if !bytes.Equal(DecodeKey(keys[0]), a.Public()) || DecodeKey("not a key") != nil || EncodeKey([]byte{1}) != "" {
		t.Fatal("a key does not read back from its roster form")
	}
	forged := []Proof{proofs[0], {Key: b.Public(), Sig: proofs[0].Sig}}
	for name, bad := range map[string][]Proof{
		"a forged proof": forged,
		"another nonce":  []Proof{a.Prove(NewNonce(), nil)},
		"another door":   []Proof{a.Prove(nonce, ChannelBinding([]byte("another leaf")))},
		"no key":         nil,
		"too many":       slices.Repeat(proofs[:1], parameter.PlacesKept+1),
	} {
		if _, err := VerifyProofs(bad, nonce, nil); !errors.Is(err, &Refusal{Code: RefusalCredential}) {
			t.Errorf("%s verifies: %v", name, err)
		}
	}
}

// TestASuccessionMessageIsItsAuthorsAlone: a report, a handoff record and a chain each
// verify under the key of the participant they name as author, as encoded and decoded,
// and under no other key, altered, unsigned, or signed as another kind of message.
func TestASuccessionMessageIsItsAuthorsAlone(t *testing.T) {
	signedAs(t, "report", AuthorityReport{Term: FirstTerm, From: 3, Host: 1, Via: 2},
		func(r AuthorityReport) (AuthorityReport, error) {
			body, _ := EncodeAuthorityReport(r)
			return DecodeAuthorityReport(body)
		},
		func(r *AuthorityReport) { r.Host = 2 }, func(r *AuthorityReport) *[]byte { return &r.Sig })
	signedAs(t, "handoff", HandoffRecord{Term: FirstTerm + 1, Authority: 2, Predecessor: 1, Roster: []RosterEntry{{ID: 2, Slot: 1}}, Anchor: testOffer().Anchor},
		func(r HandoffRecord) (HandoffRecord, error) {
			body, _ := EncodeHandoff(r)
			return DecodeHandoff(body)
		},
		func(r *HandoffRecord) { r.Authority = 3 }, func(r *HandoffRecord) *[]byte { return &r.Sig })
	signedAs(t, "peers", PeerListRecord{Term: FirstTerm, Authority: 1, Chain: SuccessionChain{{ID: 2, Addr: "10.0.0.2:7777"}}},
		func(r PeerListRecord) (PeerListRecord, error) {
			body, _ := EncodePeerList(r)
			return DecodePeerList(body)
		},
		func(r *PeerListRecord) { r.Chain = nil }, func(r *PeerListRecord) *[]byte { return &r.Sig })
}

// TestARecordThatDoesNotEncodeIsNobodys: a handoff record whose anchor is no JSON goes
// unsigned, and a signature over nothing in its place is its author's no more.
func TestARecordThatDoesNotEncodeIsNobodys(t *testing.T) {
	author := NewKey()
	rec := HandoffRecord{Term: FirstTerm + 1, Authority: 2, Predecessor: 1, Anchor: json.RawMessage(`{"seed":`)}
	if signed := rec.Sign(author); signed.Sig != nil {
		t.Errorf("a record that does not encode was signed: %x", signed.Sig)
	}
	if rec.Sig = ed25519.Sign(author.private, signable("handoff", nil)); rec.Verify(author.ID()) {
		t.Error("a record that does not encode verifies")
	}
}

// signedAs holds one kind of succession message to its author's signature in its domain.
func signedAs[T interface {
	Sign(Key) T
	Verify(string) bool
}](t *testing.T, domain string, m T, wire func(T) (T, error), alter func(*T), sig func(*T) *[]byte) {
	t.Helper()
	author, other := NewKey(), NewKey()
	back, err := wire(m.Sign(author))
	if err != nil || !back.Verify(author.ID()) {
		t.Fatalf("a signed %s does not verify after the wire: %v", domain, err)
	}
	if back.Verify(other.ID()) || back.Verify("") || m.Verify(author.ID()) {
		t.Errorf("another's or an unsigned %s verifies", domain)
	}
	if alter(&back); back.Verify(author.ID()) {
		t.Errorf("an altered %s verifies", domain)
	}
	plain, _ := json.Marshal(m)
	for _, as := range []string{"report", "handoff", "peers"} {
		*sig(&m) = ed25519.Sign(author.private, signable(as, plain))
		if got := m.Verify(author.ID()); got != (as == domain) {
			t.Errorf("a %s signed as a %s verifies %t", domain, as, got)
		}
	}
}

// TestASessionIsNamedByTheFirstKeyATermHolds: a session a run opened after holding
// another's term carries no key for the terms before its own, and is named by the
// first one a term holds, as one opened at the first term is; one with none has no name.
func TestASessionIsNamedByTheFirstKeyATermHolds(t *testing.T) {
	first, second := NewKey().ID(), NewKey().ID()
	for _, c := range []struct {
		keys []string
		want string
	}{{[]string{first, second}, first}, {[]string{"", "", second}, second}, {[]string{"", ""}, ""}, {nil, ""}} {
		if got := SessionKey(c.keys); got != c.want {
			t.Errorf("a session carrying %q is named %q, want %q", c.keys, got, c.want)
		}
	}
}

// TestADialShowsThePassForTheDoorsAuthority: among the passes a dial holds, the one
// shown names the door's first authority key, is within its window and is over a key
// the dial proves; the rest, and a door naming no authority, show none.
func TestADialShowsThePassForTheDoorsAuthority(t *testing.T) {
	authority, participant, stranger := NewKey(), NewKey(), NewKey()
	now := time.Unix(1_800_000_000, 0)
	sign := func(auth, key Key, at time.Time) *Signed {
		s, err := SignPass(auth, PassBody{Authority: auth.Public(), Key: key.Public(), Kind: AdmitPlay, Term: FirstTerm}, at, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	good, stale := sign(authority, participant, now), sign(authority, participant, now.Add(-2*time.Hour))
	foreign, unproved := sign(NewKey(), participant, now), sign(authority, stranger, now)
	keys := []Key{participant}
	if got := ChoosePass([]*Signed{stale, foreign, unproved, good}, authority.ID(), keys, now); got != good {
		t.Fatal("the dial did not show the one pass good for this door")
	}
	if ChoosePass([]*Signed{stale, foreign, unproved}, authority.ID(), keys, now) != nil || ChoosePass([]*Signed{good}, "", keys, now) != nil {
		t.Fatal("a pass was shown that the door would refuse, or to a door naming no authority")
	}
	terms := []string{authority.ID(), "", stranger.ID()}
	if !bytes.Equal(TermKey(terms, FirstTerm), authority.Public()) || TermKey(terms, FirstTerm+1) != nil ||
		!bytes.Equal(TermKey(terms, FirstTerm+2), stranger.Public()) || TermKey(terms, FirstTerm+3) != nil || TermKey(terms, 0) != nil {
		t.Fatal("TermKey reads the wrong term")
	}
	for _, past := range []AuthorityTerm{math.MaxInt64, math.MaxInt64 + 1, math.MaxInt64 + 2, math.MaxUint64} {
		if TermKey(terms, past) != nil {
			t.Fatalf("term %d, past every key the session carries, read one", past)
		}
	}
}

// TestAHandoffRecordsListsAreASessions: a record that names term keys names one for
// every term up to its own, its author's last, keeps out no more than a session holds,
// and lists a chain a session can (SuccessionChain.Valid); one naming no key is a
// fixture's, taken as it is.
func TestAHandoffRecordsListsAreASessions(t *testing.T) {
	first, author := NewKey(), NewKey()
	roster := []RosterEntry{{ID: 1, Slot: 0, Key: first.ID()}, {ID: 2, Slot: 1, Key: author.ID()}, {ID: 3, Slot: 2}}
	chain := SuccessionChain{{ID: 2, Addr: "10.0.0.2:7777"}, {ID: 3, Addr: "10.0.0.3:7777"}}
	rec := HandoffRecord{Term: FirstTerm + 1, Authority: 2, Predecessor: 1, Roster: roster, Chain: chain}
	for name, tt := range map[string]struct {
		keys    []string
		keepOut int
		chain   SuccessionChain
		ok      bool
	}{
		"none":                {nil, 0, chain, true},
		"one a term":          {[]string{first.ID(), author.ID()}, parameter.KeepOutKept, chain, true},
		"a term short":        {[]string{author.ID()}, 0, chain, false},
		"not the author's":    {[]string{first.ID(), first.ID()}, 0, chain, false},
		"too many kept out":   {[]string{first.ID(), author.ID()}, parameter.KeepOutKept + 1, chain, false},
		"a participant twice": {nil, 0, append(chain[:2:2], chain[1]), false},
	} {
		r := rec
		r.TermKeys, r.Chain = tt.keys, tt.chain
		r.KeepOut = make([]string, tt.keepOut)
		if err := r.Validate(roster, chain, FirstTerm); (err == nil) != tt.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestAnOffersListsAreASessions: an offer and a preview that name term keys name one
// for every term up to theirs, keep out no more than a session holds and list a chain a
// session can, as a handoff record does; one naming no key is a fixture's, taken while its
// term counts no more terms than a list could name.
func TestAnOffersListsAreASessions(t *testing.T) {
	first, second := NewKey().ID(), NewKey().ID()
	listed := ChainEntry{ID: 2, Addr: "10.0.0.2:7777"}
	for name, tt := range map[string]struct {
		term    AuthorityTerm
		keys    []string
		keepOut int
		chain   SuccessionChain
		ok      bool
	}{
		"none":                        {FirstTerm + 1, nil, 0, nil, true},
		"one a term":                  {FirstTerm + 1, []string{first, second}, parameter.KeepOutKept, SuccessionChain{listed}, true},
		"none for an earlier term":    {FirstTerm + 1, []string{"", second}, 0, nil, true},
		"a term short":                {FirstTerm + 1, []string{second}, 0, nil, false},
		"a term over":                 {FirstTerm, []string{first, second}, 0, nil, false},
		"one of a term past counting": {math.MaxUint64, []string{first}, 0, nil, false},
		"none, for the most terms":    {maxTermUnkeyed, nil, 0, nil, true},
		"none, for one term more":     {maxTermUnkeyed + 1, nil, 0, nil, false},
		"none, for a term past all":   {math.MaxUint64, nil, 0, nil, false},
		"too many kept out":           {FirstTerm, []string{first}, parameter.KeepOutKept + 1, nil, false},
		"a participant twice":         {FirstTerm, nil, 0, SuccessionChain{listed, listed}, false},
	} {
		offer := testOffer()
		offer.Term, offer.TermKeys, offer.KeepOut, offer.Chain = tt.term, tt.keys, make([]string, tt.keepOut), tt.chain
		preview := offer
		preview.Assigned = 0
		if err := offer.Validate(); (err == nil) != tt.ok {
			t.Errorf("an offer naming %s: %v", name, err)
		}
		if err := preview.ValidatePreview(); (err == nil) != tt.ok {
			t.Errorf("a preview naming %s: %v", name, err)
		}
	}
}
