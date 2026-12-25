// Package fetch makes one HTTP exchange with the client the build has: net/http
// natively, and in a browser the page's own fetch, so the browser build links no
// HTTP stack of its own. One timeout bounds the whole exchange, and the answer's body
// is read up to the bound its caller gives.
package fetch

import (
	"cmp"
	"strings"
)

// The statuses vif's callers tell apart, as net/http names them.
const (
	StatusOK           = 200
	StatusCreated      = 201
	StatusNoContent    = 204
	StatusUnauthorized = 401
	StatusNotFound     = 404
	StatusGone         = 410
)

// Request is one exchange: the method, GET when empty, the URL, the headers set,
// and the body, none when nil.
type Request struct {
	Method string
	URL    string
	Header map[string]string
	Body   []byte
}

// bare reports a request a redirect may send on: a GET with no body and no
// Authorization header. What any other carries is for the site it names alone, so
// the redirect is its answer.
func (r Request) bare() bool {
	for name := range r.Header {
		if strings.EqualFold(name, "Authorization") {
			return false
		}
	}
	return cmp.Or(r.Method, "GET") == "GET" && r.Body == nil
}

// Reply is the answer: its status code, the status as a player reads it ("404 Not
// Found", or the code alone where a browser names none), and its body up to the bound.
type Reply struct {
	Code   int
	Status string
	Body   []byte
}
