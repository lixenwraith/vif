package membership

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lixenwraith/auth"
	"github.com/lixenwraith/auth/token"
	lconfig "github.com/lixenwraith/config"
	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

// memoryDoc is a file's one document, which outlives the keeper reading it.
type memoryDoc struct{ doc []byte }

func (m *memoryDoc) Load() ([]byte, error) { return m.doc, nil }
func (m *memoryDoc) Update(edit func([]byte) ([]byte, error)) error {
	doc, err := edit(m.doc)
	if err == nil {
		m.doc = slices.Clone(doc)
	}
	return err
}

// TestASignInIsKeptBySiteAndShownToItsDoors: a sign-in is kept under the site's
// host, however it is cased, which the site's front door, its browser route and its
// origin share, past the keeper's life, over a document this build cannot parse; a
// forgotten one is handed back once, for the site to revoke, and leaves the store.
func TestASignInIsKeptBySiteAndShownToItsDoors(t *testing.T) {
	store := &memoryDoc{doc: []byte("null")}
	k := NewSignInKeeper(store)
	if _, err := k.Set("https://Example.com", "tok"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"vifs://example.com:7777/0123456789abcdef", "wss://example.com/vif/ws/0123456789abcdef", "EXAMPLE.com:7777", "https://example.com"} {
		if got := k.Token(target); got != "tok" {
			t.Fatalf("%s: %q, want the site's sign-in", target, got)
		}
	}
	if got := k.Token("vifs://other.example:7777/abc"); got != "" {
		t.Fatalf("another site was shown %q", got)
	}
	if got := NewSignInKeeper(store).Token("https://example.com"); got != "tok" {
		t.Fatal("the sign-in did not outlive the keeper")
	}
	first, err := k.Forget("https://example.com")
	again, _ := k.Forget("https://example.com")
	if kept := NewSignInKeeper(store).Token("https://example.com"); err != nil || !slices.Equal(first, []string{"tok"}) || again != nil || k.Token("https://example.com") != "" || kept != "" {
		t.Fatalf("a forgotten sign-in is handed back %q, %q (%v) and kept %q; want once, and gone", first, again, err, kept)
	}
	var none *SignInKeeper
	if none.Token("https://example.com") != "" {
		t.Fatal("a run with no keeper dials with a sign-in")
	}
}

// TestSignInsSavedAtOnceKeepBoth: two runs that read the sign-ins as they started
// each change the file, under its lock, at the site they sign in to or out of alone:
// neither erases the other's sign-in, brings back one the other gave up or gives up
// a newer one the other kept, and a run holding none gives up none.
func TestSignInsSavedAtOnceKeepBoth(t *testing.T) {
	file := paths.PrivateFile{Path: filepath.Join(t.TempDir(), "signins.json")}
	if _, err := NewSignInKeeper(file).Set("https://old.example", "old"); err != nil {
		t.Fatal(err)
	}
	one, two := NewSignInKeeper(file), NewSignInKeeper(file)
	_, gone := one.Forget("https://old.example")
	_, first := one.Set("https://one.example", "1")
	_, second := two.Set("https://two.example", "2")
	if err := errors.Join(first, gone, second); err != nil {
		t.Fatal(err)
	}
	kept := NewSignInKeeper(file)
	if got := []string{kept.Token("https://one.example"), kept.Token("https://two.example"), kept.Token("https://old.example")}; !slices.Equal(got, []string{"1", "2", ""}) {
		t.Fatalf("the file keeps %q for one, two and old; want 1, 2 and none", got)
	}
	_, newer := two.Set("https://one.example", "newer")
	_, mine := one.Forget("https://one.example")
	theirs, none := one.Forget("https://two.example")
	if err := errors.Join(newer, mine, none); err != nil || theirs != nil {
		t.Fatalf("a run holding none gave up %q, %v; want none", theirs, err)
	}
	kept = NewSignInKeeper(file)
	if got := []string{kept.Token("https://one.example"), kept.Token("https://two.example")}; !slices.Equal(got, []string{"newer", "2"}) {
		t.Fatalf("the file keeps %q for one and two; want the newer one and two's", got)
	}
	busy := file.Update(func(old []byte) ([]byte, error) {
		_, err := lconfig.FileStore{Path: file.Path, LockWait: 10 * time.Millisecond}.Lock()
		return old, err
	})
	if !errors.Is(busy, lconfig.ErrStoreBusy) {
		t.Fatalf("an edit took the lock it is made under: %v; want ErrStoreBusy", busy)
	}
}

