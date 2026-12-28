package network

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lixenwraith/vif/pkg/fetch"
)

// Scheme is how a session's bytes travel. TCP carries native play at both ends; a
// WebSocket carries the same stream for a browser or a network that blocks the TCP
// port, from the deployment's route or a host's own ws:// listener. A site names no
// session yet: its router is asked for one, and the link it answers is dialed.
type Scheme uint8

const (
	SchemeTCP Scheme = iota
	SchemeWebSocket
	SchemeSite
)

func (t Scheme) String() string {
	return [...]string{SchemeTCP: "tcp", SchemeWebSocket: "ws", SchemeSite: "site"}[t]
}

// Endpoint is a session address: how it is reached, where, and the session named
// on it. Every flag and command that takes an address reads it through ParseEndpoint.
type Endpoint struct {
	Scheme Scheme
	Addr   string // host:port; a WebSocket route's whole URL; a site's origin
	Name   string
	// TLS marks a vifs:// endpoint: TCP under TLS to the door, whose certificate is
	// verified as a wss door's is (Config.trust).
	TLS bool
}

// linkScheme prefixes the link a player is handed, so one string is both a thing to
// click and a thing to paste after -join. It is TCP; secureLinkScheme the same under
// TLS, a site's front door.
const (
	linkScheme       = "vif://"
	secureLinkScheme = "vifs://"
)

// ParseEndpoint reads [tcp://|vif://|vifs://]host:port[/name] or a ws(s):// URL, whose
// last path segment is the name as a vif:// path is; one ending in '/' names none. An
// http(s):// URL is its site, whatever page it names. A bare host:port is TCP. Any
// other scheme, a host namesHost refuses and text that does not print are no address.
func ParseEndpoint(target string) (Endpoint, error) {
	if !prints(target) {
		return Endpoint{}, noAddress(target)
	}
	if strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "http://") {
		u, err := url.Parse(target)
		if err != nil || u.Host == "" || u.User != nil || !namesHost(u.Hostname()) {
			return Endpoint{}, noAddress(target)
		}
		host := target[len(u.Scheme+"://"):] // as it was written, its escapes with it
		if end := strings.IndexAny(host, "/?#"); end >= 0 {
			host = host[:end]
		}
		return Endpoint{Scheme: SchemeSite, Addr: u.Scheme + "://" + host}, nil
	}
	if strings.HasPrefix(target, "ws://") || strings.HasPrefix(target, "wss://") {
		u, err := url.Parse(target)
		if err != nil || u.User != nil || strings.Contains(target, "#") || !prints(u.Path) || !namesHost(u.Hostname()) {
			return Endpoint{}, noAddress(target)
		}
		name := u.Path[strings.LastIndex(u.Path, "/")+1:]
		return Endpoint{Scheme: SchemeWebSocket, Addr: target, Name: name}, nil
	}
	e, rest := Endpoint{Scheme: SchemeTCP}, target
	if scheme, after, ok := strings.Cut(rest, "://"); ok {
		if scheme+"://" != linkScheme && scheme+"://" != secureLinkScheme && scheme != "tcp" {
			return Endpoint{}, fmt.Errorf("%q: unknown scheme %q; use tcp, vif, vifs, ws(s) or http(s)", target, scheme)
		}
		e.TLS = scheme+"://" == secureLinkScheme
		rest = after
	}
	e.Addr, e.Name, _ = strings.Cut(rest, "/")
	if host, _, err := net.SplitHostPort(e.Addr); err != nil || !namesHost(host) {
		return Endpoint{}, noAddress(target)
	}
	return e, nil
}

// noAddress refuses target, and says what an address is.
func noAddress(target string) error {
	return fmt.Errorf("%q: an address is [scheme://]host:port[/name] or a site, http(s)://host, its host a name or an IP address", target)
}

