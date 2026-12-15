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
	mu     sync.Mutex
	tokens map[string]string        // by the site's host
	turns  map[string]chan struct{} // by host: closed once its newest command has said how it went
	store  config.DocumentStore
	unread error
}

// NewSignInKeeper reads the sign-ins the store kept, if any: a document this build
// cannot parse is left out, and replaced at the next change; one the store refuses
// is left out and left as it is, and Unread says why.
func NewSignInKeeper(store config.DocumentStore) *SignInKeeper {
	k := &SignInKeeper{tokens: make(map[string]string), turns: make(map[string]chan struct{}), store: store}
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

// turn queues an account command for site behind those made for it before: wait
// returns once they have said how they went, so a command acts on the sign-in they
// left and its line follows theirs; said ends the turn once its own line is posted.
func (k *SignInKeeper) turn(site string) (wait, said func()) {
	host := siteHost(site)
	k.mu.Lock()
	before, mine := k.turns[host], make(chan struct{})
	k.turns[host] = mine
	k.mu.Unlock()
	return func() {
		if before != nil {
			<-before
		}
	}, func() { close(mine) }
}

// Set keeps the sign-in for site, replacing one held; with an error, for this run alone.
func (k *SignInKeeper) Set(site, token string) error {
	host := siteHost(site)
	k.mu.Lock()
	k.tokens[host] = token
	k.mu.Unlock()
	return k.update(func(kept map[string]string) { kept[host] = token })
}

// Forget gives up the sign-in this run holds for site and returns it, empty for
// none, for the site to revoke. The store loses it too, unless the error says why
// not; a newer one another run kept since stays.
func (k *SignInKeeper) Forget(site string) (string, error) {
	host := siteHost(site)
	k.mu.Lock()
	token := k.tokens[host]
	delete(k.tokens, host)
	k.mu.Unlock()
	if token == "" {
		return "", nil
	}
	return token, k.update(func(kept map[string]string) {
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
