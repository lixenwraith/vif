//go:build js && wasm

package fetch

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall/js"
	"time"
)

// Do hands r to the page's fetch, which owns the connection and its TLS and shows
// the page's own site its cookies, and reads at most limit bytes of the answer, all
// within timeout. It waits on the page's event loop, so a callback the page runs,
// which holds that loop, never calls it.
func Do(r Request, limit int64, timeout time.Duration) (reply Reply, err error) {
	method := cmp.Or(r.Method, "GET")
	var expired atomic.Bool
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("refused by the browser: %v", p)
		}
		if err != nil && expired.Load() {
			err = errors.New("no answer within " + timeout.String())
		}
		if err != nil { // in the form net/http gives its failures
			err = &url.Error{Op: method[:1] + strings.ToLower(method[1:]), URL: r.URL, Err: err}
		}
	}()

	global := js.Global()
	abort := global.Get("AbortController").New()
	options := map[string]any{"method": method, "signal": abort.Get("signal")}
	if len(r.Header) > 0 {
		header := make(map[string]any, len(r.Header))
		for name, value := range r.Header {
			header[name] = value
		}
		options["headers"] = header
	}
	if !r.bare() {
		options["redirect"] = "error" // a page is shown no redirect to answer with
	}
	if r.Body != nil {
		body := global.Get("Uint8Array").New(len(r.Body))
		js.CopyBytesToJS(body, r.Body)
		options["body"] = body
	}
	if timeout > 0 {
		timer := time.AfterFunc(timeout, func() {
			expired.Store(true)
			abort.Call("abort")
		})
		defer timer.Stop()
	}

	resp, err := await(global.Call("fetch", r.URL, options))
	if err != nil {
		return Reply{}, err
	}
	reply.Code = resp.Get("status").Int()
	reply.Status = strconv.Itoa(reply.Code) // statusText is the site's own words
	body := resp.Get("body")
	if !body.Truthy() {
		return reply, nil // a status that carries none
	}
	reader := body.Call("getReader")
	for int64(len(reply.Body)) < limit {
		part, err := await(reader.Call("read"))
		if err != nil || part.Get("done").Bool() {
			return reply, err
		}
		at, bytes := len(reply.Body), part.Get("value")
		reply.Body = append(reply.Body, make([]byte, min(int64(bytes.Length()), limit-int64(at)))...)
		js.CopyBytesToGo(reply.Body[at:], bytes)
	}
	_, _ = await(reader.Call("cancel"))
	return reply, nil
}

// await waits for promise to settle: what it resolved to, or why it was rejected.
func await(promise js.Value) (js.Value, error) {
	settled := make(chan struct{})
	var (
		value js.Value
		fail  error
	)
	resolve := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) > 0 {
			value = args[0]
		}
		close(settled)
		return nil
	})
	reject := js.FuncOf(func(_ js.Value, args []js.Value) any {
		fail = errors.New("the browser gave no reason")
		if len(args) > 0 {
			fail = errors.New(js.Global().Get("String").Invoke(args[0]).String())
		}
		close(settled)
		return nil
	})
	defer resolve.Release()
	defer reject.Release()
	promise.Call("then", resolve, reject)
	<-settled
	return value, fail
}