// namesHost reports a host an address may give: none, which is every interface or
// this machine; an IP address; or a name, its labels letters, digits, - and _ of any
// script, since a page and an https site take one in its own, 63 bytes each and 253
// in all.
func namesHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil || host == "" {
		return true
	}
	name := strings.TrimSuffix(host, ".")
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 || strings.ContainsFunc(label, func(r rune) bool {
			return r != '-' && r != '_' && !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsDigit(r)
		}) {
			return false
		}
	}
	return len(name) <= 253
}

// Dialable is the address Dial takes for e: a host:port, under vifs:// where the
// dial runs TLS, a WebSocket route's URL, a site's origin. The name a link carries
// travels apart, as Config.SessionName.
func (e Endpoint) Dialable() string {
	if e.Scheme == SchemeTCP && e.TLS {
		return secureLinkScheme + e.Addr
	}
	return e.Addr
}

// Secure reports a wss:// endpoint: a WebSocket under TLS, which a page served over
// https can open and a host serves only with a certificate.
func (e Endpoint) Secure() bool {
	return e.Scheme == SchemeWebSocket && strings.HasPrefix(e.Addr, "wss://")
}

// withHost completes a WebSocket URL with no host: it is this machine, as a
// host-less host:port is to TCP, and a browser's WebSocket refuses one without.
func withHost(target string) string {
	if e := (Endpoint{Scheme: SchemeWebSocket, Addr: target}); e.Hostname() == "" {
		return e.At("localhost").Addr
	}
	return target
}

// At is e, a door as its host binds it, as it is dialed at host.
func (e Endpoint) At(host string) Endpoint {
	if e.Scheme == SchemeTCP {
		_, port, _ := net.SplitHostPort(e.Addr)
		e.Addr = net.JoinHostPort(host, port)
	} else if u, err := url.Parse(e.Addr); err == nil {
		u.Host = net.JoinHostPort(host, u.Port())
		e.Addr = u.String()
	}
	return e
}

