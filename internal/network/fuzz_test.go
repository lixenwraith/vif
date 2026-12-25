package network

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"testing"
	"time"

	link "github.com/lixenwraith/vif/pkg/network"

	"github.com/lixenwraith/vif/internal/parameter"
)

// scripted is a dialer whose bytes are fixed in advance, and keeps what the
// handshake writes back. Reading past its bytes ends the stream, as a dialer that
// stops sending ends at its deadline.
type scripted struct {
	in  *bytes.Reader
	out bytes.Buffer
}

var scriptedAddr = &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 7777}

func (c *scripted) Read(p []byte) (int, error)       { return c.in.Read(p) }
func (c *scripted) Write(p []byte) (int, error)      { return c.out.Write(p) }
func (c *scripted) Close() error                     { return nil }
func (c *scripted) LocalAddr() net.Addr              { return scriptedAddr }
func (c *scripted) RemoteAddr() net.Addr             { return scriptedAddr }
func (c *scripted) SetDeadline(time.Time) error      { return nil }
func (c *scripted) SetReadDeadline(time.Time) error  { return nil }
func (c *scripted) SetWriteDeadline(time.Time) error { return nil }

// frames is msgs as a dialer writes them, each a type and its JSON or raw body.
func frames(msgs ...any) []byte {
	var b bytes.Buffer
	for i := 0; i < len(msgs); i += 2 {
		body, ok := msgs[i+1].([]byte)
		if !ok {
			body, _ = json.Marshal(msgs[i+1])
		}
		_ = link.NewMessage(msgs[i].(link.MessageType), body).Encode(&b)
	}
	return b.Bytes()
}

// fixedKey is the n'th of the keys a fuzz target signs its seeds with: each process
// that fuzzes makes the target anew, and has to make the same one.
func fixedKey(n byte) Key {
	return Key{private: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{n}, ed25519.SeedSize))}
}

