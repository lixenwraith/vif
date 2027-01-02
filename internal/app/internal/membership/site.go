package membership

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/lixenwraith/vif/internal/core"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	"github.com/lixenwraith/vif/internal/siteapi"
	link "github.com/lixenwraith/vif/pkg/network"
)

// Register, Login and Logout run a site's account exchange in the background: the
// KDF and the requests take seconds the world lock cannot wait, so the status line
// says how it went. A native run keeps the sign-in for the site's front door; a page
// asks for the cookie its browser keeps, and the router reads it on the upgrade.
func (c Control) Register(site, name, password string) error {
	return c.account(site, func(site string) (string, parameter.StatusKind) {
		if err := siteapi.Register(site, name, password, parameter.NetworkSessionRequestTimeout); err != nil {
			return "Registration at " + siteHost(site) + " failed: " + err.Error(), parameter.StatusError
		}
		return "Registered " + name + " at " + siteHost(site) + "; :login signs in", parameter.StatusNotice
	})
}

func (c Control) Login(site, name, password string) error {
	cookie := !paths.ExternalFiles()
	return c.account(site, func(site string) (string, parameter.StatusKind) {
		token, err := siteapi.SignIn(site, name, password, deviceName(), cookie, parameter.NetworkSessionRequestTimeout)
		if err != nil {
			return "Sign-in to " + siteHost(site) + " failed: " + err.Error(), parameter.StatusError
		}
		said, kind := "Signed in to "+siteHost(site)+" as "+name, parameter.StatusNotice
		if cookie { // the site ends the sign-in its cookie takes the place of
			return said, kind
		}
		replaced, unkept := c.m.wiring.SignIns.Set(site, token)
		if unkept != nil {
			said, kind = said+" for this run alone: "+unkept.Error(), parameter.StatusError
		}
		if err := revoke(site, replaced); err != nil {
			said, kind = said+"; "+siteHost(site)+" did not revoke the sign-in it replaces: "+err.Error(), parameter.StatusError
		}
		return said, kind
	})
}

// Logout signs the run out even when the site cannot revoke the sign-in, which its
// line then says: the token leaves this machine either way.
func (c Control) Logout(site string) error {
	return c.account(site, func(site string) (string, parameter.StatusKind) {
		tokens, unkept := c.m.wiring.SignIns.Forget(site)
		if len(tokens) == 0 {
			if paths.ExternalFiles() {
				return "Not signed in to " + siteHost(site), parameter.StatusError
			}
			tokens = []string{""} // a page's is its cookie
		}
		said, kind := "Signed out from "+siteHost(site), parameter.StatusNotice
		if err := revoke(site, tokens); err != nil {
			said, kind = "Signed out; "+siteHost(site)+" did not revoke the sign-in: "+err.Error(), parameter.StatusError
		}
		if unkept != nil && !errors.Is(unkept, paths.ErrNoHome) { // none was kept to change
			said, kind = said+"; sign-ins not changed: "+unkept.Error(), parameter.StatusError
		}
		return said, kind
	})
}

// revoke has site end each of the sign-ins, and says why the first it kept was.
func revoke(site string, tokens []string) (kept error) {
	for _, token := range tokens {
		if err := siteapi.SignOut(site, token, parameter.NetworkSessionRequestTimeout); kept == nil {
			kept = err
		}
	}
	return kept
}

// account runs exchange for target's site in the command's turn, once the site's
// commands made before it have said how they went, and posts the line it returns.
// "Asking" is posted before the goroutine starts, so it comes before that line.
func (c Control) account(target string, exchange func(site string) (string, parameter.StatusKind)) error {
	site, err := accountSite(target)
	if err != nil {
		return err
	}
	wait, said := c.m.wiring.SignIns.turn(site)
	c.m.ctx.SetStatusMessage("Asking "+siteHost(site)+"...", parameter.StatusNotice)
	go func() {
		defer said()
		wait()
		c.m.ctx.SetStatusMessage(exchange(site))
	}()
	return nil
}

// accountSite is the site an account command names, as an https origin: a bare
// host is one, and a link to one of its sessions names it too. An http:// one is
// none: a sign-in is kept by host, and would go to it in the clear.
func accountSite(target string) (string, error) {
	e, err := link.ParseEndpoint(target)
	if err != nil {
		return "", err
	}
	switch host := siteHost(target); {
	case e.Scheme == link.SchemeSite && strings.HasPrefix(e.Addr, "https://"):
		return e.Addr, nil
	case e.Scheme != link.SchemeSite && strings.Contains(host, ":"):
		return "https://[" + host + "]", nil // an IPv6 address
	case e.Scheme != link.SchemeSite && !e.Hostless():
		return "https://" + host, nil
	}
	return "", errors.New("a site is an https:// origin or its host")
}

// deviceName is what a sign-in is listed under among the account's: this machine's.
func deviceName() string {
	if name, err := os.Hostname(); err == nil && name != "" {
		return name
	}
	return "vif"
}

func (c Control) RequestSession(site string, players, bots int, scenario string) error {
	e, err := link.ParseEndpoint(site)
	if err != nil {
		return err
	}
	if e.Scheme != link.SchemeSite {
		return errors.New("router site must be an http:// or https:// URL")
	}
	if players < 0 || players > parameter.MaxPlayers {
		return fmt.Errorf("players must be 0 (server default) or 1..%d", parameter.MaxPlayers)
	}
	if bots < 0 || bots >= parameter.MaxPlayers {
		return fmt.Errorf("bots must be 0..%d, beside at least one player", parameter.MaxPlayers-1)
	}
	return c.m.joinSessionLocked(site, "", players, bots, scenario, nil)
}

func (c Control) SiteScenarios(site string) ([]siteapi.SiteScenario, string) {
	return c.m.sites.list(site)
}
func (c Control) AskSiteScenarios(site string) { c.m.sites.ask(site) }

// siteLists keeps what each site lists a requested session may play, asked for when a
// player opens a request, for the menu to offer once it arrives
type siteLists struct {
	mu    sync.Mutex
	sites map[string]*siteList
}

type siteList struct {
	names  []siteapi.SiteScenario
	err    error
	at     time.Time // the last answer's, zero before the first
	asking bool
}

// ask fetches site's list off the lock, unless an answer of SiteListFresh stands or
// a fetch is under way; a site that is no http(s) origin is never asked
func (l *siteLists) ask(site string) {
	if e, err := link.ParseEndpoint(site); err != nil || e.Scheme != link.SchemeSite {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sites == nil {
		l.sites = map[string]*siteList{}
	}
	s := l.sites[site]
	if s == nil {
		s = &siteList{}
		l.sites[site] = s
	}
	if s.asking || !s.at.IsZero() && time.Since(s.at) < parameter.SiteListFresh { // [wall]
		return
	}
	s.asking = true
	core.Go(func() {
		names, err := siteapi.SiteScenarios(site)
		l.mu.Lock()
		defer l.mu.Unlock()
		s.at, s.asking = time.Now(), false // [wall]
		if s.err = err; err == nil {
			s.names = names
		}
	})
}

// list is site's list as it last came, and what to say while there is none
func (l *siteLists) list(site string) ([]siteapi.SiteScenario, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch s := l.sites[site]; {
	case s == nil:
		return nil, ""
	case len(s.names) > 0:
		return s.names, ""
	case s.asking:
		return nil, "Asking " + site + " what it offers..."
	case s.err != nil:
		return nil, "No list from " + site + ": " + s.err.Error()
	}
	return nil, "No scenario listed by " + site
}