// Hostname is the host e names, whatever its scheme, without its port or an IPv6
// address's brackets; empty where it names none.
func (e Endpoint) Hostname() string {
	if e.Scheme == SchemeTCP {
		host, _, _ := net.SplitHostPort(e.Addr)
		return host
	}
	u, err := url.Parse(e.Addr)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Hostless reports a bind address naming a port and no host, every interface: it
// says where a run listens, never where to dial it.
func (e Endpoint) Hostless() bool {
	host := e.Hostname()
	ip, _ := netip.ParseAddr(host)
	return host == "" || ip.Unmap().WithZone("").IsUnspecified()
}

// Doors reads the addresses a host binds, comma-separated, each tcp, ws or wss and
// none naming a session: one session answers at every door, so a tcp door beside a
// ws or wss one takes terminals and pages at once.
func Doors(list string) ([]Endpoint, error) {
	var doors []Endpoint
	for _, target := range strings.Split(list, ",") {
		e, err := ParseEndpoint(strings.TrimSpace(target))
		if err == nil && e.Name != "" {
			err = errors.New("a bound address names no session; a host answers to -name")
		}
		if err == nil {
			err = e.Listenable()
		}
		if err != nil {
			return nil, err
		}
		doors = append(doors, e)
	}
	return doors, nil
}

// DoorList is the list Doors read, each door as it is bound.
func DoorList(doors []Endpoint) string {
	addrs := make([]string, len(doors))
	for i, d := range doors {
		addrs[i] = d.Addr
	}
	return strings.Join(addrs, ",")
}

// Shown is how a message names a dialed address: a WebSocket route by its host,
// since the rest of its URL is a session key nobody reads, any other as given.
func Shown(target string) string {
	if e, err := ParseEndpoint(target); err == nil && e.Scheme == SchemeWebSocket {
		if u, err := url.Parse(e.Addr); err == nil && u.Host != "" {
			return u.Host
		}
	}
	return target
}

// Listenable reports why vif cannot serve e, nil when it can. A WebSocket host is
// ws or wss on host:port and answers every path, since the session is named in-band;
// whether a wss one has its certificate is Listen's to say.
func (e Endpoint) Listenable() error {
	switch e.Scheme {
	case SchemeTCP:
		if e.TLS {
			return errors.New("vifs:// is dialed, never bound: a tcp door under TLS is a router's")
		}
		return nil
	case SchemeSite:
		return errors.New("a site is asked for a session, not bound")
	}
	u, err := url.Parse(e.Addr)
	switch {
	case err != nil:
		return err
	case strings.Trim(u.Path, "/") != "" || u.RawQuery != "":
		return errors.New("a WebSocket host binds ws(s)://host:port and answers on every path")
	}
	_, _, err = net.SplitHostPort(u.Host)
	return err
}

// LoadTLS is a door's TLS from the PEM of its certificate chain and its key; a nil key
// is read from the certificate's. An empty one is no key: a file the caller read.
func LoadTLS(cert, key []byte) (*tls.Config, error) {
	if !buildDialsTCP {
		return nil, errBrowserTLS
	}
	if key == nil {
		key = cert
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, err
	}
	return serverTLS(pair), nil
}

// SelfSignedTLS makes the certificate a wss:// host serves for this run alone, with
// no authority behind it: a P-256 key and the names given, this machine's loopback
// among them. A joiner trusts it by its fingerprint (TrustTLS), a browser by being
// told to; what authenticates the host without either is a later handshake bound to
// this certificate.
func SelfSignedTLS(hosts []string) (*tls.Config, error) {
	if !buildDialsTCP {
		return nil, errBrowserTLS
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	now := time.Now() // [wall] a certificate's validity is the world's clock
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "vif"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(selfSignedValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	for _, h := range append([]string{"localhost", "127.0.0.1", "::1"}, hosts...) {
		switch ip := net.ParseIP(h); {
		case h == "":
		case ip != nil && !slices.ContainsFunc(template.IPAddresses, ip.Equal):
			template.IPAddresses = append(template.IPAddresses, ip)
		case ip == nil && !slices.Contains(template.DNSNames, h):
			template.DNSNames = append(template.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return serverTLS(tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}), nil
}

// selfSignedValidity outlasts any run; a browser accepts a private certificate of
// any length.
const selfSignedValidity = 365 * 24 * time.Hour

// errBrowserTLS refuses a door's certificate in a browser, whose page cannot accept
// a connection to serve one on.
var errBrowserTLS = errors.New("TLS unavailable in a browser")

// serverTLS is what a wss:// door speaks: TLS 1.2 or later, and HTTP/1.1 alone, the
// only protocol the upgrade is made over.
func serverTLS(cert tls.Certificate) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"http/1.1"},
	}
}

// Fingerprint names a door's certificate as a joiner pins it: sha256: and the hex
// digest of its leaf; empty for a configuration serving none.
func Fingerprint(cfg *tls.Config) string {
	if cfg == nil || len(cfg.Certificates) == 0 || len(cfg.Certificates[0].Certificate) == 0 {
		return ""
	}
	sum := sha256.Sum256(cfg.Certificates[0].Certificate[0])
	return "sha256:" + hex.EncodeToString(sum[:])
}

// dialTLS is what a dial trusts with no -ca or pin: a certificate the system's roots
// vouch for, or a self-signed one taken as it is, which encrypts the link and names
// nobody; what authenticates a self-signed door is a later handshake bound to its
// certificate, or -ca pinning it.
func dialTLS() *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // verified below, with a self-signed door accepted
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the host sent no certificate")
			}
			err := verifyChain(cs.PeerCertificates, cs.ServerName)
			if err == nil || selfSigned(cs.PeerCertificates[0]) {
				return nil
			}
			return PlainError{"the host's certificate is not one this machine trusts; -ca names what to trust it by", err}
		},
	}
}