// FuzzAJoinHandshakeHoldsOnlyTheIdentityItAdmits: whatever a dialer sends, it is
// asked first to prove its keys or told why it is not, nothing is assigned it before
// it asks for its seat or on a pass its door refuses, and the identity Assign gave it
// is either admitted and reported once, or released once.
func FuzzAJoinHandshakeHoldsOnlyTheIdentityItAdmits(f *testing.F) {
	const name, digest, nonce = "0123456789abcdef", "sha256:2604b13fd259", "a-fixed-challenge"
	ours := sampleIdentity()
	other := ours
	other.Protocol++
	elsewhere := ours
	elsewhere.Seed++
	reply := sessionReply{Identity: ours, Width: 120, Height: 40}
	refusal := sessionReply{}
	refusal.Refuse(errors.New("join mismatch"))
	authority, stranger, player, second := fixedKey(1), fixedKey(2), fixedKey(3), fixedKey(4)
	now := time.Unix(1_800_000_000, 0) // the door's clock, on which a seed's pass stays good
	checkPass := func(shown *Signed, keys []string) (*PassBody, error) {
		body, err := VerifyPass(shown, func(AuthorityTerm) []byte { return authority.Public() }, now)
		if err == nil && !slices.Contains(keys, EncodeKey(body.Key)) {
			err = errors.New("the pass shown names a key the dial did not prove")
		}
		if err != nil {
			return nil, &Refusal{Code: RefusalCredential, Reason: err.Error()}
		}
		return &body, nil
	}
	// opened is a dialer that names no session; proven answers the door's fixed
	// challenge with keys; prepared proves one, then sends msgs while it prepares;
	// answered seats at once, then sends msgs.
	opened := func(msgs ...any) []byte { return frames(append([]any{MsgSessionRoute, []byte{}}, msgs...)...) }
	proven := func(keys ...Key) AuthRequest {
		var a AuthRequest
		for _, k := range keys {
			a.Keys = append(a.Keys, k.Prove(nonce, exchangeBinding("", nil)))
		}
		return a
	}
	prepared := func(msgs ...any) []byte { return opened(append([]any{MsgAuthRequest, proven(player)}, msgs...)...) }
	answered := func(msgs ...any) []byte { return prepared(append([]any{MsgJoinSeat, []byte{}}, msgs...)...) }
	add := func(script []byte, named, budget, room, reports bool) {
		f.Add(script, named, budget, room, reports, true)
	}
	whole := answered(MsgJoinReply, reply)
	add(whole, false, true, true, true)
	add(frames(MsgSessionRoute, []byte(name), MsgAuthRequest, proven(player), MsgJoinSeat, []byte{}, MsgJoinReply, reply), true, true, true, true)
	add(frames(MsgSessionRoute, []byte(name), MsgAuthRequest, proven(player), MsgJoinReply, reply), true, true, true, true)
	add(frames(MsgSessionRoute, []byte("another"), MsgAuthRequest, proven(player), MsgJoinReply, reply), true, true, true, true)
	add(frames(MsgSessionRoute, bytes.Repeat([]byte{'n'}, MaxSessionName+1)), true, true, true, true)
	add(opened(MsgAuthRequest, proven(player, second), MsgJoinSeat, []byte{}, MsgJoinReply, reply), false, true, true, true)
	add(opened(MsgAuthRequest, proven(slices.Repeat([]Key{player}, parameter.PlacesKept+1)...), MsgJoinReply, reply), false, true, true, true)
	add(opened(MsgAuthRequest, AuthRequest{Keys: []Proof{{Key: []byte("not a key"), Sig: []byte("nor a signature")}}}, MsgJoinReply, reply), false, true, true, true)
	add(opened(MsgAuthRequest, AuthRequest{}, MsgJoinReply, reply), false, true, true, true)
	add(opened(MsgAuthRequest, []byte("not an answer"), MsgJoinReply, reply), false, true, true, true)
	add(opened(MsgJoinReply, reply), false, true, true, true)
	add(answered(MsgScenarioRequest, []byte(digest), MsgJoinReply, reply), false, true, true, true)
	add(answered(MsgScenarioRequest, []byte(digest), MsgScenarioRequest, []byte(digest)), false, true, true, true)
	add(answered(MsgScenarioRequest, []byte("sha256:0"), MsgJoinReply, reply), false, true, true, true)
	add(answered(MsgJoinReply, sessionReply{Identity: other}), false, true, true, true)
	add(answered(MsgJoinReply, sessionReply{Identity: elsewhere}), false, true, true, true)
	add(answered(MsgJoinReply, sessionReply{Identity: ours, Holder: 1, Listen: "192.0.2.2:7777"}), false, true, true, true)
	add(answered(MsgJoinReply, refusal), false, true, true, true)
	add(answered(MsgJoinReply, reply, MsgJoinReply, reply), false, true, true, true)
	add(prepared(MsgJoinPrepared, []byte{}, MsgJoinSeat, []byte{}, MsgJoinReply, reply), false, true, true, true)
	add(prepared(MsgScenarioRequest, []byte(digest), MsgJoinPrepared, []byte{}, MsgJoinSeat, []byte{}, MsgJoinReply, reply), false, true, true, true)
	add(prepared(MsgScenarioRequest, []byte(digest), MsgJoinSeat, []byte{}, MsgScenarioRequest, []byte(digest)), false, true, true, true)
	add(prepared(MsgJoinPrepared, []byte{}, MsgScenarioRequest, []byte(digest)), false, true, true, true)
	add(prepared(MsgJoinPrepared, []byte{}, MsgJoinPrepared, []byte{}), false, true, true, true)
	add(prepared(MsgJoinPrepared, []byte{}), false, true, true, true)
	add(prepared(MsgJoinReply, refusal), false, true, true, true)
	add(prepared(MsgJoinReply, reply), false, true, true, true)
	add(prepared(MsgJoinPrepared, []byte{}, MsgJoinSeat, []byte{}, MsgJoinReply, reply), false, true, false, true)
	add(answered(MsgJoinReply, []byte(`{"code":200,"error":"x"`)), false, true, true, true)
	add(answered(MsgEvent, []byte("not a reply")), false, true, true, true)
	add(whole[:len(whole)-1], false, true, true, true)
	add(answered()[:3], false, true, true, true)
	add([]byte{}, false, true, true, true)
	add(whole, false, false, true, true)
	add(whole, false, true, false, true)
	add(whole, false, true, true, false)
	// passed seats at once showing a pass for key that signer made out as its own.
	passed := func(signer, key Key, edit func(*Signed)) []byte {
		pass, err := SignPass(signer, PassBody{Authority: signer.Public(), Key: key.Public(), Kind: AdmitPlay, Term: FirstTerm}, now, time.Hour)
		if err != nil {
			f.Fatal(err)
		}
		if edit != nil {
			edit(pass)
		}
		ans := proven(player)
		ans.Pass = pass
		return opened(MsgAuthRequest, ans, MsgJoinSeat, []byte{}, MsgJoinReply, reply)
	}
	good := passed(authority, player, nil)
	add(good, false, true, true, true)
	add(passed(authority, second, nil), false, true, true, true) // over a key not proved
	add(passed(stranger, player, nil), false, true, true, true)  // another authority's
	add(passed(authority, player, func(p *Signed) { p.Sig[0] ^= 1 }), false, true, true, true)
	f.Add(good, false, true, true, true, false) // at a door that takes none
	f.Fuzz(func(t *testing.T, script []byte, named, budget, room, reports, passes bool) {
		// What the script answers its door with, and whether the pass it shows is refused.
		var ans AuthRequest
		in := bytes.NewReader(script)
		if _, err := ReadSessionRoute(in); err == nil {
			if msg, err := link.DecodeWithin(in, MaxAuthFrame); err == nil && msg.Type == MsgAuthRequest {
				_ = json.Unmarshal(msg.Payload, &ans)
			}
		}
		refused := false
		if ans.Pass != nil {
			_, err := checkPass(ans.Pass, Admission{Proofs: ans.Keys}.Keys())
			refused = err != nil || !passes
		}

		offer := testOffer()
		offer.Identity = ours
		var assigned, released, reported []link.PeerID
		previewed := false
		c := Coordinator{
			Preview: func(Admission) (SessionOffer, error) {
				previewed = true
				preview := offer
				preview.Assigned = 0
				return preview, nil
			},
			Assign: func(a Admission) (SessionOffer, error) {
				if !previewed {
					t.Fatal("assigned before the preview")
				}
				if refused || (a.Pass != nil) != (ans.Pass != nil) {
					t.Fatalf("assigned with a pass shown %t, refused %t, taken %t", ans.Pass != nil, refused, a.Pass != nil)
				}
				if !room {
					return SessionOffer{}, &Refusal{Code: RefusalFull, Reason: "session is full"}
				}
				assigned = append(assigned, offer.Assigned)
				return offer, nil
			},
			Release: func(id link.PeerID) { released = append(released, id) },
			Report: func(id link.PeerID, _ JoinerReport) error {
				if reported = append(reported, id); !reports {
					return errors.New("participant left during admission")
				}
				return nil
			},
			Admit: func(net.Addr) error {
				if !budget {
					return &Refusal{Code: RefusalBudget, Reason: "this address has joined too often"}
				}
				return nil
			},
			Scenario: func(d string) ([]byte, error) {
				if d != digest {
					return nil, errors.New("this session plays another scenario")
				}
				return []byte("a deflated scenario"), nil
			},
		}
		if named {
			c.Name = name
		}
		if passes {
			c.Authority, c.Pass = authority.ID, checkPass
		}
		c.Nonce = func() (string, error) { return nonce, nil }
		conn := &scripted{in: bytes.NewReader(script)}
		id, err := HostAcceptor(c, time.Second)(conn)

		first, derr := link.Decode(bytes.NewReader(conn.out.Bytes()))
		var answer sessionReply
		switch {
		case derr != nil:
			t.Fatalf("the dialer was not answered: %v", derr)
		case first.Type == MsgJoinReply && (json.Unmarshal(first.Payload, &answer) != nil || answer.Refused() == nil):
			t.Fatalf("the dialer was refused with no reason: %q", first.Payload)
		case first.Type != MsgJoinReply && first.Type != MsgAuthResponse:
			t.Fatalf("the dialer was answered with message %#x", first.Type)
		}
		switch {
		case len(assigned) > 1:
			t.Fatalf("one handshake was assigned %v", assigned)
		case err == nil && (len(assigned) != 1 || id != assigned[0] || released != nil || !slices.Equal(reported, assigned)):
			t.Fatalf("admitted %d: assigned %v, released %v, reported %v", id, assigned, released, reported)
		case err != nil && (id != 0 || !slices.Equal(released, assigned)):
			t.Fatalf("refused as %d (%v): assigned %v, released %v", id, err, assigned, released)
		}
	})
}

