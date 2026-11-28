package local

import (
	"errors"
	"net"
	"net/http"
	"testing"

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