// verifyChain checks the certificates a door sent, its leaf first, against the
// system's roots for host, or for any host where it is empty.
func verifyChain(sent []*x509.Certificate, host string) error {
	opts := x509.VerifyOptions{DNSName: host, Intermediates: x509.NewCertPool()}
	for _, c := range sent[1:] {
		opts.Intermediates.AddCert(c)
	}
	_, err := sent[0].Verify(opts)
	return err
}

// DoorVerified reports whether the door a dial of Address reached over conn proved by
// its certificate to be the host Address names, more than a join asks (dialTLS). A TLS
// or a vouched pin required it in the handshake; else the system's roots vouch for that
// host, read from Address, an address literal leaving the stream's ServerName empty.
// No door is verified to a page, shown no certificate, or where Dial replaced the dial.
func (c *Config) DoorVerified(conn *tls.Conn) bool {
	if !buildDialsTCP || c.Dial != nil || conn == nil {
		return false
	}
	e, err := ParseEndpoint(c.Address)
	host, sent := e.Hostname(), conn.ConnectionState().PeerCertificates
	if err != nil || host == "" || len(sent) == 0 {
		return false
	}
	trust := c.trust(e)
	return trust != nil && (trust != c.DoorPin.TLS || c.DoorPin.Vouched) || verifyChain(sent, host) == nil
}

// trust is what a dial of e trusts its door by: what TLS names, else DoorPin at its own
// door; nil leaves it to dialTLS.
func (c *Config) trust(e Endpoint) *tls.Config {
	if c.TLS == nil && c.DoorPin.TLS != nil && strings.EqualFold(e.Dialable(), c.DoorPin.Addr) {
		return c.DoorPin.TLS
	}
	return c.TLS
}

// secureClient is the TLS a vifs:// dial runs over its socket: the door's name is
// the address's host, verified as a wss door's is, within the connect timeout.
func secureClient(raw net.Conn, addr string, cfg *tls.Config, timeout time.Duration) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	c := cfg.Clone()
	if c.ServerName == "" {
		c.ServerName = host
	}
	conn := tls.Client(raw, c)
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return conn, nil
}

// selfSigned reports a certificate that is its own issuer: no authority stands
// behind it, and none is asked about it.
func selfSigned(c *x509.Certificate) bool {
	return bytes.Equal(c.RawIssuer, c.RawSubject) &&
		c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil
}

// TrustTLS is what a run's TLS dials trust a door's certificate by when -ca names it,
// in place of the system's roots and the self-signed door dialTLS takes as it is:
// sha256:<hex> pins the certificate itself (PinTLS), and anything else is a PEM file
// of the issuers to trust. A browser trusts by its own rules, so there it is none.
func TrustTLS(spec string) (*tls.Config, error) {
	if !buildDialsTCP {
		return nil, nil
	}
	if strings.HasPrefix(spec, "sha256:") {
		return PinTLS(spec)
	}
	pemBytes, err := os.ReadFile(spec)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("%s holds no certificate", spec)
	}
	return &tls.Config{RootCAs: pool}, nil
}

// PinTLS is the trust of one certificate, named as Fingerprint names it: sha256: and
// 64 hex digits. It takes no other form and opens no file, so it is what reads a
// fingerprint a site answers (pinDoor). A browser's is none, as TrustTLS's is.
func PinTLS(fingerprint string) (*tls.Config, error) {
	want, err := ParseFingerprint(fingerprint)
	if err != nil {
		return nil, err
	}
	if !buildDialsTCP {
		return nil, nil
	}
	pin := [sha256.Size]byte(want)
	return &tls.Config{
		InsecureSkipVerify: true, // the pin below is the verification; no authority is asked
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || sha256.Sum256(raw[0]) != pin {
				return PlainError{"the host's certificate does not match the fingerprint given for it", errors.New("certificate pin mismatch")}
			}
			return nil
		},
	}, nil
}

