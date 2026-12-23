package board

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// rawUpgrade sends a WebSocket handshake to the board's socket path with
// the given version and returns the connection and the response status.
// After a 101 it sends one masked text frame, msg, and then nothing.
func rawUpgrade(t *testing.T, srv *httptest.Server, version, msg string) (net.Conn, int) {
	t.Helper()
	host := strings.TrimPrefix(srv.URL, "http://")
	c, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(patientUntil(t))
	fmt.Fprintf(c, "GET /_board/ws HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: %s\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", host, srv.URL, version)
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			patienceRanOut(t)
		}
		t.Fatalf("no response to the upgrade request: %v", err)
	}
	if res.StatusCode == http.StatusSwitchingProtocols && msg != "" {
		c.Write(append([]byte{0x81, 0x80 | byte(len(msg)), 0, 0, 0, 0}, msg...))
	}
	return c, res.StatusCode
}

// waitHub waits until cond holds for the hub, as waitFor does.
func waitHub(t *testing.T, h *hub, cond func(*hub) bool, what string) {
	t.Helper()
	waitFor(t, what, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return cond(h)
	})
}

// A socket keeps its Public or Private slot until its close has ended, not
// only until its handler returned: a client that sent a bad hello and reads
// nothing keeps the board's only slot while the board waits for its close
// frame. The socket's grace of an hour outlasts the test, so only the
// client's end of stream ends the wait.
func TestAClosingSocketKeepsItsBoardSlot(t *testing.T) {
	for _, public := range []bool{true, false} {
		t.Run(fmt.Sprintf("public %t", public), func(t *testing.T) {
			b := newTB(t)
			b.in.publicMax, b.in.privateMax, b.in.closeGrace = 1, 1, time.Hour
			admitted := new(atomic.Int64) // the host's count, for this board alone
			b.in.hub.admitted = admitted
			srv := b.priv
			if public {
				srv = b.pub
			}
			a, st := rawUpgrade(t, srv, "13", "{}") // the board closes it at once
			if st != http.StatusSwitchingProtocols {
				t.Fatalf("first upgrade: %d", st)
			}
			waitHub(t, b.in.hub, func(h *hub) bool { return len(h.all) == 0 }, "the handler did not return")
			if _, st := rawUpgrade(t, srv, "13", ""); st != http.StatusServiceUnavailable {
				t.Fatalf("an upgrade while the first socket closes: %d, want 503", st)
			}
			if n := admitted.Load(); n != 1 {
				t.Fatalf("the host counts %d sockets while one closes, want 1", n)
			}
			a.Close() // the wait ends at the client's end of stream
			waitHub(t, b.in.hub, func(h *hub) bool { return h.pub == 0 && h.priv == 0 && admitted.Load() == 0 }, "the slot stayed taken after the close ended")
			if _, st := rawUpgrade(t, srv, "13", ""); st != http.StatusSwitchingProtocols {
				t.Fatalf("an upgrade after the close: %d, want 101", st)
			}
		})
	}
	t.Run("a failed handshake", func(t *testing.T) {
		b := newTB(t)
		b.in.publicMax = 1
		admitted := new(atomic.Int64)
		b.in.hub.admitted = admitted
		for range 2 {
			if _, st := rawUpgrade(t, b.pub, "12", ""); st != http.StatusBadRequest {
				t.Fatalf("handshake with version 12: %d, want 400", st)
			}
		}
		if n := admitted.Load(); n != 0 {
			t.Fatalf("the host counts %d sockets after failed handshakes, want 0", n)
		}
		if _, st := rawUpgrade(t, b.pub, "13", ""); st != http.StatusSwitchingProtocols {
			t.Fatalf("an upgrade after two failed handshakes: %d, want 101", st)
		}
	})
}
