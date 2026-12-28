package network

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/auth/signed"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// Admission is what a door asks of a dial after the route frame and the address
// budget: proof of a participant key, and with it a session pass, an admission
// ticket or a passphrase exchange. The frames, the tokens and the proofs are defined
// here; doc/auth-session-design.md §3 is the design.

// MaxAuthFrame bounds a dial's answer and each step past the question: the keys a run
// proves at their most (PlacesKept), a pass and a ticket of a few hundred bytes each, a
// SCRAM step under a kilobyte. The question, in whose place a preview may come, is a frame's.
const MaxAuthFrame = 8192

// AdmissionKind is what an admission is for. A pass and a ticket each carry one.
type AdmissionKind uint8

const (
	AdmitPlay    AdmissionKind = iota + 1 // a cursor in the session
	AdmitWatch                            // a cursorless entry that receives and never acts
	AdmitCreate                           // a fleet session made at the site
	AdmitPublish                          // a door published through the router
)

var admissionKinds = [...]string{AdmitPlay: "play", AdmitWatch: "watch", AdmitCreate: "create", AdmitPublish: "publish"}

// Valid reports a kind this build names.
func (k AdmissionKind) Valid() bool { return int(k) < len(admissionKinds) && admissionKinds[k] != "" }

func (k AdmissionKind) String() string {
	if k.Valid() {
		return admissionKinds[k]
	}
	return fmt.Sprintf("kind(%d)", uint8(k))
}

func (k AdmissionKind) MarshalText() ([]byte, error) {
	if !k.Valid() {
		return nil, fmt.Errorf("admission kind %d has no name", uint8(k))
	}
	return []byte(admissionKinds[k]), nil
}

func (k *AdmissionKind) UnmarshalText(text []byte) error {
	for i, name := range admissionKinds {
		if name != "" && name == string(text) {
			*k = AdmissionKind(i)
			return nil
		}
	}
	return fmt.Errorf("%q is no admission kind", text)
}

// The methods a door names in its question, and a dialer answers with. A door
// names every method it takes; a dialer picks the first it can.
const (
	MethodKey    = "key"    // a new key and its proof: an open door
	MethodPass   = "pass"   // a session pass over a key the door admitted before
	MethodTicket = "ticket" // an admission ticket the site's router signed
	MethodScram  = "scram"  // the passphrase exchange
)

// AuthResponse is the MsgAuthResponse body: the door's question, the nonce every proof of
// this dial signs and the methods it takes; the session's first authority key, so the
// dialer shows the pass it holds for this session and no other, whatever name the route
// gave it; Leaves, the digests of the certificates its dials are shown, MaxLeaves at most,
// one of which each binds to where it was shown it (bindTo); then a SCRAM step or a refusal.
type AuthResponse struct {
	Methods   []string        `json:"methods,omitempty"`
	Nonce     string          `json:"nonce,omitempty"`
	Authority string          `json:"authority,omitempty"`
	Leaves    [][]byte        `json:"leaves,omitempty"`
	Scram     json.RawMessage `json:"scram,omitempty"`
	refusalField
}

// AuthRequest is the MsgAuthRequest body: the dialer's answer. Keys are the keys it proves
// over the door's nonce, its own first, then the places it may come back to. Pass is the
// one it holds for the session the question named (ChoosePass); it or Ticket admits a key,
// neither at an open door. SignIn the router reads and strips; Bound says how Keys and
// Scram's exchange are bound, and Leaf to which of the leaves the question named.
type AuthRequest struct {
	Keys   []Proof         `json:"keys,omitempty"`
	Pass   *Signed         `json:"pass,omitempty"`
	Ticket *Signed         `json:"ticket,omitempty"`
	SignIn string          `json:"sign_in,omitempty"`
	Scram  json.RawMessage `json:"scram,omitempty"`
	Bound  string          `json:"bound,omitempty"`
	Leaf   []byte          `json:"leaf,omitempty"`
}

// MaxLeaves is how many certificates a dial may have been shown one of: an edge's two
// routes may each serve an ECDSA and an RSA one, and through a renewal the next of each.
const MaxLeaves = 8

// validLeaves reports leaves a route may name: MaxLeaves digests at most.
func validLeaves(leaves [][]byte) bool {
	return len(leaves) <= MaxLeaves && !slices.ContainsFunc(leaves, func(l []byte) bool { return len(l) != sha256.Size })
}

// RelayQuestion is a door's question as a router between sends it on where the door sees
// no TLS of the dial's: each field as the door wrote it, with the leaves the router's own
// route shows the dial, which the ticket it adds then says to the door (TicketBody.Leaves).
func RelayQuestion(payload []byte, leaves [][]byte) ([]byte, error) {
	return relayed(payload, "leaves", leaves, func(name string) bool { return strings.EqualFold(name, "leaves") })
}

// RelayAnswer is a dial's answer as a router between sends it on: each field as the
// dial wrote it, one this build does not know among them, but the sign-in, kept back,
// and the ticket where the router adds its own.
func RelayAnswer(payload []byte, ticket *Signed) ([]byte, error) {
	drop := func(name string) bool {
		return strings.EqualFold(name, "sign_in") || ticket != nil && strings.EqualFold(name, "ticket")
	}
	if ticket == nil {
		return relayed(payload, "", nil, drop)
	}
	return relayed(payload, "ticket", ticket, drop)
}