// TestASignInThatCannotBeSavedIsSaid: a sign-in the file cannot keep is held for the
// run; :login's line says so and :logout's that the sign-ins are as they stood, each
// naming the file and why. With no home to keep one in, :logout's line is no alert.
func TestASignInThatCannotBeSavedIsSaid(t *testing.T) {
	site := signInSite(t)
	path := filepath.Join(t.TempDir(), "signins.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	clock := engine.NewManualClock()
	ctx := engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, clock)
	c := Control{m: &Membership{ctx: ctx, wiring: &Wiring{SignIns: NewSignInKeeper(paths.PrivateFile{Path: path})}}}
	nohome := Control{m: &Membership{ctx: ctx, wiring: &Wiring{SignIns: NewSignInKeeper(paths.PrivateFile{})}}}
	_, _ = nohome.m.wiring.SignIns.Set(site, "tok") // held for the run, as its :login leaves it
	for _, step := range []struct {
		do   func() error
		want string
		end  bool // the line ends with want
	}{
		{func() error { return c.Login(site, "alice", "correct horse battery") }, " as alice for this run alone: " + path + ": ", false},
		{func() error { return c.Logout(site) }, "Signed out from 127.0.0.1; sign-ins not changed: " + path + ": ", false},
		{func() error { return nohome.Logout(site) }, "Signed out from 127.0.0.1", true}, // no file was kept to change
	} {
		clock.Step(time.Minute) // past the last line's hold, as a player's next command is
		if err := step.do(); err != nil {
			t.Fatal(err)
		}
		said := func() bool {
			if step.end {
				return strings.HasSuffix(ctx.GetStatusMessage(), step.want)
			}
			return strings.Contains(ctx.GetStatusMessage(), step.want)
		}
		for deadline := time.Now().Add(10 * time.Second); !said(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the line reads %q; want %q in it", ctx.GetStatusMessage(), step.want)
			}
		}
	}
}

// TestASitesAccountCommandsAreSaidInTheOrderTyped: :register, :login and :logout of
// one site typed at once, in every order, holding a sign-in or none, against a site
// and a file that answer the newest request first: each acts once the one before has
// said how it went, so the lines land as typed, the bar shows the last, and the run
// and the file hold what the lines say.
func TestASitesAccountCommandsAreSaidInTheOrderTyped(t *testing.T) {
	commands := []struct {
		do   func(Control) error
		said []string // how its line may start
	}{
		{func(c Control) error { return c.Register(heldURL, "carol", "correct horse battery") }, []string{"Registered ", "Registration at "}},
		{func(c Control) error { return c.Login(heldURL, "carol", "correct horse battery") }, []string{"Signed in to ", "Sign-in to "}},
		{func(c Control) error { return c.Logout(heldURL) }, []string{"Signed out", "Not signed in to "}},
	}
	for _, signedIn := range []string{"", "tok0"} {
		for _, order := range orders(len(commands)) {
			synctest.Test(t, func(t *testing.T) {
				h, c := newHeldAccounts(t, signedIn)
				for _, i := range order {
					if err := commands[i].do(c); err != nil {
						c.m.ctx.SetStatusMessage(err.Error(), parameter.StatusError) // as the command line says it
					}
				}
				h.settle(func(string) (int, bool) { return 0, true })
				var lines []string
				in := signedIn != ""
				posted, _ := c.m.ctx.ConsoleLines(nil)
				for _, l := range posted {
					for range l.Count {
						if !strings.HasPrefix(l.Text, "Asking ") {
							lines = append(lines, l.Text)
						}
					}
					in = strings.HasPrefix(l.Text, "Signed in") || in && !strings.HasPrefix(l.Text, "Signed out") && !strings.HasPrefix(l.Text, "Not signed in")
				}
				typed := len(lines) == len(order)
				for at, i := range order {
					typed = typed && slices.ContainsFunc(commands[i].said, func(said string) bool { return strings.HasPrefix(lines[at], said) })
				}
				held := c.m.wiring.SignIns.Token(heldURL)
				if !typed || c.m.ctx.GetStatusMessage() != lines[len(lines)-1] || in != (held != "") || h.kept() != held {
					t.Fatalf("typed %v holding %q: the lines read %q and the bar %q; the run holds %q and the file %q",
						order, signedIn, lines, c.m.ctx.GetStatusMessage(), held, h.kept())
				}
			})
		}
	}
}