// FuzzADialHoldsOnlyTheSeatItChecked: whatever a door sends a dial, the dial ends with an
// error or holds a seat of the session it was previewed, under none or a key it proved,
// and past the start gate the same seat, its capture whole. The door is shown no key kept
// for a session it does not name and never the passphrase; a dial given one for its
// session, which no script proves it holds, joins on that session's pass alone.
func FuzzADialHoldsOnlyTheSeatItChecked(f *testing.F) {
	const phrase = "a phrase of this session's"
	authority, fresh, kept, stranger := fixedKey(1), fixedKey(3), fixedKey(4), fixedKey(5)
	question := AuthResponse{Methods: []string{MethodKey, MethodPass}, Nonce: "a-fixed-challenge", Authority: authority.ID()}
	pass, err := SignPass(authority, PassBody{Authority: authority.Public(), Key: kept.Public(), Kind: AdmitPlay, Term: FirstTerm}, time.Now(), 0)
	if err != nil {
		f.Fatal(err)
	}
	preview, world := testOffer(), []byte("a capture of the world")
	preview.Identity, preview.Assigned = sampleIdentity(), 0
	// offered is the preview's offer of participant 2's place under key, as edit has it.
	offered := func(key string, edit func(*SessionOffer)) SessionOffer {
		o := preview
		o.Assigned, o.Roster = 2, []RosterEntry{{ID: 1, Slot: 0}, {ID: 2, Slot: 1, Key: key}}
		if edit != nil {
			edit(&o)
		}
		return o
	}
	// gate is msgs as a host writes them once the dial replied, and body a transfer's.
	gate := func(msgs ...any) []byte {
		conn := &scripted{in: bytes.NewReader(nil)}
		stream := link.OpenStream(conn, &DefaultConfig().Config)
		for i := 0; i < len(msgs); i += 2 {
			b, ok := msgs[i+1].([]byte)
			if !ok {
				b, _ = json.Marshal(msgs[i+1])
			}
			_ = link.NewMessage(msgs[i].(link.MessageType), b).Encode(stream)
		}
		_ = stream.Flush()
		return conn.out.Bytes()
	}
	transfer := func(tick uint64, body []byte) []byte {
		chunks, err := link.EncodeSnapshotChunks(0, tick, body)
		if err != nil || len(chunks) != 1 {
			f.Fatal(err)
		}
		return chunks[0]
	}
	refusal := sessionReply{}
	refusal.Refuse(&Refusal{Code: RefusalFull, Reason: "session is full"})
	carrying := func(o *SessionOffer) { o.SnapshotTick, o.SnapshotBytes = 9, len(world) }
	started := gate(MsgStart, offered(fresh.ID(), carrying), MsgStateSnapshot, transfer(9, world))
	seated := func(o SessionOffer, after ...byte) []byte {
		return append(frames(MsgAuthResponse, question, MsgJoinPreview, preview, MsgJoinOffer, o), after...)
	}
	whole := seated(offered(fresh.ID(), nil), started...)
	add := func(script []byte) { f.Add(script, false, uint8(0)) }
	add(whole)
	f.Add(append(frames(MsgAuthResponse, question, MsgJoinPreview, preview, MsgScenarioBody, transfer(0, []byte("a scenario")),
		MsgJoinOffer, offered("", nil)), started...), true, uint8(0))
	for showing := range uint8(3) { // no passphrase, a run's own doors', one given for this join
		f.Add(whole, false, showing)
		f.Add(frames(MsgAuthResponse, AuthResponse{Methods: []string{MethodScram}, Nonce: "a"}, MsgAuthResponse, AuthResponse{Scram: rawJSON(struct{}{})}), false, showing)
		f.Add(frames(MsgAuthResponse, AuthResponse{Methods: []string{MethodScram}, Nonce: "a"}, MsgJoinPreview, preview, MsgJoinOffer, offered("", nil)), false, showing)
		f.Add(frames(MsgAuthResponse, AuthResponse{Methods: []string{MethodScram, MethodPass}, Nonce: "a", Authority: authority.ID()},
			MsgJoinPreview, preview, MsgJoinOffer, offered(kept.ID(), nil)), false, showing)
		f.Add(frames(MsgJoinPreview, preview, MsgJoinOffer, offered("", nil)), false, showing)
	}
	add(seated(offered(kept.ID(), nil), started...))
	add(seated(offered(stranger.ID(), nil), started...))
	add(seated(offered("", func(o *SessionOffer) { o.Host, o.Assigned = 2, 1 })))
	add(seated(offered("", func(o *SessionOffer) { o.Term = 0 })))
	add(seated(offered("", nil), gate(MsgStart, offered("", func(o *SessionOffer) { o.Assigned = 3; o.Roster = append(o.Roster, RosterEntry{ID: 3, Slot: 2}) }))...))
	add(seated(offered("", nil), gate(MsgStart, offered("", carrying), MsgStateSnapshot, transfer(9, world[1:]))...))
	add(seated(offered("", nil), gate(MsgStart, offered("", carrying), MsgStateSnapshot, transfer(8, world))...))
	add(seated(offered("", nil), gate(MsgJoinReply, refusal)...))
	add(frames(MsgAuthResponse, question, MsgJoinReply, refusal))
	add(frames(MsgAuthResponse, question, MsgJoinPreview, offered("", nil)))
	add(frames(MsgAuthResponse, question, MsgJoinPreview, preview, MsgJoinReply, refusal))
	add(frames(MsgAuthResponse, AuthResponse{Methods: []string{MethodKey}, Nonce: "a", Authority: stranger.ID()}, MsgJoinPreview, preview, MsgJoinOffer, offered(kept.ID(), nil)))
	add(frames(MsgAuthResponse, refusal))
	add(frames(MsgJoinReply, refusal))
	add(whole[:len(whole)-1])
	add([]byte{})
	f.Fuzz(func(t *testing.T, script []byte, asks bool, showing uint8) {
		cfg := DebugConfig(link.RolePeer, "")
		cfg.Keys, cfg.Identity = []Key{fresh}, sampleIdentity()
		cfg.Kept = func(_, session string) ([]Key, []*Signed) {
			if session != authority.ID() {
				return nil, nil
			}
			return []Key{kept}, []*Signed{pass}
		}
		if showing %= 3; showing != 0 {
			cfg.Passphrase, cfg.PassphraseForJoin = phrase, showing == 2
		}
		conn := &scripted{in: bytes.NewReader(script)}
		cfg.Dial = func() (net.Conn, error) { return conn, nil }
		proved := map[string]bool{"": true}
		defer func() {
			if bytes.Contains(conn.out.Bytes(), []byte(phrase)) {
				t.Fatal("the door was sent the passphrase")
			}
			if proved[kept.ID()] && !bytes.Contains(script, []byte(authority.ID())) {
				t.Fatal("a door that names no session was proved a key kept for one")
			}
		}()
		pending, shown, err := PreviewSession("holder:0", cfg)
		out := bytes.NewReader(conn.out.Bytes())
		_, _ = link.Decode(out) // the route
		var answer AuthRequest
		if m, derr := link.Decode(out); derr == nil && m.Type == MsgAuthRequest && json.Unmarshal(m.Payload, &answer) == nil {
			for _, p := range answer.Keys {
				proved[EncodeKey(p.Key)] = true
			}
		}
		if err != nil {
			return
		}
		defer pending.Close()
		var ask AuthResponse
		if m, derr := link.Decode(bytes.NewReader(script)); derr == nil {
			_ = json.Unmarshal(m.Payload, &ask)
		}
		if shown.Host == 0 || shown.Assigned != 0 || showing == 2 && (answer.Pass == nil || !slices.Contains(ask.Methods, MethodScram)) {
			t.Fatalf("a dial of kind %d was previewed %+v by a door asking %v", showing, shown, ask.Methods)
		}
		if asks {
			_, _ = pending.RequestScenario("digest")
		}
		holds := func(o SessionOffer) {
			if e, ok := o.Entry(o.Assigned); o.Validate() != nil || !ok || e.ID == o.Host || o.Host != shown.Host {
				t.Fatalf("previewed participant %d's session, a dial holds %+v", shown.Host, o)
			}
		}
		seat, err := pending.Seat()
		if err != nil {
			return
		}
		holds(seat)
		if e, _ := seat.Entry(seat.Assigned); !proved[e.Key] {
			t.Fatalf("a dial that proved %d keys is seated under %q", len(proved)-1, e.Key)
		}
		if pending.Complete(nil, JoinerReport{Identity: sampleIdentity()}) != nil {
			return
		}
		final, err := pending.WaitStart()
		if err != nil {
			return
		}
		if holds(final); final.Assigned != seat.Assigned {
			t.Fatalf("seated as participant %d, a dial started as %d", seat.Assigned, final.Assigned)
		}
		if tick, body, err := pending.ReceiveSnapshot(); err == nil && (tick != final.SnapshotTick || len(body) != final.SnapshotBytes) {
			t.Fatalf("a gate naming %d bytes at tick %d handed over %d at %d", final.SnapshotBytes, final.SnapshotTick, len(body), tick)
		}
	})
}

