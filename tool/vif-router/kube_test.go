//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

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

// TestAKeyFileIsReadOnlyWhenPrivate: a seed, a token or a TLS key is read from a
// regular file within the cap that no other user may read; a FIFO is refused
// unopened, so it cannot hold the router's start.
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
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	open := write("open", 0o644, 44)
	for name, path := range map[string]string{
		"a FIFO":            fifo,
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
			!strings.Contains(stdout.String(), "other users may read it") {
			t.Errorf("%s %s exits %d: %s", setting, open, status, stdout.String())
		}
	}
}
