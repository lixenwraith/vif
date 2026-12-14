package membership

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/auth"
	lconfig "github.com/lixenwraith/config"
	"github.com/lixenwraith/vif/internal/app/internal/config"
	"github.com/lixenwraith/vif/internal/engine"
	"github.com/lixenwraith/vif/internal/parameter"
	"github.com/lixenwraith/vif/internal/paths"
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
// host, which the site's front door, its browser route and its origin share, past
// the keeper's life, over a document this build cannot parse; a forgotten one is
// handed back once for the site to revoke, though the store holds it until Unkeep.
func TestASignInIsKeptBySiteAndShownToItsDoors(t *testing.T) {
	store := &memoryDoc{doc: []byte("null")}
	k := NewSignInKeeper(store)
	if err := k.Set("https://example.com", "tok"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"vifs://example.com:7777/0123456789abcdef", "wss://example.com/vif/ws/0123456789abcdef", "example.com:7777", "https://example.com"} {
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
	first, done := k.Forget("https://example.com")
	again, _ := k.Forget("https://example.com")
	err := k.Unkeep("https://example.com", first)
	done()
	if last, _ := k.Forget("https://example.com"); err != nil || first != "tok" || again != "" || last != "" || k.Token("https://example.com") != "" {
		t.Fatalf("a forgotten sign-in is handed back %q, %q, %q (%v); want once", first, again, last, err)
	}
	var none *SignInKeeper
	if none.Token("https://example.com") != "" {
		t.Fatal("a run with no keeper dials with a sign-in")
	}
}

// TestSignInsSavedAtOnceKeepBoth: two runs that read the sign-ins as they started
// each change the file, under its lock, at the site they sign in to or out of alone:
// neither erases the other's sign-in, brings back one the other gave up or gives up
// a newer one the other kept, and a run holding none gives up the one the file holds.
func TestSignInsSavedAtOnceKeepBoth(t *testing.T) {
	file := paths.PrivateFile{Path: filepath.Join(t.TempDir(), "signins.json")}
	if err := NewSignInKeeper(file).Set("https://old.example", "old"); err != nil {
		t.Fatal(err)
	}
	one, two := NewSignInKeeper(file), NewSignInKeeper(file)
	given, _ := one.Forget("https://old.example")
	gone := one.Unkeep("https://old.example", given)
	if err := errors.Join(one.Set("https://one.example", "1"), gone, two.Set("https://two.example", "2")); err != nil {
		t.Fatal(err)
	}
	kept := NewSignInKeeper(file)
	if got := []string{kept.Token("https://one.example"), kept.Token("https://two.example"), kept.Token("https://old.example")}; !slices.Equal(got, []string{"1", "2", ""}) {
		t.Fatalf("the file keeps %q for one, two and old; want 1, 2 and none", got)
	}
	newer := two.Set("https://one.example", "newer")
	mine, _ := one.Forget("https://one.example")
	theirs, _ := one.Forget("https://two.example")
	if err := errors.Join(newer, one.Unkeep("https://one.example", mine), one.Unkeep("https://two.example", theirs)); err != nil || theirs != "2" {
		t.Fatalf("a run holding none gave up %q, %v; want the file's", theirs, err)
	}
	kept = NewSignInKeeper(file)
	if got := []string{kept.Token("https://one.example"), kept.Token("https://two.example")}; !slices.Equal(got, []string{"newer", ""}) {
		t.Fatalf("the file keeps %q for one and two; want the newer one and none", got)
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
// run; :login's line says so and :logout's that the file is as it stood, each naming
// the file and why, an os error on it by its reason alone.
func TestASignInThatCannotBeSavedIsSaid(t *testing.T) {
	site := signInSite(t, nil)
	path := filepath.Join(t.TempDir(), "signins.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	clock := engine.NewManualClock()
	ctx := engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, clock)
	c := Control{m: &Membership{ctx: ctx, wiring: &Wiring{SignIns: NewSignInKeeper(paths.PrivateFile{Path: path})}}}
	nohome := Control{m: &Membership{ctx: ctx, wiring: &Wiring{SignIns: NewSignInKeeper(paths.PrivateFile{})}}}
	for _, step := range []struct {
		do   func() error
		want string
		end  bool // the line ends with want
	}{
		{func() error { return c.Login(site, "alice", "correct horse battery") }, " as alice for this run alone: " + path + ": ", false},
		{func() error { return c.Logout(site) }, "Signed out from 127.0.0.1; " + path + " not changed: ", false},
		{func() error { return nohome.Login(site, "alice", "correct horse battery") }, " for this run alone: no home directory to keep it in", true},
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
	long := filepath.Join(t.TempDir(), strings.Repeat("s", 300))
	if err := NewSignInKeeper(paths.PrivateFile{Path: long}).Set(site, "tok"); err == nil || strings.Count(err.Error(), long) != 1 {
		t.Fatalf("an os error on the file says %v; want the file named once, by the reason alone", err)
	}
}

// TestASignInIsSaidAfterTheSignOutBeforeIt: a :login's line comes after that of a
// :logout of the same site made before it, however long that one's request takes.
func TestASignInIsSaidAfterTheSignOutBeforeIt(t *testing.T) {
	answer := make(chan struct{})
	site := signInSite(t, answer)
	k := NewSignInKeeper(paths.PrivateFile{Path: filepath.Join(t.TempDir(), "signins.json")})
	ctx := engine.NewGameContextWithClock(engine.NewWorld(), 80, 24, engine.NewManualClock())
	c := Control{m: &Membership{ctx: ctx, wiring: &Wiring{SignIns: k}}}
	if err := errors.Join(k.Set(site, "old"), c.Logout(site), c.Login(site, "alice", "correct horse battery")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); k.Token(site) == "" && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // for a line that does not wait to be posted
	close(answer)
	var said []string
	for deadline := time.Now().Add(10 * time.Second); len(said) < 2 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		lines, _ := ctx.ConsoleLines(nil)
		said = said[:0]
		for _, l := range lines {
			said = append(said, l.Text)
		}
	}
	if len(said) != 2 || !strings.HasPrefix(said[0], "Signed out") || !strings.HasPrefix(said[1], "Signed in") {
		t.Fatalf("the lines read %q; want the sign-out's, then the sign-in's", said)
	}
}

// signInSite is a site's account service that knows alice, as network's account test
// has it: a login runs the library's exchange and answers a token; a logout is no
// error, once answer is closed where there is one.
func signInSite(t *testing.T, answer <-chan struct{}) string {
	scram := auth.NewScramServer()
	t.Cleanup(scram.Stop)
	cred, err := auth.NewCredential("alice", "correct horse battery", auth.WithCost(auth.Cost{
		Time: parameter.SiteArgonTime, Memory: parameter.SiteArgonMemory, Threads: parameter.SiteArgonThreads}))
	if err == nil {
		err = scram.AddCredential(cred)
	}
	if err != nil {
		t.Fatal(err)
	}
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
		_ = json.NewEncoder(w).Encode(map[string]any{"final": final, "token": "tok"})
	})
	mux.HandleFunc("POST /vif/api/auth/logout", func(w http.ResponseWriter, _ *http.Request) {
		if answer != nil {
			<-answer
		}
		w.WriteHeader(http.StatusNoContent)
	})
	site, plain := httptest.NewTLSServer(mux), http.DefaultTransport
	http.DefaultTransport = site.Client().Transport // the run's requests trust it
	t.Cleanup(func() { http.DefaultTransport = plain; site.Close() })
	return site.URL
}

// TestTheSignInsFileIsPrivate: the sign-ins are written 0600 in a state directory
// made 0700, and a file others than its owner may read or write is neither read nor
// written, the keeper's start saying why as a save does, whoever may read it.
func TestTheSignInsFileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows' files keep no such modes")
	}
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("HOME", state)
	file := paths.PrivateFile{Path: paths.SignInsFile()}
	if err := NewSignInKeeper(file).Set("https://example.com", "tok"); err != nil {
		t.Fatal(err)
	}
	for at, want := range map[string]fs.FileMode{filepath.Dir(file.Path): 0o700, file.Path: 0o600} {
		if info, err := os.Stat(at); err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s is %v, %v; want %v", at, info.Mode().Perm(), err, want)
		}
	}
	refused := func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "group or others may read or write")
	}
	for _, mode := range []fs.FileMode{0o644, 0o620, 0o044} {
		if err := os.Chmod(file.Path, mode); err != nil {
			t.Fatal(err)
		}
		k := NewSignInKeeper(file)
		err := k.Set("https://other.example", "other")
		doc, _ := os.ReadFile(file.Path)
		if k.Token("https://example.com") != "" || !refused(k.Unread()) || !refused(err) || strings.Contains(string(doc), "other") {
			t.Fatalf("a file %v is read for %q (%v) and written with %v: %s; want both refused", mode, k.Token("https://example.com"), k.Unread(), err, doc)
		}
	}
}

// TestAnAccountCommandTakesAnHTTPSSiteAlone: an http:// site is refused at once by
// :register, :login and :logout, and the sign-in its host's https site holds is
// neither forgotten nor sent there.
func TestAnAccountCommandTakesAnHTTPSSiteAlone(t *testing.T) {
	k := NewSignInKeeper(&memoryDoc{doc: []byte("null")})
	if err := k.Set("https://example.com", "tok"); err != nil {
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
		s, err := Joining(base, target)
		if err != nil || s.JoinAddress != want {
			t.Fatalf("%s: %q %v, want %q", target, s.JoinAddress, err, want)
		}
	}
}
