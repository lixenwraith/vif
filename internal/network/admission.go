package network

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/vif/internal/parameter"
	link "github.com/lixenwraith/vif/pkg/network"
)

// Admission is what a door asks of a dial after the route frame and the address
// budget: proof of a participant key, and with it a session pass, an admission
// ticket or a passphrase exchange. The frames, the tokens and the proofs are defined
// here; doc/auth-session-design.md §3 is the design.

// MaxAuthFrame bounds either admission frame's payload: the keys a run proves at
// their most (PlacesKept), a pass or a ticket of a few hundred bytes, a SCRAM step
// under a kilobyte.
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

// AuthResponse is the MsgAuthResponse body: the door's question, the nonce every
// proof of this dial signs and the methods it takes, with the session's first
// authority key a pass must name, so the dialer shows the pass it holds for this
// session and no other, whatever name the route gave it, and whether it binds the
// passphrase exchange; then a SCRAM step; then the refusal, for what the dial showed.
type AuthResponse struct {
	Methods   []string        `json:"methods,omitempty"`
	Nonce     string          `json:"nonce,omitempty"`
	Authority string          `json:"authority,omitempty"`
	Binds     bool            `json:"binds,omitempty"`
	Scram     json.RawMessage `json:"scram,omitempty"`
	refusalField
}

// AuthRequest is the MsgAuthRequest body: the dialer's answer. Keys are the
// participant keys it proves over the door's nonce, the first its own for a new
// place, the rest the places it may come back to, one of which the door seats it in.
// Pass is the one it holds for the session the question named (ChoosePass); it or
// Ticket admits a key, neither at an open door. SignIn the router reads and strips.
// Bound says how the exchange Scram opens is bound.
type AuthRequest struct {
	Keys   []Proof         `json:"keys,omitempty"`
	Pass   *Signed         `json:"pass,omitempty"`
	Ticket *Signed         `json:"ticket,omitempty"`
	SignIn string          `json:"sign_in,omitempty"`
	Scram  json.RawMessage `json:"scram,omitempty"`
	Bound  string          `json:"bound,omitempty"`
}

// RelayAnswer is a dial's answer as a router between sends it on: each field as the
// dial wrote it, one this build does not know among them, but the sign-in, kept back,
// and the ticket where the router adds its own.
func RelayAnswer(payload []byte, ticket *Signed) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	// Folded as the door's decoder folds a name, so no spelling of either slips by.
	maps.DeleteFunc(fields, func(name string, _ json.RawMessage) bool {
		return strings.EqualFold(name, "sign_in") || ticket != nil && strings.EqualFold(name, "ticket")
	})
	if ticket != nil {
		raw, err := json.Marshal(ticket)
		if err != nil {
			return nil, err
		}
		fields["ticket"] = raw
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // a value goes on byte for byte
	if err := enc.Encode(fields); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte{'\n'}), nil
}

// How a dial bound its passphrase exchange (AuthRequest.Bound), a claim its proof
// covers as SCRAM's channel-binding flag is (exchangeBinding): to the leaf it was
// shown where the door's question binds, to none though shown one where it binds
// none, or, shown none, as on a plain stream or a page, unsaid.
const (
	BoundLeaf     = "leaf"
	BoundDeclined = "declined"
)

// Proof is one key a dial proves: the public half and its signature over the door's
// nonce (SignProof).
type Proof struct {
	Key []byte `json:"key"`
	Sig []byte `json:"sig"`
}

// Prove is k's proof for one dial.
func (k Key) Prove(nonce string, binding []byte) Proof {
	return Proof{Key: k.Public(), Sig: k.SignProof(nonce, binding)}
}

// VerifyProofs checks every proof a dial named against the door's nonce and returns
// the keys they prove, in the dial's order and as the roster carries them: none, too
// many, a malformed one or one whose signature fails refuses the dial whole.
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
// and binding, which every dial leaves empty, a passphrase exchange being what binds
// to the channel. A proof is good at one door for one nonce; the session's name is not
// signed, since a front door rewrites it on the way to the door that chose the nonce.
func (k Key) SignProof(nonce string, binding []byte) []byte {
	return ed25519.Sign(k.private, signable("proof", []byte(nonce), binding))
}