// TestTwoSitesAccountCommandsDoNotWaitOnEachOther: a :login to one site says how it
// went while a :logout of another still waits on that site's answer.
func TestTwoSitesAccountCommandsDoNotWaitOnEachOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, c := newHeldAccounts(t, "tok0", "alice")
		if err := errors.Join(c.Logout(heldURL), c.Login("https://other.example", "alice", "correct horse battery")); err != nil {
			t.Fatal(err)
		}
		h.settle(func(host string) (int, bool) { return 0, host != heldHost })
		if said := c.m.ctx.GetStatusMessage(); said != "Signed in to other.example as alice" {
			t.Errorf("while %s has not answered, the line reads %q; want the other site's sign-in", heldHost, said)
		}
		h.settle(func(string) (int, bool) { return 0, true }) // what still waits ends with the bubble
	})
}

// TestASignOutTheSiteDoesNotTakeSignsOutHere: a :logout the site refuses, or does not
// answer within its timeout, still signs the run out and takes the sign-in out of the
// file, and its line says the site did not revoke it.
func TestASignOutTheSiteDoesNotTakeSignsOutHere(t *testing.T) {
	for _, refused := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			h, c := newHeldAccounts(t, "tok0")
			if err := c.Logout(heldURL); err != nil {
				t.Fatal(err)
			}
			h.settle(func(host string) (int, bool) {
				if host == "" {
					return 0, true // the file's edit
				}
				return http.StatusInternalServerError, refused
			})
			time.Sleep(parameter.NetworkSessionRequestTimeout + time.Second) // on the bubble's clock, past the request's
			synctest.Wait()
			said, held := c.m.ctx.GetStatusMessage(), c.m.wiring.SignIns.Token(heldURL)
			if !strings.HasPrefix(said, "Signed out; "+heldHost+" did not revoke the sign-in: ") || held != "" || h.kept() != "" {
				t.Fatalf("refused %v: the line reads %q; the run holds %q and the file %q", refused, said, held, h.kept())
			}
		})
	}
}

