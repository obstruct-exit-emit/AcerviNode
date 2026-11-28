package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// noKeepAlive leaves no connections of its own behind to muddy the test.
var noKeepAlive = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// A connection that has sent nothing -- a browser's spare one, or a client's
// pre-dialled one -- held shutdown for Go's five second grace, which is also
// the shutdown timeout, so a restart took five seconds, logged an error and
// exited 1. It showed up as TestRun_RestartEndpointShutsDownProcess failing
// about one run in six.
func TestRun_SilentConnectionDoesNotDelayShutdown(t *testing.T) {
	t.Setenv("ACERVINODE_DATA_DIR", t.TempDir())
	t.Setenv("ACERVINODE_DOWNLOAD_DIR", t.TempDir())
	port := freePort(t)
	t.Setenv("ACERVINODE_PORT", port)
	t.Setenv("ACERVINODE_API_KEY", "test-shutdown-key")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	waitForOK(t, noKeepAlive, "http://127.0.0.1:"+port+"/api/v1/health")

	silent, err := net.Dial("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer silent.Close()
	// A request after it, so the server has certainly accepted the silent one.
	waitForOK(t, noKeepAlive, "http://127.0.0.1:"+port+"/api/v1/health")

	began := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run() = %v after %v, want a clean shutdown", err, time.Since(began).Round(100*time.Millisecond))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run() was still shutting down after 2s")
	}
	// And the connection was closed rather than left dangling.
	silent.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := silent.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("silent connection read = %v, want EOF", err)
	}
}
