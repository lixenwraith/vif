//go:build js && wasm

package network

import (
	"errors"
	"syscall/js"
	"testing"
	"time"
)

// browserLink dials a page's link over a stand-in for its WebSocket, vifSocket, which
// opens at once and carries what the test fires.
func browserLink(t *testing.T) *wsConn {
	t.Helper()
	global := js.Global()
	native := global.Get("WebSocket")
	t.Cleanup(func() { global.Set("WebSocket", native) })
	global.Call("eval", `
		globalThis.WebSocket = class {
			constructor() { globalThis.vifSocket = this; this.on = {}; setTimeout(() => this.fire("open", {}), 0); }
			addEventListener(event, fn) { (this.on[event] ||= []).push(fn); }
			removeEventListener(event, fn) { this.on[event] = (this.on[event] || []).filter(f => f !== fn); }
			fire(event, e) { for (const fn of this.on[event] || []) fn(e); }
			close() { setTimeout(() => this.fire("close", {code: 1000}), 0); }
			send() {}
		};`)
	conn, err := dialWebSocket("wss://site.example/vif/ws/0123456789abcdef", time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn.(*wsConn)
}

// TestABrowserLinkHoldsABoundedAmountUnread: a page's link holds a feed's starting
// point and its tail unread at most, and what is read makes room. A message past
// that ends the link before it is copied, once what came before it was read, and none
// behind it is.
func TestABrowserLinkHoldsABoundedAmountUnread(t *testing.T) {
	link, head := browserLink(t), DefaultFeedConfig().Head
	arrives := func(data any) {
		js.Global().Get("vifSocket").Call("fire", "message", map[string]any{"data": data})
	}
	buffer := js.Global().Get("ArrayBuffer")
	arrives(buffer.New(head))
	arrives(buffer.New(int(wsQueueBytes) - head))
	_ = link.SetReadDeadline(time.Now().Add(10 * time.Second))
	some, read := make([]byte, 1<<20), 0
	for n, err := link.Read(some); read < len(some); n, err = link.Read(some[:len(some)-read]) {
		if read += n; err != nil {
			t.Fatal(err)
		}
	}
	arrives(buffer.New(read))
	arrives(map[string]any{"byteLength": 1}) // no buffer: copied, it would read as none
	for late := true; ; late = false {
		n, err := link.Read(some)
		if late {
			arrives(buffer.New(1)) // of which there is room again
		}
		if read += n; err != nil {
			if want := int(wsQueueBytes) + 1<<20; !errors.Is(err, errWSOverrun) || read != want {
				t.Fatalf("the link ended after %d bytes as %v, want %d and its overrun", read, err, want)
			}
			return
		}
	}
}

// TestAClosedBrowserSocketCallsNothingBack: a browser fires close after close()
// returns, so a listener released before it is taken off would be called released.
func TestAClosedBrowserSocketCallsNothingBack(t *testing.T) {
	global := js.Global()
	report := global.Get("console").Get("error")
	defer func() { global.Get("console").Set("error", report) }()
	global.Call("eval", `
		globalThis.vifReported = [];
		console.error = (...args) => { vifReported.push(args.join(" ")); };`)
	conn := browserLink(t)
	_ = conn.Close()
	time.Sleep(20 * time.Millisecond) // the browser's turn, which fires the close
	if reported := global.Get("vifReported"); reported.Length() != 0 {
		t.Fatalf("closing reported %q", reported.Index(0).String())
	}
}