// relayed is a frame's object with the fields drop names left out and one of the router's
// own set, none for an empty name; every other goes on byte for byte.
func relayed(payload []byte, name string, value any, drop func(name string) bool) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	// Folded as the far decoder folds a name, so no spelling of a dropped one slips by.
	maps.DeleteFunc(fields, func(name string, _ json.RawMessage) bool { return drop(name) })
	if name != "" {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		fields[name] = raw
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // a value goes on byte for byte
	if err := enc.Encode(fields); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte{'\n'}), nil
}

// How a dial bound its proofs and its passphrase exchange (AuthRequest.Bound), a claim
// both cover as SCRAM's channel-binding flag is covered (exchangeBinding): to the leaf
// it was shown where the door's question names one, to none though shown one where it
// names none, or, shown none, as on a plain stream or a page, unsaid.
const (
	BoundLeaf     = "leaf"
	BoundDeclined = "declined"
)

// Proof is one key a dial proves: the public half and its signature over the door's
// nonce and the channel it was made on (SignProof).
type Proof struct {
	Key []byte `json:"key"`
	Sig []byte `json:"sig"`
}

// Prove is k's proof for one dial.
func (k Key) Prove(nonce string, binding []byte) Proof {
	return Proof{Key: k.Public(), Sig: k.SignProof(nonce, binding)}
}

// VerifyProofs checks every proof a dial named against the door's nonce and the binding
// the dial claimed (DoorBinding) and returns the keys they prove, in the dial's order
// and as the roster carries them: none, too many, a malformed one or one whose
// signature fails refuses the dial whole.
func VerifyProofs(proofs []Proof, nonce string, binding []byte) ([]string, error) {
	if len(proofs) == 0 || len(proofs) > parameter.PlacesKept {
		return nil, &Refusal{Code: RefusalCredential, Reason: fmt.Sprintf("a dial proves 1 to %d keys, not %d", parameter.PlacesKept, len(proofs))}
	}
	keys := make([]string, len(proofs))
	for i, p := range proofs {
		if !VerifyProof(p.Key, p.Sig, nonce, binding) {
			return nil, &Refusal{Code: RefusalCredential, Reason: "the dial could not prove a key it named"}
		}
		keys[i] = EncodeKey(p.Key)
	}
	return keys, nil
}

// EncodeKey is a public key as the roster and a cursor carry it, 44 characters of
// base64, the form the JSON of a []byte takes; DecodeKey reads one back, nil for a
// string of another form. A roster compares keys as strings.
func EncodeKey(pub []byte) string {
	if !ValidPublicKey(pub) {
		return ""
	}
	return base64.StdEncoding.EncodeToString(pub)
}

func DecodeKey(s string) []byte {
	pub, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || !ValidPublicKey(pub) {
		return nil
	}
	return pub
}

// NewNonce is the challenge a door writes into its question: random bytes no two
// dials share, so a proof read off one link is good on no other.
func NewNonce() string {
	b := make([]byte, parameter.AuthNonceBytes)
	_, _ = rand.Read(b) // crypto/rand.Read does not fail
	return base64.RawURLEncoding.EncodeToString(b)
}

// Key is an Ed25519 key pair: a participant's for its place, whose public half the
// roster carries; an authority's, which signs its session's passes; a router's,
// which signs its tickets. A keeper stores the private half beside the pass it holds.
type Key struct {
	private ed25519.PrivateKey
}

// NewKey makes a key pair.
func NewKey() Key {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err) // crypto/rand.Reader does not fail
	}
	return Key{private: private}
}

// Public is the half a roster entry, a pass and a verifier hold.
func (k Key) Public() []byte {
	if !k.Valid() {
		return nil
	}
	return []byte(k.private.Public().(ed25519.PublicKey))
}

// Valid reports a key that can sign.
func (k Key) Valid() bool { return len(k.private) == ed25519.PrivateKeySize }

// ID is the public half as the roster carries it (EncodeKey), "" for an empty key.
func (k Key) ID() string { return EncodeKey(k.Public()) }

// Seed is the key as a file keeps it, the 32-byte seed in base64, what MarshalJSON
// writes; ParseKeySeed reads one back. An empty key has none.
func (k Key) Seed() string {
	if !k.Valid() {
		return ""
	}
	return base64.StdEncoding.EncodeToString(k.private.Seed())
}

// ParseKeySeed is the key a file holds (Seed), its surrounding space ignored.
func ParseKeySeed(text string) (Key, error) {
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil || len(seed) != ed25519.SeedSize {
		return Key{}, errors.New("a key file holds a 32-byte seed in base64")
	}
	return Key{private: ed25519.NewKeyFromSeed(seed)}, nil
}

// MarshalJSON keeps the 32-byte seed, what a keeper stores; the public half is
// derived from it when read back.
func (k Key) MarshalJSON() ([]byte, error) {
	if !k.Valid() {
		return nil, errors.New("an empty key marshals nothing")
	}
	return json.Marshal(k.private.Seed())
}

func (k *Key) UnmarshalJSON(data []byte) error {
	var seed []byte
	if err := json.Unmarshal(data, &seed); err != nil {
		return err
	}
	if len(seed) != ed25519.SeedSize {
		return fmt.Errorf("a key is %d bytes, not %d", ed25519.SeedSize, len(seed))
	}
	k.private = ed25519.NewKeyFromSeed(seed)
	return nil
}