// FuzzAPeerLinkOpensOnlyForAnAdmittedParticipant: whatever a dialer sends, a link
// opens only for a participant the gate admits that proved its key over the nonce
// the gate chose, which no script written in advance can. One that said who it is is
// answered with a welcome, and one that went on with a verdict that refuses it; no
// ack carries the acceptor's own proof, which only a dialer that proved itself reads.
func FuzzAPeerLinkOpensOnlyForAnAdmittedParticipant(f *testing.F) {
	ours := sampleIdentity()
	other := ours
	other.Simulation = "deadbeef"
	keys := testPeerKeys(2, 3, 4)
	bind := peerBind{Proof: peerProof(keys.keys[3], peerDials, peerExchange{hello: "n", welcome: "a-guessed-nonce", dialer: 3, acceptor: 2})}
	f.Add(frames(MsgConnect, peerHello{From: 3, Identity: ours, Nonce: "n"}))
	f.Add(frames(MsgConnect, peerHello{From: 3, Identity: ours, Nonce: "n"}, MsgConnect, bind))
	f.Add(frames(MsgConnect, peerHello{From: 9, Identity: ours}))
	f.Add(frames(MsgConnect, peerHello{From: 2, Identity: ours}))
	f.Add(frames(MsgConnect, peerHello{Identity: ours}))
	f.Add(frames(MsgConnect, peerHello{From: 3, Identity: other}))
	f.Add(frames(MsgConnect, peerHello{From: 3, Identity: ours}, MsgConnect, peerHello{From: 4, Identity: ours}))
	f.Add(frames(MsgConnect, peerHello{From: 3, Identity: ours}, MsgConnect, []byte(`{"proof":"AAAA"}`)))
	f.Add(frames(MsgConnect, []byte(`{"from":3,`)))
	f.Add(frames(MsgJoinReply, peerHello{From: 3, Identity: ours}))
	f.Add([]byte{byte(MsgConnect), 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, script []byte) {
		admitted := []link.PeerID{3, 4}
		gate := PeerGate{Local: func() link.PeerID { return 2 }, Identity: ours, Keys: keys, Admit: func(from link.PeerID) error {
			if !slices.Contains(admitted, from) {
				return errors.New("peer link: participant is not in this session")
			}
			return nil
		}, Opened: func(from link.PeerID) error {
			t.Fatalf("a script is recorded as participant %d's link", from)
			return nil
		}}
		conn := &scripted{in: bytes.NewReader(script)}
		id, err := PeerAcceptor(gate, time.Second)(conn)
		if err == nil || id != 0 {
			t.Fatalf("a script opened a link as %d", id)
		}
		out := bytes.NewReader(conn.out.Bytes())
		for acks := 0; out.Len() > 0; acks++ {
			ack, derr := link.Decode(out)
			var welcome peerWelcome
			var verdict peerVerdict
			if derr != nil || ack.Type != MsgAck || json.Unmarshal(ack.Payload, &welcome) != nil || json.Unmarshal(ack.Payload, &verdict) != nil || acks > 1 {
				t.Fatalf("answered with %q", conn.out.Bytes())
			}
			if acks == 0 && welcome.From != gate.Local() || acks == 1 && verdict.Refused() == nil || verdict.Proof != nil {
				t.Fatalf("ack %d answers as %d, refusing %v, with the proof %x", acks, welcome.From, verdict.Refused(), verdict.Proof)
			}
		}
	})
}

