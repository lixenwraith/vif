package membership

import (
	"encoding/json"
	"net"
	"net/url"
	"sync"

	"github.com/lixenwraith/vif/internal/app/internal/config"
	link "github.com/lixenwraith/vif/pkg/network"
)

// SignInKeeper is what a process signs in to sites with: one token a site, kept
// past the process where the host has a file for it, and shown to that site's
// front door over TLS alone (Config.SignIn). A page keeps none here: its browser
// holds the cookie the site set.
type SignInKeeper struct {
	mu      sync.Mutex
	tokens  map[string]string         // by the site's host
	leaving map[signOut]chan struct{} // each closed once its line is posted
	store   config.DocumentStore
	unread  error
}

// signOut is a sign-in being given up, whose token the store may hold until Unkeep.
type signOut struct{ host, token string }

// NewSignInKeeper reads the sign-ins the store kept, if any: a document this build
// cannot parse is left out, and replaced at the next change; one the store refuses
// is left out and left as it is, and Unread says why.
func NewSignInKeeper(store config.DocumentStore) *SignInKeeper {
	k := &SignInKeeper{tokens: make(map[string]string), leaving: make(map[signOut]chan struct{}), store: store}
	if store == nil {
		return k
	}
	doc, err := store.Load()
	k.tokens, k.unread = signIns(doc), err
	return k
}

// Unread is why the store's sign-ins could not be read at the start, nil if they were.
func (k *SignInKeeper) Unread() error { return k.unread }

// Token is the sign-in this process holds for the site target names, by its host;
// empty for none, which dials anonymously.
func (k *SignInKeeper) Token(target string) string {
	if k == nil {
		return ""
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.tokens[siteHost(target)]
}

// Set keeps the sign-in for site, replacing one held; with an error, for this run
// alone. It returns once the site's sign-outs given up before it have said how they
// went, so :login's line comes after theirs.
func (k *SignInKeeper) Set(site, token string) error {
	host := siteHost(site)
	k.mu.Lock()
	k.tokens[host] = token
	var before []chan struct{}
	for out, said := range k.leaving {
		if out.host == host {
			before = append(before, said)
		}
	}
	k.mu.Unlock()
	// the sign-in the run holds as the edit runs: a :logout made since has given it
	// up, and its own edit may have run first
	err := k.update(func(kept map[string]string) {
		if held := k.Token(site); held != "" {
			kept[host] = held
		}
	})
	for _, said := range before {
		<-said
	}
	return err
}

// Forget gives up the sign-in for site and returns it, for the site to revoke: this
// run's, else the one the store holds, which another run kept, unless a sign-out
// under way gives that up. Unkeep takes it out of the store; done ends the sign-out
// once its line is posted.
func (k *SignInKeeper) Forget(site string) (token string, done func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	host := siteHost(site)
	token, held := k.tokens[host]
	delete(k.tokens, host)
	if !held && k.store != nil {
		doc, _ := k.store.Load()
		if token = signIns(doc)[host]; k.leaving[signOut{host, token}] != nil {
			token = ""
		}
	}
	if token == "" {
		return "", func() {}
	}
	out, said := signOut{host, token}, make(chan struct{})
	k.leaving[out] = said
	return token, func() {
		k.mu.Lock()
		delete(k.leaving, out)
		k.mu.Unlock()
		close(said)
	}
}

// Unkeep takes token out of the store where it is site's, so a newer sign-in another
// run kept since stays; with an error, the store is as it stood.
func (k *SignInKeeper) Unkeep(site, token string) error {
	host := siteHost(site)
	return k.update(func(kept map[string]string) {
		if kept[host] == token {
			delete(kept, host)
		}
	})
}

// update makes change to the sign-ins as the store holds them under its lock, so
// another run's stay as that run left them.
func (k *SignInKeeper) update(change func(kept map[string]string)) error {
	if k.store == nil {
		return nil
	}
	return k.store.Update(func(old []byte) ([]byte, error) {
		kept := signIns(old)
		change(kept)
		return json.Marshal(kept)
	})
}

// signIns are the sign-ins doc holds by site, none where this build cannot parse it.
func signIns(doc []byte) map[string]string {
	var tokens map[string]string
	if json.Unmarshal(doc, &tokens) != nil || tokens == nil {
		return make(map[string]string)
	}
	return tokens
}

// siteHost is the host a site, a link or an address names, the one a sign-in is
// kept under: a site's front door and its API share it.
func siteHost(target string) string {
	e, err := link.ParseEndpoint(target)
	if err != nil {
		return target
	}
	if e.Scheme == link.SchemeTCP {
		if host, _, err := net.SplitHostPort(e.Addr); err == nil {
			return host
		}
		return e.Addr
	}
	if u, err := url.Parse(e.Addr); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return e.Addr
}
