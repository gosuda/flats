package notebook

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// liveRaw sends a handshake for the notebook's socket with the given
// version and returns the connection and the status; after a 101 it sends
// one masked text frame, msg, and then nothing.
func liveRaw(t *testing.T, srv *httptest.Server, version, msg string) (net.Conn, int) {
	t.Helper()
	host := strings.TrimPrefix(srv.URL, "http://")
	c, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	end := livePatience(t)
	c.SetDeadline(end)
	fmt.Fprintf(c, "GET /_notebook/ws HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: %s\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", host, srv.URL, version)
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		if !time.Now().Before(end) {
			ranOut(t, "no answer to the handshake ("+err.Error()+")")
		}
		t.Fatal(err)
	}
	if res.StatusCode == http.StatusSwitchingProtocols && msg != "" {
		c.Write(append([]byte{0x81, 0x80 | byte(len(msg)), 0, 0, 0, 0}, msg...))
	}
	return c, res.StatusCode
}

// liveServer serves the notebook with a Private or Public access header.
func liveServer(t *testing.T, in *Instance, public bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Flats-Access")
		if !public {
			r.Header.Set("X-Flats-Access", "private")
		}
		in.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// waitLive polls the live hub until cond holds, waiting until livePatience.
func waitLive(t *testing.T, in *Instance, cond func(*liveHub) bool, what string) {
	t.Helper()
	for deadline := livePatience(t); ; time.Sleep(time.Millisecond) {
		in.live.mu.Lock()
		ok := cond(in.live)
		in.live.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			ranOut(t, what)
		}
	}
}

// A socket counts toward the notebook's Private or Public connections
// until its close has ended, not only until its handler returned. The
// socket's grace of an hour outlasts every wait of the test, so only the
// client's end of stream, or CancelPublic for a Public socket, ends the wait.
func TestAClosingSocketKeepsItsNotebookSlot(t *testing.T) {
	count := func(public bool) func(*liveHub) int {
		return func(h *liveHub) int {
			if public {
				return h.public
			}
			return h.private
		}
	}
	for _, public := range []bool{true, false} {
		t.Run(fmt.Sprintf("public %t", public), func(t *testing.T) {
			f := newWriterFixture(t)
			f.in.live.closeGrace = time.Hour
			gauge := new(atomic.Int64) // notebookConnections, for this notebook alone
			f.in.live.connections = gauge
			c, st := liveRaw(t, liveServer(t, f.in, public), "13", "{}") // a bad hello: the notebook closes it
			if st != http.StatusSwitchingProtocols {
				t.Fatalf("upgrade: %d", st)
			}
			n := count(public)
			waitLive(t, f.in, func(h *liveHub) bool { return len(h.conns) == 0 && len(h.draining) == 1 }, "the handler did not return")
			f.in.live.mu.Lock()
			held := n(f.in.live)
			f.in.live.mu.Unlock()
			if held != 1 || gauge.Load() != 1 {
				t.Fatalf("a closing socket counted %d, gauge %d, want 1 and 1", held, gauge.Load())
			}
			c.Close() // the wait ends at the client's end of stream
			waitLive(t, f.in, func(h *liveHub) bool { return n(h) == 0 && len(h.draining) == 0 && gauge.Load() == 0 }, "the slot stayed taken after the close ended")
		})
	}
	t.Run("CancelPublic aborts a closing socket", func(t *testing.T) {
		f := newWriterFixture(t)
		f.in.live.closeGrace = time.Hour
		if _, st := liveRaw(t, liveServer(t, f.in, true), "13", "{}"); st != http.StatusSwitchingProtocols {
			t.Fatalf("upgrade: %d", st)
		}
		waitLive(t, f.in, func(h *liveHub) bool { return len(h.conns) == 0 && h.public == 1 }, "the socket did not start to close")
		f.in.CancelPublic()
		waitLive(t, f.in, func(h *liveHub) bool { return h.public == 0 && len(h.draining) == 0 }, "CancelPublic left the closing socket")
	})
	t.Run("a failed handshake", func(t *testing.T) {
		f := newWriterFixture(t)
		gauge := new(atomic.Int64)
		f.in.live.connections = gauge
		if _, st := liveRaw(t, liveServer(t, f.in, true), "12", ""); st != http.StatusBadRequest {
			t.Fatalf("handshake with version 12: %d, want 400", st)
		}
		f.in.live.mu.Lock()
		defer f.in.live.mu.Unlock()
		if f.in.live.public != 0 || gauge.Load() != 0 {
			t.Fatalf("a failed handshake kept its slot: count %d, gauge %d", f.in.live.public, gauge.Load())
		}
	})
}
