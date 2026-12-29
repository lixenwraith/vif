package network

import (
	"crypto/ed25519"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"time"

	link "github.com/lixenwraith/vif/pkg/network"

	"github.com/lixenwraith/vif/internal/parameter"
)

// ChainEntry is one participant, where it listens for peer links and joins, and
// its door: where it admits people who cannot reach the host, as the world reaches
// it. One with a door and no address is a leaf that relays, never a candidate.
type ChainEntry struct {
	ID   link.PeerID `json:"id"`
	Addr string      `json:"addr"`
	Door string      `json:"door,omitempty"`
}

// SuccessionChain is the ordered candidate list every participant holds, in join order, one
// back in its place at its end. Its holder publishes it whole under a count
// (PeerListRecord), and a walk goes down the last published, whoever brought it: that, and
// the roster's word of who is here, is what has two survivors list the same candidates.
type SuccessionChain []ChainEntry

// Lookup returns the address published for one participant.
func (c SuccessionChain) Lookup(id link.PeerID) (string, bool) {
	i := slices.IndexFunc(c, func(e ChainEntry) bool { return e.ID == id })
	if i < 0 || c[i].Addr == "" {
		return "", false
	}
	return c[i].Addr, true
}

// Append adds or updates one participant, keeping its position when it already
// has one so the order stays a prefix of what peers hold.
func (c SuccessionChain) Append(id link.PeerID, addr string) SuccessionChain {
	if id == 0 || addr == "" {
		return c
	}
	out := slices.Clone(c)
	if i := slices.IndexFunc(out, func(e ChainEntry) bool { return e.ID == id }); i >= 0 {
		out[i].Addr = addr
		return out
	}
	return append(out, ChainEntry{ID: id, Addr: addr})
}

// Door returns the door published for one participant.
func (c SuccessionChain) Door(id link.PeerID) (string, bool) {
	i := slices.IndexFunc(c, func(e ChainEntry) bool { return e.ID == id })
	if i < 0 || c[i].Door == "" {
		return "", false
	}
	return c[i].Door, true
}

// Doors lists every door the chain names, in chain order.
func (c SuccessionChain) Doors() []string {
	var out []string
	for _, e := range c {
		if e.Door != "" {
			out = append(out, e.Door)
		}
	}
	return out
}

// WithDoor records one participant's door, on its entry or on a new one with no
// address, which lists it without making it a candidate.
func (c SuccessionChain) WithDoor(id link.PeerID, door string) SuccessionChain {
	if id == 0 || door == "" {
		return c
	}
	out := slices.Clone(c)
	if i := slices.IndexFunc(out, func(e ChainEntry) bool { return e.ID == id }); i >= 0 {
		out[i].Door = door
		return out
	}
	return append(out, ChainEntry{ID: id, Door: door})
}

// Without drops a departed participant, whose identity returns to the pool.
func (c SuccessionChain) Without(id link.PeerID) SuccessionChain {
	return slices.DeleteFunc(slices.Clone(c), func(e ChainEntry) bool { return e.ID == id })
}

// Valid reports a chain a session can hold: no more participants than it has identities,
// each named once and reached at an address, a door or both.
func (c SuccessionChain) Valid() bool {
	if len(c) > parameter.MaxPlayers+1 {
		return false
	}
	for i, e := range c {
		twice := slices.ContainsFunc(c[:i], func(o ChainEntry) bool { return o.ID == e.ID })
		_, door := ChainDoor(e.Door)
		if e.ID == 0 || twice || e.Addr+e.Door == "" || e.Addr != "" && !ChainAddr(e.Addr) || e.Door != "" && !door {
			return false
		}
	}
	return true
}

// ChainDoor reads a door a chain names, an address or a link: everyone is sent it, dials
// it and is shown it, so it is a line at most, names a host and is no site, and a tcp
// one's port is a number a dial takes.
func ChainDoor(text string) (link.Endpoint, bool) {
	e, err := link.ParseEndpoint(text)
	_, port, _ := net.SplitHostPort(e.Addr)
	n, none := strconv.ParseUint(port, 10, 16)
	return e, err == nil && len(text) <= link.PlainLineMax && e.Scheme != link.SchemeSite && !e.Hostless() &&
		(e.Scheme != link.SchemeTCP || none == nil && n != 0)
}