// ParseFingerprint is the digest a certificate's fingerprint names, as Fingerprint
// writes it.
func ParseFingerprint(fingerprint string) ([]byte, error) {
	digest, tagged := strings.CutPrefix(fingerprint, "sha256:")
	sum, err := hex.DecodeString(digest)
	if !tagged || err != nil || len(sum) != sha256.Size {
		return nil, fmt.Errorf("%q: a fingerprint is sha256: and 64 hex digits", fingerprint[:min(len(fingerprint), 80)])
	}
	return sum, nil
}

// DoorPin is a front door and the certificate its site named for it by fingerprint,
// the door's alone: a session's other routes serve certificates of their own.
type DoorPin struct {
	Addr string // as Endpoint.Dialable
	TLS  *tls.Config
	// Vouched says the door's own host named it, over https, which a sign-in shown
	// there asks (DoorVerified): anyone on the way may write what an http site answers.
	Vouched bool
}

// pinDoor is the pin of the door at target that site named by fingerprint, none for
// none; a fingerprint of another form is refused.
func pinDoor(site, target, fingerprint string) (DoorPin, error) {
	if fingerprint == "" {
		return DoorPin{}, nil
	}
	pin, err := PinTLS(fingerprint)
	if err != nil {
		return DoorPin{}, err
	}
	by, _ := ParseEndpoint(site)
	door, err := ParseEndpoint(target)
	return DoorPin{Addr: door.Dialable(), TLS: pin,
		Vouched: strings.HasPrefix(by.Addr, "https://") && strings.EqualFold(by.Hostname(), door.Hostname())}, err
}

// PlainError is what a player is told about a network failure in place of the
// system's words; the cause stays reachable to errors.Is and errors.As.
type PlainError struct {
	Text  string
	Cause error
}

func (e PlainError) Error() string { return e.Text }
func (e PlainError) Unwrap() error { return e.Cause }

// PlainLineMax is the most bytes read of what a far end says for itself: a refusal,
// the longest of which vif writes, a mismatch of builds and their digests, takes half
// of it, or a scenario's description.
const PlainLineMax = 512

// PlainLine is text a far end sent as one line a player may be shown: what prints of
// it, cut to most bytes on a whole character.
func PlainLine(text string, most int) string {
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, text)
	for len(text) > most {
		_, size := utf8.DecodeLastRuneInString(text)
		text = text[:len(text)-size]
	}
	return text
}

// PlainFailure is why an exchange failed, said as PlainLine says a far end's words,
// since an error quotes some of them, its certificate's names among them.
func PlainFailure(err error) error { return PlainError{PlainLine(err.Error(), PlainLineMax), err} }

// prints reports text PlainLine changes nothing of.
func prints(text string) bool { return PlainLine(text, len(text)) == text }

// plainNetError names what a player can do about a bind or a dial that failed. An
// error it does not know keeps its own words (PlainFailure).
func plainNetError(err error) error {
	var (
		op     *net.OpError
		dns    *net.DNSError
		ne     net.Error
		verify *tls.CertificateVerificationError
		plain  PlainError
		port   = -1
		text   string
	)
	if errors.As(err, &op) {
		if a, ok := op.Addr.(*net.TCPAddr); ok {
			port = a.Port
		}
	}
	switch {
	case err == nil:
		return nil
	case errors.As(err, &plain):
		return err // already in the player's words
	case errors.Is(err, os.ErrPermission) && port >= 0 && port < 1024:
		text = "ports below 1024 need root; use one above, e.g. :7777"
	case isErrno(err, sysErrno.addrInUse):
		text = "the port is in use; choose another"
	case isErrno(err, sysErrno.addrNotAvail):
		text = "not an address of this machine; bind :port or one of its own"
	case errors.As(err, &dns) && dns.IsNotFound:
		text = "host name not found"
	case isErrno(err, sysErrno.connRefused):
		text = "nothing is listening there; is the host running on that port?"
	case isErrno(err, sysErrno.unreachable):
		text = "unreachable from this network"
	case errors.As(err, &ne) && ne.Timeout():
		text = "no answer; check the address and the host's firewall or port forward"
	case errors.As(err, &verify):
		text = "the host's certificate is not one this machine trusts; -ca names what to trust it by"
	default:
		return PlainFailure(err)
	}
	return PlainError{text, err}
}

