//go:build !js || !wasm

package fetch

import (
	"bytes"
	"cmp"
	"io"
	"net/http"
	"time"
)

// Do sends r and reads at most limit bytes of the answer, all within timeout.
func Do(r Request, limit int64, timeout time.Duration) (Reply, error) {
	req, err := http.NewRequest(cmp.Or(r.Method, http.MethodGet), r.URL, bytes.NewReader(r.Body))
	if err != nil {
		return Reply{}, err
	}
	for name, value := range r.Header {
		req.Header.Set(name, value)
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return Reply{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return Reply{Code: resp.StatusCode, Status: resp.Status, Body: body}, err
}
