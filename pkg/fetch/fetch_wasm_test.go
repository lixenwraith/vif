//go:build js && wasm

package fetch

import (
	"strings"
	"syscall/js"
	"testing"
	"time"
)

// TestABrowserExchangeIsBoundedInBytesAndTime: the page's fetch is handed the request
// whole, and its answer read only up to the bound, the rest of a body with no end
// canceled; one with no body is empty. An exchange that outlasts its timeout, before
// its answer or in the middle of it, is aborted and reads as no answer.
func TestABrowserExchangeIsBoundedInBytesAndTime(t *testing.T) {
	global := js.Global()
	native := global.Get("fetch")
	defer global.Set("fetch", native)
	global.Call("eval", `
		globalThis.vifCanceled = 0;
		const answer = (options, stalls) => {
			let over = false;
			return new Response(new ReadableStream({
				start(c) { options.signal.addEventListener("abort", () => { over = true; c.error(new Error("aborted")); }); },
				pull(c) {
					return new Promise((sent) => stalls || setTimeout(() => { over || c.enqueue(new TextEncoder().encode("0123")); sent(); }));
				},
				cancel() { over = true; vifCanceled++; },
			}), {status: 201, statusText: "Created"});
		};
		globalThis.fetch = (url, options) => new Promise((resolve, reject) => {
			switch (url.split("/").pop()) {
			case "slow":
				options.signal.addEventListener("abort", () => reject(new Error("aborted")));
				return;
			case "stalled":
				resolve(answer(options, true));
				return;
			case "empty":
				resolve(new Response(null, {status: 204}));
				return;
			}
			globalThis.vifAsked = [options.method, options.headers["Content-Type"], new TextDecoder().decode(options.body)].join(" ");
			resolve(answer(options, false));
		});`)

	header := map[string]string{"Content-Type": "application/json"}
	reply, err := Do(Request{Method: "POST", URL: "https://site.example/api", Header: header, Body: []byte(`{}`)}, 6, time.Second)
	if err != nil || reply.Code != StatusCreated || reply.Status != "201" || string(reply.Body) != "012301" {
		t.Fatalf("Do = %+v, %v", reply, err)
	}
	if n := global.Get("vifCanceled").Int(); n != 1 {
		t.Fatalf("the body was canceled %d times past its bound, want once", n)
	}
	if asked := global.Get("vifAsked").String(); asked != "POST application/json {}" {
		t.Fatalf("the page's fetch was asked %q", asked)
	}

	if reply, err = Do(Request{URL: "https://site.example/empty"}, 6, time.Second); err != nil || reply.Code != StatusNoContent || len(reply.Body) != 0 {
		t.Fatalf("an answer with no body = %+v, %v", reply, err)
	}

	for _, page := range []string{"slow", "stalled"} {
		_, err = Do(Request{URL: "https://site.example/" + page}, 6, 20*time.Millisecond)
		if err == nil || !strings.HasSuffix(err.Error(), "no answer within 20ms") {
			t.Fatalf("a %s exchange past its timeout: %v", page, err)
		}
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
			return new Response(null, {status: 204});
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