// isErrno reports whether err is one of the system's codes for a failure.
func isErrno(err error, codes []error) bool {
	return slices.ContainsFunc(codes, func(code error) bool { return errors.Is(err, code) })
}

// wsAddr names a WebSocket endpoint in the syntax -join reads.
type wsAddr string

func (a wsAddr) Network() string { return "websocket" }
func (a wsAddr) String() string  { return string(a) }

// RequestSession asks site's router for a new session, within timeout, and returns the
// link this build joins it by, with the pin of its front door where the site named one.
// players, bots (the session's own) and scenario choose from what the site advertises,
// zero for its defaults; a refusal is its message. signIn, the process's sign-in there,
// is shown to an https site alone, so it budgets the account, not the address.
func RequestSession(site string, players, bots int, scenario, signIn string, timeout time.Duration) (target string, pin DoorPin, err error) {
	req, err := siteRequest(site, players, bots, scenario, signIn)
	if err != nil {
		return "", pin, err
	}
	answer, err := fetch.Do(req, siteReplyBytes, timeout)
	if err != nil {
		return "", pin, PlainFailure(err)
	}
	var reply struct {
		siteSession
		Error struct{ Message string }
	}
	decoded := json.NewDecoder(bytes.NewReader(answer.Body)).Decode(&reply) == nil
	if answer.Code != fetch.StatusCreated {
		if reason := PlainLine(reply.Error.Message, PlainLineMax); decoded && reason != "" {
			return "", pin, errors.New(reason)
		}
		return "", pin, fmt.Errorf("%s answered %s", site, answer.Status)
	}
	links := sessionLinks(reply.JoinTarget, reply.WSURL)
	if len(links) == 0 {
		return "", pin, fmt.Errorf("%s created a session this build has no route to", site)
	}
	if links[0] == reply.JoinTarget {
		pin, err = pinDoor(site, links[0], reply.DoorFingerprint)
	}
	return links[0], pin, err
}

// SiteScenario is a scenario a site's router offers a requested session, with the
// description its entry gives
type SiteScenario struct {
	Name, Description string
}

// SiteScenarios is what site's router offers a requested session to play, its default
// first, as the limits of its listing name them; RequestSession's scenario is one.
func SiteScenarios(site string, timeout time.Duration) ([]SiteScenario, error) {
	answer, err := fetch.Do(fetch.Request{URL: site + "/vif/api/sessions"}, siteReplyBytes, timeout)
	if err != nil {
		return nil, PlainFailure(err)
	}
	if answer.Code != fetch.StatusOK {
		return nil, fmt.Errorf("%s answered %s", site, answer.Status)
	}
	var reply struct {
		Limits struct {
			Scenarios    []string          `json:"scenarios"`
			Descriptions map[string]string `json:"scenario_descriptions"`
		}
	}
	if err := json.NewDecoder(bytes.NewReader(answer.Body)).Decode(&reply); err != nil {
		return nil, PlainFailure(fmt.Errorf("%s listed nothing this build reads: %w", site, err))
	}
	out := make([]SiteScenario, len(reply.Limits.Scenarios))
	for i, name := range reply.Limits.Scenarios {
		out[i] = SiteScenario{Name: PlainLine(name, PlainLineMax), Description: PlainLine(reply.Limits.Descriptions[name], PlainLineMax)}
	}
	return out, nil
}

// siteRequest is the create a site's router reads, the sign-in as a bearer when the
// site is reached over TLS: over plain http it would cross in the clear, and a page
// sends its cookie instead.
func siteRequest(site string, players, bots int, scenario, signIn string) (fetch.Request, error) {
	body, err := json.Marshal(struct {
		Players  int    `json:"players,omitempty"`
		Bots     int    `json:"bots,omitempty"`
		Scenario string `json:"scenario,omitempty"`
	}{players, bots, scenario})
	if err != nil {
		return fetch.Request{}, err
	}
	req := fetch.Request{
		Method: "POST", URL: site + "/vif/api/sessions", Body: body,
		Header: map[string]string{"Content-Type": "application/json"},
	}
	if signIn != "" && strings.HasPrefix(strings.ToLower(site), "https://") {
		req.Header["Authorization"] = "Bearer " + signIn
	}
	return req, nil
}