// ChainAddr reports an address a chain names a participant at, held to what a door is: a
// tcp host:port with nothing else to it.
func ChainAddr(text string) bool {
	e, ok := ChainDoor(text)
	return ok && e.Scheme == link.SchemeTCP && e.Addr == text
}

// PeerListRecord is the MsgPeerList body: the chain as the holder of Term publishes it.
// Count is raised by that holder at each it publishes under the term: a receiver takes
// one of the term it holds alone, and of a higher count than the last it took.
type PeerListRecord struct {
	Term      AuthorityTerm   `json:"term"`
	Authority link.PeerID     `json:"authority"`
	Count     uint64          `json:"count"`
	Chain     SuccessionChain `json:"chain"`

	// Sig is Authority's signature over the rest (Sign), so a forwarded list is still
	// its holder's; a receiver checks it against the authority key of Term.
	Sig []byte `json:"sig,omitempty"`
}

// Sign makes r its holder's, under key.
func (r PeerListRecord) Sign(key Key) PeerListRecord {
	r.Sig = nil
	if key.Valid() {
		r.Sig = ed25519.Sign(key.private, r.signable())
	}
	return r
}

// Verify reports that r's signature is Authority's, whose key for Term is given.
func (r PeerListRecord) Verify(key string) bool {
	pub := DecodeKey(key)
	sig := r.Sig
	r.Sig = nil
	return pub != nil && ed25519.Verify(ed25519.PublicKey(pub), r.signable(), sig)
}

func (r PeerListRecord) signable() []byte {
	body, _ := json.Marshal(r) // plain data cannot fail to encode
	return signable("peers", body)
}

func EncodePeerList(r PeerListRecord) ([]byte, error) { return json.Marshal(r) }

func DecodePeerList(b []byte) (PeerListRecord, error) {
	var r PeerListRecord
	err := json.Unmarshal(b, &r)
	return r, err
}

// PeerKeys is what a peer link's two ends sign and verify with: this participant's
// own key, and the roster's key for any participant. A gate bound later answers
// nothing until it is.
type PeerKeys interface {
	LocalKey() Key
	KeyOf(id link.PeerID) string
}

// peerHello is the MsgConnect body. Two participants already hold identities the
// coordinator assigned, so a peer link admits rather than joins: nothing is
// allocated, offered or captured. Nonce is the dialer's, which both proofs cover.
type peerHello struct {
	From     link.PeerID  `json:"from"`
	Identity PeerIdentity `json:"identity"`
	Nonce    string       `json:"nonce,omitempty"`
}

// peerWelcome is the MsgAck answer: who answered, its build and its nonce, which
// both proofs cover too; or a refusal. The acceptor proves nothing yet, since the
// dialer has not.
type peerWelcome struct {
	From link.PeerID `json:"from"`
	refusalField
	Identity PeerIdentity `json:"identity"`
	Nonce    string       `json:"nonce,omitempty"`
}

// peerBind is the dialer's second MsgConnect, its proof, and peerVerdict the MsgAck
// that answers it: the acceptor's own proof, or a refusal.
type peerBind struct {
	Proof []byte `json:"proof"`
}

type peerVerdict struct {
	refusalField
	Proof []byte `json:"proof,omitempty"`
}

// maxPeerFrame bounds a peer link's frames: an identity, a nonce and a signature.
const maxPeerFrame = 2048

// The roles a peer link's two proofs are signed in, each a domain of its own, so
// what one end signed never stands for the other's.
const (
	peerDials   = "peer dial"
	peerAnswers = "peer answer"
)

// peerExchange is what both proofs of one peer link cover, in one order for both: the
// nonce each end chose, who dialed and who answered, so a proof read off one link
// opens no other and names no other pair. It names no session, which is the roster the
// keys are read from.
type peerExchange struct {
	hello, welcome   string
	dialer, acceptor link.PeerID
}