// ValidPublicKey reports a byte string of a public key's length.
func ValidPublicKey(key []byte) bool { return len(key) == ed25519.PublicKeySize }

// SignProof is a dialer's proof for one dial: the key's signature over the door's nonce
// and what binds the dial to its channel (exchangeBinding), so one read off a stream, or,
// where the door binds, carried on by who ends its TLS, is good on no other. The
// session's name is not signed, since a front door rewrites it on the way to the door.
func (k Key) SignProof(nonce string, binding []byte) []byte {
	return ed25519.Sign(k.private, signable("proof", []byte(nonce), binding))
}

// VerifyProof checks proof as key's signature over the same message a dialer signs.
func VerifyProof(key, proof []byte, nonce string, binding []byte) bool {
	return ValidPublicKey(key) && ed25519.Verify(ed25519.PublicKey(key), signable("proof", []byte(nonce), binding), proof)
}

// dialCost bounds the KDF a dial runs at the cost its peer names, a door or a site:
// no lower than the profile and, auth's ceiling, no higher than twice it.
func dialCost(time, memory uint32) []auth.ScramClientOption {
	return []auth.ScramClientOption{auth.WithMinArgonCost(time, memory)}
}

// doorUser is the SCRAM name a passphrase door's one credential is under: the
// exchange needs a name, and a door's names the door, not a person.
const doorUser = "door"

// PassphraseDoor is what a host with a passphrase serves at every door of its own:
// one credential derived from it once (auth.NewCredential, Argon2id at the door's
// cost) and the server that runs the exchange. A door without one for a gated
// session, a relay's, admits a pass alone (Coordinator.Gated).
type PassphraseDoor struct {
	server *auth.ScramServer
	cred   *auth.Credential
}

// DoorVerifier is a passphrase door's credential without the phrase: the salt, the
// cost and the two keys the host derived, which every participant proved, so the
// offer carries it and a relay's or a successor's door serves the exchange from it.
type DoorVerifier struct {
	Salt      []byte `json:"salt"`
	Time      uint32 `json:"time"`
	Memory    uint32 `json:"memory"`
	Threads   uint8  `json:"threads"`
	StoredKey []byte `json:"stored_key"`
	ServerKey []byte `json:"server_key"`
}

// NewPassphraseDoor derives the door's credential, the KDF once, and starts its
// server, which Close stops. The KDF's memory is returned to the system at once
// rather than left to the next collection, so a door costs no lasting footprint.
func NewPassphraseDoor(phrase string) (*PassphraseDoor, error) {
	if err := CheckPassphrase(phrase); err != nil {
		return nil, err
	}
	cred, err := auth.NewCredential(doorUser, phrase, auth.WithMemory(parameter.DoorArgonMemory),
		auth.WithTime(parameter.DoorArgonTime), auth.WithThreads(parameter.DoorArgonThreads))
	debug.FreeOSMemory()
	if err != nil {
		return nil, err
	}
	return openDoor(cred)
}

// OpenDoor serves the exchange from a verifier the offer carried: no KDF, since
// the host ran it, and no phrase, which a relay never learns from it.
func OpenDoor(v *DoorVerifier) (*PassphraseDoor, error) {
	if v == nil {
		return nil, errors.New("no door verifier")
	}
	cred := &auth.Credential{Username: doorUser, Salt: v.Salt, ArgonTime: v.Time, ArgonMemory: v.Memory,
		ArgonThreads: v.Threads, StoredKey: v.StoredKey, ServerKey: v.ServerKey}
	if err := cred.Validate(); err != nil {
		return nil, err
	}
	return openDoor(cred)
}

func openDoor(cred *auth.Credential) (*PassphraseDoor, error) {
	server := auth.NewScramServer()
	if err := server.AddCredential(cred); err != nil {
		server.Stop()
		return nil, err
	}
	return &PassphraseDoor{server: server, cred: cred}, nil
}

// Verifier is the door's credential without the phrase, for the offer; nil's is nil.
func (d *PassphraseDoor) Verifier() *DoorVerifier {
	if d == nil || d.cred == nil {
		return nil
	}
	c := d.cred
	return &DoorVerifier{Salt: c.Salt, Time: c.ArgonTime, Memory: c.ArgonMemory, Threads: c.ArgonThreads,
		StoredKey: c.StoredKey, ServerKey: c.ServerKey}
}

// Close stops the server's sweep of abandoned exchanges; nil closes nothing.
func (d *PassphraseDoor) Close() {
	if d != nil && d.server != nil {
		d.server.Stop()
	}
}

