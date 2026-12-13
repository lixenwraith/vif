package main

import (
	"container/list"
	"net"
	"slices"
	"sync"
)

// waitingShare is how many of the waiting room's places one address, an IPv6 one's
// /64, holds: a household dialing at once, each there for a round trip.
const waitingShare = 4

// waiting is the connections that have not yet said what they dialed for, on both
// routes: most at once and share of them from one address. Where either is full the
// one silent longest, an address's own first, gives its place to the next, so a
// dialer that speaks at once is never held out by those that say nothing.
type waiting struct {
	mu    sync.Mutex
	most  int
	share int
	all   list.List            // *silent, the longest silent at the front
	from  map[string][]*silent // each address's, the longest silent first
}

// silent is one connection waiting to speak; at is its place in the room, nil once
// it has left.
type silent struct {
	conn net.Conn
	key  string
	at   *list.Element
}

func newWaiting(most, share int) *waiting {
	return &waiting{most: max(most, 1), share: max(share, 1), from: make(map[string][]*silent)}
}

// resize sets how many wait at once; those past a lower bound stay until they speak
// or give their places up.
func (w *waiting) resize(most int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.most = max(most, 1)
}

// enter gives conn a place under key, its dialer's address as the budgets key it,
// empty for one nobody names yet, and returns what leaves it, called as conn speaks
// or ends. The connection that gave its place up is closed, which ends its reader.
func (w *waiting) enter(key string, conn net.Conn) (leave func()) {
	if w == nil {
		return func() {}
	}
	s := &silent{conn: conn, key: key}
	w.mu.Lock()
	var out *silent
	switch own := w.from[key]; {
	case key != "" && len(own) >= w.share:
		out = own[0]
	case w.all.Len() >= w.most:
		out = w.all.Front().Value.(*silent)
	}
	if out != nil {
		w.remove(out)
	}
	s.at = w.all.PushBack(s)
	if key != "" {
		w.from[key] = append(w.from[key], s)
	}
	w.mu.Unlock()
	if out != nil {
		// Off this goroutine: a TLS connection's close writes an alert, and waits on it.
		go func() { _ = out.conn.Close() }()
	}
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if s.at != nil {
			w.remove(s)
		}
	}
}

// remove takes s out of the room. Caller holds mu.
func (w *waiting) remove(s *silent) {
	w.all.Remove(s.at)
	s.at = nil
	if s.key == "" {
		return
	}
	own := w.from[s.key]
	if own = slices.DeleteFunc(own, func(o *silent) bool { return o == s }); len(own) == 0 {
		delete(w.from, s.key)
	} else {
		w.from[s.key] = own
	}
}