func (x peerExchange) message(role string) []byte {
	return signable(role, []byte(x.hello), []byte(x.welcome),
		binary.AppendUvarint(nil, uint64(x.dialer)), binary.AppendUvarint(nil, uint64(x.acceptor)))
}

// peerProof is a participant's signature over x in its role; verifyPeerProof checks
// one against the roster's key for its signer, and holds none good over an exchange
// either end chose no nonce for.
func peerProof(k Key, role string, x peerExchange) []byte {
	return ed25519.Sign(k.private, x.message(role))
}

func verifyPeerProof(key string, proof []byte, role string, x peerExchange) bool {
	pub := DecodeKey(key)
	return pub != nil && x.hello != "" && x.welcome != "" && ed25519.Verify(ed25519.PublicKey(pub), x.message(role), proof)
}

// PeerGate decides whether a peer link may open here, and allocates nothing. Local
// names this participant as each link opens: a joiner's listener is bound before its
// seat names it. Keys verifies the dialer's bind and signs the verdict.
type PeerGate struct {
	Local    func() link.PeerID
	Identity PeerIdentity
	Keys     PeerKeys

	// Charge spends the dialing address's budget before anything is asked of the dial.
	// Admit checks the participant its hello names, which is a claim yet; Opened records
	// the link once that participant's key is proved, or refuses it for what changed
	// since the hello. A nil hook refuses nothing.
	Charge func(net.Addr) error
	Admit  func(from link.PeerID) error
	Opened func(from link.PeerID) error
}

// ErrPeerUnproven refuses a peer link whose far end could not prove the key the
// roster holds for the participant it named; it crosses the wire as its kind.
var ErrPeerUnproven = &Refusal{Code: RefusalCredential, Reason: "the far end did not prove its participant key"}

// PeerAcceptor returns the accept handshake for links from participants rather
// than joiners, which a guest's port runs beside HostAcceptor's. Only the build half
// of the identity is said and verified: the session half is settled by the roster the
// gate admits against, and the signatures by the keys it carries.
func PeerAcceptor(g PeerGate, timeout time.Duration) func(net.Conn) (link.PeerID, error) {
	return func(conn net.Conn) (link.PeerID, error) {
		if timeout > 0 {
			_ = conn.SetDeadline(time.Now().Add(timeout))
			defer conn.SetDeadline(time.Time{})
		}
		msg, err := link.DecodeWithin(conn, maxPeerFrame)
		if err != nil {
			return 0, err
		}
		if g.Charge != nil {
			if err := g.Charge(conn.RemoteAddr()); err != nil {
				refusePeer(conn, err)
				return 0, &DialError{conn.RemoteAddr(), err}
			}
		}
		if msg.Type != MsgConnect {
			return 0, fmt.Errorf("peer link: got message %#x, want connect", msg.Type)
		}
		var hello peerHello
		if err := json.Unmarshal(msg.Payload, &hello); err != nil {
			return 0, fmt.Errorf("peer link hello: %w", err)
		}
		local := g.Local()
		reply := peerWelcome{From: local, Identity: g.Identity.buildHalf(), Nonce: NewNonce()}
		var refused error
		if g.Identity.Protocol != 0 {
			if refused = g.Identity.VerifyBuild(hello.Identity); refused != nil {
				// Told in the dialer's terms: to it, its build is the one here.
				reply.Refuse(hello.Identity.VerifyBuild(g.Identity))
			}
		}
		if refused == nil && g.Admit != nil {
			if refused = g.Admit(hello.From); refused != nil {
				reply.Refuse(refused)
			}
		}
		if err := writePeer(conn, MsgAck, reply); err != nil {
			return 0, err
		}
		if refused != nil {
			return 0, refused
		}
		msg, err = link.DecodeWithin(conn, maxPeerFrame)
		if err != nil {
			return 0, err
		}
		var bind peerBind
		if msg.Type != MsgConnect || json.Unmarshal(msg.Payload, &bind) != nil {
			return 0, fmt.Errorf("peer link: got message %#x, want the dialer's proof", msg.Type)
		}
		// Nothing to sign with refuses every link, as a gate bound to no run does.
		var localKey Key
		keyOf := func(link.PeerID) string { return "" }
		if g.Keys != nil {
			localKey, keyOf = g.Keys.LocalKey(), g.Keys.KeyOf
		}
		x := peerExchange{hello: hello.Nonce, welcome: reply.Nonce, dialer: hello.From, acceptor: local}
		if !localKey.Valid() || !verifyPeerProof(keyOf(hello.From), bind.Proof, peerDials, x) {
			refusePeer(conn, ErrPeerUnproven)
			return 0, ErrPeerUnproven
		}
		if g.Opened != nil {
			if err := g.Opened(hello.From); err != nil {
				refusePeer(conn, err)
				return 0, err
			}
		}
		if err := writePeer(conn, MsgAck, peerVerdict{Proof: peerProof(localKey, peerAnswers, x)}); err != nil {
			return 0, err
		}
		return hello.From, nil
	}
}