// FuzzAWatchHeadGivesAViewerNoPlace: whatever bytes a feed carries as a starting
// point, a viewer reads the world and lists that were written beside an offer with
// nothing in it that takes, keeps or comes back to a place, or says where anyone
// listens; or it refuses them, never a panic.
func FuzzAWatchHeadGivesAViewerNoPlace(f *testing.F) {
	offer := testOffer()
	offer.Assigned = 0
	head := WatchHead{Offer: offer, World: []byte("world"), Epochs: [][]byte{{1}, {2, 3}}, States: [][]byte{{4}}}
	whole, _ := head.Encode()
	head.Offer.Relay, head.Offer.Chain = 2, SuccessionChain{{ID: 2, Addr: "192.0.2.1:7777"}}
	head.Offer.TermKeys, head.Offer.KeepOut, head.Offer.Pass = []string{"term"}, []string{"out"}, &Signed{}
	head.Offer.Door, head.Offer.Roster[1].Key, head.Offer.Roster[1].Account = &DoorVerifier{}, "key", "account"
	placed, _ := head.Encode()
	f.Add(whole)
	f.Add(placed)
	for what, edit := range map[string]func(*WatchHead){
		"more frames than a session schedules": func(h *WatchHead) { h.Epochs = make([][]byte, parameter.NetworkScheduledMax+1) },
		"an offer longer than a frame": func(h *WatchHead) {
			h.Offer.Roster = slices.Repeat(h.Offer.Roster, link.MaxPayloadSize/len(`{"id":1,"slot":0}`))
		},
	} {
		past := head
		edit(&past)
		b, _ := past.Encode()
		if _, err := DecodeWatchHead(b); err == nil {
			f.Fatalf("a head with %s was read", what)
		}
		f.Add(b)
	}
	f.Add(whole[:len(whole)-1])
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		h, err := DecodeWatchHead(b)
		if err != nil {
			return
		}
		if max(len(h.Epochs), len(h.States)) > parameter.NetworkScheduledMax {
			t.Fatalf("a viewer was handed %d epochs and %d states", len(h.Epochs), len(h.States))
		}
		o := h.Offer
		if o.Assigned != 0 || o.Relay != 0 || o.Chain != nil || o.TermKeys != nil || o.KeepOut != nil || o.Pass != nil || o.Door != nil {
			t.Fatalf("a viewer was handed a place's keeping: %+v", o)
		}
		for _, e := range o.Roster {
			if e.Key != "" || e.Account != "" {
				t.Fatalf("a viewer was told who %d is: %+v", e.ID, e)
			}
		}
		again, err := h.Encode()
		if err != nil {
			t.Fatal(err)
		}
		back, err := DecodeWatchHead(again)
		if err != nil || !bytes.Equal(back.World, h.World) || !slices.EqualFunc(back.Epochs, h.Epochs, bytes.Equal) ||
			!slices.EqualFunc(back.States, h.States, bytes.Equal) {
			t.Fatalf("a head read whole does not read back: %v", err)
		}
	})
}
