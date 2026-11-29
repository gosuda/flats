package local

import (
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/gosuda/flats/internal/ostest"
)

// A Net whose Serve goroutine has not run yet is the one Shutdown alone
// leaves bound: it closes only the listeners Serve tracks.
func TestCloseClosesTheListenerBeforeServeRuns(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n := newNet(ln)
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	if !ostest.ListenerClosed(t, ln) {
		t.Fatal("Close left the listener open")
	}
	if err := n.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	if err := n.srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("Serve after Close = %v, want %v", err, http.ErrServerClosed)
	}
}

// Close closes a connection that has not sent the headers of a request: the
// server's ConnState hook tracks it, and Shutdown closes it.
func TestCloseClosesUnstartedConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n := newNet(ln)
	if n.srv.ConnState == nil {
		t.Fatal("the Local server tracks no connection states")
	}
	c, peer := net.Pipe()
	defer peer.Close()
	n.srv.ConnState(c, http.StateNew)
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	peer.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("Close left the unstarted connection open: %v", err)
	}
}