// serve runs the exchange a dial opened with first, bound as the dial's proofs were: the
// challenge out, the proof in, the door's final out. What fails refuses the dial for
// what it showed, saying no more.
func (d *PassphraseDoor) serve(conn net.Conn, first json.RawMessage, binding []byte) error {
	var open auth.ClientFirstRequest
	if json.Unmarshal(first, &open) != nil {
		return &Refusal{Code: RefusalCredential, Reason: "the passphrase exchange opened in another form"}
	}
	challenge, err := d.server.ProcessClientFirstMessage(open.Username, open.ClientNonce)
	if err != nil {
		return &Refusal{Code: RefusalCredential, Reason: "the passphrase exchange was refused"}
	}
	if err := writeAuth(conn, AuthResponse{Scram: rawJSON(challenge)}); err != nil {
		d.server.Abandon(challenge.FullNonce)
		return err
	}
	msg, err := link.DecodeWithin(conn, MaxAuthFrame)
	if err != nil {
		d.server.Abandon(challenge.FullNonce)
		return err
	}
	var ans AuthRequest
	var proof auth.ClientFinalRequest
	if msg.Type != MsgAuthRequest || json.Unmarshal(msg.Payload, &ans) != nil ||
		json.Unmarshal(ans.Scram, &proof) != nil || proof.FullNonce != challenge.FullNonce {
		d.server.Abandon(challenge.FullNonce)
		return &Refusal{Code: RefusalCredential, Reason: "the passphrase proof came in another form"}
	}
	final, err := d.server.ProcessClientFinalMessage(proof.FullNonce, proof.ClientProof, auth.WithChannelBinding(binding))
	if err != nil {
		return &Refusal{Code: RefusalCredential, Reason: "the passphrase was refused"}
	}
	return writeAuth(conn, AuthResponse{Scram: rawJSON(final)})
}

// errDoorUnproven refuses a door that stopped short of proving it holds the passphrase a
// dial opened the exchange with, and errNoExchange one that names no exchange for a
// phrase its player gave for this join (Config.PassphraseForJoin): the phrase says whose
// door this is, so nothing either shows is taken as its session.
var (
	errDoorUnproven = &Refusal{Code: RefusalCredential, Reason: "the door did not prove it holds the passphrase"}
	errNoExchange   = &Refusal{Code: RefusalCredential, Reason: "this door takes no passphrase, and one was given for this join; join with none if its host set none"}
)

// finishPassphrase is the dial's half of the exchange past its first step: the
// challenge in, the proof out, the door's final in and verified, then the frame the
// door answers with. The KDF runs here, once a door while its keys are kept, at the cost
// it names within the dial's own bounds (dialCost); a refusal in place of any step comes
// back as it is.
func finishPassphrase(conn net.Conn, client *auth.ScramClient, binding []byte) (*link.Message, error) {
	var challenge auth.ServerFirstMessage
	if refused, err := readStep(conn, &challenge); refused != nil || err != nil {
		return refused, err
	}
	before := allocated()
	proof, err := client.ProcessServerFirstMessage(challenge, auth.WithChannelBinding(binding))
	if allocated()-before >= parameter.DoorArgonMemory<<10 {
		debug.FreeOSMemory() // the KDF ran: its memory, garbage now, goes back at once
	}
	if err != nil {
		return nil, &Refusal{Code: RefusalCredential, Reason: "the door's passphrase challenge was refused: " + err.Error()}
	}
	body, err := json.Marshal(AuthRequest{Scram: rawJSON(proof)})
	if err != nil {
		return nil, err
	}
	if err := link.NewMessage(MsgAuthRequest, body).Encode(conn); err != nil {
		return nil, err
	}
	var final auth.ServerFinalMessage
	if refused, err := readStep(conn, &final); refused != nil || err != nil {
		return refused, err
	}
	if client.VerifyServerFinalMessage(final) != nil {
		return nil, errDoorUnproven
	}
	return link.Decode(conn)
}

// allocated is how many bytes the process has allocated since it started.
func allocated() uint64 {
	read := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}
	metrics.Read(read)
	return read[0].Value.Uint64()
}

// readStep reads the door's next step of the exchange into step, or returns the refusal
// it sent in its place (MsgJoinReply) for the dial to read. Any other frame, a preview
// above all, is a door that did not prove it holds the passphrase.
func readStep(conn net.Conn, step any) (refused *link.Message, err error) {
	msg, err := link.DecodeWithin(conn, MaxAuthFrame)
	var ask AuthResponse
	switch {
	case err != nil:
		return nil, err
	case msg.Type == MsgJoinReply:
		return msg, nil
	case msg.Type != MsgAuthResponse || json.Unmarshal(msg.Payload, &ask) != nil:
		return nil, errDoorUnproven
	}
	if err := ask.Refused(); err != nil {
		return nil, err
	}
	if json.Unmarshal(ask.Scram, step) != nil {
		return nil, errDoorUnproven
	}
	return nil, nil
}

// exchangeBinding is what both ends of a dial bind its key proofs and its passphrase
// exchange to: the dial's claim and the leaf it names, so a claim flipped or stripped on
// the way fails them as a stranger's leaf does. Never empty, which auth refuses rather
// than unbinding.
func exchangeBinding(bound string, leaf []byte) []byte {
	sum := sha256.Sum256(signable("binding", []byte(bound), leaf))
	return sum[:]
}

// errOtherLeaf stops a dial whose door names no leaf the dial was shown, and so refuses all
// it would prove: a route whose certificate its router was not told of stands between, one
// renewed since, or a stranger.
var errOtherLeaf = &Refusal{Code: RefusalCredential, Reason: "this address shows another certificate than the game's door names; join by the link you were given, or tell its site, or its host, who can reopen the door"}

