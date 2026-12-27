//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/network"
)

// standInKube is the client the router runs with, over an API server answering with
// serve, whose certificate its CA file holds.
func standInKube(t *testing.T, serve http.HandlerFunc) *kubeClient {
	t.Helper()
	server := httptest.NewTLSServer(serve)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	ca, token := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "token")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	for name, data := range map[string][]byte{ca: cert, token: []byte("shown\n")} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	client, err := newKubeClient(server.URL, "vif", ca, token, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// TestNoClientOfTheRoutersFollowsARedirect: the probe, the announcer, the identity
// client and the Kubernetes client each reach the one address they were given, and
// report a redirect as the status it is, its target never asked.
func TestNoClientOfTheRoutersFollowsARedirect(t *testing.T) {
	var asked atomic.Int32
	far := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	t.Cleanup(far.Close)
	redirects := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, far.URL, http.StatusTemporaryRedirect)
	}
	near := httptest.NewServer(http.HandlerFunc(redirects))
	t.Cleanup(near.Close)
	host, port, _ := net.SplitHostPort(near.Listener.Addr().String())
	kube := standInKube(t, redirects)
	for name, ask := range map[string]func() string{
		"the health probe": func() string {
			p := newPodHealthProbe(5 * time.Second)
			p.port = port
			_, err := p.probe(t.Context(), host)
			return fmt.Sprint(err)
		},
		"the announcer": func() string {
			n := newAnnouncer(nil, network.NewKey(), nil)
			n.port = port
			return fmt.Sprint(n.post(t.Context(), host, []byte("{}")))
		},
		"the identity client": func() string {
			var said bytes.Buffer
			c, err := newIdentityClient(near.URL, near.URL, slog.New(slog.NewTextHandler(&said, nil)))
			if err != nil {
				t.Fatal(err)
			}
			if who := c.whose(t.Context(), signIn()); who != nil {
				t.Errorf("a redirect named the account %+v", who)
			}
			return said.String()
		},
		"the Kubernetes client": func() string {
			_, err := kube.listJobs(t.Context())
			return fmt.Sprint(err)
		},
	} {
		if got := ask(); !strings.Contains(got, "307") || asked.Load() != 0 {
			t.Errorf("%s reported %q, the redirect's target asked %d time(s); want the 307 and no request", name, got, asked.Swap(0))
		}
	}
}

func TestKubeClientReloadsTokenForEveryRequest(t *testing.T) {
	var mu sync.Mutex
	var authorizations []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"items":[]}`)
	}))
	defer server.Close()

	baseURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	client := &kubeClient{
		baseURL: baseURL, namespace: "vif", tokenFile: tokenFile, http: server.Client(),
	}
	if _, err := client.listServices(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte("second\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.listServices(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tokenFile, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.listServices(context.Background()); err == nil {
		t.Fatal("a token other users may read was sent")
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"Bearer first", "Bearer second"}
	if len(authorizations) != len(want) {
		t.Fatalf("authorizations = %v", authorizations)
	}
	for i := range want {
		if authorizations[i] != want[i] {
			t.Fatalf("authorizations = %v, want %v", authorizations, want)
		}
	}
}

// TestAKeyFileIsReadOnlyWhenPrivate: a seed, a token or a TLS key is read from a file
// within the cap that no other user may read and no group may write.
func TestAKeyFileIsReadOnlyWhenPrivate(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, mode os.FileMode, size int) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, bytes.Repeat([]byte("k"), size), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if _, err := readKeyFile(write("private", 0o600, 44)); err != nil {
		t.Fatalf("a private key file refused: %v", err)
	}
	open := write("open", 0o644, 44)
	for name, path := range map[string]string{
		"others may read":   open,
		"a group may write": write("shared", 0o660, 44),
		"past the cap":      write("long", 0o600, keyFileMax+1),
	} {
		if _, err := readKeyFile(path); err == nil {
			t.Errorf("%s was read as a key file", name)
		}
	}
	for name, value := range requiredVariables {
		t.Setenv(name, value)
	}
	for _, setting := range []string{"-ticket-key", "-route-cert"} {
		var stdout strings.Builder
		if status := exitStatus([]string{setting, open}, &stdout, io.Discard); status == 0 ||
			!strings.Contains(stdout.String(), "others may read it") {
			t.Errorf("%s %s exits %d: %s", setting, open, status, stdout.String())
		}
	}
}