// VerifyProof checks proof as key's signature over the same message a dialer signs.
func VerifyProof(key, proof []byte, nonce string, binding []byte) bool {
	return ValidPublicKey(key) && ed25519.Verify(ed25519.PublicKey(key), signable("proof", []byte(nonce), binding), proof)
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

// serve runs the exchange a dial opened with first, bound as the dial said and to
// leaf, the one its stream shows the door: the challenge out, the proof in, the
// door's final out. What fails refuses the dial for what it showed, saying no more.
func (d *PassphraseDoor) serve(conn net.Conn, first json.RawMessage, bound string, leaf []byte) error {
	var open auth.ClientFirstRequest
	if json.Unmarshal(first, &open) != nil {
		return &Refusal{Code: RefusalCredential, Reason: "the passphrase exchange opened in another form"}
	}
	binding, err := doorBinding(bound, leaf)
	if err != nil {
		return err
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

// finishPassphrase is the dial's half of the exchange past its first step: the
// challenge in, the proof out, the door's final in and verified, then the frame the
// door answers with. The KDF runs here, once a join, at the cost the door names, no
// lower than the dial's own; a refusal in place of any step comes back as it is.
func finishPassphrase(conn net.Conn, client *auth.ScramClient, msg *link.Message, binding []byte) (*link.Message, error) {
	if msg.Type != MsgAuthResponse {
		return msg, nil
	}
	var step AuthResponse
	if err := json.Unmarshal(msg.Payload, &step); err != nil {
		return nil, fmt.Errorf("passphrase challenge: %w", err)
	}
	if err := step.Refused(); err != nil {
		return nil, err
	}
	var challenge auth.ServerFirstMessage
	if err := json.Unmarshal(step.Scram, &challenge); err != nil {
		return nil, fmt.Errorf("passphrase challenge: %w", err)
	}
	proof, err := client.ProcessServerFirstMessage(challenge, auth.WithChannelBinding(binding))
	debug.FreeOSMemory() // the KDF's memory, garbage now, goes back at once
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
	if msg, err = link.Decode(conn); err != nil || msg.Type != MsgAuthResponse {
		return msg, err
	}
	var done AuthResponse
	if err := json.Unmarshal(msg.Payload, &done); err != nil {
		return nil, fmt.Errorf("passphrase final: %w", err)
	}
	if err := done.Refused(); err != nil {
		return nil, err
	}
	var final auth.ServerFinalMessage
	if json.Unmarshal(done.Scram, &final) != nil || client.VerifyServerFinalMessage(final) != nil {
		return nil, &Refusal{Code: RefusalCredential, Reason: "the door did not prove it holds the passphrase"}
	}
	return link.Decode(conn)
}

// exchangeBinding is what both ends bind an exchange's proof to: the dial's claim
// and the leaf it names, so a claim flipped or stripped on the way fails the proof
// as a stranger's leaf does. Never empty, which auth refuses rather than unbinding.
func exchangeBinding(bound string, leaf []byte) []byte {
	sum := sha256.Sum256(signable("scram binding", []byte(bound), leaf))
	return sum[:]
}

// doorBinding is the binding a door verifies a dial's exchange under, from the
// dial's claim and the leaf the door's stream shows, nil for none: a claim to have
// bound needs that leaf, and one to have declined a door that binds none, as its
// question said; a dial shown no leaf binds to none at any door.
func doorBinding(bound string, leaf []byte) ([]byte, error) {
	switch {
	case bound == BoundLeaf && leaf != nil:
		return exchangeBinding(bound, leaf), nil
	case bound == "", bound == BoundDeclined && leaf == nil:
		return exchangeBinding(bound, nil), nil
	}
	return nil, &Refusal{Code: RefusalCredential, Reason: "the passphrase exchange was not bound as the door binds it"}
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

// CheckPassphrase refuses a phrase under eight bytes, as auth does, or past its
// bound, before a door is derived from it or a dial shows it.
func CheckPassphrase(phrase string) error {
	switch {
	case len(phrase) < 8:
		return errors.New("a passphrase is at least 8 bytes; new makes one")
	case len(phrase) > auth.MaxPasswordLen:
		return fmt.Errorf("a passphrase is at most %d bytes", auth.MaxPasswordLen)
	}
	return nil
}

// GeneratePassphrase is a door's made secret: 16 characters of crypto/rand's text
// alphabet, 80 bits, shown once by the host that made it.
func GeneratePassphrase() string { return rand.Text()[:16] }

// LeafBinding is the binding a TLS door's exchange is bound to, over the certificate
// cfg serves; nil for a door that serves none.
func LeafBinding(cfg *tls.Config) []byte {
	if cfg == nil || len(cfg.Certificates) == 0 || len(cfg.Certificates[0].Certificate) == 0 {
		return nil
	}
	return ChannelBinding(cfg.Certificates[0].Certificate[0])
}

// tlsOf is the TLS stream under conn, a websocket's unwrapped; nil over plain tcp.
func tlsOf(conn net.Conn) *tls.Conn {
	for conn != nil {
		if t, ok := conn.(*tls.Conn); ok {
			return t
		}
		w, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			return nil
		}
		conn = w.NetConn()
	}
	return nil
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

// leafOf is the leaf a dial on conn was shown as its door knows it: served where the
// door ends TLS itself, the one its stream was shown where that is a tunnel it dialed
// under TLS, the router's; nil over a plain stream. No door asks a dial for a
// certificate, so a stream it serves shows it none.
func leafOf(conn net.Conn, served []byte) []byte {
	if leaf := bindingOf(conn); leaf != nil || tlsOf(conn) == nil {
		return leaf
	}
	return served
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

// signable is the bytes a signature covers: a domain separator, so a proof, a pass
// and a ticket signed with one key never stand in for each other, then each field
// behind its length, so no field runs into the next.
func signable(domain string, fields ...[]byte) []byte {
	out := append([]byte("vif "), domain...)
	out = append(out, 0)
	for _, f := range fields {
		out = binary.AppendUvarint(out, uint64(len(f)))
		out = append(out, f...)
	}
	return out
}

// Signed is a statement under an Ed25519 signature: the body as its signer
// marshaled it, kept byte for byte so the verifier checks what was signed, and the
// signature over it under the token's domain. A pass and a ticket are each one.
type Signed struct {
	Body json.RawMessage `json:"body"`
	Sig  []byte          `json:"sig"`
}

// maxSignedBody bounds a token's body: a short JSON object of two keys and a name.
const maxSignedBody = 1024

func sign(domain string, key Key, body any) (*Signed, error) {
	if !key.Valid() {
		return nil, errors.New("no key to sign with")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	if len(raw) > maxSignedBody {
		return nil, fmt.Errorf("a %s body of %d bytes is past %d", domain, len(raw), maxSignedBody)
	}
	return &Signed{Body: raw, Sig: ed25519.Sign(key.private, signable(domain, raw))}, nil
}

// open verifies s under key for the domain and decodes its body into v. A token
// that is not key's, not of this domain or not a body this build reads is refused.
func (s *Signed) open(domain string, key []byte, v any) error {
	if s == nil || len(s.Body) == 0 || len(s.Body) > maxSignedBody || len(s.Sig) != ed25519.SignatureSize {
		return fmt.Errorf("the %s is of another form", domain)
	}
	if !ValidPublicKey(key) || !ed25519.Verify(ed25519.PublicKey(key), signable(domain, s.Body), s.Sig) {
		return fmt.Errorf("the %s is not signed by the key it is checked against", domain)
	}
	return json.Unmarshal(s.Body, v)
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
	if s == nil || len(s.Body) > maxSignedBody || json.Unmarshal(s.Body, &peek) != nil || peek.Term < FirstTerm {
		return PassBody{}, errors.New("a pass of another form")
	}
	var body PassBody
	if err := s.open("pass", termKey(peek.Term), &body); err != nil {
		return PassBody{}, err
	}
	if err := checkToken(body.Issued, body.Expires, now); err != nil {
		return PassBody{}, fmt.Errorf("the pass %w", err)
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
	if s == nil || len(s.Body) == 0 || len(s.Body) > maxSignedBody || json.Unmarshal(s.Body, &body) != nil {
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
		if !ok || EncodeKey(body.Authority) != authority || checkToken(body.Issued, body.Expires, now) != nil {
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
	i := int(term - FirstTerm)
	if term < FirstTerm || i >= len(keys) {
		return nil
	}
	return DecodeKey(keys[i])
}

// TicketBody is an admission ticket: the router's statement that Subject may enter
// Session as Kind, once, within its minute. Key is the participant key the dialer
// proved to the router, so the ticket admits that key alone; ID is spent once.
type TicketBody struct {
	Session string        `json:"session"`
	Kind    AdmissionKind `json:"kind"`
	Subject string        `json:"sub"`
	Name    string        `json:"name,omitempty"`
	Key     []byte        `json:"key,omitempty"`
	ID      string        `json:"jti"`
	Issued  int64         `json:"iat"`
	Expires int64         `json:"exp"`
}

// maxSubject bounds a ticket's subject: an address or an account id.
const maxSubject = 128

// SubjectOf is an anonymous ticket's subject: the dialer's address as the budgets
// key it, so the pod names the player as the router does. An account's is its id.
func SubjectOf(addr net.Addr) string { return "addr:" + admissionKey(addr) }

// SignTicket issues a ticket under the router's key, good from now for
// TicketLifetime, with a fresh id.
func SignTicket(router Key, body TicketBody, now time.Time) (*Signed, error) {
	switch {
	case len(body.Session) > MaxSessionName:
		return nil, errors.New("the ticket's session name is too long")
	case body.Subject == "" || len(body.Subject) > maxSubject || !body.Kind.Valid():
		return nil, errors.New("a ticket names its subject and its kind")
	case body.Key != nil && !ValidPublicKey(body.Key):
		return nil, errors.New("a ticket's key is a public key")
	}
	body.ID = NewNonce()
	body.Issued = now.Unix()
	body.Expires = now.Add(parameter.TicketLifetime).Unix()
	return sign("ticket", router, body)
}

// VerifyTicket checks a ticket against the router's public key and the clock, and
// returns its body; the door then checks the session, spends the id and checks the
// dialer's proof over Body.Key.
func VerifyTicket(s *Signed, routerKey []byte, now time.Time) (TicketBody, error) {
	var body TicketBody
	if err := s.open("ticket", routerKey, &body); err != nil {
		return TicketBody{}, err
	}
	if err := checkToken(body.Issued, body.Expires, now); err != nil {
		return TicketBody{}, fmt.Errorf("the ticket %w", err)
	}
	if body.ID == "" || body.Subject == "" || !body.Kind.Valid() || (body.Key != nil && !ValidPublicKey(body.Key)) {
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
	spent   SpentTickets
}

// Admit is the door's answer to a ticket a dial carried (Coordinator.Ticket): good
// under one of the router's keys, this session's, admitting what the door is for,
// over a key the dial proved and unspent; or the refusal, which says no more than
// the dial showed.
func (g *TicketGate) Admit(shown *Signed, keys []string, kind AdmissionKind) (*TicketBody, error) {
	now := time.Now() // [wall] the ticket's window
	var body TicketBody
	err := errors.New("the door holds no key to check it against")
	for _, key := range g.Keys {
		if body, err = VerifyTicket(shown, key, now); err == nil {
			break
		}
	}
	switch {
	case err != nil:
		return nil, &Refusal{Code: RefusalCredential, Reason: "the ticket was refused: " + err.Error()}
	case body.Session != g.Session:
		return nil, &Refusal{Code: RefusalCredential, Reason: "the ticket is another session's"}
	case body.Kind != kind:
		return nil, &Refusal{Code: RefusalCredential, Reason: fmt.Sprintf("the ticket is to %s, and this door is to %s", body.Kind, kind)}
	case body.Key == nil || !slices.Contains(keys, EncodeKey(body.Key)):
		return nil, &Refusal{Code: RefusalCredential, Reason: "the ticket names a key the dial did not prove"}
	case !g.spent.Spend(body, now):
		return nil, &Refusal{Code: RefusalCredential, Reason: "the ticket was spent"}
	}
	return &body, nil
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
	err := errors.New("the session holds no key to check it against")
	for _, key := range g.Keys {
		if err = shown.open("order", key, &body); err == nil {
			break
		}
	}
	if err == nil {
		err = checkToken(body.Issued, body.Expires, now)
	}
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
// names them, each as EncodeKey writes it.
func ParseTicketKeys(spec string) ([][]byte, error) {
	var keys [][]byte
	for _, s := range strings.Split(spec, ",") {
		k := DecodeKey(strings.TrimSpace(s))
		if k == nil {
			return nil, fmt.Errorf("%q is no public key", s)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// checkToken reads a token's window against the clock, AuthClockLeeway either way
// for a dialer's or an issuer's skew: one from the future is as refused as a stale one.
func checkToken(issued, expires int64, now time.Time) error {
	leeway := int64(parameter.AuthClockLeeway / time.Second)
	at := now.Unix()
	switch {
	case expires <= issued:
		return errors.New("has no life")
	case at > expires+leeway:
		return errors.New("has expired")
	case at+leeway < issued:
		return errors.New("is from the future")
	}
	return nil
}

// SpentTickets is what a door keeps of the tickets it admitted, by id, for a
// ticket's life, so one admits once. Bounded: at Max a fresh id is refused too,
// since a door that full is being flooded with tickets a router did sign.
type SpentTickets struct {
	Max int // zero is parameter.SpentTicketsKept

	mu    sync.Mutex
	spent map[string]int64
}

// Spend records a ticket's id and reports whether it was fresh, sweeping ids past
// their expiry as it goes.
func (s *SpentTickets) Spend(body TicketBody, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := now.Unix()
	if s.spent == nil {
		s.spent = make(map[string]int64)
	}
	for id, exp := range s.spent {
		if exp < at {
			delete(s.spent, id)
		}
	}
	if _, seen := s.spent[body.ID]; seen || len(s.spent) >= cmp.Or(s.Max, parameter.SpentTicketsKept) {
		return false
	}
	s.spent[body.ID] = body.Expires + int64(parameter.AuthClockLeeway/time.Second)
	return true
}
