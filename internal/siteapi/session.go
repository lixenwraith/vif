// Package siteapi speaks to a site's HTTP API at /vif/api, which its router answers:
// it asks for a session and for what the site offers one to play, finds the other
// routes to the session of a link, and registers an account and signs in and out.
package siteapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/fetch"
	link "github.com/lixenwraith/vif/pkg/network"
)

// RequestSession asks site's router for a new session and returns the link this build
// joins it by, with the pin of its front door where the site named one. players, bots
// (the session's own) and scenario choose from what the site advertises, zero for its
// defaults; a refusal is its message. signIn, the process's sign-in there, is shown to an
// https site alone, so it budgets the account, not the address.
func RequestSession(site string, players, bots int, scenario, signIn string) (target string, pin link.DoorPin, err error) {
	req, err := siteRequest(site, players, bots, scenario, signIn)
	if err != nil {
		return "", pin, err
	}
	answer, err := fetch.Do(req, siteReplyBytes, parameter.NetworkSessionRequestTimeout)
	if err != nil {
		return "", pin, link.PlainFailure(err)
	}
	var reply struct {
		siteSession
		Error struct{ Message string }
	}
	decoded := json.NewDecoder(bytes.NewReader(answer.Body)).Decode(&reply) == nil
	if answer.Code != fetch.StatusCreated {
		if reason := link.PlainLine(reply.Error.Message, link.PlainLineMax); decoded && reason != "" {
			return "", pin, errors.New(reason)
		}
		return "", pin, fmt.Errorf("%s answered %s", site, answer.Status)
	}
	links := sessionLinks(reply.JoinTarget, reply.WSURL)
	if len(links) == 0 {
		return "", pin, fmt.Errorf("%s created a session this build has no route to", site)
	}
	if links[0] == reply.JoinTarget {
		pin, err = link.PinDoor(site, links[0], reply.DoorFingerprint)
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
func SiteScenarios(site string) ([]SiteScenario, error) {
	answer, err := fetch.Do(fetch.Request{URL: site + "/vif/api/sessions"}, siteReplyBytes, parameter.NetworkSiteListTimeout)
	if err != nil {
		return nil, link.PlainFailure(err)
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
		return nil, link.PlainFailure(fmt.Errorf("%s listed nothing this build reads: %w", site, err))
	}
	out := make([]SiteScenario, len(reply.Limits.Scenarios))
	for i, name := range reply.Limits.Scenarios {
		out[i] = SiteScenario{Name: link.PlainLine(name, link.PlainLineMax), Description: link.PlainLine(reply.Limits.Descriptions[name], link.PlainLineMax)}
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
	if link.DialsTCP {
		links = []string{joinTarget, wsURL}
	}
	return slices.DeleteFunc(links, func(route string) bool {
		e, err := link.ParseEndpoint(route)
		return err != nil || e.Scheme == link.SchemeSite || e.Hostless()
	})
}

// siteSession is a session as its site describes it: the links each client takes,
// and the fingerprint of the front door's certificate where the router made one,
// which pins that door alone (link.DoorPin).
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
	e, _ := link.ParseEndpoint(addr) // a vifs:// door's host:port, which no split takes whole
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