// PeerDialer returns the dial side of the peer-link handshake, which a port runs on
// each stream DialPeer opens (Config.ConnectPeer): it names this participant and its
// build, which the acceptor compares, proves its key to the participant dialed and to no
// other that answers, and takes the link once that end proved the roster's key for
// itself. A dialer with no keys opens nothing.
func PeerDialer(identity PeerIdentity, keys PeerKeys, timeout time.Duration) func(conn net.Conn, local, peer link.PeerID) error {
	return func(conn net.Conn, local, peer link.PeerID) error {
		if keys == nil {
			return errors.New("peer link: this participant holds no keys to dial with")
		}
		if timeout > 0 {
			_ = conn.SetDeadline(time.Now().Add(timeout))
			defer conn.SetDeadline(time.Time{})
		}
		hello := peerHello{From: local, Identity: identity.buildHalf(), Nonce: NewNonce()}
		if err := writePeer(conn, MsgConnect, hello); err != nil {
			return err
		}
		msg, err := link.DecodeWithin(conn, maxPeerFrame)
		if err != nil {
			return err
		}
		if msg.Type != MsgAck {
			return fmt.Errorf("peer link: got message %#x, want ack", msg.Type)
		}
		var welcome peerWelcome
		if err := json.Unmarshal(msg.Payload, &welcome); err != nil {
			return fmt.Errorf("peer link ack: %w", err)
		}
		if err := welcome.Refused(); err != nil {
			return err
		}
		if welcome.From != peer {
			return fmt.Errorf("peer link: participant %d answered a dial of participant %d", welcome.From, peer)
		}
		k := keys.LocalKey()
		if !k.Valid() {
			return errors.New("peer link: this participant holds no key yet")
		}
		x := peerExchange{hello: hello.Nonce, welcome: welcome.Nonce, dialer: local, acceptor: peer}
		if err := writePeer(conn, MsgConnect, peerBind{Proof: peerProof(k, peerDials, x)}); err != nil {
			return err
		}
		if msg, err = link.DecodeWithin(conn, maxPeerFrame); err != nil {
			return err
		}
		var verdict peerVerdict
		if msg.Type != MsgAck || json.Unmarshal(msg.Payload, &verdict) != nil {
			return fmt.Errorf("peer link: got message %#x, want the acceptor's verdict", msg.Type)
		}
		if err := verdict.Refused(); err != nil {
			return err
		}
		if !verifyPeerProof(keys.KeyOf(peer), verdict.Proof, peerAnswers, x) {
			return ErrPeerUnproven
		}
		return nil
	}
}

// refusePeer answers a peer link's dialer with why it is turned away, in either ack's
// place. A failure to write it is not worth reporting: the connection is being closed.
func refusePeer(conn net.Conn, cause error) {
	var verdict peerVerdict
	verdict.Refuse(cause)
	_ = writePeer(conn, MsgAck, verdict)
}

func writePeer(conn net.Conn, kind link.MessageType, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return link.NewMessage(kind, raw).Encode(conn)
}
