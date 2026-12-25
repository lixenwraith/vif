//go:build js && wasm

package fetch

import (
	"strings"
	"syscall/js"
	"testing"
	"time"
)

// TestABrowserExchangeIsBoundedInBytesAndTime: the page's fetch is handed the
// request whole, its answer comes back cut to the bound, its status the code alone,
// and an exchange that outlasts its timeout is aborted and reads as no answer.
func TestABrowserExchangeIsBoundedInBytesAndTime(t *testing.T) {
	global := js.Global()
	native := global.Get("fetch")
	defer global.Set("fetch", native)
	global.Call("eval", `
		globalThis.fetch = (url, options) => new Promise((resolve, reject) => {
			if (url.endsWith("/slow")) {
				options.signal.addEventListener("abort", () => reject(new Error("aborted")));
				return;
			}
			globalThis.vifAsked = [options.method, options.headers["Content-Type"], new TextDecoder().decode(options.body)].join(" ");
			resolve({status: 201, statusText: "Created", arrayBuffer: async () => new TextEncoder().encode("0123456789").buffer});
		});`)

	header := map[string]string{"Content-Type": "application/json"}
	reply, err := Do(Request{Method: "POST", URL: "https://site.example/api", Header: header, Body: []byte(`{}`)}, 4, time.Second)
	if err != nil || reply.Code != StatusCreated || reply.Status != "201" || string(reply.Body) != "0123" {
		t.Fatalf("Do = %+v, %v", reply, err)
	}
	if asked := global.Get("vifAsked").String(); asked != "POST application/json {}" {
		t.Fatalf("the page's fetch was asked %q", asked)
	}

	_, err = Do(Request{URL: "https://site.example/slow"}, 4, 20*time.Millisecond)
	if err == nil || !strings.HasSuffix(err.Error(), "no answer within 20ms") {
		t.Fatalf("an exchange past its timeout: %v", err)
	}
}

// TestABrowserFollowsNoRedirectWithACredential: the page's fetch is asked to fail on
// a redirect exactly where the request carries a body or an Authorization header, or
// is no GET; a bare GET's it follows as it does by default.
func TestABrowserFollowsNoRedirectWithACredential(t *testing.T) {
	global := js.Global()
	native := global.Get("fetch")
	defer global.Set("fetch", native)
	global.Call("eval", `
		globalThis.fetch = async (url, options) => {
			globalThis.vifRedirect = String(options.redirect);
			return {status: 204, statusText: "", arrayBuffer: async () => new ArrayBuffer(0)};
		};`)
	for what, tc := range map[string]struct {
		request Request
		want    string
	}{
		"a bare GET":        {Request{}, "undefined"},
		"a GET of a kind":   {Request{Method: "GET", Header: map[string]string{"Accept": "text/plain"}}, "undefined"},
		"a body":            {Request{Body: []byte(`{}`)}, "error"},
		"a sign-in":         {Request{Header: map[string]string{"authorization": "Bearer t"}}, "error"},
		"a page's sign-out": {Request{Method: "POST"}, "error"},
	} {
		tc.request.URL = "https://site.example/api"
		if _, err := Do(tc.request, 4, time.Second); err != nil {
			t.Fatal(err)
		}
		if got := global.Get("vifRedirect").String(); got != tc.want {
			t.Errorf("%s asks the page for redirect %s, want %s", what, got, tc.want)
		}
	}
}