// TestNoSignInIsLeftThatNothingHolds: whatever :login and :logout follow one another,
// with a file that takes its edit or not, the site is left with the sign-ins the run
// and the file hold and no other; a line says when the site did not revoke one.
func TestNoSignInIsLeftThatNothingHolds(t *testing.T) {
	const in, alone, full = "Signed in to " + heldHost + " as alice", " for this run alone: ", "the disk is full"
	type step struct {
		file, site int    // what the file's edit and the revocations are answered
		logout     bool   // or a login
		line       string // the line, whole or as far as its error
	}
	const ok, refused = 0, http.StatusInternalServerError // the route's own answer, or none
	for _, tc := range []struct {
		what   string
		signed string // the sign-in the run and the file start with
		steps  []step
		run    string
		file   string
		live   []string
	}{
		{"a first login", "", []step{{ok, refused, false, in}}, "tok1", "tok1", []string{"tok1"}},
		{"a login over one", "tok0", []step{{ok, ok, false, in}}, "tok1", "tok1", []string{"tok1"}},
		{"one the site did not revoke", "tok0", []step{{ok, refused, false, in + "; " + heldHost + " did not revoke the sign-in it replaces: "}},
			"tok1", "tok1", []string{"tok0", "tok1"}},
		{"one the file did not take", "tok0", []step{{refused, ok, false, in + alone + full}}, "tok1", "tok0", []string{"tok0", "tok1"}},
		{"two the file did not take", "tok0", []step{{refused, ok, false, in + alone + full}, {refused, ok, false, in + alone + full}},
			"tok2", "tok0", []string{"tok0", "tok2"}},
		{"one it took after one it did not", "tok0", []step{{refused, ok, false, in + alone + full}, {ok, ok, false, in}},
			"tok2", "tok2", []string{"tok2"}},
		{"a logout after one it did not", "tok0", []step{{refused, ok, false, in + alone + full}, {ok, ok, true, "Signed out from " + heldHost}},
			"", "", nil},
		{"two with no home for a file", "", []step{{http.StatusNotFound, ok, false, in + alone + paths.ErrNoHome.Error()},
			{http.StatusNotFound, ok, false, in + alone + paths.ErrNoHome.Error()}}, "tok2", "", []string{"tok2"}},
	} {
		synctest.Test(t, func(t *testing.T) {
			h, c := newHeldAccounts(t, tc.signed, "alice")
			for _, s := range tc.steps {
				command := func() error { return c.Login(heldURL, "alice", "correct horse battery") }
				exchange := 2 // a login's two steps come before what it revokes
				if s.logout {
					command, exchange = func() error { return c.Logout(heldURL) }, 0
				}
				if err := command(); err != nil {
					t.Fatal(err)
				}
				asked := 0
				h.settle(func(host string) (int, bool) {
					if host == "" {
						return s.file, true
					}
					if asked++; asked > exchange {
						return s.site, true
					}
					return 0, true
				})
				said := c.m.ctx.GetStatusMessage()
				if whole := !strings.HasSuffix(s.line, ": "); whole && said != s.line || !strings.HasPrefix(said, s.line) {
					t.Errorf("%s: the line reads %q, want %q", tc.what, said, s.line)
				}
			}
			var live []string
			for signIn := range h.live {
				live = append(live, h.called(signIn))
			}
			slices.Sort(live)
			held, kept := h.called(c.m.wiring.SignIns.Token(heldURL)), h.called(h.kept())
			if held != tc.run || kept != tc.file || !slices.Equal(live, tc.live) {
				t.Errorf("%s: the run holds %q, the file %q and the site %q; want %q, %q and %q", tc.what, held, kept, live, tc.run, tc.file, tc.live)
			}
		})
	}
}

// orders are every order of n things, by index.
func orders(n int) [][]int {
	if n == 0 {
		return [][]int{nil}
	}
	var all [][]int
	for _, o := range orders(n - 1) {
		for at := range n {
			all = append(all, slices.Insert(slices.Clone(o), at, n-1))
		}
	}
	return all
}

const heldURL, heldHost = "https://held.example", "held.example"

// heldAccounts is a site's account service on http.DefaultTransport and the sign-ins
// file, both in memory: each request and edit waits until settle answers it, then
// acts as the identity service and the file do. An edit answered 404 has no home to
// keep the file in, and one answered other than 0 fails.
type heldAccounts struct {
	mu      sync.Mutex
	waiting []*held
	scram   *auth.ScramServer
	live    map[string]bool // the tokens the site minted and has not revoked
	minted  []string        // every token it minted, in order
	doc     []byte
}

// held is a request to host, or an edit ("" for host), waiting for its answer: a
// status, 0 for the route's own; buffered, so one given up drops it.
type held struct {
	host   string
	answer chan int
}

