package siteapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/auth/token"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/pkg/fetch"
	link "github.com/lixenwraith/vif/pkg/network"
)

// A site's account service, reached at its /vif/api/auth/ routes through the
// router: registration sends the credential this process derives, so the password
// never leaves it; a sign-in is the site's two-step SCRAM exchange, which ends in
// the token a dial shows the site's front door over TLS (Config.SignIn).
const (
	authRoute     = "/vif/api/auth/"
	accountReply  = 16 << 10
	accountDevice = 64
)

// The site stores a name in lowercase and keys the SCRAM credential by that exact
// spelling, so both exchanges spell it the same way, and a name the site would
// refuse is refused here before any KDF runs.
var accountNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func accountName(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !accountNamePattern.MatchString(name) {
		return "", errors.New("an account name is 1 to 32 of a-z, 0-9, _ and -, starting with a letter")
	}
	return name, nil
}

// Register creates an account at site for name: the credential is derived here at
// the site's pinned cost, and holds the salt and the two keys
// alone (auth.Credential.Export).
func Register(site, name, password string, timeout time.Duration) error {
	name, err := accountName(name)
	if err != nil {
		return err
	}
	cred, err := auth.NewCredential(name, password, auth.WithCost(auth.Cost{
		Time: parameter.SiteArgonTime, Memory: parameter.SiteArgonMemory, Threads: parameter.SiteArgonThreads}))
	debug.FreeOSMemory()
	if err != nil {
		return err
	}
	var reply struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	body := map[string]any{"name": name, "credential": cred.Export()}
	return post(site+authRoute+"register", body, "", fetch.StatusCreated, &reply, timeout)
}

// SignIn runs the site's two-step login as name and returns the sign-in token for
// device; cookie asks the site to set it on this origin instead, for a page whose
// browser keeps it, and returns none. The KDF runs once, at the cost the site names
// within the site's pinned cost and twice it (auth.WithMinArgonCost).
func SignIn(site, name, password, device string, cookie bool, timeout time.Duration) (string, error) {
	if len(device) > accountDevice {
		device = device[:accountDevice]
	}
	if device == "" {
		device = "vif"
	}
	name, err := accountName(name)
	if err != nil {
		return "", err
	}
	client := auth.NewScramClient(name, password, auth.WithMinArgonCost(parameter.SiteArgonTime, parameter.SiteArgonMemory))
	first, err := client.StartAuthentication()
	if err != nil {
		return "", err
	}
	var challenge struct {
		Challenge *auth.ServerFirstMessage `json:"challenge"`
	}
	if err := post(site+authRoute+"login", map[string]any{"client_first": first}, "", fetch.StatusOK, &challenge, timeout); err != nil {
		return "", err
	}
	if challenge.Challenge == nil {
		return "", errors.New("the site answered no challenge")
	}
	proof, err := client.ProcessServerFirstMessage(*challenge.Challenge)
	debug.FreeOSMemory()
	if err != nil {
		return "", err
	}
	step := map[string]any{"proof": proof, "device": device}
	if cookie {
		step["session"] = "cookie"
	}
	var final struct {
		Final *auth.ServerFinalMessage `json:"final"`
		Token string                   `json:"token"`
	}
	if err := post(site+authRoute+"login", step, "", fetch.StatusOK, &final, timeout); err != nil {
		if errors.Is(err, errUnauthorized) { // a wrong password, an unknown or a disabled name alike
			err = errors.New("the site refused this name and password")
		}
		return "", err
	}
	if final.Final == nil || client.VerifyServerFinalMessage(*final.Final) != nil {
		return "", errors.New("the site did not prove it holds the account")
	}
	if cookie {
		return "", nil
	}
	if !token.Valid(final.Token) { // it is kept, and shown in a header, as it stands
		return "", errors.New("the site answered no sign-in")
	}
	return final.Token, nil
}

// SignOut revokes token at site; one the site no longer knows is no error.
func SignOut(site, token string, timeout time.Duration) error {
	err := post(site+authRoute+"logout", nil, token, fetch.StatusNoContent, nil, timeout)
	if err != nil && errors.Is(err, errUnauthorized) {
		return nil
	}
	return err
}

var errUnauthorized = errors.New("the site does not know this sign-in")

// post sends one JSON request and reads the answer into reply, or the site's
// refusal into an error; token rides as the bearer where given.
func post(url string, body any, token string, want int, reply any, timeout time.Duration) error {
	req := fetch.Request{Method: "POST", URL: url, Header: map[string]string{}}
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		req.Body, req.Header["Content-Type"] = raw, "application/json"
	}
	if token != "" {
		req.Header["Authorization"] = "Bearer " + token
	}
	answer, err := fetch.Do(req, accountReply, timeout)
	if err != nil {
		return link.PlainFailure(err)
	}
	if answer.Code != want {
		var refusal struct {
			Error struct{ Message string } `json:"error"`
		}
		if answer.Code == fetch.StatusUnauthorized {
			return errUnauthorized
		}
		err := json.Unmarshal(answer.Body, &refusal)
		if reason := link.PlainLine(refusal.Error.Message, link.PlainLineMax); err == nil && reason != "" {
			return errors.New(reason)
		}
		return fmt.Errorf("the site answered %s", answer.Status)
	}
	if reply != nil && len(answer.Body) > 0 {
		if err := json.Unmarshal(answer.Body, reply); err != nil {
			return link.PlainFailure(err)
		}
	}
	return nil
}
