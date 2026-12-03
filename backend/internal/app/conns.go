package app

import (
	"net"
	"net/http"
	"sync"
)

// connTracker records the http.ConnState of every connection so shutdown can tell a request in
// flight from a connection that is merely open.
type connTracker struct {
	mu     sync.Mutex
	states map[net.Conn]http.ConnState
}

func newConnTracker() *connTracker {
	return &connTracker{states: make(map[net.Conn]http.ConnState)}
}

// track is an http.Server.ConnState hook. Hijacked (WebSocket) and closed connections are forgotten.
func (t *connTracker) track(c net.Conn, state http.ConnState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch state {
	case http.StateHijacked, http.StateClosed:
		delete(t.states, c)
	default:
		t.states[c] = state
	}
}

// active counts connections currently serving a request.
func (t *connTracker) active() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, s := range t.states {
		if s == http.StateActive {
			n++
		}
	}
	return n
}