// newHeldAccounts is a run whose account commands reach a heldAccounts, which knows
// the names and holds the sign-in signedIn where it is not empty.
func newHeldAccounts(t *testing.T, signedIn string, names ...string) (*heldAccounts, Control) {
	h := &heldAccounts{scram: accounts(t, names...), live: make(map[string]bool), doc: []byte("null")}
	if signedIn != "" {
		h.live[signedIn], h.doc = true, []byte(`{"`+heldHost+`":"`+signedIn+`"}`)
	}
	plain := http.DefaultTransport
	http.DefaultTransport = h
	t.Cleanup(func() { http.DefaultTransport = plain })
	ctx := engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, engine.NewManualClock())
	return h, Control{m: &Membership{ctx: ctx, wiring: &Wiring{SignIns: NewSignInKeeper(h)}}}
}

// wait holds a request to host, or an edit, until settle answers it or done closes.
func (h *heldAccounts) wait(host string, done <-chan struct{}) (int, bool) {
	w := &held{host: host, answer: make(chan int, 1)}
	h.mu.Lock()
	h.waiting = append(h.waiting, w)
	h.mu.Unlock()
	select {
	case status := <-w.answer:
		return status, true
	case <-done:
		h.mu.Lock()
		h.waiting = slices.DeleteFunc(h.waiting, func(o *held) bool { return o == w })
		h.mu.Unlock()
		return 0, false
	}
}

// settle answers what waits, newest first, as answer says (false leaves it waiting),
// until nothing it answers is left once every other goroutine has stopped.
func (h *heldAccounts) settle(answer func(host string) (int, bool)) {
	for {
		synctest.Wait()
		var next *held
		status := 0
		h.mu.Lock()
		for i := len(h.waiting) - 1; i >= 0 && next == nil; i-- {
			if s, ok := answer(h.waiting[i].host); ok {
				next, status = h.waiting[i], s
				h.waiting = slices.Delete(h.waiting, i, i+1)
			}
		}
		h.mu.Unlock()
		if next == nil {
			return
		}
		next.answer <- status
	}
}

// called names a sign-in as the tests do: tok1 the first the site minted, tok2 the
// next, and one it did not mint as it is.
func (h *heldAccounts) called(signIn string) string {
	if at := slices.Index(h.minted, signIn); at >= 0 {
		return "tok" + strconv.Itoa(at+1)
	}
	return signIn
}

// kept is the sign-in the file holds for heldHost.
func (h *heldAccounts) kept() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return signIns(h.doc)[heldHost]
}

func (h *heldAccounts) Load() ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.doc, nil
}