// sessionLinks are the routes to a site's session this build can take, best first:
// natively the front door, then the WebSocket route for a network that blocks it. A
// link that is no address, or that no session answers at, is none.
func sessionLinks(joinTarget, wsURL string) []string {
	links := []string{wsURL}
	if buildDialsTCP {
		links = []string{joinTarget, wsURL}
	}
	return slices.DeleteFunc(links, func(link string) bool {
		e, err := ParseEndpoint(link)
		return err != nil || e.Scheme == SchemeSite || e.Hostless()
	})
}

// siteSession is a session as its site describes it: the links each client takes,
// and the fingerprint of the front door's certificate where the router made one,
// which pins that door alone (DoorPin).
type siteSession struct {
	ID              string `json:"id"`
	JoinTarget      string `json:"join_target"`
	DoorFingerprint string `json:"door_fingerprint"`
	WSURL           string `json:"ws_url"`
}

// siteReplyBytes bounds how much of a site's answer is read.
const siteReplyBytes = 64 << 10

// ListedLinks asks the site that issued addr, a link to the session named name, for
// the links this build can take to that session: those it lists for it, or for a name
// it lists not, a private routed game's, the name at each route's prefix its limits
// name. The first site that lists its sessions answers; with none, no links, no error.
func ListedLinks(addr, name string, timeout time.Duration) ([]string, error) {
	for _, site := range linkSites(addr) {
		answer, err := fetch.Do(fetch.Request{URL: site + "/vif/api/sessions"}, siteReplyBytes, timeout)
		if err != nil {
			continue
		}
		var reply struct {
			Sessions []siteSession
			Limits   struct {
				JoinPrefix string `json:"join_prefix"`
				WSPrefix   string `json:"ws_prefix"`
			}
		}
		if answer.Code != fetch.StatusOK || json.NewDecoder(bytes.NewReader(answer.Body)).Decode(&reply) != nil {
			continue
		}
		for _, s := range reply.Sessions {
			if s.ID != name {
				continue
			}
			if links := sessionLinks(s.JoinTarget, s.WSURL); len(links) > 0 {
				return links, nil
			}
			return nil, fmt.Errorf("%s lists session %s with no route this build has", site, name)
		}
		if links := sessionLinks(named(reply.Limits.JoinPrefix, name), named(reply.Limits.WSPrefix, name)); len(links) > 0 {
			return links, nil
		}
		return nil, fmt.Errorf("%s lists no session %s", site, name)
	}
	return nil, nil
}

// named is the link to name at a route's prefix: none for no prefix, or for a name a
// link's path cannot carry as it is.
func named(prefix, name string) string {
	if prefix == "" || name == "" || url.PathEscape(name) != name {
		return ""
	}
	return prefix + name
}

// linkSites are the origins that may have issued a link: a WebSocket route's own,
// then its host's over https, which is also where a front door's site answers.
func linkSites(addr string) []string {
	var sites []string
	e, _ := ParseEndpoint(addr) // a vifs:// door's host:port, which no split takes whole
	host, _, err := net.SplitHostPort(e.Addr)
	if u, uerr := url.Parse(addr); uerr == nil && (u.Scheme == "ws" || u.Scheme == "wss") {
		sites = append(sites, strings.Replace(u.Scheme, "ws", "http", 1)+"://"+u.Host)
		host, err = u.Hostname(), nil
	}
	if err != nil || host == "" {
		return sites
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if site := "https://" + host; !slices.Contains(sites, site) {
		sites = append(sites, site)
	}
	return sites
}
