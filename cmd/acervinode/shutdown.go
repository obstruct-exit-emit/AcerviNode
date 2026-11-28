package main

import (
	"net"
	"net/http"
	"sync"
)

// closeUnusedOnShutdown makes srv.Shutdown close connections that have not yet
// sent a request, instead of waiting for them.
//
// net/http gives such a connection five seconds before treating it as idle.
// Browsers and HTTP clients open spare ones routinely, so a restart could wait
// out the whole shutdown timeout and report a failure. There is no request on
// one to lose; a request already being handled is still waited for.
func closeUnusedOnShutdown(srv *http.Server) {
	var (
		mu      sync.Mutex
		unused  = map[net.Conn]bool{}
		closing bool
	)
	srv.ConnState = func(c net.Conn, state http.ConnState) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case state != http.StateNew:
			delete(unused, c)
		case closing:
			// Accepted just as the listener was closing.
			c.Close()
		default:
			unused[c] = true
		}
	}
	srv.RegisterOnShutdown(func() {
		mu.Lock()
		defer mu.Unlock()
		closing = true
		for c := range unused {
			c.Close()
		}
	})
}