func (h *heldAccounts) Update(edit func(old []byte) ([]byte, error)) error {
	switch status, _ := h.wait("", nil); status {
	case 0:
	case http.StatusNotFound:
		return paths.ErrNoHome
	default:
		return errors.New("the disk is full")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	doc, err := edit(h.doc)
	if err == nil {
		h.doc = doc
	}
	return err
}

func (h *heldAccounts) RoundTrip(r *http.Request) (*http.Response, error) {
	var step struct {
		Credential  map[string]any           `json:"credential"`
		ClientFirst *auth.ClientFirstRequest `json:"client_first"`
		Proof       *auth.ClientFinalRequest `json:"proof"`
	}
	_ = json.NewDecoder(r.Body).Decode(&step)
	status, ok := h.wait(r.URL.Hostname(), r.Context().Done())
	if !ok {
		return nil, r.Context().Err()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var body any
	switch bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); {
	case status != 0:
	case path.Base(r.URL.Path) == "register":
		cred, err := auth.ImportCredential(step.Credential)
		if err == nil {
			err = h.scram.AddCredential(cred)
		}
		if status = http.StatusCreated; err != nil {
			status = http.StatusBadRequest
		}
	case step.ClientFirst != nil:
		challenge, _ := h.scram.ProcessClientFirstMessage(step.ClientFirst.Username, step.ClientFirst.ClientNonce)
		status, body = http.StatusOK, map[string]any{"challenge": challenge}
	case step.Proof != nil:
		final, err := h.scram.ProcessClientFinalMessage(step.Proof.FullNonce, step.Proof.ClientProof)
		if status = http.StatusUnauthorized; err == nil {
			minted, _ := token.New()
			h.minted = append(h.minted, minted)
			h.live[minted], status, body = true, http.StatusOK, map[string]any{"final": final, "token": minted}
		}
	case h.live[bearer]:
		delete(h.live, bearer)
		status = http.StatusNoContent
	default:
		status = http.StatusUnauthorized
	}
	raw, _ := json.Marshal(body)
	return &http.Response{StatusCode: status, Status: strconv.Itoa(status) + " " + http.StatusText(status),
		Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
}

// signInSite is a site's account service that knows alice, as siteapi's account test
// has it: a login runs the library's exchange and answers a token; a logout is no
// error.
func signInSite(t *testing.T) string {
	scram := accounts(t, "alice")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /vif/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var step struct {
			ClientFirst *auth.ClientFirstRequest `json:"client_first"`
			Proof       *auth.ClientFinalRequest `json:"proof"`
		}
		_ = json.NewDecoder(r.Body).Decode(&step)
		if step.ClientFirst != nil {
			challenge, _ := scram.ProcessClientFirstMessage(step.ClientFirst.Username, step.ClientFirst.ClientNonce)
			_ = json.NewEncoder(w).Encode(map[string]any{"challenge": challenge})
			return
		}
		final, _ := scram.ProcessClientFinalMessage(step.Proof.FullNonce, step.Proof.ClientProof)
		issued, _ := token.New()
		_ = json.NewEncoder(w).Encode(map[string]any{"final": final, "token": issued})
	})
	mux.HandleFunc("POST /vif/api/auth/logout", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	site, plain := httptest.NewTLSServer(mux), http.DefaultTransport
	http.DefaultTransport = site.Client().Transport // the run's requests trust it
	t.Cleanup(func() { http.DefaultTransport = plain; site.Close() })
	return site.URL
}

// accounts is a site's SCRAM server knowing names, each with the password both
// account doubles take, at the site's pinned cost.
func accounts(t *testing.T, names ...string) *auth.ScramServer {
	scram := auth.NewScramServer()
	t.Cleanup(scram.Stop)
	for _, name := range names {
		cred, err := auth.NewCredential(name, "correct horse battery", auth.WithCost(auth.Cost{
			Time: parameter.SiteArgonTime, Memory: parameter.SiteArgonMemory, Threads: parameter.SiteArgonThreads}))
		if err == nil {
			err = scram.AddCredential(cred)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return scram
}

// TestTheSignInsFileIsPrivate: the sign-ins are written 0600 in a state directory
// made 0700, and a file others than its owner may read or write is neither read nor
// written, the keeper's start saying why as a save does: its mode, or the system's
// refusal of one its owner may not open.
func TestTheSignInsFileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows' files keep no such modes")
	}
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("HOME", state)
	file := paths.PrivateFile{Path: paths.SignInsFile()}
	if _, err := NewSignInKeeper(file).Set("https://example.com", "tok"); err != nil {
		t.Fatal(err)
	}
	for at, want := range map[string]fs.FileMode{filepath.Dir(file.Path): 0o700, file.Path: 0o600} {
		if info, err := os.Stat(at); err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s is %v, %v; want %v", at, info.Mode().Perm(), err, want)
		}
	}
	for _, mode := range []fs.FileMode{0o644, 0o620, 0o044} {
		if err := os.Chmod(file.Path, mode); err != nil {
			t.Fatal(err)
		}
		refused := func(err error) bool { // only root opens the last to judge its mode
			return errors.Is(err, lconfig.ErrFileMode) || mode&0o400 == 0 && errors.Is(err, fs.ErrPermission)
		}
		k := NewSignInKeeper(file)
		_, err := k.Set("https://other.example", "other")
		doc, _ := os.ReadFile(file.Path)
		if k.Token("https://example.com") != "" || !refused(k.Unread()) || !refused(err) || strings.Contains(string(doc), "other") {
			t.Fatalf("a file %v is read for %q (%v) and written with %v: %s; want both refused", mode, k.Token("https://example.com"), k.Unread(), err, doc)
		}
	}
}

