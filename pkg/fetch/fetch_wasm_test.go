//go:build js && wasm

package fetch

import (
	"strings"
	"syscall/js"
	"testing"
	"time"
)

// TestABrowserExchangeIsBoundedInBytesAndTime: the page's fetch is handed the
// request whole, its answer comes back cut to the bound, and an exchange that
// outlasts its timeout is aborted and reads as no answer.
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
	if err != nil || reply.Code != StatusCreated || reply.Status != "201 Created" || string(reply.Body) != "0123" {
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