// bindTo is a dial's half on conn: how its answer to ask says it is bound, and what its
// proofs and its exchange sign for it. Shown a leaf, it binds to it where the door names it
// among its own, goes no further where the door names others alone, and says it declined
// where the door names none, which one that has some refuses: its question lost them on the way.
func (ask AuthResponse) bindTo(conn net.Conn) (ans AuthRequest, binding []byte, err error) {
	leaf := bindingOf(conn)
	switch {
	case leaf == nil:
	case len(ask.Leaves) == 0:
		ans.Bound, leaf = BoundDeclined, nil
	case !namesLeaf(ask.Leaves, leaf):
		return ans, nil, errOtherLeaf
	default:
		ans.Bound, ans.Leaf = BoundLeaf, leaf
	}
	return ans, exchangeBinding(ans.Bound, leaf), nil
}

func namesLeaf(leaves [][]byte, leaf []byte) bool {
	return slices.ContainsFunc(leaves, func(l []byte) bool { return bytes.Equal(l, leaf) })
}

// DoorBinding is the binding a dial's proofs and its exchange are verified under, from
// the dial's claim and the leaf it names, and the leaves the door named in its question,
// none for none: by the door, and by a router the dial passes on the way. A claim to have
// bound needs one of those, and one to have declined a door that names none; a dial shown
// no leaf binds to none at any door.
func DoorBinding(bound string, leaf []byte, named ...[]byte) ([]byte, error) {
	switch {
	case bound == BoundLeaf && len(leaf) != 0 && namesLeaf(named, leaf):
		return exchangeBinding(bound, leaf), nil
	case bound == "", bound == BoundDeclined && len(named) == 0:
		return exchangeBinding(bound, nil), nil
	}
	return nil, &Refusal{Code: RefusalCredential, Reason: "the dial did not bind what it proved as this door binds it"}
}

// writeAuth sends one question or step of the door's.
func writeAuth(conn net.Conn, r AuthResponse) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return link.NewMessage(MsgAuthResponse, body).Encode(conn)
}

// rawJSON is v as a frame carries it; plain data cannot fail to encode.
func rawJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// CheckPassphrase refuses a phrase under auth's floor or past its bound, before a
// door is derived from it or a dial shows it.
func CheckPassphrase(phrase string) error {
	switch {
	case len(phrase) < auth.MinPasswordLen:
		return fmt.Errorf("a passphrase is at least %d bytes; new makes one", auth.MinPasswordLen)
	case len(phrase) > auth.MaxPasswordLen:
		return fmt.Errorf("a passphrase is at most %d bytes", auth.MaxPasswordLen)
	}
	return nil
}

// NewPhraseKeys keeps what a passphrase given now derives (Config.PhraseKeys): each
// phrase takes one of its own.
func NewPhraseKeys() *auth.KeyCache { return auth.NewKeyCache(parameter.DoorKeysKept) }

// GeneratePassphrase is a door's made secret: 16 characters of crypto/rand's text
// alphabet, 80 bits, shown once by the host that made it.
func GeneratePassphrase() string { return rand.Text()[:16] }

// LeafBinding is the leaf a TLS door names its dials, over the certificate cfg serves;
// nil for a door that serves none.
func LeafBinding(cfg *tls.Config) []byte {
	if cfg == nil || len(cfg.Certificates) == 0 || len(cfg.Certificates[0].Certificate) == 0 {
		return nil
	}
	return ChannelBinding(cfg.Certificates[0].Certificate[0])
}

// under is the first stream of kind T beneath conn, itself first, a websocket's or a
// tunnel's unwrapped; false for none. It looks no further down than a TLS stream.
func under[T net.Conn](conn net.Conn) (found T, ok bool) {
	for conn != nil {
		if found, ok = conn.(T); ok {
			return found, true
		}
		w, wraps := conn.(interface{ NetConn() net.Conn })
		if _, ended := conn.(*tls.Conn); ended || !wraps {
			return found, false
		}
		conn = w.NetConn()
	}
	return found, false
}

// tlsOf is the TLS stream under conn; nil over plain tcp.
func tlsOf(conn net.Conn) *tls.Conn {
	t, _ := under[*tls.Conn](conn)
	return t
}

// bindingOf is the leaf a TLS stream conn dialed was shown, a dial's or a door's
// tunnel to a router; nil over a plain stream, or where conn ends TLS itself.
func bindingOf(conn net.Conn) []byte {
	if t := tlsOf(conn); t != nil {
		if cs := t.ConnectionState(); len(cs.PeerCertificates) > 0 {
			return ChannelBinding(cs.PeerCertificates[0].Raw)
		}
	}
	return nil
}

// leavesOf are the leaves a dial on conn may have been shown as its door knows them:
// served where the door ends TLS itself; on a tunnel, those its router says that dial's
// route shows, else the one the tunnel itself was shown under TLS; none over a plain
// stream. No door asks a dial for a certificate, so a stream it serves shows it none.
func leavesOf(conn net.Conn, served []byte) [][]byte {
	if s, ok := under[*muxStream](conn); ok && len(s.leaves) != 0 {
		return s.leaves
	}
	leaf := bindingOf(conn)
	if leaf == nil && tlsOf(conn) != nil {
		leaf = served
	}
	if leaf == nil {
		return nil
	}
	return [][]byte{leaf}
}

// ChannelBinding is the binding a TLS door and its dialer agree on: the SHA-256 of
// the leaf certificate, the digest Fingerprint prints; nil for no certificate.
func ChannelBinding(leaf []byte) []byte {
	if len(leaf) == 0 {
		return nil
	}
	sum := sha256.Sum256(leaf)
	return sum[:]
}