// TestAnAccountCommandTakesAnHTTPSSiteAlone: an http:// site is refused at once by
// :register, :login and :logout, and the sign-in its host's https site holds is
// neither forgotten nor sent there. A link's host is its https site, an IPv6 address
// in the brackets a URL gives one.
func TestAnAccountCommandTakesAnHTTPSSiteAlone(t *testing.T) {
	k := NewSignInKeeper(&memoryDoc{doc: []byte("null")})
	if _, err := k.Set("https://example.com", "tok"); err != nil {
		t.Fatal(err)
	}
	ctx := engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, engine.NewManualClock())
	c := Control{m: &Membership{ctx: ctx, wiring: &Wiring{SignIns: k}}}
	for name, err := range map[string]error{
		":register": c.Register("http://example.com", "alice", "correct horse battery"),
		":login":    c.Login("http://example.com", "alice", "correct horse battery"),
		":logout":   c.Logout("http://example.com"),
	} {
		if err == nil {
			t.Errorf("%s http://example.com was taken", name)
		}
	}
	if got := k.Token("https://example.com"); got != "tok" {
		t.Fatalf("the https site's sign-in reads %q after them", got)
	}
	for link, want := range map[string]string{"vifs://example.com:7777/0123": "https://example.com", "[2001:db8::1]:7777": "https://[2001:db8::1]"} {
		if site, err := accountSite(link); err != nil || site != want {
			t.Errorf("%s names the site %q, %v; want %q", link, site, err, want)
		}
	}
	if site, err := accountSite(":7777"); err == nil {
		t.Errorf("an address with no host names the site %q", site)
	}
}

// TestJoiningKeepsTheSecureScheme: a vifs:// link joins under TLS, so the address a
// run dials keeps the scheme that says so; a plain link and a wss one are as given.
func TestJoiningKeepsTheSecureScheme(t *testing.T) {
	var base config.Membership
	for target, want := range map[string]string{
		"vifs://example.com:7777/0123456789abcdef":  "vifs://example.com:7777",
		"vif://example.com:7777/0123456789abcdef":   "example.com:7777",
		"wss://example.com/vif/ws/0123456789abcdef": "wss://example.com/vif/ws/0123456789abcdef",
	} {
		s, err := Joining(base, target, "")
		if err != nil || s.JoinAddress != want {
			t.Fatalf("%s: %q %v, want %q", target, s.JoinAddress, err, want)
		}
	}
}

// TestARejoinTakesACandidatesDoorAsAJoinDoes: a candidate's door is dialed by the name
// its link carries, or the session's own at a bare address, and a phrase is asked of it
// where one was given for the join, never for a phrase the run holds for doors of its own.
// The pin its site gave holds and the keys kept of the phrase serve: the session is the
// one it joined.
func TestARejoinTakesACandidatesDoorAsAJoinDoes(t *testing.T) {
	joined := config.Membership{JoinAddress: "example.com:7777", SessionName: "arena", Passphrase: "door-phrase-one",
		PhraseKeys: network.NewPhraseKeys(), DoorPin: link.DoorPin{Addr: "vifs://router.example:7777"}}
	for _, joined.PassphraseForJoin = range []bool{false, true} {
		for door, want := range map[string][2]string{
			"vifs://router.example:7777/0123456789abcdef": {"vifs://router.example:7777", "0123456789abcdef"},
			"192.0.2.7:7777": {"192.0.2.7:7777", "arena"},
		} {
			s, err := rejoining(joined, door)
			if err != nil || [2]string{s.JoinAddress, s.SessionName} != want ||
				s.PassphraseForJoin != joined.PassphraseForJoin || s.Passphrase != joined.Passphrase ||
				s.PhraseKeys != joined.PhraseKeys || s.DoorPin != joined.DoorPin {
				t.Errorf("%s: %+v, %v; want %q dialed by the name %q, a phrase asked %t", door, s, err, want[0], want[1], joined.PassphraseForJoin)
			}
		}
	}
}
