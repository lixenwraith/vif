//go:build !js || !wasm

package fetch

import (
	"bytes"
	"cmp"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxAsked bounds the requests one exchange makes, as net/http's own policy does.
const maxAsked = 10

// Do sends r and reads at most limit bytes of the answer, all within timeout. It
// follows a bare request's redirects, never from https to http and maxAsked requests
// in all at most; a redirect it does not follow is the answer.
func Do(r Request, limit int64, timeout time.Duration) (Reply, error) {
	req, err := http.NewRequest(cmp.Or(r.Method, http.MethodGet), r.URL, bytes.NewReader(r.Body))
	if err != nil {
		return Reply{}, err
	}
	for name, value := range r.Header {
		req.Header.Set(name, value)
	}
	client := http.Client{Timeout: timeout, CheckRedirect: func(next *http.Request, asked []*http.Request) error {
		if !r.bare() || len(asked) >= maxAsked || asked[len(asked)-1].URL.Scheme == "https" && next.URL.Scheme != "https" {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return Reply{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	status := strings.TrimSpace(strconv.Itoa(resp.StatusCode) + " " + http.StatusText(resp.StatusCode))
	return Reply{Code: resp.StatusCode, Status: status, Body: body}, err
}