// domainPrefix opens every domain vif signs under, so no statement of vif's reads
// as another program's under one key.
const domainPrefix = "vif "

// signable is the bytes a signature covers (signed.Message): the domain, so a proof,
// a pass and a ticket signed with one key never stand in for each other, then each
// field behind its length, so no field runs into the next.
func signable(domain string, fields ...[]byte) []byte {
	return signed.Message(domainPrefix+domain, fields...)
}

// Signed is a statement under an Ed25519 signature (signed.Token): the body as its
// signer marshaled it and the signature over it under the token's domain. A pass, a
// ticket and an order are each one.
type Signed = signed.Token

func sign(domain string, key Key, body signed.Body) (*Signed, error) {
	if !key.Valid() {
		return nil, errors.New("no key to sign with")
	}
	return signed.Seal(key.private, domainPrefix+domain, body)
}

// tokens is what a door checks one of vif's tokens against: its domain, the keys it
// may be under, AuthClockLeeway of skew either way and the longest life it takes.
func tokens(domain string, life time.Duration, keys ...[]byte) *signed.Verifier {
	v := &signed.Verifier{Domain: domainPrefix + domain, Leeway: parameter.AuthClockLeeway, MaxLife: life}
	for _, key := range keys {
		v.Keys = append(v.Keys, key)
	}
	return v
}

// refusalOf says why a token did not open in the words a dial reads, where
// signed's own name the package.
func refusalOf(token string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, signed.ErrExpired):
		return fmt.Errorf("the %s has expired", token)
	case errors.Is(err, signed.ErrEarly):
		return fmt.Errorf("the %s is from the future", token)
	case errors.Is(err, signed.ErrLife):
		return fmt.Errorf("the %s has no life this door takes", token)
	case errors.Is(err, signed.ErrSignature), errors.Is(err, signed.ErrKeys):
		return fmt.Errorf("the %s is not signed by the key it is checked against", token)
	}
	return fmt.Errorf("the %s is of another form", token)
}

// PassBody is a session pass: the authority's statement that Key was admitted to
// the session as Kind, under the account the ticket named if any, for every redial
// until Expires. Authority is the first term's authority key, the session's identity
// across every name and successor; Term is the term that signed it.
type PassBody struct {
	Session   string        `json:"session"`
	Authority []byte        `json:"authority"`
	Key       []byte        `json:"key"`
	Kind      AdmissionKind `json:"kind"`
	Account   string        `json:"account,omitempty"`
	Name      string        `json:"name,omitempty"`
	Term      AuthorityTerm `json:"term"`
	Issued    int64         `json:"iat"` // [wall] unix seconds, the clock every token lives on
	Expires   int64         `json:"exp"`
}

func (b PassBody) Window() (issued, expires int64) { return b.Issued, b.Expires }

// SignPass issues a pass under the term's authority key, good from now for life,
// capped at PassLifetime; a life of zero is the cap.
func SignPass(authority Key, body PassBody, now time.Time, life time.Duration) (*Signed, error) {
	switch {
	case len(body.Session) > MaxSessionName:
		return nil, errors.New("the pass's session name is too long")
	case !ValidPublicKey(body.Authority) || !ValidPublicKey(body.Key) || !body.Kind.Valid():
		return nil, errors.New("a pass names an authority key, a participant key and a kind")
	case body.Term < FirstTerm:
		return nil, errors.New("a pass carries its term")
	}
	if life <= 0 || life > parameter.PassLifetime {
		life = parameter.PassLifetime
	}
	body.Issued = now.Unix()
	body.Expires = now.Add(life).Unix()
	return sign("pass", authority, body)
}

// VerifyPass checks a pass against the key of the term it names and the clock, and
// returns its body; the door then checks the session, the keep-out list and the
// dialer's proof over Body.Key. termKey is what the door holds for a term, nil for
// one it does not: a successor reads them from the handoff records.
func VerifyPass(s *Signed, termKey func(AuthorityTerm) []byte, now time.Time) (PassBody, error) {
	var peek struct {
		Term AuthorityTerm `json:"term"`
	}
	if s == nil || len(s.Body) > signed.MaxBody || json.Unmarshal(s.Body, &peek) != nil || peek.Term < FirstTerm {
		return PassBody{}, errors.New("a pass of another form")
	}
	var body PassBody
	if err := tokens("pass", parameter.PassLifetime, termKey(peek.Term)).Open(s, &body, now); err != nil {
		return PassBody{}, refusalOf("pass", err)
	}
	if !ValidPublicKey(body.Key) || !ValidPublicKey(body.Authority) || !body.Kind.Valid() {
		return PassBody{}, errors.New("the pass names no participant")
	}
	return body, nil
}

// Renewable reports a pass past half its life, which a redial takes a fresh one for.
func (b PassBody) Renewable(now time.Time) bool {
	return now.Unix()-b.Issued >= (b.Expires-b.Issued)/2
}

// PeekPass reads a pass's body without checking its signature: what a dialer picks
// a pass by, and a keeper records one under. Whether it is good is the door's to say.
func PeekPass(s *Signed) (PassBody, bool) {
	var body PassBody
	if s == nil || len(s.Body) == 0 || len(s.Body) > signed.MaxBody || json.Unmarshal(s.Body, &body) != nil {
		return PassBody{}, false
	}
	return body, body.Term >= FirstTerm && ValidPublicKey(body.Key) && ValidPublicKey(body.Authority)
}

// ChoosePass is the pass a dial shows a door that named its first authority key:
// the first held that names it, is within its window and is over a key the dial
// proves. Nil shows none, which an open door admits all the same.
func ChoosePass(passes []*Signed, authority string, keys []Key, now time.Time) *Signed {
	if authority == "" {
		return nil
	}
	for _, s := range passes {
		body, ok := PeekPass(s)
		if !ok || EncodeKey(body.Authority) != authority || tokens("pass", parameter.PassLifetime).Fresh(body, now) != nil {
			continue
		}
		if slices.ContainsFunc(keys, func(k Key) bool { return k.Valid() && slices.Equal(k.Public(), body.Key) }) {
			return s
		}
	}
	return nil
}

// SessionKey is the key a session is named by, at its doors and in its passes: the
// first a term holds among those it carries. A run that held a term opens its next
// session at the term after, so that session's earlier terms hold none.
func SessionKey(termKeys []string) string {
	for _, k := range termKeys {
		if k != "" {
			return k
		}
	}
	return ""
}

// TermKey is the authority key of a term among the keys a session carries, the
// first term's first (SessionOffer.TermKeys); nil for a term they do not reach or
// one no authority held, which a pass of that term is refused against.
func TermKey(keys []string, term AuthorityTerm) []byte {
	if term < FirstTerm || uint64(term-FirstTerm) >= uint64(len(keys)) {
		return nil
	}
	return DecodeKey(keys[term-FirstTerm])
}

// TicketBody is an admission ticket: the router's statement that Subject may enter Session
// as Kind, once (ID), within its minute. Door is the router's own id for a door published
// through it, which answers to the name its run wrote; a pod's has none. Key is the one
// the dialer proved to the router, the ticket admitting that key alone. Leaves are what
// the router's route showed the dial, for a pod that sees no TLS of its own.
type TicketBody struct {
	Session string        `json:"session"`
	Door    string        `json:"door,omitempty"`
	Kind    AdmissionKind `json:"kind"`
	Subject string        `json:"sub"`
	Name    string        `json:"name,omitempty"`
	Key     []byte        `json:"key,omitempty"`
	Leaves  [][]byte      `json:"leaves,omitempty"`
	ID      string        `json:"jti"`
	Issued  int64         `json:"iat"`
	Expires int64         `json:"exp"`
}

func (b TicketBody) Window() (issued, expires int64) { return b.Issued, b.Expires }

// maxSubject bounds a ticket's subject: an address or an account id.
const maxSubject = 128

// SubjectOf is an anonymous ticket's subject: the dialer's address as the budgets
// key it, so the pod names the player as the router does. An account's is its id.
func SubjectOf(addr net.Addr) string { return "addr:" + AdmissionKey(addr) }

// SignTicket issues a ticket under the router's key, good from now for
// TicketLifetime, with a fresh id.
func SignTicket(router Key, body TicketBody, now time.Time) (*Signed, error) {
	switch {
	case len(body.Session) > MaxSessionName:
		return nil, errors.New("the ticket's session name is too long")
	case body.Door != "" && !validTunnelID(body.Door):
		return nil, errors.New("a ticket's door is one the router named")
	case body.Subject == "" || len(body.Subject) > maxSubject || !body.Kind.Valid():
		return nil, errors.New("a ticket names its subject and its kind")
	case body.Key != nil && !ValidPublicKey(body.Key):
		return nil, errors.New("a ticket's key is a public key")
	case !validLeaves(body.Leaves):
		return nil, fmt.Errorf("a ticket names %d certificates at most, by their digests", MaxLeaves)
	}
	body.ID = NewNonce()
	body.Issued = now.Unix()
	body.Expires = now.Add(parameter.TicketLifetime).Unix()
	return sign("ticket", router, body)
}

// VerifyTicket checks a ticket against the router's public keys at once, so its
// window is read under the key that signed it, and the clock, and returns its body;
// the door then checks the session and the door it names, spends the id and checks the
// dialer's proof over Body.Key.
func VerifyTicket(s *Signed, now time.Time, routerKeys ...[]byte) (TicketBody, error) {
	var body TicketBody
	if err := tokens("ticket", parameter.TicketLifetime, routerKeys...).Open(s, &body, now); err != nil {
		return TicketBody{}, refusalOf("ticket", err)
	}
	if body.ID == "" || body.Subject == "" || !body.Kind.Valid() || (body.Key != nil && !ValidPublicKey(body.Key)) || !validLeaves(body.Leaves) {
		return TicketBody{}, errors.New("the ticket names nobody")
	}
	return body, nil
}

// TicketGate is what a fleet pod's doors take in place of a bare key (-admit
// ticket): the router's public keys, the current and the previous through a
// rotation, the session the pod answers to, and the ids it spent. A ticket admits
// the key it names once, within its minute.
type TicketGate struct {
	Keys    [][]byte
	Session string
	// Door is the router's id for the routed game the gate's run holds now, asked at each
	// ticket since a tunnel that comes back may hold another; nil or "" at a pod.
	Door  func() string
	spent SpentTickets
}

// Admit is the door's answer to a ticket a dial carried (Coordinator.Ticket): good
// under one of the router's keys, this session's and this door's, admitting what the
// door is for, over a key the dial proved and unspent; or the refusal, which says no
// more than the dial showed.
func (g *TicketGate) Admit(shown *Signed, keys []string, kind AdmissionKind) (*TicketBody, error) {
	now := time.Now() // [wall] the ticket's window
	body, err := g.read(shown, now)
	switch {
	case err != nil:
		return nil, err
	case body.Kind != kind:
		return nil, &Refusal{Code: RefusalCredential, Reason: fmt.Sprintf("the ticket is to %s, and this door is to %s", body.Kind, kind)}
	case body.Key == nil || !slices.Contains(keys, EncodeKey(body.Key)):
		return nil, &Refusal{Code: RefusalCredential, Reason: "the ticket names a key the dial did not prove"}
	case !g.spent.Spend(body, now):
		return nil, &Refusal{Code: RefusalCredential, Reason: "the ticket was spent"}
	}
	return &body, nil
}

// Leaves are the certificates a ticket says the router's route showed its dial
// (Coordinator.Leaves), read ahead of the proofs they bind, a redial's too, which a pass
// admits; it spends nothing.
func (g *TicketGate) Leaves(shown *Signed) ([][]byte, error) {
	body, err := g.read(shown, time.Now()) // [wall] the ticket's window
	return body.Leaves, err
}

// read is a ticket good under one of the router's keys, this session's and this door's.
func (g *TicketGate) read(shown *Signed, now time.Time) (TicketBody, error) {
	body, err := VerifyTicket(shown, now, g.Keys...)
	door := ""
	if g.Door != nil {
		door = g.Door()
	}
	switch {
	case err != nil:
		return TicketBody{}, &Refusal{Code: RefusalCredential, Reason: "the ticket was refused: " + err.Error()}
	case body.Session != g.Session:
		return TicketBody{}, &Refusal{Code: RefusalCredential, Reason: "the ticket is another session's"}
	case body.Door != door:
		return TicketBody{}, &Refusal{Code: RefusalCredential, Reason: "the ticket is another door's"}
	}
	return body, nil
}

// OrderBody is what a router tells a session it made, signed with the key its
// tickets are: Say, a line everyone in the session reads. An order is its session's
// alone and good once, within a ticket's life.
type OrderBody struct {
	Session string `json:"session"`
	Say     string `json:"say,omitempty"`
	ID      string `json:"jti"`
	Issued  int64  `json:"iat"`
	Expires int64  `json:"exp"`
}

func (b OrderBody) Window() (issued, expires int64) { return b.Issued, b.Expires }

// SignOrder issues an order under the router's key, good from now for
// TicketLifetime, with a fresh id.
func SignOrder(router Key, body OrderBody, now time.Time) (*Signed, error) {
	switch {
	case body.Session == "" || len(body.Session) > MaxSessionName:
		return nil, errors.New("an order names its session")
	case body.Say == "" || len(body.Say) > parameter.SessionAnnounceMax:
		return nil, fmt.Errorf("an order says one line of at most %d bytes", parameter.SessionAnnounceMax)
	}
	body.ID = NewNonce()
	body.Issued = now.Unix()
	body.Expires = now.Add(parameter.TicketLifetime).Unix()
	return sign("order", router, body)
}

// Order is the gate's answer to an order shown it: good under one of the router's
// keys, in its window, this session's and unspent; or why not.
func (g *TicketGate) Order(shown *Signed) (*OrderBody, error) {
	now := time.Now() // [wall] the order's window
	var body OrderBody
	err := refusalOf("order", tokens("order", parameter.TicketLifetime, g.Keys...).Open(shown, &body, now))
	switch {
	case err != nil:
		return nil, fmt.Errorf("the order was refused: %w", err)
	case body.Session != g.Session:
		return nil, errors.New("the order is another session's")
	case body.ID == "" || !g.spent.Spend(TicketBody{ID: body.ID, Expires: body.Expires}, now):
		return nil, errors.New("the order was spent")
	}
	return &body, nil
}

// ParseTicketKeys reads the router's public keys as -admit ticket:<key>[,<key>]
// names them, each as EncodeKey writes it: the current and what a rotation leaves,
// signed.MaxKeys at most, each one a signature a forged ticket costs.
func ParseTicketKeys(spec string) ([][]byte, error) {
	var keys [][]byte
	for _, s := range strings.Split(spec, ",") {
		k := DecodeKey(strings.TrimSpace(s))
		if k == nil {
			return nil, fmt.Errorf("%q is no public key", s)
		}
		keys = append(keys, k)
	}
	if len(keys) > signed.MaxKeys {
		return nil, fmt.Errorf("%d ticket keys, and a door checks against %d at most", len(keys), signed.MaxKeys)
	}
	return keys, nil
}

// SpentTickets is what a door keeps of the tickets it admitted, by id, for a ticket's
// life, so one admits once (signed.Spent). Bounded: at Max a fresh id is refused too,
// since a door that full is being flooded with tickets a router did sign.
type SpentTickets struct {
	Max int // zero is parameter.SpentTicketsKept

	once sync.Once
	set  *signed.Spent
}

// Spend records a ticket's id and reports whether it was fresh.
func (s *SpentTickets) Spend(body TicketBody, now time.Time) bool {
	s.once.Do(func() {
		s.set = tokens("ticket", parameter.TicketLifetime).NewSpent(cmp.Or(s.Max, parameter.SpentTicketsKept))
	})
	return s.set.Spend(body.ID, body, now)
}
